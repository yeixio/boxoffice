package downloader

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/yeixio/boxoffice/internal/store"
	"github.com/yeixio/boxoffice/internal/torrent"
)

// Torrent settings keys.
const (
	SettingTorrents         = "torrents_enabled"
	SettingTorrentPort      = "torrents_port"
	SettingTorrentRatio     = "torrents_seed_ratio" // a number like 1.5; unset is DefaultSeedRatio
	SettingTorrentSeedHours = "torrents_seed_hours" // unset is DefaultSeedHours
	SettingTorrentUpload    = "torrents_upload_kb"  // KB/s; 0 or none is no limit
	SettingTorrentActive    = "torrents_active"     // how many download at once
	SettingTorrentSeeders   = "torrents_min_seeders"
	// SettingTorrentEither takes a torrent over a Usenet release of the
	// same quality; unset, Usenet goes first.
	SettingTorrentEither = "torrents_no_preference"
	// SettingTorrentNoVPN lets torrents run with no VPN; unset, they wait
	// for one.
	SettingTorrentNoVPN = "torrents_vpn_off"
	// SettingTorrentVPNNetwork names the VPN's network (tun0, wg0); unset,
	// any VPN's network will do.
	SettingTorrentVPNNetwork = "torrents_vpn_interface"
	// SettingTorrentVPNKind says which VPN torrents keep to: "nord" or
	// "wireguard", one Box Office connects to itself; unset, one already
	// running on this computer.
	SettingTorrentVPNKind = "torrents_vpn_kind"
	// SettingTorrentNordToken is a NordVPN access token (secret, never
	// sent back to the browser); SettingTorrentNordCountry a NordVPN
	// country's number, unset for the nearest.
	SettingTorrentNordToken   = "torrents_vpn_nord_token"
	SettingTorrentNordCountry = "torrents_vpn_nord_country"
	// SettingTorrentWireGuard is a VPN service's WireGuard config file
	// (secret, never sent back).
	SettingTorrentWireGuard = "torrents_vpn_wireguard"
)

// VPN kinds.
const (
	VPNSystem    = ""
	VPNNord      = "nord"
	VPNWireGuard = "wireguard"
)

// Defaults until someone says otherwise.
const (
	DefaultSeedRatio  = 1.0
	DefaultSeedHours  = 24
	DefaultTorrents   = 3
	DefaultMinSeeders = 1
	maxTorrentsAtOnce = 20
	maxSeedRatio      = 100
	maxSeedHours      = 24 * 365
	maxMinSeeders     = 1000
	maxUploadKB       = 10_000_000
)

// TorrentSettings say what Box Office does with torrents.
type TorrentSettings struct {
	// Enabled lets searches take torrents from Torznab indexers, and Box
	// Office download and seed them. Off until someone turns it on.
	Enabled bool `json:"enabled"`
	// Port is where other peers reach Box Office, TCP and UDP. Changing
	// it takes effect when Box Office restarts.
	Port int `json:"port"`
	// SeedRatio and SeedHours say how long a finished torrent is shared:
	// until it has sent SeedRatio times its size, or seeded SeedHours,
	// whichever comes first; never less than its indexer asks. Both 0
	// stops at once (unless the indexer asks for more).
	SeedRatio float64 `json:"seedRatio"`
	SeedHours int     `json:"seedHours"`
	// UploadLimit caps sending, KB/s; 0 for none. Fetching follows the
	// downloads' speed limit and schedule.
	UploadLimit int64 `json:"uploadLimit"`
	// Active is how many torrents download at once (Usenet goes on beside
	// them, one at a time as ever).
	Active int `json:"active"`
	// MinSeeders turns down releases with fewer people sharing them.
	MinSeeders int `json:"minSeeders"`
	// PreferUsenet ranks a Usenet release above a torrent of the same
	// quality and preferences.
	PreferUsenet bool `json:"preferUsenet"`
	// VPN keeps torrents to a VPN: with none connected, or the internet
	// reached without it, they wait, seeding too, and every connection is
	// tied to the VPN's address. On unless someone turns it off.
	VPN bool `json:"vpn"`
	// VPNNetwork is the VPN's network, such as wg0; "" finds it.
	VPNNetwork string `json:"vpnNetwork"`
	// VPNKind is which VPN (VPNNord, VPNWireGuard, or VPNSystem: one
	// already on this computer). Set only through SaveTorrentVPN.
	VPNKind string `json:"vpnKind"`
	// NordCountry is the NordVPN country to connect in; 0 for the nearest.
	NordCountry int `json:"nordCountry"`
	// HasNordToken and HasWireGuard say whether those secrets are saved;
	// the secrets themselves never leave Box Office.
	HasNordToken bool   `json:"hasNordToken"`
	HasWireGuard bool   `json:"hasWireGuard"`
	NordToken    string `json:"-"`
	WireGuard    string `json:"-"`
}

// TorrentVPNSetup is the VPN Box Office connects to itself. An empty
// secret keeps the one saved.
type TorrentVPNSetup struct {
	Kind        string `json:"kind"`
	NordToken   string `json:"nordToken"`
	NordCountry int    `json:"nordCountry"`
	WireGuard   string `json:"wireGuard"`
}

// SaveTorrentVPN saves which VPN torrents keep to, and its details.
func SaveTorrentVPN(ctx context.Context, st *store.Store, v TorrentVPNSetup) error {
	vals := map[string]string{SettingTorrentVPNKind: v.Kind, SettingTorrentNordCountry: ""}
	if v.NordCountry > 0 {
		vals[SettingTorrentNordCountry] = strconv.Itoa(v.NordCountry)
	}
	if t := strings.TrimSpace(v.NordToken); t != "" {
		vals[SettingTorrentNordToken] = t
	}
	if w := strings.TrimSpace(v.WireGuard); w != "" {
		vals[SettingTorrentWireGuard] = w
	}
	for k, val := range vals {
		if err := st.SetSetting(ctx, k, val); err != nil {
			return err
		}
	}
	return nil
}

// CleanNetwork is a network name trimmed, or "" when it isn't one Linux
// allows.
func CleanNetwork(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 15 || strings.ContainsFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_')
	}) {
		return ""
	}
	return s
}

// SeedGoal is how long a torrent seeds: ratio, or time, whichever is met
// first, each no less than what the indexer asks (minRatio, minSeed).
func (s TorrentSettings) SeedGoal(minRatio float64, minSeed time.Duration) (float64, time.Duration) {
	return max(s.SeedRatio, minRatio), max(time.Duration(s.SeedHours)*time.Hour, minSeed)
}

// LoadTorrentSettings reads the torrent settings.
func LoadTorrentSettings(ctx context.Context, st *store.Store) (TorrentSettings, error) {
	s := TorrentSettings{Port: torrent.DefaultPort, SeedRatio: DefaultSeedRatio, SeedHours: DefaultSeedHours,
		Active: DefaultTorrents, MinSeeders: DefaultMinSeeders, PreferUsenet: true}
	vals := map[string]string{}
	for _, k := range []string{SettingTorrents, SettingTorrentPort, SettingTorrentRatio, SettingTorrentSeedHours, SettingTorrentUpload,
		SettingTorrentActive, SettingTorrentSeeders, SettingTorrentEither, SettingTorrentNoVPN, SettingTorrentVPNNetwork,
		SettingTorrentVPNKind, SettingTorrentNordToken, SettingTorrentNordCountry, SettingTorrentWireGuard} {
		v, err := st.Setting(ctx, k)
		if err != nil {
			return s, err
		}
		vals[k] = v
	}
	s.Enabled = vals[SettingTorrents] == "1"
	s.PreferUsenet = vals[SettingTorrentEither] != "1"
	s.VPN = vals[SettingTorrentNoVPN] != "1"
	s.VPNNetwork = CleanNetwork(vals[SettingTorrentVPNNetwork])
	switch k := vals[SettingTorrentVPNKind]; k {
	case VPNNord, VPNWireGuard:
		s.VPNKind = k
	}
	s.NordToken, s.WireGuard = vals[SettingTorrentNordToken], vals[SettingTorrentWireGuard]
	s.HasNordToken, s.HasWireGuard = s.NordToken != "", s.WireGuard != ""
	if n, err := strconv.Atoi(vals[SettingTorrentNordCountry]); err == nil && n > 0 {
		s.NordCountry = n
	}
	if n, err := strconv.Atoi(vals[SettingTorrentPort]); err == nil && n > 0 && n < 65536 {
		s.Port = n
	}
	if f, err := strconv.ParseFloat(vals[SettingTorrentRatio], 64); err == nil && f >= 0 {
		s.SeedRatio = min(f, maxSeedRatio)
	}
	if n, err := strconv.Atoi(vals[SettingTorrentSeedHours]); err == nil && n >= 0 {
		s.SeedHours = min(n, maxSeedHours)
	}
	if n, err := strconv.ParseInt(vals[SettingTorrentUpload], 10, 64); err == nil && n > 0 {
		s.UploadLimit = min(n, maxUploadKB)
	}
	if n, err := strconv.Atoi(vals[SettingTorrentActive]); err == nil && n > 0 {
		s.Active = min(n, maxTorrentsAtOnce)
	}
	if n, err := strconv.Atoi(vals[SettingTorrentSeeders]); err == nil && n >= 0 {
		s.MinSeeders = min(n, maxMinSeeders)
	}
	return s, nil
}

// SaveTorrentSettings writes the torrent settings, keeping each in range.
func SaveTorrentSettings(ctx context.Context, st *store.Store, s TorrentSettings) error {
	flag := func(b bool) string {
		if b {
			return "1"
		}
		return ""
	}
	port := s.Port
	if port <= 0 || port >= 65536 {
		port = torrent.DefaultPort
	}
	upload := ""
	if s.UploadLimit > 0 {
		upload = strconv.FormatInt(min(s.UploadLimit, maxUploadKB), 10)
	}
	for k, v := range map[string]string{
		SettingTorrents:          flag(s.Enabled),
		SettingTorrentPort:       strconv.Itoa(port),
		SettingTorrentRatio:      strconv.FormatFloat(min(max(s.SeedRatio, 0), maxSeedRatio), 'f', -1, 64),
		SettingTorrentSeedHours:  strconv.Itoa(min(max(s.SeedHours, 0), maxSeedHours)),
		SettingTorrentUpload:     upload,
		SettingTorrentActive:     strconv.Itoa(min(max(s.Active, 1), maxTorrentsAtOnce)),
		SettingTorrentSeeders:    strconv.Itoa(min(max(s.MinSeeders, 0), maxMinSeeders)),
		SettingTorrentEither:     flag(!s.PreferUsenet),
		SettingTorrentNoVPN:      flag(!s.VPN),
		SettingTorrentVPNNetwork: CleanNetwork(s.VPNNetwork),
	} {
		if err := st.SetSetting(ctx, k, v); err != nil {
			return err
		}
	}
	return nil
}
