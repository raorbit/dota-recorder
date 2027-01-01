// The screens as a tester sees them. Tests say what they do ("open Axe", "press the death
// marker"); how to find those things on the page is kept here, so a layout change is one edit.
import { expect, type Locator, type Page } from '@playwright/test';

export class LibraryScreen {
  constructor(private readonly page: Page) {}

  async open(): Promise<void> {
    await this.page.goto('/');
    await expect(this.recorderStatus).not.toHaveText('connecting…');
  }

  get recorderStatus(): Locator {
    return this.page.locator('.sb-status-text');
  }

  // What the status card warns about, below the status itself.
  get recorderWarning(): Locator {
    return this.page.locator('.sb-status').getByRole('alert');
  }

  // A tab in the sidebar, such as Ranked or Clips. Its text ends with its count.
  tab(name: string): Locator {
    // By its exact label, because "Unranked" also contains "ranked".
    return this.page
      .locator('.sb-bucket')
      .filter({ has: this.page.getByText(name, { exact: true }) });
  }

  tabCount(name: string): Locator {
    return this.tab(name).locator('.sb-badge');
  }

  get rows(): Locator {
    return this.page.locator('.mt-row');
  }

  // A row by the hero or clip name it shows.
  row(name: string): Locator {
    return this.rows.filter({ hasText: name });
  }

  // The names in the first column, top to bottom.
  get names(): Locator {
    return this.page.locator('.mt-row .mt-hero-name');
  }

  get body(): Locator {
    return this.page.locator('.mt-body');
  }

  get search(): Locator {
    return this.page.getByRole('searchbox', { name: 'Search matches' });
  }

  resultFilter(name: 'All' | 'Wins' | 'Losses'): Locator {
    return this.page.getByRole('tab', { name, exact: true });
  }

  header(column: string): Locator {
    return this.page.locator(`.mt-th[data-col="${column}"]`);
  }

  star(name: string): Locator {
    return this.row(name).getByRole('button', { name: /star/i });
  }

  // Right-click a row and pick from its menu.
  async openMenu(name: string): Promise<void> {
    await this.row(name).click({ button: 'right' });
  }

  menuItem(name: string | RegExp): Locator {
    return this.page.getByRole('menuitem', { name });
  }

  get diskWarning(): Locator {
    return this.page.locator('.dwb-banner');
  }

  get errorBanner(): Locator {
    return this.page.locator('.deb-banner');
  }
}

// Settings > Recording.
export class RecordingSettingsScreen {
  constructor(private readonly page: Page) {}

  async open(): Promise<void> {
    await this.page.goto('/');
    await this.page.locator('.sb-settings').getByText('Recording', { exact: true }).click();
    await expect(this.maxStorage).toBeVisible();
  }

  get outputFolder(): Locator {
    return this.page.getByLabel('Output folder', { exact: true });
  }

  get maxStorage(): Locator {
    return this.page.getByLabel('Max storage');
  }

  driveCap(folder: string): Locator {
    return this.page.getByLabel(`Cap in GB for archive ${folder}`);
  }

  // The warnings and errors on the page.
  get alerts(): Locator {
    return this.page.getByRole('alert');
  }

  get save(): Locator {
    return this.page.getByRole('button', { name: 'Save changes' });
  }

  // What that button says until the save is done.
  get saving(): Locator {
    return this.page.getByRole('button', { name: 'Saving…' });
  }

  get confirmSave(): Locator {
    return this.page.getByRole('button', { name: 'Confirm save?' });
  }

  get cancel(): Locator {
    return this.page.getByRole('button', { name: 'Cancel' });
  }

  get saved(): Locator {
    return this.page.getByText('Saved', { exact: true });
  }
}

export class PlayerScreen {
  constructor(private readonly page: Page) {}

  get stage(): Locator {
    return this.page.locator('.vp-stage');
  }

  get video(): Locator {
    return this.stage.locator('video');
  }

  get title(): Locator {
    return this.stage.locator('.vp-pill-score');
  }

  // "0:12 / 1:00"
  get time(): Locator {
    return this.stage.locator('.vp-time');
  }

  get placeholder(): Locator {
    return this.stage.locator('.vp-placeholder');
  }

  get playButton(): Locator {
    return this.stage.getByRole('button', { name: 'Play', exact: true });
  }

  get pauseButton(): Locator {
    return this.stage.getByRole('button', { name: 'Pause', exact: true });
  }

  get scrubBar(): Locator {
    return this.stage.locator('.vp-scrub');
  }

  get markers(): Locator {
    return this.stage.locator('.vp-marker');
  }

  // A marker by its tooltip, such as "death · 12:34".
  marker(title: string): Locator {
    return this.stage.getByTitle(title, { exact: true });
  }

  get pauses(): Locator {
    return this.stage.locator('.vp-pause');
  }

  get scissors(): Locator {
    return this.stage.getByRole('button', { name: 'Clip', exact: true });
  }

  get confirmClip(): Locator {
    return this.stage.locator('.vp-clip-confirm');
  }

  get cancelClip(): Locator {
    return this.stage.locator('.vp-clip-cancel');
  }

  get clipHandles(): Locator {
    return this.stage.locator('.vp-clip-handle');
  }

  get clipStrip(): Locator {
    return this.stage.locator('.vp-clip-item');
  }

  get fullVod(): Locator {
    return this.stage.getByRole('button', { name: /Full VOD/ });
  }

  // Wait until the recording can be played.
  async waitUntilLoaded(): Promise<void> {
    await expect(this.time).toHaveText('0:00 / 1:00');
  }

  currentTime(): Promise<number> {
    return this.video.evaluate((v: HTMLVideoElement) => v.currentTime);
  }

  isPaused(): Promise<boolean> {
    return this.video.evaluate((v: HTMLVideoElement) => v.paused);
  }

  // Put the playhead somewhere without going through the controls, to set a test up.
  async jumpTo(seconds: number): Promise<void> {
    await this.video.evaluate((v: HTMLVideoElement, s) => {
      v.currentTime = s;
    }, seconds);
    await this.expectTime(seconds);
  }

  // Where a paused video stands.
  async expectTime(seconds: number): Promise<void> {
    await expect
      .poll(() => this.currentTime(), 'playhead of the paused video')
      .toBeCloseTo(seconds, 1);
  }

  // Does `action` and returns where it sent the playhead. Reading the time afterwards wouldn't do for
  // an action that also starts playback: by then the video has moved on.
  async jumpTargetOf(action: () => Promise<void>): Promise<number> {
    await this.video.evaluate((v: HTMLVideoElement) => {
      delete v.dataset.jumpedTo;
      v.addEventListener('seeking', () => (v.dataset.jumpedTo = String(v.currentTime)), {
        once: true,
      });
    });
    await action();
    await expect(this.video).toHaveAttribute('data-jumped-to');
    return Number(await this.video.getAttribute('data-jumped-to'));
  }
}
