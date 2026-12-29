import { readAppFiles } from "./app-source.cjs";
import assert from "node:assert/strict";
import { test } from "node:test";
import vm from "node:vm";

const source = readAppFiles().find(({ name }) => name === "app-external-session-view.js").source;

// Mirrors the real threadMsgs: earlier pages followed by the current snapshot.
const threadMsgs = (el) => (el._older || []).concat(el._msgs || []);

// Arrays produced inside the vm context have a cross-realm prototype, so compare
// primitive contents instead of using deepStrictEqual's prototype check.
const sameStrings = (actual, expected) => {
  assert.equal(actual.length, expected.length);
  assert.ok(actual.every((v, i) => v === expected[i]));
};

async function fixture() {
  const events = new Map();
  let selectionActive = false;
  const thread = {
    _msgs: ["old-1", "old-2"], _older: null, messages: ["old-1", "old-2"],
    querySelector: () => thread.messages.length,
  };
  const stream = { addEventListener: (name, fn) => events.set(name, fn) };
  const shared = {
    $: (selector) => selector === "#x-thread" ? thread : { addEventListener() {}, _selectDraft() {} },
    closeExt() { shared.extStream = null; },
    view: "ext", ext: [{ id: "cc-test", machine: "node" }],
    resetEarlier: (el) => { el._older = null; el._earlier = {}; return el._earlier; },
    primeThread() {}, renderExtHead() {}, loadExternal() {},
    openES: () => stream, keepThread() {}, sameMessages: (_, msgs) => msgs, withSending: (_, msgs) => msgs, extWorking() {},
    threadMsgs,
    // Simulate the drawThread selection gate: while selecting, skip the DOM write.
    drawThread: (msgs) => {
      if (selectionActive) { thread._deferredThreadDraw = true; return; }
      thread._deferredThreadDraw = false;
      thread.messages = Array.from(msgs);
    },
    revealExternalResultInThread() {}, threadLoadError() {}, applyPatch: (_, patch) => patch.msgs,
  };
  vm.runInNewContext(source, { duomuApp: { register(fn) {
    const module = fn(shared);
    Object.defineProperties(shared, Object.getOwnPropertyDescriptors(module.next().value));
    module.next();
  } } });
  await shared.openExt("cc-test");
  return {
    thread,
    setSelection(v) { selectionActive = v; },
    emit: (name, data) => events.get(name)({ data: JSON.stringify(data) }),
  };
}

test("an older full snapshot arriving during a selection renders after the selection ends", async () => {
  const f = await fixture();
  assert.deepEqual(f.thread.messages, ["old-1", "old-2"]);

  // Start a selection; drawThread now defers and the displayed DOM must not change.
  f.setSelection(true);
  const snapshot = ["new-1", "new-2", "new-3"];
  f.emit("messages", snapshot);
  assert.equal(f.thread._deferredThreadDraw, true);
  sameStrings(f.thread.messages, ["old-1", "old-2"]);
  // The snapshot is stored up front so the later redraw cannot read a null list.
  sameStrings(f.thread._msgs, snapshot);

  // Selection ends: the quote module flushes the deferred redraw via _redraw().
  f.setSelection(false);
  f.thread._deferredThreadDraw = false;
  f.thread._redraw();
  sameStrings(f.thread.messages, snapshot);
});
