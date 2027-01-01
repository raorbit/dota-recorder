// Minimal typed client for the local core bridge: REST over fetch plus a
// WebSocket client with exponential-backoff reconnect.
//
// Endpoints resolve from window.dotarec when present (the app's window), falling
// back to the known loopback defaults (a plain browser).
const DEFAULT_BRIDGE_BASE = 'http://127.0.0.1:3224';
const DEFAULT_WS_URL = 'ws://127.0.0.1:3224/ws';

function bridgeBase(): string {
  return window.dotarec?.bridgeBase ?? DEFAULT_BRIDGE_BASE;
}

// The bridge requires a per-launch shared secret (see internal/bridge). window.dotarec
// carries it as `bridgeToken`; REST calls send it as a header and the WebSocket
// handshake carries it as a query param (handshakes can't set headers). A plain
// browser has no token, so the bridge refuses it.
const TOKEN_HEADER = 'X-Dotarec-Token';

function authHeaders(): Record<string, string> {
  const token = window.dotarec?.bridgeToken;
  return token ? { [TOKEN_HEADER]: token } : {};
}

// The /ws URL for a socket. One that shows delete failures says so (deleteFailures=1): the core
// keeps a delete.failed frame until such a socket takes it, and sends it the ones kept while none
// was open. The player's own socket doesn't, so the frame can't be spent on one that can't show it.
function wsUrl(showsDeleteFailures: boolean): string {
  const base = window.dotarec?.wsUrl ?? DEFAULT_WS_URL;
  const token = window.dotarec?.bridgeToken;
  const params = [
    ...(token ? [`token=${encodeURIComponent(token)}`] : []),
    ...(showsDeleteFailures ? ['deleteFailures=1'] : []),
  ];
  return params.length > 0 ? `${base}?${params.join('&')}` : base;
}

// URL the renderer drops straight into <video src> for playback + seeking.
// Points at the authed loopback streaming endpoint (GET /matches/{id}/video/stream),
// which serves the VOD bytes with HTTP Range support. A <video> element can't send
// the X-Dotarec-Token header, so — exactly like wsUrl() — the token rides the query
// string (the bridge accepts ?token= on any path).
export function videoStreamUrl(id: number): string {
  const base = `${bridgeBase()}/matches/${id}/video/stream`;
  const token = window.dotarec?.bridgeToken;
  return token ? `${base}?token=${encodeURIComponent(token)}` : base;
}

// Playback URL for a generated clip's .mp4 (GET /clips/{id}/video/stream). Mirrors
// videoStreamUrl(): a <video> element can't carry the X-Dotarec-Token header, so the
// token rides the query string (the bridge accepts ?token= on any path).
export function clipStreamUrl(clipId: number): string {
  const base = `${bridgeBase()}/clips/${clipId}/video/stream`;
  const token = window.dotarec?.bridgeToken;
  return token ? `${base}?token=${encodeURIComponent(token)}` : base;
}

// Thumbnail image URL for a clip (GET /clips/{id}/thumb). Mirrors clipStreamUrl():
// an <img src> can't carry the X-Dotarec-Token header, so the token rides the
// ?token= query param (the bridge accepts it on any path). The endpoint 404s when
// the thumbnail isn't rendered yet / the file is gone, so callers should render it
// through an <img onError> fallback.
export function clipThumbUrl(clipId: number): string {
  const base = `${bridgeBase()}/clips/${clipId}/thumb`;
  const token = window.dotarec?.bridgeToken;
  return token ? `${base}?token=${encodeURIComponent(token)}` : base;
}

export interface Health {
  readonly status: 'ok' | string;
  readonly version: string;
  readonly dbReady: boolean;
  readonly schemaVersion: number;
}

// Wire shape of a `status` frame's payload. Mirrors dev.dotarec.bridge.StatusSnapshot
// on the core; keep the two in sync.
export interface StatusSnapshot {
  readonly gsi: {
    readonly connected: boolean;
    readonly lastFrameAgoMs: number | null;
    // Whether Dota has ever sent this install a frame, in an earlier run too. Optional only for a
    // core predating it; the parser fills it in.
    readonly everReceived?: boolean;
  };
  readonly obs: {
    readonly connected: boolean;
    readonly sceneActive: boolean;
    readonly recording: boolean;
    // True when the current or most recent recording sampled black (near-zero luminance) — a
    // black-screen recording that `recording` alone can't reveal. Persists past the recording's
    // end until the next recording arms.
    readonly captureBlack: boolean;
    // Whether OBS should be running now. OBS runs on demand, so a disconnected OBS that isn't
    // wanted is on standby, not an error.
    readonly wanted: boolean;
  };
  readonly fsm: {
    readonly state: string;
    readonly activeMatchId: number | null;
  };
  // Storage health: the core's latest low-disk observation, or null while the video drive is
  // healthy. Optional only for a core predating it; the parser fills it in.
  readonly storage?: {
    readonly lowDisk: LowDiskStatus | null;
  };
  // The recordings and clips whose delete the core has accepted and not finished: queued behind its
  // storage-maintenance lock, or running. A window shows those rows as being deleted, one opened after
  // the delete was asked for too. Optional only for a core predating it; the parser fills it in.
  readonly deletes?: PendingDeletes;
  // Why nothing is being recorded, or null while nothing is wrong. Optional only for a core
  // predating it; the parser fills it in.
  readonly problem?: RecorderProblem | null;
}

// Why nothing is being recorded while something should be. All but noMatchData are about a live match
// (fsm.StartFailure and the Problem constants in internal/bridge/status.go); noMatchData is a running
// Dota that has sent nothing.
export type RecorderProblemReason =
  | 'obsSetupFailed'
  | 'obsNotConnected'
  | 'obsNotReady'
  | 'obsNotRendering'
  | 'obsStartFailed'
  | 'noMatchData';

export interface RecorderProblem {
  // A newer core may send a reason this window doesn't know.
  readonly reason: RecorderProblemReason | (string & {});
  readonly matchId: number | null;
}

export interface PendingDeletes {
  readonly matchIds: readonly number[];
  readonly clipIds: readonly number[];
}

// A low-disk observation as /status carries it: the warning fields plus the wall-clock time of the
// hourly check that made it. Seeds the banner for a window created after the `error` frame went out.
export interface LowDiskStatus extends DiskWarning {
  readonly observedAtMs: number;
}

// Flattened live status delivered to onStatus() listeners. Derived from a
// StatusSnapshot; the raw snapshot is kept under `snapshot` for fuller views.
export interface Status {
  readonly fsmState: string;
  readonly matchId: number | null;
  readonly recording: boolean;
  // True when the current or last recording sampled black — the UI warns so a black VOD is never silent.
  readonly captureBlack: boolean;
  readonly gsiConnected: boolean;
  readonly snapshot: StatusSnapshot;
}

// Every /ws frame is a typed envelope: { type, payload }. The renderer routes by
// `type` and ignores unknown types so new server event kinds don't break old clients.
interface WsEnvelope {
  readonly type: string;
  readonly payload: unknown;
}

export function toStatus(snapshot: StatusSnapshot): Status {
  return {
    fsmState: snapshot.fsm.state,
    matchId: snapshot.fsm.activeMatchId,
    recording: snapshot.obs.recording,
    captureBlack: snapshot.obs.captureBlack,
    gsiConnected: snapshot.gsi.connected,
    snapshot,
  };
}

// One audio source captured into the recording. FROZEN wire shape, serialized
// identically by the core (Java record, Jackson) and here — field names/order are
// verbatim. `id` is a stable UUID used as both the React key and the OBS input-name
// suffix (never null/empty). `kind` selects the WASAPI capture kind. `target` is the
// OBS itemValue selecting the device/process (a WASAPI device_id or the literal
// "default" for output/input; an encoded window string like "::dota2.exe" for
// application); null means "use default". `label` is display-only. `volume` is a
// 0..100 UI percent (the core maps to an OBS linear multiplier). `muted` is the
// mixer's Off: the core creates no OBS input for it.
export type AudioSourceKind = 'application' | 'output' | 'input';

export interface AudioSource {
  readonly id: string;
  readonly kind: AudioSourceKind;
  readonly target: string | null;
  readonly label: string;
  readonly volume: number;
  readonly muted: boolean;
}

// Reserved AudioSource.id values for the two always-present mixer rows (microphone +
// desktop audio). The core seeds/backfills these exact ids (see SettingsStore
// BUILTIN_MICROPHONE_ID / BUILTIN_DESKTOP_ID) and the renderer renders a source with
// one of these ids as a fixed, non-removable row. Keep the strings in sync with the core.
export const BUILTIN_MICROPHONE_ID = 'builtin-microphone';
export const BUILTIN_DESKTOP_ID = 'builtin-desktop';

// User-editable configuration mirrored from the core's config/SettingsStore.
// The OBS connection is app-managed and no longer part of this surface; only the
// recording knobs are exposed. Writes go through PUT /settings as a partial patch
// (see SettingsPatch).
// One archive storage location (a slower/larger drive). FROZEN wire shape, serialized
// identically by the core (Java record) and here. `id` is a stable UUID used as the
// React key; `path` is the absolute archive directory; `capGb` is that drive's disk
// budget in GiB. On PUT, storageLocations is a FULL-LIST REPLACE (like audioSources):
// [] = single-drive (no archives), [..] = replace the whole list.
export interface StorageLocation {
  readonly id: string;
  readonly path: string;
  readonly capGb: number;
}

export interface Settings {
  readonly resolution: string;
  readonly encoder: string;
  readonly retentionCapGb: number;
  readonly videoDir: string;
  readonly accountId: number | null;
  // Always a non-empty array from the core (a fresh install seeds one default-output
  // source). On PUT it is a FULL-LIST REPLACE: send the complete current array.
  readonly audioSources: AudioSource[];
  // Recording video controls written into the OBS profile (basic.ini) and applied on
  // the next OBS launch, mirroring `resolution`. fps is an OBS common-FPS integer
  // (30/60); quality is the OBS RecQuality token; format is the RecFormat2 container.
  readonly fps: number;
  readonly quality: string;
  readonly format: string;
  // Archive drives recordings are moved onto after recording (tiered storage). Empty =
  // single-drive: everything stays in videoDir under retentionCapGb.
  readonly storageLocations: StorageLocation[];
  // Auto-clip controls. When `autoClipOnRampage` is on, the core cuts a clip on a
  // rampage trigger; `clipPaddingSeconds` (1..60) is the lead/trail padding around a
  // clip's span. Mirrors SettingsStore.Settings.autoClipOnRampage / clipPaddingSeconds.
  readonly autoClipOnRampage: boolean;
  readonly clipPaddingSeconds: number;
  // When true the recorder also captures Hero Demo sessions (a GSI map named "hero_demo*");
  // off by default so the library only collects real matches.
  readonly recordDemoMatches: boolean;
  // When true the recorder also captures games the user only watches: replays and spectated
  // matches. Off by default, for the same reason.
  readonly recordWatchedGames: boolean;
  // Not a setting, so never sent back. With the encoder on Auto: the hardware encoder token
  // Auto picked and swapped for x264 until the core restarts, because OBS couldn't start
  // recording with it; null otherwise. Saving a different encoder drops the swap.
  readonly autoEncoderFallbackFrom: string | null;
}

// Per-drive disk usage from GET /storage/usage, used to show real free/total space and
// warn when a configured cap exceeds the drive's capacity. `role` is 'active' (the
// recording drive) or 'archive'. free/total are null when the drive can't be stat'd.
export interface DriveUsage {
  readonly role: 'active' | 'archive';
  readonly path: string;
  readonly capBytes: number;
  readonly usedBytes: number;
  readonly starredBytes: number;
  readonly freeBytes: number | null;
  readonly totalBytes: number | null;
}

// GET /storage/usage: per-drive rows plus library-wide totals. `totalBytes` is every stored file
// that counts toward the caps; `starredBytes` is the starred subset (never auto-deleted by
// retention). `retired` is the archive drives the user removed, whose files are in neither total.
// `folders` says how large the drive of each folder asked about is, null when it can't be read.
export interface StorageUsage {
  readonly drives: DriveUsage[];
  readonly retired: readonly Pick<DriveUsage, 'path' | 'usedBytes' | 'starredBytes'>[];
  readonly folders: readonly Pick<DriveUsage, 'path' | 'totalBytes'>[];
  readonly totalBytes: number;
  readonly starredBytes: number;
}

// A partial update to Settings. Every field is optional so the renderer can PATCH
// just what changed; the core carries forward any field the patch omits. Because a
// null/omitted field means "leave unchanged", clearing accountId needs an explicit flag.
// autoEncoderFallbackFrom is the core's to report, not a setting, so it is never patched.
export type SettingsPatch = Partial<Omit<Settings, 'autoEncoderFallbackFrom'>> & {
  readonly clearAccountId?: boolean;
};

// Full row as the core's dev.dotarec.data.MatchSummary record serializes it.
// Nullable columns are `| null` to mirror SQLite NULLs. The list endpoint returns
// this contract; identity is the numeric `id`.
export interface MatchSummary {
  readonly id: number;
  readonly dotaMatchId: number | null;
  readonly recordKind: string;
  readonly enrichmentState: string;
  readonly hero: string | null;
  readonly kills: number | null;
  readonly deaths: number | null;
  readonly assists: number | null;
  readonly gpm: number | null;
  readonly xpm: number | null;
  readonly netWorth: number | null;
  readonly lastHits: number | null;
  readonly result: string | null;
  readonly lobbyType: number | null;
  readonly gameMode: number | null;
  readonly rankTier: number | null;
  readonly mmrDelta: number | null;
  readonly durationS: number | null;
  readonly playedAt: number | null;
  readonly videoPath: string | null;
  readonly thumbPath: string | null;
  readonly fileSizeBytes: number | null;
  readonly starred: boolean;
  readonly createdAt: number;
  readonly recordStartedWallMs: number | null;
}

async function getJson<T>(path: string): Promise<T> {
  const res = await fetch(`${bridgeBase()}${path}`, {
    headers: { Accept: 'application/json', ...authHeaders() },
    signal: AbortSignal.timeout(5_000),
  });
  if (!res.ok) {
    throw new Error(`GET ${path} failed: ${res.status} ${res.statusText}`);
  }
  return (await res.json()) as T;
}

// Pulls the most human-readable message out of a non-ok response body. The core
// runs with server.error.include-message=always, so a validation 400 carries a JSON
// body with a "message" field (e.g. "cap must be > 0") — surface that verbatim
// instead of the opaque "400 Bad Request" status text. Falls back to a plain-text
// body, then to null when there's nothing useful (so the caller can use status text).
// Reads the body only once: try JSON, and reuse the buffered text if that fails.
async function errorBodyMessage(res: Response): Promise<string | null> {
  let raw: string;
  try {
    raw = await res.text();
  } catch {
    return null; // body already consumed / unreadable — nothing to add
  }
  const text = raw.trim();
  if (text === '') return null;
  try {
    const parsed = JSON.parse(text) as { message?: unknown };
    if (typeof parsed.message === 'string' && parsed.message.trim() !== '') {
      return parsed.message;
    }
  } catch {
    /* not JSON — fall through to the raw text below */
  }
  return text;
}

async function putJson<TBody, TResult>(path: string, body: TBody): Promise<TResult> {
  const res = await fetch(`${bridgeBase()}${path}`, {
    method: 'PUT',
    headers: {
      Accept: 'application/json',
      'Content-Type': 'application/json',
      ...authHeaders(),
    },
    body: JSON.stringify(body),
    signal: AbortSignal.timeout(5_000),
  });
  if (!res.ok) {
    // Prefer the core's validation message (body.message) over the bare status text so
    // the user sees "cap must be > 0", not "PUT /settings failed: 400 Bad Request".
    const detail = await errorBodyMessage(res);
    throw new Error(detail ?? `PUT ${path} failed: ${res.status} ${res.statusText}`);
  }
  return (await res.json()) as TResult;
}

async function patchJson<TBody, TResult>(path: string, body: TBody): Promise<TResult> {
  const res = await fetch(`${bridgeBase()}${path}`, {
    method: 'PATCH',
    headers: {
      Accept: 'application/json',
      'Content-Type': 'application/json',
      ...authHeaders(),
    },
    body: JSON.stringify(body),
    signal: AbortSignal.timeout(5_000),
  });
  if (!res.ok) {
    throw new Error(`PATCH ${path} failed: ${res.status} ${res.statusText}`);
  }
  return (await res.json()) as TResult;
}

// Bodyless POST returning JSON. Setup actions (registry walk + cfg write) can run a
// touch longer than a plain read, so they get a wider timeout.
async function postJson<TResult>(path: string): Promise<TResult> {
  const res = await fetch(`${bridgeBase()}${path}`, {
    method: 'POST',
    headers: { Accept: 'application/json', ...authHeaders() },
    signal: AbortSignal.timeout(10_000),
  });
  if (!res.ok) {
    throw new Error(`POST ${path} failed: ${res.status} ${res.statusText}`);
  }
  return (await res.json()) as TResult;
}

// Body-carrying POST returning JSON (distinct from the bodyless postJson above —
// do not collapse the two). Surfaces the core's validation message on a non-ok
// body, exactly like putJson.
async function postJsonBody<TBody, TResult>(path: string, body: TBody): Promise<TResult> {
  const res = await fetch(`${bridgeBase()}${path}`, {
    method: 'POST',
    headers: {
      Accept: 'application/json',
      'Content-Type': 'application/json',
      ...authHeaders(),
    },
    body: JSON.stringify(body),
    signal: AbortSignal.timeout(10_000),
  });
  if (!res.ok) {
    const detail = await errorBodyMessage(res);
    throw new Error(detail ?? `POST ${path} failed: ${res.status} ${res.statusText}`);
  }
  return (await res.json()) as TResult;
}

// How long a delete request may take. The core answers one within about half a minute: it waits that
// long for its maintenance lock (an archive pass holds it while it copies recordings to a slower
// drive, which can take many minutes), then queues the delete, answers 'queued', and does it once the
// lock frees, its match.deleted / clip.deleted frame saying so. So this only bounds a core that has
// hung, which would otherwise leave the row marked as being deleted with nothing on screen to say why.
const DELETE_TIMEOUT_MS = 10 * 60_000;

// Sends a delete. Resolves null when the core has no such row (404): it is gone already, deleted
// from another window or swept by retention, which is what the delete asked for. A timeout rejects
// with an Error named TimeoutError.
async function deleteRequest(
  path: string,
  headers: Record<string, string>,
): Promise<Response | null> {
  let res: Response;
  try {
    res = await fetch(`${bridgeBase()}${path}`, {
      method: 'DELETE',
      headers: { ...headers, ...authHeaders() },
      signal: AbortSignal.timeout(DELETE_TIMEOUT_MS),
    });
  } catch (err) {
    if (isRecord(err) && err.name === 'TimeoutError') {
      const timedOut = new Error(
        `the core didn't answer within ${DELETE_TIMEOUT_MS / 60_000} minutes. It may still finish, and the list updates if it does`,
      );
      timedOut.name = 'TimeoutError';
      throw timedOut;
    }
    throw err;
  }
  if (res.status === 404) return null;
  if (!res.ok) {
    // The core's message reads better in the failure banner than the status text.
    const detail = await errorBodyMessage(res);
    throw new Error(detail ?? `DELETE ${path} failed: ${res.status} ${res.statusText}`);
  }
  return res;
}

export function fetchHealth(): Promise<Health> {
  return getJson<Health>('/health');
}

// One-shot poll of the live status snapshot (GET /status). The StatusSocket is
// the primary live feed; this is for views that mount independently of the socket
// or want an immediate value before the first frame arrives. Runs through the
// same guard as the WS path so a malformed body rejects instead of flowing a
// mistyped object into toStatus/GsiSettings.
export async function fetchStatus(): Promise<StatusSnapshot> {
  const raw = await getJson<unknown>('/status');
  const snapshot = parseStatusSnapshot(raw);
  if (!snapshot) {
    throw new Error('malformed /status payload');
  }
  return snapshot;
}

// POST /recording/stop result. `wasRecording` is whether a recording was actually in
// flight when the call landed, so the UI can say "stopped" vs "nothing to stop".
export interface StopRecordingResult {
  readonly wasRecording: boolean;
}

// Manually force-finalizes the in-flight recording (POST /recording/stop): capture
// thumbnail, stop OBS, persist the match row + buffered markers, reset to IDLE — the
// same path the GSI-silence watchdog uses. The user's escape hatch for a match that
// never sent POST_GAME (bot/custom/abandoned), where the recorder would otherwise stay
// stuck in RECORDING. Also stops an OBS output the recorder lost track of (a finalize
// whose StopRecord failed while OBS kept writing) — that too reports wasRecording=true.
// The rest of the stopped match isn't recorded. Idempotent server-side: a no-op when nothing is
// recording.
export function stopRecording(): Promise<StopRecordingResult> {
  return postJson<StopRecordingResult>('/recording/stop');
}

export function fetchSettings(): Promise<Settings> {
  return getJson<Settings>('/settings');
}

// Per-drive disk usage for the storage settings UI (real free/total space + computed
// used bytes per configured drive). Polled alongside the settings form. `folders` are ones that
// aren't saved yet, whose drives' sizes the answer adds.
export function fetchStorageUsage(folders: readonly string[] = []): Promise<StorageUsage> {
  const query = new URLSearchParams(folders.map((folder) => ['folder', folder])).toString();
  return getJson<StorageUsage>(query === '' ? '/storage/usage' : `/storage/usage?${query}`);
}

// A single polled screenshot of the OBS "Dota" scene. `dataUri` is a ready-to-use
// `data:image/jpeg;base64,…` URI on success, or null on every degrade path (OBS down,
// connection failed, or screenshot failure). The endpoint always returns HTTP 200, so
// the renderer just shows the image or a placeholder.
export interface ScenePreview {
  readonly dataUri: string | null;
}

// GET /obs/preview — authed via getJson (an <img src> request can't carry the bridge
// token, hence the inline data-URI design). The renderer polls this while the
// Recording tab is mounted and renders `dataUri` straight into an <img>.
export function fetchScenePreview(): Promise<ScenePreview> {
  return getJson<ScenePreview>('/obs/preview');
}

// One pickable device/process for an audio source's target, as the core's
// /audio/inputs endpoint serializes it. `value` goes verbatim into
// AudioSource.target; `label` is the human label for the picker.
export interface AudioInputOption {
  readonly value: string;
  readonly label: string;
}

// GET /audio/inputs?kind=… — enumerates the selectable targets for an audio source
// kind. The core returns [] (HTTP 200) when OBS is down or enumeration fails, so the
// settings UI degrades gracefully rather than erroring.
export function fetchAudioInputs(kind: AudioSourceKind): Promise<AudioInputOption[]> {
  return getJson<AudioInputOption[]>(`/audio/inputs?kind=${kind}`);
}

// Applies a partial settings patch via PUT /settings and returns the updated
// Settings the core now holds (the OBS connection is app-managed and off-surface).
export function updateSettings(patch: SettingsPatch): Promise<Settings> {
  return putJson<SettingsPatch, Settings>('/settings', patch);
}

// POST /setup/gsi/install — whether the cfg was auto-written, and the path it went
// to. installed=false (null paths) means Dota could not be found.
export interface GsiInstallResult {
  readonly installed: boolean;
  readonly dotaDir: string | null;
  readonly cfgPath: string | null;
}

// POST /setup/gsi/install-manual — the cfg body to drop in by hand when auto-install
// can't find Dota. `targetDir` is the gamestate_integration folder when known, else null.
export interface GsiManualInstructions {
  readonly cfgFileName: string;
  readonly cfgBody: string;
  readonly targetDir: string | null;
}

// GET /setup/gsi — the address the GSI cfg points Dota at (e.g. "http://127.0.0.1:3223/gsi"),
// exactly as the cfg carries it. Read-only: unlike the manual instructions it mints no token.
export interface GsiInfo {
  readonly listenerUri: string;
}

// The Steam launch option that activates GSI cfg loading (a constant, shown without a round-trip).
export const GSI_LAUNCH_OPTION = '-gamestateintegration';

// Reads the GSI listener address from the core, so the setup panel never keeps a port of its own:
// the core's port differs from 0.1.x's while the two coexist and changes again at cut-over.
export async function fetchGsiInfo(): Promise<GsiInfo> {
  const raw = await getJson<unknown>('/setup/gsi');
  if (!isRecord(raw) || typeof raw.listenerUri !== 'string' || raw.listenerUri.trim() === '') {
    throw new Error('malformed /setup/gsi payload');
  }
  return { listenerUri: raw.listenerUri };
}

// Auto-installs the GSI cfg into the discovered Dota tree (mints the auth token on
// first run). installed=false means Dota wasn't found — fall back to manual.
export function installGsi(): Promise<GsiInstallResult> {
  return postJson<GsiInstallResult>('/setup/gsi/install');
}

// Fetches the cfg body + target path for a manual install.
export function fetchGsiManualInstructions(): Promise<GsiManualInstructions> {
  return postJson<GsiManualInstructions>('/setup/gsi/install-manual');
}

export function fetchMatches(): Promise<MatchSummary[]> {
  return getJson<MatchSummary[]>('/matches');
}

// --- match detail / markers / pauses / buckets (data-layer endpoints) -------

// Full row as the core's dev.dotarec.data.MatchSummary record serializes it (every
// matches column). Distinct from the list-card `MatchSummary` above, which is the
// trimmed shape an earlier step sketched for the browse grid. Nullable columns are
// `| null` to mirror SQLite NULLs. `videoPath` is null once retention prunes the row.
export interface MatchDetail {
  readonly id: number;
  readonly dotaMatchId: number | null;
  readonly recordKind: string;
  readonly enrichmentState: string;
  readonly hero: string | null;
  readonly kills: number | null;
  readonly deaths: number | null;
  readonly assists: number | null;
  readonly gpm: number | null;
  readonly xpm: number | null;
  readonly netWorth: number | null;
  readonly lastHits: number | null;
  readonly result: string | null;
  readonly lobbyType: number | null;
  readonly gameMode: number | null;
  readonly rankTier: number | null;
  readonly mmrDelta: number | null;
  readonly durationS: number | null;
  // Wall-clock epoch millis when recording started — the anchor the player uses to
  // convert pause spans (also wall-clock epoch millis) into video offsets. Null on
  // seeded/legacy rows that predate the column being written.
  readonly recordStartedWallMs: number | null;
  readonly playedAt: number | null;
  readonly videoPath: string | null;
  readonly thumbPath: string | null;
  readonly fileSizeBytes: number | null;
  readonly starred: boolean;
  readonly createdAt: number;
}

// A timeline annotation pinned to a position in the recorded video. `videoOffsetS`
// is seconds from the start of the .mp4 (what the player seeks to); `gameClock` is
// the in-game clock (nullable); `source` is always 'gsi': every marker comes from the live feed.
export interface Marker {
  readonly id: number;
  readonly matchId: number;
  readonly type: string;
  readonly videoOffsetS: number;
  readonly gameClock: number | null;
  readonly label: string | null;
  readonly source: string;
}

// A span where the game was paused. Both ends are wall-clock epoch millis;
// `endWall` is null while a pause is still open.
export interface PauseSpan {
  readonly id: number;
  readonly matchId: number;
  readonly startWall: number;
  readonly endWall: number | null;
}

// A saved clip cut from a parent match's VOD. FROZEN wire shape, serialized
// identically by the core's dev.dotarec.data.ClipRow record and here — field
// names/order match the record. `kind` is 'auto' (rampage/etc.) or 'manual';
// `triggerReason` is the auto trigger (e.g. 'rampage'), null for manual. Offsets
// are seconds into the parent VOD. `videoPath`/`thumbPath`/`fileSizeBytes` are null
// until the clip is generated. `status` walks 'pending' → 'generating' → 'ready'
// (or 'failed', with `error` set).
export interface Clip {
  readonly id: number;
  readonly parentMatchId: number;
  readonly kind: 'auto' | 'manual';
  readonly triggerReason: string | null;
  readonly startOffsetS: number;
  readonly endOffsetS: number;
  readonly label: string | null;
  readonly videoPath: string | null;
  readonly thumbPath: string | null;
  readonly fileSizeBytes: number | null;
  readonly status: 'pending' | 'generating' | 'ready' | 'failed';
  readonly error: string | null;
  readonly createdAt: number;
  // When true, the clip is exempt from the retention sweep (kept until manually deleted),
  // independently of its parent match's star.
  readonly starred: boolean;
}

// GET /buckets/counts — one count per library bucket. Always all eight keys.
export interface BucketCounts {
  readonly ranked: number;
  readonly unranked: number;
  readonly turbo: number;
  readonly abilityDraft: number;
  readonly event: number;
  readonly manual: number;
  readonly clips: number;
  readonly unsorted: number;
}

export function fetchMatch(id: number): Promise<MatchDetail> {
  return getJson<MatchDetail>(`/matches/${id}`);
}

export function fetchMarkers(id: number): Promise<Marker[]> {
  return getJson<Marker[]>(`/matches/${id}/markers`);
}

export function fetchPauses(id: number): Promise<PauseSpan[]> {
  return getJson<PauseSpan[]>(`/matches/${id}/pauses`);
}

export function fetchBucketCounts(): Promise<BucketCounts> {
  return getJson<BucketCounts>('/buckets/counts');
}

// Clips cut from a match's VOD, ordered by start offset (GET /matches/{id}/clips).
export function fetchClips(matchId: number): Promise<Clip[]> {
  return getJson<Clip[]>(`/matches/${matchId}/clips`);
}

// Every clip across all matches, newest first (GET /clips). Backs the library
// "Clips" bucket flat list (clips live in their own table, not the matches list).
export function fetchAllClips(): Promise<Clip[]> {
  return getJson<Clip[]>('/clips');
}

// Requests a new manual clip (POST /matches/{id}/clips). The core accepts the cut and
// returns the freshly-created ClipRow (status 'pending'); generation runs async and
// progress/readiness arrive over the socket as clip.progress / clip.ready events.
export function createClip(
  matchId: number,
  body: { startOffsetS: number; endOffsetS: number; label?: string },
): Promise<Clip> {
  return postJsonBody<typeof body, Clip>(`/matches/${matchId}/clips`, body);
}

// What DELETE /clips/{id} did: 'deleted', or 'queued' when the core does it later, as for a recording
// (see MatchDeleteOutcome); its clip.deleted frame then says it is done.
export type ClipDeleteOutcome = 'deleted' | 'queued';

// Permanently deletes a clip (DELETE /clips/{id}): unlinks the .mp4 then drops the row. A clip the
// core no longer has counts as deleted.
export async function deleteClip(clipId: number): Promise<ClipDeleteOutcome> {
  const res = await deleteRequest(`/clips/${clipId}`, { Accept: 'application/json' });
  return res !== null && res.status === 202 ? 'queued' : 'deleted';
}

// Toggles the star on a match (PATCH /matches/{id}) and returns the updated row.
export function setStarred(id: number, starred: boolean): Promise<MatchDetail> {
  return patchJson<{ starred: boolean }, MatchDetail>(`/matches/${id}`, { starred });
}

// Re-queues a match the core gave up enriching (POST /matches/{id}/enrich) and returns the row,
// `pending` again. The core retries at once; the outcome arrives as a match.enriched or
// match.enrichFailed frame, which reloads the list like any other.
export function retryEnrichment(id: number): Promise<MatchDetail> {
  return postJson<MatchDetail>(`/matches/${id}/enrich`);
}

// Toggles the star on a clip (PATCH /clips/{id}) and returns the updated clip. A starred clip is
// exempt from the retention sweep, independent of its parent match.
export function setClipStarred(clipId: number, starred: boolean): Promise<Clip> {
  return patchJson<{ starred: boolean }, Clip>(`/clips/${clipId}`, { starred });
}

// Which branch DELETE /matches/{id} took: 'deleted' = the row went entirely (it had no clips);
// 'stubbed' = the row survives videoless because its clips still need it; 'queued' = not yet: the core
// waits for its maintenance lock and does the delete once it frees, and its match.deleted frame then
// says which of the other two it was.
export type MatchDeleteOutcome = 'deleted' | 'stubbed' | 'queued';

// Permanently deletes a recording (DELETE /matches/{id}) — and only the recording; clips are their
// own objects with their own delete. Clipless: the row + markers/pauses (FK cascade) and the .mp4 +
// thumbnail go. With clips: the files go but the row survives with nulled paths (exactly a
// retention-swept recording) so the clips keep their parent. No undo.
//
// Returns the server's outcome so the store can mirror the AUTHORITATIVE branch: the server decides
// stub-vs-delete from the clip table under its maintenance lock, and the store's own clip list can
// lag it (a clip created in the ~200ms before its clip.created reload lands). Null when the body is
// missing/unrecognized (an older core) — the caller then falls back to its local guess.
export async function deleteMatch(id: number): Promise<MatchDeleteOutcome | null> {
  const res = await deleteRequest(`/matches/${id}`, { Accept: 'application/json' });
  if (res === null) return 'deleted'; // no such row: it is gone already
  if (res.status === 202) return 'queued';
  try {
    const body: unknown = await res.json();
    const outcome = isRecord(body) ? body.outcome : null;
    return outcome === 'deleted' || outcome === 'stubbed' ? outcome : null;
  } catch {
    return null; // no/invalid body (older core) — the caller falls back to its local mirror
  }
}

export type StatusListener = (status: Status) => void;
export type StateListener = (connected: boolean) => void;
// Receives raw /ws envelopes for library-mutating events: the match.* frames
// (match.recorded / match.enriched / match.enrichFailed / match.deleted) AND retention.swept (a
// retention pass pruned VOD rows). The renderer reacts by re-fetching the list +
// counts; the payload is intentionally opaque to onEvent subscribers, though
// retention.swept carries a deletedIds array and match.deleted an { id, outcome } pair that a
// scoped listener (the player) may read.
export type MatchEventListener = (evt: { type: string; payload: unknown }) => void;

// A low-disk warning frame — the core publishes it as a `{ type: "error" }` envelope with
// `scope: "disk"` (see RetentionSweeper.checkFreeSpaceWarning). The renderer surfaces it as the
// in-app banner; the OS notification is the Electron main process's, which reads the same
// observation from /status. Keep the fields in sync with the core payload.
export interface DiskWarning {
  readonly freeBytes: number;
  readonly thresholdBytes: number;
  readonly message: string;
}

export type DiskWarningListener = (warning: DiskWarning) => void;

// A delete the core queued behind its maintenance lock and then could not do (a `delete.failed`
// frame): no request is left to carry the reason, so the frame does. `kind` names what it was deleting,
// as the core does: 'match' (a recording) or 'clip'.
export interface DeleteFailure {
  readonly kind: 'match' | 'clip';
  readonly id: number;
  readonly message: string;
}

export type DeleteFailureListener = (failure: DeleteFailure) => void;

// Clip lifecycle frames fanned out to onClipEvent() subscribers. Four kinds:
//   'clip.created'  — payload is the new Clip (status 'pending')
//   'clip.progress' — payload is { clipId, parentMatchId, percent }
//   'clip.ready'    — payload is { clipId, parentMatchId, status, videoPath }
//   'clip.deleted'  — payload is { clipId, parentMatchId }
// Every payload carries `parentMatchId`, so a subscription can be scoped to the open
// match (see StatusSocket.onClipEvent). The renderer reacts by refreshing that match's
// clip list (clip.created / clip.ready / clip.deleted) or updating a progress bar
// (clip.progress); the player additionally falls back to the full VOD when the deleted
// clip was the one playing.
export type ClipEventType = 'clip.created' | 'clip.progress' | 'clip.ready' | 'clip.deleted';

export type ClipEvent =
  | { readonly type: 'clip.created'; readonly payload: Clip }
  | {
      readonly type: 'clip.progress';
      readonly payload: {
        readonly clipId: number;
        readonly parentMatchId: number;
        readonly percent: number;
      };
    }
  | {
      readonly type: 'clip.ready';
      readonly payload: {
        readonly clipId: number;
        readonly parentMatchId: number;
        readonly status: string;
        readonly videoPath: string | null;
      };
    }
  | {
      readonly type: 'clip.deleted';
      readonly payload: {
        readonly clipId: number;
        readonly parentMatchId: number;
      };
    };

export type ClipEventListener = (evt: ClipEvent) => void;

// Every clip frame payload carries parentMatchId; pull it out for matchId-scoped routing.
function clipEventMatchId(evt: ClipEvent): number {
  return evt.payload.parentMatchId;
}

// --- /ws wire validation ----------------------------------------------------
//
// The frames below arrive from JSON.parse() as `unknown`. These hand-rolled guards
// narrow just enough to route safely: the envelope shape, the fields toStatus()
// dereferences, and the one field clip routing reads. Deliberately NOT zod — the
// renderer's prod dependency set is four packages and we add no runtime dep for this.
// A later OpenAPI/ts-rest generated contract would supersede these hand-kept wire types
// and their guards; wiring that codegen is an explicit non-goal for now.

function isRecord(v: unknown): v is Record<string, unknown> {
  return typeof v === 'object' && v !== null;
}

// A field that is a number, or null/absent. Absent is treated as null so an omitted optional field
// (older/newer core) narrows cleanly instead of dropping the whole frame.
function isNullableNumber(v: unknown): v is number | null | undefined {
  return v === null || v === undefined || typeof v === 'number';
}

// Validate a `status` frame's payload against the exact fields the renderer reads: gsi.{connected,
// lastFrameAgoMs}, obs.{connected,sceneActive,recording}, fsm.{state,activeMatchId}. Returns a
// normalized StatusSnapshot on success, else null (a malformed frame is dropped, not force-cast into a
// crash). The two nullable-number fields are normalized undefined -> null: GsiSettings does arithmetic
// on lastFrameAgoMs and toStatus/library read activeMatchId, so a bare `undefined` slipping through
// would surface as NaN / a wrong id rather than the intended null.
function parseStatusSnapshot(payload: unknown): StatusSnapshot | null {
  if (!isRecord(payload)) return null;
  const { gsi, obs, fsm } = payload;
  if (!isRecord(gsi) || !isRecord(obs) || !isRecord(fsm)) return null;
  if (typeof gsi.connected !== 'boolean' || !isNullableNumber(gsi.lastFrameAgoMs)) return null;
  if (
    typeof obs.connected !== 'boolean' ||
    typeof obs.sceneActive !== 'boolean' ||
    typeof obs.recording !== 'boolean'
  ) {
    return null;
  }
  if (typeof fsm.state !== 'string' || !isNullableNumber(fsm.activeMatchId)) return null;
  // captureBlack is optional on the wire: a boolean when present, defaulted to false when a core
  // predating the black-frame guard omits it — its absence must not reject the whole status frame.
  const captureBlack = typeof obs.captureBlack === 'boolean' ? obs.captureBlack : false;
  // wanted likewise: a core predating on-demand OBS ran it always, so its absence reads as wanted.
  const wanted = typeof obs.wanted === 'boolean' ? obs.wanted : true;
  return {
    gsi: {
      connected: gsi.connected,
      lastFrameAgoMs: gsi.lastFrameAgoMs ?? null,
      // An older core omits everReceived; it can still tell about its own run.
      everReceived:
        typeof gsi.everReceived === 'boolean'
          ? gsi.everReceived
          : typeof gsi.lastFrameAgoMs === 'number',
    },
    obs: {
      connected: obs.connected,
      sceneActive: obs.sceneActive,
      recording: obs.recording,
      captureBlack,
      wanted,
    },
    fsm: { state: fsm.state, activeMatchId: fsm.activeMatchId ?? null },
    // storage is optional on the wire (an older core omits it); a missing or malformed lowDisk reads
    // as healthy rather than rejecting the frame.
    storage: { lowDisk: parseLowDiskStatus(payload.storage) },
    // deletes likewise: absent (an older core) or malformed reads as none pending.
    deletes: parsePendingDeletes(payload.deletes),
    problem: parseProblem(payload.problem),
  };
}

// problem from a status payload, or null when nothing is wrong / the field is absent or malformed.
function parseProblem(problem: unknown): RecorderProblem | null {
  if (!isRecord(problem) || typeof problem.reason !== 'string') return null;
  return {
    reason: problem.reason,
    matchId: typeof problem.matchId === 'number' ? problem.matchId : null,
  };
}

// deletes from a status payload: the recording and clip ids with a delete pending in the core. A list
// that is absent or malformed reads as empty, and an entry that isn't a number is left out.
function parsePendingDeletes(deletes: unknown): PendingDeletes {
  const ids = (list: unknown): number[] =>
    Array.isArray(list) ? list.filter((id): id is number => typeof id === 'number') : [];
  return isRecord(deletes)
    ? { matchIds: ids(deletes.matchIds), clipIds: ids(deletes.clipIds) }
    : { matchIds: [], clipIds: [] };
}

// storage.lowDisk from a /status body: the DiskWarning fields plus observedAtMs, or null when the
// drive is healthy / the field is absent or malformed.
function parseLowDiskStatus(storage: unknown): LowDiskStatus | null {
  if (!isRecord(storage) || !isRecord(storage.lowDisk)) return null;
  const warning = parseDiskWarning({ ...storage.lowDisk, scope: 'disk' });
  const { observedAtMs } = storage.lowDisk;
  if (warning === null || typeof observedAtMs !== 'number') return null;
  return { ...warning, observedAtMs };
}

// Validate a clip.* frame just enough to route it AND to survive what its listeners dereference.
// Every clip payload carries a numeric parentMatchId (emitClipEvent scopes on it). clip.created /
// clip.ready listeners re-fetch the clip list rather than trusting the payload, so parentMatchId is
// the only field worth checking. clip.progress and clip.deleted are the exceptions: VideoPlayer reads
// payload.clipId straight off both (plus payload.percent on progress) with no re-fetch, so those must
// be numeric or the progress bar / playing-clip fallback would act on NaN/undefined. `type` is trusted
// from the already-narrowed envelope. Returns null when a required field is missing/non-numeric so the
// frame is dropped.
function parseClipEvent(type: ClipEventType, payload: unknown): ClipEvent | null {
  if (!isRecord(payload) || typeof payload.parentMatchId !== 'number') return null;
  if ((type === 'clip.progress' || type === 'clip.deleted') && typeof payload.clipId !== 'number') {
    return null;
  }
  if (type === 'clip.progress' && typeof payload.percent !== 'number') {
    return null;
  }
  return { type, payload } as ClipEvent;
}

// Validate a disk-warning frame (core type "error", scope "disk") against the fields the banner +
// notification read: freeBytes, thresholdBytes, message. Returns null for any other error scope (or a
// malformed payload) so a non-disk error frame is ignored rather than surfaced as a bogus disk banner.
function parseDiskWarning(payload: unknown): DiskWarning | null {
  if (!isRecord(payload) || payload.scope !== 'disk') return null;
  const { freeBytes, thresholdBytes, message } = payload;
  if (
    typeof freeBytes !== 'number' ||
    typeof thresholdBytes !== 'number' ||
    typeof message !== 'string'
  ) {
    return null;
  }
  return { freeBytes, thresholdBytes, message };
}

// Validate a delete.failed frame against the fields the banner reads: what was being deleted (a known
// kind and a numeric id) and why. A missing message reads as none; anything else malformed is dropped.
function parseDeleteFailure(payload: unknown): DeleteFailure | null {
  if (!isRecord(payload)) return null;
  const { kind, id, message } = payload;
  if ((kind !== 'match' && kind !== 'clip') || typeof id !== 'number') return null;
  return { kind, id, message: typeof message === 'string' ? message : '' };
}

// The routing decision for a parsed /ws frame, split out as a PURE function so the fan-out in
// StatusSocket.onmessage stays a thin switch and the routing itself is unit-testable without a live
// socket. Returns null for a malformed envelope or an unknown/unhandled type — the same tolerance the
// socket has always applied, so a server event kind added later degrades to "ignored" rather than a
// throw. retention.swept rides the same 'libraryEvent' channel as the match.* frames: it is
// library-mutating (it prunes VOD rows), so subscribers reload the list on it too. So does
// match.deleted, which the core sends when a recording delete lands, whichever window asked for it.
export type RoutedFrame =
  | { readonly kind: 'status'; readonly status: Status }
  | { readonly kind: 'libraryEvent'; readonly envelope: WsEnvelope }
  | { readonly kind: 'clip'; readonly event: ClipEvent }
  | { readonly kind: 'diskWarning'; readonly warning: DiskWarning }
  | { readonly kind: 'deleteFailed'; readonly failure: DeleteFailure };

export function classifyWsFrame(parsed: unknown): RoutedFrame | null {
  if (!isRecord(parsed) || typeof parsed.type !== 'string') return null;
  const type = parsed.type;
  const payload = parsed.payload;
  if (type === 'status') {
    const snapshot = parseStatusSnapshot(payload);
    return snapshot === null ? null : { kind: 'status', status: toStatus(snapshot) };
  }
  if (
    type === 'match.enriched' ||
    type === 'match.enrichFailed' ||
    type === 'match.recorded' ||
    type === 'match.deleted' ||
    type === 'retention.swept'
  ) {
    return { kind: 'libraryEvent', envelope: { type, payload } };
  }
  if (
    type === 'clip.created' ||
    type === 'clip.progress' ||
    type === 'clip.ready' ||
    type === 'clip.deleted'
  ) {
    const event = parseClipEvent(type, payload);
    return event === null ? null : { kind: 'clip', event };
  }
  if (type === 'error') {
    const warning = parseDiskWarning(payload);
    return warning === null ? null : { kind: 'diskWarning', warning };
  }
  if (type === 'delete.failed') {
    const failure = parseDeleteFailure(payload);
    return failure === null ? null : { kind: 'deleteFailed', failure };
  }
  return null;
}

/**
 * WebSocket client to the core's /ws endpoint with exponential-backoff reconnect.
 * Step 0: connects and forwards parsed JSON frames; full status schema is wired
 * in a later step.
 */
export class StatusSocket {
  private socket: WebSocket | null = null;
  private closed = false;
  private backoffMs = 500;
  private readonly maxBackoffMs = 10_000;
  private readonly statusListeners = new Set<StatusListener>();
  private readonly stateListeners = new Set<StateListener>();
  private readonly matchEventListeners = new Set<MatchEventListener>();
  private readonly diskWarningListeners = new Set<DiskWarningListener>();
  private readonly deleteFailureListeners = new Set<DeleteFailureListener>();
  // Clip-event subscribers keyed by the match they care about; a 0 key means "all
  // matches". onClipEvent() adds to a per-match set and returns a detacher.
  private readonly clipEventListeners = new Map<number, Set<ClipEventListener>>();

  connect(): void {
    this.closed = false;
    this.open();
  }

  close(): void {
    this.closed = true;
    this.socket?.close();
    this.socket = null;
  }

  onStatus(listener: StatusListener): () => void {
    this.statusListeners.add(listener);
    return () => this.statusListeners.delete(listener);
  }

  onConnectionChange(listener: StateListener): () => void {
    this.stateListeners.add(listener);
    return () => this.stateListeners.delete(listener);
  }

  // Subscribe to library-mutating frames (match.recorded / match.enriched /
  // match.enrichFailed / match.deleted / retention.swept). Mirrors onStatus(): returns a detacher.
  onEvent(listener: MatchEventListener): () => void {
    this.matchEventListeners.add(listener);
    return () => this.matchEventListeners.delete(listener);
  }

  // Subscribe to low-disk warning frames (core type "error", scope "disk"). Mirrors onStatus():
  // returns a detacher. The library wiring turns these into a banner + a debounced OS notification.
  onDiskWarning(listener: DiskWarningListener): () => void {
    this.diskWarningListeners.add(listener);
    return () => this.diskWarningListeners.delete(listener);
  }

  // Subscribe to delete.failed frames: a delete the core queued and then could not do. Mirrors
  // onDiskWarning(): returns a detacher. The library wiring turns these into the delete-failure banner.
  // Subscribe before connect(): the socket tells the core it shows them as it opens (see wsUrl),
  // and only then does the core count it as having taken one, or send it the ones it kept.
  onDeleteFailed(listener: DeleteFailureListener): () => void {
    this.deleteFailureListeners.add(listener);
    return () => this.deleteFailureListeners.delete(listener);
  }

  // Subscribe to clip lifecycle frames (clip.created / clip.progress / clip.ready /
  // clip.deleted), scoped to one match by its parentMatchId. Pass matchId 0 (or omit)
  // to receive every clip event. Mirrors onEvent(): returns a detacher that also
  // prunes the per-match bucket once empty.
  onClipEvent(matchId: number, listener: ClipEventListener): () => void {
    let bucket = this.clipEventListeners.get(matchId);
    if (!bucket) {
      bucket = new Set<ClipEventListener>();
      this.clipEventListeners.set(matchId, bucket);
    }
    bucket.add(listener);
    return () => {
      const set = this.clipEventListeners.get(matchId);
      if (!set) return;
      set.delete(listener);
      if (set.size === 0) this.clipEventListeners.delete(matchId);
    };
  }

  // Fans a clip frame out to its match-scoped subscribers plus any all-matches (key 0)
  // subscribers.
  private emitClipEvent(evt: ClipEvent): void {
    const matchId = clipEventMatchId(evt);
    for (const listener of this.clipEventListeners.get(matchId) ?? []) listener(evt);
    if (matchId !== 0) {
      for (const listener of this.clipEventListeners.get(0) ?? []) listener(evt);
    }
  }

  private open(): void {
    const ws = new WebSocket(wsUrl(this.deleteFailureListeners.size > 0));
    this.socket = ws;

    ws.onopen = () => {
      this.backoffMs = 500;
      this.emitState(true);
    };

    ws.onmessage = (event: MessageEvent<string>) => {
      let parsed: unknown;
      try {
        parsed = JSON.parse(event.data);
      } catch {
        return; // ignore malformed (non-JSON) frames
      }
      // Route via the pure classifier; a null result (malformed envelope, a status/clip/disk frame
      // that failed validation, or an unknown type) is ignored, so the client tolerates server event
      // kinds added later and never feeds a listener an undefined field.
      const routed = classifyWsFrame(parsed);
      if (routed === null) return;
      switch (routed.kind) {
        case 'status':
          for (const listener of this.statusListeners) listener(routed.status);
          break;
        case 'libraryEvent':
          // Library-mutating events (match.* + retention.swept): fan out to onEvent() subscribers,
          // which re-fetch the list + counts rather than trusting the payload.
          for (const listener of this.matchEventListeners) listener(routed.envelope);
          break;
        case 'clip':
          this.emitClipEvent(routed.event);
          break;
        case 'diskWarning':
          for (const listener of this.diskWarningListeners) listener(routed.warning);
          break;
        case 'deleteFailed':
          for (const listener of this.deleteFailureListeners) listener(routed.failure);
          break;
      }
    };

    ws.onclose = () => {
      this.emitState(false);
      this.scheduleReconnect();
    };

    ws.onerror = () => {
      ws.close();
    };
  }

  private scheduleReconnect(): void {
    if (this.closed) return;
    const delay = this.backoffMs;
    this.backoffMs = Math.min(this.backoffMs * 2, this.maxBackoffMs);
    setTimeout(() => {
      if (!this.closed) this.open();
    }, delay);
  }

  private emitState(connected: boolean): void {
    for (const listener of this.stateListeners) listener(connected);
  }
}
