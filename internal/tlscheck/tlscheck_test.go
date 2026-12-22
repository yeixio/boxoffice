package tlscheck

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// A Go TLS server with default settings, like Box Office's own clients
// meet at most HTTPS services, agrees on the post-quantum hybrid with
// Probe, and Probe still connects to a server that only knows the classic
// key exchanges.
func TestProbe(t *testing.T) {
	for _, tc := range []struct {
		name   string
		curves []tls.CurveID
		maxVer uint16
		want   tls.CurveID // 0 is any classic one
		pq     bool
	}{
		{"default", nil, 0, tls.X25519MLKEM768, true},
		{"classic only", []tls.CurveID{tls.X25519, tls.CurveP256}, 0, tls.X25519, false},
		{"TLS 1.2", nil, tls.VersionTLS12, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hs := httptest.NewUnstartedServer(http.NotFoundHandler())
			hs.TLS = &tls.Config{CurvePreferences: tc.curves, MaxVersion: tc.maxVer}
			hs.StartTLS()
			defer hs.Close()
			cs, err := Probe(context.Background(), hs.Listener.Addr().String(), "example.com")
			if err != nil {
				t.Fatal(err)
			}
			if (tc.want != 0 && cs.CurveID != tc.want) || cs.CurveID == 0 || PostQuantum(cs.CurveID) != tc.pq {
				t.Fatalf("agreed on %s, post-quantum %v", Name(cs), PostQuantum(cs.CurveID))
			}
		})
	}
	if Name(tls.ConnectionState{}) != "RSA" {
		t.Fatal("no curve is RSA key exchange")
	}
}

// Nothing in Box Office sets CurvePreferences: a list there would drop the
// post-quantum key exchange Go offers by default, or leave it behind when
// Go adds a better one. Tests may set it, to stand in for other servers.
func TestNoCurvePreferences(t *testing.T) {
	root := filepath.Join("..", "..")
	set := regexp.MustCompile(`\bCurvePreferences\s*(:|=)`)
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "node_modules", ".git", "web", "vendor":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if set.Match(b) {
			t.Errorf("%s sets CurvePreferences, which turns off post-quantum key exchange", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
