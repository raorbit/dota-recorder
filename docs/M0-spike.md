# M0 spike results

**The gate passed, so the one-process model stands and the two-process fallback isn't needed.** Idle
in the tray the app is one process at 19.6 MB, against 419 MB over four processes for 0.1.20, and
closing the window frees every WebView2 process within a third of a second.

Measured 2026-11-08 on Windows 11 (build 26200) with WebView2 157.0.4341.42, Wails v3.1.0 and Go
1.27.3, using `scripts/spike-gate.ps1` on the release build. The installed 0.1.20 kept running
throughout.

| Gate                                       | Target                  | Result                                                         |
| ------------------------------------------ | ----------------------- | -------------------------------------------------------------- |
| (a) Closing the window frees WebView2      | within a few seconds    | all 6 `msedgewebview2.exe` gone in 0.25–0.32 s, tray stayed up |
| (b) Reopening from the tray                | 5 times in a row        | 5 of 5; the renderer reported in each time                     |
| (c) A toast through the Wails notifier     | one shows               | 1 in Windows' notification history across 6 closes             |
| (d) NSIS install and uninstall beside 0.1.x | leaves 0.1.x untouched | passed; see below                                              |
| (e) Idle: one process under 30 MB          | under 30 MB, 1 process  | 19.6 MB, 1 process, no WebView2                                |
| (f) Launch to tray icon                    | under 0.5 s             | 44–119 ms over three launches                                  |

## Footprint

| State                                 | 0.1.20                 | M0 build                                  |
| ------------------------------------- | ---------------------- | ----------------------------------------- |
| Idle, fresh launch, before any trim   | 419 MB, 4 processes    | 19.6 MB (48 MB commit), 1 process         |
| Idle, 15 s after a window session     | 419 MB, 4 processes    | 0.8 MB (54.6 MB commit), 1 process        |
| Window open                           | about 500 MB           | 357 MB (267 MB commit), 7 processes       |

Working set is what Task Manager's Memory column shows and what the targets are written in. Commit
is what the process has asked for, and it is the better guide to its real size: the sub-1 MB figures
exist because the shell gives its pages back once it goes idle. They hold up: over 90 s of idling
the working set stayed between 0.6 and 1.9 MB, and it was 4.7 MB after a burst of 100 GSI frames.

**The window-open target needs revisiting.** The plan's 170 MB for this state looks out of reach:
WebView2 alone came to about 320 MB by this measure, which sums each process's working set and so
counts pages Chromium's processes share more than once. It is still about 30% below 0.1.20. M5
should either remeasure on private working set or restate the target; this PR changes neither.

## The NSIS install

`bin\Dota-2-Recorder-Go-Setup-0.2.0.exe /S` installed to `%LOCALAPPDATA%\Programs\dota-recorder-go`,
added its own Add/Remove Programs entry and Start menu shortcut, and created the inbound block rule
on port 4467 after one UAC prompt. The installed app ran. The silent uninstall stopped the running
app, then removed the files, the shortcut, the firewall rule, the toast registration and the
WebView2 cache, keeping the rest of the data folder.

0.1.20 was compared before and after: its processes (same PIDs), its Add/Remove Programs entry, its
install, its data folder and its firewall rule were all unchanged.

The installer is 13.6 MB because OBS and ffmpeg aren't bundled until M4.

## Not covered

- **A physical click on the tray icon.** The gate script posts the same callback message the icon
  sends, and drives the menu's Open and Quit by their command ids, which runs all of the app's own
  code. The popup menu appearing under a real right-click was not exercised.
- **Seeing the toast.** Windows' notification history shows it was delivered; whether Focus Assist
  would have let it pop up on screen wasn't checked.
- **`go test -race` on this machine.** The race detector needs cgo, so `task test` skips it when
  gcc isn't installed, as here. CI runs it. M1's concurrency tests will need gcc locally, or CI.

## What the spike taught

- `FreeOSMemory` alone wasn't enough. After a window session the process held 42 MB, but commit had
  grown by only 6 MB. The rest was WebView2's client DLLs and the embedded assets, resident but
  untouched, so the shell trims its working set after a close.
- The first launch of a never-before-seen exe was seen holding about 70 MB, from a few seconds in
  and still there at 30 s, with commit unchanged. So the shell also trims 10 s after startup: every
  auto-update will produce such a launch.
- Under `task dev` the window's origin carries the Vite port (`http://wails.localhost:5173`), so the
  bridge allows that form too. Vite has to bind 127.0.0.1, because Wails' proxy dials IPv4.
- Wails blanks `WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS`, so a debugging port needs a link-time flag:
  `task build:debug` exposes one on 9333, as `task dev` does.
- Wails shows a window when navigation completes, slightly after the page's scripts first run.
- NSIS's `File` command rejects forward-slash paths.
