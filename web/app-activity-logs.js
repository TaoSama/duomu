duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get eventsSegHTML() { return activityLogsSegHTML; },
    get activityLogsOpen() { return activityLogsOpen; },
    get activityLogsLoad() { return activityLogsLoad; },
    get activityLogsDraw() { return activityLogsDraw; },
    get activityLogsParseRoute() { return activityLogsParseRoute; },
    get activityLogsApplyRoute() { return activityLogsApplyRoute; },
    get activityLogsVersionChanged() { return activityLogsVersionChanged; },
  };

  const activityLogState = {
    cat: "all", machine: "", q: "", days: 30, items: [], counts: { all: 0, alert: 0, saved: 0, auto: 0 },
    machines: [], next: "", open: new Set(), loaded: false, loading: false, error: "",
    generation: 0, controller: null, searchTimer: null, composing: false, windowExpanded: false,
  };
  const activityLogT = (key, zh, vars) => (0, shared.tx)(key, zh, vars);
  const activityLogEsc = (value) => (0, shared.esc)(value);
  const activityLogKinds = ["extension", "res_warn", "res_crit", "res_ok", "worker_rss", "node_offline", "node_reconnect",
    "small_model_fail", "small_model_ok", "small_model_failover", "small_model_failover_ok", "small_model_tunnel", "small_model_tunnel_ok",
    "quiet_ask", "auto_approve", "auto_trust", "auto_skip", "silent_ack", "task_done", "worker_gc",
    "worker_resume", "worker_compact", "auto_archive", "kb_group_search"];

  function activityLogsSegHTML() {
    return `<div class="events-seg-row"><div class="seg events-seg">${[
      ["events", activityLogT("auto.segEvents", "事件")],
      ["threads", activityLogT("auto.segThreads", "线程")],
      ["logs", activityLogT("auto.segLogs", "日志记录")],
    ].map(([key, label]) => `<button type="button" data-events-sub="${key}" class="${shared.eventsSub === key ? "on" : ""}">${activityLogEsc(label)}</button>`).join("")}</div>
      ${shared.eventsSub === "logs" ? `<a class="seg-link" href="#/devices/stats">${activityLogEsc(activityLogT("log.statsLink", "聚合统计：设备 → 统计"))}${shared.ico("arrow-up-right")}</a>` : ""}</div>`;
  }

  function activityLogsIsOpen() {
    return shared.view === "auto" && shared.autoTab === "events" && shared.eventsSub === "logs";
  }

  function activityLogsParseRoute(id) {
    if (typeof id !== "string") return null;
    const match = /^events\/(events|threads|logs)(?:\?(.*))?$/.exec(id);
    if (!match) return null;
    const params = new URLSearchParams(match[2] || "");
    const cat = params.get("cat") || "all";
    const days = Number(params.get("days") || 30);
    return {
      sub: match[1], cat: ["all", "alert", "saved", "auto"].includes(cat) ? cat : "all",
      machine: params.get("machine") || "", q: params.get("q") || "", days: [7, 30].includes(days) ? days : 30,
    };
  }

  function activityLogsApplyRoute(route) {
    if (!route) return false;
    const before = JSON.stringify([shared.eventsSub, activityLogState.cat, activityLogState.machine, activityLogState.q, activityLogState.days]);
    shared.eventsSub = route.sub;
    shared.store.set("eventsSub", route.sub);
    if (route.sub === "logs") {
      Object.assign(activityLogState, { cat: route.cat, machine: route.machine, q: route.q, days: route.days });
      activityLogsInvalidate();
    }
    const after = JSON.stringify([shared.eventsSub, activityLogState.cat, activityLogState.machine, activityLogState.q, activityLogState.days]);
    return before !== after;
  }

  function activityLogsSyncHash() {
    if (!activityLogsIsOpen()) return;
    const params = new URLSearchParams();
    if (activityLogState.cat !== "all") params.set("cat", activityLogState.cat);
    if (activityLogState.machine) params.set("machine", activityLogState.machine);
    if (activityLogState.q) params.set("q", activityLogState.q);
    if (activityLogState.days !== 30) params.set("days", String(activityLogState.days));
    const suffix = params.toString();
    (0, shared.replaceHash)("#/auto/events/logs" + (suffix ? "?" + suffix : ""));
  }

  function activityLogsInvalidate() {
    activityLogState.generation++;
    activityLogState.controller?.abort();
    activityLogState.controller = null;
    activityLogState.loading = true;
    activityLogState.error = "";
    activityLogState.next = "";
    activityLogState.windowExpanded = false;
  }

  function activityLogsOpen(restore = null) {
    activityLogsDraw(restore);
    return activityLogsLoad();
  }

  async function activityLogsLoad(more = false) {
    if (!activityLogsIsOpen() || activityLogState.composing) return;
    activityLogState.controller?.abort();
    const controller = new AbortController();
    activityLogState.controller = controller;
    const generation = ++activityLogState.generation;
    const params = new URLSearchParams({ cat: activityLogState.cat, limit: "50", days: String(activityLogState.days) });
    if (activityLogState.machine) params.set("machine", activityLogState.machine);
    if (activityLogState.q) params.set("q", activityLogState.q);
    if (more && activityLogState.next) params.set("before", activityLogState.next);
    activityLogState.loading = true;
    try {
      const page = await (0, shared.api)("/api/super/activity-logs?" + params, { signal: controller.signal });
      if (generation !== activityLogState.generation || !activityLogsIsOpen()) return;
      const incoming = Array.isArray(page.items) ? page.items : [];
      const previous = activityLogState.items;
      const preserveWindow = !more && activityLogState.windowExpanded;
      if (more) {
        const seen = new Set(previous.map((item) => item.id));
        activityLogState.items = [...previous, ...incoming.filter((item) => !seen.has(item.id))];
        activityLogState.windowExpanded = true;
        activityLogState.next = page.next_before || "";
      } else if (preserveWindow) {
        const fresh = new Set(incoming.map((item) => item.id));
        activityLogState.items = [...incoming, ...previous.filter((item) => !fresh.has(item.id))];
      } else {
        activityLogState.items = incoming;
        activityLogState.next = page.next_before || "";
      }
      activityLogState.counts = { all: 0, alert: 0, saved: 0, auto: 0, ...(page.counts || {}) };
      activityLogState.machines = Array.isArray(page.machines) ? page.machines : [];
      activityLogState.loaded = true;
      activityLogState.loading = false;
      activityLogState.error = "";
      activityLogsDraw();
    } catch (err) {
      if (generation !== activityLogState.generation || err.name === "AbortError") return;
      activityLogState.loading = false;
      activityLogState.error = err.message;
      activityLogsDraw();
    } finally {
      if (generation === activityLogState.generation) activityLogState.controller = null;
    }
  }

  function activityLogsVersionChanged() {
    if (activityLogsIsOpen() && !activityLogState.composing) activityLogsLoad();
  }

  function activityLogMachineOptions() {
    const seen = new Set(), loggedMachines = new Set(activityLogState.machines);
    const rows = [];
    for (const machine of shared.state.machines || []) {
      const id = machine.local ? "hub" : machine.id;
      if (seen.has(id)) continue;
      seen.add(id);
      rows.push({ ...machine, id });
    }
    for (const id of activityLogState.machines) {
      if (!id || seen.has(id)) continue;
      seen.add(id);
      rows.push({ id, name: id, online: false });
    }
    const choices = window.duomuMachines.choices(rows, {
      keep: activityLogState.machine,
      isUp: (machine) => !!(machine.local || machine.online || loggedMachines.has(machine.id)),
    });
    return `<option value="">${activityLogEsc(activityLogT("log.allMachines", "全部电脑"))}</option>` + window.duomuMachines.options(choices, { cur: activityLogState.machine });
  }

  function activityLogKindLabel(kind) {
    if (!activityLogKinds.includes(kind)) return kind || activityLogT("log.kind.unknown", "自动记录");
    return activityLogT("log.kind." + kind, kind);
  }

  function activityLogDayLabel(day, now) {
    const date = new Date(day);
    if (date.toDateString() === now.toDateString()) return activityLogT("common.today", "今天");
    const yesterday = new Date(now);
    yesterday.setDate(now.getDate() - 1);
    if (date.toDateString() === yesterday.toDateString()) return activityLogT("common.yesterday", "昨天");
    return (0, shared.calendarDate)(date, now);
  }

  function activityLogSessionHTML(item, link = false) {
    if (!item.session || item.session === "chat:main") return "";
    const label = globalThis.duomuActor ? globalThis.duomuActor.display(item.session) : (/^(?:collie|router|duomu)$/i.test(String(item.session).trim()) ? "Duomu" : String(item.session).trim());
    const worker = shared.sup.workers.find((w) => w.name === item.session);
    const href = link && worker ? (0, shared.workerHref)(worker) : "";
    return href ? `<a class="mono" href="${activityLogEsc(href)}">${activityLogEsc(label)}</a>` : `<span class="mono">${activityLogEsc(label)}</span>`;
  }

  function activityLogTunnelStats(item, detail) {
    const span = String(detail.time_span || "").trim();
    if (item.kind === "small_model_tunnel_ok") {
      const n = Number(detail.recovery_successes || 0);
      if (n > 0) {
        const fails = Number(detail.incident_fail_count || 0);
        if (fails > 0 && span) {
          return activityLogT("log.tunnel.statsRecoveredPrev", "已连续成功 {n} 次（此前共失败 {fails} 次，{span}）", { n, fails, span });
        }
        return activityLogT("log.tunnel.statsRecovered", "已连续成功 {n} 次", { n });
      }
      return "";
    }
    if (detail.by_streak === "true") {
      const n = Number(detail.consecutive_failures || 0);
      const total = Number(detail.incident_fail_count || 0);
      if (n > 0) {
        if (total > n && span) {
          return activityLogT("log.tunnel.statsStreakTotal", "连续失败 {n} 次（累计 {total} 次，{span}）", { n, total, span });
        }
        if (span) {
          return activityLogT("log.tunnel.statsStreak", "连续失败 {n} 次（{span}）", { n, span });
        }
        return activityLogT("log.tunnel.statsStreakNoSpan", "连续失败 {n} 次", { n });
      }
    } else if (detail.by_streak === "false") {
      const fails = Number(detail.window_fails || 0);
      const total = Number(detail.window_total || 0);
      if (total > 0) {
        const pct = Math.round((fails * 100) / total);
        if (span) {
          return activityLogT("log.tunnel.statsWindow", "近 10 分钟失败 {fails}/{total} 次（{pct}%，{span}）", { fails, total, pct, span });
        }
        return activityLogT("log.tunnel.statsWindowNoSpan", "近 10 分钟失败 {fails}/{total} 次（{pct}%）", { fails, total, pct });
      }
    }
    return "";
  }

  function activityLogDisplayFields(item) {
    const detail = item.detail || {};
    const raw = {
      summary: item.summary || "",
      surfaced: item.surfaced || "",
      source: detail.source || "",
      action: detail.action || "",
      basis: detail.basis || "",
    };
    if (item.kind === "extension") {
      const i18n = globalThis.DuomuI18n;
      return {
        summary: i18n?.extensionSummary?.(raw.summary, detail.extension_id) ?? raw.summary,
        basis: i18n?.extensionReason?.(detail.reason) ?? detail.reason,
        surfaced: activityLogT("log.webOnly", "仅在网页显示"),
      };
    }
    if (item.kind !== "small_model_tunnel" && item.kind !== "small_model_tunnel_ok") return raw;
    if (globalThis.DuomuI18n?.getLang?.() !== "en") return raw;

    const localize = (text) => globalThis.DuomuI18n?.localizeAlertText?.(text) ?? String(text ?? "");
    const machine = String(detail.machine_label || item.machine || "").trim();
    const stats = activityLogTunnelStats(item, detail);
    const usage = detail.usage ? localize(detail.usage) : "";
    const isRecovery = item.kind === "small_model_tunnel_ok";

    let summary = raw.summary ? localize(raw.summary) : "";
    if (machine) {
      if (stats) {
        summary = isRecovery
          ? activityLogT("log.tunnel.okSummary", "节点隧道已恢复：{machine}（{stats}）", { machine, stats })
          : activityLogT("log.tunnel.failSummary", "节点隧道异常（小模型调用受影响）：{machine}（{stats}）", { machine, stats });
      } else if (!raw.summary) {
        summary = isRecovery
          ? activityLogT("log.tunnel.okSummaryShort", "节点隧道已恢复：{machine}", { machine })
          : activityLogT("log.tunnel.failSummaryShort", "节点隧道异常（小模型调用受影响）：{machine}", { machine });
      }
    }

    const source = raw.source
      ? (raw.source === "小模型节点隧道监测" ? activityLogT("log.tunnel.source", raw.source) : localize(raw.source))
      : "";
    let action = raw.action ? localize(raw.action) : "";
    if (isRecovery && raw.action === "节点隧道已恢复正常调用") {
      action = activityLogT("log.tunnel.okAction", raw.action);
    } else if (!isRecovery && machine && detail.machine_label) {
      action = activityLogT("log.tunnel.failAction", "检查节点 {machine} 的网络连接与运行状态，无需更换模型", { machine });
    }

    let basis = raw.basis ? localize(raw.basis) : "";
    if (stats && usage) {
      basis = activityLogT("log.tunnel.basis", "{stats}；使用方：{usage}", { stats, usage });
    } else if (stats && !raw.basis) {
      basis = stats;
    }

    let surfaced = raw.surfaced ? localize(raw.surfaced) : "";
    if (raw.surfaced === "已升级提示主会话状态条并推送") {
      surfaced = activityLogT("log.tunnel.failSurfaced", raw.surfaced);
    } else if (raw.surfaced === "主会话状态条已自动收起并推送恢复") {
      surfaced = activityLogT("log.tunnel.okSurfaced", raw.surfaced);
    }

    return { summary, surfaced, source, action, basis };
  }

  function activityLogRowHTML(item, now) {
    const open = activityLogState.open.has(item.id);
    const severity = item.severity === "danger" ? "failed" : item.severity === "warn" ? "candidate" : item.severity || "";
    const detail = item.detail || {};
    const fields = activityLogDisplayFields(item);
    const day = new Date(item.at).toDateString();
    const sessionLink = open ? activityLogSessionHTML(item, true) : "";
    return `<li class="log-row${open ? " open" : ""}" data-log-id="${activityLogEsc(item.id)}">
      <span class="badge ${severity}">${activityLogEsc(activityLogKindLabel(item.kind))}</span>
      <button type="button" class="log-toggle" data-log-toggle="${activityLogEsc(item.id)}" aria-expanded="${open}" aria-controls="log-detail-${activityLogEsc(item.id)}">
        <span class="log-summary">${activityLogEsc(fields.summary)}</span>
        <span class="log-sub">${item.machine ? `<span class="m-tag">${activityLogEsc(item.machine)}</span>` : ""}${activityLogSessionHTML(item)}
          ${item.merged_count > 1 ? `<span class="merged-n">${activityLogEsc(activityLogT("log.merged", "已折叠 {n} 次", { n: item.merged_count }))}</span>` : ""}
          <span>${activityLogEsc(fields.surfaced)}</span></span>
      </button>
      <span class="log-end"><span>${activityLogEsc((0, shared.hhmm)(item.at))}</span>${shared.ico("chevron-down", "log-chev")}</span>
      ${open ? `<div class="log-detail" id="log-detail-${activityLogEsc(item.id)}">
        <div class="log-kv">${[["source", "来源"], ["action", "处理动作"], ["basis", "记录依据"]].map(([key, label]) => fields[key] ? `<div class="log-kv-item"><span class="log-kv-k">${activityLogEsc(activityLogT("log." + key, label))}</span><span class="log-kv-v">${activityLogEsc(fields[key])}</span></div>` : "").join("")}
          <div class="log-kv-item"><span class="log-kv-k">${activityLogEsc(activityLogT("log.route", "主会话路由"))}</span><span class="log-kv-v">${activityLogEsc(fields.surfaced)}</span></div></div>
        ${detail.raw ? `<pre class="log-raw">${activityLogEsc(detail.raw)}</pre>` : ""}
        <div class="log-detail-foot"><span class="mono">${activityLogEsc(item.id)} · ${activityLogEsc((0, shared.fullTime)(item.at))}</span>
          <span>${sessionLink ? sessionLink + " · " : ""}${activityLogEsc(activityLogDayLabel(day, now))}</span></div>
      </div>` : ""}
    </li>`;
  }

  function activityLogListHTML() {
    if (!activityLogState.items.length) {
      if (!activityLogState.loaded && activityLogState.loading) return `<div class="empty-row" aria-busy="true">${activityLogEsc(activityLogT("auto.loading", "正在读取…"))}</div>`;
      return `<div class="empty-row">${shared.ico("inbox")}<div>${activityLogEsc(activityLogT("log.empty", "没有匹配的日志记录"))}</div><button type="button" class="btn small ghost" data-log-reset>${activityLogEsc(activityLogT("log.reset", "重置筛选"))}</button></div>`;
    }
    const now = new Date(), parts = [], dayCounts = new Map();
    for (const item of activityLogState.items) {
      const day = new Date(item.at).toDateString();
      dayCounts.set(day, (dayCounts.get(day) || 0) + 1);
    }
    let day = "";
    for (const item of activityLogState.items) {
      const itemDay = new Date(item.at).toDateString();
      if (itemDay !== day) {
        day = itemDay;
        parts.push(`<li class="log-day-h"><span>${activityLogEsc(activityLogDayLabel(day, now))}</span><span>${activityLogEsc(activityLogT("log.dayCount", "{n} 条", { n: dayCounts.get(day) }))}</span></li>`);
      }
      parts.push(activityLogRowHTML(item, now));
    }
    return `<ul class="rows">${parts.join("")}</ul>${activityLogState.next ? `<button type="button" class="btn small ghost log-more" data-log-more${activityLogState.loading ? " aria-busy=\"true\"" : ""}>${activityLogEsc(activityLogT("log.more", "加载更早"))}</button>` : ""}`;
  }

  function activityLogsDraw(restore = null) {
    const body = (0, shared.$)("#auto-body");
    const signature = JSON.stringify([
      activityLogState.cat, activityLogState.machine, activityLogState.q, activityLogState.days,
      activityLogState.items, activityLogState.counts, activityLogState.machines, activityLogState.next,
      [...activityLogState.open].sort(), activityLogState.loaded, activityLogState.loading, activityLogState.error,
      shared.state.machines, shared.sup.workers, globalThis.DuomuI18n?.getLang?.() || "zh", new Date().toDateString(),
    ]);
    if (body._sig === signature) {
      if (restore) (0, shared.restoreSimpleScroll)(body, restore);
      return;
    }
    const restoreView = globalThis.duomuViewState?.captureViewState(body, {
      focusAttrs: [
        "data-log-search", "data-events-sub", "data-log-cat", "data-log-machine", "data-log-more", "data-log-reset",
        (el) => {
          const id = el.closest?.("[data-log-id]")?.dataset.logId;
          if (!id) return "";
          const href = el.matches?.("a[href]") ? el.getAttribute("href") : "";
          return href ? `[data-log-id="${CSS.escape(id)}"] a[href="${CSS.escape(href)}"]` : `[data-log-toggle="${CSS.escape(id)}"]`;
        },
      ],
      preserveSelection: true,
    });
    const cats = [["all", "scroll-text", "全部"], ["alert", "triangle-alert", "机器报警"], ["saved", "shield-check", "节省时间"], ["auto", "cpu", "其他自动记录"]];
    body.innerHTML = activityLogsSegHTML() + `<p class="panel-intro">${activityLogEsc(activityLogT("log.intro", "机器报警、Duomu 帮你省下的确认与打扰，以及不需要 Duomu 处理的自动记录，都安静留在这里，不打断主会话。点击任意一行可展开原始依据。"))}</p>
      <div class="log-bar"><div class="log-chips" role="group" aria-label="${activityLogEsc(activityLogT("log.categories", "记录分类"))}">${cats.map(([id, icon, label]) => `<button type="button" class="log-chip${activityLogState.cat === id ? " on" : ""}" data-log-cat="${id}" aria-pressed="${activityLogState.cat === id}">${shared.ico(icon)}<span>${activityLogEsc(activityLogT("log.cat." + id, label))}</span>${activityLogState.counts[id] > 0 ? `<span class="chip-n">${activityLogState.counts[id]}</span>` : ""}</button>`).join("")}</div>
        <div class="log-controls"><div class="log-machine-wrap"><select class="log-machine" aria-label="${activityLogEsc(activityLogT("log.machineFilter", "按电脑筛选"))}" data-log-machine>${activityLogMachineOptions()}</select></div>
          <div class="log-search-wrap input-group">${shared.ico("search")}<input type="search" value="${activityLogEsc(activityLogState.q)}" placeholder="${activityLogEsc(activityLogT("log.searchPh", "搜索电脑、会话或内容…"))}" aria-label="${activityLogEsc(activityLogT("log.searchAria", "搜索日志记录"))}" data-log-search>
            ${activityLogState.q ? `<button type="button" class="log-search-clear" aria-label="${activityLogEsc(activityLogT("log.clearSearch", "清空搜索"))}" data-log-clear>${shared.ico("x")}</button>` : ""}</div></div></div>
      ${activityLogState.error ? `<p class="ext-warn bad" role="alert">${activityLogEsc(activityLogState.error)}</p>` : ""}
      <div class="card${activityLogState.loading && activityLogState.loaded ? " log-refreshing" : ""}">${activityLogListHTML()}</div>`;
    body._sig = signature;
    if (restore) (0, shared.restoreSimpleScroll)(body, restore);
    restoreView?.();
  }

  const activityLogBody = (0, shared.$)("#auto-body");
  activityLogBody.addEventListener("click", (event) => {
    if (event.target.closest("a")) return;
    const cat = event.target.closest("[data-log-cat]");
    if (cat) { activityLogState.cat = cat.dataset.logCat; activityLogsSyncHash(); activityLogsInvalidate(); activityLogsDraw(); activityLogsLoad(); return; }
    const toggle = event.target.closest("[data-log-toggle]");
    if (toggle) {
      const id = toggle.dataset.logToggle;
      const opening = !activityLogState.open.has(id);
      if (opening) activityLogState.open.add(id); else activityLogState.open.delete(id);
      activityLogsDraw();
      // An expanded row links to its session worker; if that worker is only a
      // compact-index placeholder, fetch its full record so the link can resolve.
      if (opening) {
        const item = activityLogState.items.find((it) => it.id === id);
        const worker = item?.session && shared.sup.workers.find((w) => w.name === item.session);
        if (worker?.ended_index && typeof shared.hydrateWorker === "function") {
          void shared.hydrateWorker(item.session)
            .then(() => activityLogsDraw())
            .catch((err) => { shared.toast?.(err.message, "attn"); });
        }
      }
      return;
    }
    if (event.target.closest("[data-log-clear]")) {
      activityLogState.q = ""; activityLogsSyncHash(); activityLogsInvalidate(); activityLogsDraw(); activityLogsLoad();
      activityLogBody.querySelector("[data-log-search]")?.focus({ preventScroll: true });
      return;
    }
    if (event.target.closest("[data-log-reset]")) {
      Object.assign(activityLogState, { cat: "all", machine: "", q: "", days: 30 });
      activityLogsSyncHash(); activityLogsInvalidate(); activityLogsDraw(); activityLogsLoad(); return;
    }
    if (event.target.closest("[data-log-more]")) { activityLogsLoad(true); return; }
    const row = event.target.closest("[data-log-id]");
    if (row && !event.target.closest("button,a,input,select")) row.querySelector("[data-log-toggle]")?.click();
  });
  activityLogBody.addEventListener("input", (event) => {
    if (!event.target.matches("[data-log-search]")) return;
    activityLogState.q = event.target.value;
    activityLogsSyncHash(); activityLogsInvalidate();
    clearTimeout(activityLogState.searchTimer);
    activityLogState.searchTimer = setTimeout(() => { if (!activityLogState.composing) activityLogsLoad(); }, 200);
  });
  activityLogBody.addEventListener("change", (event) => {
    if (!event.target.matches("[data-log-machine]")) return;
    activityLogState.machine = event.target.value;
    activityLogsSyncHash(); activityLogsInvalidate(); activityLogsDraw(); activityLogsLoad();
  });
  activityLogBody.addEventListener("compositionstart", (event) => { if (event.target.matches("[data-log-search]")) activityLogState.composing = true; });
  activityLogBody.addEventListener("compositionend", (event) => {
    if (!event.target.matches("[data-log-search]")) return;
    activityLogState.composing = false;
    activityLogState.q = event.target.value;
    activityLogsSyncHash(); activityLogsLoad();
  });
  globalThis.DuomuI18n?.onChange?.(() => {
    if (activityLogsIsOpen()) activityLogsDraw();
  });
});
