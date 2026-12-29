import { readAppFiles } from "./app-source.cjs";
import assert from "node:assert/strict";
import { test } from "node:test";
import vm from "node:vm";

const source = readAppFiles().find(({ name }) => name === "app-external-session-view.js").source;

async function fixture(previous = []) {
  const events = new Map(), reveals = [];
  const thread = { messages: previous, querySelector: () => thread.messages.length };
  const stream = { addEventListener: (name, fn) => events.set(name, fn) };
  const shared = {
    $: (selector) => selector === "#x-thread" ? thread : { addEventListener() {}, _selectDraft() {} },
    closeExt() { shared.extStream = null; },
    view: "ext", ext: [{ id: "cc-test", machine: "node" }],
    resetEarlier: () => (thread._earlier = {}), primeThread() {}, renderExtHead() {}, loadExternal() {},
    openES: () => stream, keepThread() {}, sameMessages: (_, msgs) => msgs, withSending: (_, msgs) => msgs, extWorking() {},
    drawThread: (msgs) => { thread.messages = Array.from(msgs); },
    revealExternalResultInThread: (id) => { reveals.push([id, Array.from(thread.messages)]); },
    threadLoadError: (el, ev) => { el.innerHTML = JSON.parse(ev.data).error; },
    applyPatch: (_, patch) => patch.msgs,
  };
  vm.runInNewContext(source, { duomuApp: { register(fn) {
    const module = fn(shared);
    Object.defineProperties(shared, Object.getOwnPropertyDescriptors(module.next().value));
    module.next();
  } } });
  await shared.openExt("cc-test");
  return {
    thread, stream, shared, reveals,
    emit: (name, data) => events.get(name)({ data: JSON.stringify(data) }),
  };
}

test("an external transcript read error keeps the same stream and its displayed messages", async () => {
  const f = await fixture(["cached"]);
  f.emit("meta", { structured: false });
  f.emit("load-error", { error: "read failed", retrying: true });
  assert.equal(f.shared.extStream, f.stream);
  assert.equal(f.thread.innerHTML, undefined);
  assert.deepEqual(f.thread.messages, ["cached"]);
  f.emit("meta", { structured: true });
  f.emit("patch", { msgs: ["recovered"] });
  assert.deepEqual(f.thread.messages, ["recovered"]);
});

test("an external transcript can recover from an empty state and still close on gone", async () => {
  const f = await fixture();
  f.emit("meta", { structured: false });
  assert.match(f.thread.innerHTML, /还没有找到/);
  f.emit("load-error", { error: "read failed", retrying: true });
  assert.equal(f.thread.innerHTML, "read failed");
  f.emit("patch", { msgs: ["recovered"] });
  assert.deepEqual(f.thread.messages, ["recovered"]);
  f.emit("gone", {});
  assert.equal(f.shared.extStream, null);
});

test("a terminal read error closes the stream but preserves cached messages", async () => {
  const f = await fixture(["cached"]);
  f.emit("load-error", { error: "read failed", retrying: false });
  assert.equal(f.shared.extStream, null);
  assert.deepEqual(f.thread.messages, ["cached"]);
  const empty = await fixture();
  empty.emit("load-error", { error: "read failed", retrying: false });
  assert.equal(empty.shared.extStream, null);
  assert.equal(empty.thread.innerHTML, "read failed");
});

test("a pending result reveal is attempted after each live transcript render", async () => {
  const f = await fixture(["cached"]);
  assert.deepEqual(f.reveals, [], "cached content does not consume the live result target");
  f.emit("patch", { msgs: ["working"] });
  assert.deepEqual(f.reveals, [["cc-test", ["working"]]]);
  f.emit("patch", { msgs: ["working", "conclusion"], source_updated: "2026-12-10T10:00:02Z" });
  assert.deepEqual(f.reveals.at(-1), ["cc-test", ["working", "conclusion"]]);
  assert.equal(f.thread._sourceUpdated, "2026-12-10T10:00:02Z");
});

test("a legacy messages event preserves messages and any source version", async () => {
  const f = await fixture();
  f.emit("messages", { msgs: ["legacy"], source_updated: "2026-12-10T10:00:03Z" });
  assert.deepEqual(f.thread.messages, ["legacy"]);
  assert.equal(f.thread._sourceUpdated, "2026-12-10T10:00:03Z");
});
