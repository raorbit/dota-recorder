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

Bring the 0.1.x library across first ([Bringing the library across](#bringing-the-library-across)
in section 3), before check 1 records anything. The import refuses a library that already has
recordings, and the way past that, `-replace`, takes what the Go app recorded out of its library.
If checks 1 and 2 have already run, delete the matches and clips they made in the Go window first,
and the import goes through without `-replace`.

1. **One real match, Go app recording.** Quit 0.1.x: two Game Capture hooks on one Dota conflict.
   A build from before step 3 of the cut-over, `fcaf846` or older, refuses to start its OBS while
   0.1.x and Dota are both running; a later one doesn't check. Run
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
   removes the rest. Run the installer once more while the app is in the tray: it should ask before
   closing it, and the app should be gone within a few seconds of OK, not after a 20-second force.
4. **An update from a published release.** This can no longer run before the hand-over. The updater
   asks GitHub without signing in, a private repository answers 404, and the app takes that for
   "no release yet" and reports it is up to date. And this repository goes public only at the
   hand-over, under the name every 0.1.x install reads its updates from (section 4), so from then
   on a published release reaches all of them. What stands in for it: the rehearsal in step 8 of
   the cut-over, before any release, and the second release after the hand-over, which is the
   first update from one Go build to the next. Pass, for that second release: the app finds it,
   downloads and verifies it, "Restart to update" installs it and the app comes back; then again
   unattended, idle in the tray, and the app comes back in the tray.
5. **A week of real matches** (the soak, next section).

## 3. The soak

The goal is a week of real matches on the Go app with 0.1.x still installed as the fallback, and
the footprint table measured rather than estimated.

Everything in this section, and in checks 1 and 2 above, is about the coexisting build: commit
`fcaf846` or older, with a name, folders and ports of its own. A build from step 4 of the cut-over
on has 0.1.x's identity and must not be run on a machine whose 0.1.x library matters (section 4).

### Bringing the library across

```
go run ./tools/import-legacy
```

This copies the 0.1.x database into the Go app's data folder and copies the user's settings. The Go
app must be closed; 0.1.x can keep running. Run it before check 1 in section 2, while the Go library
is still empty. What it guarantees:

- **The 0.1.x folder is only read.** The database and its write-ahead log are copied as files and
  SQLite never opens the originals. A copy made while 0.1.x was writing is detected and retried.
- **The recordings stay 0.1.x's.** Their folders become read-only to the Go app: it plays them, and
  never deletes, moves or counts them against a budget. Deleting such a match or clip in the Go
  window is refused, and the window says why: the file and 0.1.x's entry would both outlive it, so
  it would be back after cut-over. Delete it in the Go app after cut-over, or in 0.1.x before: the
  Go window then lists it without a playable video until cut-over, when 0.1.x's library is the one
  the Go app opens.
- **Each app keeps what is its own.** The OBS connection, the GSI token and every folder setting
  are not copied. The Go app keeps recording into `Videos\Dota2RecGo`.
- **Settings keys and numbers are read as 0.1.x reads them.** A key counts only under its exact
  name, inside each archive drive and audio source too, so one that only differs from a setting in
  letter case (`retentionCapGB` beside `retentionCapGb`) is left out and logged by its key. A number
  setting takes a whole number in quotes, and a number with a fraction cut to a whole one, as 0.1.x
  does. Any other value that doesn't fit its setting makes the file unreadable: the import refuses
  and names the key. The Go app reads its own `settings.json` the same way, and falls back to
  `settings.json.bak` for an unreadable one, and to its defaults only when that is unreadable too.
- **0.1.x's one-time release comes with the library.** A 0.1.x with the adoption floors has
  released, once, the unstarred recordings earlier versions adopted before any floor existed, and
  written `orphan-adoption-release.json` (step 2 of the cut-over). The import copies that file into
  the Go app's data folder as it is, its `"retry"` list included, so the Go app's first start
  doesn't run the release again on the copy and list fewer of 0.1.x's recordings than 0.1.x does.
  A different one the Go app had already written, for the library the import replaces, is kept
  beside it as `orphan-adoption-release.json.before-import.<date>-<time>`. The Go app's
  `orphan-adoption-floors.json` is its own and is left alone. Where 0.1.x has no such file yet (it
  is older than raorbit/dota-recorder#111, or hasn't started since it was updated), the import
  says so: if the Go app has none either, its first start runs the release on the imported library
  and those recordings leave the Go library, their files staying where they are, while 0.1.x keeps
  listing them until it has been updated and started once; if the Go app already has one, it
  doesn't run it again, and may go on listing recordings that 0.1.x later leaves out. A `"retry"`
  list in the Go app's file names rows of the library the import replaced, whose ids the imported
  rows reuse, so the import writes the file again without it and keeps the original as
  `orphan-adoption-release.json.before-import.<date>-<time>`; a file of the Go app's that can't be
  read is left as it is, and the import says so. Either way no recording's file is touched.
- A recording 0.1.x is in the middle of is left out, so the Go app's crash recovery can't claim it.
- It refuses if the Go library already has recordings, or if the Go app records into a folder 0.1.x
  also uses.
- `-replace` imports over a library that holds only an earlier import, and keeps the old database
  beside the new one as `dota-recorder.sqlite.before-import.<date>-<time>`. Stars set in the Go
  window on matches and clips from 0.1.x are kept in the new copy. It refuses while the library has
  anything the Go app recorded or cut itself. Those recordings would leave the library:
  their files stay on disk, but their stars, markers, pauses, OpenDota results and clips would be
  only in the database set aside, and come back only if that file is put back in place.
  `-replace -discard-go-library` goes ahead anyway.

The import is a snapshot. Matches 0.1.x records afterwards don't appear in the Go library, and
nothing flows back during the soak: what the Go app records, cuts and stars reaches 0.1.x's library
through the merge-back, the first step of the cut-over. Until then a star set in the Go window on a
match from 0.1.x doesn't protect it from 0.1.x's sweeper.

### Which app records

Only one app can capture a match. Two ways to run the week:

- **Go records, 0.1.x is closed.** This is the real test. Start 0.1.x again whenever you want the
  fallback; quit the Go app first.
- **0.1.x records, Go watches** (`dotarec.exe --dry-run`). The Go app ingests the same GSI feed,
  runs its state machine and journals each match with no video, and never starts OBS. Useful for a
  few days first, to compare what each app thought happened in the same match: start and end
  times, markers, splits. A dry run never sweeps, archives or updates itself, and its window says
  "Dry run" in the status card. The sign-in entry is rewritten at every launch to start the app in
  the mode it last ran in, so after a dry run it signs in as a dry run. A launch can't switch a
  running copy between the two modes: a plain launch (the Start menu, say) while a dry run is
  running only opens the dry run's window, with a toast saying it isn't recording, and a
  `--dry-run` launch while a normal copy is running is turned away with a toast. So to go back to
  recording, quit the dry run from the tray, then start the app without the flag, which also puts
  the sign-in entry back; to start a dry run, quit the normal copy from the tray first.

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

Three things were decided on 2026-11-30, and the steps below follow them:

- **Every install is handed over**, through the updater, not only the machine that ran the soak.
- **The original identity**, exactly as the "At cut-over" column of the table below has it.
- **This repository takes the `dota-recorder` name.** As the very last step it is made public and
  renamed to `raorbit/dota-recorder`, and the 0.1.x repository is renamed and archived to free
  the name.

The third decides how the hand-over reaches an install. 0.1.x finds its updates by repository
name: the `resources\app-update.yml` of an installed 0.1.23 says `provider: github`,
`owner: raorbit`, `repo: dota-recorder`, and every release since 0.1.10, the first with an
updater, was built with the same `publish` block. So no last 0.1.x release has to point anything
anywhere. Once this repository carries that name, the first release it publishes with a
`latest.yml` is an update every such install finds and installs by itself. Step 7 is that moment,
and it can't be taken back. An install older than 0.1.10 has no updater and stays as it is.

Each of steps 3 to 6 says whether it is built. None of them changes anything on any machine until
that release: they change what this repository builds, and nothing installs that build but the
hand-over. The merge-back in step 2 runs only where someone runs it.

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
| Installer name          | `Dota-2-Recorder-Go-Setup-X.Y.Z.exe`                             | any name: `latest.yml` carries it   | `installer.nsi`, `internal/update` (a test ties the two together)                                                  |
| Window class            | `DotarecGoWindow`                                                | any                                 | `internal/shell`, `scripts/spike-gate.ps1`                                                                         |

The ports, the data folder and the product name are constants read in a dozen places. Step 4 has
changed them: the build carries the "At cut-over" column, and the "Now (coexisting)" column is what
`fcaf846` and every build before it carries. `build/identity_test.go` spells out the cut-over
values, derives the GUID from the appId the way electron-builder does, and holds every file in the
"Where" column that can't import a constant to the constants, so one changed and another missed
fails.

### Steps

1. **Retire the coexisting Go build**, on every machine that ran the soak, before step 2 merges its
   library and before the hand-over in step 7 reaches the machine. Once step 2 has run, 0.1.x's
   library points at files in the Go app's folders, and a Go app that starts again, at sign-in, by
   hand or from `bin\`, runs its own retention over them: its sweeper deletes what is over its
   budget and its archiver moves files, while 0.1.x's rows keep the old paths. Nothing else removes
   it either: the cut-over build installs into 0.1.x's folder under 0.1.x's identity and runs only
   0.1.x's uninstaller. Left in place, it starts at every sign-in if launch at sign-in was on, and
   when Dota starts it launches a second OBS whose Game Capture hooks the same Dota as the cut-over
   app's, because the guard that kept it off 0.1.x looks for `Dota 2 Recorder.exe`, which no longer
   runs. Its updater may also install a newer release, and its installer ends every `dotarec.exe`
   it finds, the cut-over app's included. Its uninstaller does the same, which is why this step has
   to come before the hand-over.

   Open the Go app once more, which finishes a recording it was in the middle of when it last
   stopped, let any clip it is still cutting finish, and quit it from the tray.
   Then uninstall "Dota 2 Recorder (Go)" in Settings, Apps, Installed apps, or run its
   `QuietUninstallString`, `"<install folder>\uninstall.exe" /S`, from the key
   `HKCU\Software\Microsoft\Windows\CurrentVersion\Uninstall\{7C1E2B54-6D0A-4F3B-9E21-3A8F5C7D4B10}`
   (the install folder is `%LOCALAPPDATA%\Programs\dota-recorder-go` unless it was put elsewhere).
   The uninstaller deletes the `Dota 2 Recorder (Go)` value under
   `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`, and asks once for administrator rights to
   remove its firewall rule for port 4467; saying no leaves only that rule behind. It keeps
   `%APPDATA%\dota-recorder-go` and `Videos\Dota2RecGo`, and both must stay: step 2 reads the soak's
   library from the first, and from then on 0.1.x plays the soak's recordings from the second.
   Afterwards Task Manager's Startup apps must not list "Dota 2 Recorder (Go)"; if it does, delete
   that `Run` value by hand, and step 2 refuses until it is gone. A copy only ever run from `bin\`
   registered nothing at sign-in and has nothing to uninstall: quit it, and don't start it again
   once step 2 has run, unless step 2 is undone first.
2. **Bring the soak back into 0.1.x's library**, on every machine that ran the soak. The cut-over
   build opens 0.1.x's library in place, so without this the matches the Go app recorded drop out
   of the app, and their files sit outside every folder it plays, deletes or budgets. Run it from
   a checkout of `fcaf846`, the last commit before steps 3 and 4:

   ```
   git worktree add ..\dotarec-fcaf846 fcaf846
   cd ..\dotarec-fcaf846
   ```

   The tool finds the Go app's folder through `internal/appinfo`, which since step 4 names 0.1.x's
   own folder. Run from a later commit, every mode of the tool, the import, the merge-back and
   its undo, stops before it reads or writes anything and prints these two lines. The same goes
   for the Go app wherever this step says to start it from `bin\`: build it in that checkout
   (`task fetch`, `task build`), because a `bin\dotarec.exe` built from a later commit opens
   0.1.x's library, not the soak's. In this order:

   1. Update 0.1.x to 0.1.21 or later. 0.1.21 is the first release built with
      raorbit/dota-recorder#111 merged, the 2026-11 review fixes: the adoption floors, the
      one-time release of the recordings adopted before them (c030050, with 21fbf53, ff372ef and
      b1d3e4b), and settings that keep unknown keys.
   2. Start it once, wait until its window shows the library, and quit it from its tray icon. On
      that start it releases, once, the unstarred recordings earlier versions adopted from its
      folders before any adoption floor existed, which may be the user's own OBS files: their rows
      leave the library and the files stay where they are. Then it writes
      `%APPDATA%\dota-recorder\orphan-adoption-release.json`, and while that file is there it
      never runs the whole release again. A recording it held back only because a clip was still
      being cut from it is listed in the file under `"retry"`, and decided again at every later
      start until none waits, when the file is written again without the list.
   3. Quit the Go app from its tray icon too, if it is running, and run:

      ```
      go run ./tools/import-legacy -merge-back
      ```

   The merge refuses until `orphan-adoption-release.json` is there. Run on the merged library, the
   release would also take the recordings the Go app adopted after a crash in the soak: they are
   in the Go app's folder, which 0.1.x only keeps as a previous one and never scans again, so they
   would leave the library for good. If the merge says the file is missing after that start, 0.1.x
   couldn't save its adoption floors or the release failed; its log says which. Start it and quit
   it again, which retries, then run the merge again. It also refuses while the file lists
   recordings under `"retry"`: 0.1.x decides those again by their ids at its next start, and the
   merge hands out new ids, one of which can be a listed one that a deleted match had, so a match
   the merge brought in could be released with them, again for good. 0.1.x decides them only as it
   starts, before it takes up the clips its last run left, so the start that finishes the clips
   still lists them and it takes two starts: start 0.1.x, wait until its window shows the library
   and it has finished cutting its clips, quit it from its tray icon, then start it once more, quit
   it again once its window shows the library, and run the merge again. If its clips were already
   cut before it was last quit, the first of those starts clears the list, and the second changes
   nothing. A file that can't be read as 0.1.x's record of the release is
   refused as well, since it can't say that nothing waits, and 0.1.x never rewrites it: move it out
   of the folder, start 0.1.x once, which runs the release again on its own library and writes the
   file anew, quit it and run the merge again.

   What it does:
   - **It copies what the Go app made.** Each match whose file is in one of the Go app's folders
     goes into 0.1.x's database under a new id, with its markers, pauses and OpenDota results, and
     so does each finished clip cut in the Go window, on those matches or on matches from 0.1.x.
   - **It carries the stars.** A match or clip from 0.1.x that was starred in the Go window is
     starred in 0.1.x too. Such a row is recognised by its id, which the import kept, and by the
     moments it was created and started recording, so a newer 0.1.x match that was given a deleted
     match's id can't be mistaken for it. A star taken off in the Go window is not carried: that
     could only expose a recording to deletion.
   - **It adds the Go app's folders** (`Videos\Dota2RecGo` and any archive drive set in the Go app)
     to `previousVideoDirs` and `previousArchiveDirs` in 0.1.x's `settings.json`, so 0.1.x and the
     cut-over build play, delete and budget those files. It changes no other setting and writes no
     key 0.1.x doesn't know, because a 0.1.x from before the release that keeps unknown keys
     replaces a settings file with one with its defaults.
   - **It leaves out** dry-run journals and other rows without a recording, and any clip whose match
     0.1.x has deleted since the import. It lists those clips, and their files stay where they are.
   - **It deletes nothing.** The Go app's folder is only read. 0.1.x's database and settings are
     kept beside the new ones as `dota-recorder.sqlite.before-merge` and
     `settings.json.before-merge`. A failure puts both back by itself.
   - **It refuses** until 0.1.x has run its one-time release and has no recording left to decide
     again (above), while the Go app is in the
     middle of a recording or a clip, while it is still set to start at sign-in, and a second time
     while its backup is there. For unfinished work, start `bin\dotarec.exe` from a tree where
     `task fetch` and `task build` have run (it uses the same data folder as the installed build
     did), let it finish, quit it from the tray and run this again.

   To undo it, or to finish one that was interrupted, quit both apps and run
   `go run ./tools/import-legacy -undo-merge-back`. It moves the merged database aside as
   `dota-recorder.sqlite.after-merge` and the merged settings as `settings.json.after-merge`, and
   puts the two backups back. A merge that stopped before it set 0.1.x's database aside leaves only
   `settings.json.before-merge`, which makes the merge refuse: the undo then puts that back on its
   own, keeping the settings the merge had written as `settings.json.after-merge`, or removes it
   when a crash cut the copy short, and says which. The database is then as the merge found it.
   An undo that was itself interrupted is finished the same way, by running it again. An undo, a
   merge again and a second undo keep each merged library: before it changes anything, the merge
   moves what the earlier undo left under the `.after-merge` names, the database with its `-wal`
   and `-shm` files and the settings, to the same names followed by the date and time that
   database was last written, `dota-recorder.sqlite.after-merge.<date>-<time>` and
   `settings.json.after-merge.<date>-<time>`, and says where they went. Nothing is deleted, and a
   move cut short is finished under the same names by the next merge or undo.
   Never rename these files by hand. Each database has to move together with its `-wal` and
   `-shm` files: the backup renamed into place beside the merged database's log has that log
   replayed into it, which corrupts it, and the backup moved without its own log loses the rows
   only that log held. The undo says how many matches 0.1.x recorded after the merge; they stay in
   the `.after-merge` database. It doesn't run 0.1.x's one-time release again, and
   `orphan-adoption-release.json` stays: the database it puts back is the one the merge found,
   which the release had already run on. After an undo the Go app may run again (from `bin\` if
   it is uninstalled) until the next `-merge-back`, to star recordings or finish its work.

   Before starting 0.1.x again, read the last paragraph the merge printed. The soak's recordings
   now count against 0.1.x's budget, and 0.1.x's first sweep, which its archiver runs 30 seconds
   after it starts, deletes the oldest unstarred recordings until the library fits, much as it
   would have done had it recorded the week itself. That is too soon to change anything in its
   window. The budget is the recording drive's `retentionCapGb` plus each archive drive's cap, each
   counted only up to the size of its drive, and the Go app's folders add nothing to it, though
   their files count against it. The merge works this out and prints one of three things:
   - **"its first sweep deletes nothing"**: start 0.1.x.
   - **"set retentionCapGb in ... to N or more"**: while 0.1.x is still closed, open
     `%APPDATA%\dota-recorder\settings.json` in a text editor, set `"retentionCapGb"` to that
     number or more (a plain number, no quotes), save it, then start 0.1.x. To let the sweep
     delete the oldest instead, start 0.1.x as it is.
   - **"Raising retentionCapGb can't make room for them"**: the recording drive is too small for
     everything, whatever the cap says. Decide which recordings must stay, then: run
     `go run ./tools/import-legacy -undo-merge-back`; star the soak's recordings in the Go app's
     window (`bin\dotarec.exe`) and 0.1.x's own in 0.1.x's window; quit both from their tray icons;
     run `go run ./tools/import-legacy -merge-back` again, which carries the stars and moves the
     first undo's `.after-merge` files to dated names, so this merge can be undone in turn. A starred
     recording still counts against the budget, so the first sweep then deletes that much more of
     the unstarred ones, oldest first. To let it delete the oldest instead, start 0.1.x as it is.

   From here on 0.1.x records until the hand-over in step 7 reaches it. The Go app must not run
   again, from `bin\` either, unless the merge is undone first: its retention would delete or move
   files that 0.1.x's library now points at, and a second merge-back is refused, so nothing it
   recorded would be carried.
3. **Remove the coexistence guards.** Built. The Go app's OBS used to stay down while 0.1.x and
   Dota were both running: `legacyIsCapturingDota` in `internal/core`, through a launch block in
   the OBS supervisor that existed for nothing else. Both are gone, and so is `LegacyExecutable`
   in `internal/appinfo`, so nothing in the app looks for 0.1.x's process any more. A copy built
   from this step or later and started beside a running 0.1.x launches its OBS as soon as Dota is
   up, and its Game Capture hooks the same Dota as 0.1.x's, which can cost either recording its
   picture. The coexisting copy to record with until the hand-over is the one built from
   `fcaf846`.
4. **Switch the identity** per the table. Built. `appinfo.ReleaseRepo` switches with it, to
   `dota-recorder`: after the hand-over this app reads its updates from the repository under that
   name, the same one 0.1.x reads. Until the hand-over that name is still the 0.1.x repository,
   whose releases are all older than this app, so an installed copy finds nothing newer there.

   **From this step on, a build is the real app for whoever runs it.** Started from `bin\` or by
   `task dev`, it opens `%APPDATA%\dota-recorder`: the signed-in user's 0.1.x library, settings
   and recording folders, with its own retention, and its OBS copy is the folder 0.1.x's OBS runs
   from. Nothing holds it back the way the separate identity did, and step 5, which makes that
   first launch a proper adoption, is a separate change. So until the hand-over, run such a build
   only as a Windows user with no 0.1.x library to lose, and never beside 0.1.x, dry run or not.
   One thing does stop the worst case: the app now takes its two ports before it opens the
   database, and a running 0.1.x holds both, so a launch beside it ends in a "port in use" dialog
   with nothing read or written. With 0.1.x closed there is no such stop. The same goes for
   `scripts/gsi-replay.mjs`, which posts to the port whichever app is listening on, and for an
   installer built before step 6: it would install into 0.1.x's folder without removing 0.1.x.
5. **Adopt the library in place.** Built, and tested on folders made up to look like 0.1.x's; no
   launch has yet opened a real one. With the data folder switched, the Go app opens the real
   `%APPDATA%\dota-recorder` database and `settings.json` directly. That is what the schema and
   settings compatibility was kept for, and it needs no import: on a machine that ran the soak, step
   2 has already put the Go app's matches and clips in it. What that first launch handles, and
   where (each has a test named for what it protects, in the file beside the code):
   - 0.1.x does not keep `app-prefs.json` (launch at sign-in, auto-update) beside `settings.json`.
     It is in Electron's own folder, `%APPDATA%\@dota-recorder\app`, and so is the `relaunch-hidden`
     marker an unattended install leaves. Both have the same name and content in the two apps, but
     this app looks for them in its data folder. So when it has no `app-prefs.json` of its own, it
     copies 0.1.x's across, and it honours a fresh marker from that folder (`adoptLegacyShellState`
     in `cmd/dotarec`, `AdoptLegacyPrefs` in `internal/update`). Without the first, anyone with
     launch at sign-in turned on loses it without being told, because step 6 removes Electron's
     sign-in entry and this app's default is off, and then no match is recorded until they notice.
     Without the second, a hand-over that happened unattended opens the window on whatever the
     user is doing. The copy happens once: a file this app already has is never replaced, so a
     choice changed in this app's window stays changed. The marker is removed as it is read, stale
     or not; nothing else in Electron's folder is read or changed;
   - the settings carry 0.1.x's OBS password and port, and the OBS folder,
     `%LOCALAPPDATA%\dota-recorder\obs`, is the one 0.1.x's OBS ran from. Nothing new was needed:
     at every start the app writes obs-websocket's config again from the settings, and never
     replaces a password that is set, so its OBS comes up on what the app dials. The test is new;
   - the settings may carry `readOnlyDirs` from a soak import in the *other* data folder: they
     don't, because that folder is abandoned, but a user who soaked should not have their real
     library read-only. The key is cleared at every start that finds it, before recovery or
     retention read the settings, and saved at once, which takes it out of `settings.json` and
     so leaves a file 0.1.x can read again. That matters for a rollback to a 0.1.x from before the
     release that keeps unknown keys, which refuses a settings file with a key it doesn't know and
     falls back to its defaults, a 50 GB cap among them. Nothing is put in the list's place: a
     folder that was only in that list is then outside every folder the app knows, so its
     recordings are neither counted nor swept nor deleted. Kept as a previous video folder it
     would be a folder like any other, and one start would hand recordings the app was told never
     to touch to retention. A start that finds no such key doesn't rewrite the file. Nothing
     fills the list any more, since the import that did stops in this build (step 2);
   - nothing else kept the library as 0.1.x left it. The database is at this app's schema already,
     so no migration backs it up, and recovery, the release below and the first sweep all change
     it within the hour. So the first start copies the database with its write-ahead log,
     `settings.json` and its backup, and the two adoption files into `before-hand-over` in the
     data folder, before it writes anything, and leaves a note there saying what it is and how to
     put it back. It does that once: a later start finds files this app has changed, and a copy
     of those must not pass for 0.1.x's. Recordings are not copied
     (`internal/core/handover.go`);
   - `orphan-adoption-floors.json` sits in the data folder: keep it as it is, never clear it and
     never fold it into `settings.json`. 0.1.x writes the same file from 0.1.21 on, the first
     release with the adoption-floor fix. An install that has started on 0.1.21 or later has set
     its floors before the hand-over, and the Go app can still adopt a leftover from a recording
     0.1.x was killed in. An install handed over straight from an older version has no such file
     (step 7): the Go app's first launch then sets every floor to now, and such a leftover stays
     on disk, unlisted, while its recovered row has no video. A first launch on a folder holding
     both of 0.1.x's files, in the form its Jackson writes them, leaves them byte for byte as
     they were and adopts by the floor they hold (`internal/core/adopt_test.go`);
   - `orphan-adoption-release.json` may sit beside it: keep it too, and never clear it. A 0.1.x
     with the adoption floors writes it once it has released the unstarred recordings earlier
     versions adopted before any floor existed (rows only; the files stay where they are). The Go
     app's crash recovery now runs the same one-time release itself, on a boot whose floors are
     saved, after the journal is replayed and before the orphan scan, under the same file name,
     place and contents (`{"version":1,"releasedAtMs":<epoch ms>,"rows":<rows released>}`, to
     which 0.1.x adds `"retry":[<row ids>]` only while it held rows back because a clip was being
     cut from them), and skips the whole release while the file is there. The rows listed under
     `"retry"` are decided again at each later start, by 0.1.x and, reading the same file, by the
     Go app, until none waits and the file is written again without the list. So it is a no-op
     wherever a 0.1.x with the fix has started
     once: on every machine that ran the soak, since step 2 waits for that, and wherever a 0.1.21
     or later started before the hand-over reached it. Where 0.1.x's release never ran,
     or failed or found its floors unsaved, the Go app's first launch does it, before its sweeper
     or archiver can treat such a row, maybe the user's own OBS recording, as one of its own. The
     one exception: if that launch finds a recording that crashed with no file still in the
     journal and the video folder has no floor yet, the release waits for the launch that recovers
     it. That launch may never come (a video folder on a drive that mounts after sign-in can't be
     read at any launch), so while the release waits, the sweeper and the archiver leave those rows
     alone: they neither delete nor move them, though the rows still count against the caps, as
     starred ones do. The Go app also keeps a few rows 0.1.x would release: one whose file may be
     the only whole original of an archived copy that is cut short or can't be read;
   - 0.1.x's journal may hold a recording that was live when it was last killed: crash recovery
     handles that already, and it is the same code path as any crash.
6. **Take over the install.** Built, and tested on installs the tests make up: the installer's
   own macros are compiled into small NSIS programs and run against a folder, registry keys, a
   Desktop, a Start menu and an uninstaller that are all the test's. The installer script itself
   is compiled by a test and has never been run, and no real 0.1.x has been taken over. The
   request for administrator rights has never been shown at all: the tests start the command it
   is for without it, on folders and keys of their own. That is all step 8.

   What the installer does with an installed 0.1.x, in order (`build/windows/legacy-install.nsh`
   says where each fact was read):
   - **It finds where 0.1.x is, before any page.** 0.1.x records its folder as `InstallLocation`
     under `HKCU\Software\<its GUID>`, a key of its own; the uninstall key, which is the one this
     installer writes too, holds no `InstallLocation` for it. An update passes no `/D=`, so
     without this it would land in the default folder even where the user had put 0.1.x
     somewhere else. `CheckInstallDir` (`build/windows/install-dir.nsh`) accepts the folder that
     key names, though it holds `Dota 2 Recorder.exe` and no `dotarec.exe`, and still turns away
     a folder holding a 0.1.x that no key names.
   - **It waits for `Dota 2 Recorder.exe` to go.** electron-updater starts the installer first and
     quits 0.1.x after, so a silent run gives it ten seconds to quit by itself. One that is still
     there is asked to close, given fifteen more, and ended. With the pages showing, the user is
     asked first.
   - **It runs 0.1.x's uninstaller**, copied out of the folder first, as `/S /KEEP_APP_DATA
     /currentuser --updated _?=<folder>`. That is what electron-builder's own installers pass the
     old version's uninstaller on every update, less `--keep-shortcuts`. A file in use makes that
     uninstaller put everything back and exit with 2, so it is tried five times, a second apart.
   - **It removes a 0.1.x that was installed for everyone**, which sits under `Program Files`
     with its keys under `HKLM`, where this installer has no rights. Through one request for
     administrator rights it starts one `cmd` from the system folder, whose command line holds
     nothing but constants: it ends 0.1.x in every session, renames the folder, and only if that
     worked removes it, deletes the two keys and the two shared shortcuts. This app then goes
     into the user's own folder. Only an install in `Program Files\Dota 2 Recorder`, where
     0.1.x's installer put one by default, is removed this way.

     0.1.x's own uninstaller is not what runs with those rights. Started in place it copies
     itself into the user's temporary folder and runs the copy, and it starts PowerShell without
     `-NoProfile`, which loads a script from the user's Documents. Both are places anything the
     user runs can write to, so whatever was there when the prompt was answered would run as
     administrator.
   - **An install for everyone that stays does not stop the install.** One in a folder someone
     chose, one whose removal was turned down or that an account without administrator rights
     can't agree to, and one with a file in use (another account running it, which makes the
     rename fail before anything is removed) all stay installed, whole. This app is installed for
     the user beside it, and 0.1.x's sign-in entry goes, so this app is the one that starts and
     records. With the pages showing, the installer says so. Stopping instead would start 0.1.x
     again, whose updater would run the installer again about every quarter of an hour of idle
     time, prompt and all, for as long as nobody said yes. What it costs: two entries of the same
     name under Apps and in the Start menu until someone removes the older one, and a 0.1.x that
     can still be started by hand, which then finds the ports taken or takes them first.
   - **If the 0.1.x installed for the user can't be removed, nothing is changed.** The install
     stops with exit code 3. That covers a file in use after five tries and an uninstaller that
     could not be started. When the updater asked for the app to be started afterwards
     (`--force-run`), it starts 0.1.x again, so nobody is left without a recorder, and 0.1.x's
     updater offers this version again later: it runs the installer again about a quarter of an
     hour into each idle spell until the file is free.
   - **An installer started with "Run as administrator" stops before that**, when a 0.1.x is
     installed for the user and the pages are showing. It would run the uninstaller a value under
     `HKCU` names with those rights, and anything the user runs can set that value. A silent run
     is 0.1.x's updater, with the rights 0.1.x itself had, and takes over as ever.
   - **It removes 0.1.x's sign-in entry**, which that uninstaller leaves: `dev.dotarec.recorder`,
     and `electron.app.Dota 2 Recorder` from versions before 0.1.20, under `Run` and under
     `Explorer\StartupApproved\Run`. This app's own entry has another name, and the app writes
     it from the preference it took over (step 5). An entry that was switched off in Task Manager
     stays off: that switch is carried to the new name before the old one goes.
   - **It moves what the user set for 0.1.x's notifications** in Windows' settings to this app,
     from `Notifications\Settings\dev.dotarec.recorder` to `Notifications\Settings\Dota 2
     Recorder`, so notifications someone turned off stay off. This has only been run against keys
     of a test's own: that Windows reads the moved settings for the new name has not been seen.
   - **It removes the coexisting build's cfg**, `gamestate_integration_dotarec_go.cfg`, from
     Dota's folder: under Steam's folder, from the registry, and under every library Steam's
     `libraryfolders.vdf` names. It doesn't read Dota's manifest for a folder name other than
     `dota 2 beta`, and it reads the library list as ANSI, so on a path with letters outside the
     system code page the file stays. That costs nothing but Dota posting to a port nothing
     listens on.
   - **It installs**, and puts a Desktop shortcut back if 0.1.x had one.

   What reading 0.1.x's installer changed. Every 0.1.x release was built with electron-builder
   26.15.3, and this is from its NSIS templates and from 0.1.x's own hook,
   `build-resources/installer.nsh`:
   - **`--updated` does not keep the shortcuts.** This runbook said "as far as I know the shortcuts
     stay, and the installer has to remove those itself". They stay only with `--keep-shortcuts`, a
     flag of its own. With `--updated` alone the uninstaller removes the Desktop and Start-menu
     shortcuts. So there is nothing left to remove, and the problem is the other way round:
     someone's Desktop shortcut would vanish in the hand-over. That is why the installer puts one
     back. A taskbar pin someone made for 0.1.x is not put back, and what is left of it after the
     hand-over has not been looked at.
   - **`QuietUninstallString` is not the thing to run.** It is `"...\Uninstall Dota 2 Recorder.exe"
     /currentuser /S`: no `--updated`, so it would run 0.1.x's firewall hook and raise a UAC
     prompt in a silent update. And an NSIS uninstaller started in place copies itself to a
     temporary folder and returns at once, so the installer would go on before anything was
     removed. Hence the copy and `_?=`.
   - **What `--updated` does skip** is 0.1.x's firewall hook, and only that: `customUnInstall` in
     `build-resources/installer.nsh` is wrapped in `${ifNot} ${isUpdated}`. The rule stays, and it
     is the rule this app wants, same name and same port. The data folders stay too, but not
     because of `--updated`: 0.1.x never set electron-builder's `deleteAppDataOnUninstall`.
   - **The uninstaller removes the whole install folder and both registry keys**, the uninstall
     key and `HKCU\Software\<its GUID>`. So it has to run before any of this app's files go in,
     and the folder has to be read from that key first.
   - **The uninstaller ends 0.1.x itself**, a second after it starts, and not gently: under
     `--updated` it runs PowerShell's `Stop-Process` on every process whose image is under the
     install folder. Waiting for `Dota 2 Recorder.exe` first is what lets a 0.1.x that is quitting
     finish. 0.1.x has stopped its core and its OBS before it starts the installer
     (`installUpdateNow` in `app/electron/main.ts`), so what is left to quit is Electron.
   - **Windows won't start a program named like an installer from a process that isn't elevated**,
     unless the program carries a manifest saying it needs no elevation. The real uninstaller
     carries one. The copy is still given a name with no "install" in it, because the stand-in
     the tests run carries none, and that is how this was found.
   - **0.1.x's installer offered "anyone who uses this computer" as well as "only for me".** With
     `oneClick: false` and `perMachine: false`, electron-builder shows that choice. An install for
     everyone has its files under `Program Files`, its keys under `HKLM` and its shortcuts where
     every account sees them, and this runbook had assumed `HKCU` throughout. Whether any such
     install exists is not known; the one on this machine is per-user. The installer handles it as
     the list above says, and the rest of this is what that costs:
     - one UAC prompt in the middle of an update, silent or not. 0.1.x's own installers asked the
       same way when they updated such an install. A no, or an account that can't say yes, leaves
       that 0.1.x installed and this app installed for the user beside it, as below. What Windows
       does with a prompt nobody answers has not been tried: if it waits, the installer waits
       with it, 0.1.x has already quit, and nothing records until someone answers;
     - the app becomes a per-user install, for the account that ran the update. The other accounts
       on the computer lose their Start-menu entry. Their own libraries, recordings and settings
       stay where they are, and each can install the app for themselves. Their sign-in entries
       for 0.1.x stay behind, pointing at an exe that is gone;
     - an install for everyone that was put somewhere other than `Program Files\Dota 2 Recorder`
       is not removed: the installer won't remove, with administrator rights, a folder that
       anything the user runs could have set up. Nor is one whose removal was turned down, or
       that has a file in use. This app is then installed for
       the user beside it, the user's sign-in entry for 0.1.x is removed, and 0.1.x stays in
       Installed apps, with its Start-menu shortcut, until someone removes it. Started from that
       shortcut while this app runs, it would fail on the ports; started alone, it would run on
       the same library and offer the update again.
   - **electron-updater's download folder stays behind**: `%LOCALAPPDATA%\@dota-recorderapp-updater`
     (`updaterCacheDirName` in `app-update.yml`), holding the installer it downloaded for the
     hand-over and often the one before it: 694 MB on this machine, two 0.1.x installers of
     347 MB. Nothing removes it. The installer can't delete the file it is running from, and
     this app doesn't know the folder.
7. **Hand over: publish the first release under the `dota-recorder` name.** No 0.1.x release is
   part of this. Every 0.1.x install already asks `raorbit/dota-recorder` for its updates, and so
   does this app once step 4 has set `appinfo.ReleaseRepo`. The hand-over is done to the two
   repositories, in one sitting and in this order:

   1. Check that this repository has no published release. It has none today. A draft doesn't
      count: both updaters ignore drafts. Then push the version tag. The `package` workflow builds
      the installer, `checksums.txt` and `latest.yml`, verifies them and attaches them to a draft
      release. Verifying includes that the version is newer than the latest release published as
      `raorbit/dota-recorder`, which is 0.1.x's last one here: the workflow asks GitHub for it.
      Leave the draft unpublished.
   2. Rename the 0.1.x repository and archive it (step 9).
   3. Make this repository public and rename it to `raorbit/dota-recorder`. Its README is the one
      for the people who install the app, with 0.1.x's as its base, and it is written for the
      moment after this step: it links to the releases under the new name, and to the 0.1.x
      repository as `raorbit/dota-recorder-legacy`. If step 9 gave that repository another name,
      change the link first.
   4. Publish the draft.

   **Publishing is the point of no return.** From that moment every 0.1.x install that checks for
   updates with auto-update on is offered the Go build, whoever it belongs to and whatever version
   it runs. Nobody is asked. A 0.1.20 or later, with auto-update on as it is by default, downloads
   it in the background and installs it by itself once the app has sat idle in the tray. A 0.1.10
   to 0.1.19 downloads it and shows "Restart to update": unattended installs came with 0.1.20
   (raorbit/dota-recorder#106). An install with auto-update off is not handed over at all: it
   neither checks on its own nor downloads, and stays on 0.1.x until its user turns auto-update
   on. Versions before 0.1.10 have no updater.

   **It can go to a few installs first.** `task release:checksums -- -staging 10` writes a
   `latest.yml` that offers the release to ten percent of 0.1.x installs: electron-updater gives
   each install an id of its own and takes the release only when the id falls under the number.
   The same installs stay under it as it is raised, so widen it by running the task again with a
   higher number, or none, and uploading the new `latest.yml` over the release's
   (`gh release upload <tag> bin\latest.yml --clobber`). The `package` workflow writes the file
   without a number, so for a staged first release build it, replace the draft's `latest.yml`
   that way, and only then publish. This app's own updater never reads the file, so a staged
   release still reaches every install that is already the Go build.

   **Deleting the release, or making it a draft again, stops less than it seems to.** An install
   that has not finished the download stops there. One that has finished keeps the installer and
   still installs it, about ten minutes into its next idle spell: a check that fails or finds
   nothing does not drop a staged update, in 0.1.x or in this app. And it brings nobody back: a
   machine that has updated runs the Go build, which looks to this repository for its next
   update too. The way to put a bad release right is a better one, and the Go build looks for
   one by itself when it can't start or when its last run crashed, so a release that fails at
   start-up on some machine can still be replaced there (`rescueByUpdating` in
   `cmd/dotarec/updates.go`).

   Until 4, nothing is offered to anyone, and 2 and 3 can be undone by renaming back. After 2,
   GitHub sends requests for the old name on to the renamed repository, where the latest release
   is the last 0.1.x, so every install is up to date. After 3 the name answers with this
   repository, which has no published release: a 0.1.x update check then ends in an error ("No
   published versions on GitHub", or it can't find the latest one) and changes nothing, and this
   app takes the same answer for "no release yet". So keep the time between 3 and 4 short.

   An install is offered the latest release whatever version it runs, so one still on a version
   older than 0.1.21 goes straight to the Go build and never runs the fixes of
   raorbit/dota-recorder#111. It has no `orphan-adoption-floors.json` and no
   `orphan-adoption-release.json`, and step 5 says what the Go app's first launch does then. It
   runs the one-time release itself, before its sweeper or archiver starts: the unstarred
   recordings earlier versions adopted from the video folders leave the library, and their files
   stay where they are. And it sets every adoption floor to now, so a leftover from a recording
   that 0.1.x was killed in stays on disk, unlisted, while its recovered row has no video. That
   install's 0.1.x also refuses a `settings.json` holding a key it doesn't know and falls back to
   its defaults, a 50 GB cap among them. So a rollback, should one be needed, goes to 0.1.21 or
   later, never to the version the install came from.

   **A rollback does not stay rolled back by itself.** A reinstalled 0.1.x asks the same name for
   its updates, and that name is now this repository: it finds the Go release again and installs
   it unattended, about twelve minutes into its next idle spell. So the first thing to do in the
   reinstalled 0.1.x is turn auto-update off, in its Settings, before leaving it alone. Its
   installer is under the old repository's new name (step 9), not under the links people have:
   those now lead here. 0.1.x's installer removes this app through the shared uninstall key and
   runs its uninstaller with `--updated`, which keeps the firewall rule, so the only prompt for
   administrator rights is 0.1.x's own when it adds the rule back. The library as 0.1.x left it
   is in `before-hand-over` in the data folder (step 5): close 0.1.x and copy those files over
   the ones beside them to undo what the Go app's first hour changed. Recordings made with the
   Go app meanwhile are then on disk and not in the library.

   What the hand-over takes, read from the source of electron-updater 6.8.9, the version 0.1.20's
   lockfile pins:
   - **The repository public.** It reads `releases.atom`, `releases/latest` and
     `releases/download/<tag>/latest.yml` from github.com without signing in.
   - **A `latest.yml` on the latest release**, naming the installer, its size and its SHA-512 in
     base64. `task release:checksums` writes it, `task release:verify` checks it against the
     installer, and the `package` workflow attaches it. Every release needs one, not only the first:
     an install that comes online months later is given whichever release is the latest by then.
   - **A version above every 0.1.x**, which 0.2.0 is.
   - **No signature and no blockmap.** It checks a signature only when `app-update.yml` names a
     publisher, and 0.1.20's doesn't. It asks for `<installer>.blockmap` first, logs an error when
     there is none, and downloads the whole installer.
   - **An installer that takes its arguments.** 0.1.x installs with `quitAndInstall(true, true)`,
     which runs `<installer> --updated /S --force-run`, never this app's `/UPDATE`. The installer
     treats `--updated` as it treats `/UPDATE` (no firewall prompt) and starts the app for
     `--force-run` (`build/windows/update-args.nsh`).

   The `latest.yml` and the installer's arguments are built, because they change nothing until
   this repository has the name 0.1.x reads. A `latest.yml` the tool wrote for the one installer built so far went
   through electron-updater's own parsing and file resolution and came out as the right download
   address with a matching hash and size, and the argument handling is tested by compiling it into
   a small NSIS program and running that with each command line. Neither has had the real thing: a
   0.1.x install updating itself from a published release. That is step 8.
8. **Rehearse, then verify.** Nothing before step 7 runs the real thing, a 0.1.x install updating
   itself into the Go build, and step 7 can't be taken back. So rehearse it first, before any
   release exists, **on another machine or a virtual machine, not on a second Windows user of a
   machine that has a real install.** A second user has its own `%APPDATA%`, registry and
   install, but three things belong to the machine and the rehearsal changes all three:
   - Dota's cfg folder. A 0.1.x set up for a new user has no token of its own, mints one and
     writes `gamestate_integration_dotarec.cfg` over the one that is there. The real user's
     recorder then refuses every frame Dota sends and records nothing, without a word, until its
     cfg is installed again. And this installer deletes `gamestate_integration_dotarec_go.cfg`,
     which a soak build still running on that machine reads.
   - The firewall rule, which both installs share by name and port.
   - The ports. No copy of either app may run under another user meanwhile.

   On that machine, install the latest 0.1.x, start it once, set it up and record or import
   something, then quit it. Build this app's installer from the commit to be released
   (`task fetch`, `task package`, `task release:checksums`).

   Then give that one install's updater a release to find, on GitHub, so that the half of the
   chain GitHub is in gets rehearsed too: the read of `releases.atom`, the look-up of the latest
   tag, the download path under it and electron-updater's rewriting of the file name. Make a
   public repository to throw away afterwards, publish a release there tagged with the version
   to be released (`v0.2.0`) and carrying the installer, `checksums.txt` and `latest.yml` exactly
   as built, and in the install's `resources\app-update.yml` change only the `repo` line, and
   `owner` if the repository is under another account, to name it. `provider: github` stays.
   (Serving `bin\` from a local web server with `provider: generic` skips all of that, and is
   only worth doing as a first pass.) Start it and let it update, once with "Restart to update"
   and once left idle in the tray. Nothing here has been tried. Everything below is the pass
   mark for the rehearsal too, and so are: an install made for everyone, with the prompt
   answered yes, answered no, and left unanswered; and a 0.1.x started with "Run as
   administrator".

   Then, after step 7, **verify on a machine that has 0.1.x installed with a real library**: it
   updates itself to the Go build, the library is all there, the next match records, and the old
   install is gone. On a machine that ran the soak, "all there" includes the soak: as many of the
   Go app's matches and clips as step 2 counted, which play, seek to their markers and keep the
   stars set in the Go window, besides 0.1.x's own. "Gone" includes the Go build of step 1:
   Installed apps and Startup apps don't list "Dota 2 Recorder (Go)", and after signing out and
   back in, Task Manager shows one `dotarec.exe` and, once Dota starts, one `obs64.exe`. And
   `%APPDATA%\dota-recorder` holds `orphan-adoption-floors.json` and
   `orphan-adoption-release.json`, whichever app wrote them.
9. **Retire the 0.1.x repository.** This is part 2 of step 7, not something for later: the name
   has to be free before this repository can take it. Rename `raorbit/dota-recorder` (to
   `dota-recorder-legacy`, say), add a README pointer to its new home, and archive it. Its
   releases stay downloadable under the new name, which is where a rollback gets its installer
   from. Nothing reads its release feed any more once this repository has the old name. Every
   link to a 0.1.x release under the old name stops working once this repository has taken it
   (`.../raorbit/dota-recorder/releases/download/v0.1.x/...` answers 404), so a link in a README
   or a post has to be changed to the new name. And an archived repository takes no pushes: a
   0.1.x hotfix would need it un-archived first.

### Decisions still open

- **Making the repository public.** Decided on 2026-11-30: at the hand-over, together with the
  rename (step 7). Until then it stays private, and both updaters, which ask GitHub without
  signing in, see nothing here. The 0.1.x repository this one was cloned from is already public,
  so what going public adds is the Go code and these pull requests. Look through the history for
  anything that shouldn't be public before that step, not after.
- **Code signing.** The plan accepted the SmartScreen click-through for now and signing before a
  public launch. An unsigned Go exe is flagged more often than an unsigned Electron one, and the
  hand-over in step 7 runs an unsigned installer through electron-updater, on every install and
  not only this machine's. Worth deciding before that step, not after. What an antivirus that
  blocks it costs there: electron-updater quits 0.1.x as soon as it has asked Windows to start
  the installer, whether or not it started, so a blocked installer leaves nothing running until
  the next sign-in, and an exe quarantined after 0.1.x was removed leaves nothing installed.
- **Navigation lockdown.** 0.1.x denied popups and blocked the window from navigating away from
  its page. Wails v3.1.0 has no navigation veto. The page has a strict CSP and no external links,
  and Wails dispatches bound calls only from its own origin, but this has not been tested.
- **Window-open memory.** 357 MB against a 170 MB target, from M0.
- **The installer has been built once and never run.** With OBS 32.1.2 and ffmpeg inside it came
  to 170 MB (0.1.20's is 344 MB; the plan estimated about 250), `makensis` took under three minutes,
  and `tools/release` wrote its checksums and passed it. Whether it installs is check 3 above.
