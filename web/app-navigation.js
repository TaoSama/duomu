duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get normHash() { return normHash; },
    get navCur() { return navCur; }, set navCur(value) { navCur = value; },
    get navHash() { return navHash; }, set navHash(value) { navHash = value; },
    get navTrail() { return navTrail; },
    get fileHistory() { return fileHistory; },
    get booted() { return booted; }, set booted(value) { booted = value; },
    get discardForwardFiles() { return discardForwardFiles; },
    get replaceHash() { return replaceHash; },
    get pushHash() { return pushHash; },
    get followHash() { return followHash; },
    get prevHistoryHash() { return prevHistoryHash; },
    get goWbHome() { return goWbHome; },
    get layerStep() { return layerStep; },
    get goBack() { return goBack; },
    get duomuEntryLink() { return duomuEntryLink; },
    get openTaskDelivery() { return openTaskDelivery; },
    get clearDeliveryLink() { return clearDeliveryLink; },
    get route() { return route; },
    get hostedPage() { return hostedPage; },
    get hostedRoute() { return hostedRoute; },
  };

  // ───────────────────────────── routing & scroll restoration
  // Track in-app history depth on history.state so the header back button pops
  // back to the exact caller view when available, and falls back inside Duomu
  // on deep links or fresh standalone PWA launches without exiting the app.
  const normHash = (h) => (!h || h === "#" ? "#/" : h === "#/wb/" ? "#/wb" : duomuMainRoute.canonical(h));
  const settingsAlias = (hash) => {
    if (hash === "#/prefs" || hash === "#/settings") return "#/settings/general";
    if (hash === "#/auto/settings") return "#/settings/duomu";
    return hash;
  };
  const settingsRoute = /^#\/settings\/(general|duomu|scopes|shortcuts)$/;
  let navCur = typeof history.state?.duomuIdx === "number" ? history.state.duomuIdx : 0;
  let navHash = normHash(location.hash);
  const navTrail = new Map([[navCur, navHash]]);
  const fileHistory = new Map();
  let booted = false;
  let hostedPage = null; // the Duomu page now open inside the workbench (workbench-shell.js)
  function discardForwardFiles() {
    for (const k of fileHistory.keys()) if (k > navCur) fileHistory.delete(k);
  }
  function syncHistoryIndex() {
    if (typeof history.state?.duomuIdx === "number") {
      navCur = history.state.duomuIdx;
    } else {
      const prev = booted ? navHash : "";
      discardForwardFiles();
      navCur = booted ? navCur + 1 : 0;
      for (const k of navTrail.keys()) if (k > navCur) navTrail.delete(k);
      history.replaceState({ ...(history.state || {}), duomuIdx: navCur, ...(prev ? { duomuPrev: prev } : {}) }, "");
    }
  }
  // An old address for the page already open: drop its entry, or Back would
  // take a step that goes nowhere. popstate and hashchange both land here.
  let droppingRepeat = false;
  function dropRepeatedOldLink() {
    const byOldLink = duomuMainRoute.takeOldLinkArrival();
    if (typeof history.state?.duomuIdx === "number" || !booted || navHash !== normHash(location.hash)) {
      droppingRepeat = false;
      return false;
    }
    if (droppingRepeat) return true;
    if (!byOldLink) return false;
    droppingRepeat = true;
    history.back();
    return true;
  }
  function replaceHash(hash, extraState = {}, dropKeys = [], clean = false) {
    hash = duomuMainRoute.canonical(hash);
    const state = clean ? { ...extraState, duomuIdx: navCur } : { ...(history.state || {}), ...extraState, duomuIdx: navCur };
    for (const key of dropKeys) delete state[key];
    history.replaceState(state, "", hash);
    navHash = normHash(hash);
    navTrail.set(navCur, navHash);
  }
  // Push a real history entry (replaceHash only swaps the current one) and
  // carry extra state, e.g. the KB settings return source. Callers redraw
  // explicitly via route(), mirroring the replaceHash/route pairing.
  function pushHash(hash, extraState = {}, clean = false) {
    const prev = navHash;
    discardForwardFiles();
    for (const k of navTrail.keys()) if (k > navCur) navTrail.delete(k);
    history.pushState({
      ...(clean ? {} : (history.state || {})), ...extraState,
      duomuIdx: ++navCur, duomuPrev: prev,
    }, "", hash);
    navHash = normHash(hash);
    navTrail.set(navCur, navHash);
  }
  function followHash(hash) {
    hash = duomuMainRoute.canonical(hash);
    if (location.hash === hash) return;
    if (!history.state?.leaderChat) { location.hash = hash; return; }
    replaceHash(hash);
    route();
  }
  function prevHistoryHash() {
    if (navCur <= 0) return "";
    if (navTrail.has(navCur - 1)) return navTrail.get(navCur - 1);
    return history.state?.duomuPrev ? normHash(history.state.duomuPrev) : "";
  }
  function goWbHome(forceReplace = false, fromModule = false) {
    const prev = prevHistoryHash();
    const list = "#/wb/_/modules";
    const home = "#/wb";
    const previousParent = [home, list, "#/wb/_/overview", "#/wb/_/settings"].includes(prev);
    const parent = fromModule ? (previousParent ? prev : list) : home;
    if (normHash(location.hash) === parent) return;
    if (!forceReplace && navCur > 0 && prev === parent) {
      history.back();
      return;
    }
    replaceHash(parent);
    route();
  }
  function fallbackHash() {
    if (shared.view === "wb" && shared.current) return "#/wb";
    if (hostedPage) return globalThis.duomuWorkbenchShell.modulesPath;
    if (typeof shared.isMobile5Tab === "function" && shared.isMobile5Tab()) {
      const mobDest = typeof shared.mobile5TabFallbackHash === "function" ? shared.mobile5TabFallbackHash() : "";
      if (mobDest) return mobDest;
    }
    if (!(0, shared.narrow)()) return duomuMainRoute.home;
    if (shared.view === "pane") {
      const v = (0, shared.find)(shared.current);
      if (v && (0, shared.isDuomuOwned)(v)) return duomuMainRoute.home;
    } else if (shared.view === "ext" && shared.extCur?.startsWith("h:")) {
      const h = shared.hist.find((x) => x.id === shared.extCur.slice(2));
      if (h && ((0, shared.isRouterHistory)(h) || shared.sup.workers.some((w) => w.name === h.name || (h.session && w.session === h.session)))) return duomuMainRoute.home;
    }
    return "#/";
  }
  // Conversation page layers opened from a Leader chat replace one entry;
  // task panels and status overlays keep their own Back behavior.
  function layerStep(add) {
    const app = (0, shared.$)("#app").classList, st = { ...(history.state || {}) };
    if (!app.contains("has-file")) delete st.file;
    if (!app.contains("has-run")) { delete st.run; delete st.runStart; delete st.reader; delete st.readerStart; }
    if (!st.taskPanel?.layer) delete st.taskPanel; // A task jump belongs to its original chat entry.
    delete st.closedPane;
    delete st.inboxMenu;
    if (st.overlays) st.overlays = (0, shared.overlayHistory)();
    if (!shared.hdrStatus.openId) delete st.hs;
    if (!((0, shared.inboxOpen)() && shared.inboxCur)) delete st.inboxConv;
    if (!st.inboxConv || !shared.inboxLark.opts().topicRoot) delete st.inboxTopic;
    if (!deliveryLayer) delete st.delivery;
    const prev = navHash;
    discardForwardFiles();
    for (const k of navTrail.keys()) if (k > navCur) navTrail.delete(k);
    if (st.leaderChat && (add.file || add.run || add.reader || add.delivery || add.overlays)) {
      // These values otherwise point at the entry a push would have created.
      if (add.file || add.delivery) (add.file || add.delivery).start = navCur;
      if (add.run || add.reader) add[add.run ? "runStart" : "readerStart"] = navCur;
      history.replaceState({ ...st, ...add, duomuIdx: navCur }, "", location.hash);
    } else { delete st.leaderChat; delete st.leaderChatHash; history.pushState({ ...st, ...add, duomuIdx: ++navCur, duomuPrev: prev }, "", location.hash); }
    navTrail.set(navCur, navHash);
    (0, shared.syncFileSwipeState)();
  }
  function goBack(replaceAtRoot = false) {
    if (navCur > 0) {
      history.back();
      return;
    }
    const dest = fallbackHash();
    if (location.hash === dest || (!location.hash && dest === "#/")) return;
    if (replaceAtRoot) { replaceHash(dest); route(); }
    else location.hash = dest;
  }
  document.addEventListener("click", (e) => {
    const backBtn = e.target.closest(".back");
    if (backBtn) {
      e.preventDefault();
      if (backBtn.closest("#v-duomu") && typeof shared.isMobile5Tab === "function" && shared.isMobile5Tab()) {
        if (typeof shared.openMobileDrawer === "function") shared.openMobileDrawer(backBtn);
        return;
      }
      goBack();
      return;
    }
    if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    const a = e.target.closest('a[href^="#/"]');
    if (a && a.getAttribute("href") === location.hash) e.preventDefault();
  });
  // Replace only hash links not already handled as files, citations, or drawers.
  addEventListener("click", (e) => {
    if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || !history.state?.leaderChat) return;
    const a = e.target.closest('a[href^="#/"]');
    if (!a || !a.closest(".main, dialog") || a.closest("#task-panel, .d-head") || (a.target && a.target !== "_self") || a.hasAttribute("download")) return;
    e.preventDefault();
    followHash(a.getAttribute("href"));
  });
  const duomuEntryLink = duomuMainRoute.entryLink;
  const { deliveryLink, deliveryPath } = duomuTaskDelivery;
  let deliveryVisit = null;
  let deliveryLayer = null;
  function openTaskDelivery(path, title, panelState, meta) {
    clearDeliveryLink();
    if (!(0, shared.narrow)()) {
      void shared.taskDelivery.open(path, title, panelState, undefined, meta);
      return;
    }
    const layer = { path, title, panelState, meta, start: navCur + 1 };
    layerStep({ delivery: layer });
    syncDeliveryLayer(layer);
  }
  function syncDeliveryLayer(layer) {
    if (layer && !shared.taskAuthenticated) layer = null;
    if (layer?.start === deliveryLayer?.start) return;
    if (deliveryLayer) shared.taskDelivery.reset();
    deliveryLayer = layer;
    if (!layer) return;
    const { path, title, panelState, start } = layer;
    void shared.taskDelivery.open(path, title, panelState, (err, opts) => {
      if (navCur !== start || history.state?.delivery?.start !== start) return;
      if (!history.state?.leaderChat) {
        if (!err && opts?.forDraft && panelState?.layer && !shared.taskDock?.pinned) {
          history.go(panelState.layer - start - 1);
          return;
        }
        history.back();
        return;
      }
      history.replaceState({ ...history.state, delivery: undefined }, ""); syncDeliveryLayer(null);
    }, layer.meta);
  }
  function clearDeliveryLink(keepHash = false) {
    const visit = deliveryVisit;
    deliveryVisit = null;
    if (!keepHash && visit?.hash === location.hash) replaceHash(duomuMainRoute.home);
  }
  async function syncDeliveryLink(hash) {
    if (deliveryVisit?.hash === hash) return;
    if (deliveryVisit) shared.taskDelivery.reset();
    deliveryVisit = null;
    if (!deliveryLink.test(hash) || !shared.taskAuthenticated) return;
    const visit = deliveryVisit = { hash };
    const current = () => deliveryVisit === visit && location.hash === hash && shared.taskAuthenticated;
    const finish = (error) => {
      if (!current()) return;
      if (error) {
        (0, shared.toggleTaskPanel)(true);
        (0, shared.toast)(error, "attn");
      }
      if (history.state?.leaderChat) { deliveryVisit = null; replaceHash(history.state.leaderChatHash || duomuMainRoute.home); route(); return; }
      const prev = prevHistoryHash(); if (prev === duomuMainRoute.home || (!error && prev && (0, shared.narrow)())) history.back();
      else clearDeliveryLink();
    };
    const path = deliveryPath(hash);
    const missing = globalThis.DuomuI18n?.t("nav.deliveryMissing") ?? "找不到这项交付。任务可能已归档、已删除或不可见。";
    let title;
    try {
      title = await (path && (0, shared.findDeliveryTitle)(path));
    } catch {
      finish(globalThis.DuomuI18n?.t("nav.deliveryTaskErr") ?? "暂时无法读取任务列表，请稍后重试。");
      return;
    }
    if (!current()) return;
    if (!path) finish(globalThis.DuomuI18n?.t("nav.deliveryBadPath") ?? "交付链接中的任务路径无效。");
    else if (!title) finish(missing);
    else void shared.taskDelivery.open(path, title, undefined, (err) => {
      finish(err ? [403, 404].includes(err.status) ? missing : (globalThis.DuomuI18n?.t("nav.deliveryLoadErr") ?? "暂时无法读取交付，请稍后重试。") : "");
    });
  }
  const VIEW_IDS = [
    ["#v-duomu", "collie"], ["#v-auto", "auto"], ["#v-devices", "devices"], ["#v-settings", "settings"],
    ["#v-changelog", "changelog"], ["#v-wb", "wb"], ["#v-ext", "ext"], ["#detail", "pane"], ["#v-file", "file"],
    ["#v-tasks", "tasks"], ["#v-more", "more"], ["#v-today", "today"],
  ];
  const hostedRoute = (h) => {
    const hosted = globalThis.duomuWorkbenchShell?.hostedAt?.(h);
    return hosted && (0, shared.wbOn)() ? hosted : null;
  };
  function route() { routeView(); shared.syncAsideEntries?.(); }
  function routeView() {
    if ((0, shared.$)("#app").hidden || dropRepeatedOldLink()) return;
    const prevView = shared.view, prevId = shared.view === "ext" ? shared.extCur : shared.current, prevIdx = navCur;
    const targetIdx = history.state?.duomuIdx;
    const wasExistingIdx = typeof targetIdx === "number";
    if (wasExistingIdx && typeof shared.restoreEdgeSwipe === "function" && shared.restoreEdgeSwipe(targetIdx)) return;
    syncHistoryIndex();
    (0, shared.syncFileSwipeState)();
    let h = location.hash;
    const kbSettings = "#/auto/hooks/ext/kb";
    const kbLegacySettings = (hash) => /^#\/(?:auto\/)?kb\/(?:settings|rules|review)\b/.test(hash);
    if (kbLegacySettings(h)) {
      replaceHash(kbSettings);
      h = kbSettings;
    }
    const settingsHash = settingsAlias(h);
    if (settingsHash !== h) replaceHash(h = settingsHash);
    navHash = normHash(h);
    navTrail.set(navCur, navHash);
    if (typeof shared.syncMobileDrawerForRoute === "function") shared.syncMobileDrawerForRoute(navHash);
    const inboxMenu = history.state?.inboxMenu;
    if (inboxMenu && shared.inboxLark.consumedForward(inboxMenu) && (0, shared.skipConsumedStep)(prevIdx)) return;
    (0, shared.closeRouteOverlays)(history.state?.overlays);
    if (!history.state?.inboxMenu) shared.inboxLark.syncMenu?.();
    const sharing = duomuShare.request(h);
    void shared.sharePicker.sync(h);
    if (sharing) {
      void (0, shared.loadTargetDefault)().then(shared.sharePicker.refresh);
      h = (0, shared.narrow)() ? "#/" : duomuMainRoute.home;
    }
    const hosted = hostedRoute(h);
    if (hosted) h = hosted.source;
    let next = null, id = null;
    const entry = duomuEntryLink.exec(h), delivery = deliveryLink.test(h), settings = settingsRoute.exec(h);
    syncDeliveryLayer(!delivery && (h === duomuMainRoute.home || entry) ? history.state?.delivery : null);
    void syncDeliveryLink(h);
    if (h !== duomuMainRoute.home && !entry && !delivery) shared.quietChatReveal = "";
    const autoTabs = new Set(["inbox", "events", "timers", "memory", "kb", "hooks"]), devTabs = new Set(["connect", "machines", "stats"]);
    if (h.startsWith("#/d/")) { (0, shared.openDecision)(h.slice(4)); return; }
    // Replaced destinations start clean; only the wide reader retains Leader scope for its relative links.
    if (history.state?.leaderChat && h !== history.state.leaderChatHash && !delivery) { history.replaceState({ duomuIdx: navCur, duomuPrev: history.state.duomuPrev, ...((h === "#/file" || h.startsWith("#/file?")) ? { leaderChat: true, leaderChatHash: history.state.leaderChatHash } : {}) }, "", h); (0, shared.closeRouteOverlays)(); }
    if (h.startsWith("#/p/")) { next = "pane"; id = decodeURIComponent(h.slice(4)); }
    else if (h.startsWith("#/x/")) { next = "ext"; id = decodeURIComponent(h.slice(4)); }
    else if (h.startsWith("#/h/")) { next = "ext"; id = "h:" + decodeURIComponent(h.slice(4)); }
    else if (h === "#/file" || h.startsWith("#/file?")) { next = "file"; id = h.slice(6); }
    else if (h === duomuMainRoute.home || entry || delivery) { next = "collie"; id = entry?.[1] || null; }
    else if (h === "#/auto") next = "auto";
    else if ((0, shared.inboxLink)(h, { extension: true })) { next = "auto"; id = h; }
    else if (h.startsWith("#/auto/")) { next = "auto"; id = h.slice(7); }
    else if (h === "#/devices") next = "devices";
    else if (h.startsWith("#/devices/")) { next = "devices"; id = h.slice(10); }
    else if (settings) { next = "settings"; id = settings[1]; }
    else if (h === "#/changelog") next = "changelog";
    else if (h === "#/tasks") {
      if (typeof shared.isMobile5Tab === "function" && shared.isMobile5Tab()) {
        next = "tasks";
      } else {
        replaceHash(duomuMainRoute.home);
        route();
        if (typeof shared.toggleTaskPanel === "function") shared.toggleTaskPanel(true);
        return;
      }
    }
    else if (h === "#/more") {
      if (typeof shared.isMobile5Tab === "function" && shared.isMobile5Tab()) {
        next = "more";
      } else {
        replaceHash(duomuMainRoute.home);
        route();
        return;
      }
    }
    else if (h === "#/today") {
      if ((0, shared.wbOn)()) {
        replaceHash("#/wb");
        route();
        return;
      }
      if (typeof shared.isMobile5Tab === "function" && shared.isMobile5Tab()) {
        next = "today";
      } else {
        replaceHash(duomuMainRoute.home);
        route();
        return;
      }
    }
    else if ((h === "#/wb" || h.startsWith("#/wb/")) && (0, shared.wbOn)()) { next = "wb"; id = decodeURIComponent(h.slice(5)); }
    else if (!h && typeof shared.isMobile5Tab === "function" && shared.isMobile5Tab()) {
      const dest = duomuMainRoute.home;
      replaceHash(dest);
      h = dest;
      next = "collie";
    }
    else if (h === "#/kb" || h.startsWith("#/kb/")) {
      const sub = h === "#/kb" ? "" : decodeURIComponent(h.slice(5).replace(/^\/+/, ""));
      if (shared.kbTabAvailable?.()) {
        const dest = sub === "map" ? "#/auto/kb/map" : "#/auto/kb";
        replaceHash(dest);
        route();
        return;
      }
      replaceHash(duomuMainRoute.home);
      route();
      return;
    }
    else if (!(0, shared.narrow)()) {
      // Desktop has no empty home: reopen where you were on fresh launch, else Duomu.
      let dest = duomuMainRoute.home;
      if (!booted && !h) {
        let last = settingsAlias(duomuMainRoute.canonical(shared.store.get("last", duomuMainRoute.home)));
        if (kbLegacySettings(last)) last = kbSettings;
        const ok = last.startsWith("#/p/") ? !!(0, shared.find)(decodeURIComponent(last.slice(4))) : (last === duomuMainRoute.home || last === shared.legacyInboxPath || settingsRoute.test(last) || /^#\/(auto(\/(?:inbox|events(?:\/(?:events|threads|logs)(?:\?[^#]*)?)?|timers|memory|kb(?:\/map)?|hooks)|\/hooks\/[\w%./-]+)?|devices(\/(?:connect|machines|stats))?|changelog|wb(\/(?:[a-z0-9-]+|_\/(?:modules|overview|settings|messages|timers|memory|machines|item\/[a-z0-9-]+)))?)$/.test(last)) && ((0, shared.wbOn)() || !last.startsWith("#/wb")) && (!shared.kbTabAvailable || shared.kbTabAvailable() || !last.startsWith("#/auto/kb"));
        if (ok) dest = last;
      }
      replaceHash(dest);
      if (hostedRoute(dest)) { route(); return; }
      h = dest;
      if (h.startsWith("#/p/")) { next = "pane"; id = decodeURIComponent(h.slice(4)); }
      else if (h === shared.legacyInboxPath) { next = "auto"; id = "inbox"; }
      else if (h.startsWith("#/auto/")) { next = "auto"; id = h.slice(7); }
      else if (h.startsWith("#/devices/")) { next = "devices"; id = h.slice(10); }
      else if (h.startsWith("#/wb")) { next = "wb"; id = decodeURIComponent(h.slice(5)); }
      else if (settingsRoute.test(h)) { next = "settings"; id = settingsRoute.exec(h)[1]; }
      else next = h === duomuMainRoute.home ? "collie" : h.slice(2);
    }
    const activityRoute = next === "auto" ? (0, shared.activityLogsParseRoute)(id) : null;
    const requestedAutoTab = next === "auto"
      ? (id?.startsWith("memory?") ? "memory"
        : h === shared.legacyInboxPath ? "inbox"
        : activityRoute ? "events"
        : id?.startsWith("kb") ? (shared.kbTabAvailable?.() ? "kb" : "inbox")
        : id && autoTabs.has(id) ? id
        : id?.startsWith("hooks/") ? "hooks"
        : "")
      : "";
    if (next === "auto" && id?.startsWith("kb") && !shared.kbTabAvailable?.()) {
      id = "inbox";
      replaceHash("#/auto");
    }
    const requestedDevTab = next === "devices" && id && devTabs.has(id) ? id : "";
    if (!sharing && next && next !== "file") shared.store.set("last", entry || delivery ? duomuMainRoute.home : hosted?.path || h);
    if (next === "pane" || (next === "ext" && h.startsWith("#/x/"))) shared.store.set("share-recent", h);
    if (shared.decidedAt && (shared.decidedAt.view !== next || shared.decidedAt.id !== id)) (0, shared.hideDecided)();
    const fromDrawer = next === "devices" && requestedDevTab === "stats" && !!(history.state?.fromDrawer || shared.statsFromDrawer);
    if (next === "devices") {
      shared.statsFromDrawer = fromDrawer;
      if (typeof history.replaceState === "function") {
        if (fromDrawer && !history.state?.fromDrawer) {
          history.replaceState({ ...(history.state || {}), fromDrawer: true }, "");
        } else if (!fromDrawer && history.state?.fromDrawer) {
          const st = { ...(history.state || {}) };
          delete st.fromDrawer;
          history.replaceState(st, "");
        }
      }
    } else shared.statsFromDrawer = false;
    if (next === shared.view && hosted === hostedPage && id === (next === "ext" ? shared.extCur : shared.current)) {
      if (next === "auto" && (requestedAutoTab || activityRoute)) {
        const tabChanged = requestedAutoTab && shared.autoTab !== requestedAutoTab;
        if (tabChanged) shared.store.set("autoTab", shared.autoTab = requestedAutoTab);
        const subChanged = activityRoute ? (0, shared.activityLogsApplyRoute)(activityRoute) : false;
        if (tabChanged) (0, shared.openAuto)(null, true);
        else if (subChanged && activityRoute.sub === "logs") (0, shared.activityLogsOpen)();
        else if (subChanged) (0, shared.drawAuto)(shared.autoData.triggers);
      }
      if (next === "devices" && requestedDevTab && shared.devTab !== requestedDevTab) {
        shared.devTab = requestedDevTab;
        if (!fromDrawer) shared.store.set("devTab", requestedDevTab);
        (0, shared.openDevices)(null);
      } else if (next === "devices" && !requestedDevTab && shared.devTab !== shared.store.get("devTab", "machines")) {
        shared.devTab = shared.store.get("devTab", "machines");
        (0, shared.openDevices)(null);
      }
      (0, shared.syncFile)();
      if (next === "collie" || next === "tasks") (0, shared.syncRun)();
      if ((0, shared.skipClosedPane)(prevIdx)) return;
      if (next === "collie" && (history.state?.taskPanel?.layer || shared.taskPanelLayer)) (0, shared.syncTaskPanel)(history.state?.taskPanel);
      if (next === "devices") (0, shared.syncMachineDetail)(history.state?.machine);
      (0, shared.syncHeaderStatus)();
      if ((0, shared.inboxOpen)()) (0, shared.syncInboxConv)();
      shared.inboxLark.syncMenu?.(history.state?.inboxMenu);
      (0, shared.restoreRouteOverlays)(history.state?.overlays, prevIdx);
      if (typeof shared.syncMobile5Tab === "function") shared.syncMobile5Tab();
      return;
    }
    (0, shared.hideSessionCwdTips)();
    // Snapshot the departing view right before its DOM is hidden.
    if (prevView && performance.now() >= (shared.programmaticScrollUntil || 0)) {
      shared.captureViewScroll?.(prevView, prevId, prevIdx);
    }
    if (next !== "file" && prevView === "file") shared.quoteSelection.clear();
    if (!shared.keepFeedbackFile && (0, shared.$)("#app").classList.contains("has-file") && (next === "file" || matchMedia("(max-width: 1000px)").matches)) {
      (0, shared.closeFilePane)({ routeChange: true });
    }
    if (shared.view === "file" && next !== "file") {
      if (typeof shared.abortWideFileLoad === "function") (0, shared.abortWideFileLoad)();
      (0, shared.$)("#rv-body > .fv-html-sandbox")?.remove();
    }
    if (next !== prevView || id !== prevId) typeof shared.delegated !== "undefined" && shared.delegated.leave();
    if (shared.view === "ext" && (next !== "ext" || id !== shared.extCur)) { (0, shared.closeExt)(); shared.extCur = null; }
    if (shared.view === "pane" && (next !== "pane" || id !== shared.current)) (0, shared.closeStream)();
    if (shared.activeInboxLink && id !== shared.current) (0, shared.endInboxLink)();
    if (shared.view === "auto" && next !== "auto") {
      clearInterval(shared.autoTimer); shared.inboxPreload.stop(); shared.inboxLark.close(); (0, shared.closeBotWizard)();
      // The hidden auto view keeps its DOM connected; stop the KB settings
      // poll explicitly so a detached-looking card cannot keep requesting.
      shared.stopKBSettingsPoll?.();
      if (typeof shared.closeTimerHistory === "function") shared.closeTimerHistory({ silent: true });
    }
    if (shared.view === "devices" && next !== "devices") {
      clearInterval(shared.devTimer);
      shared.machineDetail = null;
      shared.machineDisk.detach();
      shared.machineMonitor?.detach?.();
    }
    if (prevView === "settings" && next !== "settings") shared.closeSettings();
    if (prevView === "tasks" && next !== "tasks" && typeof shared.unmountTasksView === "function") shared.unmountTasksView();
    if (shared.view === "changelog" && next !== "changelog") (0, shared.closeChangelog)();
    if ((0, shared.workbenchInbox)() && (next !== "wb" || id !== shared.wbMessagesPage)) (0, shared.closeWorkbenchInbox)();
    // A root phone tab stays drawn when another view covers it.
    const parked = next !== prevView && !!shared.tabShell?.leave(prevView, prevId);
    if ((prevView === "wb" || hostedPage) && next !== "wb" && !hosted && !parked) shared.workbench.close();
    hostedPage = hosted;
    if (next !== "collie") {
      shared.taskDelivery.reset();
      shared.readPlacement++;
      shared.readOpenPending = false;
      shared.pendingOpen = false;
      // A jump in flight must not keep firing or settle against a hidden view.
      if (typeof shared.mainChatScroll !== "undefined") shared.mainChatScroll?.cancelNavigation?.();
      if (typeof shared.optCompose !== "undefined") shared.optCompose?.onLeaveDuomu?.();
      if (typeof shared.focusRead !== "undefined") shared.focusRead?.exit?.({ reason: "leave", fromHistory: true });
      (0, shared.hideSearchPanel)();
      (0, shared.closeRun)();
    }
    shared.view = next; shared.current = next === "ext" ? null : id;
    shared.leaderPinViewChange?.(next);
    if (next === "pane" || next === "ext") shared.lastSideRow = id || "";
    if (next !== "auto") shared.memReveal = "";
    else if (id?.startsWith("memory?")) {
      shared.memReveal = new URLSearchParams(id.slice("memory?".length)).get("file") || "";
    }
    if (next === "auto" && requestedAutoTab && shared.autoTab !== requestedAutoTab) shared.store.set("autoTab", shared.autoTab = requestedAutoTab);
    if (next === "auto" && activityRoute) (0, shared.activityLogsApplyRoute)(activityRoute);
    if (next === "auto" && (0, shared.hooksSub)() && shared.autoTab !== "hooks") { shared.autoTab = "hooks"; shared.store.set("autoTab", shared.autoTab); }
    if (next === "devices" && requestedDevTab) {
      shared.devTab = requestedDevTab;
      if (!fromDrawer) shared.store.set("devTab", requestedDevTab);
    } else if (next === "devices" && !requestedDevTab) {
      shared.devTab = shared.store.get("devTab", "machines");
    }
    if (next === "pane" && shared.current) (0, shared.rememberPaneMode)(shared.current);
    const nextKey = shared.routeKeyFor?.(next, id, next === "pane" ? (0, shared.curMode)() : undefined);
    const byIdx = wasExistingIdx ? shared.scrollByIdx?.get(navCur) : null;
    const quickSaved = shared.takeQuickviewScroll?.(prevIdx, nextKey);
    const saved = quickSaved
      || (byIdx && byIdx.routeKey === nextKey ? byIdx : null)
      || (next === "collie" || next === "auto" || next === "devices" || next === "settings" || next === "changelog" || next === "file" ? shared.scrollByRoute?.get(nextKey) : null);
    document.body.classList.toggle("view-duomu", next === "collie");
    // An open conversation hides the tab bar only while its page is on screen.
    shared.syncInboxChrome?.();
    document.body.classList.toggle("reading-file", next === "file");
    document.body.classList.toggle("show-main", !!next);
    document.body.classList.toggle("workbench-active", next === "wb" || !!hosted);
    document.body.classList.toggle("wb-hosted", !!hosted);
    if (prevView !== next && (prevView === "pane" || prevView === "ext")) shared.measureThread?.((0, shared.$)(prevView === "pane" ? "#thread" : "#x-thread"));
    for (const [id, v] of VIEW_IDS) {
      const node = (0, shared.$)(id);
      const off = next !== v && !(hosted && v === "wb");
      if (node && node.hidden !== off) node.hidden = off;
    }
    const kept = !!shared.tabShell?.enter(next, id);
    if (hosted) void shared.workbench.open(hosted.page);
    // Named by ID: a page-wide search would walk every parked tab.
    const openView = VIEW_IDS.find(([, v]) => v === next)?.[0];
    const head = openView && (0, shared.$)(`.main > ${openView} ${next === "file" ? ".rv-head-inner" : "> .d-head"}`);
    if (next !== "wb" && head && shared.sidebarToggle.parentElement !== head) head.prepend(shared.sidebarToggle);
    if (prevView && typeof shared.scheduleRouteSidebar === "function") {
      (0, shared.scheduleRouteSidebar)(next === "ext" || next === "pane" ? id : "");
    } else {
      (0, shared.renderSide)();
    }
    if (kept) {
      // Its page is already on screen; the tab's own refresh does the rest.
      if (next === "collie" || next === "tasks") (0, shared.syncRun)();
    } else if (next === "collie") {
      (0, shared.prefetchTasks)();
      shared.superRead.reopen();
      shared.superJumpBack = null;
      if (id) {
        shared.readOpenPending = false;
        // Open the navigation before the forced render so the frame cannot
        // flash the live tail; jumpToEntry replaces this token with its own.
        if (typeof shared.mainChatScroll !== "undefined") {
          shared.mainChatScroll?.beginNavigation?.("route-entry", id);
        }
        (0, shared.renderSuper)({ force: true });
      } else if (shared.superRead.read) (0, shared.openSuperRead)(saved, !!quickSaved);
      else {
        shared.readOpenPending = true;
        if (saved && !saved.history) (0, shared.leaveHistory)();
        if (saved && !saved.atBottom) (0, shared.renderSuper)({ force: true, restore: saved });
        else (0, shared.renderSuper)({ force: true, scrollBottom: true });
      }
      (0, shared.syncRun)();
      if (id) (0, shared.jumpToEntry)(id);
      (0, shared.renderTarget)(true);
      if (!(0, shared.narrow)() && !shared.touchMQ.matches && !(0, shared.$)("#super-search")?.open) (0, shared.$)("#super-input").focus({ preventScroll: true });
    }
    if (next === "auto" && !kept) (0, shared.openAuto)(shared.memReveal ? null : saved, true);
    if (next === "devices") (0, shared.openDevices)(saved);
    if (next === "devices") (0, shared.syncMachineDetail)(history.state?.machine);
    if (next === "settings") shared.openSettings(id, saved);
    if (next === "changelog") (0, shared.renderChangelog)(saved);
    if (next === "tasks" && !kept && typeof shared.mountTasksView === "function") {
      // The chat and #/tasks share one panel: close the chat's before mounting it as the page.
      if (prevView === "collie") (0, shared.syncTaskPanel)(null);
      shared.mountTasksView();
      (0, shared.syncRun)();
    }
    if (next === "more" && !kept && typeof shared.renderMoreView === "function") shared.renderMoreView({ retry: prevView !== "more" });
    if (next === "today" && !kept) { (0, shared.prefetchTasks)(); if (typeof shared.renderTodayFallback === "function") shared.renderTodayFallback(); }
    if (next === "wb" && !kept) {
      shared.workbench.open(id);
      if ((0, shared.workbenchInbox)()) (0, shared.openWorkbenchInbox)(saved);
    }
    if (next === "file") (0, shared.openWideFile)(id, saved);
    if (next === "ext") (0, shared.openExt)(id, saved);
    if (next === "pane") {
      (0, shared.$)("#gone").hidden = true;
      (0, shared.$)("#log").textContent = "";
      (0, shared.resetChat)({ park: true });
      (0, shared.resetScreen)();
      (0, shared.renderHead)();
      (0, shared.$)("#composer")._selectDraft();
      (0, shared.openStream)(saved);
      if (!(0, shared.narrow)() && !shared.touchMQ.matches) (0, shared.$)("#input").focus({ preventScroll: true });
    }
    (0, shared.syncFile)();
    if (shared.hdrStatus.openId || shared.hdrStatus.pinnedId) (0, shared.closeHeaderStatus)({ fromHistory: true });
    // Leaving the chat, or returning to a parked one, with its panel closed: syncing would only measure the dock.
    const panelIdle = (kept || next !== "collie") && !history.state?.taskPanel && (0, shared.$)("#task-panel").hidden;
    if (!panelIdle && (next === "collie" || (prevView === "collie" && next !== "tasks"))) (0, shared.syncTaskPanel)(next === "collie" ? history.state?.taskPanel : null);
    shared.inboxLark.syncMenu?.(history.state?.inboxMenu);
    (0, shared.restoreRouteOverlays)(history.state?.overlays, prevIdx);
    (0, shared.fitHeaderStatus)();
    (0, shared.maybeRefreshHeaderStatus)();
    if (typeof shared.syncMobile5Tab === "function") shared.syncMobile5Tab();
  }
  addEventListener("popstate", route);
  addEventListener("hashchange", route);

});
