duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get dismissDialog() { return dismissDialog; },
    get sheetKeepsEdits() { return SHEET_KEEPS_EDITS; },
    get hasUnsavedSheetEdits() { return hasUnsavedSheetEdits; },
    get holdSheetEdits() { return holdSheetEdits; },
    get resetSheetEdits() { return resetSheetEdits; },
    get isSheetSubmitting() { return isSheetSubmitting; },
    get hasCustomSheetGuard() { return hasCustomSheetGuard; },
  };

  const SLOP = 8;
  const MAX_PULL = 120;
  const FLICK_DISTANCE = 36;
  const FLICK_SPEED = 0.55;
  const FLICK_WINDOW = 80;
  const EASE = "cubic-bezier(.22, 1, .36, 1)";
  const sheetMQ = typeof matchMedia === "function"
    ? matchMedia("(max-width: 760px), (max-height: 500px) and (pointer: coarse)")
    : null;
  const coarseMQ = typeof matchMedia === "function"
    ? matchMedia("(pointer: coarse)")
    : null;
  const reducedMotionMQ = typeof matchMedia === "function"
    ? matchMedia("(prefers-reduced-motion: reduce)")
    : null;
  const inSheetViewport = () => Boolean((0, shared.narrow)() || sheetMQ?.matches);
  const isReducedMotion = () => Boolean(reducedMotionMQ?.matches);

  const DIALOG_HEAD = [
    ".sheet-handle", ".sh-grab", ".ha-pop-handle", ".pop-handle",
    ".sheet-head", ".scope-sheet-head", ".mt-sheet-head", ".wb-command-search",
    ".search-head", ".worker-diff-title", ".wb-assistant-head",
    ".im-forward-head", ".lark-menu-head", ".lark-receipt-head", ".lark-urgent-head",
    "[data-sheet-head]",
  ].join(", ");

  const EXCLUDE_TARGET = [
    "input", "textarea", "select", "[contenteditable]",
    '[role="slider"]', '[draggable="true"]', "[data-drag-handle]",
    ".fv-img-stage", ".fv-grip", ".xterm",
  ].join(", ");

  const HANDLE_SELECTOR = ".sheet-handle, .ha-pop-handle, .sh-grab, .pop-handle";

  function dismissDialog(el) {
    if (!el.open) return true;
    if (typeof el.requestClose === "function") {
      el.requestClose("cancel");
    } else if (el.dispatchEvent(new Event("cancel", { cancelable: true }))) {
      el.close("cancel");
    }
    return !el.open;
  }

  // Use the same close paths as each panel's controls, including history steps
  // and unsaved/submitting guards. Any new <dialog class="sheet"> works automatically.
  const sheets = [
    {
      selector: ".ta-pop.sheet:not([hidden])",
      head: ".ph, .ta-recall-head",
      close: () => shared.closeResourceAlertPop?.(true),
      backdrop: ".ta-pop-back",
    },
    {
      selector: "#pick-pop.sheet:not([hidden])",
      head: ".ph",
      close: () => (0, shared.closePick)(true),
      backdrop: ".pick-back",
    },
    {
      selector: ".proj-more-pop.sheet:not([hidden])",
      head: ".pop-handle, .ph",
      close: () => shared.closeProjMore?.(true),
      backdrop: ".proj-more-back",
    },
    {
      selector: "dialog:is(.sheet, .worker-diff, .wb-assistant, .lark-inbox-menu)[open]",
      head: DIALOG_HEAD,
      close: dismissDialog,
      isDialog: true,
    },
    {
      selector: ".hs-panel:not([hidden])",
      head: ".hs-ph",
      close: () => (0, shared.closeHeaderStatus)({ restoreFocus: true }),
      backdrop: ".hs-scrim",
      narrowOnly: true,
    },
    {
      selector: ".kb-map-inspector.mobile-open:not([hidden])",
      head: ".sheet-handle, .kb-map-sheet-head",
      close: () => {
        if (typeof shared.closeKbMapSheet === "function") shared.closeKbMapSheet();
        else document.getElementById("kb-sheet-close")?.click();
      },
    },
    {
      selector: ".has-file #file-view",
      head: ".fv-head",
      close: () => (0, shared.dismissFile)(),
      narrowOnly: true,
    },
    {
      selector: ".has-run #run-view",
      head: ".fv-head",
      close: () => (0, shared.dismissRun)(),
      narrowOnly: true,
    },
    {
      selector: "#detail:not([hidden]):has(#d-worker:not([hidden]))",
      head: ".d-title",
      close: () => (0, shared.goBack)(true),
      content: "#chat, #log",
      narrowOnly: true,
    },
    // On #/tasks the panel is the page itself: there is nothing below it to return to.
    {
      selector: ".task-wrap #task-panel:not([hidden])",
      head: ".tp-header",
      close: () => (0, shared.dismissTaskPanel)(),
      narrowOnly: true,
    },
  ];

  let gesture, settling;

  function isEligibleSheet(el, spec) {
    if (spec.narrowOnly) return (0, shared.narrow)();
    if (spec.isDialog) {
      if (!inSheetViewport()) return false;
      // Non-modal desktop popovers (e.g. #ha-pop opened with show()) are never bottom sheets.
      try { if (typeof el.matches === "function" && !el.matches(":modal")) return false; } catch {}
      if ((0, shared.narrow)()) return true;
      // Between 600px and 760px (e.g. 710px foldables), enable swipe on dialogs
      // rendered as bottom drawers or showing a grab handle (skip right-edge drawers).
      const rect = el.getBoundingClientRect();
      const vh = window.visualViewport?.height || innerHeight;
      const vtop = window.visualViewport?.offsetTop || 0;
      const bottomAnchored = (vtop + vh) - rect.bottom <= 12 && rect.width >= innerWidth - 16 && rect.top > 8;
      const handle = el.querySelector(HANDLE_SELECTOR);
      const hasVisibleHandle = Boolean(handle && handle.offsetHeight > 0);
      return bottomAnchored || hasVisibleHandle;
    }
    return inSheetViewport() || Boolean(coarseMQ?.matches);
  }

  function hasHorizontalScroller(target, el) {
    for (let node = target; node && el.contains(node); node = node.parentElement) {
      if (node.scrollWidth > node.clientWidth + 2 && /^(auto|scroll|overlay)$/.test(getComputedStyle(node).overflowX)) {
        return true;
      }
      if (node === el) break;
    }
    return false;
  }

  // Dialogs that keep typed drafts across close and reopen.
  const SHEET_KEEPS_EDITS = "#feedback-dialog, .aside-sheet, .global-search";
  const FILLED = 'textarea, select, input:not([type="hidden"], [type="search"], [type="checkbox"], [type="radio"], [type="file"], [role="combobox"])';
  const PICKED = 'input:is([type="checkbox"], [type="radio"], [type="file"])';
  // Dialogs the user has filled in or picked something in. Undoing the change
  // does not clear it: only closing, submitting or discarding does.
  const edited = new Set();

  // Without a save button, switches and checkboxes have already taken effect.
  function hasSaveAction(el) {
    return [...el.querySelectorAll("button")].some((btn) => btn.hasAttribute("data-sheet-save") ||
      (!/^(cancel|close)$/i.test(btn.value) && !btn.matches("[formnovalidate], .icon-btn") &&
        (btn.type === "submit" || btn.classList.contains("primary"))));
  }

  function markFieldEdit(e) {
    const dlg = e.target.closest?.("dialog[open]");
    if (dlg?.tagName === "DIALOG" && (e.target.matches(FILLED) || (e.target.matches(PICKED) && hasSaveAction(dlg)))) edited.add(dlg);
  }
  document.addEventListener("input", markFieldEdit, true);
  document.addEventListener("change", markFieldEdit, true);

  const nodeKey = (node) => node.id || node.name ||
    [...node.attributes].filter((a) => /^data-(?!i18n|tip)/.test(a.name)).map((a) => `${a.name}=${a.value}`)[0] || "";

  // What a tap on a button can change without an input event: fields it fills
  // in, chips it removes, and which button of its group is on.
  function readChoices(el, button) {
    const choices = new Map(), counts = new Map();
    const put = (key, value) => {
      const n = counts.get(key) || 0;
      counts.set(key, n + 1);
      choices.set(`${key}#${n}`, value);
    };
    const saveable = hasSaveAction(el);
    for (const field of el.querySelectorAll(saveable ? `${FILLED}, ${PICKED}` : FILLED)) {
      put(`${field.type}:${nodeKey(field)}`, /^(checkbox|radio)$/.test(field.type) ? field.checked : field.value);
    }
    if (!saveable) return choices;
    const on = 'button.on, button[aria-pressed="true"], button[aria-checked="true"]';
    const groups = [...el.querySelectorAll(on)].map((btn) => btn.parentElement);
    for (const group of new Set([...groups, button?.parentElement])) {
      if (group) put(`on:${nodeKey(group) || group.className}`, [...group.children].filter((btn) => btn.matches(on))
        .map((btn) => btn.dataset.v || nodeKey(btn) || btn.textContent).join("\0"));
    }
    for (const list of el.querySelectorAll("[data-gh-repositories]")) put("chips", list.textContent);
    return choices;
  }

  // Flush pending button-click snapshots synchronously when the click bubbles
  // and before any guard reads edited state, so same-tick Back/swipe never races.
  const pendingChecks = new Set();
  function checkPendingItem(item, finalize) {
    if (!item.dlg.open || !item.dlg.isConnected) { pendingChecks.delete(item); clearTimeout(item.tid); return false; }
    const now = readChoices(item.dlg, item.button);
    const changed = [...item.before].some(([k, v]) => now.has(k) && now.get(k) !== v);
    if (changed) edited.add(item.dlg);
    if (changed || finalize) { pendingChecks.delete(item); clearTimeout(item.tid); }
    return changed;
  }
  const flushPendingEdits = (target = null, finalize = true) => {
    for (const item of [...pendingChecks]) if (!target || item.dlg === target) checkPendingItem(item, finalize);
  };
  const dropPendingEdits = (target) => {
    for (const item of [...pendingChecks]) if (item.dlg === target) { pendingChecks.delete(item); clearTimeout(item.tid); }
  };

  document.addEventListener("click", (e) => {
    const dlg = e.target.closest?.("dialog[open]");
    // The value picker raises an input event of its own.
    if (dlg?.tagName !== "DIALOG" || dlg.matches(SHEET_KEEPS_EDITS) || e.target.closest("#pick-pop")) return;
    flushPendingEdits(dlg, true);
    if (edited.has(dlg)) return;
    const button = e.target.closest("button"), item = { dlg, button, before: readChoices(dlg, button), tid: 0 };
    pendingChecks.add(item);
    item.tid = setTimeout(() => checkPendingItem(item, true), 0);
  }, true);
  document.addEventListener("click", () => flushPendingEdits(null, false), false);

  document.addEventListener("close", (e) => {
    if (!e.target.open) { dropPendingEdits(e.target); edited.delete(e.target); }
  }, true);

  // A page redraw can replace an open dialog with a new node: same edits.
  const dialogName = (el) => el.id || `${el.className.replace(/\s*sheet-pulling/, "")}|${el.getAttribute("aria-labelledby") || ""}`;
  function adoptEdits(dlg) {
    for (const old of edited) {
      if (old.isConnected || (old.open && dialogName(old) !== dialogName(dlg))) continue;
      edited.delete(old);
      if (old.open) edited.add(dlg);
    }
  }
  document.addEventListener("focusin", (e) => {
    const dlg = e.target.closest?.("dialog[open]");
    if (dlg?.tagName === "DIALOG") adoptEdits(dlg);
  }, true);

  // For a dialog that closes and comes back as it was, or hands over to another.
  // Call the result once the next dialog is open.
  function holdSheetEdits(dlg) {
    flushPendingEdits(dlg, true);
    const held = edited.has(dlg);
    return (next = dlg) => { if (held && next.open) edited.add(next); };
  }

  // Submitted or discarded while the dialog stays open.
  function resetSheetEdits(dlg) {
    dropPendingEdits(dlg);
    edited.delete(dlg);
  }

  function isSheetSubmitting(el) {
    if (!el || el.tagName !== "DIALOG") return false;
    return Boolean(el.querySelector('button[aria-busy="true"]'));
  }

  function hasCustomSheetGuard(el) {
    if (!el || el.tagName !== "DIALOG") return false;
    return Boolean(el.querySelector('[data-mt-dirty-note]:not([hidden]), [data-sheet-guard]'));
  }

  function hasUnsavedSheetEdits(el) {
    if (!el?.open || el.tagName !== "DIALOG" || el.matches(SHEET_KEEPS_EDITS)) return false;
    // Keeps its own record of what is unsaved.
    if (el.querySelector("[data-mt-dirty-note], [data-sheet-guard]")) return false;
    flushPendingEdits(el, false);
    adoptEdits(el);
    return edited.has(el);
  }

  globalThis.duomuSheetGuard = {
    dismissDialog,
    sheetKeepsEdits: SHEET_KEEPS_EDITS,
    hasUnsavedSheetEdits,
    holdSheetEdits,
    resetSheetEdits,
    isSheetSubmitting,
    hasCustomSheetGuard,
  };

  function begin(e) {
    if (e.touches.length !== 1) { release(e, true); return; }
    if (settling && ((settling.playState && settling.playState !== "running") || (settling._el && !settling._el.isConnected))) {
      settling = null;
    }
    if (settling || window.visualViewport?.scale > 1 || window.getSelection()?.type === "Range") return;
    const target = e.target;
    if (!target || typeof target.closest !== "function") return;
    if (target.closest(EXCLUDE_TARGET)) return;
    const dialog = target.closest("dialog[open]");
    for (const spec of sheets) {
      const el = target.closest(spec.selector);
      if (!el) continue;
      if (dialog && !dialog.contains(el)) return;
      if (!isEligibleSheet(el, spec)) continue;
      if (target === el && el.tagName === "DIALOG") {
        const { left, right, top, bottom } = el.getBoundingClientRect();
        const { clientX, clientY } = e.touches[0];
        if (clientX < left || clientX > right || clientY < top || clientY > bottom) return;
      }
      const fromHeader = Boolean(spec.head && target.closest(spec.head));
      if (spec.content && !fromHeader && !target.closest(spec.content)) return;
      const scrolls = [];
      if (!fromHeader) {
        for (let node = target; node && el.contains(node); node = node.parentElement) {
          if (node.scrollHeight > node.clientHeight + 1 && /^(auto|scroll|overlay)$/.test(getComputedStyle(node).overflowY)) {
            if (node.scrollTop > 0) return;
            scrolls.push(node);
          }
          if (node === el) break;
        }
      }
      const [{ clientX: x, clientY: y }] = e.touches;
      gesture = {
        el,
        spec,
        scrolls,
        horiz: !fromHeader && hasHorizontalScroller(target, el),
        x,
        y,
        dy: 0,
        offset: 0,
        lastAt: e.timeStamp,
        speed: 0,
        dragging: false,
      };
      return;
    }
  }

  function move(e) {
    const drag = gesture;
    if (!drag) return;
    if (e.touches.length !== 1 || !e.cancelable || !drag.el.matches(drag.spec.selector) || !isEligibleSheet(drag.el, drag.spec)) {
      release(e, true);
      return;
    }
    const [{ clientX, clientY }] = e.touches;
    const dx = Math.abs(clientX - drag.x), dy = clientY - drag.y;
    if (!drag.dragging) {
      if (Math.max(dx, Math.abs(dy)) < SLOP) return;
      const ratio = drag.horiz ? 1.4 : 1;
      if (dy <= dx * ratio || drag.scrolls.some((node) => node.scrollTop > 0)) {
        gesture = null;
        return;
      }
      drag.dragging = true;
      drag.height = drag.el.offsetHeight || drag.el.getBoundingClientRect().height || 300;
      drag.el.classList.add("sheet-pulling");
      const prev = drag.el.previousElementSibling;
      const backdrop = drag.spec.backdrop
        ? (prev?.matches(drag.spec.backdrop) ? prev : null)
        : (prev?.matches(".hs-scrim, .pick-back, .proj-more-back, .ta-pop-back") ? prev : null);
      if (backdrop) {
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
    drag.offset = Math.min(distance, MAX_PULL) * 0.85 + Math.max(0, distance - MAX_PULL) * 0.4;
    if (!isReducedMotion()) {
      drag.el.style.translate = `0 ${drag.offset}px`;
      if (drag.backdrop) drag.backdrop.style.opacity = String(Math.max(0, 1 - drag.offset / Math.max(200, drag.height)));
    }
  }

  function release(e, cancelled = false) {
    const drag = gesture;
    gesture = null;
    if (!drag?.dragging) return;
    if (!cancelled && e.cancelable) e.preventDefault();
    const { el, spec, offset, height, dy, lastAt, speed, backdrop } = drag;
    const threshold = Math.min(MAX_PULL, Math.max(40, height * 0.28));
    const dismiss = !cancelled && (
      dy >= threshold ||
      (dy >= FLICK_DISTANCE && speed >= FLICK_SPEED && e.timeStamp - lastAt <= FLICK_WINDOW)
    );
    const idx = shared.navCur, hash = location.hash;
    const current = () => el.isConnected && el.matches(spec.selector) && !el.closest("[hidden]") &&
      shared.navCur === idx && location.hash === hash && isEligibleSheet(el, spec);

    const finishClean = () => {
      backdrop?.classList.remove("sheet-pulling");
      if (backdrop) backdrop.style.opacity = "";
      el.style.translate = "";
      // Resolve the panel's closed style before restoring its normal transition.
      getComputedStyle(el).transform;
      el.classList.remove("sheet-pulling");
      settling = null;
    };

    const springBack = () => {
      const timing = { duration: 220, easing: EASE, fill: "forwards" };
      el.style.translate = "";
      const motion = el.animate([{ translate: `0 ${offset}px` }, { translate: "0 0px" }], timing);
      const shade = backdrop?.animate([{ opacity: backdrop.style.opacity || "1" }, { opacity: 1 }], timing);
      if (backdrop) backdrop.style.opacity = "";
      motion._el = el;
      settling = motion;
      motion.oncancel = () => { if (settling === motion) { shade?.cancel(); finishClean(); } };
      motion.onfinish = () => { motion.oncancel = null; motion.cancel(); shade?.cancel(); finishClean(); };
    };

    const submitting = dismiss && isSheetSubmitting(el);
    const customGuard = dismiss && hasCustomSheetGuard(el);
    const unsavedForm = dismiss && hasUnsavedSheetEdits(el);

    // Reduced motion: close or reset immediately with zero slide animation.
    if (isReducedMotion()) {
      finishClean();
      if (dismiss && current() && !submitting && !unsavedForm) spec.close(el);
      return;
    }

    // Never drop active submission or unsaved form edits on swipe-down.
    if ((submitting || unsavedForm) && current()) {
      springBack();
      return;
    }

    // If a dialog has an explicit dirty/close guard (e.g. unsaved discard confirm),
    // invoke its existing close rule first so a blocked close springs cleanly back.
    if (customGuard && current()) {
      spec.close(el);
      if (!current()) {
        finishClean();
        return;
      }
      springBack();
      return;
    }

    const duration = dismiss ? 160 : 220;
    const timing = { duration, easing: EASE, fill: "forwards" };
    const exit = Math.max(height, innerHeight - el.getBoundingClientRect().top + offset);
    el.style.translate = "";
    const motion = el.animate([{ translate: `0 ${offset}px` }, { translate: `0 ${dismiss ? exit : 0}px` }], timing);
    const shade = backdrop?.animate([{ opacity: backdrop.style.opacity || "1" }, { opacity: dismiss ? 0 : 1 }], timing);
    if (backdrop) backdrop.style.opacity = "";
    motion._el = el;
    settling = motion;
    const clean = () => {
      motion.oncancel = null;
      motion.cancel();
      shade?.cancel();
      finishClean();
    };
    motion.oncancel = () => { if (settling === motion) clean(); };
    motion.onfinish = () => {
      if (!dismiss || !current()) { clean(); return; }
      spec.close(el);
      // If a dialog synchronously prevented closing via cancel, restore it immediately.
      if (spec.isDialog && el.open) { clean(); return; }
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
