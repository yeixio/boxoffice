// Package tlscheck says whether TLS connections are post-quantum.
//
// Box Office's own TLS clients (news servers, indexers, TMDB, OMDb, mail,
// Matinee, single sign-on) offer a hybrid of X25519 and ML-KEM
// (X25519MLKEM768) on every connection, because Go's crypto/tls does that
// by default and nothing here sets CurvePreferences. Whether a connection
// ends up post-quantum is then up to the other side. The tests make sure
// nobody turns the default off by accident.
//
// Recorded traffic is what a future quantum computer threatens, and only
// the key exchange protects it. Certificates are still signed the classic
// way, since public certificate authorities don't issue post-quantum ones
// yet; a signature only has to hold while the connection is being made.
package tlscheck

import (
	"context"
	"crypto/tls"
	"net"
	"time"
)

// PostQuantum says whether a TLS key exchange resists a quantum computer.
func PostQuantum(id tls.CurveID) bool {
	switch id {
	case tls.X25519MLKEM768, tls.SecP256r1MLKEM768, tls.SecP384r1MLKEM1024:
		return true
	}
	return false
}

// Name is the key exchange a finished handshake agreed on, as people
// would look it up: X25519MLKEM768, X25519, CurveP256, or RSA for TLS 1.2
// with RSA key exchange.
func Name(cs tls.ConnectionState) string {
	if cs.CurveID == 0 {
		return "RSA"
	}
	return cs.CurveID.String()
}

// Probe connects to addr (host:port) the way Box Office's own clients and
// current browsers do, finishes the handshake and hangs up. Nothing is
// sent or read after the handshake, so the certificate isn't checked:
// only the key exchange matters here.
func Probe(ctx context.Context, addr, serverName string) (tls.ConnectionState, error) {
	d := tls.Dialer{
		NetDialer: &net.Dialer{Timeout: 5 * time.Second},
		// Go's default key exchanges, as Box Office's clients offer them.
		Config: &tls.Config{ServerName: serverName, InsecureSkipVerify: true},
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return tls.ConnectionState{}, err
	}
	defer c.Close()
	return c.(*tls.Conn).ConnectionState(), nil
}
