// Readouts come from existing Duomu state and pinned extension Views. Today
// loads the hub's module summaries separately.
(() => {
  const tx = (k, zh, vars) => globalThis.DuomuI18n?.t(k, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh);
  const CONCURRENCY = 3;
  const FRESH_MS = 30_000;
  const running = new Set(["starting", "working", "waiting", "compacting"]);

  function getAuthState() {
    return globalThis.duomuWorkbenchShell?.authState || null;
  }
  function readAuthGen() {
    return getAuthState()?.readAuthGen?.() ?? "0";
  }
  function isAuthSwitching() {
    return !!getAuthState()?.isAuthSwitching?.();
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
    const nativeFailed = new Set();
    const sourcePending = new Set();
    let settledOnce = false;
    let cacheAuthGen = readAuthGen();

    function isSameAuth(reqAuthGen) {
      return !isAuthSwitching() && readAuthGen() === reqAuthGen;
    }

    function maybeMarkSettled() {
      const stillLoading = summaryState.extension === "loading" ||
        summaryState.feed === "loading" ||
        nativePending.size > 0 ||
        sourcePending.size > 0;
      if (!stillLoading && active) settledOnce = true;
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
      nativeFailed.clear();
      sourcePending.clear();
      settledOnce = false;
    }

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
          } else if (readableView(module) && nativeFailed.has(module.id)) {
            const title = globalThis.DuomuI18n?.localizeWbModuleTitle?.(module) || module.title;
            if (title) readouts = [{ label: title, value: tx("wb.summaryErr", "暂时无法读取"), empty: true, kind: "status" }];
          }
        }
        if (!readouts.length) continue;
        if (!readouts[0].loading && !readouts[0].empty) {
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
        nativeFailed: [...nativeFailed],
        sourcePending: [...sourcePending],
        readoutsSettled: settledOnce,
        collie: { pending, running: state.workers?.filter((worker) => !worker.ended && running.has(worker.status)).length,
          context: Number.isFinite(state.router?.context) ? state.router.context : undefined, href: "#/collie" },
        inbox: { unread },
      };
    }

    async function source(name, request) {
      const reqAuthGen = request.authGen;
      try {
        const data = await load(name);
        if (active !== request || !isSameAuth(reqAuthGen)) return;
        sourcePending.delete(name);
        if (name === "inbox") loadedUnread = unreadCount(data);
        else if (Array.isArray(data?.timers)) loadedTimers = data.timers;
        maybeMarkSettled();
        onChange?.();
      } catch (err) {
        if (active === request && isSameAuth(reqAuthGen)) {
          sourcePending.delete(name);
          maybeMarkSettled();
          console.warn("读取工作台读数失败", name, err);
          onChange?.();
        }
      }
    }

    async function loadHomeSummaries(src, request) {
      const reqAuthGen = request.authGen;
      let summaries;
      let failed = false;
      try {
        ({ summaries } = await api("/api/wb/home-summaries?source=" + src, { signal: request.controller.signal }));
      } catch (err) {
        if (active !== request || !isSameAuth(reqAuthGen)) return;
        failed = true;
        console.warn("读取工作台首页摘要失败", err);
      }
      if (active !== request || !isSameAuth(reqAuthGen)) return;
      const prevState = summaryState[src];
      if (failed) {
        // Preserve any previously fetched summaries on refresh failure
        // so known readings are never wiped or replaced with "no records".
        summaryState[src] = "error";
        maybeMarkSettled();
        if (prevState !== "error") onChange?.();
        return;
      }
      summaryState[src] = "ready";
      summaries ??= {};
      const previous = moduleSummaries[src] || {};
      const entries = Object.entries(summaries);
      const unchanged = entries.length === Object.keys(previous).length && entries.every(([id, summary]) =>
        previous[id]?.text === summary.text && !!previous[id]?.empty === !!summary.empty);
      moduleSummaries[src] = summaries;
      maybeMarkSettled();
      if (!unchanged || prevState === "loading" || prevState === "error") onChange?.();
    }

    async function loadWorkerProgress(request) {
      const reqAuthGen = request.authGen;
      try {
        const { workers = {} } = await api("/api/wb/worker-progress", { signal: request.controller.signal });
        if (active !== request || !isSameAuth(reqAuthGen) || !isToday(home) || JSON.stringify(workerProgress) === JSON.stringify(workers)) return;
        workerProgress = workers;
        onChange?.();
      } catch (err) {
        if (active === request && isSameAuth(reqAuthGen) && isToday(home)) console.warn("读取工作台会话进展失败", err);
      }
    }

    async function queue(pending, request) {
      const reqAuthGen = request.authGen;
      while (active === request && isSameAuth(reqAuthGen) && pending.length) {
        const id = pending.shift();
        try {
          const data = await api("/api/wb/" + encodeURIComponent(id) + "/render", { signal: request.controller.signal });
          if (active === request && isSameAuth(reqAuthGen)) {
            nativePending.delete(id);
            if (data?.state === "ready") {
              nativeFailed.delete(id);
              native.set(id, nativeReadouts(data.view, id));
              nativeViews.set(id, data.view);
            } else {
              nativeFailed.add(id);
            }
            maybeMarkSettled();
          }
        } catch (err) {
          if (active === request && isSameAuth(reqAuthGen)) {
            nativePending.delete(id);
            nativeFailed.add(id);
            maybeMarkSettled();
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
      for (const id of nativeFailed) if (!ids.includes(id)) nativeFailed.delete(id);
      nativePending.clear();
      sourcePending.clear();
      const request = active = { key, started: now, authGen: readAuthGen(), controller: new AbortController() };
      const tasks = [];
      if (load) {
        if (!Number.isFinite(loadedUnread)) sourcePending.add("inbox");
        if (!Array.isArray(loadedTimers)) sourcePending.add("timers");
        tasks.push(source("inbox", request));
        tasks.push(source("timers", request));
      }
      if (home) {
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
            if (active === request && isSameAuth(request.authGen)) {
              maybeMarkSettled();
              onChange?.();
            }
          }));
      }
      if (!tasks.length) maybeMarkSettled();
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
      nativeFailed.clear();
      sourcePending.clear();
      settledOnce = false;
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
      const reqAuthGen = req.authGen;
      try {
        const data = await api("/api/wb/" + encodeURIComponent(id) + "/render", { signal: req.controller.signal });
        if (active !== req || !isSameAuth(reqAuthGen)) return;
        if (data?.state === "ready") {
          nativeFailed.delete(id);
          native.set(id, nativeReadouts(data.view, id));
          nativeViews.set(id, data.view);
        } else {
          nativeFailed.add(id);
        }
        onChange?.();
      } catch (err) {
        if (active === req && isSameAuth(reqAuthGen)) console.warn("刷新模块读数失败", id, err);
      }
    }

    return { open, close, project, inboxUnread, refreshTimers, refreshAll, refreshModule, workerProgress: () => workerProgress };
  }

  window.duomuWorkbenchReadouts = { mount };
})();
