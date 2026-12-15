// Router failure notices persist in chat history after the router recovers.
// Their "换 Agent 重试" hint must be a real button in every surface that
// renders the event, opening the existing router picker (no new entry point),
// while the row's original terminal/history anchor stays on the text.
import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const readWeb = (f) => readFileSync(new URL("../../web/" + f, import.meta.url), "utf8");
const renderSrc = readWeb("app-main-chat-render.js");
const topicsSrc = readWeb("topics.js");
const routerCss = readWeb("app-router.css");

const esc = (s) => String(s).replaceAll("<", "&lt;").replaceAll(">", "&gt;");
const RATE_LIMIT_NOTICE = "Duomu 触发了模型频率限制，自动重试 3 次后仍未恢复；可以稍后再试，或点「换 Agent 重试」。";
const errorEvent = (over = {}) => ({ id: "e1", role: "event", tone: "error", ref: "collie", text: RATE_LIMIT_NOTICE, ...over });

function loadRecovery(DuomuI18n) {
  const ctx = vm.createContext({ window: {}, globalThis: {}, DuomuI18n, console });
  ctx.globalThis = ctx;
  ctx.globalThis.DuomuI18n = DuomuI18n;
  vm.runInContext(readWeb("router-recovery.js"), ctx);
  return ctx.window.duomuRouterRecovery;
}

test("marker detection accepts only error events carrying the switch hint", () => {
  const recovery = loadRecovery(undefined);
  assert.equal(recovery.hasSwitchRetryHint(errorEvent()), true);
  assert.equal(recovery.hasSwitchRetryHint(errorEvent({ tone: "done" })), false);
  assert.equal(recovery.hasSwitchRetryHint(errorEvent({ text: "Duomu 处理消息时遇到 API 错误，30s后自动重试" })), false);
  assert.equal(recovery.hasSwitchRetryHint({ tone: "error" }), false);
  assert.equal(recovery.hasSwitchRetryHint({ tone: "error", text: "" }), false);
});

test("the button reuses the recovery picker with the shared ghost style", () => {
  const recovery = loadRecovery(undefined);
  const html = recovery.switchRetryButton(esc);
  assert.match(html, /data-router-picker="recovery"/);
  assert.match(html, /class="btn small ghost"/);
  assert.match(html, />换 Agent 重试</);
});

test("the button label follows i18n and its text is escaped", () => {
  const en = loadRecovery({ t: (key) => (key === "chat.switchRetry" ? "Try another Agent" : key) });
  assert.match(en.switchRetryButton(esc), />Try another Agent</);
  const hostile = loadRecovery({ t: () => "<img src=x>" });
  const html = hostile.switchRetryButton(esc);
  assert.match(html, /&lt;img src=x&gt;/);
  assert.doesNotMatch(html, /<img/);
});

test("linkEventText keeps the anchor markup and only adds the event-link class", () => {
  const recovery = loadRecovery(undefined);
  const tag = 'a href="#/p/w1%3Ap1"';
  const linked = recovery.linkEventText(tag, "<span>notice</span>");
  assert.match(linked, /^<a href="#\/p\/w1%3Ap1" class="event-link"><span>notice<\/span><\/a>$/);
  assert.equal(recovery.linkEventText("div", "<span>notice</span>"), "<span>notice</span>");
});

test("recoveryEventRow renders the real row structure: div card, anchored text, button outside the link", () => {
  const recovery = loadRecovery(undefined);
  const row = recovery.recoveryEventRow({
    event: errorEvent(),
    tag: 'a href="#/p/w1%3Ap1"',
    contents: '<span class="dot failed"></span><span class="when">20:08</span>',
    anchor: 'data-id="e112"',
    text: `<span>${esc(RATE_LIMIT_NOTICE)}</span>`,
    esc,
  });
  assert.match(row, /^<div class="event error" data-id="e112">/);
  assert.match(row, /<a href="#\/p\/w1%3Ap1" class="event-link">/);
  assert.match(row, /data-router-picker="recovery"/);
  // The button must be a sibling of the anchor, never nested inside it.
  assert.doesNotMatch(row, /<a[\s\S]*data-router-picker[\s\S]*<\/a>/);
  const anchorEnd = row.indexOf("</a>");
  const buttonPos = row.indexOf("data-router-picker");
  assert.ok(anchorEnd > -1 && buttonPos > anchorEnd, "button renders after the anchor closes");
  // Ordinary events opt out of the recovery row entirely.
  assert.equal(recovery.recoveryEventRow({
    event: errorEvent({ tone: "done" }), tag: "div", contents: "", anchor: "", text: "", esc,
  }), "");
});

test("the main chat renderer calls the shared row builder and leaves the default branch otherwise intact", () => {
  assert.match(renderSrc, /globalThis\.duomuRouterRecovery\?\.recoveryEventRow\(/);
  assert.match(renderSrc, /if \(recoveryRow\) \{/);
});

test("the topic reader renders the shared button via a real vm execution", () => {
  const ctx = vm.createContext({ window: {}, console, TextEncoder });
  ctx.globalThis = ctx;
  ctx.globalThis.duomuRouterRecovery = loadRecovery(undefined);
  vm.runInContext(topicsSrc, ctx);
  const hhmm = () => "20:08";
  const plainEsc = (s) => String(s);
  const html = ctx.window.duomuTopics.topicEntriesHTML([errorEvent()], {
    esc: plainEsc, hhmm, quoteLine: () => "", talkHTML: () => "",
  });
  assert.match(html, /<div class="event" data-id="e1">/);
  assert.match(html, /data-router-picker="recovery"/);
  assert.match(html, /class="btn small ghost"/);
  // A plain error without the hint renders no button.
  const quiet = ctx.window.duomuTopics.topicEntriesHTML(
    [errorEvent({ text: "Duomu 处理消息时遇到 API 错误，30s后自动重试" })],
    { esc: plainEsc, hhmm, quoteLine: () => "", talkHTML: () => "" },
  );
  assert.doesNotMatch(quiet, /data-router-picker/);
});

test("the topic reader degrades to a plain row when the shared helper is absent (vm fixtures)", () => {
  const ctx = vm.createContext({ window: {}, console, TextEncoder });
  ctx.globalThis = ctx;
  vm.runInContext(topicsSrc, ctx);
  const html = ctx.window.duomuTopics.topicEntriesHTML([errorEvent()], {
    esc: (s) => String(s), hhmm: () => "20:08", quoteLine: () => "", talkHTML: () => "",
  });
  assert.match(html, /<div class="event" data-id="e1">/);
  assert.doesNotMatch(html, /data-router-picker/);
});

test("recovery action spacing works in both surfaces", () => {
  assert.match(routerCss, /\.event \.router-recovery-actions \{ margin-block-start: 4px; \}/);
});
