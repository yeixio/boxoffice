package downloader

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/yeixio/boxoffice/internal/store"
	"github.com/yeixio/boxoffice/internal/store/storetest"
)

func TestReleaseSeasons(t *testing.T) {
	for name, want := range map[string][2]int{
		"Orbital Station S01-S07 (1080p DVD x265 10bit AAC 5.1 Group)-xpost": {1, 7},
		"Orbital.Station.S01-07.1080p":                                       {1, 7},
		"Orbital Station Seasons 1-3 720p":                                   {1, 3},
		"Orbital.Station.Season.2.1080p":                                     {2, 2},
		"Orbital.Station.S04.1080p":                                          {4, 4},
		"Orbital.Station.S01E02.1080p":                                       {0, 0},
		"Orbital.Station.S01-E02.1080p":                                      {0, 0},
		"Orbital.Station.2019.1080p":                                         {0, 0},
	} {
		if lo, hi := releaseSeasons(name); lo != want[0] || hi != want[1] {
			t.Errorf("%s: %d-%d, want %d-%d", name, lo, hi, want[0], want[1])
		}
	}
	if got := releaseSeason("Orbital Station S01-S07 (1080p)"); got != 0 {
		t.Errorf("a run of seasons is read as season %d", got)
	}
}

func TestFolderSeason(t *testing.T) {
	for rel, want := range map[string]int{
		"Season 3/05 - Title.mkv":                 3,
		"Orbital Station S01-S07/Season 03/x.mkv": 3,
		"Orbital.Station.S02.1080p/Extras/x.mkv":  2,
		"Orbital.Station.S01-S07.1080p/x.mkv":     0,
		"x.mkv":                                   0,
	} {
		if got := folderSeason(rel); got != want {
			t.Errorf("%s: %d, want %d", rel, got, want)
		}
	}
}

// orbital is a made-up show whose pilot TMDB splits in two, while the
// DVD pack has it as one double-length video, so the DVD's numbers run one
// behind TMDB's for the rest of the season.
func orbital() []store.Episode {
	var eps []store.Episode
	add := func(s, n int, title string) {
		eps = append(eps, store.Episode{ID: int64(s*100 + n), Season: s, Number: n, Title: title})
	}
	add(1, 1, "Arrival (1)")
	add(1, 2, "Arrival (2)")
	add(1, 3, "Old Debts")
	add(1, 4, "The Quiet Hour")
	add(2, 1, "The Homecoming")
	add(2, 2, "Crossfire")
	add(2, 3, "Blood Oath")
	add(3, 1, "The Search (1)")
	add(3, 2, "The Search (2)")
	add(0, 1, "Behind the Station")
	return eps
}

func TestNameTarget(t *testing.T) {
	eps := orbital()
	for _, c := range []struct {
		rel     string
		lo, hi  int
		season  int
		numbers []int
	}{
		// The DVD's double pilot is both of TMDB's parts.
		{"Season 1/01 - Arrival.mkv", 1, 7, 1, []int{1, 2}},
		// Named by title, the DVD's number (2) is passed over.
		{"Season 1/02 - Old Debts.mkv", 1, 7, 1, []int{3}},
		{"Season 1/Orbital Station - The Quiet Hour.mkv", 1, 7, 1, []int{4}},
		// No folder: the title among the release's seasons.
		{"Crossfire.mkv", 1, 7, 2, []int{2}},
		{"Orbital Station - 203 - Blood Oath.mkv", 1, 7, 2, []int{3}},
		// A part named on its own.
		{"Season 3/02 - The Search, Part II.mkv", 1, 7, 3, []int{2}},
		// Numbers alone, in a season's folder.
		{"Season 2/E01.mkv", 1, 7, 2, []int{1}},
		{"Season 2/202.mkv", 1, 7, 2, []int{2}},
		{"Orbital.Station.S02.1080p/03.mkv", 0, 0, 2, []int{3}},
	} {
		got, ok := nameTarget(c.rel, eps, c.lo, c.hi)
		if !ok || got.season != c.season || !slices.Equal(got.numbers, c.numbers) {
			t.Errorf("%s: %+v %v, want S%02d %v", c.rel, got, ok, c.season, c.numbers)
		}
	}
	for _, c := range []struct {
		rel    string
		lo, hi int
	}{
		{"8f2c1e9a7b.mkv", 1, 7},                   // a hash
		{"05.mkv", 1, 7},                           // a number, but which season's?
		{"Season 2/03 - Something Else.mkv", 1, 7}, // the number's title isn't this one
		{"Season 1/Arrival (3).mkv", 1, 7},         // no third part
		{"The Homecoming.mkv", 3, 7},               // not one of the release's seasons
	} {
		if got, ok := nameTarget(c.rel, eps, c.lo, c.hi); ok {
			t.Errorf("%s: matched to %+v", c.rel, got)
		}
	}
}

// A pack of several seasons, one folder each, whose videos are hashes
// that carry only their title in their tags: every season's go in, not
// only the first's.
func TestImportMultiSeasonPack(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	lib := t.TempDir()
	profiles, _ := st.Profiles(ctx)
	show, err := st.AddSeries(ctx, store.Series{TMDBID: 9, Title: "Orbital Station", Year: 1993, Runtime: 45, ProfileID: profiles[0].ID, RootFolder: lib, Path: filepath.Join(lib, "Orbital Station (1993)"), Monitored: true, Seasons: []store.Season{{Number: 1, Monitored: true}, {Number: 2, Monitored: true}, {Number: 3, Monitored: true}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range orbital() {
		e.ID, e.SeriesID, e.Monitored = 0, show.ID, true
		if err := st.UpsertEpisode(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	dl := t.TempDir()
	tags := map[string]VideoTags{}
	files := map[string]VideoTags{
		// By title tag, in season folders; the second season's titles
		// are also checked against the first's.
		"Season 1/a01.mkv": {Title: "Old Debts"},
		"Season 1/a02.mkv": {Title: "The Quiet Hour"},
		"Season 2/b01.mkv": {Title: "The Homecoming"},
		"Season 2/b02.mkv": {Title: "Crossfire"},
		// An episode tag alone, told which season by its folder.
		"Season 2/b03.mkv": {Episode: 3},
		// A title tag, no folder: among the release's seasons.
		"c01.mkv": {Title: "The Search (1)"},
		// Named outright.
		"Season 3/02 - The Search (2).mkv": {},
		// A title no episode has.
		"Season 3/zz.mkv": {Title: "Bonus Reel"},
	}
	for rel, tg := range files {
		os.MkdirAll(filepath.Join(dl, filepath.Dir(rel)), 0o755)
		os.WriteFile(filepath.Join(dl, rel), make([]byte, 5000), 0o644)
		tags[filepath.Base(rel)] = tg
	}
	li := &LibraryImporter{Store: st, Tags: func(_ context.Context, p string) (VideoTags, error) {
		return tags[filepath.Base(p)], nil
	}}
	d := store.Download{Kind: "series", TitleID: show.ID, Name: "Orbital Station S01-S07 (1080p DVD x265 10bit AAC 5.1 Group)-xpost"}
	_, err = li.Import(ctx, d, dl, listFiles(dl))
	var left *LeftOverError
	if !errors.As(err, &left) || len(left.Left) != 1 || left.Left[0] != filepath.Join("Season 3", "zz.mkv") {
		t.Fatalf("err %v", err)
	}
	want := map[string]string{
		"S01E03": "Old Debts", "S01E04": "The Quiet Hour",
		"S02E01": "The Homecoming", "S02E02": "Crossfire", "S02E03": "Blood Oath",
		"S03E01": "The Search (1)", "S03E02": "The Search (2)",
	}
	eps, _ := st.Episodes(ctx, show.ID)
	for _, e := range eps {
		code := fmt.Sprintf("S%02dE%02d", e.Season, e.Number)
		_, wanted := want[code]
		if (e.File != nil) != wanted {
			t.Errorf("%s: file %+v", code, e.File)
		}
	}
	p := filepath.Join(show.Path, "Season 02", "Orbital Station (1993) - S02E03 - Blood Oath.mkv")
	if !fileExists(p) {
		t.Errorf("%s missing", p)
	}
}

func TestToldEpisodes(t *testing.T) {
	eps := orbital()
	for title, want := range map[string][]int{
		// The DVD counts the pilot as two; TMDB has it as two parts.
		"Orbital Station (S01E01E02) Arrival": {1, 2},
		// Numbered one ahead of TMDB: the title wins.
		"Orbital Station (S01E04) Old Debts": {3},
		// No title, or one no episode has: the number.
		"Orbital Station S01E04 1080p":        {4},
		"Orbital Station (S02E02) Some Other": {2},
	} {
		if _, got := toldEpisodes(title, eps); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", title, got, want)
		}
	}
}

// A whole-show pack grabbed for one season's missing episodes also fills
// the show's other monitored episodes that are missing, and replaces
// copies the profile wants upgraded, monitored or not; better copies and
// missing episodes not monitored are left alone.
func TestImportPackFillsOthers(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	lib := t.TempDir()
	profiles, _ := st.Profiles(ctx)
	show, err := st.AddSeries(ctx, store.Series{TMDBID: 9, Title: "Orbital Station", Year: 1993, Runtime: 45, ProfileID: profiles[0].ID, RootFolder: lib, Path: filepath.Join(lib, "Orbital Station (1993)"), Monitored: true, Seasons: []store.Season{{Number: 1, Monitored: true}, {Number: 2, Monitored: true}, {Number: 3, Monitored: true}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range orbital() {
		e.ID, e.SeriesID, e.Monitored = 0, show.ID, !(e.Season == 3 && e.Number == 2 || e.Season == 2 && e.Number == 3)
		st.UpsertEpisode(ctx, e)
	}
	eps, _ := st.Episodes(ctx, show.ID)
	byCode := map[string]store.Episode{}
	var grabbed []int64
	for _, e := range eps {
		byCode[fmt.Sprintf("S%02dE%02d", e.Season, e.Number)] = e
		if e.Season == 1 {
			grabbed = append(grabbed, e.ID)
		}
	}
	// S02E01 has an SDTV copy, as does S02E03, which isn't monitored:
	// both are upgraded. S02E02 has a Blu-ray one, which is better.
	old := map[string]int{"S02E01": 1, "S02E02": 11, "S02E03": 1}
	for code, q := range old {
		p := filepath.Join(show.Path, "Season 02", code+".mkv")
		write(t, p, 100)
		st.AddFile(ctx, store.File{Kind: "episode", OwnerID: byCode[code].ID, Path: p, Quality: q})
	}
	dl := t.TempDir()
	tags := map[string]VideoTags{}
	for i, title := range []string{
		"Orbital Station (S01E01E02) Arrival", "Orbital Station (S01E03) Old Debts", "Orbital Station (S01E04) The Quiet Hour",
		"Orbital Station (S02E01) The Homecoming", "Orbital Station (S02E02) Crossfire", "Orbital Station (S02E03) Blood Oath",
		"Orbital Station (S03E01) The Search (1)", "Orbital Station (S03E02) The Search (2)",
	} {
		name := fmt.Sprintf("%02x9f3c1e.mkv", i)
		write(t, filepath.Join(dl, name), 5000)
		tags[name] = VideoTags{Title: title}
	}
	li := &LibraryImporter{Store: st, Tags: func(_ context.Context, p string) (VideoTags, error) {
		return tags[filepath.Base(p)], nil
	}}
	d := store.Download{Kind: "series", TitleID: show.ID, EpisodeIDs: grabbed, Name: "Orbital Station S01-S03 (1080p AI Upscale DVD x265 10bit AC3 5.1 Group)"}
	if _, err := li.Import(ctx, d, dl, listFiles(dl)); err != nil {
		t.Fatal(err)
	}
	got, _ := st.Episodes(ctx, show.ID)
	for _, e := range got {
		code := fmt.Sprintf("S%02dE%02d", e.Season, e.Number)
		if e.Season == 0 {
			continue
		}
		// The upscale counts as a WEBRip 1080p.
		replaced := e.File != nil && e.File.Quality == 9
		// A file of two episodes is kept on the first.
		want := code != "S02E02" && code != "S03E02" && code != "S01E02"
		if replaced != want {
			t.Errorf("%s: %+v", code, e.File)
		}
	}
	if p := filepath.Join(show.Path, "Season 01", "Orbital Station (1993) - S01E01-E02 - Arrival (1).mkv"); !fileExists(p) {
		t.Errorf("%s missing", p)
	}
}
