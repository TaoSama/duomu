// Opening or closing a modal dialog, or the phone drawer, makes the browser
// restyle everything laid out on the page behind it. While that page cannot be
// used, the parts of its long lists that are off screen skip rendering; they
// come back a little at a time once it can.
//
// Never leave them skipped on a page in use: skipped rows are missing from the
// accessibility tree.
duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get setInert() { return setInert; },
    get layOutClosedDrawer() { return layOutClosedDrawer; },
  };

  const LISTS = ".view:not([hidden]) :is(.thread, .inbox-list), .has-run #run-thread, #side-groups";
  // Kept beyond the visible part: rows this close may show a focus ring or shadow.
  const NEAR = 200;
  const IDLE_ELEMENTS = 400; // restored per idle moment
  const RECHECK_MS = 1000; // a dialog taken out of the page while open sends no event
  const skipped = [];
  let waiting = false;
  const idle = globalThis.requestIdleCallback ? (fn) => requestIdleCallback(fn, { timeout: 200 }) : (fn) => setTimeout(fn, 16);
  const pageBlocked = () => !!document.querySelector("dialog:modal, .main[inert]");

  // Reads first, then writes: the page is laid out when a dialog opens. Skipped
  // rows keep the size the browser remembers for them (app-layout.css).
  function skipOffscreen(root = document) {
    const far = [];
    for (const list of root.querySelectorAll(LISTS)) {
      if (list.closest("dialog")) continue;
      for (const row of list.children) {
        if (row.hasAttribute("data-behind")) continue;
        const box = row.getBoundingClientRect();
        if (box.height && (box.bottom <= -NEAR || box.top >= innerHeight + NEAR)) far.push(row);
      }
    }
    for (const row of far) row.setAttribute("data-behind", "");
    skipped.push(...far);
  }

  function restore(limit) {
    let done = 0;
    while (skipped.length && done < limit) {
      const row = skipped.pop();
      row.removeAttribute("data-behind");
      done += 1 + row.getElementsByTagName("*").length;
    }
  }

  function restoreOffscreen() {
    if (waiting || !skipped.length) return;
    waiting = true;
    idle(() => {
      waiting = false;
      if (pageBlocked()) { setTimeout(restoreOffscreen, RECHECK_MS); return; }
      restore(IDLE_ELEMENTS);
      if (skipped.length) requestAnimationFrame(restoreOffscreen);
    });
  }

  function setInert(part, on) {
    if (on) skipOffscreen(part);
    part.inert = on;
    if (!on) restoreOffscreen();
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
  // The remembered sizes only hold for the width they were laid out at.
  addEventListener("resize", () => restore(Infinity));
});
