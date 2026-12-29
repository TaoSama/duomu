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
    get skipOffscreen() { return skipOffscreen; },
    get restoreOffscreen() { return restoreOffscreen; },
    get layOutClosedDrawer() { return layOutClosedDrawer; },
  };

  const LISTS = ".view:is(:not([hidden]), [data-parked]) :is(.thread, .inbox-list), .has-run #run-thread, #side-groups";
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

  function scrollerOf(list) {
    let el = list;
    while (el && !/auto|scroll/.test(getComputedStyle(el).overflowY)) el = el.parentElement;
    return el;
  }
  // Rows laid out for another width change size when they come back. What is on
  // screen stays where it is.
  function keepPlace(list, change) {
    const scroller = scrollerOf(list), edge = scroller?.getBoundingClientRect().top;
    const first = scroller && [...list.children].find((row) => row.getBoundingClientRect().bottom > edge);
    const top = first?.getBoundingClientRect().top;
    change();
    const moved = first ? first.getBoundingClientRect().top - top : 0;
    if (Math.abs(moved) < 1) return;
    if (list.id === "super-thread") shared.mainChatScroll?.adjustBy(moved);
    else scroller.scrollTop += moved;
  }

  // The newest rows of one list. Those of a parked page stay skipped until it
  // is shown. Returns whether there were any.
  function restoreSome() {
    let at = skipped.findLastIndex((row) => !row.closest("[data-parked]"));
    if (at < 0) return false;
    const list = skipped[at].parentElement, rows = [];
    for (let elements = 0; elements < IDLE_ELEMENTS && skipped[at]?.parentElement === list; at--) {
      const [row] = skipped.splice(at, 1);
      rows.push(row);
      elements += 1 + row.getElementsByTagName("*").length;
    }
    const change = () => { for (const row of rows) row.removeAttribute("data-offscreen"); };
    if (list?.isConnected) keepPlace(list, change); else change();
    return true;
  }

  function restoreOffscreen() {
    if (waiting || !skipped.length) return;
    waiting = true;
    idle(() => {
      waiting = false;
      if (mustWait()) { setTimeout(restoreOffscreen, RECHECK_MS); return; }
      if (restoreSome()) requestAnimationFrame(restoreOffscreen);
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
  for (const type of ["transitionrun", "transitionend"]) {
    document.addEventListener(type, (e) => {
      if (e.target.id !== "app" || e.propertyName !== COLUMNS) return;
      if (type === "transitionrun") skipOffscreen();
      restoreOffscreen();
    });
  }
});
