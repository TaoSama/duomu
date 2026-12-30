// How unsaved fallback edits are replayed onto what another device saved.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const ctx = { window: {}, console };
vm.runInNewContext(readFileSync(new URL("../../web/ext-small-model-failover.js", import.meta.url), "utf8"), ctx);
const { replay, readPolicy } = ctx.window.duomuSmallModelFailover;
const plain = (value) => JSON.parse(JSON.stringify(value));
const slot = (id, extra) => ({ id, enabled: true, provider_id: "p", model: "m-" + id, ...extra });
const policy = (chain, extra) => readPolicy({ version: 3, enabled: true, base_cooldown_minutes: 15, auto_restore: true, chain, ...extra });
const ids = (p) => plain(p.chain.map((s) => s.id));
const base = policy([slot("a"), slot("b")]);

test("a policy without a chain or auto_restore reads like the hub's defaults", () => {
  assert.deepEqual(plain(readPolicy({ enabled: true })), { version: 0, enabled: true, base_cooldown_minutes: 15, auto_restore: true, chain: [] });
});

test("settings edited here win, all others stay the other device's", () => {
  const out = replay(base, policy(base.chain, { enabled: false }), policy([slot("a", { model: "theirs" }), slot("b")], { version: 9, base_cooldown_minutes: 60 }));
  assert.deepEqual([out.version, out.enabled, out.base_cooldown_minutes, out.chain[0].model], [9, false, 60, "theirs"]);
});

test("one field of a slot does not take the other device's fields back", () => {
  const out = replay(base, policy([slot("a", { enabled: false }), slot("b")]), policy([slot("a", { model: "theirs" }), slot("b")]));
  assert.deepEqual(plain(out.chain[0]), slot("a", { enabled: false, model: "theirs" }));
});

test("removals and additions of both devices are kept", () => {
  assert.deepEqual(ids(replay(base, policy([slot("b"), slot("mine")]), policy([slot("a"), slot("b"), slot("theirs")]))), ["b", "theirs", "mine"]);
  assert.deepEqual(ids(replay(base, policy([slot("a"), slot("b"), slot("c")]), policy([slot("b")]))), ["b", "c"]);
});

test("the same target added on both devices is added once", () => {
  const out = replay(base, policy([...base.chain, slot("mine", { model: "same" })]), policy([...base.chain, slot("theirs", { model: "same" })]));
  assert.deepEqual(ids(out), ["a", "b", "theirs"]);
});

test("an edited slot survives being removed elsewhere, an untouched one does not", () => {
  assert.deepEqual(ids(replay(base, policy([slot("a", { model: "new" }), slot("b")]), policy([]))), ["a"]);
});

test("a new order is applied, and otherwise the other device's order stays", () => {
  assert.deepEqual(ids(replay(base, policy([slot("b"), slot("a")]), policy([slot("a"), slot("b"), slot("theirs")]))), ["b", "a", "theirs"]);
  assert.deepEqual(ids(replay(base, policy(base.chain, { enabled: false }), policy([slot("b"), slot("a")]))), ["b", "a"]);
});
