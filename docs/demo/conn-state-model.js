/* Pure fleet connection-state & Hub-driven Variant A upgrade progress model
   (shared by UI + Node tests). */
(() => {
  "use strict";

  // Final selected footer connection status style (#t92067 / #t92077):
  //   "split-count"  — explicitly split steady online vs restarting/updating count (amber transit suffix)
  //   "yellow-total" — keep active total, turn dot & text amber
  const FOOTER_CONN_STYLE = "split-count";

  const CONN_STATES = new Set(["online", "restarting", "reconnecting", "offline"]);
  const RELEASE_RE = /^v\d+\.\d+\.\d+$/;

  function cmpReleaseVer(a, b) {
    if (!RELEASE_RE.test(a || "") || !RELEASE_RE.test(b || "")) return NaN;
    const pa = a.slice(1).split(".").map(Number);
    const pb = b.slice(1).split(".").map(Number);
    for (let i = 0; i < 3; i++) {
      if (pa[i] !== pb[i]) return pa[i] - pb[i];
    }
    return 0;
  }

  function isReleaseOutdated(have, latest) {
    const c = cmpReleaseVer(have, latest);
    return Number.isFinite(c) && c < 0;
  }

  function isVersionAtLeast(have, target) {
    if (!have || !target) return false;
    if (have === target) return true;
    const c = cmpReleaseVer(have, target);
    return Number.isFinite(c) && c >= 0;
  }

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
      if (st === "updating" || st === "downloading") updating++;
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
      else if (outdated) status = "waiting";
      items.push({
        id,
        name: String(m.name || (m.local ? "hub" : id)),
        local: Boolean(m.local),
        isRouter,
        phase,
        fromVersion: ver,
        status,
        error: "",
        errorCode: "",
      });
    }
    items.sort((a, b) => a.phase - b.phase || a.name.localeCompare(b.name));
    return {
      latest: target,
      knownLatest,
      items,
      targetCount: items.filter((x) => x.status === "waiting").length,
      skippedCount: items.filter((x) => x.status === "skipped").length,
      unknownCount: items.filter((x) => x.status === "unknown").length,
    };
  }

  // Normalizes a Hub-authored FleetUpgradeSnapshot (from SSE state or /api/version)
  // into a uniform view object.
  function normalizeUpgradeSnapshot(raw) {
    if (!raw || typeof raw !== "object" || !Array.isArray(raw.items) || !raw.items.length) return null;
    if (raw.active === false) return null;
    const latest = String(raw.target_version || raw.latest || "").trim();
    const items = raw.items.map((it) => {
      let st = String(it.status || "").trim().toLowerCase();
      if (st === "queued") st = "waiting";
      if (st === "updating") st = "downloading";
      const local = Boolean(it.local);
      const standby = Boolean(it.standby);
      const isRouter = Boolean(it.is_router ?? it.isRouter);
      return {
        id: local ? "" : String(it.id || ""),
        name: String(it.name || (local ? "hub" : it.id || "")),
        local,
        standby,
        isRouter,
        phase: Number(it.phase) || (local ? 1 : isRouter ? 3 : 2),
        fromVersion: String(it.from_version || it.fromVersion || ""),
        version: String(it.version || ""),
        targetVersion: String(it.target_version || it.targetVersion || ""),
        status: st || "waiting",
        error: String(it.error || ""),
        errorCode: String(it.error_code || it.errorCode || ""),
        updatedAt: it.updated_at || "",
        deadline: it.deadline || "",
      };
    });
    return {
      run: String(raw.run || "").trim(),
      latest,
      targetVersion: latest,
      active: raw.active !== false,
      running: typeof raw.running === "boolean" ? raw.running : undefined,
      betweenSteps: Boolean(raw.between_steps ?? raw.betweenSteps),
      done: typeof raw.done === "number" ? raw.done : undefined,
      total: typeof raw.total === "number" ? raw.total : undefined,
      failed: typeof raw.failed === "number" ? raw.failed : undefined,
      skipped: typeof raw.skipped === "number" ? raw.skipped : undefined,
      unknown: typeof raw.unknown === "number" ? raw.unknown : undefined,
      hubBlocked: typeof raw.hub_blocked === "boolean" ? raw.hub_blocked : undefined,
      allDone: typeof raw.all_done === "boolean" ? raw.all_done : undefined,
      updatedAt: raw.updated_at || "",
      items,
    };
  }

  function rolloutStats(plan) {
    const items = (plan?.items || []).filter((x) => !x.standby && x.status !== "up_to_date");
    const targeted = items.filter((x) => x.status !== "skipped" && x.status !== "unknown");
    const done = typeof plan?.done === "number" ? plan.done : targeted.filter((x) => x.status === "done").length;
    const failed = typeof plan?.failed === "number" ? plan.failed : targeted.filter((x) => x.status === "failed").length;
    const downloading = targeted.filter((x) => x.status === "downloading" || x.status === "updating").length;
    const restarting = targeted.filter((x) => x.status === "restarting").length;
    const active = downloading + restarting;
    const waiting = targeted.filter((x) => x.status === "waiting" || x.status === "queued").length;
    const skipped = typeof plan?.skipped === "number" ? plan.skipped : items.filter((x) => x.status === "skipped").length;
    const unknown = typeof plan?.unknown === "number" ? plan.unknown : items.filter((x) => x.status === "unknown").length;
    const target = typeof plan?.total === "number" ? plan.total : targeted.length;
    const hubBlocked = typeof plan?.hubBlocked === "boolean"
      ? plan.hubBlocked
      : targeted.some((x) => x.phase === 1 && x.status === "failed");
    const gapOpen = waiting > 0 && failed === 0;
    const running = typeof plan?.running === "boolean" ? plan.running : (active > 0 || gapOpen);
    const betweenSteps = Boolean(plan?.betweenSteps) || (running && active === 0 && waiting > 0);
    const finished = target > 0 && !running;
    const allDone = typeof plan?.allDone === "boolean"
      ? plan.allDone
      : (finished && failed === 0 && done === target && waiting === 0);
    return {
      target, total: target, done, failed, downloading, restarting, active, waiting, queued: waiting,
      skipped, unknown, hubBlocked, running, betweenSteps, finished, allDone,
    };
  }

  // A completed ("allDone") rollout snapshot is superseded as soon as a newer
  // release exists or any online working machine not completed by this wave is
  // still behind the target.
  function isCompletedRolloutSuperseded(rollout, { latestVer = "", machines = null, hasOutdated = false } = {}) {
    if (!rollout) return false;
    const s = rolloutStats(rollout);
    if (!s.allDone) return false;
    const waveTarget = String(rollout.latest || rollout.targetVersion || "").trim();
    const latest = String(latestVer || "").trim();
    if (waveTarget && latest && isReleaseOutdated(waveTarget, latest)) return true;
    if (hasOutdated) return true;
    const target = waveTarget || latest;
    if (target && Array.isArray(machines)) {
      const doneIds = new Set(
        (rollout.items || [])
          .filter((it) => !it.standby && it.status === "done")
          .map((it) => (it.local ? "" : String(it.id || ""))),
      );
      for (const m of machines) {
        if (!m || m.standby || !m.online) continue;
        const id = (m.local || m.hub || m.id === "") ? "" : String(m.id || "");
        if (doneIds.has(id)) continue;
        if (m.outdated || isReleaseOutdated(m.version, target)) return true;
      }
    }
    return false;
  }

  function formatUpgradeError(item, t) {
    const tr = (key, vars, fb) => (typeof t === "function" ? t(key, vars, fb) : fb);
    const code = String(item?.errorCode || item?.error_code || "").trim();
    if (code === "timeout") return tr("upd.errTimeout", null, "等待重启超时");
    if (code === "download_timeout") return tr("upd.errDownloadTimeout", null, "下载超时");
    if (code === "version_unchanged") return tr("upd.errVersionUnchanged", null, "重启后仍为旧版本");
    if (code === "hub_restarted") return tr("upd.errHubRestarted", null, "主站重启导致下载中断");
    if (code === "offline") return tr("upd.errOffline", null, "电脑当前离线");
    return String(item?.error || "").trim();
  }

  function formatRolloutDoneText(s, ver, t) {
    const tr = (key, vars, fb) => (typeof t === "function" ? t(key, vars, fb) : fb);
    const shortVer = shortVerTag(ver) || ver;
    if (s.unknown > 0) {
      const unverified = s.skipped + s.unknown;
      return tr("upd.doneWithUnverified", { n: s.done, ver: shortVer, unverified }, `${s.done} 台已升至 ${shortVer} · ${unverified} 台未确认`);
    }
    if (s.skipped > 0) {
      return tr("upd.doneWithSkipped", { n: s.done, ver: shortVer, skipped: s.skipped }, `${s.done} 台已升至 ${shortVer} · ${s.skipped} 台离线跳过`);
    }
    return tr("upd.allDone", { n: s.done, ver: shortVer }, `${s.done} 台已升至 ${shortVer}`);
  }

  function connDotClass(connState, fallback = "online") {
    if (connState === "downloading" || connState === "updating") return "downloading";
    if (connState === "restarting") return "restarting";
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

  function renderConnRightHTML({ id, effective, ri, rolloutLatest, rolloutBusy, latencyMs, latencyHTML, t, esc, ico }) {
    if (ri && ri.status !== "up_to_date") {
      if (ri.status === "done") {
        const tag = shortVerTag(rolloutLatest || ri.version);
        const label = tag
          ? t("upd.stDone", { ver: tag }, `已升至 ${tag}`)
          : t("upd.stDonePlain", null, "已完成");
        return `<span class="ha-upd-st ok">${ico("check")}<span>${esc(label)}</span></span>`;
      }
      if (ri.status === "failed") {
        const errReason = formatUpgradeError(ri, t);
        const errTitle = errReason ? ` title="${esc(errReason)}"` : "";
        return `<span class="ha-upd-st err"${errTitle}><span>${esc(t("upd.stFail", null, "失败"))}</span><button type="button" class="btn xs" data-ha-act="retry-one" data-machine-id="${esc(id)}"${rolloutBusy ? " disabled" : ""}>${esc(t("upd.retryOne", null, "重试"))}</button></span>`;
      }
      if (ri.status === "downloading" || ri.status === "updating") {
        return effective === "offline"
          ? `<span class="ha-upd-st muted">${esc(t("dev.offline", null, "离线"))}</span>`
          : `<span class="ha-upd-st info">${ico("loader-circle", "ha-upd-spin")}<span>${esc(t("upd.stDownloading", null, "下载中"))}</span></span>`;
      }
      if (ri.status === "restarting") {
        if (effective === "offline") return `<span class="ha-upd-st muted">${esc(t("dev.offline", null, "离线"))}</span>`;
        if (effective === "reconnecting") return `<span class="ha-upd-st attn">${ico("wifi")}<span>${esc(t("upd.stReconnecting", null, "重连中"))}</span></span>`;
        return `<span class="ha-upd-st attn">${ico("refresh-cw", "ha-upd-spin")}<span>${esc(t("upd.stRestarting", null, "重启中"))}</span></span>`;
      }
      if (ri.status === "waiting" || ri.status === "queued") {
        if (effective === "reconnecting") return `<span class="ha-upd-st attn">${ico("wifi")}<span>${esc(t("upd.stReconnecting", null, "重连中"))}</span></span>`;
        return `<span class="ha-upd-st muted">${esc(t("upd.stWaiting", null, "等待中"))}</span>`;
      }
      if (ri.status === "skipped") return `<span class="ha-upd-st muted">${esc(t("upd.stSkipped", null, "离线跳过"))}</span>`;
      if (ri.status === "unknown") return `<span class="ha-upd-st muted">${esc(t("upd.stUnknown", null, "版本未知"))}</span>`;
    }
    if (effective === "restarting") return `<span class="ha-upd-st attn">${ico("refresh-cw", "ha-upd-spin")}<span>${esc(t("upd.stRestarting", null, "重启中"))}</span></span>`;
    if (effective === "reconnecting") return `<span class="ha-upd-st attn">${ico("wifi")}<span>${esc(t("upd.stReconnecting", null, "重连中"))}</span></span>`;
    if (effective === "offline") return `<span class="ha-upd-st muted">${esc(t("dev.offline", null, "离线"))}</span>`;
    if (latencyHTML) return latencyHTML;
    if (latencyMs > 0) return `${latencyMs}ms`;
    return esc(t("dev.online", null, "在线"));
  }

  function renderConnSubErrorHTML(ri, t, esc) {
    if (!ri || ri.status !== "failed") return "";
    const reason = formatUpgradeError(ri, t);
    if (!reason) return "";
    return `<div class="ha-pop-m-err" title="${esc(reason)}">${esc(reason)}</div>`;
  }

  function renderHaPopFooterHTML({ rollout, rolloutActive, rolloutBusy, verText, latestVer, hasUpdate, t, esc, ico }) {
    const targetTag = latestVer ? shortVerTag(latestVer) : "";
    const connectBtn = (short) => `<button type="button" class="ha-pop-link" data-ha-act="pop-goto-connect"><span>${esc(short ? t("haPop.openConnectShort", null, "设置") : t("haPop.openConnect", null, "连接设置"))}</span>${ico("chevron-right")}</button>`;

    if (rollout && rolloutActive) {
      const s = rolloutStats(rollout);
      if (s.running) {
        const pct = s.target ? Math.max(8, Math.round(((s.done + s.active * 0.45) / s.target) * 100)) : 0;
        const progLabel = t("upd.progressCount", { done: s.done, total: s.target }, `升级中 ${s.done}/${s.target}`);
        const leadIcon = s.betweenSteps ? ico("clock") : ico("loader-circle", "ha-upd-spin");
        const rightMeta = s.betweenSteps
          ? t("upd.betweenSteps", null, "等待下一台")
          : (targetTag || "");
        return {
          progress: true,
          html: `
            <div class="ha-upd-rail-top">
              <span class="ha-upd-rail-l">${leadIcon}<span>${esc(progLabel)}</span></span>
              ${rightMeta ? `<span class="ha-upd-rail-r">${esc(rightMeta)}</span>` : ""}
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
      if (s.allDone && !isCompletedRolloutSuperseded(rollout, { latestVer, hasOutdated: Boolean(hasUpdate) })) {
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

    if (hasUpdate || (verText && latestVer && isReleaseOutdated(verText, latestVer))) {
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

  function renderFleetUpgradeBannerHTML({ rollout, rolloutActive, rolloutBusy, outdated, latestVer, outdatedFresh = true, t, esc }) {
    const sep = globalThis.DuomuI18n?.isEn?.() ? ", " : "、";
    const old = Array.isArray(outdated) ? outdated : [];
    if (rollout && rolloutActive) {
      const s = rolloutStats(rollout);
      if (s.running) {
        const activeNames = (rollout.items || [])
          .filter((x) => !x.standby && (x.status === "downloading" || x.status === "restarting"))
          .map((x) => x.name);
        const prog = t("upd.progressCount", { done: s.done, total: s.target }, `升级中 ${s.done}/${s.target}`);
        const detail = activeNames.length
          ? ` · ${activeNames.join(sep)}`
          : (s.betweenSteps ? ` · ${t("upd.betweenSteps", null, "等待下一台")}` : "");
        return `<div class="fleet-up"><p class="pair-hint">${esc(prog + detail)}</p></div>`;
      }
      if (s.failed > 0) {
        const msg = t("upd.failSummary", { ok: s.done, target: s.target, fail: s.failed }, `${s.done}/${s.target} 完成 · ${s.failed} 失败`);
        return `<div class="fleet-up failed"><p class="pair-hint">${esc(msg)}</p><button type="button" class="btn small primary" data-fleet-up="retry"${rolloutBusy ? " disabled" : ""}>${esc(t("upd.retryFailed", null, "重试失败"))}</button><button type="button" class="btn small ghost" data-fleet-up="stop">${esc(t("upd.doneBtn", null, "完成"))}</button></div>`;
      }
      if (s.allDone && !isCompletedRolloutSuperseded(rollout, { latestVer, machines: outdatedFresh ? old : null })) {
        const doneMsg = formatRolloutDoneText(s, rollout.latest || latestVer, t);
        return `<div class="fleet-up"><p class="pair-hint">${esc(doneMsg)}</p><button type="button" class="btn small ghost" data-fleet-up="stop">${esc(t("upd.doneBtn", null, "完成"))}</button></div>`;
      }
    }
    if (!old.length) return "";
    const ver = latestVer || "";
    return `<div class="fleet-up"><p class="pair-hint">${esc(t("dev.fleetReady", { n: old.length, ver, names: old.map((m) => m.name).join(sep) }, `${old.length} 台电脑可以更新到 ${ver}：${old.map((m) => m.name).join("、")}`))}</p><button type="button" class="btn small primary" data-fleet-up="start"${rolloutBusy ? " disabled" : ""}>${esc(t("dev.fleetStart", null, "全部更新"))}</button></div>`;
  }

  globalThis.duomuConnState = {
    FOOTER_CONN_STYLE,
    normalizeConnState,
    normalizeUpgradeSnapshot,
    connDotClass,
    connBadgeInfo,
    cmpReleaseVer,
    isReleaseOutdated,
    isVersionAtLeast,
    shortVerTag,
    formatFooterConnText,
    summarizeFleetConn,
    planFleetRollout,
    rolloutStats,
    isCompletedRolloutSuperseded,
    formatUpgradeError,
    formatRolloutDoneText,
    renderConnRightHTML,
    renderConnSubErrorHTML,
    renderHaPopFooterHTML,
    renderFleetUpgradeBannerHTML,
  };
})();
