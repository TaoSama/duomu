// Horizontal filters for conversation channels in the inbox.
(() => {
  function bind(root, narrow) {
    let current = null;
    const reducedMotion = matchMedia("(prefers-reduced-motion: reduce)");

    function capture() {
      if (!current?.rail.isConnected) return null;
      const { rail, chips } = current;
      const active = document.activeElement;
      return {
        channel: rail.dataset.inboxFilters,
        left: chips.clientWidth ? chips.scrollLeft : current.savedLeft(),
        focus: rail.contains(active) ? active.dataset.inboxSub : undefined,
        arrow: rail.contains(active) ? active.dataset.inboxFilterArrow : undefined,
      };
    }

    function mount(previous = null) {
      current?.dispose();
      current = null;
      const rail = root.querySelector("[data-inbox-filters]");
      if (!rail) return;
      const chips = rail.querySelector(".inbox-chips");
      const back = rail.querySelector('[data-inbox-filter-arrow="-1"]');
      const forward = rail.querySelector('[data-inbox-filter-arrow="1"]');
      const listeners = new AbortController();
      const listen = (target, type, fn, opts) => target.addEventListener(type, fn, { ...opts, signal: listeners.signal });
      const maxScroll = () => chips.scrollWidth - chips.clientWidth;
      let drag = null, suppressClick = false;
      const sameChannel = previous?.channel === rail.dataset.inboxFilters;
      let lastLeft = sameChannel ? previous.left : 0, positioned = false;

      function sync() {
        if (!chips.clientWidth) return;
        lastLeft = chips.scrollLeft;
        const canGoBack = chips.scrollLeft > 1;
        const canGoForward = chips.scrollLeft < maxScroll() - 1;
        rail.toggleAttribute("data-overflow-left", canGoBack);
        rail.toggleAttribute("data-overflow-right", canGoForward);
        back.setAttribute("aria-disabled", String(!canGoBack));
        forward.setAttribute("aria-disabled", String(!canGoForward));
      }

      function measure() {
        if (!rail.clientWidth) return;
        const first = chips.firstElementChild, last = chips.lastElementChild;
        // Measure the full row independently of the space taken by the arrows.
        const contentWidth = last.offsetLeft + last.offsetWidth + first.offsetLeft;
        rail.toggleAttribute("data-overflow", contentWidth > rail.clientWidth);
        if (!positioned) {
          positioned = true;
          if (sameChannel) chips.scrollLeft = lastLeft;
          else reveal(chips.querySelector(".on"));
        } else if (chips.scrollLeft === 0 && lastLeft > 0) {
          chips.scrollLeft = lastLeft;
        }
        sync();
      }

      function reveal(chip) {
        if (!chip) return;
        const viewport = chips.getBoundingClientRect(), item = chip.getBoundingClientRect();
        if (item.left < viewport.left) chips.scrollLeft += item.left - viewport.left;
        else if (item.right > viewport.right) chips.scrollLeft += item.right - viewport.right;
      }

      for (const arrow of [back, forward]) {
        listen(arrow, "click", () => {
          if (arrow.getAttribute("aria-disabled") === "true") return;
          chips.scrollBy({
            left: Number(arrow.dataset.inboxFilterArrow) * Math.round(chips.clientWidth * .72),
            behavior: reducedMotion.matches ? "instant" : "smooth",
          });
        });
      }
      listen(chips, "scroll", sync, { passive: true });
      listen(chips, "wheel", (e) => {
        if (narrow() || e.ctrlKey || e.metaKey || e.shiftKey || Math.abs(e.deltaX) >= Math.abs(e.deltaY)) return;
        const unit = e.deltaMode === 1 ? 16 : e.deltaMode === 2 ? chips.clientWidth : 1;
        const next = Math.max(0, Math.min(maxScroll(), chips.scrollLeft + e.deltaY * unit));
        if (Math.abs(next - chips.scrollLeft) < 1) return;
        e.preventDefault();
        chips.scrollLeft = next;
      }, { passive: false });
      listen(chips, "pointerdown", (e) => {
        if (e.pointerType !== "mouse" || e.button !== 0) return;
        suppressClick = false;
        if (maxScroll() > 0) drag = { id: e.pointerId, x: e.clientX, y: e.clientY, left: chips.scrollLeft };
      });
      listen(chips, "pointermove", (e) => {
        if (drag?.id !== e.pointerId) return;
        const dx = e.clientX - drag.x;
        if (!drag.moved) {
          if (Math.abs(dx) < 6 || Math.abs(dx) <= Math.abs(e.clientY - drag.y)) return;
          chips.setPointerCapture(e.pointerId);
          chips.toggleAttribute("data-dragging", true);
          drag.moved = true;
        }
        chips.scrollLeft = drag.left - dx;
      });
      function finish(e) {
        if (drag?.id !== e.pointerId) return;
        suppressClick = !!drag.moved;
        drag = null;
        chips.removeAttribute("data-dragging");
      }
      for (const type of ["pointerup", "pointercancel", "pointerleave", "lostpointercapture"]) listen(chips, type, finish);
      listen(chips, "click", (e) => {
        if (!suppressClick || !e.detail) return;
        suppressClick = false;
        e.stopPropagation();
      }, { capture: true });
      listen(chips, "focusin", (e) => {
        if (e.target.matches(".inbox-chip:focus-visible")) reveal(e.target);
      });
      listen(chips, "keydown", (e) => {
        if (!e.target.matches(".inbox-chip")) return;
        const next = {
          ArrowLeft: e.target.previousElementSibling, ArrowRight: e.target.nextElementSibling,
          Home: chips.firstElementChild, End: chips.lastElementChild,
        }[e.key];
        if (!next) return;
        e.preventDefault();
        next.focus({ preventScroll: true });
        reveal(next);
      });

      const resize = new ResizeObserver(measure);
      resize.observe(rail);
      for (const chip of chips.children) resize.observe(chip);
      current = {
        rail, chips, savedLeft: () => lastLeft, dragging: () => !!drag?.moved,
        dispose: () => { listeners.abort(); resize.disconnect(); },
      };

      measure();
      if (sameChannel) {
        const focused = previous.focus === undefined ? null
          : [...chips.children].find((chip) => chip.dataset.inboxSub === previous.focus);
        const arrow = previous.arrow === "-1" ? back : previous.arrow === "1" ? forward : null;
        const target = arrow?.getClientRects().length ? arrow : focused || (arrow && chips.querySelector(".on"));
        target?.focus({ preventScroll: true });
      }
      sync();
    }

    return { capture, mount, dragging: () => !!current?.rail.isConnected && current.dragging() };
  }

  // Phones and foldables: too little room for every filter in one row.
  const compact = matchMedia("(max-width: 599.98px), (pointer: coarse) and (max-width: 960px), (pointer: coarse) and (max-height: 500px)");

  // The menu holding the filters left out of a compact row.
  function bindMenu(root, id, relayout) {
    const menu = () => root.querySelector(`#${id}:not([hidden])`);
    const opener = () => root.querySelector(`[data-menu="${id}"]`);
    const close = () => { if (menu()) opener().click(); };
    root.addEventListener("keydown", (e) => {
      const open = menu();
      if (!open || !open.parentElement.contains(e.target)) return;
      const items = [...open.querySelectorAll("button")], at = items.indexOf(document.activeElement);
      const next = { ArrowDown: (at + 1) % items.length, ArrowUp: (at < 1 ? items.length : at) - 1, Home: 0, End: items.length - 1 }[e.key];
      if (next === undefined) return;
      e.preventDefault();
      items[next].focus({ preventScroll: true });
    });
    compact.addEventListener("change", () => { close(); relayout(); });
    return { close, compact: () => compact.matches };
  }

  window.duomuInboxFilters = { bind, bindMenu };
})();
