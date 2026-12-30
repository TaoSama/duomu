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
  const drawnFrom = new Map();    // id → { seen, data } it was last drawn from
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

  // Whether a parked tab is still current is decided here and nowhere else: its
  // inputs() lists the data it draws from, and the day and the language count for
  // every tab. It is compared as the tab comes back, so data that changed without
  // a parkedStale() is still drawn before the first frame.
  const seenNow = () => [new Date().toDateString(), globalThis.DuomuI18n?.getLang?.()];
  const dataOf = (id) => tabs.get(id)?.inputs?.() || [];
  const same = (a, b) => a?.length === b.length && b.every((value, i) => value === a[i]);
  const isFresh = (id) => same(drawnFrom.get(id)?.seen, seenNow()) && same(drawnFrom.get(id)?.data, dataOf(id));
  function noteDrawn(id) { drawnFrom.set(id, { seen: seenNow(), data: dataOf(id) }); }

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
    if (parked && nodes.has(id)) noteDrawn(id);
    refreshAfter.set(id, performance.now() + Math.max(PARKED_REFRESH_MS, (costs.get(id) || 0) * COST_RATIO));
    if (id !== active) layOut(id);
  }
  // Skipped contents are not laid out by themselves; reading a box inside
  // them does it now, in idle time, instead of in the frame of a tap.
  function layOut(id) {
    nodes.get(id)?.querySelector(":scope > .d-head ~ *, :scope > *")?.getBoundingClientRect();
  }

  // leaving: still on screen up to the next frame; the rest of hiding it waits.
  function park(id, node, leaving = false) {
    if (!canPark || !node) return;
    node.dataset.parked = leaving ? "" : "rest";
    nodes.set(id, node);
    if (leaving) afterPaint(() => { if (nodes.get(id) === node) node.dataset.parked = "rest"; });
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
    // On screen it follows its data by itself, but not the day or the language.
    drawnFrom.set(tab, { seen: drawnFrom.get(tab)?.seen, data: dataOf(tab) });
    park(tab, viewNode(view), true);
    return true;
  }
  // Called once the new view is visible. True: the parked DOM is on screen and
  // the full open path can be skipped.
  function enter(view, id) {
    const tab = tabOf(view, id), methods = tabs.get(tab), node = nodes.get(tab);
    const kept = !!node && node === viewNode(view);
    // Several pages share one view element; whichever opens takes it over.
    const taken = [viewNode(view), shared.hostedPage && viewNode("wb")];
    for (const [other, host] of nodes) if (taken.includes(host)) unpark(other);
    active = tab;
    painted = false;
    afterPaint(() => {});
    // Changes not drawn yet go in before the first frame, never after it.
    const changed = [stale.delete(tab), kept && !isFresh(tab)].includes(true);
    noteDrawn(tab);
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
    // Between two pieces of work: a touch holds the next one back.
    const idle = async () => {
      for (let wait = 0; wait >= 0;) {
        if (wait) await new Promise((resolve) => setTimeout(resolve, wait));
        await new Promise((resolve) => {
          if (typeof requestIdleCallback === "function") requestIdleCallback(resolve, { timeout: IDLE_TIMEOUT_MS });
          else setTimeout(resolve, 50);
        });
        const left = lastInput + QUIET_MS - performance.now();
        wait = left > 0 ? left : -1;
      }
    };
    for (const id of WARM_ORDER) {
      await idle();
      if (version !== epoch || !shared.isMobile5Tab()) break;
      const methods = tabs.get(id);
      if (!(methods?.warm || methods?.read) || id === active || nodes.has(id)) continue;
      try {
        // Read only: each page kept behind slows the first switch to the chat.
        if (methods.read) { await methods.read(); continue; }
        const node = viewNode(rootView(id));
        if (!node?.hidden) continue;
        park(id, node);
        const drawn = await methods.warm();
        if (version !== epoch || !nodes.has(id)) continue;
        if (drawn === false) { unpark(id); continue; }
        noteDrawn(id);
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
    drawnFrom.clear();
    for (const id of [...nodes.keys()]) unpark(id);
    for (const methods of tabs.values()) methods.reset?.();
  }

  for (const type of ["pointerdown", "touchmove", "wheel", "keydown", "scroll"]) {
    addEventListener(type, (e) => {
      // Placing a parked list scrolls it; nobody touched that.
      if (type !== "scroll" || !e.target.closest?.("[data-parked]")) lastInput = performance.now();
    }, { capture: true, passive: true });
  }
  document.addEventListener("visibilitychange", () => {
    if (document.hidden) cancelIdle();
    else { tabShell.recheck(); schedule(); }
  });

  // Switch as the finger lifts instead of on the click that follows: it comes
  // later, and not at all when the tap also stopped a list that was gliding.
  // Only a short, still, one-finger tap on a parked tab counts; anything else,
  // and every mouse, keyboard or screen reader press, is left to the click.
  // What blocks a tap is read as it starts: a menu it closes is gone by the lift.
  // Returns whether a click belongs to a tap that has already switched.
  const TAP_MAX_MS = 500, TAP_SLOP_PX = 10, TAP_CLICK_MS = 700;
  function tapOnLift(bar, open, blocked) {
    let touch = null, tapped = null;
    const moved = (at) => Math.hypot(at.clientX - touch.x, at.clientY - touch.y) > TAP_SLOP_PX;
    // On the whole page: a second finger may come down outside the bar.
    if (bar) addEventListener("touchstart", (e) => {
      const link = bar.contains(e.target) && e.target.closest("[data-mob-tab]"), at = e.touches[0];
      tapped = null;
      touch = link && e.touches.length === 1 && !blocked() ? { link, x: at.clientX, y: at.clientY, time: e.timeStamp } : null;
    }, { capture: true, passive: true });
    // Sliding away and back is not a tap either.
    bar?.addEventListener("touchmove", (e) => { if (touch && moved(e.changedTouches[0])) touch = null; }, { passive: true });
    bar?.addEventListener("touchcancel", () => { touch = null; }, { passive: true });
    bar?.addEventListener("touchend", (e) => {
      const start = touch && !moved(e.changedTouches[0]) ? touch : null;
      touch = null;
      if (!start || e.touches.length || e.timeStamp - start.time > TAP_MAX_MS) return;
      if (!nodes.has(start.link.dataset.mobTab)) return;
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
    // Some data changed: the parked tabs drawn from it catch up in idle time.
    recheck() { for (const id of nodes.keys()) if (drawnFrom.has(id) && !stale.has(id) && !isFresh(id)) this.markStale(id); },
    isActive: (id) => active === id,
    isParked: (id) => nodes.has(id),
    // Forget a parked tab whose DOM another page is about to reuse.
    drop(id) { unpark(id); stale.delete(id); },
    leave, enter, warm, reset, afterPaint, tapOnLift,
  };
});
