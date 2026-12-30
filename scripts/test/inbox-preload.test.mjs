// What the inbox list reads ahead, when, and what stops it.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const source = readFileSync(new URL("../../web/app-inbox-preload.js", import.meta.url), "utf8");
const tick = () => new Promise((resolve) => setImmediate(resolve));

// Twelve rows of 100px in a 600px list: six are in view.
function fixture(convs = Array.from({ length: 12 }, (_, i) => ({ id: "c" + i, ext: "larkx", on: true, last_at: "1", preview: "p" }))) {
  const reads = [], timers = new Set(), listeners = {};
  let now = 1_000_000;
  let top = 0;
  const row = (c, i) => ({ dataset: { conv: c.id }, getBoundingClientRect: () => ({ top: i * 100 - top, bottom: i * 100 + 100 - top, height: 100 }) });
  const list = { classList: { contains: () => true }, getBoundingClientRect: () => ({ top: 0, bottom: 600 }), querySelectorAll: () => convs.map(row) };
  const document = { hidden: false, addEventListener: (type, fn) => { listeners[type] = fn; } };
  const navigator = {};
  // Reading ahead may use these and nothing else: a write or a read mark would throw.
  const shared = {
    open: true, github: false, reading: false, inboxCur: "", autoData: { inbox: { convs } }, inboxDetails: new Map(),
    inboxOpen: () => shared.open, inboxOneColumn: () => shared.oneColumn, inboxConvReading: () => shared.reading, oneColumn: true, showGitHubInbox: () => shared.github, $: () => list,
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
    slide(to) { top = to; listeners.scroll({ target: list }); },
    rest: () => fire(300),
    expire: () => fire(16_000),
    wait: (ms) => { now += ms; },
    async landAll() { for (let i = 0; i < reads.length; i++) { reads[i].land(); await tick(); } },
  };
}

test("the first rows in view and unread ones are read, one at a time, eight at most", async () => {
  const f = fixture();
  for (const i of [1, 5, 7, 8, 9, 10, 11]) f.convs[i].unread = 1;
  f.convs[7].muted = true;
  f.look();
  assert.deepEqual(f.ids(), ["c0"]);
  await f.landAll();
  assert.deepEqual(f.ids(), ["c0", "c1", "c2", "c3", "c5", "c8", "c9", "c10"]);
});

test("a kept conversation is read again only when the list moved on, and not every time", async () => {
  const f = fixture([{ id: "c0", on: true, last_at: "1", preview: "p" }]);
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
  const f = fixture([{ id: "d", kind: "doc", on: true, unread: 1 }]);
  f.look();
  assert.deepEqual(f.ids(), []);
});

test("leaving the list stops everything, and nothing starts off the list", async () => {
  const f = fixture();
  f.look();
  f.shared.inboxPreload.stop();
  assert.ok(f.reads.every((r) => r.signal.aborted));
  await tick();
  assert.equal(f.reads.length, 1);
  for (const away of [() => { f.shared.open = false; }, () => { f.shared.open = true; f.shared.inboxCur = "c9"; },
    () => { f.shared.inboxCur = ""; f.shared.github = true; }, () => { f.shared.github = false; f.document.hidden = true; }]) {
    away();
    f.look();
    assert.equal(f.reads.length, 1);
  }
  f.document.hidden = false;
  f.look();
  assert.deepEqual(f.ids().slice(1), ["c0"], "an aborted read may start over");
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
    assert.equal(count, 1, "the queue is dropped");
    f.wait(31_000);
    f.look();
    assert.ok(f.reads.length > count);
  }
});

test("data saver turns reading ahead off", () => {
  const f = fixture();
  f.navigator.connection = { saveData: true };
  f.look();
  assert.deepEqual(f.ids(), []);
});

test("a chat Duomu does not handle is read ahead only while its row is in view, and only a Feishu one", async () => {
  const f = fixture();
  for (const i of [0, 2, 3, 8]) f.convs[i].on = false;
  f.convs[3].ext = "wechat";
  f.convs[8].unread = 1;
  f.look();
  await f.landAll();
  assert.deepEqual(f.ids(), ["c0", "c1", "c2"]);
});

test("sliding on stops what is waiting and gives up the rows that left, not those still in view", async () => {
  const f = fixture();
  for (const c of f.convs) c.on = false;
  f.look();
  assert.deepEqual(f.ids(), ["c0"]);
  f.slide(50);
  assert.equal(f.reads[0].signal.aborted, false, "half of it still shows");
  f.slide(150);
  assert.equal(f.reads[0].signal.aborted, true);
  await tick();
  assert.equal(f.reads.length, 1, "nothing starts while it moves");
  f.rest();
  assert.deepEqual(f.ids().slice(1), ["c1"]);
  f.slide(700);
  assert.equal(f.reads[1].signal.aborted, true);
  await tick();
  f.rest();
  assert.deepEqual(f.ids().slice(2), ["c7"]);
});

test("while an opened conversation is being read nothing is read ahead, and what waited does not start", async () => {
  const f = fixture();
  Object.assign(f.shared, { oneColumn: false, inboxCur: "c9", reading: true });
  f.look();
  assert.equal(f.reads.length, 0);
  f.shared.reading = false;
  f.look();
  assert.equal(f.reads.length, 1);
  f.shared.reading = true;
  f.reads[0].land();
  await tick();
  assert.equal(f.reads.length, 1);
});

test("a list that was read again cancels only a chat that is gone or was switched, or whose row left the screen", async () => {
  for (const on of [true, false]) {
    const f = fixture();
    for (const c of f.convs) c.on = on;
    f.look();
    for (let i = 0; i < 3; i++) { // new messages, here and in others
      f.convs[0].last_at = "new " + i;
      f.convs[9].last_at = "new " + i;
      f.shared.inboxPreload.recheck();
      f.look();
    }
    assert.deepEqual(f.reads.map((r) => [r.id, r.signal.aborted]), [["c0", false]]);
    f.convs[0].on = !on;
    f.shared.inboxPreload.recheck();
    assert.equal(f.reads[0].signal.aborted, true, "switched");
    f.look();
    await tick();
    const again = f.reads.at(-1);
    f.convs.shift();
    f.shared.inboxPreload.recheck();
    assert.equal(again.signal.aborted, true, "gone");
  }
  const f = fixture();
  for (const c of f.convs) c.on = false;
  f.look();
  f.convs.push(f.convs.shift());
  f.shared.inboxPreload.recheck();
  assert.equal(f.reads[0].signal.aborted, false);
  f.look();
  assert.equal(f.reads[0].signal.aborted, true, "its row moved off the screen");
});

test("what waited is chosen again from the new list, not sent from the old one", async () => {
  const f = fixture();
  for (const c of f.convs) c.on = false;
  f.look();
  assert.deepEqual(f.ids(), ["c0"]);
  f.convs.splice(0, 2); // c0 is gone, and c1, which waited, is hidden
  f.shared.inboxPreload.recheck();
  await tick();
  assert.deepEqual(f.ids(), ["c0"]);
  assert.equal(f.reads[0].signal.aborted, true);
  f.rest();
  assert.deepEqual(f.ids(), ["c0", "c2"]);
});

test("a finger on the list starts nothing and lets nothing new in line until it is up", async () => {
  const f = fixture();
  const inList = { target: { closest: () => ({}) } };
  f.look();
  f.listeners.pointerdown(inList);
  f.reads[0].land();
  await tick();
  f.look();
  assert.deepEqual(f.ids(), ["c0"]);
  assert.equal(f.reads[0].signal.aborted, false, "what is under way is on the line already");
  f.listeners.pointerup({});
  f.rest();
  assert.deepEqual(f.ids(), ["c0", "c1"]);
  // Elsewhere on the page it changes nothing, and a scroll taking over ends it.
  f.listeners.pointerdown({ target: { closest: () => null } });
  f.reads[1].land();
  await tick();
  assert.equal(f.reads.length, 3);
  f.listeners.pointerdown(inList);
  f.listeners.pointercancel({});
  f.reads[2].land();
  await tick();
  f.rest();
  assert.equal(f.reads.length, 4);
});
