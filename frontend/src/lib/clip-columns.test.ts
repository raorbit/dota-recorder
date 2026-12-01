import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { Clip } from '../api/client';
import {
  CLIP_COLUMN_META,
  CLIP_SORT_PREF_KEY,
  DEFAULT_CLIP_SORT,
  clipKindLabel,
  clipLengthS,
  loadClipSort,
  nextClipSort,
  saveClipSort,
  sortClips,
} from './clip-columns';

// A Clip with every field defaulted; tests override only what they exercise.
function mk(over: Partial<Clip> & { id: number }): Clip {
  return {
    parentMatchId: 1,
    kind: 'manual',
    triggerReason: null,
    startOffsetS: 0,
    endOffsetS: 30,
    label: null,
    videoPath: null,
    thumbPath: null,
    fileSizeBytes: null,
    status: 'ready',
    error: null,
    createdAt: 0,
    starred: false,
    ...over,
  };
}

const ids = (clips: readonly Clip[]): number[] => clips.map((c) => c.id);

describe('clipLengthS', () => {
  it('is the rounded span between the offsets', () => {
    expect(clipLengthS(mk({ id: 1, startOffsetS: 10, endOffsetS: 40.4 }))).toBe(30);
    expect(clipLengthS(mk({ id: 1, startOffsetS: 10, endOffsetS: 40.6 }))).toBe(31);
  });
  it('is never negative', () => {
    expect(clipLengthS(mk({ id: 1, startOffsetS: 50, endOffsetS: 40 }))).toBe(0);
  });
});

describe('clipKindLabel', () => {
  it('names the two kinds', () => {
    expect(clipKindLabel(mk({ id: 1, kind: 'auto' }))).toBe('Auto');
    expect(clipKindLabel(mk({ id: 1, kind: 'manual' }))).toBe('Manual');
  });
});

describe('sortClips', () => {
  it('lists newest first by default, as the tab did before it could be sorted', () => {
    const rows = [
      mk({ id: 1, createdAt: 1000 }),
      mk({ id: 3, createdAt: 3000 }),
      mk({ id: 2, createdAt: 2000 }),
    ];
    expect(ids(sortClips(rows, DEFAULT_CLIP_SORT))).toEqual([3, 2, 1]);
    expect(ids(sortClips(rows, { key: 'created', dir: 'asc' }))).toEqual([1, 2, 3]);
  });

  it('does not mutate the input array', () => {
    const rows = [mk({ id: 1, createdAt: 1000 }), mk({ id: 2, createdAt: 2000 })];
    sortClips(rows, DEFAULT_CLIP_SORT);
    expect(ids(rows)).toEqual([1, 2]);
  });

  describe('by star', () => {
    // Ids deliberately out of date order, so the date and not the id is seen to order each group.
    const rows = [
      mk({ id: 1, starred: false, createdAt: 4000 }),
      mk({ id: 2, starred: true, createdAt: 1000 }),
      mk({ id: 3, starred: false, createdAt: 2000 }),
      mk({ id: 4, starred: true, createdAt: 3000 }),
    ];

    it('puts the starred clips first, each group newest first', () => {
      expect(ids(sortClips(rows, { key: 'star', dir: 'desc' }))).toEqual([4, 2, 1, 3]);
    });

    it('reversed, puts the unstarred first and still lists each group newest first', () => {
      expect(ids(sortClips(rows, { key: 'star', dir: 'asc' }))).toEqual([1, 3, 4, 2]);
    });
  });

  it('sorts by the label the row shows, whatever its case, ties newest first', () => {
    const rows = [
      mk({ id: 1, label: 'triple kill', createdAt: 1000 }),
      mk({ id: 2, kind: 'auto', triggerReason: 'rampage', createdAt: 2000 }), // shows "Rampage"
      mk({ id: 3, label: null, createdAt: 3000 }), // shows "Manual"
      mk({ id: 4, label: 'Black Hole', createdAt: 4000 }),
      mk({ id: 5, label: null, createdAt: 5000 }), // shows "Manual"
    ];
    expect(ids(sortClips(rows, { key: 'clip', dir: 'asc' }))).toEqual([4, 5, 3, 2, 1]);
    expect(ids(sortClips(rows, { key: 'clip', dir: 'desc' }))).toEqual([1, 2, 5, 3, 4]);
  });

  it('sorts by length, ties newest first', () => {
    const rows = [
      mk({ id: 1, startOffsetS: 0, endOffsetS: 30, createdAt: 1000 }),
      mk({ id: 2, startOffsetS: 100, endOffsetS: 190, createdAt: 2000 }),
      mk({ id: 3, startOffsetS: 5, endOffsetS: 35, createdAt: 3000 }),
      mk({ id: 4, startOffsetS: 0, endOffsetS: 12, createdAt: 4000 }),
    ];
    expect(ids(sortClips(rows, { key: 'length', dir: 'desc' }))).toEqual([2, 3, 1, 4]);
    expect(ids(sortClips(rows, { key: 'length', dir: 'asc' }))).toEqual([4, 3, 1, 2]);
  });

  it('sorts by kind, ties newest first', () => {
    const rows = [
      mk({ id: 1, kind: 'manual', createdAt: 1000 }),
      mk({ id: 2, kind: 'auto', createdAt: 2000 }),
      mk({ id: 3, kind: 'manual', createdAt: 3000 }),
      mk({ id: 4, kind: 'auto', createdAt: 4000 }),
    ];
    expect(ids(sortClips(rows, { key: 'kind', dir: 'asc' }))).toEqual([4, 2, 3, 1]);
    expect(ids(sortClips(rows, { key: 'kind', dir: 'desc' }))).toEqual([3, 1, 4, 2]);
  });

  it('falls back to newest id first for clips alike in every key', () => {
    const rows = [mk({ id: 1, createdAt: 1000 }), mk({ id: 2, createdAt: 1000 })];
    for (const col of CLIP_COLUMN_META) {
      expect(ids(sortClips(rows, { key: col.key, dir: 'asc' }))).toEqual([2, 1]);
      expect(ids(sortClips(rows, { key: col.key, dir: 'desc' }))).toEqual([2, 1]);
    }
  });
});

describe('nextClipSort', () => {
  it('reverses the sorted column', () => {
    expect(nextClipSort({ key: 'created', dir: 'desc' }, 'created')).toEqual({
      key: 'created',
      dir: 'asc',
    });
    expect(nextClipSort({ key: 'created', dir: 'asc' }, 'created')).toEqual({
      key: 'created',
      dir: 'desc',
    });
  });

  it('starts a number, date or star column largest first and a text column from A', () => {
    expect(nextClipSort(DEFAULT_CLIP_SORT, 'star')).toEqual({ key: 'star', dir: 'desc' });
    expect(nextClipSort(DEFAULT_CLIP_SORT, 'length')).toEqual({ key: 'length', dir: 'desc' });
    expect(nextClipSort(DEFAULT_CLIP_SORT, 'clip')).toEqual({ key: 'clip', dir: 'asc' });
    expect(nextClipSort(DEFAULT_CLIP_SORT, 'kind')).toEqual({ key: 'kind', dir: 'asc' });
    expect(nextClipSort({ key: 'star', dir: 'asc' }, 'created')).toEqual({
      key: 'created',
      dir: 'desc',
    });
  });
});

// In-memory localStorage so the preference can be exercised in Node.
class MemStorage {
  private store = new Map<string, string>();
  getItem(k: string): string | null {
    return this.store.has(k) ? (this.store.get(k) as string) : null;
  }
  setItem(k: string, v: string): void {
    this.store.set(k, String(v));
  }
}

describe('the saved clip sort', () => {
  beforeEach(() => vi.stubGlobal('localStorage', new MemStorage()));
  afterEach(() => vi.unstubAllGlobals());

  it('is the default when nothing is stored', () => {
    expect(loadClipSort()).toEqual(DEFAULT_CLIP_SORT);
  });

  it('comes back as it was saved', () => {
    saveClipSort({ key: 'star', dir: 'desc' });
    expect(loadClipSort()).toEqual({ key: 'star', dir: 'desc' });
  });

  it('is the default for an unknown column, a bad direction or corrupt JSON', () => {
    localStorage.setItem(CLIP_SORT_PREF_KEY, JSON.stringify({ key: 'bogus', dir: 'asc' }));
    expect(loadClipSort()).toEqual(DEFAULT_CLIP_SORT);
    localStorage.setItem(CLIP_SORT_PREF_KEY, JSON.stringify({ key: 'star', dir: 'sideways' }));
    expect(loadClipSort()).toEqual(DEFAULT_CLIP_SORT);
    localStorage.setItem(CLIP_SORT_PREF_KEY, '{ not json');
    expect(loadClipSort()).toEqual(DEFAULT_CLIP_SORT);
    localStorage.setItem(CLIP_SORT_PREF_KEY, 'null');
    expect(loadClipSort()).toEqual(DEFAULT_CLIP_SORT);
  });

  it('is the default, and saving does nothing, when the store is blocked', () => {
    vi.stubGlobal('localStorage', {
      getItem: () => {
        throw new Error('blocked');
      },
      setItem: () => {
        throw new Error('blocked');
      },
    });
    expect(() => saveClipSort({ key: 'star', dir: 'desc' })).not.toThrow();
    expect(loadClipSort()).toEqual(DEFAULT_CLIP_SORT);
  });
});
