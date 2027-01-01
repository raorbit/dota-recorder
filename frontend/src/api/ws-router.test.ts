import { describe, expect, it } from 'vitest';
import { classifyWsFrame } from './client';

describe('classifyWsFrame', () => {
  it('routes a retention.swept frame to the library-event channel (drives a refetch)', () => {
    const routed = classifyWsFrame({
      type: 'retention.swept',
      payload: { freedBytes: 1000, deletedIds: [7] },
    });
    expect(routed).not.toBeNull();
    expect(routed?.kind).toBe('libraryEvent');
    if (routed?.kind === 'libraryEvent') {
      expect(routed.envelope.type).toBe('retention.swept');
      expect(routed.envelope.payload).toEqual({ freedBytes: 1000, deletedIds: [7] });
    }
  });

  it('routes the match.* frames to the library-event channel', () => {
    for (const type of [
      'match.recorded',
      'match.enriched',
      'match.enrichFailed',
      'match.deleted',
    ]) {
      expect(classifyWsFrame({ type, payload: { id: 1 } })?.kind).toBe('libraryEvent');
    }
  });

  it('routes a low-disk error frame to the disk-warning channel (banner state)', () => {
    const routed = classifyWsFrame({
      type: 'error',
      payload: { scope: 'disk', freeBytes: 500, thresholdBytes: 1000, message: 'Low disk space' },
    });
    expect(routed?.kind).toBe('diskWarning');
    if (routed?.kind === 'diskWarning') {
      expect(routed.warning).toEqual({
        freeBytes: 500,
        thresholdBytes: 1000,
        message: 'Low disk space',
      });
    }
  });

  it('ignores an error frame with a non-disk scope', () => {
    expect(classifyWsFrame({ type: 'error', payload: { scope: 'obs', message: 'x' } })).toBeNull();
  });

  it('ignores a disk error frame missing required numeric fields', () => {
    expect(classifyWsFrame({ type: 'error', payload: { scope: 'disk', message: 'x' } })).toBeNull();
  });

  it('routes a valid status frame and drops a malformed one', () => {
    const good = classifyWsFrame({
      type: 'status',
      payload: {
        gsi: { connected: true, lastFrameAgoMs: 10 },
        obs: { connected: true, sceneActive: false, recording: true },
        fsm: { state: 'RECORDING', activeMatchId: 3 },
      },
    });
    expect(good?.kind).toBe('status');
    if (good?.kind === 'status') {
      expect(good.status.recording).toBe(true);
      expect(good.status.fsmState).toBe('RECORDING');
    }
    expect(classifyWsFrame({ type: 'status', payload: { gsi: {} } })).toBeNull();
  });

  it('reads why nothing is being recorded, and whether Dota was ever heard from', () => {
    const status = {
      gsi: { connected: false, lastFrameAgoMs: null },
      obs: { connected: false, sceneActive: false, recording: false },
      fsm: { state: 'IDLE', activeMatchId: null },
    };
    const snapshotOf = (payload: unknown) => {
      const routed = classifyWsFrame({ type: 'status', payload });
      return routed?.kind === 'status' ? routed.status.snapshot : undefined;
    };

    const problem = { reason: 'obsNotConnected', matchId: 111 };
    expect(snapshotOf({ ...status, problem })?.problem).toEqual(problem);
    expect(snapshotOf({ ...status, problem: { reason: 'noMatchData' } })?.problem).toEqual({
      reason: 'noMatchData',
      matchId: null,
    });
    for (const none of [null, undefined, {}, { reason: 3 }]) {
      expect(snapshotOf({ ...status, problem: none })?.problem).toBeNull();
    }

    const heard = (gsi: unknown) => snapshotOf({ ...status, gsi })?.gsi.everReceived;
    expect(heard({ connected: false, lastFrameAgoMs: null, everReceived: true })).toBe(true);
    // An older core says nothing of it, and then a frame in this run is what counts.
    expect(heard({ connected: false, lastFrameAgoMs: null })).toBe(false);
    expect(heard({ connected: false, lastFrameAgoMs: 9000 })).toBe(true);
  });

  it("reads the deletes a status frame says the core still has, and none from an older core's", () => {
    const status = {
      gsi: { connected: true, lastFrameAgoMs: 10 },
      obs: { connected: true, sceneActive: false, recording: false },
      fsm: { state: 'IDLE', activeMatchId: null },
    };
    const deletesOf = (payload: unknown) => {
      const routed = classifyWsFrame({ type: 'status', payload });
      return routed?.kind === 'status' ? routed.status.snapshot.deletes : undefined;
    };

    expect(deletesOf({ ...status, deletes: { matchIds: [7, 9], clipIds: [5] } })).toEqual({
      matchIds: [7, 9],
      clipIds: [5],
    });
    expect(deletesOf(status)).toEqual({ matchIds: [], clipIds: [] });
    // Malformed: a list that isn't one reads as empty, and an entry that isn't an id is left out.
    expect(deletesOf({ ...status, deletes: { matchIds: 'x', clipIds: [5, '6', null] } })).toEqual({
      matchIds: [],
      clipIds: [5],
    });
    expect(deletesOf({ ...status, deletes: null })).toEqual({ matchIds: [], clipIds: [] });
  });

  it('routes clip frames and drops a clip payload without a numeric parentMatchId', () => {
    expect(
      classifyWsFrame({ type: 'clip.created', payload: { parentMatchId: 5, id: 1 } })?.kind,
    ).toBe('clip');
    expect(classifyWsFrame({ type: 'clip.created', payload: { id: 1 } })).toBeNull();
  });

  it('routes a delete.failed frame to the delete-failure channel, and drops a malformed one', () => {
    const routed = classifyWsFrame({
      type: 'delete.failed',
      payload: { kind: 'match', id: 7, message: 'database is locked' },
    });
    expect(routed).toEqual({
      kind: 'deleteFailed',
      failure: { kind: 'match', id: 7, message: 'database is locked' },
    });
    expect(classifyWsFrame({ type: 'delete.failed', payload: { kind: 'clip', id: 5 } })).toEqual({
      kind: 'deleteFailed',
      failure: { kind: 'clip', id: 5, message: '' },
    });
    expect(classifyWsFrame({ type: 'delete.failed', payload: { kind: 'vod', id: 5 } })).toBeNull();
    expect(
      classifyWsFrame({ type: 'delete.failed', payload: { kind: 'clip', id: '5' } }),
    ).toBeNull();
  });

  it('ignores unknown types and malformed envelopes', () => {
    expect(classifyWsFrame({ type: 'something.new', payload: {} })).toBeNull();
    expect(classifyWsFrame({ payload: {} })).toBeNull();
    expect(classifyWsFrame(null)).toBeNull();
    expect(classifyWsFrame('nope')).toBeNull();
  });
});
