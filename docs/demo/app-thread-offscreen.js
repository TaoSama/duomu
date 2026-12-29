// Rows far outside the viewport of a conversation skip style, layout and paint.
//
// A row is only marked after it has been laid out for real, and it keeps
// exactly the size it had, so scroll positions never move. Rows on screen and
// within half a screen of it are never marked: containment would clip what they
// let overflow. Skipped rows stay searchable, selectable and reachable by
// scrollIntoView, since the browser lays them out again on demand.
duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get refreshOffscreenRows() { return refreshAll; },
  };

  if (typeof IntersectionObserver !== "function" || typeof ResizeObserver !== "function" ||
      typeof MutationObserver !== "function" || !globalThis.CSS?.supports?.("content-visibility", "auto")) return;

  const NEAR = "50% 0px"; // half a viewport above and below stays fully rendered
  const SCROLL_REST_MS = 200;
  const THREADS = ["super-thread", "thread", "x-thread"];
  const isMarked = (row) => row.hasAttribute("data-offscreen");
  const watched = [];

  // Settings that change row heights without touching the rows themselves.
  const root = document.documentElement;
  const look = () => [root.dataset.theme, root.dataset.skin, root.dataset.text, root.lang,
    root.classList.contains("prompt-buttons-off"),
    document.body.classList.contains("topics-on"), document.body.classList.contains("ptx-nowash")].join();
  let shown = look();

  // What a measured size depends on; a row put back later is only trusted if
  // none of it changed.
  const measuredFor = new WeakMap();
  let fontsLoaded = 0;

  function mark(row, width, height, basis) {
    measuredFor.set(row, basis);
    // Set directly: a custom property is inherited and would restyle the whole row.
    row.style.setProperty("contain-intrinsic-size", `${width}px ${height}px`);
    row.setAttribute("data-offscreen", "");
  }
  function unmark(row) {
    row.removeAttribute("data-offscreen");
    row.style.removeProperty("contain-intrinsic-size");
    if (!row.getAttribute("style")) row.removeAttribute("style");
  }
  // Content that may still change size by itself keeps being laid out.
  const unsettled = (row) => !!row.querySelector("iframe, video, audio") ||
    [...row.querySelectorAll("img")].some((img) => !img.complete);

  function watch(thread) {
    const root = thread.closest(".viewer.chatbg") || thread;
    let width = 0;
    const basis = () => [thread.id, width, shown, fontsLoaded].join();
    // Marking costs a style pass, so it waits until the scrolling rests.
    const waiting = new Set();
    let scrolledAt = -Infinity, restTimer = 0;
    root.addEventListener("scroll", () => { scrolledAt = performance.now(); }, { passive: true });
    const rested = () => {
      const left = scrolledAt + SCROLL_REST_MS - performance.now();
      restTimer = left > 0 ? setTimeout(rested, left) : 0;
      if (restTimer) return;
      for (const row of waiting) {
        near.unobserve(row);
        if (row.parentNode === thread) near.observe(row);
      }
      waiting.clear();
    };
    const near = new IntersectionObserver((entries) => {
      // Read everything first: marking a row would dirty the next read.
      const far = [];
      for (const entry of entries) {
        const row = entry.target, box = entry.boundingClientRect;
        if (row.parentNode !== thread) continue;
        waiting.delete(row);
        if (entry.isIntersecting) {
          if (isMarked(row)) unmark(row);
        } else if (box.height && root.clientHeight && !isMarked(row) && !unsettled(row)) {
          far.push([row, box]);
        }
      }
      if (far.length && performance.now() - scrolledAt < SCROLL_REST_MS) {
        for (const [row] of far) waiting.add(row);
        restTimer ||= setTimeout(rested, SCROLL_REST_MS);
        return;
      }
      const sizes = far.map(([row, box]) => {
        const s = getComputedStyle(row);
        const sum = (...names) => names.reduce((total, name) => total + (parseFloat(s[name]) || 0), 0);
        return [row,
          box.width - sum("paddingLeft", "paddingRight", "borderLeftWidth", "borderRightWidth"),
          box.height - sum("paddingTop", "paddingBottom", "borderTopWidth", "borderBottomWidth")];
      });
      const now = basis();
      for (const [row, w, h] of sizes) mark(row, w, h, now);
    }, { root, rootMargin: NEAR });

    // Lay a row out again and have the observer report its new size.
    const remeasure = (row) => {
      if (isMarked(row)) unmark(row);
      near.unobserve(row);
      near.observe(row);
    };
    const refresh = () => { for (const row of thread.children) remeasure(row); };

    new MutationObserver((records) => {
      const changed = new Set();
      for (const { type, target, addedNodes, removedNodes } of records) {
        if (target === thread) {
          if (type !== "childList") continue;
          for (const node of removedNodes) if (node.nodeType === 1 && node.parentNode !== thread) near.unobserve(node);
          for (const node of addedNodes) {
            if (node.nodeType !== 1 || node.parentNode !== thread) continue;
            if (isMarked(node) && measuredFor.get(node) === basis()) near.observe(node);
            else changed.add(node);
          }
          continue;
        }
        let row = target;
        while (row && row.parentNode !== thread) row = row.parentNode;
        if (row?.nodeType === 1) changed.add(row);
      }
      changed.forEach(remeasure);
    }).observe(thread, { childList: true, subtree: true, characterData: true, attributes: true, attributeFilter: ["class", "hidden", "open"] });

    thread.addEventListener("load", (ev) => {
      const row = ev.target.closest?.(".thread > *");
      if (row?.parentNode === thread) remeasure(row);
    }, true);

    new ResizeObserver(([entry]) => {
      const next = entry.contentRect.width;
      if (!next || next === width) return; // 0: its view is hidden
      if (width) refresh();
      width = next;
    }).observe(thread);
    for (const row of thread.children) near.observe(row);
    watched.push(refresh);
  }
  function refreshAll() { watched.forEach((refresh) => refresh()); }

  for (const id of THREADS) {
    const thread = document.getElementById(id);
    if (thread) watch(thread);
  }

  const styles = new MutationObserver(() => {
    const next = look();
    if (next === shown) return;
    shown = next;
    refreshAll();
  });
  styles.observe(root, { attributes: true, attributeFilter: ["class", "lang", "data-theme", "data-skin", "data-text"] });
  styles.observe(document.body, { attributes: true, attributeFilter: ["class"] });
  document.fonts?.addEventListener?.("loadingdone", () => { fontsLoaded++; refreshAll(); });
});
