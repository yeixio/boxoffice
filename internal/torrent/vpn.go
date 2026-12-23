package torrent

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"
)

// VPN is the connection a VPN gives this computer: the network it made
// and this computer's address on it.
type VPN struct {
	Interface string     `json:"interface"`
	IP        netip.Addr `json:"ip"`
	// Net is the VPN's own network when Box Office runs the VPN itself;
	// nil when the computer has one.
	Net Network `json:"-"`
}

// vpnNames start the names VPN apps give the networks they make: OpenVPN
// and most apps built on it (tun, tap), WireGuard (wg, also gluetun's,
// Mullvad's wg0-mullvad and PIA's wgpia0), PPTP and L2TP (ppp), macOS
// (utun), IPsec, and the apps' own: NordVPN (nordlynx), ProtonVPN (proton0),
// Surfshark, Mullvad, ExpressVPN, CyberGhost, Windscribe, IVPN.
var vpnNames = []string{"tun", "tap", "wg", "ppp", "utun", "ipsec", "nordlynx", "proton", "surfshark", "mullvad",
	"expressvpn", "cyberghost", "windscribe", "ivpn"}

// iface is what FindVPN needs to know of a network.
type iface struct {
	Name  string
	Up    bool
	P2P   bool
	Loop  bool
	Addrs []netip.Addr
}

// Swapped in tests.
var (
	interfaces = listInterfaces
	// outward is the address this computer sends from to reach the
	// internet, as the routing table has it; no packet is sent.
	outward = func() (netip.Addr, error) {
		c, err := net.Dial("udp4", "1.1.1.1:53")
		if err != nil {
			return netip.Addr{}, err
		}
		defer c.Close()
		ap, err := netip.ParseAddrPort(c.LocalAddr().String())
		if err != nil {
			return netip.Addr{}, err
		}
		return ap.Addr().Unmap(), nil
	}
)

func listInterfaces() ([]iface, error) {
	all, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	out := make([]iface, 0, len(all))
	for _, n := range all {
		f := iface{Name: n.Name, Up: n.Flags&net.FlagUp != 0, P2P: n.Flags&net.FlagPointToPoint != 0, Loop: n.Flags&net.FlagLoopback != 0}
		addrs, _ := n.Addrs()
		for _, a := range addrs {
			if p, err := netip.ParsePrefix(a.String()); err == nil {
				f.Addrs = append(f.Addrs, p.Addr().Unmap())
			}
		}
		out = append(out, f)
	}
	return out, nil
}

// looksLikeVPN says whether a network's name or kind is a VPN's.
func looksLikeVPN(f iface) bool {
	if f.P2P {
		return true
	}
	n := strings.ToLower(f.Name)
	return slices.ContainsFunc(vpnNames, func(p string) bool { return strings.HasPrefix(n, p) })
}

func ipv4(f iface) (netip.Addr, bool) {
	for _, a := range f.Addrs {
		if a.Is4() && !a.IsLoopback() && !a.IsLinkLocalUnicast() && !a.IsUnspecified() {
			return a, true
		}
	}
	return netip.Addr{}, false
}

// FindVPN finds the VPN this computer reaches the internet through: the
// network named name, or with name "", any network a VPN app makes (tun0,
// wg0 and the like). It's an error when there's none, or when there is one
// but the internet is reached another way, so torrents would leave from
// the computer's own address.
func FindVPN(name string) (VPN, error) {
	all, err := interfaces()
	if err != nil {
		return VPN{}, fmt.Errorf("couldn't list this computer's networks: %w", err)
	}
	var found []VPN
	for _, f := range all {
		if f.Loop || (name != "" && f.Name != name) || (name == "" && !looksLikeVPN(f)) {
			continue
		}
		if !f.Up {
			if name != "" {
				return VPN{}, fmt.Errorf("the VPN's network %s is down", name)
			}
			continue
		}
		ip, ok := ipv4(f)
		if !ok {
			if name != "" {
				return VPN{}, fmt.Errorf("the VPN's network %s has no address yet", name)
			}
			continue
		}
		found = append(found, VPN{Interface: f.Name, IP: ip})
	}
	if len(found) == 0 {
		if name != "" {
			return VPN{}, fmt.Errorf("there's no network called %s; is the VPN connected?", name)
		}
		return VPN{}, errors.New("no VPN is connected on this computer; choose NordVPN or another VPN service under Settings, Connections, Torrents, and Box Office connects to it by itself")
	}
	out, err := outward()
	if err != nil {
		return VPN{}, fmt.Errorf("couldn't tell how the internet is reached: %w", err)
	}
	for _, v := range found {
		if v.IP == out {
			return v, nil
		}
	}
	return VPN{}, fmt.Errorf("a VPN is connected (%s), but the internet is reached without it, so torrents would show your own address", found[0].Interface)
}

// Seen is how the internet sees a connection: its public address, and
// the country that address is in, as two capital letters, if known.
type Seen struct {
	IP      netip.Addr `json:"ip"`
	Country string     `json:"country,omitempty"`
}

// traceURL answers with "ip=" and "loc=" lines for whoever asks
// (Cloudflare's trace page, at its address so no name is looked up first).
// Swapped in tests.
var traceURL = "https://1.1.1.1/cdn-cgi/trace"

// SeenAs asks, through a connection from the address from (the VPN's),
// what address the internet sees: the one other torrent users see.
func SeenAs(ctx context.Context, from netip.Addr) (Seen, error) {
	d := &net.Dialer{Timeout: 10 * time.Second}
	if from.IsValid() {
		d.LocalAddr = &net.TCPAddr{IP: from.AsSlice()}
	}
	return SeenThrough(ctx, d.DialContext)
}

// SeenThrough asks, through connections made by dial (a VPN tunnel's),
// what address the internet sees.
func SeenThrough(ctx context.Context, dial func(ctx context.Context, network, addr string) (net.Conn, error)) (Seen, error) {
	tr := &http.Transport{DialContext: dial, TLSHandshakeTimeout: 10 * time.Second, Proxy: nil}
	defer tr.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, traceURL, nil)
	if err != nil {
		return Seen{}, err
	}
	res, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		return Seen{}, fmt.Errorf("couldn't reach the internet through the VPN: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return Seen{}, fmt.Errorf("asking what address the internet sees answered %s", res.Status)
	}
	var out Seen
	sc := bufio.NewScanner(io.LimitReader(res.Body, 16<<10))
	for sc.Scan() {
		k, v, _ := strings.Cut(sc.Text(), "=")
		switch k {
		case "ip":
			if a, err := netip.ParseAddr(v); err == nil {
				out.IP = a.Unmap()
			}
		case "loc":
			if len(v) == 2 && v != "XX" {
				out.Country = strings.ToUpper(v)
			}
		}
	}
	if !out.IP.IsValid() {
		return Seen{}, errors.New("couldn't tell what address the internet sees")
	}
	return out, nil
}
