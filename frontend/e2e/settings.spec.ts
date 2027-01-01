import { test, expect } from './support/test';

const ARCHIVE = { id: 'hdd', path: 'D:\\archive', capGb: 500 };

test.describe('storage caps', () => {
  test('a cleared or zero Max storage is refused, not saved as 10 GB', async ({
    core,
    recordingSettings: settings,
  }) => {
    await settings.open();

    for (const typed of ['0', '', '9']) {
      await settings.maxStorage.fill(typed);
      await settings.save.click();
      await expect(settings.alerts).toContainText('Enter a cap of at least 10 GB.');
      await expect(settings.maxStorage).toBeFocused();
    }
    await settings.maxStorage.press('Enter');
    await expect(settings.alerts).toBeVisible();
    expect(core.changes).toEqual([]);

    await settings.maxStorage.fill('300');
    await expect(settings.alerts).toHaveCount(0);
  });

  test('a cleared archive cap is refused too', async ({ core, recordingSettings: settings }) => {
    core.settings = { ...core.settings, storageLocations: [ARCHIVE] };
    await settings.open();

    await settings.driveCap(ARCHIVE.path).fill('');
    await settings.save.click();

    await expect(settings.alerts).toContainText('Enter a cap of at least 10 GB.');
    await expect(settings.driveCap(ARCHIVE.path)).toBeFocused();
    expect(core.changes).toEqual([]);
  });

  test('any whole number of gigabytes can be saved', async ({
    core,
    recordingSettings: settings,
  }) => {
    core.settings = { ...core.settings, storageLocations: [ARCHIVE] };
    await settings.open();

    await settings.maxStorage.fill('75');
    await settings.driveCap(ARCHIVE.path).fill('1001');
    await settings.save.click();

    await expect(settings.saved).toBeVisible();
    expect(core.settings.retentionCapGb).toBe(75);
    expect(core.settings.storageLocations).toEqual([{ ...ARCHIVE, capGb: 1001 }]);
  });
});

test.describe('a save that deletes recordings', () => {
  const GB = 1024 ** 3;

  test.beforeEach(({ core }) => {
    core.settings = { ...core.settings, retentionCapGb: 300 };
    core.usage = {
      drives: [
        {
          role: 'active',
          path: core.settings.videoDir ?? '',
          capBytes: 300 * GB,
          usedBytes: 280 * GB,
          starredBytes: 0,
          freeBytes: 500 * GB,
          totalBytes: 1000 * GB,
        },
      ],
      retired: [],
      totalBytes: 280 * GB,
      starredBytes: 0,
    };
  });

  test('asks first, with the amount, and saves on the second click', async ({
    page,
    core,
    recordingSettings: settings,
  }) => {
    await settings.open();
    await settings.maxStorage.fill('30');

    await settings.save.click();
    await expect(settings.alerts).toContainText(
      'Saving will permanently delete about 250 GB of unstarred recordings.',
    );
    expect(core.changes).toEqual([]);

    // The later click of a double click doesn't count, even when it lands on the new button.
    await settings.confirmSave.hover();
    await page.mouse.down({ clickCount: 2 });
    await page.mouse.up({ clickCount: 2 });
    await expect(settings.confirmSave).toBeVisible();
    expect(core.changes).toEqual([]);

    await settings.confirmSave.click();
    await expect(settings.saved).toBeVisible();
    expect(core.settings.retentionCapGb).toBe(30);
    expect(core.changes).toHaveLength(1);
  });

  test('can be cancelled, and an edit asks again', async ({
    core,
    recordingSettings: settings,
  }) => {
    await settings.open();
    await settings.maxStorage.fill('30');
    await settings.maxStorage.press('Enter');
    // A second Enter cancels rather than confirms.
    await expect(settings.cancel).toBeFocused();
    await settings.cancel.press('Enter');
    await expect(settings.alerts).toHaveCount(0);

    await settings.save.click();
    await expect(settings.confirmSave).toBeVisible();
    await settings.maxStorage.fill('40');
    await expect(settings.confirmSave).toHaveCount(0);
    await settings.save.click();
    await expect(settings.alerts).toContainText('about 240 GB');
    expect(core.changes).toEqual([]);
  });

  test('does not ask when everything still fits', async ({ core, recordingSettings: settings }) => {
    await settings.open();
    await settings.maxStorage.fill('290');
    await settings.save.click();
    await expect(settings.saved).toBeVisible();
    expect(core.settings.retentionCapGb).toBe(290);
  });

  test('counts what was recorded since the page opened', async ({
    core,
    recordingSettings: settings,
  }) => {
    const later = core.usage;
    core.usage = { drives: [], retired: [], totalBytes: 0, starredBytes: 0 };
    await settings.open();
    core.usage = later;
    await settings.maxStorage.fill('260');
    await settings.save.click();
    await expect(settings.alerts).toContainText('about 20 GB');
    expect(core.changes).toEqual([]);
  });

  test('asks when the new output folder is on a smaller drive', async ({
    core,
    recordingSettings: settings,
  }) => {
    core.driveSizes = { E: 100 * GB, F: 2000 * GB };
    await settings.open();
    await settings.outputFolder.fill('E:\\Videos & more');
    await settings.save.click();
    await expect(settings.alerts).toContainText('about 180 GB');
    expect(core.changes).toEqual([]);

    await settings.outputFolder.fill('F:\\Videos');
    await settings.save.click();
    await expect(settings.saved).toBeVisible();
    expect(core.settings.videoDir).toBe('F:\\Videos');
  });

  test('an edit while the usage is read calls the save off', async ({
    core,
    recordingSettings: settings,
  }) => {
    await settings.open();
    const release = core.holdUsageAnswer();
    await settings.maxStorage.fill('290');
    await settings.save.click();
    await expect(settings.saving).toBeDisabled();

    await settings.maxStorage.fill('30');
    await settings.save.click();
    release();
    // Only the second save is left, and it asks about its own cap.
    await expect(settings.alerts).toContainText('about 250 GB');
    expect(core.changes).toEqual([]);
  });

  test('asks without the amount when the usage is unknown', async ({
    core,
    recordingSettings: settings,
  }) => {
    core.usage = null;
    await settings.open();
    await settings.maxStorage.fill('290');
    await settings.save.click();
    await expect(settings.alerts).toContainText(
      'Saving may permanently delete unstarred recordings.',
    );
    expect(core.changes).toEqual([]);
  });
});
