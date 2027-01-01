# Browser tests

These tests open the app in a real browser and use it the way a player does: find a match, press a
death marker, cut a clip, delete a recording. They cover the two main screens, the match library and
the player.

## Running them

```sh
cd frontend
npm ci
npx playwright install chromium   # once
npm run test:e2e
```

`npm run test:e2e -- --ui` opens a window where you can watch each test step by step. After a failure,
`npx playwright show-trace <trace.zip>` replays it, with a picture of the page at every step.

GitHub runs them on every pull request, in the `browser` job of `.github/workflows/ci.yml`.

## How they work

| File                     | What it holds                                                          |
| ------------------------ | ---------------------------------------------------------------------- |
| `library.spec.ts`        | Tests for the match library: browsing, search, stars, deletes, updates |
| `player.spec.ts`         | Tests for the player: playback, markers, clips                         |
| `watched-games.spec.ts`  | The setting that records watched games too                             |
| `support/screens.ts`     | Where things are on the two screens, so tests read as actions          |
| `support/fake-core.ts`   | A stand-in for the recorder, with a small library in memory            |
| `support/sample-data.ts` | Made-up matches, markers and clips                                     |
| `media/test-vod.webm`    | A 60-second test pattern that every sample recording plays             |

The real window talks to `dotarec.exe`. The tests answer those calls themselves, so they need no
Dota, OBS or recordings, and they never touch a recorder running on the same PC. It also lets a test
cause trouble on purpose, such as a delete that fails or a connection that drops.

## What they don't cover

- The Go side. `go test ./...` covers that, and these tests trust its answers to look like the types in
  `src/api/client.ts`.
- MP4 playback. The test browser can't play H.264, so the test video is WebM.
- The Settings screens, and anything the desktop shell does (tray, updates, _Reveal in folder_).
