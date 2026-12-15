(() => {
  "use strict";

  const EDGE_RESISTANCE = 0.23, EDGE_TRAVEL = 48;
  const swipeDirection = (dx, dy) => Math.abs(dx) > 52 && Math.abs(dx) > Math.abs(dy) * 1.4 ? (dx < 0 ? 1 : -1) : 0;

  function create({ root, stage, image, button, percent, scaleLabel, narrow, singleClick = false,
    canSwipe = () => false, canGo = () => false, onSwipe, onBackdrop }) {
    let scale = 1, x = 0, y = 0;
    const ptrs = new Map();
    let gesture = null, lastTap = null, backdropTap = false;

    function imageOrigin() {
      const r = stage.getBoundingClientRect();
      return {
        x: r.left + image.offsetLeft + image.offsetWidth / 2,
        y: r.top + image.offsetTop + image.offsetHeight / 2,
      };
    }
    function clampPan() {
      if (scale <= 1.005) { scale = 1; x = 0; y = 0; return; }
      const st = stage.getBoundingClientRect();
      const bw = image.offsetWidth || 0, bh = image.offsetHeight || 0;
      const maxX = Math.max(0, (bw * scale - Math.min(bw, st.width)) / 2);
      const maxY = Math.max(0, (bh * scale - Math.min(bh, st.height)) / 2);
      x = Math.min(maxX, Math.max(-maxX, x));
      y = Math.min(maxY, Math.max(-maxY, y));
    }
    function render(immediate = false) {
      clampPan();
      const zoomed = scale > 1.005;
      root.classList.toggle("is-zoomed", zoomed);
      root.classList.toggle("no-anim", immediate);
      image.style.transform = zoomed ? `translate3d(${x.toFixed(1)}px, ${y.toFixed(1)}px, 0) scale(${scale.toFixed(3)})` : "";
      if (button) {
        button.classList.toggle("zoomed", zoomed);
        button.setAttribute("aria-pressed", String(zoomed));
        const label = zoomed ? (globalThis.DuomuI18n?.t("lb.zoomFit") ?? "缩回适屏 (1x)") : (globalThis.DuomuI18n?.t("lb.zoomIn") ?? "放大查看细节");
        button.title = label;
        button.setAttribute("aria-label", label);
      }
      if (percent) {
        percent.textContent = scaleLabel ? scaleLabel(scale) : (!zoomed ? "1x" : (Math.abs(scale - Math.round(scale)) < 0.06 ? `${Math.round(scale)}x` : `${scale.toFixed(1)}x`));
      }
    }
    function targetScale() {
      const bw = image.offsetWidth || 0, nw = image.naturalWidth || 0;
      if (bw > 0 && nw > 0 && !image.classList.contains("is-svg")) {
        const ratio = nw / bw;
        if (narrow()) return Math.max(2, Math.min(ratio > 1.2 ? ratio : 2.4, 3));
        return ratio >= 1.35 ? Math.min(ratio, 4) : 2;
      }
      return 2;
    }
    function zoomTo(nextScale, clientX, clientY, immediate = false) {
      const clamped = Math.min(6, Math.max(1, nextScale));
      if (clamped <= 1.005) {
        scale = 1; x = 0; y = 0;
        render(immediate);
        return;
      }
      const factor = clamped / scale;
      let ox = 0, oy = 0;
      if (typeof clientX === "number" && typeof clientY === "number") {
        const c = imageOrigin();
        ox = clientX - c.x;
        oy = clientY - c.y;
      }
      x = ox - (ox - x) * factor;
      y = oy - (oy - y) * factor;
      scale = clamped;
      render(immediate);
    }
    function toggleZoom(clientX, clientY) {
      if (image.hidden || button?.disabled) return;
      if (scale > 1.005) zoomTo(1);
      else zoomTo(targetScale(), clientX, clientY);
    }
    function reset(immediate = false) {
      ptrs.clear(); gesture = null; lastTap = null;
      backdropTap = false;
      root.classList.remove("is-dragging");
      zoomTo(1, undefined, undefined, immediate);
    }
    const capturePointer = (ev) => {
      try {
        stage.setPointerCapture(ev.pointerId);
        return true;
      } catch (err) {
        endPtr(ev, true);
        if (err.name !== "NotFoundError") throw err;
        return false;
      }
    };
    const startPinch = () => {
      if (gesture?.swiping) render(true);
      const [a, b] = [...ptrs.values()];
      const c = imageOrigin();
      const midX = (a.x + b.x) / 2, midY = (a.y + b.y) / 2;
      gesture = {
        kind: "pinch", moved: true,
        dist: Math.hypot(b.x - a.x, b.y - a.y) || 1,
        scale0: scale,
        ux: (midX - c.x - x) / scale,
        uy: (midY - c.y - y) / scale,
      };
      lastTap = null;
      root.classList.add("is-dragging");
    };
    stage.addEventListener("pointerdown", (ev) => {
      backdropTap = false;
      if (ev.button !== 0 && ev.pointerType === "mouse") return;
      ptrs.set(ev.pointerId, { x: ev.clientX, y: ev.clientY });
      if (ptrs.size === 2) { startPinch(); return; }
      if (ptrs.size > 2) return;
      gesture = {
        kind: "single", pointerId: ev.pointerId, pointerType: ev.pointerType,
        startX: ev.clientX, startY: ev.clientY,
        panX0: x, panY0: y, zoomed0: scale > 1.005,
        target: ev.target, moved: false, swiping: false,
      };
      if (gesture.zoomed0 && ev.target === image) capturePointer(ev);
    });
    stage.addEventListener("pointermove", (ev) => {
      if (!ptrs.has(ev.pointerId)) return;
      ptrs.set(ev.pointerId, { x: ev.clientX, y: ev.clientY });
      if (ptrs.size === 2 && gesture?.kind === "pinch" && !image.hidden) {
        const [a, b] = [...ptrs.values()];
        const dist = Math.hypot(b.x - a.x, b.y - a.y) || 1;
        const midX = (a.x + b.x) / 2, midY = (a.y + b.y) / 2;
        const nextScale = Math.min(6, Math.max(1, gesture.scale0 * (dist / gesture.dist)));
        if (nextScale <= 1.005) {
          scale = 1; x = 0; y = 0;
        } else {
          const c = imageOrigin();
          scale = nextScale;
          x = (midX - c.x) - gesture.ux * scale;
          y = (midY - c.y) - gesture.uy * scale;
        }
        render(true);
        return;
      }
      if (!gesture || gesture.kind !== "single" || gesture.pointerId !== ev.pointerId) return;
      const dx = ev.clientX - gesture.startX, dy = ev.clientY - gesture.startY;
      if (!gesture.moved && Math.hypot(dx, dy) > 5) {
        gesture.moved = true;
        lastTap = null;
        if (gesture.zoomed0) {
          root.classList.add("is-dragging");
        } else if (canSwipe() && Math.abs(dx) > Math.abs(dy)) {
          if (!capturePointer(ev)) return;
          gesture.swiping = true;
          root.classList.add("no-anim");
        }
      }
      if (!gesture.moved) return;
      if (gesture.zoomed0) {
        x = gesture.panX0 + dx;
        y = gesture.panY0 + dy;
        render(true);
      } else if (gesture.swiping && !window.matchMedia("(prefers-reduced-motion: reduce)").matches) {
        const offset = canGo(dx < 0 ? 1 : -1)
          ? dx : Math.sign(dx) * Math.min(Math.abs(dx) * EDGE_RESISTANCE, EDGE_TRAVEL);
        image.style.transform = `translate3d(${offset.toFixed(1)}px, 0, 0)`;
      }
    });
    const endPtr = (ev, cancelled = false) => {
      ptrs.delete(ev.pointerId);
      if (ptrs.size === 0) root.classList.remove("is-dragging");
      if (!gesture) return;
      if (cancelled) {
        if (!ptrs.size) {
          gesture = null;
          render(false);
        }
        return;
      }
      if (gesture.kind === "pinch") {
        if (ptrs.size === 1 && scale > 1.005) {
          const [[id, p]] = [...ptrs.entries()];
          gesture = {
            kind: "single", pointerId: id, pointerType: ev.pointerType,
            startX: p.x, startY: p.y, panX0: x, panY0: y, zoomed0: true,
            target: image, moved: true, swiping: false,
          };
        } else if (ptrs.size === 0) {
          gesture = null;
        }
        return;
      }
      if (gesture.kind === "single" && gesture.pointerId === ev.pointerId) {
        const g = gesture;
        gesture = null;
        const dx = ev.clientX - g.startX, dy = ev.clientY - g.startY;
        if (!g.moved) {
          if (g.target === image && !image.hidden) {
            if (singleClick && g.pointerType === "mouse") {
              toggleZoom(ev.clientX, ev.clientY);
            } else {
              const now = performance.now();
              if (lastTap && now - lastTap.t < 320 && Math.hypot(ev.clientX - lastTap.x, ev.clientY - lastTap.y) < 36) {
                lastTap = null;
                toggleZoom(ev.clientX, ev.clientY);
              } else {
                lastTap = { t: now, x: ev.clientX, y: ev.clientY };
              }
            }
          } else if (g.target === stage && ev.target === stage) {
            lastTap = null;
            backdropTap = true;
          }
        } else if (g.swiping) {
          const direction = swipeDirection(dx, dy);
          if (direction && canGo(direction)) onSwipe(direction);
          else render(false);
        }
      }
    };
    stage.addEventListener("pointerup", (ev) => endPtr(ev, false));
    if (onBackdrop) stage.addEventListener("click", (ev) => {
      if (!backdropTap || ev.target !== stage) return;
      // Keep the modal in place until the touch's synthesized click arrives.
      backdropTap = false;
      ev.stopPropagation();
      onBackdrop();
    });
    stage.addEventListener("pointercancel", (ev) => endPtr(ev, true));
    stage.addEventListener("lostpointercapture", (ev) => {
      // A touch starts captured by the image. Ignore the loss when the stage takes over.
      if (ev.target === stage && ptrs.has(ev.pointerId)) endPtr(ev, true);
    });

    function key(ev) {
      if (ev.key === "+" || ev.key === "=") { ev.preventDefault(); if (!image.hidden) zoomTo(scale * 1.35); }
      else if (ev.key === "-") { ev.preventDefault(); if (!image.hidden) zoomTo(scale / 1.35); }
      else if (ev.key === "0") { ev.preventDefault(); zoomTo(1); }
    }
    function wheel(ev, dy) {
      if (!dy) return;
      const factor = Math.exp(-dy * (ev.ctrlKey ? 0.008 : 0.0022));
      zoomTo(scale * factor, ev.clientX, ev.clientY, true);
    }
    button?.addEventListener("click", () => toggleZoom());
    return { get scale() { return scale; }, reset, render, key, wheel, zoomTo };
  }

  window.duomuImageZoom = { create };
})();
