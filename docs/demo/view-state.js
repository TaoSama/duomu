/* Preserves child scroll offsets and keyboard focus across innerHTML redraws. */
(() => {
  "use strict";

  function attrSelector(el, attrs) {
    if (!el || !attrs) return "";
    for (const item of attrs) {
      if (typeof item === "function") {
        const sel = item(el);
        if (sel) return sel;
        continue;
      }
      if (Array.isArray(item)) {
        if (item.every((a) => el.hasAttribute?.(a))) {
          return item.map((a) => `[${a}="${CSS.escape(el.getAttribute(a) || "")}"]`).join("");
        }
        continue;
      }
      if (item === "#id") {
        if (el.id) return `#${CSS.escape(el.id)}`;
        continue;
      }
      if (el.hasAttribute?.(item)) {
        return `[${item}="${CSS.escape(el.getAttribute(item) || "")}"]`;
      }
    }
    return "";
  }

  function captureFocus(root, attrs) {
    const active = typeof document !== "undefined" ? document.activeElement : null;
    if (!active || !root || !root.contains?.(active)) return "";
    return attrSelector(active, attrs);
  }

  function captureViewState(root, opts = {}) {
    const scrolls = [];
    if (opts.scroll && root) {
      for (const sel of opts.scroll) {
        const el = typeof sel === "string" ? root.querySelector?.(sel) : sel;
        if (el) scrolls.push([sel, el.scrollTop || 0, el.scrollLeft || 0]);
      }
    }
    const active = typeof document !== "undefined" ? document.activeElement : null;
    const inRoot = !!(active && root && root.contains?.(active));
    const focusSel = inRoot && opts.focusAttrs ? attrSelector(active, opts.focusAttrs) : "";
    const selection = inRoot && opts.preserveSelection && typeof active.selectionStart === "number"
      ? [active.selectionStart, active.selectionEnd, active.selectionDirection]
      : null;
    return (nextRoot = root) => {
      if (!nextRoot) return;
      for (const [sel, top, left] of scrolls) {
        const el = typeof sel === "string" ? nextRoot.querySelector?.(sel) : sel;
        if (!el) continue;
        if (top) el.scrollTop = top;
        if (left) el.scrollLeft = left;
      }
      if (focusSel) {
        const target = nextRoot.querySelector?.(focusSel);
        target?.focus?.({ preventScroll: true });
        if (selection && target?.setSelectionRange) {
          try { target.setSelectionRange(...selection); } catch {}
        }
      }
    };
  }

  function keepViewState(root, opts, render) {
    const restore = captureViewState(root, opts);
    render();
    restore();
  }

  globalThis.collieViewState = { captureFocus, captureViewState, keepViewState };
})();
