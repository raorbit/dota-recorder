import { test, expect } from './support/test';
import {
  clip,
  EVENING,
  HOUR,
  rankedMatch,
  sweptMatch,
  turboMatch,
  unsortedMatch,
} from './support/sample-data';

test.describe('browsing', () => {
  test('lists ranked recordings with their details, newest first', async ({ core, library }) => {
    core.matches = [
      rankedMatch(1, { hero: 'npc_dota_hero_axe', playedAt: EVENING }),
      rankedMatch(2, {
        hero: 'npc_dota_hero_lina',
        playedAt: EVENING + HOUR,
        result: 'loss',
        kills: 3,
        deaths: 9,
        assists: 7,
        gpm: 412,
        mmrDelta: -25,
      }),
    ];
    await library.open();

    await expect(library.names).toHaveText(['Lina', 'Axe']);
    const lina = library.row('Lina');
    await expect(lina).toContainText('LOSS');
    await expect(lina).toContainText('3 / 9 / 7');
    await expect(lina).toContainText('412');
    await expect(lina).toContainText('-25');
    await expect(lina).toContainText('21:00 · 01 Oct');
  });

  test('each tab shows its own recordings and count', async ({ core, library }) => {
    core.matches = [
      rankedMatch(1, { hero: 'npc_dota_hero_axe' }),
      rankedMatch(2, { hero: 'npc_dota_hero_lina' }),
      turboMatch(3, { hero: 'npc_dota_hero_pudge' }),
    ];
    await library.open();

    await expect(library.tabCount('Ranked')).toHaveText('2');
    await expect(library.tabCount('Turbo')).toHaveText('1');

    await library.tab('Turbo').click();
    await expect(library.names).toHaveText(['Pudge']);
  });

  test('Midway and Unsorted appear only when they hold something', async ({ core, library }) => {
    core.matches = [rankedMatch(1)];
    await library.open();
    await expect(library.tab('Ranked')).toBeVisible();
    await expect(library.tab('Midway')).toHaveCount(0);
    await expect(library.tab('Unsorted')).toHaveCount(0);

    // An event game that ends while the window is open.
    core.matches = [...core.matches, turboMatch(2, { lobbyType: 12, gameMode: 19 })];
    core.send('match.recorded', { id: 2 });
    await expect(library.tabCount('Midway')).toHaveText('1');
  });

  test('an empty library says how recordings get there', async ({ core, library }) => {
    core.matches = [];
    await library.open();
    await expect(library.body).toContainText('No recordings here yet');
    await expect(library.body).toContainText('Recordings appear automatically');
  });

  test('an empty library that never heard from Dota shows the setup steps', async ({
    page,
    core,
    library,
  }) => {
    core.status = {
      ...core.status,
      gsi: { connected: false, lastFrameAgoMs: null, everReceived: false },
    };
    await library.open();
    await expect(library.body).toContainText('Set up automatically');
    await expect(library.body).toContainText('-gamestateintegration');

    await library.body.getByRole('button', { name: 'Open Game State Integration' }).click();
    await expect(page.getByRole('heading', { name: 'Game State Integration' })).toBeVisible();

    // Dota has been restarted with the option, and its first frame came in.
    await library.tab('Ranked').click();
    core.setStatus({ gsi: { connected: true, lastFrameAgoMs: 100, everReceived: true } });
    await expect(library.body).toContainText('Recordings appear automatically');
    await expect(library.body).not.toContainText('Set up automatically');
  });
});

test.describe('finding a recording', () => {
  test.beforeEach(async ({ core, library }) => {
    core.matches = [
      rankedMatch(1, { hero: 'npc_dota_hero_axe', result: 'win', gpm: 450 }),
      rankedMatch(2, { hero: 'npc_dota_hero_nevermore', result: 'loss', gpm: 700 }),
      rankedMatch(3, { hero: 'npc_dota_hero_pudge', result: 'win', gpm: 300 }),
    ];
    await library.open();
    await expect(library.names).toHaveText(['Pudge', 'Shadow Fiend', 'Axe']);
  });

  test('Wins and Losses show only those games', async ({ library }) => {
    await library.resultFilter('Wins').click();
    await expect(library.names).toHaveText(['Pudge', 'Axe']);

    await library.resultFilter('Losses').click();
    await expect(library.names).toHaveText(['Shadow Fiend']);

    await library.resultFilter('All').click();
    await expect(library.names).toHaveCount(3);
  });

  test('search finds a hero by the name players use', async ({ library }) => {
    // Dota's own files call Shadow Fiend "nevermore".
    await library.search.fill('shadow');
    await expect(library.names).toHaveText(['Shadow Fiend']);
  });

  test('search finds a game by its match ID', async ({ library }) => {
    await library.search.fill('8000000003');
    await expect(library.names).toHaveText(['Pudge']);
  });

  test('a search with no results says so', async ({ library }) => {
    await library.search.fill('techies');
    await expect(library.rows).toHaveCount(0);
    await expect(library.body).toContainText('No matches fit the current filters.');
  });

  test('clicking a header sorts, clicking again reverses, and the order survives a reload', async ({
    page,
    library,
  }) => {
    await library.header('gpm').click();
    await expect(library.names).toHaveText(['Shadow Fiend', 'Axe', 'Pudge']);

    await library.header('gpm').click();
    await expect(library.names).toHaveText(['Pudge', 'Axe', 'Shadow Fiend']);

    await page.reload();
    await expect(library.names).toHaveText(['Pudge', 'Axe', 'Shadow Fiend']);
  });

  test('a column added on one tab stays there after a reload and leaves other tabs alone', async ({
    page,
    core,
    library,
  }) => {
    await expect(library.header('duration')).toHaveCount(0);
    await page.getByRole('button', { name: 'Columns' }).click();
    await page.getByRole('checkbox', { name: 'Duration' }).check();
    await page.keyboard.press('Escape');
    await expect(library.header('duration')).toBeVisible();

    core.matches = [...core.matches, turboMatch(4)];
    await page.reload();
    await expect(library.header('duration')).toBeVisible();
    await library.tab('Turbo').click();
    await expect(library.rows).toHaveCount(1);
    await expect(library.header('duration')).toHaveCount(0);
  });
});

test.describe('starring', () => {
  test('a star is saved', async ({ core, library }) => {
    core.matches = [rankedMatch(1, { hero: 'npc_dota_hero_axe' })];
    await library.open();

    await library.star('Axe').click();
    await expect(library.star('Axe')).toHaveAttribute('aria-pressed', 'true');
    await expect
      .poll(() => core.changes)
      .toEqual([{ method: 'PATCH', path: '/matches/1', body: { starred: true } }]);
  });

  test('a star that could not be saved goes away again', async ({ core, library }) => {
    core.matches = [rankedMatch(1, { hero: 'npc_dota_hero_axe' })];
    core.answerNext('PATCH /matches/1', { status: 500, message: 'The disk is full' });
    await library.open();

    await library.star('Axe').click();
    await expect.poll(() => core.changes).toHaveLength(1);
    await expect(library.star('Axe')).toHaveAttribute('aria-pressed', 'false');
  });
});

test.describe('deleting', () => {
  test('takes two clicks, and the first one deletes nothing', async ({ core, library }) => {
    core.matches = [
      rankedMatch(1, { hero: 'npc_dota_hero_axe' }),
      rankedMatch(2, { hero: 'npc_dota_hero_lina' }),
    ];
    await library.open();

    await library.openMenu('Axe');
    await library.menuItem('Delete recording').click();
    await expect(library.menuItem('Click to confirm delete')).toBeVisible();
    expect(core.changes).toEqual([]);

    await library.menuItem('Click to confirm delete').click();
    await expect(library.names).toHaveText(['Lina']);
    await expect(library.tabCount('Ranked')).toHaveText('1');
    expect(core.changes).toEqual([{ method: 'DELETE', path: '/matches/1', body: null }]);
  });

  test('closing the menu after the first click cancels the delete', async ({
    page,
    core,
    library,
  }) => {
    core.matches = [rankedMatch(1, { hero: 'npc_dota_hero_axe' })];
    await library.open();

    await library.openMenu('Axe');
    await library.menuItem('Delete recording').click();
    await page.keyboard.press('Escape');

    // The next time, it asks again from the start.
    await library.openMenu('Axe');
    await expect(library.menuItem('Delete recording')).toBeVisible();
    expect(core.changes).toEqual([]);
  });

  test('keeps the clips cut from the recording', async ({ core, library }) => {
    core.matches = [rankedMatch(1, { hero: 'npc_dota_hero_axe' })];
    core.clips = [clip(1, 1, { label: 'Five-man call' })];
    await library.open();

    await library.openMenu('Axe');
    await library.menuItem('Delete recording (keeps 1 clip)').click();
    await library.menuItem('Click to confirm delete').click();

    // The row stays, because its clip still belongs to it. What's left to delete is the clip.
    await library.openMenu('Axe');
    await expect(library.menuItem('Delete its 1 clip first')).toBeVisible();
    await expect(library.tabCount('Clips')).toHaveText('1');
  });

  test('a delete that fails says why and keeps the row', async ({ page, core, library }) => {
    core.matches = [rankedMatch(1, { hero: 'npc_dota_hero_axe' })];
    core.answerNext('DELETE /matches/1', {
      status: 500,
      message: 'The file is open in another program',
    });
    await library.open();

    await library.openMenu('Axe');
    await library.menuItem('Delete recording').click();
    await library.menuItem('Click to confirm delete').click();

    await expect(library.errorBanner).toContainText(
      'The recording was not deleted: The file is open in another program',
    );
    await expect(library.names).toHaveText(['Axe']);

    await page.getByRole('button', { name: 'Dismiss delete failure' }).click();
    await expect(library.errorBanner).toHaveCount(0);
  });

  test('a delete that has to wait shows as "Deleting…" until it is done', async ({
    core,
    library,
  }) => {
    core.matches = [
      rankedMatch(1, { hero: 'npc_dota_hero_axe' }),
      rankedMatch(2, { hero: 'npc_dota_hero_lina' }),
    ];
    // The core is busy moving recordings to another drive, so it takes the delete for later.
    core.answerNext('DELETE /matches/1', 'queue');
    await library.open();

    await library.openMenu('Axe');
    await library.menuItem('Delete recording').click();
    await library.menuItem('Click to confirm delete').click();
    await expect(library.row('Axe')).toContainText('Deleting…');

    // It can't be deleted a second time meanwhile.
    await library.openMenu('Axe');
    await expect(library.menuItem('Deleting…')).toBeDisabled();

    core.finishDelete(1);
    await expect(library.names).toHaveText(['Lina']);
  });

  test('Ctrl-click picks several recordings to delete together', async ({ core, library }) => {
    core.matches = [
      rankedMatch(1, { hero: 'npc_dota_hero_axe' }),
      rankedMatch(2, { hero: 'npc_dota_hero_lina' }),
      rankedMatch(3, { hero: 'npc_dota_hero_pudge' }),
    ];
    await library.open();

    await library.row('Axe').click({ modifiers: ['ControlOrMeta'] });
    await library.row('Pudge').click({ modifiers: ['ControlOrMeta'] });
    await library.openMenu('Pudge');
    await library.menuItem('Delete 2 recordings').click();
    await library.menuItem('Click to confirm delete (2)').click();

    await expect(library.names).toHaveText(['Lina']);
    expect(core.changes.map((c) => c.path).sort()).toEqual(['/matches/1', '/matches/3']);
  });
});

test.describe('live updates', () => {
  test('a new recording shows up by itself, then moves to its tab once its details arrive', async ({
    core,
    library,
  }) => {
    core.matches = [rankedMatch(1, { hero: 'npc_dota_hero_axe' })];
    await library.open();
    await expect(library.names).toHaveText(['Axe']);

    core.matches = [unsortedMatch(2, { hero: 'npc_dota_hero_lina' }), ...core.matches];
    core.send('match.recorded', { id: 2 });
    await expect(library.tabCount('Unsorted')).toHaveText('1');
    await library.tab('Unsorted').click();
    await expect(library.names).toHaveText(['Lina']);

    core.matches = [rankedMatch(2, { hero: 'npc_dota_hero_lina' }), ...core.matches.slice(1)];
    core.send('match.enriched', { id: 2 });
    await expect(library.tab('Unsorted')).toHaveCount(0);
    await library.tab('Ranked').click();
    await expect(library.names).toHaveText(['Lina', 'Axe']);
  });

  test('a game whose details never came can be looked up again', async ({ core, library }) => {
    core.matches = [unsortedMatch(1, { hero: 'npc_dota_hero_axe', enrichmentState: 'failed' })];
    await library.open();
    await library.tab('Unsorted').click();

    await library.openMenu('Axe');
    await library.menuItem('Retry enrichment').click();
    await expect
      .poll(() => core.changes)
      .toEqual([{ method: 'POST', path: '/matches/1/enrich', body: null }]);

    // It is being looked up now, so the menu no longer offers it.
    await library.openMenu('Axe');
    await expect(library.menuItem('Open in player')).toBeVisible();
    await expect(library.menuItem('Retry enrichment')).toHaveCount(0);
  });

  test('says so when the recorder cannot be reached', async ({ page, core, library }) => {
    await core.goAway();
    await page.goto('/');
    await expect(library.body).toContainText('Could not reach the recorder core. Is it running?');
    await expect(library.recorderStatus).toHaveText('connecting…');
  });

  test('catches up on what it missed after losing the connection', async ({ core, library }) => {
    core.matches = [rankedMatch(1, { hero: 'npc_dota_hero_axe' })];
    await library.open();
    await expect(library.recorderStatus).toHaveText('Watching · GSI ok');

    await core.goAway();
    await expect(library.recorderStatus).toHaveText('connecting…');
    core.matches = [rankedMatch(2, { hero: 'npc_dota_hero_lina' }), ...core.matches];
    core.comeBack();

    await expect(library.recorderStatus).toHaveText('Watching · GSI ok');
    await expect(library.names).toHaveText(['Lina', 'Axe']);
  });

  test('a nearly full drive says that recording will stop', async ({ core, library }) => {
    core.status = {
      ...core.status,
      storage: {
        lowDisk: {
          freeBytes: 2 * 1024 ** 3,
          thresholdBytes: 5 * 1024 ** 3,
          message: 'Low disk space',
          observedAtMs: Date.now(),
        },
      },
    };
    await library.open();
    await expect(library.diskWarning).toContainText('2 GB free');
    await expect(library.diskWarning).toContainText(
      'Recording stops when the drive is full. Lower Max storage or delete recordings.',
    );
  });

  test('stopping a live recording takes two clicks', async ({ page, core, library }) => {
    core.setStatus({ obs: { ...core.status.obs, connected: true, recording: true } });
    await library.open();
    await expect(library.recorderStatus).toHaveText('Recording · live');

    await page.getByRole('button', { name: 'Stop recording' }).click();
    expect(core.changes).toEqual([]);

    await page.getByRole('button', { name: 'Confirm stop?' }).click();
    await expect(library.recorderStatus).toHaveText('Watching · GSI ok');
    expect(core.changes).toEqual([{ method: 'POST', path: '/recording/stop', body: null }]);
  });

  test('says when a live match is not being recorded, and when it is again', async ({
    core,
    library,
  }) => {
    core.status = { ...core.status, problem: { reason: 'obsNotConnected', matchId: 111 } };
    await library.open();
    await expect(library.recorderStatus).toHaveText('Not recording');
    await expect(library.recorderWarning).toContainText('This match isn’t being recorded.');
    await expect(library.recorderWarning).toContainText('antivirus');

    core.setStatus({
      problem: null,
      obs: { ...core.status.obs, connected: true, recording: true },
    });
    await expect(library.recorderStatus).toHaveText('Recording · live');
    await expect(library.recorderWarning).toHaveCount(0);
  });

  test('a match that is not being recorded shows over an older recording OBS holds on to', async ({
    core,
    library,
    page,
  }) => {
    core.status = {
      ...core.status,
      problem: { reason: 'obsStartFailed', matchId: 111 },
      obs: { ...core.status.obs, connected: true, recording: true },
    };
    await library.open();
    await expect(library.recorderStatus).toHaveText('Not recording');
    await expect(page.getByRole('button', { name: 'Stop recording' })).toBeVisible();
  });

  test('a black recording comes with what to check, during it and after', async ({
    core,
    library,
  }) => {
    const live = { ...core.status.obs, connected: true, recording: true, captureBlack: true };
    core.status = { ...core.status, obs: live };
    await library.open();
    await expect(library.recorderWarning).toContainText('Capture looks black');
    await expect(library.recorderWarning).toContainText('runs as administrator');

    core.setStatus({ obs: { ...live, recording: false } });
    await expect(library.recorderWarning).toContainText('The last recording looked black');
    await expect(library.recorderWarning).toContainText('another OBS or clip app');
  });

  test('a Dota that sends no match data leads to setup', async ({ page, core, library }) => {
    core.status = {
      ...core.status,
      gsi: { connected: false, lastFrameAgoMs: null },
      problem: { reason: 'noMatchData', matchId: null },
    };
    await library.open();
    await expect(library.recorderStatus).toHaveText('No match data');

    await library.recorderWarning.getByRole('button', { name: 'Finish setup' }).click();
    await expect(page.getByRole('heading', { name: 'Game State Integration' })).toBeVisible();
  });
});

test('a recording whose video was removed keeps its details', async ({ core, library }) => {
  core.matches = [sweptMatch(1, { hero: 'npc_dota_hero_axe', kills: 12 })];
  await library.open();
  await expect(library.row('Axe')).toContainText('12 / 2 / 15');
});
