// The Settings update card's title and description for an update snapshot. Kept React-free so it
// unit-tests in plain Node (see update-summary.test.ts).
import type { UpdateState } from '../api/bridge-contract';

// Map an update snapshot to the status card's title + description. `autoOn` disambiguates the
// 'available' state, which persists without a download in two cases: auto-update is off (manual
// "Check now" found one) or the download is deferred because a match is recording.
export function updateSummary(
  u: UpdateState | null,
  autoOn: boolean,
): { title: string; desc: string } {
  // A dry run has no updater: its state only says why, as an error, which is no failed check.
  if (u?.dryRun === true) {
    return {
      title: 'No updates in a dry run',
      desc: u.error ?? "A dry run doesn't update itself.",
    };
  }
  switch (u?.status) {
    case 'checking':
      return { title: 'Checking for updates…', desc: 'Looking for a newer version.' };
    case 'available':
      return {
        title: `Update available — v${u.version ?? ''}`,
        desc: u.recording
          ? "The download will start once you're not recording."
          : u.unreachable
            ? 'The download will start once the recorder is responding again.'
            : autoOn
              ? 'Starting download…'
              : 'Turn on Automatic updates to download and install it.',
      };
    case 'downloading':
      return {
        title: `Downloading update… ${u.percent ?? 0}%`,
        desc: 'You can keep using the app.',
      };
    case 'downloaded':
      // A downloaded update carries an error only when its installer wouldn't start. It stays
      // installable by hand, but won't install on its own, so the usual wording would mislead.
      if (u.error) {
        return { title: `Update couldn't install — v${u.version ?? ''}`, desc: u.error };
      }
      return {
        title: `Update ready — v${u.version ?? ''}`,
        desc: autoOn
          ? 'Restart to finish installing, or leave it: it installs on its own once the app has sat idle in the tray for a while.'
          : 'Restart to finish installing.',
      };
    case 'error':
      return { title: 'Update check failed', desc: u.error ?? 'Something went wrong.' };
    case 'not-available':
      return { title: 'Up to date', desc: "You're on the latest version." };
    case 'idle':
    default:
      // Before the first check completes (and all session, if auto-update is off) — don't claim
      // "up to date" without having actually checked.
      return { title: 'Not checked yet', desc: 'No update check has completed yet.' };
  }
}
