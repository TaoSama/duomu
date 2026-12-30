(() => {
  "use strict";

  const MARGIN = 8;
  const GAP = 8;

  function computePosition(anchorRect, tipRect, viewport, { margin = MARGIN, gap = GAP } = {}) {
    const vw = Math.max(0, Number(viewport?.width) || 0);
    const vh = Math.max(0, Number(viewport?.height) || 0);
    const tipW = Math.max(0, Number(tipRect?.width) || 0);
    const tipH = Math.max(0, Number(tipRect?.height) || 0);
    const idealLeft = anchorRect.left + anchorRect.width / 2 - tipW / 2;
    const maxLeft = Math.max(margin, vw - tipW - margin);
    const left = Math.round(Math.max(margin, Math.min(idealLeft, maxLeft)));
    const aboveTop = anchorRect.top - tipH - gap;
    const belowTop = anchorRect.bottom + gap;
    const maxTop = Math.max(margin, vh - tipH - margin);
    let top;
    let placement;
    if (aboveTop >= margin) {
      top = Math.round(Math.min(aboveTop, maxTop));
      placement = "top";
    } else if (belowTop + tipH <= vh - margin) {
      top = Math.round(Math.max(margin, belowTop));
      placement = "bottom";
    } else {
      top = Math.round(Math.max(margin, Math.min(belowTop, maxTop)));
      placement = "bottom";
    }
    return { left, top, placement };
  }

  function tipText(el) {
    if (!el || el.disabled || el.getAttribute?.("aria-disabled") === "true" || el.getAttribute?.("aria-busy") === "true" || el.classList?.contains?.("done")) return "";
    if (el.hasAttribute?.("data-tip-icon-only")) {
      const hasVisibleText = Array.from(el.querySelectorAll?.("span") || [])
        .some((span) => span.textContent?.trim() && span.getClientRects?.().length > 0);
      if (hasVisibleText) return "";
    }
    return String(el.dataset?.tip || el.getAttribute?.("aria-label") || "").trim();
  }

  const isTouchOnly = () => typeof matchMedia === "function" && matchMedia("(hover: none) and (pointer: coarse)").matches;

  let tipEl = null;
  let strongEl = null;
  let activeAnchor = null;
  let activeSource = "";
  let dismissedAnchor = null;
  let dismissedAtPoint = null;
  let dismissedText = "";
  let lastMousePoint = null;
  let lastPointerTouch = false;
  let suppressFocus = false;
  let observer = null;

  function pointOf(ev) {
    if (typeof ev?.clientX !== "number" || typeof ev?.clientY !== "number") return null;
    return { x: ev.clientX, y: ev.clientY };
  }

  function samePoint(ev, pt) {
    if (!pt || typeof ev?.clientX !== "number" || typeof ev?.clientY !== "number") return false;
    return Math.hypot(ev.clientX - pt.x, ev.clientY - pt.y) <= 2;
  }

  function isGone(el) {
    if (!el || !el.isConnected) return true;
    return typeof el.getClientRects === "function" && el.getClientRects().length === 0;
  }

  // A redraw can put the same button back under the pointer as a new element.
  function replacesDismissed(anchor) {
    if (!dismissedAtPoint || !dismissedAnchor || !isGone(dismissedAnchor)) return false;
    if (tipText(anchor) !== dismissedText) return false;
    const r = anchor.getBoundingClientRect();
    return dismissedAtPoint.x >= r.left && dismissedAtPoint.x <= r.right && dismissedAtPoint.y >= r.top && dismissedAtPoint.y <= r.bottom;
  }

  function clearDismissed() {
    dismissedAnchor = null;
    dismissedAtPoint = null;
    dismissedText = "";
  }

  function findModalDialog(anchor) {
    if (!anchor?.closest) return null;
    try {
      const modal = anchor.closest("dialog:modal");
      if (modal) return modal;
    } catch {}
    return anchor.closest("dialog[open]");
  }

  function mountTip(tip, host) {
    if (!tip || !host || tip.parentNode === host) return;
    closePopover(tip);
    host.append(tip);
  }

  function openPopover(tip, promote = false) {
    if (typeof tip?.showPopover !== "function") return false;
    try {
      if (!tip.hasAttribute?.("popover")) tip.setAttribute("popover", "manual");
      const isOpen = !!tip.matches?.(":popover-open");
      if (isOpen && promote) tip.hidePopover();
      if (!isOpen || promote) tip.showPopover();
      return typeof tip.matches === "function" ? !!tip.matches(":popover-open") : true;
    } catch {
      return false;
    }
  }

  function closePopover(tip) {
    if (typeof tip?.hidePopover !== "function") return;
    try {
      if (tip.matches?.(":popover-open")) tip.hidePopover();
    } catch {}
  }

  function ensureTip() {
    if (tipEl && tipEl.isConnected) return tipEl;
    if (typeof document === "undefined" || !document.body) return null;
    tipEl = document.getElementById("icon-hover-tip");
    if (!tipEl) {
      tipEl = document.createElement("div");
      tipEl.id = "icon-hover-tip";
      tipEl.className = "nav-badge-tip icon-hover-tip";
      tipEl.setAttribute("role", "tooltip");
      if (typeof tipEl.showPopover === "function") tipEl.setAttribute("popover", "manual");
      tipEl.hidden = true;
      strongEl = document.createElement("strong");
      tipEl.append(strongEl);
      document.body.append(tipEl);
    } else {
      if (typeof tipEl.showPopover === "function" && !tipEl.hasAttribute?.("popover")) {
        tipEl.setAttribute("popover", "manual");
      }
      strongEl = tipEl.querySelector("strong") || tipEl.appendChild(document.createElement("strong"));
    }
    document.body.classList?.add("icon-tips");
    return tipEl;
  }

  function hide() {
    if (observer) {
      observer.disconnect();
      observer = null;
    }
    activeAnchor = null;
    activeSource = "";
    if (tipEl) {
      closePopover(tipEl);
      tipEl.hidden = true;
      tipEl.removeAttribute("data-placement");
      if (typeof document !== "undefined" && document.body && tipEl.parentNode && tipEl.parentNode !== document.body) {
        document.body.append(tipEl);
      }
    }
  }

  function positionFor(anchor, promote = false) {
    const tip = ensureTip();
    if (!tip || !anchor || !anchor.isConnected) return hide();
    const text = tipText(anchor);
    if (!text) return hide();
    const anchorRect = anchor.getBoundingClientRect();
    if (!anchorRect || (anchorRect.width === 0 && anchorRect.height === 0)) return hide();
    if (strongEl.textContent !== text) strongEl.textContent = text;
    if (typeof tip.showPopover === "function" && typeof document !== "undefined" && document.body) {
      mountTip(tip, document.body);
    }
    tip.style.left = "0px";
    tip.style.top = "0px";
    tip.hidden = false;
    const popoverOpen = openPopover(tip, promote);
    if (!popoverOpen) {
      const fallbackHost = findModalDialog(anchor) || (typeof document !== "undefined" ? document.body : null);
      if (fallbackHost) mountTip(tip, fallbackHost);
    }
    const tipRect = tip.getBoundingClientRect();
    const vw = document.documentElement?.clientWidth || window.innerWidth || 0;
    const vh = document.documentElement?.clientHeight || window.innerHeight || 0;
    const pos = computePosition(anchorRect, tipRect, { width: vw, height: vh });
    tip.style.left = `${pos.left}px`;
    tip.style.top = `${pos.top}px`;
    tip.dataset.placement = pos.placement;
  }

  // The anchor left the page. Carry on with the button now under the pointer if
  // a redraw put the same one back, else the tooltip has nothing to point at.
  function followReplacement() {
    const pt = activeSource === "hover" ? lastMousePoint : null;
    const next = pt && document.elementFromPoint(pt.x, pt.y)?.closest("[data-tip]");
    if (next && tipText(next) === strongEl.textContent) show(next, "hover");
    else hide();
  }

  function watchAnchor(anchor) {
    if (observer) observer.disconnect();
    if (typeof MutationObserver !== "function" || !anchor) return;
    observer = new MutationObserver((records) => {
      if (activeAnchor !== anchor) return;
      if (!anchor.isConnected) return followReplacement();
      if (records.some((record) => record.type === "attributes")) positionFor(anchor);
    });
    // Its own attributes, and the page's tree: the anchor may be removed with any ancestor.
    observer.observe(anchor, {
      attributes: true,
      attributeFilter: ["data-tip", "aria-label", "disabled", "aria-disabled", "aria-busy", "class"],
    });
    observer.observe(document.body, { childList: true, subtree: true });
  }

  function show(anchor, source = "hover") {
    if (!anchor || isTouchOnly()) return hide();
    if (source === "focus" && lastPointerTouch) return hide();
    if (!tipText(anchor)) return hide();
    const changed = activeAnchor !== anchor;
    activeAnchor = anchor;
    activeSource = source;
    positionFor(anchor, changed);
    if (activeAnchor === anchor && changed) watchAnchor(anchor);
  }

  function sync() {
    if (!activeAnchor) return;
    if (!activeAnchor.isConnected || isTouchOnly()) return hide();
    positionFor(activeAnchor);
  }

  if (typeof document !== "undefined") {
    document.addEventListener("pointerover", (ev) => {
      if (ev.pointerType && ev.pointerType !== "mouse") return;
      lastPointerTouch = false;
      const pt = pointOf(ev);
      if (pt) lastMousePoint = pt;
      const anchor = ev.target?.closest?.("[data-tip]");
      if (!anchor) {
        if (dismissedAnchor && (isGone(dismissedAnchor) ? !samePoint(ev, dismissedAtPoint) : !dismissedAnchor.contains?.(ev.target))) {
          clearDismissed();
        }
        return;
      }
      if (anchor === dismissedAnchor) return;
      if (dismissedAnchor && isGone(dismissedAnchor) && (samePoint(ev, dismissedAtPoint) || replacesDismissed(anchor))) {
        dismissedAnchor = anchor;
        return;
      }
      const from = ev.relatedTarget?.closest?.("[data-tip]");
      if (anchor === activeAnchor && activeSource === "hover") {
        positionFor(anchor);
        return;
      }
      if (from === anchor) return;
      clearDismissed();
      show(anchor, "hover");
    });

    document.addEventListener("pointermove", (ev) => {
      if (ev.pointerType && ev.pointerType !== "mouse") return;
      const pt = pointOf(ev);
      if (pt) lastMousePoint = pt;
      if (!dismissedAnchor) return;
      if (!isGone(dismissedAnchor)) {
        if (dismissedAnchor.contains?.(ev.target)) {
          if (pt) dismissedAtPoint = pt;
        } else {
          clearDismissed();
        }
      } else if (dismissedAtPoint && !samePoint(ev, dismissedAtPoint)) {
        clearDismissed();
      }
    }, { passive: true });

    document.addEventListener("pointerout", (ev) => {
      const left = ev.target?.closest?.("[data-tip]");
      const related = ev.relatedTarget;
      if (left && left === dismissedAnchor && (!related || !left.contains?.(related))) {
        const goneSameSpot = isGone(left) && dismissedAtPoint && (!related || samePoint(ev, dismissedAtPoint));
        if (!goneSameSpot) clearDismissed();
      }
      if (!activeAnchor || activeSource !== "hover") return;
      if (related && activeAnchor.contains?.(related)) return;
      if (left === activeAnchor || isGone(activeAnchor)) hide();
    });

    document.addEventListener("pointerdown", (ev) => {
      lastPointerTouch = ev.pointerType === "touch";
      suppressFocus = true;
      const target = activeAnchor || ev.target?.closest?.("[data-tip]");
      if (target) {
        dismissedAnchor = target;
        dismissedText = tipText(target);
        dismissedAtPoint = !lastPointerTouch ? (pointOf(ev) || lastMousePoint) : null;
      }
      if (activeAnchor) hide();
    }, true);

    document.addEventListener("click", (ev) => {
      const target = activeAnchor || ev.target?.closest?.("[data-tip]");
      if (target) {
        dismissedAnchor = target;
        dismissedText = tipText(target);
        if (ev.detail > 0) dismissedAtPoint = pointOf(ev) || dismissedAtPoint || lastMousePoint;
      }
      if (activeAnchor) hide();
    }, true);

    document.addEventListener("focusin", (ev) => {
      if (isTouchOnly() || lastPointerTouch || suppressFocus) return;
      const anchor = ev.target?.closest?.("[data-tip]");
      if (!anchor) return;
      let focusVisible = false;
      try { focusVisible = anchor.matches(":focus-visible"); } catch {}
      if (!focusVisible) return;
      clearDismissed();
      show(anchor, "focus");
    });

    document.addEventListener("focusout", (ev) => {
      const left = ev.target?.closest?.("[data-tip]");
      if (left && left === dismissedAnchor && !dismissedAtPoint && (!ev.relatedTarget || !left.contains?.(ev.relatedTarget))) {
        clearDismissed();
      }
      if (!activeAnchor || activeSource !== "focus") return;
      if (ev.relatedTarget && activeAnchor.contains?.(ev.relatedTarget)) return;
      hide();
    });

    document.addEventListener("keydown", (ev) => {
      if (ev.key === "Escape") {
        suppressFocus = true;
        if (activeAnchor) {
          dismissedAnchor = activeAnchor;
          dismissedText = tipText(activeAnchor);
          dismissedAtPoint = activeSource === "hover" ? lastMousePoint : null;
        }
        hide();
      }
      if (ev.key === "Tab" || ev.key?.startsWith?.("Arrow")) {
        lastPointerTouch = false;
        suppressFocus = false;
        clearDismissed();
      }
    }, true);

    document.addEventListener("scroll", (ev) => {
      if (!activeAnchor) return;
      const scroller = ev.target;
      if (scroller === document || scroller === document.documentElement || scroller === document.body || scroller?.contains?.(activeAnchor)) {
        hide();
      }
    }, { capture: true, passive: true });

    document.addEventListener("close", (ev) => {
      if (ev.target === tipEl) return;
      if ((tipEl && ev.target?.contains?.(tipEl)) || (activeAnchor && (isGone(activeAnchor) || ev.target?.contains?.(activeAnchor)))) hide();
    }, true);

    document.addEventListener("toggle", (ev) => {
      if (!activeAnchor || ev.target === tipEl) return;
      if (ev.newState === "closed" && (!activeAnchor.isConnected || ev.target?.contains?.(activeAnchor))) hide();
    }, true);

    document.addEventListener("visibilitychange", () => {
      if (document.hidden && activeAnchor) hide();
    });
  }

  if (typeof window !== "undefined") {
    window.addEventListener("resize", () => { if (activeAnchor) hide(); });
    window.addEventListener("blur", () => { if (activeAnchor) hide(); });
    window.addEventListener("hashchange", () => { if (activeAnchor) hide(); });
    window.duomuIconTooltip = { computePosition, tipText, show, hide, sync };
  }
})();
