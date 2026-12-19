package catalog_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/yeixio/boxoffice/internal/catalog"
	"github.com/yeixio/boxoffice/internal/jobs"
	"github.com/yeixio/boxoffice/internal/store/storetest"
	"github.com/yeixio/boxoffice/internal/tmdb/tmdbtest"
)

// Scores: TMDB's alone without an OMDb key; IMDb's, Rotten Tomatoes' and
// Metacritic's with one, kept so a second look doesn't use up the key.
func TestScores(t *testing.T) {
	ctx := context.Background()
	st := storetest.Open(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	fake := tmdbtest.New(t)
	fake.Movies[603]["vote_average"] = 8.2
	var lookups atomic.Int32
	var limit atomic.Bool
	om := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lookups.Add(1)
		if limit.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"Response":"False","Error":"Request limit reached!"}`))
			return
		}
		switch r.URL.Query().Get("i") {
		case "tt0133093":
			w.Write([]byte(`{"imdbRating":"8.7","imdbVotes":"2,200,000","Metascore":"73","Ratings":[{"Source":"Rotten Tomatoes","Value":"83%"}],"Response":"True"}`))
		default:
			w.Write([]byte(`{"Response":"False","Error":"Incorrect IMDb ID."}`))
		}
	}))
	defer om.Close()
	cat := &catalog.Service{Store: st, Jobs: jobs.New(st, log), Log: log, EnvTMDBKey: tmdbtest.Key, TMDBBase: fake.URL, OMDbBase: om.URL + "/"}

	sc, err := cat.Scores(ctx, "movie", 603)
	if err != nil {
		t.Fatal(err)
	}
	if !sc.NeedsKey || sc.TMDB != 8.2 || sc.IMDb != 0 || sc.Links.IMDb != "https://www.imdb.com/title/tt0133093/" || sc.Links.TMDB != "https://www.themoviedb.org/movie/603" {
		t.Fatalf("without a key: %+v", sc)
	}

	if err := st.SetSetting(ctx, catalog.SettingOMDbKey, "k"); err != nil {
		t.Fatal(err)
	}
	sc, err = cat.Scores(ctx, "movie", 603)
	if err != nil {
		t.Fatal(err)
	}
	if sc.NeedsKey || sc.IMDb != 8.7 || sc.IMDbVotes != 2200000 || sc.RottenTomatoes != 83 || sc.Metacritic != 73 || sc.Problem != "" {
		t.Fatalf("with a key: %+v", sc)
	}
	if _, err := cat.Scores(ctx, "movie", 603); err != nil || lookups.Load() != 1 {
		t.Fatalf("second look asked OMDb again: %d lookups, %v", lookups.Load(), err)
	}

	// A show OMDb can't answer for today: TMDB's score, and why.
	limit.Store(true)
	sc, err = cat.Scores(ctx, "series", 95396)
	if err != nil {
		t.Fatal(err)
	}
	if sc.Problem == "" || sc.IMDb != 0 || sc.Links.TMDB != "https://www.themoviedb.org/tv/95396" {
		t.Fatalf("limit: %+v", sc)
	}
	if _, err := cat.Scores(ctx, "person", 1); err == nil {
		t.Fatal("a kind that isn't a title")
	}
}
