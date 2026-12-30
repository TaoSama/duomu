duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get refreshMobileQuickview() { return refreshSetting; },
    get applyMobileQuickviewSetting() { return applySetting; },
  };

  const t = (key, fallback, vars) => shared.tx(key, fallback, vars);
  const esc = (value) => shared.esc(String(value ?? ""));
  const quickMQ = matchMedia("(max-width: 599.98px), (max-width: 1100px) and (pointer: coarse), (max-height: 500px) and (pointer: coarse)");
  const entry = (0, shared.$)("#quickview-btn");
  if (!entry) return;

  let enabled = false, settingReady = false, settingLoad = null, settingRevision = 0, pendingExpanded = false, tasksExpanded = false;
  let settingRetryCount = 0, settingRetryAt = 0, settingRetryTimer = 0, settingAuthKey = null;
  let extError = "", taskError = "", taskAt = 0, timer = 0, invalidBack = 0;
  let reopenNeedsRefresh = false;
  const dialog = document.createElement("dialog");
  dialog.id = "quickview-dialog";
  dialog.className = "quickview-dialog";
  dialog.setAttribute("aria-labelledby", "qv-title");
  const brand = document.documentElement?.dataset?.theme === "dark" ? "/icon-dark.svg" : "/icon.svg";
  dialog.innerHTML = `<div class="qv-shell">
    <header class="qv-head"><img src="${brand}" alt=""><h2 id="qv-title">${esc(t("quick.entry", "速览"))}</h2>
      <button type="button" class="icon-btn qv-close" id="qv-close" data-qv-close aria-label="${esc(t("common.close", "关闭"))}" title="${esc(t("common.close", "关闭"))}">${shared.ico("x")}</button>
    </header>
    <div class="qv-body" id="qv-body"></div>
    <footer class="qv-foot"><button type="button" class="qv-search" id="qv-search">${shared.ico("search")}<span>${esc(t("quick.search", "搜索会话、任务或提问"))}</span></button></footer>
  </div>`;
  document.body.append(dialog);
  const body = (0, shared.$)("#qv-body", dialog);
  entry.innerHTML = shared.ico("compass-quickview");
  const copyStatic = () => {
    const title = t("quick.entry", "速览");
    const close = t("common.close", "关闭");
    (0, shared.$)("#qv-title", dialog).textContent = title;
    const closeButton = (0, shared.$)("#qv-close", dialog);
    closeButton.setAttribute("aria-label", close);
    closeButton.title = close;
    (0, shared.$)(".qv-search span", dialog).textContent = t("quick.search", "搜索会话、任务或提问");
  };
  copyStatic();
  entry.addEventListener("click", openQuickview);
  (0, shared.$)("#qv-close", dialog).addEventListener("click", requestClose);
  (0, shared.$)("#qv-search", dialog).addEventListener("click", () => go(duomuMainRoute.home, true));
  dialog.addEventListener("cancel", (event) => { event.preventDefault(); requestClose(); });
  dialog.addEventListener("click", (event) => { if (event.target === dialog) requestClose(); });

  const SETTING_RETRY_DELAYS = [15000, 30000, 60000];
  function clearSettingRetryTimer() {
    if (!settingRetryTimer) return;
    clearTimeout(settingRetryTimer);
    settingRetryTimer = 0;
  }
  function resetSettingRetry() {
    settingRetryCount = 0;
    settingRetryAt = 0;
    clearSettingRetryTimer();
  }
  function authVersion() {
    return typeof shared.signOutVersion === "number" ? shared.signOutVersion : 0;
  }
  function currentAuthKey() {
    return authVersion() + ":" + (shared.taskAuthenticated === true);
  }
  function syncSettingAuth() {
    const key = currentAuthKey(), authenticated = shared.taskAuthenticated === true;
    if (key === settingAuthKey) return authenticated;
    settingAuthKey = key;
    enabled = false;
    settingReady = false;
    settingLoad = null;
    settingRevision++;
    resetSettingRetry();
    syncEntry();
    return authenticated;
  }
  function scheduleSettingRetry() {
    if (!syncSettingAuth() || settingReady || settingLoad || settingRetryTimer) return;
    const delay = SETTING_RETRY_DELAYS[Math.min(settingRetryCount, SETTING_RETRY_DELAYS.length - 1)];
    settingRetryCount++;
    settingRetryAt = Date.now() + delay;
    settingRetryTimer = setTimeout(() => {
      settingRetryTimer = 0;
      return refreshSetting(true);
    }, delay);
  }
  function applySetting(value, expectedAuthVersion) {
    if (!syncSettingAuth()) return;
    if (expectedAuthVersion != null && expectedAuthVersion !== authVersion()) return;
    enabled = !!value;
    settingReady = true;
    settingRevision++;
    resetSettingRetry();
    syncContext();
  }
  function refreshSetting(force = false) {
    if (!syncSettingAuth()) return Promise.resolve();
    if (settingReady) return Promise.resolve();
    if (settingLoad) return settingLoad;
    if (!force && settingRetryAt > Date.now()) return Promise.resolve();
    clearSettingRetryTimer();
    const authKey = settingAuthKey, revision = settingRevision;
    settingLoad = (async () => {
      let retryable = false;
      try {
        const read = typeof shared.readSuperSettings === "function" ? shared.readSuperSettings() : (0, shared.api)("/api/super/settings");
        const result = await read;
        // A settings-page save/newer response or another auth session wins.
        if (!syncSettingAuth() || authKey !== settingAuthKey || revision !== settingRevision) return;
        enabled = !!result?.settings?.mobile_quickview;
        settingReady = true;
        resetSettingRetry();
        syncContext();
      } catch (err) {
        // Stay not-ready so a later reconnect/settings read can retry without
        // discarding the drawer history. The entry remains hidden meanwhile.
        if (syncSettingAuth() && authKey === settingAuthKey) {
          retryable = err?.status !== 401;
          if (retryable) console.warn("loading quickview setting:", err);
        }
      } finally {
        if (authKey === settingAuthKey) settingLoad = null;
      }
      if (retryable && authKey === settingAuthKey) scheduleSettingRetry();
    })();
    return settingLoad;
  }
  function usable() {
    return enabled && quickMQ.matches;
  }
  function syncEntry() {
    entry.hidden = !(settingReady && usable());
  }
  function discardInvalidHistory() {
    closeDialog();
    if (!history.state?.quickView) return;
    if (shared.navCur > 0) {
      if (invalidBack) return;
      const marker = history.state.quickView?.at, idx = shared.navCur;
      invalidBack = setTimeout(() => {
        invalidBack = 0;
        if (shared.navCur !== idx || history.state?.quickView?.at !== marker) return;
        shared.replaceHash?.(location.hash, {}, ["quickView"]);
      }, 500);
      history.back();
      return;
    }
    shared.replaceHash?.(location.hash, {}, ["quickView"]);
  }
  function syncContext() {
    syncEntry();
    if (history.state?.quickView) syncHistory();
  }
  quickMQ.addEventListener?.("change", syncContext);
  addEventListener("resize", syncContext);
  document.addEventListener("visibilitychange", () => { if (!document.hidden) refreshSetting(); });
  addEventListener("focus", () => refreshSetting());

  function openQuickview() {
    if (dialog.open || !settingReady || !usable()) return;
    pendingExpanded = tasksExpanded = false;
    reopenNeedsRefresh = false;
    (0, shared.captureQuickviewSource)();
    (0, shared.layerStep)({ quickView: { at: Date.now() } });
    dialog.showModal();
    (0, shared.markQuickviewHistory)();
    render();
    refreshData();
    startTimer();
  }
  function startTimer() {
    clearInterval(timer);
    timer = setInterval(() => {
      if (!dialog.open) return;
      render();
      if (Date.now() - taskAt > 15000 && currentTaskReadError()) refreshTasks();
    }, 5000);
  }
  function requestClose() {
    if (history.state?.quickView && shared.navCur > 0) history.back();
    else closeDialog();
  }
  function closeDialog() {
    if (dialog.open) dialog.close();
    clearInterval(timer);
    timer = 0;
  }
  dialog.addEventListener("close", () => {
    clearInterval(timer);
    timer = 0;
    if (!entry.hidden && entry.offsetParent !== null) entry.focus({ preventScroll: true });
  });

  function syncHistory() {
    const marked = !!history.state?.quickView;
    if (!marked && invalidBack) { clearTimeout(invalidBack); invalidBack = 0; }
    if (marked && (!quickMQ.matches || (settingReady && !enabled))) {
      discardInvalidHistory();
      return;
    }
    if (marked && !settingReady) return;
    const open = marked;
    if (open && !dialog.open) {
      if (reopenNeedsRefresh) {
        if (typeof shared.recaptureQuickviewSource === "function") shared.recaptureQuickviewSource();
        reopenNeedsRefresh = false;
      }
      shared.closeGlobalSearch?.();
      dialog.showModal();
      render();
      refreshData();
      startTimer();
    } else if (!open && dialog.open) {
      closeDialog();
      reopenNeedsRefresh = true;
    }
    (0, shared.restoreQuickviewReturn)();
  }
  addEventListener("popstate", syncHistory);
  addEventListener("hashchange", syncHistory);

  function go(hash, openSearch = false) {
    closeDialog();
    if (typeof shared.closeMobileDrawer === "function") shared.closeMobileDrawer({ restoreFocus: false });
    (0, shared.replaceQuickviewTarget)(hash);
    (0, shared.route)();
    (0, shared.restoreQuickviewReturn)();
    // Search took the drawer's own step, so Back returns to where the drawer was opened.
    if (openSearch) history.replaceState({ ...history.state, quickSearch: shared.navCur }, "");
    if (openSearch) requestAnimationFrame(() => {
      const panel = (0, shared.$)("#super-search");
      if (panel && !panel.open) (0, shared.$)("#super-search-btn")?.click();
    });
  }

  function pendingItems() {
    const out = [];
    if (shared.sup && typeof shared.activePending === "function") {
      for (const p of shared.activePending()) {
        const meta = [t("chat.pendingConfirmShort", "待你确认"), p.task, (0, shared.when)(p.at)].filter(Boolean);
        out.push({
          key: "e:" + p.id, href: "#/d/" + encodeURIComponent(p.id), icon: "triangle-alert", kind: "confirm",
          title: (shared.noticeText?.(p.summary) ?? p.summary) || p.task || p.id, meta,
        });
      }
    }
    if (shared.state?.agents && typeof shared.panePrompts === "function") {
      for (const p of shared.panePrompts()) {
        out.push({
          key: "p:" + p.pane, href: (0, shared.replyHref)(p), icon: "triangle-alert", kind: "confirm",
          title: p.summary || p.context || p.pane,
          meta: [t("chat.pendingConfirmShort", "待你确认"), p.context].filter(Boolean),
        });
      }
    }
    if (typeof shared.inboxPendingItems === "function") {
      for (const item of shared.inboxPendingItems()) {
        out.push({
          key: "i:" + item.inboxId, href: (0, shared.replyHref)(item), icon: "message-square-reply", kind: "reply",
          title: item.name || item.source || item.id,
          meta: [t("chat.pendingReplyShort", "待你回复"), item.source, (0, shared.when)(item.at)].filter(Boolean),
        });
      }
    }
    return out;
  }

  function taskHref(row) {
    for (const worker of row.ws || []) {
      const href = shared.workerHref?.(worker);
      if (href) return href;
    }
    return "";
  }
  function taskRows() {
    if (!shared.sup || typeof shared.activeTaskRows !== "function") return [];
    return shared.activeTaskRows().map((row) => {
      const href = taskHref(row) || (row.activeDecision ? "" : "#/auto/memory?file=" + encodeURIComponent(row.f.name));
      return {
        key: row.f.name, href, title: row.t.title, sub: row.t.next || row.t.goal || "",
        eng: shared.summarizeTaskEng?.(row.ws) || null,
        state: row.state || "", status: (0, shared.taskStateLabel)(row.state || ""),
        icon: { wait: "list-checks", work: "play", ship: "arrow-up-right", idle: "clock" }[row.state] || "circle-dot",
      };
    });
  }
  function doneRows(done = shared.taskCompletions?.snapshot?.()) {
    return [...(done?.tasks || [])].sort(window.duomuTasks.compareCompletedTasks).map((row) => ({
      key: row.path, href: "#/auto/memory?file=" + encodeURIComponent(row.path),
      title: row.title, sub: (0, shared.when)(row.at), state: "done", status: (0, shared.taskStateLabel)("done"),
      icon: "circle-check",
    }));
  }

  function extensionRows() {
    const extensions = shared.autoData?.ext?.extensions || [];
    const convs = shared.autoData?.inbox?.convs || [];
    const unread = new Map();
    for (const c of convs) {
      if (c.unread > 0 && !c.muted) unread.set(c.ext, (unread.get(c.ext) || 0) + 1);
    }
    return extensions.filter((v) => v.setting?.enabled).map((v) => {
      const manifest = v.manifest || {};
      const name = globalThis.duomuExt?.entryDisplayName?.(v) || manifest.label || manifest.name || manifest.id;
      return {
        id: manifest.id, name, icon: manifest.icon_url || "", count: unread.get(manifest.id) || 0,
        href: "#/auto/hooks/ext/" + encodeURIComponent(manifest.id),
      };
    });
  }

  function quickviewEngHTML(eng) {
    if (!eng) return "";
    const parts = [];
    if (eng.machine) parts.push(`<span class="qv-eng-mach">${esc(eng.machine)}</span>`);
    if (eng.pr) parts.push(`<span class="qv-eng-pr git-pr-${esc(eng.pr.state)}">#${esc(eng.pr.number)}</span>`);
    if (eng.ci) parts.push(`<span class="qv-eng-ci ${esc(eng.ci.state)}">${esc(eng.ci.label)}</span>`);
    if (eng.extra > 0) parts.push(`<span class="qv-eng-more">+${eng.extra}</span>`);
    const head = parts.join('<span aria-hidden="true">·</span>');
    const diff = eng.hasDiff
      ? `<span class="qv-eng-diff">${parts.length ? '<span class="qv-eng-sep" aria-hidden="true">·</span>' : ""}+${eng.add} -${eng.del}</span>`
      : "";
    return head || diff ? `<span class="qv-row-eng">${head}${diff}</span>` : "";
  }

  function rowHTML(item, cls) {
    const tag = item.href ? "a" : "div";
    const attrs = item.href ? ` href="${esc(item.href)}" data-qv-link` : "";
    const icon = item.icon ? `<span class="qv-row-icon">${shared.ico(item.icon)}</span>` : "";
    const status = item.status ? `<span class="qv-state ${esc(item.state)}">${item.state === "done" ? "" : `<span class="qv-dot"></span>`}${esc(item.status)}</span>` : "";
    const arrow = item.href ? `<span class="qv-chevron">${shared.ico("chevron-right")}</span>` : "";
    return `<${tag} class="qv-item ${cls}"${attrs}>${icon}<span class="qv-row-body"><span class="qv-row-title">${esc(item.title)}</span>${item.sub ? `<span class="qv-row-sub">${esc(item.sub)}</span>` : ""}${item.eng ? quickviewEngHTML(item.eng) : ""}${item.meta?.length ? `<span class="qv-row-meta">${esc(item.meta.join(" · "))}</span>` : ""}</span>${status}${arrow}</${tag}>`;
  }

  function section(title, id, count, content, action = "") {
    return `<section class="qv-section" id="${id}" data-list-fold-container><header class="qv-sec-head"><h3>${esc(title)}</h3>${count ? `<span class="qv-sec-count">${count}</span>` : ""}${action}</header>${content}</section>`;
  }

  function currentTaskReadError(done = shared.taskCompletions?.snapshot?.()) {
    return shared.taskErr || done?.error || taskError || "";
  }

  function render() {
    if (!dialog.open) return;
    const pending = pendingItems();
    const tasks = taskRows();
    const doneSnapshot = shared.taskCompletions?.snapshot?.();
    const done = doneRows(doneSnapshot);
    const readError = currentTaskReadError(doneSnapshot);
    const extensions = extensionRows();
    const shownPending = shared.quickviewModel.pendingPreview(pending, pendingExpanded);
    const hiddenPending = pendingExpanded ? 0 : Math.max(0, pending.length - 2);
    const canFoldPending = pending.length > 2;
    const taskView = shared.quickviewModel.taskPreview(tasks, done, tasksExpanded);
    const hiddenTasks = taskView.hidden;
    const canFoldTasks = tasksExpanded ? shared.quickviewModel.taskPreview(tasks, done, false).hidden > 0 : hiddenTasks > 0;
    const more = (kind, count, expanded, canFold) => count > 0
      ? `<button type="button" class="qv-more" data-qv-more="${kind}" data-list-fold-toggle aria-expanded="false">${esc(t("quick.more", "还有 {n} 项", { n: count }))}</button>`
      : (expanded && canFold
        ? `<button type="button" class="qv-more" data-qv-more="${kind}" data-list-fold-toggle aria-expanded="true">${esc(t("common.collapse", "收起"))}</button>`
        : "");
    const empty = (text) => `<p class="qv-empty">${esc(text)}</p>`;
    const pendingHTML = shownPending.map((item, index) => rowHTML(item,
      `qv-pending-item${index === 0 && (item.kind || "confirm") === "confirm" ? " qv-pending-primary" : ""}`)).join("")
      + more("pending", hiddenPending, pendingExpanded, canFoldPending)
      + (!pending.length ? empty(t("quick.emptyPending", "暂无待处理事项")) : "");
    const taskHTML = taskView.tasks.map((item) => rowHTML(item, "qv-task-item")).join("")
      + taskView.done.map((item) => rowHTML(item, "qv-task-item done")).join("")
      + more("tasks", hiddenTasks, tasksExpanded, canFoldTasks)
      + (readError || (!tasks.length && !done.length)
        ? empty(readError
          ? t("task.readErr", "读取失败：{err}", { err: readError })
          : t("quick.emptyTasks", "暂无进行中的任务"))
        : "");
    const extHTML = extensions.length ? `<div class="qv-exts">${extensions.map((ext) => `<a class="qv-ext" href="${esc(ext.href)}" data-qv-link><span class="qv-ext-logo">${ext.icon ? `<img src="${esc(ext.icon)}" alt="">` : esc(ext.name.slice(0, 1))}</span><span class="qv-ext-name">${esc(ext.name)}</span>${ext.count ? `<span class="qv-ext-count">${ext.count}</span>` : ""}</a>`).join("")}</div>`
      : empty(extError || t("quick.emptyExtensions", "暂无已启用扩展"));
    const allExt = `<a class="qv-all" href="#/auto/hooks" data-qv-link>${esc(t("side.viewAll", "全部"))}${shared.ico("chevron-right")}</a>`;
    const html = section(t("quick.pending", "等你处理"), "qv-pending", pending.length, pendingHTML)
      + section(t("quick.tasks", "任务进展"), "qv-tasks", tasks.length + done.length, taskHTML)
      + section(t("quick.extensions", "扩展入口"), "qv-extensions", 0, extHTML, allExt);
    if (body._html === html) return;
    const scroller = body, top = scroller.scrollTop;
    const active = document.activeElement;
    const focusMore = active?.dataset?.qvMore || "";
    const focusHref = active?.hasAttribute?.("data-qv-link") ? active.getAttribute("href") : "";
    body._html = body.innerHTML = html;
    scroller.scrollTop = top;
    globalThis.duomuListFold?.attach(scroller);
    const focusTarget = focusMore ? body.querySelector(`[data-qv-more="${focusMore}"]`)
      : focusHref ? [...body.querySelectorAll("a[data-qv-link]")].find((link) => link.getAttribute("href") === focusHref) : null;
    focusTarget?.focus({ preventScroll: true });
  }

  async function refreshTasks() {
    if (!shared.taskAuthenticated) return;
    taskAt = Date.now();
    try {
      await Promise.all([shared.loadTasks?.(), shared.taskCompletions?.refresh?.()]);
      taskError = "";
    } catch (err) {
      taskError = err.message;
    }
    render();
  }
  async function refreshExtensions() {
    try {
      await shared.fetchAuto?.("ext");
      extError = "";
    } catch (err) {
      extError = err.message;
    }
    render();
  }
  function refreshData() {
    render();
    if (Date.now() - taskAt > 15000) refreshTasks();
    refreshExtensions();
  }

  dialog.addEventListener("click", (event) => {
    const more = event.target.closest("[data-qv-more]");
    if (more) {
      const kind = more.dataset.qvMore;
      const collapsing = kind === "pending" ? pendingExpanded : tasksExpanded;
      const oldBtnTop = typeof more.getBoundingClientRect === "function" ? more.getBoundingClientRect().top : NaN;
      if (kind === "pending") pendingExpanded = !pendingExpanded;
      else tasksExpanded = !tasksExpanded;
      render();
      if (collapsing) {
        globalThis.duomuListFold?.alignCollapsedToggle(body, `[data-qv-more="${kind}"]`, oldBtnTop, { focus: true });
      }
      return;
    }
    const link = event.target.closest("a[data-qv-link]");
    if (!link || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    go(link.getAttribute("href"));
  });
  globalThis.DuomuI18n?.onChange?.(() => { copyStatic(); if (dialog.open) render(); });
  if (history.state?.quickView) syncHistory();
});
