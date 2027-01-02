/* Duomu Web shell — mounts sidebar and secondary views synchronously before i18n applyDOM and app startup. */
(() => {
  "use strict";
  if (typeof document === "undefined") return;
  const app = document.getElementById("app");
  const main = app?.querySelector("main.main");
  const wb = document.getElementById("v-wb");
  if (!app || !main || !wb) return;
  const brandIcon = document.documentElement?.dataset?.theme === "dark" ? "/icon-dark.svg" : "/icon.svg";
  app.insertAdjacentHTML("afterbegin", `  <aside class="side" id="session-sidebar">
    <header class="side-head">
      <a class="brand" href="${duomuMainRoute.home}">
        <img src="${brandIcon}" alt="">
        <span>Duomu</span>
      </a>
      <div class="side-head-actions">
        <button class="icon-btn" id="quickview-btn" data-i18n-tip="quick.entry" data-i18n-aria="quick.entry" aria-label="速览" data-tip="速览" hidden></button>
        <button class="icon-btn" id="new-btn" data-i18n-tip="side.newAgent" data-i18n-aria="side.newAgent" aria-label="新建 Agent" data-tip="新建 Agent">
          <svg viewBox="0 0 24 24"><path d="M12 5v14M5 12h14"/></svg>
        </button>
      </div>
    </header>

    <nav class="side-nav">
      <div class="nav-duomu-wrap">
        <a class="nav-item" id="nav-duomu" href="${duomuMainRoute.home}">
          <span class="nav-ico"><img src="${brandIcon}" alt=""></span>
          <span class="body"><div class="name" data-i18n="side.chatDuomu">和 Duomu 对话</div><div class="sub" id="nav-duomu-sub" data-i18n="collie.asleep">休眠中</div></span>
          <span class="nav-right"><span class="count-pill attn" id="nav-pending" hidden></span><span class="count-pill" id="nav-queue" hidden></span><span class="dot" id="nav-duomu-dot"></span></span>
        </a>
        <div class="nav-badge-tip" id="nav-duomu-tip" role="tooltip" hidden></div>
      </div>
      <a class="nav-item" id="nav-auto" href="#/auto">
        <span class="nav-ico"><svg viewBox="0 0 24 24"><path d="M4 7h10M4 17h6M18 7h2M14 17h6"/><circle cx="16" cy="7" r="2"/><circle cx="12" cy="17" r="2"/></svg></span>
        <span class="body"><div class="name" data-i18n="side.automation">自动化</div><div class="sub" id="nav-auto-sub" data-i18n="side.autoSub">收件箱 · 定时 · 接入</div></span>
      </a>
    </nav>

    <div class="side-scroll">
      <div class="side-tools">
        <div class="side-search-row">
          <div class="side-search-field input-group" id="side-search-field">
            <svg viewBox="0 0 24 24" aria-hidden="true"><circle cx="11" cy="11" r="8"/><path d="m21 21-4.3-4.3"/></svg>
            <input id="side-search-input" type="search" autocomplete="off" spellcheck="false" placeholder="搜索项目或会话…" data-i18n-placeholder="side.searchPlaceholder" aria-label="搜索项目或会话" data-i18n-aria="side.searchPlaceholder">
            <button type="button" class="side-search-clear" id="side-search-clear" data-tip="清空搜索" data-i18n-tip="side.searchClear" data-i18n-aria="side.searchClear" aria-label="清空搜索" hidden>
              <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M18 6 6 18"/><path d="m6 6 12 12"/></svg>
            </button>
          </div>
          <button type="button" class="icon-btn side-search-fulltext" id="side-search-fulltext" aria-label="搜全文" aria-describedby="side-search-fulltext-tip" aria-expanded="false" aria-pressed="false"></button>
          <span class="nav-badge-tip" id="side-search-fulltext-tip" role="tooltip"><span class="nav-badge-tip-hover"><strong></strong><span class="tip-sub"></span></span></span>
          <button type="button" class="icon-btn side-select-btn" id="side-select-btn" aria-label="多选会话" aria-describedby="side-select-tip" aria-pressed="false">
            <svg viewBox="0 0 24 24" aria-hidden="true"><path d="m3 5 2 2 4-4m-6 9 2 2 4-4m-6 9 2 2 4-4m3-11h9m-9 7h9m-9 7h9"/></svg>
          </button>
          <span class="nav-badge-tip" id="side-select-tip" role="tooltip"><strong>多选会话</strong></span>
          <button type="button" class="icon-btn side-batch-read" id="side-batch-read" aria-label="全部标为已读" aria-describedby="side-batch-read-tip">
            <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M18 6 7 17l-5-5"/><path d="m22 10-7.5 7.5L13 16"/></svg>
            <span class="unread-dot" id="side-batch-unread-dot" hidden></span>
          </button>
          <span class="nav-badge-tip" id="side-batch-read-tip" role="tooltip"><strong>全部标为已读</strong></span>
        </div>
        <div class="side-filter-row">
          <div class="side-views" id="side-view"></div>
          <div class="side-chips" id="side-only" hidden></div>
        </div>
      </div>
      <div id="side-groups"></div>
    </div>
    <div class="side-select-bar" id="side-select-bar" role="toolbar" data-i18n-aria="side.selectBar" aria-label="多选操作" hidden></div>

    <div class="local-app" id="local-app" hidden>
      <a href="#" id="local-app-open"><svg viewBox="0 0 24 24"><rect x="3" y="4" width="18" height="14" rx="2.5"/><path d="M3 8h18M8 21h8"/></svg><span data-i18n="side.localAppOpen">在 Duomu app 中打开</span></a>
      <button class="icon-btn" id="local-app-x" data-i18n-tip="side.localAppDismiss" data-i18n-aria="side.localAppDismiss" data-tip="不再提示" aria-label="不再提示"><svg viewBox="0 0 24 24"><path d="M6 6l12 12M18 6L6 18"/></svg></button>
    </div>
    <footer class="side-foot">
      <div class="foot-devices">
        <a class="foot-status" href="#/devices" id="nav-devices">
          <span class="conn" id="conn"></span><svg class="foot-pill-ico foot-pill-spin" id="foot-pill-spin" viewBox="0 0 24 24" aria-hidden="true"><path d="M21 12a9 9 0 1 1-6.219-8.56"/></svg><span id="herdr-status" class="muted status-text status-text-full">connecting…</span><span id="herdr-status-short" class="muted status-text status-text-short">connecting…</span><span id="foot-pill-narrow" class="foot-pill-text foot-pill-narrow" aria-hidden="true"></span><span id="foot-pill-wide" class="foot-pill-text foot-pill-wide" aria-hidden="true"></span><svg class="foot-pill-ico foot-pill-up" id="foot-pill-up" viewBox="0 0 24 24" aria-hidden="true"><path d="M12 19V5M5 12l7-7 7 7"/></svg>
        </a>
        <button type="button" class="update-note" id="update-note" data-i18n="side.updateNote" hidden>有新版</button>
        <div class="version-tip" id="version-tip" role="tooltip" hidden></div>
      </div>
      <div class="foot-actions">
        <a class="icon-btn" href="#/wb" id="nav-wb" data-i18n-tip="side.workbench" data-i18n-aria="side.workbench" data-tip="工作台" aria-label="工作台">
          <svg viewBox="0 0 24 24"><rect x="4" y="4" width="7" height="7" rx="1.5"/><rect x="13" y="4" width="7" height="7" rx="1.5"/><rect x="4" y="13" width="7" height="7" rx="1.5"/><rect x="13" y="13" width="7" height="7" rx="1.5"/></svg>
        </a>
        <a class="icon-btn" href="#/changelog" id="nav-changelog" data-i18n-tip="side.changelog" data-i18n-aria="side.changelog" data-tip="更新日志" aria-label="更新日志">
          <svg viewBox="0 0 24 24"><path d="M6 22a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h8a2.4 2.4 0 0 1 1.704.706l3.588 3.588A2.4 2.4 0 0 1 20 8v12a2 2 0 0 1-2 2z"/><path d="M14 2v5a1 1 0 0 0 1 1h5"/><path d="M10 9H8"/><path d="M16 13H8"/><path d="M16 17H8"/></svg>
        </a>
        <a class="icon-btn" href="#/devices/machines" id="nav-machines" data-i18n-tip="dev.tabMachines" data-i18n-aria="dev.tabMachines" data-tip="电脑" aria-label="电脑">
          <svg viewBox="0 0 24 24"><rect x="3" y="4" width="13" height="10" rx="1.5"/><path d="M7 18h5M9.5 14v4"/><rect x="17" y="9" width="5" height="11" rx="1.2"/></svg>
        </a>
        <a class="icon-btn" href="#/settings/general" id="nav-prefs" data-i18n-tip="settings.title" data-i18n-aria="settings.title" data-tip="设置" aria-label="设置">
          <svg viewBox="0 0 24 24"><circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.7 1.7 0 0 0 .3 1.8l.1.1a2 2 0 1 1-2.8 2.8l-.1-.1a1.7 1.7 0 0 0-1.8-.3 1.7 1.7 0 0 0-1 1.5V21a2 2 0 1 1-4 0v-.1a1.7 1.7 0 0 0-1.1-1.5 1.7 1.7 0 0 0-1.8.3l-.1.1a2 2 0 1 1-2.8-2.8l.1-.1a1.7 1.7 0 0 0 .3-1.8 1.7 1.7 0 0 0-1.5-1H3a2 2 0 1 1 0-4h.1a1.7 1.7 0 0 0 1.5-1.1 1.7 1.7 0 0 0-.3-1.8l-.1-.1a2 2 0 1 1 2.8-2.8l.1.1a1.7 1.7 0 0 0 1.8.3H9a1.7 1.7 0 0 0 1-1.5V3a2 2 0 1 1 4 0v.1a1.7 1.7 0 0 0 1 1.5 1.7 1.7 0 0 0 1.8-.3l.1-.1a2 2 0 1 1 2.8 2.8l-.1.1a1.7 1.7 0 0 0-.3 1.8V9a1.7 1.7 0 0 0 1.5 1H21a2 2 0 1 1 0 4h-.1a1.7 1.7 0 0 0-1.5 1z"/></svg>
        </a>
        <div class="menu-wrap foot-more-wrap">
          <button type="button" class="icon-btn" id="foot-more" data-menu="foot-menu" aria-haspopup="menu" aria-expanded="false" aria-controls="foot-menu" data-i18n-tip="common.more" data-i18n-aria="common.more" data-tip="更多" aria-label="更多">
            <svg viewBox="0 0 24 24"><circle cx="5" cy="12" r="1.2" fill="currentColor" stroke="none"/><circle cx="12" cy="12" r="1.2" fill="currentColor" stroke="none"/><circle cx="19" cy="12" r="1.2" fill="currentColor" stroke="none"/></svg>
          </button>
          <div class="menu foot-menu" id="foot-menu" role="menu" data-i18n-aria="common.more" aria-label="更多" hidden>
            <div class="foot-menu-folded" data-foot-folded>
              <a class="foot-menu-item" role="menuitem" href="#/wb" id="menu-fold-wb">
                <svg viewBox="0 0 24 24"><rect x="4" y="4" width="7" height="7" rx="1.5"/><rect x="13" y="4" width="7" height="7" rx="1.5"/><rect x="4" y="13" width="7" height="7" rx="1.5"/><rect x="13" y="13" width="7" height="7" rx="1.5"/></svg>
                <span data-i18n="side.workbench">工作台</span>
              </a>
              <a class="foot-menu-item" role="menuitem" href="#/changelog" id="menu-fold-changelog">
                <svg viewBox="0 0 24 24"><path d="M6 22a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h8a2.4 2.4 0 0 1 1.704.706l3.588 3.588A2.4 2.4 0 0 1 20 8v12a2 2 0 0 1-2 2z"/><path d="M14 2v5a1 1 0 0 0 1 1h5"/><path d="M10 9H8"/><path d="M16 13H8"/><path d="M16 17H8"/></svg>
                <span data-i18n="side.changelog">更新日志</span>
              </a>
              <a class="foot-menu-item" role="menuitem" href="#/devices/machines" id="menu-fold-machines">
                <svg viewBox="0 0 24 24"><rect x="3" y="4" width="13" height="10" rx="1.5"/><path d="M7 18h5M9.5 14v4"/><rect x="17" y="9" width="5" height="11" rx="1.2"/></svg>
                <span data-i18n="dev.tabMachines">电脑</span>
              </a>
              <a class="foot-menu-item" role="menuitem" href="#/settings/general" id="menu-fold-prefs">
                <svg viewBox="0 0 24 24"><circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.7 1.7 0 0 0 .3 1.8l.1.1a2 2 0 1 1-2.8 2.8l-.1-.1a1.7 1.7 0 0 0-1.8-.3 1.7 1.7 0 0 0-1 1.5V21a2 2 0 1 1-4 0v-.1a1.7 1.7 0 0 0-1.1-1.5 1.7 1.7 0 0 0-1.8.3l-.1.1a2 2 0 1 1-2.8-2.8l.1-.1a1.7 1.7 0 0 0 .3-1.8 1.7 1.7 0 0 0-1.5-1H3a2 2 0 1 1 0-4h.1a1.7 1.7 0 0 0 1.5-1.1 1.7 1.7 0 0 0-.3-1.8l-.1-.1a2 2 0 1 1 2.8-2.8l.1.1a1.7 1.7 0 0 0 1.8.3H9a1.7 1.7 0 0 0 1-1.5V3a2 2 0 1 1 4 0v.1a1.7 1.7 0 0 0 1 1.5 1.7 1.7 0 0 0 1.8-.3l.1-.1a2 2 0 1 1 2.8 2.8l-.1.1a1.7 1.7 0 0 0-.3 1.8V9a1.7 1.7 0 0 0 1.5 1H21a2 2 0 1 1 0 4h-.1a1.7 1.7 0 0 0-1.5 1z"/></svg>
                <span data-i18n="settings.title">设置</span>
              </a>
            </div>
            <hr class="foot-menu-folded-sep">
            <a class="foot-menu-item" role="menuitem" href="#/devices/connect" id="menu-connect">
              <svg viewBox="0 0 24 24"><path d="M10 13a5 5 0 0 0 7.54.54l3-3a5 5 0 0 0-7.07-7.07l-1.72 1.71"/><path d="M14 11a5 5 0 0 0-7.54-.54l-3 3a5 5 0 0 0 7.07 7.07l1.71-1.71"/></svg>
              <span data-i18n="dev.tabConnect">连接</span>
            </a>
            <a class="foot-menu-item" role="menuitem" href="#/devices/stats" id="menu-stats">
              <svg viewBox="0 0 24 24"><path d="M3 3v16a2 2 0 0 0 2 2h16"/><path d="M7 16v-5"/><path d="M12 16V8"/><path d="M17 16V4"/></svg>
              <span data-i18n="dev.tabStats">统计</span>
            </a>
            <button type="button" class="foot-menu-item" role="menuitem" id="menu-project-scopes" data-scope-sheet-open>
              <svg viewBox="0 0 24 24"><path d="M4 7h10M4 17h6M18 7h2M14 17h6"/><circle cx="16" cy="7" r="2"/><circle cx="12" cy="17" r="2"/></svg>
              <span data-i18n="scopes.menuConfig">项目与话题配置</span>
            </button>
            <a class="foot-menu-item" role="menuitem" href="#/settings/shortcuts">
              <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M10 8h.01"/><path d="M12 12h.01"/><path d="M14 8h.01"/><path d="M16 12h.01"/><path d="M18 8h.01"/><path d="M6 8h.01"/><path d="M7 16h10"/><path d="M8 12h.01"/><rect width="20" height="16" x="2" y="4" rx="2"/></svg>
              <span data-i18n="settings.shortcuts">快捷键</span><kbd class="shortcut-key">?</kbd>
            </a>
            <button type="button" class="foot-menu-item" role="menuitem" id="menu-hard-reload">
              <svg viewBox="0 0 24 24"><path d="M3 12a9 9 0 0 1 9-9 9.75 9.75 0 0 1 6.74 2.74L21 8"/><path d="M21 3v5h-5"/><path d="M21 12a9 9 0 0 1-9 9 9.75 9.75 0 0 1-6.74-2.74L3 16"/><path d="M8 16H3v5"/></svg>
              <span data-i18n="side.hardReload">强制刷新</span>
            </button>
            <button type="button" class="foot-menu-item" role="menuitem" id="feedback-side" data-feedback-open>
              <span data-i18n="feedback.title">反馈问题</span>
            </button>
            <hr>
            <button type="button" class="foot-menu-item danger" role="menuitem" id="logout">
              <svg viewBox="0 0 24 24"><path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4"/><polyline points="16 17 21 12 16 7"/><line x1="21" x2="9" y1="12" y2="12"/></svg>
              <span data-i18n="side.logout">退出</span>
            </button>
          </div>
        </div>
      </div>
    </footer>
    <div class="side-grip" id="side-grip" data-i18n-title="common.dragResizeDbl" title="拖动调整宽度，双击还原"></div>
  </aside>`);
  wb.insertAdjacentHTML("beforebegin", `    <!-- ── automation ── -->
    <section class="view" id="v-auto" hidden>
      <header class="d-head">
        <button type="button" class="icon-btn back" data-i18n-aria="common.back" data-i18n-tip="common.back" aria-label="返回" data-tip="返回"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M15 18l-6-6 6-6"/></svg></button>
        <div class="d-title"><div class="d-name" data-i18n="auto.title">自动化</div><div class="d-meta muted" data-i18n="auto.subtitle">Always-on：事件进来，Duomu 决定谁去做</div></div>
      </header>
      <div class="tabs" id="auto-tabs">
        <button data-tab="inbox" class="on" data-i18n="auto.tabInbox">收件箱</button>
        <button data-tab="events" data-i18n="auto.tabEvents">事件</button>
        <button data-tab="timers" data-i18n="auto.tabTimers">定时</button>
        <button data-tab="memory" data-i18n="auto.tabMemory">记忆</button>
        <button data-tab="kb" id="auto-tab-kb" hidden data-i18n="kb.tabName">知识库</button>
        <button data-tab="hooks" data-i18n="auto.tabHooks">接入</button>
        <button data-tab="settings" data-i18n="auto.tabSettings">设置</button>
      </div>
      <div class="auto-body" id="auto-body"></div>
    </section>

    <!-- ── devices: phones, browsers and computers ── -->
    <section class="view" id="v-devices" hidden>
      <header class="d-head">
        <button type="button" class="icon-btn back" data-i18n-aria="common.back" data-i18n-tip="common.back" aria-label="返回" data-tip="返回"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M15 18l-6-6 6-6"/></svg></button>
        <div class="d-title"><div class="d-name" data-i18n="dev.title">设备</div><div class="d-meta muted" data-i18n="dev.subtitle">这台 hub 管着哪些电脑，谁能连进来</div></div>
        <button type="button" class="d-return-btn" id="stats-return-chat" hidden><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M15 18l-6-6 6-6"/></svg><span data-i18n="dev.returnChat">返回对话</span></button>
      </header>
      <div class="tabs" id="dev-tabs">
        <button data-tab="connect" data-i18n="dev.tabConnect">连接</button>
        <button data-tab="machines" data-i18n="dev.tabMachines">电脑</button>
        <button data-tab="stats" data-i18n="dev.tabStats">统计</button>
      </div>
      <div class="ha-top-alert" id="dev-top-alert" role="status" aria-live="polite" hidden></div>
      <div class="auto-body" id="devices-body"></div>
    </section>

    <!-- ── mobile 5-tab root views (<600px only) ── -->
    <section class="view" id="v-tasks" hidden>
      <div class="v-tasks-host" id="v-tasks-host"></div>
    </section>

    <section class="view" id="v-more" hidden>
      <header class="d-head">
        <button type="button" class="icon-btn back" data-i18n-aria="common.back" data-i18n-tip="common.back" aria-label="返回" data-tip="返回"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M15 18l-6-6 6-6"/></svg></button>
        <div class="d-title"><div class="d-name" data-i18n="mob.tabMore">更多</div></div>
        <span id="mob-more-status" hidden></span>
      </header>
      <div class="mob-more-body" id="more-body"></div>
    </section>

    <section class="view" id="v-today" hidden>
      <header class="d-head">
        <button type="button" class="icon-btn back" data-i18n-aria="common.back" data-i18n-tip="common.back" aria-label="返回" data-tip="返回"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M15 18l-6-6 6-6"/></svg></button>
        <div class="d-title"><div class="d-name" data-i18n="mob.todayTitle">今日</div><div class="d-meta muted"></div></div>
      </header>
      <div class="mob-today-body" id="today-body"></div>
    </section>`);
  wb.insertAdjacentHTML("afterend", `    <!-- ── an agent running in another terminal: read-only, can be taken over ── -->
    <section class="view" id="v-ext" hidden>
      <header class="d-head">
        <button type="button" class="icon-btn back" data-i18n-aria="common.back" data-i18n-tip="common.back" aria-label="返回" data-tip="返回"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M15 18l-6-6 6-6"/></svg></button>
        <div class="d-title">
          <div class="d-name"><span id="x-name"></span><span class="kind" id="x-kind"></span><span class="tag" id="x-tag" data-i18n="ext.readOnly">只读</span></div>
          <div class="d-meta"><span class="status" id="x-status"></span><span class="muted mono session-cwd" id="x-cwd"></span></div>
        </div>
        <div class="hdr-slots" id="ext-hdr-slots" data-hdr-slots hidden></div>
        <div class="seg" id="x-mode-seg" hidden role="tablist" aria-label="历史会话视图" data-i18n-aria="hist.viewSeg">
          <button type="button" role="tab" data-x-mode="chat" class="on" data-i18n="pane.modeChat" aria-selected="true">对话</button>
          <button type="button" role="tab" data-x-mode="screen" data-i18n="pane.modeScreen" aria-selected="false">屏幕</button>
        </div>
        <div class="menu-wrap" id="x-more-wrap">
          <button type="button" class="icon-btn" data-menu="x-more-menu" data-i18n-tip="common.more" data-i18n-aria="common.more" data-tip="更多" aria-label="更多">
            <svg viewBox="0 0 24 24" aria-hidden="true"><circle cx="5" cy="12" r="1"/><circle cx="12" cy="12" r="1"/><circle cx="19" cy="12" r="1"/></svg>
          </button>
          <div class="menu" id="x-more-menu" hidden>
            <button type="button" data-handover-open="ext"><span data-menu-icon="arrow-left-right"></span><span data-i18n="collie.menuSwitchAgent">切换 Agent</span></button>
          </div>
        </div>
        <div class="cwd-tip" id="x-cwd-tip" role="tooltip" hidden></div>
      </header>
      <details class="worker-plan" id="x-plan" hidden></details>
      <div class="viewer chatbg">
        <div class="thread" id="x-thread"></div>
        <div class="working-row" id="x-working" hidden></div>
        <div class="tail-wrap" id="x-tail" hidden>
          <div class="tail-meta-bar" id="x-tail-meta" hidden>
            <div class="tail-meta-info">
              <span class="tail-meta-group">
                <span class="pill plain" data-i18n="hist.tailBadge">只读尾屏快照</span>
                <span id="x-tail-reason"></span>
              </span>
              <span class="tail-meta-sep tail-meta-sep-hide" aria-hidden="true">·</span>
              <span class="tail-meta-group">
                <span class="mono" id="x-tail-time"></span>
                <span class="tail-meta-sep" aria-hidden="true">·</span>
                <span id="x-tail-lines"></span>
              </span>
            </div>
            <span class="fv-copy">
              <button type="button" class="btn small ghost" id="x-tail-copy" command="--copy" commandfor="x-tail-pre">
                <svg viewBox="0 0 24 24" aria-hidden="true"><rect x="8" y="8" width="12" height="12" rx="2"/><path d="M16 8V6a2 2 0 0 0-2-2H6a2 2 0 0 0-2 2v8a2 2 0 0 0 2 2h2"/></svg>
                <span data-i18n="hist.copyTail">复制尾屏</span>
              </button>
              <span class="fv-copy-tip" role="status"></span>
            </span>
          </div>
          <pre class="tail-pre" id="x-tail-pre" tabindex="0"></pre>
          <div class="tail-empty" id="x-tail-empty" hidden>
            <div class="tail-empty-ico" aria-hidden="true">
              <svg viewBox="0 0 24 24"><path d="m4 17 6-6-6-6"/><path d="M12 19h8"/></svg>
            </div>
            <h4 data-i18n="hist.tailEmptyTitle">未留存回收前尾屏</h4>
            <p data-i18n="hist.tailEmptyBody">该会话结束于旧版本或无终端画面，仍可在「对话」页查看记录或继续此会话。</p>
            <button type="button" class="btn small" id="x-tail-back" data-i18n="hist.backToChat">回到对话</button>
          </div>
        </div>
      </div>
      <form class="composer" id="x-composer" hidden>
        <div class="cbox">
          <div class="re-draft" id="x-re-draft" hidden><span class="re-who"></span><span class="re-t"></span><button type="button" data-i18n-tip="common.cancelQuote" data-i18n-aria="common.cancelQuote" data-tip="取消引用" aria-label="取消引用">×</button></div>
          <div class="files" hidden></div>
          <div class="composer-editor">
            <div class="composer-link-preview" aria-hidden="true" hidden></div>
            <textarea id="x-input" rows="1" data-i18n-placeholder="ext.inputPlaceholder" placeholder="发消息给它，它会在原来的窗口里接着做…"></textarea>
          </div>
          <div class="cbar">
            <button type="button" class="icon-btn attach" data-i18n-tip="common.attach" data-i18n-aria="common.attach" data-tip="添加图片或文件" aria-label="添加图片或文件" aria-haspopup="menu" aria-expanded="false"><svg viewBox="0 0 24 24"><path d="M12 5v14M5 12h14"/></svg></button>
            <div class="chips" id="x-chips" hidden>
              <span class="pick chip ro" id="x-model" data-i18n-title="ext.modelReadOnly" title="外部 CLI 会话不支持修改模型" hidden></span>
              <select id="x-effort" data-pick="chip" data-icon="gauge" data-i18n-pick-title="ext.effortTitle" data-title="本次发送的思考强度" hidden></select>
            </div>
            <span class="muted x-hint" id="x-hint"></span>
            <span class="spacer"></span>
            <button class="send" type="submit" data-i18n-tip="common.send" data-i18n-aria="common.send" data-tip="发送" aria-label="发送"><svg viewBox="0 0 24 24"><path d="M12 19V5M5 12l7-7 7 7"/></svg></button>
          </div>
        </div>
        <input type="file" multiple hidden>
      </form>
      <div class="ext-bar">
        <p id="x-note"></p>
        <button class="btn small danger" id="x-stop" data-i18n="common.stop" hidden>停止</button>
        <button class="btn small danger" id="x-forget" data-i18n="common.remove" hidden>移除</button>
        <button class="btn primary small" id="x-takeover" data-i18n="ext.takeover">在 herdr 里接管</button>
      </div>
    </section>

    <!-- ── preferences: this device's look and habits ── -->
    <section class="view" id="v-settings" hidden>
      <header class="d-head">
        <button type="button" class="icon-btn back" data-i18n-aria="common.back" data-i18n-tip="common.back" aria-label="返回" data-tip="返回"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M15 18l-6-6 6-6"/></svg></button>
        <div class="d-title"><div class="d-name" data-i18n="settings.title">设置</div><div class="d-meta muted" id="settings-local-scope" data-i18n="prefs.subtitle" hidden>只影响这台设备上的这个浏览器</div></div>
      </header>
      <nav class="tabs" id="settings-tabs" data-i18n-aria="settings.title" aria-label="设置">
        <a href="#/settings/general" data-settings-tab="general" data-i18n="settings.general">通用</a>
        <a href="#/settings/duomu" data-settings-tab="duomu">Duomu</a>
        <a href="#/settings/scopes" data-settings-tab="scopes" data-i18n="settings.scopes">项目与话题</a>
        <a href="#/settings/shortcuts" data-settings-tab="shortcuts" data-i18n="settings.shortcuts">快捷键</a>
      </nav>
      <div class="auto-body" id="prefs-body" hidden></div>
      <div class="auto-body" id="duomu-settings-body" hidden></div>
      <div class="auto-body" id="scopes-settings-body" hidden></div>
      <div class="auto-body" id="shortcuts-body" hidden></div>
    </section>

    <!-- ── release history ── -->
    <section class="view" id="v-changelog" hidden>
      <header class="d-head">
        <button type="button" class="icon-btn back" data-i18n-aria="common.back" data-i18n-tip="common.back" aria-label="返回" data-tip="返回"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M15 18l-6-6 6-6"/></svg></button>
        <div class="d-title"><div class="d-name" data-i18n="side.changelog">更新日志</div><div class="d-meta muted" id="changelog-version" hidden></div></div>
      </header>
      <div class="auto-body changelog-body" id="changelog-body"></div>
    </section>

    <!-- ── one agent terminal, wrapped ── -->
    <section class="view detail" id="detail" hidden>
      <header class="d-head">
        <button type="button" class="icon-btn back" data-i18n-aria="common.back" data-i18n-tip="common.back" aria-label="返回" data-tip="返回"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M15 18l-6-6 6-6"/></svg></button>
        <div class="d-title">
          <div class="d-name"><span id="d-name"></span><span class="kind" id="d-kind"></span><span class="tag" id="d-worker" hidden></span></div>
          <div class="d-meta"><span class="status" id="d-status"></span><span id="pane-reconnect" role="status"></span><span class="muted mono session-cwd" id="d-cwd"></span><span class="muted ctx" id="d-ctx"></span></div>
        </div>
        <div class="hdr-slots" id="detail-hdr-slots" data-hdr-slots hidden></div>
        <div class="seg" id="mode-seg">
          <button data-mode="chat" data-i18n="pane.modeChat">对话</button>
          <button data-mode="screen" data-i18n="pane.modeScreen">屏幕</button>
          <button data-mode="log" data-i18n="pane.modeLog">日志</button>
        </div>
        <div class="menu-wrap">
          <button class="icon-btn" data-menu="more-menu" data-i18n-tip="common.more" data-i18n-aria="common.more" data-tip="更多" aria-label="更多">
            <svg viewBox="0 0 24 24"><circle cx="5" cy="12" r="1"/><circle cx="12" cy="12" r="1"/><circle cx="19" cy="12" r="1"/></svg>
          </button>
          <div class="menu" id="more-menu" hidden>
            <button data-handover-open="pane" hidden><span data-menu-icon="arrow-left-right"></span><span data-i18n="collie.menuSwitchAgent">切换 Agent</span></button>
            <button data-act="interrupt"><span data-menu-icon="pause"></span><span data-i18n="pane.menuInterrupt">中断 (Ctrl-C)</span></button>
            <button data-act="shell-here"><span data-menu-icon="terminal"></span><span data-i18n="pane.menuShellHere">在这个目录开个终端</span></button>
            <button data-act="copy"><span data-menu-icon="copy"></span><span data-i18n="pane.menuCopyId">复制 pane ID</span></button>
            <hr>
            <button type="button" data-act="stop-worker" class="danger" hidden><span data-menu-icon="circle-x"></span><span data-i18n="pane.stopSession">停止会话</span></button>
            <button data-act="close" class="danger"><span data-menu-icon="x"></span><span data-i18n="pane.menuCloseWs">关闭工作区</span></button>
          </div>
        </div>
        <div class="cwd-tip" id="d-cwd-tip" role="tooltip" hidden></div>
      </header>

      <div class="worker-error" id="worker-error" role="alert" hidden>
        <div class="worker-error-head"><strong id="worker-error-title"></strong><span class="worker-error-acts"><button type="button" class="btn small" id="worker-error-retry" hidden aria-haspopup="listbox" aria-expanded="false"></button><span class="fv-copy"><button type="button" class="btn small ghost" id="worker-error-copy" command="--copy" commandfor="worker-error-text" data-i18n="common.copy">复制</button><span class="fv-copy-tip" role="status"></span></span><button type="button" class="icon-btn" id="worker-error-dismiss" data-i18n-aria="common.close" aria-label="关闭"></button></span></div>
        <pre id="worker-error-text" tabindex="0"></pre>
      </div>
      <details class="worker-plan" id="pane-plan" hidden></details>
      <div class="viewer" id="viewer" data-mode="chat">
        <div class="chat" id="chat">
          <div class="thread" id="thread"></div>
          <div class="live" id="live" hidden></div>
        </div>
        <div class="screen" id="screen" tabindex="-1"></div>
        <div class="screen-sb" id="screen-sb" hidden aria-hidden="true"><div class="screen-sb-thumb" id="screen-sb-thumb"></div></div>
        <div class="screen-hint" id="screen-hint" data-i18n="pane.screenHint">点终端即可输入</div>
        <pre class="log" id="log" tabindex="-1"></pre>
        <button class="jump" id="jump" data-i18n-tip="pane.jumpLatest" data-i18n-aria="pane.jumpLatest" data-tip="回到最新" aria-label="回到最新" hidden><svg viewBox="0 0 24 24"><path d="M12 5v14M6 13l6 6 6-6"/></svg></button>
        <div id="gone" data-i18n="pane.gone" hidden>这个 pane 已经关闭。</div>
      </div>

      <div class="keys" id="keys">
        <button class="screen-only" id="term-kbd" data-i18n-tip="pane.termKbd" data-i18n-aria="pane.termKbd" data-tip="在终端里打字" aria-label="在终端里打字"><svg viewBox="0 0 24 24"><rect x="3" y="6" width="18" height="12" rx="2"/><path d="M7 10h.01M11 10h.01M15 10h.01M7 14h10"/></svg></button>
        <button data-k="esc">Esc</button>
        <button data-k="ctrl+c">^C</button>
        <button class="screen-only" data-queue-send data-i18n-title="pane.queueSendTitle" data-i18n-aria="pane.queueSendAria" title="Ctrl+Enter：立即发送排队消息" aria-label="立即发送排队消息" hidden>Ctrl+↵</button>
        <button data-k="tab">Tab</button>
        <button data-k="shift+tab">⇧Tab</button>
        <button data-k="shift+left" data-i18n-title="pane.shiftLeftTitle" title="Shift+←：展开 Codex 收起的提问">⇧←</button>
        <button data-k="up">↑</button>
        <button data-k="down">↓</button>
        <button data-k="left">←</button>
        <button data-k="right">→</button>
        <button data-k="enter">↵</button>
        <button data-t="1">1</button>
        <button data-t="2">2</button>
        <button data-t="3">3</button>
        <button data-k="backspace">⌫</button>
        <button class="screen-only" id="term-fit" data-i18n="pane.termFit" data-i18n-title="pane.termFitTitle" title="整屏缩到一屏宽 / 放大到能看清">全览</button>
      </div>

      <form class="composer" id="composer">
        <div class="cbox">
          <div class="composer-queue-bar" id="pane-model-queue-bar" role="status" hidden></div>
          <div class="re-draft" id="pane-re-draft" hidden><span class="re-who"></span><span class="re-t"></span><button type="button" data-i18n-tip="common.cancelQuote" data-i18n-aria="common.cancelQuote" data-tip="取消引用" aria-label="取消引用">×</button></div>
          <div class="files" hidden></div>
          <div class="composer-editor">
            <div class="composer-link-preview" aria-hidden="true" hidden></div>
            <textarea id="input" rows="1" data-i18n-placeholder="pane.inputPlaceholder" placeholder="给 agent 发消息…"></textarea>
          </div>
          <div class="cbar">
            <button type="button" class="icon-btn attach" data-i18n-tip="common.attach" data-i18n-aria="common.attach" data-tip="添加图片或文件" aria-label="添加图片或文件" aria-haspopup="menu" aria-expanded="false"><svg viewBox="0 0 24 24"><path d="M12 5v14M5 12h14"/></svg></button>
            <button type="button" class="icon-btn kbd-toggle" id="kbd-toggle" data-i18n-tip="pane.keysTitle" data-i18n-aria="pane.keysTitle" data-tip="按键" aria-label="按键">
              <svg viewBox="0 0 24 24"><rect x="3" y="6" width="18" height="12" rx="2"/><path d="M7 10h.01M11 10h.01M15 10h.01M7 14h10"/></svg>
            </button>
            <div class="chips">
            <span class="pick chip ro" id="p-kind" data-i18n-title="pane.kindReadOnly" title="这个会话的 agent，换不了" hidden></span>
            <span class="pick chip ro" id="p-alias" data-i18n-title="pane.aliasReadOnly" title="Duomu 派出它时用的 alias，换不了" hidden></span>
            <select id="p-model" data-pick="chip" data-i18n-pick-title="pane.modelTitle" data-title="换这个会话的模型" hidden></select>
            <select id="p-effort" data-pick="chip" data-icon="gauge" data-i18n-pick-title="pane.effortTitle" data-title="换这个会话的思考强度" hidden></select>
            </div>
            <span class="spacer"></span>
            <button class="send" type="submit" data-i18n-tip="common.send" data-i18n-aria="common.send" data-tip="发送" aria-label="发送"><svg viewBox="0 0 24 24"><path d="M12 19V5M5 12l7-7 7 7"/></svg></button>
          </div>
        </div>
        <input type="file" multiple hidden>
      </form>
    </section>

    <!-- ── standalone wide-screen file reader (#/file?path=...) ── -->
    <section class="view reader-view" id="v-file" hidden>
      <header class="rv-head">
        <div class="rv-head-inner">
          <div class="rv-title">
            <div class="rv-name-row">
              <h1 id="rv-name"></h1>
              <span class="fv-lang" id="rv-lang" hidden></span>
            </div>
            <p class="muted mono rv-meta" id="rv-path"></p>
          </div>
          <div class="rv-actions">
            <button type="button" class="icon-btn fv-act-btn fv-diff-btn" id="rv-diff" aria-pressed="false" data-dirty="false" data-i18n-aria="reader.viewDiff" data-i18n-tip="reader.viewDiff" aria-label="查看 Git 改动" data-tip="查看 Git 改动" hidden>
              <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M15 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V7Z"/><path d="M9 10h6"/><path d="M12 13V7"/><path d="M9 17h6"/></svg>
            </button>
            <button type="button" class="icon-btn fv-act-btn" id="rv-dl" data-i18n-aria="reader.downloadOrig" data-i18n-tip="reader.downloadOrig" aria-label="下载完整原件" data-tip="下载完整原件" hidden>
              <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M12 4v11M7.5 10.5L12 15l4.5-4.5M5 19h14"/></svg>
            </button>
            <span class="fv-copy" id="rv-copy-wrap" hidden>
              <button type="button" class="icon-btn fv-act-btn fv-copy-btn" id="rv-copy" command="--copy" commandfor="rv-code-src" data-i18n-aria="reader.copyAll" data-i18n-tip="reader.copyAll" aria-label="复制全文" data-tip="复制全文">
                <svg class="ic-copy" viewBox="0 0 24 24" aria-hidden="true"><rect x="8" y="8" width="12" height="12" rx="2"/><path d="M16 8V6a2 2 0 0 0-2-2H6a2 2 0 0 0-2 2v8a2 2 0 0 0 2 2h2"/></svg>
                <svg class="ic-ok" viewBox="0 0 24 24" aria-hidden="true"><path d="M5 12.5l4.5 4.5L19 7.5"/></svg>
              </button>
              <span class="fv-copy-tip" role="status"></span>
            </span>
            <button type="button" class="icon-btn fv-act-btn" id="rv-wrap" aria-pressed="false" data-i18n-aria="reader.wrapToggle" data-i18n-tip="reader.wrapToggle" aria-label="软换行" data-tip="软换行" hidden>
              <svg viewBox="0 0 24 24" aria-hidden="true"><path d="m16 16-3 3 3 3"/><path d="M3 12h14.5a1 1 0 0 1 0 7H13"/><path d="M3 19h6"/><path d="M3 5h18"/></svg>
            </button>
            <a class="btn small rv-home-btn" id="rv-home" href="${duomuMainRoute.home}" data-i18n-title="reader.backHomeTitle" title="返回 Duomu 主界面">
              <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M15 18l-6-6 6-6"/></svg>
              <span data-i18n="reader.backHome">返回主界面</span>
            </a>
          </div>
        </div>
      </header>
      <div class="rv-scroller" id="rv-scroller" tabindex="-1">
        <div class="rv-container" id="rv-body"></div>
      </div>
    </section>`);
  main.insertAdjacentHTML("afterend", `  <!-- a run of replies in the chat with Duomu, beside it -->
  <aside class="runpane" id="run-view" hidden>
    <div class="fv-grip" id="run-grip" data-i18n-title="common.dragResize" title="拖动调整宽度"></div>
    <div class="run-inner">
    <header class="fv-head">
      <button type="button" class="icon-btn fv-back" data-run-close data-i18n-aria="common.back" data-i18n-tip="common.back" aria-label="返回" data-tip="返回"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M15 6l-6 6 6 6"/></svg></button>
      <h3 id="run-title"></h3>
      <div class="fv-actions">
        <button type="button" class="icon-btn fv-act-btn fv-x" data-run-close data-i18n-aria="common.close" data-i18n-tip="common.close" aria-label="关闭" data-tip="关闭"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M6 6l12 12M18 6L6 18"/></svg></button>
      </div>
    </header>
    <div class="viewer chatbg" id="run-body" tabindex="-1">
      <div class="thread" id="run-thread"></div>
    </div>
    <form class="composer" id="run-composer">
      <div class="cbox">
        <div class="re-draft" id="run-re-draft" hidden><span class="re-who"></span><span class="re-t"></span><button type="button" data-i18n-tip="common.cancelQuote" data-i18n-aria="common.cancelQuote" data-tip="取消引用" aria-label="取消引用">×</button></div>
        <div class="opt-link-bar" id="run-opt-link-bar" hidden>
          <button type="button" class="opt-link-target" id="run-opt-link-target" data-i18n-title="chat.optLinkJumpTitle" title="定位到正在回复的选项卡片">
            <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M4 20h4L19 9a2.8 2.8 0 0 0-4-4L4 16z"/><path d="M13.5 6.5l4 4"/></svg>
            <span class="opt-link-label" data-i18n="chat.optLinkLabel">回复选项</span>
            <span class="opt-link-text" id="run-opt-link-text"></span>
          </button>
          <button type="button" class="opt-link-close" id="run-opt-link-close" data-i18n-tip="common.collapse" data-i18n-aria="common.collapse" data-tip="收起" aria-label="收起">
            <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M6 6l12 12M18 6L6 18"/></svg>
          </button>
        </div>
        <div class="files" hidden></div>
        <div class="composer-editor">
          <div class="composer-link-preview" aria-hidden="true" hidden></div>
          <textarea id="run-input" rows="1" data-i18n-placeholder="collie.replyPlaceholder" placeholder="回复…"></textarea>
        </div>
        <div class="cbar">
          <button type="button" class="icon-btn attach" data-i18n-tip="common.attach" data-i18n-aria="common.attach" data-tip="添加图片或文件" aria-label="添加图片或文件" aria-haspopup="menu" aria-expanded="false"><svg viewBox="0 0 24 24"><path d="M12 5v14M5 12h14"/></svg></button>
          <span class="spacer"></span>
          <button class="send has-circle" type="submit" data-i18n-tip="common.send" data-i18n-aria="common.send" data-tip="发送" aria-label="发送"><span class="send-circle" aria-hidden="true"><svg viewBox="0 0 24 24"><path d="M12 19V5M5 12l7-7 7 7"/></svg></span></button>
        </div>
      </div>
      <input type="file" multiple hidden>
    </form>
    </div>
  </aside>
  <!-- a file a message mentions, read-only, beside the conversation -->
  <aside class="filepane" id="file-view" hidden>
    <div class="fv-grip" id="fv-grip" data-i18n-title="common.dragResize" title="拖动调整宽度"></div>
    <div class="fv-inner">
    <header class="fv-head">
      <button type="button" class="icon-btn fv-back" data-fv-close data-i18n-aria="common.back" data-i18n-tip="common.back" aria-label="返回" data-tip="返回"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M15 6l-6 6 6 6"/></svg></button>
      <h3 id="fv-name" tabindex="-1"></h3>
      <span class="fv-lang" id="fv-lang" hidden></span>
      <div class="fv-actions">
        <button type="button" class="icon-btn fv-act-btn fv-diff-btn" id="fv-diff" aria-pressed="false" data-dirty="false" data-i18n-aria="reader.viewDiff" data-i18n-tip="reader.viewDiff" aria-label="查看 Git 改动" data-tip="查看 Git 改动" hidden>
          <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M15 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V7Z"/><path d="M9 10h6"/><path d="M12 13V7"/><path d="M9 17h6"/></svg>
        </button>
        <button type="button" class="icon-btn fv-act-btn" id="fv-dl" data-i18n-aria="reader.downloadOrig" data-i18n-tip="reader.downloadOrig" aria-label="下载完整原件" data-tip="下载完整原件" hidden>
          <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M12 4v11M7.5 10.5L12 15l4.5-4.5M5 19h14"/></svg>
        </button>
        <span class="fv-copy" id="fv-copy-wrap" hidden>
          <button type="button" class="icon-btn fv-act-btn fv-copy-btn" id="fv-copy" command="--copy" commandfor="fv-code-src" data-i18n-aria="reader.copyAll" data-i18n-tip="reader.copyAll" aria-label="复制全文" data-tip="复制全文">
            <svg class="ic-copy" viewBox="0 0 24 24" aria-hidden="true"><rect x="8" y="8" width="12" height="12" rx="2"/><path d="M16 8V6a2 2 0 0 0-2-2H6a2 2 0 0 0-2 2v8a2 2 0 0 0 2 2h2"/></svg>
            <svg class="ic-ok" viewBox="0 0 24 24" aria-hidden="true"><path d="M5 12.5l4.5 4.5L19 7.5"/></svg>
          </button>
          <span class="fv-copy-tip" role="status"></span>
        </span>
        <button type="button" class="icon-btn fv-act-btn" id="fv-wrap" aria-pressed="false" data-i18n-aria="reader.wrapToggle" data-i18n-tip="reader.wrapToggle" aria-label="软换行" data-tip="软换行" hidden>
          <svg viewBox="0 0 24 24" aria-hidden="true"><path d="m16 16-3 3 3 3"/><path d="M3 12h14.5a1 1 0 0 1 0 7H13"/><path d="M3 19h6"/><path d="M3 5h18"/></svg>
        </button>
        <a class="icon-btn fv-act-btn" id="fv-wide" href="#/file" target="_blank" rel="noopener noreferrer" data-i18n-aria="reader.openWide" data-i18n-tip="reader.openWide" aria-label="宽屏阅读" data-tip="宽屏阅读" hidden>
          <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M14 5h5v5M10 14L19 5M19 14v4a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2V7a2 2 0 0 1 2-2h4"/></svg>
        </a>
        <button type="button" class="icon-btn fv-act-btn fv-x" data-fv-close data-i18n-aria="common.close" data-i18n-tip="common.close" aria-label="关闭" data-tip="关闭"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M6 6l12 12M18 6L6 18"/></svg></button>
      </div>
    </header>
    <div class="muted mono" id="fv-path"></div>
    <div id="fv-ancestors" hidden></div>
    <div class="fv-body" id="fv-body"></div>
    </div>
  </aside>
  <div class="ha-pop-scrim" id="ha-pop-scrim" data-ha-act="close-pop" hidden></div>
  <dialog class="sheet ha-pop" id="ha-pop" aria-labelledby="ha-pop-title" tabindex="-1" hidden>
    <div class="sheet-handle ha-pop-handle" aria-hidden="true"></div>
    <header class="sheet-head ha-pop-mobile-head">
      <h3 id="ha-pop-title" data-i18n="haPop.title">连接与主备状态</h3>
      <button type="button" class="icon-btn" id="ha-pop-close" data-ha-act="close-pop" data-i18n-aria="common.close" aria-label="关闭"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M18 6 6 18M6 6l12 12"/></svg></button>
    </header>
    <div class="sheet-body ha-pop-body" id="ha-pop-body"></div>
    <footer class="sheet-foot ha-pop-foot" id="ha-pop-foot">
      <span class="ha-pop-ver" id="ha-pop-ver"></span>
      <button type="button" class="ha-pop-link" data-ha-act="pop-goto-connect"><span data-i18n="haPop.openConnect">连接设置</span><svg viewBox="0 0 24 24" aria-hidden="true"><path d="m9 18 6-6-6-6"/></svg></button>
    </footer>
    <div class="menu" id="ha-pop-menu" role="menu" data-i18n-aria="common.more" aria-label="更多" hidden></div>
  </dialog>
  <section class="ha-recovery-shell" id="ha-recovery-shell" role="alertdialog" aria-live="polite" hidden></section>`);
})();
