import {
  BUILTIN_DESKTOP_ID,
  BUILTIN_MICROPHONE_ID,
  type AudioSource,
  type AudioSourceKind,
  type DriveUsage,
  type StorageUsage,
} from '../../../api/client';

// Save-lifecycle union shared by the container (which owns the state) and the
// sections that reset it to 'idle' on edit — one declaration so the prop
// contracts can never drift apart. 'confirm' is a save that would delete recordings, waiting for a
// second click; as with the others, any edit takes it back to 'idle'.
export type SaveState = 'idle' | 'confirm' | 'saving' | 'saved' | 'error';

export interface SelectOption {
  readonly value: string;
  readonly label: string;
}

// A stored value outside the preset list (an ultrawide resolution, a legacy quality/format
// token) must survive a save untouched, so it's shown as a leading option rather than
// dropped. A blank stored value labels as an em dash. Returns the presets as-is once the
// stored value is already one of them.
export function withStoredOption(
  presets: ReadonlyArray<SelectOption>,
  value: string,
): ReadonlyArray<SelectOption> {
  if (presets.some((p) => p.value === value)) return presets;
  return [{ value, label: value || '—' }, ...presets];
}

// The audio kinds whose options the mixer's pickers need: applications, which can always be added,
// and the kind of every other row with a picker. Listing output or input devices makes OBS open the
// default one for a moment, so the built-in Microphone and Desktop rows, which have no picker, don't
// ask for it.
export function pickerKinds(sources: readonly AudioSource[]): AudioSourceKind[] {
  const kinds = new Set<AudioSourceKind>(['application']);
  for (const source of sources) {
    if (source.id === BUILTIN_MICROPHONE_ID || source.id === BUILTIN_DESKTOP_ID) continue;
    kinds.add(source.kind);
  }
  return [...kinds];
}

// Resolution presets offered in the dropdown. A stored value outside this list
// (e.g. an ultrawide) is preserved and shown as an extra leading option.
export const RES_PRESETS: ReadonlyArray<{ readonly value: string; readonly label: string }> = [
  { value: '1280x720', label: '1280 × 720 (720p)' },
  { value: '1920x1080', label: '1920 × 1080 (1080p)' },
  { value: '2560x1440', label: '2560 × 1440 (1440p)' },
  { value: '3840x2160', label: '3840 × 2160 (4K)' },
];

// The core auto-probes a hardware encoder and writes back a short OBS token; map
// it to a human label. Unknown tokens fall through to the raw value.
export const ENCODER_LABELS: Record<string, string> = {
  nvenc: 'NVIDIA NVENC (H.264)',
  amd: 'AMD AMF (H.264)',
  qsv: 'Intel QuickSync (H.264)',
  x264: 'x264 (software)',
};

// The fps/quality/format value sets below mirror the server-side allow-lists in
// SettingsController.ALLOWED_* — keep them in sync (the core 400s a value outside its set).
//
// Frame-rate presets. OBS "Common FPS" integers only (FPSType stays 0); 120/144 would
// need FPSType=1 and fractional rates (29.97) need a String, so the int field is
// restricted to 30/60.
export const FPS_PRESETS: ReadonlyArray<{ readonly value: number; readonly label: string }> = [
  { value: 30, label: '30 fps' },
  { value: 60, label: '60 fps' },
];

// OBS RecQuality tokens (case-sensitive). "Small" and "Lossless" are tolerated if already stored
// but omitted from the picker. OBS records Lossless as an AVI whatever the format says, which the
// in-app player can't decode, and one match can be larger than the default cap. A stored value
// outside this list is preserved as a leading option.
export const QUALITY_PRESETS: ReadonlyArray<{ readonly value: string; readonly label: string }> = [
  { value: 'Stream', label: 'Stream (smaller files)' },
  { value: 'HQ', label: 'High quality' },
];

// OBS RecFormat2 containers. Restricted to the MP4 variants the in-app Chromium <video> can decode
// for jump-to-moment playback: mkv/mov record fine but won't preview in-app (no Matroska demuxer,
// flaky MOV), which silently breaks the headline feature. Both options here are crash-safe; plain
// `mp4` is omitted (unfinalized-file corruption risk on crash). Out-of-list stored value preserved.
export const FORMAT_PRESETS: ReadonlyArray<{ readonly value: string; readonly label: string }> = [
  { value: 'hybrid_mp4', label: 'MP4 (hybrid)' },
  { value: 'fragmented_mp4', label: 'MP4 (fragmented)' },
];

// Floor for any drive cap (GB). Within the bounds caps are free-form numbers; a cap past the
// drive's real capacity is allowed and only surfaces as a warning.
export const CAP_MIN_GB = 10;

// Ceiling for any drive cap (GB): 0.1.x's Java int limit, which the core enforces with a 400 so
// the settings file stays readable by 0.1.x. A huge number typed to mean "unlimited" clamps here.
export const CAP_MAX_GB = 2_147_483_647;

// Bounds for the auto-clip padding (seconds). The core CLAMPS values outside this range
// to [1,60] (it does not 400); we also clamp client-side on blur/save so the field shows
// the value that will actually take effect (a cleared field reads as 0).
export const PADDING_MIN_S = 1;
export const PADDING_MAX_S = 60;

// What is wrong with a cap field's value, or null when it can be saved. A cleared field reads as 0,
// and someone who types 0 may mean "no limit", so a cap below the floor is never turned into the
// floor: that would have the sweeper delete the library down to it.
export function capError(value: number): string | null {
  return value >= CAP_MIN_GB ? null : `Enter a cap of at least ${CAP_MIN_GB} GB.`;
}

// Coerce a cap that capError lets through into the integer the backend accepts: a fraction is
// rounded and anything past the ceiling clamps down to it. Used both to reflect the value back into
// the field (onBlur) and to sanitize what we PUT.
export function clampCapGb(value: number): number {
  return Math.min(Math.round(value), CAP_MAX_GB);
}

// Coerce the padding field's raw value into the bounded integer the backend accepts:
// blank/NaN/<1 snaps up to PADDING_MIN_S, anything past PADDING_MAX_S clamps down, and
// fractions are rounded. Used to reflect a sane value back (onBlur) and sanitize the PUT.
export function clampPadding(value: number): number {
  if (!Number.isFinite(value) || value < PADDING_MIN_S) return PADDING_MIN_S;
  return Math.min(Math.round(value), PADDING_MAX_S);
}

// Human-readable size from a byte count (null -> em dash). TB once past 1024 GB.
export function fmtSize(bytes: number | null | undefined): string {
  if (bytes === null || bytes === undefined) return '—';
  const gb = bytes / 1024 ** 3;
  return gb >= 1024 ? `${(gb / 1024).toFixed(1)} TB` : `${Math.round(gb)} GB`;
}

// The space the caps allow recordings in all: the recording drive's cap plus every archive drive's,
// as last saved. A cap larger than its drive counts as the drive's size, since that is all it can
// hold (a huge cap typed to mean "unlimited" would otherwise swamp the sum). Null when no drive has
// a cap to report, so the caller can leave the figure out.
export function allowedBytes(drives: readonly DriveUsage[]): number | null {
  let total = 0;
  for (const drive of drives) {
    if (!Number.isFinite(drive.capBytes) || drive.capBytes <= 0) continue;
    total +=
      drive.totalBytes !== null && drive.totalBytes > 0
        ? Math.min(drive.capBytes, drive.totalBytes)
        : drive.capBytes;
  }
  return total > 0 ? total : null;
}

// Past this many GB a size reads better in TB.
const GB_READABLE_BELOW = 10_000;

// Two sizes meant to be read side by side (space used and space allowed), in ONE unit: whole GB, the
// unit the caps are typed in, with thousands separators ("518 GB" beside "1,200 GB"), or TB to one
// decimal once the larger passes 10,000 GB. fmtSize on each would print them in different units.
export function fmtSizesTogether(a: number, b: number): [string, string] {
  const gb = (bytes: number): number => bytes / 1024 ** 3;
  if (Math.max(gb(a), gb(b)) >= GB_READABLE_BELOW) {
    const tb = (bytes: number): string => `${(gb(bytes) / 1024).toFixed(1)} TB`;
    return [tb(a), tb(b)];
  }
  const whole = (bytes: number): string => `${Math.round(gb(bytes)).toLocaleString('en-US')} GB`;
  return [whole(a), whole(b)];
}

// The Storage card's summary line: how much the library holds, out of how much the caps allow, and
// how much of it is starred. Without a cap to compare with it says only what is stored.
export function storageSummary(usage: StorageUsage): string {
  const starred = `${fmtSize(usage.starredBytes)} starred (never auto-deleted).`;
  const allowed = allowedBytes(usage.drives);
  if (allowed === null) {
    return `Storing ${fmtSize(usage.totalBytes)} of recordings across all drives — ${starred}`;
  }
  const [used, max] = fmtSizesTogether(usage.totalBytes, allowed);
  return `Storing ${used} of recordings out of the ${max} allowed across all drives — ${starred}`;
}

// True when a configured cap can't be reached because the drive is too small: the cap
// exceeds what's physically attainable for our VODs (bytes we already store there + free
// space). Only meaningful once the drive has been saved and stat'd (freeBytes known).
export function capExceedsDrive(capGb: number, usage: DriveUsage | undefined): boolean {
  if (!usage || usage.freeBytes === null) return false;
  const reachableBytes = usage.usedBytes + usage.freeBytes;
  return capGb * 1024 ** 3 > reachableBytes;
}
