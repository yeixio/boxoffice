package torrent

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

func fakeNet(t *testing.T, all []iface, out string, outErr error) {
	t.Helper()
	li, ow := interfaces, outward
	t.Cleanup(func() { interfaces, outward = li, ow })
	interfaces = func() ([]iface, error) { return all, nil }
	outward = func() (netip.Addr, error) {
		if outErr != nil {
			return netip.Addr{}, outErr
		}
		return netip.MustParseAddr(out), nil
	}
}

func addrs(s ...string) []netip.Addr {
	var out []netip.Addr
	for _, a := range s {
		out = append(out, netip.MustParseAddr(a))
	}
	return out
}

func TestFindVPN(t *testing.T) {
	lo := iface{Name: "lo", Up: true, Loop: true, Addrs: addrs("127.0.0.1")}
	eth := iface{Name: "eth0", Up: true, Addrs: addrs("10.42.0.17", "fe80::1")}
	tun := iface{Name: "tun0", Up: true, P2P: true, Addrs: addrs("fe80::2", "10.8.0.2")}
	wg := iface{Name: "wg0", Up: true, Addrs: addrs("10.64.1.5")}
	for _, c := range []struct {
		name, want, wantErr string
		all                 []iface
		out                 string
		outErr              error
		iface               string
	}{
		{name: "tun", all: []iface{lo, eth, tun}, out: "10.8.0.2", want: "tun0 10.8.0.2"},
		{name: "wireguard by name", all: []iface{lo, eth, wg}, out: "10.64.1.5", want: "wg0 10.64.1.5"},
		{name: "none", all: []iface{lo, eth}, out: "10.42.0.17", wantErr: "no VPN is connected"},
		{name: "down", all: []iface{lo, eth, {Name: "tun0", Addrs: addrs("10.8.0.2")}}, out: "10.42.0.17", wantErr: "no VPN is connected"},
		{name: "no address yet", all: []iface{lo, eth, {Name: "wg0", Up: true}}, out: "10.42.0.17", wantErr: "no VPN is connected"},
		{name: "up but not the way out", all: []iface{lo, eth, tun}, out: "10.42.0.17", wantErr: "reached without it"},
		{name: "no route", all: []iface{lo, tun}, outErr: errors.New("network is unreachable"), wantErr: "unreachable"},
		{name: "named", all: []iface{lo, eth, {Name: "vpn1", Up: true, Addrs: addrs("10.9.0.3")}}, out: "10.9.0.3", iface: "vpn1", want: "vpn1 10.9.0.3"},
		{name: "named missing", all: []iface{lo, eth, tun}, out: "10.8.0.2", iface: "vpn1", wantErr: "no network called vpn1"},
		{name: "named down", all: []iface{lo, eth, {Name: "vpn1", Addrs: addrs("10.9.0.3")}}, out: "10.42.0.17", iface: "vpn1", wantErr: "vpn1 is down"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fakeNet(t, c.all, c.out, c.outErr)
			v, err := FindVPN(c.iface)
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("got %v %v, want an error with %q", v, err, c.wantErr)
				}
				return
			}
			if err != nil || v.Interface+" "+v.IP.String() != c.want {
				t.Fatalf("got %v %v, want %s", v, err, c.want)
			}
		})
	}
}

func TestSeenAs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "fl=1\nh=1.1.1.1\nip=203.0.113.9\nts=1\nloc=nl\nwarp=off\n")
	}))
	defer srv.Close()
	old := traceURL
	traceURL = srv.URL
	t.Cleanup(func() { traceURL = old })
	s, err := SeenAs(context.Background(), netip.MustParseAddr("127.0.0.1"))
	if err != nil || s.IP.String() != "203.0.113.9" || s.Country != "NL" {
		t.Fatalf("%+v %v", s, err)
	}
	traceURL = srv.URL + "/nope"
	srv.Config.Handler = http.NotFoundHandler()
	if _, err := SeenAs(context.Background(), netip.Addr{}); err == nil {
		t.Fatal("no error for a 404")
	}
}
