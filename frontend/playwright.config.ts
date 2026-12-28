import { defineConfig, devices } from '@playwright/test';

// Browser tests for the library and player screens (see e2e/README.md). They run against the built
// app (`vite preview` serves dist/), so what is tested is the same bundle dotarec.exe embeds.
const PORT = 4173;
const isCI = !!process.env.CI;

export default defineConfig({
  testDir: './e2e',
  fullyParallel: true,
  // A stray test.only must not quietly skip the rest of the suite on GitHub.
  forbidOnly: isCI,
  // No retries: a test that passes only on the second go is a problem worth seeing.
  retries: 0,
  reporter: isCI ? [['github'], ['html', { open: 'never' }]] : [['list']],
  use: {
    baseURL: `http://127.0.0.1:${PORT}`,
    // The table prints local times, so pin the clock's zone and language.
    timezoneId: 'America/New_York',
    locale: 'en-US',
    trace: 'retain-on-failure',
    screenshot: 'only-on-failure',
  },
  // The app only ever runs in WebView2, which is Chromium, so no other browser is worth the time.
  projects: [
    {
      name: 'chromium',
      use: { ...devices['Desktop Chrome'], viewport: { width: 1280, height: 860 } },
    },
  ],
  webServer: {
    command: `npm run build && npx vite preview --host 127.0.0.1 --port ${PORT} --strictPort`,
    url: `http://127.0.0.1:${PORT}`,
    // Always a fresh build: a server left running would have the tests pass on yesterday's code.
    reuseExistingServer: false,
    timeout: 120_000,
  },
});
