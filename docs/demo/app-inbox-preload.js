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
  const TIMEOUT_MS = 10_000;
  const AGAIN_MS = 60_000; // a busy chat is not read again for every message
  const PAUSE_MS = 30_000; // after a failure: the line is slow or down

  const running = new Map(); // id → { controller, promise }
  const tried = new Map(); // id → when
  let queue = [], timer, pausedUntil = 0;

  const listShown = () => !document.hidden && (0, shared.inboxOpen)() && !(shared.inboxCur && (0, shared.inboxOneColumn)()) &&
    !(0, shared.showGitHubInbox)();
  const convOf = (id) => shared.autoData.inbox?.convs?.find((c) => c.id === id);
  // Documents are read through their own request, which can mark them read.
  const readable = (c) => !!c && c.kind !== "doc" && !running.has(c.id);
  function outdated(c) {
    const kept = shared.inboxDetails.get(c.id)?.detail.conv;
    return !kept || kept.last_at !== c.last_at || kept.preview !== c.preview;
  }

  function read(id) {
    const controller = new AbortController();
    const timeout = setTimeout(() => controller.abort(), TIMEOUT_MS);
    tried.set(id, Date.now());
    const promise = (0, shared.preloadInboxConv)(id, controller.signal).catch((err) => {
      if (running.get(id)?.controller === controller) pausedUntil = Date.now() + PAUSE_MS;
      console.debug("reading a conversation ahead:", err.message);
    }).finally(() => {
      clearTimeout(timeout);
      if (running.get(id)?.controller === controller) running.delete(id);
      pump();
    });
    running.set(id, { controller, promise });
  }
  function pump() {
    if (!queue.length) return;
    if (!listShown() || Date.now() < pausedUntil) { queue = []; return; }
    while (queue.length && running.size < AT_ONCE) {
      const c = convOf(queue.shift());
      if (readable(c)) read(c.id);
    }
  }
  function choose() {
    if (!listShown() || Date.now() < pausedUntil || navigator.connection?.saveData) return;
    const list = (0, shared.$)("#auto-body .inbox-list");
    if (!list) return;
    const view = list.getBoundingClientRect(), bottom = Math.min(view.bottom, innerHeight);
    const rows = [...list.querySelectorAll("#inbox-rows .inbox-row[data-conv]")];
    const inView = rows.filter((row) => {
      const box = row.getBoundingClientRect();
      return box.height && box.bottom > view.top && box.top < bottom;
    });
    const convs = (some) => some.map((row) => convOf(row.dataset.conv)).filter(Boolean);
    const wanted = new Set([...convs(inView).slice(0, MOST_IN_VIEW), ...convs(rows).filter((c) => c.unread && !c.muted)]);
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
  function press(id) {
    const c = convOf(id);
    // One already kept shows at once, and opening it reads it anyway.
    if (!listShown() || !readable(c) || shared.inboxDetails.has(id)) return;
    queue = [];
    read(id);
  }
  function stop(except = "") {
    clearTimeout(timer);
    queue = [];
    for (const [id, { controller }] of running) {
      if (id === except) continue;
      running.delete(id);
      tried.delete(id);
      controller.abort();
    }
  }
  // The conversation is being opened: the rest can wait, and its own read is handed over.
  function take(id) {
    stop(id);
    return running.get(id)?.promise;
  }

  document.addEventListener("pointerdown", (e) => {
    if (e.button || e.target.closest?.("[data-inbox-row-act]")) return;
    const row = e.target.closest?.("#inbox-rows .inbox-row[data-conv]");
    if (row) press(row.dataset.conv);
  }, { capture: true, passive: true });
  document.addEventListener("scroll", (e) => { if (e.target.classList?.contains("inbox-list")) look(); }, { capture: true, passive: true });
  document.addEventListener("visibilitychange", () => (document.hidden ? stop() : look()));

  const inboxPreload = { look, take, stop, reset() { stop(); tried.clear(); pausedUntil = 0; } };
});
