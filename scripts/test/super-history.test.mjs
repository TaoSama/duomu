import { readAppSource } from "./app-source.cjs";
import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "node:vm";
import { mainChatScrollStub } from "./main-chat-stubs.mjs";

const app = readAppSource();
const historyScrollStub = () => mainChatScrollStub({ scrollHeight: 200, clientHeight: 600, scrollTop: 0 });
const start = app.indexOf("  let older = ");
const end = app.indexOf("  // Where scroller", start);
const normStart = app.indexOf("  function normSup(");
const normEnd = app.indexOf("  const isWorker", normStart);
assert.ok(start >= 0 && end > start && normStart >= 0 && normEnd > normStart);

test("main conversation can retry the same history page after an error", async () => {
  const initial = { entries: [{ id: "latest" }], earlier: true };
  const requests = [];
  const scroller = { scrollHeight: 1000, scrollTop: 12 };
  const { canLoadOlder, loadOlder, chatEntries, receive } = vm.runInNewContext(
    [
      app.slice(normStart, normEnd),
      app.slice(start, end),
      "let sup = initial; ({ canLoadOlder, loadOlder, chatEntries, receive: (snapshot) => { sup = normSup(snapshot); } })",
    ].join("\n"),
    {
      initial, pendingSays: [], $: () => ({ parentElement: scroller }),
      view: "pane", scrollByRoute: new Map(), pinnedLocal: new Map(),
      renderSuper() {}, captureDuomuAnchor() {}, toast() {},
      mainChatScroll: historyScrollStub(),
      api(path) {
        requests.push(path);
        if (requests.length === 1) throw new Error("503 Service Unavailable");
        return { entries: [{ id: "earlier" }], more: false };
      },
    },
  );
  assert.equal(await loadOlder(), false);
  assert.equal(canLoadOlder(), true);
  assert.equal(scroller.scrollTop, 12);

  // The live window may slide forward before we retry.
  receive({ entries: [{ id: "new" }] });
  assert.equal(canLoadOlder(), true);
  assert.equal(await loadOlder(), true);
  assert.deepEqual(requests, ["/api/super/earlier?before=latest", "/api/super/earlier?before=latest"]);
  assert.deepEqual(Array.from(chatEntries(), (entry) => entry.id), ["earlier", "latest", "new"]);
  assert.equal(canLoadOlder(), false);
});

test("a topic revision clears loaded pages and rejects an in-flight stale history page", async () => {
  let release;
  const requests = [];
  const run = vm.runInNewContext(app.slice(start, end) + `
    let sup = { entries: [{ id: "latest" }], earlier: true };
    ({ loadOlder, chatHistoryRevisionChanged: invalidatePagedHistory, chatEntries });
  `, {
    pendingSays: [], view: "collie",
    $: () => ({ parentElement: { scrollHeight: 1000, scrollTop: 12 } }),
    renderSuper() {}, mainChatScroll: historyScrollStub(),
    api(path) {
      requests.push(path);
      return new Promise((resolve) => { release = resolve; });
    },
  });

  const loading = run.loadOlder();
  run.chatHistoryRevisionChanged();
  release({ entries: [{ id: "stale" }], more: false });
  assert.equal(await loading, false);
  assert.deepEqual(Array.from(run.chatEntries(), (entry) => entry.id), ["latest"]);

  release = null;
  const next = run.loadOlder();
  assert.ok(release, "a new page can load after invalidation");
  release({ entries: [{ id: "fresh" }], more: false });
  assert.equal(await next, true);
  assert.deepEqual(Array.from(run.chatEntries(), (entry) => entry.id), ["fresh", "latest"]);
  assert.equal(requests.length, 2);
});

test("approaching older history reuses one request when the reader reaches the top", async () => {
  const requests = [];
  let timer;
  let finish;
  const response = new Promise((resolve) => { finish = resolve; });
  const scroller = { scrollHeight: 1000, scrollTop: 12 };
  const run = vm.runInNewContext(app.slice(start, end) + `
    let sup = { entries: [{ id: "latest" }], earlier: true };
    ({ prefetchOlder, loadOlder, chatEntries });
  `, {
    view: "collie", pendingSays: [], AbortController,
    setTimeout(fn) { return timer = fn; },
    clearTimeout(id) { if (id === timer) timer = null; },
    $: () => ({ parentElement: scroller }), renderSuper() {}, captureDuomuAnchor() {}, console,
    mainChatScroll: historyScrollStub(),
    api(path) { requests.push(path); return response; },
  });
  run.prefetchOlder();
  run.prefetchOlder();
  await Promise.resolve();
  assert.deepEqual(requests, ["/api/super/earlier?before=latest"]);
  assert.deepEqual(Array.from(run.chatEntries(), (e) => e.id), ["latest"]);
  assert.equal(typeof timer, "function");
  const loading = run.loadOlder();
  assert.equal(timer, null, "taking over an in-flight prefetch removes the speculative timeout");
  finish({ entries: [{ id: "early" }], more: false });
  assert.equal(await loading, true);
  assert.equal(requests.length, 1);
  assert.deepEqual(Array.from(run.chatEntries(), (e) => e.id), ["early", "latest"]);
});

test("cached receipt follows a retry and rejects a superseded attempt", () => {
  const queued = { entry_id: "e1", trigger_id: "t7", state: "queued" };
  const confirmed = { ...queued, state: "in_session" };
  const oldUpdate = { entry_id: "e1", trigger_id: "t2", state: "delivered" };
  const run = vm.runInNewContext(app.slice(start, end) + `
    let sup = { entries: [] };
    older = [
      { id: "e1", trigger_id: "t2", receipt: { state: "unknown" } },
      { id: "e3", trigger_id: "t4", receipt: { state: "unknown" } },
    ];
    ({ chatEntries, receive: (late_receipts) => { sup.late_receipts = late_receipts; } });
  `, { pendingSays: [] });
  run.receive({ e1: queued, e3: queued });
  assert.deepEqual(Array.from(run.chatEntries(), (e) => [e.trigger_id, e.receipt.state]), [["t7", "queued"], ["t4", "unknown"]]);
  run.receive({ e1: oldUpdate });
  assert.equal(run.chatEntries()[0].receipt, queued);
  run.receive({ e1: confirmed });
  assert.equal(run.chatEntries()[0].receipt, confirmed);
  run.receive(undefined);
  assert.equal(run.chatEntries()[0].receipt, confirmed);
});

for (const history of [false, true]) {
  test(`a late reply clears the cached marker from ${history ? "a detached history window" : "older live entries"}`, () => {
    const run = vm.runInNewContext(app.slice(start, end) + `
      let sup = { entries: [] };
      const cached = [{ id: "e1", silent_ack: true, receipt: { state: "delivered" } }];
      if (isHistory) historyWindow = { entries: cached };
      else older = cached;
      ({ chatEntries, receive: (entries) => { sup.entries = entries; } });
    `, { pendingSays: [], isHistory: history });
    run.receive([{ id: "e4", re: { entry: "e1" } }]);
    assert.equal(run.chatEntries()[0].silent_ack, true);
    run.receive([{ id: "e5", cleared_ack: "e1" }]);
    assert.equal(run.chatEntries()[0].silent_ack, false);
    run.receive([]);
    assert.equal(run.chatEntries()[0].silent_ack, false);
    assert.equal(run.chatEntries()[0].receipt.state, "delivered");
  });
}

test("open receipt detail follows a client ID and refreshes milestones in the same state", () => {
  const begin = app.indexOf("  function receiptDetailSignature(");
  const end = app.indexOf("  async function onReceiptAction(", begin);
  assert.ok(begin >= 0 && end > begin);
  const draws = [];
  const receiptDialog = { open: true, dataset: {} };
  const run = vm.runInNewContext(app.slice(begin, end) + "({ showReceiptDetail, refreshReceiptDetail });", {
    receiptDialog, receiptSession() {}, receiptDetailTime() {}, esc() {},
    silentAck: (e) => e.silent_ack && e.receipt.state === "delivered",
    duomuDeliveryReceipts: { detail(_dialog, entry) { draws.push(entry); } },
  });
  const optimistic = { client_id: "local", receipt: { state: "sending" } };
  const accepted = { id: "e1", ...optimistic, receipt: { state: "sending", submitted: "now" } };
  run.showReceiptDetail(optimistic);
  run.refreshReceiptDetail([accepted]);
  run.refreshReceiptDetail([accepted]);
  const failed = { ...accepted, receipt: { state: "unknown" } };
  const retryable = { ...failed, receipt: { ...failed.receipt, retry: true } };
  run.refreshReceiptDetail([failed]);
  run.refreshReceiptDetail([retryable]);
  const delivered = { ...accepted, receipt: { state: "delivered" } };
  const noted = { ...delivered, silent_ack: true };
  run.refreshReceiptDetail([delivered]);
  run.refreshReceiptDetail([noted]);
  run.refreshReceiptDetail([delivered]);
  assert.deepEqual(draws, [optimistic, accepted, failed, retryable, delivered, noted, delivered]);
  assert.equal(receiptDialog.dataset.entry, "e1");
});

test("the resend response updates the cached trigger and preserves a newer SSE attempt", async () => {
  const begin = app.indexOf("  async function onReceiptAction(");
  const stop = app.indexOf("  for (const parent of", begin);
  assert.ok(begin >= 0 && stop > begin);
  const original = { id: "e1", trigger_id: "t2", receipt: { state: "unknown" } };
  const button = { dataset: { receiptAction: "resend", receiptId: "e1" } };
  let resolveRequest;
  const context = vm.createContext({
    older: [original], pendingSays: [], receiptActions: new Set(), receiptDialog: { open: false },
    api: () => new Promise((resolve) => { resolveRequest = resolve; }),
    renderSuper() {}, toast(message) { assert.fail(message); },
  });
  const onReceiptAction = vm.runInContext(app.slice(start, end) + app.slice(begin, stop) + `
    let sup = { entries: [] };
    older = globalThis.older;
    const cachedRows = chatEntries;
    ({ onReceiptAction, cachedRows, replace: (rows) => { older = rows; } });
  `, context);
  const click = () => onReceiptAction.onReceiptAction({ target: { closest: () => button } });
  const queued = { entry_id: "e1", trigger_id: "t7", state: "queued" };
  let send = click();
  resolveRequest({ receipts: [queued] });
  await send;
  assert.equal(onReceiptAction.cachedRows()[0].trigger_id, "t7");
  assert.equal(onReceiptAction.cachedRows()[0].receipt, queued);

  send = click();
  const newer = { ...original, trigger_id: "t9", receipt: { state: "in_session" } };
  onReceiptAction.replace([newer]);
  resolveRequest({ receipts: [queued] });
  await send;
  assert.equal(onReceiptAction.cachedRows()[0], newer);
});

test("a short history window exposes both page controls and can retry a failed forward page in place", async () => {
  const calls = [], renders = [];
  let release;
  const run = vm.runInNewContext(app.slice(start, end) + `
    let sup = { entries: [{ id: "e100" }], earlier: true };
    ({ loadAround, loadOlder, loadNewer, chatEntries, historyPagingHTML });
  `, {
    pendingSays: [], duomuChatUnread: { atOrAfter: (a, b) => Number(a.slice(1)) >= Number(b.slice(1)) },
    $: () => ({ parentElement: { scrollHeight: 200, clientHeight: 600, scrollTop: 0 } }),
    renderSuper: (options) => renders.push(options), captureDuomuAnchor: () => ({ anchorId: "e20" }), markProgrammaticScroll() {},
    mainChatScroll: Object.assign(historyScrollStub(), {
      captureSnapshot: () => ({ atBottom: false, anchorId: "e20", anchorOffset: 16 }),
    }),
    api(path) {
      calls.push(path);
      if (path.includes("around=")) return { entries: [{ id: "e20" }], before: "e10", after: "e30", more: true, newer: true };
      if (path.includes("before=")) return { entries: [{ id: "e9" }], before: "e9", more: false };
      return new Promise((resolve, reject) => { release = { resolve, reject }; });
    },
  });
  const html = () => run.historyPagingHTML("one message");
  await run.loadAround("e20", () => true);
  assert.match(html(), /data-load-older.*one message.*class="earlier-row newer-row".*data-load-newer/);
  await run.loadOlder();
  assert.doesNotMatch(html(), /data-load-older/);
  const pending = run.loadNewer();
  assert.match(html(), /class="earlier-row newer-row" role="status"/);
  release.reject(new Error("503"));
  await pending;
  assert.match(html(), /加载更新消息失败，重试/);
  await run.loadNewer();
  assert.equal(calls.length, 3);
  const retry = run.loadNewer(true);
  release.resolve({ entries: [{ id: "e31" }, { id: "e100" }], after: "e100", newer: false });
  await retry;
  assert.deepEqual(calls.map((url) => url.split("?")[1]), ["around=e20", "before=e10", "after=e30", "after=e30"]);
  assert.deepEqual(Array.from(run.chatEntries(), (e) => e.id), ["e9", "e20", "e31", "e100"]);
  assert.doesNotMatch(html(), /data-load-newer/);
  assert.equal(renders.at(-1).restore.anchorId, "e20");
});

test("loadOlder and loadNewer always request non-bottom anchor snapshots for pagination", async () => {
  const captureOpts = [];
  const run = vm.runInNewContext(app.slice(start, end) + `
    let sup = { entries: [{ id: "e100" }], earlier: true };
    ({ loadAround, loadOlder, loadNewer });
  `, {
    pendingSays: [], duomuChatUnread: { atOrAfter: (a, b) => Number(a.slice(1)) >= Number(b.slice(1)) },
    $: () => ({ parentElement: { scrollHeight: 520, clientHeight: 500, scrollTop: 500 } }),
    renderSuper() {}, markProgrammaticScroll() {},
    mainChatScroll: Object.assign(historyScrollStub(), {
      captureSnapshot: (opts) => {
        captureOpts.push(opts);
        return { atBottom: false, anchorId: "e20", anchorOffset: 16 };
      },
    }),
    api(path) {
      if (path.includes("around=")) return { entries: [{ id: "e20" }], before: "e10", after: "e30", more: true, newer: true };
      if (path.includes("before=")) return { entries: [{ id: "e9" }], before: "e9", more: false };
      return { entries: [{ id: "e31" }], after: "e31", newer: true };
    },
  });
  await run.loadAround("e20", () => true);
  await run.loadOlder();
  await run.loadNewer();
  assert.ok(captureOpts.length >= 2);
  assert.ok(captureOpts.every((opts) => opts && opts.allowBottom === false),
    `pagination captureSnapshot must pass { allowBottom: false }, got ${JSON.stringify(captureOpts)}`);
});

test("syncHistoryWithLive joins a compact-startup historyWindow once the full live window arrives", async () => {
  const mk = (lo, hi) => Array.from({ length: hi - lo + 1 }, (_, i) => ({ id: "e" + (lo + i) }));
  const run = vm.runInNewContext(app.slice(start, end) + `
    let sup = { entries: mk(647, 670), earlier: true };
    ({
      loadAround, syncHistoryWithLive, chatEntries,
      readingHistory: () => !!historyWindow,
      setSup: (entries) => { const prev = sup.entries; sup = { entries, earlier: true }; return syncHistoryWithLive(prev, { live: true }); },
    });
  `, {
    mk, pendingSays: [], view: "collie",
    duomuChatUnread: { atOrAfter: (a, b) => Number(a.slice(1)) >= Number(b.slice(1)) },
    $: () => ({ parentElement: { scrollHeight: 2000, clientHeight: 500, scrollTop: 0 } }),
    renderSuper() {}, mainChatScroll: historyScrollStub(),
    api: () => ({ entries: mk(576, 624), before: "e576", after: "e624", more: true, newer: true }),
  });

  await run.loadAround("e600", () => true, true, { forUnread: true });
  assert.equal(run.readingHistory(), true, "gap between startup=1 (e647..e670) and around (e576..e624) keeps historyWindow open");
  assert.equal(run.chatEntries().at(-1).id, "e624");

  const joined = run.setSup(mk(471, 670));
  assert.equal(joined, true, "full 200-entry SSE snapshot overlaps e624 and exits historyWindow");
  assert.equal(run.readingHistory(), false);
  assert.equal(run.chatEntries()[0].id, "e471");
  assert.equal(run.chatEntries().at(-1).id, "e670");
});

test("syncHistoryWithLive preserves evicted head entries in older as live slides, and detaches into historyWindow with load-newer button on a >200 disconnect gap", async () => {
  const mk = (lo, hi) => Array.from({ length: hi - lo + 1 }, (_, i) => ({ id: "e" + (lo + i) }));
  const run = vm.runInNewContext(app.slice(start, end) + `
    let sup = { entries: mk(601, 800), earlier: true };
    ({
      loadAround, syncHistoryWithLive, chatEntries, newerPagerHTML,
      readingHistory: () => !!historyWindow,
      setSup: (entries) => { const prev = sup; sup = { entries, earlier: true }; return syncHistoryWithLive(prev, { live: true }); },
    });
  `, {
    mk, pendingSays: [], view: "collie",
    duomuChatUnread: { atOrAfter: (a, b) => Number(a.slice(1)) >= Number(b.slice(1)) },
    $: () => ({ parentElement: { scrollHeight: 2000, clientHeight: 500, scrollTop: 0 } }),
    renderSuper() {}, mainChatScroll: historyScrollStub(),
    api: () => ({ entries: mk(576, 624), before: "e576", after: "e624", more: true, newer: true }),
  });

  await run.loadAround("e600", () => true, true, { forUnread: true });
  assert.equal(run.readingHistory(), false, "200-unread around joins immediately with e601..e800");
  assert.equal(run.chatEntries().length, 225);

  // Live slides forward by 5 entries: e601..e605 must move into older rather than vanish.
  run.setSup(mk(606, 805));
  assert.equal(run.chatEntries().length, 230);
  assert.equal(run.chatEntries()[0].id, "e576");
  assert.equal(run.chatEntries().find((e) => e.id === "e601")?.id, "e601");
  assert.equal(run.chatEntries().at(-1).id, "e805");

  // A >200-entry disconnect gap (e805 < e1101) preserves the reader's contiguous
  // slice as a detached historyWindow with a load-newer button instead of dropping
  // older rows or leaving a silent hole.
  const detached = run.setSup(mk(1101, 1300));
  assert.equal(detached, true);
  assert.equal(run.readingHistory(), true);
  assert.equal(run.chatEntries()[0].id, "e576");
  assert.equal(run.chatEntries().at(-1).id, "e805");
  assert.match(run.newerPagerHTML(), /data-load-newer/);
});

test("reconcileHistory judges >200 disconnect gap from pre-snapshot state, never post-write unread", () => {
  const mk = (lo, hi) => Array.from({ length: hi - lo + 1 }, (_, i) => ({ id: "e" + (lo + i) }));
  const makeHarness = ({ scrollTop = 3200, prevReadUnread = 0, preOlder = [] } = {}) => {
    const scroller = { scrollHeight: 4000, clientHeight: 800, scrollTop };
    let readUnread = prevReadUnread;
    return vm.runInNewContext(app.slice(start, end) + `
      let sup = { entries: mk(501, 700), earlier: true, read: { id: "e700", latest: "e700", unread: prevReadUnread } };
      older = preOlder;
      ({
        chatEntries, newerPagerHTML, viewerAboveBottom,
        readingHistory: () => !!historyWindow,
        reconnect(nextEntries, nextUnread, { passPre = true } = {}) {
          const prev = sup;
          const prevUnread = superRead.unread;
          const prevAboveBottom = viewerAboveBottom();
          sup = { entries: nextEntries, earlier: true, read: { id: "e700", latest: nextEntries.at(-1).id, first_unread: "e701", unread: nextUnread } };
          superRead.unread = nextUnread;
          return syncHistoryWithLive(prev, passPre ? { live: true, prevUnread, prevAboveBottom } : { live: true });
        },
      });
    `, {
      mk, pendingSays: [], view: "collie", jumpPinned: false, prevReadUnread, preOlder,
      superRead: { get unread() { return readUnread; }, set unread(v) { readUnread = v; } },
      $: () => ({ parentElement: scroller }),
      renderSuper() {}, mainChatScroll: historyScrollStub(),
    });
  };

  // 1. At bottom with 0 unread before disconnect (even with leftover `older`): follows to latest on +260!
  const atBottom = makeHarness({ scrollTop: 3200, prevReadUnread: 0, preOlder: mk(480, 500) });
  assert.equal(atBottom.reconnect(mk(761, 960), 260), false);
  assert.equal(atBottom.readingHistory(), false);
  assert.equal(atBottom.chatEntries()[0].id, "e761");
  assert.equal(atBottom.chatEntries().at(-1).id, "e960");
  assert.equal(atBottom.newerPagerHTML(), "");

  // 2. Even without explicit prevUnread option, post-receive superRead.unread MUST NOT trigger detach.
  const implicitPre = makeHarness({ scrollTop: 3200, prevReadUnread: 0 });
  assert.equal(implicitPre.reconnect(mk(761, 960), 260, { passPre: false }), false);
  assert.equal(implicitPre.readingHistory(), false);
  assert.equal(implicitPre.chatEntries().at(-1).id, "e960");

  // 3. Scrolled up with 0 unread before disconnect: preserves reading window with load-newer button.
  const scrolledUp = makeHarness({ scrollTop: 1000, prevReadUnread: 0 });
  assert.equal(scrolledUp.reconnect(mk(761, 960), 260), true);
  assert.equal(scrolledUp.readingHistory(), true);
  assert.equal(scrolledUp.chatEntries().at(-1).id, "e700");
  assert.match(scrolledUp.newerPagerHTML(), /data-load-newer/);

  // 4. Already had unread before disconnect (even if near bottom): preserves reading window.
  const hadUnread = makeHarness({ scrollTop: 3200, prevReadUnread: 50 });
  assert.equal(hadUnread.reconnect(mk(761, 960), 310), true);
  assert.equal(hadUnread.readingHistory(), true);
  assert.equal(hadUnread.chatEntries().at(-1).id, "e700");
  assert.match(hadUnread.newerPagerHTML(), /data-load-newer/);
});

test("segmentsConnect requires real overlap or explicit server continuity and refuses tail regression", () => {
  const mk = (lo, hi) => Array.from({ length: hi - lo + 1 }, (_, i) => ({ id: "e" + (lo + i) }));
  const { segmentsConnect } = vm.runInNewContext(app.slice(start, end) + "({ segmentsConnect });", {
    pendingSays: [],
  });
  assert.equal(segmentsConnect(
    { entries: mk(576, 624), after: "e624", newer: true },
    { entries: mk(601, 800), before: "e601", after: "e800", more: true },
  ), true, "genuine overlap connects");
  assert.equal(segmentsConnect(
    { entries: mk(676, 820), after: "e820", newer: false },
    { entries: mk(921, 1120), before: "e921", after: "e1120", more: true },
  ), false, "stale newer:false must NOT bridge a gap when right.more is true");
  assert.equal(segmentsConnect(
    { entries: mk(676, 844), after: "e844", newer: true },
    { entries: mk(741, 820), before: "e741", after: "e820", more: true },
  ), false, "must NOT connect into a stale snapshot whose tail regresses left.after");
  assert.equal(segmentsConnect(
    { entries: mk(1, 50), after: "e50", newer: true },
    { entries: mk(1, 120), before: "e1", after: "e120", more: false },
  ), true, "server more:false connects");
  assert.equal(segmentsConnect(
    { entries: mk(1, 50), after: "e50", newer: false },
    { entries: [], before: "", after: "", more: false },
  ), true, "empty right with left.newer:false connects");
});

test("reconcileAuthPrincipal clears main-chat history on principal switch and keeps same-principal relogin intact", () => {
  const authStart = app.indexOf("  let superRead = duomuChatUnread.create();");
  const authEnd = app.indexOf("  let readPlacement =", authStart);
  assert.ok(authStart >= 0 && authEnd > authStart);
  const { readFileSync } = process.getBuiltinModule("node:fs");
  const unreadSrc = readFileSync(new URL("../../web/chat-unread.js", import.meta.url), "utf8");
  const ctx = vm.createContext({
    window: {},
    pendingSays: [{ client_id: "c1", text: "alice pending" }],
    olderPrefetch: { cancel() {} },
  });
  vm.runInContext(unreadSrc, ctx);
  ctx.duomuChatUnread = ctx.window.duomuChatUnread;
  const run = vm.runInContext(
    app.slice(start, end) + "\n" + app.slice(authStart, authEnd) + `
      let sup = { router: { status: "idle" }, entries: [{ id: "e10", role: "user", text: "alice" }], earlier: true };
      const chatHistoryRevisionChanged = invalidatePagedHistory;
      older = [{ id: "e9", role: "collie", text: "alice older" }];
      historyWindow = { entries: [{ id: "e5", role: "user", text: "alice hist" }], before: "e5", after: "e5", more: true, newer: true };
      superRead.receive({ id: "e8", latest: "e10", first_unread: "e9", unread: 2 });
      ({
        reconcileAuthPrincipal,
        snapshot: () => ({
          entries: chatEntries().map((e) => e.id),
          supEntries: sup.entries.map((e) => e.id),
          olderLen: older.length,
          readingHistory: !!historyWindow,
          read: superRead.read,
          pendingLen: pendingSays.length,
        }),
      });
    `,
    ctx,
  );

  // Initial login as alice records principal without wiping existing state.
  assert.equal(run.reconcileAuthPrincipal("alice"), false);
  assert.equal(run.snapshot().readingHistory, true);
  assert.equal(run.snapshot().olderLen, 1);

  // Same principal re-logging in after 401 keeps history/older/sup intact.
  assert.equal(run.reconcileAuthPrincipal("alice"), false);
  assert.equal(run.snapshot().readingHistory, true);
  assert.deepEqual(Array.from(run.snapshot().supEntries), ["e10"]);
  assert.equal(run.snapshot().read?.id, "e8");

  // Switching to bob clears historyWindow, older, sup.entries, pendingSays, and superRead.
  assert.equal(run.reconcileAuthPrincipal("bob"), true);
  const afterBob = run.snapshot();
  assert.equal(afterBob.readingHistory, false);
  assert.equal(afterBob.olderLen, 0);
  assert.deepEqual(Array.from(afterBob.supEntries), []);
  assert.deepEqual(Array.from(afterBob.entries), []);
  assert.equal(afterBob.read, null);
  assert.equal(afterBob.pendingLen, 0);
});

test("randomized 250-group property test: open/close/burst(1..400)/disconnect/reconnect/loadOlder/loadNewer never drops ranges or advances read cursor", async () => {
  const { readFileSync } = process.getBuiltinModule("node:fs");
  const unreadSrc = readFileSync(new URL("../../web/chat-unread.js", import.meta.url), "utf8");
  const unreadWin = {};
  vm.runInNewContext(unreadSrc, { window: unreadWin });
  const duomuChatUnread = unreadWin.duomuChatUnread;

  // Mulberry32 deterministic PRNG so failures are 100% reproducible.
  const makeRng = (seed) => {
    let s = seed >>> 0;
    return () => {
      s = (s + 0x6D2B79F5) >>> 0;
      let t = Math.imul(s ^ (s >>> 15), 1 | s);
      t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
      return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
    };
  };
  const randInt = (rng, lo, hi) => lo + Math.floor(rng() * (hi - lo + 1));

  const GROUPS = 250;
  for (let g = 0; g < GROUPS; g++) {
    const rng = makeRng(20261230 + g * 7919);
    const useIdGaps = g % 2 === 1;
    const initRead = randInt(rng, 250, 750);
    const initUnread = randInt(rng, 0, 220);
    const entries = [];
    const indexById = new Map();
    let nextIdNum = 0;
    const pushEntry = (tag) => {
      nextIdNum += 1 + (useIdGaps && rng() < 0.15 ? randInt(rng, 1, 3) : 0);
      const id = "e" + nextIdNum;
      indexById.set(id, entries.length);
      entries.push({ id, role: entries.length % 2 === 0 ? "user" : "collie", text: tag + id });
      return id;
    };
    for (let i = 0; i < initRead + initUnread; i++) pushEntry("m");
    let serverReadIdx = initRead - 1;
    const serverReadNum = () => (serverReadIdx >= 0 ? Number(entries[serverReadIdx].id.slice(1)) : 0);
    const readObj = () => {
      const unread = Math.max(0, entries.length - (serverReadIdx + 1));
      return {
        id: serverReadIdx >= 0 ? entries[serverReadIdx].id : "",
        latest: entries.at(-1)?.id || "",
        first_unread: unread > 0 ? entries[serverReadIdx + 1].id : "",
        unread,
      };
    };
    const serverSnap = (startup = false) => {
      let es = entries.slice(-200);
      let earlier = entries.length > 200;
      if (startup && es.length > 24) { es = es.slice(-24); earlier = true; }
      return { entries: es.map((e) => ({ ...e })), earlier, read: readObj(), workers: [], pending: [], other_pending: [], pinned: [], inbox_pending: [], router: { status: "idle" } };
    };
    const serverEarlier = (url) => {
      const q = new URL("http://x" + url).searchParams;
      const num = (v) => Number(String(v || "").match(/^e(\d+)$/)?.[1] || 0);
      const around = num(q.get("around")), after = num(q.get("after")), before = num(q.get("before"));
      let slice = [], more = false, newer = false;
      if (around > 0) {
        const idx = entries.findIndex((e) => num(e.id) === around);
        if (idx >= 0) {
          const lo = Math.max(0, idx - 24), hi = Math.min(entries.length, idx + 25);
          slice = entries.slice(lo, hi); more = lo > 0; newer = hi < entries.length;
        }
      } else if (after > 0) {
        const lo = entries.findIndex((e) => num(e.id) > after);
        if (lo >= 0) {
          const hi = Math.min(entries.length, lo + 120);
          slice = entries.slice(lo, hi); newer = hi < entries.length;
        }
      } else if (before > 0) {
        const hi = entries.findIndex((e) => num(e.id) >= before);
        const end = hi < 0 ? entries.length : hi;
        const lo = Math.max(0, end - 120);
        slice = entries.slice(lo, end); more = lo > 0;
      }
      return { entries: slice.map((e) => ({ ...e })), more, newer, before: slice[0]?.id || "", after: slice.at(-1)?.id || "" };
    };

    let savedSnap = null;
    let client = null;
    let connected = false;
    let readingAbove = false;
    let anchorId = "";

    const createClient = () => {
      const superRead = duomuChatUnread.create();
      const scroller = { scrollHeight: 4000, clientHeight: 800, scrollTop: 1000 };
      const ctx = vm.createContext({
        pendingSays: [], view: "collie", AT_BOTTOM_PX: 24,
        jumpPinned: false, scroller,
        duomuChatUnread, superRead,
        scrollByRoute: new Map(), pinnedLocal: new Map(),
        $: () => ({ parentElement: scroller }),
        renderSuper() {}, captureDuomuAnchor() {}, toast() {},
        mainChatScroll: historyScrollStub(),
        api: (url) => serverEarlier(url),
        AbortController, setTimeout, clearTimeout, console,
      });
      const api = vm.runInContext(
        [
          app.slice(normStart, normEnd),
          app.slice(start, end),
          `let sup = { entries: [], earlier: false, workers: [], pending: [], other_pending: [], pinned: [], router: { status: "idle" } };
          ({
            get sup() { return sup; },
            get older() { return older; },
            get readingHistory() { return !!historyWindow; },
            get superRead() { return superRead; },
            setAbove: (v) => { scroller.scrollTop = v ? 1000 : 3200; jumpPinned = !!v; },
            loadSnap: (snap) => {
              sup = normSup(snap, { live: false });
              superRead.receive(sup.read);
            },
            applySnapshot: (snap, opts = {}) => {
              const prev = sup;
              const prevUnread = superRead.unread;
              const prevAboveBottom = viewerAboveBottom();
              sup = normSup(snap, { reconcileHistory: false });
              superRead.receive(sup.read);
              return syncHistoryWithLive(prev, { ...opts, prevUnread, prevAboveBottom });
            },
            loadAround, loadOlder, loadNewer, bridgeUnreadHistory, chatEntries, newerPagerHTML,
            saveSnap: () => {
              const es = sup.entries.slice(-80);
              return { ...sup, read: superRead.read, entries: es, earlier: sup.earlier || es.length < sup.entries.length };
            },
          });`,
        ].join("\n"),
        ctx,
      );
      return api;
    };

    const settleMicrotasks = async () => {
      for (let k = 0; k < 8; k++) await new Promise((r) => setImmediate(r));
    };

    const openPage = async () => {
      client = createClient();
      const useSnap = !!savedSnap;
      if (useSnap) {
        client.loadSnap(JSON.parse(JSON.stringify(savedSnap)));
        const r = client.superRead.read;
        readingAbove = (r?.unread || 0) > 0;
        client.setAbove(readingAbove);
        if (r?.unread > 0) {
          const target = r.id || r.first_unread;
          anchorId = target;
          if (!client.chatEntries().some((e) => e.id === target)) {
            await client.loadAround(target, () => true, true, { forUnread: true });
          }
        } else {
          anchorId = "";
        }
        // Occasionally trigger user paging before the live snapshot arrives.
        if (rng() < 0.25 && client.readingHistory) await client.loadNewer(true);
        else if (rng() < 0.2) await client.loadOlder();
        client.applySnapshot(serverSnap(false), { live: true, fromSnap: true });
        await settleMicrotasks();
      } else {
        const compact = serverSnap(true);
        client.applySnapshot(compact, { live: false, fromSnap: false });
        const r = client.superRead.read;
        readingAbove = (r?.unread || 0) > 0;
        client.setAbove(readingAbove);
        if (r?.unread > 0) {
          const target = r.id || r.first_unread;
          anchorId = target;
          if (!client.chatEntries().some((e) => e.id === target)) {
            await client.loadAround(target, () => true, true, { forUnread: true });
          }
        } else {
          anchorId = "";
        }
        client.applySnapshot(serverSnap(false), { live: true, fromSnap: false });
        await settleMicrotasks();
      }
      connected = true;
    };

    const checkInvariants = (stepDesc) => {
      if (!client) return;
      const list = client.chatEntries();
      const idxs = list.map((e) => indexById.get(e.id));
      // 1. Strict server-order contiguity: zero silent gaps, zero duplicates.
      for (let i = 0; i < idxs.length; i++) {
        assert.notEqual(idxs[i], undefined, `group ${g} (${stepDesc}): unknown entry ${list[i]?.id}`);
        if (i > 0) {
          assert.equal(idxs[i], idxs[i - 1] + 1,
            `group ${g} (${stepDesc}): non-contiguous entries ${list[i - 1].id} (idx ${idxs[i - 1]}) -> ${list[i].id} (idx ${idxs[i]})`);
        }
      }
      // 2. When connected and not showing latest server entry, load-newer button MUST be present.
      const latestIdx = entries.length - 1;
      if (connected && idxs.length > 0 && idxs.at(-1) < latestIdx) {
        assert.match(client.newerPagerHTML(), /data-load-newer/,
          `group ${g} (${stepDesc}): tail ${list.at(-1).id} < latest ${entries[latestIdx].id} without load-newer button`);
      }
      // 3. Read cursor must NEVER jump ahead of serverReadCursor.
      const curReadId = Number(String(client.superRead.read?.id || "").slice(1) || 0);
      const pendingId = Number(String(client.superRead.pending || "").slice(1) || 0);
      assert.ok(curReadId <= serverReadNum(),
        `group ${g} (${stepDesc}): read cursor e${curReadId} advanced past e${serverReadNum()}`);
      assert.equal(pendingId, 0,
        `group ${g} (${stepDesc}): pending read cursor e${pendingId} must not advance without user seeing messages`);
      // 4. If anchored while reading, the anchor entry must still be present in chatEntries().
      if (anchorId && readingAbove) {
        assert.ok(list.some((e) => e.id === anchorId),
          `group ${g} (${stepDesc}): reading anchor ${anchorId} vanished (range ${list[0]?.id}..${list.at(-1)?.id})`);
      }
    };

    await openPage();
    checkInvariants("init-open");

    const ops = ["burst", "disconnect", "reconnect", "loadOlder", "loadNewer", "closeAndReopen"];
    const stepCount = randInt(rng, 10, 14);
    for (let s = 0; s < stepCount; s++) {
      const op = ops[randInt(rng, 0, ops.length - 1)];
      if (op === "burst") {
        const n = randInt(rng, 1, 400);
        for (let i = 0; i < n; i++) pushEntry("b");
        if (client && connected) {
          client.applySnapshot(serverSnap(false), { live: true });
          await settleMicrotasks();
        }
        checkInvariants(`step ${s}: burst(${n}, conn=${connected})`);
      } else if (op === "disconnect") {
        connected = false;
        checkInvariants(`step ${s}: disconnect`);
      } else if (op === "reconnect") {
        if (client) {
          connected = true;
          client.applySnapshot(serverSnap(false), { live: true });
          await settleMicrotasks();
        }
        checkInvariants(`step ${s}: reconnect`);
      } else if (op === "loadOlder") {
        if (client) {
          readingAbove = true;
          client.setAbove(true);
          if (!anchorId && client.chatEntries().length) anchorId = client.chatEntries()[0].id;
          await client.loadOlder();
        }
        checkInvariants(`step ${s}: loadOlder`);
      } else if (op === "loadNewer") {
        if (client && client.readingHistory) {
          await client.loadNewer(true);
        }
        checkInvariants(`step ${s}: loadNewer`);
      } else if (op === "closeAndReopen") {
        if (client) {
          savedSnap = client.saveSnap();
          client = null;
          connected = false;
        }
        if (rng() < 0.75) {
          const n = randInt(rng, 1, 400);
          for (let i = 0; i < n; i++) pushEntry("c");
        }
        await openPage();
        checkInvariants(`step ${s}: closeAndReopen`);
      }
    }
  }
});

test("syncHistoryWithLive auto-bridges a bounded unread gap but leaves deep search history windows untouched", async () => {
  const mk = (lo, hi) => Array.from({ length: hi - lo + 1 }, (_, i) => ({ id: "e" + (lo + i) }));
  const calls = [];
  const run = vm.runInNewContext(app.slice(start, end) + `
    let sup = { entries: mk(827, 850), earlier: true };
    ({
      loadAround, syncHistoryWithLive, chatEntries,
      readingHistory: () => !!historyWindow,
      setSup: (entries) => { const prev = sup.entries; sup = { entries, earlier: true }; return syncHistoryWithLive(prev, { live: true }); },
    });
  `, {
    mk, pendingSays: [], view: "collie",
    duomuChatUnread: { atOrAfter: (a, b) => Number(a.slice(1)) >= Number(b.slice(1)) },
    $: () => ({ parentElement: { scrollHeight: 2000, clientHeight: 500, scrollTop: 0 } }),
    renderSuper() {}, mainChatScroll: historyScrollStub(),
    api(path) {
      calls.push(path);
      if (path.includes("around=e600")) return { entries: mk(576, 624), before: "e576", after: "e624", more: true, newer: true };
      if (path.includes("after=e624")) return { entries: mk(625, 744), before: "e625", after: "e744", more: true, newer: true };
      if (path.includes("around=e50")) return { entries: mk(26, 74), before: "e26", after: "e74", more: true, newer: true };
      throw new Error("unexpected path " + path);
    },
  });

  // Unread open with 200 unread + 50 events: live window starts at e651, gap e625..e650 is bridged automatically.
  await run.loadAround("e600", () => true, true, { forUnread: true });
  run.setSup(mk(651, 850));
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(run.readingHistory(), false, "unread gap bridges into live window");
  assert.equal(run.chatEntries()[0].id, "e576");
  assert.equal(run.chatEntries().at(-1).id, "e850");
  assert.deepEqual(calls, ["/api/super/earlier?around=e600", "/api/super/earlier?after=e624"]);

  // Deep non-unread jump (search / quote) must NOT auto-bridge when new live SSE frames arrive.
  await run.loadAround("e50", () => true);
  assert.equal(run.readingHistory(), true);
  run.setSup(mk(652, 851));
  await new Promise((r) => setImmediate(r));
  assert.equal(run.readingHistory(), true, "deep history jump remains bounded");
  assert.equal(calls.length, 3);
});

test("openSuperRead cancels navigation, preserves unread, and toasts localized hint when loadAround fails", async () => {
  const { readFileSync } = await import("node:fs");
  const unreadSrc = readFileSync(new URL("../../web/chat-unread.js", import.meta.url), "utf8");
  const i18nSrc = readFileSync(new URL("../../web/i18n.js", import.meta.url), "utf8");
  const i18nChatSrc = readFileSync(new URL("../../web/i18n-chat.js", import.meta.url), "utf8");
  const openStart = app.indexOf("  function superMessage(");
  const openEnd = app.indexOf("  function answersPending(", openStart);
  const stageStart = app.indexOf("  function superJumpStage(");
  const stageEnd = app.indexOf("  function superJumpPointsUp(", stageStart);
  assert.ok(openStart >= 0 && openEnd > openStart && stageStart >= 0 && stageEnd > stageStart);

  function buildHarness({ view = "collie", parked = false, lang = "zh", aroundResult = "error", entries = ["e701", "e900"], domEntries = entries } = {}) {
    const toasts = [];
    const navOps = [];
    let markReadCalls = 0;
    let jumpUpdates = 0;
    const rows = domEntries.map((id, i) => ({
      dataset: { id },
      getBoundingClientRect: () => ({ top: 100 + i * 40, bottom: 136 + i * 40 }),
    }));
    const sc = { scrollTop: 500, scrollHeight: 1200, clientHeight: 600, getBoundingClientRect: () => ({ top: 0 }) };
    const ctx = vm.createContext({
      window: {},
      CSS: { escape: (s) => s },
      localStorage: { getItem: () => lang, setItem() {}, removeItem() {} },
      document: { documentElement: { lang: "", dataset: {} } },
      navigator: { language: lang === "en" ? "en-US" : "zh-CN", languages: [lang === "en" ? "en-US" : "zh-CN"] },
      pendingSays: [],
      view,
      tabShell: { isParked: (k) => k === "chat" && parked },
      scrollByRoute: new Map(),
      readOpenPending: true,
      runs: { folded: new Set() },
      sup: { entries: entries.map((id) => ({ id, role: "collie", text: id })), earlier: true },
      $: (sel) => {
        if (sel === "#super-thread") return { parentElement: sc, querySelectorAll: () => rows, querySelector: () => null };
        const m = sel.match(/data-id="([^"]+)"/);
        if (m) return rows.find((r) => r.dataset.id === m[1]) || null;
        return null;
      },
      viewScroller: () => sc,
      duomuAnchorElement: () => null,
      renderSuper() {},
      markSuperRead() { markReadCalls++; },
      updateSuperJump() { jumpUpdates++; },
      toast(msg, kind, opts) { toasts.push({ msg, kind, opts }); },
      api(path) {
        if (aroundResult === "error") throw new Error("HTTP 502");
        if (aroundResult === "empty") return { entries: [], more: false, newer: false };
        return { entries: [{ id: "e600", role: "collie" }, { id: "e601", role: "collie" }], before: "e600", after: "e601", more: true, newer: true };
      },
      mainChatScroll: {
        navigating: false,
        beginNavigation(kind) { const token = { kind, cancelled: false }; navOps.push(["begin", kind]); return token; },
        valid(token) { return !!token && !token.cancelled; },
        cancelNavigation(token) { token.cancelled = true; navOps.push(["cancel"]); },
        async scrollToTarget(_token, spec) { navOps.push(["scroll", spec.el?.dataset?.id || ""]); return { cancelled: false }; },
        land(_token, landing) { navOps.push(["land", landing.mode, landing.id || ""]); return true; },
        landSnapshot(_token, snap) { navOps.push(["landSnapshot", snap.anchorId || ""]); return true; },
      },
    });
    vm.runInContext(unreadSrc, ctx);
    vm.runInContext("var duomuChatUnread = window.duomuChatUnread;", ctx);
    vm.runInContext(i18nSrc, ctx);
    vm.runInContext(i18nChatSrc, ctx);
    vm.runInContext("var DuomuI18n = globalThis.DuomuI18n;", ctx);
    const api = vm.runInContext(
      app.slice(start, end) + "\n" + app.slice(openStart, openEnd) + `
      const superRead = duomuChatUnread.create();
      superRead.receive({ id: "e600", first_unread: "e601", latest: "e900", unread: 300 });
      ({ openSuperRead, loadSuperReadAnchor, superRead, readingHistory: () => !!historyWindow });
      `,
      ctx,
    );
    return { ...api, toasts, navOps, get markReadCalls() { return markReadCalls; }, get jumpUpdates() { return jumpUpdates; } };
  }

  // 1. >200 unread failure in visible Chinese chat: cancel navigation, hold unread, show zh hint.
  const zh = buildHarness({ view: "collie", lang: "zh", aroundResult: "error" });
  const zhRes = await zh.openSuperRead(null, false);
  assert.equal(zhRes, false, "openSuperRead should report failure when loadAround returns false");
  assert.deepEqual(zh.navOps, [["begin", "open-read"], ["cancel"]], "must cancel navigation without scrolling or landing");
  assert.equal(zh.markReadCalls, 0, "must not mark read on loadAround failure");
  assert.equal(zh.superRead.unread, 300, "unread count must stay intact");
  assert.equal(zh.superRead.skippedUnread?.unreadFirstId, "e601", "unread anchor must stay protected against bottom markRead");
  assert.equal(zh.superRead.seeLatest(), false, "seeLatest must be blocked while unread anchor failed to load");
  assert.equal(zh.toasts.length, 1);
  assert.match(zh.toasts[0].msg, /未读.*失败|保留未读/);
  assert.equal(zh.toasts[0].kind, "attn");

  // 2. English locale produces English hint.
  const en = buildHarness({ view: "collie", lang: "en", aroundResult: "error" });
  assert.equal(await en.openSuperRead(null, false), false);
  assert.equal(en.toasts.length, 1);
  assert.match(en.toasts[0].msg, /unread/i);
  assert.match(en.toasts[0].msg, /failed|retry/i);

  // 3. Parked mobile 5-tab warm failure must NOT bleed toast onto another visible tab.
  const parked = buildHarness({ view: "today", parked: true, lang: "zh", aroundResult: "error" });
  assert.equal(await parked.openSuperRead(null, false), false);
  assert.equal(parked.toasts.length, 0, "parked chat warm failure must not toast onto unrelated tab");
  assert.deepEqual(parked.navOps, [["begin", "open-read"], ["cancel"]]);
  assert.equal(parked.superRead.unread, 300);

  // 4. missingFirstUnread branch (read.id in DOM via detached history window, first_unread missing) also cancels on failure.
  const missFirst = buildHarness({ view: "collie", lang: "zh", aroundResult: "error", entries: ["e701", "e900"], domEntries: ["e600"] });
  assert.equal(await missFirst.openSuperRead(null, false), false);
  assert.deepEqual(missFirst.navOps, [["begin", "open-read"], ["cancel"]]);
  assert.equal(missFirst.markReadCalls, 0);
  assert.equal(missFirst.superRead.unread, 300);

  // 5. restoreSaved branch also cancels navigation when loadAround fails.
  const restore = buildHarness({ view: "collie", lang: "zh", aroundResult: "error" });
  const saved = { atBottom: false, anchorId: "e500", anchorOffset: 10, history: true, readId: "e600", firstUnread: "e601" };
  assert.equal(await restore.openSuperRead(saved, false), false);
  assert.deepEqual(restore.navOps, [["begin", "open-read"], ["cancel"]]);

  // 6. Missing entry (loadAround returns null) still falls back to nearest surviving message.
  const gone = buildHarness({ view: "collie", lang: "zh", aroundResult: "empty" });
  await gone.openSuperRead(null, false);
  assert.equal(gone.navOps.some((op) => op[0] === "land" && op[1] === "anchor" && op[2] === "e701"), true,
    "missing target (null) must retain fallback to nearest surviving row");
});

test("SE30-01 P1-1 & P1-2: hanging loadAround protects unread before response and times out; in-window first_unread still positions", async () => {
  const { readFileSync } = await import("node:fs");
  const unreadSrc = readFileSync(new URL("../../web/chat-unread.js", import.meta.url), "utf8");
  const i18nSrc = readFileSync(new URL("../../web/i18n.js", import.meta.url), "utf8");
  const i18nChatSrc = readFileSync(new URL("../../web/i18n-chat.js", import.meta.url), "utf8");
  const openStart = app.indexOf("  function superMessage(");
  const openEnd = app.indexOf("  function answersPending(", openStart);
  const stageStart = app.indexOf("  function superJumpStage(");
  const stageEnd = app.indexOf("  function superJumpPointsUp(", stageStart);
  assert.ok(openStart >= 0 && openEnd > openStart && stageStart >= 0 && stageEnd > stageStart);

  function buildClockHarness({
    entries = ["e681", "e880"],
    domEntries = entries,
    read = { id: "e600", first_unread: "e601", latest: "e880", unread: 280 },
    mode = "hang",
  } = {}) {
    let now = 0, tid = 0;
    const timers = new Map();
    const signals = [];
    const activeToasts = new Set();
    const toastLog = [];
    const navOps = [];
    let currentNav = null;
    const rows = domEntries.map((id, i) => ({
      dataset: { id },
      getBoundingClientRect: () => ({ top: 100 + i * 40, bottom: 136 + i * 40 }),
    }));
    const sc = { scrollTop: 500, scrollHeight: 1200, clientHeight: 600, getBoundingClientRect: () => ({ top: 0 }) };
    const ctx = vm.createContext({
      window: {},
      CSS: { escape: (s) => s },
      AbortController,
      setTimeout: (fn, ms = 0) => { const id = ++tid; timers.set(id, { fn, at: now + ms }); return id; },
      clearTimeout: (id) => { timers.delete(id); },
      localStorage: { getItem: () => "zh", setItem() {}, removeItem() {} },
      document: { documentElement: { lang: "", dataset: {} } },
      navigator: { language: "zh-CN", languages: ["zh-CN"] },
      pendingSays: [],
      view: "collie",
      tabShell: { isParked: () => false },
      scrollByRoute: new Map(),
      readOpenPending: true,
      runs: { folded: new Set() },
      sup: { entries: entries.map((id) => ({ id, role: "collie", text: id })), earlier: true },
      $: (sel) => {
        if (sel === "#super-thread") return { parentElement: sc, querySelectorAll: () => rows, querySelector: () => null };
        const m = sel.match(/data-id="([^"]+)"/);
        if (m) return rows.find((r) => r.dataset.id === m[1]) || null;
        return null;
      },
      viewScroller: () => sc,
      duomuAnchorElement: () => null,
      renderSuper() {},
      markSuperRead() {},
      updateSuperJump() {},
      toast(msg, kind, opts) {
        const rec = { msg, kind, opts, closed: false };
        toastLog.push(rec);
        activeToasts.add(rec);
        return () => { rec.closed = true; activeToasts.delete(rec); };
      },
      api(_path, opts) {
        if (opts?.signal) signals.push(opts.signal);
        if (mode === "error") return Promise.reject(new Error("HTTP 502"));
        return new Promise((_resolve, reject) => {
          opts?.signal?.addEventListener?.("abort", () => reject(Object.assign(new Error("aborted"), { name: "AbortError" })), { once: true });
        });
      },
      mainChatScroll: {
        get navigating() { return !!currentNav && !currentNav.cancelled; },
        beginNavigation(kind) {
          if (currentNav) currentNav.cancelled = true;
          const token = { kind, cancelled: false };
          currentNav = token;
          navOps.push(["begin", kind]);
          return token;
        },
        valid(token) { return !!token && currentNav === token && !token.cancelled; },
        cancelNavigation(token) {
          if (!token || currentNav === token) { if (currentNav) currentNav.cancelled = true; currentNav = null; }
          navOps.push(["cancel"]);
        },
        async scrollToTarget(_token, spec) { navOps.push(["scroll", spec.el?.dataset?.id || ""]); return { cancelled: false }; },
        land(_token, landing) { currentNav = null; navOps.push(["land", landing.mode, landing.id || ""]); return true; },
        landSnapshot(_token, snap) { currentNav = null; navOps.push(["landSnapshot", snap.anchorId || ""]); return true; },
      },
    });
    vm.runInContext(unreadSrc, ctx);
    vm.runInContext("var duomuChatUnread = window.duomuChatUnread;", ctx);
    vm.runInContext(i18nSrc, ctx);
    vm.runInContext(i18nChatSrc, ctx);
    vm.runInContext("var DuomuI18n = globalThis.DuomuI18n;", ctx);
    const api = vm.runInContext(
      app.slice(start, end) + "\n" + app.slice(stageStart, stageEnd) + "\n" + app.slice(openStart, openEnd) + `
      var superJumpBack = null;
      function superAtBottom() { return false; }
      const superRead = duomuChatUnread.create();
      superRead.receive(${JSON.stringify(read)});
      ({
        openSuperRead, loadSuperReadAnchor, superRead,
        stage: () => superJumpStage(viewScroller(), null),
        cancelUserScroll: () => { if (mainChatScroll.navigating) mainChatScroll.cancelNavigation(); },
        get unreadLoadPending() { return typeof unreadLoadPending !== "undefined" ? unreadLoadPending : undefined; },
        set unreadLoadPending(v) { if (typeof unreadLoadPending !== "undefined") unreadLoadPending = v; },
      });
      `,
      ctx,
    );
    async function advance(ms) {
      now += ms;
      for (;;) {
        const next = [...timers.entries()].filter(([, t]) => t.at <= now).sort((a, b) => a[1].at - b[1].at)[0];
        if (!next) break;
        timers.delete(next[0]);
        next[1].fn();
        for (let i = 0; i < 6; i++) await Promise.resolve();
      }
    }
    return { ...api, advance, signals, activeToasts, toastLog, navOps };
  }

  // P1-1a: Hanging request protects unread BEFORE response arrives, keeps button in normal "unread" stage
  // while loading (no flash of "unread-return" pill), does NOT time out at 12s, and times out at 30s with hint.
  const hang = buildClockHarness({ mode: "hang" });
  const pending = hang.openSuperRead(null, false);
  await Promise.resolve();
  assert.equal(hang.superRead.skippedUnread?.unreadFirstId, "e601", "must protect unread before loadAround settles");
  assert.equal(hang.stage(), "unread", "jump button must NOT flash unread-return pill before positioning finishes");
  assert.equal(hang.superRead.seeLatest(), false, "scrolling to bottom during hang must not clear unread");
  assert.equal(hang.superRead.unread, 280);
  await hang.advance(12_000);
  assert.equal(hang.signals[0]?.aborted, false, "12s slow network must not time out prematurely under 30s cap");
  await hang.advance(18_500);
  assert.equal(await pending, false, "hanging loadAround must time out at 30s as failure");
  assert.equal(hang.signals[0]?.aborted, true, "timeout must abort hanging request signal");
  assert.equal(hang.stage(), "unread-return", "after failure/timeout, button enters unread-return stage");
  assert.equal(hang.activeToasts.size, 1, "timeout must show localized hint");
  assert.match([...hang.activeToasts][0].msg, /未读.*失败|保留未读/);
  assert.equal(hang.superRead.unread, 280);

  // P1-1b: User scrolls during hang (cancelling nav) -> unread stays protected, pill appears, AND timeout still hints.
  const hangScroll = buildClockHarness({ mode: "hang" });
  const pending2 = hangScroll.openSuperRead(null, false);
  await Promise.resolve();
  hangScroll.cancelUserScroll();
  assert.equal(hangScroll.stage(), "unread-return", "cancelling load by user scroll reveals unread-return pill");
  assert.equal(hangScroll.superRead.seeLatest(), false, "unread must stay protected after user scrolls mid-hang");
  await hangScroll.advance(30_500);
  assert.equal(await pending2, false);
  assert.equal(hangScroll.activeToasts.size, 1, "timeout after user scrolled mid-hang must still show hint in chat");

  // P2-2: Repeated failures deduplicate unread-fail toast instead of stacking.
  const dup = buildClockHarness({ mode: "error" });
  await dup.openSuperRead(null, false);
  await dup.openSuperRead(null, false);
  await dup.openSuperRead(null, false);
  assert.equal(dup.toastLog.length, 3);
  assert.equal(dup.activeToasts.size, 1, "repeated unread load failures must not stack multiple toasts");

  // P1-2: first_unread (e601) is already in window while read.id (e600) just fell off edge -> land at e601 normally.
  const edge = buildClockHarness({
    entries: ["e601", "e800"],
    domEntries: ["e601", "e800"],
    read: { id: "e600", first_unread: "e601", latest: "e800", unread: 200 },
    mode: "error",
  });
  const edgeRes = await edge.openSuperRead(null, false);
  assert.notEqual(edgeRes, false, "must not enter failure branch when first_unread is already in window");
  assert.equal(edge.navOps.some((op) => op[0] === "land" && op[1] === "anchor" && op[2] === "e601"), true,
    "must land on first_unread e601 when read.id e600 fell off edge and around= failed");
  assert.equal(edge.activeToasts.size, 0, "must not show failure toast when first_unread was positioned");
  assert.equal(edge.superRead.skippedUnread, null, "temporary unread protection clears on successful landing");
  assert.equal(edge.superRead.unread, 200);

  // P2-4: Remote partial read advances held skippedUnread anchor so next jump targets new first_unread.
  const rem = buildClockHarness({ mode: "error" });
  await rem.openSuperRead(null, false);
  assert.equal(rem.superRead.skippedUnread?.unreadFirstId, "e601");
  rem.superRead.receive({ id: "e750", first_unread: "e751", latest: "e880", unread: 130 });
  assert.equal(rem.superRead.skippedUnread?.unreadFirstId, "e751",
    "held skippedUnread must advance when another device marks older unreads read");
});
