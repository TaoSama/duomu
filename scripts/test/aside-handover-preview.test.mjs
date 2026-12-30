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
    duomuApp: {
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

test("the preview builds the same prompt as the hub's renderHandoverPrompt", () => {
  const s = load("app-handover-preview.js");
  const cases = JSON.parse(readFileSync(new URL("./fixtures/handover-prompt.json", import.meta.url), "utf8"));
  assert.ok(cases.length >= 4);
  for (const c of cases) assert.equal(s.handoverPromptText(c.goal, c.turns, c.note, !!c.goal_edited), c.want);
  // Characters are code points, as len([]rune) counts them.
  const emoji = cases.find((c) => c.want.includes("🙂"));
  assert.equal([...emoji.want].length, emoji.want.length - 1);
});

test("side chat answers go back to the session itself, not to whatever the thread has drawn", () => {
  const ext = [{ id: "x1", can_send: true }, { id: "x2", can_send: false }];
  const s = load("app-chat-aside.js", { view: "", ext, find: (id) => (id === "w2:p1" ? { pane_id: id } : null), store: { get: () => null } });
  assert.deepEqual({ ...s.asideCarryTarget({ kind: "super", owner: "collie" }) }, { main: true });
  assert.deepEqual({ ...s.asideCarryTarget({ kind: "pane", owner: "pane:w2:p1" }) }, { session: "pane" });
  assert.deepEqual({ ...s.asideCarryTarget({ kind: "pane", owner: "pane:w9:p1" }) }, { toDuomu: true }, "an exited pane");
  assert.deepEqual({ ...s.asideCarryTarget({ kind: "ext", owner: "ext:x1" }) }, { session: "ext" });
  assert.deepEqual({ ...s.asideCarryTarget({ kind: "ext", owner: "ext:x2" }) }, { toDuomu: true });
  assert.deepEqual({ ...s.asideCarryTarget({ kind: "ext", owner: "ext:h:s-9" }) }, { toDuomu: true });
  assert.deepEqual({ ...s.asideCarryTarget({ kind: "ext", owner: "ext:gone" }) }, { toDuomu: true });
});

test("a late preview answer from an earlier opening does not fill the current one", async () => {
  // Stand-in elements: one per selector, any other method a no-op.
  const fake = (init = {}) => {
    const cache = new Map();
    const el = {
      hidden: false, value: "", textContent: "", innerHTML: "", dataset: {}, children: [],
      classList: { toggle() {}, add() {}, remove() {} },
      querySelector(sel) { if (!cache.has(sel)) cache.set(sel, fake()); return cache.get(sel); },
      querySelectorAll: () => [],
      ...init,
    };
    return new Proxy(el, { get: (o, k) => (k in o || typeof k === "symbol" ? o[k] : () => {}) });
  };
  const answers = [];
  const shared = {
    esc: (s) => s, AGENT_LABEL: {}, shortKind: (k) => k, signOutVersion: 0,
    buildHandoverBody: (source) => ({ source_id: source.id }),
    api: () => new Promise((resolve) => answers.push(resolve)),
  };
  const s = load("app-handover-preview.js", shared);
  const form = fake({ elements: {}, isConnected: true, closest: () => fake() });
  const goal = () => form.querySelector(".set-grid").querySelector(".handover-brief").querySelector(".handover-brief-body")
    .querySelector('[name="handover_goal"]');
  const answer = (i, text) => answers[i]({ brief: { goal: text, turns: [] }, revision: text, max_chars: 4000 });
  const settle = () => new Promise((resolve) => setTimeout(resolve));

  s.startHandoverPreview(form, { id: "A", kind: "claude" }, { onChange() {} }).goStep(2);
  const b = s.startHandoverPreview(form, { id: "B", kind: "claude" }, { onChange() {} });
  b.goStep(2);
  answer(1, "B goal");
  await settle();
  goal().value = "B edited";
  answer(0, "A goal");
  await settle();
  assert.equal(goal().value, "B edited");
  assert.equal(b.selection().revision, "B goal");
});
