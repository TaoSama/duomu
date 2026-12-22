import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { runInNewContext } from "node:vm";
import { test } from "node:test";

const root = new URL("../../", import.meta.url);
const read = (file) => readFileSync(new URL(file, root), "utf8");
function model() {
  const window = {};
  runInNewContext(read("web/prompt-buttons.js"), { window });
  return window.duomuPromptButtons;
}

test("shortcut extension defaults on and defines sixteen presets with fifteen distinct icons", () => {
  assert.equal(JSON.parse(read("extensions/prompt-buttons/duomu-extension.json")).defaults.enabled, true);
  const icons = Object.values(model().presets).map(({ icon }) => icon);
  assert.equal(icons.length, 16);
  assert.equal(new Set(icons).size, 15);
  assert.equal(model().presets.continue.icon, "play");
  assert.equal(model().instruction("continue", "super"), "是的，继续");
});

test("error state is structured, scoped, and cleared by activity", () => {
  const { failed, externalError } = model();
  const error = { role: "event", tone: "error" };
  const recent = [{ role: "user", receipt: { state: "failed" } }];
  assert.equal(failed("super", { entries: recent }), true);
  assert.equal(failed("topic", { entries: [error] }), true);
  assert.equal(failed("topic", { router: { problem: "unreachable" }, entries: [] }), false);
  assert.equal(failed("super", { router: { problem: "unreachable", status: "working" }, entries: [error] }), false);
  assert.equal(failed("super", { entries: [error, { role: "collie", text: "讨论 error failed" }] }), false);
  assert.equal(failed("topic", { entries: [...recent, { role: "user", receipt: { state: "sending" } }] }), false);
  assert.equal(failed("pane", { status: "blocked" }), false);
  assert.equal(failed("pane", { status: "failed" }), true);
  assert.equal(externalError(false, "load-error", { retrying: true }), false);
  assert.equal(externalError(true, "load-error", { retrying: true }), true);
  assert.equal(externalError(false, "run-error"), true);
  assert.equal(externalError(true, "messages"), false);
  assert.equal(externalError(true, "send"), false);
});

test("comparison is available on messages and selection, never the composer", () => {
  const { composerActions, messageActions, selectionActions, instruction } = model();
  assert.equal(composerActions("super", true).includes("compare"), false);
  assert.equal(messageActions("Ordinary message").includes("start"), false);
  assert.equal(messageActions("Plan\n<!-- duomu:plan.ready -->").includes("start"), true);
  assert.equal(messageActions("Plan\n```text\n<!-- duomu:plan.ready -->\n```").includes("start"), false);
  assert.equal(messageActions("Plan").includes("compare"), true);
  assert.equal(selectionActions("file").includes("compare"), true);
  assert.match(instruction("summary", "super"), /多件事并行/);
  assert.match(instruction("summary", "topic"), /timeline/);
  assert.match(instruction("compare"), /<details>/);
});

test("idle composers keep their default shortcut order", () => {
  const { composerActions } = model();
  assert.deepEqual(Array.from(composerActions("super", false)), ["continue", "plan", "summary"]);
  assert.deepEqual(Array.from(composerActions("topic", false)), ["continue", "summary"]);
  assert.deepEqual(Array.from(composerActions("pane", false)), ["continue", "summary", "diff"]);
  assert.deepEqual(Array.from(composerActions("ext", false)), ["continue", "summary"]);
});

test("restored v2 prompts, structured fields, outcome/aside errors, and dynamic config", () => {
  const m = model();
  assert.match(m.instruction("plain"), /保留并复用产品功能名/);
  assert.match(m.instruction("translate"), /保留原文/);
  assert.match(m.instruction("explain"), /保留并复用准确的产品功能名/);
  assert.match(m.instruction("code"), /Shell \/ Git \/ SQL/);
  assert.match(m.instruction("reply"), /\{\{\?语气\}\}/);
  const replyFields = m.fieldsOf("reply");
  assert.equal(replyFields[0].type, "select");
  assert.deepEqual(Array.from(replyFields[0].options), ["自然简洁", "正式礼貌", "友好委婉", "坚定拒绝"]);
  assert.equal(replyFields[1].optional, true);

  assert.equal(m.failed("pane", { status: "idle", outcome: "error" }), true);
  assert.equal(m.failed("pane", { status: "blocked", outcome: "error" }), false);
  assert.equal(m.failed("aside", { error: true }), true);
  assert.equal(m.failed("aside", { error: false }), false);
  assert.deepEqual(Array.from(m.composerActions("aside", true)), ["debug"]);
  assert.deepEqual(Array.from(m.composerActions("aside", false)), []);

  const items = m.DEFAULT_PRESETS.map((p) => (p.id === "plan" ? { ...p, enabled: false } : p));
  items.push({
    id: "custom-recap", builtin: false, enabled: true, rank: 15,
    label: "周报提炼", prompt: "整理周报", icon: "zap", tone: "analysis", mode: "draft",
    mounts: { dock: "top", session_scope: "main" },
  });
  m.applyConfig({ revision: 2, items });
  assert.deepEqual(Array.from(m.composerActions("super", false)), ["continue", "custom-recap", "summary"]);
  assert.equal(m.inboxChips("duomu").some((c) => c.promptId === "tasks"), true);

  const noTasks = items.map((p) => (p.id === "tasks" ? { ...p, enabled: false } : p));
  m.applyConfig({ revision: 3, items: noTasks });
  assert.equal(m.inboxChips("duomu").some((c) => c.promptId === "tasks"), false);
});
