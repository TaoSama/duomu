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
  const M = globals.collieKBMapLayout;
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
  const M = topicsHarness().globals.collieKBMapLayout;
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
