// window.dotarec on top of the Wails bindings: the same DotaRecBridge surface the 0.1.x preload
// exposed, so nothing else in the renderer has to know the shell changed.
import { Events } from '@wailsio/runtime';
import { Host } from '../../bindings/github.com/raorbit/dota-recorder-go/internal/shell';
import type { DotaRecBridge, UpdateState } from './bridge-contract';

const BRIDGE_BASE = 'http://127.0.0.1:3224';
const UPDATE_STATE_EVENT = 'updates:state';

export function createBridge(bridgeToken: string): DotaRecBridge {
  return {
    bridgeBase: BRIDGE_BASE,
    healthUrl: `${BRIDGE_BASE}/health`,
    wsUrl: 'ws://127.0.0.1:3224/ws',
    bridgeToken,
    selectFolder: () => Host.SelectFolder(),
    getLaunchAtLogin: () => Host.GetLaunchAtLogin(),
    setLaunchAtLogin: (value) => Host.SetLaunchAtLogin(value),
    revealPath: (path) => Host.RevealPath(path),
    getAutoUpdate: () => Host.GetAutoUpdate(),
    setAutoUpdate: (value) => Host.SetAutoUpdate(value),
    // Go types `status` as a plain string; it only ever sends the contract's values.
    getUpdateState: () => Host.GetUpdateState() as Promise<UpdateState>,
    checkForUpdates: () => Host.CheckForUpdates() as Promise<UpdateState>,
    installUpdateNow: () => Host.InstallUpdateNow(),
    onUpdateState: (cb) =>
      Events.On(UPDATE_STATE_EVENT, (event) => {
        cb(event.data as UpdateState);
      }),
    openReleaseNotes: (version) => Host.OpenReleaseNotes(version ?? ''),
  };
}

// Installs window.dotarec. The token has to be in hand before the app mounts, because the first
// bridge calls happen during mount. In a plain browser there is no Go side, so the call fails and
// window.dotarec stays undefined, which the UI already treats as "host features unavailable".
export async function installWailsBridge(): Promise<void> {
  let bridgeToken: string;
  try {
    bridgeToken = await Host.BridgeToken();
  } catch {
    return;
  }
  Object.defineProperty(window, 'dotarec', { value: createBridge(bridgeToken) });
}
