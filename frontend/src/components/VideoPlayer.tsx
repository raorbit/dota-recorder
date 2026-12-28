import { useEffect, useRef, useState } from 'react';
import type { MatchSummary, Marker, PauseSpan, Clip } from '../api/client';
import {
  fetchMarkers,
  fetchMatch,
  fetchPauses,
  fetchClips,
  createClip,
  setClipStarred,
  clipStreamUrl,
  clipThumbUrl,
  videoStreamUrl,
  StatusSocket,
} from '../api/client';
import { bucketLabelOf } from '../store/buckets';
import { heroDisplayName } from '../data/heroes';
import { clipLabel } from '../lib/clip-format';
import { markerSeekTarget, shouldShowVodOverlay } from '../lib/marker-overlay';
import { SPACE_OWNING_TARGETS, shouldSpaceTogglePlayback } from '../lib/playback-hotkeys';
import {
  shouldShowNoVideoPlaceholder,
  noVideoPlaceholder,
  libraryEventRemovesVideo,
  afterStripClipDelete,
  releaseVideo,
} from '../lib/video-availability';
import { deletingRows } from '../lib/library-delete';
import { useLibraryStore } from '../store/library';
import { PopupMenu } from './PopupMenu';
import './video-player.css';

interface VideoPlayerProps {
  // The selected match, if any. Markers, duration, and the VOD file are fetched
  // per-selection and rendered over the stage; real playback degrades gracefully
  // when no .mp4 exists yet (seeded data / pruned retention).
  readonly match: MatchSummary | null;
  // When a clip is selected from the library "Clips" bucket, its id. The selection
  // already pointed `match` at the clip's parent (so the parent VOD + clip strip
  // load); this flags which clip to auto-play once that strip arrives. Null for a
  // plain match selection (play the full VOD).
  readonly initialClipId?: number | null;
  // Bumped by the store on every clip selection (even the same clip id again), so re-selecting a clip
  // after switching to the full VOD replays it. The auto-play effect keys on this, not initialClipId.
  readonly clipPlayToken?: number;
}

// Core marker `type` values are kill/death/assist/roshan, but the scrubber CSS
// keys are death/kill/fight/roshan (video-player.css). Map type → data-kind so
// every marker — including unknown/future replay types — renders a visible bar.
function markerKind(type: string): 'death' | 'kill' | 'fight' | 'roshan' {
  switch (type) {
    case 'death':
      return 'death'; // red   --loss
    case 'kill':
      return 'kill'; // green  --win
    case 'roshan':
      return 'roshan'; // blue  --marker-blue
    case 'assist':
      return 'fight'; // gold   --gold (assist → fight bucket)
    default:
      return 'fight'; // unknown/future types get the neutral gold bar
  }
}

// gameClock is in-game clock seconds (nullable, can be negative pre-horn / during
// a pause). Render as mm:ss; the sign is preserved for negative clocks.
function formatClock(seconds: number): string {
  const sign = seconds < 0 ? '-' : '';
  const abs = Math.abs(Math.trunc(seconds));
  const mm = Math.floor(abs / 60);
  const ss = abs % 60;
  return `${sign}${mm}:${String(ss).padStart(2, '0')}`;
}

function clamp01(v: number): number {
  return Math.min(1, Math.max(0, v));
}

// The media element's duration when it's a usable positive, finite number; otherwise null. A
// seeded/empty player reports 0 or NaN, which must not drive the readout, the playhead fill, or
// scrubbing. Single source of truth for "is this duration usable" so the readout/playhead/scrub
// checks can't drift apart.
function usableDuration(v: HTMLVideoElement | null): number | null {
  return v && Number.isFinite(v.duration) && v.duration > 0 ? v.duration : null;
}

// Playback time (non-negative seconds) as M:SS for the transport readout.
function fmtPlayTime(seconds: number): string {
  const s = Number.isFinite(seconds) && seconds > 0 ? Math.trunc(seconds) : 0;
  const mm = Math.floor(s / 60);
  const ss = s % 60;
  return `${mm}:${String(ss).padStart(2, '0')}`;
}

// A clip span's length as a compact +Ns badge (whole seconds, never negative).
function clipDuration(clip: Clip): string {
  const s = Math.max(0, Math.round(clip.endOffsetS - clip.startOffsetS));
  return `${s}s`;
}

// The 300px video stage. A real <video> sits behind the existing placeholder /
// score / clock / scrubber chrome. Markers are data-driven from GET
// /matches/{id}/markers, positioned by video_offset_s / duration, and click-to-seek
// sets video.currentTime via a ref.
export function VideoPlayer({
  match,
  initialClipId = null,
  clipPlayToken = 0,
}: VideoPlayerProps): React.JSX.Element {
  const videoRef = useRef<HTMLVideoElement | null>(null);
  // Fullscreen targets the whole stage, not the bare <video>: the scrub bar, markers, and
  // controls are siblings of the <video> inside .vp-stage, so fullscreening the element alone
  // would show only the raw video surface (with the browser's native controls) and hide them.
  const stageRef = useRef<HTMLDivElement | null>(null);

  // Marker / duration / video state is LOCAL to the player — the zustand library
  // store is scoped to list/filter/selection and deliberately doesn't carry it.
  const [markers, setMarkers] = useState<readonly Marker[]>([]);
  const [pauses, setPauses] = useState<readonly PauseSpan[]>([]);
  // Wall-clock epoch millis of recording start, the anchor for converting pause
  // spans (also wall-clock) into video offsets. Null on seeded/legacy rows -> the
  // pause loop renders nothing rather than guessing.
  const [recordStartWall, setRecordStartWall] = useState<number | null>(null);
  const [durationS, setDurationS] = useState<number | null>(null);
  // The loaded <video>'s REAL duration, once known. Used for the time readout so it reflects the
  // actual file rather than the DB's recorded estimate (they can disagree). Marker/pause positioning
  // still uses the DB durationS so bars place even on a seeded/no-file row.
  const [mediaDurationS, setMediaDurationS] = useState<number | null>(null);
  const [videoUrl, setVideoUrl] = useState<string | null>(null);
  const [progress, setProgress] = useState(0); // playhead %, driven by timeupdate
  const [currentTimeS, setCurrentTimeS] = useState(0); // playhead seconds, for the time readout
  const [playing, setPlaying] = useState(false);
  const [muted, setMuted] = useState(false);

  // Clips cut from this match's VOD, LOCAL to the player (like markers/pauses — not
  // in the zustand store). Fetched per-selection and kept fresh by the clip.* socket.
  const [clips, setClips] = useState<readonly Clip[]>([]);
  // Live generation progress (clip.progress percent) keyed by clip id, so a
  // generating clip can show a percentage rather than a bare spinner.
  const [clipProgress, setClipProgress] = useState<Record<number, number>>({});
  // The clip a play action pointed the <video> at, or null while playing the full
  // VOD. Drives which src the media element loads.
  const [activeClipId, setActiveClipId] = useState<number | null>(null);
  // Mirror of activeClipId for the clip-socket handler: the subscription effect is keyed on matchId
  // only, so its closure would otherwise see a stale activeClipId when a clip.deleted frame arrives.
  // onDeleteClip reads it too, after a delete that may have waited half a minute for the core's
  // maintenance lock.
  const activeClipIdRef = useRef<number | null>(null);
  // Right-click menu over a clip-strip row (null = closed) + its two-step delete arm. Deleting a clip
  // lives ONLY here (and in the library's right-click menus) — there is deliberately no always-visible
  // delete control anywhere in the player.
  const [clipMenu, setClipMenu] = useState<{ clip: Clip; x: number; y: number } | null>(null);
  const [clipMenuDeleteArmed, setClipMenuDeleteArmed] = useState(false);
  // Clip-range mode: a scissors-armed overlay with draggable in/out handles over the
  // scrub track. inS/outS are video offsets (seconds); null = not arming a clip.
  const [clipRange, setClipRange] = useState<{ inS: number; outS: number } | null>(null);
  const [creatingClip, setCreatingClip] = useState(false);
  // Which handle is being dragged (pointer-move updates the range until release).
  const dragHandleRef = useRef<'in' | 'out' | null>(null);
  // Whether playback has started at least once for the CURRENT selection — the Space hotkey's
  // windowed engagement gate (see shouldSpaceTogglePlayback). Set by the <video>'s play event
  // (every start path — play button, marker seek, scrub click, clip auto-play — goes through
  // play()), reset per selection so browsing rows never arms Space; a clip↔VOD src swap within
  // the same match keeps it armed (the user is clearly watching).
  const everPlayedRef = useRef(false);
  // Tracks the clipPlayToken we've already auto-played, so auto-play fires once per library clip
  // selection — not again after the user clicks "Full VOD" (token unchanged → no re-snap on the next
  // clips refresh). A fresh selectClip (even of the same clip id) bumps the token and re-arms it.
  const lastPlayedTokenRef = useRef<number | null>(null);
  // Monotonic sequence token for clip-list fetches, mirroring store/library.ts's loadToken. A local
  // mutation that changes the clip strip (onDeleteClip / onToggleClipStar / onConfirmClip) bumps it;
  // each async clip fetch captures it at the start and drops its setClips() if it's since changed, so
  // an in-flight fetch (e.g. a clip.* WS refresh issued before a delete) can't resolve afterward and
  // resurrect the just-mutated state. The matchId `cancelled` guard still handles selection changes.
  const clipFetchTokenRef = useRef(0);

  // Refresh the library list/counts after a clip star toggle so the "Clips" bucket shows it at once
  // (the local reload doesn't wait for any frame).
  const reloadLibrary = useLibraryStore((s) => s.load);
  // A strip clip delete goes through the library store, like the Clips bucket's: one pending state for
  // both views (a clip being deleted, or queued in the core, shows "Deleting…" in each, and neither
  // offers a second delete), the store reports a failure in the banner, and it drops the clip from
  // the Clips bucket and its badge when the delete lands.
  const deleteClip = useLibraryStore((s) => s.deleteClip);
  const deletingClipIds = useLibraryStore((s) => s.deletingClipIds);
  const queuedClipIds = useLibraryStore((s) => s.queuedClipIds);
  const deletingClips = deletingRows(deletingClipIds, queuedClipIds);

  const matchId = match?.id ?? null;
  // Mirror of matchId for onDeleteClip, which resumes after its delete with the click's closure.
  const matchIdRef = useRef<number | null>(matchId);
  // Counts every change of the open match, so onDeleteClip can tell the match it was asked from
  // apart from the same match left and opened again while the delete waited (see
  // afterStripClipDelete), and onConfirmClip can tell that its match is no longer the open one.
  const selectionRef = useRef(0);

  // Self-contained per-selection fetch: markers + detail (for durationS + video
  // availability) + pauses in parallel via allSettled. Video availability comes
  // from the detail's `videoPath` — non-null/non-blank means the file exists, so
  // videoUrl points at the authed range-streaming endpoint; null/blank (pruned by
  // retention / seeded no-file) leaves videoUrl null and the placeholder renders.
  // No separate /video round-trip needed. Reset on matchId change / null; a
  // `cancelled` guard drops late responses for a superseded selection so
  // out-of-order resolves can't overwrite the current match's state.
  useEffect(() => {
    setMarkers([]);
    setPauses([]);
    setRecordStartWall(null);
    setDurationS(null);
    setMediaDurationS(null);
    setVideoUrl(null);
    setProgress(0);
    setCurrentTimeS(0); // else the readout shows the previous match's position for a video-less row
    setClips([]);
    setClipProgress({});
    setActiveClipId(null);
    setClipRange(null);
    setCreatingClip(false);
    setClipMenu(null);
    setClipMenuDeleteArmed(false);
    everPlayedRef.current = false; // disarm the Space hotkey until playback starts here

    if (matchId === null) return;

    let cancelled = false;
    const id = matchId;
    // Capture the clip-fetch token so a local mutation that bumps it mid-flight drops this
    // fetch's setClips() (but not the markers/detail/pauses, which mutations don't touch).
    const clipToken = clipFetchTokenRef.current;

    void Promise.allSettled([
      fetchMarkers(id),
      fetchMatch(id),
      fetchPauses(id),
      fetchClips(id),
    ]).then(([markersRes, detailRes, pausesRes, clipsRes]) => {
      if (cancelled) return; // a newer selection (or unmount) superseded this fetch
      if (markersRes.status === 'fulfilled') setMarkers(markersRes.value);
      if (detailRes.status === 'fulfilled') {
        setDurationS(detailRes.value.durationS);
        setRecordStartWall(detailRes.value.recordStartedWallMs);
        // Only point at the stream when a file actually exists. A blank/null
        // videoPath (pruned/seeded) leaves videoUrl null -> placeholder shows.
        const path = detailRes.value.videoPath;
        if (path != null && path.trim() !== '') setVideoUrl(videoStreamUrl(id));
      }
      // A failed /pauses (none, or seeded) just leaves the span list empty.
      if (pausesRes.status === 'fulfilled') setPauses(pausesRes.value);
      // A failed /clips (none, or seeded) just leaves the clips strip empty. Skip if a
      // local mutation bumped the token after this fetch began (stale pre-mutation data).
      if (clipsRes.status === 'fulfilled' && clipToken === clipFetchTokenRef.current)
        setClips(clipsRes.value);
    });

    return () => {
      cancelled = true;
    };
  }, [matchId]);

  // Auto-play the library-selected clip. When the user clicks a clip in the "Clips" bucket, the store
  // opens its parent match here and bumps clipPlayToken; once that match's clip strip has loaded (and
  // the clip is ready), point the <video> at it. Keyed on clipPlayToken (not initialClipId) so it
  // fires once per selection AND re-fires when the user re-selects the same clip after "Full VOD";
  // clicking "Full VOD" leaves the token unchanged, so a strip refetch won't re-snap to the clip.
  useEffect(() => {
    if (initialClipId === null) {
      lastPlayedTokenRef.current = null;
      return;
    }
    if (lastPlayedTokenRef.current === clipPlayToken) return;
    const target = clips.find((c) => c.id === initialClipId);
    if (target && target.status === 'ready') {
      lastPlayedTokenRef.current = clipPlayToken;
      setActiveClipId(initialClipId);
    }
  }, [initialClipId, clipPlayToken, clips]);

  // Live clip lifecycle for the open match: a dedicated StatusSocket (the shared one
  // lives privately inside startLibrary) scoped to this matchId via onClipEvent.
  // clip.created/clip.ready re-fetch the strip; clip.progress just updates the
  // per-clip percent. Self-contained: the socket auto-reconnects and is closed on
  // unmount / matchId change so there's no leak.
  useEffect(() => {
    if (matchId === null) return;

    let cancelled = false;
    const id = matchId;
    const socket = new StatusSocket();

    const refreshClips = (): void => {
      // Capture the clip-fetch token so a local mutation (delete/star/clip) that bumps it while
      // this WS-triggered fetch is in flight drops the stale pre-mutation rows in .then.
      const clipToken = clipFetchTokenRef.current;
      void fetchClips(id)
        .then((rows) => {
          if (!cancelled && clipToken === clipFetchTokenRef.current) setClips(rows);
        })
        .catch(() => {
          /* transient: the next clip.* frame (or a re-select) reconciles */
        });
    };

    // Re-derive full-VOD availability from a FRESH match detail rather than trusting the videoPath
    // cached at selection time: a retention pass may have pruned the file (the stale videoUrl would
    // then 404 on play). Shared by the retention.swept handler and the reconnect reconcile below.
    const refreshVideoUrl = (): void => {
      void fetchMatch(id)
        .then((detail) => {
          if (cancelled) return;
          const path = detail.videoPath;
          setVideoUrl(path != null && path.trim() !== '' ? videoStreamUrl(id) : null);
        })
        .catch(() => {
          /* transient: a later frame / re-select reconciles */
        });
    };

    // A retention pass, or a recording delete from any window, may remove THIS match's VOD while it's
    // open. On a retention.swept that pruned it or a match.deleted for it, refresh full-VOD
    // availability from the server rather than trusting the videoPath cached at selection time — the
    // file may now be gone, so the stale videoUrl would 404.
    const offEvents = socket.onEvent((evt) => {
      if (cancelled) return;
      if (!libraryEventRemovesVideo(evt, id)) return;
      refreshVideoUrl();
    });

    // Reconnect reconciliation: clip.* / retention.swept frames delivered while this socket was
    // momentarily down are lost — a finished clip left stuck "generating", or a stale videoUrl that
    // now 404s because retention pruned the file while we were disconnected. onConnectionChange fires
    // true on the FIRST connect too, but the per-selection fetch above already primed everything then;
    // only a reconnect (a `true` that follows a drop) needs reconciling. Track the down edge so the
    // initial connect is a no-op, then refresh the clip strip + re-derive videoUrl to catch up.
    let wasDown = false;
    const offConn = socket.onConnectionChange((connected) => {
      if (cancelled) return;
      if (!connected) {
        wasDown = true;
        return;
      }
      if (!wasDown) return; // initial connect — nothing missed yet
      wasDown = false;
      refreshClips();
      refreshVideoUrl();
    });

    const off = socket.onClipEvent(id, (evt) => {
      if (cancelled) return;
      if (evt.type === 'clip.progress') {
        const { clipId, percent } = evt.payload;
        setClipProgress((prev) => ({ ...prev, [clipId]: percent }));
        return;
      }
      if (evt.type === 'clip.deleted') {
        // A delete can originate outside this player (the library's Clips bucket). If the deleted
        // clip is the one PLAYING, fall back to the full VOD — its stream is gone. Same transient as
        // playFullVod: null the clip's media duration so the parent-VOD overlay waits for the
        // reloaded VOD's real duration. (activeClipId via ref: this closure is keyed on matchId.)
        if (activeClipIdRef.current === evt.payload.clipId) {
          setActiveClipId(null);
          setMediaDurationS(null);
        }
        setClipMenu((prev) => (prev?.clip.id === evt.payload.clipId ? null : prev));
      }
      // clip.created / clip.ready / clip.deleted: refresh the strip so a new pending row appears,
      // a finished one flips to ready (or failed) with its playable path, and a deleted one drops.
      refreshClips();
    });

    socket.connect();

    return () => {
      cancelled = true;
      off();
      offEvents();
      offConn();
      socket.close();
    };
  }, [matchId]);

  // Mirror activeClipId into its ref for the matchId-keyed socket handler above.
  useEffect(() => {
    activeClipIdRef.current = activeClipId;
  }, [activeClipId]);

  useEffect(() => {
    matchIdRef.current = matchId;
    selectionRef.current++;
  }, [matchId]);

  // After the <video> src swaps to a selected clip's stream, load + start it. Keyed on
  // activeClipId so it fires once per selection, after React has rendered the new src
  // (avoids playing the stale src). Null (back to full VOD) is a no-op here.
  useEffect(() => {
    if (activeClipId === null) return;
    const v = videoRef.current;
    if (!v) return;
    v.load?.();
    void v.play?.().catch(() => {});
  }, [activeClipId]);

  // Playback hotkeys on one window listener, so they work without first clicking into the player:
  // ←/→ seek ±10s, Space toggles play/pause. Both are ignored while typing in a field, with a
  // modifier held, when a menu/dialog overlay owns focus, or when no video is loaded, so they
  // never hijack text editing, the table's menus, or browser shortcuts. Space has extra standdowns
  // on top (another control owning the press, key auto-repeat, and — windowed — an engagement gate
  // so a stray press can't surprise-start a merely-selected match); that decision is the pure
  // shouldSpaceTogglePlayback (lib/playback-hotkeys.ts), which unit-tests the full matrix.
  useEffect(() => {
    const STEP_S = 10;
    const onKey = (e: KeyboardEvent): void => {
      const isArrow = e.key === 'ArrowLeft' || e.key === 'ArrowRight';
      if (!isArrow && e.key !== ' ') return;
      if (e.altKey || e.ctrlKey || e.metaKey) return;
      const t = e.target as HTMLElement | null;
      const typingTarget =
        t !== null &&
        (t.tagName === 'INPUT' ||
          t.tagName === 'TEXTAREA' ||
          t.tagName === 'SELECT' ||
          t.isContentEditable);
      // A menu/dialog overlay owning focus (e.g. the table's row-actions PopupMenu, whose roving
      // focus ignores horizontal arrows) must not scrub or pause the background video.
      const menuOverlayTarget =
        t?.closest?.('[role="menu"],[role="menuitem"],[role="dialog"],[role="alertdialog"]') !=
        null;
      const v = videoRef.current;
      const videoLoaded = v !== null && v.currentSrc !== ''; // no video — let the key behave normally

      if (isArrow) {
        if (typingTarget || menuOverlayTarget || v === null || !videoLoaded) return;
        e.preventDefault();
        const d = usableDuration(v);
        const target = Math.max(0, v.currentTime + (e.key === 'ArrowLeft' ? -STEP_S : STEP_S));
        v.currentTime = d !== null ? Math.min(target, d) : target;
        return;
      }

      if (
        !shouldSpaceTogglePlayback({
          shiftKey: e.shiftKey,
          repeat: e.repeat,
          defaultPrevented: e.defaultPrevented,
          typingTarget,
          interactiveTarget: t?.closest?.(SPACE_OWNING_TARGETS) != null,
          menuOverlayTarget,
          videoLoaded,
          playbackEngaged: everPlayedRef.current,
          inFullscreen: document.fullscreenElement !== null,
        })
      ) {
        return;
      }
      e.preventDefault(); // Space must not also scroll whatever is behind the player
      togglePlay();
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, []);

  // Null with nothing selected: there is no match to name.
  const caption = match ? `${heroDisplayName(match.hero)} · ${bucketLabelOf(match)}` : null;
  const placeholder = noVideoPlaceholder(caption);

  // Seek the <video> to a marker's video offset. Harmless no-op on an empty /
  // seeded video element (no src, no duration) thanks to the try/catch + finite
  // guards.
  function seekTo(offsetS: number): void {
    const v = videoRef.current;
    if (!v) return;
    const target = Math.max(0, offsetS);
    try {
      v.currentTime = Number.isFinite(v.duration) ? Math.min(target, v.duration) : target;
      void v.play?.().catch(() => {}); // optional autoplay; safe if play() rejects
    } catch {
      /* empty/seeded video: setting currentTime is a harmless no-op */
    }
  }

  // Capture the media element's real duration once it (or a fresh src) reports one. Falls back to
  // null for a seeded/empty player so the readout uses the DB estimate instead.
  function handleDurationChange(): void {
    setMediaDurationS(usableDuration(videoRef.current));
  }

  // Live playhead from the media element. duration unknown (seeded empty video)
  // leaves progress at 0 and the fill collapsed — no misleading mock playhead.
  function handleTimeUpdate(): void {
    const v = videoRef.current;
    const d = usableDuration(v);
    if (!v || d === null) {
      setProgress(0);
      setCurrentTimeS(0);
      return;
    }
    setProgress((v.currentTime / d) * 100);
    setCurrentTimeS(v.currentTime);
  }

  // Transport controls, wired to the real <video> element (no-ops on an empty/seeded player).
  function togglePlay(): void {
    const v = videoRef.current;
    if (!v) return;
    if (v.paused) {
      void v.play?.().catch(() => {});
    } else {
      v.pause();
    }
  }

  function toggleMute(): void {
    const v = videoRef.current;
    if (!v) return;
    v.muted = !v.muted;
    setMuted(v.muted);
  }

  function toggleFullscreen(): void {
    // Fullscreen (or exit) the whole stage so the custom scrub bar + markers + controls stay
    // visible. Fullscreening the bare <video> instead shows only the video surface with the
    // browser's native controls, hiding the marker overlay (which lives outside the element).
    const stage = stageRef.current;
    if (!stage) return;
    if (document.fullscreenElement) {
      void document.exitFullscreen?.().catch(() => {});
    } else {
      void stage.requestFullscreen?.().catch(() => {});
    }
  }

  // Enter/Space activates a role="button" control (the glyph controls aren't <button>s).
  const keyActivate =
    (fn: () => void) =>
    (e: React.KeyboardEvent): void => {
      if (e.key === 'Enter' || e.key === ' ') {
        e.preventDefault();
        fn();
      }
    };

  // Mouse clicks on the player's glyph controls act, then drop focus, so a following Space reads
  // as the global play/pause hotkey rather than re-activating the clicked glyph — critically,
  // Space right after mouse-fullscreening must pause, not exit fullscreen (the focused ⛶ glyph's
  // keyActivate would otherwise own the press). Spans only get onClick from the mouse, so keyboard
  // use (Tab + Enter/Space via keyActivate) keeps focus and is untouched.
  const clickThenBlur =
    (fn: () => void) =>
    (e: React.MouseEvent<HTMLElement>): void => {
      fn();
      e.currentTarget.blur();
    };

  // Click anywhere on the scrub track to seek by fraction. No-op without a finite
  // media duration.
  function handleScrubClick(e: React.MouseEvent<HTMLDivElement>): void {
    const v = videoRef.current;
    const d = usableDuration(v);
    if (!v || d === null) return;
    const rect = e.currentTarget.getBoundingClientRect();
    if (rect.width <= 0) return;
    const fraction = clamp01((e.clientX - rect.left) / rect.width);
    seekTo(fraction * d);
  }

  // Enter clip-range mode: seed a window around the playhead (lead 2s, trail 8s),
  // clamped to the recording. No-op without a playable video / known duration.
  function enterClipMode(): void {
    const v = videoRef.current;
    const d = usableDuration(v);
    if (!v || d === null) return;
    const t = v.currentTime;
    setClipRange({ inS: Math.max(0, t - 2), outS: Math.min(d, t + 8) });
  }

  function cancelClip(): void {
    dragHandleRef.current = null;
    setClipRange(null);
  }

  // Confirm the armed range: POST the cut, exit clip mode. The created row arrives via
  // the immediate response (pending) and the clip.* socket flips it to ready; refresh
  // the strip from the response so it shows up without waiting for the frame.
  async function onConfirmClip(): Promise<void> {
    if (matchId === null || clipRange === null) return;
    const startOffsetS = Math.min(clipRange.inS, clipRange.outS);
    const endOffsetS = Math.max(clipRange.inS, clipRange.outS);
    if (endOffsetS - startOffsetS <= 0) return; // degenerate window — nothing to cut
    const askedIn = selectionRef.current;
    setCreatingClip(true);
    try {
      const created = await createClip(matchId, { startOffsetS, endOffsetS });
      // Another match was opened before the core answered. The clip is saved under its own match, so
      // leave this one's strip, its clip fetch and its scissors alone.
      if (selectionRef.current !== askedIn) return;
      // Bump so an in-flight clip fetch can't resolve afterward and drop the just-created row.
      clipFetchTokenRef.current++;
      // The core announces the clip before it answers, so a clip.created refresh may have listed it
      // already. Keep that row: it is at least as fresh as this one.
      setClips((prev) => (prev.some((c) => c.id === created.id) ? prev : [...prev, created]));
      setClipRange(null);
    } catch {
      /* leave clip mode armed so the user can retry */
    } finally {
      if (selectionRef.current === askedIn) setCreatingClip(false);
    }
  }

  // Drag an in/out handle: convert the pointer x over the scrub track to a video
  // offset and move that edge. The drag is tracked on the scrub element (pointer
  // capture) so it keeps following past the handle's own bounds.
  function onHandleDrag(e: React.PointerEvent<HTMLDivElement>): void {
    const which = dragHandleRef.current;
    if (which === null || clipRange === null) return;
    const rect = e.currentTarget.getBoundingClientRect();
    if (rect.width <= 0) return;
    // Map against the media element's REAL duration — the same timebase the playhead,
    // seek, and the offsets POSTed to ffmpeg use. The DB durationS estimate can disagree,
    // which would otherwise land the cut on the wrong sub-range of the VOD.
    const d = usableDuration(videoRef.current) ?? durationS ?? 0;
    const fraction = clamp01((e.clientX - rect.left) / rect.width);
    const offset = fraction * d;
    setClipRange((prev) =>
      prev === null ? prev : which === 'in' ? { ...prev, inS: offset } : { ...prev, outS: offset },
    );
  }

  function startHandleDrag(which: 'in' | 'out', e: React.PointerEvent<HTMLDivElement>): void {
    e.stopPropagation(); // don't seek-by-click the track
    dragHandleRef.current = which;
    e.currentTarget.setPointerCapture?.(e.pointerId);
  }

  function endHandleDrag(): void {
    dragHandleRef.current = null;
  }

  // Play a ready clip: point the <video> at its stream. A clip whose file isn't ready
  // yet has no playable src, so this is gated on status==='ready'. Playback itself is
  // kicked by the activeClipId effect once the new src has rendered (setting src then
  // calling play() synchronously would race the old src).
  function playClip(clip: Clip): void {
    if (clip.status !== 'ready') return;
    // Leaving clip-arming mode if it was active: while a clip plays the media timebase is
    // clip-relative, so the in/out handles (which map to parent-VOD offsets) would be wrong.
    setClipRange(null);
    dragHandleRef.current = null;
    setActiveClipId(clip.id);
  }

  // Return to the full match VOD (clears the clip src).
  function playFullVod(): void {
    setActiveClipId(null);
    // Drop the clip's media duration so the parent-VOD overlay stays hidden until the reloaded VOD
    // reports its real duration (onDurationChange). Without this, showVodOverlay re-enables the moment
    // activeClipId is null while mediaDurationS still holds the clip's shorter duration, piling markers
    // at the right edge for the render(s) before the VOD metadata loads.
    setMediaDurationS(null);
  }

  // Open the right-click menu for a clip-strip row (disarmed — the delete inside is two-step).
  function openClipMenu(clip: Clip, x: number, y: number): void {
    setClipMenuDeleteArmed(false);
    setClipMenu({ clip, x, y });
  }

  function closeClipMenu(): void {
    setClipMenu(null);
    setClipMenuDeleteArmed(false);
  }

  // Delete a clip (unlinks the .mp4, drops the row), then refresh the strip. Reached only
  // through the right-click menu's armed confirm. If the deleted clip was playing, fall
  // back to the full VOD.
  async function onDeleteClip(clip: Clip): Promise<void> {
    const askedIn = selectionRef.current;
    const result = await deleteClip(clip.id);
    // Queued in the core behind its maintenance lock: the row stays until the core does the delete,
    // and its clip.deleted frame then leaves the clip and refreshes the strip (the clip socket above),
    // as for a delete asked for from the Clips bucket. Failed: the row stays for a retry, and the
    // banner says why.
    if (result !== 'deleted') return;
    // The delete can finish half a minute after the click, so go by what the player shows now (the
    // refs), not by this closure's activeClipId: the user may have played another clip or opened
    // another match meanwhile, or left this one and come back.
    const { dropFromStrip, refetchStrip, leaveClip } = afterStripClipDelete(clip, askedIn, {
      matchId: matchIdRef.current,
      selection: selectionRef.current,
      activeClipId: activeClipIdRef.current,
    });
    if (leaveClip) {
      setActiveClipId(null);
      // Same transient as playFullVod: null the clip's media duration so the parent-VOD overlay
      // stays hidden until the reloaded VOD reports its real duration, rather than positioning
      // markers against the deleted clip's duration for the render(s) before metadata loads.
      setMediaDurationS(null);
    }
    if (dropFromStrip) {
      // Bump so an in-flight clip fetch (e.g. a clip.* refresh issued before this delete) can't
      // resolve afterward and resurrect the just-deleted clip with pre-delete data.
      clipFetchTokenRef.current++;
      setClips((prev) => prev.filter((c) => c.id !== clip.id));
    }
    if (refetchStrip) {
      // The match was opened again while the delete waited, so the fetch the bump just threw away
      // may be the one that reopening's strip was waiting on. Fetch it again, now the delete is
      // done, rather than leave it empty or stale until the next clip.* frame.
      const token = clipFetchTokenRef.current;
      const selection = selectionRef.current;
      void fetchClips(clip.parentMatchId)
        .then((rows) => {
          if (selection === selectionRef.current && token === clipFetchTokenRef.current) {
            setClips(rows);
          }
        })
        .catch(() => {
          /* transient: the next clip.* frame (or a re-select) reconciles */
        });
    }
  }

  // Star/unstar a clip: a starred clip is exempt from the retention sweep. Optimistic flip with revert
  // on failure; refresh the library (silently, rows kept up) so the Clips bucket reflects the new star
  // state.
  async function onToggleClipStar(clip: Clip): Promise<void> {
    const next = !clip.starred;
    // Bump so an in-flight clip fetch can't resolve afterward and revert the optimistic flip.
    clipFetchTokenRef.current++;
    setClips((prev) => prev.map((c) => (c.id === clip.id ? { ...c, starred: next } : c)));
    try {
      await setClipStarred(clip.id, next);
      void reloadLibrary({ silent: true });
    } catch {
      setClips((prev) => prev.map((c) => (c.id === clip.id ? { ...c, starred: clip.starred } : c)));
    }
  }

  const dur = durationS ?? 0;
  // The time readout prefers the actual loaded media duration (the DB value is a recorded estimate
  // that can disagree); falls back to the DB duration before metadata loads / on a no-file row.
  const readoutDur = mediaDurationS ?? dur;
  // Markers, pause spans, and the clip-range overlay must all align with the PLAYHEAD, which moves on
  // the loaded media's real duration. The DB durationS can disagree — notably, enrichment overwrites
  // it with the OpenDota IN-GAME length, which is shorter than the VIDEO (the recording also spans
  // draft / pre-game / post-game). Positioning on durationS drifts every marker rightward and
  // overflows any past the in-game end. So position on the media duration; fall back to durationS only
  // before metadata loads / on a no-file row (marker.videoOffsetS is already in the video timebase).
  const scrubDur = mediaDurationS ?? dur;
  // Place bars whenever we have a usable positive duration (media if loaded, else the DB value);
  // otherwise hide them rather than pile every marker at 0 (a misleading stack).
  const canPosition = scrubDur > 0;
  // Markers/pauses carry PARENT-VOD offsets and are positioned against the media duration — valid
  // only while over the full VOD. During clip playback (activeClipId set) the media timebase is
  // clip-relative, so those offsets would mis-position (piling every marker at the right edge) and a
  // marker-click would seek to the clip end. Gate the overlay + marker seek on being over the VOD,
  // mirroring the canClip guard; hide the bars during clip playback rather than mispositioning them.
  const showVodOverlay = shouldShowVodOverlay(canPosition, activeClipId);
  // Assist markers are hidden from the scrub bar: a teamfight racks up many assists, which clutter
  // the timeline and bury the kill/death moments that matter. They're still tagged + stored and
  // counted in KDA — just not drawn here.
  const visibleMarkers = markers.filter((m) => m.type !== 'assist');

  // Clip controls (scissors + range handles) only make sense over a real, playable
  // VOD — disabled on a seeded / pruned no-file row.
  const hasVideo = videoUrl !== null;
  // Clipping is only valid against the FULL VOD: while a clip is playing (activeClipId set) the media
  // element's currentTime/duration are clip-relative, but createClip sends parent-VOD offsets — so
  // arming the scissors then would cut the wrong range. Disable it until "Full VOD" is selected.
  const canClip = hasVideo && activeClipId === null;
  // The src the media element loads: a playing clip's stream when one is selected,
  // else the full match VOD (or nothing on a no-file row).
  const playSrc = activeClipId !== null ? clipStreamUrl(activeClipId) : (videoUrl ?? undefined);

  // With nothing to play, make the <video> let go of whatever it was playing (see releaseVideo). Keyed
  // on playSrc so every route there is covered: selecting a row whose video is gone, a sweep or delete
  // of the open recording, or deleting the playing clip of a recording that has no video left.
  useEffect(() => {
    if (playSrc !== undefined) return;
    const v = videoRef.current;
    if (v === null || !releaseVideo(v)) return;
    setPlaying(false);
    setProgress(0);
    setCurrentTimeS(0);
    setMediaDurationS(null);
  }, [playSrc]);

  return (
    <div className="vp-stage" ref={stageRef}>
      <div className="vp-hatch" aria-hidden="true" />

      {/* Real VOD behind the chrome. videoUrl points at the authed loopback range
          stream (GET /matches/{id}/video/stream) — a plain http(s) media load that
          Chromium can seek; the bridge token rides the ?token= query param since a
          <video> element can't set the X-Dotarec-Token header.
          src omitted when videoUrl is null (not fetched, or seeded/pruned no-file):
          an empty media element over which markers + scrubber still render. */}
      <video
        ref={videoRef}
        className="vp-video"
        src={playSrc}
        onTimeUpdate={handleTimeUpdate}
        onLoadedMetadata={handleDurationChange}
        onDurationChange={handleDurationChange}
        onPlay={() => {
          everPlayedRef.current = true; // arm the Space hotkey for this selection
          setPlaying(true);
        }}
        onPause={() => setPlaying(false)}
        onVolumeChange={(e) => setMuted(e.currentTarget.muted)}
        playsInline
        preload="metadata"
      />

      {/* Only when there is neither a full VOD nor an active clip: a swept/pruned match (no VOD) that
          is playing a clip still has video on screen, so the placeholder must not paint over it. */}
      {shouldShowNoVideoPlaceholder(hasVideo, activeClipId) && (
        <div className="vp-placeholder">
          <div className="vp-placeholder-tag">{placeholder.tag}</div>
          <div className="vp-placeholder-sub">{placeholder.sub}</div>
        </div>
      )}

      {match && (
        <div className="vp-strip">
          <span className="vp-pill vp-pill-score">{caption}</span>
        </div>
      )}

      <div className="vp-controls">
        <div
          className="vp-scrub"
          onClick={handleScrubClick}
          onPointerMove={clipRange !== null ? onHandleDrag : undefined}
          onPointerUp={clipRange !== null ? endHandleDrag : undefined}
        >
          <div className="vp-scrub-fill" style={{ width: `${progress}%` }} />
          <div className="vp-scrub-head" style={{ left: `${progress}%` }} />
          {/* Dimmed pause spans render BEHIND the markers/playhead (lower z-index,
              pointer-events:none in CSS) so they never intercept seek clicks. Only
              when we have a positive duration AND a record-start anchor; seeded rows
              (null anchor) render nothing rather than mis-position. Hidden during clip
              playback (showVodOverlay): pause offsets are in the parent-VOD timebase. */}
          {showVodOverlay &&
            recordStartWall !== null &&
            pauses.map((p) => {
              // Convert wall-clock pause edges into video offsets relative to the
              // record-start anchor. An open pause (null endWall) extends to the
              // known end of the recording.
              const anchor = recordStartWall;
              const startOffsetS = (p.startWall - anchor) / 1000;
              const endOffsetS = p.endWall != null ? (p.endWall - anchor) / 1000 : scrubDur;
              if (Number.isNaN(startOffsetS) || Number.isNaN(endOffsetS)) return null;
              const startPct = Math.min(100, Math.max(0, (startOffsetS / scrubDur) * 100));
              const endPct = Math.min(100, Math.max(0, (endOffsetS / scrubDur) * 100));
              const widthPct = Math.max(0, endPct - startPct);
              if (widthPct <= 0) return null; // degenerate span collapses to nothing
              return (
                <div
                  key={p.id}
                  className="vp-pause"
                  style={{ left: `${startPct}%`, width: `${widthPct}%` }}
                  title="paused"
                  aria-hidden="true"
                />
              );
            })}
          {showVodOverlay &&
            visibleMarkers.map((m) => {
              const offset = m.videoOffsetS;
              // Defensive: Marker.videoOffsetS is typed non-null, but skip a
              // malformed null/NaN offset rather than position it at NaN%.
              if (offset == null || Number.isNaN(offset)) return null;
              // Clamp to [0,100]%: offsets past the recorded end pin to the right
              // edge instead of overflowing the scrubber.
              const pct = Math.min(100, Math.max(0, (offset / scrubDur) * 100));
              const title = `${m.type}${
                m.gameClock != null && Number.isFinite(m.gameClock)
                  ? ` · ${formatClock(m.gameClock)}`
                  : ''
              }`;
              return (
                <div
                  key={m.id}
                  className="vp-marker"
                  data-kind={markerKind(m.type)}
                  style={{ left: `${pct}%` }}
                  title={title}
                  role="button"
                  tabIndex={0}
                  onClick={(e) => {
                    e.stopPropagation(); // don't also trigger scrub-by-click
                    seekTo(markerSeekTarget(offset));
                    e.currentTarget.blur(); // mouse path only — Space after a marker click = pause
                  }}
                  onKeyDown={(e) => {
                    if (e.key === 'Enter' || e.key === ' ') {
                      e.preventDefault();
                      seekTo(markerSeekTarget(offset));
                    }
                  }}
                />
              );
            })}
          {/* Clip-range overlay: a highlighted span between the two draggable in/out
              handles. Reuses the same offset/dur fraction math as markers. Only shown
              while arming a clip with a positive duration. */}
          {clipRange !== null &&
            canPosition &&
            (() => {
              const lo = Math.min(clipRange.inS, clipRange.outS);
              const hi = Math.max(clipRange.inS, clipRange.outS);
              const inPct = Math.min(100, Math.max(0, (clipRange.inS / scrubDur) * 100));
              const outPct = Math.min(100, Math.max(0, (clipRange.outS / scrubDur) * 100));
              const loPct = Math.min(100, Math.max(0, (lo / scrubDur) * 100));
              const hiPct = Math.min(100, Math.max(0, (hi / scrubDur) * 100));
              return (
                <>
                  <div
                    className="vp-clip-span"
                    style={{ left: `${loPct}%`, width: `${Math.max(0, hiPct - loPct)}%` }}
                    aria-hidden="true"
                  />
                  <div
                    className="vp-clip-handle"
                    data-edge="in"
                    style={{ left: `${inPct}%` }}
                    role="slider"
                    tabIndex={0}
                    aria-label="Clip start"
                    onPointerDown={(e) => startHandleDrag('in', e)}
                    onClick={(e) => e.stopPropagation()}
                  />
                  <div
                    className="vp-clip-handle"
                    data-edge="out"
                    style={{ left: `${outPct}%` }}
                    role="slider"
                    tabIndex={0}
                    aria-label="Clip end"
                    onPointerDown={(e) => startHandleDrag('out', e)}
                    onClick={(e) => e.stopPropagation()}
                  />
                </>
              );
            })()}
        </div>

        <div className="vp-controls-row">
          <span
            className="vp-play"
            role="button"
            tabIndex={0}
            aria-label={playing ? 'Pause' : 'Play'}
            onClick={clickThenBlur(togglePlay)}
            onKeyDown={keyActivate(togglePlay)}
          >
            {playing ? '⏸' : '▶'}
          </span>
          <span
            className="vp-icon"
            role="button"
            tabIndex={0}
            aria-label={muted ? 'Unmute' : 'Mute'}
            onClick={clickThenBlur(toggleMute)}
            onKeyDown={keyActivate(toggleMute)}
          >
            {muted ? '🔇' : '🔊'}
          </span>
          <span className="vp-time">
            {fmtPlayTime(currentTimeS)} / {fmtPlayTime(readoutDur)}
          </span>
          <span className="vp-controls-spacer" />
          {/* Clip control. Idle: a scissors glyph arms clip-range mode. While arming:
              an inline confirm/cancel pair (POST the cut / exit). Disabled with no
              playable video. */}
          {match && clipRange === null && (
            <span
              className="vp-icon vp-clip"
              role="button"
              tabIndex={canClip ? 0 : -1}
              aria-label="Clip"
              aria-disabled={!canClip}
              title={
                !hasVideo
                  ? 'No video to clip'
                  : activeClipId !== null
                    ? 'Return to the full VOD to clip'
                    : 'Clip a moment'
              }
              data-disabled={!canClip}
              onClick={clickThenBlur(() => canClip && enterClipMode())}
              onKeyDown={keyActivate(() => canClip && enterClipMode())}
            >
              ✂
            </span>
          )}
          {clipRange !== null && (
            <span className="vp-clip-actions">
              <button
                type="button"
                className="vp-clip-confirm"
                onClick={() => void onConfirmClip()}
                disabled={creatingClip}
              >
                {creatingClip ? 'Clipping…' : 'Clip'}
              </button>
              <button
                type="button"
                className="vp-clip-cancel"
                onClick={cancelClip}
                disabled={creatingClip}
              >
                Cancel
              </button>
            </span>
          )}
          <span
            className="vp-icon"
            role="button"
            tabIndex={0}
            aria-label="Fullscreen"
            onClick={clickThenBlur(toggleFullscreen)}
            onKeyDown={keyActivate(toggleFullscreen)}
          >
            ⛶
          </span>
        </div>
      </div>

      {/* Per-match clips strip under the player. One row per clip: its label +
          duration, a status indicator (generating spinner / ready / failed), a play
          action that points the <video> at the clip stream, and a star toggle.
          Deleting is right-click only (a two-step confirm in the context menu) — no
          always-visible delete control. Hidden when the match has no clips. */}
      {match && clips.length > 0 && (
        <div className="vp-clips" aria-label="Clips">
          {activeClipId !== null && (
            <span
              className="vp-clip-back"
              role="button"
              tabIndex={0}
              title="Back to full recording"
              onClick={clickThenBlur(playFullVod)}
              onKeyDown={keyActivate(playFullVod)}
            >
              ← Full VOD
            </span>
          )}
          {clips.map((clip) => {
            const pct = clipProgress[clip.id];
            const deleting = deletingClips.has(clip.id);
            return (
              <div
                className="vp-clip-item"
                key={clip.id}
                data-status={clip.status}
                data-active={activeClipId === clip.id}
                // Its delete is in flight, or queued in the core behind its maintenance lock.
                data-deleting={deleting ? 'true' : undefined}
                aria-busy={deleting || undefined}
                // Focusable so a keyboard user can reach the row's context menu (the ONLY delete
                // path in the player) without a mouse; ContextMenu / Shift+F10 mirror MatchTable's
                // rows. The label names the clip for screen readers since the row itself has focus.
                tabIndex={0}
                aria-label={`Clip ${clipLabel(clip)}`}
                onContextMenu={(e) => {
                  e.preventDefault();
                  openClipMenu(clip, e.clientX, e.clientY);
                }}
                onKeyDown={(e) => {
                  if (e.key === 'ContextMenu' || (e.shiftKey && e.key === 'F10')) {
                    e.preventDefault();
                    const r = e.currentTarget.getBoundingClientRect();
                    openClipMenu(clip, r.left + 16, r.top + r.height - 6);
                  }
                }}
              >
                {/* Clip thumbnail (GET /clips/{id}/thumb), only for a ready clip with a
                    rendered thumb. The endpoint 404s on not-ready/missing files, so an
                    onError handler hides the broken <img> and the label/icon below stand
                    in. Non-ready clips skip the <img> entirely (no flash of a 404). */}
                {clip.status === 'ready' && clip.thumbPath != null && (
                  <img
                    className="vp-clip-thumb"
                    src={clipThumbUrl(clip.id)}
                    alt=""
                    aria-hidden="true"
                    onError={(e) => {
                      e.currentTarget.style.display = 'none';
                    }}
                  />
                )}
                <span
                  className="vp-clip-play"
                  role="button"
                  tabIndex={clip.status === 'ready' ? 0 : -1}
                  aria-label={`Play clip ${clipLabel(clip)}`}
                  aria-disabled={clip.status !== 'ready'}
                  onClick={clickThenBlur(() => playClip(clip))}
                  onKeyDown={keyActivate(() => playClip(clip))}
                >
                  ▶
                </span>
                <span className="vp-clip-label">{clipLabel(clip)}</span>
                {deleting && <span className="vp-clip-deleting">Deleting…</span>}
                <span className="vp-clip-dur">{clipDuration(clip)}</span>
                <span className="vp-clip-status" data-status={clip.status}>
                  {clip.status === 'ready' && '●'}
                  {clip.status === 'failed' && '⚠'}
                  {(clip.status === 'pending' || clip.status === 'generating') &&
                    (pct != null ? `${Math.round(pct)}%` : '⟳')}
                </span>
                <span
                  className="vp-icon vp-clip-star"
                  role="button"
                  tabIndex={0}
                  aria-label={
                    clip.starred ? `Unstar clip ${clipLabel(clip)}` : `Star clip ${clipLabel(clip)}`
                  }
                  aria-pressed={clip.starred}
                  title={
                    clip.starred
                      ? 'Starred — kept from auto-delete'
                      : 'Star to keep from auto-delete'
                  }
                  data-on={clip.starred ? 'true' : 'false'}
                  onClick={clickThenBlur(() => void onToggleClipStar(clip))}
                  onKeyDown={keyActivate(() => void onToggleClipStar(clip))}
                >
                  {clip.starred ? '★' : '☆'}
                </span>
              </div>
            );
          })}
        </div>
      )}

      {clipMenu && (
        <PopupMenu
          x={clipMenu.x}
          y={clipMenu.y}
          onClose={closeClipMenu}
          ariaLabel={`Actions for clip ${clipLabel(clipMenu.clip)}`}
        >
          {deletingClips.has(clipMenu.clip.id) ? (
            // Already being deleted: no second delete (the core would only answer that it has it).
            <div
              className="ctx-item"
              role="menuitem"
              aria-disabled="true"
              data-disabled="true"
              tabIndex={-1}
            >
              Deleting…
            </div>
          ) : (
            <button
              type="button"
              className="ctx-item ctx-item-danger"
              role="menuitem"
              onClick={() => {
                if (clipMenuDeleteArmed) {
                  // The store reports a failure (the banner; the strip row stays for a retry).
                  void onDeleteClip(clipMenu.clip);
                  closeClipMenu();
                } else {
                  setClipMenuDeleteArmed(true);
                }
              }}
            >
              {clipMenuDeleteArmed ? 'Click to confirm delete' : 'Delete clip'}
            </button>
          )}
        </PopupMenu>
      )}
    </div>
  );
}
