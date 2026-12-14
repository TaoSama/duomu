import { readFileSync } from "node:fs";
import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "node:vm";

const readWeb = (name) => readFileSync(new URL("../../web/" + name, import.meta.url), "utf8");

function loadEnv(lang = "zh") {
  const ctx = {
    document: {
      documentElement: { lang: lang === "en" ? "en" : "zh-CN", dataset: { lang } },
      querySelectorAll: () => [],
      addEventListener() {},
    },
    localStorage: { getItem: () => JSON.stringify(lang), setItem() {} },
    navigator: { language: lang === "en" ? "en-US" : "zh-CN", languages: [lang === "en" ? "en-US" : "zh-CN"] },
    Intl,
    console,
  };
  ctx.globalThis = ctx;
  ctx.window = ctx;
  for (const file of ["i18n.js", "i18n-ext.js", "i18n-triggers.js", "icons.js", "feishu-emoji.js", "ext-small-model.js", "ext-msg-triggers-view.js", "ext-msg-triggers.js"]) {
    vm.runInNewContext(readWeb(file), ctx, { filename: file });
  }
  return ctx;
}

const rule = {
  id: "w_1",
  name: "收到就点赞",
  enabled: true,
  filter: { channel: "larkx", scopes: ["dm"], chats: [] },
  semantic: { filter_mode: "exact", filter_exact: "收到", exec_mode: "reaction", reply_mode: "approval" },
};

function sheetState(draft, over = {}) {
  return {
    window: "today", rules: [rule], stats: {}, totalStats: {}, providers: [], smEnabled: true,
    feishuNoWrites: false, ruleReactionOn: false, defaultReaction: "DONE", groups: [],
    draft, modal: { tab: "config" }, draftDirty: false, hits: [], hitsLoaded: false, ...over,
  };
}

test("reaction rules round-trip and an empty emoji follows the reply setting", () => {
  const { collieMsgTriggers: mt } = loadEnv();
  const draft = mt.ruleToDraft(rule, []);
  assert.equal(draft.exec_mode, "reaction");
  assert.equal(draft.reaction_key, "");
  const payload = mt.draftToPayload(draft, "larkx");
  assert.equal(payload.semantic.exec_mode, "reaction");
  assert.equal("reaction_key" in payload.semantic, false);
  assert.equal(mt.validatePayload(payload, []), "");
  const keyed = mt.draftToPayload({ ...draft, reaction_key: "THUMBSUP" }, "larkx");
  assert.equal(keyed.semantic.reaction_key, "THUMBSUP");
  assert.equal(mt.ruleToDraft({ ...rule, semantic: keyed.semantic }, []).reaction_key, "THUMBSUP");
  const llm = mt.draftToPayload({ ...draft, exec_mode: "llm", reaction_key: "THUMBSUP" }, "larkx");
  assert.equal("reaction_key" in llm.semantic, false);
});

test("reaction mode shows the emoji picker and its switch instead of the reply strategy cards", () => {
  const { collieMsgTriggers: mt } = loadEnv();
  const draft = mt.ruleToDraft(rule, []);
  const html = mt.renderRuleSheet(sheetState(draft));
  assert.ok(html.includes('data-mt-exec-mode="reaction"'));
  assert.ok(html.includes("回表情（不调用大模型）"));
  assert.ok(html.includes('name="reaction_key" value="DONE"'));
  assert.ok(html.includes("当前 DONE"));
  assert.ok(html.includes('data-mt-toggle-reaction role="switch" aria-checked="false"'));
  assert.ok(html.includes("「规则回表情」已关闭（默认）"));
  assert.ok(html.includes("data-mt-toggle-writes"));
  assert.ok(!html.includes("mt-mode-grid"));
  assert.ok(!html.includes("data-mt-toggle-footer"));
  assert.ok(!html.includes('data-mt-field="fixed_reply"'));

  const llmHtml = mt.renderRuleSheet(sheetState({ ...draft, exec_mode: "llm" }));
  assert.ok(llmHtml.includes("mt-mode-grid"));
  assert.ok(!llmHtml.includes("data-mt-toggle-reaction"));
  assert.ok(!llmHtml.includes('name="reaction_key"'));

  const card = mt.renderCompactCard(sheetState(draft));
  assert.ok(card.includes('<span class="mt-tag">回表情</span>'));
  assert.ok(!card.includes(`<span class="mt-tag">人工审批</span>`));

  const en = loadEnv("en").collieMsgTriggers.renderRuleSheet(sheetState(draft, { ruleReactionOn: true }));
  assert.ok(en.includes("React with emoji"));
  assert.ok(en.includes('aria-checked="true"'));
});

test("controller picks reaction mode, stores a chosen emoji, and saves the rule switch", async () => {
  const { collieMsgTriggers: mt } = loadEnv();
  const switched = [];
  const listeners = {};
  const slots = {};
  const sheet = {
    _html: "", open: false, isConnected: true,
    get innerHTML() { return this._html; }, set innerHTML(v) { this._html = v; },
    showModal() { this.open = true; }, close() { this.open = false; },
    addEventListener() {}, querySelector: () => null,
  };
  const host = {
    isConnected: true, innerHTML: "", appendChild() {},
    addEventListener(type, fn) { listeners[type] = fn; },
    querySelector(sel) {
      if (sel === "[data-mt-sheet]") return sheet;
      const m = sel.match(/data-mt-slot="(\w+)"/);
      return m ? (slots[m[1]] ??= { innerHTML: "" }) : null;
    },
  };
  const ctrl = mt.createController({
    api: async () => ({ watches: [], stats: {}, providers: [], hits: [] }),
    toast() {}, busy() {}, ask: async () => true,
    setNoWrites: async () => true,
    setRuleReaction: async (on) => { switched.push(on); return true; },
  });
  ctrl.bind(host, { ruleReaction: false, defaultReaction: "DONE" }, { skipFetch: true });
  ctrl.state.draft = mt.ruleToDraft({ ...rule, semantic: { ...rule.semantic, exec_mode: "llm" } }, []);
  ctrl.state.modal = { tab: "config" };

  const click = (btn) => listeners.click({ target: { closest: (s) => (s === "button" ? btn : null) } });
  await click({ dataset: { mtExecMode: "reaction" }, hasAttribute: () => false });
  assert.equal(ctrl.state.draft.exec_mode, "reaction");
  assert.ok(sheet.innerHTML.includes('name="reaction_key" value="DONE"'));

  listeners.change({ target: { name: "reaction_key", value: "THUMBSUP", closest: () => null } });
  assert.equal(ctrl.state.draft.reaction_key, "THUMBSUP");
  assert.equal(ctrl.state.draftDirty, true);
  assert.ok(sheet.innerHTML.includes('name="reaction_key" value="THUMBSUP"'));

  await click({ dataset: {}, hasAttribute: (a) => a === "data-mt-toggle-reaction" });
  assert.deepEqual(switched, [true]);
  assert.equal(ctrl.state.ruleReactionOn, true);
  assert.ok(sheet.innerHTML.includes('data-mt-toggle-reaction role="switch" aria-checked="true"'));
});
