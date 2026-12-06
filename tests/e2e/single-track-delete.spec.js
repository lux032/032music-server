const { test, expect } = require('@playwright/test');

async function login(page) {
  await page.goto('/admin/login');
  await page.getByLabel('用户名').fill('admin');
  await page.getByLabel('密码').fill('e2e-admin-password');
  await page.getByRole('button', { name: /登录/ }).click();
  await page.waitForURL(/\/admin(\/setup)?$/);
  if (new URL(page.url()).pathname === '/admin/setup') {
    const csrf = await page.locator('meta[name="csrf-token"]').getAttribute('content');
    await page.request.post('/admin/setup/skip', { headers: { 'X-CSRF-Token': csrf || '' } });
    await page.goto('/admin');
  }
  await expect(page).toHaveURL(/\/admin$/);
  const count = (await page.locator('#tracks-count').textContent()) || '0';
  if (count === '0') {
    const csrf = await page.locator('input[name="csrfToken"]').first().inputValue();
    await page.request.post('/admin/scan', { form: { csrfToken: csrf, type: 'incremental' } });
  }
  await expect.poll(async () => {
    await page.goto('/admin');
    return (await page.locator('#tracks-count').textContent()) || '0';
  }, { timeout: 15000 }).not.toBe('0');
}

async function assertViewportLayout(page, label) {
  const geom = await page.evaluate(() => {
    const main = document.querySelector('#app-main').getBoundingClientRect();
    const mobile = innerWidth <= 900;
    const np = document.querySelector('#now-playing');
    const edge = mobile || !np || document.body.classList.contains('np-collapsed') || getComputedStyle(np).display === 'none'
      ? innerWidth
      : np.getBoundingClientRect().left;
    const isAdminWrap = document.querySelector('#app-main').classList.contains('admin-wrap');
    let centeredDelta = 0;
    if (isAdminWrap && !mobile) {
      const firstSection = document.querySelector('#app-main > section, #app-main > header');
      if (firstSection) {
        const r = firstSection.getBoundingClientRect();
        const leftSpace = r.left - main.left;
        const rightSpace = main.right - r.right;
        centeredDelta = Math.abs(leftSpace - rightSpace);
      }
    }
    return {
      gap: Math.abs(main.right - edge),
      overflow: document.documentElement.scrollWidth - innerWidth,
      centeredDelta,
    };
  });
  expect(geom.gap, `${label} #app-main right gap`).toBeLessThanOrEqual(2);
  expect(geom.overflow, `${label} horizontal overflow`).toBeLessThanOrEqual(0);
  if (geom.centeredDelta > 0) {
    expect(geom.centeredDelta, `${label} .admin-wrap centering`).toBeLessThanOrEqual(4);
  }
}

test('single-track library delete, rules management, restore, and multi-viewport layout', async ({ page }) => {
  await login(page);

  // 1. Verify rules page zero-state on wide-screen (2560px) and mobile (375px).
  for (const vp of [
    { name: '2560px', width: 2560, height: 1440 },
    { name: '3840px', width: 3840, height: 2160 },
    { name: '375px', width: 375, height: 760 },
  ]) {
    await page.setViewportSize({ width: vp.width, height: vp.height });
    await page.goto('/admin/library/rules');
    await expect(page.getByText('没有单曲屏蔽规则')).toBeVisible();
    await assertViewportLayout(page, `/admin/library/rules zero-state @ ${vp.name}`);
    await page.goto('/admin');
    await expect(page.locator('#library-rules')).toBeVisible();
    await assertViewportLayout(page, `/admin @ ${vp.name}`);
  }

  // Switch back to 1280px for interactive removal & restoration checks.
  await page.setViewportSize({ width: 1280, height: 800 });

  // Find a multi-track album (>= 3 tracks) so we can safely remove 2 tracks and keep the album alive.
  await page.goto('/admin/albums');
  const albumLinks = await page.locator('.library-album-card a[href^="/admin/albums/"]').evaluateAll(
    nodes => [...new Set(nodes.map(n => n.getAttribute('href')))]
  );
  let targetAlbumHref = null;
  let initialTrackCount = 0;
  for (const href of albumLinks) {
    await page.goto(href);
    const cnt = await page.locator('.album-track-table [data-track-id]').count();
    if (cnt >= 3) {
      targetAlbumHref = href;
      initialTrackCount = cnt;
      break;
    }
  }
  expect(targetAlbumHref, 'expected a seeded album with at least 3 tracks').toBeTruthy();

  // Check wide-screen and mobile layout on album detail page.
  for (const vp of [
    { name: '2560px', width: 2560, height: 1440 },
    { name: '3840px', width: 3840, height: 2160 },
    { name: '375px', width: 375, height: 760 },
  ]) {
    await page.setViewportSize({ width: vp.width, height: vp.height });
    await page.goto(targetAlbumHref);
    await expect(page.locator('[data-track-delete-selected]')).toBeVisible();
    await assertViewportLayout(page, `${targetAlbumHref} @ ${vp.name}`);
  }

  await page.setViewportSize({ width: 1280, height: 800 });
  await page.goto(targetAlbumHref);

  // Cancel confirm on single-row delete must keep all tracks intact AND restore keyboard focus to summary.
  const firstRow = page.locator('.album-track-table [data-track-id]').first();
  const firstTitle = await firstRow.getAttribute('data-track-title');
  const firstSummary = firstRow.locator('.track-queue-menu summary');
  page.once('dialog', d => d.dismiss());
  await firstSummary.click();
  await firstRow.locator('.menu-danger-item').click();
  await expect(page.locator('.album-track-table [data-track-id]')).toHaveCount(initialTrackCount);
  await expect(firstSummary).toBeFocused();

  // Confirm single-row delete -> track removed from album while sibling tracks remain.
  page.once('dialog', d => d.accept());
  await firstSummary.click();
  await firstRow.locator('.menu-danger-item').click();
  await expect(page.locator('.toast')).toContainText('已从曲库移除 1 首歌曲');
  await expect(page.locator('.album-track-table [data-track-id]')).toHaveCount(initialTrackCount - 1);

  // Confirm batch selection delete for one more track on the album page.
  const nextRow = page.locator('.album-track-table [data-track-id]').first();
  await nextRow.locator('.playlist-select').check();
  await expect(page.locator('[data-selected-count]')).toHaveText('1 首已选');
  page.once('dialog', d => d.accept());
  await page.locator('[data-track-delete-selected]').click();
  await expect(page.locator('.toast')).toContainText('已从曲库移除 1 首歌曲');
  await expect(page.locator('.album-track-table [data-track-id]')).toHaveCount(initialTrackCount - 2);

  // Open the track edit drawer on /admin/tracks at all required viewports (2560px, 3840px, 375px),
  // verify .drawer-danger-zone visibility, non-overlap with Save, zero overflow, and cancel behavior.
  for (const vp of [
    { name: '2560px', width: 2560, height: 1440 },
    { name: '3840px', width: 3840, height: 2160 },
    { name: '375px', width: 375, height: 760 },
  ]) {
    await page.setViewportSize({ width: vp.width, height: vp.height });
    await page.goto('/admin/tracks');
    const drawer = page.locator('.track-table-row details.edit-drawer').first();
    await drawer.locator('summary.drawer-trigger').click();
    const dangerZone = drawer.locator('.drawer-danger-zone');
    const dangerBtn = dangerZone.locator('button.danger-button');
    const saveBtn = drawer.locator('.form-actions button');
    await expect(dangerZone).toBeVisible();
    await expect(dangerBtn).toBeVisible();
    await expect(dangerBtn).toBeEnabled();
    const [saveBox, dangerBox] = await Promise.all([saveBtn.boundingBox(), dangerBtn.boundingBox()]);
    expect(saveBox && dangerBox, `drawer button boxes @ ${vp.name}`).toBeTruthy();
    const overlaps = !(saveBox.x + saveBox.width <= dangerBox.x || dangerBox.x + dangerBox.width <= saveBox.x || saveBox.y + saveBox.height <= dangerBox.y || dangerBox.y + dangerBox.height <= saveBox.y);
    expect(overlaps, `drawer Save and Remove buttons must not overlap @ ${vp.name}`).toBe(false);
    await assertViewportLayout(page, `/admin/tracks open drawer @ ${vp.name}`);
    if (vp.name === '2560px') {
      const beforeCount = await page.locator('.track-table-row').count();
      page.once('dialog', d => d.dismiss());
      await dangerBtn.click();
      await expect(page.locator('.track-table-row')).toHaveCount(beforeCount);
    }
    await drawer.locator('.drawer-close').click();
    await expect(dangerZone).toBeHidden();
  }

  // Verify dashboard shows single-track rule count and rules page lists the 2 removed tracks.
  await page.setViewportSize({ width: 1280, height: 800 });
  await page.goto('/admin');
  await expect(page.locator('#library-rules')).toContainText('单曲屏蔽 2');

  for (const vp of [
    { name: '2560px', width: 2560, height: 1440 },
    { name: '3840px', width: 3840, height: 2160 },
    { name: '375px', width: 375, height: 760 },
  ]) {
    await page.setViewportSize({ width: vp.width, height: vp.height });
    await page.goto('/admin/library/rules');
    await expect(page.getByText('已屏蔽入库的单曲（2）')).toBeVisible();
    if (firstTitle) {
      await expect(page.locator('section[aria-label="已屏蔽单曲规则"]')).toContainText(firstTitle);
    }
    await assertViewportLayout(page, `/admin/library/rules populated @ ${vp.name}`);
  }

  // Restore both tracks via batch unblock + rescan so the E2E fixture returns to its clean state.
  await page.setViewportSize({ width: 1280, height: 800 });
  await page.goto('/admin/library/rules');
  const ruleBoxes = page.locator('input[form="batch-track-delete-rules-form"][name="trackRule"]');
  const boxCount = await ruleBoxes.count();
  for (let i = 0; i < boxCount; i++) {
    await ruleBoxes.nth(i).check();
  }
  await page.locator('button[form="batch-track-delete-rules-form"][name="rescan"]').click();
  await expect(page.locator('.toast')).toContainText('已解除 2 条单曲屏蔽规则');
  await expect(page.getByText('没有单曲屏蔽规则')).toBeVisible();

  // Wait for incremental rescan to re-import the 2 tracks into the album.
  await expect.poll(async () => {
    await page.goto(targetAlbumHref);
    return page.locator('.album-track-table [data-track-id]').count();
  }, { timeout: 15000 }).toBe(initialTrackCount);
});
