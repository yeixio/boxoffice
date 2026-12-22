package problems

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/text/unicode/norm"

	"github.com/yeixio/boxoffice/internal/quality"
	"github.com/yeixio/boxoffice/internal/store"
)

// Renaming the library to Plex's naming rules.
//
// Plex publishes how a library should be named, and Matinee, Jellyfin,
// Emby and Kodi read the same names:
//
//	Movies/Heat (1995)/Heat (1995).mkv
//	Movies/Blade Runner (1982)/Blade Runner (1982) {edition-Director's Cut}.mkv
//	Movies/Pulp Fiction (1994)/Pulp Fiction (1994) - 1080p.mkv   (a second version)
//	TV/Band of Brothers (2001)/Season 01/Band of Brothers (2001) - S01E01 - Currahee.mkv
//	TV/Show (2020)/Season 02/Show (2020) - S02E17-E18.mkv          (two episodes in one file)
//	TV/Show (2020)/Specials/Show (2020) - S00E01 - Title.mkv
//
// (support.plex.tv: "Naming and organizing your Movie files", "Naming and
// Organizing Your TV Show Files", "Multiple Editions", "Multi-Version
// Movies".) Files that came over from Radarr and Sonarr, or were put in
// by hand, often carry other names: release names, quality in the name,
// "S03" season folders. PlanRenames lists what would change, for the
// admin to look over, and Rename carries out the picked ones as Problem
// files fixes, so each title can be put back.
//
// What it leaves alone: titles on Do not touch, files outside the title's
// folder (a second copy in another library folder, linked folders), parts
// of a movie split over discs, and folders of extras. Plex's {tmdb-…},
// {imdb-…} and {tvdb-…} tags on a folder are kept.

// DetailRename is the Detail of a fix that renamed a title to Plex's rules.
const DetailRename = "rename"

// maxName is the longest a file name may be, in bytes, on the file
// systems libraries live on.
const maxName = 255

var reIDTag = regexp.MustCompile(`(?i)\{(?:tmdb|imdb|tvdb)-[^}]+\}`)

// TitleName is the name of a title's folder: "Title (Year)", with any
// {tmdb-…}, {imdb-…} or {tvdb-…} tag the old name had.
func TitleName(title string, year int, old string) string {
	n := FileName(title, year)
	for _, tag := range reIDTag.FindAllString(old, -1) {
		n += " " + tag
	}
	return n
}

// MovieFile is the name of a movie's file without its extension:
// "Title (Year)", with " {edition-…}" for an edition, or " - 1080p" for
// another version next to it.
func MovieFile(title string, year int, edition, version string) string {
	n := FileName(title, year)
	if edition != "" {
		n += " " + edition
	}
	if version != "" {
		n += " - " + cleanFileName(version)
	}
	return n
}

// EpisodeFile is the name of an episode's file without its extension:
// "Show (Year) - S01E02 - Title", or "Show (Year) - S01E02-E03 - Title"
// for one file that holds several episodes, with the first one's title.
// version is for a second copy next to the first.
func EpisodeFile(show string, year, season int, numbers []int, title, version string) string {
	n := FileName(show, year) + " - " + episodeCode(season, numbers)
	tail := ""
	if version != "" {
		tail = " - " + cleanFileName(version)
	}
	if t := cleanFileName(title); t != "" {
		// A long title is cut so the name fits, with room for an
		// extension and a subtitle's language.
		room := maxName - 16 - len(n) - len(" - ") - len(tail)
		for len(t) > room && room > 0 {
			_, size := lastRune(t)
			t = strings.TrimSpace(t[:len(t)-size])
		}
		if t != "" && room > 0 {
			n += " - " + t
		}
	}
	return n + tail
}

func lastRune(s string) (rune, int) {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i]&0xC0 != 0x80 {
			return []rune(s[i:])[0], len(s) - i
		}
	}
	return 0, 1
}

// SeasonName is the name of a season's folder: "Season 01", or
// "Specials" for season 0.
func SeasonName(n int) string { return seasonFolder(n) }

// RenamePlan is what renaming the library would change.
type RenamePlan struct {
	Titles []RenameTitle `json:"titles"`
	// Named counts the titles whose names are right already, Locked the
	// ones on Do not touch, which are left alone.
	Named  int `json:"named"`
	Locked int `json:"locked"`
	// Files counts the files and folders that would be renamed.
	Files int `json:"files"`
}

// RenameTitle is what renaming one title would change: its folder first,
// when that's renamed, then its files, each with the folder's new name.
// Subtitles and other files named for a video go along with it.
type RenameTitle struct {
	ID      string   `json:"id"`
	Title   TitleRef `json:"title"`
	Root    string   `json:"root"`
	Moves   []Move   `json:"moves"`
	Blocked string   `json:"blocked,omitempty"` // read_only, moving, same_name
}

// RenameID is a title's place in a rename plan.
func RenameID(kind string, id int64) string { return kind + "-" + strconv.FormatInt(id, 10) }

// PlanRenames works out how every movie and show would be named by
// Plex's rules, from what Box Office has recorded. It doesn't look at
// the files themselves, so it's quick on any library; what's on disk is
// checked when a title is renamed.
func PlanRenames(ctx context.Context, st *store.Store) (RenamePlan, error) {
	titles, err := st.LibraryTitles(ctx)
	if err != nil {
		return RenamePlan{}, err
	}
	plan := RenamePlan{Titles: []RenameTitle{}}
	ro := map[string]bool{}
	// Folders titles have now, so a rename doesn't land on another's.
	taken := map[string]bool{}
	for _, t := range titles {
		taken[fold(t.Path)] = true
	}
	for i := range titles {
		t := &titles[i]
		if t.Locked {
			plan.Locked++
			continue
		}
		rt := planTitle(t)
		if len(rt.Moves) == 0 {
			plan.Named++
			continue
		}
		if _, ok := ro[t.Root]; !ok {
			ro[t.Root] = !writable(t.Root)
		}
		switch {
		case ro[t.Root]:
			rt.Blocked = "read_only"
		case rt.Moves[0].Folder && taken[fold(rt.Moves[0].To)]:
			rt.Blocked = "same_name"
		case rt.Blocked == "":
			if moving, err := st.TitleMoving(ctx, t.Kind, t.ID); err == nil && moving {
				rt.Blocked = "moving"
			}
		}
		if rt.Blocked == "" && rt.Moves[0].Folder {
			taken[fold(rt.Moves[0].To)] = true
		}
		plan.Files += len(rt.Moves)
		plan.Titles = append(plan.Titles, rt)
	}
	return plan, nil
}

// fold is a path as file systems that ignore case and how accents are
// written compare it.
func fold(p string) string { return strings.ToLower(norm.NFC.String(filepath.Clean(p))) }

// same says two paths name the same place as it'd be written: accents
// written the other way (NFD, as macOS writes them) don't count.
func same(a, b string) bool { return norm.NFC.String(a) == norm.NFC.String(b) }

// planTitle works out one title's renames.
func planTitle(t *store.LibraryTitle) RenameTitle {
	rt := RenameTitle{ID: RenameID(t.Kind, t.ID), Title: *ref(t), Root: t.Root, Moves: []Move{}}
	folder := t.Path
	if want := filepath.Join(filepath.Dir(t.Path), TitleName(t.Title, t.Year, filepath.Base(t.Path))); !same(want, t.Path) && inside(t.Root, t.Path) {
		rt.Moves = append(rt.Moves, Move{From: t.Path, To: want, Folder: true})
		folder = want
	}
	type file struct {
		path, kind string
		quality    int
		season     int
		numbers    []int
		title      string
	}
	var files []*file
	byPath := map[string]*file{}
	for _, tf := range t.Files {
		if !inside(t.Path, tf.Path) {
			continue
		}
		if byPath[tf.Path] != nil {
			continue
		}
		f := &file{path: tf.Path, kind: tf.Kind, quality: tf.Quality, season: tf.Season, numbers: []int{tf.Number}, title: tf.EpisodeTitle}
		// A file holding several episodes is recorded for its first; its
		// name says which others it holds (S01E01E02, S01E01-E02).
		if s, n := episodeNumbers(filepath.Base(tf.Path)); tf.Kind != "movie" && s == tf.Season && len(n) > 1 && n[0] == tf.Number {
			f.numbers = n
		}
		byPath[tf.Path] = f
		files = append(files, f)
	}
	// Season folders the show has now, for Specials kept as "Season 00".
	seasons := map[int]string{}
	for _, f := range files {
		if f.kind == "episode" || f.kind == store.SecondEpisodeKind {
			if rel, err := filepath.Rel(t.Path, filepath.Dir(f.path)); err == nil && !strings.Contains(rel, string(filepath.Separator)) {
				if m := reSeason.FindStringSubmatch(rel); m != nil && strings.HasPrefix(strings.ToLower(rel), "season") {
					if n, _ := strconv.Atoi(m[1]); n == 0 {
						seasons[0] = rel
					}
				}
			}
		}
	}
	var dests []string
	for _, f := range files {
		name := filepath.Base(f.path)
		ext := strings.ToLower(filepath.Ext(name))
		rel, _ := filepath.Rel(t.Path, f.path)
		if dir := strings.Split(rel, string(filepath.Separator)); len(dir) > 1 && slices.ContainsFunc(dir[:len(dir)-1], isExtraDir) && !(len(dir) == 2 && strings.EqualFold(dir[0], "specials")) {
			continue // a title's extras
		}
		var to string
		switch f.kind {
		case "movie", "edition", store.SecondKind:
			if _, part := Part(name); part > 0 {
				continue
			}
			// An edition keeps its name, as Plex's {edition-…} tag.
			edition := reEditionTag.FindString(stem(name))
			if edition == "" && f.kind != store.SecondKind {
				edition = quality.EditionTag(quality.Edition(name))
			}
			version := ""
			if f.kind == store.SecondKind {
				version = versionName(f.quality)
			}
			to = filepath.Join(folder, MovieFile(t.Title, t.Year, edition, version)+ext)
		case "episode", store.SecondEpisodeKind:
			version := ""
			if f.kind == store.SecondEpisodeKind {
				version = versionName(f.quality)
			}
			season := SeasonName(f.season)
			if s, ok := seasons[f.season]; ok {
				season = s
			}
			to = filepath.Join(folder, season, EpisodeFile(t.Title, t.Year, f.season, f.numbers, f.title, version)+ext)
		default:
			continue
		}
		from := f.path
		if folder != t.Path {
			from = filepath.Join(folder, rel)
		}
		if same(from, to) {
			continue
		}
		if slices.ContainsFunc(dests, func(d string) bool { return fold(d) == fold(to) }) {
			rt.Blocked = "same_name"
		}
		dests = append(dests, to)
		rt.Moves = append(rt.Moves, Move{From: from, To: to})
	}
	// Files in order, each season's together.
	if len(rt.Moves) > 1 {
		first := 0
		if rt.Moves[0].Folder {
			first = 1
		}
		slices.SortStableFunc(rt.Moves[first:], func(a, b Move) int { return cmp.Compare(a.To, b.To) })
	}
	return rt
}

// versionName tells a second copy next to the first apart by its
// quality, the way Plex's multi-version movies are named.
func versionName(q int) string {
	if ql, ok := quality.ByID(q); ok && ql.ID != 0 && ql.Name != "" {
		return ql.Name
	}
	return "Second copy"
}

// renameProblem turns a title's planned renames into a fix, as things
// are on disk now: each file with its size, so the fix can tell if it
// changed, and the subtitles and other files named for each video.
func renameProblem(rt RenameTitle) (Problem, error) {
	p := Problem{Kind: Naming, Root: rt.Root, Title: &rt.Title, Detail: DetailRename, Fix: &Fix{Action: ActRename}}
	folder, newFolder := "", ""
	for _, m := range rt.Moves {
		if m.Folder {
			folder, newFolder = m.From, m.To
			info, err := os.Lstat(m.From)
			if err != nil {
				return p, fmt.Errorf("%s is gone: %w", filepath.Base(m.From), ErrChanged)
			}
			if !info.IsDir() {
				return p, fmt.Errorf("%s isn't a folder: %w", m.From, ErrChanged)
			}
			p.Files = append(p.Files, File{Path: m.From, Dir: true})
			p.Fix.Moves = append(p.Fix.Moves, m)
			continue
		}
		// Where the file is before the folder's renamed.
		from := m.From
		if folder != "" {
			if rel, err := filepath.Rel(newFolder, m.From); err == nil && !strings.HasPrefix(rel, "..") {
				from = filepath.Join(folder, rel)
			}
		}
		info, err := os.Lstat(from)
		if err != nil {
			return p, fmt.Errorf("%s is gone: %w", filepath.Base(from), ErrChanged)
		}
		p.Files = append(p.Files, File{Path: from, Size: info.Size()})
		for _, s := range withSidecars(from, m.To) {
			if folder != "" {
				if rel, err := filepath.Rel(folder, s.From); err == nil && !strings.HasPrefix(rel, "..") {
					s.From = filepath.Join(newFolder, rel)
				}
			}
			p.Fix.Moves = append(p.Fix.Moves, s)
		}
	}
	paths := make([]string, len(p.Files))
	for i, f := range p.Files {
		paths[i] = f.Path
	}
	p.ID = problemID(Naming+":"+DetailRename, paths...)
	return p, nil
}

// RenameState is where the last rename stands: how far it's got, and
// the fixes it made, so they can be put back together.
type RenameState struct {
	Running bool            `json:"running"`
	Done    int             `json:"done"`
	Total   int             `json:"total"`
	Fixes   []RenamedTitle  `json:"fixes"`
	Failed  []RenameFailure `json:"failed"`
	// Waiting counts the renamed titles not yet kept or put back; filled
	// in by the API.
	Waiting int `json:"waiting"`
	// Deciding says a batch of fixes is being put back or kept.
	Deciding bool `json:"deciding"`
}

// RenamedTitle is a title the rename renamed, and the fix that did it.
type RenamedTitle struct {
	ID    int64  `json:"id"` // the fix's
	Title string `json:"title"`
}

// RenameFailure is a title that couldn't be renamed; whatever of it was
// renamed was put back.
type RenameFailure struct {
	Title string `json:"title"`
	Error string `json:"error"`
}

// ErrRenaming means a rename is under way already.
var ErrRenaming = errors.New("Box Office is still renaming the last ones you picked")

// Rename renames the picked titles in the background, one at a time, from
// a plan freshly worked out: a title whose names changed since it was
// planned is renamed to what its names should be now. Each title is a
// Problem files fix, put back with the others or on its own.
func (s *Service) Rename(ctx context.Context, ids []string) (RenameState, error) {
	plan, err := PlanRenames(ctx, s.Store)
	if err != nil {
		return RenameState{}, err
	}
	var picked []RenameTitle
	for _, rt := range plan.Titles {
		if slices.Contains(ids, rt.ID) && rt.Blocked == "" {
			picked = append(picked, rt)
		}
	}
	s.RenameStatus() // the last one, before this replaces it
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rename.Running {
		return s.rename, ErrRenaming
	}
	s.rename = RenameState{Running: len(picked) > 0, Total: len(picked), Fixes: []RenamedTitle{}, Failed: []RenameFailure{}}
	if len(picked) > 0 {
		go s.renameAll(picked)
	}
	return s.rename, nil
}

// settingRename keeps the last rename's fixes, so they can still be put
// back together after a restart.
const settingRename = "problems:rename"

// RenameStatus is where the last rename stands.
func (s *Service) RenameStatus() RenameState {
	s.renameOnce.Do(func() {
		v, _ := s.Store.Setting(context.Background(), settingRename)
		var st RenameState
		if v != "" && json.Unmarshal([]byte(v), &st) == nil {
			s.mu.Lock()
			if !s.rename.Running && s.rename.Total == 0 {
				st.Running = false
				s.rename = st
			}
			s.mu.Unlock()
		}
	})
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.rename
	st.Fixes = slices.Clone(st.Fixes)
	st.Failed = slices.Clone(st.Failed)
	if st.Fixes == nil {
		st.Fixes = []RenamedTitle{}
	}
	if st.Failed == nil {
		st.Failed = []RenameFailure{}
	}
	return st
}

func (s *Service) renameAll(picked []RenameTitle) {
	ctx := context.Background()
	for _, rt := range picked {
		p, err := renameProblem(rt)
		var fix store.ProblemFix
		if err == nil {
			fix, err = Apply(ctx, s.Store, s.tools, p, "", nil)
		}
		name := FileName(rt.Title.Name, rt.Title.Year)
		s.mu.Lock()
		s.rename.Done++
		if err != nil {
			s.Log.Warn("rename files: couldn't rename", "title", name, "err", err)
			s.rename.Failed = append(s.rename.Failed, RenameFailure{Title: name, Error: err.Error()})
		} else {
			s.rename.Fixes = append(s.rename.Fixes, RenamedTitle{ID: fix.ID, Title: name})
		}
		s.mu.Unlock()
	}
	s.mu.Lock()
	s.rename.Running = false
	n, failed := len(s.rename.Fixes), len(s.rename.Failed)
	b, _ := json.Marshal(s.rename)
	s.mu.Unlock()
	if err := s.Store.SetSetting(ctx, settingRename, string(b)); err != nil {
		s.Log.Warn("rename files: couldn't note what was renamed", "err", err)
	}
	s.Log.Info("rename files: done", "renamed", n, "failed", failed)
}
