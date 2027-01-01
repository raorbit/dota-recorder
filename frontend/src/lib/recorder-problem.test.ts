import { describe, expect, it } from 'vitest';
import { problemCard } from './recorder-problem';

describe('problemCard', () => {
  it.each([
    ['obsSetupFailed', 'drive C has free space'],
    ['obsNotConnected', 'antivirus'],
    ['obsNotReady', 'audio sources'],
    ['obsNotRendering', 'Restart your PC'],
    ['obsStartFailed', 'recordings folder'],
    // A newer core's reason still says that the match is being missed.
    ['somethingNew', 'start it again'],
  ])('says the match is not being recorded and what to do about %s', (reason, advice) => {
    const card = problemCard({ reason, matchId: 111 });
    expect(card.text).toBe('Not recording');
    expect(card.detail).toContain(advice);
    expect(card.needsSetup).toBe(false);
  });

  it('sends the user to setup when Dota sends nothing', () => {
    const card = problemCard({ reason: 'noMatchData', matchId: null });
    expect(card.text).toBe('No match data');
    expect(card.detail).toContain('setup');
    expect(card.needsSetup).toBe(true);
  });
});
