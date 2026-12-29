// A press on a conversation holds its redraws until the press is over.
//
// A press is only a click if the button is still there when the finger lifts.
// What arrives meanwhile is drawn right after the click, or as soon as the
// press turns into a scroll or a drag, and in any case after HOLD_MAX_MS.
duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get pressedOn() { return pressedOn; },
  };

  const THREADS = "#super-thread, #run-thread, #x-thread, #thread";
  const HOLD_MAX_MS = 1000;
  const CLICK_WAIT_MS = 100; // a touch sends its click a little after the lift
  const SLOP_PX = 10;
  let press = null, timer = 0;

  const pressedOn = (thread) => !!press && press.thread === thread;

  function begin(event, id) {
    const thread = event.target.closest?.(THREADS);
    if (!thread) { release(); return; }
    const before = press?.thread;
    press = { thread, id, x: event.clientX, y: event.clientY };
    clearTimeout(timer);
    timer = setTimeout(release, HOLD_MAX_MS);
    if (before && before !== thread) shared.flushHeldDraw(before);
  }
  function release() {
    if (!press) return;
    const { thread } = press;
    press = null;
    clearTimeout(timer);
    shared.flushHeldDraw(thread);
  }
  function lifted(wait) {
    clearTimeout(timer);
    timer = setTimeout(release, wait);
  }

  const on = (type, fn) => addEventListener(type, fn, { capture: true, passive: true });
  on("pointerdown", (e) => {
    if (!e.isPrimary) release(); // a second finger: a pinch or a scroll, no tap
    else if (e.button === 0) begin(e, e.pointerId);
  });
  on("pointermove", (e) => {
    if (press?.id === e.pointerId && Math.hypot(e.clientX - press.x, e.clientY - press.y) > SLOP_PX) release();
  });
  on("pointerup", (e) => { if (press?.id === e.pointerId) lifted(e.pointerType === "mouse" ? 0 : CLICK_WAIT_MS); });
  on("pointercancel", (e) => { if (press?.id === e.pointerId) release(); });
  // Space presses a button like a finger does: the click comes with the lift.
  on("keydown", (e) => { if (e.key === " " && !e.repeat && e.target.closest?.("button, summary")) begin(e, "key"); });
  on("keyup", () => { if (press?.id === "key") lifted(0); });
  // What the click itself draws is shown at once, what was held right after.
  on("click", () => {
    if (!press) return;
    const { thread } = press;
    press = null;
    clearTimeout(timer);
    setTimeout(() => shared.flushHeldDraw(thread));
  });
  for (const type of ["wheel", "blur", "hashchange", "popstate"]) on(type, (e) => { if (type !== "blur" || e.target === window) release(); });
  document.addEventListener("visibilitychange", () => { if (document.hidden) release(); });
});
