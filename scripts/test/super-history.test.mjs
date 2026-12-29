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
    $: () => ({ parentElement: { scrollHeight: 500, clientHeight: 500, scrollTop: 0 } }),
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

test("syncHistoryWithLive preserves evicted head entries in older as live slides, and drops older on a >200 disconnect gap", async () => {
  const mk = (lo, hi) => Array.from({ length: hi - lo + 1 }, (_, i) => ({ id: "e" + (lo + i) }));
  const run = vm.runInNewContext(app.slice(start, end) + `
    let sup = { entries: mk(601, 800), earlier: true };
    ({
      loadAround, syncHistoryWithLive, chatEntries,
      readingHistory: () => !!historyWindow,
      setSup: (entries) => { const prev = sup.entries; sup = { entries, earlier: true }; return syncHistoryWithLive(prev, { live: true }); },
    });
  `, {
    mk, pendingSays: [], view: "collie",
    duomuChatUnread: { atOrAfter: (a, b) => Number(a.slice(1)) >= Number(b.slice(1)) },
    $: () => ({ parentElement: { scrollHeight: 500, clientHeight: 500, scrollTop: 0 } }),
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

  // A >200-entry disconnect gap (e805 < e1101) drops detached older instead of creating a silent hole.
  run.setSup(mk(1101, 1300));
  assert.equal(run.chatEntries()[0].id, "e1101");
  assert.equal(run.chatEntries().at(-1).id, "e1300");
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
    $: () => ({ parentElement: { scrollHeight: 500, clientHeight: 500, scrollTop: 0 } }),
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
