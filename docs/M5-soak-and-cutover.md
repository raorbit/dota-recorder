# M5: soak and cut-over

M0 to M4 built the Go app to feature parity with 0.1.20. Everything in them was verified with
automated tests, and M2 once in the real window on sample data. Nothing has yet recorded a real
match, no installer has been run, and no update has been installed. M5 is where that happens. This
is the runbook: what has to be checked by a person, in what order, how to run the two apps side by
side safely, and every step of the cut-over.

Nothing here has been done. Each step says what would count as passing.

## 1. What is and isn't verified

| Area                                         | Automated tests | Real window      | Real match / real hardware      |
| -------------------------------------------- | --------------- | ---------------- | ------------------------------- |
| Tray, window lifecycle, idle footprint (M0)  | spike gate      | yes              | yes (footprint measured)        |
| GSI ingest, state machine, journal, recovery | yes, with race  | no               | no                              |
| OBS control, scene setup, healing            | yes, with race  | no               | a replayed match only           |
| Library, playback, markers, delete (M2)      | yes, with race  | yes, sample data | no                              |
| Clips, enrichment, retention (M3)            | yes, with race  | no               | no (ffmpeg cut tested for real) |
| Setup, preview, audio pickers (M4)           | yes             | no               | no                              |
| Updater, sign-in start, folder picker (M4)   | yes             | no               | no                              |
| Installer, release workflow (M4)             | builds, checks pass | no               | never run                       |

## 2. Checks that need a person, in order

Do them in this order: each one is cheaper than the next and catches what would waste the next.

1. **One real match, Go app recording.** Quit 0.1.x (two Game Capture hooks on one Dota conflict,
   and the Go app refuses to start its OBS while 0.1.x and Dota are both running). Run
   `bin\dotarec.exe`, install the GSI cfg from its settings page, restart Dota, play or spectate a
   match. Pass: a recording with picture and sound, kill and death markers that seek to the right
   moments, the match enriched from OpenDota within a few minutes, and a clean log
   (`%APPDATA%\dota-recorder-go\log`). This is the check M1 has been waiting on.
2. **The window, by hand.** With that match in the library: play, seek, cut a clip from the player
   and watch its progress, star, delete, the settings pages (scene preview, audio pickers, the
   folder picker), close to tray and reopen. Pass: nothing that 0.1.20 does is missing or broken.
   Launch at sign-in and updates do nothing in a copy run from `bin\`, on purpose, so they wait
   for the next two checks.
3. **The installer on a clean Windows user.** `task fetch`, `task package`, then run the installer
   as a user who has never had either app. Pass: it installs without the firewall prompt failing
   the install, the app starts, OBS is copied on first run, a match records, launch at sign-in
   brings it back in the tray after signing out and in, and the uninstaller leaves the library and
   removes the rest.
4. **An update from a staged release.** Publish a real release, install it, then publish a newer
   one (section 5 says how to keep this from reaching anyone else). Pass: the app finds it,
   downloads and verifies it, "Restart to update" installs it and the app comes back; then again
   unattended, idle in the tray, and the app comes back in the tray.
5. **A week of real matches** (the soak, next section).

## 3. The soak

The goal is a week of real matches on the Go app with 0.1.x still installed as the fallback, and
the footprint table measured rather than estimated.

### Bringing the library across

```
go run ./tools/import-legacy
```

This copies the 0.1.x database into the Go app's data folder and copies the user's settings. The Go
app must be closed; 0.1.x can keep running. What it guarantees:

- **The 0.1.x folder is only read.** The database and its write-ahead log are copied as files and
  SQLite never opens the originals. A copy made while 0.1.x was writing is detected and retried.
- **The recordings stay 0.1.x's.** Their folders become read-only to the Go app: it plays them, and
  never deletes, moves or counts them against a budget. Deleting such a match in the Go window
  removes it from the Go library and leaves the file.
- **Each app keeps what is its own.** The OBS connection, the GSI token and every folder setting
  are not copied. The Go app keeps recording into `Videos\Dota2RecGo`.
- A recording 0.1.x is in the middle of is left out, so the Go app's crash recovery can't claim it.
- It refuses if the Go library already has recordings (`-replace` overrides and keeps the old
  database beside the new one), or if the Go app records into a folder 0.1.x also uses.

The import is a snapshot. Matches 0.1.x records afterwards don't appear in the Go library, and
nothing flows back.

### Which app records

Only one app can capture a match. Two ways to run the week:

- **Go records, 0.1.x is closed.** This is the real test. Start 0.1.x again whenever you want the
  fallback; quit the Go app first.
- **0.1.x records, Go watches** (`dotarec.exe --dry-run`). The Go app ingests the same GSI feed,
  runs its state machine and journals each match with no video, and never starts OBS. Useful for a
  few days first, to compare what each app thought happened in the same match: start and end
  times, markers, splits. A dry run never sweeps or archives.

Dota posts to both apps at once because each has its own cfg file (`gamestate_integration_dotarec.cfg`
and `gamestate_integration_dotarec_go.cfg`).

### What to measure

`powershell -File scripts\measure-footprint.ps1` after a fresh launch, in each state of the plan's
table. The targets:

| State                     | 0.1.20          | Target           | M0 measured        |
| ------------------------- | --------------- | ---------------- | ------------------ |
| Idle in tray, Dota closed | 419 MB, 4 procs | 30 MB, 1 process | 19.6 MB, 1 process |
| Window open               | about 500 MB    | 170 MB           | 357 MB             |
| Recording                 | 419 + OBS       | 30 + OBS         | not measured       |
| Cold start to tray        | 1.6 to 3.5 s    | under 0.5 s      | 44 to 119 ms       |

The window-open number missed its target in M0 and has not been revisited. It is the one open
footprint question; the idle state, where the app spends its life, is where the win is.

### What would stop the cut-over

A match that 0.1.x would have recorded and the Go app lost or split; a recording that plays black
or silent; markers that seek to the wrong place; a recording deleted that should not have been; an
update that leaves the app not running.

## 4. Cut-over

One deliberate step, after the soak. The Go app takes over the original identity, so existing
installs become the Go app through the updater they already run and keep their library in place.
None of this is built yet, on purpose: it changes what the installed 0.1.x on real machines does.

### Identity: every place it is written

| What                    | Now (coexisting)                                                 | At cut-over                         | Where                                                                                                              |
| ----------------------- | ---------------------------------------------------------------- | ----------------------------------- | ------------------------------------------------------------------------------------------------------------------ |
| Product name            | Dota 2 Recorder (Go)                                             | Dota 2 Recorder                     | `internal/appinfo`, `installer.nsi`, `build/windows/info.json`, `frontend/index.html`                              |
| Single-instance id      | `dev.dotarec.recorder.go`                                        | the 0.1.x appId                     | `internal/appinfo`, `build/windows/wails.exe.manifest`                                                             |
| Data folder             | `%APPDATA%\dota-recorder-go`                                     | `%APPDATA%\dota-recorder`           | `internal/appinfo`, `installer.nsi` (uninstall), `scripts/`, the issue template                                    |
| OBS copy                | `%LOCALAPPDATA%\dota-recorder-go\obs`                            | `%LOCALAPPDATA%\dota-recorder\obs`  | `internal/appinfo`, `installer.nsi`                                                                                |
| Default video folder    | `Videos\Dota2RecGo`                                              | `Videos\Dota2Rec`                   | `internal/appinfo`                                                                                                 |
| GSI port                | 3323                                                             | 3223                                | `internal/appinfo`, `scripts/gsi-replay.mjs`, `scripts/spike-gate.ps1`                                             |
| Bridge port             | 3324                                                             | 3224                                | `internal/appinfo`, `frontend/src/api/client.ts`, `wails-bridge.ts` and its test, the CSP in `frontend/index.html` |
| obs-websocket port      | 4467                                                             | 4466                                | `internal/settings` (`ManagedOBSPort`), `installer.nsi` (firewall rule)                                            |
| GSI cfg                 | `gamestate_integration_dotarec_go.cfg`, block `dota-recorder-go` | the 0.1.x file and block            | `internal/setup`                                                                                                   |
| Install folder and GUID | `Programs\dota-recorder-go`, its own GUID                        | the 0.1.x ones                      | `installer.nsi`                                                                                                    |
| Installer name          | `Dota-2-Recorder-Go-Setup-X.Y.Z.exe`                             | to be decided with the feed (below) | `installer.nsi`, `internal/update` (a test ties the two together)                                                  |
| Window class            | `DotarecGoWindow`                                                | any                                 | `internal/shell`, `scripts/spike-gate.ps1`                                                                         |

The ports, the data folder and the product name are constants read in a dozen places. Changing
them is mechanical, and the tests name most of them, so a missed one fails.

### Steps

1. **Remove the coexistence guards.** `legacyIsCapturingDota` in `internal/core` (the Go app's OBS
   refuses to start while 0.1.x and Dota run) and `LegacyExecutable` in `internal/appinfo`.
2. **Switch the identity** per the table.
3. **Adopt the library in place.** With the data folder switched, the Go app opens the real
   `%APPDATA%\dota-recorder` database and `settings.json` directly. That is what the schema and
   settings compatibility was kept for, and it needs no import. `app-prefs.json` has the same name
   and keys in both apps. Things to handle on that first launch:
   - the settings carry 0.1.x's OBS password and port: rewrite the OBS config for the Go app's OBS;
   - the settings may carry `readOnlyDirs` from a soak import in the *other* data folder: they
     don't, because that folder is abandoned, but a user who soaked should not have their real
     library read-only. Clear the key at cut-over.
   - 0.1.x's journal may hold a recording that was live when it was last killed: crash recovery
     handles that already, and it is the same code path as any crash.
4. **Take over the install.** The installer runs the 0.1.x uninstaller silently (its
   `QuietUninstallString` from the registry), removes the extra `_go` GSI cfg from Dota's folder,
   removes 0.1.x's sign-in entry, and installs into the original location. Electron's login item
   and this app's `Run` value have different names; remove the old one.
5. **Point existing installs at the new releases.** Ship a final 0.1.x release whose update feed is
   this repository. 0.1.x updates through electron-updater, which reads a `latest.yml` (version,
   file name, SHA-512, size) from the release, not `checksums.txt`. So for at least that one
   hand-over release, a release here must also carry a `latest.yml` describing the Go installer,
   and the installer name must be the one that file names. `tools/release` does not write
   `latest.yml` yet; it needs to, and the verifier needs to check it, before this step.
   electron-updater also starts the installer with its own arguments (as far as I know `--updated`,
   `/S` and `--force-run`, never this app's `/UPDATE`), so the installer has to treat those the way
   it treats `/UPDATE`: no firewall prompt, and start the app afterwards. Confirm the arguments
   against the electron-updater version 0.1.20 ships before relying on this.
6. **Verify on a machine that has 0.1.20 installed with a real library**: it updates itself to the
   Go build, the library is all there, the next match records, and the old install is gone.
7. **Retire.** Archive `dota-recorder` with a README pointer. Rename the repositories later if the
   original name is wanted back; the updater's feed (`appinfo.ReleaseRepo`) follows the rename.

### Decisions still open

- **Code signing.** The plan accepted the SmartScreen click-through for now and signing before a
  public launch. An unsigned Go exe is flagged more often than an unsigned Electron one, and the
  hand-over in step 5 runs an unsigned installer through electron-updater. Worth deciding before
  that step, not after.
- **Navigation lockdown.** 0.1.x denied popups and blocked the window from navigating away from
  its page. Wails v3.1.0 has no navigation veto. The page has a strict CSP and no external links,
  and Wails dispatches bound calls only from its own origin, but this has not been tested.
- **Window-open memory.** 357 MB against a 170 MB target, from M0.
- **The installer has been built once and never run.** With OBS 32.1.2 and ffmpeg inside it came
  to 170 MB (0.1.20's is 344 MB; the plan estimated about 250), `makensis` took under three minutes,
  and `tools/release` wrote its checksums and passed it. Whether it installs is check 3 above.
