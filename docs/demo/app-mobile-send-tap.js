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
    "form:is(.wb-cap-bar, .wb-cap-custom-form) button.send",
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
  const IME_RETRY_MS = 950; // without a commit by then, redraws go on and another tap sends the text as shown
  const GHOST_CLICK_RADIUS_PX = 28;
  const CLICK_SUPPRESS_MS = 700;
  const TOUCHEND_SUPPRESS_MS = 300;
  const CANCELLED_POINTER_TTL_MS = 10_000;
  const RECENT_BLUR_MS = 400;
  const NATIVE_POINTER_CLICK_WINDOW_MS = 80;
  const KEYBOARD_ACTIVATE_WINDOW_MS = 120;

  const now = () => (typeof performance !== "undefined" ? performance.now() : Date.now());

  const composingInputs = new WeakSet();
  const unconfirmedInputs = new WeakMap();
  const unconfirmedDrafts = new Map();
  const activePointers = new Set();
  const cancelledPointers = new Map();
  let nextGestureId = 1;
  let lastInputBlur = { el: null, at: 0 };
  let activeTap = null;
  let pendingImeSend = null;
  let suppressedClicks = [];
  let suppressNextTouchend = null;
  let activeDirectPointerDown = false;
  let lastNativePointerUp = null;
  let lastKeyboardActivateAt = 0;
  let dispatchingSyntheticSend = false;

  // A redraw can replace the composer; the wait ends with it.
  function currentImeSend() {
    const op = pendingImeSend;
    if (op && !(op.btn.isConnected && op.input.isConnected && op.container.isConnected)) op.cancel();
    return pendingImeSend;
  }

  function activeOperation() {
    if (activeTap) {
      if (!activeTap.btn?.isConnected || !activeTap.container?.isConnected) {
        activeTap = null;
      } else {
        return activeTap;
      }
    }
    const op = currentImeSend();
    return op && now() < op.retryAt ? op : null; // an IME that never commits must not hold up redraws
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

  function containerOfInput(el) {
    return el?.form || el?.closest?.(".conv-cbox, .conv-dock") || null;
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

  function inputSlot(input) {
    if (!input) return "";
    const explicit = input.dataset?.draftSlot || "";
    if (explicit) return explicit;
    const suffix = input.id || input.getAttribute?.("name") || input.name || "";
    if (input.hasAttribute?.("data-conv-draft-text")) return suffix ? `conv-draft:${suffix}` : "conv-draft";
    if (input.hasAttribute?.("data-conv-input")) return suffix ? `conv-input:${suffix}` : "conv-input";
    if (input.hasAttribute?.("data-gh-input")) return suffix ? `gh-input:${suffix}` : "gh-input";
    if (input.hasAttribute?.("data-doc-input")) {
      const base = input.classList?.contains?.("conv-draft-text") ? "doc-draft" : "doc-input";
      return suffix ? `${base}:${suffix}` : base;
    }
    return suffix || input.tagName || "";
  }

  function formSlot(input, container) {
    const form = input.form || (container?.tagName === "FORM" ? container : input.closest?.("form") || container?.closest?.("form"));
    if (!form) return "";
    return form.id || form.getAttribute?.("name") || form.name || form.dataset?.draftRole || form.dataset?.mode || "";
  }

  function ghDraftRole(input, container, ghCard) {
    const explicit = input.dataset?.ghDraft || input.getAttribute?.("data-gh-draft") || input.dataset?.draftSlot;
    if (explicit) return explicit;
    const dock = input.closest?.(".conv-dock") || container?.closest?.(".conv-dock") || ghCard;
    const activeTab = dock?.querySelector?.('[data-gh-mode][aria-selected="true"], [data-gh-mode].on')
      || ghCard?.querySelector?.('[data-gh-mode][aria-selected="true"], [data-gh-mode].on');
    if (activeTab?.dataset?.ghMode) return activeTab.dataset.ghMode;
    const dockMode = dock?.dataset?.mode || dock?.dataset?.ghMode;
    if (dockMode) return dockMode;
    return formSlot(input, container) || input.id || input.getAttribute?.("name") || input.name || "default";
  }

  function docDraftRole(input, container, docCard) {
    const explicit = input.dataset?.docDraft || input.getAttribute?.("data-doc-draft") || input.dataset?.draftSlot;
    if (explicit) return explicit;
    const dock = input.closest?.(".conv-dock") || container?.closest?.(".conv-dock") || docCard;
    const activeThread = docCard?.querySelector?.('[data-doc-thread][aria-pressed="true"], [data-doc-thread].on')?.dataset?.docThread;
    const activeNotice = docCard?.querySelector?.('[data-doc-notice][aria-pressed="true"], [data-doc-notice].on')?.dataset?.docNotice;
    const target = activeThread ? `thread:${activeThread}` : activeNotice ? `notice:${activeNotice}` : "";
    const mode = dock?.dataset?.mode
      || dock?.querySelector?.('[data-doc-mode][aria-pressed="true"], [data-doc-mode].on')?.dataset?.docMode
      || "";
    const parts = [target, mode].filter(Boolean);
    if (parts.length) return parts.join(":");
    return formSlot(input, container) || input.id || input.getAttribute?.("name") || input.name || "default";
  }

  function logicalDraftKey(input, container) {
    if (!input) return "";
    const convCard = input.closest?.("[data-conv-id]") || container?.closest?.("[data-conv-id]");
    if (convCard?.dataset?.convId) {
      const topic = shared?.inboxTopicContext || "";
      return `conv:${convCard.dataset.convId}:${topic}:${inputSlot(input)}`;
    }
    const ghCard = input.closest?.("[data-gh-current]") || container?.closest?.("[data-gh-current]");
    if (ghCard?.dataset?.ghCurrent) {
      return `gh:${ghCard.dataset.ghCurrent}:${ghDraftRole(input, container, ghCard)}:${inputSlot(input)}`;
    }
    const docCard = input.closest?.("[data-doc-card]") || container?.closest?.("[data-doc-card]");
    if (docCard?.dataset?.docCard) {
      return `doc:${docCard.dataset.docCard}:${docDraftRole(input, container, docCard)}:${inputSlot(input)}`;
    }
    const aside = input.closest?.("dialog.aside-sheet") || container?.closest?.("dialog.aside-sheet");
    if (aside) return `aside:${aside.dataset?.owner || ""}:${inputSlot(input)}`;
    const form = input.form || (container?.tagName === "FORM" ? container : null);
    if (form) {
      const formId = form.id || form.getAttribute?.("name") || form.name || form.closest?.("dialog[id]")?.id || "";
      if (formId) return `form:${formId}:${inputSlot(input)}`;
    }
    const inboxDetail = input.closest?.("#inbox-detail") || container?.closest?.("#inbox-detail");
    if (inboxDetail) return `inbox:${shared?.inboxCur || ""}:${shared?.inboxTopicContext || ""}:${inputSlot(input)}`;
    return "";
  }

  function markUnconfirmed(input, container, key, until) {
    if (!input) return;
    const val = input.value || "";
    if (!val) {
      clearUnconfirmed(input, container, key);
      return;
    }
    if (key) {
      unconfirmedDrafts.set(key, { val, until });
      unconfirmedInputs.delete(input);
      return;
    }
    unconfirmedInputs.set(input, { val, until });
  }

  function clearUnconfirmed(input, container, forcedKey = "") {
    if (!input) return;
    unconfirmedInputs.delete(input);
    const key = forcedKey || logicalDraftKey(input, container);
    if (key) unconfirmedDrafts.delete(key);
  }

  // Some IMEs never commit, so this ends by itself and the button works again.
  const stillUnconfirmed = (mark, val) => !!val && val === mark.val && now() < mark.until;

  function isUnconfirmedInput(input, container) {
    if (!input) return false;
    const curVal = input.value || "";
    const key = logicalDraftKey(input, container);
    if (key) {
      if (!unconfirmedDrafts.has(key)) return false;
      if (stillUnconfirmed(unconfirmedDrafts.get(key), curVal)) return true;
      unconfirmedDrafts.delete(key);
      return false;
    }
    if (!unconfirmedInputs.has(input)) return false;
    if (stillUnconfirmed(unconfirmedInputs.get(input), curVal)) return true;
    unconfirmedInputs.delete(input);
    return false;
  }

  function hasPendingImeFor(container, input) {
    const op = currentImeSend();
    if (!op || now() >= op.retryAt) return false;
    if ((container && op.container === container) || (input && op.input === input)) {
      return true;
    }
    const key = logicalDraftKey(input, container);
    return !!(key && op.draftKey && op.draftKey === key);
  }

  function isImeBlocked(container, input) {
    return hasPendingImeFor(container, input) || isUnconfirmedInput(input, container);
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

  function pruneCancelledPointers(t) {
    if (!cancelledPointers.size) return;
    for (const [id, entry] of cancelledPointers.entries()) {
      if (t - entry.cancelledAt >= CANCELLED_POINTER_TTL_MS) cancelledPointers.delete(id);
    }
  }

  function trackCancelledPointer(pointerId, pointerType, btn, start, gestureId = nextGestureId++) {
    const t = now();
    pruneCancelledPointers(t);
    cancelledPointers.set(pointerId, {
      gestureId,
      pointerId,
      pointerType,
      btn,
      start,
      cancelledAt: t,
    });
  }

  function cancelActiveTap(tap = activeTap) {
    if (!tap) return;
    trackCancelledPointer(tap.pointerId, tap.pointerType, tap.btn, tap.start, tap.gestureId);
    if (tap === activeTap) activeTap = null;
  }

  function pruneSuppressedClicks(t) {
    if (!suppressedClicks.length) return;
    suppressedClicks = suppressedClicks.filter((entry) => t < entry.until);
  }

  function retireSuppressedPointerId(pointerId) {
    if (typeof pointerId !== "number" || pointerId < 0 || !suppressedClicks.length) return;
    for (const entry of suppressedClicks) {
      if (entry.pointerId === pointerId) entry.pointerId = null;
    }
  }

  function armGestureSuppression(tap, pt, pointerType, { suppressTouchend = true } = {}) {
    const t = now();
    pruneSuppressedClicks(t);
    if (suppressTouchend && pointerType === "touch") {
      suppressNextTouchend = { until: t + TOUCHEND_SUPPRESS_MS };
    }
    const nextEntry = {
      gestureId: tap.gestureId,
      pointerId: tap.pointerId,
      btn: tap.btn,
      point: pt,
      createdAt: t,
      until: t + CLICK_SUPPRESS_MS,
    };
    const existingIdx = tap.gestureId != null
      ? suppressedClicks.findIndex((entry) => entry.gestureId === tap.gestureId)
      : -1;
    if (existingIdx >= 0) suppressedClicks[existingIdx] = nextEntry;
    else suppressedClicks.push(nextEntry);
  }

  function matchesNativeMousePointerUp(e, entry, t) {
    if (!lastNativePointerUp || lastNativePointerUp.pointerType !== "mouse") return false;
    if (e.detail === 0) return false;
    if (t - lastNativePointerUp.at >= NATIVE_POINTER_CLICK_WINDOW_MS) return false;
    if (lastNativePointerUp.at <= entry.createdAt) return false;
    return lastNativePointerUp.target === e.target
      || (lastNativePointerUp.btn && sendButtonOf(e.target) === lastNativePointerUp.btn);
  }

  function findSuppressedIndex(e, t) {
    pruneSuppressedClicks(t);
    if (!suppressedClicks.length) return -1;
    const hasPointerId = typeof e.pointerId === "number" && e.pointerId >= 0;
    if (hasPointerId) {
      for (let i = 0; i < suppressedClicks.length; i++) {
        if (suppressedClicks[i].pointerId === e.pointerId) return i;
      }
      return -1;
    }
    const targetBtn = sendButtonOf(e.target);
    for (let i = 0; i < suppressedClicks.length; i++) {
      const entry = suppressedClicks[i];
      if (matchesNativeMousePointerUp(e, entry, t)) continue;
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
    return !!container?.querySelector?.(".files .file, .wb-cap-files .file, .pastes .paste-card, .qd .qd-it");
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
    dispatchingSyntheticSend = true;
    try {
      if (btn.form && btn.type === "submit") {
        if (typeof btn.form.requestSubmit === "function") btn.form.requestSubmit(btn);
        else btn.form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
        return;
      }
      btn.click();
    } finally {
      dispatchingSyntheticSend = false;
    }
  }

  function cancelPendingImeSend() {
    if (pendingImeSend) pendingImeSend.cancel();
  }

  function resetActiveGestures() {
    cancelActiveTap();
    activePointers.clear();
    activeDirectPointerDown = false;
    suppressNextTouchend = null;
    cancelPendingImeSend();
  }

  function startPendingImeSend(tap) {
    cancelPendingImeSend();
    const valueBefore = tap.input.value;
    const draftKey = logicalDraftKey(tap.input, tap.container);
    let done = false;
    let sawInput = false;

    const cleanup = () => {
      done = true;
      tap.input.removeEventListener("compositionend", onCompositionEnd);
      tap.input.removeEventListener("input", onInput);
      composingInputs.delete(tap.input);
      if (pendingImeSend === entry) pendingImeSend = null;
    };

    const onInput = () => {
      sawInput = true;
    };

    const onCancel = () => {
      if (done) return;
      cleanup();
      if (now() < entry.retryAt) markUnconfirmed(tap.input, tap.container, draftKey, entry.retryAt);
    };

    const onCompositionEnd = () => {
      // Browsers differ on whether the last input event comes before or after this one.
      setTimeout(() => {
        if (done) return;
        cleanup();
        clearUnconfirmed(tap.input, tap.container, draftKey);
        if (!tap.btn.isConnected) return;
        if (!sawInput && tap.input.value !== valueBefore) {
          tap.input.dispatchEvent(new Event("input", { bubbles: true }));
        }
        if (tap.btn.disabled) return;
        if (!tap.input.value?.trim() && !hasAttachments(tap.container)) return;
        invokeSend(tap.btn);
      }, 0);
    };

    const entry = {
      btn: tap.btn,
      input: tap.input,
      container: tap.container,
      draftKey,
      retryAt: now() + IME_RETRY_MS,
      cancel: onCancel,
    };
    pendingImeSend = entry;

    tap.input.addEventListener("input", onInput);
    tap.input.addEventListener("compositionend", onCompositionEnd, { once: true });

    // Closing the keyboard relays out the page inside blur(), so the wait counts from after it.
    blurComposer(tap.input, tap.container, tap.focusEl);
    entry.retryAt = now() + IME_RETRY_MS;
  }

  document.addEventListener("compositionstart", (e) => {
    if (!isTextControl(e.target)) return;
    composingInputs.add(e.target);
    clearUnconfirmed(e.target, containerOfInput(e.target));
  }, true);
  document.addEventListener("compositionend", (e) => {
    composingInputs.delete(e.target);
    clearUnconfirmed(e.target, containerOfInput(e.target));
  }, true);
  document.addEventListener("input", (e) => {
    if (!isTextControl(e.target)) return;
    const container = containerOfInput(e.target);
    if (e.isComposing === true) {
      composingInputs.add(e.target);
      clearUnconfirmed(e.target, container);
      return;
    }
    if (!composingInputs.has(e.target)) {
      clearUnconfirmed(e.target, container);
    }
  }, true);
  document.addEventListener("focusin", (e) => {
    if (!isTextControl(e.target)) return;
    if (pendingImeSend && pendingImeSend.input === e.target) {
      pendingImeSend.cancel();
      return;
    }
    composingInputs.delete(e.target);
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
    retireSuppressedPointerId(e.pointerId);

    if (e.pointerType === "mouse") {
      activeDirectPointerDown = true;
      cancelActiveTap();
      const btn = sendButtonOf(e.target);
      const container = btn ? containerOf(btn) : null;
      const input = btn ? inputFor(btn, container) : null;
      if (!hasPendingImeFor(container, input)) cancelPendingImeSend();
      return;
    }
    if (e.pointerType !== "touch" && e.pointerType !== "pen") {
      cancelActiveTap();
      cancelPendingImeSend();
      return;
    }

    cancelledPointers.delete(e.pointerId);
    const hadOtherPointer = activePointers.size > 0 && !activePointers.has(e.pointerId);
    activePointers.add(e.pointerId);
    if (hadOtherPointer || e.isPrimary === false || (typeof e.button === "number" && e.button !== 0)) {
      cancelActiveTap();
      const btn = sendButtonOf(e.target);
      const container = btn ? containerOf(btn) : null;
      const input = btn ? inputFor(btn, container) : null;
      if (!hasPendingImeFor(container, input)) cancelPendingImeSend();
      return;
    }

    const btn = sendButtonOf(e.target);
    if (!btn || btn.disabled) {
      if (e.pointerType === "pen") activeDirectPointerDown = true;
      cancelPendingImeSend();
      activeTap = null;
      return;
    }
    const container = containerOf(btn);
    const input = inputFor(btn, container);
    if (hasPendingImeFor(container, input)) {
      trackCancelledPointer(e.pointerId, e.pointerType, btn, visualPoint(e));
      activeTap = null;
      return;
    }
    cancelPendingImeSend();
    if (input && isUnconfirmedInput(input, container) && document.activeElement !== input) {
      trackCancelledPointer(e.pointerId, e.pointerType, btn, visualPoint(e));
      activeTap = null;
      return;
    }
    if (!input || !isInputActiveOrRecent(input, container)) {
      if (e.pointerType === "pen") activeDirectPointerDown = true;
      activeTap = null;
      return;
    }
    activeTap = {
      gestureId: nextGestureId++,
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
    cancelledPointers.delete(e.pointerId);
    if (e.pointerType === "mouse" || e.pointerType === "pen") activeDirectPointerDown = false;
    if (activeTap && e.pointerId === activeTap.pointerId) activeTap = null;
  }, true);

  document.addEventListener("contextmenu", () => {
    if (!activeTap) return;
    const tap = activeTap;
    cancelActiveTap(tap);
    armGestureSuppression(tap, tap.start, tap.pointerType);
  }, true);

  document.addEventListener("pointerup", (e) => {
    activePointers.delete(e.pointerId);
    if (e.pointerType === "mouse" || e.pointerType === "pen") activeDirectPointerDown = false;

    const pt = visualPoint(e);
    if (cancelledPointers.has(e.pointerId)) {
      const cancelled = cancelledPointers.get(e.pointerId);
      cancelledPointers.delete(e.pointerId);
      if (now() - cancelled.cancelledAt < CANCELLED_POINTER_TTL_MS) {
        armGestureSuppression(cancelled, pt, e.pointerType);
      }
      return;
    }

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

    if (hasPendingImeFor(tap.container, tap.input)) return;
    if (composingInputs.has(tap.input) || isUnconfirmedInput(tap.input, tap.container)) {
      if (composingInputs.has(tap.input) || document.activeElement === tap.input) {
        startPendingImeSend(tap);
      }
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
    if (activeDirectPointerDown) return;
    if (activeTap && sendButtonOf(e.target) === activeTap.btn) {
      e.preventDefault();
      return;
    }
    if (findSuppressedIndex(e, now()) >= 0) {
      e.preventDefault();
    }
  }, true);

  document.addEventListener("submit", (e) => {
    if (dispatchingSyntheticSend) return;
    const form = e.target;
    if (!form || form.tagName !== "FORM") return;
    const input = form.querySelector?.(".composer-editor textarea") || form.querySelector?.("textarea");
    if (isImeBlocked(form, input)) {
      e.preventDefault();
      e.stopImmediatePropagation();
      return;
    }
    cancelPendingImeSend(); // this submit sends the text instead
  }, true);

  document.addEventListener("click", (e) => {
    if (dispatchingSyntheticSend) return;
    const btn = sendButtonOf(e.target);
    if (btn) {
      const container = containerOf(btn);
      const input = inputFor(btn, container);
      if (isImeBlocked(container, input)) {
        e.preventDefault();
        e.stopImmediatePropagation();
        return;
      }
      cancelPendingImeSend(); // this click sends the text instead
    }
    if (!suppressedClicks.length) return;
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
  window.addEventListener?.("hashchange", cancelPendingImeSend); // the box may now belong to another chat
  document.addEventListener("visibilitychange", () => {
    if (document.visibilityState === "hidden") resetActiveGestures();
  });
});
