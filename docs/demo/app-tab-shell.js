// Switching between the phone's root tabs. A tab that has been drawn is parked
// when you leave it: its DOM, layout and scroll positions stay, so coming back
// only has to paint. Each tab registers how it warms up, shows and updates
// (docs/runbook/web-perf.md); the router calls in here.
duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get tabShell() { return tabShell; },
  };

  // A parked tab catches up only once nobody has touched the page for a while.
  // Both that wait and the gap between two rounds grow with what the last round
  // took, so a tap rarely lands on one. Opened earlier, show() draws the changes.
  // Under constant scrolling or typing it still catches up every MAX_STALE_MS.
  const PARKED_REFRESH_MS = 2000, QUIET_MS = 1000, COST_RATIO = 20, UNKNOWN_COST_MS = 100, MAX_STALE_MS = 30_000;
  const IDLE_TIMEOUT_MS = 2000;
  const WARM_ORDER = ["inbox", "tasks", "today", "chat", "more"];
  const canPark = typeof CSS !== "undefined" && !!CSS.supports?.("content-visibility", "hidden");

  const tabs = new Map();      // id → registered methods
  const nodes = new Map();     // id → the view element that holds its parked DOM
  const stale = new Map();     // id → when its data first changed since it was drawn
  const refreshAfter = new Map(); // id → earliest time of the next parked refresh
  const costs = new Map();        // id → how long the last round held the page, ms
  const unread = new Map();       // id → timer of a read still to come, 0 when due
  const readAt = new Map();       // id → when its changed data was last read
  let active = "", epoch = 0, painted = true, warming = null;
  let idleHandle = 0, retryTimer = 0, lastInput = -QUIET_MS;
  let afterPaintQueue = [];

  const viewNode = (view) => (0, shared.$)(view === "collie" ? "#v-duomu" : "#v-" + view);
  const rootView = (id) => id === "chat" ? "collie" : id === "inbox" ? "auto" : id === "today" && shared.wbOn?.() ? "wb" : id;
  // Only the root page of a tab parks; pages opened inside one do not.
  function tabOf(view, id) {
    if (!shared.isMobile5Tab?.()) return "";
    if (view === "collie") return id ? "" : "chat";
    if (view === "wb") return id ? "" : "today";
    if (view === "auto") return shared.autoTab === "inbox" && (!id || id === "inbox") ? "inbox" : "";
    return view === "today" || view === "tasks" || view === "more" ? view : "";
  }

  // Work that need not hold up the frame that shows the tab.
  function afterPaint(fn) {
    afterPaintQueue.push(fn);
    if (afterPaintQueue.length > 1) return;
    const run = () => {
      const queue = afterPaintQueue;
      afterPaintQueue = [];
      painted = true;
      for (const job of queue) {
        try { job(); } catch (err) { console.error("tab shell:", err); }
      }
      schedule();
    };
    if (document.hidden) setTimeout(run, 0);
    // One frame draws the tab; the next leaves room for it to reach the screen.
    else requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(run, 0)));
  }

  function cancelIdle() {
    if (!idleHandle) return;
    if (typeof cancelIdleCallback === "function") cancelIdleCallback(idleHandle);
    else clearTimeout(idleHandle);
    idleHandle = 0;
  }
  function schedule() {
    if (idleHandle || document.hidden || !painted || !shared.taskAuthenticated) return;
    const next = nextStale();
    if (!next) return;
    if (next.wait > 0) {
      clearTimeout(retryTimer);
      retryTimer = setTimeout(schedule, next.wait);
      return;
    }
    const work = () => {
      idleHandle = 0;
      const due = nextStale();
      if (due && !(due.wait > 0)) void run(due.id).then(schedule);
      else schedule();
    };
    idleHandle = typeof requestIdleCallback === "function" ? requestIdleCallback(work, { timeout: IDLE_TIMEOUT_MS }) : setTimeout(work, 50);
  }
  function nextStale() {
    let soonest = null;
    for (const [id, since] of stale) {
      if (!tabs.get(id)?.refresh || (id !== active && !nodes.has(id))) { stale.delete(id); continue; }
      if (id === active) return { id, wait: 0 };
      const quiet = Math.max(QUIET_MS, (costs.get(id) ?? UNKNOWN_COST_MS) * COST_RATIO);
      const due = Math.max(refreshAfter.get(id) || 0, lastInput + quiet);
      const wait = Math.min(due, since + MAX_STALE_MS) - performance.now();
      if (!soonest || wait < soonest.wait) soonest = { id, wait };
    }
    return soonest;
  }
  async function run(id, { entered = false } = {}) {
    const version = epoch;
    stale.delete(id);
    const parked = id !== active, start = performance.now();
    try {
      const done = tabs.get(id)?.refresh?.({ parked, entered });
      if (parked) costs.set(id, performance.now() - start);
      await done;
    } catch (err) {
      console.debug("tab refresh:", id, err?.message);
    }
    if (version !== epoch) return;
    refreshAfter.set(id, performance.now() + Math.max(PARKED_REFRESH_MS, (costs.get(id) || 0) * COST_RATIO));
    if (id !== active) layOut(id);
  }
  // The hub says the data behind a parked tab changed. It is read right away,
  // so that a tap finds it here; only drawing it waits for a quiet moment.
  // A burst shares reads, and nothing is read while the page is in the background.
  function changed(id) {
    if (!nodes.has(id) || !tabs.get(id)?.load || unread.has(id)) return;
    unread.set(id, 0);
    readSoon(id);
  }
  function readSoon(id) {
    if (document.hidden) return;
    const wait = (readAt.get(id) ?? -PARKED_REFRESH_MS) + PARKED_REFRESH_MS - performance.now();
    clearTimeout(unread.get(id));
    if (wait > 0) unread.set(id, setTimeout(() => void read(id), wait));
    else void read(id);
  }
  async function read(id) {
    if (document.hidden) { unread.set(id, 0); return; }
    const version = epoch;
    unread.delete(id);
    // Opened meanwhile: refresh() reads it.
    if (!nodes.has(id)) return;
    readAt.set(id, performance.now());
    try {
      await tabs.get(id).load();
    } catch (err) {
      console.debug("tab read:", id, err?.message);
      return;
    }
    if (version === epoch) tabShell.parkedStale(id);
  }
  // Skipped contents are not laid out by themselves; reading a box inside
  // them does it now, in idle time, instead of in the frame of a tap.
  function layOut(id) {
    nodes.get(id)?.querySelector(":scope > .d-head ~ *, :scope > *")?.getBoundingClientRect();
  }

  function park(id, node) {
    if (!canPark || !node) return;
    node.dataset.parked = "";
    nodes.set(id, node);
  }
  function unpark(id) {
    const node = nodes.get(id);
    if (node) delete node.dataset.parked;
    nodes.delete(id);
  }

  // Called by the router before the old view is hidden. True: the tab keeps
  // its DOM, and the router must not tear it down.
  function leave(view, id) {
    const tab = tabOf(view, id), methods = tabs.get(tab);
    active = "";
    if (!methods || !canPark || !shared.taskAuthenticated) return false;
    if (methods.hide?.() === false) return false;
    park(tab, viewNode(view));
    return true;
  }
  // Called once the new view is visible. True: the parked DOM is on screen and
  // the full open path can be skipped.
  function enter(view, id) {
    const tab = tabOf(view, id), methods = tabs.get(tab), node = nodes.get(tab);
    const kept = !!node && node === viewNode(view);
    // Several pages share one view element; whichever opens takes it over.
    for (const [other, host] of nodes) if (host === viewNode(view)) unpark(other);
    active = tab;
    painted = false;
    afterPaint(() => {});
    // Changes not drawn yet go in before the first frame, never after it.
    const changed = stale.delete(tab);
    if (!kept || methods.show?.({ stale: changed }) === false) return false;
    afterPaint(() => {
      if (active !== tab) return;
      shared.loadThumbs?.();
      void run(tab, { entered: true });
    });
    return true;
  }

  async function warm() {
    if (!canPark || warming || !shared.isMobile5Tab?.() || !shared.taskAuthenticated) return;
    const version = epoch;
    warming = version;
    active = tabOf(shared.view, shared.current);
    const idle = () => new Promise((resolve) => {
      if (typeof requestIdleCallback === "function") requestIdleCallback(resolve, { timeout: IDLE_TIMEOUT_MS });
      else setTimeout(resolve, 50);
    });
    for (const id of WARM_ORDER) {
      await idle();
      if (version !== epoch || !shared.isMobile5Tab()) break;
      const methods = tabs.get(id);
      if (!methods?.warm || id === active || nodes.has(id)) continue;
      try {
        const node = viewNode(rootView(id));
        if (!node?.hidden) continue;
        park(id, node);
        const drawn = await methods.warm();
        if (version !== epoch || !nodes.has(id)) continue;
        if (drawn === false) { unpark(id); continue; }
        await idle();
        if (version === epoch) layOut(id);
      } catch (err) {
        if (version === epoch) unpark(id);
        console.debug("tab warm:", id, err?.message);
      }
    }
    if (warming === version) warming = null;
  }

  function reset() {
    epoch++;
    warming = null;
    cancelIdle();
    clearTimeout(retryTimer);
    stale.clear();
    refreshAfter.clear();
    costs.clear();
    for (const timer of unread.values()) clearTimeout(timer);
    unread.clear();
    readAt.clear();
    for (const id of [...nodes.keys()]) unpark(id);
    for (const methods of tabs.values()) methods.reset?.();
  }

  for (const type of ["pointerdown", "touchmove", "wheel", "keydown", "scroll"]) {
    addEventListener(type, () => { lastInput = performance.now(); }, { capture: true, passive: true });
  }
  document.addEventListener("visibilitychange", () => {
    if (document.hidden) { cancelIdle(); return; }
    for (const id of [...unread.keys()]) readSoon(id);
    schedule();
  });

  // Switch as the finger lifts instead of on the click that follows: it comes
  // later, and not at all when the tap also stopped a list that was gliding.
  // Only a short, still, one-finger tap on a parked tab counts; anything else,
  // and every mouse, keyboard or screen reader press, is left to the click.
  // Returns whether a click belongs to a tap that has already switched.
  const TAP_MAX_MS = 500, TAP_SLOP_PX = 10, TAP_CLICK_MS = 700;
  function tapOnLift(bar, open, blocked) {
    let touch = null, tapped = null;
    bar?.addEventListener("touchstart", (e) => {
      const link = e.target.closest("[data-mob-tab]"), at = e.touches[0];
      tapped = null;
      touch = link && e.touches.length === 1 ? { link, x: at.clientX, y: at.clientY, time: e.timeStamp } : null;
    }, { passive: true });
    bar?.addEventListener("touchcancel", () => { touch = null; }, { passive: true });
    bar?.addEventListener("touchend", (e) => {
      const start = touch, at = e.changedTouches[0];
      touch = null;
      if (!start || e.touches.length || e.timeStamp - start.time > TAP_MAX_MS ||
          Math.hypot(at.clientX - start.x, at.clientY - start.y) > TAP_SLOP_PX) return;
      if (!nodes.has(start.link.dataset.mobTab) || blocked()) return;
      tapped = { link: start.link, time: e.timeStamp };
      open(start.link);
    }, { passive: true });
    return (link, e) => {
      const done = tapped?.link === link && e.timeStamp - tapped.time < TAP_CLICK_MS;
      tapped = null;
      return done;
    };
  }

  const tabShell = {
    register(id, methods) { tabs.set(id, methods); },
    markStale(id) {
      if (!stale.has(id)) stale.set(id, performance.now());
      schedule();
    },
    // For live updates whose visible view already redraws itself; no ids: all.
    parkedStale(...ids) { for (const id of ids.length ? ids : [...nodes.keys()]) if (nodes.has(id)) this.markStale(id); },
    changed,
    isActive: (id) => active === id,
    isParked: (id) => nodes.has(id),
    // Forget a parked tab whose DOM another page is about to reuse.
    drop(id) { unpark(id); stale.delete(id); },
    leave, enter, warm, reset, afterPaint, tapOnLift,
  };
});
