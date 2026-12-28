// Made-up recordings for the tests. Nothing here comes from a real library: a test builds the rows it
// needs and names only the fields it cares about.
import type { Clip, Marker, MatchSummary, PauseSpan } from '../../src/api/client';

// How long media/test-vod.webm is. Every sample recording plays this file.
export const VOD_SECONDS = 60;

// 8:00 PM in New York on October 1, 2026. Recordings are dated from here.
export const EVENING = Date.UTC(2026, 9, 2, 0, 0, 0);
export const HOUR = 60 * 60 * 1000;

// Dota's own numbers for the kind of game, as OpenDota reports them.
const RANKED_LOBBY = 7;
const NORMAL_LOBBY = 0;
const ALL_PICK = 22;
const TURBO = 23;

// A finished ranked win with its details filled in.
export function rankedMatch(id: number, over: Partial<MatchSummary> = {}): MatchSummary {
  const playedAt = EVENING + id * HOUR;
  return {
    id,
    dotaMatchId: 8_000_000_000 + id,
    recordKind: 'match',
    enrichmentState: 'enriched',
    hero: 'npc_dota_hero_axe',
    kills: 10,
    deaths: 2,
    assists: 15,
    gpm: 500,
    xpm: 600,
    netWorth: 20_000,
    lastHits: 200,
    result: 'win',
    lobbyType: RANKED_LOBBY,
    gameMode: ALL_PICK,
    rankTier: null,
    mmrDelta: 25,
    durationS: 40,
    playedAt,
    videoPath: `C:\\Videos\\Sample\\match-${id}.mp4`,
    thumbPath: null,
    fileSizeBytes: 1_000_000,
    starred: false,
    createdAt: playedAt,
    recordStartedWallMs: playedAt,
    ...over,
  };
}

export function turboMatch(id: number, over: Partial<MatchSummary> = {}): MatchSummary {
  return rankedMatch(id, { lobbyType: NORMAL_LOBBY, gameMode: TURBO, mmrDelta: null, ...over });
}

// A game that was just recorded: OpenDota hasn't been asked about it yet, so most fields are empty
// and it waits under Unsorted.
export function unsortedMatch(id: number, over: Partial<MatchSummary> = {}): MatchSummary {
  return rankedMatch(id, {
    enrichmentState: 'pending',
    result: null,
    gpm: null,
    xpm: null,
    netWorth: null,
    lastHits: null,
    lobbyType: null,
    gameMode: null,
    mmrDelta: null,
    playedAt: null,
    ...over,
  });
}

// A recording whose video was deleted to free disk space. Its details and markers are kept.
export function sweptMatch(id: number, over: Partial<MatchSummary> = {}): MatchSummary {
  return rankedMatch(id, { videoPath: null, fileSizeBytes: null, ...over });
}

export function marker(
  id: number,
  type: 'kill' | 'death' | 'assist' | 'roshan',
  videoOffsetS: number,
  gameClock: number | null = null,
): Omit<Marker, 'matchId'> {
  return { id, type, videoOffsetS, gameClock, label: null, source: 'gsi' };
}

export function pause(
  id: number,
  startWall: number,
  endWall: number | null,
): Omit<PauseSpan, 'matchId'> {
  return { id, startWall, endWall };
}

// A finished clip, ready to play.
export function clip(id: number, parentMatchId: number, over: Partial<Clip> = {}): Clip {
  return {
    id,
    parentMatchId,
    kind: 'manual',
    triggerReason: null,
    startOffsetS: 10,
    endOffsetS: 20,
    label: null,
    videoPath: `C:\\Videos\\Sample\\clip-${id}.mp4`,
    thumbPath: null,
    fileSizeBytes: 50_000,
    status: 'ready',
    error: null,
    createdAt: EVENING + id * HOUR,
    starred: false,
    ...over,
  };
}
