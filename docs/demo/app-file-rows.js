// Long files: what fills the first screens is drawn at once, the rest joins in
// slices right after that frame is on screen.
duomuApp.register(function* () {
  "use strict";
  yield {
    get firstFileRows() { return firstFileRows; },
    get fillFileRows() { return fillFileRows; },
    get drawDocument() { return drawDocument; },
  };

  const FIRST_ROWS = 160, ROWS_PER_SLICE = 500;
  const LONG_DOCUMENT = 60000, FIRST_BLOCKS = 100, BLOCKS_PER_SLICE = 150;
  const filling = new WeakMap(); // preview body → AbortController

  // `allRows` is for a view that must land on a far row in the same frame.
  const firstFileRows = (rows, allRows) => allRows || rows.length <= FIRST_ROWS ? rows.length : FIRST_ROWS;
  const fillFileRows = (body, code, rows, from, onFull) =>
    fill(body, code, rows, from, ROWS_PER_SLICE, (slice) => code.insertAdjacentHTML("beforeend", slice.join("")), onFull);

  function fill(body, root, parts, from, perSlice, add, onFull) {
    filling.get(body)?.abort();
    if (from >= parts.length) return;
    const ctl = new AbortController();
    filling.set(body, ctl);
    let next = from;
    const slice = () => {
      if (ctl.signal.aborted || !root.isConnected) return;
      add(parts.slice(next, next + perSlice));
      next += perSlice;
      if (next < parts.length) { setTimeout(slice); return; }
      filling.delete(body);
      onFull?.();
    };
    // A timer keeps going in a background tab, where frames stop.
    if (document.hidden) setTimeout(slice);
    else requestAnimationFrame(() => setTimeout(slice));
  }

  // A rendered document inside `shell`; its top-level blocks play the part of rows.
  function drawDocument(body, shell, html, rootId, { allRows = false, onFull } = {}) {
    if (allRows || html.length <= LONG_DOCUMENT) {
      filling.get(body)?.abort();
      body.innerHTML = shell(html);
      return;
    }
    const parsed = document.createElement("template");
    parsed.innerHTML = html;
    const blocks = [...parsed.content.childNodes];
    body.innerHTML = shell("");
    const root = body.querySelector("#" + rootId);
    root.append(...blocks.slice(0, FIRST_BLOCKS));
    fill(body, root, blocks, FIRST_BLOCKS, BLOCKS_PER_SLICE, (slice) => root.append(...slice), onFull);
  }
});
