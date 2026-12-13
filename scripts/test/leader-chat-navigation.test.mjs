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

test("Leader chat entries start without the source route's page layers", () => {
  const { env, counts } = fixture(true);
  Object.assign(env.history.state, {
    file: { path: "source.md" }, run: "e0", reader: { kind: "topic", name: "source" },
    delivery: { path: "source.md" }, overlays: [1], taskPanel: { layer: 1 },
  });
  env.pushHash("#/collie?entry=e2", { leaderChat: true, leaderChatHash: "#/collie?entry=e2" }, true);
  assert.equal(env.navCur, 2);
  assert.equal(counts.push, 1);
  for (const key of ["file", "run", "reader", "delivery", "overlays", "taskPanel"]) {
    assert.equal(env.history.state[key], undefined, `${key} must not leak into the Leader chat`);
  }
  assert.equal(env.history.state.colliePrev, "#/collie?entry=e1");
});

test("reopening the current Leader chat replaces it with clean state", () => {
  const { env, counts } = fixture(true);
  env.history.state.file = { path: "source.md" };
  env.history.state.colliePrev = "#/collie";
  env.replaceHash(env.location.hash, {
    colliePrev: "#/collie", leaderChat: true, leaderChatHash: env.location.hash,
  }, [], true);
  assert.equal(env.navCur, 1);
  assert.equal(counts.push, 0);
  assert.equal(counts.replace, 1);
  assert.equal(env.history.state.file, undefined);
  assert.equal(env.history.state.colliePrev, "#/collie");
});

test("Leader task panels and status overlays retain ordinary history steps", () => {
  for (const layer of [{ taskPanel: { layer: 2 } }, { hs: "usage" }, { quickView: { at: 1 } }]) {
    const { env, entries, counts } = fixture(true);
    env.layerStep(layer);
    assert.equal(env.navCur, 2);
    assert.equal(entries.length, 3);
    assert.equal(counts.push, 1);
    assert.equal(counts.replace, 0);
    assert.equal(env.history.state.leaderChat, undefined);
    assert.equal(env.history.state.leaderChatHash, undefined);
  }
});

test("delivery close stays in a Leader conversation without consuming its entry", () => {
  const env = {
    navCur: 1, taskAuthenticated: true, location: { hash: "#/collie?entry=e1" },
    narrow: () => true, clearDeliveryLink() {}, backCount: 0,
    layerStep(state) {
      state.delivery.start = env.navCur;
      env.history.state = { ...env.history.state, ...state };
    },
    history: {
      state: { collieIdx: 1, leaderChat: true },
      replaceState(state) { env.history.state = state; },
      back() { env.backCount++; env.navCur--; env.history.state = { collieIdx: 0 }; env.syncDeliveryLayer(null); },
    },
    taskDelivery: {
      open(_path, _title, _panel, close) { env.close = close; },
      reset() { env.close = null; },
    },
  };
  vm.createContext(env);
  vm.runInContext(section("  let deliveryLayer", "  function clearDeliveryLink("), env);
  for (let open = 0; open < 2; open++) {
    env.openTaskDelivery("tasks/review.md", "Review", {});
    assert.equal(env.history.state.delivery.start, 1);
    env.close();
    assert.equal(env.navCur, 1);
    assert.equal(env.backCount, 0);
    assert.equal(env.history.state.delivery, undefined);
    assert.equal(env.history.state.leaderChat, true);
    assert.equal(env.close, null);
  }
});

test("a delivery deep link closes back to its replaced Leader conversation", async () => {
  const hash = "#/collie?delivery=tasks%2Freview.md";
  const env = {
    navCur: 1, navHash: hash, navTrail: new Map(), location: { hash }, normHash: (h) => h,
    deliveryLink: /^#\/collie\?delivery=/, deliveryPath: () => "tasks/review.md",
    taskAuthenticated: true, findDeliveryTitle: async () => "Review", narrow: () => true,
    deliveryVisit: null, prevHistoryHash: () => "#/collie", toggleTaskPanel() {}, toast() {}, backCount: 0, routes: 0,
    route() { env.routes++; },
    history: {
      state: { collieIdx: 1, leaderChat: true, leaderChatHash: "#/collie?entry=e1" },
      replaceState(state, _unused, next) { env.history.state = state; if (next !== undefined) env.location.hash = next; },
      back() { env.backCount++; env.navCur--; env.location.hash = "#/collie"; },
    },
    taskDelivery: { reset() {}, open(_path, _title, _panel, close) { env.close = close; } },
  };
  vm.createContext(env);
  vm.runInContext(section("  function replaceHash(", "  function pushHash("), env);
  vm.runInContext(section("  function clearDeliveryLink(", "  function route()"), env);
  await env.syncDeliveryLink(hash);
  env.close();
  assert.equal(env.backCount, 0);
  assert.equal(env.navCur, 1);
  assert.equal(env.location.hash, "#/collie?entry=e1");
  assert.equal(env.routes, 1);
  assert.equal(env.history.state.leaderChat, true);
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
