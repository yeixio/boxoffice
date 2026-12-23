package downloader

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/yeixio/boxoffice/internal/torrent"
	"github.com/yeixio/boxoffice/internal/vpn"
)

// A VPN Box Office connects to itself (NordVPN, or any service's
// WireGuard file), so nobody has to set one up on the computer. It runs
// inside Box Office and only the torrent client uses it: nothing else
// Box Office does goes through it, and nothing the torrent client sends
// can go any other way. A VPN that won't connect holds torrents and
// nothing else.

// OwnTunnel is a running VPN of Box Office's own.
type OwnTunnel interface {
	torrent.Network
	Config() vpn.Config
	Handshake() time.Time
	Close()
}

// ownVPN keeps the VPN of Box Office's own.
type ownVPN struct {
	mu sync.Mutex
	// key says what tun was made from; a change makes it afresh.
	key     string
	tun     OwnTunnel
	started time.Time
	err     error
	failed  time.Time
	// retired are tunnels given up on that a torrent client may still
	// hold; each is closed once no client uses it.
	retired []OwnTunnel
}

// Waits of a VPN of Box Office's own.
var (
	// ownVPNConnect is how long a new tunnel has to hear from its server.
	ownVPNConnect = 30 * time.Second
	// ownVPNSilent is how long a tunnel may go without hearing from its
	// server (WireGuard hears every two minutes or so) before it's down.
	ownVPNSilent = 5 * time.Minute
	// ownVPNRetry is how long after a failure it's tried again.
	ownVPNRetry = time.Minute
)

func (ts TorrentSettings) ownVPNKey() string {
	switch ts.VPNKind {
	case VPNNord:
		return "nord\x00" + ts.NordToken + "\x00" + strconv.Itoa(ts.NordCountry)
	case VPNWireGuard:
		return "wg\x00" + ts.WireGuard
	}
	return ""
}

// startOwnVPN makes the tunnel ts describes.
func (e *Engine) startOwnVPN(ctx context.Context, ts TorrentSettings) (OwnTunnel, error) {
	if e.StartVPN != nil {
		return e.StartVPN(ctx, ts)
	}
	var cfg vpn.Config
	switch ts.VPNKind {
	case VPNNord:
		if ts.NordToken == "" {
			return nil, errors.New("add your NordVPN access token")
		}
		key, err := vpn.NordKey(ctx, ts.NordToken)
		if err != nil {
			return nil, err
		}
		if cfg, err = vpn.NordConfig(ctx, key, ts.NordCountry); err != nil {
			return nil, err
		}
	case VPNWireGuard:
		if ts.WireGuard == "" {
			return nil, errors.New("add your VPN service's WireGuard file")
		}
		var err error
		if cfg, err = vpn.ParseWireGuard(ts.WireGuard); err != nil {
			return nil, err
		}
	default:
		return nil, errors.New("no VPN chosen")
	}
	t, err := vpn.Start(ctx, cfg, e.Log.With("vpn", cfg.Name))
	if err != nil {
		return nil, err
	}
	return t, nil
}

// ownTunnel is the VPN of Box Office's own that ts asks for, connecting
// it if need be, or why torrents can't use it now.
func (e *Engine) ownTunnel(ts TorrentSettings) (torrent.VPN, error) {
	o := &e.own
	o.mu.Lock()
	defer o.mu.Unlock()
	key := ts.ownVPNKey()
	if key != o.key {
		o.retire()
		o.key, o.err, o.failed = key, nil, time.Time{}
	}
	if o.tun == nil {
		if o.err != nil && time.Since(o.failed) < ownVPNRetry {
			return torrent.VPN{}, o.err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		t, err := e.startOwnVPN(ctx, ts)
		cancel()
		if err != nil {
			o.err, o.failed = err, time.Now()
			return torrent.VPN{}, err
		}
		o.tun, o.started, o.err = t, time.Now(), nil
	}
	name := o.tun.Config().Name
	hs := o.tun.Handshake()
	switch {
	case hs.IsZero() && time.Since(o.started) < ownVPNConnect:
		return torrent.VPN{}, fmt.Errorf("connecting to %s", name)
	case hs.IsZero() || time.Since(hs) > ownVPNSilent:
		o.err, o.failed = fmt.Errorf("%s doesn't answer; check the details you gave, or try another server or country", name), time.Now()
		o.retire()
		return torrent.VPN{}, o.err
	}
	addrs := o.tun.Config().Addresses
	v := torrent.VPN{Interface: name, Net: o.tun}
	if len(addrs) > 0 {
		v.IP = addrs[0]
	}
	return v, nil
}

// retire gives up on the current tunnel; it's closed once no torrent
// client uses it (closing it under one would leave it spinning).
func (o *ownVPN) retire() {
	if o.tun != nil {
		o.retired = append(o.retired, o.tun)
		o.tun = nil
	}
}

// closeRetiredVPNs closes the tunnels given up on that the torrent client
// in (if any) doesn't use; with all, the current one too.
func (e *Engine) closeRetiredVPNs(in torrent.Network, all bool) {
	o := &e.own
	o.mu.Lock()
	if all {
		o.retire()
		o.key = ""
	}
	var keep []OwnTunnel
	var shut []OwnTunnel
	for _, t := range o.retired {
		if in != nil && torrent.Network(t) == in {
			keep = append(keep, t)
		} else {
			shut = append(shut, t)
		}
	}
	o.retired = keep
	o.mu.Unlock()
	for _, t := range shut {
		t.Close()
	}
}

// stopOwnVPNUnless closes the tunnels torrents no longer use, and the
// VPN of Box Office's own too when ts doesn't ask for one.
func (e *Engine) stopOwnVPNUnless(ts TorrentSettings) {
	e.tor.mu.Lock()
	var in torrent.Network
	if e.tor.c != nil {
		in = e.tor.c.Net()
	}
	e.tor.mu.Unlock()
	e.closeRetiredVPNs(in, !ts.Enabled || !ts.VPN || ts.VPNKind == VPNSystem)
}
