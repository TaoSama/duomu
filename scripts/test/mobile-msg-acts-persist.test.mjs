// Regression tests for mobile tap-to-reveal (.msg.show-time / .msg-acts)
// persistence across re-renders in main chat, reply/topic drawers, and
// non-main (worker/external/history) sessions.
import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const rowsSrc = readFileSync(new URL("../../web/app-main-chat-rows.js", import.meta.url), "utf8");
const actionsSrc = readFileSync(new URL("../../web/app-file-feedback-message-actions.js", import.meta.url), "utf8");

function makeNode(tagName, { id = "", classes = [], dataset = {}, parent = null } = {}, builders = new Map()) {
  const attrs = new Map();
  const cls = new Set(classes);
  const node = {
    tagName,
    id,
    parentElement: parent,
    dataset: { ...dataset },
    _children: [],
    _details: [],
    classList: {
      contains: (c) => cls.has(c),
      add: (c) => cls.add(c),
      remove: (c) => cls.delete(c),
      toggle(c, force) {
        if (force === true) { cls.add(c); return true; }
        if (force === false) { cls.delete(c); return false; }
        if (cls.delete(c)) return false;
        cls.add(c);
        return true;
      },
    },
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
        const list = child.parentElement._children;
        const at = list.indexOf(child);
        if (at >= 0) list.splice(at, 1);
      }
      const idx = ref ? node._children.indexOf(ref) : node._children.length;
      node._children.splice(idx < 0 ? node._children.length : idx, 0, child);
      child.parentElement = node;
    },
    remove() {
      if (!node.parentElement) return;
      const list = node.parentElement._children;
      const i = list.indexOf(node);
      if (i >= 0) list.splice(i, 1);
      node.parentElement = null;
    },
    replaceChildren(...kids) {
      for (const c of [...node._children]) c.remove();
      for (const k of kids.flat()) node.append(k);
    },
    querySelectorAll(sel) {
      if (sel === ".rich-details") return node._details;
      const out = [];
      const walk = (cur) => {
        for (const ch of cur._children) {
          if (matches(ch, sel)) out.push(ch);
          walk(ch);
        }
      };
      walk(node);
      return out;
    },
    querySelector(sel) {
      if (sel === ":scope > .msg") return node._children.find((c) => c.classList.contains("msg")) || null;
      return node.querySelectorAll(sel)[0] || null;
    },
    closest(sel) {
      let cur = node;
      while (cur) {
        if (matches(cur, sel)) return cur;
        cur = cur.parentElement;
      }
      return null;
    },
  };
  if (parent) parent._children.push(node);
  Object.defineProperty(node, "innerHTML", {
    get() { return node._html || ""; },
    set(html) {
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

function matches(el, sel) {
  const s = sel.trim();
  if (s === ".msg") return el.classList.contains("msg");
  if (s === ".msg.show-time") return el.classList.contains("msg") && el.classList.contains("show-time");
  const byId = s.match(/^\.msg\[data-id="([^"]+)"\]$/);
  if (byId) return el.classList.contains("msg") && el.dataset.id === byId[1];
  const byX = s.match(/^\.msg\[data-x-msg="(\d+)"\]$/);
  if (byX) return el.classList.contains("msg") && String(el.dataset.xMsg) === byX[1];
  if (s === ":is(#v-duomu, #run-view) :is(.msg[data-time], .say .msg, .mine .msg)") {
    return el.classList.contains("msg") && !!el.closest("#v-duomu, #run-view")
      && ("time" in el.dataset || !!el.parentElement?.closest(".say, .mine"));
  }
  if (s === ":is(#thread, #x-thread) .ext-msg-wrap.is-user") {
    return el.classList.contains("ext-msg-wrap") && el.classList.contains("is-user")
      && !!el.closest("#thread, #x-thread");
  }
  if (s === ":is(#v-duomu, #run-view, #thread, #x-thread) .msg.show-time") {
    return el.classList.contains("msg") && el.classList.contains("show-time")
      && !!el.closest("#v-duomu, #run-view, #thread, #x-thread");
  }
  for (const part of s.split(",").map((x) => x.trim())) {
    if (part.startsWith("#") && el.id === part.slice(1)) return true;
    if (part.startsWith(".") && el.classList.contains(part.slice(1))) return true;
    if (/^[a-z]+$/i.test(part) && el.tagName === part.toUpperCase()) return true;
  }
  return false;
}

function loadRows() {
  const builders = new Map();
  const document = {
    createElement(tag) {
      if (tag === "template") {
        const content = makeNode("#fragment", {}, builders);
        return {
          tagName: "TEMPLATE",
          content,
          set innerHTML(html) { content.innerHTML = html; },
          get innerHTML() { return content.innerHTML; },
        };
      }
      return makeNode(tag, {}, builders);
    },
  };
  const shared = {};
  const ctx = vm.createContext({ document, window: { duomuTopics: undefined }, console, CSS: { escape: String } });
  let exportsObj;
  ctx.duomuApp = { register(fn) { const g = fn(shared); exportsObj = g.next().value; g.next(); } };
  vm.runInContext(rowsSrc, ctx);
  return { rows: exportsObj, builders };
}

function loadActions({ noHover = true } = {}) {
  const docListeners = new Map();
  const root = makeNode("BODY");
  let hoverNone = noHover;
  let selection = "";
  const idMap = new WeakMap();
  let vseq = 0;
  const virtualId = (msg) => {
    let id = idMap.get(msg);
    if (!id) { id = `nm:${++vseq}`; idMap.set(msg, id); }
    return id;
  };
  const shared = {
    $: () => null,
    esc: (s) => String(s ?? ""),
    ico: () => "",
    sepTime: () => "00:53",
    fullTime: () => "2026-12-16 00:53",
    plainLine: (s) => String(s ?? ""),
    userText: (s) => String(s ?? ""),
    md: (s) => String(s ?? ""),
    imagesIn: () => "",
    inboxLink: () => false,
    machineName: (m) => m || "hub",
    fileQuotes: { fileKey: () => "" },
    quoteDrafts: () => [],
    chatEntries: () => [],
    chatRowMessage: (t) => t?.closest(".say, .mine")?.querySelector(":scope > .msg") || null,
    MSG_ACTION_IGNORE: "a, button, .msg-acts, .run-more, .re",
    markProgrammaticScroll: () => {},
    nonMainShare: { virtualId },
    current: "w5:p1",
    extCur: "x1",
    ICON_PIN: "",
    IMG_EXT: /\.(png|jpg)$/i,
  };
  const document = {
    body: root,
    documentElement: { dataset: { theme: "light" } },
    querySelectorAll: (sel) => root.querySelectorAll(sel),
    addEventListener(type, cb, opts) {
      const capture = opts === true || opts?.capture === true;
      docListeners.set(type, [...(docListeners.get(type) || []), { cb, capture }]);
    },
    emit(type, ev = {}) {
      const event = {
        defaultPrevented: false,
        preventDefault() { this.defaultPrevented = true; },
        ...ev,
      };
      for (const { cb, capture } of docListeners.get(type) || []) if (capture) cb(event);
      for (const { cb, capture } of docListeners.get(type) || []) if (!capture) cb(event);
      return event;
    },
  };
  const ctx = vm.createContext({
    document,
    window: {
      getSelection: () => ({ toString: () => selection }),
    },
    matchMedia: (q) => {
      assert.equal(q, "(hover: none)");
      return { matches: hoverNone };
    },
    MutationObserver: class { observe() {} },
    CSS: { escape: (s) => String(s) },
    console,
    setTimeout,
    clearTimeout,
    setInterval: () => 0,
    clearInterval: () => {},
    addEventListener: () => {},
    requestAnimationFrame: (fn) => fn(),
  });
  let exportsObj;
  ctx.duomuApp = { register(fn) { const g = fn(shared); exportsObj = g.next().value; g.next(); } };
  vm.runInContext(actionsSrc, ctx);
  Object.assign(shared, exportsObj);
  return {
    root,
    document,
    shared,
    exports: exportsObj,
    setNoHover: (v) => { hoverNone = v; },
    setSelection: (s) => { selection = s; },
    virtualId,
  };
}

test("patchThreadRows preserves .msg.show-time when a row re-renders with updated worker status or pin", () => {
  const { rows, builders } = loadRows();
  const box = makeNode("DIV");
  const htmlV1 = '<div class="say"><div class="msg assistant" data-id="e110">working</div></div>';
  const htmlV2 = '<div class="say"><div class="msg assistant" data-id="e110">idle</div></div>';
  const htmlOther = '<div class="say"><div class="msg assistant" data-id="e111">other</div></div>';

  const makeRowEl = (id, sig) => {
    const row = makeNode("DIV", { classes: ["say"], dataset: { rowKey: `msg:${id}`, rowSig: sig } });
    makeNode("DIV", { classes: ["msg", "assistant"], dataset: { id }, parent: row });
    return row;
  };
  builders.set(htmlV1, () => makeRowEl("e110", htmlV1));
  builders.set(htmlV2, () => makeRowEl("e110", htmlV2));
  builders.set(htmlOther, () => makeRowEl("e111", htmlOther));

  rows.patchThreadRows(box, [
    { key: "msg:e110", sig: htmlV1, html: htmlV1 },
    { key: "msg:e111", sig: htmlOther, html: htmlOther },
  ]);
  // User taps e110 on mobile to expand its action bar.
  box.children[0].querySelector(".msg").classList.add("show-time");

  // Background SSE updates worker status dot inside e110 -> row signature changes.
  const changed = rows.patchThreadRows(box, [
    { key: "msg:e110", sig: htmlV2, html: htmlV2 },
    { key: "msg:e111", sig: htmlOther, html: htmlOther },
  ]);
  assert.ok(changed.has("msg:e110"), "e110 row was replaced");
  assert.equal(box.children[0].querySelector(".msg").classList.contains("show-time"), true,
    "expanded .show-time must survive row replacement in patchThreadRows");
  assert.equal(box.children[1].querySelector(".msg").classList.contains("show-time"), false,
    "unexpanded sibling row must stay collapsed");
});

test("mobile expanded state persists across full DOM rebuilds in #super-thread and #run-thread until outside tap or close", () => {
  const { root, document, exports } = loadActions({ noHover: true });
  assert.equal(typeof exports.syncExpandedMsgActs, "function", "syncExpandedMsgActs must be exported");
  assert.equal(typeof exports.clearExpandedMsgActs, "function", "clearExpandedMsgActs must be exported");

  const vDuomu = makeNode("DIV", { id: "v-duomu", parent: root });
  const superThread = makeNode("DIV", { id: "super-thread", parent: vDuomu });
  const addSay = (thread, id) => {
    const say = makeNode("DIV", { classes: ["say"], parent: thread });
    const msg = makeNode("DIV", { classes: ["msg", "assistant"], dataset: { id }, parent: say });
    const p = makeNode("P", { parent: msg });
    return { say, msg, p };
  };
  let m1 = addSay(superThread, "e110");
  let m2 = addSay(superThread, "e111");

  // Tap e110 to expand.
  document.emit("click", { target: m1.p });
  assert.equal(m1.msg.classList.contains("show-time"), true);

  // Full DOM replacement (hard replace fallback in patchThreadRows).
  superThread.replaceChildren();
  m1 = addSay(superThread, "e110");
  m2 = addSay(superThread, "e111");
  exports.syncExpandedMsgActs(superThread);
  assert.equal(m1.msg.classList.contains("show-time"), true, "e110 stays expanded after full rebuild");
  assert.equal(m2.msg.classList.contains("show-time"), false);

  // Tap another message (e111) switches expanded state.
  document.emit("click", { target: m2.p });
  assert.equal(m1.msg.classList.contains("show-time"), false);
  assert.equal(m2.msg.classList.contains("show-time"), true);

  // Rebuild again -> e111 stays expanded, e110 stays collapsed.
  superThread.replaceChildren();
  m1 = addSay(superThread, "e110");
  m2 = addSay(superThread, "e111");
  exports.syncExpandedMsgActs(superThread);
  assert.equal(m1.msg.classList.contains("show-time"), false);
  assert.equal(m2.msg.classList.contains("show-time"), true);

  // Tap outside collapses and clears state; next rebuild must NOT resurrect it.
  document.emit("click", { target: vDuomu });
  assert.equal(m2.msg.classList.contains("show-time"), false);
  superThread.replaceChildren();
  m1 = addSay(superThread, "e110");
  m2 = addSay(superThread, "e111");
  exports.syncExpandedMsgActs(superThread);
  assert.equal(m2.msg.classList.contains("show-time"), false);

  // Reply/topic drawer (#run-thread): persists across replaceThread, clears on close.
  const runView = makeNode("DIV", { id: "run-view", parent: root });
  const runThread = makeNode("DIV", { id: "run-thread", parent: runView });
  let r1 = addSay(runThread, "e200");
  document.emit("click", { target: r1.p });
  assert.equal(r1.msg.classList.contains("show-time"), true);

  runThread.replaceChildren();
  r1 = addSay(runThread, "e200");
  exports.syncExpandedMsgActs(runThread);
  assert.equal(r1.msg.classList.contains("show-time"), true, "#run-thread msg stays expanded after replaceThread");

  exports.clearExpandedMsgActs("run-thread");
  runThread.replaceChildren();
  r1 = addSay(runThread, "e200");
  exports.syncExpandedMsgActs(runThread);
  assert.equal(r1.msg.classList.contains("show-time"), false, "closing drawer clears run-thread expanded state");
});

test("non-main session (#thread and #x-thread) expanded state survives snapshot replacement and clears on session switch", () => {
  const { root, document, shared, exports, virtualId } = loadActions({ noHover: true });
  const thread = makeNode("DIV", { id: "thread", parent: root });

  const renderSide = (msgs) => {
    thread._renderedMsgs = msgs;
    thread.replaceChildren();
    return msgs.map((m) => {
      const wrap = makeNode("DIV", {
        classes: m.kind === "user" ? ["ext-msg-wrap", "is-user"] : ["ext-msg-wrap"],
        parent: thread,
      });
      const msg = makeNode("DIV", {
        classes: ["msg", m.kind],
        dataset: { id: virtualId(m) },
        parent: wrap,
      });
      return { wrap, msg };
    });
  };

  const initialMsgs = [
    { kind: "user", text: "帮我看一下日志", at: 1700000001000 },
    { kind: "assistant", text: "正在查看", at: 1700000002000 },
  ];
  let nodes = renderSide(initialMsgs);
  document.emit("click", { target: nodes[0].msg });
  assert.equal(nodes[0].msg.classList.contains("show-time"), true);

  // 1) Earlier page prepended (shift = 1, original msg object reused).
  const withEarlier = [{ kind: "user", text: "更早消息", at: 1700000000000 }, ...initialMsgs];
  nodes = renderSide(withEarlier);
  exports.syncExpandedMsgActs(thread, { msgs: withEarlier, shift: 1 });
  assert.equal(nodes[1].msg.classList.contains("show-time"), true, "survives earlier prepend");

  // 2) Full snapshot / reconnect creates fresh JS objects -> brand new virtualIds!
  const snapshotMsgs = JSON.parse(JSON.stringify(withEarlier));
  nodes = renderSide(snapshotMsgs);
  exports.syncExpandedMsgActs(thread, { msgs: snapshotMsgs, shift: 0 });
  assert.equal(nodes[1].msg.classList.contains("show-time"), true,
    "survives full snapshot with fresh objects and new virtualIds");
  assert.equal(nodes[0].msg.classList.contains("show-time"), false);

  // 3) If the expanded message disappears from a non-empty render, clear state
  //    so a later message with the same text does not resurrect .show-time.
  const withoutExpanded = [
    { kind: "user", text: "另一条消息", at: 1700000003000 },
  ];
  nodes = renderSide(withoutExpanded);
  exports.syncExpandedMsgActs(thread, { msgs: withoutExpanded, shift: 0 });
  assert.equal(nodes[0].msg.classList.contains("show-time"), false);
  const laterSameText = [
    { kind: "user", text: "帮我看一下日志", at: 1700000001000 },
  ];
  nodes = renderSide(laterSameText);
  exports.syncExpandedMsgActs(thread, { msgs: laterSameText, shift: 0 });
  assert.equal(nodes[0].msg.classList.contains("show-time"), false,
    "cleared state must not resurrect onto a later same-text message");

  // 4) Switching to another pane session clears state instead of expanding a message there.
  nodes = renderSide(withEarlier);
  document.emit("click", { target: nodes[1].msg });
  assert.equal(nodes[1].msg.classList.contains("show-time"), true);
  shared.current = "w9:p1";
  const otherPaneMsgs = JSON.parse(JSON.stringify(withEarlier));
  nodes = renderSide(otherPaneMsgs);
  exports.syncExpandedMsgActs(thread, { msgs: otherPaneMsgs, shift: 0 });
  assert.equal(nodes[1].msg.classList.contains("show-time"), false,
    "switching pane must not carry expanded state into another session");
});

test("tapping a button inside .msg-acts keeps expanded state across the resulting re-render", () => {
  const { root, document, exports } = loadActions({ noHover: true });
  const vDuomu = makeNode("DIV", { id: "v-duomu", parent: root });
  const superThread = makeNode("DIV", { id: "super-thread", parent: vDuomu });
  const build = () => {
    superThread.replaceChildren();
    const say = makeNode("DIV", { classes: ["say"], parent: superThread });
    const msg = makeNode("DIV", { classes: ["msg", "assistant"], dataset: { id: "e55" }, parent: say });
    const p = makeNode("P", { parent: msg });
    const acts = makeNode("DIV", { classes: ["msg-acts"], parent: msg });
    const pinBtn = makeNode("BUTTON", { classes: ["pin-btn"], parent: acts });
    return { msg, p, pinBtn };
  };
  let row = build();
  document.emit("click", { target: row.p });
  assert.equal(row.msg.classList.contains("show-time"), true);

  // Tapping pin button inside .msg-acts must not clear expandedMsg before renderSuper runs.
  document.emit("click", { target: row.pinBtn });
  assert.equal(row.msg.classList.contains("show-time"), true);

  // Re-render triggered by pin toggle rebuilds the row; expanded state is restored.
  row = build();
  exports.syncExpandedMsgActs(superThread);
  assert.equal(row.msg.classList.contains("show-time"), true);
});

test("desktop hover mode never sets .show-time on click", () => {
  const { root, document, exports } = loadActions({ noHover: false });
  const vDuomu = makeNode("DIV", { id: "v-duomu", parent: root });
  const superThread = makeNode("DIV", { id: "super-thread", parent: vDuomu });
  const say = makeNode("DIV", { classes: ["say"], parent: superThread });
  const msg = makeNode("DIV", { classes: ["msg", "assistant"], dataset: { id: "e1" }, parent: say });

  document.emit("click", { target: msg });
  assert.equal(msg.classList.contains("show-time"), false);
  exports.syncExpandedMsgActs?.(superThread);
  assert.equal(msg.classList.contains("show-time"), false);
});
