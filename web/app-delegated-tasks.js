duomuApp.register(function* (shared) {
  "use strict";
  if (!globalThis.DuomuI18n) return;
  yield { delegated: { pane, external, leave, signal, disconnected } };

  const $ = shared.$;
  const esc = shared.esc;
  const t = (key, vars) => globalThis.DuomuI18n.t("delegated." + key, vars);
  const icon = (name) => globalThis.duomuIcons.svg(name);
  const states = { running: "working", blocked: "blocked", failed: "error", done: "done" };
  const supported = new Set(["codex", "claude", "agy", "antigravity"]);
  const maximum = 65536;
  const dock = document.createElement("div");
  dock.className = "pending-wrap vc-dock-wrap";
  dock.hidden = true;
  dock.innerHTML = `<div class="pending-list vc-popover" id="vc-list" hidden>
    <div class="vc-pop-head"><span class="vc-count"></span><button type="button" class="btn small ghost" data-vc="filter" aria-pressed="false"></button></div>
    <div class="vc-pop-body"></div>
  </div>
  <div class="pending-bar vc-bar"><button type="button" class="pending-main vc-bar-main" aria-expanded="false" aria-controls="vc-list" data-vc="toggle"></button></div>`;
  const bar = dock.querySelector(".vc-bar-main"), pop = dock.querySelector(".vc-popover");
  const menu = document.createElement("button"), extMenu = document.createElement("button");
  for (const [button, parent] of [[menu, "#more-menu"], [extMenu, "#x-more-menu"]]) {
    button.type = "button";
    button.hidden = true;
    button.innerHTML = `${icon("list-checks")}<span data-i18n="delegated.title">${esc(t("title"))}</span>`;
    // Danger items stay last.
    const rule = $(parent).querySelector("hr");
    if (rule) rule.before(button); else $(parent).append(button);
    button.addEventListener("click", () => {
      toggle(true);
    });
  }

  const dialog = document.createElement("dialog");
  dialog.className = "sheet vc-modal";
  dialog.setAttribute("aria-labelledby", "vc-detail-title");
  dialog.innerHTML = `<aside class="vc-rail"><div class="vc-rail-head"><span data-i18n="delegated.tasks">${t("tasks")}</span><span class="vc-rail-count"></span></div>
    <div class="vc-task-picker"></div></aside>
    <section class="vc-detail">
      <header class="sheet-head vc-detail-head"><div><h3 id="vc-detail-title"></h3><div class="vc-detail-meta"></div></div>
        <button type="button" class="icon-btn" data-vc="close" autofocus data-i18n-aria="delegated.close" aria-label="${esc(t("close"))}">${icon("x")}</button>
      </header>
      <div class="vc-mobile-picker vc-task-picker"></div>
      <div class="vc-notice" data-inline-notice role="status" hidden></div>
      <div class="vc-toolbar">
        <div class="seg" role="group" aria-label="${esc(t("view"))}">
          <button type="button" data-vc="steps" data-i18n="delegated.steps">${t("steps")}</button>
          <button type="button" data-vc="raw" data-i18n="delegated.raw">${t("raw")}</button>
        </div>
        <button type="button" class="btn small ghost" data-vc="copy">${icon("copy")}<span data-i18n="delegated.copy">${t("copy")}</span></button>
      </div>
      <div class="sheet-body vc-reader" tabindex="0"></div>
      <footer class="vc-footer"><span class="vc-log-size"></span><span class="vc-copy-status" role="status"></span><button type="button" class="btn small ghost" data-vc="bottom" hidden data-i18n="delegated.bottom">${t("bottom")}</button></footer>
    </section>`;
  document.body.append(dialog);
  const reader = dialog.querySelector(".vc-reader"), copyStatus = dialog.querySelector(".vc-copy-status");
  let current, listRequest, logRequest, refreshTimer, logTimer, copyTimer;
  let selected = "", filter = false, mode = "steps", log, readError = false;
  let openedFrom = null, endedExternal = null;
  const snapshots = new Map();

  const dot = (status) => `<span class="dot ${states[status] || "unknown"}" aria-hidden="true"></span>`;
  const status = (task) => t(states[task.status] ? task.status : "done");
  const source = (task) => t(task.source);
  const duration = (task) => {
    if (!task.duration_ms) return "";
    const sec = Math.floor(task.duration_ms / 1000);
    return sec < 60 ? t("seconds", { n: sec }) : t("minutes", { m: Math.floor(sec / 60), s: sec % 60 });
  };
  const meta = (task, details = true) => [status(task), details && source(task), duration(task), details && !task.has_log && t("noLog")].filter(Boolean).join(" · ");
  const rows = () => current?.data?.tasks || [];
  const active = () => rows().find((task) => task.id === selected);
  const exceptional = (task) => task.status === "blocked" || task.status === "failed";
  const stamp = (() => {
    let fmt, fmtTz = "";
    return (value) => {
      if (!value) return "";
      const d = new Date(value);
      if (isNaN(d)) return "Invalid Date";
      const tz = `${new Date(Date.UTC(2026, 0, 1, 12)).getTimezoneOffset()}|${new Date(Date.UTC(2026, 6, 1, 12)).getTimezoneOffset()}|${new Date().getTimezoneOffset()}`;
      if (!fmt || fmtTz !== tz) {
        fmtTz = tz;
        fmt = new Intl.DateTimeFormat([], { hour: "2-digit", minute: "2-digit", hourCycle: "h23" });
      }
      return fmt.format(d);
    };
  })();
  const offline = () => current?.error === "offline";
  const size = (bytes) => bytes >= 1024 ? `${(bytes / 1024).toFixed(1)} KB` : `${bytes} B`;
  function positionDetail() {
    if (!dialog.open) return;
    const bounds = dock.closest("#detail, #v-ext").getBoundingClientRect();
    const offset = bounds.left + bounds.right - innerWidth;
    // The inset moves the center by half its value. Keep the CSS viewport gutters.
    const free = Math.max(0, innerWidth - dialog.offsetWidth - 32);
    dialog.style.setProperty("--vc-offset", `${Math.max(-free, Math.min(offset, free))}px`);
  }
  const message = () => {
    if (offline()) return current.data?.observed_at ? t("stale", { time: stamp(current.data.observed_at) }) : t("offline");
    if (current?.data?.unsupported) return t("unsupported");
    if (current?.error) return t("loadFailed");
    if (!current?.data) return t("loading");
    return t(filter && rows().length ? "noExceptions" : "empty");
  };

  function scopeURL(key, id, session, kind, machine) {
    return "/api/delegated?" + new URLSearchParams({ [key]: id, ...(session ? {session} : {}), kind, ...(machine ? {machine} : {}) });
  }

  function setScope(key, id, session, kind, target, machine = "") {
    const url = scopeURL(key, id, session, kind, machine);
    if (url === current?.url) {
      const device = (shared.state.machines || []).find((m) => m.id === (machine || id.split("@")[1]));
      if (device && !device.local && !device.online) markOffline();
      else if (device?.online && offline() && !listRequest) queueRefresh();
      return;
    }
    if (key === "pane" && session && current?.url === scopeURL(key, id, "", kind, machine)) {
      snapshots.delete(current.url);
      if (current.data) snapshots.set(url, current.data);
      current.session = session;
      current.url = url;
      return;
    }
    leave();
    current = { url, key, id, session, data: snapshots.get(url), error: "", sig: null, refreshed: 0 };
    target();
    renderDock();
    queueRefresh();
  }

  function pane() {
    if (shared.view !== "pane") return;
    const p = shared.find(shared.current);
    if (!p?.is_agent || !supported.has(p.kind) || shared.workerAtPane(shared.current, p) ||
        shared.isLocalRouter(p) || $("#viewer").dataset.mode !== "chat") {
      leave();
      return;
    }
    const priorSession = current?.id === shared.current ? current.session : "";
    setScope("pane", shared.current, priorSession, p.kind, () => $("#composer").prepend(dock), p.machine);
  }

  function external(row, gone) {
    if (shared.view !== "ext") return;
    if (gone) {
      leave();
      endedExternal = shared.extCur;
      return;
    }
    if (endedExternal === shared.extCur) return;
    if (row && !supported.has(row.kind)) {
      leave();
      return;
    }
    if (!row) {
      if (current?.id === shared.extCur) markOffline();
      else leave();
      return;
    }
    setScope("external", row.id, row.session, row.kind, () => $("#x-composer").before(dock), row.machine);
  }

  function leave() {
    listRequest?.abort();
    listRequest = null;
    clearTimeout(refreshTimer);
    refreshTimer = null;
    closeDetail();
    current = null;
    endedExternal = null;
    dock.hidden = menu.hidden = extMenu.hidden = true;
    setOpen(false);
    filter = false;
  }

  function setOpen(open) {
    pop.hidden = !open;
    dock.classList.toggle("open", open);
    bar.setAttribute("aria-expanded", String(open));
  }

  function toggle(fromMenu = false) {
    if (!current) return;
    setOpen(fromMenu || pop.hidden);
    renderDock();
    if (!pop.hidden && (fromMenu || current.error)) queueRefresh();
    if (fromMenu) bar.focus();
  }

  function signal(id, sig, target) {
    if (current?.id !== id) return;
    if (current.key === "pane" && target?.session && supported.has(target.kind) && current.session !== target.session) {
      const p = shared.find(id);
      if (!p) return;
      setScope("pane", id, target.session, p.kind, () => $("#composer").prepend(dock), p.machine);
    }
    if (typeof sig === "string" && sig && (sig !== current.sig || offline())) {
      current.sig = sig;
      if (offline() || sig !== current.data?.rev) queueRefresh();
    }
  }

  function disconnected(id) {
    if (current?.id === id) markOffline();
  }

  function markOffline() {
    if (!current || offline()) return;
    current.error = "offline";
    logRequest?.abort();
    clearTimeout(logTimer);
    renderDock();
    if (dialog.open) renderReader();
  }

  function queueRefresh() {
    if (!current || document.hidden || refreshTimer || listRequest) return;
    refreshTimer = setTimeout(refreshList, Math.max(0, 1500 - (Date.now() - current.refreshed)));
  }

  async function refreshList() {
    refreshTimer = null;
    const scope = current;
    const request = listRequest = new AbortController();
    const sig = scope.sig;
    scope.refreshed = Date.now();
    try {
      const data = await shared.api(scope.url, { signal: request.signal });
      if (current !== scope || request.signal.aborted) return;
      scope.error = "";
      scope.data = data;
      snapshots.delete(scope.url);
      snapshots.set(scope.url, data);
      if (snapshots.size > 24) snapshots.delete(snapshots.keys().next().value);
    } catch (err) {
      if (current !== scope || request.signal.aborted) return;
      const missingRoute = err.status === 404 && !err.data?.error;
      if ([404,409].includes(err.status) && !missingRoute) {
        scope.error = "";
        scope.data = { tasks: [] };
        snapshots.delete(scope.url);
      } else if (missingRoute) {
        scope.data = { tasks: [], unsupported: true };
      } else {
        scope.error = !err.status || err.status >= 502 ? "offline" : "error";
      }
    } finally {
      if (listRequest === request) listRequest = null;
    }
    if (current !== scope || request.signal.aborted) return;
    renderDock();
    if (dialog.open) {
      if (!active()) closeDetail();
      else {
        renderDetail();
        // Read the final bytes even if this update settles a running task.
        if (!logRequest && !offline() && active().has_log &&
            (!log || log.offset < (active().log_size || 0) || log.status !== active().status)) readLog();
      }
    }
    if (sig !== scope.sig && scope.sig !== scope.data?.rev) queueRefresh();
  }

  function renderDock() {
    if (!current) return;
    const tasks = rows();
    menu.hidden = current.key !== "pane";
    extMenu.hidden = current.key !== "external";
    dock.hidden = !tasks.length && pop.hidden && !offline();
    const leader = ["blocked", "running", "failed", "done"].find((s) => tasks.some((task) => task.status === s));
    const counts = ["running", "blocked", "failed", "done"].flatMap((s) => {
      const n = tasks.filter((task) => task.status === s).length;
      return n ? [`<span class="vc-${s}">${esc(t("count", { n, status: t(s) }))}</span>`] : [];
    });
    const hint = offline() || !counts.length ? esc(message()) : counts.join(" · ");
    dock.querySelector(".vc-bar").classList.toggle("has-attn", leader === "blocked");
    bar.innerHTML = `${dot(offline() ? "" : leader)}<strong class="vc-bar-label">${esc(tasks.length ? t("titleCount", {n: tasks.length}) : t("title"))}</strong>
      <span class="pending-sum vc-bar-stats">${hint}</span>
      <span class="vc-bar-cta">${esc(t(pop.hidden ? "view" : "collapse"))}</span>${icon("chevron-up")}`;
    if (pop.hidden) return;
    pop.querySelector(".vc-count").textContent = tasks.length ? t("total", { n: tasks.length }) : t("title");
    const filterButton = pop.querySelector("[data-vc=filter]");
    filterButton.hidden = !tasks.length;
    filterButton.textContent = t("onlyExceptions", { n: tasks.filter(exceptional).length });
    filterButton.setAttribute("aria-pressed", String(filter));
    const shown = filter ? tasks.filter(exceptional) : tasks;
    const body = pop.querySelector(".vc-pop-body");
    const bodyHTML = (offline() && shown.length ? `<p class="vc-empty">${esc(message())}</p>` : "") + (shown.length ? shown.map((task) =>
      `<button type="button" class="pending-jump vc-pop-item" data-vc="select" data-task="${esc(task.id)}">${dot(task.status)}<span>
        <span class="vc-task-title">${esc(task.title)}</span><span class="vc-task-meta vc-${esc(task.status)}">${esc(task.status_note || [source(task), !task.has_log ? t("noLog") : status(task)].join(" · "))}</span></span>
        <span class="vc-open-label"><span>${esc(duration(task) || t(task.has_log ? "viewLog" : "viewInfo"))}</span>${icon("chevron-right")}</span></button>`).join("") :
      `<p class="vc-empty">${esc(message())}</p>`);
    if (body._html !== bodyHTML) {
      const focused = body.contains(document.activeElement) && document.activeElement.dataset.task;
      body.innerHTML = body._html = bodyHTML;
      if (focused) [...body.querySelectorAll("[data-task]")].find((b) => b.dataset.task === focused)?.focus();
    }
  }

  function selectTask(id) {
    if (!rows().some((task) => task.id === id)) return;
    if (!dialog.open) {
      openedFrom = bar;
      setOpen(false);
      renderDock();
      dialog.showModal();
      positionDetail();
    }
    logRequest?.abort();
    logRequest = null;
    clearTimeout(logTimer);
    selected = id;
    mode = "steps";
    log = null;
    readError = false;
    copyStatus.textContent = "";
    reader.scrollTop = 0;
    renderDetail();
    dialog.querySelector(".vc-mobile-picker [aria-current=true]")?.scrollIntoView({ block: "nearest", inline: "nearest" });
    readLog();
  }

  function closeDetail() {
    logRequest?.abort();
    logRequest = null;
    clearTimeout(logTimer);
    clearTimeout(copyTimer);
    if (dialog.open) dialog.close();
    selected = "";
    log = null;
    copyStatus.textContent = "";
    if (openedFrom?.isConnected && !dock.hidden) openedFrom.focus({ preventScroll: true });
    openedFrom = null;
  }

  function renderDetail() {
    const task = active();
    if (!task) return;
    dialog.querySelector("h3").textContent = task.title;
    dialog.querySelector(".vc-detail-meta").innerHTML = dot(task.status) + esc(meta(task));
    dialog.querySelector(".vc-rail-count").textContent = rows().length;
    for (const picker of dialog.querySelectorAll(".vc-task-picker")) {
      const html = rows().map((item) => `<button type="button" data-vc="select" data-task="${esc(item.id)}" aria-current="${item.id === task.id}">
        ${dot(item.status)}<span><span class="vc-task-title">${esc(item.title)}</span><span class="vc-task-meta">${esc(meta(item, false))}</span></span></button>`).join("");
      if (picker._html === html) continue;
      const focused = picker.contains(document.activeElement) && document.activeElement.dataset.task;
      picker.innerHTML = picker._html = html;
      if (focused) [...picker.children].find((b) => b.dataset.task === focused)?.focus({ preventScroll: true });
    }
    renderReader();
  }

  function excerpt() {
    if (!log) return "";
    return mode === "raw" || !log.steps.length ? log.text : log.steps.map((s) => [s.time, s.text].filter(Boolean).join(" ")).join("\n");
  }

  function renderReader() {
    const task = active();
    if (!task) return;
    const notice = dialog.querySelector(".vc-notice");
    const issue = task.status_note || (exceptional(task) && t(task.status === "blocked" ? "waitingNote" : "failedNote"));
    const noticeText = [offline() && message(), issue, log?.truncated && t("truncated")].filter(Boolean).join(" · ");
    const state = globalThis.duomuInlineNotice?.("delegated", [task.id, task.status, noticeText]);
    notice.hidden = !noticeText || !!state?.hidden;
    if (!notice.hidden) notice.innerHTML = `<span>${esc(noticeText)}</span>${state?.button || ""}`;
    notice.dataset.status = offline() || !issue ? "" : task.status;
    dialog.querySelector(".vc-log-size").textContent = task.log_size ? size(task.log_size) : "";
    for (const tab of dialog.querySelectorAll(".vc-toolbar .seg button")) {
      tab.classList.toggle("on", tab.dataset.vc === mode);
      tab.setAttribute("aria-pressed", String(tab.dataset.vc === mode));
    }
    dialog.querySelector("[data-vc=copy]").disabled = !excerpt();
    let html;
    if (!log?.text && !log?.steps?.length) {
      const reason = offline() ? "offline" : readError ? "logFailed" :
        !task.has_log ? task.log_reason || "noLog" : log ? "emptyLog" : "loading";
      html = `<div class="vc-unavailable"><p>${esc(t(reason))}</p>
        ${[task.command, task.pid && `PID ${task.pid}`, task.cwd].filter(Boolean).map((v) => `<code>${esc(v)}</code>`).join("")}
        ${!task.has_log && current.key === "pane" ? `<button type="button" class="btn small" data-vc="screen">${icon("terminal")}${esc(t("screen"))}</button>` : ""}</div>`;
    } else if (mode === "steps" && log.steps.length) {
      html = `<ol class="vc-steps">${log.steps.map((s) => {
        const [title, ...detail] = s.text.split("\n");
        return `<li class="vc-step-${esc(s.kind)}"><div><strong>${esc(title)}</strong>${detail.length ? `<span>${esc(detail.join("\n"))}</span>` : ""}</div><time>${esc(s.time || "")}</time></li>`;
      }).join("")}</ol>`;
    } else {
      html = `<pre class="vc-log">${log.text.trimEnd().split("\n").map((line) =>
        `<span class="vc-log-line${/\[error\]|exit(?:ed with)? code [1-9]/i.test(line) ? " vc-log-error" : ""}"><span>${esc(line) || " "}</span></span>`).join("")}</pre>`;
    }
    if (reader._html !== html) {
      const pinned = atBottom();
      const top = reader.scrollTop;
      reader.innerHTML = reader._html = html;
      reader.scrollTop = pinned && log?.following ? reader.scrollHeight : top;
    }
    updateBottom();
  }

  function atBottom() {
    return reader.scrollHeight - reader.scrollTop - reader.clientHeight < 24;
  }

  function updateBottom() {
    dialog.querySelector("[data-vc=bottom]").hidden = !log?.following || atBottom();
  }

  async function readLog() {
    const task = active();
    if (!task?.has_log || offline() || document.hidden || !dialog.open || logRequest) return;
    const scope = current, id = selected;
    const request = logRequest = new AbortController();
    let more = false;
    try {
      const q = new URLSearchParams({task:id, tail: log ? "65536" : "16384"});
      if (log?.bookmark) {
        q.set("cursor", log.offset);
        q.set("bookmark", log.bookmark);
      }
      const data = await shared.api(scope.url.replace("?", "/log?") + "&" + q, {signal:request.signal});
      if (request.signal.aborted || current !== scope || selected !== id) return;
      const append = data.mode === "append" && log;
      const text = (append ? log.text + (data.text && log.steps.length && !log.text.endsWith("\n") ? "\n" : "") : "") + (data.text || "");
      log = {
        offset: data.next_cursor, bookmark: data.bookmark, status: task.status,
        steps: (append ? log.steps.concat(data.steps || []) : data.steps || []).slice(-60),
        text: text.slice(-maximum), truncated: data.truncated || text.length > maximum || append && log.truncated,
        following: task.status === "running"
      };
      if (!append && !log.steps.length && log.text && mode === "steps") mode = "raw";
      readError = !!data.unsupported;
      more = !!data.more;
    } catch (err) {
      if (request.signal.aborted || current !== scope || selected !== id) return;
      if (!err.status || err.status >= 502) markOffline();
      else readError = true;
    } finally {
      if (logRequest === request) logRequest = null;
    }
    if (request.signal.aborted || current !== scope || selected !== id) return;
    renderReader();
    if (more || active()?.status === "running") {
      clearTimeout(logTimer);
      logTimer = setTimeout(readLog, more ? 50 : 2500);
    }
  }

  async function copy() {
    const text = excerpt(), id = selected;
    if (!text) return;
    const copied = await shared.copyText(text, dialog);
    if (!dialog.open || selected !== id) return;
    if (!copied) {
      const range = document.createRange();
      range.selectNodeContents(reader);
      const selection = window.getSelection();
      selection.removeAllRanges();
      selection.addRange(range);
    }
    copyStatus.textContent = t(copied ? "copied" : "copyFallback");
    clearTimeout(copyTimer);
    copyTimer = setTimeout(() => { copyStatus.textContent = ""; }, 2200);
  }

  dock.addEventListener("click", (event) => {
    const b = event.target.closest("[data-vc]");
    if (!b) return;
    if (b.dataset.vc === "toggle") toggle();
    if (b.dataset.vc === "filter") { filter = !filter; renderDock(); }
    if (b.dataset.vc === "select") selectTask(b.dataset.task);
  });
  dialog.addEventListener("click", (event) => {
    if (event.target === dialog) {
      const r = dialog.getBoundingClientRect();
      if (event.clientX < r.left || event.clientX > r.right || event.clientY < r.top || event.clientY > r.bottom) closeDetail();
      return;
    }
    const b = event.target.closest("[data-vc]");
    switch (b?.dataset.vc) {
      case "close": closeDetail(); break;
      case "select": selectTask(b.dataset.task); break;
      case "steps": case "raw": mode = b.dataset.vc; reader.scrollTop = 0; renderReader(); break;
      case "copy": copy(); break;
      case "bottom": reader.scrollTop = reader.scrollHeight; break;
      case "screen": closeDetail(); $("#mode-seg [data-mode=screen]").click(); break;
    }
  });
  dialog.addEventListener("cancel", (event) => { event.preventDefault(); closeDetail(); });
  reader.addEventListener("scroll", updateBottom, { passive: true });
  document.addEventListener("click", (event) => {
    const path = event.composedPath();
    if (!pop.hidden && !path.includes(dock) && !path.includes(menu) && !path.includes(extMenu)) {
      setOpen(false);
      renderDock();
    }
  });
  document.addEventListener("keydown", (event) => {
    if (event.key === "Escape" && !pop.hidden && !dialog.open) { setOpen(false); renderDock(); bar.focus(); }
  });
  addEventListener("resize",positionDetail);
  addEventListener("duomu:lang", () => { renderDock(); if (dialog.open) renderDetail(); });
  document.addEventListener("visibilitychange", () => {
    if (!document.hidden && current) { queueRefresh(); readLog(); }
    else clearTimeout(logTimer);
  });
});
