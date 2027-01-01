# Dota 2 Recorder

[![Latest release](https://img.shields.io/github/v/release/raorbit/dota-recorder)](https://github.com/raorbit/dota-recorder/releases)

A local-only Windows desktop app that auto-records every Dota 2 match, tags your own
deaths and kills on a timeline, and lets you click a marker to jump straight to that
moment in the recorded video. It bundles and auto-configures its own OBS instance, so
there's no manual OBS setup — point it at your Dota install once and it records in the
background.

![Match library with kill/death markers on the VOD timeline](docs/media/browse-ui.png)

Click a marker and the VOD jumps to just before that moment, so you watch the play unfold:

![Clicking a death marker in fullscreen playback — the video jumps to just before the death](docs/media/seek-fullscreen.webp)

Modeled on [Warcraft Recorder](https://github.com/aza547/wow-recorder), adapted to Dota's
data reality: there's no on-disk combat log, so live
[Game State Integration](https://developer.valvesoftware.com/wiki/Counter-Strike:_Global_Offensive_Game_State_Integration)
(GSI) — a local HTTP feed the game itself pushes once you add Valve's
`-gamestateintegration` launch option — is what drives both recording and tagging. The app
never reads game memory: match data comes only from what Dota chooses to broadcast, and
video comes from stock OBS Game Capture — the same capture hook every Dota streamer
already runs. Its VAC/anti-cheat exposure is exactly that of recording with OBS, which is
to say none in practice.

## Why not just watch the replay?

Dota's built-in replays are what this app replaces for the review loop, and they fall
short of it in three ways:

- **Replays expire.** Valve removes an ordinary match's replay after roughly three months. A VOD
  is a file on your disk: star it and it stays until you delete it. Unstarred ones are kept up to
  a storage cap you set (50 GB by default, about 25 matches), and then the app deletes old ones
  to make room.
- **Seeking in a replay is slow and glitchy.** Jumping forward or back has to re-simulate
  the game — it takes long enough to break flow, and it usually lands with bugged
  effects. Seeking a video with the arrow keys is near instant.
- **Replays don't know where your deaths are.** There's no "jump to my death" — you
  scrub the clock hunting for the fight. Here every kill and death is a marker on the
  timeline, one click away.

Generic capture tools (instant-replay buffers, clip apps) fix the first two but not the
third: you still get an untagged video. Steam's built-in Game Recording does put Dota events
on its timeline, and if a clip now and then is all you want, it may be enough. This app is for
reviewing: each match is its own video in a library with your hero, K/D/A and result, with your
own kills and deaths marked. It has no ads and no account, and
[it never uploads your recordings](#network-activity). Replays keep their own
strengths — free camera, every player's perspective — but for
*die → wonder what happened → click → watch*, a marked-up local VOD wins.

## How it works

```
Window (React in WebView2, exists only while it is open)
   │  REST + WebSocket over 127.0.0.1
dotarec.exe  ── one Go process: recorder core, tray, window lifecycle
   │  spawns + reaps
   ├──────────────► OBS      (bundled, auto-configured, obs-websocket; runs while Dota or the recording settings are open)
   └──────────────► ffmpeg   (bundled; runs only to cut a clip)
   Dota 2 ── GSI HTTP POST ──►  dotarec.exe
```

The whole app is one process. It parses GSI frames into match state, drives an OBS
recording, diffs your kills and deaths into timeline markers, and stores VODs plus markers
in SQLite. OBS runs only while Dota does or the recording settings are open, and the window is
created when you open it and destroyed when you close it, so idle in the tray nothing else
runs. The app binds strictly
to `127.0.0.1`, the bundled OBS's websocket is scoped to loopback by a firewall rule the
installer adds, and there's no server or account — the app never uploads your recordings.

The one design detail worth calling out: seek offsets are computed on a monotonic clock
anchored at OBS's record-start confirmation, never Dota's `game_clock` (which pauses and
rewinds). That's what makes clicking a marker land on the right frame instead of drifting.

See [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) for the design: the process model, the
window lifecycle, and the behaviors carried over from 0.1.x.

## Features

- **Automatic recording** — detects match start from GSI and records in the background;
  there's a stop button in the status card if you want to cut a recording short; the rest of
  that match isn't recorded. A match you leave early is saved after two minutes in the menu.
- **Death/kill markers** — diffs your own kills and deaths into timeline markers, so a
  click seeks the video to the right frame.
- **Browse & review** — filter your match library, multi-select with shift/ctrl-click for
  bulk actions (star, delete), and seek ±10s with the arrow keys in the player.
- **Audio mixer** — a single mixer with game, mic, and desktop sources; mic and desktop
  default off so Discord and system audio don't leak into VODs.
- **OpenDota enrichment** — fills in match metadata from OpenDota after each game.
- **Retention** — a disk-cap sweeper reclaims space by deleting old VODs while keeping
  each match's metadata and markers.
- **Demo matches** — Hero Demo sessions are skipped by default (real matches only); a
  *Record demo matches* setting captures them too. Games you only watch, as a replay or a
  spectator, are skipped as well unless you turn on *Record watched games*.

## Network activity

No server and no account, and the app itself has no telemetry: it never sends your recordings,
markers, match database or Dota account id anywhere. What it sends about your games is the public
Dota **match ID**, and a request for a hero's picture if that hero is newer than your build. The
calls it makes are listed below, along with those made by two programs it runs: the bundled OBS and
Microsoft's WebView2, which draws the window.

**On your machine only (loopback).** How the app, its window, Dota and OBS talk to each other. The
app binds strictly to `127.0.0.1`; the bundled OBS's websocket cannot bind loopback-only, so the
installer adds an elevated Windows Firewall rule scoping its port to loopback — that's the one admin
prompt in the install:

| Channel | Address | Purpose |
| --- | --- | --- |
| Dota 2 → app | `127.0.0.1:3223` | Game State Integration (token-authenticated) |
| window ↔ app | `127.0.0.1:3224` | UI REST + status WebSocket (per-launch bearer token) |
| app ↔ OBS | `127.0.0.1:4466` | obs-websocket, to drive the bundled OBS |

**External, at runtime:**

| Host | When | What's sent | Control |
| --- | --- | --- | --- |
| `api.opendota.com` | After each match is recorded, and again later if OpenDota doesn't have it yet | The public **match ID** and your IP, plus your OpenDota API key if `settings.json` holds one (`opendotaApiKey`, carried over from 0.1.x; the app has no field for it). Fetches the scoreboard for result/stats. Your Dota **account id stays local** (used to find your row in the scoreboard) and is never sent. | Automatic |
| `cdn.cloudflare.steamstatic.com` | **Fallback only** — a hero portrait not in the bundled set (e.g. a hero newer than your build) | One `<hero>.png` image request (your IP + which hero). Portraits ship bundled, so normal use requests nothing here. | Only reached for a not-yet-bundled hero |
| `api.github.com`, `github.com` and GitHub's download host | **Installed copies only** — update checks (~2 min after launch, then every 4 h) and the download of an update; also opening release notes in your browser | Your IP | Settings → General → **Automatic updates** (on by default). After a crash, or when the app can't start, it looks for a newer version even with this off, but doesn't download it |
| `obsproject.com` | Each time the **bundled OBS** starts, which is when Dota does or when you open the recording settings. This is OBS's own doing: it fetches its game-capture compatibility list, streaming-service list and release news | Your IP, the OBS version and a random id OBS makes up to count installations. Nothing about your matches | None in the app |
| Microsoft | While the window is open | Whatever diagnostic data the **WebView2 runtime** sends, as in any app that uses it | The optional part follows Windows Settings → Privacy & security → Diagnostics & feedback |

**External, at install time only.** The window needs Microsoft's WebView2 runtime. Windows 11 ships
it; on a Windows 10 without it, the installer runs Microsoft's own bootstrapper, which downloads it
from Microsoft.

**External, at build time only** — downloads made on the build machine, not by the shipped app:
`task fetch` pulls OBS and ffmpeg from their GitHub releases, and the hero list from OpenDota plus
every portrait from the Steam CDN (bundled so icons render offline).

A Content-Security-Policy also limits what the window can load and connect to: the app on loopback,
and images from the app itself or the Steam CDN.

## Install

1. Download the latest `Dota-2-Recorder-Setup-*.exe` from the
   [Releases](https://github.com/raorbit/dota-recorder/releases) page and run it. The
   installer bundles everything it needs — OBS and ffmpeg — so there's no separate setup.

   > **Windows will warn you** ("Windows protected your PC / Unknown publisher"): the
   > installer isn't code-signed, because signing certificates cost real money for a free
   > hobby project. Click **More info → Run anyway**. Some antivirus engines may flag an
   > unsigned recorder too — to verify a download, each release carries a `checksums.txt`
   > with the installer's sha256 (and `latest.yml` its sha512). If you'd rather not run an
   > unsigned binary at all, the app is fully open source — audit the
   > [network activity](#network-activity) above, or build the installer yourself.

2. Launch the app, open **Settings → Game State Integration**, and click **Set up
   automatically** — it finds your Dota install through Steam and writes the GSI config
   file for you.
3. Add `-gamestateintegration` to Dota's Steam launch options (the same panel shows you
   the exact string to copy) and restart Dota.
4. Optional but worth it: turn on **Launch at login** in **Settings → General**. Without it the app
   doesn't come back after a restart, and a match you play then isn't recorded.

That's it. Start a match and it records. VODs land in `Videos\Dota2Rec` at roughly 2 GB
per match on the default Stream/30 fps quality, and a 50 GB disk cap reclaims space from
unstarred VODs: event games first, then losses, then the oldest, with the last 7 days kept
until nothing older is left. A swept match keeps its metadata and markers. Folder, quality, and cap are all adjustable in Settings.

Uninstalling removes the app but never your data: recordings stay in `Videos\Dota2Rec`
and the match database stays in `%APPDATA%\dota-recorder`.

### Requirements

- Windows 10/11
- Dota 2 with `-gamestateintegration` in its Steam launch options
- A GPU/CPU that can record (the app probes for a hardware encoder, falling back to
  x264 — CPU-only encoding costs real FPS on weaker machines)

Footprint: closed to the tray with Dota not running, the app is one process of about 30 MB
of RAM shortly after launch, and less once Windows trims the idle pages — the window is
destroyed when you close it and the bundled OBS runs only while Dota does or the recording
settings are open. The installer is about 170 MB. `scripts/measure-footprint.ps1` prints the breakdown of a running app.

> **Streaming with your own OBS?** This app runs its own background OBS instance that
> Game-Captures Dota. Ports and config never clash with your install (the managed OBS
> lives in its own profile on a private websocket port), but two Game Capture hooks on
> one game can conflict — if your stream's Dota capture flickers or goes black while the
> app records, switch your streaming OBS to Display Capture for Dota.

## Coming from 0.1.x

Versions up to 0.1.23 were an Electron shell around a Java core. From 0.2.0 on the app is the
one Go process described above: the same window, library, settings and folders, without a JVM
and without Chromium idling in the tray.

An installed 0.1.10 or later with auto-update on is offered this version as an ordinary update,
and 0.1.20 and later install it by themselves while idle. The installer removes the old version
and leaves the match database in `%APPDATA%\dota-recorder` and every recording where it is.
Before it changes anything, the first start of the new version copies the database and settings
as 0.1.x left them into `%APPDATA%\dota-recorder\before-hand-over`.

The Electron + Java code and its releases are at
[raorbit/dota-recorder-legacy](https://github.com/raorbit/dota-recorder-legacy). This repository
was cloned from it with full history, so that tree is also reachable here:
`git show 8fab76a:ARCHITECTURE.md`. [docs/DEVELOPMENT.md](docs/DEVELOPMENT.md) describes how
0.1.x was built and validated, and
[docs/M5-soak-and-cutover.md](docs/M5-soak-and-cutover.md) how the hand-over between the two
was planned, including how to go back.

## Building from source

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

**A build you start is the real app for whoever is signed in.** `task dev` and a copy run from
`bin\` open `%APPDATA%\dota-recorder`, the same database, settings and recording folders an
installed copy uses, and run their own retention over them. They use the same ports too, so
quit the installed copy first: a launch beside it stops with a "port in use" dialog and changes
nothing.

`task dev` and `task build:debug` open a WebView2 debugging port on 9333. After `task build`,
`powershell -File scripts/spike-gate.ps1` re-runs the footprint and window-lifecycle checks, which is
worth doing after a Wails upgrade.

### Layout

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
internal/legacy/      what carried a 0.1.x library across before the hand-over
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

### Releasing

The app updates itself from the latest published GitHub release, which must be tagged `vX.Y.Z` and
carry `Dota-2-Recorder-Setup-X.Y.Z.exe` and a `checksums.txt` holding its SHA-256. A release
missing either shows every installed copy an update error, so `tools/release` checks them before
anything is published.

A release also carries a `latest.yml`. This app never reads it. It is what the electron-updater
inside 0.1.x reads, and every 0.1.x install looks for its updates in this repository, so each
release published here also updates those installs into this app, by themselves. Every release
needs one, not only the first: an install that comes online months later takes whichever release
is the latest by then.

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

## Bundled software

Alongside its own code, the installer redistributes two open-source components, each
running as its own process:

- [OBS Studio](https://obsproject.com) 32.1.2 (GPLv2) does the capture. Its source is the
  [32.1.2 tag](https://github.com/obsproject/obs-studio/tree/32.1.2), and its license text
  ships with the app under `obs/data/obs-studio/license/`.
- [ffmpeg](https://ffmpeg.org) 8.1.2 (GPLv3) cuts clips. It is the
  [gyan.dev](https://www.gyan.dev/ffmpeg/builds/) essentials build,
  [8.1.2 at GyanD/codexffmpeg](https://github.com/GyanD/codexffmpeg/releases/tag/8.1.2), made
  from FFmpeg commit
  [38b88335f9](https://github.com/FFmpeg/FFmpeg/commit/38b88335f99e76ed89ff3c93f877fdefce736c13).
  Its license ships next to the binary at `ffmpeg/LICENSE`.

Those links are the source of OBS and of FFmpeg themselves; the builds also contain other
open-source libraries, x264 among them. If you want the complete corresponding source of
either build, open an issue and I'll provide it.

The open-source libraries and fonts inside the app itself are listed with their licenses in
`THIRD-PARTY-NOTICES.txt`, in the install folder.

## License

The app's own code is [MIT](LICENSE). The bundled OBS and ffmpeg keep their own licenses,
listed above.

This app is not affiliated with or endorsed by Valve. Dota 2 and the hero portraits are the
property of Valve Corporation.
