import { test, expect } from './support/test';
import type { Settings } from '../src/api/client';

const CORS = {
  'access-control-allow-origin': '*',
  'access-control-allow-methods': '*',
  'access-control-allow-headers': '*',
};

// A fresh install's settings.
const fresh: Settings = {
  resolution: '1920x1080',
  encoder: '',
  retentionCapGb: 50,
  videoDir: 'C:\\Videos',
  accountId: null,
  audioSources: [],
  fps: 30,
  quality: 'Stream',
  format: 'hybrid_mp4',
  storageLocations: [],
  autoClipOnRampage: false,
  clipPaddingSeconds: 45,
  recordDemoMatches: false,
  recordWatchedGames: false,
  autoEncoderFallbackFrom: null,
};

test('recording watched games is off until it is switched on and saved', async ({
  page,
  library,
}) => {
  let saved: Settings = fresh;
  await page.route('http://127.0.0.1:3224/settings', async (route) => {
    const method = route.request().method();
    if (method === 'OPTIONS') return route.fulfill({ status: 204, headers: CORS });
    if (method === 'PUT') {
      saved = { ...saved, ...(route.request().postDataJSON() as Partial<Settings>) };
    }
    return route.fulfill({ status: 200, headers: CORS, json: saved });
  });
  await library.open();
  await page.getByRole('button', { name: 'Recording', exact: true }).click();

  const watched = page.getByRole('switch', { name: 'Record watched games' });
  await expect(watched).not.toBeChecked();
  await watched.click();
  await expect(watched).toBeChecked();
  await page.getByRole('button', { name: 'Save changes' }).click();

  await expect(page.getByText('Saved', { exact: true })).toBeVisible();
  await expect(watched).toBeChecked();
  expect(saved.recordWatchedGames).toBe(true);
  expect(saved.recordDemoMatches).toBe(false);
});
