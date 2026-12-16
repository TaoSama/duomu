import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const webRoot = new URL("../../web/", import.meta.url);
const source = readFileSync(new URL("app-external-session-actions.js", webRoot), "utf8");

// Load the real i18n runtime plus the sessions dictionary so quoteSourcePane*
// keys resolve exactly as they do in the browser (the module uses DuomuI18n.t
// before falling back to inline text).
function installRealI18n(context, lang = "zh-CN") {
  const sandbox = {
    window: null,
    globalThis: null,
    document: {
      documentElement: { lang, dataset: {} },
      body: {},
      title: "Duomu",
      querySelectorAll: () => [],
      querySelector: () => null,
      addEventListener() {},
    },
    navigator: { language: lang, languages: [lang] },
    localStorage: { getItem: () => null, setItem() {}, removeItem() {} },
    addEventListener() {},
    Intl, console, Date, Map, Set, Array, Object, String, Number, Boolean, JSON, Math, RegExp, setTimeout,
  };
  sandbox.window = sandbox;
  sandbox.globalThis = sandbox;
  Object.assign(context, sandbox);
  for (const file of ["i18n.js", "i18n-sessions.js"]) {
    vm.runInContext(readFileSync(new URL(file, webRoot), "utf8"), context, { filename: file });
  }
}

function fixture({ realI18n = false, lang = "zh-CN" } = {}) {
  const listeners = new Map(), toasts = [], timers = new Map();
  let reply = null, timerID = 0;
  const item = { id: "x1", kind: "codex", title: "Redis 排查", session: "s1", machine: "devbox", status: "working", live: true, source_updated: "2026-12-10T10:00:02Z" };
  const pane = { pane_id: "p1", kind: "codex", name: "auto-1", topic: "订单履约重构", cwd: "/srv/shop-api" };
  const location = { hash: "#/x/x1" };
  const shared = {
    ext: [item], extCur: "x1", view: "ext", current: "p1",
    KIND_LABEL: { codex: "codex" },
    find: (id) => (id === "p1" ? pane : null),
    title: (v) => v?.topic || v?.name || "",
    $: () => shared._thread || null,
    extName: (row) => row.title,
    markKey: (machine, kind, session) => `${machine}|${kind}|${session}`,
    plainLine: (value) => String(value || "").replace(/\n/g, " ").trim(),
    esc: (value) => String(value).replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" })[c]),
    ico: (name) => `<i>${name}</i>`,
    ICON_QUOTE: `<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M16 3"/></svg>`,
    nonMainShare: {
      shareActHTML: (msg) => `<button type="button" class="share-card-btn" data-share-card="nm:7">${msg.text}</button>`,
    },
    sideMsgActs: (id, { user, at, done } = {}) => user
      ? `<div class="msg-acts">${at ? `<span class="t">22:31</span>` : ""}<button data-copy="${id}"></button><button class="re-btn re-to-main${done ? " done" : ""}" data-quote-main="${id}"></button></div>`
      : `<div class="msg-acts"><button data-copy="${id}"></button><button class="re-btn re-to-main${done ? " done" : ""}" data-quote-main="${id}"></button><button type="button" class="share-card-btn" data-share-card="${id}"></button><button class="feedback-btn" data-feedback-entry="${id}"></button>${at ? `<span class="t">22:38</span>` : ""}</div>`,
    fullTime: (at) => (at ? "2026-12-15 22:38" : ""),
    toast: (msg, kind, options) => toasts.push({ msg, kind, options }),
    setReply: (value, opts) => { reply = { ...value, _opts: opts }; },
    replayClass: (el, name) => el.classList.add(name),
    route() {
      if (location.hash === "#/collie") { shared.view = "collie"; shared.extCur = null; return; }
      if (location.hash === "#/x/x1") { shared.view = "ext"; shared.extCur = "x1"; }
    },
  };
  const context = vm.createContext({
    document: { addEventListener: (type, fn) => listeners.set(type, fn) },
    window: { addEventListener: (type, fn) => listeners.set(type, fn) },
    location, matchMedia: () => ({ matches: true }),
    setTimeout: (fn, ms) => { timers.set(++timerID, { fn, ms }); return timerID; },
    clearTimeout: (id) => timers.delete(id),
    duomuApp: { register(fn) {
      const module = fn(shared);
      Object.defineProperties(shared, Object.getOwnPropertyDescriptors(module.next().value));
      module.next();
    } },
  });
  if (realI18n) installRealI18n(context, lang);
  vm.runInContext(readFileSync(new URL("app-share-nonmain.js", webRoot), "utf8"), context, { filename: "app-share-nonmain.js" });
  vm.runInContext(source, context);
  return {
    shared, item, pane, location, toasts, listeners,
    reply: () => reply,
    runTimers: () => { for (const { fn } of timers.values()) fn(); timers.clear(); },
  };
}

function classList() {
  const values = new Set();
  return {
    add: (name) => values.add(name),
    remove: (name) => values.delete(name),
    toggle: (name, force) => (force === undefined ? (values.has(name) ? (values.delete(name), false) : (values.add(name), true)) : (force ? (values.add(name), true) : (values.delete(name), false))),
    contains: (name) => values.has(name),
  };
}

test("user rows render time, copy and quote-to-main without legacy copy-quote pill or pin", () => {
  const f = fixture();
  const html = f.shared.extMessageRow({ kind: "user", text: "正文", at: "2026-12-15T14:31:00Z" }, 3, "msg user", "正文", "nm:6");
  assert.match(html, /ext-msg-wrap is-user/);
  assert.match(html, /data-x-msg="3"/);
  assert.match(html, /data-copy="nm:6"/);
  assert.match(html, /data-quote-main="nm:6"/);
  assert.match(html, /<span class="t">/);
  assert.doesNotMatch(html, /data-pin|data-x-copy-quote|msg-act-pill|复制引用/);
});

test("assistant rows render copy, quote-to-main, share, feedback and time in one row", () => {
  const f = fixture();
  const html = f.shared.extMessageRow({ kind: "assistant", text: "正文", at: "2026-12-15T14:38:00Z" }, 3, "msg assistant", "正文", "nm:7");
  assert.equal((html.match(/<div class="msg-acts">/g) || []).length, 1);
  assert.match(html, /data-copy="nm:7"/);
  assert.match(html, /data-quote-main="nm:7"/);
  assert.match(html, /data-share-card="nm:7"/);
  assert.match(html, /data-feedback-entry="nm:7"/);
  assert.match(html, /<span class="t">/);
  assert.doesNotMatch(html, /data-pin|data-x-copy-quote|msg-act-pill|复制引用/);
});

test("rows without a virtual id render no action row", () => {
  const f = fixture();
  const html = f.shared.extMessageRow({ kind: "assistant", text: " \n" }, 4, "msg assistant", "");
  assert.match(html, /ext-msg-wrap/);
  assert.doesNotMatch(html, /msg-acts|data-x-copy-quote/);
});

test("quoteMessageToMain stages a source-labeled main draft without leaving the session and offers a toast jump", () => {
  const f = fixture();
  f.shared.view = "pane";
  f.location.hash = "#/p/p1";
  const btn = {
    classes: classList(),
    get classList() { return this.classes; },
    querySelector: () => null,
  };
  f.shared.quoteMessageToMain(
    { kind: "assistant", text: "CHANGELOG 已更新" },
    { kind: "pane", id: "p1", name: "release-notes", machine: "macbook" },
    btn,
    "nm:9",
  );
  // Stays in current session (does NOT auto-jump)
  assert.equal(f.location.hash, "#/p/p1");
  assert.equal(f.shared.view, "pane");
  // Main composer draft receives source label + quote who without stealing focus
  assert.equal(f.reply().label, "来自 release-notes 会话");
  assert.equal(f.reply().who, "release-notes 会话");
  assert.equal(f.reply().text, "CHANGELOG 已更新");
  assert.equal(f.reply()._opts.focus, false);
  // Button turns into done state and resets after timer
  assert.equal(f.shared.isQuotedToMain("nm:9"), true);
  assert.equal(btn.classes.contains("done"), true);
  // Toast offers jump action to main chat
  assert.equal(f.toasts.length, 1);
  assert.equal(f.toasts[0].msg, "已引用到主会话");
  assert.equal(f.toasts[0].options.action.label, "前往 →");
  f.toasts[0].options.action.onClick();
  assert.equal(f.location.hash, "#/collie");
  assert.equal(f.shared.view, "collie");
  f.runTimers();
  assert.equal(f.shared.isQuotedToMain("nm:9"), false);
  assert.equal(btn.classes.contains("done"), false);
});

test("quoteMessageToMain avoids duplicating the 会话 suffix for ended history sessions", () => {
  const f = fixture();
  f.shared.quoteMessageToMain(
    { kind: "assistant", text: "回归通过" },
    { kind: "history", id: "h1", name: "已结束的会话", machine: "" },
    null,
    "nm:10",
  );
  assert.equal(f.reply().label, "来自 已结束的会话");
  assert.equal(f.reply().who, "已结束的会话");
});

test("a pane selection is carried to the Duomu composer under its session name", () => {
  const f = fixture();
  f.shared.view = "pane";
  f.shared.quoteSelectionToDuomu("连接池片段");
  assert.equal(f.location.hash, "#/collie");
  assert.equal(f.reply().who, "终端会话 · 订单履约重构");
  assert.equal(f.reply().text, "连接池片段");
});

test("a pane without a resolvable title falls back to the generic terminal label", () => {
  const f = fixture();
  f.shared.view = "pane";
  f.shared.find = () => null;
  f.shared.quoteSelectionToDuomu("片段");
  assert.equal(f.reply().who, "终端会话");
  assert.doesNotMatch(f.reply().who, /undefined|null/);
});

test("the empty-name fallback uses the generic i18n template with no dangling separator", () => {
  // Runs through the real DuomuI18n.t path: the named template would render
  // "终端会话 · " with a trailing separator, so the code must pick the
  // generic key instead.
  const f = fixture({ realI18n: true });
  assert.equal(typeof f.shared.quoteSelectionToDuomu, "function");
  f.shared.view = "pane";
  f.shared.find = () => null;
  f.shared.quoteSelectionToDuomu("片段");
  assert.equal(f.reply().who, "终端会话");
  assert.doesNotMatch(f.reply().who, /·\s*$/);
});

test("a named pane uses the real i18n named template under Chinese locale", () => {
  const f = fixture({ realI18n: true });
  f.shared.view = "pane";
  f.shared.quoteSelectionToDuomu("片段");
  assert.equal(f.reply().who, "终端会话 · 订单履约重构");
});

test("the pane fallback and named template resolve in English without separators", () => {
  const empty = fixture({ realI18n: true, lang: "en-US" });
  empty.shared.view = "pane";
  empty.shared.find = () => null;
  empty.shared.quoteSelectionToDuomu("snippet");
  assert.equal(empty.reply().who, "Terminal session");
  assert.doesNotMatch(empty.reply().who, /·|:\s*$/);

  const named = fixture({ realI18n: true, lang: "en-US" });
  named.shared.view = "pane";
  named.shared.quoteSelectionToDuomu("snippet");
  assert.equal(named.reply().who, "Terminal session · 订单履约重构");
});

test("completion detection requires a live working or waiting to idle transition and survives id changes", () => {
  const f = fixture();
  const working = { ...f.item, id: "codex-42", status: "working" };
  const idle = { ...f.item, id: "cc-s1", status: "idle" };
  assert.deepEqual(f.shared.completedExternalSessions([working], [idle]), [idle]);
  assert.deepEqual(f.shared.completedExternalSessions([{ ...working, status: "waiting" }], [idle]), [idle]);
  assert.deepEqual(f.shared.completedExternalSessions([working], [{ ...idle, live: false }]), [{ ...idle, live: false }], "Codex desktop rests with live=false");
  for (const next of [{ ...idle, status: "blocked" }, { ...idle, status: "waiting" }]) {
    assert.deepEqual(f.shared.completedExternalSessions([working], [next]), []);
  }
  f.shared.notifyExternalCompletions([], [working]);
  assert.equal(f.toasts.length, 0, "the first snapshot is only a baseline");
  f.shared.notifyExternalCompletions([working], [working]);
  assert.equal(f.toasts.length, 0, "an open long turn does not emit a completion");
  f.shared.notifyExternalCompletions([working], [idle]);
  assert.equal(f.toasts.length, 1);
  assert.equal(f.toasts[0].options.action.label, "查看结果 →");
  f.shared.notifyExternalCompletions([idle], [idle]);
  assert.equal(f.toasts.length, 1, "repeated polling does not duplicate the toast");
});

test("a result timeout for a missing session reports the problem with a usable name", () => {
  const waiting = fixture();
  waiting.shared.showExternalResult("x1");
  waiting.shared.ext = [];
  waiting.runTimers();
  assert.match(waiting.toasts.at(-1).msg, /外部会话「x1」/);
  assert.doesNotMatch(waiting.toasts.at(-1).msg, /「」/);
});

function revealTarget() {
  const wrap = { classList: classList() };
  const target = {
    classList: classList(), scrolls: [], dataset: { xMsg: "0" },
    closest: (selector) => selector === ".ext-msg-wrap" ? wrap : null,
    scrollIntoView(options) { this.scrolls.push(options); },
  };
  return { wrap, target };
}

test("result jump waits for a live render, centers the conclusion and clears transient state", () => {
  const f = fixture();
  f.shared.view = "collie"; f.shared.extCur = null; f.location.hash = "#/collie";
  f.shared.showExternalResult("x1");
  assert.equal(f.location.hash, "#/x/x1");
  const { wrap, target } = revealTarget();
  const el = {
    _renderedMsgs: [{ kind: "assistant", text: "结论", turn_ms: 1 }],
    _sourceUpdated: "2026-12-10T10:00:01Z",
    querySelectorAll: () => [target], _restore: { top: 20 },
  };
  assert.equal(f.shared.revealExternalResultInThread("x1", el), false, "an older source version cannot consume the jump");
  assert.equal(target.scrolls.length, 0);
  el._sourceUpdated = f.item.source_updated;
  f.shared._thread = el;
  assert.equal(f.shared.revealExternalResultInThread("x1", el), true);
  assert.equal(el._restore, null);
  assert.equal(target.scrolls.length, 1);
  assert.equal(target.scrolls[0].behavior, "auto");
  assert.equal(target.scrolls[0].block, "center");
  assert.equal(target.classList.contains("flash"), true);
  assert.equal(wrap.classList.contains("acts-show"), true);
  const replacement = revealTarget();
  el.querySelectorAll = () => [replacement.target];
  assert.equal(f.shared.revealExternalResultInThread("x1", el), true, "a live re-render reapplies the active reveal");
  assert.equal(replacement.target.classList.contains("flash"), true);
  f.runTimers();
  assert.equal(replacement.target.classList.contains("flash"), false);
  assert.equal(replacement.wrap.classList.contains("acts-show"), false);
});

test("same-route jump reveals immediately and an empty conclusion reports the problem", () => {
  const f = fixture();
  const { target } = revealTarget();
  const el = { _renderedMsgs: [{ kind: "assistant", text: "结论", turn_ms: 1 }], _sourceUpdated: f.item.source_updated, querySelectorAll: () => [target] };
  f.shared.$ = () => el;
  f.shared.showExternalResult("x1");
  assert.equal(target.scrolls.length, 1);
  el.querySelectorAll = () => [];
  f.shared.showExternalResult("x1");
  assert.equal(f.toasts.at(-1).kind, "attn");
  assert.match(f.toasts.at(-1).msg, /没有找到结论消息/);
});

test("a pending result reports instead of waiting forever when no compatible conclusion arrives", () => {
  const f = fixture();
  const { target } = revealTarget();
  const el = { _renderedMsgs: [{ kind: "assistant", text: "旧消息" }], _sourceUpdated: "2026-12-10T10:00:01Z", querySelectorAll: () => [target] };
  f.shared.$ = () => el;
  f.shared.showExternalResult("x1");
  assert.equal(target.scrolls.length, 0);
  f.runTimers();
  assert.equal(f.toasts.at(-1).kind, "attn");
  assert.match(f.toasts.at(-1).msg, /没有找到结论消息/);
});

test("leaving the target route cancels a pending result reveal", () => {
  const f = fixture();
  f.shared.view = "collie"; f.shared.extCur = null; f.location.hash = "#/collie";
  f.shared.showExternalResult("x1");
  f.location.hash = "#/collie";
  f.listeners.get("hashchange")();
  const { target } = revealTarget();
  assert.equal(f.shared.revealExternalResultInThread("x1", { _renderedMsgs: [], querySelectorAll: () => [target] }), false);
  assert.equal(target.scrolls.length, 0);
  f.runTimers();
  assert.equal(f.toasts.length, 0, "leaving the route also cancels the timeout");
});

test("loadExternal and completion notifications ignore Duomu-dispatched sessions", async () => {
  const f = fixture();
  const historySource = readFileSync(new URL("app-external-session-history.js", webRoot), "utf8");
  let apiRows = [];
  Object.assign(f.shared, {
    $: () => ({ addEventListener() {} }),
    AGENT_KINDS: [["claude", "Claude"], ["codex", "Codex"], ["agy", "Antigravity"]],
    hubs: [],
    remote: new Map(),
    missingSince: new Map(),
    draftMissingFromLists: () => false,
    renderExt() {},
    renderExtHead() {},
    workbench: { refreshAgenda() {} },
    api: async (path) => {
      if (path === "/api/external") return { sessions: apiRows };
      if (path === "/api/history") return { ended: [{ id: "h-router", session: "s-hist-router", is_router: true }] };
      return {};
    },
    sup: {
      workers: [
        { name: "w-active", session: "s-worker", ended: false },
        { name: "larkx-dm", session: "s-larkx", ended: true },
      ],
    },
    state: {
      agents: [
        { pane_id: "p-router", name: "collie", is_router: true, session: "s-router" },
      ],
    },
    isLocalRouter: (a) => !!a.is_router,
    isWorker: (name) => f.shared.sup.workers.some((w) => w.name === name),
    isRouterHistory: (h) => !!h.is_router,
  });
  const historyCtx = vm.createContext({
    document: { hidden: false, addEventListener() {} },
    window: { addEventListener() {} },
    setInterval: () => 0,
    clearInterval() {},
    setTimeout: () => 0,
    clearTimeout() {},
    Map, Set, Array, Object, String, Number, Boolean, Promise,
    duomuApp: { register(fn) {
      const module = fn(f.shared);
      Object.defineProperties(f.shared, Object.getOwnPropertyDescriptors(module.next().value));
      module.next();
    } },
  });
  vm.runInContext(historySource, historyCtx, { filename: "app-external-session-history.js" });
  assert.equal(typeof f.shared.isDuomuExternal, "function");

  const working = [
    { id: "x-user", kind: "claude", title: "用户自己的会话", session: "s-user", machine: "node-a", status: "working" },
    { id: "x-worker", kind: "agy", title: "AI Summary", session: "s-worker", machine: "node-a", status: "working" },
    { id: "x-larkx", kind: "claude", title: "今日会议安排", session: "s-larkx", machine: "node-a", status: "working" },
    { id: "x-router", kind: "claude", title: "Duomu", session: "s-router", machine: "node-b", status: "working" },
    { id: "x-title", kind: "claude", title: "[collie] 1 new event", session: "s-remote-collie", machine: "other", status: "working" },
    { id: "x-brief", kind: "claude", title: "You are worker foo, managed by Duomu", session: "s-brief", machine: "other", status: "working" },
  ];
  const idle = working.map((row) => ({ ...row, status: "idle" }));

  // Prime via real loadExternal() and verify filtered list + completion toast.
  apiRows = working;
  await f.shared.loadExternal();
  assert.deepEqual(f.shared.ext.map((row) => row.id), ["x-user"]);
  assert.equal(f.toasts.length, 0);

  apiRows = idle;
  await f.shared.loadExternal();
  assert.deepEqual(f.shared.ext.map((row) => row.id), ["x-user"]);
  assert.equal(f.toasts.length, 1);
  assert.match(f.toasts[0].msg, /用户自己的会话/);

  // Direct call to notifyExternalCompletions also filters Duomu-dispatched rows via shared.isDuomuExternal.
  const completed = f.shared.notifyExternalCompletions(working, idle);
  assert.deepEqual(completed.map((row) => row.id), ["x-user"]);
});

test("out-of-order loadExternal responses do not overwrite idle state or hub cache or toast twice", async () => {
  const f = fixture();
  const historySource = readFileSync(new URL("app-external-session-history.js", webRoot), "utf8");
  const deferred = () => {
    let resolve, reject;
    const promise = new Promise((res, rej) => { resolve = res; reject = rej; });
    return { promise, resolve, reject };
  };

  const calls = [];
  const remoteState = new Map([["h1", { online: true, ext: [], extReady: false }]]);
  Object.assign(f.shared, {
    $: () => ({ addEventListener() {} }),
    AGENT_KINDS: [["claude", "Claude"], ["codex", "Codex"], ["agy", "Antigravity"]],
    api: (path, opts) => {
      const d = deferred();
      calls.push({ path, hub: opts?.hub?.key || "local", ...d });
      return d.promise;
    },
    hubs: [{ key: "h1" }],
    remote: remoteState,
    tagIds: (e) => e,
    tagged: (id, key) => `${id}@${key}`,
    missingSince: new Map(),
    draftMissingFromLists: () => false,
    renderExt() {},
    renderExtHead() {},
    workbench: { refreshAgenda() {} },
    sup: { workers: [] },
    state: { agents: [] },
    isLocalRouter: () => false,
    isWorker: () => false,
    isRouterHistory: () => false,
  });
  const historyCtx = vm.createContext({
    document: { hidden: false, addEventListener() {} },
    window: { addEventListener() {} },
    setInterval: () => 0,
    clearInterval() {},
    setTimeout: () => 0,
    clearTimeout() {},
    Map, Set, Array, Object, String, Number, Boolean, Promise,
    duomuApp: { register(fn) {
      const module = fn(f.shared);
      Object.defineProperties(f.shared, Object.getOwnPropertyDescriptors(module.next().value));
      module.next();
    } },
  });
  vm.runInContext(historySource, historyCtx, { filename: "app-external-session-history.js" });

  const localWorking = [{ id: "x1", kind: "claude", title: "本地任务", session: "s1", status: "working" }];
  const localIdle = [{ id: "x1", kind: "claude", title: "本地任务", session: "s1", status: "idle" }];
  const remoteWorking = [{ id: "r1", kind: "claude", title: "远端任务", session: "sr1", status: "working" }];
  const remoteIdle = [{ id: "r1", kind: "claude", title: "远端任务", session: "sr1", status: "idle" }];

  const flush = () => new Promise((r) => setImmediate(r));

  // Prime with both local and remote sessions working.
  const p0 = f.shared.loadExternal();
  calls.shift().resolve({ sessions: localWorking });
  await flush();
  calls.shift().resolve({ sessions: remoteWorking });
  await p0;
  assert.equal(f.toasts.length, 0);

  // Start req1 (slow working) and req2 (fast idle) concurrently.
  const p1 = f.shared.loadExternal();
  const req1Local = calls.shift();
  const p2 = f.shared.loadExternal();
  const req2Local = calls.shift();

  // req2 finishes first with idle -> toasts once for local and once for remote.
  req2Local.resolve({ sessions: localIdle });
  await flush();
  const req2Remote = calls.shift();
  req2Remote.resolve({ sessions: remoteIdle });
  await p2;
  assert.equal(f.toasts.length, 2);
  assert.equal(f.shared.ext.find((e) => e.id === "x1")?.status, "idle");
  assert.equal(remoteState.get("h1").ext[0]?.status, "idle");

  // Stale req1 resolves late with working -> must NOT overwrite ext or remoteState.get("h1").ext.
  req1Local.resolve({ sessions: localWorking });
  await p1;
  assert.equal(f.shared.ext.find((e) => e.id === "x1")?.status, "idle");
  assert.equal(remoteState.get("h1").ext[0]?.status, "idle");

  // Also test stale remote response inside fromHubs after req3 succeeds and req4's remote fails.
  const p3 = f.shared.loadExternal();
  const req3Local = calls.shift();
  req3Local.resolve({ sessions: localIdle });
  await flush();
  const req3Remote = calls.shift(); // held open (stale working)

  const p4 = f.shared.loadExternal();
  const req4Local = calls.shift();
  req4Local.resolve({ sessions: localIdle });
  await flush();
  const req4Remote = calls.shift();
  req4Remote.resolve({ sessions: remoteIdle });
  await p4;

  // Stale req3Remote resolves late with working -> must NOT poison remote cache.
  req3Remote.resolve({ sessions: remoteWorking });
  await p3;
  assert.equal(remoteState.get("h1").ext[0]?.status, "idle");

  // Next poll fails remote (falls back to cache) -> still idle, no duplicate toast!
  const p5 = f.shared.loadExternal();
  const req5Local = calls.shift();
  req5Local.resolve({ sessions: localIdle });
  await flush();
  const req5Remote = calls.shift();
  req5Remote.reject(new Error("transient hub error"));
  await p5;
  assert.equal(f.toasts.length, 2);
  assert.equal(f.shared.ext.find((e) => e.id === "r1@h1")?.status, "idle");
});

test("loadExternal keeps committing when responses consistently arrive after the next poll starts", async () => {
  const f = fixture();
  const historySource = readFileSync(new URL("app-external-session-history.js", webRoot), "utf8");
  const deferred = () => {
    let resolve, reject;
    const promise = new Promise((res, rej) => { resolve = res; reject = rej; });
    return { promise, resolve, reject };
  };

  const calls = [];
  const remoteState = new Map([["h1", { online: true, ext: [], extReady: false }]]);
  Object.assign(f.shared, {
    $: () => ({ addEventListener() {} }),
    AGENT_KINDS: [["claude", "Claude"], ["codex", "Codex"], ["agy", "Antigravity"]],
    api: (path, opts) => {
      const d = deferred();
      calls.push({ path, hub: opts?.hub?.key || "local", ...d });
      return d.promise;
    },
    hubs: [{ key: "h1" }],
    remote: remoteState,
    tagIds: (e) => e,
    tagged: (id, key) => `${id}@${key}`,
    missingSince: new Map(),
    draftMissingFromLists: () => false,
    renderExt() {},
    renderExtHead() {},
    workbench: { refreshAgenda() {} },
    sup: { workers: [] },
    state: { agents: [] },
    isLocalRouter: () => false,
    isWorker: () => false,
    isRouterHistory: () => false,
  });
  const historyCtx = vm.createContext({
    document: { hidden: false, addEventListener() {} },
    window: { addEventListener() {} },
    setInterval: () => 0,
    clearInterval() {},
    setTimeout: () => 0,
    clearTimeout() {},
    Map, Set, Array, Object, String, Number, Boolean, Promise,
    duomuApp: { register(fn) {
      const module = fn(f.shared);
      Object.defineProperties(f.shared, Object.getOwnPropertyDescriptors(module.next().value));
      module.next();
    } },
  });
  vm.runInContext(historySource, historyCtx, { filename: "app-external-session-history.js" });

  const flush = () => new Promise((r) => setImmediate(r));
  let inflight = null;

  // Simulate 5 consecutive polls where each response arrives strictly AFTER the next poll starts.
  for (let round = 1; round <= 5; round++) {
    const status = round < 4 ? "working" : "idle";
    const p = f.shared.loadExternal();
    const localReq = calls.shift();
    if (inflight) {
      inflight.localReq.resolve({ sessions: [{ id: "x1", kind: "claude", title: `本地-${inflight.round}`, session: "s1", status: inflight.status }] });
      await flush();
      const remoteReq = calls.shift();
      remoteReq.resolve({ sessions: [{ id: "r1", kind: "claude", title: `远端-${inflight.round}`, session: "sr1", status: inflight.status }] });
      await inflight.p;
      assert.equal(f.shared.ext.length, 2, `round ${inflight.round} should commit despite newer poll in flight`);
      assert.equal(f.shared.ext.find((e) => e.id === "x1")?.title, `本地-${inflight.round}`);
      assert.equal(remoteState.get("h1").ext[0]?.title, `远端-${inflight.round}`);
    }
    inflight = { round, status, p, localReq };
  }

  // Drain the final poll as well.
  inflight.localReq.resolve({ sessions: [{ id: "x1", kind: "claude", title: "本地-5", session: "s1", status: "idle" }] });
  await flush();
  calls.shift().resolve({ sessions: [{ id: "r1", kind: "claude", title: "远端-5", session: "sr1", status: "idle" }] });
  await inflight.p;

  assert.equal(f.shared.ext.find((e) => e.id === "x1")?.title, "本地-5");
  assert.equal(f.shared.ext.find((e) => e.id === "r1@h1")?.status, "idle");
  assert.equal(f.toasts.length, 2, "completion toasts still fire once each under sustained slow polling");
});
