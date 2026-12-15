import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import path from "node:path";
import vm from "node:vm";

function loadMainChatComposer({ appHidden = false, tabSeed = 1 } = {}) {
  const apiCalls = [];
  const listeners = new Map();
  const makeTarget = (id = "") => {
    const map = new Map();
    return {
      id,
      value: "",
      hidden: id === "#app" ? appHidden : false,
      dataset: {},
      classList: { contains: () => false },
      addEventListener(ev, fn) {
        if (!map.has(ev)) map.set(ev, []);
        map.get(ev).push(fn);
      },
      dispatch(ev, payload = {}) {
        for (const fn of map.get(ev) || []) fn(payload);
      },
      querySelectorAll: () => [],
      querySelector: () => ({ textContent: "", addEventListener() {} }),
      closest: () => null,
      _selectDraft: () => ({ reply: null, files: [], quotes: [] }),
      _saveDraft: () => {},
      _activeFiles: () => [],
    };
  };

  const els = {
    "#app": makeTarget("#app"),
    "#super-composer": makeTarget("#super-composer"),
    "#super-input": makeTarget("#super-input"),
    "#super-thread": makeTarget("#super-thread"),
    "#run-thread": makeTarget("#run-thread"),
    "#receipt-banner": makeTarget("#receipt-banner"),
    "#receipt-dialog": makeTarget("#receipt-dialog"),
    "#pending-wrap": makeTarget("#pending-wrap"),
    "#re-draft": makeTarget("#re-draft"),
    "#pane-re-draft": makeTarget("#pane-re-draft"),
    "#x-re-draft": makeTarget("#x-re-draft"),
    "#run-re-draft": makeTarget("#run-re-draft"),
  };

  const doc = {
    hidden: false,
    addEventListener(ev, fn) {
      if (!listeners.has("doc:" + ev)) listeners.set("doc:" + ev, []);
      listeners.get("doc:" + ev).push(fn);
    },
    dispatch(ev) {
      for (const fn of listeners.get("doc:" + ev) || []) fn({});
    },
    querySelector: (s) => els[s] || makeTarget(s),
    querySelectorAll: () => [],
  };

  const win = {
    addEventListener(ev, fn) {
      if (!listeners.has("win:" + ev)) listeners.set("win:" + ev, []);
      listeners.get("win:" + ev).push(fn);
    },
    dispatch(ev) {
      for (const fn of listeners.get("win:" + ev) || []) fn({});
    },
    getSelection: () => ({ toString: () => "" }),
  };

  const timers = [];
  let nextTimerId = 1;
  const fakeSetTimeout = (fn, ms) => {
    const id = nextTimerId++;
    timers.push({ id, fn, ms, cleared: false });
    return id;
  };
  const fakeClearTimeout = (id) => {
    const t = timers.find((x) => x.id === id);
    if (t) t.cleared = true;
  };

  let registered;
  const composers = [];
  const shared = {
    $: (sel, root) => (root && root !== doc ? root.querySelector(sel) : (els[sel] || makeTarget(sel))),
    $$: () => [],
    plainLine: (t) => String(t || ""),
    chatEntries: () => shared.sup.entries,
    sup: { entries: [], offline_receipts: [] },
    pendingSays: [],
    view: "collie",
    target: {},
    targetNow: () => ({ machine: "", kind: "claude", alias: "" }),
    modelNow: () => ({ model: "", effort: "" }),
    viewScroller: () => ({ scrollTop: 0, clientHeight: 400 }),
    superAtBottom: () => true,
    rememberSuperJumpBack: () => {},
    captureCollieAnchor: () => ({}),
    markSuperRead: () => {},
    renderSide: () => {},
    renderSuper: () => {},
    toast: () => {},
    bindComposer: (form, _input, send, machine) => { composers.push({ form, send, machine }); },
    bindComposerLinkPreview: () => {},
    slashCtx: () => null,
    esc: (s) => s,
    hhmm: () => "17:00",
    ROUTER: "collie",
    paneOf: () => "",
    find: () => null,
    routerHist: () => null,
    workerHist: () => null,
    api: async (url, opts) => {
      apiCalls.push({ url, body: opts?.body, keepalive: opts?.keepalive });
      if (url === "/api/super/say") return { entry: "e1", trigger: "t1" };
      return { ok: true };
    },
  };

  const srcComposer = readFileSync(path.resolve("web/app-main-chat-composer.js"), "utf8");
  const srcTyping = readFileSync(path.resolve("web/app-super-typing.js"), "utf8");
  const iterators = [];
  const ctx = {
    collieApp: {
      register(gen) {
        const it = gen(shared);
        const exports = it.next().value || {};
        Object.defineProperties(shared, Object.getOwnPropertyDescriptors(exports));
        if (!registered) registered = exports;
        iterators.push(it);
      },
    },
    collieDeliveryReceipts: { line: () => "", detail: () => {} },
    document: doc,
    window: win,
    crypto: { getRandomValues: (arr) => arr.fill(tabSeed) },
    setTimeout: fakeSetTimeout,
    clearTimeout: fakeClearTimeout,
    queueMicrotask,
    AbortSignal: { timeout: () => undefined },
    Date,
    location: { hash: "" },
  };
  vm.runInNewContext(srcComposer, ctx);
  vm.runInNewContext(srcTyping, ctx);
  for (const it of iterators) it.next();
  return { registered, els, apiCalls, timers, doc, win, shared, composers };
}

test("typing before any recent Web send emits zero /api/super/typing calls", () => {
  const { els, apiCalls } = loadMainChatComposer();
  els["#super-input"].value = "hello world";
  els["#super-input"].dispatch("input");
  assert.equal(apiCalls.filter((c) => c.url === "/api/super/typing").length, 0);
});

test("typing after Web send pulses active and idle timer sends stop", async () => {
  const { registered, els, apiCalls, timers } = loadMainChatComposer();
  await registered.sendSuper("first message", null, "first message");

  els["#super-input"].value = "second message";
  els["#super-input"].dispatch("input");

  const typingCalls = () => apiCalls.filter((c) => c.url === "/api/super/typing");
  assert.equal(typingCalls().length, 1);
  const tabId = typingCalls()[0].body.tab_id;
  assert.ok(tabId && typeof tabId === "string");
  assert.deepEqual({ ...typingCalls()[0].body }, { tab_id: tabId, active: true });

  // Rapid subsequent keystroke within 1100ms is throttled.
  els["#super-input"].value = "second message more";
  els["#super-input"].dispatch("input");
  assert.equal(typingCalls().length, 1);

  // Firing the idle timer sends active: false with keepalive.
  const activeIdleTimer = timers.findLast((t) => !t.cleared && t.ms === 1050);
  assert.ok(activeIdleTimer, "expected 1050ms idle stop timer");
  activeIdleTimer.fn();
  assert.equal(typingCalls().length, 2);
  assert.deepEqual({ ...typingCalls()[1].body }, { tab_id: tabId, active: false });
  assert.equal(typingCalls()[1].keepalive, true);
});

test("option pick sends pick:true and answer:true without opening typing coalesce window", async () => {
  const { registered, els, apiCalls } = loadMainChatComposer();
  await registered.sendSuper("Option A", { entry: "e9", who: "Collie", text: "Choose?" }, "Option A", null, { answer: true, pick: true });

  const sayCall = apiCalls.find((c) => c.url === "/api/super/say");
  assert.ok(sayCall);
  assert.equal(sayCall.body.pick, true);
  assert.equal(sayCall.body.answer, true);

  els["#super-input"].value = "unrelated next note";
  els["#super-input"].dispatch("input");
  assert.equal(apiCalls.filter((c) => c.url === "/api/super/typing").length, 0);
});

test("submitting a message with an in-flight upload keeps upload heartbeat alive until upload finishes or aborts", async () => {
  const { registered, els, apiCalls, timers } = loadMainChatComposer();
  await registered.sendSuper("first message", null, "first message");

  // Simulate an in-flight upload still tracked in _activeFiles after owner.files is cleared on submit.
  const inflight = { name: "shot.png", path: "", err: "" };
  els["#super-composer"]._activeFiles = () => [inflight];

  let resolveUpload;
  const ready = new Promise((resolve) => { resolveUpload = resolve; });
  const sendPromise = registered.sendSuper("with image", null, ready);

  const typingCalls = () => apiCalls.filter((c) => c.url === "/api/super/typing");
  assert.equal(typingCalls().length, 1);
  const tabId = typingCalls()[0].body.tab_id;
  assert.ok(tabId);
  assert.deepEqual({ ...typingCalls()[0].body }, { tab_id: tabId, active: true, uploading: true });

  const uploadTimer = timers.findLast((t) => !t.cleared && t.ms === 1150);
  assert.ok(uploadTimer, "expected 1150ms upload heartbeat timer to stay active while ready is pending");

  // Finish upload -> /api/super/say posts and clears the upload timer.
  inflight.path = "/uploads/shot.png";
  els["#super-composer"]._activeFiles = () => [];
  resolveUpload("with image\n\n附件：\n/uploads/shot.png");
  await sendPromise;

  assert.equal(uploadTimer.cleared, true, "upload timer should clear once submission runs");
  assert.equal(apiCalls.filter((c) => c.url === "/api/super/say").length, 2);

  // Abort path: if upload rejects, typing heartbeat sends active: false so Hub dispatches immediately.
  let rejectUpload;
  const failingReady = new Promise((_, reject) => { rejectUpload = reject; });
  const failFile = { name: "bad.png", path: "", err: "" };
  els["#super-composer"]._activeFiles = () => [failFile];
  const failPromise = registered.sendSuper("failing image", null, failingReady);
  assert.equal(typingCalls().length, 2);
  assert.deepEqual({ ...typingCalls()[1].body }, { tab_id: tabId, active: true, uploading: true });

  failFile.err = "upload failed";
  els["#super-composer"]._activeFiles = () => [];
  rejectUpload(new Error("upload failed"));
  await assert.rejects(failPromise, /upload failed/);
  assert.equal(typingCalls().length, 3);
  assert.deepEqual({ ...typingCalls()[2].body }, { tab_id: tabId, active: false });
});

test("plain-text send with Promise ready emits zero uploading heartbeats", async () => {
  const { registered, els, apiCalls } = loadMainChatComposer();
  await registered.sendSuper("first text", null, Promise.resolve("first text"));
  els["#super-composer"]._activeFiles = () => [];
  await registered.sendSuper("second text", null, Promise.resolve("second text"));
  assert.equal(apiCalls.filter((c) => c.url === "/api/super/typing").length, 0);
});

test("concurrent option pick does not cancel an active upload heartbeat timer", async () => {
  const { registered, els, apiCalls, timers } = loadMainChatComposer();
  await registered.sendSuper("first message", null, "first message");

  const inflight = { name: "diagram.png", path: "", err: "" };
  els["#super-composer"]._activeFiles = () => [inflight];

  let resolveUpload;
  const ready = new Promise((resolve) => { resolveUpload = resolve; });
  const uploadSend = registered.sendSuper("with diagram", null, ready);

  const activeUploadTimers = () => timers.filter((t) => !t.cleared && t.ms === 1150);
  assert.equal(activeUploadTimers().length, 1);

  // User clicks an option button while the image upload is still pending.
  await registered.sendSuper("Option B", { entry: "e9", who: "Collie", text: "Choose?" }, "Option B", null, { answer: true, pick: true });

  assert.equal(activeUploadTimers().length, 1, "option pick must not cancel active upload heartbeat timer");
  const pickCall = apiCalls.find((c) => c.url === "/api/super/say" && c.body.pick === true);
  assert.ok(pickCall);

  inflight.path = "/uploads/diagram.png";
  els["#super-composer"]._activeFiles = () => [];
  resolveUpload("with diagram\n\n附件：\n/uploads/diagram.png");
  await uploadSend;
});

test("separate browser tabs scope typing and say requests with distinct tab_ids", async () => {
  const tabA = loadMainChatComposer({ tabSeed: 0xaa });
  const tabB = loadMainChatComposer({ tabSeed: 0xbb });

  await tabA.registered.sendSuper("from A", null, "from A");
  await tabB.registered.sendSuper("from B", null, "from B");

  const sayA = tabA.apiCalls.find((c) => c.url === "/api/super/say");
  const sayB = tabB.apiCalls.find((c) => c.url === "/api/super/say");
  assert.ok(sayA.body.tab_id && sayB.body.tab_id);
  assert.notEqual(sayA.body.tab_id, sayB.body.tab_id);

  // Tab A uploads; Tab B types and hides page. Each tab only tags its own tab_id.
  const uploadA = { name: "a.png", path: "", err: "" };
  tabA.els["#super-composer"]._activeFiles = () => [uploadA];
  let resolveA;
  const sendA = tabA.registered.sendSuper("img A", null, new Promise((r) => { resolveA = r; }));

  tabB.els["#super-input"].value = "note B";
  tabB.els["#super-input"].dispatch("input");
  tabB.doc.hidden = true;
  tabB.doc.dispatch("visibilitychange");

  const typingA = tabA.apiCalls.filter((c) => c.url === "/api/super/typing");
  const typingB = tabB.apiCalls.filter((c) => c.url === "/api/super/typing");
  assert.deepEqual({ ...typingA[0].body }, { tab_id: sayA.body.tab_id, active: true, uploading: true });
  assert.deepEqual({ ...typingB[0].body }, { tab_id: sayB.body.tab_id, active: true });
  assert.deepEqual({ ...typingB[1].body }, { tab_id: sayB.body.tab_id, active: false });

  // Submitting another text on Tab A while uploadA is still active tags /api/super/say with uploading: true.
  await tabA.registered.sendSuper("quick note on A", null, "quick note on A");
  const quickSayA = tabA.apiCalls.filter((c) => c.url === "/api/super/say")[1];
  assert.equal(quickSayA.body.tab_id, sayA.body.tab_id);
  assert.equal(quickSayA.body.uploading, true);

  uploadA.path = "/uploads/a.png";
  tabA.els["#super-composer"]._activeFiles = () => [];
  resolveA("img A\n\n附件：\n/uploads/a.png");
  await sendA;
});

test("main chat files go to the Router's computer; the picked dispatch computer still goes to the hub", async () => {
  const { els, apiCalls, shared, composers } = loadMainChatComposer();
  shared.target = { machine: "worker-box" };
  shared.targetNow = () => ({ machine: "worker-box", kind: "claude", alias: "" });
  shared.sup.router = { machine: "router-box" };
  shared.drawReply = () => {};
  const main = composers.find((c) => c.form === els["#super-composer"]);
  assert.equal(main.machine(), "router-box");
  shared.sup.router = { machine: "" };
  assert.equal(main.machine(), "");
  await main.send("看图\n\n附件：\n/r/.collie/uploads/20261215/abcdef-a.png", Promise.resolve("看图\n\n附件：\n/r/.collie/uploads/20261215/abcdef-a.png"), { machine: "router-box" }, true, false, "看图");
  assert.equal(apiCalls.find((c) => c.url === "/api/super/say").body.machine, "worker-box");
});
