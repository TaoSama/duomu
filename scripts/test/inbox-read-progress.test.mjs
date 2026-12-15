import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const window = {};
vm.runInNewContext(readFileSync(new URL("../../web/inbox-read-progress.js", import.meta.url), "utf8"), { window });
const { visibleThrough, apply } = window.duomuInboxReadProgress;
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
