import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

// A DOM that accepts anything: this module wires up menus and dialogs at load.
const stub = () => new Proxy(function () {}, {
  get: (_, key) => (key === "then" ? undefined : key === Symbol.toPrimitive ? () => "" : stub()),
  apply: () => stub(),
  set: () => true,
});

function loadPaneInput(state = {}) {
  const source = readFileSync(new URL("../../web/app-pane-input.js", import.meta.url), "utf8");
  const toasts = [], posts = [], modes = [];
  const input = { value: "", form: { _draftInfo: () => ({ any: false }) } };
  const shared = new Proxy({
    current: "w1:p1", stream: { id: "s1" }, view: "pane", mode: "chat",
    $: (q) => (q === "#input" ? input : stub()),
    paneDraftMachine: () => "",
    find: (id) => state[id],
    paneURL: (id, kind) => `/api/panes/${id}/${kind}`,
    postPane: async (id, kind, body) => {
      posts.push({ id, kind, body: structuredClone(body) });
      if (shared.refuse) throw shared.refuse;
      return {};
    },
    toast: (msg, kind, opts) => toasts.push({ msg, kind, opts }),
    tx: (key, zh, vars) => (vars ? zh.replace(/\{(\w+)\}/g, (_, k) => vars[k] ?? "") : zh),
    setMode: (m) => modes.push(m),
    curMode: () => shared.mode,
  }, {
    get: (t, key) => (key in t ? t[key] : stub()),
    set: (t, key, value) => { t[key] = value; return true; },
  });
  let api;
  vm.runInNewContext(source, {
    collieApp: { register(gen) { const it = gen(shared); api = it.next().value; it.next(); } },
    document: stub(), navigator: stub(), location: { hash: "" }, globalThis: {},
    setTimeout, clearTimeout, Promise, JSON, Object, Map, Error,
  });
  return { api, shared, toasts, posts, modes, input };
}

const refused = (reason, current = {}) => Object.assign(new Error("server text"), {
  status: 409, code: "pane_changed", data: { code: "pane_changed", reason, current },
});

test("a conversation write names the chat view's agent, session and process", () => {
  const { api, shared } = loadPaneInput({ "w1:p1": { is_agent: true, kind: "claude", session: "old", gen: "1" } });
  api.notePaneTarget("w1:p1", "chat", { kind: "claude", session: "s-a", gen: "200" }, shared.stream);
  assert.deepEqual({ ...api.paneExpect("w1:p1") }, { kind: "claude", session: "s-a", gen: "200" });
});

test("terminal keys name only the program on screen", () => {
  const { api, shared } = loadPaneInput({ "w1:p1": { is_agent: true, kind: "claude", session: "s-a", gen: "200" } });
  // A shell's foreground group changes with every command run in it, and
  // an agent's with an editor it opens: the screen shows those.
  api.notePaneTarget("w1:p1", "screen", { kind: "", gen: "100" }, shared.stream);
  assert.deepEqual({ ...api.paneExpect("w1:p1", true) }, { kind: "" });
  api.notePaneTarget("w1:p1", "screen", { kind: "claude", gen: "200" }, shared.stream);
  assert.deepEqual({ ...api.paneExpect("w1:p1", true) }, { kind: "claude" });
  assert.deepEqual({ ...api.paneExpect("w1:p1") }, { kind: "claude", gen: "200" }, "the composer in screen mode follows the screen");
});

test("a conversation view keeps its target while a draft is written for it", () => {
  const { api, shared, input } = loadPaneInput();
  api.notePaneTarget("w1:p1", "chat", { kind: "codex", session: "A", gen: "200" }, shared.stream);
  input.value = "写给会话 A 的回复";
  api.notePaneTarget("w1:p1", "chat", { kind: "codex", session: "B", gen: "200" }, shared.stream);
  assert.deepEqual({ ...api.paneExpect("w1:p1") }, { kind: "codex", session: "A", gen: "200" }, "/clear under a draft");
  api.notePaneTarget("w1:p1", "chat", { kind: "codex", session: "A", gen: "300" }, shared.stream);
  assert.deepEqual({ ...api.paneExpect("w1:p1") }, { kind: "codex", session: "A", gen: "200" }, "a relaunch under a draft");
  input.value = "";
  input.form._draftInfo = () => ({ any: true });
  api.notePaneTarget("w1:p1", "chat", { kind: "codex", session: "B", gen: "200" }, shared.stream);
  assert.equal(api.paneExpect("w1:p1").session, "A", "attachments or quotes are a draft too");
});

test("a conversation view follows its pane while nothing is typed, and fills in what it lacked", () => {
  const { api, shared, input } = loadPaneInput();
  api.notePaneTarget("w1:p1", "chat", { kind: "claude", gen: "200" }, shared.stream);
  input.value = "已经开始写了";
  api.notePaneTarget("w1:p1", "chat", { kind: "claude", session: "S", gen: "200" }, shared.stream);
  assert.deepEqual({ ...api.paneExpect("w1:p1") }, { kind: "claude", session: "S", gen: "200" }, "the session reported late");
  input.value = "";
  api.notePaneTarget("w1:p1", "chat", { kind: "claude", session: "T", gen: "200" }, shared.stream);
  assert.equal(api.paneExpect("w1:p1").session, "T", "a /clear sent from this composer");
  const reopened = { id: "s2" };
  shared.stream = reopened;
  input.value = "新视图里的草稿";
  api.notePaneTarget("w1:p1", "chat", { kind: "claude", session: "U", gen: "400" }, reopened);
  assert.equal(api.paneExpect("w1:p1").session, "U", "a reopened view takes its first target");
});

test("a conversation's composer never quietly turns into a shell's", () => {
  const { api, shared } = loadPaneInput();
  api.notePaneTarget("w1:p1", "chat", { kind: "claude", session: "S", gen: "200" }, shared.stream);
  api.notePaneTarget("w1:p1", "chat", { kind: "", gen: "100" }, shared.stream);
  assert.deepEqual({ ...api.paneExpect("w1:p1") }, { kind: "claude", session: "S", gen: "200" });
});

test("keys sent from the conversation view name its session", async () => {
  const { api, shared, posts } = loadPaneInput();
  api.notePaneTarget("w1:p1", "chat", { kind: "claude", session: "S", gen: "200" }, shared.stream);
  api.notePaneTarget("w1:p1", "screen", { kind: "claude", gen: "200" }, shared.stream);
  await api.sendKeys(["enter"]);
  assert.deepEqual(posts.at(-1).body.expect, { kind: "claude", session: "S", gen: "200" });
  shared.mode = "screen";
  await api.sendKeys(["a"]);
  assert.deepEqual(posts.at(-1).body.expect, { kind: "claude" });
});

test("without an open view of the pane, the list is the target; a closed view's target is not used", () => {
  const { api, shared } = loadPaneInput({
    "w1:p1": { is_agent: true, kind: "codex", session: "s-list", gen: "300" },
    "w2:p1": { is_agent: false, kind: "" },
  });
  api.notePaneTarget("w1:p1", "chat", { kind: "codex", session: "s-chat", gen: "301" }, { id: "closed" });
  assert.deepEqual({ ...api.paneExpect("w1:p1") }, { kind: "codex", session: "s-list", gen: "300" });
  assert.deepEqual({ ...api.paneExpect("w2:p1") }, { kind: "" });
  assert.equal(api.paneExpect("w9:p9"), undefined, "an unknown pane sends no target, as before");
});

test("a refused write explains why and offers the current session", () => {
  const { api, modes } = loadPaneInput();
  const e = api.paneChangedError(refused("session"), "w1:p1", "draft");
  assert.equal(e.message, "这个窗格里已经换成了另一个会话，消息没有发出，草稿已保留");
  assert.equal(e.toastOpts.action.label, "切到当前会话");
  e.toastOpts.action.onClick();
  assert.deepEqual(modes, ["chat"], "the open view reloads in place");
  assert.equal(api.paneChangedError(new Error("boom"), "w1:p1", "draft"), null);
  api.paneChangedError(refused("shell"), "w1:p1", "draft").toastOpts.action.onClick();
  assert.deepEqual(modes, ["chat", "screen"], "an agent gone to its shell has only a screen to show");
  const gone = api.paneChangedError(refused("gone"), "w1:p1", "close");
  assert.equal(gone.message, "这个窗格已经不在了，没有关闭");
  assert.equal(gone.toastOpts, undefined, "nothing to switch to");
});

test("keys refused for one target are reported once, with the target attached to each send", async () => {
  const { api, shared, toasts, posts } = loadPaneInput();
  shared.mode = "screen";
  api.notePaneTarget("w1:p1", "screen", { kind: "claude", gen: "200" }, shared.stream);
  shared.refuse = refused("shell", { kind: "", gen: "100" });
  await api.sendKeys(["a"]);
  await api.sendKeys(["b"]);
  assert.equal(posts.length, 2);
  assert.deepEqual(posts[0].body, { keys: ["a"], expect: { kind: "claude" } });
  assert.equal(toasts.length, 1);
  assert.equal(toasts[0].msg, "这个窗格里的 Agent 已经退出，现在是 shell，这次输入没有发出");
  // The next frame names the shell; keys for it go through.
  shared.refuse = null;
  api.notePaneTarget("w1:p1", "screen", { kind: "", gen: "100" }, shared.stream);
  await api.sendKeys(["ls"]);
  assert.deepEqual(posts.at(-1).body.expect, { kind: "" });
  assert.equal(toasts.length, 1);
  // Another pane refused for the same reason still says so.
  shared.current = "w2:p1";
  shared.refuse = refused("shell", { kind: "" });
  api.notePaneTarget("w2:p1", "screen", { kind: "claude", gen: "500" }, shared.stream);
  await api.sendKeys(["x"]);
  assert.equal(toasts.length, 2);
});

test("keys queued across a switch of view go with the view they were typed in", async () => {
  const { api, shared, posts } = loadPaneInput();
  api.notePaneTarget("w1:p1", "chat", { kind: "claude", session: "S", gen: "200" }, shared.stream);
  const first = api.sendKeys(["enter"]);
  shared.mode = "screen";
  await Promise.all([first, api.sendKeys(["a"])]);
  assert.deepEqual(posts.map((p) => [p.body.keys, p.body.expect]),
    [[["enter"], { kind: "claude", session: "S", gen: "200" }], [["a"], { kind: "claude" }]]);
});
