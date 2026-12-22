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
    if (!el || el.disabled || el.getAttribute?.("aria-busy") === "true" || el.classList?.contains?.("done")) return "";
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
  let lastPointerTouch = false;
  let observer = null;

  function ensureTip() {
    if (tipEl && tipEl.isConnected) return tipEl;
    if (typeof document === "undefined" || !document.body) return null;
    tipEl = document.getElementById("icon-hover-tip");
    if (!tipEl) {
      tipEl = document.createElement("div");
      tipEl.id = "icon-hover-tip";
      tipEl.className = "nav-badge-tip icon-hover-tip";
      tipEl.setAttribute("role", "tooltip");
      tipEl.hidden = true;
      strongEl = document.createElement("strong");
      tipEl.append(strongEl);
      document.body.append(tipEl);
    } else {
      strongEl = tipEl.querySelector("strong") || tipEl.appendChild(document.createElement("strong"));
    }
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
      tipEl.hidden = true;
      tipEl.removeAttribute("data-placement");
    }
  }

  function positionFor(anchor) {
    const tip = ensureTip();
    if (!tip || !anchor || !anchor.isConnected) return hide();
    const text = tipText(anchor);
    if (!text) return hide();
    const anchorRect = anchor.getBoundingClientRect();
    if (!anchorRect || (anchorRect.width === 0 && anchorRect.height === 0)) return hide();
    if (strongEl.textContent !== text) strongEl.textContent = text;
    tip.style.left = "0px";
    tip.style.top = "0px";
    tip.hidden = false;
    const tipRect = tip.getBoundingClientRect();
    const vw = document.documentElement?.clientWidth || window.innerWidth || 0;
    const vh = document.documentElement?.clientHeight || window.innerHeight || 0;
    const pos = computePosition(anchorRect, tipRect, { width: vw, height: vh });
    tip.style.left = `${pos.left}px`;
    tip.style.top = `${pos.top}px`;
    tip.dataset.placement = pos.placement;
  }

  function watchAnchor(anchor) {
    if (observer) observer.disconnect();
    if (typeof MutationObserver !== "function" || !anchor) return;
    observer = new MutationObserver(() => {
      if (activeAnchor !== anchor) return;
      if (!anchor.isConnected) return hide();
      positionFor(anchor);
    });
    observer.observe(anchor, {
      attributes: true,
      attributeFilter: ["data-tip", "aria-label", "disabled", "aria-busy", "class"],
    });
  }

  function show(anchor, source = "hover") {
    if (!anchor || isTouchOnly()) return hide();
    if (source === "focus" && lastPointerTouch) return hide();
    if (!tipText(anchor)) return hide();
    const changed = activeAnchor !== anchor;
    activeAnchor = anchor;
    activeSource = source;
    positionFor(anchor);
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
      const anchor = ev.target?.closest?.("[data-tip]");
      if (!anchor) return;
      if (anchor === dismissedAnchor) return;
      const from = ev.relatedTarget?.closest?.("[data-tip]");
      if (anchor === activeAnchor && activeSource === "hover") {
        positionFor(anchor);
        return;
      }
      if (from === anchor) return;
      dismissedAnchor = null;
      show(anchor, "hover");
    });

    document.addEventListener("pointerout", (ev) => {
      const left = ev.target?.closest?.("[data-tip]");
      const related = ev.relatedTarget;
      if (left && left === dismissedAnchor && (!related || !left.contains(related))) {
        dismissedAnchor = null;
      }
      if (!activeAnchor || activeSource !== "hover") return;
      if (related && activeAnchor.contains(related)) return;
      if (left === activeAnchor || !activeAnchor.isConnected) hide();
    });

    document.addEventListener("pointerdown", (ev) => {
      lastPointerTouch = ev.pointerType === "touch";
      dismissedAnchor = activeAnchor || ev.target?.closest?.("[data-tip]") || dismissedAnchor;
      if (activeAnchor) hide();
    }, true);

    document.addEventListener("click", (ev) => {
      dismissedAnchor = activeAnchor || ev.target?.closest?.("[data-tip]") || dismissedAnchor;
      if (activeAnchor) hide();
    }, true);

    document.addEventListener("focusin", (ev) => {
      if (isTouchOnly() || lastPointerTouch) return;
      const anchor = ev.target?.closest?.("[data-tip]");
      if (!anchor) return;
      let focusVisible = false;
      try { focusVisible = anchor.matches(":focus-visible"); } catch {}
      if (!focusVisible) return;
      dismissedAnchor = null;
      show(anchor, "focus");
    });

    document.addEventListener("focusout", (ev) => {
      const left = ev.target?.closest?.("[data-tip]");
      if (left && left === dismissedAnchor && (!ev.relatedTarget || !left.contains(ev.relatedTarget))) {
        dismissedAnchor = null;
      }
      if (!activeAnchor || activeSource !== "focus") return;
      if (ev.relatedTarget && activeAnchor.contains(ev.relatedTarget)) return;
      hide();
    });

    document.addEventListener("keydown", (ev) => {
      if (ev.key === "Escape") {
        if (activeAnchor) dismissedAnchor = activeAnchor;
        hide();
      }
      if (ev.key === "Tab") {
        lastPointerTouch = false;
        dismissedAnchor = null;
      }
    }, true);

    document.addEventListener("scroll", () => {
      if (activeAnchor) hide();
    }, { capture: true, passive: true });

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
