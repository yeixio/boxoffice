package downloader

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/yeixio/boxoffice/internal/store"
)

// After an update, finished downloads that couldn't go into the library
// are tried once more, once per version; others are left be.
func TestRetryImports(t *testing.T) {
	e, st := fileEngine(t)
	ctx := context.Background()
	lib := t.TempDir()
	profiles, _ := st.Profiles(ctx)
	m, err := st.AddMovie(ctx, store.Movie{TMDBID: 1, Title: "Test Movie", Year: 2024, ProfileID: profiles[0].ID, RootFolder: lib, Path: filepath.Join(lib, "Test Movie (2024)"), Monitored: true})
	if err != nil {
		t.Fatal(err)
	}
	add := func(folder, msg string) store.Download {
		write(t, filepath.Join(e.Dir, folder, "test.movie.mkv"), 5000)
		d, err := st.AddDownload(ctx, store.Download{Name: folder, Kind: "movie", TitleID: m.ID, Folder: folder})
		if err != nil {
			t.Fatal(err)
		}
		d.Folder = folder
		st.SaveDownloadProgress(ctx, d)
		st.SetDownloadStatus(ctx, d.ID, store.DownloadCompleted, msg)
		return d
	}
	failed := add("Test.Movie.2024.1080p", "Downloaded, but it couldn't go into the library yet: no. It's in the downloads folder until you choose Move into library.")
	untried := add("Test.Movie.2024.720p", "Downloaded to Test.Movie.2024.720p. Moving downloads into the library is off, so it's waiting there.")

	// Off: nothing's tried.
	SaveSettings(ctx, st, Settings{Enabled: true})
	if n, err := e.RetryImports(ctx, "v1"); err != nil || n != 0 {
		t.Fatalf("%d %v", n, err)
	}
	SaveSettings(ctx, st, Settings{Enabled: true, Import: true})
	if n, err := e.RetryImports(ctx, "v2"); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	d, _ := st.Download(ctx, failed.ID)
	if d.ImportedTo == "" || d.Status != store.DownloadCompleted {
		t.Fatalf("%+v", d)
	}
	if _, err := os.Stat(filepath.Join(m.Path, "Test Movie (2024).mkv")); err != nil {
		t.Fatal("not in the library")
	}
	if d, _ := st.Download(ctx, untried.ID); d.ImportedTo != "" {
		t.Fatal("one never tried was moved in")
	}
	// Once per version.
	again := add("Test.Movie.2024.2160p", "Downloaded, but it couldn't go into the library yet: no.")
	if n, _ := e.RetryImports(ctx, "v2"); n != 0 {
		t.Fatal("retried twice for one version")
	}
	if d, _ := st.Download(ctx, again.ID); d.ImportedTo != "" {
		t.Fatal("moved in")
	}
}

// Videos a pack left over, unmatched, are tried again after an update
// (and by Move the rest into library); ones that still can't be matched
// keep waiting, said as before.
func TestRetryImportsLeftOver(t *testing.T) {
	e, st := fileEngine(t)
	ctx := context.Background()
	lib := t.TempDir()
	profiles, _ := st.Profiles(ctx)
	show, err := st.AddSeries(ctx, store.Series{TMDBID: 9, Title: "Orbital Station", Year: 1993, ProfileID: profiles[0].ID, RootFolder: lib, Path: filepath.Join(lib, "Orbital Station (1993)"), Monitored: true, Seasons: []store.Season{{Number: 1, Monitored: true}, {Number: 2, Monitored: true}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range orbital() {
		e.ID, e.SeriesID, e.Monitored = 0, show.ID, true
		st.UpsertEpisode(ctx, e)
	}
	add := func(folder string, files ...string) store.Download {
		for _, f := range files {
			write(t, filepath.Join(e.Dir, folder, f), 5000)
		}
		d, err := st.AddDownload(ctx, store.Download{Name: folder, Kind: "series", TitleID: show.ID, Folder: folder})
		if err != nil {
			t.Fatal(err)
		}
		d.Folder = folder
		st.SaveDownloadProgress(ctx, d)
		st.SetDownloadImported(ctx, d.ID, filepath.Join(show.Path, "Season 01"))
		st.SetDownloadStatus(ctx, d.ID, store.DownloadCompleted, "Moved into the library at "+filepath.Join(show.Path, "Season 01")+", but 2 videos couldn't be matched to an episode, so they're still in the downloads folder.")
		d, _ = st.Download(ctx, d.ID)
		return d
	}
	pack := add("Orbital Station S01-S02 (1080p DVD)", "Season 2/01 - The Homecoming.mkv", "Season 2/02 - Crossfire.mkv")
	stuck := add("Orbital Station S01-S02 (720p DVD)", "8f2c1e9a7b.mkv")
	done, _ := st.Download(ctx, pack.ID)
	done.Message = "Moved into the library at /x"
	for d, want := range map[*store.Download]bool{&pack: true, &stuck: true, &done: false} {
		if got := e.CanImportRest(*d); got != want {
			t.Errorf("%s (%q): %v", d.Name, d.Message, got)
		}
	}
	SaveSettings(ctx, st, Settings{Enabled: true, Import: true})
	if n, err := e.RetryImports(ctx, "v2"); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	if p := filepath.Join(show.Path, "Season 02", "Orbital Station (1993) - S02E02 - Crossfire.mkv"); !fileExists(p) {
		t.Errorf("%s missing", p)
	}
	if d, _ := st.Download(ctx, pack.ID); d.ImportedTo != filepath.Join(show.Path, "Season 02") || e.CanImportRest(d) {
		t.Errorf("%+v", d)
	}
	d, _ := st.Download(ctx, stuck.ID)
	if !e.CanImportRest(d) || !fileExists(filepath.Join(e.Dir, stuck.Folder, "8f2c1e9a7b.mkv")) {
		t.Errorf("the unmatched video should still wait: %+v", d)
	}
}
