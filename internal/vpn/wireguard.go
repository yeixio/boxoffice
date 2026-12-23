// Package vpn connects Box Office to a WireGuard VPN by itself, in user
// space: no network of the computer's is changed and no special rights are
// needed. Only what is sent through a Tunnel goes through the VPN; the rest
// of Box Office goes on as before. If the VPN stops answering, what was
// sent through the tunnel has nowhere else to go.
package vpn

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun/netstack"
)

// Config is what it takes to reach a WireGuard VPN server.
type Config struct {
	// Name says which server, for people: "NordVPN us9561", or the
	// endpoint.
	Name string
	// PrivateKey is this side's key, PublicKey the server's, both base64;
	// PresharedKey is optional.
	PrivateKey, PublicKey, PresharedKey string
	// Endpoint is the server, host:port.
	Endpoint string
	// Addresses are this side's addresses inside the VPN.
	Addresses []netip.Addr
	// DNS are the VPN's name servers, asked through it.
	DNS []netip.Addr
}

func key(name, s string) (string, error) {
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil || len(b) != 32 {
		return "", fmt.Errorf("the %s isn't a WireGuard key", name)
	}
	return hex.EncodeToString(b), nil
}

// Check says what's wrong with the config, if anything.
func (c Config) Check() error {
	if _, err := key("private key", c.PrivateKey); err != nil {
		return err
	}
	if _, err := key("server's public key", c.PublicKey); err != nil {
		return err
	}
	if c.PresharedKey != "" {
		if _, err := key("preshared key", c.PresharedKey); err != nil {
			return err
		}
	}
	if _, _, err := net.SplitHostPort(c.Endpoint); err != nil {
		return errors.New("the server's address (Endpoint) needs a port, like vpn.example.com:51820")
	}
	if len(c.Addresses) == 0 {
		return errors.New("the config has no Address for this side")
	}
	return nil
}

// ParseWireGuard reads a WireGuard config file, as VPN services give them
// out (wg-quick's format): [Interface] PrivateKey, Address, DNS, and one
// [Peer] PublicKey, PresharedKey, Endpoint. AllowedIPs is passed over:
// everything sent through the tunnel goes to the VPN.
func ParseWireGuard(text string) (Config, error) {
	var c Config
	section := ""
	peers := 0
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if i := strings.IndexAny(line, "#;"); i >= 0 {
			line = strings.TrimSpace(line[:i])
		}
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.ToLower(strings.Trim(line, "[] "))
			if section == "peer" {
				peers++
			}
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k, v = strings.ToLower(strings.TrimSpace(k)), strings.TrimSpace(v)
		switch section + "." + k {
		case "interface.privatekey":
			c.PrivateKey = v
		case "interface.address":
			for _, a := range strings.Split(v, ",") {
				a = strings.TrimSpace(a)
				if p, err := netip.ParsePrefix(a); err == nil {
					c.Addresses = append(c.Addresses, p.Addr())
				} else if ip, err := netip.ParseAddr(a); err == nil {
					c.Addresses = append(c.Addresses, ip)
				}
			}
		case "interface.dns":
			for _, a := range strings.Split(v, ",") {
				if ip, err := netip.ParseAddr(strings.TrimSpace(a)); err == nil {
					c.DNS = append(c.DNS, ip)
				}
			}
		case "peer.publickey":
			if peers == 1 {
				c.PublicKey = v
			}
		case "peer.presharedkey":
			if peers == 1 {
				c.PresharedKey = v
			}
		case "peer.endpoint":
			if peers == 1 {
				c.Endpoint = v
			}
		}
	}
	if c.PrivateKey == "" && c.PublicKey == "" {
		return Config{}, errors.New("that isn't a WireGuard config: it should have an [Interface] with a PrivateKey and a [Peer] with a PublicKey")
	}
	c.Name = c.Endpoint
	if err := c.Check(); err != nil {
		return Config{}, err
	}
	return c, nil
}

// Tunnel is a running connection to a WireGuard VPN.
type Tunnel struct {
	cfg  Config
	dev  *device.Device
	net  *netstack.Net
	once sync.Once
}

// Start connects to the VPN. It returns at once: WireGuard says nothing
// until something is sent, so see Handshake for whether it answered.
func Start(ctx context.Context, cfg Config, log *slog.Logger) (*Tunnel, error) {
	if err := cfg.Check(); err != nil {
		return nil, err
	}
	host, port, _ := net.SplitHostPort(cfg.Endpoint)
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil || len(ips) == 0 {
		return nil, fmt.Errorf("couldn't find the VPN server %s: %w", host, err)
	}
	ep := ips[0].Unmap()
	for _, ip := range ips {
		if ip.Is4() {
			ep = ip.Unmap()
			break
		}
	}
	p, err := strconv.Atoi(port)
	if err != nil {
		return nil, fmt.Errorf("the VPN server's port %q isn't a number", port)
	}
	dns := cfg.DNS
	if len(dns) == 0 {
		dns = []netip.Addr{netip.MustParseAddr("1.1.1.1")}
	}
	tdev, tnet, err := netstack.CreateNetTUN(cfg.Addresses, dns, 1420)
	if err != nil {
		return nil, fmt.Errorf("couldn't make the VPN's network: %w", err)
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	wl := log.With("part", "vpn")
	dev := device.NewDevice(tdev, conn.NewDefaultBind(), &device.Logger{
		Verbosef: func(string, ...any) {},
		Errorf:   func(f string, a ...any) { wl.Debug(fmt.Sprintf(f, a...)) },
	})
	priv, _ := key("private key", cfg.PrivateKey)
	pub, _ := key("server's public key", cfg.PublicKey)
	var uapi strings.Builder
	fmt.Fprintf(&uapi, "private_key=%s\npublic_key=%s\n", priv, pub)
	if cfg.PresharedKey != "" {
		psk, _ := key("preshared key", cfg.PresharedKey)
		fmt.Fprintf(&uapi, "preshared_key=%s\n", psk)
	}
	fmt.Fprintf(&uapi, "endpoint=%s\npersistent_keepalive_interval=25\nallowed_ip=0.0.0.0/0\nallowed_ip=::/0\n", netip.AddrPortFrom(ep, uint16(p)))
	if err := dev.IpcSet(uapi.String()); err != nil {
		dev.Close()
		return nil, fmt.Errorf("couldn't set up the VPN: %w", err)
	}
	if err := dev.Up(); err != nil {
		dev.Close()
		return nil, fmt.Errorf("couldn't start the VPN: %w", err)
	}
	return &Tunnel{cfg: cfg, dev: dev, net: tnet}, nil
}

// Config is what the tunnel was started with.
func (t *Tunnel) Config() Config { return t.cfg }

// Address is this side's first address inside the VPN.
func (t *Tunnel) Address() netip.Addr { return t.cfg.Addresses[0] }

// Handshake is when the server last answered, or zero if it never has.
// With traffic flowing (and a keepalive every 25 s), it answers at least
// every two minutes.
func (t *Tunnel) Handshake() time.Time {
	s, err := t.dev.IpcGet()
	if err != nil {
		return time.Time{}
	}
	var sec, nsec int64
	for _, line := range strings.Split(s, "\n") {
		k, v, _ := strings.Cut(line, "=")
		switch k {
		case "last_handshake_time_sec":
			sec, _ = strconv.ParseInt(v, 10, 64)
		case "last_handshake_time_nsec":
			nsec, _ = strconv.ParseInt(v, 10, 64)
		}
	}
	if sec == 0 {
		return time.Time{}
	}
	return time.Unix(sec, nsec)
}

// DialContext connects through the VPN; names are looked up with the VPN's
// name servers.
func (t *Tunnel) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	return t.net.DialContext(ctx, network, addr)
}

// ListenTCP takes connections that come in through the VPN on port.
func (t *Tunnel) ListenTCP(port int) (net.Listener, error) {
	return t.net.ListenTCP(&net.TCPAddr{Port: port})
}

// ListenUDP sends and takes packets through the VPN, from port (0: any).
func (t *Tunnel) ListenUDP(port int) (net.PacketConn, error) {
	return t.net.ListenUDP(&net.UDPAddr{Port: port})
}

// LookupIP looks a name up with the VPN's name servers.
func (t *Tunnel) LookupIP(host string) ([]net.IP, error) {
	if ip, err := netip.ParseAddr(host); err == nil {
		return []net.IP{ip.AsSlice()}, nil
	}
	s, err := t.net.LookupHost(host)
	if err != nil {
		return nil, err
	}
	var out []net.IP
	for _, a := range s {
		if ip := net.ParseIP(a); ip != nil {
			out = append(out, ip)
		}
	}
	return out, nil
}

// Close disconnects.
func (t *Tunnel) Close() {
	t.once.Do(t.dev.Close)
}
