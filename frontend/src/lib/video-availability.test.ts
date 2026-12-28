import { describe, expect, it } from 'vitest';
import {
  shouldShowNoVideoPlaceholder,
  noVideoPlaceholder,
  retentionAffectsMatch,
  libraryEventRemovesVideo,
  afterStripClipDelete,
  releaseVideo,
  type ReleasableVideo,
} from './video-availability';

describe('shouldShowNoVideoPlaceholder', () => {
  it('shows the placeholder for a no-VOD row over the full VOD (no clip playing)', () => {
    expect(shouldShowNoVideoPlaceholder(false, null)).toBe(true);
  });

  it('hides the placeholder while a clip is playing, even with no full VOD', () => {
    // The clip stream is on screen — the placeholder must not paint over it.
    expect(shouldShowNoVideoPlaceholder(false, 42)).toBe(false);
  });

  it('hides the placeholder when a full VOD is available', () => {
    expect(shouldShowNoVideoPlaceholder(true, null)).toBe(false);
    expect(shouldShowNoVideoPlaceholder(true, 42)).toBe(false);
  });
});

describe('noVideoPlaceholder', () => {
  it('asks for a selection when no match is open, and claims nothing about a recording', () => {
    // It used to say "recording removed" and name a sample match, "Storm Spirit · Mid · 38:12".
    expect(noVideoPlaceholder(null)).toEqual({
      tag: '[ no recording selected ]',
      sub: 'Select a recording below to play it',
    });
  });

  it('names the open match whose video was removed', () => {
    expect(noVideoPlaceholder('Axe · Ranked')).toEqual({
      tag: '[ no video · recording removed ]',
      sub: 'Axe · Ranked',
    });
  });
});

describe('retentionAffectsMatch', () => {
  it('is true when the swept payload deletedIds contains the match', () => {
    expect(retentionAffectsMatch({ freedBytes: 10, deletedIds: [1, 2, 3] }, 2)).toBe(true);
  });

  it('is false when the match is not among the swept ids', () => {
    expect(retentionAffectsMatch({ freedBytes: 10, deletedIds: [1, 3] }, 2)).toBe(false);
  });

  it('is false for an empty or missing deletedIds', () => {
    expect(retentionAffectsMatch({ deletedIds: [] }, 2)).toBe(false);
    expect(retentionAffectsMatch({ freedBytes: 10 }, 2)).toBe(false);
  });

  it('is false for a malformed payload', () => {
    expect(retentionAffectsMatch(null, 2)).toBe(false);
    expect(retentionAffectsMatch('nope', 2)).toBe(false);
    expect(retentionAffectsMatch({ deletedIds: 'x' }, 2)).toBe(false);
  });
});

describe('libraryEventRemovesVideo', () => {
  it('follows retentionAffectsMatch for a retention.swept frame', () => {
    expect(
      libraryEventRemovesVideo({ type: 'retention.swept', payload: { deletedIds: [2] } }, 2),
    ).toBe(true);
    expect(
      libraryEventRemovesVideo({ type: 'retention.swept', payload: { deletedIds: [3] } }, 2),
    ).toBe(false);
  });

  it('is true for a match.deleted frame naming the match, whichever branch the core took', () => {
    // A stubbed delete keeps the row (and so the selection), but its video is gone all the same.
    expect(
      libraryEventRemovesVideo(
        { type: 'match.deleted', payload: { id: 2, outcome: 'stubbed' } },
        2,
      ),
    ).toBe(true);
    expect(
      libraryEventRemovesVideo(
        { type: 'match.deleted', payload: { id: 2, outcome: 'deleted' } },
        2,
      ),
    ).toBe(true);
  });

  it('is false for a match.deleted frame about another match, or a malformed one', () => {
    expect(libraryEventRemovesVideo({ type: 'match.deleted', payload: { id: 3 } }, 2)).toBe(false);
    expect(libraryEventRemovesVideo({ type: 'match.deleted', payload: null }, 2)).toBe(false);
    expect(libraryEventRemovesVideo({ type: 'match.deleted', payload: { id: '2' } }, 2)).toBe(
      false,
    );
  });

  it('is false for the other library frames', () => {
    expect(libraryEventRemovesVideo({ type: 'match.enriched', payload: { id: 2 } }, 2)).toBe(false);
    expect(libraryEventRemovesVideo({ type: 'match.recorded', payload: { id: 2 } }, 2)).toBe(false);
  });
});

// A stand-in <video> that records what was done to it, in order.
function fakeVideo(currentSrc: string): ReleasableVideo & { readonly calls: string[] } {
  const calls: string[] = [];
  return {
    currentSrc,
    calls,
    pause: () => calls.push('pause'),
    removeAttribute: (name) => calls.push(`removeAttribute:${name}`),
    load: () => calls.push('load'),
  };
}

describe('afterStripClipDelete', () => {
  const clip = { id: 5, parentMatchId: 2 };
  // The delete was asked for while selection 4 was open.
  const askedIn = 4;

  it('drops the clip and leaves it for the full VOD while it is still the one playing', () => {
    expect(
      afterStripClipDelete(clip, askedIn, { matchId: 2, selection: 4, activeClipId: 5 }),
    ).toEqual({ dropFromStrip: true, refetchStrip: false, leaveClip: true });
  });

  it('keeps whatever plays now when another clip or the full VOD took over meanwhile', () => {
    expect(
      afterStripClipDelete(clip, askedIn, { matchId: 2, selection: 4, activeClipId: 6 }),
    ).toEqual({ dropFromStrip: true, refetchStrip: false, leaveClip: false });
    expect(
      afterStripClipDelete(clip, askedIn, { matchId: 2, selection: 4, activeClipId: null }),
    ).toEqual({ dropFromStrip: true, refetchStrip: false, leaveClip: false });
  });

  it('fetches the strip again once the same match was left and opened again meanwhile', () => {
    // Dropping the clip discards the strip fetch in flight, which may be the reopening's own:
    // without a fetch after the delete the strip would stay empty until the next clip frame.
    expect(
      afterStripClipDelete(clip, askedIn, { matchId: 2, selection: 6, activeClipId: null }),
    ).toEqual({ dropFromStrip: true, refetchStrip: true, leaveClip: false });
    // The reopening listed the clip (its fetch predates the delete), and it was played again.
    expect(
      afterStripClipDelete(clip, askedIn, { matchId: 2, selection: 6, activeClipId: 5 }),
    ).toEqual({ dropFromStrip: true, refetchStrip: true, leaveClip: true });
  });

  it('touches neither the strip nor playback once another match is open', () => {
    // The delete finished after the user opened another match and played one of its clips: that clip
    // keeps playing, and that match's strip fetch isn't thrown away.
    for (const activeClipId of [null, 9]) {
      for (const selection of [4, 5]) {
        expect(
          afterStripClipDelete(clip, askedIn, { matchId: 3, selection, activeClipId }),
        ).toEqual({ dropFromStrip: false, refetchStrip: false, leaveClip: false });
      }
    }
    expect(
      afterStripClipDelete(clip, askedIn, { matchId: null, selection: 5, activeClipId: null }),
    ).toEqual({ dropFromStrip: false, refetchStrip: false, leaveClip: false });
  });
});

describe('releaseVideo', () => {
  it('pauses a loaded element, drops its src and reloads it empty', () => {
    // Removing the attribute alone keeps the old resource playing; the load() is what lets it go.
    const v = fakeVideo('http://127.0.0.1:3224/matches/1/video/stream?token=t');
    expect(releaseVideo(v)).toBe(true);
    expect(v.calls).toEqual(['pause', 'removeAttribute:src', 'load']);
  });

  it('leaves an element that holds nothing alone', () => {
    const v = fakeVideo('');
    expect(releaseVideo(v)).toBe(false);
    expect(v.calls).toEqual([]);
  });
});
