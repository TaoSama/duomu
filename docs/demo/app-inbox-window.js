// Phones mount only the inbox rows near the screen; gaps stand in for the rest.
duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get inboxWindow() { return inboxWindow; },
  };

  const FIRST_ROW_HEIGHT = 58; // until a mounted row has been measured
  const HEIGHT_SLACK = 0.1;
  const SAME_PLACE = 2; // px: a correction made while sliding is not the reader scrolling
  const IDLE_MS = 250;
  // Screens mounted beyond the visible one: at rest, and while scrolling.
  const REST_SCREENS = 0.5, SCROLL_SCREENS = 2.5;

  let rowHeight = FIRST_ROW_HEIGHT, line = 1; // line: the border above every row but the first
  const odd = new Map(); // rows of another height, e.g. with a send state under them
  let drawn = null; // what the list was last drawn from, and the rows mounted
  let top = 0, idle, observed = null;

  const listRows = () => (0, shared.$)("#auto-body #inbox-rows");
  const heightOf = (c) => odd.get(c.id) ?? rowHeight;

  function around(rows, screens) {
    let total = -line;
    for (const c of rows) total += heightOf(c);
    const from = Math.min(top, Math.max(0, total - innerHeight));
    const low = from - screens * innerHeight, high = from + innerHeight + screens * innerHeight;
    let start = 0, before = -line;
    while (start < rows.length && before + heightOf(rows[start]) <= low) before += heightOf(rows[start++]);
    let end = start, bottom = before;
    while (end < rows.length && bottom < high) bottom += heightOf(rows[end++]);
    return { start, end, before: start ? before : 0, bottom, after: end < rows.length ? total - bottom : 0, rows: rows.slice(start, end) };
  }

  // The rows to draw for this answer, or undefined to draw them all. The list
  // stays in place while it shows the same channel, filter and query.
  function draw(r, channel, sub) {
    const ul = listRows();
    if (!(0, shared.narrow)() || (0, shared.workbenchInbox)()) { drawn = null; return undefined; }
    const place = JSON.stringify([channel, sub, shared.inboxQuery]);
    if (!ul || ul !== observed || drawn?.place !== place) top = 0;
    const rows = duomuExt.inboxShown(r, channel, sub, shared.inboxQuery, shared.inboxSearchMatches);
    drawn = { r, channel, sub, place, all: rows, top, ...around(rows, REST_SCREENS) };
    return drawn;
  }

  function slide(screens) {
    const ul = listRows();
    if (!ul || !drawn || shared.inboxList.tracking()) return;
    const next = around(drawn.all, screens);
    if (next.start === drawn.start && next.end === drawn.end && next.before === drawn.before && next.after === drawn.after) return;
    const mounted = new Set(drawn.rows);
    const { r, channel, sub, place, all } = drawn;
    const html = duomuExt.inboxListRowsHTML(r, shared.inboxCur, channel, sub, shared.inboxQuery, shared.inboxSearchMatches, false,
      { ...next, rows: next.rows.filter((c) => !mounted.has(c)) });
    drawn = { r, channel, sub, place, all, ...next };
    duomuInboxHistory.slideConversationRows(ul, html, next.rows.map((c) => c.id));
  }

  function settle() {
    clearTimeout(idle);
    idle = setTimeout(() => { if (listRows()?.clientHeight) slide(REST_SCREENS); }, IDLE_MS);
  }
  function scrolled(list) {
    const at = Math.max(0, list.scrollTop), moved = Math.abs(at - top) > SAME_PLACE;
    top = at;
    if (!drawn || !moved) return;
    const near = innerHeight;
    if ((drawn.start && top - near < drawn.before) || (drawn.end < drawn.all.length && top + innerHeight + near > drawn.bottom)) slide(SCROLL_SCREENS);
    settle();
  }

  // Runs after layout, so reading the rows does not force another one.
  function measure() {
    const ul = observed;
    if (!drawn || !ul?.isConnected || !ul.offsetHeight) return;
    const rows = [], seen = new Map();
    for (const li of ul.children) {
      const id = li.querySelector("[data-conv]")?.dataset.conv;
      if (!id || !li.previousElementSibling) continue; // the first row has no line above it
      const { height } = li.getBoundingClientRect();
      rows.push([id, height]);
      seen.set(height, (seen.get(height) || 0) + 1);
    }
    if (!rows.length) return;
    line = parseFloat(getComputedStyle(ul.lastElementChild.previousElementSibling).borderTopWidth) || line;
    rowHeight = [...seen].reduce((a, b) => (b[1] > a[1] ? b : a))[0];
    for (const [id, height] of rows) {
      if (Math.abs(height - rowHeight) > HEIGHT_SLACK) odd.set(id, height);
      else odd.delete(id);
    }
    // Back on screen, the list may stand somewhere no scroll event told of.
    const at = ul.closest(".inbox-list").scrollTop;
    if (Math.abs(at - top) > SAME_PLACE) requestAnimationFrame(() => { if (ul.isConnected) scrolled(ul.closest(".inbox-list")); });
  }
  const resize = typeof ResizeObserver === "function" ? new ResizeObserver(measure) : null;

  // Follow the list element the last draw left in the page.
  function mounted() {
    const ul = listRows();
    ul?.closest(".inbox-list").classList.toggle("windowed", !!drawn);
    if (ul === observed) return;
    resize?.disconnect();
    observed = ul;
    if (ul) resize?.observe(ul);
  }

  document.addEventListener("scroll", (e) => {
    if (observed && e.target === observed.parentElement) scrolled(e.target);
  }, { capture: true, passive: true });

  const inboxWindow = { draw, mounted };
});
