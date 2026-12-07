// 032 Music Server - Admin shell behaviours: adaptive scan-status polling
// for the sidebar and dashboard, mobile navigation, and settings forms.
(function () {
  'use strict';

  if (window.__032_admin_initialized) return;
  window.__032_admin_initialized = true;

  // Server and PJAX both mark the active sidebar mode.
  function syncWorkspaceMode() {
    document.body.classList.toggle('admin-workspace',
      !!document.getElementById('app-sidebar')?.classList.contains('is-admin-workspace'));
  }

  // ----------------------------------------- mobile “更多” sheet (M5/V7)
  // The bottom bar only fits the primary destinations; everything else,
  // including the admin group and logout, lives in this sheet.
  function moreSheet() { return document.getElementById('sidebar-more-sheet'); }
  function setMoreSheet(open) {
    const sheet = moreSheet();
    const btn = document.getElementById('sidebar-more');
    if (!sheet || !btn) return;
    sheet.hidden = !open;
    document.body.classList.toggle('more-sheet-open', open);
    btn.setAttribute('aria-expanded', String(open));
    if (open) sheet.querySelector('a')?.focus();
  }
  document.addEventListener('click', (e) => {
    if (!(e.target instanceof Element)) return;
    const btn = e.target.closest('#sidebar-more');
    if (btn) {
      const sheet = moreSheet();
      setMoreSheet(!!(sheet && sheet.hidden));
      return;
    }
    const sheet = moreSheet();
    if (sheet && !sheet.hidden && !e.target.closest('#sidebar-more-sheet')) setMoreSheet(false);
  });
  document.addEventListener('keydown', (e) => {
    if (e.key !== 'Escape') return;
    const sheet = moreSheet();
    if (sheet && !sheet.hidden) {
      setMoreSheet(false);
      document.getElementById('sidebar-more')?.focus();
    }
  });
  // [P1] A link inside the sheet navigates via PJAX; close the sheet both
  // immediately and after the swap so focus never stays trapped inside.
  document.addEventListener('click', (e) => {
    if (!(e.target instanceof Element)) return;
    if (e.target.closest('#sidebar-more-sheet a[href]')) setMoreSheet(false);
  });
  document.addEventListener('032:pjax-applied', () => setMoreSheet(false));
  document.addEventListener('032:pjax-applied', syncWorkspaceMode);
  syncWorkspaceMode();

  // Native dialogs used by the work detail editor and destructive confirm.
  document.addEventListener('click', (e) => {
    if (!(e.target instanceof Element)) return;
    const opener = e.target.closest('[data-dialog-open]');
    if (opener) {
      const dialog = document.getElementById(opener.getAttribute('data-dialog-open') || '');
      if (dialog instanceof HTMLDialogElement) dialog.showModal();
      return;
    }
    const closer = e.target.closest('[data-dialog-close]');
    if (closer) closer.closest('dialog')?.close();
  });

  // Select-all checkbox: toggles every input[name=id] in its form.
  document.addEventListener('change', (e) => {
    const all = e.target;
    if (!(all instanceof HTMLInputElement) || !all.hasAttribute('data-check-all') || !all.form) return;
    for (const box of all.form.querySelectorAll('input[name=id]')) box.checked = all.checked;
  });

  // ------------------------------------------- adaptive scan/status polling
  const statusMap = {
    never: '尚未扫描',
    running: '正在扫描',
    completed: '扫描完成',
    failed: '扫描失败'
  };

  let lastScanStatus = '';
  let pollTimer = null;

  function formatClock(date) {
    return `${date.getHours().toString().padStart(2, '0')}:${date.getMinutes().toString().padStart(2, '0')}:${date.getSeconds().toString().padStart(2, '0')}`;
  }

  // formatEta renders a coarse remaining-time estimate; returns '' when the
  // estimate would be meaningless.
  function formatEta(scan) {
    if (!scan.startedAt) return '';
    const started = Date.parse(scan.startedAt);
    if (Number.isNaN(started)) return '';
    const done = (scan.processedFiles || 0) + (scan.skippedFiles || 0) + (scan.failedFiles || 0);
    const total = scan.discoveredFiles || 0;
    if (done <= 0 || total <= done) return '';
    const elapsedSec = (Date.now() - started) / 1000;
    if (elapsedSec < 3) return '';
    const rate = done / elapsedSec;
    if (rate <= 0) return '';
    const remainingSec = (total - done) / rate;
    if (!Number.isFinite(remainingSec) || remainingSec < 2 || remainingSec > 3600 * 4) return '';
    if (remainingSec >= 90) return `预计剩余 ${Math.round(remainingSec / 60)} 分钟`;
    return `预计剩余 ${Math.round(remainingSec)} 秒`;
  }

  function updateSidebarScanStatus(value) {
    const status = document.getElementById('sidebar-scan');
    if (!status) return;
    const title = document.getElementById('sidebar-scan-title');
    const detail = document.getElementById('sidebar-scan-detail');
    const scan = value.scan || {};
    const stats = value.statistics || {};
    const jobId = Number(value.latestJobId ?? scan.id ?? 0);
    const jobStatus = String(value.latestJobStatus ?? scan.status ?? '');
    const errMsg = String(value.latestJobErrorMessage ?? scan.errorMessage ?? '').trim();
    const failedFiles = Math.max(
      Number(value.failedFiles ?? scan.failedFiles ?? 0),
      Number(value.recordedErrorCount ?? scan.recordedErrorCount ?? 0)
    );
    const detailAvailable = value.detailAvailable !== undefined ? !!value.detailAvailable : !!scan.detailAvailable;
    const isMountProtected = !!value.isMountProtected;
    const diagKey = String(value.diagKey ?? (jobId > 0 && (jobStatus === 'failed' || failedFiles > 0) ? `scan:${jobId}` : ''));

    const running = jobStatus === 'running';
    const failed = jobStatus === 'failed';
    const warn = !running && !failed && failedFiles > 0;

    status.dataset.scanState = running ? 'running' : failed ? 'failed' : warn ? 'warn' : 'idle';
    if (warn && detailAvailable && diagKey) {
      status.dataset.sidebarDiagKey = diagKey;
      status.setAttribute('href', `/admin?diag=${encodeURIComponent(diagKey)}`);
    } else if (failed) {
      status.dataset.sidebarDiagKey = (detailAvailable && diagKey) ? diagKey : '';
      status.setAttribute('href', '/admin#scan-console');
    } else {
      delete status.dataset.sidebarDiagKey;
      status.setAttribute('href', '/admin#scan-title');
    }
    if (failed) status.dataset.sidebarScanFatal = '1';
    else delete status.dataset.sidebarScanFatal;

    const total = scan.discoveredFiles || 0;
    const done = (scan.processedFiles || 0) + (scan.skippedFiles || 0) + (scan.failedFiles || 0);
    const label = running
      ? '正在扫描音乐库'
      : failed
        ? (isMountProtected ? '扫描中止 · 挂载保护' : '曲库扫描失败')
        : warn
          ? `扫描完成 · ${failedFiles} 个文件失败`
          : (stats.tracks ? '音乐库已就绪' : '曲库暂无歌曲');
    const summary = running
      ? `${done.toLocaleString()} / ${total.toLocaleString()} · ${formatEta(scan)}`.replace(/ · $/, '')
      : failed
        ? (errMsg || '前往控制台查看扫描错误与恢复建议')
        : warn
          ? (detailAvailable ? '点击查看失败文件明细' : '前往控制台查看扫描记录')
          : `${(stats.tracks || 0).toLocaleString()} 首歌曲 · ${(stats.albums || 0).toLocaleString()} 张专辑`;
    if (title && title.textContent !== label) title.textContent = label;
    if (detail && detail.textContent !== summary) detail.textContent = summary;
    status.title = summary;
  }

  document.addEventListener('click', (e) => {
    if (!(e.target instanceof Element)) return;
    const sidebarScan = e.target.closest('#sidebar-scan');
    if (!sidebarScan) return;
    const state = sidebarScan.dataset.scanState || '';
    const diagKey = sidebarScan.dataset.sidebarDiagKey || '';
    if (state === 'warn' && diagKey && window.__032Diag && window.__032Diag.isValidKey(diagKey)) {
      e.preventDefault();
      window.__032Diag.open(diagKey, { trigger: sidebarScan });
      return;
    }
    if (state === 'failed') {
      const scanCard = document.getElementById('scan-console');
      if (scanCard) {
        e.preventDefault();
        scanCard.scrollIntoView({ behavior: window.matchMedia('(prefers-reduced-motion: reduce)').matches ? 'auto' : 'smooth', block: 'center' });
        scanCard.classList.add('scan-card-highlight');
        setTimeout(() => scanCard.classList.remove('scan-card-highlight'), 1800);
        const fatalBox = document.getElementById('scan-fatal-box');
        if (fatalBox && !fatalBox.hidden) fatalBox.focus({ preventScroll: true });
      }
    }
  });

  const refresh = async () => {
    const dashboardTitle = document.querySelector('#scan-title');
    const sidebarCard = document.getElementById('sidebar-scan');
    if (!dashboardTitle && !sidebarCard) return;
    const lastUpdated = document.querySelector('#scan-last-updated');
    try {
      const response = await fetch('/admin/status', { credentials: 'same-origin' });
      if (!response.ok) throw new Error('fetch failed');
      const value = await response.json();
      const ids = {
        albums: document.querySelector('#albums-count'),
        artists: document.querySelector('#artists-count'),
        tracks: document.querySelector('#tracks-count'),
        audioFiles: document.querySelector('#files-count')
      };
      Object.entries(ids).forEach(([key, element]) => { if (element) element.textContent = value.statistics[key]; });
      const emptyHint = document.querySelector('#empty-library-hint');
      if (emptyHint && value.statistics.audioFiles > 0) emptyHint.hidden = true;
      const scan = value.scan || {};
      const jobId = Number(value.latestJobId || scan.id || 0);
      const jobStatus = String(value.latestJobStatus || scan.status || '');
      const errMsg = String(value.latestJobErrorMessage || scan.errorMessage || '').trim();
      const failedFiles = Math.max(
        Number(value.failedFiles || scan.failedFiles || 0),
        Number(value.recordedErrorCount || scan.recordedErrorCount || 0)
      );
      const detailAvailable = value.detailAvailable !== undefined ? !!value.detailAvailable : !!scan.detailAvailable;
      const isMountProtected = !!value.isMountProtected;
      const diagKey = String(value.diagKey || (jobId > 0 && (jobStatus === 'failed' || failedFiles > 0) ? `scan:${jobId}` : ''));

      lastScanStatus = jobStatus;
      if (dashboardTitle) {
        const statusText = statusMap[jobStatus] || jobStatus || 'never';
        dashboardTitle.dataset.scanStatus = jobStatus;
        dashboardTitle.textContent = `扫描状态：${statusText}`;
        if (lastUpdated) lastUpdated.textContent = `最后更新：${formatClock(new Date())}`;
        const path = document.querySelector('#scan-path');
        if (path) path.textContent = scan.currentRelativePath || '';
        const detail = document.querySelector('#scan-detail');
        if (detail) {
          detail.textContent = (isMountProtected && String(scan.status || '') !== 'running')
            ? '发现 0 · 已处理 0 · 跳过 0 · 失败 0 · 丢失 0'
            : `发现 ${scan.discoveredFiles || 0} · 已处理 ${scan.processedFiles || 0} · 跳过 ${scan.skippedFiles || 0} · 失败 ${scan.failedFiles || 0} · 丢失 ${scan.missingFiles || 0}`;
        }
        const ruleSkipped = scan.ruleSkippedFiles || 0;
        const ruleSkippedNotice = document.querySelector('#scan-rule-skipped');
        if (ruleSkippedNotice) {
          ruleSkippedNotice.hidden = ruleSkipped <= 0;
          const ruleSkippedCount = document.querySelector('#scan-rule-skipped-count');
          if (ruleSkippedCount) ruleSkippedCount.textContent = String(ruleSkipped);
        }
        const fatalBox = document.getElementById('scan-fatal-box');
        if (fatalBox) {
          const showFatal = jobStatus === 'failed' && !!errMsg;
          fatalBox.hidden = !showFatal;
          if (showFatal) {
            const fatalText = document.getElementById('scan-fatal-text');
            if (fatalText) fatalText.textContent = errMsg;
            const fatalHint = document.getElementById('scan-fatal-hint');
            if (fatalHint) {
              fatalHint.textContent = isMountProtected
                ? '检查存储挂载后重试：请确认音乐目录已正确挂载且包含音频文件，再重新执行扫描。'
                : '请检查音乐目录访问权限或存储健康状态后重试。';
            }
          }
        }
        const errorsTrigger = document.getElementById('scan-errors-trigger');
        const errorsLegacy = document.getElementById('scan-errors-legacy');
        const showFileFailures = jobStatus !== 'running' && failedFiles > 0;
        if (errorsTrigger) {
          if (showFileFailures && detailAvailable && diagKey) {
            errorsTrigger.hidden = false;
            errorsTrigger.setAttribute('data-diag-key', diagKey);
            errorsTrigger.textContent = `${failedFiles} 个文件读取失败 · 查看`;
          } else {
            errorsTrigger.hidden = true;
          }
        }
        if (errorsLegacy) {
          if (showFileFailures && !detailAvailable) {
            errorsLegacy.hidden = false;
            errorsLegacy.textContent = `失败 ${failedFiles}（未记录文件明细）`;
          } else {
            errorsLegacy.hidden = true;
          }
        }
        const progress = document.querySelector('#scan-progress');
        if (progress) {
          const isFailed = jobStatus === 'failed';
          const isWarn = !isFailed && jobStatus !== 'running' && failedFiles > 0;
          const healthy = !isFailed && !isWarn && (!jobStatus || ['completed', 'never', 'success'].includes(jobStatus));
          progress.classList.toggle('ok', healthy);
          progress.classList.toggle('is-warn', isWarn);
          progress.classList.toggle('is-failed', isFailed);
          if (isFailed) {
            progress.style.width = '0%';
          } else if (healthy && !scan.discoveredFiles) {
            progress.style.width = '100%';
          } else {
            const percent = scan.discoveredFiles ? Math.min(100, ((scan.processedFiles + scan.skippedFiles + scan.failedFiles) / scan.discoveredFiles) * 100) : 0;
            progress.style.width = `${isWarn && !scan.discoveredFiles ? 100 : percent}%`;
          }
        }
      }
      updateSidebarScanStatus(value);
      const notifyScanKey = diagKey || (jobId > 0 ? `scan:${jobId}` : '');
      if (notifyScanKey && failedFiles > 0) {
        window.__032Diag?.notifyScanFailureCount(notifyScanKey, failedFiles);
      }
    } catch (_) {
      if (lastUpdated) lastUpdated.textContent = '状态更新中断，重试连接中…';
    }
  };

  function syncScanStatusFromDOM() {
    const dashboardTitle = document.getElementById('scan-title');
    if (!dashboardTitle) return;
    const status = dashboardTitle.dataset.scanStatus || '';
    if (status) lastScanStatus = status;
    const lastUpdated = document.getElementById('scan-last-updated');
    if (lastUpdated && lastUpdated.textContent && lastUpdated.textContent.includes('--:--:--')) {
      lastUpdated.textContent = `最后更新：${formatClock(new Date())}`;
    }
    const sidebarCard = document.getElementById('sidebar-scan');
    if (sidebarCard && sidebarCard.dataset.scanState === 'loading' && status && status !== 'running' && status !== 'failed') {
      const tracks = Number(document.getElementById('tracks-count')?.textContent || '');
      const albums = Number(document.getElementById('albums-count')?.textContent || '');
      const failedFiles = Number(dashboardTitle.dataset.scanFailedFiles || '0');
      const jobId = Number(dashboardTitle.dataset.scanJobId || '0');
      const detailAvailable = dashboardTitle.dataset.scanDetailAvailable === '1';
      const diagKey = dashboardTitle.dataset.scanDiagKey || '';
      if (Number.isFinite(tracks) && Number.isFinite(albums)) {
        updateSidebarScanStatus({
          scan: { id: jobId, status, failedFiles, detailAvailable },
          latestJobId: jobId,
          latestJobStatus: status,
          failedFiles,
          detailAvailable,
          diagKey,
          statistics: { tracks, albums }
        });
      }
    }
  }

  // Poll fast ONLY while a scan is actively running; fall back to 20s on an
  // idle dashboard, 30s elsewhere, and never while the tab is hidden.
  function pollDelay() {
    if (lastScanStatus === 'running') return 1500;
    if (document.getElementById('scan-title')) return 20000;
    return 30000;
  }

  function scheduleNext() {
    if (pollTimer) { clearTimeout(pollTimer); pollTimer = null; }
    if (document.hidden) return;
    pollTimer = setTimeout(tick, pollDelay());
  }

  async function tick() {
    await refresh();
    scheduleNext();
  }

  document.addEventListener('visibilitychange', () => {
    if (document.hidden) {
      if (pollTimer) { clearTimeout(pollTimer); pollTimer = null; }
    } else {
      tick();
    }
  });
  // After a PJAX swap the server just rendered fresh dashboard HTML; sync
  // status from the new DOM and re-schedule without an immediate request burst.
  document.addEventListener('032:pjax-applied', () => {
    syncScanStatusFromDOM();
    scheduleNext();
  });

  syncScanStatusFromDOM();
  if (document.getElementById('sidebar-scan')?.dataset.scanState === 'loading' || lastScanStatus === 'running') {
    tick();
  } else {
    scheduleNext();
  }

  // ------------------------------------- source-card unsaved-change highlight
  document.addEventListener('input', (e) => {
    const form = e.target.closest ? e.target.closest('form[data-scope-form]') : null;
    if (!form) return;
    const btn = form.querySelector('button[type="submit"]');
    if (btn && !btn.classList.contains('is-unsaved')) {
      btn.classList.add('is-unsaved');
    }
  });

  // ----------------------------------------- security page: copy one-shot value
  // The flashed token lives only in a readonly input; copying never builds
  // markup from its value (textContent only for the status line).
  document.addEventListener('click', async (e) => {
    const button = e.target instanceof Element ? e.target.closest('[data-copy-target]') : null;
    if (!button) return;
    const input = document.getElementById(button.getAttribute('data-copy-target') || '');
    if (!(input instanceof HTMLInputElement)) return;
    const status = button.closest('[data-security-flash], [data-totp-setup]')?.querySelector('[data-copy-status]');
    const report = (message) => { if (status) status.textContent = message; };
    try {
      if (!navigator.clipboard || !window.isSecureContext) throw new Error('clipboard unavailable');
      await navigator.clipboard.writeText(input.value);
      report('已复制到剪贴板。');
    } catch (_) {
      input.focus();
      input.select();
      report('无法自动复制，已选中内容，请按 Ctrl+C（Mac 为 ⌘+C）复制。');
    }
  });

  // One-shot security values must never come back from the back/forward
  // cache: drop them when the page is hidden and again if a persisted page
  // is restored (the HTML itself is served with Cache-Control: no-store).
  function removeSecurityFlashes() {
    document.querySelectorAll('[data-security-flash]').forEach((el) => el.remove());
  }
  window.addEventListener('pagehide', removeSecurityFlashes);
  window.addEventListener('pageshow', (e) => { if (e.persisted) removeSecurityFlashes(); });

  function syncSourceTabs() {
    const main = document.querySelector('.metadata-main');
    if (!main) return;
    const target = document.getElementById(window.location.hash.slice(1));
    const sync = target?.id === 'playback-sync' || !!target?.closest('.metadata-sync-cards');
    main.dataset.sourceView = sync ? 'sync' : 'sources';
    for (const tab of main.querySelectorAll('[data-source-tab]')) {
      if ((tab.dataset.sourceTab === 'sync') === sync) tab.setAttribute('aria-current', 'page');
      else tab.removeAttribute('aria-current');
    }
  }
  window.addEventListener('hashchange', syncSourceTabs);
  document.addEventListener('032:pjax-applied', syncSourceTabs);
  syncSourceTabs();

  // ------------------------------------------- durable run task polling
  // /admin/matches and /admin/enrichment pin their active run on top. While a
  // card is visible we poll its active.json every 2s; idle pages fall back to
  // a leisurely 30s check; hidden tabs never poll. All updates use
  // textContent only — no untrusted markup is ever built.
  const RUN_STATUS_LABELS = { running: '进行中', paused: '已暂停', completed: '已完成', failed: '已失败', cancelled: '已停止', queued: '排队中' };
  const artistTaskSources = [
    ['/admin/matches/runs/active.json', '身份匹配'],
    ['/admin/ai-review/runs/active.json?group=artists', 'AI 初审'],
    ['/admin/matches/images/runs/active.json', '头像补全'],
    ['/admin/matches/biographies/runs/active.json', '简介补全']
  ];
  let artistTasksTimer;
  let artistTasksRequest;
  function watchArtistTasks() {
    clearTimeout(artistTasksTimer);
    artistTasksRequest?.abort();
    const overview = document.querySelector('[data-artist-task-overview]');
    const issueStrip = document.querySelector('[data-auto-queue-strip]');
    if ((!overview && !issueStrip) || document.hidden) return;
    const request = new AbortController();
    artistTasksRequest = request;
    const refresh = async () => {
      const combinedPromise = fetch('/admin/matches/auto-queues/status.json', { credentials: 'same-origin', signal: request.signal })
        .then(r => (r.ok ? r.json() : null))
        .catch(() => null);
      const runsPromise = overview
        ? Promise.allSettled(artistTaskSources.map(async ([url, label]) => {
            const response = await fetch(url, { credentials: 'same-origin', signal: request.signal });
            if (!response.ok) return null;
            const { run } = await response.json();
            if (!run || !['running', 'paused', 'queued'].includes(run.status)) return null;
            const item = document.createElement('li');
            item.className = 'chip';
            item.textContent = `${label} #${run.id} · ${RUN_STATUS_LABELS[run.status]}`;
            return item;
          }))
        : Promise.resolve([]);
      const [runs, combined] = await Promise.all([runsPromise, combinedPromise]);
      if (request.signal.aborted) return;

      const bio = combined?.bio || {};
      const img = combined?.image || {};
      const imgActive = Number(img.pending || 0) + Number(img.running || 0);
      const imgFailed = Number(img.failed || 0);
      const bioActive = Number(bio.pending || 0) + Number(bio.running || 0);
      const bioFailed = Number(bio.failed || 0);
      const totalActive = Number(combined?.totalActive ?? (imgActive + bioActive));

      if (combined) {
        if (issueStrip && window.__032Diag) {
          window.__032Diag.renderAutoQueueStrip(issueStrip, combined);
        }
        window.__032Diag?.notifyAutoQueueStatus(combined);
      }

      if (overview) {
        const items = runs.flatMap(result => result.status === 'fulfilled' && result.value ? [result.value] : []);
        if (imgActive > 0 || imgFailed > 0) {
          const aqItem = document.createElement('li');
          aqItem.className = 'chip';
          aqItem.textContent = imgActive > 0
            ? `新确认艺人自动补图 · 排队 ${imgActive}${img.currentArtist ? ` · 当前：${img.currentArtist}` : ''}${imgFailed > 0 ? ` · 失败 ${imgFailed}` : ''}`
            : `新确认艺人自动补图 · 失败 ${imgFailed}`;
          items.push(aqItem);
        }
        if (bioActive > 0 || bioFailed > 0) {
          const bqItem = document.createElement('li');
          bqItem.className = 'chip';
          bqItem.textContent = bioActive > 0
            ? `新确认艺人自动补简介 · 排队 ${bioActive}${bio.currentArtist ? ` · 当前：${bio.currentArtist}` : ''}${bioFailed > 0 ? ` · 失败 ${bioFailed}` : ''}`
            : `新确认艺人自动补简介 · 失败 ${bioFailed}`;
          items.push(bqItem);
        }
        overview.querySelector('[data-artist-task-list]')?.replaceChildren(...items);
        overview.hidden = items.length === 0;
      }
      artistTasksTimer = setTimeout(refresh, totalActive > 0 ? 5000 : 15000);
    };
    refresh();
  }
  document.addEventListener('032:pjax-applied', watchArtistTasks);
  document.addEventListener('visibilitychange', watchArtistTasks);
  document.addEventListener('032:auto-queue-changed', watchArtistTasks);
  watchArtistTasks();

  const RUN_PAUSE_REASONS = { manual: '手动暂停', server_restart: '服务重启中断', shutdown: '服务关闭', rate_limit_count: '同一对象连续限流', rate_limit_wait_budget: '限流等待超出 30 分钟预算', rate_limit_exhausted: '自动重试已用尽', storage_or_runtime_error: '存储或运行错误' };
  let runPollTimer = null;
  let runPollController = null;
  let runCountdownTimer = null;

  function refreshCurrentPage() {
    if (typeof window.__032BrowseNavigate === 'function') {
      window.__032BrowseNavigate(window.location.href, true);
    } else {
      location.reload();
    }
  }

  function runWaitTotalText(ms) {
    const seconds = Math.floor((ms || 0) / 1000);
    if (seconds >= 90) return `${Math.round(seconds / 60)} 分钟`;
    return `${seconds} 秒`;
  }

  function formatWaitSource(source) {
    const s = String(source || '').trim();
    if (!s) return '';
    if (s === 'artist image') return '图片源';
    if (s.startsWith('artist image:')) {
      const host = s.slice('artist image:'.length).trim();
      return host ? `图片源（${host}）` : '图片源';
    }
    const labels = {
      musicbrainz: 'MusicBrainz',
      lastfm: 'Last.fm',
      bangumi: 'Bangumi',
      deezer: 'Deezer',
      fanart: 'Fanart.tv',
      wikipedia: 'Wikipedia',
      wikidata: 'Wikidata',
      spotify: 'Spotify',
      ai: 'AI 模型服务',
      tavily: 'Tavily 联网',
      deepseek: 'DeepSeek 联网',
      websearch: '联网搜索',
      'work poster': '作品海报',
    };
    return labels[s] || s;
  }

  function runWaitLine(el) {
    const source = el.dataset.waitSource || '';
    const label = formatWaitSource(source);
    const until = Date.parse(el.dataset.waitingUntil || '');
    const total = runWaitTotalText(Number(el.dataset.waitTotalMs || 0));
    // 只有限流原因的暂停才会到点自动继续；手动暂停绝不这样宣称。
    const autoResume = el.dataset.runStatus === 'paused' && ['rate_limit_count', 'rate_limit_wait_budget', 'server_restart'].includes(el.dataset.pauseReason || '');
    if (label && Number.isFinite(until)) {
      const remaining = Math.max(0, Math.round((until - Date.now()) / 1000));
      if (remaining > 0) {
        const mm = String(Math.floor(remaining / 60)).padStart(2, '0');
        const ss = String(remaining % 60).padStart(2, '0');
        el.classList.remove('is-historical');
        el.textContent = autoResume
          ? `限流 ${label} · ${mm}:${ss} 后自动继续（累计等待 ${total}）`
          : `限流 ${label} · 等待 ${mm}:${ss}（累计等待 ${total}）`;
        return;
      }
    }
    if (label && Number(el.dataset.waitTotalMs || 0) > 0) {
      el.classList.add('is-historical');
      el.textContent = `历史限流（${label}）累计等待 ${total}`;
      return;
    }
    el.classList.remove('is-historical');
    el.textContent = '';
  }

  function hasActiveWaitCountdown() {
    for (const el of document.querySelectorAll('[data-run-field="wait"]')) {
      const until = Date.parse(el.dataset.waitingUntil || '');
      if (el.dataset.waitSource && Number.isFinite(until) && until > Date.now()) return true;
    }
    return false;
  }

  function stopRunCountdown() {
    if (runCountdownTimer) {
      clearInterval(runCountdownTimer);
      runCountdownTimer = null;
    }
  }

  function runCountdownTick() {
    if (document.hidden) { stopRunCountdown(); return; }
    const lines = document.querySelectorAll('[data-run-field="wait"]');
    lines.forEach(runWaitLine);
    if (!hasActiveWaitCountdown()) stopRunCountdown();
  }

  function ensureRunCountdown() {
    if (document.hidden || !hasActiveWaitCountdown()) { stopRunCountdown(); return; }
    if (!runCountdownTimer) {
      runCountdownTimer = setInterval(runCountdownTick, 1000);
    }
  }

  function runCountsText(kind, run) {
    if (kind === 'artist') {
      return `处理 ${run.processed} / ${run.total} · 匹配 ${run.matched} · 审核 ${run.review} · 无结果 ${run.noResult} · 跳过 ${run.skipped} · 失败 ${run.failed}`;
    }
    if (kind === 'artistImage') {
      const keptPart = run.kept > 0 ? ` · 已保留 ${run.kept}` : '';
      const replacedPart = run.replaced > 0 ? ` · 已替换 ${run.replaced}` : '';
      const clearedPart = run.cleared > 0 ? ` · 已清理 ${run.cleared}` : '';
      const candPart = run.candidate > 0 ? ` · 送审 ${run.candidate}` : '';
      return `处理 ${run.processed} / ${run.total} · 已缓存 ${run.cached}${keptPart}${replacedPart}${clearedPart} · 无地址 ${run.noUrl} · 跳过 ${run.skipped} · 失败 ${run.failed}${candPart}`;
    }
    if (kind === 'artistBio') {
      return `处理 ${run.processed} / ${run.total} · 已补全 ${run.filled} · 无简介 ${run.missing} · 跳过 ${run.skipped} · 失败 ${run.failed}`;
    }
    if (kind === 'aiReview') {
      return `处理 ${run.processed} / ${run.total} · AI 自动处理 ${run.autoApplied} · 给建议 ${run.recommended} · 不确定 ${run.uncertain} · 跳过 ${run.skipped} · 失败 ${run.failed}`;
    }
    return `处理 ${run.processed} / ${run.total} · 成功 ${run.succeeded} · 跳过 ${run.skipped} · 审核 ${run.review} · 失败 ${run.failed}`;
  }

  function runField(card, name) { return card.querySelector(`[data-run-field="${name}"]`); }
  function setRunText(card, name, text) { const el = runField(card, name); if (el) el.textContent = text; }

  function showRunHint(container, text) {
    let hint = container.querySelector('.run-update-hint');
    if (!hint) {
      hint = document.createElement('small');
      hint.className = 'run-update-hint';
      container.append(hint);
    }
    hint.textContent = text;
  }
  function clearRunHint(container) { container.querySelector('.run-update-hint')?.remove(); }

  function syncPipelineCard(kind, run) {
    if (!kind) return;
    const pipeline = document.querySelector(`[data-pipeline-kind="${kind}"]`);
    if (!pipeline) return;
    const badge = pipeline.querySelector('[data-pipeline-status]');
    const note = pipeline.querySelector('[data-pipeline-running-note]');
    if (!run) {
      if (badge) {
        badge.textContent = badge.dataset.idleLabel || '已结束';
        badge.className = 'run-status match-status-idle';
      }
      if (note) note.textContent = '任务已结束，刷新页面查看最新结果或再次启动。';
      return;
    }
    if (badge) {
      badge.textContent = RUN_STATUS_LABELS[run.status] || run.status;
      badge.className = `run-status status-${run.status}`;
    }
  }

  // updateRunCard returns 'reload' when the visible card no longer matches
  // the server state (new run id), true when an active card is shown.
  function updateRunCard(container, run, kind) {
    const card = container.querySelector('[data-run-card]');
    if (!run) {
      if (card) {
        // 任务已结束：不宣称具体结果，避免把未知结局误报为“完成”。
        const done = document.createElement('div');
        done.className = 'match-run-done-row';
        done.setAttribute('data-run-empty', '');
        const msg = document.createElement('p');
        msg.className = 'muted';
        msg.textContent = '任务已结束，可刷新页面查看最新结果。';
        const btn = document.createElement('button');
        btn.type = 'button';
        btn.className = 'secondary-button compact-button';
        btn.textContent = '刷新查看结果';
        btn.addEventListener('click', refreshCurrentPage);
        done.append(msg, btn);
        card.replaceWith(done);
        syncPipelineCard(kind, null);
      }
      return false;
    }
    if (!card || card.dataset.runId !== String(run.id)) return 'reload';
    card.dataset.runStatus = run.status;
    card.classList.toggle('is-paused', run.status === 'paused');
    syncPipelineCard(kind, run);
    const statusEl = runField(card, 'status');
    if (statusEl) {
      statusEl.textContent = RUN_STATUS_LABELS[run.status] || run.status;
      statusEl.className = `run-status status-${run.status}`;
    }
    const bar = runField(card, 'progressBar');
    if (bar) {
      const percent = run.total > 0 ? Math.min(100, Math.round((run.processed * 100) / run.total)) : 0;
      bar.style.width = `${percent}%`;
      if (bar.parentElement && bar.parentElement.getAttribute('role') === 'progressbar') {
        bar.parentElement.setAttribute('aria-valuenow', String(percent));
      }
    }
    setRunText(card, 'counts', runCountsText(kind, run));
    const currentText = run.current || run.currentLabel || '';
    setRunText(card, 'current', currentText ? `当前：${currentText}` : '');
    const wait = runField(card, 'wait');
    if (wait) {
      wait.dataset.waitSource = run.waitSource || '';
      wait.dataset.waitingUntil = run.waitingUntil || '';
      wait.dataset.waitTotalMs = String(run.waitTotalMs || 0);
      wait.dataset.runStatus = run.status || '';
      wait.dataset.pauseReason = run.pauseReason || '';
      runWaitLine(wait);
    }
    setRunText(card, 'pauseReason', run.status === 'paused' && run.pauseReason ? `暂停原因：${RUN_PAUSE_REASONS[run.pauseReason] || run.pauseReason}` : '');
    setRunText(card, 'error', run.errorMessage || '');
    card.querySelectorAll('[data-run-action]').forEach((form) => {
      const action = form.getAttribute('data-run-action');
      form.hidden = (action === 'pause' && run.status !== 'running') || (action === 'resume' && run.status !== 'paused');
    });
    return true;
  }

  function desiredRunPollDelay() {
    const anyActive = document.querySelector('[data-run-card]:not([data-run-status="paused"])');
    return anyActive ? 2000 : 30000;
  }

  async function pollRunTasks() {
    runPollController?.abort();
    const containers = Array.from(document.querySelectorAll('[data-run-tasks]'));
    if (!containers.length) return 'ok';
    const controller = new AbortController();
    runPollController = controller;
    let failed = false;
    let needsReload = false;
    await Promise.all(containers.map(async (container) => {
      try {
        const response = await fetch(container.getAttribute('data-active-url'), {
          credentials: 'same-origin',
          signal: controller.signal
        });
        if (!response.ok) throw new Error('fetch failed');
        const payload = await response.json();
        if (controller.signal.aborted || !container.isConnected) return;
        clearRunHint(container);
        const result = updateRunCard(container, payload.run, container.getAttribute('data-run-type') || container.getAttribute('data-run-kind'));
        if (result === 'reload') needsReload = true;
      } catch (err) {
        if (controller.signal.aborted || (err && err.name === 'AbortError')) return;
        failed = true;
        // 失败时保留现有卡片，绝不能把未知状态误报为完成。
        showRunHint(container, '状态更新中断，重试连接中…');
      }
    }));
    if (controller.signal.aborted) return 'aborted';
    if (needsReload) { refreshCurrentPage(); return 'reload'; }
    if (!document.querySelector('[data-run-card]')) {
      document.querySelectorAll('.match-tab-dot').forEach((dot) => { dot.hidden = true; });
    }
    ensureRunCountdown();
    return failed ? 'failed' : 'ok';
  }

  function scheduleRunPoll(delay) {
    if (runPollTimer) { clearTimeout(runPollTimer); runPollTimer = null; }
    if (document.hidden || !document.querySelector('[data-run-tasks]')) {
      runPollController?.abort();
      if (document.hidden || !document.querySelector('[data-review-hub-tasks]')) stopRunCountdown();
      return;
    }
    ensureRunCountdown();
    runPollTimer = setTimeout(runPollTick, delay);
  }

  async function runPollTick() {
    runPollTimer = null;
    const result = await pollRunTasks();
    if (result === 'reload' || result === 'aborted' || document.hidden || !document.querySelector('[data-run-tasks]')) return;
    if (result === 'failed') { scheduleRunPoll(8000); return; }
    // 任一卡片 running/waiting 即 2s 高频（页面可能同时有匹配与头像补全两张
    // 卡，不能只看第一张）；全部 paused 或没有卡片时 30s 低频；没有容器不轮询。
    // paused→running 的变化最迟 30s 被发现，随后回到 2s（reload 仅发生在 run id 变化时）。
    scheduleRunPoll(desiredRunPollDelay());
  }

  document.addEventListener('visibilitychange', () => {
    if (document.hidden) {
      if (runPollTimer) { clearTimeout(runPollTimer); runPollTimer = null; }
      runPollController?.abort();
      stopRunCountdown();
    } else {
      scheduleRunPoll(0);
    }
  });
  // 页面刚完成 SSR 或 PJAX 渲染时服务端已给出最新任务状态，按常规节奏排期即可，
  // 避免每次进入页面立刻并发轰炸 4 个 active.json。
  document.addEventListener('032:pjax-applied', () => {
    runPollController?.abort();
    scheduleRunPoll(desiredRunPollDelay());
  });
  scheduleRunPoll(desiredRunPollDelay());

  // ------------------------------------------- review hub unified task poller
  // /admin/review aggregates all 8 review/enrichment batch tasks and 2 auto
  // queues behind one endpoint (/admin/review/tasks/active.json). Adaptive
  // cadence: 2.5s while running or auto queues active, 15s when paused-only,
  // 30s silent probe when idle, stopped when tab is hidden.
  let reviewHubTasksTimer = null;
  let reviewHubTasksController = null;

  function reviewHubCsrfToken() {
    return document.querySelector('meta[name="csrf-token"]')?.getAttribute('content') || '';
  }

  function createSvgIconUse(href) {
    const ns = 'http://www.w3.org/2000/svg';
    const svg = document.createElementNS(ns, 'svg');
    svg.setAttribute('class', 'icon icon-sm');
    svg.setAttribute('aria-hidden', 'true');
    const use = document.createElementNS(ns, 'use');
    use.setAttribute('href', href);
    svg.append(use);
    return svg;
  }

  function buildTaskActionForm(actionName, url, csrf, label, pendingText, primary) {
    const form = document.createElement('form');
    form.method = 'post';
    form.action = url;
    form.setAttribute('data-task-action', actionName);
    const csrfInput = document.createElement('input');
    csrfInput.type = 'hidden';
    csrfInput.name = 'csrfToken';
    csrfInput.value = csrf;
    const retInput = document.createElement('input');
    retInput.type = 'hidden';
    retInput.name = 'returnTo';
    retInput.value = '/admin/review';
    const btn = document.createElement('button');
    btn.type = 'submit';
    btn.className = primary ? 'compact-button' : 'secondary-button compact-button';
    btn.setAttribute('data-pending-text', pendingText);
    btn.textContent = label;
    form.append(csrfInput, retInput, btn);
    return form;
  }

  function safeInternalPath(url) {
    if (typeof url !== 'string' || !url || /[\u0000-\u001F\u007F\\]/.test(url)) return '/admin/review';
    try {
      const parsed = new URL(url, window.location.origin);
      if (parsed.origin !== window.location.origin) return '/admin/review';
      if (parsed.pathname !== '/admin' && !parsed.pathname.startsWith('/admin/')) return '/admin/review';
      return parsed.pathname + parsed.search + parsed.hash;
    } catch (_) {
      return '/admin/review';
    }
  }

  function buildHubTaskCard(task, csrf, arrowHref) {
    const card = document.createElement('article');
    card.className = `review-hub-task-card${task.status === 'paused' ? ' is-paused' : ''}`;
    card.dataset.hubTaskKey = String(task.key || '');
    card.dataset.hubTaskId = String(task.id || 0);
    card.dataset.hubTaskInstance = `${String(task.key || '')}:${String(task.id || 0)}`;
    card.dataset.hubTaskStatus = String(task.status || '');

    const top = document.createElement('header');
    top.className = 'review-hub-task-top';

    const titleWrap = document.createElement('div');
    titleWrap.className = 'review-hub-task-title';
    const dot = document.createElement('span');
    dot.className = 'match-pulse-dot';
    dot.setAttribute('aria-hidden', 'true');
    const strong = document.createElement('strong');
    strong.setAttribute('data-task-field', 'title');
    strong.textContent = task.title || '';
    const statusBadge = document.createElement('span');
    statusBadge.className = `run-status status-${task.status || 'running'}`;
    statusBadge.setAttribute('data-task-field', 'status');
    statusBadge.setAttribute('aria-live', 'polite');
    statusBadge.textContent = task.statusLabel || RUN_STATUS_LABELS[task.status] || task.status || '';
    titleWrap.append(dot, strong, statusBadge);

    const actions = document.createElement('div');
    actions.className = 'run-actions review-hub-task-actions';
    if (task.pauseUrl) {
      const f = buildTaskActionForm('pause', safeInternalPath(task.pauseUrl), csrf, '暂停', '暂停中…', false);
      f.hidden = task.status !== 'running';
      actions.append(f);
    }
    if (task.resumeUrl) {
      const f = buildTaskActionForm('resume', safeInternalPath(task.resumeUrl), csrf, '继续', '继续中…', true);
      f.hidden = task.status !== 'paused';
      actions.append(f);
    }
    if (task.cancelUrl) {
      actions.append(buildTaskActionForm('cancel', safeInternalPath(task.cancelUrl), csrf, '停止', '停止中…', false));
    }
    if (task.stopJsonUrl) {
      const stopBtn = document.createElement('button');
      stopBtn.type = 'button';
      stopBtn.className = 'secondary-button compact-button';
      stopBtn.setAttribute('data-task-action', 'stop-json');
      stopBtn.setAttribute('data-stop-url', safeInternalPath(task.stopJsonUrl));
      stopBtn.textContent = '停止';
      actions.append(stopBtn);
    }
    const link = document.createElement('a');
    link.href = safeInternalPath(task.workbenchUrl);
    link.className = 'button-link match-ghost-btn compact-button review-hub-task-link';
    const linkLabel = document.createElement('span');
    linkLabel.textContent = task.workbenchLabel || '进入工作台';
    link.append(linkLabel);
    if (arrowHref) link.append(createSvgIconUse(arrowHref));
    actions.append(link);

    top.append(titleWrap, actions);

    const percent = Math.max(0, Math.min(100, Number(task.percent) || 0));
    const progress = document.createElement('div');
    progress.className = 'progress match-progress';
    progress.setAttribute('role', 'progressbar');
    progress.setAttribute('aria-label', `${task.title || '批量任务'} 进度`);
    progress.setAttribute('aria-valuemin', '0');
    progress.setAttribute('aria-valuemax', '100');
    progress.setAttribute('aria-valuenow', String(percent));
    const bar = document.createElement('span');
    bar.setAttribute('data-task-field', 'progressBar');
    bar.style.width = `${percent}%`;
    progress.append(bar);

    const meta = document.createElement('div');
    meta.className = 'review-hub-task-meta';
    const counts = document.createElement('p');
    counts.className = 'run-counts';
    counts.setAttribute('data-task-field', 'counts');
    counts.textContent = task.countsText || '';
    const current = document.createElement('small');
    current.className = 'muted review-hub-task-current';
    current.setAttribute('data-task-field', 'current');
    current.textContent = task.current ? `当前：${task.current}` : '';
    current.hidden = !task.current;
    meta.append(counts, current);

    const wait = document.createElement('small');
    wait.className = 'muted run-wait';
    wait.setAttribute('data-run-field', 'wait');
    wait.setAttribute('data-task-field', 'wait');
    wait.setAttribute('aria-live', 'off');
    wait.dataset.waitSource = task.waitSource || '';
    wait.dataset.waitingUntil = task.waitingUntil || '';
    wait.dataset.waitTotalMs = String(task.waitTotalMs || 0);
    wait.dataset.runStatus = task.status || '';
    wait.dataset.pauseReason = task.pauseReason || '';
    runWaitLine(wait);

    const pauseReason = document.createElement('small');
    pauseReason.className = 'muted review-hub-task-pause-reason';
    pauseReason.setAttribute('data-task-field', 'pauseReason');
    const pauseText = task.status === 'paused' && task.pauseReason
      ? `暂停原因：${RUN_PAUSE_REASONS[task.pauseReason] || task.pauseReason}`
      : '';
    pauseReason.textContent = pauseText;
    pauseReason.hidden = !pauseText;

    const err = document.createElement('small');
    err.className = 'run-error';
    err.setAttribute('data-task-field', 'error');
    err.textContent = task.errorMessage || '';
    err.hidden = !task.errorMessage;

    card.append(top, progress, meta, wait, pauseReason, err);
    return card;
  }

  function updateHubTaskCardInPlace(card, task) {
    card.dataset.hubTaskStatus = String(task.status || '');
    card.classList.toggle('is-paused', task.status === 'paused');
    const titleEl = card.querySelector('[data-task-field="title"]');
    if (titleEl && task.title) titleEl.textContent = task.title;
    const statusEl = card.querySelector('[data-task-field="status"]');
    if (statusEl) {
      statusEl.textContent = task.statusLabel || RUN_STATUS_LABELS[task.status] || task.status || '';
      statusEl.className = `run-status status-${task.status || 'running'}`;
    }
    const bar = card.querySelector('[data-task-field="progressBar"]');
    if (bar) {
      const percent = Math.max(0, Math.min(100, Number(task.percent) || 0));
      bar.style.width = `${percent}%`;
      if (bar.parentElement && bar.parentElement.getAttribute('role') === 'progressbar') {
        bar.parentElement.setAttribute('aria-valuenow', String(percent));
      }
    }
    const countsEl = card.querySelector('[data-task-field="counts"]');
    if (countsEl) countsEl.textContent = task.countsText || '';
    const currentEl = card.querySelector('[data-task-field="current"]');
    if (currentEl) {
      currentEl.textContent = task.current ? `当前：${task.current}` : '';
      currentEl.hidden = !task.current;
    }
    const waitEl = card.querySelector('[data-task-field="wait"]');
    if (waitEl) {
      waitEl.dataset.waitSource = task.waitSource || '';
      waitEl.dataset.waitingUntil = task.waitingUntil || '';
      waitEl.dataset.waitTotalMs = String(task.waitTotalMs || 0);
      waitEl.dataset.runStatus = task.status || '';
      waitEl.dataset.pauseReason = task.pauseReason || '';
      runWaitLine(waitEl);
    }
    const pauseEl = card.querySelector('[data-task-field="pauseReason"]');
    if (pauseEl) {
      const text = task.status === 'paused' && task.pauseReason
        ? `暂停原因：${RUN_PAUSE_REASONS[task.pauseReason] || task.pauseReason}`
        : '';
      pauseEl.textContent = text;
      pauseEl.hidden = !text;
    }
    const errEl = card.querySelector('[data-task-field="error"]');
    if (errEl) {
      errEl.textContent = task.errorMessage || '';
      errEl.hidden = !task.errorMessage;
    }
    card.querySelectorAll('[data-task-action="pause"]').forEach((f) => { f.hidden = task.status !== 'running'; });
    card.querySelectorAll('[data-task-action="resume"]').forEach((f) => { f.hidden = task.status !== 'paused'; });
    card.querySelectorAll('[data-task-action="stop-json"]').forEach((btn) => {
      if (btn.dataset.stopping !== '1') {
        btn.disabled = false;
        btn.textContent = '停止';
      }
    });
  }

  const MAX_TRACKED_REVIEW_TASKS = 20;
  const trackedReviewTasks = new Set();

  function trackReviewTaskInstance(inst) {
    if (typeof inst !== 'string' || !inst.includes(':')) return;
    const [rawKey, rawId] = inst.split(':');
    const id = Number(rawId);
    if (!rawKey || !Number.isInteger(id) || id <= 0) return;
    if (trackedReviewTasks.has(inst)) return;
    if (trackedReviewTasks.size >= MAX_TRACKED_REVIEW_TASKS) {
      const oldest = trackedReviewTasks.values().next().value;
      if (oldest) trackedReviewTasks.delete(oldest);
    }
    trackedReviewTasks.add(inst);
  }

  function seedTrackedReviewTasksFromDOM(panel) {
    if (!panel) return;
    for (const card of Array.from(panel.querySelectorAll('[data-hub-task-key]'))) {
      if (card.classList.contains('is-done')) continue;
      const inst = card.dataset.hubTaskInstance || `${card.dataset.hubTaskKey || ''}:${card.dataset.hubTaskId || '0'}`;
      card.dataset.hubTaskInstance = inst;
      trackReviewTaskInstance(inst);
    }
  }

  function markHubTaskCardDone(card, finished) {
    card.classList.remove('is-paused', 'is-warn-finish', 'is-failed-finish');
    card.classList.add('is-done');
    const finStatus = String(finished?.status || '');
    const finFailed = Number(finished?.failed || 0);
    const finErr = String(finished?.errorMessage || '').trim();
    const finDiagKey = String(finished?.diagKey || '');
    const finDetailAvailable = !!finished?.detailAvailable;
    const isFailed = finStatus === 'failed';
    const hasItemFailures = !isFailed && finFailed > 0;

    card.dataset.hubTaskStatus = finStatus || 'done';
    if (isFailed) card.classList.add('is-failed-finish');
    else if (hasItemFailures) card.classList.add('is-warn-finish');

    const statusEl = card.querySelector('[data-task-field="status"]');
    if (statusEl) {
      if (isFailed) {
        statusEl.textContent = finished?.statusLabel || '已失败';
        statusEl.className = 'run-status status-failed';
      } else if (hasItemFailures) {
        statusEl.textContent = `已完成 · ${finFailed} 项失败`;
        statusEl.className = 'run-status status-warning';
      } else {
        statusEl.textContent = finished?.statusLabel || '已结束';
        statusEl.className = 'run-status match-status-idle';
      }
    }

    const bar = card.querySelector('[data-task-field="progressBar"]');
    if (bar) {
      bar.classList.toggle('is-failed', isFailed);
      bar.classList.toggle('is-warn', hasItemFailures);
      if (!isFailed) bar.style.width = '100%';
    }

    card.querySelectorAll('[data-task-action]').forEach((el) => { el.hidden = true; });
    const waitEl = card.querySelector('[data-task-field="wait"]');
    if (waitEl) {
      waitEl.dataset.waitSource = '';
      waitEl.dataset.waitingUntil = '';
      waitEl.dataset.waitTotalMs = '0';
      waitEl.textContent = '';
    }
    const pauseEl = card.querySelector('[data-task-field="pauseReason"]');
    if (pauseEl) { pauseEl.textContent = ''; pauseEl.hidden = true; }

    const errEl = card.querySelector('[data-task-field="error"]');
    if (isFailed && finErr) {
      if (errEl) { errEl.textContent = ''; errEl.hidden = true; }
      if (!card.querySelector('.job-danger-box')) {
        const box = document.createElement('div');
        box.className = 'job-danger-box';
        const main = document.createElement('div');
        main.className = 'job-danger-main';
        const copy = document.createElement('div');
        copy.className = 'job-danger-copy';
        copy.textContent = finErr;
        main.append(copy);
        box.append(main);
        card.append(box);
      }
    } else if (errEl && finErr) {
      errEl.textContent = finErr;
      errEl.hidden = false;
    }

    card.querySelector('.review-hub-task-done-row')?.remove();
    const doneRow = document.createElement('div');
    doneRow.className = 'review-hub-task-done-row';
    doneRow.setAttribute('data-hub-task-done', '');
    const msg = document.createElement('p');
    if (isFailed) {
      msg.textContent = '任务异常中止，可查看失败诊断或刷新统计。';
    } else if (hasItemFailures) {
      msg.textContent = `任务已完成，共有 ${finFailed} 项失败${finDetailAvailable ? '，可当页查看失败明细。' : '（未记录明细）。'}`;
    } else {
      msg.textContent = '任务已结束，可刷新统计查看最新待审数量。';
    }
    const actionWrap = document.createElement('div');
    actionWrap.className = 'review-hub-task-done-actions';
    if (finDiagKey && (finDetailAvailable || (isFailed && finErr)) && (!window.__032Diag || window.__032Diag.isValidKey(finDiagKey))) {
      const viewBtn = document.createElement('button');
      viewBtn.type = 'button';
      viewBtn.className = isFailed ? 'diag-link-btn is-danger' : 'diag-link-btn';
      viewBtn.setAttribute('data-diag-key', finDiagKey);
      viewBtn.textContent = '查看';
      actionWrap.append(viewBtn);
    }
    const btn = document.createElement('button');
    btn.type = 'button';
    btn.className = 'secondary-button compact-button';
    btn.textContent = '刷新统计';
    btn.addEventListener('click', refreshCurrentPage);
    actionWrap.append(btn);
    doneRow.append(msg, actionWrap);
    card.append(doneRow);
  }

  function reviewHubTasksDelay(panel) {
    const running = Number(panel.dataset.runningCount || 0);
    const paused = Number(panel.dataset.pausedCount || 0);
    const autoCount = Number(panel.dataset.autoCount || 0);
    if (running > 0 || autoCount > 0) return 2500;
    if (paused > 0) return 15000;
    return 30000;
  }

  function applyReviewHubTasksSnapshot(panel, payload) {
    const tasks = Array.isArray(payload?.tasks) ? payload.tasks : [];
    const autoQueues = Array.isArray(payload?.autoQueues) ? payload.autoQueues : [];
    const recentFinished = Array.isArray(payload?.recentFinished) ? payload.recentFinished : [];
    const runningCount = Number(payload?.runningCount || 0);
    const pausedCount = Number(payload?.pausedCount || 0);
    const activeAutoCount = typeof payload?.activeAutoQueueCount === 'number'
      ? Number(payload.activeAutoQueueCount)
      : autoQueues.filter((q) => Number(q?.active || 0) > 0).length;
    panel.dataset.runningCount = String(runningCount);
    panel.dataset.pausedCount = String(pausedCount);
    panel.dataset.autoCount = String(activeAutoCount);

    const finishedByInstance = new Map();
    for (const fin of recentFinished) {
      if (!fin) continue;
      if (fin.key && fin.id) finishedByInstance.set(`${String(fin.key)}:${String(fin.id)}`, fin);
      if (fin.kind && fin.id) finishedByInstance.set(`${String(fin.kind)}:${String(fin.id)}`, fin);
    }

    const list = panel.querySelector('[data-review-hub-tasks-list]');
    const summaryEl = panel.querySelector('[data-review-hub-tasks-summary]');
    const autoEl = panel.querySelector('[data-review-hub-auto-queues]');
    const arrowHref = panel.dataset.iconArrow || '';
    const csrf = reviewHubCsrfToken();

    if (list) {
      const activeInstances = new Set(tasks.map((t) => `${String(t.key || '')}:${String(t.id || 0)}`));
      const existingByInstance = new Map();
      for (const card of Array.from(list.querySelectorAll('[data-hub-task-key]'))) {
        const inst = card.dataset.hubTaskInstance || `${card.dataset.hubTaskKey || ''}:${card.dataset.hubTaskId || '0'}`;
        card.dataset.hubTaskInstance = inst;
        existingByInstance.set(inst, card);
        if (!activeInstances.has(inst) && !card.classList.contains('is-done')) {
          const fin = finishedByInstance.get(inst) || null;
          trackedReviewTasks.delete(inst);
          markHubTaskCardDone(card, fin);
        }
      }
      for (const task of tasks) {
        const inst = `${String(task.key || '')}:${String(task.id || 0)}`;
        trackReviewTaskInstance(inst);
        const existing = existingByInstance.get(inst);
        if (existing && !existing.classList.contains('is-done')) {
          updateHubTaskCardInPlace(existing, task);
        } else {
          const fresh = buildHubTaskCard(task, csrf, arrowHref);
          if (existing) existing.replaceWith(fresh);
          else list.append(fresh);
        }
      }
      const totalCards = list.children.length;
      list.classList.toggle('is-single', totalCards === 1);
      list.hidden = totalCards === 0;
    }

    if (autoEl) {
      const desiredKeys = new Set(autoQueues.map((q) => String(q.key || '')));
      const existingChips = new Map();
      for (const chip of Array.from(autoEl.querySelectorAll('[data-auto-queue-key]'))) {
        const key = chip.dataset.autoQueueKey || '';
        if (!desiredKeys.has(key)) chip.remove();
        else existingChips.set(key, chip);
      }
      for (const q of autoQueues) {
        const key = String(q.key || '');
        const href = safeInternalPath(q.workbenchUrl);
        const text = q.summaryText || q.label || '';
        const isActive = Number(q.active || 0) > 0;
        const existing = existingChips.get(key);
        if (existing) {
          if (existing.getAttribute('href') !== href) existing.setAttribute('href', href);
          const dot = existing.querySelector('.match-pulse-dot');
          if (dot) dot.hidden = !isActive;
          const txt = existing.querySelector('[data-auto-queue-text]');
          if (txt && txt.textContent !== text) txt.textContent = text;
        } else {
          const a = document.createElement('a');
          a.className = 'review-hub-auto-queue-chip';
          a.href = href;
          a.dataset.autoQueueKey = key;
          const dot = document.createElement('span');
          dot.className = 'match-pulse-dot';
          dot.setAttribute('aria-hidden', 'true');
          dot.hidden = !isActive;
          const txt = document.createElement('span');
          txt.setAttribute('data-auto-queue-text', '');
          txt.textContent = text;
          a.append(dot, txt);
          if (arrowHref) a.append(createSvgIconUse(arrowHref));
          autoEl.append(a);
        }
      }
      autoEl.hidden = autoQueues.length === 0;
    }

    const visibleCards = list ? list.children.length : 0;
    if (summaryEl) {
      const badges = [];
      if (runningCount > 0) {
        const b = document.createElement('span');
        b.className = 'review-hub-sig is-accent';
        b.setAttribute('data-summary-running', '');
        b.textContent = `${runningCount} 项进行中`;
        badges.push(b);
      }
      if (pausedCount > 0) {
        const b = document.createElement('span');
        b.className = 'review-hub-sig is-warn';
        b.setAttribute('data-summary-paused', '');
        b.textContent = `${pausedCount} 项暂停`;
        badges.push(b);
      }
      if (badges.length === 0 && visibleCards > 0) {
        const b = document.createElement('span');
        if (list?.querySelector('.is-failed-finish')) {
          b.className = 'review-hub-sig is-danger';
          b.textContent = '任务已失败';
        } else if (list?.querySelector('.is-warn-finish')) {
          b.className = 'review-hub-sig is-warn';
          b.textContent = '已完成 · 含失败';
        } else {
          b.className = 'review-hub-sig is-ok';
          b.textContent = '任务已结束';
        }
        badges.push(b);
      }
      summaryEl.replaceChildren(...badges);
    }

    panel.hidden = visibleCards === 0 && autoQueues.length === 0;
    panel.querySelector('.review-hub-tasks-hint')?.remove();
    ensureRunCountdown();
  }

  function showReviewHubTasksHint(panel, text) {
    let hint = panel.querySelector('.review-hub-tasks-hint');
    if (!hint) {
      hint = document.createElement('small');
      hint.className = 'review-hub-tasks-hint';
      panel.append(hint);
    }
    hint.textContent = text;
  }

  function scheduleReviewHubPoll(delay) {
    if (reviewHubTasksTimer) { clearTimeout(reviewHubTasksTimer); reviewHubTasksTimer = null; }
    const panel = document.querySelector('[data-review-hub-tasks]');
    if (document.hidden || !panel) {
      reviewHubTasksController?.abort();
      return;
    }
    const waitMs = typeof delay === 'number' ? delay : reviewHubTasksDelay(panel);
    reviewHubTasksTimer = setTimeout(pollReviewHubTasks, waitMs);
  }

  async function pollReviewHubTasks() {
    reviewHubTasksTimer = null;
    reviewHubTasksController?.abort();
    const panel = document.querySelector('[data-review-hub-tasks]');
    if (!panel || document.hidden) return;
    const baseUrl = panel.dataset.activeUrl || '/admin/review/tasks/active.json';
    let url = baseUrl;
    if (trackedReviewTasks.size > 0) {
      const sep = baseUrl.includes('?') ? '&' : '?';
      url = `${baseUrl}${sep}tracked=${encodeURIComponent(Array.from(trackedReviewTasks).slice(0, MAX_TRACKED_REVIEW_TASKS).join(','))}`;
    }
    const controller = new AbortController();
    reviewHubTasksController = controller;
    try {
      const response = await fetch(url, { credentials: 'same-origin', signal: controller.signal });
      if (!response.ok) throw new Error('fetch failed');
      const payload = await response.json();
      if (controller.signal.aborted || !panel.isConnected) return;
      applyReviewHubTasksSnapshot(panel, payload);
      scheduleReviewHubPoll(reviewHubTasksDelay(panel));
    } catch (err) {
      if (controller.signal.aborted || (err && err.name === 'AbortError')) return;
      if (!panel.hidden) showReviewHubTasksHint(panel, '状态更新中断，重试连接中…');
      scheduleReviewHubPoll(8000);
    }
  }

  function initReviewHubTasks() {
    reviewHubTasksController?.abort();
    trackedReviewTasks.clear();
    const panel = document.querySelector('[data-review-hub-tasks]');
    if (!panel) {
      if (reviewHubTasksTimer) { clearTimeout(reviewHubTasksTimer); reviewHubTasksTimer = null; }
      return;
    }
    seedTrackedReviewTasksFromDOM(panel);
    panel.querySelectorAll('[data-run-field="wait"]').forEach(runWaitLine);
    ensureRunCountdown();
    scheduleReviewHubPoll(reviewHubTasksDelay(panel));
  }

  document.addEventListener('click', async (e) => {
    if (!(e.target instanceof Element)) return;
    const stopBtn = e.target.closest('[data-review-hub-tasks] [data-task-action="stop-json"]');
    if (!stopBtn || stopBtn.disabled) return;
    const stopUrl = safeInternalPath(stopBtn.getAttribute('data-stop-url') || '');
    const prevText = stopBtn.textContent;
    stopBtn.dataset.stopping = '1';
    stopBtn.disabled = true;
    stopBtn.textContent = '停止中…';
    try {
      const resp = await fetch(stopUrl, {
        method: 'POST',
        credentials: 'same-origin',
        headers: {
          'Content-Type': 'application/json',
          'X-CSRF-Token': reviewHubCsrfToken(),
        },
        body: '{}',
      });
      if (!resp.ok) throw new Error('stop failed');
      delete stopBtn.dataset.stopping;
      scheduleReviewHubPoll(0);
    } catch (_) {
      delete stopBtn.dataset.stopping;
      stopBtn.disabled = false;
      stopBtn.textContent = prevText;
      const panel = stopBtn.closest('[data-review-hub-tasks]');
      if (panel) showReviewHubTasksHint(panel, '停止请求失败，请稍后重试');
    }
  });

  // Fallback for cached-only avatar preview images whose backing file was
  // cleaned up or resolved between SSR and lazy image fetch.
  document.addEventListener('error', (e) => {
    const img = e.target;
    if (!(img instanceof HTMLImageElement) || !img.hasAttribute('data-avatar-preview-img')) return;
    const pair = img.closest('.review-hub-avatar-pair');
    if (!pair) return;
    const prev = img.previousElementSibling;
    if (prev && prev.classList.contains('review-hub-avatar-arrow')) {
      prev.remove();
      img.remove();
      return;
    }
    const placeholder = document.createElement('span');
    placeholder.className = 'review-hub-avatar-placeholder';
    placeholder.setAttribute('aria-hidden', 'true');
    const iconHref = document.querySelector('[data-review-hub-tasks]')?.dataset.iconArrow?.replace('#icon-arrow-right', '#icon-image') || '';
    if (iconHref) placeholder.append(createSvgIconUse(iconHref));
    img.replaceWith(placeholder);
  }, true);

  document.addEventListener('visibilitychange', () => {
    if (document.hidden) {
      if (reviewHubTasksTimer) { clearTimeout(reviewHubTasksTimer); reviewHubTasksTimer = null; }
      reviewHubTasksController?.abort();
      stopRunCountdown();
    } else if (document.querySelector('[data-review-hub-tasks]')) {
      ensureRunCountdown();
      scheduleReviewHubPoll(0);
    }
  });
  document.addEventListener('032:pjax-applied', initReviewHubTasks);
  initReviewHubTasks();

  // Password input masks custom tokens even when CSS masking is unsupported.
  document.addEventListener('click', (e) => {
    const button = e.target instanceof Element ? e.target.closest('[data-mask-toggle]') : null;
    if (!button) return;
    const input = document.getElementById(button.getAttribute('data-mask-toggle') || '');
    if (!(input instanceof HTMLInputElement)) return;
    const reveal = input.type === 'password';
    input.type = reveal ? 'text' : 'password';
    button.textContent = reveal ? '隐藏' : '显示';
    button.setAttribute('aria-pressed', String(reveal));
  });

  // ------------------------------------------------- custom image upload guard (L6)
  // Multipart upload forms (custom album covers / artist images) reject
  // files over 10MB on the server; stop the submit early with a clear
  // message instead of uploading the whole file first. form.elements
  // includes form=-associated controls, matching the router's ownership rule.
  const CUSTOM_IMAGE_MAX_BYTES = 10 * 1024 * 1024;
  document.addEventListener('submit', (e) => {
    const form = e.target;
    if (!(form instanceof HTMLFormElement) || (form.enctype || '').toLowerCase() !== 'multipart/form-data') return;
    for (const el of Array.from(form.elements)) {
      if (!(el instanceof HTMLInputElement) || el.type !== 'file' || !el.files || !el.files.length) continue;
      if (el.files[0].size <= CUSTOM_IMAGE_MAX_BYTES) continue;
      e.preventDefault();
      const fieldset = el.closest('fieldset');
      let error = fieldset ? fieldset.querySelector('.form-error') : null;
      if (!error) {
        error = document.createElement('p');
        error.className = 'form-error';
        (fieldset || form).append(error);
      }
      error.textContent = '图片不能超过 10MB，请选择更小的文件。';
      el.focus();
      return;
    }
  }, true);
})();

// Delegated events survive PJAX replacement; option names remain plain text.
let creditSearchTimer;
document.addEventListener('input', (event) => {
 const input = event.target.closest('[data-credit-search]'); if (!input) return;
 clearTimeout(creditSearchTimer);
 const picker = input.closest('[data-credit-picker]');
 creditSearchTimer = setTimeout(async () => {
  const role = picker.querySelector('[data-credit-role]').value;
  const query = input.value;
  try {
   const response = await fetch(`/admin/options/artists?role=${role === 'any' ? 'credit' : role}&q=${encodeURIComponent(query)}`);
   const data = await response.json();
   if (!picker.isConnected || input.value !== query || picker.querySelector('[data-credit-role]').value !== role) return;
   const select = picker.querySelector('[data-credit-results]'); select.replaceChildren();
   for (const artist of data || []) { const option = document.createElement('option'); option.value = artist.id; option.textContent = artist.label; select.append(option); }
  } catch (_) { picker.querySelector('[data-credit-results]').replaceChildren(); }
 }, 200);
});
document.addEventListener('change', (event) => {if (event.target.matches('[data-credit-role]')) {const input = event.target.closest('[data-credit-picker]').querySelector('[data-credit-search]');input.dispatchEvent(new Event('input', {bubbles:true}));}});
document.addEventListener('click', (event) => {
 const remove = event.target.closest('[data-credit-remove]'); if (remove) {remove.closest('label').remove();return;}
 const add = event.target.closest('[data-credit-add]'); if (!add) return;
 const picker = add.closest('[data-credit-picker]'); const option = picker.querySelector('[data-credit-results]').selectedOptions[0]; if (!option) return;
 const role = picker.querySelector('[data-credit-role]'); const value = `${role.value}:${option.value}`;
 if (Array.from(picker.querySelectorAll('input[name="credit"]')).some(input => input.value === value)) return;
 const label = document.createElement('label');label.textContent = `${role.selectedOptions[0].textContent}：${option.textContent}`;
 const hidden = document.createElement('input');hidden.type='hidden';hidden.name='credit';hidden.value=value;
 const button = document.createElement('button');button.type='button';button.dataset.creditRemove='';button.textContent='移除';label.append(hidden,button);picker.querySelector('[data-credit-selected]').append(label);
});

// ---------------------------------------------- acoustic analysis status poller
// Polls /admin/audio-analysis/status every 3 s while the analysis page (or the
// dashboard card) is on screen and the tab is visible. All labels are built by
// the server (buildAudioAnalysisView); this only copies them with textContent.
(function () {
  'use strict';
  if (window.__032_audio_analysis_initialized) return;
  window.__032_audio_analysis_initialized = true;
  let timer = null;

  const setLine = (id, text) => {
    const el = document.getElementById(id);
    if (!el) return;
    el.textContent = text || '';
    el.hidden = !text;
  };

  async function refresh() {
    const root = document.getElementById('audio-analysis-status');
    const summary = document.getElementById('aa-summary');
    if (!root && !summary) return;
    try {
      const response = await fetch('/admin/audio-analysis/status', { credentials: 'same-origin' });
      if (!response.ok) return;
      const { view } = await response.json();
      if (summary) summary.textContent = view.summaryText || '';
      if (!root) return;
      root.dataset.tone = view.tone || 'off';
      const state = document.getElementById('aa-state');
      if (state) state.textContent = view.stateLabel || '';
      setLine('aa-state-detail', view.stateDetail);
      const bar = document.getElementById('aa-progress');
      if (bar) bar.style.width = `${Math.max(0, Math.min(100, Number(view.percent) || 0))}%`;
      const progress = document.getElementById('aa-progress-text');
      if (progress) progress.textContent = view.progressText || '';
      setLine('aa-current', view.currentText);
      setLine('aa-eta', view.etaText);
      setLine('aa-calibration', view.calibrationText);
      setLine('aa-failure', view.failureText);
      setLine('aa-last-error', view.lastErrorText);
      setLine('aa-analyzer', view.analyzerText);
    } catch (_) { /* keep the last rendered state; retry on the next tick */ }
  }

  function schedule() {
    if (timer) { clearTimeout(timer); timer = null; }
    if (document.hidden) return;
    if (document.getElementById('audio-analysis-status')) timer = setTimeout(tick, 3000);
    else if (document.getElementById('aa-summary')) timer = setTimeout(tick, 15000);
  }

  async function tick() {
    await refresh();
    schedule();
  }

  document.addEventListener('visibilitychange', () => {
    if (document.hidden) { if (timer) { clearTimeout(timer); timer = null; } } else { tick(); }
  });
  document.addEventListener('032:pjax-applied', () => { schedule(); });
  schedule();
})();


// ---------------------------------------------------- AI tagging status poller
// Same pattern as the acoustic analysis poller: 5 s on the AI tagging page,
// 15 s for the dashboard card; labels come from buildAITaggingView.
(function () {
  'use strict';
  if (window.__032_ai_tagging_initialized) return;
  window.__032_ai_tagging_initialized = true;
  let timer = null;

  const setLine = (id, text) => {
    const el = document.getElementById(id);
    if (!el) return;
    el.textContent = text || '';
    el.hidden = !text;
  };

  async function refresh() {
    const root = document.getElementById('ai-tagging-status');
    const summary = document.getElementById('at-summary');
    if (!root && !summary) return;
    try {
      const response = await fetch('/admin/ai-tagging/status', { credentials: 'same-origin' });
      if (!response.ok) return;
      const { view } = await response.json();
      if (summary) summary.textContent = view.summaryText || '';
      if (!root) return;
      root.dataset.tone = view.tone || 'off';
      const state = document.getElementById('at-state');
      if (state) state.textContent = view.stateLabel || '';
      setLine('at-state-detail', view.stateDetail);
      const bar = document.getElementById('at-progress');
      if (bar) bar.style.width = `${Math.max(0, Math.min(100, Number(view.percent) || 0))}%`;
      const progress = document.getElementById('at-progress-text');
      if (progress) progress.textContent = view.progressText || '';
      setLine('at-current', view.currentText);
      setLine('at-estimate', view.estimateText);
      setLine('at-review', view.reviewText);
      setLine('at-failure', view.failureText);
      setLine('at-sample', view.sampleText);
      setLine('at-last-error', view.lastErrorText);
    } catch (_) { /* keep the last rendered state; retry on the next tick */ }
  }

  function schedule() {
    if (timer) { clearTimeout(timer); timer = null; }
    if (document.hidden) return;
    if (document.getElementById('ai-tagging-status')) timer = setTimeout(tick, 5000);
    else if (document.getElementById('at-summary')) timer = setTimeout(tick, 15000);
  }

  async function tick() {
    await refresh();
    schedule();
  }

  document.addEventListener('visibilitychange', () => {
    if (document.hidden) { if (timer) { clearTimeout(timer); timer = null; } } else { tick(); }
  });
  document.addEventListener('032:pjax-applied', () => { schedule(); });
  schedule();
})();


// -------------------------------------------------- Last.fm & ListenBrainz love sync poller
// The backfill is a long, explicitly started run, so the settings card refreshes
// its progress bar while a run is active (3 s) and falls back to a slow check
// otherwise so a run started in another tab still shows up.
(function () {
  'use strict';
  if (window.__032_lastfm_love_initialized) return;
  window.__032_lastfm_love_initialized = true;

  const setLine = (id, text) => {
    const el = document.getElementById(id);
    if (!el) return;
    el.textContent = text || '';
    el.hidden = !text;
  };

  function setupLovePoller(cfg) {
    let timer = null;

    function render(view) {
      const root = document.getElementById(cfg.rootId);
      if (!root) return;
      root.dataset.loveStatus = String(!!view.enabled);
      const pending = Number(view.pending) || 0;
      const failed = Number(view.failed) || 0;
      const queue = document.getElementById(cfg.prefix + 'love-queue-line');
      if (queue) {
        queue.textContent = pending
          ? `待同步 ${pending} 首${failed ? `（其中 ${failed} 首多次失败，正在放慢重试）` : ''}`
          : '';
        queue.hidden = pending === 0;
      }
      setLine(cfg.prefix + 'love-error-line', view.lastError ? `最近错误${view.lastErrorAt ? `（${view.lastErrorAt}）` : ''}：${view.lastError}` : '');

      const run = view.backfill || {};
      const active = run.state === 'running' || run.state === 'done' || run.state === 'cancelled';
      const bar = document.getElementById(cfg.prefix + 'love-backfill-bar');
      if (bar) bar.style.width = `${Math.max(0, Math.min(100, Number(run.percent) || 0))}%`;
      const wrapper = document.getElementById(cfg.prefix + 'love-backfill-progress');
      if (wrapper) wrapper.hidden = !active;
      const text = document.getElementById(cfg.prefix + 'love-backfill-text');
      if (text) {
        text.hidden = !active;
        if (active) {
          const state = run.state === 'running' ? ' · 进行中' : run.state === 'done' ? ' · 已完成' : ' · 已停止';
          const skippedNoId = Number(run.skippedNoId) || 0;
          const runFailed = Number(run.failed) || 0;
          if (cfg.hasSkippedNoID) {
            text.textContent = `已处理 ${Number(run.processed) || 0} / ${Number(run.total) || 0} 首（${(Number(run.percent) || 0).toFixed(1)}%）`
              + `${skippedNoId ? ` · 无 ID 跳过 ${skippedNoId} 首` : ''}`
              + `${runFailed ? ` · 失败 ${runFailed} 首` : ''}${state}`;
          } else {
            text.textContent = `已同步 ${Number(run.processed) || 0} / ${Number(run.total) || 0} 首（${(Number(run.percent) || 0).toFixed(1)}%）`
              + `${runFailed ? ` · 跳过 ${runFailed} 首` : ''}${state}`;
          }
        }
      }
      setLine(cfg.prefix + 'love-backfill-error', run.lastError);
      if (root.dataset.loveRunning === 'true' && run.state !== 'running') {
        window.location.reload();
        return;
      }
      root.dataset.loveRunning = String(run.state === 'running');
    }

    async function refresh() {
      const root = document.getElementById(cfg.rootId);
      if (!root) return;
      try {
        const response = await fetch(cfg.endpoint, { credentials: 'same-origin' });
        if (!response.ok) return;
        const body = await response.json();
        body.enabled = root.dataset.loveStatus === 'true';
        render(body);
      } catch (_) { /* keep the last rendered state; retry on the next tick */ }
    }

    function schedule() {
      if (timer) { clearTimeout(timer); timer = null; }
      if (document.hidden) return;
      const root = document.getElementById(cfg.rootId);
      if (!root) return;
      timer = setTimeout(tick, root.dataset.loveRunning === 'true' ? 3000 : 20000);
    }

    async function tick() {
      await refresh();
      schedule();
    }

    document.addEventListener('visibilitychange', () => {
      if (document.hidden) { if (timer) { clearTimeout(timer); timer = null; } } else { tick(); }
    });
    document.addEventListener('032:pjax-applied', () => { tick(); });
    schedule();
  }

  setupLovePoller({ rootId: 'lastfm-love', endpoint: '/admin/settings/lastfm-scrobble/love-status', prefix: '', hasSkippedNoID: false });
  setupLovePoller({ rootId: 'listenbrainz-love', endpoint: '/admin/settings/listenbrainz/love-status', prefix: 'lb-', hasSkippedNoID: true });
})();

// 大文件快照必须走 fetch + CSRF 头，不能由服务器预解析 multipart 表单。
document.addEventListener('submit', async (event) => {
  const form = event.target.closest('[data-backup-upload]');
  if (!form) return;
  event.preventDefault();
  const button = form.querySelector('button');
  const status = form.querySelector('[data-backup-upload-status]');
  button.disabled = true;
  status.textContent = '正在上传并校验，请勿关闭页面…';
  try {
    const response = await fetch(form.action, {
      method: 'POST', body: new FormData(form),
      headers: { 'X-CSRF-Token': document.querySelector('meta[name="csrf-token"]').content },
    });
    const body = await response.text();
    if (!response.ok) throw new Error(body);
    location.assign(JSON.parse(body).location);
  } catch (error) {
    status.textContent = `上传失败：${error.message}`;
    button.disabled = false;
  }
});

// 等待优雅停机后轮询健康接口；无守护进程时页面保留手动启动提示。
(() => {
  function pollRestart() {
    if (!document.querySelector('[data-backup-restarting]')) return;
    setTimeout(async function check() {
      try {
        const response = await fetch('/api/v1/health', { cache: 'no-store' });
        if (response.ok) { location.href = '/admin/backups'; return; }
        if (response.status === 503 && (await response.text()).trim() === 'manual recovery required') { location.href = '/'; return; }
      } catch (_) { /* 重启期间连接中断是预期行为。 */ }
      setTimeout(check, 1500);
    }, 3000);
  }
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', pollRestart);
  else pollRestart();
  document.addEventListener('032:pjax-applied', pollRestart);
})();

// Chinese artist alias completion: update state without replacing review forms
// or discarding an in-progress manual edit. Full results refresh explicitly.
(function () {
  'use strict';
  if (window.__032_artist_aliases_initialized) return;
  window.__032_artist_aliases_initialized = true;
  let timer = null;
  let busy = false;
  async function tick() {
    if (timer) clearTimeout(timer);
    timer = null;
    const state = document.getElementById('alias-worker-state');
    if (!state || document.hidden || busy) return;
    busy = true;
    try {
      const response = await fetch('/admin/artist-aliases/status', { credentials: 'same-origin' });
      if (response.ok && document.getElementById('alias-worker-state') === state) {
        const { settings, stats, detail } = await response.json();
        state.textContent = !settings.enabled ? '尚未开启' : (settings.paused ? '已暂停 · ' : '') + (detail || '等待后台任务');
        document.getElementById('alias-worker-progress').textContent = `待处理 ${stats.Queued} · 处理中 ${stats.Running} · 已处理中文名 ${stats.Filled} · 待审核 ${stats.Pending} · 未找到 ${stats.Missing} · 失败 ${stats.Failed}`;
        document.getElementById('alias-worker-usage').textContent = `累计搜索 ${stats.Searches} 次 · 网页读取 ${stats.Fetches} 次 · 模型调用 ${stats.Models} 次（含失败尝试）`;
      }
    } catch (_) { /* Preserve rendered data; the refresh control remains usable. */ }
    finally { busy = false; }
    if (!document.hidden && document.getElementById('alias-worker-state')) timer = setTimeout(tick, 5000);
  }
  document.addEventListener('032:pjax-applied', tick);
  document.addEventListener('visibilitychange', tick);
  tick();

  function formatWebCandidateSource(source, sourceHost) {
    const labels = {
      ai_web: '联网搜索',
      deezer: 'Deezer',
      bangumi: 'Bangumi',
      wikipedia: 'Wikipedia',
      musicbrainz: 'MusicBrainz',
      lastfm: 'Last.fm',
    };
    const base = labels[String(source || '').toLowerCase()] || (source || '候选来源');
    return sourceHost ? `${base} · ${sourceHost}` : base;
  }

  function formatWebCandidateConfidence(conf) {
    switch (String(conf || '').toLowerCase()) {
      case 'high': return '高置信';
      case 'medium': return '中置信';
      case 'low': return '低置信';
      default: return conf || '中置信';
    }
  }

  document.addEventListener('click', async (event) => {
    const btn = event.target.closest('[data-artist-image-web-search]');
    if (!btn) return;
    const artistId = btn.dataset.artistId;
    const form = document.getElementById('artist-image-approve-form');
    const csrf = form?.elements.namedItem('csrfToken')?.value;
    const box = btn.closest('fieldset')?.querySelector('[data-artist-image-web-result]');
    if (!artistId || !box || !form || !csrf) return;
    btn.disabled = true;
    box.textContent = '正在多源检索并核验候选头像...';
    try {
      const body = new URLSearchParams({ csrfToken: csrf });
      const resp = await fetch(`/admin/artists/${encodeURIComponent(artistId)}/image/web-search`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
        body,
      });
      if (!resp.ok) {
        const plain = /^text\/plain/i.test(resp.headers.get('Content-Type') || '');
        const errDetail = plain ? (await resp.text()).trim() : '';
        box.textContent = errDetail || '联网搜索失败，请检查 AI 与联网搜索配置。';
        return;
      }
      const data = await resp.json();
      let items = Array.isArray(data.candidates) ? data.candidates.filter(c => c && c.previewUrl && c.adoptUrl) : [];
      // Backward compatibility for single-candidate payloads.
      if (items.length === 0 && data.found && data.candidate && data.candidate.ID) {
        const legacy = data.candidate;
        const candidatePath = `/admin/matches/images/candidates/${encodeURIComponent(legacy.ID)}`;
        items = [{
          previewUrl: `${candidatePath}/preview`,
          adoptUrl: `${candidatePath}/approve`,
          source: legacy.Source || 'ai_web',
          confidence: legacy.Confidence || 'medium',
          width: legacy.Width || 0,
          height: legacy.Height || 0,
          reason: legacy.Reason || '',
        }];
      }
      if (!data.found || items.length === 0) {
        box.replaceChildren();
        const diag = document.createElement('div');
        diag.className = 'artist-image-web-diag';
        diag.dataset.stage = data.diagnostic?.stage || 'not_found';
        diag.textContent = data.diagnostic?.message || '未找到符合身份锚点与画质要求的候选头像。';
        box.appendChild(diag);
        return;
      }
      box.replaceChildren();
      const grid = document.createElement('div');
      grid.className = 'artist-image-web-grid';
      items.forEach((c) => {
        const card = document.createElement('article');
        card.className = 'artist-image-web-card';

        const head = document.createElement('div');
        head.className = 'artist-image-web-card-head';
        const img = document.createElement('img');
        img.src = c.previewUrl;
        img.alt = '候选头像';
        img.className = 'artist-image-web-thumb';

        const meta = document.createElement('div');
        meta.className = 'artist-image-web-meta';
        const badgeRow = document.createElement('div');
        badgeRow.className = 'artist-image-web-badges';
        const confEl = document.createElement('span');
        confEl.className = 'artist-image-web-badge';
        confEl.textContent = formatWebCandidateConfidence(c.confidence);
        const dimEl = document.createElement('span');
        dimEl.className = 'artist-image-web-dim';
        dimEl.textContent = `${c.width || 0}×${c.height || 0}`;
        badgeRow.append(confEl, dimEl);

        const srcEl = document.createElement('div');
        srcEl.className = 'artist-image-web-source';
        srcEl.textContent = formatWebCandidateSource(c.source, c.sourceHost);
        meta.append(badgeRow, srcEl);
        head.append(img, meta);
        card.appendChild(head);

        if (c.reason) {
          const reasonEl = document.createElement('p');
          reasonEl.className = 'artist-image-web-reason';
          reasonEl.textContent = c.reason;
          card.appendChild(reasonEl);
        }

        const approveBtn = document.createElement('button');
        approveBtn.type = 'submit';
        approveBtn.className = 'secondary-button artist-image-web-adopt';
        approveBtn.setAttribute('form', form.id);
        approveBtn.setAttribute('formaction', c.adoptUrl);
        approveBtn.textContent = '采纳为头像';
        card.appendChild(approveBtn);

        grid.appendChild(card);
      });
      box.appendChild(grid);
    } catch (_) {
      box.textContent = '联网搜索请求出错，请稍后重试。';
    } finally {
      btn.disabled = false;
    }
  });

})();

// ----------------------------------------- Artist Match Workbench (/admin/matches)
// Tab switching (client-side instant switch with URL ?tab= sync), AI/conflict
// filter chips on the current review page, inline 2-step confirmation for high-
// impact actions (reject-all / identity-conflict merge), and dialog backdrop close.
(function () {
  'use strict';
  if (window.__032_match_workbench_initialized) return;
  window.__032_match_workbench_initialized = true;

  const VALID_MATCH_FILTERS = new Set(['all', 'accept', 'reject', 'uncertain', 'conflict']);

  function syncMatchReturnInputs(root, tab) {
    const baseUrl = new URL(window.location.href);
    baseUrl.searchParams.delete('notice');
    root.querySelectorAll('[data-match-return-to]').forEach((input) => {
      const fixedTab = input.getAttribute('data-match-return-to') || tab;
      const retUrl = new URL(baseUrl.href);
      if (fixedTab !== 'identity') retUrl.searchParams.delete('ai');
      if (fixedTab !== 'avatars') retUrl.searchParams.delete('filter');
      if (fixedTab === 'identity' && !retUrl.searchParams.has('runsPage') && !retUrl.searchParams.has('creditsPage')) {
        retUrl.searchParams.delete('tab');
      } else {
        retUrl.searchParams.set('tab', fixedTab);
      }
      input.value = retUrl.pathname + retUrl.search;
    });
  }

  function setMatchTab(root, tab, syncUrl) {
    if (!root || !tab) return;
    const prevTab = root.dataset.activeTab || 'identity';
    const avatarRoot = root.querySelector('[data-avatar-workbench]');
    // If returning to a tab whose current DOM only contains a server-filtered
    // subset (e.g. >30 avatars or server-filtered identity) after clearing the
    // URL filter on tab switch, reload the unfiltered tab cleanly via PJAX.
    if (syncUrl && prevTab !== tab && (
      (tab === 'identity' && root.dataset.serverFiltered === '1') ||
      (tab === 'avatars' && avatarRoot && avatarRoot.dataset.avatarServerFiltered === '1')
    )) {
      const url = new URL(window.location.href);
      url.searchParams.delete('notice');
      url.searchParams.delete('ai');
      url.searchParams.delete('filter');
      url.searchParams.delete('page');
      url.searchParams.set('tab', tab);
      if (typeof window.__032BrowseNavigate === 'function') {
        window.__032BrowseNavigate(url.href, false);
      } else {
        window.location.assign(url.href);
      }
      return;
    }
    root.dataset.activeTab = tab;
    root.querySelectorAll('.match-tabs [data-match-tab]').forEach((btn) => {
      const on = btn.getAttribute('data-match-tab') === tab;
      btn.classList.toggle('active', on);
      btn.setAttribute('aria-selected', String(on));
    });
    root.querySelectorAll('[data-match-panel]').forEach((panel) => {
      panel.hidden = panel.getAttribute('data-match-panel') !== tab;
    });
    if (syncUrl && window.history && window.history.replaceState) {
      const url = new URL(window.location.href);
      url.searchParams.delete('notice');
      if (tab !== 'identity') url.searchParams.delete('ai');
      if (tab !== 'avatars') url.searchParams.delete('filter');
      if (tab === 'identity' && !url.searchParams.has('runsPage') && !url.searchParams.has('creditsPage')) {
        url.searchParams.delete('tab');
      } else {
        url.searchParams.set('tab', tab);
      }
      window.history.replaceState(window.history.state, '', url.href);
    }
    if (syncUrl && prevTab === 'identity' && tab !== 'identity' && root.dataset.serverFiltered !== '1') {
      applyMatchFilter(root, 'all', false);
    }
    if (syncUrl && prevTab === 'avatars' && tab !== 'avatars' && (!avatarRoot || avatarRoot.dataset.avatarServerFiltered !== '1')) {
      document.dispatchEvent(new CustomEvent('032:avatar-filter-reset'));
    }
    syncMatchReturnInputs(root, tab);
  }

  function applyMatchFilter(root, rawFilter, syncUrl) {
    if (!root) return;
    const filter = VALID_MATCH_FILTERS.has(rawFilter) ? rawFilter : 'all';
    const cards = Array.from(root.querySelectorAll('[data-match-card]'));
    const serverFiltered = root.dataset.serverFiltered === '1';
    const totalUnfiltered = Number(root.dataset.totalUnfiltered || cards.length);
    if (syncUrl && (serverFiltered || totalUnfiltered > cards.length)) {
      const url = new URL(window.location.href);
      url.searchParams.delete('notice');
      url.searchParams.set('tab', 'identity');
      url.searchParams.delete('page');
      if (filter === 'all') url.searchParams.delete('ai');
      else url.searchParams.set('ai', filter);
      if (typeof window.__032BrowseNavigate === 'function') {
        window.__032BrowseNavigate(url.href, false);
      } else {
        window.location.assign(url.href);
      }
      return;
    }
    let visible = 0;
    cards.forEach((card) => {
      const bucket = card.getAttribute('data-ai-bucket') || 'uncertain';
      const conflict = card.getAttribute('data-has-conflict') === '1';
      const match = filter === 'all' || (filter === 'conflict' ? conflict : bucket === filter);
      card.hidden = !match;
      if (match) visible += 1;
    });
    root.querySelectorAll('[data-match-ai-filter]').forEach((chip) => {
      const on = chip.getAttribute('data-match-ai-filter') === filter;
      chip.classList.toggle('active', on);
      chip.setAttribute('aria-pressed', String(on));
    });
    const clearBtn = root.querySelector('[data-match-filter-clear]');
    if (clearBtn) clearBtn.hidden = filter === 'all';
    const empty = root.querySelector('[data-match-filter-empty]');
    if (empty) empty.hidden = cards.length === 0 || visible > 0;
    const summary = root.querySelector('[data-match-filter-summary]');
    if (summary && !serverFiltered) {
      if (!summary.dataset.defaultText) summary.dataset.defaultText = summary.textContent;
      summary.textContent = filter === 'all'
        ? summary.dataset.defaultText
        : `当前筛选显示 ${visible} / 本页 ${cards.length} 位`;
    }
    if (syncUrl && window.history && window.history.replaceState) {
      const url = new URL(window.location.href);
      url.searchParams.delete('notice');
      if (filter === 'all') url.searchParams.delete('ai');
      else url.searchParams.set('ai', filter);
      window.history.replaceState(window.history.state, '', url.href);
      syncMatchReturnInputs(root, root.dataset.activeTab || 'identity');
    }
  }

  function initMatchWorkbench() {
    const root = document.querySelector('[data-match-workbench]');
    if (!root) return;
    const urlAi = (new URLSearchParams(window.location.search).get('ai') || '').trim();
    const initial = VALID_MATCH_FILTERS.has(urlAi)
      ? urlAi
      : (VALID_MATCH_FILTERS.has(root.dataset.initialAiFilter || '') ? root.dataset.initialAiFilter : 'all');
    applyMatchFilter(root, initial, false);
  }

  function disarmInlineConfirm(form) {
    if (!form) return;
    const btn = form.querySelector('button[data-confirm-armed="1"]');
    if (btn) {
      btn.removeAttribute('data-confirm-armed');
      if (btn.dataset.originalLabel) btn.textContent = btn.dataset.originalLabel;
    }
    form.querySelector('.match-inline-confirm-cancel')?.remove();
  }

  document.addEventListener('click', (e) => {
    if (!(e.target instanceof Element)) return;
    const root = document.querySelector('[data-match-workbench]');

    // Tab switch (both tab buttons and cross-tab jump buttons)
    const tabTrigger = e.target.closest('[data-match-tab]');
    if (tabTrigger && root && root.contains(tabTrigger)) {
      const targetTab = tabTrigger.getAttribute('data-match-tab');
      if (targetTab) setMatchTab(root, targetTab, true);
      return;
    }

    // AI / conflict filter chips
    const chip = e.target.closest('[data-match-ai-filter]');
    if (chip && root && root.contains(chip)) {
      applyMatchFilter(root, chip.getAttribute('data-match-ai-filter') || 'all', true);
      return;
    }
    if (e.target.closest('[data-match-filter-clear]') && root) {
      applyMatchFilter(root, 'all', true);
      return;
    }

    // Inline 2-step confirmation cancel
    const cancelBtn = e.target.closest('.match-inline-confirm-cancel');
    if (cancelBtn) {
      disarmInlineConfirm(cancelBtn.closest('form'));
      return;
    }

    // Inline 2-step confirmation first click arms; second click lets form submit
    const confirmBtn = e.target.closest('button[data-inline-confirm]');
    if (confirmBtn) {
      const form = confirmBtn.closest('form');
      if (confirmBtn.getAttribute('data-confirm-armed') !== '1') {
        e.preventDefault();
        // Disarm any other open confirmations on the page
        document.querySelectorAll('.match-inline-confirm-form').forEach((other) => {
          if (other !== form) disarmInlineConfirm(other);
        });
        confirmBtn.dataset.originalLabel = confirmBtn.textContent;
        confirmBtn.textContent = confirmBtn.getAttribute('data-inline-confirm') || '确认操作';
        confirmBtn.setAttribute('data-confirm-armed', '1');
        const cancel = document.createElement('button');
        cancel.type = 'button';
        cancel.className = 'match-inline-confirm-cancel compact-button';
        cancel.textContent = '取消';
        confirmBtn.after(cancel);
        return;
      }
    }

    // Credit split inline editor toggle / cancel
    const editToggle = e.target.closest('[data-credit-edit-toggle]');
    if (editToggle && root && root.contains(editToggle)) {
      const id = editToggle.getAttribute('data-credit-edit-toggle');
      const form = root.querySelector(`[data-credit-edit-form="${id}"]`);
      if (form) {
        form.hidden = !form.hidden;
        if (!form.hidden) form.querySelector('input[name="parts"]')?.focus();
      }
      return;
    }
    const editCancel = e.target.closest('[data-credit-edit-cancel]');
    if (editCancel && root && root.contains(editCancel)) {
      const id = editCancel.getAttribute('data-credit-edit-cancel');
      const form = root.querySelector(`[data-credit-edit-form="${id}"]`);
      if (form) form.hidden = true;
      return;
    }

    // Close settings dialog when clicking the backdrop
    if (e.target instanceof HTMLDialogElement && e.target.classList.contains('match-settings-dialog')) {
      e.target.close();
    }
  });

  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') {
      document.querySelectorAll('.match-inline-confirm-form').forEach(disarmInlineConfirm);
    }
  });
  document.addEventListener('032:pjax-applied', initMatchWorkbench);
  initMatchWorkbench();
})();

// ----------------------------------------- Pending Avatars Multi-Select & Async Search Queue
// Manages client-side status filtering, multi-select batch keep/clear/search,
// and live 2-second polling of /admin/matches/images/search-queue.json without
// disturbing active checkbox selections. All DOM updates use textContent and
// explicit element construction (zero innerHTML).
(function () {
  'use strict';
  if (window.__032_avatar_queue_initialized) return;
  window.__032_avatar_queue_initialized = true;

  const SVG_NS = 'http://www.w3.org/2000/svg';
  const selectedIds = new Set();
  let activeFilter = 'all';
  let searchQuery = '';
  let pollTimer = null;
  let pollController = null;
  let lastQueueSnapshot = null;
  let lastSelectionKey = '';

  function workbench() {
    return document.querySelector('[data-avatar-workbench]');
  }

  function csrfToken(root) {
    return root?.dataset.csrfToken || document.querySelector('meta[name="csrf-token"]')?.content || '';
  }

  function iconUse(root, iconId, extraClass) {
    const svg = document.createElementNS(SVG_NS, 'svg');
    svg.setAttribute('class', extraClass ? `icon ${extraClass}` : 'icon');
    svg.setAttribute('aria-hidden', 'true');
    const use = document.createElementNS(SVG_NS, 'use');
    const base = root?.dataset.iconsHref || '/admin/assets/icons.svg';
    use.setAttribute('href', `${base}#${iconId}`);
    svg.appendChild(use);
    return svg;
  }

  function reloadMatchesPage() {
    if (typeof window.__032BrowseNavigate === 'function') {
      window.__032BrowseNavigate(window.location.href, true);
    } else {
      window.location.reload();
    }
  }

  function showAvatarNotice(message) {
    if (!message) return;
    let toast = document.querySelector('.client-toast[data-avatar-toast]');
    if (!toast) {
      toast = document.createElement('div');
      toast.className = 'client-toast';
      toast.setAttribute('data-avatar-toast', '1');
      toast.setAttribute('role', 'status');
      document.body.appendChild(toast);
    }
    toast.textContent = message;
    toast.hidden = false;
    clearTimeout(toast.__timer);
    toast.__timer = setTimeout(() => { toast.hidden = true; }, 2800);
  }

  function allCards(root) {
    return Array.from(root.querySelectorAll('[data-avatar-card]'));
  }

  function isCardSelectable(card) {
    if (card.dataset.candidateKind !== 'audit_review') return false;
    const st = card.dataset.searchState || 'idle';
    return st !== 'queued' && st !== 'running' && st !== 'found';
  }

  function cardMatchesFilter(card) {
    if (searchQuery) {
      const name = (card.dataset.artistName || '').toLowerCase();
      if (!name.includes(searchQuery)) return false;
    }
    const kind = card.dataset.candidateKind || 'replacement';
    const st = card.dataset.searchState || 'idle';
    switch (activeFilter) {
      case 'unsearched':
        return kind === 'audit_review' && st === 'idle';
      case 'queued':
        return kind === 'audit_review' && (st === 'queued' || st === 'running');
      case 'not_found':
        return kind === 'audit_review' && (st === 'not_found_auto' || st === 'not_found_manual');
      case 'replacement':
        return kind === 'replacement' || st === 'found';
      case 'failed':
        return kind === 'audit_review' && st === 'failed';
      default:
        return true;
    }
  }

  function updateFilterAndToolbar(root) {
    if (!root) return;
    const cards = allCards(root);
    const counts = { all: cards.length, unsearched: 0, queued: 0, not_found: 0, replacement: 0, failed: 0 };
    let visibleCount = 0;
    const visibleSelectable = [];

    for (const card of cards) {
      const kind = card.dataset.candidateKind || 'replacement';
      const st = card.dataset.searchState || 'idle';
      if (kind === 'replacement' || st === 'found') counts.replacement += 1;
      else if (st === 'idle') counts.unsearched += 1;
      else if (st === 'queued' || st === 'running') counts.queued += 1;
      else if (st === 'not_found_auto' || st === 'not_found_manual') counts.not_found += 1;
      else if (st === 'failed') counts.failed += 1;

      const visible = cardMatchesFilter(card);
      card.hidden = !visible;
      if (visible) {
        visibleCount += 1;
        if (isCardSelectable(card)) visibleSelectable.push(card);
      }

      const id = card.dataset.candidateId;
      if (!isCardSelectable(card) && selectedIds.has(id)) {
        selectedIds.delete(id);
      }
      const selected = selectedIds.has(id);
      card.classList.toggle('is-selected', selected);
      const cb = card.querySelector('[data-avatar-select]');
      if (cb instanceof HTMLInputElement) {
        cb.disabled = !isCardSelectable(card);
        cb.checked = selected;
      }
      const checkWrap = card.querySelector('[data-avatar-check-wrap]');
      if (checkWrap) checkWrap.classList.toggle('is-disabled', !isCardSelectable(card));
      const checkText = card.querySelector('[data-avatar-check-text]');
      if (checkText) {
        if (!isCardSelectable(card)) {
          checkText.textContent = st === 'found' ? '已找到新图' : '队列锁定';
        } else {
          checkText.textContent = selected ? '已选择' : '选择';
        }
      }
    }

    for (const [key, val] of Object.entries(counts)) {
      const el = root.querySelector(`[data-avatar-count="${key}"]`);
      if (el) el.textContent = String(val);
    }
    root.querySelectorAll('[data-avatar-filter]').forEach((chip) => {
      const on = chip.dataset.avatarFilter === activeFilter;
      chip.classList.toggle('active', on);
      chip.setAttribute('aria-selected', String(on));
    });
    const empty = root.querySelector('[data-avatar-filter-empty]');
    if (empty) empty.hidden = cards.length === 0 || visibleCount > 0;

    const unsearchedBtnCount = root.querySelector('[data-avatar-unsearched-btn-count]');
    if (unsearchedBtnCount) unsearchedBtnCount.textContent = String(counts.unsearched);

    // Prune selections for cards no longer in DOM
    const existingIds = new Set(cards.map((c) => c.dataset.candidateId));
    for (const id of Array.from(selectedIds)) {
      if (!existingIds.has(id)) selectedIds.delete(id);
    }

    const totalSelected = selectedIds.size;
    const visibleSelected = visibleSelectable.filter((c) => selectedIds.has(c.dataset.candidateId)).length;
    const master = root.querySelector('[data-avatar-select-master]');
    if (master instanceof HTMLInputElement) {
      master.disabled = visibleSelectable.length === 0;
      master.checked = visibleSelectable.length > 0 && visibleSelected === visibleSelectable.length;
      master.indeterminate = visibleSelected > 0 && visibleSelected < visibleSelectable.length;
    }
    const selLabel = root.querySelector('[data-avatar-selected-label]');
    if (selLabel) selLabel.textContent = `已选 ${totalSelected} 项`;
    const clearSelBtn = root.querySelector('[data-avatar-select-clear]');
    if (clearSelBtn) clearSelBtn.hidden = totalSelected === 0;

    const selUnsearchedBtn = root.querySelector('[data-avatar-select-unsearched]');
    if (selUnsearchedBtn) {
      const visibleUnsearched = visibleSelectable.filter((c) => (c.dataset.searchState || 'idle') === 'idle').length;
      selUnsearchedBtn.disabled = visibleUnsearched === 0;
    }
    const selAllBtn = root.querySelector('[data-avatar-select-all]');
    if (selAllBtn) selAllBtn.disabled = visibleSelectable.length === 0;

    const queueRunning = lastQueueSnapshot?.status === 'running';
    const batchSearchBtn = root.querySelector('[data-avatar-batch-search]');
    const batchSearchLabel = root.querySelector('[data-avatar-batch-search-label]');
    if (batchSearchBtn) batchSearchBtn.disabled = totalSelected === 0;
    if (batchSearchLabel) {
      batchSearchLabel.textContent = totalSelected > 0
        ? (queueRunning ? `追加到找图队列 (${totalSelected})` : `加入联网找图队列 (${totalSelected})`)
        : '加入联网找图队列';
    }

    const selList = Array.from(selectedIds);
    const selValue = selList.join(',');
    const selKey = selList.slice().sort().join(',');
    const selectionChanged = selKey !== lastSelectionKey;
    lastSelectionKey = selKey;

    root.querySelectorAll('form[data-avatar-batch-form] input[name="candidateIds"]').forEach((input) => {
      if (input instanceof HTMLInputElement) input.value = selValue;
    });

    const batchKeepBtn = root.querySelector('[data-avatar-batch-keep]');
    if (batchKeepBtn) {
      batchKeepBtn.disabled = totalSelected === 0;
      batchKeepBtn.textContent = totalSelected > 0 ? `批量保留原图 (${totalSelected})` : '批量保留原图';
    }
    const batchClearBtn = root.querySelector('[data-avatar-batch-clear]');
    if (batchClearBtn) {
      const baseLabel = totalSelected > 0 ? `批量清空头像 (${totalSelected})` : '批量清空头像';
      batchClearBtn.disabled = totalSelected === 0;
      batchClearBtn.setAttribute('data-inline-confirm', `确认清空 ${totalSelected} 位头像`);
      batchClearBtn.dataset.originalLabel = baseLabel;
      const armed = batchClearBtn.getAttribute('data-confirm-armed') === '1';
      if (armed && (totalSelected === 0 || selectionChanged)) {
        batchClearBtn.removeAttribute('data-confirm-armed');
        batchClearBtn.closest('form')?.querySelector('.match-inline-confirm-cancel')?.remove();
        batchClearBtn.textContent = baseLabel;
      } else if (!armed) {
        batchClearBtn.textContent = baseLabel;
      }
    }
  }

  function renderCardVisualState(root, card, state, queuePos, note) {
    if (card.dataset.candidateKind !== 'audit_review') return;
    card.dataset.searchState = state;
    card.classList.toggle('is-queued', state === 'queued');
    card.classList.toggle('is-running', state === 'running');
    card.classList.toggle('is-replacement', state === 'found');

    const badgeSlot = card.querySelector('[data-avatar-badge-slot]');
    if (badgeSlot) {
      badgeSlot.replaceChildren();
      if (state === 'running') {
        const badge = document.createElement('span');
        badge.className = 'avatar-status-badge badge-running';
        badge.title = '正在联网检索并由 AI 校验新头像';
        badge.append(iconUse(root, 'icon-spinner', 'is-spinning'), document.createTextNode(' 搜图中'));
        badgeSlot.appendChild(badge);
      } else if (state === 'queued') {
        const badge = document.createElement('span');
        badge.className = 'avatar-status-badge badge-queued';
        badge.title = `已加入手动联网找图队列，当前排队第 ${queuePos} 位`;
        badge.append(iconUse(root, 'icon-history'), document.createTextNode(` 排队中 #${queuePos}`));
        const rmBtn = document.createElement('button');
        rmBtn.type = 'button';
        rmBtn.className = 'avatar-badge-rm';
        rmBtn.setAttribute('data-avatar-dequeue', card.dataset.candidateId);
        rmBtn.setAttribute('aria-label', '移出队列');
        rmBtn.title = '移出队列';
        rmBtn.appendChild(iconUse(root, 'icon-close'));
        badge.appendChild(rmBtn);
        badgeSlot.appendChild(badge);
      } else if (state === 'not_found_auto') {
        const badge = document.createElement('span');
        badge.className = 'avatar-status-badge badge-not-found-auto';
        badge.title = note || '全量审查已自动联网找图，未找到合适新图';
        badge.append(iconUse(root, 'icon-search-off'), document.createTextNode(' 自动已搜无果'));
        badgeSlot.appendChild(badge);
      } else if (state === 'not_found_manual') {
        const badge = document.createElement('span');
        badge.className = 'avatar-status-badge badge-not-found-manual';
        badge.title = note || '手动联网找图未找到更合适的候选头像';
        badge.append(iconUse(root, 'icon-search-off'), document.createTextNode(' 手动已搜无果'));
        badgeSlot.appendChild(badge);
      } else if (state === 'failed') {
        const badge = document.createElement('span');
        badge.className = 'avatar-status-badge badge-failed';
        badge.title = note || '联网搜图失败，可重试';
        badge.append(iconUse(root, 'icon-alert-circle'), document.createTextNode(' 搜图失败'));
        badgeSlot.appendChild(badge);
      } else if (state === 'found') {
        const badge = document.createElement('span');
        badge.className = 'avatar-status-badge badge-found';
        badge.title = '已找到新候选头像，刷新查看对比';
        badge.append(iconUse(root, 'icon-sparkle'), document.createTextNode(' 已找到新图'));
        badgeSlot.appendChild(badge);
      }
    }

    const noteSlot = card.querySelector('[data-avatar-note-slot]');
    if (noteSlot) {
      noteSlot.replaceChildren();
      if (state === 'not_found_manual' || state === 'not_found_auto' || state === 'failed') {
        const box = document.createElement('div');
        box.className = 'avatar-search-note' + (state === 'not_found_manual' ? ' is-warning' : state === 'failed' ? ' is-danger' : '');
        const span = document.createElement('span');
        span.textContent = note || (state === 'failed' ? '联网搜图失败，可点击重试' : state === 'not_found_auto' ? '全量审查已自动联网找图，未找到合适新图' : '手动联网找图未找到更合适的候选头像');
        box.append(iconUse(root, state === 'failed' ? 'icon-alert-circle' : 'icon-search-off'), span);
        noteSlot.appendChild(box);
      }
    }

    const keepBtn = card.querySelector('[data-avatar-keep-btn]');
    const clearBtn = card.querySelector('[data-avatar-clear-btn]');
    if (keepBtn) keepBtn.disabled = state === 'running' || state === 'found';
    if (clearBtn) clearBtn.disabled = state === 'running' || state === 'found';

    const searchBtn = card.querySelector('[data-avatar-search-btn]');
    if (searchBtn) {
      searchBtn.removeAttribute('data-avatar-dequeue');
      searchBtn.removeAttribute('data-aq-refresh');
      searchBtn.replaceChildren();
      if (state === 'running') {
        searchBtn.type = 'button';
        searchBtn.className = 'primary-button compact-button';
        searchBtn.disabled = true;
        searchBtn.append(iconUse(root, 'icon-spinner', 'is-spinning'), document.createTextNode(' 搜图中…'));
      } else if (state === 'queued') {
        searchBtn.type = 'button';
        searchBtn.className = 'secondary-button compact-button';
        searchBtn.disabled = false;
        searchBtn.setAttribute('data-avatar-dequeue', card.dataset.candidateId);
        searchBtn.append(iconUse(root, 'icon-history'), document.createTextNode(` 移出队列 (#${queuePos})`));
      } else if (state === 'found') {
        searchBtn.type = 'button';
        searchBtn.className = 'primary-button compact-button';
        searchBtn.disabled = false;
        searchBtn.setAttribute('data-aq-refresh', '1');
        searchBtn.append(iconUse(root, 'icon-sparkle'), document.createTextNode(' 查看新旧对比'));
      } else if (state === 'not_found_auto' || state === 'not_found_manual' || state === 'failed') {
        searchBtn.type = 'submit';
        searchBtn.className = 'secondary-button compact-button';
        searchBtn.disabled = false;
        searchBtn.append(iconUse(root, 'icon-refresh'), document.createTextNode(' 重新搜图'));
      } else {
        searchBtn.type = 'submit';
        searchBtn.className = 'primary-button compact-button';
        searchBtn.disabled = false;
        searchBtn.textContent = '联网找新图';
      }
    }
  }

  function applyQueueSnapshot(root, snap) {
    if (!root || !snap) return;
    lastQueueSnapshot = snap;
    const strip = root.querySelector('[data-avatar-queue-strip]');
    const status = snap.status || 'idle';
    if (strip) {
      strip.hidden = status === 'idle' || status === '';
      strip.dataset.queueStatus = status;
      strip.classList.toggle('is-done', status === 'completed');
      strip.classList.toggle('is-stopped', status === 'stopped');

      const dot = strip.querySelector('[data-aq-dot]');
      if (dot) {
        dot.className = 'avatar-queue-dot' + (status === 'running' ? ' is-pulsing' : status === 'completed' ? ' is-done' : status === 'stopped' ? ' is-stopped' : '');
      }
      const stEl = strip.querySelector('[data-aq-status]');
      if (stEl) {
        stEl.className = 'run-status ' + (status === 'running' ? 'status-running' : status === 'completed' ? 'status-completed' : 'status-paused');
        stEl.textContent = status === 'running' ? '进行中' : status === 'completed' ? '已完成' : status === 'stopped' ? '已停止' : '空闲';
      }
      const prog = strip.querySelector('[data-aq-progress]');
      if (prog) {
        const pct = snap.total > 0 ? Math.min(100, Math.round((snap.completed / snap.total) * 100)) : 0;
        prog.style.width = `${pct}%`;
      }
      const countsEl = strip.querySelector('[data-aq-counts]');
      if (countsEl) {
        const waitPart = snap.waiting > 0 ? ` · 排队中 ${snap.waiting}` : '';
        countsEl.textContent = `进度 ${snap.completed} / ${snap.total}${waitPart} · 找到新图 ${snap.found} · 无结果 ${snap.notFound} · 失败 ${snap.failed}`;
      }
      const curEl = strip.querySelector('[data-aq-current]');
      if (curEl) {
        curEl.replaceChildren();
        if (status === 'running' && snap.currentArtist) {
          curEl.append(iconUse(root, 'icon-spinner', 'is-spinning'), document.createTextNode(` 正在搜图：${snap.currentArtist}`));
        } else if (status === 'completed') {
          curEl.textContent = snap.found > 0
            ? `已找到 ${snap.found} 张新候选，点击上方按钮刷新查看对比`
            : '本批搜索已完成，无结果卡片已持久化标记';
        } else if (status === 'stopped') {
          curEl.textContent = '已停止剩余排队项';
        }
      }
      const actionsEl = strip.querySelector('[data-aq-actions]');
      if (actionsEl) {
        actionsEl.replaceChildren();
        if (status === 'running') {
          if (snap.found > 0) {
            const refBtn = document.createElement('button');
            refBtn.type = 'button';
            refBtn.className = 'compact-button';
            refBtn.setAttribute('data-aq-refresh', '1');
            refBtn.textContent = `刷新查看新图（${snap.found}）`;
            actionsEl.appendChild(refBtn);
          }
          const stopBtn = document.createElement('button');
          stopBtn.type = 'button';
          stopBtn.className = 'secondary-button compact-button';
          stopBtn.setAttribute('data-aq-stop', '1');
          stopBtn.textContent = '停止队列';
          actionsEl.appendChild(stopBtn);
        } else if (status === 'completed' || status === 'stopped') {
          if (snap.found > 0) {
            const refBtn = document.createElement('button');
            refBtn.type = 'button';
            refBtn.className = 'compact-button';
            refBtn.setAttribute('data-aq-refresh', '1');
            refBtn.textContent = `刷新查看新图对比（${snap.found}）`;
            actionsEl.appendChild(refBtn);
          }
          const dismissBtn = document.createElement('button');
          dismissBtn.type = 'button';
          dismissBtn.className = 'match-ghost-btn compact-button';
          dismissBtn.setAttribute('data-aq-dismiss', '1');
          dismissBtn.textContent = '收起';
          actionsEl.appendChild(dismissBtn);
        }
      }
    }

    // Apply outcomes & live queue positions to cards currently on screen
    const outcomesByID = new Map();
    if (Array.isArray(snap.completedResults)) {
      for (const r of snap.completedResults) {
        outcomesByID.set(String(r.candidateId), r);
      }
    }
    const positions = snap.queuedPositions || {};
    for (const card of allCards(root)) {
      if (card.dataset.candidateKind !== 'audit_review') continue;
      const cid = card.dataset.candidateId;
      const outcome = outcomesByID.get(cid);
      if (outcome) {
        if (outcome.outcome === 'not_found') {
          card.dataset.baseSearchState = 'not_found_manual';
          card.dataset.baseSearchNote = outcome.note || '手动联网找图未找到更合适的候选头像';
        } else if (outcome.outcome === 'failed') {
          card.dataset.baseSearchState = 'failed';
          card.dataset.baseSearchNote = outcome.note || '联网搜图失败，可点击重试';
        }
      }

      if (status === 'running' && String(snap.currentId || '') === cid) {
        renderCardVisualState(root, card, 'running', 1, '');
      } else if (status === 'running' && positions[cid] > 0) {
        renderCardVisualState(root, card, 'queued', positions[cid], '');
      } else if (outcome && outcome.outcome === 'found') {
        renderCardVisualState(root, card, 'found', 0, outcome.note || '');
      } else {
        renderCardVisualState(root, card, card.dataset.baseSearchState || 'idle', 0, card.dataset.baseSearchNote || '');
      }
    }

    updateFilterAndToolbar(root);
    scheduleQueuePoll(status === 'running');
  }

  function stopQueuePoll() {
    if (pollTimer) { clearTimeout(pollTimer); pollTimer = null; }
    if (pollController) { pollController.abort(); pollController = null; }
  }

  function scheduleQueuePoll(active) {
    if (pollTimer) { clearTimeout(pollTimer); pollTimer = null; }
    if (!active || document.hidden || !workbench()) return;
    pollTimer = setTimeout(pollQueueNow, 2000);
  }

  async function pollQueueNow() {
    const root = workbench();
    if (!root || document.hidden) return;
    pollController?.abort();
    const ctrl = new AbortController();
    pollController = ctrl;
    try {
      const resp = await fetch('/admin/matches/images/search-queue.json', {
        credentials: 'same-origin',
        signal: ctrl.signal,
      });
      if (!resp.ok || ctrl.signal.aborted) return;
      const data = await resp.json();
      if (data && data.queue && workbench() === root) {
        applyQueueSnapshot(root, data.queue);
      }
    } catch (_) {
      if (!ctrl.signal.aborted && lastQueueSnapshot?.status === 'running') {
        scheduleQueuePoll(true);
      }
    }
  }

  async function postQueueAPI(root, url, payload) {
    const resp = await fetch(url, {
      method: 'POST',
      credentials: 'same-origin',
      headers: {
        'Content-Type': 'application/json',
        'X-CSRF-Token': csrfToken(root),
      },
      body: JSON.stringify(payload || {}),
    });
    if (!resp.ok) throw new Error(await resp.text());
    return resp.json();
  }

  const VALID_AVATAR_FILTERS = new Set(['all', 'unsearched', 'queued', 'not_found', 'replacement', 'failed']);

  function syncAvatarFilterUrl(root) {
    if (!window.history || !window.history.replaceState) return;
    const url = new URL(window.location.href);
    url.searchParams.delete('notice');
    if (activeFilter === 'all') url.searchParams.delete('filter');
    else url.searchParams.set('filter', activeFilter);
    window.history.replaceState(window.history.state, '', url.href);
    const retVal = url.pathname + url.search;
    root.querySelectorAll('[data-match-return-to="avatars"]').forEach((input) => {
      input.value = retVal;
    });
  }

  function initAvatarWorkbench() {
    stopQueuePoll();
    selectedIds.clear();
    activeFilter = 'all';
    searchQuery = '';
    lastQueueSnapshot = null;
    lastSelectionKey = '';
    const root = workbench();
    if (!root) return;
    const urlFilter = (new URLSearchParams(window.location.search).get('filter') || '').trim();
    if (VALID_AVATAR_FILTERS.has(urlFilter)) {
      activeFilter = urlFilter;
    } else if (VALID_AVATAR_FILTERS.has(root.dataset.initialAvatarFilter || '')) {
      activeFilter = root.dataset.initialAvatarFilter;
    }
    const strip = root.querySelector('[data-avatar-queue-strip]');
    const initialStatus = strip?.dataset.queueStatus || 'idle';
    updateFilterAndToolbar(root);
    if (initialStatus === 'running') {
      pollQueueNow();
    }
  }

  document.addEventListener('click', async (e) => {
    if (!(e.target instanceof Element)) return;
    const root = workbench();
    if (!root || !root.contains(e.target)) return;

    const filterBtn = e.target.closest('[data-avatar-filter]');
    if (filterBtn) {
      const next = filterBtn.dataset.avatarFilter || 'all';
      const normalized = VALID_AVATAR_FILTERS.has(next) ? next : 'all';
      const serverFiltered = root.dataset.avatarServerFiltered === '1';
      const pendingTotal = Number(root.dataset.avatarPendingTotal || allCards(root).length);
      if (serverFiltered || pendingTotal > allCards(root).length) {
        const url = new URL(window.location.href);
        url.searchParams.delete('notice');
        url.searchParams.set('tab', 'avatars');
        if (normalized === 'all') url.searchParams.delete('filter');
        else url.searchParams.set('filter', normalized);
        if (typeof window.__032BrowseNavigate === 'function') {
          window.__032BrowseNavigate(url.href, false);
        } else {
          window.location.assign(url.href);
        }
        return;
      }
      activeFilter = normalized;
      updateFilterAndToolbar(root);
      syncAvatarFilterUrl(root);
      return;
    }

    if (e.target.closest('[data-avatar-select-unsearched]')) {
      for (const card of allCards(root)) {
        if (!card.hidden && isCardSelectable(card) && (card.dataset.searchState || 'idle') === 'idle') {
          selectedIds.add(card.dataset.candidateId);
        }
      }
      updateFilterAndToolbar(root);
      return;
    }

    if (e.target.closest('[data-avatar-select-all]')) {
      for (const card of allCards(root)) {
        if (!card.hidden && isCardSelectable(card)) {
          selectedIds.add(card.dataset.candidateId);
        }
      }
      updateFilterAndToolbar(root);
      return;
    }

    if (e.target.closest('[data-avatar-select-clear]')) {
      selectedIds.clear();
      updateFilterAndToolbar(root);
      return;
    }

    if (e.target.closest('[data-avatar-batch-search]')) {
      const ids = Array.from(selectedIds).map((v) => Number(v)).filter((n) => Number.isFinite(n) && n > 0);
      if (ids.length === 0) return;
      try {
        const res = await postQueueAPI(root, '/admin/matches/images/search-queue/enqueue', { candidateIds: ids });
        for (const id of ids) selectedIds.delete(String(id));
        if (res.queue) applyQueueSnapshot(root, res.queue);
        showAvatarNotice(res.added > 0 ? `已将 ${res.added} 位艺术家加入联网找图队列` : '选中项已在队列中或已处理');
      } catch (_) {
        showAvatarNotice('加入联网找图队列失败，请稍后重试');
      }
      return;
    }

    const dequeueBtn = e.target.closest('[data-avatar-dequeue]');
    if (dequeueBtn) {
      const cid = Number(dequeueBtn.getAttribute('data-avatar-dequeue'));
      if (!cid) return;
      try {
        const res = await postQueueAPI(root, '/admin/matches/images/search-queue/remove', { candidateId: cid });
        if (res.queue) applyQueueSnapshot(root, res.queue);
        if (res.removed) showAvatarNotice('已从找图队列移出');
      } catch (_) {
        showAvatarNotice('移出队列失败，请稍后重试');
      }
      return;
    }

    if (e.target.closest('[data-aq-stop]')) {
      try {
        const res = await postQueueAPI(root, '/admin/matches/images/search-queue/stop', {});
        if (res.queue) applyQueueSnapshot(root, res.queue);
        showAvatarNotice('已停止剩余排队项');
      } catch (_) {
        showAvatarNotice('停止队列失败，请稍后重试');
      }
      return;
    }

    if (e.target.closest('[data-aq-dismiss]')) {
      try {
        const res = await postQueueAPI(root, '/admin/matches/images/search-queue/dismiss', {});
        if (res.queue) applyQueueSnapshot(root, res.queue);
      } catch (_) {
        showAvatarNotice('收起失败，请稍后重试');
      }
      return;
    }

    if (e.target.closest('[data-aq-refresh]')) {
      reloadMatchesPage();
    }
  });

  // Capture phase so this runs before router.js's bubble-phase PJAX submit handler:
  // single-card search forms enqueue via JSON without triggering a PJAX reload, and
  // batch keep/clear forms populate candidateIds (or cancel if empty) before FormData is read.
  document.addEventListener('submit', async (e) => {
    const form = e.target;
    if (!(form instanceof HTMLFormElement)) return;
    const root = workbench();
    if (!root || !root.contains(form)) return;

    // Intercept single-card "联网找新图 / 重新搜图" to enqueue without page reload
    if (form.hasAttribute('data-avatar-search-form')) {
      e.preventDefault();
      e.stopPropagation();
      const cid = Number(form.getAttribute('data-avatar-search-form'));
      if (!cid) return;
      try {
        const res = await postQueueAPI(root, '/admin/matches/images/search-queue/enqueue', { candidateIds: [cid] });
        selectedIds.delete(String(cid));
        if (res.queue) applyQueueSnapshot(root, res.queue);
        showAvatarNotice(res.added > 0 ? '已加入手动联网找图队列' : '该待审项已在队列中');
      } catch (_) {
        showAvatarNotice('加入联网找图队列失败，请稍后重试');
      }
      return;
    }

    // Populate selected candidate IDs for batch keep / batch clear form posts
    if (form.hasAttribute('data-avatar-batch-form')) {
      const ids = Array.from(selectedIds);
      if (ids.length === 0) {
        e.preventDefault();
        return;
      }
      const hidden = form.querySelector('input[name="candidateIds"]');
      if (hidden instanceof HTMLInputElement) {
        hidden.value = ids.join(',');
      }
    }
  }, true);

  document.addEventListener('change', (e) => {
    const el = e.target;
    if (!(el instanceof HTMLInputElement)) return;
    const root = workbench();
    if (!root || !root.contains(el)) return;

    if (el.hasAttribute('data-avatar-select-master')) {
      for (const card of allCards(root)) {
        if (!card.hidden && isCardSelectable(card)) {
          if (el.checked) selectedIds.add(card.dataset.candidateId);
          else selectedIds.delete(card.dataset.candidateId);
        }
      }
      updateFilterAndToolbar(root);
      return;
    }
    if (el.hasAttribute('data-avatar-select')) {
      const id = el.getAttribute('data-avatar-select');
      if (id) {
        if (el.checked) selectedIds.add(id);
        else selectedIds.delete(id);
      }
      updateFilterAndToolbar(root);
    }
  });

  document.addEventListener('input', (e) => {
    const el = e.target;
    if (!(el instanceof HTMLInputElement) || !el.hasAttribute('data-avatar-search-input')) return;
    const root = workbench();
    if (!root || !root.contains(el)) return;
    searchQuery = el.value.trim().toLowerCase();
    updateFilterAndToolbar(root);
  });

  document.addEventListener('visibilitychange', () => {
    if (document.hidden) {
      stopQueuePoll();
    } else if (workbench() && (lastQueueSnapshot?.status === 'running' || workbench().querySelector('[data-avatar-queue-strip]')?.dataset.queueStatus === 'running')) {
      pollQueueNow();
    }
  });
  document.addEventListener('032:avatar-filter-reset', () => {
    const root = workbench();
    if (!root) return;
    activeFilter = 'all';
    updateFilterAndToolbar(root);
  });
  document.addEventListener('032:pjax-applied', initAvatarWorkbench);
  initAvatarWorkbench();
})();

// Polls /admin/loudness/status every 3 s on /admin/loudness (or 15 s on dashboard).
(function () {
  'use strict';
  if (window.__032_loudness_initialized) return;
  window.__032_loudness_initialized = true;
  let timer = null;

  const setLine = (id, text) => {
    const el = document.getElementById(id);
    if (!el) return;
    el.textContent = text || '';
    el.hidden = !text;
  };

  async function refresh() {
    const root = document.getElementById('loudness-status');
    const summary = document.getElementById('ln-summary');
    if (!root && !summary) return;
    try {
      const response = await fetch('/admin/loudness/status', { credentials: 'same-origin' });
      if (!response.ok) return;
      const { view } = await response.json();
      if (summary) summary.textContent = view.summaryText || '';
      if (!root) return;
      root.dataset.tone = view.tone || 'off';
      const state = document.getElementById('ln-state');
      if (state) state.textContent = view.stateLabel || '';
      setLine('ln-state-detail', view.stateDetail);
      const bar = document.getElementById('ln-progress');
      if (bar) bar.style.width = `${Math.max(0, Math.min(100, Number(view.percent) || 0))}%`;
      const progress = document.getElementById('ln-progress-text');
      if (progress) progress.textContent = view.progressText || '';
      setLine('ln-median', view.medianText);
      setLine('ln-current', view.currentText);
      setLine('ln-eta', view.etaText);
      setLine('ln-failure', view.failureText);
      setLine('ln-last-error', view.lastErrorText);
      setLine('ln-worker', view.workerText);
    } catch (_) { /* keep the last rendered state; retry on the next tick */ }
  }

  function schedule() {
    if (timer) { clearTimeout(timer); timer = null; }
    if (document.hidden) return;
    if (document.getElementById('loudness-status')) timer = setTimeout(tick, 3000);
    else if (document.getElementById('ln-summary')) timer = setTimeout(tick, 15000);
  }

  async function tick() {
    await refresh();
    schedule();
  }

  document.addEventListener('visibilitychange', () => {
    if (document.hidden) { if (timer) { clearTimeout(timer); timer = null; } } else { tick(); }
  });
  document.addEventListener('032:pjax-applied', () => { schedule(); });
  schedule();
})();

// =========================================================================
// Shared Admin Failure Diagnostics: L1 .issue-strip + L2 .diag-rail + L3 raw
// Strict textContent rendering (zero innerHTML), AbortController + requestSeq
// concurrency guard, #now-playing mutual exclusion, capture-phase Esc, PJAX
// cleanup & strict ?diag= whitelist deep-link support.
// =========================================================================
(function () {
  'use strict';
  if (window.__032_diag_initialized) return;
  window.__032_diag_initialized = true;

  const SVG_NS = 'http://www.w3.org/2000/svg';
  const DIAG_KEY_RE = /^(auto:(bio|image)|run:(artist|ai|image|bio|enrichment):\d+|scan:\d+|rg|poster)$/;

  let railEl = null;
  let titleEl = null;
  let updateEl = null;
  let toolbarEl = null;
  let confirmEl = null;
  let causesEl = null;
  let jobAlertEl = null;
  let listEl = null;
  let emptyEl = null;
  let footEl = null;
  let liveEl = null;

  let fetchController = null;
  let requestSeq = 0;

  const state = {
    open: false,
    panelGen: 0,
    currentKey: '',
    spec: null,
    triggerEl: null,
    activeTriggerBtn: null,
    allowQueueTabs: false,
    total: 0,
    baselineTotal: null,
    loadedCount: 0,
    serverOffset: 0,
    renderedIds: new Set(),
    detailAvailable: true,
    runFailedCount: 0,
    runErrorMessage: '',
    autoQueueCounts: { bio: 0, image: 0 },
  };

  function diagItemKey(item) {
    if (item && item.id !== undefined && item.id !== null && String(item.id) !== '' && String(item.id) !== '0') {
      return `id:${item.id}`;
    }
    return `${item?.entityKind || 'item'}:${item?.entityId || 0}:${item?.title || ''}:${item?.updatedAt || ''}`;
  }

  function invalidateClearConfirm() {
    if (confirmEl) {
      confirmEl.hidden = true;
      confirmEl.replaceChildren();
    }
  }

  function iconSpriteHref() {
    return document.querySelector('meta[name="icon-sprite"]')?.getAttribute('content') || '/admin/assets/icons.svg';
  }

  function makeIcon(id, extraClass) {
    const svg = document.createElementNS(SVG_NS, 'svg');
    svg.setAttribute('class', extraClass ? `icon ${extraClass}` : 'icon');
    svg.setAttribute('aria-hidden', 'true');
    const use = document.createElementNS(SVG_NS, 'use');
    use.setAttribute('href', `${iconSpriteHref()}#${id}`);
    svg.appendChild(use);
    return svg;
  }

  function csrfToken() {
    return document.querySelector('meta[name="csrf-token"]')?.getAttribute('content') || '';
  }

  function safeAdminHref(raw) {
    if (typeof raw !== 'string' || !raw || /[\u0000-\u001F\u007F\\]/.test(raw)) return '';
    try {
      const parsed = new URL(raw, window.location.origin);
      if (parsed.origin !== window.location.origin) return '';
      if (parsed.pathname !== '/admin' && !parsed.pathname.startsWith('/admin/')) return '';
      return parsed.pathname + parsed.search + parsed.hash;
    } catch (_) {
      return '';
    }
  }

  function isValidKey(key) {
    return typeof key === 'string' && DIAG_KEY_RE.test(key);
  }

  function announce(text) {
    if (liveEl && text) {
      liveEl.textContent = '';
      requestAnimationFrame(() => {
        if (liveEl) liveEl.textContent = text;
      });
    }
  }

  function showDiagToast(message) {
    if (!message) return;
    let toast = document.querySelector('.client-toast[data-diag-toast]');
    if (!toast) {
      toast = document.createElement('div');
      toast.className = 'client-toast';
      toast.setAttribute('data-diag-toast', '1');
      toast.setAttribute('role', 'status');
      document.body.appendChild(toast);
    }
    toast.textContent = message;
    toast.hidden = false;
    clearTimeout(toast.__timer);
    toast.__timer = setTimeout(() => { toast.hidden = true; }, 3200);
  }

  function formatShortTime(raw) {
    if (!raw) return '';
    const d = new Date(raw);
    if (Number.isNaN(d.getTime())) return String(raw);
    const pad = (n) => String(n).padStart(2, '0');
    const now = new Date();
    const sameDay = d.getFullYear() === now.getFullYear() && d.getMonth() === now.getMonth() && d.getDate() === now.getDate();
    if (sameDay) return `${pad(d.getHours())}:${pad(d.getMinutes())}`;
    return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
  }

  function resolveDiagSpec(key) {
    if (!isValidKey(key)) return null;
    if (key === 'auto:bio') {
      return {
        key,
        title: '自动补简介失败',
        url: '/admin/matches/biographies/auto-queue/items.json?status=failed',
        limit: 20,
        queueKind: 'bio',
        retryAllUrl: '/admin/matches/biographies/auto-queue/retry-failed',
        clearAllUrl: '/admin/matches/biographies/auto-queue/clear-failed',
      };
    }
    if (key === 'auto:image') {
      return {
        key,
        title: '自动补图失败',
        url: '/admin/matches/images/auto-queue/items.json?status=failed',
        limit: 20,
        queueKind: 'image',
        retryAllUrl: '/admin/matches/images/auto-queue/retry-failed',
        clearAllUrl: '/admin/matches/images/auto-queue/clear-failed',
      };
    }
    if (key === 'rg') {
      return {
        key,
        title: 'Release Group 重建失败文件',
        url: '/admin/scan/rg/errors.json',
        limit: 50,
        isFileList: true,
      };
    }
    if (key === 'poster') {
      return {
        key,
        title: '作品海报缺失/失败',
        url: '/admin/enrichment/posters/failures.json',
        limit: 20,
        isPoster: true,
      };
    }
    let m = /^scan:(\d+)$/.exec(key);
    if (m) {
      return {
        key,
        title: `曲库扫描 #${m[1]} 失败文件`,
        url: `/admin/scan/jobs/${m[1]}/errors.json`,
        limit: 50,
        isFileList: true,
      };
    }
    m = /^run:(artist|ai|image|bio|enrichment):(\d+)$/.exec(key);
    if (m) {
      const kind = m[1];
      const id = m[2];
      const map = {
        artist: { title: `身份匹配 #${id} 失败明细`, url: `/admin/matches/runs/${id}/items.json?outcome=failed` },
        ai: { title: `AI 预审 #${id} 失败明细`, url: `/admin/ai-review/runs/${id}/items.json?outcome=failed` },
        image: { title: `头像补全 #${id} 失败明细`, url: `/admin/matches/images/runs/${id}/items.json?outcome=failed` },
        bio: { title: `简介补全 #${id} 失败明细`, url: `/admin/matches/biographies/runs/${id}/items.json?outcome=failed` },
        enrichment: { title: `元数据增强 #${id} 失败明细`, url: `/admin/enrichment/runs/${id}/items.json?outcome=failed` },
      };
      return { key, title: map[kind].title, url: map[kind].url, limit: 20 };
    }
    return null;
  }

  function closeAllPopovers(restoreFocus) {
    for (const menu of Array.from(document.querySelectorAll('.diag-popover-menu:not([hidden])'))) {
      menu.hidden = true;
      const triggerId = menu.getAttribute('data-popover-trigger-id');
      const btn = (triggerId && document.getElementById(triggerId)) || menu.previousElementSibling;
      if (btn instanceof HTMLElement) {
        btn.setAttribute('aria-expanded', 'false');
        if (restoreFocus) btn.focus();
      }
    }
  }

  function ensureRailMounted() {
    if (railEl && railEl.isConnected) return railEl;
    railEl = document.createElement('aside');
    railEl.id = 'diag-rail';
    railEl.className = 'diag-rail';
    railEl.setAttribute('role', 'complementary');
    railEl.setAttribute('aria-labelledby', 'diag-rail-title');
    railEl.setAttribute('aria-hidden', 'true');
    railEl.hidden = true;

    const handle = document.createElement('span');
    handle.className = 'diag-sheet-handle';
    handle.setAttribute('aria-hidden', 'true');

    const head = document.createElement('header');
    head.className = 'diag-rail-head';

    const top = document.createElement('div');
    top.className = 'diag-rail-top';

    titleEl = document.createElement('h2');
    titleEl.id = 'diag-rail-title';
    titleEl.className = 'diag-rail-title';
    titleEl.tabIndex = -1;
    titleEl.textContent = '失败诊断';

    const closeBtn = document.createElement('button');
    closeBtn.type = 'button';
    closeBtn.id = 'diag-rail-close';
    closeBtn.className = 'diag-rail-close';
    closeBtn.setAttribute('aria-label', '关闭诊断面板');
    closeBtn.title = '关闭（Esc）';
    closeBtn.appendChild(makeIcon('icon-close'));
    closeBtn.addEventListener('click', () => closeDiagRail({ restoreFocus: true }));

    top.append(titleEl, closeBtn);

    updateEl = document.createElement('div');
    updateEl.id = 'diag-rail-update';
    updateEl.className = 'diag-update-notice';
    updateEl.hidden = true;

    toolbarEl = document.createElement('div');
    toolbarEl.id = 'diag-rail-toolbar';
    toolbarEl.className = 'diag-rail-toolbar';
    toolbarEl.hidden = true;

    confirmEl = document.createElement('div');
    confirmEl.id = 'diag-rail-confirm';
    confirmEl.className = 'diag-confirm-bar';
    confirmEl.hidden = true;

    causesEl = document.createElement('p');
    causesEl.id = 'diag-rail-causes';
    causesEl.className = 'diag-causes';
    causesEl.hidden = true;

    jobAlertEl = document.createElement('div');
    jobAlertEl.id = 'diag-rail-job-alert';
    jobAlertEl.className = 'diag-rail-job-alert';
    jobAlertEl.hidden = true;

    head.append(top, updateEl, toolbarEl, confirmEl, causesEl);

    const body = document.createElement('div');
    body.id = 'diag-rail-body';
    body.className = 'diag-rail-body';

    listEl = document.createElement('ul');
    listEl.id = 'diag-rail-list';
    listEl.className = 'diag-rail-list';

    emptyEl = document.createElement('div');
    emptyEl.id = 'diag-rail-empty';
    emptyEl.className = 'diag-rail-empty';
    emptyEl.hidden = true;

    body.append(jobAlertEl, listEl, emptyEl);

    footEl = document.createElement('footer');
    footEl.id = 'diag-rail-foot';
    footEl.className = 'diag-rail-foot';
    footEl.hidden = true;

    liveEl = document.createElement('div');
    liveEl.id = 'diag-rail-live';
    liveEl.className = 'sr-only';
    liveEl.setAttribute('role', 'status');
    liveEl.setAttribute('aria-live', 'polite');

    railEl.append(handle, head, body, footEl, liveEl);
    document.body.appendChild(railEl);
    return railEl;
  }

  function updateRailHeaderTitle() {
    if (!titleEl || !state.spec) return;
    const count = state.total;
    titleEl.textContent = count > 0 ? `${state.spec.title}（${count}）` : state.spec.title;
  }

  function collectActiveAutoQueueArtistIds() {
    if (!listEl) return [];
    const seen = new Set();
    const ids = [];
    for (const row of Array.from(listEl.querySelectorAll('li.diag-item'))) {
      if (row.dataset.diagRowDone === '1' || row.dataset.diagRowBusy === '1' || row.dataset.diagStatus === 'resolved') continue;
      const id = Number(row.dataset.diagEntityId || 0);
      if (!Number.isInteger(id) || id <= 0 || seen.has(id)) continue;
      seen.add(id);
      ids.push(id);
      if (ids.length >= 100) break;
    }
    return ids;
  }

  function syncToolbarState() {
    if (!toolbarEl || !state.spec?.queueKind) return;
    const ids = collectActiveAutoQueueArtistIds();
    const retryAllBtn = toolbarEl.querySelector('[data-diag-retry-all]');
    const moreBtn = toolbarEl.querySelector('[data-diag-more-toggle]');
    if (retryAllBtn instanceof HTMLButtonElement) retryAllBtn.disabled = ids.length === 0;
    if (moreBtn instanceof HTMLButtonElement) moreBtn.disabled = ids.length === 0;
  }

  function renderToolbar(spec) {
    if (!toolbarEl || !confirmEl) return;
    confirmEl.hidden = true;
    confirmEl.replaceChildren();
    toolbarEl.replaceChildren();

    if (!spec || !spec.queueKind) {
      toolbarEl.hidden = true;
      return;
    }

    const showSwitcher = state.allowQueueTabs || (state.autoQueueCounts.bio > 0 && state.autoQueueCounts.image > 0);
    if (showSwitcher) {
      const filters = document.createElement('div');
      filters.className = 'diag-filters';
      filters.setAttribute('role', 'tablist');
      filters.setAttribute('aria-label', '切换自动补全队列');
      for (const tab of [
        { key: 'auto:bio', label: '补简介', count: state.autoQueueCounts.bio },
        { key: 'auto:image', label: '补图', count: state.autoQueueCounts.image },
      ]) {
        const chip = document.createElement('button');
        chip.type = 'button';
        chip.className = 'diag-chip' + (spec.key === tab.key ? ' is-active' : '');
        chip.setAttribute('role', 'tab');
        chip.setAttribute('aria-selected', String(spec.key === tab.key));
        chip.textContent = tab.count > 0 ? `${tab.label} (${tab.count})` : tab.label;
        chip.addEventListener('click', () => {
          if (state.currentKey === tab.key) return;
          openDiagRail(tab.key, { trigger: state.triggerEl, allowQueueTabs: true, preserveTrigger: true });
        });
        filters.appendChild(chip);
      }
      toolbarEl.appendChild(filters);
    }

    const actions = document.createElement('div');
    actions.className = 'diag-head-actions';

    const retryAll = document.createElement('button');
    retryAll.type = 'button';
    retryAll.className = 'diag-ghost-btn';
    retryAll.setAttribute('data-diag-retry-all', '1');
    retryAll.textContent = '全部重试';
    retryAll.addEventListener('click', () => handleBatchAutoQueueAction('retry', retryAll));

    const moreBtn = document.createElement('button');
    moreBtn.type = 'button';
    moreBtn.id = 'diag-rail-more-btn';
    moreBtn.className = 'diag-ghost-btn';
    moreBtn.setAttribute('data-diag-more-toggle', '1');
    moreBtn.setAttribute('aria-haspopup', 'menu');
    moreBtn.setAttribute('aria-expanded', 'false');
    moreBtn.setAttribute('aria-label', '更多批量操作');
    moreBtn.textContent = '⋯';

    const menu = document.createElement('div');
    menu.className = 'diag-popover-menu';
    menu.setAttribute('role', 'menu');
    menu.setAttribute('data-popover-trigger-id', 'diag-rail-more-btn');
    menu.hidden = true;

    const clearItem = document.createElement('button');
    clearItem.type = 'button';
    clearItem.className = 'diag-popover-item';
    clearItem.setAttribute('role', 'menuitem');
    const strong = document.createElement('strong');
    strong.textContent = '全部忽略';
    const sub = document.createElement('span');
    sub.textContent = '不再提醒，直到下次失败';
    clearItem.append(strong, sub);
    clearItem.addEventListener('click', () => {
      menu.hidden = true;
      moreBtn.setAttribute('aria-expanded', 'false');
      openClearAllConfirm();
    });
    menu.appendChild(clearItem);

    moreBtn.addEventListener('click', (e) => {
      e.stopPropagation();
      const willOpen = menu.hidden;
      closeAllPopovers(false);
      menu.hidden = !willOpen;
      moreBtn.setAttribute('aria-expanded', String(willOpen));
      if (willOpen) clearItem.focus();
    });

    actions.append(retryAll, moreBtn, menu);
    toolbarEl.appendChild(actions);
    toolbarEl.hidden = false;
    syncToolbarState();
  }

  function openClearAllConfirm() {
    if (!confirmEl || !state.spec?.clearAllUrl) return;
    const snapshotIds = collectActiveAutoQueueArtistIds().slice();
    if (snapshotIds.length === 0) return;
    confirmEl.replaceChildren();
    const copy = document.createElement('span');
    copy.textContent = `确认忽略当前已显示的 ${snapshotIds.length} 项失败记录？忽略后不再提醒，直到下次失败。`;
    const btns = document.createElement('div');
    btns.className = 'diag-confirm-btns';

    const okBtn = document.createElement('button');
    okBtn.type = 'button';
    okBtn.className = 'danger-button compact-button';
    okBtn.textContent = `确认忽略 (${snapshotIds.length})`;
    okBtn.addEventListener('click', () => handleBatchAutoQueueAction('clear', okBtn, snapshotIds));

    const cancelBtn = document.createElement('button');
    cancelBtn.type = 'button';
    cancelBtn.className = 'diag-ghost-btn';
    cancelBtn.textContent = '取消';
    cancelBtn.addEventListener('click', () => {
      invalidateClearConfirm();
      document.getElementById('diag-rail-more-btn')?.focus();
    });

    btns.append(okBtn, cancelBtn);
    confirmEl.append(copy, btns);
    confirmEl.hidden = false;
    okBtn.focus();
  }

  async function handleBatchAutoQueueAction(mode, triggerBtn, explicitIds) {
    const spec = state.spec;
    if (!spec || !spec.queueKind) return;
    if (mode !== 'clear') invalidateClearConfirm();
    const ids = Array.isArray(explicitIds)
      ? explicitIds.filter((id) => Number.isInteger(id) && id > 0).slice(0, 100)
      : collectActiveAutoQueueArtistIds();
    if (ids.length === 0) return;
    const url = mode === 'clear' ? spec.clearAllUrl : spec.retryAllUrl;
    if (!url) return;

    const prevText = triggerBtn.textContent;
    triggerBtn.disabled = true;
    triggerBtn.textContent = mode === 'clear' ? '忽略中…' : '重试中…';
    const expectedKey = spec.key;
    const submitGen = state.panelGen;

    const idSet = new Set(ids);
    const lockedRows = [];
    if (listEl) {
      for (const row of Array.from(listEl.querySelectorAll('li.diag-item'))) {
        const eid = Number(row.dataset.diagEntityId || 0);
        if (!idSet.has(eid) || row.dataset.diagRowDone === '1' || row.dataset.diagRowBusy === '1') continue;
        row.dataset.diagRowBusy = '1';
        row.querySelectorAll('button[data-diag-row-action]').forEach((b) => { b.disabled = true; });
        lockedRows.push(row);
      }
    }

    try {
      const resp = await fetch(url, {
        method: 'POST',
        credentials: 'same-origin',
        headers: {
          'Content-Type': 'application/json',
          'X-CSRF-Token': csrfToken(),
        },
        body: JSON.stringify({ artistIds: ids }),
      });
      const data = await resp.json().catch(() => ({}));
      if (!resp.ok || data.ok === false) {
        throw new Error(data?.error?.message || data?.message || '操作失败，请稍后重试');
      }
      if (state.open && state.panelGen === submitGen && state.currentKey === expectedKey && listEl) {
        const retried = Number(data.retried || 0);
        const clearedNLN = Number(data.clearedNoLongerNeeded || 0);
        const cleared = Number(data.cleared || 0);
        const changed = mode === 'clear' ? cleared : (retried + clearedNLN);
        const needsReconcile = (mode === 'retry' && (changed < ids.length || clearedNLN > 0))
          || (mode === 'clear' && changed < ids.length);
        invalidateClearConfirm();
        if (needsReconcile) {
          fetchDiagPage(spec, 0, false);
        } else {
          let affected = 0;
          for (const row of Array.from(listEl.querySelectorAll('li.diag-item'))) {
            const eid = Number(row.dataset.diagEntityId || 0);
            if (!idSet.has(eid) || row.dataset.diagRowDone === '1') continue;
            if (markRowCompleted(row, mode === 'clear' ? '已忽略 ✓' : '已重新排队 ✓')) {
              affected += 1;
            }
          }
          state.total = Math.max(0, state.total - affected);
          state.serverOffset = Math.max(0, state.serverOffset - affected);
          if (state.baselineTotal !== null) state.baselineTotal = Math.max(0, state.baselineTotal - affected);
          updateRailHeaderTitle();
          syncToolbarState();
          renderFooter();
        }
      }
      const msg = data.message || (mode === 'clear' ? `已忽略 ${ids.length} 项失败记录` : `已重新排队 ${ids.length} 项任务`);
      announce(msg);
      showDiagToast(msg);
      document.dispatchEvent(new CustomEvent('032:auto-queue-changed'));
    } catch (err) {
      if (state.panelGen === submitGen) {
        for (const row of lockedRows) {
          if (!row.isConnected || row.dataset.diagRowDone === '1') continue;
          delete row.dataset.diagRowBusy;
          row.querySelectorAll('button[data-diag-row-action]').forEach((b) => { b.disabled = false; });
        }
        if (triggerBtn.isConnected) {
          triggerBtn.disabled = false;
          triggerBtn.textContent = prevText;
        }
      }
      const msg = (err && err.message) ? err.message : '操作失败，请稍后重试';
      announce(msg);
      showDiagToast(msg);
    }
  }

  function pickNextInRailFocus(removedFromRow) {
    if (removedFromRow && removedFromRow.isConnected) {
      const sameRow = removedFromRow.querySelector('.diag-entity-link[href], .diag-item-actions a[href], .raw-toggle');
      if (sameRow instanceof HTMLElement) return sameRow;
      let sib = removedFromRow.nextElementSibling;
      while (sib) {
        const cand = sib.querySelector('button[data-diag-row-action]:not(:disabled), .diag-entity-link[href], .raw-toggle');
        if (cand instanceof HTMLElement) return cand;
        sib = sib.nextElementSibling;
      }
      sib = removedFromRow.previousElementSibling;
      while (sib) {
        const cand = sib.querySelector('button[data-diag-row-action]:not(:disabled), .diag-entity-link[href], .raw-toggle');
        if (cand instanceof HTMLElement) return cand;
        sib = sib.previousElementSibling;
      }
    }
    return titleEl;
  }

  function markRowCompleted(row, badgeText) {
    if (!row || row.dataset.diagRowDone === '1') return false;
    delete row.dataset.diagRowBusy;
    row.dataset.diagRowDone = '1';
    row.classList.add('is-subdued');
    const actions = row.querySelector('.diag-item-actions');
    let nextFocus = null;
    if (actions) {
      const active = document.activeElement;
      if (active instanceof HTMLElement && actions.contains(active) && active.matches('button[data-diag-row-action]')) {
        nextFocus = pickNextInRailFocus(row);
      }
      actions.querySelectorAll('button[data-diag-row-action]').forEach((b) => b.remove());
      if (!actions.querySelector('.diag-queued-tag')) {
        const tag = document.createElement('span');
        tag.className = 'diag-queued-tag';
        tag.textContent = badgeText;
        actions.prepend(tag);
      }
    }
    if (nextFocus instanceof HTMLElement && nextFocus.isConnected) {
      nextFocus.focus({ preventScroll: true });
    }
    return true;
  }

  function decrementPosterBadgeIfPresent() {
    const posterBtn = document.querySelector('[data-poster-failure-trigger]');
    if (posterBtn) {
      const cur = Math.max(0, Number(posterBtn.dataset.posterFailureCount || 0) - 1);
      posterBtn.dataset.posterFailureCount = String(cur);
      if (cur <= 0) {
        posterBtn.hidden = true;
        const summary = document.querySelector('[data-poster-failure-summary]');
        if (summary) summary.hidden = true;
      } else {
        posterBtn.textContent = `查看失败作品 (${cur})`;
        const summary = document.querySelector('[data-poster-failure-summary]');
        if (summary) summary.textContent = `当前缺失/失败 ${cur} 部`;
      }
    }
    const posterOpsRow = document.querySelector('#review-hub-ops .review-hub-ops-row[data-ops-diag-key="poster"]');
    if (posterOpsRow && state.currentKey === 'poster' && state.total <= 0) {
      posterOpsRow.remove();
      syncReviewHubOpsVisibility();
    }
  }

  async function handleSingleRowAction(row, actionKind, url, btn, spec) {
    const safeUrl = safeAdminHref(url);
    if (!safeUrl || btn.disabled || row.dataset.diagRowDone === '1' || row.dataset.diagRowBusy === '1') return;
    invalidateClearConfirm();
    const expectedKey = spec.key;
    const submitGen = state.panelGen;
    row.dataset.diagRowBusy = '1';
    const rowBtns = Array.from(row.querySelectorAll('button[data-diag-row-action]'));
    rowBtns.forEach((b) => { b.disabled = true; });
    const prevText = btn.textContent;
    btn.textContent = actionKind === 'dismiss' ? '忽略中…' : '重试中…';
    syncToolbarState();

    try {
      const resp = await fetch(safeUrl, {
        method: 'POST',
        credentials: 'same-origin',
        headers: {
          'Content-Type': 'application/json',
          'X-CSRF-Token': csrfToken(),
        },
        body: '{}',
      });
      const data = await resp.json().catch(() => ({}));
      if (!resp.ok || data.ok === false) {
        const errMsg = data?.message || data?.error?.message || '操作失败，请稍后重试';
        if (state.panelGen === submitGen && row.isConnected && data?.rawError) {
          const rawCode = row.querySelector('.diag-raw-code');
          if (rawCode) rawCode.textContent = String(data.rawError);
        }
        if (state.panelGen === submitGen && row.isConnected && data?.message) {
          const reasonEl = row.querySelector('.diag-item-reason');
          if (reasonEl) reasonEl.textContent = String(data.message);
        }
        throw new Error(errMsg);
      }

      if (state.open && state.panelGen === submitGen && state.currentKey === expectedKey && row.isConnected) {
        let badge = actionKind === 'dismiss' ? '已忽略 ✓' : '已重新排队 ✓';
        if (data.clearedNoLongerNeeded) badge = '已无需补图，记录已清除';
        else if (spec.isPoster) badge = '已重新缓存 ✓';
        if (markRowCompleted(row, badge)) {
          state.total = Math.max(0, state.total - 1);
          state.serverOffset = Math.max(0, state.serverOffset - 1);
          if (state.baselineTotal !== null) state.baselineTotal = Math.max(0, state.baselineTotal - 1);
        }
        invalidateClearConfirm();
        updateRailHeaderTitle();
        syncToolbarState();
        renderFooter();
      }
      if (spec.isPoster) decrementPosterBadgeIfPresent();
      const msg = data.message || (actionKind === 'dismiss' ? '已忽略该失败记录' : '已重新排队');
      announce(msg);
      showDiagToast(msg);
      if (spec.queueKind) {
        document.dispatchEvent(new CustomEvent('032:auto-queue-changed'));
      }
    } catch (err) {
      if (state.panelGen === submitGen && row.isConnected && row.dataset.diagRowDone !== '1') {
        delete row.dataset.diagRowBusy;
        rowBtns.forEach((b) => { b.disabled = false; });
        btn.textContent = prevText;
        syncToolbarState();
      }
      const msg = (err && err.message) ? err.message : '操作失败，请稍后重试';
      announce(msg);
      showDiagToast(msg);
    }
  }

  function renderDiagItem(item, spec) {
    const li = document.createElement('li');
    const isResolved = item.status === 'resolved';
    li.className = 'diag-item' + (isResolved ? ' is-subdued' : '');
    li.dataset.diagEntityId = String(item.entityId || item.id || 0);
    li.dataset.diagStatus = String(item.status || 'failed');

    const top = document.createElement('div');
    top.className = 'diag-item-top';

    const entity = document.createElement('div');
    entity.className = 'diag-item-entity';

    const safeHref = safeAdminHref(item.url);
    if (spec.isFileList || item.entityKind === 'file' || !safeHref) {
      const titleSpan = document.createElement('span');
      titleSpan.className = (spec.isFileList || item.entityKind === 'file') ? 'diag-file-path' : 'diag-entity-link';
      titleSpan.textContent = item.title || '(未知对象)';
      entity.appendChild(titleSpan);
    } else {
      const link = document.createElement('a');
      link.className = 'diag-entity-link';
      link.href = safeHref;
      link.textContent = item.title || '(未知对象)';
      entity.appendChild(link);
    }

    if (item.subtitle) {
      const subTag = document.createElement('span');
      subTag.className = 'diag-role-tag';
      subTag.textContent = item.subtitle;
      entity.appendChild(subTag);
    }
    if (isResolved) {
      const resTag = document.createElement('span');
      resTag.className = 'diag-resolved-tag';
      resTag.textContent = '✓ 现已补全';
      entity.appendChild(resTag);
    }
    top.appendChild(entity);

    const timeText = formatShortTime(item.updatedAt);
    if (timeText) {
      const t = document.createElement('span');
      t.className = 'diag-item-time';
      t.textContent = timeText;
      top.appendChild(t);
    }
    li.appendChild(top);

    const reason = document.createElement('p');
    reason.className = 'diag-item-reason';
    reason.textContent = item.error || '处理失败';
    li.appendChild(reason);

    if (Number(item.attempts || 0) > 0) {
      const meta = document.createElement('div');
      meta.className = 'diag-item-meta';
      const maxAtt = Number(item.maxAttempts || 0);
      meta.textContent = maxAtt > 0
        ? `已重试 ${item.attempts} / ${maxAtt} 次`
        : `已重试 ${item.attempts} 次`;
      li.appendChild(meta);
    }

    const foot = document.createElement('div');
    foot.className = 'diag-item-foot';

    const actions = document.createElement('div');
    actions.className = 'diag-item-actions';

    const repairHref = safeAdminHref(item.repairUrl);
    if (repairHref) {
      const repairLink = document.createElement('a');
      repairLink.className = 'diag-ghost-btn';
      repairLink.href = repairHref;
      repairLink.textContent = item.repairLabel || '前往配置';
      actions.appendChild(repairLink);
    }

    if (!isResolved && item.retryUrl && safeAdminHref(item.retryUrl)) {
      const retryBtn = document.createElement('button');
      retryBtn.type = 'button';
      retryBtn.className = 'diag-ghost-btn';
      retryBtn.setAttribute('data-diag-row-action', 'retry');
      retryBtn.textContent = '重试';
      retryBtn.addEventListener('click', () => handleSingleRowAction(li, 'retry', item.retryUrl, retryBtn, spec));
      actions.appendChild(retryBtn);
    }
    if (!isResolved && item.dismissUrl && safeAdminHref(item.dismissUrl)) {
      const dismissBtn = document.createElement('button');
      dismissBtn.type = 'button';
      dismissBtn.className = 'diag-ghost-btn';
      dismissBtn.setAttribute('data-diag-row-action', 'dismiss');
      dismissBtn.textContent = '忽略';
      dismissBtn.addEventListener('click', () => handleSingleRowAction(li, 'dismiss', item.dismissUrl, dismissBtn, spec));
      actions.appendChild(dismissBtn);
    }
    foot.appendChild(actions);

    let rawBox = null;
    if (item.rawError) {
      const rawToggle = document.createElement('button');
      rawToggle.type = 'button';
      rawToggle.className = 'raw-toggle';
      rawToggle.setAttribute('aria-expanded', 'false');
      rawToggle.textContent = '原始错误 ▸';

      rawBox = document.createElement('div');
      rawBox.className = 'diag-raw-box';
      rawBox.hidden = true;

      const pre = document.createElement('pre');
      pre.className = 'diag-raw-code';
      pre.textContent = String(item.rawError);

      const rawFoot = document.createElement('div');
      rawFoot.className = 'diag-raw-foot';
      const note = document.createElement('span');
      note.className = 'diag-raw-note';
      note.textContent = '脱敏错误原文';

      const copyBtn = document.createElement('button');
      copyBtn.type = 'button';
      copyBtn.className = 'diag-ghost-btn';
      copyBtn.textContent = '复制';
      copyBtn.addEventListener('click', async () => {
        const text = String(pre.textContent || '');
        let copied = false;
        try {
          if (navigator.clipboard && window.isSecureContext) {
            await navigator.clipboard.writeText(text);
            copied = true;
          } else {
            const ta = document.createElement('textarea');
            ta.value = text;
            ta.style.position = 'fixed';
            ta.style.opacity = '0';
            document.body.appendChild(ta);
            ta.select();
            copied = !!document.execCommand('copy');
            ta.remove();
          }
          if (!copied) throw new Error('copy_failed');
          copyBtn.textContent = '已复制';
          announce('已复制错误原文到剪贴板');
          setTimeout(() => { if (copyBtn.isConnected) copyBtn.textContent = '复制'; }, 1600);
        } catch (_) {
          announce('复制失败，请手动选中复制');
          showDiagToast('复制失败，请手动选中复制');
        }
      });

      rawFoot.append(note, copyBtn);
      rawBox.append(pre, rawFoot);

      rawToggle.addEventListener('click', () => {
        const expanded = rawToggle.getAttribute('aria-expanded') === 'true';
        rawToggle.setAttribute('aria-expanded', String(!expanded));
        rawToggle.textContent = expanded ? '原始错误 ▸' : '原始错误 ▾';
        rawBox.hidden = expanded;
      });
      foot.appendChild(rawToggle);
    }

    if (actions.childElementCount > 0 || rawBox) {
      li.appendChild(foot);
    }
    if (rawBox) li.appendChild(rawBox);
    return li;
  }

  function renderFooter() {
    if (!footEl) return;
    const doneInDom = listEl ? listEl.querySelectorAll('li.diag-item[data-diag-row-done="1"]').length : 0;
    if (state.total <= 0 && state.loadedCount <= 0) {
      const existingMore = footEl.querySelector('[data-diag-load-more]');
      if (existingMore && document.activeElement === existingMore) {
        titleEl?.focus({ preventScroll: true });
      }
      footEl.replaceChildren();
      footEl.hidden = true;
      return;
    }

    let countSpan = footEl.querySelector('[data-diag-foot-count]');
    if (!countSpan) {
      countSpan = document.createElement('span');
      countSpan.setAttribute('data-diag-foot-count', '1');
      footEl.prepend(countSpan);
    }
    const activeShown = Math.min(state.serverOffset, state.total);
    countSpan.textContent = doneInDom > 0
      ? `已显示 ${activeShown} / 共 ${state.total} 项（已处理 ${doneInDom} 项）`
      : `已显示 ${state.loadedCount} / 共 ${state.total} 项`;

    const hasMore = state.serverOffset < state.total && !!state.spec;
    let moreBtn = footEl.querySelector('[data-diag-load-more]');
    if (hasMore) {
      if (!moreBtn) {
        moreBtn = document.createElement('button');
        moreBtn.type = 'button';
        moreBtn.className = 'diag-ghost-btn';
        moreBtn.setAttribute('data-diag-load-more', '1');
        moreBtn.addEventListener('click', () => {
          if (!state.spec || moreBtn.disabled) return;
          moreBtn.disabled = true;
          moreBtn.textContent = '加载中…';
          fetchDiagPage(state.spec, state.serverOffset, true);
        });
        footEl.appendChild(moreBtn);
      }
      moreBtn.disabled = false;
      moreBtn.textContent = '加载更多';
    } else if (moreBtn) {
      if (document.activeElement === moreBtn) {
        const lastFocus = listEl
          ? Array.from(listEl.querySelectorAll('.diag-entity-link[href], button[data-diag-row-action]:not(:disabled), .raw-toggle')).pop()
          : null;
        if (lastFocus instanceof HTMLElement) lastFocus.focus({ preventScroll: true });
        else titleEl?.focus({ preventScroll: true });
      }
      moreBtn.remove();
    }
    footEl.hidden = false;
  }

  async function fetchDiagPage(spec, offset, append) {
    if (!spec) return;
    invalidateClearConfirm();
    fetchController?.abort();
    const controller = new AbortController();
    fetchController = controller;
    const seq = ++requestSeq;
    const reqGen = state.panelGen;

    if (!append) {
      state.renderedIds.clear();
      state.loadedCount = 0;
      state.serverOffset = 0;
      if (listEl) listEl.replaceChildren();
      if (emptyEl) {
        emptyEl.textContent = '正在加载失败明细…';
        emptyEl.hidden = false;
      }
      if (causesEl) { causesEl.textContent = ''; causesEl.hidden = true; }
      if (jobAlertEl) { jobAlertEl.replaceChildren(); jobAlertEl.hidden = true; }
      if (footEl) footEl.hidden = true;
      if (updateEl) { updateEl.replaceChildren(); updateEl.hidden = true; }
    }

    const sep = spec.url.includes('?') ? '&' : '?';
    const url = `${spec.url}${sep}limit=${spec.limit}&offset=${Math.max(0, Number(offset || 0))}`;
    try {
      const resp = await fetch(url, { credentials: 'same-origin', signal: controller.signal });
      if (!resp.ok) throw new Error(`HTTP ${resp.status}`);
      const data = await resp.json();
      if (controller.signal.aborted || seq !== requestSeq || !state.open || state.panelGen !== reqGen || state.currentKey !== spec.key) return;

      const items = Array.isArray(data.items) ? data.items : [];
      state.total = Number(data.total || 0);
      state.detailAvailable = data.detailAvailable !== false;
      state.runFailedCount = Number(data.runFailedCount || 0);
      state.runErrorMessage = String(data.runErrorMessage || '').trim();

      if (!append) {
        state.baselineTotal = state.total;
        state.loadedCount = 0;
        state.serverOffset = 0;
        state.renderedIds.clear();
        if (spec.queueKind) {
          state.autoQueueCounts[spec.queueKind] = state.total;
        }
        updateRailHeaderTitle();
        renderToolbar(spec);

        const reasons = Array.isArray(data.reasonSummary) ? data.reasonSummary : [];
        if (causesEl) {
          if (reasons.length > 0) {
            causesEl.textContent = '主要原因：' + reasons.map((r) => `${r.label || r.kind} ${r.count}`).join(' · ');
            causesEl.hidden = false;
          } else {
            causesEl.textContent = '';
            causesEl.hidden = true;
          }
        }

        if (jobAlertEl) {
          jobAlertEl.replaceChildren();
          if (state.runErrorMessage) {
            const box = document.createElement('div');
            box.className = 'job-danger-box';
            const main = document.createElement('div');
            main.className = 'job-danger-main';
            main.appendChild(makeIcon('icon-alert-circle', 'icon-sm'));
            const copy = document.createElement('div');
            copy.className = 'job-danger-copy';
            copy.textContent = state.runErrorMessage;
            main.appendChild(copy);
            box.appendChild(main);
            jobAlertEl.appendChild(box);
            jobAlertEl.hidden = false;
          } else {
            jobAlertEl.hidden = true;
          }
        }
      }

      state.serverOffset += items.length;
      if (listEl) {
        const frag = document.createDocumentFragment();
        for (const item of items) {
          const k = diagItemKey(item);
          if (state.renderedIds.has(k)) continue;
          state.renderedIds.add(k);
          frag.appendChild(renderDiagItem(item, spec));
          state.loadedCount += 1;
        }
        listEl.appendChild(frag);
      }

      if (emptyEl) {
        if (state.loadedCount === 0) {
          if (!state.detailAvailable && state.runFailedCount > 0) {
            emptyEl.textContent = `该任务失败 ${state.runFailedCount} 项（早于诊断升级，未记录明细）`;
          } else if (state.runErrorMessage) {
            emptyEl.textContent = '本次任务在作业级中止，无逐项失败明细。';
          } else {
            emptyEl.textContent = '当前没有未处理的失败记录。';
          }
          emptyEl.hidden = false;
        } else {
          emptyEl.hidden = true;
        }
      }

      syncToolbarState();
      renderFooter();
      if (append) {
        announce(`已加载更多，当前显示 ${Math.min(state.serverOffset, state.total)} / 共 ${state.total} 项`);
      }
    } catch (err) {
      if (controller.signal.aborted || (err && err.name === 'AbortError') || seq !== requestSeq) return;
      if (!append && emptyEl) {
        emptyEl.textContent = '加载失败明细出错，请稍后重试。';
        emptyEl.hidden = false;
      } else {
        renderFooter();
      }
      announce('加载失败明细出错');
    }
  }

  function showUpdateNotice(diff) {
    if (!updateEl || !state.open || !state.spec || diff <= 0) return;
    let label = updateEl.querySelector('[data-diag-update-label]');
    let btn = updateEl.querySelector('.diag-update-btn');
    if (!label || !btn) {
      updateEl.replaceChildren();
      label = document.createElement('span');
      label.setAttribute('data-diag-update-label', '1');
      btn = document.createElement('button');
      btn.type = 'button';
      btn.className = 'diag-update-btn';
      btn.textContent = '刷新';
      btn.addEventListener('click', () => {
        updateEl.hidden = true;
        if (state.spec) fetchDiagPage(state.spec, 0, false);
      });
      updateEl.append(label, btn);
    }
    const nextText = `有 ${diff} 项新失败`;
    if (label.textContent !== nextText) label.textContent = nextText;
    updateEl.hidden = false;
  }

  function isFocusableVisible(el) {
    return el instanceof HTMLElement
      && el.isConnected
      && !el.hasAttribute('disabled')
      && !el.closest('[hidden]')
      && el.offsetParent !== null;
  }

  function resolveCloseFocusFallback(prevTrigger) {
    if (isFocusableVisible(prevTrigger)) return prevTrigger;
    const stripTarget = document.querySelector('.issue-strip:not([hidden]) button:not([disabled]), .issue-strip:not([hidden]) a[href]');
    if (isFocusableVisible(stripTarget)) return stripTarget;
    const headerTarget = document.querySelector('#app-main header button:not([disabled]), #app-main header a[href]');
    if (isFocusableVisible(headerTarget)) return headerTarget;
    const heading = document.querySelector('#app-main h1');
    if (heading instanceof HTMLElement && heading.isConnected) {
      if (!heading.hasAttribute('tabindex')) heading.tabIndex = -1;
      return heading;
    }
    return null;
  }

  function openDiagRail(key, opts) {
    const spec = resolveDiagSpec(key);
    if (!spec) return false;
    const options = opts || {};
    ensureRailMounted();

    const wasOpen = state.open;
    state.panelGen += 1;
    invalidateClearConfirm();

    if (!options.preserveTrigger) {
      if (state.activeTriggerBtn) state.activeTriggerBtn.classList.remove('is-active');
      const trig = options.trigger instanceof HTMLElement
        ? options.trigger
        : (document.activeElement instanceof HTMLElement ? document.activeElement : null);
      state.triggerEl = trig;
      state.activeTriggerBtn = (trig && trig.classList.contains('diag-link-btn')) ? trig : null;
      if (state.activeTriggerBtn) state.activeTriggerBtn.classList.add('is-active');
    }

    state.open = true;
    state.currentKey = spec.key;
    state.spec = spec;
    state.allowQueueTabs = !!options.allowQueueTabs;
    state.total = 0;
    state.baselineTotal = null;
    state.loadedCount = 0;
    state.serverOffset = 0;
    state.renderedIds.clear();

    // Mutual exclusion with #now-playing: notify now-playing.js to collapse cleanly.
    document.dispatchEvent(new CustomEvent('032:diag-opened'));
    if (window.innerWidth <= 900) {
      document.body.classList.remove('np-open');
    } else {
      document.body.classList.add('np-collapsed');
    }
    document.body.classList.add('diag-open');

    railEl.hidden = false;
    railEl.setAttribute('aria-hidden', 'false');
    if (wasOpen) {
      railEl.classList.add('is-open');
    } else {
      requestAnimationFrame(() => {
        if (railEl && state.open) railEl.classList.add('is-open');
      });
    }

    updateRailHeaderTitle();
    renderToolbar(spec);
    if (!wasOpen) {
      requestAnimationFrame(() => titleEl?.focus({ preventScroll: true }));
    }
    fetchDiagPage(spec, 0, false);
    return true;
  }

  function closeDiagRail(opts) {
    const options = opts || {};
    fetchController?.abort();
    fetchController = null;
    requestSeq += 1;
    state.panelGen += 1;

    closeAllPopovers(false);
    invalidateClearConfirm();
    const prevTrigger = state.triggerEl;
    const wasOpen = state.open;

    state.open = false;
    state.currentKey = '';
    state.spec = null;
    state.baselineTotal = null;
    state.loadedCount = 0;
    state.serverOffset = 0;
    state.renderedIds.clear();
    state.allowQueueTabs = false;

    if (state.activeTriggerBtn) {
      state.activeTriggerBtn.classList.remove('is-active');
      state.activeTriggerBtn = null;
    }
    document.body.classList.remove('diag-open');

    if (railEl) {
      railEl.classList.remove('is-open');
      railEl.hidden = true;
      railEl.setAttribute('aria-hidden', 'true');
      if (updateEl) { updateEl.hidden = true; updateEl.replaceChildren(); }
    }

    if (wasOpen && options.restoreFocus) {
      const target = resolveCloseFocusFallback(prevTrigger);
      if (target) target.focus();
    }
    state.triggerEl = null;
  }

  // --- L1 Adaptive Issue Strip (.issue-strip) renderer & inline actions ---
  async function runStripSingleAction(kind, url, triggerBtn) {
    const safeUrl = safeAdminHref(url);
    if (!safeUrl || triggerBtn.disabled) return;
    const prevText = triggerBtn.textContent;
    triggerBtn.disabled = true;
    triggerBtn.textContent = kind === 'dismiss' ? '忽略中…' : '重试中…';
    closeAllPopovers(false);
    try {
      const resp = await fetch(safeUrl, {
        method: 'POST',
        credentials: 'same-origin',
        headers: {
          'Content-Type': 'application/json',
          'X-CSRF-Token': csrfToken(),
        },
        body: '{}',
      });
      const data = await resp.json().catch(() => ({}));
      if (!resp.ok || data.ok === false) {
        throw new Error(data?.error?.message || data?.message || '操作失败，请稍后重试');
      }
      const msg = data.message || (kind === 'dismiss' ? '已忽略该失败记录' : '已重新加入队列');
      showDiagToast(msg);
      announce(msg);
      document.dispatchEvent(new CustomEvent('032:auto-queue-changed'));
    } catch (err) {
      triggerBtn.disabled = false;
      triggerBtn.textContent = prevText;
      showDiagToast((err && err.message) ? err.message : '操作失败，请稍后重试');
    }
  }

  function renderAutoQueueStrip(strip, combined) {
    if (!strip || !combined) return;
    const bio = combined.bio || {};
    const img = combined.image || {};
    const bioActive = Number(bio.pending || 0) + Number(bio.running || 0);
    const imgActive = Number(img.pending || 0) + Number(img.running || 0);
    const bioFailed = Number(bio.failed || 0);
    const imgFailed = Number(img.failed || 0);
    const totalActive = Number(combined.totalActive ?? (bioActive + imgActive));
    const totalFailed = Number(combined.totalFailed ?? (bioFailed + imgFailed));
    const single = combined.singleFailure || null;
    const curArtist = bio.currentArtist || img.currentArtist || '';
    const processed = Number(bio.processed || 0) + Number(img.processed || 0);

    state.autoQueueCounts.bio = bioFailed;
    state.autoQueueCounts.image = imgFailed;

    const mode = (totalActive === 0 && totalFailed === 0)
      ? 'empty'
      : (totalFailed === 1 && totalActive === 0 && single)
        ? 'single'
        : (totalActive > 0 && totalFailed > 0)
          ? 'active_failed'
          : (totalFailed > 0)
            ? 'multi_failed'
            : 'active_only';

    const sig = JSON.stringify([
      mode, totalActive, totalFailed, bioFailed, imgFailed, curArtist, processed,
      mode === 'single' && single ? [
        single.artistId || 0, single.queueKind || '', single.queueLabel || '',
        single.title || '', single.url || '', single.error || '',
        single.attempts || 0, single.maxAttempts || 0, single.reasonKind || '',
        single.diagKey || '', single.retryUrl || '', single.dismissUrl || ''
      ] : null
    ]);

    // Skip identical poll snapshots to keep DOM & keyboard focus completely stable.
    if (strip.dataset.stripSig === sig) return;

    // Preserve any open strip popover from being clobbered during background poll.
    if (strip.querySelector('.diag-popover-menu:not([hidden])')) return;

    const curMode = strip.dataset.stripMode || (
      strip.hidden ? 'empty'
        : strip.querySelector('[data-strip-retry]') ? 'single'
          : strip.querySelector('.issue-strip-warn-inline') ? 'active_failed'
            : strip.querySelector('[data-diag-key]') ? 'multi_failed'
              : 'active_only'
    );

    // Avoid tearing down an identical SSR single-failure strip on the first background poll.
    if (!strip.dataset.stripSig && curMode === 'single' && mode === 'single' && single) {
      const ssrRetry = strip.querySelector('[data-strip-retry]')?.getAttribute('data-strip-retry') || '';
      const ssrDiag = strip.querySelector('.issue-strip-desktop-actions [data-diag-key]')?.getAttribute('data-diag-key') || '';
      const ssrSub = strip.querySelector('.issue-strip-sub')?.textContent || '';
      const expectedAttempts = Number(single.attempts || 0) > 0
        ? `（已试 ${single.attempts}${single.maxAttempts ? '/' + single.maxAttempts : ''} 次）`
        : '';
      if (ssrRetry === (single.retryUrl || '') && ssrDiag === (single.diagKey || '') && ssrSub === `${single.error || '重试失败'}${expectedAttempts}`) {
        strip.dataset.stripSig = sig;
        strip.dataset.stripMode = mode;
        return;
      }
    }

    // In-place text/attribute update when staying in multi_failed / active_failed / active_only,
    // so an actively focused button inside .issue-strip is never destroyed during polling.
    if (curMode === mode && (mode === 'multi_failed' || mode === 'active_failed' || mode === 'active_only')) {
      const strongEl = strip.querySelector('.issue-strip-text > strong');
      const subEl = strip.querySelector('.issue-strip-sub');
      const warnEl = strip.querySelector('.issue-strip-warn-inline');
      const btnEl = strip.querySelector('.issue-strip-actions button[data-diag-key]');
      if (mode === 'multi_failed' && strongEl && btnEl) {
        strongEl.textContent = `${totalFailed} 项自动补全失败`;
        const parts = [];
        if (bioFailed > 0) parts.push(`补简介 ${bioFailed}`);
        if (imgFailed > 0) parts.push(`补图 ${imgFailed}`);
        if (subEl) subEl.textContent = parts.join(' · ');
        btnEl.setAttribute('data-diag-key', bioFailed > 0 ? 'auto:bio' : 'auto:image');
        if (bioFailed > 0 && imgFailed > 0) btnEl.setAttribute('data-diag-combined', '1');
        else btnEl.removeAttribute('data-diag-combined');
        strip.dataset.stripSig = sig;
        strip.dataset.stripMode = mode;
        strip.hidden = false;
        return;
      }
      if (mode === 'active_failed' && subEl && warnEl && btnEl) {
        subEl.textContent = `排队 ${totalActive}${curArtist ? ` · 当前：${curArtist}` : ''}`;
        warnEl.textContent = `失败 ${totalFailed}`;
        btnEl.setAttribute('data-diag-key', bioFailed > 0 ? 'auto:bio' : 'auto:image');
        if (bioFailed > 0 && imgFailed > 0) btnEl.setAttribute('data-diag-combined', '1');
        else btnEl.removeAttribute('data-diag-combined');
        strip.dataset.stripSig = sig;
        strip.dataset.stripMode = mode;
        strip.hidden = false;
        return;
      }
      if (mode === 'active_only' && subEl) {
        subEl.textContent = `排队 ${totalActive}${curArtist ? ` · 当前：${curArtist}` : ''}${processed > 0 ? ` · 已处理 ${processed}` : ''}`;
        strip.dataset.stripSig = sig;
        strip.dataset.stripMode = mode;
        strip.hidden = false;
        return;
      }
    }

    const hadFocus = document.activeElement instanceof HTMLElement && strip.contains(document.activeElement);
    strip.dataset.stripSig = sig;
    strip.dataset.stripMode = mode;

    strip.replaceChildren();
    if (mode === 'empty') {
      strip.hidden = true;
      if (hadFocus) {
        const fallback = resolveCloseFocusFallback(null);
        if (fallback) fallback.focus({ preventScroll: true });
      }
      return;
    }

    const lead = document.createElement('div');
    lead.className = 'issue-strip-lead';
    const dot = document.createElement('span');
    dot.setAttribute('aria-hidden', 'true');
    const textWrap = document.createElement('div');
    textWrap.className = 'issue-strip-text';
    const actions = document.createElement('div');
    actions.className = 'issue-strip-actions';

    if (mode === 'single' && single) {
      const isDanger = single.reasonKind === 'auth_401' || single.reasonKind === 'storage_error';
      dot.className = isDanger ? 'sem-dot is-danger' : 'sem-dot is-warning';

      const qLabel = document.createElement('strong');
      qLabel.textContent = single.queueLabel || '自动补全';
      const sep1 = document.createElement('span');
      sep1.className = 'issue-strip-sep';
      sep1.textContent = '·';

      const entityHref = safeAdminHref(single.url);
      let entityNode;
      if (entityHref) {
        entityNode = document.createElement('a');
        entityNode.className = 'issue-strip-entity-link';
        entityNode.href = entityHref;
        entityNode.textContent = single.title || '艺人';
      } else {
        entityNode = document.createElement('strong');
        entityNode.textContent = single.title || '艺人';
      }

      const sep2 = document.createElement('span');
      sep2.className = 'issue-strip-sep';
      sep2.textContent = '·';

      const causeSpan = document.createElement('span');
      causeSpan.className = 'issue-strip-sub';
      const attemptsText = Number(single.attempts || 0) > 0
        ? `（已试 ${single.attempts}${single.maxAttempts ? '/' + single.maxAttempts : ''} 次）`
        : '';
      causeSpan.textContent = `${single.error || '重试失败'}${attemptsText}`;

      textWrap.append(qLabel, sep1, entityNode, sep2, causeSpan);

      const desktopActions = document.createElement('div');
      desktopActions.className = 'issue-strip-desktop-actions';

      if (single.retryUrl && safeAdminHref(single.retryUrl)) {
        const retryBtn = document.createElement('button');
        retryBtn.type = 'button';
        retryBtn.className = 'strip-btn';
        retryBtn.setAttribute('data-strip-retry', single.retryUrl);
        retryBtn.textContent = '重试';
        desktopActions.appendChild(retryBtn);
      }
      if (single.diagKey && isValidKey(single.diagKey)) {
        const detailBtn = document.createElement('button');
        detailBtn.type = 'button';
        detailBtn.className = 'strip-btn is-ghost';
        detailBtn.setAttribute('data-diag-key', single.diagKey);
        detailBtn.textContent = '详情';
        desktopActions.appendChild(detailBtn);
      }
      if (single.dismissUrl && safeAdminHref(single.dismissUrl)) {
        const wrap = document.createElement('div');
        wrap.className = 'strip-more-wrap issue-strip-single-extra';
        const moreBtn = document.createElement('button');
        moreBtn.type = 'button';
        moreBtn.id = 'issue-strip-more-btn';
        moreBtn.className = 'strip-btn is-ghost';
        moreBtn.setAttribute('data-strip-more-toggle', '1');
        moreBtn.setAttribute('aria-haspopup', 'menu');
        moreBtn.setAttribute('aria-expanded', 'false');
        moreBtn.setAttribute('aria-label', '更多操作');
        moreBtn.textContent = '⋯';

        const menu = document.createElement('div');
        menu.className = 'diag-popover-menu';
        menu.setAttribute('role', 'menu');
        menu.setAttribute('data-popover-trigger-id', 'issue-strip-more-btn');
        menu.hidden = true;

        const disItem = document.createElement('button');
        disItem.type = 'button';
        disItem.className = 'diag-popover-item';
        disItem.setAttribute('role', 'menuitem');
        disItem.setAttribute('data-strip-dismiss', single.dismissUrl);
        const s1 = document.createElement('strong');
        s1.textContent = '忽略';
        const s2 = document.createElement('span');
        s2.textContent = '不再提醒，直到下次失败';
        disItem.append(s1, s2);
        menu.appendChild(disItem);

        wrap.append(moreBtn, menu);
        desktopActions.appendChild(wrap);
      }
      if (desktopActions.childElementCount > 0) actions.appendChild(desktopActions);

      if (single.diagKey && isValidKey(single.diagKey)) {
        const mobileBtn = document.createElement('button');
        mobileBtn.type = 'button';
        mobileBtn.className = 'strip-btn issue-strip-mobile-action';
        mobileBtn.setAttribute('data-diag-key', single.diagKey);
        mobileBtn.textContent = '处理';
        actions.appendChild(mobileBtn);
      }
    } else if (mode === 'active_failed') {
      dot.className = 'sem-dot is-running';
      const strong = document.createElement('strong');
      strong.textContent = '自动补全进行中';
      const sep1 = document.createElement('span');
      sep1.className = 'issue-strip-sep';
      sep1.textContent = '·';
      const prog = document.createElement('span');
      prog.className = 'issue-strip-sub';
      prog.textContent = `排队 ${totalActive}${curArtist ? ` · 当前：${curArtist}` : ''}`;
      const sep2 = document.createElement('span');
      sep2.className = 'issue-strip-sep';
      sep2.textContent = '·';
      const warn = document.createElement('span');
      warn.className = 'issue-strip-warn-inline';
      warn.textContent = `失败 ${totalFailed}`;
      textWrap.append(strong, sep1, prog, sep2, warn);

      const viewBtn = document.createElement('button');
      viewBtn.type = 'button';
      viewBtn.className = 'strip-btn';
      viewBtn.setAttribute('data-diag-key', bioFailed > 0 ? 'auto:bio' : 'auto:image');
      if (bioFailed > 0 && imgFailed > 0) viewBtn.setAttribute('data-diag-combined', '1');
      viewBtn.textContent = '查看';
      actions.appendChild(viewBtn);
    } else if (mode === 'multi_failed') {
      dot.className = 'sem-dot is-warning';
      const strong = document.createElement('strong');
      strong.textContent = `${totalFailed} 项自动补全失败`;
      textWrap.appendChild(strong);
      const parts = [];
      if (bioFailed > 0) parts.push(`补简介 ${bioFailed}`);
      if (imgFailed > 0) parts.push(`补图 ${imgFailed}`);
      if (parts.length > 0) {
        const sep = document.createElement('span');
        sep.className = 'issue-strip-sep';
        sep.textContent = '·';
        const sub = document.createElement('span');
        sub.className = 'issue-strip-sub';
        sub.textContent = parts.join(' · ');
        textWrap.append(sep, sub);
      }
      const viewBtn = document.createElement('button');
      viewBtn.type = 'button';
      viewBtn.className = 'strip-btn';
      viewBtn.setAttribute('data-diag-key', bioFailed > 0 ? 'auto:bio' : 'auto:image');
      if (bioFailed > 0 && imgFailed > 0) viewBtn.setAttribute('data-diag-combined', '1');
      viewBtn.textContent = '查看并处理';
      actions.appendChild(viewBtn);
    } else {
      dot.className = 'sem-dot is-running';
      const strong = document.createElement('strong');
      strong.textContent = '新确认艺人自动补全进行中';
      const sep = document.createElement('span');
      sep.className = 'issue-strip-sep';
      sep.textContent = '·';
      const sub = document.createElement('span');
      sub.className = 'issue-strip-sub';
      sub.textContent = `排队 ${totalActive}${curArtist ? ` · 当前：${curArtist}` : ''}${processed > 0 ? ` · 已处理 ${processed}` : ''}`;
      textWrap.append(strong, sep, sub);
    }

    lead.append(dot, textWrap);
    strip.appendChild(lead);
    if (actions.childElementCount > 0) strip.appendChild(actions);
    strip.hidden = false;
    if (hadFocus) {
      const nextBtn = strip.querySelector('button:not([disabled]), a[href]');
      if (isFocusableVisible(nextBtn)) nextBtn.focus({ preventScroll: true });
    }
  }

  function syncReviewHubOpsVisibility() {
    const opsSection = document.getElementById('review-hub-ops');
    if (!opsSection) return;
    const rows = opsSection.querySelectorAll('.review-hub-ops-row');
    if (rows.length === 0) {
      opsSection.hidden = true;
      return;
    }
    const countEl = opsSection.querySelector('[data-ops-count], .review-hub-section-count');
    if (countEl) countEl.textContent = `${rows.length} 类提醒`;
  }

  let reviewHubOpsCtrl = null;
  async function reconcileReviewHubOpsAutoQueues() {
    const opsSection = document.getElementById('review-hub-ops');
    if (!opsSection) return;
    reviewHubOpsCtrl?.abort();
    const ctrl = new AbortController();
    reviewHubOpsCtrl = ctrl;
    try {
      const resp = await fetch('/admin/matches/auto-queues/status.json', {
        credentials: 'same-origin',
        signal: ctrl.signal,
      });
      if (!resp.ok) return;
      const combined = await resp.json();
      if (ctrl.signal.aborted || !opsSection.isConnected) return;
      const counts = {
        'auto:bio': Number(combined?.bio?.failed || 0),
        'auto:image': Number(combined?.image?.failed || 0),
      };
      const labels = {
        'auto:bio': (n) => `自动补简介失败 ${n} 位`,
        'auto:image': (n) => `自动补图失败 ${n} 位`,
      };
      for (const key of ['auto:bio', 'auto:image']) {
        const row = opsSection.querySelector(`.review-hub-ops-row[data-ops-diag-key="${key}"]`)
          || opsSection.querySelector(`button[data-diag-key="${key}"]`)?.closest('.review-hub-ops-row');
        if (!row) continue;
        const count = counts[key];
        if (count <= 0) {
          row.remove();
        } else {
          const titleNode = row.querySelector('.review-hub-ops-title');
          if (titleNode) titleNode.textContent = labels[key](count);
        }
      }
      syncReviewHubOpsVisibility();
    } catch (_) {}
  }

  document.addEventListener('032:auto-queue-changed', reconcileReviewHubOpsAutoQueues);

  function notifyAutoQueueStatus(combined) {
    if (!combined) return;
    const bioFailed = Number(combined.bio?.failed || 0);
    const imgFailed = Number(combined.image?.failed || 0);
    state.autoQueueCounts.bio = bioFailed;
    state.autoQueueCounts.image = imgFailed;
    if (!state.open || state.baselineTotal === null) return;
    if (state.currentKey === 'auto:bio' && bioFailed > state.baselineTotal) {
      showUpdateNotice(bioFailed - state.baselineTotal);
    } else if (state.currentKey === 'auto:image' && imgFailed > state.baselineTotal) {
      showUpdateNotice(imgFailed - state.baselineTotal);
    }
  }

  function notifyScanFailureCount(scanKey, failedFiles) {
    if (!state.open || state.baselineTotal === null) return;
    if (state.currentKey === scanKey && failedFiles > state.baselineTotal) {
      showUpdateNotice(failedFiles - state.baselineTotal);
    }
  }

  // Delegated click handlers for .diag-rail triggers & SSR .issue-strip actions
  document.addEventListener('click', (e) => {
    if (!(e.target instanceof Element)) return;

    const moreToggle = e.target.closest('[data-strip-more-toggle]');
    if (moreToggle instanceof HTMLElement) {
      e.stopPropagation();
      const menu = moreToggle.nextElementSibling;
      if (menu && menu.classList.contains('diag-popover-menu')) {
        const willOpen = menu.hidden;
        closeAllPopovers(false);
        menu.hidden = !willOpen;
        moreToggle.setAttribute('aria-expanded', String(willOpen));
        if (willOpen) menu.querySelector('button')?.focus();
      }
      return;
    }

    const retryBtn = e.target.closest('[data-strip-retry]');
    if (retryBtn instanceof HTMLButtonElement) {
      e.preventDefault();
      runStripSingleAction('retry', retryBtn.getAttribute('data-strip-retry') || '', retryBtn);
      return;
    }

    const dismissBtn = e.target.closest('[data-strip-dismiss]');
    if (dismissBtn instanceof HTMLButtonElement) {
      e.preventDefault();
      runStripSingleAction('dismiss', dismissBtn.getAttribute('data-strip-dismiss') || '', dismissBtn);
      return;
    }

    const diagTrigger = e.target.closest('[data-diag-key]');
    if (diagTrigger instanceof HTMLElement) {
      const key = diagTrigger.getAttribute('data-diag-key') || '';
      if (isValidKey(key)) {
        e.preventDefault();
        closeAllPopovers(false);
        openDiagRail(key, {
          trigger: diagTrigger,
          allowQueueTabs: diagTrigger.hasAttribute('data-diag-combined'),
        });
      }
      return;
    }

    if (!e.target.closest('.diag-popover-menu')) {
      closeAllPopovers(false);
    }
  });

  // Mutual exclusion: opening #now-playing closes .diag-rail immediately.
  document.addEventListener('032:nowplaying-opened', () => {
    if (state.open) closeDiagRail({ restoreFocus: false });
  });
  document.addEventListener('click', (e) => {
    if (!state.open || !(e.target instanceof Element)) return;
    if (e.target.closest('#player-btn-queue, #player-btn-lyrics, #np-expand')) {
      closeDiagRail({ restoreFocus: false });
    }
  }, true);

  // Capture-phase Escape handler (wins before shortcuts.js global Esc,
  // but yields to a visible fullscreen player overlay).
  window.addEventListener('keydown', (e) => {
    if (e.key !== 'Escape') return;
    const fsEl = document.getElementById('player-fullscreen');
    if (fsEl && !fsEl.hidden) return;
    if (document.querySelector('.diag-popover-menu:not([hidden])')) {
      e.preventDefault();
      e.stopImmediatePropagation();
      closeAllPopovers(true);
      return;
    }
    if (state.open && railEl) {
      const cs = window.getComputedStyle(railEl);
      if (cs.visibility === 'hidden' || cs.display === 'none') return;
    }
    if (state.open && confirmEl && !confirmEl.hidden) {
      e.preventDefault();
      e.stopImmediatePropagation();
      invalidateClearConfirm();
      document.getElementById('diag-rail-more-btn')?.focus();
      return;
    }
    if (state.open) {
      e.preventDefault();
      e.stopImmediatePropagation();
      closeDiagRail({ restoreFocus: true });
    }
  }, true);

  // PJAX lifecycle: abort and close before swap; check whitelisted ?diag= after swap.
  document.addEventListener('032:pjax-before-swap', () => {
    reviewHubOpsCtrl?.abort();
    reviewHubOpsCtrl = null;
    closeDiagRail({ restoreFocus: false });
  });

  function checkDiagQueryParam() {
    if (state.open) closeDiagRail({ restoreFocus: false });
    const param = (new URLSearchParams(window.location.search).get('diag') || '').trim();
    if (param && isValidKey(param)) {
      openDiagRail(param, { trigger: null });
    }
  }

  document.addEventListener('032:pjax-applied', checkDiagQueryParam);
  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', checkDiagQueryParam, { once: true });
  } else {
    checkDiagQueryParam();
  }

  window.__032Diag = {
    isValidKey,
    open: openDiagRail,
    close: closeDiagRail,
    renderAutoQueueStrip,
    notifyAutoQueueStatus,
    notifyScanFailureCount,
  };
})();
