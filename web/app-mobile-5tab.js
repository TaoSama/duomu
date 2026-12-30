// Mobile 5-Tab navigation shell, session drawer, Tasks root host, and live badges (< 600px).
duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get isMobile5Tab() { return isMobile5Tab; },
    get syncMobile5Tab() { return syncMobile5Tab; },
    get syncMobileDrawerForRoute() { return syncMobileDrawerForRoute; },
    get renderMobileChatBadge() { return renderMobileChatBadge; },
    get updateMobileBadges() { return updateMobileBadges; },
    get openMobileDrawer() { return openMobileDrawer; },
    get closeMobileDrawer() { return closeMobileDrawer; },
    get isMobileDrawerOpen() { return isMobileDrawerOpen; },
    get mountTasksView() { return mountTasksView; },
    get unmountTasksView() { return unmountTasksView; },
    get homeTaskPanel() { return homeTaskPanel; },
    get mobile5TabFallbackHash() { return mobile5TabFallbackHash; },
    get refreshMobile5TabForLang() { return refreshMobile5TabForLang; },
    get unreadInboxCount() { return unreadInboxCount; },
  };

  const t = (key, fallback, vars) => shared.tx(key, fallback, vars);
  const mobile5TabMQ = typeof matchMedia === "function"
    ? matchMedia("(max-width: 599.98px), (max-width: 1000px) and (max-height: 500px) and (pointer: coarse)")
    : { matches: false };
  const compactSideMQ = typeof matchMedia === "function"
    ? matchMedia("(min-width: 600px) and (max-width: 1000px) and (min-height: 501px) and (pointer: coarse)")
    : { matches: false };

  const app = (0, shared.$)("#app");
  const mainEl = (0, shared.$)("main.main");
  const side = (0, shared.$)("#session-sidebar");
  const duomuBack = (0, shared.$)("#v-duomu > .d-head > .back");
  const taskPanel = (0, shared.$)("#task-panel");
  const taskWrap = taskPanel?.parentElement || null;
  const tasksHost = (0, shared.$)("#v-tasks-host");

  let drawerOpen = false;
  let drawerOpener = null;
  let drawerRouteHash = "";
  let lastChatHash = duomuMainRoute.home;
  let lastActiveTab = "";

  const isMobile5Tab = () => !!mobile5TabMQ.matches;
  const isMobileDrawerOpen = () => drawerOpen;

  // ── Mount 5-Tab bar, drawer scrim, and drawer close button ──
  const TAB_DEFS = [
    { id: "today", icon: "sun", key: "mob.tabToday", zh: "今日" },
    { id: "tasks", icon: "list-checks", key: "mob.tabTasks", zh: "任务" },
    { id: "chat", icon: null, key: "mob.tabChat", zh: "对话" },
    { id: "inbox", icon: "inbox", key: "mob.tabInbox", zh: "收件箱" },
    { id: "more", icon: "ellipsis", key: "mob.tabMore", zh: "更多" },
  ];

  let tabbar = document.getElementById("mob-tabbar");
  if (!tabbar && app) {
    tabbar = document.createElement("nav");
    tabbar.id = "mob-tabbar";
    tabbar.className = "mob-tabbar";
    tabbar.setAttribute("aria-label", t("mob.navLabel", "主导航"));
    tabbar.innerHTML = TAB_DEFS.map((tab) => `
      <a class="mob-tab" href="${duomuMainRoute.home}" data-mob-tab="${tab.id}">
        <span class="mob-tab-ico">${tab.icon ? shared.ico(tab.icon) : ""}<span class="mob-tab-badge" id="mob-badge-${tab.id}" hidden></span></span>
      </a>`).join("");
    // Reuse the inline brand artwork so theme changes need no image reload.
    const mark = document.querySelector("#boot-logo svg");
    for (const host of [
      tabbar.querySelector('[data-mob-tab="chat"] .mob-tab-ico'),
      document.querySelector("#v-duomu .d-name"),
      document.querySelector("#v-more .d-title"),
    ]) {
      const logo = mark.cloneNode(true);
      logo.classList.add("mob-logo");
      host.prepend(logo);
    }
    app.append(tabbar);
  }

  let scrim = document.getElementById("mob-drawer-scrim");
  if (!scrim && app) {
    scrim = document.createElement("div");
    scrim.id = "mob-drawer-scrim";
    scrim.className = "mob-drawer-scrim";
    scrim.setAttribute("aria-hidden", "true");
    scrim.hidden = true;
    app.append(scrim);
  }

  let drawerCloseBtn = document.getElementById("mob-drawer-close");
  const sideActions = (0, shared.$)(".side-head-actions");
  if (!drawerCloseBtn && sideActions) {
    drawerCloseBtn = document.createElement("button");
    drawerCloseBtn.type = "button";
    drawerCloseBtn.id = "mob-drawer-close";
    drawerCloseBtn.className = "icon-btn";
    drawerCloseBtn.setAttribute("aria-label", t("mob.closeSessions", "关闭会话列表"));
    drawerCloseBtn.dataset.tip = t("mob.closeSessions", "关闭会话列表");
    drawerCloseBtn.innerHTML = shared.ico("x");
    sideActions.append(drawerCloseBtn);
  }

  function tabHref(id) {
    if (id === "today") return shared.wbOn?.() ? "#/wb" : "#/today";
    if (id === "tasks") return "#/tasks";
    if (id === "chat") return lastChatHash || duomuMainRoute.home;
    if (id === "inbox") return "#/auto/inbox";
    return "#/more";
  }

  function resolveActiveTab() {
    const view = shared.view;
    if (view === "today") return "today";
    if (view === "wb") {
      const cur = shared.current || "";
      if (cur === "_/messages") return "inbox";
      return !cur || cur === "_/completed/all" || cur.startsWith("_/item/") ? "today" : "more";
    }
    if (view === "tasks") return "tasks";
    if (view === "collie" || view === "pane" || view === "ext") return "chat";
    if (view === "auto") return shared.autoTab === "inbox" ? "inbox" : "more";
    if (view === "more" || view === "devices" || view === "settings" || view === "changelog") return "more";
    return lastActiveTab || "chat";
  }

  function syncTabbarDOM() {
    if (!tabbar) return;
    const on = isMobile5Tab();
    document.body.classList.toggle("mob-5tab", on);
    if (!on) {
      closeMobileDrawer({ restoreFocus: false });
      return;
    }
    const active = resolveActiveTab();
    lastActiveTab = active;
    tabbar.setAttribute("aria-label", t("mob.navLabel", "主导航"));
    for (const def of TAB_DEFS) {
      const link = tabbar.querySelector(`[data-mob-tab="${def.id}"]`);
      if (!link) continue;
      // Writing the same value again still costs a style pass.
      const href = tabHref(def.id), text = t(def.key, def.zh);
      if (link.getAttribute("href") !== href) link.setAttribute("href", href);
      if (link.getAttribute("aria-label") !== text) link.setAttribute("aria-label", text);
      if (def.id !== active) link.removeAttribute("aria-current");
      else if (!link.hasAttribute("aria-current")) link.setAttribute("aria-current", "page");
    }
  }

  function rememberChatRoute() {
    const h = shared.normHash?.(location.hash) || location.hash;
    if (shared.view === "collie") lastChatHash = duomuMainRoute.home;
    else if (shared.view === "pane" && h.startsWith("#/p/")) lastChatHash = h;
    else if (shared.view === "ext" && (h.startsWith("#/x/") || h.startsWith("#/h/"))) lastChatHash = h;
  }

  const BACK_SVG = '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M15 18l-6-6 6-6"/></svg>';
  function syncDuomuHeaderButton() {
    const on = isMobile5Tab();
    // While away the drawer is no landmark either; its content is out of reach by CSS.
    if (on && !drawerOpen && document.body.classList.contains("show-main")) side?.setAttribute("role", "none");
    else side?.removeAttribute("role");
    if (!duomuBack) return;
    if (on) {
      if (duomuBack.dataset.mobDrawerBtn !== "1") {
        duomuBack.dataset.mobDrawerBtn = "1";
        duomuBack.innerHTML = shared.ico("panel-left");
      }
      const label = t("mob.sessions", "会话列表");
      duomuBack.setAttribute("aria-label", label);
      duomuBack.dataset.tip = label;
      duomuBack.setAttribute("aria-expanded", String(drawerOpen));
      duomuBack.setAttribute("aria-controls", "session-sidebar");
    } else if (duomuBack.dataset.mobDrawerBtn === "1") {
      delete duomuBack.dataset.mobDrawerBtn;
      duomuBack.innerHTML = BACK_SVG;
      const backLabel = t("common.back", "返回");
      duomuBack.setAttribute("aria-label", backLabel);
      duomuBack.dataset.tip = backLabel;
      duomuBack.removeAttribute("aria-expanded");
      duomuBack.removeAttribute("aria-controls");
    }
  }

  // With its key: a reload translates the page once more after the first paint.
  function setTitle(el, [key, zh]) {
    el?.setAttribute("data-i18n", key);
    if (el) el.textContent = t(key, zh);
  }

  function syncAutoHeader() {
    const vAuto = (0, shared.$)("#v-auto");
    if (!vAuto) return;
    const titleEl = vAuto.querySelector(":scope > .d-head .d-name");
    const metaEl = vAuto.querySelector(":scope > .d-head .d-meta");
    const mobile = isMobile5Tab();
    if (!mobile) delete vAuto.dataset.mobRoot;
    if (!mobile && metaEl) {
      metaEl.textContent = t("auto.subtitle", "Always-on：事件进来，Duomu 决定谁去做");
      metaEl.hidden = false;
    }
    if (!mobile && !shared.hostedPage) return setTitle(titleEl, ["auto.title", "自动化"]);
    const tab = shared.autoTab || "inbox";
    if (mobile) vAuto.dataset.mobRoot = tab === "inbox" ? "1" : "0";
    const TITLES = {
      inbox: ["auto.tabInbox", "收件箱"],
      timers: ["auto.tabTimers", "定时"],
      hooks: ["auto.tabHooks", "接入"],
      kb: ["kb.tabName", "知识库"],
      events: ["auto.tabEvents", "事件"],
      memory: ["auto.tabMemory", "记忆"],
      settings: ["auto.tabSettings", "设置"],
    };
    setTitle(titleEl, TITLES[tab] || ["auto.title", "自动化"]);
    if (mobile && metaEl) metaEl.hidden = true;
  }

  // Inside the workbench the tabs are gone, so the title names the page.
  function syncDevHeader() {
    setTitle((0, shared.$)("#v-devices > .d-head .d-name"), shared.hostedPage ? ["dev.tabMachines", "电脑"] : ["dev.title", "设备"]);
  }

  function syncWorkbenchRootMarker() {
    const vWb = (0, shared.$)("#v-wb");
    if (!vWb) return;
    const isTodayRoot = isMobile5Tab() && shared.view === "wb" && (!shared.current || shared.current === "");
    vWb.dataset.mobTodayRoot = isTodayRoot ? "1" : "0";
  }

  // ── Session Drawer open / close ──
  function openMobileDrawer(opener = duomuBack) {
    if (!isMobile5Tab() || !side) return;
    drawerOpener = opener || document.activeElement;
    drawerRouteHash = shared.normHash?.(location.hash) || location.hash;
    drawerOpen = true;
    // First: it measures the page, which anything written before would make stale.
    if (mainEl) shared.setInert(mainEl, true);
    shared.trackOverlay(side, null, () => closeMobileDrawer());
    document.body.classList.add("mob-drawer-open");
    if (scrim) scrim.hidden = false;
    side.setAttribute("aria-modal", "true");
    syncDuomuHeaderButton();
    shared.tabShell.afterPaint(() => { if (drawerOpen) shared.renderSide?.(); });
    requestAnimationFrame(() => {
      if (drawerOpen) (drawerCloseBtn || (0, shared.$)("#side-search-input"))?.focus({ preventScroll: true });
    });
  }

  function closeMobileDrawer({ restoreFocus = true } = {}) {
    if (!drawerOpen) return;
    drawerOpen = false;
    shared.untrackOverlay(side);
    drawerRouteHash = "";
    document.body.classList.remove("mob-drawer-open");
    if (scrim) scrim.hidden = true;
    side?.removeAttribute("aria-modal");
    syncDuomuHeaderButton();
    const opener = drawerOpener;
    drawerOpener = null;
    if (mainEl) shared.setInert(mainEl, false);
    if (restoreFocus && opener?.isConnected && !opener.hidden) opener.focus({ preventScroll: true });
  }

  // Close drawer and release main.inert on any real route navigation (e.g. browser Back),
  // while keeping drawer open when an overlay on the same route (Quickview / Launcher) closes.
  function syncMobileDrawerForRoute(nextHash) {
    if (!drawerOpen) return;
    const cur = nextHash != null ? nextHash : (shared.normHash?.(location.hash) || location.hash);
    if (!isMobile5Tab() || cur !== drawerRouteHash) {
      closeMobileDrawer({ restoreFocus: false });
    }
  }

  scrim?.addEventListener("click", () => closeMobileDrawer());
  drawerCloseBtn?.addEventListener("click", () => closeMobileDrawer());
  side?.addEventListener("click", (e) => {
    if (!drawerOpen || !isMobile5Tab()) return;
    const link = e.target.closest('a[href^="#/"]');
    if (!link) return;
    closeMobileDrawer({ restoreFocus: false });
  });
  document.addEventListener("keydown", (e) => {
    if (e.key !== "Escape" || !drawerOpen) return;
    if ((0, shared.$)("dialog[open]")) return;
    if (shared.composing?.(e)) return;
    e.preventDefault();
    closeMobileDrawer();
  });

  // An open drawer, dialog or menu has to close first. Not every menu owns a
  // history step.
  const lifted = shared.tabShell.tapOnLift(tabbar, openTab, () => drawerOpen ||
    !!shared.overlayHistory?.().length || !!document.querySelector("dialog[open], .menu:not([hidden])"));
  tabbar?.addEventListener("contextmenu", (e) => e.preventDefault());
  tabbar?.addEventListener("click", (e) => {
    const link = e.target.closest("[data-mob-tab]");
    if (!link || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    e.preventDefault();
    if (!lifted(link, e)) openTab(link);
  });
  function openTab(link) {
    closeMobileDrawer({ restoreFocus: false });
    const id = link.dataset.mobTab;
    let dest = tabHref(id);
    if (id === "chat" && shared.view === "collie") {
      const viewer = (0, shared.$)("#v-duomu > .viewer");
      if (viewer) viewer.scrollTop = viewer.scrollHeight;
      return;
    }
    if (id === "chat" && (shared.view === "pane" || shared.view === "ext")) {
      dest = duomuMainRoute.home;
    }
    if (id === "inbox" && shared.view === "auto" && shared.autoTab === "inbox" && shared.inboxCur) {
      dest = "#/auto/inbox";
    }
    if (location.hash === dest) {
      shared.route?.();
      return;
    }
    location.hash = dest;
  }

  // ── Tab 2: Mount / Unmount real #task-panel into #v-tasks ──
  function mountTasksView() {
    if (!taskPanel || !tasksHost) return;
    if (taskPanel.parentElement !== tasksHost) tasksHost.append(taskPanel);
    // Opening draws the panel once and reads the tasks again if they are stale.
    shared.toggleTaskPanel?.(true);
  }

  // The panel stays in #v-tasks with its rows while the page is parked. The
  // chat takes it back when it opens the panel itself.
  function unmountTasksView() {
    if (!taskPanel || !taskWrap || taskPanel.parentElement === taskWrap) return;
    if (shared.view !== "collie" || !shared.taskDock?.pinned) shared.toggleTaskPanel?.(false);
    if (!isMobile5Tab()) homeTaskPanel();
  }
  function homeTaskPanel() {
    if (!taskPanel || !taskWrap || taskPanel.parentElement === taskWrap) return;
    shared.tabShell?.drop("tasks");
    taskWrap.append(taskPanel);
  }
  if (taskPanel && tasksHost) shared.tabShell.register("tasks", shared.tasksPage);

  // ── Live Badges on 5-Tab Bar ──
  function setBadge(id, count, { dot = false, info = false } = {}) {
    const el = document.getElementById("mob-badge-" + id);
    if (!el) return;
    if (dot) {
      el.hidden = false;
      el.textContent = "";
      el.classList.add("is-dot");
      el.classList.toggle("is-info", info);
      return;
    }
    el.classList.remove("is-dot");
    el.classList.toggle("is-info", info);
    if (!count || count <= 0) {
      if (el.hidden) return;
      el.hidden = true;
      el.textContent = "";
      return;
    }
    if (el.hidden) el.hidden = false;
    const text = count > 99 ? "99+" : String(count);
    if (el.textContent !== text) el.textContent = text;
  }

  function inboxBadge() {
    const raw = shared.autoData?.inbox;
    if (!raw?.convs) return { total: 0, mentioned: false };
    const presented = shared.inboxList?.present ? shared.inboxList.present(raw) : raw;
    let total = 0;
    let mentioned = false;
    for (const c of presented.convs || []) {
      if (c.unread > 0 && !c.muted && !c.hidden) {
        total++;
        if (c.at_me) mentioned = true;
      }
    }
    return { total, mentioned };
  }

  function unreadInboxCount() {
    return inboxBadge().total;
  }

  function renderMobileChatBadge(pending, queued = (0, shared.routerQueued)()) {
    if (!isMobile5Tab()) return;
    const chat = tabbar?.querySelector('[data-mob-tab="chat"]');
    if (!chat) return;
    // A busy Router without queued events contributes no numeric badge.
    const n = pending || queued;
    setBadge("chat", n, { info: !pending && queued > 0 });
    if (!n) chat.removeAttribute("aria-description");
    else chat.setAttribute("aria-description", pending
      ? t("mob.chatPending", "待确认 {n}", { n })
      : t("mob.chatRunning", "进行中 {n}", { n }));
  }

  function updateMobileBadges() {
    if (isMobile5Tab()) renderMobileChatBadge(shared.computePendingCount());

    const { total, mentioned } = inboxBadge();
    setBadge("inbox", total, { info: !mentioned });

    const updateNote = (0, shared.$)("#update-note");
    const hasUpdate = !!updateNote && !updateNote.hidden;
    setBadge("more", hasUpdate ? 1 : 0, { dot: hasUpdate });

    if (shared.view === "more") shared.renderMoreView?.();
    if (shared.view === "today") shared.renderTodayFallback?.();
  }

  function mobile5TabFallbackHash() {
    if (!isMobile5Tab()) return "";
    const view = shared.view;
    if (view === "auto" && shared.autoTab !== "inbox") return "#/more";
    if (view === "devices" || view === "settings" || view === "changelog") return "#/more";
    if (view === "wb" && shared.current) return "#/wb";
    if (view === "pane" || view === "ext") return duomuMainRoute.home;
    return duomuMainRoute.home;
  }

  function syncMobile5Tab() {
    syncMobileDrawerForRoute();
    rememberChatRoute();
    syncTabbarDOM();
    syncDuomuHeaderButton();
    syncAutoHeader();
    syncDevHeader();
    syncWorkbenchRootMarker();
    shared.refreshInboxBadge?.();
    if (isMobile5Tab() && shared.view === "more") shared.ensureMoreCounts?.();
    updateMobileBadges();
    // Measuring forces a layout; without a toast on screen it can wait a frame.
    if ((0, shared.$)("#toasts")?.childElementCount) shared.syncToastPos?.();
    else shared.tabShell.afterPaint(() => shared.syncToastPos?.());
  }

  function refreshMobile5TabForLang() {
    if (drawerCloseBtn) {
      const label = t("mob.closeSessions", "关闭会话列表");
      drawerCloseBtn.setAttribute("aria-label", label);
      drawerCloseBtn.dataset.tip = label;
    }
    shared.resetMobile5TabViewCache?.();
    shared.tabShell.parkedStale();
    syncMobile5Tab();
  }

  // Move the existing trigger and description together, preserving search state and listeners.
  function placeGlobalSearch() {
    const button = (0, shared.$)("#side-search-fulltext");
    const tip = (0, shared.$)("#side-search-fulltext-tip");
    const anchor = (isMobile5Tab() || compactSideMQ.matches) ? drawerCloseBtn : (0, shared.$)("#side-select-btn");
    if (button && tip && anchor?.parentElement && button.parentElement !== anchor.parentElement) anchor.before(button, tip);
  }

  function onViewportModeChange() {
    placeGlobalSearch();
    const on = isMobile5Tab();
    // Pages laid out for the other width are drawn again when opened.
    shared.tabShell.reset();
    document.body.classList.toggle("mob-5tab", on);
    if (!on) {
      closeMobileDrawer({ restoreFocus: false });
      const wasTasks = shared.view === "tasks";
      unmountTasksView();
      syncDuomuHeaderButton();
      syncAutoHeader();
      syncWorkbenchRootMarker();
      if (wasTasks) {
        shared.replaceHash?.(duomuMainRoute.home);
        shared.route?.();
        shared.toggleTaskPanel?.(true);
      } else if (shared.view === "more") {
        shared.replaceHash?.(duomuMainRoute.home);
        shared.route?.();
      } else if (shared.view === "today") {
        shared.replaceHash?.(shared.wbOn?.() ? "#/wb" : duomuMainRoute.home);
        shared.route?.();
      }
    } else {
      syncMobile5Tab();
      void shared.tabShell.warm();
    }
  }

  placeGlobalSearch();
  mobile5TabMQ.addEventListener?.("change", onViewportModeChange);
  compactSideMQ.addEventListener?.("change", placeGlobalSearch);
  addEventListener("resize", () => {
    placeGlobalSearch();
    const on = isMobile5Tab();
    if (document.body.classList.contains("mob-5tab") !== on) onViewportModeChange();
  });

  syncTabbarDOM();
  syncDuomuHeaderButton();
});
