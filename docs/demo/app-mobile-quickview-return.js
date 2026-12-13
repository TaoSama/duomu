collieApp.register(function* (shared) {
  "use strict";
  yield {
    get captureQuickviewSource() { return captureQuickviewSource; },
    get recaptureQuickviewSource() { return recaptureQuickviewSource; },
    get markQuickviewHistory() { return markQuickviewHistory; },
    get replaceQuickviewTarget() { return replaceQuickviewTarget; },
    get restoreQuickviewReturn() { return restoreQuickviewReturn; },
    get takeQuickviewScroll() { return takeQuickviewScroll; },
  };

  const currentHash = () => shared.normHash(location.hash);
  const BASE_DROP = [
    "quickView", "quickSource", "quickReturn", "file", "run", "runStart", "reader", "readerStart",
    "taskPanel", "machine", "inboxMenu", "overlays", "hs", "delivery", "closedPane", "fromDrawer",
  ];
  let lastSignature = "";
  let waitingSignature = "";
  let cancelSidebarRestore = null;
  let armedSource = null;

  function matchingSource(source) {
    return source && source.sourceIdx === shared.navCur && source.sourceHash === currentHash() ? source : null;
  }
  function sourceForCurrentStep() {
    return matchingSource(history.state?.quickSource) || matchingSource(armedSource);
  }

  function sideScroller() {
    const scroll = (0, shared.$)(".side-scroll");
    if (!scroll) return null;
    const side = (0, shared.$)("#session-sidebar");
    // A short landscape phone lets the whole sidebar scroll instead.
    return scroll.clientHeight > 0 && scroll.scrollHeight > scroll.clientHeight + 1 ? scroll : (side || scroll);
  }

  function firstVisibleRow(scroller) {
    if (!scroller?.querySelectorAll) return null;
    const top = scroller.getBoundingClientRect().top;
    for (const row of scroller.querySelectorAll("[data-row]")) {
      const rect = row.getBoundingClientRect();
      if (rect.height > 0 && rect.bottom > top + 2) {
        return { key: row.dataset.row || "", offset: rect.top - top };
      }
    }
    return null;
  }

  function captureSidebar() {
    const scroller = sideScroller();
    const anchor = firstVisibleRow(scroller);
    const derived = shared.store.get("sideDerivedOpen", {});
    return {
      query: shared.sideQuery || "",
      view: shared.sideView || "all",
      kind: shared.sideKind || "",
      extAll: !!shared.extAll,
      fold: { ...(shared.sideFold || {}) },
      derived: derived && typeof derived === "object" ? derived : {},
      lastRow: shared.lastSideRow || "",
      scrollTop: scroller?.scrollTop || 0,
      rowKey: anchor?.key || "",
      rowOffset: anchor?.offset || 0,
      viewsLeft: (0, shared.$)("#side-view")?.scrollLeft || 0,
      onlyLeft: (0, shared.$)("#side-only")?.scrollLeft || 0,
    };
  }

  function captureQuickviewSource(identity = null) {
    armedSource = null;
    if (cancelSidebarRestore) { cancelSidebarRestore(); cancelSidebarRestore = null; }
    const sourceIdx = identity?.sourceIdx ?? shared.navCur;
    const sourceHash = identity?.sourceHash ?? currentHash();
    const viewScroll = shared.view
      ? shared.captureViewScroll?.(shared.view, shared.view === "ext" ? shared.extCur : shared.current, sourceIdx)
      : null;
    const snapshot = {
      token: `${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 8)}`,
      sourceIdx,
      sourceHash,
      view: shared.view || "",
      id: shared.view === "ext" ? shared.extCur : shared.current,
      viewScroll,
      side: captureSidebar(),
      mainRail: shared.view === "collie" ? shared.captureMainRail?.() : null,
      globalSearch: shared.view === "collie" ? shared.captureGlobalSearch?.() || null : null,
      queryRails: shared.captureQueryRails?.() || null,
      task: shared.view === "collie" ? shared.captureTaskView?.() : null,
    };
    history.replaceState({ ...(history.state || {}), quickSource: snapshot }, "", location.hash);
    return snapshot;
  }

  function recaptureQuickviewSource() {
    const previous = history.state?.quickSource;
    if (!previous || previous.sourceHash !== currentHash() ||
        (previous.view && previous.view !== shared.view)) return null;
    return captureQuickviewSource(previous);
  }

  function markQuickviewHistory() {
    lastSignature = `${shared.navCur}|${currentHash()}|${history.state?.quickView ? 1 : 0}`;
  }

  function restoreSidebar(snapshot, source) {
    if (!snapshot) return;
    shared.sideQuery = snapshot.query || "";
    shared.sideView = snapshot.view || "all";
    shared.sideKind = snapshot.kind || "";
    shared.extAll = !!snapshot.extAll;
    if (shared.sideFold) {
      for (const key of Object.keys(shared.sideFold)) delete shared.sideFold[key];
      Object.assign(shared.sideFold, snapshot.fold || {});
    }
    shared.store.set("sideFold", snapshot.fold || {});
    shared.store.set("sideDerivedOpen", snapshot.derived || {});
    shared.lastSideRow = snapshot.lastRow || "";
    const input = (0, shared.$)("#side-search-input");
    if (input && !(0, shared.isSideComposing)()) input.value = shared.sideQuery;
    (0, shared.renderSessions)();
    const views = (0, shared.$)("#side-view"), only = (0, shared.$)("#side-only");
    if (views) views.scrollLeft = snapshot.viewsLeft || 0;
    if (only) only.scrollLeft = snapshot.onlyLeft || 0;

    const scroller = sideScroller();
    if (!scroller) return;
    let disposed = false, timer = 0, observer = null;
    const current = () => shared.navCur === source.sourceIdx && currentHash() === source.sourceHash;
    const cleanup = () => {
      disposed = true;
      clearTimeout(timer);
      observer?.disconnect();
      document.removeEventListener("wheel", interrupt, true);
      document.removeEventListener("touchstart", interrupt, true);
      document.removeEventListener("pointerdown", interrupt, true);
      document.removeEventListener("keydown", interrupt, true);
      if (cancelSidebarRestore === cleanup) cancelSidebarRestore = null;
    };
    const interrupt = () => cleanup();
    const apply = () => {
      if (disposed) return;
      if (!current()) { cleanup(); return; }
      (0, shared.markProgrammaticScroll)();
      const row = snapshot.rowKey ? scroller.querySelector(`[data-row="${CSS.escape(snapshot.rowKey)}"]`) : null;
      if (row && row.getBoundingClientRect().height > 0) {
        const top = scroller.getBoundingClientRect().top;
        scroller.scrollTop += row.getBoundingClientRect().top - top - (snapshot.rowOffset || 0);
      } else {
        scroller.scrollTop = snapshot.scrollTop || 0;
      }
    };
    cancelSidebarRestore?.();
    cancelSidebarRestore = cleanup;
    document.addEventListener("wheel", interrupt, { capture: true, passive: true });
    document.addEventListener("touchstart", interrupt, { capture: true, passive: true });
    document.addEventListener("pointerdown", interrupt, true);
    document.addEventListener("keydown", interrupt, true);
    apply();
    requestAnimationFrame(apply);
    const groups = (0, shared.$)("#side-groups");
    if (groups && typeof MutationObserver === "function") {
      observer = new MutationObserver(() => requestAnimationFrame(apply));
      observer.observe(groups, { childList: true, subtree: true });
    }
    timer = setTimeout(cleanup, 1800);
  }

  function takeQuickviewScroll(previousIdx, routeKey) {
    const persisted = matchingSource(history.state?.quickSource);
    const snapshot = (persisted && !persisted.scrollConsumed ? persisted : null) || matchingSource(armedSource);
    if (!(previousIdx > shared.navCur) || !snapshot || snapshot.scrollConsumed) return null;
    const saved = snapshot.viewScroll;
    if (!saved || saved.routeKey !== routeKey) return null;
    if (snapshot === persisted) {
      const nextSource = { ...snapshot, scrollConsumed: true };
      history.replaceState({ ...history.state, quickSource: nextSource }, "", location.hash);
    } else {
      snapshot.scrollConsumed = true;
    }
    return saved;
  }

  function consumeQuickSource() {
    if (!history.state?.quickSource) return;
    const next = { ...history.state };
    delete next.quickSource;
    history.replaceState(next, "", location.hash);
  }

  function sourceViewReady(snapshot) {
    if (!snapshot.view) return true;
    if (shared.view !== snapshot.view) return false;
    if (snapshot.view === "ext") return shared.extCur === snapshot.id;
    if (snapshot.view === "pane") return shared.current === snapshot.id;
    return true;
  }

  function restoreQuickviewReturn() {
    const state = history.state || {};
    const signature = `${shared.navCur}|${currentHash()}|${state.quickView ? 1 : 0}`;
    if (signature === lastSignature) return;
    const snapshot = sourceForCurrentStep();
    if (state.quickView || !snapshot) {
      lastSignature = signature;
      return;
    }
    // popstate/hashchange listeners can run before navigation has switched views.
    // Keep the step unconsumed until its controller can accept the restore.
    if (!sourceViewReady(snapshot)) {
      if (waitingSignature !== signature) {
        waitingSignature = signature;
        requestAnimationFrame(() => {
          waitingSignature = "";
          restoreQuickviewReturn();
        });
      }
      return;
    }
    lastSignature = signature;
    restoreSidebar(snapshot.side, snapshot);
    if (snapshot.view === "collie") {
      shared.restoreMainRail?.(snapshot.mainRail);
      if (snapshot.globalSearch) shared.restoreGlobalSearch?.(snapshot.globalSearch);
      shared.restoreTaskView?.(snapshot.task);
    }
    shared.restoreQueryRails?.(snapshot.queryRails);
    consumeQuickSource();
    armedSource = null;
  }

  function replaceQuickviewTarget(hash) {
    const source = history.state?.quickSource || armedSource;
    armedSource = source || null;
    const drop = [...BASE_DROP];
    if (!hash.startsWith("#/inbox/") && !hash.startsWith("#/auto/inbox")) drop.push("inboxConv", "inboxTopic");
    shared.replaceHash(hash, {
      colliePrev: source?.sourceHash || "",
    }, drop);
    return source;
  }
});
