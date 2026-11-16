import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { startLibrary, useLibraryStore } from './library';
import type { MatchSummary } from '../api/client';

// Integration coverage for the storage-events wiring in startLibrary: a retention.swept frame drives a
// library refetch, a low-disk error frame lands in the banner state, and a socket reconnect reconciles
// with a fresh refetch. Drives a fake WebSocket + stubbed fetch under fake timers (Node env — no DOM).

const EMPTY_COUNTS = {
  ranked: 0,
  unranked: 0,
  turbo: 0,
  abilityDraft: 0,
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
    diskWarning: null,
    deleteError: null,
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

  it('stops a bulk delete at a delete that timed out and counts the rest as not deleted', async () => {
    fetchMock.mockImplementation((url: unknown, init?: { method?: string }) => {
      if (init?.method === 'DELETE' && String(url).endsWith('/matches/2')) {
        return Promise.reject(new DOMException('signal timed out', 'TimeoutError'));
      }
      return answerAsCore(url);
    });

    await useLibraryStore.getState().deleteMatches([1, 2, 3, 4]);
    await flush();

    const deletes = fetchMock.mock.calls.filter((c) => c[1]?.method === 'DELETE');
    expect(deletes.map((c) => String(c[0]))).toEqual([
      expect.stringMatching(/\/matches\/1$/),
      expect.stringMatching(/\/matches\/2$/),
    ]);
    expect(useLibraryStore.getState().deleteError).toMatch(
      /^3 of 4 recordings were not deleted: the core didn't answer within 10 minutes/,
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
