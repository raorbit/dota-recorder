import { describe, expect, it } from 'vitest';
import type { MatchSummary } from '../api/client';
import { bucketLabelOf, bucketOf, matchesBucket, type Bucket } from './buckets';

// An enriched match with every other field defaulted; tests override only what they exercise.
function mkMatch(over: Partial<MatchSummary>): MatchSummary {
  return {
    id: 1,
    dotaMatchId: null,
    recordKind: 'match',
    enrichmentState: 'enriched',
    hero: null,
    kills: null,
    deaths: null,
    assists: null,
    gpm: null,
    xpm: null,
    netWorth: null,
    lastHits: null,
    result: null,
    lobbyType: 0,
    gameMode: 22,
    rankTier: null,
    mmrDelta: null,
    durationS: null,
    playedAt: null,
    videoPath: null,
    thumbPath: null,
    fileSizeBytes: null,
    starred: false,
    createdAt: 0,
    recordStartedWallMs: null,
    ...over,
  };
}

const ALL: readonly Bucket[] = [
  'ranked',
  'unranked',
  'turbo',
  'abilityDraft',
  'event',
  'manual',
  'clips',
  'unsorted',
];

// Every bucket the row is listed and counted under.
function bucketsOf(match: MatchSummary): Bucket[] {
  return ALL.filter((bucket) => matchesBucket(match, bucket));
}

describe('the Midway bucket', () => {
  it('holds a game played in the event lobby and the event game mode', () => {
    const match = mkMatch({ lobbyType: 12, gameMode: 19 });
    expect(bucketsOf(match)).toEqual(['event']);
    expect(bucketOf(match)).toBe('event');
    expect(bucketLabelOf(match)).toBe('Midway');
  });

  it('needs only one of the event lobby and the event game mode', () => {
    expect(bucketsOf(mkMatch({ lobbyType: 12, gameMode: 22 }))).toEqual(['event']);
    expect(bucketsOf(mkMatch({ lobbyType: 0, gameMode: 19 }))).toEqual(['event']);
    expect(bucketsOf(mkMatch({ lobbyType: null, gameMode: 19 }))).toEqual(['event']);
  });

  it('keeps an event game whose enrichment failed out of Unsorted', () => {
    const watched = mkMatch({ enrichmentState: 'failed', lobbyType: 12, gameMode: 19 });
    expect(bucketsOf(watched)).toEqual(['event']);
    expect(bucketLabelOf(watched)).toBe('Midway');
  });

  it('keeps an event game out of Unranked', () => {
    expect(matchesBucket(mkMatch({ lobbyType: 12, gameMode: 19 }), 'unranked')).toBe(false);
  });

  it('leaves the other buckets as they were', () => {
    expect(bucketsOf(mkMatch({ lobbyType: 7 }))).toEqual(['ranked']);
    expect(bucketsOf(mkMatch({}))).toEqual(['unranked']);
    expect(bucketsOf(mkMatch({ gameMode: 23 }))).toEqual(['turbo']);
    expect(bucketsOf(mkMatch({ gameMode: 18 }))).toEqual(['abilityDraft']);
    expect(bucketsOf(mkMatch({ lobbyType: null, gameMode: null }))).toEqual(['unranked']);
  });

  it('never takes a match that has not been enriched', () => {
    const pending = mkMatch({ enrichmentState: 'pending', lobbyType: null, gameMode: null });
    expect(bucketsOf(pending)).toEqual(['unsorted']);
  });
});
