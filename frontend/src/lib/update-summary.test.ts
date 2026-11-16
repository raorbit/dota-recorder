import { describe, expect, it } from 'vitest';
import { updateSummary } from './update-summary';

describe('updateSummary', () => {
  it("doesn't claim up to date before a check has finished", () => {
    expect(updateSummary(null, true).title).toBe('Not checked yet');
    expect(updateSummary({ status: 'idle' }, true).title).toBe('Not checked yet');
  });

  it('says why an available update is not downloading', () => {
    expect(
      updateSummary({ status: 'available', version: '0.3.0', recording: true }, true).desc,
    ).toContain('not recording');
    expect(updateSummary({ status: 'available', version: '0.3.0' }, false).desc).toContain(
      'Turn on Automatic updates',
    );
  });

  it('offers the unattended install only while automatic updates are on', () => {
    const ready = { status: 'downloaded', version: '0.3.0' } as const;
    expect(updateSummary(ready, true).title).toBe('Update ready — v0.3.0');
    expect(updateSummary(ready, true).desc).toContain('installs on its own');
    expect(updateSummary(ready, false).desc).not.toContain('installs on its own');
  });

  it("says when a downloaded update's installer wouldn't start, and not that it installs on its own", () => {
    const error =
      "The installer wouldn't start, so the update wasn't installed. Antivirus or a security setting may be blocking it. What went wrong: Access is denied.";
    const summary = updateSummary({ status: 'downloaded', version: '0.3.0', error }, true);
    expect(summary.title).toBe("Update couldn't install — v0.3.0");
    expect(summary.desc).toBe(error);
    expect(summary.desc).not.toContain('installs on its own');
  });

  it('shows a failed check with its message', () => {
    expect(
      updateSummary({ status: 'error', error: 'read the release feed: HTTP 503' }, true),
    ).toEqual({
      title: 'Update check failed',
      desc: 'read the release feed: HTTP 503',
    });
  });
});
