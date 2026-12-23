package vpn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// NordAPI is NordVPN's own API, as its apps use it. Swapped in tests.
var NordAPI = "https://api.nordvpn.com"

// NordVPN's WireGuard (NordLynx) servers give every user the same address
// inside, and these name servers.
var (
	nordAddress = netip.MustParseAddr("10.5.0.2")
	nordDNS     = []netip.Addr{netip.MustParseAddr("103.86.96.100"), netip.MustParseAddr("103.86.99.100")}
)

// Country is one of NordVPN's countries.
type Country struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
	Code string `json:"code"`
}

var nordClient = &http.Client{Timeout: 20 * time.Second}

func nordGet(ctx context.Context, path, token string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, NordAPI+path, nil)
	if err != nil {
		return err
	}
	if token != "" {
		req.SetBasicAuth("token", token)
	}
	req.Header.Set("Accept", "application/json")
	res, err := nordClient.Do(req)
	if err != nil {
		return fmt.Errorf("couldn't reach NordVPN: %w", err)
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden:
		return ErrNordToken
	case res.StatusCode != http.StatusOK:
		return fmt.Errorf("NordVPN answered %s", res.Status)
	}
	return json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(out)
}

// NordCountries lists the countries NordVPN has servers in.
func NordCountries(ctx context.Context) ([]Country, error) {
	var out []Country
	if err := nordGet(ctx, "/v1/servers/countries", "", &out); err != nil {
		return nil, err
	}
	return out, nil
}

// NordKey fetches the account's WireGuard (NordLynx) private key with an
// access token from Nord Account.
func NordKey(ctx context.Context, token string) (string, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return "", errors.New("paste an access token from Nord Account first")
	}
	var creds struct {
		Key string `json:"nordlynx_private_key"`
	}
	if err := nordGet(ctx, "/v1/users/services/credentials", token, &creds); err != nil {
		return "", err
	}
	if creds.Key == "" {
		return "", errors.New("NordVPN gave no WireGuard key for this account; is its subscription active?")
	}
	return strings.ReplaceAll(creds.Key, `\/`, "/"), nil
}

// ErrNordToken is NordVPN turning down an access token.
var ErrNordToken = errors.New("NordVPN didn't take the access token: make a new one in Nord Account and paste it again")

// NordConfig picks NordVPN's recommended WireGuard server, in the country
// with the given id (0: any), for the account's private key.
func NordConfig(ctx context.Context, privateKey string, country int) (Config, error) {
	q := url.Values{}
	q.Set("filters[servers_technologies][identifier]", "wireguard_udp")
	q.Set("limit", "1")
	if country > 0 {
		q.Set("filters[country_id]", strconv.Itoa(country))
	}
	var servers []struct {
		Name         string `json:"name"`
		Hostname     string `json:"hostname"`
		Station      string `json:"station"`
		Technologies []struct {
			Identifier string `json:"identifier"`
			Metadata   []struct {
				Name  string `json:"name"`
				Value string `json:"value"`
			} `json:"metadata"`
		} `json:"technologies"`
	}
	if err := nordGet(ctx, "/v1/servers/recommendations?"+q.Encode(), "", &servers); err != nil {
		return Config{}, err
	}
	for _, s := range servers {
		for _, t := range s.Technologies {
			if t.Identifier != "wireguard_udp" {
				continue
			}
			for _, m := range t.Metadata {
				if m.Name != "public_key" || m.Value == "" {
					continue
				}
				host := s.Station
				if host == "" {
					host = s.Hostname
				}
				name := "NordVPN " + strings.TrimSuffix(s.Hostname, ".nordvpn.com")
				return Config{Name: name, PrivateKey: privateKey, PublicKey: m.Value, Endpoint: host + ":51820",
					Addresses: []netip.Addr{nordAddress}, DNS: nordDNS}, nil
			}
		}
	}
	return Config{}, errors.New("NordVPN recommended no WireGuard server there; try another country")
}
