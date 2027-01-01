import { describe, expect, it } from 'vitest';
import type { DriveUsage, StorageLocation, StorageUsage } from '../../../api/client';
import { changesStorage, newFolders, saveLossWarning, type StorageSetup } from './save-loss';

const GB = 1024 ** 3;
const VIDEO = 'C:\\Videos';
const ARCHIVE = 'D:\\archive';

function setup(retentionCapGb: number, archives: Record<string, number> = {}): StorageSetup {
  const storageLocations = Object.entries(archives).map(([path, capGb]): StorageLocation => ({
    id: path,
    path,
    capGb,
  }));
  return { videoDir: VIDEO, retentionCapGb, storageLocations };
}

// A drive holding usedGb, starredGb of it starred, on a disk of totalGb (null for one that is
// unplugged).
function drive(
  path: string,
  usedGb: number,
  totalGb: number | null = 1000,
  starredGb = 0,
): DriveUsage {
  return {
    role: path === VIDEO ? 'active' : 'archive',
    path,
    capBytes: 0,
    usedBytes: usedGb * GB,
    starredBytes: starredGb * GB,
    freeBytes: totalGb === null ? null : (totalGb - usedGb) * GB,
    totalBytes: totalGb === null ? null : totalGb * GB,
  };
}

function usage(drives: DriveUsage[], over: Partial<StorageUsage> = {}): StorageUsage {
  const totalBytes = drives.reduce((sum, d) => sum + d.usedBytes, 0);
  const starredBytes = drives.reduce((sum, d) => sum + d.starredBytes, 0);
  return { drives, retired: [], folders: [], totalBytes, starredBytes, ...over };
}

// A removed archive drive, or the size of a new folder's drive.
function retired(usedGb: number, starredGb = 0): StorageUsage['retired'] {
  return [{ path: ARCHIVE, usedBytes: usedGb * GB, starredBytes: starredGb * GB }];
}
function folder(path: string, totalGb: number | null): StorageUsage['folders'] {
  return [{ path, totalBytes: totalGb === null ? null : totalGb * GB }];
}

const loses = (size: string): string =>
  `Saving will permanently delete about ${size} of unstarred recordings.`;
const UNSURE =
  'This lowers the space your recordings may take. Saving may permanently delete unstarred recordings.';

const UNSURE_MOVE =
  'The new output folder may have less space for your recordings. Saving may permanently delete unstarred recordings.';

describe('newFolders', () => {
  it('lists the folders the saved settings do not have', () => {
    const saved = setup(50, { [ARCHIVE]: 500 });
    const next = {
      ...setup(50, { 'd:/Archive/': 400, 'F:\\more': 100 }),
      videoDir: ' E:\\Videos ',
    };
    expect(newFolders(saved, next)).toEqual(['E:\\Videos', 'F:\\more']);
    expect(newFolders(saved, setup(30))).toEqual([]);
  });
});

describe('changesStorage', () => {
  it('sees a changed folder, cap or archive drive, and nothing else', () => {
    const saved = setup(50, { [ARCHIVE]: 500 });
    expect(changesStorage(saved, setup(50, { [ARCHIVE]: 500 }))).toBe(false);
    expect(changesStorage(saved, setup(40, { [ARCHIVE]: 500 }))).toBe(true);
    expect(changesStorage(saved, setup(50, { [ARCHIVE]: 400 }))).toBe(true);
    expect(changesStorage(saved, setup(50))).toBe(true);
    expect(changesStorage(saved, { ...saved, videoDir: 'E:\\Videos' })).toBe(true);
  });
});

describe('saveLossWarning', () => {
  it('says how much a lower cap deletes', () => {
    const stored = usage([drive(VIDEO, 280)]);
    expect(saveLossWarning(setup(300), setup(30), stored)).toBe(loses('250 GB'));
  });

  it('is quiet when everything stored still fits, or the cap goes up', () => {
    const stored = usage([drive(VIDEO, 280)]);
    expect(saveLossWarning(setup(300), setup(280), stored)).toBeNull();
    expect(saveLossWarning(setup(300), setup(500), stored)).toBeNull();
  });

  it('is quiet when the library was over its caps anyway and the save changes nothing there', () => {
    const stored = usage([drive(VIDEO, 280)]);
    expect(saveLossWarning(setup(200), setup(200), stored)).toBeNull();
    expect(saveLossWarning(setup(200), setup(250), stored)).toBeNull();
  });

  it('never counts starred recordings as deleted', () => {
    const stored = usage([drive(VIDEO, 280, 1000, 270)]);
    expect(saveLossWarning(setup(300), setup(30), stored)).toBe(loses('10 GB'));
    const allStarred = usage([drive(VIDEO, 280, 1000, 280)]);
    expect(saveLossWarning(setup(300), setup(30), allStarred)).toBeNull();
  });

  it('never says that about 0 GB goes', () => {
    const stored = usage([drive(VIDEO, 30.1)]);
    expect(saveLossWarning(setup(50), setup(30), stored)).toBe(loses('1 GB'));
  });

  it('counts the caps of all drives together', () => {
    const stored = usage([drive(VIDEO, 50), drive(ARCHIVE, 400)]);
    const saved = setup(50, { [ARCHIVE]: 500 });
    expect(saveLossWarning(saved, setup(50, { [ARCHIVE]: 100 }), stored)).toBe(loses('300 GB'));
  });

  it('takes a cap larger than its drive as the drive', () => {
    const stored = usage([drive(VIDEO, 50), drive(ARCHIVE, 90, 100)]);
    const saved = setup(200, { [ARCHIVE]: 5000 });
    expect(saveLossWarning(saved, setup(10, { [ARCHIVE]: 5000 }), stored)).toBe(loses('30 GB'));
  });

  it('is quiet when an archive drive is removed, since its recordings are left alone', () => {
    const stored = usage([drive(VIDEO, 50), drive(ARCHIVE, 400)]);
    expect(saveLossWarning(setup(50, { [ARCHIVE]: 500 }), setup(50), stored)).toBeNull();
  });

  it('warns when removing a drive leaves the recording drive over its cap', () => {
    const stored = usage([drive(VIDEO, 80), drive(ARCHIVE, 400)]);
    expect(saveLossWarning(setup(50, { [ARCHIVE]: 500 }), setup(50), stored)).toBe(loses('30 GB'));
  });

  it('warns when a removed drive comes back with a cap below what it holds', () => {
    const stored = usage([drive(VIDEO, 50)], { retired: retired(900) });
    expect(saveLossWarning(setup(50), setup(50, { 'd:/Archive/': 500 }), stored)).toBe(
      loses('400 GB'),
    );
    expect(saveLossWarning(setup(50), setup(50, { [ARCHIVE]: 900 }), stored)).toBeNull();
    expect(saveLossWarning(setup(50), setup(50, { 'D:\\archive-2': 500 }), stored)).toBeNull();
  });

  it('leaves the starred recordings of a drive that comes back out of the amount', () => {
    const back = setup(50, { [ARCHIVE]: 100 });
    const some = usage([drive(VIDEO, 0)], { retired: retired(400, 300) });
    expect(saveLossWarning(setup(50), back, some)).toBe(loses('100 GB'));
    const all = usage([drive(VIDEO, 0)], { retired: retired(400, 400) });
    expect(saveLossWarning(setup(50), back, all)).toBeNull();
  });

  it('counts only what can still be deleted once a drive is removed or unplugged', () => {
    // 80 GB over a 50 GB cap, but just 10 of the 80 aren't starred.
    const removed = usage([drive(VIDEO, 80, 1000, 70), drive(ARCHIVE, 400)]);
    expect(saveLossWarning(setup(50, { [ARCHIVE]: 500 }), setup(50), removed)).toBe(loses('10 GB'));
    const unplugged = usage([drive(VIDEO, 80, 1000, 70), drive(ARCHIVE, 400, null)]);
    const saved = setup(100, { [ARCHIVE]: 500 });
    expect(saveLossWarning(saved, setup(50, { [ARCHIVE]: 500 }), unplugged)).toBe(loses('10 GB'));
  });

  it('leaves an unplugged archive drive out, files and cap, as the sweeper does', () => {
    const stored = usage([drive(VIDEO, 45), drive(ARCHIVE, 10, null)]);
    const saved = setup(50, { [ARCHIVE]: 500 });
    expect(saveLossWarning(saved, setup(30, { [ARCHIVE]: 500 }), stored)).toBe(loses('15 GB'));
  });

  describe('when the video folder moves, since the old one still counts', () => {
    const moved = { ...setup(300), videoDir: 'E:\\Videos' };
    const stored = (totalGb: number | null): StorageUsage =>
      usage([drive(VIDEO, 200)], { folders: folder('E:\\Videos', totalGb) });

    it('warns when the new drive is too small for what is stored', () => {
      expect(saveLossWarning(setup(300), moved, stored(100))).toBe(loses('100 GB'));
    });

    it('is quiet when the new drive holds it all', () => {
      expect(saveLossWarning(setup(300), moved, stored(2000))).toBeNull();
      expect(saveLossWarning(setup(300), moved, stored(200))).toBeNull();
    });

    it('leaves the amount out when the size of the new drive is unknown', () => {
      expect(saveLossWarning(setup(300), moved, stored(null))).toBe(UNSURE_MOVE);
      expect(saveLossWarning(setup(300), moved, null)).toBe(UNSURE_MOVE);
      // Nothing it could delete, so nothing is asked.
      const starred = usage([drive(VIDEO, 200, 1000, 200)]);
      expect(saveLossWarning(setup(300), moved, starred)).toBeNull();
    });
  });

  it('takes the cap of a new archive drive as its drive when that is smaller', () => {
    const stored = usage([drive(VIDEO, 280)], { folders: folder('E:\\new', 100) });
    expect(saveLossWarning(setup(300), setup(50, { 'E:\\new': 500 }), stored)).toBe(
      loses('130 GB'),
    );
  });

  it('leaves the amount out when it hangs on a new drive of unknown size', () => {
    const stored = usage([drive(VIDEO, 280)]);
    expect(saveLossWarning(setup(300), setup(50, { 'E:\\new': 500 }), stored)).toBe(UNSURE);
    // Nothing is lowered, so nothing is asked.
    expect(saveLossWarning(setup(300), setup(300, { 'E:\\new': 500 }), stored)).toBeNull();
  });

  it('leaves the amount out when the usage is unknown and a cap goes down', () => {
    expect(saveLossWarning(setup(300), setup(30), null)).toBe(UNSURE);
    const archives = setup(50, { [ARCHIVE]: 500 });
    expect(saveLossWarning(archives, setup(50, { [ARCHIVE]: 400 }), null)).toBe(UNSURE);
    expect(saveLossWarning(setup(300), setup(400), null)).toBeNull();
    expect(saveLossWarning(archives, setup(50), null)).toBeNull();
  });
});
