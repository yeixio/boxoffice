package search

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/yeixio/boxoffice/internal/downloader"
	"github.com/yeixio/boxoffice/internal/store"
	"github.com/yeixio/boxoffice/internal/store/storetest"
)

func torrentFile(t *testing.T, name string) []byte {
	t.Helper()
	info := metainfo.Info{Name: name, PieceLength: 16 << 10, Length: 20 << 10, Pieces: make([]byte, 40)}
	ib, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	(&metainfo.MetaInfo{InfoBytes: ib}).Write(&b)
	return b.Bytes()
}

func torznabItem(title, guid string, size int64, seeders int, extra string) string {
	return fmt.Sprintf(`<item><title>%s</title><guid>%s</guid><link>{{base}}/dl/%s</link><pubDate>Mon, 02 Jan 2026 15:04:05 +0000</pubDate>
<enclosure url="{{base}}/dl/%s" length="%d" type="application/x-bittorrent"/>
<torznab:attr name="category" value="2040"/><torznab:attr name="seeders" value="%d"/><torznab:attr name="peers" value="%d"/>%s</item>`,
		title, guid, guid, guid, size, seeders, seeders+3, extra)
}

const magnetFor = "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567&dn=The.Matrix.1999.1080p.WEB-DL-MAG"

func tracker(t *testing.T, items ...string) *httptest.Server {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/dl/mag":
			// What Prowlarr does for a site with magnet links only.
			http.Redirect(w, r, magnetFor, http.StatusFound)
		case strings.HasPrefix(r.URL.Path, "/dl/"):
			w.Write(torrentFile(t, strings.TrimPrefix(r.URL.Path, "/dl/")))
		default:
			body := `<?xml version="1.0"?><rss version="2.0" xmlns:torznab="http://torznab.com/schemas/2015/feed"><channel>` + strings.Join(items, "\n") + `</channel></rss>`
			io.WriteString(w, strings.ReplaceAll(body, "{{base}}", srv.URL))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func torrentSetup(t *testing.T, usenet, torznab string) (*Service, *store.Store, store.Movie) {
	st := storetest.Open(t)
	ctx := context.Background()
	st.UpsertIndexer(ctx, store.Indexer{Name: "Usenet", Protocol: "usenet", Kind: "newznab", URL: usenet, APIKey: "k", EnableSearch: true, Categories: []int{2000}})
	st.UpsertIndexer(ctx, store.Indexer{Name: "Tracker", Protocol: "torrent", Kind: "torznab", URL: torznab, APIKey: "k", EnableSearch: true, Categories: []int{2000}})
	ps, _ := st.Profiles(ctx)
	m, err := st.AddMovie(ctx, store.Movie{TMDBID: 603, IMDBID: "tt0133093", Title: "The Matrix", Year: 1999, ProfileID: ps[1].ID, RootFolder: "/m", Path: "/m/The Matrix (1999)", Monitored: true})
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	eng := &downloader.Engine{Store: st, Dir: t.TempDir(), NZBDir: t.TempDir(), Log: log}
	return &Service{Store: st, Engine: eng, Client: &Client{}, Log: log}, st, m
}

func TestTorznabResults(t *testing.T) {
	usenet, _ := indexer(t, item("The.Matrix.1999.1080p.WEB-DL.DDP5.1-NZB", "n", 7e9))
	tor := tracker(t,
		torznabItem("The.Matrix.1999.1080p.WEB-DL.DDP5.1-TOR", "a", 7e9, 40,
			`<torznab:attr name="infohash" value="ABCDEF0123456789ABCDEF0123456789ABCDEF01"/><torznab:attr name="minimumratio" value="1.5"/><torznab:attr name="minimumseedtime" value="259200"/><torznab:attr name="downloadvolumefactor" value="0"/>`),
		torznabItem("The.Matrix.1999.1080p.WEB-DL.DDP5.1-DEAD", "b", 7e9, 0, ""),
		torznabItem("The.Matrix.1999.1080p.WEB-DL-MAG", "mag", 6e9, 9, ""),
	)
	s, st, m := torrentSetup(t, usenet.URL, tor.URL)
	ctx := context.Background()

	// With torrents off, the tracker isn't asked.
	res, err := s.Movie(ctx, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if res.Searched != 1 || len(res.Releases) != 1 {
		t.Fatalf("searched %d, %d releases", res.Searched, len(res.Releases))
	}

	downloader.SaveSettings(ctx, st, downloader.Settings{Enabled: true})
	downloader.SaveTorrentSettings(ctx, st, downloader.TorrentSettings{Enabled: true, MinSeeders: 1, PreferUsenet: true, Active: 3})
	s.tsetAt = s.tsetAt.AddDate(-1, 0, 0)
	res, err = s.Movie(ctx, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if res.Searched != 2 || len(res.Releases) != 4 {
		t.Fatalf("searched %d, %d releases", res.Searched, len(res.Releases))
	}
	by := map[string]Candidate{}
	for _, c := range res.Releases {
		by[c.GUID] = c
	}
	// Same quality: Usenet first, then the torrent most people share.
	if res.Releases[0].GUID != "n" || res.Releases[1].GUID != "a" || res.Releases[2].GUID != "mag" {
		t.Fatalf("order %s %s %s", res.Releases[0].GUID, res.Releases[1].GUID, res.Releases[2].GUID)
	}
	a := by["a"]
	if !a.Accepted || a.Seeders != 40 || a.Peers != 43 || a.MinRatio != 1.5 || a.MinSeed != 259200 || !a.Freeleech || a.InfoHash != "abcdef0123456789abcdef0123456789abcdef01" {
		t.Fatalf("torrent %+v", a)
	}
	if dead := by["b"]; dead.Accepted || !strings.Contains(strings.Join(dead.Rejections, ";"), "no seeders") {
		t.Fatalf("dead torrent %+v", dead)
	}

	d, err := s.Grab(ctx, a.Key)
	if err != nil {
		t.Fatal(err)
	}
	if d.Protocol != store.ProtocolTorrent || d.Kind != "movie" || d.TitleID != m.ID || d.Size != 20<<10 {
		t.Fatalf("download %+v", d)
	}
	rec, err := st.TorrentFor(ctx, d.ID)
	if err != nil || rec.MinRatio != 1.5 || rec.MinSeed.Hours() != 72 || rec.Indexer != "Tracker" {
		t.Fatalf("torrent %+v %v", rec, err)
	}
	// A download link that sends Box Office to a magnet link.
	d, err = s.Grab(ctx, by["mag"].Key)
	if err != nil {
		t.Fatal(err)
	}
	if rec, _ := st.TorrentFor(ctx, d.ID); rec.Magnet != magnetFor || d.Size != 6e9 {
		t.Fatalf("magnet %+v %+v", rec, d)
	}
}

func TestTorrentsEitherWay(t *testing.T) {
	usenet, _ := indexer(t, item("The.Matrix.1999.1080p.WEB-DL.DDP5.1-NZB", "n", 7e9))
	tor := tracker(t, torznabItem("The.Matrix.1999.1080p.WEB-DL.DDP5.1-TOR", "a", 7e9, 40, ""))
	s, st, m := torrentSetup(t, usenet.URL, tor.URL)
	ctx := context.Background()
	downloader.SaveTorrentSettings(ctx, st, downloader.TorrentSettings{Enabled: true, MinSeeders: 50, PreferUsenet: false, Active: 3})
	res, err := s.Movie(ctx, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range res.Releases {
		if c.GUID == "a" && (c.Accepted || !strings.Contains(strings.Join(c.Rejections, ";"), "only 40 people are sharing it whole")) {
			t.Fatalf("torrent %+v", c)
		}
	}
}
