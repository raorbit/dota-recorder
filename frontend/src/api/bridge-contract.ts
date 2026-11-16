// Contract for window.dotarec, the host surface the shell exposes to the renderer
// (implemented in wails-bridge.ts over the Go bindings). A pure type, so the
// renderer's window typing can reference it without pulling in the runtime.

// Snapshot of the app-update lifecycle the shell pushes to the renderer.
// `status` drives the update UI; the other fields populate as the flow advances.
// internal/shell's UpdateState mirrors this shape.
export interface UpdateState {
  readonly status:
    | 'idle'
    | 'checking'
    | 'available'
    | 'downloading'
    | 'downloaded'
    | 'not-available'
    | 'error';
  // The available/downloaded version (no leading "v"), when known.
  readonly version?: string;
  // 0..100 while status === 'downloading'.
  readonly percent?: number;
  // GitHub release-notes URL for `version`, when known.
  readonly notesUrl?: string;
  // Human-readable message when status === 'error'.
  readonly error?: string;
  // True when a download or install is being held back because a match is recording.
  readonly recording?: boolean;
  // True when a download or install is being held back because the core isn't responding (down /
  // hung / non-200) — distinct from `recording` so the UI doesn't falsely blame a match.
  readonly unreachable?: boolean;
  // True when the app is a dry run (dotarec.exe --dry-run), which watches matches without recording
  // them and never updates itself. A dry run has no updater, so this is all its update state says.
  readonly dryRun?: boolean;
}

export interface DotaRecBridge {
  readonly bridgeBase: string;
  readonly healthUrl: string;
  readonly wsUrl: string;
  // Per-launch shared secret the renderer must send on every bridge request (REST
  // header / WS query param).
  readonly bridgeToken: string;
  // Opens the native folder picker and resolves the chosen path, or null if the user
  // cancelled. Used by the recording output-folder Browse button.
  readonly selectFolder: () => Promise<string | null>;
  // App-level (OS) prefs the shell owns. Launch-at-login starts the app hidden in the
  // tray when you sign in to Windows. Both resolve the effective value the shell
  // applied (so the UI stays in sync with the OS).
  readonly getLaunchAtLogin: () => Promise<boolean>;
  readonly setLaunchAtLogin: (value: boolean) => Promise<boolean>;
  // Reveals a file in the OS file manager (Explorer), selecting it. Backs the recording
  // right-click "Reveal in folder" action. A blank/missing path is a no-op.
  readonly revealPath: (path: string) => Promise<void>;
  // App-update pref the shell owns: gates whether updates download in the background.
  // Both resolve the effective value the shell stored.
  readonly getAutoUpdate: () => Promise<boolean>;
  readonly setAutoUpdate: (value: boolean) => Promise<boolean>;
  // Update lifecycle. getUpdateState returns the current snapshot; checkForUpdates
  // kicks off a manual check (resolving the snapshot after it starts — real results
  // arrive via onUpdateState); installUpdateNow quits-and-installs a downloaded update
  // (no-op, surfaced as recording:true, while a match is recording).
  readonly getUpdateState: () => Promise<UpdateState>;
  readonly checkForUpdates: () => Promise<UpdateState>;
  readonly installUpdateNow: () => Promise<void>;
  // Shell → renderer push of update-state transitions. Returns an unsubscribe fn for
  // React effect cleanup.
  readonly onUpdateState: (cb: (state: UpdateState) => void) => () => void;
  // Opens the GitHub release-notes page for a version in the OS browser. The shell
  // constructs the URL itself, preserving the window's navigation lockdown.
  readonly openReleaseNotes: (version?: string) => Promise<void>;
}
