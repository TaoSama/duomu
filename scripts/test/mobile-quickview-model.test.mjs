import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

let factory;
const context = {
  collieApp: { register: (fn) => { factory = fn; } },
};
vm.createContext(context);
vm.runInContext(readFileSync(new URL("../../web/app-mobile-quickview-model.js", import.meta.url), "utf8"), context);
const shared = {};
const generator = factory(shared);
Object.defineProperties(shared, Object.getOwnPropertyDescriptors(generator.next().value));
generator.next();
const { pendingPreview, taskPreview } = shared.quickviewModel;

test("pending preview reserves one first-screen slot for replies", () => {
  const items = [
    { key: "c1", kind: "confirm" }, { key: "c2", kind: "confirm" },
    { key: "c3", kind: "confirm" }, { key: "c4", kind: "confirm" },
    { key: "r1", kind: "reply" },
  ];
  assert.deepEqual([...pendingPreview(items).map((item) => item.key)], ["c1", "r1"]);
  assert.deepEqual([...pendingPreview(items, true).map((item) => item.key)], items.map((item) => item.key));
  assert.deepEqual([...pendingPreview(items.slice(0, 2)).map((item) => item.key)], ["c1", "c2"]);
});

test("pending preview fills both slots without duplicates when a category is absent", () => {
  const confirms = [{ key: "c1" }, { key: "c2" }, { key: "c3" }];
  assert.deepEqual([...pendingPreview(confirms).map((item) => item.key)], ["c1", "c2"]);
  const replies = [{ key: "r1", kind: "reply" }, { key: "r2", kind: "reply" }];
  assert.deepEqual([...pendingPreview(replies).map((item) => item.key)], ["r1", "r2"]);
});

test("task preview keeps two active tasks and one recent completion", () => {
  const tasks = [
    { key: "work", state: "work" }, { key: "wait", state: "wait" },
    { key: "ship", state: "ship" }, { key: "extra", state: "work" },
  ];
  const done = [{ key: "done1" }, { key: "done2" }];
  const shown = taskPreview(tasks, done);
  assert.deepEqual([...shown.tasks.map((item) => item.key)], ["work", "wait"]);
  assert.deepEqual([...shown.done.map((item) => item.key)], ["done1"]);
  assert.equal(shown.hidden, 3);
  const expanded = taskPreview(tasks, done, true);
  assert.equal(expanded.tasks, tasks);
  assert.equal(expanded.done, done);
  assert.equal(expanded.hidden, 0);
});

test("task preview falls back to original order when preferred states are absent", () => {
  const tasks = [{ key: "one", state: "ship" }, { key: "two", state: "ship" }, { key: "three", state: "work" }];
  const shown = taskPreview(tasks, []);
  assert.deepEqual([...shown.tasks.map((item) => item.key)], ["one", "three"]);
  assert.equal(shown.hidden, 1);
});
