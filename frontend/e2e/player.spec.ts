import { test, expect } from './support/test';
import {
  clip,
  EVENING,
  marker,
  pause,
  rankedMatch,
  sweptMatch,
  VOD_SECONDS,
} from './support/sample-data';

test.describe('playing a recording', () => {
  test.beforeEach(async ({ core, library, player }) => {
    // OpenDota's length for the game (40 s) is shorter than the video (60 s), as it is in real life:
    // the recording also covers the draft and the scoreboard.
    core.matches = [rankedMatch(1, { hero: 'npc_dota_hero_axe', durationS: 40 })];
    core.markers.set(1, [
      marker(1, 'kill', 15, 5),
      marker(2, 'death', 30, 20),
      marker(3, 'assist', 40, 30),
      marker(4, 'roshan', 45, 35),
      marker(5, 'death', 3, -7),
    ]);
    await library.open();
    await library.row('Axe').click();
    await player.waitUntilLoaded();
  });

  test('opens on the recording, paused at the start', async ({ player }) => {
    await expect(player.title).toHaveText('Axe · Ranked');
    await expect(player.placeholder).toHaveCount(0);
    expect(await player.isPaused()).toBe(true);
    // The time shown is the video's own length, not OpenDota's.
    await expect(player.time).toHaveText('0:00 / 1:00');
  });

  test('plays and pauses', async ({ player }) => {
    await player.playButton.click();
    await expect.poll(() => player.currentTime()).toBeGreaterThan(0.5);

    await player.pauseButton.click();
    await expect(player.playButton).toBeVisible();
    expect(await player.isPaused()).toBe(true);
  });

  test('Space pauses and resumes, but never starts a recording that was only opened', async ({
    page,
    player,
  }) => {
    await page.keyboard.press('Space');
    expect(await player.isPaused()).toBe(true);

    await player.playButton.click();
    await expect(player.pauseButton).toBeVisible();
    await page.keyboard.press('Space');
    await expect(player.playButton).toBeVisible();
    await page.keyboard.press('Space');
    await expect(player.pauseButton).toBeVisible();
  });

  test('the arrow keys jump ten seconds and stop at both ends', async ({ page, player }) => {
    await player.jumpTo(25);
    await page.keyboard.press('ArrowRight');
    await player.expectTime(35);
    await page.keyboard.press('ArrowLeft');
    await player.expectTime(25);

    await player.jumpTo(4);
    await page.keyboard.press('ArrowLeft');
    await player.expectTime(0);

    await player.jumpTo(55);
    await page.keyboard.press('ArrowRight');
    await player.expectTime(VOD_SECONDS);
  });

  test('typing in the search box does not move the video', async ({ page, library, player }) => {
    await player.jumpTo(25);
    await library.search.fill('axe');
    await page.keyboard.press('ArrowLeft');
    await page.keyboard.press('Space');
    await expect(library.search).toHaveValue(/ /);
    expect(await player.currentTime()).toBe(25);
    expect(await player.isPaused()).toBe(true);
  });

  test('clicking the bar goes to that moment', async ({ player }) => {
    // Two thirds along, where no marker is in the way.
    const { width, height } = (await player.scrubBar.boundingBox())!;
    const target = await player.jumpTargetOf(() =>
      player.scrubBar.click({ position: { x: (width * 2) / 3, y: height / 2 } }),
    );
    // To the nearest half second: a pixel of the bar is a little under a tenth of one.
    expect(target).toBeCloseTo((VOD_SECONDS * 2) / 3, 0);
  });

  test('mutes and unmutes', async ({ player }) => {
    const muted = (): Promise<boolean> => player.video.evaluate((v: HTMLVideoElement) => v.muted);
    await player.stage.getByRole('button', { name: 'Mute', exact: true }).click();
    expect(await muted()).toBe(true);
    await player.stage.getByRole('button', { name: 'Unmute', exact: true }).click();
    expect(await muted()).toBe(false);
  });

  test('marks kills, deaths and Roshan at their moment, and leaves assists out', async ({
    player,
  }) => {
    await expect(player.markers).toHaveCount(4);
    await expect(player.marker('assist · 0:30')).toHaveCount(0);

    const kinds: [string, string, number][] = [
      ['kill · 0:05', 'kill', 15],
      ['death · 0:20', 'death', 30],
      ['roshan · 0:35', 'roshan', 45],
      ['death · -0:07', 'death', 3],
    ];
    const bar = (await player.scrubBar.boundingBox())!;
    for (const [title, kind, seconds] of kinds) {
      await expect(player.marker(title)).toHaveAttribute('data-kind', kind);
      const box = (await player.marker(title).boundingBox())!;
      // Placed by the video's 60 s, not OpenDota's 40 s, to within a third of a second.
      expect((box.x - bar.x) / bar.width).toBeCloseTo(seconds / VOD_SECONDS, 2);
    }
  });

  test('clicking a death plays from five seconds before it', async ({ player }) => {
    expect(await player.jumpTargetOf(() => player.marker('death · 0:20').click())).toBe(25);
    await expect(player.pauseButton).toBeVisible();
  });

  test('a marker in the first seconds plays from the start', async ({ player }) => {
    await player.jumpTo(20);
    expect(await player.jumpTargetOf(() => player.marker('death · -0:07').click())).toBe(0);
    await expect(player.pauseButton).toBeVisible();
  });
});

test('shades the time the game was paused', async ({ core, library, player }) => {
  core.matches = [rankedMatch(1, { hero: 'npc_dota_hero_axe', recordStartedWallMs: EVENING })];
  // Paused from 0:15 to 0:30 of the video.
  core.pauses.set(1, [pause(1, EVENING + 15_000, EVENING + 30_000)]);
  await library.open();
  await library.row('Axe').click();
  await player.waitUntilLoaded();

  await expect(player.pauses).toHaveCount(1);
  await expect(player.pauses).toHaveAttribute('style', /left: 25%; width: 25%/);
});

test('switching recordings starts the new one from the beginning', async ({
  core,
  library,
  player,
}) => {
  core.matches = [
    rankedMatch(1, { hero: 'npc_dota_hero_axe' }),
    rankedMatch(2, { hero: 'npc_dota_hero_lina' }),
  ];
  core.markers.set(1, [marker(1, 'kill', 15, 5)]);
  await library.open();
  await library.row('Axe').click();
  await player.waitUntilLoaded();
  await player.jumpTo(30);
  await expect(player.markers).toHaveCount(1);

  await library.row('Lina').click();
  await expect(player.title).toHaveText('Lina · Ranked');
  await player.waitUntilLoaded();
  await expect(player.markers).toHaveCount(0);
});

test.describe('a recording whose video was removed', () => {
  test('says so and cannot be clipped, but still shows its markers', async ({
    core,
    library,
    player,
  }) => {
    core.matches = [sweptMatch(1, { hero: 'npc_dota_hero_axe' })];
    core.markers.set(1, [marker(1, 'death', 20, 10)]);
    await library.open();
    await library.row('Axe').click();

    await expect(player.placeholder).toContainText('recording removed');
    await expect(player.placeholder).toContainText('Axe · Ranked');
    await expect(player.scissors).toHaveAttribute('aria-disabled', 'true');
    await expect(player.markers).toHaveCount(1);
  });

  test('stops playing when the video is removed while it is open', async ({
    core,
    library,
    player,
  }) => {
    core.matches = [rankedMatch(1, { hero: 'npc_dota_hero_axe' })];
    await library.open();
    await library.row('Axe').click();
    await player.waitUntilLoaded();
    await player.playButton.click();
    await expect(player.pauseButton).toBeVisible();

    // The hourly clean-up frees some disk space.
    core.updateMatch(1, { videoPath: null, fileSizeBytes: null });
    core.send('retention.swept', { deletedIds: [1] });

    await expect(player.placeholder).toContainText('recording removed');
    await expect(player.playButton).toBeVisible();
    expect(await player.isPaused()).toBe(true);
  });
});

test.describe('clips', () => {
  test('cuts a clip around the playhead and follows it until it is ready', async ({
    core,
    library,
    player,
  }) => {
    core.matches = [rankedMatch(1, { hero: 'npc_dota_hero_axe' })];
    await library.open();
    await library.row('Axe').click();
    await player.waitUntilLoaded();
    await player.jumpTo(20);

    // Two seconds before the playhead to eight seconds after it.
    await player.scissors.click();
    await expect(player.clipHandles).toHaveCount(2);
    await player.confirmClip.click();
    await expect(player.clipStrip).toHaveCount(1);
    expect(core.changes).toEqual([
      { method: 'POST', path: '/matches/1/clips', body: { startOffsetS: 18, endOffsetS: 28 } },
    ]);
    await expect(player.clipStrip).toContainText('10s');

    core.send('clip.progress', { clipId: 1, parentMatchId: 1, percent: 40 });
    await expect(player.clipStrip).toContainText('40%');

    core.updateClip(1, { status: 'ready', videoPath: 'C:\\Videos\\Sample\\clip-1.mp4' });
    core.send('clip.ready', { clipId: 1, parentMatchId: 1, status: 'ready', videoPath: null });
    await expect(player.clipStrip).toHaveAttribute('data-status', 'ready');
    await expect(library.tabCount('Clips')).toHaveText('1');
  });

  // The core announces a new clip before it answers the cut, so the strip can already list the clip
  // when the answer brings it again.
  test('a new clip shows once when its announcement beats the answer', async ({
    core,
    library,
    player,
  }) => {
    core.matches = [rankedMatch(1, { hero: 'npc_dota_hero_axe' })];
    await library.open();
    await library.row('Axe').click();
    await player.waitUntilLoaded();
    await player.jumpTo(20);
    await player.scissors.click();

    const answer = core.holdClipAnswer();
    await player.confirmClip.click();
    await expect(player.clipStrip).toHaveCount(1);
    await expect(player.clipHandles).toHaveCount(2);

    // The handles go away once the answer is in.
    answer();
    await expect(player.clipHandles).toHaveCount(0);
    await expect(player.clipStrip).toHaveCount(1);
  });

  test('a clip stays with its match when another is opened before the answer', async ({
    page,
    core,
    library,
    player,
  }) => {
    core.matches = [
      rankedMatch(1, { hero: 'npc_dota_hero_axe' }),
      rankedMatch(2, { hero: 'npc_dota_hero_lina' }),
    ];
    core.clips = [clip(1, 2, { label: 'Lina clip' })];
    await library.open();
    await library.row('Axe').click();
    await player.waitUntilLoaded();
    await player.jumpTo(20);
    await player.scissors.click();

    const answer = core.holdClipAnswer();
    const answered = page.waitForResponse((r) => r.request().method() === 'POST');
    await player.confirmClip.click();
    await library.row('Lina').click();
    await expect(player.title).toHaveText('Lina · Ranked');
    await player.waitUntilLoaded();
    await expect(player.clipStrip).toHaveCount(1);
    await player.scissors.click();
    await expect(player.clipHandles).toHaveCount(2);

    // Nothing on the page should change, so give the app a moment to get it wrong.
    answer();
    await (await answered).finished();
    await page.evaluate(() => new Promise((done) => setTimeout(done, 200)));
    await expect(player.clipStrip).toHaveCount(1);
    await expect(player.clipStrip).toContainText('Lina clip');
    await expect(player.clipHandles).toHaveCount(2);

    await library.row('Axe').click();
    await expect(player.title).toHaveText('Axe · Ranked');
    await expect(player.clipStrip).toHaveCount(1);
    await expect(player.clipStrip).toContainText('10s');
  });

  test('dragging a handle changes where the clip ends', async ({ page, core, library, player }) => {
    core.matches = [rankedMatch(1, { hero: 'npc_dota_hero_axe' })];
    await library.open();
    await library.row('Axe').click();
    await player.waitUntilLoaded();
    await player.jumpTo(20);
    await player.scissors.click();

    const bar = (await player.scrubBar.boundingBox())!;
    const end = (await player.clipHandles.last().boundingBox())!;
    const y = bar.y + bar.height / 2;
    await page.mouse.move(end.x + end.width / 2, y);
    await page.mouse.down();
    await page.mouse.move(bar.x + bar.width * 0.75, y, { steps: 5 });
    await page.mouse.up();
    await player.confirmClip.click();

    await expect(player.clipStrip).toHaveCount(1);
    const body = core.changes[0]!.body as { startOffsetS: number; endOffsetS: number };
    expect(body.startOffsetS).toBe(18);
    expect(body.endOffsetS).toBeCloseTo(45, 0);
  });

  test('Cancel leaves the recording unclipped', async ({ core, library, player }) => {
    core.matches = [rankedMatch(1, { hero: 'npc_dota_hero_axe' })];
    await library.open();
    await library.row('Axe').click();
    await player.waitUntilLoaded();

    await player.scissors.click();
    await player.cancelClip.click();
    await expect(player.clipHandles).toHaveCount(0);
    expect(core.changes).toEqual([]);
  });

  test('a clip plays without the markers, and Full VOD brings them back', async ({
    core,
    library,
    player,
  }) => {
    core.matches = [rankedMatch(1, { hero: 'npc_dota_hero_axe' })];
    core.markers.set(1, [marker(1, 'kill', 15, 5)]);
    core.clips = [clip(1, 1, { label: 'Five-man call' })];
    await library.open();
    await library.row('Axe').click();
    await player.waitUntilLoaded();
    await expect(player.markers).toHaveCount(1);

    await player.stage.getByRole('button', { name: 'Play clip Five-man call' }).click();
    await expect(player.video).toHaveAttribute('src', /\/clips\/1\/video\/stream/);
    await expect(player.pauseButton).toBeVisible();
    // The markers belong to the whole recording, so they'd be in the wrong place over a clip.
    await expect(player.markers).toHaveCount(0);

    await player.fullVod.click();
    await expect(player.video).toHaveAttribute('src', /\/matches\/1\/video\/stream/);
    await expect(player.markers).toHaveCount(1);
  });

  test('a clip opened from the Clips tab starts playing', async ({ core, library, player }) => {
    core.matches = [rankedMatch(1, { hero: 'npc_dota_hero_axe' })];
    core.clips = [clip(1, 1, { label: 'Five-man call' })];
    await library.open();
    await library.tab('Clips').click();
    await library.row('Five-man call').click();

    await expect(player.title).toHaveText('Axe · Ranked');
    await expect(player.video).toHaveAttribute('src', /\/clips\/1\/video\/stream/);
    await expect(player.pauseButton).toBeVisible();
  });

  test('deleting the clip that is playing goes back to the recording', async ({
    core,
    library,
    player,
  }) => {
    core.matches = [rankedMatch(1, { hero: 'npc_dota_hero_axe' })];
    core.clips = [clip(1, 1, { label: 'Five-man call' })];
    await library.open();
    await library.row('Axe').click();
    await player.waitUntilLoaded();
    await player.stage.getByRole('button', { name: 'Play clip Five-man call' }).click();
    await expect(player.video).toHaveAttribute('src', /\/clips\/1\/video\/stream/);

    await player.clipStrip.click({ button: 'right' });
    await library.menuItem('Delete clip').click();
    expect(core.changes).toEqual([]);
    await library.menuItem('Click to confirm delete').click();

    await expect(player.clipStrip).toHaveCount(0);
    await expect(player.video).toHaveAttribute('src', /\/matches\/1\/video\/stream/);
    await expect(library.tabCount('Clips')).toHaveText('0');
  });
});
