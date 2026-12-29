/* Connection popover Variant A in-place Update All, unified fleet conn summary,
   and cross-refresh / Hub-restart rollout resumption (reuses POST /api/update). */
duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get getFleetConnSummary() { return getFleetConnSummary; },
    get getMachineConnState() { return getMachineConnState; },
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
  const VERSION_TIMEOUT_MS = 15 * 1000;
  const UPDATE_POST_TIMEOUT_MS = 90 * 1000;
  const HUB_RESTART_GRACE_MS = 45 * 1000;
  const NODE_RESTART_GRACE_MS = 90 * 1000;
  const POLL_INTERVAL_MS = 1500;
  const MODEL = () => globalThis.duomuConnState;
  const t = (key, vars, fb) => globalThis.DuomuI18n?.t(key, vars, fb) ?? fb ?? key;
  const esc = (v) => (0, shared.esc)(v);
  const ico = (name, cls = "") => globalThis.duomuIcons?.svg?.(name, cls) || "";

  let rollout = null, rolloutBusy = false, resumeAttempted = false, footerStyleOverride = "";
  const liveConnById = new Map(), graceTimers = new Map();

  function setFooterConnStyleOverride(style) {
    footerStyleOverride = style === "split-count" || style === "yellow-total" ? style : "";
    shared.renderSide?.(); shared.renderHaPopover?.();
  }
  const activeFooterStyle = () => footerStyleOverride || MODEL()?.FOOTER_CONN_STYLE || "split-count";
  const isHaPopOpen = () => { const pop = (0, shared.$)("#ha-pop"); return Boolean(pop && !pop.hidden); };
  const toastIfCollapsed = (msg, tone) => { if (!isHaPopOpen()) (0, shared.toast)(msg, tone); };
  const clearGraceTimer = (id) => { const prev = graceTimers.get(id); if (prev) { clearTimeout(prev); graceTimers.delete(id); } };
  const armGraceTimer = (id, deadline) => {
    clearGraceTimer(id);
    const wait = deadline - Date.now();
    if (wait <= 0) return;
    const h = setTimeout(() => { graceTimers.delete(id); refreshAllSurfaces(); }, wait);
    h?.unref?.(); graceTimers.set(id, h);
  };
  const saveRollout = () => {
    if (!rollout) { try { localStorage.removeItem(STORAGE_KEY); } catch {} return; }
    try { rollout.updatedAt = Date.now(); localStorage.setItem(STORAGE_KEY, JSON.stringify(rollout)); } catch {}
  };
  const loadSavedRollout = () => {
    try {
      const parsed = JSON.parse(localStorage.getItem(STORAGE_KEY) || "null");
      if (!parsed?.latest || !Array.isArray(parsed.items)) return null;
      if (Date.now() - (Number(parsed.updatedAt) || Number(parsed.startedAt) || 0) > ROLLOUT_TTL_MS) {
        localStorage.removeItem(STORAGE_KEY); return null;
      }
      return parsed;
    } catch { return null; }
  };
  const getActiveRolloutItem = (machineId) => (rollout?.items?.find((x) => x.id === (machineId ? String(machineId) : "")) || null);
  const isFleetRolloutActive = () => {
    if (!rollout) return false;
    const s = MODEL().rolloutStats(rollout);
    return s.running || s.failed > 0 || (s.allDone && !rollout.dismissedDone);
  };
  const refreshAllSurfaces = () => {
    syncConnUpdateFooterUI(); shared.renderSide?.(); shared.renderHaPopover?.(); shared.drawFleetUp?.();
  };

  function setItemState(itemOrId, status, err = "") {
    const id = typeof itemOrId === "string" ? itemOrId : (itemOrId?.id ?? "");
    const live = getActiveRolloutItem(id);
    if (!live) return;
    live.status = status; live.error = err;
    if (status === "restarting") {
      if (!live.restartDeadline) live.restartDeadline = Date.now() + (live.local ? HUB_RESTART_GRACE_MS : NODE_RESTART_GRACE_MS);
      armGraceTimer(id, live.restartDeadline);
    } else {
      delete live.restartDeadline; clearGraceTimer(id);
    }
    saveRollout(); refreshAllSurfaces();
  }

  function recordLiveVersionMachines(machines) {
    if (!Array.isArray(machines)) return;
    let changed = false;
    for (const m of machines) {
      const id = m.local ? "" : String(m.id || "");
      const st = MODEL().normalizeConnState(m);
      const prev = liveConnById.get(id);
      if (!prev || prev.conn_state !== st || prev.online !== Boolean(m.online)) changed = true;
      liveConnById.set(id, { online: Boolean(m.online), conn_state: st });
    }
    if (changed) refreshAllSurfaces();
  }

  // Single unified effective connection state: follows backend/SSE truth first,
  // never holds yellow "restarting" past 45s (Hub) / 90s (Node) or over offline.
  function getMachineConnState(machineId, fallbackItem) {
    const id = machineId ? String(machineId) : "";
    const model = MODEL();
    let baseState = model.normalizeConnState(fallbackItem || { online: true });
    if (id === "") {
      const ssePrimary = shared.primarySSEConnState?.();
      if (ssePrimary && ssePrimary !== "online") baseState = ssePrimary;
      else if (liveConnById.has("") && isFleetRolloutActive()) baseState = liveConnById.get("").conn_state;
    } else if (liveConnById.has(id) && isFleetRolloutActive()) {
      baseState = liveConnById.get(id).conn_state;
    }

    const ri = isFleetRolloutActive() ? getActiveRolloutItem(id) : null;
    if (!ri) return baseState;
    if (ri.status === "updating") return baseState === "offline" ? "offline" : "updating";
    if (ri.status === "restarting") {
      if (baseState === "offline" || baseState === "reconnecting") return baseState;
      if (ri.restartDeadline && Date.now() >= ri.restartDeadline) return "offline";
      return "restarting";
    }
    return baseState;
  }

  function buildFleetItems(st) {
    const sseMachines = Array.isArray(shared.state?.machines) ? shared.state.machines : [];
    const sseById = new Map(sseMachines.map((m) => [m.local ? "" : String(m.id || ""), m]));
    const primaryLive = sseById.get("");
    const primaryFallback = {
      id: "",
      online: (st?.primary ? st.primary.online !== false : true) && shared.state?.ok !== false,
      conn_state: st?.primary?.conn_state || primaryLive?.conn_state || "",
    };
    const items = [{ ...primaryFallback, effectiveState: getMachineConnState("", primaryFallback) }];
    const remotes = Array.isArray(st?.machines) ? st.machines : sseMachines.filter((m) => !m.local);
    for (const m of remotes) {
      const id = String(m.id || "");
      const sse = sseById.get(id);
      const fb = { id, online: sse ? Boolean(sse.online) : Boolean(m.online), conn_state: sse?.conn_state || m.conn_state || "" };
      items.push({ ...fb, effectiveState: getMachineConnState(id, fb) });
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
    const effective = getMachineConnState(id, { conn_state: connState, online: connState === "online" });
    const ri = isFleetRolloutActive() ? getActiveRolloutItem(id) : null;
    return MODEL().renderConnRightHTML({ id, effective, ri, rolloutLatest: rollout?.latest || "", rolloutBusy, latencyMs, isPrimary, t, esc, ico });
  }

  function renderHaPopFooterHTML(st, hasUpdate) {
    return MODEL().renderHaPopFooterHTML({
      rollout, rolloutActive: isFleetRolloutActive(), rolloutBusy, hasUpdate, t, esc, ico,
      verText: st?.primary?.version || shared.lastDevices?.hub?.version || "",
      latestVer: st?.primary?.latest || shared.lastDevices?.latest || rollout?.latest || "",
    });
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

  async function apiWithTimeout(path, opts, timeoutMs) {
    const ac = new AbortController();
    const timer = setTimeout(() => ac.abort(), timeoutMs);
    timer?.unref?.();
    try {
      return await (0, shared.api)(path, { ...opts, signal: ac.signal });
    } finally {
      clearTimeout(timer);
    }
  }

  function findVersionEntry(v, item) {
    if (Array.isArray(v?.machines)) {
      const hit = v.machines.find((x) => (x.local ? "" : String(x.id || "")) === item.id);
      if (hit) return hit;
    }
    if (item.local && v?.version) return { id: "", local: true, online: true, version: v.version, conn_state: "online" };
    return null;
  }

  async function probeMachineVersion(item, timeoutMs = VERSION_TIMEOUT_MS) {
    const v = await apiWithTimeout("/api/version", {}, timeoutMs);
    recordLiveVersionMachines(v?.machines);
    return findVersionEntry(v, item);
  }

  async function waitForMachineVersion(item, targetVer) {
    const deadline = Date.now() + WAIT_TIMEOUT_MS;
    while (Date.now() < deadline) {
      await (0, shared.sleep)(POLL_INTERVAL_MS);
      const rem = deadline - Date.now();
      if (rem <= 0) break;
      try {
        const live = await probeMachineVersion(item, Math.min(VERSION_TIMEOUT_MS, Math.max(1000, rem)));
        if (live?.online && live.version === targetVer) return;
      } catch (err) {
        if (err?.status === 401 || err?.message === "unauthorized") throw err;
      }
    }
    throw new Error(t("upd.errTimeout", null, "等待重启超时"));
  }

  async function waitAndSettleRestart(itemId, item, targetVer) {
    if (item.local) shared.notePlannedHubRestart?.();
    setItemState(itemId, "restarting");
    try {
      await waitForMachineVersion(item, targetVer);
      if (item.local) shared.clearPlannedHubRestart?.();
      setItemState(itemId, "done");
    } catch (waitErr) {
      setItemState(itemId, "failed", waitErr?.message || String(waitErr));
    }
  }

  async function upgradeSingleItem(itemId, targetVer, checkFirst = false) {
    const item = getActiveRolloutItem(itemId);
    if (!item) return;
    if (checkFirst) {
      try {
        const live = await probeMachineVersion(item);
        if (live?.online && live.version === targetVer) return setItemState(itemId, "done");
        if (live && MODEL().normalizeConnState(live) === "restarting") {
          return await waitAndSettleRestart(itemId, item, targetVer);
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
      const res = await apiWithTimeout(url, { method: "POST", body: {} }, UPDATE_POST_TIMEOUT_MS);
      if (res?.latest) return setItemState(itemId, "done");
      await waitAndSettleRestart(itemId, item, targetVer);
    } catch (err) {
      if (err?.status === 409) return await waitAndSettleRestart(itemId, item, targetVer);
      // Before marking failed on timeout/dropped response, probe live version so we
      // never blindly re-issue an update that already succeeded or started restarting.
      if (err?.name === "AbortError" || !err?.status) {
        try {
          const live = await probeMachineVersion(item);
          if (live?.online && live.version === targetVer) return setItemState(itemId, "done");
          if ((live && MODEL().normalizeConnState(live) === "restarting")
            || (item.local && shared.primarySSEConnState?.() === "restarting")) {
            return await waitAndSettleRestart(itemId, item, targetVer);
          }
        } catch {}
      }
      const msg = err?.name === "AbortError"
        ? t("upd.errRequestTimeout", null, "更新请求超时")
        : (err?.message || String(err));
      setItemState(itemId, "failed", msg);
    }
  }

  async function executeRolloutPhases(checkFirst = false) {
    if (!rollout || rolloutBusy) return;
    rolloutBusy = true;
    refreshAllSurfaces();
    try {
      const pending = (x) => x.status === "queued" || x.status === "updating" || x.status === "restarting";
      for (const id of rollout.items.filter((x) => x.phase === 1 && pending(x)).map((x) => x.id)) {
        await upgradeSingleItem(id, rollout.latest, checkFirst);
        if (getActiveRolloutItem(id)?.status === "failed") break;
      }
      if (!rollout.items.some((x) => x.phase === 1 && x.status === "failed")) {
        const p2 = rollout.items.filter((x) => x.phase === 2 && pending(x)).map((x) => x.id);
        if (p2.length) await Promise.allSettled(p2.map((id) => upgradeSingleItem(id, rollout.latest, checkFirst)));
        for (const id of rollout.items.filter((x) => x.phase === 3 && pending(x)).map((x) => x.id)) {
          await upgradeSingleItem(id, rollout.latest, checkFirst);
        }
      }

      const s = MODEL().rolloutStats(rollout);
      if (s.allDone) {
        try { localStorage.removeItem(STORAGE_KEY); } catch {}
        const msg = s.skipped > 0
          ? t("upd.doneWithSkipped", { n: s.done, ver: rollout.latest, skipped: s.skipped }, `${s.done} 台已升至 ${rollout.latest} · ${s.skipped} 台离线跳过`)
          : t("upd.allDone", { n: s.done, ver: rollout.latest }, `${s.done} 台已升至 ${rollout.latest}`);
        toastIfCollapsed(msg);
        void shared.checkUpdates?.(true);
        void shared.loadHAStatus?.({ refresh: true, force: true });
        if (shared.view === "devices") void shared.loadDevices?.();
      } else if (s.failed > 0) {
        saveRollout();
        toastIfCollapsed(t("upd.failSummary", { ok: s.done, target: s.target, fail: s.failed }, `${s.done}/${s.target} 完成 · ${s.failed} 失败`), "attn");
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
      const v = await apiWithTimeout("/api/version?refresh=1", {}, VERSION_TIMEOUT_MS);
      recordLiveVersionMachines(v?.machines);
      const plan = MODEL().planFleetRollout(v.machines || [], v.latest || "", shared.sup?.router?.machine || "");
      if (!plan.targetCount) {
        rollout = null;
        saveRollout();
        if (!plan.knownLatest || plan.unknownCount > 0) {
          (0, shared.toast)(t("upd.errVersionUnknown", null, "未能确认最新版本，请稍后重试"), "attn");
        } else if (plan.skippedCount > 0) {
          (0, shared.toast)(t("upd.errOnlyOffline", { n: plan.skippedCount }, `${plan.skippedCount} 台机器离线，暂无可更新的在线机器`), "attn");
        } else {
          (0, shared.toast)(t("dev.fleetAllLatest", null, "都已经是最新版"));
        }
        void shared.checkUpdates?.(true);
        void shared.loadHAStatus?.({ refresh: true, force: true });
        return;
      }
      rollout = { latest: plan.latest, startedAt: Date.now(), updatedAt: Date.now(), items: plan.items, dismissedDone: false };
      saveRollout();
      rolloutBusy = false;
      await executeRolloutPhases(false);
    } catch (err) {
      const msg = err?.name === "AbortError" ? t("upd.errRequestTimeout", null, "更新请求超时") : (err?.message || t("side.updateFail", null, "更新失败"));
      (0, shared.toast)(msg, "attn");
    } finally {
      rolloutBusy = false;
      refreshAllSurfaces();
    }
  }

  async function retryFailed(singleId = null) {
    if (!rollout || rolloutBusy) return;
    let changed = false;
    for (const item of rollout.items) {
      if (item.status === "failed" && (singleId === null || item.id === singleId)) {
        item.status = "queued";
        item.error = "";
        delete item.restartDeadline;
        clearGraceTimer(item.id);
        changed = true;
      }
    }
    if (!changed) return;
    saveRollout();
    // Run all queued items in phase order: retrying failed Hub auto-continues
    // into queued nodes, while retrying one failed node leaves other failed nodes untouched.
    await executeRolloutPhases(true);
  }

  async function resumeRolloutIfNeeded() {
    if (rolloutBusy || resumeAttempted) return;
    const saved = loadSavedRollout();
    if (!saved) return;
    resumeAttempted = true;
    rollout = saved;
    for (const item of rollout.items) {
      if (item.status === "restarting" && item.restartDeadline) armGraceTimer(item.id, item.restartDeadline);
    }
    refreshAllSurfaces();

    let v = null;
    const hubDeadline = Date.now() + WAIT_TIMEOUT_MS;
    while (Date.now() < hubDeadline) {
      const rem = hubDeadline - Date.now();
      if (rem <= 0) break;
      try {
        v = await apiWithTimeout("/api/version", {}, Math.min(VERSION_TIMEOUT_MS, Math.max(1000, rem)));
        recordLiveVersionMachines(v?.machines);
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
    if (s.running) await executeRolloutPhases(true);
    else {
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
    const list = Array.isArray(shared.state?.machines) ? shared.state.machines : null;
    if (!list) { syncConnUpdateFooterUI(); return; }
    const byId = new Map();
    for (const m of list) {
      const id = m.local ? "" : String(m.id || "");
      byId.set(id, m);
      liveConnById.set(id, { online: Boolean(m.online), conn_state: MODEL().normalizeConnState(m) });
    }
    if (rollout && !rolloutBusy) {
      for (const item of rollout.items) {
        const live = byId.get(item.id);
        if (!live) continue;
        if (live.online && rollout.latest && live.version === rollout.latest && item.status !== "up_to_date") {
          if (item.local) shared.clearPlannedHubRestart?.();
          item.status = "done"; item.error = ""; delete item.restartDeadline; clearGraceTimer(item.id);
        } else if (MODEL().normalizeConnState(live) === "restarting" && item.status === "queued") {
          item.status = "restarting";
        }
      }
      if (MODEL().rolloutStats(rollout).allDone) { try { localStorage.removeItem(STORAGE_KEY); } catch {} }
    }
    syncConnUpdateFooterUI();
  }

  function handleConnUpdateAction(act, actEl) {
    if (act === "update-all") { void startUpdateAll(); return true; }
    if (act === "retry-failed") { void retryFailed(null); return true; }
    if (act === "retry-one") { void retryFailed(actEl?.dataset?.machineId ?? ""); return true; }
    if (act === "update-done-dismiss") {
      for (const id of [...graceTimers.keys()]) clearGraceTimer(id);
      liveConnById.clear();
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
