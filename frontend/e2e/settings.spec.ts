import { test, expect } from './support/test';

const ARCHIVE = { id: 'hdd', path: 'D:\\archive', capGb: 500 };

test.describe('storage caps', () => {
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
