package downloader

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/yeixio/boxoffice/internal/store"
	"github.com/yeixio/boxoffice/internal/store/storetest"
	"github.com/yeixio/boxoffice/internal/torrent"
	"github.com/yeixio/boxoffice/internal/vpn"
)

// seeder shares a release made of the given files from a client of its
// own, on this computer, and gives its .torrent.
func seeder(t *testing.T, name string, files map[string][]byte) (*torrent.Client, *torrent.Torrent, []byte) {
	t.Helper()
	dir := t.TempDir()
	for f, data := range files {
		p := filepath.Join(dir, name, f)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	info := metainfo.Info{PieceLength: 32 << 10}
	if err := info.BuildFromFilePath(filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
	ib, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	var mi bytes.Buffer
	(&metainfo.MetaInfo{InfoBytes: ib}).Write(&mi)
	c, err := torrent.New(torrent.Config{Local: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	tt, err := c.Add(torrent.Source{Metainfo: mi.Bytes()}, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := tt.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
	tt.Download()
	if !tt.Complete() {
		t.Fatal("the seeder hasn't the files")
	}
	return c, tt, mi.Bytes()
}

func torrentEngine(t *testing.T, ts TorrentSettings) (*Engine, *store.Store) {
	st := storetest.Open(t)
	e := &Engine{Store: st, Dir: t.TempDir(), Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		TorrentConfig: func(c torrent.Config) torrent.Config { c.Local, c.Port = true, 0; return c }}
	enable(t, st, Settings{})
	ts.Enabled = true
	if ts.Active == 0 {
		ts.Active = 3
	}
	if err := SaveTorrentSettings(context.Background(), st, ts); err != nil {
		t.Fatal(err)
	}
	return e, st
}

// share has the seeder offer its torrent to the engine's client, once the
// engine has the torrent.
func share(t *testing.T, e *Engine, id int64, seed *torrent.Torrent) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		e.tor.mu.Lock()
		c, j := e.tor.c, e.tor.jobs[id]
		e.tor.mu.Unlock()
		if c != nil && j != nil {
			// Offered again now and then: on a busy computer the first
			// try can come before the engine's torrent is ready for it.
			stop := make(chan struct{})
			t.Cleanup(func() { close(stop) })
			go func() {
				tick := time.NewTicker(500 * time.Millisecond)
				defer tick.Stop()
				for {
					seed.AddClientPeer(c)
					select {
					case <-stop:
						return
					case <-tick.C:
					}
				}
			}()
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the engine never took the torrent")
}

func TestTorrentDownloadsAndSeeds(t *testing.T) {
	want := map[string][]byte{"movie.mkv": gen(1, 300_000), "info.nfo": gen(2, 400)}
	_, seed, mi := seeder(t, "Test.Movie.2024.1080p.WEB-DL", want)
	e, st := torrentEngine(t, TorrentSettings{SeedRatio: 5, SeedHours: 10})
	run(t, e)
	ctx := context.Background()
	d, err := e.AddTorrent(ctx, store.Download{Source: "upload"}, TorrentRelease{Source: torrent.Source{Metainfo: mi}})
	if err != nil {
		t.Fatal(err)
	}
	if d.Name != "Test.Movie.2024.1080p.WEB-DL" || d.Protocol != store.ProtocolTorrent || d.Size != 300_400 {
		t.Fatalf("added %+v", d)
	}
	if _, err := e.AddTorrent(ctx, store.Download{}, TorrentRelease{Source: torrent.Source{Metainfo: mi}}); err == nil {
		t.Fatal("the same torrent went in twice")
	}
	share(t, e, d.ID, seed)
	d = waitFor(t, st, d.ID, store.DownloadCompleted, store.DownloadFailed)
	if d.Status != store.DownloadCompleted {
		t.Fatalf("failed: %s", d.Message)
	}
	checkFiles(t, filepath.Join(e.Dir, d.Folder), want)
	rec, err := st.TorrentFor(ctx, d.ID)
	if err != nil || rec.State != store.TorrentSeeding {
		t.Fatalf("torrent %+v %v", rec, err)
	}
	// It seeds from its own folder, which the file browser doesn't show.
	if _, err := os.Stat(filepath.Join(e.Dir, torrentDir, rec.Folder, "Test.Movie.2024.1080p.WEB-DL", "movie.mkv")); err != nil {
		t.Fatal(err)
	}
	list, err := e.Seeding(ctx)
	if err != nil || len(list) != 1 || list[0].GoalRatio != 5 || list[0].GoalSecs != 36000 {
		t.Fatalf("seeding %+v %v", list, err)
	}
	// Clearing the history keeps it seeding.
	if err := e.ClearHistory(ctx); err != nil {
		t.Fatal(err)
	}
	if list, _ := e.Seeding(ctx); len(list) != 1 {
		t.Fatal("clearing the history stopped the seeding")
	}
	// Once seeding is turned down to nothing, it's shared enough, and its
	// own folder goes; the download's folder stays.
	SaveTorrentSettings(ctx, st, TorrentSettings{Enabled: true, Active: 3})
	deadline := time.Now().Add(20 * time.Second)
	for {
		rec, _ = st.TorrentFor(ctx, d.ID)
		if rec.State == store.TorrentDone || time.Now().After(deadline) {
			break
		}
		e.Wake()
		time.Sleep(50 * time.Millisecond)
	}
	if rec.State != store.TorrentDone {
		t.Fatalf("still %s", rec.State)
	}
	if _, err := os.Stat(filepath.Join(e.Dir, torrentDir, rec.Folder)); !os.IsNotExist(err) {
		t.Fatalf("the torrent's folder is still there: %v", err)
	}
	checkFiles(t, filepath.Join(e.Dir, d.Folder), want)
}

func TestTorrentNotSeededIsMoved(t *testing.T) {
	want := map[string][]byte{"Show.S01E01.mkv": gen(3, 200_000)}
	_, seed, mi := seeder(t, "Show.S01E01.720p", want)
	e, st := torrentEngine(t, TorrentSettings{})
	run(t, e)
	ctx := context.Background()
	d, err := e.AddTorrent(ctx, store.Download{Source: "upload"}, TorrentRelease{Source: torrent.Source{Metainfo: mi}})
	if err != nil {
		t.Fatal(err)
	}
	share(t, e, d.ID, seed)
	d = waitFor(t, st, d.ID, store.DownloadCompleted, store.DownloadFailed)
	if d.Status != store.DownloadCompleted {
		t.Fatalf("failed: %s", d.Message)
	}
	checkFiles(t, filepath.Join(e.Dir, d.Folder), want)
	rec, _ := st.TorrentFor(ctx, d.ID)
	if rec.State != store.TorrentDone {
		t.Fatalf("state %s", rec.State)
	}
	if left := listFiles(filepath.Join(e.Dir, torrentDir)); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestTorrentIndexerAsksForSeeding(t *testing.T) {
	ts := TorrentSettings{SeedRatio: 1, SeedHours: 24}
	r, secs := ts.SeedGoal(0, 0)
	if r != 1 || secs != 24*time.Hour {
		t.Fatal(r, secs)
	}
	// A private tracker's 72 hours and ratio 1.5 win over less.
	if r, secs = ts.SeedGoal(1.5, 72*time.Hour); r != 1.5 || secs != 72*time.Hour {
		t.Fatal(r, secs)
	}
	rec := store.Torrent{Size: 1000, Uploaded: 1600, MinRatio: 1.5, MinSeed: 72 * time.Hour}
	if why := seededEnough(ts, rec); why == "" {
		t.Fatal("shared 1.6 times, it's done")
	}
	rec.Uploaded = 900
	rec.Seeded = 30 * time.Hour
	if why := seededEnough(ts, rec); why != "" {
		t.Fatalf("done too soon: %s", why)
	}
}

func TestDeadTorrentFails(t *testing.T) {
	old := torrentStall
	torrentStall = 500 * time.Millisecond
	t.Cleanup(func() { torrentStall = old })
	e, st := torrentEngine(t, TorrentSettings{SeedRatio: 1})
	var failed []string
	e.Failed = func(_ context.Context, d store.Download, why string) { failed = append(failed, why) }
	run(t, e)
	magnet := "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567&dn=Nobody.Has.This.2020.1080p"
	d, err := e.AddTorrent(context.Background(), store.Download{}, TorrentRelease{Source: torrent.Source{Magnet: magnet}})
	if err != nil {
		t.Fatal(err)
	}
	if d.Name != "Nobody.Has.This.2020.1080p" {
		t.Fatalf("name %q", d.Name)
	}
	d = waitFor(t, st, d.ID, store.DownloadCompleted, store.DownloadFailed)
	if d.Status != store.DownloadFailed || !d.Missing {
		t.Fatalf("%s %v: %s", d.Status, d.Missing, d.Message)
	}
	if len(failed) != 1 {
		t.Fatalf("failed %v", failed)
	}
}

func TestTorrentsWaitWhileOff(t *testing.T) {
	_, _, mi := seeder(t, "x", map[string][]byte{"a.mkv": gen(4, 1000)})
	e, st := torrentEngine(t, TorrentSettings{})
	SaveTorrentSettings(context.Background(), st, TorrentSettings{Enabled: false, Active: 3})
	run(t, e)
	d, err := e.AddTorrent(context.Background(), store.Download{}, TorrentRelease{Source: torrent.Source{Metainfo: mi}})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if d, _ = st.Download(context.Background(), d.ID); d.Status != store.DownloadQueued {
		t.Fatalf("status %s with torrents off", d.Status)
	}
}

// fakeVPN stands in for the VPN: up at an address, or down with a reason.
type fakeVPN struct {
	mu  sync.Mutex
	ip  string
	err error
}

func (f *fakeVPN) set(ip string, err error) {
	f.mu.Lock()
	f.ip, f.err = ip, err
	f.mu.Unlock()
}

func (f *fakeVPN) find(string) (torrent.VPN, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return torrent.VPN{}, f.err
	}
	return torrent.VPN{Interface: "wg0", IP: netip.MustParseAddr(f.ip)}, nil
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestTorrentsKeepToTheVPN(t *testing.T) {
	old := vpnRecheck
	vpnRecheck = 0
	t.Cleanup(func() { vpnRecheck = old })
	want := map[string][]byte{"movie.mkv": gen(7, 200_000)}
	_, seed, mi := seeder(t, "VPN.Movie.2024.1080p.WEB-DL", want)
	e, st := torrentEngine(t, TorrentSettings{SeedRatio: 50, SeedHours: 10, VPN: true})
	vpn := &fakeVPN{}
	vpn.set("", errors.New("no VPN is connected"))
	e.FindVPN = vpn.find
	e.SeenAs = func(context.Context, torrent.VPN) (torrent.Seen, error) {
		return torrent.Seen{IP: netip.MustParseAddr("203.0.113.7"), Country: "NL"}, nil
	}
	ctx := context.Background()
	if p := e.TorrentVPNProblem(TorrentSettings{VPN: true}); p == "" {
		t.Fatal("no problem without a VPN")
	}
	run(t, e)
	d, err := e.AddTorrent(ctx, store.Download{}, TorrentRelease{Source: torrent.Source{Metainfo: mi}})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if d, _ = st.Download(ctx, d.ID); d.Status != store.DownloadQueued {
		t.Fatalf("status %s with no VPN", d.Status)
	}
	if e.TorrentPort() != 0 {
		t.Fatal("the torrent client started with no VPN")
	}
	if s, _ := e.VPNStatus(ctx); !s.Required || s.Problem == "" {
		t.Fatalf("status %+v", s)
	}

	// The VPN comes up: the torrent downloads and seeds, bound to it.
	vpn.set("127.0.0.1", nil)
	share(t, e, d.ID, seed)
	d = waitFor(t, st, d.ID, store.DownloadCompleted, store.DownloadFailed)
	if d.Status != store.DownloadCompleted {
		t.Fatalf("failed: %s", d.Message)
	}
	if s, err := e.CheckVPN(ctx); err != nil || s.Problem != "" || s.Network != "wg0" || s.SeenIP != "203.0.113.7" || s.SeenCountry != "NL" || s.CheckedAt == nil {
		t.Fatalf("check %+v %v", s, err)
	}
	e.tor.mu.Lock()
	first := e.tor.c
	e.tor.mu.Unlock()
	if first.Bind() != netip.MustParseAddr("127.0.0.1") {
		t.Fatalf("bound to %v", first.Bind())
	}
	seeding := func(held bool) func() bool {
		return func() bool {
			l, _ := e.Seeding(ctx)
			return len(l) == 1 && !l[0].Checking && l[0].Held == held
		}
	}
	eventually(t, "it never seeded", seeding(false))

	// The VPN drops: seeding waits.
	vpn.set("", errors.New("no VPN is connected"))
	eventually(t, "it kept seeding with no VPN", seeding(true))

	// It comes back at another address: the client starts again on it,
	// and the torrent seeds again.
	vpn.set("127.0.0.2", nil)
	eventually(t, "the client didn't start again on the new address", func() bool {
		e.tor.mu.Lock()
		defer e.tor.mu.Unlock()
		return e.tor.c != nil && e.tor.c != first && e.tor.c.Bind() == netip.MustParseAddr("127.0.0.2")
	})
	eventually(t, "it didn't seed again", seeding(false))
}

// fakeTunnel stands in for a VPN of Box Office's own, over this
// computer's own network.
type fakeTunnel struct {
	mu     sync.Mutex
	hs     time.Time
	closed bool
	name   string
}

func (f *fakeTunnel) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, network, addr)
}
func (f *fakeTunnel) ListenTCP(port int) (net.Listener, error) {
	return net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
}
func (f *fakeTunnel) ListenUDP(port int) (net.PacketConn, error) {
	return net.ListenPacket("udp4", fmt.Sprintf("127.0.0.1:%d", port))
}
func (f *fakeTunnel) LookupIP(host string) ([]net.IP, error) { return net.LookupIP(host) }
func (f *fakeTunnel) Config() vpn.Config {
	return vpn.Config{Name: f.name, Addresses: []netip.Addr{netip.MustParseAddr("10.5.0.2")}}
}
func (f *fakeTunnel) Handshake() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hs
}
func (f *fakeTunnel) Close() {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
}
func (f *fakeTunnel) isClosed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

func TestTorrentsThroughOwnVPN(t *testing.T) {
	oldCheck, oldConnect, oldRetry := vpnRecheck, ownVPNConnect, ownVPNRetry
	vpnRecheck, ownVPNConnect, ownVPNRetry = 0, 200*time.Millisecond, 0
	t.Cleanup(func() { vpnRecheck, ownVPNConnect, ownVPNRetry = oldCheck, oldConnect, oldRetry })
	want := map[string][]byte{"movie.mkv": gen(9, 200_000)}
	_, seed, mi := seeder(t, "Own.VPN.Movie.2024.1080p.WEB-DL", want)
	e, st := torrentEngine(t, TorrentSettings{SeedRatio: 50, SeedHours: 10, VPN: true})
	ctx := context.Background()
	if err := SaveTorrentVPN(ctx, st, TorrentVPNSetup{Kind: VPNWireGuard, WireGuard: "[Interface]\nPrivateKey = secret"}); err != nil {
		t.Fatal(err)
	}
	ts, _ := LoadTorrentSettings(ctx, st)
	if ts.VPNKind != VPNWireGuard || !ts.HasWireGuard || ts.WireGuard == "" {
		t.Fatalf("settings %+v", ts)
	}
	if b, _ := json.Marshal(ts); strings.Contains(string(b), "secret") {
		t.Fatalf("the WireGuard file would reach the browser: %s", b)
	}
	var tunnels []*fakeTunnel
	var mu sync.Mutex
	answer := false
	e.StartVPN = func(_ context.Context, ts TorrentSettings) (OwnTunnel, error) {
		mu.Lock()
		defer mu.Unlock()
		f := &fakeTunnel{name: fmt.Sprintf("server %d", len(tunnels)+1)}
		if answer {
			f.hs = time.Now()
		}
		tunnels = append(tunnels, f)
		return f, nil
	}
	e.SeenAs = func(_ context.Context, v torrent.VPN) (torrent.Seen, error) {
		if v.Net == nil {
			return torrent.Seen{}, errors.New("not through the tunnel")
		}
		return torrent.Seen{IP: netip.MustParseAddr("198.51.100.4"), Country: "US"}, nil
	}
	run(t, e)
	d, err := e.AddTorrent(ctx, store.Download{}, TorrentRelease{Source: torrent.Source{Metainfo: mi}})
	if err != nil {
		t.Fatal(err)
	}
	// The first server never answers: torrents wait, and it's given up on.
	eventually(t, "a silent VPN wasn't reported", func() bool {
		s, _ := e.VPNStatus(ctx)
		return strings.Contains(s.Problem, "doesn't answer")
	})
	if d, _ = st.Download(ctx, d.ID); d.Status != store.DownloadQueued || e.TorrentPort() != 0 {
		t.Fatalf("status %s, port %d, with a VPN that doesn't answer", d.Status, e.TorrentPort())
	}
	mu.Lock()
	answer = true
	mu.Unlock()
	share(t, e, d.ID, seed)
	d = waitFor(t, st, d.ID, store.DownloadCompleted, store.DownloadFailed)
	if d.Status != store.DownloadCompleted {
		t.Fatalf("failed: %s", d.Message)
	}
	e.tor.mu.Lock()
	c := e.tor.c
	e.tor.mu.Unlock()
	if c.Net() == nil {
		t.Fatal("the client doesn't keep to the VPN")
	}
	if s, err := e.CheckVPN(ctx); err != nil || s.Problem != "" || s.IP != "10.5.0.2" || s.SeenIP != "198.51.100.4" {
		t.Fatalf("check %+v %v", s, err)
	}
	eventually(t, "the silent one wasn't closed", tunnels[0].isClosed)

	// Turned to this computer's VPN, none of which is there: the client
	// stops, and the tunnel is closed.
	e.FindVPN = func(string) (torrent.VPN, error) { return torrent.VPN{}, errors.New("no VPN is connected") }
	if err := SaveTorrentVPN(ctx, st, TorrentVPNSetup{Kind: VPNSystem}); err != nil {
		t.Fatal(err)
	}
	e.ForgetVPN()
	eventually(t, "the tunnel stayed up", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return tunnels[len(tunnels)-1].isClosed()
	})
	eventually(t, "the client kept going", func() bool { return e.TorrentPort() == 0 })
}
