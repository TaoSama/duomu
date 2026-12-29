duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get dismissDialog() { return dismissDialog; },
    get sheetKeepsEdits() { return SHEET_KEEPS_EDITS; },
    get captureSheetSnapshot() { return captureSheetSnapshot; },
    get hasUnsavedSheetEdits() { return hasUnsavedSheetEdits; },
    get isSheetSubmitting() { return isSheetSubmitting; },
    get hasCustomSheetGuard() { return hasCustomSheetGuard; },
    get isSheetCloseGuarded() { return isSheetCloseGuarded; },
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

  // Dialogs proven to persist typed drafts across close & reopen.
  // Shared with app-overlay-navigation.js (Back dismissal).
  const SHEET_KEEPS_EDITS = "#feedback-dialog, .aside-sheet, .global-search";
  const FORM_FIELD_SELECTOR = 'input:not([type="hidden"]):not([type="search"]):not([role="combobox"]), textarea, select';
  const NON_TEXT_INPUT_TYPES = new Set(["checkbox", "radio", "button", "submit", "reset", "image", "range", "color", "file"]);
  const DETACH_INHERIT_MS = 2000;
  const sheetSnapshots = new WeakMap();
  const openDialogs = new Set();
  const detachedSnapshots = new Map();
  let lastTrustedActionAt = 0;
  let lastTrustedActionDialog = null;

  function isCancelActionButton(btn) {
    if (!btn) return true;
    const v = (btn.getAttribute?.("value") || "").toLowerCase();
    if (v === "cancel" || v === "close") return true;
    if (btn.hasAttribute?.("formnovalidate")) return true;
    if (btn.classList?.contains("icon-btn") && !btn.matches?.("[data-sheet-save], #wb-assistant-send, .send")) return true;
    return false;
  }

  // Unified save-action detection: recognizes explicit [data-sheet-save], any
  // non-cancel submit button (including implicit type="submit" inside <form>),
  // and primary action buttons in sheets without per-dialog selector lists.
  function hasSaveAction(el) {
    if (!el || typeof el.querySelectorAll !== "function") return false;
    for (const btn of el.querySelectorAll("button")) {
      if (btn.hasAttribute?.("data-sheet-save")) return true;
      if (isCancelActionButton(btn)) continue;
      if (btn.type === "submit") return true;
      if (btn.classList?.contains("primary")) return true;
    }
    return false;
  }

  function dialogKeepsEdits(el) {
    if (!el || typeof el.matches !== "function") return false;
    return el.matches(SHEET_KEEPS_EDITS) || el.hasAttribute?.("data-sheet-keeps-edits");
  }

  function readFieldValue(field) {
    if (field.tagName === "SELECT") {
      if (field.multiple) return [...(field.options || [])].filter((o) => o.selected).map((o) => o.value).join("\0");
      return field.value ?? "";
    }
    if (field.type === "checkbox" || field.type === "radio") return Boolean(field.checked);
    return field.value ?? "";
  }

  function isTextEntryField(field) {
    if (!field) return false;
    if (field.tagName === "TEXTAREA") return true;
    if (field.tagName === "INPUT") return !NON_TEXT_INPUT_TYPES.has((field.type || "text").toLowerCase());
    return false;
  }

  function listEditableFields(el) {
    if (!el || typeof el.querySelectorAll !== "function") return [];
    const out = [];
    for (const field of el.querySelectorAll(FORM_FIELD_SELECTOR)) {
      if (field.disabled || field.readOnly) continue;
      if (field.closest?.("[hidden]")) continue;
      out.push(field);
    }
    return out;
  }

  function firstDataKey(node) {
    if (!node?.attributes) return "";
    for (const attr of node.attributes) {
      if (attr.name.startsWith("data-") && attr.name !== "data-i18n" && attr.name !== "data-tip") {
        return `${attr.name}=${attr.value}`;
      }
    }
    return "";
  }

  function stableFieldKey(field, counts) {
    let base;
    if (field.type === "radio" && field.name) {
      return `radio:${field.name}`;
    } else if (field.id) {
      base = `id:${field.id}`;
    } else if (field.name) {
      base = `name:${field.tagName}:${field.name}:${field.type || ""}`;
    } else {
      const dk = firstDataKey(field);
      base = dk ? `data:${field.tagName}:${dk}` : `pos:${field.tagName}:${field.type || ""}`;
    }
    const n = (counts.get(base) || 0) + 1;
    counts.set(base, n);
    return n === 1 ? base : `${base}#${n}`;
  }

  function buttonSignature(btn) {
    if (btn.dataset?.v) return btn.dataset.v;
    if (btn.value) return btn.value;
    const dk = firstDataKey(btn);
    if (dk) return dk;
    return (btn.textContent || "").trim();
  }

  function readDialogState(el) {
    const values = new Map();
    const textKeys = new Set();
    if (!el || typeof el.querySelectorAll !== "function") return { values, textKeys };
    const counts = new Map();
    const radioGroups = new Map();
    for (const field of listEditableFields(el)) {
      if (field.type === "radio" && field.name) {
        const key = `radio:${field.name}`;
        if (!radioGroups.has(key)) radioGroups.set(key, "");
        if (field.checked) radioGroups.set(key, field.value ?? "");
        continue;
      }
      const key = stableFieldKey(field, counts);
      values.set(key, readFieldValue(field));
      if (isTextEntryField(field)) textKeys.add(key);
    }
    for (const [key, val] of radioGroups) values.set(key, val);

    if (hasSaveAction(el)) {
      const groups = new Set();
      for (const g of el.querySelectorAll('.seg, [data-seg], [role="radiogroup"], [role="tablist"]')) {
        if (!g.closest?.("#recent")) groups.add(g);
      }
      for (const btn of el.querySelectorAll("button.on, button[aria-pressed], button[aria-checked]")) {
        const p = btn.parentElement;
        if (!p || p === el || p.id === "recent" || p.getAttribute?.("role") === "listbox") continue;
        if (btn.hasAttribute?.("aria-expanded")) continue;
        groups.add(p);
      }
      const grpCounts = new Map();
      for (const g of groups) {
        const base = `grp:${g.dataset?.seg || g.id || firstDataKey(g) || g.className || g.getAttribute?.("role") || "group"}`;
        const n = (grpCounts.get(base) || 0) + 1;
        grpCounts.set(base, n);
        const key = n === 1 ? base : `${base}#${n}`;
        const active = [];
        for (const child of g.children || []) {
          if (child.tagName !== "BUTTON") continue;
          if (
            child.classList?.contains("on") ||
            child.getAttribute?.("aria-pressed") === "true" ||
            child.getAttribute?.("aria-checked") === "true" ||
            child.getAttribute?.("aria-selected") === "true"
          ) {
            active.push(buttonSignature(child));
          }
        }
        values.set(key, active.join("\0"));
      }

      const chipContainers = new Set();
      for (const c of el.querySelectorAll("[data-gh-repositories], [data-sheet-chips]")) chipContainers.add(c);
      for (const b of el.querySelectorAll("button[data-remove]")) {
        if (b.parentElement && b.parentElement !== el) chipContainers.add(b.parentElement);
      }
      const chipCounts = new Map();
      for (const c of chipContainers) {
        const base = `chips:${c.id || firstDataKey(c) || c.className || "list"}`;
        const n = (chipCounts.get(base) || 0) + 1;
        chipCounts.set(base, n);
        const key = n === 1 ? base : `${base}#${n}`;
        const items = [...c.querySelectorAll("button[data-remove]")].map((b) => (b.textContent || "").trim());
        values.set(key, items.join("\0"));
      }
    }
    return { values, textKeys };
  }

  function findFieldKey(dlg, target) {
    if (!dlg || !target) return "";
    if (target.type === "radio" && target.name) return `radio:${target.name}`;
    const counts = new Map();
    for (const field of listEditableFields(dlg)) {
      if (field.type === "radio" && field.name) continue;
      const key = stableFieldKey(field, counts);
      if (field === target) return key;
    }
    return "";
  }

  function dialogIdentity(el) {
    if (!el || el.tagName !== "DIALOG") return "";
    if (el.id) return "#" + el.id;
    const cls = typeof el.className === "string" ? el.className.trim().replace(/\s+/g, " ") : "";
    const lbl = el.getAttribute?.("aria-labelledby") || el.getAttribute?.("aria-label") || "";
    return `${cls}|${lbl}`;
  }

  function captureSheetSnapshot(el) {
    if (!el || el.tagName !== "DIALOG") return null;
    const { values } = readDialogState(el);
    const rec = { values, touched: new Set(), hiddenDirty: new Map(), pendingClick: null };
    sheetSnapshots.set(el, rec);
    return rec;
  }

  function inheritDialogSnapshot(newDlg, stashed) {
    const { rec, oldState, oldDlg } = stashed || {};
    if (!rec) return captureSheetSnapshot(newDlg);
    const { values: newState } = readDialogState(newDlg);
    const recentAction = (Date.now() - lastTrustedActionAt) < 1000;
    if (!rec.hiddenDirty) rec.hiddenDirty = new Map();
    for (const [key, oldVal] of oldState) {
      if (!newState.has(key)) {
        if (rec.touched.has(key) && rec.values.has(key) && oldVal !== rec.values.get(key)) {
          rec.hiddenDirty.set(key, oldVal);
        }
      }
    }
    for (const [key, newVal] of newState) {
      rec.hiddenDirty.delete(key);
      if (oldState.has(key)) {
        if (!rec.values.has(key)) rec.values.set(key, oldState.get(key));
        if (newVal !== oldState.get(key) && recentAction) {
          rec.touched.add(key);
        }
      } else if (!rec.values.has(key)) {
        rec.values.set(key, newVal);
      }
    }
    rec.pendingClick = null;
    if (lastTrustedActionDialog === oldDlg) lastTrustedActionDialog = newDlg;
    sheetSnapshots.set(newDlg, rec);
    return rec;
  }

  function ensureSnapshot(el) {
    return sheetSnapshots.get(el) || captureSheetSnapshot(el);
  }

  function flushPendingClick(dlg) {
    const rec = sheetSnapshots.get(dlg);
    if (!rec?.pendingClick || !dlg?.open || !dlg.isConnected) return;
    const { pre } = rec.pendingClick;
    rec.pendingClick = null;
    const { values: post } = readDialogState(dlg);
    for (const [key, postVal] of post) {
      if (pre.has(key)) {
        if (postVal !== pre.get(key)) {
          if (!rec.values.has(key)) rec.values.set(key, pre.get(key));
          rec.touched.add(key);
        }
      } else {
        // Newly mounted control (e.g. switching from list view to editor view
        // inside the same open dialog): establish its fresh initial baseline.
        rec.values.set(key, postVal);
        rec.touched.delete(key);
      }
    }
  }

  function topOpenDialog() {
    if (typeof document === "undefined" || typeof document.querySelectorAll !== "function") return null;
    const list = document.querySelectorAll("dialog[open]");
    return list.length ? list[list.length - 1] : null;
  }

  function baselineSingleFieldIfUntouched(dlg, field) {
    if (!dlg || dlg.tagName !== "DIALOG" || !dlg.open || !field) return;
    flushPendingClick(dlg);
    const rec = ensureSnapshot(dlg);
    const key = findFieldKey(dlg, field);
    if (!key || rec.touched.has(key)) return;
    const curVal = field.type === "radio" && field.name
      ? (dlg.querySelector(`input[type="radio"][name="${field.name}"]:checked`)?.value ?? "")
      : readFieldValue(field);
    // Never clobber an already-snapshotted baseline; only backfill missing keys
    // or an empty <select> baseline whose options arrived asynchronously after showModal().
    if (!rec.values.has(key) || (field.tagName === "SELECT" && rec.values.get(key) === "")) {
      rec.values.set(key, curVal);
    }
  }

  function markFieldTouched(dlg, field) {
    if (!dlg || dlg.tagName !== "DIALOG" || !dlg.open || !field) return;
    const rec = ensureSnapshot(dlg);
    if (!rec) return;
    const key = findFieldKey(dlg, field);
    if (!key) return;
    if (!rec.values.has(key)) {
      const fallback = field.type === "radio"
        ? (dlg.querySelector(`input[type="radio"][name="${field.name}"][checked]`)?.value ?? "")
        : (field.type === "checkbox" ? Boolean(field.defaultChecked) : (field.defaultValue ?? ""));
      rec.values.set(key, fallback);
    }
    rec.touched.add(key);
  }

  if (typeof MutationObserver === "function" && typeof document !== "undefined" && document.documentElement) {
    let watchingChildList = null;
    const observeDialogs = () => {
      const childList = openDialogs.size > 0;
      if (childList === watchingChildList) return;
      watchingChildList = childList;
      dialogObserver.disconnect();
      dialogObserver.observe(document.documentElement, {
        subtree: true,
        attributes: true,
        attributeFilter: ["open"],
        childList,
      });
    };
    const dialogObserver = new MutationObserver((records) => {
      const now = Date.now();
      for (const [sig, item] of detachedSnapshots) {
        if (now - item.at > DETACH_INHERIT_MS || item.hash !== location.hash) detachedSnapshots.delete(sig);
      }
      // 1. Detect dialogs closed vs detached while open by a parent innerHTML redraw.
      for (const oldDlg of [...openDialogs]) {
        if (!oldDlg.isConnected) {
          openDialogs.delete(oldDlg);
          const rec = sheetSnapshots.get(oldDlg);
          sheetSnapshots.delete(oldDlg);
          const sig = dialogIdentity(oldDlg);
          if (oldDlg.open && rec && sig) {
            detachedSnapshots.set(sig, {
              rec,
              oldDlg,
              oldState: readDialogState(oldDlg).values,
              hash: location.hash,
              at: now,
            });
          }
        } else if (!oldDlg.open) {
          openDialogs.delete(oldDlg);
          sheetSnapshots.delete(oldDlg);
          const sig = dialogIdentity(oldDlg);
          if (sig) detachedSnapshots.delete(sig);
        }
      }
      // 2. Track newly opened dialogs, inheriting baseline+dirty state when replacing a redrawn dialog.
      const newlyOpened = new Set();
      for (const rec of records) {
        if (rec.type === "attributes" && rec.target?.tagName === "DIALOG") {
          const el = rec.target;
          if (el.open && el.isConnected) newlyOpened.add(el);
          else if (!el.open) {
            openDialogs.delete(el);
            sheetSnapshots.delete(el);
            const sig = dialogIdentity(el);
            if (sig) detachedSnapshots.delete(sig);
          }
        } else if (rec.type === "childList") {
          for (const node of rec.addedNodes || []) {
            if (!node || node.nodeType !== 1) continue;
            if (node.tagName === "DIALOG" && node.open && node.isConnected) newlyOpened.add(node);
            else if (typeof node.querySelectorAll === "function") {
              for (const d of node.querySelectorAll("dialog[open]")) {
                if (d.isConnected) newlyOpened.add(d);
              }
            }
          }
        }
      }
      for (const el of newlyOpened) {
        if (openDialogs.has(el)) continue;
        openDialogs.add(el);
        const sig = dialogIdentity(el);
        const stashed = sig ? detachedSnapshots.get(sig) : null;
        if (stashed && stashed.hash === location.hash && (now - stashed.at) <= DETACH_INHERIT_MS) {
          detachedSnapshots.delete(sig);
          inheritDialogSnapshot(el, stashed);
        } else {
          captureSheetSnapshot(el);
        }
      }
      observeDialogs();
    });
    observeDialogs();
    if (typeof window !== "undefined" && typeof window.addEventListener === "function") {
      window.addEventListener("hashchange", () => detachedSnapshots.clear());
    }
  }

  function schedulePostActionDiff(dlg) {
    if (!dlg || dlg.tagName !== "DIALOG" || !dlg.open) return;
    flushPendingClick(dlg);
    const rec = ensureSnapshot(dlg);
    const { values: pre } = readDialogState(dlg);
    for (const [key, val] of pre) {
      if (!rec.values.has(key)) rec.values.set(key, val);
    }
    rec.pendingClick = { pre };
    setTimeout(() => flushPendingClick(dlg), 0);
  }

  function noteUserDialogAction(e) {
    if (!e.isTrusted) return;
    const target = e.target;
    if (!target || typeof target.closest !== "function") return;
    const dlg = target.closest("dialog[open]") || (target.closest("#pick-pop") ? topOpenDialog() : null);
    if (!dlg) return;
    lastTrustedActionAt = Date.now();
    lastTrustedActionDialog = dlg;
    flushPendingClick(dlg);
    // Only refresh an untouched field's own baseline right as the user interacts
    // with that specific control (never clobbering other fields on swipe pointerdown).
    if (target.matches?.(FORM_FIELD_SELECTOR)) {
      baselineSingleFieldIfUntouched(dlg, target);
    } else {
      const pickBtn = target.closest?.("button.pick");
      const linkedSel = pickBtn?.previousElementSibling;
      if (linkedSel?.tagName === "SELECT") baselineSingleFieldIfUntouched(dlg, linkedSel);
    }
    if (e.type === "keydown" && (e.key === "Enter" || e.key === " ")) {
      if (target.closest?.("button, [role='button'], [data-d], [data-pick-tag]")) {
        schedulePostActionDiff(dlg);
      }
    }
  }

  document.addEventListener("pointerdown", noteUserDialogAction, true);
  document.addEventListener("keydown", noteUserDialogAction, true);
  document.addEventListener("focusin", (e) => {
    const target = e.target;
    if (!target || typeof target.closest !== "function") return;
    const dlg = target.closest("dialog[open]");
    if (!dlg) return;
    flushPendingClick(dlg);
    const rec = ensureSnapshot(dlg);
    // Snapshot any fields rendered dynamically after showModal(), without clobbering existing baselines.
    const { values } = readDialogState(dlg);
    for (const [key, val] of values) {
      if (!rec.values.has(key)) rec.values.set(key, val);
    }
    if (target.matches?.(FORM_FIELD_SELECTOR)) baselineSingleFieldIfUntouched(dlg, target);
  }, true);
  document.addEventListener("click", (e) => {
    const target = e.target;
    if (!target || typeof target.closest !== "function") return;
    const dlg = target.closest("dialog[open]");
    if (!dlg) return;
    if (!e.isTrusted && !sheetSnapshots.has(dlg)) return;
    if (e.isTrusted) {
      lastTrustedActionAt = Date.now();
      lastTrustedActionDialog = dlg;
    }
    schedulePostActionDiff(dlg);
  }, true);
  if (typeof window !== "undefined" && typeof window.addEventListener === "function") {
    window.addEventListener("click", (e) => {
      const target = e.target;
      const dlg = target?.closest?.("dialog[open]") || lastTrustedActionDialog;
      if (dlg?.open) flushPendingClick(dlg);
    }, false);
  }

  function onFieldEdit(e) {
    const target = e.target;
    if (!target || typeof target.closest !== "function" || !target.matches?.(FORM_FIELD_SELECTOR)) return;
    const dlg = target.closest("dialog[open]");
    if (!dlg) return;
    const recentTrusted = lastTrustedActionDialog === dlg && (Date.now() - lastTrustedActionAt) < 500;
    const hasSnap = sheetSnapshots.has(dlg);
    if (!e.isTrusted && !recentTrusted && !(hasSnap && (e.type === "input" || document.activeElement === target))) return;
    markFieldTouched(dlg, target);
  }
  document.addEventListener("input", onFieldEdit, true);
  document.addEventListener("change", onFieldEdit, true);
  document.addEventListener("close", (e) => {
    if (e.target?.tagName === "DIALOG" && !e.target.open) {
      openDialogs.delete(e.target);
      sheetSnapshots.delete(e.target);
      const sig = dialogIdentity(e.target);
      if (sig) detachedSnapshots.delete(sig);
    }
  }, true);

  function isSheetSubmitting(el) {
    if (!el || el.tagName !== "DIALOG") return false;
    return Boolean(el.querySelector('button[aria-busy="true"]'));
  }

  function hasCustomSheetGuard(el) {
    if (!el || el.tagName !== "DIALOG") return false;
    return Boolean(el.querySelector('[data-mt-dirty-note]:not([hidden]), [data-sheet-guard]'));
  }

  function hasUnsavedSheetEdits(el) {
    if (!el || el.tagName !== "DIALOG" || !el.open) return false;
    if (dialogKeepsEdits(el) || hasCustomSheetGuard(el)) return false;
    flushPendingClick(el);
    const rec = sheetSnapshots.get(el);
    if (!rec) return false;
    if (rec.hiddenDirty?.size > 0) return true;
    const saveable = hasSaveAction(el);
    const { values, textKeys } = readDialogState(el);
    for (const [key, curVal] of values) {
      if (!rec.touched.has(key)) continue;
      if (!rec.values.has(key)) continue;
      if (curVal === rec.values.get(key)) continue;
      // When save-button detection is uncertain on a future dialog, still err
      // on the side of preserving user-typed text rather than dropping it.
      if (saveable || textKeys.has(key)) return true;
    }
    return false;
  }

  function isSheetCloseGuarded(el) {
    return isSheetSubmitting(el) || hasCustomSheetGuard(el) || hasUnsavedSheetEdits(el);
  }

  globalThis.duomuSheetGuard = {
    dismissDialog,
    sheetKeepsEdits: SHEET_KEEPS_EDITS,
    captureSheetSnapshot,
    hasUnsavedSheetEdits,
    isSheetSubmitting,
    hasCustomSheetGuard,
    isSheetCloseGuarded,
  };

  function isSubmittingDialog(el, spec) {
    return Boolean(spec.isDialog && isSheetSubmitting(el));
  }

  function hasCustomCloseGuard(el, spec) {
    return Boolean(spec.isDialog && hasCustomSheetGuard(el));
  }

  function hasUnsavedFormEdits(el, spec) {
    return Boolean(spec.isDialog && hasUnsavedSheetEdits(el));
  }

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
    if (dialog) flushPendingClick(dialog);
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

    const submitting = dismiss && isSubmittingDialog(el, spec);
    const customGuard = dismiss && hasCustomCloseGuard(el, spec);
    const unsavedForm = dismiss && !customGuard && hasUnsavedFormEdits(el, spec);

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
