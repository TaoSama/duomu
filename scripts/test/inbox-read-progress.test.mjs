import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const window = { addEventListener() {} };
const document = { visibilityState: "visible", hasFocus: () => true, addEventListener() {} };
vm.runInNewContext(readFileSync(new URL("../../web/inbox-read-progress.js", import.meta.url), "utf8"), { window, document, setTimeout, clearTimeout });
const { bind, visibleThrough, apply, seenMessageIds } = window.duomuInboxReadProgress;
const row = (position, badge) => ({ inbox_position: { position, badge } });

test("a visible native successor can bridge a badge gap", () => {
  const first = row(9, 6);
  const next = row(10, 8);
  assert.equal(visibleThrough([next, first], { position: 8, badge: 5 }), next);
});

test("a gap in both streams or an unknown native position cannot skip an unseen message", () => {
  const first = row(9, 6);
  const later = row(11, 9);
  assert.equal(visibleThrough([later, first], { position: 8, badge: 5 }), first);
  assert.equal(visibleThrough([first], { position: null, badge: 4 }), undefined);
});

test("an inbox summary receipt does not attach per-topic read positions", () => {
  const source = { stream: "t", account: "example", badge: 2 };
  const row = { read_source: source, app_unread: 3, unread: 3 };
  const receipt = { read_source: source, read_through: { stream: "t", badge: 3, position: 7 },
    read_topics: { "r:example": { stream: "r:example", badge: 2, position: 4 } } };
  assert.equal(apply(row, receipt, false).read_topics, undefined);
  assert.equal(apply(row, receipt, false).unread, 2);
  assert.equal(apply(row, receipt).read_topics["r:example"].badge, 2);
});

test("visible non-badged rows can establish native continuity without skipping unseen rows", () => {
  const first = { ...row(9, 5), badgeStartsHere: false };
  const next = { ...row(10, 6), badgeStartsHere: false };
  const from = { position: 8, badge: 5 };
  assert.equal(visibleThrough([next, first], from), next);
  assert.equal(visibleThrough([next], from), undefined);
});

test("a native receipt clears stale badges without covering a newly arrived push", () => {
  const read_source = { stream: "m", account: "example", position: 10, last_position: 12, badge: 2, last_badge: 7 };
  const conv = { read_source, app_unread: 2, unread: 2, at_me: true };
  const receipt = { ...conv, read_through: { stream: "m", position: 12, badge: 2 }, unread: 0 };
  assert.equal(apply(conv, receipt).unread, 0);
  assert.equal(apply(conv, receipt).at_me, false);
  assert.equal(apply({ ...conv, app_unread: 3 }, receipt).unread, 1);
});

test("a newer source sample replaces provisional unread counts in the same inbox conversation", () => {
  const read_source = { stream: "m", account: "example", position: 10, last_position: 12,
    badge: 2, last_badge: 7, sample_source: "connector", sampled_ms: 10 };
  const conv = { last_at: "now", read_source, app_unread: 5, unread: 5 };
  const receipt = { last_at: "now", read_source: { ...read_source, sampled_ms: 11 }, app_unread: 2,
    read_through: { stream: "m", position: 12, badge: 2 }, unread: 0 };
  assert.equal(apply(conv, receipt).unread, 0);
});

test("seenMessageIds keeps only displayed peer main-stream messages and skips excluded IDs", () => {
  const mk = (id, pos, extra = {}) => ({
    id: String(id),
    inbox_position: { stream: "m", position: pos, badge: pos, badged: true },
    ...extra,
  });
  const rows = [
    mk("100", 100), // already reported
    mk("101", 101), // peer seen
    mk("102", 102, { mine: true }), // own
    mk("103", 103, { view: { kind: "recalled" } }), // recalled
    mk("104", 104, { view: { kind: "system" } }), // system
    mk("105", 105, { thread_id: "t1", root_id: "99" }), // topic comment
    mk("106", 106), // peer seen
  ];
  assert.deepEqual([...seenMessageIds(rows, new Set(["100"]))], ["101", "106"]);
});

test("snapshot for direct reply collects visible messages and replyTo without skipping unseen messages", () => {
  const makeRow = (id, top, height = 60) => ({
    dataset: { msgId: String(id) },
    getBoundingClientRect: () => ({ top, bottom: top + height, height }),
  });
  const mkMsg = (id, pos, extra = {}) => ({
    id: String(id),
    inbox_position: { stream: "m", position: pos, badge: pos, badged: true, proof: "p" + pos },
    ...extra,
  });
  // Unread messages 11..15, only 14 and 15 are visible on screen (11..13 scrolled above / unseen).
  const detail = {
    conv: {
      id: "larkx:123",
      read_source: { stream: "m", account: "u1", position: 10, last_position: 15, badge: 10, last_badge: 15 },
    },
    msgs: [mkMsg("114", 14), mkMsg("115", 15), mkMsg("116", 16, { mine: true })],
  };
  const list = {
    getBoundingClientRect: () => ({ top: 0, bottom: 200, height: 200 }),
    children: [makeRow("114", 10), makeRow("115", 80), makeRow("116", 150)],
  };
  const ctrl = bind({ current: () => ({ detail, list }), write: async () => ({}), notify() {} });
  const snap = ctrl.snapshot("112");
  // Cannot advance contiguous read_position because 11..13 are unseen, yet visible + replyTo are included!
  assert.equal(snap.message, null);
  assert.deepEqual([...snap.seenIds], ["114", "115", "112"]);
});

test("hidden or unfocused page snapshot must not report visible rows", () => {
  const hiddenWindow = { addEventListener() {} };
  const hiddenDocument = { visibilityState: "hidden", hasFocus: () => false, addEventListener() {} };
  vm.runInNewContext(readFileSync(new URL("../../web/inbox-read-progress.js", import.meta.url), "utf8"), {
    window: hiddenWindow, document: hiddenDocument, setTimeout, clearTimeout,
  });
  const mk = (id, p) => ({ id: String(id), inbox_position: { stream: "m", position: p, badge: p, badged: true, proof: "p" + p } });
  const rowEl = (id, top) => ({ dataset: { msgId: String(id) }, getBoundingClientRect: () => ({ top, bottom: top + 60, height: 60 }) });
  const detail = {
    conv: { id: "c", read_source: { stream: "m", account: "u", position: 10, last_position: 11, badge: 10, last_badge: 11 } },
    msgs: [mk(111, 11)],
  };
  const ctrl = hiddenWindow.duomuInboxReadProgress.bind({
    current: () => ({ detail, list: { getBoundingClientRect: () => ({ top: 0, bottom: 200, height: 200 }), children: [rowEl(111, 10)] } }),
    write: async () => ({}),
    notify() {},
  });
  const snap = ctrl.snapshot("");
  assert.equal(snap?.seenIds?.length ?? 0, 0);
});

async function runVisibleBrowse(source, visiblePositions, readThrough = null) {
  const wnd = { addEventListener() {} };
  const doc = { visibilityState: "visible", hasFocus: () => true, addEventListener() {} };
  vm.runInNewContext(readFileSync(new URL("../../web/inbox-read-progress.js", import.meta.url), "utf8"), {
    window: wnd, document: doc, setTimeout, clearTimeout, console,
  });
  const mk = (p) => ({ id: String(100 + p), inbox_position: { stream: "m", position: p, badge: p, badged: true, proof: "p" + p } });
  const rowEl = (p, i) => ({ dataset: { msgId: String(100 + p) }, getBoundingClientRect: () => ({ top: i * 60, bottom: i * 60 + 60, height: 60 }) });
  const writes = [];
  const detail = { conv: { id: "c", read_source: source, read_through: readThrough }, msgs: [11, 12, 13, 14, 15].map(mk) };
  const ctrl = wnd.duomuInboxReadProgress.bind({
    current: () => ({ detail, list: { getBoundingClientRect: () => ({ top: 0, bottom: 300, height: 300 }), children: visiblePositions.map(rowEl) } }),
    write: async (id, m, seenIds, seenOnly) => {
      writes.push({ msgId: m.id, seenIds: [...seenIds], seenOnly: !!seenOnly });
      return {};
    },
    notify() {},
  });
  ctrl.schedule();
  await new Promise((r) => setTimeout(r, 380));
  return { writes, ctrl };
}

test("opened at bottom: visible 14,15 reported as seen-only without advancing past unseen 11-13", async () => {
  const { writes } = await runVisibleBrowse({ stream: "m", account: "u", position: 10, last_position: 15, badge: 10, last_badge: 15 }, [14, 15]);
  assert.equal(writes.length, 1);
  assert.equal(writes[0].seenOnly, true);
  assert.deepEqual(writes[0].seenIds, ["114", "115"]);
});

test("after own reply moved position to 16, scrolling up to view 11-13 reports once and deduplicates", async () => {
  const { writes, ctrl } = await runVisibleBrowse({ stream: "m", account: "u", position: 16, last_position: 16, badge: 15, last_badge: 15 }, [11, 12, 13]);
  assert.equal(writes.length, 1);
  assert.equal(writes[0].seenOnly, true);
  assert.deepEqual(writes[0].seenIds, ["111", "112", "113"]);
  // Second dwell on same visible rows must not re-report.
  ctrl.schedule();
  await new Promise((r) => setTimeout(r, 380));
  assert.equal(writes.length, 1);
});

test("control: contiguous 11,12 advances read position and reports seenIds", async () => {
  const { writes } = await runVisibleBrowse({ stream: "m", account: "u", position: 10, last_position: 15, badge: 10, last_badge: 15 }, [11, 12]);
  assert.equal(writes.length, 1);
  assert.equal(writes[0].seenOnly, false);
  assert.equal(writes[0].msgId, "112");
  assert.deepEqual(writes[0].seenIds, ["111", "112"]);
});

test("bottom then scroll up reports only viewed ranges and never middle unseen messages", async () => {
  const wait = (ms) => new Promise((r) => setTimeout(r, ms));
  const st = { vis: [37, 38, 39, 40], focus: true, visible: "visible", w: [] };
  const wnd = { addEventListener() {} };
  const doc = { get visibilityState() { return st.visible; }, hasFocus: () => st.focus, addEventListener() {} };
  vm.runInNewContext(readFileSync(new URL("../../web/inbox-read-progress.js", import.meta.url), "utf8"), {
    window: wnd, document: doc, setTimeout, clearTimeout, console,
  });
  const mk = (p) => ({ id: String(100 + p), inbox_position: { stream: "m", position: p, badge: p, badged: true, proof: "p" + p } });
  const detail = {
    conv: { id: "c", read_source: { stream: "m", account: "u", position: 10, last_position: 40, badge: 10, last_badge: 40 } },
    msgs: Array.from({ length: 40 }, (_, i) => mk(i + 1)),
  };
  const ctrl = wnd.duomuInboxReadProgress.bind({
    current: () => ({
      detail,
      list: {
        getBoundingClientRect: () => ({ top: 0, bottom: 300, height: 300 }),
        children: st.vis.map((p, i) => ({ dataset: { msgId: String(100 + p) }, getBoundingClientRect: () => ({ top: i * 60, bottom: i * 60 + 60, height: 60 }) })),
      },
    }),
    write: async (id, m, s, o) => { st.w.push({ s: [...s], o: !!o }); return {}; },
    notify() {},
  });
  ctrl.schedule();
  await wait(350);
  st.vis = [30, 31];
  ctrl.schedule();
  await wait(350);
  assert.deepEqual(st.w, [
    { s: ["137", "138", "139", "140"], o: true },
    { s: ["130", "131"], o: true },
  ]);

  // Fast scroll reports only rest position; blur/hide before dwell suppresses report.
  st.w.length = 0;
  for (let p = 29; p > 20; p--) {
    st.vis = [p, p + 1];
    ctrl.schedule();
    await wait(15);
  }
  await wait(350);
  assert.deepEqual(st.w, [{ s: ["121", "122"], o: true }]);

  for (const [k, v] of [["focus", false], ["visible", "hidden"]]) {
    st.w.length = 0;
    st.vis = [18, 19];
    ctrl.schedule();
    st[k] = v;
    await wait(350);
    assert.equal(st.w.length, 0);
    assert.equal(ctrl.snapshot("119"), null);
    st.focus = true;
    st.visible = "visible";
  }
});

test("seenOnly write uses dedicated /api/inbox/read-seen endpoint and ignores 404 on old Hub", async () => {
  const src = readFileSync(new URL("../../web/app-inbox-state-composer.js", import.meta.url), "utf8");
  const start = src.indexOf("  async function writeInboxRead(");
  const end = src.indexOf("  const inboxReadProgress =", start);
  assert.ok(start >= 0 && end > start, "missing writeInboxRead");
  const calls = [];
  const ctx = {
    shared: {
      api: async (path, opts) => {
        calls.push({ path, body: opts?.body });
        if (path === "/api/inbox/read-seen") {
          const err = new Error("404 Not Found");
          err.status = 404;
          throw err;
        }
        return { conv: {} };
      },
      refreshInboxUnread() {}, resolveInboxUnread() {}, drawAuto() {}, $: () => null,
    },
    duomuInboxReadProgress: { apply: (c) => c },
    duomuExt: { syncInboxUnreadBadge() {} },
    inboxDetail: null, inboxCur: "", inboxOpen: () => false,
    inboxList: { present: () => null },
    commitInboxConv: async () => {},
  };
  const writeInboxRead = vm.runInNewContext(`(() => {\n${src.slice(start, end)}\nreturn writeInboxRead;\n})()`, ctx);
  const msg15 = { id: "115", inbox_position: { stream: "m", position: 15, badge: 15, badged: true, proof: "p15" } };
  await assert.rejects(() => writeInboxRead("larkx:123", msg15, ["114", "115"], true), (e) => e.status === 404);
  assert.deepEqual(calls.map((c) => c.path), ["/api/inbox/read-seen"]);
});
