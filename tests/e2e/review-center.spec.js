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

  const seedBin = path.join(tempRoot, process.platform === 'win32' ? 'seed_review_center.exe' : 'seed_review_center');
  const buildSeed = spawnSync(go, ['build', '-o', seedBin, './scripts/seed_review_center_e2e.go'], { cwd: ROOT, encoding: 'utf8' });
  if (buildSeed.error || buildSeed.status !== 0) {
    throw new Error(`seed_review_center_e2e build failed: ${buildSeed.error ? buildSeed.error.message : buildSeed.stderr}`);
  }
  const seeded = spawnSync(seedBin, [dbPath, dataDir], { cwd: ROOT, encoding: 'utf8' });
  if (seeded.error || seeded.status !== 0) {
    throw new Error(`seed_review_center_e2e failed: ${seeded.error ? seeded.error.message : seeded.stderr}`);
  }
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

test.describe('Review Center Hub (/admin/review), filter presets, relay & PJAX badge sync', () => {
  test.beforeAll(async ({}, testInfo) => {
    if (testInfo.project.name !== 'desktop-chromium') return;
    testInfo.setTimeout(90_000);
    await startIsolatedServer();
  });

  test.afterAll(async ({}, testInfo) => {
    if (testInfo.project.name !== 'desktop-chromium') return;
    await stopIsolatedServer();
  });

  test('three rings, light/dark themes, preset filter jumps, relay zero-state and PJAX badge sync', async ({ page }, testInfo) => {
    test.skip(testInfo.project.name !== 'desktop-chromium', '审核中心总览 E2E 在桌面端实例运行');
    test.setTimeout(60_000);

    const consoleErrors = [];
    page.on('console', (msg) => {
      if (msg.type() === 'error') consoleErrors.push(msg.text());
    });
    page.on('pageerror', (err) => consoleErrors.push(err.message));

    await page.goto('/admin/login');
    await page.getByLabel('用户名').fill('admin');
    await page.getByLabel('密码').fill('e2e-admin-password');
    await page.getByRole('button', { name: /登录/ }).click();
    await expect(page).toHaveURL(/\/admin$/);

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

    // Light & Dark theme check + no horizontal overflow on both desktop (1280x800) and mobile (375x760)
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
});
