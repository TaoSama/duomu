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

test("shortcut extension defaults on and defines fifteen distinct icons", () => {
  assert.equal(JSON.parse(read("extensions/prompt-buttons/duomu-extension.json")).defaults.enabled, true);
  const icons = Object.values(model().presets).map(({ icon }) => icon);
  assert.equal(icons.length, 15);
  assert.equal(new Set(icons).size, 15);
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
  assert.deepEqual(Array.from(composerActions("super", false)), ["plan", "summary"]);
  assert.deepEqual(Array.from(composerActions("topic", false)), ["summary"]);
  assert.deepEqual(Array.from(composerActions("pane", false)), ["summary", "diff"]);
  assert.deepEqual(Array.from(composerActions("ext", false)), ["summary"]);
});
