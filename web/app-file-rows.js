// Long code and diff previews: the rows that fill the first screens are drawn
// at once, the rest join in slices right after that frame is on screen.
duomuApp.register(function* () {
  "use strict";
  yield {
    get firstFileRows() { return firstFileRows; },
    get fillFileRows() { return fillFileRows; },
  };

  const FIRST_ROWS = 160, ROWS_PER_SLICE = 500;
  const filling = new WeakMap(); // preview body → AbortController

  // `all` is for a view that must land on a far row in the same frame.
  const firstFileRows = (rows, all) => all || rows.length <= FIRST_ROWS ? rows.length : FIRST_ROWS;

  function fillFileRows(body, code, rows, from, onFull) {
    filling.get(body)?.abort();
    if (from >= rows.length) return;
    const ctl = new AbortController();
    filling.set(body, ctl);
    let next = from;
    const slice = () => {
      if (ctl.signal.aborted || !code.isConnected) return;
      code.insertAdjacentHTML("beforeend", rows.slice(next, next + ROWS_PER_SLICE).join(""));
      next += ROWS_PER_SLICE;
      if (next < rows.length) { setTimeout(slice); return; }
      filling.delete(body);
      onFull?.();
    };
    // A timer keeps going in a background tab, where frames stop.
    if (document.hidden) setTimeout(slice);
    else requestAnimationFrame(() => setTimeout(slice));
  }
});
