import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";
import { readAppSource } from "./app-source.cjs";
import { loadAlerts } from "./resource-alerts-harness.mjs";

const app = readAppSource();
const markdown = readFileSync(new URL("../../web/markdown.js", import.meta.url), "utf8");
const css = readFileSync(new URL("../../web/app-decisions-search.css", import.meta.url), "utf8");
const i18nFiles = ["i18n.js", "i18n-core.js", "i18n-chat.js", "i18n-server.js"];
const win = {};
vm.runInNewContext(markdown, { window: win });
const { esc } = win.duomuMarkdown;

function loadI18n(lang = "zh") {
  const g = { globalThis: null, window: {}, document: {}, localStorage: { getItem: () => lang, setItem: () => {} } };
  g.globalThis = g;
  g.window = g;
  for (const name of i18nFiles) {
    vm.runInNewContext(readFileSync(new URL(`../../web/${name}`, import.meta.url), "utf8"), g);
  }
  g.DuomuI18n.setLang(lang);
  return g.DuomuI18n;
}

function fragment(start, end) {
  const from = app.indexOf(start);
  const to = app.indexOf(end, from + start.length);
  assert.ok(from >= 0 && to >= 0, start);
  return app.slice(from, to);
}

function loadAskRenderers(extra = {}) {
  const ctx = vm.createContext({
    esc,
    readDialog: (q) => ({ q: q || "Choose how you want to use Codex.", blocks: [] }),
    approvalBlocksHTML: () => "",
    approvalContextHTML: () => "",
    approvalBoundaryHTML: () => "",
    approvalPreviewHTML: () => "",
    approvalChoiceHTML: () => "",
    approvalChoicesHTML: (_, choices) => `<div class="choices">${choices.map((c) => c.label).join(",")}</div>`,
    showRaw: false,
    current: "w1:p1",
    title: () => "Duomu",
    hubSuffix: () => "",
    ...extra,
  });
  for (const name of ["authCLILabel", "approvalDialogDisplay", "approvalMarkHTML", "askHTML", "superAskHTML"]) {
    vm.runInContext(fragment(`  function ${name}(`, "\n  }\n") + "\n  }", ctx);
  }
  return ctx;
}

test("router login ask replaces Esc with danger cancel-startup button on both cards", () => {
  const loginAsk = {
    question: "Choose how you want to use Codex.",
    mark: { label: "登录 · 选择认证方式", tone: "attn" },
    choices: [{ label: "Sign in with ChatGPT" }],
    screen: "Choose how you want to use Codex.",
  };
  const ctx = loadAskRenderers({
    sup: { router: { pane_id: "w1:p1" } },
    state: { agents: [{ pane_id: "w1:p1", is_router: true }] },
  });
  for (const [name, arg] of [["superAskHTML", { pane_id: "w1:p1", is_router: true }], ["askHTML", "Duomu"]]) {
    const html = ctx[name](loginAsk, arg, "sig1");
    assert.match(html, /class="pill approval-mark attn">登录 · 选择认证方式</);
    assert.match(html, /<button type="button" class="danger" data-cancel-router-startup>取消启动<\/button>/);
    assert.doesNotMatch(html, /data-k="esc"/);
  }

  // Redacted terminal-only post-choice auth card omits data-raw toggle while keeping cancel-startup.
  const termOnlyRedacted = { ...loginAsk, terminal_only: true, choices: [], screen: "" };
  const agyTerms = {
    question: "Antigravity · Terms of Service & Data Use",
    mark: { label: "条款确认 · 数据使用", tone: "attn" },
    terminal_only: true,
    choices: [],
    screen: "Terms of Service",
  };
  for (const card of [termOnlyRedacted, agyTerms]) {
    for (const [name, arg] of [["superAskHTML", { pane_id: "w1:p1", is_router: true }], ["askHTML", "Duomu"]]) {
      const html = ctx[name](card, arg, "sig1");
      assert.match(html, /data-cancel-router-startup/);
    }
  }
  const redactedPaneHTML = ctx.askHTML(termOnlyRedacted, "Duomu", "sig1");
  assert.doesNotMatch(redactedPaneHTML, /data-raw/);
});

test("non-login router asks and non-router worker login asks keep Esc without cancel-startup", () => {
  const toolAsk = {
    question: "Bash command",
    mark: { label: "执行命令 · 推送远端", tone: "attn" },
    choices: [{ label: "Yes" }],
  };
  const loginAsk = {
    question: "Choose how you want to use Codex.",
    mark: { label: "登录 · 选择认证方式", tone: "attn" },
    choices: [{ label: "Sign in with ChatGPT" }],
  };
  const ctx = loadAskRenderers({
    sup: { router: { pane_id: "w1:p1" } },
    state: { agents: [{ pane_id: "w2:p2", is_router: false }] },
    current: "w2:p2",
  });
  assert.doesNotMatch(ctx.superAskHTML(toolAsk, { pane_id: "w1:p1", is_router: true }, "sig"), /data-cancel-router-startup/);
  assert.match(ctx.superAskHTML(toolAsk, { pane_id: "w1:p1", is_router: true }, "sig"), /data-k="esc"/);
  assert.doesNotMatch(ctx.superAskHTML(loginAsk, { pane_id: "w2:p2", is_router: false }, "sig"), /data-cancel-router-startup/);
  assert.doesNotMatch(ctx.askHTML(loginAsk, "worker-1", "sig"), /data-cancel-router-startup/);
});

test("router login ask and all server error codes localize cleanly in zh and en", () => {
  const i18n = loadI18n("en");
  const ctx = loadAskRenderers({
    DuomuI18n: i18n,
    sup: { router: { pane_id: "w1:p1" } },
    state: { agents: [{ pane_id: "w1:p1", is_router: true }] },
  });
  const loginAsk = {
    question: "Choose how you want to use Codex.",
    mark: { label: "登录 · 选择认证方式", tone: "attn" },
    choices: [{ label: "Sign in with ChatGPT" }],
  };
  const html = ctx.superAskHTML(loginAsk, { pane_id: "w1:p1", is_router: true }, "sig1");
  assert.match(html, /Sign-in · Choose auth method/);
  assert.match(html, />Cancel startup</);
  assert.equal(i18n.localizeEventText("已取消 Codex 启动"), "Cancelled Codex startup");
  assert.equal(i18n.localizeEventText("已取消 Antigravity 启动"), "Cancelled Antigravity startup");
  assert.equal(i18n.localizeServerText("条款确认 · 数据使用"), "Terms · Data use");

  const codes = [
    "invalid_request",
    "missing_pane_id",
    "terminal_unavailable",
    "router_busy",
    "machine_unreachable",
    "session_changed",
    "screen_unreadable",
    "not_login_prompt",
    "close_failed",
    "dialog_submitting",
    "login_choice_submitted",
  ];
  for (const code of codes) {
    i18n.setLang("en");
    const en = i18n.localizeServerError({ code, message: "中文原句" });
    assert.ok(en.length > 0 && !/[\u4e00-\u9fff]/.test(en), `code ${code} leaked Chinese in en: ${en}`);
    i18n.setLang("zh");
    assert.equal(i18n.localizeServerError({ code, message: "服务端精准提示" }), "服务端精准提示");
    const zh = i18n.localizeServerError({ code });
    assert.ok(/[\u4e00-\u9fff]/.test(zh), `code ${code} missing Chinese in zh: ${zh}`);
  }
});

test("pane view language change immediately redraws cached live login card", () => {
  const coreSrc = readFileSync(new URL("../../web/app-core.js", import.meta.url), "utf8");
  const paneSrc = readFileSync(new URL("../../web/app-pane-thread-render.js", import.meta.url), "utf8");
  assert.match(coreSrc, /else if \(shared\.view === "pane"\)[\s\S]{0,160}shared\.redrawLive\?\.\(\)/);
  assert.match(coreSrc, /shared\.renderResourceAlerts\?\.\(\)/);
  assert.match(paneSrc, /get redrawLive\(\) \{ return redrawLive; \}/);
  assert.match(paneSrc, /function redrawLive\(\) \{[\s\S]{0,200}drawLive\(lastLive\)/);
});

test("startup_cancelled top bar uses neutral info styling without warning triangle and calls restart API", async () => {
  const h = loadAlerts({
    alerts: [],
    router: { alive: false, status: "asleep", startup_cancelled: true },
  });
  h.exported.renderResourceAlerts();
  assert.equal(h.bar.hidden, false);
  assert.match(h.bar.innerHTML, /data-sev="info"[^>]*data-alert-id="router:startup_cancelled"/);
  assert.doesNotMatch(h.bar.innerHTML, /data-sev="warn"/);
  assert.doesNotMatch(h.bar.innerHTML, /\bta-ico\b|triangle-alert/);
  assert.match(h.bar.innerHTML, /data-ta-dismiss="router:startup_cancelled"/);
  assert.match(h.bar.innerHTML, /自动拉起已暂停/);
  assert.match(h.bar.innerHTML, /data-router-picker="recovery"/);
  assert.match(h.bar.innerHTML, /data-ta-router-restart/);
  assert.doesNotMatch(h.bar.innerHTML, /data-ta-snooze-open/);
  assert.match(css, /\.ta-row\[data-alert-source="startup_cancelled"\]\s*\{[\s\S]*--ta-bg:\s*var\(--bg-2\)/);
  const infoHoverIdx = css.indexOf('.ta-row[data-sev="info"] .ta-acts .btn.ghost.ta-biz:hover');
  const pausedHoverIdx = css.indexOf('.ta-row[data-alert-source="startup_cancelled"] .ta-acts .btn.ghost.ta-biz:hover');
  assert.ok(infoHoverIdx >= 0 && pausedHoverIdx > infoHoverIdx, "startup_cancelled hover rule must come after generic info hover rule");

  // Simulate clicking Restart on the paused banner.
  const btn = {
    disabled: false,
    attrs: new Map(),
    getAttribute(k) { return this.attrs.get(k) ?? null; },
    setAttribute(k, v) { this.attrs.set(k, String(v)); },
    removeAttribute(k) { this.attrs.delete(k); },
    closest(sel) { return sel === "[data-ta-router-restart]" ? this : null; },
  };
  await h.bar.listeners.click({ target: btn, stopPropagation() {} });
  assert.equal(h.apiCalls.length, 1);
  assert.equal(h.apiCalls[0].url, "/api/super/router/restart");
  assert.equal(h.busyCalls[0].on, true);
  const htmlSets = h.bar.htmlSets;
  h.exported.renderResourceAlerts();
  assert.equal(h.bar.htmlSets, htmlSets, "same paused snapshot keeps the original button");
  assert.equal(btn.getAttribute("aria-busy"), null);
  await h.bar.listeners.click({ target: btn, stopPropagation() {} });
  assert.equal(h.apiCalls.length, 2);
});

test("paused startup hides stale switching banners but preserves the spare action", () => {
  for (const phase of ["switching", "rotating_same_alias", "same_alias_active"]) {
    const h = loadAlerts({ router: {
      alive: false, startup_cancelled: true,
      fallback: { phase, first_spare: { id: "backup", number: 1 } },
    } });
    h.exported.renderResourceAlerts();
    assert.match(h.bar.innerHTML, /data-alert-id="router:startup_cancelled"/);
    assert.equal(h.bar.innerHTML.includes('data-alert-id="router:failover"'), phase === "same_alias_active", phase);
    if (phase === "same_alias_active") assert.match(h.bar.innerHTML, /data-fallback-action="recover"/);
  }
});

test("paused startup restart localizes both English failures and releases busy", async () => {
  for (const [message, code, expected] of [
    ["目标电脑未响应，请检查设备连接", "machine_unreachable", "Could not verify session status on the target computer — check device connection"],
    ["目标电脑未响应，请检查设备连接", undefined, "The target computer did not respond — check its connection"],
    ["Duomu 正在交接或重启，请稍后再试", undefined, "Duomu is handing over or restarting — please try again later"],
  ]) {
    const h = loadAlerts({ lang: "en", realI18n: true, apiError: { message, code },
      router: { alive: false, startup_cancelled: true } });
    const btn = { attrs: new Map(),
      getAttribute(k) { return this.attrs.get(k) ?? null; },
      setAttribute(k, v) { this.attrs.set(k, v); },
      removeAttribute(k) { this.attrs.delete(k); },
      closest(sel) { return sel === "[data-ta-router-restart]" ? this : null; },
    };
    await h.bar.listeners.click({ target: btn, stopPropagation() {} });
    assert.deepEqual(h.toasts, [expected]);
    assert.equal(btn.getAttribute("aria-busy"), null);
  }

});

test("main chat header prioritizes startup_cancelled over frozen failover switching/exhausted status", () => {
  const renderSrc = readFileSync(new URL("../../web/app-main-chat-render.js", import.meta.url), "utf8");
  assert.match(
    renderSrc,
    /const startupPaused = Boolean\(r\.startup_cancelled && !r\.alive\);[\s\S]{0,160}const failoverStatus = startupPaused \? ""/,
  );
});

test("terminal-only login cards localize title and body cleanly in zh and en on both renderers", () => {
  const i18n = loadI18n("zh");
  const ctx = loadAskRenderers({
    DuomuI18n: i18n,
    approvalBlocksHTML: (blocks) => blocks.map((b) => `<p>${esc(b.text)}</p>`).join(""),
    sup: { router: { pane_id: "w1:p1" } },
    state: { agents: [{ pane_id: "w1:p1", is_router: true, kind: "codex" }] },
  });
  const cases = [
    { cli: "Codex", card: { title: "Codex · Sign-in", auth_cli: "codex", terminal_only: true, question: "Codex · Sign-in\n\nComplete login in terminal.", mark: { label: "登录 · 选择认证方式", tone: "attn" }, choices: [], screen: "" }, agent: { pane_id: "w1:p1", is_router: true, kind: "codex" } },
    { cli: "Claude", card: { title: "Claude · Sign-in", auth_cli: "claude", terminal_only: true, question: "Claude · Sign-in\n\nComplete login in terminal.", mark: { label: "登录 · 选择认证方式", tone: "attn" }, choices: [], screen: "" }, agent: { pane_id: "w1:p1", is_router: true, kind: "claude" } },
    { cli: "Antigravity", card: { title: "Antigravity · Sign-in", terminal_only: true, question: "Antigravity · Sign-in\n\nComplete sign-in in the terminal, or cancel startup.", mark: { label: "登录 · 选择认证方式", tone: "attn" }, choices: [], screen: "" }, agent: { pane_id: "w1:p1", is_router: true, kind: "antigravity" } },
  ];

  for (const tc of cases) {
    ctx.state.agents[0].kind = tc.agent.kind;
    i18n.setLang("zh");
    for (const [name, arg] of [["superAskHTML", tc.agent], ["askHTML", "Duomu"]]) {
      const zhHTML = ctx[name](tc.card, arg, "sig1");
      assert.match(zhHTML, new RegExp(`<div class="q">${tc.cli} · 登录</div>`));
      assert.match(zhHTML, /<p>在终端完成登录<\/p>/);
      assert.doesNotMatch(zhHTML, /Complete sign-in|or cancel startup/);
    }
    i18n.setLang("en");
    for (const [name, arg] of [["superAskHTML", tc.agent], ["askHTML", "Duomu"]]) {
      const enHTML = ctx[name](tc.card, arg, "sig1");
      assert.match(enHTML, new RegExp(`<div class="q">${tc.cli} · Sign-in</div>`));
      assert.match(enHTML, /<p>Complete login in terminal<\/p>/);
      assert.doesNotMatch(enHTML, /or cancel startup|在终端完成登录/);
    }
  }

  // Antigravity Terms card must NOT be rewritten into a sign-in card.
  i18n.setLang("zh");
  const terms = {
    title: "Terms of Service & Data Use",
    terminal_only: true,
    question: "Antigravity · Terms of Service & Data Use",
    mark: { label: "条款确认 · 数据使用", tone: "attn" },
    choices: [],
    screen: "Terms of Service",
  };
  const termsHTML = ctx.superAskHTML(terms, { pane_id: "w1:p1", is_router: true, kind: "antigravity" }, "sig1");
  assert.doesNotMatch(termsHTML, /在终端完成登录/);
});
