const { test, expect } = require('@playwright/test');

const BASE_URL = process.env.DAILY_DISCOVERY_E2E_URL || 'http://127.0.0.1:45449';
const DAILY_FAKE_URL = process.env.DAILY_FAKE_URL || 'http://127.0.0.1:45448';
const ACQ_FAKE_URL = process.env.DAILY_ACQ_FAKE_URL || 'http://127.0.0.1:45447';

test.use({ baseURL: BASE_URL });

const SECRET_FEED_UUID = '11111111-2222-3333-4444-555555555555';
const FAKE_FEED_URL = `${DAILY_FAKE_URL}/users/feeds/${SECRET_FEED_UUID}/`;

async function login(page) {
  await page.goto('/admin/login');
  await page.getByLabel('用户名', { exact: true }).fill('admin');
  await page.getByLabel('密码', { exact: true }).fill('e2e-admin-password');
  await page.getByRole('button', { name: /登录/ }).click();
  await page.waitForURL(/\/admin(\/setup)?$/);
}

async function resetAcquisitionFake(request, scenario = 'normal', reset = true) {
  await request.post(`${ACQ_FAKE_URL}/control`, { data: { scenario, reset } });
}

test('未重建 RG 直达每日发掘、零默认值设置、三通道简报、待查、列数滑块与无 RG 下载至 DOWNLOADED', async ({ page, request }) => {
  test.setTimeout(60000);
  await resetAcquisitionFake(request, 'normal', true);
  await login(page);

  // Configure acquisition settings (Jackett + qB fake) first so Jackett search works.
  await page.goto('/admin/settings/acquisition');
  const enabledBox = page.locator('input[name="enabled"]');
  if (!(await enabledBox.isChecked())) await enabledBox.check();
  await page.locator('input[name="jackett_url"]').fill(ACQ_FAKE_URL);
  await page.locator('input[name="jackett_indexer"]').fill('jpopsuki');
  await page.locator('input[name="jackett_api_key"]').fill('e2e-key');
  await page.locator('input[name="qb_url"]').fill(ACQ_FAKE_URL);
  await page.locator('input[name="qb_username"]').fill('e2e');
  await page.locator('input[name="qb_password"]').fill('e2e-password');
  await page.locator('input[name="qb_category"]').fill('music');
  await page.getByRole('button', { name: '保存获取设置' }).click();
  await expect(page.locator('.toast')).toContainText('获取设置已保存');

  // Navigate to /admin/discover while RG identity is NOT ready: Daily Discovery opens directly!
  await page.goto('/admin/discover');
  await expect(page.locator('.discovery-main h1')).toHaveText('发现新音乐');
  await expect(page.locator('[data-daily-panel]')).toBeVisible();

  // Switching to 曲库补漏 still shows the isolated RG identity gate cleanly.
  await page.locator('[data-mode="gapfill"]').click();
  await expect(page.locator('[data-gapfill-blocked]')).toContainText('身份重建状态');
  await page.locator('[data-mode="daily"]').click();
  await expect(page.locator('[data-daily-panel]')).toBeVisible();

  // Open settings drawer and check zero defaults on first viewport (or save fresh).
  await page.getByRole('button', { name: '发掘设置', exact: true }).click();
  const drawer = page.locator('[data-daily-settings-drawer]');
  await expect(drawer).toBeVisible();
  if (test.info().project.name === 'desktop-chromium') {
    await expect(drawer.locator('input[name="lbUsername"]')).toHaveValue('');
    await expect(drawer.locator('input[name="musicbutlerFeedUrl"]')).toHaveValue('');
    await expect(drawer.locator('input[name="enabled"]')).not.toBeChecked();
  }

  // Fill user settings pointing to fake ListenBrainz & MusicButler; save & verify write-only masking.
  await drawer.locator('input[name="lbUsername"]').fill('e2euser');
  await drawer.locator('input[name="lbServerUrl"]').fill(DAILY_FAKE_URL);
  await drawer.locator('input[name="musicbutlerFeedUrl"]').fill(FAKE_FEED_URL);
  await drawer.locator('input[name="dailyQuota"]').fill('3');
  await drawer.getByRole('button', { name: '保存发掘设置', exact: true }).click();
  await expect(drawer.locator('[data-daily-settings-msg]')).toContainText('已保存');
  await expect(drawer.locator('input[name="musicbutlerFeedUrl"]')).toHaveValue('');
  expect(await page.content()).not.toContain(SECRET_FEED_UUID);

  // Add an external artist alias group.
  await drawer.locator('input[name="aliasInput"]').fill('米津玄師 / Kenshi Yonezu');
  await drawer.getByRole('button', { name: '添加等价组', exact: true }).click();
  await expect(drawer.locator('[data-daily-alias-list]')).toContainText('米津玄師');
  await drawer.getByRole('button', { name: '关闭', exact: true }).click();
  await expect(drawer).toBeHidden();

  // Trigger manual refresh on desktop (subsequent viewports reuse persisted briefing).
  await page.locator('[data-daily-panel] > .daily-status [data-daily-action="refresh"]').click();
  if (test.info().project.name === 'desktop-chromium') {
    await expect(page.locator('[data-daily-briefing]')).toContainText('E2E 新星单曲', { timeout: 30000 });
    await expect(page.locator('[data-daily-briefing]')).toContainText('常听歌手');
  }
  await expect(page.locator('[data-daily-briefing]')).toContainText('E2E Backlog Missed', { timeout: 30000 });
  await expect(page.locator('[data-daily-briefing]')).toContainText('E2E Explore Debut');

  // Desktop per-row column slider persistence.
  if (test.info().project.name === 'desktop-chromium') {
    const slider = page.locator('[data-discover-grid-cols]');
    await expect(slider).toBeVisible();
    await slider.fill('4');
    await slider.dispatchEvent('input');
    await expect(page.locator('[data-discover-grid-output]')).toHaveText('4');
    await page.reload();
    await expect(page.locator('[data-discover-grid-cols]')).toHaveValue('4');
  }

  // Watchlist: auto-captured future 2027/upcoming album + manual add & delete.
  await page.locator('[data-daily-view="watchlist"]').click();
  await expect(page.locator('[data-daily-watch-list]')).toContainText('E2E Future Album');
  await page.locator('[data-daily-watch-form] input[name="artist"]').fill('Eve');
  await page.locator('[data-daily-watch-form] input[name="title"]').fill('E2E Manual Watch');
  await page.locator('[data-daily-watch-form] input[name="releaseDate"]').fill('2027-06-01');
  await page.getByRole('button', { name: '加入待查清单' }).click();
  await expect(page.locator('[data-daily-watch-list]')).toContainText('E2E Manual Watch');
  const manualRow = page.locator('.daily-watch-row', { hasText: 'E2E Manual Watch' });
  await manualRow.getByRole('button', { name: '移除' }).click();
  await expect(page.locator('[data-daily-watch-list]')).not.toContainText('E2E Manual Watch');

  // Item status transition: mark Backlog item listened -> appears in 已处理 -> restore back to briefing.
  await page.locator('[data-daily-view="briefing"]').click();
  const backlogCard = page.locator('.daily-card', { hasText: 'E2E Backlog Missed' });
  await backlogCard.getByRole('button', { name: '已听', exact: true }).click();
  await expect(backlogCard).toHaveCount(0);
  await page.locator('[data-daily-view="handled"]').click();
  const handledCard = page.locator('.daily-card', { hasText: 'E2E Backlog Missed' });
  await expect(handledCard).toBeVisible();
  await handledCard.getByRole('button', { name: '恢复至简报' }).click();
  await expect(handledCard).toHaveCount(0);
  await page.locator('[data-daily-view="briefing"]').click();
  await expect(page.locator('.daily-card', { hasText: 'E2E Backlog Missed' })).toBeVisible();

  // Non-RG Jackett acquisition -> qB complete -> DOWNLOADED terminal state (run once on desktop to keep state clean).
  if (test.info().project.name === 'desktop-chromium') {
    const newCard = page.locator('.daily-card', { hasText: 'E2E 新星单曲' });
    await newCard.getByRole('button', { name: '搜种下载', exact: true }).click();
    const dlg = page.locator('dialog');
    await expect(dlg).toBeVisible();
    await expect(dlg).toContainText('无需 MusicBrainz 发行组绑定');
    await dlg.getByRole('button', { name: '搜索', exact: true }).click();
    await expect(dlg.getByRole('radio')).toHaveCount(2);
    await dlg.getByRole('radio').first().check();
    // Flip fake qB to complete right before confirm so the initial submission transitions directly to DOWNLOADED.
    await resetAcquisitionFake(request, 'complete', false);
    await dlg.getByRole('button', { name: '确认种子并获取' }).click();
    await expect(dlg).toBeHidden();
    await expect(page.locator('[data-discovery-live]')).toContainText('已交给 qBittorrent');

    await page.goto('/admin/discover?mode=acquiring');
    await expect(page.locator('[data-discovery-grid]')).toContainText('E2E 新星单曲', { timeout: 10000 });
    await expect(page.locator('[data-discovery-grid]')).toContainText('已下载', { timeout: 10000 });
    await expect(page.locator('[data-discovery-grid]')).toContainText('每日发掘');
  }

  // Zero horizontal page overflow and zero vertical overflow on mode tabs across all viewports.
  expect(await page.locator('body').evaluate(el => el.scrollWidth <= el.clientWidth)).toBe(true);
  const modeTabsOverflow = await page.locator('.discovery-mode-tabs').evaluate(el => ({
    scrollHeight: el.scrollHeight,
    clientHeight: el.clientHeight,
    overflowY: getComputedStyle(el).overflowY,
  }));
  expect(modeTabsOverflow.scrollHeight).toBeLessThanOrEqual(modeTabsOverflow.clientHeight);
  expect(modeTabsOverflow.overflowY).toBe('hidden');
});
