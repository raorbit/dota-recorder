// Pure decision logic for the video player's VOD-availability handling. Kept React/DOM-free so it
// unit-tests in plain Node (see video-availability.test.ts); VideoPlayer.tsx is a thin consumer.

// Whether to render the "no video · recording removed" placeholder. Show it ONLY when there is neither
// a playable full VOD nor a clip currently playing: a swept/pruned match (no VOD) that is playing a
// CLIP still has something on screen, so the placeholder must not paint over it.
//   hasVod       — the full-VOD stream is available (videoUrl !== null)
//   activeClipId — the clip the media element is playing, or null when over the full VOD
export function shouldShowNoVideoPlaceholder(
  hasVod: boolean,
  activeClipId: number | null,
): boolean {
  return !hasVod && activeClipId === null;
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
