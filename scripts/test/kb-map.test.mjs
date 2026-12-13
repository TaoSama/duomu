import assert from "node:assert/strict";
import { test } from "node:test";
import { harness } from "./kb-harness.mjs";

function mapHarness() {
  const ctx = harness();
  const routes = {};
  ctx.shared.api = async (path) => routes[path]?.() ?? {};
  return { ...ctx, routes };
}

const mapFixture = {
  nodes: [
    { id: "topic-a", kind: "topic", title: "Topic A" },
    { id: "topic-b", kind: "topic", title: "Topic B" },
  ],
  tree: {},
};

test("the rendered hub meets both incident edges at its circle boundary", async () => {
  const { shared, hosts, routes } = mapHarness();
  routes["/api/kb/tree"] = () => mapFixture;
  await shared.renderKBMap();

  const svg = hosts.get("kb-map-inner").innerHTML;
  const hub = svg.match(/data-kb-map-select="root" transform="translate\((\d+),(\d+)\)">\s*<circle class="mm-root" r="(\d+)"/);
  assert.ok(hub, "the root circle has a rendered center and radius");
  const [x, y, radius] = hub.slice(1).map(Number);
  const starts = [...svg.matchAll(/class="mm-edge" d="M(\d+),(\d+)/g)]
    .map(([, edgeX, edgeY]) => [Number(edgeX), Number(edgeY)]);
  assert.deepEqual(starts, [[x + radius, y], [x - radius, y]]);
});

for (const rejectStale of [false, true]) {
  test(`an old library ${rejectStale ? "error" : "response"} cannot replace the map`, async () => {
    const { shared, hosts, routes } = mapHarness();
    const entries = Promise.withResolvers();
    const tree = Promise.withResolvers();
    routes["/api/kb/entries"] = () => entries.promise;
    routes["/api/kb/tree"] = () => tree.promise;
    const library = shared.openKB();
    shared.location.hash = "#/auto/kb/map";
    const map = shared.openKB();
    const body = hosts.get("auto-body");
    const shell = body.innerHTML;
    assert.match(shell, /id="kb-map-inner"/);
    // Model the canvas disappearing when the competing write replaces the shell.
    const getHost = shared.$;
    shared.$ = (selector) => selector === "#kb-map-inner" && body.innerHTML !== shell
      ? null : getHost(selector);

    if (rejectStale) entries.reject(new Error("stale request failed"));
    else entries.resolve({ entries: [] });
    await library;
    tree.resolve(mapFixture);
    await map;

    assert.equal(body.innerHTML, shell);
    assert.match(hosts.get("kb-map-inner").innerHTML, /Topic A/);
  });
}

test("an old map request cannot replace a newer map on the same route", async () => {
  const { shared, hosts, routes } = mapHarness();
  shared.location.hash = "#/auto/kb/map";
  const tree = Promise.withResolvers();
  routes["/api/kb/tree"] = () => tree.promise;
  const first = shared.openKB();

  routes["/api/kb/tree"] = () => mapFixture;
  await shared.openKB();
  tree.resolve({ nodes: [], tree: {} });
  await first;

  assert.match(hosts.get("kb-map-inner").innerHTML, /Topic A/);
});

test("the map tolerates removal of its canvas while the tree loads", async () => {
  const { shared, routes } = mapHarness();
  const tree = Promise.withResolvers();
  routes["/api/kb/tree"] = () => tree.promise;
  const rendering = shared.renderKBMap();
  const getHost = shared.$;
  shared.$ = (selector) => selector === "#kb-map-inner" ? null : getHost(selector);
  tree.resolve(mapFixture);
  await rendering;
});
