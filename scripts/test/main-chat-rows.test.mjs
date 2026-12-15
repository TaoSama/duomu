// Unit tests for the keyed row patcher: unchanged nodes stay connected inside
// the same parent (no fragment detach that would reload rich iframes), topic
// attributes refresh on reused nodes, stale nodes are removed in place, and
// open rich-details trays migrate onto replacement rows.
import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const source = readFileSync(new URL("../../web/app-main-chat-rows.js", import.meta.url), "utf8");

let nodeSeq = 0;

function makeNode(tagName, builders) {
  const attrs = new Map();
  const node = {
    _id: ++nodeSeq,
    tagName,
    parentElement: null,
    dataset: {},
    _children: [],
    _details: [],
    _removed: 0,
    _inserted: 0,
    _detached: 0,
    classList: { contains: () => false },
    get children() { return node._children; },
    get childNodes() { return node._children; },
    get firstChild() { return node._children[0] || null; },
    get nextSibling() {
      if (!node.parentElement) return null;
      const i = node.parentElement._children.indexOf(node);
      return node.parentElement._children[i + 1] || null;
    },
    setAttribute(k, v) { attrs.set(k, String(v)); },
    getAttribute(k) { return attrs.has(k) ? attrs.get(k) : null; },
    removeAttribute(k) { attrs.delete(k); },
    hasAttribute(k) { return attrs.has(k); },
    append(child) {
      if (child.parentElement) child.remove();
      child.parentElement = node;
      node._children.push(child);
    },
    insertBefore(child, ref) {
      if (child.parentElement) {
        if (child.parentElement !== node) {
          child._detached++;
          child.remove();
        } else {
          const at = node._children.indexOf(child);
          if (at >= 0) node._children.splice(at, 1);
        }
      }
      const idx = ref ? node._children.indexOf(ref) : node._children.length;
      node._children.splice(idx < 0 ? node._children.length : idx, 0, child);
      child.parentElement = node;
      child._inserted++;
    },
    remove() {
      if (!node.parentElement) return;
      const list = node.parentElement._children;
      const i = list.indexOf(node);
      if (i >= 0) list.splice(i, 1);
      node._removed++;
      node._detached++;
      node.parentElement = null;
    },
    replaceChildren(...kids) {
      for (const c of [...node._children]) c.remove();
      for (const k of kids.flat()) node.append(k);
    },
    querySelectorAll(sel) {
      if (sel !== ".rich-details") return [];
      return node._details;
    },
  };
  Object.defineProperty(node, "innerHTML", {
    get() { return node._html || ""; },
    set(html) {
      // Emulate the template parser: the concatenated row html is split back
      // into one fresh element per known row markup by prefix matching.
      node._html = html;
      node._children = [];
      let rest = html;
      while (rest) {
        const key = [...builders.keys()].find((k) => rest.startsWith(k));
        if (!key) throw new Error("unparsed template markup: " + rest.slice(0, 40));
        const child = builders.get(key)();
        child.parentElement = node;
        node._children.push(child);
        rest = rest.slice(key.length);
      }
    },
  });
  return node;
}

function makeBox() {
  return makeNode("DIV", new Map());
}

function makeElementRow(tag, key, sig, details = []) {
  const el = makeNode(tag, new Map());
  el.dataset.rowKey = key;
  el.dataset.rowSig = sig;
  el._details = details;
  for (const d of details) d.parentElement = el;
  return el;
}

function makeDetail(open, html) {
  return { open, firstElementChild: { innerHTML: html } };
}

function loadRows() {
  const builders = new Map();
  const document = {
    createElement(tag) {
      if (tag === "template") {
        const content = makeNode("#fragment", builders);
        // In real DOM template.innerHTML parses into its content fragment.
        return {
          tagName: "TEMPLATE",
          content,
          set innerHTML(html) { content.innerHTML = html; },
          get innerHTML() { return content.innerHTML; },
        };
      }
      return makeNode(tag, builders);
    },
  };
  const shared = {};
  const windowRef = { duomuTopics: undefined };
  const ctx = vm.createContext({ document, window: windowRef, console, CSS: { escape: String } });
  let exportsObj;
  const duomuApp = { register(fn) { const g = fn(shared); exportsObj = g.next().value; g.next(); } };
  ctx.duomuApp = duomuApp;
  vm.runInContext(source, ctx);
  return { rows: exportsObj, builders, windowRef };
}

function row(key, html, flags = {}) {
  return { key, sig: html, html, ...flags };
}

test("unchanged rows keep their connected node and never detach through a fragment", () => {
  const { rows, builders } = loadRows();
  const box = makeBox();
  const r1 = row("msg:a", "<article>a</article>");
  const r2 = row("msg:b", "<article>b</article>");
  builders.set(r1.html, () => makeElementRow("ARTICLE", r1.key, r1.sig));
  builders.set(r2.html, () => makeElementRow("ARTICLE", r2.key, r2.sig));

  const first = rows.patchThreadRows(box, [r1, r2]);
  assert.deepEqual([...first].sort(), ["msg:a", "msg:b"]);
  const nodeA = box._children[0];
  const nodeB = box._children[1];
  // Baseline after the initial template -> box insertion.
  const baseA = { removed: nodeA._removed, detached: nodeA._detached, inserted: nodeA._inserted };

  // Second patch: same signatures, same order — no node may be touched.
  const changed = rows.patchThreadRows(box, [r1, r2]);
  assert.equal(changed.size, 0);
  assert.equal(box._children[0], nodeA, "node A reused in place");
  assert.equal(box._children[1], nodeB, "node B reused in place");
  assert.equal(nodeA._removed, baseA.removed, "node A was never removed again");
  assert.equal(nodeA._detached, baseA.detached, "node A was never detached again");
  assert.equal(nodeA._inserted, baseA.inserted, "node A was never reinserted");
  assert.equal(nodeB.parentElement, box, "node B still connected");
  assert.equal(nodeA.parentElement, box);
});

test("reordering moves a connected node within the parent without a detached interval", () => {
  const { rows, builders } = loadRows();
  const box = makeBox();
  const r1 = row("msg:a", "<article>a</article>");
  const r2 = row("msg:b", "<article>b</article>");
  builders.set(r1.html, () => makeElementRow("ARTICLE", r1.key, r1.sig));
  builders.set(r2.html, () => makeElementRow("ARTICLE", r2.key, r2.sig));
  rows.patchThreadRows(box, [r1, r2]);
  const nodeA = box._children[0];
  const removedBefore = nodeA._removed;

  rows.patchThreadRows(box, [r2, r1]);
  assert.equal(box._children[1], nodeA, "node A moved but is the same instance");
  assert.equal(nodeA._removed, removedBefore, "in-parent move never removes the node");
  assert.equal(nodeA.parentElement, box, "node stays connected the whole time");
});

test("topic attributes refresh on a reused node whose html signature is unchanged", () => {
  const { rows, builders } = loadRows();
  const box = makeBox();
  const r1v1 = row("msg:a", "<article>a</article>", { ptTopic: "话题甲" });
  builders.set(r1v1.html, () => makeElementRow("ARTICLE", r1v1.key, r1v1.sig));
  rows.patchThreadRows(box, [r1v1]);
  const nodeA = box._children[0];
  assert.equal(nodeA.dataset.ptTopic, "话题甲");
  assert.equal(nodeA.hasAttribute("data-pt-end"), false);

  // Same html/sig, but the topic run now ends on this row.
  const r1v2 = row("msg:a", "<article>a</article>", { ptTopic: "话题甲", ptEnd: true });
  const changed = rows.patchThreadRows(box, [r1v2]);
  assert.equal(changed.size, 0, "html unchanged: node is reused");
  assert.equal(box._children[0], nodeA);
  assert.equal(nodeA.dataset.ptTopic, "话题甲");
  assert.equal(nodeA.getAttribute("data-pt-end"), "");
});

test("dropped rows are removed and new rows insert at the right position", () => {
  const { rows, builders } = loadRows();
  const box = makeBox();
  const r1 = row("msg:a", "<article>a</article>");
  const r2 = row("msg:b", "<article>b</article>");
  const r3 = row("msg:c", "<article>c</article>");
  for (const r of [r1, r2, r3]) builders.set(r.html, () => makeElementRow("ARTICLE", r.key, r.sig));
  rows.patchThreadRows(box, [r1, r2, r3]);
  const stale = box._children[1];

  const r4 = row("msg:d", "<article>d</article>");
  builders.set(r4.html, () => makeElementRow("ARTICLE", r4.key, r4.sig));
  const changed = rows.patchThreadRows(box, [r1, r4, r3]);
  assert.deepEqual([...changed], ["msg:d"]);
  assert.equal(stale.parentElement, null, "stale node removed");
  assert.equal(box._children.map((c) => c.dataset.rowKey).join(","), "msg:a,msg:d,msg:c");
});

test("a same-key content update replaces the node without leaving a duplicate card", () => {
  const { rows, builders } = loadRows();
  const box = makeBox();
  const v1 = row("msg:1", "<article>version one</article>");
  const r2 = row("msg:2", "<article>two</article>");
  builders.set(v1.html, () => makeElementRow("ARTICLE", v1.key, v1.sig));
  builders.set(r2.html, () => makeElementRow("ARTICLE", r2.key, r2.sig));
  rows.patchThreadRows(box, [v1, r2]);
  assert.equal(box._children.length, 2);
  const oldOne = box._children[0];
  const nodeTwo = box._children[1];
  const twoInserted = nodeTwo._inserted;

  // msg:1 changes content (same key, new signature); msg:2 is untouched.
  const v2 = row("msg:1", "<article>version two</article>");
  builders.set(v2.html, () => makeElementRow("ARTICLE", v2.key, v2.sig));
  const changed = rows.patchThreadRows(box, [v2, r2]);
  assert.deepEqual([...changed], ["msg:1"]);
  assert.equal(box._children.length, 2, "no zombie duplicate of the replaced row");
  assert.equal(box._children.map((c) => c.dataset.rowKey).join(","), "msg:1,msg:2");
  assert.notEqual(box._children[0], oldOne, "a fresh node replaced the old one");
  assert.equal(oldOne.parentElement, null, "the old node was removed");
  assert.equal(box._children[1], nodeTwo, "the untouched row keeps its node");
  assert.equal(nodeTwo._inserted, twoInserted, "the untouched row was not reinserted");
});

test("removing a row above never re-inserts the unchanged rows below it", () => {
  const { rows, builders } = loadRows();
  const box = makeBox();
  const r1 = row("msg:1", "<article>one</article>");
  const r2 = row("msg:2", "<article>two</article>");
  const r3 = row("msg:3", "<article>three</article>");
  for (const r of [r1, r2, r3]) builders.set(r.html, () => makeElementRow("ARTICLE", r.key, r.sig));
  rows.patchThreadRows(box, [r1, r2, r3]);
  const nodeTwo = box._children[1];
  const nodeThree = box._children[2];
  const baseTwo = nodeTwo._inserted;
  const baseThree = nodeThree._inserted;
  const removedTwo = nodeTwo._removed;
  const removedThree = nodeThree._removed;

  rows.patchThreadRows(box, [r2, r3]);
  assert.equal(box._children.length, 2);
  assert.equal(box._children.map((c) => c.dataset.rowKey).join(","), "msg:2,msg:3");
  assert.equal(box._children[0], nodeTwo, "node two stays connected in place");
  assert.equal(box._children[1], nodeThree, "node three stays connected in place");
  assert.equal(nodeTwo._inserted, baseTwo, "node two was never reinserted (iframe would reload)");
  assert.equal(nodeThree._inserted, baseThree, "node three was never reinserted (iframe would reload)");
  assert.equal(nodeTwo._removed, removedTwo, "node two was never detached");
  assert.equal(nodeThree._removed, removedThree, "node three was never detached");
});

test("replacing a row above never re-inserts the unchanged rows below it", () => {
  const { rows, builders } = loadRows();
  const box = makeBox();
  const r1 = row("msg:1", "<article>one</article>");
  const r2 = row("msg:2", "<article>two</article>");
  const r3 = row("msg:3", "<article>three</article>");
  for (const r of [r1, r2, r3]) builders.set(r.html, () => makeElementRow("ARTICLE", r.key, r.sig));
  rows.patchThreadRows(box, [r1, r2, r3]);
  const nodeTwo = box._children[1];
  const nodeThree = box._children[2];
  const baseTwo = nodeTwo._inserted;
  const baseThree = nodeThree._inserted;

  const r1b = row("msg:1", "<article>one updated</article>");
  builders.set(r1b.html, () => makeElementRow("ARTICLE", r1b.key, r1b.sig));
  rows.patchThreadRows(box, [r1b, r2, r3]);
  assert.equal(box._children.length, 3);
  assert.equal(box._children[1], nodeTwo);
  assert.equal(box._children[2], nodeThree);
  assert.equal(nodeTwo._inserted, baseTwo, "lower rows survive an upper replacement in place");
  assert.equal(nodeThree._inserted, baseThree, "lower rows survive an upper replacement in place");
});

test("keyless stray children are swept with the same removal pass", () => {
  const { rows, builders } = loadRows();
  const box = makeBox();
  const r1 = row("msg:1", "<article>one</article>");
  builders.set(r1.html, () => makeElementRow("ARTICLE", r1.key, r1.sig));
  rows.patchThreadRows(box, [r1]);
  const stray = makeNode("DIV", builders); // no data-row-key
  box.append(stray);
  assert.equal(box._children.length, 2);
  rows.patchThreadRows(box, [r1]);
  assert.equal(box._children.length, 1);
  assert.equal(stray.parentElement, null, "keyless stray markup is removed");
});

test("open rich-details trays migrate onto the same-key replacement row", () => {
  const { rows, builders } = loadRows();
  const box = makeBox();
  const html = "<article>rich</article>";
  const oldDetail = makeDetail(true, "<p>same body</p>");
  builders.set(html, () => makeElementRow("ARTICLE", "msg:r", html, [makeDetail(false, "<p>same body</p>")]));
  // Seed the box with the previous version: stale sig forces replacement.
  const oldNode = makeElementRow("ARTICLE", "msg:r", "stale-sig", [oldDetail]);
  box.append(oldNode);

  rows.patchThreadRows(box, [row("msg:r", html)]);
  const fresh = box._children[0];
  assert.notEqual(fresh, oldNode, "sig changed path builds a new node");
  assert.equal(fresh._details[0].open, true, "open state migrated");
});

test("computeTopicDecorations covers pending entries without a server id", () => {
  const { rows, windowRef } = loadRows();
  const pending = { role: "user", client_id: "c1", text: "发送中" };
  const settled = { id: "e9", role: "collie", text: "回复" };
  windowRef.duomuTopics = {
    effectiveTopics(entries) {
      const m = new Map();
      for (const e of entries) m.set(e, "话题甲");
      return m;
    },
  };
  const meta = rows.computeTopicDecorations([pending, settled]);
  assert.equal(meta.get(pending).topic, "话题甲");
  assert.equal(meta.get(pending).start, true);
  assert.equal(meta.get(settled).topic, "话题甲");
  assert.equal(meta.get(settled).end, true);
});
