import { useEffect, useState } from 'react';
import { useLibraryStore, type Bucket } from '../store/library';
import { BUCKET_LABELS } from '../store/buckets';
import { stopRecording, type BucketCounts, type Status } from '../api/client';
import { DRY_RUN_MARKER, isDryRun } from '../lib/dry-run';
import { problemCard } from '../lib/recorder-problem';
import './sidebar.css';

export type SettingsTab = 'recording' | 'gsi' | 'general';

interface SidebarProps {
  // Which top-level view is showing, so the SETTINGS group can mark its active
  // item and the RECORDINGS group can clear its highlight when in settings.
  readonly view: 'library' | 'settings';
  readonly settingsTab: SettingsTab;
  readonly onOpenSettings: (tab: SettingsTab) => void;
  readonly onOpenLibrary: () => void;
}

interface BucketDef {
  readonly key: Bucket;
  readonly label: string;
  // 'accent' badges sit on the red pill (the primary bucket); 'gold' on the gold
  // pill (Clips); 'plain' on the muted dark pill. Mirrors the mockup.
  readonly badge: 'accent' | 'gold' | 'plain';
  // Shown only once the backend reports a non-zero count, so a library with none doesn't advertise
  // an empty section (mirroring the Unsorted bucket).
  readonly optional?: boolean;
}

// The two prominent buckets (Ranked active style + Unranked) and the compact
// rows below them, in the mockup's order. Labels come from BUCKET_LABELS (the same map
// bucketLabelOf uses for the MODE column + search) so a rename lands in one place.
const PRIMARY_BUCKETS: readonly BucketDef[] = [
  { key: 'ranked', label: BUCKET_LABELS.ranked, badge: 'accent' },
  { key: 'unranked', label: BUCKET_LABELS.unranked, badge: 'plain' },
];

const SECONDARY_BUCKETS: readonly BucketDef[] = [
  { key: 'turbo', label: BUCKET_LABELS.turbo, badge: 'plain' },
  { key: 'abilityDraft', label: BUCKET_LABELS.abilityDraft, badge: 'plain' },
  // Midway games only exist while a seasonal event runs, so the tab appears with the first one.
  { key: 'event', label: BUCKET_LABELS.event, badge: 'plain', optional: true },
  // Clips is a permanent tab: always shown (even at 0 clips) so saved clips always have a
  // visible home. Populated from the clips table (count = ClipRepository total); opening it
  // lists every saved clip (see MatchTable's ClipTable). Gold badge, like the mockup.
  { key: 'clips', label: BUCKET_LABELS.clips, badge: 'gold' },
  // Manual has no creation UI yet, so it stays gated until a manual recording exists.
  { key: 'manual', label: BUCKET_LABELS.manual, badge: 'plain', optional: true },
];

function countFor(counts: BucketCounts, key: Bucket): number {
  return counts[key];
}

// Derives the status card's label + state from the live Status. A problem that keeps matches from
// being recorded comes first: neither a green feed nor an older recording OBS won't let go of may
// hide it. Then recording (red pulse); else GSI connectivity drives green/idle; null means the
// core/socket is not yet reporting.
function deriveStatus(status: Status | null): {
  readonly title: string;
  readonly text: string;
  readonly state: 'unknown' | 'idle' | 'watching' | 'recording' | 'problem';
} {
  if (status === null) {
    return { title: 'RECORDER', text: 'connecting…', state: 'unknown' };
  }
  if (status.snapshot.problem) {
    return { title: 'RECORDER', text: problemCard(status.snapshot.problem).text, state: 'problem' };
  }
  if (status.recording) {
    return { title: 'RECORDER', text: 'Recording · live', state: 'recording' };
  }
  if (status.gsiConnected) {
    return { title: 'RECORDER', text: 'Watching · GSI ok', state: 'watching' };
  }
  return { title: 'RECORDER', text: 'Idle · no GSI', state: 'idle' };
}

export function Sidebar({
  view,
  settingsTab,
  onOpenSettings,
  onOpenLibrary,
}: SidebarProps): React.JSX.Element {
  const counts = useLibraryStore((s) => s.counts);
  const activeBucket = useLibraryStore((s) => s.bucket);
  const status = useLibraryStore((s) => s.status);
  const setBucket = useLibraryStore((s) => s.setBucket);
  // An update that's downloaded and waiting to install lights an accent dot on the version pill.
  const updateReady = useLibraryStore((s) => s.update?.status === 'downloaded');
  // A dry run never records, and a later plain launch only brings its window up.
  const dryRun = useLibraryStore((s) => isDryRun(s.update));

  const card = deriveStatus(status);
  const recording = status?.recording === true;
  const problem = status?.snapshot.problem ? problemCard(status.snapshot.problem) : null;

  // Manual stop: a two-click confirm guards against an accidental click cutting a live
  // match in half. First click arms ("Confirm stop?"); second click finalizes. The arm
  // resets whenever recording ends (here, or via the normal POST_GAME/watchdog path).
  const [confirming, setConfirming] = useState(false);
  const [stopping, setStopping] = useState(false);
  const [stopError, setStopError] = useState<string | null>(null);

  useEffect(() => {
    if (!recording) {
      setConfirming(false);
      setStopError(null);
    }
  }, [recording]);

  const onStopClick = (): void => {
    if (!confirming) {
      setConfirming(true);
      return;
    }
    setConfirming(false);
    setStopping(true);
    setStopError(null);
    // On success the next status frame (the core pushes one right after finalize) flips the
    // card off 'recording', which unmounts this button. On failure, surface the message and
    // leave the button so the user can retry.
    stopRecording()
      .catch((err: unknown) => {
        setStopError(err instanceof Error ? err.message : 'Failed to stop recording');
      })
      .finally(() => {
        setStopping(false);
      });
  };

  const selectBucket = (key: Bucket): void => {
    setBucket(key);
    onOpenLibrary();
  };

  const renderBucket = (def: BucketDef): React.JSX.Element => {
    const active = view === 'library' && activeBucket === def.key;
    const count = countFor(counts, def.key);
    return (
      <button
        key={def.key}
        type="button"
        className="sb-bucket"
        data-active={active ? 'true' : 'false'}
        onClick={() => selectBucket(def.key)}
      >
        <span className="sb-diamond" data-active={active ? 'true' : 'false'} aria-hidden="true" />
        <span className="sb-bucket-label">{def.label}</span>
        <span className="sb-bucket-spacer" />
        <span className="sb-badge" data-kind={def.badge}>
          {count}
        </span>
      </button>
    );
  };

  // Pending / un-enriched recordings live under "Unsorted" — only shown when one
  // exists, so the sidebar matches the mockup against empty data but still gives
  // un-enriched rows a home (they are NEVER defaulted into Ranked).
  const showUnsorted = counts.unsorted > 0;

  const settingsItems: readonly { readonly tab: SettingsTab; readonly label: string }[] = [
    { tab: 'recording', label: 'Recording' },
    { tab: 'gsi', label: 'Game State Integration' },
    { tab: 'general', label: 'General' },
  ];

  return (
    <aside className="sidebar">
      <div className="sb-status" data-state={card.state}>
        <div className="sb-status-row">
          <span className="sb-status-title">{card.title}</span>
          {card.state === 'recording' && <span className="sb-recpulse" aria-hidden="true" />}
        </div>
        <div className="sb-status-text" data-state={card.state}>
          {card.text}
        </div>
        {dryRun && (
          <div className="sb-status-dryrun" role="status">
            {DRY_RUN_MARKER}
          </div>
        )}
        {problem !== null && (
          <div className="sb-status-warn" role="alert">
            {problem.detail}
            {problem.needsSetup && (
              <button type="button" className="sb-setup-btn" onClick={() => onOpenSettings('gsi')}>
                Finish setup
              </button>
            )}
          </div>
        )}
        {/* Persists after the recording ends (the core keeps the flag until the next recording
            arms): during a black match the user is in fullscreen Dota and only sees the app
            afterwards, so a warning gated on 'recording' would never be seen. */}
        {status?.captureBlack === true && (
          <div className="sb-status-warn" role="alert">
            {recording
              ? '⚠ Capture looks black — the Dota window isn’t being recorded.'
              : '⚠ The last recording looked black — the Dota window wasn’t captured.'}{' '}
            If Steam or Dota runs as administrator, turn that off, then restart Steam and Dota. If
            another OBS or clip app is capturing Dota, close it.
          </div>
        )}
        {recording && (
          <div className="sb-stop-wrap">
            <button
              type="button"
              className="sb-stop-btn"
              data-confirming={confirming ? 'true' : 'false'}
              onClick={onStopClick}
              disabled={stopping}
            >
              {stopping ? 'Stopping…' : confirming ? 'Confirm stop?' : 'Stop recording'}
            </button>
            {confirming && !stopping && (
              <button type="button" className="sb-stop-cancel" onClick={() => setConfirming(false)}>
                Cancel
              </button>
            )}
            {stopError && (
              <span className="sb-stop-error" role="alert">
                {stopError}
              </span>
            )}
          </div>
        )}
      </div>

      <div className="sb-group-label">RECORDINGS</div>

      <div className="sb-primary">
        {PRIMARY_BUCKETS.map(renderBucket)}
        {showUnsorted &&
          renderBucket({ key: 'unsorted', label: BUCKET_LABELS.unsorted, badge: 'plain' })}
      </div>

      <div className="sb-secondary">
        {SECONDARY_BUCKETS.filter(
          (def) => def.optional !== true || countFor(counts, def.key) > 0,
        ).map(renderBucket)}
      </div>

      <div className="sb-group-label sb-group-label-settings">SETTINGS</div>
      <div className="sb-settings">
        {settingsItems.map((item) => (
          <button
            key={item.tab}
            type="button"
            className="sb-nav"
            data-active={view === 'settings' && settingsTab === item.tab ? 'true' : 'false'}
            onClick={() => onOpenSettings(item.tab)}
          >
            {item.label}
          </button>
        ))}
      </div>

      <div className="sb-version">
        v{__APP_VERSION__}
        {updateReady && (
          <span
            className="sb-version-dot"
            title="An update is ready — open General settings to restart and install"
            aria-label="Update ready"
          />
        )}
      </div>
    </aside>
  );
}
