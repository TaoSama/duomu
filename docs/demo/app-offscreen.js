// Opening or closing a modal dialog, or the phone drawer, makes the browser
// restyle everything laid out on the page behind it, and a column that slides or
// is dragged lays it all out in every frame. Meanwhile the parts of the long
// lists that are off screen skip rendering; they come back a little at a time
// afterwards.
//
// Never leave them skipped on a page in use: skipped rows are missing from the
// accessibility tree.
duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get setInert() { return setInert; },
    get skipForResize() { return skipForResize; },
    get restoreOffscreen() { return restoreOffscreen; },
    get layOutClosedDrawer() { return layOutClosedDrawer; },
  };

  const LISTS = ".view:not([hidden]) :is(.thread, .inbox-list), .has-run #run-thread, #side-groups";
  // Kept beyond the visible part: rows this close may show a focus ring or shadow.
  const NEAR = 200;
  const IDLE_ELEMENTS = 400; // restored per idle moment
  const RECHECK_MS = 1000; // e.g. a dialog taken out of the page while open sends no event
  const skipped = [];
  let waiting = false;
  const idle = globalThis.requestIdleCallback ? (fn) => requestIdleCallback(fn, { timeout: 200 }) : (fn) => setTimeout(fn, 16);

  const COLUMNS = "grid-template-columns";
  const sliding = () => document.getElementById("app").getAnimations().some((animation) => animation.transitionProperty === COLUMNS);
  // Every dialog is asked, not the document: ":modal" there searches the whole page.
  const mustWait = () => document.querySelector(".main").inert || document.body.classList.contains("dragging") || sliding() ||
    [...document.getElementsByTagName("dialog")].some((dialog) => dialog.matches(":modal"));

  // Reads first, then writes: the page is laid out when this is called. Skipped
  // rows keep the size the browser remembers for them (app-layout.css).
  function skipOffscreen(root = document) {
    const far = [];
    for (const list of root.querySelectorAll(LISTS)) {
      if (list.closest("dialog")) continue;
      for (const row of list.children) {
        if (row.hasAttribute("data-offscreen")) continue;
        const box = row.getBoundingClientRect();
        if (box.height && (box.bottom <= -NEAR || box.top >= innerHeight + NEAR)) far.push(row);
      }
    }
    for (const row of far) row.setAttribute("data-offscreen", "");
    skipped.push(...far);
  }

  // Before a column starts to change width.
  function skipForResize() {
    holdPlaces();
    skipOffscreen();
    if (!skipped.length) release();
  }

  function scrollerOf(list) {
    let el = list;
    while (el && !/auto|scroll/.test(getComputedStyle(el).overflowY)) el = el.parentElement;
    return el;
  }

  // While a column changes width, what is being read stays put until all rows
  // are back, unless someone scrolls. The browser anchors to one part until the
  // next scroll, so a line that wraps above the reader unwraps again on the way
  // back; writing scrollTop makes it choose another. So the part and its exact
  // place are kept here, for as long as nobody has scrolled. The main chat holds
  // its place itself.
  const held = new Set(); // scrollers being held
  const places = new WeakMap(); // scroller → { part, top, at: scrollTop when last let go }
  function release() {
    if (!held.size) return;
    for (const scroller of held) places.get(scroller).at = scroller.scrollTop;
    held.clear();
    resized?.disconnect();
  }
  function offBy(scroller) {
    const { part, top } = places.get(scroller), box = part.getBoundingClientRect();
    return box.height ? box.top - top : 0; // no box: gone, or its page was left
  }
  function putBack(scroller) {
    const off = offBy(scroller);
    if (Math.abs(off) > 0.5) scroller.scrollTop += off; // it holds whole pixels
  }
  const resized = typeof ResizeObserver === "function" ? new ResizeObserver(() => { for (const scroller of held) putBack(scroller); }) : null;
  // The first part fully on screen, or the smallest one across its top edge.
  function partAtTop(list, edge) {
    const under = (el) => [...el.children].find((child) => { const box = child.getBoundingClientRect(); return box.height && box.bottom > edge; });
    let part = under(list);
    for (let next = part; next && part.getBoundingClientRect().top < edge; next = under(part)) part = next;
    return part;
  }
  function holdPlaces() {
    release();
    for (const list of document.querySelectorAll(LISTS)) {
      const scroller = list.id !== "super-thread" && !list.closest("dialog, .side") && scrollerOf(list);
      if (!scroller || scroller.scrollHeight - scroller.scrollTop - scroller.clientHeight <= shared.AT_BOTTOM_PX) continue;
      const last = places.get(scroller);
      if (!last?.part.isConnected || last.at !== scroller.scrollTop || Math.abs(last.part.getBoundingClientRect().top - last.top) >= 1) {
        const part = partAtTop(list, scroller.getBoundingClientRect().top);
        if (!part) continue;
        places.set(scroller, { part, top: part.getBoundingClientRect().top });
      }
      held.add(scroller);
      resized?.observe(list);
    }
  }
  // Resizes are made up for within their frame, so a part found elsewhere when
  // the scroll event comes, by more than rounding, was moved by someone: a drag
  // of the scrollbar, a jump to a message. A key or a wheel starts too slowly to
  // tell, so those let go themselves.
  function letGoIfScrolled(scroller) {
    if (held.has(scroller) && Math.abs(offBy(scroller)) >= 2) release();
  }
  document.addEventListener("scroll", (e) => letGoIfScrolled(e.target), { capture: true, passive: true });
  document.addEventListener("keydown", (e) => { if (!e.target.closest?.("input, textarea")) release(); }, true);
  for (const type of ["wheel", "touchstart", "pointerdown"]) document.addEventListener(type, release, { capture: true, passive: true });

  // Rows laid out for another width change size when they come back. What is on
  // screen stays where it is.
  function keepPlace(list, change) {
    const scroller = scrollerOf(list);
    letGoIfScrolled(scroller);
    if (held.has(scroller)) { change(); putBack(scroller); return; }
    const edge = scroller?.getBoundingClientRect().top;
    const first = scroller && [...list.children].find((row) => row.getBoundingClientRect().bottom > edge);
    const top = first?.getBoundingClientRect().top;
    change();
    const moved = first ? first.getBoundingClientRect().top - top : 0;
    if (list.id === "super-thread") shared.mainChatScroll?.undoShift(moved);
    else if (Math.abs(moved) >= 1) scroller.scrollTop += moved;
  }

  // The newest rows of one list.
  function restoreSome() {
    const list = skipped.at(-1).parentElement, rows = [];
    for (let elements = 0; skipped.length && elements < IDLE_ELEMENTS && skipped.at(-1).parentElement === list;) {
      const row = skipped.pop();
      rows.push(row);
      elements += 1 + row.getElementsByTagName("*").length;
    }
    const change = () => { for (const row of rows) row.removeAttribute("data-offscreen"); };
    if (list?.isConnected) keepPlace(list, change); else change();
  }

  function restoreOffscreen() {
    if (waiting || !skipped.length) return;
    waiting = true;
    idle(() => {
      waiting = false;
      if (mustWait()) { setTimeout(restoreOffscreen, RECHECK_MS); return; }
      restoreSome();
      if (skipped.length) requestAnimationFrame(restoreOffscreen);
      else release();
    });
  }

  function setInert(part, on) {
    if (on) skipOffscreen(part);
    part.inert = on;
    restoreOffscreen();
  }

  // The closed phone drawer catches up with its data while the page is idle, not
  // in the frame that opens it.
  let drawerQueued = false;
  function layOutClosedDrawer() {
    if (drawerQueued || !document.body.matches(".mob-5tab.show-main:not(.mob-drawer-open)")) return;
    drawerQueued = true;
    idle(() => {
      drawerQueued = false;
      document.querySelector("#side-groups")?.getBoundingClientRect();
    });
  }

  // Dialogs announce themselves just before they open or close. Browsers that
  // do not send this restyle the whole page, as they always have.
  document.addEventListener("beforetoggle", (e) => {
    if (!(e.target instanceof HTMLDialogElement)) return;
    if (e.newState === "open") skipOffscreen();
    restoreOffscreen(); // closing, or it turned out not to be modal
  }, true);
  for (const type of ["transitionrun", "transitionend", "transitioncancel"]) {
    document.addEventListener(type, (e) => {
      if (e.target.id !== "app" || e.propertyName !== COLUMNS) return;
      if (type === "transitionrun") skipForResize();
      restoreOffscreen();
    });
  }
});
