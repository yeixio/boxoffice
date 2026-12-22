package search

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/yeixio/boxoffice/internal/catalog"
	"github.com/yeixio/boxoffice/internal/downloader"
	"github.com/yeixio/boxoffice/internal/jobs"
	"github.com/yeixio/boxoffice/internal/namefix"
	"github.com/yeixio/boxoffice/internal/quality"
	"github.com/yeixio/boxoffice/internal/store"
	"github.com/yeixio/boxoffice/internal/torrent"
)

// Service searches the indexers for titles on the wanted list.
type Service struct {
	Store  *store.Store
	Engine *downloader.Engine
	Client *Client
	Log    *slog.Logger

	mu    sync.Mutex
	found map[string]cached // releases shown in a search, by key, to grab by hand
	rss   rssState
	// absolute is shows' episodes numbered straight through (anime).
	absolute map[int64]absoluteCache
	// places is the places shows' chosen episode orders give out.
	places map[int64]placesCache
	// shows is shows' episodes, for reading releases named by date.
	shows map[int64]episodesCache
	// regrabMu keeps two replacements from both taking the day's last room.
	regrabMu sync.Mutex
	// tset is the torrent settings, read now and then.
	tset   downloader.TorrentSettings
	tsetAt time.Time
}

// torrents is the torrent settings, read again every few seconds.
func (s *Service) torrents() downloader.TorrentSettings {
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Since(s.tsetAt) > 5*time.Second && s.Store != nil {
		if ts, err := downloader.LoadTorrentSettings(context.Background(), s.Store); err == nil {
			s.tset, s.tsetAt = ts, time.Now()
		}
	}
	return s.tset
}

// torrentWhyNot says why a torrent release can't be taken, or "": torrents
// are off, they keep to a VPN and none is connected, or too few people
// share it.
func (s *Service) torrentWhyNot(r Release) string {
	if !r.IsTorrent() {
		return ""
	}
	ts := s.torrents()
	switch {
	case !ts.Enabled:
		return "torrent downloads are off; turn them on in Settings, under Downloads"
	case s.Engine != nil && s.Engine.TorrentVPNProblem(ts) != "":
		return "torrents wait for a VPN: " + s.Engine.TorrentVPNProblem(ts)
	case r.Seeders < ts.MinSeeders:
		if r.Seeders == 0 {
			return "nobody is sharing it whole (no seeders)"
		}
		return fmt.Sprintf("only %d %s sharing it whole, and the settings ask for %d", r.Seeders, plural(r.Seeders, "person is", "people are"), ts.MinSeeders)
	}
	return ""
}

type cached struct {
	c       Candidate
	expires time.Time
}

// Register runs the search jobs the catalog queues.
func (s *Service) Register(r *jobs.Runner) {
	r.Handle(catalog.JobSearchMovie, s.jobMovie)
	r.Handle(catalog.JobSearchSeries, s.jobSeries)
	r.Handle(catalog.JobSearchEpisode, s.jobEpisode)
	r.Handle(JobSearchWanted, s.jobWanted)
	r.Handle(JobSearchAsked, s.jobAsked)
	r.Handle(JobSearchBook, s.jobBook)
	r.Handle(JobSearchAlbum, s.jobAlbum)
	r.Handle(JobSearchGame, s.jobGame)
}

// Candidate is a release and what Box Office makes of it for a title.
type Candidate struct {
	Release
	Key        string   `json:"key"` // to grab it
	Quality    int      `json:"quality"`
	Accepted   bool     `json:"accepted"`
	Rejections []string `json:"rejections,omitempty"`
	// Pack is a whole season in one release; Episodes are the episode
	// numbers a release holds, as its name gives them.
	Pack     bool  `json:"pack,omitempty"`
	Episodes []int `json:"episodes,omitempty"`
	// Edition is the movie edition its name says it is (Director's Cut,
	// say), or "".
	Edition string `json:"edition,omitempty"`

	// Format is a book or album release's format as its name gives it:
	// EPUB, M4B, FLAC.
	Format string `json:"format,omitempty"`

	// Fix is how a release that fixes the copy there says so (PROPER,
	// REPACK, REAL, v2): it's taken in that copy's place at its quality.
	Fix string `json:"fix,omitempty"`

	// NewUntil is, for a release too new to grab by itself (the minimum
	// release age), when it's old enough; set only while a person is
	// looking at the list (Browsing), which a grab by hand doesn't wait for.
	NewUntil time.Time `json:"newUntil,omitzero"`

	// Preferred and Avoided are the words in its name the profile's
	// release preferences prefer and avoid: among releases of the same
	// quality, more preferred words come first and an avoided one last.
	Preferred []string `json:"preferred,omitempty"`
	Avoided   []string `json:"avoided,omitempty"`

	mode       string // how an edition asked for goes in: replace or alongside
	kind       string
	titleID    int64
	episodes   []int64
	priority   int
	formatRank int
	protoRank  int // 1 for Usenet, when it's preferred to torrents
	langRank   int // 1 when its name says it's in the language asked for
	fitRank    int // for a replacement, how near it is to the copy's quality (quality.ReplacementFit)
	prefRank   int // how the profile's release preferences score its name (quality.PrefMatch.Score)
	fix        bool
	held       bool // too new to grab yet, and held back until it isn't (holdYoung)
}

// Results are a search's releases, best first, and the indexers that
// couldn't be asked.
type Results struct {
	Releases []Candidate `json:"releases"`
	Errors   []string    `json:"errors,omitempty"`
	Searched int         `json:"searched"` // indexers asked
}

// MarshalJSON sends no releases as an empty list, never null, so the web
// page can count them.
func (r Results) MarshalJSON() ([]byte, error) {
	type plain Results
	if r.Releases == nil {
		r.Releases = []Candidate{}
	}
	return json.Marshal(plain(r))
}

// ErrNoIndexers means there's nowhere to search.
var ErrNoIndexers = errors.New("there are no indexers to search; add one in Settings")

func (s *Service) indexers(ctx context.Context) ([]store.Indexer, []string, error) {
	all, err := s.Store.Indexers(ctx)
	if err != nil {
		return nil, nil, err
	}
	sts, err := s.Store.IndexerStatuses(ctx)
	if err != nil {
		return nil, nil, err
	}
	now := time.Now()
	var use []store.Indexer
	var notes []string
	for _, ix := range all {
		switch {
		case !ix.EnableSearch:
		case ix.Protocol == store.ProtocolTorrent && !s.torrents().Enabled:
		case ix.Protocol != "usenet" && ix.Protocol != store.ProtocolTorrent:
		case ix.APIKey == "" && ix.MissingSecret:
			notes = append(notes, fmt.Sprintf("%s needs its API key; add it in Settings", ix.Name))
		case sts[ix.ID].Resting(now):
			notes = append(notes, restingNote(ix, sts[ix.ID]))
		default:
			use = append(use, ix)
		}
	}
	if len(use) == 0 && len(notes) == 0 {
		return nil, nil, ErrNoIndexers
	}
	return use, notes, nil
}

func cats(ix store.Indexer, lo, hi, def int) []int {
	var out []int
	for _, c := range ix.Categories {
		if c >= lo && c <= hi {
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		out = []int{def}
	}
	return out
}

func (s *Service) logger() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.New(slog.DiscardHandler)
}

// logResults says, at debug level, what a search found and why each
// release was or wasn't taken, so "why didn't it grab X" can be answered
// from the log.
func (s *Service) logResults(what string, res Results) {
	log := s.logger()
	if !log.Enabled(context.Background(), slog.LevelDebug) {
		return
	}
	accepted := 0
	for _, c := range res.Releases {
		if c.Accepted {
			accepted++
		}
	}
	log.Debug("search finished", "for", what, "indexers", res.Searched, "releases", len(res.Releases), "accepted", accepted,
		"errors", strings.Join(res.Errors, "; "))
	for i, c := range res.Releases {
		if i == 25 {
			log.Debug("search: more releases not listed", "for", what, "count", len(res.Releases)-i)
			break
		}
		q, _ := quality.ByID(c.Quality)
		log.Debug("search: release", "for", what, "rank", i+1, "release", c.Title, "indexer", c.Indexer, "quality", q.Name,
			"size", c.Size, "accepted", c.Accepted, "why not", strings.Join(c.Rejections, "; "))
	}
}

// ask asks every indexer at once.
func (s *Service) ask(ctx context.Context, query func(store.Indexer) Query) ([]Release, []string, int, error) {
	list, notes, err := s.indexers(ctx)
	if err != nil {
		return nil, nil, 0, err
	}
	var mu sync.Mutex
	var out []Release
	var wg sync.WaitGroup
	for _, ix := range list {
		wg.Add(1)
		go func() {
			defer wg.Done()
			q := query(ix)
			start := time.Now()
			rs, err := s.query(ctx, ix, q)
			took := time.Since(start).Round(time.Millisecond).String()
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				s.logger().Warn("indexer search failed", "indexer", ix.Name, "type", q.Type, "took", took, "err", err)
				notes = append(notes, err.Error())
				return
			}
			s.logger().Debug("indexer searched", "indexer", ix.Name, "type", q.Type, "text", q.Text, "imdb", q.IMDBID,
				"tmdb", q.TMDBID, "tvdb", q.TVDBID, "season", q.Season, "episode", q.Episode, "cats", fmt.Sprint(q.Cats),
				"releases", len(rs), "took", took)
			for i := range rs {
				rs[i].Protocol = ix.Protocol
			}
			out = append(out, rs...)
		}()
	}
	wg.Wait()
	return out, notes, len(list), nil
}

// ---- movies ----

// Movie searches for a movie and judges each release.
func (s *Service) Movie(ctx context.Context, id int64) (Results, error) {
	return s.MovieFor(ctx, id, Ask{})
}

// MovieFor searches for a movie as asked: another edition of it, a
// better or replacement copy, or its second copy (see Ask). With nothing
// asked it follows what was asked before and is still wanted
// (store.TitleWant), and the profile.
func (s *Service) MovieFor(ctx context.Context, id int64, ask Ask) (Results, error) {
	m, err := s.Store.Movie(ctx, id)
	if err != nil {
		return Results{}, err
	}
	out, rs, err := s.movieReleases(ctx, m)
	if err != nil {
		return Results{}, err
	}
	if err := s.judgeMovie(ctx, m, rs, ask, &out); err != nil {
		return Results{}, err
	}
	s.markSearched(ctx, "movie", m.ID, out)
	return out, nil
}

// movieBoth searches for a movie once and judges what was found for its
// copy and, when it keeps a second copy, for that one too (second is nil
// when it doesn't).
func (s *Service) movieBoth(ctx context.Context, id int64) (first Results, second *Results, err error) {
	m, err := s.Store.Movie(ctx, id)
	if err != nil {
		return Results{}, nil, err
	}
	first, rs, err := s.movieReleases(ctx, m)
	if err != nil {
		return Results{}, nil, err
	}
	if m.SecondProfileID != 0 {
		second = &Results{Errors: first.Errors, Searched: first.Searched}
		if err := s.judgeMovie(ctx, m, rs, Ask{Mode: ModeSecond}, second); err != nil {
			return Results{}, nil, err
		}
	}
	if err := s.judgeMovie(ctx, m, rs, Ask{}, &first); err != nil {
		return Results{}, nil, err
	}
	found := first
	if second != nil {
		found.Releases = append(slices.Clone(first.Releases), second.Releases...)
	}
	s.markSearched(ctx, "movie", m.ID, found)
	return first, second, nil
}

// movieReleases asks the indexers for a movie's releases.
func (s *Service) movieReleases(ctx context.Context, m store.Movie) (Results, []Release, error) {
	if err := s.Store.CheckUnlocked(ctx, "movie", m.ID); err != nil {
		return Results{}, nil, err
	}
	rs, notes, n, err := s.ask(ctx, func(ix store.Indexer) Query {
		q := Query{Type: "movie", TMDBID: m.TMDBID, Cats: cats(ix, 2000, 2999, 2000)}
		if m.IMDBID != "" {
			q.IMDBID = m.IMDBID
		} else {
			q.Text = fmt.Sprintf("%s %d", searchText(m.Title), m.Year)
		}
		return q
	})
	return Results{Errors: notes, Searched: n}, rs, err
}

// judgeMovie judges a movie's releases as asked, best first, into out.
func (s *Service) judgeMovie(ctx context.Context, m store.Movie, rs []Release, ask Ask, out *Results) error {
	blocked, err := s.blocked(ctx, "movie", m.ID)
	if err != nil {
		return err
	}
	what := fmt.Sprintf("%s (%d)", m.Title, m.Year)
	if ask.Mode == ModeSecond {
		p, err := s.profile(ctx, m.SecondProfileID)
		if err != nil {
			return err
		}
		for _, r := range rs {
			c := s.judgeSecond(ctx, r, m, p, blocked)
			if y := releaseYear(r.Title); y > 0 && m.Year > 0 && (y < m.Year-1 || y > m.Year+1) {
				c.reject(fmt.Sprintf("it's from %d, and the movie's from %d", y, m.Year))
			}
			if m.IMDBID == "" && !titleMatches(r.Title, m.Title) {
				c.reject("its name doesn't match the movie's")
			}
			out.Releases = append(out.Releases, c)
		}
		s.rank(ctx, out)
		s.logResults(what+", second copy", *out)
		return nil
	}
	p, err := s.profile(ctx, m.ProfileID)
	if err != nil {
		return err
	}
	has, have := m.File != nil, 0
	if has {
		have = m.File.Quality
	}
	tw, err := s.Store.TitleWant(ctx, "movie", m.ID)
	if err != nil {
		return err
	}
	ask = ask.with(tw)
	p, has = ask.profile(p, has)
	same := s.replaceSameQuality(ctx)
	var fixes *fixCheck
	if has && ask.Mode == "" {
		fixes = s.fixes(ctx, m.File, 0, 0)
	}
	for _, r := range rs {
		fix := fixes.of(r)
		c := s.judge(ctx, r, p, has && !fix, have, blocked)
		c.kind, c.titleID, c.mode = "movie", m.ID, ask.Mode
		c.sized(p, m.Runtime)
		if fix {
			markFix(&c)
		}
		if ask.Edition != "" && !quality.SameEdition(c.Edition, ask.Edition) {
			c.reject("it isn't the " + ask.Edition + " edition")
		}
		if y := releaseYear(r.Title); y > 0 && m.Year > 0 && (y < m.Year-1 || y > m.Year+1) {
			c.reject(fmt.Sprintf("it's from %d, and the movie's from %d", y, m.Year))
		}
		if m.IMDBID == "" && !titleMatches(r.Title, m.Title) {
			c.reject("its name doesn't match the movie's")
		}
		ask.judgeLanguage(&c)
		ask.judgeReplacement(&c, have, same)
		out.Releases = append(out.Releases, c)
	}
	s.rank(ctx, out)
	s.logResults(what, *out)
	return nil
}

// judgeSecond judges a release for a movie's second copy, against that
// copy's profile p. One of the first copy's quality isn't taken: the two
// are kept to be different.
func (s *Service) judgeSecond(ctx context.Context, r Release, m store.Movie, p quality.Profile, blocked map[string]bool) Candidate {
	has, have := m.Second != nil, 0
	if has {
		have = m.Second.Quality
	}
	c := s.judge(ctx, r, p, has, have, blocked)
	c.kind, c.titleID, c.mode = "movie", m.ID, ModeSecond
	// Its own key, so a release shown for the first copy isn't grabbed by
	// hand into the second one's place.
	c.Key += "2"
	c.sized(p, m.Runtime)
	if m.File != nil && c.Quality == m.File.Quality {
		q, _ := quality.ByID(c.Quality)
		c.reject(fmt.Sprintf("the first copy is %s already", q.Name))
	}
	return c
}

// ---- episodes ----

// Episode searches for one episode.
func (s *Service) Episode(ctx context.Context, id int64) (Results, error) {
	return s.EpisodeFor(ctx, id, Ask{})
}

// EpisodeFor searches for one episode as asked: a better or replacement
// copy (see Ask). Episodes have no editions.
func (s *Service) EpisodeFor(ctx context.Context, id int64, ask Ask) (Results, error) {
	e, err := s.episode(ctx, id)
	if err != nil {
		return Results{}, err
	}
	t, err := s.Store.Series(ctx, e.SeriesID)
	if err != nil {
		return Results{}, err
	}
	if err := s.Store.CheckUnlocked(ctx, "series", t.ID); err != nil {
		return Results{}, err
	}
	// Asked for by its place in the episode order the show's releases
	// follow, when they follow another than the one it aired in.
	in := s.inOrder(ctx, t, []store.Episode{e})[0]
	if in.Season < 0 {
		return Results{}, errors.New("the episode order chosen for the show doesn't list this episode, and gives its number to another")
	}
	rs, notes, n, err := s.ask(ctx, func(ix store.Indexer) Query {
		q := Query{Type: "tvsearch", Season: in.Season, Episode: in.Number, Cats: cats(ix, 5000, 5999, 5000)}
		if t.TVDBID > 0 {
			q.TVDBID = t.TVDBID
		} else {
			q.Text = searchText(t.Title)
		}
		return q
	})
	if err != nil {
		return Results{}, err
	}
	p, err := s.showProfile(ctx, t)
	if err != nil {
		return Results{}, err
	}
	blocked, err := s.blocked(ctx, "series", t.ID)
	if err != nil {
		return Results{}, err
	}
	if isSecond(ctx) {
		// What was asked of the episode's first copy (a better one, a
		// replacement) isn't asked of its second.
		ask = Ask{}
	} else {
		tw, err := s.Store.TitleWant(ctx, "episode", e.ID)
		if err != nil {
			return Results{}, err
		}
		ask = ask.with(tw)
	}
	ask.Edition, ask.Mode = "", ""
	have := 0
	if e.File != nil {
		have = e.File.Quality
	}
	var has bool
	if p, has = ask.profile(p, e.File != nil); !has {
		e.File = nil
	}
	same := s.replaceSameQuality(ctx)
	var fixes *fixCheck
	if !isSecond(ctx) {
		fixes = s.fixes(ctx, e.File, in.Season, in.Number)
	}
	out := Results{Errors: notes, Searched: n}
	seen := map[string]bool{}
	judge := func(rs []Release, byID bool) {
		for _, r := range rs {
			if seen[key(r)] {
				continue
			}
			seen[key(r)] = true
			ep := e
			fix := fixes.of(r)
			if fix {
				ep.File = nil // judged as if it weren't there: the fix takes its place
			}
			c := s.judgeEpisodes(ctx, r, t, p, []store.Episode{ep}, blocked, false, byID)
			if fix {
				markFix(&c)
			}
			ask.judgeLanguage(&c)
			ask.judgeReplacement(&c, have, same)
			out.Releases = append(out.Releases, c)
		}
	}
	judge(rs, true)
	if s.daily(ctx, e) {
		// A daily show's releases are named by the day they aired, and
		// indexers file them that way: ask by the day too.
		more, notes, _, err := s.ask(ctx, func(ix store.Indexer) Query {
			q := Query{Type: "tvsearch", Season: e.AirDate.UTC().Year(), Day: e.AirDate.UTC().Format("01/02"), Cats: cats(ix, 5000, 5999, 5000)}
			if t.TVDBID > 0 {
				q.TVDBID = t.TVDBID
			} else {
				q.Text = searchText(t.Title)
			}
			return q
		})
		if err != nil {
			out.Errors = append(out.Errors, err.Error())
		} else {
			out.Errors = append(out.Errors, notes...)
			judge(more, true)
		}
	}
	if n := s.absoluteNumber(ctx, t, e); n > 0 {
		// Anime is mostly posted as "Show - 137", which a search by season
		// and episode misses: ask for it by name and number too.
		more, notes, _, err := s.ask(ctx, func(ix store.Indexer) Query {
			return Query{Type: "search", Text: fmt.Sprintf("%s %02d", searchText(t.Title), n), Cats: cats(ix, 5000, 5999, 5000)}
		})
		if err != nil {
			out.Errors = append(out.Errors, err.Error())
		} else {
			out.Errors = append(out.Errors, notes...)
			judge(more, false)
		}
	}
	s.rank(ctx, &out)
	s.markSearched(ctx, "episode", e.ID, out)
	s.logResults(fmt.Sprintf("%s S%02dE%02d", t.Title, e.Season, e.Number), out)
	return out, nil
}

// absoluteNumber is an episode's number counted straight through the
// show, when the show's releases are numbered that way; 0 otherwise, and
// for specials.
func (s *Service) absoluteNumber(ctx context.Context, t store.Series, e store.Episode) int {
	if t.Numbering != store.NumberingAbsolute || e.Season == 0 {
		return 0
	}
	for n, have := range s.absoluteNumbers(ctx, t.ID) {
		if have.ID == e.ID {
			return n
		}
	}
	return 0
}

// markSearched notes the search and whether it found something to take,
// so automatic searches take turns and wait longer for what isn't out.
func (s *Service) markSearched(ctx context.Context, kind string, id int64, res Results) {
	if res.Searched == 0 {
		return
	}
	found := slices.ContainsFunc(res.Releases, func(c Candidate) bool { return c.Accepted || c.held })
	if err := s.Store.MarkSearched(ctx, kind, id, found); err != nil {
		s.logger().Warn("couldn't note a search", "kind", kind, "id", id, "err", err)
	}
}

// ---- judging ----

func (c *Candidate) reject(why string) {
	c.Accepted = false
	c.Rejections = append(c.Rejections, why)
}

// sized turns a release down when it's bigger or smaller, for minutes of
// running time, than the profile's size limits allow.
func (c *Candidate) sized(p quality.Profile, minutes int) {
	if why := p.SizeProblem(c.Title, c.Size, minutes); why != "" {
		c.reject(why)
	}
}

func (s *Service) profile(ctx context.Context, id int) (quality.Profile, error) {
	ps, err := s.Store.Profiles(ctx)
	if err != nil {
		return quality.Profile{}, err
	}
	for _, p := range ps {
		if p.ID == id {
			return p, nil
		}
	}
	return quality.Profile{}, fmt.Errorf("the title's quality profile is gone")
}

func (s *Service) blocked(ctx context.Context, kind string, titleID int64) (map[string]bool, error) {
	list, err := s.Store.BlockedFor(ctx, kind, titleID)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, b := range list {
		out[strings.ToLower(b.SourceTitle)] = true
	}
	return out, nil
}

func (s *Service) judge(ctx context.Context, r Release, p quality.Profile, has bool, have int, blocked map[string]bool) Candidate {
	q := quality.Parse(r.Title)
	c := Candidate{Release: r, Quality: q.ID, Accepted: true, Edition: quality.Edition(r.Title)}
	c.Key = key(r)
	if why := s.torrentWhyNot(r); why != "" {
		c.reject(why)
	}
	if blocked[strings.ToLower(r.Title)] {
		c.reject("it's on the blocklist")
	}
	if lockedNoPassword(r) {
		c.reject(whyLocked)
	}
	if !p.Accepts(q.ID) {
		c.reject(fmt.Sprintf("the %s profile doesn't take %s", p.Name, q.Name))
	} else if !p.Wants(has, have, q.ID) {
		hq, _ := quality.ByID(have)
		c.reject(fmt.Sprintf("there's a %s copy already", hq.Name))
	}
	if m := p.Prefs.Judge(r.Title); m.Never != "" {
		c.reject(fmt.Sprintf("its name has %q, which the %s profile never takes", m.Never, p.Name))
	} else {
		c.Preferred, c.Avoided, c.prefRank = m.Preferred, m.Avoided, m.Score()
	}
	return c
}

// rePasswordInName is a password given in a release's name, as
// "name{{password}}"; the downloader takes it from there.
var rePasswordInName = regexp.MustCompile(`\{\{.+\}\}\s*$`)

const whyLocked = "the indexer says it's locked with a password, and gives no password"

// lockedNoPassword says whether the indexer says a release is locked with
// a password and doesn't give one, so it could never be unpacked.
func lockedNoPassword(r Release) bool {
	return r.Locked && r.Password == "" && !rePasswordInName.MatchString(r.Title)
}

func key(r Release) string {
	h := sha256.Sum256([]byte(strconv.FormatInt(r.IndexerID, 10) + "\x00" + r.GUID))
	return hex.EncodeToString(h[:12])
}

// rank puts the best first: accepted, then quality, the profile's release
// preferences, the indexer's priority, how many grabbed it, and newest.
func (s *Service) rank(ctx context.Context, out *Results) {
	pri := map[int64]int{}
	if list, err := s.Store.Indexers(ctx); err == nil {
		for _, ix := range list {
			pri[ix.ID] = ix.Priority
		}
	}
	// The same release from two indexers is shown once.
	seen := map[string]bool{}
	out.Releases = slices.DeleteFunc(out.Releases, func(c Candidate) bool {
		k := strings.ToLower(c.Title) + "\x00" + strconv.FormatInt(c.Size/(1<<20), 10) + "\x00" + c.mode
		if seen[k] {
			return true
		}
		seen[k] = true
		return false
	})
	usenetFirst := s.torrents().PreferUsenet
	for i := range out.Releases {
		out.Releases[i].priority = pri[out.Releases[i].IndexerID]
		if usenetFirst && !out.Releases[i].IsTorrent() {
			out.Releases[i].protoRank = 1
		}
	}
	s.holdYoung(ctx, out)
	slices.SortStableFunc(out.Releases, func(a, b Candidate) int {
		switch {
		case a.Accepted != b.Accepted:
			if a.Accepted {
				return -1
			}
			return 1
		case a.langRank != b.langRank:
			return b.langRank - a.langRank
		case a.fitRank != b.fitRank:
			return b.fitRank - a.fitRank
		case a.Quality != b.Quality:
			return quality.Rank(b.Quality) - quality.Rank(a.Quality)
		case a.prefRank != b.prefRank:
			return b.prefRank - a.prefRank
		case a.formatRank != b.formatRank:
			return b.formatRank - a.formatRank
		case a.protoRank != b.protoRank:
			return b.protoRank - a.protoRank
		case a.priority != b.priority:
			return a.priority - b.priority
		case a.IsTorrent() && b.IsTorrent() && a.Seeders != b.Seeders:
			// Of two torrents, the one more people share comes faster.
			return b.Seeders - a.Seeders
		case a.Grabs != b.Grabs:
			return b.Grabs - a.Grabs
		}
		return b.PublishedAt.Compare(a.PublishedAt)
	})
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.found == nil {
		s.found = map[string]cached{}
	}
	now := time.Now()
	for k, c := range s.found {
		if now.After(c.expires) {
			delete(s.found, k)
		}
	}
	for _, c := range out.Releases {
		s.found[c.Key] = cached{c, now.Add(time.Hour)}
	}
}

var (
	reYear    = regexp.MustCompile(`(?:^|[ ._(\[-])((?:19|20)\d\d)(?:$|[ ._)\]-])`)
	reEpisode = regexp.MustCompile(`(?i)\bS(\d{1,2})[ ._-]?((?:E\d{1,3}[ ._-]?)*)\b`)
	reEpNum   = regexp.MustCompile(`(?i)E(\d{1,3})`)
	reNonWord = regexp.MustCompile(`[^a-z0-9]+`)
)

func releaseYear(title string) int {
	m := reYear.FindAllStringSubmatch(title, -1)
	if len(m) == 0 {
		return 0
	}
	// The last year-like number is the year; an earlier one can be part of
	// the title (2001 A Space Odyssey 1968).
	y, _ := strconv.Atoi(m[len(m)-1][1])
	return y
}

// releaseEpisode reads S01E02 (or S01E02E03, or S01 for a season).
func releaseEpisode(title string) (int, []int, bool) {
	m := reEpisode.FindStringSubmatch(title)
	if m == nil {
		return 0, nil, false
	}
	season, _ := strconv.Atoi(m[1])
	var eps []int
	for _, e := range reEpNum.FindAllStringSubmatch(m[2], -1) {
		n, _ := strconv.Atoi(e[1])
		eps = append(eps, n)
	}
	if len(eps) == 2 && eps[1] > eps[0] {
		for n := eps[0] + 1; n < eps[1]; n++ {
			eps = append(eps, n)
		}
	}
	return season, eps, true
}

// normalize is a title or release name for comparing: without accents
// (release names are mostly written "Amelie", "Aeon Flux"), in lower case,
// with "and" for "&" and spaces for punctuation.
func normalize(s string) string {
	s = namefix.Fold(strings.ReplaceAll(s, "&", "and"))
	return strings.TrimSpace(reNonWord.ReplaceAllString(s, " "))
}

// searchText is a title as an indexer is asked for it: without accents,
// since releases are named "Amelie.2001…" rather than "Amélie", and
// indexers match the letters as written.
func searchText(title string) string {
	for _, r := range title {
		if r >= 0x80 {
			return strings.Join(strings.Fields(namefix.Fold(title)), " ")
		}
	}
	return title
}

func titleMatches(release, title string) bool {
	return strings.HasPrefix(normalize(release), normalize(title)+" ") || normalize(release) == normalize(title)
}

// ---- grabbing ----

// ErrOff means downloading is off.
var ErrOff = errors.New("downloading is off; turn it on in Settings, under Downloads")

// Grab downloads a release shown in a recent search.
func (s *Service) Grab(ctx context.Context, key string) (store.Download, error) {
	s.mu.Lock()
	c, ok := s.found[key]
	s.mu.Unlock()
	if !ok || time.Now().After(c.expires) {
		return store.Download{}, errors.New("that search is out of date; search again")
	}
	return s.grab(byHand(ctx), c.c)
}

func (s *Service) grab(ctx context.Context, c Candidate) (store.Download, error) {
	set, err := downloader.LoadSettings(ctx, s.Store)
	if err != nil {
		return store.Download{}, err
	}
	if !set.Enabled {
		return store.Download{}, ErrOff
	}
	if c.IsTorrent() && !s.torrents().Enabled {
		return store.Download{}, errors.New("torrent downloads are off; turn them on in Settings, under Downloads")
	}
	if c.kind != "" && c.titleID != 0 {
		if err := s.Store.CheckUnlocked(ctx, c.kind, c.titleID); err != nil {
			return store.Download{}, err
		}
	}
	ix, err := s.Store.Indexer(ctx, c.IndexerID)
	if err != nil {
		return store.Download{}, errors.New("the indexer that found it is gone")
	}
	if err := s.grabAllowed(ctx, ix, isAuto(ctx)); err != nil {
		return store.Download{}, err
	}
	upgrade := false
	switch {
	case isByHand(ctx):
	case c.fix:
		// A fixed release of the copy there isn't an upgrade: it doesn't
		// need automatic upgrades on, and isn't counted against them.
		if err := s.fixAllowed(ctx, c); err != nil {
			return store.Download{}, err
		}
	default:
		if upgrade, err = s.autoUpgradeAllowed(ctx, c); err != nil {
			return store.Download{}, err
		}
	}
	regrab := s.regrabOf(ctx, c, upgrade)
	if regrab != "" {
		s.regrabMu.Lock()
		defer s.regrabMu.Unlock()
		if err := s.regrabRoom(ctx, c, regrab); err != nil {
			return store.Download{}, err
		}
	}
	var data []byte
	var src torrent.Source
	if c.IsTorrent() {
		src, err = s.Client.FetchTorrent(ctx, ix, c.Release)
	} else {
		data, err = s.Client.FetchNZB(ctx, ix, c.Release)
	}
	if ctx.Err() == nil {
		var ie *IndexerError
		if errors.As(err, &ie) {
			s.noted(ctx, ix, Limits{}, err)
		}
		if err == nil {
			if e := s.Store.CountIndexerUse(context.WithoutCancel(ctx), ix.ID, 0, 1, 0); e != nil {
				s.logger().Warn("couldn't count a release download", "indexer", ix.Name, "err", e)
			}
		}
	}
	if err != nil {
		s.logger().Warn("couldn't fetch the release", "release", c.Title, "indexer", ix.Name, "err", err)
		return store.Download{}, err
	}
	q, _ := quality.ByID(c.Quality)
	s.logger().Info("grabbing a release", "release", c.Title, "indexer", ix.Name, "quality", q.Name, "size", c.Size, "kind", c.kind, "title", c.titleID)
	want := store.Download{Name: c.Title, Kind: c.kind, TitleID: c.titleID, EpisodeIDs: c.episodes, Quality: c.Quality,
		Indexer: c.Indexer, Source: "search", Password: c.Password, Edition: c.Edition, Mode: c.mode, Reason: s.reasonFor(ctx, c, upgrade, regrab)}
	var d store.Download
	if c.IsTorrent() {
		want.Size = c.Size
		d, err = s.Engine.AddTorrent(ctx, want, downloader.TorrentRelease{Source: src, MinRatio: c.MinRatio, MinSeed: time.Duration(c.MinSeed) * time.Second})
	} else {
		d, err = s.Engine.Add(ctx, want, data)
	}
	if err == nil && upgrade {
		if e := s.Store.CountAutoUpgrade(context.WithoutCancel(ctx)); e != nil {
			s.logger().Warn("couldn't count an automatic upgrade", "release", c.Title, "err", e)
		}
	}
	if err == nil && regrab != "" {
		if e := s.Store.CountRegrab(context.WithoutCancel(ctx)); e != nil {
			s.logger().Warn("couldn't count a replacement", "release", c.Title, "err", e)
		}
	}
	return d, err
}

// ErrUpgradeOff means Box Office won't grab an upgrade by itself: they're
// off for the title, or this month's are used up.
var ErrUpgradeOff = errors.New("automatic upgrades are off for it")

// autoUpgradeAllowed says whether an automatic grab replaces copies on
// disk (a movie with a file, or episodes that all have one), and refuses
// one that does when the title's automatic upgrades are off or the
// month's limit is reached.
func (s *Service) autoUpgradeAllowed(ctx context.Context, c Candidate) (bool, error) {
	pref := ""
	switch {
	case c.kind == "movie" && c.titleID != 0:
		m, err := s.Store.Movie(ctx, c.titleID)
		if err != nil || c.mode != ModeSecond && m.File == nil || c.mode == ModeSecond && m.Second == nil {
			return false, nil
		}
		pref = m.AutoUpgrade
	case c.kind == "series" && c.titleID != 0 && len(c.episodes) > 0:
		for _, id := range c.episodes {
			e, err := s.Store.Episode(ctx, id)
			if err != nil || c.mode != ModeSecond && e.File == nil || c.mode == ModeSecond && e.Second == nil {
				return false, nil
			}
		}
		t, err := s.Store.Series(ctx, c.titleID)
		if err != nil {
			return false, nil
		}
		pref = t.AutoUpgrade
	default:
		return false, nil
	}
	a, err := LoadAutoSettings(ctx, s.Store)
	if err != nil {
		return true, err
	}
	if !a.upgradeOn(pref) {
		return true, ErrUpgradeOff
	}
	if left, _, err := s.UpgradesLeft(ctx, a); err != nil {
		return true, err
	} else if left == 0 {
		return true, fmt.Errorf("this month's %d automatic %s used up", a.UpgradesPerMonth, plural(a.UpgradesPerMonth, "upgrade is", "upgrades are"))
	}
	return true, nil
}

// ---- the jobs ----

// payloadByHand says whether a search job was started by a person in
// Box Office (see byHand).
func payloadByHand(p string) bool {
	var v struct {
		ByHand bool `json:"byHand"`
	}
	return json.Unmarshal([]byte(p), &v) == nil && v.ByHand
}

// upgradeRules says whether a search not started by hand may grab an
// upgrade for a title with this automatic upgrade choice, and how many
// (-1 for any number).
func (s *Service) upgradeRules(ctx context.Context, pref string) (int, error) {
	if isByHand(ctx) {
		return -1, nil
	}
	a, err := LoadAutoSettings(ctx, s.Store)
	if err != nil {
		return 0, err
	}
	if !a.upgradeOn(pref) {
		return 0, nil
	}
	left, _, err := s.UpgradesLeft(ctx, a)
	return left, err
}

func payloadID(p string) (int64, error) {
	var v struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal([]byte(p), &v); err != nil || v.ID == 0 {
		return 0, errors.New("the job doesn't say which title")
	}
	return v.ID, nil
}

// pick grabs the best release of a search, if there's one to take.
// episodeID is the episode searched for, or 0 for a movie.
func (s *Service) pick(ctx context.Context, res Results, kind string, titleID, episodeID int64) (jobs.Result, error) {
	note := ""
	if len(res.Errors) > 0 {
		note = " (" + strings.Join(res.Errors, "; ") + ")"
	}
	if res.Searched == 0 {
		return jobs.Skipped("no indexer could be searched%s", note), nil
	}
	i := slices.IndexFunc(res.Releases, func(c Candidate) bool { return c.Accepted })
	if i < 0 {
		if j := slices.IndexFunc(res.Releases, func(c Candidate) bool { return c.held }); j >= 0 {
			return jobs.Done("found %s, posted only minutes ago; it's held back until it's old enough, then grabbed if it's still wanted%s", res.Releases[j].Title, note), nil
		}
		if len(res.Releases) == 0 {
			return jobs.Done("found nothing on %d %s%s", res.Searched, plural(res.Searched, "indexer", "indexers"), note), nil
		}
		return jobs.Done("found %d %s, none of them right%s", len(res.Releases), plural(len(res.Releases), "release", "releases"), note), nil
	}
	best := res.Releases[i]
	if busy, err := s.busyFor(ctx, kind, titleID, episodeID, best.Title, best.mode == ModeSecond); err != nil {
		return jobs.Result{}, err
	} else if busy {
		return jobs.Skipped("it's downloading already"), nil
	}
	q, _ := quality.ByID(best.Quality)
	if _, err := s.grab(ctx, best); errors.Is(err, ErrOff) {
		return jobs.Skipped("found %s (%s) on %s, but downloading is off, so it wasn't grabbed", best.Title, q.Name, best.Indexer), nil
	} else if errors.Is(err, ErrRegrabsUsedUp) {
		return jobs.Done("found %s (%s) on %s, but %v", best.Title, q.Name, best.Indexer, err), nil
	} else if err != nil {
		return jobs.Result{}, err
	}
	return jobs.Done("grabbed %s (%s) from %s%s", best.Title, q.Name, best.Indexer, note), nil
}

// busy says whether a movie, or one episode of a show, has a download on
// the way already, or release name was grabbed for it before.
func (s *Service) busy(ctx context.Context, kind string, titleID, episodeID int64, name string) (bool, error) {
	return s.busyFor(ctx, kind, titleID, episodeID, name, isSecond(ctx))
}

// busyFor is busy for a movie's or an episode's copy, or (second) for its second copy:
// a download for the one doesn't keep the other waiting.
func (s *Service) busyFor(ctx context.Context, kind string, titleID, episodeID int64, name string, second bool) (bool, error) {
	pending, err := s.Store.Pending(ctx, kind, titleID)
	if err != nil {
		return false, err
	}
	for _, d := range pending {
		if (kind == "movie" || kind == "series") && (d.Mode == ModeSecond) != second {
			continue
		}
		if episodeID == 0 || len(d.EpisodeIDs) == 0 || slices.Contains(d.EpisodeIDs, episodeID) {
			return true, nil
		}
	}
	if name == "" {
		return false, nil
	}
	return s.Store.GrabbedBefore(ctx, kind, titleID, name)
}

func (s *Service) jobMovie(ctx context.Context, payload string) (jobs.Result, error) {
	id, err := payloadID(payload)
	if err != nil {
		return jobs.Result{}, err
	}
	upgrades := true
	if payloadByHand(payload) {
		ctx = byHand(ctx)
	} else if m, err := s.Store.Movie(ctx, id); err == nil {
		left, err := s.upgradeRules(ctx, m.AutoUpgrade)
		if err != nil {
			return jobs.Result{}, err
		}
		upgrades = left != 0
	}
	r, _, _, err := s.findMovie(ctx, id, upgrades)
	return r, err
}

// findMovie searches for a movie and grabs the best release for its copy
// and, when it keeps a second one, the best for that too. A copy that's
// there is only looked at when upgrades may be taken. It says how many
// indexers were searched and how many releases were grabbed.
func (s *Service) findMovie(ctx context.Context, id int64, upgrades bool) (r jobs.Result, searched, grabbed int, err error) {
	m, err := s.Store.Movie(ctx, id)
	if err != nil {
		return jobs.Result{}, 0, 0, err
	}
	wantFirst := m.File == nil || upgrades
	wantSecond := m.SecondProfileID != 0 && (m.Second == nil || upgrades)
	if !wantFirst && !wantSecond {
		return jobs.Skipped("it has a copy, and %s", s.whyNoUpgrades(ctx, m.AutoUpgrade)), 0, 0, nil
	}
	res, second, err := s.movieBoth(ctx, id)
	if errors.Is(err, ErrNoIndexers) || errors.Is(err, store.ErrLocked) {
		return jobs.Skipped("%s", err.Error()), 0, 0, nil
	}
	if err != nil {
		return jobs.Result{}, 0, 0, err
	}
	searched = res.Searched
	took := func(r jobs.Result) int {
		if r.Status == "done" && strings.HasPrefix(r.Message, "grabbed ") {
			return 1
		}
		return 0
	}
	if wantFirst {
		if r, err = s.pick(ctx, res, "movie", id, 0); err != nil {
			return jobs.Result{}, searched, 0, err
		}
		grabbed += took(r)
	}
	if wantSecond && second != nil {
		r2, err := s.pick(ctx, *second, "movie", id, 0)
		if err != nil {
			return jobs.Result{}, searched, grabbed, err
		}
		grabbed += took(r2)
		if !wantFirst {
			r = jobs.Result{Status: r2.Status, Message: "second copy: " + r2.Message}
		} else {
			// The job is done if either copy got somewhere.
			if r2.Status == "done" {
				r.Status = r2.Status
			}
			r.Message += "; second copy: " + r2.Message
		}
	}
	return r, searched, grabbed, nil
}

func (s *Service) jobEpisode(ctx context.Context, payload string) (jobs.Result, error) {
	id, err := payloadID(payload)
	if err != nil {
		return jobs.Result{}, err
	}
	e, err := s.Store.Episode(ctx, id)
	if err != nil {
		return jobs.Result{}, err
	}
	t, err := s.Store.Series(ctx, e.SeriesID)
	if err != nil {
		return jobs.Result{}, err
	}
	if payloadByHand(payload) {
		ctx = byHand(ctx)
	}
	first, err := s.episodePass(ctx, t, id)
	if err != nil || !s.keepsSecond(ctx, t) {
		return first, err
	}
	second, err := s.episodePass(asSecond(ctx), t, id)
	return bothCopies(first, second), err
}

// episodePass searches for one episode's copy (its second one under
// asSecond) and grabs the best release. Not started by hand, a copy
// that's there is only upgraded when the automatic upgrade rules allow.
func (s *Service) episodePass(ctx context.Context, t store.Series, id int64) (jobs.Result, error) {
	e, err := s.episode(ctx, id)
	if err != nil {
		return jobs.Result{}, err
	}
	if e.File != nil {
		if skip, err := s.upgradeSkipped(ctx, t.AutoUpgrade); err != nil || skip != "" {
			return jobs.Skipped("%s", skip), err
		}
	}
	res, err := s.Episode(ctx, id)
	if errors.Is(err, ErrNoIndexers) || errors.Is(err, store.ErrLocked) {
		return jobs.Skipped("%s", err.Error()), nil
	}
	if err != nil {
		return jobs.Result{}, err
	}
	return s.pick(ctx, res, "series", e.SeriesID, e.ID)
}

// bothCopies is one result for a search of a title's first and second
// copies: done if either got somewhere.
func bothCopies(first, second jobs.Result) jobs.Result {
	if second.Status == "" {
		return first
	}
	if second.Status == "done" {
		first.Status = second.Status
	}
	first.Message += "; second copies: " + second.Message
	return first
}

// maxSearches caps how many searches one show search makes, to be kind to
// the indexers' daily limits.
const maxSearches = 25

// jobSeries searches for a show's missing episodes (monitored, aired, and
// with no file) and the ones whose copy the profile still wants upgraded.
func (s *Service) jobSeries(ctx context.Context, payload string) (jobs.Result, error) {
	id, err := payloadID(payload)
	if err != nil {
		return jobs.Result{}, err
	}
	t, err := s.Store.Series(ctx, id)
	if err != nil {
		return jobs.Result{}, err
	}
	if payloadByHand(payload) {
		ctx = byHand(ctx)
	}
	first, err := s.seriesPass(ctx, t)
	if err != nil || !s.keepsSecond(ctx, t) {
		return first, err
	}
	second, err := s.seriesPass(asSecond(ctx), t)
	return bothCopies(first, second), err
}

// seriesPass is jobSeries for the show's first copies, or under asSecond
// for its second ones.
func (s *Service) seriesPass(ctx context.Context, t store.Series) (jobs.Result, error) {
	id := t.ID
	p, err := s.showProfile(ctx, t)
	if err != nil {
		return jobs.Result{}, err
	}
	if p.Locked {
		return jobs.Skipped("%s", store.ErrLocked.Error()), nil
	}
	eps, err := s.episodes(ctx, id)
	if err != nil {
		return jobs.Result{}, err
	}
	seasons := map[int]bool{}
	for _, se := range t.Seasons {
		seasons[se.Number] = se.Monitored
	}
	now := time.Now()
	var missing, upgrades []store.Episode
	for _, e := range eps {
		if !e.Monitored || e.Held && e.File == nil || !seasons[e.Season] || e.AirDate == nil || !e.AirDate.Before(now) {
			continue
		}
		switch {
		case e.File == nil:
			missing = append(missing, e)
		case p.CutoffUnmet(e.File.Quality):
			upgrades = append(upgrades, e)
		}
	}
	// Not started by hand (a show just added, or Matinee asking): upgrades
	// follow the automatic upgrade rules.
	held := 0
	if left, err := s.upgradeRules(ctx, t.AutoUpgrade); err != nil {
		return jobs.Result{}, err
	} else if left >= 0 && left < len(upgrades) {
		held = len(upgrades) - left
		upgrades = upgrades[:left]
	}
	want := append(missing, upgrades...)
	if len(want) == 0 {
		if held > 0 {
			return jobs.Skipped("no episodes are missing; %d to upgrade %s", held, s.whyNoUpgrades(ctx, t.AutoUpgrade)), nil
		}
		return jobs.Done("no episodes are missing, and none need upgrading"), nil
	}
	// Season by season: a season with a few episodes wanted is one search,
	// and can bring a season pack.
	var o outcome
	more := false
	for _, group := range bySeason(want) {
		if o.searches >= maxSearches {
			more = true
			break
		}
		if len(group) < seasonSearchFrom {
			group = group[:min(len(group), maxSearches-o.searches)]
		}
		got, err := s.findEpisodes(ctx, t, group[0].Season, group)
		if err != nil {
			return jobs.Result{}, err
		}
		o.add(got)
		if o.noIndexers {
			return jobs.Skipped("%s", ErrNoIndexers.Error()), nil
		}
	}
	msg := fmt.Sprintf("looked for %s", describeWant(len(missing), len(upgrades), "episode", "episodes"))
	msg += fmt.Sprintf(" in %s; found %d", count(o.searches, "search", "searches"), o.found)
	if o.off && o.found > 0 {
		msg += ", but downloading is off, so none were grabbed"
	} else {
		msg += fmt.Sprintf(", grabbed %d", o.grabbed)
	}
	if o.busy > 0 {
		msg += fmt.Sprintf("; %d already downloading", o.busy)
	}
	if more {
		msg += fmt.Sprintf(" (the first %d searches; search again for the rest)", maxSearches)
	}
	if len(o.problems) > 0 {
		msg += " (" + compactProblems(o.problems) + ")"
	}
	return jobs.Done("%s", msg), nil
}

func count(n int, one, many string) string { return fmt.Sprintf("%d %s", n, plural(n, one, many)) }

// describeWant says "3 missing episodes and 2 to upgrade", or less.
func describeWant(missing, upgrades int, one, many string) string {
	var parts []string
	if missing > 0 {
		parts = append(parts, fmt.Sprintf("%d missing %s", missing, plural(missing, one, many)))
	}
	if upgrades > 0 {
		if missing > 0 {
			parts = append(parts, fmt.Sprintf("%d to upgrade", upgrades))
		} else {
			parts = append(parts, fmt.Sprintf("%d %s to upgrade", upgrades, plural(upgrades, one, many)))
		}
	}
	return strings.Join(parts, " and ")
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// upgradeSkipped says why a search not started by hand won't look for an
// upgrade of a title, or "" when it may.
func (s *Service) upgradeSkipped(ctx context.Context, pref string) (string, error) {
	left, err := s.upgradeRules(ctx, pref)
	if err != nil || left != 0 {
		return "", err
	}
	return "it has a copy, and " + s.whyNoUpgrades(ctx, pref), nil
}

// whyNoUpgrades says why automatic upgrades can't run for a title.
func (s *Service) whyNoUpgrades(ctx context.Context, pref string) string {
	a, err := LoadAutoSettings(ctx, s.Store)
	if err == nil && a.upgradeOn(pref) {
		return fmt.Sprintf("this month's %d automatic %s used up", a.UpgradesPerMonth, plural(a.UpgradesPerMonth, "upgrade is", "upgrades are"))
	}
	return "automatic upgrades are off for it"
}
