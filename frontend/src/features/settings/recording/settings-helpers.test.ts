import { describe, expect, it } from 'vitest';
import {
  BUILTIN_DESKTOP_ID,
  BUILTIN_MICROPHONE_ID,
  type AudioSource,
  type AudioSourceKind,
  type DriveUsage,
  type StorageUsage,
} from '../../../api/client';
import {
  CAP_MAX_GB,
  CAP_MIN_GB,
  PADDING_MAX_S,
  PADDING_MIN_S,
  QUALITY_PRESETS,
  allowedBytes,
  capError,
  capExceedsDrive,
  clampCapGb,
  clampPadding,
  fmtSize,
  fmtSizesTogether,
  pickerKinds,
  storageSummary,
  withStoredOption,
} from './settings-helpers';

describe('capError', () => {
  it('refuses a cleared field, 0 and anything else below the floor', () => {
    for (const value of [Number(''), NaN, 0, -5, CAP_MIN_GB - 1]) {
      expect(capError(value)).toBe('Enter a cap of at least 10 GB.');
    }
  });

  it('accepts any whole number from the floor up', () => {
    for (const value of [CAP_MIN_GB, 11, 75, 256, 1024, CAP_MAX_GB + 1]) {
      expect(capError(value)).toBeNull();
    }
  });
});

describe('clampCapGb', () => {
  it('leaves a cleared field as it is, for capError to refuse', () => {
    expect(clampCapGb(Number(''))).toBe(0);
  });

  it('rounds a fractional value in range', () => {
    expect(clampCapGb(500.4)).toBe(500);
    expect(clampCapGb(500.6)).toBe(501);
  });

  it('passes an in-range integer through', () => {
    expect(clampCapGb(CAP_MIN_GB)).toBe(CAP_MIN_GB);
    expect(clampCapGb(1234)).toBe(1234);
    expect(clampCapGb(CAP_MAX_GB)).toBe(CAP_MAX_GB);
  });

  it('clamps a huge "unlimited" value down to the ceiling the core accepts', () => {
    expect(CAP_MAX_GB).toBe(2 ** 31 - 1);
    expect(clampCapGb(CAP_MAX_GB + 1)).toBe(CAP_MAX_GB);
    expect(clampCapGb(9999999999)).toBe(CAP_MAX_GB);
    expect(clampCapGb(1e300)).toBe(CAP_MAX_GB);
  });
});

describe('clampPadding', () => {
  it('snaps a blank/NaN/below-min field up to the floor', () => {
    expect(clampPadding(Number(''))).toBe(PADDING_MIN_S);
    expect(clampPadding(NaN)).toBe(PADDING_MIN_S);
    expect(clampPadding(0)).toBe(PADDING_MIN_S);
  });

  it('clamps a value past the ceiling down to the max', () => {
    expect(clampPadding(PADDING_MAX_S + 1)).toBe(PADDING_MAX_S);
    expect(clampPadding(1000)).toBe(PADDING_MAX_S);
  });

  it('rounds a fractional in-range value', () => {
    expect(clampPadding(8.4)).toBe(8);
    expect(clampPadding(8.6)).toBe(9);
  });
});

describe('fmtSize', () => {
  it('returns an em dash for null/undefined', () => {
    expect(fmtSize(null)).toBe('—');
    expect(fmtSize(undefined)).toBe('—');
  });

  it('formats byte counts as rounded GB below 1024 GB', () => {
    expect(fmtSize(50 * 1024 ** 3)).toBe('50 GB');
    expect(fmtSize(0)).toBe('0 GB');
  });

  it('switches to TB at or past 1024 GB', () => {
    expect(fmtSize(1024 * 1024 ** 3)).toBe('1.0 TB');
    expect(fmtSize(2 * 1024 ** 4)).toBe('2.0 TB');
  });
});

describe('withStoredOption', () => {
  const presets = [
    { value: '1920x1080', label: '1920 × 1080 (1080p)' },
    { value: '3840x2160', label: '3840 × 2160 (4K)' },
  ];

  it('returns the presets unchanged when the stored value is one of them', () => {
    expect(withStoredOption(presets, '1920x1080')).toBe(presets);
  });

  it('prepends a stored value outside the list, labelled with its own value', () => {
    expect(withStoredOption(presets, '2560x1080')).toEqual([
      { value: '2560x1080', label: '2560x1080' },
      ...presets,
    ]);
  });

  it('labels a blank stored value with an em dash', () => {
    expect(withStoredOption(presets, '')).toEqual([{ value: '', label: '—' }, ...presets]);
  });
});

describe('the quality picker', () => {
  const offered = (stored: string): string[] =>
    withStoredOption(QUALITY_PRESETS, stored).map((o) => o.value);

  it('does not offer Lossless, which the player cannot show', () => {
    expect(offered('Stream')).toEqual(['Stream', 'HQ']);
  });

  it('still shows a stored Lossless, so a save keeps it', () => {
    expect(offered('Lossless')).toEqual(['Lossless', 'Stream', 'HQ']);
  });
});

describe('capExceedsDrive', () => {
  const usage = (usedBytes: number, freeBytes: number | null): DriveUsage => ({
    role: 'archive',
    path: 'D:\\archive',
    capBytes: 0,
    usedBytes,
    starredBytes: 0,
    freeBytes,
    totalBytes: freeBytes === null ? null : usedBytes + freeBytes,
  });

  it('is false when usage is missing or free space is unknown', () => {
    expect(capExceedsDrive(500, undefined)).toBe(false);
    expect(capExceedsDrive(500, usage(0, null))).toBe(false);
  });

  it('is false when the cap fits within used + free bytes', () => {
    // 100 GB reachable, 100 GB cap fits exactly.
    expect(capExceedsDrive(100, usage(0, 100 * 1024 ** 3))).toBe(false);
  });

  it('is true when the cap exceeds used + free bytes', () => {
    // 100 GB reachable, 101 GB cap does not fit.
    expect(capExceedsDrive(101, usage(0, 100 * 1024 ** 3))).toBe(true);
  });
});

const GB = 1024 ** 3;

// One drive's usage row: its cap and its size (null for a drive that couldn't be read).
function drive(role: DriveUsage['role'], capGb: number, totalGb: number | null): DriveUsage {
  return {
    role,
    path: role === 'active' ? 'C:\\Videos' : 'D:\\archive',
    capBytes: capGb * GB,
    usedBytes: 0,
    starredBytes: 0,
    freeBytes: totalGb === null ? null : totalGb * GB,
    totalBytes: totalGb === null ? null : totalGb * GB,
  };
}

describe('allowedBytes', () => {
  it('adds the recording drive cap and every archive drive cap', () => {
    expect(allowedBytes([drive('active', 400, 1800), drive('archive', 800, 931)])).toBe(1200 * GB);
    expect(allowedBytes([drive('active', 50, 500)])).toBe(50 * GB);
  });

  it('counts a cap larger than its drive as the drive, since that is all it can hold', () => {
    expect(allowedBytes([drive('active', 400, 1800), drive('archive', CAP_MAX_GB, 931)])).toBe(
      (400 + 931) * GB,
    );
  });

  it('takes the cap as it is for a drive whose size is unknown', () => {
    expect(allowedBytes([drive('active', 400, 1800), drive('archive', 800, null)])).toBe(1200 * GB);
  });

  it('is null when no drive has a cap to report', () => {
    expect(allowedBytes([])).toBeNull();
    expect(allowedBytes([drive('active', 0, 500)])).toBeNull();
  });
});

describe('fmtSizesTogether', () => {
  it('prints both in whole GB with thousands separators', () => {
    expect(fmtSizesTogether(518 * GB, 1200 * GB)).toEqual(['518 GB', '1,200 GB']);
    expect(fmtSizesTogether(0, 50 * GB)).toEqual(['0 GB', '50 GB']);
    expect(fmtSizesTogether(1100.4 * GB, 1200 * GB)).toEqual(['1,100 GB', '1,200 GB']);
  });

  it('prints both in TB once the larger passes 10,000 GB', () => {
    expect(fmtSizesTogether(518 * GB, 10_240 * GB)).toEqual(['0.5 TB', '10.0 TB']);
    expect(fmtSizesTogether(12_288 * GB, 2048 * GB)).toEqual(['12.0 TB', '2.0 TB']);
  });
});

describe('storageSummary', () => {
  const usage = (drives: DriveUsage[]): StorageUsage => ({
    drives,
    retired: [],
    folders: [],
    totalBytes: 518 * GB,
    starredBytes: 52 * GB,
  });

  it('says how much is stored out of how much the caps allow', () => {
    expect(storageSummary(usage([drive('active', 400, 1800), drive('archive', 800, 931)]))).toBe(
      'Storing 518 GB of recordings out of the 1,200 GB allowed across all drives — 52 GB starred (never auto-deleted).',
    );
  });

  it('still reads right when more is stored than the caps allow', () => {
    expect(storageSummary(usage([drive('active', 400, 1800)]))).toBe(
      'Storing 518 GB of recordings out of the 400 GB allowed across all drives — 52 GB starred (never auto-deleted).',
    );
  });

  it('says only what is stored when no drive reports a cap', () => {
    expect(storageSummary(usage([]))).toBe(
      'Storing 518 GB of recordings across all drives — 52 GB starred (never auto-deleted).',
    );
  });
});

describe('pickerKinds', () => {
  const source = (id: string, kind: AudioSourceKind): AudioSource => ({
    id,
    kind,
    target: null,
    label: '',
    volume: 100,
    muted: false,
  });
  const builtins = [source(BUILTIN_MICROPHONE_ID, 'input'), source(BUILTIN_DESKTOP_ID, 'output')];

  it('leaves the devices alone when only the built-in rows use them', () => {
    expect(pickerKinds([source('dota', 'application'), ...builtins])).toEqual(['application']);
  });

  it('asks for applications with no sources at all, for the Add app button', () => {
    expect(pickerKinds([])).toEqual(['application']);
  });

  it('asks once for the kind of every other row, on or off', () => {
    const headset = { ...source('headset', 'output'), muted: true };
    expect(pickerKinds([...builtins, headset, source('speakers', 'output')])).toEqual([
      'application',
      'output',
    ]);
    expect(pickerKinds([...builtins, source('second-mic', 'input')])).toEqual([
      'application',
      'input',
    ]);
  });
});
