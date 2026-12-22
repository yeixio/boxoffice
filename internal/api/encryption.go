package api

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/yeixio/boxoffice/internal/tlscheck"
)

// Post-quantum encryption check (Settings → System → Post-quantum
// encryption). Box Office offers a post-quantum key exchange on every TLS
// connection it makes (internal/tlscheck), so whether one is post-quantum
// is up to the other side. This connects, the way Box Office's own
// clients do, to the HTTPS address the page came through (which a reverse
// proxy or ingress serves), to each news server and to each indexer, and
// says what each agreed on. Only the handshake happens: nothing is sent or
// read after it, and nobody signs in.

// encryptionCheck is one place that was checked.
type encryptionCheck struct {
	// Kind is current (the HTTPS address this page was opened through),
	// newsServer or indexer.
	Kind string `json:"kind"`
	Name string `json:"name,omitempty"`
	URL  string `json:"url,omitempty"`
	// Plain is a news server or indexer reached without any encryption.
	Plain       bool   `json:"plain,omitempty"`
	PostQuantum bool   `json:"postQuantum"`
	KeyExchange string `json:"keyExchange,omitempty"`
	// Problem is why Box Office couldn't connect to check.
	Problem string `json:"problem,omitempty"`
}

type encryptionView struct {
	// State is on (everything checked is post-quantum), partly, off,
	// unknown (nothing could be checked) or none (nothing to check).
	State  string            `json:"state"`
	Checks []encryptionCheck `json:"checks"`
}

// tlsProbe connects to addr (host:port) and returns the finished handshake.
type tlsProbe func(ctx context.Context, addr, serverName string) (tls.ConnectionState, error)

// probeCache keeps recent results, so opening Settings again doesn't
// connect out each time.
type probeCache struct {
	mu   sync.Mutex
	when map[string]time.Time
	got  map[string]encryptionCheck
}

const probeCacheFor = 2 * time.Minute

func (s *Server) encryption(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var checks []encryptionCheck
	// targets[i] is where checks[i] handshakes, if anywhere; they're all
	// checked at once, so one slow server doesn't hold up the rest.
	type target struct{ addr, name string }
	var targets []target
	add := func(c encryptionCheck, addr, name string) {
		checks = append(checks, c)
		targets = append(targets, target{addr, name})
	}

	// The page itself, when it came over HTTPS: straight to Box Office, or
	// through a reverse proxy that says so.
	if host, ok := pageHTTPSHost(r); ok {
		u := "https://" + host
		if addr, name, ok := httpsAddr(u); ok {
			add(encryptionCheck{Kind: "current", URL: u}, addr, name)
		}
	}

	servers, err := s.Store.UsenetServers(ctx)
	if err != nil {
		return err
	}
	for _, sv := range servers {
		if !sv.Enabled {
			continue
		}
		c := encryptionCheck{Kind: "newsServer", Name: sv.Name, URL: net.JoinHostPort(sv.Host, strconv.Itoa(sv.Port))}
		if !sv.UseTLS {
			c.Plain = true
			add(c, "", "")
			continue
		}
		add(c, c.URL, sv.Host)
	}

	indexers, err := s.Store.Indexers(ctx)
	if err != nil {
		return err
	}
	for _, ix := range indexers {
		if !ix.EnableRSS && !ix.EnableSearch {
			continue
		}
		u, err := url.Parse(ix.URL)
		if err != nil || u.Hostname() == "" {
			continue
		}
		c := encryptionCheck{Kind: "indexer", Name: ix.Name, URL: u.Scheme + "://" + u.Host}
		addr, name, ok := httpsAddr(ix.URL)
		c.Plain = !ok
		add(c, addr, name)
	}

	var wg sync.WaitGroup
	for i, t := range targets {
		if t.addr != "" {
			wg.Go(func() { s.probeInto(ctx, &checks[i], t.addr, t.name) })
		}
	}
	wg.Wait()

	return writeJSON(w, http.StatusOK, encryptionState(checks))
}

// encryptionState sums the checks up.
func encryptionState(checks []encryptionCheck) encryptionView {
	v := encryptionView{State: "none", Checks: checks}
	if checks == nil {
		v.Checks = []encryptionCheck{}
		return v
	}
	var pq, classic int
	for _, c := range checks {
		switch {
		case c.Plain:
			classic++
		case c.KeyExchange == "":
		case c.PostQuantum:
			pq++
		default:
			classic++
		}
	}
	switch {
	case pq > 0 && classic == 0:
		v.State = "on"
	case pq > 0:
		v.State = "partly"
	case classic > 0:
		v.State = "off"
	default:
		v.State = "unknown"
	}
	return v
}

// pageHTTPSHost is the host the page was opened at, when that was HTTPS.
func pageHTTPSHost(r *http.Request) (string, bool) {
	host := r.Host
	if r.TLS == nil {
		if !strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
			return "", false
		}
		if h := r.Header.Get("X-Forwarded-Host"); h != "" {
			host = h
		}
	}
	host = strings.TrimSpace(strings.Split(host, ",")[0])
	return host, host != ""
}

// httpsAddr gives the host:port and server name to check for an https://
// address.
func httpsAddr(raw string) (addr, name string, ok bool) {
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Hostname() == "" {
		return "", "", false
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	return net.JoinHostPort(u.Hostname(), port), u.Hostname(), true
}

// probeInto handshakes with addr, or takes a result from the last two
// minutes, and fills in c.
func (s *Server) probeInto(ctx context.Context, c *encryptionCheck, addr, name string) {
	pc := &s.probes
	pc.mu.Lock()
	if t, ok := pc.when[addr]; ok && time.Since(t) < probeCacheFor {
		got := pc.got[addr]
		pc.mu.Unlock()
		c.PostQuantum, c.KeyExchange, c.Problem = got.PostQuantum, got.KeyExchange, got.Problem
		return
	}
	pc.mu.Unlock()

	probe := s.TLSProbe
	if probe == nil {
		probe = tlscheck.Probe
	}
	cs, err := probe(ctx, addr, name)
	if err != nil {
		c.Problem = err.Error()
	} else {
		c.PostQuantum, c.KeyExchange = tlscheck.PostQuantum(cs.CurveID), tlscheck.Name(cs)
	}

	pc.mu.Lock()
	if pc.when == nil {
		pc.when, pc.got = map[string]time.Time{}, map[string]encryptionCheck{}
	}
	pc.when[addr], pc.got[addr] = time.Now(), *c
	pc.mu.Unlock()
}
