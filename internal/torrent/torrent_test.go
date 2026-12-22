package torrent

import (
	"bytes"
	"context"
	"crypto/rand"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
)

// MakeTestTorrent writes a folder of files in dir and returns the .torrent
// for it, for tests here and in the downloader.
func makeTorrent(t *testing.T, dir, name string, files map[string]int) []byte {
	t.Helper()
	root := filepath.Join(dir, name)
	for f, n := range files {
		p := filepath.Join(root, f)
		os.MkdirAll(filepath.Dir(p), 0o755)
		b := make([]byte, n)
		rand.Read(b)
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	info := metainfo.Info{PieceLength: 64 << 10}
	if err := info.BuildFromFilePath(root); err != nil {
		t.Fatal(err)
	}
	ib, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	mi := metainfo.MetaInfo{InfoBytes: ib}
	var b bytes.Buffer
	if err := mi.Write(&b); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func local(t *testing.T) *Client {
	t.Helper()
	c, err := New(Config{Local: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestDownloadFromAPeer(t *testing.T) {
	src := t.TempDir()
	mi := makeTorrent(t, src, "Some.Movie.2001.1080p", map[string]int{"movie.mkv": 900 << 10, "Subs/en.srt": 3000})
	hash, name, size, err := Check(Source{Metainfo: mi})
	if err != nil || name != "Some.Movie.2001.1080p" || size != 900<<10+3000 || len(hash) != 40 {
		t.Fatalf("Check = %q %q %d %v", hash, name, size, err)
	}

	seeder := local(t)
	st, err := seeder.Add(Source{Metainfo: mi}, src)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
	st.Download()
	if !st.Complete() {
		t.Fatal("the seeder should have every file")
	}

	leech := local(t)
	dst := t.TempDir()
	lt, err := leech.Add(Source{Metainfo: mi}, dst)
	if err != nil {
		t.Fatal(err)
	}
	if fs := lt.Files(); lt.Root() != "Some.Movie.2001.1080p" || len(fs) != 2 || fs[1].Path != filepath.Join("Some.Movie.2001.1080p", "movie.mkv") ||
		fs[1].Rel != "movie.mkv" || fs[0].Rel != filepath.Join("Subs", "en.srt") {
		t.Fatalf("root %q files %v", lt.Root(), fs)
	}
	lt.Download()
	lt.AddClientPeer(seeder)
	waitFor(t, "the download", lt.Complete)
	want, _ := os.ReadFile(filepath.Join(src, "Some.Movie.2001.1080p", "movie.mkv"))
	got, err := os.ReadFile(filepath.Join(dst, "Some.Movie.2001.1080p", "movie.mkv"))
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("the movie didn't come whole: %v", err)
	}
	if s := lt.Stats(); s.Downloaded < 900<<10 {
		t.Errorf("downloaded %d", s.Downloaded)
	}
	waitFor(t, "the seeder's count", func() bool { return st.Stats().Uploaded >= 900<<10 })
	if r := Ratio(st.Stats().Uploaded, st.Size()); r < 0.99 {
		t.Errorf("ratio %v", r)
	}
}

func TestMagnetGetsItsFilesFromAPeer(t *testing.T) {
	src := t.TempDir()
	mi := makeTorrent(t, src, "Show.S01E01", map[string]int{"ep.mkv": 300 << 10})
	seeder := local(t)
	st, _ := seeder.Add(Source{Metainfo: mi}, src)
	st.Verify(context.Background())
	st.Download()

	m, _ := metainfo.Load(bytes.NewReader(mi))
	magnet := "magnet:?xt=urn:btih:" + m.HashInfoBytes().HexString()
	if !IsMagnet(magnet) {
		t.Fatalf("%q isn't a magnet", magnet)
	}
	leech := local(t)
	lt, err := leech.Add(Source{Magnet: magnet}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if lt.HasInfo() {
		t.Fatal("a magnet has no files until a peer sends them")
	}
	lt.AddClientPeer(seeder)
	select {
	case <-lt.GotInfo():
	case <-time.After(30 * time.Second):
		t.Fatal("no files from the peer")
	}
	if lt.Name() != "Show.S01E01" || lt.Size() != 300<<10 {
		t.Fatalf("name %q size %d", lt.Name(), lt.Size())
	}
	again, err := lt.Metainfo()
	if err != nil {
		t.Fatal(err)
	}
	if h, _, _, err := Check(Source{Metainfo: again}); err != nil || h != lt.Hash() {
		t.Fatalf("saved .torrent: %v %v", h, err)
	}
	lt.Download()
	waitFor(t, "the download", lt.Complete)
}

func TestHoldStopsFetching(t *testing.T) {
	src := t.TempDir()
	mi := makeTorrent(t, src, "x", map[string]int{"a.bin": 600 << 10})
	seeder := local(t)
	st, _ := seeder.Add(Source{Metainfo: mi}, src)
	st.Verify(context.Background())
	st.Download()

	leech := local(t)
	lt, _ := leech.Add(Source{Metainfo: mi}, t.TempDir())
	lt.Hold()
	lt.Download()
	lt.AddClientPeer(seeder)
	time.Sleep(1500 * time.Millisecond)
	if lt.Done() != 0 {
		t.Fatalf("held, it fetched %d bytes", lt.Done())
	}
	lt.Release()
	waitFor(t, "the download", lt.Complete)
}

func TestCheckRefusesOtherFiles(t *testing.T) {
	if _, _, _, err := Check(Source{Metainfo: []byte("<nzb/>")}); err != ErrNotTorrent {
		t.Fatal(err)
	}
	if _, _, _, err := Check(Source{Magnet: "magnet:?xt=urn:btih:zz"}); err != ErrNotTorrent {
		t.Fatal(err)
	}
}
