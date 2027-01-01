import { useEffect, useMemo, useRef, useState } from 'react';
import { PopupMenu } from './PopupMenu';
import { useLibraryStore, type ResultFilter } from '../store/library';
import { bucketLabelOf, matchesBucket, BUCKET_LABELS } from '../store/buckets';
import { heroDisplayName, heroIconUrl, heroIconCdnUrl } from '../data/heroes';
import { GSI_LAUNCH_OPTION, clipThumbUrl, type MatchSummary, type Clip } from '../api/client';
import {
  EMDASH,
  formatDuration,
  formatPlayedAt,
  storageInfoOf,
  sortMatches,
  defaultVisibleKeysFor,
  loadVisibleByBucket,
  loadSortByBucket,
  COLUMN_META,
  COLUMN_META_BY_KEY,
  DEFAULT_SORT,
  COLS_PREF_KEY,
  SORT_PREF_KEY,
  type ColumnKey,
  type ColumnMeta,
  type SortState,
} from '../lib/match-columns';
import {
  clipKindLabel,
  clipLengthS,
  loadClipSort,
  nextClipSort,
  saveClipSort,
  sortClips,
  CLIP_COLUMN_META,
  type ClipColumnKey,
  type ClipSortState,
} from '../lib/clip-columns';
import { clipLabel } from '../lib/clip-format';
import type { SortDir } from '../lib/row-sort';
import { deleteMenuLabel, deleteBlockedLabel, clipDeleteMenuLabel } from '../lib/delete-labels';
import { canRetryEnrichment } from '../lib/enrich-retry';
import { deletableIds, deletingRows } from '../lib/library-delete';
import { keepMenuListed, menuTargetIds } from '../lib/row-menu';
import { keepListed, withoutSelected } from '../lib/row-selection';
import './match-table.css';

function matchesResultFilter(match: MatchSummary, filter: ResultFilter): boolean {
  if (filter === 'all') return true;
  if (filter === 'wins') return match.result === 'win';
  return match.result === 'loss';
}

function matchesSearch(match: MatchSummary, query: string): boolean {
  const q = query.trim().toLowerCase();
  if (q === '') return true;
  return (
    heroDisplayName(match.hero).toLowerCase().includes(q) ||
    bucketLabelOf(match).toLowerCase().includes(q) ||
    String(match.id).includes(q) ||
    (match.dotaMatchId !== null && String(match.dotaMatchId).includes(q))
  );
}

// Context threaded to each cell renderer: the star toggle (for the star cell's keep-from-deletion
// button) and the recordings being deleted (the hero cell tags them).
interface CellCtx {
  readonly onToggleStar: (id: number, starred: boolean) => void;
  readonly deleting: ReadonlySet<number>;
}

// The tag on a row being deleted: its delete request is in flight, or the core has queued the delete
// (it waits for the core's maintenance lock, which an archive pass can hold for minutes). Until the
// delete is done the row is still there.
const DELETING_LABEL = 'Deleting…';

// A rendered column = its pure metadata (from match-columns) plus the JSX cell renderer and the
// cell wrapper class. The renderers live here (not in match-columns) because they return JSX / use
// React components; match-columns stays React-free so its logic is unit-testable.
interface ColumnDef extends ColumnMeta {
  readonly cellClass?: string;
  readonly render: (m: MatchSummary, ctx: CellCtx) => React.ReactNode;
}

// Per-column cell renderer + wrapper class, keyed by column. Merged with the pure COLUMN_META
// (sort/layout metadata, from match-columns) below to form the full ColumnDef list the table
// renders. These live here, not in match-columns, because they return JSX / use React components.
const CELL: Record<
  ColumnKey,
  {
    readonly cellClass?: string;
    readonly render: (m: MatchSummary, ctx: CellCtx) => React.ReactNode;
  }
> = {
  star: {
    cellClass: 'mt-star-cell',
    render: (m, ctx) => (
      <button
        type="button"
        className="mt-star"
        data-on={m.starred ? 'true' : 'false'}
        aria-pressed={m.starred}
        aria-label={m.starred ? 'Unstar recording' : 'Star recording to keep it'}
        title={m.starred ? 'Starred — kept from auto-delete' : 'Star to keep from auto-delete'}
        onClick={(e) => {
          e.stopPropagation();
          ctx.onToggleStar(m.id, !m.starred);
        }}
      >
        {m.starred ? '★' : '☆'}
      </button>
    ),
  },
  hero: {
    cellClass: 'mt-hero',
    render: (m, ctx) => (
      <>
        <HeroIcon hero={m.hero} />
        <span className="mt-hero-name">{heroDisplayName(m.hero)}</span>
        {ctx.deleting.has(m.id) && <span className="mt-deleting">{DELETING_LABEL}</span>}
      </>
    ),
  },
  result: {
    render: (m) => {
      const hasResult = m.result === 'win' || m.result === 'loss';
      return (
        <span className="mt-result" data-result={hasResult ? m.result : 'none'}>
          {hasResult ? m.result.toUpperCase() : EMDASH}
        </span>
      );
    },
  },
  kda: {
    cellClass: 'mt-mono',
    render: (m) => {
      const hasKda = m.kills !== null && m.deaths !== null && m.assists !== null;
      return hasKda ? `${m.kills} / ${m.deaths} / ${m.assists}` : EMDASH;
    },
  },
  gpm: { cellClass: 'mt-mono', render: (m) => m.gpm ?? EMDASH },
  xpm: { cellClass: 'mt-mono', render: (m) => m.xpm ?? EMDASH },
  netWorth: {
    cellClass: 'mt-mono',
    render: (m) => (m.netWorth !== null ? m.netWorth.toLocaleString() : EMDASH),
  },
  lastHits: { cellClass: 'mt-mono', render: (m) => m.lastHits ?? EMDASH },
  duration: { cellClass: 'mt-mono', render: (m) => formatDuration(m.durationS) },
  mode: { cellClass: 'mt-mode', render: (m) => bucketLabelOf(m) },
  mmr: { cellClass: 'mt-mono', render: (m) => m.mmrDelta ?? EMDASH },
  storage: {
    cellClass: 'mt-storage',
    render: (m) => {
      const info = storageInfoOf(m);
      return (
        <span className={info.removed ? 'mt-muted' : undefined} title={info.title}>
          {info.label}
        </span>
      );
    },
  },
  date: { cellClass: 'mt-date', render: (m) => formatPlayedAt(m.playedAt) },
};

// The full column list the table renders: pure metadata + the matching cell renderer per key.
// (Per-key lookups use the imported COLUMN_META_BY_KEY — sort only needs ColumnMeta, not renderers.)
const ALL_COLUMNS: readonly ColumnDef[] = COLUMN_META.map((meta) => ({
  ...meta,
  ...CELL[meta.key],
}));

// Hero portrait with graceful fallback: prefers the locally-bundled icon, falls back to the Valve
// CDN (covers a hero released after the last build), and finally degrades to the plain chip
// placeholder when there's no hero or nothing loads (e.g. offline / unknown hero).
function HeroIcon({ hero }: { readonly hero: string | null }): React.JSX.Element {
  const sources = useMemo(
    () => [heroIconUrl(hero), heroIconCdnUrl(hero)].filter((u): u is string => u !== null),
    [hero],
  );
  const [srcIndex, setSrcIndex] = useState(0);
  // Reset to the preferred source when the hero changes (this instance can be reused for a
  // different row on re-sort/filter). Done as derived-state-during-render, not in a useEffect: an
  // effect resets AFTER the render commits, so the first post-change render would use the stale
  // index — briefly fetching the new hero's CDN URL (or flashing the chip) before snapping back to
  // the bundled icon.
  const [prevHero, setPrevHero] = useState(hero);
  if (hero !== prevHero) {
    setPrevHero(hero);
    setSrcIndex(0);
  }
  const src = sources[srcIndex];
  if (src === undefined) {
    return <span className="mt-hero-chip" aria-hidden="true" />;
  }
  return (
    <img
      className="mt-hero-icon"
      src={src}
      alt=""
      aria-hidden="true"
      loading="lazy"
      onError={() => setSrcIndex((i) => i + 1)}
    />
  );
}

// One sortable header cell, shared by the match table and the clips table: the label, and a caret
// when it is the sorted column.
interface SortHeaderProps {
  readonly col: {
    readonly key: string;
    readonly headerLabel: string;
    readonly headerHint?: string;
    readonly menuLabel: string;
  };
  // The direction, when this is the column the table is sorted by; null otherwise.
  readonly sortedDir: SortDir | null;
  readonly onSort: () => void;
}

function SortHeader({ col, sortedDir, onSort }: SortHeaderProps): React.JSX.Element {
  const active = sortedDir !== null;
  return (
    <button
      type="button"
      className="mt-th"
      data-col={col.key}
      data-active={active ? 'true' : 'false'}
      title={col.headerHint}
      // Fold the live sort state into the accessible name — the caret is aria-hidden and
      // there's no columnheader/aria-sort here (this is a CSS-grid pseudo-table), so the
      // name is the only place a screen reader learns the active column + direction.
      aria-label={
        active
          ? `${col.menuLabel}, sorted ${sortedDir === 'asc' ? 'ascending' : 'descending'}; activate to reverse`
          : `Sort by ${col.menuLabel}`
      }
      onClick={onSort}
    >
      <span className="mt-th-label">{col.headerLabel}</span>
      <span className="mt-sort-caret" aria-hidden="true">
        {active ? (sortedDir === 'asc' ? '▲' : '▼') : ''}
      </span>
    </button>
  );
}

function clipMatchesSearch(clip: Clip, query: string): boolean {
  const q = query.trim().toLowerCase();
  if (q === '') return true;
  return (
    clipLabel(clip).toLowerCase().includes(q) ||
    String(clip.id).includes(q) ||
    String(clip.parentMatchId).includes(q)
  );
}

// Thumbnail for a clip row: the generated frame grab, degrading to the plain chip
// placeholder when there's none yet (pending/failed) or the image can't load.
function ClipThumb({ clip }: { readonly clip: Clip }): React.JSX.Element {
  const [failed, setFailed] = useState(false);
  if (clip.thumbPath == null || clip.thumbPath.trim() === '' || failed) {
    return <span className="mt-hero-chip" aria-hidden="true" />;
  }
  return (
    <img
      className="mt-hero-icon"
      src={clipThumbUrl(clip.id)}
      alt=""
      aria-hidden="true"
      loading="lazy"
      onError={() => setFailed(true)}
    />
  );
}

interface ClipRowProps {
  readonly clip: Clip;
  readonly selected: boolean;
  // Its delete is in flight or queued in the core: dimmed and tagged until it is done.
  readonly deleting: boolean;
  readonly onSelect: (
    clip: Clip,
    opts?: { readonly shift?: boolean; readonly toggle?: boolean },
  ) => void;
  readonly onToggleStar: (id: number, starred: boolean) => void;
  readonly onOpenMenu: (clip: Clip, x: number, y: number) => void;
}

function ClipRow({
  clip,
  selected,
  deleting,
  onSelect,
  onToggleStar,
  onOpenMenu,
}: ClipRowProps): React.JSX.Element {
  return (
    <div
      className="mt-row mt-clip-row"
      data-selected={selected ? 'true' : 'false'}
      data-deleting={deleting ? 'true' : undefined}
      aria-busy={deleting || undefined}
      role="button"
      tabIndex={0}
      onClick={(e) => {
        onSelect(clip, { shift: e.shiftKey, toggle: e.ctrlKey || e.metaKey });
        // Mouse path only — drop focus so a following Space reads as the player's play/pause
        // hotkey. A focused row owns Space (its onKeyDown re-selects, a no-op for the clip that
        // just auto-played), which would leave Space dead right after opening a clip from the
        // Clips bucket. Keyboard selection (Enter/Space via onKeyDown) keeps focus.
        e.currentTarget.blur();
      }}
      onContextMenu={(e) => {
        e.preventDefault();
        onOpenMenu(clip, e.clientX, e.clientY);
      }}
      onKeyDown={(e) => {
        // Only the row's OWN Enter/Space selects — not a bubble from the nested star button.
        if (e.target !== e.currentTarget) return;
        if (e.key === 'Enter' || e.key === ' ') {
          e.preventDefault();
          onSelect(clip);
        } else if (e.key === 'ContextMenu' || (e.shiftKey && e.key === 'F10')) {
          // Keyboard equivalent of right-click: open the actions menu anchored to the row.
          e.preventDefault();
          const r = e.currentTarget.getBoundingClientRect();
          onOpenMenu(clip, r.left + 16, r.top + r.height - 6);
        }
      }}
    >
      {/* One cell per column of CLIP_COLUMN_META, in its order. */}
      <div className="mt-cell mt-star-cell">
        <button
          type="button"
          className="mt-star"
          data-on={clip.starred ? 'true' : 'false'}
          aria-pressed={clip.starred}
          aria-label={clip.starred ? 'Unstar clip' : 'Star clip to keep it'}
          title={clip.starred ? 'Starred — kept from auto-delete' : 'Star to keep from auto-delete'}
          onClick={(e) => {
            e.stopPropagation();
            onToggleStar(clip.id, !clip.starred);
          }}
        >
          {clip.starred ? '★' : '☆'}
        </button>
      </div>
      <div className="mt-cell mt-hero">
        <ClipThumb clip={clip} />
        <span className="mt-hero-name">{clipLabel(clip)}</span>
        {deleting && <span className="mt-deleting">{DELETING_LABEL}</span>}
      </div>
      <div className="mt-cell mt-mono">{clipLengthS(clip)}s</div>
      <div className="mt-cell mt-mode">{clipKindLabel(clip)}</div>
      <div className="mt-cell mt-date">{formatPlayedAt(clip.createdAt)}</div>
    </div>
  );
}

// The Clips bucket view: a flat list of every saved clip (from the clips table, not
// the matches list), newest first until a header is clicked to sort it (clip-columns).
// Clicking a clip opens its parent match in the player and
// auto-plays that clip (selectClip). Right-clicking a row opens an actions menu —
// the ONLY place a clip can be deleted from this view (two-step armed confirm).
// Mirrors the match table's load/empty states.
function ClipTable(): React.JSX.Element {
  const clips = useLibraryStore((s) => s.clips);
  const search = useLibraryStore((s) => s.search);
  const loadState = useLibraryStore((s) => s.loadState);
  const selectedClipId = useLibraryStore((s) => s.selectedClipId);
  const selectClip = useLibraryStore((s) => s.selectClip);
  const toggleClipStar = useLibraryStore((s) => s.toggleClipStar);
  const deleteClip = useLibraryStore((s) => s.deleteClip);
  const deleteClips = useLibraryStore((s) => s.deleteClips);
  const deletingClipIds = useLibraryStore((s) => s.deletingClipIds);
  const queuedClipIds = useLibraryStore((s) => s.queuedClipIds);
  const deleting = useMemo(
    () => deletingRows(deletingClipIds, queuedClipIds),
    [deletingClipIds, queuedClipIds],
  );

  // Multi-selection for bulk row actions, mirroring the match table: shift-click = range from the
  // anchor, Ctrl/Cmd-click = toggle one. LOCAL to this table (the player only cares about the single
  // selectedClipId); leaving the Clips bucket unmounts this component, which clears it. A plain click
  // resets to the clicked row AND opens it in the player; shift/Ctrl build the set without opening.
  const [selectedIds, setSelectedIds] = useState<ReadonlySet<number>>(() => new Set<number>());
  const anchorRef = useRef<number | null>(null);

  // The row context menu (null = closed) + its two-step delete arm.
  const [rowMenu, setRowMenu] = useState<{ clip: Clip; x: number; y: number } | null>(null);
  const [menuDeleteArmed, setMenuDeleteArmed] = useState(false);

  const openRowMenu = (clip: Clip, x: number, y: number): void => {
    setMenuDeleteArmed(false);
    // Same rule as the match table: right-clicking outside the multi-selection collapses it to the
    // clicked row; right-clicking inside it keeps the set so the menu acts on all of it.
    setSelectedIds((prev) => (prev.has(clip.id) ? prev : new Set([clip.id])));
    setRowMenu({ clip, x, y });
  };

  const closeRowMenu = (): void => {
    setRowMenu(null);
    setMenuDeleteArmed(false);
  };

  // The tab's sort: click a header to sort by it, again to reverse. Kept between visits to the tab
  // (which unmount this component) and between runs.
  const [sort, setSort] = useState<ClipSortState>(loadClipSort);
  const onSortBy = (key: ClipColumnKey): void => {
    const next = nextClipSort(sort, key);
    setSort(next);
    saveClipSort(next);
  };

  const visible = useMemo(
    () =>
      sortClips(
        clips.filter((c) => clipMatchesSearch(c, search)),
        sort,
      ),
    [clips, search, sort],
  );
  // The clips still listed, for the row menu and the selection.
  const listedClipIds = useMemo(() => new Set(clips.map((c) => c.id)), [clips]);
  // A clip that left the list (deleted here, from the player's strip, or by a sweep) leaves the
  // selection too, and a menu open on it closes, before a clip cut next can take its id (see
  // keepListed and keepMenuListed). The menu's delete arm is reset when a menu next opens.
  useEffect(() => {
    const isListed = (id: number): boolean => listedClipIds.has(id);
    setSelectedIds((prev) => keepListed(prev, isListed));
    setRowMenu((prev) => keepMenuListed(prev, (m) => m.clip.id, isListed));
  }, [listedClipIds]);

  // Row selection, mirroring the match table's onRowSelect: shift = range from the anchor over the
  // CURRENT visible order; Ctrl/Cmd = toggle one; plain = single-select AND open in the player.
  const onRowSelect = (clip: Clip, opts?: { shift?: boolean; toggle?: boolean }): void => {
    if (opts?.shift && anchorRef.current !== null) {
      const ids = visible.map((c) => c.id);
      const a = ids.indexOf(anchorRef.current);
      const b = ids.indexOf(clip.id);
      if (a === -1 || b === -1) {
        setSelectedIds(new Set([clip.id]));
        anchorRef.current = clip.id;
      } else {
        const [lo, hi] = a <= b ? [a, b] : [b, a];
        setSelectedIds(new Set(ids.slice(lo, hi + 1))); // anchor stays so the range keeps its origin
      }
      return;
    }
    if (opts?.toggle) {
      setSelectedIds((prev) => {
        const next = new Set(prev);
        if (next.has(clip.id)) next.delete(clip.id);
        else next.add(clip.id);
        return next;
      });
      anchorRef.current = clip.id;
      return;
    }
    setSelectedIds(new Set([clip.id]));
    anchorRef.current = clip.id;
    selectClip(clip);
  };

  // Highlight rows in the multi-selection; with none active, fall back to the player's single
  // selectedClipId so the playing clip stays highlighted exactly as before.
  const isRowSelected = (id: number): boolean =>
    selectedIds.size > 0 ? selectedIds.has(id) : id === selectedClipId;

  // Reveal is only available inside Electron and only when the clip has a rendered file. The main
  // process re-verifies the path + existence before revealing (see the shell:revealPath handler).
  const canReveal = (clip: Clip): boolean =>
    typeof window.dotarec?.revealPath === 'function' &&
    clip.videoPath !== null &&
    clip.videoPath.trim() !== '';

  return (
    <div className="mt-root">
      <div className="mt-header mt-clip-header">
        {CLIP_COLUMN_META.map((col) => (
          <SortHeader
            key={col.key}
            col={col}
            sortedDir={sort.key === col.key ? sort.dir : null}
            onSort={() => onSortBy(col.key)}
          />
        ))}
      </div>

      <div className="mt-body">
        {loadState === 'loading' && <div className="mt-state">Loading clips…</div>}

        {loadState === 'error' && (
          <div className="mt-state mt-state-error">
            Could not reach the recorder core. Is it running?
          </div>
        )}

        {loadState === 'ready' && visible.length === 0 && (
          <div className="mt-empty">
            <div className="mt-empty-title">No clips here yet</div>
            <div className="mt-empty-sub">
              {search.trim() !== ''
                ? 'No clips fit the current search.'
                : 'Clip a moment from a recording (the scissors control in the player) and it shows up here.'}
            </div>
          </div>
        )}

        {loadState === 'ready' &&
          visible.map((c) => (
            <ClipRow
              key={c.id}
              clip={c}
              selected={isRowSelected(c.id)}
              deleting={deleting.has(c.id)}
              onSelect={onRowSelect}
              onToggleStar={(id, starred) => void toggleClipStar(id, starred)}
              onOpenMenu={openRowMenu}
            />
          ))}
      </div>

      {rowMenu &&
        (() => {
          // The menu acts on the whole multi-selection when the right-clicked row is part of it;
          // otherwise just that row (openRowMenu already collapsed the selection to it). Either way,
          // only on clips still listed (see menuTargetIds). None once the clicked clip has left the
          // list: the menu then shows nothing until the effect above closes it.
          const ids = menuTargetIds(selectedIds, rowMenu.clip.id, (id) => listedClipIds.has(id));
          if (ids.length === 0) return null;
          const count = ids.length;
          const idSet = new Set(ids);
          const targets = clips.filter((c) => idSet.has(c.id));
          const revealable = targets.filter((c) => canReveal(c));
          // A clip already being deleted gets no second delete (the core would only answer that it has
          // it already), so the item deletes the rest, or just says so when there is no rest.
          const deletable = deletableIds(ids, deleting);
          const deleteLabel = clipDeleteMenuLabel(deletable.length);
          // Mirror the match table's bulk menu: offer Star only when something is unstarred, Unstar
          // only when something is starred (mixed selections get both).
          const anyStarred = targets.some((c) => c.starred);
          const anyUnstarred = targets.some((c) => !c.starred);
          const bulkStar = (starred: boolean): void => {
            targets.forEach((c) => void toggleClipStar(c.id, starred));
            closeRowMenu();
          };
          const revealAll = (): void => {
            // Best-effort: a failed reveal (file vanished between render and click) is a no-op,
            // never an unhandled rejection.
            revealable.forEach(
              (c) => void window.dotarec?.revealPath(c.videoPath as string).catch(() => {}),
            );
            closeRowMenu();
          };
          const deleteItem =
            deletable.length === 0 ? (
              <div
                className="ctx-item"
                role="menuitem"
                aria-disabled="true"
                data-disabled="true"
                tabIndex={-1}
              >
                {DELETING_LABEL}
              </div>
            ) : (
              <button
                type="button"
                className="ctx-item ctx-item-danger"
                role="menuitem"
                onClick={() => {
                  if (!menuDeleteArmed) {
                    setMenuDeleteArmed(true);
                    return;
                  }
                  // Neither rejects: a failure shows in the delete-failure banner and reloads the
                  // list.
                  if (count === 1) {
                    void deleteClip(rowMenu.clip.id);
                    setSelectedIds((prev) => withoutSelected(prev, rowMenu.clip.id));
                  } else {
                    void deleteClips(deletable);
                    setSelectedIds(new Set<number>());
                  }
                  closeRowMenu();
                }}
              >
                {menuDeleteArmed ? deleteLabel.armedLabel : deleteLabel.label}
              </button>
            );
          return (
            <PopupMenu
              x={rowMenu.x}
              y={rowMenu.y}
              onClose={closeRowMenu}
              ariaLabel={
                count > 1
                  ? `Actions for ${count} clips`
                  : `Actions for clip ${clipLabel(rowMenu.clip)}`
              }
            >
              {count === 1 ? (
                <>
                  <button
                    type="button"
                    className="ctx-item"
                    role="menuitem"
                    onClick={() => {
                      selectClip(rowMenu.clip);
                      closeRowMenu();
                    }}
                  >
                    Open in player
                  </button>
                  <button
                    type="button"
                    className="ctx-item"
                    role="menuitem"
                    onClick={() => {
                      void toggleClipStar(rowMenu.clip.id, !rowMenu.clip.starred);
                      closeRowMenu();
                    }}
                  >
                    {rowMenu.clip.starred ? 'Unstar' : 'Star (keep from auto-delete)'}
                  </button>
                  {canReveal(rowMenu.clip) && (
                    <button type="button" className="ctx-item" role="menuitem" onClick={revealAll}>
                      Reveal in folder
                    </button>
                  )}
                  <div className="ctx-sep" role="separator" />
                  {deleteItem}
                </>
              ) : (
                <>
                  <div className="ctx-menu-head" aria-hidden="true">
                    {count} SELECTED
                  </div>
                  {anyUnstarred && (
                    <button
                      type="button"
                      className="ctx-item"
                      role="menuitem"
                      onClick={() => bulkStar(true)}
                    >
                      Star {count} (keep from auto-delete)
                    </button>
                  )}
                  {anyStarred && (
                    <button
                      type="button"
                      className="ctx-item"
                      role="menuitem"
                      onClick={() => bulkStar(false)}
                    >
                      Unstar {count}
                    </button>
                  )}
                  {revealable.length > 0 && (
                    <button type="button" className="ctx-item" role="menuitem" onClick={revealAll}>
                      Reveal {revealable.length} in folder
                    </button>
                  )}
                  <div className="ctx-sep" role="separator" />
                  {deleteItem}
                </>
              )}
            </PopupMenu>
          );
        })()}
    </div>
  );
}

interface MatchRowProps {
  readonly match: MatchSummary;
  readonly columns: readonly ColumnDef[];
  readonly gridTemplate: string;
  readonly selected: boolean;
  readonly ctx: CellCtx;
  readonly onSelect: (
    id: number,
    opts?: { readonly shift?: boolean; readonly toggle?: boolean },
  ) => void;
  readonly onOpenMenu: (match: MatchSummary, x: number, y: number) => void;
}

function MatchRow({
  match,
  columns,
  gridTemplate,
  selected,
  ctx,
  onSelect,
  onOpenMenu,
}: MatchRowProps): React.JSX.Element {
  // The row is a clickable div (not a <button>) so it can hold the real star <button>
  // without nesting interactive elements; Enter/Space still selects for keyboard users.
  const deleting = ctx.deleting.has(match.id);
  return (
    <div
      className="mt-row"
      style={{ gridTemplateColumns: gridTemplate }}
      data-selected={selected ? 'true' : 'false'}
      data-deleting={deleting ? 'true' : undefined}
      aria-busy={deleting || undefined}
      role="button"
      tabIndex={0}
      onClick={(e) => {
        onSelect(match.id, { shift: e.shiftKey, toggle: e.ctrlKey || e.metaKey });
        // Same as ClipRow: mouse clicks drop focus so Space stays the player's play/pause hotkey
        // instead of being swallowed by this row's own Space-select. Keyboard use keeps focus.
        e.currentTarget.blur();
      }}
      onContextMenu={(e) => {
        e.preventDefault();
        onOpenMenu(match, e.clientX, e.clientY);
      }}
      onKeyDown={(e) => {
        // Only the row's OWN keys act. Without this guard, activating the nested star button
        // by keyboard bubbles here too — toggling the star AND selecting the row in one press.
        if (e.target !== e.currentTarget) return;
        if (e.key === 'Enter' || e.key === ' ') {
          e.preventDefault();
          onSelect(match.id);
        } else if (e.key === 'ContextMenu' || (e.shiftKey && e.key === 'F10')) {
          // Keyboard equivalent of right-click: open the actions menu anchored to the row.
          e.preventDefault();
          const r = e.currentTarget.getBoundingClientRect();
          onOpenMenu(match, r.left + 16, r.top + r.height - 6);
        }
      }}
    >
      {columns.map((col) => (
        <div key={col.key} className={col.cellClass ? `mt-cell ${col.cellClass}` : 'mt-cell'}>
          {col.render(match, ctx)}
        </div>
      ))}
    </div>
  );
}

// What an empty library says until Dota has sent its first frame: the two steps that are left, since
// without them nothing will ever appear here.
function SetupSteps({ onOpenSetup }: { readonly onOpenSetup: () => void }): React.JSX.Element {
  return (
    <div className="mt-empty">
      <div className="mt-empty-title">Two steps before your first recording</div>
      <ol className="mt-setup-steps">
        <li>
          Open Game State Integration and click <strong>Set up automatically</strong>.
        </li>
        <li>
          Add <code className="mt-setup-code">{GSI_LAUNCH_OPTION}</code> to Dota 2's Steam launch
          options, then restart Dota.
        </li>
      </ol>
      <button type="button" className="mt-setup-btn" onClick={onOpenSetup}>
        Open Game State Integration
      </button>
      <div className="mt-empty-sub">
        After that, every match you play is recorded automatically.
      </div>
    </div>
  );
}

interface MatchTableProps {
  readonly onOpenSetup: () => void;
}

// The match table: a configurable, sortable set of columns over a sticky header + rows,
// with loading / empty / error states. Filtering (bucket, win/loss, search) happens here
// against the store's match list; clicking a header sorts (the ★ header puts the starred
// recordings first); a "Columns" button toggles
// which columns show (incl. storage location); right-clicking a row opens an actions menu.
// Selecting a row sets selectedMatchId (the player reads it). The "Clips" bucket lists
// clips from their own table instead (see ClipTable).
export function MatchTable({ onOpenSetup }: MatchTableProps): React.JSX.Element {
  const matches = useLibraryStore((s) => s.matches);
  const clips = useLibraryStore((s) => s.clips);
  const bucket = useLibraryStore((s) => s.bucket);
  const resultFilter = useLibraryStore((s) => s.resultFilter);
  const search = useLibraryStore((s) => s.search);
  const loadState = useLibraryStore((s) => s.loadState);
  // Before the first status it isn't known whether Dota was ever heard from, so nothing is claimed.
  const neverHeard = useLibraryStore((s) => s.status?.snapshot.gsi.everReceived === false);
  const needsSetup = neverHeard && matches.length === 0 && clips.length === 0;
  const selectedMatchId = useLibraryStore((s) => s.selectedMatchId);
  const selectMatch = useLibraryStore((s) => s.selectMatch);
  const toggleStar = useLibraryStore((s) => s.toggleStar);
  const retryEnrichment = useLibraryStore((s) => s.retryEnrichment);
  const deleteMatch = useLibraryStore((s) => s.deleteMatch);
  const deleteMatches = useLibraryStore((s) => s.deleteMatches);
  const deletingMatchIds = useLibraryStore((s) => s.deletingMatchIds);
  const queuedMatchIds = useLibraryStore((s) => s.queuedMatchIds);
  const deleting = useMemo(
    () => deletingRows(deletingMatchIds, queuedMatchIds),
    [deletingMatchIds, queuedMatchIds],
  );

  // Multi-selection for bulk row actions: shift-click = range from the anchor, Ctrl/Cmd-click =
  // toggle one. LOCAL to the table (the player only cares about the single selectedMatchId). A plain
  // click resets this to the clicked row AND opens it in the player; shift/Ctrl build the set without
  // opening. The right-click menu then acts on the whole set.
  const [selectedIds, setSelectedIds] = useState<ReadonlySet<number>>(() => new Set<number>());
  const anchorRef = useRef<number | null>(null);

  // View preferences (persisted), kept PER TAB/bucket so each tab has its own columns + sort.
  const [visibleByBucket, setVisibleByBucket] =
    useState<Record<string, ColumnKey[]>>(loadVisibleByBucket);
  const [sortByBucket, setSortByBucket] = useState<Record<string, SortState>>(loadSortByBucket);
  // The current tab's effective columns + sort: its saved entry, else that tab's defaults.
  const visibleKeys = useMemo(
    () => visibleByBucket[bucket] ?? defaultVisibleKeysFor(bucket),
    [visibleByBucket, bucket],
  );
  const sort = useMemo(() => sortByBucket[bucket] ?? DEFAULT_SORT, [sortByBucket, bucket]);

  // The column-picker dropdown anchor (null = closed) and the row context menu state.
  const [colsMenuAt, setColsMenuAt] = useState<{ x: number; y: number } | null>(null);
  const [rowMenu, setRowMenu] = useState<{ match: MatchSummary; x: number; y: number } | null>(
    null,
  );
  // Two-step delete inside the row menu: the first "Delete" click arms the confirm so a
  // permanent delete can't fire on a single accidental click.
  const [menuDeleteArmed, setMenuDeleteArmed] = useState(false);

  // Skip the persistence writes on the initial mount (they'd just rewrite the values we just
  // loaded); persist only after a real user edit. hydratedRef is flipped true by the effect below,
  // which runs AFTER these two on mount (effects fire in declaration order).
  const hydratedRef = useRef(false);

  useEffect(() => {
    if (!hydratedRef.current) return;
    try {
      localStorage.setItem(COLS_PREF_KEY, JSON.stringify(visibleByBucket));
    } catch {
      /* persistence is best-effort */
    }
  }, [visibleByBucket]);

  useEffect(() => {
    if (!hydratedRef.current) return;
    try {
      localStorage.setItem(SORT_PREF_KEY, JSON.stringify(sortByBucket));
    } catch {
      /* persistence is best-effort */
    }
  }, [sortByBucket]);

  useEffect(() => {
    hydratedRef.current = true;
  }, []);

  // Switching tabs clears the multi-selection so a bulk action can't reach rows from another bucket.
  useEffect(() => {
    setSelectedIds(new Set<number>());
    anchorRef.current = null;
  }, [bucket]);

  const visibleSet = useMemo(() => new Set(visibleKeys), [visibleKeys]);
  // Render columns in the canonical ALL_COLUMNS order (stable regardless of toggle order);
  // HERO is always present.
  const columns = useMemo(
    () => ALL_COLUMNS.filter((c) => c.fixed === true || visibleSet.has(c.key)),
    [visibleSet],
  );
  const gridTemplate = useMemo(() => columns.map((c) => c.width).join(' '), [columns]);

  const visible = useMemo(() => {
    const filtered = matches.filter(
      (m) =>
        matchesBucket(m, bucket) &&
        matchesResultFilter(m, resultFilter) &&
        matchesSearch(m, search),
    );
    const col = COLUMN_META_BY_KEY.get(sort.key) ?? COLUMN_META_BY_KEY.get('date')!;
    return sortMatches(filtered, col, sort.dir);
  }, [matches, bucket, resultFilter, search, sort]);

  const cellCtx = useMemo<CellCtx>(
    () => ({
      onToggleStar: (id, starred) => void toggleStar(id, starred),
      deleting,
    }),
    [toggleStar, deleting],
  );

  // Look up a match by id for the bulk menu actions (reveal / copy id over the whole selection).
  const matchById = useMemo(() => new Map(matches.map((m) => [m.id, m])), [matches]);
  // A recording that left the list (deleted here, or by a sweep) leaves the selection too, and a menu
  // open on it closes, before a match recorded next can take its id (see keepListed and
  // keepMenuListed). The menu's delete arm is reset when a menu next opens.
  useEffect(() => {
    const isListed = (id: number): boolean => matchById.has(id);
    setSelectedIds((prev) => keepListed(prev, isListed));
    setRowMenu((prev) => keepMenuListed(prev, (m) => m.match.id, isListed));
  }, [matchById]);

  // Clips live in their own table, not the matches list — render the dedicated
  // clip view for that bucket. (Hooks above still run; the branch is on render only.)
  if (bucket === 'clips') return <ClipTable />;

  // Row selection. shift = range from the anchor over the CURRENT visible order; Ctrl/Cmd = toggle
  // one; plain = single-select AND open in the player (the existing behaviour). Only a plain click
  // touches the player; shift/Ctrl just build the set for the right-click bulk menu.
  const onRowSelect = (id: number, opts?: { shift?: boolean; toggle?: boolean }): void => {
    if (opts?.shift && anchorRef.current !== null) {
      const ids = visible.map((m) => m.id);
      const a = ids.indexOf(anchorRef.current);
      const b = ids.indexOf(id);
      if (a === -1 || b === -1) {
        setSelectedIds(new Set([id]));
        anchorRef.current = id;
      } else {
        const [lo, hi] = a <= b ? [a, b] : [b, a];
        setSelectedIds(new Set(ids.slice(lo, hi + 1))); // anchor stays so the range keeps its origin
      }
      return;
    }
    if (opts?.toggle) {
      setSelectedIds((prev) => {
        const next = new Set(prev);
        if (next.has(id)) next.delete(id);
        else next.add(id);
        return next;
      });
      anchorRef.current = id;
      return;
    }
    setSelectedIds(new Set([id]));
    anchorRef.current = id;
    selectMatch(id);
  };

  // Highlight rows in the multi-selection; with none active, fall back to the player's single
  // selectedMatchId so the open match stays highlighted exactly as before.
  const isRowSelected = (id: number): boolean =>
    selectedIds.size > 0 ? selectedIds.has(id) : id === selectedMatchId;

  // Sort/columns edits apply to the CURRENT tab only (keyed by bucket), materializing that tab's
  // defaults first so a never-customized tab edits from its real starting point.
  const onSortBy = (key: ColumnKey): void => {
    setSortByBucket((prev) => {
      const current = prev[bucket] ?? DEFAULT_SORT;
      const next: SortState =
        current.key === key
          ? { key, dir: current.dir === 'asc' ? 'desc' : 'asc' }
          : { key, dir: COLUMN_META_BY_KEY.get(key)?.descFirst ? 'desc' : 'asc' };
      return { ...prev, [bucket]: next };
    });
  };

  const toggleColumn = (key: ColumnKey): void => {
    const removing = visibleKeys.includes(key);
    setVisibleByBucket((prev) => {
      const current = prev[bucket] ?? defaultVisibleKeysFor(bucket);
      const next = current.includes(key) ? current.filter((k) => k !== key) : [...current, key];
      return { ...prev, [bucket]: next };
    });
    // Hiding the column this tab is sorted by would leave the list ordered by an invisible column
    // with no header/caret to change it — fall back to the default sort in that case.
    if (removing && sort.key === key) {
      setSortByBucket((prev) => ({ ...prev, [bucket]: DEFAULT_SORT }));
    }
  };

  const openColumnsMenu = (e: React.MouseEvent<HTMLButtonElement>): void => {
    const rect = e.currentTarget.getBoundingClientRect();
    setColsMenuAt({ x: rect.left, y: rect.bottom + 4 });
  };

  const openRowMenu = (match: MatchSummary, x: number, y: number): void => {
    setMenuDeleteArmed(false);
    // Right-clicking a row OUTSIDE the current multi-selection collapses the selection to just that
    // row, so the menu acts on what was clicked. Right-clicking a row that IS in the selection keeps
    // it, so the menu acts on the whole set.
    setSelectedIds((prev) => (prev.has(match.id) ? prev : new Set([match.id])));
    setRowMenu({ match, x, y });
  };

  const closeRowMenu = (): void => {
    setRowMenu(null);
    setMenuDeleteArmed(false);
  };

  // Reveal is only available inside Electron (the preload exposes it) and only when the row still
  // carries a videoPath. The main process additionally verifies the file exists on disk before
  // revealing (see the shell:revealPath handler), so a row whose file was swept is a harmless no-op.
  const canReveal = (match: MatchSummary): boolean =>
    typeof window.dotarec?.revealPath === 'function' &&
    match.videoPath !== null &&
    match.videoPath.trim() !== '';

  const copyMatchId = (match: MatchSummary): void => {
    const id = String(match.dotaMatchId ?? match.id);
    // writeText can reject async (denied permission / document not focused); swallow it so a
    // failed copy is a silent no-op, not an unhandled rejection. The optional chain also
    // short-circuits the .catch when clipboard is absent (non-secure context).
    void navigator.clipboard?.writeText(id).catch(() => {});
  };

  return (
    <div className="mt-root">
      <div className="mt-toolbar">
        <button
          type="button"
          className="mt-cols-btn"
          // The popup is a role="group" of checkboxes, not a menu/listbox/dialog — none of the
          // aria-haspopup token values fit (and "true" is spec-equivalent to "menu"), so we omit
          // it rather than mis-announce the popup type. aria-expanded still conveys open/closed.
          aria-expanded={colsMenuAt !== null}
          onClick={openColumnsMenu}
        >
          <span aria-hidden="true">⚙</span> Columns
        </button>
      </div>

      <div className="mt-header" style={{ gridTemplateColumns: gridTemplate }}>
        {columns.map((col) => (
          <SortHeader
            key={col.key}
            col={col}
            sortedDir={sort.key === col.key ? sort.dir : null}
            onSort={() => onSortBy(col.key)}
          />
        ))}
      </div>

      <div className="mt-body">
        {loadState === 'loading' && <div className="mt-state">Loading recordings…</div>}

        {loadState === 'error' && (
          <div className="mt-state mt-state-error">
            Could not reach the recorder core. Is it running?
          </div>
        )}

        {loadState === 'ready' && needsSetup && <SetupSteps onOpenSetup={onOpenSetup} />}

        {loadState === 'ready' && visible.length === 0 && !needsSetup && (
          <div className="mt-empty">
            <div className="mt-empty-title">No recordings here yet</div>
            <div className="mt-empty-sub">
              {search.trim() !== '' || resultFilter !== 'all'
                ? 'No matches fit the current filters.'
                : 'Recordings appear automatically once you play a Dota 2 match with GSI and OBS connected.'}
            </div>
          </div>
        )}

        {loadState === 'ready' &&
          visible.map((m) => (
            <MatchRow
              key={m.id}
              match={m}
              columns={columns}
              gridTemplate={gridTemplate}
              selected={isRowSelected(m.id)}
              ctx={cellCtx}
              onSelect={onRowSelect}
              onOpenMenu={openRowMenu}
            />
          ))}
      </div>

      {colsMenuAt && (
        <PopupMenu
          x={colsMenuAt.x}
          y={colsMenuAt.y}
          onClose={() => setColsMenuAt(null)}
          ariaLabel={`Choose columns for ${BUCKET_LABELS[bucket]}`}
          role="group"
        >
          <div className="ctx-menu-head" aria-hidden="true">
            COLUMNS · {BUCKET_LABELS[bucket]}
          </div>
          {ALL_COLUMNS.filter((c) => c.fixed !== true).map((c) => (
            <label key={c.key} className="ctx-check">
              <input
                type="checkbox"
                checked={visibleSet.has(c.key)}
                onChange={() => toggleColumn(c.key)}
              />
              <span>{c.menuLabel}</span>
            </label>
          ))}
        </PopupMenu>
      )}

      {rowMenu &&
        (() => {
          // The menu acts on the whole multi-selection when the right-clicked row is part of it;
          // otherwise just that row (openRowMenu already collapsed the selection to it). Either way,
          // only on recordings still listed (see menuTargetIds). None once the clicked recording has
          // left the list: the menu then shows nothing until the effect above closes it. `count`
          // drives the labels and which item set renders.
          const ids = menuTargetIds(selectedIds, rowMenu.match.id, (id) => matchById.has(id));
          if (ids.length === 0) return null;
          const count = ids.length;
          const targets = ids
            .map((id) => matchById.get(id))
            .filter((m): m is MatchSummary => m != null);
          const revealable = targets.filter((m) => canReveal(m));
          // A recording already being deleted gets no second delete (the core would only answer that it
          // has it already), so the delete item acts on the rest, or just says so when there is none.
          const deletable = deletableIds(ids, deleting);
          // A recording delete never touches clips (they're deleted separately, from their own
          // right-click menus) — but when the targets carry clips, say so: the row will visibly
          // survive as a videoless stub, and the label explains why.
          const deletableSet = new Set(deletable);
          const clipCount = clips.filter((c) => deletableSet.has(c.parentMatchId)).length;
          const deleteLabel = deleteMenuLabel(deletable.length, clipCount);
          // A row that is ALREADY videoless and still has clips has nothing left to delete — the
          // server would 204 and change nothing, so an armed confirm there would be a silent no-op.
          // When EVERY target left to delete is such a stub, swap the delete for a hint at the
          // unblocking action.
          const hasClips = (id: number): boolean => clips.some((c) => c.parentMatchId === id);
          const isBlockedStub = (m: MatchSummary): boolean =>
            (m.videoPath === null || m.videoPath.trim() === '') && hasClips(m.id);
          const deletableTargets = targets.filter((m) => deletableSet.has(m.id));
          const allBlocked = deletableTargets.length > 0 && deletableTargets.every(isBlockedStub);
          const deleteItem =
            deletable.length === 0 ? (
              <div
                className="ctx-item"
                role="menuitem"
                aria-disabled="true"
                data-disabled="true"
                tabIndex={-1}
              >
                {DELETING_LABEL}
              </div>
            ) : allBlocked ? (
              <div
                className="ctx-item"
                role="menuitem"
                aria-disabled="true"
                data-disabled="true"
                tabIndex={-1}
                title="This entry only remains because its clips need it — delete the clips and it can be removed."
              >
                {deleteBlockedLabel(deletable.length, clipCount)}
              </div>
            ) : (
              <button
                type="button"
                className="ctx-item ctx-item-danger"
                role="menuitem"
                onClick={() => {
                  if (!menuDeleteArmed) {
                    setMenuDeleteArmed(true);
                    return;
                  }
                  // Neither rejects: a failure shows in the delete-failure banner and reloads the
                  // list.
                  if (count === 1) {
                    void deleteMatch(rowMenu.match.id);
                    setSelectedIds((prev) => withoutSelected(prev, rowMenu.match.id));
                  } else {
                    void deleteMatches(deletable);
                    setSelectedIds(new Set<number>());
                  }
                  closeRowMenu();
                }}
              >
                {menuDeleteArmed ? deleteLabel.armedLabel : deleteLabel.label}
              </button>
            );
          // Mirror the single-row menu: offer Star only when something is unstarred, Unstar only when
          // something is starred (none starred -> Star only; all starred -> Unstar only; mixed -> both).
          const anyStarred = targets.some((m) => m.starred);
          const anyUnstarred = targets.some((m) => !m.starred);
          const bulkStar = (starred: boolean): void => {
            targets.forEach((m) => void toggleStar(m.id, starred));
            closeRowMenu();
          };
          return (
            <PopupMenu
              x={rowMenu.x}
              y={rowMenu.y}
              onClose={closeRowMenu}
              ariaLabel={count > 1 ? `Actions for ${count} recordings` : 'Recording actions'}
            >
              {count === 1 ? (
                <>
                  <button
                    type="button"
                    className="ctx-item"
                    role="menuitem"
                    onClick={() => {
                      selectMatch(rowMenu.match.id);
                      closeRowMenu();
                    }}
                  >
                    Open in player
                  </button>
                  <button
                    type="button"
                    className="ctx-item"
                    role="menuitem"
                    onClick={() => {
                      void toggleStar(rowMenu.match.id, !rowMenu.match.starred);
                      closeRowMenu();
                    }}
                  >
                    {rowMenu.match.starred ? 'Unstar' : 'Star (keep from auto-delete)'}
                  </button>
                  {canReveal(rowMenu.match) && (
                    <button
                      type="button"
                      className="ctx-item"
                      role="menuitem"
                      onClick={() => {
                        // Best-effort: a failed reveal (file vanished between render and click) is a
                        // no-op, never an unhandled rejection.
                        void window.dotarec
                          ?.revealPath(rowMenu.match.videoPath as string)
                          .catch(() => {});
                        closeRowMenu();
                      }}
                    >
                      Reveal in folder
                    </button>
                  )}
                  <button
                    type="button"
                    className="ctx-item"
                    role="menuitem"
                    onClick={() => {
                      copyMatchId(rowMenu.match);
                      closeRowMenu();
                    }}
                  >
                    Copy match ID
                  </button>
                  {canRetryEnrichment(rowMenu.match) && (
                    <button
                      type="button"
                      className="ctx-item"
                      role="menuitem"
                      onClick={() => {
                        void retryEnrichment(rowMenu.match.id);
                        closeRowMenu();
                      }}
                    >
                      Retry enrichment
                    </button>
                  )}
                  <div className="ctx-sep" role="separator" />
                  {deleteItem}
                </>
              ) : (
                <>
                  <div className="ctx-menu-head" aria-hidden="true">
                    {count} SELECTED
                  </div>
                  {anyUnstarred && (
                    <button
                      type="button"
                      className="ctx-item"
                      role="menuitem"
                      onClick={() => bulkStar(true)}
                    >
                      Star {count} (keep from auto-delete)
                    </button>
                  )}
                  {anyStarred && (
                    <button
                      type="button"
                      className="ctx-item"
                      role="menuitem"
                      onClick={() => bulkStar(false)}
                    >
                      Unstar {count}
                    </button>
                  )}
                  {revealable.length > 0 && (
                    <button
                      type="button"
                      className="ctx-item"
                      role="menuitem"
                      onClick={() => {
                        revealable.forEach(
                          (m) =>
                            void window.dotarec?.revealPath(m.videoPath as string).catch(() => {}),
                        );
                        closeRowMenu();
                      }}
                    >
                      Reveal {revealable.length} in folder
                    </button>
                  )}
                  <button
                    type="button"
                    className="ctx-item"
                    role="menuitem"
                    onClick={() => {
                      const text = targets.map((m) => String(m.dotaMatchId ?? m.id)).join('\n');
                      void navigator.clipboard?.writeText(text).catch(() => {});
                      closeRowMenu();
                    }}
                  >
                    Copy {count} match IDs
                  </button>
                  <div className="ctx-sep" role="separator" />
                  {deleteItem}
                </>
              )}
            </PopupMenu>
          );
        })()}
    </div>
  );
}
