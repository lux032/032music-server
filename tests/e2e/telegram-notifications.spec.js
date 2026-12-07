const { test, expect } = require('@playwright/test');
const http = require('node:http');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { spawn, spawnSync } = require('node:child_process');

const ROOT = path.resolve(__dirname, '../..');

function createAudioFile(filePath, { title, artist, album, year, track }) {
  fs.mkdirSync(path.dirname(filePath), { recursive: true });
  // Build a spec-compliant minimal FLAC with STREAMINFO (48kHz / 24bit / 2ch / 2s)
  // and VORBIS_COMMENT metadata so no external ffmpeg binary is required.
  const streamInfo = Buffer.alloc(34);
  streamInfo.writeUInt16BE(4096, 0);
  streamInfo.writeUInt16BE(4096, 2);
  const sampleRate = 48000;
  const channelsMinus1 = 1; // 2 channels
  const bpsMinus1 = 23; // 24-bit
  const totalSamples = BigInt(sampleRate * 2);
  const packed =
    (BigInt(sampleRate) << 44n) |
    (BigInt(channelsMinus1) << 41n) |
    (BigInt(bpsMinus1) << 36n) |
    totalSamples;
  streamInfo.writeBigUInt64BE(packed, 10);

  const vendor = Buffer.from('032e2e', 'utf8');
  const tags = [
    `TITLE=${title}`,
    `ARTIST=${artist}`,
    `ALBUMARTIST=${artist}`,
    `ALBUM=${album}`,
    `DATE=${year}`,
    `TRACKNUMBER=${track}`,
  ].map((s) => Buffer.from(s, 'utf8'));

  const vcParts = [];
  const vendorLen = Buffer.alloc(4);
  vendorLen.writeUInt32LE(vendor.length, 0);
  vcParts.push(vendorLen, vendor);
  const countBuf = Buffer.alloc(4);
  countBuf.writeUInt32LE(tags.length, 0);
  vcParts.push(countBuf);
  for (const tag of tags) {
    const l = Buffer.alloc(4);
    l.writeUInt32LE(tag.length, 0);
    vcParts.push(l, tag);
  }
  const vorbisComment = Buffer.concat(vcParts);

  const blockHeader = (isLast, type, length) => {
    const h = Buffer.alloc(4);
    h[0] = (isLast ? 0x80 : 0x00) | (type & 0x7f);
    h[1] = (length >> 16) & 0xff;
    h[2] = (length >> 8) & 0xff;
    h[3] = length & 0xff;
    return h;
  };

  const flac = Buffer.concat([
    Buffer.from('fLaC', 'ascii'),
    blockHeader(false, 0, streamInfo.length),
    streamInfo,
    blockHeader(true, 4, vorbisComment.length),
    vorbisComment,
  ]);
  fs.writeFileSync(filePath, flac);
}

async function waitHealth(baseURL) {
  const deadline = Date.now() + 30_000;
  while (Date.now() < deadline) {
    try {
      const res = await fetch(`${baseURL}/api/v1/health`);
      if (res.ok) return;
    } catch (_) {}
    await new Promise((r) => setTimeout(r, 200));
  }
  throw new Error(`server did not become healthy at ${baseURL}`);
}

async function assertViewportLayout(page, label, expectColumns) {
  const geom = await page.evaluate(() => {
    const main = document.querySelector('#app-main').getBoundingClientRect();
    const mobile = innerWidth <= 900;
    const np = document.querySelector('#now-playing');
    const edge = mobile || !np || document.body.classList.contains('np-collapsed') || getComputedStyle(np).display === 'none'
      ? innerWidth
      : np.getBoundingClientRect().left;
    const firstBlock = document.querySelector('#app-main > header');
    let centeredDelta = 0;
    if (!mobile && firstBlock) {
      const r = firstBlock.getBoundingClientRect();
      centeredDelta = Math.abs((r.left - main.left) - (main.right - r.right));
    }
    const grid = document.querySelector('.notifications-grid');
    const cols = grid ? getComputedStyle(grid).gridTemplateColumns.split(' ').length : 0;
    const inputWidths = Array.from(document.querySelectorAll('.notifications-card .form-grid input:not([type="checkbox"])'))
      .map((el) => el.getBoundingClientRect().width);
    return {
      gap: Math.abs(main.right - edge),
      overflow: document.documentElement.scrollWidth - innerWidth,
      centeredDelta,
      cols,
      maxInputWidth: inputWidths.length ? Math.max(...inputWidths) : 0,
    };
  });
  expect(geom.gap, `${label} #app-main right edge`).toBeLessThanOrEqual(2);
  expect(geom.overflow, `${label} horizontal overflow`).toBeLessThanOrEqual(0);
  if (geom.centeredDelta > 0) {
    expect(geom.centeredDelta, `${label} .admin-wrap centering`).toBeLessThanOrEqual(4);
  }
  if (expectColumns) {
    expect(geom.cols, `${label} .notifications-grid columns`).toBe(expectColumns);
  }
  expect(geom.maxInputWidth, `${label} input width`).toBeLessThanOrEqual(480);
}

test.describe('Telegram ingest notifications E2E and wide-screen/mobile layout', () => {
  test.describe.configure({ mode: 'serial' });

  let tempRoot;
  let musicDir;
  let serverProc;
  let serverURL;
  let mockTgServer;
  let mockTgURL;
  let tgMessages = [];
  let tgFailMode = false;

  test.beforeAll(async () => {
    tempRoot = fs.mkdtempSync(path.join(os.tmpdir(), '032music-tg-e2e-'));
    const dataDir = path.join(tempRoot, 'data');
    musicDir = path.join(tempRoot, 'music');
    fs.mkdirSync(dataDir, { recursive: true });
    fs.mkdirSync(musicDir, { recursive: true });

    // Seed 1 initial track so the initial startup scan populates the library silently.
    createAudioFile(path.join(musicDir, 'SeedAlbum', '01.flac'), {
      title: 'Seed Track',
      artist: 'Seed Artist',
      album: 'Seed Album',
      year: '2024',
      track: '1',
    });

    // Start local mock Telegram Bot API server.
    mockTgServer = http.createServer((req, res) => {
      let body = '';
      req.on('data', (chunk) => { body += chunk; });
      req.on('end', () => {
        res.setHeader('Content-Type', 'application/json');
        if (tgFailMode) {
          res.statusCode = 403;
          res.end(JSON.stringify({ ok: false, error_code: 403, description: 'Forbidden: bot was blocked by the user' }));
          return;
        }
        let parsed = {};
        try { parsed = JSON.parse(body || '{}'); } catch (_) {}
        tgMessages.push({ path: req.url, body: parsed });
        res.statusCode = 200;
        res.end(JSON.stringify({ ok: true, result: { message_id: tgMessages.length } }));
      });
    });
    await new Promise((resolve) => mockTgServer.listen(0, '127.0.0.1', resolve));
    const tgAddr = mockTgServer.address();
    mockTgURL = `http://127.0.0.1:${tgAddr.port}`;

    // Reuse server binary from globalSetup if present, otherwise build once.
    let serverBin = '';
    const binStatePath = path.join(os.tmpdir(), '032music-e2e-bin.json');
    if (fs.existsSync(binStatePath)) {
      const binState = JSON.parse(fs.readFileSync(binStatePath, 'utf8'));
      const candidate = path.join(binState.binDir, process.platform === 'win32' ? 'server.exe' : 'server');
      if (fs.existsSync(candidate)) serverBin = candidate;
    }
    if (!serverBin) {
      serverBin = path.join(tempRoot, process.platform === 'win32' ? 'server.exe' : 'server');
      const build = spawnSync(process.env.GO || 'go', ['build', '-o', serverBin, './cmd/server'], { cwd: ROOT, encoding: 'utf8' });
      if (build.error || build.status !== 0) {
        throw new Error(`go build failed: ${build.stderr || build.error}`);
      }
    }

    // Pick a free port for our isolated server instance.
    const probe = http.createServer();
    await new Promise((resolve) => probe.listen(0, '127.0.0.1', resolve));
    const port = probe.address().port;
    await new Promise((resolve) => probe.close(resolve));
    serverURL = `http://127.0.0.1:${port}`;

    serverProc = spawn(serverBin, [], {
      cwd: ROOT,
      env: {
        ...process.env,
        MUSIC_SERVER_ADDRESS: `127.0.0.1:${port}`,
        MUSIC_SERVER_DATA_DIR: dataDir,
        MUSIC_SERVER_DATABASE_PATH: path.join(dataDir, 'music.db'),
        MUSIC_SERVER_MUSIC_DIR: musicDir,
        MUSIC_SERVER_LIBRARY_NAME: 'E2E Telegram Library',
        MUSIC_SERVER_ADMIN_USERNAME: 'admin',
        MUSIC_SERVER_ADMIN_PASSWORD: 'e2e-admin-password',
        MUSIC_SERVER_API_TOKEN: 'e2e-api-token-for-telegram-tests-123456',
        MUSIC_SERVER_MEDIA_TOKEN: 'e2e-media-token-for-telegram-tests-123456',
        MUSIC_SERVER_COOKIE_SECURE: 'false',
        MUSIC_SERVER_LOG_LEVEL: 'error',
        MUSIC_SERVER_DEV_MODE: 'false',
        MUSIC_SERVER_WORK_POSTER_BACKFILL: 'false',
        MUSIC_SERVER_WATCH_INTERVAL: '0',
        MUSIC_SERVER_CAST_SSDP: 'false',
      },
      stdio: 'ignore',
    });
    await waitHealth(serverURL);
  });

  test.afterAll(async () => {
    if (serverProc && !serverProc.killed) {
      serverProc.kill('SIGTERM');
      await new Promise((r) => setTimeout(r, 300));
    }
    if (mockTgServer) {
      await new Promise((resolve) => mockTgServer.close(resolve));
    }
    if (tempRoot) {
      fs.rmSync(tempRoot, { recursive: true, force: true });
    }
  });

  test('layout across 2560px/3840px/375px and full scan-to-Telegram delivery flow', async ({ page }) => {
    test.setTimeout(90_000);
    // Login & complete/skip first-run setup + initial scan so library is populated.
    await page.goto(`${serverURL}/admin/login`);
    await page.getByLabel('用户名').fill('admin');
    await page.getByLabel('密码').fill('e2e-admin-password');
    await page.getByRole('button', { name: /登录/ }).click();
    await page.waitForURL(/\/admin(\/setup)?$/);
    if (new URL(page.url()).pathname === '/admin/setup') {
      const csrf = await page.locator('meta[name="csrf-token"]').getAttribute('content');
      await page.request.post(`${serverURL}/admin/setup/skip`, { headers: { 'X-CSRF-Token': csrf || '' } });
      await page.goto(`${serverURL}/admin`);
    }
    const dashCsrf = await page.locator('input[name="csrfToken"]').first().inputValue();
    await page.request.post(`${serverURL}/admin/scan`, { form: { csrfToken: dashCsrf, type: 'incremental' } });
    await expect.poll(async () => {
      await page.goto(`${serverURL}/admin`);
      return (await page.locator('#tracks-count').textContent()) || '0';
    }, { timeout: 15_000 }).not.toBe('0');

    // 1. Check unconfigured zero-state layout at 2560px, 3840px, and 375px.
    for (const [label, vp, cols] of [
      ['zero-2560', { width: 2560, height: 1440 }, 3],
      ['zero-3840', { width: 3840, height: 2160 }, 3],
      ['zero-375', { width: 375, height: 760 }, 1],
    ]) {
      await page.setViewportSize(vp);
      await page.goto(`${serverURL}/admin/settings/notifications`);
      await expect(page.getByText('尚未配置 Telegram Bot')).toBeVisible();
      await assertViewportLayout(page, label, cols);
    }

    // 2. Configure Bot settings (pointing at mockTgURL, threshold=2) & send test message.
    await page.setViewportSize({ width: 1280, height: 800 });
    await page.goto(`${serverURL}/admin/settings/notifications`);
    await page.locator('input[name="enabled"]').check();
    await page.locator('input[name="bot_token"]').fill('123456:E2E-SECRET-TOKEN');
    await page.locator('input[name="api_base_url"]').fill(mockTgURL);
    await page.locator('input[name="chat_id"]').fill('-100999111');
    await page.locator('input[name="message_thread_id"]').fill('7');
    await page.locator('input[name="batch_collapse_threshold"]').fill('2');
    await page.getByRole('button', { name: '保存通知设置' }).click();
    await expect(page.locator('.toast')).toContainText('已保存');

    // Verify configured healthy state layout at 1280px (2-col with status card beside credentials), 2560px, 3840px, and 375px.
    await page.setViewportSize({ width: 1280, height: 800 });
    await page.goto(`${serverURL}/admin/settings/notifications`);
    await assertViewportLayout(page, 'healthy-1280', 2);
    const desktopPlacement = await page.evaluate(() => {
      const cards = Array.from(document.querySelectorAll('.notifications-grid > .notifications-card')).map((el) => el.getBoundingClientRect());
      return { credRight: cards[0].right, statusLeft: cards[2].left, statusRight: cards[2].right, credLeft: cards[0].left };
    });
    expect(desktopPlacement.statusLeft, '1280px status card must sit beside credentials in right column').toBeGreaterThanOrEqual(desktopPlacement.credRight - 2);

    for (const [label, vp, cols] of [
      ['healthy-2560', { width: 2560, height: 1440 }, 3],
      ['healthy-3840', { width: 3840, height: 2160 }, 3],
      ['healthy-375', { width: 375, height: 760 }, 1],
    ]) {
      await page.setViewportSize(vp);
      await page.goto(`${serverURL}/admin/settings/notifications`);
      await expect(page.getByText('投递通道正常，无未处理错误。')).toBeVisible();
      await assertViewportLayout(page, label, cols);
    }

    // Click "发送测试消息" and verify mock Telegram server received it.
    await page.setViewportSize({ width: 1280, height: 800 });
    await page.locator('[data-telegram-test-btn]').first().click();
    await expect(page.locator('[data-telegram-test-status]')).toContainText('测试消息已发送');
    expect(tgMessages.length).toBe(1);
    expect(tgMessages[0].path).toBe('/bot123456:E2E-SECRET-TOKEN/sendMessage');
    expect(tgMessages[0].body.chat_id).toBe('-100999111');
    expect(tgMessages[0].body.message_thread_id).toBe(7);

    const triggerScan = async () => {
      const csrf = await page.locator('meta[name="csrf-token"]').getAttribute('content');
      const res = await page.request.post(`${serverURL}/admin/scan`, { form: { csrfToken: csrf || '', type: 'incremental' } });
      expect(res.ok()).toBe(true);
    };

    // 3. Drop 1 brand-new album (2 tracks) -> verify single pure-text album notification.
    createAudioFile(path.join(musicDir, 'Kessoku', '01.flac'), { title: 'Song 1', artist: '結束バンド', album: '結束バンド', year: '2022', track: '1' });
    createAudioFile(path.join(musicDir, 'Kessoku', '02.flac'), { title: 'Song 2', artist: '結束バンド', album: '結束バンド', year: '2022', track: '2' });
    await triggerScan();
    await expect.poll(() => tgMessages.length, { timeout: 15_000 }).toBe(2);
    expect(tgMessages[1].body.text).toContain('新专辑入库');
    expect(tgMessages[1].body.text).toContain('专辑：結束バンド');
    expect(tgMessages[1].body.text).toContain('歌手：結束バンド');
    expect(tgMessages[1].body.text).toContain('曲目：2 首');
    expect(tgMessages[1].body.text).not.toContain('http://');

    // 4. Append 1 new track to existing album -> verify "专辑新增曲目".
    createAudioFile(path.join(musicDir, 'Kessoku', '03.flac'), { title: 'Song 3', artist: '結束バンド', album: '結束バンド', year: '2022', track: '3' });
    await triggerScan();
    await expect.poll(() => tgMessages.length, { timeout: 15_000 }).toBe(3);
    expect(tgMessages[2].body.text).toContain('专辑新增曲目');
    expect(tgMessages[2].body.text).toContain('新增 1 首 / 共 3 首');

    // 5. Drop 3 brand-new albums (> threshold=2) -> verify 1 collapsed summary message.
    for (let i = 1; i <= 3; i++) {
      createAudioFile(path.join(musicDir, `Batch${i}`, '01.flac'), {
        title: `Batch Track ${i}`,
        artist: `Batch Artist ${i}`,
        album: `Batch Album ${i}`,
        year: '2025',
        track: '1',
      });
    }
    await triggerScan();
    await expect.poll(() => tgMessages.length, { timeout: 15_000 }).toBe(4);
    expect(tgMessages[3].body.text).toContain('新音乐入库汇总（共 3 张专辑，新增 3 首曲目）');

    // 6. Permanent 403 error -> verify failed queue UI across 2560px/3840px/375px and clear action.
    tgFailMode = true;
    createAudioFile(path.join(musicDir, 'FailAlbum', '01.flac'), {
      title: 'Fail Track',
      artist: 'Fail Artist',
      album: 'Fail Album',
      year: '2026',
      track: '1',
    });
    await triggerScan();
    await expect.poll(async () => {
      const stRes = await page.request.get(`${serverURL}/admin/settings/notifications/status.json`);
      const data = await stRes.json();
      return data.stats.failed;
    }, { timeout: 15_000 }).toBe(1);

    for (const [label, vp, cols] of [
      ['failed-2560', { width: 2560, height: 1440 }, 3],
      ['failed-3840', { width: 3840, height: 2160 }, 3],
      ['failed-375', { width: 375, height: 760 }, 1],
    ]) {
      await page.setViewportSize(vp);
      await page.goto(`${serverURL}/admin/settings/notifications`);
      await expect(page.getByText('失败投递队列（1）')).toBeVisible();
      await assertViewportLayout(page, label, cols);
    }

    await page.getByRole('button', { name: '清空失败记录' }).click();
    await expect(page.locator('.toast')).toContainText('已清空 1 条失败通知记录');
    await expect(page.getByText('失败投递队列')).toHaveCount(0);
  });
});
