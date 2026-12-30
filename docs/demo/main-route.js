// The main chat's address, in one place. The first of the page's scripts, so
// the rest only ever sees the current name.
//
// Links saved under the old name (notifications, bookmarks, Feishu cards,
// phone apps) must keep opening for good: they are renamed in the address bar
// as they arrive, keeping their parameters and their history entry.
(() => {
  "use strict";
  const HOME = "#/duomu";
  const OLD = "#/collie";
  const ENTRY = HOME + "?entry=";
  const rename = (hash, from, to) => hash === from || hash.startsWith(from + "?") ? to + hash.slice(from.length) : hash;
  const canonical = (hash) => typeof hash === "string" ? rename(hash, OLD, HOME) : hash;
  // History entries written before the rename remember addresses too.
  function canonicalState(state) {
    if (!state || typeof state !== "object") return state;
    const next = { ...state };
    for (const key of ["duomuPrev", "leaderChatHash"]) if (key in next) next[key] = canonical(next[key]);
    if (next.quickSource) next.quickSource = { ...next.quickSource, sourceHash: canonical(next.quickSource.sourceHash) };
    return next;
  }

  let arrivedByOldLink = false;
  globalThis.duomuMainRoute = {
    home: HOME,
    entryPrefix: ENTRY,
    entryLink: /^#\/duomu\?entry=(e\d+)$/,
    deliveryPrefix: HOME + "?delivery=",
    deliveryLink: /^#\/duomu\?delivery=/,
    entry: (id) => ENTRY + encodeURIComponent(id),
    canonical,
    // For another computer's page, which may still run an older version.
    compatible: (hash) => rename(hash, HOME, OLD),
    // Whether the last navigation used the old name. Asking clears it.
    takeOldLinkArrival() {
      const arrived = arrivedByOldLink;
      arrivedByOldLink = false;
      return arrived;
    },
  };

  function renameAddress() {
    const hash = canonical(location.hash);
    if (hash === location.hash) return;
    history.replaceState(canonicalState(history.state), "", hash);
    arrivedByOldLink = true;
  }
  // index.html has already renamed the address this page opened at.
  if (history.state) history.replaceState(canonicalState(history.state), "");
  addEventListener("popstate", renameAddress);
  addEventListener("hashchange", renameAddress);
  // Rename a link in a message or from the hub first: handlers match on the href, and following it
  // from the same address must not add a history entry.
  function renameLink(e) {
    const link = e.target?.closest?.(`a[href*="${OLD}"]`);
    if (!link) return;
    const href = link.getAttribute("href");
    if (href.startsWith("#")) link.setAttribute("href", canonical(href));
    else if (link.origin === location.origin && link.pathname === location.pathname) {
      const hash = canonical(link.hash);
      if (hash !== link.hash) link.hash = hash;
    }
  }
  // pointerdown and contextmenu: "copy link" and "open in new tab" too.
  for (const type of ["pointerdown", "contextmenu", "click"]) addEventListener(type, renameLink, true);
})();
