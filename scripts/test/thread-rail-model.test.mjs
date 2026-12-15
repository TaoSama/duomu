import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const shared = {};
const context = { duomuApp: { register(init) {
  const module = init(shared);
  Object.defineProperties(shared, Object.getOwnPropertyDescriptors(module.next().value || {}));
  module.next();
} } };
vm.runInNewContext(readFileSync(new URL("../../web/app-thread-rail-model.js", import.meta.url), "utf8"), context);
const model = shared.threadRailModel;
const plain = (value) => JSON.parse(JSON.stringify(value));

test("main rail groups topics in conversation order and keeps loose questions last", () => {
  const groups = model.groupMain([
    { topic: "甲", color: "var(--topic-1)", preview: "一" },
    { topic: "", preview: "无话题" },
    { topic: "乙", color: "var(--topic-2)", preview: "二" },
    { topic: "甲", color: "var(--topic-1)", preview: "三" },
  ]);
  assert.deepEqual(plain(groups.map((g) => [g.key, g.entries.map((e) => e.idx)])), [
    ["甲", [0, 3]], ["乙", [2]], ["__loose__", [1]],
  ]);
  assert.equal(groups[2].color, "var(--fg-3)");
});

test("query index accepts lightweight responses and filters legacy user messages", () => {
  const direct = model.queryIndex({ queries: [
    { at: 90, text: "  第二\n次提问  " }, { at: 10, text: "第一次" }, { at: 90, text: "重复" }, { at: -1, text: "无效" }, { at: null, text: "空偏移无效" }, { at: 0, text: "日志首条" },
  ] });
  assert.deepEqual(plain(direct), [{ at: 0, text: "日志首条" }, { at: 10, text: "第一次" }, { at: 90, text: "第二 次提问" }]);
  const legacy = model.queryIndex({ messages: [
    { kind: "assistant", text: "回答" },
    { kind: "user", text: "人工提问" },
    { kind: "user", at: null, text: "旧节点空偏移" },
    { kind: "user", at: 0, text: "真实首行偏移" },
    { kind: "user", text: "内部指令" },
  ] }, (row) => row.text === "内部指令");
  assert.deepEqual(plain(legacy), [{ at: null, text: "人工提问" }, { at: null, text: "旧节点空偏移" }, { at: 0, text: "真实首行偏移" }]);
  assert.deepEqual(plain(model.queryIndex(null)), []);
});

test("session rail combines only out-of-window indexed queries and deduplicates mounted offsets", () => {
  const target = {};
  const items = model.sessionItems(
    [{ at: 10, text: "最早" }, { at: 20, text: "已挂载" }, { at: 30, text: "游标之后" }],
    [{ at: 20, target, preview: "当前" }], 30,
  );
  assert.equal(items.length, 2);
  assert.equal(items[0].earlier, true);
  assert.equal(items[0].target, null);
  assert.equal(items[1].target, target);
  assert.deepEqual(plain(model.sessionItems([{ at: 10, text: "忽略" }], [], 0)), []);
});

test("mounted query identity removes legacy and zero-offset duplicates", () => {
  const legacy = { at: null, text: "旧节点提问" }, first = { at: 0, text: "首行提问" }, older = { at: null, text: "仍在窗口外" };
  const target = {};
  const items = model.sessionItems([legacy, first, older], [
    { query: legacy, at: null, target, preview: "旧节点提问" },
    { query: first, at: 0, target: {}, preview: "首行提问" },
  ], 100);
  assert.equal(items.length, 3);
  assert.equal(items[0].query, older);
  assert.equal(items[0].earlier, true);
  assert.equal(items.filter((it) => it.query === legacy || it.query === first).every((it) => it.target), true);
});

test("query panel is newest first, limited to 30, and expands without renumbering", () => {
  const items = Array.from({ length: 39 }, (_, i) => ({ preview: `提问 ${i + 1}` }));
  const first = model.panelPage(items);
  assert.equal(first.rows.length, 30);
  assert.equal(first.rows[0].number, 39);
  assert.equal(first.rows[0].idx, 38);
  assert.equal(first.rows.at(-1).number, 10);
  assert.equal(first.hidden, 9);
  const all = model.panelPage(items, true);
  assert.equal(all.rows.length, 39);
  assert.equal(all.rows.at(-1).number, 1);
  assert.equal(all.hidden, 0);
});

test("visible dots include intersecting ranges and the final item at bottom", () => {
  const target = (top) => ({ getBoundingClientRect: () => ({ top }) });
  const items = [{ target: target(-100) }, { target: target(40) }, { target: target(700) }, { target: null }];
  const visible = model.visibleIndexes(items, { top: 0, bottom: 600, threadBottom: 800 });
  assert.deepEqual(plain([...visible]), [0, 1]);
  const bottom = model.visibleIndexes(items, { top: 0, bottom: 600, threadBottom: 800 }, true);
  assert.ok(bottom.has(2));
  assert.equal(bottom.has(3), false, "an unloaded historical item is never treated as visible");
});
