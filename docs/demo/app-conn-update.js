/* Connection popover Variant A Update All & unified Hub-driven upgrade progress.
   Single source of truth: reads Hub's `upgrade` snapshot from SSE state frames,
   /api/ha/status, and /api/version — zero browser-local rollout counting. */
duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get getFleetConnSummary() { return getFleetConnSummary; },
    get getMachineConnState() { return getMachineConnState; },
    get connDotClass() { return connDotClass; },
    get connBadgeInfo() { return connBadgeInfo; },
    get renderConnRightHTML() { return renderConnRightHTML; },
    get renderConnSubErrorHTML() { return renderConnSubErrorHTML; },
    get renderHaPopFooterHTML() { return renderHaPopFooterHTML; },
    get renderFleetUpgradeBannerHTML() { return renderFleetUpgradeBannerHTML; },
    get syncConnUpdateFooterUI() { return syncConnUpdateFooterUI; },
    get handleConnUpdateAction() { return handleConnUpdateAction; },
    get getActiveRolloutItem() { return getActiveRolloutItem; },
    get isFleetRolloutActive() { return isFleetRolloutActive; },
    get onConnUpdateStateFrame() { return onConnUpdateStateFrame; },
    get setFooterConnStyleOverride() { return setFooterConnStyleOverride; },
  };

  const WAIT_TIMEOUT_MS = 3 * 60 * 1000;
  const VERSION_TIMEOUT_MS = 15 * 1000;
  const UPDATE_POST_TIMEOUT_MS = 90 * 1000;
  const POLL_INTERVAL_MS = 1500;
  const RECENT_DONE_PILL_MS = 30 * 1000;
  const DISPATCH_OWNER_KEY = "duomu.upgradeDispatch.v1";
  const DISPATCH_OWNER_TTL_MS = 30 * 60 * 1000;
  const MODEL = () => globalThis.duomuConnState;
  const t = (key, vars, fb) => globalThis.DuomuI18n?.t(key, vars, fb) ?? fb ?? key;
  const esc = (v) => (0, shared.esc)(v);
  const ico = (name, cls = "") => globalThis.duomuIcons?.svg?.(name, cls) || "";

  let hubUpgrade = null;
  let dispatchBusy = false;
  let footerStyleOverride = "";
  let lastAllDoneKey = "";
  let donePillTimer = 0;
  const liveConnById = new Map();

  function readDispatchOwner() {
    try {
      const parsed = JSON.parse(globalThis.sessionStorage?.getItem(DISPATCH_OWNER_KEY) || "null");
      if (!parsed || typeof parsed !== "object") return null;
      if (Date.now() - Number(parsed.startedAt || 0) > DISPATCH_OWNER_TTL_MS) { clearDispatchOwner(); return null; }
      return parsed;
    } catch { return null; }
  }
  const markDispatchOwner = (target, run) => { try { globalThis.sessionStorage?.setItem(DISPATCH_OWNER_KEY, JSON.stringify({ target: String(target || ""), run, startedAt: Date.now() })); } catch {} };
  const clearDispatchOwner = () => { try { globalThis.sessionStorage?.removeItem(DISPATCH_OWNER_KEY); } catch {} };

  function setFooterConnStyleOverride(style) {
    footerStyleOverride = style === "split-count" || style === "yellow-total" ? style : "";
    shared.renderSide?.(); shared.renderHaPopover?.();
  }
  const activeFooterStyle = () => footerStyleOverride || MODEL()?.FOOTER_CONN_STYLE || "split-count";
  const isHaPopOpen = () => { const pop = (0, shared.$)("#ha-pop"); return Boolean(pop && !pop.hidden); };
  const toastIfCollapsed = (msg, tone) => { if (!isHaPopOpen()) (0, shared.toast)(msg, tone); };

  const getActiveRolloutItem = (machineId) => (
    hubUpgrade?.items?.find((x) => x.id === (machineId ? String(machineId) : "")) || null
  );
  const isFleetRolloutActive = () => {
    if (!hubUpgrade) return false;
    const s = MODEL().rolloutStats(hubUpgrade);
    return s.running || s.failed > 0 || s.allDone;
  };
  const refreshAllSurfaces = () => {
    syncConnUpdateFooterUI();
    shared.renderSide?.();
    shared.renderHaPopover?.();
    shared.drawFleetUp?.();
    shared.updateMobileBadges?.();
  };

  function applyHubUpgrade(raw, { fromSSE = false } = {}) {
    const next = MODEL().normalizeUpgradeSnapshot(raw);
    const prevKey = hubUpgrade ? JSON.stringify(hubUpgrade) : "";
    const nextKey = next ? JSON.stringify(next) : "";
    const changed = prevKey !== nextKey;
    if (!changed && !fromSSE) return;
    const prevStats = hubUpgrade ? MODEL().rolloutStats(hubUpgrade) : null;
    hubUpgrade = next;
    const nextStats = hubUpgrade ? MODEL().rolloutStats(hubUpgrade) : null;

    if (nextStats?.allDone) {
      clearDispatchOwner();
      const doneSig = `${hubUpgrade.latest}:${nextStats.done}:${nextStats.skipped}:${nextStats.unknown}`;
      if (doneSig !== lastAllDoneKey) {
        lastAllDoneKey = doneSig;
        if (prevStats && (prevStats.running || prevStats.failed > 0 || !prevStats.allDone)) {
          toastIfCollapsed(MODEL().formatRolloutDoneText(nextStats, hubUpgrade.latest, t));
        }
        void shared.checkUpdates?.(true);
        void shared.loadHAStatus?.({ refresh: true, force: true });
        if (shared.view === "devices") void shared.loadDevices?.();
      }
    } else if (nextStats && nextStats.failed > 0 && !nextStats.running) {
      clearDispatchOwner();
    } else if (!next) {
      lastAllDoneKey = "";
    }

    if (changed) {
      syncConnUpdateFooterUI();
      shared.renderHaPopover?.();
      shared.drawFleetUp?.();
      shared.updateMobileBadges?.();
      if (!fromSSE) shared.renderSide?.();
    }
    maybeResumeOwnedDispatch();
  }

  function maybeResumeOwnedDispatch() {
    if (dispatchBusy || !hubUpgrade) return;
    const owner = readDispatchOwner();
    if (!owner) return;
    const s = MODEL().rolloutStats(hubUpgrade);
    if (s.allDone || s.failed > 0 || s.hubBlocked || s.waiting === 0) {
      if (s.allDone || s.failed > 0 || s.waiting === 0) clearDispatchOwner();
      return;
    }
    // Wait until any in-flight download/restart finishes before sending the next phase.
    if (s.downloading > 0 || s.restarting > 0) return;
    const waitingItems = (hubUpgrade.items || []).filter((x) => !x.standby && x.status === "waiting");
    if (!waitingItems.length) return;
    void dispatchPhases(waitingItems, hubUpgrade.latest || owner.target || "");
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

  // Unified connection state derived from Hub's conn_state + Hub's upgrade snapshot.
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
    if (ri.status === "downloading" || ri.status === "updating") {
      return baseState === "offline" ? "offline" : "downloading";
    }
    if (ri.status === "restarting") {
      if (baseState === "offline" || baseState === "reconnecting") return baseState;
      const dl = ri.deadline ? Date.parse(ri.deadline) : 0;
      if (dl > 0 && Date.now() >= dl) return "offline";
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
    return MODEL().renderConnRightHTML({
      id, effective, ri,
      rolloutLatest: hubUpgrade?.latest || "",
      rolloutBusy: dispatchBusy,
      latencyMs, isPrimary, t, esc, ico,
    });
  }

  function renderConnSubErrorHTML(machineId, isPrimary) {
    const id = isPrimary ? "" : String(machineId || "");
    const ri = isFleetRolloutActive() ? getActiveRolloutItem(id) : null;
    return MODEL().renderConnSubErrorHTML(ri, t, esc);
  }

  function renderHaPopFooterHTML(st, hasUpdate) {
    return MODEL().renderHaPopFooterHTML({
      rollout: hubUpgrade,
      rolloutActive: isFleetRolloutActive(),
      rolloutBusy: dispatchBusy,
      hasUpdate, t, esc, ico,
      verText: st?.primary?.version || shared.lastDevices?.hub?.version || "",
      latestVer: st?.primary?.latest || shared.lastDevices?.latest || hubUpgrade?.latest || "",
    });
  }

  function renderFleetUpgradeBannerHTML(r, outdated) {
    return MODEL().renderFleetUpgradeBannerHTML({
      rollout: hubUpgrade,
      rolloutActive: isFleetRolloutActive(),
      rolloutBusy: dispatchBusy,
      outdated,
      latestVer: r?.latest || hubUpgrade?.latest || "",
      t, esc, ico,
    });
  }

  function syncConnUpdateFooterUI() {
    const updBtn = (0, shared.$)("#update-note");
    const sideFoot = (0, shared.$)(".side-foot");
    if (!updBtn) return;
    updBtn.classList.remove("is-updating", "is-failed", "is-done");
    let wide = false;
    if (donePillTimer) { clearTimeout(donePillTimer); donePillTimer = 0; }

    if (hubUpgrade && isFleetRolloutActive()) {
      const s = MODEL().rolloutStats(hubUpgrade);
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
        // Keep a brief green completion pill visible for fast restarts (1-4s) so
        // users watching a collapsed footer clearly see the upgrade finished.
        const doneAt = hubUpgrade.updatedAt ? Date.parse(hubUpgrade.updatedAt) : 0;
        const rem = doneAt > 0 ? (doneAt + RECENT_DONE_PILL_MS - Date.now()) : RECENT_DONE_PILL_MS;
        if (rem > 0) {
          const tag = MODEL().shortVerTag(hubUpgrade.latest);
          updBtn.hidden = false;
          updBtn.classList.add("is-done");
          updBtn.textContent = tag
            ? t("upd.stDone", { ver: tag }, `已升至 ${tag}`)
            : t("upd.stDonePlain", null, "已完成");
          wide = true;
          donePillTimer = setTimeout(() => { donePillTimer = 0; syncConnUpdateFooterUI(); shared.updateMobileBadges?.(); }, rem);
          donePillTimer?.unref?.();
        } else {
          updBtn.hidden = true;
          updBtn.textContent = t("side.updateNote", null, "有新版");
        }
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
    try { return await (0, shared.api)(path, { ...opts, signal: ac.signal }); } finally { clearTimeout(timer); }
  }

  function findVersionEntry(v, item) {
    const hit = Array.isArray(v?.machines) ? v.machines.find((x) => (x.local ? "" : String(x.id || "")) === item.id) : null;
    if (hit) return hit;
    return (item.local && v?.version) ? { id: "", local: true, online: true, version: v.version, conn_state: "online" } : null;
  }

  async function probeVersion(timeoutMs = VERSION_TIMEOUT_MS) {
    const v = await apiWithTimeout("/api/version", {}, timeoutMs);
    recordLiveVersionMachines(v?.machines);
    if (v && "upgrade" in v) applyHubUpgrade(v.upgrade, { fromSSE: false });
    else if (v) clearDispatchOwner();
    return v;
  }

  async function waitForMachineSettled(item, targetVer) {
    const deadline = Date.now() + WAIT_TIMEOUT_MS;
    while (Date.now() < deadline) {
      await (0, shared.sleep)(POLL_INTERVAL_MS);
      const rem = deadline - Date.now();
      if (rem <= 0) break;
      try {
        const v = await probeVersion(Math.min(VERSION_TIMEOUT_MS, Math.max(1000, rem)));
        const live = findVersionEntry(v, item);
        const upItem = getActiveRolloutItem(item.id);
        if (upItem?.status === "done" || (live?.online && targetVer && live.version === targetVer)) {
          if (item.local) shared.clearPlannedHubRestart?.();
          return true;
        }
        if (upItem?.status === "failed") return false;
      } catch (err) {
        if (err?.status === 401 || err?.message === "unauthorized") throw err;
      }
    }
    return false;
  }

  // The hub runs one upgrade at a time and answers this to any other run.
  const isOtherUpgrade = (err) => err?.code === "upgrade_running";

  async function triggerSingleUpdate(item, targetVer, run) {
    const qs = new URLSearchParams({ run });
    if (!item.local) qs.set("machine", item.id);
    if (targetVer) qs.set("tag", targetVer);
    const url = `/api/update?${qs}`;

    try {
      const res = await apiWithTimeout(url, { method: "POST", body: {} }, UPDATE_POST_TIMEOUT_MS);
      if (res?.latest) {
        try { await probeVersion(); } catch {}
        return true;
      }
      if (item.local) shared.notePlannedHubRestart?.();
      return await waitForMachineSettled(item, targetVer);
    } catch (err) {
      if (isOtherUpgrade(err)) throw err;
      if (err?.status === 409) {
        if (item.local) shared.notePlannedHubRestart?.();
        return await waitForMachineSettled(item, targetVer);
      }
      try {
        const v = await probeVersion();
        const live = findVersionEntry(v, item);
        const upItem = getActiveRolloutItem(item.id);
        if (upItem?.status === "done" || (live?.online && targetVer && live.version === targetVer)) return true;
        if (upItem?.status === "restarting" || (item.local && shared.primarySSEConnState?.() === "restarting")) {
          return await waitForMachineSettled(item, targetVer);
        }
        if (upItem?.status === "failed") return false;
      } catch {}
      const msg = err?.name === "AbortError"
        ? t("upd.errRequestTimeout", null, "更新请求超时")
        : (err?.message || t("side.updateFail", null, "更新失败"));
      (0, shared.toast)(msg, "attn");
      return false;
    }
  }

  async function dispatchPhases(items, targetVer) {
    if (!items.length || dispatchBusy) return;
    dispatchBusy = true;
    // A reloaded tab goes on with the run it started.
    const run = readDispatchOwner()?.run || `web-${Date.now().toString(36)}-${Math.random().toString(36).slice(2)}`;
    markDispatchOwner(targetVer, run);
    refreshAllSurfaces();
    try {
      const p1 = items.filter((x) => x.phase === 1);
      for (const item of p1) {
        const ok = await triggerSingleUpdate(item, targetVer, run);
        if (!ok) {
          try { await probeVersion(); } catch {}
          clearDispatchOwner();
          return;
        }
      }
      const p2 = items.filter((x) => x.phase === 2);
      const results = await Promise.allSettled(p2.map((item) => triggerSingleUpdate(item, targetVer, run)));
      const refused = results.find((x) => isOtherUpgrade(x.reason));
      if (refused) throw refused.reason;
      const p3 = items.filter((x) => x.phase === 3);
      for (const item of p3) await triggerSingleUpdate(item, targetVer, run);
      try { await probeVersion(); } catch {}
      const s = hubUpgrade ? MODEL().rolloutStats(hubUpgrade) : null;
      if (s && s.failed > 0) {
        toastIfCollapsed(t("upd.failSummary", { ok: s.done, target: s.target, fail: s.failed }, `${s.done}/${s.target} 完成 · ${s.failed} 失败`), "attn");
      }
      if (!s || s.allDone || s.failed > 0 || s.waiting === 0) clearDispatchOwner();
    } catch (err) {
      if (!isOtherUpgrade(err)) throw err;
      clearDispatchOwner();
      (0, shared.toast)(err.message, "attn");
    } finally {
      dispatchBusy = false;
      // Without this the hub keeps the run for a while after its last request.
      apiWithTimeout(`/api/update/run?${new URLSearchParams({ run })}`, { method: "DELETE" }, VERSION_TIMEOUT_MS)
        .catch((err) => console.warn("release upgrade run", err));
      refreshAllSurfaces();
    }
  }

  async function startUpdateAll() {
    if (dispatchBusy) return;
    dispatchBusy = true;
    refreshAllSurfaces();
    try {
      const v = await apiWithTimeout("/api/version?refresh=1", {}, VERSION_TIMEOUT_MS);
      recordLiveVersionMachines(v?.machines);
      if (v && "upgrade" in v) applyHubUpgrade(v.upgrade, { fromSSE: false });
      const plan = MODEL().planFleetRollout(v.machines || [], v.latest || "", shared.sup?.router?.machine || "");
      const queued = plan.items.filter((x) => x.status === "waiting");
      if (!queued.length) {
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
      dispatchBusy = false;
      await dispatchPhases(queued, plan.latest);
    } catch (err) {
      const msg = err?.name === "AbortError" ? t("upd.errRequestTimeout", null, "更新请求超时") : (err?.message || t("side.updateFail", null, "更新失败"));
      (0, shared.toast)(msg, "attn");
    } finally {
      dispatchBusy = false;
      refreshAllSurfaces();
    }
  }

  async function retryFailed(singleId = null) {
    if (!hubUpgrade || dispatchBusy) return;
    const targetVer = hubUpgrade.latest || "";
    const failed = hubUpgrade.items.filter((x) => x.status === "failed" && (singleId === null || x.id === singleId));
    if (!failed.length) return;
    // If retrying Primary Hub (phase 1), also continue into waiting downstream nodes once Hub succeeds.
    const retryingHub = failed.some((x) => x.phase === 1);
    const waiting = retryingHub ? hubUpgrade.items.filter((x) => x.status === "waiting") : [];
    const batch = [...failed, ...waiting].sort((a, b) => a.phase - b.phase || a.name.localeCompare(b.name));
    await dispatchPhases(batch, targetVer);
  }

  async function dismissDone() {
    clearDispatchOwner(); liveConnById.clear(); hubUpgrade = null; lastAllDoneKey = "";
    if (shared.state && "upgrade" in shared.state) shared.state.upgrade = null;
    if (donePillTimer) { clearTimeout(donePillTimer); donePillTimer = 0; }
    const updBtn = (0, shared.$)("#update-note");
    if (updBtn) { updBtn.hidden = true; updBtn.classList.remove("is-done"); }
    refreshAllSurfaces();
    try { await apiWithTimeout("/api/update/dismiss", { method: "POST", body: {} }, VERSION_TIMEOUT_MS); } catch {}
    void shared.checkUpdates?.(true);
    refreshAllSurfaces();
  }

  function onConnUpdateStateFrame() {
    const list = Array.isArray(shared.state?.machines) ? shared.state.machines : null;
    if (list) {
      for (const m of list) {
        const id = m.local ? "" : String(m.id || "");
        liveConnById.set(id, { online: Boolean(m.online), conn_state: MODEL().normalizeConnState(m) });
      }
    }
    if (shared.state && shared.state !== shared.initialPaneState) {
      applyHubUpgrade(shared.state.upgrade || null, { fromSSE: true });
    }
    syncConnUpdateFooterUI();
  }

  function handleConnUpdateAction(act, actEl) {
    if (act === "update-all") { void startUpdateAll(); return true; }
    if (act === "retry-failed") { void retryFailed(null); return true; }
    if (act === "retry-one") { void retryFailed(actEl?.dataset?.machineId ?? ""); return true; }
    if (act === "update-done-dismiss") { void dismissDone(); return true; }
    return false;
  }

  globalThis.DuomuI18n?.onChange?.(() => { refreshAllSurfaces(); });
  // P1-2: If this tab initiated Update All and refreshed mid-wave, fetch Hub's
  // authoritative snapshot so remaining waiting machines resume automatically.
  if (readDispatchOwner()) {
    const resumeTimer = setTimeout(() => {
      if (readDispatchOwner() && !dispatchBusy) void probeVersion().catch(() => {});
    }, 200);
    resumeTimer?.unref?.();
  }
});
