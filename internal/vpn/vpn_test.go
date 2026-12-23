package vpn

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/curve25519"
	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun/netstack"
)

func keyPair(t *testing.T) (priv, pub string) {
	var k [32]byte
	rand.Read(k[:])
	k[0] &= 248
	k[31] = (k[31] & 127) | 64
	p, err := curve25519.X25519(k[:], curve25519.Basepoint)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(k[:]), base64.StdEncoding.EncodeToString(p)
}

func hexKey(s string) string {
	b, _ := base64.StdEncoding.DecodeString(s)
	return hex.EncodeToString(b)
}

func freeUDP(t *testing.T) int {
	c, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).Port
}

// server is a WireGuard VPN server on this computer, at 10.9.0.1 inside,
// answering web requests with the address they came from.
func server(t *testing.T, clientPub string) (pub string, port int) {
	priv, pub := keyPair(t)
	port = freeUDP(t)
	tdev, tnet, err := netstack.CreateNetTUN([]netip.Addr{netip.MustParseAddr("10.9.0.1")}, nil, 1420)
	if err != nil {
		t.Fatal(err)
	}
	dev := device.NewDevice(tdev, conn.NewDefaultBind(), device.NewLogger(device.LogLevelSilent, ""))
	t.Cleanup(dev.Close)
	if err := dev.IpcSet(fmt.Sprintf("private_key=%s\nlisten_port=%d\npublic_key=%s\nallowed_ip=10.9.0.2/32\n", hexKey(priv), port, hexKey(clientPub))); err != nil {
		t.Fatal(err)
	}
	if err := dev.Up(); err != nil {
		t.Fatal(err)
	}
	l, err := tnet.ListenTCP(&net.TCPAddr{Port: 80})
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		fmt.Fprintf(w, "ip=%s\nloc=nl\n", host)
	})}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	return pub, port
}

func TestTunnel(t *testing.T) {
	priv, pub := keyPair(t)
	spub, port := server(t, pub)
	conf := fmt.Sprintf(`# made by a VPN service
[Interface]
PrivateKey = %s
Address = 10.9.0.2/32
DNS = 10.9.0.1

[Peer]
PublicKey = %s
AllowedIPs = 0.0.0.0/0, ::/0
Endpoint = 127.0.0.1:%d
`, priv, spub, port)
	cfg, err := ParseWireGuard(conf)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Name != fmt.Sprintf("127.0.0.1:%d", port) || cfg.Addresses[0].String() != "10.9.0.2" || len(cfg.DNS) != 1 {
		t.Fatalf("parsed %+v", cfg)
	}
	tun, err := Start(context.Background(), cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tun.Close()
	hc := &http.Client{Transport: &http.Transport{DialContext: tun.DialContext}, Timeout: 10 * time.Second}
	res, err := hc.Get("http://10.9.0.1/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if !strings.Contains(string(body), "ip=10.9.0.2") {
		t.Fatalf("the server saw %q", body)
	}
	if tun.Handshake().IsZero() {
		t.Fatal("no handshake after talking through it")
	}
}

func TestParseWireGuardRefuses(t *testing.T) {
	_, pub := keyPair(t)
	for _, c := range []struct{ conf, want string }{
		{"hello", "isn't a WireGuard config"},
		{"[Interface]\nPrivateKey = nope\nAddress = 10.0.0.2/32\n[Peer]\nPublicKey = " + pub + "\nEndpoint = a:1\n", "private key isn't"},
		{"[Interface]\nPrivateKey = " + pub + "\nAddress = 10.0.0.2/32\n[Peer]\nPublicKey = " + pub + "\nEndpoint = a\n", "needs a port"},
		{"[Interface]\nPrivateKey = " + pub + "\n[Peer]\nPublicKey = " + pub + "\nEndpoint = a:1\n", "no Address"},
	} {
		if _, err := ParseWireGuard(c.conf); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: %v, want %q", c.conf, err, c.want)
		}
	}
}

func TestNord(t *testing.T) {
	_, pub := keyPair(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/users/services/credentials":
			if u, p, _ := r.BasicAuth(); u != "token" || p != "good" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			io.WriteString(w, `{"nordlynx_private_key":"abc\/def="}`)
		case "/v1/servers/countries":
			io.WriteString(w, `[{"id":228,"name":"United States","code":"US"}]`)
		case "/v1/servers/recommendations":
			if r.URL.Query().Get("filters[country_id]") != "228" {
				io.WriteString(w, `[]`)
				return
			}
			fmt.Fprintf(w, `[{"name":"United States #9561","hostname":"us9561.nordvpn.com","station":"192.0.2.7",
				"technologies":[{"identifier":"openvpn_udp","metadata":[]},{"identifier":"wireguard_udp","metadata":[{"name":"public_key","value":%q}]}]}]`, pub)
		}
	}))
	defer srv.Close()
	old := NordAPI
	NordAPI = srv.URL
	t.Cleanup(func() { NordAPI = old })
	ctx := context.Background()
	if _, err := NordKey(ctx, "bad"); err == nil || !strings.Contains(err.Error(), "access token") {
		t.Fatalf("bad token: %v", err)
	}
	k, err := NordKey(ctx, " good ")
	if err != nil || k != "abc/def=" {
		t.Fatalf("key %q %v", k, err)
	}
	cs, err := NordCountries(ctx)
	if err != nil || len(cs) != 1 || cs[0].Code != "US" {
		t.Fatalf("countries %+v %v", cs, err)
	}
	c, err := NordConfig(ctx, pub, 228)
	if err != nil || c.Name != "NordVPN us9561" || c.Endpoint != "192.0.2.7:51820" || c.PublicKey != pub || c.Addresses[0] != nordAddress {
		t.Fatalf("config %+v %v", c, err)
	}
	if _, err := NordConfig(ctx, pub, 1); err == nil {
		t.Fatal("a country with no servers gave one")
	}
}
