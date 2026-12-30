// Rendered rows of the sessions you just left, so going back does not build
// them again.
//
// This only saves DOM work. What a session shows is still decided by
// drawThread: it runs over the kept rows with the cached messages at once and
// with the live snapshot after that, and replaces every row that differs.
//
// Rows put back keep the size they had, so only those in view are laid out
// before the session shows. The others follow while the page is idle: until
// then they are missing from the accessibility tree, so none may stay behind.
duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get measureThread() { return measure; },
    get parkThread() { return park; },
    get unparkThread() { return unpark; },
    get dropParkedThreads() { return drop; },
    get parkedThreadStats() { return { threads: parked.size, elements }; },
  };

  const MAX_THREADS = 8;
  const MAX_THREAD_ELEMENTS = 8000;
  const MAX_ELEMENTS = 32000; // over all kept threads
  // Frames reload when moved and media would keep playing out of sight.
  const LIVE_CONTENT = "iframe, video, audio, [data-rich-card], .thread-skel";
  const IDLE_ELEMENTS = 400; // laid out per idle moment
  const parked = new Map(); // key -> { rows, elements, measured, state }, oldest first
  const returning = []; // rows put back and not laid out yet, top to bottom
  let elements = 0, idle = 0, fonts = 0;
  const later = globalThis.requestIdleCallback ? (fn) => requestIdleCallback(fn, { timeout: 100 }) : (fn) => setTimeout(fn, 16);

  // What the height of a row depends on besides its content.
  const root = document.documentElement;
  const lookOf = (el) => [el.id, el.clientWidth, fonts, root.dataset.theme, root.dataset.skin, root.dataset.text, root.lang,
    root.classList.contains("prompt-buttons-off")].join();
  document.fonts?.addEventListener?.("loadingdone", () => { fonts++; });

  // Sizes are read while the thread is still on screen and laid out: called
  // before its view hides, or by park() when only the session changes.
  function measure(el) {
    if (!el._threadKey || !el._blocks?.length) return;
    const edges = new Map(); // class -> padding and border, across and down
    const sizes = new Map();
    for (const row of el.children) {
      const box = row.getBoundingClientRect();
      if (!box.height) continue;
      if (!edges.has(row.className)) {
        const style = getComputedStyle(row), sum = (...names) => names.reduce((total, name) => total + (parseFloat(style[name]) || 0), 0);
        edges.set(row.className, [sum("paddingLeft", "paddingRight", "borderLeftWidth", "borderRightWidth"),
          sum("paddingTop", "paddingBottom", "borderTopWidth", "borderBottomWidth")]);
      }
      const [across, down] = edges.get(row.className);
      sizes.set(row, `${box.width - across}px ${box.height - down}px`);
    }
    el._measured = { sizes, look: lookOf(el) };
  }

  // Lays out returned rows from the newest up, about `limit` elements of them.
  function settle(limit = Infinity) {
    let done = 0;
    while (returning.length && done < limit) {
      const row = returning.pop();
      row.removeAttribute("data-returning");
      row.style.removeProperty("contain-intrinsic-size");
      if (!row.getAttribute("style")) row.removeAttribute("style");
      done += 1 + row.getElementsByTagName("*").length;
    }
  }
  function settleLater() {
    idle ||= later(() => {
      idle = 0;
      settle(IDLE_ELEMENTS);
      if (returning.length) requestAnimationFrame(settleLater);
    });
  }

  function drop(match = () => true) {
    for (const [key, kept] of parked) {
      if (!match(key)) continue;
      parked.delete(key);
      elements -= kept.elements;
    }
  }

  // Takes the rows out of a thread that is about to show something else.
  function park(el) {
    const key = el._threadKey;
    if (!el._measured) measure(el);
    const measured = el._measured;
    el._threadKey = "";
    el._measured = null;
    if (!key) return;
    drop((k) => k === key);
    const blocks = el._blocks;
    if (!blocks?.length || el.children.length !== blocks.length || el.lastElementChild !== el._last) return;
    if (el.querySelector(LIVE_CONTENT)) return;
    const size = el.getElementsByTagName("*").length;
    if (size > MAX_THREAD_ELEMENTS) return;
    // A reopened session starts folded, with no message tapped open.
    el.querySelectorAll("details[data-i][open]").forEach((d) => { d.open = false; });
    window.duomuWorkerTurns?.collapseMore?.(el);
    el.querySelectorAll(".show-time, .acts-show, .flash").forEach((n) => n.classList.remove("show-time", "acts-show", "flash"));
    settle();
    const rows = document.createDocumentFragment();
    rows.append(...el.childNodes);
    parked.set(key, { rows, elements: size, measured, state: {
      _blocks: blocks, _last: el._last, _renderedMsgs: el._renderedMsgs, _blockMessages: el._blockMessages,
    } });
    elements += size;
    while (parked.size > MAX_THREADS || elements > MAX_ELEMENTS) {
      const oldest = parked.keys().next().value;
      drop((k) => k === oldest);
    }
  }

  // Puts a session's rows back; the caller draws over them right away.
  function unpark(el, key) {
    const kept = parked.get(key);
    if (!kept) return false;
    drop((k) => k === key);
    settle();
    if (kept.measured?.look === lookOf(el)) for (const row of kept.rows.children) {
      const size = kept.measured.sizes.get(row);
      if (!size) continue;
      row.style.setProperty("contain-intrinsic-size", size);
      row.setAttribute("data-returning", "");
      returning.push(row);
    }
    el.replaceChildren(kept.rows);
    Object.assign(el, kept.state);
    if (returning.length) settleLater();
    return true;
  }
});
