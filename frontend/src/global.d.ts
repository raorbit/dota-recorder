// Ambient types for the window.dotarec host bridge the shell exposes to the renderer.
// Imports the renderer-safe contract only, so no host-side
// code is pulled into the renderer program.
import type { DotaRecBridge } from './api/bridge-contract';

declare global {
  interface Window {
    readonly dotarec?: DotaRecBridge;
  }

  // Inlined by Vite at build time from frontend/package.json (see vite.config.ts `define`).
  const __APP_VERSION__: string;
}

export {};
