(() => {
  function init() {
    const main = document.querySelector('.notifications-main');
    if (!main || main.dataset.initialized) return;
    main.dataset.initialized = 'true';

    const buttons = Array.from(main.querySelectorAll('[data-telegram-test-btn]'));
    const statusEl = main.querySelector('[data-telegram-test-status]');
    const csrfInput = main.querySelector('input[name="csrfToken"]');

    async function runTest() {
      if (!csrfInput) return;
      buttons.forEach((btn) => { btn.disabled = true; });
      if (statusEl) {
        statusEl.textContent = '正在使用已保存的配置发送测试消息…';
        statusEl.dataset.tone = '';
      }
      try {
        const res = await fetch('/admin/settings/notifications/test', {
          method: 'POST',
          credentials: 'same-origin',
          headers: {
            'X-CSRF-Token': csrfInput.value,
            'Accept': 'application/json',
          },
        });
        if (res.redirected) {
          if (statusEl) {
            statusEl.textContent = '登录会话已过期，请刷新页面重新登录后再试';
            statusEl.dataset.tone = 'danger';
          }
          return;
        }
        const contentType = res.headers.get('content-type') || '';
        const body = contentType.includes('application/json') ? await res.json().catch(() => null) : null;
        if (res.ok && body && body.ok === true) {
          if (statusEl) {
            statusEl.textContent = body.message || '测试消息已发送';
            statusEl.dataset.tone = 'success';
          }
        } else if (statusEl) {
          statusEl.textContent = (body && body.error && body.error.message) || '测试消息发送失败，请检查响应状态后重试';
          statusEl.dataset.tone = 'danger';
        }
      } catch (_) {
        if (statusEl) {
          statusEl.textContent = '测试请求失败，请检查网络连接后重试';
          statusEl.dataset.tone = 'danger';
        }
      } finally {
        buttons.forEach((btn) => { btn.disabled = false; });
      }
    }

    buttons.forEach((btn) => {
      btn.addEventListener('click', runTest);
    });
  }

  document.addEventListener('DOMContentLoaded', init);
  document.addEventListener('032:pjax-applied', init);
  if (document.readyState !== 'loading') init();
})();
