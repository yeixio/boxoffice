package catalog

import (
	"cmp"
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"

	"github.com/yeixio/boxoffice/internal/omdb"
	"github.com/yeixio/boxoffice/internal/tmdb"
)

// SettingOMDbKey is where an admin's OMDb key is kept. With one, titles
// show their IMDb, Rotten Tomatoes and Metacritic scores.
const SettingOMDbKey = "omdb_key"

// OMDb is a client with the current OMDb key, or nil when none is set.
func (s *Service) OMDb(ctx context.Context) *omdb.Client {
	key, _ := s.Store.Setting(ctx, SettingOMDbKey)
	key = cmp.Or(strings.TrimSpace(key), s.EnvOMDbKey)
	if key == "" {
		return nil
	}
	c := omdb.New(key)
	if s.OMDbBase != "" {
		c.Base = s.OMDbBase
	}
	if s.OMDbHTTP != nil {
		c.HTTP = s.OMDbHTTP
	}
	return c
}

// Scores are what critics and audiences gave a movie or show, on TMDB and,
// with an OMDb key, on IMDb, Rotten Tomatoes and Metacritic. Each link
// leads to the title's page there, or a search for it.
type Scores struct {
	omdb.Scores
	// TMDB is TMDB's users' average vote, out of 10.
	TMDB float64 `json:"tmdb,omitempty"`
	// IMDbID is the title's IMDb id, such as tt0111161.
	IMDbID string `json:"imdbId,omitempty"`
	Links  struct {
		TMDB           string `json:"tmdb"`
		IMDb           string `json:"imdb,omitempty"`
		RottenTomatoes string `json:"rottenTomatoes"`
		Metacritic     string `json:"metacritic"`
	} `json:"links"`
	// NeedsKey says there's no OMDb key, so only TMDB's score is known.
	NeedsKey bool `json:"needsKey,omitempty"`
	// Problem is why the other scores couldn't be had just now, such as
	// OMDb's daily limit.
	Problem string `json:"problem,omitempty"`
}

type scoreTitle struct {
	title, imdbID string
	rating        float64
}

// Scores are a title's (kind movie or series, by TMDB id) scores. TMDB's
// details and OMDb's scores are each kept a day, so a free OMDb key's
// 1,000 lookups a day go a long way; a failed OMDb lookup isn't kept.
func (s *Service) Scores(ctx context.Context, kind string, tmdbID int64) (Scores, error) {
	if kind != tmdb.KindMovie && kind != tmdb.KindSeries {
		return Scores{}, ErrNoKind
	}
	id := strconv.FormatInt(tmdbID, 10)
	t, err := cached(s, "scores-title:"+kind+":"+id, browseTTL, func() (scoreTitle, error) {
		c := s.TMDB(ctx)
		if kind == tmdb.KindMovie {
			m, err := c.Movie(ctx, tmdbID)
			return scoreTitle{m.Title, m.IMDBID, m.Rating}, err
		}
		sh, err := c.Show(ctx, tmdbID)
		return scoreTitle{sh.Title, sh.IMDBID, sh.Rating}, err
	})
	if err != nil {
		return Scores{}, err
	}
	out := Scores{TMDB: t.rating, IMDbID: t.imdbID}
	tmdbPath := "movie"
	if kind == tmdb.KindSeries {
		tmdbPath = "tv"
	}
	out.Links.TMDB = "https://www.themoviedb.org/" + tmdbPath + "/" + id
	if t.imdbID != "" {
		out.Links.IMDb = "https://www.imdb.com/title/" + url.PathEscape(t.imdbID) + "/"
	}
	// Neither site's page can be told from an IMDb id, so these search
	// for the title.
	out.Links.RottenTomatoes = "https://www.rottentomatoes.com/search?search=" + url.QueryEscape(t.title)
	out.Links.Metacritic = "https://www.metacritic.com/search/" + url.PathEscape(t.title) + "/"

	c := s.OMDb(ctx)
	if c == nil {
		out.NeedsKey = true
		return out, nil
	}
	if t.imdbID == "" {
		return out, nil
	}
	sc, err := cached(s, "scores-omdb:"+t.imdbID, browseTTL, func() (omdb.Scores, error) {
		return c.Scores(ctx, t.imdbID)
	})
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return out, err
		}
		s.Log.Warn("couldn't get scores from OMDb", "imdb", t.imdbID, "err", err)
		out.Problem = err.Error()
		return out, nil
	}
	out.Scores = sc
	return out, nil
}
