// 管理端核心任务失败诊断 E2E 回归套件（OpenSpec admin-core-failure-diagnostics Task 6.1）：
// 使用完全独立的临时服务实例（端口 45454），绝不污染 45439/45441 等共享夹具。
// 覆盖：
//   1. /admin/matches 1 条自动队列失败就地重试（CSRF POST，不打开 .diag-rail，状态干净收敛）
//   2. 多条自动队列失败 -> .diag-rail 与 #now-playing 严格互斥、底边贴合播放栏且 z-index < 1000
//   3. 键盘 Escape（capture 阶段不泄露）关闭 .diag-rail 并回焦原触发按钮
//   4. PJAX 切页自动关闭 .diag-rail + 白名单 ?diag=auto:bio 自动打开 + 非白名单 ?diag=evil:1 忽略
//   5. 过期自动队列失败行在艺人补齐简介后读取时自动过滤并从 SQLite 清理消失
//   6. 迁移前历史任务（detailAvailable: false）以 .legacy-no-detail 不可点击纯文本呈现
//   7. Release Group 重建 135 条失败文件分页加载至尾页 #131-#135（且与常规扫描去重）
//   8. 审核中心 /admin/review 第三圈点击 [查看] 在当页打开 .diag-rail，且侧栏 nav-badge 不混入失败数
//   9. XSS 防护：原始报错含 <img>/<script> 时以纯文本安全转义渲染且 window.__xss === undefined
//  10. 多视口（1280 覆盖 / 1920 推开 / 2560 & 3840 宽屏 / 375 移动端底部面板）与深浅双主题无溢出 + WCAG >= 4.5:1
const { test, expect } = require('@playwright/test');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { spawn, spawnSync } = require('node:child_process');

const ROOT = path.resolve(__dirname, '../..');
const PORT = 45454;
const BASE_URL = `http://127.0.0.1:${PORT}`;
const BIN_STATE_FILE = path.join(os.tmpdir(), '032music-e2e-bin.json');
const SCREENSHOT_DIR = process.env.DIAG_SCREENSHOT_DIR || '';

let tempRoot = null;
let serverChild = null;
let dbPath = null;
let seedBin = null;
let seeded = null;

function findGo() {
  const candidates = [process.env.GO || 'go', 'C:\\Program Files\\Go\\bin\\go.exe'];
  for (const candidate of candidates) {
    const probe = spawnSync(candidate, ['version'], { encoding: 'utf8' });
    if (!probe.error && probe.status === 0) return candidate;
  }
  throw new Error('go binary not found');
}

function runSeed(cmd, ...args) {
  const res = spawnSync(seedBin, [cmd, dbPath, ...args.map(String)], { cwd: ROOT, encoding: 'utf8' });
  if (res.error || res.status !== 0) {
    throw new Error(`seed_admin_diagnostics_e2e ${cmd} failed: ${res.error ? res.error.message : (res.stderr || res.stdout)}`);
  }
  return (res.stdout || '').trim();
}

async function startIsolatedServer() {
  const go = findGo();
  tempRoot = fs.mkdtempSync(path.join(os.tmpdir(), '032music-e2e-admin-diag-'));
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

  seedBin = path.join(tempRoot, process.platform === 'win32' ? 'seed_admin_diag.exe' : 'seed_admin_diag');
  const seedBuild = spawnSync(go, ['build', '-o', seedBin, './scripts/seed_admin_diagnostics_e2e.go'], { cwd: ROOT, encoding: 'utf8' });
  if (seedBuild.error || seedBuild.status !== 0) {
    throw new Error(`seed_admin_diagnostics_e2e build failed: ${seedBuild.error ? seedBuild.error.message : seedBuild.stderr}`);
  }

  dbPath = path.join(dataDir, 'music.db');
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
      MUSIC_SERVER_LIBRARY_NAME: 'Diag E2E Library',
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

  const healthURL = `${BASE_URL}/api/v1/health`;
  const deadline = Date.now() + 30_000;
  for (;;) {
    try {
      const res = await fetch(healthURL);
      if (res.ok) break;
    } catch (_) { /* starting */ }
    if (serverChild.exitCode !== null) {
      const log = fs.readFileSync(path.join(tempRoot, 'server.log'), 'utf8');
      throw new Error(`diag e2e server exited with code ${serverChild.exitCode}:\n${log}`);
    }
    if (Date.now() > deadline) {
      throw new Error(`diag e2e server did not become healthy on port ${PORT}`);
    }
    await new Promise((r) => setTimeout(r, 200));
  }

  seeded = JSON.parse(runSeed('init'));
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

async function login(page) {
  await page.goto('/admin/login');
  await page.getByLabel('用户名').fill('admin');
  await page.getByLabel('密码').fill('e2e-admin-password');
  await page.getByRole('button', { name: /登录/ }).click();
  await expect(page).toHaveURL(/\/admin$/);
}

async function setTheme(page, theme) {
  await page.evaluate(async (t) => {
    localStorage.setItem('032_theme', t);
    document.documentElement.setAttribute('data-theme', t);
    document.documentElement.setAttribute('data-theme-pref', t);
    // Wait for any CSS color/background transitions (e.g. .diag-item 140ms fade) to settle.
    await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
    await Promise.all(document.getAnimations().map((a) => a.finished.catch(() => {})));
  }, theme);
  await expect(page.locator('html')).toHaveAttribute('data-theme', theme);
}

async function waitShellAnimations(page) {
  await page.evaluate(async () => {
    const nodes = [document.querySelector('#app-main'), document.querySelector('#diag-rail')].filter(Boolean);
    await Promise.all(nodes.flatMap((n) => n.getAnimations().map((a) => a.finished.catch(() => {}))));
  });
}

// Evaluate WCAG 2.1 text contrast (>= 4.5:1) for visible text-bearing elements
// inside the given root selectors using canvas-resolved sRGB alpha compositing.
async function measureMinContrast(page, containerSelectors) {
  return page.evaluate((selectors) => {
    const canvas = document.createElement('canvas');
    canvas.width = 1;
    canvas.height = 1;
    const ctx = canvas.getContext('2d', { willReadFrequently: true });

    function parseColor(cssColor) {
      if (!cssColor || cssColor === 'transparent' || cssColor === 'rgba(0, 0, 0, 0)') {
        return [0, 0, 0, 0];
      }
      ctx.clearRect(0, 0, 1, 1);
      ctx.fillStyle = '#000000';
      ctx.fillStyle = cssColor;
      ctx.fillRect(0, 0, 1, 1);
      const d = ctx.getImageData(0, 0, 1, 1).data;
      return [d[0], d[1], d[2], d[3] / 255];
    }

    function composite(fg, bg) {
      const a = fg[3];
      return [
        fg[0] * a + bg[0] * (1 - a),
        fg[1] * a + bg[1] * (1 - a),
        fg[2] * a + bg[2] * (1 - a),
        1,
      ];
    }

    function resolvedBackground(el) {
      const chain = [];
      let cur = el;
      while (cur && cur.nodeType === 1) {
        chain.push(cur);
        cur = cur.parentElement;
      }
      chain.reverse();
      let bg = document.documentElement.getAttribute('data-theme') === 'dark'
        ? [15, 15, 19, 1]
        : [247, 247, 249, 1];
      for (const node of chain) {
        const c = parseColor(getComputedStyle(node).backgroundColor);
        if (c[3] > 0) bg = composite(c, bg);
      }
      return bg;
    }

    function effectiveOpacity(el) {
      let op = 1;
      let cur = el;
      while (cur && cur.nodeType === 1) {
        op *= parseFloat(getComputedStyle(cur).opacity || '1');
        cur = cur.parentElement;
      }
      return op;
    }

    function luminance(rgb) {
      const ch = rgb.slice(0, 3).map((v) => {
        const s = v / 255;
        return s <= 0.04045 ? s / 12.92 : Math.pow((s + 0.055) / 1.055, 2.4);
      });
      return 0.2126 * ch[0] + 0.7152 * ch[1] + 0.0722 * ch[2];
    }

    function contrast(fg, bg) {
      const l1 = luminance(fg);
      const l2 = luminance(bg);
      return (Math.max(l1, l2) + 0.05) / (Math.min(l1, l2) + 0.05);
    }

    const failures = [];
    let checked = 0;

    for (const sel of selectors) {
      const root = document.querySelector(sel);
      if (!root) continue;
      const rootRect = root.getBoundingClientRect();
      if (rootRect.width <= 0 || rootRect.height <= 0) continue;

      const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
      const seen = new Set();
      let node;
      while ((node = walker.nextNode())) {
        const text = (node.nodeValue || '').trim();
        if (!text || text === '·') continue;
        const el = node.parentElement;
        if (!el || seen.has(el)) continue;
        seen.add(el);
        const style = getComputedStyle(el);
        if (style.display === 'none' || style.visibility === 'hidden' || el.classList.contains('sr-only')) continue;
        const rect = el.getBoundingClientRect();
        if (rect.width <= 0 || rect.height <= 0) continue;
        if (el.matches(':disabled')) continue;

        const bg = resolvedBackground(el);
        const rawFg = parseColor(style.color);
        const op = effectiveOpacity(el);
        const fg = composite([rawFg[0], rawFg[1], rawFg[2], rawFg[3] * op], bg);
        const ratio = contrast(fg, bg);
        checked += 1;
        if (ratio < 4.5) {
          failures.push({
            selector: sel,
            tag: el.tagName.toLowerCase(),
            cls: el.className,
            text: text.slice(0, 40),
            ratio: Number(ratio.toFixed(2)),
            color: style.color,
            bg: bg.slice(0, 3).map((v) => Math.round(v)),
          });
        }
      }
    }
    return { checked, failures };
  }, containerSelectors);
}

test.describe('Admin core failure diagnostics E2E', () => {
  test.use({ baseURL: BASE_URL });

  test.beforeAll(async ({}, testInfo) => {
    if (testInfo.project.name !== 'desktop-chromium') return;
    await startIsolatedServer();
  });

  test.afterAll(async ({}, testInfo) => {
    if (testInfo.project.name !== 'desktop-chromium') return;
    await stopIsolatedServer();
  });

  test.beforeEach(async ({ page }, testInfo) => {
    if (testInfo.project.name !== 'desktop-chromium') return;
    runSeed('reset');
    await page.setViewportSize({ width: 1280, height: 800 });
    await login(page);
  });

  test('1. 1-item auto-queue failure inline retry on /admin/matches sends CSRF POST without opening .diag-rail', async ({ page }, testInfo) => {
    test.skip(testInfo.project.name !== 'desktop-chromium', '独立实例仅在 desktop-chromium 运行');
    runSeed(
      'seed-single-bio',
      seeded.soloBioArtistId,
      'last.fm returned HTTP 429 too many requests https://ws.audioscrobbler.com/2.0/?api_key=TOPSECRET_E2E_KEY'
    );

    await page.goto('/admin/matches');
    const strip = page.locator('.issue-strip[data-auto-queue-strip]');
    await expect(strip).toBeVisible();
    await expect(strip).toContainText('自动补简介');
    await expect(strip).toContainText('Solo Bio Artist');
    await expect(strip).toContainText('已试 3/3 次');
    // Double-boundary credential redaction: raw api_key must never appear.
    await expect(strip).not.toContainText('TOPSECRET_E2E_KEY');

    const retryBtn = strip.locator('button[data-strip-retry]');
    await expect(retryBtn).toBeVisible();
    await expect(retryBtn).toHaveText('重试');

    const expectedCSRF = await page.locator('meta[name="csrf-token"]').getAttribute('content');
    expect(expectedCSRF).toBeTruthy();

    let capturedReq = null;
    const retryRespPromise = page.waitForResponse((res) => {
      if (res.request().method() === 'POST' && res.url().includes(`/admin/matches/biographies/auto-queue/${seeded.soloBioArtistId}/retry`)) {
        capturedReq = res.request();
        return true;
      }
      return false;
    });

    await retryBtn.click();
    const retryResp = await retryRespPromise;
    expect(retryResp.status()).toBe(200);
    expect(capturedReq.headers()['x-csrf-token']).toBe(expectedCSRF);
    const payload = await retryResp.json();
    expect(payload.ok).toBe(true);
    expect(payload.matched).toBe(true);

    // Must NOT open .diag-rail for single-item inline retry.
    await expect(page.locator('#diag-rail.is-open')).toHaveCount(0);
    expect(await page.evaluate(() => document.body.classList.contains('diag-open'))).toBe(false);

    // Worker completes the no-identity artist cleanly without external network;
    // issue strip transitions away from failed state and hides cleanly.
    await expect.poll(async () => Number(runSeed('count-bio-queue', seeded.soloBioArtistId)), { timeout: 10_000 }).toBe(0);
    await page.evaluate(() => document.dispatchEvent(new CustomEvent('032:auto-queue-changed')));
    await expect(strip).toBeHidden();
    await expect(page.locator('#diag-rail.is-open')).toHaveCount(0);
  });

  test('2. Multi-item failure opens .diag-rail with strict #now-playing mutual exclusion and player-bar clearance', async ({ page }, testInfo) => {
    test.skip(testInfo.project.name !== 'desktop-chromium', '独立实例仅在 desktop-chromium 运行');
    // At 1920px, .issue-strip aligns actions near its text (left of the 420px right slot)
    // so the strip trigger remains clickable even while #now-playing is expanded.
    await page.setViewportSize({ width: 1920, height: 1080 });
    runSeed(
      'seed-multi-auto',
      seeded.multiBioPerformerId,
      seeded.multiBioComposerId,
      seeded.multiImageArtistId
    );

    await page.goto('/admin/matches');
    const strip = page.locator('.issue-strip[data-auto-queue-strip]');
    await expect(strip).toBeVisible();
    await expect(strip).toContainText('3 项自动补全失败');
    await expect(strip).toContainText('补简介 2');
    await expect(strip).toContainText('补图 1');

    // First expand #now-playing via #player-btn-queue.
    const queueBtn = page.locator('#player-btn-queue');
    await expect(queueBtn).toBeVisible();
    await queueBtn.click();
    await expect(page.locator('#now-playing')).toHaveAttribute('aria-hidden', 'false');
    expect(await page.evaluate(() => document.body.classList.contains('np-collapsed'))).toBe(false);

    // Clicking the strip opens .diag-rail and collapses #now-playing.
    await strip.locator('button[data-diag-key]').click();
    const rail = page.locator('#diag-rail');
    await expect(rail).toBeVisible();
    await expect(rail).toHaveClass(/is-open/);
    await expect(rail.locator('#diag-rail-list > li.diag-item')).toHaveCount(2);
    await expect(page.locator('#now-playing')).toHaveAttribute('aria-hidden', 'true');
    expect(await page.evaluate(() => document.body.classList.contains('np-collapsed'))).toBe(true);
    expect(await page.evaluate(() => document.body.classList.contains('diag-open'))).toBe(true);

    // Verify role-aware entity links inside .diag-rail (performer vs pure credit).
    await expect(rail.locator(`a[href="/admin/artists/${seeded.multiBioPerformerId}?view=profile"]`)).toBeVisible();
    await expect(rail.locator(`a[href="/admin/credits/${seeded.multiBioComposerId}"]`)).toBeVisible();

    // Verify .diag-rail bottom clears .global-player and z-index < 1000.
    await waitShellAnimations(page);
    const geom = await page.evaluate(() => {
      const r = document.querySelector('#diag-rail');
      const p = document.querySelector('.global-player');
      const rRect = r.getBoundingClientRect();
      const pRect = p.getBoundingClientRect();
      return {
        railBottom: rRect.bottom,
        playerTop: pRect.top,
        railZ: Number(getComputedStyle(r).zIndex),
        playerZ: Number(getComputedStyle(p).zIndex),
      };
    });
    expect(geom.railBottom).toBeLessThanOrEqual(geom.playerTop + 1);
    expect(geom.railZ).toBeLessThan(1000);
    expect(geom.railZ).toBeLessThan(geom.playerZ);

    // Clicking #player-btn-queue re-opens #now-playing and closes .diag-rail.
    await queueBtn.click();
    await expect(page.locator('#now-playing')).toHaveAttribute('aria-hidden', 'false');
    expect(await page.evaluate(() => document.body.classList.contains('np-collapsed'))).toBe(false);
    await expect(rail).toBeHidden();
    expect(await page.evaluate(() => document.body.classList.contains('diag-open'))).toBe(false);
  });

  test('3. Escape closes .diag-rail in capture phase without leaking and restores focus to trigger', async ({ page }, testInfo) => {
    test.skip(testInfo.project.name !== 'desktop-chromium', '独立实例仅在 desktop-chromium 运行');
    runSeed(
      'seed-multi-auto',
      seeded.multiBioPerformerId,
      seeded.multiBioComposerId,
      seeded.multiImageArtistId
    );

    await page.goto('/admin/matches');
    const trigger = page.locator('.issue-strip[data-auto-queue-strip] button[data-diag-key]');
    await expect(trigger).toBeVisible();

    await page.evaluate(() => {
      window.__diagEscLeaks = 0;
      window.addEventListener('keydown', (e) => {
        if (e.key === 'Escape') window.__diagEscLeaks += 1;
      });
    });

    await trigger.click();
    const rail = page.locator('#diag-rail');
    await expect(rail).toBeVisible();
    await expect(rail).toHaveClass(/is-open/);
    await expect(rail.locator('#diag-rail-list > li.diag-item')).toHaveCount(2);

    // Nested popover Escape closes popover first without closing rail or leaking.
    await rail.locator('#diag-rail-more-btn').click();
    await expect(rail.locator('.diag-popover-menu')).toBeVisible();
    await page.keyboard.press('Escape');
    await expect(rail.locator('.diag-popover-menu')).toBeHidden();
    await expect(rail).toBeVisible();
    expect(await page.evaluate(() => window.__diagEscLeaks)).toBe(0);

    // Next Escape closes .diag-rail cleanly without leaking and restores focus to trigger.
    await page.keyboard.press('Escape');
    await expect(rail).toBeHidden();
    expect(await page.evaluate(() => document.body.classList.contains('diag-open'))).toBe(false);
    expect(await page.evaluate(() => window.__diagEscLeaks)).toBe(0);
    await expect(trigger).toBeFocused();
  });

  test('4. PJAX navigation closes open .diag-rail; whitelist ?diag= opens rail while non-whitelist is rejected', async ({ page }, testInfo) => {
    test.skip(testInfo.project.name !== 'desktop-chromium', '独立实例仅在 desktop-chromium 运行');
    runSeed(
      'seed-multi-auto',
      seeded.multiBioPerformerId,
      seeded.multiBioComposerId,
      seeded.multiImageArtistId
    );

    await page.goto('/admin/matches');
    await page.evaluate(() => { window.__pjaxMarker = 'alive'; });

    await page.locator('.issue-strip[data-auto-queue-strip] button[data-diag-key]').click();
    const rail = page.locator('#diag-rail');
    await expect(rail).toBeVisible();
    await expect(rail).toHaveClass(/is-open/);

    // Navigate via real PJAX sidebar link -> closes rail without full reload.
    await page.locator('#sidebar-admin-items a[href="/admin/enrichment"]').click();
    await expect(page).toHaveURL(/\/admin\/enrichment$/);
    expect(await page.evaluate(() => window.__pjaxMarker)).toBe('alive');
    await expect(rail).toBeHidden();
    expect(await page.evaluate(() => document.body.classList.contains('diag-open'))).toBe(false);

    // PJAX navigation to whitelisted ?diag=auto:bio automatically opens .diag-rail.
    await page.evaluate(() => {
      const a = document.createElement('a');
      a.id = 'pjax-diag-good';
      a.href = '/admin/matches?diag=auto:bio';
      a.textContent = 'open good diag';
      document.querySelector('#app-main').append(a);
    });
    await page.locator('#pjax-diag-good').click();
    await expect(page).toHaveURL(/\/admin\/matches\?diag=auto:bio$/);
    expect(await page.evaluate(() => window.__pjaxMarker)).toBe('alive');
    await expect(rail).toBeVisible();
    await expect(rail).toHaveClass(/is-open/);
    await expect(rail.locator('#diag-rail-title')).toContainText('自动补简介失败');
    await expect(rail.locator('#diag-rail-list > li.diag-item')).toHaveCount(2);

    // Non-whitelisted ?diag=evil:1 must NOT open .diag-rail (both via PJAX and direct load).
    await page.evaluate(() => {
      const a = document.createElement('a');
      a.id = 'pjax-diag-evil';
      a.href = '/admin/matches?diag=evil:1';
      a.textContent = 'open evil diag';
      document.querySelector('#app-main').append(a);
    });
    await page.locator('#pjax-diag-evil').click();
    await expect(page).toHaveURL(/\/admin\/matches\?diag=evil:1$/);
    await expect(rail).toBeHidden();
    expect(await page.evaluate(() => document.body.classList.contains('diag-open'))).toBe(false);

    await page.goto('/admin/matches?diag=evil:1');
    await expect(page.locator('#diag-rail.is-open')).toHaveCount(0);
    expect(await page.evaluate(() => document.body.classList.contains('diag-open'))).toBe(false);
  });

  test('5. Stale auto-queue failure auto-prunes once artist receives biography', async ({ page }, testInfo) => {
    test.skip(testInfo.project.name !== 'desktop-chromium', '独立实例仅在 desktop-chromium 运行');
    runSeed('seed-single-bio', seeded.staleBioArtistId, 'wikipedia timeout after 15s');

    await page.goto('/admin/matches');
    const strip = page.locator('.issue-strip[data-auto-queue-strip]');
    await expect(strip).toBeVisible();
    await expect(strip).toContainText('Stale Prune Artist');

    const beforeResp = await page.request.get('/admin/matches/biographies/auto-queue/items.json?status=failed');
    expect(beforeResp.status()).toBe(200);
    expect((await beforeResp.json()).total).toBe(1);

    // Artist receives a biography -> subsequent read filters and prunes the stale row.
    runSeed('give-bio', seeded.staleBioArtistId, '这是一段已补全的艺人简介内容。');

    const afterResp = await page.request.get('/admin/matches/biographies/auto-queue/items.json?status=failed');
    expect(afterResp.status()).toBe(200);
    const afterJson = await afterResp.json();
    expect(afterJson.total).toBe(0);
    expect(afterJson.items).toEqual([]);

    await page.reload();
    await expect(strip).toBeHidden();
    expect(Number(runSeed('count-bio-queue', seeded.staleBioArtistId))).toBe(0);
  });

  test('6. Pre-migration historical run (detailAvailable: false) renders non-clickable .legacy-no-detail plain text', async ({ page }, testInfo) => {
    test.skip(testInfo.project.name !== 'desktop-chromium', '独立实例仅在 desktop-chromium 运行');
    const legacyRunId = Number(runSeed('seed-legacy-run'));
    expect(legacyRunId).toBeGreaterThan(0);

    // Verify API DTO contract explicitly reports detailAvailable: false.
    const apiResp = await page.request.get(`/admin/matches/biographies/runs/${legacyRunId}/items.json?outcome=failed`);
    expect(apiResp.status()).toBe(200);
    const dto = await apiResp.json();
    expect(dto.detailAvailable).toBe(false);
    expect(dto.runFailedCount).toBe(4);
    expect(dto.recordedTotal).toBe(0);
    expect(dto.items).toEqual([]);

    await page.goto('/admin/matches?tab=tasks');
    const bioCard = page.locator('article[data-pipeline-kind="artistBio"]');
    const legacySpan = bioCard.locator('.legacy-no-detail');
    await expect(legacySpan).toBeVisible();
    await expect(legacySpan).toContainText('失败 4（早于诊断升级，未记录明细）');
    await expect(bioCard.locator(`button[data-diag-key="run:bio:${legacyRunId}"]`)).toHaveCount(0);

    const meta = await legacySpan.evaluate((el) => ({
      tag: el.tagName,
      hasDiagKey: el.hasAttribute('data-diag-key'),
    }));
    expect(meta.tag).toBe('SPAN');
    expect(meta.hasDiagKey).toBe(false);

    await legacySpan.click();
    await expect(page.locator('#diag-rail.is-open')).toHaveCount(0);
    expect(await page.evaluate(() => document.body.classList.contains('diag-open'))).toBe(false);
  });

  test('7. Release Group 135 failed files paginate cleanly via 加载更多 until tail items #131-#135', async ({ page }, testInfo) => {
    test.skip(testInfo.project.name !== 'desktop-chromium', '独立实例仅在 desktop-chromium 运行');
    runSeed('seed-rg-135', seeded.libraryId);

    await page.goto('/admin');
    // Regular scan card must stay healthy (deduplicated from RG rebuild's 135 errors).
    await expect(page.locator('#scan-errors-trigger')).toBeHidden();

    const rgBtn = page.locator('section[aria-label="MusicBrainz 身份"] button.diag-link-btn[data-diag-key="rg"]');
    await expect(rgBtn).toBeVisible();
    await expect(rgBtn).toContainText('135 个文件读取失败');

    await rgBtn.click();
    const rail = page.locator('#diag-rail');
    await expect(rail).toBeVisible();
    await expect(rail).toHaveClass(/is-open/);
    await expect(rail.locator('#diag-rail-title')).toContainText('135');

    const rows = rail.locator('#diag-rail-list > li.diag-item');
    const foot = rail.locator('#diag-rail-foot');
    const loadMore = rail.locator('button[data-diag-load-more]');

    await expect(rows).toHaveCount(50);
    await expect(foot).toContainText('已显示 50 / 共 135 项');
    await expect(loadMore).toBeVisible();

    await loadMore.click();
    await expect(rows).toHaveCount(100);
    await expect(foot).toContainText('已显示 100 / 共 135 项');
    await expect(loadMore).toBeVisible();

    await loadMore.click();
    await expect(rows).toHaveCount(135);
    await expect(foot).toContainText('已显示 135 / 共 135 项');
    await expect(loadMore).toHaveCount(0);

    for (let i = 131; i <= 135; i += 1) {
      const padded = String(i).padStart(3, '0');
      await expect(rail.locator('#diag-rail-list')).toContainText(`rg-e2e/album-${padded}/track-${padded}.flac`);
    }
  });

  test('8. Review Center (/admin/review) Ring 3 opens .diag-rail in place, syncs in-place cleanup, and isolates sidebar nav-badge', async ({ page }, testInfo) => {
    test.skip(testInfo.project.name !== 'desktop-chromium', '独立实例仅在 desktop-chromium 运行');
    // At 1920px push mode, Ring 3 row triggers stay uncovered while .diag-rail is open,
    // letting us verify both in-place opening and switching directly between alerts.
    await page.setViewportSize({ width: 1920, height: 1080 });
    runSeed(
      'seed-multi-auto',
      seeded.multiBioPerformerId,
      seeded.multiBioComposerId,
      seeded.multiImageArtistId
    );
    const rg = JSON.parse(runSeed('seed-rg-135', seeded.libraryId));
    const rgScanKey = `scan:${rg.rgJobId}`;

    await page.goto('/admin/review');

    // Ring 1 core pending count is 0, so sidebar nav-badge must NOT include the 138 failure counts.
    await expect(page.locator('.sidebar [data-badge-key="core"]')).toHaveCount(0);
    await expect(page.locator('.review-hub-count-pill')).toContainText('核心审核已清零');

    const ring3 = page.locator('#review-hub-ops');
    await expect(ring3).toBeVisible();

    const bioViewBtn = ring3.locator('button.diag-link-btn[data-diag-key="auto:bio"]');
    await expect(bioViewBtn).toBeVisible();
    await expect(bioViewBtn).toHaveText('查看');

    await bioViewBtn.click();
    // Stays on /admin/review without navigating away.
    await expect(page).toHaveURL(/\/admin\/review$/);
    const rail = page.locator('#diag-rail');
    await expect(rail).toBeVisible();
    await expect(rail).toHaveClass(/is-open/);
    await expect(rail.locator('#diag-rail-title')).toContainText('自动补简介失败（2）');
    await expect(rail.locator('#diag-rail-list > li.diag-item')).toHaveCount(2);

    // Clicking RG [查看] (bound to concrete scan:<rgJobId>) switches .diag-rail in place on /admin/review.
    const rgViewBtn = ring3.locator(`button.diag-link-btn[data-diag-key="${rgScanKey}"]`);
    await expect(rgViewBtn).toBeVisible();
    await rgViewBtn.click();
    await expect(page).toHaveURL(/\/admin\/review$/);
    await expect(rail.locator('#diag-rail-title')).toContainText('135');
    await expect(rail.locator('#diag-rail-list > li.diag-item')).toHaveCount(50);

    // Verify Ring 3 in-place cleanup sync (Codex P2 #16): clearing the only remaining
    // auto-queue failure inside .diag-rail removes the Ring 3 row and hides #review-hub-ops
    // without closing or tearing down the open .diag-rail.
    runSeed('reset');
    runSeed('seed-single-bio', seeded.soloBioArtistId, 'wikipedia request timeout after 15s');
    await page.goto('/admin/review');
    await expect(ring3).toBeVisible();
    const soloBioRowBtn = ring3.locator('button.diag-link-btn[data-diag-key="auto:bio"]');
    await expect(soloBioRowBtn).toBeVisible();
    await soloBioRowBtn.click();
    await expect(rail).toBeVisible();
    await expect(rail.locator('#diag-rail-list > li.diag-item')).toHaveCount(1);

    await rail.locator('#diag-rail-list button[data-diag-row-action="dismiss"]').first().click();
    await expect(rail.locator('#diag-rail-list .diag-queued-tag')).toContainText('已忽略');
    // Rail stays open with the completed row, while Ring 3 syncs and hides cleanly.
    await expect(rail).toBeVisible();
    await expect(ring3).toBeHidden();
  });

  test('9. XSS payloads in error messages render as escaped visible text with window.__xss === undefined', async ({ page }, testInfo) => {
    test.skip(testInfo.project.name !== 'desktop-chromium', '独立实例仅在 desktop-chromium 运行');
    const xssPayload = '<img src=x onerror="window.__xss=1"><script>window.__xss=1</script>';
    runSeed('seed-single-bio', seeded.xssBioArtistId, xssPayload);

    await page.goto('/admin/matches');
    const strip = page.locator('.issue-strip[data-auto-queue-strip]');
    await expect(strip).toBeVisible();
    await expect(strip).toContainText(xssPayload);
    expect(await strip.locator('img, script').count()).toBe(0);

    // Open .diag-rail via desktop [详情] and expand raw error block (L3).
    await strip.locator('.issue-strip-desktop-actions button[data-diag-key="auto:bio"]').click();
    const rail = page.locator('#diag-rail');
    await expect(rail).toBeVisible();
    await expect(rail.locator('.diag-item-reason')).toContainText(xssPayload);

    const rawToggle = rail.locator('.raw-toggle').first();
    await expect(rawToggle).toBeVisible();
    await rawToggle.click();
    const rawCode = rail.locator('.diag-raw-code').first();
    await expect(rawCode).toBeVisible();
    await expect(rawCode).toHaveText(xssPayload);

    expect(await rail.locator('img, script').count()).toBe(0);
    expect(await page.evaluate(() => window.__xss)).toBeUndefined();
  });

  test('10. Multi-viewport (1280/1920/2560/3840/375) + dark & light themes: layout, zero overflow, WCAG contrast >= 4.5:1, screenshots', async ({ page }, testInfo) => {
    test.skip(testInfo.project.name !== 'desktop-chromium', '独立实例仅在 desktop-chromium 运行');
    test.setTimeout(90_000);

    runSeed(
      'seed-multi-auto',
      seeded.multiBioPerformerId,
      seeded.multiBioComposerId,
      seeded.multiImageArtistId
    );

    const takeShot = async (filename) => {
      if (!SCREENSHOT_DIR) return;
      fs.mkdirSync(SCREENSHOT_DIR, { recursive: true });
      await page.screenshot({ path: path.join(SCREENSHOT_DIR, filename), fullPage: false });
    };

    const viewports = [
      { width: 1280, height: 800, mode: 'overlay' },
      { width: 1920, height: 1080, mode: 'push' },
      { width: 2560, height: 1080, mode: 'wide' },
      { width: 3840, height: 1440, mode: 'wide' },
      { width: 375, height: 812, mode: 'mobile' },
    ];

    for (const vp of viewports) {
      for (const theme of ['light', 'dark']) {
        await page.setViewportSize({ width: vp.width, height: vp.height });
        await page.goto('/admin/matches');
        await setTheme(page, theme);

        const strip = page.locator('.issue-strip[data-auto-queue-strip]');
        await expect(strip).toBeVisible();

        if (vp.mode === 'mobile') {
          const stripMetrics = await strip.locator('.issue-strip-text').evaluate((el) => {
            const cs = getComputedStyle(el);
            const lh = parseFloat(cs.lineHeight) || parseFloat(cs.fontSize) * 1.45;
            return { height: el.getBoundingClientRect().height, maxTwoLines: lh * 2 + 4 };
          });
          expect(stripMetrics.height, `375 ${theme} strip lines`).toBeLessThanOrEqual(stripMetrics.maxTwoLines);
        }

        // Open .diag-rail and wait for items + shell transition.
        await strip.locator('button[data-diag-key]').click();
        const rail = page.locator('#diag-rail');
        await expect(rail).toBeVisible();
        await expect(rail).toHaveClass(/is-open/);
        await expect(rail.locator('#diag-rail-list > li.diag-item')).toHaveCount(2);
        await waitShellAnimations(page);

        const metrics = await page.evaluate(() => {
          const main = document.querySelector('#app-main');
          const mainCS = getComputedStyle(main);
          const mainRect = main.getBoundingClientRect();
          const railEl = document.querySelector('#diag-rail');
          const railCS = getComputedStyle(railEl);
          const railRect = railEl.getBoundingClientRect();
          const header = main.querySelector('.admin-header');
          const headerRect = header ? header.getBoundingClientRect() : null;
          const headerBtns = [...main.querySelectorAll('.admin-header-actions button')].map((b) => b.getBoundingClientRect());
          const playerRect = document.querySelector('.global-player').getBoundingClientRect();
          const sidebarRect = document.querySelector('.sidebar').getBoundingClientRect();
          return {
            scrollWidth: document.documentElement.scrollWidth,
            innerWidth: window.innerWidth,
            mainMaxWidth: mainCS.maxWidth,
            mainMarginRight: parseFloat(mainCS.marginRight),
            mainPaddingLeft: parseFloat(mainCS.paddingLeft),
            mainPaddingRight: parseFloat(mainCS.paddingRight),
            mainRect: { left: mainRect.left, right: mainRect.right, width: mainRect.width },
            headerRect: headerRect ? { left: headerRect.left, right: headerRect.right, width: headerRect.width } : null,
            headerBtnMaxRight: headerBtns.length ? Math.max(...headerBtns.map((r) => r.right)) : 0,
            railRect: { top: railRect.top, bottom: railRect.bottom, left: railRect.left, right: railRect.right, width: railRect.width },
            railShadow: railCS.boxShadow,
            playerRect: { top: playerRect.top, bottom: playerRect.bottom },
            sidebarRect: { top: sidebarRect.top, bottom: sidebarRect.bottom },
            hasDiagOpen: document.body.classList.contains('diag-open'),
            hasAdminWorkspace: document.body.classList.contains('admin-workspace'),
          };
        });

        // Zero horizontal overflow on every viewport + theme.
        expect(metrics.scrollWidth, `${vp.width} ${theme} overflow`).toBeLessThanOrEqual(metrics.innerWidth);
        expect(metrics.hasDiagOpen, `${vp.width} ${theme} diag-open`).toBe(true);

        if (vp.mode === 'overlay') {
          // 1280px overlay: #app-main is NOT squeezed; rail floats with drawer shadow.
          expect(metrics.mainMarginRight, `1280 ${theme} marginRight`).toBe(0);
          expect(metrics.railShadow, `1280 ${theme} boxShadow`).not.toBe('none');
          expect(metrics.railRect.bottom, `1280 ${theme} clears player`).toBeLessThanOrEqual(metrics.playerRect.top + 1);
          if (theme === 'light') {
            await takeShot('diag-1280-light-overlay.png');
          }
        } else if (vp.mode === 'push') {
          // 1920px push: body.admin-workspace.diag-open pushes #app-main so header buttons are not overlapped.
          expect(metrics.hasAdminWorkspace, `1920 ${theme} admin-workspace`).toBe(true);
          expect(Math.abs(metrics.mainMarginRight - metrics.railRect.width), `1920 ${theme} push width`).toBeLessThanOrEqual(2);
          expect(metrics.headerBtnMaxRight, `1920 ${theme} header buttons clear rail`).toBeLessThanOrEqual(metrics.railRect.left + 1);
          expect(metrics.railRect.bottom, `1920 ${theme} clears player`).toBeLessThanOrEqual(metrics.playerRect.top + 1);
          if (theme === 'dark') {
            await takeShot('diag-1920-dark-push.png');
          }
        } else if (vp.mode === 'wide') {
          // 2560px & 3840px wide: #app-main has no fixed max-width, .admin-wrap child centered, push works cleanly.
          expect(metrics.mainMaxWidth, `${vp.width} ${theme} #app-main max-width`).toBe('none');
          expect(Math.abs(metrics.mainMarginRight - metrics.railRect.width), `${vp.width} ${theme} push width`).toBeLessThanOrEqual(2);
          if (metrics.headerRect) {
            const innerLeft = metrics.mainRect.left + metrics.mainPaddingLeft;
            const innerRight = metrics.mainRect.right - metrics.mainPaddingRight;
            const mainCenter = (innerLeft + innerRight) / 2;
            const headerCenter = (metrics.headerRect.left + metrics.headerRect.right) / 2;
            expect(Math.abs(headerCenter - mainCenter), `${vp.width} ${theme} .admin-wrap centered`).toBeLessThanOrEqual(2);
          }
          expect(metrics.headerBtnMaxRight, `${vp.width} ${theme} header buttons clear rail`).toBeLessThanOrEqual(metrics.railRect.left + 1);
        } else if (vp.mode === 'mobile') {
          // 375px mobile bottom sheet: clears bottom nav (60px) + player bar, full width, zero overflow.
          expect(metrics.railRect.width, `375 ${theme} sheet width`).toBeGreaterThanOrEqual(vp.width - 2);
          expect(metrics.railRect.bottom, `375 ${theme} sheet clears mobile nav`).toBeLessThanOrEqual(metrics.sidebarRect.top + 2);
          expect(metrics.railRect.bottom, `375 ${theme} sheet clears player`).toBeLessThanOrEqual(metrics.playerRect.top + 1);
          expect(metrics.railRect.top, `375 ${theme} sheet top visible`).toBeGreaterThanOrEqual(0);
          if (theme === 'dark') {
            await takeShot('diag-375-dark-sheet.png');
          }
        }

        // WCAG text contrast >= 4.5:1 inside .issue-strip and .diag-rail in BOTH themes.
        const contrastCheck = await measureMinContrast(page, ['.issue-strip[data-auto-queue-strip]', '#diag-rail']);
        expect(contrastCheck.checked, `${vp.width} ${theme} contrast elements checked`).toBeGreaterThan(5);
        expect(contrastCheck.failures, `${vp.width} ${theme} WCAG contrast failures`).toEqual([]);

        // Close rail before switching theme/viewport.
        await page.locator('#diag-rail-close').click();
        await expect(rail).toBeHidden();
      }
    }

    // Verify Codex P2 #12: single-failure .issue-strip keeps desktop inline [重试][详情][⋯]
    // and collapses to single compact [处理] button on <= 900px mobile viewports.
    runSeed('reset');
    runSeed('seed-single-bio', seeded.soloBioArtistId, 'wikipedia request timeout after 15s');

    await page.setViewportSize({ width: 1280, height: 800 });
    await page.goto('/admin/matches');
    const singleStrip = page.locator('.issue-strip[data-auto-queue-strip]');
    await expect(singleStrip).toBeVisible();
    await expect(singleStrip.locator('.issue-strip-desktop-actions')).toBeVisible();
    await expect(singleStrip.locator('.issue-strip-mobile-action')).toBeHidden();

    await page.setViewportSize({ width: 375, height: 812 });
    await expect(singleStrip.locator('.issue-strip-desktop-actions')).toBeHidden();
    const mobileHandleBtn = singleStrip.locator('.issue-strip-mobile-action');
    await expect(mobileHandleBtn).toBeVisible();
    await expect(mobileHandleBtn).toHaveText('处理');
    await mobileHandleBtn.click();
    const mobileRail = page.locator('#diag-rail');
    await expect(mobileRail).toBeVisible();
    await expect(mobileRail).toHaveClass(/is-open/);
    await expect(mobileRail.locator('#diag-rail-list > li.diag-item')).toHaveCount(1);
    await page.locator('#diag-rail-close').click();
    await expect(mobileRail).toBeHidden();
  });

  test('11. Pagination offset recalculation after dismissal & batch-clear confirmation snapshot (Codex P1 #1/#2) + subdued contrast', async ({ page }, testInfo) => {
    test.skip(testInfo.project.name !== 'desktop-chromium', '独立实例仅在 desktop-chromium 运行');
    runSeed('seed-bio-batch', 25);

    await page.setViewportSize({ width: 1920, height: 1080 });
    await page.goto('/admin/matches');
    const strip = page.locator('.issue-strip[data-auto-queue-strip]');
    await expect(strip).toBeVisible();
    await expect(strip).toContainText('25 项自动补全失败');

    await strip.locator('button[data-diag-key="auto:bio"]').click();
    const rail = page.locator('#diag-rail');
    await expect(rail).toBeVisible();
    await expect(rail).toHaveClass(/is-open/);
    await expect(rail.locator('#diag-rail-title')).toContainText('25');

    const rows = rail.locator('#diag-rail-list > li.diag-item');
    const foot = rail.locator('#diag-rail-foot');
    const loadMore = rail.locator('button[data-diag-load-more]');
    await expect(rows).toHaveCount(20);
    await expect(foot).toContainText('已显示 20 / 共 25 项');
    await expect(loadMore).toBeVisible();

    // Dismiss 2 items on page 1 -> rows stay visually subdued, serverOffset decrements 20 -> 18.
    await rows.nth(0).locator('button[data-diag-row-action="dismiss"]').click();
    await expect(rows.nth(0)).toHaveClass(/is-subdued/);
    await rows.nth(1).locator('button[data-diag-row-action="dismiss"]').click();
    await expect(rows.nth(1)).toHaveClass(/is-subdued/);
    await expect(foot).toContainText('已显示 18 / 共 23 项');

    // Verify subdued completed rows still meet WCAG >= 4.5:1 in both light and dark themes (Codex P2 #10).
    for (const theme of ['light', 'dark']) {
      await setTheme(page, theme);
      const subduedContrast = await measureMinContrast(page, ['#diag-rail']);
      expect(subduedContrast.failures, `subdued row contrast in ${theme}`).toEqual([]);
    }

    // Load next page: must request offset=18 (NOT offset=20) so zero items are skipped!
    let loadMoreURL = '';
    const page2Resp = page.waitForResponse((res) => {
      if (res.url().includes('/admin/matches/biographies/auto-queue/items.json') && res.url().includes('offset=')) {
        loadMoreURL = res.url();
        return true;
      }
      return false;
    });
    await loadMore.click();
    expect((await page2Resp).status()).toBe(200);
    expect(new URL(loadMoreURL).searchParams.get('offset')).toBe('18');

    // All 25 unique artists are now rendered (2 subdued + 23 active), zero duplicates, zero skipped tail items.
    await expect(rows).toHaveCount(25);
    await expect(foot).toContainText('已显示 23 / 共 23 项');
    await expect(loadMore).toHaveCount(0);
    const uniqueEntityIds = await rows.evaluateAll((els) => new Set(els.map((el) => el.dataset.diagEntityId)).size);
    expect(uniqueEntityIds).toBe(25);
    for (let i = 1; i <= 5; i += 1) {
      await expect(rail.locator('#diag-rail-list')).toContainText(`Batch Bio Artist ${String(i).padStart(3, '0')}`);
    }

    // P1 #1: Open batch-clear confirm bar -> shows exact snapshot count (23).
    // Dismissing 1 active row while confirm bar is open MUST invalidate & hide the stale confirm bar!
    await rail.locator('#diag-rail-more-btn').click();
    await rail.locator('.diag-popover-item').click();
    const confirmBar = rail.locator('#diag-rail-confirm');
    await expect(confirmBar).toBeVisible();
    await expect(confirmBar).toContainText('确认忽略 (23)');

    await rows.nth(2).locator('button[data-diag-row-action="dismiss"]').click();
    await expect(rows.nth(2)).toHaveClass(/is-subdued/);
    await expect(confirmBar).toBeHidden();

    // Re-open confirm bar -> snapshot now captures exact 22 active artistIds and submits that exact set.
    const expectedSnapshot = await rows.evaluateAll((els) =>
      els
        .filter((el) => el.dataset.diagRowDone !== '1' && el.dataset.diagStatus !== 'resolved')
        .map((el) => Number(el.dataset.diagEntityId))
    );
    expect(expectedSnapshot).toHaveLength(22);

    await rail.locator('#diag-rail-more-btn').click();
    await rail.locator('.diag-popover-item').click();
    await expect(confirmBar).toBeVisible();
    await expect(confirmBar).toContainText('确认忽略 (22)');

    let postedBody = null;
    const clearRespPromise = page.waitForResponse((res) => {
      if (res.request().method() === 'POST' && res.url().includes('/admin/matches/biographies/auto-queue/clear-failed')) {
        postedBody = res.request().postDataJSON();
        return true;
      }
      return false;
    });
    await confirmBar.locator('button.danger-button').click();
    const clearResp = await clearRespPromise;
    expect(clearResp.status()).toBe(200);
    expect(postedBody.artistIds).toEqual(expectedSnapshot);

    await expect(confirmBar).toBeHidden();
    await expect(rail.locator('#diag-rail-title')).toHaveText('自动补简介失败');
    const afterApi = await (await page.request.get('/admin/matches/biographies/auto-queue/items.json?status=failed')).json();
    expect(afterApi.total).toBe(0);
  });
});
