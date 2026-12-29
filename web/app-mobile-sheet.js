duomuApp.register(function* (shared) {
  "use strict";
  yield;

  const SLOP = 8;
  const MAX_PULL = 120;
  const FLICK_DISTANCE = 36;
  const FLICK_SPEED = 0.55;
  const FLICK_WINDOW = 80;
  const EASE = "cubic-bezier(.22, 1, .36, 1)";
  // Use the same close paths as the controls, including the owning history step.
  const sheets = [
    [".pick-pop.sheet:not([hidden])", null, () => (0, shared.closePick)(true)],
    ["dialog:is(.sheet, .worker-diff, .wb-assistant)[open]", ".sheet-head, .worker-diff-title, .wb-assistant-head",
      (el) => {
        if (el.requestClose) el.requestClose("cancel");
        else if (el.dispatchEvent(new Event("cancel", { cancelable: true }))) el.close("cancel");
      }],
    [".hs-panel:not([hidden])", ".hs-ph", () => (0, shared.closeHeaderStatus)({ restoreFocus: true })],
    [".has-file #file-view", ".fv-head", () => (0, shared.dismissFile)()],
    [".has-run #run-view", ".fv-head", () => (0, shared.dismissRun)()],
    ["#detail:not([hidden]):has(#d-worker:not([hidden]))", ".d-title", () => (0, shared.goBack)(true), "#chat, #log"],
    // On #/tasks the panel is the page itself: there is nothing below it to return to.
    [".task-wrap #task-panel:not([hidden])", ".tp-header", () => (0, shared.dismissTaskPanel)()],
  ];
  let gesture, settling;

  function begin(e) {
    if (e.touches.length !== 1) { release(e, true); return; }
    if (!(0, shared.narrow)() || settling || window.visualViewport?.scale > 1 || window.getSelection()?.type === "Range") return;
    const target = e.target;
    if (target.closest("input, textarea, select, [contenteditable], .fv-img-stage, .fv-grip, .xterm")) return;
    const dialog = target.closest("dialog[open]");
    for (const [selector, head, close, content] of sheets) {
      const el = target.closest(selector);
      if (!el) continue;
      if (dialog && !dialog.contains(el)) return;
      if (target === el && el.tagName === "DIALOG") {
        const { left, right, top, bottom } = el.getBoundingClientRect();
        const { clientX, clientY } = e.touches[0];
        if (clientX < left || clientX > right || clientY < top || clientY > bottom) return;
      }
      const fromHeader = head && target.closest(head);
      if (content && !fromHeader && !target.closest(content)) return;
      const scrolls = [];
      if (!fromHeader) {
        for (let node = target; el.contains(node); node = node.parentElement) {
          if (node.scrollHeight > node.clientHeight && /^(auto|scroll|overlay)$/.test(getComputedStyle(node).overflowY)) {
            if (node.scrollTop > 0) return;
            scrolls.push(node);
          }
          if (node === el) break;
        }
      }
      const [{ clientX: x, clientY: y }] = e.touches;
      gesture = { el, selector, close, scrolls, x, y, dy: 0, offset: 0, lastAt: e.timeStamp, speed: 0, dragging: false };
      return;
    }
  }

  function move(e) {
    const drag = gesture;
    if (!drag) return;
    if (e.touches.length !== 1 || !e.cancelable || !(0, shared.narrow)() || !drag.el.matches(drag.selector)) {
      release(e, true);
      return;
    }
    const [{ clientX, clientY }] = e.touches;
    const dx = Math.abs(clientX - drag.x), dy = clientY - drag.y;
    if (!drag.dragging) {
      if (Math.max(dx, Math.abs(dy)) < SLOP) return;
      if (dy <= dx || drag.scrolls.some((node) => node.scrollTop > 0)) { gesture = null; return; }
      drag.dragging = true;
      drag.height = drag.el.offsetHeight;
      drag.el.classList.add("sheet-pulling");
      const backdrop = drag.el.previousElementSibling;
      if (backdrop?.matches(".hs-scrim, .pick-back")) {
        drag.backdrop = backdrop;
        backdrop.classList.add("sheet-pulling");
      }
    }
    e.preventDefault();
    if (dy !== drag.dy) {
      const dt = Math.max(1, e.timeStamp - drag.lastAt);
      drag.speed = (dy - drag.dy) / dt;
      drag.lastAt = e.timeStamp;
    }
    drag.dy = dy;
    const distance = Math.max(0, dy);
    drag.offset = Math.min(distance, MAX_PULL) * .85 + Math.max(0, distance - MAX_PULL) * .4;
    drag.el.style.translate = `0 ${drag.offset}px`;
    if (drag.backdrop) drag.backdrop.style.opacity = Math.max(0, 1 - drag.offset / Math.max(200, drag.height));
  }

  function release(e, cancelled = false) {
    const drag = gesture;
    gesture = null;
    if (!drag?.dragging) return;
    if (!cancelled && e.cancelable) e.preventDefault();
    const { el, selector, close, offset, height, dy, lastAt, speed, backdrop } = drag;
    const dismiss = !cancelled && (dy >= Math.min(MAX_PULL, height * .28) ||
      (dy >= FLICK_DISTANCE && speed >= FLICK_SPEED && e.timeStamp - lastAt <= FLICK_WINDOW));
    const idx = shared.navCur, hash = location.hash;
    const current = () => el.isConnected && el.matches(selector) && !el.closest("[hidden]") &&
      shared.navCur === idx && location.hash === hash && (0, shared.narrow)();
    const duration = matchMedia("(prefers-reduced-motion: reduce)").matches ? 0 : dismiss ? 160 : 220;
    const timing = { duration, easing: EASE, fill: "forwards" };
    const exit = Math.max(height, innerHeight - el.getBoundingClientRect().top + offset);
    el.style.translate = "";
    const motion = el.animate([{ translate: `0 ${offset}px` }, { translate: `0 ${dismiss ? exit : 0}px` }],
      timing);
    const shade = backdrop?.animate([{ opacity: backdrop.style.opacity }, { opacity: dismiss ? 0 : 1 }], timing);
    if (backdrop) backdrop.style.opacity = "";
    settling = motion;
    const clean = () => {
      motion.cancel();
      shade?.cancel();
      backdrop?.classList.remove("sheet-pulling");
      // Resolve the panel's closed style before restoring its normal transition.
      getComputedStyle(el).transform;
      el.classList.remove("sheet-pulling");
      settling = null;
    };
    motion.onfinish = () => {
      if (!dismiss || !current()) { clean(); return; }
      close(el);
      // A history traversal closes the panel when popstate reaches the router.
      const started = performance.now();
      const afterClose = () => {
        if (current() && performance.now() - started < 250) requestAnimationFrame(afterClose);
        else clean();
      };
      requestAnimationFrame(afterClose);
    };
  }

  document.addEventListener("touchstart", begin, { capture: true, passive: true });
  document.addEventListener("touchmove", move, { capture: true, passive: false });
  document.addEventListener("touchend", (e) => release(e), { capture: true, passive: false });
  document.addEventListener("touchcancel", (e) => release(e, true), { capture: true, passive: true });
});
