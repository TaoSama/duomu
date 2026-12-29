duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get devTimer() { return devTimer; }, set devTimer(value) { devTimer = value; },
    get devAddr() { return devAddr; }, set devAddr(value) { devAddr = value; },
    get pairing() { return pairing; }, set pairing(value) { pairing = value; },
    get devTab() { return devTab; }, set devTab(value) { devTab = value; },
    get workbench() { return workbench; },
  };

  // ───────────────────────────── devices
  let devTimer;
  let devAddr = shared.store.get("pairAddr", "");
  let pairing = { browser: null, machine: null }; // {code, expires}

  // The devices page by what you came for: connecting (pairing a phone or a
  // computer, the other hubs, the phones and browsers in), or the computers
  // and how they are doing.
  let devTab = shared.store.get("devTab", "machines");
  (0, shared.bindTabs)("#dev-tabs", "devices", "#devices-body", () => devTab, (t) => {
    devTab = t; shared.store.set("devTab", t);
    (0, shared.$)("#nav-machines").classList.toggle("on", t === "machines");
    shared.statsFromDrawer = false;
    if (history.state?.fromDrawer) history.replaceState({ ...history.state, fromDrawer: undefined }, "");
    if (shared.current) { shared.current = null; (0, shared.replaceHash)("#/devices"); shared.store.set("last", "#/devices"); }
    shared.syncStatsReturnButton?.();
  }, (saved) => (0, shared.openDevices)(saved));

  // ───────────────────────────── workbench (workbench.js)
  function workbenchActivity(workerProgress) {
    const workers = shared.sup.workers.filter((w) => !w.ended);
    const workerPanes = new Set(), workerSessions = new Set();
    const launches = new Map(), reports = new Map();
    for (const entry of shared.sup.entries) {
      if (entry.removed || entry.role !== "event" || !entry.ref) continue;
      if (entry.tone === "spawn") launches.set(entry.ref, entry);
      if ((entry.tone === "done" || entry.tone === "blocked") && entry.text?.startsWith(entry.ref + " 回报：")) reports.set(entry.ref, entry);
    }
    const rows = [];
    for (const w of workers) {
      const pane = (0, shared.liveWorkerPane)(w);
      if (pane) workerPanes.add(pane.pane_id);
      if (w.session) workerSessions.add((0, shared.markKey)("", w.kind, w.session));
      const status = (0, shared.workerStatus)(w, pane);
      if (!(0, shared.workingStatus)(status) && status !== "retrying") continue;
      const created = Date.parse(w.created_at);
      const currentEntry = (entry) => entry && Date.parse(entry.at) >= created ? entry : null;
      const launch = currentEntry(launches.get(w.name)), report = currentEntry(reports.get(w.name));
      const details = workerProgress?.[w.name];
      const recorded = details?.created_at === w.created_at ? details : null;
      const useRecorded = recorded?.last_report && (!report || Date.parse(recorded.report_at) >= Date.parse(report.at));
      const task = recorded?.task || launch?.text?.replace(/^.*?）：/, "");
      const progress = useRecorded ? recorded.last_report : report?.text?.slice(w.name.length + " 回报：".length);
      const progressAt = useRecorded ? recorded.report_at : report?.at;
      rows.push({
        title: task || (0, shared.workerLabel)(w), detail: progress || (pane ? (0, shared.panePresentation)(pane, { includeMachine: false }).sub : ""),
        status, statusLabel: shared.STATUS_LABEL[status], at: progressAt || w.created_at,
        href: (0, shared.workerHref)(w, pane?.pane_id || "") || (launch ? "#/collie?entry=" + encodeURIComponent(launch.id) : "#/collie"),
      });
    }
    const paneSessions = new Set();
    for (const pane of shared.state.agents) {
      if (pane.session) paneSessions.add((0, shared.markKey)(pane.machine, pane.kind, pane.session));
      if (workerPanes.has(pane.pane_id) || (0, shared.isLocalRouter)(pane) || !(0, shared.workingStatus)(pane.status)) continue;
      const presentation = (0, shared.panePresentation)(pane, { includeMachine: false });
      rows.push({
        title: presentation.name, detail: presentation.sub,
        status: pane.status, statusLabel: shared.STATUS_LABEL[pane.status],
        href: "#/p/" + encodeURIComponent(pane.pane_id),
      });
    }
    const duomuExtSessions = typeof shared.duomuExternalSessionSet === "function"
      ? (0, shared.duomuExternalSessionSet)()
      : null;
    for (const session of shared.ext) {
      if (!session.live || !(0, shared.workingStatus)(session.status) || (0, shared.readOnlyHidden)(session)) continue;
      if (typeof shared.isDuomuExternal === "function" && (0, shared.isDuomuExternal)(session, duomuExtSessions)) continue;
      const key = (0, shared.markKey)(session.machine, session.kind, session.session);
      if (workerSessions.has((0, shared.markKey)("", session.kind, session.session)) || paneSessions.has(key)) continue;
      rows.push({
        title: shared.marks[key]?.title || (0, shared.extName)(session), detail: session.app || "",
        status: session.status, statusLabel: shared.STATUS_LABEL[session.status], at: session.updated,
        href: "#/x/" + encodeURIComponent(session.id),
      });
    }
    return rows;
  }

  function workbenchInboxAttention() {
    return shared.wbMessages.show(shared.inboxList.present(shared.autoData.inbox), "need").map((conv) => {
      const chat = encodeURIComponent(conv.chat).replace(/[!'()*]/g, (ch) => "%" + ch.charCodeAt(0).toString(16).toUpperCase());
      const href = "#/inbox/" + conv.ext + "/" + chat;
      const reply = conv.at_me || (conv.kind === "dm" && !conv.owner && !conv.muted && !shared.wbMessages.alert(conv));
      const label = globalThis.DuomuI18n?.localizeExtLabel?.(conv.ext, conv.label) || conv.label;
      return {
        id: conv.id, title: conv.name || label, detail: conv.preview || label,
        tag: reply ? (globalThis.DuomuI18n?.t("wb.tagReply") ?? "待回") : (globalThis.DuomuI18n?.t("wb.tagWatch") ?? "关注"), at: conv.last_at,
        href: (0, shared.inboxLink)(href, { extension: true }) ? href : shared.legacyInboxPath,
      };
    });
  }

  function workbenchAlerts() {
    if (shared.hasComputedAlerts && Array.isArray(shared.activeAlertItems)) {
      return shared.activeAlertItems.filter((item) => item && item.sev !== "info");
    }
    const M = globalThis.duomuTopAlerts;
    const raw = Array.isArray(shared.sup?.resource_alerts) ? shared.sup.resource_alerts : [];
    if (!M) return [];
    const localize = (text) => globalThis.DuomuI18n?.localizeAlertText?.(text) ?? String(text ?? "");
    const built = M.buildItems({ resourceAlerts: raw, localize, nowMs: Date.now() });
    return M.reconcileSnoozed(built, M.readSnoozed(), Date.now(), { pruneMissing: false })
      .visible.filter((item) => item && item.sev !== "info");
  }

  const workbenchAgendaInputs = () => ({
    pending: (0, shared.activePending)(), entries: shared.sup.entries, workers: shared.sup.workers,
  });

  const WB_INBOX_SNAP_KEY = "duomu.wbInboxSnap.v1";
  const WB_AUTH_GEN_KEY = "duomu.hsAuthGen";
  function readWbInboxSnap() {
    try {
      const raw = localStorage.getItem(WB_INBOX_SNAP_KEY);
      if (!raw) return null;
      const p = JSON.parse(raw);
      if (!p || p.authGen !== (localStorage.getItem(WB_AUTH_GEN_KEY) || "0")) return null;
      if (!Number.isFinite(p.savedAt) || Date.now() - p.savedAt > 12 * 60 * 60 * 1000) return null;
      return p;
    } catch { return null; }
  }
  function saveWbInboxSnap(attention, unread) {
    try {
      localStorage.setItem(WB_INBOX_SNAP_KEY, JSON.stringify({
        authGen: localStorage.getItem(WB_AUTH_GEN_KEY) || "0",
        savedAt: Date.now(),
        attention: Array.isArray(attention) ? attention.slice(0, 8) : [],
        unread: Number.isFinite(unread) ? unread : null,
      }));
    } catch { /* ignore storage errors */ }
  }

  function workbenchAgenda(workerProgress) {
    const cachedInbox = !shared.autoData.inbox ? readWbInboxSnap() : null;
    const inboxVal = shared.autoData.inbox || (cachedInbox && Number.isFinite(cachedInbox.unread) ? { unread: cachedInbox.unread } : undefined);
    const snapshot = { ...workbenchAgendaInputs(), router: shared.sup.router,
      machines: shared.localState.machines, inbox: inboxVal,
      alerts: workbenchAlerts(), alertInlineSnoozeId: shared.topAlertInlineSnoozeId || "" };
    if (shared.view !== "wb" || (shared.current && shared.current !== window.duomuWorkbenchShell.completedTasksPage && !shared.current.startsWith("_/item/"))) return snapshot;
    let inboxAttention;
    if (shared.autoData.inbox) {
      inboxAttention = workbenchInboxAttention();
      const presented = shared.inboxList.present(shared.autoData.inbox);
      const unread = Array.isArray(presented?.convs)
        ? presented.convs.filter((c) => !c.hidden && !c.muted && c.unread > 0).length
        : undefined;
      saveWbInboxSnap(inboxAttention, unread);
    } else {
      inboxAttention = Array.isArray(cachedInbox?.attention) ? cachedInbox.attention : [];
    }
    return {
      ...snapshot, activity: workbenchActivity(workerProgress), inboxAttention,
      inboxState: shared.autoErr.inbox ? "error" : shared.autoData.inbox ? "ready" : (cachedInbox ? "ready" : "loading"),
      sessionReplies: (0, shared.panePrompts)({ includeMachine: false }).map((p) => ({ id: p.pane, pane: p.pane, title: p.summary, detail: p.context,
        tag: (globalThis.DuomuI18n?.t("wb.tagNeedReply") ?? "待你回复"), href: (0, shared.replyHref)(p) })),
    };
  }

  // A shortcut module opens one of Duomu's pages on a given tab.
  const workbench = window.duomuWorkbench.mount({
    // The assistant needs room for a third column in addition to navigation and content.
    narrowViewport: globalThis.matchMedia?.("(max-width: 760px), (max-height: 500px) and (pointer: coarse)") ?? shared.narrowMQ,
    api:shared.api, toast:shared.toast, esc:shared.esc, ask:shared.ask, busy:shared.busy, goHome: shared.goWbHome, agenda: workbenchAgenda, openTaskFile:shared.openTaskFile,
    onAlertAction: (event) => shared.handleTopAlertClick?.(event),
    completedTasks: () => shared.sup.workbench === true ? shared.taskCompletions.snapshot() || {} : null,
    loadCompletedTasks: () => { if (shared.taskAuthenticated && shared.sup.workbench === true) shared.taskCompletions.refresh(); },
    agendaInputs: workbenchAgendaInputs, inbox: () => shared.autoData.inbox,
    trackOverlay: shared.trackOverlay, untrackOverlay: shared.untrackOverlay,
    refreshMessages: () => (0, shared.loadAuto)(),
    load: shared.fetchAuto,
    review: { read: () => shared.store.get("wbReview", null), write: (records) => shared.store.set("wbReview", records) },
    exit() {
      // On mobile the Duomu tab returns to the app. Keep the session list
      // immediately below the conversation for its header Back button.
      if ((0, shared.narrow)() && (0, shared.prevHistoryHash)() === "#/") { (0, shared.replaceHash)("#/collie"); (0, shared.route)(); return; }
      if ((0, shared.narrow)()) (0, shared.replaceHash)("#/");
      location.hash = "#/collie";
    },
    openLink([v, tab]) {
      if (v === "auto") { shared.autoTab = tab; shared.store.set("autoTab", tab); }
      if (v === "devices") { devTab = tab; shared.store.set("devTab", tab); }
      location.hash = "#/" + v;
    },
  });

  // Workbench messages: IME-safe debounced search, keyed incremental patching,
  // focus-preserving server search updates, and scroll/click progressive window expansion.
  const wbMessagesOverview = (0, shared.$)("#wb-messages-overview");
  const wbMessagesPage = (0, shared.$)("#wb-messages");
  const origDrawInboxSearchRows = shared.drawInboxSearchRows;
  const origRefreshInboxSearch = shared.refreshInboxSearch;
  function drawWorkbenchSearchRows(r = shared.inboxList.present(shared.autoData.inbox)) {
    const ul = (0, shared.$)("#inbox-rows");
    if (!ul || !r || !shared.wbMessages?.renderPatchedRows) return;
    const channel = (0, shared.selectedInboxChannel)();
    const sub = (0, shared.selectedInboxFilter)(channel);
    const shown = shared.wbMessages.renderPatchedRows(ul, r, shared.inboxCur, channel, sub, shared.inboxQuery, shared.inboxSearchMatches);
    const root = wbMessagesOverview || (0, shared.inboxControls)?.();
    const cnt = root?.querySelector(".inbox-search-cnt");
    if (cnt) cnt.textContent = String(shown.length);
    const meta = root?.querySelector(".inbox-search-meta");
    if (meta) meta.hidden = !shared.inboxQuery.trim();
    const readAllBtn = root?.querySelector("[data-inbox-read-all]");
    if (readAllBtn) readAllBtn.disabled = !shown.some((c) => c.unread > 0);
  }
  const refreshWorkbenchInboxSearch = () => origRefreshInboxSearch?.(drawWorkbenchSearchRows);
  if (typeof origDrawInboxSearchRows === "function") {
    Object.defineProperty(shared, "drawInboxSearchRows", {
      configurable: true, enumerable: true,
      get() {
        return (r, syncFilters) => ((0, shared.workbenchInbox)() ? drawWorkbenchSearchRows(r) : origDrawInboxSearchRows(r, syncFilters));
      },
    });
  }
  if (typeof origRefreshInboxSearch === "function") {
    Object.defineProperty(shared, "refreshInboxSearch", {
      configurable: true, enumerable: true,
      get() {
        return () => ((0, shared.workbenchInbox)() ? refreshWorkbenchInboxSearch() : origRefreshInboxSearch());
      },
    });
  }
  if (wbMessagesOverview && shared.wbMessages?.createSearchController) {
    const commitWbSearchQuery = (query, draw) => {
      shared.inboxQuery = query;
      shared.inboxSearchRequest?.abort();
      clearTimeout(shared.inboxSearchTimer);
      shared.inboxSearchTimer = null;
      shared.inboxSearchMatches = new Set();
      if (draw) {
        shared.wbMessages.resetWindow?.();
        drawWorkbenchSearchRows();
      }
      if (query.trim()) {
        shared.inboxSearchTimer = setTimeout(() => {
          shared.inboxSearchTimer = null;
          refreshWorkbenchInboxSearch();
        }, 200);
      }
    };
    const wbSearchCtrl = shared.wbMessages.createSearchController({
      delayMs: 120,
      onCommit(query) {
        if (!(0, shared.workbenchInbox)()) return;
        commitWbSearchQuery(query, true);
      },
    });
    wbMessagesOverview.addEventListener("compositionstart", (e) => {
      if (e.target.matches?.("[data-inbox-search]")) wbSearchCtrl.onCompositionStart();
    }, true);
    wbMessagesOverview.addEventListener("compositionend", (e) => {
      if (e.target.matches?.("[data-inbox-search]")) wbSearchCtrl.onCompositionEnd(e.target.value);
    }, true);
    wbMessagesOverview.addEventListener("input", (e) => {
      if (!e.target.matches?.("[data-inbox-search]")) return;
      e.stopImmediatePropagation();
      wbSearchCtrl.onInput(e.target.value, { isComposing: !!e.isComposing });
    }, true);
    wbMessagesOverview.addEventListener("keydown", (e) => {
      if (e.key === "Escape" && e.target.matches?.("[data-inbox-search]")) wbSearchCtrl.cancel();
    }, true);
    wbMessagesOverview.addEventListener("click", (e) => {
      if (e.target.closest?.("[data-inbox-search-clear], [data-wb-inbox-search-toggle]")) {
        wbSearchCtrl.cancel();
        return;
      }
      if (e.target.closest?.("[data-wb-inbox-filter], [data-inbox-channel]")) {
        const wasComposing = wbSearchCtrl.isComposing();
        const searchInput = wbMessagesOverview.querySelector("[data-inbox-search]");
        wbSearchCtrl.cancel();
        shared.wbMessages.resetWindow?.();
        if (searchInput && !wasComposing && searchInput.value !== shared.inboxQuery) {
          commitWbSearchQuery(searchInput.value, false);
        }
      }
    }, true);
  }
  if (wbMessagesPage && shared.wbMessages?.appendMoreRows) {
    const expandMore = () => {
      if (!(0, shared.workbenchInbox)()) return;
      const ul = (0, shared.$)("#inbox-rows");
      const r = shared.inboxList.present(shared.autoData.inbox);
      if (!ul || !r) return;
      const channel = (0, shared.selectedInboxChannel)();
      const sub = (0, shared.selectedInboxFilter)(channel);
      shared.wbMessages.appendMoreRows(ul, r, shared.inboxCur, channel, sub, shared.inboxQuery, shared.inboxSearchMatches);
    };
    wbMessagesPage.addEventListener("click", (e) => {
      if (e.target.closest?.("[data-wb-messages-load-more]")) expandMore();
    });
    wbMessagesPage.addEventListener("scroll", (e) => {
      const list = e.target;
      if (!list?.classList?.contains("inbox-list")) return;
      if (list.scrollHeight - list.scrollTop - list.clientHeight <= 240) expandMore();
    }, { capture: true, passive: true });
  }

});
