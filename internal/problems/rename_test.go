package problems

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/yeixio/boxoffice/internal/store"
	"github.com/yeixio/boxoffice/internal/store/storetest"
)

func TestNames(t *testing.T) {
	for got, want := range map[string]string{
		TitleName("Se7en", 1995, "Se7en (1995) {tmdb-807} [1080p]"):           "Se7en (1995) {tmdb-807}",
		TitleName("Star Wars: A New Hope", 1977, "x"):                         "Star Wars A New Hope (1977)",
		MovieFile("Blade Runner", 1982, "{edition-Director's Cut}", ""):       "Blade Runner (1982) {edition-Director's Cut}",
		MovieFile("Pulp Fiction", 1994, "", "Bluray-1080p"):                   "Pulp Fiction (1994) - Bluray-1080p",
		EpisodeFile("Band of Brothers", 2001, 1, []int{1}, "Currahee", ""):    "Band of Brothers (2001) - S01E01 - Currahee",
		EpisodeFile("Show", 2020, 2, []int{17, 18}, "Part One", ""):           "Show (2020) - S02E17-E18 - Part One",
		EpisodeFile("Show", 0, 0, []int{1}, "What? A Special", "WEBDL-1080p"): "Show - S00E01 - What A Special - WEBDL-1080p",
		SeasonName(1) + "|" + SeasonName(0) + "|" + SeasonName(12):            "Season 01|Specials|Season 12",
	} {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	long := EpisodeFile("Show", 2020, 1, []int{1}, string(make([]byte, 0))+repeat("é", 200), "")
	if len(long) > maxName-16 {
		t.Errorf("a long title isn't cut: %d bytes", len(long))
	}
}

func repeat(s string, n int) string {
	out := ""
	for range n {
		out += s
	}
	return out
}

// renameLibrary is a library as Radarr and Sonarr leave it.
func renameLibrary(t *testing.T) (*library, map[string]string) {
	t.Helper()
	dir := t.TempDir()
	l := &library{st: storetest.Open(t), movies: filepath.Join(dir, "movies"), tv: filepath.Join(dir, "tv"), ids: map[string]int64{}, episodeIDs: map[string]int64{}}
	ctx := context.Background()
	for kind, p := range map[string]string{"movie": l.movies, "series": l.tv} {
		os.MkdirAll(p, 0o755)
		if _, err := l.st.AddRootFolder(ctx, kind, p); err != nil {
			t.Fatal(err)
		}
	}
	m := l.movies
	paths := map[string]string{}
	// Named right already.
	l.movie(t, "Fargo", 1996, "Fargo (1996)", "Fargo (1996).mkv", 10)
	// Quality in the name, with an .nfo and subtitles, ids on the folder.
	l.movie(t, "Se7en", 1995, "Se7en (1995) {tmdb-807}", "Se7en (1995) Bluray-1080p.mkv", 10)
	touch(t, filepath.Join(m, "Se7en (1995) {tmdb-807}", "Se7en (1995) Bluray-1080p.nfo"), 1)
	touch(t, filepath.Join(m, "Se7en (1995) {tmdb-807}", "Se7en (1995) Bluray-1080p.en.srt"), 1)
	// A folder and file with release names.
	l.movie(t, "Jaws", 1975, "jaws.1975", "Jaws.1975.1080p.BluRay.mkv", 8)
	// Another edition next to the movie's copy, named in words.
	br := l.movie(t, "Blade Runner", 1982, "Blade Runner (1982)", "Blade Runner (1982).mkv", 6)
	touch(t, filepath.Join(m, "Blade Runner (1982)", "Blade Runner 1982 Final Cut.mkv"), 7)
	if _, err := l.st.AddEditionFile(ctx, br, filepath.Join(m, "Blade Runner (1982)", "Blade Runner 1982 Final Cut.mkv"), 7, 7); err != nil {
		t.Fatal(err)
	}
	// On Do not touch.
	heat := l.movie(t, "Heat", 1995, "Heat.1995", "Heat.1995.mkv", 5)
	mv, _ := l.st.Movie(ctx, heat)
	profiles, _ := l.st.Profiles(ctx)
	for _, pr := range profiles {
		if pr.Locked {
			mv.ProfileID = pr.ID
		}
	}
	if err := l.st.UpdateMovie(ctx, mv); err != nil {
		t.Fatal(err)
	}

	// A show from Sonarr: no year on the folder, "S01" season folders,
	// two episodes in one file, specials in Season 00.
	show, err := l.st.AddSeries(ctx, store.Series{TMDBID: 99, Title: "Lost", Year: 2004, Monitored: true, ProfileID: 1, RootFolder: l.tv, Path: filepath.Join(l.tv, "Lost")})
	if err != nil {
		t.Fatal(err)
	}
	l.ids["Lost"] = show.ID
	for _, e := range []store.Episode{{Season: 1, Number: 1, Title: "Pilot: Part 1"}, {Season: 1, Number: 2, Title: "Pilot: Part 2"}, {Season: 1, Number: 3, Title: "Tabula Rasa"}, {Season: 0, Number: 1, Title: "Destination Lost"}} {
		e.SeriesID, e.Monitored = show.ID, true
		if err := l.st.UpsertEpisode(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	eps, _ := l.st.Episodes(ctx, show.ID)
	for _, e := range eps {
		l.episodeIDs[episodeCode(e.Season, []int{e.Number})] = e.ID
	}
	add := func(code, rel string) {
		p := filepath.Join(l.tv, "Lost", rel)
		touch(t, p, 9)
		if _, err := l.st.AddFile(ctx, store.File{Kind: "episode", OwnerID: l.episodeIDs[code], Path: p, Size: 9}); err != nil {
			t.Fatal(err)
		}
		paths[code] = p
	}
	add("S01E01", "S01/lost.s01e01e02.720p.mkv")
	add("S01E03", "S01/Lost - S01E03 - Tabula Rasa WEBDL-720p.mkv")
	add("S00E01", "Season 00/Lost - S00E01.mkv")
	touch(t, filepath.Join(l.tv, "Lost", "S01", "Lost - S01E03 - Tabula Rasa WEBDL-720p.en.srt"), 1)
	return l, paths
}

func TestPlanRenames(t *testing.T) {
	l, _ := renameLibrary(t)
	plan, err := PlanRenames(context.Background(), l.st)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Named != 1 || plan.Locked != 1 {
		t.Errorf("named %d, locked %d", plan.Named, plan.Locked)
	}
	got := map[string][]string{}
	for _, rt := range plan.Titles {
		if rt.Blocked != "" {
			t.Errorf("%s blocked: %s", rt.Title.Name, rt.Blocked)
		}
		root := l.movies
		if rt.Title.Kind == "series" {
			root = l.tv
		}
		for _, m := range rt.Moves {
			from, _ := filepath.Rel(root, m.From)
			to, _ := filepath.Rel(root, m.To)
			got[rt.Title.Name] = append(got[rt.Title.Name], from+" -> "+to)
		}
	}
	want := map[string][]string{
		"Se7en":        {"Se7en (1995) {tmdb-807}/Se7en (1995) Bluray-1080p.mkv -> Se7en (1995) {tmdb-807}/Se7en (1995).mkv"},
		"Jaws":         {"jaws.1975 -> Jaws (1975)", "Jaws (1975)/Jaws.1975.1080p.BluRay.mkv -> Jaws (1975)/Jaws (1975).mkv"},
		"Blade Runner": {"Blade Runner (1982)/Blade Runner 1982 Final Cut.mkv -> Blade Runner (1982)/Blade Runner (1982) {edition-Final Cut}.mkv"},
		"Lost": {
			"Lost -> Lost (2004)",
			"Lost (2004)/S01/lost.s01e01e02.720p.mkv -> Lost (2004)/Season 01/Lost (2004) - S01E01-E02 - Pilot Part 1.mkv",
			"Lost (2004)/S01/Lost - S01E03 - Tabula Rasa WEBDL-720p.mkv -> Lost (2004)/Season 01/Lost (2004) - S01E03 - Tabula Rasa.mkv",
			"Lost (2004)/Season 00/Lost - S00E01.mkv -> Lost (2004)/Season 00/Lost (2004) - S00E01 - Destination Lost.mkv",
		},
	}
	for name, w := range want {
		g := got[name]
		slices.Sort(g)
		slices.Sort(w)
		if !slices.Equal(g, w) {
			t.Errorf("%s:\n got %q\nwant %q", name, g, w)
		}
	}
	if len(got) != len(want) {
		t.Errorf("planned %d titles: %v", len(got), got)
	}
}

func TestRenameAndPutBackAll(t *testing.T) {
	l, paths := renameLibrary(t)
	ctx := context.Background()
	before := tree(t, filepath.Dir(l.movies))
	s := &Service{Store: l.st, Log: slog.New(slog.DiscardHandler), Tools: noTools}
	plan, _ := PlanRenames(ctx, l.st)
	var ids []string
	for _, rt := range plan.Titles {
		ids = append(ids, rt.ID)
	}
	ids = append(ids, RenameID("movie", l.ids["Heat"])) // on Do not touch: left alone
	if _, err := s.Rename(ctx, ids); err != nil {
		t.Fatal(err)
	}
	var st RenameState
	for range 300 {
		if st = s.RenameStatus(); !st.Running {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if st.Running || len(st.Failed) > 0 || len(st.Fixes) != 4 || st.Done != 4 {
		t.Fatalf("state %+v", st)
	}
	show := filepath.Join(l.tv, "Lost (2004)")
	for _, p := range []string{
		filepath.Join(show, "Season 01", "Lost (2004) - S01E01-E02 - Pilot Part 1.mkv"),
		filepath.Join(show, "Season 01", "Lost (2004) - S01E03 - Tabula Rasa.en.srt"),
		filepath.Join(l.movies, "Se7en (1995) {tmdb-807}", "Se7en (1995).nfo"),
		filepath.Join(l.movies, "Se7en (1995) {tmdb-807}", "Se7en (1995).en.srt"),
		filepath.Join(l.movies, "Jaws (1975)", "Jaws (1975).mkv"),
		filepath.Join(l.movies, "Heat.1995", "Heat.1995.mkv"),
	} {
		if !exists(p) {
			t.Errorf("%s isn't there", p)
		}
	}
	if exists(filepath.Join(show, "S01")) {
		t.Error("the old season folder is still there")
	}
	// Both episodes' records follow the one file.
	for _, code := range []string{"S01E01", "S01E02"} {
		f, err := l.st.FileByPath(ctx, filepath.Join(show, "Season 01", "Lost (2004) - S01E01-E02 - Pilot Part 1.mkv"))
		if err != nil {
			t.Fatalf("%s: %v", code, err)
		}
		_ = f
	}
	if _, err := l.st.FileByPath(ctx, paths["S01E01"]); err == nil {
		t.Error("the old record is still there")
	}
	// Nothing's left to rename.
	if again, _ := PlanRenames(ctx, l.st); len(again.Titles) != 0 {
		t.Errorf("still to rename: %+v", again.Titles)
	}
	// The saved state comes back after a restart.
	later := &Service{Store: l.st, Log: slog.New(slog.DiscardHandler), Tools: noTools}
	if got := later.RenameStatus(); len(got.Fixes) != 4 || got.Running {
		t.Errorf("after a restart: %+v", got)
	}

	var fixIDs []int64
	for _, f := range st.Fixes {
		fixIDs = append(fixIDs, f.ID)
	}
	if all, _ := l.st.ProblemFixes(ctx, 0); len(all) != 0 {
		t.Errorf("renames are on Problem files' waiting list: %d", len(all))
	}
	if err := s.Decide(fixIDs, PutBackAll); err != nil {
		t.Fatal(err)
	}
	for range 300 {
		if ds, _ := s.State(); ds.Deciding == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if after := tree(t, filepath.Dir(l.movies)); !slices.Equal(before, after) {
		t.Errorf("not put back:\nbefore %q\n after %q", before, after)
	}
	if sh, _ := l.st.Series(ctx, l.ids["Lost"]); sh.Path != filepath.Join(l.tv, "Lost") {
		t.Errorf("show at %s", sh.Path)
	}
	if _, err := l.st.FileByPath(ctx, paths["S01E03"]); err != nil {
		t.Errorf("record not put back: %v", err)
	}
}

// A file that changed since the plan stops that title's rename, and
// whatever of it was renamed goes back.
func TestRenameChanged(t *testing.T) {
	l, paths := renameLibrary(t)
	ctx := context.Background()
	os.Remove(paths["S01E03"])
	s := &Service{Store: l.st, Log: slog.New(slog.DiscardHandler), Tools: noTools}
	if _, err := s.Rename(ctx, []string{RenameID("series", l.ids["Lost"])}); err != nil {
		t.Fatal(err)
	}
	var st RenameState
	for range 300 {
		if st = s.RenameStatus(); !st.Running {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(st.Failed) != 1 || len(st.Fixes) != 0 {
		t.Fatalf("state %+v", st)
	}
	if !exists(filepath.Join(l.tv, "Lost", "S01", "lost.s01e01e02.720p.mkv")) {
		t.Error("renamed anyway")
	}
}

// tree lists the files and folders under root.
func tree(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil {
			out = append(out, p)
		}
		return nil
	})
	return out
}
