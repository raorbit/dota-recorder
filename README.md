# Dota 2 Recorder (Go)

The Go remake of [Dota 2 Recorder](https://github.com/raorbit/dota-recorder): a local-only Windows
app that auto-records every Dota 2 match from Game State Integration, tags your kills and deaths on
the VOD timeline, and lets you click a marker to jump straight to that moment. This repo rebuilds the
Electron + Java version as **one Go process** — recorder core, system tray, and a WebView2 window
that exists only while it is open — for footprint. The React UI, the SQLite schema and the bundled
OBS and ffmpeg carry over unchanged.

| State                         | 0.1.20 (Electron + JVM) | Target                  |
| ----------------------------- | ----------------------- | ----------------------- |
| Idle in the tray, Dota closed | 419 MB over 4 processes | one process under 30 MB |
| Cold start to the tray icon   | 1.6–3.5 s               | under 0.5 s             |

- **Plan:** [Dota 2 Recorder — Go remake plan](https://claude.ai/artifact/UREp6zp59Fd1mke874Yy2w)
  (milestones M0–M5, stack choices, coexistence and cut-over).
- **What's left:** [docs/M5-soak-and-cutover.md](docs/M5-soak-and-cutover.md): the checks that need
  a person, how to run beside 0.1.x for a week, and the cut-over, step by step.
- **Design:** [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) — the process model and what carries
  over from 0.1.x.
- **Upstream:** [raorbit/dota-recorder](https://github.com/raorbit/dota-recorder) keeps shipping
  0.1.x until cut-over. This repo was cloned from it with full history, so the Java core and the
  Electron shell stay reachable: `git show 8fab76a:ARCHITECTURE.md`, `git show 8fab76a:core/`.

## Status

**M4 — setup, settings, updater, packaging.** The M0 gate passed ([results](docs/M0-spike.md)), M1
added the record path, M2 the library and playback, and M3 clips, enrichment and retention. The app
now finds Dota and installs its GSI cfg, shows the scene preview and the audio device pickers,
starts at sign-in when asked, updates itself from GitHub releases, and ships in an installer that
carries OBS and ffmpeg. Every feature of 0.1.20 has a Go counterpart; what remains is M5, a week of
real matches beside 0.1.x and the cut-over. None of M1 to M4 has recorded a real match yet, and the
installer has not been run. `dotarec.exe --dry-run` watches matches without starting OBS, which is
how a build up to `fcaf846` ran beside an installed 0.1.x; a dry run never sweeps or archives.

## Layout

```
cmd/dotarec/          main: wires core, tray and window (imports Wails)
internal/shell/       tray, toasts, window lifecycle (imports Wails)
internal/appinfo/     the app's identity: name, ports, data folders
internal/logging/     log/slog into one capped file
internal/bridge/      REST + WebSocket API on 127.0.0.1:3224, token filter, origin allow-list
internal/gsi/         Game State Integration ingest on 127.0.0.1:3223
internal/fsm/         match state machine, force-stop watchdog, journal, crash recovery
internal/obs/         goobs wrapper, demand, healer, scene configurer, config writer, encoder probe
internal/store/       SQLite (writer + reader handles), migrations, repositories
internal/clip/        ffmpeg clipper, rampage detector, clip queue
internal/enrich/      OpenDota client and retry queue
internal/retention/   sweeper, archiver, low-disk state
internal/setup/       Steam discovery, GSI cfg installer, launch options
internal/update/      the self-updater: release feed, download, checksum, install policy
internal/legacy/      copies a 0.1.x library in for the soak, without writing to the 0.1.x folder
internal/procs/       memory release; process enumeration, Job Object, taskkill fallback
frontend/             the React app (Vite, vitest, eslint, prettier)
build/                Wails config, NSIS script with the firewall rule, icons
tools/                fetch-obs, fetch-ffmpeg, fetch-hero-icons, the release checker and import-legacy as `go run` programs
scripts/              measure-footprint.ps1, spike-gate.ps1, gsi-replay.mjs
docs/                 ARCHITECTURE.md, milestone notes, media
```

Only `cmd/dotarec` and `internal/shell` may import Wails (a test enforces it);
every other package builds and tests without it, so the two-process fallback (a window-only child)
stays cheap if the one-process model ever has to go.

## Building

Requires Go 1.26+, Node 22+, [Task](https://taskfile.dev), [Wails v3](https://v3.wails.io)
(`wails3`) and NSIS (for `task package`). cgo stays off in the product: every dependency is pure Go,
so `go build` needs no C toolchain and yields one static exe. The race detector is the exception;
`task test` uses it when gcc is installed and says so when it isn't.

```sh
task fetch     # OBS, ffmpeg and hero portraits (pinned versions, sha256-verified) into build/
task dev       # Vite dev server + the app, with hot reload
task test      # go vet, go test (-race with gcc) + the frontend typecheck, vitest and eslint
task build     # bin/dotarec.exe with the frontend embedded
task package   # the NSIS installer under bin/
task release   # task package, then bin/checksums.txt, bin/latest.yml and the release checks
```

`task dev` and `task build:debug` open a WebView2 debugging port on 9333. After `task build`,
`powershell -File scripts/spike-gate.ps1` re-runs the footprint and window-lifecycle checks, which is
worth doing after a Wails upgrade.

## Releasing

The app updates itself from the latest published GitHub release, which must be tagged `vX.Y.Z` and
carry `Dota-2-Recorder-Setup-X.Y.Z.exe` and a `checksums.txt` holding its SHA-256. A release
missing either shows every installed copy an update error, so `tools/release` checks them before
anything is published.

A release also carries a `latest.yml`. This app never reads it. It is what the electron-updater inside
0.1.x reads. Every 0.1.x install looks for its updates in the repository named `raorbit/dota-recorder`,
so once this repository has been given that name, the first release published here updates those
installs into this app, by themselves, and that can't be taken back
([docs/M5-soak-and-cutover.md](docs/M5-soak-and-cutover.md), step 7). Until then nothing reads it.

1. Bump the version in `frontend/package.json`. The same version also sits in
   `frontend/package-lock.json` (twice) and `build/windows/info.json` (four times, the exe's file
   properties); the release check fails if any of them disagree.
2. Merge, then tag the merged commit on main and push the tag: `git tag vX.Y.Z && git push origin vX.Y.Z`.
3. The `package` workflow builds the installer, writes `checksums.txt` and `latest.yml`, verifies all
   three against the tag, and creates a **draft** release with them attached.
4. Check the draft (notes, assets, ideally install it), then publish it. Both updaters ignore drafts,
   so nothing reaches installed copies before that.

Locally, `task fetch` then `task release` does the same build and checks, and prints the `gh release
create` command that publishes the result. `task release -- -latest X.Y.Z` also checks the version is
newer than the latest published release.

## Identity: this build is Dota 2 Recorder

Since step 4 of the cut-over this build carries 0.1.x's own identity: product name "Dota 2
Recorder", electron-builder's uninstall key and install folder, data in `%APPDATA%\dota-recorder`,
its OBS copy in `%LOCALAPPDATA%\dota-recorder\obs`, GSI on port 3223, the UI bridge on 3224 and
obs-websocket on 4466. An install of 0.1.x that updates into it keeps everything where it is.

**So it can't run beside 0.1.x, and a copy started from `bin\` opens the real library** of whoever
is signed in: their database, their settings, their recordings' folders. Until the hand-over, run
a build from this commit or later only as a Windows user that has no 0.1.x library to lose. The
app takes its two ports before it opens the database, so a launch while 0.1.x is running stops with
a "port in use" dialog and changes nothing; with 0.1.x closed, nothing stops it.

The build that could run beside 0.1.x, under a name, folders and ports of its own ("Dota 2
Recorder (Go)", `%APPDATA%\dota-recorder-go`, 3323, 3324 and 4467), is commit `fcaf846`.
[docs/M5-soak-and-cutover.md](docs/M5-soak-and-cutover.md) has the table of both identities.

## License

The app's own code is [MIT](LICENSE). The bundled OBS Studio (GPLv2) and ffmpeg (GPLv3) keep
their own licenses, which ship next to the binaries.
