import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

// Loads one classic web module with a minimal shared object and returns its
// exported getters. Neither module touches the DOM until it is used.
const tx = (key, zh, vars) => (vars ? String(zh).replace(/\{(\w+)\}/g, (_, k) => vars[k] ?? "") : zh);

function load(file, shared = {}, extra = {}) {
  shared.tx ||= tx;
  const source = readFileSync(new URL(`../../web/${file}`, import.meta.url), "utf8");
  const noop = () => {};
  const context = {
    console,
    document: { querySelectorAll: () => [], createElement: () => ({}) },
    MutationObserver: class { observe() {} },
    addEventListener: noop,
    collieApp: {
      register(fn) {
        const gen = fn(shared);
        Object.defineProperties(shared, Object.getOwnPropertyDescriptors(gen.next().value));
        gen.next();
      },
    },
    ...extra,
  };
  vm.createContext(context);
  vm.runInContext(source, context);
  return shared;
}

test("aside owner follows the open conversation", () => {
  const s = load("app-chat-aside.js", { view: "collie", store: { get: () => null } });
  assert.equal(s.asideOwner("collie", "w1:p1", "x3"), "collie");
  assert.equal(s.asideOwner("pane", "w2:p1@macbook", ""), "pane:w2:p1@macbook");
  assert.equal(s.asideOwner("ext", "", "x3!hub1"), "ext:x3!hub1");
  assert.equal(s.asideOwner("ext", "", "h:s-9"), "ext:h:s-9");
  assert.equal(s.asideOwner("pane", "", ""), "");
  assert.equal(s.asideOwner("auto", "w1:p1", "x3"), "");
});

test("aside request keeps the quote and only the last 12 history turns", () => {
  const s = load("app-chat-aside.js", { view: "", store: { get: () => null } });
  const history = Array.from({ length: 15 }, (_, i) => ({ role: i % 2 ? "assistant" : "user", text: `t${i}` }));
  const body = JSON.parse(JSON.stringify(s.asideRequestBody({ quote: "选中的段落", history }, "为什么？")));
  assert.equal(body.quote, "选中的段落");
  assert.equal(body.question, "为什么？");
  assert.equal(body.history.length, 12);
  assert.equal(body.history[0].text, "t3");
  assert.equal(body.history.at(-1).text, "t14");
  assert.equal(history.length, 15, "the stored chat is not trimmed");
});

test("handover selection needs a goal, a kept turn or a note", () => {
  const s = load("app-handover-preview.js");
  assert.equal(s.handoverSelectionUsable("  ", 0, " "), false);
  assert.equal(s.handoverSelectionUsable("目标", 0, ""), true);
  assert.equal(s.handoverSelectionUsable("", 1, ""), true);
  assert.equal(s.handoverSelectionUsable("", 0, "只给说明"), true);
});

test("handover char estimate tracks goal edits, dropped turns and the note", () => {
  const s = load("app-handover-preview.js");
  const brief = { goal: "原目标", chars: 100, turns: [{ text: "一二三四五" }, { text: "六七八" }] };
  assert.equal(s.estimateHandoverChars(brief, "原目标", [0, 1], ""), 100);
  assert.equal(s.estimateHandoverChars(brief, "原目标加长", [0, 1], ""), 102);
  // Dropping a turn removes its text plus the "用户：…\n" frame.
  assert.equal(s.estimateHandoverChars(brief, "原目标", [1], ""), 100 - 5 - 4);
  assert.equal(s.estimateHandoverChars(brief, "原目标", [0, 1], "  补充  "), 100 + 2 + 4);
  assert.equal(s.estimateHandoverChars({ goal: "", chars: 0, turns: [] }, "", [], ""), 0);
});
