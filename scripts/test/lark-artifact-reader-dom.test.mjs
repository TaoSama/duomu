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
    listeners: {},
    addEventListener(type, fn) { (this.listeners[type] ||= []).push(fn); },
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
    "app-sheet-grid.js",
    "app-lark-artifact-core.js",
    "app-lark-artifact-doc.js",
    "app-lark-artifact-sheet.js",
    "app-lark-artifact-store.js",
    "app-lark-artifact-lookup.js",
    "app-lark-artifact-view.js",
    "app-lark-artifact-launch.js",
    "app-lark-artifact-reader.js",
  ]) {
    let source = readFileSync(path.join(web, name), "utf8");
    if (name === "app-lark-artifact-reader.js") {
      source = source.replace("globalThis.duomuLarkReader = {",
        "globalThis.__testDefaultLoadMessage = defaultLoadMessage;\n  globalThis.duomuLarkReader = {");
    }
    vm.runInContext(source, context, { filename: name });
  }
  return {
    context, body, created, observed, document: documentStub,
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
  const reader = h.context.duomuLarkReader;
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

test("an image that fails to load is replaced by its Feishu placeholder", async () => {
  const h = loadReaderHarness();
  const reader = h.context.duomuLarkReader;
  reader.configure({ api: async () => sheetResponse() });
  await reader.openTask({ task: "t.md", artifact: "a", share: "s" });
  const onError = h.root.listeners.error[0];
  const placeholder = { marker: "ph" };
  let replaced = null;
  const fig = {
    querySelector: (sel) => sel === "template[data-lk-fallback]" ? { content: { cloneNode: () => placeholder } } : null,
    replaceWith: (node) => { replaced = node; },
  };
  onError({ target: { matches: (sel) => sel === "img[data-lk-media]", closest: () => fig } });
  assert.equal(replaced, placeholder);
  replaced = null;
  onError({ target: { matches: () => false, closest: () => fig } });
  assert.equal(replaced, null, "other failing elements are left alone");
});

test("controller close clears tabs and hides the surface", async () => {
  const h = loadReaderHarness();
  const reader = h.context.duomuLarkReader;
  const visibility = [];
  reader.configure({
    api: async () => sheetResponse(),
    onVisibility: (visible, root) => visibility.push([visible, root === h.root]),
  });
  await reader.openTask({ task: "t.md", artifact: "a", share: "s" });
  assert.equal(reader._store.tabs.size, 1);
  assert.deepEqual(visibility, [[true, true]]);
  reader.close();
  assert.equal(reader._store.tabs.size, 0);
  assert.equal(reader.state().visible, false);
  assert.equal(h.root.hidden, true);
  assert.deepEqual(visibility, [[true, true], [false, true]]);
});

test("message close restores its actual scroll container only by the visible gap", async () => {
  const h = loadReaderHarness();
  const reader = h.context.duomuLarkReader;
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
  const reader = h.context.duomuLarkReader;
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
  const reader = h.context.duomuLarkReader;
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
  const reader = h.context.duomuLarkReader;
  reader.configure({ api: async () => sheetResponse() });
  await reader.openTask({ task: "t.md", artifact: "a", share: "s" });
  assert.equal(reader.applyExternalArtifacts([]), "cleared");
  assert.equal(reader._store.tabs.size, 0);
  assert.equal(h.root.hidden, true);
});

test("live extension bundle enables, disables and uninstalls the reader gate", async () => {
  const h = loadReaderHarness();
  const reader = h.context.duomuLarkReader;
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
  const reader = h.context.duomuLarkReader;
  let calls = 0;
  reader.configure({ api: async () => { calls++; return sheetResponse(); } });
  reader.applyExtensionState([{ manifest: { id: "larkx" }, setting: { enabled: false } }]);
  reader.applyExternalArtifacts([{ id: "old", shares: [{ id: "share" }] }]);
  assert.equal(reader._store.isEnabled(), false);
  await reader.openTask({ task: "t.md", artifact: "old", share: "share" });
  assert.equal(calls, 0);
  assert.equal(reader.state().visible, false);
});

test("setInlineEnabled toggles delivery visibility and direct link interception without mutating DOM", async () => {
  const h = loadReaderHarness();
  const reader = h.context.duomuLarkReader;
  const reads = [];
  reader.configure({ api: async (body) => { reads.push(body); return sheetResponse(); } });
  const m = buildMessageFixture("larkx:chat", "om_toggle", [
    { cls: "im-link-card", href: "https://team.feishu.cn/docx/doc1" },
  ]);
  const [card] = m.anchors;
  const delivery = new FakeNode("section");
  h.context.document.querySelectorAll = (selector) => selector === ".lk-delivery" ? [delivery] : [];

  reader.setInlineEnabled(true);
  assert.equal(reader.enhanceInline, undefined, "no-op enhanceInline hook removed");
  assert.equal(card.inserted.length, 0, "no inline pill inserted");
  assert.equal(card.card, null, "no book-open wrapper injected on link-card");
  assert.equal(dispatchAnchorClick(h, card).defaultPrevented, true);

  reader.setInlineEnabled(false);
  assert.equal(delivery.hidden, true);
  assert.equal(dispatchAnchorClick(h, card).defaultPrevented, false);

  reader.setInlineEnabled(true);
  assert.equal(delivery.hidden, false);
  assert.equal(dispatchAnchorClick(h, card).defaultPrevented, true);
  await new Promise((r) => setImmediate(r));
  assert.equal(reads.length, 2);
});

function buildMessageFixture(convId, msgId, entries) {
  const conv = new FakeNode("div");
  conv.setAttribute("data-conv-id", convId);
  const msg = new FakeNode("li");
  msg.setAttribute("data-msg-id", msgId);
  const anchors = [];
  for (const spec of entries) {
    const a = new FakeNode("a");
    a.href = spec.href;
    a.className = spec.cls ?? "im-rich-link";
    const classes = () => a.className.split(/\s+/).filter(Boolean);
    a.matches = (sel) => sel.split(",").map((s) => s.trim()).some((part) => {
      if (part.startsWith(".")) return classes().includes(part.slice(1));
      return false;
    });
    a.closest = (sel) => {
      if (sel === ".im-link-ext") return spec.extTarget ? a : null;
      if (sel === "a[href]") return a;
      if (sel === ".conv-card" || sel === "[data-conv-id]") return conv;
      if (sel === "[data-msg-id]") return msg;
      if (sel === ".im-forward-entry") return spec.forwardEntry || null;
      if (sel === "dialog.im-forward-dialog[open]") return spec.forwardDialog || null;
      if (sel === "button") return spec.insideButton ? new FakeNode("button") : null;
      if (sel === ".im-content, .conv-bubble") return spec.inContent === false ? null : msg;
      return null;
    };
    a.inserted = [];
    a.card = null;
    a.nextElementSibling = null;
    a.insertAdjacentElement = (_, button) => {
      a.inserted.push(button);
      a.nextElementSibling = button;
    };
    a.replaceWith = (card) => {
      a.card = card;
      card.append = (...children) => card.children.push(...children);
      card.querySelector = () => a;
      card.replaceWith = () => { a.card = null; };
    };
    anchors.push(a);
  }
  return { conv, msg, anchors };
}

function dispatchAnchorClick(h, anchor, extra = {}) {
  const event = {
    target: anchor,
    button: 0,
    defaultPrevented: false,
    metaKey: false,
    ctrlKey: false,
    shiftKey: false,
    altKey: false,
    stopped: false,
    preventDefault() { this.defaultPrevented = true; },
    stopPropagation() { this.stopped = true; },
    ...extra,
  };
  h.document.listeners.click[0](event);
  return event;
}

test("neither inline links nor link-cards inject extra reader buttons", () => {
  const h = loadReaderHarness();
  const reader = h.context.duomuLarkReader;
  const m = buildMessageFixture("larkx:group1", "om_post_1", [
    { cls: "im-rich-link", href: "https://EXAMPLE.larkoffice.com/docx/DocSame123?from=from_copylink" },
    { cls: "url", href: "https://example.feishu.cn/wiki/WikiPlain01" },
    { cls: "", href: "https://example.feishu.cn/docx/BotCardDoc01" },
    { cls: "btn small im-action primary", href: "https://example.feishu.cn/docx/BotCardDoc01?diff=1" },
    { cls: "im-link-card", href: "https://example.feishu.cn/docx/DocSame123" },
    { cls: "im-link-card", href: "https://example.feishu.cn/base/BitableCard01" },
    { cls: "im-link-card", href: "https://example.feishu.cn/slides/SlidesCard01" },
  ]);
  reader.setInlineEnabled(true);

  for (const a of m.anchors) {
    assert.equal(a.inserted.length, 0, "no inline pill may be injected");
    assert.equal(a.card, null, "no book-open wrapper may be injected on cards");
  }
});

test("clicking readable inline links and doc cards opens reader; external icon, unreadable cards, card buttons & modifiers stay native", async () => {
  const h = loadReaderHarness();
  const reader = h.context.duomuLarkReader;
  const reads = [];
  reader.configure({ api: async (body) => { reads.push(body); return sheetResponse(); } });
  const forwardDialog = new FakeNode("dialog");
  forwardDialog.open = true;
  let closedForward = 0;
  forwardDialog.close = () => { closedForward++; forwardDialog.open = false; };

  const m = buildMessageFixture("larkx:bot1", "om_bot_1", [
    { cls: "", href: "https://example.feishu.cn/docx/DocBot01" },
    { cls: "im-rich-link", href: "https://example.feishu.cn/sheets/SheetSub?sheet=B&range=B2" },
    { cls: "url", href: "https://example.feishu.cn/wiki/WikiPlain#heading1" },
    { cls: "im-rich-link", href: "https://example.feishu.cn/docx/DocInForward", forwardDialog },
    { cls: "im-link-card", href: "https://example.feishu.cn/docx/DocCard01" },
    { cls: "im-link-card", href: "https://example.feishu.cn/wiki/WikiCard02" },
    { cls: "im-link-card", href: "https://example.feishu.cn/sheets/SheetCard03" },
    { cls: "im-link-card", href: "https://example.feishu.cn/docx/DocCardExt", extTarget: true },
    { cls: "im-link-card", href: "https://example.feishu.cn/base/BitableCard" },
    { cls: "im-link-card", href: "https://example.feishu.cn/slides/SlidesCard" },
    { cls: "btn small im-action primary", href: "https://example.feishu.cn/docx/DocBot01?diff=42" },
    { cls: "im-rich-link", href: "https://example.feishu.cn/base/BitableUnreadable" },
    { cls: "im-rich-link", href: "https://example.feishu.cn:8443/docx/BadPort" },
    { cls: "im-rich-link", href: "https://example.feishu.cn/docx/BadPct?utm_source=%ZZ" },
    { cls: "im-rich-link", href: "https://example.feishu.cn/docx/BadSemi?utm_source=a;b" },
    { cls: "im-rich-link", href: "https://example.feishu.cn/docx/BadFrag#%ZZ" },
    { cls: "url", href: "https://example.feishu.cn/docx/InsideBtn", insideButton: true },
  ]);
  const [
    botLink, richSheet, plainWiki, fwdDoc,
    docCard, wikiCard, sheetCard, docCardExt, bitableCard, slidesCard,
    cardActionBtn, bitable, badPort, badPct, badSemi, badFrag, inBtn,
  ] = m.anchors;

  // When larkx is disabled, readable links and cards fall through to browser default.
  reader.setInlineEnabled(false);
  assert.equal(dispatchAnchorClick(h, botLink).defaultPrevented, false);
  assert.equal(dispatchAnchorClick(h, docCard).defaultPrevented, false);
  assert.equal(reads.length, 0);

  // Enable larkx: readable inline links AND readable doc/wiki/sheet cards open the reader directly.
  reader.setInlineEnabled(true);
  for (const a of [botLink, richSheet, plainWiki, fwdDoc, docCard, wikiCard, sheetCard]) {
    const ev = dispatchAnchorClick(h, a);
    assert.equal(ev.defaultPrevented, true, `expected click on ${a.href} to open reader`);
  }
  await new Promise((r) => setImmediate(r));
  assert.deepEqual(reads.map((r) => r.url), [
    "https://example.feishu.cn/docx/DocBot01",
    "https://example.feishu.cn/sheets/SheetSub?sheet=B&range=B2",
    "https://example.feishu.cn/wiki/WikiPlain#heading1",
    "https://example.feishu.cn/docx/DocInForward",
    "https://example.feishu.cn/docx/DocCard01",
    "https://example.feishu.cn/wiki/WikiCard02",
    "https://example.feishu.cn/sheets/SheetCard03",
  ]);
  assert.equal(closedForward, 1, "opening an inline link from a forward dialog closes the dialog");

  // External-link icon on a card, unreadable cards (bitable/slides), card action button, unreadable URLs, and link inside <button> keep browser default.
  for (const a of [docCardExt, bitableCard, slidesCard, cardActionBtn, bitable, badPort, badPct, badSemi, badFrag, inBtn]) {
    const ev = dispatchAnchorClick(h, a);
    assert.equal(ev.defaultPrevented, false, `click on ${a.className || a.href} must not be hijacked`);
  }

  // Ctrl / Meta / Shift / Alt / middle-click on readable links & cards keep browser default.
  for (const target of [botLink, docCard]) {
    for (const mods of [{ ctrlKey: true }, { metaKey: true }, { shiftKey: true }, { altKey: true }, { button: 1 }]) {
      const ev = dispatchAnchorClick(h, target, mods);
      assert.equal(ev.defaultPrevented, false, `modified click ${JSON.stringify(mods)} must keep browser default`);
    }
  }
  assert.equal(reads.length, 7);
});

test("desktop web-only APP button requests the URL then asks browser choice", async () => {
  const h = loadReaderHarness();
  const reader = h.context.duomuLarkReader;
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

test("mobile APP button uses the app link, and the reader carries no browser button", async () => {
  const h = loadReaderHarness();
  const reader = h.context.duomuLarkReader;
  reader.configure({ api: async () => sheetResponse(), narrow: () => true });
  await reader.openTask({ task: "t.md", artifact: "a", share: "s" });
  await clickHandler(h.root, hitWith("data-lk-app"));
  const anchors = h.created.filter((n) => n.tagName === "A");
  const launched = anchors.find((a) => a.clicked > 0);
  assert.ok(launched);
  assert.match(launched.href, /^https:\/\/applink\.feishu\.cn\//);

  assert.doesNotMatch(h.root.innerHTML, /data-lk-web/); // the host's header links to the browser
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

test("C14-05: reader does not attach a document-wide MutationObserver", () => {
  const autoBody = new FakeNode("div");
  const h = loadReaderHarness({ nodes: { "#auto-body": autoBody }, rafNow: true });
  assert.equal(h.observed.length, 0, "direct click delegation needs no MutationObserver");
});

test("C14-05: only readable links in Feishu conversations open the reader on direct click", () => {
  const h = loadReaderHarness();
  const reader = h.context.duomuLarkReader;
  reader.configure({ api: async () => sheetResponse() });
  const makeLink = (href, conv) => {
    const a = inboxAnchor(href, conv);
    a.matches = (sel) => sel.split(",").map((s) => s.trim()).includes(".im-rich-link");
    a.closest = (sel) => sel === "a[href]" ? a : sel === ".conv-card" ? { getAttribute: () => conv } : null;
    return a;
  };
  const anchors = {
    larkDoc: makeLink("https://team.feishu.cn/docx/doc1", "larkx:chat"),
    larkWiki: makeLink("https://team.feishu.cn/wiki/w1", "larkx:chat"),
    trailingSlash: makeLink("https://team.feishu.cn/wiki/w1/", "larkx:chat"),
    wechat: makeLink("https://team.feishu.cn/docx/doc1", "wechat:chat"),
    bot: makeLink("https://team.feishu.cn/sheets/s1", "lark_bot:chat"),
    legacyDocs: makeLink("https://team.feishu.cn/docs/doc1", "larkx:chat"),
    editPath: makeLink("https://team.feishu.cn/docx/doc1/edit", "larkx:chat"),
  };
  reader.setInlineEnabled(true);
  const intercepted = Object.entries(anchors)
    .filter(([, a]) => dispatchAnchorClick(h, a).defaultPrevented)
    .map(([name]) => name);
  assert.deepEqual(intercepted, ["larkDoc", "larkWiki"]);
});

test("the extracted document card and archived inline links send their archived message proof to the reader", async () => {
  const h = loadReaderHarness();
  const reader = h.context.duomuLarkReader;
  const url = "https://team.feishu.cn/sheets/s1";
  const source = new FakeNode("div");
  source.setAttribute("data-conv-id", "larkx:archive");
  source.setAttribute("data-msg-id", "saved-message");
  source.dataset.kbReaderLinks = JSON.stringify({ [url]: "signed-proof" });
  const anchor = inboxAnchor(url, "");
  anchor.matches = (sel) => sel.split(",").map((s) => s.trim()).includes(".im-rich-link");
  anchor.closest = (selector) => {
    if (selector === "a[href]") return anchor;
    if (selector === "[data-conv-id]" || selector === "[data-msg-id]") return source;
    return null;
  };
  const reads = [];
  reader.configure({ api: async (body) => { reads.push(body); return sheetResponse(); } });
  reader.applyExtensionState([{ manifest: { id: "larkx" }, setting: { enabled: true } }]);
  const ev = dispatchAnchorClick(h, anchor);
  assert.equal(ev.defaultPrevented, true);
  await new Promise((resolve) => setImmediate(resolve));
  assert.deepEqual({ ...reads[0] }, {
    conv: "larkx:archive", message_id: "saved-message", url, archive_proof: "signed-proof",
  });
});

test("in the file reader, Escape is left to it", async () => {
  const h = loadReaderHarness();
  const reader = h.context.duomuLarkReader;
  const titles = [];
  reader.configure({ api: async () => sheetResponse(), onRender: ({ title, subtitle }) => titles.push([title, subtitle]) });
  await reader.openTask({ task: "t.md", artifact: "a", share: "s" });
  assert.ok(titles.length > 0);
  const key = (k) => ({ key: k, defaultPrevented: false, target: h.root, preventDefault() { this.defaultPrevented = true; }, stopPropagation() {} });
  const esc = key("Escape");
  h.document.listeners.keydown.forEach((fn) => fn(esc));
  assert.equal(esc.defaultPrevented, false);
  assert.equal(reader.state().visible, true);
});

test("failed read keeps open-in-Feishu link in header, error body and mobile APP launcher", async () => {
  const h = loadReaderHarness();
  const reader = h.context.duomuLarkReader;
  const renders = [];
  reader.configure({
    api: async () => {
      throw Object.assign(new Error("当前飞书用户无权读取此内容"), {
        status: 403,
        code: "permission_denied",
        data: { permission_apply: { supported: true } },
      });
    },
    narrow: () => true,
    onRender: (info) => renders.push(info),
  });
  await reader.openLink({
    session: "pane:1",
    url: "https://team.feishu.cn/docx/doc403",
    title: "权限文档",
    kind: "docx",
  });
  assert.equal(reader._store.current(), null);
  const bodyHTML = h.root.querySelector("[data-lk-body]").innerHTML;
  assert.match(bodyHTML, /没有权限访问/);
  assert.match(bodyHTML, /当前飞书用户无权读取此内容/);
  assert.match(bodyHTML, /data-lk-perm-select/);
  assert.match(bodyHTML, /data-lk-perm-remark/);
  assert.match(bodyHTML, /data-lk-perm-submit/);
  assert.match(bodyHTML, /data-lk-error-open/);
  assert.match(bodyHTML, /data-lk-retry/);

  const lastRender = renders.at(-1);
  assert.equal(lastRender.title, "权限文档");
  assert.equal(lastRender.shareMeta?.url, "https://team.feishu.cn/docx/doc403");

  await clickHandler(h.root, hitWith("data-lk-app"));
  const launched = h.created.filter((n) => n.tagName === "A" && n.clicked > 0).at(-1);
  assert.ok(launched, "mobile APP button opens failed doc URL");
  assert.match(launched.href, /^https:\/\/applink\.feishu\.cn\/client\/docs\/open\?url=https%3A%2F%2Fteam\.feishu\.cn%2Fdocx%2Fdoc403$/);
});

test("403 permission apply submits selected level and remark, handles errors and transitions to applied state", async () => {
  const h = loadReaderHarness();
  const reader = h.context.duomuLarkReader;
  const applyCalls = [];
  let failNext = true;
  reader.configure({
    api: async () => {
      throw Object.assign(new Error("当前飞书用户无权读取此内容"), {
        status: 403,
        code: "permission_denied",
        data: { permission_apply: { supported: true, user_name: "测试用户" } },
      });
    },
    applyPerm: async (body) => {
      applyCalls.push(body);
      if (failNext) {
        failNext = false;
        throw Object.assign(new Error("今日对此文档的权限申请已达上限"), { status: 429 });
      }
      return { ok: true, applied: { perm: body.perm, remark: body.remark || "", applied_at: 1700000000 } };
    },
  });

  await reader.openLink({
    session: "pane:1",
    url: "https://team.feishu.cn/wiki/wiki403",
    title: "无权限知识库",
    kind: "wiki",
  });
  let bodyHTML = h.root.querySelector("[data-lk-body]").innerHTML;
  assert.match(bodyHTML, /<strong>测试用户<\/strong>/);
  assert.match(bodyHTML, /data-lk-perm-submit/);

  // Update perm to edit and type a remark via input/change listeners.
  const selNode = hitWith("data-lk-perm-select");
  selNode.value = "edit";
  h.root.listeners.change[0]({ target: selNode });
  const remarkNode = hitWith("data-lk-perm-remark");
  remarkNode.value = "需要协作编辑";
  h.root.listeners.input[0]({ target: remarkNode });

  // First attempt fails: inline error is rendered and draft is preserved.
  await clickHandler(h.root, hitWith("data-lk-perm-submit"));
  bodyHTML = h.root.querySelector("[data-lk-body]").innerHTML;
  assert.equal(applyCalls.length, 1);
  assert.deepEqual({ ...applyCalls[0] }, { session: "pane:1", url: "https://team.feishu.cn/wiki/wiki403", perm: "edit", remark: "需要协作编辑" });
  assert.match(bodyHTML, /今日对此文档的权限申请已达上限/);
  assert.match(bodyHTML, /value="需要协作编辑"/);

  // Second attempt succeeds: view transitions to applied state.
  await clickHandler(h.root, hitWith("data-lk-perm-submit"));
  bodyHTML = h.root.querySelector("[data-lk-body]").innerHTML;
  assert.equal(applyCalls.length, 2);
  assert.match(bodyHTML, /已申请编辑权限/);
  assert.match(bodyHTML, /备注：需要协作编辑/);
  assert.match(bodyHTML, /data-lk-perm-reapply/);
  assert.doesNotMatch(bodyHTML, /data-lk-perm-submit/);

  // Clicking reapply opens the form again.
  await clickHandler(h.root, hitWith("data-lk-perm-reapply"));
  bodyHTML = h.root.querySelector("[data-lk-body]").innerHTML;
  assert.match(bodyHTML, /data-lk-perm-submit/);
});

test("mountHTMLBlocks strips noscript along with script and navigation attributes", () => {
  const h = loadReaderHarness();
  const selectors = [];
  const removed = [];
  const strippedAttrs = [];
  const origCreate = h.document.createElement.bind(h.document);
  h.document.createElement = (tag) => {
    const node = origCreate(tag);
    if (tag === "template") {
      let html = "";
      Object.defineProperty(node, "innerHTML", {
        get: () => html,
        set: (v) => { html = String(v); },
      });
      node.content = {
        querySelectorAll(sel) {
          selectors.push(sel);
          if (sel.includes("noscript")) {
            return [{
              remove() {
                removed.push("noscript");
                html = html.replace(/<noscript[\s\S]*?<\/noscript>/gi, "");
              },
            }];
          }
          if (sel === "a, area") {
            return [{
              removeAttribute(attr) { strippedAttrs.push(attr); },
            }];
          }
          return [];
        },
      };
    }
    return node;
  };
  const frame = new FakeNode("iframe");
  const source = new FakeNode("template");
  source.previousElementSibling = frame;
  source.content = { textContent: "<p>ok</p><noscript><meta http-equiv=\"refresh\" content=\"0;url=https://bad.example\"></noscript>" };
  const body = new FakeNode("div");
  body.querySelectorAll = (sel) => (sel === "template[data-lk-html]" ? [source] : []);

  h.context.duomuLarkCore.mountHTMLBlocks(body);
  assert.ok(selectors.some((sel) => /\bnoscript\b/.test(sel)), `expected noscript in sanitize selector, got ${selectors.join(" | ")}`);
  assert.deepEqual(removed, ["noscript"]);
  assert.deepEqual(strippedAttrs, ["href", "xlink:href"]);
  assert.doesNotMatch(frame.srcdoc, /<noscript/i);
  assert.match(frame.srcdoc, /<p>ok<\/p>/);
});

test("media loader respects concurrency cap, marks preview-only images, shows failure reason, and retries", async () => {
  const h = loadReaderHarness();
  const reader = h.context.duomuLarkReader;
  let inFlight = 0, maxInFlight = 0, attempts = 0;
  const gates = [];
  let failFirst = true;
  h.context.URL.createObjectURL = () => `blob:test-${++attempts}`;
  h.context.URL.revokeObjectURL = () => {};
  const imgs = Array.from({ length: 6 }, (_, i) => {
    const img = new FakeNode("img");
    img.dataset = {};
    img.isConnected = true;
    img.setAttribute("data-lk-media", "");
    img.setAttribute("data-lk-src", `/api/super/lark-artifact/media?type=image&token=T${i}`);
    const reasonNode = new FakeNode("p");
    reasonNode.textContent = "图片加载失败，可在飞书中查看。";
    const retryBtn = new FakeNode("button");
    retryBtn.setAttribute("data-lk-media-retry", "");
    const ph = new FakeNode("div");
    ph.querySelector = (sel) => (sel === "[data-lk-ph-reason]" ? reasonNode : null);
    ph.replaceWith = () => { ph._restored = true; };
    retryBtn.closest = (sel) => (sel === ".lk-ph" ? ph : sel.includes("[data-lk-media-retry]") ? retryBtn : null);
    const frag = { firstElementChild: ph, querySelector: ph.querySelector };
    const fig = new FakeNode("figure");
    fig.dataset = {};
    fig.querySelector = (sel) => (sel === "template[data-lk-fallback]" ? { content: { cloneNode: () => frag } } : null);
    fig.replaceWith = (node) => { fig._replacedWith = node; };
    img.closest = (sel) => (sel === "figure" ? fig : null);
    return { img, fig, ph, reasonNode, retryBtn };
  });
  reader.configure({
    api: async () => ({ artifact: "a", share: "s", kind: "docx", format: "xml", url: "https://team.feishu.cn/docx/D1", content: "<title>T</title><p>x</p>" }),
    mediaFetch: (url) => new Promise((resolve) => {
      inFlight++;
      if (inFlight > maxInFlight) maxInFlight = inFlight;
      gates.push(() => {
        inFlight--;
        if (url.includes("token=T0") && failFirst) {
          resolve({ ok: false, status: 403, json: async () => ({ error: "当前飞书用户无权查看此图片" }) });
          return;
        }
        const previewOnly = url.includes("token=T1");
        resolve({
          ok: true,
          status: 200,
          headers: { get: (k) => (k === "X-Duomu-Lark-Preview-Only" && previewOnly ? "1" : null) },
          blob: async () => ({ size: 10 }),
        });
      });
    }),
  });
  // Hook body.querySelectorAll before open so mountBodyMedia sees our 6 image nodes.
  const origAppend = h.document.body.appendChild.bind(h.document.body);
  h.document.body.appendChild = (node) => {
    const body = node.querySelector("[data-lk-body]");
    const origQSA = body.querySelectorAll.bind(body);
    body.querySelectorAll = (sel) => (sel === "img[data-lk-media][data-lk-src]" ? imgs.map((x) => x.img) : origQSA(sel));
    return origAppend(node);
  };
  await reader.openTask({ task: "t.md", artifact: "a", share: "s" });
  assert.equal(maxInFlight, 4, "at most 4 media requests run concurrently");
  assert.equal(gates.length, 4);
  while (gates.length) {
    gates.shift()();
    await new Promise((r) => setImmediate(r));
  }
  assert.equal(maxInFlight, 4, "concurrency never exceeded 4 across all 6 images");
  assert.equal(imgs[0].reasonNode.textContent, "当前飞书用户无权查看此图片");
  assert.equal(imgs[1].img.dataset.lkPreviewOnly, "1");
  assert.equal(imgs[1].img.draggable, false);
  assert.equal(imgs[2].img.dataset.lkPreviewOnly, undefined);
  assert.equal(imgs[2].img.draggable, true);
  // Clicking retry restores the figure and reloads when server recovers.
  failFirst = false;
  clickHandler(h.root, imgs[0].retryBtn);
  assert.equal(imgs[0].ph._restored, true);
  assert.equal(gates.length, 1);
  gates.shift()();
  await new Promise((r) => setImmediate(r));
  assert.match(imgs[0].img.src, /^blob:test-/);
});

test("clicking a loaded reader image opens the lightbox gallery and preserves previewOnly flag", async () => {
  const opened = [];
  const h = loadReaderHarness();
  const reader = h.context.duomuLarkReader;
  reader.configure({
    api: async () => sheetResponse(),
    onMediaOpen: (items, index) => opened.push({ items, index }),
  });
  await reader.openTask({ task: "t.md", artifact: "a", share: "s" });
  const mkImg = (src, caption, previewOnly = false) => {
    const img = new FakeNode("img");
    img.dataset = previewOnly ? { lkPreviewOnly: "1" } : {};
    img.setAttribute("src", src);
    img.setAttribute("alt", caption);
    img.setAttribute("data-lk-media", "");
    if (previewOnly) img.setAttribute("data-lk-preview-only", "1");
    img.naturalWidth = 600;
    img.currentSrc = src;
    const cap = { textContent: caption };
    const fig = { querySelector: (sel) => (sel === "figcaption" ? cap : null) };
    img.closest = (sel) => (sel === "figure" ? fig : sel === ".lk-doc" ? docRoot : null);
    return img;
  };
  const docRoot = new FakeNode("div");
  const img1 = mkImg("blob:a", "图一", true);
  const img2 = mkImg("blob:b", "图二", false);
  docRoot.querySelectorAll = (sel) => (sel === "img[data-lk-media]" ? [img1, img2] : []);
  clickHandler(h.root, img1);
  assert.equal(opened.length, 1);
  assert.equal(opened[0].index, 0);
  assert.deepEqual(JSON.parse(JSON.stringify(opened[0].items)), [
    { url: "blob:a", alt: "图一", name: "图一.png", previewOnly: true },
    { url: "blob:b", alt: "图二", name: "图二.png" },
  ]);
});
