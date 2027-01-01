import type { Settings, StorageUsage } from '../../../api/client';
import { clampCapGb, fmtSize } from './settings-helpers';

// The settings that decide how much the library may hold, and what counts toward it.
export type StorageSetup = Pick<Settings, 'videoDir' | 'retentionCapGb' | 'storageLocations'>;

const BYTES_PER_GB = 1024 ** 3;

// Windows paths compare without case, and a folder may be typed with a slash at its end.
function comparable(path: string): string {
  return path.trim().replace(/\//g, '\\').replace(/\\+$/, '').toLowerCase();
}

function isInside(path: string, folder: string): boolean {
  const inner = comparable(path);
  const outer = comparable(folder);
  return inner === outer || inner.startsWith(`${outer}\\`);
}

function foldersOf(setup: StorageSetup): string[] {
  return [setup.videoDir, ...setup.storageLocations.map((location) => location.path)];
}

// The folders a save would add. Their drives aren't in the usage unless it is asked for them.
export function newFolders(saved: StorageSetup, next: StorageSetup): string[] {
  const known = foldersOf(saved).map(comparable);
  return foldersOf(next)
    .map((folder) => folder.trim())
    .filter((folder) => !known.includes(comparable(folder)));
}

function movesVideoFolder(saved: StorageSetup, next: StorageSetup): boolean {
  return comparable(next.videoDir) !== comparable(saved.videoDir);
}

// Whether a save changes anything here at all. One that doesn't has nothing to ask about.
export function changesStorage(saved: StorageSetup, next: StorageSetup): boolean {
  return (
    movesVideoFolder(saved, next) ||
    next.retentionCapGb !== saved.retentionCapGb ||
    JSON.stringify(next.storageLocations) !== JSON.stringify(saved.storageLocations)
  );
}

// The size of the drive a folder is on, or null when the usage doesn't say.
function driveSize(path: string, usage: StorageUsage): number | null {
  const row = [...usage.drives, ...usage.folders].find(
    (drive) => comparable(drive.path) === comparable(path),
  );
  return row?.totalBytes ?? null;
}

// About how many bytes of recordings the sweeper would delete under these settings. It counts what the
// sweeper counts (internal/retention): an archive drive that isn't in the settings or is unplugged adds
// neither its files nor its cap, one added back brings its files along, a former video folder still
// counts, and a cap larger than its drive is the drive's size. A new folder on a drive whose size
// isn't known counts at its whole cap, or at nothing when `unknownDrives` is 'left out'.
function sweptBytes(
  setup: StorageSetup,
  usage: StorageUsage,
  unknownDrives: 'counted' | 'left out',
): number {
  const inUse = (path: string): boolean =>
    foldersOf(setup).some((folder) => isInside(path, folder));

  let stored = usage.totalBytes;
  let unstarred = usage.totalBytes - usage.starredBytes;
  for (const drive of usage.drives) {
    const removed = drive.role === 'archive' && !inUse(drive.path);
    if (!removed && drive.totalBytes !== null) continue;
    stored -= drive.usedBytes;
    unstarred -= drive.usedBytes - drive.starredBytes;
  }
  for (const folder of usage.retired) {
    if (!inUse(folder.path)) continue;
    stored += folder.usedBytes;
    unstarred += folder.usedBytes - folder.starredBytes;
  }

  const allowedOn = (path: string, capGb: number): number => {
    const unplugged = usage.drives.some(
      (drive) =>
        drive.role === 'archive' &&
        drive.totalBytes === null &&
        comparable(drive.path) === comparable(path),
    );
    if (unplugged) return 0;
    const cap = clampCapGb(capGb) * BYTES_PER_GB;
    const size = driveSize(path, usage);
    if (size !== null) return Math.min(cap, size);
    return unknownDrives === 'counted' ? cap : 0;
  };
  const allowed = setup.storageLocations.reduce(
    (sum, location) => sum + allowedOn(location.path, location.capGb),
    allowedOn(setup.videoDir, setup.retentionCapGb),
  );
  return Math.max(0, Math.min(stored - allowed, unstarred));
}

function lowersACap(saved: StorageSetup, next: StorageSetup): boolean {
  return (
    next.retentionCapGb < saved.retentionCapGb ||
    next.storageLocations.some((location) =>
      saved.storageLocations.some(
        (before) =>
          comparable(before.path) === comparable(location.path) && location.capGb < before.capGb,
      ),
    )
  );
}

// What to ask before a save that has the sweeper delete recordings it would otherwise keep, or null
// for a save that doesn't. The sweeper runs within two minutes and what it deletes is gone for good.
// The amount is left out when the usage can't say: it wasn't read, or the new settings only hold the
// library if a drive of unknown size does.
export function saveLossWarning(
  saved: StorageSetup,
  next: StorageSetup,
  usage: StorageUsage | null,
): string | null {
  const risk = 'Saving may permanently delete unstarred recordings.';
  let unsure: string | null = null;
  if (lowersACap(saved, next)) {
    unsure = `This lowers the space your recordings may take. ${risk}`;
  } else if (movesVideoFolder(saved, next)) {
    unsure = `The new output folder may have less space for your recordings. ${risk}`;
  }
  if (usage === null) return unsure;

  const swept = sweptBytes(next, usage, 'counted');
  if (swept > sweptBytes(saved, usage, 'counted')) {
    return `Saving will permanently delete about ${fmtSize(Math.max(swept, BYTES_PER_GB))} of unstarred recordings.`;
  }
  const more = sweptBytes(next, usage, 'left out') > sweptBytes(saved, usage, 'left out');
  return more ? unsure : null;
}
