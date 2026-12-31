duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get canNotify() { return canNotify; },
    get systemNotify() { return systemNotify; },
    get notifyAsk() { return notifyAsk; },
    get notifyPending() { return notifyPending; },
    get pushSub() { return pushSub; }, set pushSub(value) { pushSub = value; },
    get pushWhy() { return pushWhy; }, set pushWhy(value) { pushWhy = value; },
    get pushLast() { return pushLast; }, set pushLast(value) { pushLast = value; },
    get pushedHere() { return pushedHere; },
    get syncPush() { return syncPush; },
    get pushLastLine() { return pushLastLine; },
    get dropPush() { return dropPush; },
    get pinnedLocal() { return pinnedLocal; },
    get AT_BOTTOM_PX() { return AT_BOTTOM_PX; },
    get INBOX_SCROLLBAR_MS() { return INBOX_SCROLLBAR_MS; },
    get wbOn() { return wbOn; },
    get applyWorkbench() { return applyWorkbench; },
    get normSup() { return normSup; },
    get hydrateWorker() { return hydrateWorker; },
    get isWorker() { return isWorker; },
    get workerAtPane() { return workerAtPane; },
    get byTopic() { return byTopic; },
    get workerOwnsPane() { return workerOwnsPane; },
    get liveWorkerPane() { return liveWorkerPane; },
    get workerLabel() { return workerLabel; },
    get routerPane() { return routerPane; },
    get paneOf() { return paneOf; },
    get recoveryStatus() { return recoveryStatus; },
    get workerStatus() { return workerStatus; },
    get workingStatus() { return workingStatus; },
    get workerBusy() { return workerBusy; },
    get crewStripHTML() { return crewStripHTML; },
    get toggleCrewExternal() { return toggleCrewExternal; },
    get activeWorkerSummary() { return activeWorkerSummary; },
    get find() { return find; },
    get autoName() { return autoName; },
    get base() { return base; },
    get termName() { return termName; },
    get title() { return title; },
  };

  // ───────────────────────────── system notifications
  // One that needs you says whose decision it is and what it needs, links to
  // the decision itself (#/d/…, see openDecision) and, when all its choices
  // fit, offers them as buttons that sw.js answers without opening the page.
  // What the agent's screen says stays on the page. It goes through the
  // service worker when there is one, so a click still lands after the page
  // has gone (an installed app opens cold).
  const canNotify = () => shared.prefs.notify() && "Notification" in window && Notification.permission === "granted";
  const NOTE_CHOICE = 24; // a choice's length in a notification's text and buttons
  const clipNote = (s) => (s.length > NOTE_CHOICE ? s.slice(0, NOTE_CHOICE - 1) + "…" : s);
  // Whose decision it is and what it needs (notice.line on the hub).
  const needLine = (who, choices, check) => choices.length
    ? (globalThis.DuomuI18n?.t("notify.needChoice", { who, choices: choices.map(clipNote).join(" / ") }) ?? `${who} 需要你选：${choices.map(clipNote).join(" / ")}`)
    : check ? (globalThis.DuomuI18n?.t("notify.needCheck", { who }) ?? `${who} 需要你看一下`)
      : (globalThis.DuomuI18n?.t("notify.needApprove", { who }) ?? `${who} 需要你确认`);
  async function systemNotify({ body, tag, hash, choices = [], answer = null }) {
    const reg = "serviceWorker" in navigator && isSecureContext ? await navigator.serviceWorker.getRegistration().catch(() => null) : null;
    const max = reg && answer ? Notification.maxActions || 0 : 0;
    const fit = choices.length && choices.length <= max;
    const opts = { body, icon: "/icon-512.png", tag, data: { url: location.origin + "/" + hash, answer: fit ? answer : null, choices: fit ? choices : [] } };
    if (reg) {
      try {
        await reg.showNotification("Duomu", { ...opts, actions: fit ? choices.map((c, i) => ({ action: String(i), title: clipNote(c) })) : [] });
        return;
      } catch (err) { console.warn("notification:", err); }
    }
    const n = new Notification("Duomu", opts);
    n.onclick = () => { focus(); location.hash = hash; n.close(); };
  }
  async function notifyAsk(a) {
    let r = null;
    try { r = await (0, shared.api)((0, shared.paneURL)(a.pane_id, "ask")); } catch (err) { console.warn("reading the dialog:", err); }
    const choices = r?.asking ? (r.approval.choices || []).map((c) => (0, shared.normMsg)(c.label)) : [];
    const body = needLine(title(a), choices, false);
    // A button answers through this page's own hub; another hub's session just opens.
    const answer = r?.asking && !(0, shared.hubOf)(a.pane_id) ? { pane: a.pane_id, sig: r.sig } : null;
    systemNotify({ body, tag: a.pane_id, hash: "#/d/pane/" + encodeURIComponent(a.pane_id), choices, answer });
  }
  // Duomu's questions (--opt, --check) notify once each: the ones already
  // waiting when the page opened, or notified by another page here, don't.
  const NOTIFIED_KEEP = 200;
  let notified = null;
  function notifyPending() {
    const list = shared.sup.hasPending ? shared.sup.pending : null;
    if (!list) return;
    const fresh = !notified;
    notified ||= new Set(shared.store.get("notified", []));
    let changed = false;
    for (const p of list) {
      if (notified.has(p.id)) continue;
      notified.add(p.id); changed = true;
      if (fresh || !document.hidden || !canNotify() || pushSub) continue;
      const opts = p.options || [];
      const taskRaw = String(p.task || "").trim();
      const taskShown = globalThis.duomuActor ? globalThis.duomuActor.display(taskRaw, "Duomu") : (!taskRaw || /^(?:collie|router|duomu)$/i.test(taskRaw) ? "Duomu" : taskRaw);
      const body = needLine(taskShown, opts, true) + (p.summary ? "\n" + (shared.noticeText?.(p.summary) ?? p.summary) : "");
      systemNotify({ body, tag: "d:" + p.id, hash: "#/d/" + encodeURIComponent(p.id), choices: opts.length ? opts : [globalThis.DuomuI18n?.t("notify.seen") ?? "已看"], answer: { id: p.id } });
    }
    if (changed) shared.store.set("notified", [...notified].slice(-NOTIFIED_KEEP));
  }
  // ───────────────────────────── push
  // With a push subscription the hub sends this browser the decisions that
  // need you (push.go), and sw.js shows them with every page closed or the
  // phone locked; the page then leaves those to it, except for the sessions
  // of another hub, which pushes to its own pages.
  let pushSub = null; // this browser's subscription, once the hub has it
  let pushWhy = "";   // why there is none
  let pushLast = null; // how the hub's latest push to it went: { at, status, error }
  const pushedHere = (pane) => !!pushSub && !(0, shared.hubOf)(pane);
  const pushable = () => "serviceWorker" in navigator && "PushManager" in window && isSecureContext;
  const b64url = (buf) => btoa(String.fromCharCode(...new Uint8Array(buf))).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
  const unb64url = (s) => Uint8Array.from(atob(s.replace(/-/g, "+").replace(/_/g, "/")), (c) => c.charCodeAt(0));
  const SW_WAIT = 10e3;
  async function swReady() {
    if (!pushable()) return null;
    return Promise.race([navigator.serviceWorker.ready, new Promise((ok) => setTimeout(() => ok(null), SW_WAIT))]);
  }
  // Subscribes (or renews: the hub's key changed, the browser dropped it)
  // whenever notifications are on, and tells the hub.
  async function syncPush() {
    pushSub = null; pushWhy = "";
    if (!canNotify()) return;
    const updatePrefs = () => {
      if (shared.view === "settings" && shared.current === "general") (0, shared.renderPrefs)();
    };
    updatePrefs();
    try {
      if (!pushable()) { pushWhy = globalThis.DuomuI18n?.t("push.unsupported") ?? "这个浏览器不支持推送"; return; }
      const reg = await swReady();
      if (!reg) { pushWhy = globalThis.DuomuI18n?.t("push.noSW") ?? "后台脚本没有启动，刷新页面再试"; return; }
      let sub = await reg.pushManager.getSubscription();
      const { key, subscribed, lang: told, last } = await (0, shared.api)("/api/push?" + new URLSearchParams({ endpoint: sub?.endpoint || "" }));
      pushLast = last || null;
      if (sub && sub.options.applicationServerKey && b64url(sub.options.applicationServerKey) !== key) {
        await (0, shared.api)("/api/push/unsubscribe", { body: { endpoint: sub.endpoint } }).catch(() => {});
        await sub.unsubscribe();
        sub = null;
      }
      const lang = globalThis.DuomuI18n?.getLang?.() || "zh";
      if (!sub || !subscribed || told !== lang) {
        sub ||= await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: unb64url(key) });
        await (0, shared.api)("/api/push/subscribe", { body: { ...sub.toJSON(), lang } });
      }
      pushSub = sub;
    } catch (err) {
      pushWhy = err.message || String(err);
      console.warn("push subscription:", err);
    } finally { updatePrefs(); }
  }
  globalThis.DuomuI18n?.onChange?.(() => { if (pushSub) void syncPush(); }); // pushes follow the page's language
  // Whether the push service took the latest push: past it, a notification
  // that never shows is the device's doing (no route to FCM, battery rules).
  function pushLastLine() {
    if (!pushLast) return "";
    const at = new Date(pushLast.at).toTimeString().slice(0, 5);
    return pushLast.error
      ? (globalThis.DuomuI18n?.t("push.lastFail", { at, err: pushLast.error }) ?? `。上次推送 ${at} 失败：${pushLast.error}`)
      : (globalThis.DuomuI18n?.t("push.lastOk", { at, status: pushLast.status }) ?? `。上次推送 ${at}：推送服务已收下（${pushLast.status}）`);
  }
  // Notifications turned off here, or signing out: the hub stops pushing.
  async function dropPush() {
    pushSub = null; pushWhy = "";
    const reg = pushable() ? await navigator.serviceWorker.getRegistration().catch(() => null) : null;
    const sub = await reg?.pushManager.getSubscription().catch(() => null);
    if (!sub) return;
    try { await (0, shared.api)("/api/push/unsubscribe", { body: { endpoint: sub.endpoint } }); }
    catch (err) { console.warn("forgetting the push subscription:", err); }
    await sub.unsubscribe().catch((err) => console.warn("unsubscribing:", err));
  }

  // A click on a notification while a page is open comes here (sw.js).
  navigator.serviceWorker?.addEventListener("message", (e) => {
    if (e.data?.type !== "open") return;
    const h = duomuMainRoute.canonical(new URL(e.data.url, location.origin).hash);
    if (h.startsWith("#/d/") && h !== location.hash) void (0, shared.followDecision)(h.slice(4));
    else if (h && h !== location.hash) location.hash = h;
    else if (h) (0, shared.route)();
  });

  // Tell the hub a page of Duomu is in front of you, and how long since you
  // last used it: it holds back notifications while you are here, and sends
  // them as soon as the page goes to the background or is left idle.
  const pageId = Math.random().toString(36).slice(2);
  const SEEN_EVERY_MS = 30e3;
  let usedAt = Date.now();
  const seen = () => {
    if (document.hidden || !document.hasFocus()) return;
    const idle = Math.round((Date.now() - usedAt) / 1000);
    (0, shared.api)("/api/super/seen", { body: { url: location.origin, page: pageId, idle } }).catch(() => {});
  };
  const away = () => (0, shared.api)("/api/super/seen", { body: { page: pageId, away: true }, keepalive: true }).catch(() => {});
  // Back after a while: say so now, not at the next beat.
  const used = () => { const was = usedAt; usedAt = Date.now(); if (usedAt - was > SEEN_EVERY_MS) seen(); };
  for (const ev of ["keydown", "pointerdown", "pointermove", "wheel", "touchstart", "scroll"]) addEventListener(ev, used, { capture: true, passive: true });
  setInterval(seen, SEEN_EVERY_MS);
  // Coming back to the page is using it.
  const back = () => { usedAt = Date.now(); seen(); };
  document.addEventListener("visibilitychange", () => { if (document.hidden) away(); else back(); });
  addEventListener("pagehide", away);
  addEventListener("focus", back);

  // Optimistic pin toggles before the hub's next stream frame lands: id -> { pinned, item }.
  const pinnedLocal = new Map();
  const AT_BOTTOM_PX = 36;
  const INBOX_SCROLLBAR_MS = 800; // the inbox list's scrollbar stays this long after it stops
  // The 工作台 is an extension turned on in 接入: off, its entry hides and
  // its page is left. Unknown until the first snapshot (then it counts as on).
  const wbOn = () => shared.sup.workbench !== false;
  function applyWorkbench() {
    (0, shared.$)("#nav-wb").hidden = !wbOn();
    if (shared.view !== "wb" && !shared.hostedPage) return;
    if (wbOn()) shared.workbench.refreshAgenda();
    else if ((0, shared.workbenchInbox)()) {
      (0, shared.replaceHash)(shared.legacyInboxPath);
      (0, shared.route)();
    } else if (shared.hostedPage) {
      (0, shared.replaceHash)(shared.hostedPage.source);
      (0, shared.route)();
    } else location.hash = (0, shared.narrow)() ? "" : duomuMainRoute.home;
  }

  function normSup(s, { live = true, reconcileHistory = true } = {}) {
    const prev = shared.sup && typeof shared.sup === "object" ? shared.sup : null;
    const sameRef = prev === s;
    const hasAlertsField = Array.isArray(s.resource_alerts);
    const rawRouter = s.router && typeof s.router === "object" ? s.router : null;
    const hasFallbackField = Boolean(
      (rawRouter && Object.prototype.hasOwnProperty.call(rawRouter, "fallback")) ||
      Object.prototype.hasOwnProperty.call(s, "router_fallback") ||
      Object.prototype.hasOwnProperty.call(s, "fallback_status")
    );
    s.hasPending = Array.isArray(s.pending);
    s.livePending = live && s.hasPending;
    // Per-domain authority: only explicit fields authorize clearing or
    // reconciling that domain; truncated/empty frames preserve the last known
    // snapshot so active banners and header recall state never vanish.
    s.liveAlerts = Boolean(live && hasAlertsField);
    s.liveFallback = Boolean(live && hasFallbackField);
    s.live = Boolean(s.liveAlerts || s.liveFallback);
    s.hasRouter = s.liveFallback;
    s.entries ||= []; s.workers ||= []; s.pending ||= []; s.inbox_pending ||= []; s.pinned ||= []; s.leaders ||= []; s.router ||= { status: "asleep" };
    if (live && hasAlertsField) {
      s.resource_alerts = s.resource_alerts;
    } else if ((live || sameRef) && Array.isArray(prev?.resource_alerts) && prev.resource_alerts.length > 0) {
      s.resource_alerts = prev.resource_alerts;
    } else {
      s.resource_alerts = [];
    }
    if (!hasFallbackField && (live || sameRef) && prev?.router && Object.prototype.hasOwnProperty.call(prev.router, "fallback")) {
      s.router = { ...s.router, fallback: prev.router.fallback };
    } else if (hasFallbackField && !Object.prototype.hasOwnProperty.call(s.router, "fallback") && Object.prototype.hasOwnProperty.call(s, "router_fallback")) {
      s.router = { ...s.router, fallback: s.router_fallback };
    }
    // The hub caps ended workers in the default snapshot and sends the rest as
    // a compact index. Surface those as placeholder records so existing views
    // keep their entry points; full records hydrate on demand.
    if (Array.isArray(s.ended_worker_index) && s.ended_worker_index.length) {
      const known = new Set(s.workers.map((w) => w?.name));
      for (const idx of s.ended_worker_index) {
        if (!idx?.name || known.has(idx.name)) continue;
        // Reuse a record hydrated on an earlier frame only while it still
        // belongs to this index generation; a reused worker name starts a new
        // generation (new created_at, or pane when both carry one), so stale
        // full records must not shadow the fresh placeholder.
        const hydrated = hydratedWorkerCache.get(idx.name);
        if (hydrated && sameWorkerGeneration(hydrated, idx)) {
          s.workers.push({ ...hydrated });
        } else {
          if (hydrated) hydratedWorkerCache.delete(idx.name);
          s.workers.push({ ...idx, ended_index: true });
        }
        known.add(idx.name);
      }
    }
    s.ended_workers_total = s.ended_workers_total || s.workers.filter((w) => w.ended).length;
    // Reconcile paged history against the incoming snapshot through the single
    // continuity helper (never blindly concatenate disjoint segments into `older`).
    if (reconcileHistory && !sameRef && prev?.entries?.length && s.entries.length &&
        typeof shared.reconcileLiveEntries === "function") {
      (0, shared.reconcileLiveEntries)(prev, s, { live });
    }
    for (const [id, loc] of pinnedLocal) {
      if (s.pinned.some((p) => p?.id === id && (!p.deferred || p.regular)) === loc.pinned) pinnedLocal.delete(id);
    }
    if (s.livePending && typeof shared.optCompose !== "undefined") shared.optCompose?.reconcileServerPending?.([...s.pending, ...(s.other_pending || []), ...s.pinned.filter((p) => p?.deferred)]);
    if (typeof shared.reconcileClearPendingLocal === "function") shared.reconcileClearPendingLocal(s, shared.state?.agents);
    return s;
  }
  const workerHydrateInflight = new Map();
  // Full records already hydrated, kept across snapshot frames so the next
  // normSup does not swap a hydrated worker back to its compact placeholder.
  // Bounded by insertion order so a long session cannot grow it without limit.
  const hydratedWorkerCache = new Map();
  const hydratedWorkerCacheMax = 256;
  // Worker names can be reused by a later session; the creation time identifies
  // the generation, with pane_id as an extra discriminator when both sides
  // carry one. Records from different generations never share a cache slot.
  const sameWorkerGeneration = (a, b) => {
    if (!a || !b) return false;
    if (String(a.created_at ?? "") !== String(b.created_at ?? "")) return false;
    if (a.pane_id && b.pane_id && a.pane_id !== b.pane_id) return false;
    return true;
  };
  const workerGenerationTime = (w) => {
    const raw = w?.created_at ?? "";
    // Prefer the shared RFC3339 parser (nanosecond-safe); fall back for sandboxes.
    return globalThis.duomuTime?.parseMs?.(raw) || Date.parse(raw) || 0;
  };
  // Stable in-flight identity for a hydration request. It carries the raw
  // creation stamp (not a parsed millisecond value) so two generations with
  // missing/unparseable timestamps cannot collapse onto one key, plus the pane
  // discriminator — the same identity fields sameWorkerGeneration compares.
  const workerGenerationKey = (name, w) =>
    name + "|" + String(w?.created_at ?? "") + "|" + (w?.pane_id ?? "");
  function rememberHydratedWorker(name, full) {
    const prev = hydratedWorkerCache.get(name);
    // A late response for an ended generation must not shadow a fresher one.
    if (prev && workerGenerationTime(prev) > workerGenerationTime(full)) return;
    if (hydratedWorkerCache.has(name)) hydratedWorkerCache.delete(name);
    hydratedWorkerCache.set(name, full);
    while (hydratedWorkerCache.size > hydratedWorkerCacheMax) {
      hydratedWorkerCache.delete(hydratedWorkerCache.keys().next().value);
    }
  }
  // hydrateWorker fetches the full record for an ended worker that only
  // exists as a compact-index placeholder, then replaces the placeholder.
  // Concurrent callers share one request, keyed by the generation that
  // requested it so a reused name cannot inherit another generation's promise.
  function hydrateWorker(name) {
    const current = shared.sup.workers.find((w) => w?.name === name);
    const cached = hydratedWorkerCache.get(name);
    if (cached) {
      // Reuse the cache only while it describes the live generation; a reused
      // name holds a newer placeholder that must fetch its own detail.
      if (!current || sameWorkerGeneration(cached, current)) return Promise.resolve(cached);
      hydratedWorkerCache.delete(name);
    }
    if (current && !current.ended_index) return Promise.resolve(current);
    const inflightKey = workerGenerationKey(name, current);
    if (!workerHydrateInflight.has(inflightKey)) {
      workerHydrateInflight.set(inflightKey, (0, shared.api)("/api/super/worker/" + encodeURIComponent(name))
        .then((r) => {
          const full = r.worker;
          if (!full) throw new Error("missing worker " + name);
          rememberHydratedWorker(name, full);
          const idx = shared.sup.workers.findIndex((w) => w?.name === name);
          if (idx >= 0) {
            const cur = shared.sup.workers[idx];
            const curTime = workerGenerationTime(cur);
            const fullTime = workerGenerationTime(full);
            // Apply only to the generation that requested this detail:
            //  - a same-generation placeholder, matching on creation time and
            //    pane_id, or a legacy placeholder without a creation timestamp;
            //  - an older non-placeholder row this newer record supersedes.
            // A newer same-name generation, or another pane at the same time,
            // arriving mid-flight stays untouched.
            if ((cur.ended_index && (curTime === 0 || sameWorkerGeneration(cur, full))) ||
                (!cur.ended_index && curTime < fullTime)) {
              shared.sup.workers[idx] = full;
            }
          }
          return full;
        })
        .finally(() => workerHydrateInflight.delete(inflightKey)));
    }
    return workerHydrateInflight.get(inflightKey);
  }
  const isWorker = (name) => shared.sup.workers.some((w) => w.name === name && !w.ended);
  const byTopic = () => shared.sup.worker_title !== "name"; // 自动化 → 设置: call workers by their session's title (default)
  const workerOwnsPane = (w, a) => !w.ended && !a.hub && a.name === w.name &&
    (!w.pane_id || a.pane_id === w.pane_id) && (!w.session || !a.session || a.session === w.session);
  function workerAtPane(id, pane = find(id)) {
    return shared.sup.workers.find((w) => !w.ended && (w.pane_id === id || (pane && workerOwnsPane(w, pane))));
  }
  const liveWorkerPane = (w) => !w.ended && shared.state.agents.find((a) => workerOwnsPane(w, a));
  const workerLabel = (w) => {
    if (w?.conv) {
      if (w.conv_name) return w.conv_name;
      if (w.title) return w.title;
      const a = liveWorkerPane(w);
      if (a && !String(a.topic || "").startsWith("[collie]")) return title(a);
      return w.name;
    }
    const a = liveWorkerPane(w);
    return a ? title(a) : w.name;
  };
  const routerPane = () => shared.state.agents.find(shared.isLocalRouter)?.pane_id;
  const paneOf = (name) => {
    if (name === shared.ROUTER) return routerPane();
    const w = shared.sup?.workers?.find((x) => !x.ended && x.name === name);
    if (w) return liveWorkerPane(w)?.pane_id;
    return shared.state.agents.find((a) => !a.hub && a.name === name)?.pane_id;
  };
  const recoveryStatus = (s) => s === "retrying" || s === "error";
  // Live work and dialogs take precedence when the two streams update separately.
  const workerStatus = (w, pane = liveWorkerPane(w)) => {
    const status = pane?.status || w.status;
    if (status === "blocked" && (pane ? pane.quiet_ask : w.quiet_ask)) return "working";
    if (status === "blocked" && (pane ? (pane.ask_muted || shared.mutedAsksLocal?.has(pane.pane_id)) : w.ask_muted)) return "muted-wait";
    return w.recovery && ["idle", "done", "unknown"].includes(status) ? w.recovery : status;
  };
  // A session that died at work is a failure in the strip only: elsewhere it has ended.
  const crewStatus = (w, pane = liveWorkerPane(w)) => w.died_mid_turn ? "error" : workerStatus(w, pane);
  const workingStatus = (status) => ["working", "compacting", "starting", "waiting"].includes(status);
  const workerBusy = (w) => !w.ended && workingStatus(workerStatus(w));
  const cmpCrewLex = (a, b) => (a < b ? -1 : a > b ? 1 : 0);
  const crewTimeDesc = (a, b) => {
    if (globalThis.duomuTime?.compareExact) return globalThis.duomuTime.compareExact(b, a);
    const ta = Date.parse(a || "") || 0, tb = Date.parse(b || "") || 0;
    return tb - ta;
  };
  function crewTier(status) {
    if (status === "blocked" || status === "error") return 0;
    if (workingStatus(status) || status === "retrying") return 1;
    return 2;
  }
  function sortCrewWorkers(active) {
    return [...(active || [])].sort((a, b) => {
      const ta = crewTier(crewStatus(a)), tb = crewTier(crewStatus(b));
      if (ta !== tb) return ta - tb;
      const tc = crewTimeDesc(a.created_at, b.created_at);
      if (tc !== 0) return tc;
      return cmpCrewLex(String(a.name || ""), String(b.name || ""));
    });
  }
  function crewChipListHTML(workers) {
    let prevTier = -1;
    return workers.map((w, i) => {
      const pane = liveWorkerPane(w);
      // Without a live pane, open the record it left, or its pane page until that is saved,
      // unless another agent (or another hub's) now goes by that pane.
      const endedConv = w.ended && w.conv;
      const at = pane?.pane_id || (!endedConv && shared.state.agents.some((a) => a.pane_id === w.pane_id) ? "" : w.pane_id);
      const paneHref = at ? `#/p/${encodeURIComponent(at)}` : "";
      const href = (endedConv && paneHref) || shared.workerHref?.(w, pane?.pane_id || "") || paneHref;
      const status = crewStatus(w, pane);
      const tier = crewTier(status);
      const tierChanged = i > 0 && tier !== prevTier;
      prevTier = tier;
      const tierCls = status === "blocked" ? " tier-attn" : status === "error" ? " tier-error" : tier === 2 ? " tier-rest" : "";
      const gapCls = tierChanged ? " tier-gap" : "";
      const label = workerLabel(w);
      const stTitle = status === "muted-wait" ? (globalThis.DuomuI18n?.t("chat.askMutedSide") ?? "权限等待（已收起提醒）") : (shared.STATUS_LABEL[status] || "");
      const chipTitle = stTitle ? `${label} · ${stTitle}` : label;
      const tagText = status === "muted-wait" ? (globalThis.DuomuI18n?.t("chat.askMutedChip") ?? "已收起提醒") : recoveryStatus(status) || status === "blocked" ? stTitle : (shared.KIND_LABEL[w.kind] || w.kind);
      const chip = `<a class="chip${tierCls}${gapCls}"${href ? ` href="${(0, shared.esc)(href)}"` : ""} title="${(0, shared.esc)(chipTitle)}"><span class="dot ${(0, shared.esc)(status)}" title="${(0, shared.esc)(stTitle)}"></span>${(0, shared.esc)(label)}<span class="k">${(0, shared.esc)(tagText)}</span></a>`;
      if (w.conv && status === "error" && w.failed_trigger) {
        const retryLabel = globalThis.DuomuI18n?.t("conv.retryChannel") ?? "换通道重试";
        const ext = String(w.conv).split(":")[0] || "";
        return chip + `<button type="button" class="chip tier-error-act" data-conv-retry-menu="${(0, shared.esc)(w.name)}" data-trigger="${(0, shared.esc)(w.failed_trigger)}" data-ext="${(0, shared.esc)(ext)}" data-conv="${(0, shared.esc)(w.conv)}" aria-haspopup="listbox" aria-expanded="false">${(0, shared.ico)("arrow-left-right")}<span>${(0, shared.esc)(retryLabel)}</span>${(0, shared.ico)("chevron-down")}</button>`;
      }
      return chip;
    }).join("");
  }
  // Older hubs omit thread; keep those workers in the main conversation.
  const externalCrewWorker = (w) => !!w.thread && w.thread !== "chat:main";
  let crewExternalOpen = false;
  function toggleCrewExternal() { crewExternalOpen = !crewExternalOpen; }
  function crewStripHTML(active) {
    const sorted = sortCrewWorkers(active);
    const shown = [], folded = [];
    for (const w of sorted) {
      if (externalCrewWorker(w) && crewTier(crewStatus(w)) !== 0) folded.push(w);
      else shown.push(w);
    }
    if (!folded.length) {
      crewExternalOpen = false;
      return crewChipListHTML(shown);
    }
    const open = crewExternalOpen;
    const label = globalThis.DuomuI18n?.t("collie.crewExternal") ?? "外部助手";
    const action = globalThis.DuomuI18n?.t(open ? "collie.crewExternalHide" : "collie.crewExternalShow", { n: folded.length })
      ?? (open ? "收起外部助手" : `展开 ${folded.length} 个外部助手`);
    const icon = (0, shared.ico)(open ? "chevron-up" : "chevron-down");
    const toggle = `<button type="button" class="chip crew-external${shown.length ? " tier-gap" : ""}" data-crew-external-toggle aria-expanded="${open}" aria-label="${(0, shared.esc)(action)}" title="${(0, shared.esc)(action)}">${(0, shared.esc)(label)}<span class="k">${folded.length}</span>${icon}</button>`;
    return crewChipListHTML(shown) + toggle + (open ? crewChipListHTML(folded) : "");
  }
  function activeWorkerSummary(active) {
    const running = active.filter(workerBusy).length;
    return running ? (globalThis.DuomuI18n?.t("collie.workersRunning", { n: running }) ?? `${running} 个 Agent 在跑`)
      : active.length ? (globalThis.DuomuI18n?.t("collie.workersActive", { n: active.length }) ?? `派出 ${active.length} 个 Agent`) : "";
  }
  const find = (id) => shared.state.agents.find((a) => a.pane_id === id) || shared.state.shells.find((a) => a.pane_id === id);
  // What to call an agent: the session's own title; a handle like "agy-1" says
  // nothing, so until there's a title use the folder it works in.
  const autoName = (n) => /^(claude|codex|agy|antigravity)-\d+$/.test(n || "");
  const base = (p) => (p || "").replace(/\/+$/, "").split("/").pop() || "~";
  const termName = (v) => v.workspace_label || base((0, shared.tilde)(v.cwd));
  function title(v) {
    if (!v) return "";
    if ((0, shared.isLocalRouter)(v)) return "Duomu";
    // By default call Duomu's agents by their session's own title; worker name on request.
    if (isWorker(v.name)) return byTopic() && v.topic || v.name;
    return v.topic || (v.name && !autoName(v.name) ? v.name : base((0, shared.tilde)(v.cwd))) || v.pane_id;
  }

});
