import { readFileSync } from "node:fs";
import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "node:vm";

const readWeb = (name) => readFileSync(new URL("../../web/" + name, import.meta.url), "utf8");

function loadEnv(lang = "zh") {
  const ctx = {
    window: {},
    document: {
      documentElement: { lang: lang === "en" ? "en" : "zh-CN", dataset: { lang } },
      querySelectorAll: () => [],
    },
    localStorage: { getItem: () => JSON.stringify(lang), setItem() {} },
    navigator: { language: lang === "en" ? "en-US" : "zh-CN", languages: [lang === "en" ? "en-US" : "zh-CN"] },
    Intl,
    console,
  };
  ctx.globalThis = ctx;
  ctx.window = ctx;
  for (const file of ["i18n.js", "i18n-ext.js", "i18n-triggers.js", "icons.js", "ext-small-model.js", "ext-msg-triggers-chats.js", "ext-msg-triggers-view.js", "ext-msg-triggers.js"]) {
    vm.runInNewContext(readWeb(file), ctx, { filename: file });
  }
  return ctx;
}

const providers = [{ id: "sm_1", name: "TestGW", protocol: "openai_chat", models: ["mini"], default_model: "mini", has_api_key: true }];

const allGroupsRule = {
  id: "w_all",
  name: "所有群通报点赞",
  enabled: true,
  filter: {
    channel: "larkx",
    scopes: ["dm", "all_groups"],
    senders: ["Alice", "Bob"],
    include_topic_groups: false,
  },
  semantic: {
    provider_id: "sm_1",
    model: "mini",
    filter_prompt: "长篇结论或交付通报",
    exec_mode: "reaction",
    reaction_key: "THUMBSUP",
    reply_mode: "auto",
  },
};

function makeSheetState(env, draft, rules = [allGroupsRule]) {
  return {
    window: "7d",
    rules,
    stats: {},
    totalStats: { consumed: 0, matched: 0, auto_replied: 0, manual_replied: 0, saved_pct: 0 },
    providers,
    smEnabled: true,
    feishuNoWrites: false,
    ruleReactionOn: true,
    defaultReaction: "OnIt",
    groups: [{ id: "oc_1", name: "Group One" }],
    draft,
    modal: { tab: "config" },
    draftDirty: false,
    hits: [],
    hitsLoaded: false,
  };
}

test("all_groups round-trips through ruleToDraft, draftToPayload, validatePayload and scopeSummary", () => {
  const env = loadEnv("zh");
  const mt = env.collieMsgTriggers;

  const draft = mt.ruleToDraft(allGroupsRule, providers);
  assert.equal(draft.scopes.dm, true);
  assert.equal(draft.scopes.group, false);
  assert.equal(draft.scopes.all_groups, true);
  assert.equal(draft.include_topic_groups, false);
  assert.deepEqual([...draft.senders], ["Alice", "Bob"]);

  const payload = mt.draftToPayload(draft, "larkx");
  assert.deepEqual([...payload.filter.scopes], ["dm", "all_groups"]);
  assert.deepEqual([...payload.filter.chats], []);
  assert.deepEqual([...payload.filter.senders], ["Alice", "Bob"]);
  assert.equal("include_topic_groups" in payload.filter, false);
  assert.equal(mt.validatePayload(payload, providers), "");
  assert.equal(mt.scopeSummary(allGroupsRule), "私聊 · 所有群");

  // Enabling include_topic_groups serializes and updates summary.
  const withTopicsPayload = mt.draftToPayload({ ...draft, include_topic_groups: true }, "larkx");
  assert.equal(withTopicsPayload.filter.include_topic_groups, true);
  assert.equal(mt.validatePayload(withTopicsPayload, providers), "");
  assert.equal(mt.scopeSummary({ filter: withTopicsPayload.filter }), "私聊 · 所有群（含话题群）");

  // All-groups-only without dm omits include_muted and passes validation without chats.
  const onlyAll = mt.draftToPayload({
    ...draft,
    scopes: { dm: false, group: false, all_groups: true, at_me: false },
    include_muted: true,
  }, "larkx");
  assert.deepEqual([...onlyAll.filter.scopes], ["all_groups"]);
  assert.equal("include_muted" in onlyAll.filter, false);
  assert.equal(mt.validatePayload(onlyAll, providers), "");
  assert.equal(mt.scopeSummary({ filter: onlyAll.filter }), "所有群");

  // Conflicting group + all_groups is rejected by validatePayload.
  const conflict = { ...payload, filter: { ...payload.filter, scopes: ["group", "all_groups"], chats: ["oc_1"] } };
  assert.ok(mt.validatePayload(conflict, providers).length > 0);
});

test("editor renders all_groups chip, topic-group option, and contextual muted option in zh and en", () => {
  for (const [lang, wantAll, wantTopic, wantMutedDm] of [
    ["zh", "所有群", "包含话题群", "包含免打扰私聊"],
    ["en", "All groups", "Include topic groups", "Include muted DMs"],
  ]) {
    const env = loadEnv(lang);
    const mt = env.collieMsgTriggers;

    // dm + all_groups: shows include_topic_groups and DM-specific muted opt-in, hides group picker.
    const dmAllDraft = mt.ruleToDraft(allGroupsRule, providers);
    const dmAllHtml = mt.renderRuleSheet(makeSheetState(env, dmAllDraft));
    assert.ok(dmAllHtml.includes('data-mt-scope="all_groups"'), `${lang}: missing all_groups chip`);
    assert.ok(dmAllHtml.includes(wantAll), `${lang}: missing all_groups label`);
    assert.ok(dmAllHtml.includes('data-mt-opt="include_topic_groups"'), `${lang}: missing include_topic_groups checkbox`);
    assert.ok(dmAllHtml.includes(wantTopic), `${lang}: missing include_topic_groups label`);
    assert.ok(dmAllHtml.includes('data-mt-opt="include_muted"'), `${lang}: dm+all_groups keeps DM muted checkbox`);
    assert.ok(dmAllHtml.includes(wantMutedDm), `${lang}: dm+all_groups uses DM-specific muted label`);

    // all_groups alone: hides include_muted (since all_groups always excludes muted/folded).
    const onlyAllDraft = { ...dmAllDraft, scopes: { dm: false, group: false, all_groups: true, at_me: false } };
    const onlyAllHtml = mt.renderRuleSheet(makeSheetState(env, onlyAllDraft));
    assert.ok(onlyAllHtml.includes('data-mt-opt="include_topic_groups"'), `${lang}: all_groups shows topic checkbox`);
    assert.ok(!onlyAllHtml.includes('data-mt-opt="include_muted"'), `${lang}: all_groups-only hides include_muted`);

    // Existing group scope: hides include_topic_groups and keeps original controls untouched.
    const groupDraft = { ...dmAllDraft, scopes: { dm: true, group: true, all_groups: false, at_me: false }, chats: ["oc_1"] };
    const groupHtml = mt.renderRuleSheet(makeSheetState(env, groupDraft));
    assert.ok(!groupHtml.includes('data-mt-opt="include_topic_groups"'), `${lang}: group scope hides include_topic_groups`);
    assert.ok(groupHtml.includes('data-mt-opt="include_muted"'), `${lang}: group scope keeps include_muted`);
  }
});

test("controller toggles group and all_groups mutually exclusively and updates include_topic_groups", () => {
  const env = loadEnv("zh");
  const mt = env.collieMsgTriggers;
  const listeners = {};
  const sheet = {
    _html: "",
    open: false,
    isConnected: true,
    get innerHTML() { return this._html; },
    set innerHTML(v) { this._html = v; },
    showModal() { this.open = true; },
    close() { this.open = false; },
    addEventListener() {},
    querySelector: () => null,
  };
  const card = { _html: "", get innerHTML() { return this._html; }, set innerHTML(v) { this._html = v; } };
  const host = {
    isConnected: true,
    innerHTML: "",
    appendChild() {},
    addEventListener(type, fn) { listeners[type] = fn; },
    querySelector(sel) {
      if (sel === '[data-mt-slot="card"]') return card;
      if (sel === "[data-mt-sheet]") return sheet;
      return null;
    },
  };
  const ctrl = mt.createController({
    api: async () => ({ watches: [], providers, enabled: true }),
    toast() {},
    busy() {},
    ask: async () => true,
  });
  ctrl.bind(host, { noWrites: false, groups: [{ id: "oc_1", name: "Group One" }] }, { skipFetch: true });
  ctrl.openRule(null, "config");

  const clickScope = (scope) => listeners.click({
    target: { closest: (sel) => (sel === "button" ? { dataset: { mtScope: scope }, hasAttribute: () => false } : null) },
  });

  // Select 指定群聊 -> then switch to 所有群 -> group turns off automatically.
  clickScope("group");
  assert.equal(ctrl.state.draft.scopes.group, true);
  assert.equal(ctrl.state.draft.scopes.all_groups, false);

  clickScope("all_groups");
  assert.equal(ctrl.state.draft.scopes.all_groups, true);
  assert.equal(ctrl.state.draft.scopes.group, false);

  // Toggle include_topic_groups via change event.
  const optEl = { dataset: { mtOpt: "include_topic_groups" }, checked: true };
  listeners.change({ target: { closest: (sel) => (sel === "[data-mt-opt]" ? optEl : null) } });
  assert.equal(ctrl.state.draft.include_topic_groups, true);

  // Switching back to 指定群聊 clears all_groups.
  clickScope("group");
  assert.equal(ctrl.state.draft.scopes.group, true);
  assert.equal(ctrl.state.draft.scopes.all_groups, false);
});
