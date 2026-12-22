-- Box Office's schema, written for SQLite. For PostgreSQL, "INTEGER PRIMARY
-- KEY AUTOINCREMENT" becomes "BIGSERIAL PRIMARY KEY" and BLOB becomes BYTEA;
-- nothing else differs. Times are Unix seconds.

CREATE TABLE IF NOT EXISTS settings (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS users (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	username      TEXT NOT NULL UNIQUE,
	password_hash TEXT NOT NULL,
	created_at    BIGINT NOT NULL,
	language      TEXT NOT NULL DEFAULT '' -- '' follows the browser
);

CREATE TABLE IF NOT EXISTS sessions (
	token_hash TEXT PRIMARY KEY,
	user_id    BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	expires_at BIGINT NOT NULL
);

CREATE TABLE IF NOT EXISTS quality_profiles (
	id        INTEGER PRIMARY KEY AUTOINCREMENT,
	name      TEXT NOT NULL UNIQUE,
	allowed   TEXT NOT NULL, -- JSON list of quality ids
	cutoff    INTEGER NOT NULL,
	upgrade   INTEGER NOT NULL DEFAULT 1,
	locked    INTEGER NOT NULL DEFAULT 0, -- Do not touch: Box Office never changes these titles' files
	sizes     TEXT NOT NULL DEFAULT '', -- JSON: megabytes a minute a copy may be, per codec
	prefs     TEXT NOT NULL DEFAULT '' -- JSON: words and release groups to prefer, avoid or never take
);

CREATE TABLE IF NOT EXISTS root_folders (
	id   INTEGER PRIMARY KEY AUTOINCREMENT,
	kind TEXT NOT NULL, -- movie or series
	path TEXT NOT NULL,
	UNIQUE (kind, path)
);

CREATE TABLE IF NOT EXISTS movies (
	id               INTEGER PRIMARY KEY AUTOINCREMENT,
	tmdb_id          BIGINT NOT NULL UNIQUE,
	imdb_id          TEXT NOT NULL DEFAULT '',
	title            TEXT NOT NULL,
	sort_title       TEXT NOT NULL,
	year             INTEGER NOT NULL DEFAULT 0,
	overview         TEXT NOT NULL DEFAULT '',
	poster           TEXT NOT NULL DEFAULT '',
	backdrop         TEXT NOT NULL DEFAULT '',
	runtime          INTEGER NOT NULL DEFAULT 0,
	status           TEXT NOT NULL DEFAULT '',
	in_cinemas       BIGINT,
	digital_release  BIGINT,
	physical_release BIGINT,
	rating           DOUBLE PRECISION NOT NULL DEFAULT 0,
	monitored        INTEGER NOT NULL DEFAULT 1,
	profile_id       BIGINT NOT NULL REFERENCES quality_profiles(id),
	root_folder      TEXT NOT NULL,
	path             TEXT NOT NULL,
	added_at         BIGINT NOT NULL,
	refreshed_at     BIGINT NOT NULL DEFAULT 0,
	auto_upgrade     TEXT NOT NULL DEFAULT '', -- '' follows Settings; 'on' or 'off' for this movie
	-- A second copy kept at another quality (see store.Movie.SecondProfileID).
	second_profile_id INTEGER NOT NULL DEFAULT 0, -- 0: no second copy
	second_root       TEXT NOT NULL DEFAULT ''    -- '' keeps it next to the first copy
);

CREATE TABLE IF NOT EXISTS series (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	tmdb_id      BIGINT NOT NULL UNIQUE,
	tvdb_id      BIGINT NOT NULL DEFAULT 0,
	imdb_id      TEXT NOT NULL DEFAULT '',
	title        TEXT NOT NULL,
	sort_title   TEXT NOT NULL,
	year         INTEGER NOT NULL DEFAULT 0,
	overview     TEXT NOT NULL DEFAULT '',
	poster       TEXT NOT NULL DEFAULT '',
	backdrop     TEXT NOT NULL DEFAULT '',
	status       TEXT NOT NULL DEFAULT '',
	network      TEXT NOT NULL DEFAULT '',
	runtime      INTEGER NOT NULL DEFAULT 0,
	rating       DOUBLE PRECISION NOT NULL DEFAULT 0,
	monitored    INTEGER NOT NULL DEFAULT 1,
	profile_id   BIGINT NOT NULL REFERENCES quality_profiles(id),
	root_folder  TEXT NOT NULL,
	path         TEXT NOT NULL,
	added_at     BIGINT NOT NULL,
	refreshed_at BIGINT NOT NULL DEFAULT 0,
	auto_upgrade TEXT NOT NULL DEFAULT '', -- '' follows Settings; 'on' or 'off' for this show
	-- Space saver: fetch only this many episodes past the latest one
	-- anyone has watched (Matinee says which), and more as they watch.
	-- 0 is off.
	keep_ahead   INTEGER NOT NULL DEFAULT 0,
	-- Whether episodes everyone watching has finished are removed: ''
	-- follows Settings; 'on' or 'off' for this show.
	remove_watched TEXT NOT NULL DEFAULT '',
	-- A second copy of each episode at another quality (see store.Series.SecondProfileID).
	second_profile_id INTEGER NOT NULL DEFAULT 0, -- 0: no second copies
	second_root       TEXT NOT NULL DEFAULT '',   -- '' keeps them next to the first copies
	numbering         TEXT NOT NULL DEFAULT '',   -- '' for S02E05, or absolute (anime)
	audio             TEXT NOT NULL DEFAULT ''    -- '' for either, dub or sub
);
CREATE INDEX IF NOT EXISTS series_tvdb ON series (tvdb_id);

CREATE TABLE IF NOT EXISTS seasons (
	series_id BIGINT NOT NULL REFERENCES series(id) ON DELETE CASCADE,
	number    INTEGER NOT NULL,
	monitored INTEGER NOT NULL DEFAULT 1,
	PRIMARY KEY (series_id, number)
);

CREATE TABLE IF NOT EXISTS episodes (
	id        INTEGER PRIMARY KEY AUTOINCREMENT,
	series_id BIGINT NOT NULL REFERENCES series(id) ON DELETE CASCADE,
	season    INTEGER NOT NULL,
	number    INTEGER NOT NULL,
	title     TEXT NOT NULL DEFAULT '',
	overview  TEXT NOT NULL DEFAULT '',
	air_date  BIGINT,
	monitored INTEGER NOT NULL DEFAULT 1,
	-- Held back by the show's space saver: too far past what has been
	-- watched to fetch yet. A held episode that isn't on disk isn't
	-- wanted, whatever monitored says.
	held      INTEGER NOT NULL DEFAULT 0,
	-- Where it sits in the episode order chosen for the show's releases
	-- (series.numbering names one of TMDB's), when that lists it.
	place_season INTEGER,
	place_number INTEGER,
	UNIQUE (series_id, season, number)
);
CREATE INDEX IF NOT EXISTS episodes_air ON episodes (air_date);

-- A file on disk for a movie or an episode.
CREATE TABLE IF NOT EXISTS media_files (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	kind       TEXT NOT NULL, -- movie, episode, ebook or audiobook (an audiobook's path is its folder)
	owner_id   BIGINT NOT NULL,
	path       TEXT NOT NULL UNIQUE,
	size       BIGINT NOT NULL DEFAULT 0,
	quality    INTEGER NOT NULL DEFAULT 0,
	added_at   BIGINT NOT NULL,
	-- What the quality check found inside a movie or episode (JSON
	-- quality.Media), when, and the file's size then; guessed is the
	-- quality it had before the check corrected it, -1 when it didn't.
	media       TEXT NOT NULL DEFAULT '',
	probed_at   BIGINT NOT NULL DEFAULT 0,
	probed_size BIGINT NOT NULL DEFAULT 0,
	guessed     INTEGER NOT NULL DEFAULT -1
);
CREATE INDEX IF NOT EXISTS media_files_owner ON media_files (kind, owner_id);

-- What people asked for beyond the profile: the edition a movie should be
-- (Director's Cut, say), and a better or another copy wanted now, from
-- Matinee's "Get another edition" and "Ask for a better copy".
CREATE TABLE IF NOT EXISTS title_wants (
	kind       TEXT NOT NULL,            -- movie or episode
	owner_id   BIGINT NOT NULL,
	edition    TEXT NOT NULL DEFAULT '', -- the edition its copy should be
	want       TEXT NOT NULL DEFAULT '', -- better, replace (the copy's bad) or ''
	note       TEXT NOT NULL DEFAULT '',
	updated_at BIGINT NOT NULL,
	problem    TEXT NOT NULL DEFAULT '', -- what someone reported in Matinee: wrong, language, video, audio
	language   TEXT NOT NULL DEFAULT '', -- the language its sound should be in (ISO 639-1), for language
	reported_by TEXT NOT NULL DEFAULT '', -- who reported it, by their Matinee name
	PRIMARY KEY (kind, owner_id)
);

-- Background work, and the record of it that Activity shows.
CREATE TABLE IF NOT EXISTS jobs (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	kind        TEXT NOT NULL,
	subject     TEXT NOT NULL DEFAULT '', -- what it's about, for people
	payload     TEXT NOT NULL DEFAULT '{}',
	status      TEXT NOT NULL DEFAULT 'queued', -- queued, running, done, skipped, failed
	message     TEXT NOT NULL DEFAULT '',
	created_at  BIGINT NOT NULL,
	started_at  BIGINT NOT NULL DEFAULT 0,
	finished_at BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS jobs_status ON jobs (status, id);

-- Ids another app used for a row Box Office imported from it, so clients of
-- that app's API (such as Matinee's Radarr and Sonarr settings) keep working.
CREATE TABLE IF NOT EXISTS legacy_ids (
	app       TEXT NOT NULL, -- radarr or sonarr
	kind      TEXT NOT NULL, -- profile
	legacy_id BIGINT NOT NULL,
	local_id  BIGINT NOT NULL,
	PRIMARY KEY (app, kind, legacy_id)
);

-- Imports from other apps, and what each one did.
CREATE TABLE IF NOT EXISTS migrations (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	app         TEXT NOT NULL,
	url         TEXT NOT NULL,
	status      TEXT NOT NULL, -- running, done, failed
	report      TEXT NOT NULL DEFAULT '{}',
	created_at  BIGINT NOT NULL,
	finished_at BIGINT NOT NULL DEFAULT 0
);

-- Where releases are searched for. Box Office's own search uses these once
-- it lands. Until then, imported ones wait here.
CREATE TABLE IF NOT EXISTS indexers (
	id             INTEGER PRIMARY KEY AUTOINCREMENT,
	name           TEXT NOT NULL,
	protocol       TEXT NOT NULL, -- usenet or torrent
	kind           TEXT NOT NULL, -- newznab, torznab, or the other app's name for it
	url            TEXT NOT NULL DEFAULT '',
	api_path       TEXT NOT NULL DEFAULT '',
	api_key        TEXT NOT NULL DEFAULT '',
	categories     TEXT NOT NULL DEFAULT '[]',
	enable_rss     INTEGER NOT NULL DEFAULT 1,
	enable_search  INTEGER NOT NULL DEFAULT 1,
	priority       INTEGER NOT NULL DEFAULT 25,
	settings       TEXT NOT NULL DEFAULT '{}', -- everything else, as the other app had it
	source         TEXT NOT NULL DEFAULT '',   -- radarr, sonarr… or '' when made here
	missing_secret INTEGER NOT NULL DEFAULT 0, -- a key or password couldn't be brought over
	UNIQUE (protocol, url, api_key)
);

-- Download clients other apps used (NZBGet, SABnzbd, qBittorrent…).
CREATE TABLE IF NOT EXISTS download_clients (
	id             INTEGER PRIMARY KEY AUTOINCREMENT,
	name           TEXT NOT NULL,
	kind           TEXT NOT NULL,
	protocol       TEXT NOT NULL,
	host           TEXT NOT NULL DEFAULT '',
	port           INTEGER NOT NULL DEFAULT 0,
	use_tls        INTEGER NOT NULL DEFAULT 0,
	url_base       TEXT NOT NULL DEFAULT '',
	username       TEXT NOT NULL DEFAULT '',
	password       TEXT NOT NULL DEFAULT '',
	category       TEXT NOT NULL DEFAULT '',
	priority       INTEGER NOT NULL DEFAULT 1,
	enabled        INTEGER NOT NULL DEFAULT 1,
	settings       TEXT NOT NULL DEFAULT '{}',
	source         TEXT NOT NULL DEFAULT '',
	missing_secret INTEGER NOT NULL DEFAULT 0,
	UNIQUE (kind, host, port, category)
);

-- Usenet servers for Box Office's own downloader.
CREATE TABLE IF NOT EXISTS usenet_servers (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	name        TEXT NOT NULL,
	host        TEXT NOT NULL,
	port        INTEGER NOT NULL DEFAULT 563,
	use_tls     INTEGER NOT NULL DEFAULT 1,
	username    TEXT NOT NULL DEFAULT '',
	password    TEXT NOT NULL DEFAULT '',
	connections INTEGER NOT NULL DEFAULT 8,
	level       INTEGER NOT NULL DEFAULT 0, -- 0 first; higher levels are backups
	optional    INTEGER NOT NULL DEFAULT 0,
	retention   INTEGER NOT NULL DEFAULT 0, -- days; 0 unknown
	enabled     INTEGER NOT NULL DEFAULT 1,
	settings    TEXT NOT NULL DEFAULT '{}',
	source      TEXT NOT NULL DEFAULT '',
	UNIQUE (host, port, username)
);

-- Releases not to grab again.
CREATE TABLE IF NOT EXISTS blocklist (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	kind         TEXT NOT NULL, -- movie or series
	title_id     BIGINT NOT NULL,
	source_title TEXT NOT NULL,
	quality      INTEGER NOT NULL DEFAULT 0,
	protocol     TEXT NOT NULL DEFAULT '',
	indexer      TEXT NOT NULL DEFAULT '',
	reason       TEXT NOT NULL DEFAULT '',
	at           BIGINT NOT NULL,
	source       TEXT NOT NULL DEFAULT '',
	UNIQUE (kind, title_id, source_title)
);

-- Settings brought over from other apps that Box Office keeps as they
-- were: naming, tags, delay profiles, notifications, lists and the rest.
-- Features read them as they land.
CREATE TABLE IF NOT EXISTS imported_settings (
	app         TEXT NOT NULL,
	section     TEXT NOT NULL,
	data        TEXT NOT NULL,
	imported_at BIGINT NOT NULL,
	PRIMARY KEY (app, section)
);

-- Box Office's own downloads: the queue, and once finished, the history.
-- The NZB itself is kept in the downloads folder, by id.
CREATE TABLE IF NOT EXISTS downloads (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	name         TEXT NOT NULL,
	status       TEXT NOT NULL DEFAULT 'queued', -- queued, downloading, paused, verifying, repairing, unpacking, importing, completed, failed
	kind         TEXT NOT NULL DEFAULT '',       -- movie or series, when it's for a title
	title_id     BIGINT NOT NULL DEFAULT 0,
	episode_ids  TEXT NOT NULL DEFAULT '[]',
	quality      INTEGER NOT NULL DEFAULT 0,
	indexer      TEXT NOT NULL DEFAULT '',
	source       TEXT NOT NULL DEFAULT '',       -- search, upload…
	password     TEXT NOT NULL DEFAULT '',
	size         BIGINT NOT NULL DEFAULT 0,
	done_bytes   BIGINT NOT NULL DEFAULT 0,
	failed_bytes BIGINT NOT NULL DEFAULT 0,
	done_files   TEXT NOT NULL DEFAULT '[]',     -- files of the NZB already fetched, by index
	position     INTEGER NOT NULL DEFAULT 0,
	folder       TEXT NOT NULL DEFAULT '',
	message      TEXT NOT NULL DEFAULT '',
	imported_to  TEXT NOT NULL DEFAULT '',
	quarantined  TEXT NOT NULL DEFAULT '',       -- where its files went when they looked unsafe
	added_at     BIGINT NOT NULL,
	started_at   BIGINT NOT NULL DEFAULT 0,
	finished_at  BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS downloads_status ON downloads (status, position);

-- Torrents Box Office downloads and seeds itself, by the download they're
-- for. A torrent outlives its download's place in the history: it seeds
-- from its own folder (under the downloads folder's _torrents) until it's
-- shared as much as asked, then its files go. The .torrent itself is kept
-- beside the NZBs, by download id.
CREATE TABLE IF NOT EXISTS torrents (
	download_id   BIGINT PRIMARY KEY,
	name          TEXT NOT NULL,
	info_hash     TEXT NOT NULL,
	magnet        TEXT NOT NULL DEFAULT '',  -- what it was added from, until its files are known
	folder        TEXT NOT NULL DEFAULT '',  -- its folder in _torrents
	size          BIGINT NOT NULL DEFAULT 0,
	indexer       TEXT NOT NULL DEFAULT '',
	private       INTEGER NOT NULL DEFAULT 0,
	state         TEXT NOT NULL DEFAULT 'downloading', -- downloading, seeding, done
	uploaded      BIGINT NOT NULL DEFAULT 0, -- bytes sent to others, all told
	downloaded    BIGINT NOT NULL DEFAULT 0,
	min_ratio     DOUBLE PRECISION NOT NULL DEFAULT 0, -- what the indexer asks it be shared to, if it asks
	min_seed_secs BIGINT NOT NULL DEFAULT 0,
	seeded_secs   BIGINT NOT NULL DEFAULT 0, -- time spent seeding, all told
	added_at      BIGINT NOT NULL,
	finished_at   BIGINT NOT NULL DEFAULT 0  -- when it stopped seeding
);

-- What Box Office tells people about: a download starting, a title arriving
-- in the library, a download that failed or looked unsafe. Matinee reads
-- them (GET /radarr/api/v3/boxoffice/notifications) and passes them on to
-- the people who asked for the title, and to admins. Data is the
-- notification as JSON; only the last few weeks are kept.
CREATE TABLE IF NOT EXISTS notifications (
	id   INTEGER PRIMARY KEY AUTOINCREMENT,
	at   BIGINT NOT NULL,
	data TEXT NOT NULL
);

-- When Box Office last searched the indexers for a movie or an episode, so
-- automatic searches for missing titles and upgrades take turns, and how
-- many searches in a row found nothing it could take, so those wait longer.
CREATE TABLE IF NOT EXISTS searched (
	kind   TEXT NOT NULL, -- movie or episode
	id     BIGINT NOT NULL,
	at     BIGINT NOT NULL,
	misses INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (kind, id)
);

-- How each indexer is doing: errors in a row and how long it rests after
-- them, the limits it reports for its API, and where RSS sync got to.
CREATE TABLE IF NOT EXISTS indexer_status (
	indexer_id    BIGINT PRIMARY KEY,
	failures      INTEGER NOT NULL DEFAULT 0,
	resting_until BIGINT NOT NULL DEFAULT 0,
	last_error    TEXT NOT NULL DEFAULT '',
	failed_at     BIGINT NOT NULL DEFAULT 0,
	api_max       INTEGER NOT NULL DEFAULT 0, -- as the indexer reports it, 0 if it doesn't
	grab_max      INTEGER NOT NULL DEFAULT 0,
	rss_guid      TEXT NOT NULL DEFAULT '',   -- the newest release RSS sync has seen
	rss_at        BIGINT NOT NULL DEFAULT 0,  -- and when it was posted
	rss_synced_at BIGINT NOT NULL DEFAULT 0
);

-- Each indexer's API calls and NZB downloads, by UTC day, to stay inside
-- its daily limits. auto counts the searches Box Office made by itself.
CREATE TABLE IF NOT EXISTS indexer_usage (
	indexer_id BIGINT NOT NULL,
	day        TEXT NOT NULL,
	queries    INTEGER NOT NULL DEFAULT 0,
	grabs      INTEGER NOT NULL DEFAULT 0,
	auto       INTEGER NOT NULL DEFAULT 0,
	errors     INTEGER NOT NULL DEFAULT 0, -- queries that failed
	answered   INTEGER NOT NULL DEFAULT 0, -- queries that were answered,
	answer_ms  BIGINT NOT NULL DEFAULT 0,  -- and how long those took in all
	PRIMARY KEY (indexer_id, day)
);

-- Upgrades Box Office grabbed by itself, by local day, for the monthly
-- limit on automatic upgrades.
CREATE TABLE IF NOT EXISTS auto_upgrades (
	day TEXT NOT NULL PRIMARY KEY,
	n   INTEGER NOT NULL DEFAULT 0
);

-- Bytes downloaded from each news server, by local day, for the monthly
-- data cap and block accounts.
CREATE TABLE IF NOT EXISTS data_usage (
	day       TEXT NOT NULL,
	server_id BIGINT NOT NULL,
	bytes     BIGINT NOT NULL DEFAULT 0,
	PRIMARY KEY (day, server_id)
);

-- Music, once it's turned on in Settings: artists from MusicBrainz and
-- their albums (MusicBrainz release groups).
CREATE TABLE IF NOT EXISTS artists (
	id             INTEGER PRIMARY KEY AUTOINCREMENT,
	mbid           TEXT NOT NULL UNIQUE,
	name           TEXT NOT NULL,
	sort_name      TEXT NOT NULL,
	type           TEXT NOT NULL DEFAULT '',
	country        TEXT NOT NULL DEFAULT '',
	disambiguation TEXT NOT NULL DEFAULT '',
	monitored      INTEGER NOT NULL DEFAULT 1,
	-- Which kinds of album new ones are watched for: JSON list such as
	-- ["Album"], ["Album","EP"]; "Album" means studio albums only.
	album_types    TEXT NOT NULL DEFAULT '["Album"]',
	root_folder    TEXT NOT NULL,
	path           TEXT NOT NULL,
	added_at       BIGINT NOT NULL,
	refreshed_at   BIGINT NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS albums (
	id              INTEGER PRIMARY KEY AUTOINCREMENT,
	artist_id       BIGINT NOT NULL REFERENCES artists(id) ON DELETE CASCADE,
	mbid            TEXT NOT NULL UNIQUE,
	title           TEXT NOT NULL,
	type            TEXT NOT NULL DEFAULT '',
	secondary_types TEXT NOT NULL DEFAULT '[]', -- JSON list
	released        TEXT NOT NULL DEFAULT '',   -- YYYY, YYYY-MM or YYYY-MM-DD
	monitored       INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS albums_artist ON albums (artist_id);

-- Books, for ebooks and audiobooks alike, once either is turned on in
-- Settings: authors from Open Library and their books (Open Library
-- works). Each book can be wanted as an ebook, an audiobook, or both.
CREATE TABLE IF NOT EXISTS authors (
	id             INTEGER PRIMARY KEY AUTOINCREMENT,
	ol_key         TEXT NOT NULL UNIQUE,
	name           TEXT NOT NULL,
	sort_name      TEXT NOT NULL,
	born           TEXT NOT NULL DEFAULT '',
	died           TEXT NOT NULL DEFAULT '',
	bio            TEXT NOT NULL DEFAULT '',
	-- Whether books that come out from now on are wanted in each format.
	new_ebooks     INTEGER NOT NULL DEFAULT 0,
	new_audiobooks INTEGER NOT NULL DEFAULT 0,
	locked         INTEGER NOT NULL DEFAULT 0, -- Do not touch: Box Office never searches for or changes these books' files
	added_at       BIGINT NOT NULL,
	refreshed_at   BIGINT NOT NULL DEFAULT 0,
	photo          TEXT NOT NULL DEFAULT '',   -- a picture of the author, from Open Library or Wikimedia Commons
	wikidata       TEXT NOT NULL DEFAULT '',   -- the author's Wikidata item, Q892
	details_at     BIGINT NOT NULL DEFAULT 0   -- when the photo and series were last looked up
);

CREATE TABLE IF NOT EXISTS books (
	id             INTEGER PRIMARY KEY AUTOINCREMENT,
	author_id      BIGINT NOT NULL REFERENCES authors(id) ON DELETE CASCADE,
	ol_key         TEXT NOT NULL UNIQUE,
	title          TEXT NOT NULL,
	subtitle       TEXT NOT NULL DEFAULT '',
	year           INTEGER NOT NULL DEFAULT 0,
	cover_id       BIGINT NOT NULL DEFAULT 0,
	editions       INTEGER NOT NULL DEFAULT 0,
	want_ebook     INTEGER NOT NULL DEFAULT 0,
	want_audiobook INTEGER NOT NULL DEFAULT 0,
	series         TEXT NOT NULL DEFAULT '',   -- the series or collection it's part of, The Lord of the Rings
	series_pos     TEXT NOT NULL DEFAULT '',   -- its place in it: 1, 2, 1-3 for an omnibus, or blank
	-- The audiobook's details: from Audible's catalogue and Audnexus, and
	-- from the copy on disk.
	asin           TEXT NOT NULL DEFAULT '',   -- Audible's id for the audiobook, B002V0QK4C
	narrators      TEXT NOT NULL DEFAULT '',   -- who reads it, one per line
	runtime_min    INTEGER NOT NULL DEFAULT 0, -- how long it runs, in minutes
	abridged       INTEGER NOT NULL DEFAULT 0,
	audio_at       BIGINT NOT NULL DEFAULT 0,  -- when those were last looked up
	disk_seconds   BIGINT NOT NULL DEFAULT 0,  -- how long the copy on disk runs
	disk_size      BIGINT NOT NULL DEFAULT 0   -- the copy's size when it was timed, to time it again when it changes
);
CREATE INDEX IF NOT EXISTS books_author ON books (author_id);

-- Games, once they're turned on in Settings: each system's folder found in
-- a games root folder, and the games in it, checked against MAME's list or
-- No-Intro's. Box Office only reads these files: it never changes, moves
-- or deletes them.
CREATE TABLE IF NOT EXISTS game_systems (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	system      TEXT NOT NULL,              -- mame, snes, ...
	path        TEXT NOT NULL UNIQUE,
	root_folder TEXT NOT NULL,
	locked      INTEGER NOT NULL DEFAULT 0, -- Do not touch: not looked at again until it's turned off
	format      TEXT NOT NULL DEFAULT '',   -- MAME: non-merged, split or merged
	list        TEXT NOT NULL DEFAULT '',   -- the list games were checked against: MAME 0.289, or No-Intro's date
	support     INTEGER NOT NULL DEFAULT 0, -- MAME: BIOS and device sets, which aren't games
	note        TEXT NOT NULL DEFAULT '',   -- why the last check couldn't finish
	added_at    BIGINT NOT NULL,
	checked_at  BIGINT NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS games (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	system_id    BIGINT NOT NULL REFERENCES game_systems(id) ON DELETE CASCADE,
	name         TEXT NOT NULL,              -- MAME's short name (pacman), or the name in No-Intro's list
	title        TEXT NOT NULL,
	parent       TEXT NOT NULL DEFAULT '',   -- what it's grouped under: MAME's parent set, or the console game's title
	parent_title TEXT NOT NULL DEFAULT '',
	year         TEXT NOT NULL DEFAULT '',
	maker        TEXT NOT NULL DEFAULT '',
	players      INTEGER NOT NULL DEFAULT 0,
	genre        TEXT NOT NULL DEFAULT '',
	path         TEXT NOT NULL,              -- its file: for a clone in a merged set, its parent's
	in_parent    INTEGER NOT NULL DEFAULT 0,
	size         BIGINT NOT NULL DEFAULT 0,
	mtime        BIGINT NOT NULL DEFAULT 0,
	crc          TEXT NOT NULL DEFAULT '',   -- consoles: the CRC that matched, so an unchanged file isn't read again
	serial       TEXT NOT NULL DEFAULT '',   -- discs and downloads: the serial or title ID read from the game
	status       TEXT NOT NULL DEFAULT '',   -- complete, identified, missing, wrong, bios, unknown or unreadable
	problems     TEXT NOT NULL DEFAULT '[]', -- JSON list of {kind, name}
	art          TEXT NOT NULL DEFAULT '',   -- the name libretro's thumbnails have it under
	added_at     BIGINT NOT NULL
);
CREATE INDEX IF NOT EXISTS games_system ON games (system_id);

-- Games wanted: picked from a system's list (No-Intro's or MAME's) to be
-- searched for and downloaded. A want is forgotten once a check finds the
-- game in its system's folder.
CREATE TABLE IF NOT EXISTS game_wants (
	id       INTEGER PRIMARY KEY AUTOINCREMENT,
	system   TEXT NOT NULL,              -- mame, snes, ...
	name     TEXT NOT NULL,              -- the version wanted: its name in No-Intro's list, or MAME's set name
	title    TEXT NOT NULL,
	grp      TEXT NOT NULL DEFAULT '',   -- consoles: the title's letters and digits, so any version of it counts
	year     TEXT NOT NULL DEFAULT '',
	maker    TEXT NOT NULL DEFAULT '',
	crc      TEXT NOT NULL DEFAULT '',   -- consoles: the version's CRC
	serial   TEXT NOT NULL DEFAULT '',   -- discs and downloads: the version's serial or title ID
	size     BIGINT NOT NULL DEFAULT 0,  -- consoles: the version's file size
	art      TEXT NOT NULL DEFAULT '',   -- the name libretro's thumbnails have it under
	got_at   BIGINT NOT NULL DEFAULT 0,  -- when a download of it was moved in, before a check has seen it
	added_at BIGINT NOT NULL,
	UNIQUE (system, name)
);

-- Home videos and photos, once they're turned on in Settings: every photo
-- and video found in a home media root folder, with what Box Office read
-- from it. Box Office only reads these files; the one change it makes is
-- moving a duplicate into the root folder's .recycle folder when asked.
CREATE TABLE IF NOT EXISTS home_items (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	root_folder TEXT NOT NULL,
	path        TEXT NOT NULL UNIQUE,
	kind        TEXT NOT NULL,                       -- photo or video
	size        BIGINT NOT NULL DEFAULT 0,
	mtime       BIGINT NOT NULL DEFAULT 0,
	taken_at    BIGINT NOT NULL DEFAULT 0,           -- the clock time it was taken, as Unix seconds read as UTC
	taken_from  TEXT NOT NULL DEFAULT '',            -- where that came from: camera, video, name or file
	width       INTEGER NOT NULL DEFAULT 0,
	height      INTEGER NOT NULL DEFAULT 0,
	duration    DOUBLE PRECISION NOT NULL DEFAULT 0, -- videos: seconds
	make        TEXT NOT NULL DEFAULT '',
	model       TEXT NOT NULL DEFAULT '',
	lat         DOUBLE PRECISION NOT NULL DEFAULT 0,
	lon         DOUBLE PRECISION NOT NULL DEFAULT 0,
	has_gps     INTEGER NOT NULL DEFAULT 0,
	place       TEXT NOT NULL DEFAULT '',            -- the nearest town, such as "Lisbon, Portugal"
	orientation INTEGER NOT NULL DEFAULT 0,          -- photos: EXIF orientation, 1-8
	sum         TEXT NOT NULL DEFAULT '',            -- a fingerprint of the file's bytes, for exact copies
	look        TEXT NOT NULL DEFAULT '',            -- photos: a difference hash of the picture, for look-alikes
	thumb       INTEGER NOT NULL DEFAULT 0,          -- 1 once its thumbnail is made, -1 when it couldn't be
	added_at    BIGINT NOT NULL
);
CREATE INDEX IF NOT EXISTS home_items_taken ON home_items (taken_at);
CREATE INDEX IF NOT EXISTS home_items_sum ON home_items (sum);

-- Albums: ones Box Office makes from photos taken together (event), and
-- ones people make themselves (own). An event's name is empty until
-- someone names it; the page shows its place and dates instead.
CREATE TABLE IF NOT EXISTS home_albums (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	kind       TEXT NOT NULL,                -- event or own
	name       TEXT NOT NULL DEFAULT '',
	place      TEXT NOT NULL DEFAULT '',
	start_at   BIGINT NOT NULL DEFAULT 0,
	end_at     BIGINT NOT NULL DEFAULT 0,
	cover_id   BIGINT NOT NULL DEFAULT 0,
	hidden     INTEGER NOT NULL DEFAULT 0,   -- events: put away, and not made again
	created_at BIGINT NOT NULL
);

CREATE TABLE IF NOT EXISTS home_album_items (
	album_id BIGINT NOT NULL REFERENCES home_albums(id) ON DELETE CASCADE,
	item_id  BIGINT NOT NULL REFERENCES home_items(id) ON DELETE CASCADE,
	added_at BIGINT NOT NULL,
	PRIMARY KEY (album_id, item_id)
);
CREATE INDEX IF NOT EXISTS home_album_items_item ON home_album_items (item_id);

-- The request site: the people who use it, what they ask for, and the
-- problems they report. Members are not admins: they sign in to the
-- request site only, never to the admin UI, and have their own sessions.
CREATE TABLE IF NOT EXISTS members (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	username      TEXT NOT NULL UNIQUE, -- lowercased
	display_name  TEXT NOT NULL DEFAULT '',
	password_hash TEXT NOT NULL DEFAULT '', -- empty for Matinee accounts
	source        TEXT NOT NULL DEFAULT 'local', -- local, matinee or sso
	auto_approve  TEXT NOT NULL DEFAULT '', -- '' follows Settings, or on or off
	quota_movies  INTEGER NOT NULL DEFAULT -1, -- a week; -1 follows Settings, 0 is no limit
	quota_shows   INTEGER NOT NULL DEFAULT -1,
	disabled      INTEGER NOT NULL DEFAULT 0,
	created_at    BIGINT NOT NULL,
	seen_at       BIGINT NOT NULL DEFAULT 0,
	language      TEXT NOT NULL DEFAULT '', -- '' follows the browser
	subject       TEXT NOT NULL DEFAULT '' -- the single sign-on provider's id for an sso account
);

CREATE TABLE IF NOT EXISTS member_sessions (
	token_hash TEXT PRIMARY KEY,
	member_id  BIGINT NOT NULL REFERENCES members(id) ON DELETE CASCADE,
	expires_at BIGINT NOT NULL
);

CREATE TABLE IF NOT EXISTS requests (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	member_id  BIGINT NOT NULL REFERENCES members(id) ON DELETE CASCADE,
	kind       TEXT NOT NULL, -- movie or series
	tmdb_id    BIGINT NOT NULL,
	title      TEXT NOT NULL,
	year       INTEGER NOT NULL DEFAULT 0,
	poster     TEXT NOT NULL DEFAULT '',
	status     TEXT NOT NULL DEFAULT 'pending', -- pending, approved, declined
	note       TEXT NOT NULL DEFAULT '', -- from the person asking
	reply      TEXT NOT NULL DEFAULT '', -- from the admin, such as why it was declined
	created_at BIGINT NOT NULL,
	decided_at BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS requests_member ON requests (member_id, created_at);
CREATE INDEX IF NOT EXISTS requests_title ON requests (kind, tmdb_id);

CREATE TABLE IF NOT EXISTS issues (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	member_id   BIGINT NOT NULL REFERENCES members(id) ON DELETE CASCADE,
	kind        TEXT NOT NULL, -- movie or series
	tmdb_id     BIGINT NOT NULL,
	title       TEXT NOT NULL,
	year        INTEGER NOT NULL DEFAULT 0,
	poster      TEXT NOT NULL DEFAULT '',
	season      INTEGER NOT NULL DEFAULT 0, -- 0 for a movie or the whole show
	episode     INTEGER NOT NULL DEFAULT 0,
	problem     TEXT NOT NULL, -- wont_play, wrong_title, picture, sound, subtitles, other
	message     TEXT NOT NULL DEFAULT '',
	status      TEXT NOT NULL DEFAULT 'open', -- open or resolved
	reply       TEXT NOT NULL DEFAULT '',
	created_at  BIGINT NOT NULL,
	resolved_at BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS issues_status ON issues (status, created_at);

-- Ebooks sent to e-readers by email (Settings → Send to e-readers), so a
-- book goes to each reader once and the admin can see what went where.
CREATE TABLE IF NOT EXISTS ereader_sends (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	device_id   TEXT NOT NULL,
	device_name TEXT NOT NULL DEFAULT '',
	book_id     BIGINT NOT NULL DEFAULT 0, -- 0 for a test
	title       TEXT NOT NULL DEFAULT '',
	auto        INTEGER NOT NULL DEFAULT 0, -- sent on its own after a download
	error       TEXT NOT NULL DEFAULT '', -- why it couldn't go, if it didn't
	sent_at     BIGINT NOT NULL
);
CREATE INDEX IF NOT EXISTS ereader_sends_book ON ereader_sends (device_id, book_id);

-- Problem files: what a fix on the Problem files page did, so it can be
-- put back. A fix that sets originals aside waits for the admin to delete
-- them for good or put them back; nothing it set aside is ever deleted
-- without that.
CREATE TABLE IF NOT EXISTS problem_fixes (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	action     TEXT NOT NULL, -- rename, set_aside, keep_one, convert, join, record, forget
	kind       TEXT NOT NULL DEFAULT '', -- the kind of problem it fixed: not_listed, leftover, duplicate…
	detail     TEXT NOT NULL DEFAULT '', -- what more the problem said, such as second_folder
	title      TEXT NOT NULL DEFAULT '', -- what it was about, for the list
	root       TEXT NOT NULL,
	state      TEXT NOT NULL DEFAULT 'waiting', -- waiting, done (originals deleted), undone (put back)
	created_at BIGINT NOT NULL,
	decided_at BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS problem_fixes_state ON problem_fixes (state, created_at);

CREATE TABLE IF NOT EXISTS problem_fix_files (
	fix_id BIGINT NOT NULL REFERENCES problem_fixes(id) ON DELETE CASCADE,
	role   TEXT NOT NULL, -- aside (an original, now in .recycle), moved (renamed or moved), made (a new file a fix wrote)
	src    TEXT NOT NULL, -- where it was
	dest   TEXT NOT NULL, -- where it is now
	size   BIGINT NOT NULL DEFAULT 0,
	-- The record it was, so putting it back restores it: media_files' kind and owner, or '' and 0.
	file_kind  TEXT NOT NULL DEFAULT '',
	file_owner BIGINT NOT NULL DEFAULT 0,
	quality    INTEGER NOT NULL DEFAULT 0,
	seq        INTEGER NOT NULL DEFAULT 0 -- the order it was done in, so it's put back last first
);
CREATE INDEX IF NOT EXISTS problem_fix_files_fix ON problem_fix_files (fix_id);

-- Releases Box Office would have grabbed by itself but held back because
-- they were posted only minutes ago (the minimum release age), so a broken
-- or fake upload can be taken down first. Once old enough they're judged
-- again, as RSS sync's releases are, and grabbed if still wanted. Not kept
-- in backups: they're minutes old.
CREATE TABLE IF NOT EXISTS held_releases (
	key     TEXT NOT NULL PRIMARY KEY, -- the release's key (indexer and GUID)
	title   TEXT NOT NULL,             -- the release name, for Settings
	data    TEXT NOT NULL,             -- the release, as JSON
	due_at  BIGINT NOT NULL,           -- when it's old enough
	held_at BIGINT NOT NULL
);
CREATE INDEX IF NOT EXISTS held_releases_due ON held_releases (due_at);

-- Replacements Box Office grabbed by itself, by local day, for the daily
-- limit on them: automatic upgrades, fixed releases (PROPER, REPACK) and
-- copies reported in Matinee. Each takes the place of a copy on disk, so
-- a burst of them can't eat the month's data cap.
CREATE TABLE IF NOT EXISTS regrabs (
	day TEXT NOT NULL PRIMARY KEY,
	n   INTEGER NOT NULL DEFAULT 0
);

-- Replacements that were turned down because the day's were used up. The
-- next day (or once the limit is raised) each is searched for again, oldest
-- first, and grabbed if it's still wanted. Not kept in backups.
CREATE TABLE IF NOT EXISTS regrab_waiting (
	key       TEXT NOT NULL PRIMARY KEY, -- kind, title and episodes
	subject   TEXT NOT NULL,             -- the movie or episodes, for Settings
	why       TEXT NOT NULL,             -- upgrade, fix or replace
	release   TEXT NOT NULL,             -- the release it would have grabbed
	data      TEXT NOT NULL,             -- what to search for again, as JSON
	waiting_since BIGINT NOT NULL
);
CREATE INDEX IF NOT EXISTS regrab_waiting_since ON regrab_waiting (waiting_since);

-- Subtitles for movie and episode files, one row per file and language
-- (Settings → Subtitles): found inside the file, already beside it,
-- downloaded by Box Office, or looked for and not found yet. Not kept in
-- backups: a restored server looks again, which only reads the library.
CREATE TABLE IF NOT EXISTS subtitles (
	file_id    BIGINT NOT NULL,          -- media_files id
	language   TEXT NOT NULL,            -- ISO 639-1, such as en
	state      TEXT NOT NULL,            -- embedded, on_disk, fetched, missing or waiting
	provider   TEXT NOT NULL DEFAULT '', -- where a downloaded one came from
	path       TEXT NOT NULL DEFAULT '', -- the file Box Office wrote
	release    TEXT NOT NULL DEFAULT '', -- the subtitle's release name
	matches_file INTEGER NOT NULL DEFAULT 0, -- made for this very file, so its timing fits
	sdh        INTEGER NOT NULL DEFAULT 0,
	tries      INTEGER NOT NULL DEFAULT 0, -- looks that found nothing
	note       TEXT NOT NULL DEFAULT '', -- why it's waiting, in words
	checked_at BIGINT NOT NULL,
	next_at    BIGINT NOT NULL DEFAULT 0, -- when to look again for a missing one
	PRIMARY KEY (file_id, language)
);
CREATE INDEX IF NOT EXISTS subtitles_next ON subtitles (state, next_at);

-- Subtitle lookups by local day and provider, for the daily limit. The
-- provider '' counts files looked up.
CREATE TABLE IF NOT EXISTS subtitle_usage (
	day       TEXT NOT NULL,
	provider  TEXT NOT NULL,
	searches  INTEGER NOT NULL DEFAULT 0,
	downloads INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (day, provider)
);

-- Lists followed from elsewhere (a TMDB list, a Trakt watchlist or list, a
-- Plex watchlist): what's on them is added here by itself, or waits to be
-- said yes to.
CREATE TABLE IF NOT EXISTS lists (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	name          TEXT NOT NULL,
	source        TEXT NOT NULL,              -- tmdb, trakt or plex
	address       TEXT NOT NULL,              -- as typed: the list's page or feed
	enabled       INTEGER NOT NULL DEFAULT 1,
	ask           INTEGER NOT NULL DEFAULT 0, -- titles wait for a yes
	search        INTEGER NOT NULL DEFAULT 1, -- look for a title once it's added
	movies        INTEGER NOT NULL DEFAULT 1,
	shows         INTEGER NOT NULL DEFAULT 1,
	movie_profile INTEGER NOT NULL DEFAULT 0, -- 0: the first profile
	movie_root    TEXT NOT NULL DEFAULT '',   -- '': the first root folder
	show_profile  INTEGER NOT NULL DEFAULT 0,
	show_root     TEXT NOT NULL DEFAULT '',
	checked_at    BIGINT NOT NULL DEFAULT 0,
	last_error    TEXT NOT NULL DEFAULT '',
	added_at      BIGINT NOT NULL
);

-- Every title a followed list has had, and what became of it, so one that
-- was removed here isn't added again.
CREATE TABLE IF NOT EXISTS list_items (
	list_id BIGINT NOT NULL,
	kind    TEXT NOT NULL,              -- movie or series
	tmdb_id BIGINT NOT NULL,
	title   TEXT NOT NULL,
	year    INTEGER NOT NULL DEFAULT 0,
	state   TEXT NOT NULL,              -- waiting, added, had, removed, skipped or failed
	note    TEXT NOT NULL DEFAULT '',   -- why adding it failed
	seen_at BIGINT NOT NULL,
	PRIMARY KEY (list_id, kind, tmdb_id)
);

-- What Matinee says was watched: for each movie and show, when anyone last
-- played it, how many people have played it, and how many have finished it
-- (a show: every episode it has). Each report from Matinee replaces the
-- last, so a title that isn't here hasn't been played. The clean-up rules
-- go by this.
CREATE TABLE IF NOT EXISTS watched (
	kind        TEXT NOT NULL,              -- movie or series
	title_id    BIGINT NOT NULL,
	last_played BIGINT NOT NULL DEFAULT 0,  -- by anyone
	viewers     INTEGER NOT NULL DEFAULT 0, -- people who have played any of it
	finished_by INTEGER NOT NULL DEFAULT 0, -- people who have finished it
	finished_at BIGINT NOT NULL DEFAULT 0,  -- when the last of them did
	-- A show: the latest episode anyone has started, specials left out;
	-- 0 and 0 when Matinee doesn't say. Space saver goes by it.
	furthest_season  INTEGER NOT NULL DEFAULT 0,
	furthest_episode INTEGER NOT NULL DEFAULT 0,
	-- A show: the latest episode everyone who has played any of it has
	-- finished, specials left out; 0 and 0 when there's none, or Matinee
	-- doesn't say. Removing watched episodes goes by it.
	all_finished_season  INTEGER NOT NULL DEFAULT 0,
	all_finished_episode INTEGER NOT NULL DEFAULT 0,
	report      BIGINT NOT NULL,            -- the report it came in
	PRIMARY KEY (kind, title_id)
);

-- Clean-up rules: which watched (or never watched) titles leave the
-- library. A rule only lists titles as leaving soon, for an admin to
-- delete or keep, unless auto says it deletes them itself once their days
-- on the list are up. Rules go by what Matinee says was watched.
CREATE TABLE IF NOT EXISTS cleanup_rules (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	name       TEXT NOT NULL,
	kind       TEXT NOT NULL,              -- movie or series
	watched    TEXT NOT NULL,              -- everyone (who started it finished it), anyone (finished it), nobody (played it)
	days       INTEGER NOT NULL,           -- quiet for this long: since the last play, or since it was added for nobody
	ended_only INTEGER NOT NULL DEFAULT 1, -- shows: only ones that have ended
	grace_days INTEGER NOT NULL DEFAULT 14, -- days on the leaving soon list before it can go
	auto       INTEGER NOT NULL DEFAULT 0, -- deletes by itself once those days are up
	enabled    INTEGER NOT NULL DEFAULT 1,
	checked_at BIGINT NOT NULL DEFAULT 0,
	waiting    TEXT NOT NULL DEFAULT '',   -- why it didn't run last time: report (no recent one), plays (Matinee reports none)
	created_at BIGINT NOT NULL
);

-- Titles leaving soon: what a rule found, when it can go, and the files
-- and bytes it had on disk when it was listed. Only that is ever deleted.
CREATE TABLE IF NOT EXISTS cleanup_items (
	id        INTEGER PRIMARY KEY AUTOINCREMENT,
	rule_id   BIGINT NOT NULL REFERENCES cleanup_rules(id) ON DELETE CASCADE,
	kind      TEXT NOT NULL,
	title_id  BIGINT NOT NULL,
	files     INTEGER NOT NULL DEFAULT 0,
	size      BIGINT NOT NULL DEFAULT 0,
	listed_at BIGINT NOT NULL,
	leaves_at BIGINT NOT NULL,
	problem   TEXT NOT NULL DEFAULT '',    -- why it couldn't be deleted
	UNIQUE (kind, title_id)
);

-- Titles an admin said to keep: no clean-up rule lists them again.
CREATE TABLE IF NOT EXISTS cleanup_kept (
	kind     TEXT NOT NULL,
	title_id BIGINT NOT NULL,
	kept_at  BIGINT NOT NULL,
	PRIMARY KEY (kind, title_id)
);

-- Browsers and phones that asked for push notifications (internal/push).
-- member_id is 0 for an admin's device, or the request-site member whose
-- device it is. topics is what an admin's device wants to hear about.
CREATE TABLE IF NOT EXISTS push_devices (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	endpoint   TEXT NOT NULL UNIQUE,
	p256dh     TEXT NOT NULL,
	auth       TEXT NOT NULL,
	member_id  BIGINT NOT NULL DEFAULT 0,
	topics     TEXT NOT NULL DEFAULT '',
	name       TEXT NOT NULL DEFAULT '',
	created_at BIGINT NOT NULL
);
CREATE INDEX IF NOT EXISTS push_devices_member ON push_devices (member_id);

-- Passkeys people sign in with: the admin's (member_id 0) and request-site
-- members'. host is the host name one was made at, the only one it works at.
CREATE TABLE IF NOT EXISTS passkeys (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	credential TEXT NOT NULL UNIQUE,
	public_key TEXT NOT NULL,
	alg        INTEGER NOT NULL,
	sign_count BIGINT NOT NULL DEFAULT 0,
	host       TEXT NOT NULL,
	member_id  BIGINT NOT NULL DEFAULT 0,
	name       TEXT NOT NULL DEFAULT '',
	created_at BIGINT NOT NULL,
	used_at    BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS passkeys_member ON passkeys (member_id);

-- Titles being moved to another root folder (a new drive, say), one row
-- each, worked through in order in the background (package relocate). A
-- title is copied and checked before its folder is switched, and only then
-- is the original removed; state says how far it got, so a restart carries
-- on. Not kept in backups.
CREATE TABLE IF NOT EXISTS title_moves (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	kind        TEXT NOT NULL,             -- movie or series
	title_id    BIGINT NOT NULL,
	title       TEXT NOT NULL,             -- for the list
	from_root   TEXT NOT NULL,
	from_path   TEXT NOT NULL,             -- its folder when it was picked
	to_root     TEXT NOT NULL,
	to_path     TEXT NOT NULL DEFAULT '',  -- its new folder, once it starts
	files       INTEGER NOT NULL DEFAULT 0,
	size        BIGINT NOT NULL DEFAULT 0,
	state       TEXT NOT NULL DEFAULT 'waiting', -- waiting, copying, copied, switched, done, failed, skipped, cancelled
	manifest    TEXT NOT NULL DEFAULT '',  -- JSON: the files copied, their sizes and checksums
	note        TEXT NOT NULL DEFAULT '',
	tries       INTEGER NOT NULL DEFAULT 0,
	created_at  BIGINT NOT NULL,
	started_at  BIGINT NOT NULL DEFAULT 0,
	finished_at BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS title_moves_state ON title_moves (state, id);

-- PlayOn Cloud recordings (package playon): each one PlayOn has finished
-- recording for the linked account, and what Box Office did with it. A
-- recording is downloaded once, then filed through Import files; the row
-- stays so it isn't downloaded again while PlayOn still lists it.
CREATE TABLE IF NOT EXISTS playon_recordings (
	id         BIGINT PRIMARY KEY,           -- PlayOn's id
	name       TEXT NOT NULL,                -- as PlayOn names it
	series     TEXT NOT NULL DEFAULT '',
	season     INTEGER NOT NULL DEFAULT 0,
	episode    INTEGER NOT NULL DEFAULT 0,
	year       INTEGER NOT NULL DEFAULT 0,
	provider   TEXT NOT NULL DEFAULT '',     -- the streaming service it was recorded from
	quality    INTEGER NOT NULL DEFAULT 0,   -- 1: 720p, 2: 1080p
	expires_at BIGINT NOT NULL DEFAULT 0,    -- when PlayOn deletes it
	state      TEXT NOT NULL DEFAULT 'new',  -- new, downloading, filed, check, failed, skipped, expired
	note       TEXT NOT NULL DEFAULT '',
	filed_to   TEXT NOT NULL DEFAULT '',
	size       BIGINT NOT NULL DEFAULT 0,
	tries      INTEGER NOT NULL DEFAULT 0,
	seen_at    BIGINT NOT NULL,              -- first listed by PlayOn
	done_at    BIGINT NOT NULL DEFAULT 0
);
