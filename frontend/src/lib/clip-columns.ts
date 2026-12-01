// Pure, dependency-free logic behind the Clips tab's sortable columns: the column metadata (labels and
// sort accessors), the sort the tab starts with, what a header click does to it, and how it is kept
// between runs. The cells themselves (JSX) are in MatchTable.tsx's ClipRow, in this order.
//
// Deliberately free of React / JSX / CSS so it can be unit-tested in a plain Node environment (see
// clip-columns.test.ts). The clips table has a fixed set of columns, so unlike match-columns there is
// no picker and no per-column width here (the grid is in match-table.css).
import type { Clip } from '../api/client';
import { clipLabel } from './clip-format';
import { sortRows, type SortDir, type SortableColumn } from './row-sort';

export type ClipColumnKey = 'star' | 'clip' | 'length' | 'kind' | 'created';

export interface ClipSortState {
  readonly key: ClipColumnKey;
  readonly dir: SortDir;
}

export interface ClipColumnMeta extends SortableColumn<Clip> {
  readonly key: ClipColumnKey;
  // Uppercase header label, matching the table's display type.
  readonly headerLabel: string;
  // Tooltip for a header whose label is a symbol rather than a word.
  readonly headerHint?: string;
  // Sentence-case name, for the header's accessible name.
  readonly menuLabel: string;
  // Clicking a fresh column starts descending for numeric/date columns (longest/newest first),
  // ascending for text columns.
  readonly descFirst?: boolean;
}

// A clip's length in whole seconds, as its row shows it. Never negative, whatever the offsets say.
export function clipLengthS(clip: Clip): number {
  return Math.max(0, Math.round(clip.endOffsetS - clip.startOffsetS));
}

// The kind a clip's row shows: cut by the app on a trigger, or by hand in the player.
export function clipKindLabel(clip: Clip): string {
  return clip.kind === 'auto' ? 'Auto' : 'Manual';
}

// Clips tie on most columns (a star has two values, a kind two, and most labels are the same few
// words), so every column but CREATED lists its ties newest first.
const newestFirst = (clip: Clip): number => clip.createdAt;

export const CLIP_COLUMN_META: readonly ClipColumnMeta[] = [
  {
    key: 'star',
    headerLabel: '★',
    headerHint: 'Sort by star',
    menuLabel: 'Star',
    descFirst: true,
    sortValue: (c) => (c.starred ? 1 : 0),
    tieValue: newestFirst,
  },
  {
    key: 'clip',
    headerLabel: 'CLIP',
    menuLabel: 'Clip',
    sortValue: (c) => clipLabel(c).toLowerCase(),
    tieValue: newestFirst,
  },
  {
    key: 'length',
    headerLabel: 'LENGTH',
    menuLabel: 'Length',
    descFirst: true,
    sortValue: clipLengthS,
    tieValue: newestFirst,
  },
  {
    key: 'kind',
    headerLabel: 'KIND',
    menuLabel: 'Kind',
    sortValue: (c) => clipKindLabel(c).toLowerCase(),
    tieValue: newestFirst,
  },
  {
    key: 'created',
    headerLabel: 'CREATED',
    menuLabel: 'Created',
    descFirst: true,
    sortValue: (c) => c.createdAt,
  },
];

export const CLIP_COLUMN_META_BY_KEY = new Map<ClipColumnKey, ClipColumnMeta>(
  CLIP_COLUMN_META.map((c) => [c.key, c]),
);

// Newest first: the order the core lists clips in, and the one the tab had before it could be sorted.
export const DEFAULT_CLIP_SORT: ClipSortState = { key: 'created', dir: 'desc' };

// localStorage key for the Clips tab's sort, so it survives leaving the tab and restarting the app.
export const CLIP_SORT_PREF_KEY = 'dotarec.clipTable.sort';

// The saved sort, or the default when nothing usable is stored (missing, corrupt, or a column or
// direction this build doesn't know).
export function loadClipSort(): ClipSortState {
  try {
    const raw = localStorage.getItem(CLIP_SORT_PREF_KEY);
    if (raw !== null) {
      const parsed = JSON.parse(raw) as { key?: unknown; dir?: unknown } | null;
      if (
        parsed !== null &&
        typeof parsed === 'object' &&
        CLIP_COLUMN_META_BY_KEY.has(parsed.key as ClipColumnKey) &&
        (parsed.dir === 'asc' || parsed.dir === 'desc')
      ) {
        return { key: parsed.key as ClipColumnKey, dir: parsed.dir };
      }
    }
  } catch {
    /* unreadable/corrupt pref — fall back to the default */
  }
  return DEFAULT_CLIP_SORT;
}

// Best-effort: a blocked or full store just means the sort isn't remembered.
export function saveClipSort(sort: ClipSortState): void {
  try {
    localStorage.setItem(CLIP_SORT_PREF_KEY, JSON.stringify(sort));
  } catch {
    /* persistence is best-effort */
  }
}

// What clicking a header does: the sorted column reverses, another column starts in its own first
// direction.
export function nextClipSort(current: ClipSortState, key: ClipColumnKey): ClipSortState {
  if (current.key === key) return { key, dir: current.dir === 'asc' ? 'desc' : 'asc' };
  return { key, dir: CLIP_COLUMN_META_BY_KEY.get(key)?.descFirst ? 'desc' : 'asc' };
}

// Sort clips by the given sort. Does not mutate the input array.
export function sortClips(rows: readonly Clip[], sort: ClipSortState): Clip[] {
  const col = CLIP_COLUMN_META_BY_KEY.get(sort.key) ?? CLIP_COLUMN_META_BY_KEY.get('created')!;
  return sortRows(rows, col, sort.dir);
}
