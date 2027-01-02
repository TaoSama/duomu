duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get showLogin() { return showLogin; },
    get setLoginError() { return setLoginError; },
    get setBootScreen() { return setBootScreen; },
    get forgetAccount() { return forgetAccount; },
    get holdAuthGen() { return holdAuthGen; },
    get authChanged() { return authChanged; },
    get changeAuthGen() { return changeAuthGen; },
    get startOver() { return startOver; },
    get login() { return login; },
    get pair() { return pair; },
    get reconcileAuthPrincipal() { return reconcileAuthPrincipal; },
    get initialPaneState() { return initialPaneState; },
    get state() { return state; }, set state(value) { state = value; },
    get localState() { return localState; }, set localState(value) { localState = value; },
    get setLocalState() { return setLocalState; },
    get loadHubs() { return loadHubs; },
    get superRead() { return superRead; },
    get readPlacement() { return readPlacement; }, set readPlacement(value) { readPlacement = value; },
    get readOpenPending() { return readOpenPending; }, set readOpenPending(value) { readOpenPending = value; },
    get readSending() { return readSending; }, set readSending(value) { readSending = value; },
    get sup() { return sup; }, set sup(value) { sup = value; },
    get routerQueued() { return routerQueued; },
    get supFreshness() { return supFreshness; }, set supFreshness(value) { supFreshness = value; },
    get nextFreshness() { return nextFreshness; },
    get markSupFresh() { return markSupFresh; },
    get view() { return view; }, set view(value) { view = value; },
    get current() { return current; }, set current(value) { current = value; },
    get connect() { return connect; },
    get sseDisconnected() { return sseDisconnected; }, set sseDisconnected(value) { sseDisconnected = !!value; },
    get sseTransportDown() { return sseTransportDown; }, set sseTransportDown(value) { sseTransportDown = !!value; },
    get primarySSEConnState() { return primarySSEConnState; },
    get notePlannedHubRestart() { return notePlannedHubRestart; },
    get clearPlannedHubRestart() { return clearPlannedHubRestart; },
    get markSeen() { return markSeen; },
  };

  // ───────────────────────────── auth
  let loginError = null;
  let bootScreenState = "hidden";
  function renderBootScreen() {
    const screen = typeof document !== "undefined" ? document.getElementById?.("boot-screen") : null;
    if (!screen) return;
    if (bootScreenState === "hidden") {
      screen.removeAttribute("aria-busy");
      delete screen.dataset.state;
      screen.hidden = true;
      return;
    }
    const title = document.getElementById("boot-title");
    const detail = document.getElementById("boot-detail");
    const actions = document.getElementById("boot-actions");
    const t = (key, zh) => globalThis.DuomuI18n?.t(key) ?? zh;
    screen.dataset.state = bootScreenState;
    if (bootScreenState === "loading") {
      screen.setAttribute("aria-busy", "true");
      if (title) { title.textContent = t("boot.loading", "正在连接 Duomu…"); title.classList.add("visually-hidden"); }
      if (detail) { detail.textContent = ""; detail.hidden = true; }
      if (actions) actions.hidden = true;
    } else if (bootScreenState === "offline") {
      screen.removeAttribute("aria-busy");
      if (title) { title.textContent = t("boot.offlineTitle", "当前已离线"); title.classList.remove("visually-hidden"); }
      if (detail) { detail.textContent = t("boot.offlineDetail", "网络已断开，恢复联网后将自动重连。"); detail.hidden = false; }
      if (actions) actions.hidden = false;
    } else if (bootScreenState === "retrying") {
      screen.removeAttribute("aria-busy");
      if (title) { title.textContent = t("boot.retryingTitle", "暂时无法连接"); title.classList.remove("visually-hidden"); }
      if (detail) { detail.textContent = t("boot.retryingDetail", "服务或网络暂时不可用，将自动重试。"); detail.hidden = false; }
      if (actions) actions.hidden = false;
    } else {
      screen.removeAttribute("aria-busy");
      if (title) { title.textContent = t("boot.failedTitle", "暂时无法连接"); title.classList.remove("visually-hidden"); }
      if (detail) { detail.textContent = t("boot.failedDetail", "请检查网络或服务状态后重试。"); detail.hidden = false; }
      if (actions) actions.hidden = false;
    }
    screen.hidden = false;
  }
  function setBootScreen(next = "hidden") {
    bootScreenState = next || "hidden";
    renderBootScreen();
  }
  (typeof document !== "undefined" ? document.getElementById?.("boot-retry") : null)?.addEventListener("click", () => {
    (0, shared.retryBoot)?.();
  });
  function setLoginError(next = null) {
    loginError = next;
    renderLoginError();
  }
  function renderLoginError() {
    const el = (0, shared.$)("#login-error");
    if (!el) return;
    if (!loginError) { el.textContent = ""; return; }
    el.textContent = loginError.kind === "pair"
      ? (globalThis.DuomuI18n?.localizeServerText?.(loginError.raw) ?? loginError.raw)
      : (globalThis.DuomuI18n?.t("login.badToken") ?? "令牌不对");
  }
  // Whoever signs in next must not see, or keep receiving, what this account had.
  // Requests still under way are void too: api() checks signOutVersion.
  function forgetAccount() {
    liveEv?.close();
    liveEv = null;
    signedOut = true;
    for (const r of shared.remote?.values() ?? []) dropHub(r);
    shared.remote?.clear();
    shared.closeStream?.();
    shared.closeExt?.();
    globalThis.clearInterval?.(shared.extTimer); // boot starts it again
    sup = { router: { status: "asleep" }, entries: [], workers: [], queued: 0 };
    state = localState = initialPaneState;
    shared.ext = [];
    shared.hist = [];
  }
  function showLogin() {
    // Invalidate boot work and older authenticated responses on every 401
    // session transition. Test/embed hosts may not provide the counter.
    if (typeof shared.signOutVersion === "number") shared.signOutVersion++;
    globalThis.duomuLarkReader?.close();
    lastTasksVersion = undefined;
    lastBookmarksVersion = undefined;
    lastTimersVersion = undefined;
    supFreshness = 0;
    clearSSEDisconnectState();
    const appEl = (0, shared.$)("#app");
    if (appEl && !appEl.hidden) loginError = null;
    renderLoginError();
    shared.tabShell?.reset();
    if (view === "wb" || shared.hostedPage) shared.workbench.close();
    if (view === "settings") shared.closeSettings();
    shared.closeShortcutDialog?.();
    (0, shared.resetTaskPanel)();
    if (typeof shared.resetBookmarks === "function") shared.resetBookmarks();
    (0, shared.resetHeaderStatus)?.();
    if (typeof shared.clearDockBadge === "function") shared.clearDockBadge();
    (0, shared.dropSnap)();
    shared.forgetAllThreads?.();
    forgetAccount();
    shared.resetLeaderPins?.();
    (0, shared.cancelBootRetry)?.();
    setBootScreen("hidden");
    if (appEl) appEl.hidden = true;
    (0, shared.$)("#login").hidden = false;
    // Drop the in-memory history mirror on every sign-out/401 path so a stale
    // list cannot be recalled before the next authenticated boot reloads it.
    shared.sessionPrincipal = "";
    void globalThis.duomuXfer?.sweepDownloadCache?.({ all: true })?.catch?.(() => {});
    (0, shared.promptHistory)?.clear?.();
    (0, shared.clearPromptLibrary)?.();
    shared.sharePicker.auth(false);
    setTimeout(() => (0, shared.$)("#login-token").focus(), 50);
  }
  // "auth-gen" changes with every sign-in and sign-out, in any tab. What a page
  // loaded under another one is void: boot starts over, no snapshot is kept.
  const readAuthGen = () => shared.store.get("auth-gen", null);
  let authGen = null; // the one this page's data belongs to
  function holdAuthGen() { authGen = readAuthGen(); }
  const authChanged = () => readAuthGen() !== authGen;
  function changeAuthGen() {
    shared.store.del("snap"); // first: with storage full, this makes room for the id
    // Without room still, none at all differs from the one there was.
    if (!shared.store.set("auth-gen", shared.draftStorage.newID())) shared.store.del("auth-gen");
    holdAuthGen();
  }
  // Boot again rather than ask only for what is still missing: all the earlier
  // run has or still gets is void. Nothing shows until claimAccount knows whose
  // sign-in this is; the same account finds its unsent text where it was.
  function startOver() {
    if (!authChanged()) return false;
    (0, shared.$)("#app").hidden = true;
    (0, shared.boot)();
    return true;
  }
  async function login(token) {
    const sw = (0, shared.beginHeaderStatusAuthSwitch)?.();
    try {
      const res = await fetch("/api/login", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ token }) });
      if (!res.ok) throw new Error("bad token");
      changeAuthGen();
      globalThis.duomuFeedbackDiagnostics?.clear();
    } finally {
      (0, shared.endHeaderStatusAuthSwitch)?.(sw);
    }
  }
  // A name the hub shows in its device list, e.g. "iPhone · Safari".
  function deviceName() {
    const ua = navigator.userAgent;
    const dev = /iPhone/.test(ua) ? "iPhone" : /iPad/.test(ua) ? "iPad" : /Android/.test(ua) ? "Android"
      : /Macintosh/.test(ua) ? "Mac" : /Windows/.test(ua) ? "Windows" : /Linux/.test(ua) ? "Linux" : (globalThis.DuomuI18n?.t("common.device") ?? "设备");
    const br = /EdgA?\//.test(ua) ? "Edge" : /Chrome\//.test(ua) ? "Chrome" : /Firefox\//.test(ua) ? "Firefox" : /Safari\//.test(ua) ? "Safari" : (globalThis.DuomuI18n?.t("common.browser") ?? "浏览器");
    return `${dev} · ${br}`;
  }
  async function pair(code) {
    const sw = (0, shared.beginHeaderStatusAuthSwitch)?.();
    try {
      const res = await fetch("/api/pair", { method: "POST", headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ code, kind: "browser", name: deviceName() }) });
      if (!res.ok) throw new Error((await res.json().catch(() => ({}))).error || "配对失败");
      changeAuthGen();
      globalThis.duomuFeedbackDiagnostics?.clear();
    } finally {
      (0, shared.endHeaderStatusAuthSwitch)?.(sw);
    }
  }
  const loginLang = (0, shared.$)("#login .login-lang");
  loginLang?.addEventListener("click", (e) => {
    const btn = e.target.closest("[data-lang-opt]");
    if (!btn) return;
    globalThis.DuomuI18n?.setLang(btn.dataset.langOpt);
  });
  loginLang?.addEventListener("keydown", (e) => {
    if (!["ArrowLeft", "ArrowRight", "ArrowUp", "ArrowDown"].includes(e.key)) return;
    const btns = [...loginLang.querySelectorAll("[data-lang-opt]")];
    const idx = btns.indexOf(e.target.closest("[data-lang-opt]"));
    if (idx < 0 || !btns.length) return;
    e.preventDefault();
    const next = btns[(idx + (e.key === "ArrowRight" || e.key === "ArrowDown" ? 1 : -1) + btns.length) % btns.length];
    globalThis.DuomuI18n?.setLang(next.dataset.langOpt);
    next.focus({ preventScroll: true });
  });
  (0, shared.$)("#login-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    setLoginError(null);
    const v = (0, shared.$)("#login-token").value.trim();
    try {
      if (/^[A-Z2-7]{8}$/i.test(v)) await pair(v); else await login(v);
      (0, shared.boot)();
    } catch (err) {
      setLoginError(/^[A-Z2-7]{8}$/i.test(v) ? { kind: "pair", raw: err.message } : { kind: "token" });
    }
  });
  globalThis.DuomuI18n?.onChange?.(() => { renderLoginError(); renderBootScreen(); });
  (0, shared.$)("#logout").addEventListener("click", async () => {
    shared.dropParkedThreads?.(); // even if the hub cannot be reached to sign out
    const sw = (0, shared.beginHeaderStatusAuthSwitch)?.();
    try {
      if (typeof shared.clearDockBadge === "function") shared.clearDockBadge();
      await (0, shared.dropPush)();
      await fetch("/api/logout", { method: "POST" });
      changeAuthGen();
    } finally {
      (0, shared.endHeaderStatusAuthSwitch)?.(sw);
    }
    await (0, shared.clearLocalData)();
    (0, shared.notifyDraftChange)(null);
    location.reload();
  });

  // ───────────────────────────── live state
  const initialPaneState = { ok: false, agents: [], shells: [] };
  let state = initialPaneState;
  let localState = state;     // this hub's own; state adds the other hubs'
  function tagState(s, h, online, routerPane) {
    const k = h.key;
    const fix = (a) => ({ ...a, hub: k, pane_id: (0, shared.tagged)(a.pane_id, k), machine: (0, shared.tagged)(a.machine, k),
      workspace_id: a.workspace_id ? (0, shared.tagged)(a.workspace_id, k) : a.workspace_id,
      // Each hub has its own Duomu; only this hub's is "Duomu" here.
      ...((a.is_router ?? a.pane_id === routerPane) ? { name: "Duomu · " + h.name, topic: "Duomu · " + h.name } : {}) });
    const ms = s.machines && s.machines.length ? s.machines : [{ id: "", name: h.name, local: true, online: s.ok !== false }];
    return {
      agents: (s.agents || []).map(fix), shells: (s.shells || []).map(fix),
      machines: ms.map((m) => ({ ...m, hub: k, id: (0, shared.tagged)(m.id, k), local: false,
        name: m.local ? h.name : h.name + " · " + m.name,
        online: online && (m.local ? s.ok !== false : m.online) })),
    };
  }
  function normPaneState(s) {
    if (!s || typeof s !== "object") return initialPaneState;
    if (Array.isArray(s.agents) && Array.isArray(s.shells)) return s;
    return { ...s, agents: Array.isArray(s.agents) ? s.agents : [], shells: Array.isArray(s.shells) ? s.shells : [] };
  }
  function mergedState() {
    const base = normPaneState(localState);
    const parts = [...shared.remote.values()].map((r) => r.state).filter(Boolean).map(normPaneState);
    if (!parts.length) return base;
    return { ...base,
      agents: [...base.agents, ...parts.flatMap((p) => p.agents)],
      shells: [...base.shells, ...parts.flatMap((p) => p.shells)],
      machines: [...(base.machines && base.machines.length ? base.machines : [{ id: "", name: globalThis.DuomuI18n?.t("common.localMachine") ?? "本机", local: true, online: base.ok }]),
        ...parts.flatMap((p) => p.machines || [])] };
  }
  function setLocalState(next) {
    localState = normPaneState(next);
    state = mergedState();
    if (typeof shared.reconcileClearPendingLocal === "function") shared.reconcileClearPendingLocal(null, state.agents);
  }
  let remoteSideFrame = 0;
  function scheduleRemoteSide() {
    if (remoteSideFrame) return;
    const run = () => {
      remoteSideFrame = 0;
      (0, shared.drawBehindFile)(shared.renderSide);
    };
    if (typeof requestAnimationFrame === "function" && (typeof document === "undefined" || !document.hidden)) {
      remoteSideFrame = requestAnimationFrame(run);
    } else {
      remoteSideFrame = 1;
      if (typeof queueMicrotask === "function") queueMicrotask(run);
      else setTimeout(run, 0);
    }
  }
  function remoteChanged() {
    const m = mergedState();
    if (typeof shared.pruneSuperAsks === "function") (0, shared.pruneSuperAsks)(m.agents);
    notifyTransitions(m);
    state = m;
    scheduleRemoteSide();
    if (view === "pane") (0, shared.renderHead)();
    if (view === "wb" || shared.hostedPage) shared.workbench.refreshAgenda();
  }
  // The hub sends a stream's text whole once, then patches to it (sse_patch.go).
  // Rebuild the text and hand it on as a whole frame. A patch that does not fit
  // means this page missed something: ask for whole texts from then on.
  let patchesOff = false;
  const eventsPath = () => "/api/events?workers=summary" + (patchesOff ? "" : "&patch=1");
  function onPatchedEvent(es, event, handle, reopen) {
    let text = null, seq = 0;
    es.addEventListener(event, (e) => { text = e.data; seq = 0; handle(e); });
    es.addEventListener(event + "-patch", (e) => {
      let next = null;
      try { next = applyTextPatch(text, seq, JSON.parse(e.data)); }
      catch (err) { console.warn("reading a state patch:", event, err); }
      if (next === null) {
        console.warn("state patch does not fit, reopening the stream:", event);
        text = null;
        patchesOff = true;
        es.close();
        reopen();
        return;
      }
      text = next; seq++;
      handle({ data: text });
    });
  }
  function applyTextPatch(text, seq, patch) {
    if (text === null || patch.seq !== seq + 1 || patch.from !== text.length) return null;
    let next = "";
    for (const op of patch.ops) next += typeof op === "string" ? op : text.slice(op[0], op[1]);
    return next.length === patch.len && textSum(next) === patch.sum ? next : null;
  }
  // The hub's textSum: a missed whole text can be as long as the one before it.
  function textSum(text) {
    let h = 0x811c9dc5;
    for (let i = 0; i < text.length; i++) h = Math.imul(h ^ text.charCodeAt(i), 0x01000193);
    return h >>> 0;
  }
  function dropHub(r) {
    r.es?.close();
    clearTimeout(r.gone);
    clearTimeout(r.retry);
  }
  function connectHub(h) {
    let r = shared.remote.get(h.key);
    if (!r) { r = { state: tagState({}, h, false) }; shared.remote.set(h.key, r); }
    dropHub(r);
    const es = r.es = (0, shared.openES)(eventsPath(), h), signing = shared.signOutVersion;
    // Another sign-in may follow a hub with the same key.
    const current = () => signing === shared.signOutVersion && shared.remote.get(h.key) === r && r.es === es;
    const reopen = () => { if (current()) connectHub(h); };
    // Older hubs identify their Router by pane ID in the super snapshot.
    onPatchedEvent(es, "super", (e) => {
      if (!current()) return;
      const routerPane = JSON.parse(e.data).router?.pane_id;
      if (r.routerPane === routerPane) return;
      r.routerPane = routerPane;
      if (r.online && r.raw?.agents?.some((a) => a.is_router == null)) {
        r.state = tagState(r.raw, h, true, routerPane);
        remoteChanged();
      }
    }, reopen);
    onPatchedEvent(es, "state", (e) => {
      if (!current()) return;
      clearTimeout(r.gone);
      r.online = true; r.raw = JSON.parse(e.data);
      r.state = tagState(r.raw, h, true, r.routerPane);
      remoteChanged();
    }, reopen);
    es.onerror = () => {
      if (!current()) return;
      // A blip reconnects by itself; only a hub that stays away goes grey.
      clearTimeout(r.gone);
      r.gone = setTimeout(() => { if (!current()) return; r.online = false; r.state = tagState({ ...(r.raw || {}), agents: [], shells: [] }, h, false); remoteChanged(); }, 8000);
      if (es.readyState === EventSource.CLOSED) r.retry = setTimeout(reopen, 5000);
    };
  }
  async function loadHubs(opts = {}) {
    const reqOpts = opts && (opts.signal || typeof opts.bootGen === "number")
      ? { ...(opts.signal ? { signal: opts.signal } : {}), ...(typeof opts.bootGen === "number" ? { bootGen: opts.bootGen } : {}) }
      : undefined;
    let hubs;
    try { hubs = (await (0, shared.api)("/api/hubs", reqOpts)).hubs || []; } catch { return; }
    if (opts?.signal?.aborted) return;
    if (typeof opts?.bootGen === "number" && typeof shared.bootGeneration === "number" && opts.bootGen !== shared.bootGeneration) return;
    shared.hubs = hubs;
    shared.shareHubsReady = true;
    for (const [k, r] of shared.remote) if (!shared.hubs.some((h) => h.key === k)) { dropHub(r); shared.remote.delete(k); }
    for (const h of shared.hubs) if (!shared.remote.get(h.key)?.es || shared.remote.get(h.key).url !== h.url) { connectHub(h); shared.remote.get(h.key).url = h.url; }
    state = mergedState();
    (0, shared.renderSide)();
  }
  let superRead = duomuChatUnread.create();
  let lastChatPrincipal = "";
  function reconcileAuthPrincipal(principal) {
    const next = String(principal || "");
    if (!next) return false;
    const switched = Boolean(lastChatPrincipal && lastChatPrincipal !== next);
    lastChatPrincipal = next;
    if (!switched) return false;
    shared.chatHistoryRevisionChanged?.();
    sup = { router: { status: "asleep" }, entries: [], workers: [], queued: 0 };
    superRead = duomuChatUnread.create();
    if (Array.isArray(shared.pendingSays)) shared.pendingSays.length = 0;
    return true;
  }
  let readPlacement = 0, readOpenPending = false, readSending = false;
  let sup = { router: { status: "asleep" }, entries: [], workers: [], queued: 0 };
  // Messages waiting for Duomu itself (an older hub only counts them all).
  const routerQueued = (s = sup) => Math.max(0, Math.floor(Number(s?.queued_router ?? s?.queued) || 0));
  let freshnessSeq = 0, supFreshness = 0;
  function nextFreshness() { return ++freshnessSeq; }
  function markSupFresh() { supFreshness = nextFreshness(); return supFreshness; }
  let prevStatus = new Map();
  let view = null;     // "collie" | "auto" | "pane" | null
  let current = null;  // pane id when view === "pane"

  let lastTasksVersion;
  let lastBookmarksVersion;
  let lastTimersVersion;
  // Transient SSE disconnects (hub restart/upgrade, brief network blip) stay
  // silent until the grace window expires; only a sustained outage surfaces the
  // top error banner. Planned restarts announced by the hub ("restarting" SSE
  // event or UI-triggered hub update) use a wider window before alerting.
  const SSE_DISCONNECT_GRACE_MS = 15000;
  const SSE_RESTART_GRACE_MS = 45000;
  const SSE_RESTART_GRACE_MAX_MS = 120000;
  let sseDisconnectAt = 0;
  let sseDisconnectTimer = 0;
  let ssePlannedRestartUntil = 0;
  let ssePlannedRefreshTimer = 0;
  let sseShutdown = false;
  let sseTransportDown = false;
  let sseDisconnected = false;
  function notifySSEConnUI() {
    if (typeof shared.renderSide === "function") shared.renderSide();
    if (typeof shared.renderHaPopover === "function") shared.renderHaPopover();
  }
  function clearSSEPlannedRefreshTimer() {
    if (ssePlannedRefreshTimer) {
      clearTimeout(ssePlannedRefreshTimer);
      ssePlannedRefreshTimer = 0;
    }
  }
  function clearSSEDisconnectTimer() {
    if (sseDisconnectTimer) {
      clearTimeout(sseDisconnectTimer);
      sseDisconnectTimer = 0;
    }
  }
  function clearSSEDisconnectState() {
    clearSSEDisconnectTimer();
    clearSSEPlannedRefreshTimer();
    sseTransportDown = false;
    sseDisconnected = false;
    sseDisconnectAt = 0;
    ssePlannedRestartUntil = 0;
    sseShutdown = false;
  }
  function primarySSEConnState(now = Date.now()) {
    if (sseShutdown || sseDisconnected) return "offline";
    if (ssePlannedRestartUntil > now) return "restarting";
    if (sseTransportDown) return "reconnecting";
    return "online";
  }
  function isSSEDown() {
    return sseTransportDown || sseDisconnected;
  }
  function notePlannedHubRestart(graceMs = SSE_RESTART_GRACE_MS, now = Date.now()) {
    if (sseDisconnected) return;
    // Within the same disconnect/restart episode, never refresh or extend an
    // already-anchored planned restart deadline when repeated "restarting"
    // frames arrive. Only accept a new window after a prior unused window
    // expired while the stream stayed healthy.
    if (ssePlannedRestartUntil > 0 && (sseTransportDown || sseDisconnectAt > 0 || now < ssePlannedRestartUntil)) {
      return;
    }
    const raw = Number(graceMs);
    if (Number.isFinite(raw) && raw <= 0) return;
    const dur = Number.isFinite(raw) && raw > 0
      ? Math.min(SSE_RESTART_GRACE_MAX_MS, raw)
      : SSE_RESTART_GRACE_MS;
    // The server sends *remaining* grace_ms from the moment this frame is
    // issued, so anchor at `now + dur` (clamped to the episode cap relative to
    // sseDisconnectAt so a delayed non-decaying server cannot stretch past the
    // full planned window).
    const cap = sseDisconnectAt > 0
      ? sseDisconnectAt + Math.max(SSE_RESTART_GRACE_MS, dur)
      : now + dur;
    sseShutdown = false;
    ssePlannedRestartUntil = Math.min(now + dur, cap);
    clearSSEPlannedRefreshTimer();
    const waitUi = ssePlannedRestartUntil - now;
    if (waitUi > 0) {
      ssePlannedRefreshTimer = setTimeout(() => {
        ssePlannedRefreshTimer = 0;
        notifySSEConnUI();
      }, waitUi);
      ssePlannedRefreshTimer?.unref?.();
    }
    if (sseTransportDown && !sseDisconnected && sseDisconnectAt > 0) {
      scheduleSSEDisconnectAlert(now);
    }
    notifySSEConnUI();
  }
  function clearPlannedHubRestart() {
    if (!ssePlannedRestartUntil && !ssePlannedRefreshTimer) return;
    ssePlannedRestartUntil = 0;
    clearSSEPlannedRefreshTimer();
    notifySSEConnUI();
  }
  function scheduleSSEDisconnectAlert(now = Date.now()) {
    if (!sseDisconnectAt) sseDisconnectAt = now;
    if (sseDisconnected) return;
    const baseDeadline = sseDisconnectAt + SSE_DISCONNECT_GRACE_MS;
    const deadline = ssePlannedRestartUntil > baseDeadline ? ssePlannedRestartUntil : baseDeadline;
    const wait = deadline - now;
    clearSSEDisconnectTimer();
    if (wait <= 0) {
      sseDisconnected = true;
      if (typeof shared.setHaOutageActive === "function") shared.setHaOutageActive(true);
      if (typeof shared.renderResourceAlerts === "function") (0, shared.renderResourceAlerts)();
      notifySSEConnUI();
      return;
    }
    sseDisconnectTimer = setTimeout(() => {
      sseDisconnectTimer = 0;
      if (!sseTransportDown || sseDisconnected) return;
      sseDisconnected = true;
      if (typeof shared.setHaOutageActive === "function") shared.setHaOutageActive(true);
      if (typeof shared.renderResourceAlerts === "function") (0, shared.renderResourceAlerts)();
      notifySSEConnUI();
    }, wait);
    sseDisconnectTimer?.unref?.();
  }
  function markSSEConnected() {
    if (typeof shared.setHaOutageActive === "function") shared.setHaOutageActive(false);
    if (!sseTransportDown && !sseDisconnected && !sseDisconnectAt && !sseShutdown) return false;
    clearSSEDisconnectState();
    notifySSEConnUI();
    return true;
  }
  function markSSETransportError(now = Date.now()) {
    sseTransportDown = true;
    scheduleSSEDisconnectAlert(now);
    notifySSEConnUI();
  }
  // SSE liveness: an OPEN EventSource that has not delivered anything for a
  // while is a zombie socket. Page resumes reuse a healthy stream instead of
  // tearing it down, and only reconnect when the socket is actually stale.
  const SSE_ZOMBIE_MS = 35000;
  const SSE_CONNECT_GRACE_MS = 10000;
  const SSE_FOCUS_THROTTLE_MS = 3000;
  let lastFocusProbeAt = 0;
  function isMainSSEHealthy(now = Date.now()) {
    if (!liveEv) return false;
    // A freshly opened stream that is still handshaking is in progress, not
    // dead: do not let a focus probe tear it down and start another.
    if (liveEv.readyState === EventSource.CONNECTING) {
      return now - (liveEv._bornAt || 0) < SSE_CONNECT_GRACE_MS;
    }
    if (liveEv.readyState !== EventSource.OPEN) return false;
    const at = liveEv._activityAt || 0;
    if (at > 0 && now - at > SSE_ZOMBIE_MS) return false;
    return true;
  }
  function connect() {
    // Never stack streams: replacing a live one without closing it leaks a
    // long-lived /api/events connection and burns the per-origin HTTP/1.1
    // connection budget.
    liveEv?.close();
    signedOut = false;
    const ev = new EventSource(eventsPath());
    ev._bornAt = Date.now();
    let machineVersions;
    let lastSupSideSig = null, lastStateChatSig = null;
    let bgSideQueued = false, bgChatQueued = false, bgChatOpts = undefined, bgFrame = 0;
    let bgWantFollow = false, bgFollowPrev = null;
    const mergeChatOpts = (prev, next) => {
      if (!prev) return next;
      if (!next) return prev;
      return { ...prev, ...next, preserve: !!(prev.preserve || next.preserve) };
    };
    const supSideSig = (s) => {
      if (!s) return "";
      const r = s.router || {};
      const f = s.follow || {};
      return JSON.stringify([
        r.status, r.replied, !!r.human_turn, r.quiet_background, r.fallback?.phase || "", !!s.quiet_chat,
        s.worker_title || "", routerQueued(s), !!s.hasPending, f.next || "", f.next_text || "",
        (s.pending || []).map((p) => p && [p.id, !!p.deferred]),
        (s.other_pending || []).map((p) => p && p.id),
        (s.workers || []).map((w) => w && [
          w.name, w.status, !!w.ended, w.ended_at || "", w.created_at || "", w.pane_id || "", w.session || "",
          w.conv || "", w.conv_name || "", w.title || "", w.kind || "", w.machine || "",
          w.recovery || "", w.failed_trigger || "", !!w.died_mid_turn, w.last_error || "", w.last_turn_outcome || "", !!w.quiet_ask, !!w.ask_muted, w.thread || "", w.cwd || "", w.work_dir || "",
          w.project_path || "", !!w.pinned, !!w.archived, w.git || null,
        ]),
        (s.leaders || []).map((l) => l && [
          l.id, l.pane, l.parent, l.title, l.machine_name, l.alias, l.primitive,
          l.created_at, l.started_at, l.status || "", l.ended_at || "",
        ]),
        s.ext_links || null,
      ]);
    };
    const stateChatSig = (st, s) => {
      if (!st) return "";
      const ws = s?.workers || [];
      const workerNames = new Set();
      const workerPanes = new Set();
      const workerSessions = new Set();
      for (const w of ws) {
        if (w?.name) workerNames.add(w.name);
        if (w?.pane_id) workerPanes.add(w.pane_id);
        if (w?.session) workerSessions.add(w.session);
      }
      const relevantAgents = [];
      const paneIds = [];
      for (const a of st.agents || []) {
        if (!a) continue;
        paneIds.push(a.pane_id || "");
        if (a.status === "blocked" || a.is_router || workerPanes.has(a.pane_id) || workerNames.has(a.name) || (a.session && workerSessions.has(a.session))) {
          relevantAgents.push([
            a.pane_id, a.name, a.topic, a.status, a.kind, a.cwd, a.work_dir || "", a.machine,
            a.session || "", a.hub || "", !!a.is_agent,
            !!a.quiet_ask, !!a.ask_muted, a.ask_sig || "", !!a.is_router, a.git || null,
          ]);
        }
      }
      return JSON.stringify([
        !!st.ok,
        (st.machines || []).map((m) => [m.id, m.name, !!m.online, !!m.local, m.os || "", m.arch || ""]),
        paneIds,
        relevantAgents,
      ]);
    };
    const scheduleBgFlush = () => {
      if (bgFrame) return;
      const run = () => {
        bgFrame = 0;
        if (!current()) {
          bgSideQueued = false; bgChatQueued = false; bgChatOpts = undefined;
          bgWantFollow = false; bgFollowPrev = null;
          return;
        }
        const doSide = bgSideQueued;
        const doChat = bgChatQueued;
        let opts = bgChatOpts;
        const wantFollow = bgWantFollow;
        const followPrev = bgFollowPrev;
        bgSideQueued = false;
        bgChatQueued = false;
        bgChatOpts = undefined;
        bgWantFollow = false;
        bgFollowPrev = null;
        // Re-check live scroll intent before committing a deferred auto-follow
        // so scrolling up between SSE arrival and rAF never gets pulled back.
        const liveFollow = doChat && wantFollow && view === "collie" &&
          !document.hidden && !readOpenPending && !shared.jumpPinned && !shared.readingHistory &&
          (0, shared.superAtBottom)();
        if (doSide) (0, shared.drawBehindFile)(shared.renderSide);
        if (doChat && view === "collie") {
          if (wantFollow) {
            const hasLatest = sup.entries.some((entry) => entry.id === superRead.read?.latest);
            if (liveFollow && hasLatest && superRead.follow(followPrev, true)) {
              superRead.seeLatest();
              opts = { scrollBottom: true, background: true };
            } else if (liveFollow && hasLatest && !superRead.unread) {
              // Another device already marked the new tail read in the same
              // frame: no unread cursor advance is needed, keep live bottom follow.
              opts = { scrollBottom: true, background: true };
            } else {
              opts = { ...(opts || {}), scrollBottom: false, preserve: true };
            }
            (0, shared.saveSuperRead)();
          }
          (0, shared.renderBackgroundChat)(opts);
        } else if (doChat) shared.tabShell?.parkedStale("chat"); // left before this frame
      };
      if (typeof requestAnimationFrame === "function" && (typeof document === "undefined" || !document.hidden)) {
        bgFrame = requestAnimationFrame(run);
      } else {
        bgFrame = 1;
        if (typeof queueMicrotask === "function") queueMicrotask(run);
        else setTimeout(run, 0);
      }
    };
    const queueBgSide = () => { bgSideQueued = true; scheduleBgFlush(); };
    const queueBgChat = (opts) => { bgChatQueued = true; bgChatOpts = mergeChatOpts(bgChatOpts, opts); scheduleBgFlush(); };
    ev._opened = !!liveEv?._opened;
    const current = () => liveEv === ev;
    ev.addEventListener("session-lifecycle", (e) => {
      if (!current()) return;
      ev._activityAt = Date.now();
      if (typeof markSSEConnected === "function" && markSSEConnected()) {
        (0, shared.$)("#conn").className = "conn on";
        if (typeof shared.renderResourceAlerts === "function") (0, shared.renderResourceAlerts)();
      }
      shared.lifecycleChanged(e);
    });
    // The hub sends a named ping every 10s even when nothing changed, so an
    // idle but healthy stream never looks zombie to the resume probes.
    ev.addEventListener("ping", () => {
      if (!current()) return;
      ev._activityAt = Date.now();
      if (typeof markSSEConnected === "function" && markSSEConnected()) {
        (0, shared.$)("#conn").className = "conn on";
        if (typeof shared.renderResourceAlerts === "function") (0, shared.renderResourceAlerts)();
      }
    });
    ev.addEventListener("restarting", (e) => {
      if (!current()) return;
      let graceMs = typeof SSE_RESTART_GRACE_MS === "number" ? SSE_RESTART_GRACE_MS : 45000;
      let reason = "";
      try {
        const info = JSON.parse(e.data || "{}");
        if (info && typeof info.grace_ms === "number") graceMs = info.grace_ms;
        if (info && typeof info.reason === "string") reason = info.reason.trim().toLowerCase();
      } catch {}
      if (reason === "shutdown") {
        sseShutdown = true;
        ssePlannedRestartUntil = 0;
        clearSSEPlannedRefreshTimer();
        notifySSEConnUI();
        return;
      }
      if (reason === "" || reason === "upgrade" || reason === "restart") {
        if (typeof notePlannedHubRestart === "function") notePlannedHubRestart(graceMs);
      }
    });
    const splitTasksVersion = (raw) => {
      let v = String(raw ?? "");
      try { const p = JSON.parse(v); if (typeof p === "string") v = p; } catch {}
      const sep = v.indexOf("|");
      return sep < 0 ? { tasks: v, goals: null } : { tasks: v.slice(0, sep), goals: v.slice(sep + 1) };
    };
    ev.addEventListener("tasks-version", (e) => {
      if (!current()) return;
      ev._activityAt = Date.now();
      if (typeof markSSEConnected === "function" && markSSEConnected()) {
        (0, shared.$)("#conn").className = "conn on";
        if (typeof shared.renderResourceAlerts === "function") (0, shared.renderResourceAlerts)();
      }
      const next = splitTasksVersion(e.data);
      if (lastTasksVersion === undefined) {
        if (next.goals !== null) shared.goalsVersionChanged?.(next.goals);
      } else if (e.data !== lastTasksVersion) {
        const prev = splitTasksVersion(lastTasksVersion);
        if (prev.tasks !== next.tasks) shared.tasksVersionChanged?.();
        if (next.goals !== null && prev.goals !== next.goals) shared.goalsVersionChanged?.(next.goals);
      }
      lastTasksVersion = e.data;
    });
    ev.addEventListener("activity-logs", (e) => {
      if (!current()) return;
      ev._activityAt = Date.now();
      if (typeof markSSEConnected === "function" && markSSEConnected()) {
        (0, shared.$)("#conn").className = "conn on";
        if (typeof shared.renderResourceAlerts === "function") (0, shared.renderResourceAlerts)();
      }
      shared.activityLogsVersionChanged?.();
    });
    ev.addEventListener("bookmarks-version", (e) => {
      if (!current()) return;
      ev._activityAt = Date.now();
      if (typeof markSSEConnected === "function" && markSSEConnected()) {
        (0, shared.$)("#conn").className = "conn on";
        if (typeof shared.renderResourceAlerts === "function") (0, shared.renderResourceAlerts)();
      }
      if (lastBookmarksVersion !== undefined && e.data !== lastBookmarksVersion && typeof shared.bookmarksVersionChanged === "function") shared.bookmarksVersionChanged();
      lastBookmarksVersion = e.data;
    });
    ev.addEventListener("timers-version", (e) => {
      if (!current()) return;
      ev._activityAt = Date.now();
      if (typeof markSSEConnected === "function" && markSSEConnected()) {
        (0, shared.$)("#conn").className = "conn on";
        if (typeof shared.renderResourceAlerts === "function") (0, shared.renderResourceAlerts)();
      }
      if (lastTimersVersion !== undefined && e.data !== lastTimersVersion) shared.timersVersionChanged?.();
      lastTimersVersion = e.data;
    });
    ev.addEventListener("inbox-version", (e) => {
      if (!current()) return;
      ev._activityAt = Date.now();
      if (typeof markSSEConnected === "function" && markSSEConnected()) {
        (0, shared.$)("#conn").className = "conn on";
        if (typeof shared.renderResourceAlerts === "function") (0, shared.renderResourceAlerts)();
      }
      shared.inboxVersionChanged?.();
    });
    const reopen = () => { if (current()) connect(); };
    onPatchedEvent(ev, "super", (e) => {
      if (!current()) return;
      ev._activityAt = Date.now();
      if (typeof markSSEConnected === "function" && markSSEConnected()) (0, shared.$)("#conn").className = "conn on";
      const previous = superRead.read;
      const prevUnread = superRead.unread;
      const prevAboveBottom = typeof shared.viewerAboveBottom === "function" ? shared.viewerAboveBottom() : false;
      const previousRevision = Number(sup.chat_revision) || 0;
      const follow = view === "collie" && !shared.jumpPinned && (0, shared.superAtBottom)();
      const prevSup = sup;
      sup = (0, shared.normSup)(JSON.parse(e.data), { reconcileHistory: false });
      if (typeof sup.prompt_buttons === "boolean") typeof shared.setPromptButtonsEnabled === "function" && shared.setPromptButtonsEnabled(undefined);
      else typeof shared.syncPromptButtons === "function" && shared.syncPromptButtons();
      typeof shared.promptButtonsRevSeen === "function" && shared.promptButtonsRevSeen(sup.prompt_buttons_rev);
      shared.syncLeaderPins?.(sup);
      const nextRevision = Number(sup.chat_revision) || 0;
      if (nextRevision > previousRevision) {
        shared.chatHistoryRevisionChanged?.();
        shared.chatTopicRevisionChanged?.();
      }
      superRead.receive(sup.read);
      shared.seeRecord?.();
      const historyChanged = typeof shared.syncHistoryWithLive === "function"
        && !!(0, shared.syncHistoryWithLive)(prevSup, { live: true, prevUnread, prevAboveBottom });
      (0, shared.renderResourceAlerts)();
      if (view !== "collie") shared.renderRouterFailover?.();
      if (typeof markSupFresh === "function") markSupFresh();
      (0, shared.applyWorkbench)();
      if (typeof shared.applyKB === "function") (0, shared.applyKB)();
      (0, shared.notifyPending)();
      const nextSupSideSig = supSideSig(sup);
      if (nextSupSideSig !== lastSupSideSig) {
        lastSupSideSig = nextSupSideSig;
        queueBgSide();
      }
      if (view === "pane") (0, shared.renderHead)();
      if (view !== "collie") shared.renderTaskPanel();
      shared.tabShell?.parkedStale("chat", "today");
      shared.syncWaitingDraft?.();
      if (view === "collie") {
        const followBase = bgWantFollow && bgFollowPrev ? bgFollowPrev : previous;
        const keepFollowing = !document.hidden && !readOpenPending && !shared.readingHistory && superRead.follow(followBase, follow) &&
          sup.entries.some((entry) => entry.id === superRead.read?.latest);
        const readChanged = previous?.latest === superRead.read?.latest && previous?.id !== superRead.read?.id;
        if (readOpenPending) {
          bgChatQueued = false;
          bgChatOpts = undefined;
          bgWantFollow = false;
          bgFollowPrev = null;
          (0, shared.openSuperRead)();
          (0, shared.saveSuperRead)();
        } else if (keepFollowing) {
          if (!bgWantFollow) bgFollowPrev = previous;
          bgWantFollow = true;
          queueBgChat({ background: true });
        } else {
          const canceledFollow = bgWantFollow && !follow;
          if (!follow || shared.readingHistory) {
            bgWantFollow = false;
            bgFollowPrev = null;
          }
          queueBgChat({ preserve: historyChanged || shared.readingHistory || canceledFollow || (readChanged && !follow) });
          (0, shared.saveSuperRead)();
        }
      }
    }, reopen);
    onPatchedEvent(ev, "state", (e) => {
      if (!current()) return;
      ev._activityAt = Date.now();
      if (typeof markSSEConnected === "function" && markSSEConnected()) {
        (0, shared.$)("#conn").className = "conn on";
        if (typeof shared.renderResourceAlerts === "function") (0, shared.renderResourceAlerts)();
      }
      localState = normPaneState(JSON.parse(e.data));
      const versions = JSON.stringify((localState.machines || []).map((m) => [m.id, m.online, m.version]).sort());
      if (versions !== machineVersions) {
        machineVersions = versions;
        (0, shared.checkUpdates)(true);
        if (typeof shared.haMachinesChanged === "function") shared.haMachinesChanged();
      }
      shared.localShareStateReady = true;
      const next = mergedState();
      if (typeof shared.pruneSuperAsks === "function") (0, shared.pruneSuperAsks)(next.agents);
      notifyTransitions(next);
      state = next;
      shared.forgetClosedThreads?.(next);
      if (typeof shared.syncDockBadge === "function") shared.syncDockBadge();
      queueBgSide();
      shared.tabShell?.parkedStale("today");
      if (view === "pane") (0, shared.renderHead)();
      if (view === "collie" || shared.tabShell?.isParked("chat")) {
        const nextStateChatSig = stateChatSig(next, sup);
        if (nextStateChatSig !== lastStateChatSig) {
          lastStateChatSig = nextStateChatSig;
          if (view === "collie") queueBgChat();
          else shared.tabShell.parkedStale("chat");
        }
      }
      if (view === "wb" || shared.hostedPage) shared.workbench.refreshAgenda();
    }, reopen);
    ev.onopen = () => {
      if (!current()) return;
      ev._activityAt = Date.now();
      machineVersions = undefined;
      // Reconnecting the stream is a background event: it must never cancel a
      // deterministic scroll navigation in progress. Do NOT clear disconnect
      // or planned-restart grace on bare HTTP 200 headers alone; wait until a
      // real live stream frame (super/state/ping/etc.) proves the hub is back.
      // Another hub may have taken over meanwhile: rows drawn before go.
      if (ev._opened) shared.dropParkedThreads?.();
      ev._opened = true;
      if (!(typeof isSSEDown === "function" && isSSEDown())) {
        (0, shared.$)("#conn").className = "conn on";
        if (typeof shared.renderResourceAlerts === "function") (0, shared.renderResourceAlerts)();
      }
      // A failed startup settings read may have coincided with the restart;
      // retry once the event stream is back. The loader coalesces requests and
      // becomes a no-op after a successful read.
      if (shared.taskAuthenticated) {
        shared.refreshMobileQuickview?.();
        if (typeof shared.syncMobile5Tab === "function") shared.syncMobile5Tab();
      }
    };
    ev.onerror = async () => {
      if (!current()) return;
      shared.dropParkedThreads?.();
      shared.localShareStateReady = false;
      shared.missingSince.clear();
      shared.nextDraftPrune = Infinity;
      if (typeof markSSETransportError === "function") markSSETransportError();
      (0, shared.$)("#conn").className = "conn off";
      sup = (0, shared.normSup)(sup, { live: false });
      if (typeof shared.renderResourceAlerts === "function") (0, shared.renderResourceAlerts)();
      try { await (0, shared.api)("/api/session"); } catch {}
      // A restart can answer with an error status, which closes the stream
      // for good; open a new one or the page silently goes stale.
      if (ev.readyState === EventSource.CLOSED) setTimeout(() => { if (current()) connect(); }, 2000);
    };
    liveEv = ev;
  }
  let liveEv = null;
  let signedOut = false; // the sign-in form is up: no stream until boot connects
  // Reconnect on resume only when the shared stream is actually dead or
  // zombie-quiet; a healthy OPEN stream survives tab switches untouched.
  document.addEventListener("visibilitychange", () => {
    if (document.hidden) return;
    if (typeof shared.resumeBoot === "function" && shared.resumeBoot()) return;
    if (!signedOut && !isMainSSEHealthy()) connect();
  });
  globalThis.addEventListener?.("focus", () => {
    if (typeof shared.resumeBoot === "function" && shared.resumeBoot()) return;
    const now = Date.now();
    if (now - lastFocusProbeAt < SSE_FOCUS_THROTTLE_MS) return;
    lastFocusProbeAt = now;
    if (!signedOut && !isMainSSEHealthy(now)) connect();
  });
  globalThis.addEventListener?.("online", () => {
    if (typeof shared.resumeBoot === "function" && shared.resumeBoot()) return;
    if (!signedOut) connect();
  });
  globalThis.addEventListener?.("pageshow", (e) => { if (e.persisted && !signedOut && !(typeof shared.resumeBoot === "function" && shared.resumeBoot())) connect(); });

  // A finished agent you have open here has been seen: the hub then shows
  // it as idle everywhere (herdr itself only counts its own terminal).
  const seenAt = new Map();
  function markSeen(v) {
    if (v.status !== "done" || document.hidden || Date.now() - (seenAt.get(v.pane_id) || 0) < 3000) return;
    seenAt.set(v.pane_id, Date.now());
    (0, shared.api)("/api/seen", { body: { pane: v.pane_id } }).catch(() => { seenAt.delete(v.pane_id); });
  }
  document.addEventListener("visibilitychange", () => { if (view === "pane" && (0, shared.find)(current)) markSeen((0, shared.find)(current)); });

  function notifyTransitions(next) {
    for (const a of next.agents) {
      const before = prevStatus.get(a.pane_id);
      const status = a.quiet_ask ? "working" : (a.status === "blocked" && (a.ask_muted || shared.mutedAsksLocal?.has(a.pane_id))) ? "muted-wait" : a.status;
      if (before && before !== status) {
        if (status === "blocked") ping(globalThis.DuomuI18n?.t("notify.needsConfirm", { name: (0, shared.title)(a) }) ?? `${(0, shared.title)(a)} 需要你确认`, a, "attn");
        else if ((before === "working" || before === "compacting") && (a.status === "done" || a.status === "idle") && !(0, shared.isWorker)(a.name) && !(0, shared.isLocalRouter)(a)) {
          ping(globalThis.DuomuI18n?.t("notify.finished", { name: (0, shared.title)(a) }) ?? `${(0, shared.title)(a)} 完成了`, a);
        }
      }
    }
    prevStatus = new Map(next.agents.map((a) => [a.pane_id, a.quiet_ask ? "working" : a.status]));
  }

  function ping(msg, a, kind) {
    if (a.pane_id !== current || document.hidden) {
      (0, shared.toast)(msg, kind);
      if (document.hidden && (0, shared.canNotify)()) {
        if (a.status === "blocked") { if (!(0, shared.pushedHere)(a.pane_id)) (0, shared.notifyAsk)(a); }
        else (0, shared.systemNotify)({ body: msg, tag: a.pane_id, hash: "#/p/" + encodeURIComponent(a.pane_id) });
      }
    }
  }

});
