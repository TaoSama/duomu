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
    const target = String(latest || "").trim();
    const knownLatest = Boolean(target);
    const items = [];
    for (const m of list) {
      const id = m.local ? "" : String(m.id || "");
      const isRouter = typeof m.is_router === "boolean" ? m.is_router : (id === String(routerMachineId || ""));
      const phase = m.local ? 1 : (isRouter ? 3 : 2);
      const online = m.local ? m.online !== false : Boolean(m.online);
      const ver = String(m.version || "").trim();
      const outdated = Boolean(m.outdated);
      let status = "up_to_date";
      if (!online) status = "skipped";
      else if (!knownLatest || !ver) status = "unknown";
      else if (outdated) status = "queued";
      items.push({
        id,
        name: String(m.name || (m.local ? "hub" : id)),
        local: Boolean(m.local),
        isRouter,
        phase,
        fromVersion: ver,
        status, // "up_to_date" | "queued" | "updating" | "restarting" | "done" | "failed" | "skipped" | "unknown"
        error: "",
      });
    }
    items.sort((a, b) => a.phase - b.phase || a.name.localeCompare(b.name));
    return {
      latest: target,
      knownLatest,
      items,
      targetCount: items.filter((x) => x.status === "queued").length,
      skippedCount: items.filter((x) => x.status === "skipped").length,
      unknownCount: items.filter((x) => x.status === "unknown").length,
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
      if (item.status === "up_to_date" || item.status === "skipped" || item.status === "unknown") {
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
    const targeted = items.filter((x) => x.status !== "skipped" && x.status !== "unknown");
    const done = targeted.filter((x) => x.status === "done").length;
    const failed = targeted.filter((x) => x.status === "failed").length;
    const active = targeted.filter((x) => x.status === "updating" || x.status === "restarting").length;
    const queued = targeted.filter((x) => x.status === "queued").length;
    const skipped = items.filter((x) => x.status === "skipped").length;
    const unknown = items.filter((x) => x.status === "unknown").length;
    const target = targeted.length;
    const hubBlocked = targeted.some((x) => x.phase === 1 && x.status === "failed");
    const running = active > 0 || (queued > 0 && !hubBlocked);
    let activePhase = 0;
    if (running) {
      for (const p of [1, 2, 3]) {
        if (targeted.some((x) => x.phase === p && (x.status === "updating" || x.status === "restarting" || x.status === "queued"))) {
          activePhase = p;
          break;
        }
      }
    }
    const finished = target > 0 && !running;
    const allDone = finished && failed === 0 && done === target;
    return { target, done, failed, active, queued, skipped, unknown, hubBlocked, activePhase, running, finished, allDone };
  }

  function formatRolloutDoneText(s, ver, t) {
    const tr = (key, vars, fb) => (typeof t === "function" ? t(key, vars, fb) : fb);
    if (s.unknown > 0) {
      const unverified = s.skipped + s.unknown;
      return tr("upd.doneWithUnverified", { n: s.done, ver, unverified }, `${s.done} 台已升至 ${ver} · ${unverified} 台未确认`);
    }
    if (s.skipped > 0) {
      return tr("upd.doneWithSkipped", { n: s.done, ver, skipped: s.skipped }, `${s.done} 台已升至 ${ver} · ${s.skipped} 台离线跳过`);
    }
    return tr("upd.allDone", { n: s.done, ver }, `${s.done} 台已升至 ${ver}`);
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

  function renderConnRightHTML({ id, effective, ri, rolloutLatest, rolloutBusy, latencyMs, isPrimary, t, esc, ico }) {
    if (ri && ri.status !== "up_to_date") {
      if (ri.status === "done") {
        const tag = shortVerTag(rolloutLatest);
        return `<span class="ha-upd-st ok">${ico("check")}<span>${esc(t("upd.stDone", { ver: tag }, `已升至 ${tag}`))}</span></span>`;
      }
      if (ri.status === "failed") {
        const errTitle = ri.error ? ` title="${esc(ri.error)}"` : "";
        return `<span class="ha-upd-st err"${errTitle}><span>${esc(t("upd.stFail", null, "失败"))}</span><button type="button" class="btn xs" data-ha-act="retry-one" data-machine-id="${esc(id)}"${rolloutBusy ? " disabled" : ""}>${esc(t("upd.retryOne", null, "重试"))}</button></span>`;
      }
      if (ri.status === "updating") {
        return effective === "offline"
          ? `<span class="ha-upd-st muted">${esc(t("dev.offline", null, "离线"))}</span>`
          : `<span class="ha-upd-st attn">${ico("refresh-cw", "ha-upd-spin")}<span>${esc(t("upd.stUpdating", null, "更新中"))}</span></span>`;
      }
      if (ri.status === "restarting") {
        if (effective === "offline") return `<span class="ha-upd-st muted">${esc(t("dev.offline", null, "离线"))}</span>`;
        if (effective === "reconnecting") return `<span class="ha-upd-st attn">${ico("wifi")}<span>${esc(t("upd.stReconnecting", null, "重连中"))}</span></span>`;
        return `<span class="ha-upd-st attn">${ico("refresh-cw", "ha-upd-spin")}<span>${esc(t("upd.stRestarting", null, "重启中"))}</span></span>`;
      }
      if (ri.status === "queued") return `<span class="ha-upd-st muted">${esc(t("upd.stQueued", null, "排队中"))}</span>`;
      if (ri.status === "skipped") return `<span class="ha-upd-st muted">${esc(t("upd.stSkipped", null, "离线跳过"))}</span>`;
      if (ri.status === "unknown") return `<span class="ha-upd-st muted">${esc(t("upd.stUnknown", null, "版本未知"))}</span>`;
    }
    if (effective === "restarting") return `<span class="ha-upd-st attn">${ico("refresh-cw", "ha-upd-spin")}<span>${esc(t("upd.stRestarting", null, "重启中"))}</span></span>`;
    if (effective === "reconnecting") return `<span class="ha-upd-st attn">${ico("wifi")}<span>${esc(t("upd.stReconnecting", null, "重连中"))}</span></span>`;
    if (effective === "offline") return `<span class="ha-upd-st muted">${esc(t("dev.offline", null, "离线"))}</span>`;
    if (latencyMs > 0) return `${latencyMs}ms`;
    return isPrimary ? "1ms" : esc(t("dev.online", null, "在线"));
  }

  function renderHaPopFooterHTML({ rollout, rolloutActive, rolloutBusy, verText, latestVer, hasUpdate, t, esc, ico }) {
    const targetTag = latestVer ? shortVerTag(latestVer) : "";
    const connectBtn = (short) => `<button type="button" class="ha-pop-link" data-ha-act="pop-goto-connect"><span>${esc(short ? t("haPop.openConnectShort", null, "设置") : t("haPop.openConnect", null, "连接设置"))}</span>${ico("chevron-right")}</button>`;

    if (rollout && rolloutActive) {
      const s = rolloutStats(rollout);
      if (s.running) {
        const pct = s.target ? Math.max(8, Math.round(((s.done + s.active * 0.45) / s.target) * 100)) : 0;
        const stageKey = s.activePhase === 1 ? "upd.stageNow1" : s.activePhase === 2 ? "upd.stageNow2" : "upd.stageNow3";
        const phaseCls = (p) => (s.activePhase > p || s.allDone) ? "done" : s.activePhase === p ? "now" : "";
        return {
          progress: true,
          html: `
            <div class="ha-upd-rail-top">
              <span class="ha-upd-rail-l">${ico("loader-circle", "ha-upd-spin")}<span>${esc(t(stageKey, null, "升级中"))} · ${s.done}/${s.target}</span></span>
              <span class="ha-upd-phases">
                <span class="${phaseCls(1)}">${esc(t("upd.phase1", null, "主服"))}</span><span>›</span>
                <span class="${phaseCls(2)}">${esc(t("upd.phase2", null, "节点并行"))}</span><span>›</span>
                <span class="${phaseCls(3)}">${esc(t("upd.phase3", null, "主控最后"))}</span>
              </span>
            </div>
            <div class="ha-upd-bar"><i style="width:${pct}%"></i></div>`,
        };
      }
      if (s.failed > 0) {
        return {
          progress: false,
          html: `
            <span class="ha-pop-foot-msg err">${ico("circle-alert")}<span>${esc(t("upd.failSummary", { ok: s.done, target: s.target, fail: s.failed }, `${s.done}/${s.target} 完成 · ${s.failed} 失败`))}</span></span>
            <span class="ha-pop-foot-r">
              <button type="button" class="btn compact primary" data-ha-act="retry-failed"${rolloutBusy ? ' aria-busy="true" disabled' : ""}>${esc(t("upd.retryFailed", null, "重试失败"))}</button>
              ${connectBtn(true)}
            </span>`,
        };
      }
      if (s.allDone) {
        const doneMsg = formatRolloutDoneText(s, rollout.latest, t);
        return {
          progress: false,
          html: `
            <span class="ha-pop-foot-msg ok">${ico("circle-check")}<span>${esc(doneMsg)}</span></span>
            <span class="ha-pop-foot-r">
              <button type="button" class="btn compact" data-ha-act="update-done-dismiss">${esc(t("upd.doneBtn", null, "完成"))}</button>
              ${connectBtn(true)}
            </span>`,
        };
      }
    }

    if (hasUpdate) {
      return {
        progress: false,
        html: `
          <span class="ha-pop-ver" id="ha-pop-ver"><span>${esc(verText)}</span>${targetTag ? `<span class="ha-pop-ver-target">→ ${esc(targetTag)}</span>` : ""}</span>
          <span class="ha-pop-foot-r">
            <button type="button" class="btn compact primary" data-ha-act="update-all"${rolloutBusy ? ' aria-busy="true" disabled' : ""}>${esc(t("upd.allBtn", null, "全部更新"))}</button>
            ${connectBtn(true)}
          </span>`,
      };
    }

    return { progress: false, html: `<span class="ha-pop-ver" id="ha-pop-ver"><span>${esc(verText)}</span></span>${connectBtn(false)}` };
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
    formatRolloutDoneText,
    renderConnRightHTML,
    renderHaPopFooterHTML,
  };
})();
