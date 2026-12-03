import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { startLibrary, useLibraryStore } from './library';
import { StatusSocket, type MatchSummary } from '../api/client';

// Integration coverage for the storage-events wiring in startLibrary: a retention.swept frame drives a
// library refetch, a low-disk error frame lands in the banner state, and a socket reconnect reconciles
// with a fresh refetch. Drives a fake WebSocket + stubbed fetch under fake timers (Node env — no DOM).

const EMPTY_COUNTS = {
  ranked: 0,
  unranked: 0,
  turbo: 0,
  abilityDraft: 0,
  event: 0,
  manual: 0,
  clips: 0,
  unsorted: 0,
};

const IDLE_STATUS = {
  gsi: { connected: false, lastFrameAgoMs: null },
  obs: { connected: false, sceneActive: false, recording: false },
  fsm: { state: 'IDLE', activeMatchId: null },
};

// Minimal controllable WebSocket: StatusSocket sets on{open,message,close,error} as properties, so the
// test drives lifecycle by invoking them. Every instance is recorded so the reconnect can grab the
// freshly-opened socket.
class FakeWebSocket {
  static instances: FakeWebSocket[] = [];
  onopen: (() => void) | null = null;
  onmessage: ((e: { data: string }) => void) | null = null;
  onclose: (() => void) | null = null;
  onerror: (() => void) | null = null;
  constructor(public url: string) {
    FakeWebSocket.instances.push(this);
  }
  close(): void {
    this.onclose?.();
  }
  emitOpen(): void {
    this.onopen?.();
  }
  emitMessage(obj: unknown): void {
    this.onmessage?.({ data: JSON.stringify(obj) });
  }
}

let fetchMock: ReturnType<typeof vi.fn>;

function matchesCallCount(): number {
  return fetchMock.mock.calls.filter((c) => String(c[0]).includes('/matches')).length;
}

// The stubbed core: an empty library, an idle status, and every request succeeding.
function answerAsCore(url: unknown): Promise<unknown> {
  const u = String(url);
  const json = u.includes('/buckets/counts')
    ? EMPTY_COUNTS
    : u.includes('/status')
      ? IDLE_STATUS
      : u.includes('/clips')
        ? []
        : []; // '/matches'
  return Promise.resolve({
    ok: true,
    json: async () => json,
    text: async () => JSON.stringify(json),
  });
}

// Flush pending microtasks (fetch/allSettled resolutions) without advancing wall-clock timers.
async function flush(): Promise<void> {
  await vi.advanceTimersByTimeAsync(0);
}

beforeEach(() => {
  vi.useFakeTimers();
  FakeWebSocket.instances = [];
  useLibraryStore.setState({
    matches: [],
    clips: [],
    counts: EMPTY_COUNTS,
    status: null,
    loadState: 'idle',
    deletingMatchIds: new Set<number>(),
    deletingClipIds: new Set<number>(),
    queuedMatchIds: new Set<number>(),
    queuedClipIds: new Set<number>(),
    diskWarning: null,
    deleteError: null,
    selectedMatchId: null,
    selectedClipId: null,
  });
  fetchMock = vi.fn(answerAsCore);
  vi.stubGlobal('fetch', fetchMock);
  vi.stubGlobal('WebSocket', FakeWebSocket);
  vi.stubGlobal('window', {});
});

afterEach(() => {
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

describe('startLibrary storage-events wiring', () => {
  it('refetches the library on a retention.swept frame', async () => {
    const teardown = startLibrary();
    await flush(); // initial load + status prime settle
    const ws = FakeWebSocket.instances[0];
    const before = matchesCallCount();

    ws.emitMessage({ type: 'retention.swept', payload: { freedBytes: 1000, deletedIds: [7] } });
    await vi.advanceTimersByTimeAsync(200); // scheduleReload's coalescing delay
    await flush();

    expect(matchesCallCount()).toBeGreaterThan(before);
    teardown();
  });

  it('lands a low-disk error frame in the banner state', async () => {
    const teardown = startLibrary();
    await flush();
    const ws = FakeWebSocket.instances[0];

    ws.emitMessage({
      type: 'error',
      payload: { scope: 'disk', freeBytes: 500, thresholdBytes: 1000, message: 'Low disk space' },
    });
    await flush();

    expect(useLibraryStore.getState().diskWarning).toEqual({
      freeBytes: 500,
      thresholdBytes: 1000,
      message: 'Low disk space',
    });
    teardown();
  });

  it('reconciles with a refetch when the socket reconnects', async () => {
    const teardown = startLibrary();
    await flush();
    // Establish the first connection (its own reconcile) so the baseline already accounts for it.
    FakeWebSocket.instances[0].emitOpen();
    await flush();
    const before = matchesCallCount();

    // Drop the socket, let the backoff elapse so it reopens, then complete the reconnect handshake.
    FakeWebSocket.instances[0].close();
    await vi.advanceTimersByTimeAsync(500); // exponential-backoff initial delay
    const reconnected = FakeWebSocket.instances[FakeWebSocket.instances.length - 1];
    reconnected.emitOpen();
    await flush();

    expect(matchesCallCount()).toBeGreaterThan(before);
    teardown();
  });
});

describe('startLibrary frame reloads', () => {
  it('reloads in place on a library frame, unlike the first load', async () => {
    const teardown = startLibrary();
    // The first load has nothing to show yet, so it shows the loading state.
    expect(useLibraryStore.getState().loadState).toBe('loading');
    await flush();
    expect(useLibraryStore.getState().loadState).toBe('ready');
    // Hold the frame's reload in flight to see what the table shows meanwhile.
    let release!: () => void;
    const held = new Promise<void>((resolve) => (release = resolve));
    fetchMock.mockImplementation(async (url: unknown) => {
      await held;
      return answerAsCore(url);
    });
    const before = matchesCallCount();

    for (const frame of [
      { type: 'match.deleted', payload: { id: 7, outcome: 'deleted' } },
      { type: 'match.recorded', payload: { id: 8 } },
      {
        type: 'clip.ready',
        payload: { clipId: 3, parentMatchId: 8, status: 'ready', videoPath: null },
      },
    ]) {
      FakeWebSocket.instances[0].emitMessage(frame);
      await vi.advanceTimersByTimeAsync(200); // scheduleReload's coalescing delay

      // The reload is in flight and the rows stay up: the loading state would unmount them all.
      expect(useLibraryStore.getState().loadState).toBe('ready');
    }
    expect(matchesCallCount()).toBeGreaterThan(before);
    release();
    await flush();
    expect(useLibraryStore.getState().loadState).toBe('ready');
    teardown();
  });

  it('still shows the error state when a frame reload cannot reach the core', async () => {
    const teardown = startLibrary();
    await flush();
    fetchMock.mockImplementation(() => Promise.reject(new TypeError('Failed to fetch')));

    FakeWebSocket.instances[0].emitMessage({
      type: 'retention.swept',
      payload: { deletedIds: [] },
    });
    await vi.advanceTimersByTimeAsync(200);
    await flush();

    expect(useLibraryStore.getState().loadState).toBe('error');
    teardown();
  });
});

describe('startLibrary match.deleted wiring', () => {
  it('refetches the library on a match.deleted frame', async () => {
    // The frame a delete that waited behind an archive pass sends once it lands, whichever window
    // asked for it and whether or not that window is still waiting on the response.
    const teardown = startLibrary();
    await flush();
    const ws = FakeWebSocket.instances[0];
    const before = matchesCallCount();

    ws.emitMessage({ type: 'match.deleted', payload: { id: 7, outcome: 'deleted' } });
    await vi.advanceTimersByTimeAsync(200); // scheduleReload's coalescing delay
    await flush();

    expect(matchesCallCount()).toBeGreaterThan(before);
    teardown();
  });
});

// A DELETE the core refuses with its JSON error body; every other request answers as answerAsCore.
function failDeletes(failing: (url: string) => boolean, status = 500, message = 'database is locked'): void {
  fetchMock.mockImplementation((url: unknown, init?: { method?: string }) => {
    if (init?.method === 'DELETE' && failing(String(url))) {
      const body = { status, error: 'Error', message };
      return Promise.resolve({
        ok: false,
        status,
        statusText: 'Error',
        json: async () => body,
        text: async () => JSON.stringify(body),
      });
    }
    return answerAsCore(url);
  });
}

// GET /matches, the list a reload fetches (not DELETE /matches/{id}).
function listCallCount(): number {
  return fetchMock.mock.calls.filter((c) => String(c[0]).endsWith('/matches')).length;
}

describe('a failed delete', () => {
  it('reports the reason and reloads the list instead of rejecting', async () => {
    failDeletes(() => true);
    const before = listCallCount();

    await expect(useLibraryStore.getState().deleteMatch(7)).resolves.toBeUndefined();
    await flush();

    expect(useLibraryStore.getState().deleteError).toBe(
      'The recording was not deleted: database is locked',
    );
    expect(listCallCount()).toBeGreaterThan(before);
  });

  it('takes a recording the core no longer has as deleted, not as a failure', async () => {
    // Swept by retention, or deleted from another window, a moment before: the delete got what it
    // asked for, so no banner says otherwise.
    failDeletes(() => true, 404, 'No match 7');
    useLibraryStore.setState({ matches: [{ id: 7 } as MatchSummary], deleteError: null });

    await useLibraryStore.getState().deleteMatch(7);
    await flush();

    expect(useLibraryStore.getState().deleteError).toBeNull();
    expect(useLibraryStore.getState().matches).toEqual([]);
  });

  it('sends every row of a bulk delete past one that timed out, and says which did not go', async () => {
    // The core answers a delete within half a minute even behind an archive pass, so a timeout means
    // it hung; the others were already sent and stand on their own.
    fetchMock.mockImplementation((url: unknown, init?: { method?: string }) => {
      if (init?.method === 'DELETE' && String(url).endsWith('/matches/2')) {
        return Promise.reject(new DOMException('signal timed out', 'TimeoutError'));
      }
      return answerAsCore(url);
    });

    await useLibraryStore.getState().deleteMatches([1, 2, 3, 4]);
    await flush();

    const deletes = fetchMock.mock.calls.filter((c) => c[1]?.method === 'DELETE');
    expect(deletes).toHaveLength(4);
    expect(useLibraryStore.getState().deleteError).toMatch(
      /^1 of 4 recordings was not deleted: the core didn't answer within 10 minutes/,
    );
  });

  it('reports the failures of a bulk delete once, after the rest went', async () => {
    failDeletes((url) => url.endsWith('/matches/2'));
    useLibraryStore.setState({ deleteError: 'an older failure' });
    const before = listCallCount();

    await useLibraryStore.getState().deleteMatches([1, 2, 3]);
    await flush();

    const deletes = fetchMock.mock.calls.filter((c) => c[1]?.method === 'DELETE');
    expect(deletes.map((c) => String(c[0]))).toEqual([
      expect.stringMatching(/\/matches\/1$/),
      expect.stringMatching(/\/matches\/2$/),
      expect.stringMatching(/\/matches\/3$/),
    ]);
    expect(useLibraryStore.getState().deleteError).toBe(
      '1 of 3 recordings was not deleted: database is locked',
    );
    expect(listCallCount()).toBeGreaterThan(before);
  });

  it('reports a failed clip delete the same way', async () => {
    failDeletes((url) => url.includes('/clips/'));
    const before = listCallCount();

    await useLibraryStore.getState().deleteClip(4);
    await flush();

    expect(useLibraryStore.getState().deleteError).toBe(
      'The clip was not deleted: database is locked',
    );
    expect(listCallCount()).toBeGreaterThan(before);
  });

  it('clears an earlier failure once a delete goes through', async () => {
    useLibraryStore.setState({ deleteError: 'an older failure' });

    await useLibraryStore.getState().deleteClips([4, 5]);
    await flush();

    expect(useLibraryStore.getState().deleteError).toBeNull();
  });
});

// What the core holds, for the delete tests below: each list is what its GET returns.
interface CoreLibrary {
  matches: { id: number; videoPath?: string | null }[];
  clips: { id: number; parentMatchId: number }[];
}

// The answer to a DELETE the core queued behind its maintenance lock: it keeps the row until it does
// the delete, which a test plays by dropping the row from its CoreLibrary and sending the frame.
const QUEUED = Symbol('queued');

// A DELETE the core queues only after waiting its half minute for the maintenance lock: answered
// QUEUED once the test releases it (see heldQueue).
interface HeldQueue {
  readonly queuedOnRelease: Promise<void>;
}

// Stubs fetch with a core holding `core`. A DELETE drops its row there first, as the core does once
// it has its maintenance lock, and is then answered with whatever `answer` returns for its URL; one
// answered QUEUED (at once, or held) drops nothing yet and gets the core's 202. Returns the URLs of
// the DELETEs sent, in order.
function serveLibrary(
  core: CoreLibrary,
  answer: (url: string) => Promise<unknown> | typeof QUEUED | HeldQueue,
): string[] {
  const deletes: string[] = [];
  fetchMock.mockImplementation((url: unknown, init?: { method?: string }) => {
    const u = String(url);
    if (init?.method === 'DELETE') {
      deletes.push(u);
      const answered = answer(u);
      const queued = { ok: true, status: 202, json: async () => ({ outcome: 'queued' }) };
      if (answered === QUEUED) return Promise.resolve(queued);
      if ('queuedOnRelease' in answered) return answered.queuedOnRelease.then(() => queued);
      core.matches = core.matches.filter((m) => !u.endsWith(`/matches/${m.id}`));
      core.clips = core.clips.filter((c) => !u.endsWith(`/clips/${c.id}`));
      return answered;
    }
    const json = u.includes('/buckets/counts')
      ? EMPTY_COUNTS
      : u.includes('/status')
        ? IDLE_STATUS
        : u.includes('/clips')
          ? core.clips
          : core.matches;
    return Promise.resolve({
      ok: true,
      json: async () => json,
      text: async () => JSON.stringify(json),
    });
  });
  return deletes;
}

// The answers a DELETE can get: done, refused (a locked file, say), or never answered in time.
const deleted = (): Promise<unknown> =>
  Promise.resolve({ ok: true, status: 200, json: async () => ({ outcome: 'deleted' }) });
const refused = (): Promise<unknown> =>
  Promise.resolve({ ok: false, status: 500, statusText: 'Internal Server Error' });
const timedOut = (): Promise<unknown> =>
  Promise.reject(new DOMException('The operation timed out.', 'TimeoutError'));

// A DELETE the core is still waiting on (its half-minute wait for the maintenance lock), answered when
// the test releases it.
function heldDelete(): { answer: Promise<unknown>; release: () => void } {
  let release!: () => void;
  const answer = new Promise<void>((resolve) => (release = resolve)).then(deleted);
  return { answer, release };
}

// A DELETE the core waits on for its maintenance lock and then queues, answered when the test releases
// it. Its row stays in the core's list meanwhile.
function heldQueue(): { answer: HeldQueue; release: () => void } {
  let release!: () => void;
  const queuedOnRelease = new Promise<void>((resolve) => (release = resolve));
  return { answer: { queuedOnRelease }, release };
}

const matchIds = (): number[] => useLibraryStore.getState().matches.map((m) => m.id);
const clipIds = (): number[] => useLibraryStore.getState().clips.map((c) => c.id);
const byId = (a: number, b: number): number => a - b;
const deletingMatches = (): number[] => [...useLibraryStore.getState().deletingMatchIds].sort(byId);
const deletingClips = (): number[] => [...useLibraryStore.getState().deletingClipIds].sort(byId);
const queuedMatches = (): number[] => [...useLibraryStore.getState().queuedMatchIds].sort(byId);
const queuedClips = (): number[] => [...useLibraryStore.getState().queuedClipIds].sort(byId);

describe('a delete the core queues', () => {
  it('marks a recording as deleting while its delete request is in flight', async () => {
    const held = heldDelete();
    serveLibrary({ matches: [{ id: 7 }, { id: 8 }], clips: [] }, () => held.answer);
    const teardown = startLibrary();
    await flush();

    const run = useLibraryStore.getState().deleteMatch(7);
    await flush();
    expect(deletingMatches()).toEqual([7]);
    expect(matchIds()).toEqual([7, 8]);

    held.release();
    await run;
    expect(deletingMatches()).toEqual([]);
    expect(matchIds()).toEqual([8]);
    teardown();
  });

  it('keeps a recording the core queued marked until its match.deleted frame drops it', async () => {
    // The core waited out its half minute for the maintenance lock and queued the delete: the row is
    // still there, and nothing but the frame will say when it goes.
    const core: CoreLibrary = { matches: [{ id: 7 }, { id: 8 }], clips: [] };
    serveLibrary(core, () => QUEUED);
    const teardown = startLibrary();
    await flush();

    await useLibraryStore.getState().deleteMatch(7);
    expect(deletingMatches()).toEqual([]);
    expect(queuedMatches()).toEqual([7]);
    expect(matchIds()).toEqual([7, 8]);
    expect(useLibraryStore.getState().deleteError).toBeNull();

    // The lock frees and the core does the delete.
    core.matches = [{ id: 8 }];
    FakeWebSocket.instances[0].emitMessage({
      type: 'match.deleted',
      payload: { id: 7, outcome: 'deleted' },
    });
    // Gone at once, before the frame's reload, so it never shows as an ordinary row meanwhile.
    expect(matchIds()).toEqual([8]);
    expect(queuedMatches()).toEqual([]);
    await vi.advanceTimersByTimeAsync(200);
    await flush();
    expect(matchIds()).toEqual([8]);
    teardown();
  });

  it('keeps the stub of a queued recording with clips once its frame says it was stubbed', async () => {
    const core: CoreLibrary = {
      matches: [{ id: 7, videoPath: 'C:/vods/7.mp4' }],
      clips: [{ id: 5, parentMatchId: 7 }],
    };
    serveLibrary(core, () => QUEUED);
    const teardown = startLibrary();
    await flush();

    await useLibraryStore.getState().deleteMatch(7);
    FakeWebSocket.instances[0].emitMessage({
      type: 'match.deleted',
      payload: { id: 7, outcome: 'stubbed' },
    });

    expect(useLibraryStore.getState().matches).toEqual([
      expect.objectContaining({ id: 7, videoPath: null }),
    ]);
    expect(clipIds()).toEqual([5]);
    expect(queuedMatches()).toEqual([]);
    teardown();
  });

  it('keeps a clip the core queued marked until its clip.deleted frame drops it', async () => {
    const core: CoreLibrary = {
      matches: [{ id: 1 }],
      clips: [5, 6].map((id) => ({ id, parentMatchId: 1 })),
    };
    serveLibrary(core, () => QUEUED);
    const teardown = startLibrary();
    await flush();

    await expect(useLibraryStore.getState().deleteClip(5)).resolves.toBe('queued');
    expect(deletingClips()).toEqual([]);
    expect(queuedClips()).toEqual([5]);
    expect(clipIds()).toEqual([5, 6]);

    core.clips = [{ id: 6, parentMatchId: 1 }];
    FakeWebSocket.instances[0].emitMessage({
      type: 'clip.deleted',
      payload: { clipId: 5, parentMatchId: 1 },
    });
    expect(clipIds()).toEqual([6]);
    expect(queuedClips()).toEqual([]);
    teardown();
  });

  it('keeps the first load when a delete frame comes before it lands', async () => {
    // Dropping the first load would leave the library empty until the frame's reload landed.
    const core: CoreLibrary = { matches: [{ id: 7 }, { id: 8 }], clips: [] };
    serveLibrary(core, () => QUEUED);
    let release!: () => void;
    const held = new Promise<void>((resolve) => (release = resolve));
    const serve = fetchMock.getMockImplementation() as (url: unknown) => Promise<unknown>;
    fetchMock.mockImplementation(async (url: unknown) => {
      const answer = serve(url);
      await held;
      return answer;
    });
    const teardown = startLibrary();
    await flush();
    expect(useLibraryStore.getState().loadState).toBe('loading');

    core.matches = [{ id: 8 }];
    FakeWebSocket.instances[0].emitMessage({
      type: 'match.deleted',
      payload: { id: 7, outcome: 'deleted' },
    });
    release();
    await flush();

    // The first load shows what it read (7 too, for now), and the frame's reload then drops 7.
    expect(useLibraryStore.getState().loadState).toBe('ready');
    expect(matchIds()).toEqual([7, 8]);
    await vi.advanceTimersByTimeAsync(200);
    await flush();
    expect(matchIds()).toEqual([8]);
    teardown();
  });

  it('keeps a reload that read the list before a delete frame from bringing the row back', async () => {
    // Another frame's reload read the list while the core still had recording 7, then clip 5, and is
    // still out when the delete's frame comes.
    const core: CoreLibrary = {
      matches: [{ id: 7 }, { id: 8 }],
      clips: [{ id: 5, parentMatchId: 8 }],
    };
    serveLibrary(core, () => QUEUED);
    const teardown = startLibrary();
    await flush();
    await useLibraryStore.getState().deleteMatch(7);
    await useLibraryStore.getState().deleteClip(5);
    const ws = FakeWebSocket.instances[0];
    // From here each GET reads the core's list when it is sent, and is answered once released.
    const serve = fetchMock.getMockImplementation() as (
      url: unknown,
      init?: { method?: string },
    ) => Promise<unknown>;
    let held: Promise<void> = Promise.resolve();
    fetchMock.mockImplementation(async (url: unknown, init?: { method?: string }) => {
      const answer = serve(url, init);
      await held;
      return answer;
    });
    // Sends a reload that reads the core as it is now, does `done` to the core and sends its frame,
    // then lets the reload land.
    const staleReloadThen = async (done: () => void, frame: unknown): Promise<void> => {
      let release!: () => void;
      held = new Promise<void>((resolve) => (release = resolve));
      ws.emitMessage({ type: 'match.enriched', payload: { id: 8 } });
      await vi.advanceTimersByTimeAsync(200); // its reload goes out
      done();
      ws.emitMessage(frame);
      release();
      await flush();
    };

    await staleReloadThen(() => (core.matches = [{ id: 8 }]), {
      type: 'match.deleted',
      payload: { id: 7, outcome: 'deleted' },
    });
    // The reload read 7, but was dropped: 7 doesn't come back as an ordinary row.
    expect(matchIds()).toEqual([8]);
    expect(clipIds()).toEqual([5]);

    await staleReloadThen(() => (core.clips = []), {
      type: 'clip.deleted',
      payload: { clipId: 5, parentMatchId: 8 },
    });
    expect(clipIds()).toEqual([]);
    expect(matchIds()).toEqual([8]);
    teardown();
  });

  it('marks the rows of a bulk delete the core queued, and drops the ones it did', async () => {
    serveLibrary({ matches: [{ id: 7 }, { id: 8 }, { id: 9 }], clips: [] }, (url) =>
      url.endsWith('/matches/7') ? QUEUED : deleted(),
    );
    const teardown = startLibrary();
    await flush();

    await useLibraryStore.getState().deleteMatches([7, 8]);

    expect(matchIds()).toEqual([7, 9]);
    expect(deletingMatches()).toEqual([]);
    expect(queuedMatches()).toEqual([7]);
    expect(useLibraryStore.getState().deleteError).toBeNull();
    teardown();
  });

  it('does not mark a queued row again once the core said its delete is over', async () => {
    // The core queued 8's delete and, the lock free again, did it at once: its frame came before the
    // bulk run that asked for it settled, since 7's answer was still out. Clip 5 likewise.
    const held = heldDelete();
    const core: CoreLibrary = {
      matches: [{ id: 7 }, { id: 8, videoPath: 'C:/vods/8.mp4' }],
      clips: [5, 6].map((id) => ({ id, parentMatchId: 8 })),
    };
    serveLibrary(core, (url) =>
      url.endsWith('/matches/7') || url.endsWith('/clips/6') ? held.answer : QUEUED,
    );
    const teardown = startLibrary();
    await flush();
    const ws = FakeWebSocket.instances[0];

    const recordings = useLibraryStore.getState().deleteMatches([7, 8]);
    const clips = useLibraryStore.getState().deleteClips([5, 6]);
    await flush();
    ws.emitMessage({ type: 'match.deleted', payload: { id: 8, outcome: 'stubbed' } });
    core.clips = [{ id: 6, parentMatchId: 8 }];
    ws.emitMessage({ type: 'clip.deleted', payload: { clipId: 5, parentMatchId: 8 } });
    held.release();
    await recordings;
    await clips;

    expect(queuedMatches()).toEqual([]);
    expect(queuedClips()).toEqual([]);
    expect(useLibraryStore.getState().matches).toEqual([
      expect.objectContaining({ id: 8, videoPath: null }),
    ]);
    teardown();
  });

  it('does not mark a queued row again once the core said its delete failed', async () => {
    // As above, but the core could not do 8's queued delete, nor clip 5's: their delete.failed frames
    // came while 7's and clip 6's answers were still out.
    const held = heldDelete();
    const core: CoreLibrary = {
      matches: [{ id: 7 }, { id: 8 }],
      clips: [5, 6].map((id) => ({ id, parentMatchId: 8 })),
    };
    serveLibrary(core, (url) =>
      url.endsWith('/matches/7') || url.endsWith('/clips/6') ? held.answer : QUEUED,
    );
    const teardown = startLibrary();
    await flush();
    const ws = FakeWebSocket.instances[0];

    const recordings = useLibraryStore.getState().deleteMatches([7, 8]);
    const clips = useLibraryStore.getState().deleteClips([5, 6]);
    await flush();
    ws.emitMessage({
      type: 'delete.failed',
      payload: { kind: 'match', id: 8, message: 'database is locked' },
    });
    ws.emitMessage({
      type: 'delete.failed',
      payload: { kind: 'clip', id: 5, message: 'database is locked' },
    });
    held.release();
    await recordings;
    await clips;

    // Not "Deleting…" next to a banner that says the delete failed.
    expect(queuedMatches()).toEqual([]);
    expect(queuedClips()).toEqual([]);
    expect(useLibraryStore.getState().deleteError).toBe(
      'The clip was not deleted: database is locked',
    );
    teardown();
  });

  it('keeps a clip delete and a recording delete with the same id apart', async () => {
    // Recording 7 and clip 7 (of recording 1) both exist: each delete marks, and is done, on its own.
    const held = heldDelete();
    const core: CoreLibrary = {
      matches: [{ id: 1 }, { id: 7 }],
      clips: [{ id: 7, parentMatchId: 1 }],
    };
    serveLibrary(core, (url) => (url.endsWith('/matches/7') ? held.answer : QUEUED));
    const teardown = startLibrary();
    await flush();

    const recording = useLibraryStore.getState().deleteMatch(7);
    await expect(useLibraryStore.getState().deleteClip(7)).resolves.toBe('queued');
    expect(deletingMatches()).toEqual([7]);
    expect(deletingClips()).toEqual([]);
    expect(queuedMatches()).toEqual([]);
    expect(queuedClips()).toEqual([7]);

    // The recording's delete is done: only the recording goes, and the clip stays queued.
    held.release();
    await recording;
    expect(matchIds()).toEqual([1]);
    expect(clipIds()).toEqual([7]);
    expect(queuedClips()).toEqual([7]);

    // The clip's frame drops the clip alone.
    core.clips = [];
    FakeWebSocket.instances[0].emitMessage({
      type: 'clip.deleted',
      payload: { clipId: 7, parentMatchId: 1 },
    });
    expect(clipIds()).toEqual([]);
    expect(matchIds()).toEqual([1]);
    expect(queuedClips()).toEqual([]);
    teardown();
  });

  it('drops each row of a bulk delete as its answer comes', async () => {
    const held = heldDelete();
    serveLibrary({ matches: [{ id: 7 }, { id: 8 }, { id: 9 }], clips: [] }, (url) =>
      url.endsWith('/matches/8') ? held.answer : deleted(),
    );
    const teardown = startLibrary();
    await flush();

    const run = useLibraryStore.getState().deleteMatches([7, 8]);
    await flush();
    // 7 is done and goes at once; 8 still waits on the core's lock and stays marked.
    expect(deletingMatches()).toEqual([8]);
    expect(matchIds()).toEqual([8, 9]);

    held.release();
    await run;
    expect(deletingMatches()).toEqual([]);
    expect(matchIds()).toEqual([9]);
    teardown();
  });

  it('leaves a recording made since alone when the rest of a bulk delete is answered', async () => {
    // 8, the newest, is deleted at once and its frame drops it. 7 waits half a minute for the core's
    // lock, and meanwhile a new recording takes id 8 and is opened in the player.
    const held = heldQueue();
    const core: CoreLibrary = { matches: [{ id: 8 }, { id: 7 }], clips: [] };
    serveLibrary(core, (url) => (url.endsWith('/matches/7') ? held.answer : deleted()));
    const teardown = startLibrary();
    await flush();
    const ws = FakeWebSocket.instances[0];

    const run = useLibraryStore.getState().deleteMatches([8, 7]);
    await flush();
    ws.emitMessage({ type: 'match.deleted', payload: { id: 8, outcome: 'deleted' } });
    await vi.advanceTimersByTimeAsync(200);
    await flush();
    expect(matchIds()).toEqual([7]);

    core.matches = [{ id: 8, videoPath: 'C:/vods/new-8.mp4' }, ...core.matches];
    ws.emitMessage({ type: 'match.recorded', payload: { id: 8 } });
    await vi.advanceTimersByTimeAsync(200);
    await flush();
    useLibraryStore.getState().selectMatch(8);

    held.release();
    await run;
    await flush();

    // The new 8 stays listed, with its video, and open in the player.
    expect(useLibraryStore.getState().matches).toEqual([
      expect.objectContaining({ id: 8, videoPath: 'C:/vods/new-8.mp4' }),
      expect.objectContaining({ id: 7 }),
    ]);
    expect(useLibraryStore.getState().selectedMatchId).toBe(8);
    expect(deletingMatches()).toEqual([]);
    expect(queuedMatches()).toEqual([7]);
    teardown();
  });

  it('leaves a clip cut since alone when the rest of a bulk delete is answered', async () => {
    // As above for clips: 5 is deleted at once, 4 waits for the lock, and meanwhile an auto clip (a
    // rampage) takes id 5 and is played.
    const held = heldQueue();
    const core: CoreLibrary = {
      matches: [{ id: 1 }],
      clips: [5, 4].map((id) => ({ id, parentMatchId: 1 })),
    };
    serveLibrary(core, (url) => (url.endsWith('/clips/4') ? held.answer : deleted()));
    const teardown = startLibrary();
    await flush();
    const ws = FakeWebSocket.instances[0];

    const run = useLibraryStore.getState().deleteClips([5, 4]);
    await flush();
    ws.emitMessage({ type: 'clip.deleted', payload: { clipId: 5, parentMatchId: 1 } });
    await vi.advanceTimersByTimeAsync(200);
    await flush();
    expect(clipIds()).toEqual([4]);

    const cut = { id: 5, parentMatchId: 1 };
    core.clips = [cut, ...core.clips];
    ws.emitMessage({ type: 'clip.created', payload: cut });
    await vi.advanceTimersByTimeAsync(200);
    await flush();
    useLibraryStore.getState().selectClip(useLibraryStore.getState().clips[0]);

    held.release();
    await run;
    await flush();

    expect(clipIds()).toEqual([5, 4]);
    expect(useLibraryStore.getState().selectedClipId).toBe(5);
    expect(deletingClips()).toEqual([]);
    expect(queuedClips()).toEqual([4]);
    teardown();
  });

  it('leaves a row made since alone when a delete is answered only after its frame', async () => {
    // The core did recording 8's and clip 5's deletes and sent their frames, but their answers are
    // read here only once a new recording and a new clip have taken those ids.
    const heldRecording = heldDelete();
    const heldClip = heldDelete();
    const core: CoreLibrary = {
      matches: [{ id: 8 }, { id: 1 }],
      clips: [{ id: 5, parentMatchId: 1 }],
    };
    serveLibrary(core, (url) =>
      url.endsWith('/matches/8') ? heldRecording.answer : heldClip.answer,
    );
    const teardown = startLibrary();
    await flush();
    const ws = FakeWebSocket.instances[0];

    const recording = useLibraryStore.getState().deleteMatch(8);
    const clip = useLibraryStore.getState().deleteClip(5);
    await flush();
    ws.emitMessage({ type: 'match.deleted', payload: { id: 8, outcome: 'deleted' } });
    ws.emitMessage({ type: 'clip.deleted', payload: { clipId: 5, parentMatchId: 1 } });
    expect(matchIds()).toEqual([1]);
    expect(clipIds()).toEqual([]);

    core.matches = [{ id: 8 }, { id: 1 }];
    core.clips = [{ id: 5, parentMatchId: 1 }];
    ws.emitMessage({ type: 'match.recorded', payload: { id: 8 } });
    ws.emitMessage({ type: 'clip.created', payload: { id: 5, parentMatchId: 1 } });
    await vi.advanceTimersByTimeAsync(200);
    await flush();
    expect(matchIds()).toEqual([8, 1]);
    expect(clipIds()).toEqual([5]);

    heldRecording.release();
    heldClip.release();
    await recording;
    await expect(clip).resolves.toBe('deleted');

    expect(matchIds()).toEqual([8, 1]);
    expect(clipIds()).toEqual([5]);
    expect(deletingMatches()).toEqual([]);
    expect(deletingClips()).toEqual([]);
    teardown();
  });

  it('sends every row of a bulk delete at once, so none is left in a window that closes', async () => {
    // The first delete waits its half minute for the core's maintenance lock. Had the rest waited in
    // this window behind it, closing the window to the tray then would have lost them: the core never
    // heard of them.
    const held = heldDelete();
    const deletes = serveLibrary(
      {
        matches: [{ id: 7 }, { id: 8 }, { id: 9 }],
        clips: [5, 6].map((id) => ({ id, parentMatchId: 7 })),
      },
      (url) => (url.endsWith('/matches/7') || url.endsWith('/clips/5') ? held.answer : deleted()),
    );
    const teardown = startLibrary();
    await flush();

    const recordings = useLibraryStore.getState().deleteMatches([7, 8, 9]);
    const clips = useLibraryStore.getState().deleteClips([5, 6]);
    await flush();
    expect(deletes.map((url) => url.replace(/^.*:\d+/, ''))).toEqual([
      '/matches/7',
      '/matches/8',
      '/matches/9',
      '/clips/5',
      '/clips/6',
    ]);

    held.release();
    await recordings;
    await clips;
    teardown();
  });

  it('unmarks a delete that was refused or timed out', async () => {
    serveLibrary({ matches: [{ id: 7 }], clips: [{ id: 5, parentMatchId: 7 }] }, (url) =>
      url.endsWith('/matches/7') ? refused() : timedOut(),
    );
    const teardown = startLibrary();
    await flush();

    await useLibraryStore.getState().deleteMatch(7);
    await expect(useLibraryStore.getState().deleteClip(5)).resolves.toBe('failed');

    expect(deletingMatches()).toEqual([]);
    expect(deletingClips()).toEqual([]);
    teardown();
  });

  it('marks what the core says it is deleting, in a window opened after the deletes were asked for', async () => {
    // The window was closed to the tray while the core waited on its maintenance lock with these
    // queued: the new one learns of them from GET /status, then from each status frame.
    const statusWith = (matchIds: number[], clipIds: number[]) => ({
      ...IDLE_STATUS,
      deletes: { matchIds, clipIds },
    });
    let status = statusWith([7], [5]);
    fetchMock.mockImplementation((url: unknown) =>
      String(url).includes('/status')
        ? Promise.resolve({ ok: true, json: async () => status })
        : answerAsCore(url),
    );
    const teardown = startLibrary();
    await flush();
    expect(queuedMatches()).toEqual([7]);
    expect(queuedClips()).toEqual([5]);

    const ws = FakeWebSocket.instances[0];
    status = statusWith([7, 8], []);
    ws.emitMessage({ type: 'status', payload: status });
    expect(queuedMatches()).toEqual([7, 8]);
    expect(queuedClips()).toEqual([]);

    // A status that changes nothing keeps the very same sets: no re-render every five seconds.
    const before = useLibraryStore.getState().queuedMatchIds;
    ws.emitMessage({ type: 'status', payload: status });
    expect(useLibraryStore.getState().queuedMatchIds).toBe(before);

    // A dropped socket says nothing about them: the core most likely still has them.
    ws.close();
    expect(useLibraryStore.getState().status).toBeNull();
    expect(queuedMatches()).toEqual([7, 8]);
    teardown();
  });

  it('keeps a delete that timed out marked while the core still lists it', async () => {
    // The core didn't answer in time but has the delete still (its status says so), so the row must
    // not look like an ordinary one that can be deleted again.
    serveLibrary({ matches: [{ id: 7 }, { id: 8 }], clips: [] }, timedOut);
    const teardown = startLibrary();
    await flush();
    const ws = FakeWebSocket.instances[0];
    ws.emitMessage({
      type: 'status',
      payload: { ...IDLE_STATUS, deletes: { matchIds: [7], clipIds: [] } },
    });

    await useLibraryStore.getState().deleteMatch(7);
    expect(deletingMatches()).toEqual([]);
    expect(queuedMatches()).toEqual([7]);
    expect(useLibraryStore.getState().deleteError).toMatch(/didn't answer within 10 minutes/);

    // The core lets go of it (it finished it and its frame was missed, or it was restarted).
    ws.emitMessage({
      type: 'status',
      payload: { ...IDLE_STATUS, deletes: { matchIds: [], clipIds: [] } },
    });
    expect(queuedMatches()).toEqual([]);
    teardown();
  });

  it('says why the core could not do a delete it queued, and unmarks the row', async () => {
    const core: CoreLibrary = { matches: [{ id: 7 }], clips: [{ id: 5, parentMatchId: 7 }] };
    serveLibrary(core, () => QUEUED);
    const teardown = startLibrary();
    await flush();
    await useLibraryStore.getState().deleteMatch(7);
    await useLibraryStore.getState().deleteClip(5);
    expect(queuedMatches()).toEqual([7]);
    expect(queuedClips()).toEqual([5]);
    const ws = FakeWebSocket.instances[0];
    const before = matchesCallCount();

    ws.emitMessage({
      type: 'delete.failed',
      payload: { kind: 'match', id: 7, message: 'database is locked' },
    });
    expect(useLibraryStore.getState().deleteError).toBe(
      'The recording was not deleted: database is locked',
    );
    expect(queuedMatches()).toEqual([]);
    expect(queuedClips()).toEqual([5]);
    await flush();
    expect(matchesCallCount()).toBeGreaterThan(before); // reconciled with what the core holds

    ws.emitMessage({ type: 'delete.failed', payload: { kind: 'clip', id: 5, message: 'gone' } });
    expect(useLibraryStore.getState().deleteError).toBe('The clip was not deleted: gone');
    expect(queuedClips()).toEqual([]);
    teardown();
  });

  it('says why a queued delete failed while no window was open, in the window opened next', async () => {
    // The core keeps the frame for the next window and sends it right after the first status, so it
    // can come while the first load is still out.
    serveLibrary({ matches: [{ id: 7 }, { id: 8 }], clips: [] }, () => QUEUED);
    const teardown = startLibrary();
    expect(useLibraryStore.getState().loadState).toBe('loading');

    FakeWebSocket.instances[0].emitMessage({
      type: 'delete.failed',
      payload: { kind: 'match', id: 7, message: 'database is locked' },
    });
    await flush();

    expect(useLibraryStore.getState().deleteError).toBe(
      'The recording was not deleted: database is locked',
    );
    expect(useLibraryStore.getState().loadState).toBe('ready');
    expect(matchIds()).toEqual([7, 8]);
    expect(queuedMatches()).toEqual([]);
    teardown();
  });

  it("tells the core the library's socket shows delete failures, and the player's doesn't", () => {
    // The core keeps a delete.failed frame until a socket that says so takes it: the player's own
    // socket, open alone while the library's backs off, must not spend it.
    vi.stubGlobal('window', { dotarec: { bridgeToken: 't0k' } });
    const teardown = startLibrary();
    const library = FakeWebSocket.instances[0];
    expect(new URL(library.url).searchParams.get('deleteFailures')).toBe('1');
    expect(new URL(library.url).searchParams.get('token')).toBe('t0k');

    // It says so again on every reconnect.
    library.close();
    vi.advanceTimersByTime(500);
    const reconnected = FakeWebSocket.instances[FakeWebSocket.instances.length - 1];
    expect(reconnected).not.toBe(library);
    expect(new URL(reconnected.url).searchParams.get('deleteFailures')).toBe('1');
    teardown();

    const player = new StatusSocket();
    player.onClipEvent(7, () => {});
    player.connect();
    const playerUrl = new URL(FakeWebSocket.instances[FakeWebSocket.instances.length - 1].url);
    expect(playerUrl.searchParams.get('token')).toBe('t0k');
    expect(playerUrl.searchParams.has('deleteFailures')).toBe(false);
    player.close();
  });

  it('marks nothing from an older core whose status has no deletes', async () => {
    const teardown = startLibrary();
    await flush();
    useLibraryStore.setState({ queuedMatchIds: new Set([7]) });

    FakeWebSocket.instances[0].emitMessage({ type: 'status', payload: IDLE_STATUS });

    expect(queuedMatches()).toEqual([]);
    teardown();
  });

  it('marks clips as deleting while their delete requests are in flight, one at a time or in bulk', async () => {
    const held = heldDelete();
    const clips = [5, 6, 7].map((id) => ({ id, parentMatchId: 1 }));
    serveLibrary({ matches: [{ id: 1 }], clips }, (url) =>
      url.endsWith('/clips/5') ? held.answer : deleted(),
    );
    const teardown = startLibrary();
    await flush();

    const one = useLibraryStore.getState().deleteClip(5);
    const bulk = useLibraryStore.getState().deleteClips([6, 7]);
    // 5's request is still out; 6 and 7 went straight to the core behind it and are done.
    await bulk;
    expect(deletingClips()).toEqual([5]);
    expect(clipIds()).toEqual([5]);

    held.release();
    await expect(one).resolves.toBe('deleted');
    expect(deletingClips()).toEqual([]);
    expect(clipIds()).toEqual([]);
    teardown();
  });
});
