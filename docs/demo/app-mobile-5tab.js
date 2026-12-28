duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get isMobile5Tab() { return isMobile5Tab; },
    get syncMobile5Tab() { return syncMobile5Tab; },
    get updateMobileBadges() { return updateMobileBadges; },
    get openMobileDrawer() { return openMobileDrawer; },
    get closeMobileDrawer() { return closeMobileDrawer; },
    get isMobileDrawerOpen() { return isMobileDrawerOpen; },
    get mountTasksView() { return mountTasksView; },
    get unmountTasksView() { return unmountTasksView; },
    get renderMoreView() { return renderMoreView; },
    get renderTodayFallback() { return renderTodayFallback; },
    get mobile5TabFallbackHash() { return mobile5TabFallbackHash; },
    get refreshMobile5TabForLang() { return refreshMobile5TabForLang; },
  };

  const t = (key, fallback, vars) => shared.tx(key, fallback, vars);
  const esc = (v) => shared.esc(String(v ?? ""));
  const mobile5TabMQ = typeof matchMedia === "function"
    ? matchMedia("(max-width: 719.98px)")
    : { matches: false };

  const app = (0, shared.$)("#app");
  const mainEl = (0, shared.$)("main.main");
  const side = (0, shared.$)("#session-sidebar");
  const duomuBack = (0, shared.$)("#v-duomu > .d-head > .back");
  const taskPanel = (0, shared.$)("#task-panel");
  const taskWrap = taskPanel?.parentElement || null;
  const tasksHost = (0, shared.$)("#v-tasks-host");
  const moreBody = (0, shared.$)("#more-body");
  const todayBody = (0, shared.$)("#today-body");

  let drawerOpen = false;
  let drawerOpener = null;
  let lastChatHash = "#/collie";
  let lastActiveTab = "";
  let inboxPrimed = false;

  const isMobile5Tab = () => !!mobile5TabMQ.matches;
  const isMobileDrawerOpen = () => drawerOpen;

  // ── Mount 5-Tab bar, drawer scrim, and drawer close button ──
  const TAB_DEFS = [
    { id: "today", icon: "sun", key: "mob.tabToday", zh: "今日" },
    { id: "tasks", icon: "list-checks", key: "mob.tabTasks", zh: "任务" },
    { id: "chat", icon: "message-circle", key: "mob.tabChat", zh: "对话" },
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
      <a class="mob-tab" href="#/collie" data-mob-tab="${tab.id}">
        <span class="mob-tab-ico">${shared.ico(tab.icon)}<span class="mob-tab-badge" id="mob-badge-${tab.id}" hidden></span></span>
        <span class="mob-tab-lbl">${esc(t(tab.key, tab.zh))}</span>
      </a>`).join("");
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
    if (id === "chat") return lastChatHash || "#/collie";
    if (id === "inbox") return "#/auto/inbox";
    return "#/more";
  }

  function resolveActiveTab() {
    const view = shared.view;
    if (view === "today") return "today";
    if (view === "wb") {
      const cur = shared.current || "";
      if (cur === "_/modules" || cur === "_/settings" || cur === "_/overview") return "more";
      return "today";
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
      link.setAttribute("href", tabHref(def.id));
      const lbl = link.querySelector(".mob-tab-lbl");
      if (lbl) lbl.textContent = t(def.key, def.zh);
      if (def.id === active) link.setAttribute("aria-current", "page");
      else link.removeAttribute("aria-current");
    }
  }

  // Track last active chat hash so returning to Tab 3 restores the user's conversation.
  function rememberChatRoute() {
    const h = shared.normHash?.(location.hash) || location.hash;
    if (shared.view === "collie") lastChatHash = "#/collie";
    else if (shared.view === "pane" && h.startsWith("#/p/")) lastChatHash = h;
    else if (shared.view === "ext" && (h.startsWith("#/x/") || h.startsWith("#/h/"))) lastChatHash = h;
  }

  // Update #v-duomu left button icon/label: drawer icon under <720px, chevron-left at >=720px.
  const BACK_SVG = '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M15 18l-6-6 6-6"/></svg>';
  function syncDuomuHeaderButton() {
    if (!duomuBack) return;
    const on = isMobile5Tab();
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

  // Update #v-auto header title & root marker under 5-Tab mode.
  function syncAutoHeader() {
    const vAuto = (0, shared.$)("#v-auto");
    if (!vAuto) return;
    const titleEl = vAuto.querySelector(":scope > .d-head .d-name");
    const metaEl = vAuto.querySelector(":scope > .d-head .d-meta");
    if (!isMobile5Tab()) {
      delete vAuto.dataset.mobRoot;
      if (titleEl) titleEl.textContent = t("auto.title", "自动化");
      if (metaEl) {
        metaEl.textContent = t("auto.subtitle", "Always-on：事件进来，Duomu 决定谁去做");
        metaEl.hidden = false;
      }
      return;
    }
    const tab = shared.autoTab || "inbox";
    vAuto.dataset.mobRoot = tab === "inbox" ? "1" : "0";
    const TITLES = {
      inbox: ["auto.tabInbox", "收件箱"],
      timers: ["auto.tabTimers", "定时"],
      hooks: ["auto.tabHooks", "接入"],
      kb: ["kb.tabName", "知识库"],
      events: ["auto.tabEvents", "事件"],
      memory: ["auto.tabMemory", "记忆"],
      settings: ["auto.tabSettings", "设置"],
    };
    const pair = TITLES[tab] || ["auto.title", "自动化"];
    if (titleEl) titleEl.textContent = t(pair[0], pair[1]);
    if (metaEl) metaEl.hidden = true;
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
    drawerOpen = true;
    document.body.classList.add("mob-drawer-open");
    if (scrim) scrim.hidden = false;
    if (mainEl) mainEl.inert = true;
    side.setAttribute("aria-modal", "true");
    syncDuomuHeaderButton();
    shared.renderSide?.();
    requestAnimationFrame(() => {
      if (drawerOpen) (drawerCloseBtn || (0, shared.$)("#side-search-input"))?.focus({ preventScroll: true });
    });
  }

  function closeMobileDrawer({ restoreFocus = true } = {}) {
    if (!drawerOpen) return;
    drawerOpen = false;
    document.body.classList.remove("mob-drawer-open");
    if (scrim) scrim.hidden = true;
    if (mainEl) mainEl.inert = false;
    side?.removeAttribute("aria-modal");
    syncDuomuHeaderButton();
    if (restoreFocus && drawerOpener && drawerOpener.isConnected && !drawerOpener.hidden) {
      drawerOpener.focus({ preventScroll: true });
    }
    drawerOpener = null;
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

  // Tab bar clicks
  tabbar?.addEventListener("click", (e) => {
    const link = e.target.closest("[data-mob-tab]");
    if (!link || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    e.preventDefault();
    closeMobileDrawer({ restoreFocus: false });
    const id = link.dataset.mobTab;
    let dest = tabHref(id);
    if (id === "chat" && shared.view === "collie") {
      const viewer = (0, shared.$)("#v-duomu > .viewer");
      if (viewer) viewer.scrollTop = viewer.scrollHeight;
      return;
    }
    if (id === "chat" && (shared.view === "pane" || shared.view === "ext")) {
      dest = "#/collie";
    }
    if (id === "inbox" && shared.view === "auto" && shared.autoTab === "inbox" && shared.inboxCur) {
      dest = "#/auto/inbox";
    }
    if (location.hash === dest) {
      shared.route?.();
      return;
    }
    location.hash = dest;
  });

  // ── Tab 2: Mount / Unmount real #task-panel into #v-tasks ──
  function mountTasksView() {
    if (!taskPanel || !tasksHost) return;
    if (taskPanel.parentElement !== tasksHost) tasksHost.append(taskPanel);
    shared.toggleTaskPanel?.(true);
    shared.prefetchTasks?.();
    shared.renderTaskPanel?.();
  }

  function unmountTasksView() {
    if (!taskPanel || !taskWrap) return;
    if (taskPanel.parentElement !== taskWrap) {
      taskWrap.append(taskPanel);
      if (shared.view !== "collie" || !shared.taskDock?.pinned) {
        shared.toggleTaskPanel?.(false);
      }
    }
  }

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
      el.hidden = true;
      el.textContent = "";
      return;
    }
    el.hidden = false;
    el.textContent = count > 99 ? "99+" : String(count);
  }

  function unreadInboxCount() {
    const raw = shared.autoData?.inbox;
    if (!raw?.convs) return 0;
    const presented = shared.inboxList?.present ? shared.inboxList.present(raw) : raw;
    let total = 0;
    for (const c of presented.convs || []) {
      if (c.unread > 0 && !c.muted && !c.hidden) total++;
    }
    return total;
  }

  function pendingAttentionCount() {
    let n = 0;
    if (typeof shared.activePending === "function") n += shared.activePending().length;
    if (typeof shared.panePrompts === "function") n += shared.panePrompts().length;
    return n;
  }

  function updateMobileBadges() {
    const pending = pendingAttentionCount();
    setBadge("tasks", pending);

    const router = shared.sup?.router;
    const chatBusy = !!router && ["working", "compacting", "starting", "dreaming"].includes(router.status)
      && !shared.quietRouterBackground?.(router);
    const chatQueued = Number(shared.sup?.queued || 0);
    if (chatQueued > 0) setBadge("chat", chatQueued, { info: true });
    else if (chatBusy) setBadge("chat", 1, { dot: true, info: true });
    else setBadge("chat", 0);

    setBadge("inbox", unreadInboxCount());

    const updateNote = (0, shared.$)("#update-note");
    const hasUpdate = !!updateNote && !updateNote.hidden;
    setBadge("more", hasUpdate ? 1 : 0, { dot: hasUpdate });

    if (shared.view === "more") renderMoreView();
    if (shared.view === "today") renderTodayFallback();
  }

  // ── Tab 5: More Hub (#/more) ──
  function rowHTML({ href, action, entry, icon, title, sub, pill, pillAttn, danger, dotClass }) {
    const tag = href ? "a" : "button";
    const attrs = href
      ? ` href="${esc(href)}"`
      : ` type="button" data-more-act="${esc(action)}"`;
    const entryAttr = entry ? ` data-entry="${esc(entry)}"` : "";
    const cls = `mob-row${danger ? " danger" : ""}`;
    const dot = dotClass ? `<span class="dot ${esc(dotClass)}" aria-hidden="true"></span>` : "";
    const trail = (dot || pill)
      ? `<span class="mob-row-trail">${dot}${pill ? `<span class="mob-row-pill${pillAttn ? " is-attn" : ""}">${esc(pill)}</span>` : ""}</span>`
      : "";
    const chev = href ? `<span class="mob-row-chev">${shared.ico("chevron-right")}</span>` : "";
    return `<${tag} class="${cls}"${attrs}${entryAttr}>
      <span class="mob-row-ico">${shared.ico(icon)}</span>
      <span class="mob-row-body"><span class="mob-row-title">${esc(title)}</span>${sub ? `<span class="mob-row-sub">${esc(sub)}</span>` : ""}</span>
      ${trail}${chev}
    </${tag}>`;
  }

  function renderMoreView() {
    if (!moreBody) return;
    const headTitle = (0, shared.$)("#v-more > .d-head .d-name");
    if (headTitle) headTitle.textContent = t("mob.tabMore", "更多");

    const timers = (shared.autoData?.timers?.timers || []).filter((x) => !x.disabled).length;
    const exts = (shared.autoData?.ext?.extensions || []).filter((x) => x.setting?.enabled).length;
    const machines = shared.state?.machines || [];
    const online = machines.filter((m) => m.online).length;
    const machinePill = machines.length ? `${online}/${machines.length}` : "";
    const updateNote = (0, shared.$)("#update-note");
    const hasUpdate = !!updateNote && !updateNote.hidden;
    const connEl = (0, shared.$)("#conn");
    const connOnline = connEl?.classList.contains("on");

    const autoRows = [
      rowHTML({
        href: "#/auto/timers",
        entry: "timers",
        icon: "alarm-clock",
        title: t("mob.moreTimers", "定时"),
        pill: timers ? String(timers) : "",
      }),
      rowHTML({
        href: "#/auto/hooks",
        icon: "webhook",
        title: t("mob.moreIntegrations", "接入与扩展"),
        pill: exts ? String(exts) : "",
      }),
    ];
    if (shared.kbTabAvailable?.()) {
      autoRows.push(rowHTML({
        href: "#/auto/kb",
        icon: "book-open",
        title: t("mob.moreKB", "知识库"),
      }));
    }
    if (shared.wbOn?.()) {
      autoRows.push(rowHTML({
        href: "#/wb/_/modules",
        icon: "layout-dashboard",
        title: t("mob.moreWorkbench", "工作台模块"),
      }));
    }
    autoRows.push(
      rowHTML({
        href: "#/auto/events",
        icon: "scroll-text",
        title: t("mob.moreEvents", "事件与活动日志"),
      }),
      rowHTML({
        href: "#/auto/memory",
        icon: "brain",
        title: t("mob.moreMemory", "记忆与任务档案"),
      }),
    );

    const devRows = [
      rowHTML({
        href: "#/devices/machines",
        icon: "monitor",
        title: t("mob.moreMachines", "电脑与设备"),
        pill: hasUpdate ? t("side.updateNote", "有新版") : machinePill,
        pillAttn: hasUpdate,
        dotClass: machines.length ? (online > 0 ? "online" : "offline") : (connOnline ? "online" : "offline"),
      }),
      rowHTML({
        href: "#/devices/connect",
        icon: "link",
        title: t("mob.moreConnect", "连接与配对"),
      }),
      rowHTML({
        href: "#/devices/stats",
        icon: "trending-up",
        title: t("mob.moreStats", "统计"),
      }),
      rowHTML({
        href: "#/settings/general",
        icon: "settings-2",
        title: t("mob.moreSettings", "设置"),
      }),
      rowHTML({
        href: "#/settings/shortcuts",
        icon: "command",
        title: t("mob.moreShortcuts", "快捷键"),
      }),
    ];

    const sysRows = [
      rowHTML({
        href: "#/changelog",
        icon: "file-text",
        title: t("mob.moreChangelog", "更新日志"),
      }),
      rowHTML({
        action: "feedback",
        icon: "message-square-warning",
        title: t("mob.moreFeedback", "反馈问题"),
      }),
      rowHTML({
        action: "hard-reload",
        icon: "refresh-cw",
        title: t("mob.moreReload", "强制刷新"),
      }),
      rowHTML({
        action: "logout",
        icon: "log-out",
        title: t("mob.moreLogout", "退出"),
        danger: true,
      }),
    ];

    const group = (label, rows) => `
      <section class="mob-section">
        <div class="mob-sec-head"><h3 class="mob-sec-title">${esc(label)}</h3></div>
        <div class="mob-card">${rows.join("")}</div>
      </section>`;

    const html =
      group(t("mob.moreGroupAuto", "自动化与工具"), autoRows) +
      group(t("mob.moreGroupDev", "设备与偏好"), devRows) +
      group(t("mob.moreGroupSys", "系统"), sysRows);

    if (moreBody._html !== html) {
      moreBody._html = moreBody.innerHTML = html;
    }
  }

  moreBody?.addEventListener("click", (e) => {
    const btn = e.target.closest("[data-more-act]");
    if (!btn) return;
    const act = btn.dataset.moreAct;
    if (act === "feedback") (0, shared.$)("#feedback-side")?.click();
    else if (act === "hard-reload") shared.hardReload?.();
    else if (act === "logout") (0, shared.$)("#logout")?.click();
  });

  // ── Tab 1 Fallback: Native Today View when Workbench is disabled ──
  function renderTodayFallback() {
    if (!todayBody) return;
    const headTitle = (0, shared.$)("#v-today > .d-head .d-name");
    const headMeta = (0, shared.$)("#v-today > .d-head .d-meta");
    if (headTitle) headTitle.textContent = t("mob.todayTitle", "今日");
    if (headMeta) {
      const now = new Date();
      const fmt = new Intl.DateTimeFormat(globalThis.DuomuI18n?.isEn?.() ? "en-US" : "zh-CN", {
        month: "long", day: "numeric", weekday: "short",
      });
      headMeta.textContent = fmt.format(now);
    }

    const pending = [];
    if (typeof shared.activePending === "function") {
      for (const p of shared.activePending()) {
        pending.push({
          href: "#/d/" + encodeURIComponent(p.id),
          title: p.summary || p.task || p.id,
          sub: [p.task, shared.when?.(p.at)].filter(Boolean).join(" · "),
        });
      }
    }
    if (typeof shared.panePrompts === "function") {
      for (const p of shared.panePrompts()) {
        pending.push({
          href: shared.replyHref?.(p) || "#/collie",
          title: p.summary || p.context || p.pane,
          sub: p.context || "",
        });
      }
    }

    const tasks = typeof shared.activeTaskRows === "function" ? shared.activeTaskRows().slice(0, 5) : [];
    const unread = unreadInboxCount();

    const waitCard = pending.length
      ? pending.map((p) => `<a class="mob-row" href="${esc(p.href)}">
          <span class="mob-row-ico is-attn">${shared.ico("triangle-alert")}</span>
          <span class="mob-row-body"><span class="mob-row-title">${esc(p.title)}</span>${p.sub ? `<span class="mob-row-sub">${esc(p.sub)}</span>` : ""}</span>
          <span class="mob-row-chev">${shared.ico("chevron-right")}</span>
        </a>`).join("")
      : `<p class="mob-empty">${esc(t("mob.todayEmptyWaiting", "暂无待处理事项"))}</p>`;

    const taskCard = tasks.length
      ? tasks.map((row) => `<a class="mob-row" href="#/tasks">
          <span class="mob-row-ico">${shared.ico("list-checks")}</span>
          <span class="mob-row-body"><span class="mob-row-title">${esc(row.t.title)}</span>${row.t.next || row.t.goal ? `<span class="mob-row-sub">${esc(row.t.next || row.t.goal)}</span>` : ""}</span>
          ${row.state ? `<span class="mob-row-pill${row.state === "wait" ? " is-attn" : ""}">${esc(shared.taskStateLabel?.(row.state) || "")}</span>` : ""}
          <span class="mob-row-chev">${shared.ico("chevron-right")}</span>
        </a>`).join("")
      : `<p class="mob-empty">${esc(t("mob.todayEmptyTasks", "暂无进行中的任务"))}</p>`;

    const quickCard = [
      rowHTML({
        href: "#/auto/inbox",
        icon: "inbox",
        title: t("mob.todayOpenInbox", "查看收件箱"),
        pill: unread ? String(unread) : "",
        pillAttn: unread > 0,
      }),
      rowHTML({
        href: "#/collie",
        icon: "message-circle",
        title: t("mob.todayOpenChat", "和 Duomu 对话"),
      }),
      rowHTML({
        href: "#/auto/hooks",
        icon: "layout-dashboard",
        title: t("mob.todayEnableWb", "在接入中开启工作台"),
      }),
    ].join("");

    const html = `
      <section class="mob-section">
        <div class="mob-sec-head"><h3 class="mob-sec-title">${esc(t("mob.todayWaiting", "等你处理"))}</h3></div>
        <div class="mob-card">${waitCard}</div>
      </section>
      <section class="mob-section">
        <div class="mob-sec-head">
          <h3 class="mob-sec-title">${esc(t("mob.todayTasks", "进行中任务"))}</h3>
          <a class="mob-sec-link" href="#/tasks">${esc(t("mob.todayAllTasks", "全部任务"))}${shared.ico("chevron-right")}</a>
        </div>
        <div class="mob-card">${taskCard}</div>
      </section>
      <section class="mob-section">
        <div class="mob-sec-head"><h3 class="mob-sec-title">${esc(t("mob.todayInbox", "快捷入口"))}</h3></div>
        <div class="mob-card">${quickCard}</div>
      </section>`;

    if (todayBody._html !== html) {
      todayBody._html = todayBody.innerHTML = html;
    }
  }

  function mobile5TabFallbackHash() {
    if (!isMobile5Tab()) return "";
    const view = shared.view;
    if (view === "auto" && shared.autoTab !== "inbox") return "#/more";
    if (view === "devices" || view === "settings" || view === "changelog") return "#/more";
    if (view === "wb" && shared.current) return "#/wb";
    if (view === "pane" || view === "ext") return "#/collie";
    return "#/collie";
  }

  function syncMobile5Tab() {
    rememberChatRoute();
    syncTabbarDOM();
    syncDuomuHeaderButton();
    syncAutoHeader();
    syncWorkbenchRootMarker();
    if (isMobile5Tab() && !inboxPrimed && shared.taskAuthenticated && !shared.autoData?.inbox && typeof shared.fetchAuto === "function") {
      inboxPrimed = true;
      void shared.fetchAuto("inbox").then(() => updateMobileBadges()).catch(() => { inboxPrimed = false; });
    }
    updateMobileBadges();
    shared.syncToastPos?.();
  }

  function refreshMobile5TabForLang() {
    if (drawerCloseBtn) {
      const label = t("mob.closeSessions", "关闭会话列表");
      drawerCloseBtn.setAttribute("aria-label", label);
      drawerCloseBtn.dataset.tip = label;
    }
    if (moreBody) moreBody._html = "";
    if (todayBody) todayBody._html = "";
    syncMobile5Tab();
  }

  function onViewportModeChange() {
    const on = isMobile5Tab();
    document.body.classList.toggle("mob-5tab", on);
    if (!on) {
      closeMobileDrawer({ restoreFocus: false });
      const wasTasks = shared.view === "tasks";
      unmountTasksView();
      syncDuomuHeaderButton();
      syncAutoHeader();
      syncWorkbenchRootMarker();
      if (wasTasks) {
        shared.replaceHash?.("#/collie");
        shared.route?.();
        shared.toggleTaskPanel?.(true);
      } else if (shared.view === "more") {
        shared.replaceHash?.("#/collie");
        shared.route?.();
      } else if (shared.view === "today") {
        shared.replaceHash?.(shared.wbOn?.() ? "#/wb" : "#/collie");
        shared.route?.();
      }
    } else {
      syncMobile5Tab();
    }
  }

  mobile5TabMQ.addEventListener?.("change", onViewportModeChange);
  addEventListener("resize", () => {
    const on = isMobile5Tab();
    if (document.body.classList.contains("mob-5tab") !== on) onViewportModeChange();
  });

  syncTabbarDOM();
  syncDuomuHeaderButton();
});
