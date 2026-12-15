import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const context = vm.createContext({
  window: {
    duomuMarkdown: { esc: (value) => String(value).replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;") },
    duomuIcons: { svg: (name) => `<svg data-icon="${name}"></svg>` },
  },
});
vm.runInContext(readFileSync(new URL("../../web/worker-instructions.js", import.meta.url), "utf8"), context);
const { parse, html } = context.window.duomuWorkerInstructions;

const initial = `[collie] 1 new event

#t36430 · chat:main · system · from collie · 05:12
  You are worker "demo", managed by Duomu (thread chat:main). Your task:

  修复启动等待提示
  保留现有发送逻辑

  How this works:
  Report to Duomu on stdin.
`;

test("initial task envelope keeps only the task body", () => {
  const got = parse(initial);
  assert.equal(got.initial, true);
  assert.equal(got.body, "修复启动等待提示\n保留现有发送逻辑");
  assert.equal(got.preview, "修复启动等待提示");
  assert.doesNotMatch(got.body, /Duomu|How this works|#t36430/);
});

test("legacy Collie initial task envelope keeps only the task body", () => {
  const legacy = initial.replace("managed by Duomu", "managed by Collie").replace("Report to Duomu", "Report to Collie");
  const got = parse(legacy);
  assert.equal(got.initial, true);
  assert.equal(got.body, "修复启动等待提示\n保留现有发送逻辑");
  assert.equal(got.preview, "修复启动等待提示");
  assert.doesNotMatch(got.body, /Collie|How this works|#t36430/);
});

test("only the final reporting footer is removed from an initial task", () => {
  const withLiteralMarker = initial.replace("  修复启动等待提示", "  先解释以下标题：\n\n  How this works:\n  这是任务正文\n\n  修复启动等待提示");
  const got = parse(withLiteralMarker);
  assert.match(got.body, /How this works:\n这是任务正文/);
  assert.doesNotMatch(got.body, /Report to Duomu/);
});

test("follow-up and batched envelopes lose transport headers", () => {
  const followup = parse("[collie] 1 new event\n\n#t42 · chat:main · chat · 05:20\n  再补一个测试\n");
  assert.equal(followup.initial, false);
  assert.equal(followup.body, "再补一个测试");
  const batch = parse("[collie] 2 new events (batched)\n\n#t42 · chat:main · 05:20\n  第一条\n\n#t43 · chat:main · 05:21\n  第二条\n");
  assert.equal(batch.body, "第一条\n\n第二条");
});

test("hand-written quotes and lookalike prose never fold", () => {
  const quote = "[引用 1] 聊天消息 e42 · 你 · 05:20\n> [collie] 1 new event\n> #t42 · chat:main\n\n请解释这条指令";
  assert.equal(parse(quote), null);
  assert.equal(parse("请先看看：\n" + initial), null);
  assert.equal(parse("[collie] 1 new event\n这不是事件头"), null);
  assert.equal(parse("[collie] 2 new events (batched)\n\n#t42 · chat:main\n  只有一条"), null);
});

test("instruction rows render closed or open and escape their content", () => {
  const instruction = parse("[collie] 1 new event\n\n#t42 · chat:main\n  <unsafe> & details\n");
  const closed = html(instruction, "instruction0", false);
  assert.match(closed, /^<details class="turn machine-instruction" data-i="instruction0" >/);
  assert.match(closed, /追发指令/);
  assert.match(closed, /&lt;unsafe&gt; &amp; details/);
  assert.doesNotMatch(closed, /<unsafe>/);
  assert.match(html(instruction, "instruction0", true), / data-i="instruction0" open>/);
});
