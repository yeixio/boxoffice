// Package omdb looks a title's scores up on the OMDb API: its IMDb rating,
// its Rotten Tomatoes Tomatometer and its Metascore from Metacritic. None
// of the three offers an API of its own for this; OMDb gathers them by
// IMDb id. A free key (https://www.omdbapi.com/apikey.aspx) allows 1,000
// lookups a day.
package omdb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ErrNoKey means no OMDb key is set.
var ErrNoKey = errors.New("add an OMDb API key under Settings → Connections to see IMDb, Rotten Tomatoes and Metacritic scores")

// ErrKey means OMDb didn't accept the key.
var ErrKey = errors.New("OMDb didn't accept the API key; check it, and that you opened the link in OMDb's email to turn it on")

// ErrLimit means the key's lookups for the day are used up.
var ErrLimit = errors.New("OMDb's daily limit for this key is used up; scores come back tomorrow")

// Client calls the OMDb API.
type Client struct {
	Key  string
	Base string // https://www.omdbapi.com/, or a test server
	HTTP *http.Client
}

// New is a client with a key.
func New(key string) *Client {
	return &Client{Key: strings.TrimSpace(key), Base: "https://www.omdbapi.com/", HTTP: &http.Client{Timeout: 10 * time.Second}}
}

// Scores are what critics and audiences gave a title. A zero means that
// site has no score for it.
type Scores struct {
	// IMDb is the IMDb users' rating, out of 10, from IMDbVotes votes.
	IMDb      float64 `json:"imdb,omitempty"`
	IMDbVotes int     `json:"imdbVotes,omitempty"`
	// RottenTomatoes is the Tomatometer: the share of critics' reviews
	// that are positive, in percent.
	RottenTomatoes int `json:"rottenTomatoes,omitempty"`
	// Metacritic is the Metascore, a weighted average of critics'
	// reviews out of 100.
	Metacritic int `json:"metacritic,omitempty"`
}

// Empty says no site has a score.
func (s Scores) Empty() bool {
	return s.IMDb == 0 && s.RottenTomatoes == 0 && s.Metacritic == 0
}

type apiTitle struct {
	Response   string `json:"Response"`
	Error      string `json:"Error"`
	IMDbRating string `json:"imdbRating"`
	IMDbVotes  string `json:"imdbVotes"`
	Metascore  string `json:"Metascore"`
	Ratings    []struct {
		Source string `json:"Source"`
		Value  string `json:"Value"`
	} `json:"Ratings"`
}

func (c *Client) get(ctx context.Context, q url.Values) (apiTitle, error) {
	var t apiTitle
	if c == nil || c.Key == "" {
		return t, ErrNoKey
	}
	q.Set("apikey", c.Key)
	req, err := http.NewRequestWithContext(ctx, "GET", c.Base+"?"+q.Encode(), nil)
	if err != nil {
		return t, err
	}
	req.Header.Set("Accept", "application/json")
	res, err := c.HTTP.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // keeps the key out of the message
		}
		return t, fmt.Errorf("couldn't reach OMDb: %w", err)
	}
	defer res.Body.Close()
	// OMDb answers 401 for a bad key and for a used-up one, and says which
	// in the body.
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&t); err != nil && res.StatusCode < 300 {
		return t, fmt.Errorf("OMDb's answer couldn't be read: %w", err)
	}
	msg := strings.ToLower(t.Error)
	switch {
	case strings.Contains(msg, "limit"):
		return t, ErrLimit
	case res.StatusCode == http.StatusUnauthorized || strings.Contains(msg, "api key"):
		return t, ErrKey
	case res.StatusCode >= 300:
		return t, fmt.Errorf("OMDb answered HTTP %d", res.StatusCode)
	}
	return t, nil
}

// Check says whether the key works, by looking one well-known title up.
func (c *Client) Check(ctx context.Context) error {
	_, err := c.get(ctx, url.Values{"i": {"tt0111161"}})
	return err
}

// Scores are an IMDb title's (such as tt0111161) scores. A title OMDb
// doesn't know has none, which isn't an error.
func (c *Client) Scores(ctx context.Context, imdbID string) (Scores, error) {
	imdbID = strings.TrimSpace(imdbID)
	if !validID(imdbID) {
		return Scores{}, nil
	}
	t, err := c.get(ctx, url.Values{"i": {imdbID}})
	if err != nil {
		return Scores{}, err
	}
	if !strings.EqualFold(t.Response, "true") {
		return Scores{}, nil
	}
	s := Scores{IMDb: decimal(t.IMDbRating), IMDbVotes: int(decimal(strings.ReplaceAll(t.IMDbVotes, ",", ""))), Metacritic: int(decimal(t.Metascore))}
	for _, r := range t.Ratings {
		v := strings.TrimSpace(r.Value)
		switch r.Source {
		case "Rotten Tomatoes":
			s.RottenTomatoes = int(decimal(strings.TrimSuffix(v, "%")))
		case "Metacritic":
			if s.Metacritic == 0 {
				s.Metacritic = int(decimal(strings.TrimSuffix(v, "/100")))
			}
		case "Internet Movie Database":
			if s.IMDb == 0 {
				s.IMDb = decimal(strings.TrimSuffix(v, "/10"))
			}
		}
	}
	return s, nil
}

// decimal reads a number, or 0 for OMDb's "N/A".
func decimal(v string) float64 {
	f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	if err != nil || f < 0 {
		return 0
	}
	return f
}

// validID says id looks like an IMDb title id: tt and digits.
func validID(id string) bool {
	rest, ok := strings.CutPrefix(id, "tt")
	if !ok || len(rest) < 5 {
		return false
	}
	for _, r := range rest {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
