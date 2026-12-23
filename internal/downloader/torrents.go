package downloader

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/yeixio/boxoffice/internal/quality"
	"github.com/yeixio/boxoffice/internal/store"
	"github.com/yeixio/boxoffice/internal/torrent"
)

// Torrents. Box Office downloads a torrent into a folder of its own under
// the downloads folder (torrentDir, hidden like the NZBs), then puts its
// files in the download's usual folder, linked where the disk allows and
// copied where it doesn't, so it's checked, unpacked and moved into the
// library exactly as a Usenet download is, while the torrent keeps
// seeding from its own folder. Once it has shared as much as the settings
// (and its indexer) ask, it stops, and its folder goes.
//
// Torrents download beside Usenet, a few at a time (TorrentSettings.
// Active). They follow the downloads' switches: downloading off, Pause
// all, a pause from the speed schedule and a full data cap hold every
// torrent, seeding ones too, as what they send counts toward the cap.

// torrentDir is where torrents keep their files, in the downloads folder.
const torrentDir = ".boxoffice-torrents"

// torrentStall is how long a torrent may go without getting anything
// before it's given up on: nobody is sharing it.
var torrentStall = 2 * time.Hour

// tickEvery is how often torrents' numbers are read.
const torrentSave = time.Minute

type torrentJob struct {
	t   *torrent.Torrent
	rec store.Torrent
	// baseUp and baseDown are rec's totals when t was added; lastUp and
	// lastDown what t said at the last tick.
	baseUp, baseDown int64
	lastUp, lastDown int64
	lastTick, saved  time.Time
	held             bool // stopped for the queue's switches, or paused
	seeding          bool
}

type torrents struct {
	mu   sync.Mutex
	c    *torrent.Client
	jobs map[int64]*torrentJob
	// fetching holds the downloads fetching a torrent now.
	fetching map[int64]bool
	// resumed is set once the torrents seeding before the client last
	// stopped are seeding again; resuming while that's under way.
	resumed, resuming bool
	// vpn is the last look for the VPN, and when.
	vpn    torrent.VPN
	vpnErr error
	vpnAt  time.Time
	// seen is how the internet last saw a connection through the VPN at
	// seenFor, and when; seeing while a look is under way.
	seen    torrent.Seen
	seenFor netip.Addr
	seenNet torrent.Network
	seenErr error
	seenAt  time.Time
	seeing  bool
}

// seenRecheck is how long a look at the address torrents show holds.
const seenRecheck = 15 * time.Minute

// vpnRecheck is how long a look for the VPN holds.
var vpnRecheck = 10 * time.Second

// torrentVPN finds the VPN torrents must keep to, looking again at most
// every vpnRecheck.
func (e *Engine) torrentVPN(ts TorrentSettings) (torrent.VPN, error) {
	e.tor.mu.Lock()
	defer e.tor.mu.Unlock()
	if time.Since(e.tor.vpnAt) < vpnRecheck {
		return e.tor.vpn, e.tor.vpnErr
	}
	var v torrent.VPN
	var err error
	if ts.VPNKind != VPNSystem {
		e.tor.mu.Unlock()
		v, err = e.ownTunnel(ts)
		e.tor.mu.Lock()
	} else {
		find := e.FindVPN
		if find == nil {
			find = torrent.FindVPN
		}
		v, err = find(ts.VPNNetwork)
	}
	if (err == nil) != (e.tor.vpnErr == nil) || v != e.tor.vpn {
		if err != nil {
			e.Log.Warn("torrents wait for the VPN", "why", err)
		} else {
			e.Log.Info("torrents go through the VPN", "network", v.Interface, "address", v.IP.String())
		}
	}
	e.tor.vpn, e.tor.vpnErr, e.tor.vpnAt = v, err, time.Now()
	return v, err
}

// ForgetVPN has the next look for the VPN look afresh, as after its
// settings change.
func (e *Engine) ForgetVPN() {
	e.tor.mu.Lock()
	e.tor.vpnAt = time.Time{}
	e.tor.mu.Unlock()
}

// TorrentVPN says how torrents stand with the VPN, for the Downloads page.
type TorrentVPN struct {
	// Required is the setting: torrents keep to a VPN.
	Required bool `json:"required"`
	// Network and IP are the VPN's, when it's connected.
	Network string `json:"network,omitempty"`
	IP      string `json:"ip,omitempty"`
	// Problem says why torrents wait for it, or "".
	Problem string `json:"problem,omitempty"`
	// SeenIP and SeenCountry are the address, and its country, that the
	// internet sees through the VPN: what other torrent users see. Empty
	// until looked at; SeenProblem says why that look failed.
	SeenIP      string     `json:"seenIp,omitempty"`
	SeenCountry string     `json:"seenCountry,omitempty"`
	SeenProblem string     `json:"seenProblem,omitempty"`
	CheckedAt   *time.Time `json:"checkedAt,omitempty"`
}

// lookSeen asks, in the background, what address the internet sees
// through the VPN, when it hasn't been asked for this VPN address lately.
func (e *Engine) lookSeen(v torrent.VPN, now bool) {
	e.tor.mu.Lock()
	if e.tor.seeing || (!now && e.tor.seenFor == v.IP && e.tor.seenNet == v.Net && time.Since(e.tor.seenAt) < seenRecheck) {
		e.tor.mu.Unlock()
		return
	}
	e.tor.seeing = true
	e.tor.mu.Unlock()
	var s torrent.Seen
	var err error
	switch {
	case e.SeenAs != nil:
		s, err = e.SeenAs(context.Background(), v)
	case v.Net != nil:
		s, err = torrent.SeenThrough(context.Background(), v.Net.DialContext)
	default:
		s, err = torrent.SeenAs(context.Background(), v.IP)
	}
	if err != nil {
		e.Log.Warn("couldn't tell what address torrents show through the VPN", "err", err)
	}
	e.tor.mu.Lock()
	e.tor.seen, e.tor.seenErr, e.tor.seenFor, e.tor.seenNet, e.tor.seenAt, e.tor.seeing = s, err, v.IP, v.Net, time.Now(), false
	e.tor.mu.Unlock()
}

// CheckVPN looks for the VPN afresh, and asks what address the internet
// sees through it, waiting for the answer.
func (e *Engine) CheckVPN(ctx context.Context) (TorrentVPN, error) {
	ts, err := LoadTorrentSettings(ctx, e.Store)
	if err != nil {
		return TorrentVPN{}, err
	}
	e.ForgetVPN()
	if v, err := e.torrentVPN(ts); err == nil {
		e.lookSeen(v, true)
	}
	return e.vpnStatus(ts, false), nil
}

// VPNStatus looks for the VPN torrents keep to.
func (e *Engine) VPNStatus(ctx context.Context) (TorrentVPN, error) {
	ts, err := LoadTorrentSettings(ctx, e.Store)
	if err != nil {
		return TorrentVPN{}, err
	}
	if !ts.Enabled || !ts.VPN {
		return TorrentVPN{Required: ts.VPN}, nil
	}
	return e.vpnStatus(ts, true), nil
}

func (e *Engine) vpnStatus(ts TorrentSettings, look bool) TorrentVPN {
	out := TorrentVPN{Required: ts.VPN}
	v, err := e.torrentVPN(ts)
	if err != nil {
		out.Problem = err.Error()
		return out
	}
	out.Network, out.IP = v.Interface, v.IP.String()
	if look {
		go e.lookSeen(v, false)
	}
	e.tor.mu.Lock()
	defer e.tor.mu.Unlock()
	if e.tor.seenFor == v.IP && e.tor.seenNet == v.Net && !e.tor.seenAt.IsZero() {
		at := e.tor.seenAt
		out.CheckedAt = &at
		if e.tor.seenErr != nil {
			out.SeenProblem = e.tor.seenErr.Error()
		} else {
			out.SeenIP, out.SeenCountry = e.tor.seen.IP.String(), e.tor.seen.Country
		}
	}
	return out
}

// TorrentVPNProblem says why torrents can't be taken now for want of a
// VPN, or "".
func (e *Engine) TorrentVPNProblem(ts TorrentSettings) string {
	if !ts.VPN {
		return ""
	}
	if _, err := e.torrentVPN(ts); err != nil {
		return err.Error()
	}
	return ""
}

// TorrentRelease is what a torrent release brings besides its download.
type TorrentRelease struct {
	Source torrent.Source
	// MinRatio and MinSeed are what the indexer asks it be shared to,
	// if it asks.
	MinRatio float64
	MinSeed  time.Duration
}

// torrentPath is where a download's .torrent is kept, beside the NZBs.
func (e *Engine) torrentPath(id int64) string {
	return strings.TrimSuffix(e.newNZBPath(id), ".nzb") + ".torrent"
}

// AddTorrent queues a torrent release.
func (e *Engine) AddTorrent(ctx context.Context, d store.Download, tr TorrentRelease) (store.Download, error) {
	e.init()
	hash, name, size, err := torrent.Check(tr.Source)
	if err != nil {
		return d, err
	}
	if t, err := e.Store.TorrentByHash(ctx, hash); err == nil {
		if t.State == store.TorrentSeeding {
			return d, errors.New("that torrent was downloaded already, and is seeding")
		}
		return d, errors.New("that torrent is downloading already")
	}
	if d.Name == "" {
		d.Name = name
	}
	d.Name = cleanName(d.Name)
	if d.Name == "" {
		d.Name = "download"
	}
	if size > 0 {
		d.Size = size
	}
	if d.Quality == 0 {
		d.Quality = quality.Parse(d.Name).ID
	}
	d.Protocol = store.ProtocolTorrent
	if err := os.MkdirAll(filepath.Dir(e.torrentPath(0)), 0o750); err != nil {
		if folderAway(err) {
			return d, fmt.Errorf("the downloads folder %s isn't answering, so the release can't be saved to download; if it's a network share, check it's mounted and up", e.Dir)
		}
		return d, fmt.Errorf("make the folder for torrents: %w", err)
	}
	want := d.Status
	if want == "" {
		want = store.DownloadQueued
	}
	d.Status = store.DownloadPaused
	d, err = e.Store.AddDownload(ctx, d)
	if err != nil {
		return d, err
	}
	undo := func() {
		e.Store.DeleteDownload(context.WithoutCancel(ctx), d.ID)
		os.Remove(e.torrentPath(d.ID))
	}
	rec := store.Torrent{DownloadID: d.ID, Name: d.Name, InfoHash: hash, Size: size, Indexer: d.Indexer, MinRatio: tr.MinRatio, MinSeed: tr.MinSeed}
	if len(tr.Source.Metainfo) > 0 {
		if err := os.WriteFile(e.torrentPath(d.ID), tr.Source.Metainfo, 0o640); err != nil {
			undo()
			return d, err
		}
	} else {
		rec.Magnet = tr.Source.Magnet
	}
	if err := e.Store.AddTorrent(ctx, rec); err != nil {
		undo()
		return d, err
	}
	if err := e.Store.SetDownloadStatus(ctx, d.ID, want, ""); err != nil {
		return d, err
	}
	d.Status = want
	e.Wake()
	e.notify(ctx, d, store.EventGrabbed, "")
	return d, nil
}

// torrentClient is the torrent client, started the first time it's
// needed.
func (e *Engine) torrentClient(ts TorrentSettings) (*torrent.Client, error) {
	e.tor.mu.Lock()
	defer e.tor.mu.Unlock()
	if e.tor.c != nil {
		return e.tor.c, nil
	}
	cfg := torrent.Config{Port: ts.Port, Log: e.Log}
	if ts.VPN {
		e.tor.mu.Unlock()
		v, err := e.torrentVPN(ts)
		e.tor.mu.Lock()
		if err != nil {
			return nil, fmt.Errorf("torrents wait for the VPN: %w", err)
		}
		if e.tor.c != nil {
			return e.tor.c, nil
		}
		if v.Net != nil {
			cfg.Net = v.Net
		} else {
			cfg.Bind = v.IP
		}
	}
	if e.TorrentConfig != nil {
		cfg = e.TorrentConfig(cfg)
	}
	c, err := torrent.New(cfg)
	if err != nil {
		return nil, err
	}
	if cfg.Net != nil {
		e.Log.Info("torrent client started", "port", c.Port(), "through", "Box Office's own VPN")
	} else {
		e.Log.Info("torrent client started", "port", c.Port(), "bound to", cfg.Bind.String())
	}
	e.tor.c = c
	return c, nil
}

func (e *Engine) torrentJob(id int64) *torrentJob {
	e.tor.mu.Lock()
	defer e.tor.mu.Unlock()
	return e.tor.jobs[id]
}

func (e *Engine) torrentJobs() []*torrentJob {
	e.tor.mu.Lock()
	defer e.tor.mu.Unlock()
	out := make([]*torrentJob, 0, len(e.tor.jobs))
	for _, j := range e.tor.jobs {
		out = append(out, j)
	}
	return out
}

// torrentHeld says whether torrents must wait, and why: downloading is
// off or paused, the schedule pauses it, the data cap is full, or
// torrents are off.
func (e *Engine) torrentHeld(ctx context.Context, set Settings, ts TorrentSettings) (bool, SpeedNow, error) {
	sp, err := LoadSpeedNow(ctx, e.Store, set, time.Now())
	if err != nil {
		return true, sp, err
	}
	if !set.Enabled || set.Paused || sp.Mode == SpeedPause || !ts.Enabled {
		return true, sp, nil
	}
	c, err := LoadCap(ctx, e.Store)
	if err != nil {
		return true, sp, err
	}
	return c.Level == CapFull, sp, nil
}

// startTorrents starts queued torrents, up to how many may download at
// once, and holds or lets go of every torrent by the queue's switches.
func (e *Engine) startTorrents(ctx context.Context, wg *sync.WaitGroup) {
	set, err := LoadSettings(ctx, e.Store)
	if err != nil {
		return
	}
	ts, err := LoadTorrentSettings(ctx, e.Store)
	if err != nil {
		return
	}
	held, sp, err := e.torrentHeld(ctx, set, ts)
	if err != nil {
		return
	}
	e.stopOwnVPNUnless(ts)
	// With a VPN asked for, torrents wait while it's down. Should its
	// address change, or the setting, the client starts again on the new
	// one once nothing is fetching; until then everything waits.
	restart := false
	if !held && ts.VPN {
		v, err := e.torrentVPN(ts)
		e.tor.mu.Lock()
		c := e.tor.c
		e.tor.mu.Unlock()
		switch {
		case err != nil:
			// A client on a tunnel of Box Office's own that's been given
			// up on stops, so the tunnel can be closed.
			held, restart = true, c != nil && c.Net() != nil
		case c != nil && (c.Net() != v.Net || (v.Net == nil && c.Bind() != v.IP)):
			held, restart = true, true
		}
	}
	e.tor.mu.Lock()
	if e.tor.c != nil {
		e.tor.c.SetLimits(sp.Limit*1024, ts.UploadLimit*1024)
	}
	fetching := len(e.tor.fetching)
	for _, j := range e.tor.jobs {
		switch {
		case held && !j.held:
			j.t.Hold()
			j.held = true
		case !held && j.held && j.seeding:
			j.t.Release()
			j.held = false
		}
	}
	e.tor.mu.Unlock()
	if held {
		// Those downloading go back to waiting, keeping what they have.
		e.mu.Lock()
		for id, r := range e.working {
			if e.isFetchingTorrent(id) {
				r.cancel(errPaused)
			}
		}
		e.mu.Unlock()
		e.tor.mu.Lock()
		resuming := e.tor.resuming
		e.tor.mu.Unlock()
		if restart && fetching == 0 && !resuming {
			e.Log.Info("the VPN changed; the torrent client starts again on the new one")
			e.closeTorrents()
		}
		return
	}
	e.tor.mu.Lock()
	resume := !e.tor.resumed && !e.tor.resuming
	e.tor.resuming = e.tor.resuming || resume
	e.tor.mu.Unlock()
	if resume {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok := e.resumeSeeding(ctx)
			e.tor.mu.Lock()
			e.tor.resuming, e.tor.resumed = false, ok
			e.tor.mu.Unlock()
		}()
	}
	if fetching >= ts.Active {
		return
	}
	queue, err := e.Store.DownloadQueue(ctx)
	if err != nil {
		return
	}
	for _, d := range queue {
		if fetching >= ts.Active {
			return
		}
		if d.Protocol != store.ProtocolTorrent || d.Status != store.DownloadQueued {
			continue
		}
		e.mu.Lock()
		_, busy := e.working[d.ID]
		e.mu.Unlock()
		if busy {
			continue
		}
		if e.orphan(ctx, d) {
			e.dropOrphan(ctx, d.ID)
			continue
		}
		if err := e.CheckFolder(ctx); err != nil {
			return
		}
		if why := e.noRoom(set, d); why != "" {
			return
		}
		rctx, cancel := context.WithCancelCause(ctx)
		r := &running{id: d.ID, cancel: cancel, done: make(chan struct{})}
		r.size.Store(d.Size)
		r.bytes.Store(d.DoneBytes)
		e.mu.Lock()
		e.working[d.ID] = r
		e.mu.Unlock()
		e.tor.mu.Lock()
		e.tor.fetching[d.ID] = true
		e.tor.mu.Unlock()
		fetching++
		if err := e.Store.SetDownloadStatus(ctx, d.ID, store.DownloadDownloading, ""); err != nil {
			cancel(err)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			e.process(rctx, r, d, nil)
		}()
	}
}

func (e *Engine) isFetchingTorrent(id int64) bool {
	e.tor.mu.Lock()
	defer e.tor.mu.Unlock()
	return e.tor.fetching[id]
}

// fetchTorrent downloads a torrent, and puts its files in the download's
// folder for checking and unpacking.
func (e *Engine) fetchTorrent(ctx context.Context, r *running, d *store.Download) (*fetchJob, error) {
	defer func() {
		e.tor.mu.Lock()
		delete(e.tor.fetching, d.ID)
		e.tor.mu.Unlock()
		e.Wake()
	}()
	r.setStage("")
	ts, err := LoadTorrentSettings(ctx, e.Store)
	if err != nil {
		return nil, err
	}
	rec, err := e.Store.TorrentFor(ctx, d.ID)
	if err != nil {
		return nil, errors.New("the torrent for this download is gone")
	}
	if d.Folder == "" {
		d.Folder = e.uniqueFolder(d.Name)
		e.Store.SaveDownloadProgress(context.WithoutCancel(ctx), *d)
	}
	work, ok := e.inside(d.Folder)
	if !ok {
		return nil, errors.New("the download's folder isn't in the downloads folder")
	}
	e.mu.Lock()
	again := e.again[d.ID]
	delete(e.again, d.ID)
	e.mu.Unlock()
	// Fetched before, and its files are in its folder: it carries on from
	// checking and unpacking, as a Usenet download does.
	if again || d.Fetched && len(listFiles(work)) > 0 {
		r.bytes.Store(d.DoneBytes)
		return &fetchJob{dir: work}, nil
	}
	if rec.State == store.TorrentDone {
		// Tried again: it starts over.
		rec.State = store.TorrentDownloading
		e.Store.SetTorrentState(ctx, d.ID, rec.State)
	}
	c, err := e.torrentClient(ts)
	if err != nil {
		return nil, local(err)
	}
	j, err := e.openTorrent(ctx, r, c, rec)
	if err != nil {
		return nil, err
	}
	size := j.t.Size()
	d.Size = size
	r.size.Store(size)
	e.tor.mu.Lock()
	j.held = false
	e.tor.mu.Unlock()
	j.t.Release()
	j.t.Download()
	e.Log.Info("torrent download started", "name", d.Name, "id", d.ID, "hash", rec.InfoHash, "size", size, "files", len(j.t.Files()), "private", j.t.Private())
	start := time.Now()
	last, lastAt := j.t.Done(), time.Now()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for !j.t.Complete() {
		select {
		case <-ctx.Done():
			e.holdTorrent(j)
			d.DoneBytes = j.t.Done()
			return nil, ctx.Err()
		case <-tick.C:
		}
		done := j.t.Done()
		r.bytes.Store(done)
		d.DoneBytes = done
		if done > last {
			last, lastAt = done, time.Now()
		}
		st := j.t.Stats()
		switch {
		case st.Peers == 0:
			r.setStage("Looking for people sharing it")
		default:
			r.setStage(fmt.Sprintf("From %d %s (%d sharing all of it)", st.Peers, plural(st.Peers, "person", "people"), st.Seeds))
		}
		if time.Since(lastAt) > torrentStall {
			e.dropTorrent(j, true)
			return nil, hopeless(fmt.Errorf("nobody shared any more of it for %s, with %s of %s fetched; try another release",
				stallText(torrentStall), humanBytes(done), humanBytes(size)))
		}
	}
	r.bytes.Store(size)
	d.DoneBytes = size
	took := time.Since(start)
	e.Log.Info("torrent fetched", "name", d.Name, "id", d.ID, "size", size, "took", took.Round(time.Second).String(),
		"average", humanBytes(int64(float64(size)/max(took.Seconds(), 1)))+"/s")
	if err := e.placeTorrent(ctx, r, d, j, ts, work); err != nil {
		return nil, err
	}
	return &fetchJob{dir: work}, nil
}

func stallText(d time.Duration) string {
	if d >= time.Hour && d%time.Hour == 0 {
		n := int(d / time.Hour)
		return fmt.Sprintf("%d %s", n, plural(n, "hour", "hours"))
	}
	return d.Round(time.Minute).String()
}

// openTorrent adds a download's torrent to the client, or finds it there,
// once its files are known.
func (e *Engine) openTorrent(ctx context.Context, r *running, c *torrent.Client, rec store.Torrent) (*torrentJob, error) {
	if j := e.torrentJob(rec.DownloadID); j != nil {
		return j, nil
	}
	var src torrent.Source
	if b, err := os.ReadFile(e.torrentPath(rec.DownloadID)); err == nil {
		src.Metainfo = b
	} else if rec.Magnet != "" {
		src.Magnet = rec.Magnet
	} else {
		return nil, errors.New("the .torrent for this download is gone")
	}
	if rec.Folder == "" {
		rec.Folder = e.uniqueTorrentFolder(rec.Name)
		if err := e.Store.SaveTorrent(ctx, rec); err != nil {
			return nil, err
		}
	}
	dir := filepath.Join(e.Dir, torrentDir, rec.Folder)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, local(err)
	}
	t, err := c.Add(src, dir)
	if err != nil {
		return nil, err
	}
	j := &torrentJob{t: t, rec: rec, baseUp: rec.Uploaded, baseDown: rec.Downloaded, lastTick: time.Now(), saved: time.Now()}
	e.tor.mu.Lock()
	e.tor.jobs[rec.DownloadID] = j
	e.tor.mu.Unlock()
	if !t.HasInfo() {
		if r != nil {
			r.setStage("Asking people sharing it for its list of files")
		}
		select {
		case <-t.GotInfo():
		case <-ctx.Done():
			e.holdTorrent(j)
			return nil, ctx.Err()
		case <-time.After(torrentStall):
			e.dropTorrent(j, true)
			return nil, hopeless(fmt.Errorf("nobody sent its list of files for %s; the torrent may be dead, so try another release", stallText(torrentStall)))
		}
	}
	if _, err := os.Stat(e.torrentPath(rec.DownloadID)); err != nil {
		if b, err := t.Metainfo(); err == nil {
			os.WriteFile(e.torrentPath(rec.DownloadID), b, 0o640)
		}
	}
	j.rec.Name, j.rec.Size, j.rec.Private = cmpOr(t.Name(), rec.Name), t.Size(), t.Private()
	e.Store.SaveTorrent(context.WithoutCancel(ctx), j.rec)
	// What's already there (from before Box Office stopped) is checked,
	// so it carries on from it.
	if len(listFiles(dir)) > 0 {
		if r != nil {
			r.setStage("Checking what was downloaded before")
		}
		if err := t.Verify(ctx); err != nil && ctx.Err() == nil {
			e.Log.Warn("couldn't check a torrent's files", "name", rec.Name, "err", err)
		}
	}
	return j, nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (e *Engine) uniqueTorrentFolder(name string) string {
	base := cleanName(name)
	if base == "" {
		base = "torrent"
	}
	for i := 0; ; i++ {
		f := base
		if i > 0 {
			f = fmt.Sprintf("%s.%d", base, i)
		}
		if _, err := os.Stat(filepath.Join(e.Dir, torrentDir, f)); errors.Is(err, os.ErrNotExist) {
			return f
		}
	}
}

// placeTorrent puts a fetched torrent's files in the download's folder:
// linked or copied, so it seeds on, when the settings say to seed; moved
// otherwise, and the torrent dropped.
func (e *Engine) placeTorrent(ctx context.Context, r *running, d *store.Download, j *torrentJob, ts TorrentSettings, work string) error {
	ratio, secs := ts.SeedGoal(j.rec.MinRatio, j.rec.MinSeed)
	seed := ratio > 0 || secs > 0
	dir := filepath.Join(e.Dir, torrentDir, j.rec.Folder)
	files := j.t.Files()
	if err := os.MkdirAll(work, 0o750); err != nil {
		return local(err)
	}
	if seed {
		// Linking takes no room. Copying does, so with too little room
		// for a copy it isn't seeded: the files are moved instead.
		linked := true
		probe := filepath.Join(work, ".boxoffice-link")
		if len(files) > 0 {
			os.Remove(probe)
			linked = os.Link(filepath.Join(dir, files[0].Path), probe) == nil
			os.Remove(probe)
		}
		if !linked {
			set, _ := LoadSettings(ctx, e.Store)
			if free, ok := e.free(); ok && free-j.t.Size() < int64(set.KeepFree)*1_000_000_000 {
				e.Log.Info("not enough room to copy a torrent's files and keep seeding it; moving them instead", "name", d.Name, "id", d.ID)
				seed = false
			}
		}
		if seed {
			if !linked {
				r.setStage("Copying its files, so it can seed on while they're unpacked")
			}
			for i, f := range files {
				dst := filepath.Join(work, f.Rel)
				if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
					return local(err)
				}
				os.Remove(dst)
				if linked && os.Link(filepath.Join(dir, f.Path), dst) == nil {
					continue
				}
				r.step(int64(i), int64(len(files)))
				if err := copyFile(filepath.Join(dir, f.Path), dst); err != nil {
					return shareTrouble(err)
				}
			}
			e.tor.mu.Lock()
			j.seeding = true
			j.lastTick = time.Now()
			e.tor.mu.Unlock()
			e.Store.SetTorrentState(context.WithoutCancel(ctx), d.ID, store.TorrentSeeding)
			e.Log.Info("torrent seeding", "name", d.Name, "id", d.ID, "linked", linked, "ratio", ratio, "for", secs.String())
			return nil
		}
	}
	// Not seeded: the files move over, and the torrent goes.
	e.dropTorrent(j, false)
	for _, f := range files {
		dst := filepath.Join(work, f.Rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
			return local(err)
		}
		if err := move(filepath.Join(dir, f.Path), dst); err != nil {
			var sl *sourceLeftError
			if !errors.As(err, &sl) {
				return shareTrouble(err)
			}
		}
	}
	os.RemoveAll(dir)
	e.Store.SetTorrentState(context.WithoutCancel(ctx), d.ID, store.TorrentDone)
	return nil
}

// holdTorrent stops a torrent fetching and seeding, keeping it in the
// client to carry on from where it was.
func (e *Engine) holdTorrent(j *torrentJob) {
	e.tor.mu.Lock()
	defer e.tor.mu.Unlock()
	if !j.held {
		j.t.Hold()
		j.held = true
	}
}

// dropTorrent takes a torrent out of the client, saving its numbers, and
// with deleteFiles deletes its folder in torrentDir and marks it done.
func (e *Engine) dropTorrent(j *torrentJob, deleteFiles bool) {
	e.tor.mu.Lock()
	if e.tor.jobs[j.rec.DownloadID] == j {
		delete(e.tor.jobs, j.rec.DownloadID)
	}
	e.tor.mu.Unlock()
	e.countTorrent(j, time.Now())
	j.t.Close()
	ctx := context.Background()
	e.Store.SaveTorrent(ctx, j.rec)
	if deleteFiles {
		e.removeTorrentFolder(j.rec)
		e.Store.SetTorrentState(ctx, j.rec.DownloadID, store.TorrentDone)
	}
}

func (e *Engine) removeTorrentFolder(rec store.Torrent) {
	if rec.Folder == "" || strings.ContainsAny(rec.Folder, `/\`) || rec.Folder == "." || rec.Folder == ".." {
		return
	}
	p := filepath.Join(e.Dir, torrentDir, rec.Folder)
	var err error
	for i := range removeTries {
		if i > 0 {
			time.Sleep(removeWait << (i - 1))
		}
		if err = os.RemoveAll(p); err == nil {
			return
		}
	}
	e.Log.Warn("couldn't delete a torrent's files", "folder", p, "err", err)
}

// countTorrent adds what a torrent sent and received since it was last
// looked at to its totals, the data cap and the speed shown, and the time
// it seeded.
func (e *Engine) countTorrent(j *torrentJob, now time.Time) {
	st := j.t.Stats()
	e.tor.mu.Lock()
	defer e.tor.mu.Unlock()
	up, down := max(st.Uploaded-j.lastUp, 0), max(st.Downloaded-j.lastDown, 0)
	j.lastUp, j.lastDown = st.Uploaded, st.Downloaded
	if up+down > 0 {
		e.data.of(store.TorrentUsage).Add(up + down)
	}
	if down > 0 {
		e.meter.add(down)
	}
	j.rec.Uploaded, j.rec.Downloaded = j.baseUp+st.Uploaded, j.baseDown+st.Downloaded
	if j.seeding && !j.held {
		j.rec.Seeded += now.Sub(j.lastTick)
	}
	j.lastTick = now
}

// tickTorrents keeps the numbers and stops seeding those that shared
// enough.
func (e *Engine) tickTorrents(ctx context.Context) {
	jobs := e.torrentJobs()
	if len(jobs) == 0 {
		return
	}
	ts, err := LoadTorrentSettings(ctx, e.Store)
	if err != nil {
		return
	}
	now := time.Now()
	for _, j := range jobs {
		e.countTorrent(j, now)
		e.tor.mu.Lock()
		seeding, rec := j.seeding, j.rec
		save := now.Sub(j.saved) >= torrentSave
		if save {
			j.saved = now
		}
		e.tor.mu.Unlock()
		if seeding {
			if why := seededEnough(ts, rec); why != "" {
				e.Log.Info("torrent shared enough; stopping it", "name", rec.Name, "id", rec.DownloadID, "why", why,
					"ratio", torrent.Ratio(rec.Uploaded, rec.Size), "seeded", rec.Seeded.Round(time.Minute).String())
				e.dropTorrent(j, true)
				continue
			}
		}
		if save {
			e.Store.SaveTorrent(ctx, rec)
		}
	}
}

// seededEnough says why a torrent has seeded enough, or "" while it
// hasn't.
func seededEnough(ts TorrentSettings, rec store.Torrent) string {
	ratio, secs := ts.SeedGoal(rec.MinRatio, rec.MinSeed)
	switch {
	case ratio <= 0 && secs <= 0:
		return "seeding is off"
	case ratio > 0 && torrent.Ratio(rec.Uploaded, rec.Size) >= ratio:
		return fmt.Sprintf("it's shared %g times its size", ratio)
	case secs > 0 && rec.Seeded >= secs:
		return fmt.Sprintf("it's seeded %s", stallText(secs))
	}
	return ""
}

// resumeSeeding adds back, at start or once the client starts again,
// the torrents that were seeding when it stopped; false if it couldn't.
// Each is checked first, which reads its files, so they're taken one at a
// time in the background.
func (e *Engine) resumeSeeding(ctx context.Context) bool {
	list, err := e.Store.Torrents(ctx, store.TorrentSeeding)
	if err != nil {
		return false
	}
	if len(list) == 0 {
		return true
	}
	ts, err := LoadTorrentSettings(ctx, e.Store)
	if err != nil {
		return false
	}
	for _, rec := range list {
		if ctx.Err() != nil {
			return false
		}
		if why := seededEnough(ts, rec); why != "" || rec.Folder == "" {
			e.removeTorrentFolder(rec)
			e.Store.SetTorrentState(ctx, rec.DownloadID, store.TorrentDone)
			continue
		}
		if _, err := os.Stat(filepath.Join(e.Dir, torrentDir, rec.Folder)); err != nil {
			e.Store.SetTorrentState(ctx, rec.DownloadID, store.TorrentDone)
			continue
		}
		c, err := e.torrentClient(ts)
		if err != nil {
			e.Log.Warn("couldn't start the torrent client to seed again", "err", err)
			return false
		}
		j, err := e.openTorrent(ctx, nil, c, rec)
		if err != nil {
			if ctx.Err() == nil {
				e.Log.Warn("couldn't seed a torrent again", "name", rec.Name, "err", err)
			}
			continue
		}
		if !j.t.Complete() {
			// Its files changed or went: it can't seed.
			e.Log.Info("a torrent's files aren't all there any more; it stops seeding", "name", rec.Name, "id", rec.DownloadID)
			e.dropTorrent(j, true)
			continue
		}
		j.t.Release()
		e.tor.mu.Lock()
		j.seeding, j.held, j.lastTick = true, false, time.Now()
		e.tor.mu.Unlock()
		e.Wake()
	}
	return true
}

// closeTorrents saves every torrent's numbers and stops the client, as Box
// Office stops.
func (e *Engine) closeTorrents() {
	now := time.Now()
	for _, j := range e.torrentJobs() {
		e.countTorrent(j, now)
		e.Store.SaveTorrent(context.Background(), j.rec)
	}
	e.tor.mu.Lock()
	c := e.tor.c
	e.tor.c = nil
	e.tor.jobs = map[int64]*torrentJob{}
	e.tor.resumed = false
	e.tor.mu.Unlock()
	if c != nil {
		c.Close()
	}
	e.closeRetiredVPNs(nil, false)
}

// torrentFailed stops a torrent whose download failed: it isn't seeded,
// and its own folder goes.
func (e *Engine) torrentFailed(id int64) {
	if j := e.torrentJob(id); j != nil {
		e.dropTorrent(j, true)
		return
	}
	if rec, err := e.Store.TorrentFor(context.Background(), id); err == nil && rec.State != store.TorrentDone {
		e.removeTorrentFolder(rec)
		e.Store.SetTorrentState(context.Background(), id, store.TorrentDone)
	}
}

// removeTorrent drops the torrent of a download taken off the list while
// it was still downloading, with its files, or keeps the files where they
// can be seen when they're to stay. One seeding carries on.
func (e *Engine) removeTorrent(ctx context.Context, d store.Download, deleteFiles bool) {
	rec, err := e.Store.TorrentFor(ctx, d.ID)
	if err != nil {
		os.Remove(e.torrentPath(d.ID))
		return
	}
	if rec.State == store.TorrentSeeding {
		return
	}
	if j := e.torrentJob(d.ID); j != nil {
		e.dropTorrent(j, false)
	}
	if !deleteFiles && rec.Folder != "" && rec.State == store.TorrentDownloading {
		src := filepath.Join(e.Dir, torrentDir, rec.Folder)
		if len(listFiles(src)) > 0 {
			to := e.uniqueFolder(rec.Folder)
			if err := os.Rename(src, filepath.Join(e.Dir, to)); err == nil {
				e.Log.Info("kept a removed torrent's files", "name", d.Name, "folder", to)
			}
		}
	}
	e.removeTorrentFolder(rec)
	e.Store.DeleteTorrent(ctx, d.ID)
	os.Remove(e.torrentPath(d.ID))
}

// Seeding is a torrent sharing what it fetched, for the Downloads page.
type Seeding struct {
	store.Torrent
	Ratio     float64 `json:"ratio"`
	GoalRatio float64 `json:"goalRatio"`
	SeededFor int64   `json:"seededSecs"`
	GoalSecs  int64   `json:"goalSecs"`
	Peers     int     `json:"peers"`
	Held      bool    `json:"held,omitempty"`
	Checking  bool    `json:"checking,omitempty"`
}

// Seeding lists the torrents seeding now, or about to again.
func (e *Engine) Seeding(ctx context.Context) ([]Seeding, error) {
	ts, err := LoadTorrentSettings(ctx, e.Store)
	if err != nil {
		return nil, err
	}
	list, err := e.Store.Torrents(ctx, store.TorrentSeeding)
	if err != nil {
		return nil, err
	}
	out := make([]Seeding, 0, len(list))
	for _, rec := range list {
		s := Seeding{Torrent: rec, Checking: true}
		e.tor.mu.Lock()
		j := e.tor.jobs[rec.DownloadID]
		if j != nil && j.seeding {
			s.Torrent, s.Held, s.Checking = j.rec, j.held, false
		}
		e.tor.mu.Unlock()
		if j != nil && !s.Checking {
			s.Peers = j.t.Stats().Peers
		}
		r, secs := ts.SeedGoal(rec.MinRatio, rec.MinSeed)
		s.Ratio, s.GoalRatio, s.SeededFor, s.GoalSecs = torrent.Ratio(s.Uploaded, s.Size), r, int64(s.Seeded/time.Second), int64(secs/time.Second)
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b Seeding) int { return a.AddedAt.Compare(b.AddedAt) })
	return out, nil
}

// StopSeeding stops a torrent seeding now, and deletes its own folder;
// what went into the library stays.
func (e *Engine) StopSeeding(ctx context.Context, id int64) error {
	rec, err := e.Store.TorrentFor(ctx, id)
	if err != nil {
		return err
	}
	if rec.State != store.TorrentSeeding {
		return errors.New("it isn't seeding")
	}
	if j := e.torrentJob(id); j != nil {
		e.dropTorrent(j, true)
	} else {
		e.removeTorrentFolder(rec)
		e.Store.SetTorrentState(ctx, id, store.TorrentDone)
	}
	e.Log.Info("stopped seeding by hand", "name", rec.Name, "id", id)
	return nil
}

// TorrentPort is the port the torrent client listens on, once it's
// started; 0 before.
func (e *Engine) TorrentPort() int {
	e.tor.mu.Lock()
	defer e.tor.mu.Unlock()
	if e.tor.c == nil {
		return 0
	}
	return e.tor.c.Port()
}
