// Lightweight iOS edge-swipe guardrail preventing accidental browser Back/Forward
// history navigation from left composer margins and right viewport edges.
duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get guardForward() { return guardForward; },
    get restoreEdgeSwipe() { return restoreEdgeSwipe; },
  };

  const app = (0, shared.$)("#app");
  const nativeEdge = 20, dragThreshold = 12, guardWindowMs = 700;
  let swipeGuard = null, tracking = null;

  function finishEdgeTouch() {
    if (swipeGuard) swipeGuard.until = performance.now() + guardWindowMs;
  }
  function guardForward() {
    if (swipeGuard?.restoring) return;
    swipeGuard = { index: shared.navCur, forward: true };
    finishEdgeTouch();
  }
  function guardingSwipe() {
    return swipeGuard?.index === shared.navCur && (swipeGuard.restoring || performance.now() < swipeGuard.until);
  }
  function restoreEdgeSwipe(target) {
    if (!guardingSwipe()) return false;
    if (target === shared.navCur && !swipeGuard.restoring) return false;
    if (swipeGuard.forward ? target <= shared.navCur : target >= shared.navCur) {
      swipeGuard = null;
      return false;
    }
    if (!swipeGuard.restoring) {
      // popstate and hashchange can describe the same traversal.
      swipeGuard.restoring = true;
      history.go(swipeGuard.index - target);
    }
    return true;
  }

  function horizontalScroller(target) {
    for (let el = target; el && el !== app; el = el.parentElement) {
      if (el.scrollWidth > el.clientWidth + 1 && /auto|scroll/.test(getComputedStyle(el).overflowX)) return el;
    }
    return null;
  }
  function verticalScroller(target) {
    for (let el = target; el && el !== app; el = el.parentElement) {
      if (el.scrollHeight > el.clientHeight && /auto|scroll/.test(getComputedStyle(el).overflowY)) return el;
    }
    return null;
  }

  // WebKit may cancel an editing gesture near the left edge and navigate Back.
  // Guard that traversal while leaving taps, selection, and scrolling untouched.
  function protectComposer(e, start) {
    const target = e.target;
    if (!target?.closest?.(".composer") || !app || app.hidden || !app.contains(target) ||
        shared.overlayHistory?.().length || document.querySelector("dialog[open], .task-panel:not([hidden])")) return false;
    const edge = start.clientX <= nativeEdge;
    const control = target.closest("input, textarea, button, a, [contenteditable]");
    if (edge && !control && e.cancelable) e.preventDefault();
    tracking?.abort();
    tracking = new AbortController();
    const { signal } = tracking;
    let right = false;
    const armBackGuard = () => {
      if (!swipeGuard) swipeGuard = { index: shared.navCur, forward: false };
      finishEdgeTouch();
    };
    target.addEventListener("touchmove", (event) => {
      if (event.touches.length !== 1) return;
      const dx = event.touches[0].clientX - start.clientX;
      const dy = Math.abs(event.touches[0].clientY - start.clientY);
      if (Math.max(Math.abs(dx), dy) < dragThreshold) return;
      if (!right && dx <= dy) { tracking.abort(); return; }
      right = true;
      armBackGuard();
      if (!control && event.cancelable) event.preventDefault();
    }, { passive: false, signal });
    const finish = (event) => {
      if (right || (edge && event.type === "touchcancel")) armBackGuard();
      tracking.abort();
    };
    target.addEventListener("touchend", finish, { passive: true, signal });
    target.addEventListener("touchcancel", finish, { passive: true, signal });
    return true;
  }

  document.addEventListener("keydown", () => { swipeGuard = null; });
  document.addEventListener("touchstart", () => {
    tracking?.abort();
    if (swipeGuard?.restoring) return;
    swipeGuard = null;
  }, { capture: true, passive: true });

  if (app) {
    // Run in bubble phase so local controls, sheets, and horizontal strips keep
    // priority; only claim unconsumed edge touches.
    app.addEventListener("touchstart", (e) => {
      if (e.defaultPrevented || e.touches.length !== 1 || swipeGuard?.restoring || !(0, shared.narrow)()) return;
      const start = e.touches[0], target = e.target;
      if (protectComposer(e, start)) return;
      if (start.clientX < innerWidth - nativeEdge || app.hidden || app.classList.contains("has-file") ||
          target?.closest?.("#v-file, dialog, .term-wrap, .screen, #term-wrap, iframe") ||
          !(window.navigation?.canGoForward ?? shared.navTrail?.has(shared.navCur + 1))) return;
      // Preserve native taps, selection, and horizontal scrolling on controls.
      const native = target.closest("input, textarea, select, button, a, label, summary, [role=button], " +
        "[role=slider], [role=switch], [contenteditable], .composer, pre, code, table, .md-table-wrap, .md-code, .seg, .ptx-chips, .inbox-filters, .menu, canvas, video");
      const claimed = e.cancelable && !native && window.getSelection?.()?.isCollapsed !== false && !horizontalScroller(target);
      if (claimed) e.preventDefault();
      const scroller = claimed && verticalScroller(target);
      tracking?.abort();
      tracking = new AbortController();
      const { signal } = tracking;
      let axis = "", lastY = start.clientY;
      guardForward();
      const guard = swipeGuard;
      target.addEventListener("touchmove", (event) => {
        if (event.touches.length !== 1) return;
        const t = event.touches[0], dx = start.clientX - t.clientX, dy = Math.abs(t.clientY - start.clientY);
        if (!axis && Math.max(Math.abs(dx), dy) >= 8) axis = dx > dy ? "forward" : "scroll";
        if (axis === "scroll" && scroller) {
          scroller.scrollTop += lastY - t.clientY;
          lastY = t.clientY;
        }
        if (axis === "forward" && swipeGuard === guard) finishEdgeTouch();
      }, { passive: true, signal });
      const finish = (event) => {
        tracking.abort();
        if (swipeGuard !== guard || guard.restoring) return;
        const end = event.changedTouches?.[0];
        if (axis === "forward" || (!axis && (event.type === "touchcancel" || (end && start.clientX - end.clientX >= 8)))) {
          finishEdgeTouch();
        } else {
          swipeGuard = null;
        }
      };
      target.addEventListener("touchend", finish, { passive: true, signal });
      target.addEventListener("touchcancel", finish, { passive: true, signal });
    }, { passive: false });
  }
});
