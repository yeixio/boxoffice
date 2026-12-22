package audible

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestFind(t *testing.T) {
	var nexusUp = true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("User-Agent"), "BoxOffice/") {
			t.Errorf("no User-Agent on %s", r.URL)
		}
		switch {
		case r.URL.Path == "/1.0/catalog/products":
			q := r.URL.Query()
			if q.Get("title") == "Nothing Like It" {
				fmt.Fprint(w, `{"products":[]}`)
				return
			}
			if q.Get("title") != "The Hobbit" || q.Get("author") != "J. R. R. Tolkien" || !strings.Contains(q.Get("response_groups"), "contributors") {
				t.Errorf("query %v", q)
			}
			// A podcast, a book by someone else, an abridged reading and
			// then the unabridged one.
			fmt.Fprint(w, `{"products":[
				{"asin":"P000000001","title":"The Hobbit","content_delivery_type":"PodcastParent","authors":[{"name":"J.R.R. Tolkien"}]},
				{"asin":"B000000002","title":"The Hobbit","authors":[{"name":"Someone Else"}],"narrators":[{"name":"X"}],"runtime_length_min":10},
				{"asin":"B000000003","title":"The Hobbit","format_type":"abridged","authors":[{"name":"J.R.R. Tolkien"}],"narrators":[{"name":"Martin Shaw"}],"runtime_length_min":180},
				{"asin":"B0099SQW94","title":"The Hobbit","format_type":"unabridged","authors":[{"name":"J.R.R. Tolkien"}],"narrators":[{"name":"Andy  Serkis"}],"runtime_length_min":600}
			]}`)
		case r.URL.Path == "/books/B0099SQW94":
			if r.URL.Query().Get("region") != "uk" {
				t.Errorf("region %q", r.URL.Query().Get("region"))
			}
			if !nexusUp {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			fmt.Fprint(w, `{"asin":"B0099SQW94","title":"The Hobbit","narrators":[{"name":"Andy Serkis"},{"name":"Full Cast"}],"runtimeLengthMin":611,"formatType":"unabridged"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := New("test")
	c.Audible, c.Audnexus, c.Region, c.Spacing = srv.URL, srv.URL, "uk", time.Millisecond
	ctx := context.Background()

	b, err := c.Find(ctx, "The Hobbit", "J. R. R. Tolkien")
	if err != nil {
		t.Fatal(err)
	}
	if b.ASIN != "B0099SQW94" || b.Minutes != 611 || strings.Join(b.Narrators, "|") != "Andy Serkis|Full Cast" || b.Abridged {
		t.Fatalf("got %+v", b)
	}

	// Audnexus down: Audible's own details stand.
	nexusUp = false
	if b, err = c.Find(ctx, "The Hobbit", "J. R. R. Tolkien"); err != nil || b.Minutes != 600 || strings.Join(b.Narrators, "|") != "Andy Serkis" {
		t.Fatalf("got %+v, %v", b, err)
	}

	if _, err := c.Find(ctx, "Nothing Like It", "Nobody"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err %v", err)
	}
}

func TestPick(t *testing.T) {
	ps := []product{
		{ASIN: "B1", Title: "Dune Messiah", Authors: []person{{"Frank Herbert"}}},
		{ASIN: "B2", Title: "Sapiens", Subtitle: "A Brief History of Humankind", Authors: []person{{"Yuval Noah Harari"}}},
		{ASIN: "B3", Title: "Dune", Authors: []person{{"Frank Herbert"}}},
	}
	for _, c := range []struct{ title, author, want string }{
		{"Dune", "Frank Herbert", "B3"},
		{"Sapiens: A Brief History of Humankind", "Yuval Harari", "B2"},
		{"Sapiens", "Yuval Noah Harari", "B2"},
		{"Dune", "Brian Herbert", ""},
		{"Children of Dune", "Frank Herbert", ""},
	} {
		p, ok := pick(ps, c.title, c.author)
		if got := map[bool]string{true: p.ASIN}[ok]; got != c.want {
			t.Errorf("%s by %s: %q, want %q", c.title, c.author, got, c.want)
		}
	}
}

func TestRegionOf(t *testing.T) {
	for in, want := range map[string]string{
		"https://api.audible.com": "us", "https://api.audible.co.uk": "uk", "https://api.audible.com.au": "au",
		"https://api.audible.de": "de", "https://api.audible.co.jp": "jp", "http://127.0.0.1:8080": "us",
	} {
		if got := RegionOf(in); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}
