// 审核中心总览（/admin/review）、预设筛选直达、清零接力引导与 PJAX 多角标实时同步 E2E 测试。
// 使用完全独立的临时实例（端口 45449），绝不污染 45439/45441 等既有夹具。
const { test, expect } = require('@playwright/test');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { spawn, spawnSync } = require('node:child_process');

const ROOT = path.resolve(__dirname, '../..');
const REVIEW_PORT = 45449;
const BIN_STATE_FILE = path.join(os.tmpdir(), '032music-e2e-bin.json');

let tempRoot = null;
let serverChild = null;
let serverDBPath = null;
let serverDataDir = null;

function findGo() {
  const candidates = [process.env.GO || 'go', 'C:\\Program Files\\Go\\bin\\go.exe'];
  for (const candidate of candidates) {
    const probe = spawnSync(candidate, ['version'], { encoding: 'utf8' });
    if (!probe.error && probe.status === 0) return candidate;
  }
  throw new Error('go binary not found');
}

async function startIsolatedServer() {
  const go = findGo();
  tempRoot = fs.mkdtempSync(path.join(os.tmpdir(), '032music-e2e-review-hub-'));
  const dataDir = path.join(tempRoot, 'data');
  const musicDir = path.join(tempRoot, 'music');
  fs.mkdirSync(dataDir, { recursive: true });
  fs.mkdirSync(musicDir, { recursive: true });

  let serverBin = null;
  try {
    if (fs.existsSync(BIN_STATE_FILE)) {
      const binState = JSON.parse(fs.readFileSync(BIN_STATE_FILE, 'utf8'));
      const candidate = path.join(binState.binDir, process.platform === 'win32' ? 'server.exe' : 'server');
      if (fs.existsSync(candidate)) serverBin = candidate;
    }
  } catch (_) { /* build locally */ }
  if (!serverBin) {
    serverBin = path.join(tempRoot, process.platform === 'win32' ? 'server.exe' : 'server');
    const built = spawnSync(go, ['build', '-o', serverBin, './cmd/server'], { cwd: ROOT, encoding: 'utf8' });
    if (built.error || built.status !== 0) {
      throw new Error(`go build server failed: ${built.error ? built.error.message : built.stderr}`);
    }
  }

  const dbPath = path.join(dataDir, 'music.db');
  serverDBPath = dbPath;
  serverDataDir = dataDir;
  const logFd = fs.openSync(path.join(tempRoot, 'server.log'), 'a');
  serverChild = spawn(serverBin, [], {
    cwd: ROOT,
    stdio: ['ignore', logFd, logFd],
    env: {
      ...process.env,
      MUSIC_SERVER_ADDRESS: `127.0.0.1:${REVIEW_PORT}`,
      MUSIC_SERVER_DATA_DIR: dataDir,
      MUSIC_SERVER_DATABASE_PATH: dbPath,
      MUSIC_SERVER_MUSIC_DIR: musicDir,
      MUSIC_SERVER_LIBRARY_NAME: 'Review Hub E2E Library',
      MUSIC_SERVER_ADMIN_USERNAME: 'admin',
      MUSIC_SERVER_ADMIN_PASSWORD: 'e2e-admin-password',
      MUSIC_SERVER_API_TOKEN: 'e2e-api-token-00000000000000000000',
      MUSIC_SERVER_MEDIA_TOKEN: 'e2e-media-token-000000000000000000',
      MUSIC_SERVER_COOKIE_SECURE: 'false',
      MUSIC_SERVER_LOG_LEVEL: 'error',
      MUSIC_SERVER_DEV_MODE: 'false',
      MUSIC_SERVER_WORK_POSTER_BACKFILL: 'false',
      MUSIC_SERVER_WATCH_INTERVAL: '0',
      MUSIC_SERVER_CAST_SSDP: 'false',
    },
  });
  fs.closeSync(logFd);

  const healthURL = `http://127.0.0.1:${REVIEW_PORT}/api/v1/health`;
  const deadline = Date.now() + 30_000;
  for (;;) {
    try {
      const res = await fetch(healthURL);
      if (res.ok) break;
    } catch (_) { /* starting */ }
    if (serverChild.exitCode !== null) {
      const log = fs.readFileSync(path.join(tempRoot, 'server.log'), 'utf8');
      throw new Error(`review hub e2e server exited with code ${serverChild.exitCode}:\n${log}`);
    }
    if (Date.now() > deadline) {
      throw new Error(`review hub e2e server did not become healthy on port ${REVIEW_PORT}`);
    }
    await new Promise((r) => setTimeout(r, 250));
  }
}

function seedIsolatedReviewHub() {
  const go = findGo();
  const seedBin = path.join(tempRoot, process.platform === 'win32' ? 'seed_review_center.exe' : 'seed_review_center');
  const buildSeed = spawnSync(go, ['build', '-o', seedBin, './scripts/seed_review_center_e2e.go'], { cwd: ROOT, encoding: 'utf8' });
  if (buildSeed.error || buildSeed.status !== 0) {
    throw new Error(`seed_review_center_e2e build failed: ${buildSeed.error ? buildSeed.error.message : buildSeed.stderr}`);
  }
  const seeded = spawnSync(seedBin, [serverDBPath, serverDataDir], { cwd: ROOT, encoding: 'utf8' });
  if (seeded.error || seeded.status !== 0) {
    throw new Error(`seed_review_center_e2e failed: ${seeded.error ? seeded.error.message : seeded.stderr}`);
  }
}

async function assertWideHubGeometry(page, width, blockSelector) {
  await page.setViewportSize({ width, height: 1080 });
  const metrics = await page.evaluate((sel) => {
    const main = document.querySelector('#app-main');
    const mainRect = main.getBoundingClientRect();
    const block = document.querySelector(sel);
    const blockRect = block ? block.getBoundingClientRect() : null;
    const css = getComputedStyle(main);
    const innerLeft = mainRect.left + parseFloat(css.paddingLeft);
    const innerRight = mainRect.right - parseFloat(css.paddingRight);
    return {
      overflow: document.documentElement.scrollWidth - window.innerWidth,
      rightEdgeGap: Math.abs(mainRect.right - window.innerWidth),
      blockWidth: blockRect ? blockRect.width : 0,
      leftGap: blockRect ? blockRect.left - innerLeft : -1,
      rightGap: blockRect ? innerRight - blockRect.right : -1,
    };
  }, blockSelector);
  expect(metrics.overflow, `horizontal overflow at ${width}`).toBeLessThanOrEqual(0);
  expect(metrics.rightEdgeGap, `#app-main right edge gap at ${width}`).toBeLessThanOrEqual(1);
  expect(metrics.blockWidth, `${blockSelector} width at ${width}`).toBeGreaterThanOrEqual(1900);
  expect(Math.abs(metrics.leftGap - metrics.rightGap), `${blockSelector} symmetric centering at ${width}`).toBeLessThanOrEqual(2);
}

async function stopIsolatedServer() {
  if (serverChild && serverChild.exitCode === null) {
    try { serverChild.kill('SIGTERM'); } catch (_) { /* already stopped */ }
    const deadline = Date.now() + 10_000;
    while (serverChild.exitCode === null && Date.now() < deadline) {
      await new Promise((r) => setTimeout(r, 100));
    }
  }
  serverChild = null;
  if (tempRoot) {
    fs.rmSync(tempRoot, { recursive: true, force: true, maxRetries: 10, retryDelay: 200 });
    tempRoot = null;
  }
}

test.use({ baseURL: `http://127.0.0.1:${REVIEW_PORT}` });

test.describe.serial('Review Center Hub (/admin/review), filter presets, relay & PJAX badge sync', () => {
  test.beforeAll(async ({}, testInfo) => {
    if (testInfo.project.name !== 'desktop-chromium') return;
    testInfo.setTimeout(90_000);
    await startIsolatedServer();
  });

  test.afterAll(async ({}, testInfo) => {
    if (testInfo.project.name !== 'desktop-chromium') return;
    await stopIsolatedServer();
  });

  test('all-clear zero-state checkmark centering, success color & 4K wide-screen canvas', async ({ page }, testInfo) => {
    test.skip(testInfo.project.name !== 'desktop-chromium', '审核中心总览 E2E 在桌面端实例运行');
    test.setTimeout(60_000);

    await page.goto('/admin/login');
    await page.getByLabel('用户名').fill('admin');
    await page.getByLabel('密码').fill('e2e-admin-password');
    await page.getByRole('button', { name: /登录/ }).click();
    await expect(page).toHaveURL(/\/admin(\/setup)?$/);

    await page.goto('/admin/review');
    await expect(page.locator('.review-hub-count-pill')).toContainText('核心审核已清零');
    await expect(page.locator('.review-hub-zero')).toContainText('核心内容审核已全部清零');

    // Verify checkmark icon is properly grid-centered in success color (not overridden by .zero-state span)
    for (const theme of ['light', 'dark']) {
      await page.evaluate((t) => { document.documentElement.dataset.theme = t; }, theme);
      const checkMetrics = await page.evaluate(() => {
        const box = document.querySelector('.review-hub-zero-ic');
        const svg = box.querySelector('svg.icon');
        const br = box.getBoundingClientRect();
        const sr = svg.getBoundingClientRect();
        const probe = document.createElement('span');
        probe.style.color = 'var(--success)';
        document.body.appendChild(probe);
        const expectedSuccess = getComputedStyle(probe).color;
        probe.remove();
        return {
          display: getComputedStyle(box).display,
          color: getComputedStyle(box).color,
          expectedSuccess,
          svgWidth: sr.width,
          svgHeight: sr.height,
          dx: Math.abs((sr.left + sr.right) / 2 - (br.left + br.right) / 2),
          dy: Math.abs((sr.top + sr.bottom) / 2 - (br.top + br.bottom) / 2),
        };
      });
      expect(checkMetrics.display, `zero-ic display in ${theme}`).toBe('grid');
      expect(checkMetrics.color, `zero-ic color in ${theme}`).toBe(checkMetrics.expectedSuccess);
      expect(checkMetrics.svgWidth, `zero-ic svg width in ${theme}`).toBeGreaterThanOrEqual(20);
      expect(checkMetrics.svgHeight, `zero-ic svg height in ${theme}`).toBeGreaterThanOrEqual(20);
      expect(checkMetrics.dx, `zero-ic svg horizontal center in ${theme}`).toBeLessThanOrEqual(1);
      expect(checkMetrics.dy, `zero-ic svg vertical center in ${theme}`).toBeLessThanOrEqual(1);
    }

    // Verify 2K (2560px) and 4K (3840px) full-canvas shell + centered admin-max width
    for (const width of [2560, 3840]) {
      await assertWideHubGeometry(page, width, '.review-hub-zero');
    }

    if (process.env.REVIEW_HUB_SHOTS_DIR) {
      fs.mkdirSync(process.env.REVIEW_HUB_SHOTS_DIR, { recursive: true });
      await page.setViewportSize({ width: 2560, height: 1280 });
      await page.evaluate(() => { document.documentElement.dataset.theme = 'dark'; });
      await page.screenshot({ path: path.join(process.env.REVIEW_HUB_SHOTS_DIR, 'review-hub-clear-2560-dark.png'), fullPage: true });
    }
  });

  test('three rings, light/dark themes, 4K multi-column layout, preset filter jumps, relay zero-state and PJAX badge sync', async ({ page }, testInfo) => {
    test.skip(testInfo.project.name !== 'desktop-chromium', '审核中心总览 E2E 在桌面端实例运行');
    test.setTimeout(60_000);
    seedIsolatedReviewHub();

    const consoleErrors = [];
    page.on('console', (msg) => {
      if (msg.type() === 'error') consoleErrors.push(msg.text());
    });
    page.on('pageerror', (err) => consoleErrors.push(err.message));

    await page.goto('/admin/login');
    await page.getByLabel('用户名').fill('admin');
    await page.getByLabel('密码').fill('e2e-admin-password');
    await page.getByRole('button', { name: /登录/ }).click();
    await expect(page).toHaveURL(/\/admin(\/setup)?$/);

    // 1) Home footer points to /admin/review with unified core badge = 6
    // (2 identity + 1 credit split + 2 avatars + 1 alias = 6; work review = 0)
    await page.goto('/admin/home');
    await expect(page.locator('.h-foot a.h-foot-review')).toHaveAttribute('href', '/admin/review');
    await expect(page.locator('.h-foot a.h-foot-review [data-badge-key="core"]')).toHaveText('6');
    await expect(page.locator('#sidebar-admin-entry [data-badge-key="core"]')).toHaveText('6');

    // 2) Navigate to /admin/review via PJAX and verify three rings + quick wins + undo
    await page.evaluate(() => { window.__pjaxMarker = 'alive'; });
    await page.locator('.h-foot a.h-foot-review').click();
    await expect(page).toHaveURL(/\/admin\/review$/);
    expect(await page.evaluate(() => window.__pjaxMarker)).toBe('alive');
    await expect(page.locator('.review-hub-main h1')).toHaveText('审核中心总览');
    await expect(page.locator('.review-hub-count-pill')).toContainText('核心待审 6 项');
    await expect(page.locator('#sidebar-admin-items [data-badge-key="core"]')).toHaveText('6');
    await expect(page.locator('#sidebar-admin-items [data-badge-key="matches"]')).toHaveText('5');
    await expect(page.locator('#sidebar-admin-items [data-badge-key="work-review"]')).toHaveCount(0);

    // Quick Wins & Undo visible
    await expect(page.locator('#review-hub-qw-heading')).toBeVisible();
    await expect(page.locator('.review-hub-undo')).toContainText('1 条可撤销');

    // Ring 2 RG-unready fallback + ATTENTION sample
    await expect(page.locator('.review-hub-tier2-grid')).toContainText('发行组身份尚未就绪');
    await expect(page.locator('.review-hub-tier2-grid')).toContainText('Aimer - Walpurgis');

    // Ring 3 Ops visible (unreferenced work + missing file)
    await expect(page.locator('#review-hub-ops')).toBeVisible();
    await expect(page.locator('#review-hub-ops')).toContainText('2 类提醒');
    await expect(page.locator('#review-hub-ops')).toContainText('受保护但无引用作品（1 部）');
    await expect(page.locator('#review-hub-ops')).toContainText('缺失音频文件（1 个）');

    // Light & Dark theme check + no horizontal overflow on desktop (1280x800), 2K/4K (2560/3840) and mobile (375x760)
    for (const width of [2560, 3840]) {
      await assertWideHubGeometry(page, width, '.review-hub-core-grid');
      const gridInfo = await page.evaluate(() => ({
        coreCols: getComputedStyle(document.querySelector('.review-hub-core-grid')).gridTemplateColumns.split(' ').length,
        leadWidth: document.querySelector('.review-hub-card.is-lead').getBoundingClientRect().width,
        opsCols: getComputedStyle(document.querySelector('.review-hub-ops-list')).gridTemplateColumns.split(' ').length,
      }));
      expect(gridInfo.coreCols, `core grid columns at ${width}`).toBe(4);
      expect(gridInfo.leadWidth, `lead card full-span width at ${width}`).toBeGreaterThanOrEqual(1900);
      expect(gridInfo.opsCols, `ops list multi-column at ${width}`).toBe(2);
    }
    if (process.env.REVIEW_HUB_SHOTS_DIR) {
      fs.mkdirSync(process.env.REVIEW_HUB_SHOTS_DIR, { recursive: true });
      await page.setViewportSize({ width: 2560, height: 1280 });
      await page.evaluate(() => { document.documentElement.dataset.theme = 'dark'; });
      await page.screenshot({ path: path.join(process.env.REVIEW_HUB_SHOTS_DIR, 'review-hub-seeded-2560-dark.png'), fullPage: true });
      await page.evaluate(() => { document.documentElement.dataset.theme = 'light'; });
      await page.screenshot({ path: path.join(process.env.REVIEW_HUB_SHOTS_DIR, 'review-hub-seeded-2560-light.png'), fullPage: true });
    }
    for (const vp of [{ width: 1280, height: 800 }, { width: 375, height: 760 }]) {
      await page.setViewportSize(vp);
      for (const theme of ['light', 'dark']) {
        await page.evaluate((t) => { document.documentElement.dataset.theme = t; }, theme);
        const overflow = await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth + 1);
        expect(overflow, `unexpected horizontal overflow at ${vp.width}x${vp.height} in ${theme} theme`).toBe(false);
      }
    }
    await page.setViewportSize({ width: 1280, height: 800 });

    // 3) Preset filter jump: identity conflict (?ai=conflict) under PJAX
    await page.locator('a.review-hub-shortcut-chip', { hasText: '仅看冲突' }).click();
    await expect(page).toHaveURL(/\/admin\/matches\?tab=identity&ai=conflict/);
    expect(await page.evaluate(() => window.__pjaxMarker)).toBe('alive');
    await expect(page.locator('[data-match-ai-filter="conflict"]')).toHaveClass(/active/);
    await expect(page.locator('[data-match-ai-filter="conflict"]')).toHaveAttribute('aria-pressed', 'true');
    await expect(page.locator('[data-match-card]:visible')).toHaveCount(1);
    await expect(page.locator('[data-match-card]:visible')).toContainText('SawanoConflict');

    // 4) Preset filter jump: avatars replacement (?filter=replacement) under PJAX
    await page.locator('#sidebar-admin-items a[data-nav="review-hub"]').click();
    await expect(page).toHaveURL(/\/admin\/review$/);
    await page.locator('a.review-hub-shortcut-chip', { hasText: '仅看新图对比' }).click();
    await expect(page).toHaveURL(/\/admin\/matches\?tab=avatars&filter=replacement/);
    expect(await page.evaluate(() => window.__pjaxMarker)).toBe('alive');
    await expect(page.locator('[data-avatar-filter="replacement"]')).toHaveClass(/active/);
    await expect(page.locator('[data-avatar-card]:visible')).toHaveCount(1);
    await expect(page.locator('[data-avatar-card]:visible')).toContainText('AvatarReplaceArtist');

    // 5) Continuous-clear relay: /admin/work-review is empty -> links to next non-empty core queue (identity, 2)
    await page.locator('#sidebar-admin-items a[data-nav="work-review"]').click();
    await expect(page).toHaveURL(/\/admin\/work-review/);
    await expect(page.locator('[data-review-relay-hint]')).toContainText('当前队列已清空，还有 6 项核心待审');
    const relayBtn = page.locator('[data-review-next-queue="matches:identity"]');
    await expect(relayBtn).toBeVisible();
    await expect(relayBtn).toContainText('下一待审队列：艺术家待审身份 (2)');

    // 6) PJAX multi-badge sync: resolve the only Chinese alias -> core decrements 6 -> 5,
    // matches stays 5, artist-aliases badge node is removed, and PJAX marker survives!
    await page.goto('/admin/artist-aliases');
    await page.evaluate(() => { window.__pjaxMarker = 'alive-aliases'; });
    await expect(page.locator('#sidebar-admin-items [data-badge-key="core"]')).toHaveText('6');
    await expect(page.locator('#sidebar-admin-items [data-badge-key="matches"]')).toHaveText('5');
    await expect(page.locator('#sidebar-more-sheet [data-badge-key="artist-aliases"]')).toHaveText('1');
    await page.getByRole('button', { name: '接受并生效' }).click();
    await expect(page.locator('[data-review-relay-hint]')).toContainText('当前队列已清空，还有 5 项核心待审');
    await expect(page.locator('[data-review-next-queue="matches:identity"]')).toBeVisible();
    await expect(page.locator('#sidebar-admin-items [data-badge-key="core"]')).toHaveText('5');
    await expect(page.locator('#sidebar-admin-items [data-badge-key="matches"]')).toHaveText('5');
    await expect(page.locator('[data-badge-key="artist-aliases"]')).toHaveCount(0);
    expect(await page.evaluate(() => window.__pjaxMarker)).toBe('alive-aliases');

    // Ignore harmless network/404 preview errors from synthetic example.invalid image URLs; ensure zero JS runtime errors
    const jsErrors = consoleErrors.filter((m) => !m.includes('status of 502') && !m.includes('status of 404') && !m.includes('Failed to load resource'));
    expect(jsErrors).toEqual([]);
  });

  test('batch task summary panel: idle hidden, live multi-task polling, 1280/1920/2560/3840/375 light+dark layout, stop-json and gentle completion', async ({ page }, testInfo) => {
    test.skip(testInfo.project.name !== 'desktop-chromium', '审核中心总览 E2E 在桌面端实例运行');
    test.setTimeout(90_000);

    const consoleErrors = [];
    page.on('console', (msg) => {
      if (msg.type() === 'error') consoleErrors.push(msg.text());
    });
    page.on('pageerror', (err) => consoleErrors.push(err.message));

    await page.goto('/admin/login');
    await page.getByLabel('用户名').fill('admin');
    await page.getByLabel('密码').fill('e2e-admin-password');
    await page.getByRole('button', { name: /登录/ }).click();
    await expect(page).toHaveURL(/\/admin(\/setup)?$/);

    // 1) All idle on SSR: unified task panel stays hidden (zero noise) and zero legacy data-run-tasks slots.
    await page.goto('/admin/review');
    const panel = page.locator('[data-review-hub-tasks]');
    await expect(panel).toBeHidden();
    await expect(page.locator('[data-run-tasks]')).toHaveCount(0);

    // 2) Mock active multi-task snapshot and trigger visibility refresh to verify live appearance.
    const futureWait = new Date(Date.now() + 185_000).toISOString();
    let activePhase = 'running';
    let stopJsonCsrf = '';
    await page.route('**/admin/review/tasks/active.json', async (route) => {
      if (activePhase === 'running') {
        await route.fulfill({
          status: 200,
          contentType: 'application/json',
          body: JSON.stringify({
            runningCount: 2,
            pausedCount: 1,
            tasks: [
              {
                key: 'enrichment',
                kind: 'enrichment',
                id: 41,
                title: '元数据自动增强 #41 · 全部曲库',
                status: 'running',
                statusLabel: '进行中',
                processed: 12,
                total: 40,
                percent: 30,
                countsText: '处理 12 / 40 · 成功 9 · 跳过 1 · 审核 2 · 失败 0',
                current: '孤独摇滚！OST',
                waitSource: 'bangumi',
                waitingUntil: futureWait,
                waitTotalMs: 120000,
                workbenchUrl: '/admin/enrichment',
                workbenchLabel: '增强页',
                pauseUrl: '/admin/enrichment/runs/41/pause',
                resumeUrl: '/admin/enrichment/runs/41/resume',
                cancelUrl: '/admin/enrichment/runs/41/cancel',
              },
              {
                key: 'artistImage',
                kind: 'artistImage',
                id: 19,
                title: '头像补全任务 #19 · 全量 AI 审查与替换',
                status: 'paused',
                statusLabel: '已暂停',
                processed: 25,
                total: 50,
                percent: 50,
                countsText: '处理 25 / 50 · 已缓存 20 · 已保留 18 · 无地址 3 · 跳过 1 · 失败 1',
                current: 'Aimer',
                pauseReason: 'manual',
                workbenchUrl: '/admin/matches?tab=avatars',
                workbenchLabel: '待审头像',
                pauseUrl: '/admin/matches/images/runs/19/pause',
                resumeUrl: '/admin/matches/images/runs/19/resume',
                cancelUrl: '/admin/matches/images/runs/19/cancel',
              },
              {
                key: 'avatarSearch',
                kind: 'avatarSearch',
                id: 1,
                title: '待审头像联网搜图队列',
                status: 'running',
                statusLabel: '进行中',
                processed: 2,
                total: 6,
                percent: 33,
                countsText: '已搜 2 / 6 · 待搜 4 · 找到 1 · 未找到 1 · 失败 0',
                current: 'milet',
                workbenchUrl: '/admin/matches?tab=avatars',
                workbenchLabel: '待审头像',
                stopJsonUrl: '/admin/matches/images/search-queue/stop',
              },
            ],
            autoQueues: [
              {
                key: 'artistImageAuto',
                label: '新确认艺人自动补图',
                active: 3,
                processed: 2,
                failed: 0,
                current: 'ReoNa',
                summaryText: '新确认艺人自动补图 · 排队 3 · 当前：ReoNa · 本次已处理 2',
                workbenchUrl: '/admin/matches?tab=avatars',
              },
            ],
          }),
        });
      } else {
        await route.fulfill({
          status: 200,
          contentType: 'application/json',
          body: JSON.stringify({ runningCount: 0, pausedCount: 0, tasks: [], autoQueues: [] }),
        });
      }
    });
    await page.route('**/admin/matches/images/search-queue/stop', async (route) => {
      stopJsonCsrf = route.request().headers()['x-csrf-token'] || '';
      await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ ok: true }) });
    });

    await page.evaluate(() => {
      window.__stayAliveMarker = 'alive';
      document.dispatchEvent(new Event('visibilitychange'));
    });

    await expect(panel).toBeVisible();
    await expect(panel.locator('[data-summary-running]')).toHaveText('2 项进行中');
    await expect(panel.locator('[data-summary-paused]')).toHaveText('1 项暂停');
    await expect(panel.locator('[data-hub-task-key]')).toHaveCount(3);
    await expect(panel.locator('[data-hub-task-key="enrichment"] [data-task-field="wait"]')).toContainText('限流 Bangumi');
    await expect(panel.locator('[data-hub-task-key="artistImage"] [data-task-field="pauseReason"]')).toContainText('暂停原因：手动暂停');
    await expect(panel.locator('[data-auto-queue-key="artistImageAuto"]')).toContainText('新确认艺人自动补图');

    // 3) Responsive multi-viewport + light/dark verification (1280, 1920, 2560, 3840, 375).
    for (const [width, height, expectedCols] of [
      [1280, 800, 1],
      [1920, 1080, 2],
      [2560, 1280, 2],
      [3840, 1280, 2],
      [375, 760, 1],
    ]) {
      await page.setViewportSize({ width, height });
      for (const theme of ['light', 'dark']) {
        await page.evaluate((t) => { document.documentElement.dataset.theme = t; }, theme);
        const layout = await page.evaluate(() => {
          const grid = document.querySelector('[data-review-hub-tasks-list]');
          const main = document.querySelector('#app-main');
          const panelEl = document.querySelector('[data-review-hub-tasks]');
          const mainRect = main.getBoundingClientRect();
          const panelRect = panelEl.getBoundingClientRect();
          const css = getComputedStyle(main);
          const innerLeft = mainRect.left + parseFloat(css.paddingLeft);
          const innerRight = mainRect.right - parseFloat(css.paddingRight);
          return {
            cols: getComputedStyle(grid).gridTemplateColumns.split(' ').length,
            overflow: document.documentElement.scrollWidth - window.innerWidth,
            rightEdgeGap: Math.abs(mainRect.right - window.innerWidth),
            panelWidth: panelRect.width,
            centerDiff: Math.abs((panelRect.left - innerLeft) - (innerRight - panelRect.right)),
          };
        });
        expect(layout.cols, `task grid columns at ${width}px (${theme})`).toBe(expectedCols);
        expect(layout.overflow, `horizontal overflow at ${width}px (${theme})`).toBeLessThanOrEqual(0);
        if (width >= 2560) {
          expect(layout.rightEdgeGap, `#app-main full width at ${width}px`).toBeLessThanOrEqual(1);
          expect(layout.panelWidth, `panel wide canvas at ${width}px`).toBeGreaterThanOrEqual(1900);
          expect(layout.centerDiff, `panel centered at ${width}px`).toBeLessThanOrEqual(2);
        }
      }
    }
    await page.setViewportSize({ width: 1280, height: 800 });

    // 4) Stop JSON button sends POST with X-CSRF-Token.
    await panel.locator('[data-hub-task-key="avatarSearch"] [data-task-action="stop-json"]').click();
    await expect.poll(() => stopJsonCsrf.length).toBeGreaterThan(0);

    // 5) When tasks finish, cards mark done in-place with "刷新统计" and do NOT force full reload.
    activePhase = 'done';
    await expect(panel.locator('[data-hub-task-key="enrichment"]')).toHaveClass(/is-done/);
    await expect(panel.locator('[data-hub-task-key="enrichment"] [data-task-field="status"]')).toHaveText('已结束');
    await expect(panel.locator('[data-hub-task-key="enrichment"] .review-hub-task-done-row button')).toHaveText('刷新统计');
    await expect(panel.locator('[data-review-hub-auto-queues]')).toBeHidden();
    expect(await page.evaluate(() => window.__stayAliveMarker)).toBe('alive');

    await page.unroute('**/admin/review/tasks/active.json');
    await page.unroute('**/admin/matches/images/search-queue/stop');
    expect(consoleErrors).toEqual([]);
  });

  test('dashboard PJAX entry avoids 4-way status burst, idles calmly, and holds wide/mobile layout', async ({ page }, testInfo) => {
    test.skip(testInfo.project.name !== 'desktop-chromium', '控制台轮询与布局回归在桌面端实例运行');
    test.setTimeout(60_000);

    await page.goto('/admin/login');
    await page.getByLabel('用户名').fill('admin');
    await page.getByLabel('密码').fill('e2e-admin-password');
    await page.getByRole('button', { name: /登录/ }).click();
    await expect(page).toHaveURL(/\/admin(\/setup)?$/);

    // Start from /admin/review so sidebar scan status is already hydrated.
    await page.goto('/admin/review');
    await expect.poll(async () => page.locator('#sidebar-scan').getAttribute('data-scan-state')).not.toBe('loading');
    await page.evaluate(() => { window.__pjaxDashMarker = 'alive'; });

    const polled = [];
    const watchedPaths = new Set([
      '/admin/status',
      '/admin/audio-analysis/status',
      '/admin/ai-tagging/status',
      '/admin/loudness/status',
    ]);
    page.on('request', (req) => {
      try {
        const p = new URL(req.url()).pathname;
        if (watchedPaths.has(p)) polled.push(p);
      } catch (_) { /* ignore */ }
    });

    // Navigate via PJAX into /admin and wait 3.5s: neither immediate 4-way burst nor old 1.5s idle /admin/status poll may fire.
    await page.locator('#sidebar-admin-items a[href="/admin"]').click();
    await expect(page).toHaveURL(/\/admin$/);
    expect(await page.evaluate(() => window.__pjaxDashMarker)).toBe('alive');
    await expect(page.locator('#scan-title')).toHaveAttribute('data-scan-status', /.+/);
    await page.waitForTimeout(3500);
    expect(polled, 'idle PJAX navigation into /admin must not trigger immediate status burst or 1.5s polling').toEqual([]);

    // Verify /admin dashboard geometry across 1280/1920/2560/3840 and 375 in light & dark themes.
    for (const [width, height] of [
      [1280, 800],
      [1920, 1080],
      [2560, 1280],
      [3840, 1280],
      [375, 760],
    ]) {
      await page.setViewportSize({ width, height });
      for (const theme of ['light', 'dark']) {
        await page.evaluate((t) => { document.documentElement.dataset.theme = t; }, theme);
        const metrics = await page.evaluate(() => {
          const main = document.querySelector('#app-main');
          const rect = main.getBoundingClientRect();
          const mobile = window.innerWidth <= 900;
          const edge = mobile || document.body.classList.contains('np-collapsed')
            ? window.innerWidth
            : document.querySelector('#now-playing').getBoundingClientRect().left;
          return {
            overflow: document.documentElement.scrollWidth - window.innerWidth,
            gap: Math.abs(rect.right - edge),
          };
        });
        expect(metrics.overflow, `dashboard overflow at ${width}px (${theme})`).toBeLessThanOrEqual(0);
        expect(metrics.gap, `dashboard right-edge gap at ${width}px (${theme})`).toBeLessThanOrEqual(1);
      }
    }
  });
});
