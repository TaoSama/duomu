import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";
import { readAppSource } from "./app-source.cjs";

const ROOT = new URL("../../", import.meta.url);
const readWeb = (name) => readFileSync(new URL(`web/${name}`, ROOT), "utf8");
const autoPickSrc = readWeb("app-auto-pick.js");

const esc = (s) => String(s).replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));

function createI18n(lang = "zh") {
  const ctx = {
    window: null,
    globalThis: null,
    document: { documentElement: { lang: lang === "en" ? "en" : "zh-CN", dataset: {} }, querySelectorAll: () => [] },
    navigator: { language: lang === "en" ? "en-US" : "zh-CN", languages: [lang === "en" ? "en-US" : "zh-CN"] },
    localStorage: { getItem: () => null, setItem() {}, removeItem() {} },
    Intl: { DateTimeFormat: () => ({ resolvedOptions: () => ({ locale: lang === "en" ? "en-US" : "zh-CN" }) }) },
    console,
  };
  ctx.window = ctx;
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  for (const file of ["i18n.js", "i18n-chat.js", "i18n-automation.js"]) {
    vm.runInContext(readWeb(file), ctx, { filename: file });
  }
  ctx.DuomuI18n.setLang(lang, { persist: false, notify: false });
  return ctx.DuomuI18n;
}

// Loads app-auto-pick.js with a controllable shared stub. The generator is
// resumed so action functions and the interval wiring are fully initialized.
function loadAutoPick({ lang = "zh", api = async () => ({}), toast = () => {}, renderSuper = () => {}, chatEntries = () => [], activePending = () => [] } = {}) {
  const DuomuI18n = createI18n(lang);
  const calls = [];
  const timers = [];
  const shared = {
    esc,
    DuomuI18n,
    api: async (path, opts) => { calls.push({ path, opts }); return api(path, opts); },
    toast,
    renderSuper,
    chatEntries,
    activePending,
    $: () => null,
  };
  let factory;
  const ctx = {
    DuomuI18n,
    console,
    setInterval: (fn, ms) => { timers.push({ fn, ms }); return timers.length; },
    clearInterval: () => {},
    setTimeout: (fn) => { try { fn(); } catch {} return 0; },
    document: { querySelectorAll: () => [] },
    duomuApp: { register: (fn) => { factory = fn; } },
  };
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  vm.runInContext(autoPickSrc, ctx, { filename: "app-auto-pick.js" });
  const gen = factory(shared);
  const bindings = gen.next().value;
  Object.defineProperties(shared, Object.getOwnPropertyDescriptors(bindings));
  gen.next();
  return { shared, calls, timers, DuomuI18n, ctx };
}

test("countdown formatting uses MM:SS below an hour and H:MM:SS after", () => {
  const { shared } = loadAutoPick();
  const f = shared.formatAutoPickRemaining;
  assert.equal(f(0), "00:00");
  assert.equal(f(-5000), "00:00");
  assert.equal(f(29 * 60000 + 42000), "29:42");
  assert.equal(f(59000), "00:59");
  assert.equal(f(60000), "01:00");
  assert.equal(f(3600_000), "1:00:00");
  assert.equal(f(3661_000), "1:01:01");
  // Ceil so a fresh deadline never renders 00:00 one second early.
  assert.equal(f(900), "00:01");
});

test("deadline parsing accepts ISO strings, epoch ms and epoch seconds", () => {
  const { shared } = loadAutoPick();
  const p = shared.parseAutoPickDeadline;
  const iso = "2026-12-11T15:00:00.000Z";
  const ms = Date.parse(iso);
  assert.equal(p(iso), ms);
  assert.equal(p(ms), ms);
  assert.equal(p(Math.floor(ms / 1000)), ms - (ms % 1000));
  assert.equal(p(String(ms)), ms);
  assert.equal(p(null), null);
  assert.equal(p(""), null);
  assert.equal(p("not-a-date"), null);
});

test("model is null without auto_pick and maps scheduled/waiting/fired/cancelled", () => {
  const { shared } = loadAutoPick();
  const now = 1_700_000_000_000;
  assert.equal(shared.autoPickModel({ id: "e1", options: ["a"] }, null, now), null);
  assert.equal(shared.autoPickModel({ id: "e1" }, null, now), null);

  const deadline = now + 300_000;
  const scheduled = shared.autoPickModel(
    { id: "e1", auto_pick: { state: "scheduled", choice: "A" } },
    { id: "e1", auto_pick: { choice: "A", deadline: new Date(deadline).toISOString() } },
    now,
  );
  assert.equal(scheduled.state, "scheduled");
  assert.equal(scheduled.remainingMs, 300_000);
  assert.equal(scheduled.deadline, deadline);

  const waiting = shared.autoPickModel(
    { id: "e2", auto_pick: { state: "scheduled", choice: "A" } },
    { auto_pick: { deadline: now - 1 } },
    now,
  );
  assert.equal(waiting.state, "waiting");
  assert.ok(waiting.remainingMs < 0);

  // Entry-level deadline is a fallback for snapshots that omit pending.auto_pick.
  const fallback = shared.autoPickModel(
    { id: "e3", auto_pick: { state: "scheduled", choice: "A", deadline: deadline } },
    null, now,
  );
  assert.equal(fallback.state, "scheduled");

  const fired = shared.autoPickModel(
    { id: "e4", auto_pick: { state: "fired", choice: "B", settled_at: "2026-12-11T14:50:00Z" } },
    null, now,
  );
  assert.equal(fired.state, "fired");
  assert.equal(fired.choice, "B");
  assert.equal(fired.settledAt, "2026-12-11T14:50:00Z");

  const corrected = shared.autoPickModel(
    { id: "e5", auto_pick: { state: "fired", choice: "B", settled_at: "t", correction: { choice: "C", at: "t2" } } },
    null, now,
  );
  assert.equal(corrected.correction.choice, "C");

  assert.equal(shared.autoPickModel({ id: "e6", auto_pick: { state: "cancelled" } }, null, now).state, "cancelled");
  assert.equal(shared.autoPickModel({ id: "e7", auto_pick: { state: "unknown" } }, null, now), null);
});

test("settings options list all twelve tiers with 900 default and preserve unknown values", () => {
  const { shared } = loadAutoPick();
  const html = shared.autoPickSettingsOptions(undefined);
  for (const v of [0, 180, 300, 600, 900, 1800, 3600, 7200, 10800, 18000, 43200, 86400]) {
    assert.match(html, new RegExp(`<option value="${v}"`));
  }
  assert.match(html, /<option value="900" selected>/);
  assert.equal((html.match(/<option/g) || []).length, 12);
  assert.match(shared.autoPickSettingsOptions(0), /<option value="0" selected>/);
  assert.match(shared.autoPickSettingsOptions(300), /<option value="300" selected>/);
  // A value the backend added later is rendered selected rather than reset.
  const unknown = shared.autoPickSettingsOptions(12345);
  assert.match(unknown, /<option value="12345" selected>/);
  assert.match(unknown, /<option value="900">/);
});

test("preset labels localize to Chinese and English", () => {
  const zh = loadAutoPick({ lang: "zh" }).shared;
  assert.equal(zh.autoPickPresetLabel(0), "关闭");
  assert.equal(zh.autoPickPresetLabel(180), "3 分钟");
  assert.equal(zh.autoPickPresetLabel(1800), "30 分钟");
  assert.equal(zh.autoPickPresetLabel(3600), "1 小时");
  assert.equal(zh.autoPickPresetLabel(18000), "5 小时");
  assert.equal(zh.autoPickPresetLabel(86400), "24 小时");

  const en = loadAutoPick({ lang: "en" }).shared;
  assert.equal(en.autoPickPresetLabel(0), "Off");
  assert.equal(en.autoPickPresetLabel(300), "5 min");
  assert.equal(en.autoPickPresetLabel(7200), "2 h");
});

test("scheduled countdown markup carries deadline, time and cancel action", () => {
  const { shared } = loadAutoPick();
  const model = shared.autoPickModel(
    { id: "e1", auto_pick: { state: "scheduled", choice: "A" } },
    { auto_pick: { deadline: 1_700_000_000_000 + 1782_000 } },
    1_700_000_000_000,
  );
  const html = shared.autoPickCountdownHTML(model);
  assert.match(html, /class="auto-line" data-auto-entry="e1" data-auto-deadline="1700001782000"/);
  assert.match(html, /<span class="countdown" data-auto-countdown>29:42<\/span>/);
  assert.match(html, /后按推荐执行/);
  assert.match(html, /data-auto-pick-cancel="e1"/);
  assert.match(html, /auto-clock-ico/);
});

test("waiting markup shows 00:00 and the Hub caveat without a cancel button", () => {
  const { shared } = loadAutoPick();
  const html = shared.autoPickCountdownHTML({ state: "waiting", id: "e2", deadline: 1, remainingMs: -1 });
  assert.match(html, /class="auto-line is-waiting" role="status"/);
  assert.match(html, /data-auto-countdown>00:00<\/span>/);
  assert.match(html, /等待 Hub 结算/);
  assert.match(html, /倒计时已到/);
  assert.doesNotMatch(html, /data-auto-pick-cancel/);
});

test("fired settled block is black-pill style with Duomu attribution, correct action and tray", () => {
  const { shared } = loadAutoPick();
  const html = shared.renderAutoPickSettled({
    e: { id: "e9" },
    model: { state: "fired", id: "e9", choice: "补一轮修清再合（推荐）", settledAt: "2026-12-11T14:50:00+08:00" },
    opts: ["补一轮修清再合（推荐）", "先合入，边角另开", "这次不合"],
    scope: "main",
    trayOpen: new Set(),
    fmtTime: (iso) => String(iso).match(/T(\d{2}:\d{2})/)?.[1] || "",
  });
  assert.match(html, /data-settled-record="e9" data-settled-kind="auto"/);
  assert.match(html, /settled-pill is-opt is-auto/);
  assert.match(html, /已按推荐自动选择：补一轮修清再合（推荐）/);
  assert.match(html, /14:50/);
  assert.match(html, /<span class="auto-by">Duomu<\/span>/);
  assert.match(html, /data-settled-toggle="e9"/);
  assert.match(html, /data-auto-correct-toggle="e9"/);
  assert.match(html, /data-auto-correct-id="e9"/);
  assert.match(html, /data-auto-correct-choice="先合入，边角另开"/);
  assert.match(html, /ro-opt is-picked[^>]*>[\s\S]*?补一轮修清再合（推荐）/);
  // The correction chooser lists every original option.
  assert.equal((html.match(/data-auto-correct-opt/g) || []).length, 3);
});

test("correction keeps the auto pill and adds the human choice as a second pill", () => {
  const { shared } = loadAutoPick();
  const html = shared.renderAutoPickSettled({
    e: { id: "e10" },
    model: {
      state: "fired", id: "e10", choice: "A", settledAt: "2026-12-11T14:50:00Z",
      correction: { choice: "B", at: "2026-12-11T14:55:00Z" },
    },
    opts: ["A", "B"],
    trayOpen: new Set(),
    fmtTime: (iso) => String(iso).match(/T(\d{2}:\d{2})/)?.[1] || "",
  });
  assert.match(html, /已按推荐自动选择：A/);
  assert.match(html, /class="settled-pill is-custom is-correction"[^>]*>[\s\S]*?已改选为：B/);
  assert.match(html, /<span class="auto-by">你<\/span>/);
  assert.match(html, /14:55/);
});

test("invalidated fired card keeps its outcome but hides correction controls", () => {
  const { shared } = loadAutoPick();
  const model = shared.autoPickModel({ id: "e10-invalidated", auto_pick: { state: "fired", choice: "A", invalidated_at: "2026-12-11T14:55:00Z" } }, null);
  const html = shared.renderAutoPickSettled({ e: { id: model.id }, model, opts: ["A", "B"], trayOpen: new Set() });
  assert.match(html, /已按推荐自动选择：A/);
  assert.doesNotMatch(html, /data-auto-correct-toggle|data-auto-correct-opt|auto-correct-wrap/);
});

test("option text is escaped in attributes and markup", () => {
  const { shared } = loadAutoPick();
  const html = shared.renderAutoPickSettled({
    e: { id: "e11" },
    model: { state: "fired", id: "e11", choice: '<img src=x onerror=alert(1)>', settledAt: "" },
    opts: ['<b>x</b>', "safe"],
    trayOpen: new Set(),
  });
  assert.doesNotMatch(html, /<img src=x/);
  assert.match(html, /&lt;img src=x onerror=alert\(1\)&gt;/);
  assert.match(html, /data-auto-correct-choice="&lt;b&gt;x&lt;\/b&gt;"/);
});

test("cancel posts to the contract endpoint and the local model flips to cancelled", async () => {
  let posted;
  const env = loadAutoPick({
    api: async (path, opts) => { posted = { path, opts }; return { ok: true }; },
  });
  const ok = await env.shared.cancelAutoPick("e20", null);
  assert.equal(ok, true);
  assert.equal(posted.path, "/api/super/auto-pick/cancel");
  assert.equal(posted.opts.body.id, "e20");
  const model = env.shared.autoPickModel({ id: "e20", auto_pick: { state: "scheduled", choice: "A" } }, null, 1);
  assert.equal(model.state, "cancelled");
});

test("cancel 409 toasts and re-renders without flipping the local state", async () => {
  const toasts = [];
  let rendered = 0;
  const env = loadAutoPick({
    api: async () => { throw Object.assign(new Error("already settled"), { status: 409 }); },
    toast: (m, kind) => toasts.push({ m, kind }),
    renderSuper: () => { rendered++; },
  });
  const ok = await env.shared.cancelAutoPick("e21", null);
  assert.equal(ok, false);
  assert.equal(toasts[0].kind, "attn");
  assert.match(toasts[0].m, /already settled/);
  assert.ok(rendered >= 1);
  // 409 must not install the cancelled override.
  const model = env.shared.autoPickModel({ id: "e21", auto_pick: { state: "scheduled", choice: "A" } }, { auto_pick: { deadline: Date.now() + 60000 } });
  assert.equal(model.state, "scheduled");
});

test("cancel network failure toasts and preserves the countdown", async () => {
  const toasts = [];
  const env = loadAutoPick({ api: async () => { throw new TypeError("offline"); }, toast: (m) => toasts.push(m) });
  const ok = await env.shared.requestAutoPickCancel("e22");
  assert.equal(ok, false);
  assert.match(toasts[0], /offline|取消代选失败/);
  const model = env.shared.autoPickModel({ id: "e22", auto_pick: { state: "scheduled" } }, { auto_pick: { deadline: Date.now() + 60000 } });
  assert.equal(model.state, "scheduled");
});

test("correct posts id+choice and the correction shows locally immediately", async () => {
  let posted;
  const env = loadAutoPick({ api: async (path, opts) => { posted = { path, opts }; return { ok: true }; } });
  const btn = { closest: () => null, dataset: {} };
  const ok = await env.shared.correctAutoPick("e30", "B", btn, "main");
  assert.equal(ok, true);
  assert.equal(posted.path, "/api/super/auto-pick/correct");
  assert.equal(posted.opts.body.id, "e30");
  assert.equal(posted.opts.body.choice, "B");
  const model = env.shared.autoPickModel({ id: "e30", auto_pick: { state: "fired", choice: "A", settled_at: "t" } }, null);
  assert.equal(model.correction.choice, "B");
});

test("draft-open cancel only fires for a live scheduled card", async () => {
  const calls = [];
  const env = loadAutoPick({
    api: async (path) => { calls.push(path); return { ok: true }; },
    chatEntries: () => [{ id: "e40", auto_pick: { state: "scheduled", choice: "A" } }],
    activePending: () => [{ id: "e40", auto_pick: { deadline: Date.now() + 1000 } }],
  });
  await env.shared.cancelAutoPickOnDraft("e40");
  assert.deepEqual(calls, ["/api/super/auto-pick/cancel"]);

  const plain = loadAutoPick({
    api: async () => { throw new Error("should not be called"); },
    chatEntries: () => [{ id: "e41", options: ["A"] }],
  });
  assert.equal(await plain.shared.cancelAutoPickOnDraft("e41"), true, "a card without a countdown opens the box");
});

test("a parked or restored card never displays the cached countdown or cancels again", async () => {
  const card = { id: "e40", auto_pick: { state: "scheduled", choice: "A" } };
  let pending = [];
  const { shared } = loadAutoPick({
    chatEntries: () => [card],
    activePending: () => pending,
    api: async () => { throw new Error("the transfer already cancelled this countdown"); },
  });
  shared.sup = { livePending: true, pinned: [{ id: card.id, deferred: true }] };
  assert.equal(shared.autoPickModel(card, null).state, "cancelled");
  assert.equal(await shared.cancelAutoPickOnDraft(card.id), true);
  shared.sup.pinned = [];
  pending = [{ id: card.id }];
  assert.equal(shared.autoPickModel(card, pending[0]).state, "cancelled");
  assert.equal(await shared.cancelAutoPickOnDraft(card.id), true);
  shared.sup.livePending = false;
  assert.equal(shared.autoPickModel(card, null).state, "scheduled");
});

test("draft-open cancel keeps the box shut when the cancel fails or the Hub already picked", async () => {
  for (const status of [409, 500]) {
    const env = loadAutoPick({
      api: async () => { throw Object.assign(new Error("nope"), { status }); },
      chatEntries: () => [{ id: "e44", auto_pick: { state: "scheduled", choice: "A" } }],
      activePending: () => [{ id: "e44", auto_pick: { deadline: Date.now() + 60000 } }],
    });
    assert.equal(await env.shared.cancelAutoPickOnDraft("e44"), false, `status ${status}`);
  }
});

test("draft-open cancel finds a topic-reader card missing from the main chat", async () => {
  const calls = [];
  const env = loadAutoPick({
    api: async (path) => { calls.push(path); return { ok: true }; },
    chatEntries: () => [],
    activePending: () => [{ id: "e42", auto_pick: { deadline: Date.now() + 60000 } }],
  });
  env.shared.topicReaderEntries = [{ id: "e42", auto_pick: { state: "scheduled", choice: "A" } }];
  assert.equal(await env.shared.cancelAutoPickOnDraft("e42"), true);
  assert.deepEqual(calls, ["/api/super/auto-pick/cancel"]);
});

test("draft-open cancel waits for a cancel already in flight", async () => {
  let release;
  const calls = [];
  const env = loadAutoPick({
    api: (path) => { calls.push(path); return new Promise((resolve) => { release = () => resolve({ ok: true }); }); },
    activePending: () => [{ id: "e43", auto_pick: { deadline: Date.now() + 60000 } }],
    chatEntries: () => [{ id: "e43", auto_pick: { state: "scheduled", choice: "A" } }],
  });
  const button = env.shared.cancelAutoPick("e43", null);
  let draftSettled = false;
  const draft = env.shared.cancelAutoPickOnDraft("e43").then((ok) => { draftSettled = true; return ok; });
  await new Promise((resolve) => setTimeout(resolve, 0));
  assert.equal(draftSettled, false, "the draft must not open before the cancel returns");
  release();
  assert.equal(await draft, true);
  assert.equal(await button, true);
  assert.deepEqual(calls, ["/api/super/auto-pick/cancel"]);
});

// ── Integration with the real replyOptsIn renderer slice ─────────────────────

const app = readAppSource();
const historySlice = app.slice(app.indexOf("  function answersPending("), app.indexOf("  function clientPinSummary("));
const renderSlice = app.slice(app.indexOf("  function replyOptsIn("), app.indexOf("  function renderSuper(opts)"));

function renderHarness({ sup = { hasPending: true, pending: [] }, lang = "zh", autoPick } = {}) {
  const DuomuI18n = createI18n(lang);
  const ap = autoPick || loadAutoPick({ lang, DuomuI18n }).shared;
  const ctx = {
    sup,
    pendingSays: [],
    dismissedLocal: new Set(),
    DuomuI18n,
    esc,
    hhmm: (iso) => String(iso || "").match(/T(\d{2}:\d{2})/)?.[1] || "",
    autoPickModel: ap.autoPickModel,
    autoPickCountdownHTML: ap.autoPickCountdownHTML,
    renderAutoPickSettled: ap.renderAutoPickSettled,
  };
  ctx.globalThis = ctx;
  const helpers = vm.runInNewContext(
    historySlice + renderSlice + "({ answersPending, activePending, replyOptsIn })",
    ctx,
  );
  return { ...helpers, DuomuI18n, ap };
}

test("replyOpts renders the countdown line for a scheduled auto-pick card", () => {
  const deadline = Date.now() + 12 * 60000 + 30000;
  const card = { id: "e50", role: "collie", options: ["推荐项", "其他项"], auto_pick: { state: "scheduled", choice: "推荐项" } };
  const h = renderHarness({ sup: { hasPending: true, pending: [{ id: "e50", auto_pick: { choice: "推荐项", deadline: new Date(deadline).toISOString() } }] } });
  const html = h.replyOptsIn([card], null, null, {}) (card, 0, "main");
  assert.match(html, /class="reply-opts" data-entry="e50"/);
  assert.match(html, /data-auto-pick-cancel="e50"/);
  assert.match(html, /data-auto-deadline="/);
  assert.match(html, /后按推荐执行/);
});

test("replyOpts renders the fired auto block even with no human reply entry", () => {
  const card = {
    id: "e51", role: "collie", options: ["A", "B"],
    auto_pick: { state: "fired", choice: "A", settled_at: "2026-12-11T14:50:00+08:00" },
  };
  const h = renderHarness({ sup: { hasPending: true, pending: [] } });
  const html = h.replyOptsIn([card], null, null, {}) (card, 0, "main");
  assert.match(html, /data-settled-kind="auto"/);
  assert.match(html, /已按推荐自动选择：A/);
  assert.doesNotMatch(html, /class="reply-opts"/);
});

test("replyOpts keeps ordinary cards unchanged when auto-pick helpers are absent", () => {
  // Mirrors the older harness: no autoPick* globals in the vm context.
  const DuomuI18n = createI18n("zh");
  const ctx = {
    sup: { hasPending: true, pending: [{ id: "e52" }] }, pendingSays: [], dismissedLocal: new Set(),
    DuomuI18n, esc, hhmm: () => "",
  };
  const helpers = vm.runInNewContext(
    historySlice + renderSlice + "({ answersPending, activePending, replyOptsIn })", ctx,
  );
  const card = { id: "e52", role: "collie", options: ["A", "B"] };
  const html = helpers.replyOptsIn([card], null, null, {})(card, 0, "main");
  assert.match(html, /class="reply-opts" data-entry="e52"/);
  assert.doesNotMatch(html, /auto-line|auto-pick/);
});

// ── Settings form wiring ─────────────────────────────────────────────────────

test("settingsHTML places auto-pick after auto-archive and before bypass with all tiers", () => {
  const DuomuI18n = createI18n("zh");
  const ap = loadAutoPick({ DuomuI18n }).shared;
  let module;
  const ctx = {
    DuomuI18n,
    console,
    document: { addEventListener() {} },
    duomuApp: { register: (fn) => { module = fn; } },
  };
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  vm.runInContext(readWeb("app-automation-settings.js"), ctx);
  const shared = {
    esc, ico: () => "", tilde: String, machineChoices: () => [],
    $: () => ({ addEventListener() {} }), EFFORT_LABEL: {}, leaderSettingsHTML: () => "",
    autoPickSettingsOptions: ap.autoPickSettingsOptions,
  };
  const gen = module(shared);
  const { settingsHTML } = gen.next().value;
  gen.next();
  const html = settingsHTML({ settings: { auto_pick_seconds: 900 }, router_dir: "~/.collie/router" });
  const otherIdx = html.indexOf("其他</h4>");
  const card = html.slice(otherIdx, html.indexOf("</section>", otherIdx));
  const archiveIdx = card.indexOf('name="auto_archive"');
  const autoIdx = card.indexOf('name="auto_pick_seconds"');
  const bypassIdx = card.indexOf('name="bypass"');
  assert.ok(archiveIdx > 0 && autoIdx > archiveIdx && bypassIdx > autoIdx, "order: archive, auto-pick, bypass");
  assert.match(card, /<select name="auto_pick_seconds"[^>]*>/);
  assert.match(card, /<option value="900" selected>/);
  assert.match(card, /推荐项倒计时代选/);
  assert.equal((card.match(/<option value="/g) || []).length >= 12, true);
});

test("settings values include auto_pick_seconds from the form", () => {
  // Exercise settingsValues through the bindSettings slice with a minimal form.
  const source = readAppSource();
  const valuesAt = source.indexOf("  function workerAgentValues(");
  const routerField = source.indexOf("  const routerMachineField", valuesAt);
  const start = source.indexOf("  const showRouterArgs =");
  const end = source.indexOf("  function bindAgentSettings(", start);
  const slice = source.slice(valuesAt, routerField) + source.slice(start, end);
  const val = (value) => ({ value: String(value) });
  const form = {
    router_kind: val("claude"), router_args: val(""), router_machine: val(""),
    router_model: val(""), router_effort: val(""), router_alias: val(""),
    reply_chars: val(200), quiet_chat: { checked: false }, notify_stash: { checked: false }, mobile_quickview: { checked: false },
    stall_minutes: val(20), rotate_pct: val(60), dream_at: val("04:00"),
    notify_webhook: val(""), notify_lark: { checked: false }, notify_level: val("quiet"),
    paused: { checked: false }, bypass: { checked: true }, auto_approve_command: { checked: true },
    worker_title: val("topic"), auto_archive: { checked: true }, auto_archive_hours: val(24),
    worker_kind: val("claude"), worker_alias: val(""), worker_model: val(""),
    worker_effort: val(""), worker_cwd: val("~"), worker_machine: undefined,
    auto_pick_seconds: val(0),
  };
  const out = vm.runInNewContext(slice + "\nsettingsValues(form, {});", { form });
  assert.equal(out.auto_pick_seconds, 0);
});

// ── Static wiring: CSS, index.html, demo data ────────────────────────────────

test("index.html loads the auto-pick module and stylesheet", () => {
  const index = readWeb("index.html");
  assert.match(index, /<link rel="stylesheet" href="\/app-auto-pick\.css">/);
  assert.match(index, /<script src="\/app-auto-pick\.js"><\/script>/);
  // Module must load before the app boots and after the render/composer modules.
  assert.ok(index.indexOf("app-main-chat-composer.js") < index.indexOf("app-auto-pick.js"));
  assert.ok(index.indexOf("app-auto-pick.js") < index.indexOf("app.js"));
});

test("CSS uses tokens, a transparent mobile pseudo hit area and no desktop 44px rule", () => {
  const raw = readWeb("app-auto-pick.css");
  const css = raw.replace(/\/\*[\s\S]*?\*\//g, "");
  assert.match(css, /color:\s*var\(--attn\)/);
  assert.match(css, /\.auto-link-btn::before\s*\{[^}]*content:\s*"";[^}]*position:\s*absolute;/);
  // Touch hit targets use transparent ::before/::after expansion; no desktop 44px visible box.
  const mediaBlocks = [...css.matchAll(/@media[^{]+\{([\s\S]*?)\n\}/g)];
  const outside = css.replace(/@media[^{]+\{[\s\S]*?\n\}/g, "");
  assert.doesNotMatch(outside, /44px/);
  assert.ok(mediaBlocks.some((m) => /::(?:before|after)/.test(m[1]) && /--hit-min|-6px/.test(m[1])));
});

test("demo.js contains stable scheduled, waiting and fired auto-pick examples plus endpoints", () => {
  const demo = readFileSync(new URL("../../scripts/demo/demo.js", import.meta.url), "utf8");
  assert.match(demo, /autoPickQuery\.has\("auto-pick"\)/);
  assert.match(demo, /autoPickQuery\.has\("auto-pick-waiting"\)/);
  assert.match(demo, /state: "scheduled"/);
  assert.match(demo, /state: "fired"/);
  assert.match(demo, /autoPickWaiting \? -1000 : 29 \* 60000 \+ 42000/);
  assert.doesNotMatch(demo, /补全迁移步骤后发布/);
  assert.match(demo, /\/api\/super\/auto-pick\/cancel/);
  assert.match(demo, /\/api\/super\/auto-pick\/correct/);
  // Fired examples must leave computePending; scheduled ones expose the deadline.
  assert.match(demo, /e\.auto_pick\?\.state === "fired"\) continue/);
  assert.match(demo, /auto_pick: \{ choice: e\.auto_pick\.choice, deadline:/);
});
