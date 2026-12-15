import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const ROOT = new URL("../..", import.meta.url);
const readWeb = (file) => readFileSync(new URL(`web/${file}`, ROOT), "utf8");

function loadModule(shared = {}) {
  const registrations = [];
  const listeners = {};
  const context = vm.createContext({
    console,
    window: {},
    document: {
      addEventListener(type, fn) { (listeners[type] ||= []).push(fn); },
      querySelectorAll: () => [],
    },
    matchMedia: () => ({ matches: false }),
    globalThis: undefined,
    duomuApp: { register(gen) { registrations.push(gen); } },
    DuomuI18n: { t: (key, params) => (typeof params === "string" ? params : undefined) },
  });
  context.globalThis = context;
  vm.runInContext(readWeb("app-share-nonmain.js"), context, { filename: "app-share-nonmain.js" });
  assert.equal(registrations.length, 1);
  const gen = registrations[0](shared);
  const { value: bindings } = gen.next();
  gen.next(); // run the module body
  return { nonMainShare: bindings.nonMainShare, listeners };
}

const userMsg = (text) => ({ kind: "user", text });
const assistantMsg = (text) => ({ kind: "assistant", text });

test("virtual ids are stable per message object and unique across messages", () => {
  const { nonMainShare } = loadModule();
  const a = assistantMsg("hello"), b = assistantMsg("world");
  const idA1 = nonMainShare.virtualId(a);
  const idA2 = nonMainShare.virtualId(a);
  assert.equal(idA1, idA2);
  assert.match(idA1, /^nm:\d+$/);
  assert.notEqual(idA1, nonMainShare.virtualId(b));
  assert.equal(nonMainShare.isVirtualId(idA1), true);
  assert.equal(nonMainShare.isVirtualId("e63"), false);
  assert.equal(nonMainShare.isVirtualId(undefined), false);
});

test("virtual entries keep only user and assistant messages with share-card roles", () => {
  const { nonMainShare } = loadModule();
  const msgs = [
    userMsg("question"),
    { kind: "tool", name: "Read", input: "f", output: "ok", tool_done: true },
    assistantMsg("answer"),
    { kind: "ask", text: "need you", options: ["yes"] },
    { kind: "compaction", text: "summary" },
  ];
  const entries = nonMainShare.virtualEntries(msgs);
  assert.deepEqual(entries.map((e) => e.role), ["user", "collie"]);
  assert.deepEqual(entries.map((e) => e.text), ["question", "answer"]);
  assert.ok(entries.every((e) => nonMainShare.isVirtualId(e.id)));
  // ids resolve back to the same objects
  assert.equal(entries[0].id, nonMainShare.virtualId(msgs[0]));
});

test("sending placeholder messages stay out of the share context", () => {
  const { nonMainShare } = loadModule();
  const msgs = [assistantMsg("a"), { kind: "user", text: "draft", sending: true }];
  assert.deepEqual(nonMainShare.virtualEntries(msgs).map((e) => e.text), ["a"]);
});

test("assistant name follows the session's agent kind", () => {
  const msgs = [assistantMsg("a")];
  const threadEl = { id: "thread", _renderedMsgs: msgs };
  const codex = loadModule({ current: "w1", find: () => ({ kind: "codex" }) });
  const ctx = codex.nonMainShare.contextFor(codex.nonMainShare.virtualId(msgs[0]), { closest: () => threadEl });
  assert.equal(ctx.assistantName, "Codex");
  const agy = loadModule({ current: "w1", find: () => ({ kind: "agy" }) });
  assert.equal(agy.nonMainShare.contextFor(agy.nonMainShare.virtualId(msgs[0]), { closest: () => threadEl }).assistantName, "Antigravity");
  const claude = loadModule({ current: "w1", find: () => ({ kind: "claude" }) });
  assert.equal(claude.nonMainShare.contextFor(claude.nonMainShare.virtualId(msgs[0]), { closest: () => threadEl }).assistantName, "Duomu");
  const none = loadModule({});
  assert.equal(none.nonMainShare.contextFor(none.nonMainShare.virtualId(msgs[0]), { closest: () => threadEl }).assistantName, "Duomu");
});

test("external assistant name comes from the external session kind", () => {
  const msgs = [assistantMsg("a")];
  const threadEl = { id: "x-thread", _renderedMsgs: msgs };
  const mod = loadModule({ extCur: "cd-2", ext: [{ id: "cd-2", kind: "claude" }] });
  assert.equal(mod.nonMainShare.contextFor(mod.nonMainShare.virtualId(msgs[0]), { closest: () => threadEl }).assistantName, "Duomu");
  const mod2 = loadModule({ extCur: "x3", ext: [{ id: "x3", kind: "codex" }] });
  assert.equal(mod2.nonMainShare.contextFor(mod2.nonMainShare.virtualId(msgs[0]), { closest: () => threadEl }).assistantName, "Codex");
});

test("contextFor builds the share-card context from the rendered thread (pane)", () => {
  const msgs = [userMsg("q"), assistantMsg("a1"), assistantMsg("a2")];
  const threadEl = { id: "thread", _renderedMsgs: msgs };
  const shared = {
    current: "w2:p1@macbook",
    find: (id) => (id === "w2:p1@macbook" ? { pane_id: id } : null),
    title: () => "暗色模式改造",
  };
  const { nonMainShare } = loadModule(shared);
  const targetId = nonMainShare.virtualId(msgs[2]);
  const ctx = nonMainShare.contextFor(targetId, { closest: () => threadEl });
  assert.ok(ctx);
  assert.equal(ctx.target.id, targetId);
  assert.equal(ctx.target.role, "collie");
  assert.equal(ctx.entries.length, 3);
  assert.equal(ctx.topic, "暗色模式改造");
  assert.equal(ctx.assistantName, "Duomu");
  assert.equal(ctx.userLabel, "我");
  assert.equal(ctx.thread, null);
});

test("contextFor uses the external session title on #x-thread", () => {
  const msgs = [userMsg("q"), assistantMsg("a")];
  const threadEl = { id: "x-thread", _renderedMsgs: msgs };
  const shared = {
    extCur: "x1",
    ext: [{ id: "x1", title: "周报会话", cwd: "/home/alex/reports" }],
  };
  const { nonMainShare } = loadModule(shared);
  const ctx = nonMainShare.contextFor(nonMainShare.virtualId(msgs[1]), { closest: () => threadEl });
  assert.equal(ctx.topic, "周报会话");
});

test("contextFor resolves historical external sessions by h: id and falls back to cwd name", () => {
  const msgs = [assistantMsg("a")];
  const threadEl = { id: "x-thread", _renderedMsgs: msgs };
  const shared = {
    extCur: "h:h1",
    ext: [],
    hist: [{ id: "h1", cwd: "/home/alex/shop-api", session: "s-1" }],
    KIND_LABEL: {},
  };
  const { nonMainShare } = loadModule(shared);
  const ctx = nonMainShare.contextFor(nonMainShare.virtualId(msgs[0]), { closest: () => threadEl });
  assert.equal(ctx.topic, "shop-api");
});

test("contextFor returns null without rendered messages or an unknown id", () => {
  const { nonMainShare } = loadModule();
  assert.equal(nonMainShare.contextFor("nm:99", { closest: () => ({ id: "thread" }) }), null);
  const msgs = [assistantMsg("a")];
  const threadEl = { id: "thread", _renderedMsgs: msgs };
  assert.equal(nonMainShare.contextFor("nm:99", { closest: () => threadEl }), null);
});

test("shareActHTML reuses the main chat button glyph, class and i18n label", () => {
  const { nonMainShare } = loadModule();
  const msg = assistantMsg("a");
  const html = nonMainShare.shareActHTML(msg);
  const id = nonMainShare.virtualId(msg);
  assert.match(html, new RegExp(`class="share-card-btn" data-share-card="${id}"`));
  assert.doesNotMatch(html, /<div class="msg-acts">/);
  assert.match(html, /aria-label="生成分享图"/);
  assert.match(html, /<polyline points="16 6 12 2 8 6"\/>/);
});

test("messageFor resolves the message, 1-based index and session metadata for pane, external and history threads", () => {
  const msgs = [
    userMsg("question"),
    { kind: "tool", name: "Read", input: "f", output: "ok", tool_done: true },
    { kind: "assistant", text: "answer", at: 1765809480000 },
  ];
  const paneThread = { id: "thread", _renderedMsgs: msgs };
  const paneMod = loadModule({
    current: "w6:p1@macbook",
    find: () => ({ pane_id: "w6:p1@macbook", name: "release-notes", machine: "macbook", kind: "claude" }),
    title: () => "release-notes",
  });
  const id = paneMod.nonMainShare.virtualId(msgs[2]);
  const found = paneMod.nonMainShare.messageFor(id, { closest: () => paneThread });
  assert.equal(found.msg, msgs[2]);
  assert.equal(found.index, 2);
  assert.deepEqual({ ...found.session }, { kind: "pane", id: "w6:p1@macbook", name: "release-notes", machine: "macbook" });
  assert.equal(paneMod.nonMainShare.virtualEntries(msgs)[1].at, new Date(1765809480000).toISOString());

  const histThread = { id: "x-thread", _renderedMsgs: msgs };
  const histMod = loadModule({
    extCur: "h:h1",
    historyEntry: () => ({ id: "h1", title: "升级 Go 到 1.25", machine: "devbox" }),
    histName: (h) => h.title,
  });
  const hFound = histMod.nonMainShare.messageFor(histMod.nonMainShare.virtualId(msgs[0]), { closest: () => histThread });
  assert.equal(hFound.index, 1);
  assert.deepEqual({ ...hFound.session }, { kind: "history", id: "h1", name: "升级 Go 到 1.25", machine: "devbox" });

  assert.deepEqual({ ...histMod.nonMainShare.sessionSourceLabels("release-notes") }, {
    label: "来自 release-notes 会话",
    who: "release-notes 会话",
  });
  assert.deepEqual({ ...histMod.nonMainShare.sessionSourceLabels("已结束的会话") }, {
    label: "来自 已结束的会话",
    who: "已结束的会话",
  });
  assert.deepEqual({ ...histMod.nonMainShare.sessionSourceLabels("Ended session") }, {
    label: "来自 Ended session",
    who: "Ended session",
  });
  assert.deepEqual({ ...histMod.nonMainShare.sessionSourceLabels("") }, {
    label: "来自其他会话",
    who: "其他会话",
  });
});

test("thread renderer and page wiring opt non-main threads into the unified side-session action row", () => {
  const renderSource = readFileSync(new URL("web/app-pane-thread-render.js", ROOT), "utf8");
  assert.match(renderSource, /shareBlocks: !!virtualId/);
  assert.match(renderSource, /nonMainShare\.virtualId/);
  assert.match(renderSource, /shared\.extMessageRow/);
  const pageSource = readFileSync(new URL("web/index.html", ROOT), "utf8");
  assert.match(pageSource, /<script src="\/app-share-nonmain\.js"><\/script>/);
  const actionsSource = readFileSync(new URL("web/app-file-feedback-message-actions.js", ROOT), "utf8");
  assert.match(actionsSource, /nonMainShare\?\.isVirtualId/);
  assert.match(actionsSource, /sideMsgActs/);
});
