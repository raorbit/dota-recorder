import { describe, expect, it } from 'vitest';
import { DRY_RUN_MARKER, isDryRun } from './dry-run';
import { updateSummary } from './update-summary';

// What the shell hands a dry run's window (internal/shell's dryRunUpdateState).
const dryRunState = {
  status: 'error',
  error:
    "A dry run doesn't update itself. Quit it from the tray and start the app without --dry-run to update.",
  dryRun: true,
} as const;

describe('isDryRun', () => {
  it('marks a dry run', () => {
    expect(isDryRun(dryRunState)).toBe(true);
  });

  it("doesn't mark a run that records, or one the shell hasn't answered yet", () => {
    expect(isDryRun(null)).toBe(false);
    expect(isDryRun({ status: 'idle' })).toBe(false);
    expect(isDryRun({ status: 'error', error: 'read the release feed: HTTP 503' })).toBe(false);
  });

  it('says it is not recording and what to do', () => {
    expect(DRY_RUN_MARKER).toContain('not recording');
    expect(DRY_RUN_MARKER).toContain('Quit from the tray');
  });
});

describe('the update card in a dry run', () => {
  it('says there are no updates rather than that a check failed', () => {
    const summary = updateSummary(dryRunState, true);
    expect(summary.title).toBe('No updates in a dry run');
    expect(summary.desc).toBe(dryRunState.error);
  });
});
