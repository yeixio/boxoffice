// The Box Office API, as the web UI uses it. The session cookie signs in;
// every change goes as JSON, which the server requires from a browser.

export class ApiError extends Error {
  // data is the whole answer, for the few callers that read more than
  // its message.
  constructor(public status: number, message: string, public data?: unknown) {
    super(message)
  }
}

// Told when the server says nobody is signed in any more (the session ran
// out, or the password changed elsewhere), so the app can show sign-in.
let signedOut: () => void = () => {}
export const onSignedOut = (fn: () => void) => {
  signedOut = fn
}
// Signing in answers 401 for a wrong password; that isn't a session ending.
const signingIn = (path: string) => path === '/login' || path === '/setup' || path === '/logout' || path === '/passkeys/login'

export async function api<T>(method: string, path: string, body?: unknown): Promise<T> {
  const init: RequestInit = { method, headers: { Accept: 'application/json', 'X-Requested-With': 'boxoffice' }, credentials: 'same-origin' }
  if (body instanceof Blob) {
    init.body = body
  } else if (body !== undefined) {
    ;(init.headers as Record<string, string>)['Content-Type'] = 'application/json'
    init.body = JSON.stringify(body)
  }
  const res = await fetch('/api/v1' + path, init)
  if (res.status === 204) return undefined as T
  const text = await res.text()
  let data: unknown = undefined
  try {
    data = text ? JSON.parse(text) : undefined
  } catch {
    // not JSON
  }
  if (!res.ok) {
    if (res.status === 401 && !signingIn(path)) signedOut()
    const msg = (data as { error?: string } | undefined)?.error ?? `Box Office answered ${res.status}`
    throw new ApiError(res.status, msg, data)
  }
  return data as T
}

export const get = <T>(path: string) => api<T>('GET', path)
export const post = <T>(path: string, body?: unknown) => api<T>('POST', path, body ?? {})
export const put = <T>(path: string, body: unknown) => api<T>('PUT', path, body)
export const patch = <T>(path: string, body: unknown) => api<T>('PATCH', path, body)
export const del = (path: string) => api<void>('DELETE', path)

// ---- types, as the server sends them ----

export type User = { id: number; username: string; language?: string }
// movedIn is set once an admin has finished moving in from the old apps.
// sso is the single sign-on provider's name, when the sign-in page offers it.
export type Status = { setup: boolean; version: string; user?: User; movedIn?: boolean; sso?: string; passkeys?: boolean }

// preRelease is a copy made before the film came out: a cam or a screener.
export type Quality = { id: number; name: string; source: string; resolution: number; preRelease?: boolean }
// locked is the Do not touch profile, which is never picked for a new title on its own.
// SizeLimit is the least and most megabytes a minute a copy may be; 0 is no
// limit.
export type SizeLimit = { min: number; max: number }
export type ProfileSizes = { h264: SizeLimit; hevc: SizeLimit; av1: SizeLimit }
export type Profile = { id: number; name: string; allowed: number[]; cutoff: number; upgrade: boolean; locked?: boolean; sizes?: ProfileSizes; prefs?: ProfilePrefs }
// Words and release groups a profile prefers, avoids or never takes, and
// the ready-made lists (presets) it has turned on.
export type ProfilePrefs = { presets?: string[]; prefer?: string[]; avoid?: string[]; never?: string[] }
export type ProfilePreset = { id: string; prefer?: string[]; avoid?: string[] }
// titles counts the titles filed under it; it can't be removed while there are any.
export type RootFolder = { id: number; kind: RootKind; path: string; freeSpace: number; accessible: boolean; titles: number }

// FileMedia is what the quality check found inside a file.
export type FileMedia = {
  width: number
  height: number
  videoCodec?: string
  bitDepth?: number
  hdr?: string
  audioCodec?: string
  channels?: number
  bitrate?: number
  duration?: number
  error?: string
}
// guessed is the quality a file had before the quality check corrected it.
// edition is the cut a movie's copy is, from its name or, with
// editionByLength, a guess from how long it runs.
export type MediaFile = {
  id: number
  path: string
  size: number
  quality: number
  addedAt: string
  media?: FileMedia
  guessed?: number
  edition?: string
  // Where the edition was told from; length is a guess.
  editionFrom?: 'name' | 'release' | 'file' | 'length'
  editionByLength?: boolean
  // Its subtitles in each language wanted, while subtitles are on.
  subtitles?: FileSubtitle[]
}

// A file's subtitles in one language (Settings → Subtitles): inside it,
// beside it, downloaded, looked for and not found yet, waiting on a
// provider, or not looked at yet.
export type SubtitleState = 'embedded' | 'on_disk' | 'fetched' | 'missing' | 'waiting' | 'pending'
export type FileSubtitle = {
  language: string
  state: SubtitleState
  provider?: string
  release?: string
  matchesFile?: boolean
  sdh?: boolean
  tries?: number
  note?: string
  checkedAt?: string
  nextAt?: string
}

export type PlayOnState = 'new' | 'downloading' | 'filed' | 'check' | 'failed' | 'skipped' | 'expired'

export type PlayOnRecording = {
  id: number
  name: string
  series?: string
  season?: number
  episode?: number
  year?: number
  provider?: string
  quality?: number
  expires?: string
  state: PlayOnState
  note?: string
  filedTo?: string
  size?: number
  tries?: number
  seenAt: string
  doneAt?: string
}

export type PlayOnSettings = {
  config: { on: boolean; email: string; hasPassword: boolean }
  status: {
    running: boolean
    checkedAt?: string
    nextAt?: string
    error?: string
    paused?: string
    recording: number
    current?: { id: number; name: string; done: number; total: number }
  }
  recordings: PlayOnRecording[]
  counts: Partial<Record<PlayOnState, number>>
  expiring: number
}

export type SubtitleSettings = {
  config: {
    on: boolean
    languages: string[]
    preferSdh: boolean
    dailyLimit: number
    podnapisi: boolean
    openSubtitles: { username: string; hasApiKey: boolean; hasPassword: boolean }
  }
  status: {
    running: boolean
    done: number
    error?: string
    ffprobe: boolean
    counts: { files: number; complete: number; missing: number; waiting: number; pending: number; fetched: number }
    today: { looked: number; limit: number; providers: Record<string, { searches: number; downloads: number; usedUp?: boolean }> }
    recent: { kind: 'movie' | 'series'; titleId: number; title: string; season?: number; episode?: number; language: string; provider: string; at: string }[]
  }
  languages: { code: string; name: string }[]
  suggested: string[]
}

export type QualityCheckState = {
  status: { running: boolean; done: number; ffprobe: boolean; error?: string; files: number; checked: number; unreadable: number; unknown: number }
  corrections: { fileId: number; kind: 'movie' | 'series'; titleId: number; title: string; path: string; was: number; now: number; media: FileMedia; at: string }[]
  more: number
}

export type Movie = {
  id: number
  tmdbId: number
  imdbId?: string
  title: string
  sortTitle?: string
  year?: number
  overview?: string
  poster?: string
  backdrop?: string
  runtime?: number
  status?: string
  inCinemas?: string
  digitalRelease?: string
  physicalRelease?: string
  // Out of 10, from TMDB or brought from Radarr.
  rating?: number
  monitored: boolean
  profileId: number
  autoUpgrade?: '' | 'on' | 'off'
  rootFolder: string
  path: string
  addedAt: string
  file?: MediaFile
  // A second copy kept at another quality: its profile (0 or unset for
  // none), the movie root folder it goes in ("" for next to the first
  // copy), and the copy once it's there.
  secondProfileId?: number
  secondRoot?: string
  second?: MediaFile
  // Other cuts kept next to its copy.
  editions?: MediaFile[]
  // The edition its copy should be, once one was asked for in its place.
  wantedEdition?: string
  reported?: Reported
}

// A problem someone reported in Matinee with a movie's or an episode's
// copy: Box Office blocked the bad copy's release and is getting another.
export type Reported = {
  kind: 'movie' | 'episode'
  ownerId: number
  problem: 'wrong' | 'language' | 'video' | 'audio'
  // The language (ISO 639-1) its sound should be in, for language.
  language?: string
  reportedBy?: string
  note?: string
  updatedAt: string
}

export type Season = { number: number; monitored: boolean }
export type Series = {
  id: number
  tmdbId: number
  tvdbId?: number
  title: string
  year?: number
  overview?: string
  poster?: string
  backdrop?: string
  status?: string
  network?: string
  runtime?: number
  monitored: boolean
  profileId: number
  autoUpgrade?: '' | 'on' | 'off'
  // Space saver: fetch only this many episodes past the latest one watched; 0 is off.
  keepAhead: number
  // Whether episodes everyone watching has finished are removed: '' follows Settings.
  removeWatched?: '' | 'on' | 'off'
  // How its releases number episodes ('' is S02E05; absolute is anime's
  // "Show - 137"), and the sound wanted ('' is either).
  // How releases number its episodes: as aired, straight through, or by
  // one of TMDB's other episode orders (order:<id>).
  numbering?: '' | 'absolute' | `order:${string}`
  audio?: '' | 'dub' | 'sub'
  // Second copies of its episodes kept at another quality: their profile
  // (0 or unset for none) and the library folder they go in ("" for next
  // to the first copies).
  secondProfileId?: number
  secondRoot?: string
  rootFolder: string
  path: string
  addedAt: string
  seasons: Season[]
  episodeCount: number
  fileCount: number
  sortTitle?: string
  rating?: number
  sizeOnDisk: number
  lastAired?: string
  nextAiring?: string
}
export type Episode = {
  id: number
  seriesId: number
  season: number
  number: number
  title?: string
  overview?: string
  airDate?: string
  monitored: boolean
  // Held back by the show's space saver for now.
  held?: boolean
  file?: MediaFile
  // Its second copy, when the show keeps them.
  second?: MediaFile
  // Its season and number in the episode order chosen for the show's
  // releases.
  place?: { season: number; number: number }
}

// One of the other orders TMDB lists a show's episodes in.
export type EpisodeOrder = { id: string; name: string; kind: number; seasons: number; episodes: number }

export type LookupMovie = Omit<Movie, 'id' | 'monitored' | 'profileId' | 'rootFolder' | 'path' | 'addedAt'> & { id?: number }
export type LookupShow = {
  id?: number
  tmdbId: number
  tvdbId?: number
  title: string
  year?: number
  overview?: string
  poster?: string
  backdrop?: string
  rating?: number
  network?: string
  status?: string
  seasons?: { number: number; episodes: number }[]
}

export type Upcoming = {
  kind: 'movie' | 'episode'
  release: 'cinemas' | 'digital' | 'physical' | 'airs'
  date: string
  title: string
  year?: number
  movieId?: number
  seriesId?: number
  show?: string
  season?: number
  episode?: number
  poster?: string
  hasFile: boolean
}

export type AutoSearch = {
  settings: { enabled: boolean; perDay: number; rss: boolean; rssMinutes: number; upgrades: boolean; upgradesPerMonth: number; replaceSameQuality: boolean; propers: boolean; minAgeMinutes: number; regrabsPerDay: number; searchOrder: 'priority' | 'turns'; early: 'cutoff' | 'any' | 'off' }
  missing: number
  upgrades: number
  upgradesThisMonth: number
  paused?: string
  rssPaused?: string
  cap?: string
  last?: Job
  lastRss?: { at: string; releases: number; grabbed?: string[]; problems?: string[]; skipped?: string }
  // New releases held back until they're old enough to grab by themselves.
  held?: { key: string; title: string; dueAt: string; heldAt: string }[]
  // Replacements of copies on disk grabbed by Box Office itself today, and
  // those waiting for a day with room (why: upgrade, fix or replace).
  regrabsToday: number
  regrabsWaiting?: { key: string; subject: string; why: 'upgrade' | 'fix' | 'replace'; release: string; since: string }[]
}
export type Job = { id: number; kind: string; subject: string; status: string; message?: string; createdAt: string; startedAt?: string; finishedAt?: string }

// ShowDefaults say which seasons a new show watches when nobody picks.
export type ShowDefaults = { monitor: string; recent: number }

// A kind of media beyond movies and TV that an admin can turn on.
export type MediaTypeKey = 'music' | 'audiobook' | 'ebook' | 'comic' | 'game' | 'home'
export type MediaType = { key: MediaTypeKey; name: string; summary: string; replaces?: string; enabled: boolean; suggested: string[] }
export type RootKind = 'movie' | 'series' | MediaTypeKey
export type Settings = { apiKey: string; apiKeyFromEnv: boolean; hasTmdbKey: boolean; tmdbKeyFromEnv: boolean; tmdbKeyBuiltIn: boolean; hasOmdbKey: boolean; omdbKeyFromEnv: boolean; mediaTypes: MediaType[] }

export type BackupRemote = {
  kind: '' | 'folder' | 's3'
  folder?: string
  endpoint?: string
  region?: string
  bucket?: string
  prefix?: string
  accessKey?: string
  hasSecret?: boolean
  pathStyle?: boolean
}
export type BackupSettings = { everyHours: number; keep: number; hasPassphrase: boolean; remote: BackupRemote }
export type Backup = { name: string; reason: string; size: number; createdAt: string; encrypted: boolean; local: boolean; remote: boolean }
export type Backups = { settings: BackupSettings; backups: Backup[]; dir: string; remoteError?: string }

export type PathMap = { from: string; to: string }
export type MigrationApp = 'radarr' | 'sonarr' | 'lidarr' | 'readarr' | 'nzbget'
export type MigrationRequest = { app: MigrationApp; url: string; apiKey?: string; username?: string; password?: string; pathMap: PathMap[] }
export type Plan = {
  token: string
  app: MigrationApp
  appVersion: string
  url: string
  profiles: { legacyId: number; name: string; action: 'create' | 'match'; localId?: number; qualities: string[] }[]
  rootFolders: { legacyPath: string; path: string; exists: boolean; action: 'add' | 'have'; kind?: 'ebook' | 'audiobook' }[]
  titles: { total: number; new: number; already: number; skipped: number }
  files: { total: number; missing: number }
  sample: { title: string; year?: number; path: string; hasFile: boolean }[]
  settings: {
    indexers: number
    downloadClients: number
    notifications: number
    importLists: number
    blocklist: number
    usenetServers: number
    categories: number
    sections: string[]
    hiddenSecrets: number
  }
  servers?: { name: string; host: string; port: number; tls: boolean; connections: number; level: number; hasPassword: boolean }[]
  warnings: string[]
  expiresAt: string
  pathMap: PathMap[]
  pathMapFound: boolean
}
export type Scan = {
  id: string
  app: MigrationApp
  url: string
  status: 'running' | 'ready' | 'failed'
  step: string
  done: number
  total: number
  error?: string
  plan?: Plan
  started: string
  finished?: string
}
export type Step = { name: string; status: 'waiting' | 'running' | 'done' | 'skipped' | 'failed'; message?: string }
export type Progress = {
  id: number
  app: MigrationApp
  status: 'running' | 'done' | 'failed'
  steps: Step[]
  imported: { total: number; new: number; already: number; skipped: number }
  files: number
  warnings: string[]
  backups: string[]
  started: string
  finished?: string
  matinee?: string
}
export type SwitchResult = { app: string; before: string; after: string; rootFolder?: string; qualityProfileId?: number }

export type Indexer = { id: number; name: string; protocol: string; kind: string; url: string; apiPath?: string; hasApiKey: boolean; categories: number[]; enableRss: boolean; enableSearch: boolean; priority: number; source?: string; missingSecret: boolean; dailyQueries: number; dailyGrabs: number }
export type IndexerState = {
  resting: boolean
  restingUntil?: string
  failures: number
  lastError?: string
  rssSyncedAt?: string
  today: { queries: number; grabs: number; auto: number }
  queryLimit?: number
  grabLimit?: number
  limitsReported: boolean
}
export type QuotaState = { used: number; left: number; problem?: string }
export type DownloadClient = { id: number; name: string; kind: string; protocol: string; host: string; port: number; useTls: boolean; urlBase?: string; username?: string; category?: string; priority: number; hasPassword: boolean; enabled: boolean; source?: string; missingSecret: boolean }
export type UsenetServer = { id: number; name: string; host: string; port: number; useTls: boolean; username?: string; hasPassword: boolean; connections: number; level: number; optional: boolean; retention: number; enabled: boolean; source?: string; quota: number; quotaSince?: string; expires?: string }
export type Connections = {
  indexers: Indexer[]
  downloadClients: DownloadClient[]
  usenetServers: UsenetServer[]
  blocklist: number
  indexerStates: Record<number, IndexerState>
  quotas: Record<number, QuotaState>
}

// What the Restart button needs to know first.
export type RestartInfo = { downloads: number; how: 'kubernetes' | 'self'; available: boolean }

/** Which database Box Office uses, and moving it (Settings → General → Database). */
export type DatabaseInfo = {
  kind: 'sqlite' | 'postgres'
  /** The database in use: a PostgreSQL URL without its password, or a SQLite file. */
  where: string
  /** Set when the server's settings still name the database it was moved from. */
  configured?: string
  movedFrom?: { from: string; at: number; rows: number }
  /** A move waiting for the next start. */
  pending?: string
  lastError?: string
  canRestart: boolean
  /** Where a new SQLite file could go, when that place is free. */
  suggestedFile?: string
  /** Downloads running now, which the move's restart pauses. */
  downloads: number
}

export type SystemInfo = { version: string; database: string; dataDir: string; go: string; os: string; startedAt: string; movies: number; series: number }

// A problem Box Office found in itself, and how to fix it.
export type HealthIssue = { id: string; level: 'error' | 'warning' | 'notice'; title: string; detail: string; steps: string[]; link?: { to: string; label: string } }
export type Health = { issues: HealthIssue[]; checked: string }

// ---- server monitoring (Health → Server, Log, Alerts) ----

export type MonitorPoint = { t: number; cpu: number; hostCpu?: number; mem: number; out: number; req: number; serverErrors: number; problems: number; downloads: number; downloadRate: number }
export type MonitorSystem = {
  os: string
  arch: string
  goVersion: string
  hostname?: string
  pid: number
  started: number
  scope: 'group' | 'process'
  cores: number
  cpuLimit?: number
  cpu: number
  hostCpu?: number
  load?: number[]
  memTotal?: number
  memAvailable?: number
  memory: number
  memLimit?: number
  goHeap: number
  goroutines: number
  bytesOut: number
  requests: number
  serverErrors: number
  warnings: number
  errors: number
  history: MonitorPoint[]
}
export type LogAttr = { key: string; value: string }
export type LogLevel = 'debug' | 'info' | 'warn' | 'error'
export type LogLine = { seq: number; time: number; level: LogLevel; message: string; attrs?: LogAttr[] }
export type Problem = { level: 'warn' | 'error'; message: string; detail?: string; count: number; first: number; last: number; attrs?: LogAttr[] }
export type MonitorDisk = { total: number; free: number; reachable: boolean; uses: { use: 'data' | 'downloads' | 'backups' | 'movies' | 'tv'; path: string }[] }
export type Alert = { id: string; rule: string; key: string; level: 'info' | 'warning' | 'critical'; title: string; message: string; time: number; resolved?: boolean; sent: number; failed?: string[] }
export type Monitor = {
  version: string
  database: string
  databaseMs: number
  databaseError?: string
  debug: boolean
  debugForced?: boolean
  system: MonitorSystem
  disks: MonitorDisk[]
  downloads: Partial<Record<DownloadStatus, number>>
  downloadFailures: number
  jobs: { queued: number; running: number; failed: number }
  problems: Problem[]
  alerts: Alert[]
  logLines: number
  logsSince?: number
  // The run before this one, from the log on disk; crash is the first line
  // of its crash, when it crashed.
  previousRun?: { lines: number; started?: number; ended?: number; crash?: string }
}

export type WebhookKind = 'discord' | 'ntfy' | 'homeassistant' | 'json'
export type Toggle = { on: boolean }
export type RateRule = { on: boolean; count: number; minutes: number }
export type AlertRules = { disk: { on: boolean; percent: number }; folder: Toggle; errors: RateRule; downloads: RateRule; restart: Toggle; backup: Toggle; problems: Toggle }
export type AlertEmail = { on: boolean; host: string; port: number; security: 'starttls' | 'tls' | 'none'; username: string; password?: string; from: string; to: string; hasPassword?: boolean }
export type AlertWebhook = { id: string; kind: WebhookKind; name?: string; url?: string; token?: string; hint?: string; hasToken?: boolean }
export type AlertSettings = { email: AlertEmail; webhooks: AlertWebhook[]; rules: AlertRules; firing: Alert[]; history: Alert[]; links: boolean; forwarded: boolean }
export type MetricsSettings = { on: boolean; token?: string; path: string }

// ---- e-readers ----

export type EreaderKind = 'kindle' | 'pocketbook' | 'other'
export type Ereader = { id: string; name: string; kind: EreaderKind; address: string; auto: boolean }
export type EreaderMail = { sameAsAlerts: boolean; host: string; port: number; security: 'starttls' | 'tls' | 'none'; username: string; password?: string; from: string; hasPassword?: boolean }
export type EreaderSend = { id: number; deviceId: string; deviceName: string; bookId?: number; title: string; auto: boolean; error?: string; at: string }
export type EreaderSettings = {
  mail: EreaderMail
  devices: Ereader[]
  alertMail: { ready: boolean; host?: string; from?: string }
  from: string
  canConvert: boolean
  history: EreaderSend[]
}

// ---- downloads ----

export type DownloadStatus = 'queued' | 'downloading' | 'paused' | 'downloaded' | 'verifying' | 'repairing' | 'unpacking' | 'importing' | 'completed' | 'failed'
// What a download or a file is for: a movie, a show, or a book in one
// format.
export type TitleKind = 'movie' | 'series' | 'ebook' | 'audiobook'

export type Download = {
  id: number
  name: string
  status: DownloadStatus
  kind?: TitleKind
  titleId?: number
  quality: number
  indexer?: string
  source?: string
  size: number
  doneBytes: number
  failedBytes: number
  folder?: string
  message?: string
  importedTo?: string
  // Where its files were moved when they looked unsafe.
  quarantined?: string
  // It failed because too much is gone from the news servers to repair.
  missing?: boolean
  // Its files are still there to check and unpack again.
  canReprocess?: boolean
  // It's done, and waiting to be moved into the library.
  canImport?: boolean
  // Some of it went in, and videos it couldn't match are still in its
  // folder, to try again.
  canImportRest?: boolean
  // Added by hand for no title: what to file it as once it's downloaded
  // ("auto" works it out).
  fileAs?: string
  // How far checking, repairing or unpacking has got.
  stepDone?: number
  stepTotal?: number
  // Why it was grabbed (new, backlog, upgrade, fix, replace, second), and
  // the download order's group that puts it in.
  reason?: string
  group: string
  // Moved to the top (1) or bottom (-1) by hand: it stays there.
  pinned?: number
  // "torrent" for a torrent; Usenet otherwise.
  protocol?: string
  addedAt: string
  startedAt?: string
  finishedAt?: string
}
// The order downloads are fetched in, by group (see Download.group).
export type QueuePriority = { order: string[]; newDays: number; preempt: boolean }
export type DownloadSettings = { enabled: boolean; paused: boolean; speedLimit: number; import: boolean; deleteFailed: boolean; quarantineDays: number; keepFree: number }
// One release held in the quarantine folder.
export type QuarantineItem = {
  path: string
  name: string
  size: number
  files: number
  since: string
  reason?: string
  download?: { id: number; name: string; status: string; kind?: TitleKind; titleId?: number }
  busy?: boolean
}
export type Quarantine = { items: QuarantineItem[]; size: number; days: number }
// The speed schedule: times of the week with their own speed. Days are
// 0 (Sunday) to 6, times "HH:MM" on the server's clock, limits in KB/s.
export type SpeedMode = 'full' | 'limit' | 'pause'
export type SpeedRange = { days: number[]; from: string; to: string; mode: SpeedMode; limit: number }
export type SpeedSchedule = { enabled: boolean; ranges: SpeedRange[] }
export type SpeedStep = { mode: SpeedMode; limit: number; source: 'setting' | 'schedule' | 'override'; range: number }
export type SpeedNow = SpeedStep & {
  until?: string
  next?: SpeedStep
  override?: { mode: SpeedMode; limit: number; until?: string }
  // The server's time zone and its clock now, which the schedule's times are on.
  zone: string
  clock: string
}
// What Box Office does with torrents. seedRatio and seedHours: seeding
// stops at whichever comes first, never before the indexer asks.
export type TorrentSettings = {
  enabled: boolean
  port: number
  seedRatio: number
  seedHours: number
  // KB/s, 0 for none.
  uploadLimit: number
  active: number
  minSeeders: number
  preferUsenet: boolean
  // Torrents keep to a VPN: with none, they wait (on unless turned off).
  vpn: boolean
  // The VPN's network, like wg0; "" finds it.
  vpnNetwork: string
  // Which VPN: one Box Office connects to itself ("nord", "wireguard"),
  // or "" for one already running on this computer.
  vpnKind: '' | 'nord' | 'wireguard'
  // The NordVPN country's number; 0 for the nearest.
  nordCountry: number
  // Whether the secrets are saved (they never come back).
  hasNordToken: boolean
  hasWireGuard: boolean
}
// What PUT /downloads/torrents/vpn takes. An empty secret keeps the saved one.
export type TorrentVPNSetup = { kind: TorrentSettings['vpnKind']; nordToken?: string; nordCountry?: number; wireGuard?: string }
export type NordCountry = { id: number; name: string; code: string }
// How torrents stand with the VPN.
export type TorrentVPN = {
  required: boolean
  network?: string
  ip?: string
  // Why torrents wait for it (in English), or absent.
  problem?: string
  // The address (and its country code) the internet sees through it.
  seenIp?: string
  seenCountry?: string
  seenProblem?: string
  checkedAt?: string
}
// A torrent sharing what it downloaded.
export type Seeding = {
  downloadId: number
  name: string
  size: number
  indexer?: string
  private?: boolean
  uploaded: number
  ratio: number
  goalRatio: number
  seededSecs: number
  goalSecs: number
  peers: number
  held?: boolean
  checking?: boolean
  addedAt: string
}
export type Downloads = {
  settings: DownloadSettings
  torrents: TorrentSettings
  seeding: Seeding[]
  // The port the torrent client listens on, once it's started (0 before).
  torrentPort: number
  torrentVpn: TorrentVPN
  schedule: SpeedSchedule
  speedNow: SpeedNow
  priority: QueuePriority
  queue: Download[]
  history: Download[]
  speed: number
  servers?: { id: number; name: string; active: number; max: number; error?: string }[]
  newsServers: number
  folder: { path: string; freeSpace: number; problem?: string }
  cap: DataCap
  waiting?: string
  // How many finished downloads there are, of which history is a page.
  historyTotal?: number
  // Failures for articles gone from the news servers left out of the history.
  historyHidden?: number
  // How many finished downloads there are of each type and each state,
  // for the history's filters.
  historyTypes?: Record<string, number>
  historyStates?: Record<string, number>
}
// The downloads folder's file browser.
export type DownloadFile = {
  name: string
  // Relative to the downloads folder, with forward slashes.
  path: string
  dir: boolean
  link?: boolean
  size: number
  files?: number
  modified: string
  quarantined?: boolean
  // A download is still using it, and busyWith is what it's doing.
  busy?: boolean
  busyWith?: DownloadStatus
  download?: { id: number; name: string; status: DownloadStatus; kind?: TitleKind; titleId?: number }
  moving?: boolean
  moved?: string
  video?: boolean
}
export type DownloadFiles = {
  root: string
  listing: { path: string; entries: DownloadFile[]; size: number; quarantine: number; moves: { path: string; running: boolean; message?: string }[] }
  disk?: { total: number; free: number }
  problem?: string
}
// The monthly data cap, and how much of it is used.
export type DataCapSettings = { enabled: boolean; gb: number; upgradesAt: number; missingAt: number; resetDay: number }
export type DataCap = DataCapSettings & { used: number; limit: number; since: string; resets: string; level: '' | 'upgrades' | 'missing' | 'full' }

export type Candidate = {
  key: string
  title: string
  size: number
  publishedAt?: string
  grabs?: number
  indexer: string
  protocol: string
  quality: number
  accepted: boolean
  rejections?: string[]
  infoUrl?: string
  pack?: boolean
  episodes?: number[]
  // A book release's format, as its name gives it: EPUB, M4B.
  format?: string
  // Set when it's a fixed re-release of the copy there (PROPER, REPACK,
  // REAL, v2), taken in its place at its quality.
  fix?: string
  // Too new for Box Office to grab by itself until then; a grab by hand doesn't wait.
  newUntil?: string
  // Words in its name the profile's release preferences prefer and avoid.
  preferred?: string[]
  avoided?: string[]
  // Torrents: how many share it whole, and in all.
  seeders?: number
  peers?: number
  freeleech?: boolean
}
export type ReleaseResults = { releases: Candidate[]; errors?: string[]; searched: number }
export type IndexerCaps = { categories: { id: number; name: string; subs?: { id: number; name: string }[] }[]; movieSearch: boolean; tvSearch: boolean }

// What deleting files from the library takes. folder is set when a whole
// title's folder goes; files names up to 200 of them, biggest first.
export type DeletePlan = { folder?: string; files: { path: string; size: number }[]; count: number; size: number; problem?: string }
// Removing a movie or a show: its folder, and its downloads that are cancelled.
// secondKept is a movie's second copy, or the folder of a show's second
// copies, outside the folder that would go.
export type TitleRemoval = DeletePlan & { downloads?: number; secondKept?: string }
// Deleting a movie's, a season's or an episode's files, keeping the title.
export type FileRemoval = DeletePlan & { releases: { name: string; indexer?: string }[]; watched: boolean }
export type RecycleFolder = { root: string; folder: string; count: number; size: number; oldest?: string }
export type Recycle = { folders: RecycleFolder[]; keepDays: number }

// ---- music ----

export type Artist = {
  id: number
  mbid: string
  name: string
  sortName: string
  type?: string
  country?: string
  disambiguation?: string
  monitored: boolean
  albumTypes: string[]
  rootFolder: string
  path: string
  addedAt: string
  refreshedAt?: string
  albums: number
  wantedAlbums: number
  // How many of its albums are in the library.
  haveAlbums: number
}
// An album's copy in the library is its folder, with the size of its tracks.
export type AlbumFile = { id: number; path: string; size: number; addedAt: string }
export type Album = { id: number; artistId: number; mbid: string; title: string; type: string; secondaryTypes: string[]; released?: string; monitored: boolean; cover: string; file?: AlbumFile }
// Which of FLAC and MP3 albums are wanted in.
export type MusicQuality = 'flac-first' | 'flac' | 'mp3'
export type MusicSettings = { quality: MusicQuality; qualities: MusicQuality[] }
export type ArtistDetail = Artist & { albumList: Album[] }
export type LookupArtist = { mbid: string; name: string; sortName: string; type?: string; country?: string; disambiguation?: string; began?: string; ended?: string; id?: number }
export type AlbumTypes = { types: string[]; defaults: string[] }

// A root folder scan: folders on disk that aren't on the list, matched to
// TMDB or MusicBrainz and ready to add where they are.
export type ScanMatch = { tmdbId?: number; mbid?: string; olKey?: string; title: string; year?: number; poster?: string; overview?: string; disambiguation?: string }
export type ScanFound = {
  path: string
  name: string
  files: number
  size: number
  episodes?: number
  guess: { title: string; year?: number }
  match?: ScanMatch
  sure: boolean
  have?: { id: number; title: string; path: string }
  note?: string
  problem?: string
  added?: number
  // linked: it went in with the title it matched, kept in another folder.
  linked?: boolean
}
export type LibScan = {
  rootId: number
  root: string
  kind: RootKind
  status: 'scanning' | 'ready' | 'adding' | 'done' | 'failed'
  step: string
  done: number
  total: number
  error?: string
  folders: number
  listed: number
  elsewhere: number
  loose: number
  found: ScanFound[]
  added: number
  notAdded: number
  started: string
  finished?: string
}

// ---- discover ----

// Where a title from TMDB stands here: on disk, partly on disk (a show),
// wanted, or on the list but paused. None means it's not on the list.
export type DiscoverStatus = 'available' | 'partial' | 'wanted' | 'paused'
export type DiscoverKind = 'movie' | 'series'
export type DiscoverTitle = {
  kind: DiscoverKind
  tmdbId: number
  title: string
  year?: number
  overview?: string
  poster?: string
  backdrop?: string
  rating?: number
  date?: string
  status?: DiscoverStatus
  id?: number
}
// LookupPerson is an actor or other person found on TMDB; the row
// person-{tmdbId} is what they're in.
export type LookupPerson = { tmdbId: number; name: string; photo?: string; department?: string; knownFor: string[] }
export type DiscoverRow = { id: string; title: string; because?: string; person?: LookupPerson; items: DiscoverTitle[]; more?: boolean }
export type DiscoverPage = DiscoverRow & { page: number; pages: number }
export type Genre = { id: number; name: string }
export type Network = { id: number; name: string; logo?: string }
// Provider is a streaming service or shop, such as Netflix or Apple TV.
export type Provider = { id: number; name: string; logo?: string }
// WhereToWatch is where a movie or show can be watched in one country
// (GET /discover/watch/{kind}/{tmdbId}?country=): the networks a show is
// made for, then services by how they're paid for. The services come
// from JustWatch, through TMDB.
export type WhereToWatch = {
  networks: Network[]
  country: string
  link?: string
  stream?: Provider[]
  free?: Provider[]
  rent?: Provider[]
  buy?: Provider[]
  countries: string[]
}
/** What critics and audiences gave a title; a missing score means that site has none. */
export type Scores = {
  tmdb?: number
  imdb?: number
  imdbVotes?: number
  imdbId?: string
  rottenTomatoes?: number
  metacritic?: number
  links: { tmdb: string; imdb?: string; rottenTomatoes: string; metacritic: string }
  needsKey?: boolean
  problem?: string
}
export type DiscoverHome = { rows: DiscoverRow[]; browse: { movieGenres: Genre[]; seriesGenres: Genre[]; networks: Network[] } }

// ---- books ----

export type BookFormat = 'ebook' | 'audiobook'
export type Author = {
  id: number
  olKey: string
  name: string
  sortName: string
  born?: string
  died?: string
  bio?: string
  // A picture of the author, from Open Library or Wikimedia Commons.
  photo?: string
  newEbooks: boolean
  newAudiobooks: boolean
  // Do not touch: no searches, downloads or file changes for their books.
  locked: boolean
  addedAt: string
  books: number
  wantedEbooks: number
  wantedAudiobooks: number
  haveEbooks: number
  haveAudiobooks: number
}
export type BookFile = { id: number; path: string; size: number; addedAt: string }
export type Book = {
  id: number
  authorId: number
  olKey: string
  title: string
  subtitle?: string
  year?: number
  editions: number
  wantEbook: boolean
  wantAudiobook: boolean
  // The series or collection it's part of, and its place in it ("1",
  // "1-3" for an omnibus, or none).
  series?: string
  seriesPosition?: string
  // The audiobook's details, once looked up on Audible and Audnexus:
  // who reads it and how many minutes it runs.
  asin?: string
  narrators?: string[]
  minutes?: number
  abridged?: boolean
  // How long the audiobook on disk runs, in seconds, once timed.
  diskSeconds?: number
  cover?: string
  // The copies in the library; an audiobook's is its folder.
  ebookFile?: BookFile
  audiobookFile?: BookFile
  authorName?: string
}
export type AuthorDetail = Author & { bookList: Book[] }
export type LookupAuthor = { key: string; name: string; born?: string; died?: string; topWork?: string; works?: number; photo?: string; id?: number }

// ---- problem files ----

export type ProblemKind = 'duplicate' | 'editions' | 'parts' | 'disc_image' | 'untracked' | 'missing' | 'naming' | 'unknown' | 'not_listed' | 'leftover' | 'empty'
export type ProblemAction = 'rename' | 'set_aside' | 'keep_one' | 'keep_editions' | 'record' | 'forget' | 'convert' | 'join' | 'remove_dirs'
export type ProblemMedia = { duration: number; width?: number; height?: number; video?: string; hdr?: string; audio?: string[]; subtitles?: number; title?: string }
// name is the file's name as it was meant to be, when it's garbled on
// disk; count, for a folder, how many files are in it.
export type ProblemFile = { path: string; size: number; dir?: boolean; count?: number; name?: string; recorded?: boolean; episode?: string; media?: ProblemMedia; edition?: string; byLength?: boolean }
export type ProblemMove = { from: string; to: string; folder?: boolean }
export type LibProblem = {
  id: string
  kind: ProblemKind
  root: string
  title?: { kind: 'movie' | 'series'; id: number; name: string; year?: number; locked?: boolean }
  detail?: string
  copies?: boolean
  files: ProblemFile[]
  fix?: { action: ProblemAction; moves?: ProblemMove[]; paths?: string[]; keep?: string; output?: string; blocked?: 'read_only' | 'locked' | 'output_exists' }
}
export type ProblemRoot = { path: string; kind: 'movie' | 'series'; readable: boolean; writable: boolean; files: number }
export type ProblemFixFile = { role: 'aside' | 'moved' | 'made' | 'record' | 'forgot' | 'removed_dir'; src: string; dest: string; size: number }
export type ProblemFix = {
  id: number
  action: ProblemAction
  // The kind of problem it fixed, so the page can say why.
  kind: ProblemKind | ''
  detail?: string
  title: string
  root: string
  state: 'waiting' | 'done' | 'undone'
  createdAt: string
  decidedAt?: string
  files: ProblemFixFile[]
}
export type ProblemsState = {
  status: {
    looking: boolean
    done: number
    total: number
    lookedAt?: string
    next?: string
    error?: string
    ffmpeg: boolean
    fixing?: { id: string; action: ProblemAction; progress: number }
    queued: string[]
    failed: { id: string; error: string }[]
    // A batch of set-aside originals being put back or deleted for good,
    // and the ones the last batch couldn't.
    deciding?: { action: 'put_back' | 'delete'; done: number; total: number; freed: number }
    undecided: { id: number; title: string; error: string }[]
  }
  report: { roots: ProblemRoot[]; problems: LibProblem[] } | null
  fixes: ProblemFix[]
}

// Games: each system's folder in the games root folders, and the games in
// it, checked against MAME's list or No-Intro's.
export type GameSystem = {
  id: number
  system: string
  name: string
  short: string
  maker: string
  arcade: boolean
  // hash: games are checked byte for byte; otherwise they're known by the
  // serial, title ID or name in them (discs, downloads, PC games).
  hash: boolean
  path: string
  rootFolder: string
  locked: boolean
  format?: string
  list?: string
  support: number
  note?: string
  addedAt: string
  checkedAt?: string
  games: number
  groups: number
  problems: number
}
export type GameStatus = 'complete' | 'identified' | 'missing' | 'wrong' | 'bios' | 'unknown' | 'unreadable'
export type GameProblem = { kind: string; name: string }
export type Game = {
  id: number
  systemId: number
  name: string
  title: string
  parent?: string
  parentTitle?: string
  year?: string
  maker?: string
  players?: number
  genre?: string
  path: string
  inParent?: boolean
  size: number
  crc?: string
  serial?: string
  status: GameStatus
  problems: GameProblem[]
  addedAt: string
}
export type GameGroup = { game: Game; versions: number; problems: number }
export type GamePage = { system: GameSystem; groups: GameGroup[]; total: number; all: number; genres: string[]; decades: string[] }
export type GameFile = { path: string; size: number; parent?: boolean }
export type GameDetail = Game & { system: GameSystem; files: GameFile[]; versions: Game[] }
export type GameCheck = {
  running: boolean
  step?: 'finding' | 'list' | 'reading' | 'checking'
  system?: string
  done: number
  total: number
  systems: number
  games: number
  unsure: string[]
  error?: string
  started?: string
  finished?: string
}
export type GameSettings = { mameVersion: string; newest?: string; versions: string[] }
// A system Box Office knows, wanted games come from its list.
export type GameSystemInfo = { key: string; name: string; short: string; maker: string; arcade: boolean; hash: boolean }
// One version of a game on a system's list (No-Intro's or MAME's).
export type CatalogGame = {
  system: string
  name: string
  title: string
  tags?: string[]
  year?: string
  maker?: string
  genre?: string
  parent?: string
  crc?: string
  serial?: string
  size?: number
}
// free: the system has no list, so this is the name asked for.
export type GameLookup = { system: string; title: string; best: CatalogGame; versions: CatalogGame[]; free?: boolean; onDisk: boolean; wantId?: number; wantName?: string }
export type GameWant = {
  id: number
  system: string
  name: string
  title: string
  year?: string
  maker?: string
  crc?: string
  size?: number
  gotAt?: string
  addedAt: string
  systemName: string
  systemShort: string
  arcade: boolean
  searched?: string
  misses?: number
  download?: Download
}

// ---- Home videos and photos ----

// taken is the camera's clock time as Unix seconds read as UTC.
export type HomeItem = {
  id: number
  rootFolder: string
  path: string
  kind: 'photo' | 'video'
  size: number
  taken: number
  takenFrom?: 'camera' | 'video' | 'name' | 'file'
  width?: number
  height?: number
  duration?: number
  make?: string
  model?: string
  lat?: number
  lon?: number
  hasGps?: boolean
  place?: string
  name: string
  folder: string
  hasThumb: boolean
  viewable: boolean
}
export type HomeItemDetail = HomeItem & { albums: HomeAlbum[] }
export type HomePage = { items: HomeItem[]; next?: string }
export type HomeAlbum = {
  id: number
  kind: 'event' | 'own'
  name: string
  place?: string
  start: number
  end: number
  coverId: number
  hidden?: boolean
  createdAt: string
  count: number
}
export type HomeScan = {
  running: boolean
  step?: 'finding' | 'reading' | 'places' | 'albums'
  done: number
  total: number
  found: number
  new: number
  gone: number
  failed: number
  skipped: string[]
  note?: string
  error?: string
  started?: string
  finished?: string
}
export type HomeSummary = { photos: number; videos: number; size: number; roots: number; albums: number; scan: HomeScan }
export type HomeCopies = { kind: 'same' | 'alike'; items: HomeItem[]; keep: number; spare: number }

// Lists followed from elsewhere (Settings → Library → Lists).
export type ListState = 'waiting' | 'added' | 'had' | 'removed' | 'skipped' | 'failed'
export type FollowedList = {
  id: number
  name: string
  source: 'tmdb' | 'trakt' | 'plex'
  address: string
  enabled: boolean
  ask: boolean
  search: boolean
  movies: boolean
  shows: boolean
  movieProfile: number
  movieRoot: string
  showProfile: number
  showRoot: string
  checkedAt?: string
  lastError?: string
  counts: Partial<Record<ListState, number>>
}
export type FollowedLists = { lists: FollowedList[]; traktClient: boolean; everyHours: number; perCheck: number }
export type ListPreview = { source: FollowedList['source']; needsTraktClient?: boolean; address: string; name: string; movies: number; shows: number; sample: string[]; capped: boolean }
export type ListItem = { listId: number; kind: 'movie' | 'series'; tmdbId: number; title: string; year?: number; state: ListState; note?: string; seenAt: string }

// Clean-up rules (Settings → Library → Clean-up).
export type CleanupWatched = 'everyone' | 'anyone' | 'nobody'
export type CleanupRule = {
  id: number
  name: string
  kind: 'movie' | 'series'
  watched: CleanupWatched
  days: number
  endedOnly: boolean
  graceDays: number
  auto: boolean
  enabled: boolean
  checkedAt?: string
  waiting?: 'report' | 'plays'
  leaving: number
  leavingSize: number
}
export type CleanupTitle = { kind: 'movie' | 'series'; titleId: number; tmdbId: number; title: string; year?: number; poster?: string; size: number; viewers: number; finishedBy: number; lastPlayed?: string; addedAt: string }
export type CleanupItem = { id: number; ruleId: number; kind: 'movie' | 'series'; titleId: number; files: number; size: number; listedAt: string; leavesAt: string; problem?: string; about: CleanupTitle; auto: boolean }
export type CleanupReport = { at: string; people: number; titles: number; fresh: boolean }
export type Cleanup = {
  rules: CleanupRule[]
  items: CleanupItem[]
  kept: { kind: 'movie' | 'series'; titleId: number; title: string; year?: number; keptAt: string }[]
  reports: Partial<Record<'movie' | 'series', CleanupReport>>
  dailyCap: number
  deletedToday: number
}
export type CleanupPreview = { waiting?: 'report' | 'plays'; count: number; size: number; titles: CleanupTitle[] }

// AddRule sends new titles of some genres, or first made in some language,
// to a root folder and a quality profile; either may be left to the usual
// one ('' and 0).
export type AddRule = { id: number; name: string; kind: 'movie' | 'series'; genres: number[]; language: string; rootFolder: string; profileId: number }
export type AddRules = { rules: AddRule[]; movieGenres: { id: number; name: string }[]; seriesGenres: { id: number; name: string }[] }

// Moving titles to another root folder (a new drive, say).
export type MoveTitle = { id: number; title: string; root: string; from: string; to: string; files: number; size: number; problem?: string; notes?: string[] }
export type MovePlan = { kind: 'movie' | 'series'; to: string; titles: MoveTitle[]; count: number; files: number; size: number; skipped: MoveTitle[]; freeSpace: number; need: number; problem?: string }
export type TitleMoveState = 'waiting' | 'copying' | 'copied' | 'switched' | 'done' | 'failed' | 'skipped' | 'cancelled'
export type TitleMove = {
  id: number
  kind: 'movie' | 'series'
  titleId: number
  title: string
  fromRoot: string
  fromPath: string
  toRoot: string
  toPath: string
  files: number
  size: number
  state: TitleMoveState
  note?: string
  createdAt: string
  startedAt?: string
  finishedAt?: string
}
export type MoveProgress = { stage: 'copying' | 'checking' | 'removing'; done: number; size: number; file?: string; speed: number }
export type MoveStatus = { paused: boolean; pausedWhy?: string; speedLimit: number; current?: TitleMove; progress?: MoveProgress; moves: TitleMove[]; size: number; done: number }
