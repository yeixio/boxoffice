package books

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yeixio/boxoffice/internal/audible"
	"github.com/yeixio/boxoffice/internal/mediatypes"
	"github.com/yeixio/boxoffice/internal/store"
	"github.com/yeixio/boxoffice/internal/store/storetest"
)

func TestAudio(t *testing.T) {
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/1.0/catalog/products":
			asked++
			if r.URL.Query().Get("title") != "The Hobbit" {
				fmt.Fprint(w, `{"products":[]}`)
				return
			}
			fmt.Fprint(w, `{"products":[{"asin":"B0099SQW94","title":"The Hobbit","authors":[{"name":"J.R.R. Tolkien"}],"narrators":[{"name":"Andy Serkis"}],"runtime_length_min":600}]}`)
		case "/books/B0099SQW94":
			fmt.Fprint(w, `{"asin":"B0099SQW94","narrators":[{"name":"Andy Serkis"}],"runtimeLengthMin":611}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	ac := audible.New("test")
	ac.Audible, ac.Audnexus, ac.Spacing = srv.URL, srv.URL, time.Millisecond

	st := storetest.Open(t)
	ctx := context.Background()
	a, _ := st.AddAuthor(ctx, store.Author{OLKey: "OL26320A", Name: "J.R.R. Tolkien"})
	st.UpsertBook(ctx, store.Book{AuthorID: a.ID, OLKey: "OL262758W", Title: "The Hobbit", WantAudiobook: true})
	st.UpsertBook(ctx, store.Book{AuthorID: a.ID, OLKey: "OL27448W", Title: "The Lord of the Rings"})
	st.UpsertBook(ctx, store.Book{AuthorID: a.ID, OLKey: "OL1W", Title: "Unfinished Tales"})
	bs, _ := st.Books(ctx, a.ID)
	ids := map[string]int64{}
	for _, b := range bs {
		ids[b.Title] = b.ID
	}
	// The Lord of the Rings is on disk, in two parts whose tags name the
	// narrator; Unfinished Tales is neither wanted nor there.
	dir := filepath.Join(t.TempDir(), "The Lord of the Rings")
	os.MkdirAll(filepath.Join(dir, "CD2"), 0o755)
	for _, f := range []string{"01.m4b", "CD2/02.mp3", "cover.jpg"} {
		os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o644)
	}
	st.AddFile(ctx, store.File{Kind: store.Audiobook, OwnerID: ids["The Lord of the Rings"], Path: dir, Size: 1234})
	probed := 0
	s := &Service{Store: st, Audible: ac, ProbeAudio: func(ctx context.Context, p string) (FileInfo, error) {
		probed++
		if strings.HasSuffix(p, ".jpg") {
			t.Errorf("timed %s", p)
		}
		return FileInfo{Seconds: 1800.4, Narrator: "Rob Inglis"}, nil
	}}

	s.audioAll(ctx) // Audiobooks is off
	if asked != 0 || probed != 0 {
		t.Fatalf("looked up with Audiobooks off: %d %d", asked, probed)
	}
	mediatypes.SetEnabled(ctx, st, store.Audiobook, true)
	s.audioAll(ctx)
	if asked != 2 || probed != 2 {
		t.Fatalf("asked %d, probed %d", asked, probed)
	}
	hobbit, _ := st.Book(ctx, ids["The Hobbit"])
	if hobbit.ASIN != "B0099SQW94" || hobbit.Minutes != 611 || strings.Join(hobbit.Narrators, ",") != "Andy Serkis" || hobbit.AudioAt.IsZero() {
		t.Fatalf("hobbit %+v", hobbit)
	}
	lotr, _ := st.Book(ctx, ids["The Lord of the Rings"])
	if lotr.ASIN != "" || lotr.DiskSeconds != 3601 || strings.Join(lotr.Narrators, ",") != "Rob Inglis" || !lotr.DiskTimed() {
		t.Fatalf("lotr %+v", lotr)
	}
	if tales, _ := st.Book(ctx, ids["Unfinished Tales"]); !tales.AudioAt.IsZero() {
		t.Fatalf("looked up a book not wanted")
	}

	// Nothing more to do until a month passes or the copy changes.
	s.audioAll(ctx)
	if asked != 2 || probed != 2 {
		t.Fatalf("asked again: %d %d", asked, probed)
	}
	f := lotr.AudiobookFile
	st.SetFileSize(ctx, f.ID, 5678)
	s.audioAll(ctx)
	if asked != 2 || probed != 4 {
		t.Fatalf("copy not timed again: %d %d", asked, probed)
	}

	// Refreshing the author looks them up again.
	st.RedoAuthorDetails(ctx, a.ID, "")
	if left, _ := st.AudiobooksToDetail(ctx, time.Now().Add(-time.Hour), 10); len(left) != 2 {
		t.Fatalf("to look up again: %d", len(left))
	}
}

func TestParseAudioProbe(t *testing.T) {
	info, err := ParseAudioProbe([]byte(`{"format":{"duration":"3725.5","tags":{"title":"x","Composer":"Stephen Fry"}}}`))
	if err != nil || info.Seconds != 3725.5 || info.Narrator != "Stephen Fry" {
		t.Fatalf("%+v %v", info, err)
	}
	info, _ = ParseAudioProbe([]byte(`{"format":{"duration":"1","tags":{"composer":"A","narrator":"B"}}}`))
	if info.Narrator != "B" {
		t.Fatalf("narrator %q", info.Narrator)
	}
	if got := strings.Join(splitNames("Kate Reading & Michael Kramer; Full Cast, Kate Reading"), "|"); got != "Kate Reading|Michael Kramer|Full Cast" {
		t.Fatalf("names %q", got)
	}
}
