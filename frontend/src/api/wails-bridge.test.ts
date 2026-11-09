import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

const host = vi.hoisted(() => ({
  BridgeToken: vi.fn(),
  OpenReleaseNotes: vi.fn(),
  SetLaunchAtLogin: vi.fn(),
}));
const events = vi.hoisted(() => ({ On: vi.fn() }));

vi.mock('@wailsio/runtime', () => ({ Events: events }));
vi.mock('../../bindings/github.com/raorbit/dota-recorder-go/internal/shell', () => ({
  Host: host,
}));

import { createBridge, installWailsBridge } from './wails-bridge';

afterEach(() => {
  vi.unstubAllGlobals();
  vi.clearAllMocks();
});

describe('createBridge', () => {
  it('points at the Go bridge and carries the token', () => {
    const bridge = createBridge('secret');

    expect(bridge.bridgeBase).toBe('http://127.0.0.1:3324');
    expect(bridge.healthUrl).toBe('http://127.0.0.1:3324/health');
    expect(bridge.wsUrl).toBe('ws://127.0.0.1:3324/ws');
    expect(bridge.bridgeToken).toBe('secret');
  });

  it('passes arguments through to the binding', () => {
    void createBridge('secret').setLaunchAtLogin(true);

    expect(host.SetLaunchAtLogin).toHaveBeenCalledWith(true);
  });

  it('sends an empty version when none is given, since Go has no undefined', () => {
    const bridge = createBridge('secret');

    void bridge.openReleaseNotes();
    void bridge.openReleaseNotes('1.2.3');

    expect(host.OpenReleaseNotes).toHaveBeenNthCalledWith(1, '');
    expect(host.OpenReleaseNotes).toHaveBeenNthCalledWith(2, '1.2.3');
  });

  it('forwards update events and hands back the unsubscribe', () => {
    const unsubscribe = vi.fn();
    events.On.mockReturnValue(unsubscribe);
    const received: unknown[] = [];

    const off = createBridge('secret').onUpdateState((state) => received.push(state));
    const handler = events.On.mock.calls[0]![1] as (event: { data: unknown }) => void;
    handler({ data: { status: 'checking' } });

    expect(events.On.mock.calls[0]![0]).toBe('updates:state');
    expect(received).toEqual([{ status: 'checking' }]);
    expect(off).toBe(unsubscribe);
  });
});

describe('installWailsBridge', () => {
  beforeEach(() => {
    vi.stubGlobal('window', {});
  });

  it('installs window.dotarec once the token arrives', async () => {
    host.BridgeToken.mockResolvedValue('secret');

    await installWailsBridge();

    expect(window.dotarec?.bridgeToken).toBe('secret');
  });

  it('leaves window.dotarec undefined outside Wails', async () => {
    host.BridgeToken.mockRejectedValue(new Error('no Go side'));

    await installWailsBridge();

    expect(window.dotarec).toBeUndefined();
  });
});
