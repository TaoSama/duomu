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
  // In screens beyond the visible one. Any change to the page has a high fixed
  // cost, so rows come rarely and many at once: when fewer than LOW are left,
  // up to AROUND are mounted, and those further than FAR are dropped with it.
  const FIRST = 1, LOW = 1.5, AROUND = 4, FAR = 5;
  const USUAL_ROWS = 8; // rows of one height before it counts as the usual one

  let rowHeight = FIRST_ROW_HEIGHT, line = 1; // line: the border above every row but the first
  const odd = new Map(); // rows of another height, e.g. with a send state under them
  let place = "", drawn = null; // what the list was last drawn from, and the rows mounted
  let top = 0, forward = true, idle, frame = 0;
  let list = null, ul = null, width = 0, visible = false, moveBack = false;
  let heights = new WeakMap(); // of the mounted rows, by element

  const heightOf = (c) => odd.get(c.id) ?? rowHeight;
  function span(rows, from, to) {
    let sum = from === 0 && to > 0 ? -line : 0;
    for (let i = from; i < to; i++) sum += heightOf(rows[i]);
    return sum;
  }

  function around(rows, above, below) {
    const from = Math.max(0, Math.min(top, span(rows, 0, rows.length) - innerHeight));
    const low = from - above * innerHeight, high = from + (1 + below) * innerHeight;
    let start = 0, y = -line;
    while (start < rows.length && y + heightOf(rows[start]) <= low) y += heightOf(rows[start++]);
    let end = start;
    while (end < rows.length && y < high) y += heightOf(rows[end++]);
    return { start, end };
  }

  // The rows and gaps of one stretch, in order. The row holding the focus stays
  // mounted wherever it is, so a keyboard or screen reader does not lose it.
  function layout(rows, { start, end }) {
    const focused = ul?.contains(document.activeElement) && document.activeElement.closest(".inbox-row")?.dataset.conv;
    const held = focused ? rows.findIndex((c) => c.id === focused) : -1;
    const items = [];
    let at = 0, gaps = 0;
    const take = (from, to) => {
      if (from > at) items.push({ key: "gap:" + gaps++, height: span(rows, at, from) });
      for (let i = from; i < to; i++) items.push({ key: rows[i].id, conv: rows[i], index: i });
      at = to;
    };
    if (held >= 0 && held < start) take(held, held + 1);
    take(start, end);
    if (held >= end) take(held, held + 1);
    take(rows.length, rows.length);
    return { total: rows.length, items };
  }

  // Rows may have come or gone above the reader: follow the first one in view.
  function follow(rows) {
    if (!top || !drawn) return;
    const old = drawn.all, places = new Map(rows.map((c, i) => [c.id, i]));
    let first = 0, y = -line;
    while (first < old.length - 1 && y + heightOf(old[first]) <= top) y += heightOf(old[first++]);
    let anchor = first;
    while (anchor < old.length && !places.has(old[anchor].id)) anchor++;
    if (anchor === old.length) for (anchor = first - 1; anchor >= 0 && !places.has(old[anchor].id);) anchor--;
    if (anchor < 0) return;
    const offset = top - span(old, 0, anchor);
    top = Math.max(0, span(rows, 0, places.get(old[anchor].id)) + offset);
  }

  // The part of this answer to draw, or undefined to draw all of it. The list
  // stays in place while it shows the same channel, filter and query.
  function draw(r, channel, sub) {
    if (!(0, shared.narrow)() || (0, shared.workbenchInbox)()) { drawn = null; return undefined; }
    const rows = duomuExt.inboxShown(r, channel, sub, shared.inboxQuery, shared.inboxSearchMatches);
    let screens = FIRST;
    const next = JSON.stringify([channel, sub, shared.inboxQuery]);
    if (ul?.isConnected && place === next) {
      follow(rows);
      if (drawn) screens = AROUND;
      if (!visible && top) moveBack = true;
    } else top = 0;
    place = next;
    const range = around(rows, screens, screens);
    drawn = { r, channel, sub, all: rows, ...range };
    return { ...layout(rows, range), top };
  }

  function mount(range) {
    if (range.start === drawn.start && range.end === drawn.end) return;
    const part = layout(drawn.all, range), here = new Set();
    for (const row of ul.querySelectorAll(".inbox-row")) here.add(row.dataset.conv);
    const html = duomuExt.inboxListRowsHTML(drawn.r, shared.inboxCur, drawn.channel, drawn.sub, shared.inboxQuery, shared.inboxSearchMatches, false,
      { total: part.total, items: part.items.filter((item) => !item.conv || !here.has(item.key)) });
    Object.assign(drawn, range);
    duomuInboxHistory.slideConversationRows(list, ul, html, part.items.map((item) => item.key));
  }

  const lacks = (range) => range.start < drawn.start || range.end > drawn.end;
  function extend(above, below) {
    const want = around(drawn.all, above, below), keep = around(drawn.all, FAR, FAR);
    mount({ start: Math.max(keep.start, Math.min(want.start, drawn.start)), end: Math.min(keep.end, Math.max(want.end, drawn.end)) });
  }
  function grow() {
    frame = 0;
    if (!drawn || !ul?.isConnected || shared.inboxList.tracking()) return;
    if (lacks(around(drawn.all, 0, 0))) {
      // Jumped past the mounted rows: what is on screen first.
      mount(around(drawn.all, FIRST / 2, FIRST / 2));
      frame = requestAnimationFrame(grow);
    } else if (lacks(around(drawn.all, forward ? 0 : LOW, forward ? LOW : 0))) extend(forward ? 0 : AROUND, forward ? AROUND : 0);
  }
  function scrolled() {
    const at = Math.max(0, list.scrollTop), by = at - top;
    top = at;
    if (!drawn || Math.abs(by) <= SAME_PLACE) return;
    forward = by > 0;
    if (!frame) grow();
    settle();
  }
  function settle() {
    clearTimeout(idle);
    idle = setTimeout(() => {
      if (!drawn || !ul?.isConnected || shared.inboxList.tracking() || !lacks(around(drawn.all, LOW, LOW))) return;
      extend(AROUND, AROUND);
      ul.getBoundingClientRect(); // a parked list is laid out now, not in the frame of the tap
    }, IDLE_MS);
  }

  // Runs after layout, so reading the rows does not force another one.
  function measure([{ contentRect }]) {
    const shown = contentRect.height > 0, appeared = shown && !visible;
    visible = shown;
    if (!drawn || !shown) return;
    if (contentRect.width !== width) { width = contentRect.width; heights = new WeakMap(); }
    const rows = [], seen = new Map(), edge = list.getBoundingClientRect().top;
    let grown = 0;
    for (const li of ul.children) {
      if (!li.previousElementSibling) continue; // the first row has no line above it
      const id = li.querySelector("[data-conv]")?.dataset.conv;
      if (!id) continue;
      const { height, bottom } = li.getBoundingClientRect(), before = heights.get(li);
      if (before === height) continue;
      heights.set(li, height);
      // An image or a send state came late: rows below it stay where they are.
      if (before !== undefined && bottom - (height - before) <= edge) grown += height - before;
      rows.push([li, id, height]);
      seen.set(height, (seen.get(height) || 0) + 1);
    }
    if (rows.length) {
      line = parseFloat(getComputedStyle(rows[0][0]).borderTopWidth) || line;
      const [usual, count] = [...seen].reduce((a, b) => (b[1] > a[1] ? b : a));
      if (count > USUAL_ROWS) rowHeight = usual;
      for (const [, id, height] of rows) {
        if (Math.abs(height - rowHeight) > HEIGHT_SLACK) odd.set(id, height);
        else odd.delete(id);
      }
    }
    if (!appeared) {
      if (Math.abs(grown) > HEIGHT_SLACK) list.scrollTop += grown;
      return;
    }
    // Redrawn while hidden, the list could not be moved then.
    if (moveBack && Math.abs(list.scrollTop - top) > SAME_PLACE) list.scrollTop = top;
    moveBack = false;
    if (Math.abs(list.scrollTop - top) > SAME_PLACE) requestAnimationFrame(() => { if (ul?.isConnected) scrolled(); });
  }
  const resize = typeof ResizeObserver === "function" ? new ResizeObserver(measure) : null;

  // Follow the list element the last draw left in the page.
  function mounted() {
    const next = (0, shared.$)("#auto-body #inbox-rows");
    if (next && drawn) settle();
    next?.closest(".inbox-list").classList.toggle("windowed", !!drawn);
    if (next === ul) {
      // The list has been moved with the row in view, unless it has no layout yet.
      if (top && list.clientHeight) { top = list.scrollTop; moveBack = false; }
      return;
    }
    resize?.disconnect();
    ul = next;
    list = ul?.closest(".inbox-list") || null;
    visible = !!ul; // drawn into an open inbox
    moveBack = false;
    if (ul) resize?.observe(ul);
  }

  // Drop the list: signed out, or drawn for another width.
  function reset() {
    const body = (0, shared.$)("#auto-body");
    clearTimeout(idle);
    cancelAnimationFrame(frame);
    frame = top = 0;
    drawn = null;
    place = "";
    odd.clear();
    if (!ul || !body.contains(ul)) return;
    body.replaceChildren();
    body._sig = body._dsig = body._place = "";
    mounted();
  }

  document.addEventListener("scroll", (e) => {
    if (list && e.target === list) scrolled();
  }, { capture: true, passive: true });

  const inboxWindow = { draw, mounted, reset, drawn: () => !!drawn };
});
