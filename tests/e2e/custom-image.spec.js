// 4.5.7 自定义专辑封面与歌手图片 e2e：
//   · 专辑编辑抽屉上传 PNG → 页面封面地址变化 → 恢复默认；
//   · 歌手编辑抽屉上传 PNG → 头像地址带版本号 → 恢复默认；
//   · M1 回归：主编辑表单（保存覆盖信息）必须继续走 PJAX，不做整页重载。
// 使用共享实例（45439）；所有用例 try/finally 保证结束时恢复默认，失败也不污染其他 spec。
const { test, expect } = require('@playwright/test');

// 8×8 PNG（与后端单测同源的极小样本），通过 buffer 注入，无需落地 fixture 文件。
const PNG_BASE64 = 'iVBORw0KGgoAAAANSUhEUgAAAAgAAAAICAIAAABLbSncAAAAHElEQVR4nGJhYDghx8CAiVhABDYwOCUAAQAA//+SmQKNqlOHfgAAAABJRU5ErkJggg==';
const PNG_FILE = { name: 'custom-cover.png', mimeType: 'image/png', buffer: Buffer.from(PNG_BASE64, 'base64') };

async function login(page) {
  await page.goto('/admin/login');
  await page.getByLabel('用户名').fill('admin');
  await page.getByLabel('密码').fill('e2e-admin-password');
  await page.getByRole('button', { name: /登录/ }).click();
  await expect(page).toHaveURL(/\/admin$/);
}

// restoreAlbumCover 在自定义封面存在时通过 UI 恢复默认；没有自定义封面时无操作。
async function restoreAlbumCover(page, albumUrl) {
  await page.goto(albumUrl);
  const hasCustom = await page.locator('img.hero-cover').count();
  if (!hasCustom) return;
  await page.locator('a[data-drawer-open="edit"]').first().click();
  const drawer = page.locator('#edit[data-drawer]');
  await expect(drawer).toHaveClass(/is-open/);
  const reset = drawer.getByRole('button', { name: '恢复默认封面' });
  if (!(await reset.count())) return;
  await reset.click();
  await expect(page.locator('.toast')).toContainText('已恢复默认封面');
}

// restoreArtistImage 在自定义歌手图片（含继承）存在时通过 UI 恢复默认。
async function restoreArtistImage(page, artistUrl) {
  await page.goto(artistUrl);
  await page.locator('a[data-drawer-open="artist-edit"]').first().click();
  const drawer = page.locator('#artist-edit[data-drawer]');
  await expect(drawer).toHaveClass(/is-open/);
  const reset = drawer.getByRole('button', { name: '恢复默认图片' });
  if (!(await reset.count())) return;
  await reset.click();
  await expect(page.locator('.toast')).toContainText('已恢复默认歌手图片');
}

test.beforeEach(async ({ page }) => { await login(page); });

test('album drawer uploads a custom cover and restores the default', async ({ page }, testInfo) => {
  // 桌面端专属用例（编辑抽屉只在 PC 布局验证）。
  test.skip(testInfo.project.name !== 'desktop-chromium');

  await page.goto('/admin/albums');
  await page.locator('a[href^="/admin/albums/"]').first().click();
  await expect(page).toHaveURL(/\/admin\/albums\/\d+/);
  const albumUrl = page.url();

  // fixture 专辑没有内嵌封面：上传前是占位符。
  await expect(page.locator('.hero-cover.cover-placeholder')).toBeVisible();

  try {
    await page.locator('a[data-drawer-open="edit"]').first().click();
    const drawer = page.locator('#edit[data-drawer]');
    // 抽屉 section 的子节点全是 position:fixed，本身高度为 0：用 is-open 类断言开态
    await expect(drawer).toHaveClass(/is-open/);

    // 带文件输入的上传表单走原生提交（data-no-pjax），提交后回到专辑页并显示提示。
    await drawer.locator('input[type="file"][name="image"]').setInputFiles(PNG_FILE);
    await drawer.getByRole('button', { name: '上传封面' }).click();
    await expect(page.locator('.toast')).toContainText('封面已更新');
    await expect(page).toHaveURL(/\/admin\/albums\/\d+$/);

    const cover = page.locator('img.hero-cover');
    await expect(cover).toBeVisible();
    const customSrc = await cover.getAttribute('src');
    expect(customSrc).toContain('/api/v1/artwork/');
    // 上传的封面真正可取。
    const response = await page.request.get(customSrc);
    expect(response.ok()).toBeTruthy();
  } finally {
    await restoreAlbumCover(page, albumUrl);
  }
  await expect(page.locator('.toast')).toContainText('已恢复默认封面');
  await expect(page.locator('.hero-cover.cover-placeholder')).toBeVisible();
});

test('artist drawer uploads a custom image and restores the default', async ({ page }, testInfo) => {
  test.skip(testInfo.project.name !== 'desktop-chromium');

  await page.goto('/admin/artists/album');
  await page.locator('.artist-row a[href^="/admin/artists/"]').first().click();
  await expect(page).toHaveURL(/\/admin\/artists\/\d+$/);
  const artistUrl = page.url();

  // fixture 歌手没有自动图片：上传前是占位符。
  await expect(page.locator('.artist-portrait').first()).not.toHaveJSProperty('tagName', 'IMG');

  try {
    await page.locator('a[data-drawer-open="artist-edit"]').first().click();
    const drawer = page.locator('#artist-edit[data-drawer]');
    await expect(drawer).toHaveClass(/is-open/);

    await drawer.locator('input[type="file"][name="image"]').setInputFiles(PNG_FILE);
    await drawer.getByRole('button', { name: '上传图片' }).click();
    await expect(page.locator('.toast')).toContainText('歌手图片已更新');
    await expect(page).toHaveURL(/\/admin\/artists\/\d+\?view=profile$/);

    const portrait = page.locator('img.artist-portrait');
    await expect(portrait).toBeVisible();
    const src = await portrait.getAttribute('src');
    expect(src).toContain('/image?v=');
    const response = await page.request.get(src);
    expect(response.ok()).toBeTruthy();
  } finally {
    await restoreArtistImage(page, artistUrl);
  }
  await expect(page.locator('.toast')).toContainText('已恢复默认歌手图片');
  await expect(page.locator('img.artist-portrait')).toHaveCount(0);
});

test('saving album metadata stays on PJAX without a full page reload (M1)', async ({ page }, testInfo) => {
  test.skip(testInfo.project.name !== 'desktop-chromium');

  await page.goto('/admin/albums');
  await page.locator('a[href^="/admin/albums/"]').first().click();
  await expect(page).toHaveURL(/\/admin\/albums\/\d+/);

  // 整页重载会清空 window 上的标记；PJAX 提交则保留。
  await page.evaluate(() => { window.__m1Marker = 'still-here'; });
  await page.locator('a[data-drawer-open="edit"]').first().click();
  const drawer = page.locator('#edit[data-drawer]');
  await expect(drawer).toHaveClass(/is-open/);
  // 不修改任何字段直接保存：对共享实例是数据 no-op。
  await drawer.getByRole('button', { name: '保存覆盖信息' }).click();
  await expect(page.locator('.toast')).toContainText('专辑信息已保存');
  expect(await page.evaluate(() => window.__m1Marker)).toBe('still-here');
});

test('artist candidate preview and approval use the dedicated form', async ({ page }, testInfo) => {
  test.skip(testInfo.project.name !== 'desktop-chromium');

  await page.goto('/admin/artists/album');
  await page.locator('.artist-row a[href^="/admin/artists/"]').first().click();
  await expect(page).toHaveURL(/\/admin\/artists\/\d+$/);
  const artistPath = new URL(page.url()).pathname;
  const candidatePath = '/admin/matches/images/candidates/42';
  await page.route('**' + artistPath + '/image/web-search', route => route.fulfill({
    json: { found: true, candidate: { ID: 42, Confidence: 'medium', Width: 300, Height: 300 } }
  }));
  await page.route('**' + candidatePath + '/preview', route => route.fulfill({
    contentType: 'image/png',
    body: PNG_FILE.buffer
  }));
  await page.route('**' + candidatePath + '/approve', route => route.fulfill({
    status: 303,
    headers: { location: artistPath + '?view=profile' }
  }));

  await page.locator('a[data-drawer-open="artist-edit"]').first().click();
  await page.getByRole('button', { name: '联网搜索候选头像' }).click();
  const preview = page.getByRole('img', { name: '候选头像', exact: true });
  await expect(preview).toHaveJSProperty('naturalWidth', 8);
  await expect(preview).toHaveAttribute('src', candidatePath + '/preview');

  const approve = page.getByRole('button', { name: '采纳为头像' });
  expect(await approve.evaluate(button => button.form.id)).toBe('artist-image-approve-form');
  const requestPromise = page.waitForRequest(request => new URL(request.url()).pathname === candidatePath + '/approve');
  await approve.click();
  const request = await requestPromise;
  expect(request.method()).toBe('POST');
  const body = new URLSearchParams(request.postData());
  expect(body.get('csrfToken')).toBeTruthy();
  expect(body.get('returnTo')).toBe(artistPath + '?view=profile');
  await expect(page).toHaveURL(artistPath + '?view=profile');
});

test('artist multi-candidate web search grid, adopt, diagnostics, and 2K/4K wide-screen layout', async ({ page }, testInfo) => {
  test.skip(testInfo.project.name !== 'desktop-chromium');

  await page.goto('/admin/artists/album');
  await page.locator('.artist-row a[href^="/admin/artists/"]').first().click();
  await expect(page).toHaveURL(/\/admin\/artists\/\d+$/);
  const artistPath = new URL(page.url()).pathname;

  const c1Preview = artistPath + '/image/web-search/candidates/tok-1/preview';
  const c1Adopt = artistPath + '/image/web-search/candidates/tok-1/adopt';
  const c2Preview = artistPath + '/image/web-search/candidates/tok-2/preview';
  const c2Adopt = artistPath + '/image/web-search/candidates/tok-2/adopt';

  let mode = 'empty';
  await page.route('**' + artistPath + '/image/web-search', route => {
    if (mode === 'empty') {
      return route.fulfill({
        json: {
          found: false,
          candidates: [],
          diagnostic: { stage: 'vlm_rejected', message: '视觉质检未通过：专辑文字封面' }
        }
      });
    }
    return route.fulfill({
      json: {
        found: true,
        candidates: [
          {
            token: 'tok-1',
            previewUrl: c1Preview,
            adoptUrl: c1Adopt,
            source: 'deezer',
            sourceHost: 'deezer.com',
            confidence: 'high',
            width: 500,
            height: 500,
            reason: 'Deezer 艺人资料头像'
          },
          {
            token: 'tok-2',
            previewUrl: c2Preview,
            adoptUrl: c2Adopt,
            source: 'ai_web',
            sourceHost: 'nijisanji.jp',
            confidence: 'high',
            width: 280,
            height: 1000,
            reason: '官方 VTuber 全身立绘'
          }
        ],
        diagnostic: { stage: 'ok', message: '' }
      }
    });
  });
  await page.route('**' + c1Preview, route => route.fulfill({ contentType: 'image/png', body: PNG_FILE.buffer }));
  await page.route('**' + c2Preview, route => route.fulfill({ contentType: 'image/png', body: PNG_FILE.buffer }));
  await page.route('**' + c2Adopt, route => route.fulfill({
    status: 303,
    headers: { location: artistPath + '?view=profile' }
  }));

  await page.locator('a[data-drawer-open="artist-edit"]').first().click();

  // 1. Empty state displays structured Chinese stage diagnostic.
  await page.getByRole('button', { name: '联网搜索候选头像' }).click();
  const diag = page.locator('.artist-image-web-diag');
  await expect(diag).toBeVisible();
  await expect(diag).toContainText('视觉质检未通过：专辑文字封面');

  // 2. Multi-candidate grid renders 2 cards in 2 columns on desktop and wide-screen viewports.
  mode = 'multi';
  await page.getByRole('button', { name: '联网搜索候选头像' }).click();
  const cards = page.locator('.artist-image-web-card');
  await expect(cards).toHaveCount(2);
  await expect(cards.nth(1)).toContainText('nijisanji.jp');
  await expect(cards.nth(1)).toContainText('280×1000');

  for (const vp of [{ width: 2560, height: 1440 }, { width: 3840, height: 2160 }]) {
    await page.setViewportSize(vp);
    const metrics = await page.evaluate(() => {
      const main = document.getElementById('app-main');
      const mainRect = main ? main.getBoundingClientRect() : null;
      const np = document.getElementById('now-playing');
      const npVisible = np && getComputedStyle(np).display !== 'none' && np.getBoundingClientRect().width > 0;
      const expectedRight = npVisible ? np.getBoundingClientRect().left : window.innerWidth;
      const grid = document.querySelector('.artist-image-web-grid');
      const cols = grid ? getComputedStyle(grid).gridTemplateColumns.trim().split(/\s+/).length : 0;
      return {
        overflowX: document.documentElement.scrollWidth - window.innerWidth,
        rightGap: mainRect ? Math.abs(expectedRight - mainRect.right) : -1,
        cols
      };
    });
    expect(metrics.overflowX).toBeLessThanOrEqual(0);
    expect(metrics.rightGap).toBeLessThanOrEqual(2);
    expect(metrics.cols).toBe(2);
  }

  // 3. Clicking the 2nd card's adopt button submits to c2Adopt via PJAX formaction
  // even when the shared form carries a completely different action URL.
  await page.evaluate(() => {
    const f = document.getElementById('artist-image-approve-form');
    if (f) f.setAttribute('action', '/admin/decoy-action-must-not-be-used');
  });
  const adoptReqPromise = page.waitForRequest(req => new URL(req.url()).pathname === c2Adopt);
  await cards.nth(1).getByRole('button', { name: '采纳为头像' }).click();
  const adoptReq = await adoptReqPromise;
  expect(adoptReq.method()).toBe('POST');
  const postParams = new URLSearchParams(adoptReq.postData());
  expect(postParams.get('csrfToken')).toBeTruthy();
  expect(postParams.get('returnTo')).toBe(artistPath + '?view=profile');
  await expect(page).toHaveURL(artistPath + '?view=profile');
});

test('artist multi-candidate drawer grid stacks single column on 375px mobile without overflow', async ({ page }, testInfo) => {
  test.skip(testInfo.project.name !== 'mobile-375');

  await page.goto('/admin/artists/album');
  await page.locator('.artist-row a[href^="/admin/artists/"]').first().click();
  await expect(page).toHaveURL(/\/admin\/artists\/\d+$/);
  const artistPath = new URL(page.url()).pathname;
  const c1Preview = artistPath + '/image/web-search/candidates/mob-1/preview';
  const c2Preview = artistPath + '/image/web-search/candidates/mob-2/preview';

  await page.route('**' + artistPath + '/image/web-search', route => route.fulfill({
    json: {
      found: true,
      candidates: [
        { token: 'mob-1', previewUrl: c1Preview, adoptUrl: artistPath + '/image/web-search/candidates/mob-1/adopt', source: 'deezer', sourceHost: 'deezer.com', confidence: 'high', width: 500, height: 500, reason: 'Deezer 头像' },
        { token: 'mob-2', previewUrl: c2Preview, adoptUrl: artistPath + '/image/web-search/candidates/mob-2/adopt', source: 'ai_web', sourceHost: 'nijisanji.jp', confidence: 'medium', width: 300, height: 900, reason: 'VTuber 官方立绘' }
      ],
      diagnostic: { stage: 'ok', message: '' }
    }
  }));
  await page.route('**' + c1Preview, route => route.fulfill({ contentType: 'image/png', body: PNG_FILE.buffer }));
  await page.route('**' + c2Preview, route => route.fulfill({ contentType: 'image/png', body: PNG_FILE.buffer }));

  await page.locator('a[data-drawer-open="artist-edit"]').first().click();
  await page.getByRole('button', { name: '联网搜索候选头像' }).click();
  await expect(page.locator('.artist-image-web-card')).toHaveCount(2);

  const mobileMetrics = await page.evaluate(() => {
    const grid = document.querySelector('.artist-image-web-grid');
    const drawer = document.querySelector('.drawer-panel');
    return {
      docOverflow: document.documentElement.scrollWidth - window.innerWidth,
      drawerOverflow: drawer ? drawer.scrollWidth - drawer.clientWidth : 0,
      cols: grid ? getComputedStyle(grid).gridTemplateColumns.trim().split(/\s+/).length : 0
    };
  });
  expect(mobileMetrics.cols).toBe(1);
  expect(mobileMetrics.docOverflow).toBeLessThanOrEqual(0);
  expect(mobileMetrics.drawerOverflow).toBeLessThanOrEqual(1);
});
