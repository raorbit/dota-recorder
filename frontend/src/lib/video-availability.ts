// Pure decision logic for the video player's VOD-availability handling, and for what a clip delete
// from its strip still changes once it finishes. Kept React/DOM-free so it unit-tests in plain Node
// (see video-availability.test.ts); VideoPlayer.tsx is a thin consumer.

// Whether to render the player's placeholder (its words are noVideoPlaceholder's). Show it ONLY when
// there is neither a playable full VOD nor a clip currently playing: a swept/pruned match (no VOD)
// that is playing a CLIP still has something on screen, so the placeholder must not paint over it.
//   hasVod       — the full-VOD stream is available (videoUrl !== null)
//   activeClipId — the clip the media element is playing, or null when over the full VOD
export function shouldShowNoVideoPlaceholder(
  hasVod: boolean,
  activeClipId: number | null,
): boolean {
  return !hasVod && activeClipId === null;
}

// What that placeholder says. Every start of the app opens with nothing selected, and that is not a
// recording whose video is gone: it gets its own words, never "removed" and never a match's name.
//   caption — the open match's caption, or null when no match is selected
export function noVideoPlaceholder(caption: string | null): {
  readonly tag: string;
  readonly sub: string;
} {
  if (caption === null) {
    return {
      tag: '[ no recording selected ]',
      sub: 'Select a recording below to play it',
    };
  }
  return { tag: '[ no video · recording removed ]', sub: caption };
}

// Whether a retention.swept frame's payload pruned the given match's VOD — i.e. its `deletedIds` array
// contains matchId. The open player uses this to refresh full-VOD availability (the file may now be
// gone) instead of trusting the value cached when the match was first selected. A malformed/absent
// deletedIds yields false (nothing proven pruned).
export function retentionAffectsMatch(payload: unknown, matchId: number): boolean {
  if (typeof payload !== 'object' || payload === null) return false;
  const ids = (payload as { deletedIds?: unknown }).deletedIds;
  return Array.isArray(ids) && ids.includes(matchId);
}

// The part of an HTMLVideoElement that releaseVideo touches, so it unit-tests with a plain object.
export interface ReleasableVideo {
  readonly currentSrc: string;
  pause(): void;
  removeAttribute(name: string): void;
  load(): void;
}

// Stops and empties the player's <video> once there is nothing for it to play: the selection moved to
// a row with no video, or the open recording was swept or deleted. Dropping the src attribute, which is
// all React does when src goes undefined, leaves the element playing the resource it already loaded,
// audio included, behind the "recording removed" placeholder, with the scrub bar and the arrow keys
// still driving it. load() with no src is what makes the element let go. Returns whether there was
// anything to release, so the caller resets its playhead state only then.
export function releaseVideo(v: ReleasableVideo): boolean {
  if (v.currentSrc === '') return false;
  v.pause();
  v.removeAttribute('src');
  v.load();
  return true;
}

// What a clip delete asked for from the player's strip should still change once it has gone through.
// That can be half a minute after the click (the delete waits that long for the core's maintenance
// lock before the core queues it), so it is judged against what the player shows by then, not at the
// click: the strip drops the clip only while it still lists that clip's match (dropping it means
// discarding any strip fetch in flight, which by then may be another match's), and playback leaves the
// clip for the full VOD only if the deleted clip is still the one playing. `selection` counts every
// change of the open match, so `askedIn` (its value at the click) tells that match apart from the
// same match left and opened again meanwhile. Then the strip was fetched anew for the reopening,
// maybe before the delete was done, and the fetch that dropping the clip discards may be that very
// one (or the refresh the clip.deleted frame started), leaving the strip empty or stale: so it is
// fetched again.
export function afterStripClipDelete(
  deleted: { readonly id: number; readonly parentMatchId: number },
  askedIn: number,
  now: {
    readonly matchId: number | null;
    readonly selection: number;
    readonly activeClipId: number | null;
  },
): {
  readonly dropFromStrip: boolean;
  readonly refetchStrip: boolean;
  readonly leaveClip: boolean;
} {
  const dropFromStrip = now.matchId === deleted.parentMatchId;
  return {
    dropFromStrip,
    refetchStrip: dropFromStrip && now.selection !== askedIn,
    leaveClip: dropFromStrip && now.activeClipId === deleted.id,
  };
}

// Whether a library frame may have taken the given match's VOD away: a retention.swept that pruned it,
// or a match.deleted for it, whichever window asked for the delete. The open player then re-derives
// full-VOD availability from the server. A fully deleted row also drops out of the selection, but a
// recording with clips survives as a videoless stub that can stay selected, and the stream cached for
// it would otherwise point at the unlinked file.
export function libraryEventRemovesVideo(
  evt: { readonly type: string; readonly payload: unknown },
  matchId: number,
): boolean {
  if (evt.type === 'retention.swept') return retentionAffectsMatch(evt.payload, matchId);
  if (evt.type !== 'match.deleted') return false;
  if (typeof evt.payload !== 'object' || evt.payload === null) return false;
  return (evt.payload as { id?: unknown }).id === matchId;
}
