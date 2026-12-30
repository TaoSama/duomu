// What the inbox list reads ahead, when, and what stops it.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const source = readFileSync(new URL("../../web/app-inbox-preload.js", import.meta.url), "utf8");
const tick = () => new Promise((resolve) => setImmediate(resolve));

const answer = (relay) => ({ get: () => `hub;dur=9.00, connector;dur=${900 + relay}.00, extension;dur=900.00, relay;dur=${relay}.00` });

// Twelve rows of 100px in a 600px list: six are in view.
function fixture(convs = Array.from({ length: 12 }, (_, i) => ({ id: "c" + i, ext: "larkx", on: true, last_at: "1", preview: "p" })), height = 600) {
  const reads = [], timers = new Set(), listeners = {};
  let now = 1_000_000;
  let top = 0;
  const row = (c, i) => ({ dataset: { conv: c.id }, getBoundingClientRect: () => ({ top: i * 100 - top, bottom: i * 100 + 100 - top, height: 100 }) });
  const list = { classList: { contains: () => true }, getBoundingClientRect: () => ({ top: 0, bottom: height }), querySelectorAll: () => convs.map(row) };
  const document = { hidden: false, addEventListener: (type, fn) => { listeners[type] = fn; } };
  const navigator = {};
  // Reading ahead may use these and nothing else: a write or a read mark would throw.
  const shared = {
    open: true, github: false, reading: false, inboxCur: "", autoData: { inbox: { convs } }, inboxDetails: new Map(),
    inboxOpen: () => shared.open, inboxOneColumn: () => shared.oneColumn, inboxConvReading: () => shared.reading, oneColumn: true, showGitHubInbox: () => shared.github, $: () => list,
    preloadInboxConv: (id, signal, received) => new Promise((resolve, reject) => {
      const read = { id, signal, reject, land({ relay = 300, limited } = {}) {
        received(answer(relay));
        shared.inboxDetails.set(id, { detail: { conv: { ...convs.find((c) => c.id === id) } } });
        resolve(limited);
      } };
      signal.addEventListener("abort", () => reject(new Error("aborted")));
      reads.push(read);
    }),
  };
  const setTimer = (fn, ms) => { const t = { fn, ms }; timers.add(t); return t; };
  vm.runInNewContext(source, {
    document, navigator, innerHeight: 4000, AbortController, console: { debug() {} }, Date: { now: () => now },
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
    settle: () => fire(2000), // what was given up has ended over there
    wait: (ms) => { now += ms; },
    async landAll() { for (let i = 0; i < reads.length; i++) { reads[i].land(); await tick(); } },
  };
}

test("every row in view and unread ones below are read, two at a time, eight at most with those below", async () => {
  const f = fixture();
  for (const i of [1, 5, 7, 8, 9, 10, 11]) f.convs[i].unread = 1;
  f.convs[7].muted = true;
  f.look();
  assert.deepEqual(f.ids(), ["c0", "c1"]);
  f.reads[0].land();
  await tick();
  assert.deepEqual(f.ids(), ["c0", "c1", "c2"], "one ends, one starts");
  await f.landAll();
  assert.deepEqual(f.ids(), ["c0", "c1", "c2", "c3", "c4", "c5", "c8", "c9"]);
});

test("a tall screen has all its rows read, however many", async () => {
  const f = fixture(Array.from({ length: 30 }, (_, i) => ({ id: "c" + i, ext: "larkx", on: false, last_at: "1", preview: "p" })), 1400);
  f.look();
  await f.landAll();
  assert.equal(f.reads.length, 14);
});

test("an opening held up by the reads before it leaves one at a time", async () => {
  for (const [relay, behind, atOnce] of [[650, 2, 1], [undefined, 2, 1], [590, 2, 2], [650, 1, 2]]) {
    const f = fixture();
    f.look();
    f.reads[0].land({ relay: 300 }); // the line at its best
    await tick();
    if (behind === 1) f.shared.inboxPreload.stop("c1"); // opened itself: only c2 is before it
    else f.shared.inboxPreload.stop("c9");
    f.shared.inboxPreload.opened(relay && answer(relay));
    f.settle();
    const before = f.reads.length;
    f.look();
    assert.equal(f.reads.length - before, atOnce, `${relay} ms behind ${behind}`);
  }
});

test("a read given up still counts until it has ended over there", async () => {
  const f = fixture();
  for (const c of f.convs) c.on = false;
  f.look();
  f.slide(250);
  assert.ok(f.reads.every((r) => r.signal.aborted));
  await tick();
  f.rest();
  assert.equal(f.reads.length, 2, "two are on their way already");
  f.settle();
  assert.deepEqual(f.ids(), ["c0", "c1", "c2", "c3"]);
});

test("a limit set by Feishu stops reading ahead, for longer each time in a row", async () => {
  const f = fixture(Array.from({ length: 30 }, (_, i) => ({ id: "c" + i, ext: "larkx", on: false, last_at: "1", preview: "p" })), 3000);
  f.look();
  f.reads[0].land({ limited: true });
  f.reads[1].land({ limited: true });
  await tick();
  for (const ms of [30_000, 60_000, 120_000]) {
    const count = f.reads.length;
    f.wait(ms - 1000);
    f.look();
    assert.equal(f.reads.length, count, `still stopped before ${ms} ms`);
    f.wait(1001);
    f.look();
    assert.equal(f.reads.length, count + 2);
    f.reads.at(-1).land({ limited: true });
    f.reads.at(-2).reject(new Error("offline"));
    await tick();
  }
  f.wait(240_001);
  f.look();
  f.reads.at(-1).land();
  await tick();
  f.reads.at(-1).reject(new Error("offline"));
  await tick();
  f.wait(61_000); // a chat is not asked for again within a minute
  const count = f.reads.length;
  f.look();
  assert.ok(f.reads.length > count, "one that worked starts the count over");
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
  f.settle();
  assert.equal(f.reads.length, 2);
  for (const away of [() => { f.shared.open = false; }, () => { f.shared.open = true; f.shared.inboxCur = "c9"; },
    () => { f.shared.inboxCur = ""; f.shared.github = true; }, () => { f.shared.github = false; f.document.hidden = true; }]) {
    away();
    f.look();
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
    f.settle();
    const count = f.reads.length;
    f.look();
    assert.equal(f.reads.length, count);
    assert.equal(count, 2, "the queue is dropped");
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
  assert.deepEqual(f.ids(), ["c0", "c1", "c2", "c4", "c5"]);
});

test("sliding on stops what is waiting and gives up the rows that left, not those still in view", async () => {
  const f = fixture();
  for (const c of f.convs) c.on = false;
  f.look();
  assert.deepEqual(f.ids(), ["c0", "c1"]);
  f.slide(50);
  assert.equal(f.reads[0].signal.aborted, false, "half of it still shows");
  f.slide(150);
  assert.deepEqual(f.reads.map((r) => r.signal.aborted), [true, false]);
  await tick();
  f.settle();
  assert.equal(f.reads.length, 2, "nothing starts while it moves");
  f.rest();
  assert.deepEqual(f.ids().slice(2), ["c2"]);
  f.slide(700);
  assert.ok(f.reads.every((r) => r.signal.aborted));
  await tick();
  f.settle();
  f.rest();
  assert.deepEqual(f.ids().slice(3), ["c7", "c8"]);
});

test("while an opened conversation is being read nothing is read ahead, and what waited does not start", async () => {
  const f = fixture();
  Object.assign(f.shared, { oneColumn: false, inboxCur: "c9", reading: true });
  f.look();
  assert.equal(f.reads.length, 0);
  f.shared.reading = false;
  f.look();
  assert.equal(f.reads.length, 2);
  f.shared.reading = true;
  f.reads[0].land();
  await tick();
  assert.equal(f.reads.length, 2);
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
    assert.deepEqual(f.reads.map((r) => [r.id, r.signal.aborted]), [["c0", false], ["c1", false]]);
    f.convs[0].on = !on;
    f.shared.inboxPreload.recheck();
    assert.equal(f.reads[0].signal.aborted, true, "switched");
    f.look();
    await tick();
    f.settle();
    const again = f.reads.at(-1);
    assert.equal(again.id, "c0");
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
  assert.deepEqual(f.ids(), ["c0", "c1"]);
  f.convs.splice(0, 3); // c0 and c1 are gone, and c2, which waited, is hidden
  f.shared.inboxPreload.recheck();
  await tick();
  f.settle();
  assert.deepEqual(f.ids(), ["c0", "c1"]);
  assert.ok(f.reads.every((r) => r.signal.aborted));
  f.rest();
  assert.deepEqual(f.ids(), ["c0", "c1", "c3", "c4"]);
});

test("a finger on the list starts nothing and lets nothing new in line until it is up", async () => {
  const f = fixture();
  const inList = { target: { closest: () => ({}) } };
  f.look();
  f.listeners.pointerdown(inList);
  f.reads[0].land();
  await tick();
  f.look();
  assert.deepEqual(f.ids(), ["c0", "c1"]);
  assert.equal(f.reads[1].signal.aborted, false, "what is under way is on the line already");
  f.listeners.pointerup({});
  f.rest();
  assert.deepEqual(f.ids(), ["c0", "c1", "c2"]);
  // Elsewhere on the page it changes nothing, and a scroll taking over ends it.
  f.listeners.pointerdown({ target: { closest: () => null } });
  f.reads[1].land();
  await tick();
  assert.equal(f.reads.length, 4);
  f.listeners.pointerdown(inList);
  f.listeners.pointercancel({});
  f.reads[2].land();
  await tick();
  f.rest();
  assert.equal(f.reads.length, 5);
});
