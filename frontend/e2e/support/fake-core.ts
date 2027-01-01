// A stand-in for the recorder core. In the real app the window talks to dotarec.exe over HTTP and a
// WebSocket on 127.0.0.1:3224. Here Playwright answers those calls inside the browser, so the tests
// need no Go build, no OBS, no Dota and no recordings, and they can't reach a recorder that happens to
// be running on the same PC.
//
// It keeps a small library in memory and follows the core's rules for the routes the two screens use
// (internal/bridge). The types are the app's own, so a changed field fails `npm run typecheck`.
import { readFileSync } from 'node:fs';
import type { Page, Route, WebSocketRoute } from '@playwright/test';
import type {
  BucketCounts,
  Clip,
  Marker,
  MatchSummary,
  PauseSpan,
  Settings,
  StatusSnapshot,
  StorageUsage,
} from '../../src/api/client';

const CORE_URL = 'http://127.0.0.1:3224';
const TEST_VOD = readFileSync(new URL('../media/test-vod.webm', import.meta.url));

// The secret the app has to send with every call. The real one is new on each launch.
export const BRIDGE_TOKEN = 'test-token';

export interface RecordedRequest {
  readonly method: string;
  readonly path: string;
  readonly body: unknown;
}

// What the core should answer instead of doing as it was asked: refuse with an error, or take a
// recording's delete and do it later.
type Answer = { readonly status: number; readonly message: string } | 'queue';

export class FakeCore {
  matches: MatchSummary[] = [];
  clips: Clip[] = [];
  readonly markers = new Map<number, Omit<Marker, 'matchId'>[]>();
  readonly pauses = new Map<number, Omit<PauseSpan, 'matchId'>[]>();
  status: StatusSnapshot = {
    gsi: { connected: true, lastFrameAgoMs: 500, everReceived: true },
    obs: {
      connected: false,
      sceneActive: false,
      recording: false,
      captureBlack: false,
      wanted: false,
    },
    fsm: { state: 'IDLE', activeMatchId: null },
    storage: { lowDisk: null },
    deletes: { matchIds: [], clipIds: [] },
    problem: null,
  };

  // Partial, so a setting no test touches needs no entry here.
  settings: Partial<Settings> = {
    resolution: '1920x1080',
    encoder: '',
    retentionCapGb: 50,
    videoDir: 'C:\\Videos\\Sample',
    accountId: null,
    audioSources: [],
    fps: 30,
    quality: 'Stream',
    format: 'hybrid_mp4',
    storageLocations: [],
    autoClipOnRampage: false,
    clipPaddingSeconds: 8,
    recordDemoMatches: false,
    autoEncoderFallbackFrom: null,
  };
  // What GET /storage/usage answers, or null for a core that can't say.
  usage: Omit<StorageUsage, 'folders'> | null = {
    drives: [],
    retired: [],
    totalBytes: 0,
    starredBytes: 0,
  };
  // The sizes of the drives it can read, by letter, for the folders that question names.
  driveSizes: Readonly<Record<string, number>> = {};

  // Every call that would change something, in order. "Nothing was deleted yet" is checked here.
  readonly changes: RecordedRequest[] = [];
  // Calls that came without the token. The real core refuses them.
  readonly refused: string[] = [];

  private readonly sockets = new Set<WebSocketRoute>();
  private readonly answers = new Map<string, Answer>();
  private reachable = true;
  private clipAnswerHeld: Promise<void> = Promise.resolve();
  private usageAnswerHeld: Promise<void> = Promise.resolve();

  async start(page: Page): Promise<void> {
    // What the desktop shell gives the window. In a plain browser there is no shell, so the app's own
    // attempt to set this up fails and leaves this one in place.
    await page.addInitScript((token) => {
      Object.defineProperty(window, 'dotarec', {
        value: {
          bridgeBase: 'http://127.0.0.1:3224',
          healthUrl: 'http://127.0.0.1:3224/health',
          wsUrl: 'ws://127.0.0.1:3224/ws',
          bridgeToken: token,
        },
      });
    }, BRIDGE_TOKEN);
    await page.route('**/wails/**', (route) => route.abort());
    // Hero portraits aren't in the repository, and the tests shouldn't download them.
    await page.route('https://cdn.cloudflare.steamstatic.com/**', (route) => route.abort());
    await page.route(`${CORE_URL}/**`, (route) => this.handle(route));
    await page.routeWebSocket(/^ws:\/\/127\.0\.0\.1:3224\/ws/, (ws) => this.connect(ws));
  }

  // ── What a test can make the core do ───────────────────────────────────────

  // Answer the next matching call differently: core.answerNext('DELETE /matches/1', 'queue').
  answerNext(call: string, answer: Answer): void {
    this.answers.set(call, answer);
  }

  // Make the core slow to answer a cut, until the returned function is called. Meanwhile the new clip
  // is already announced and listed.
  holdClipAnswer(): () => void {
    let release = (): void => {};
    this.clipAnswerHeld = new Promise<void>((resolve) => {
      release = resolve;
    });
    return release;
  }

  // The same for the storage usage, which waits for a drive to spin up.
  holdUsageAnswer(): () => void {
    let release = (): void => {};
    this.usageAnswerHeld = new Promise<void>((resolve) => {
      release = resolve;
    });
    return release;
  }

  // Push a live message to the window, as the core does when something happens.
  send(type: string, payload: unknown): void {
    for (const ws of this.sockets) ws.send(JSON.stringify({ type, payload }));
  }

  setStatus(change: Partial<StatusSnapshot>): void {
    this.status = { ...this.status, ...change };
    this.send('status', this.status);
  }

  // Finish a delete that was queued, and tell the window.
  finishDelete(matchId: number): void {
    const outcome = this.removeRecording(matchId);
    this.status = { ...this.status, deletes: { matchIds: [], clipIds: [] } };
    this.send('match.deleted', { id: matchId, outcome });
    this.send('status', this.status);
  }

  // The core stops answering and drops its connections, until comeBack().
  async goAway(): Promise<void> {
    this.reachable = false;
    const open = [...this.sockets];
    this.sockets.clear();
    await Promise.all(open.map((ws) => ws.close()));
  }

  comeBack(): void {
    this.reachable = true;
  }

  // ── The routes ─────────────────────────────────────────────────────────────

  private async connect(ws: WebSocketRoute): Promise<void> {
    if (!this.reachable) {
      await ws.close();
      return;
    }
    if (new URL(ws.url()).searchParams.get('token') !== BRIDGE_TOKEN) {
      this.refused.push('GET /ws');
      await ws.close();
      return;
    }
    this.sockets.add(ws);
    ws.onClose(() => {
      this.sockets.delete(ws);
    });
    ws.send(JSON.stringify({ type: 'status', payload: this.status }));
  }

  private async handle(route: Route): Promise<void> {
    const request = route.request();
    const url = new URL(request.url());
    const method = request.method();
    const call = `${method} ${url.pathname}`;

    if (!this.reachable) return route.abort('connectionrefused');

    // The browser asks first whether it may call another port. That question carries no token.
    if (method === 'OPTIONS') return route.fulfill({ status: 204, headers: CORS });

    const token = request.headers()['x-dotarec-token'] ?? url.searchParams.get('token');
    if (token !== BRIDGE_TOKEN) {
      this.refused.push(call);
      return fail(route, 403, 'Missing or wrong token');
    }

    const body: unknown = request.postDataJSON();
    if (method !== 'GET') this.changes.push({ method, path: url.pathname, body });

    const answer = this.answers.get(call);
    this.answers.delete(call);
    if (answer === 'queue') {
      // The core lists the deletes it still has to do in its status.
      const matchId = Number(url.pathname.split('/')[2]);
      this.setStatus({ deletes: { matchIds: [matchId], clipIds: [] } });
      return json(route, 202, { outcome: 'queued' });
    }
    if (answer !== undefined) return fail(route, answer.status, answer.message);

    switch (call) {
      case 'GET /status':
        return json(route, 200, this.status);
      case 'GET /matches':
        return json(route, 200, this.matches);
      case 'GET /clips':
        return json(route, 200, this.clips);
      case 'GET /buckets/counts':
        return json(route, 200, this.counts());
      case 'GET /setup/gsi':
        return json(route, 200, { listenerUri: 'http://127.0.0.1:3223/gsi' });
      case 'POST /recording/stop': {
        const wasRecording = this.status.obs.recording;
        this.setStatus({ obs: { ...this.status.obs, recording: false } });
        return json(route, 200, { wasRecording });
      }
      case 'GET /settings':
        return json(route, 200, this.settings);
      case 'PUT /settings':
        this.settings = { ...this.settings, ...(body as Partial<Settings>) };
        return json(route, 200, this.settings);
      case 'GET /storage/usage': {
        await this.usageAnswerHeld;
        if (this.usage === null) return fail(route, 500, 'The usage could not be read');
        const folders = url.searchParams.getAll('folder').map((path) => ({
          path,
          totalBytes: this.driveSizes[path.slice(0, 1)] ?? null,
        }));
        return json(route, 200, { ...this.usage, folders });
      }
      case 'GET /audio/inputs':
        return json(route, 200, []);
      case 'GET /obs/preview':
        return json(route, 200, { dataUri: null });
    }

    const [, kind, idText, ...rest] = url.pathname.split('/');
    const id = Number(idText);
    if (kind === 'matches') return this.handleMatch(route, method, id, rest.join('/'), body);
    if (kind === 'clips') return this.handleClip(route, method, id, rest.join('/'), body);
    return fail(route, 404, `The fake core has no ${call}`);
  }

  private async handleMatch(
    route: Route,
    method: string,
    id: number,
    rest: string,
    body: unknown,
  ): Promise<void> {
    const match = this.matches.find((m) => m.id === id);
    if (match === undefined) return fail(route, 404, `No match ${id}`);

    switch (`${method} ${rest}`.trim()) {
      case 'GET':
        return json(route, 200, match);
      case 'PATCH':
        return json(route, 200, this.updateMatch(id, body as Partial<MatchSummary>));
      case 'DELETE': {
        const outcome = this.removeRecording(id);
        this.send('match.deleted', { id, outcome });
        return json(route, 200, { outcome });
      }
      case 'GET markers':
        return json(route, 200, withMatchId(this.markers.get(id), id));
      case 'GET pauses':
        return json(route, 200, withMatchId(this.pauses.get(id), id));
      case 'GET clips':
        return json(
          route,
          200,
          this.clips
            .filter((c) => c.parentMatchId === id)
            .sort((a, b) => a.startOffsetS - b.startOffsetS || a.id - b.id),
        );
      case 'GET video/stream':
        return match.videoPath === null ? fail(route, 404, 'No video') : video(route);
      case 'POST enrich':
        return json(route, 200, this.updateMatch(id, { enrichmentState: 'pending' }));
      case 'POST clips': {
        // The core announces the clip before it answers (internal/clip/service.go).
        const created = this.addPendingClip(id, body);
        this.send('clip.created', created);
        await this.clipAnswerHeld;
        return json(route, 202, created);
      }
      default:
        return fail(route, 404, `The fake core has no ${method} ${rest} for a match`);
    }
  }

  private handleClip(
    route: Route,
    method: string,
    id: number,
    rest: string,
    body: unknown,
  ): Promise<void> {
    const found = this.clips.find((c) => c.id === id);
    if (found === undefined) return fail(route, 404, `No clip ${id}`);

    switch (`${method} ${rest}`.trim()) {
      case 'PATCH':
        return json(route, 200, this.updateClip(id, body as Partial<Clip>));
      case 'DELETE':
        this.clips = this.clips.filter((c) => c.id !== id);
        this.send('clip.deleted', { clipId: id, parentMatchId: found.parentMatchId });
        return route.fulfill({ status: 204, headers: CORS });
      case 'GET video/stream':
        return video(route);
      default:
        return fail(route, 404, `The fake core has no ${method} ${rest} for a clip`);
    }
  }

  // ── The library ────────────────────────────────────────────────────────────

  updateMatch(id: number, change: Partial<MatchSummary>): MatchSummary | undefined {
    this.matches = this.matches.map((m) => (m.id === id ? { ...m, ...change } : m));
    return this.matches.find((m) => m.id === id);
  }

  updateClip(id: number, change: Partial<Clip>): Clip | undefined {
    this.clips = this.clips.map((c) => (c.id === id ? { ...c, ...change } : c));
    return this.clips.find((c) => c.id === id);
  }

  // Deleting a recording never takes its clips along: with clips, the row stays without its video.
  private removeRecording(id: number): 'deleted' | 'stubbed' {
    if (this.clips.some((c) => c.parentMatchId === id)) {
      this.updateMatch(id, { videoPath: null, fileSizeBytes: null });
      return 'stubbed';
    }
    this.matches = this.matches.filter((m) => m.id !== id);
    return 'deleted';
  }

  private addPendingClip(parentMatchId: number, body: unknown): Clip {
    const { startOffsetS, endOffsetS } = body as { startOffsetS: number; endOffsetS: number };
    const created: Clip = {
      id: Math.max(0, ...this.clips.map((c) => c.id)) + 1,
      parentMatchId,
      kind: 'manual',
      triggerReason: null,
      startOffsetS,
      endOffsetS,
      label: null,
      videoPath: null,
      thumbPath: null,
      fileSizeBytes: null,
      status: 'pending',
      error: null,
      createdAt: Date.now(),
      starred: false,
    };
    this.clips = [created, ...this.clips];
    return created;
  }

  // The core's own rules, copied by hand from internal/store/buckets.go. Using the app's version here
  // would hide a mistake in it: the badge and the list would be wrong together.
  private counts(): BucketCounts {
    const count = (rule: (m: MatchSummary) => boolean): number => this.matches.filter(rule).length;
    const isEvent = (m: MatchSummary): boolean => m.lobbyType === 12 || m.gameMode === 19;
    const isEnriched = (m: MatchSummary): boolean => m.enrichmentState === 'enriched';
    return {
      ranked: count((m) => isEnriched(m) && m.lobbyType === 7),
      unranked: count(
        (m) =>
          isEnriched(m) &&
          m.recordKind === 'match' &&
          m.lobbyType !== 7 &&
          !isEvent(m) &&
          m.gameMode !== 23 &&
          m.gameMode !== 18,
      ),
      turbo: count((m) => m.gameMode === 23),
      abilityDraft: count((m) => m.gameMode === 18),
      event: count(isEvent),
      manual: count((m) => m.recordKind === 'manual'),
      clips: this.clips.length,
      unsorted: count((m) => m.recordKind === 'match' && !isEnriched(m) && !isEvent(m)),
    };
  }
}

function withMatchId<T>(
  rows: readonly T[] | undefined,
  matchId: number,
): (T & { matchId: number })[] {
  return (rows ?? []).map((row) => ({ ...row, matchId }));
}

// The page and the core are on different ports, so the browser wants these on every answer.
const CORS = {
  'access-control-allow-origin': '*',
  'access-control-allow-methods': '*',
  'access-control-allow-headers': '*',
};

function json(route: Route, status: number, body: unknown): Promise<void> {
  return route.fulfill({ status, headers: CORS, json: body });
}

function fail(route: Route, status: number, message: string): Promise<void> {
  return json(route, status, { status, error: 'Error', message });
}

// Serves the test video the way the core serves a recording: in byte ranges, which is what lets the
// player jump around in it.
function video(route: Route): Promise<void> {
  const range = /^bytes=(\d+)-(\d*)$/.exec(route.request().headers()['range'] ?? '');
  const headers = { ...CORS, 'accept-ranges': 'bytes' };
  if (range === null) {
    return route.fulfill({ status: 200, headers, contentType: 'video/webm', body: TEST_VOD });
  }
  const last = TEST_VOD.length - 1;
  const from = Number(range[1]);
  const to = range[2] ? Math.min(Number(range[2]), last) : last;
  return route.fulfill({
    status: 206,
    headers: { ...headers, 'content-range': `bytes ${from}-${to}/${TEST_VOD.length}` },
    contentType: 'video/webm',
    body: TEST_VOD.subarray(from, to + 1),
  });
}
