// Reads conversations while the inbox list is on screen, so opening one shows
// its messages at once. Reading ahead is only ever a GET marked prefetch: it
// must not mark anything read, move a badge or tell the other side.
duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get inboxPreload() { return inboxPreload; },
  };

  const MOST_IN_VIEW = 4, MOST = 8, AT_ONCE = 2;
  const SETTLE_MS = 300;
  const TIMEOUT_MS = 16_000; // the hub gives up a little earlier (inboxOpenWait)
  const AGAIN_MS = 60_000; // a busy chat is not read again for every message
  const PAUSE_MS = 30_000; // after a failure: the line is slow or down

  const running = new Map(); // id → AbortController
  const tried = new Map(); // id → when
  let queue = [], timer, pausedUntil = 0;

  // An opening under way has the line to itself: a read given up here still
  // sends its answer from the extension to the hub.
  const allowed = () => Date.now() >= pausedUntil && !(0, shared.inboxConvReading)() && !navigator.connection?.saveData && !document.hidden &&
    (0, shared.inboxOpen)() && !(shared.inboxCur && (0, shared.inboxOneColumn)()) && !(0, shared.showGitHubInbox)();
  const convOf = (id) => shared.autoData.inbox?.convs?.find((c) => c.id === id);
  // Documents are read through their own request, which can mark them read.
  const readable = (c) => c && c.kind !== "doc" && !running.has(c.id);
  // A chat Duomu does not handle is read only while its row is on the screen,
  // and only where the hub answers for one.
  const aheadOfView = (c) => !!c.on, inViewOnly = (c) => !c.on && c.ext === "larkx";
  function outdated(c) {
    const kept = shared.inboxDetails.get(c.id)?.detail.conv;
    return !kept || kept.last_at !== c.last_at || kept.preview !== c.preview;
  }

  function read(id) {
    const controller = new AbortController();
    const timeout = setTimeout(() => controller.abort(), TIMEOUT_MS);
    tried.set(id, Date.now());
    running.set(id, controller);
    (0, shared.preloadInboxConv)(id, controller.signal).catch((err) => {
      if (running.get(id) === controller) pausedUntil = Date.now() + PAUSE_MS;
      console.debug("reading a conversation ahead:", err.message);
    }).finally(() => {
      clearTimeout(timeout);
      if (running.get(id) === controller) running.delete(id);
      pump();
    });
  }
  function pump() {
    if (!queue.length) return;
    if (!allowed()) { queue = []; return; }
    while (queue.length && running.size < AT_ONCE) {
      const c = convOf(queue.shift());
      if (readable(c)) read(c.id);
    }
  }
  function within(row, top, bottom) {
    const box = row.getBoundingClientRect();
    return box.height && box.bottom > top && box.top < bottom;
  }
  // Sliding on: nothing new starts, and what has left the screen is given up.
  function slid(list) {
    queue = [];
    if (running.size) {
      const view = list.getBoundingClientRect(), bottom = Math.min(view.bottom, innerHeight);
      for (const id of [...running.keys()]) {
        const c = convOf(id);
        if (c && aheadOfView(c)) continue;
        const row = [...list.querySelectorAll("#inbox-rows .inbox-row[data-conv]")].find((el) => el.dataset.conv === id);
        if (!row || !within(row, view.top, bottom)) drop(id);
      }
    }
    look();
  }
  function choose() {
    if (!allowed()) return;
    const list = (0, shared.$)("#auto-body .inbox-list");
    if (!list) return;
    const view = list.getBoundingClientRect(), bottom = Math.min(view.bottom, innerHeight);
    const rows = [...list.querySelectorAll("#inbox-rows .inbox-row[data-conv]")];
    const inView = rows.filter((row) => within(row, view.top, bottom));
    const convs = (some) => some.map((row) => convOf(row.dataset.conv)).filter(Boolean);
    const wanted = new Set([
      ...convs(inView).slice(0, MOST_IN_VIEW).filter((c) => aheadOfView(c) || inViewOnly(c)),
      ...convs(rows).filter((c) => aheadOfView(c) && c.unread && !c.muted),
    ]);
    queue = [...wanted].slice(0, MOST)
      .filter((c) => readable(c) && outdated(c) && Date.now() - (tried.get(c.id) || 0) > AGAIN_MS).map((c) => c.id);
    pump();
  }
  // The list was drawn or scrolled: once it rests, read what it shows.
  function look() {
    clearTimeout(timer);
    timer = setTimeout(() => {
      if (typeof requestIdleCallback === "function") requestIdleCallback(choose, { timeout: 1000 });
      else choose();
    }, SETTLE_MS);
  }
  function drop(id) {
    const controller = running.get(id);
    if (!controller) return;
    running.delete(id);
    tried.delete(id);
    controller.abort();
  }
  function stop() {
    clearTimeout(timer);
    queue = [];
    for (const id of [...running.keys()]) drop(id);
  }

  document.addEventListener("scroll", (e) => { if (e.target.classList?.contains("inbox-list")) slid(e.target); }, { capture: true, passive: true });
  document.addEventListener("visibilitychange", () => (document.hidden ? stop() : look()));

  const inboxPreload = { look, drop, stop, reset() { stop(); tried.clear(); pausedUntil = 0; } };
});
