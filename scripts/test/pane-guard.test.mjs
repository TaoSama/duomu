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
  const shared = new Proxy({
    current: "w1:p1", stream: { id: "s1" }, view: "pane",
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
    curMode: () => "chat",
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
  return { api, shared, toasts, posts, modes };
}

const refused = (reason, current = {}) => Object.assign(new Error("server text"), {
  status: 409, code: "pane_changed", data: { code: "pane_changed", reason, current },
});

test("a conversation write names the chat view's agent, session and process", () => {
  const { api, shared } = loadPaneInput({ "w1:p1": { is_agent: true, kind: "claude", session: "old", gen: "1" } });
  api.notePaneTarget("w1:p1", "chat", { kind: "claude", session: "s-a", gen: "200" }, shared.stream);
  assert.deepEqual({ ...api.paneExpect("w1:p1") }, { kind: "claude", session: "s-a", gen: "200" });
});

test("terminal keys name the program on screen and leave the session out", () => {
  const { api, shared } = loadPaneInput({ "w1:p1": { is_agent: true, kind: "claude", session: "s-a", gen: "200" } });
  api.notePaneTarget("w1:p1", "screen", { kind: "", gen: "100" }, shared.stream);
  assert.deepEqual({ ...api.paneExpect("w1:p1", true) }, { kind: "", gen: "100" });
  assert.deepEqual({ ...api.paneExpect("w1:p1") }, { kind: "", gen: "100" }, "the composer in screen mode follows the screen");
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
  const gone = api.paneChangedError(refused("gone"), "w1:p1", "close");
  assert.equal(gone.message, "这个窗格已经不在了，没有关闭");
  assert.equal(gone.toastOpts, undefined, "nothing to switch to");
});

test("keys refused for one target are reported once, with the target attached to each send", async () => {
  const { api, shared, toasts, posts } = loadPaneInput();
  api.notePaneTarget("w1:p1", "screen", { kind: "claude", gen: "200" }, shared.stream);
  shared.refuse = refused("shell", { kind: "", gen: "100" });
  await api.sendKeys(["a"]);
  await api.sendKeys(["b"]);
  assert.equal(posts.length, 2);
  assert.deepEqual(posts[0].body, { keys: ["a"], expect: { kind: "claude", gen: "200" } });
  assert.equal(toasts.length, 1);
  assert.equal(toasts[0].msg, "这个窗格里的 Agent 已经退出，现在是 shell，这次输入没有发出");
  // The next frame names the shell; keys for it go through.
  shared.refuse = null;
  api.notePaneTarget("w1:p1", "screen", { kind: "", gen: "100" }, shared.stream);
  await api.sendKeys(["ls"]);
  assert.deepEqual(posts.at(-1).body.expect, { kind: "", gen: "100" });
  assert.equal(toasts.length, 1);
});
