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
- **Design:** [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) — the process model and what carries
  over from 0.1.x.
- **Upstream:** [raorbit/dota-recorder](https://github.com/raorbit/dota-recorder) keeps shipping
  0.1.x until cut-over. This repo was cloned from it with full history, so the Java core and the
  Electron shell stay reachable: `git show 8fab76a:ARCHITECTURE.md`, `git show 8fab76a:core/`.

## Status

**M0 — bootstrap and spike** (in progress). See [docs/M0-spike.md](docs/M0-spike.md) once the
spike gate has run.

## Layout

```
cmd/dotarec/          main: wires core, tray and window (imports Wails)
internal/shell/       tray, toasts, window lifecycle (imports Wails)
internal/bridge/      REST + WebSocket API on 127.0.0.1:3324, token filter, origin allow-list
internal/gsi/         Game State Integration ingest on 127.0.0.1:3323
internal/fsm/         match state machine, force-stop watchdog, journal, crash recovery
internal/obs/         goobs wrapper, demand, healer, scene configurer, config writer, encoder probe
internal/store/       SQLite (writer + reader handles), migrations, repositories
internal/clip/        ffmpeg clipper, rampage detector, clip queue
internal/enrich/      OpenDota client and retry queue
internal/retention/   sweeper, archiver, low-disk state
internal/setup/       Steam discovery, GSI cfg installer, launch options
internal/procs/       process enumeration, Job Object, taskkill fallback
frontend/             the React app (Vite, vitest, eslint, prettier)
build/                Wails config, NSIS script with the firewall rule, icons
tools/                fetch-obs, fetch-ffmpeg, fetch-hero-icons as `go run` programs
scripts/              measure-footprint.ps1 (+ gsi-replay / verify-release, ported in M1 / M4)
docs/                 ARCHITECTURE.md, milestone notes, media
```

Only `cmd/dotarec` and `internal/shell` import Wails; every other package builds and tests without
it, so the two-process fallback (a window-only child) stays cheap if the one-process model ever
has to go.

## Building

Requires Go 1.26+, Node 22+, [Task](https://taskfile.dev), [Wails v3](https://v3.wails.io)
(`wails3`) and NSIS (for `task package`). cgo stays off everywhere: every dependency is pure Go,
so `go build` needs no C toolchain and yields one static exe.

```sh
task fetch     # OBS, ffmpeg and hero portraits (pinned versions, sha256-verified) into build/
task dev       # Vite dev server + the app, with hot reload
task test      # go test -race ./... + the frontend typecheck, vitest and eslint
task build     # bin/dotarec.exe with the frontend embedded
task package   # the NSIS installer under bin/
```

## Coexistence with the installed 0.1.x

Until cut-over the Go app runs beside an installed Dota 2 Recorder without touching it: product
name "Dota 2 Recorder (Go)", its own NSIS GUID and install dir, data in `%APPDATA%\dota-recorder-go`,
its OBS copy in `%LOCALAPPDATA%\dota-recorder-go\obs`, GSI on port 3323, the UI bridge on 3324 and
obs-websocket on 4467 (0.1.x uses 3223, 3224 and 4466). The two apps never open the same database.

## License

The app's own code is [MIT](LICENSE). The bundled OBS Studio (GPLv2) and ffmpeg (GPLv3) keep
their own licenses, which ship next to the binaries.
