// The dry-run marker in the window's status card. A dry run (dotarec.exe --dry-run) watches matches
// without ever starting OBS, and a later plain launch only brings its window up, so the window has to
// say it isn't recording where the user looks first, not only in Settings. Kept React-free so it
// unit-tests in plain Node (see dry-run.test.ts).
import type { UpdateState } from '../api/bridge-contract';

export const DRY_RUN_MARKER =
  'Dry run: watching matches, not recording them. Quit from the tray and start the app again to record.';

// The shell hands a dry run's window its mode in the update state, the one thing it reads from the
// shell at start-up whatever the mode.
export function isDryRun(update: UpdateState | null): boolean {
  return update?.dryRun === true;
}
