// Readouts come from existing Duomu state and pinned extension Views. Today
// loads the hub's module summaries separately.
(() => {
  const tx = (k, zh, vars) => globalThis.DuomuI18n?.t(k, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh);
  const CONCURRENCY = 3;
  const FRESH_MS = 30_000;
  const CACHE_KEY = "duomu.wbReadouts.v1";
  const CACHE_TTL_MS = 24 * 60 * 60 * 1000;
  const AUTH_GEN_KEY = "duomu.hsAuthGen";
  const running = new Set(["starting", "working", "waiting", "compacting"]);

  function readAuthGen() {
    try { return globalThis.localStorage?.getItem(AUTH_GEN_KEY) || "0"; } catch { return "0"; }
  }

  function loadPersistedCache() {
    try {
      const raw = globalThis.localStorage?.getItem(CACHE_KEY);
      if (!raw) return null;
      const parsed = JSON.parse(raw);
      if (!parsed || typeof parsed !== "object") return null;
      if (parsed.authGen !== readAuthGen()) return null;
      if (!Number.isFinite(parsed.savedAt) || Date.now() - parsed.savedAt > CACHE_TTL_MS) return null;
      return parsed;
    } catch {
      return null;
    }
  }

  function savePersistedCache(payload) {
    try {
      globalThis.localStorage?.setItem(CACHE_KEY, JSON.stringify({
        ...payload,
        authGen: readAuthGen(),
        savedAt: Date.now(),
      }));
    } catch { /* ignore storage quota or disabled storage */ }
  }

  function dayBounds(now) {
    const date = new Date(now);
    date.setHours(0, 0, 0, 0);
    const from = date.getTime();
    date.setDate(date.getDate() + 1);
    return [from, date.getTime()];
  }

  function metric(label, value, tone, href, linkKey) {
    return { label, value: String(value), tone, href, linkKey, kind: "metric" };
  }

  function nativeReadouts(view, id) {
    const href = "#/wb/" + encodeURIComponent(id);
    const rows = (view?.sections || []).flatMap((section) => section.rows || []);
    return rows.flatMap((row) => {
      const label = typeof row?.label === "string" ? row.label.trim() : "";
      const value = typeof row?.value === "string" || Number.isFinite(row?.value) ? String(row.value).trim() : "";
      const tone = row?.tone;
      if (!label || !value || (row.kind !== "metric" && !tone)) return [];
      return [{ label, value, tone, kind: row.kind === "metric" ? "metric" : "status", href }];
    });
  }

  const unreadCount = (inbox) => Array.isArray(inbox?.convs)
    ? inbox.convs.filter((conv) => !conv.hidden && !conv.muted && conv.unread > 0).length
    : undefined;
  const readableView = (m) => m.kind === "extension" && !m.sensitive && m.ext_view?.state === "ready" &&
    m.ext_view.capabilities?.includes("render");

  function mount({ api, snapshot, onChange, load, isToday = (showHome) => showHome }) {
    const { messagesPath } = window.duomuWorkbenchShell;
    const native = new Map();
    const nativeViews = new Map();
    let active = null, loadedUnread, loadedTimers, config, poll;
    let home = false, moduleSummaries = {}, workerProgress = {};
    let summaryState = { extension: "idle", feed: "idle" };
    const nativePending = new Set();
    const sourcePending = new Set();
    let cacheAuthGen = readAuthGen();

    function hydrateFromStorage() {
      cacheAuthGen = readAuthGen();
      const cached = loadPersistedCache();
      if (!cached) return;
      if (cached.moduleSummaries && typeof cached.moduleSummaries === "object") {
        moduleSummaries = {
          extension: cached.moduleSummaries.extension && typeof cached.moduleSummaries.extension === "object" ? { ...cached.moduleSummaries.extension } : {},
          feed: cached.moduleSummaries.feed && typeof cached.moduleSummaries.feed === "object" ? { ...cached.moduleSummaries.feed } : {},
        };
      }
      if (Array.isArray(cached.native)) {
        for (const entry of cached.native) {
          if (Array.isArray(entry) && typeof entry[0] === "string" && Array.isArray(entry[1])) native.set(entry[0], entry[1]);
        }
      }
      if (Array.isArray(cached.nativeViews)) {
        for (const entry of cached.nativeViews) {
          if (Array.isArray(entry) && typeof entry[0] === "string" && entry[1] && typeof entry[1] === "object") nativeViews.set(entry[0], entry[1]);
        }
      }
      if (Number.isFinite(cached.loadedUnread)) loadedUnread = cached.loadedUnread;
      if (Array.isArray(cached.loadedTimers)) loadedTimers = cached.loadedTimers;
    }

    function persistToStorage() {
      savePersistedCache({
        moduleSummaries,
        native: [...native.entries()],
        nativeViews: [...nativeViews.entries()],
        loadedUnread: Number.isFinite(loadedUnread) ? loadedUnread : null,
        loadedTimers: Array.isArray(loadedTimers) ? loadedTimers : null,
      });
    }

    function checkAuthChange() {
      const gen = readAuthGen();
      if (gen === cacheAuthGen) return;
      cacheAuthGen = gen;
      native.clear();
      nativeViews.clear();
      loadedUnread = loadedTimers = undefined;
      moduleSummaries = {};
      workerProgress = {};
      summaryState = { extension: "idle", feed: "idle" };
      nativePending.clear();
      sourcePending.clear();
      hydrateFromStorage();
    }

    hydrateFromStorage();

    const inboxUnread = (inbox) => unreadCount(inbox) ?? inbox?.unread ?? loadedUnread;

    function project(cfg, state = snapshot?.() || {}) {
      checkAuthChange();
      const now = Date.now();
      const [from, end] = dayBounds(now);
      const onDay = (at) => { const ms = Date.parse(at); return ms >= from && ms < end; };
      const timers = Array.isArray(state.timers) ? state.timers : loadedTimers;
      const unread = inboxUnread(state.inbox);
      const fetchedMachines = state.machines?.filter((machine) => typeof machine.online === "boolean");
      const online = fetchedMachines?.filter((machine) => machine.online).length;
      const pending = state.pending?.filter((p) => {
        const review = state.triageReview?.[p.id];
        return review?.state !== "done" && !(review?.state === "snoozed" && review.at > now);
      }).length;
      const errors = state.entries?.filter((entry) =>
        !entry.removed && entry.role === "event" && entry.tone === "error" && onDay(entry.at)).length;
      const due = timers?.filter((timer) => timer.enabled && !timer.paused && onDay(timer.next_run)).length;
      const builtin = {
        "auto:inbox": Number.isFinite(unread) ? metric(tx("wb.readoutUnread", "未读会话"), unread, undefined, messagesPath) : null,
        "auto:timers": due !== undefined ? metric(tx("wb.readoutTimers", "今日定时"), due, undefined, "#/auto", "auto:timers") : null,
        "auto:events": errors > 0 ? metric(tx("wb.readoutErrors", "今日错误"), errors, "bad", "#/auto", "auto:events") : null,
        "devices:machines": fetchedMachines?.length
          ? metric(tx("wb.readoutMachines", "电脑在线"), online + "/" + fetchedMachines.length, online < fetchedMachines.length ? "warn" : undefined,
            "#/devices", "devices:machines")
          : null,
      };
      const groups = cfg?.groups || [];
      const groupIDs = new Set(groups.map((group) => group.id));
      const metrics = Object.create(null), moduleMetrics = Object.create(null);
      const shortcuts = new Map();

      let inboxPlaced = false;
      for (const module of cfg?.modules || []) {
        const group = groupIDs.has(module.group) ? module.group : groups[0]?.id;
        const known = module.kind === "link" && Object.hasOwn(builtin, module.url) && builtin[module.url];
        let readouts = known ? [known] : readableView(module) ? native.get(module.id) || [] : [];
        if (!readouts.length && group) {
          if (module.kind === "link" && module.url === "auto:inbox" && sourcePending.has("inbox") && !inboxPlaced) {
            readouts = [{ label: tx("wb.readoutUnread", "未读会话"), value: "", loading: true, kind: "metric" }];
            inboxPlaced = true;
          } else if (module.kind === "link" && module.url === "auto:timers" && sourcePending.has("timers")) {
            readouts = [{ label: tx("wb.readoutTimers", "今日定时"), value: "", loading: true, kind: "metric" }];
          } else if (readableView(module) && nativePending.has(module.id)) {
            const title = globalThis.DuomuI18n?.localizeWbModuleTitle?.(module) || module.title;
            if (title) readouts = [{ label: title, value: "", loading: true, kind: "metric" }];
          }
        }
        if (!readouts.length) continue;
        if (!readouts[0].loading) {
          moduleMetrics[module.id] = readouts.find((row) => row.tone === "warn" || row.tone === "bad") ||
            readouts.find((row) => row.kind === "metric") || readouts[0];
        }
        if (!group) continue;
        if (module.url === "auto:inbox" && known) {
          if (inboxPlaced) continue;
          inboxPlaced = true;
        }
        if (known || readouts[0].loading) {
          if (!shortcuts.has(group)) shortcuts.set(group, new Set());
          const seen = shortcuts.get(group);
          if (module.kind === "link") {
            if (seen.has(module.url)) continue;
            seen.add(module.url);
          }
        }
        (metrics[group] ||= []).push(...readouts);
      }

      const summaries = { ...moduleSummaries.feed, ...moduleSummaries.extension };
      for (const m of cfg?.modules || []) {
        if (m.open_web_id && !summaries[m.id] && moduleSummaries.extension?.[m.open_web_id]) {
          summaries[m.id] = moduleSummaries.extension[m.open_web_id];
        }
      }
      const moduleViews = Object.create(null);
      for (const [id, view] of nativeViews.entries()) moduleViews[id] = view;
      return {
        metrics, moduleMetrics, moduleSummaries: summaries, moduleViews, timers,
        summaryState: { ...summaryState },
        nativePending: [...nativePending],
        sourcePending: [...sourcePending],
        collie: { pending, running: state.workers?.filter((worker) => !worker.ended && running.has(worker.status)).length,
          context: Number.isFinite(state.router?.context) ? state.router.context : undefined, href: "#/collie" },
        inbox: { unread },
      };
    }

    async function source(name, request) {
      try {
        const data = await load(name);
        if (active !== request) return;
        sourcePending.delete(name);
        if (name === "inbox") loadedUnread = unreadCount(data);
        else if (Array.isArray(data?.timers)) loadedTimers = data.timers;
        persistToStorage();
        onChange?.();
      } catch (err) {
        if (active === request) {
          sourcePending.delete(name);
          console.warn("读取工作台读数失败", name, err);
          onChange?.();
        }
      }
    }

    async function loadHomeSummaries(src, request) {
      let summaries;
      let failed = false;
      try {
        ({ summaries } = await api("/api/wb/home-summaries?source=" + src, { signal: request.controller.signal }));
      } catch (err) {
        if (active !== request) return;
        failed = true;
        console.warn("读取工作台首页摘要失败", err);
      }
      if (active !== request) return;
      const prevState = summaryState[src];
      if (failed) {
        const had = Object.keys(moduleSummaries[src] || {}).length > 0;
        delete moduleSummaries[src];
        summaryState[src] = "error";
        if (had || prevState === "loading") onChange?.();
        return;
      }
      summaryState[src] = "ready";
      summaries ??= {};
      const previous = moduleSummaries[src] || {};
      const entries = Object.entries(summaries);
      const unchanged = entries.length === Object.keys(previous).length && entries.every(([id, summary]) =>
        previous[id]?.text === summary.text && !!previous[id]?.empty === !!summary.empty);
      moduleSummaries[src] = summaries;
      persistToStorage();
      if (!unchanged || prevState === "loading") onChange?.();
    }

    async function loadWorkerProgress(request) {
      try {
        const { workers = {} } = await api("/api/wb/worker-progress", { signal: request.controller.signal });
        if (active !== request || !isToday(home) || JSON.stringify(workerProgress) === JSON.stringify(workers)) return;
        workerProgress = workers;
        onChange?.();
      } catch (err) {
        if (active === request && isToday(home)) console.warn("读取工作台会话进展失败", err);
      }
    }

    async function queue(pending, request) {
      while (active === request && pending.length) {
        const id = pending.shift();
        try {
          const data = await api("/api/wb/" + encodeURIComponent(id) + "/render", { signal: request.controller.signal });
          if (active === request) {
            nativePending.delete(id);
            if (data?.state === "ready") {
              native.set(id, nativeReadouts(data.view, id));
              nativeViews.set(id, data.view);
            } else {
              native.delete(id);
              nativeViews.delete(id);
            }
          }
        } catch (err) {
          if (active === request) {
            nativePending.delete(id);
            console.warn("读取模块读数失败", err);
          }
        }
      }
    }

    function open(cfg, showHomeSummaries = false, opts = {}) {
      checkAuthChange();
      if (!cfg) return Promise.resolve();
      config = cfg;
      home = showHomeSummaries;
      const today = isToday(home);
      if (poll == null) poll = setInterval(() => { if (!document.hidden) open(config, home); }, FRESH_MS);
      const ids = [...new Set((cfg.modules || []).filter(readableView).map((module) => module.id))];
      const key = JSON.stringify([home, today, ...ids.sort()]);
      const now = Date.now();
      if (!opts.force && active?.key === key && now - active.started < FRESH_MS) return Promise.resolve();
      active?.controller.abort();
      for (const id of native.keys()) if (!ids.includes(id)) { native.delete(id); nativeViews.delete(id); }
      nativePending.clear();
      sourcePending.clear();
      const request = active = { key, started: now, controller: new AbortController() };
      const tasks = [];
      if (load) {
        if (!Number.isFinite(loadedUnread)) sourcePending.add("inbox");
        if (!Array.isArray(loadedTimers)) sourcePending.add("timers");
        tasks.push(source("inbox", request));
        tasks.push(source("timers", request));
      }
      if (home) {
        if (!Object.keys(moduleSummaries.extension || {}).length && !Object.keys(moduleSummaries.feed || {}).length) {
          hydrateFromStorage();
        }
        if (summaryState.extension === "idle") summaryState.extension = "loading";
        if (summaryState.feed === "idle") summaryState.feed = "loading";
        tasks.push(loadHomeSummaries("extension", request));
        tasks.push(loadHomeSummaries("feed", request));
      }
      if (today) tasks.push(loadWorkerProgress(request));
      if (ids.length) {
        for (const id of ids) {
          if (!native.has(id)) nativePending.add(id);
        }
        const pending = [...ids];
        tasks.push(Promise.all(Array.from({ length: Math.min(CONCURRENCY, ids.length) }, () => queue(pending, request)))
          .then(() => {
            if (active === request) {
              persistToStorage();
              onChange?.();
            }
          }));
      }
      return Promise.allSettled(tasks);
    }

    function close() {
      clearInterval(poll);
      poll = config = undefined;
      active?.controller.abort();
      active = null;
      moduleSummaries = {};
      summaryState = { extension: "idle", feed: "idle" };
      nativePending.clear();
      sourcePending.clear();
      // Persisted localStorage SWR cache stays intact so returning to Today
      // re-hydrates synchronously in open() without layout shift.
    }

    function refreshTimers() {
      if (!active || !load) return;
      void source("timers", active);
    }

    async function refreshAll(nextCfg = config) {
      if (!nextCfg) return;
      await open(nextCfg, home, { force: true });
    }

    async function refreshModule(id) {
      if (!active || !id) return;
      const req = active;
      try {
        const data = await api("/api/wb/" + encodeURIComponent(id) + "/render", { signal: req.controller.signal });
        if (active !== req) return;
        if (data?.state === "ready") {
          native.set(id, nativeReadouts(data.view, id));
          nativeViews.set(id, data.view);
        } else {
          native.delete(id);
          nativeViews.delete(id);
        }
        persistToStorage();
        onChange?.();
      } catch (err) {
        if (active === req) console.warn("刷新模块读数失败", id, err);
      }
    }

    return { open, close, project, inboxUnread, refreshTimers, refreshAll, refreshModule, workerProgress: () => workerProgress };
  }

  window.duomuWorkbenchReadouts = { mount };
})();
