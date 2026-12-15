duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get renderSessionCwd() { return renderSessionCwd; },
    get hideSessionCwdTips() { return hideSessionCwdTips; },
  };

  const hover = matchMedia("(hover: hover)");
  const entries = new Map();
  for (const label of (0, shared.$$)(".session-cwd")) {
    const tip = (0, shared.$)(`#${label.id}-tip`);
    entries.set(label.id, { label, tip });
    const show = () => { tip.hidden = !hover.matches || !tip.textContent; };
    label.addEventListener("pointerenter", (event) => {
      if (event.pointerType === "mouse" || event.pointerType === "pen") show();
    });
    label.addEventListener("pointerleave", () => {
      if (!label.matches(":focus-visible")) tip.hidden = true;
    });
    label.addEventListener("focus", () => {
      if (label.matches(":focus-visible")) show();
    });
    label.addEventListener("blur", () => {
      if (!label.matches(":hover")) tip.hidden = true;
    });
  }

  hover.addEventListener("change", () => {
    hideSessionCwdTips();
    for (const { label, tip } of entries.values()) {
      updateCwdTabStop(label, tip.textContent);
    }
  });
  window.addEventListener("blur", hideSessionCwdTips);
  document.addEventListener("keydown", (event) => {
    if (event.key === "Escape") hideSessionCwdTips();
  });
  document.addEventListener("scroll", () => {
    if (performance.now() >= shared.programmaticScrollUntil) hideSessionCwdTips();
  }, { capture: true, passive: true });

  function hideSessionCwdTips() {
    for (const { tip } of entries.values()) tip.hidden = true;
  }

  function updateCwdTabStop(label, cwd) {
    if (hover.matches && cwd) label.setAttribute("tabindex", "0");
    else label.removeAttribute("tabindex");
  }

  function renderSessionCwd(id, text, cwd = "") {
    const { label, tip } = entries.get(id);
    if (label.textContent !== text) label.textContent = text;
    if (tip.textContent === cwd) return;
    tip.textContent = cwd;
    updateCwdTabStop(label, cwd);
    if (cwd) label.setAttribute("aria-describedby", tip.id);
    else {
      label.removeAttribute("aria-describedby");
      tip.hidden = true;
    }
  }
});
