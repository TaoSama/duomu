// Ensure tapping a composer send button on mobile sends immediately on the
// first tap and dismisses the soft keyboard, without duplicate sends or ghost
// clicks when blurring the textarea resizes or shifts the viewport mid-tap.
duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get mobileSendTapActive() { return mobileSendTapActive; },
  };

  const SEND_BUTTON_SELECTOR = [
    "form.composer button.send",
    "form.wb-assistant-form #wb-assistant-send",
    ".conv-cbox [data-conv-send-reply]",
    ".conv-cbox [data-conv-draft-send]",
    ".conv-cbox [data-conv-send-collie]",
    '.conv-cbox [data-gh="send"]',
    '.conv-dock [data-doc-action="review"]',
    '.conv-dock [data-doc-action="handoff"]',
  ].join(", ");

  const TAP_SLOP_PX = 14;
  const GHOST_CLICK_RADIUS_PX = 28;
  const CLICK_SUPPRESS_MS = 700;
  const TOUCHEND_SUPPRESS_MS = 300;
  const RECENT_BLUR_MS = 400;

  const now = () => (typeof performance !== "undefined" ? performance.now() : Date.now());
  const composingInputs = new WeakSet();
  let lastInputBlur = { el: null, at: 0 };
  let activeTap = null;
  let suppressedClick = null;
  let suppressNextTouchend = null;
  let dispatchingSyntheticClick = false;

  const mobileSendTapActive = () => !!activeTap;

  function elementTarget(node) {
    if (!node) return null;
    return node.nodeType === 1 ? node : node.parentElement || null;
  }

  function sendButtonOf(node) {
    const el = elementTarget(node);
    return el?.closest?.(SEND_BUTTON_SELECTOR) || null;
  }

  function containerOf(btn) {
    return btn.form || btn.closest?.(".conv-cbox, .conv-dock") || null;
  }

  function inputFor(btn, container) {
    if (!container) return null;
    if (container.tagName === "FORM") {
      return container.querySelector(".composer-editor textarea") || container.querySelector("textarea");
    }
    return container.querySelector("[data-conv-input], [data-conv-draft-text], [data-gh-input], [data-doc-input], textarea");
  }

  function isTextControl(el) {
    return !!el && (el.tagName === "TEXTAREA" || el.tagName === "INPUT");
  }

  function visualPoint(e) {
    const vv = window.visualViewport;
    return {
      x: (e.clientX || 0) - (vv?.offsetLeft || 0),
      y: (e.clientY || 0) - (vv?.offsetTop || 0),
    };
  }

  function nearPoint(e, point) {
    if (!point) return false;
    if (e.detail === 0 && !e.clientX && !e.clientY) return false;
    const pt = visualPoint(e);
    return Math.hypot(pt.x - point.x, pt.y - point.y) <= GHOST_CLICK_RADIUS_PX;
  }

  function isInputActiveOrRecent(input, container) {
    const active = document.activeElement;
    if (active && (active === input || (container?.contains?.(active) && isTextControl(active)))) return true;
    if (document.documentElement?.classList?.contains("kb-open")) return true;
    return !!input && lastInputBlur.el === input && now() - lastInputBlur.at < RECENT_BLUR_MS;
  }

  function hasSendableContent(btn, input, container) {
    if (input?.value?.trim()) return true;
    if (btn.form?.id === "composer") return true;
    if (btn.hasAttribute?.("data-wb-inbox-watch")) return true;
    return !!container?.querySelector?.(".files .file, .pastes .paste-card, .qd .qd-it");
  }

  function blurComposer(input, container, focusEl) {
    const active = document.activeElement;
    if (active === input || (active && container?.contains?.(active) && isTextControl(active))) {
      active.blur?.();
    } else if (focusEl && focusEl === active && isTextControl(focusEl)) {
      focusEl.blur?.();
    }
  }

  function invokeSend(btn) {
    if (!btn?.isConnected || btn.disabled) return;
    if (btn.form && btn.type === "submit") {
      if (typeof btn.form.requestSubmit === "function") btn.form.requestSubmit(btn);
      else btn.form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
      return;
    }
    dispatchingSyntheticClick = true;
    try {
      btn.click();
    } finally {
      dispatchingSyntheticClick = false;
    }
  }

  document.addEventListener("compositionstart", (e) => {
    if (isTextControl(e.target)) composingInputs.add(e.target);
  }, true);
  document.addEventListener("compositionend", (e) => {
    composingInputs.delete(e.target);
  }, true);
  document.addEventListener("blur", (e) => {
    if (isTextControl(e.target)) {
      composingInputs.delete(e.target);
      lastInputBlur = { el: e.target, at: now() };
    }
  }, true);

  document.addEventListener("pointerdown", (e) => {
    if (e.isPrimary === false) return;
    suppressedClick = null;
    suppressNextTouchend = null;
    if (e.pointerType !== "touch" && e.pointerType !== "pen") {
      activeTap = null;
      return;
    }
    const btn = sendButtonOf(e.target);
    if (!btn || btn.disabled) {
      activeTap = null;
      return;
    }
    const container = containerOf(btn);
    const input = inputFor(btn, container);
    if (!input || !isInputActiveOrRecent(input, container)) {
      activeTap = null;
      return;
    }
    activeTap = {
      pointerId: e.pointerId,
      btn,
      input,
      container,
      focusEl: document.activeElement,
      start: visualPoint(e),
      moved: false,
    };
  }, true);

  document.addEventListener("pointermove", (e) => {
    if (!activeTap || e.pointerId !== activeTap.pointerId || activeTap.moved) return;
    const pt = visualPoint(e);
    if (Math.hypot(pt.x - activeTap.start.x, pt.y - activeTap.start.y) > TAP_SLOP_PX) {
      activeTap.moved = true;
    }
  }, { capture: true, passive: true });

  document.addEventListener("pointercancel", (e) => {
    if (activeTap && e.pointerId === activeTap.pointerId) activeTap = null;
  }, true);

  document.addEventListener("pointerup", (e) => {
    if (!activeTap || e.pointerId !== activeTap.pointerId) return;
    const tap = activeTap;
    activeTap = null;
    const pt = visualPoint(e);
    if (tap.moved || Math.hypot(pt.x - tap.start.x, pt.y - tap.start.y) > TAP_SLOP_PX) return;
    if (!tap.btn.isConnected || tap.btn.disabled) return;

    if (e.pointerType === "touch") suppressNextTouchend = { until: now() + TOUCHEND_SUPPRESS_MS };
    suppressedClick = { btn: tap.btn, point: pt, until: now() + CLICK_SUPPRESS_MS };

    const wasComposing = composingInputs.has(tap.input);
    if (wasComposing) {
      const valueBefore = tap.input.value;
      let done = false;
      const finish = () => {
        if (done) return;
        done = true;
        tap.input.removeEventListener("compositionend", finish);
        if (!tap.btn.isConnected) return;
        if (tap.input.value !== valueBefore) {
          tap.input.dispatchEvent(new Event("input", { bubbles: true }));
        }
        if (tap.btn.disabled) return;
        invokeSend(tap.btn);
      };
      tap.input.addEventListener("compositionend", finish, { once: true });
      blurComposer(tap.input, tap.container, tap.focusEl);
      setTimeout(finish, 0);
      return;
    }

    const blurAfter = hasSendableContent(tap.btn, tap.input, tap.container);
    invokeSend(tap.btn);
    if (blurAfter) blurComposer(tap.input, tap.container, tap.focusEl);
  }, true);

  document.addEventListener("touchend", (e) => {
    if (!suppressNextTouchend) return;
    const active = now() < suppressNextTouchend.until;
    suppressNextTouchend = null;
    if (active && e.cancelable) e.preventDefault();
  }, { capture: true, passive: false });

  document.addEventListener("mousedown", (e) => {
    if (activeTap && sendButtonOf(e.target) === activeTap.btn) {
      e.preventDefault();
      return;
    }
    if (suppressedClick) {
      if (now() >= suppressedClick.until) { suppressedClick = null; return; }
      if (sendButtonOf(e.target) === suppressedClick.btn || nearPoint(e, suppressedClick.point)) {
        e.preventDefault();
      }
    }
  }, true);

  document.addEventListener("click", (e) => {
    if (dispatchingSyntheticClick || !suppressedClick) return;
    if (now() >= suppressedClick.until) {
      suppressedClick = null;
      return;
    }
    if (sendButtonOf(e.target) === suppressedClick.btn || nearPoint(e, suppressedClick.point)) {
      e.preventDefault();
      e.stopImmediatePropagation();
      suppressedClick = null;
    }
  }, true);
});
