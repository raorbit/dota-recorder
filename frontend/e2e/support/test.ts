// The `test` every spec imports: Playwright's own, plus a running fake core and the screens.
import { test as base, expect } from '@playwright/test';
import { FakeCore } from './fake-core';
import { LibraryScreen, PlayerScreen, RecordingSettingsScreen } from './screens';

export const test = base.extend<{
  core: FakeCore;
  library: LibraryScreen;
  player: PlayerScreen;
  recordingSettings: RecordingSettingsScreen;
}>({
  core: async ({ page }, use) => {
    const core = new FakeCore();
    const crashes: string[] = [];
    page.on('pageerror', (error) => crashes.push(error.message));
    await core.start(page);
    await use(core);
    // Leave the app before taking the stand-in away, or a late call could go to a real recorder on
    // this PC. A call still on its way at that point is not a failure.
    await page.goto('about:blank');
    await page.unrouteAll({ behavior: 'ignoreErrors' });
    // True of every test: the app never crashed, and never called the core without its token.
    expect(crashes, 'errors thrown by the app').toEqual([]);
    expect(core.refused, 'calls without the token').toEqual([]);
  },
  library: async ({ page, core: _core }, use) => {
    await use(new LibraryScreen(page));
  },
  player: async ({ page }, use) => {
    await use(new PlayerScreen(page));
  },
  recordingSettings: async ({ page, core: _core }, use) => {
    await use(new RecordingSettingsScreen(page));
  },
});

export { expect };
