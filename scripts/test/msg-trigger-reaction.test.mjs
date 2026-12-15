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
  for (const file of ["i18n.js", "i18n-ext.js", "i18n-triggers.js", "icons.js", "feishu-emoji.js", "ext-small-model.js", "ext-msg-triggers-chats.js", "ext-msg-triggers-view.js", "ext-msg-triggers.js"]) {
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

test("reaction mode hides batch and quota and never sends them", () => {
  const { collieMsgTriggers: mt } = loadEnv();
  const draft = { ...mt.ruleToDraft(rule, []), batch_mode: "quiet", batch_quiet: "3", batch_max_wait: "10", quota_mode: "limit", quota_max: "2", quota_window: "3600" };
  const html = mt.renderRuleSheet(sheetState(draft));
  assert.ok(!html.includes('data-mt-step="batch"'));
  assert.ok(!html.includes('data-mt-step="quota"'));
  const payload = mt.draftToPayload(draft, "larkx");
  assert.equal(payload.wake_policy.batch.mode, "off");
  assert.equal("quota" in payload.wake_policy, false);

  const fixed = { ...draft, exec_mode: "fixed", fixed_reply: "好的" };
  const fixedHtml = mt.renderRuleSheet(sheetState(fixed));
  assert.ok(fixedHtml.includes('data-mt-step="batch"') && fixedHtml.includes('data-mt-step="quota"'));
  const fixedPayload = mt.draftToPayload(fixed, "larkx");
  assert.equal(fixedPayload.wake_policy.batch.mode, "quiet");
  assert.equal(fixedPayload.wake_policy.quota.max, 2);
});

test("reaction mode write switch copy matches the skip behavior", () => {
  const { collieMsgTriggers: mt } = loadEnv();
  const draft = mt.ruleToDraft(rule, []);
  const off = mt.renderRuleSheet(sheetState(draft, { feishuNoWrites: true }));
  assert.ok(off.includes("回表情规则命中只记录跳过，不加表情，也不生成草稿"));
  assert.ok(!off.includes("降级为人工审批草稿"));
  const on = mt.renderRuleSheet(sheetState(draft));
  assert.ok(on.includes("回表情规则可以给消息加表情"));
  assert.ok(!on.includes("允许自动回复策略生效"));
  const llmOff = mt.renderRuleSheet(sheetState({ ...draft, exec_mode: "llm" }, { feishuNoWrites: true }));
  assert.ok(llmOff.includes("降级为人工审批草稿"));
});

test("a reaction rule drops the leftover no-footer tag", () => {
  const { collieMsgTriggers: mt } = loadEnv();
  const noFooter = { ...rule, semantic: { ...rule.semantic, include_ai_footer: false } };
  const card = mt.renderCompactCard(sheetState(mt.ruleToDraft(noFooter, []), { rules: [noFooter] }));
  assert.ok(!card.includes("无 AI 尾标"));
  const draft = { ...mt.ruleToDraft(noFooter, []), isNew: false };
  assert.ok(!mt.renderRuleSheet(sheetState(draft)).includes("无 AI 尾标"));
  assert.ok(mt.renderRuleSheet(sheetState({ ...draft, exec_mode: "llm" })).includes("无 AI 尾标"));
});

test("reaction_count filter mode round-trips, validates, and renders without requiring a small model", () => {
  const { collieMsgTriggers: mt } = loadEnv();
  const rcRule = {
    id: "w_rc",
    name: "团队点赞跟赞",
    enabled: true,
    filter: { channel: "larkx", scopes: ["dm", "group"], chats: ["Team Group"] },
    semantic: {
      filter_mode: "reaction_count",
      reaction_trigger_key: "THUMBSUP",
      reaction_min_count: 3,
      reaction_reactors: ["Alice", "Bob", "Carol"],
      exec_mode: "reaction",
      reaction_key: "THUMBSUP",
      reply_mode: "auto",
    },
  };
  const draft = mt.ruleToDraft(rcRule, []);
  assert.equal(draft.filter_mode, "reaction_count");
  assert.equal(draft.reaction_trigger_key, "THUMBSUP");
  assert.equal(draft.reaction_min_count, 3);
  assert.equal(draft.reaction_reactors, "Alice\nBob\nCarol");

  const payload = mt.draftToPayload(draft, "larkx");
  assert.equal(payload.semantic.filter_mode, "reaction_count");
  assert.equal(payload.semantic.reaction_trigger_key, "THUMBSUP");
  assert.equal(payload.semantic.reaction_min_count, 3);
  assert.deepEqual([...payload.semantic.reaction_reactors], ["Alice", "Bob", "Carol"]);
  assert.equal(mt.validatePayload(payload, []), "");

  const badCount = mt.draftToPayload({ ...draft, reaction_min_count: "0" }, "larkx");
  assert.ok(mt.validatePayload(badCount, []).includes("不小于 1"));

  const html = mt.renderRuleSheet(sheetState(draft, { rules: [rcRule], smEnabled: false }));
  assert.ok(html.includes('data-mt-filter-mode="reaction_count"'));
  assert.ok(html.includes('name="reaction_trigger_key" value="THUMBSUP"'));
  assert.ok(html.includes('data-mt-field="reaction_min_count"'));
  assert.ok(html.includes('data-mt-field="reaction_reactor_min_count"'));
  assert.ok(html.includes('data-mt-field="reaction_reactors"'));
  assert.ok(!html.includes("mt-warn-box"));

  // Round-trip & validation for optional reaction_reactor_min_count (total >= 2, allowlist >= 1).
  const splitRule = {
    ...rcRule,
    semantic: { ...rcRule.semantic, reaction_min_count: 2, reaction_reactor_min_count: 1 },
  };
  const splitDraft = mt.ruleToDraft(splitRule, []);
  assert.equal(splitDraft.reaction_min_count, 2);
  assert.equal(splitDraft.reaction_reactor_min_count, 1);
  const splitPayload = mt.draftToPayload(splitDraft, "larkx");
  assert.equal(splitPayload.semantic.reaction_min_count, 2);
  assert.equal(splitPayload.semantic.reaction_reactor_min_count, 1);
  assert.equal(mt.validatePayload(splitPayload, []), "");

  // Blank reaction_reactor_min_count omits the field (preserves legacy semantics).
  const omittedPayload = mt.draftToPayload({ ...splitDraft, reaction_reactor_min_count: "" }, "larkx");
  assert.equal(omittedPayload.semantic.reaction_reactor_min_count, undefined);
  assert.equal(mt.validatePayload(omittedPayload, []), "");

  // Rejects reactor_min < 1, > total, or set without an allowlist.
  const badListMin = mt.draftToPayload({ ...splitDraft, reaction_reactor_min_count: "0" }, "larkx");
  assert.ok(mt.validatePayload(badListMin, []).includes("不小于 1"));
  const tooHigh = mt.draftToPayload({ ...splitDraft, reaction_min_count: "2", reaction_reactor_min_count: "3" }, "larkx");
  assert.ok(mt.validatePayload(tooHigh, []).includes("不能大于"));
  const noList = mt.draftToPayload({ ...splitDraft, reaction_reactors: "", reaction_reactor_min_count: "1" }, "larkx");
  assert.ok(mt.validatePayload(noList, []).includes("限定成员名单"));

  const card = mt.renderCompactCard(sheetState(draft, { rules: [rcRule], smEnabled: false }));
  assert.ok(card.includes('<span class="mt-tag">表情计数</span>'));
  assert.ok(!card.includes("mt-banner-warn"));

  const en = loadEnv("en").collieMsgTriggers.renderRuleSheet(sheetState(draft, { rules: [rcRule] }));
  assert.ok(en.includes("Reaction count"));
  assert.ok(en.includes("Minimum total reactors"));
  assert.ok(en.includes("Min from allowlist"));
});
