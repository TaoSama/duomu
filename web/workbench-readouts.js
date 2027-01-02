// Readouts come from existing Duomu state and pinned extension Views. Today
// loads the hub's module summaries separately.
(() => {
  const tx = (k, zh, vars) => globalThis.DuomuI18n?.t(k, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh);
  const CONCURRENCY = 3;
  const FRESH_MS = 30_000;
  const MEMORY_MS = 10 * 60_000;
  const nextTimerTime = (() => {
    let fmt, fmtTz = "";
    return (at) => {
      const d = new Date(at);
      if (isNaN(d)) return "Invalid Date";
      const tz = globalThis.window?.duomuTime?.localTimeZone?.() ?? new Intl.DateTimeFormat().resolvedOptions?.()?.timeZone ?? "";
      if (!fmt || fmtTz !== tz) {
        fmtTz = tz;
        fmt = new Intl.DateTimeFormat("en-GB", { hour: "2-digit", minute: "2-digit", hourCycle: "h23" });
      }
      return fmt.format(d);
    };
  })();
  const running = new Set(["starting", "working", "waiting", "compacting"]);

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
    const R = window.duomuWorkbenchReading;
    const rows = (view?.sections || []).flatMap((section) => section.rows || []);
    const tz = String(view?.time_zone || "").trim();
    return rows.flatMap((row) => {
      const label = typeof row?.label === "string" ? row.label.trim() : "";
      const value = typeof row?.value === "string" || Number.isFinite(row?.value) ? String(row.value).trim() : "";
      const tone = row?.tone;
      if (row?.kind === "metric" && R?.isDailyElectricity?.(row) && R?.describeDailyElectricity) {
        if (!label) return [];
        const r = R.describeDailyElectricity({ ...row, label, value }, Date.now(), tz);
        if (!r.date && r.missing) return [];
        return [{ label: r.label, value: r.text, date: r.date, reading: row.reading, time_zone: r.zone, tone, kind: "metric", href }];
      }
      if (!label || !value || (row.kind !== "metric" && !tone)) return [];
      return [{ label, value, tone, kind: row.kind === "metric" ? "metric" : "status", href }];
    });
  }

  const unreadCount = (inbox) => Array.isArray(inbox?.convs)
    ? inbox.convs.filter((conv) => !conv.hidden && !conv.muted && conv.unread > 0).length
    : undefined;
  const canRender = (view) => !!view?.capabilities?.includes("render");
  const readableView = (m) => m.kind === "extension" && !m.sensitive && m.ext_view?.state === "ready" && canRender(m.ext_view);

  // The modules /api/wb/home-summaries can answer for, as the hub picks them
  // (workbench_home_summaries.go), sensitive ones included: module ID -> the
  // sources that may carry it.
  function summarySources(cfg) {
    const modules = cfg?.modules || [];
    const out = new Map(), taken = new Set();
    const expect = (id, source) => out.set(id, [...(out.get(id) || []), source]);
    const renderable = (cfg?.extensions || []).filter(canRender);
    for (const m of modules) {
      if (m.kind !== "web") continue;
      const same = renderable.filter((view) => view.name?.toLowerCase() === m.title?.toLowerCase());
      if (same.length === 1 && !taken.has(same[0].key)) {
        taken.add(same[0].key);
        if (same[0].state === "ready") expect(m.id, "extension");
      }
      if (m.feed && (m.share === "read" || m.share === "keep")) expect(m.id, "feed");
    }
    for (const m of modules) {
      if (m.kind === "extension" && !taken.has(m.extension) && m.ext_view?.state === "ready" &&
        canRender(m.ext_view)) expect(m.id, "extension");
    }
    for (const m of modules) {
      if (m.open_web_id && !out.has(m.id) && out.get(m.open_web_id)?.includes("extension")) expect(m.id, "extension");
    }
    return out;
  }

  function mount({ api, snapshot, onChange, load, isToday = (showHome) => showHome }) {
    const { messagesPath } = window.duomuWorkbenchShell;
    const nativeViews = new Map();
    let active = null, loadedUnread, loadedTimers, config, poll;
    let memory, memoryAt = 0;
    let home = false, moduleSummaries = {}, workerProgress = {};
    // How each first read went: "ready" or "error", nothing while it is under way.
    // Today holds the line of a reading that has yet to arrive.
    let loads = {};
    const nativeLoads = new Map();

    const inboxUnread = (inbox) => unreadCount(inbox) ?? inbox?.unread ?? loadedUnread;

    // The figures of Duomu's own pages, by shortcut target.
    function linkFigures(state, timers, { from, end, online, machines }) {
      const out = {};
      const add = (url, label, value, extra) => (out[url] ||= []).push({ label, value: String(value), ...extra });
      const convs = state.inbox?.convs?.filter((conv) => !conv.hidden && !conv.muted && conv.unread > 0);
      const unread = inboxUnread(state.inbox);
      if (Number.isFinite(unread)) add("auto:inbox", tx("wb.figUnreadChats", "未读会话"), unread);
      if (convs) add("auto:inbox", tx("wb.figUnreadMsgs", "未读消息"), convs.reduce((sum, conv) => sum + conv.unread, 0));
      if (timers) {
        const next = timers.filter((timer) => timer.enabled && !timer.paused).map((timer) => Date.parse(timer.next_run))
          .filter((at) => at >= Date.now()).sort((a, b) => a - b);
        add("auto:timers", tx("wb.figTimersLeft", "今天还有"), next.filter((at) => at >= from && at < end).length);
        add("auto:timers", tx("wb.figTimersOn", "启用中"), timers.filter((timer) => timer.enabled && !timer.paused).length);
        if (next[0] < end) {
          add("auto:timers", tx("wb.figTimersNext", "下一项"), nextTimerTime(next[0]));
        }
      }
      if (Array.isArray(memory?.files)) {
        add("auto:memory", tx("wb.figNotes", "笔记"), memory.files.filter((file) => file.name.startsWith("notes/")).length);
        if (Date.parse(memory.last_dream) > 0) add("auto:memory", tx("wb.figDreamt", "上次整理"), window.duomuWorkbenchReading.ago(memory.last_dream));
      }
      if (machines?.length) {
        add("devices:machines", tx("wb.figOnline", "在线"), online + "/" + machines.length, online < machines.length ? { tone: "warn" } : {});
        const working = state.workers?.filter((worker) => !worker.ended && running.has(worker.status)).length;
        if (Number.isFinite(working)) add("devices:machines", tx("wb.figRunning", "正在处理"), working);
      }
      return out;
    }

    function project(cfg, state = snapshot?.() || {}) {
      const now = Date.now();
      const [from, end] = dayBounds(now);
      const onDay = (at) => { const ms = Date.parse(at); return ms >= from && ms < end; };
      const timers = Array.isArray(state.timers) ? state.timers : loadedTimers;
      const unread = inboxUnread(state.inbox);
      const fetchedMachines = state.machines?.filter((machine) => typeof machine.online === "boolean");
      const online = fetchedMachines?.filter((machine) => machine.online).length;
      const { markOf, isLater } = window.duomuWorkbenchSnooze;
      const pending = state.pending?.filter((p) => !isLater(markOf(state.triageReview, p.id, !!p.require_choice), now)).length;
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
      const readings = Object.create(null); // metrics, plus a line for each one still missing
      const waiting = (module) => {
        const missing = (label, state) => state === "ready" ? [] : [{ label, wait: state || "loading" }];
        if (module.kind === "link" && module.url === "auto:inbox") return missing(tx("wb.readoutUnread", "未读会话"), loads.inbox);
        if (module.kind === "link" && module.url === "auto:timers") return missing(tx("wb.readoutTimers", "今日定时"), loads.timers);
        if (!readableView(module)) return [];
        return missing(globalThis.DuomuI18n?.localizeWbModuleTitle?.(module) || module.title, nativeLoads.get(module.id));
      };

      let inboxPlaced = false;
      for (const module of cfg?.modules || []) {
        const group = groupIDs.has(module.group) ? module.group : groups[0]?.id;
        const known = module.kind === "link" && Object.hasOwn(builtin, module.url) && builtin[module.url];
        const readouts = known ? [known] : readableView(module) && nativeViews.has(module.id)
          ? nativeReadouts(nativeViews.get(module.id), module.id) : [];
        const lines = readouts.length ? readouts : waiting(module);
        if (!lines.length) continue;
        if (readouts.length) {
          moduleMetrics[module.id] = readouts.find((row) => row.tone === "warn" || row.tone === "bad") ||
            readouts.find((row) => row.kind === "metric") || readouts[0];
        }
        if (!group) continue;
        if (module.url === "auto:inbox" && module.kind === "link") {
          if (inboxPlaced) continue;
          inboxPlaced = true;
        }
        if (module.kind === "link") {
          if (!shortcuts.has(group)) shortcuts.set(group, new Set());
          const seen = shortcuts.get(group);
          if (seen.has(module.url)) continue;
          seen.add(module.url);
        }
        if (readouts.length) (metrics[group] ||= []).push(...readouts);
        (readings[group] ||= []).push(...lines);
      }

      const summaries = { ...moduleSummaries.feed, ...moduleSummaries.extension };
      for (const m of cfg?.modules || []) {
        if (m.open_web_id && !summaries[m.id] && moduleSummaries.extension?.[m.open_web_id]) {
          summaries[m.id] = moduleSummaries.extension[m.open_web_id];
        }
      }
      const summaryWaits = Object.create(null);
      for (const [id, sources] of summarySources(cfg)) {
        if (summaries[id]?.text || summaries[id]?.metrics?.length || summaries[id]?.metric) continue;
        const states = sources.map((source) => loads[source] || "loading");
        summaryWaits[id] = states.find((state) => state === "loading") || states.find((state) => state === "error") || "none";
      }
      const moduleViews = Object.create(null);
      for (const [id, view] of nativeViews.entries()) moduleViews[id] = view;
      return {
        linkFigures: linkFigures(state, timers, { from, end, online, machines: fetchedMachines }),
        metrics, moduleMetrics, moduleSummaries: summaries, moduleViews, timers, readings, summaryWaits,
        collie: { pending, running: state.workers?.filter((worker) => !worker.ended && running.has(worker.status)).length,
          context: Number.isFinite(state.router?.context) ? state.router.context : undefined, href: duomuMainRoute.home },
        inbox: { unread },
      };
    }

    async function source(name, request) {
      try {
        const data = await load(name);
        if (active !== request) return;
        if (name === "inbox") loadedUnread = unreadCount(data);
        else if (Array.isArray(data?.timers)) loadedTimers = data.timers;
        loads[name] = "ready";
        // A changed inbox has redrawn Today already, whoever read it (refreshInboxCount).
        if (name !== "inbox" || !isToday(home) || !Number.isFinite(loadedUnread)) onChange?.();
      } catch (err) {
        if (active !== request) return;
        console.warn("读取工作台读数失败", name, err);
        if (loads[name]) return;
        loads[name] = "error";
        onChange?.();
      }
    }

    // The overview's notes count: the list is long, so not on every poll.
    async function loadMemory(request, force) {
      if (!force && Date.now() - memoryAt < MEMORY_MS) return;
      try {
        const data = await load("memory");
        if (active !== request) return;
        memory = data;
        memoryAt = Date.now();
        onChange?.();
      } catch (err) {
        if (active === request) console.warn("读取笔记数失败", err);
      }
    }

    async function loadHomeSummaries(source, request) {
      let summaries;
      try {
        ({ summaries } = await api("/api/wb/home-summaries?source=" + source, { signal: request.controller.signal }));
      } catch (err) {
        if (active === request) console.warn("读取工作台首页摘要失败", err);
      }
      if (active !== request) return;
      const state = summaries ? "ready" : "error", settled = loads[source] === state;
      loads[source] = state;
      summaries ??= {};
      const previous = moduleSummaries[source] || {};
      const entries = Object.entries(summaries);
      const sameMetric = (a, b) => (a?.label || "") === (b?.label || "") &&
        (a?.value || "") === (b?.value || "") && (a?.date || "") === (b?.date || "") &&
        (a?.reading || "") === (b?.reading || "") && (a?.time_zone || "") === (b?.time_zone || "");
      const sameMetrics = (a, b) => {
        const la = a?.metrics?.length ? a.metrics : a?.metric ? [a.metric] : [];
        const lb = b?.metrics?.length ? b.metrics : b?.metric ? [b.metric] : [];
        return la.length === lb.length && la.every((m, i) => sameMetric(m, lb[i]));
      };
      const sameSummary = (a, b) => a?.text === b?.text && !!a?.empty === !!b?.empty &&
        (a?.state || "") === (b?.state || "") && (a?.time_zone || "") === (b?.time_zone || "") && sameMetrics(a, b);
      if (settled && entries.length === Object.keys(previous).length && entries.every(([id, summary]) =>
        sameSummary(previous[id], summary))) return;
      moduleSummaries[source] = summaries;
      onChange?.();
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

    function keepNative(id, data) {
      const ready = data?.state === "ready";
      nativeLoads.set(id, ready ? "ready" : "error");
      if (ready) {
        nativeViews.set(id, data.view);
      } else {
        nativeViews.delete(id);
      }
    }

    async function queue(pending, request) {
      while (active === request && pending.length) {
        const id = pending.shift();
        try {
          const data = await api("/api/wb/" + encodeURIComponent(id) + "/render", { signal: request.controller.signal });
          if (active === request) {
            keepNative(id, data);
          }
        } catch (err) {
          if (active === request) { keepNative(id); console.warn("读取模块读数失败", err); }
        }
      }
    }

    function open(cfg, showHomeSummaries = false, opts = {}) {
      if (!cfg) return Promise.resolve();
      config = cfg;
      home = showHomeSummaries;
      const today = isToday(home);
      if (!home) { moduleSummaries = {}; delete loads.extension; delete loads.feed; }
      if (!today) workerProgress = {};
      if (poll == null) poll = setInterval(() => { if (!document.hidden) open(config, home); }, FRESH_MS);
      const ids = [...new Set((cfg.modules || []).filter(readableView).map((module) => module.id))];
      const key = JSON.stringify([home, today, ...ids.sort()]);
      const now = Date.now();
      if (!opts.force && active?.key === key && now - active.started < FRESH_MS) return Promise.resolve();
      active?.controller.abort();
      for (const id of nativeViews.keys()) if (!ids.includes(id)) nativeViews.delete(id);
      for (const id of nativeLoads.keys()) if (!ids.includes(id)) nativeLoads.delete(id);
      const request = active = { key, started: now, controller: new AbortController() };
      const tasks = [];
      if (load) {
        tasks.push(source("inbox", request));
        tasks.push(source("timers", request));
        if (!today && cfg.modules?.some((module) => module.url === "auto:memory")) tasks.push(loadMemory(request, opts.force));
      }
      if (home) {
        tasks.push(loadHomeSummaries("extension", request));
        tasks.push(loadHomeSummaries("feed", request));
      }
      if (today) tasks.push(loadWorkerProgress(request));
      if (ids.length) {
        const pending = [...ids];
        tasks.push(Promise.all(Array.from({ length: Math.min(CONCURRENCY, ids.length) }, () => queue(pending, request)))
          .then(() => { if (active === request) onChange?.(); }));
      }
      return Promise.allSettled(tasks);
    }

    // Stops the requests but keeps the numbers a parked page shows.
    function pause() {
      clearInterval(poll);
      poll = undefined;
      active?.controller.abort();
      active = null;
    }

    function close() {
      clearInterval(poll);
      poll = config = undefined;
      active?.controller.abort();
      active = null;
      nativeViews.clear();
      nativeLoads.clear();
      loads = {};
      loadedUnread = loadedTimers = memory = undefined;
      memoryAt = 0;
      moduleSummaries = {};
      workerProgress = {};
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
        keepNative(id, data);
        onChange?.();
      } catch (err) {
        if (active === req) console.warn("刷新模块读数失败", id, err);
      }
    }

    return { open, pause, close, project, inboxUnread, refreshTimers, refreshAll, refreshModule, workerProgress: () => workerProgress };
  }

  window.duomuWorkbenchReadouts = { mount };
})();
