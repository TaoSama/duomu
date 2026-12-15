collieApp.register(function* (shared) {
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
        title: task || (0, shared.workerLabel)(w), detail: progress || (pane ? (0, shared.panePresentation)(pane).sub : ""),
        status, statusLabel: shared.STATUS_LABEL[status], at: progressAt || w.created_at,
        href: (0, shared.workerHref)(w, pane?.pane_id || "") || (launch ? "#/collie?entry=" + encodeURIComponent(launch.id) : "#/collie"),
      });
    }
    const paneSessions = new Set();
    for (const pane of shared.state.agents) {
      if (pane.session) paneSessions.add((0, shared.markKey)(pane.machine, pane.kind, pane.session));
      if (workerPanes.has(pane.pane_id) || (0, shared.isLocalRouter)(pane) || !(0, shared.workingStatus)(pane.status)) continue;
      const presentation = (0, shared.panePresentation)(pane);
      rows.push({
        title: presentation.name, detail: presentation.sub,
        status: pane.status, statusLabel: shared.STATUS_LABEL[pane.status],
        href: "#/p/" + encodeURIComponent(pane.pane_id),
      });
    }
    const collieExtSessions = typeof shared.collieExternalSessionSet === "function"
      ? (0, shared.collieExternalSessionSet)()
      : null;
    for (const session of shared.ext) {
      if (!session.live || !(0, shared.workingStatus)(session.status) || (0, shared.readOnlyHidden)(session)) continue;
      if (typeof shared.isCollieExternal === "function" && (0, shared.isCollieExternal)(session, collieExtSessions)) continue;
      const key = (0, shared.markKey)(session.machine, session.kind, session.session);
      if (workerSessions.has((0, shared.markKey)("", session.kind, session.session)) || paneSessions.has(key)) continue;
      rows.push({
        title: shared.marks[key]?.title || (0, shared.extName)(session), detail: session.app || (0, shared.machineName)(session.machine),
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
      const label = globalThis.CollieI18n?.localizeExtLabel?.(conv.ext, conv.label) || conv.label;
      return {
        id: conv.id, title: conv.name || label, detail: conv.preview || label,
        tag: reply ? (globalThis.CollieI18n?.t("wb.tagReply") ?? "待回") : (globalThis.CollieI18n?.t("wb.tagWatch") ?? "关注"), at: conv.last_at,
        href: (0, shared.inboxLink)(href, { extension: true }) ? href : shared.legacyInboxPath,
      };
    });
  }

  const workbenchAgendaInputs = () => ({
    pending: (0, shared.activePending)(), entries: shared.sup.entries, workers: shared.sup.workers,
  });

  function workbenchAgenda(workerProgress) {
    const snapshot = { ...workbenchAgendaInputs(), router: shared.sup.router,
      machines: shared.localState.machines, inbox: shared.autoData.inbox };
    if (shared.view !== "wb" || (shared.current && shared.current !== window.collieWorkbenchShell.completedTasksPage && !shared.current.startsWith("_/item/"))) return snapshot;
    return {
      ...snapshot, activity: workbenchActivity(workerProgress), inboxAttention: workbenchInboxAttention(),
      inboxState: shared.autoErr.inbox ? "error" : shared.autoData.inbox ? "ready" : "loading",
      sessionReplies: (0, shared.panePrompts)().map((p) => ({ id: p.pane, pane: p.pane, title: p.summary, detail: p.context,
        tag: (globalThis.CollieI18n?.t("wb.tagNeedReply") ?? "待你回复"), href: (0, shared.replyHref)(p) })),
    };
  }

  // A shortcut module opens one of Collie's pages on a given tab.
  const workbench = window.collieWorkbench.mount({
    narrowViewport: shared.narrowMQ,
    api:shared.api, toast:shared.toast, esc:shared.esc, ask:shared.ask, busy:shared.busy, goHome: shared.goWbHome, agenda: workbenchAgenda, openTaskFile:shared.openTaskFile,
    completedTasks: () => shared.sup.workbench === true ? shared.taskCompletions.snapshot() || {} : null,
    loadCompletedTasks: () => { if (shared.taskAuthenticated && shared.sup.workbench === true) shared.taskCompletions.refresh(); },
    agendaInputs: workbenchAgendaInputs, inbox: () => shared.autoData.inbox,
    inboxCount: () => shared.wbMessages.countNeed(shared.inboxList.present(shared.autoData.inbox)),
    messageMeta: () => shared.wbMessages.meta(shared.autoData.inbox),
    refreshMessages: () => (0, shared.loadAuto)(),
    load: shared.fetchAuto,
    review: { read: () => shared.store.get("wbReview", null), write: (records) => shared.store.set("wbReview", records) },
    exit() {
      // On mobile the Collie tab returns to the app. Keep the session list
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

});
