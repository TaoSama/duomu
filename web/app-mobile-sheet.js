duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get dismissDialog() { return dismissDialog; },
    get sheetKeepsEdits() { return SHEET_KEEPS_EDITS; },
    get hasUnsavedSheetEdits() { return hasUnsavedSheetEdits; },
    get holdSheetEdits() { return holdSheetEdits; },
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
  const TEXT_FIELD = 'textarea, input:not([type="hidden"], [type="search"], [type="checkbox"], [type="radio"], [type="file"], [role="combobox"])';
  const FORM_FIELD = `${TEXT_FIELD}, select, input:is([type="checkbox"], [type="radio"], [type="file"])`;
  const PRESSED = "button.on, button[aria-pressed], button[aria-checked]";
  const USER_ACTION_MS = 500;
  // What each dialog held before the user first changed it, until it closes:
  // { base, touched, carried } (carried: edits a redraw left without a control).
  const edits = new Map();
  let lastUserAction = 0;

  function hasSaveAction(el) {
    return [...el.querySelectorAll("button")].some((btn) => btn.hasAttribute("data-sheet-save") ||
      (!/^(cancel|close)$/i.test(btn.value) && !btn.matches("[formnovalidate], .icon-btn") &&
        (btn.type === "submit" || btn.classList.contains("primary"))));
  }

  const nodeKey = (node) => node.id || node.name ||
    [...node.attributes].filter((a) => /^data-(?!i18n|tip)/.test(a.name)).map((a) => `${a.name}=${a.value}`)[0] || "";

  // Everything the user can change, hidden steps included. Without a save
  // button only text counts: other controls have already taken effect.
  function readDialog(el) {
    const values = new Map(), counts = new Map();
    const put = (key, value) => {
      const n = counts.get(key) || 0;
      counts.set(key, n + 1);
      values.set(`${key}#${n}`, value);
    };
    const saveable = hasSaveAction(el);
    for (const field of el.querySelectorAll(saveable ? FORM_FIELD : TEXT_FIELD)) {
      put(`${field.type}:${nodeKey(field)}`, /^(checkbox|radio)$/.test(field.type) ? field.checked
        : field.multiple && field.options ? [...field.selectedOptions].map((o) => o.value).join("\0") : field.value);
    }
    if (!saveable) return values;
    for (const group of new Set([...el.querySelectorAll(PRESSED)].map((btn) => btn.parentElement))) {
      if (group.closest('[role="listbox"]')) continue;
      put(`on:${nodeKey(group) || group.className}`, [...group.children]
        .filter((btn) => btn.matches('button.on, button[aria-pressed="true"], button[aria-checked="true"]'))
        .map((btn) => btn.dataset.v || nodeKey(btn) || btn.textContent).join("\0"));
    }
    for (const list of el.querySelectorAll("[data-gh-repositories]")) put("chips", list.textContent);
    for (const node of el.querySelectorAll("[data-sheet-value]")) put("value", node.dataset.sheetValue);
    return values;
  }

  const differs = (base, now) => [...now].some(([key, value]) => base.has(key) && base.get(key) !== value);
  const dialogName = (el) => el.id || `${el.className.replace(/\s*sheet-pulling/, "")}|${el.getAttribute("aria-labelledby") || ""}`;

  function editsOf(dlg) {
    let rec = edits.get(dlg);
    if (rec) return rec;
    for (const [old, prev] of edits) {
      if (old.isConnected) continue;
      edits.delete(old);
      // A page redraw replaced the dialog while it was open: same edits, new node.
      if (!old.open || dialogName(old) !== dialogName(dlg)) continue;
      rec = prev;
      if (rec.touched) rec.carried = new Map([...rec.carried, ...readDialog(old)]);
    }
    rec ||= { base: new Map(), touched: false, carried: new Map() };
    edits.set(dlg, rec);
    return rec;
  }

  // Called right before the user acts, so values filled in by code are never edits.
  function noteBefore(dlg) {
    const rec = editsOf(dlg), now = readDialog(dlg);
    rec.base = rec.touched ? new Map([...now, ...rec.base]) : now;
    return now;
  }

  function onUserAction(e) {
    const dlg = e.target?.closest?.("dialog[open]");
    if (dlg?.tagName !== "DIALOG" || dlg.matches(SHEET_KEEPS_EDITS)) return;
    if (e.isTrusted) lastUserAction = Date.now();
    const before = noteBefore(dlg);
    if (e.type !== "click") return;
    setTimeout(() => {
      if (!dlg.open || !dlg.isConnected) return;
      const rec = editsOf(dlg), now = readDialog(dlg);
      if (differs(before, now)) rec.touched = true;
      // Controls the click brought in (another view of the dialog) start clean.
      for (const [key, value] of now) if (!before.has(key)) rec.base.set(key, value);
    }, 0);
  }
  for (const type of ["pointerdown", "focusin", "click"]) document.addEventListener(type, onUserAction, true);

  function onFieldEdit(e) {
    const dlg = e.target?.matches?.(FORM_FIELD) && e.target.closest("dialog[open]");
    if (dlg && (e.isTrusted || e.type === "input" || Date.now() - lastUserAction < USER_ACTION_MS)) editsOf(dlg).touched = true;
  }
  document.addEventListener("input", onFieldEdit, true);
  document.addEventListener("change", onFieldEdit, true);
  document.addEventListener("close", (e) => {
    edits.delete(e.target);
    if (e.target.open) noteBefore(e.target); // already open again when the event arrived
  }, true);

  // For a dialog that closes for a confirmation and then comes back as it was.
  function holdSheetEdits(dlg) {
    const rec = edits.get(dlg);
    return () => { if (rec) edits.set(dlg, rec); };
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
    if (!el?.open || el.tagName !== "DIALOG" || el.matches(SHEET_KEEPS_EDITS) || hasCustomSheetGuard(el)) return false;
    const { base, touched, carried } = editsOf(el);
    return touched && differs(base, new Map([...carried, ...readDialog(el)]));
  }

  globalThis.duomuSheetGuard = {
    dismissDialog,
    sheetKeepsEdits: SHEET_KEEPS_EDITS,
    hasUnsavedSheetEdits,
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
