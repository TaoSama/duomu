/* Connection popover Variant A in-place Update All, unified fleet conn summary,
   and cross-refresh / Hub-restart rollout resumption (reuses POST /api/update). */
duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get getFleetConnSummary() { return getFleetConnSummary; },
    get connDotClass() { return connDotClass; },
    get connBadgeInfo() { return connBadgeInfo; },
    get renderConnRightHTML() { return renderConnRightHTML; },
    get renderHaPopFooterHTML() { return renderHaPopFooterHTML; },
    get syncConnUpdateFooterUI() { return syncConnUpdateFooterUI; },
    get handleConnUpdateAction() { return handleConnUpdateAction; },
    get getActiveRolloutItem() { return getActiveRolloutItem; },
    get isFleetRolloutActive() { return isFleetRolloutActive; },
    get onConnUpdateStateFrame() { return onConnUpdateStateFrame; },
    get setFooterConnStyleOverride() { return setFooterConnStyleOverride; },
  };

  const STORAGE_KEY = "duomu.fleetRollout.v1";
  const ROLLOUT_TTL_MS = 15 * 60 * 1000;
  const WAIT_TIMEOUT_MS = 3 * 60 * 1000;
  const POLL_INTERVAL_MS = 1500;
  const MODEL = () => globalThis.duomuConnState;
  const t = (key, vars, fb) => globalThis.DuomuI18n?.t(key, vars, fb) ?? fb ?? key;
  const esc = (v) => (0, shared.esc)(v);
  const ico = (name, cls = "") => globalThis.duomuIcons?.svg?.(name, cls) || "";

  let rollout = null; // { latest, startedAt, updatedAt, items: [...], dismissedDone }
  let rolloutBusy = false;
  let resumeAttempted = false;
  let footerStyleOverride = "";

  function setFooterConnStyleOverride(style) {
    footerStyleOverride = style === "split-count" || style === "yellow-total" ? style : "";
    shared.renderSide?.();
    shared.renderHaPopover?.();
  }

  function activeFooterStyle() {
    return footerStyleOverride || MODEL()?.FOOTER_CONN_STYLE || "split-count";
  }

  function saveRollout() {
    if (!rollout) {
      try { localStorage.removeItem(STORAGE_KEY); } catch {}
      return;
    }
    try {
      rollout.updatedAt = Date.now();
      localStorage.setItem(STORAGE_KEY, JSON.stringify(rollout));
    } catch {}
  }

  function loadSavedRollout() {
    try {
      const raw = localStorage.getItem(STORAGE_KEY);
      if (!raw) return null;
      const parsed = JSON.parse(raw);
      if (!parsed?.latest || !Array.isArray(parsed.items)) return null;
      if (Date.now() - (Number(parsed.updatedAt) || Number(parsed.startedAt) || 0) > ROLLOUT_TTL_MS) {
        localStorage.removeItem(STORAGE_KEY);
        return null;
      }
      return parsed;
    } catch { return null; }
  }

  function getActiveRolloutItem(machineId) {
    if (!rollout || !Array.isArray(rollout.items)) return null;
    const id = machineId ? String(machineId) : "";
    return rollout.items.find((x) => x.id === id) || null;
  }

  function isFleetRolloutActive() {
    if (!rollout) return false;
    const stats = MODEL().rolloutStats(rollout);
    return stats.running || stats.failed > 0 || (stats.allDone && !rollout.dismissedDone);
  }

  function refreshAllSurfaces() {
    syncConnUpdateFooterUI();
    shared.renderSide?.();
    shared.renderHaPopover?.();
    shared.drawFleetUp?.();
  }

  function setItemState(itemOrId, status, err = "") {
    const id = typeof itemOrId === "string" ? itemOrId : (itemOrId?.id ?? "");
    const live = getActiveRolloutItem(id);
    if (!live) return;
    live.status = status;
    live.error = err;
    saveRollout();
    refreshAllSurfaces();
  }

  function applyRolloutToConnItem(item) {
    const baseState = MODEL().normalizeConnState(item);
    const ri = getActiveRolloutItem(item.id);
    if (ri && (ri.status === "updating" || ri.status === "restarting")) {
      return { ...item, effectiveState: ri.status };
    }
    return { ...item, effectiveState: baseState };
  }

  function buildFleetItems(st) {
    const sseMachines = Array.isArray(shared.state?.machines) ? shared.state.machines : [];
    const sseById = new Map(sseMachines.map((m) => [m.local ? "" : String(m.id || ""), m]));
    const primaryLive = sseById.get("");
    const primaryBase = {
      id: "",
      online: (st?.primary ? st.primary.online !== false : true) && shared.state?.ok !== false,
      conn_state: st?.primary?.conn_state || primaryLive?.conn_state || "",
    };
    const items = [applyRolloutToConnItem(primaryBase)];
    const remotes = Array.isArray(st?.machines) ? st.machines : sseMachines.filter((m) => !m.local);
    for (const m of remotes) {
      const sse = sseById.get(String(m.id || ""));
      items.push(applyRolloutToConnItem({
        id: String(m.id || ""),
        online: sse ? Boolean(sse.online) : Boolean(m.online),
        conn_state: sse?.conn_state || m.conn_state || "",
      }));
    }
    return items;
  }

  function getFleetConnSummary(st) {
    return MODEL().summarizeFleetConn(buildFleetItems(st || shared.haStatus || null), { style: activeFooterStyle(), t });
  }

  const connDotClass = (connState, fallback = "online") => MODEL().connDotClass(connState, fallback);
  const connBadgeInfo = (m) => MODEL().connBadgeInfo(m, t);

  function renderConnRightHTML(machineId, connState, latencyMs, isPrimary) {
    const id = isPrimary ? "" : String(machineId || "");
    const ri = isFleetRolloutActive() ? getActiveRolloutItem(id) : null;
    if (ri && ri.status !== "up_to_date") {
      if (ri.status === "done") {
        const tag = MODEL().shortVerTag(rollout.latest);
        return `<span class="ha-upd-st ok">${ico("check")}<span>${esc(t("upd.stDone", { ver: tag }, `已升至 ${tag}`))}</span></span>`;
      }
      if (ri.status === "updating") {
        return `<span class="ha-upd-st attn">${ico("refresh-cw", "ha-upd-spin")}<span>${esc(t("upd.stUpdating", null, "更新中"))}</span></span>`;
      }
      if (ri.status === "restarting") {
        return `<span class="ha-upd-st attn">${ico("refresh-cw", "ha-upd-spin")}<span>${esc(t("upd.stRestarting", null, "重启中"))}</span></span>`;
      }
      if (ri.status === "queued") return `<span class="ha-upd-st muted">${esc(t("upd.stQueued", null, "排队中"))}</span>`;
      if (ri.status === "skipped") return `<span class="ha-upd-st muted">${esc(t("upd.stSkipped", null, "离线跳过"))}</span>`;
      if (ri.status === "failed") {
        const errTitle = ri.error ? ` title="${esc(ri.error)}"` : "";
        return `<span class="ha-upd-st err"${errTitle}><span>${esc(t("upd.stFail", null, "失败"))}</span><button type="button" class="btn xs" data-ha-act="retry-one" data-machine-id="${esc(id)}"${rolloutBusy ? " disabled" : ""}>${esc(t("upd.retryOne", null, "重试"))}</button></span>`;
      }
    }
    if (connState === "restarting") return `<span class="ha-upd-st attn">${ico("refresh-cw", "ha-upd-spin")}<span>${esc(t("upd.stRestarting", null, "重启中"))}</span></span>`;
    if (connState === "reconnecting") return `<span class="ha-upd-st attn">${ico("wifi")}<span>${esc(t("upd.stReconnecting", null, "重连中"))}</span></span>`;
    if (connState === "offline") return `<span class="ha-upd-st muted">${esc(t("dev.offline", null, "离线"))}</span>`;
    if (latencyMs > 0) return `${latencyMs}ms`;
    return isPrimary ? "1ms" : esc(t("dev.online", null, "在线"));
  }

  function renderHaPopFooterHTML(st, hasUpdate) {
    const verText = st?.primary?.version || shared.lastDevices?.hub?.version || "";
    const latestVer = st?.primary?.latest || shared.lastDevices?.latest || rollout?.latest || "";
    const targetTag = latestVer ? MODEL().shortVerTag(latestVer) : "";
    const connectBtn = (short) => `<button type="button" class="ha-pop-link" data-ha-act="pop-goto-connect"><span>${esc(short ? t("haPop.openConnectShort", null, "设置") : t("haPop.openConnect", null, "连接设置"))}</span>${ico("chevron-right")}</button>`;

    if (rollout && isFleetRolloutActive()) {
      const s = MODEL().rolloutStats(rollout);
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
        return {
          progress: false,
          html: `
            <span class="ha-pop-foot-msg ok">${ico("circle-check")}<span>${esc(t("upd.allDone", { n: s.done, ver: rollout.latest }, `${s.done} 台已升至 ${rollout.latest}`))}</span></span>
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

  function syncConnUpdateFooterUI() {
    const updBtn = (0, shared.$)("#update-note");
    const sideFoot = (0, shared.$)(".side-foot");
    if (!updBtn) return;
    updBtn.classList.remove("is-updating", "is-failed");
    let wide = false;

    if (rollout && isFleetRolloutActive()) {
      const s = MODEL().rolloutStats(rollout);
      if (s.running) {
        updBtn.hidden = false;
        updBtn.classList.add("is-updating");
        updBtn.textContent = t("side.updating", { done: s.done, target: s.target }, `升级中 ${s.done}/${s.target}`);
        wide = true;
      } else if (s.failed > 0) {
        updBtn.hidden = false;
        updBtn.classList.add("is-failed");
        updBtn.textContent = t("side.updateFail", null, "更新失败");
        wide = true;
      } else if (s.allDone) {
        updBtn.hidden = true;
        updBtn.textContent = t("side.updateNote", null, "有新版");
      }
    } else {
      updBtn.textContent = t("side.updateNote", null, "有新版");
    }

    if (sideFoot) {
      const sum = getFleetConnSummary();
      sideFoot.classList.toggle("has-update-pill", !updBtn.hidden);
      sideFoot.classList.toggle("has-wide-foot", wide || sum.isSplit);
    }
  }

  function findVersionEntry(v, item) {
    if (Array.isArray(v?.machines)) {
      const hit = v.machines.find((x) => (x.local ? "" : String(x.id || "")) === item.id);
      if (hit) return hit;
    }
    if (item.local && v?.version) return { id: "", local: true, online: true, version: v.version };
    return null;
  }

  async function waitForMachineVersion(item, targetVer) {
    const deadline = Date.now() + WAIT_TIMEOUT_MS;
    while (Date.now() < deadline) {
      await (0, shared.sleep)(POLL_INTERVAL_MS);
      try {
        const v = await (0, shared.api)("/api/version");
        const live = findVersionEntry(v, item);
        if (live?.online && live.version === targetVer) return;
      } catch (err) {
        if (err?.status === 401 || err?.message === "unauthorized") throw err;
      }
    }
    throw new Error(t("upd.errTimeout", null, "等待重启超时"));
  }

  async function upgradeSingleItem(itemId, targetVer, checkFirst = false) {
    const item = getActiveRolloutItem(itemId);
    if (!item) return;
    if (checkFirst) {
      try {
        const v = await (0, shared.api)("/api/version");
        const live = findVersionEntry(v, item);
        if (live?.online && live.version === targetVer) return setItemState(itemId, "done");
        if (live && MODEL().normalizeConnState(live) === "restarting") {
          setItemState(itemId, "restarting");
          await waitForMachineVersion(item, targetVer);
          return setItemState(itemId, "done");
        }
      } catch (err) {
        if (err?.status === 401 || err?.message === "unauthorized") throw err;
      }
    }

    setItemState(itemId, "updating");
    const qs = new URLSearchParams();
    if (!item.local) qs.set("machine", item.id);
    if (targetVer) qs.set("tag", targetVer);
    const url = "/api/update" + (qs.toString() ? `?${qs.toString()}` : "");

    try {
      const res = await (0, shared.api)(url, { method: "POST", body: {} });
      if (res?.latest) return setItemState(itemId, "done");
      if (item.local) shared.notePlannedHubRestart?.();
      setItemState(itemId, "restarting");
      await waitForMachineVersion(item, targetVer);
      setItemState(itemId, "done");
    } catch (err) {
      if (err?.status === 409) {
        if (item.local) shared.notePlannedHubRestart?.();
        setItemState(itemId, "restarting");
        try {
          await waitForMachineVersion(item, targetVer);
          setItemState(itemId, "done");
        } catch (waitErr) {
          setItemState(itemId, "failed", waitErr?.message || String(waitErr));
        }
        return;
      }
      setItemState(itemId, "failed", err?.message || String(err));
    }
  }

  async function executeRolloutPhases(targetIds = null, checkFirst = false) {
    if (!rollout || rolloutBusy) return;
    rolloutBusy = true;
    refreshAllSurfaces();
    try {
      const shouldRun = (x) => (targetIds ? targetIds.has(x.id) : true)
        && (x.status === "queued" || x.status === "updating" || x.status === "restarting");

      // Phase 1: Primary Hub first
      for (const id of rollout.items.filter((x) => x.phase === 1 && shouldRun(x)).map((x) => x.id)) {
        await upgradeSingleItem(id, rollout.latest, checkFirst);
        if (getActiveRolloutItem(id)?.status === "failed") break;
      }
      if (!rollout.items.some((x) => x.phase === 1 && x.status === "failed")) {
        // Phase 2: Non-Router remote nodes in parallel
        const p2 = rollout.items.filter((x) => x.phase === 2 && shouldRun(x)).map((x) => x.id);
        if (p2.length) await Promise.allSettled(p2.map((id) => upgradeSingleItem(id, rollout.latest, checkFirst)));
        // Phase 3: Router remote node last
        for (const id of rollout.items.filter((x) => x.phase === 3 && shouldRun(x)).map((x) => x.id)) {
          await upgradeSingleItem(id, rollout.latest, checkFirst);
        }
      }

      const s = MODEL().rolloutStats(rollout);
      if (s.allDone) {
        try { localStorage.removeItem(STORAGE_KEY); } catch {}
        (0, shared.toast)(t("upd.allDone", { n: s.done, ver: rollout.latest }, `${s.done} 台已升至 ${rollout.latest}`));
        void shared.checkUpdates?.(true);
        void shared.loadHAStatus?.({ refresh: true, force: true });
        if (shared.view === "devices") void shared.loadDevices?.();
      } else if (s.failed > 0) {
        saveRollout();
        (0, shared.toast)(t("upd.failSummary", { ok: s.done, target: s.target, fail: s.failed }, `${s.done}/${s.target} 完成 · ${s.failed} 失败`), "attn");
      }
    } finally {
      rolloutBusy = false;
      refreshAllSurfaces();
    }
  }

  async function startUpdateAll() {
    if (rolloutBusy) return;
    rolloutBusy = true;
    refreshAllSurfaces();
    try {
      const v = await (0, shared.api)("/api/version?refresh=1");
      const plan = MODEL().planFleetRollout(v.machines || [], v.latest || "", shared.sup?.router?.machine || "");
      if (!plan.targetCount) {
        rollout = null;
        saveRollout();
        (0, shared.toast)(t("dev.fleetAllLatest", null, "都已经是最新版"));
        void shared.checkUpdates?.(true);
        void shared.loadHAStatus?.({ refresh: true, force: true });
        return;
      }
      rollout = { latest: plan.latest, startedAt: Date.now(), updatedAt: Date.now(), items: plan.items, dismissedDone: false };
      saveRollout();
      rolloutBusy = false;
      await executeRolloutPhases();
    } catch (err) {
      (0, shared.toast)(err?.message || t("side.updateFail", null, "更新失败"), "attn");
    } finally {
      rolloutBusy = false;
      refreshAllSurfaces();
    }
  }

  async function retryFailed(singleId = null) {
    if (!rollout || rolloutBusy) return;
    const ids = new Set();
    for (const item of rollout.items) {
      if (item.status === "failed" && (singleId === null || item.id === singleId)) {
        item.status = "queued";
        item.error = "";
        ids.add(item.id);
      }
    }
    if (!ids.size) return;
    saveRollout();
    await executeRolloutPhases(ids);
  }

  async function resumeRolloutIfNeeded() {
    if (rolloutBusy || resumeAttempted) return;
    const saved = loadSavedRollout();
    if (!saved) return;
    resumeAttempted = true;
    rollout = saved;
    refreshAllSurfaces();

    let v = null;
    const hubDeadline = Date.now() + WAIT_TIMEOUT_MS;
    while (Date.now() < hubDeadline) {
      try {
        v = await (0, shared.api)("/api/version");
        break;
      } catch (err) {
        if (err?.status === 401 || err?.message === "unauthorized") return;
        await (0, shared.sleep)(POLL_INTERVAL_MS);
      }
    }
    if (!v) {
      for (const item of rollout.items) {
        if (item.status === "updating" || item.status === "restarting" || item.status === "queued") {
          item.status = "failed";
          item.error = t("upd.errTimeout", null, "等待重启超时");
        }
      }
      saveRollout();
      refreshAllSurfaces();
      return;
    }

    rollout = MODEL().reconcileRollout(rollout, v.machines || []);
    saveRollout();
    const s = MODEL().rolloutStats(rollout);
    if (s.running) {
      await executeRolloutPhases(null, true);
    } else {
      if (s.allDone) {
        try { localStorage.removeItem(STORAGE_KEY); } catch {}
        void shared.checkUpdates?.(true);
        void shared.loadHAStatus?.({ refresh: true, force: true });
      }
      refreshAllSurfaces();
    }
  }

  function onConnUpdateStateFrame() {
    if (!resumeAttempted) void resumeRolloutIfNeeded();
    if (rollout && !rolloutBusy && Array.isArray(shared.state?.machines)) {
      const byId = new Map(shared.state.machines.map((m) => [m.local ? "" : String(m.id || ""), m]));
      for (const item of rollout.items) {
        const live = byId.get(item.id);
        if (!live) continue;
        const st = MODEL().normalizeConnState(live);
        if (live.online && rollout.latest && live.version === rollout.latest && item.status !== "up_to_date") {
          item.status = "done";
          item.error = "";
        } else if (st === "restarting" && item.status === "queued") {
          item.status = "restarting";
        }
      }
      if (MODEL().rolloutStats(rollout).allDone) {
        try { localStorage.removeItem(STORAGE_KEY); } catch {}
      }
    }
    syncConnUpdateFooterUI();
  }

  function handleConnUpdateAction(act, actEl) {
    if (act === "update-all") { void startUpdateAll(); return true; }
    if (act === "retry-failed") { void retryFailed(null); return true; }
    if (act === "retry-one") { void retryFailed(actEl?.dataset?.machineId ?? ""); return true; }
    if (act === "update-done-dismiss") {
      if (rollout) rollout.dismissedDone = true;
      rollout = null;
      saveRollout();
      refreshAllSurfaces();
      return true;
    }
    return false;
  }

  globalThis.DuomuI18n?.onChange?.(() => { refreshAllSurfaces(); });
  setTimeout(() => { void resumeRolloutIfNeeded(); }, 150);
});
