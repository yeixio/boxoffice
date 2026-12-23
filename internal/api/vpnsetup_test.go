package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yeixio/boxoffice/internal/downloader"
	"github.com/yeixio/boxoffice/internal/vpn"
)

func TestSetUpVPN(t *testing.T) {
	nord := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/users/services/credentials":
			if _, p, _ := r.BasicAuth(); p != "good-token" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			io.WriteString(w, `{"nordlynx_private_key":"k"}`)
		case "/v1/servers/countries":
			io.WriteString(w, `[{"id":228,"name":"United States","code":"US"}]`)
		}
	}))
	defer nord.Close()
	old := vpn.NordAPI
	vpn.NordAPI = nord.URL
	t.Cleanup(func() { vpn.NordAPI = old })

	s, hs, _ := monitorServer(t)
	s.Downloads = &downloader.Engine{Store: s.Store, Dir: t.TempDir(), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	put := func(body string) (int, string) {
		t.Helper()
		var out map[string]any
		code := call(t, hs, "PUT", "/api/v1/downloads/torrents/vpn", body, &out)
		b, _ := json.Marshal(out)
		return code, string(b)
	}
	if code, _ := put(`{"kind":"nord","nordToken":"bad"}`); code != 400 {
		t.Fatalf("a bad token: %d", code)
	}
	if code, _ := put(`{"kind":"nord"}`); code != 400 {
		t.Fatalf("no token: %d", code)
	}
	code, body := put(`{"kind":"nord","nordToken":"good-token","nordCountry":228}`)
	if code != 200 || strings.Contains(body, "good-token") || !strings.Contains(body, `"hasNordToken":true`) || !strings.Contains(body, `"nordCountry":228`) {
		t.Fatalf("%d %s", code, body)
	}
	// Saved again with no token, the saved one stays.
	if code, body := put(`{"kind":"nord","nordCountry":0}`); code != 200 || !strings.Contains(body, `"hasNordToken":true`) {
		t.Fatalf("%d %s", code, body)
	}
	if code, _ := put(`{"kind":"wireguard","wireGuard":"not a config"}`); code != 400 {
		t.Fatalf("a bad file: %d", code)
	}
	if code, _ := put(`{"kind":"tor"}`); code != 400 {
		t.Fatalf("an unknown kind: %d", code)
	}
	var cs []vpn.Country
	if code := call(t, hs, "GET", "/api/v1/downloads/torrents/vpn/nord-countries", "", &cs); code != 200 || len(cs) != 1 || cs[0].ID != 228 {
		t.Fatalf("%d %+v", code, cs)
	}
}
