// Topics and goals (话题与目标) on the page: the topic bar above the
// composer, each topic's run of chat washed in its color with its name on top,
// a topic or a goal file read beside the chat, and the task panel's 目标 tab.
duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get taskGoals() { return taskGoals; },
    get taskTopics() { return taskTopics; },
    get selectTopicFilter() { return setFilter; },
    // Topic headers are now produced as ordinary keyed rows by the main
    // renderer; this only refreshes the bar, filter visibility and washes.
    get paintTopics() { return syncTopicDecor; },
    get syncTopicDecor() { return syncTopicDecor; },
    get refreshTopics() { return refreshTopics; },
    get topicByName() { return (name) => topics.get(name) || null; },
    get goalsChanged() { return goalsChanged; },
    get goalsVersionChanged() { return goalsVersionChanged; },
    get ensureGoalsLoaded() { return ensureGoalsLoaded; },
    get retryFailedGoals() { return retryFailedGoals; },
    get resetGoals() { return resetGoals; },
    get topicFilter() { return filter; },
    get topicWashes() { return washes; },
    get toggleTopicWashes() { return toggleWashes; },
    get clearTopicFilter() { return clearTopicFilter; },
    get clearTopicFilterForEntry() { return clearTopicFilterForEntry; },
    get clearTopicFilterForPane() { return clearTopicFilterForPane; },
    get topicRuntime() { return topicRuntime; },
  };

  const T = window.duomuTopics;
  const { esc } = shared;
  const tx = (key, fallback, vars) => {
    const out = globalThis.DuomuI18n?.t?.(key, vars);
    if (out != null && out !== key) return out;
    return vars ? String(fallback).replace(/\{(\w+)\}/g, (_, k) => (vars[k] ?? "")) : fallback;
  };
  const GOALS_REFRESH_MS = 10e3;
  const GOAL_FILE = /(^|\/)okr(-done)?\.md$/;
  const WASH_INSET = 14, WASH_TOP = 8, WASH_BOTTOM = 12;
  const $ = (s, el) => (0, shared.$)(s, el), $$ = (s, el) => (0, shared.$$)(s, el);

  let ready = false, topics = new Map();
  const savedColors = new Map();
  let filter = "", barOpen = false, washes = shared.store.get("topicWashes", true) !== false;
  let okr = { loaded: false }, okrLoad = null, okrGen = 0, okrDirty = true, okrPending = false;
  let okrVersion = null, okrLoadedVersion = undefined;
  let bar = null, washLayer = null, washRAF = 0;

  const rememberTopicColors = (map) => {
    if (!map || typeof map !== "object") return;
    for (const [name, raw] of Object.entries(map)) {
      const c = T.validColor ? T.validColor(raw) : (Number.isInteger(Number(raw)) ? Number(raw) : 0);
      if (name && c) savedColors.set(name, c);
    }
  };
  const chatEntries = () => shared.drawn?.allEntries?.length ? shared.drawn.allEntries : shared.sup.entries || [];
  let topicsSig = "";
  // One chat redraw calls this from paintTopics, taskGoals and taskTopics with
  // the same inputs; skip rebuilds until the state or its entries actually change.
  const refreshTopics = () => {
    for (const v of shared.sup.topics || []) {
      const c = T.validColor ? T.validColor(v?.color) : 0;
      if (v?.name && c) savedColors.set(v.name, c);
    }
    rememberTopicColors(shared.sup.topic_colors);
    const entries = chatEntries();
    const active = typeof shared.activePending === "function" ? shared.activePending() : null;
    // workerStatus reads live pane state outside the super stream, so sign its
    // per-worker output; a state-only working -> done transition must invalidate
    // the memo even when supFreshness and every other input stay unchanged.
    const workers = shared.sup.workers || [];
    const workerSig = typeof shared.workerStatus === "function"
      ? workers.map((w) => `${w.name}:${w.ended ? 1 : 0}:${shared.workerStatus(w) ?? ""}`).join(",")
      : String(workers.length);
    const sig = [
      shared.supFreshness || 0,
      shared.sup.topics?.length ?? 0,
      entries.length, entries[0]?.id ?? "", entries.at(-1)?.id ?? "",
      (shared.sup.pending || []).map((p) => p.id).join(","),
      active ? active.map((p) => p.id).join(",") : "",
      workerSig,
    ].join("|");
    if (sig === topicsSig) return;
    topicsSig = sig;
    const opts = typeof shared.activePending === "function"
      ? { pending: shared.sup.pending, activePending: active, savedColors }
      : { savedColors };
    if (Array.isArray(workers)) {
      opts.workers = workers;
      opts.workerStatus = shared.workerStatus;
    }
    topics = T.buildTopics(shared.sup.topics, entries, opts);
  };

  // ───────── one-time setup for the topic bar, wash layer and goals
  function ensureReady() {
    if (ready) return;
    ready = true;
    document.body.classList.add("topics-on");
    document.body.classList.toggle("ptx-nowash", !washes);
    bar = Object.assign(document.createElement("div"), { className: "ptx-bar", id: "ptx-bar", hidden: true });
    const wrap = $("#pending-wrap");
    wrap.parentElement.insertBefore(bar, wrap);
    const box = $("#super-thread");
    if (box?.parentElement) {
      washLayer = Object.assign(document.createElement("div"), { className: "pt-washes" });
      washLayer.setAttribute("aria-hidden", "true");
      box.before(washLayer);
    }
    const vDuomu = $("#v-duomu");
    if (vDuomuMO && vDuomu) vDuomuMO.observe(vDuomu, { attributes: true, attributeFilter: ["hidden"] });
  }

  // ───────── goals: memory/okr.md, for the task panel's 目标 tab
  const goalsVisible = () => {
    const panelOpen = !!(shared.taskPanel && !shared.taskPanel.hidden && !shared.taskDock?.collapsed && !shared.taskPanel.hasAttribute?.("data-collapsed"));
    return panelOpen || !!shared.goalReaderOpen;
  };
  function loadGoals(force) {
    if (!force && !okrDirty) return;
    if (okrLoad) {
      if (force || okrDirty) okrPending = true;
      return;
    }
    okrDirty = false;
    okrPending = false;
    const gen = ++okrGen;
    const reqVersion = okrVersion;
    const request = okrLoad = shared.api("/api/super/memory?area=goals", { signal: AbortSignal.timeout(GOALS_REFRESH_MS) }).then(({ files = [] }) => {
      if (gen !== okrGen) return;
      const cur = files.find((f) => f.name === "okr.md"), done = files.find((f) => f.name === "okr-done.md");
      okr = { ...T.parseOKR(cur?.text || ""), loaded: true, exists: !!cur, doneExists: !!done, text: cur?.text || "", doneText: done?.text || "" };
      okrLoadedVersion = reqVersion;
    }).catch((err) => {
      if (gen === okrGen) {
        okr = { ...okr, error: err.message || String(err) };
        okrLoadedVersion = reqVersion;
      }
    }).finally(() => {
      if (okrLoad !== request) return;
      okrLoad = null;
      shared.renderTaskPanel();
      shared.renderTopicReader?.();
      if (okrPending) {
        okrPending = false;
        if (okr.error && reqVersion === null) return;
        if (goalsVisible()) loadGoals(true);
        else okrDirty = true;
      }
    });
  }
  function goalsVersionChanged(version) {
    if (version !== undefined) {
      const prev = okrVersion;
      okrVersion = version;
      // First SSE frame establishes the version baseline; only invalidate if a
      // read already succeeded (or is in flight) without this version.
      if (prev === null) {
        if (!okr.loaded && !okrLoad) return;
        if (okrLoadedVersion === version && !okrLoad) return;
      } else if (prev === version) {
        return;
      }
    }
    okrDirty = true;
    if (goalsVisible()) loadGoals(true);
  }
  // A goal file saved or deleted in the memory page: invalidate and refresh if visible.
  function goalsChanged(path) {
    if (GOAL_FILE.test(String(path || ""))) goalsVersionChanged();
  }
  function ensureGoalsLoaded() {
    loadGoals(false);
  }
  function retryFailedGoals() {
    if (!okr.error || okrLoad) return false;
    okrDirty = true;
    return true;
  }
  function resetGoals() {
    okr = { loaded: false };
    okrDirty = true;
    okrPending = false;
    okrVersion = null;
    okrLoadedVersion = undefined;
    okrGen++;
    okrLoad = null;
  }
  // The 目标 tab's count and content.
  function taskGoals(opts) {
    ensureReady();
    loadGoals(false);
    const count = okr.loaded && !okr.error ? okr.open : null;
    if (opts?.countOnly) return { count, html: "" };
    refreshTopics();
    return { count, html: T.goalsHTML(okr, topics, esc, shared.sup?.topic_renames) };
  }
  // The 话题 tab's count and content (returns null if topics_goals is explicitly off).
  function taskTopics(opts) {
    if (shared.sup?.topics_goals === false) return null;
    ensureReady();
    refreshTopics();
    const count = topics.size;
    if (opts?.countOnly) return { count, html: "" };
    const activeFilter = filter && topics.has(filter) ? filter : "";
    return {
      count,
      html: T.topicsTabHTML(topics, { filter: activeFilter, formatTime: shared.sepTime }, esc),
    };
  }

  // ───────── the chat: a run of one topic's messages, washed in its color
  const entryOf = (el) => el.dataset.id || el.querySelector(".msg[data-id]")?.dataset.id || "";
  // Called after the chat is drawn. Topic header rows already exist in the
  // DOM as keyed rows, so this only refreshes filter state and washes.
  function syncTopicDecor(opts) {
    ensureReady();
    refreshTopics();
    if (filter && !topics.has(filter)) filter = "";
    renderBar();
    if (!opts?.skipTaskPanel && shared.taskPanel && !shared.taskPanel.hidden && !shared.taskDock?.collapsed && !shared.taskPanel.hasAttribute?.("data-collapsed") && typeof shared.renderTaskPanel === "function") shared.renderTaskPanel();
    if (typeof shared.syncComposerTopic === "function") shared.syncComposerTopic();
    if (typeof shared.renderTopicReader === "function") shared.renderTopicReader();
    const box = $("#super-thread");
    if (!box) { clearWashObserver(); shared.refreshMainRail?.(); return; }
    // Also while another tab is open: the chat is drawn ahead there, and only
    // the washes wait until it is on screen.
    applyFilter();
    shared.refreshMainRail?.();
  }
  const washObserved = new Set();
  let washRO = null, vDuomuMO = null;
  function clearWashObserver() { if (!washObserved.size) return; washRO?.disconnect(); washObserved.clear(); }
  function syncWashObserver(box, active) {
    if (!washRO) return;
    if (!washes || !active || !box) { clearWashObserver(); return; }
    // Observe both the thread's border box (column padding changes) and its
    // direct children (row height changes in short threads clamped by min-height: 100%).
    const want = new Set([box, ...box.children]);
    for (const el of washObserved) if (!want.has(el)) { washRO.unobserve(el); washObserved.delete(el); }
    for (const el of want) if (!washObserved.has(el)) { washRO.observe(el, el === box ? { box: "border-box" } : undefined); washObserved.add(el); }
  }
  function scheduleWashes() {
    if (washRAF || !ready) return;
    washRAF = requestAnimationFrame(() => { washRAF = 0; placeWashes(); });
  }
  function collectLaneSegs(box) {
    const kids = [...box.children];
    const segs = [];
    for (let i = 0; i < kids.length; i++) {
      const badge = kids[i];
      if (!badge.classList?.contains("pt-seg") || !badge.dataset.ptSeg) continue;
      const t = topics.get(badge.dataset.ptSeg);
      if (!t) continue;
      let end = badge;
      for (let j = i + 1; j < kids.length; j++) {
        if (kids[j].classList?.contains("pt-seg")) break;
        if (kids[j].hasAttribute("data-pt-end")) end = kids[j];
      }
      segs.push({ t, badge, end });
    }
    return segs;
  }
  function placeWashes() {
    if (washRAF) { cancelAnimationFrame(washRAF); washRAF = 0; }
    const box = $("#super-thread");
    if (!box || !washLayer || shared.view !== "collie" || box.offsetParent === null) { clearWashObserver(); return; }
    const laneSegs = washes ? collectLaneSegs(box) : [];
    const segs = laneSegs.filter((g) => g.badge.isConnected && g.end.isConnected && g.badge.offsetParent && g.end.offsetParent);
    syncWashObserver(box, segs.length > 0);
    const cs = getComputedStyle(box);
    const insetL = Math.max(0, Math.round(parseFloat(cs.paddingLeft) - WASH_INSET));
    const insetR = Math.max(0, Math.round(parseFloat(cs.paddingRight) - WASH_INSET));
    const boxRect = box.getBoundingClientRect(), layerRect = washLayer.getBoundingClientRect();
    const baseLeft = Math.round(boxRect.left - layerRect.left);
    const left = baseLeft + insetL;
    const width = Math.max(0, Math.round(box.clientWidth - insetL - insetR));
    const minTop = Math.round(boxRect.top - layerRect.top);
    const maxBottom = Math.round(boxRect.bottom - layerRect.top);
    const want = segs.map((g) => {
      const top = Math.max(minTop, Math.round(g.badge.getBoundingClientRect().top - layerRect.top - WASH_TOP));
      const bottom = Math.min(maxBottom, Math.round(g.end.getBoundingClientRect().bottom - layerRect.top + WASH_BOTTOM));
      return `--tc:var(--topic-${g.t.color});top:${top}px;height:${Math.max(0, bottom - top)}px;left:${left}px;width:${width}px`;
    });
    const have = washLayer.children;
    while (have.length > want.length) have[have.length - 1].remove();
    for (let i = 0; i < want.length; i++) {
      let w = have[i];
      if (!w) { w = Object.assign(document.createElement("div"), { className: "pt-wash" }); washLayer.append(w); }
      if (w.getAttribute("style") !== want[i]) w.setAttribute("style", want[i]);
    }
  }
  const threadBox = $("#super-thread");
  if (typeof ResizeObserver === "function") washRO = new ResizeObserver(() => { if (ready && washes) scheduleWashes(); });
  if (typeof MutationObserver === "function") {
    vDuomuMO = new MutationObserver(() => {
      if ($("#v-duomu")?.hidden) { clearWashObserver(); closeBar(false); }
      else if (ready && washes) scheduleWashes();
    });
  }
  threadBox?.addEventListener("toggle", scheduleWashes, true);
  threadBox?.addEventListener("load", scheduleWashes, true);
  document.fonts?.ready.then(scheduleWashes);

  // ───────── the bar: every topic, and one shown on its own in place
  function syncChipsMask(chips) {
    if (!chips) return;
    const update = () => chips.classList.toggle("at-end", (chips.scrollWidth || 0) - (chips.clientWidth || 0) - (chips.scrollLeft || 0) <= 2);
    update();
    if (!chips._maskBound) { chips._maskBound = true; chips.addEventListener?.("scroll", update, { passive: true }); }
  }
  const cssEsc = (v) => (typeof CSS !== "undefined" && CSS.escape ? CSS.escape(v) : String(v).replace(/["\\]/g, "\\$&"));
  const chipVisible = (chips, el) => {
    const c = el && chips?.getBoundingClientRect?.(), b = el?.getBoundingClientRect?.();
    return !!el && (!c || !b || c.width <= 0 || (b.left >= c.left - 1 && b.right <= c.right + 1));
  };
  function captureBarFocus(prevFilter) {
    const el = document.activeElement;
    if (!el || !bar?.contains?.(el)) return null;
    try { if (typeof el.matches === "function" && !el.matches(":focus-visible")) return null; } catch { return null; }
    if (el.hasAttribute?.("data-ptx-eye")) return { kind: "eye" };
    if (el.hasAttribute?.("data-ptx-bar-toggle")) return { kind: "toggle" };
    return el.hasAttribute?.("data-ptx-filter") ? { kind: "filter", val: el.dataset?.ptxFilter || "", prevFilter } : null;
  }
  const CHIP_SHIFT_GUARD_MS = 350, CHIP_SHIFT_GUARD_PX = 8;
  let chipShiftGuard = null;
  const isPointerClick = (ev) => (ev.detail || 0) > 0 || (ev.clientX || 0) !== 0 || (ev.clientY || 0) !== 0;
  function isShiftedChipMisclick(ev, chip) {
    if (!chipShiftGuard || !isPointerClick(ev) || ev.target?.closest?.(".ptx-chip-x")) return false;
    if (Date.now() - chipShiftGuard.at > CHIP_SHIFT_GUARD_MS) { chipShiftGuard = null; return false; }
    if ((chip.dataset?.ptxFilter || "") !== chipShiftGuard.target) return false;
    return Math.hypot((ev.clientX || 0) - chipShiftGuard.x, (ev.clientY || 0) - chipShiftGuard.y) <= CHIP_SHIFT_GUARD_PX;
  }
  function chipAtPoint(x, y) {
    const chips = bar?.querySelector?.(".ptx-chips");
    if (typeof document.elementFromPoint === "function") {
      const direct = document.elementFromPoint(x, y)?.closest?.(".ptx-chip[data-ptx-filter]")?.dataset?.ptxFilter || "";
      if (direct) return { target: direct, y };
      const r = chips?.getBoundingClientRect?.();
      if (!r || r.height <= 0 || y < r.top - CHIP_SHIFT_GUARD_PX || y > r.bottom + CHIP_SHIFT_GUARD_PX) return null;
      const cy = Math.min(r.bottom - 1, Math.max(r.top + 1, y));
      const target = document.elementFromPoint(x, cy)?.closest?.(".ptx-chip[data-ptx-filter]")?.dataset?.ptxFilter || "";
      return target ? { target, y: cy } : null;
    }
    const hit = [...(chips?.children || [])].find((el) => { const r = el.getBoundingClientRect?.(); return r && x >= r.left && x <= r.right && y >= r.top && y <= r.bottom; });
    return hit?.dataset?.ptxFilter ? { target: hit.dataset.ptxFilter, y } : null;
  }
  function renderBar({ reveal = false, prevFilter = filter, skipFocus = false } = {}) {
    if (!bar) return;
    bar.hidden = topics.size === 0;
    shared.syncBackLayer?.(bar, barOpen && !bar.hidden, () => closeBar());
    bar.classList.toggle("has-filter", !!filter);
    if (typeof document !== "undefined") {
      document.getElementById?.("v-duomu")?.classList?.toggle("ptx-panel-open", !!(barOpen && topics.size > 0));
    }
    const html = T.barHTML(topics, { filter, open: barOpen, washes, shown: filter ? topics.get(filter)?.ids.length || 0 : 0, formatTime: shared.sepTime }, esc);
    if (bar._html === html) {
      if (reveal) {
        const chips = bar.querySelector?.(".ptx-chips");
        if (chips?.querySelector?.(".ptx-chip.on")) { chips.scrollLeft = 0; syncChipsMask(chips); }
      }
      if (typeof window !== "undefined") window.duomuTime?.syncTimers?.();
      return;
    }
    const prevScroll = bar.querySelector?.(".ptx-chips")?.scrollLeft || 0, prevPanelScroll = bar.querySelector?.(".ptx-bar-panel")?.scrollTop || 0, focusKey = skipFocus ? null : captureBarFocus(prevFilter);
    bar.innerHTML = bar._html = html;
    if (typeof window !== "undefined") window.duomuTime?.syncTimers?.(barOpen ? (bar.querySelector?.(".ptx-bar-panel") || null) : null);
    const panelEl = prevPanelScroll && bar.querySelector?.(".ptx-bar-panel"); if (panelEl) panelEl.scrollTop = prevPanelScroll;
    // Preserve horizontal scroll across redraws; reset to leftmost chip when revealing a selected topic.
    const chips = bar.querySelector?.(".ptx-chips");
    if (chips) {
      if (reveal && chips.querySelector?.(".ptx-chip.on")) chips.scrollLeft = 0;
      else if (prevScroll) chips.scrollLeft = prevScroll;
      syncChipsMask(chips);
    }
    if (focusKey && !runCoversBar()) {
      const name = focusKey.kind === "filter" ? (focusKey.val || focusKey.prevFilter) : "";
      const chip = name && bar.querySelector?.(`.ptx-chip[data-ptx-filter="${cssEsc(name)}"]`);
      const keepSelected = !!(chip?.classList?.contains?.("on") && chips && (chips.scrollLeft || 0) <= 1);
      const target = focusKey.kind === "eye" ? bar.querySelector?.("[data-ptx-eye]")
        : focusKey.kind === "toggle" ? bar.querySelector?.("[data-ptx-bar-toggle]")
        : (keepSelected || chipVisible(chips, chip)) ? chip : bar.querySelector?.("[data-ptx-bar-toggle]");
      target?.focus?.({ preventScroll: true });
    }
  }
  window.addEventListener?.("resize", () => { if (bar && !bar.hidden) syncChipsMask(bar.querySelector?.(".ptx-chips")); });
  let lastAppliedFilter = "";
  function applyFilter() {
    const box = $("#super-thread");
    if (filter || lastAppliedFilter) {
      for (const el of box.children) {
        const hide = !!filter && (el.dataset.ptTopic || el.dataset.ptSeg || "") !== filter;
        if (el.classList.contains("pt-hide") !== hide) el.classList.toggle("pt-hide", hide);
      }
      lastAppliedFilter = filter;
    }
    markAfterTopic(box);
    placeWashes();
  }
  function markAfterTopic(box) {
    let last = box.lastElementChild;
    while (last?.classList.contains("pt-hide")) last = last.previousElementSibling;
    $("#super-working")?.toggleAttribute?.("data-after-topic", !!last?.hasAttribute("data-pt-end"));
  }
  const inWindow = (name) => $$("#super-thread > [data-pt-topic]").some((el) => el.dataset.ptTopic === name);
  const closePending = () => { if (shared.pendingOpen) { shared.pendingOpen = false; shared.renderPendingBar?.(); } };
  function pendingEntryId(name) {
    const t = name && topics.get(name);
    if (!t || t.state !== "pending") return "";
    if (t.pendingId) return t.pendingId;
    const opts = $("#super-thread")?.querySelectorAll?.(`[data-pt-topic="${cssEsc(name)}"] .reply-opts[data-entry]`);
    return opts?.length ? opts[opts.length - 1].dataset?.entry || "" : "";
  }
  function focusDecision(id, prevFilter = "") {
    const placement = shared.readPlacement, topic = filter;
    const finish = () => {
      if (placement !== shared.readPlacement || filter !== topic || shared.view !== "collie") return;
      const sel = `:is(.msg, .event)[data-id="${cssEsc(id)}"]`;
      const inRun = !!shared.runOpen && !$("#run-view")?.hidden;
      const runBox = $("#run-thread");
      const hit = (inRun && (document.querySelector?.(`#run-thread ${sel}`) || [...(runBox?.children || [])].find((el) => entryOf(el) === id)))
        || document.querySelector?.(`#super-thread ${sel}`)
        || [...($("#super-thread")?.children || [])].find((el) => entryOf(el) === id);
      if (!hit || hit.classList?.contains("pt-hide")) {
        if (!shared.runOpen && filter && !inWindow(filter)) { filter = prevFilter; renderBar(); applyFilter(); }
        return;
      }
      if (typeof shared.jumpToEntry !== "function") {
        hit.scrollIntoView?.({ block: "center" });
        shared.replayClass ? shared.replayClass(hit, "flash") : hit.classList?.add("flash");
      }
      hit.querySelector?.(".reply-opt, .reply-ack")?.focus?.({ preventScroll: true });
    };
    if (typeof shared.jumpToEntry === "function") Promise.resolve(shared.jumpToEntry(id)).then(finish);
    else finish();
  }
  function setFilter(name, fromPanel = false) {
    barOpen = false; closePending();
    const pendId = fromPanel && name ? pendingEntryId(name) : "";
    if (!pendId && name && name === filter) name = "";
    if (name && !pendId && !inWindow(name)) { renderBar(); if (typeof shared.openTopic === "function") shared.openTopic(name); return; }
    shared.readPlacement = (shared.readPlacement || 0) + 1;
    const prev = filter; filter = name;
    renderBar({ reveal: !!filter && (filter !== prev || fromPanel), prevFilter: prev, skipFocus: !!pendId });
    if (shared.taskPanel && !shared.taskPanel.hidden && typeof shared.renderTaskPanel === "function") shared.renderTaskPanel();
    if (typeof shared.syncComposerTopic === "function") shared.syncComposerTopic();
    if (filter !== prev && typeof shared.renderSuper === "function") shared.renderSuper({ force: true, scrollBottom: !pendId });
    applyFilter();
    if (pendId) { focusDecision(pendId, prev); return; }
    shared.mainChatScroll?.followBottom();
  }
  function effectiveTopicForEntry(id) {
    if (!id) return { known: false, topic: "" };
    const entries = chatEntries();
    const e = entries.find((x) => x?.id === id);
    if (e) return { known: true, topic: e.topic || T.effectiveTopics(entries).get(e) || "" };
    for (const t of topics.values()) {
      if (t.ids.includes(id) || t.pendingId === id || t.pendingIds?.includes(id)) return { known: true, topic: t.name };
    }
    const el = document.querySelector?.(`#super-thread :is(.msg, .event)[data-id="${cssEsc(id)}"]`);
    const row = el?.closest?.("#super-thread > [data-pt-topic]");
    if (row?.dataset?.ptTopic) return { known: true, topic: row.dataset.ptTopic };
    return { known: false, topic: "" };
  }
  function topicForPane(paneId) {
    if (!paneId) return "";
    const workers = shared.sup?.workers || [];
    const active = typeof shared.workerAtPane === "function"
      ? shared.workerAtPane(paneId)
      : workers.find((x) => !x.ended && x.pane_id === paneId);
    const w = active || workers.find((x) => x.ended && x.pane_id === paneId);
    if (w?.topic) return w.topic;
    if (w?.name) {
      for (const t of topics.values()) if (t.worker === w.name) return t.name;
    }
    return "";
  }
  // Programmatic clear (cross-topic jump / quote send): do not bump readPlacement,
  // because an in-flight jumpToEntry checks placement === shared.readPlacement.
  function clearTopicFilter({ render = true, scrollBottom = false } = {}) {
    if (!filter) return false;
    const prev = filter;
    filter = "";
    barOpen = false;
    renderBar({ prevFilter: prev, skipFocus: true });
    if (shared.taskPanel && !shared.taskPanel.hidden && typeof shared.renderTaskPanel === "function") shared.renderTaskPanel();
    if (typeof shared.syncComposerTopic === "function") shared.syncComposerTopic();
    applyFilter();
    if (render && typeof shared.renderSuper === "function") shared.renderSuper({ force: true, preserve: !scrollBottom, scrollBottom });
    return true;
  }
  function clearTopicFilterForEntry(id, { onlyIfKnown = false } = {}) {
    if (!filter || !id) return false;
    const info = effectiveTopicForEntry(id);
    if (onlyIfKnown && !info.known) return false;
    if (info.topic === filter) return false;
    return clearTopicFilter();
  }
  function clearTopicFilterForPane(paneId) {
    if (!filter || !paneId) return false;
    if (topicForPane(paneId) === filter) return false;
    return clearTopicFilter();
  }
  const readerOverlayMQ = typeof matchMedia === "function" ? matchMedia("(max-width: 1000px)") : null;
  const runCoversBar = () => !!($("#app")?.classList.contains("has-run") && readerOverlayMQ?.matches);
  readerOverlayMQ?.addEventListener?.("change", () => { if (runCoversBar()) closeBar(false); });
  function closeBar(restoreFocus = false) {
    if (!barOpen) return;
    barOpen = false;
    renderBar();
    if (restoreFocus && !runCoversBar()) bar?.querySelector("[data-ptx-bar-toggle]")?.focus();
  }
  function toggleWashes() {
    washes = !washes;
    shared.store.set("topicWashes", washes);
    document.body.classList.toggle("ptx-nowash", !washes);
    renderBar();
    placeWashes();
    shared.refreshMainRail?.();
  }
  document.addEventListener("click", (ev) => {
    if (!ev.target.closest?.("#ptx-bar")) return;
    const f = ev.target.closest("[data-ptx-filter]");
    if (f) {
      const fromPanel = !!f.closest(".ptx-bar-panel");
      const inChips = !fromPanel && (!!f.closest?.(".ptx-chips") || !!f.classList?.contains?.("ptx-chip"));
      if (inChips && isShiftedChipMisclick(ev, f)) { ev.preventDefault(); ev.stopPropagation(); return; }
      const name = f.dataset.ptxFilter, prevFilter = filter;
      const beforeScroll = inChips ? (bar?.querySelector?.(".ptx-chips")?.scrollLeft || 0) : 0;
      const beforeRect = inChips ? f.getBoundingClientRect?.() : null;
      setFilter(name, fromPanel);
      if (inChips && isPointerClick(ev) && filter !== prevFilter) {
        const x = ev.clientX || 0, y = ev.clientY || 0;
        const afterScroll = bar?.querySelector?.(".ptx-chips")?.scrollLeft || 0;
        const afterRect = name ? bar?.querySelector?.(`.ptx-chip[data-ptx-filter="${cssEsc(name)}"]`)?.getBoundingClientRect?.() : null;
        const moved = !beforeRect || !afterRect || beforeRect.width <= 0
          || Math.abs(afterRect.left - beforeRect.left) > 1 || Math.abs(afterScroll - beforeScroll) > 1;
        const hit = (moved || Math.abs(afterRect.right - beforeRect.right) > 1) ? chipAtPoint(x, y) : null;
        chipShiftGuard = hit && (moved || hit.target !== name) ? { target: hit.target, x, y: hit.y, at: Date.now() } : null;
      } else chipShiftGuard = null;
      return;
    }
    chipShiftGuard = null;
    if (ev.target.closest("[data-ptx-eye]")) { toggleWashes(); return; }
    if (ev.target.closest("[data-ptx-bar-toggle]")) { if (runCoversBar()) return; barOpen = !barOpen; if (barOpen) closePending(); renderBar(); }
  });
  document.addEventListener("click", (ev) => {
    if (barOpen && !ev.target.closest?.("#ptx-bar")) closeBar();
  }, true);
  document.addEventListener("keydown", (ev) => {
    if (!barOpen || bar?.hidden || shared.view !== "collie" || ev.defaultPrevented || ev.key !== "Escape") return;
    if ((0, shared.composing)(ev) || $("#app")?.classList.contains("has-file") || runCoversBar() || document.querySelector?.("dialog[open]")) return;
    const taskPopoverOpen = shared.taskPanel && !shared.taskPanel.hidden && !shared.taskDock?.pinned;
    if (shared.pendingOpen || taskPopoverOpen || shared.hdrStatus?.openId) return;
    ev.preventDefault(); ev.stopImmediatePropagation(); closeBar(true);
  });

  const topicRuntime = {
    get topics() { return topics; },
    get topicRenames() { return shared.sup?.topic_renames || null; },
    get okr() { return okr; },
    get bar() { return bar; },
    savedColors,
    chatEntries,
    effectiveTopicForEntry,
    closePending,
    closeBar,
    tx,
  };
});
