import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import path from "node:path";
import vm from "node:vm";

const here = path.dirname(fileURLToPath(import.meta.url));
const source = readFileSync(path.resolve(here, "../../web/app-lark-artifact-inbox.js"), "utf8");

function harness(options = {}) {
  let register, locator, onVisibility;
  const reader = {
    applyExtensionState() {},
    configure(deps) { reader.deps = deps; onVisibility = deps.onVisibility; },
    setMessageLocator(fn) { locator = fn; },
    close() { reader.closeCalls = (reader.closeCalls || 0) + 1; },
  };
  const listeners = {};
  const context = vm.createContext({
    collieApp: { register(fn) { register = fn; } },
    window: {
      collieLarkReader: reader,
      addEventListener(type, fn) { listeners[type] = fn; },
    },
    document: { querySelector() { return options.node?.() || null; } },
    location: { hash: "#/auto" },
    CSS: { escape: String },
    requestAnimationFrame: (fn) => fn(),
  });
  vm.runInContext(source, context, { filename: "app-lark-artifact-inbox.js" });
  const shared = {
    autoData: {}, autoTab: "", inboxCur: "",
    inboxOlder: { next: "", error: "" },
    store: { set() {} },
    openAuto() { shared.openAutoCalls = (shared.openAutoCalls || 0) + 1; },
    async openInboxConv(conv) { shared.inboxCur = conv; },
    async loadInboxOlder() {},
  };
  Object.assign(shared, options.shared);
  const iterator = register(shared);
  iterator.next();
  iterator.next();
  return { shared, locator, listeners, reader, visibility: (visible, root) => onVisibility(visible, root) };
}

function messageNode(conv) {
  return { closest: () => ({ getAttribute: () => conv }) };
}

test("source locator opens the real conversation and returns its mounted message", async () => {
  const node = messageNode("larkx:chat");
  const h = harness({ node: () => node });
  const result = await h.locator("larkx:chat", "om1");
  assert.equal(result, node);
  assert.equal(h.shared.inboxCur, "larkx:chat");
  assert.equal(h.shared.openAutoCalls, 1);
});

test("source locator paginates older history until the message is mounted", async () => {
  const node = messageNode("larkx:chat");
  let mounted = false, loads = 0;
  const h = harness({
    node: () => mounted ? node : null,
    shared: {
      inboxOlder: { next: "older", error: "" },
      async loadInboxOlder() {
        loads++;
        mounted = true;
        h.shared.inboxOlder.next = "";
      },
    },
  });
  const result = await h.locator("larkx:chat", "om-old");
  assert.equal(result, node);
  assert.equal(loads, 1);
});

test("source locator stops cleanly when history cannot advance", async () => {
  let loads = 0;
  const h = harness({
    node: () => null,
    shared: {
      inboxOlder: { next: "stuck", error: "" },
      async loadInboxOlder() { loads++; },
    },
  });
  assert.equal(await h.locator("larkx:chat", "om-missing"), null);
  assert.equal(loads, 1);
});

test("source locator rejects a different extension without opening anything", async () => {
  const h = harness({ node: () => null });
  assert.equal(await h.locator("other:chat", "om1"), null);
  assert.equal(h.shared.inboxCur, "");
  assert.equal(h.shared.openAutoCalls, undefined);
});

test("reader API uses the shared hub client and forwards cancellation", async () => {
  const calls = [];
  const h = harness({ shared: { api: async (path, opts) => { calls.push({ path, opts }); return { ok: true }; } } });
  const signal = { aborted: false };
  assert.deepEqual(await h.reader.deps.api({ task: "t" }, { signal }), { ok: true });
  assert.equal(calls.length, 1);
  assert.equal(calls[0].path, "/api/super/lark-artifact/read");
  assert.equal(calls[0].opts.body.task, "t");
  assert.equal(calls[0].opts.signal, signal);
});

test("reader visibility owns one history layer and Back closes only the reader", () => {
  const tracked = [], untracked = [];
  const h = harness({
    shared: {
      trackOverlay(key, show, hide) { tracked.push({ key, show, hide }); },
      untrackOverlay(key) { untracked.push(key); },
    },
  });
  const root = { id: "lark-artifact-reader" };
  h.visibility(true, root);
  h.visibility(true, root);
  assert.equal(tracked.length, 1);
  assert.equal(tracked[0].key, root);
  assert.equal(tracked[0].show, null);

  // This is the same hide callback closeRouteOverlays invokes on history Back.
  tracked[0].hide();
  assert.equal(h.reader.closeCalls, 1);
  h.visibility(false, root);
  assert.deepEqual(untracked, [root]);
  h.visibility(false, root);
  assert.deepEqual(untracked, [root]);
});
