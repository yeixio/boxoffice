package nntp

import (
	"context"
	"crypto/tls"
	"net"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/yeixio/boxoffice/internal/tlscheck"
)

// A news server with TLS gets offered the post-quantum key exchange, and
// one that has it agrees on it. Downloads are what someone recording
// Usenet traffic would be after.
func TestTLSIsPostQuantum(t *testing.T) {
	// httptest's certificate, on a plain TLS listener that greets like a
	// news server.
	cert := httptest.NewTLSServer(nil)
	defer cert.Close()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: cert.TLS.Certificates})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Write([]byte("200 hello\r\n"))
			go func() { b := make([]byte, 1); c.Read(b); c.Close() }()
		}
	}()
	host, port, _ := net.SplitHostPort(ln.Addr().String())
	p, _ := strconv.Atoi(port)
	c, err := Dial(context.Background(), Server{Host: host, Port: p, TLS: true, InsecureSkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	cs, ok := c.KeyExchange()
	if !ok || !tlscheck.PostQuantum(cs.CurveID) {
		t.Fatalf("agreed on %s (TLS %v)", tlscheck.Name(cs), ok)
	}
}
