// Package audible looks audiobooks up: who reads them and how long they
// run. It finds a book in Audible's public catalogue by title and author,
// then asks Audnexus (https://audnex.us), a free, open-source service
// that keeps tidied copies of Audible's details, for that book's
// narrators and length, the same way Audiobookshelf does. When Audnexus
// can't answer, what Audible's own catalogue said stands.
//
// Neither needs a key. Both are asked one request at a time, a second
// apart.
package audible

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
)

// ErrNotFound means no audiobook of that title by that author was found.
var ErrNotFound = errors.New("no audiobook found")

// Client calls Audible's catalogue and Audnexus.
type Client struct {
	// Audible is Audible's catalogue API, https://api.audible.com, or a
	// test server. Another region's, such as https://api.audible.co.uk,
	// finds books sold there.
	Audible string
	// Region is the Audible region Audnexus is asked about: us, uk, ca,
	// au, de, fr, in, it, jp or es.
	Region string
	// Audnexus is https://api.audnex.us, a test server, or "" not to
	// ask it.
	Audnexus  string
	UserAgent string
	HTTP      *http.Client
	Spacing   time.Duration

	mu   sync.Mutex
	last time.Time
}

// New makes a client that names itself as Box Office of this version.
func New(version string) *Client {
	return &Client{
		Audible:   "https://api.audible.com",
		Region:    "us",
		Audnexus:  "https://api.audnex.us",
		UserAgent: "BoxOffice/" + version + " ( https://github.com/yeixio/boxoffice )",
		HTTP:      &http.Client{Timeout: 30 * time.Second},
		Spacing:   time.Second,
	}
}

// Book is an audiobook's details.
type Book struct {
	// ASIN is Audible's id for the audiobook, B002V0QK4C.
	ASIN      string   `json:"asin"`
	Title     string   `json:"title"`
	Narrators []string `json:"narrators"`
	// Minutes is how long it runs.
	Minutes int `json:"minutes"`
	// Abridged is a shortened reading.
	Abridged bool `json:"abridged,omitempty"`
}

func (c *Client) wait(ctx context.Context) error {
	c.mu.Lock()
	next := c.last.Add(c.Spacing)
	if now := time.Now(); next.Before(now) {
		next = now
	}
	c.last = next
	c.mu.Unlock()
	select {
	case <-time.After(time.Until(next)):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// errMissing is a 404 from either service.
var errMissing = errors.New("not there")

func (c *Client) get(ctx context.Context, name, u string, out any) error {
	for try := 0; ; try++ {
		if err := c.wait(ctx); err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
		if err != nil {
			return err
		}
		req.Header.Set("User-Agent", c.UserAgent)
		req.Header.Set("Accept", "application/json")
		res, err := c.HTTP.Do(req)
		if err != nil {
			return fmt.Errorf("couldn't reach %s: %w", name, err)
		}
		body, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
		res.Body.Close()
		if err != nil {
			return fmt.Errorf("couldn't read %s's answer: %w", name, err)
		}
		switch {
		case res.StatusCode == http.StatusTooManyRequests || res.StatusCode >= 500:
			if try == 0 {
				select {
				case <-time.After(3 * c.Spacing):
					continue
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return fmt.Errorf("%s is busy (HTTP %d); it's tried again later", name, res.StatusCode)
		case res.StatusCode == http.StatusNotFound:
			return errMissing
		case res.StatusCode >= 300:
			return fmt.Errorf("%s answered HTTP %d", name, res.StatusCode)
		}
		if err := json.Unmarshal(body, out); err != nil {
			return fmt.Errorf("%s's answer couldn't be read: %w", name, err)
		}
		return nil
	}
}

type person struct {
	Name string `json:"name"`
}

type product struct {
	ASIN       string   `json:"asin"`
	Title      string   `json:"title"`
	Subtitle   string   `json:"subtitle"`
	Authors    []person `json:"authors"`
	Narrators  []person `json:"narrators"`
	Runtime    int      `json:"runtime_length_min"`
	FormatType string   `json:"format_type"`
	// ContentDeliveryType is SinglePartBook, MultiPartBook, Podcast...
	DeliveryType string `json:"content_delivery_type"`
}

// Find looks an audiobook up by its title and author. Of the matches it
// takes the unabridged reading if there is one, then the one Audible
// lists first.
func (c *Client) Find(ctx context.Context, title, author string) (Book, error) {
	title, author = strings.TrimSpace(title), strings.TrimSpace(author)
	if title == "" {
		return Book{}, ErrNotFound
	}
	q := url.Values{
		"title":            {title},
		"author":           {author},
		"num_results":      {"10"},
		"products_sort_by": {"Relevance"},
		"response_groups":  {"contributors,product_attrs,product_desc"},
	}
	var found struct {
		Products []product `json:"products"`
	}
	err := c.get(ctx, "Audible", strings.TrimRight(c.Audible, "/")+"/1.0/catalog/products?"+q.Encode(), &found)
	if errors.Is(err, errMissing) {
		return Book{}, ErrNotFound
	}
	if err != nil {
		return Book{}, err
	}
	p, ok := pick(found.Products, title, author)
	if !ok {
		return Book{}, ErrNotFound
	}
	b := Book{ASIN: p.ASIN, Title: p.Title, Minutes: p.Runtime, Abridged: strings.EqualFold(p.FormatType, "abridged")}
	for _, n := range p.Narrators {
		b.Narrators = appendName(b.Narrators, n.Name)
	}
	// Audnexus has the narrators and length tidied; Audible's own stand
	// when it can't be reached or doesn't know the book.
	if c.Audnexus != "" {
		if nx, err := c.ByASIN(ctx, p.ASIN); err == nil {
			if len(nx.Narrators) > 0 {
				b.Narrators = nx.Narrators
			}
			if nx.Minutes > 0 {
				b.Minutes = nx.Minutes
			}
		}
	}
	return b, nil
}

// RegionOf is the Audnexus region of an Audible catalogue's address:
// https://api.audible.co.uk is uk. One it doesn't know is us.
func RegionOf(base string) string {
	u, err := url.Parse(base)
	if err != nil {
		return "us"
	}
	host := strings.ToLower(u.Hostname())
	for _, r := range []struct{ tld, region string }{
		{".co.uk", "uk"}, {".com.au", "au"}, {".co.jp", "jp"}, {".ca", "ca"}, {".de", "de"},
		{".fr", "fr"}, {".in", "in"}, {".it", "it"}, {".es", "es"},
	} {
		if strings.HasSuffix(host, r.tld) {
			return r.region
		}
	}
	return "us"
}

var reASIN = regexp.MustCompile(`^[0-9A-Z]{10}$`)

// IsASIN says whether s is an Audible ASIN, like B002V0QK4C.
func IsASIN(s string) bool { return reASIN.MatchString(s) }

// ByASIN asks Audnexus for one audiobook.
func (c *Client) ByASIN(ctx context.Context, asin string) (Book, error) {
	if !IsASIN(asin) {
		return Book{}, ErrNotFound
	}
	if c.Audnexus == "" {
		return Book{}, errors.New("Audnexus is turned off")
	}
	var nx struct {
		ASIN       string   `json:"asin"`
		Title      string   `json:"title"`
		Narrators  []person `json:"narrators"`
		Runtime    int      `json:"runtimeLengthMin"`
		FormatType string   `json:"formatType"`
	}
	u := strings.TrimRight(c.Audnexus, "/") + "/books/" + asin
	if c.Region != "" {
		u += "?" + url.Values{"region": {c.Region}}.Encode()
	}
	err := c.get(ctx, "Audnexus", u, &nx)
	if errors.Is(err, errMissing) {
		return Book{}, ErrNotFound
	}
	if err != nil {
		return Book{}, err
	}
	b := Book{ASIN: cmpOr(nx.ASIN, asin), Title: nx.Title, Minutes: nx.Runtime, Abridged: strings.EqualFold(nx.FormatType, "abridged")}
	for _, n := range nx.Narrators {
		b.Narrators = appendName(b.Narrators, n.Name)
	}
	return b, nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func appendName(list []string, name string) []string {
	name = strings.Join(strings.Fields(name), " ")
	if name == "" {
		return list
	}
	for _, n := range list {
		if strings.EqualFold(n, name) {
			return list
		}
	}
	return append(list, name)
}

// pick is the product that's this book by this author: its title the
// book's (or its title and subtitle together are), one
// of its authors the author, and not a podcast. The unabridged reading
// wins over an abridged one; otherwise Audible's order stands.
func pick(ps []product, title, author string) (product, bool) {
	want := fold(title)
	var best product
	found := false
	for _, p := range ps {
		if p.ASIN == "" || strings.EqualFold(p.DeliveryType, "Podcast") || strings.EqualFold(p.DeliveryType, "PodcastParent") {
			continue
		}
		t := fold(p.Title)
		if t != want && fold(p.Title+" "+p.Subtitle) != want {
			continue
		}
		if strings.TrimSpace(author) != "" && !byAuthor(p.Authors, author) {
			continue
		}
		abridged := strings.EqualFold(p.FormatType, "abridged")
		if !found || (strings.EqualFold(best.FormatType, "abridged") && !abridged) {
			best, found = p, true
		}
	}
	return best, found
}

// byAuthor says whether one of the authors is the one wanted, allowing
// for initials written with or without stops and spaces (J.R.R. Tolkien,
// J. R. R. Tolkien) and a middle name left out: the same last name and
// the same first letter will do.
func byAuthor(as []person, author string) bool {
	who := fold(author)
	for _, a := range as {
		if fold(a.Name) == who {
			return true
		}
		if f, l := initialAndLast(a.Name); l != "" {
			if wf, wl := initialAndLast(author); wl == l && wf == f {
				return true
			}
		}
	}
	return false
}

// initialAndLast are a name's first letter and folded last word.
func initialAndLast(name string) (string, string) {
	f := strings.Fields(strings.ReplaceAll(name, ".", ". "))
	if len(f) < 2 {
		return "", ""
	}
	first := fold(f[0])
	if first == "" {
		return "", ""
	}
	return string([]rune(first)[:1]), fold(f[len(f)-1])
}

// fold is a name or title for matching: lower case, letters and digits
// only, no "The" or "A" in front, and no "(Unabridged)" after.
func fold(s string) string {
	t := strings.ToLower(strings.TrimSpace(s))
	for _, the := range []string{"the ", "a ", "an "} {
		t = strings.TrimPrefix(t, the)
	}
	t = strings.TrimSuffix(strings.TrimSpace(strings.TrimSuffix(t, "(unabridged)")), ",")
	var b strings.Builder
	for _, r := range t {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}
