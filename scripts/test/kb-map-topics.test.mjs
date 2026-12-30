import assert from "node:assert/strict";
import { test } from "node:test";
import { harness } from "./kb-harness.mjs";

const point = (id, text, kind = "fact", path = [], extra = {}) => ({ id, path, kind, text, sources: [], ...extra });
const topic = (id, name, points, links = []) => ({ id, name, points, links });

// Ten topics: sizes 9, 8, … 1 and one with no points; the biggest carries subtopics and loose points.
function fixture() {
  const topics = [];
  topics.push(topic("t-big", "Big", [
    point("b1", "loose one"), point("b2", "loose two"), point("b3", "loose three"), point("b4", "loose four"),
    point("b5", "deploy first", "decision", ["Release"], { why: "less risk", when: "2026-12-11", sources: [{ kind: "chat", id: "chat-1" }] }),
    point("b6", "never on Friday", "pitfall", ["Release", "Timing"]),
    point("b7", "checklist", "practice", ["Release"]),
    point("b8", "who owns it?", "question", ["Owners"]),
    point("b9", "concept", "concept", ["Owners"]),
  ], [{ kind: "chat", id: "chat-1", name: "Release chat" }]));
  for (let n = 8; n >= 1; n--) {
    topics.push(topic(`t-${n}`, `Topic ${n}`, Array.from({ length: n }, (_, i) => point(`t${n}-${i}`, `point ${n}.${i}`))));
  }
  topics.push(topic("t-empty", "Empty", []));
  return topics;
}

function topicsHarness(topics = fixture()) {
  const ctx = harness();
  ctx.shared.api = async (path) => (path === "/api/kb/map" ? { topics } : {});
  ctx.shared.location.hash = "#/auto/kb/map";
  return ctx;
}

test("the biggest topics open onto closed subtopics, at most six, with many loose points under a closed Other", async () => {
  const { shared, hosts } = topicsHarness();
  await shared.renderKBMap();
  const svg = hosts.get("kb-map-inner").innerHTML;
  // Branch pills carry the topic and its point count; the biggest first.
  const branches = [...svg.matchAll(/aria-label="([^"]+) · (\d+)" aria-pressed="false"(?: aria-expanded="(true|false)")?/g)]
    .map(([, name, count, open]) => ({ name, count: Number(count), open: open === "true" }));
  const tops = branches.filter((b) => b.name === "Big" || /^Topic \d$|^Empty$/.test(b.name));
  assert.equal(tops.length, 10);
  assert.deepEqual(tops.find((b) => b.name === "Big"), { name: "Big", count: 9, open: true });
  assert.equal(tops.filter((b) => b.open).length, 6, "at most six topics open at first");
  assert.ok(!tops.find((b) => b.name === "Empty").open && tops.find((b) => b.name === "Empty").count === 0);
  // Under Big: its subtopics closed, and the four loose points in one closed "Other".
  for (const [name, count] of [["Release", 3], ["Owners", 2], ["Other", 4]]) {
    assert.ok(branches.some((b) => b.name === name && b.count === count && !b.open), `${name} closed with ${count}`);
  }
  assert.doesNotMatch(svg, /loose one/, "points under a closed subtopic are not drawn");
  // Both sides of the root get topics.
  const xs = [...svg.matchAll(/data-kbm-node="m\d+"[^>]*aria-label="(?:Big|Topic \d|Empty) ·[^"]*"[^>]*style="transform:translate\(([-\d.]+)px/g)].map((m) => Number(m[1]));
  const root = Number(svg.match(/aria-label="Knowledge · by topic" aria-pressed="true"[^>]*style="transform:translate\(([-\d.]+)px/)[1]);
  assert.ok(xs.some((x) => x < root) && xs.some((x) => x > root), "topics sit on both sides of the root");
});

test("links leave the root rim and each parent's outer side, and no two boxes overlap", async () => {
  const { shared, hosts, globals } = topicsHarness();
  await shared.renderKBMap();
  const M = globals.duomuKBMapLayout;
  const root = M.buildTopicMap(fixture());
  M.walk(root, (n) => { if (n.kids.length) n.collapsed = false; });
  const L = M.layout(root);
  const at = new Map(L.placed.map((p) => [p.node, p]));
  for (const l of M.links(L)) {
    const p = at.get(l.node), parent = at.get(p.parent);
    const R = l.side === "R";
    if (parent.depth === 0) assert.equal(l.x1, L.cx + (R ? 42 : -42));
    else assert.equal(l.x1, R ? parent.x + parent.box.w + 20 : parent.x - 20);
    assert.equal(l.y1, parent.y);
    assert.equal(l.x2, R ? p.x : p.x + p.box.w);
  }
  const boxes = L.placed.map((p) => ({ x1: p.x, x2: p.x + p.box.w, y1: p.y - p.box.h / 2, y2: p.y + p.box.h / 2 }));
  for (let i = 0; i < boxes.length; i++) for (let j = i + 1; j < boxes.length; j++) {
    const a = boxes[i], b = boxes[j];
    assert.ok(a.x2 <= b.x1 || b.x2 <= a.x1 || a.y2 <= b.y1 || b.y2 <= a.y1, `boxes ${i} and ${j} overlap`);
  }
  assert.match(hosts.get("kb-map-inner").innerHTML, /class="kbm-edge"/);
});

test("a toggle opens a subtopic, keeps the toggled node where it was drawn, and a second toggle closes it", async () => {
  const { shared, hosts, dispatch } = topicsHarness();
  await shared.renderKBMap();
  const inner = hosts.get("kb-map-inner");
  const release = inner.innerHTML.match(/data-kbm-node="(m\d+)"[^>]*aria-label="Release · 3"[^>]*style="transform:translate\(([-\d.]+)px,([-\d.]+)px\)/);
  const [, id, x, y] = release;
  const click = (attr) => dispatch("click", { closest: (sel) => (sel.includes(attr) ? { dataset: { kbmToggle: id, kbmNode: id } } : null) });
  click("data-kbm-toggle");
  const opened = inner.innerHTML;
  assert.match(opened, /never on Friday|Timing/, "the subtopic's children are drawn");
  const after = opened.match(new RegExp(`data-kbm-node="${id}"[^>]*style="transform:translate\\(([-\\d.]+)px,([-\\d.]+)px\\)`));
  assert.deepEqual([after[1], after[2]], [x, y], "the toggled node keeps its drawn place");
  assert.match(opened, new RegExp(`data-kbm-node="${id}"[^>]*aria-expanded="true"`));
  click("data-kbm-toggle");
  assert.match(inner.innerHTML, new RegExp(`data-kbm-node="${id}"[^>]*aria-expanded="false"`));
});

test("selecting a point shows its kind, day, reason and named sources in the panel", async () => {
  const { shared, hosts, dispatch } = topicsHarness();
  await shared.renderKBMap();
  const panel = hosts.get("kb-map-inspector");
  assert.match(panel.innerHTML, /Knowledge points|知识点/);
  assert.match(panel.innerHTML, /<b>10<\/b>[\s\S]*<b>45<\/b>[\s\S]*<b>1<\/b>/, "10 topics, 45 points, 1 source");
  // Reveal the decision from the panel: its subtopic opens and it is selected.
  const inner = hosts.get("kb-map-inner");
  const releaseId = inner.innerHTML.match(/data-kbm-node="(m\d+)"[^>]*aria-label="Release · 3"/)[1];
  dispatch("click", { closest: (sel) => (sel.includes("data-kbm-node") ? { dataset: { kbmNode: releaseId } } : null) });
  assert.match(panel.innerHTML, /deploy first/);
  const pointId = panel.innerHTML.match(/data-kbm-reveal="(m\d+)"><span class="kb-badge">[^<]+<\/span>deploy first/)[1];
  dispatch("click", { closest: (sel) => (sel.includes("data-kbm-reveal") ? { dataset: { kbmReveal: pointId } } : null) });
  assert.match(inner.innerHTML, new RegExp(`data-kbm-node="${pointId}"[^>]*aria-pressed="true"`));
  const html = panel.innerHTML;
  assert.match(html, /kb-badge kbm-strong">Decision|kb-badge kbm-strong">决策/);
  assert.match(html, /less risk/);
  assert.match(html, /Big › Release/);
  assert.match(html, /data-kb-map-source="chat-1"[\s\S]*Release chat/);
});

test("pitfalls and open questions take the warning tone", async () => {
  const M = topicsHarness().globals.duomuKBMapLayout;
  assert.equal(M.pointWarns("pitfall"), true);
  assert.equal(M.pointWarns("question"), true);
  assert.equal(M.pointWarns("fact"), false);
  const groups = M.groupPoints([point("x", "a", "fact", ["A", "B"]), point("y", "b", "fact", [" A ", ""])]).groups;
  assert.equal(JSON.stringify(groups.map((g) => [g.path, g.points.length, g.groups.length])), JSON.stringify([[["A"], 1, 1]]));
});

test("an empty knowledge base shows the empty state instead of a map", async () => {
  const { shared, hosts } = topicsHarness([]);
  await shared.renderKBMap();
  assert.match(hosts.get("kb-map-inner").innerHTML, /kb-empty/);
});

const tick = () => new Promise((resolve) => setTimeout(resolve, 0));
const button = (attrs) => {
  const b = { id: "", dataset: {}, ...attrs, hasAttribute: (name) => name in (attrs.attrs || {}), closest: (sel) => (sel === "button" ? b : null) };
  return b;
};

test("the view switch leaves the shown view alone, and a view picked again starts unselected", async () => {
  const { shared, hosts, dispatch } = topicsHarness();
  let reads = 0;
  const topics = fixture();
  shared.api = async (path) => (path === "/api/kb/map" ? (reads++, { topics }) : path === "/api/kb/tree" ? { nodes: [], tree: {} } : {});
  await shared.renderKBMap();
  const inner = hosts.get("kb-map-inner"), panel = hosts.get("kb-map-inspector");
  const big = inner.innerHTML.match(/data-kbm-node="(m\d+)"[^>]*aria-label="Big · 9"/)[1];
  dispatch("click", { closest: (sel) => (sel.includes("data-kbm-node") ? { dataset: { kbmNode: big } } : null) });
  assert.match(panel.innerHTML, /<h2>Big<\/h2>/);
  const drawn = inner.innerHTML;
  dispatch("click", button({ dataset: { kbMapMode: "topics" } }));
  await tick();
  assert.equal(inner.innerHTML, drawn, "picking the view shown redraws nothing");
  assert.match(panel.innerHTML, /<h2>Big<\/h2>/, "and keeps the selection");
  dispatch("click", button({ dataset: { kbMapMode: "tree" } }));
  await tick();
  dispatch("click", button({ dataset: { kbMapMode: "topics" } }));
  await tick();
  assert.match(inner.innerHTML, /aria-label="Knowledge · by topic" aria-pressed="true"/, "the root is selected again");
  assert.doesNotMatch(panel.innerHTML, /<h2>Big<\/h2>/);
  assert.equal(reads, 1, "the topics are read once");
});

test("a failed read offers a retry; the zoom control and the panel wait for a map", async () => {
  const { shared, hosts, dispatch } = topicsHarness();
  let fail = true;
  const topics = fixture();
  shared.api = async (path) => {
    if (path !== "/api/kb/map") return {};
    if (fail) throw new Error("HTTP 500");
    return { topics };
  };
  await shared.renderKBMap();
  const body = hosts.get("auto-body").innerHTML;
  assert.match(body, /class="kb-map-zoom" hidden/);
  assert.match(body, /id="kb-map-inspector" hidden/);
  assert.match(hosts.get("kb-map-inner").innerHTML, /HTTP 500[\s\S]*data-kb-map-retry/);
  assert.notEqual(hosts.get("kb-map-zoom")?.hidden, false);
  fail = false;
  dispatch("click", button({ attrs: { "data-kb-map-retry": "" } }));
  for (let i = 0; i < 5; i++) await tick();
  assert.match(hosts.get("kb-map-inner").innerHTML, /class="kbm-svg"/);
  assert.equal(hosts.get("kb-map-zoom").hidden, false);
  assert.equal(hosts.get("kb-map-inspector").hidden, false);
});

test("an empty knowledge base keeps the zoom control and the panel hidden", async () => {
  const { shared, hosts } = topicsHarness([]);
  await shared.renderKBMap();
  assert.match(hosts.get("kb-map-inner").innerHTML, /kb-empty/);
  assert.notEqual(hosts.get("kb-map-zoom")?.hidden, false);
  assert.notEqual(hosts.get("kb-map-inspector")?.hidden, false);
});

test("back leaves the map while its first read is still pending", async () => {
  const { shared, hosts, dispatch, calls } = topicsHarness();
  const slow = Promise.withResolvers();
  const entries = [];
  shared.api = async (path) => {
    calls.push([path]);
    if (path === "/api/kb/map") return slow.promise;
    if (path.startsWith("/api/kb/entries")) { entries.push(path); return { entries: [] }; }
    return {};
  };
  shared.replaceHash = (hash) => { shared.location.hash = hash; };
  const map = shared.renderKBMap();
  assert.match(hosts.get("kb-map-inner").innerHTML, /Loading|加载中/);
  dispatch("click", button({ id: "kb-map-back" }));
  for (let i = 0; i < 5; i++) await tick();
  assert.equal(shared.location.hash, "#/auto/kb");
  assert.ok(entries.length, "the library loads");
  const library = hosts.get("auto-body").innerHTML;
  slow.resolve({ topics: fixture() });
  await map;
  assert.equal(hosts.get("auto-body").innerHTML, library, "the late map does not come back");
});

test("the view switch is a radio group that arrows move", async () => {
  const { shared, hosts, dispatch } = topicsHarness();
  shared.api = async (path) => (path === "/api/kb/map" ? { topics: fixture() } : path === "/api/kb/tree" ? { nodes: [], tree: {} } : {});
  await shared.renderKBMap();
  assert.match(hosts.get("auto-body").innerHTML, /role="radio" aria-checked="true" tabindex="0" class="on" data-kb-map-mode="topics"/);
  const radio = { dataset: { kbMapMode: "topics" }, closest: (sel) => (sel.includes("data-kb-map-mode") ? radio : null) };
  dispatch("keydown", radio, { key: "ArrowRight" });
  for (let i = 0; i < 3; i++) await tick();
  assert.equal(shared.kbState.map.mode, "tree");
  assert.match(hosts.get("auto-body").innerHTML, /role="radio" aria-checked="true" tabindex="0" class="on" data-kb-map-mode="tree"/);
});

test("a partial topics map renders its points and retries portraits before caching", async () => {
  const { shared, hosts } = topicsHarness();
  const topics = fixture();
  let reads = 0;
  shared.api = async (path) => {
    assert.equal(path, "/api/kb/map");
    if (++reads === 1) return { topics, partial: true };
    const complete = structuredClone(topics);
    complete[0].links[0].portrait = { avatar: "https://example.com/avatar.png" };
    return { topics: complete };
  };
  await shared.renderKBMap();
  assert.match(hosts.get("kb-map-inner").innerHTML, /Big · 9/);
  assert.equal(shared.kbHelpers.state.map.topics, null, "partial topics are usable but must not enter the cache");
  await shared.renderKBMap();
  assert.equal(shared.kbHelpers.state.map.topics[0].links[0].portrait.avatar, "https://example.com/avatar.png");
  await shared.renderKBMap();
  assert.equal(reads, 2, "the complete response is reused");
});

test("touch tap uses pointerdown coordinates and rejects drag, pinch, second finger and long press", async () => {
  const { shared, hosts, dispatch, document } = topicsHarness();
  await shared.renderKBMap();
  const inner = hosts.get("kb-map-inner");
  const releaseId = inner.innerHTML.match(/data-kbm-node="(m\d+)"[^>]*aria-label="Release · 3"/)[1];
  const canvas = hosts.get("kb-map-canvas");
  const isExpanded = () => inner.innerHTML.includes(`data-kbm-node="${releaseId}"`) && new RegExp(`data-kbm-node="${releaseId}"[^>]*aria-expanded="true"`).test(inner.innerHTML);

  const toggleGroup = {
    dataset: { kbmToggle: releaseId },
    closest: (sel) => (sel.includes("data-kbm-toggle") ? toggleGroup : sel.includes("kb-map-canvas") ? canvas : null),
    querySelector: () => ({ getBoundingClientRect: () => ({ left: 186, top: 386, width: 17, height: 12 }) }),
  };
  const visibleRect = { classList: { contains: () => false }, closest: (sel) => (sel.includes("data-kbm-toggle") ? toggleGroup : sel.includes("kb-map-canvas") ? canvas : null) };
  const hitRect = { classList: { contains: (c) => c === "kbm-toggle-hit" }, closest: (sel) => (sel.includes("data-kbm-toggle") ? toggleGroup : sel.includes("kb-map-canvas") ? canvas : null) };
  const nodeGroup = { dataset: { kbmNode: releaseId }, closest: (sel) => (sel.includes("data-kbm-node") ? nodeGroup : sel.includes("kb-map-canvas") ? canvas : null) };
  const nodeRect = { classList: { contains: () => false }, closest: (sel) => (sel.includes("data-kbm-node") ? nodeGroup : sel.includes("kb-map-canvas") ? canvas : null) };

  // At x >= 190 the finger is on the visible +N button; at x < 190 browser touch-adjustment shifted into the node.
  document.elementsFromPoint = (x) => (x >= 190 ? [visibleRect, hitRect, nodeRect] : [hitRect, nodeRect]);

  // 1) Touch tap on visible button at x=194, browser shifts click to x=186 on hitRect -> still expands!
  dispatch("pointerdown", hitRect, { pointerType: "touch", pointerId: 1, clientX: 194, clientY: 392, timeStamp: 100 });
  dispatch("pointerup", hitRect, { pointerType: "touch", pointerId: 1, clientX: 194, clientY: 392, timeStamp: 140 });
  dispatch("click", hitRect, { pointerType: "touch", clientX: 186, clientY: 392, detail: 1, timeStamp: 150 });
  assert.equal(isExpanded(), true, "pointerdown on visible toggle beats shifted click coordinates");

  // 2) Touch tap on node shape (x=184) -> selects node, keeps it expanded.
  dispatch("pointerdown", hitRect, { pointerType: "touch", pointerId: 2, clientX: 184, clientY: 392, timeStamp: 300 });
  dispatch("pointerup", hitRect, { pointerType: "touch", pointerId: 2, clientX: 184, clientY: 392, timeStamp: 340 });
  dispatch("click", hitRect, { pointerType: "touch", clientX: 184, clientY: 392, detail: 1, timeStamp: 350 });
  assert.equal(isExpanded(), true, "tap on node does not collapse toggle");

  // 3) Drag (>= 10px) starting on toggle -> synthetic click must be swallowed.
  dispatch("pointerdown", visibleRect, { pointerType: "touch", pointerId: 3, clientX: 194, clientY: 392, timeStamp: 500 });
  dispatch("pointermove", visibleRect, { pointerType: "touch", pointerId: 3, clientX: 210, clientY: 392, timeStamp: 520 });
  dispatch("pointerup", visibleRect, { pointerType: "touch", pointerId: 3, clientX: 210, clientY: 392, timeStamp: 540 });
  dispatch("click", visibleRect, { pointerType: "touch", clientX: 194, clientY: 392, detail: 1, timeStamp: 550 });
  assert.equal(isExpanded(), true, "dragged touch does not toggle");

  // 4) Long press (>= 500ms) -> synthetic click must be swallowed.
  dispatch("pointerdown", visibleRect, { pointerType: "touch", pointerId: 4, clientX: 194, clientY: 392, timeStamp: 1000 });
  dispatch("pointerup", visibleRect, { pointerType: "touch", pointerId: 4, clientX: 194, clientY: 392, timeStamp: 1550 });
  dispatch("click", visibleRect, { pointerType: "touch", clientX: 194, clientY: 392, detail: 1, timeStamp: 1560 });
  assert.equal(isExpanded(), true, "long press does not toggle");

  // 5) Second finger touches down -> synthetic click must be swallowed.
  dispatch("pointerdown", visibleRect, { pointerType: "touch", pointerId: 5, clientX: 194, clientY: 392, timeStamp: 2000 });
  dispatch("pointerdown", nodeRect, { pointerType: "touch", pointerId: 6, clientX: 240, clientY: 420, timeStamp: 2020 });
  dispatch("pointerup", visibleRect, { pointerType: "touch", pointerId: 5, clientX: 194, clientY: 392, timeStamp: 2060 });
  dispatch("click", visibleRect, { pointerType: "touch", clientX: 194, clientY: 392, detail: 1, timeStamp: 2070 });
  dispatch("pointerup", nodeRect, { pointerType: "touch", pointerId: 6, clientX: 240, clientY: 420, timeStamp: 2090 });
  dispatch("click", visibleRect, { pointerType: "touch", clientX: 194, clientY: 392, detail: 1, timeStamp: 2100 });
  assert.equal(isExpanded(), true, "second finger does not toggle");

  // 6) pointercancel -> synthetic click must be swallowed.
  dispatch("pointerdown", visibleRect, { pointerType: "touch", pointerId: 7, clientX: 194, clientY: 392, timeStamp: 2500 });
  dispatch("pointercancel", visibleRect, { pointerType: "touch", pointerId: 7, clientX: 194, clientY: 392, timeStamp: 2530 });
  dispatch("click", visibleRect, { pointerType: "touch", clientX: 194, clientY: 392, detail: 1, timeStamp: 2540 });
  assert.equal(isExpanded(), true, "cancelled touch does not toggle");

  // 7) Sliding animation: elementsFromPoint shifts to another toggle B before click arrives -> must still toggle A.
  const otherId = inner.innerHTML.match(/data-kbm-node="(m\d+)"[^>]*aria-label="Owners · 2"/)[1];
  const isOtherExpanded = () => new RegExp(`data-kbm-node="${otherId}"[^>]*aria-expanded="true"`).test(inner.innerHTML);
  const otherToggleGroup = {
    dataset: { kbmToggle: otherId },
    closest: (sel) => (sel.includes("data-kbm-toggle") ? otherToggleGroup : sel.includes("kb-map-canvas") ? canvas : null),
    querySelector: () => ({ getBoundingClientRect: () => ({ left: 186, top: 386, width: 17, height: 12 }) }),
  };
  const otherVisibleRect = { classList: { contains: () => false }, closest: (sel) => (sel.includes("data-kbm-toggle") ? otherToggleGroup : sel.includes("kb-map-canvas") ? canvas : null) };
  assert.equal(isOtherExpanded(), false);
  document.elementsFromPoint = () => [visibleRect, hitRect, nodeRect];
  dispatch("pointerdown", hitRect, { pointerType: "touch", pointerId: 8, clientX: 194, clientY: 392, timeStamp: 3000 });
  // Simulate the 0.32s CSS transition sliding node B under the same coordinates before pointerup/click.
  document.elementsFromPoint = () => [otherVisibleRect];
  dispatch("pointerup", otherVisibleRect, { pointerType: "touch", pointerId: 8, clientX: 194, clientY: 392, timeStamp: 3090 });
  dispatch("click", otherVisibleRect, { pointerType: "touch", clientX: 194, clientY: 392, detail: 1, timeStamp: 3100 });
  assert.equal(isExpanded(), false, "tap resolves target at pointerdown so A toggles even after sliding away");
  assert.equal(isOtherExpanded(), false, "node B sliding under the old point is never toggled");

  // 8) Parent collapsed while child node is held -> releasing must not select the now-hidden child.
  const bigId = inner.innerHTML.match(/data-kbm-node="(m\d+)"[^>]*aria-label="Big · 9"/)[1];
  const bigNodeGroup = { dataset: { kbmNode: bigId }, closest: (sel) => (sel.includes("data-kbm-node") ? bigNodeGroup : sel.includes("kb-map-canvas") ? canvas : null) };
  // First select the visible parent ("Big · 9"), then hold child ("Release · 3") and collapse parent mid-press.
  dispatch("keydown", bigNodeGroup, { key: "Enter" });
  document.elementsFromPoint = () => [nodeRect];
  dispatch("pointerdown", nodeRect, { pointerType: "touch", pointerId: 10, clientX: 184, clientY: 392, timeStamp: 3200 });
  dispatch("keydown", bigNodeGroup, { key: "ArrowLeft" });
  dispatch("pointerup", nodeRect, { pointerType: "touch", pointerId: 10, clientX: 184, clientY: 392, timeStamp: 3240 });
  dispatch("click", nodeRect, { pointerType: "touch", clientX: 184, clientY: 392, detail: 1, timeStamp: 3250 });
  assert.match(inner.innerHTML, new RegExp(`data-kbm-node="${bigId}"[^>]*aria-pressed="true"`), "visible parent stays selected when held child is collapsed");
  // Re-open parent and confirm the hidden child did not become selected.
  dispatch("keydown", bigNodeGroup, { key: "ArrowRight" });
  assert.match(inner.innerHTML, new RegExp(`data-kbm-node="${releaseId}"[^>]*aria-pressed="false"`), "hidden child is not selected after parent re-opens");

  // 9) Rejected drag without a trailing click expires its guard so a later synthetic click is not swallowed.
  dispatch("pointerdown", visibleRect, { pointerType: "touch", pointerId: 11, clientX: 194, clientY: 392, timeStamp: 3400 });
  dispatch("pointermove", visibleRect, { pointerType: "touch", pointerId: 11, clientX: 220, clientY: 392, timeStamp: 3420 });
  dispatch("pointerup", visibleRect, { pointerType: "touch", pointerId: 11, clientX: 220, clientY: 392, timeStamp: 3440 });
  await new Promise((r) => setTimeout(r, 420));
  document.elementsFromPoint = () => [visibleRect, hitRect, nodeRect];
  dispatch("click", visibleRect, { pointerType: "", clientX: 194, clientY: 392, detail: 1, timeStamp: 4000 });
  assert.equal(isExpanded(), true, "synthetic click after reject expiry is not swallowed");
  dispatch("click", visibleRect, { pointerType: "", clientX: 194, clientY: 392, detail: 1, timeStamp: 4050 });
  assert.equal(isExpanded(), false);

  // 10) Mouse click continues to work as before.
  document.elementsFromPoint = (x) => (x >= 190 ? [visibleRect, hitRect, nodeRect] : [hitRect, nodeRect]);
  dispatch("pointerdown", visibleRect, { pointerType: "mouse", pointerId: 9, button: 0, clientX: 194, clientY: 392, timeStamp: 3500 });
  dispatch("pointerup", visibleRect, { pointerType: "mouse", pointerId: 9, button: 0, clientX: 194, clientY: 392, timeStamp: 3520 });
  dispatch("click", visibleRect, { pointerType: "mouse", clientX: 194, clientY: 392, detail: 1, timeStamp: 3530 });
  assert.equal(isExpanded(), true, "mouse click remains unaffected");
});
