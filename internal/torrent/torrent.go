// Package torrent is Box Office's own BitTorrent client, in place of
// qBittorrent, Transmission or Deluge: it fetches a torrent's files into a
// folder and seeds them back to others, with the anacrolix/torrent
// library. The downloader decides what to fetch and for how long to seed;
// this package only runs the swarm.
package torrent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/anacrolix/dht/v2"
	"io"
	"log/slog"
	"math"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	g "github.com/anacrolix/generics"
	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
	"golang.org/x/time/rate"
)

// DefaultPort is the port Box Office listens on for other peers.
const DefaultPort = 6881

// Config says how the client runs.
type Config struct {
	// Port is where other peers reach Box Office (TCP and UDP); 0 picks
	// any free one.
	Port int
	// Local keeps to the computer: no DHT, no port forwarding, no
	// trackers' help finding peers beyond what's given. For tests.
	Local bool
	// Bind, when set, keeps every connection to this address, a VPN's
	// (see FindVPN): peers, trackers and the DHT. Should the VPN drop,
	// nothing goes out another way. Only IPv4 is used then.
	Bind netip.Addr
	// Net, when set, carries every connection instead of the computer's
	// own network: a VPN Box Office runs itself (internal/vpn). Nothing
	// the client sends can go any other way. Wins over Bind.
	Net Network
	Log *slog.Logger
}

// Network is a network of Box Office's own, such as a VPN tunnel.
type Network interface {
	DialContext(ctx context.Context, network, addr string) (net.Conn, error)
	ListenTCP(port int) (net.Listener, error)
	ListenUDP(port int) (net.PacketConn, error)
	LookupIP(host string) ([]net.IP, error)
}

// netDialer dials peers through a Network.
type netDialer struct{ n Network }

func (d netDialer) Dial(ctx context.Context, addr string) (net.Conn, error) {
	return d.n.DialContext(ctx, "tcp", addr)
}
func (netDialer) DialerNetwork() string { return "tcp" }

// Client runs every torrent.
type Client struct {
	cl       *torrent.Client
	down, up *rate.Limiter
	log      *slog.Logger
	mu       sync.Mutex
	all      map[*Torrent]bool
	bind     netip.Addr
	net      Network
	onClose  func()
}

// New starts a client listening on cfg.Port.
func New(cfg Config) (*Client, error) {
	log := cfg.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	c := &Client{log: log, all: map[*Torrent]bool{}, bind: cfg.Bind, net: cfg.Net}
	tc := torrent.NewDefaultClientConfig()
	tc.ListenPort = cfg.Port
	tc.Seed = true
	tc.Slogger = log.With("part", "torrent")
	// Nothing is kept in a default folder: every torrent gets its own.
	tc.DefaultStorage = storage.NewFileOpts(storage.NewFileClientOpts{ClientBaseDir: filepath.Join(os.TempDir(), "boxoffice-torrent-unused"), DisableMmap: true})
	// With no burst set, the library works one out from the limit, which
	// for no limit overflows and stops every connection; so each is set.
	c.down = rate.NewLimiter(rate.Inf, 4<<20)
	c.up = rate.NewLimiter(rate.Inf, max(tc.MaxAllocPeerRequestDataPerConn, 1<<20))
	tc.DownloadRateLimiter = c.down
	tc.UploadRateLimiter = c.up
	tc.DisableWebtorrent = true
	if b := cfg.Bind; b.IsValid() && cfg.Net == nil {
		host := b.String()
		tc.ListenHost = func(string) string { return host }
		tc.DisableIPv6 = b.Is4()
		// The router at home can't forward a port to a VPN's address.
		tc.NoDefaultPortForwarding = true
		d := &net.Dialer{LocalAddr: &net.TCPAddr{IP: b.AsSlice()}}
		tc.TrackerDialContext = d.DialContext
		tc.HTTPDialContext = d.DialContext
		tc.TrackerListenPacket = func(network, _ string) (net.PacketConn, error) {
			return net.ListenPacket(network, net.JoinHostPort(host, "0"))
		}
	}
	if n := cfg.Net; n != nil {
		// Peers over uTP (and the DHT, which shares its socket) through
		// the network's UDP; over TCP through its dialer and listener,
		// added below. The computer's own network isn't touched.
		tc.DisableTCP = true
		tc.DisableIPv6 = true
		tc.NoDefaultPortForwarding = true
		tc.ListenHost = func(string) string { return "" }
		port := cfg.Port
		tc.ListenPacket = func(string, string) (net.PacketConn, error) { return n.ListenUDP(port) }
		tc.TrackerDialContext = n.DialContext
		tc.HTTPDialContext = n.DialContext
		tc.TrackerListenPacket = func(string, string) (net.PacketConn, error) { return n.ListenUDP(0) }
		tc.LookupTrackerIp = func(u *url.URL) ([]net.IP, error) { return n.LookupIP(u.Hostname()) }
		tc.DhtStartingNodes = func(string) dht.StartingNodesGetter {
			return func() ([]dht.Addr, error) {
				var out []dht.Addr
				for _, hp := range dht.DefaultGlobalBootstrapHostPorts {
					host, p, err := net.SplitHostPort(hp)
					if err != nil {
						continue
					}
					pn, _ := strconv.Atoi(p)
					ips, err := n.LookupIP(host)
					if err != nil {
						continue
					}
					for _, ip := range ips {
						if ip.To4() != nil {
							out = append(out, dht.NewAddr(&net.UDPAddr{IP: ip, Port: pn}))
						}
					}
				}
				return out, nil
			}
		}
	}
	if cfg.Local {
		tc.NoDHT = true
		tc.NoDefaultPortForwarding = true
		tc.DisableIPv6 = true
		tc.ListenHost = func(string) string { return "127.0.0.1" }
		tc.DisableUTP = true
		tc.DisableTrackers = true
	}
	cl, err := torrent.NewClient(tc)
	if err != nil {
		return nil, fmt.Errorf("start the torrent client on port %d: %w", cfg.Port, err)
	}
	c.cl = cl
	if n := cfg.Net; n != nil {
		port := cfg.Port
		if port == 0 {
			port = cl.LocalPort()
		}
		l, err := n.ListenTCP(port)
		if err != nil {
			cl.Close()
			return nil, fmt.Errorf("listen through the VPN on port %d: %w", port, err)
		}
		cl.AddDialer(netDialer{n})
		cl.AddListener(l)
		c.onClose = func() { l.Close() }
	}
	return c, nil
}

// Close stops every torrent and the client.
func (c *Client) Close() {
	c.mu.Lock()
	all := c.all
	c.all = map[*Torrent]bool{}
	c.mu.Unlock()
	for t := range all {
		t.close()
	}
	c.cl.Close()
	if c.onClose != nil {
		c.onClose()
	}
}

// Net is the network the client keeps to, if any.
func (c *Client) Net() Network { return c.net }

// Bind is the address the client keeps to, if any.
func (c *Client) Bind() netip.Addr { return c.bind }

// Port is the port the client listens on.
func (c *Client) Port() int { return c.cl.LocalPort() }

// SetLimits caps the speed in bytes a second, both ways; 0 is no cap.
func (c *Client) SetLimits(down, up int64) {
	set := func(l *rate.Limiter, n int64) {
		lim := rate.Inf
		if n > 0 {
			lim = rate.Limit(n)
		}
		if l.Limit() != lim {
			l.SetLimit(lim)
		}
	}
	set(c.down, down)
	set(c.up, up)
}

// Source is what a torrent is added from: its .torrent file, or a magnet
// link (whose files are learned from peers).
type Source struct {
	Metainfo []byte
	Magnet   string
}

// ErrNotTorrent means what was given is neither a .torrent file nor a
// magnet link.
var ErrNotTorrent = errors.New("that isn't a .torrent file or a magnet link")

// Check reads a source without adding it, and says its info hash and,
// for a .torrent file, its name and size.
func Check(src Source) (hash, name string, size int64, err error) {
	switch {
	case len(src.Metainfo) > 0:
		mi, err := metainfo.Load(bytes.NewReader(src.Metainfo))
		if err != nil {
			return "", "", 0, ErrNotTorrent
		}
		info, err := mi.UnmarshalInfo()
		if err != nil {
			return "", "", 0, ErrNotTorrent
		}
		return mi.HashInfoBytes().HexString(), info.BestName(), info.TotalLength(), nil
	case src.Magnet != "":
		m, err := metainfo.ParseMagnetUri(src.Magnet)
		if err != nil {
			return "", "", 0, ErrNotTorrent
		}
		return m.InfoHash.HexString(), m.DisplayName, 0, nil
	}
	return "", "", 0, ErrNotTorrent
}

// Add starts a torrent whose files go in dir. It fetches nothing until
// Download; it does seed what's already there once it's checked.
func (c *Client) Add(src Source, dir string) (*Torrent, error) {
	var spec *torrent.TorrentSpec
	switch {
	case len(src.Metainfo) > 0:
		mi, err := metainfo.Load(bytes.NewReader(src.Metainfo))
		if err != nil {
			return nil, ErrNotTorrent
		}
		if spec, err = torrent.TorrentSpecFromMetaInfoErr(mi); err != nil {
			return nil, ErrNotTorrent
		}
	case src.Magnet != "":
		var err error
		if spec, err = torrent.TorrentSpecFromMagnetUri(src.Magnet); err != nil {
			return nil, ErrNotTorrent
		}
	default:
		return nil, ErrNotTorrent
	}
	st := storage.NewFileOpts(storage.NewFileClientOpts{
		ClientBaseDir: dir,
		// Every file goes straight in dir, under the torrent's own name.
		TorrentDirMaker: func(base string, _ *metainfo.Info, _ metainfo.Hash) string { return base },
		// The downloads folder is often a network share, where a mapped
		// file that drops out kills the process; and other parts of Box
		// Office read the files too.
		DisableMmap:  true,
		UsePartFiles: g.Some(true),
		FilePerm:     g.Some[os.FileMode](0o640),
		DirPerm:      g.Some[os.FileMode](0o750),
		Logger:       c.log.With("part", "torrent storage"),
	})
	spec.Storage = st
	spec.DisallowDataDownload = true
	t, isNew, err := c.cl.AddTorrentSpec(spec)
	if err != nil {
		st.Close()
		return nil, err
	}
	if !isNew {
		st.Close()
		return nil, errors.New("that torrent is downloading already")
	}
	tt := &Torrent{c: c, t: t, st: st}
	c.mu.Lock()
	c.all[tt] = true
	c.mu.Unlock()
	return tt, nil
}

// AddClientPeer tells a torrent another client here has it, for tests.
func (t *Torrent) AddClientPeer(c *Client) { t.t.AddClientPeer(c.cl) }

// Torrent is one torrent in the client.
type Torrent struct {
	c      *Client
	t      *torrent.Torrent
	st     storage.ClientImplCloser
	mu     sync.Mutex
	held   bool // paused by hand or for the queue
	closed bool
}

// Hash is the torrent's info hash.
func (t *Torrent) Hash() string { return t.t.InfoHash().HexString() }

// GotInfo is closed once the torrent's files are known: at once for a
// .torrent file, once a peer sends them for a magnet link.
func (t *Torrent) GotInfo() <-chan struct{} { return t.t.GotInfo() }

// HasInfo says whether the files are known.
func (t *Torrent) HasInfo() bool { return t.t.Info() != nil }

// Name is the torrent's name, once its files are known.
func (t *Torrent) Name() string { return t.t.Name() }

// Size is how big its files are, once they're known.
func (t *Torrent) Size() int64 {
	if t.t.Info() == nil {
		return 0
	}
	return t.t.Length()
}

// Private says whether the torrent is for one tracker's members only
// (BEP 27), so peers come from its tracker alone.
func (t *Torrent) Private() bool {
	info := t.t.Info()
	return info != nil && info.Private != nil && *info.Private
}

// Metainfo is the torrent as a .torrent file, once its files are known,
// to add it again after a restart without asking peers.
func (t *Torrent) Metainfo() ([]byte, error) {
	if t.t.Info() == nil {
		return nil, errors.New("the torrent's files aren't known yet")
	}
	mi := t.t.Metainfo()
	var b bytes.Buffer
	if err := mi.Write(&b); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// File is one of a torrent's files: Path is where it is in the torrent's
// folder, Rel where it is under the torrent's own name (its name alone,
// for a torrent of one file).
type File struct {
	Path, Rel string
	Size      int64
}

// Files are the torrent's files, once known, leaving out padding.
func (t *Torrent) Files() []File {
	if t.t.Info() == nil {
		return nil
	}
	var out []File
	for _, f := range t.t.Files() {
		if strings.Contains(f.FileInfo().Attr, "p") {
			continue
		}
		out = append(out, File{Path: filepath.FromSlash(f.Path()), Rel: filepath.FromSlash(f.DisplayPath()), Size: f.Length()})
	}
	return out
}

// Root is the file or folder, relative to the torrent's folder, its files
// are in: its name.
func (t *Torrent) Root() string {
	info := t.t.Info()
	if info == nil {
		return ""
	}
	if n := info.BestName(); n != metainfo.NoName && n != "" {
		return n
	}
	return t.Hash()
}

// Download fetches every file.
func (t *Torrent) Download() {
	t.t.DownloadAll()
	t.mu.Lock()
	held := t.held
	t.mu.Unlock()
	if !held {
		t.t.AllowDataDownload()
	}
}

// Hold stops it fetching and seeding, without dropping it; Release lets
// it carry on.
func (t *Torrent) Hold() {
	t.mu.Lock()
	t.held = true
	t.mu.Unlock()
	t.t.DisallowDataDownload()
	t.t.DisallowDataUpload()
}

// Release undoes Hold.
func (t *Torrent) Release() {
	t.mu.Lock()
	t.held = false
	t.mu.Unlock()
	t.t.AllowDataDownload()
	t.t.AllowDataUpload()
}

// StopFetching stops it downloading while it carries on seeding what it
// has.
func (t *Torrent) StopFetching() { t.t.DisallowDataDownload() }

// Done is how many bytes of its files it has, checked.
func (t *Torrent) Done() int64 {
	if t.t.Info() == nil {
		return 0
	}
	return t.t.BytesCompleted()
}

// Complete says whether every file is here and checked.
func (t *Torrent) Complete() bool {
	return t.t.Info() != nil && t.t.Complete().Bool()
}

// Stats are what a torrent has sent and received, and its peers now.
type Stats struct {
	Uploaded, Downloaded int64 // data bytes, since it was added this time
	Peers, Seeds         int   // connected now
	Known                int   // peers it knows of
}

// Stats says how it's doing.
func (t *Torrent) Stats() Stats {
	s := t.t.Stats()
	return Stats{
		Uploaded: s.BytesWrittenData.Int64(), Downloaded: s.BytesReadUsefulData.Int64(),
		Peers: s.ActivePeers, Seeds: s.ConnectedSeeders, Known: s.TotalPeers,
	}
}

// Verify checks the files already there against the torrent, so it
// carries on from them; it waits until that's done.
func (t *Torrent) Verify(ctx context.Context) error {
	return t.t.VerifyDataContext(ctx)
}

// Close drops the torrent: it stops fetching and seeding. Its files stay.
func (t *Torrent) Close() {
	t.c.mu.Lock()
	delete(t.c.all, t)
	t.c.mu.Unlock()
	t.close()
}

func (t *Torrent) close() {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	t.closed = true
	t.mu.Unlock()
	t.t.Drop()
	<-t.t.Closed()
	t.st.Close()
}

// ReadMetainfo reads a .torrent file, checking it is one.
func ReadMetainfo(r io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, 16<<20))
	if err != nil {
		return nil, err
	}
	if _, _, _, err := Check(Source{Metainfo: b}); err != nil {
		return nil, err
	}
	return b, nil
}

// IsMagnet says whether s is a magnet link.
func IsMagnet(s string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(s)), "magnet:?")
}

// Ratio is uploaded over size, as torrent clients show it.
func Ratio(uploaded, size int64) float64 {
	if size <= 0 {
		return 0
	}
	r := float64(uploaded) / float64(size)
	return math.Round(r*100) / 100
}
