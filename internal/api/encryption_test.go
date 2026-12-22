package api

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"sync"
	"testing"

	"github.com/yeixio/boxoffice/internal/store"
)

// The check handshakes with the address the page came through, each
// enabled news server with TLS and each indexer, says which were
// post-quantum, and marks those reached without encryption.
func TestEncryptionCheck(t *testing.T) {
	s, hs, _ := monitorServer(t)
	ctx := context.Background()
	var mu sync.Mutex
	got := map[string]string{}
	s.TLSProbe = func(_ context.Context, addr, name string) (tls.ConnectionState, error) {
		mu.Lock()
		got[addr] = name
		mu.Unlock()
		if name == "news.example.com" {
			return tls.ConnectionState{CurveID: tls.X25519}, nil
		}
		return tls.ConnectionState{CurveID: tls.X25519MLKEM768}, nil
	}

	var v encryptionView
	if code := call(t, hs, "GET", "/api/v1/encryption", "", &v); code != 200 || v.State != "none" || len(v.Checks) != 0 {
		t.Fatalf("nothing set up: %d %+v", code, v)
	}

	s.Store.UpsertUsenetServer(ctx, store.UsenetServer{Name: "Main", Host: "news.example.com", Port: 563, UseTLS: true, Enabled: true, Connections: 1})
	s.Store.UpsertIndexer(ctx, store.Indexer{Name: "Idx", Protocol: "usenet", Kind: "newznab", URL: "https://idx.example.com/", EnableSearch: true})
	req, _ := http.NewRequest("GET", hs.URL+"/api/v1/encryption", nil)
	req.Header.Set("X-Api-Key", "key")
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "boxoffice.example.com")
	if code := do(t, req, &v); code != 200 || v.State != "partly" || len(v.Checks) != 3 {
		t.Fatalf("partly: %d %+v", code, v)
	}
	byKind := map[string]encryptionCheck{}
	for _, c := range v.Checks {
		byKind[c.Kind] = c
	}
	if c := byKind["current"]; !c.PostQuantum || c.KeyExchange != "X25519MLKEM768" || c.URL != "https://boxoffice.example.com" {
		t.Fatalf("page: %+v", c)
	}
	if c := byKind["newsServer"]; c.PostQuantum || c.KeyExchange != "X25519" || c.Name != "Main" {
		t.Fatalf("news server: %+v", c)
	}
	if c := byKind["indexer"]; !c.PostQuantum || c.URL != "https://idx.example.com" {
		t.Fatalf("indexer: %+v", c)
	}
	if got["boxoffice.example.com:443"] != "boxoffice.example.com" || got["news.example.com:563"] != "news.example.com" || got["idx.example.com:443"] != "idx.example.com" {
		t.Fatalf("handshakes: %v", got)
	}

	// A news server without TLS isn't encrypted at all.
	s.Store.UpsertUsenetServer(ctx, store.UsenetServer{Name: "Plain", Host: "plain.example.com", Port: 119, Enabled: true, Connections: 1})
	v = encryptionView{}
	if code := call(t, hs, "GET", "/api/v1/encryption", "", &v); code != 200 {
		t.Fatal(code)
	}
	var plain bool
	for _, c := range v.Checks {
		plain = plain || (c.Name == "Plain" && c.Plain && c.KeyExchange == "")
	}
	if !plain {
		t.Fatalf("plain news server: %+v", v.Checks)
	}
	if encryptionState([]encryptionCheck{{Plain: true}}).State != "off" || encryptionState([]encryptionCheck{{Problem: "refused"}}).State != "unknown" {
		t.Fatal("states")
	}
}

func do(t *testing.T, req *http.Request, out any) int {
	t.Helper()
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	json.NewDecoder(res.Body).Decode(out)
	return res.StatusCode
}
