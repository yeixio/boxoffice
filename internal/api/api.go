// Package api is Box Office's own HTTP API, which its web UI uses, plus the
// health checks and the web UI itself. The Radarr- and Sonarr-compatible
// APIs are mounted next to it, under /radarr and /sonarr.
//
// Everything under /api/v1 needs an admin: a browser signed in with a
// session cookie, or any client with the API key in X-Api-Key.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/netip"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/yeixio/boxoffice/i18n"
	"github.com/yeixio/boxoffice/internal/arrapi"
	"github.com/yeixio/boxoffice/internal/backup"
	"github.com/yeixio/boxoffice/internal/books"
	"github.com/yeixio/boxoffice/internal/catalog"
	"github.com/yeixio/boxoffice/internal/downloader"
	"github.com/yeixio/boxoffice/internal/ereader"
	"github.com/yeixio/boxoffice/internal/games"
	"github.com/yeixio/boxoffice/internal/homemedia"
	"github.com/yeixio/boxoffice/internal/importer"
	"github.com/yeixio/boxoffice/internal/libscan"
	"github.com/yeixio/boxoffice/internal/lists"
	"github.com/yeixio/boxoffice/internal/migrate"
	"github.com/yeixio/boxoffice/internal/music"
	"github.com/yeixio/boxoffice/internal/passkey"
	"github.com/yeixio/boxoffice/internal/playon"
	"github.com/yeixio/boxoffice/internal/portal"
	"github.com/yeixio/boxoffice/internal/problems"
	"github.com/yeixio/boxoffice/internal/push"
	"github.com/yeixio/boxoffice/internal/qualitycheck"
	"github.com/yeixio/boxoffice/internal/relocate"
	"github.com/yeixio/boxoffice/internal/search"
	"github.com/yeixio/boxoffice/internal/sso"
	"github.com/yeixio/boxoffice/internal/store"
	"github.com/yeixio/boxoffice/internal/subtitles"
	"github.com/yeixio/boxoffice/internal/titlelist"
	"github.com/yeixio/boxoffice/internal/tmdb"
	"github.com/yeixio/boxoffice/internal/tracks"
)

// SettingAPIKey is where the API key is kept.
const SettingAPIKey = "api_key"

const (
	cookieName = "boxoffice_session"
	sessionTTL = 30 * 24 * time.Hour
)

// Server is the whole HTTP side of Box Office.
type Server struct {
	Store   *store.Store
	Catalog *catalog.Service
	// Music is the music list, used while music is turned on.
	Music *music.Service
	// Books is the list of books, for ebooks and audiobooks.
	Books *books.Service
	// Games is the Games section, used while games are turned on.
	Games *games.Service
	// Home is the Home videos and photos section, used while it's turned on.
	Home *homemedia.Service
	// Imports is the Import page's imports folder.
	Imports *importer.Service
	// Moves moves titles to another root folder; nil makes one that only
	// plans and answers.
	Moves     *relocate.Service
	movesOnce sync.Once
	Backups   *backup.Manager
	Migrator  *migrate.Migrator
	// Downloads is the downloader, and Search finds releases for it.
	Downloads *downloader.Engine
	Search    *search.Service
	// LibScan scans root folders for what's on disk but not on the list.
	LibScan *libscan.Service
	// Problems finds and fixes problem files in the library folders.
	Problems *problems.Service
	// QualityCheck looks inside files for their real quality.
	QualityCheck *qualitycheck.Service
	// Portal is the request site, for the people who ask for titles.
	Portal *portal.Service
	// SSO talks to the single sign-on provider; nil makes one.
	SSO *sso.Client
	sso ssoState
	// SkipCode stops sign-in asking for the one-time code, for when the
	// authenticator app and the recovery codes are both gone.
	SkipCode bool
	pk       passkeyState
	codeMu   sync.Mutex
	// Push sends push notifications to phones and browsers; nil makes one.
	Push     *push.Service
	pushOnce sync.Once
	Log      *slog.Logger
	Version  string
	Database string // sqlite or postgres, for the System page
	// DatabaseInfo is where the database is, for Settings → Database.
	DatabaseInfo DatabaseInfo
	DataDir      string
	// EnvAPIKey, when set, is the API key, and can't be changed in the UI:
	// it comes from the deployment, such as a Kubernetes Secret.
	EnvAPIKey string
	// Web is the built web UI; nil serves a short page saying so.
	Web fs.FS
	// Monitoring is the Health page's server section and the alerts (see
	// monitor.go); nil makes one with no log lines.
	Monitoring *Monitoring
	// Ereaders sends ebooks to e-readers; nil makes one.
	Ereaders *ereader.Service
	// Subtitles fetches subtitles; nil makes one that only answers.
	Subtitles *subtitles.Service
	// Tracks drops unwanted audio and subtitle tracks from files as they
	// come in; nil makes one that only answers.
	Tracks *tracks.Service
	// Lists follows lists kept elsewhere; nil makes one that only answers.
	Lists *lists.Service
	// Titles adds the titles of a list loaded from a file; nil makes one.
	Titles *titlelist.Service
	// PlayOn brings in PlayOn Cloud recordings; nil makes one that only
	// answers.
	PlayOn *playon.Service
	// Restart stops Box Office cleanly and starts it again, for the
	// Restart button in Settings; nil means it can't.
	Restart func()

	// TLSProbe makes the handshakes the post-quantum encryption check
	// looks at; nil uses tlscheck.Probe.
	TLSProbe tlsProbe
	probes   probeCache

	// TrustedProxies are the reverse proxies whose X-Forwarded-For says
	// where a request really came from (see clientIP).
	TrustedProxies []netip.Prefix

	// nzbs holds NZBs checked on the Downloads page until they're added.
	nzbs nzbHold

	ereaderOnce  sync.Once
	subtitleOnce sync.Once
	listOnce     sync.Once
	playOnOnce   sync.Once
	titlesOnce   sync.Once
	cleanupMu    sync.Mutex // one clean-up run or deletion at a time
	watchedMu    sync.Mutex // one removal of watched episodes at a time
	started      time.Time
	failures     lockouts // client address and username -> wrong tries
	signUps      signUpLimit
	healthCount  healthCount
}

// APIKey is the key the API and the Radarr and Sonarr APIs take. One is
// made on first start.
func (s *Server) APIKey(ctx context.Context) string {
	if s.EnvAPIKey != "" {
		return s.EnvAPIKey
	}
	k, _ := s.Store.Setting(ctx, SettingAPIKey)
	return k
}

// EnsureAPIKey makes the API key if there isn't one.
func (s *Server) EnsureAPIKey(ctx context.Context) error {
	if s.APIKey(ctx) != "" {
		return nil
	}
	return s.Store.SetSetting(ctx, SettingAPIKey, store.NewToken())
}

type route struct {
	pattern string
	auth    bool
	fn      func(http.ResponseWriter, *http.Request) error
}

// Handler is every route.
func (s *Server) Handler() http.Handler {
	s.started = time.Now()
	mux := http.NewServeMux()
	routes := []route{
		{"GET /api/v1/status", false, s.status},
		{"POST /api/v1/setup", false, s.setup},
		{"POST /api/v1/login", false, s.login},
		{"POST /api/v1/logout", false, s.logout},
		{"PUT /api/v1/me/password", true, s.changePassword},
		{"PUT /api/v1/me/language", true, s.setLanguage},

		{"GET /api/v1/system", true, s.system},
		{"GET /api/v1/timezone", true, s.timeZone},
		{"GET /api/v1/encryption", true, s.encryption},
		{"PUT /api/v1/timezone", true, s.setTimeZone},
		{"GET /api/v1/settings", true, s.settings},
		{"PUT /api/v1/settings", true, s.saveSettings},
		{"POST /api/v1/settings/apikey", true, s.newAPIKey},
		{"GET /api/v1/qualities", true, s.qualities},
		{"GET /api/v1/profiles", true, s.profiles},
		{"GET /api/v1/profiles/presets", true, s.profilePresets},
		{"POST /api/v1/profiles", true, s.createProfile},
		{"PUT /api/v1/profiles/{id}", true, s.updateProfile},
		{"DELETE /api/v1/profiles/{id}", true, s.deleteProfile},
		{"GET /api/v1/rootfolders", true, s.rootFolders},
		{"POST /api/v1/rootfolders", true, s.addRootFolder},
		{"DELETE /api/v1/rootfolders/{id}", true, s.deleteRootFolder},
		{"GET /api/v1/fs", true, s.browse},

		{"GET /api/v1/lookup/artists", true, s.lookupArtists},
		{"GET /api/v1/artists", true, s.artists},
		{"POST /api/v1/artists", true, s.addArtist},
		{"GET /api/v1/artists/albumtypes", true, s.albumTypes},
		{"GET /api/v1/artists/{id}", true, s.artist},
		{"PATCH /api/v1/artists/{id}", true, s.editArtist},
		{"DELETE /api/v1/artists/{id}", true, s.deleteArtist},
		{"POST /api/v1/artists/{id}/refresh", true, s.refreshArtist},
		{"PATCH /api/v1/albums/{id}", true, s.editAlbum},
		{"GET /api/v1/albums/{id}", true, s.album},
		{"GET /api/v1/albums/{id}/releases", true, s.albumReleases},
		{"POST /api/v1/albums/{id}/search", true, s.searchAlbum},
		{"GET /api/v1/music/settings", true, s.musicSettings},
		{"PUT /api/v1/music/settings", true, s.saveMusicSettings},
		{"GET /api/v1/lookup/authors", true, s.lookupAuthors},
		{"GET /api/v1/authors", true, s.authors},
		{"POST /api/v1/authors", true, s.addAuthor},
		{"GET /api/v1/authors/{id}", true, s.author},
		{"PATCH /api/v1/authors/{id}", true, s.editAuthor},
		{"DELETE /api/v1/authors/{id}", true, s.deleteAuthor},
		{"POST /api/v1/authors/{id}/refresh", true, s.refreshAuthor},
		{"PUT /api/v1/authors/{id}/wanted", true, s.wantAllBooks},
		{"PUT /api/v1/authors/{id}/series/wanted", true, s.wantSeries},
		{"PUT /api/v1/books/{id}/wanted", true, s.wantBook},
		{"GET /api/v1/books", true, s.allBooks},
		{"GET /api/v1/books/{id}", true, s.book},
		{"GET /api/v1/books/{id}/releases", true, s.bookReleases},
		{"POST /api/v1/books/{id}/search", true, s.searchBook},
		{"POST /api/v1/books/{id}/send", true, s.sendBook},
		{"GET /api/v1/ereaders", true, s.getEreaders},
		{"PUT /api/v1/ereaders", true, s.putEreaders},
		{"POST /api/v1/ereaders/{id}/test", true, s.testEreader},

		{"GET /api/v1/lookup/movies", true, s.lookupMovies},
		{"GET /api/v1/lookup/series", true, s.lookupSeries},
		{"GET /api/v1/lookup/people", true, s.lookupPeople},
		{"GET /api/v1/movies", true, s.movies},
		{"POST /api/v1/movies", true, s.addMovie},
		{"GET /api/v1/movies/{id}", true, s.movie},
		{"POST /api/v1/movies/bulk", true, s.bulkMovies},
		{"PATCH /api/v1/movies/{id}", true, s.editMovie},
		{"DELETE /api/v1/movies/{id}", true, s.deleteMovie},
		{"GET /api/v1/movies/{id}/removal", true, s.movieRemoval},
		{"GET /api/v1/movies/{id}/file/removal", true, s.movieFileRemoval},
		{"DELETE /api/v1/movies/{id}/file", true, s.deleteMovieFile},
		{"GET /api/v1/movies/{id}/second/removal", true, s.movieSecondRemoval},
		{"DELETE /api/v1/movies/{id}/second", true, s.deleteMovieSecond},
		{"POST /api/v1/movies/{id}/search", true, s.searchMovie},
		{"GET /api/v1/movies/{id}/editions", true, s.movieEditions},
		{"POST /api/v1/movies/{id}/editions", true, s.askMovieEdition},
		{"POST /api/v1/movies/{id}/refresh", true, s.refreshMovie},
		{"GET /api/v1/series", true, s.seriesList},
		{"POST /api/v1/series", true, s.addSeries},
		{"GET /api/v1/series/defaults", true, s.showDefaults},
		{"PUT /api/v1/series/defaults", true, s.saveShowDefaults},
		{"GET /api/v1/addrules", true, s.addRules},
		{"PUT /api/v1/addrules", true, s.saveAddRules},
		{"GET /api/v1/addrules/for", true, s.addRuleFor},
		{"GET /api/v1/series/{id}", true, s.series},
		{"POST /api/v1/series/bulk", true, s.bulkSeries},
		{"PATCH /api/v1/series/{id}", true, s.editSeries},
		{"DELETE /api/v1/series/{id}", true, s.deleteSeries},
		{"GET /api/v1/series/{id}/orders", true, s.seriesOrders},
		{"GET /api/v1/series/{id}/removal", true, s.seriesRemoval},
		{"GET /api/v1/series/{id}/seasons/{number}/files/removal", true, s.seasonFilesRemoval},
		{"DELETE /api/v1/series/{id}/seasons/{number}/files", true, s.deleteSeasonFiles},
		{"GET /api/v1/series/{id}/second/removal", true, s.seriesSecondRemoval},
		{"DELETE /api/v1/series/{id}/second", true, s.deleteSeriesSecond},
		{"POST /api/v1/series/{id}/search", true, s.searchSeries},
		{"POST /api/v1/series/{id}/refresh", true, s.refreshSeries},
		{"PATCH /api/v1/series/{id}/seasons/{number}", true, s.editSeason},
		{"PATCH /api/v1/episodes/{id}", true, s.editEpisode},
		{"POST /api/v1/episodes/{id}/search", true, s.searchEpisode},
		{"GET /api/v1/episodes/{id}/file/removal", true, s.episodeFileRemoval},
		{"DELETE /api/v1/episodes/{id}/file", true, s.deleteEpisodeFile},
		{"GET /api/v1/recycle", true, s.recycle},
		{"PUT /api/v1/recycle", true, s.editRecycle},
		{"POST /api/v1/recycle/empty", true, s.emptyRecycle},
		{"GET /api/v1/calendar", true, s.calendar},
		{"GET /api/v1/calendar/feed", true, s.calendarFeed},
		{"POST /api/v1/calendar/feed/renew", true, s.renewCalendarFeed},
		// The feed itself: opened by the token in its address.
		{"GET /api/v1/calendar.ics", false, s.calendarICS},
		{"GET /api/v1/activity", true, s.activity},

		{"GET /api/v1/backups", true, s.backups},
		{"POST /api/v1/backups", true, s.makeBackup},
		{"PUT /api/v1/backups/settings", true, s.saveBackupSettings},
		{"POST /api/v1/backups/test", true, s.testBackupRemote},
		{"POST /api/v1/backups/restore", true, s.restoreUpload},
		{"GET /api/v1/backups/{name}", true, s.downloadBackup},
		{"POST /api/v1/backups/{name}/restore", true, s.restoreBackup},

		{"POST /api/v1/migrations/preview", true, s.previewMigration},
		{"GET /api/v1/health", true, s.health},
		{"GET /api/v1/stats", true, s.getStats},
		{"GET /api/v1/migrations/find", true, s.findApp},
		{"PUT /api/v1/migrations/done", true, s.setMovedIn(true)},
		{"DELETE /api/v1/migrations/done", true, s.setMovedIn(false)},
		{"GET /api/v1/migrations/skipped", true, s.skippedApps},
		{"PUT /api/v1/migrations/skipped/{app}", true, s.skipApp(true)},
		{"DELETE /api/v1/migrations/skipped/{app}", true, s.skipApp(false)},
		{"POST /api/v1/migrations/scans", true, s.startScan},
		{"GET /api/v1/migrations/scans", true, s.scans},
		{"GET /api/v1/migrations/scans/{id}", true, s.scan},
		{"DELETE /api/v1/migrations/scans/{id}", true, s.dismissScan},
		{"POST /api/v1/migrations", true, s.runMigration},
		{"GET /api/v1/migrations", true, s.migrations},
		{"GET /api/v1/migrations/{id}", true, s.migration},
		{"POST /api/v1/matinee/switch", true, s.switchMatinee},

		{"GET /api/v1/connections", true, s.connections},
		{"GET /api/v1/indexers/stats", true, s.indexerStats},
		{"DELETE /api/v1/indexers/{id}", true, s.deleteConnection(func(r *http.Request, id int64) error { return s.Store.DeleteIndexer(r.Context(), id) })},
		{"DELETE /api/v1/downloadclients/{id}", true, s.deleteConnection(func(r *http.Request, id int64) error { return s.Store.DeleteDownloadClient(r.Context(), id) })},
		{"DELETE /api/v1/usenetservers/{id}", true, s.deleteConnection(func(r *http.Request, id int64) error { return s.Store.DeleteUsenetServer(r.Context(), id) })},
		{"GET /api/v1/blocklist", true, s.blocklist},
		{"GET /api/v1/imported", true, s.importedSettings},

		{"GET /api/v1/admin/monitor", true, s.getMonitor},
		{"GET /api/v1/admin/logs", true, s.getLogs},
		{"GET /api/v1/admin/logs/download", true, s.downloadLogs},
		{"PUT /api/v1/admin/debug", true, s.putDebug},
		{"GET /api/v1/admin/restart", true, s.getRestart},
		{"POST /api/v1/admin/restart", true, s.postRestart},
		{"GET /api/v1/admin/database", true, s.getDatabase},
		{"POST /api/v1/admin/database/check", true, s.checkDatabaseMove},
		{"POST /api/v1/admin/database/move", true, s.moveDatabase},
		{"DELETE /api/v1/admin/database/move", true, s.cancelDatabaseMove},
		{"GET /api/v1/admin/alerts", true, s.getAlerts},
		{"PUT /api/v1/admin/alerts", true, s.putAlerts},
		{"POST /api/v1/admin/alerts/test", true, s.testAlerts},
		{"GET /api/v1/admin/metrics", true, s.getMetricsSettings},
		{"POST /api/v1/admin/metrics/token", true, s.newMetricsToken},
		{"DELETE /api/v1/admin/metrics/token", true, s.deleteMetricsToken},
	}
	routes = append(routes, s.discoverRoutes()...)
	routes = append(routes, s.downloadRoutes()...)
	routes = append(routes, s.downloadFileRoutes()...)
	routes = append(routes, s.quarantineRoutes()...)
	routes = append(routes, s.connectionRoutes()...)
	routes = append(routes, s.libScanRoutes()...)
	routes = append(routes, s.problemRoutes()...)
	routes = append(routes, s.qualityCheckRoutes()...)
	routes = append(routes, s.subtitleRoutes()...)
	routes = append(routes, s.trackRoutes()...)
	routes = append(routes, s.listRoutes()...)
	routes = append(routes, s.playOnRoutes()...)
	routes = append(routes, s.titleListRoutes()...)
	routes = append(routes, s.cleanupRoutes()...)
	routes = append(routes, s.portalRoutes()...)
	routes = append(routes, s.pushRoutes()...)
	routes = append(routes, s.ssoRoutes()...)
	routes = append(routes, s.passkeyRoutes()...)
	routes = append(routes, s.gameRoutes()...)
	routes = append(routes, s.homeRoutes()...)
	routes = append(routes, s.importRoutes()...)
	routes = append(routes, s.moveRoutes()...)
	routes = append(routes, s.watchedRemovalRoutes()...)
	for _, r := range routes {
		mux.Handle(r.pattern, s.wrap(r))
	}
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "there's no such API")
	})
	key := s.APIKey
	pair := s.pairing()
	for _, app := range []arrapi.App{arrapi.Radarr, arrapi.Sonarr} {
		h := arrapi.NewPaired(app, s.Catalog, key, s.Version, s.Log, pair)
		h.Requests = s.Portal
		h.Watched = s.removeWatchedSoon
		mux.Handle("/"+string(app)+"/", http.StripPrefix("/"+string(app), h))
	}
	// Prometheus, with the token from Health → Prometheus (see alerts.go).
	mux.HandleFunc("GET /metrics", s.metrics)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		if err := s.Store.Ping(ctx); err != nil {
			http.Error(w, "database unreachable", http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte("ok\n"))
	})
	mux.Handle("/", s.web())
	return s.counted(compressed(securityHeaders(s.portalOnly(mux))))
}

// portalOnly keeps Box Office's own side off the request site's host name:
// the admin API, the Radarr and Sonarr APIs and the metrics answer as if
// they weren't there, so opening the request site to people outside doesn't
// open the admin sign-in with it. The request site's API, the web UI's
// files and the health checks answer as usual.
func (s *Server) portalOnly(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if adminPath(r.URL.Path) && s.portalHost(r) {
			if strings.HasPrefix(path.Clean(r.URL.Path), "/api/") {
				writeError(w, http.StatusNotFound, "there's no such API")
			} else {
				http.NotFound(w, r)
			}
			return
		}
		h.ServeHTTP(w, r)
	})
}

// adminPath says whether a path is part of Box Office's own side.
func adminPath(p string) bool {
	p = strings.ToLower(path.Clean("/" + p))
	if p == "/metrics" {
		return true
	}
	for _, pre := range []string{"/api/v1", "/radarr", "/sonarr"} {
		if p == pre || strings.HasPrefix(p, pre+"/") {
			return true
		}
	}
	return false
}

func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("X-Frame-Options", "DENY")
		// Posters come from TMDB, or for titles moved in from Sonarr or
		// Radarr, from where those got them (TheTVDB, fanart.tv); everything
		// else is Box Office's own.
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data: "+imageSources+"; style-src 'self' 'unsafe-inline'; font-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'")
		h.ServeHTTP(w, r)
	})
}

// web serves the web UI, with index.html for any path it doesn't have, so
// the UI's own routes load on refresh.
func (s *Server) web() http.Handler {
	if s.Web == nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, "<!doctype html><title>Box Office</title><p>Box Office is running, but its web UI wasn't built into this binary. Build it with <code>make build</code>.</p>")
		})
	}
	files := http.FileServerFS(s.Web)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked := path.Clean(r.URL.Path)
		p := strings.TrimPrefix(asked, "/")
		if p == "" {
			p = "index.html"
		}
		if _, err := fs.Stat(s.Web, p); err != nil {
			p = "index.html"
			r = r.Clone(r.Context())
			r.URL.Path = "/"
		}
		// On the request site's own host name, the page says so, and the
		// web UI shows the request site at /. Wherever the request site is,
		// its page installs as an app under the request site's own name.
		onHost := p == "index.html" && s.portalHost(r)
		if onHost || (p == "index.html" && requestPath(asked)) {
			if page, err := fs.ReadFile(s.Web, p); err == nil {
				html := strings.Replace(string(page), `href="/manifest.webmanifest"`, `href="/manifest.webmanifest?for=request"`, 1)
				if onHost {
					html = strings.Replace(html, "<head>", `<head><meta name="boxoffice-portal" content="/">`, 1)
				}
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Header().Set("Cache-Control", "no-cache")
				w.Write([]byte(html))
				return
			}
		}
		if strings.HasPrefix(p, "assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		files.ServeHTTP(w, r)
	})
}

// requestPath says whether a path is one of the request site's pages where
// it lives under /request.
func requestPath(p string) bool {
	return p == "/request" || strings.HasPrefix(p, "/request/")
}

// ---- answers ----

type httpError struct {
	status int
	msg    string
}

func (e *httpError) Error() string { return e.msg }

func errorf(status int, msg string) error { return &httpError{status, msg} }

func writeJSON(w http.ResponseWriter, status int, v any) error {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	return json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func readJSON(r *http.Request, v any) error {
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		return errorf(http.StatusUnsupportedMediaType, "send JSON")
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	if err := dec.Decode(v); err != nil {
		return errorf(http.StatusBadRequest, "that isn't valid JSON")
	}
	return nil
}

func pathID(r *http.Request, name string) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	if err != nil || id <= 0 {
		return 0, errorf(http.StatusNotFound, "not found")
	}
	return id, nil
}

type ctxKey struct{}

// wrap checks sign-in for routes that need it, and turns errors into answers.
func (s *Server) wrap(rt route) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rt.auth {
			u, ok := s.authenticate(r)
			if !ok {
				writeError(w, http.StatusUnauthorized, "sign in first")
				return
			}
			r = r.WithContext(context.WithValue(r.Context(), ctxKey{}, u))
			// A browser's cookie rides along on requests from other sites;
			// those can't send JSON or custom headers without asking first,
			// so changes from a browser must come as JSON or with the key.
			if r.Method != "GET" && r.Method != "HEAD" && u.ID != 0 && r.Header.Get("X-Requested-With") == "" &&
				!strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
				writeError(w, http.StatusForbidden, "send changes as JSON")
				return
			}
		}
		err := rt.fn(w, r)
		if err == nil {
			return
		}
		var he *httpError
		var ce *catalog.Error
		switch {
		case errors.As(err, &he):
			writeError(w, he.status, he.msg)
		case errors.As(err, &ce):
			writeError(w, http.StatusBadRequest, ce.Message)
		case errors.Is(err, store.ErrNotFound):
			writeError(w, http.StatusNotFound, "not found")
		case errors.Is(err, store.ErrExists):
			writeError(w, http.StatusConflict, "that's there already")
		case errors.Is(err, catalog.ErrExists):
			writeError(w, http.StatusConflict, "that's on the list already")
		case errors.Is(err, store.ErrAuthorLocked):
			writeError(w, http.StatusConflict, "This author is set to Do not touch, so Box Office leaves their books alone. Turn that off on the author's page first.")
		case errors.Is(err, store.ErrLocked):
			writeError(w, http.StatusConflict, "This title is set to Do not touch, so Box Office leaves its files alone. Pick another quality profile for it first.")
		case errors.Is(err, store.ErrInUse):
			writeError(w, http.StatusConflict, "titles still use it; move them to another first")
		case errors.Is(err, tmdb.ErrNoKey):
			writeError(w, http.StatusServiceUnavailable, err.Error())
		case errors.Is(err, context.Canceled):
		default:
			s.Log.Warn("request failed", "method", r.Method, "path", r.URL.Path, "err", err)
			writeError(w, http.StatusInternalServerError, err.Error())
		}
	})
}

// authenticate finds who's asking: an admin by session, or the API key
// (as user 0).
func (s *Server) authenticate(r *http.Request) (store.User, bool) {
	if k := r.Header.Get("X-Api-Key"); k != "" {
		want := s.APIKey(r.Context())
		return store.User{Username: "api key"}, want != "" && constEq(k, want)
	}
	tok := ""
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		tok = strings.TrimPrefix(h, "Bearer ")
	} else if c, err := r.Cookie(cookieName); err == nil {
		tok = c.Value
	}
	if tok == "" {
		return store.User{}, false
	}
	u, err := s.Store.SessionUser(r.Context(), tok)
	return u, err == nil
}

func constEq(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	var v byte
	for i := range len(a) {
		v |= a[i] ^ b[i]
	}
	return v == 0
}

func user(r *http.Request) store.User {
	u, _ := r.Context().Value(ctxKey{}).(store.User)
	return u
}

// ---- signing in ----

// status needs no sign-in. Product and id let other apps, such as Matinee
// looking for Box Office on the network, tell it's Box Office, and which.
func (s *Server) status(w http.ResponseWriter, r *http.Request) error {
	n, err := s.Store.CountUsers(r.Context())
	if err != nil {
		return err
	}
	id, err := s.Store.InstanceID(r.Context())
	if err != nil {
		return err
	}
	out := map[string]any{"product": "boxoffice", "id": id, "setup": n > 0, "version": s.Version}
	// The sign-in page offers single sign-on under the provider's name.
	if name, on := s.ssoAdmins(r); on && !s.portalHost(r) {
		out["sso"] = name
	}
	// And passkeys, when there's one for the name the browser came by.
	if host, ok := passkey.RPID(r.Host); ok && !s.portalHost(r) {
		if has, err := s.Store.HasPasskeys(r.Context(), false, host); err == nil && has {
			out["passkeys"] = true
		}
	}
	if u, ok := s.authenticate(r); ok {
		out["user"] = u
		v, err := s.Store.Setting(r.Context(), settingMovedIn)
		if err != nil {
			return err
		}
		out["movedIn"] = v != ""
	}
	return writeJSON(w, http.StatusOK, out)
}

type credentials struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func (c credentials) check() error {
	if strings.TrimSpace(c.Username) == "" {
		return errorf(http.StatusBadRequest, "enter a username")
	}
	if len(c.Password) < 8 {
		return errorf(http.StatusBadRequest, "use a password of at least 8 characters")
	}
	return nil
}

var setupMu sync.Mutex

// setup makes the first admin. It only works once.
func (s *Server) setup(w http.ResponseWriter, r *http.Request) error {
	var c struct {
		credentials
		// TimeZone is the browser's zone, such as Europe/Berlin.
		TimeZone string `json:"timeZone"`
	}
	if err := readJSON(r, &c); err != nil {
		return err
	}
	if err := c.check(); err != nil {
		return err
	}
	setupMu.Lock()
	defer setupMu.Unlock()
	if n, err := s.Store.CountUsers(r.Context()); err != nil {
		return err
	} else if n > 0 {
		return errorf(http.StatusConflict, "Box Office is set up already; sign in")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(c.Password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	u, err := s.Store.CreateUser(r.Context(), strings.TrimSpace(c.Username), string(hash))
	if err != nil {
		return err
	}
	s.adoptTimeZone(r.Context(), c.TimeZone)
	return s.signIn(w, r, u)
}

func (s *Server) signIn(w http.ResponseWriter, r *http.Request, u store.User) error {
	tok, err := s.sessionCookie(w, r, u)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, map[string]any{"user": u, "token": tok})
}

// sessionCookie starts a session for an admin and gives the browser its
// cookie.
func (s *Server) sessionCookie(w http.ResponseWriter, r *http.Request, u store.User) (string, error) {
	tok, err := s.Store.CreateSession(r.Context(), u.ID, sessionTTL)
	if err != nil {
		return "", err
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: tok, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode,
		Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https", MaxAge: int(sessionTTL.Seconds())})
	return tok, nil
}

var dummyHash, _ = bcrypt.GenerateFromPassword([]byte("box office"), bcrypt.DefaultCost)

func (s *Server) login(w http.ResponseWriter, r *http.Request) error {
	var c struct {
		credentials
		// Code is the one-time code, or a recovery code, when that's on.
		Code string `json:"code"`
	}
	if err := readJSON(r, &c); err != nil {
		return err
	}
	name := strings.TrimSpace(c.Username)
	key := s.clientIP(r) + " " + strings.ToLower(name)
	f := s.failures.entry(key, time.Now())
	// Held while the password is checked, so tries sent together count
	// one after the other.
	f.mu.Lock()
	defer f.mu.Unlock()
	if wait := time.Until(f.until); wait > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		return errorf(http.StatusTooManyRequests, "too many wrong passwords; try again in a few minutes")
	}
	u, err := s.Store.UserByName(r.Context(), name)
	hash := dummyHash
	if err == nil {
		hash = []byte(u.PasswordHash())
	}
	if bcrypt.CompareHashAndPassword(hash, []byte(c.Password)) != nil || err != nil {
		f.wrong(time.Now())
		s.Log.Warn("wrong sign-in", "username", name, "from", s.clientIP(r))
		return errorf(http.StatusUnauthorized, "that username and password don't match")
	}
	// The second step, when it's on: the code the authenticator app shows.
	if want, err := s.codeWanted(r); err != nil {
		return err
	} else if want {
		if strings.TrimSpace(c.Code) == "" {
			return writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "enter the code from your authenticator app", "needsCode": true})
		}
		ok, err := s.useCode(r, c.Code)
		if err != nil {
			return err
		}
		if !ok {
			f.wrong(time.Now())
			s.Log.Warn("wrong one-time code at sign-in", "username", name, "from", s.clientIP(r))
			return writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "that code isn't right", "needsCode": true})
		}
	}
	s.failures.clear(key)
	return s.signIn(w, r, u)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) error {
	if c, err := r.Cookie(cookieName); err == nil {
		s.Store.DeleteSession(r.Context(), c.Value)
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// readLanguage reads the language someone picked: one of i18n's, or ” for
// their browser's.
func readLanguage(r *http.Request) (string, error) {
	var in struct {
		Language string `json:"language"`
	}
	if err := readJSON(r, &in); err != nil {
		return "", err
	}
	if in.Language != "" && !i18n.Has(in.Language) {
		return "", errorf(http.StatusBadRequest, "Box Office has no "+in.Language+" translation")
	}
	return in.Language, nil
}

// setLanguage keeps the admin's language, which follows them to every browser.
func (s *Server) setLanguage(w http.ResponseWriter, r *http.Request) error {
	u := user(r)
	if u.ID == 0 {
		return errorf(http.StatusForbidden, "sign in as an admin to pick a language")
	}
	language, err := readLanguage(r)
	if err != nil {
		return err
	}
	if err := s.Store.SetUserLanguage(r.Context(), u.ID, language); err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, map[string]string{"language": language})
}

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) error {
	u := user(r)
	if u.ID == 0 {
		return errorf(http.StatusForbidden, "sign in as an admin to change a password")
	}
	var in struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if bcrypt.CompareHashAndPassword([]byte(u.PasswordHash()), []byte(in.Current)) != nil {
		return errorf(http.StatusForbidden, "the current password isn't right")
	}
	if len(in.New) < 8 {
		return errorf(http.StatusBadRequest, "use a password of at least 8 characters")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(in.New), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	if err := s.Store.SetPassword(r.Context(), u.ID, string(hash)); err != nil {
		return err
	}
	return s.signIn(w, r, u)
}

// imageSources are where posters and backdrops are shown from.
// Album covers come from the Cover Art Archive, which sends browsers on to
// archive.org. Author photos Open Library doesn't have come from
// Wikimedia Commons, which sends browsers on to upload.wikimedia.org.
const imageSources = "https://image.tmdb.org https://artworks.thetvdb.com https://thetvdb.com https://assets.fanart.tv https://coverartarchive.org https://archive.org https://*.archive.org https://covers.openlibrary.org https://commons.wikimedia.org https://upload.wikimedia.org"
