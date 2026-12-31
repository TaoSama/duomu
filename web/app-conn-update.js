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
    get syncFoldFooterPill() { return syncFoldFooterPill; },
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
  let knownLatestVer = "";
  let rolloutOwnsUpdateBtn = false;
  let lastRolloutActive = false;
  let devicesFreshAfterDone = true;
  let staleDevicesBeforeDone = null;
  let syncedDevicesMachines = null;
  let abortedWave = null;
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

  function noteKnownLatest(ver) {
    const v = String(ver || "").trim();
    if (v) knownLatestVer = v;
  }

  function currentKnownLatest() {
    let best = knownLatestVer;
    for (const cand of [shared.haStatus?.primary?.latest, shared.lastDevices?.latest, hubUpgrade?.latest]) {
      const v = String(cand || "").trim();
      if (v && (!best || MODEL().isReleaseOutdated(best, v))) best = v;
    }
    return best;
  }

  function currentKnownMachines() {
    const byId = new Map();
    const put = (id, online, version) => {
      const cur = byId.get(id);
      byId.set(id, { id, online: Boolean(online), version: String(version || cur?.version || "") });
    };
    if (devicesFreshAfterDone) {
      const devList = Array.isArray(syncedDevicesMachines)
        ? syncedDevicesMachines
        : (shared.lastDevices && typeof shared.machineList === "function" ? shared.machineList(shared.lastDevices) : []);
      for (const m of devList) {
        const local = Boolean(m.local || m.hub || m.id === "");
        put(local ? "" : String(m.id || ""), local ? true : m.online, m.version);
      }
      if (shared.haStatus?.primary) put("", shared.haStatus.primary.online !== false, shared.haStatus.primary.version);
      for (const m of shared.haStatus?.machines || []) put(String(m.id || ""), m.online, m.version);
    }
    for (const [id, info] of liveConnById.entries()) put(id, info.online, info.version);
    return [...byId.values()];
  }

  function hasLiveOutdatedMachine(latest = currentKnownLatest()) {
    if (!latest) return false;
    return currentKnownMachines().some((m) => m.online && MODEL().isReleaseOutdated(m.version, latest));
  }

  const getActiveRolloutItem = (machineId) => (
    hubUpgrade?.items?.find((x) => x.id === (machineId ? String(machineId) : "")) || null
  );
  const isFleetRolloutActive = () => {
    if (!hubUpgrade) return false;
    const s = MODEL().rolloutStats(hubUpgrade);
    if (s.running || s.failed > 0) return true;
    if (s.allDone) {
      return !MODEL().isCompletedRolloutSuperseded(hubUpgrade, {
        latestVer: currentKnownLatest(),
        machines: currentKnownMachines(),
      });
    }
    return false;
  };
  const refreshAllSurfaces = () => {
    syncConnUpdateFooterUI();
    shared.renderSide?.();
    shared.renderHaPopover?.();
    shared.drawFleetUp?.();
    shared.updateMobileBadges?.();
  };

  function isStaleAbortedWave(next) {
    if (!abortedWave || !next) return false;
    const s = MODEL().rolloutStats(next);
    if (!s.running) { abortedWave = null; return false; }
    const sameTarget = !abortedWave.target || !next.latest || next.latest === abortedWave.target;
    const sameRun = !abortedWave.run || !next.run || next.run === abortedWave.run;
    const nextAt = next.updatedAt ? Date.parse(next.updatedAt) || 0 : 0;
    const notNewer = !nextAt || !abortedWave.updatedAt || nextAt <= abortedWave.updatedAt;
    if (sameTarget && sameRun && notNewer && s.done <= abortedWave.done && s.failed <= abortedWave.failed) return true;
    abortedWave = null;
    return false;
  }

  function applyHubUpgrade(raw, { fromSSE = false } = {}) {
    const next = MODEL().normalizeUpgradeSnapshot(raw);
    if (isStaleAbortedWave(next)) {
      if (fromSSE && shared.state && "upgrade" in shared.state) shared.state.upgrade = null;
      return;
    }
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
        if (prevStats && !prevStats.allDone) {
          // Hold off superseding allDone with pre-rollout cached device lists
          // until the fresh /api/devices response triggered below returns.
          devicesFreshAfterDone = false;
          staleDevicesBeforeDone = shared.lastDevices || null;
          toastIfCollapsed(MODEL().formatRolloutDoneText(nextStats, hubUpgrade.latest, t));
        }
        void shared.checkUpdates?.(true);
        void shared.loadHAStatus?.({ refresh: true, force: true });
        if (shared.view === "devices") void shared.loadDevices?.();
      }
    } else if (nextStats && nextStats.failed > 0 && !nextStats.running) {
      devicesFreshAfterDone = true;
      staleDevicesBeforeDone = null;
      clearDispatchOwner();
    } else if (!next) {
      lastAllDoneKey = "";
      devicesFreshAfterDone = true;
      staleDevicesBeforeDone = null;
    } else {
      devicesFreshAfterDone = true;
      staleDevicesBeforeDone = null;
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
    const ownerRun = String(owner.run || "").trim();
    const waveRun = String(hubUpgrade.run || "").trim();
    if (!ownerRun) { clearDispatchOwner(); return; }
    // Only resume a wave we can positively identify as our own run; otherwise stay bystander.
    if (!waveRun) return;
    if (waveRun !== ownerRun) { clearDispatchOwner(); return; }
    if (owner.target && hubUpgrade.latest && owner.target !== hubUpgrade.latest) {
      clearDispatchOwner();
      return;
    }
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

  function recordLiveVersionMachines(machines, latest) {
    let changed = false;
    if (latest) {
      const prevLatest = knownLatestVer;
      noteKnownLatest(latest);
      if (knownLatestVer !== prevLatest) changed = true;
    }
    if (Array.isArray(machines)) {
      for (const m of machines) {
        const id = m.local ? "" : String(m.id || "");
        const st = MODEL().normalizeConnState(m);
        const ver = String(m.version || "");
        const prev = liveConnById.get(id);
        if (!prev || prev.conn_state !== st || prev.online !== Boolean(m.online) || (ver && prev.version !== ver)) changed = true;
        liveConnById.set(id, { online: Boolean(m.online), conn_state: st, version: ver || prev?.version || "" });
      }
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
  const connBadgeInfo = (m) => shared.fleetUnseen?.() && !m.hub
    ? { cls: "is-offline", text: t("ha.unseen", null, "看不到") }
    : MODEL().connBadgeInfo(m, t);

  function renderConnRightHTML(machineId, connState, latencyMs, isPrimary, latencyHTML = "") {
    const id = isPrimary ? "" : String(machineId || "");
    const effective = getMachineConnState(id, { conn_state: connState, online: connState === "online" });
    const ri = isFleetRolloutActive() ? getActiveRolloutItem(id) : null;
    return MODEL().renderConnRightHTML({
      id, effective, ri,
      rolloutLatest: hubUpgrade?.latest || "",
      rolloutBusy: dispatchBusy,
      latencyMs, latencyHTML, t, esc, ico,
    });
  }

  function renderConnSubErrorHTML(machineId, isPrimary) {
    const id = isPrimary ? "" : String(machineId || "");
    const ri = isFleetRolloutActive() ? getActiveRolloutItem(id) : null;
    return MODEL().renderConnSubErrorHTML(ri, t, esc);
  }

  function renderHaPopFooterHTML(st, hasUpdate) {
    let latestVer = currentKnownLatest();
    const stLatest = String(st?.primary?.latest || "").trim();
    if (stLatest && (!latestVer || MODEL().isReleaseOutdated(latestVer, stLatest))) latestVer = stLatest;
    return MODEL().renderHaPopFooterHTML({
      rollout: hubUpgrade,
      rolloutActive: isFleetRolloutActive(),
      rolloutBusy: dispatchBusy,
      hasUpdate, t, esc, ico,
      verText: st?.primary?.version || shared.lastDevices?.hub?.version || "",
      latestVer,
    });
  }

  function renderFleetUpgradeBannerHTML(r, outdated) {
    const outdatedFresh = Boolean(devicesFreshAfterDone && (!staleDevicesBeforeDone || r !== staleDevicesBeforeDone));
    return MODEL().renderFleetUpgradeBannerHTML({
      rollout: hubUpgrade,
      rolloutActive: isFleetRolloutActive(),
      rolloutBusy: dispatchBusy,
      outdated,
      outdatedFresh,
      latestVer: r?.latest || hubUpgrade?.latest || "",
      t, esc, ico,
    });
  }

  function syncConnUpdateFooterUI(devicesInfo) {
    if (devicesInfo && typeof devicesInfo === "object") {
      if (!devicesFreshAfterDone && (!staleDevicesBeforeDone || devicesInfo.raw !== staleDevicesBeforeDone)) {
        devicesFreshAfterDone = true;
        staleDevicesBeforeDone = null;
      }
      noteKnownLatest(devicesInfo.latest);
      if (Array.isArray(devicesInfo.machines)) {
        syncedDevicesMachines = devicesInfo.machines.map((m) => {
          const id = (m.local || m.hub || m.id === "") ? "" : String(m.id || "");
          const online = (m.local || m.hub) ? true : Boolean(m.online);
          return { id, online, version: String(m.version || "") };
        });
      }
    }

    const updBtn = (0, shared.$)("#update-note");
    const sideFoot = (0, shared.$)(".side-foot");
    const active = Boolean(hubUpgrade && isFleetRolloutActive());
    const activeChanged = active !== lastRolloutActive;
    lastRolloutActive = active;
    if (!updBtn) {
      if (activeChanged) { shared.renderHaPopover?.(); shared.drawFleetUp?.(); shared.updateMobileBadges?.(); }
      return;
    }
    updBtn.classList.remove("is-updating", "is-failed", "is-done");
    let wide = false;
    if (donePillTimer) { clearTimeout(donePillTimer); donePillTimer = 0; }

    if (active) {
      const s = MODEL().rolloutStats(hubUpgrade);
      if (s.running) {
        rolloutOwnsUpdateBtn = true;
        updBtn.hidden = false;
        updBtn.classList.add("is-updating");
        updBtn.textContent = t("side.updating", { done: s.done, target: s.target }, `升级中 ${s.done}/${s.target}`);
        wide = true;
      } else if (s.failed > 0) {
        rolloutOwnsUpdateBtn = true;
        updBtn.hidden = false;
        updBtn.classList.add("is-failed");
        updBtn.textContent = t("side.updateFail", null, "更新失败");
        wide = true;
      } else if (s.allDone) {
        rolloutOwnsUpdateBtn = true;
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
      if (rolloutOwnsUpdateBtn || (devicesInfo == null && hasLiveOutdatedMachine())) {
        rolloutOwnsUpdateBtn = false;
        updBtn.hidden = !hasLiveOutdatedMachine();
      }
    }

    if (sideFoot) {
      const sum = getFleetConnSummary();
      sideFoot.classList.toggle("has-update-pill", !updBtn.hidden);
      sideFoot.classList.toggle("has-wide-foot", wide || sum.isSplit);
    }
    if (activeChanged) { shared.renderHaPopover?.(); shared.drawFleetUp?.(); shared.updateMobileBadges?.(); }
    syncFoldFooterPill();
  }

  const FOLD_FOOT_MQ = "(min-width: 600px) and (max-width: 1000px) and (min-height: 501px) and (pointer: coarse)";
  // Default 268px sidebar => 267px .side-foot outer box; widths at or below default keep existing 4-icon narrow pill.
  const FOLD_DEFAULT_FOOT_W = 268;
  const FOLD_CHANGELOG_MARGIN = 4;
  const FOLD_CHANGELOG_HYST = 2;
  let foldFootMQ = null;
  let foldFootRO = null;
  let foldFootObserved = null;
  let foldFontsHooked = false;
  let foldMeasureProbe = null;
  const foldMeasureCache = new Map();

  function getFoldFootMQ() {
    if (foldFootMQ) return foldFootMQ;
    if (typeof window === "undefined" || typeof window.matchMedia !== "function") return null;
    foldFootMQ = window.matchMedia(FOLD_FOOT_MQ);
    foldFootMQ.addEventListener?.("change", () => syncFoldFooterPill());
    return foldFootMQ;
  }

  function pxNum(v, fb = 0) {
    const n = parseFloat(v);
    return Number.isFinite(n) ? n : fb;
  }

  function reserveRatioText(text) {
    // Pad numerator digits to match denominator length (e.g. "9/10 online" -> "88/10 online")
    // so live online/progress count changes across 9<->10 never flip pill or icon layout.
    return String(text || "").replace(/(\d+)\/(\d+)/g, (_, num, den) => `${"8".repeat(Math.max(num.length, den.length))}/${den}`);
  }

  function measurePillTextWidth(text, pillCS) {
    if (!text) return 0;
    const fontKey = `${pillCS.fontFamily}|${pillCS.fontSize}|${pillCS.fontWeight}|${pillCS.fontStyle}|${pillCS.fontVariantNumeric}|${pillCS.fontFeatureSettings}|${pillCS.letterSpacing}`;
    const cacheKey = `${fontKey}\0${text}`;
    if (foldMeasureCache.has(cacheKey)) return foldMeasureCache.get(cacheKey);
    if (typeof document === "undefined" || !document.body) return text.length * 8;
    if (!foldMeasureProbe || !foldMeasureProbe.isConnected) {
      foldMeasureProbe = document.createElement("span");
      foldMeasureProbe.setAttribute("aria-hidden", "true");
      foldMeasureProbe.style.cssText = "position:fixed;left:-9999px;top:-9999px;visibility:hidden;pointer-events:none;white-space:nowrap;contain:layout style;";
      document.body.appendChild(foldMeasureProbe);
    }
    foldMeasureProbe.style.fontFamily = pillCS.fontFamily;
    foldMeasureProbe.style.fontSize = pillCS.fontSize;
    foldMeasureProbe.style.fontWeight = pillCS.fontWeight;
    foldMeasureProbe.style.fontStyle = pillCS.fontStyle;
    foldMeasureProbe.style.fontVariantNumeric = pillCS.fontVariantNumeric;
    foldMeasureProbe.style.fontFeatureSettings = pillCS.fontFeatureSettings;
    foldMeasureProbe.style.letterSpacing = pillCS.letterSpacing;
    foldMeasureProbe.textContent = text;
    const w = Math.ceil(foldMeasureProbe.getBoundingClientRect().width || 0);
    if (foldMeasureCache.size > 64) foldMeasureCache.clear();
    foldMeasureCache.set(cacheKey, w);
    return w;
  }

  function measureFixedChildWidth(child, cs) {
    // Read untransformed CSS layout width first so rotating SVG spinners (.foot-pill-spin)
    // keep a constant 12px width instead of oscillating to 16.97px at 45deg.
    const cssW = parseFloat(cs.width);
    if (Number.isFinite(cssW) && cssW > 0) {
      if (cs.boxSizing === "border-box") return cssW;
      return cssW
        + pxNum(cs.paddingLeft) + pxNum(cs.paddingRight)
        + pxNum(cs.borderLeftWidth) + pxNum(cs.borderRightWidth);
    }
    if (typeof child.offsetWidth === "number" && child.offsetWidth > 0) return child.offsetWidth;
    return child.getBoundingClientRect?.().width || 0;
  }

  function setFoldChangelogShown(sideFoot, nextShown) {
    const cls = sideFoot?.classList;
    if (!cls || typeof cls.contains !== "function" || typeof cls.toggle !== "function") return;
    const shown = cls.contains("has-fold-changelog");
    if (shown === nextShown) return;
    const active = typeof document !== "undefined" ? document.activeElement : null;
    const hidingEl = nextShown
      ? (active?.id === "menu-fold-changelog" ? active : null)
      : (active?.id === "nav-changelog" ? active : null);
    cls.toggle("has-fold-changelog", nextShown);
    if (!hidingEl) return;
    if (hidingEl.id === "menu-fold-changelog") {
      const footMenu = (0, shared.$)("#foot-menu");
      if (footMenu && !footMenu.hidden) {
        const nextItem = [...footMenu.querySelectorAll('[role="menuitem"]')].find((item) => item.offsetParent !== null);
        nextItem?.focus({ preventScroll: true });
      }
    } else if (hidingEl.id === "nav-changelog") {
      (0, shared.$)("#foot-more")?.focus({ preventScroll: true });
    }
  }

  function ensureFoldFootObserver(sideFoot) {
    if (!sideFoot || typeof ResizeObserver !== "function") return;
    if (foldFootObserved === sideFoot) return;
    foldFootRO?.disconnect?.();
    foldFootObserved = sideFoot;
    foldFootRO = new ResizeObserver(() => syncFoldChangelogFit());
    foldFootRO.observe(sideFoot);
    if (!foldFontsHooked && typeof document !== "undefined" && typeof document.fonts?.ready?.then === "function") {
      foldFontsHooked = true;
      void document.fonts.ready.then(() => {
        foldMeasureCache.clear();
        syncFoldChangelogFit();
      });
    }
  }

  function syncFoldChangelogFit() {
    const sideFoot = (0, shared.$)(".side-foot");
    const link = (0, shared.$)("#nav-devices");
    const narrowEl = (0, shared.$)("#foot-pill-narrow");
    const wideEl = (0, shared.$)("#foot-pill-wide");
    if (!sideFoot || !link || !narrowEl || !wideEl) return;

    const isFold = Boolean(getFoldFootMQ()?.matches);
    if (!isFold) {
      sideFoot.classList?.remove?.("has-fold-wide-pill");
      setFoldChangelogShown(sideFoot, false);
      return;
    }
    if (typeof getComputedStyle !== "function" || typeof sideFoot.getBoundingClientRect !== "function") return;
    const actions = sideFoot.querySelector?.(".foot-actions");
    if (!actions) return;

    const footRect = sideFoot.getBoundingClientRect();
    if (!footRect || footRect.width <= 0) return;

    const shown = Boolean(sideFoot.classList?.contains?.("has-fold-changelog"));
    const wideShown = Boolean(sideFoot.classList?.contains?.("has-fold-wide-pill"));
    // Keep default width (268px sidebar => 267px footer) and narrower folded as before.
    const minFootW = shown ? FOLD_DEFAULT_FOOT_W : FOLD_DEFAULT_FOOT_W + FOLD_CHANGELOG_HYST;
    if (footRect.width <= minFootW) {
      sideFoot.classList.remove("has-fold-wide-pill");
      setFoldChangelogShown(sideFoot, false);
      return;
    }

    const footCS = getComputedStyle(sideFoot);
    const availW = footRect.width
      - pxNum(footCS.paddingLeft) - pxNum(footCS.paddingRight)
      - pxNum(footCS.borderLeftWidth) - pxNum(footCS.borderRightWidth);
    const footGap = pxNum(footCS.columnGap, pxNum(footCS.gap, 4));

    const pillCS = getComputedStyle(link);
    const pillGap = pxNum(pillCS.columnGap, pxNum(pillCS.gap, 5));
    let fixedW = 0;
    let fixedCount = 0;
    for (const child of link.children || []) {
      if (child === narrowEl || child === wideEl) continue;
      const cs = getComputedStyle(child);
      if (cs.display === "none") continue;
      fixedW += measureFixedChildWidth(child, cs) + pxNum(cs.marginLeft) + pxNum(cs.marginRight);
      fixedCount++;
    }
    const pillChromeW = fixedW
      + fixedCount * pillGap
      + pxNum(pillCS.paddingLeft) + pxNum(pillCS.paddingRight)
      + pxNum(pillCS.borderLeftWidth) + pxNum(pillCS.borderRightWidth);

    const moreBtn = (0, shared.$)("#foot-more");
    const iconW = moreBtn?.getBoundingClientRect?.().width || 32;
    let slotCount = 0;
    for (const child of actions.children || []) {
      if (child.hidden) continue;
      if (child.id !== "nav-changelog" && getComputedStyle(child).display === "none") continue;
      slotCount++;
    }
    const actionsWideW = slotCount * iconW + Math.max(0, slotCount - 1) * 2;
    const actionsNarrowW = slotCount * iconW;

    const wideNeededW = pillChromeW
      + measurePillTextWidth(reserveRatioText(wideEl.textContent), pillCS)
      + footGap + actionsWideW + FOLD_CHANGELOG_MARGIN;
    const narrowNeededW = pillChromeW
      + measurePillTextWidth(reserveRatioText(narrowEl.textContent), pillCS)
      + footGap + actionsNarrowW + FOLD_CHANGELOG_MARGIN;

    const fitsWide = wideShown
      ? availW >= wideNeededW - FOLD_CHANGELOG_HYST
      : availW >= wideNeededW + FOLD_CHANGELOG_HYST;
    const fitsNarrow = shown
      ? availW >= narrowNeededW - FOLD_CHANGELOG_HYST
      : availW >= narrowNeededW + FOLD_CHANGELOG_HYST;

    // Prefer showing #nav-changelog (shortening to narrow pill if wide text won't fit);
    // only fold #nav-changelog back into More if even the narrow pill cannot fit with 5 icons.
    sideFoot.classList.toggle("has-fold-wide-pill", fitsWide);
    setFoldChangelogShown(sideFoot, fitsWide || fitsNarrow);
  }

  function syncFoldFooterPill() {
    const link = (0, shared.$)("#nav-devices");
    const narrowEl = (0, shared.$)("#foot-pill-narrow");
    const wideEl = (0, shared.$)("#foot-pill-wide");
    if (!link || !narrowEl || !wideEl) return;
    const sideFoot = (0, shared.$)(".side-foot");
    const updBtn = (0, shared.$)("#update-note");
    const statusFull = (0, shared.$)("#herdr-status")?.textContent?.trim() || "";
    const waiting = shared.localState === shared.initialPaneState;
    const machines = Array.isArray(shared.state?.machines) && shared.state.machines.length
      ? shared.state.machines
      : [{ id: "", local: true, online: shared.state?.ok !== false }];
    const multi = machines.length > 1;
    const connSum = !waiting && multi ? getFleetConnSummary() : null;
    const total = connSum ? connSum.total : machines.length;
    const online = connSum
      ? connSum.activeTotal
      : machines.filter((m) => (m.local ? shared.state?.ok !== false : Boolean(m.online))).length;
    const unseen = Boolean(shared.haStatus?.sys === "standby" && shared.fleetUnseen?.());
    const partialOffline = !unseen && !waiting && multi && online > 0 && online < total && !connSum?.hasTransit;

    const st = shared.haStatus;
    const haSys = st && st.mode !== "single" && st.sys !== "healthy" && st.sys !== "single" ? st.sys : "";
    const haOutage = Boolean(link.classList?.contains?.("is-bad"));
    const warmName = st?.warm_standbys?.find?.((w) => w.id === st.active_warm_id)?.name || "";
    const haNote = haSys === "lagging"
      ? t("haFoot.laggingShort", null, "备机滞后")
      : haSys === "standby"
        ? t("haFoot.standbyShort", { standby: warmName || t("side.pillStandby", null, "接管") }, warmName || "备站接管")
        : "";
    const updVisible = Boolean(updBtn && !updBtn.hidden);
    const updUpdating = updVisible && Boolean(updBtn.classList?.contains?.("is-updating"));
    const updFailed = updVisible && Boolean(updBtn.classList?.contains?.("is-failed"));
    const updDone = updVisible && Boolean(updBtn.classList?.contains?.("is-done"));
    const updAvailable = updVisible && !updUpdating && !updFailed && !updDone;
    const fleetLabel = unseen ? "" : multi
      ? t("side.onlineComputers", { online, total }, `${online}/${total} 台电脑在线`)
      : statusFull;
    const joinNotes = (...parts) => parts.filter(Boolean).join(" · ");

    let mode = "normal";
    let tone = "";
    let narrowText = "";
    let wideText = "";
    let ariaLabel = fleetLabel;

    // Priority: sync/outage/switching -> failed -> updating -> offline / HA lag or standby -> done -> update -> normal
    if (waiting) {
      mode = "syncing";
      narrowText = "…";
      wideText = t("side.pillSyncing", null, "同步中…");
      ariaLabel = t("side.syncing", null, "正在同步电脑…");
    } else if (haOutage) {
      mode = "ha";
      tone = "bad";
      narrowText = t("side.pillDown", null, "断开");
      wideText = t("haFoot.downShort", null, "主服失联");
      ariaLabel = joinNotes(t("haFoot.down", null, "主服失联"), multi ? fleetLabel : "");
    } else if (haSys === "switching" && shared.haStatus?.failover?.state === "uncertain") {
      mode = "switching";
      tone = "attn";
      narrowText = t("side.pillSwitch", null, "切换");
      wideText = t("haFoot.unfinishedShort", null, "切换中断");
      ariaLabel = joinNotes(statusFull || wideText, multi ? fleetLabel : "");
    } else if (haSys === "switching") {
      mode = "switching";
      tone = "info";
      narrowText = t("side.pillSwitch", null, "切换");
      wideText = t("haFoot.switchingShort", null, "切主中…");
      ariaLabel = joinNotes(statusFull || t("haFoot.switchingShort", null, "切主中…"), multi ? fleetLabel : "");
    } else if (updFailed) {
      mode = "failed";
      tone = "bad";
      narrowText = t("upd.stFail", null, "失败");
      wideText = t("side.updateFail", null, "更新失败");
      ariaLabel = joinNotes(t("side.updateFail", null, "更新失败"), haNote, multi ? fleetLabel : "");
    } else if (updUpdating || connSum?.hasTransit) {
      const s = updUpdating && hubUpgrade ? MODEL().rolloutStats(hubUpgrade) : null;
      const ratio = s ? `${s.done}/${s.target}` : `${connSum ? connSum.steady : online}/${total}`;
      mode = "updating";
      tone = "info";
      narrowText = ratio;
      wideText = t("side.pillUpdating", { ratio }, `升级 ${ratio}`);
      const primaryAria = s
        ? t("side.updating", { done: s.done, target: s.target }, `升级中 ${s.done}/${s.target}`)
        : (updUpdating ? (updBtn.textContent?.trim() || statusFull) : statusFull);
      ariaLabel = joinNotes(primaryAria, haNote, multi ? fleetLabel : "");
    } else if (!online && !unseen) {
      mode = "offline";
      tone = "attn";
      narrowText = multi ? `0/${total}` : t("dev.offline", null, "离线");
      wideText = multi ? t("side.pillOfflineRatio", { online: 0, total }, `0/${total} 离线`) : t("dev.offline", null, "离线");
      const base = multi
        ? t("side.onlineComputers", { online: 0, total }, `0/${total} 台电脑在线`)
        : t("side.herdrDown", null, "herdr 不可用");
      ariaLabel = joinNotes(base, haNote, updAvailable ? t("side.updateNote", null, "有新版") : "");
    } else if (partialOffline) {
      mode = "offline";
      tone = "attn";
      narrowText = `${online}/${total}`;
      wideText = t("side.onlineShort", { online, total }, `${online}/${total} 在线`);
      ariaLabel = joinNotes(fleetLabel, haNote, updAvailable ? t("side.updateNote", null, "有新版") : "");
    } else if (haSys === "lagging") {
      mode = "ha-lagging";
      tone = "attn";
      narrowText = t("side.pillLagging", null, "滞后");
      wideText = t("haFoot.laggingShort", null, "备机滞后");
      ariaLabel = joinNotes(t("haFoot.laggingShort", null, "备机滞后"), multi ? fleetLabel : "", updAvailable ? t("side.updateNote", null, "有新版") : "");
    } else if (haSys === "standby") {
      mode = "ha-standby";
      tone = "attn";
      narrowText = t("side.pillStandby", null, "接管");
      wideText = haNote || t("side.pillStandby", null, "接管");
      ariaLabel = joinNotes(haNote, multi ? fleetLabel : "", updAvailable ? t("side.updateNote", null, "有新版") : "");
    } else if (updDone) {
      const tag = MODEL().shortVerTag(hubUpgrade?.latest || "");
      mode = "done";
      tone = "ok";
      narrowText = tag || t("upd.stDonePlain", null, "已完成");
      wideText = updBtn.textContent?.trim() || t("upd.stDonePlain", null, "已完成");
      ariaLabel = wideText;
    } else if (updAvailable) {
      mode = "update";
      tone = "attn";
      narrowText = multi ? `${online}/${total}` : `${online}`;
      wideText = multi
        ? t("side.pillUpdateReady", { online, total }, `${online}/${total} · 新版`)
        : t("side.updateNote", null, "有新版");
      ariaLabel = joinNotes(fleetLabel, t("side.updateNote", null, "有新版"));
    } else if (multi) {
      mode = "normal";
      tone = "";
      narrowText = `${online}/${total}`;
      wideText = t("side.onlineShort", { online, total }, `${online}/${total} 在线`);
      ariaLabel = fleetLabel;
    } else {
      const n = Array.isArray(shared.state?.agents) ? shared.state.agents.length : 0;
      mode = "single";
      tone = "";
      narrowText = `${n}`;
      wideText = t("side.agentCount", { n }, `${n} 个 agent`);
      ariaLabel = wideText;
    }

    const len = narrowText.length;
    const pillLen = len >= 7 ? "lg" : len >= 5 ? "md" : "sm";

    link.classList?.toggle?.("is-partial-offline", partialOffline);
    sideFoot?.classList?.toggle?.("is-pill-tight", pillLen === "md");
    sideFoot?.classList?.toggle?.("is-pill-dense", pillLen === "lg");
    if (link.dataset) {
      if (link.dataset.pillMode !== mode) link.dataset.pillMode = mode;
      if (link.dataset.pillTone !== tone) link.dataset.pillTone = tone;
      if (link.dataset.pillLen !== pillLen) link.dataset.pillLen = pillLen;
    }
    if (narrowEl.textContent !== narrowText) narrowEl.textContent = narrowText;
    if (wideEl.textContent !== wideText) wideEl.textContent = wideText;

    // Scope aria-label override strictly to foldable unfolded so desktop & ordinary phone stay identical to main.
    const isFold = Boolean(getFoldFootMQ()?.matches);
    if (isFold && ariaLabel) {
      if (link.getAttribute?.("aria-label") !== ariaLabel) link.setAttribute?.("aria-label", ariaLabel);
    } else if (link.hasAttribute?.("aria-label")) {
      link.removeAttribute?.("aria-label");
    }
    ensureFoldFootObserver(sideFoot);
    syncFoldChangelogFit();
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

  function syncStateUpgrade(v) {
    if (!v || !shared.state || shared.state === shared.initialPaneState) return;
    shared.state.upgrade = ("upgrade" in v) ? (v.upgrade || null) : null;
  }

  async function probeVersion(timeoutMs = VERSION_TIMEOUT_MS) {
    const v = await apiWithTimeout("/api/version", {}, timeoutMs);
    recordLiveVersionMachines(v?.machines, v?.latest);
    syncStateUpgrade(v);
    if (v && "upgrade" in v) applyHubUpgrade(v.upgrade, { fromSSE: false });
    else if (v) {
      if (hubUpgrade) applyHubUpgrade(null, { fromSSE: false });
      if (!dispatchBusy) clearDispatchOwner();
    }
    return v;
  }

  function isTargetReached(live, targetVer) {
    return Boolean(live?.online && targetVer && live.version && MODEL().isVersionAtLeast(live.version, targetVer));
  }

  // Skip only when the machine's live version already meets this wave's target.
  function isItemAlreadyUpdated(item, targetVer) {
    return isTargetReached(liveConnById.get(item.id), targetVer);
  }

  const isStandbyError = (err) => err?.code === "ha_fenced";

  function isSwitchedToStandby(v) {
    const role = String(v?.ha_role || shared.haStatus?.role || "").trim().toLowerCase();
    return role === "standby" || role === "fenced" || shared.haStatus?.sys === "standby";
  }

  function formatStandbyUpdateMsg(v) {
    const role = String(v?.ha_role || shared.haStatus?.role || "").trim().toLowerCase();
    const warm = (shared.haStatus?.warm_standbys || []).find((w) => w.id === shared.haStatus?.active_warm_id) || shared.haStatus?.warm_standbys?.[0];
    const sbName = String(warm?.name || "").trim();
    const sep = globalThis.DuomuI18n?.isEn?.() ? ": " : "：";
    const detail = (role === "fenced" && !sbName)
      ? t("ha.statusFenced", null, "已隔离")
      : t("haBanner.standbyTitle", { standby: sbName || t("ha.roleStandby", null, "温备") }, `当前运行在 ${sbName || "温备"}`);
    return `${t("side.updateFail", null, "更新失败")}${sep}${detail}`;
  }

  function clearStaleRolloutOnAbort() {
    if (hubUpgrade) {
      const s = MODEL().rolloutStats(hubUpgrade);
      abortedWave = {
        run: hubUpgrade.run || "",
        target: hubUpgrade.latest || "",
        updatedAt: hubUpgrade.updatedAt ? Date.parse(hubUpgrade.updatedAt) || 0 : 0,
        done: s.done,
        failed: s.failed,
      };
    }
    hubUpgrade = null;
    lastAllDoneKey = "";
    devicesFreshAfterDone = true;
    staleDevicesBeforeDone = null;
    if (shared.state && "upgrade" in shared.state) shared.state.upgrade = null;
    clearDispatchOwner();
    shared.clearPlannedHubRestart?.();
    refreshAllSurfaces();
  }

  // Non-update_failed 502/503/504 (excluding ha_fenced) and network/stream drops
  // leave the outcome uncertain until /api/version confirms it.
  function isUncertainUpdateError(err) {
    if (!err || isOtherUpgrade(err) || isStandbyError(err) || err.code === "update_failed") return false;
    if (err.status === 401 || err.message === "unauthorized" || err.name === "AbortError") return false;
    if (err.status === 502 || err.status === 503 || err.status === 504 || err.name === "TypeError") return true;
    return !err.status && err.message !== "the sign-in changed meanwhile" && err.message !== "signed out meanwhile";
  }

  async function waitForMachineSettled(item, targetVer, { uncertain = false, immediate = false } = {}) {
    const deadline = Date.now() + WAIT_TIMEOUT_MS;
    let first = true;
    let steadyOld = 0;
    while (true) {
      if (!(first && immediate)) {
        const waitRem = deadline - Date.now();
        if (waitRem <= 0) break;
        await (0, shared.sleep)(Math.min(POLL_INTERVAL_MS, waitRem));
      }
      first = false;
      const rem = deadline - Date.now();
      if (rem <= 0 && !immediate) break;
      try {
        const v = await probeVersion(Math.min(VERSION_TIMEOUT_MS, Math.max(1000, rem)));
        const live = findVersionEntry(v, item);
        const snapFromV = MODEL().normalizeUpgradeSnapshot(v?.upgrade);
        const upItem = snapFromV?.items?.find((x) => x.id === item.id) || getActiveRolloutItem(item.id);
        if (upItem?.status === "done" || isTargetReached(live, targetVer)) {
          if (item.local) shared.clearPlannedHubRestart?.();
          return { ok: true, reason: "done" };
        }
        if (upItem?.status === "failed") {
          if (item.local) shared.clearPlannedHubRestart?.();
          return { ok: false, reason: "failed" };
        }
        if (isSwitchedToStandby(v)) {
          if (item.local) shared.clearPlannedHubRestart?.();
          return { ok: false, reason: "standby", version: v };
        }
        if (upItem?.status === "restarting" && item.local) shared.notePlannedHubRestart?.();
        if (uncertain) {
          const inProgress = upItem?.status === "downloading"
            || upItem?.status === "restarting"
            || (item.local && shared.primarySSEConnState?.() === "restarting");
          if (!inProgress && live?.online) {
            if (++steadyOld >= 2) {
              if (item.local) shared.clearPlannedHubRestart?.();
              return { ok: false, reason: "not_started" };
            }
          } else {
            steadyOld = 0;
          }
        }
      } catch (err) {
        if (err?.status === 401 || err?.message === "unauthorized") throw err;
        steadyOld = 0;
      }
      if (Date.now() >= deadline) break;
    }
    if (item.local) shared.clearPlannedHubRestart?.();
    return { ok: false, reason: "timeout" };
  }

  // The hub runs one upgrade at a time and answers this to any other run.
  const isOtherUpgrade = (err) => err?.code === "upgrade_running";

  async function settleOutcome(item, settled, fallbackMsg) {
    if (settled.ok) return true;
    if (settled.reason === "standby") {
      clearStaleRolloutOnAbort();
      (0, shared.toast)(formatStandbyUpdateMsg(settled.version), "attn");
      return false;
    }
    if (settled.reason === "timeout") {
      if (item.local) {
        let probed = false;
        try { await probeVersion(); probed = true; } catch {}
        const st = getActiveRolloutItem(item.id)?.status;
        if (!probed || st === "downloading" || st === "restarting") clearStaleRolloutOnAbort();
      }
      (0, shared.toast)(t("upd.errTimeout", null, "等待重启超时"), "attn");
      return false;
    }
    if (settled.reason === "failed") {
      const upItem = getActiveRolloutItem(item.id);
      if (item.local) toastIfCollapsed((upItem?.status === "failed" && MODEL().formatUpgradeError(upItem, t)) || fallbackMsg(), "attn");
      return false;
    }
    (0, shared.toast)(fallbackMsg(), "attn");
    return false;
  }

  async function triggerSingleUpdate(item, targetVer, run) {
    if (isItemAlreadyUpdated(item, targetVer)) return true;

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
      const settled = await waitForMachineSettled(item, targetVer);
      return await settleOutcome(item, settled, () => t("side.updateFail", null, "更新失败"));
    } catch (err) {
      if (isOtherUpgrade(err)) throw err;
      if (isStandbyError(err)) {
        clearStaleRolloutOnAbort();
        (0, shared.toast)(formatStandbyUpdateMsg(), "attn");
        return false;
      }
      if (err?.status === 409) {
        if (item.local) shared.notePlannedHubRestart?.();
        const settled = await waitForMachineSettled(item, targetVer);
        return await settleOutcome(item, settled, () => err?.message || t("side.updateFail", null, "更新失败"));
      }
      const fallbackMsg = () => (err?.name === "AbortError"
        ? t("upd.errRequestTimeout", null, "更新请求超时")
        : (err?.message || t("side.updateFail", null, "更新失败")));
      if (isUncertainUpdateError(err)) {
        const settled = await waitForMachineSettled(item, targetVer, { uncertain: true, immediate: true });
        return await settleOutcome(item, settled, fallbackMsg);
      }
      // Definite failure (e.g. code === "update_failed", 400, 500): never wait on
      // a lagging/stuck "downloading" snapshot and always surface the failure.
      let upItem = null;
      try {
        const v = await probeVersion();
        const live = findVersionEntry(v, item);
        upItem = getActiveRolloutItem(item.id);
        if (upItem?.status === "done" || isTargetReached(live, targetVer)) return true;
        if (isSwitchedToStandby(v)) {
          clearStaleRolloutOnAbort();
          (0, shared.toast)(formatStandbyUpdateMsg(v), "attn");
          return false;
        }
        if (err?.code !== "update_failed" && (upItem?.status === "restarting" || (item.local && shared.primarySSEConnState?.() === "restarting"))) {
          const settled = await waitForMachineSettled(item, targetVer);
          return await settleOutcome(item, settled, fallbackMsg);
        }
        if (upItem?.status === "failed") {
          if (item.local) toastIfCollapsed(MODEL().formatUpgradeError(upItem, t) || fallbackMsg(), "attn");
          return false;
        }
      } catch {}
      if (item.local && err?.code === "update_failed" && upItem?.status === "downloading") {
        clearStaleRolloutOnAbort();
      }
      (0, shared.toast)(fallbackMsg(), "attn");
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
          if (hubUpgrade) { try { await probeVersion(); } catch {} }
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
    abortedWave = null;
    dispatchBusy = true;
    refreshAllSurfaces();
    try {
      const v = await apiWithTimeout("/api/version?refresh=1", {}, VERSION_TIMEOUT_MS);
      recordLiveVersionMachines(v?.machines, v?.latest);
      syncStateUpgrade(v);
      if (v && "upgrade" in v) applyHubUpgrade(v.upgrade, { fromSSE: false });
      else if (v && hubUpgrade) applyHubUpgrade(null, { fromSSE: false });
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
    abortedWave = null;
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
    abortedWave = null;
    clearDispatchOwner(); liveConnById.clear(); syncedDevicesMachines = null; hubUpgrade = null; lastAllDoneKey = "";
    rolloutOwnsUpdateBtn = false; lastRolloutActive = false;
    devicesFreshAfterDone = true; staleDevicesBeforeDone = null;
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
        const prev = liveConnById.get(id);
        liveConnById.set(id, {
          online: Boolean(m.online),
          conn_state: MODEL().normalizeConnState(m),
          version: String(m.version || prev?.version || ""),
        });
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
