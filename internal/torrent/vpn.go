package torrent

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
)

// VPN is the connection a VPN gives this computer: the network it made
// and this computer's address on it.
type VPN struct {
	Interface string     `json:"interface"`
	IP        netip.Addr `json:"ip"`
}

// vpnNames start the names VPN apps give the networks they make: OpenVPN
// and most others (tun, tap), WireGuard (wg), PPTP and L2TP (ppp), macOS
// (utun), IPsec, NordVPN (nordlynx), ProtonVPN.
var vpnNames = []string{"tun", "tap", "wg", "ppp", "utun", "ipsec", "nordlynx", "proton"}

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
		return VPN{}, errors.New("no VPN is connected (there's no network like tun0 or wg0)")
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
