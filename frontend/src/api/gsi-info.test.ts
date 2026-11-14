import { afterEach, describe, expect, it, vi } from 'vitest';
import { fetchGsiInfo } from './client';

// The setup panel names the GSI listener from GET /setup/gsi instead of a port of its own, so the
// parse is what stands between a bad body and a wrong address on screen.

function answer(body: unknown): void {
  vi.stubGlobal('window', {});
  vi.stubGlobal(
    'fetch',
    vi.fn(() => Promise.resolve({ ok: true, json: async () => body })),
  );
}

afterEach(() => {
  vi.unstubAllGlobals();
});

describe('fetchGsiInfo', () => {
  it('returns the listener address the core reports', async () => {
    answer({ listenerUri: 'http://127.0.0.1:3323/gsi' });
    await expect(fetchGsiInfo()).resolves.toEqual({ listenerUri: 'http://127.0.0.1:3323/gsi' });
  });

  it('asks the setup route for it', async () => {
    answer({ listenerUri: 'http://127.0.0.1:3323/gsi' });
    await fetchGsiInfo();
    const url = String(vi.mocked(fetch).mock.calls[0][0]);
    expect(url.endsWith('/setup/gsi')).toBe(true);
  });

  it('rejects a body without a usable address rather than showing a wrong one', async () => {
    for (const body of [{}, { listenerUri: 3323 }, { listenerUri: '  ' }, null]) {
      answer(body);
      await expect(fetchGsiInfo()).rejects.toThrow('malformed /setup/gsi payload');
    }
  });
});
