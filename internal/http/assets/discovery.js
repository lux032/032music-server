(() => {
  'use strict';
  let cleanup = () => {};
  function init() {
    const root = document.querySelector('[data-discovery]');
    if (root?.dataset.initialized) return;
    cleanup();
    if (!root) return;
    root.dataset.initialized = 'true';
    const controller = new AbortController();
    const { signal } = controller;

    const rgBlocked = root.dataset.rgBlocked === '1';
    const urlParams = new URLSearchParams(window.location.search);
    const urlMode = urlParams.get('mode');
    const urlFilter = urlParams.get('filter');
    let topMode = ['daily', 'gapfill', 'acquiring'].includes(urlMode) ? urlMode : (root.dataset.defaultMode || 'gapfill');
    let tab = topMode === 'acquiring' ? 'acquiring' : 'recommended';
    let filter = topMode === 'gapfill' && ['all', 'artist', 'work', 'possible', 'mapping'].includes(urlFilter) ? urlFilter : 'all';
    let dailyView = 'briefing';
    let dailyLane = 'all';

    let timer, dailyPollTimer, target, trigger, replaceAlbum, busy = false;
    let offset = root.querySelectorAll('[data-rgid]').length;
    let searchSequence = 0, listSequence = 0, dailyViewSeq = 0, settingsSeq = 0;
    let dailyBriefingOffset = 0, dailyHandledOffset = 0;
    let settingsOpener = null;
    let mode = 'owned', snapshot, selected, idempotencyKey, acquisitionTimer, cooldownTimer, acquisitionPolling = false;
    let dailyWasRunning = false;

    const dailyPanel = root.querySelector('[data-daily-panel]');
    const gapfillPanel = root.querySelector('[data-gapfill-panel]');
    const gapfillStatusBar = root.querySelector('[data-gapfill-status-bar]');
    const gapfillTabs = root.querySelector('[data-gapfill-tabs]');
    const gapfillBlocked = root.querySelector('[data-gapfill-blocked]');
    const gapfillChips = root.querySelector('.discovery-chips');
    const controls = root.querySelector('[data-acquisition-controls]');
    const cancelPanel = root.querySelector('[data-task-cancel]');
    const acquireButton = root.querySelector('[data-action="confirm-acquire"]');
    const dialog = root.querySelector('dialog');
    const grid = root.querySelector('[data-discovery-grid]');
    const moreBtn = root.querySelector('[data-action="more"]');
    const message = root.querySelector('[data-discovery-live]');
    const dialogMessage = root.querySelector('[data-discovery-dialog-message]');
    const results = root.querySelector('[data-discovery-results]');
    const compare = root.querySelector('[data-discovery-compare]');
    const search = root.querySelector('[data-discovery-search]');
    const confirm = root.querySelector('[data-discovery-confirm]');

    const dailyBriefing = root.querySelector('[data-daily-briefing]');
    const dailyMoreBriefingBtn = root.querySelector('[data-daily-action="more-briefing"]');
    const dailyWatchlistWrap = root.querySelector('[data-daily-watchlist]');
    const dailyWatchList = root.querySelector('[data-daily-watch-list]');
    const dailyWatchForm = root.querySelector('[data-daily-watch-form]');
    const dailyHandledWrap = root.querySelector('[data-daily-handled]');
    const dailyHandledGrid = root.querySelector('[data-daily-handled-grid]');
    const dailyMoreHandledBtn = root.querySelector('[data-daily-action="more-handled"]');
    const dailyLaneBar = root.querySelector('[data-daily-lane-bar]');
    const dailyStatusText = root.querySelector('[data-daily-status-text]');
    const dailyStatusNote = root.querySelector('[data-daily-status-note]');
    const dailyGapsBox = root.querySelector('[data-daily-gaps]');
    const dailyGapList = root.querySelector('[data-daily-gap-list]');
    const settingsDrawer = root.querySelector('[data-daily-settings-drawer]');
    const settingsBackdrop = root.querySelector('[data-daily-drawer-backdrop]');
    const settingsForm = root.querySelector('[data-daily-settings-form]');
    const settingsMsg = root.querySelector('[data-daily-settings-msg]');
    const aliasForm = root.querySelector('[data-daily-alias-form]');
    const aliasList = root.querySelector('[data-daily-alias-list]');
    const clearFeedWrap = root.querySelector('[data-daily-clear-feed-wrap]');
    const localAliasNote = root.querySelector('[data-daily-local-alias-note]');
    const capNote = root.querySelector('[data-daily-capabilities]');

    const colsInput = root.querySelector('[data-discover-grid-cols]');
    const colsOutput = root.querySelector('[data-discover-grid-output]');
    const colsCapNote = root.querySelector('[data-discover-grid-cap]');

    let chosenCols = Math.min(8, Math.max(2, parseInt(root.dataset.discoverCols || '3', 10) || 3));
    const MIN_CARD_WIDTH = 228;
    function applyGridCols() {
      const sampleGrid = [
        topMode === 'daily' ? (dailyView === 'handled' ? dailyHandledGrid : dailyBriefing?.querySelector('.daily-brief-grid')) : grid
      ].find(el => el && el.clientWidth > 0);
      const width = sampleGrid?.clientWidth || root.clientWidth || window.innerWidth;
      const maxFit = Math.max(1, Math.floor((width + 18) / (MIN_CARD_WIDTH + 18)));
      const eff = Math.min(chosenCols, maxFit);
      root.style.setProperty('--discover-cols', String(chosenCols));
      root.style.setProperty('--discover-cols-eff', String(eff));
      if (colsInput) colsInput.value = String(chosenCols);
      if (colsOutput) colsOutput.textContent = String(chosenCols);
      if (colsCapNote) {
        const capped = eff < chosenCols;
        colsCapNote.textContent = capped ? `当前 ${eff} 列` : '';
        colsCapNote.title = capped ? `当前宽度最多容纳 ${eff} 列；加宽窗口或收起播放面板后按 ${chosenCols} 列显示` : '';
      }
    }
    const resizeObserver = typeof ResizeObserver === 'function' ? new ResizeObserver(() => applyGridCols()) : null;
    resizeObserver?.observe(root);
    applyGridCols();
    colsInput?.addEventListener('input', () => {
      chosenCols = Math.min(8, Math.max(2, parseInt(colsInput.value, 10) || 3));
      document.cookie = `032_discover_cols=${chosenCols}; Path=/; Max-Age=31536000; SameSite=Lax`;
      applyGridCols();
    }, { signal });

    cleanup = () => {
      clearTimeout(timer);
      clearTimeout(dailyPollTimer);
      clearTimeout(acquisitionTimer);
      clearInterval(cooldownTimer);
      resizeObserver?.disconnect();
      ++settingsSeq;
      ++dailyViewSeq;
      controller.abort();
      if (dialog?.open) dialog.close();
      if (settingsDrawer) settingsDrawer.hidden = true;
      if (settingsBackdrop) settingsBackdrop.hidden = true;
    };

    const tzOffset = new Date().getTimezoneOffset(); // minutes, UTC = local + offset
    const browserTzOffsetMinutes = -tzOffset; // minutes east of UTC (e.g. +480 for UTC+8)
    const browserTimezoneName = (() => {
      try { return Intl.DateTimeFormat().resolvedOptions().timeZone || ''; } catch (_) { return ''; }
    })();
    const toLocalHour = utc => (((Math.round((utc * 60 - tzOffset) / 60)) % 24) + 24) % 24;
    const toUtcHour = local => (((Math.round((local * 60 + tzOffset) / 60)) % 24) + 24) % 24;

    const dailyHourSelect = settingsForm?.querySelector('[data-daily-hour-select]');
    if (dailyHourSelect) {
      for (let h = 0; h < 24; h++) dailyHourSelect.append(new Option(String(h).padStart(2, '0') + ':00', String(h)));
    }

    async function request(path, method = 'GET', body) {
      const response = await fetch(path.startsWith('/') ? path : '/admin/discover/' + path, {
        method,
        signal,
        headers: {
          'X-CSRF-Token': document.querySelector('meta[name="csrf-token"]')?.content || '',
          'Content-Type': 'application/json'
        },
        body: body !== undefined ? JSON.stringify(body) : undefined
      });
      const data = await response.json();
      if (!response.ok) {
        const e = new Error(data.error?.message || data.message || '请求失败，请重试');
        e.data = data;
        e.status = response.status;
        e.retryAfter = Number(response.headers.get('Retry-After')) || 0;
        e.message = errors[data.error?.code] || e.message;
        throw e;
      }
      return data;
    }

    const errors = {
      disabled: '获取尚未启用，请前往获取设置完成配置',
      unavailable: '获取服务尚未配置，请前往获取设置',
      acquisition_active: '已有活跃获取任务，请先取消获取任务再忽略',
      jackett_auth: 'Jackett 认证失败，请检查获取设置',
      jackett_unreachable: '无法连接 Jackett，请检查获取设置',
      jackett_failed: 'Jackett 搜索失败，请稍后重试',
      jackett_cooldown: 'Jackett 请求冷却中',
      invalid_settings: '请前往获取设置完成 Jackett 与 qBittorrent 配置',
      qb_auth: 'qBittorrent 认证失败，请修改获取设置',
      qb_unreachable: '无法连接 qBittorrent，请检查连接后重试',
      magnet_only: '不支持磁力',
      pure_v2: '不支持纯 v2 种子',
      not_retryable: '此原因不能重试，请手动关联专辑',
      not_found: '搜索已过期或任务不存在，请重新搜索',
      hash_bound: '该种子已绑定其他获取任务',
      stale: '任务状态已变化，请刷新后重试',
      already_owned: '该发行已在曲库中',
      ignored: '请先恢复该发行',
      idempotency_conflict: '确认请求已变化，请重新搜索'
    };
    const reasons = {
      qb_unreachable: '无法连接 qBittorrent，请检查连接后重试',
      qb_auth: 'qBittorrent 认证失败，请修改获取设置',
      qb_rejected: 'qBittorrent 未接受种子，请重试',
      qb_missing: 'qBittorrent 中未找到任务，请检查后重试或关联专辑',
      torrent_unavailable: '种子暂不可用，请重试',
      library_timeout: '等待入库超时，请检查 MAT 整理及扫描',
      rg_conflict: '文件发行组身份冲突，请检查后关联专辑',
      preexisting_only: '仅检测到任务创建前的文件，请手动关联专辑',
      no_rg_files: '新文件缺少发行组身份，MAT 可能未识别',
      rule_suppressed: '可能受到专辑删除规则抑制，请检查后关联专辑'
    };

    function safeExternalURL(raw) {
      if (!raw || typeof raw !== 'string') return '';
      try {
        const parsed = new URL(raw, window.location.origin);
        if (parsed.protocol === 'https:' || parsed.protocol === 'http:') return parsed.href;
      } catch {}
      return '';
    }

    function element(tag, text, className) {
      const el = document.createElement(tag);
      if (text !== undefined && text !== null) el.textContent = text;
      if (className) el.className = className;
      return el;
    }

    function albumIconSVG() {
      const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
      svg.setAttribute('class', 'icon');
      svg.setAttribute('aria-hidden', 'true');
      const use = document.createElementNS('http://www.w3.org/2000/svg', 'use');
      use.setAttribute('href', (root.dataset.icons || '') + '#icon-albums');
      svg.append(use);
      return svg;
    }

    function announce(text) {
      if (message) message.textContent = text;
    }

    function updateDailyCounts(counts) {
      if (!counts) return;
      root.querySelectorAll('[data-daily-count="active"], [data-daily-count="briefing"]').forEach(el => { el.textContent = counts.active ?? 0; });
      root.querySelectorAll('[data-daily-count="watchlist"]').forEach(el => { el.textContent = counts.watchlist ?? 0; });
      root.querySelectorAll('[data-daily-count="handled"]').forEach(el => { el.textContent = counts.handled ?? 0; });
    }

    function syncTopModeUI() {
      root.querySelectorAll('[data-mode]').forEach(btn => {
        btn.setAttribute('aria-pressed', String(btn.dataset.mode === topMode));
      });
      if (dailyPanel) dailyPanel.hidden = topMode !== 'daily';
      if (gapfillPanel) gapfillPanel.hidden = topMode === 'daily';

      if (topMode === 'acquiring') {
        if (gapfillBlocked) gapfillBlocked.hidden = true;
        if (gapfillStatusBar) gapfillStatusBar.hidden = true;
        if (gapfillChips) gapfillChips.hidden = true;
        if (gapfillTabs) gapfillTabs.hidden = rgBlocked;
        if (grid) grid.hidden = false;
      } else if (topMode === 'gapfill') {
        if (gapfillBlocked) gapfillBlocked.hidden = false;
        if (gapfillStatusBar) gapfillStatusBar.hidden = false;
        if (gapfillTabs) gapfillTabs.hidden = false;
        if (gapfillChips) gapfillChips.hidden = tab !== 'recommended';
        if (grid) grid.hidden = rgBlocked;
        if (moreBtn && rgBlocked) moreBtn.hidden = true;
      }
      applyGridCols();
    }

    /* ---------------- Unified Acquisition Cards (RG + Daily) ---------------- */
    function taskCards(data) {
      const fragment = document.createDocumentFragment();
      const states = {
        QB_SUBMITTING: '提交中',
        DOWNLOADING: '下载中',
        AWAITING_LIBRARY: '等待入库',
        IN_LIBRARY: '已入库',
        DOWNLOADED: '已下载',
        ATTENTION: '需处理',
        CANCELLED: '已取消'
      };
      data.items.forEach(task => {
        const isDaily = task.targetKind === 'daily';
        const card = element('article', '', 'card discovery-card acquisition-card');
        Object.assign(card.dataset, {
          rgid: task.rgid || '',
          dailyItemId: task.dailyItemId ? String(task.dailyItemId) : '',
          targetKind: task.targetKind || 'rg',
          title: task.title,
          artist: task.artist,
          publicId: task.publicId
        });
        card.id = 'acquisition-' + task.publicId;

        const head = element('div', '', 'discovery-card-head');
        const albumHref = !isDaily && task.state === 'IN_LIBRARY' && task.albumId > 0
          ? '/admin/albums/' + task.albumId
          : (!isDaily && task.rgid ? 'https://musicbrainz.org/release-group/' + task.rgid : '');
        const cover = albumHref ? element('a', '', 'discovery-cover') : element('div', '', 'discovery-cover');
        if (albumHref) {
          cover.href = albumHref;
          cover.tabIndex = -1;
          cover.setAttribute('aria-hidden', 'true');
          if (!albumHref.startsWith('/')) { cover.target = '_blank'; cover.rel = 'noopener noreferrer'; }
        }
        cover.append(albumIconSVG());
        if (task.coverUrl) {
          const img = document.createElement('img');
          img.src = task.coverUrl;
          img.alt = '';
          img.loading = 'lazy';
          cover.append(img);
        }
        const stateDone = task.state === 'IN_LIBRARY' || task.state === 'DOWNLOADED';
        cover.append(element('span', states[task.state] || task.state, 'acquisition-state' + (task.state === 'ATTENTION' ? ' is-attention' : stateDone ? ' is-done' : '')));
        if (isDaily) {
          cover.append(element('span', '每日发掘', 'discovery-cover-pill discovery-cover-pill-right is-accent'));
        }

        const copy = element('div', '', 'discovery-card-copy');
        const title = element('h2', '');
        if (albumHref) {
          const link = element('a', task.title);
          link.href = albumHref;
          if (!albumHref.startsWith('/')) { link.target = '_blank'; link.rel = 'noopener noreferrer'; }
          title.append(link);
        } else {
          title.textContent = task.title;
        }
        const torrent = element('p', task.torrentTitle, 'discovery-meta acquisition-torrent');
        torrent.title = task.torrentTitle;
        copy.append(title, element('p', task.artist, 'discovery-artist'), torrent);
        head.append(cover, copy);
        card.append(head);

        if (task.state === 'IN_LIBRARY') {
          card.append(element('p', '专辑已入库 · 检测到 ' + task.detectedCount + ' 首', 'acquisition-note is-done'));
        } else if (task.state === 'DOWNLOADED') {
          card.append(element('p', '已下载完成（无需发行组绑定，整理入库由外部刮削器处理，保留 7 天）', 'acquisition-note is-done'));
        } else if (task.state === 'AWAITING_LIBRARY' && data.watchDisabled) {
          card.append(element('p', '目录监控已关闭，整理后需手动扫描入库。', 'acquisition-note'));
        }

        const actions = element('div', '', 'discovery-card-actions');
        const button = (action, label, primary = false) => {
          const b = element('button', label, primary ? '' : 'secondary');
          b.type = 'button';
          b.dataset.action = action;
          actions.append(b);
        };
        if (task.state === 'ATTENTION') {
          card.append(element('p', reasons[task.attentionReason] || '请检查任务并手动处理', 'acquisition-note is-attention'));
          if (/^(qb_|torrent_)/.test(task.attentionReason)) button('task-retry', '重试', true);
          if (!isDaily) button('task-link', '手动关联专辑', !/^(qb_|torrent_)/.test(task.attentionReason));
          const a = element('a', '获取设置', 'acquisition-note-link');
          a.href = '/admin/settings/acquisition';
          card.append(a);
        }
        if (!['IN_LIBRARY', 'DOWNLOADED', 'CANCELLED'].includes(task.state)) {
          button('task-cancel', '取消获取');
        }
        if (actions.childElementCount) card.append(actions);
        fragment.append(card);
      });
      if (!data.items.length) fragment.append(element('p', '暂无获取任务', 'discovery-empty'));
      return fragment;
    }

    /* ---------------- Daily Discovery Rendering & Actions ---------------- */
    const laneMeta = {
      new_release: { title: '一、新歌提醒', hint: 'MusicButler 关注流 · 不占额度' },
      backlog: { title: '二、库内未听', hint: '与发掘新音乐共享每日额度' },
      explore: { title: '三、发掘新音乐', hint: '硬核验真实发行 · 宁缺毋滥' }
    };

    function buildDailyCard(it, handledMode = false) {
      const card = element('article', '', 'daily-card');
      card.dataset.dailyId = String(it.id);
      card.dataset.title = it.title;
      card.dataset.artist = it.artist;

      const head = element('div', '', 'daily-card-head');
      const cover = element('div', '', 'discovery-cover');
      cover.append(albumIconSVG());
      if (it.coverAvailable && it.coverUrl) {
        const img = document.createElement('img');
        img.src = it.coverUrl;
        img.alt = '';
        img.loading = 'lazy';
        cover.append(img);
      }
      cover.append(element('span', it.releaseType || 'Release', 'discovery-cover-pill'));
      if (it.lane === 'new_release') {
        cover.append(element('span', '新歌', 'discovery-cover-pill discovery-cover-pill-right is-accent'));
      } else if (it.lane === 'explore') {
        cover.append(element('span', '发掘', 'discovery-cover-pill discovery-cover-pill-right'));
      }

      const copy = element('div', '', 'daily-card-copy');
      if (it.badges?.length || handledMode) {
        const row = element('div', '', 'daily-badge-row');
        if (handledMode) {
          row.append(element('span', it.status === 'listened' ? '已听' : '已忽略', 'daily-pill'));
        }
        (it.badges || []).forEach(b => {
          const cls = b.kind === 'accent' ? ' is-accent' : b.kind === 'success' ? ' is-success' : b.kind === 'warning' ? ' is-warning' : '';
          row.append(element('span', b.text, 'daily-pill' + cls));
        });
        copy.append(row);
      }
      const h3 = element('h3', it.title);
      h3.title = it.title;
      const artist = element('p', it.artist, 'discovery-artist');
      artist.title = it.artist;
      const metaParts = [];
      if (it.releaseDate) metaParts.push(it.releaseDate);
      if (it.playCount > 0 && it.lane === 'backlog') metaParts.push(`已播 ${it.playCount} 次`);
      if (handledMode && it.editionDate) metaParts.push(`简报 ${it.editionDate}`);
      const meta = element('p', metaParts.join(' · ') || (it.releaseType || 'Release'), 'discovery-meta');
      copy.append(h3, artist, meta);
      head.append(cover, copy);
      card.append(head);

      if (it.reason) {
        card.append(element('p', it.reason, 'daily-reason'));
      }
      if (it.listenLinks?.length) {
        const links = element('div', '', 'daily-listen-links');
        it.listenLinks.forEach(l => {
          const href = safeExternalURL(l.url);
          if (!href) return;
          const a = element('a', l.label, 'daily-listen-link');
          a.href = href;
          a.target = '_blank';
          a.rel = 'noopener noreferrer';
          links.append(a);
        });
        if (links.childElementCount) card.append(links);
      }

      const actions = element('div', '', 'discovery-card-actions');
      if (handledMode) {
        const btn = element('button', '恢复至简报', 'secondary');
        btn.type = 'button';
        btn.dataset.dailyItemAction = 'restore';
        btn.dataset.dailyId = String(it.id);
        actions.append(btn);
      } else {
        const acqBtn = element('button', '搜种下载');
        acqBtn.type = 'button';
        acqBtn.dataset.dailyAcquire = String(it.id);
        const heardBtn = element('button', '已听', 'secondary');
        heardBtn.type = 'button';
        heardBtn.dataset.dailyItemAction = 'listened';
        heardBtn.dataset.dailyId = String(it.id);
        const ignBtn = element('button', '忽略', 'secondary');
        ignBtn.type = 'button';
        ignBtn.dataset.dailyItemAction = 'ignore';
        ignBtn.dataset.dailyId = String(it.id);
        actions.append(acqBtn, heardBtn, ignBtn);
      }
      card.append(actions);
      return card;
    }

    function scheduleDailyPoll(delayMs = 1500) {
      clearTimeout(dailyPollTimer);
      if (signal.aborted) return;
      dailyPollTimer = setTimeout(() => {
        loadDailyStatus().catch(() => {
          if (dailyWasRunning && !signal.aborted) scheduleDailyPoll(3000);
        });
      }, delayMs);
    }

    async function loadDailyStatus() {
      const data = await request('daily/status.json');
      updateDailyCounts(data.counts);
      const st = data.settings || {};
      const configured = Boolean(st.lbUsername || st.feedSet);
      root.dataset.dailyConfigured = configured ? '1' : '0';

      if (dailyStatusText) {
        if (data.running) {
          dailyStatusText.textContent = '正在刷新每日简报…';
        } else if (!configured) {
          dailyStatusText.textContent = '尚未配置每日发掘来源（ListenBrainz / MusicButler）';
        } else if (st.lastRunAt) {
          dailyStatusText.replaceChildren('上次刷新：');
          const t = document.createElement('time');
          t.dateTime = st.lastRunAt;
          t.textContent = new Date(st.lastRunAt).toLocaleString('zh-CN', { month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit' });
          dailyStatusText.append(t);
        } else {
          dailyStatusText.textContent = '已完成来源配置，点击「立即刷新」生成首期简报';
        }
      }
      if (dailyStatusNote) {
        const parts = [];
        if (st.lbUsername) parts.push('ListenBrainz：' + st.lbUsername);
        if (st.feedSet) parts.push('MusicButler 已配置');
        if (st.enabled && st.scheduleHourUtc >= 0) {
          parts.push('定时：每天 ' + String(toLocalHour(st.scheduleHourUtc)).padStart(2, '0') + ':00');
        } else {
          parts.push('定时已关闭');
        }
        parts.push('共享额度 ' + (st.dailyQuota > 0 ? st.dailyQuota : 3) + ' 条');
        dailyStatusNote.textContent = parts.join(' · ');
      }

      const gaps = st.lastGaps || [];
      if (dailyGapsBox && dailyGapList) {
        dailyGapsBox.hidden = gaps.length === 0;
        dailyGapList.replaceChildren(...gaps.map(g => element('li', g)));
      }

      root.querySelectorAll('[data-daily-action="refresh"], [data-daily-action="more"]').forEach(b => {
        b.disabled = Boolean(data.running);
      });

      clearTimeout(dailyPollTimer);
      const finishedRun = dailyWasRunning && !data.running;
      dailyWasRunning = Boolean(data.running);
      if (finishedRun) {
        await loadDailyView();
        announce('每日发掘刷新完成。');
      }
      if (data.running && !signal.aborted) {
        scheduleDailyPoll(1500);
      }
      return data;
    }

    async function loadDailyView(append = false) {
      const seq = ++dailyViewSeq;
      const targetView = dailyView;
      const targetLane = dailyLane;
      root.querySelectorAll('[data-daily-view]').forEach(b => b.setAttribute('aria-pressed', String(b.dataset.dailyView === targetView)));
      root.querySelectorAll('[data-daily-lane]').forEach(b => b.setAttribute('aria-pressed', String(b.dataset.dailyLane === targetLane)));
      if (dailyLaneBar) dailyLaneBar.hidden = targetView !== 'briefing';
      if (dailyBriefing) dailyBriefing.hidden = targetView !== 'briefing';
      if (dailyWatchlistWrap) dailyWatchlistWrap.hidden = targetView !== 'watchlist';
      if (dailyHandledWrap) dailyHandledWrap.hidden = targetView !== 'handled';
      if (dailyMoreBriefingBtn && (targetView !== 'briefing' || !append)) dailyMoreBriefingBtn.hidden = true;
      if (dailyMoreHandledBtn && (targetView !== 'handled' || !append)) dailyMoreHandledBtn.hidden = true;

      if (targetView === 'briefing') {
        const nextOffset = append ? dailyBriefingOffset : 0;
        const data = await request('daily/editions.json?lane=' + encodeURIComponent(targetLane) + '&limit=14&offset=' + nextOffset);
        if (seq !== dailyViewSeq || dailyView !== targetView || dailyLane !== targetLane) return;
        updateDailyCounts(data.counts);
        if (!append) {
          dailyBriefing.replaceChildren();
          dailyBriefingOffset = 0;
        }
        const editions = data.editions || [];
        if (!append && !editions.length) {
          const box = element('div', '', 'discovery-empty');
          const configured = root.dataset.dailyConfigured === '1';
          box.append(element('h2', configured ? '暂无待处理的发掘简报' : '尚未配置每日发掘'));
          box.append(element('p', configured
            ? '点击「立即刷新」检查今日新歌与未听推荐，或点击「今天再挖一批」追加发掘。'
            : '填写 ListenBrainz 公开用户名或 MusicButler 私有 Feed 地址后即可开始使用，无需重建发行组身份。'));
          const act = element('div', '', 'daily-empty-actions');
          if (!configured) {
            const btn = element('button', '打开每日发掘设置');
            btn.type = 'button';
            btn.dataset.dailyAction = 'open-settings';
            act.append(btn);
          } else {
            const btn = element('button', '立即刷新');
            btn.type = 'button';
            btn.dataset.dailyAction = 'refresh';
            act.append(btn);
          }
          box.append(act);
          dailyBriefing.append(box);
          return;
        }
        editions.forEach(ed => {
          const sec = element('section', '', 'daily-edition');
          const head = element('div', '', 'daily-edition-head');
          head.append(element('h2', ed.editionDate), element('span', `${(ed.items || []).length} 条`, 'daily-edition-meta'));
          sec.append(head);

          if (ed.gaps?.length) {
            const gapDiv = element('div', '', 'daily-gap-alert');
            gapDiv.append(element('strong', '当期数据源缺口'));
            const ul = document.createElement('ul');
            ed.gaps.forEach(g => ul.append(element('li', g)));
            gapDiv.append(ul);
            sec.append(gapDiv);
          }

          const byLane = { new_release: [], backlog: [], explore: [] };
          (ed.items || []).forEach(it => { (byLane[it.lane] || byLane.explore).push(it); });
          ['new_release', 'backlog', 'explore'].forEach(laneKey => {
            const list = byLane[laneKey];
            if (!list.length) return;
            const block = element('div', '', 'daily-lane-block');
            const lHead = element('div', '', 'daily-lane-head');
            lHead.append(element('h3', laneMeta[laneKey].title), element('span', `${list.length} 条 · ${laneMeta[laneKey].hint}`));
            const gridEl = element('div', '', 'daily-brief-grid');
            list.forEach(it => gridEl.append(buildDailyCard(it, false)));
            block.append(lHead, gridEl);
            sec.append(block);
          });
          dailyBriefing.append(sec);
        });
        dailyBriefingOffset = nextOffset + editions.length;
        if (dailyMoreBriefingBtn) dailyMoreBriefingBtn.hidden = editions.length < 14;
      } else if (targetView === 'watchlist') {
        const data = await request('daily/watchlist.json');
        if (seq !== dailyViewSeq || dailyView !== targetView) return;
        updateDailyCounts(data.counts);
        dailyWatchList.replaceChildren();
        const items = data.items || [];
        if (!items.length) {
          const empty = element('div', '', 'discovery-empty');
          empty.append(element('h2', '暂无待查发行'), element('p', '未来发行的条目会自动收录于此，也可在上方手动添加。'));
          dailyWatchList.append(empty);
          return;
        }
        items.forEach(w => {
          const row = element('div', '', 'daily-watch-row');
          const main = element('div', '', 'daily-watch-main');
          const top = element('div', '', 'daily-watch-title');
          top.append(element('span', `${w.artist} — 《${w.title}》`));
          top.append(element('span', w.releaseType || 'Album', 'daily-pill'));
          top.append(element('span', w.source === 'auto' ? '自动收录' : '手动添加', 'daily-pill is-accent'));
          main.append(top);
          main.append(element('p', `预定发行日：${w.releaseDate}` + (w.excludedSingles?.length ? ` · 已记旧单：${w.excludedSingles.join('、')}` : ''), 'daily-watch-meta'));
          if (w.note) main.append(element('p', w.note, 'daily-watch-note'));
          const delBtn = element('button', '移除', 'secondary');
          delBtn.type = 'button';
          delBtn.dataset.dailyWatchDelete = String(w.id);
          row.append(main, delBtn);
          dailyWatchList.append(row);
        });
      } else if (targetView === 'handled') {
        const nextOffset = append ? dailyHandledOffset : 0;
        const data = await request('daily/handled.json?limit=60&offset=' + nextOffset);
        if (seq !== dailyViewSeq || dailyView !== targetView) return;
        updateDailyCounts(data.counts);
        if (!append) {
          dailyHandledGrid.replaceChildren();
          dailyHandledOffset = 0;
        }
        const items = data.items || [];
        if (!append && !items.length) {
          const empty = element('div', '', 'discovery-empty');
          empty.append(element('h2', '暂无已处理条目'), element('p', '在简报中标记「已听」或「忽略」的条目会归档在这里，随时可恢复。'));
          dailyHandledGrid.append(empty);
          return;
        }
        items.forEach(it => dailyHandledGrid.append(buildDailyCard(it, true)));
        dailyHandledOffset = nextOffset + items.length;
        if (dailyMoreHandledBtn) dailyMoreHandledBtn.hidden = items.length < 60;
      }
      applyGridCols();
    }

    async function openSettingsDrawer() {
      if (!settingsDrawer || !settingsBackdrop) return;
      const seq = ++settingsSeq;
      settingsOpener = document.activeElement instanceof HTMLElement ? document.activeElement : null;
      settingsMsg.textContent = '';
      settingsDrawer.hidden = false;
      settingsBackdrop.hidden = false;
      settingsForm?.elements.lbUsername?.focus();
      try {
        const data = await request('daily/settings.json');
        if (seq !== settingsSeq || settingsDrawer.hidden || signal.aborted) return;
        const st = data.settings || {};
        settingsForm.elements.lbUsername.value = st.lbUsername || '';
        settingsForm.elements.lbServerUrl.value = st.lbServerUrl || '';
        settingsForm.elements.musicbutlerFeedUrl.value = '';
        settingsForm.elements.musicbutlerFeedUrl.placeholder = st.feedSet ? '已配置，留空保留当前 Feed 地址' : '未配置（粘贴私有 Feed 地址）';
        if (clearFeedWrap) clearFeedWrap.hidden = !st.feedSet;
        if (settingsForm.elements.clearFeed) settingsForm.elements.clearFeed.checked = false;
        settingsForm.elements.enabled.checked = Boolean(st.enabled);
        settingsForm.elements.scheduleHour.value = st.scheduleHourUtc >= 0 ? String(toLocalHour(st.scheduleHourUtc)) : '-1';
        settingsForm.elements.dailyQuota.value = st.dailyQuota > 0 ? String(st.dailyQuota) : '';
        if (localAliasNote) {
          localAliasNote.textContent = `已自动融合本地曲库 ${data.localAliasCount || 0} 组艺人别名；以下仅需补充未入库或跨平台的多名义艺人。`;
        }
        if (capNote) {
          capNote.textContent = [
            'AI 模型：' + (data.aiConfigured ? '已配置（用于跨圈扩展与理由）' : '未配置（已自动降级为纯目录核验）'),
            '联网搜索：' + (data.webSearchConfigured ? '已配置' : '未配置'),
            '搜种下载：' + (data.acquisitionEnabled ? '已启用' : '未启用')
          ].join(' · ');
        }
        renderAliasGroups(data.aliasGroups || []);
      } catch (e) {
        if (seq !== settingsSeq || settingsDrawer.hidden || e.name === 'AbortError') return;
        settingsMsg.textContent = e.message;
      }
    }

    function closeSettingsDrawer() {
      ++settingsSeq;
      if (settingsDrawer) settingsDrawer.hidden = true;
      if (settingsBackdrop) settingsBackdrop.hidden = true;
      if (settingsOpener?.isConnected) settingsOpener.focus();
      settingsOpener = null;
    }

    function renderAliasGroups(groups) {
      if (!aliasList) return;
      aliasList.replaceChildren();
      if (!groups.length) {
        aliasList.append(element('li', '尚未添加外部别名等价组。', 'daily-help'));
        return;
      }
      groups.forEach(g => {
        const li = element('li', '', 'daily-alias-item');
        li.append(element('span', (g.names || []).join(' = ')));
        const del = element('button', '删除', 'secondary');
        del.type = 'button';
        del.dataset.dailyAliasDelete = String(g.groupId);
        li.append(del);
        aliasList.append(li);
      });
    }

    settingsBackdrop?.addEventListener('click', closeSettingsDrawer, { signal });
    document.addEventListener('keydown', e => {
      if (!settingsDrawer || settingsDrawer.hidden) return;
      if (e.key === 'Escape') {
        e.preventDefault();
        closeSettingsDrawer();
        return;
      }
      if (e.key === 'Tab') {
        const focusable = [...settingsDrawer.querySelectorAll('button,input,select,textarea,a[href],[tabindex]:not([tabindex="-1"])')]
          .filter(el => !el.disabled && !el.hidden && el.getClientRects().length);
        if (!focusable.length) return;
        const first = focusable[0], last = focusable.at(-1);
        if (!settingsDrawer.contains(document.activeElement)) {
          e.preventDefault();
          (e.shiftKey ? last : first).focus();
        } else if (e.shiftKey && document.activeElement === first) {
          e.preventDefault();
          last.focus();
        } else if (!e.shiftKey && document.activeElement === last) {
          e.preventDefault();
          first.focus();
        }
      }
    }, { signal });

    settingsForm?.addEventListener('submit', async e => {
      e.preventDefault();
      const f = settingsForm.elements;
      const hourVal = parseInt(f.scheduleHour.value, 10);
      const scheduleHourUtc = hourVal >= 0 ? toUtcHour(hourVal) : -1;
      const quotaRaw = f.dailyQuota.value.trim();
      const dailyQuota = quotaRaw === '' ? 0 : parseInt(quotaRaw, 10);
      settingsMsg.textContent = '正在保存…';
      try {
        await request('daily/settings', 'POST', {
          enabled: f.enabled.checked,
          lbUsername: f.lbUsername.value.trim(),
          lbServerUrl: f.lbServerUrl.value.trim(),
          musicbutlerFeedUrl: f.musicbutlerFeedUrl.value.trim(),
          clearFeed: Boolean(f.clearFeed?.checked),
          scheduleHourUtc,
          tzOffsetMinutes: browserTzOffsetMinutes,
          timezoneName: browserTimezoneName,
          dailyQuota
        });
        f.musicbutlerFeedUrl.value = '';
        settingsMsg.textContent = '已保存。';
        await loadDailyStatus();
        await loadDailyView();
        announce('每日发掘设置已保存。');
      } catch (err) {
        settingsMsg.textContent = err.message;
      }
    }, { signal });

    aliasForm?.addEventListener('submit', async e => {
      e.preventDefault();
      const raw = aliasForm.elements.aliasInput.value.trim();
      if (!raw) return;
      const names = raw.split(/[\/,，、=]+/).map(s => s.trim()).filter(Boolean);
      try {
        await request('daily/aliases', 'POST', { names });
        aliasForm.elements.aliasInput.value = '';
        const data = await request('daily/settings.json');
        renderAliasGroups(data.aliasGroups || []);
        announce('已添加艺人别名等价组。');
      } catch (err) {
        settingsMsg.textContent = err.message;
      }
    }, { signal });

    dailyWatchForm?.addEventListener('submit', async e => {
      e.preventDefault();
      const f = dailyWatchForm.elements;
      const excludedSingles = f.excludedSingles.value.split(/[\/,，、]+/).map(s => s.trim()).filter(Boolean);
      try {
        await request('daily/watchlist', 'POST', {
          artist: f.artist.value.trim(),
          title: f.title.value.trim(),
          releaseType: f.releaseType.value,
          releaseDate: f.releaseDate.value,
          excludedSingles,
          note: f.note.value.trim()
        });
        dailyWatchForm.reset();
        await loadDailyView();
        announce('已加入即将发行待查清单。');
      } catch (err) {
        announce(err.message);
      }
    }, { signal });

    /* ---------------- Shared Jackett Search & Dialog ---------------- */
    async function searchTorrents(force = false) {
      const sequence = ++searchSequence;
      snapshot = undefined;
      selected = undefined;
      idempotencyKey = undefined;
      acquireButton.disabled = true;
      results.replaceChildren();
      clearInterval(cooldownTimer);
      dialogMessage.textContent = '正在搜索…';
      try {
        const endpoint = mode === 'acquire-daily'
          ? 'daily/' + target.dailyItemId + '/search'
          : 'rg/' + target.rgid + '/search';
        const data = await request(endpoint, 'POST', { q: search.elements.q.value, force });
        if (sequence !== searchSequence || !dialog.open) return;
        snapshot = data.searchId;
        const group = element('div', '', 'acquisition-results');
        group.setAttribute('role', 'radiogroup');
        group.setAttribute('aria-label', '种子候选');
        data.results
          .map((result, index) => ({ result, index }))
          .sort((a, b) => (b.result.seeders ?? -1) - (a.result.seeders ?? -1))
          .forEach(({ result: r, index }) => {
            const label = element('label', '', 'acquisition-result');
            const radio = document.createElement('input');
            radio.type = 'radio';
            radio.name = 'torrent';
            radio.value = index;
            radio.disabled = r.magnetOnly;
            radio.addEventListener('change', () => { selected = index; acquireButton.disabled = false; });
            label.append(radio, element('strong', r.title));
            label.append(element('span', [r.category || '分类未知', r.size == null ? '体积未知' : (r.size / 1048576).toFixed(1) + ' MB', (r.seeders ?? '未知') + ' 做种', (r.peers ?? '未知') + ' 下载', (r.grabs ?? '未知') + ' 完成', r.publishedAt || '日期未知'].join(' · ')));
            label.append(element('span', [...(r.badges || []), ...(r.downloadFactor === 0 ? ['FREELEECH'] : []), ...(r.magnetOnly ? ['不支持磁力'] : [])].join(' · ')));
            group.append(label);
          });
        results.append(group);
        dialogMessage.textContent = data.results.length ? '请选择一个种子，不会自动选中。' : '没有找到种子，请更换关键词。';
      } catch (e) {
        if (e.name === 'AbortError' || sequence !== searchSequence) return;
        showDialogError(e);
      }
    }

    function showDialogError(error) {
      clearInterval(cooldownTimer);
      dialogMessage.textContent = error.message;
      if (!error.retryAfter) return;
      const until = Date.now() + error.retryAfter * 1000;
      const tick = () => {
        const seconds = Math.max(0, Math.ceil((until - Date.now()) / 1000));
        dialogMessage.textContent = seconds ? error.message + '，请等待 ' + seconds + ' 秒' : error.message + '，可以重新搜索';
        if (!seconds) clearInterval(cooldownTimer);
      };
      tick();
      cooldownTimer = setInterval(tick, 1000);
    }

    function newKey() {
      if (globalThis.crypto?.randomUUID) return crypto.randomUUID();
      return 'xxxxxxxx-xxxx-4xxx-yxxx-xxxxxxxxxxxx'.replace(/[xy]/g, c => {
        const n = crypto.getRandomValues(new Uint8Array(1))[0] % 16;
        return (c === 'x' ? n : (n & 3) | 8).toString(16);
      });
    }

    function cardIndex(card = trigger?.closest('article[data-rgid], article[data-subject-id]')) {
      return [...(grid?.querySelectorAll('article[data-rgid], article[data-subject-id]') || [])].indexOf(card);
    }

    function restoreFocus(index) {
      const active = document.activeElement;
      if (active?.isConnected && active !== document.body && (dialog.open || !dialog.contains(active))) return;
      const cards = [...(grid?.querySelectorAll('article[data-rgid], article[data-subject-id]') || [])];
      const fallback = dialog.open
        ? dialog.querySelector('button:not(:disabled)')
        : [...(cards[Math.min(Math.max(index, 0), cards.length - 1)]?.querySelectorAll('button:not(:disabled)') || [])].find(button => button.getClientRects().length) || root.querySelector('[data-tab="' + tab + '"]');
      fallback?.focus();
    }

    async function load(append = false, focusIndex = cardIndex(document.activeElement?.closest('article[data-rgid], article[data-subject-id]')), { restore = true } = {}) {
      const sequence = ++listSequence;
      if (gapfillChips) gapfillChips.hidden = topMode !== 'gapfill' || tab !== 'recommended';
      root.querySelectorAll('[data-tab]').forEach(b => b.setAttribute('aria-pressed', String(b.dataset.tab === tab)));
      root.querySelectorAll('[data-filter]').forEach(b => b.setAttribute('aria-pressed', String(b.dataset.filter === filter)));

      let data;
      if (tab === 'acquiring' && rgBlocked) {
        data = await request('acquisitions.json');
        data.counts = { acquiring: data.items.length };
      } else {
        data = await request('items.json?tab=' + (tab === 'recommended' && ['possible', 'mapping'].includes(filter) ? filter : tab) + '&source=' + (tab === 'recommended' && ['artist', 'work'].includes(filter) ? filter : 'all') + '&limit=60&offset=' + (append ? offset : 0));
      }
      if (sequence !== listSequence) return;
      let content;
      if (tab === 'acquiring') content = taskCards(data);
      else {
        const fragment = document.createElement('template');
        fragment.innerHTML = data.html;
        content = fragment.content;
      }
      if (!append) grid.replaceChildren();
      grid.append(content);
      const empty = grid.querySelector('.discovery-empty p');
      if (empty && tab === 'recommended' && filter === 'work') {
        empty.textContent = Number(data.counts.mapping) > 0
          ? '作品来源的推荐需要先确认对应关系：在“待确认对应”中点“是这张”后会出现在这里。'
          : '暂无来自作品的推荐。作品需绑定 Bangumi 条目，并在刷新目录后找到对应的发行。';
      }
      offset = (append ? offset : 0) + data.items.length;
      if (moreBtn) moreBtn.hidden = (tab === 'acquiring' && rgBlocked) || data.items.length < 60;
      if (data.counts) {
        Object.entries(data.counts).forEach(([key, value]) => {
          root.querySelectorAll('[data-count="' + key + '"]').forEach(el => { el.textContent = value; });
          if (key === 'recommended') {
            root.querySelectorAll('[data-gapfill-count="recommended"]').forEach(el => { el.textContent = value; });
          }
        });
      }
      applyGridCols();
      if (restore) restoreFocus(focusIndex);
    }

    function close() { dialog.close(); }
    dialog.addEventListener('close', () => {
      ++searchSequence;
      clearInterval(cooldownTimer);
      if (trigger?.isConnected) trigger.focus();
      else if (topMode !== 'daily') restoreFocus(target?.cardIndex ?? 0);
    }, { signal });

    function open(card, button, comparing, acquiring = false, dailyItemId = null) {
      mode = dailyItemId ? 'acquire-daily' : acquiring ? 'acquire' : button.dataset.action === 'task-link' ? 'link' : 'owned';
      const isAcq = acquiring || Boolean(dailyItemId);
      controls.hidden = !isAcq;
      cancelPanel.hidden = true;
      acquireButton.disabled = true;
      target = {
        rgid: card.dataset.rgid || '',
        dailyItemId: dailyItemId || '',
        title: card.dataset.title,
        artist: card.dataset.artist,
        publicId: card.dataset.publicId,
        cardIndex: cardIndex(card)
      };
      trigger = button;
      results.replaceChildren();
      compare.replaceChildren();
      confirm.hidden = true;
      dialogMessage.textContent = '';
      root.querySelector('[data-discovery-target]').textContent = target.title;
      search.hidden = comparing;
      if (comparing) compare.append(card.querySelector('[data-possible]').cloneNode(true));
      compare.querySelector('[data-possible]')?.removeAttribute('hidden');
      search.elements.q.value = isAcq ? [card.dataset.artist, target.title].filter(Boolean).join(' ') : target.title;
      search.querySelector('label').textContent = isAcq ? 'JPopsuki 搜索关键词' : '搜索本地专辑';
      const modeNote = root.querySelector('[data-acquisition-mode-note]');
      if (modeNote) {
        modeNote.textContent = dailyItemId
          ? '每日发掘下载无需 MusicBrainz 发行组绑定；下载完成后将标记为「已下载」，由外部刮削器整理入库。'
          : '请核对艺人、标题与版本。下载后仍需整理并扫描入库。';
      }
      root.querySelector('#discovery-dialog-title').textContent = isAcq ? '获取发行' : comparing ? '核对可能已有的发行' : '关联本地专辑';
      dialog.showModal();
      (comparing ? dialog.querySelector('[data-action="same"]') : search.elements.q)?.focus();
    }

    async function owned(albumId, confirmReplace = false) {
      try {
        await request(mode === 'link' ? '/admin/acquisitions/' + target.publicId + '/link' : 'rg/' + target.rgid + '/owned', 'POST', { albumId, confirmReplace });
        close();
        await load(false, target.cardIndex);
        announce('已关联本地专辑，推荐和计数已更新。');
      } catch (e) {
        if (e.status === 409 && e.data.error?.code === 'replaces_rg') {
          replaceAlbum = albumId;
          confirm.hidden = false;
          root.querySelector('[data-discovery-replace]').textContent = '将把该专辑的发行组由 ' + e.data.currentRg + ' 改为 ' + target.rgid;
          confirm.querySelector('button').focus();
        } else throw e;
      }
    }

    root.addEventListener('submit', async event => {
      if (event.target !== search) return;
      event.preventDefault();
      if (mode === 'acquire' || mode === 'acquire-daily') { await searchTorrents(); return; }
      const sequence = ++searchSequence;
      dialogMessage.textContent = '正在搜索…';
      results.replaceChildren();
      confirm.hidden = true;
      try {
        const response = await fetch('/admin/options/albums?q=' + encodeURIComponent(search.elements.q.value) + '&discovery=1', { signal });
        if (!response.ok) throw new Error('搜索失败，请重试');
        const albums = await response.json();
        if (sequence !== searchSequence || !dialog.open) return;
        albums.forEach(album => {
          const b = document.createElement('button');
          b.type = 'button';
          b.dataset.action = 'select-album';
          b.dataset.albumId = album.id;
          b.textContent = album.label + ' · ' + (album.year || '年份未知') + ' · ' + album.trackCount + ' 首' + (album.currentRg ? ' · 已关联发行组 ' + album.currentRg : ' · 尚无发行组');
          results.append(b);
        });
        dialogMessage.textContent = albums.length ? '选择与该发行一致的本地专辑。' : '没有找到本地专辑，请更换关键词。';
      } catch (e) { if (e.name !== 'AbortError') dialogMessage.textContent = e.message; }
    }, { signal });

    /* ---------------- Unified Click Delegation ---------------- */
    document.addEventListener('click', async event => {
      const b = event.target.closest('button');
      if (!b || !document.querySelector('.discovery-main')?.contains(b)) return;
      if (b.dataset.dailyAction === 'open-settings') { await openSettingsDrawer(); return; }
      if (b.dataset.dailyAction === 'close-settings') { closeSettingsDrawer(); return; }
      if (!root.contains(b) || busy) return;
      try {
        if (b.dataset.mode) {
          topMode = b.dataset.mode;
          if (topMode === 'acquiring') {
            tab = 'acquiring';
            syncTopModeUI();
            await load();
            return;
          }
          if (topMode === 'gapfill') {
            if (tab === 'acquiring') tab = 'recommended';
            syncTopModeUI();
            if (!rgBlocked) await load();
            return;
          }
          syncTopModeUI();
          await loadDailyStatus();
          await loadDailyView();
          return;
        }
        if (b.dataset.dailyView) { dailyView = b.dataset.dailyView; await loadDailyView(); return; }
        if (b.dataset.dailyLane) { dailyLane = b.dataset.dailyLane; await loadDailyView(); return; }
        if (b.dataset.dailyAcquire) {
          const card = b.closest('article[data-daily-id]');
          open(card, b, false, true, b.dataset.dailyAcquire);
          return;
        }
        if (b.dataset.dailyAction === 'more-briefing' || b.dataset.dailyAction === 'more-handled') {
          busy = true;
          b.disabled = true;
          await loadDailyView(true);
          return;
        }
        if (b.dataset.dailyAction === 'refresh' || b.dataset.dailyAction === 'more') {
          busy = true;
          b.disabled = true;
          await request('daily/refresh', 'POST', {
            trigger: b.dataset.dailyAction === 'more' ? 'more' : 'manual',
            tzOffsetMinutes: browserTzOffsetMinutes,
            timezoneName: browserTimezoneName
          });
          dailyWasRunning = true;
          try {
            await loadDailyStatus();
          } catch (pollErr) {
            scheduleDailyPoll(3000);
            throw pollErr;
          }
          announce(b.dataset.dailyAction === 'more' ? '正在追加挖掘新推荐…' : '已开始刷新今日简报…');
          return;
        }
        if (b.dataset.dailyItemAction) {
          busy = true;
          const card = b.closest('article[data-daily-id]');
          card?.setAttribute('aria-busy', 'true');
          try {
            await request('daily/items/' + b.dataset.dailyId + '/' + b.dataset.dailyItemAction, 'POST');
            await loadDailyView();
            const msgMap = { listened: '已标记为已听，永久不再重复推荐。', ignore: '已忽略，可在「已处理」中恢复。', restore: '已恢复至简报。' };
            announce(msgMap[b.dataset.dailyItemAction] || '已更新。');
          } finally {
            card?.removeAttribute('aria-busy');
          }
          return;
        }
        if (b.dataset.dailyWatchDelete) {
          busy = true;
          await request('daily/watchlist/' + b.dataset.dailyWatchDelete, 'DELETE');
          await loadDailyView();
          announce('已从待查清单移除。');
          return;
        }
        if (b.dataset.dailyAliasDelete) {
          busy = true;
          await request('daily/aliases/' + b.dataset.dailyAliasDelete, 'DELETE');
          const data = await request('daily/settings.json');
          renderAliasGroups(data.aliasGroups || []);
          announce('已删除艺人别名等价组。');
          return;
        }

        if (b.dataset.tab) {
          tab = b.dataset.tab;
          topMode = tab === 'acquiring' ? 'acquiring' : 'gapfill';
          syncTopModeUI();
          await load();
          return;
        }
        if (b.dataset.filter) { filter = b.dataset.filter; await load(); return; }
        const action = b.dataset.action, card = b.closest('article[data-rgid], article[data-subject-id]'), focusIndex = cardIndex(card);
        if (!action) return;
        if (action === 'close') { close(); return; }
        if (action === 'schedule' && scheduleForm) {
          const openForm = scheduleForm.hidden;
          scheduleForm.hidden = !openForm;
          b.setAttribute('aria-expanded', String(openForm));
          if (openForm) scheduleForm.elements.enabled.focus();
          return;
        }
        if (action === 'acquire') { open(card, b, false, true); return; }
        if (action === 'force-search') { await searchTorrents(true); return; }
        if (action === 'task-cancel') { open(card, b, false); search.hidden = true; cancelPanel.hidden = false; root.querySelector('#discovery-dialog-title').textContent = '取消获取任务'; cancelPanel.querySelector('button').focus(); return; }
        if (action === 'owned' || action === 'compare' || action === 'task-link') { open(card, b, action === 'compare'); return; }
        busy = true;
        b.disabled = true;
        if (action.startsWith('mapping-')) {
          const group = b.closest('[data-subject-id]');
          const subject = group.dataset.subjectId;
          const options = action === 'mapping-reject-all'
            ? [...group.querySelectorAll('[data-option-rgid]')].map(el => el.dataset.optionRgid)
            : [b.closest('[data-option-rgid]')?.dataset.optionRgid || card?.dataset.rgid];
          let reranked = true, processed = 0, failure;
          (group || card)?.setAttribute('aria-busy', 'true');
          announce('正在保存对应并更新推荐…');
          try {
            for (const rgid of options) {
              const decision = action === 'mapping-confirm' ? 'confirm' : 'reject';
              const data = await request('mapping/' + subject + '/' + rgid + '/' + decision, action === 'mapping-restore' ? 'DELETE' : 'POST');
              reranked &&= data.reranked;
              processed++;
            }
          } catch (error) { failure = error; }
          finally { await load(false, focusIndex); }
          if (failure) announce('已处理 ' + processed + '/' + options.length + ' 项 · ' + failure.message);
          else announce(reranked ? '对应已更新。' : '对应已更新，排名将在下次刷新时更新');
          return;
        }
        if (action === 'confirm-acquire') {
          if (selected === undefined || !snapshot) return;
          idempotencyKey ||= newKey();
          const acquirePath = mode === 'acquire-daily'
            ? 'daily/' + target.dailyItemId + '/acquire'
            : 'rg/' + target.rgid + '/acquire';
          try {
            await request(acquirePath, 'POST', { searchId: snapshot, resultIdx: selected, idempotencyKey });
            close();
            if (mode === 'acquire-daily') {
              await loadDailyView();
              const acqData = await request('acquisitions.json');
              root.querySelectorAll('[data-count="acquiring"]').forEach(el => { el.textContent = acqData.items.length; });
            } else {
              await load();
            }
            announce('已交给 qBittorrent');
          } catch (e) {
            if (e.data?.error?.code === 'hash_bound') {
              dialogMessage.textContent = e.message;
              if (e.data.publicId) {
                const a = element('a', '查看绑定任务');
                a.href = '#acquisition-' + e.data.publicId;
                a.addEventListener('click', () => {
                  (async () => {
                    close();
                    topMode = 'acquiring';
                    tab = 'acquiring';
                    syncTopModeUI();
                    await load();
                    document.getElementById('acquisition-' + e.data.publicId)?.scrollIntoView();
                  })().catch(err => announce(err.message));
                });
                dialogMessage.append(' · ', a);
              } else if (mode !== 'acquire-daily') {
                await load();
              }
            } else throw e;
          }
        }
        if (action === 'task-retry') { await request('/admin/acquisitions/' + card.dataset.publicId + '/retry', 'POST'); await load(); announce('已安排重试'); }
        if (action === 'confirm-task-cancel') { await request('/admin/acquisitions/' + target.publicId + '/cancel', 'POST'); close(); await load(); announce('已取消本地追踪，未删除 qBittorrent 任务'); }
        if (action === 'ignore' || action === 'restore') { await request('rg/' + card.dataset.rgid + '/ignore', action === 'ignore' ? 'POST' : 'DELETE'); await load(false, focusIndex); announce(action === 'ignore' ? '已忽略该发行，可在已忽略中恢复。' : '已恢复推荐。'); }
        if (action === 'same' || action === 'select-album') await owned(Number(b.dataset.albumId));
        if (action === 'confirm-replace') await owned(replaceAlbum, true);
        if (action === 'not-same') {
          await request('rg/' + target.rgid + '/not-same', 'POST', { albumId: Number(b.dataset.albumId) });
          b.closest('[data-current-rg]').remove();
          await load(false, target.cardIndex);
          announce('已记住：不是同一发行。');
          if (!compare.querySelector('[data-action="same"]')) {
            compare.replaceChildren();
            search.hidden = false;
            dialogMessage.textContent = '已完成对比。可以搜索其他本地专辑，或关闭后查看推荐。';
            search.elements.q.focus();
          }
        }
        if (action === 'more') await load(true);
        if (action === 'refresh' || action === 'cancel') {
          await request(action === 'refresh' ? 'refresh' : 'refresh/cancel', 'POST');
          if (action === 'refresh') previousStatus = 'running';
          await poll();
        }
        if (action === 'refresh-full') {
          if (!window.confirm('将重新向 MusicBrainz 请求所有艺人的发行，艺人较多时需要较长时间。确定继续？')) return;
          await request('refresh', 'POST', { full: true });
          previousStatus = 'running';
          await poll();
          announce('已开始全部重新抓取。');
        }
      } catch (e) {
        if (e.name !== 'AbortError') {
          if (dialog.open) showDialogError(e);
          else announce(e.message);
        }
      } finally {
        busy = false;
        b.disabled = b === acquireButton
          ? selected === undefined || !snapshot
          : (b.dataset.action === 'refresh' && previousStatus === 'running')
            || ((b.dataset.dailyAction === 'refresh' || b.dataset.dailyAction === 'more') && dailyWasRunning);
      }
    }, { signal });

    dialog.addEventListener('keydown', e => {
      if (e.key !== 'Tab') return;
      const focusable = [...dialog.querySelectorAll('button,input,a[href]')].filter(el => !el.disabled && el.getClientRects().length);
      const first = focusable[0], last = focusable.at(-1);
      if (e.shiftKey && document.activeElement === first) { e.preventDefault(); last.focus(); }
      if (!e.shiftKey && document.activeElement === last) { e.preventDefault(); first.focus(); }
    }, { signal });

    /* ---------------- Gap-Fill Schedule & Poll ---------------- */
    let previousStatus, scheduleFilled = false;
    const scheduleForm = root.querySelector('[data-discovery-schedule]');
    const hourSelect = scheduleForm?.querySelector('[data-hour-select]');
    if (hourSelect) {
      for (let h = 0; h < 24; h++) hourSelect.append(new Option(String(h).padStart(2, '0') + ':00', String(h)));
    }
    function renderSchedule(v) {
      if (!v || !scheduleForm) return;
      const text = root.querySelector('[data-discovery-schedule-text]');
      if (!text) return;
      text.replaceChildren();
      const labels = { 1: '每天', 3: '每 3 天', 7: '每周', 14: '每 2 周', 30: '每月' };
      if (!v.enabled) text.append('定时刷新已关闭');
      else {
        text.append('定时：' + (labels[v.intervalDays] || '每 ' + v.intervalDays + ' 天') + ' ' + String(toLocalHour(v.runHourUtc)).padStart(2, '0') + ':00');
        if (v.nextRunAt) {
          text.append(' · 下次 ');
          const t = document.createElement('time');
          t.dateTime = v.nextRunAt;
          t.textContent = new Date(v.nextRunAt).toLocaleString('zh-CN', { month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit' });
          text.append(t);
        }
      }
      text.append(' · 数据复用 ' + v.cacheDays + ' 天');
      if (!scheduleFilled || scheduleForm.hidden) {
        scheduleForm.elements.enabled.checked = v.enabled;
        scheduleForm.elements.intervalDays.value = String(v.intervalDays);
        scheduleForm.elements.hour.value = String(toLocalHour(v.runHourUtc));
        scheduleForm.elements.cacheDays.value = String(v.cacheDays);
        scheduleFilled = true;
      }
    }
    scheduleForm?.addEventListener('submit', async event => {
      event.preventDefault();
      const f = scheduleForm.elements;
      try {
        const data = await request('schedule', 'POST', {
          enabled: f.enabled.checked,
          intervalDays: Number(f.intervalDays.value),
          runHourUtc: toUtcHour(Number(f.hour.value)),
          cacheDays: Number(f.cacheDays.value)
        });
        scheduleFilled = false;
        renderSchedule(data.schedule);
        announce('定时设置已保存。');
        scheduleForm.hidden = true;
        const toggle = root.querySelector('[data-action="schedule"]');
        toggle?.setAttribute('aria-expanded', 'false');
        toggle?.focus();
      } catch (e) { announce(e.message); }
    }, { signal });

    async function poll() {
      if (rgBlocked) return;
      clearTimeout(timer);
      try {
        const s = await request('status.json');
        const status = root.querySelector('[data-discovery-status]');
        if (!status) return;
        status.replaceChildren();
        if (s.status === 'running') status.textContent = '刷新中：' + s.processed + ' / ' + s.total;
        else {
          status.append('目录更新时间：');
          if (s.finishedAt) {
            const time = document.createElement('time');
            time.dateTime = s.finishedAt;
            time.dataset.localTime = '';
            time.textContent = s.finishedAt;
            status.append(time);
          } else status.append('尚未刷新');
          if (s.errorMessage && s.errorMessage !== s.bangumi) status.append(' · ' + s.errorMessage);
          if (s.status === 'cancelled') status.append(' · 已取消');
        }
        status.append(' · MusicBrainz · ' + (s.bangumi || 'Bangumi'));
        renderSchedule(s.schedule);
        const cancelBtn = root.querySelector('[data-action="cancel"]');
        const refreshBtn = root.querySelector('[data-action="refresh"]');
        if (cancelBtn) cancelBtn.hidden = s.status !== 'running';
        if (refreshBtn) refreshBtn.disabled = s.status === 'running';
        if (previousStatus === 'running' && s.status !== 'running') {
          await load();
          announce(s.errorMessage || '目录刷新已结束。');
        }
        previousStatus = s.status;
        if (!signal.aborted && s.status === 'running') timer = setTimeout(poll, 1000);
      } catch (e) { if (e.name !== 'AbortError') announce(e.message); }
    }

    root.addEventListener('error', event => {
      if (event.target.matches('.discovery-cover img')) event.target.remove();
    }, { signal, capture: true });

    async function pollAcquisitions() {
      clearTimeout(acquisitionTimer);
      if (signal.aborted || acquisitionPolling || document.hidden) return;
      acquisitionPolling = true;
      const pollingTab = tab;
      try {
        if (!dialog.open && !busy && !grid?.contains(document.activeElement)) {
          if (topMode === 'acquiring' && pollingTab === 'acquiring' && grid.querySelector('[data-action="task-cancel"]')) {
            const pages = Math.max(1, Math.ceil(offset / 60));
            await load(false, undefined, { restore: false });
            for (let page = 1; page < pages && tab === pollingTab && topMode === 'acquiring' && !signal.aborted; page++) {
              await load(true, undefined, { restore: false });
            }
          } else if (topMode !== 'acquiring') {
            const data = await request('acquisitions.json');
            root.querySelectorAll('[data-count="acquiring"]').forEach(el => { el.textContent = data.items.length; });
          }
        }
      } catch (e) { if (e.name !== 'AbortError') announce(e.message); }
      finally {
        acquisitionPolling = false;
        if (!signal.aborted && !document.hidden) acquisitionTimer = setTimeout(pollAcquisitions, 20000);
      }
    }
    document.addEventListener('visibilitychange', () => {
      clearTimeout(acquisitionTimer);
      if (!document.hidden) pollAcquisitions();
    }, { signal });
    acquisitionTimer = setTimeout(pollAcquisitions, 20000);

    syncTopModeUI();
    if (topMode === 'daily') {
      loadDailyStatus().then(() => loadDailyView()).catch(e => announce(e.message));
    } else if (topMode === 'acquiring' || (topMode === 'gapfill' && filter !== 'all' && !rgBlocked)) {
      load().catch(e => announce(e.message));
    }
    if (!rgBlocked) poll();
  }
  document.addEventListener('DOMContentLoaded', init);
  document.addEventListener('032:pjax-applied', init);
  if (document.readyState !== 'loading') init();
})();
