// Shared fold/collapse behavior for long inline-expanding lists across desktop
// and mobile: column-aware sticky-bottom collapse bars, sight-preserving
// collapse alignment, and median scroll-anchor preservation across refreshes.
(() => {
  "use strict";

  const attached = new WeakMap();
  const activeControllers = new Set();
  let globalResizeBound = false;
  const DEFAULT_TOGGLE_SELECTOR = '[data-list-fold-toggle][aria-expanded="true"], [data-list-fold-toggle][data-list-fold-open="1"]';
  const DEFAULT_CONTAINER_SELECTOR = "[data-list-fold-container]";
  const DEFAULT_SCOPE_SELECTOR = "[data-list-fold-scope]";
  const DEFAULT_MIN_SCROLLER_HEIGHT = 120;
  const HORIZONTAL_OVERLAP_PX = 8;

  function isDetached(ctrl) {
    return Boolean(ctrl?.wasConnected && ctrl.scroller && ctrl.scroller.isConnected === false);
  }

  function pruneDetached() {
    for (const ctrl of [...activeControllers]) {
      if (isDetached(ctrl)) ctrl.disconnect();
    }
  }

  function onGlobalResize() {
    pruneDetached();
    for (const ctrl of [...activeControllers]) {
      if (isDetached(ctrl)) {
        ctrl.disconnect();
        continue;
      }
      ctrl.sync();
      ctrl.schedule();
    }
  }

  function ensureGlobalResize() {
    if (globalResizeBound || !activeControllers.size || typeof window === "undefined") return;
    globalResizeBound = true;
    window.addEventListener("resize", onGlobalResize);
    window.visualViewport?.addEventListener?.("resize", onGlobalResize);
  }

  function releaseGlobalResize() {
    if (!globalResizeBound || activeControllers.size || typeof window === "undefined") return;
    globalResizeBound = false;
    window.removeEventListener("resize", onGlobalResize);
    window.visualViewport?.removeEventListener?.("resize", onGlobalResize);
  }

  function isShortViewport(scroller, sr, minScrollerHeight = DEFAULT_MIN_SCROLLER_HEIGHT) {
    const vvH = typeof window !== "undefined" ? window.visualViewport?.height : undefined;
    const winH = typeof window !== "undefined" ? window.innerHeight : undefined;
    const mediaShort = typeof window !== "undefined" && typeof window.matchMedia === "function"
      && window.matchMedia("(max-height: 500px)").matches;
    if (mediaShort) return true;
    if (Number.isFinite(vvH) && vvH > 0 && vvH <= 500) return true;
    if (Number.isFinite(winH) && winH > 0 && winH <= 500) return true;
    if (!sr || !Number.isFinite(sr.height) || sr.height <= minScrollerHeight) return true;
    return false;
  }

  function findScroller(el) {
    if (!el || typeof getComputedStyle !== "function") return null;
    for (let node = el; node && node !== document.documentElement; node = node.parentElement) {
      const style = getComputedStyle(node);
      const oy = style?.overflowY || "";
      if ((oy === "auto" || oy === "scroll" || oy === "overlay") && node.clientHeight > 0) {
        return node;
      }
    }
    return null;
  }

  function horizOverlap(a, b) {
    if (!Number.isFinite(a.left) || !Number.isFinite(a.right) || !Number.isFinite(b.left) || !Number.isFinite(b.right)) {
      return true;
    }
    return Math.min(a.right, b.right) - Math.max(a.left, b.left) > HORIZONTAL_OVERLAP_PX;
  }

  // Pick sticky winners independently per horizontal column: non-overlapping
  // side-by-side columns can each stick their own collapse bar, while
  // vertically stacked groups in the same column allow at most one stuck bar.
  function pickColumnWinners(stuckCandidates) {
    if (!stuckCandidates.length) return new Set();
    const ordered = [...stuckCandidates].sort((a, b) => b.visibleOverlap - a.visibleOverlap);
    const winners = [];
    for (const candidate of ordered) {
      if (winners.some((winner) => horizOverlap(candidate, winner))) continue;
      winners.push(candidate);
    }
    return new Set(winners);
  }

  function syncStuckHost(scroller, stuckHeight) {
    if (!scroller) return;
    const h = Number.isFinite(stuckHeight) && stuckHeight > 0 ? Math.ceil(stuckHeight) : 0;
    const nextSibling = scroller.nextElementSibling;
    const liftTarget = nextSibling && (nextSibling.classList?.contains?.("session-jump-anchor") || nextSibling.id === "super-composer")
      ? nextSibling
      : null;
    if (h > 0) {
      if (scroller.dataset) scroller.dataset.listFoldStuck = "1";
      scroller.style?.setProperty?.("--list-fold-stuck-h", `${h}px`);
      liftTarget?.style?.setProperty?.("--list-fold-stuck-h", `${h}px`);
    } else {
      if (scroller.dataset) delete scroller.dataset.listFoldStuck;
      scroller.style?.removeProperty?.("--list-fold-stuck-h");
      liftTarget?.style?.removeProperty?.("--list-fold-stuck-h");
    }
  }

  function clearSticky(scroller, toggleSelector) {
    if (!scroller || typeof scroller.querySelectorAll !== "function") return;
    const seen = new Set();
    for (const el of scroller.querySelectorAll("[data-list-fold-toggle], [data-list-fold-sticky]")) {
      seen.add(el);
      el.classList.remove("is-sticky");
      el.classList.remove("is-stuck");
    }
    if (toggleSelector && toggleSelector !== DEFAULT_TOGGLE_SELECTOR) {
      for (const el of scroller.querySelectorAll(toggleSelector)) {
        if (seen.has(el)) continue;
        el.classList.remove("is-sticky");
        el.classList.remove("is-stuck");
      }
    }
    syncStuckHost(scroller, 0);
  }

  function isHiddenInDOM(el, scroller) {
    if (!el) return true;
    for (let node = el; node && node !== scroller; node = node.parentElement) {
      if (node.hidden) return true;
      if (node.tagName === "DETAILS" && !node.open) {
        const directSummary = node.querySelector(":scope > summary");
        if (!directSummary || !directSummary.contains(el)) return true;
      }
    }
    return false;
  }

  function syncSticky(scroller, opts = {}) {
    if (!scroller || typeof scroller.getBoundingClientRect !== "function") return;
    const toggleSelector = opts.toggleSelector || DEFAULT_TOGGLE_SELECTOR;
    const containerSelector = opts.containerSelector || DEFAULT_CONTAINER_SELECTOR;
    const scopeSelector = opts.scopeSelector || DEFAULT_SCOPE_SELECTOR;
    const minScrollerHeight = Number.isFinite(opts.minScrollerHeight) ? opts.minScrollerHeight : DEFAULT_MIN_SCROLLER_HEIGHT;

    const toggles = [...scroller.querySelectorAll(toggleSelector)];
    const activeStickyEls = new Set();
    const sr = scroller.getBoundingClientRect();

    if (!toggles.length || isShortViewport(scroller, sr, minScrollerHeight)) {
      clearSticky(scroller, toggleSelector);
      return;
    }

    if (typeof getComputedStyle === "function" && scroller.style?.setProperty) {
      const padB = parseFloat(getComputedStyle(scroller).paddingBottom) || 0;
      const nextBottom = padB > 0 ? `${-padB}px` : "0px";
      if (scroller._listFoldBottom !== nextBottom) {
        scroller._listFoldBottom = nextBottom;
        scroller.style.setProperty("--list-fold-bottom", nextBottom);
      }
    }

    const candidates = [];
    for (const btn of toggles) {
      const stickyEl = btn.closest?.("[data-list-fold-sticky]") || btn;
      activeStickyEls.add(stickyEl);
      if (isHiddenInDOM(btn, scroller)) {
        stickyEl.classList.remove("is-sticky");
        stickyEl.classList.remove("is-stuck");
        continue;
      }
      const container = btn.closest?.(containerSelector) || stickyEl.parentElement;
      const scope = btn.closest?.(scopeSelector) || container;
      if (!container || !scope || typeof container.getBoundingClientRect !== "function") {
        stickyEl.classList.remove("is-sticky");
        stickyEl.classList.remove("is-stuck");
        continue;
      }
      const cr = container.getBoundingClientRect();
      const gr = scope.getBoundingClientRect();
      const br = stickyEl.getBoundingClientRect();
      if (!cr || !gr || cr.width <= 0 || cr.height <= 0 || gr.height <= 0) {
        stickyEl.classList.remove("is-sticky");
        stickyEl.classList.remove("is-stuck");
        continue;
      }
      const btnH = br && br.height > 0 ? br.height : 44;
      const tall = gr.height > sr.height;
      const wouldStick = tall && cr.top < sr.bottom - btnH && cr.bottom > sr.bottom + 1;
      const visibleOverlap = Math.max(0, Math.min(cr.bottom, sr.bottom) - Math.max(cr.top, sr.top));
      candidates.push({
        btn,
        stickyEl,
        btnH,
        tall,
        wouldStick,
        visibleOverlap,
        left: cr.left,
        right: cr.right,
      });
    }

    // Remove stale sticky classes from collapsed/inactive fold controls inside this scroller.
    for (const el of scroller.querySelectorAll("[data-list-fold-toggle].is-sticky, [data-list-fold-toggle].is-stuck, [data-list-fold-sticky].is-sticky, [data-list-fold-sticky].is-stuck")) {
      if (activeStickyEls.has(el)) continue;
      el.classList.remove("is-sticky");
      el.classList.remove("is-stuck");
    }

    const winners = pickColumnWinners(candidates.filter((c) => c.wouldStick));
    let maxStuckH = 0;
    for (const c of candidates) {
      const conflictsWithWinner = c.wouldStick && !winners.has(c);
      const enableSticky = c.tall && !conflictsWithWinner;
      const isStuck = enableSticky && winners.has(c);
      c.stickyEl.classList.toggle("is-sticky", enableSticky);
      c.stickyEl.classList.toggle("is-stuck", isStuck);
      if (isStuck && c.btnH > maxStuckH) maxStuckH = c.btnH;
    }
    syncStuckHost(scroller, maxStuckH);
  }

  function observe(scroller, opts = {}) {
    if (!scroller) return { sync() {}, schedule() {}, update() {}, disconnect() {} };
    let currentOpts = { ...opts };
    let frame = 0;
    let ro = null;
    let disconnected = false;

    const ctrl = {
      scroller,
      wasConnected: Boolean(scroller.isConnected),
      sync() {
        if (disconnected) return;
        if (scroller.isConnected) ctrl.wasConnected = true;
        if (isDetached(ctrl)) {
          ctrl.disconnect();
          return;
        }
        syncSticky(scroller, currentOpts);
      },
      schedule() {
        if (disconnected) return;
        if (scroller.isConnected) ctrl.wasConnected = true;
        if (isDetached(ctrl)) {
          ctrl.disconnect();
          return;
        }
        if (frame) return;
        if (typeof window === "undefined" || typeof window.requestAnimationFrame !== "function") {
          ctrl.sync();
          return;
        }
        frame = window.requestAnimationFrame(() => {
          frame = 0;
          ctrl.sync();
        });
      },
      update(nextOpts = {}) {
        if (disconnected) return;
        currentOpts = { ...currentOpts, ...nextOpts };
        ctrl.sync();
      },
      disconnect() {
        if (disconnected) return;
        disconnected = true;
        if (frame && typeof window !== "undefined" && typeof window.cancelAnimationFrame === "function") {
          window.cancelAnimationFrame(frame);
          frame = 0;
        }
        scroller.removeEventListener("scroll", onScroll);
        scroller.removeEventListener("toggle", onToggle, true);
        syncStuckHost(scroller, 0);
        ro?.disconnect();
        ro = null;
        activeControllers.delete(ctrl);
        if (attached.get(scroller) === ctrl) attached.delete(scroller);
        releaseGlobalResize();
      },
    };
    const onScroll = () => ctrl.schedule();
    const onToggle = (ev) => {
      if (ev?.target?.tagName === "DETAILS") ctrl.schedule();
    };

    activeControllers.add(ctrl);
    ensureGlobalResize();
    scroller.addEventListener("scroll", onScroll, { passive: true });
    scroller.addEventListener("toggle", onToggle, true);
    if (typeof ResizeObserver === "function") {
      ro = new ResizeObserver(onScroll);
      ro.observe(scroller);
    }
    return ctrl;
  }

  function attach(scroller, opts = {}) {
    if (!scroller) return null;
    pruneDetached();
    let ctrl = attached.get(scroller);
    if (!ctrl) {
      ctrl = observe(scroller, opts);
      attached.set(scroller, ctrl);
      ctrl.sync();
    } else {
      ctrl.update(opts);
    }
    return ctrl;
  }

  function detach(scroller) {
    if (!scroller) return;
    const ctrl = attached.get(scroller);
    if (ctrl) ctrl.disconnect();
  }

  function detachInside(container) {
    if (!container) return;
    for (const ctrl of [...activeControllers]) {
      const scroller = ctrl.scroller;
      if (!scroller) continue;
      if (isDetached(ctrl) || (scroller !== container && container.contains?.(scroller))) {
        ctrl.disconnect();
      }
    }
  }

  function alignCollapsedToggle(scroller, targetOrSelector, oldBtnTop, opts = {}) {
    const host = scroller || (typeof targetOrSelector === "object" ? findScroller(targetOrSelector) : null);
    if (!host || typeof host.getBoundingClientRect !== "function") return null;
    const nextBtn = typeof targetOrSelector === "string"
      ? host.querySelector(targetOrSelector)
      : targetOrSelector;
    if (!nextBtn || typeof nextBtn.getBoundingClientRect !== "function") return null;
    const sr = host.getBoundingClientRect();
    const nr = nextBtn.getBoundingClientRect();
    if (sr && nr && Number.isFinite(sr.top) && Number.isFinite(nr.top)) {
      const topInset = typeof opts.topInset === "function"
        ? (opts.topInset(host, sr) || 0)
        : (Number(opts.topInset) || 0);
      const safeTop = sr.top + topInset + 16;
      const safeBottom = sr.bottom - 16;
      if (nr.top < safeTop || nr.bottom > safeBottom) {
        const desiredTop = Number.isFinite(oldBtnTop)
          ? Math.max(safeTop, Math.min(safeBottom - nr.height, oldBtnTop))
          : Math.max(safeTop, Math.min(safeBottom - nr.height, sr.top + topInset + Math.round((sr.height - topInset) * 0.45)));
        host.scrollTop = Math.max(0, host.scrollTop + (nr.top - desiredTop));
      }
    }
    const ctrl = attached.get(host);
    if (ctrl) ctrl.sync();
    if (opts.focus && typeof nextBtn.focus === "function") {
      nextBtn.focus({ preventScroll: true });
    }
    return nextBtn;
  }

  function captureScrollAnchor(scroller, opts = {}) {
    if (!scroller || scroller.scrollTop <= 0 || typeof scroller.getBoundingClientRect !== "function") return null;
    const sr = scroller.getBoundingClientRect();
    if (!sr || !Number.isFinite(sr.top)) return null;
    const topInset = typeof opts.topInset === "function"
      ? (opts.topInset(scroller, sr) || 0)
      : (Number(opts.topInset) || 0);
    const effectiveTop = sr.top + topInset;
    const rowSelector = opts.rowSelector || "[data-list-fold-anchor]";
    const getAttrAndKey = opts.getAttrAndKey || ((row) => ({ attr: "data-list-fold-anchor", key: row.dataset.listFoldAnchor }));
    const anchors = [];
    for (const row of scroller.querySelectorAll(rowSelector)) {
      const rr = row.getBoundingClientRect();
      if (!rr || !Number.isFinite(rr.top) || rr.height <= 0) continue;
      if (rr.bottom > effectiveTop + 1 && rr.top < sr.bottom - 1) {
        const info = getAttrAndKey(row);
        if (!info || !info.key) continue;
        anchors.push({
          attr: info.attr,
          key: String(info.key),
          offset: rr.top - sr.top,
        });
      }
    }
    return anchors.length ? { anchors, oldScrollTop: scroller.scrollTop } : null;
  }

  function applyScrollAnchor(scroller, anchor, fallbackTop = 0) {
    if (!scroller) return;
    if (anchor?.anchors?.length && typeof scroller.getBoundingClientRect === "function") {
      scroller.scrollTop = anchor.oldScrollTop;
      const sr = scroller.getBoundingClientRect();
      const deltas = [];
      for (const item of anchor.anchors) {
        const escaped = typeof CSS !== "undefined" && typeof CSS.escape === "function"
          ? CSS.escape(item.key)
          : item.key.replace(/["\\]/g, "\\$&");
        const match = scroller.querySelector(`[${item.attr}="${escaped}"]`);
        if (!match) continue;
        const rr = match.getBoundingClientRect();
        if (!rr || !Number.isFinite(rr.top) || rr.height <= 0) continue;
        const d = (rr.top - sr.top) - item.offset;
        if (Number.isFinite(d)) deltas.push(d);
      }
      if (deltas.length) {
        deltas.sort((a, b) => a - b);
        const mid = deltas.length >> 1;
        const medianDelta = deltas.length % 2 === 1
          ? deltas[mid]
          : (Math.abs(deltas[mid - 1]) <= Math.abs(deltas[mid]) ? deltas[mid - 1] : deltas[mid]);
        if (Number.isFinite(medianDelta) && Math.abs(medianDelta) > 0.5) {
          scroller.scrollTop = Math.max(0, Math.round(anchor.oldScrollTop + medianDelta));
        }
        return;
      }
    }
    scroller.scrollTop = fallbackTop || 0;
  }

  globalThis.duomuListFold = {
    isShortViewport,
    findScroller,
    pickColumnWinners,
    syncSticky,
    observe,
    attach,
    detach,
    detachInside,
    alignCollapsedToggle,
    captureScrollAnchor,
    applyScrollAnchor,
  };
})();
