import { readFileSync } from 'node:fs';
import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';

// The app version, read from frontend/package.json at build time and inlined into the bundle as
// __APP_VERSION__ so the sidebar shows the real version — a hardcoded label once sat at v0.1.5 for
// three releases before anyone noticed. build/windows/info.json must match it (a Go test checks).
const pkg = JSON.parse(readFileSync(new URL('./package.json', import.meta.url), 'utf8')) as {
  version: string;
};

// Renderer build config. The built dist/ is embedded into dotarec.exe and served by the Wails
// asset server from its origin root; base './' keeps asset URLs relative so the same bundle also
// loads from a plain file:// open when debugging.
export default defineConfig({
  plugins: [react()],
  base: './',
  define: {
    __APP_VERSION__: JSON.stringify(pkg.version),
  },
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    target: 'chrome130',
  },
  server: {
    // IPv4 explicitly: `localhost` can resolve to ::1, and the Wails asset proxy dials 127.0.0.1.
    host: '127.0.0.1',
    port: 5173,
    strictPort: true,
  },
});
