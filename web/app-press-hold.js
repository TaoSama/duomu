// A press on a conversation holds its redraws until the press is over. So does
// a press on a prompt button, or dragging one, for the bars those buttons are in.
//
// A press is only a click if the button is still there when the finger lifts.
// What arrives meanwhile is drawn right after the click, or as soon as the
// press turns into a scroll or a drag, and in any case after HOLD_MAX_MS.
// A touch click goes to whatever is under the finger by then, so one that finds
// another button than the finger came down on is dropped.
duomuApp.register(function* (shared) {
  "use strict";
  // Set before the yield: other modules may ask as soon as they start.
  let press = null, timer = 0;
  yield {
    get pressedOn() { return pressedOn; },
    get pressedPromptButton() { return pressedPromptButton; },
  };

  const THREADS = "#super-thread, #run-thread, #x-thread, #thread";
  const PROMPT_BUTTONS = "[data-prompt-button], [data-pb-overflow-finder], .conv-quick-row button";
  const HOLD_MAX_MS = 1000;
  const CLICK_WAIT_MS = 100; // a touch sends its click a little after the lift
  const SLOP_PX = 10;

  const pressedOn = (thread) => !!press && press.thread === thread;

  function pressedPromptButton() { return !!press?.promptButton; }

  const CONTROLS = "button, a, summary, input, textarea, select, [role=button]";
  const LOOKS = new Set(["tip", "promptTip", "promptTone", "promptDock"]);
  let touched = null; // the button the last finger came down on
  // What a button does and to what, which a redraw keeps while its element changes.
  function identity(control) {
    const { promptButton, ...data } = control.dataset;
    const does = promptButton ? ["promptButton", promptButton]
      : Object.entries(data).filter(([name]) => !LOOKS.has(name)).flat();
    return JSON.stringify([control.tagName, control.closest(THREADS)?.id, control.closest("[data-id]")?.dataset.id,
      does.length ? does : control.textContent.trim() || control.getAttribute("aria-label")]);
  }
  function aim(event) {
    touched = null;
    if (event.pointerType === "mouse" || !event.target.closest?.(`:is(${THREADS}), ${PROMPT_BUTTONS}`)) return;
    const control = event.target.closest(CONTROLS);
    if (control) touched = { control, identity: identity(control) };
  }
  function missed(event) {
    const aimed = event.detail > 0 && touched; // 0: the keyboard or a script
    if (!aimed) return false;
    touched = null;
    const control = event.target.closest?.(CONTROLS);
    return control !== aimed.control && (!control || identity(control) !== aimed.identity);
  }

  function begin(event, id) {
    const thread = event.target.closest?.(THREADS) || null;
    const promptButton = !!event.target.closest?.(PROMPT_BUTTONS);
    if (!thread && !promptButton) { release(); return; }
    const before = press;
    press = { thread, promptButton, id, x: event.clientX, y: event.clientY };
    clearTimeout(timer);
    // The browser sends no pointer events during a drag, and says when it ends.
    if (id !== "drag") timer = setTimeout(release, HOLD_MAX_MS);
    if (before) flush(before);
  }
  // Draws what a press held, unless the press under way holds it too.
  function flush({ thread, promptButton }) {
    if (thread && !pressedOn(thread)) shared.flushHeldDraw(thread);
    if (promptButton && !pressedPromptButton()) shared.flushHeldPromptButtons?.();
  }
  function release() {
    if (!press) return;
    const over = press;
    press = null;
    clearTimeout(timer);
    flush(over);
  }
  function lifted(wait) {
    clearTimeout(timer);
    timer = setTimeout(release, wait);
  }

  const on = (type, fn) => addEventListener(type, fn, { capture: true, passive: true });
  on("pointerdown", (e) => {
    if (e.isPrimary) aim(e);
    if (!e.isPrimary) release(); // a second finger: a pinch or a scroll, no tap
    else if (e.button === 0) begin(e, e.pointerId);
  });
  on("pointermove", (e) => {
    if (press?.id === "drag") release(); // pointer events again: the drag is over
    else if (press?.id === e.pointerId && Math.hypot(e.clientX - press.x, e.clientY - press.y) > SLOP_PX) release();
  });
  on("pointerup", (e) => { if (press?.id === e.pointerId) lifted(e.pointerType === "mouse" ? 0 : CLICK_WAIT_MS); });
  on("pointercancel", (e) => { if (press?.id === e.pointerId) release(); });
  // Space presses a button like a finger does: the click comes with the lift.
  on("keydown", (e) => { if (e.key === " " && !e.repeat && e.target.closest?.("button, summary")) begin(e, "key"); });
  on("keyup", () => { if (press?.id === "key") lifted(0); });
  on("dragstart", (e) => { if (e.target.closest?.('[data-prompt-button][draggable="true"]')) begin(e, "drag"); });
  for (const type of ["drop", "dragend"]) on(type, () => { if (press?.id === "drag") lifted(0); });
  // What the click itself draws is shown at once, what was held right after.
  addEventListener("click", (e) => {
    if (missed(e)) { e.preventDefault(); e.stopImmediatePropagation(); }
    if (!press) return;
    const over = press;
    press = null;
    clearTimeout(timer);
    setTimeout(() => flush(over));
  }, true);
  for (const type of ["wheel", "blur", "hashchange", "popstate"]) on(type, (e) => { if (type !== "blur" || e.target === window) release(); });
  document.addEventListener("visibilitychange", () => { if (document.hidden) release(); });
});
