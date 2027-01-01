# Architecture

This document describes the Go remake's process model and how it maps the 0.1.x design onto one
process. It is a map, not a spec: the behaviors that 0.1.x fixed are listed at the end as the parity
checklist, and the original design document that explains each of them in depth is still in this
repo's history — `git show 8fab76a:ARCHITECTURE.md` (the last commit of the Java + Electron tree).

```
                 Dota 2 ── GSI HTTP POST (token-authenticated) ──►  127.0.0.1:3223  /gsi
                                                                          │
   React UI (WebView2) ── REST + WS, per-launch bearer token ──►  127.0.0.1:3224  bridge
        ▲ exists only while the window is open                            │
        │                                                                 ▼
        └───────────────────────── dotarec.exe ──────────────────────────────────────
                                    one Go process: core + tray + window lifecycle
                                      │ spawns + Job Object reaps        │ outbound
                                      ▼                                  ▼
                            obs64.exe (while Dota runs)          api.opendota.com (enrichment)
                            ffmpeg.exe (clip bursts)             obs-websocket v5 on 127.0.0.1:4466
```

## One process instead of three runtimes

0.1.x ran three runtimes for one loopback client: an Electron shell (main process, GPU process,
network service, renderer) supervising a Spring Boot core on a trimmed JRE, with OBS and ffmpeg as
children. Idle in the tray with Dota closed that cost 419 MB over four processes, all of it the JVM
and Chromium. The remake replaces both with a single Go executable, `dotarec.exe`, which owns:

- **the recorder core** — GSI ingest, the match state machine, the obs-websocket client, SQLite,
  clips, enrichment, retention and setup, as plain Go packages under `internal/`;
- **the shell** — a Windows system tray, toasts, and a WebView2 window that is created on demand
  (tray click or the tray's _Open_) and **destroyed on close, never hidden**. The window's WebView2
  processes are children of `dotarec.exe` and exit within seconds of the close, so the idle state
  has no Chromium at all;
- **its children** — OBS and ffmpeg sit in a Windows Job Object and die with the parent, and the
  WebView2 window exists only while open. Nothing else runs while idle.

The three reaping layers of 0.1.x (Job Object via FFI, `taskkill` fallback, a core-side parent
watchdog) collapse into one process tree rooted at the core: the parent watchdog disappears
because there is no second process to watch, and `taskkill` stays only for orderly shutdown.

### Window lifecycle

The window is a Wails v3 `WebviewWindow` with the native title bar (the custom frame and its three
window-control bindings from 0.1.x are gone). Rules:

- At most one window. Closing it destroys it; the tray re-creates it on the next click, where the
  last one was (and maximised if that one was), unless that place is no longer on a display.
- Quit only from the tray menu. Closing the last window never quits
  (`DisableQuitOnLastWindowClosed`), because the app's job is to keep recording from the tray.
- The toast for "still running in the tray" and the background notifications (orphaned recording,
  low disk, a match that isn't being recorded, a black capture, a running Dota that sends no match
  data) are owned by the always-alive process, never by the renderer. The shell reads the recorder's
  status every 3 s for them, in process, and a click on one brings the window back.
- Shortly after a close, and 10 s after startup, the process hands its idle memory back to Windows
  (`procs.ReleaseMemory`). WebView2's client DLLs and the embedded frontend would otherwise stay
  resident for hours with nothing reading them.

### Spike gate and the fallback

M0 proved the one-process model before anything was built on it ([results](M0-spike.md)): closing
the window must free every `msedgewebview2.exe` within a few seconds while the tray process keeps
running, reopening must work repeatedly, a toast must show, the NSIS installer must install beside
0.1.x, and the idle process must stay under 30 MB. `scripts/spike-gate.ps1` re-runs those checks,
which is worth doing after a Wails upgrade. If WebView2 processes ever outlive the window, the fallback is a
window-only child (`cmd/dotarec-ui`) that the core spawns on demand and that exits on close. The
core packages never import Wails so that fallback stays cheap: only `cmd/dotarec` and
`internal/shell` may import it.

## Package layout and the import rule

```
cmd/dotarec/        main: wires core, tray and window              imports Wails
internal/shell/     tray, toasts, window lifecycle, single instance imports Wails
internal/appinfo/   the app's identity: name, ports, data folders
internal/core/      assembles the recorder and owns its lifetime
internal/logging/   log/slog into one capped file
internal/clock/     the monotonic and wall clocks, as a seam for tests
internal/settings/  settings.json, same file and shape as 0.1.x
internal/bridge/    REST + WS on 127.0.0.1:3224, token filter, origins, range streaming
internal/gsi/       /gsi handler on 127.0.0.1:3223, token check, frame normalization
internal/fsm/       match state machine, force-stop watchdog, journal, crash recovery
internal/obs/       goobs wrapper, demand, healer, scene configurer, config writer, encoder probe
internal/store/     SQLite open (writer + reader handles), migrations, repositories
internal/clip/      ffmpeg clipper, rampage detector, clip queue
internal/enrich/    OpenDota client and retry queue
internal/retention/ sweeper, archiver, low-disk state, maintenance lock
internal/setup/     Steam discovery (registry), GSI cfg installer, launch options
internal/procs/     memory release, process enumeration, Job Object, taskkill fallback
```

Everything under `internal/` except `shell` builds and tests with plain `go test -race ./...` and
no desktop dependency.

## Stack

| Component              | 0.1.x                                  | Go                                                                                                      |
| ---------------------- | -------------------------------------- | ------------------------------------------------------------------------------------------------------- |
| HTTP API and GSI       | Spring MVC on Tomcat, two connectors   | `net/http`, two listeners, Go 1.22 route patterns                                                       |
| Status WebSocket       | Spring WebSocket                       | `github.com/coder/websocket`                                                                            |
| obs-websocket v5       | community client 2.0 (Jetty 9.4 pin)   | `github.com/andreykaipov/goobs` v1.11.1 (protocol 5.7.6)                                                |
| SQLite                 | sqlite-jdbc + Hikari                   | `modernc.org/sqlite` v1.62.0: a writer handle (`_txlock=immediate`, MaxOpenConns 1) and a reader handle |
| Scheduler              | Spring `@Scheduled`                    | goroutines, `time.Ticker`, `context` cancellation                                                       |
| FSM locking            | `synchronized`                         | `sync.Mutex` + `-race` tests                                                                            |
| Process control        | koffi FFI, taskkill, parent watchdog   | `golang.org/x/sys/windows`: Job Object, Toolhelp32                                                      |
| Registry and GPU probe | `reg query`, PowerShell CIM shell-outs | `x/sys/windows/registry`; `github.com/yusufpapurcu/wmi`                                                 |
| Window                 | Electron BrowserWindow                 | Wails v3 window over WebView2, created on demand, destroyed on close                                    |
| Tray and toasts        | Electron Tray + Notification           | Wails v3 systray + notifications service                                                                |
| Updater                | electron-updater                       | own: GitHub release JSON, SHA-256 from checksums.txt, silent NSIS install when idle                     |
| Logging                | Logback + RotatingLog                  | `log/slog` + lumberjack, one capped file under `%APPDATA%\dota-recorder\log`                            |
| Packaging              | electron-builder NSIS                  | `makensis` on `build/windows/installer.nsi`: OBS, ffmpeg, the firewall rule, a WebView2 bootstrapper    |

## The window's API

`internal/bridge` serves the React app the same REST and WebSocket contract 0.1.x did, so the
renderer's client code is unchanged apart from the port.

| Route                                                  | Since | Notes                                                              |
| ------------------------------------------------------ | ----- | ------------------------------------------------------------------ |
| `GET /health`                                          | M0    | version, schema version                                            |
| `GET /status`, `GET /ws`                               | M2    | one snapshot source for both; a status frame every 5 s             |
| `POST /recording/stop`                                 | M2    | finalize, skip the rest of the match, stop an output it lost track of |
| `GET /matches`, `/matches/{id}`, `/markers`, `/pauses` | M2    | filters: `bucket`, `result`, `q`, `from`, `to`                     |
| `PATCH`, `DELETE /matches/{id}`                        | M2    | star; delete under the lock, files before rows, or 202 queued      |
| `GET /matches/{id}/video/stream`                       | M2    | HTTP Range, capped at 4 MB a response                              |
| `GET /buckets/counts`                                  | M2    | always all eight keys                                              |
| `GET /clips`, `/matches/{id}/clips`, `PATCH`, `DELETE` | M2    | `clip.deleted` goes to every open view                             |
| `GET /clips/{id}/video/stream`, `/clips/{id}/thumb`    | M2    | same containment check as the match stream                         |
| `POST /matches/{id}/clips`                             | M3    | queues a cut and answers 202 with the pending row                  |
| `POST /matches/{id}/enrich`                            | M3    | retries a match's lookup; new in the remake                        |
| `GET`, `PUT /settings`                                 | M2    | partial update; storage paths probed before the settings lock      |
| `GET /storage/usage`                                   | M2    | per-drive used, starred, free, total; size of a `folder`'s drive   |
| `GET /obs/preview`, `GET /audio/inputs`                | M4    | a null frame and an empty list while OBS is down; asking wants OBS |
| `GET /setup/gsi`                                       | M4    | the listener address the cfg points at; saves no token             |
| `POST /setup/gsi/install`, `/setup/gsi/install-manual` | M4    | Dota not found is an answer, not an error                          |

The frames on `/ws` are `status`, `match.recorded`, `match.deleted`, `match.enriched`,
`match.enrichFailed`, `clip.created`, `clip.progress`, `clip.ready`, `clip.deleted`,
`delete.failed`, `retention.swept` and `error` (the low-disk warning). An archive pass holds the
maintenance lock for minutes, so deletes go through a queue in the core (`bridge.DeleteQueue`): one
worker runs them in the order they came, a request waits at most half a minute for its own and is
then answered 202 `queued`, and `/status` lists the pending ids so the window marks those rows.
`match.deleted` / `clip.deleted` tell every open view when a delete lands, and `delete.failed` says
why a queued one didn't, kept for the next window when none is open. A quit gives the pending deletes
ten seconds to run once the storage passes stop, and the unattended update install waits until none
is left. A client that stops reading is dropped rather than waited on, because events are
published from inside the state machine.

## Background work

Each of these is a loop the core starts and cancels; none of them is on the path that records.

| Loop     | Runs                                    | Does                                                                      |
| -------- | --------------------------------------- | ------------------------------------------------------------------------- |
| Clips    | on request, plus a sweep every minute   | one ffmpeg cut at a time; a cut interrupted by a quit is redone at boot   |
| Enricher | at once, every minute, and after a save | asks OpenDota for pending matches, two at a time                          |
| Archiver | 30 s after start, then every 2 minutes  | moves the oldest recordings off a full recording folder to archive drives |
| Sweeper  | 1 minute after start, then hourly       | deletes unstarred recordings over budget (event games, then losses, then the oldest, the last 7 days after all of them); checks free space |

Enrichment retries in two lanes. The fast lane is 0.1.x's ten attempts over about three hours. A
match that runs out of those is no longer failed: it is tried every six hours until a week after it
was recorded, because an OpenDota outage of a few hours used to strand real matches in Unsorted for
good. A match that still fails can be retried by hand from its right-click menu.

The sweeper's budget counts only what it may delete: a recording under one of the app's storage
folders, on a drive that answers, outside every read-only folder. 0.1.x also counted a row whose
file lay somewhere else. It could never free those bytes, so it deleted recordings that fit the cap
to make up for them, every hour. Recordings on an archive drive the user removed are neither counted
nor swept, because the drive's own cap went with it. Those in a former video folder still are both: the
main cap covers them.

The archiver and the sweeper do not run in a dry run. A dry run watches matches another app is
recording and may be shown that app's library, and it must never delete or move a recording on its
own.

Caps are capped too: a storage cap above 2,147,483,647 GB (0.1.x's limit) is refused, and the
conversion to bytes saturates instead of wrapping. A wrapped cap used to read as a negative budget,
and the sweeper then deleted every unstarred recording.

Crash recovery adopts a recording no row points at, as a match with no metadata, only when there is
some sign it is this app's. It must have a name the recorder writes, be quiet for two minutes, and
be modified at or after its folder's adoption floor, kept in `orphan-adoption-floors.json` in the
data folder. A folder's first floor is set by the first boot scan that can read it: the later of
that scan's start and just after the newest recorder-named file the folder already holds, so a
clock running behind at that boot can't let the folder's older files in on a later one. A folder
the boot can't read gets no floor until a boot that can. So an upgrade never adopts older files,
and a folder newly chosen in Settings never adopts what it already held. A folder's floor is
dropped at the first boot after it stops being a root (an unplugged archive drive still is one),
so a folder chosen again starts from a fresh floor. One exception reaches back, for the link alone:
when the video folder gets its first floor while the journal holds an unfinished session with no
file, that boot may link the session's recording from five minutes before the session started, still
within the session's own window, for instance after an install that killed the app mid-match. The
stored floor stays the scan's, so the import of unclaimed orphans never takes the other files the
user's own OBS wrote there since the crashed match. When the video folder can't be read at all (its
drive isn't mounted yet), such a session stays in the journal for a boot that can read it, and
until then the folder gets no new floor and adopts nothing, so the recording isn't imported as a
row of its own, apart from its markers. Without the floor, a
recording folder pointed at `Videos` adopted the user's own OBS recordings, which carry the same
default names, and retention then deleted them. The asymmetry is the reason: a real leftover that
isn't adopted only stays on disk. One gap is left: a personal OBS recording saved into the folder
after its floor can still be adopted. 0.1.x writes the same file in the same format, so the floors
carry over at cut-over.

The floors only stop new adoptions. Rows that 0.1.x versions from before them already adopted, as
plain matches with no metadata, may be the user's own OBS recordings, and retention would still
delete or move them. So the first boot with saved floors releases them once: an unstarred adopted
row older than its folder's floor leaves the library and its file stays where it is (a row with
clips keeps itself and its clips and drops only its video). This app's own residue, the source of an
archived copy whose row stays, and a row with a clip still being cut are kept. The source is kept
when its copy reads whole, and also when the copy is cut short or can't be read: that file may be
the match's only whole original, and this app never moves a row back onto an original (0.1.x
releases the row and its orphan scan puts the copy's row back on the file instead). The boot writes
`orphan-adoption-release.json` in the data folder after the change commits, and either app skips the
release once that file exists, so it runs once whichever app boots first. It waits for a later boot
only while a recording that crashed with no file is still in the journal and the video folder had no
floor when the boot began, since linking that recording may reach back past where the folder's floor
will be. That wait has no bound (a video folder on a drive that mounts after sign-in can't be read at
any boot), so until the release has run in a process, recovery holds the rows it would look at, and
the sweeper and the archiver neither delete nor move them. They still count against the caps, as
starred rows do.

## What the window can't do for itself

The page reaches the recorder over the loopback API. A few things need the process instead, and
those are methods on `shell.Host`, bound by Wails behind the same `window.dotarec` interface the
0.1.x preload exposed:

| Binding                                | Does                                                                    |
| -------------------------------------- | ----------------------------------------------------------------------- |
| `BridgeToken`                          | hands the page this launch's API secret                                 |
| `SelectFolder`                         | the native folder picker                                                |
| `RevealPath`                           | Explorer with the recording selected, after a path check                |
| `GetLaunchAtLogin`, `SetLaunchAtLogin` | the preference, and the user's `Run` key entry (`dotarec.exe --hidden`) |
| `GetAutoUpdate`, `SetAutoUpdate`       | the background-download preference                                      |
| `GetUpdateState`, `CheckForUpdates`    | the updater's state; changes are pushed as the `updates:state` event    |
| `InstallUpdateNow`                     | runs the staged installer and quits, never during a match               |
| `OpenReleaseNotes`                     | the release page, with the URL built here from a version                |

The two preferences live in `app-prefs.json` beside `settings.json`. 0.1.x kept a file of the same
name and keys, but in Electron's own folder, `%APPDATA%\@dota-recorder\app`. Only a copy the
installer put on the machine acts on them. A build run from a source tree keeps them but neither
registers itself at sign-in nor updates itself: the first would point Windows at a build folder,
and the second would install over the real app from one. A release version doesn't tell the two
apart, since `task build` stamps one too, so the test is the installer's `uninstall.exe` beside the
exe.

### The updater

0.1.x used electron-updater. The Go app has its own, `internal/update`, with the same policy:

- It reads GitHub's latest published release, takes the installer and `checksums.txt`, and offers
  the release only when it is newer by semver. Drafts and pre-releases are never offered.
- A background download needs auto-update on. A manual check always runs. Nothing downloads or
  installs while a match is arming, recording or stopping, or while the recorder can't be asked.
- The download is verified against the SHA-256 in `checksums.txt`, and again right before it is
  run. A mismatch deletes the file. The recorder is asked whether a match is on only after that
  second check, since hashing the installer takes seconds and a match can start in them.
- A staged update installs when the user asks, or unattended once the app has been idle in the tray
  for ten minutes: nothing recording, OBS not wanted, no window. After an unattended install the
  new version comes back in the tray.
- Installing means starting the NSIS installer with `/S /UPDATE` and quitting. The installer waits
  for the app to go, replaces it, skips the firewall step (which would raise a UAC prompt), and
  starts the new version.
- A dry run never updates itself, unattended or by hand, since the installer would start the new
  version without `--dry-run`.
- An installer or uninstaller the user starts by hand asks before it closes a running copy, then
  closes it as a window close would (so the app shuts down as on a quit: OBS is ended and the next
  launch links a recording in progress from the journal), and forces it only after about 20
  seconds. It looks only at the current user's copy, and calls every helper program
  by its full System32 path, so a `taskkill.exe` saved beside it in Downloads never runs.

`tools/release` checks a release before it is published, using the updater's own checksum parser,
so a release the updater would choke on can't be uploaded by mistake.

A release also carries a `latest.yml`, which this updater never reads. It is for the electron-updater
inside 0.1.x, so that those installs can update into this app once a 0.1.x release points its feed
here. That updater starts the installer as `--updated /S --force-run`, which the installer handles
as it handles `/S /UPDATE` (`build/windows/update-args.nsh`). The cut-over runbook has the rest.

## Security model (unchanged in scope)

Loopback binding does not stop a _browser page_ from fetching `127.0.0.1`, so that is the vector the
design defends; a hostile process running as the same user is explicitly out of scope.

- The bridge requires a per-launch 256-bit token, compared constant-time, on every request: the
  `X-Dotarec-Token` header, or `?token=` for the WebSocket handshake and `<video>`/`<img>` sources
  that cannot set headers. The renderer gets the token through a Wails binding (`BridgeToken()`);
  it is never persisted.
- The bridge answers only to the Wails window's origin, `http://wails.localhost` (with the Vite port
  added under `task dev`), and there is no unauthenticated mode. The GSI listener serves `/gsi`
  only, so bridge endpoints are never reachable on the unauthenticated port.
- GSI frames carry their own installed token, also compared constant-time; unauthenticated frames
  are dropped without counting toward the feed's liveness.
- File serving and deletion stay containment-checked against the configured storage roots.

## Coexistence with the installed 0.1.x

Up to commit `fcaf846` the Go app had a separate identity, the right-hand column, so it could
run beside an installed Dota 2 Recorder without touching it. Step 4 of the cut-over gave it 0.1.x's
own, the left-hand column, and since then the two can't run side by side:

| Item            | 0.1.x                               | Go remake                              |
| --------------- | ----------------------------------- | -------------------------------------- |
| Product name    | Dota 2 Recorder                     | Dota 2 Recorder (Go)                   |
| Data dir        | `%APPDATA%\dota-recorder`           | `%APPDATA%\dota-recorder-go`           |
| OBS copy        | `%LOCALAPPDATA%\dota-recorder\obs`  | `%LOCALAPPDATA%\dota-recorder-go\obs`  |
| Default videos  | `Videos\Dota2Rec`                   | `Videos\Dota2RecGo`                    |
| GSI port        | 3223                                | 3323                                   |
| Bridge port     | 3224                                | 3324                                   |
| obs-websocket   | 4466                                | 4467                                   |
| GSI cfg         | `gamestate_integration_dotarec.cfg` | `gamestate_integration_dotarec_go.cfg` |
| NSIS GUID / dir | electron-builder's                  | its own                                |

The two apps never open the same database file. To try the Go app on a real library before
cut-over, `tools/import-legacy` copies the 0.1.x database and the user's settings across as files
(recordings stay where they are, `video_path` is absolute) and marks 0.1.x's folders read-only in
the Go app's settings: it plays from them and never deletes, moves or budgets anything in them,
because 0.1.x is still managing those files. At cut-over nothing is imported:
`tools/import-legacy -merge-back` first adds what the Go app recorded, cut and starred during the
soak to the 0.1.x library, and the Go app then takes over the 0.1.x data folder and opens its
database in place. [M5-soak-and-cutover.md](M5-soak-and-cutover.md) has both procedures. The
videos folders differ because the orphan scan adopts recordings it finds in its own folders.

Two Game Capture hooks on one Dota conflict, so only one app may record a match. `dotarec.exe
--dry-run` ingests GSI, runs the state machine and writes the journal without ever starting OBS, so
it can watch matches 0.1.x is recording; each one ends as a row with no video. Up to `fcaf846` the
app also held its OBS back, without the flag, while 0.1.x and Dota were both running. Step 3 of the
cut-over removed that guard, and step 4 gave the app 0.1.x's ports and data folder, so a later build
can't run beside 0.1.x at all, with the flag or without: it stops at start on a port 0.1.x holds.

## Parity checklist

These are the behaviors 0.1.x fixed, each ported one for one with its test before its production
code (the milestone that owns it in brackets). The 0.1.x document explains each in depth.

- The recording anchor: recording starts at obs-websocket's `OUTPUT_STARTED`, stamped on the
  monotonic clock; every marker offset and the duration derive from it; the wall clock is for
  display and storage only; `game_clock` is a label, never offset math. [M1]
- Exactly one finalize under concurrency (the GSI goroutine, the watchdog, the manual stop), as a
  `-race` test. [M1]
- The 30 s force stop keyed to the last _authenticated_ frame. [M1]
- On-demand OBS: wanted while `dota2.exe` runs or a frame arrived within 30 s, stopped after 90 s
  unwanted, never while recording; audio captures attached only while recording, and only
  for the sources switched on in the mixer. [M1]
- Self-healing OBS: the render probe before recording, written-bytes supervision while recording,
  the healer's 3-minute spacing and 3-per-hour cap, relaunch budget refilled after 2 stable
  minutes, `--multi` so no click is needed. [M1] New in the remake: when OBS crashes mid-match the
  part already written is kept on the match's row, named by the path `OUTPUT_STARTED` reported, and
  the next in-match frame starts recording on the relaunched OBS; the recording flag clears when the
  OBS process exits, so a dead OBS no longer counts as busy and its relaunch budget can refill. A
  crashed OBS can also keep its process, behind its crash message box: a recording that writes nothing
  for 30 s restarts OBS even if it still renders, and so does a wanted OBS unreachable for a minute.
- Durability: the recording journal, crash recovery with the mtime quiescence rule, finalize as one
  transaction on the writer handle, `BEGIN IMMEDIATE` so `busy_timeout` engages. [M1]
- Forward-only migrations keyed on `PRAGMA user_version`, each preceded by a WAL checkpoint and a
  timestamped file backup; a 0.1.x database opens untouched. [M1]
- Game Capture bound to `Dota 2:SDL_app:dota2.exe` in window mode, inner-fit bounds re-asserted on
  every connect (the 4K crop and the wrong-app capture). [M1]
- Range streaming for playback, clip thumbnails, the status WebSocket with its first frame always
  the status, and the origin allow-list. The window has a real http origin under Wails, so the
  `null` / `file://` Origin quirk of the packaged 0.1.x cannot occur. [M2]
- Clips: stream-copy cut with `-ss` before `-i`, x264 veryfast fallback, 480 px thumbnail; the
  rampage detector and clip queue. ffmpeg runs in the Job Object, so it dies with the app. [M3]
- Retention: files deleted before rows, offline drives excluded, per-item failures skipped; the
  archiver's move residue reconciled at boot. [M3]
- OpenDota enrichment with the retry queue, plus the re-enrich path for permanently failed matches
  (new in the remake). [M3]
- Setup: Steam discovery through the registry, the GSI cfg template at 10 Hz with its token, the
  launch-option helper; the audio mixer defaults (mic and desktop off). The cfg has its own file and
  block name until cut-over, so Dota feeds both apps. [M4]
- Updater: GitHub release JSON, SHA-256 from checksums.txt, the feed re-check after a download, the
  idle unattended install, never during a match. [M4]
- Installer: OBS and ffmpeg inside, the loopback firewall rule, a WebView2 bootstrapper for a
  Windows without the runtime, an uninstall that leaves the library alone. [M4]
