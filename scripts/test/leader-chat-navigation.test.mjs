import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const source = readFileSync(new URL("../../web/app-navigation.js", import.meta.url), "utf8");
function section(start, end) {
  const from = source.indexOf(start);
  const to = source.indexOf(end, from);
  assert.ok(from >= 0 && to > from, `missing navigation section ${start}`);
  return source.slice(from, to)
    .replace(/\(0, shared\.([$\w]+)\)/g, "$1")
    .replace(/\bshared\.([$\w]+)/g, "$1");
}

function fixture(leaderChat) {
  const entries = [{ collieIdx: 0 }, { collieIdx: 1, ...(leaderChat ? { leaderChat: true } : {}) }];
  const navTrail = new Map([[0, "#/collie"], [1, "#/collie?entry=e1"]]);
  const counts = { push: 0, replace: 0, route: 0 };
  const env = {
    navCur: 1,
    navHash: "#/collie?entry=e1",
    navTrail,
    location: { hash: "#/collie?entry=e1" },
    normHash: (hash) => hash,
    discardForwardFiles() {},
    syncFileSwipeState() {},
    overlayHistory: () => [],
    hdrStatus: {},
    inboxOpen: () => false,
    inboxLark: { opts: () => ({}) },
    deliveryLayer: null,
    $: () => ({ classList: { contains: () => false } }),
    route() { counts.route++; },
    history: {
      get state() { return entries[env.navCur]; },
      pushState(state, _unused, hash) {
        counts.push++;
        env.location.hash = hash;
        entries.splice(env.navCur, entries.length, state);
      },
      replaceState(state, _unused, hash) {
        counts.replace++;
        if (hash !== undefined) env.location.hash = hash;
        entries[env.navCur] = state;
      },
      back() { env.navCur--; },
    },
  };
  vm.createContext(env);
  vm.runInContext(section("  function replaceHash(", "  function prevHistoryHash("), env);
  vm.runInContext(section("  function layerStep(", "  function goBack("), env);
  return { env, entries, counts };
}

test("Leader conversation previews replace one entry and preserve their layer indices", () => {
  const { env, entries, counts } = fixture(true);
  const file = { path: "notes/a.md", start: 2 };
  env.layerStep({ file });
  assert.equal(file.start, 1);
  env.layerStep({ run: "e2", runStart: 2 });
  assert.equal(env.history.state.runStart, 1);
  env.layerStep({ reader: { kind: "topic", name: "release" }, readerStart: 2 });
  assert.equal(env.history.state.readerStart, 1);
  env.layerStep({ delivery: { path: "tasks/a.md", start: 2 } });
  assert.equal(env.navCur, 1);
  assert.equal(entries.length, 2);
  assert.equal(counts.push, 0);
  assert.equal(counts.replace, 4);
  assert.equal(env.history.state.delivery.start, 1);
  assert.equal(env.history.state.leaderChat, true);
  env.history.back();
  assert.equal(env.navCur, 0);
});

test("ordinary conversations keep one history entry per preview", () => {
  const { env, entries, counts } = fixture(false);
  env.layerStep({ file: { path: "notes/a.md", start: 2 } });
  env.layerStep({ run: "e2", runStart: 3 });
  assert.equal(env.navCur, 3);
  assert.equal(entries.length, 4);
  assert.equal(counts.push, 2);
  assert.equal(counts.replace, 0);
  assert.equal(env.history.state.leaderChat, undefined);
});

test("only Leader conversations turn programmatic hash navigation into replacement", () => {
  const leader = fixture(true);
  leader.env.followHash("#/p/w1%3Ap1");
  assert.equal(leader.entries.length, 2);
  assert.equal(leader.counts.route, 1);
  assert.equal(leader.env.history.state.leaderChat, true);
  assert.equal(leader.env.location.hash, "#/p/w1%3Ap1");

  const ordinary = fixture(false);
  ordinary.env.followHash("#/p/w1%3Ap1");
  assert.equal(ordinary.entries.length, 2);
  assert.equal(ordinary.counts.route, 0);
  assert.equal(ordinary.counts.replace, 0);
  assert.equal(ordinary.env.location.hash, "#/p/w1%3Ap1");
});
