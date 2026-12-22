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
  assert.equal(m.failed("pane", { status: "idle", outcome: "blocked" }), true);
  assert.equal(m.failed("pane", { status: "blocked", outcome: "error" }), false);
  assert.equal(m.failed("pane", { status: "blocked", outcome: "blocked" }), false);
  assert.equal(m.failed("pane", { status: "idle", msgs: [{ kind: "user", text: "hi" }, { kind: "tool", error: true }] }), true);
  assert.equal(m.failed("pane", { status: "idle", msgs: [{ kind: "tool", error: true }, { kind: "tool", error: false }] }), false);
  assert.equal(m.failed("aside", { error: true }), true);
  assert.equal(m.failed("aside", { error: false }), false);
  assert.deepEqual(Array.from(m.composerActions("aside", true)), ["debug"]);
  assert.deepEqual(Array.from(m.composerActions("aside", false)), []);

  // P1-7: main-only error button must NOT leak into aside or pane.
  const scopedErr = [...m.DEFAULT_PRESETS, {
    id: "main-only-err", builtin: false, enabled: true, rank: 45,
    label: "主会话排错", prompt: "只查主会话", icon: "bug", tone: "error", mode: "draft",
    when: "error", mounts: { dock: "top", session_scope: "main" },
  }];
  m.applyConfig({ revision: 1, items: scopedErr });
  assert.equal(m.composerActions("super", true).includes("main-only-err"), true);
  assert.equal(m.composerActions("aside", true).includes("main-only-err"), false);
  assert.equal(m.composerActions("pane", true).includes("main-only-err"), false);

  // P1-4: generic follow/match chain & stripAllMarkers.
  const chainItems = [...m.DEFAULT_PRESETS, {
    id: "step-1", builtin: false, enabled: true, rank: 100,
    label: "生成审计", prompt: "做一次审计", icon: "zap", tone: "analysis", mode: "draft",
    follow: "audit.done", mounts: { dock: "top" },
  }, {
    id: "step-2", builtin: false, enabled: true, rank: 105,
    label: "按审计整改", prompt: "开始整改", icon: "play", tone: "review", mode: "draft",
    when: "hook", match: "audit.done", mounts: { dock: "none", message: true },
  }];
  m.applyConfig({ revision: 2, items: chainItems });
  assert.match(m.instruction("step-1", "super"), /<!-- duomu:audit\.done -->/);
  assert.equal(m.messageActions("审计完成\n<!-- duomu:audit.done -->").includes("step-2"), true);
  assert.equal(m.stripAllMarkers("审计完成\n<!-- duomu:audit.done -->"), "审计完成");

  // P1-3: mount/mode/field validation.
  assert.notEqual(m.validateButton({ label: "x", prompt: "y", mode: "draft", mounts: { dock: "none" } }), "");
  assert.notEqual(m.validateButton({ label: "x", prompt: "y", mode: "send", mounts: { dock: "none", selection: true } }), "");
  assert.notEqual(m.validateButton({ label: "x", prompt: "y", mode: "send", mounts: { dock: "none", inbox: "duomu" } }), "");
  assert.notEqual(m.validateButton({ label: "x", prompt: "y", mode: "preview", mounts: { dock: "top" } }), "");
  assert.equal(m.validateButton({ label: "x", prompt: "y", mode: "preview", input_source: "draft", mounts: { dock: "tools" } }), "");
  assert.notEqual(m.validateButton({ label: "x", prompt: "{{?语气}}", mode: "fill", mounts: { dock: "top" }, fields: [{ name: "语气", type: "select", options: ["A", "B"], default: "C" }] }), "");

  // P1-6: inbox direct-reply 0 buttons, AI draft leading chip, duomu draft override, extension-off restore.
  assert.deepEqual(Array.from(m.inboxActions("reply")), []);
  assert.equal(m.modeForSurface("tasks", "inbox"), "draft");
  assert.equal(m.modeForSurface("tasks", "selection"), "preview");
  assert.equal(m.inboxChips("ai", true)[0].promptId, "reply");
  assert.equal(m.inboxChips("ai", false).some((c) => c.promptId), false);
  assert.equal(m.inboxChips("duomu", true).some((c) => c.promptId === "tasks"), true);
  assert.equal(m.inboxChips("duomu", false).some((c) => c.promptId), false);
  assert.equal(m.inboxChips("duomu", false).some((c) => c.label === "提取待办"), true);

  // P1-2: multi-dock slots and show_label rendering.
  const items = m.DEFAULT_PRESETS.map((p) => (p.id === "plan" ? { ...p, enabled: false } : p));
  items.push({
    id: "custom-recap", builtin: false, enabled: true, rank: 15, show_label: true,
    label: "周报提炼", prompt: "整理周报", icon: "zap", tone: "analysis", mode: "draft",
    mounts: { dock: "top", session_scope: "main" },
  }, {
    id: "custom-tools", builtin: false, enabled: true, rank: 16,
    label: "工具栏草稿", prompt: "润色", icon: "pencil", tone: "language", mode: "preview", input_source: "draft",
    mounts: { dock: "tools" },
  });
  m.applyConfig({ revision: 3, items });
  assert.deepEqual(Array.from(m.composerActions("super", false)), ["continue", "custom-recap", "summary"]);
  assert.deepEqual(Array.from(m.composerActions("super", false, false, { dock: "tools" })), ["custom-tools"]);
  assert.match(m.buttons(["custom-recap"], "dock"), /class="has-label"/);

  const noTasks = items.map((p) => (p.id === "tasks" ? { ...p, enabled: false } : p));
  m.applyConfig({ revision: 4, items: noTasks });
  assert.equal(m.inboxChips("duomu", true).some((c) => c.promptId === "tasks"), false);
});

test("P1-8: prompt-buttons config requests stay on local hub even when prompt text contains remote hub tags", () => {
  const shared = {};
  const ctx = {
    duomuApp: {
      register(fn) {
        const gen = fn(shared);
        const exports = gen.next().value;
        Object.defineProperties(shared, Object.getOwnPropertyDescriptors(exports));
        gen.next();
      },
    },
    globalThis: {},
  };
  runInNewContext(read("web/app-hubs.js"), ctx);
  shared.hubs = [{ key: "remote1", name: "Remote", url: "http://remote.invalid", token: "tok" }];
  const body = { action: "save", item: { label: "引用远端", prompt: "排查 pane-9!remote1 的日志" } };
  // Without hub:false it would misroute to remote1 and strip !remote1.
  const pinned = shared.routeReq("/api/prompt-buttons", body, false);
  assert.equal(pinned.hub, null);
  assert.equal(pinned.url, "/api/prompt-buttons");
  assert.match(pinned.body, /pane-9!remote1/);
});
