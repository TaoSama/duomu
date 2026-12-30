duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get hdrStatus() { return hdrStatus; },
    get closeHeaderStatus() { return closeHeaderStatus; },
    get syncHeaderStatus() { return syncHeaderStatus; },
    get fitHeaderStatus() { return fitHeaderStatus; },
    get renderHeaderStatus() { return renderHeaderStatus; },
    get fetchHeaderStatus() { return fetchHeaderStatus; },
    get maybeRefreshHeaderStatus() { return maybeRefreshHeaderStatus; },
    get resetHeaderStatus() { return resetHeaderStatus; },
    get beginHeaderStatusAuthSwitch() { return beginHeaderStatusAuthSwitch; },
    get endHeaderStatusAuthSwitch() { return endHeaderStatusAuthSwitch; },
  };

  // ───────────────────────────── generic header status slots (extensions)
  const HDR_STATUS_EVERY_MS = 60e3;
  const HDR_HOVER_OPEN_MS = 150;
  const HDR_HOVER_CLOSE_MS = 180;
  const hdrStatusChannel = typeof BroadcastChannel === "function" ? new BroadcastChannel("duomu-header-status") : null;
  const hdrStatus = {
    slots: [], slotSavedAt: new Map(), openId: "", pinnedId: "",
    secState: {}, expandedFolds: {}, loading: false, acting: false,
    hydrated: false, model: "", at: 0, seq: 0, inflight: null,
    openTimer: 0, closeTimer: 0, ttlTimer: 0, lastPointerDownAt: 0,
    suppressFocusOpen: false, pendingFocusId: "",
  };
  function mergeHeaderStatusSlots(prevSlots, nextSlots, now = Date.now(), { fresh = false, slotId = "" } = {}) {
    const next = Array.isArray(nextSlots) ? nextSlots : [];
    const prevById = new Map((Array.isArray(prevSlots) ? prevSlots : []).map((s) => [s?.id, s]));
    const persistIds = new Set();
    const merged = next.map((slot) => {
      if (!slot || !slot.id) return slot;
      if (slot.live_only) {
        hdrStatus.slotSavedAt.delete(slot.id);
        return slot;
      }
      const prev = prevById.get(slot.id);
      const prevSavedAt = hdrStatus.slotSavedAt.get(slot.id);
      if (shared.hsCache.hasReadableStatus(slot)) {
        const observedAt = slot.id === "usage" ? shared.hsCache.resolveObservedAt(slot, prev, prevSavedAt, now) : now;
        if (typeof observedAt === "number" && now - observedAt <= shared.hsCache.CACHE_TTL_MS) {
          hdrStatus.slotSavedAt.set(slot.id, observedAt);
          if (!shared.hsCache.isServerCached(slot) || prevSavedAt !== observedAt) persistIds.add(slot.id);
        } else {
          hdrStatus.slotSavedAt.delete(slot.id);
        }
        return slot;
      }
      if (prev && shared.hsCache.hasReadableStatus(prev) && (slot.state === "error" || slot.state === "starting")
        && typeof prevSavedAt === "number" && now - prevSavedAt <= shared.hsCache.CACHE_TTL_MS) {
        const cached = shared.hsCache.markCachedCopy(prev, prevSavedAt, now);
        if (fresh && (!slotId || slot.id === slotId) && slot.state === "error") {
          const errMsg = slot.error || slot.status?.error || "";
          if (errMsg) return { ...cached, status: { ...cached.status, error: errMsg } };
        }
        return cached;
      }
      hdrStatus.slotSavedAt.delete(slot.id);
      return slot;
    });
    const nextIds = new Set(next.map((s) => s?.id));
    for (const id of [...hdrStatus.slotSavedAt.keys()]) if (!nextIds.has(id)) hdrStatus.slotSavedAt.delete(id);
    return { merged, persistIds };
  }
  function clearHeaderStatusLocal() {
    clearHeaderStatusTimers();
    clearTimeout(hdrStatus.ttlTimer); hdrStatus.ttlTimer = 0;
    hdrStatus.seq++;
    hdrStatus.inflight = null;
    hdrStatus.slots = [];
    hdrStatus.slotSavedAt.clear();
    hdrStatus.openId = hdrStatus.pinnedId = hdrStatus.model = "";
    hdrStatus.loading = hdrStatus.hydrated = false;
    hdrStatus.at = 0;
    shared.syncBackLayer?.(hdrStatus, false);
    renderHeaderStatus();
  }
  function resetHeaderStatus() {
    shared.hsCache.bumpAuthGen(shared.store, hdrStatusChannel);
    clearHeaderStatusLocal();
  }
  function beginHeaderStatusAuthSwitch() {
    const gen = shared.hsCache.beginAuthSwitch(shared.store, hdrStatusChannel);
    clearHeaderStatusLocal();
    return gen;
  }
  function endHeaderStatusAuthSwitch(gen) {
    shared.hsCache.endAuthSwitch(shared.store, hdrStatusChannel, gen);
    clearHeaderStatusLocal();
  }
  function evictExpiredUsageCache(now = Date.now()) {
    const res = shared.hsCache.evictExpiredSlots(shared.store, hdrStatus.slots, hdrStatus.slotSavedAt, now);
    if (!hdrStatus.slotSavedAt.has("usage") && hdrStatus.ttlTimer) {
      clearTimeout(hdrStatus.ttlTimer); hdrStatus.ttlTimer = 0;
    }
    if (res.changed) {
      hdrStatus.slots = res.slots;
      renderHeaderStatus();
    }
    return res.changed;
  }
  function scheduleUsageCacheExpiry(now = Date.now()) {
    clearTimeout(hdrStatus.ttlTimer); hdrStatus.ttlTimer = 0;
    const savedAt = hdrStatus.slotSavedAt.get("usage");
    if (typeof savedAt !== "number" || !Number.isFinite(savedAt)) return;
    const remain = shared.hsCache.CACHE_TTL_MS - (now - savedAt);
    if (remain <= 0) { evictExpiredUsageCache(now); return; }
    hdrStatus.ttlTimer = setTimeout(() => { hdrStatus.ttlTimer = 0; evictExpiredUsageCache(); }, Math.min(remain + 50, 2147483647));
    if (typeof hdrStatus.ttlTimer?.unref === "function") hdrStatus.ttlTimer.unref();
  }
  if (hdrStatusChannel) {
    hdrStatusChannel.addEventListener("message", (ev) => {
      if (ev?.data?.type === "reset") clearHeaderStatusLocal();
    });
  }
  if (typeof addEventListener === "function") {
    addEventListener("storage", (ev) => {
      if (!ev || ev.key === null
        || ev.key === "duomu." + shared.hsCache.AUTH_GEN_KEY
        || ev.key.startsWith("duomu." + shared.hsCache.AUTH_PENDING_PREFIX)) clearHeaderStatusLocal();
    });
  }
  let hsIdx = -1, hsShut = -1;
  const HS_ICONS = {
    claude: shared.GLYPHS.claude,
    codex: shared.GLYPHS.codex,
    agy: shared.GLYPHS.agy,
    antigravity: shared.GLYPHS.agy,
    gemini: '<svg viewBox="0 0 24 24"><path fill="#4E86F7" stroke="none" d="M12 2c.6 5.2 4.8 9.4 10 10-5.2.6-9.4 4.8-10 10-.6-5.2-4.8-9.4-10-10 5.2-.6 9.4-4.8 10-10z"/></svg>',
    machine: (0, shared.ico)("monitor"),
    provider: (0, shared.ico)("gauge"),
  };
  const canHoverHeaderStatus = () => matchMedia("(hover: hover) and (pointer: fine)").matches && !(0, shared.narrow)();
  function clearHeaderStatusTimers() {
    clearTimeout(hdrStatus.openTimer); hdrStatus.openTimer = 0;
    clearTimeout(hdrStatus.closeTimer); hdrStatus.closeTimer = 0;
  }
  function openHeaderStatus(id, { pin = false, fromHistory = false } = {}) {
    clearHeaderStatusTimers();
    evictExpiredUsageCache();
    if (!shared.taskPanel.hidden && !shared.taskDock.pinned) (0, shared.toggleTaskPanel)(false);
    const mobile = (0, shared.narrow)();
    if (mobile && !fromHistory) {
      if (hdrStatus.openId && history.state?.hs) history.replaceState({ ...history.state, hs: id }, "");
      else (0, shared.layerStep)({ hs: id });
      hsIdx = shared.navCur; hsShut = -1;
    }
    hdrStatus.openId = id;
    hdrStatus.pinnedId = pin || mobile ? id : "";
    if (!mobile) shared.syncBackLayer?.(hdrStatus, true, () => closeHeaderStatus());
    renderHeaderStatus();
    if (mobile) {
      const panel = (0, shared.$)(`.view:not([hidden]) .hs-wrap[data-hs-id="${CSS.escape(id)}"] > .hs-panel`);
      panel?.focus({ preventScroll: true });
    }
  }
  function closeHeaderStatus({ restoreFocus = false, fromHistory = false } = {}) {
    clearHeaderStatusTimers();
    const prev = hdrStatus.openId;
    if (!prev && !hdrStatus.pinnedId) return;
    if (!fromHistory && history.state?.hs && shared.navCur === hsIdx) {
      hdrStatus.pendingFocusId = restoreFocus ? prev : "";
      history.back();
      return;
    }
    if (!fromHistory && history.state?.hs) {
      hsShut = hsIdx;
      history.replaceState({ ...history.state, hs: undefined }, "");
    }
    const focusId = restoreFocus ? prev : hdrStatus.pendingFocusId;
    hdrStatus.pendingFocusId = "";
    hdrStatus.openId = "";
    hdrStatus.pinnedId = "";
    shared.syncBackLayer?.(hdrStatus, false);
    renderHeaderStatus();
    if (focusId) {
      const btn = (0, shared.$)(`.view:not([hidden]) [data-hs-toggle="${CSS.escape(focusId)}"]`);
      hdrStatus.suppressFocusOpen = true;
      try { btn?.focus({ preventScroll: true }); } finally { hdrStatus.suppressFocusOpen = false; }
    }
  }
  function syncHeaderStatus() {
    let id = history.state?.hs;
    if (id && shared.navCur === hsShut) { history.replaceState({ ...history.state, hs: undefined }, ""); id = ""; }
    if (!id) {
      if (hdrStatus.openId || hdrStatus.pinnedId) closeHeaderStatus({ fromHistory: true });
      return;
    }
    if (hdrStatus.openId === id) return;
    if (hdrStatus.slots.some((s) => s.id === id)) {
      hsIdx = shared.navCur;
      openHeaderStatus(id, { pin: true, fromHistory: true });
    } else {
      history.replaceState({ ...history.state, hs: undefined }, "");
    }
  }
  // A phone drawer owns a history entry. Dismiss it before switching to an anchored panel.
  shared.narrowMQ?.addEventListener?.("change", () => closeHeaderStatus());
  const compactQuotaMQ = typeof matchMedia === "function" ? matchMedia("(max-width: 1000px) and (pointer: coarse)") : { matches: false };
  compactQuotaMQ.addEventListener?.("change", () => fitHeaderStatus());
  function fitCompactText(active) {
    const candidatesOf = window.duomuHeaderStatus?.compactCandidates;
    if (typeof candidatesOf !== "function") return;
    const compact = compactQuotaMQ.matches;
    for (const mob of active.querySelectorAll(":scope > .hs-wrap .hs-mobile")) {
      const textEl = mob.querySelector(".hs-mobile-t");
      if (!textEl) continue;
      const full = mob.getAttribute("data-hs-full") ?? textEl.textContent ?? "";
      if (!full) continue;
      if (!compact || textEl.clientWidth <= 0 || getComputedStyle(textEl).whiteSpace !== "nowrap") {
        if (textEl.textContent !== full) textEl.textContent = full;
        continue;
      }
      const list = candidatesOf(full);
      let chosen = list[list.length - 1];
      for (const cand of list) {
        textEl.textContent = cand;
        if (textEl.scrollWidth <= textEl.clientWidth + 1) {
          chosen = cand;
          break;
        }
      }
      if (textEl.textContent !== chosen) textEl.textContent = chosen;
    }
  }
  function fitHeaderStatus() {
    const active = (0, shared.$)(".view:not([hidden]) [data-hdr-slots]");
    if ((0, shared.narrow)()) {
      (0, shared.$$)(".hs-wrap.is-compact").forEach((w) => w.classList.remove("is-compact"));
      if (active && !active.hidden) fitCompactText(active);
      return;
    }
    if (!active || active.hidden) return;
    for (const wrap of active.querySelectorAll(":scope > .hs-wrap")) {
      wrap.classList.remove("is-compact");
      const line = wrap.querySelector(".hs-desktop .hs-line");
      if (line && line.scrollWidth > line.clientWidth + 1) wrap.classList.add("is-compact");
    }
    fitCompactText(active);
  }
  if (typeof ResizeObserver === "function") {
    let fitFrame = 0;
    const hsRO = new ResizeObserver(() => {
      if (fitFrame) return;
      fitFrame = requestAnimationFrame(() => {
        fitFrame = 0;
        fitHeaderStatus();
      });
    });
    (0, shared.$$)("[data-hdr-slots]").forEach((el) => {
      hsRO.observe(el);
      const head = el.closest(".d-head");
      if (head) {
        hsRO.observe(head);
        const title = head.querySelector(".d-title");
        if (title) hsRO.observe(title);
      }
    });
  }
  function activeHeaderModel() {
    if (shared.view === "collie") return shared.lastRouterModel || shared.lastRouter?.model || "";
    if (shared.view === "pane") {
      const v = (0, shared.find)(shared.current);
      return v?.model || (0, shared.$)("#p-model")?.value || "";
    }
    if (shared.view === "ext") {
      const e = (shared.ext || []).find((x) => x.id === shared.extCur);
      return e?.model || "";
    }
    return "";
  }
  function renderHeaderStatus({ anchorSelector = "" } = {}) {
    if (!window.duomuHeaderStatus) return;
    const opts = {
      openId: hdrStatus.openId,
      pinnedId: hdrStatus.pinnedId,
      secState: hdrStatus.secState,
      expandedFolds: hdrStatus.expandedFolds,
      icons: HS_ICONS,
      loading: hdrStatus.loading,
      when:shared.when,
      refreshIcon: (0, shared.ico)("refresh-cw"),
      anchorSelector,
    };
    (0, shared.$$)("[data-hdr-slots]").forEach((el) => {
      const inactive = !!el.closest("[hidden]");
      const viewOpts = inactive ? { ...opts, openId: "", pinnedId: "", anchorSelector: "" } : opts;
      if (typeof window.duomuHeaderStatus.patch === "function") {
        window.duomuHeaderStatus.patch(el, hdrStatus.slots, viewOpts);
      } else {
        const html = window.duomuHeaderStatus.render(hdrStatus.slots, viewOpts);
        if (el._html !== html) el.innerHTML = el._html = html;
        el.hidden = !html;
      }
    });
    fitHeaderStatus();
  }
  function hydrateHeaderStatus() {
    if (hdrStatus.hydrated || shared.draftsSignedOut) return;
    if (shared.hsCache.isAuthSwitching(shared.store)) {
      shared.hsCache.pruneExpiredStorage(shared.store);
      return;
    }
    hdrStatus.hydrated = true;
    if (!hdrStatus.slots.length) {
      const cached = shared.hsCache.loadCachedSlots(shared.store, hdrStatus.slotSavedAt);
      if (cached.length) {
        hdrStatus.slots = cached;
        renderHeaderStatus();
        scheduleUsageCacheExpiry();
      }
    }
  }
  async function fetchHeaderStatus({ fresh = false, silent = false, slotId } = {}) {
    hydrateHeaderStatus();
    evictExpiredUsageCache();
    const model = activeHeaderModel();
    if (hdrStatus.inflight && !fresh && model === hdrStatus.model) return hdrStatus.inflight;
    const seq = ++hdrStatus.seq;
    const reqAuthGen = shared.hsCache.readAuthGen(shared.store);
    const reqSwitching = shared.hsCache.isAuthSwitching(shared.store);
    hdrStatus.model = model;
    if (!silent) {
      hdrStatus.loading = true;
      if (hdrStatus.openId) renderHeaderStatus();
    }
    const qs = new URLSearchParams();
    if (model) qs.set("model", model);
    if (fresh) qs.set("fresh", "1");
    const url = "/api/ext/header-status" + (qs.toString() ? "?" + qs.toString() : "");
    const isStale = (now) => seq !== hdrStatus.seq || reqSwitching
      || shared.hsCache.isAuthSwitching(shared.store, now)
      || shared.hsCache.readAuthGen(shared.store) !== reqAuthGen;
    const p = (0, shared.api)(url).then((r) => {
      const now = Date.now();
      if (isStale(now)) return;
      if (!Array.isArray(r?.slots)) return;
      const { merged, persistIds } = mergeHeaderStatusSlots(hdrStatus.slots, r.slots, now, { fresh, slotId });
      hdrStatus.slots = merged;
      hdrStatus.at = now;
      shared.hsCache.saveCachedSlots(shared.store, hdrStatus.slots, hdrStatus.slotSavedAt, persistIds, reqAuthGen, now, reqSwitching);
      scheduleUsageCacheExpiry(now);
      if (fresh && !silent) {
        const slot = slotId
          ? r.slots.find((s) => s?.id === slotId)
          : r.slots.find((s) => s?.state === "error");
        if (slot?.state === "error" || (slotId && !slot)) {
          const rawErr = slot?.error || slot?.status?.error || "";
          const msg = (rawErr && (globalThis.DuomuI18n?.localizeServerText?.(rawErr) ?? globalThis.DuomuI18n?.localizeQuotaText?.(rawErr) ?? rawErr))
            || (globalThis.DuomuI18n?.t("common.refreshFailed") ?? "刷新失败");
          (0, shared.toast)(msg, "attn");
        }
      }
      if (hdrStatus.openId && !hdrStatus.slots.some((s) => s.id === hdrStatus.openId)) {
        closeHeaderStatus();
      }
    }).catch((err) => {
      const now = Date.now();
      if (isStale(now)) return;
      hdrStatus.slots = hdrStatus.slots.map((s) => {
        if (s?.id !== "usage") return s;
        const savedAt = hdrStatus.slotSavedAt.get("usage");
        if (shared.hsCache.hasReadableStatus(s) && typeof savedAt === "number" && now - savedAt <= shared.hsCache.CACHE_TTL_MS) {
          return shared.hsCache.markCachedCopy(s, savedAt, now);
        }
        hdrStatus.slotSavedAt.delete("usage");
        shared.hsCache.pruneExpiredStorage(shared.store, now);
        return shared.hsCache.expireUsageSlot(s, err?.message);
      });
      scheduleUsageCacheExpiry(now);
      if (fresh && !silent) {
        const msg = (err?.message && (globalThis.DuomuI18n?.localizeServerText?.(err.message) ?? err.message))
          || (globalThis.DuomuI18n?.t("common.refreshFailed") ?? "刷新失败");
        (0, shared.toast)(msg, "attn");
      }
    }).finally(() => {
      if (seq !== hdrStatus.seq || shared.hsCache.readAuthGen(shared.store) !== reqAuthGen) return;
      hdrStatus.loading = false;
      if (hdrStatus.inflight === p) hdrStatus.inflight = null;
      renderHeaderStatus();
    });
    hdrStatus.inflight = p;
    return p;
  }
  async function runHeaderStatusAction(el) {
    if (hdrStatus.acting) return;
    const slotId = el.dataset.hsSlot;
    const action = el.dataset.hsAction;
    if (!slotId || !action) return;
    let args = {};
    try { args = JSON.parse(el.dataset.hsArgs || "{}"); } catch {}
    hdrStatus.acting = true;
    hdrStatus.loading = true;
    renderHeaderStatus();
    try {
      await (0, shared.api)(`/api/ext/${encodeURIComponent(slotId)}/do`, {
        body: { action, args },
      });
    } catch (err) {
      const msg = (err?.message && (globalThis.DuomuI18n?.localizeServerText?.(err.message) ?? err.message))
        || (globalThis.DuomuI18n?.t("common.actionFailed") ?? "操作失败");
      (0, shared.toast)(msg, "attn");
    } finally {
      hdrStatus.acting = false;
    }
    await fetchHeaderStatus({ fresh: false });
  }
  function maybeRefreshHeaderStatus(force = false) {
    evictExpiredUsageCache();
    if (!shared.booted || shared.draftsSignedOut) return;
    if (shared.view !== "collie" && shared.view !== "pane" && shared.view !== "ext") return;
    hydrateHeaderStatus();
    evictExpiredUsageCache();
    const model = activeHeaderModel();
    if (force || !hdrStatus.at || model !== hdrStatus.model || Date.now() - hdrStatus.at >= HDR_STATUS_EVERY_MS) {
      fetchHeaderStatus({ fresh: force, silent: !force });
    }
  }
  // Desktop hover preview (150ms open delay, stays open while pointer is inside
  // the panel, click pins it open); keyboard focus-visible also opens cleanly.
  document.addEventListener("pointerover", (e) => {
    if (e.pointerType !== "mouse" || !canHoverHeaderStatus()) return;
    const wrap = e.target.closest(".hs-wrap");
    if (!wrap) return;
    clearTimeout(hdrStatus.closeTimer); hdrStatus.closeTimer = 0;
    const tog = e.target.closest("[data-hs-toggle]");
    if (!tog || hdrStatus.pinnedId) return;
    const id = tog.dataset.hsToggle;
    if (hdrStatus.openId === id || hdrStatus.openTimer) return;
    hdrStatus.openTimer = setTimeout(() => {
      hdrStatus.openTimer = 0;
      if (!canHoverHeaderStatus() || hdrStatus.pinnedId) return;
      evictExpiredUsageCache();
      if (!shared.taskPanel.hidden && !shared.taskDock.pinned) (0, shared.toggleTaskPanel)(false);
      hdrStatus.openId = id;
      renderHeaderStatus();
    }, HDR_HOVER_OPEN_MS);
  });
  document.addEventListener("pointerout", (e) => {
    if (e.pointerType !== "mouse" || !canHoverHeaderStatus()) return;
    const wrap = e.target.closest(".hs-wrap");
    if (!wrap || (e.relatedTarget && wrap.contains(e.relatedTarget))) return;
    clearTimeout(hdrStatus.openTimer); hdrStatus.openTimer = 0;
    if (!hdrStatus.openId || hdrStatus.pinnedId) return;
    hdrStatus.closeTimer = setTimeout(() => {
      hdrStatus.closeTimer = 0;
      if (hdrStatus.pinnedId) return;
      hdrStatus.openId = "";
      renderHeaderStatus();
    }, HDR_HOVER_CLOSE_MS);
  });
  document.addEventListener("pointerdown", () => {
    hdrStatus.lastPointerDownAt = Date.now();
  }, { capture: true, passive: true });
  document.addEventListener("focusin", (e) => {
    if (hdrStatus.suppressFocusOpen || Date.now() - hdrStatus.lastPointerDownAt < 500) return;
    const tog = e.target.closest?.("[data-hs-toggle]");
    if (!tog || hdrStatus.pinnedId || (0, shared.narrow)()) return;
    let focusVisible = false;
    try { focusVisible = tog.matches(":focus-visible"); } catch {}
    if (!focusVisible) return;
    clearHeaderStatusTimers();
    if (!shared.taskPanel.hidden && !shared.taskDock.pinned) (0, shared.toggleTaskPanel)(false);
    hdrStatus.openId = tog.dataset.hsToggle;
    renderHeaderStatus();
  });
  document.addEventListener("focusout", (e) => {
    const wrap = e.target.closest?.(".hs-wrap");
    if (!wrap || hdrStatus.pinnedId) return;
    if (e.relatedTarget && wrap.contains(e.relatedTarget)) return;
    if (!hdrStatus.openId) return;
    clearHeaderStatusTimers();
    hdrStatus.openId = "";
    renderHeaderStatus();
  });
  document.addEventListener("click", (e) => {
    const closeBtn = e.target.closest("[data-hs-close]");
    if (closeBtn) { e.stopPropagation(); closeHeaderStatus({ restoreFocus: true }); return; }
    const hrefBtn = e.target.closest("[data-hs-href]");
    if (hrefBtn) {
      e.stopPropagation();
      const href = hrefBtn.dataset.hsHref || "";
      if (!href.startsWith("#/")) return;
      clearHeaderStatusTimers();
      hdrStatus.pendingFocusId = "";
      hdrStatus.openId = "";
      hdrStatus.pinnedId = "";
      renderHeaderStatus();
      const fromDrawer = href === "#/devices/stats" || href.startsWith("#/devices/stats?");
      shared.statsFromDrawer = fromDrawer;
      if (history.state?.hs && shared.navCur === hsIdx) {
        hsShut = -1;
        const st = { ...(history.state || {}) };
        delete st.hs;
        if (fromDrawer) st.fromDrawer = true;
        history.replaceState(st, "", href);
        (0, shared.route)();
      } else {
        if (history.state?.hs) {
          hsShut = hsIdx;
          history.replaceState({ ...history.state, hs: undefined }, "");
        }
        if (location.hash === href) (0, shared.route)();
        else location.hash = href;
      }
      return;
    }
    const refBtn = e.target.closest("[data-hs-refresh]");
    if (refBtn) { e.stopPropagation(); fetchHeaderStatus({ fresh: true, slotId: refBtn.dataset.hsRefresh }); return; }
    const secBtn = e.target.closest("[data-hs-sec]");
    if (secBtn) {
      e.stopPropagation();
      const key = secBtn.dataset.hsSec;
      const cur = Object.prototype.hasOwnProperty.call(hdrStatus.secState, key)
        ? !!hdrStatus.secState[key]
        : secBtn.dataset.hsSecDefault === "1";
      hdrStatus.secState[key] = !cur;
      renderHeaderStatus({ anchorSelector: `[data-hs-sec="${CSS.escape(key)}"]` });
      return;
    }
    const foldRowBtn = e.target.closest("[data-hs-fold-row]");
    if (foldRowBtn) {
      e.stopPropagation();
      const key = foldRowBtn.dataset.hsFoldRow;
      hdrStatus.expandedFolds[key] = foldRowBtn.getAttribute("aria-expanded") !== "true";
      renderHeaderStatus({ anchorSelector: `[data-hs-fold-row="${CSS.escape(key)}"]` });
      return;
    }
    const actEl = e.target.closest("[data-hs-action]");
    if (actEl) {
      e.stopPropagation();
      runHeaderStatusAction(actEl);
      return;
    }
    const tog = e.target.closest("[data-hs-toggle]");
    if (tog) {
      e.stopPropagation();
      const id = tog.dataset.hsToggle;
      if (hdrStatus.pinnedId === id) closeHeaderStatus({ restoreFocus: false });
      else openHeaderStatus(id, { pin: true });
      return;
    }
    if ((hdrStatus.openId || hdrStatus.pinnedId) && !e.target.closest(".hs-wrap")) {
      closeHeaderStatus();
    }
  });
  document.addEventListener("keydown", (e) => {
    if (e.key === "Tab" && hdrStatus.openId) {
      const panel = (0, shared.$)(`.view:not([hidden]) .hs-wrap[data-hs-id="${CSS.escape(hdrStatus.openId)}"] > .hs-panel`);
      if (panel && !panel.hidden && getComputedStyle(panel).position === "fixed") {
        const focusables = [...panel.querySelectorAll('button:not([disabled]):not([hidden]), [tabindex]:not([tabindex="-1"])')].filter((el) => el.offsetParent !== null);
        if (focusables.length) {
          const first = focusables[0], last = focusables[focusables.length - 1];
          if (e.shiftKey && (document.activeElement === first || !panel.contains(document.activeElement))) {
            e.preventDefault(); last.focus(); return;
          }
          if (!e.shiftKey && (document.activeElement === last || !panel.contains(document.activeElement))) {
            e.preventDefault(); first.focus(); return;
          }
        }
      }
    }
    if ((e.key === "Enter" || e.key === " ") && !(0, shared.composing)(e)) {
      const actEl = document.activeElement?.closest?.("[data-hs-action]");
      if (actEl && actEl.tagName !== "BUTTON" && document.activeElement === actEl) {
        e.preventDefault();
        runHeaderStatusAction(actEl);
        return;
      }
    }
    if (e.key === "ArrowDown" && !(0, shared.composing)(e)) {
      const tog = document.activeElement?.closest?.("[data-hs-toggle]");
      if (tog) {
        e.preventDefault();
        openHeaderStatus(tog.dataset.hsToggle, { pin: true });
        return;
      }
    }
    if (e.key === "Escape" && (hdrStatus.openId || hdrStatus.pinnedId) && !(0, shared.composing)(e)) {
      e.preventDefault();
      e.stopImmediatePropagation();
      const inPanel = !!document.activeElement?.closest?.(".hs-wrap");
      closeHeaderStatus({ restoreFocus: inPanel });
    }
  });
  const refreshVisible = () => {
    if (document.visibilityState === "visible") maybeRefreshHeaderStatus();
  };
  document.addEventListener("visibilitychange", refreshVisible);
  setInterval(refreshVisible, HDR_STATUS_EVERY_MS);

  // Quick-reply buttons under a Duomu message still waiting on you.
});
