// 身份冲突人工合并（/admin/matches?tab=identity&ai=conflict）浏览器端到端回归：
// 使用完全独立的临时实例（端口 45452），绝不污染 45439/45441 等既有夹具。
// 验证带 requires_manual_review 标记的同 MBID 冲突卡片：
//   1. 在 1280 / 2560 / 3840 桌面与 375 移动端都提供「并入对方」入口与核验提示，
//      冲突卡片完整位于视口内且卡片内容不越界；桌面视口整页无横向溢出，宽屏下
//      审核区不出现左对齐窄栏（右侧大片留白）。375px 整页溢出来自页头既有的
//      隐藏提示气泡（.match-hint-popover），不属于本卡片，单独跟踪；
//   2. 桌面端经内联二次确认后真实完成合并，卡片从待审列表消失。
const { test, expect } = require('@playwright/test');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { spawn, spawnSync } = require('node:child_process');

const ROOT = path.resolve(__dirname, '../..');
const CONFLICT_PORT = 45452;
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
  tempRoot = fs.mkdtempSync(path.join(os.tmpdir(), '032music-e2e-conflict-'));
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
  } catch (_) {
    // Ignore inaccessible shared bin state and build locally.
  }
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
      MUSIC_SERVER_ADDRESS: `127.0.0.1:${CONFLICT_PORT}`,
      MUSIC_SERVER_DATA_DIR: dataDir,
      MUSIC_SERVER_DATABASE_PATH: dbPath,
      MUSIC_SERVER_MUSIC_DIR: musicDir,
      MUSIC_SERVER_LIBRARY_NAME: 'Conflict E2E Library',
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

  const healthURL = `http://127.0.0.1:${CONFLICT_PORT}/api/v1/health`;
  const deadline = Date.now() + 30_000;
  for (;;) {
    try {
      const res = await fetch(healthURL);
      if (res.ok) break;
    } catch (_) { /* starting */ }
    if (serverChild.exitCode !== null) {
      const log = fs.readFileSync(path.join(tempRoot, 'server.log'), 'utf8');
      throw new Error(`conflict e2e server exited with code ${serverChild.exitCode}:\n${log}`);
    }
    if (Date.now() > deadline) {
      throw new Error(`conflict e2e server did not become healthy on port ${CONFLICT_PORT}`);
    }
    await new Promise((r) => setTimeout(r, 250));
  }

  const seedBin = path.join(tempRoot, process.platform === 'win32' ? 'seed_identity_conflict.exe' : 'seed_identity_conflict');
  const buildSeed = spawnSync(go, ['build', '-o', seedBin, './scripts/seed_identity_conflict_e2e.go'], { cwd: ROOT, encoding: 'utf8' });
  if (buildSeed.error || buildSeed.status !== 0) {
    throw new Error(`seed_identity_conflict_e2e build failed: ${buildSeed.error ? buildSeed.error.message : buildSeed.stderr}`);
  }
  const seeded = spawnSync(seedBin, [dbPath], { cwd: ROOT, encoding: 'utf8' });
  if (seeded.error || seeded.status !== 0) {
    throw new Error(`seed_identity_conflict_e2e failed: ${seeded.error ? seeded.error.message : seeded.stderr}`);
  }
}

async function stopIsolatedServer() {
  if (serverChild && serverChild.exitCode === null) {
    try {
      serverChild.kill('SIGTERM');
    } catch (_) { /* already stopped */ }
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

async function login(page) {
  await page.goto('/admin/login');
  await page.getByLabel('用户名').fill('admin');
  await page.getByLabel('密码').fill('e2e-admin-password');
  await page.getByRole('button', { name: /登录/ }).click();
  await expect(page).toHaveURL(/\/admin$/);
}

const CONFLICT_URL = '/admin/matches?tab=identity&ai=conflict';

test.use({ baseURL: `http://127.0.0.1:${CONFLICT_PORT}` });

// 只在 desktop-chromium 项目中启动一次独立实例；视口在用例内切换覆盖
// 1280 / 2560 / 3840 / 375，避免在每个 Playwright 项目中重复起服。
test.describe('manual-review identity conflict offers explicit merge', () => {
  test.beforeAll(async ({}, testInfo) => {
    if (testInfo.project.name !== 'desktop-chromium') return;
    testInfo.setTimeout(120_000);
    await startIsolatedServer();
  });

  test.afterAll(async ({}, testInfo) => {
    if (testInfo.project.name !== 'desktop-chromium') return;
    await stopIsolatedServer();
  });

  test('merge entry renders across wide and mobile viewports without overflow, then merges', async ({ page }, testInfo) => {
    test.skip(testInfo.project.name !== 'desktop-chromium', '独立实例仅在 desktop-chromium 项目中启动，用例内覆盖多视口');
    test.setTimeout(90_000);
    await login(page);

    for (const viewport of [
      { width: 1280, height: 800 },
      { width: 2560, height: 1440 },
      { width: 3840, height: 2160 },
      { width: 375, height: 760 },
    ]) {
      await page.setViewportSize(viewport);
      await page.goto(CONFLICT_URL);
      const card = page.locator('[data-match-card][data-has-conflict="1"]');
      await expect(card).toHaveCount(1);
      await expect(card.getByText('Keisuke Yamasaki', { exact: true })).toBeVisible();
      await expect(card.getByText('未能自动核验一致')).toBeVisible();
      await expect(card.getByRole('button', { name: /将 Keisuke Yamasaki 并入对方/ })).toBeVisible();
      await expect(card.getByText('当前状态不支持直接合并')).toHaveCount(0);

      const metrics = await page.evaluate(() => {
        const doc = document.documentElement;
        const main = document.querySelector('#app-main');
        const wrap = document.querySelector('.admin-wrap');
        const cardEl = document.querySelector('[data-match-card][data-has-conflict="1"]');
        const mainRect = main ? main.getBoundingClientRect() : null;
        const wrapRect = wrap ? wrap.getBoundingClientRect() : null;
        const cardRect = cardEl ? cardEl.getBoundingClientRect() : null;
        // 卡片内任一子元素越出卡片右缘即视为本卡片引入的横向溢出。
        const cardOverflow = cardEl
          ? Math.max(0, ...[...cardEl.querySelectorAll('*')].map((el) => el.getBoundingClientRect().right - cardRect.right))
          : 0;
        return {
          overflow: doc.scrollWidth - doc.clientWidth,
          viewport: doc.clientWidth,
          cardRight: cardRect ? cardRect.right : 0,
          cardOverflow,
          wrapWidth: wrapRect ? wrapRect.width : 0,
          rightGap: mainRect && wrapRect ? mainRect.right - wrapRect.right : 0,
          leftGap: mainRect && wrapRect ? wrapRect.left - mainRect.left : 0,
        };
      });
      expect(metrics.cardRight, `conflict card exceeds viewport at ${viewport.width}px`).toBeLessThanOrEqual(metrics.viewport + 1);
      expect(metrics.cardOverflow, `conflict card content overflows at ${viewport.width}px`).toBeLessThanOrEqual(1);
      if (viewport.width >= 1280) {
        expect(metrics.overflow, `horizontal overflow at ${viewport.width}px`).toBeLessThanOrEqual(1);
      }
      if (viewport.width >= 2560) {
        // 管理画布居中：不得左对齐窄栏导致右侧大片留白。
        expect(Math.abs(metrics.rightGap - metrics.leftGap), `admin canvas not centered at ${viewport.width}px`).toBeLessThanOrEqual(48);
        expect(metrics.wrapWidth, `admin canvas too narrow at ${viewport.width}px`).toBeGreaterThanOrEqual(1800);
      }
      await page.screenshot({ path: testInfo.outputPath(`identity-conflict-${viewport.width}.png`), fullPage: false });
    }

    await page.setViewportSize({ width: 1280, height: 800 });
    await page.goto(CONFLICT_URL);
    const card = page.locator('[data-match-card][data-has-conflict="1"]');
    const mergeButton = card.getByRole('button', { name: /将 Keisuke Yamasaki 并入对方/ });
    await mergeButton.click();
    await card.getByRole('button', { name: '确认并入对方' }).click();
    await expect(page.locator('[data-match-card][data-has-conflict="1"]')).toHaveCount(0, { timeout: 15_000 });

    await page.goto('/admin/merges');
    await expect(page.getByText('Keisuke Yamasaki').first()).toBeVisible();
  });
});
