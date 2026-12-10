package vinted

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/Nikola-Putnik/ZVintedWatch/internal/activity"
	"github.com/Nikola-Putnik/ZVintedWatch/internal/httpx"
	"github.com/Nikola-Putnik/ZVintedWatch/internal/model"
	"github.com/Nikola-Putnik/ZVintedWatch/internal/provider"
)

func TestParseSearchURL(t *testing.T) {
	p := New(nil)
	cases := []struct {
		name, in   string
		wantDomain string
		want       map[string]string
	}{
		{
			name:       "old style array filters are translated",
			in:         "https://www.vinted.fr/catalog?search_text=Jeux%20PS5&catalog[]=3026&brand_ids[]=12&brand_ids[]=5&size_ids[]=207&status_ids[]=6&price_to=30&currency=EUR&order=price_low_to_high&time=1700000000",
			wantDomain: "vinted.fr",
			want: map[string]string{
				"search_text":            "jeux ps5",
				"attribute_ids[catalog]": "3026",
				"attribute_ids[brand]":   "5,12",
				"attribute_ids[size]":    "207",
				"attribute_ids[status]":  "6",
				"price_to":               "30",
				"currency":               "EUR",
			},
		},
		{
			name:       "new style attribute filters pass through",
			in:         "https://www.vinted.be/catalog?attribute_ids%5Bbrand%5D=53,14&search_text=sweat",
			wantDomain: "vinted.be",
			want: map[string]string{
				"search_text":          "sweat",
				"attribute_ids[brand]": "14,53",
			},
		},
		{
			name:       "category page path",
			in:         "https://www.vinted.de/catalog/1037-outerwear",
			wantDomain: "vinted.de",
			want:       map[string]string{"attribute_ids[catalog]": "1037"},
		},
		{
			name:       "brand page path without scheme",
			in:         "vinted.co.uk/brand/53-nike?color_ids[]=1",
			wantDomain: "vinted.co.uk",
			want:       map[string]string{"attribute_ids[brand]": "53", "attribute_ids[color]": "1"},
		},
		{
			name:       "empty values are dropped",
			in:         "https://www.vinted.it/catalog?search_text=&price_from=&brand_ids[]=",
			wantDomain: "vinted.it",
			want:       map[string]string{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			q, err := p.ParseSearch(provider.SearchInput{Text: tc.in})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if q.Domain != tc.wantDomain {
				t.Fatalf("domain = %q, want %q", q.Domain, tc.wantDomain)
			}
			if len(q.Params) != len(tc.want) {
				t.Fatalf("params = %v, want %v", q.Params, tc.want)
			}
			for k, v := range tc.want {
				if got := q.Params.Get(k); got != v {
					t.Fatalf("param %s = %q, want %q (all: %v)", k, got, v, q.Params)
				}
			}
		})
	}
}

func TestParseSearchKeywordsShareKeyWithEquivalentURL(t *testing.T) {
	p := New(nil)
	a, err := p.ParseSearch(provider.SearchInput{Text: "  Jeux   PS5 ", Domain: "vinted.fr"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := p.ParseSearch(provider.SearchInput{Text: "https://www.vinted.fr/catalog?search_text=jeux+ps5&order=newest_first"})
	if err != nil {
		t.Fatal(err)
	}
	if a.Key() != b.Key() {
		t.Fatalf("keys differ:\n%s\n%s", a.Key(), b.Key())
	}
	if a.Label != "“jeux ps5” · vinted.fr" {
		t.Fatalf("unexpected label %q", a.Label)
	}
	if !strings.HasPrefix(a.WebURL, "https://www.vinted.fr/catalog?") {
		t.Fatalf("unexpected web URL %q", a.WebURL)
	}
}

func TestParseSearchErrors(t *testing.T) {
	p := New(nil)
	for _, in := range []provider.SearchInput{
		{Text: ""},
		{Text: "https://www.example.com/catalog?search_text=x"},
		{Text: "ps5", Domain: "vinted.xyz"},
	} {
		if _, err := p.ParseSearch(in); !errors.Is(err, provider.ErrInvalidSearch) {
			t.Errorf("%+v: expected ErrInvalidSearch, got %v", in, err)
		}
	}
}

// catalogFixture is a synthetic API response modelled on the real format.
const catalogFixture = `{
  "items": [
    {"id": 1002, "title": "God of War Ragnarok PS5", "url": "/items/1002-god-of-war-ragnarok-ps5",
     "content_source": "search", "promoted": false,
     "price": {"amount": "25.00", "currency_code": "EUR"},
     "item_box": {"first_line": "Sony", "second_line": "Very good"},
     "photo": {"url": "https://images.example/1002.webp", "full_size_url": "https://images.example/1002-full.webp"}},
    {"id": 1001, "title": "Hoodie", "url": "/items/1001-hoodie", "content_source": "search_promoted_items",
     "price": {"amount": "12.5", "currency_code": "EUR"},
     "item_box": {"first_line": "Nike", "second_line": "M · Good"}},
    {"id": 1003, "title": "Book", "url": "https://www.vinted.fr/items/1003-book", "promoted": true,
     "price": {"amount": "3.00", "currency_code": "EUR"},
     "item_box": {"first_line": "Book", "second_line": "11 years / 146 cm · New with tags"}}
  ],
  "pagination": {"current_page": 1}
}`

func TestParseCatalog(t *testing.T) {
	got, err := parseCatalog([]byte(catalogFixture), "vinted.fr")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("expected 3 listings, got %d", len(got))
	}
	want := []model.Listing{
		{Provider: "vinted", ID: "1002", Title: "God of War Ragnarok PS5", Price: 25, Currency: "EUR", Brand: "Sony",
			Condition: "Very good", URL: "https://www.vinted.fr/items/1002-god-of-war-ragnarok-ps5",
			PhotoURL: "https://images.example/1002.webp", Sequence: 1002},
		{Provider: "vinted", ID: "1001", Title: "Hoodie", Price: 12.5, Currency: "EUR", Brand: "Nike", Size: "M",
			Condition: "Good", URL: "https://www.vinted.fr/items/1001-hoodie", Promoted: true, Sequence: 1001},
		{Provider: "vinted", ID: "1003", Title: "Book", Price: 3, Currency: "EUR", Size: "11 years / 146 cm",
			Condition: "New with tags", URL: "https://www.vinted.fr/items/1003-book", Promoted: true, Sequence: 1003},
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("listing %d:\n got %+v\nwant %+v", i, got[i], want[i])
		}
	}
}

func TestParseCatalogIsTolerant(t *testing.T) {
	body := `{"items": [
	  {"id": 3, "title": "No photo", "url": "/items/3", "price": {"amount": "1", "currency_code": "EUR"}, "photo": false},
	  {"id": 2, "title": "Broken", "price": "not an object"},
	  {"id": 1, "title": "Null photo", "url": "/items/1", "price": {"amount": "2", "currency_code": "EUR"}, "photo": null}
	]}`
	got, err := parseCatalog([]byte(body), "vinted.fr")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "3" || got[0].PhotoURL != "" || got[1].ID != "1" {
		t.Fatalf("unexpected listings %+v", got)
	}
	if _, err := parseCatalog([]byte(`{"items": [{"id": "x"}]}`), "vinted.fr"); err == nil {
		t.Fatal("a response where no item can be decoded must be an error")
	}
}

// itemPageFixture is a synthetic item page: the og:description meta tag
// ("<title> - <description>") in the head, then a large body (%s) and the
// JSON-LD Product block, which Vinted may put anywhere in the page.
const itemPageFixture = `<!DOCTYPE html><html><head>
<meta property="og:description" content="Hoodie - Full description
with &quot;quotes&quot; &amp; accents: éàü">
</head><body>
<script type="application/ld+json">{"@type":"BreadcrumbList","itemListElement":[]}</script>
<div>` + "%s" + `</div>
<script type="application/ld+json">{"@type":"Product","name":"Hoodie","description":"Full description\nwith \"quotes\" & accents: éàü"}</script>
</body></html>`

const wantDescription = "Full description\nwith \"quotes\" & accents: éàü"

// countingReader counts the bytes read from r.
type countingReader struct {
	r io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

func TestExtractDescriptionReadsOnlyTheHead(t *testing.T) {
	page := fmt.Sprintf(itemPageFixture, strings.Repeat("x", 1_600_000))
	for name, r := range map[string]io.Reader{
		"whole":    strings.NewReader(page),
		"one byte": iotest.OneByteReader(strings.NewReader(page)),
		"half":     iotest.HalfReader(strings.NewReader(page)),
	} {
		cr := &countingReader{r: r}
		got, err := extractDescription(cr, "Hoodie")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got != wantDescription {
			t.Fatalf("%s: got %q want %q", name, got, wantDescription)
		}
		if cr.n > 64<<10 {
			t.Fatalf("%s: read %d bytes; reading must stop after the head", name, cr.n)
		}
	}
}

func TestExtractDescriptionFallsBackToJSONLD(t *testing.T) {
	page := strings.Replace(fmt.Sprintf(itemPageFixture, strings.Repeat("x", 100_000)), `property="og:description"`, `property="og:title"`, 1)
	for name, r := range map[string]io.Reader{
		"whole":    strings.NewReader(page),
		"one byte": iotest.OneByteReader(strings.NewReader(page)),
	} {
		got, err := extractDescription(r, "Hoodie")
		if err != nil || got != wantDescription {
			t.Fatalf("%s: got %q, %v", name, got, err)
		}
	}
	if _, err := extractDescription(strings.NewReader("<html><head></head></html>"), ""); !errors.Is(err, errNoDescription) {
		t.Fatalf("expected errNoDescription, got %v", err)
	}
}

func TestStripTitle(t *testing.T) {
	cases := []struct{ og, title, want string }{
		{"Hoodie - Size M, worn twice", "Hoodie", "Size M, worn twice"},
		{"Call of Duty - Modern Warfare III - Sealed", "Call of Duty - Modern Warfare III", "Sealed"},
		{"jeu  xbox ONE - Bon état", "Jeu xbox one", "Bon état"},
		{"Hoodie", "Hoodie", ""},
		{"Some text - with a dash", "Other title", "Some text - with a dash"},
		{"No title known", "", "No title known"},
	}
	for _, tc := range cases {
		if got := stripTitle(tc.og, tc.title); got != tc.want {
			t.Errorf("stripTitle(%q, %q) = %q, want %q", tc.og, tc.title, got, tc.want)
		}
	}
}

func TestTokenExpired(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	jwt := func(exp int64) string {
		payload := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"exp":%d}`, exp)))
		return "header." + payload + ".signature"
	}
	if tokenExpired(jwt(now.Unix()+3600), now) {
		t.Fatal("token valid for an hour reported as expired")
	}
	if !tokenExpired(jwt(now.Unix()+30), now) {
		t.Fatal("token expiring in 30s should be renewed")
	}
	if tokenExpired("not-a-jwt", now) {
		t.Fatal("opaque tokens are considered valid")
	}
}

// fakeVinted simulates the session, search and item endpoints.
type fakeVinted struct {
	mu          sync.Mutex
	token       string // session token handed out (default "tok")
	hasSession  bool
	searchCodes []int // status codes returned by successive searches
	requests    []string
}

func (f *fakeVinted) Do(_ context.Context, req *httpx.Request) (*httpx.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, req.Method+" "+req.URL)
	switch {
	case req.Method == "HEAD":
		f.hasSession = true
		return &httpx.Response{Status: 200, Header: http.Header{}}, nil
	case strings.Contains(req.URL, "/svc-catalogue/items"):
		code := 200
		if len(f.searchCodes) > 0 {
			code, f.searchCodes = f.searchCodes[0], f.searchCodes[1:]
		}
		if !hasHeader(req, "authorization", "Bearer "+f.tokenValue()) {
			code = 401
		}
		return &httpx.Response{Status: code, Header: http.Header{}, Body: []byte(catalogFixture)}, nil
	case strings.Contains(req.URL, "/items/"):
		resp := &httpx.Response{Status: 200, Header: http.Header{}}
		page := fmt.Sprintf(itemPageFixture, "")
		return resp, req.Consume(strings.NewReader(page))
	}
	return &httpx.Response{Status: 404, Header: http.Header{}}, nil
}

func (f *fakeVinted) Cookies(string) []httpx.Cookie {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.hasSession {
		return nil
	}
	return []httpx.Cookie{{Name: "access_token_web", Value: f.tokenValue()}, {Name: "anon_id", Value: "anon"}}
}

func (f *fakeVinted) tokenValue() string {
	if f.token == "" {
		return "tok"
	}
	return f.token
}

func (f *fakeVinted) Close() {}

func hasHeader(req *httpx.Request, name, value string) bool {
	for _, h := range req.Headers {
		if h.Name == name && h.Value == value {
			return true
		}
	}
	return false
}

func newFakeProvider(t *testing.T, fake *fakeVinted) *Provider {
	t.Helper()
	f := httpx.New(activity.NewBus(50, nil), func(string, time.Duration) (httpx.Transport, error) { return fake, nil })
	if err := f.Configure(ID, httpx.Settings{MinGapMs: 1}); err != nil {
		t.Fatal(err)
	}
	return New(f)
}

func TestSearchBootstrapsSessionAndRetriesOnce(t *testing.T) {
	fake := &fakeVinted{searchCodes: []int{401, 200}}
	p := newFakeProvider(t, fake)
	q, _ := p.ParseSearch(provider.SearchInput{Text: "ps5", Domain: "vinted.fr"})

	listings, err := p.Search(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	if len(listings) != 3 {
		t.Fatalf("expected 3 listings, got %d", len(listings))
	}
	// HEAD (session) → search (401) → HEAD (renew) → search (200)
	if len(fake.requests) != 4 || !strings.HasPrefix(fake.requests[0], "HEAD") || !strings.HasPrefix(fake.requests[2], "HEAD") {
		t.Fatalf("unexpected request sequence: %v", fake.requests)
	}
	if !strings.Contains(fake.requests[1], "order=newest_first") || !strings.Contains(fake.requests[1], "per_page=48") {
		t.Fatalf("search must request the newest items: %s", fake.requests[1])
	}

	// The session is reused: the next search costs a single request.
	fake.requests = nil
	if _, err := p.Search(context.Background(), q); err != nil {
		t.Fatal(err)
	}
	if len(fake.requests) != 1 {
		t.Fatalf("expected one request with a cached session, got %v", fake.requests)
	}
}

func TestSearchBlockedPutsLaneInCooldown(t *testing.T) {
	fake := &fakeVinted{searchCodes: []int{403, 403}}
	p := newFakeProvider(t, fake)
	q, _ := p.ParseSearch(provider.SearchInput{Text: "ps5", Domain: "vinted.fr"})
	if _, err := p.Search(context.Background(), q); err == nil {
		t.Fatal("expected an error")
	}
	_, err := p.Search(context.Background(), q)
	var cool *httpx.CooldownError
	if !errors.As(err, &cool) {
		t.Fatalf("expected cooldown, got %v", err)
	}
}

func TestPersistent401BacksOff(t *testing.T) {
	fake := &fakeVinted{searchCodes: []int{401, 401}}
	p := newFakeProvider(t, fake)
	q, _ := p.ParseSearch(provider.SearchInput{Text: "ps5", Domain: "vinted.fr"})
	_, err := p.Search(context.Background(), q)
	if !errors.Is(err, errSessionRejected) {
		t.Fatalf("expected errSessionRejected, got %v", err)
	}
	requests := len(fake.requests)
	var cool *httpx.CooldownError
	if _, err := p.Search(context.Background(), q); !errors.As(err, &cool) {
		t.Fatalf("a persistent 401 must pause Vinted, got %v", err)
	}
	if len(fake.requests) != requests {
		t.Fatal("no request may be sent while cooling down")
	}
}

func TestExpiredSessionIsReported(t *testing.T) {
	payload := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"exp":%d}`, time.Now().Add(-time.Hour).Unix())))
	fake := &fakeVinted{token: "header." + payload + ".signature"}
	p := newFakeProvider(t, fake)
	q, _ := p.ParseSearch(provider.SearchInput{Text: "ps5", Domain: "vinted.fr"})
	_, err := p.Search(context.Background(), q)
	if err == nil || !strings.Contains(err.Error(), "clock") {
		t.Fatalf("expected a clock hint, got %v", err)
	}
	var cool *httpx.CooldownError
	if _, err := p.Search(context.Background(), q); !errors.As(err, &cool) {
		t.Fatalf("an unusable session must pause Vinted, got %v", err)
	}
}

func TestFetchDescription(t *testing.T) {
	fake := &fakeVinted{}
	p := newFakeProvider(t, fake)
	desc, err := p.FetchDescription(context.Background(), model.Listing{URL: "https://www.vinted.fr/items/1-x", Title: "Hoodie"})
	if err != nil {
		t.Fatal(err)
	}
	if desc != wantDescription {
		t.Fatalf("unexpected description %q", desc)
	}
	if len(fake.requests) != 1 {
		t.Fatalf("a description costs exactly one request, got %v", fake.requests)
	}
}
