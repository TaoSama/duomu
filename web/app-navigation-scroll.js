duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get scrollByIdx() { return scrollByIdx; },
    get scrollByRoute() { return scrollByRoute; },
    get programmaticScrollUntil() { return programmaticScrollUntil; }, set programmaticScrollUntil(value) { programmaticScrollUntil = value; },
    get markProgrammaticScroll() { return markProgrammaticScroll; },
    get routeKeyFor() { return routeKeyFor; },
    get viewScroller() { return viewScroller; },
    get captureDuomuAnchor() { return captureDuomuAnchor; },
    get duomuAnchorElement() { return duomuAnchorElement; },
    get duomuAnchorTop() { return duomuAnchorTop; },
    get captureViewScroll() { return captureViewScroll; },
    get restoreSimpleScroll() { return restoreSimpleScroll; },
  };

  // Saved reading position per history entry (duomuIdx) and per logical route.
  const scrollByIdx = new Map();
  const scrollByRoute = new Map();
  let programmaticScrollUntil = 0;
  let scrollTrackRAF = 0;

  const markProgrammaticScroll = (ms = 90) => {
    programmaticScrollUntil = Math.max(programmaticScrollUntil, performance.now() + ms);
  };
  function routeKeyFor(v, id, paneView) {
    if (v === "collie") return "collie";
    if (v === "auto") return "auto:" + shared.autoTab;
    if (v === "devices") return "devices:" + shared.devTab;
    if (v === "settings") return "settings:" + (id || shared.current);
    if (v === "changelog") return "changelog";
    if (v === "wb") return "wb:" + (id || "");
    if (v === "file") return "file:" + (id || "");
    if (v === "ext") return "ext:" + (id || "");
    if (v === "pane") return "pane:" + (id || "") + ":" + (paneView || (0, shared.$)("#viewer")?.dataset.mode || (0, shared.curMode)());
    return "";
  }
  function viewScroller(v = shared.view) {
    if (v === "collie") return (0, shared.$)("#super-thread")?.parentElement || null;
    if (v === "auto") return (0, shared.$)("#auto-body");
    if (v === "devices") return (0, shared.$)("#devices-body");
    if (v === "settings") return (0, shared.$)("#v-settings > .auto-body:not([hidden])");
    if (v === "changelog") return (0, shared.$)("#changelog-body");
    if (v === "wb") return (0, shared.workbenchInbox)() ? (0, shared.$)("#auto-body") : (0, shared.$)("#wb-main");
    if (v === "file") return (0, shared.$)("#rv-scroller");
    if (v === "ext") return (0, shared.$)("#x-thread")?.parentElement || null;
    if (v === "pane") {
      const m = (0, shared.$)("#viewer")?.dataset.mode || (0, shared.curMode)();
      if (m === "screen") return (0, shared.$)("#screen");
      if (m === "log") return (0, shared.$)("#log");
      return (0, shared.scroller)((0, shared.$)("#thread"));
    }
    return null;
  }
  function duomuAnchorElement(snap) {
    if (!snap?.anchorId) return null;
    return (0, shared.$)("#super-thread")?.querySelector(`:is(.msg, .event)[data-id="${CSS.escape(snap.anchorId)}"]`) || null;
  }
  function duomuAnchorTop(sc, snap, el = duomuAnchorElement(snap)) {
    return el ? sc.scrollTop + el.getBoundingClientRect().top - sc.getBoundingClientRect().top - snap.anchorOffset : snap.scrollTop;
  }
  // Main-chat anchors come from the single controller; the DOM fallback only
  // covers callers that run before it has attached (early route restoration).
  function captureDuomuAnchor(sc, keepUnread = false) {
    const snap = shared.mainChatScroll?.captureSnapshot?.();
    if (snap && !snap.atBottom && snap.anchorId) {
      return { anchorId: snap.anchorId, anchorOffset: snap.anchorOffset };
    }
    const box = (0, shared.$)("#super-thread");
    if (!box || !sc || sc.clientHeight <= 0) return null;
    const msgs = box.querySelectorAll(".msg[data-id]");
    if (!msgs.length) return null;
    const sr = sc.getBoundingClientRect();
    if (keepUnread) {
      const divider = box.querySelector(".super-unread-separator");
      const y = divider?.getBoundingClientRect().top - sr.top;
      const next = y >= -4 && y <= 24 && divider.nextElementSibling?.querySelector(".msg[data-id]");
      if (next) return { anchorId: next.dataset.id, anchorOffset: next.getBoundingClientRect().top - sr.top };
    }
    const edge = sr.top + 4;
    let lo = 0, hi = msgs.length - 1, pick = msgs[msgs.length - 1];
    while (lo <= hi) {
      const mid = (lo + hi) >> 1;
      const mr = msgs[mid].getBoundingClientRect();
      if (mr.bottom > edge) {
        pick = msgs[mid];
        hi = mid - 1;
      } else {
        lo = mid + 1;
      }
    }
    const anchorId = pick?.dataset.id || "";
    if (!anchorId) return null;
    return { anchorId, anchorOffset: pick.getBoundingClientRect().top - sr.top };
  }
  function captureViewScroll(v = shared.view, id = (v === "ext" ? shared.extCur : shared.current), idx = shared.navCur) {
    if (!v) return null;
    const sc = viewScroller(v);
    if (!sc || sc.clientHeight <= 0) return null;
    const dist = sc.scrollHeight - sc.scrollTop - sc.clientHeight;
    const history = v === "collie" && shared.readingHistory;
    const atBottom = !history && dist <= shared.AT_BOTTOM_PX;
    const routeKey = routeKeyFor(v, id);
    const snap = { routeKey, atBottom, scrollTop: sc.scrollTop, anchorId: "", anchorOffset: 0 };
    if (routeKey === "devices:machines" && shared.machineDetail) {
      snap.atBottom = false;
      snap.scrollTop = shared.machineDetail.scrollTop;
    }
    if (v === "collie" && !atBottom) {
      snap.history = history;
      snap.readId = shared.superRead.read?.id;
      snap.firstUnread = shared.superRead.read?.first_unread;
      const anc = captureDuomuAnchor(sc);
      if (anc) {
        snap.anchorId = anc.anchorId;
        snap.anchorOffset = anc.anchorOffset;
      }
    }
    if (typeof idx === "number") scrollByIdx.set(idx, snap);
    if (routeKey) scrollByRoute.set(routeKey, snap);
    return snap;
  }
  function restoreSimpleScroll(el, snap) {
    if (!el || !snap) return;
    const apply = () => {
      if (el.clientHeight <= 0) return;
      markProgrammaticScroll();
      el.scrollTop = snap.atBottom ? el.scrollHeight : snap.scrollTop;
    };
    apply();
    if (typeof requestAnimationFrame === "function") requestAnimationFrame(apply);
  }
  document.addEventListener("scroll", (ev) => {
    if (!shared.booted || !shared.view || performance.now() < programmaticScrollUntil) return;
    const sc = viewScroller(shared.view);
    if (!sc || ev.target !== sc || sc.clientHeight <= 0) return;
    if (scrollTrackRAF) return;
    scrollTrackRAF = requestAnimationFrame(() => {
      scrollTrackRAF = 0;
      if (!shared.view || performance.now() < programmaticScrollUntil) return;
      captureViewScroll(shared.view, shared.view === "ext" ? shared.extCur : shared.current, shared.navCur);
    });
  }, { capture: true, passive: true });
});
