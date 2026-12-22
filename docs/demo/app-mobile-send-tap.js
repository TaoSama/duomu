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
  const RECT_TOLERANCE_PX = 0.5;
  const LONG_PRESS_MS = 500;
  const IME_COMMIT_TIMEOUT_MS = 250;
  const GHOST_CLICK_RADIUS_PX = 28;
  const CLICK_SUPPRESS_MS = 700;
  const TOUCHEND_SUPPRESS_MS = 300;
  const RECENT_BLUR_MS = 400;
  const NATIVE_POINTER_CLICK_WINDOW_MS = 80;
  const KEYBOARD_ACTIVATE_WINDOW_MS = 120;

  const now = () => (typeof performance !== "undefined" ? performance.now() : Date.now());
  const scheduleMicrotask = typeof queueMicrotask === "function"
    ? (fn) => queueMicrotask(fn)
    : (fn) => Promise.resolve().then(fn);

  const composingInputs = new WeakSet();
  const activePointers = new Set();
  let lastInputBlur = { el: null, at: 0 };
  let activeTap = null;
  let pendingImeSend = null;
  let suppressedClicks = [];
  let suppressNextTouchend = null;
  let activeMouseDown = false;
  let lastNativePointerUp = null;
  let lastKeyboardActivateAt = 0;
  let dispatchingSyntheticClick = false;

  function activeOperation() {
    if (activeTap) {
      if (!activeTap.btn?.isConnected || !activeTap.container?.isConnected) {
        activeTap = null;
      } else {
        return activeTap;
      }
    }
    if (pendingImeSend) {
      if (!pendingImeSend.btn?.isConnected || !pendingImeSend.container?.isConnected) {
        pendingImeSend.cancel();
      } else {
        return pendingImeSend;
      }
    }
    return null;
  }

  const mobileSendTapActive = (scope) => {
    const op = activeOperation();
    if (!op) return false;
    if (scope === undefined) return true;
    return !!(scope && (scope.contains?.(op.container) || scope.contains?.(op.btn)));
  };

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

  function currentVisualRect(el) {
    if (typeof el?.getBoundingClientRect !== "function") return null;
    const r = el.getBoundingClientRect();
    if (!r || (!r.width && !r.height)) return null;
    const vv = window.visualViewport;
    const ox = vv?.offsetLeft || 0;
    const oy = vv?.offsetTop || 0;
    return {
      left: r.left - ox,
      right: r.right - ox,
      top: r.top - oy,
      bottom: r.bottom - oy,
    };
  }

  function pointInRect(pt, rect) {
    if (!rect) return true;
    return pt.x >= rect.left - RECT_TOLERANCE_PX
      && pt.x <= rect.right + RECT_TOLERANCE_PX
      && pt.y >= rect.top - RECT_TOLERANCE_PX
      && pt.y <= rect.bottom + RECT_TOLERANCE_PX;
  }

  function nearPoint(e, point) {
    if (!point) return false;
    if (e.detail === 0 && !e.clientX && !e.clientY) return false;
    const pt = visualPoint(e);
    return Math.hypot(pt.x - point.x, pt.y - point.y) <= GHOST_CLICK_RADIUS_PX;
  }

  function isNonPointerClick(e) {
    if (typeof e.pointerId === "number" && e.pointerId < 0) return true;
    if (e.pointerType === "") return true;
    if (e.detail === 0 && !e.clientX && !e.clientY) return true;
    if (e.detail === 0 && now() - lastKeyboardActivateAt < KEYBOARD_ACTIVATE_WINDOW_MS && !!sendButtonOf(e.target)) return true;
    return false;
  }

  function pruneSuppressedClicks(t) {
    if (!suppressedClicks.length) return;
    suppressedClicks = suppressedClicks.filter((entry) => t < entry.until);
  }

  function armGestureSuppression(tap, pt, pointerType, { suppressTouchend = true } = {}) {
    const t = now();
    pruneSuppressedClicks(t);
    if (suppressTouchend && pointerType === "touch") {
      suppressNextTouchend = { until: t + TOUCHEND_SUPPRESS_MS };
    }
    suppressedClicks.push({
      pointerId: tap.pointerId,
      btn: tap.btn,
      point: pt,
      createdAt: t,
      until: t + CLICK_SUPPRESS_MS,
    });
  }

  function matchesNativePointerUp(e, entry, t) {
    if (!lastNativePointerUp) return false;
    if (t - lastNativePointerUp.at >= NATIVE_POINTER_CLICK_WINDOW_MS) return false;
    if (lastNativePointerUp.at <= entry.createdAt) return false;
    return lastNativePointerUp.target === e.target
      || (lastNativePointerUp.btn && sendButtonOf(e.target) === lastNativePointerUp.btn)
      || nearPoint(e, lastNativePointerUp.point);
  }

  function findSuppressedIndex(e, t) {
    pruneSuppressedClicks(t);
    if (!suppressedClicks.length) return -1;
    const targetBtn = sendButtonOf(e.target);
    const hasPointerId = typeof e.pointerId === "number" && e.pointerId >= 0;
    for (let i = 0; i < suppressedClicks.length; i++) {
      const entry = suppressedClicks[i];
      if (hasPointerId) {
        if (entry.pointerId === e.pointerId && (targetBtn === entry.btn || nearPoint(e, entry.point))) {
          return i;
        }
        continue;
      }
      if (matchesNativePointerUp(e, entry, t)) continue;
      if (targetBtn === entry.btn || nearPoint(e, entry.point)) return i;
    }
    return -1;
  }

  function isInputActiveOrRecent(input, container) {
    const active = document.activeElement;
    if (active && (active === input || (container?.contains?.(active) && isTextControl(active)))) return true;
    if (document.documentElement?.classList?.contains("kb-open")) return true;
    return !!input && lastInputBlur.el === input && now() - lastInputBlur.at < RECENT_BLUR_MS;
  }

  function hasAttachments(container) {
    return !!container?.querySelector?.(".files .file, .pastes .paste-card, .qd .qd-it");
  }

  function hasSendableContent(btn, input, container) {
    if (input?.value?.trim()) return true;
    if (btn.form?.id === "composer") return true;
    if (btn.hasAttribute?.("data-wb-inbox-watch")) return true;
    return hasAttachments(container);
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

  function cancelPendingImeSend() {
    if (pendingImeSend) pendingImeSend.cancel();
  }

  function resetActiveGestures() {
    activeTap = null;
    activePointers.clear();
    activeMouseDown = false;
    suppressNextTouchend = null;
    cancelPendingImeSend();
  }

  function startPendingImeSend(tap) {
    cancelPendingImeSend();
    const valueBefore = tap.input.value;
    let done = false;
    let sawInput = false;
    let timerId = null;

    const cleanup = () => {
      if (timerId != null) {
        clearTimeout(timerId);
        timerId = null;
      }
      tap.input.removeEventListener("compositionend", onCompositionEnd);
      tap.input.removeEventListener("input", onInput);
      tap.input.removeEventListener("focusin", onCancel);
      if (pendingImeSend === entry) pendingImeSend = null;
    };

    const onInput = () => {
      sawInput = true;
    };

    const onCancel = () => {
      if (done) return;
      done = true;
      cleanup();
      composingInputs.delete(tap.input);
    };

    const onCompositionEnd = () => {
      if (done) return;
      if (timerId != null) {
        clearTimeout(timerId);
        timerId = null;
      }
      scheduleMicrotask(() => {
        if (done) return;
        done = true;
        cleanup();
        composingInputs.delete(tap.input);
        if (!tap.btn.isConnected) return;
        if (!sawInput && tap.input.value !== valueBefore) {
          tap.input.dispatchEvent(new Event("input", { bubbles: true }));
        }
        if (tap.btn.disabled) return;
        if (!tap.input.value?.trim() && !hasAttachments(tap.container)) return;
        invokeSend(tap.btn);
      });
    };

    const entry = {
      btn: tap.btn,
      input: tap.input,
      container: tap.container,
      cancel: onCancel,
    };
    pendingImeSend = entry;

    tap.input.addEventListener("input", onInput);
    tap.input.addEventListener("compositionend", onCompositionEnd, { once: true });
    tap.input.addEventListener("focusin", onCancel, { once: true });
    timerId = setTimeout(onCancel, IME_COMMIT_TIMEOUT_MS);

    blurComposer(tap.input, tap.container, tap.focusEl);
  }

  document.addEventListener("compositionstart", (e) => {
    if (isTextControl(e.target)) composingInputs.add(e.target);
  }, true);
  document.addEventListener("compositionend", (e) => {
    composingInputs.delete(e.target);
  }, true);
  document.addEventListener("focusin", (e) => {
    if (isTextControl(e.target)) composingInputs.delete(e.target);
  }, true);
  document.addEventListener("blur", (e) => {
    if (isTextControl(e.target)) {
      lastInputBlur = { el: e.target, at: now() };
    }
  }, true);
  document.addEventListener("keydown", (e) => {
    if (e.key === "Enter" || e.key === " ") lastKeyboardActivateAt = now();
  }, true);

  document.addEventListener("pointerdown", (e) => {
    suppressNextTouchend = null;
    lastKeyboardActivateAt = 0;
    cancelPendingImeSend();
    if (e.pointerType === "mouse") {
      activeMouseDown = true;
      activeTap = null;
      return;
    }
    if (e.pointerType !== "touch" && e.pointerType !== "pen") {
      activeTap = null;
      return;
    }

    const hadOtherPointer = activePointers.size > 0 && !activePointers.has(e.pointerId);
    activePointers.add(e.pointerId);
    if (hadOtherPointer || e.isPrimary === false || (typeof e.button === "number" && e.button !== 0)) {
      if (activeTap) {
        armGestureSuppression(activeTap, activeTap.start, activeTap.pointerType, { suppressTouchend: false });
        activeTap = null;
      }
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
      pointerType: e.pointerType,
      btn,
      input,
      container,
      focusEl: document.activeElement,
      start: visualPoint(e),
      btnRect: currentVisualRect(btn),
      downAt: now(),
      moved: false,
    };
  }, true);

  document.addEventListener("pointermove", (e) => {
    if (!activeTap || e.pointerId !== activeTap.pointerId || activeTap.moved) return;
    if (e.pointerType === "pen" && typeof e.buttons === "number" && (e.buttons & ~1) !== 0) {
      activeTap.moved = true;
      return;
    }
    const pt = visualPoint(e);
    if (Math.hypot(pt.x - activeTap.start.x, pt.y - activeTap.start.y) > TAP_SLOP_PX) {
      activeTap.moved = true;
    }
  }, { capture: true, passive: true });

  document.addEventListener("pointercancel", (e) => {
    activePointers.delete(e.pointerId);
    if (e.pointerType === "mouse") activeMouseDown = false;
    if (activeTap && e.pointerId === activeTap.pointerId) activeTap = null;
  }, true);

  document.addEventListener("contextmenu", () => {
    if (!activeTap) return;
    armGestureSuppression(activeTap, activeTap.start, activeTap.pointerType);
    activeTap = null;
  }, true);

  document.addEventListener("pointerup", (e) => {
    activePointers.delete(e.pointerId);
    if (e.pointerType === "mouse") activeMouseDown = false;

    const pt = visualPoint(e);
    if (!activeTap || e.pointerId !== activeTap.pointerId) {
      lastNativePointerUp = {
        pointerType: e.pointerType,
        target: e.target,
        btn: sendButtonOf(e.target),
        point: pt,
        at: now(),
      };
      return;
    }

    const tap = activeTap;
    activeTap = null;

    const withinSlop = !tap.moved && Math.hypot(pt.x - tap.start.x, pt.y - tap.start.y) <= TAP_SLOP_PX;
    const hitButton = pointInRect(pt, tap.btnRect) || pointInRect(pt, currentVisualRect(tap.btn));
    const longPress = now() - tap.downAt >= LONG_PRESS_MS;
    if (!withinSlop || !hitButton || longPress) {
      armGestureSuppression(tap, pt, e.pointerType);
      return;
    }
    if (!tap.btn.isConnected || tap.btn.disabled) return;

    armGestureSuppression(tap, pt, e.pointerType);

    if (composingInputs.has(tap.input)) {
      startPendingImeSend(tap);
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
    if (activeMouseDown) return;
    if (activeTap && sendButtonOf(e.target) === activeTap.btn) {
      e.preventDefault();
      return;
    }
    if (findSuppressedIndex(e, now()) >= 0) {
      e.preventDefault();
    }
  }, true);

  document.addEventListener("click", (e) => {
    if (dispatchingSyntheticClick || !suppressedClicks.length) return;
    if (isNonPointerClick(e) || e.pointerType === "mouse") return;
    const idx = findSuppressedIndex(e, now());
    if (idx >= 0) {
      e.preventDefault();
      e.stopImmediatePropagation();
      suppressedClicks.splice(idx, 1);
    }
  }, true);

  window.addEventListener?.("blur", (e) => {
    if (!e || e.target === window) resetActiveGestures();
  });
  window.addEventListener?.("pagehide", resetActiveGestures);
  document.addEventListener("visibilitychange", () => {
    if (document.visibilityState === "hidden") resetActiveGestures();
  });
});
