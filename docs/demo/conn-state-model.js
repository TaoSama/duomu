/* Pure fleet connection-state & Variant A rollout model (shared by UI + Node tests). */
(() => {
  "use strict";

  // Final selected footer connection status style (#t92067 / #t92077):
  //   "split-count"  — explicitly split steady online vs restarting/updating count (amber transit suffix)
  //   "yellow-total" — keep active total, turn dot & text amber
  const FOOTER_CONN_STYLE = "split-count";

  const CONN_STATES = new Set(["online", "restarting", "reconnecting", "offline"]);

  function normalizeConnState(item) {
    const raw = typeof item?.conn_state === "string" ? item.conn_state.trim().toLowerCase() : "";
    if (CONN_STATES.has(raw)) return raw;
    return item?.online ? "online" : "offline";
  }

  function shortVerTag(ver) {
    const s = String(ver || "").trim();
    const parts = s.split(".");
    return parts.length >= 2 ? "." + parts[parts.length - 1] : s;
  }

  // Single render function for sidebar footer connection text (Option 2 split-count default).
  function splitTransitLabel(fullStr) {
    const idx = fullStr.indexOf("·");
    if (idx < 0) return { prefix: fullStr, transit: "" };
    return { prefix: fullStr.slice(0, idx), transit: fullStr.slice(idx) };
  }

  function formatFooterConnText(summary, style, t) {
    const mode = style || FOOTER_CONN_STYLE;
    const { total, steady, transit, activeTotal, category } = summary;
    const tr = (key, vars, fb) => (typeof t === "function" ? t(key, vars, fb) : fb);

    if (mode === "split-count" && transit > 0) {
      let full, short;
      if (category === "updating") {
        full = tr("side.splitUpdate", { on: steady, total, n: transit }, `${steady}/${total} 在线 · ${transit} 更新中`);
        short = tr("side.splitUpdateShort", { on: steady, total, n: transit }, `${steady}/${total} · ${transit} 更新`);
      } else if (category === "restarting") {
        full = tr("side.splitRestart", { on: steady, total, n: transit }, `${steady}/${total} 在线 · ${transit} 重启中`);
        short = tr("side.splitRestartShort", { on: steady, total, n: transit }, `${steady}/${total} · ${transit} 重启`);
      } else if (category === "reconnecting") {
        full = tr("side.splitReconnect", { on: steady, total, n: transit }, `${steady}/${total} 在线 · ${transit} 重连中`);
        short = tr("side.splitReconnectShort", { on: steady, total, n: transit }, `${steady}/${total} · ${transit} 重连`);
      } else {
        full = tr("side.splitMixed", { on: steady, total, n: transit }, `${steady}/${total} 在线 · ${transit} 过渡中`);
        short = tr("side.splitMixedShort", { on: steady, total, n: transit }, `${steady}/${total} · ${transit} 过渡`);
      }
      return {
        isSplit: true,
        full,
        short,
        fullParts: splitTransitLabel(full),
        shortParts: splitTransitLabel(short),
      };
    }

    const full = tr("side.onlineComputers", { online: activeTotal, total }, `${activeTotal}/${total} 台电脑在线`);
    const short = tr("side.onlineShort", { online: activeTotal, total }, `${activeTotal}/${total} 在线`);
    return {
      isSplit: false,
      full,
      short,
      fullParts: { prefix: full, transit: "" },
      shortParts: { prefix: short, transit: "" },
    };
  }

  // Single source of truth shared by machine rows, popover header, and sidebar footer.
  function summarizeFleetConn(items, { style = FOOTER_CONN_STYLE, t } = {}) {
    const list = Array.isArray(items) ? items : [];
    const total = list.length;
    let steady = 0;
    let updating = 0;
    let restarting = 0;
    let reconnecting = 0;
    let offline = 0;

    for (const item of list) {
      const st = item?.effectiveState || normalizeConnState(item);
      if (st === "updating") updating++;
      else if (st === "restarting") restarting++;
      else if (st === "reconnecting") reconnecting++;
      else if (st === "offline") offline++;
      else steady++;
    }

    const transit = updating + restarting + reconnecting;
    const activeTotal = steady + transit;
    const kinds = [
      updating > 0 ? "updating" : "",
      restarting > 0 ? "restarting" : "",
      reconnecting > 0 ? "reconnecting" : "",
    ].filter(Boolean);
    const category = transit === 0
      ? (steady > 0 ? "online" : "offline")
      : kinds.length > 1 ? "mixed" : kinds[0];

    const tr = (key, vars, fb) => (typeof t === "function" ? t(key, vars, fb) : fb);
    const summary = {
      total,
      steady,
      updating,
      restarting,
      reconnecting,
      offline,
      transit,
      activeTotal,
      hasTransit: transit > 0,
      category,
    };

    const foot = formatFooterConnText(summary, style, tr);
    let popoverRatioText = tr("haPop.onlineRatio", { on: activeTotal, total }, `${activeTotal}/${total} 在线`);
    if (foot.isSplit) {
      if (category === "updating") {
        popoverRatioText = tr("haPop.onlineWithUpdate", { on: steady, total, n: transit }, `${steady}/${total} 在线 · ${transit} 更新中`);
      } else if (category === "restarting") {
        popoverRatioText = tr("haPop.onlineWithRestart", { on: steady, total, n: transit }, `${steady}/${total} 在线 · ${transit} 重启中`);
      } else if (category === "reconnecting") {
        popoverRatioText = tr("haPop.onlineWithReconnect", { on: steady, total, n: transit }, `${steady}/${total} 在线 · ${transit} 重连中`);
      } else {
        popoverRatioText = tr("haPop.onlineWithMixed", { on: steady, total, n: transit }, `${steady}/${total} 在线 · ${transit} 过渡中`);
      }
    }

    return {
      ...summary,
      isSplit: foot.isSplit,
      footerFullText: foot.full,
      footerShortText: foot.short,
      footerFullParts: foot.fullParts,
      footerShortParts: foot.shortParts,
      popoverRatioText,
    };
  }

  // Orders fleet upgrade strictly:
  //   Phase 1: Primary Hub (local === true)
  //   Phase 2: Non-Router remote nodes (parallel)
  //   Phase 3: Router remote node (last, when Router is not on Hub)
  function planFleetRollout(machines, latest, routerMachineId = "") {
    const list = Array.isArray(machines) ? machines : [];
    const items = [];
    for (const m of list) {
      const id = m.local ? "" : String(m.id || "");
      const isRouter = typeof m.is_router === "boolean" ? m.is_router : (id === String(routerMachineId || ""));
      const phase = m.local ? 1 : (isRouter ? 3 : 2);
      const online = m.local ? true : Boolean(m.online);
      const outdated = Boolean(m.outdated);
      let status = "up_to_date";
      if (!online) status = "skipped";
      else if (outdated) status = "queued";
      items.push({
        id,
        name: String(m.name || (m.local ? "hub" : id)),
        local: Boolean(m.local),
        isRouter,
        phase,
        fromVersion: String(m.version || ""),
        status, // "up_to_date" | "queued" | "updating" | "restarting" | "done" | "failed" | "skipped"
        error: "",
      });
    }
    items.sort((a, b) => a.phase - b.phase || a.name.localeCompare(b.name));
    return {
      latest: String(latest || ""),
      items,
      targetCount: items.filter((x) => x.status === "queued").length,
    };
  }

  // Reconciles a persisted rollout plan against live backend /api/version &
  // /api/state truth so page refresh or Hub restart never fakes completion.
  function reconcileRollout(plan, liveMachines) {
    if (!plan || !Array.isArray(plan.items)) return null;
    const byId = new Map();
    for (const m of (liveMachines || [])) {
      const id = m.local ? "" : String(m.id || "");
      byId.set(id, m);
    }
    const target = String(plan.latest || "");
    const nextItems = plan.items.map((item) => {
      const live = byId.get(item.id);
      if (!live) return { ...item };
      const connState = normalizeConnState(live);
      const online = live.local ? connState === "online" : Boolean(live.online);
      const ver = String(live.version || "");
      if (item.status === "up_to_date" || item.status === "skipped") {
        if (online && target && ver === target) return { ...item, status: "up_to_date", error: "" };
        return { ...item };
      }
      // Real verification: only mark done when live backend reports online + target version!
      if (online && target && ver === target) {
        return { ...item, status: "done", error: "" };
      }
      if (connState === "restarting") {
        return { ...item, status: "restarting", error: "" };
      }
      // Previously marked "done" locally, but backend still reports old version: revert!
      if (item.status === "done" && target && ver && ver !== target) {
        return { ...item, status: "queued", error: "" };
      }
      return { ...item };
    });
    return { ...plan, items: nextItems };
  }

  function rolloutStats(plan) {
    const items = (plan?.items || []).filter((x) => x.status !== "up_to_date");
    const targeted = items.filter((x) => x.status !== "skipped");
    const done = targeted.filter((x) => x.status === "done").length;
    const failed = targeted.filter((x) => x.status === "failed").length;
    const active = targeted.filter((x) => x.status === "updating" || x.status === "restarting").length;
    const queued = targeted.filter((x) => x.status === "queued").length;
    const skipped = items.filter((x) => x.status === "skipped").length;
    const target = targeted.length;
    let activePhase = 0;
    for (const p of [1, 2, 3]) {
      if (targeted.some((x) => x.phase === p && (x.status === "updating" || x.status === "restarting" || x.status === "queued"))) {
        activePhase = p;
        break;
      }
    }
    const running = active > 0 || queued > 0;
    const finished = target > 0 && !running;
    const allDone = finished && failed === 0 && done === target;
    return { target, done, failed, active, queued, skipped, activePhase, running, finished, allDone };
  }

  function connDotClass(connState, fallback = "online") {
    if (connState === "restarting" || connState === "updating") return "restarting";
    if (connState === "reconnecting") return "reconnecting";
    if (connState === "offline") return "offline";
    if (connState === "online") return "online";
    return fallback;
  }

  function connBadgeInfo(m, t) {
    const tr = (key, vars, fb) => (typeof t === "function" ? t(key, vars, fb) : fb);
    const st = normalizeConnState(m);
    if (st === "restarting") return { cls: "is-restarting", text: tr("upd.stRestarting", null, "重启中") };
    if (st === "reconnecting") return { cls: "is-reconnecting", text: tr("upd.stReconnecting", null, "重连中") };
    if (st === "offline") return { cls: "is-offline", text: tr("dev.offline", null, "离线") };
    return { cls: "", text: tr("dev.online", null, "在线") };
  }

  globalThis.duomuConnState = {
    FOOTER_CONN_STYLE,
    normalizeConnState,
    connDotClass,
    connBadgeInfo,
    shortVerTag,
    formatFooterConnText,
    summarizeFleetConn,
    planFleetRollout,
    reconcileRollout,
    rolloutStats,
  };
})();
