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

test("seenMessageIds keeps only displayed peer main-stream messages up to target position", () => {
  const mk = (id, pos, extra = {}) => ({
    id: String(id),
    inbox_position: { stream: "m", position: pos, badge: pos, badged: true },
    ...extra,
  });
  const rows = [
    mk("100", 100), // already read
    mk("101", 101), // peer seen
    mk("102", 102, { mine: true }), // own
    mk("103", 103, { view: { kind: "recalled" } }), // recalled
    mk("104", 104, { view: { kind: "system" } }), // system
    mk("105", 105, { thread_id: "t1", root_id: "99" }), // topic comment
    mk("106", 106), // peer seen
    mk("107", 107), // past target
  ];
  assert.deepEqual([...seenMessageIds(rows, { position: 100, badge: 100 }, 106)], ["101", "106"]);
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
