// What the on-screen keyboard changes: the one-line composer of a phone held sideways (app-mobile-landscape.css),
// and the two columns of an unfolded phone (app-compact-layout.css).
duomuApp.register(function* () {
  "use strict";
  yield {};
  const STAYS_OPEN = ".composer, .pick-pop, .pick-back, .menu, #attach-pop, dialog";
  const SPLIT_OPEN = STAYS_OPEN + ", .conv-dock";
  const KEYBOARD_PX = 120;
  const root = document.documentElement, view = window.visualViewport;

  // The composer opens when it is tapped and closes again when it is left empty
  // (after tapping outside, after sending, or once focus leaves the composer).
  function collapseEmpty(box) {
    if (!box?.classList?.contains("is-writing")) return;
    if (box.querySelector?.("textarea")?.value) return;
    const active = document.activeElement;
    if (active && box.contains(active) && active.matches?.("textarea, input, [contenteditable]")) return;
    if (active?.closest?.(".pick-pop, .pick-back, .menu, #attach-pop, dialog")) return;
    box.classList.remove("is-writing");
  }
  document.addEventListener?.("focusin", (e) => {
    if (e.target?.matches?.(".composer textarea")) e.target.closest?.(".composer")?.classList.add("is-writing");
  });
  // On click, not on press: closing earlier would move what is being pressed.
  document.addEventListener?.("click", (e) => {
    if (!e.target?.closest?.(STAYS_OPEN)) {
      for (const box of document.querySelectorAll?.(".composer.is-writing") || []) {
        if (!box.querySelector("textarea")?.value) box.classList.remove("is-writing");
      }
    }
    setTimeout(syncSplitTyping, 0);
  });
  document.addEventListener?.("submit", (e) => {
    const box = e.target?.closest?.(".composer");
    if (box) setTimeout(() => collapseEmpty(box), 0);
  });

  // The keyboard of an unfolded phone or touch tablet would shrink the page
  // below 500px, which reads as a phone on its side. Let it shrink the visible part only.
  const splitTouch = typeof matchMedia === "function"
    ? matchMedia("(min-width: 600px) and (min-height: 501px) and (pointer: coarse)")
    : { matches: false };
  const meta = document.querySelector?.("meta[name=viewport]");
  function syncKeyboardMode() {
    if (!meta || typeof meta.content !== "string" || document.activeElement?.matches?.("input, textarea, [contenteditable]")) return;
    const mode = splitTouch?.matches ? "resizes-visual" : "resizes-content";
    const next = meta.content.replace(/interactive-widget=[\w-]+/, "interactive-widget=" + mode);
    if (next !== meta.content) meta.content = next;
  }
  function syncSplitTyping() {
    const up = !!view && view.scale < 1.05 && innerHeight - view.height > KEYBOARD_PX;
    const active = document.activeElement;
    // Looking for an open picker searches the whole page: only when it matters.
    root?.classList?.toggle("split-typing", up && !!splitTouch?.matches && (!!active?.closest?.(SPLIT_OPEN) ||
      !!document.querySelector?.(".pick-pop:not([hidden]), .pick-back:not([hidden])")));
  }
  syncKeyboardMode();
  splitTouch?.addEventListener?.("change", () => { syncKeyboardMode(); syncSplitTyping(); });
  view?.addEventListener?.("resize", syncSplitTyping);
  document.addEventListener?.("focusin", syncSplitTyping);
  document.addEventListener?.("focusout", () => setTimeout(() => {
    syncKeyboardMode();
    syncSplitTyping();
    if (!document.activeElement?.closest?.(STAYS_OPEN)) {
      for (const box of document.querySelectorAll?.(".composer.is-writing") || []) collapseEmpty(box);
    }
  }, 0));
});
