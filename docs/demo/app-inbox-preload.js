// Reads conversations while the inbox list is on screen, so opening one shows
// its messages at once. Reading ahead is only ever a GET marked prefetch: it
// must not mark anything read, move a badge or tell the other side.
duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get inboxPreload() { return inboxPreload; },
  };

  const MOST = 8; // with those off the screen; every chat on it is read
  const AT_ONCE = 2;
  const HELD_UP_MS = 300;
  const GIVEN_UP_MS = 2000; // about how long a read given up here goes on over there
  const SETTLE_MS = 300;
  const TIMEOUT_MS = 16_000; // the hub gives up a little earlier (inboxOpenWait)
  const AGAIN_MS = 60_000; // a busy chat is not read again for every message
  const PAUSE_MS = 30_000, PAUSE_MOST_MS = 10 * 60_000; // after a failure or a limit, twice as long each time in a row

  // Whatever has left the extension reaches the hub before the answer to an
  // opening does (docs/pitfall/web-latency.md). Once that has held an opening up
  // by more than HELD_UP_MS, this page reads one at a time.
  const running = new Map(); // id → { controller, on: whether Duomu handled it when asked }
  const tried = new Map(); // id → when
  let queue = [], timer, pausedUntil = 0, pauses = 0, pressed = false;
  let givenUp = 0; // still on their way, so they count
  let atOnce = AT_ONCE;
  let quickest = Infinity; // the best time of the line
  let ahead = 0; // how many reads the last opening came behind

  // An opening under way has the line to itself: a read given up here still
  // sends its answer from the extension to the hub.
  const allowed = () => !pressed && Date.now() >= pausedUntil && !(0, shared.inboxConvReading)() && !navigator.connection?.saveData && !document.hidden &&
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

  function pause() {
    if (Date.now() < pausedUntil) return; // two under way fail together
    pausedUntil = Date.now() + Math.min(PAUSE_MS * 2 ** pauses++, PAUSE_MOST_MS);
    queue = [];
  }
  // The part of an answer's time that is neither the hub's nor the extension's.
  const lineTime = (headers) => Number(/\brelay;dur=([\d.]+)/.exec(headers.get("Server-Timing") || "")?.[1]) || 0;
  function received(headers) {
    const ms = lineTime(headers);
    if (ms) quickest = Math.min(quickest, ms);
  }
  // headers: an opening's answer, or none when it did not come in time.
  function opened(headers) {
    const ms = headers ? lineTime(headers) : Infinity;
    if (ahead >= AT_ONCE && ms - quickest > HELD_UP_MS) atOnce = 1;
    ahead = 0;
  }

  function read(id) {
    const controller = new AbortController();
    const timeout = setTimeout(() => controller.abort(), TIMEOUT_MS);
    tried.set(id, Date.now());
    const read = { controller, on: !!convOf(id)?.on };
    running.set(id, read);
    (0, shared.preloadInboxConv)(id, controller.signal, received).then((limited) => {
      if (limited) pause();
      else if (Date.now() >= pausedUntil) pauses = 0;
    }).catch((err) => {
      if (running.get(id) === read) pause();
      console.debug("reading a conversation ahead:", err.message);
    }).finally(() => {
      clearTimeout(timeout);
      if (running.get(id) === read) running.delete(id);
      pump();
    });
  }
  function pump() {
    if (!queue.length) return;
    if (!allowed()) { queue = []; return; }
    while (queue.length && running.size + givenUp < atOnce) {
      const c = convOf(queue.shift());
      if (readable(c)) read(c.id);
    }
  }
  function within(row, top, bottom) {
    const box = row.getBoundingClientRect();
    return box.height && box.bottom > top && box.top < bottom;
  }
  // A list that was read again gives up only what it says is gone or switched.
  // What still waits was chosen from the list before: choose again.
  function recheck() {
    queue = [];
    for (const [id, read] of [...running]) {
      const c = convOf(id);
      if (!c || !!c.on !== read.on) drop(id);
    }
    look();
  }
  function dropOffScreen(list) {
    if (!running.size) return;
    const view = list.getBoundingClientRect(), bottom = Math.min(view.bottom, innerHeight);
    for (const [id, read] of [...running]) {
      if (read.on) continue;
      const row = [...list.querySelectorAll("#inbox-rows .inbox-row[data-conv]")].find((el) => el.dataset.conv === id);
      if (!row || !within(row, view.top, bottom)) drop(id);
    }
  }
  // Sliding on: nothing new starts, and what has left the screen is given up.
  function slid(list) {
    queue = [];
    dropOffScreen(list);
    look();
  }
  function choose() {
    if (!allowed()) return;
    const list = (0, shared.$)("#auto-body .inbox-list");
    if (!list) return;
    dropOffScreen(list); // a new message may have moved the rows
    const view = list.getBoundingClientRect(), bottom = Math.min(view.bottom, innerHeight);
    const rows = [...list.querySelectorAll("#inbox-rows .inbox-row[data-conv]")];
    const inView = rows.filter((row) => within(row, view.top, bottom));
    const convs = (some) => some.map((row) => convOf(row.dataset.conv)).filter(Boolean);
    const wanted = new Set([
      ...convs(inView).filter((c) => aheadOfView(c) || inViewOnly(c)),
      ...convs(rows).filter((c) => aheadOfView(c) && c.unread && !c.muted),
    ]);
    queue = [...wanted].slice(0, Math.max(MOST, inView.length))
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
    const read = running.get(id);
    if (!read) return;
    running.delete(id);
    tried.delete(id);
    read.controller.abort();
    givenUp++;
    setTimeout(() => { givenUp--; pump(); }, GIVEN_UP_MS);
  }
  // opening: the chat that ends it by being opened. Its own read does not stand in its way.
  function stop(opening) {
    clearTimeout(timer);
    queue = [];
    ahead = opening ? running.size + givenUp - running.has(opening) : 0;
    for (const id of [...running.keys()]) drop(id);
  }

  document.addEventListener("scroll", (e) => { if (e.target.classList?.contains("inbox-list")) slid(e.target); }, { capture: true, passive: true });
  // A finger going down may be opening a chat: nothing new gets in line before it.
  document.addEventListener("pointerdown", (e) => {
    if (!e.target.closest?.(".inbox-list")) return;
    pressed = true;
    queue = [];
  }, { capture: true, passive: true });
  for (const end of ["pointerup", "pointercancel"]) {
    document.addEventListener(end, () => {
      if (!pressed) return;
      pressed = false;
      look();
    }, { capture: true, passive: true });
  }
  document.addEventListener("visibilitychange", () => {
    pressed = false;
    if (document.hidden) stop(); else look();
  });

  const inboxPreload = { look, drop, recheck, stop, pause, opened, reset() { stop(); tried.clear(); pausedUntil = pauses = 0; } };
});
