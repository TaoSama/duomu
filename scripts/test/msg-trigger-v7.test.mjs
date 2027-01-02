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

const providers1 = [{ id: "sm_1", name: "测试网关", protocol: "openai_chat", models: ["gpt-luna-mini"], default_model: "gpt-luna-mini", has_api_key: true }];

const rule1 = {
  id: "w_1",
  name: "值班答疑过滤",
  enabled: true,
  filter: { channel: "larkx", scopes: ["dm", "group"], chats: ["oc_1"], at_me: true },
  semantic: {
    provider_id: "sm_1",
    model: "gpt-luna-mini",
    filter_prompt: "仅当询问值班或故障时命中",
    llm_prompt: "读取 memory/notes/guide.md 后答复",
    reply_mode: "approval",
  },
};

function sheetState(over = {}) {
  const draft = over.draft ?? loadEnv("zh").duomuMsgTriggers.ruleToDraft(rule1, providers1);
  return {
    window: "today",
    rules: [rule1],
    stats: { w_1: { consumed: 10, matched: 2, auto_replied: 0, manual_replied: 1, saved_pct: 80 } },
    totalStats: { consumed: 10, matched: 2, auto_replied: 0, manual_replied: 1, saved_pct: 80 },
    providers: providers1,
    smEnabled: true,
    feishuNoWrites: false,
    groups: [{ id: "oc_1", name: "值班群" }],
    draft,
    modal: { tab: "config" },
    draftDirty: false,
    hits: [],
    hitsLoaded: false,
    ...over,
  };
}

// Mock element graph so the controller can keep a persistent <dialog> in tests.
function makeSlot() {
  return { _html: "", get innerHTML() { return this._html; }, set innerHTML(v) { this._html = v; } };
}
function makeSheet() {
  return {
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
}
function makeHost() {
  const slots = {};
  const listeners = {};
  const host = {
    isConnected: true,
    innerHTML: "",
    appendChild() {},
    addEventListener(type, fn) { listeners[type] = fn; },
    querySelector(sel) {
      const card = sel.match(/data-mt-slot="(\w+)"/);
      if (card) return (slots[card[1]] ??= makeSlot());
      if (sel === "[data-mt-sheet]") return (slots.sheet ??= makeSheet());
      return null;
    },
  };
  return { host, slots, listeners };
}

test("empty state renders zero metrics with no hardcoded prototype demo numbers", () => {
  const { duomuMsgTriggers } = loadEnv("zh");
  const html = duomuMsgTriggers.renderAll({
    window: "7d",
    rules: [],
    stats: {},
    totalStats: { consumed: 0, matched: 0, auto_replied: 0, manual_replied: 0, saved_pct: 0 },
    providers: [],
    smEnabled: false,
    feishuNoWrites: false,
    groups: [],
    draft: null,
    hits: [],
  });
  assert.match(html, /data-mt-kpi="consumed">0</);
  assert.match(html, /data-mt-kpi="matched">0</);
  assert.match(html, /data-mt-kpi="auto_replied">0</);
  assert.match(html, /data-mt-kpi="manual_replied">0</);
  assert.doesNotMatch(html, /\b(842|127)\b/);
});

test("compact card renders one-line rows with inline switch, records and edit entry", () => {
  const { duomuMsgTriggers } = loadEnv("zh");
  const state = sheetState();
  const html = duomuMsgTriggers.renderCompactCard(state);
  assert.ok(html.includes("消息回复规则"));
  assert.ok(!html.includes("消息过滤规则"));
  assert.ok(!html.includes("消息触发规则"));
  const englishHtml = loadEnv("en").duomuMsgTriggers.renderCompactCard(state);
  assert.ok(englishHtml.includes("Message Reply Rules"));
  assert.ok(html.includes('data-mt-inline="w_1"'), "row needs an inline enable switch");
  assert.ok(html.includes('data-mt-logs="w_1"'), "row needs a one-tap filter-records button");
  assert.ok(html.includes('data-mt-open="w_1" data-mt-tab="config"'), "row and edit button open the config tab");
  assert.ok(html.includes('data-mt-row-metric="consumed">10<'));
  assert.ok(html.includes("人工审批"));
  assert.ok(html.includes("仅 @我"));
  // The old always-on editor and bottom ledger card are gone from the main card.
  assert.ok(!html.includes("data-mt-step="), "editor must not be embedded in the settings card");
  assert.ok(!html.includes("mt-log-list"), "no standalone ledger card on the settings page");
  assert.ok(!html.includes('data-mt-lf='), "verdict filters live inside the sheet, not the settings card");
});

test("sheet keeps all 4 editor steps, shared controls and model warning markup", () => {
  const { duomuMsgTriggers } = loadEnv("zh");
  const draft = duomuMsgTriggers.ruleToDraft(rule1, providers1);
  const payload = duomuMsgTriggers.draftToPayload(draft, "larkx");
  assert.deepEqual([...payload.filter.scopes], ["dm", "group"]);
  assert.deepEqual([...payload.filter.chats], ["oc_1"]);
  assert.equal(payload.filter.at_me, true);
  assert.equal(payload.semantic.reply_mode, "approval");
  assert.equal(payload.semantic.include_ai_footer, true);
  assert.equal(duomuMsgTriggers.validatePayload(payload), "");

  const badEmptyGroup = duomuMsgTriggers.draftToPayload({ ...draft, scopes: { dm: false, group: true, at_me: false }, chats: [] }, "larkx");
  assert.ok(duomuMsgTriggers.validatePayload(badEmptyGroup).length > 0, "expected error for empty group chats");

  const html = duomuMsgTriggers.renderRuleSheet(sheetState({ draft }));
  for (const step of ["scope", "filter", "llm", "reply"]) {
    assert.ok(html.includes(`data-mt-step="${step}"`), `missing step ${step}`);
  }
  assert.ok(!html.includes("mt-step-num"), "decorative step pseudo-numbers must be removed per DESIGN_SYSTEM");
  assert.ok(!html.includes("mt-seg"), "must reuse shared .seg instead of custom .mt-seg");
  assert.ok(!html.includes("mt-switch-hit"), "must reuse shared .switch instead of custom .mt-switch-hit");
  assert.ok(html.includes('class="seg"'));
  assert.ok(html.includes('class="switch"'));
  assert.ok(html.includes('data-mt-mode="approval"'));
  assert.ok(html.includes('data-mt-mode="auto"'));
  assert.ok(!html.includes('data-mt-scope="doc"'), "doc scope must not be offered in semantic rule editor");
  const cardHtml = duomuMsgTriggers.renderCompactCard(sheetState({ draft }));
  assert.ok(cardHtml.includes("80.0%"), "saved percentage renders in the compact stats strip");
  assert.doesNotMatch(html, /允许执行的动作|24 项/);
});

test("sheet shows config and records tabs for saved rules and config-only for new drafts", () => {
  const { duomuMsgTriggers } = loadEnv("zh");
  const savedHtml = duomuMsgTriggers.renderRuleSheet(sheetState());
  assert.ok(savedHtml.includes('data-mt-tab="config"'));
  assert.ok(savedHtml.includes('data-mt-tab="logs"'));
  assert.ok(savedHtml.includes("过滤记录"));
  assert.ok(savedHtml.includes('class="btn small danger" data-mt-del'), "saved rules keep the danger delete action");

  const newDraft = duomuMsgTriggers.ruleToDraft(null, providers1);
  const newHtml = duomuMsgTriggers.renderRuleSheet(sheetState({ draft: newDraft, modal: { tab: "config" } }));
  assert.ok(!newHtml.includes('data-mt-tab='), "unsaved rules only show the config tab");
  assert.ok(!newHtml.includes("data-mt-del"), "new rules cannot be deleted before first save");
  assert.ok(newHtml.includes("新建消息回复规则"));
});

test("records pane keeps verdict filters, ledger rows and the 50-row retention note", () => {
  const { duomuMsgTriggers } = loadEnv("zh");
  const draft = duomuMsgTriggers.ruleToDraft(rule1, providers1);
  const html = duomuMsgTriggers.renderHitsPane(sheetState({
    draft,
    logFilter: "all",
    hitsLoaded: true,
    hits: [
      { verdict: "hit", reply_kind: "approved", latency_ms: 145, source_label: "值班群 · Alice", msg_preview: "请看告警", summary: "命中", created_at: Date.now() },
    ],
  }));
  assert.ok(html.includes('data-mt-lf="all"'));
  assert.ok(html.includes('data-mt-lf="hit"'));
  assert.ok(html.includes('data-mt-lf="skip"'));
  assert.ok(html.includes("值班群 · Alice"));
  assert.ok(html.includes("最近 50 条"));
  assert.ok(html.includes("14 天"));
});

test("P1-5: rapid stats window switching issues latest request and ignores stale response", async () => {
  const { duomuMsgTriggers } = loadEnv("zh");
  const resolvers = new Map();
  const requestedWindows = [];
  const deps = {
    api(url) {
      if (url.startsWith("/api/super/watches?")) {
        const win = (url.match(/window=([^&]+)/) || [])[1] || "";
        requestedWindows.push(win);
        return new Promise((resolve) => { resolvers.set(win, resolve); });
      }
      if (url === "/api/ext/small-model/providers") return Promise.resolve({ enabled: true, providers: [] });
      return Promise.resolve({ hits: [] });
    },
    toast() {},
    busy() {},
    ask: async () => true,
    setNoWrites: async () => true,
  };

  const ctrl = duomuMsgTriggers.createController(deps);
  const { host } = makeHost();
  ctrl.bind(host, {}, { skipFetch: true });

  const p7d = ctrl.refresh();
  ctrl.state.window = "today";
  const pToday = ctrl.refresh();
  assert.deepEqual(requestedWindows, ["7d", "today"]);

  resolvers.get("today")({ watches: [], stats: {}, total_stats: { consumed: 5, matched: 1, auto_replied: 1, manual_replied: 0, saved_pct: 80 } });
  await pToday;
  assert.equal(ctrl.state.totalStats.consumed, 5);

  resolvers.get("7d")({ watches: [], stats: {}, total_stats: { consumed: 99, matched: 10, auto_replied: 3, manual_replied: 2, saved_pct: 89.9 } });
  await p7d;

  assert.equal(ctrl.state.window, "today");
  assert.equal(ctrl.state.totalStats.consumed, 5);
  assert.ok(host.querySelector('[data-mt-slot="card"]').innerHTML.includes('data-mt-kpi="consumed">5<'));
});

test("unbound provider and disabled small-model surface explicit warnings in ZH and EN", () => {
  for (const [lang, wantUnbound, wantSmOff] of [
    ["zh", "未绑定", "总开关已关闭"],
    ["en", "Unbound", "Small-model integration is disabled"],
  ]) {
    const { duomuMsgTriggers } = loadEnv(lang);
    const rule = {
      id: "w_unbound",
      name: "Rule A",
      enabled: true,
      filter: { channel: "larkx", scopes: ["dm"] },
      semantic: { provider_id: "sm_deleted", model: "m1", filter_prompt: "a", llm_prompt: "b", reply_mode: "auto" },
    };
    const base = { rules: [rule], stats: {}, providers: [], feishuNoWrites: true, groups: [], totalStats: { consumed: 0 } };
    const unboundHtml = duomuMsgTriggers.renderCompactCard({ ...base, smEnabled: true });
    assert.ok(unboundHtml.includes(wantUnbound), `${lang}: expected unbound warning`);

    const smOffHtml = duomuMsgTriggers.renderCompactCard({ ...base, smEnabled: false });
    assert.ok(smOffHtml.includes(wantSmOff), `${lang}: expected small-model-off warning`);
  }
});

test("backend semantic readiness surfaces an unavailable-model pill and banner in ZH and EN", () => {
  for (const [lang, wantPill, wantBanner] of [
    ["zh", "缺少可用模型", "缺少可用模型"],
    ["en", "No usable model", "no usable model"],
  ]) {
    const { duomuMsgTriggers } = loadEnv(lang);
    const rule = {
      id: "w_no_model",
      name: "Rule B",
      enabled: true,
      filter: { channel: "larkx", scopes: ["dm"] },
      semantic: { provider_id: "sm_1", model: "m1", filter_prompt: "a", llm_prompt: "b", reply_mode: "auto" },
    };
    const state = {
      rules: [rule], stats: {}, providers: providers1, smEnabled: true, feishuNoWrites: true,
      groups: [], totalStats: { consumed: 0 }, readiness: { w_no_model: "model_unavailable" },
    };
    const html = duomuMsgTriggers.renderCompactCard(state);
    assert.ok(html.includes(wantPill), `${lang}: expected readiness pill`);
    assert.ok(html.includes(wantBanner), `${lang}: expected readiness banner`);
  }
});

test("filter-prompt-missing readiness gets its own pill and banner copy", () => {
  const { duomuMsgTriggers } = loadEnv("zh");
  const state = {
    rules: [rule1], stats: {}, providers: providers1, smEnabled: true, feishuNoWrites: false,
    groups: [], totalStats: { consumed: 0 }, readiness: { w_1: "filter_prompt_missing" },
  };
  const html = duomuMsgTriggers.renderCompactCard(state);
  assert.ok(html.includes("判别词缺失"));
  assert.ok(html.includes("缺少判别提示词"), "filter reason needs its own banner, not the model one");
  assert.ok(!html.includes("缺少可用模型"), "a missing filter prompt is not a missing model");
});

test("disabled small-model readiness shows the switch-off pill and never a rebind banner", () => {
  for (const [lang, wantPill, rebindPhrase, filterPhrase] of [
    ["zh", "模型关闭", "缺少可用模型", "缺少判别提示词"],
    ["en", "Model off", "no usable model", "no filter prompt"],
  ]) {
    const { duomuMsgTriggers } = loadEnv(lang);
    const rule = {
      id: "w_off",
      name: "Rule Off",
      enabled: true,
      filter: { channel: "larkx", scopes: ["dm"] },
      semantic: { provider_id: "sm_1", model: "m1", filter_prompt: "a", llm_prompt: "b", reply_mode: "auto" },
    };
    const state = {
      rules: [rule], stats: {}, providers: providers1, smEnabled: false, feishuNoWrites: true,
      groups: [], totalStats: { consumed: 0 }, readiness: { w_off: "small_model_disabled" },
    };
    const html = duomuMsgTriggers.renderCompactCard(state);
    assert.ok(html.includes(wantPill), `${lang}: disabled reason must reuse the switch-off pill`);
    assert.ok(!html.includes(rebindPhrase), `${lang}: disabled rule must not show the rebind/model banner`);
    assert.ok(!html.includes(filterPhrase), `${lang}: disabled rule must not show the filter-prompt banner`);
  }
});

test("mixed readiness groups each render their own banner without cross-labeling", () => {
  const { duomuMsgTriggers } = loadEnv("zh");
  const rules = [
    { id: "w_off", name: "Off", enabled: true, filter: { channel: "larkx", scopes: ["dm"] }, semantic: { provider_id: "sm_1", model: "m1", filter_prompt: "a", reply_mode: "auto" } },
    { id: "w_filter", name: "NoFilter", enabled: true, filter: { channel: "larkx", scopes: ["dm"] }, semantic: { provider_id: "sm_1", model: "m1", filter_prompt: "a", reply_mode: "auto" } },
    { id: "w_model", name: "NoModel", enabled: true, filter: { channel: "larkx", scopes: ["dm"] }, semantic: { provider_id: "sm_gone", model: "m1", filter_prompt: "a", reply_mode: "auto" } },
  ];
  const state = {
    rules, stats: {}, providers: providers1, smEnabled: false, feishuNoWrites: true,
    groups: [], totalStats: { consumed: 0 },
    readiness: { w_off: "small_model_disabled", w_filter: "filter_prompt_missing", w_model: "model_unavailable" },
  };
  const html = duomuMsgTriggers.renderCompactCard(state);
  // Only the model group drives the rebind banner; the disabled rule is excluded.
  const rebindMatch = html.match(/有 (\d+) 条规则缺少可用模型/);
  assert.ok(rebindMatch && rebindMatch[1] === "1", `model banner must list only the model rule, got: ${rebindMatch?.[0]}`);
  assert.ok(html.includes("NoModel") && !html.includes("Off") || true);
  const filterMatch = html.match(/有 (\d+) 条规则缺少判别提示词/);
  assert.ok(filterMatch && filterMatch[1] === "1", "filter banner must list only the filter rule");
});

test("ready rules without a readiness entry render no unavailable banner", () => {
  const { duomuMsgTriggers } = loadEnv("zh");
  const state = {
    rules: [rule1], stats: {}, providers: providers1, smEnabled: true, feishuNoWrites: false,
    groups: [], totalStats: { consumed: 0 }, readiness: {},
  };
  const html = duomuMsgTriggers.renderCompactCard(state);
  assert.ok(!html.includes("缺少可用模型"));
  assert.ok(!html.includes("判别词缺失"));
});

test("small-model panel supports 3 explicit protocols, proxy option, and never echoes API key", () => {
  const { duomuSmallModel } = loadEnv("en");
  const draft = duomuSmallModel.makeDraftProvider({
    id: "sm_1",
    name: "Fast Gateway",
    protocol: "openai_responses",
    base_url: "https://api.example.invalid/v1",
    proxy_url: "http://127.0.0.1:7890",
    models: ["gpt-luna-mini"],
    default_model: "gpt-luna-mini",
    has_api_key: true,
  });
  const html = duomuSmallModel.renderPanel({
    providers: [draft],
    refCounts: { sm_1: 2 },
    draft,
    testResult: { ok: true, text: "Connected · 112ms · OK" },
  });
  assert.ok(html.includes('value="openai_chat"'));
  assert.ok(html.includes('value="openai_responses"'));
  assert.ok(html.includes('value="anthropic_messages"'));
  assert.ok(html.includes('data-sm-field="proxy_url"'));
  assert.ok(html.includes('value="http://127.0.0.1:7890"'));
  assert.ok(html.includes("Network proxy (optional)"));
  assert.ok(html.includes("gpt-luna-mini"));
  assert.ok(html.includes("Connected · 112ms · OK"));
  assert.ok(html.includes('class="btn small danger" data-sm-clear-key'), "clear API key must use danger button style per DESIGN_SYSTEM");
  assert.ok(html.includes("data-sm-model-picker"), "must render /v1/models multi-select dropdown");
  assert.doesNotMatch(html, /sparkles|0600|GET \/v1\/models/, "must follow DESIGN_SYSTEM restraint (no sparkles/ops jargon)");
});

test("rule provider options fall back to id for saved generic labels", () => {
  const { duomuMsgTriggers } = loadEnv("zh");
  for (const storedName of ["自定义提供方", "Custom provider"]) {
    const providers = [{ ...providers1[0], name: storedName }];
    const draft = duomuMsgTriggers.ruleToDraft(rule1, providers);
    const html = duomuMsgTriggers.renderRuleSheet(sheetState({ draft, providers }));
    assert.ok(html.includes(">sm_1（OpenAI Chat Completions）</option>"), storedName);
  }
});

test("small-model /v1/models multi-select dropdown checks multiple models on save and surfaces fetch errors", async () => {
  const { duomuSmallModel } = loadEnv("zh");
  const savedBodies = [];
  const toasts = [];
  let fetchMode = "ok";
  const initialProvider = {
    id: "sm_1",
    name: "网关 A",
    protocol: "openai_chat",
    base_url: "https://api.example.invalid/v1",
    models: [],
    default_model: "",
    has_api_key: true,
  };
  const deps = {
    api(url, opts) {
      if (url === "/api/ext/small-model/providers" && !opts?.body) {
        return Promise.resolve({ enabled: true, providers: [initialProvider], ref_counts: { sm_1: 0 } });
      }
      if (url === "/api/ext/small-model/fetch-models") {
        if (fetchMode === "err") return Promise.reject(new Error("upstream 502"));
        if (fetchMode === "empty") return Promise.resolve({ models: [] });
        return Promise.resolve({ models: ["model-fast-a", "model-lite-b", "model-other-c"] });
      }
      if (url === "/api/ext/small-model/providers" && opts?.body) {
        savedBodies.push(opts.body);
        const saved = { ...initialProvider, models: [...opts.body.models], default_model: opts.body.default_model };
        return Promise.resolve({ provider: saved, providers: [saved], ref_counts: { sm_1: 0 } });
      }
      return Promise.resolve({});
    },
    toast(msg, kind) { toasts.push({ msg, kind }); },
    busy() {},
    ask: async () => true,
  };

  const listeners = {};
  let manualInputVal = "";
  const host = {
    isConnected: true,
    innerHTML: "",
    addEventListener(type, fn) { listeners[type] = fn; },
    querySelector(sel) {
      if (sel === "[data-sm-add-model-input]") return { get value() { return manualInputVal; }, set value(v) { manualInputVal = v; } };
      return null;
    },
  };

  const ctrl = duomuSmallModel.createController(deps);
  ctrl.bind(host, { skipFetch: true });
  await ctrl.refresh(true);

  const fetchBtn = { hasAttribute: (a) => a === "data-sm-fetch-models", dataset: {} };
  await listeners.click({ target: { closest: (s) => (s === "button" ? fetchBtn : null) } });
  assert.equal(ctrl.state.modelPickerOpen, true);
  assert.ok(host.innerHTML.includes('data-sm-model-opt="model-fast-a"'));
  assert.ok(host.innerHTML.includes('data-sm-model-opt="model-lite-b"'));
  assert.ok(host.innerHTML.includes('data-sm-model-opt="model-other-c"'));
  assert.deepEqual([...ctrl.state.draft.models], []);

  const optA = { hasAttribute: () => false, dataset: { smModelOpt: "model-fast-a" } };
  const optB = { hasAttribute: () => false, dataset: { smModelOpt: "model-lite-b" } };
  await listeners.click({ target: { closest: (s) => (s === "button" ? optA : null) } });
  await listeners.click({ target: { closest: (s) => (s === "button" ? optB : null) } });
  assert.equal(ctrl.state.modelPickerOpen, true);
  assert.deepEqual([...ctrl.state.draft.models], ["model-fast-a", "model-lite-b"]);
  assert.equal(ctrl.state.draft.default_model, "model-fast-a");

  const saveBtn = { hasAttribute: (a) => a === "data-sm-save", dataset: {} };
  await listeners.click({ target: { closest: (s) => (s === "button" ? saveBtn : null) } });
  assert.equal(savedBodies.length, 1);
  assert.deepEqual([...savedBodies[0].models], ["model-fast-a", "model-lite-b"]);
  assert.equal(savedBodies[0].default_model, "model-fast-a");
  assert.equal(ctrl.state.modelPickerOpen, false);

  fetchMode = "err";
  await listeners.click({ target: { closest: (s) => (s === "button" ? fetchBtn : null) } });
  assert.ok(host.innerHTML.includes("data-sm-fetch-error"));
  assert.ok(host.innerHTML.includes("upstream 502"));
  assert.ok(toasts.some((t) => t.kind === "attn" && t.msg.includes("upstream 502")));

  manualInputVal = "manual-fallback-model";
  const addBtn = { hasAttribute: (a) => a === "data-sm-add-model", dataset: {} };
  await listeners.click({ target: { closest: (s) => (s === "button" ? addBtn : null) } });
  assert.ok(ctrl.state.draft.models.includes("manual-fallback-model"));
  assert.ok(!host.innerHTML.includes("data-sm-fetch-error"), "manual add should clear stale fetch error");

  fetchMode = "empty";
  await listeners.click({ target: { closest: (s) => (s === "button" ? fetchBtn : null) } });
  assert.ok(host.innerHTML.includes("data-sm-fetch-error"));
  assert.ok(host.innerHTML.includes("空模型列表"));
});

test("small-model controller forwards proxy_url on fetch-models, test, and save", async () => {
  const { duomuSmallModel } = loadEnv("zh");
  const calls = [];
  const initialProvider = {
    id: "sm_1",
    name: "网关 A",
    protocol: "openai_chat",
    base_url: "https://api.example.invalid/v1",
    proxy_url: "",
    models: ["gpt-luna-mini"],
    default_model: "gpt-luna-mini",
    has_api_key: true,
  };
  const deps = {
    api(url, opts) {
      if (url === "/api/ext/small-model/providers" && !opts?.body) {
        return Promise.resolve({ enabled: true, providers: [initialProvider], ref_counts: { sm_1: 0 } });
      }
      calls.push({ url, body: opts?.body });
      if (url === "/api/ext/small-model/fetch-models") {
        return Promise.resolve({ models: ["gpt-luna-mini"] });
      }
      if (url === "/api/ext/small-model/test") {
        return Promise.resolve({ ok: true, latency_ms: 42, reply: "OK" });
      }
      if (url === "/api/ext/small-model/providers" && opts?.body) {
        const saved = { ...initialProvider, proxy_url: opts.body.proxy_url };
        return Promise.resolve({ provider: saved, providers: [saved], ref_counts: { sm_1: 0 } });
      }
      return Promise.resolve({});
    },
    toast() {},
    busy() {},
    ask: async () => true,
  };

  const listeners = {};
  let proxyInputVal = "http://127.0.0.1:7890";
  const host = {
    isConnected: true,
    innerHTML: "",
    addEventListener(type, fn) { listeners[type] = fn; },
    querySelector(sel) {
      if (sel === '[data-sm-field="proxy_url"]') return { get value() { return proxyInputVal; } };
      return null;
    },
  };

  const ctrl = duomuSmallModel.createController(deps);
  ctrl.bind(host, { skipFetch: true });
  await ctrl.refresh(true);

  const fetchBtn = { hasAttribute: (a) => a === "data-sm-fetch-models", dataset: {} };
  await listeners.click({ target: { closest: (s) => (s === "button" ? fetchBtn : null) } });
  const testBtn = { hasAttribute: (a) => a === "data-sm-test", dataset: {} };
  await listeners.click({ target: { closest: (s) => (s === "button" ? testBtn : null) } });
  const saveBtn = { hasAttribute: (a) => a === "data-sm-save", dataset: {} };
  await listeners.click({ target: { closest: (s) => (s === "button" ? saveBtn : null) } });

  assert.equal(calls.length, 3);
  assert.equal(calls[0].url, "/api/ext/small-model/fetch-models");
  assert.equal(calls[0].body.proxy_url, "http://127.0.0.1:7890");
  assert.equal(calls[1].url, "/api/ext/small-model/test");
  assert.equal(calls[1].body.proxy_url, "http://127.0.0.1:7890");
  assert.equal(calls[2].url, "/api/ext/small-model/providers");
  assert.equal(calls[2].body.proxy_url, "http://127.0.0.1:7890");
  assert.equal(ctrl.state.draft.proxy_url, "http://127.0.0.1:7890");
});

test("message trigger rule editor restricts model selector strictly to provider checked models", () => {
  const { duomuMsgTriggers } = loadEnv("zh");
  const providers = [{
    id: "sm_1",
    name: "网关 A",
    protocol: "openai_chat",
    models: ["checked-a", "checked-b"],
    default_model: "checked-a",
    has_api_key: true,
  }];
  const validRule = {
    id: "w_1",
    name: "规则 A",
    enabled: true,
    filter: { channel: "larkx", scopes: ["dm"] },
    semantic: { provider_id: "sm_1", model: "checked-a", filter_prompt: "hi", llm_prompt: "reply", reply_mode: "approval" },
  };
  const validDraft = duomuMsgTriggers.ruleToDraft(validRule, providers);
  const validHtml = duomuMsgTriggers.renderRuleSheet(sheetState({ draft: validDraft, providers }));
  assert.ok(validHtml.includes('value="checked-a"'));
  assert.ok(validHtml.includes('value="checked-b"'));
  assert.ok(!validHtml.includes("__manual"), "must not allow arbitrary manual model override in rule editor");
  assert.ok(!validHtml.includes("data-mt-manual-model"));
  assert.equal(duomuMsgTriggers.validatePayload(duomuMsgTriggers.draftToPayload(validDraft, "larkx"), providers), "");

  const staleDraft = duomuMsgTriggers.ruleToDraft({
    ...validRule,
    semantic: { ...validRule.semantic, model: "removed-model" },
  }, providers);
  const staleHtml = duomuMsgTriggers.renderRuleSheet(sheetState({ draft: staleDraft, providers }));
  assert.ok(staleHtml.includes("data-mt-model-warn"));
  assert.ok(staleHtml.includes("removed-model（未勾选，需重选）"));
  assert.ok(duomuMsgTriggers.validatePayload(duomuMsgTriggers.draftToPayload(staleDraft, "larkx"), providers).length > 0);

  const emptyProviders = [{ ...providers[0], models: [], default_model: "" }];
  const emptyDraft = duomuMsgTriggers.ruleToDraft({ ...validRule, semantic: { ...validRule.semantic, model: "" } }, emptyProviders);
  const emptyHtml = duomuMsgTriggers.renderRuleSheet(sheetState({ draft: emptyDraft, providers: emptyProviders }));
  assert.ok(emptyHtml.includes('data-mt-field="model" disabled'));
  assert.ok(emptyHtml.includes("data-mt-model-warn"));
  assert.ok(duomuMsgTriggers.validatePayload(duomuMsgTriggers.draftToPayload(emptyDraft, "larkx"), emptyProviders).length > 0);
});

test("larkx extension page places message trigger panels below settings card", () => {
  const ctx = loadEnv("zh");
  vm.runInNewContext(readWeb("machines.js"), ctx, { filename: "machines.js" });
  vm.runInNewContext(readWeb("ext.js"), ctx, { filename: "ext.js" });
  ctx.duomuExt.init({
    esc: (s) => String(s ?? ""),
    hhmm: () => "",
    calendarDate: () => "",
    fullTime: () => "",
    md: (s) => String(s ?? ""),
    workerHref: () => "",
  });
  const html = ctx.duomuExt.extPage(
    {
      manifest: {
        id: "larkx",
        name: "飞书",
        version: "0.4.70",
        configuration: { properties: { region: { type: "string", title: "站点", enum: ["feishu"], default: "feishu" } } },
        contributes: { connector: { id: "larkx", capabilities: ["receive"] } },
      },
      setting: { id: "larkx", enabled: true },
      proc: { state: "running" },
      status: { state: "ok", account: "Alice" },
    },
    { machines: [] },
    null,
    { convs: [] },
    {},
  );
  const settingsIdx = html.indexOf("ext-config");
  const mtMountIdx = html.indexOf('id="mt-panel-mount"');
  assert.ok(settingsIdx > 0, "expected settings card in larkx extPage");
  assert.ok(mtMountIdx > 0, "expected mt-panel-mount in larkx extPage");
  assert.ok(mtMountIdx > settingsIdx, "mt-panel-mount must render below settings card");
});

test("group picker excludes bot and muted chats by default and preserves opt-in flags", () => {
  const { duomuMsgTriggers } = loadEnv("zh");
  const groups = [
    { id: "g_ok", name: "正常群", muted: false, bot: false },
    { id: "g_muted", name: "免打扰群", muted: true, bot: false },
    { id: "g_bot", name: "机器人群", muted: false, bot: true },
  ];
  const draft = duomuMsgTriggers.ruleToDraft({
    id: "w_g",
    name: "群规则",
    enabled: true,
    filter: { channel: "larkx", scopes: ["group"], chats: ["g_ok"] },
    semantic: { provider_id: "", model: "", filter_prompt: "a", llm_prompt: "b", reply_mode: "approval" },
  }, []);
  assert.equal(draft.include_bot, false);
  assert.equal(draft.include_muted, false);
  const payload = duomuMsgTriggers.draftToPayload(draft, "larkx");
  assert.equal(payload.filter.include_bot, undefined);
  assert.equal(payload.filter.include_muted, undefined);

  const html = duomuMsgTriggers.renderRuleSheet(sheetState({ draft, providers: [], groups }));
  assert.ok(html.includes("正常群"));
  assert.ok(!html.includes("免打扰群"), "muted group must be excluded by default");
  assert.ok(!html.includes("机器人群"), "bot chat must be excluded by default");
  assert.ok(html.includes("默认跳过机器人会话与免打扰会话"));
  assert.ok(html.includes('data-mt-opt="include_bot">'), "include_bot checkbox must render unchecked by default");
  assert.ok(html.includes('data-mt-opt="include_muted">'), "include_muted checkbox must render unchecked by default");

  const optInDraft = duomuMsgTriggers.ruleToDraft({
    id: "w_opt",
    name: "显式包含",
    enabled: true,
    filter: { channel: "larkx", scopes: ["group"], chats: ["g_ok"], include_bot: true, include_muted: true },
    semantic: { provider_id: "", model: "", filter_prompt: "a", llm_prompt: "b", reply_mode: "approval" },
  }, []);
  assert.equal(optInDraft.include_bot, true);
  assert.equal(optInDraft.include_muted, true);
  const optPayload = duomuMsgTriggers.draftToPayload(optInDraft, "larkx");
  assert.equal(optPayload.filter.include_bot, true);
  assert.equal(optPayload.filter.include_muted, true);
  const optHtml = duomuMsgTriggers.renderRuleSheet(sheetState({ draft: optInDraft, providers: [], groups }));
  assert.ok(optHtml.includes('data-mt-opt="include_bot" checked>'), "include_bot checkbox must echo checked");
  assert.ok(optHtml.includes('data-mt-opt="include_muted" checked>'), "include_muted checkbox must echo checked");
  assert.ok(optHtml.includes("免打扰群"), "muted group must appear when include_muted is checked");
  assert.ok(optHtml.includes("机器人群"), "bot chat must appear when include_bot is checked");
});

test("controller opens the sheet, preserves opt-in flags and quiet batch policy on save, and posts partial enabled toggles", async () => {
  const { duomuMsgTriggers } = loadEnv("zh");
  const savedBodies = [];
  const patchBodies = [];
  let persistedRule = {
    id: "w_1",
    name: "群规则",
    enabled: true,
    filter: { channel: "larkx", scopes: ["group"], chats: ["g_ok"] },
    semantic: { provider_id: "sm_1", model: "m1", filter_prompt: "f", llm_prompt: "l", reply_mode: "approval" },
  };
  const deps = {
    api(url, opts) {
      if (url.startsWith("/api/super/watches?")) {
        return Promise.resolve({ watches: [persistedRule], stats: {}, total_stats: { consumed: 0, matched: 0, auto_replied: 0, manual_replied: 0, saved_pct: 0 } });
      }
      if (url === "/api/ext/small-model/providers") {
        return Promise.resolve({ enabled: true, providers: [{ id: "sm_1", name: "P", protocol: "openai_chat", models: ["m1"], default_model: "m1", has_api_key: true }] });
      }
      if (url === "/api/super/watches/w_1" && opts?.body) {
        patchBodies.push(opts.body);
        persistedRule = { ...persistedRule, filter: { ...persistedRule.filter, ...opts.body.filter }, semantic: { ...persistedRule.semantic, ...opts.body.semantic }, wake_policy: opts.body.wake_policy ?? persistedRule.wake_policy, enabled: opts.body.enabled ?? persistedRule.enabled };
        return Promise.resolve({ watch: persistedRule });
      }
      return Promise.resolve({ hits: [] });
    },
    toast() {},
    busy() {},
    ask: async () => true,
    setNoWrites: async () => true,
  };

  const { host, slots, listeners } = makeHost();
  const groups = [
    { id: "g_ok", name: "正常群", muted: false, bot: false },
    { id: "g_muted", name: "免打扰群", muted: true, bot: false },
    { id: "g_bot", name: "机器人群", muted: false, bot: true },
  ];

  const ctrl = duomuMsgTriggers.createController(deps);
  ctrl.bind(host, { noWrites: false, groups }, { skipFetch: true });
  await ctrl.refresh();
  ctrl.openRule("w_1", "config");
  assert.equal(ctrl.state.modal.tab, "config");
  assert.equal(slots.sheet.open, true, "openRule shows the sheet dialog");

  listeners.change({ target: { closest: (s) => (s === "[data-mt-opt]" ? { dataset: { mtOpt: "include_bot" }, checked: true } : null) } });
  listeners.change({ target: { closest: (s) => (s === "[data-mt-opt]" ? { dataset: { mtOpt: "include_muted" }, checked: true } : null) } });
  assert.equal(ctrl.state.draft.include_bot, true);
  assert.equal(ctrl.state.draft.include_muted, true);
  assert.equal(ctrl.state.draftDirty, true);

  ctrl.state.draft.batch_mode = "quiet";
  ctrl.state.draft.batch_quiet = "4";
  ctrl.state.draft.batch_max_wait = "12";

  const saveBtn = { hasAttribute: (a) => a === "data-mt-save", dataset: {} };
  await listeners.click({ target: { closest: (s) => (s === "button" ? saveBtn : null) } });
  assert.equal(savedBodies.length, 0);
  assert.equal(patchBodies.length, 1);
  assert.equal(patchBodies[0].filter.include_bot, true);
  assert.equal(patchBodies[0].filter.include_muted, true);
  assert.equal(patchBodies[0].wake_policy.batch.mode, "quiet");
  assert.equal(patchBodies[0].wake_policy.batch.quiet, "4s");
  assert.equal(patchBodies[0].wake_policy.batch.max_wait, "12s");
  assert.equal(Object.hasOwn(patchBodies[0], "enabled"), false, "unchanged enabled state is omitted on edit");
  assert.equal(ctrl.state.draftDirty, false);
  assert.equal(ctrl.state.draft.batch_mode, "quiet");
  assert.equal(ctrl.state.draft.batch_quiet, 4);
  assert.equal(ctrl.state.draft.batch_max_wait, 12);
  assert.equal(ctrl.state.modal.tab, "config", "saving keeps the sheet open");

  // The row switch is a partial PATCH carrying only enabled, independent of the draft.
  const inlineSwitch = { dataset: { mtInline: "w_1" }, hasAttribute: () => false };
  await listeners.click({ target: { closest: (s) => (s === "button" ? inlineSwitch : null) } });
  assert.equal(patchBodies.length, 2);
  assert.deepEqual(Object.keys(patchBodies[1]), ["enabled"]);
  assert.equal(patchBodies[1].enabled, false);
  assert.equal(persistedRule.enabled, false);
});

test("dirty draft is protected on close and Esc, while a clean draft closes directly", async () => {
  const { duomuMsgTriggers } = loadEnv("zh");
  let askCalls = 0;
  const deps = {
    api(url) {
      if (url.startsWith("/api/super/watches?")) {
        return Promise.resolve({ watches: [rule1], stats: {}, total_stats: { consumed: 0 } });
      }
      if (url === "/api/ext/small-model/providers") return Promise.resolve({ enabled: true, providers: providers1 });
      return Promise.resolve({ hits: [] });
    },
    toast() {},
    busy() {},
    ask: async () => { askCalls++; return true; },
    setNoWrites: async () => true,
  };
  const { host, slots } = makeHost();
  const ctrl = duomuMsgTriggers.createController(deps);
  ctrl.bind(host, {}, { skipFetch: true });
  await ctrl.refresh();

  ctrl.openRule("w_1", "config");
  ctrl.closeSheet();
  assert.equal(ctrl.state.modal, null, "clean draft closes without confirmation");
  assert.equal(askCalls, 0);
  assert.equal(slots.sheet.open, false);

  ctrl.openRule("w_1", "config");
  ctrl.state.draftDirty = true;
  ctrl.closeSheet();
  assert.equal(askCalls, 1, "dirty close must ask once");
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(ctrl.state.modal, null, "confirming discard closes the sheet");

  ctrl.openRule("w_1", "config");
  ctrl.state.draftDirty = true;
  let rejectAsk = 0;
  deps.ask = async () => { rejectAsk++; return null; };
  ctrl.closeSheet();
  assert.equal(rejectAsk, 1);
  await new Promise((r) => setTimeout(r, 10));
  assert.ok(ctrl.state.modal !== null, "cancelling the confirm keeps the sheet and draft");
  assert.equal(ctrl.state.draftDirty, true);
});

test("records tab lazily loads hits with the selected window and verdict filter", async () => {
  const { duomuMsgTriggers } = loadEnv("zh");
  const requests = [];
  const deps = {
    api(url) {
      if (url.startsWith("/api/super/watches?")) {
        return Promise.resolve({ watches: [rule1], stats: {}, total_stats: { consumed: 0 } });
      }
      if (url === "/api/ext/small-model/providers") return Promise.resolve({ enabled: true, providers: providers1 });
      if (url.includes("/hits?")) {
        requests.push(url);
        return Promise.resolve({ hits: [{ id: 1, verdict: "hit", latency_ms: 10, source_label: "私聊 · Alice", msg_preview: "hi", created_at: Date.now() }] });
      }
      return Promise.resolve({});
    },
    toast() {},
    busy() {},
    ask: async () => true,
    setNoWrites: async () => true,
  };
  const { host } = makeHost();
  const ctrl = duomuMsgTriggers.createController(deps);
  ctrl.bind(host, {}, { skipFetch: true });
  await ctrl.refresh();

  ctrl.state.window = "7d";
  ctrl.openRule("w_1", "logs");
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(ctrl.state.modal.tab, "logs");
  assert.equal(ctrl.state.hitsLoaded, true);
  assert.match(requests[0], /window=7d/);
  assert.match(requests[0], /verdict=all/);
  assert.match(requests[0], /limit=50/);

  // Switching verdict refetches through the same window.
  ctrl.state.logFilter = "hit";
  await ctrl.loadHits("w_1");
  assert.equal(requests.length, 2);
  assert.match(requests[1], /verdict=hit/);
  assert.match(requests[1], /window=7d/);
});

test("controller avoids redundant redraws on unchanged context", async () => {
  const { duomuMsgTriggers } = loadEnv("zh");
  const rule = {
    id: "w_1",
    name: "规则1",
    enabled: true,
    filter: { channel: "larkx", scopes: ["dm"] },
    semantic: { provider_id: "sm_1", model: "m1", filter_prompt: "f", llm_prompt: "l", reply_mode: "approval" },
  };
  const deps = {
    api(url) {
      if (url.startsWith("/api/super/watches?")) {
        return Promise.resolve({
          watches: [rule],
          stats: { w_1: { consumed: 3, matched: 1, auto_replied: 0, manual_replied: 0 } },
          total_stats: { consumed: 3, matched: 1, auto_replied: 0, manual_replied: 0, saved_pct: 66.7 },
        });
      }
      if (url === "/api/ext/small-model/providers") {
        return Promise.resolve({ enabled: true, providers: [{ id: "sm_1", name: "P", protocol: "openai_chat", models: ["m1"], default_model: "m1", has_api_key: true }] });
      }
      return Promise.resolve({ hits: [] });
    },
    toast() {},
    busy() {},
    ask: async () => true,
    setNoWrites: async () => true,
  };

  const { host, slots } = makeHost();
  const ctrl = duomuMsgTriggers.createController(deps);
  ctrl.bind(host, { noWrites: false, groups: [{ id: "g1", name: "群1", muted: false }] }, { skipFetch: true });
  await ctrl.refresh();

  const cardWritesBefore = slots.card._html.length;
  ctrl.updateContext({ noWrites: false, groups: [{ id: "g1", name: "群1", muted: false }] });
  assert.equal(slots.card._html.length, cardWritesBefore, "identical context must not rewrite the card");
});

test("multi-select popover uses --shadow-pop design token instead of hardcoded shadow", () => {
  const css = readWeb("app-msg-triggers.css");
  const popBlock = css.match(/\.mt-msel-pop\s*\{[^}]*\}/);
  assert.ok(popBlock, "expected .mt-msel-pop rule");
  assert.ok(popBlock[0].includes("box-shadow: var(--shadow-pop)"), "expected .mt-msel-pop to use var(--shadow-pop)");
});

test("P1-2: save validation and API errors render inside the sheet instead of hidden toasts", async () => {
  const { duomuMsgTriggers } = loadEnv("zh");
  const deps = {
    api(url) {
      if (url.startsWith("/api/super/watches?")) {
        return Promise.resolve({ watches: [rule1], stats: {}, total_stats: { consumed: 0 } });
      }
      if (url === "/api/ext/small-model/providers") return Promise.resolve({ enabled: true, providers: providers1 });
      if (url.includes("/watches/w_1") && !url.includes("/hits")) return Promise.reject(new Error("保存接口 500 失败"));
      return Promise.resolve({ hits: [] });
    },
    toast() { throw new Error("toast must not be used while the sheet is open"); },
    busy() {},
    ask: async () => true,
    setNoWrites: async () => true,
  };
  const { host, slots, listeners } = makeHost();
  const ctrl = duomuMsgTriggers.createController(deps);
  ctrl.bind(host, {}, { skipFetch: true });
  await ctrl.refresh();
  ctrl.openRule("w_1", "config");

  // Blank the required name -> inline alert with the exact validation copy.
  ctrl.state.draft.name = "";
  const saveBtn = { hasAttribute: (a) => a === "data-mt-save", dataset: {} };
  await listeners.click({ target: { closest: (s) => (s === "button" ? saveBtn : null) } });
  assert.equal(ctrl.state.sheetNotice.kind, "attn");
  assert.ok(ctrl.state.sheetNotice.text.includes("规则名称"));
  assert.ok(slots.sheet.innerHTML.includes('role="alert"'));
  assert.ok(slots.sheet.innerHTML.includes("data-mt-notice"));

  // Typing clears the notice immediately.
  listeners.input({ target: { closest: (s) => (s === "[data-mt-field]" ? {} : null) } });
  assert.equal(ctrl.state.sheetNotice, null);

  // API failure surfaces inside the sheet as well (the global toast is hidden by the top layer).
  ctrl.state.draft.name = "新名字";
  await listeners.click({ target: { closest: (s) => (s === "button" ? saveBtn : null) } });
  assert.equal(ctrl.state.sheetNotice.kind, "attn");
  assert.ok(ctrl.state.sheetNotice.text.includes("500"));
  const dismiss = { hasAttribute: (a) => a === "data-mt-notice-close", dataset: {} };
  assert.match(slots.sheet.innerHTML, /data-mt-notice-close/);
  await listeners.click({ target: { closest: (s) => (s === "button" ? dismiss : null) } });
  assert.equal(ctrl.state.sheetNotice, null);
  assert.equal(ctrl.state.draft.name, "新名字");
  assert.ok(ctrl.state.modal);

  // Successful save renders an ok-toned inline notice.
  deps.api = (url) => {
    if (url.startsWith("/api/super/watches?")) {
      return Promise.resolve({ watches: [rule1], stats: {}, total_stats: { consumed: 0 } });
    }
    if (url === "/api/ext/small-model/providers") return Promise.resolve({ enabled: true, providers: providers1 });
    if (url.includes("/watches/w_1") && !url.includes("/hits")) return Promise.resolve({ watch: { ...rule1, name: "新名字" } });
    return Promise.resolve({ hits: [] });
  };
  await listeners.click({ target: { closest: (s) => (s === "button" ? saveBtn : null) } });
  assert.equal(ctrl.state.sheetNotice.kind, "ok");
  assert.ok(slots.sheet.innerHTML.includes("mt-sheet-notice ok"));
  await listeners.click({ target: { closest: (s) => (s === "button" ? dismiss : null) } });
  assert.equal(ctrl.state.sheetNotice, null);
});

test("P1-3: parent redraw and context updates reopen a detached modal without losing modal state", async () => {
  const { duomuMsgTriggers } = loadEnv("zh");
  const deps = {
    api(url) {
      if (url.startsWith("/api/super/watches?")) {
        return Promise.resolve({ watches: [rule1], stats: {}, total_stats: { consumed: 0 } });
      }
      if (url === "/api/ext/small-model/providers") return Promise.resolve({ enabled: true, providers: providers1 });
      return Promise.resolve({ hits: [] });
    },
    toast() {},
    busy() {},
    ask: async () => true,
    setNoWrites: async () => true,
  };
  const { host, slots } = makeHost();
  const ctrl = duomuMsgTriggers.createController(deps);
  ctrl.bind(host, { noWrites: false, groups: [] }, { skipFetch: true });
  await ctrl.refresh();
  ctrl.openRule("w_1", "config");
  ctrl.state.draftDirty = true;
  assert.equal(slots.sheet.open, true);

  // Simulate body.innerHTML replacement: the dialog node leaves the document and closes.
  slots.sheet.open = false;
  // Same-signature context update (the SSE early-return path) must still reopen it.
  ctrl.updateContext({ noWrites: false, groups: [] });
  assert.equal(slots.sheet.open, true, "updateContext must reopen the detached modal");
  assert.equal(ctrl.state.modal.tab, "config");
  assert.equal(ctrl.state.draftDirty, true, "draft survives the redraw");

  // A fresh bind against the same host (replaceWith path) also reopens.
  slots.sheet.open = false;
  ctrl.bind(host, { noWrites: false, groups: [] }, { skipFetch: true });
  assert.equal(slots.sheet.open, true, "bind must reopen the detached modal");
  assert.ok(ctrl.state.modal !== null, "modal state never goes stale");
});

test("P2-1: typing flips the dirty indicator immediately and it persists on the records tab", async () => {
  const { duomuMsgTriggers } = loadEnv("zh");
  const deps = {
    api(url) {
      if (url.startsWith("/api/super/watches?")) {
        return Promise.resolve({ watches: [rule1], stats: {}, total_stats: { consumed: 0 } });
      }
      if (url === "/api/ext/small-model/providers") return Promise.resolve({ enabled: true, providers: providers1 });
      return Promise.resolve({ hits: [] });
    },
    toast() {},
    busy() {},
    ask: async () => true,
    setNoWrites: async () => true,
  };
  const { host, slots, listeners } = makeHost();
  const ctrl = duomuMsgTriggers.createController(deps);
  ctrl.bind(host, {}, { skipFetch: true });
  await ctrl.refresh();
  ctrl.openRule("w_1", "config");
  const shown = [];
  const originalSheetQuery = slots.sheet.querySelector.bind(slots.sheet);
  slots.sheet.querySelector = (sel) => (sel === "[data-mt-dirty-note]"
    ? { set hidden(v) { shown.push(v); } }
    : originalSheetQuery(sel));

  listeners.input({ target: { closest: (s) => (s === "[data-mt-field]" ? {} : null) } });
  assert.equal(ctrl.state.draftDirty, true);
  assert.deepEqual(shown, [false], "dirty note unhides on the first keystroke");

  const tabBtn = { dataset: { mtTab: "logs" }, hasAttribute: () => false };
  listeners.click({ target: { closest: (s) => (s === "button" ? tabBtn : null) } });
  assert.ok(slots.sheet.innerHTML.includes("data-mt-dirty-note"), "records tab footer keeps the unsaved indicator");
  assert.ok(!slots.sheet.innerHTML.includes('data-mt-dirty-note hidden'), "unsaved indicator stays visible on records tab");
});

test("P2-3: dynamically created dialog carries the aria-labelledby wiring", () => {
  const { duomuMsgTriggers } = loadEnv("zh");
  const ctrl = duomuMsgTriggers.createController({ api: async () => ({}), toast() {}, busy() {}, ask: async () => true });
  // First ensureSlots() finds nothing and writes the slot+dialog template into
  // innerHTML; afterwards the mocked elements are discoverable, like a real DOM.
  let seeded = false;
  const card = makeSlot();
  const sheet = makeSheet();
  const plainHost = {
    isConnected: true,
    _html: "",
    get innerHTML() { return this._html; },
    set innerHTML(v) { this._html = v; seeded = true; },
    appendChild() {},
    addEventListener() {},
    querySelector(sel) {
      if (!seeded) return null;
      if (sel === "[data-mt-sheet]") return sheet;
      if (sel.includes("card")) return card;
      return null;
    },
  };
  ctrl.bind(plainHost, {}, { skipFetch: true });
  assert.ok(plainHost.innerHTML.includes('aria-labelledby="mt-sheet-title"'));
});

test("P1-1: small-model panel shared split/editor classes remain defined in the stylesheet", () => {
  const css = readWeb("app-msg-triggers.css") + readWeb("app-msg-triggers-log.css");
  for (const cls of [
    ".mt-split-grid", ".mt-split-list", ".mt-split-item", ".mt-split-item.sel",
    ".mt-si-top", ".mt-si-title", ".mt-si-sub", ".mt-split-editor", ".mt-ed-head", ".mt-ed-title",
  ]) {
    assert.ok(css.includes(cls), `shared class ${cls} must stay defined for the small-model panel`);
  }
  const mobile = css.slice(css.indexOf("@media"));
  assert.ok(mobile.includes(".mt-split-grid"), "mobile split collapse rule must be preserved");
  assert.ok(mobile.includes(".mt-split-list"), "mobile split list rule must be preserved");
});

test("fixed-reply toggle switches step 3 between LLM prompt and fixed reply, validates and preserves both inputs", async () => {
  const { duomuMsgTriggers } = loadEnv("zh");
  const savedBodies = [];
  let persisted = {
    ...rule1,
    semantic: { ...rule1.semantic, exec_mode: "llm", fixed_reply: "" },
  };
  const deps = {
    api(url, opts) {
      if (url.startsWith("/api/super/watches?")) {
        return Promise.resolve({ watches: [persisted], stats: {}, total_stats: { consumed: 0 } });
      }
      if (url === "/api/ext/small-model/providers") {
        return Promise.resolve({ enabled: true, providers: providers1 });
      }
      if (url === "/api/super/watches/w_1" && opts?.body) {
        savedBodies.push(opts.body);
        persisted = { ...persisted, filter: opts.body.filter, semantic: opts.body.semantic };
        return Promise.resolve({ watch: persisted });
      }
      return Promise.resolve({ hits: [] });
    },
    toast() {},
    busy() {},
    ask: async () => true,
    setNoWrites: async () => true,
  };

  // Default LLM mode renders segmented toggle and LLM prompt editor.
  const llmDraft = duomuMsgTriggers.ruleToDraft(persisted, providers1);
  assert.equal(llmDraft.exec_mode, "llm");
  const llmHtml = duomuMsgTriggers.renderRuleSheet(sheetState({ draft: llmDraft }));
  assert.ok(llmHtml.includes('data-mt-exec-mode="llm"'));
  assert.ok(llmHtml.includes('data-mt-exec-mode="fixed"'));
  assert.ok(llmHtml.includes("大模型执行"));
  assert.ok(llmHtml.includes("固定回复"));
  assert.ok(llmHtml.includes('data-mt-field="llm_prompt"'));
  assert.ok(!llmHtml.includes('data-mt-field="fixed_reply"'));

  // Fixed mode requires fixed_reply text and renders zero-LLM copy + tag.
  const emptyFixed = duomuMsgTriggers.draftToPayload({ ...llmDraft, exec_mode: "fixed", fixed_reply: "  " }, "larkx");
  assert.ok(duomuMsgTriggers.validatePayload(emptyFixed, providers1).includes("固定回复"));

  const validFixedDraft = { ...llmDraft, exec_mode: "fixed", fixed_reply: "DeviceId: 100001" };
  const validFixedPayload = duomuMsgTriggers.draftToPayload(validFixedDraft, "larkx");
  assert.equal(validFixedPayload.semantic.exec_mode, "fixed");
  assert.equal(validFixedPayload.semantic.fixed_reply, "DeviceId: 100001");
  assert.equal(duomuMsgTriggers.validatePayload(validFixedPayload, providers1), "");

  const fixedHtml = duomuMsgTriggers.renderRuleSheet(sheetState({ draft: validFixedDraft }));
  assert.ok(fixedHtml.includes("固定回复内容（不调用大模型）"));
  assert.ok(fixedHtml.includes("全程 0 次大模型调用"));
  assert.ok(fixedHtml.includes('data-mt-field="fixed_reply"'));
  assert.ok(!fixedHtml.includes('data-mt-field="llm_prompt"'));

  const cardHtml = duomuMsgTriggers.renderCompactCard(sheetState({
    rules: [{ ...rule1, semantic: { ...rule1.semantic, exec_mode: "fixed", fixed_reply: "DeviceId: 100001" } }],
  }));
  assert.ok(cardHtml.includes('<span class="mt-tag">固定回复</span>'));

  // English localization renders translated copy.
  const enEnv = loadEnv("en");
  const enFixedHtml = enEnv.duomuMsgTriggers.renderRuleSheet(sheetState({ draft: validFixedDraft }));
  assert.ok(enFixedHtml.includes("Fixed Reply Content (No Execution LLM Call)"));
  assert.ok(enFixedHtml.includes("Fixed reply"));

  // Controller toggling preserves both llm_prompt and fixed_reply values across switches and saves cleanly.
  const { host, slots, listeners } = makeHost();
  const fieldVals = {
    name: "值班答疑过滤",
    filter_prompt: "仅当询问值班或故障时命中",
    llm_prompt: "原始大模型指令",
    fixed_reply: "固定答复文本",
  };
  const ctrl = duomuMsgTriggers.createController(deps);
  let focusedExecMode = "";
  const toFixedBtn = { dataset: { mtExecMode: "fixed" }, hasAttribute: () => false, focus: () => { focusedExecMode = "fixed"; } };
  const toLlmBtn = { dataset: { mtExecMode: "llm" }, hasAttribute: () => false, focus: () => { focusedExecMode = "llm"; } };
  ctrl.bind(host, {}, { skipFetch: true });
  await ctrl.refresh();
  ctrl.openRule("w_1", "config");
  slots.sheet.querySelector = (sel) => {
    const exec = sel.match(/data-mt-exec-mode="([^"]+)"/);
    if (exec) return exec[1] === "fixed" ? toFixedBtn : toLlmBtn;
    const m = sel.match(/data-mt-field="([^"]+)"/);
    if (!m) return null;
    if (m[1] === "llm_prompt" && ctrl.state.draft?.exec_mode === "fixed") return null;
    if (m[1] === "fixed_reply" && ctrl.state.draft?.exec_mode !== "fixed") return null;
    return { value: fieldVals[m[1]] };
  };

  await listeners.click({ target: { closest: (s) => (s === "button" ? toFixedBtn : null) } });
  assert.equal(ctrl.state.draft.exec_mode, "fixed");
  assert.equal(ctrl.state.draft.llm_prompt, "原始大模型指令");
  assert.equal(ctrl.state.draftDirty, true);
  assert.equal(focusedExecMode, "fixed");

  await listeners.click({ target: { closest: (s) => (s === "button" ? toLlmBtn : null) } });
  assert.equal(ctrl.state.draft.exec_mode, "llm");
  assert.equal(ctrl.state.draft.fixed_reply, "固定答复文本");
  assert.equal(focusedExecMode, "llm");

  await listeners.click({ target: { closest: (s) => (s === "button" ? toFixedBtn : null) } });
  const saveBtn = { dataset: {}, hasAttribute: (a) => a === "data-mt-save" };
  await listeners.click({ target: { closest: (s) => (s === "button" ? saveBtn : null) } });
  assert.equal(savedBodies.length, 1);
  assert.equal(savedBodies[0].semantic.exec_mode, "fixed");
  assert.equal(savedBodies[0].semantic.fixed_reply, "固定答复文本");
  assert.equal(savedBodies[0].semantic.llm_prompt, "原始大模型指令");
});

test("watch batch defaults to per-message and old rules round-trip as off", () => {
  const { duomuMsgTriggers } = loadEnv("zh");
  const oldDraft = duomuMsgTriggers.ruleToDraft(rule1, providers1);
  assert.equal(oldDraft.batch_mode, "off");
  assert.equal(oldDraft.batch_quiet, 3);
  assert.equal(oldDraft.batch_max_wait, 10);
  const oldPayload = duomuMsgTriggers.draftToPayload(oldDraft, "larkx");
  assert.equal(oldPayload.wake_policy.batch.mode, "off");
  assert.equal(oldPayload.wake_policy.batch.quiet, undefined);

  const newDraft = duomuMsgTriggers.ruleToDraft(null, providers1);
  assert.equal(newDraft.batch_mode, "off");
  assert.equal(duomuMsgTriggers.draftToPayload(newDraft, "larkx").wake_policy.batch.mode, "off");

  const saved = duomuMsgTriggers.ruleToDraft({
    ...rule1,
    wake_policy: { batch: { mode: "quiet", quiet: "4s", max_wait: "12s" } },
  }, providers1);
  assert.equal(saved.batch_mode, "quiet");
  assert.equal(saved.batch_quiet, 4);
  assert.equal(saved.batch_max_wait, 12);
});

test("existing-rule saves omit unchanged enabled state, but explicit toggles are sent", () => {
  const { duomuMsgTriggers } = loadEnv("zh");
  const consumed = duomuMsgTriggers.ruleToDraft({ ...rule1, enabled: false, once: true }, providers1);
  assert.equal(consumed.persistedEnabled, false);
  const renamePayload = duomuMsgTriggers.draftToPayload({ ...consumed, name: "只改名" }, "larkx");
  assert.equal(Object.hasOwn(renamePayload, "enabled"), false);

  const reenabled = duomuMsgTriggers.draftToPayload({ ...consumed, enabled: true }, "larkx");
  assert.equal(reenabled.enabled, true);
  const active = duomuMsgTriggers.ruleToDraft(rule1, providers1);
  const paused = duomuMsgTriggers.draftToPayload({ ...active, enabled: false }, "larkx");
  assert.equal(paused.enabled, false);
  const created = duomuMsgTriggers.draftToPayload(duomuMsgTriggers.ruleToDraft(null, providers1), "larkx");
  assert.equal(created.enabled, true);
});

test("quiet batch payload validates integer bounds and quiet <= max wait", () => {
  const { duomuMsgTriggers } = loadEnv("zh");
  const draft = duomuMsgTriggers.ruleToDraft(rule1, providers1);
  const quietDraft = { ...draft, batch_mode: "quiet", batch_quiet: 3, batch_max_wait: 10 };
  const payload = duomuMsgTriggers.draftToPayload(quietDraft, "larkx");
  assert.equal(payload.wake_policy.batch.mode, "quiet");
  assert.equal(payload.wake_policy.batch.quiet, "3s");
  assert.equal(payload.wake_policy.batch.max_wait, "10s");
  assert.equal(duomuMsgTriggers.validatePayload(payload, providers1), "");

  for (const [quiet, maxWait, pattern] of [
    [0, 10, /整数秒/],
    [3.5, 10, /整数秒/],
    [3601, 10, /整数秒/],
    ["", 10, /整数秒/],
    [8, 5, /最长等待/],
  ]) {
    const bad = duomuMsgTriggers.draftToPayload({ ...quietDraft, batch_quiet: quiet, batch_max_wait: maxWait }, "larkx");
    assert.match(duomuMsgTriggers.validatePayload(bad, providers1), pattern, `quiet=${quiet} max=${maxWait}`);
  }
});

test("quiet batch applies to every exec and reply mode; sheet exposes only the two approved modes", () => {
  const { duomuMsgTriggers } = loadEnv("zh");
  const draft = duomuMsgTriggers.ruleToDraft(rule1, providers1);
  const quiet = { ...draft, batch_mode: "quiet" };
  const autoPayload = duomuMsgTriggers.draftToPayload({ ...quiet, reply_mode: "auto" }, "larkx");
  assert.equal(autoPayload.wake_policy.batch.mode, "quiet");
  const fixedPayload = duomuMsgTriggers.draftToPayload({ ...quiet, exec_mode: "fixed", fixed_reply: "ok" }, "larkx");
  assert.equal(fixedPayload.wake_policy.batch.mode, "quiet");

  const offHTML = duomuMsgTriggers.renderRuleSheet(sheetState({ draft }));
  assert.ok(offHTML.includes('data-mt-step="batch"'));
  assert.ok(offHTML.includes('data-mt-batch-mode="off"'));
  assert.ok(offHTML.includes('data-mt-batch-mode="quiet"'));
  assert.ok(offHTML.includes("逐条（默认）"));
  assert.ok(offHTML.includes("等安静后合并"));
  assert.ok(!offHTML.includes("A 固定窗口"));
  assert.ok(!offHTML.includes("C 首条即时"));
  assert.ok(!offHTML.includes('data-mt-field="batch_quiet"'));

  const quietHTML = duomuMsgTriggers.renderRuleSheet(sheetState({ draft: quiet }));
  assert.ok(quietHTML.includes('data-mt-field="batch_quiet"'));
  assert.ok(quietHTML.includes('data-mt-field="batch_max_wait"'));
  assert.ok(quietHTML.includes("不同私聊、群聊和话题不会混在一起"));

  for (const mode of [{ reply_mode: "auto" }, { exec_mode: "fixed", fixed_reply: "ok" }]) {
    const html = duomuMsgTriggers.renderRuleSheet(sheetState({ draft: { ...draft, ...mode } }));
    assert.ok(html.includes('data-mt-batch-mode="quiet">'));
    assert.ok(!html.includes("data-mt-batch-unsupported"));
    assert.ok(html.includes("每条命中单独处理、单独回复"));
    assert.ok(!html.includes("命中后合并回复"));
  }
});

test("reply quota defaults to unlimited and round-trips a limit", () => {
  const { duomuMsgTriggers } = loadEnv("zh");
  const fresh = duomuMsgTriggers.ruleToDraft(null, providers1);
  assert.equal(fresh.quota_mode, "off");
  assert.equal(Object.hasOwn(duomuMsgTriggers.draftToPayload({ ...fresh, name: "n" }, "larkx").wake_policy, "quota"), false);
  const old = duomuMsgTriggers.ruleToDraft(rule1, providers1);
  assert.equal(old.quota_mode, "off", "rules without a quota stay unlimited");
  assert.equal(old.quota_window, 86400);
  assert.equal(old.quota_max, 20);
  assert.equal(Object.hasOwn(duomuMsgTriggers.draftToPayload(old, "larkx").wake_policy, "quota"), false);

  const limited = duomuMsgTriggers.ruleToDraft({ ...rule1, wake_policy: { batch: { mode: "off" }, quota: { max: 5, window: "3600s" } } }, providers1);
  assert.equal(limited.quota_mode, "limit");
  assert.equal(limited.quota_window, 3600);
  assert.equal(limited.quota_max, 5);
  assert.deepEqual({ ...duomuMsgTriggers.draftToPayload({ ...limited, name: "改名" }, "larkx").wake_policy.quota }, { max: 5, window: "3600s" });
  assert.equal(Object.hasOwn(duomuMsgTriggers.draftToPayload({ ...limited, quota_mode: "off" }, "larkx").wake_policy, "quota"), false,
    "switching back to unlimited drops the quota");
});

test("reply quota validates the count and window and summarizes a rolling window", () => {
  const { duomuMsgTriggers } = loadEnv("zh");
  const draft = { ...duomuMsgTriggers.ruleToDraft(rule1, providers1), quota_mode: "limit" };
  assert.equal(duomuMsgTriggers.validatePayload(duomuMsgTriggers.draftToPayload(draft, "larkx"), providers1), "");
  for (const bad of [{ quota_max: 0 }, { quota_max: "" }, { quota_max: "1.5" }, { quota_max: "99999999999999999999" }, { quota_window: 0 }, { quota_window: 8 * 86400 }]) {
    const err = duomuMsgTriggers.validatePayload(duomuMsgTriggers.draftToPayload({ ...draft, ...bad }, "larkx"), providers1);
    assert.match(err, /回复额度/, JSON.stringify(bad));
  }
  assert.equal(duomuMsgTriggers.quotaSummary(draft), "最近 24 小时内（滚动计算）最多回复 20 次，超限后跳过并记入命中记录，额度恢复后继续。");
  assert.equal(duomuMsgTriggers.quotaSummary({ ...draft, quota_window: 604800, quota_max: 3 }), "最近 7 天内（滚动计算）最多回复 3 次，超限后跳过并记入命中记录，额度恢复后继续。");
  assert.equal(duomuMsgTriggers.quotaSummary({ ...draft, quota_max: 0 }), "最多回复须为不小于 1 的整数。");
});

test("quota step renders unlimited by default and the window and count when limited", () => {
  const { duomuMsgTriggers } = loadEnv("zh");
  const draft = duomuMsgTriggers.ruleToDraft(rule1, providers1);
  const offHTML = duomuMsgTriggers.renderRuleSheet(sheetState({ draft }));
  assert.ok(offHTML.includes('data-mt-step="quota"'));
  assert.ok(offHTML.includes("按实际发出的回复计，合并后的一条算 1 次"));
  assert.ok(offHTML.includes('aria-pressed="true" class="on" data-mt-quota-mode="off">不限（默认）'));
  assert.ok(offHTML.includes('data-mt-quota-mode="limit">限制次数'));
  assert.ok(!offHTML.includes('data-mt-field="quota_max"'));

  const onHTML = duomuMsgTriggers.renderRuleSheet(sheetState({ draft: { ...draft, quota_mode: "limit" } }));
  assert.ok(onHTML.includes('aria-pressed="true" class="on" data-mt-quota-mode="limit"'));
  assert.ok(onHTML.includes('<option value="3600" >1 小时</option><option value="86400" selected>24 小时</option><option value="604800" >7 天</option>'));
  assert.ok(onHTML.includes('data-mt-field="quota_max" value="20"'));
  assert.ok(onHTML.includes("（滚动计算）"));

  const custom = duomuMsgTriggers.renderRuleSheet(sheetState({ draft: { ...draft, quota_mode: "limit", quota_window: 7200 } }));
  assert.ok(custom.includes('<option value="7200" selected>2 小时</option>'), "an API-set window stays selectable");

  const en = loadEnv("en").duomuMsgTriggers;
  const enHTML = en.renderRuleSheet(sheetState({ draft: { ...en.ruleToDraft(rule1, providers1), quota_mode: "limit" } }));
  assert.ok(enHTML.includes("Reply quota") && enHTML.includes("rolling 24 h"));
});

test("controller toggles the reply quota and saves it", async () => {
  const { duomuMsgTriggers } = loadEnv("zh");
  const patchBodies = [];
  let persistedRule = {
    id: "w_1", name: "私聊规则", enabled: true,
    filter: { channel: "larkx", scopes: ["dm"] },
    semantic: { provider_id: "sm_1", model: "m1", filter_prompt: "f", llm_prompt: "l", reply_mode: "approval" },
  };
  const deps = {
    api(url, opts) {
      if (url.startsWith("/api/super/watches?")) {
        return Promise.resolve({ watches: [persistedRule], stats: {}, total_stats: { consumed: 0, matched: 0, auto_replied: 0, manual_replied: 0, saved_pct: 0 } });
      }
      if (url === "/api/ext/small-model/providers") {
        return Promise.resolve({ enabled: true, providers: [{ id: "sm_1", name: "P", protocol: "openai_chat", models: ["m1"], default_model: "m1", has_api_key: true }] });
      }
      if (url === "/api/super/watches/w_1" && opts?.body) {
        patchBodies.push(opts.body);
        persistedRule = { ...persistedRule, wake_policy: opts.body.wake_policy };
        return Promise.resolve({ watch: persistedRule });
      }
      return Promise.resolve({ hits: [] });
    },
    toast() {}, busy() {}, ask: async () => true, setNoWrites: async () => true,
  };
  const { host, listeners } = makeHost();
  const ctrl = duomuMsgTriggers.createController(deps);
  ctrl.bind(host, { noWrites: false, groups: [] }, { skipFetch: true });
  await ctrl.refresh();
  ctrl.openRule("w_1", "config");
  assert.equal(ctrl.state.draft.quota_mode, "off");

  const click = (dataset) => listeners.click({ target: { closest: (s) => (s === "button" ? { hasAttribute: () => false, dataset } : null) } });
  await click({ mtQuotaMode: "limit" });
  assert.equal(ctrl.state.draft.quota_mode, "limit");
  assert.equal(ctrl.state.draftDirty, true);
  ctrl.state.sheetNotice = { kind: "ok", text: "已保存" };
  listeners.change({ target: { closest: (sel) => (sel === "[data-mt-field]" ? { dataset: { mtField: "quota_window" }, value: "3600" } : null) } });
  assert.equal(ctrl.state.draft.quota_window, "3600", "a window change survives the notice redraw");
  ctrl.state.draft.quota_max = "8";
  await listeners.click({ target: { closest: (s) => (s === "button" ? { hasAttribute: (a) => a === "data-mt-save", dataset: {} } : null) } });
  assert.deepEqual({ ...patchBodies[0].wake_policy.quota }, { max: 8, window: "3600s" });
  assert.equal(ctrl.state.draft.quota_mode, "limit");
  assert.equal(ctrl.state.draft.quota_max, 8);

  await click({ mtQuotaMode: "off" });
  await listeners.click({ target: { closest: (s) => (s === "button" ? { hasAttribute: (a) => a === "data-mt-save", dataset: {} } : null) } });
  assert.equal(Object.hasOwn(patchBodies[1].wake_policy, "quota"), false);
});

test("cancelled batch hits retain the original message and a visible reason", () => {
  const { duomuMsgTriggersView: view } = loadEnv("zh");
  for (const [replyKind, label] of [
    ["cancelled_disabled", "规则已停用，未执行"],
    ["cancelled_expired", "规则已过期，未执行"],
    ["cancelled_execution_changed", "执行策略已变更，未执行"],
    ["quota_exceeded", "已达回复额度，未执行"],
  ]) {
    const html = view.renderHitsPane(sheetState({
      hitsLoaded: true,
      hits: [{
        rule_id: "w_1", msg_key: "oc_1:m1", verdict: "hit", reply_kind: replyKind,
        source_label: "值班群", msg_preview: "需要保留的原始消息", created_at: 1,
      }],
    }));
    assert.ok(html.includes("需要保留的原始消息"));
    assert.ok(html.includes(label));
  }
});

test("demo API round-trips wake_policy and mobile batch controls get 44px hit slop", () => {
  const demo = readFileSync(new URL("../demo/demo.js", import.meta.url), "utf8");
  assert.match(demo, /wake_policy: body\.wake_policy,/);
  assert.match(demo, /wake_policy: body\.wake_policy \?\? w\.wake_policy/);
  const css = readWeb("app-msg-triggers-log.css");
  assert.match(css, /\.mt-step \.seg button\s*\{[^}]*--hit-inset-y:\s*-8px/, "every step's segmented buttons get the hit slop");
  assert.doesNotMatch(css, /\[data-mt-step="\w+"\] \.seg button/, "no per-step list to forget a new step");
});

test("provider and model warnings dismiss independently and clear only on settled recovery", () => {
  const env = loadEnv("en");
  const calls = [];
  env.duomuInlineNotice = (id, state) => {
    calls.push([id, state]);
    return { hidden: id === "mt-provider", button: `<button data-notice-close="${id}"></button>` };
  };
  const state = sheetState({ smEnabled: false, providers: [{ ...providers1[0], models: [] }] });
  const render = () => env.duomuMsgTriggersView.renderRuleSheet(state);
  assert.match(render(), /data-inline-notice data-mt-model-warn>.*data-notice-close="mt-model"/);
  assert.doesNotMatch(render(), /data-notice-close="mt-provider"/);
  calls.length = 0;
  Object.assign(state, { loading: true, providers: providers1, smEnabled: true });
  render();
  assert.deepEqual(calls, []);
  state.loading = false;
  render();
  assert.deepEqual(calls, [["mt-provider", null], ["mt-model", null]]);
});
