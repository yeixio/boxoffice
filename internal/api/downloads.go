package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/yeixio/boxoffice/internal/downloader"
	"github.com/yeixio/boxoffice/internal/search"
	"github.com/yeixio/boxoffice/internal/store"
	"github.com/yeixio/boxoffice/internal/torrent"
	"github.com/yeixio/boxoffice/internal/vpn"
)

// ---- downloads ----

func (s *Server) downloadRoutes() []route {
	act := func(fn func(*http.Request, int64) error) func(http.ResponseWriter, *http.Request) error {
		return func(w http.ResponseWriter, r *http.Request) error {
			id, err := pathID(r, "id")
			if err != nil {
				return err
			}
			if err := fn(r, id); err != nil {
				return err
			}
			w.WriteHeader(http.StatusNoContent)
			return nil
		}
	}
	return []route{
		{"GET /api/v1/downloads", true, s.downloads},
		{"POST /api/v1/downloads", true, s.addNZB},
		{"POST /api/v1/downloads/nzb/check", true, s.checkNZB},
		{"POST /api/v1/downloads/nzb/add", true, s.addCheckedNZB},
		{"PUT /api/v1/downloads/settings", true, s.saveDownloadSettings},
		{"PUT /api/v1/downloads/torrents", true, s.saveTorrentSettings},
		{"POST /api/v1/downloads/torrents/vpn", true, s.checkVPN},
		{"PUT /api/v1/downloads/torrents/vpn", true, s.setUpVPN},
		{"GET /api/v1/downloads/torrents/vpn/nord-countries", true, s.nordCountries},
		{"POST /api/v1/downloads/torrent", true, s.addTorrent},
		{"POST /api/v1/downloads/seeding/{id}/stop", true, act(func(r *http.Request, id int64) error { return badRequest(s.Downloads.StopSeeding(r.Context(), id)) })},
		{"PUT /api/v1/downloads/cap", true, s.saveDataCap},
		{"PUT /api/v1/downloads/schedule", true, s.saveSpeedSchedule},
		{"PUT /api/v1/downloads/priority", true, s.saveQueuePriority},
		{"PUT /api/v1/downloads/speed", true, s.setSpeedOverride},
		{"DELETE /api/v1/downloads/speed", true, s.clearSpeedOverride},
		{"DELETE /api/v1/downloads/history", true, func(w http.ResponseWriter, r *http.Request) error {
			if err := s.Downloads.ClearHistory(r.Context()); err != nil {
				return err
			}
			w.WriteHeader(http.StatusNoContent)
			return nil
		}},
		{"POST /api/v1/downloads/{id}/pause", true, act(func(r *http.Request, id int64) error { return badRequest(s.Downloads.Pause(r.Context(), id)) })},
		{"POST /api/v1/downloads/{id}/resume", true, act(func(r *http.Request, id int64) error { return s.Downloads.Resume(r.Context(), id) })},
		{"POST /api/v1/downloads/{id}/retry", true, act(func(r *http.Request, id int64) error { return badRequest(s.Downloads.Retry(r.Context(), id)) })},
		{"POST /api/v1/downloads/{id}/import", true, act(func(r *http.Request, id int64) error { return badRequest(s.Downloads.Import(r.Context(), id)) })},
		{"POST /api/v1/downloads/{id}/reprocess", true, act(func(r *http.Request, id int64) error { return badRequest(s.Downloads.Reprocess(r.Context(), id)) })},
		{"POST /api/v1/downloads/{id}/top", true, act(func(r *http.Request, id int64) error { return s.Downloads.MoveToTop(r.Context(), id) })},
		{"POST /api/v1/downloads/{id}/bottom", true, act(func(r *http.Request, id int64) error { return s.Downloads.MoveToBottom(r.Context(), id) })},
		{"POST /api/v1/downloads/{id}/unpin", true, act(func(r *http.Request, id int64) error { return s.Downloads.Unpin(r.Context(), id) })},
		{"POST /api/v1/downloads/bulk", true, s.bulkDownloads},
		{"DELETE /api/v1/downloads/{id}", true, act(func(r *http.Request, id int64) error {
			q := r.URL.Query()
			return badRequest(s.removeDownload(r.Context(), id, q.Get("deleteFiles") == "true", q.Get("block") == "true"))
		})},

		{"GET /api/v1/movies/{id}/releases", true, s.releases(func(r *http.Request, id int64) (search.Results, error) {
			return s.Search.Movie(search.Browsing(r.Context()), id)
		})},
		{"GET /api/v1/episodes/{id}/releases", true, s.releases(func(r *http.Request, id int64) (search.Results, error) {
			return s.Search.Episode(search.Browsing(r.Context()), id)
		})},
		{"GET /api/v1/series/{id}/seasons/{season}/releases", true, s.releases(func(r *http.Request, id int64) (search.Results, error) {
			n, err := strconv.Atoi(r.PathValue("season"))
			if err != nil || n < 0 {
				return search.Results{}, errorf(http.StatusBadRequest, "which season?")
			}
			return s.Search.SeasonReleases(search.Browsing(r.Context()), id, n)
		})},
		{"POST /api/v1/releases/{key}/grab", true, s.grabRelease},

		{"GET /api/v1/search/auto", true, s.autoSearch},
		{"PUT /api/v1/search/auto", true, s.saveAutoSearch},
		{"POST /api/v1/search/auto/run", true, s.runAutoSearch},
		{"POST /api/v1/search/rss/run", true, s.syncRSS},
	}
}

// badRequest turns a plain error (a download can't be paused now, say)
// into a 400 with its message; not found stays not found.
func badRequest(err error) error {
	if err == nil || errors.Is(err, store.ErrNotFound) {
		return err
	}
	return errorf(http.StatusBadRequest, err.Error())
}

// removeDownload takes a download off the list; with deleteFiles its
// folder goes too (never quarantined files, whatever was asked), and with
// block the release goes on the blocklist so it isn't grabbed again.
func (s *Server) removeDownload(ctx context.Context, id int64, deleteFiles, block bool) error {
	d, err := s.Store.Download(ctx, id)
	if err != nil {
		return err
	}
	if err := s.Downloads.Remove(ctx, id, deleteFiles && d.Quarantined == ""); err != nil {
		return err
	}
	if !block && !d.Finished() {
		// Taken off the queue without blocking it: whatever a better or
		// replacement copy was being looked for (one Matinee reported as
		// damaged, say) isn't wanted any more, so searches don't grab
		// another one. Blocking means the release was wrong, so the search
		// goes on.
		if err := s.stopWanting(context.WithoutCancel(ctx), d); err != nil {
			return fmt.Errorf("it was removed, but its title is still being looked for: %w", err)
		}
	}
	if block && d.Kind != "" {
		if err := s.Store.Block(context.WithoutCancel(ctx), store.Blocked{Kind: d.Kind, TitleID: d.TitleID, SourceTitle: d.Name, Quality: d.Quality,
			Protocol: cmp.Or(d.Protocol, "usenet"), Indexer: d.Indexer, Reason: "Removed from the downloads by hand", At: time.Now()}); err != nil {
			return fmt.Errorf("it was removed, but couldn't go on the blocklist: %w", err)
		}
	}
	return nil
}

// stopWanting forgets the better or replacement copy asked for the
// movie or episodes a download was for.
func (s *Server) stopWanting(ctx context.Context, d store.Download) error {
	switch d.Kind {
	case "movie":
		return s.Store.ClearWant(ctx, "movie", d.TitleID)
	case "series":
		for _, id := range d.EpisodeIDs {
			if err := s.Store.ClearWant(ctx, "episode", id); err != nil {
				return err
			}
		}
	}
	return nil
}

// bulkDownloads does one action to several downloads. Each is tried on
// its own, so one that can't (it finished meanwhile, say) doesn't stop the
// rest; the answer says which didn't and why.
func (s *Server) bulkDownloads(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Action      string  `json:"action"`
		IDs         []int64 `json:"ids"`
		DeleteFiles bool    `json:"deleteFiles"`
		Block       bool    `json:"block"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	ctx := r.Context()
	e := s.Downloads
	do := map[string]func(int64) error{
		"pause":     func(id int64) error { return e.Pause(ctx, id) },
		"resume":    func(id int64) error { return e.Resume(ctx, id) },
		"retry":     func(id int64) error { return e.Retry(ctx, id) },
		"import":    func(id int64) error { return e.Import(ctx, id) },
		"reprocess": func(id int64) error { return e.Reprocess(ctx, id) },
		"top":       func(id int64) error { return e.MoveToTop(ctx, id) },
		"bottom":    func(id int64) error { return e.MoveToBottom(ctx, id) },
		"unpin":     func(id int64) error { return e.Unpin(ctx, id) },
		"remove":    func(id int64) error { return s.removeDownload(ctx, id, in.DeleteFiles, in.Block) },
	}[in.Action]
	if do == nil {
		return errorf(http.StatusBadRequest, fmt.Sprintf("there's no %q for downloads", in.Action))
	}
	if len(in.IDs) == 0 || len(in.IDs) > 1000 {
		return errorf(http.StatusBadRequest, "pick between 1 and 1000 downloads")
	}
	ids := slices.Clone(in.IDs)
	// Moving each to the top in turn would turn them upside down, so the
	// last goes first; they end up at the top in the order given.
	if in.Action == "top" {
		slices.Reverse(ids)
	}
	type failure struct {
		ID    int64  `json:"id"`
		Error string `json:"error"`
	}
	failed := []failure{}
	for _, id := range ids {
		if err := do(id); err != nil {
			msg := err.Error()
			if errors.Is(err, store.ErrNotFound) {
				msg = "it's gone"
			}
			failed = append(failed, failure{id, msg})
		}
	}
	return writeJSON(w, http.StatusOK, map[string]any{"done": len(ids) - len(failed), "failed": failed})
}

func (s *Server) downloads(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	set, err := downloader.LoadSettings(ctx, s.Store)
	if err != nil {
		return err
	}
	queue, err := s.Store.DownloadQueue(ctx)
	if err != nil {
		return err
	}
	// The history comes a page at a time, sorted here, as it can grow long.
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("historyLimit"))
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	offset, _ := strconv.Atoi(q.Get("historyOffset"))
	// Failures for missing articles are hidden unless asked for, as NZBGet
	// does: there's nothing to do about them.
	page := store.HistoryPage{
		Sort: q.Get("historySort"), Asc: q.Get("historyDir") == "asc", Missing: q.Get("historyMissing") == "true",
		Query: q.Get("historyQuery"), Type: q.Get("historyType"), Offset: offset, Limit: limit,
	}
	if st := q.Get("historyState"); slices.Contains(store.HistoryStates, st) {
		page.State = st
	}
	history, historyTotal, historyHidden, err := s.Store.DownloadHistoryPage(ctx, page)
	if err != nil {
		return err
	}
	// How many of each type and state, for the history's filters.
	historyTypes, historyStates, err := s.Store.HistoryCounts(ctx, page)
	if err != nil {
		return err
	}

	// What can be done with each hangs on its files in the downloads
	// folder, which on a share that dropped could hang the page; the
	// folder's problem below says why when it doesn't answer.
	acts, _ := s.Downloads.HistoryActions(ctx, history)
	for i := range history {
		history[i].CanReprocess, history[i].CanImport, history[i].CanImportRest = acts[i].Reprocess, acts[i].Import, acts[i].ImportRest
	}
	live := s.Downloads.Live()
	for i, d := range queue {
		if p, ok := live.Progress[d.ID]; ok {
			queue[i].DoneBytes, queue[i].FailedBytes = p.DoneBytes, p.FailedBytes
			if p.Size > 0 {
				queue[i].Size = p.Size
			}
			if p.Stage != "" {
				queue[i].Message = p.Stage
			}
			queue[i].StepDone, queue[i].StepTotal = p.StepDone, p.StepTotal
		}
	}
	servers, err := s.Store.UsenetServers(ctx)
	if err != nil {
		return err
	}
	enabled := 0
	for _, u := range servers {
		if u.Enabled {
			enabled++
		}
	}
	folder := map[string]any{"path": s.Downloads.Dir, "freeSpace": int64(0)}
	if d, ok := s.diskSpace(s.Downloads.Dir); ok {
		folder["freeSpace"] = int64(d.Free)
	}
	if err := s.Downloads.FolderProblem(ctx); err != nil {
		folder["problem"] = err.Error()
	}
	dataCap, err := downloader.LoadCap(ctx, s.Store)
	if err != nil {
		return err
	}
	sched, err := downloader.LoadSchedule(r.Context(), s.Store)
	if err != nil {
		return err
	}
	speedNow, err := downloader.LoadSpeedNow(r.Context(), s.Store, set, time.Now())
	if err != nil {
		return err
	}
	priority, err := s.Store.QueuePriority(ctx)
	if err != nil {
		return err
	}
	torrents, err := downloader.LoadTorrentSettings(ctx, s.Store)
	if err != nil {
		return err
	}
	seeding, err := s.Downloads.Seeding(ctx)
	if err != nil {
		return err
	}
	torrentVPN, err := s.Downloads.VPNStatus(ctx)
	if err != nil {
		return err
	}
	out := map[string]any{
		"torrents": torrents, "seeding": seeding, "torrentPort": s.Downloads.TorrentPort(), "torrentVpn": torrentVPN,
		"schedule": sched, "speedNow": speedNow, "priority": priority,
		"settings": set, "queue": queue, "history": history, "speed": live.Speed, "servers": live.Servers,
		"newsServers": enabled, "folder": folder, "cap": dataCap, "historyTotal": historyTotal, "historyHidden": historyHidden,
		"historyTypes": historyTypes, "historyStates": historyStates,
	}
	if why := s.Downloads.Waiting(); why != "" {
		out["waiting"] = why
	}
	return writeJSON(w, http.StatusOK, out)
}

func (s *Server) saveDataCap(w http.ResponseWriter, r *http.Request) error {
	var in downloader.CapSettings
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if in.Enabled && in.GB < 1 {
		return errorf(http.StatusBadRequest, "enter your plan's monthly allowance in GB, like 3000 for 3 TB, or turn the cap off")
	}
	if in.UpgradesAt < 1 || in.UpgradesAt > 100 || in.MissingAt < 1 || in.MissingAt > 100 {
		return errorf(http.StatusBadRequest, "the pauses are a percent of the cap, from 1 to 100")
	}
	if in.UpgradesAt > in.MissingAt {
		return errorf(http.StatusBadRequest, "upgrades pause first, so their percent can't be above the one for missing titles")
	}
	if in.ResetDay < 1 || in.ResetDay > 28 {
		return errorf(http.StatusBadRequest, "pick the day of the month your plan's month starts, from 1 to 28")
	}
	if err := downloader.SaveCapSettings(r.Context(), s.Store, in); err != nil {
		return err
	}
	s.Downloads.Wake()
	return s.downloads(w, r)
}

// saveQueuePriority saves the download order; the queue is sorted by it
// as it's read, so the waiting downloads take their new places at once.
func (s *Server) saveQueuePriority(w http.ResponseWriter, r *http.Request) error {
	var in store.QueuePriority
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if in.NewDays < 1 || in.NewDays > 365 {
		return errorf(http.StatusBadRequest, "say how many days something counts as new for, from 1 to 365")
	}
	if err := s.Store.SaveQueuePriority(r.Context(), in); err != nil {
		return err
	}
	s.Downloads.Wake()
	return s.downloads(w, r)
}

func (s *Server) saveSpeedSchedule(w http.ResponseWriter, r *http.Request) error {
	var in downloader.SpeedSchedule
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if err := in.Check(); err != nil {
		return errorf(http.StatusBadRequest, err.Error())
	}
	if err := downloader.SaveSchedule(r.Context(), s.Store, in); err != nil {
		return err
	}
	s.Downloads.Wake()
	return s.downloads(w, r)
}

// setSpeedOverride is the Downloads page's quick change of speed: full
// speed, a limit or a pause, for some hours, until the schedule next
// changes, or until it's undone.
func (s *Server) setSpeedOverride(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Mode      string  `json:"mode"`
		Limit     int64   `json:"limit"`     // KB/s
		Hours     float64 `json:"hours"`     // how long; 0 with untilNext false is until undone
		UntilNext bool    `json:"untilNext"` // until the schedule next changes
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	ctx := r.Context()
	now := time.Now()
	o := &downloader.SpeedOverride{Mode: in.Mode, Limit: in.Limit}
	switch {
	case in.UntilNext:
		set, err := downloader.LoadSettings(ctx, s.Store)
		if err != nil {
			return err
		}
		sched, err := downloader.LoadSchedule(ctx, s.Store)
		if err != nil {
			return err
		}
		sp := downloader.Speed(set.SpeedLimit, sched, nil, now)
		if sp.Until == nil {
			return errorf(http.StatusBadRequest, "the schedule doesn't change in the next week; pick how long instead")
		}
		o.Until = sp.Until
	case in.Hours < 0 || in.Hours > 24*30:
		return errorf(http.StatusBadRequest, "pick up to 30 days")
	case in.Hours > 0:
		t := now.Add(time.Duration(in.Hours * float64(time.Hour))).Truncate(time.Minute)
		o.Until = &t
	}
	if err := downloader.SaveOverride(ctx, s.Store, o); err != nil {
		return errorf(http.StatusBadRequest, err.Error())
	}
	s.Downloads.Wake()
	return s.downloads(w, r)
}

func (s *Server) clearSpeedOverride(w http.ResponseWriter, r *http.Request) error {
	if err := downloader.SaveOverride(r.Context(), s.Store, nil); err != nil {
		return err
	}
	s.Downloads.Wake()
	return s.downloads(w, r)
}

func (s *Server) saveDownloadSettings(w http.ResponseWriter, r *http.Request) error {
	// Keep free is its own field, so a page open since before the setting
	// was there, which doesn't send it, leaves it as it was.
	var body struct {
		downloader.Settings
		KeepFree *int `json:"keepFree"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	in := body.Settings
	ctx := r.Context()
	if in.SpeedLimit < 0 {
		in.SpeedLimit = 0
	}
	in.QuarantineDays = min(max(in.QuarantineDays, 0), 3650)
	cur, err := downloader.LoadSettings(ctx, s.Store)
	if err != nil {
		return err
	}
	in.KeepFree = cur.KeepFree
	if body.KeepFree != nil {
		in.KeepFree = min(max(*body.KeepFree, 0), 100000)
	}
	if in.Enabled && !cur.Enabled {
		if err := s.Downloads.CheckFolder(ctx); err != nil {
			return errorf(http.StatusBadRequest, err.Error())
		}
		servers, err := s.Store.UsenetServers(ctx)
		if err != nil {
			return err
		}
		ts, err := downloader.LoadTorrentSettings(ctx, s.Store)
		if err != nil {
			return err
		}
		if !hasEnabled(servers) && !ts.Enabled {
			return errorf(http.StatusBadRequest, "add a news server first (Settings, News servers), or turn on torrents: downloading needs somewhere to download from")
		}
	}
	if err := downloader.SaveSettings(ctx, s.Store, in); err != nil {
		return err
	}
	s.Downloads.Wake()
	return s.downloads(w, r)
}

func (s *Server) saveTorrentSettings(w http.ResponseWriter, r *http.Request) error {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return err
	}
	var in downloader.TorrentSettings
	var vpn struct {
		VPN *bool `json:"vpn"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		return errorf(http.StatusBadRequest, "that isn't JSON: "+err.Error())
	}
	json.Unmarshal(body, &vpn)
	if vpn.VPN == nil {
		// Left out, keeping torrents to a VPN stays as it was: it's never
		// turned off by a client that doesn't know of it.
		cur, err := downloader.LoadTorrentSettings(r.Context(), s.Store)
		if err != nil {
			return err
		}
		in.VPN, in.VPNNetwork = cur.VPN, cur.VPNNetwork
	}
	if in.VPNNetwork != "" && downloader.CleanNetwork(in.VPNNetwork) == "" {
		return errorf(http.StatusBadRequest, fmt.Sprintf("%q isn't a network's name; it's like wg0 or tun0", in.VPNNetwork))
	}
	if in.Port < 1 || in.Port > 65535 {
		return errorf(http.StatusBadRequest, "the port must be a number from 1 to 65535")
	}
	if in.SeedRatio < 0 || in.SeedHours < 0 || in.UploadLimit < 0 || in.MinSeeders < 0 {
		return errorf(http.StatusBadRequest, "these can't be below 0")
	}
	if in.Active < 1 {
		in.Active = 1
	}
	if err := downloader.SaveTorrentSettings(r.Context(), s.Store, in); err != nil {
		return err
	}
	s.Downloads.ForgetVPN()
	s.Downloads.Wake()
	return s.downloads(w, r)
}

// checkVPN looks for the VPN torrents keep to, and what address the
// internet sees through it, now.
func (s *Server) checkVPN(w http.ResponseWriter, r *http.Request) error {
	v, err := s.Downloads.CheckVPN(r.Context())
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, v)
}

// setUpVPN saves the VPN torrents keep to: NordVPN, a WireGuard file, or
// one already on this computer. What it's given is tried first, so a
// wrong token or file is said at once; the secrets are never sent back.
func (s *Server) setUpVPN(w http.ResponseWriter, r *http.Request) error {
	var in downloader.TorrentVPNSetup
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
		return errorf(http.StatusBadRequest, "that isn't JSON: "+err.Error())
	}
	cur, err := downloader.LoadTorrentSettings(r.Context(), s.Store)
	if err != nil {
		return err
	}
	switch in.Kind {
	case downloader.VPNSystem:
	case downloader.VPNNord:
		token := strings.TrimSpace(in.NordToken)
		if token == "" && !cur.HasNordToken {
			return errorf(http.StatusBadRequest, "paste your NordVPN access token")
		}
		if token != "" {
			ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
			_, err := vpn.NordKey(ctx, token)
			cancel()
			if errors.Is(err, vpn.ErrNordToken) {
				return errorf(http.StatusBadRequest, err.Error())
			}
			// NordVPN out of reach just now: saved, and tried again.
		}
	case downloader.VPNWireGuard:
		if strings.TrimSpace(in.WireGuard) == "" && !cur.HasWireGuard {
			return errorf(http.StatusBadRequest, "paste or choose your VPN service's WireGuard file")
		}
		if strings.TrimSpace(in.WireGuard) != "" {
			if _, err := vpn.ParseWireGuard(in.WireGuard); err != nil {
				return errorf(http.StatusBadRequest, err.Error())
			}
		}
	default:
		return errorf(http.StatusBadRequest, fmt.Sprintf("%q isn't a VPN Box Office knows", in.Kind))
	}
	if err := downloader.SaveTorrentVPN(r.Context(), s.Store, in); err != nil {
		return err
	}
	s.Downloads.ForgetVPN()
	s.Downloads.Wake()
	return s.downloads(w, r)
}

// nordCountries lists the countries NordVPN has servers in.
func (s *Server) nordCountries(w http.ResponseWriter, r *http.Request) error {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	cs, err := vpn.NordCountries(ctx)
	if err != nil {
		return errorf(http.StatusBadGateway, "couldn't reach NordVPN for its countries: "+err.Error())
	}
	return writeJSON(w, http.StatusOK, cs)
}

// addTorrent queues a .torrent file sent as the body, or a magnet link
// (the body, as text).
func (s *Server) addTorrent(w http.ResponseWriter, r *http.Request) error {
	data, err := io.ReadAll(io.LimitReader(r.Body, 16<<20))
	if err != nil {
		return err
	}
	var src torrent.Source
	if text := strings.TrimSpace(string(data)); torrent.IsMagnet(text) {
		src.Magnet = text
	} else {
		src.Metainfo = data
	}
	name := strings.TrimSuffix(strings.TrimSpace(r.URL.Query().Get("name")), ".torrent")
	d, err := s.Downloads.AddTorrent(r.Context(), store.Download{Name: name, Source: "upload"}, downloader.TorrentRelease{Source: src})
	if err != nil {
		return errorf(http.StatusBadRequest, err.Error())
	}
	return writeJSON(w, http.StatusCreated, d)
}

func hasEnabled(list []store.UsenetServer) bool {
	for _, u := range list {
		if u.Enabled {
			return true
		}
	}
	return false
}

// addNZB queues an uploaded NZB file.
func (s *Server) addNZB(w http.ResponseWriter, r *http.Request) error {
	data, err := io.ReadAll(io.LimitReader(r.Body, 64<<20))
	if err != nil {
		return err
	}
	name := strings.TrimSuffix(strings.TrimSpace(r.URL.Query().Get("name")), ".nzb")
	d, err := s.Downloads.Add(r.Context(), store.Download{Name: name, Source: "upload"}, data)
	if err != nil {
		return errorf(http.StatusBadRequest, err.Error())
	}
	return writeJSON(w, http.StatusCreated, d)
}

func (s *Server) releases(fn func(*http.Request, int64) (search.Results, error)) func(http.ResponseWriter, *http.Request) error {
	return func(w http.ResponseWriter, r *http.Request) error {
		id, err := pathID(r, "id")
		if err != nil {
			return err
		}
		res, err := fn(r, id)
		if errors.Is(err, search.ErrNoIndexers) || errors.Is(err, search.ErrNothingAired) {
			return errorf(http.StatusBadRequest, err.Error())
		}
		if err != nil {
			return err
		}
		return writeJSON(w, http.StatusOK, res)
	}
}

func (s *Server) grabRelease(w http.ResponseWriter, r *http.Request) error {
	d, err := s.Search.Grab(r.Context(), r.PathValue("key"))
	if err != nil {
		return errorf(http.StatusBadRequest, err.Error())
	}
	return writeJSON(w, http.StatusCreated, d)
}

// roomWait is why downloads wait for room on the downloads folder's disk,
// for Health.
func (s *Server) roomWait() string {
	if s.Downloads == nil {
		return ""
	}
	return s.Downloads.RoomWait()
}
