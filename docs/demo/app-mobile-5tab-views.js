// Mobile 5-Tab More hub (#/more) and native Today fallback (#/today) views.
duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get inboxVersionChanged() { return inboxVersionChanged; },
    get refreshInboxBadge() { return refreshInboxBadge; },
    get renderMoreView() { return renderMoreView; },
    get renderTodayFallback() { return renderTodayFallback; },
    get ensureMoreCounts() { return ensureMoreCounts; },
    get resetMobile5TabViewCache() { return resetMobile5TabViewCache; },
  };

  const t = (key, fallback, vars) => shared.tx(key, fallback, vars);
  const esc = (v) => shared.esc(String(v ?? ""));
  const moreBody = (0, shared.$)("#more-body");
  const todayBody = (0, shared.$)("#today-body");

  const moreFailedKey = { timers: "", ext: "" };
  const authEpoch = () => (typeof shared.signOutVersion === "number" ? shared.signOutVersion : 0);
  const autoSrcKey = (src) => `${authEpoch()}:${shared.autoInflight?._ver?.[src] || 0}`;

  function rowHTML({ href, action, entry, icon, title, sub, pill, pillAttn, pillOk, ariaLabel, danger, dotClass }) {
    const tag = href ? "a" : "button";
    const attrs = href
      ? ` href="${esc(href)}"`
      : ` type="button" data-more-act="${esc(action)}"`;
    const entryAttr = entry ? ` data-entry="${esc(entry)}"` : "";
    const ariaAttr = ariaLabel ? ` aria-label="${esc(ariaLabel)}"` : "";
    const cls = `mob-row${danger ? " danger" : ""}`;
    const dot = dotClass ? `<span class="dot ${esc(dotClass)}" aria-hidden="true"></span>` : "";
    const pillCls = `mob-row-pill${pillAttn ? " is-attn" : pillOk ? " is-ok" : ""}`;
    const trail = (dot || pill)
      ? `<span class="mob-row-trail">${dot}${pill ? `<span class="${pillCls}">${esc(pill)}</span>` : ""}</span>`
      : "";
    const chev = href ? `<span class="mob-row-chev">${shared.ico("chevron-right")}</span>` : "";
    return `<${tag} class="${cls}"${attrs}${entryAttr}${ariaAttr}>
      <span class="mob-row-ico">${shared.ico(icon)}</span>
      <span class="mob-row-body"><span class="mob-row-title">${esc(title)}</span>${sub ? `<span class="mob-row-sub">${esc(sub)}</span>` : ""}</span>
      ${trail}${chev}
    </${tag}>`;
  }

  const INBOX_RETRY_MS = 5000;
  let inboxStale = false, inboxLoading = false, inboxRetry = 0;

  // The hub sends a version whenever a chat becomes unread or read, and on
  // every (re)connect. Each one is loaded, even one seen before: chats read
  // here have changed the list since, and another hub counts on its own.
  function inboxVersionChanged() {
    inboxStale = true;
    void refreshInboxBadge();
  }

  async function refreshInboxBadge() {
    if (inboxLoading) return;
    inboxLoading = true;
    clearTimeout(inboxRetry);
    try {
      while (inboxStale && shared.isMobile5Tab() && shared.taskAuthenticated) {
        inboxStale = false;
        // A request already on its way may have been answered before the change.
        await shared.fetchAuto("inbox", { force: true });
      }
    } catch (err) {
      console.debug("Inbox badge:", err.message);
      inboxStale = true;
      // A dropped stream refreshes it on reconnect.
      if (!shared.sseTransportDown) inboxRetry = setTimeout(refreshInboxBadge, err.name === "TimeoutError" ? 0 : INBOX_RETRY_MS);
    } finally {
      inboxLoading = false;
    }
  }

  function ensureMoreCounts({ retry = false } = {}) {
    if (!shared.taskAuthenticated || typeof shared.fetchAuto !== "function") return;
    for (const src of ["timers", "ext"]) {
      if (shared.autoData?.[src]) {
        moreFailedKey[src] = "";
        continue;
      }
      const key = autoSrcKey(src);
      if (!retry && moreFailedKey[src] === key) continue;
      moreFailedKey[src] = "";
      void shared.fetchAuto(src)
        .then(() => {
          moreFailedKey[src] = "";
          if (shared.view === "more") renderMoreView();
        })
        .catch(() => {
          moreFailedKey[src] = key;
        });
    }
  }

  function activeTimerCount() {
    const list = shared.autoData?.timers?.timers;
    if (!Array.isArray(list)) return 0;
    return list.filter((item) => item && item.enabled === true && !item.paused).length;
  }

  function enabledExtensionCount() {
    const list = shared.autoData?.ext?.extensions;
    if (!Array.isArray(list)) return 0;
    return list.filter((item) => item && item.setting?.enabled).length;
  }

  function renderMoreView({ retry = false } = {}) {
    if (!moreBody) return;
    ensureMoreCounts({ retry });
    const headTitle = (0, shared.$)("#v-more > .d-head .d-name");
    if (headTitle) headTitle.textContent = t("mob.tabMore", "更多");

    const timers = activeTimerCount();
    const exts = enabledExtensionCount();
    const machines = shared.state?.machines || [];
    const online = machines.filter((m) => m.online).length;
    const machinePill = machines.length ? `${online}/${machines.length}` : "";
    const status = (0, shared.$)("#mob-more-status");
    if (status) {
      status.hidden = !machines.length;
      status.className = online ? "pill ok" : "pill off";
      status.textContent = online ? t("dev.online", "在线") : t("dev.offline", "离线");
    }
    const updateNote = (0, shared.$)("#update-note");
    const hasUpdate = !!updateNote && !updateNote.hidden;
    const updatePillText = hasUpdate ? (updateNote.textContent?.trim() || t("side.updateNote", "有新版")) : "";
    const connSum = typeof shared.getFleetConnSummary === "function" ? shared.getFleetConnSummary() : null;
    const connEl = (0, shared.$)("#conn");
    const connOnline = connEl?.classList.contains("on");

    const autoRows = [
      rowHTML({
        href: "#/auto/timers",
        entry: "timers",
        icon: "alarm-clock",
        title: t("mob.moreTimers", "定时"),
        pill: timers ? String(timers) : "",
        pillOk: true,
        ariaLabel: timers ? t("mob.moreTimersActiveAria", "定时，{n} 个已开启", { n: timers }) : "",
      }),
      rowHTML({
        href: "#/auto/hooks",
        entry: "hooks",
        icon: "package",
        title: t("mob.moreIntegrations", "接入与扩展"),
        pill: exts ? String(exts) : "",
        pillOk: true,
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
        icon: "server",
        title: t("mob.moreMachines", "电脑与设备"),
        pill: hasUpdate ? updatePillText : machinePill,
        pillAttn: hasUpdate,
        dotClass: connSum?.hasTransit ? "restarting" : (machines.length ? (online > 0 ? "online" : "offline") : (connOnline ? "online" : "offline")),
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
    ];

    const group = (icon, label, rows) => `
      <section class="mob-card">
        <h3 class="mob-sec-title">${shared.ico(icon)}${esc(label)}</h3>
        ${rows.join("")}
      </section>`;

    const html =
      group("sliders-horizontal", t("mob.moreGroupAuto", "自动化与工具"), autoRows) +
      group("server", t("mob.moreGroupDev", "设备与偏好"), devRows) +
      group("settings-2", t("mob.moreGroupSys", "系统"), sysRows) +
      rowHTML({ action: "logout", icon: "log-out", title: t("mob.moreLogout", "退出"), danger: true });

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

  let todayMetaFmt = {}, todayMetaTz = "";
  function formatTodayMeta(now) {
    const tz = `${new Date(Date.UTC(2026, 0, 1, 12)).getTimezoneOffset()}|${new Date(Date.UTC(2026, 6, 1, 12)).getTimezoneOffset()}|${new Date().getTimezoneOffset()}`;
    if (tz !== todayMetaTz) { todayMetaFmt = {}; todayMetaTz = tz; }
    const locale = globalThis.DuomuI18n?.isEn?.() ? "en-US" : "zh-CN";
    const fmt = todayMetaFmt[locale] || (todayMetaFmt[locale] = new Intl.DateTimeFormat(locale, {
      month: "long", day: "numeric", weekday: "short",
    }));
    return fmt.format(now);
  }

  function renderTodayFallback() {
    if (!todayBody) return;
    const headTitle = (0, shared.$)("#v-today > .d-head .d-name");
    const headMeta = (0, shared.$)("#v-today > .d-head .d-meta");
    if (headTitle) headTitle.textContent = t("mob.todayTitle", "今日");
    if (headMeta) {
      headMeta.textContent = formatTodayMeta(new Date());
    }

    const pending = [];
    if (typeof shared.activePending === "function") {
      for (const p of shared.activePending()) {
        pending.push({
          href: "#/d/" + encodeURIComponent(p.id),
          title: (shared.noticeText?.(p.summary) ?? p.summary) || p.task || p.id,
          sub: [p.task, shared.when?.(p.at)].filter(Boolean).join(" · "),
        });
      }
    }
    if (typeof shared.panePrompts === "function") {
      for (const p of shared.panePrompts()) {
        pending.push({
          href: shared.replyHref?.(p) || duomuMainRoute.home,
          title: p.summary || p.context || p.pane,
          sub: p.context || "",
        });
      }
    }

    const tasks = typeof shared.activeTaskRows === "function" ? shared.activeTaskRows().slice(0, 5) : [];
    const unread = typeof shared.unreadInboxCount === "function" ? shared.unreadInboxCount() : 0;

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
        href: duomuMainRoute.home,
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

  // Reads again only what a change threw away, then draws Today behind the open tab.
  async function catchUpToday() {
    await Promise.all([
      shared.autoData.timers ? null : (0, shared.fetchAuto)("timers").catch((err) => console.debug("Today's timers:", err.message)),
      shared.taskCompletions.due() ? shared.taskCompletions.refresh() : null,
    ]);
    if (shared.tabShell.isParked("today")) shared.workbench.redraw();
  }

  // ── Root tabs drawn here or in modules shared with the desktop ──
  shared.tabShell.register("more", {
    warm() { renderMoreView(); },
    show() { renderMoreView(); },
    refresh({ entered }) { if (entered) ensureMoreCounts({ retry: true }); },
  });
  shared.tabShell.register("today", {
    // The timers and the finished tasks are read again now and then; only new contents count.
    inputs: () => [shared.sup, shared.state, shared.localState, shared.inboxList.present(shared.autoData.inbox), shared.autoErr.inbox,
      JSON.stringify([shared.autoData.timers, shared.taskCompletions.snapshot()])],
    async warm() {
      if (!shared.wbOn?.()) { renderTodayFallback(); return; }
      await shared.workbench.open("");
      if (shared.tabShell.isParked("today")) return shared.workbench.park();
    },
    hide: () => shared.view !== "wb" || shared.workbench.park(),
    show({ stale }) {
      if (!stale) return;
      if (shared.wbOn?.()) shared.workbench.redraw();
      else renderTodayFallback();
    },
    refresh({ parked, entered }) {
      const fallback = !shared.wbOn?.();
      if (entered) (0, shared.prefetchTasks)();
      if (fallback) return renderTodayFallback();
      if (parked) return catchUpToday();
      return entered ? shared.workbench.resume() : undefined;
    },
    reset() { if (shared.view !== "wb") shared.workbench.close(); },
  });
  let chatPlaced = "", chatPlaceFailed = false, placing = null;
  // Draws what changed since the chat was left. New unread messages open it at
  // the first of them, like a fresh visit; otherwise the place is kept, also in
  // an older part of the chat, where a card may have been settled meanwhile.
  function redrawChat() {
    const latest = shared.superRead.read?.latest || "", moved = latest !== chatPlaced;
    chatPlaced = latest;
    chatPlaceFailed = false;
    if (moved && shared.superRead.unread && !shared.readingHistory) {
      return Promise.resolve((0, shared.openSuperRead)()).then((ok) => {
        if (ok === false) {
          chatPlaced = "";
          chatPlaceFailed = true;
        }
        return ok;
      });
    }
    (0, shared.renderSuper)({ preserve: true });
  }
  shared.tabShell.register("chat", {
    async warm() {
      chatPlaced = shared.superRead.read?.latest || "";
      chatPlaceFailed = false;
      if (await (0, shared.openSuperRead)() === false) {
        chatPlaced = "";
        chatPlaceFailed = true;
      }
    },
    hide() {
      if (!shared.mainChatScroll?.navigating && !chatPlaceFailed) {
        chatPlaced = shared.superRead.read?.latest || "";
      }
    },
    // Also when a redraw was put off and never came: old cards must not be answered.
    show({ stale }) {
      placing = stale || shared.drawnSup !== shared.sup || (!chatPlaced && shared.superRead.unread) ? redrawChat() : null;
    },
    async refresh({ parked, entered }) {
      if (parked) return redrawChat();
      if (!entered) return;
      shared.superRead.reopen();
      shared.superJumpBack = null;
      (0, shared.prefetchTasks)();
      // Not before the first unread message is in place, or it would count as read.
      if (await placing !== false) (0, shared.markSuperRead)();
      (0, shared.syncRun)();
      void (0, shared.renderTarget)(true);
    },
  });

  function resetMobile5TabViewCache() {
    if (moreBody) moreBody._html = "";
    if (todayBody) todayBody._html = "";
  }
});
