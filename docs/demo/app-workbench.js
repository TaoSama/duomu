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
    // The row shows its own time.
    const paneDetail = ({ sub, subTime }) => subTime && sub.endsWith(" · " + subTime) ? sub.slice(0, -subTime.length - 3) : sub;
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
      const progress = useRecorded ? recorded.last_report : report?.text?.slice(w.name.length + " 回报：".length);
      const progressAt = useRecorded ? recorded.report_at : report?.at;
      rows.push({
        title: w.topic || (0, shared.workerLabel)(w), detail: progress || (pane ? paneDetail((0, shared.panePresentation)(pane, { includeMachine: false })) : ""),
        status, statusLabel: shared.STATUS_LABEL[status], at: progressAt || w.created_at,
        href: (0, shared.workerHref)(w, pane?.pane_id || "") || (launch ? duomuMainRoute.entry(launch.id) : duomuMainRoute.home),
      });
    }
    const paneSessions = new Set();
    for (const pane of shared.state.agents) {
      if (pane.session) paneSessions.add((0, shared.markKey)(pane.machine, pane.kind, pane.session));
      if (workerPanes.has(pane.pane_id) || (0, shared.isLocalRouter)(pane) || !(0, shared.workingStatus)(pane.status)) continue;
      const presentation = (0, shared.panePresentation)(pane, { includeMachine: false });
      rows.push({
        title: presentation.name, detail: paneDetail(presentation),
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

  // An answer the hub never confirmed: it may have arrived, so it can only be sent again as it was.
  const unsentPick = (id) => (shared.pendingSays || []).find((m) => m.body?.pick && m.re?.entry === id && m.receipt?.state === "unknown");
  function workbenchPending() {
    const open = new Set((0, shared.activePending)());
    return (shared.sup.pending || []).flatMap((item) => {
      const unsent = open.has(item) ? null : unsentPick(item.id);
      return open.has(item) ? [{ ...item, summary: shared.noticeText?.(item.summary) ?? item.summary }] : unsent ? [{ ...item, unsent: unsent.text }] : [];
    });
  }

  const workbenchAgendaInputs = () => ({
    pending: workbenchPending(), entries: shared.sup.entries, workers: shared.sup.workers,
    day_summary_rev: shared.sup.day_summary_rev,
  });

  function workbenchAgenda(workerProgress) {
    const snapshot = { ...workbenchAgendaInputs(), router: shared.sup.router,
      machines: shared.localState.machines, inbox: shared.autoData.inbox,
      alerts: workbenchAlerts(), alertInlineSnoozeId: shared.view === "wb" ? (shared.topAlertInlineSnoozeId || "") : "" };
    // Drawn behind another phone tab it needs all of this too, or its cards would only appear once it opens.
    const today = shared.view === "wb" ? !shared.current || shared.current === window.duomuWorkbenchShell.completedTasksPage || shared.current.startsWith("_/item/")
      : !!shared.tabShell?.isParked("today");
    if (!today) return snapshot;
    return {
      ...snapshot, timers: shared.autoData.timers?.timers, activity: workbenchActivity(workerProgress), inboxAttention: workbenchInboxAttention(),
      inboxState: shared.autoErr.inbox ? "error" : shared.autoData.inbox ? "ready" : "loading",
      sessionReplies: (0, shared.panePrompts)({ includeMachine: false }).map((p) => ({ id: p.pane, pane: p.pane, title: p.summary, detail: p.context,
        tag: (globalThis.DuomuI18n?.t("wb.tagNeedReply") ?? "待你回复"), href: (0, shared.replyHref)(p) })),
    };
  }

  function todayUploadTarget() {
    const t = typeof shared.targetNow === "function" ? (0, shared.targetNow)() : {};
    const machine = t?.machine && t.machine !== "local" ? t.machine : "";
    const hub = typeof shared.hubOf === "function" ? (0, shared.hubOf)(machine) : null;
    return { machine, hub };
  }

  function createTodayFileBox(getDraft, onDraw, onSave) {
    if (typeof shared.bindFiles !== "function") return null;
    const form = document.createElement("form");
    form.innerHTML = `<div class="files"></div><button type="button" class="attach"></button><input type="file"><textarea></textarea>`;
    return (0, shared.bindFiles)(form, getDraft, () => getDraft().files, onDraw, onSave);
  }

  async function answerDecision(id, send) {
    if (shared.optBusy.has(id)) return false;
    shared.optBusy.add(id);
    try {
      const sent = await send();
      if (sent.receipt.state === "conflict") return true; // answered elsewhere; the send said so
      if (sent.receipt.state !== "queued") throw new Error(sent.receipt.reason);
      shared.markJustSettled(id);
      return true;
    } finally { shared.optBusy.delete(id); }
  }
  function pickDecision({ id }, choice) {
    return answerDecision(id, () => {
      const entry = (0, shared.chatEntries)().find((e) => e.id === id);
      return (0, shared.sendSuper)(choice,
        { entry: id, who: "Duomu", text: entry?.text || "", ...(entry?.topic ? { topic: entry.topic } : {}) },
        choice, null, { pick: true });
    });
  }
  function resendDecision(id) {
    const say = unsentPick(id);
    return say ? answerDecision(id, async () => { await (0, shared.submitSuperSay)(say); return say; }) : false;
  }

  // A shortcut module opens one of Duomu's pages on a given tab.
  const workbench = window.duomuWorkbench.mount({
    // The assistant needs room for a third column in addition to navigation and content.
    narrowViewport: globalThis.matchMedia?.("(max-width: 760px), (max-height: 500px) and (pointer: coarse)") ?? shared.narrowMQ,
    api:shared.api, handOffOnce: (...args) => (0, shared.handOffOnce)(...args), toast:shared.toast, esc:shared.esc, ask:shared.ask, busy:shared.busy, syncPick: shared.syncPick, goHome: shared.goWbHome, afterOverlayBack: shared.afterOverlayBack, agenda: workbenchAgenda, openTaskFile:shared.openTaskFile,
    todayCapture: {
      toast: shared.toast,
      sendSuper: (...args) => (0, shared.sendSuper)(...args),
      submitSuperSay: (...args) => (0, shared.submitSuperSay)(...args),
      pendingSays: () => shared.pendingSays || [],
      chatEntries: () => (typeof shared.chatEntries === "function" ? (0, shared.chatEntries)() : shared.sup?.entries || []),
      createFileBox: createTodayFileBox,
      withFiles: (...args) => (0, shared.withFiles)(...args),
      getUploadTarget: todayUploadTarget,
      optBusy: {
        has: (id) => !!shared.optBusy?.has?.(id),
        add: (id) => shared.optBusy?.add?.(id),
        delete: (id) => shared.optBusy?.delete?.(id),
      },
      optSettledLocal: {
        get: (id) => shared.optSettledLocal?.get?.(id),
        set: (id, val) => shared.optSettledLocal?.set?.(id, val),
      },
      markJustSettled: (id) => shared.markJustSettled?.(id),
      cancelAutoPickOnDraft: (id) => (typeof shared.cancelAutoPickOnDraft === "function" ? (0, shared.cancelAutoPickOnDraft)(id) : true),
      dismissPending: (id) => shared.dismissPending?.(id),
      renderMarkdown: (text) => (typeof shared.md === "function" ? (0, shared.md)(text) : null),
      getDraftStorage: () => shared.draftStorage || globalThis.duomuShareStorage || null,
      getDraftSession: () => (0, shared.retryDraftSession)(shared.draftSession),
      sendTapActive: (scope) => !!shared.mobileSendTapActive?.(scope),
    },
    onAlertAction: (event) => shared.handleTopAlertClick?.(event),
    completedTasks: () => shared.sup.workbench === true ? shared.taskCompletions.snapshot() || {} : null,
    loadCompletedTasks: () => { if (shared.taskAuthenticated && shared.sup.workbench === true) shared.taskCompletions.refresh(); },
    agendaInputs: workbenchAgendaInputs, inbox: () => shared.autoData.inbox,
    trackOverlay: shared.trackOverlay, untrackOverlay: shared.untrackOverlay,
    refreshMessages: () => (0, shared.loadAuto)(),
    // Drawn while another tab is on screen, it uses what is already loaded.
    load: (src) => shared.tabShell?.isParked("today") && shared.autoData[src] ? Promise.resolve(shared.autoData[src]) : (0, shared.fetchAuto)(src),
    // Answering here is answering the chat's card, so every device settles with it.
    dialogCard: (pane) => (0, shared.dialogCard)(pane),
    decisions: {
      ack: (id) => (0, shared.dismissPending)(id),
      ignore: (id) => (0, shared.dismissReplyReminder)(id),
      pick: pickDecision,
      resend: resendDecision,
    },
    review: window.duomuWorkbenchSnooze.mount({
      api: shared.api,
      hub: { read: () => shared.sup.wb_snoozes, write: (view) => { shared.sup.wb_snoozes = view; } },
      storage: { read: () => shared.store.get("wbReview", null), write: (marks) => shared.store.set("wbReview", marks), clear: () => shared.store.del("wbReview") },
    }),
    exit() {
      // On mobile the Duomu tab returns to the app. Keep the session list
      // immediately below the conversation for its header Back button.
      if ((0, shared.narrow)() && (0, shared.prevHistoryHash)() === "#/") { (0, shared.replaceHash)(duomuMainRoute.home); (0, shared.route)(); return; }
      if ((0, shared.narrow)()) (0, shared.replaceHash)("#/");
      location.hash = duomuMainRoute.home;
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
