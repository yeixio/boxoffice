package omdb

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func fake(t *testing.T) *Client {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Query().Get("apikey") {
		case "good":
		case "spent":
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"Response":"False","Error":"Request limit reached!"}`))
			return
		default:
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"Response":"False","Error":"Invalid API key!"}`))
			return
		}
		switch r.URL.Query().Get("i") {
		case "tt0111161":
			w.Write([]byte(`{"Title":"The Shawshank Redemption","imdbRating":"9.3","imdbVotes":"3,012,345","Metascore":"82",
				"Ratings":[{"Source":"Internet Movie Database","Value":"9.3/10"},{"Source":"Rotten Tomatoes","Value":"89%"},{"Source":"Metacritic","Value":"82/100"}],"Response":"True"}`))
		case "tt0903747":
			w.Write([]byte(`{"Title":"Breaking Bad","imdbRating":"9.5","imdbVotes":"2,100,000","Metascore":"N/A",
				"Ratings":[{"Source":"Internet Movie Database","Value":"9.5/10"}],"Response":"True"}`))
		default:
			w.Write([]byte(`{"Response":"False","Error":"Incorrect IMDb ID."}`))
		}
	}))
	t.Cleanup(srv.Close)
	c := New("good")
	c.Base = srv.URL + "/"
	return c
}

func TestScores(t *testing.T) {
	c := fake(t)
	ctx := context.Background()
	s, err := c.Scores(ctx, "tt0111161")
	if err != nil {
		t.Fatal(err)
	}
	if want := (Scores{IMDb: 9.3, IMDbVotes: 3012345, RottenTomatoes: 89, Metacritic: 82}); s != want {
		t.Fatalf("got %+v, want %+v", s, want)
	}
	s, err = c.Scores(ctx, "tt0903747")
	if err != nil || s != (Scores{IMDb: 9.5, IMDbVotes: 2100000}) {
		t.Fatalf("a show without critics' scores: %+v %v", s, err)
	}
	for _, id := range []string{"tt9999999", "", "nm0000001", "tt12ab"} {
		if s, err := c.Scores(ctx, id); err != nil || !s.Empty() {
			t.Fatalf("%q: want no scores and no error, got %+v %v", id, s, err)
		}
	}
}

func TestKeys(t *testing.T) {
	c := fake(t)
	ctx := context.Background()
	if err := c.Check(ctx); err != nil {
		t.Fatal(err)
	}
	c.Key = "wrong"
	if err := c.Check(ctx); !errors.Is(err, ErrKey) {
		t.Fatalf("bad key: %v", err)
	}
	c.Key = "spent"
	if _, err := c.Scores(ctx, "tt0111161"); !errors.Is(err, ErrLimit) {
		t.Fatalf("used up: %v", err)
	}
	c.Key = ""
	if _, err := c.Scores(ctx, "tt0111161"); !errors.Is(err, ErrNoKey) {
		t.Fatalf("no key: %v", err)
	}
}
