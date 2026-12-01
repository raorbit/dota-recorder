// The row ordering the library's tables share: a column's value in the chosen direction, nothing-here
// values last, and ties settled the same way whichever direction is on. Pure and dependency-free, so
// the tables' column modules (match-columns, clip-columns) can be unit-tested in plain Node.

export type SortDir = 'asc' | 'desc';

// What a table needs from a column to sort its rows by it.
export interface SortableColumn<T> {
  // Sort key for this column; null/'' always sorts last regardless of direction.
  readonly sortValue: (row: T) => string | number | null;
  // Second sort key, for a column whose rows mostly tie (a star has only two values): the larger
  // one first in BOTH directions, ahead of the newest-id tiebreak.
  readonly tieValue?: (row: T) => number | null;
}

// One row's extracted sort keys: the column's value, its tie value (null when the column has none),
// and the row id.
export interface SortKeys {
  readonly value: string | number | null;
  readonly tie: number | null;
  readonly id: number;
}

export function sortKeysOf<T extends { readonly id: number }>(
  row: T,
  col: SortableColumn<T>,
): SortKeys {
  return { value: col.sortValue(row), tie: col.tieValue?.(row) ?? null, id: row.id };
}

// Core 3-way compare over already-extracted sort keys. Null/blank sorts last in BOTH directions;
// ties go to the larger tie value when the column has one, then to newest-id-first. Both tiebreaks
// are stable and independent of the direction.
export function compareKeys(a: SortKeys, b: SortKeys, dir: SortDir): number {
  const tiebreak = (): number =>
    a.tie !== null && b.tie !== null && a.tie !== b.tie ? b.tie - a.tie : b.id - a.id;
  const aEmpty = a.value === null || a.value === undefined || a.value === '';
  const bEmpty = b.value === null || b.value === undefined || b.value === '';
  if (aEmpty && bEmpty) return tiebreak();
  if (aEmpty) return 1;
  if (bEmpty) return -1;
  let cmp: number;
  if (typeof a.value === 'number' && typeof b.value === 'number') {
    cmp = a.value - b.value;
  } else {
    cmp = String(a.value).localeCompare(String(b.value));
  }
  if (cmp !== 0) return dir === 'asc' ? cmp : -cmp;
  return tiebreak();
}

// Sort rows by a column, deriving each row's sort keys exactly once (decorate-sort-undecorate)
// rather than recomputing them on every O(N log N) comparison. Does not mutate the input array.
export function sortRows<T extends { readonly id: number }>(
  rows: readonly T[],
  col: SortableColumn<T>,
  dir: SortDir,
): T[] {
  return rows
    .map((row) => ({ row, keys: sortKeysOf(row, col) }))
    .sort((x, y) => compareKeys(x.keys, y.keys, dir))
    .map((d) => d.row);
}
