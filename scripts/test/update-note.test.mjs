import { readAppSource } from "./app-source.cjs";
import { tabShellStub } from "./tab-shell-stub.mjs";
import assert from "node:assert/strict";
import test from "node:test";
import vm from "node:vm";

const app = readAppSource();
const slice = (start, end) => app.slice(app.indexOf(start), app.indexOf(end, app.indexOf(start)));
const upgrade = slice("  const RELEASE = ", "  // 有新版 opens");
const pairing = slice("  let devSeq = ", "  function browserCode()");
const patches = slice("  let patchesOff = false;", "  function connectHub(h) {");
const events = slice("  function connect() {", '  document.addEventListener("visibilitychange"');
const latest = "v0.2.41", previous = "v0.2.40";

function fixture() {
  const nodes = new Map(), listeners = new Map(), requests = [];
  const node = (selector) => {
    if (!nodes.has(selector)) nodes.set(selector, {
      hidden: true, listeners: {},
      addEventListener(type, fn) { this.listeners[type] = fn; },
      setAttribute() {}, removeAttribute() {},
    });
    return nodes.get(selector);
  };
  let stream;
  const ctx = {
    $: node, esc: (value) => value, touchMQ: node("media"),
    document: node("document"), setTimeout: (fn) => fn(), clearTimeout() {}, setInterval() {},
    api(path) {
      assert.equal(path, "/api/devices");
      return new Promise((resolve) => requests.push(resolve));
    },
    machineList: (r) => [r.hub, ...r.devices],
    cmpVer: (a, b) => Number(a.split(".").at(-1)) - Number(b.split(".").at(-1)),
    EventSource: class {
      constructor() { stream = this; }
      addEventListener(type, fn) { listeners.set(type, fn); }
    },
    lifecycleChanged() {}, normPaneState: (s) => s, mergedState: () => ({}), forgetClosedThreads() {},
    taskAuthenticated: true, tabShell: tabShellStub(), refreshMobileQuickview() {},
    notifyTransitions() {}, renderSide() {}, drawBehindFile: (draw) => draw(), view: null, hostedPage: null, console,
  };
  vm.runInNewContext(upgrade + pairing + patches + events + "\nconnect();", ctx);
  const tick = () => new Promise((resolve) => setImmediate(resolve));
  return {
    badge: node("#update-note"), tip: node("#version-tip"), requests,
    open: () => stream.onopen(),
    state(version, online = true) {
      listeners.get("state")({ data: JSON.stringify({ machines: [{ id: "node", version, online }] }) });
    },
    hover: () => node(".foot-devices").listeners.pointerenter({ pointerType: "mouse" }),
    response: (version, online = true) => ({
      hub: { name: "Hub", online: true, version: latest },
      devices: [{ name: "Node", online, version }],
      latest,
    }),
    tick,
  };
}

test("an SSE version change clears the update note and refreshes the open tip", async () => {
  const f = fixture();
  f.open();
  f.state(previous);
  f.requests[0](f.response(previous));
  await f.tick();
  f.hover();
  assert.equal(f.badge.hidden, false);
  assert.match(f.tip.innerHTML, /有新版/);

  f.state(previous);
  assert.equal(f.requests.length, 1);
  f.state(latest);
  f.requests[1](f.response(latest));
  await f.tick();
  assert.equal(f.badge.hidden, true);
  assert.equal(f.badge.title, "");
  assert.match(f.tip.innerHTML, /已是最新/);
  assert.equal(f.tip.hidden, false);
});

test("hovering loads one snapshot for the note and tip when only a node needs an update", async () => {
  const f = fixture();
  f.hover();
  f.requests[0](f.response(previous));
  await f.tick();
  assert.equal(f.badge.hidden, false);
  assert.match(f.badge.title, /Node/);
  assert.equal(f.tip.hidden, false);
  assert.match(f.tip.innerHTML, /有新版/);
  assert.doesNotMatch(f.tip.innerHTML, /已是最新/);

  f.state(previous, false);
  f.requests[1](f.response(previous, false));
  await f.tick();
  assert.equal(f.badge.hidden, true);
  assert.match(f.tip.innerHTML, /已是最新/);
});

test("a response started before a machine version change cannot restore stale update status", async () => {
  const f = fixture();
  f.state(previous);
  f.hover();
  f.state(latest);
  f.requests[1](f.response(latest));
  await f.tick();
  f.requests[0](f.response(previous));
  await f.tick();
  assert.equal(f.badge.hidden, true);
  assert.match(f.tip.innerHTML, /已是最新/);
});
