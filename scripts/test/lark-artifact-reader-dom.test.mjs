import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import path from "node:path";
import vm from "node:vm";

const here = path.dirname(fileURLToPath(import.meta.url));
const web = path.resolve(here, "../../web");

/* Minimal DOM sufficient for the reader controller's mount/render/event
 * paths. innerHTML is kept as a string; querySelector returns stable child
 * stubs so render() can wire scroll/cell/title nodes without an HTML parser. */
class FakeNode {
  constructor(tagName = "div") {
    this.tagName = String(tagName).toUpperCase();
    this.attributes = {};
    this.dataset = {};
    this.children = [];
    this.listeners = {};
    this.classList = { add() {}, remove() {}, contains() { return false; }, toggle() {} };
    this.style = {};
    this.hidden = false;
    this.open = false;
    this.scrollTop = 0;
    this.scrollLeft = 0;
    this.textContent = "";
    this.innerHTML = "";
    this.isConnected = true;
    this.href = "";
    this.clicked = 0;
  }
  setAttribute(k, v) { this.attributes[k] = String(v); }
  getAttribute(k) { return k in this.attributes ? this.attributes[k] : null; }
  hasAttribute(k) { return k in this.attributes; }
  removeAttribute(k) { delete this.attributes[k]; }
  addEventListener(type, fn) { (this.listeners[type] ||= []).push(fn); }
  removeEventListener() {}
  appendChild(child) { this.children.push(child); return child; }
  remove() { this.isConnected = false; }
  focus() {}
  click() { this.clicked++; }
  scrollTo() {}
  showModal() { this.open = true; }
  close() { this.open = false; }
  querySelector() { return this._child || (this._child = new FakeNode()); }
  querySelectorAll() { return []; }
  closest() { return null; }
  contains() { return true; }
  getBoundingClientRect() {
    return { top: 100, bottom: 200, left: 0, right: 300, width: 300, height: 100 };
  }
}

function loadReaderHarness(options = {}) {
  const body = new FakeNode("body");
  const observed = [];
  const created = [];
  const documentStub = {
    body,
    createElement(tag) {
      const node = new FakeNode(tag);
      created.push(node);
      return node;
    },
    addEventListener(type, fn) { if (options.docListeners) (options.docListeners[type] ||= []).push(fn); },
    querySelector(selector) { return options.nodes?.[selector] || null; },
    querySelectorAll() { return []; },
  };
  const sandbox = {
    document: documentStub,
    MutationObserver: class {
      constructor(fn) { this.fn = fn; }
      observe(target, opts) { observed.push({ target, opts, fn: this.fn }); }
      disconnect() {}
    },
    matchMedia: () => ({ matches: false, addEventListener() {}, removeEventListener() {} }),
    requestAnimationFrame: options.rafNow ? (fn) => { fn(); return 0; } : (fn) => 0,
    CSS: { escape: (v) => String(v) },
    URL, URLSearchParams, AbortController,
    console,
    setTimeout, clearTimeout,
    fetch: async () => { throw new Error("fetch should not be used when api is configured"); },
  };
  const context = vm.createContext(sandbox);
  for (const name of [
    "app-lark-artifact-core.js",
    "app-lark-artifact-store.js",
    "app-lark-artifact-view.js",
    "app-lark-artifact-launch.js",
    "app-lark-artifact-reader.js",
  ]) {
    let source = readFileSync(path.join(web, name), "utf8");
    if (name === "app-lark-artifact-reader.js") {
      source = source.replace("globalThis.collieLarkReader = {",
        "globalThis.__testDefaultLoadMessage = defaultLoadMessage;\n  globalThis.collieLarkReader = {");
    }
    vm.runInContext(source, context, { filename: name });
  }
  return {
    context, body, created, observed,
    get root() { return body.children.find((n) => n.id === "lark-artifact-reader") || null; },
  };
}

function sheetResponse(over = {}) {
  return {
    artifact: "a", share: "s", kind: "sheet", format: "csv",
    url: "https://team.feishu.cn/sheets/s1?range=A1:H2",
    browser_url: "https://team.feishu.cn/sheets/s1?range=A1:H2&lk_jump_to_browser=true",
    app_url: "https://applink.feishu.cn/client/docs/open?url=x",
    desktop_app_url: "https://team.feishu.cn/sheets/s1?range=A1:H2",
    title: "分工表", content: "[row=1] A,B\n[row=2] 1,2",
    row_indices: [1, 2], col_indices: ["A", "B"],
    location: { sheet_id: "t", sheet_title: "分工", requested_range: "A1:B2", actual_range: "A1:B2" },
    ...over,
  };
}

function clickHandler(root, hit) {
  const handler = root.listeners.click[0];
  return handler({ target: { closest: () => hit } });
}

function hitWith(attr) {
  const hit = new FakeNode("button");
  hit.setAttribute(attr, "");
  return hit;
}

test("controller mounts, renders after load and retries through the exported store open", async () => {
  const h = loadReaderHarness();
  const reader = h.context.collieLarkReader;
  assert.ok(reader);
  let calls = 0;
  reader.configure({
    api: async () => {
      calls++;
      if (calls === 1) throw Object.assign(new Error("boom"), { status: 500 });
      return sheetResponse();
    },
  });
  await reader.openTask({ task: "t.md", artifact: "a", share: "s" });
  assert.equal(calls, 1);
  assert.equal(reader._store.tabs.size, 0);
  assert.equal(h.root.hidden, false);

  const retryHit = hitWith("data-lk-retry");
  await clickHandler(h.root, retryHit);
  assert.equal(calls, 2);
  assert.equal(reader._store.tabs.size, 1);
  assert.match(h.root.querySelector("[data-lk-body]").innerHTML, /lk-grid/);
});

test("controller close clears tabs and hides the surface", async () => {
  const h = loadReaderHarness();
  const reader = h.context.collieLarkReader;
  const visibility = [];
  reader.configure({
    api: async () => sheetResponse(),
    onVisibility: (visible, root) => visibility.push([visible, root === h.root]),
  });
  await reader.openTask({ task: "t.md", artifact: "a", share: "s" });
  assert.equal(reader._store.tabs.size, 1);
  assert.deepEqual(visibility, [[true, true]]);
  await clickHandler(h.root, hitWith("data-lk-close"));
  assert.equal(reader._store.tabs.size, 0);
  assert.equal(reader.state().visible, false);
  assert.equal(h.root.hidden, true);
  assert.deepEqual(visibility, [[true, true], [false, true]]);
});

test("message close restores its actual scroll container only by the visible gap", async () => {
  const h = loadReaderHarness();
  const reader = h.context.collieLarkReader;
  reader.configure({ api: async () => sheetResponse() });
  const container = {
    scrollTop: 100,
    getBoundingClientRect: () => ({ top: 0, bottom: 250 }),
  };
  let focused = false;
  const opener = {
    isConnected: true,
    closest: (selector) => selector.startsWith(".conv-msgs") ? container : null,
    getBoundingClientRect: () => ({ top: 220, bottom: 300 }),
    focus: () => { focused = true; },
  };
  await reader.openTask({ task: "t.md", artifact: "a", share: "s", opener });
  reader.close();
  assert.equal(container.scrollTop, 150);
  assert.equal(focused, true);

  container.scrollTop = 150;
  opener.getBoundingClientRect = () => ({ top: 100, bottom: 200 });
  await reader.openTask({ task: "t.md", artifact: "a", share: "s", opener });
  reader.close();
  assert.equal(container.scrollTop, 150);
});

test("a failed additional tab keeps the old body and shows a retryable error", async () => {
  const h = loadReaderHarness();
  const reader = h.context.collieLarkReader;
  let calls = 0;
  reader.configure({
    api: async () => {
      calls++;
      if (calls > 1) throw Object.assign(new Error("denied"), { status: 403 });
      return sheetResponse();
    },
  });
  await reader.openTask({ task: "t.md", artifact: "a", share: "s" });
  await reader.openTask({ task: "t.md", artifact: "b", share: "s2" });
  assert.equal(reader._store.tabs.size, 1);
  assert.equal(reader._store.current().key, reader._store.order[0]);
  const html = h.root.querySelector("[data-lk-body]").innerHTML;
  assert.match(html, /lk-error-inline/);
  assert.match(html, /无权读取/);
  assert.match(html, /data-lk-retry/);
  assert.match(html, /lk-grid/);
});

test("retry uses the late failed request rather than the newest successful tab", async () => {
  const h = loadReaderHarness();
  const reader = h.context.collieLarkReader;
  let rejectD, failD = true;
  reader.configure({
    api: (body) => {
      if (body.artifact === "d" && failD) return new Promise((_, reject) => { rejectD = reject; });
      return Promise.resolve(sheetResponse({ artifact: body.artifact, share: body.share }));
    },
  });
  const pendingD = reader.openTask({ task: "t.md", artifact: "d", share: "sd" });
  await reader.openTask({ task: "t.md", artifact: "e", share: "se" });
  failD = false;
  rejectD(Object.assign(new Error("denied"), { status: 403 }));
  await pendingD;
  assert.equal(reader._store.current().response.artifact, "e");
  assert.equal(reader._store.tabs.size, 1);

  await clickHandler(h.root, hitWith("data-lk-retry"));
  assert.equal(reader._store.current().response.artifact, "d");
  assert.equal(reader._store.tabs.size, 2);
});

test("empty external_artifacts gate clears the open reader through the controller", async () => {
  const h = loadReaderHarness();
  const reader = h.context.collieLarkReader;
  reader.configure({ api: async () => sheetResponse() });
  await reader.openTask({ task: "t.md", artifact: "a", share: "s" });
  assert.equal(reader.applyExternalArtifacts([]), "cleared");
  assert.equal(reader._store.tabs.size, 0);
  assert.equal(h.root.hidden, true);
});

test("live extension bundle enables, disables and uninstalls the reader gate", async () => {
  const h = loadReaderHarness();
  const reader = h.context.collieLarkReader;
  let calls = 0;
  reader.configure({ api: async () => { calls++; return sheetResponse(); } });
  const state = (id, enabled) => [{ manifest: { id }, setting: { enabled } }];
  reader.applyExtensionState(state("larkx", false));
  await reader.openTask({ task: "t.md", artifact: "a", share: "s" });
  assert.equal(calls, 0);
  assert.equal(reader.state().visible, false);

  reader.applyExtensionState(state("larkx", true));
  await reader.openTask({ task: "t.md", artifact: "a", share: "s" });
  assert.equal(calls, 1);
  assert.equal(reader._store.tabs.size, 1);

  reader.applyExtensionState(state("other", true));
  assert.equal(reader._store.tabs.size, 0);
  assert.equal(reader._store.isEnabled(), false);
  await reader.openTask({ task: "t.md", artifact: "a", share: "s" });
  assert.equal(calls, 1);
});

test("a stale non-empty task response cannot override live extension disable", async () => {
  const h = loadReaderHarness();
  const reader = h.context.collieLarkReader;
  let calls = 0;
  reader.configure({ api: async () => { calls++; return sheetResponse(); } });
  reader.applyExtensionState([{ manifest: { id: "larkx" }, setting: { enabled: false } }]);
  reader.applyExternalArtifacts([{ id: "old", shares: [{ id: "share" }] }]);
  assert.equal(reader._store.isEnabled(), false);
  await reader.openTask({ task: "t.md", artifact: "old", share: "share" });
  assert.equal(calls, 0);
  assert.equal(reader.state().visible, false);
});

test("message entry enhancement can be recreated after disable and re-enable", () => {
  const h = loadReaderHarness();
  const reader = h.context.collieLarkReader;
  const anchor = new FakeNode("a");
  anchor.href = "https://team.feishu.cn/docx/doc1";
  anchor.closest = () => ({ getAttribute: () => "larkx:chat" });
  const delivery = new FakeNode("section");
  const inserted = [];
  anchor.insertAdjacentElement = (_, button) => { inserted.push(button); };
  h.context.document.querySelectorAll = (selector) => {
    if (selector === ".lk-read-inline") return inserted.filter((button) => button.isConnected);
    if (selector === '[data-lark-enhanced="1"]') return anchor.dataset.larkEnhanced ? [anchor] : [];
    if (selector === ".lk-delivery") return [delivery];
    return [anchor];
  };
  reader.setInlineEnabled(true);
  reader.enhanceInline(h.context.document);
  assert.equal(inserted.length, 1);
  reader.setInlineEnabled(false);
  assert.equal(anchor.dataset.larkEnhanced, undefined);
  assert.equal(inserted[0].isConnected, false);
  assert.equal(delivery.hidden, true);
  reader.setInlineEnabled(true);
  reader.enhanceInline(h.context.document);
  assert.equal(inserted.length, 2);
  assert.equal(delivery.hidden, false);
});

test("desktop web-only APP button requests the URL then asks browser choice", async () => {
  const h = loadReaderHarness();
  const reader = h.context.collieLarkReader;
  reader.configure({ api: async () => sheetResponse(), narrow: () => false });
  await reader.openTask({ task: "t.md", artifact: "a", share: "s" });
  await clickHandler(h.root, hitWith("data-lk-app"));
  const dialog = h.body.children.find((n) => n.className === "lk-launch");
  assert.ok(dialog, "launch dialog mounted");
  assert.equal(dialog.open, true);
  // The best-effort open uses the raw desktop URL (no forced-browser flag).
  const requested = h.created.filter((n) => n.tagName === "A" && n.clicked > 0);
  assert.equal(requested.length, 1);
  assert.equal(requested[0].href, "https://team.feishu.cn/sheets/s1?range=A1:H2");
  // Choosing the dialog's browser action opens the independent jump URL.
  dialog.querySelector("[data-lk-launch-browser]").onclick();
  const browser = h.created.filter((n) => n.tagName === "A" && n.clicked > 0).at(-1);
  assert.match(browser.href, /lk_jump_to_browser=true/);
  // The sheet position is untouched by the launch flow.
  assert.equal(reader._store.current().cell, "A1");
});

test("mobile APP button uses the app link while browser button stays independent", async () => {
  const h = loadReaderHarness();
  const reader = h.context.collieLarkReader;
  reader.configure({ api: async () => sheetResponse(), narrow: () => true });
  await reader.openTask({ task: "t.md", artifact: "a", share: "s" });
  await clickHandler(h.root, hitWith("data-lk-app"));
  const anchors = h.created.filter((n) => n.tagName === "A");
  const launched = anchors.find((a) => a.clicked > 0);
  assert.ok(launched);
  assert.match(launched.href, /^https:\/\/applink\.feishu\.cn\//);

  await clickHandler(h.root, hitWith("data-lk-web"));
  const browser = h.created.filter((n) => n.tagName === "A" && n.clicked > 0).at(-1);
  assert.match(browser.href, /lk_jump_to_browser=true/);
  assert.notEqual(browser.href, launched.href);
});

test("default source loader never reports unavailable history as a deleted message", async () => {
  for (const flags of [{ history_unavailable: true }, { history_connecting: true }]) {
    const h = loadReaderHarness();
    h.context.fetch = async () => ({ ok: true, json: async () => ({ msgs: [], history: { next: "" }, ...flags }) });
    await assert.rejects(h.context.__testDefaultLoadMessage("larkx:chat", "om1"), /history/i);
  }
});

test("default source loader reports a remaining cursor at the page limit", async () => {
  const h = loadReaderHarness();
  let calls = 0;
  h.context.fetch = async () => {
    calls++;
    return { ok: true, json: async () => ({ msgs: [], history: { next: `cursor-${calls}` } }) };
  };
  await assert.rejects(h.context.__testDefaultLoadMessage("larkx:chat", "om-old"), /page|history/i);
  assert.equal(calls, 12);
});

test("default source loader returns null only after complete pagination and finds mounted API messages", async () => {
  const h = loadReaderHarness();
  let calls = 0;
  h.context.fetch = async () => {
    calls++;
    return { ok: true, json: async () => ({ msgs: [], history: { next: "" } }) };
  };
  assert.equal(await h.context.__testDefaultLoadMessage("larkx:chat", "om-missing"), null);
  assert.equal(calls, 1);

  h.context.fetch = async () => ({ ok: true, json: async () => ({ msgs: [{ id: "om1" }], history: { next: "" } }) });
  assert.deepEqual(await h.context.__testDefaultLoadMessage("larkx:chat", "om1"), { id: "om1" });
});

// An anchor rendered in a conversation card, recording the buttons placed after it.
function inboxAnchor(href, conv) {
  const anchor = new FakeNode("a");
  anchor.href = href;
  anchor.closest = (selector) => (selector === ".conv-card" ? { getAttribute: () => conv } : null);
  anchor.inserted = [];
  anchor.insertAdjacentElement = (_, button) => { anchor.inserted.push(button); };
  return anchor;
}

test("C14-05: inline enhancement watches only the inbox host", () => {
  const autoBody = new FakeNode("div");
  const anchor = inboxAnchor("https://team.feishu.cn/docx/doc1", "larkx:chat");
  const detail = new FakeNode("div");
  detail.querySelectorAll = () => [anchor];
  const h = loadReaderHarness({ nodes: { "#auto-body": autoBody, "#inbox-detail": detail }, rafNow: true });
  assert.equal(h.observed.length, 1);
  assert.equal(h.observed[0].target, autoBody, "the observer must not watch the whole document body");
  h.context.collieLarkReader.setInlineEnabled(true);
  h.observed[0].fn();
  assert.equal(anchor.inserted.length, 1);
});

test("C14-05: only readable links in Feishu conversations get the inline read button", () => {
  const h = loadReaderHarness();
  const reader = h.context.collieLarkReader;
  const anchors = {
    larkDoc: inboxAnchor("https://team.feishu.cn/docx/doc1", "larkx:chat"),
    larkWiki: inboxAnchor("https://team.feishu.cn/wiki/w1", "larkx:chat"),
    trailingSlash: inboxAnchor("https://team.feishu.cn/wiki/w1/", "larkx:chat"),
    wechat: inboxAnchor("https://team.feishu.cn/docx/doc1", "wechat:chat"),
    bot: inboxAnchor("https://team.feishu.cn/sheets/s1", "lark_bot:chat"),
    legacyDocs: inboxAnchor("https://team.feishu.cn/docs/doc1", "larkx:chat"),
    editPath: inboxAnchor("https://team.feishu.cn/docx/doc1/edit", "larkx:chat"),
  };
  const root = new FakeNode("div");
  root.querySelectorAll = () => Object.values(anchors);
  reader.setInlineEnabled(true);
  reader.enhanceInline(root);
  const withButton = Object.entries(anchors).filter(([, a]) => a.inserted.length).map(([name]) => name);
  assert.deepEqual(withButton, ["larkDoc", "larkWiki"]);
});

test("Feishu links in Collie chat entries open in the reader only with larkx on", async () => {
  const docListeners = {};
  const h = loadReaderHarness({ docListeners });
  const reader = h.context.collieLarkReader;
  const bodies = [];
  reader.configure({ api: async (body) => { bodies.push(body); return sheetResponse({ kind: "docx", format: "xml", content: "<p>x</p>" }); } });
  const doc = "https://team.feishu.cn/docx/doc1?from=chat";
  const anchor = (href, { surface = true, entry = "e7", lark = true } = {}) => {
    const a = new FakeNode("a");
    a.setAttribute("href", href);
    if (lark) Object.assign(a.dataset, { larkUrl: href, larkKind: "docx" });
    a.closest = (sel) => {
      if (sel === "a[href]") return a;
      if (sel === "#super-thread, #run-thread") return surface ? {} : null;
      if (sel === ".msg.assistant[data-id]") return entry ? { getAttribute: () => entry } : null;
      return null;
    };
    return a;
  };
  const click = (a, extra = {}) => {
    const ev = { target: a, button: 0, defaultPrevented: false, prevented: false,
      preventDefault() { this.prevented = true; }, stopPropagation() {}, ...extra };
    for (const fn of docListeners.click) fn(ev);
    return ev.prevented;
  };

  assert.equal(reader.extensionKnown(), false);
  assert.equal(click(anchor(doc)), false, "unknown larkx state keeps the plain link");
  reader.applyExtensionState([{ manifest: { id: "larkx" }, setting: { enabled: true } }]);
  assert.equal(reader.extensionKnown(), true);
  assert.equal(click(anchor(doc)), true);
  await new Promise((r) => setTimeout(r, 0));
  assert.deepEqual(JSON.parse(JSON.stringify(bodies)), [{ entry: "e7", url: doc }]);
  assert.equal(reader.state().tabs[0].source.kind, "entry");

  // In-text links carry no data attributes: the raw href is the URL.
  assert.equal(click(anchor("https://team.feishu.cn/wiki/wik1", { lark: false })), true);
  for (const [a, extra] of [
    [anchor(doc, { surface: false })], [anchor(doc, { entry: "" })],
    [anchor("https://team.feishu.cn/base/bas1")], [anchor("https://example.com/docx/doc1")],
    [anchor(doc), { metaKey: true }], [anchor(doc), { button: 1 }],
  ]) assert.equal(click(a, extra), false);

  reader.applyExtensionState([{ manifest: { id: "larkx" }, setting: { enabled: false } }]);
  assert.equal(click(anchor(doc)), false, "larkx off degrades to the link");
});
