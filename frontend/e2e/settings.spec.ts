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
