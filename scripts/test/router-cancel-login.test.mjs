import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";
import { readAppSource } from "./app-source.cjs";
import { loadAlerts } from "./resource-alerts-harness.mjs";

const app = readAppSource();
const markdown = readFileSync(new URL("../../web/markdown.js", import.meta.url), "utf8");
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
  for (const name of ["approvalMarkHTML", "askHTML", "superAskHTML"]) {
    vm.runInContext(fragment(`  function ${name}(`, "\n  }\n") + "\n  }", ctx);
  }
  return ctx;
}

test("router login ask replaces Esc with danger cancel-startup button on both cards", () => {
  const loginAsk = {
    question: "Choose how you want to use Codex.",
    mark: { label: "登录 · 选择认证方式", tone: "attn" },
    choices: [{ label: "Sign in with ChatGPT" }],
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

  // Terminal-only login & Antigravity terms fallback still expose cancel-startup for Router.
  const termOnly = { ...loginAsk, terminal_only: true, choices: [] };
  const agyTerms = {
    question: "Antigravity · Terms of Service & Data Use",
    mark: { label: "条款确认 · 数据使用", tone: "attn" },
    terminal_only: true,
    choices: [],
  };
  for (const card of [termOnly, agyTerms]) {
    for (const [name, arg] of [["superAskHTML", { pane_id: "w1:p1", is_router: true }], ["askHTML", "Duomu"]]) {
      const html = ctx[name](card, arg, "sig1");
      assert.match(html, /data-cancel-router-startup/);
    }
  }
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

test("router login ask and server messages localize cleanly in English", () => {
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
  assert.equal(i18n.localizeServerText("Duomu 当前不在登录认证页，请使用重启或切换 Agent"),
    "Duomu is not on a sign-in prompt — use Restart or Switch Agent");
});

test("startup_cancelled top alert bar renders Switch Agent and Restart without snooze and calls restart API", async () => {
  const h = loadAlerts({
    alerts: [],
    router: { alive: false, status: "asleep", startup_cancelled: true },
  });
  h.exported.renderResourceAlerts();
  assert.equal(h.bar.hidden, false);
  assert.match(h.bar.innerHTML, /data-sev="warn"[^>]*data-alert-id="router:startup_cancelled"/);
  assert.match(h.bar.innerHTML, /自动拉起已暂停/);
  assert.match(h.bar.innerHTML, /data-router-picker="recovery"/);
  assert.match(h.bar.innerHTML, /data-ta-router-restart/);
  assert.doesNotMatch(h.bar.innerHTML, /data-ta-snooze-open/);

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
});
