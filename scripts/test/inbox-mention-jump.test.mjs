import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const window = {};
vm.runInNewContext(readFileSync(new URL("../../web/inbox-history.js", import.meta.url), "utf8"), { window });
const { firstUnread, unreadMention } = window.duomuInboxHistory;
const boundary = { stream: "m", position: 10, badge: 10, last_badge: 20 };
const row = (id, position, at_me, fields = {}) => ({
  id, at_me, inbox_position: { stream: "m", position, badge: position, badged: true }, ...fields,
});
const detail = (msgs, conv = {}) => ({ conv: { ext: "larkx", ...conv }, history: { read: boundary }, msgs });
const opened = { atMe: true, count: 10 };
const withAnchor = (d) => ({ ...opened, anchorId: firstUnread(d, opened) });

test("first jump uses the oldest unread structured mention, then yields to the original unread anchor", () => {
  const d = detail([
    row("read", 10, true), row("typed", 11, false, { text: "@你" }),
    row("own", 12, true, { mine: true }),
    row("reply stream", 12, true, { inbox_position: { stream: "r:1" } }), row("first", 13, true),
    row("recalled", 14, true, { view: { kind: "recalled" } }), row("later", 15, true),
  ]);
  assert.equal(unreadMention(d, withAnchor(d)).id, "first");
  assert.equal(unreadMention(d, { ...withAnchor(d), mentionVisited: true }).id, undefined);
  assert.equal(unreadMention(d, { ...withAnchor(d), atMe: false }).id, "first");
});

test("older pages are searched only while the beginning of the unread range is outside the loaded history", () => {
  assert.equal(unreadMention(detail([row("late", 17, true)]), opened, "m:17").more, true);
  const d = detail([row("marker", 11, false), row("early", 12, true), row("late", 17, true)]);
  const found = unreadMention(d, { ...opened, anchorId: "marker" }, "m:11");
  assert.equal(found.id, "early");
  assert.equal(found.more, undefined);
  assert.equal(unreadMention(detail([row("read", 8, true)]), opened).more, false);
  assert.equal(unreadMention({ ...d, history: {} }, opened, "m:10").more, false);
});

test("known local read positions and read ranges exclude stale mentions", () => {
  const d = detail([row("already saw", 14, true), row("new", 15, true)], {
    read_through: { stream: "m", position: 14, badge: 14 },
  });
  assert.equal(unreadMention(d, withAnchor(d)).id, "new");
  assert.equal(unreadMention({ ...d, history: {} }, { ...opened, atMe: false }).id, undefined);
  assert.equal(unreadMention({ ...d, conv: { ext: "wechat" } }, opened).id, undefined);
});

test("a legacy history uses the existing unread-count fallback only for a marked conversation", () => {
  const d = { conv: { ext: "larkx" }, msgs: [
    { id: "old", at_me: true }, { id: "unread", text: "@你" }, { id: "direct", at_me: true },
  ] };
  assert.equal(unreadMention(d, { ...opened, count: 2, anchorId: "unread" }).id, "direct");
  assert.equal(unreadMention(d, { ...opened, count: 2, atMe: false, anchorId: "unread" }).id, undefined);
});

test("an ambiguous unread anchor still finds the loaded mention without paging past the read boundary", () => {
  const d = detail([
    row("read", 10, true),
    row("ambiguous first", 11, false),
    row("ambiguous second", 12, false, { inbox_position: { stream: "m", position: 12, badge: 11, badged: true } }),
    row("other stream", 13, true, { inbox_position: { stream: "r:1", position: 13 } }),
    row("mention", 15, true),
  ]);
  const open = withAnchor(d);
  assert.equal(open.anchorId, "");
  const result = unreadMention(d, open, "m:10");
  assert.equal(result.more, false);
  assert.equal(result.id, "mention");
  d.msgs.pop();
  assert.equal(unreadMention(d, open, "m:10").more, false);
});
