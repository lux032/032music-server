// 幕后人员简介卡片与检索状态标识端到端回归：
// 使用独立临时实例（端口 45453），验证：
//   1. /admin/credits/{id} 在 4 种状态（found 多版本 / web_not_found / structured_not_found / never）
//      与 /admin/artists/{id}?view=profile 均正确渲染状态徽标、简介/空态提示及按钮；
//   2. 在 1280 / 1920 / 2560 / 3840 宽屏与 375 移动端视口下，#app-main 铺满无右侧异常留白、
//      全页无横向溢出、卡片内部状态徽标与操作按钮无越界或重叠；
//   3. 在 /admin/credits/{id} 执行刷新简介与版本切换/恢复全局优先级后均安全回跳留在幕后页。
const { test, expect } = require('@playwright/test');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { spawn, spawnSync } = require('node:child_process');

const ROOT = path.resolve(__dirname, '../..');
const PORT = 45453;

let tempRoot = null;
let serverChild = null;
let seededIDs = null;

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
  tempRoot = fs.mkdtempSync(path.join(os.tmpdir(), '032music-e2e-credit-bio-'));
  const dataDir = path.join(tempRoot, 'data');
  const musicDir = path.join(tempRoot, 'music');
  fs.mkdirSync(dataDir, { recursive: true });
  fs.mkdirSync(musicDir, { recursive: true });

  const serverBin = path.join(tempRoot, process.platform === 'win32' ? 'server.exe' : 'server');
  const built = spawnSync(go, ['build', '-o', serverBin, './cmd/server'], { cwd: ROOT, encoding: 'utf8' });
  if (built.error || built.status !== 0) {
    throw new Error(`go build server failed: ${built.error ? built.error.message : built.stderr}`);
  }

  const dbPath = path.join(dataDir, 'music.db');
  const logFd = fs.openSync(path.join(tempRoot, 'server.log'), 'a');
  serverChild = spawn(serverBin, [], {
    cwd: ROOT,
    stdio: ['ignore', logFd, logFd],
    env: {
      ...process.env,
      MUSIC_SERVER_ADDRESS: `127.0.0.1:${PORT}`,
      MUSIC_SERVER_DATA_DIR: dataDir,
      MUSIC_SERVER_DATABASE_PATH: dbPath,
      MUSIC_SERVER_MUSIC_DIR: musicDir,
      MUSIC_SERVER_LIBRARY_NAME: 'Credit Bio E2E Library',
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

  const healthURL = `http://127.0.0.1:${PORT}/api/v1/health`;
  const deadline = Date.now() + 30_000;
  for (;;) {
    try {
      const res = await fetch(healthURL);
      if (res.ok) break;
    } catch (_) { /* starting */ }
    if (serverChild.exitCode !== null) {
      const log = fs.readFileSync(path.join(tempRoot, 'server.log'), 'utf8');
      throw new Error(`credit bio e2e server exited with code ${serverChild.exitCode}:\n${log}`);
    }
    if (Date.now() > deadline) {
      throw new Error(`credit bio e2e server did not become healthy on port ${PORT}`);
    }
    await new Promise((r) => setTimeout(r, 250));
  }

  const seedBin = path.join(tempRoot, process.platform === 'win32' ? 'seed_credit_bio.exe' : 'seed_credit_bio');
  const buildSeed = spawnSync(go, ['build', '-o', seedBin, './scripts/seed_credit_biography_e2e.go'], { cwd: ROOT, encoding: 'utf8' });
  if (buildSeed.error || buildSeed.status !== 0) {
    throw new Error(`seed_credit_biography_e2e build failed: ${buildSeed.error ? buildSeed.error.message : buildSeed.stderr}`);
  }
  const seeded = spawnSync(seedBin, [dbPath], { cwd: ROOT, encoding: 'utf8' });
  if (seeded.error || seeded.status !== 0) {
    throw new Error(`seed_credit_biography_e2e failed: ${seeded.error ? seeded.error.message : seeded.stderr}`);
  }
  seededIDs = JSON.parse(seeded.stdout.trim());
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

async function assertBioCardLayout(page, label) {
  const metrics = await page.evaluate(() => {
    const doc = document.documentElement;
    const main = document.querySelector('#app-main');
    const card = document.querySelector('.artist-bio-card');
    const titleRow = document.querySelector('.artist-bio-title-row');
    const badge = document.querySelector('[data-bio-status-badge]');
    const actions = document.querySelector('.artist-bio-actions');
    const credits = document.querySelector('#credits');
    const np = document.querySelector('#now-playing');
    const mobile = window.innerWidth <= 900;
    const mainRect = main ? main.getBoundingClientRect() : null;
    const edge = mobile || document.body.classList.contains('np-collapsed') || !np
      ? window.innerWidth
      : np.getBoundingClientRect().left;
    const cardRect = card ? card.getBoundingClientRect() : null;
    const titleRowRect = titleRow ? titleRow.getBoundingClientRect() : null;
    const badgeRect = badge ? badge.getBoundingClientRect() : null;
    const actionsRect = actions ? actions.getBoundingClientRect() : null;
    const creditsRect = credits ? credits.getBoundingClientRect() : null;
    const overlap = !!(badgeRect && actionsRect &&
      badgeRect.left < actionsRect.right - 1 &&
      badgeRect.right > actionsRect.left + 1 &&
      badgeRect.top < actionsRect.bottom - 1 &&
      badgeRect.bottom > actionsRect.top + 1);
    const titleActionsGap = (!mobile && titleRowRect && actionsRect)
      ? (actionsRect.left - titleRowRect.right)
      : 0;
    const cardChildOverflow = card
      ? Math.max(0, ...[...card.querySelectorAll(':scope > *, [data-bio-status-badge], [data-bio-status-time], button, a, summary')].flatMap((el) => {
          const r = el.getBoundingClientRect();
          if (r.width === 0 && r.height === 0) return [];
          return [r.right - cardRect.right, cardRect.left - r.left, r.bottom - cardRect.bottom, cardRect.top - r.top];
        }))
      : 0;
    return {
      overflow: doc.scrollWidth - window.innerWidth,
      mainRightGap: mainRect ? Math.abs(mainRect.right - edge) : 999,
      cardVisible: !!(cardRect && cardRect.width > 0 && cardRect.height > 0),
      cardRight: cardRect ? cardRect.right : 0,
      viewportWidth: window.innerWidth,
      cardChildOverflow,
      badgeActionsOverlap: overlap,
      titleActionsGap,
      mobile,
      bioBeforeCredits: !creditsRect || (cardRect && cardRect.bottom <= creditsRect.top + 1),
    };
  });
  expect(metrics.cardVisible, `${label}: bio card visible`).toBe(true);
  expect(metrics.bioBeforeCredits, `${label}: bio card before #credits`).toBe(true);
  expect(metrics.mainRightGap, `${label}: #app-main right edge gap`).toBeLessThanOrEqual(1.5);
  expect(metrics.overflow, `${label}: horizontal overflow`).toBeLessThanOrEqual(1);
  expect(metrics.cardRight, `${label}: card within viewport`).toBeLessThanOrEqual(metrics.viewportWidth + 1);
  expect(metrics.cardChildOverflow, `${label}: card children within card`).toBeLessThanOrEqual(1);
  expect(metrics.badgeActionsOverlap, `${label}: status badge overlaps action buttons`).toBe(false);
  if (!metrics.mobile) {
    expect(metrics.titleActionsGap, `${label}: actions not left of title`).toBeGreaterThanOrEqual(-1);
    expect(metrics.titleActionsGap, `${label}: actions kept near title/status on wide screens`).toBeLessThanOrEqual(480);
  }
}

test.use({ baseURL: `http://127.0.0.1:${PORT}` });

test.describe('credit biography card, search status badges, layout and returnTo', () => {
  test.beforeAll(async ({}, testInfo) => {
    if (testInfo.project.name !== 'desktop-chromium') return;
    testInfo.setTimeout(120_000);
    await startIsolatedServer();
  });

  test.afterAll(async ({}, testInfo) => {
    if (testInfo.project.name !== 'desktop-chromium') return;
    await stopIsolatedServer();
  });

  test('renders all 4 search states cleanly across wide and mobile viewports and keeps returnTo on credit page', async ({ page }, testInfo) => {
    test.skip(testInfo.project.name !== 'desktop-chromium', '独立实例仅在 desktop-chromium 项目中启动，用例内覆盖多视口');
    test.setTimeout(120_000);
    await login(page);

    const stateChecks = [
      { path: `/admin/credits/${seededIDs.found}?role=composer`, state: 'found', badge: '已有简介', hasWebBtn: false },
      { path: `/admin/credits/${seededIDs.webMiss}`, state: 'web_not_found', badge: '已 AI 联网检索 · 未找到', hasWebBtn: true },
      { path: `/admin/credits/${seededIDs.wikiMiss}`, state: 'structured_not_found', badge: '已查百科 · 未收录', hasWebBtn: true },
      { path: `/admin/credits/${seededIDs.never}?role=composer`, state: 'never', badge: '未搜索', hasWebBtn: true },
      { path: `/admin/artists/${seededIDs.found}?view=profile`, state: 'found', badge: '已有简介', hasWebBtn: false },
    ];

    for (const viewport of [
      { width: 1280, height: 800 },
      { width: 1920, height: 1080 },
      { width: 2560, height: 1440 },
      { width: 3840, height: 2160 },
      { width: 375, height: 760 },
    ]) {
      await page.setViewportSize(viewport);
      for (const check of stateChecks) {
        const res = await page.goto(check.path);
        expect(res.status(), `${check.path} @ ${viewport.width}`).toBe(200);
        const card = page.locator('.artist-bio-card');
        await expect(card).toHaveAttribute('data-bio-search-state', check.state);
        await expect(card.locator('[data-bio-status-badge]')).toHaveText(check.badge);
        if (check.hasWebBtn) {
          await expect(card.getByRole('button', { name: 'AI 联网生成' })).toBeVisible();
        } else {
          await expect(card.getByRole('button', { name: 'AI 联网生成' })).toHaveCount(0);
        }
        await assertBioCardLayout(page, `${check.path} @ ${viewport.width}px`);
      }
    }

    // Interactive returnTo checks on credit page: version selection & reset stay on /admin/credits/{id}?role=composer
    await page.setViewportSize({ width: 1280, height: 800 });
    await page.goto(`/admin/credits/${seededIDs.found}?role=composer`);
    await page.locator('.biography-switcher button.chip', { hasText: 'AI 基于网络资料整理' }).click();
    await expect(page.locator('.toast')).toContainText('已为该歌手固定简介版本');
    await expect(page).toHaveURL(new RegExp(`/admin/credits/${seededIDs.found}\\?role=composer($|&)`));
    await expect(page.locator('.artist-bio')).toContainText('Starlight Overture');

    await page.locator('.biography-switcher').getByRole('button', { name: '恢复全局优先级' }).click();
    await expect(page.locator('.toast')).toContainText('已恢复全局简介优先级');
    await expect(page).toHaveURL(new RegExp(`/admin/credits/${seededIDs.found}\\?role=composer($|&)`));

    // Interactive refresh on never-searched credit page stays on /admin/credits/{id}?role=composer
    await page.goto(`/admin/credits/${seededIDs.never}?role=composer`);
    await page.locator('.artist-bio-actions').getByRole('button', { name: '刷新简介' }).click();
    await expect(page.locator('.toast')).toContainText('未确认 MusicBrainz 身份');
    await expect(page).toHaveURL(new RegExp(`/admin/credits/${seededIDs.never}\\?role=composer($|&)`));
  });

  test('renders /admin/matches Card 4 with dual scope stats cleanly across viewports and runs credits-only backfill', async ({ page }, testInfo) => {
    test.skip(testInfo.project.name !== 'desktop-chromium', '独立实例仅在 desktop-chromium 项目中启动，用例内覆盖多视口');
    test.setTimeout(120_000);
    await login(page);

    for (const viewport of [
      { width: 1280, height: 800 },
      { width: 1920, height: 1080 },
      { width: 2560, height: 1440 },
      { width: 3840, height: 2160 },
      { width: 375, height: 760 },
    ]) {
      await page.setViewportSize(viewport);
      const res = await page.goto('/admin/matches?tab=tasks');
      expect(res.status(), `/admin/matches?tab=tasks @ ${viewport.width}`).toBe(200);
      const card = page.locator('[data-pipeline-kind="artistBio"]');
      await expect(card).toBeVisible();
      await expect(card.locator('h2')).toHaveText('人物简介补全');
      await expect(card.locator('.match-coverage p')).toContainText('共 5 位 · 缺简介待补 4（歌手 1 缺 1 · 幕后 4 缺 3）');
      await expect(card.locator('select[name="scope"]')).toHaveValue('all');

      const layout = await page.evaluate(() => {
        const doc = document.documentElement;
        const main = document.querySelector('#app-main');
        const cardEl = document.querySelector('[data-pipeline-kind="artistBio"]');
        const np = document.querySelector('#now-playing');
        const mobile = window.innerWidth <= 900;
        const mainRect = main ? main.getBoundingClientRect() : null;
        const edge = mobile || document.body.classList.contains('np-collapsed') || !np
          ? window.innerWidth
          : np.getBoundingClientRect().left;
        const cardRect = cardEl ? cardEl.getBoundingClientRect() : null;
        const childOverflow = cardEl
          ? Math.max(0, ...[...cardEl.querySelectorAll('select, button, p')].flatMap((el) => {
              const r = el.getBoundingClientRect();
              if (r.width === 0 && r.height === 0) return [];
              return [r.right - cardRect.right, cardRect.left - r.left, r.bottom - cardRect.bottom, cardRect.top - r.top];
            }))
          : 0;
        return {
          overflow: doc.scrollWidth - window.innerWidth,
          mainRightGap: mainRect ? Math.abs(mainRect.right - edge) : 999,
          cardChildOverflow: childOverflow,
        };
      });
      expect(layout.overflow, `/admin/matches @ ${viewport.width}px horizontal overflow`).toBeLessThanOrEqual(1);
      expect(layout.mainRightGap, `/admin/matches @ ${viewport.width}px main right gap`).toBeLessThanOrEqual(1.5);
      expect(layout.cardChildOverflow, `/admin/matches Card 4 @ ${viewport.width}px child overflow`).toBeLessThanOrEqual(1);
    }

    // Verify auto-queue JSON endpoint responds cleanly.
    const aqRes = await page.request.get('/admin/matches/biographies/auto-queue.json');
    expect(aqRes.status()).toBe(200);
    const aqJson = await aqRes.json();
    expect(aqJson.autoQueue).toBeTruthy();
    expect(aqJson.autoQueue.pending).toBe(0);

    // Select credits-only scope and launch backfill; verify 3 missing pure credit artists processed.
    await page.setViewportSize({ width: 1280, height: 800 });
    await page.goto('/admin/matches?tab=tasks');
    const card = page.locator('[data-pipeline-kind="artistBio"]');
    await card.locator('select[name="scope"]').selectOption('credits');
    await card.getByRole('button', { name: '启动简介补全' }).click();
    await expect(page.locator('.toast')).toContainText('人物简介补全任务已启动（仅幕后人员）');

    await expect.poll(async () => {
      const r = await page.request.get('/admin/matches/biographies/runs/active.json');
      const body = await r.json();
      return body.run;
    }, { timeout: 15_000 }).toBeNull();

    await page.goto('/admin/matches?tab=tasks');
    await expect(page.locator('[data-pipeline-kind="artistBio"] .match-last-run')).toContainText('仅幕后人员');
    await expect(page.locator('[data-pipeline-kind="artistBio"] .match-last-run')).toContainText('已完成');
    await expect(page.locator('[data-pipeline-kind="artistBio"] .match-last-run')).toContainText('处理 3 / 3');
  });
});
