// What the inbox list reads ahead, when, and what stops it.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const source = readFileSync(new URL("../../web/app-inbox-preload.js", import.meta.url), "utf8");
const tick = () => new Promise((resolve) => setImmediate(resolve));

// Twelve rows of 100px in a 600px list: six are in view.
function fixture(convs = Array.from({ length: 12 }, (_, i) => ({ id: "c" + i, last_at: "1", preview: "p" }))) {
  const reads = [], timers = new Set(), listeners = {};
  let now = 1_000_000;
  const row = (c, i) => ({ dataset: { conv: c.id }, getBoundingClientRect: () => ({ top: i * 100, bottom: i * 100 + 100, height: 100 }) });
  const list = { classList: { contains: () => true }, getBoundingClientRect: () => ({ top: 0, bottom: 600 }), querySelectorAll: () => convs.map(row) };
  const document = { hidden: false, addEventListener: (type, fn) => { listeners[type] = fn; } };
  const navigator = {};
  // Reading ahead may use these and nothing else: a write or a read mark would throw.
  const shared = {
    open: true, github: false, inboxCur: "", autoData: { inbox: { convs } }, inboxDetails: new Map(),
    inboxOpen: () => shared.open, inboxOneColumn: () => true, showGitHubInbox: () => shared.github, $: () => list,
    preloadInboxConv: (id, signal) => new Promise((resolve, reject) => {
      const read = { id, signal, reject, land() {
        shared.inboxDetails.set(id, { detail: { conv: { ...convs.find((c) => c.id === id) } } });
        resolve();
      } };
      signal.addEventListener("abort", () => reject(new Error("aborted")));
      reads.push(read);
    }),
  };
  const setTimer = (fn, ms) => { const t = { fn, ms }; timers.add(t); return t; };
  vm.runInNewContext(source, {
    document, navigator, innerHeight: 800, AbortController, console: { debug() {} }, Date: { now: () => now },
    setTimeout: setTimer, clearTimeout: (t) => timers.delete(t),
    duomuApp: { register(module) {
      const run = module(shared);
      Object.defineProperties(shared, Object.getOwnPropertyDescriptors(run.next().value));
      run.next();
    } },
  });
  const fire = (ms) => { for (const t of [...timers]) if (t.ms === ms) { timers.delete(t); t.fn(); } };
  return { shared, convs, reads, document, navigator, listeners,
    ids: () => reads.map((r) => r.id),
    look() { shared.inboxPreload.look(); fire(300); },
    expire: () => fire(10_000),
    wait: (ms) => { now += ms; },
    async landAll() { for (let i = 0; i < reads.length; i++) { reads[i].land(); await tick(); } },
    press: (id, extra = {}) => listeners.pointerdown({ button: 0, target: { closest: (s) => s.includes("[data-conv]") ? { dataset: { conv: id } } : extra.action ? {} : null } }),
  };
}

test("the first rows in view and unread ones are read, two at a time, eight at most", async () => {
  const f = fixture();
  for (const i of [1, 5, 7, 8, 9, 10, 11]) f.convs[i].unread = 1;
  f.convs[7].muted = true;
  f.look();
  assert.deepEqual(f.ids(), ["c0", "c1"]);
  await f.landAll();
  assert.deepEqual(f.ids(), ["c0", "c1", "c2", "c3", "c5", "c8", "c9", "c10"]);
});

test("a kept conversation is read again only when the list moved on, and not every time", async () => {
  const f = fixture([{ id: "c0", last_at: "1", preview: "p" }]);
  f.look();
  await f.landAll();
  f.wait(120_000);
  f.look();
  assert.equal(f.reads.length, 1, "nothing changed");
  f.convs[0].last_at = "2";
  f.look();
  assert.equal(f.reads.length, 2);
  f.reads[1].land();
  await tick();
  f.convs[0].last_at = "3";
  f.wait(30_000);
  f.look();
  assert.equal(f.reads.length, 2, "a busy chat waits a minute");
  f.wait(31_000);
  f.look();
  assert.equal(f.reads.length, 3);
});

test("documents are never read ahead: their request can mark them read", () => {
  const f = fixture([{ id: "d", kind: "doc", unread: 1 }]);
  f.look();
  f.press("d");
  assert.deepEqual(f.ids(), []);
});

test("leaving the list stops everything, and nothing starts off the list", async () => {
  const f = fixture();
  f.look();
  f.shared.inboxPreload.stop();
  assert.ok(f.reads.every((r) => r.signal.aborted));
  await tick();
  assert.equal(f.reads.length, 2);
  for (const away of [() => { f.shared.open = false; }, () => { f.shared.open = true; f.shared.inboxCur = "c9"; },
    () => { f.shared.inboxCur = ""; f.shared.github = true; }, () => { f.shared.github = false; f.document.hidden = true; }]) {
    away();
    f.look();
    f.press("c0");
    assert.equal(f.reads.length, 2);
  }
  f.document.hidden = false;
  f.look();
  assert.deepEqual(f.ids().slice(2), ["c0", "c1"], "an aborted read may start over");
  f.document.hidden = true;
  f.listeners.visibilitychange();
  assert.ok(f.reads.every((r) => r.signal.aborted));
});

test("a failed or endless read is given up quietly and pauses reading ahead", async () => {
  for (const end of [(f) => f.reads[0].reject(new Error("offline")), (f) => f.expire()]) {
    const f = fixture();
    f.look();
    end(f);
    await tick();
    const count = f.reads.length;
    f.look();
    assert.equal(f.reads.length, count);
    assert.equal(count, 2, "the queue is dropped");
    f.wait(31_000);
    f.look();
    assert.ok(f.reads.length > count);
  }
});

test("data saver turns reading ahead off but leaves the press", () => {
  const f = fixture();
  f.navigator.connection = { saveData: true };
  f.look();
  assert.deepEqual(f.ids(), []);
  f.press("c3");
  assert.deepEqual(f.ids(), ["c3"]);
});

test("a pressed row goes first, and opening it takes the read over and stops the rest", async () => {
  const f = fixture();
  f.look();
  f.press("c5");
  assert.deepEqual(f.ids(), ["c0", "c1", "c5"]);
  f.press("c4", { action: true });
  assert.equal(f.reads.length, 3, "a row's own buttons do not open it");
  const taken = f.shared.inboxPreload.take("c5");
  assert.ok(taken);
  assert.deepEqual(f.reads.map((r) => r.signal.aborted), [true, true, false]);
  f.reads[2].land();
  await taken;
  assert.ok(f.shared.inboxDetails.has("c5"));
  assert.equal(f.shared.inboxPreload.take("c5"), undefined);
  f.press("c5");
  assert.equal(f.reads.length, 3, "one already kept shows without another read");
});
