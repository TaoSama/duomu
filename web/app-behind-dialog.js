// Opening or closing a modal dialog, or the phone drawer, makes the browser
// restyle everything laid out on the page behind it. While that page cannot be
// used, the parts of its long lists that are off screen skip rendering; they
// come back a little at a time once it can. A parked page (app-tab-shell.js) is
// treated the same: showing it again walks everything in it that is rendered.
//
// Never leave them skipped on a page in use: skipped rows are missing from the
// accessibility tree.
duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get setInert() { return setInert; },
    get skipOffscreen() { return skipOffscreen; },
    get showParked() { return showParked; },
    get layOutClosedDrawer() { return layOutClosedDrawer; },
  };

  const LISTS = ".view:is(:not([hidden]), [data-parked]) :is(.thread, .inbox-list), .has-run #run-thread, #side-groups";
  // Kept beyond the visible part: rows this close may show a focus ring or shadow.
  const NEAR = 200;
  const IDLE_ELEMENTS = 400; // restored per idle moment
  const RECHECK_MS = 1000; // a dialog taken out of the page while open sends no event
  let skipped = [];
  const looks = new WeakMap(); // list → what the sizes of its skipped rows depend on
  let waiting = false;
  const idle = globalThis.requestIdleCallback ? (fn) => requestIdleCallback(fn, { timeout: 200 }) : (fn) => setTimeout(fn, 16);
  const pageBlocked = () => !!document.querySelector("dialog:modal, .main[inert]");

  const lookOf = (list) => {
    const root = document.documentElement;
    return [list.clientWidth, root.className, root.lang, root.dataset.theme, root.dataset.skin, root.dataset.text].join();
  };

  // Reads first, then writes: the page is laid out when a dialog opens. Skipped
  // rows keep the size the browser remembers for them (app-layout.css).
  function skipOffscreen(root = document) {
    const far = [];
    for (const list of root.querySelectorAll(LISTS)) {
      if (list.closest("dialog")) continue;
      const look = lookOf(list);
      if (looks.has(list) && looks.get(list) !== look) restore(Infinity, (row) => row.parentElement === list);
      looks.set(list, look);
      for (const row of list.children) {
        if (row.hasAttribute("data-behind")) continue;
        const box = row.getBoundingClientRect();
        if (box.height && (box.bottom <= -NEAR || box.top >= innerHeight + NEAR)) far.push(row);
      }
    }
    for (const row of far) row.setAttribute("data-behind", "");
    skipped.push(...far);
  }

  // From the newest row up. Returns whether any are left on a page in use.
  function restore(limit, due = (row) => !row.closest("[data-parked]")) {
    let done = 0;
    const kept = [];
    while (skipped.length && done < limit) {
      const row = skipped.pop();
      if (!due(row)) { kept.push(row); continue; }
      row.removeAttribute("data-behind");
      done += 1 + row.getElementsByTagName("*").length;
    }
    const more = skipped.length > 0;
    skipped = skipped.concat(kept.reverse());
    return more;
  }

  function restoreOffscreen() {
    if (waiting || !skipped.length) return;
    waiting = true;
    idle(() => {
      waiting = false;
      if (pageBlocked()) { setTimeout(restoreOffscreen, RECHECK_MS); return; }
      if (restore(IDLE_ELEMENTS)) requestAnimationFrame(restoreOffscreen);
    });
  }

  // Right before a parked page's first frame. Rows whose size may have changed
  // meanwhile come back at once, so nothing moves later.
  function showParked(view) {
    const resized = new Set([...view.querySelectorAll(LISTS)].filter((list) => looks.has(list) && looks.get(list) !== lookOf(list)));
    if (resized.size) restore(Infinity, (row) => resized.has(row.parentElement));
    restoreOffscreen();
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
  addEventListener("resize", () => restore(Infinity, () => true));
});
