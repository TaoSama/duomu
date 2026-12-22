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

test("message entry enhancement can be recreated after disable and re-enable", () => {
  const h = loadReaderHarness();
  const reader = h.context.duomuLarkReader;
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
    if (selector === ".lk-read-card") return [];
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

test("a Feishu document preview keeps its external link and reader action on one row", () => {
  const h = loadReaderHarness();
  const reader = h.context.duomuLarkReader;
  const anchor = inboxAnchor("https://team.feishu.cn/docx/example", "larkx:bot");
  anchor.matches = (selector) => selector === ".im-link-card";
  const row = new FakeNode();
  row.children = [anchor];
  anchor.insertAdjacentElement = (_, button) => row.children.push(button);
  anchor.replaceWith = (card) => {
    row.children = [card];
    card.append = (...children) => card.children.push(...children);
    card.querySelector = () => anchor;
    card.replaceWith = (link) => { row.children = [link]; };
  };
  h.context.document.querySelectorAll = (selector) => {
    if (selector === ".lk-read-card") return row.children.filter((node) => node.className === "lk-read-card");
    if (selector === '[data-lark-enhanced="1"]') return anchor.dataset.larkEnhanced ? [anchor] : [];
    return [];
  };
  const scope = { querySelectorAll: () => [anchor] };

  reader.setInlineEnabled(true);
  reader.enhanceInline(scope);
  assert.equal(row.children.length, 1, "no full-width reader button after the preview");
  const [card] = row.children;
  const [link, button] = card.children;
  assert.equal(card.className, "lk-read-card");
  assert.equal(link, anchor);
  assert.equal(button.tagName, "BUTTON");
  assert.equal(button.className, "lk-read-card-button");
  assert.equal(button.dataset.larkUrl, anchor.href);
  assert.equal(button.getAttribute("aria-label"), "阅读正文");
  assert.equal(button.textContent, "", "card reader action uses an icon");
  reader.enhanceInline(scope);
  assert.equal(card.children.length, 2, "enhancement is idempotent");

  reader.setInlineEnabled(false);
  assert.deepEqual(row.children, [anchor], "remove the action and its layout when disabled");
  assert.equal(anchor.dataset.larkEnhanced, undefined);
  reader.setInlineEnabled(true);
  reader.enhanceInline(scope);
  assert.equal(row.children[0].children.length, 2);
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
    a.className = spec.cls || "im-rich-link";
    a.matches = (sel) => sel === ".im-link-card" ? a.className.split(/\s+/).includes("im-link-card") : false;
    a.closest = (sel) => {
      if (sel === ".conv-card" || sel === "[data-conv-id]") return conv;
      if (sel === "[data-msg-id]") return msg;
      if (sel === ".im-forward-entry") return spec.forwardEntry || null;
      if (sel === "button") return spec.insideButton ? new FakeNode("button") : null;
      return null;
    };
    a.inserted = [];
    a.card = null;
    a.nextElementSibling = null;
    a.insertAdjacentElement = (_, button) => {
      button.matches = (sel) => sel === ".lk-read-inline" && button.className === "lk-read-inline";
      button.remove = () => {
        button.isConnected = false;
        if (a.nextElementSibling === button) a.nextElementSibling = null;
      };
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

test("inline doc link is suppressed when the same message already renders a link-card for the same target", () => {
  const h = loadReaderHarness();
  const reader = h.context.duomuLarkReader;
  // Exact screenshot pattern: @mention + inline im-rich-link (tracking params + tenant alias) + bottom im-link-card for same target,
  // plus equivalent percent-encoded/reordered sheet+range params.
  const m1 = buildMessageFixture("larkx:group1", "om_post_1", [
    { cls: "im-rich-link", href: "https://EXAMPLE.larkoffice.com/docx/DocSame123?from=from_copylink&fromScene=chat&doc_from=lark&utm_source=im" },
    { cls: "im-link-card", href: "https://example.feishu.cn/docx/DocSame123" },
    { cls: "im-rich-link", href: "https://example.feishu.cn/sheets/SheetEq?range=A1%3AB2&sheet=%41&from=copy" },
    { cls: "im-link-card", href: "https://example.feishu.cn/sheets/SheetEq?sheet=A&range=A1:B2" },
  ]);
  const scope = { querySelectorAll: () => m1.anchors };

  reader.setInlineEnabled(true);
  reader.enhanceInline(scope);

  const [inlineLink, cardLink, eqInline, eqCard] = m1.anchors;
  assert.equal(inlineLink.inserted.filter((b) => b.isConnected).length, 0,
    "inline link with tracking-param differences must not get a duplicate 阅读正文 button when a card for the same target exists");
  assert.ok(cardLink.card, "bottom link-card still gets wrapped with compact book-open reader action");
  assert.equal(cardLink.card.children[1].className, "lk-read-card-button");
  assert.equal(eqInline.inserted.filter((b) => b.isConnected).length, 0,
    "equivalent encoded/reordered query params match the card target");
  assert.ok(eqCard.card);

  // Idempotent on repeat pass even after the card is already enhanced.
  reader.enhanceInline(scope);
  assert.equal(inlineLink.inserted.filter((b) => b.isConnected).length, 0);
  assert.equal(cardLink.card.children.length, 2);
});

test("R2 P1-1: cards never suppress inline links with different sheet, range, block, or missing/present sub-location", () => {
  const h = loadReaderHarness();
  const reader = h.context.duomuLarkReader;
  const cases = [
    ["sheet-different", "https://example.feishu.cn/sheets/ReviewSheetA?sheet=B", "https://example.feishu.cn/sheets/ReviewSheetA?sheet=A"],
    ["sheet-inline-only", "https://example.feishu.cn/sheets/ReviewSheetA?sheet=B", "https://example.feishu.cn/sheets/ReviewSheetA"],
    ["sheet-card-only", "https://example.feishu.cn/sheets/ReviewSheetA", "https://example.feishu.cn/sheets/ReviewSheetA?sheet=A"],
    ["range-different", "https://example.feishu.cn/sheets/ReviewSheetA?range=B2", "https://example.feishu.cn/sheets/ReviewSheetA?range=A1"],
    ["block-different", "https://example.feishu.cn/docx/ReviewDocA#doxcnReviewB", "https://example.feishu.cn/docx/ReviewDocA#doxcnReviewA"],
    ["block-inline-only", "https://example.feishu.cn/docx/ReviewDocA#heading1", "https://example.feishu.cn/docx/ReviewDocA"],
  ];
  reader.setInlineEnabled(true);
  for (const [label, inlineHref, cardHref] of cases) {
    const m = buildMessageFixture("larkx:group1", "om_" + label, [
      { cls: "im-rich-link", href: inlineHref },
      { cls: "im-link-card", href: cardHref },
    ]);
    reader.enhanceInline({ querySelectorAll: () => m.anchors });
    assert.equal(m.anchors[0].inserted.filter((b) => b.isConnected).length, 1,
      `${label}: inline link must keep its own 阅读正文 entry when card points to a different target`);
    assert.ok(m.anchors[1].card, `${label}: card still gets compact reader action`);
  }
});

test("R2 P1-1: cardless wiki table/view params and ?sheet=Same vs #Same keep independent entries", () => {
  const h = loadReaderHarness();
  const reader = h.context.duomuLarkReader;
  const mWiki = buildMessageFixture("larkx:group1", "om_wiki_tv", [
    { cls: "im-rich-link", href: "https://example.feishu.cn/wiki/ReviewWiki1?table=T1&view=V1" },
    { cls: "im-rich-link", href: "https://example.feishu.cn/wiki/ReviewWiki1?table=T2&view=V1" },
    { cls: "im-rich-link", href: "https://example.feishu.cn/wiki/ReviewWiki1?table=T1&view=V2" },
    // Duplicate of first with tracking param only -> should deduplicate
    { cls: "im-rich-link", href: "https://example.feishu.cn/wiki/ReviewWiki1?view=V1&table=T1&from=copy" },
  ]);
  const mCollision = buildMessageFixture("larkx:group1", "om_collision", [
    { cls: "im-rich-link", href: "https://example.feishu.cn/sheets/ReviewSheetCol?sheet=Same" },
    { cls: "im-rich-link", href: "https://example.feishu.cn/sheets/ReviewSheetCol#Same" },
  ]);
  reader.setInlineEnabled(true);
  reader.enhanceInline({ querySelectorAll: () => [...mWiki.anchors, ...mCollision.anchors] });
  assert.deepEqual(
    mWiki.anchors.map((a) => a.inserted.filter((b) => b.isConnected).length),
    [1, 1, 1, 0],
    "distinct table/view combinations stay separate while tracking-only duplicate collapses",
  );
  assert.deepEqual(
    mCollision.anchors.map((a) => a.inserted.filter((b) => b.isConnected).length),
    [1, 1],
    "?sheet=Same and #Same must not collide",
  );
});

test("R2 P1-2: unreadable non-standard port card never suppresses a valid inline link while :443 still matches", () => {
  const h = loadReaderHarness();
  const reader = h.context.duomuLarkReader;
  const mBadPort = buildMessageFixture("larkx:group1", "om_port_8443", [
    { cls: "im-rich-link", href: "https://example.feishu.cn/docx/ReviewDocPort" },
    { cls: "im-link-card", href: "https://example.feishu.cn:8443/docx/ReviewDocPort" },
  ]);
  const mDefaultPort = buildMessageFixture("larkx:group1", "om_port_443", [
    { cls: "im-rich-link", href: "https://example.feishu.cn/docx/ReviewDoc443" },
    { cls: "im-link-card", href: "https://example.feishu.cn:443/docx/ReviewDoc443" },
  ]);
  reader.setInlineEnabled(true);
  reader.enhanceInline({ querySelectorAll: () => [...mBadPort.anchors, ...mDefaultPort.anchors] });

  assert.equal(mBadPort.anchors[0].inserted.filter((b) => b.isConnected).length, 1,
    "valid inline link must keep 阅读正文 when bottom card has non-standard port :8443");
  assert.equal(mBadPort.anchors[1].card, null,
    "unreadable :8443 card must not receive a broken reader button");
  assert.equal(mDefaultPort.anchors[0].inserted.filter((b) => b.isConnected).length, 0,
    "explicit :443 card is readable and deduplicates the matching inline link");
  assert.ok(mDefaultPort.anchors[1].card);
});

test("R3 P1-1: repeated query parameter order preserves first-value identity while ignoring different-key order", () => {
  const h = loadReaderHarness();
  const reader = h.context.duomuLarkReader;
  const mCardDiffOrder = buildMessageFixture("larkx:group1", "om_r3_dup_param_card", [
    { cls: "im-rich-link", href: "https://example.feishu.cn/sheets/SheetOrder1?sheet=First&sheet=Second" },
    { cls: "im-link-card", href: "https://example.feishu.cn/sheets/SheetOrder1?sheet=Second&sheet=First" },
  ]);
  const mInlineDiffOrder = buildMessageFixture("larkx:group1", "om_r3_dup_param_inline", [
    { cls: "im-rich-link", href: "https://example.feishu.cn/sheets/SheetOrder2?sheet=First&sheet=Second" },
    { cls: "im-rich-link", href: "https://example.feishu.cn/sheets/SheetOrder2?sheet=Second&sheet=First" },
    { cls: "im-rich-link", href: "https://example.feishu.cn/sheets/SheetOrder2?range=A1&range=B2" },
    { cls: "im-rich-link", href: "https://example.feishu.cn/sheets/SheetOrder2?range=B2&range=A1" },
  ]);
  const mSameOrderDiffKey = buildMessageFixture("larkx:group1", "om_r3_same_order_diff_key", [
    { cls: "im-rich-link", href: "https://example.feishu.cn/sheets/SheetOrder3?range=A1&sheet=First&utm_source=x&sheet=Second" },
    { cls: "im-link-card", href: "https://example.feishu.cn/sheets/SheetOrder3?sheet=First&sheet=Second&range=A1" },
  ]);
  reader.setInlineEnabled(true);
  reader.enhanceInline({
    querySelectorAll: () => [
      ...mCardDiffOrder.anchors,
      ...mInlineDiffOrder.anchors,
      ...mSameOrderDiffKey.anchors,
    ],
  });

  assert.equal(mCardDiffOrder.anchors[0].inserted.filter((b) => b.isConnected).length, 1,
    "card with ?sheet=Second&sheet=First must not suppress inline ?sheet=First&sheet=Second");
  assert.ok(mCardDiffOrder.anchors[1].card);
  assert.deepEqual(
    mInlineDiffOrder.anchors.map((a) => a.inserted.filter((b) => b.isConnected).length),
    [1, 1, 1, 1],
    "cardless repeated sheet/range links in different orders must keep independent read buttons",
  );
  assert.equal(mSameOrderDiffKey.anchors[0].inserted.filter((b) => b.isConnected).length, 0,
    "same value order per key with different key order and tracking param still deduplicates");
  assert.ok(mSameOrderDiffKey.anchors[1].card);
});

test("R3 P1-2: unreadable raw query/fragment rejected by Go url.ParseQuery/url.Parse never covers valid inline links", () => {
  const h = loadReaderHarness();
  const reader = h.context.duomuLarkReader;
  const badCards = [
    ["invalid percent escape in utm_source", "om_r3_bad_pct", "https://example.feishu.cn/docx/DocBadPct", "https://example.feishu.cn/docx/DocBadPct?utm_source=%ZZ"],
    ["semicolon in utm_source", "om_r3_bad_semi", "https://example.feishu.cn/docx/DocBadSemi", "https://example.feishu.cn/docx/DocBadSemi?utm_source=a;b"],
    ["invalid percent escape in fragment", "om_r3_bad_frag", "https://example.feishu.cn/docx/DocBadFrag", "https://example.feishu.cn/docx/DocBadFrag#%ZZ"],
    ["backslash in query", "om_r3_bad_bs", "https://example.feishu.cn/docx/DocBadBs", "https://example.feishu.cn/docx/DocBadBs?from=a\\b"],
  ];
  const fixtures = badCards.map(([, msgId, inlineHref, cardHref]) =>
    buildMessageFixture("larkx:group1", msgId, [
      { cls: "im-rich-link", href: inlineHref },
      { cls: "im-link-card", href: cardHref },
    ]));
  // Percent-encoded semicolon (%3B) is accepted by Go url.ParseQuery and still deduplicates.
  const validEncodedSemi = buildMessageFixture("larkx:group1", "om_r3_ok_semi", [
    { cls: "im-rich-link", href: "https://example.feishu.cn/sheets/SheetOkSemi?sheet=a%3Bb&utm_source=copy" },
    { cls: "im-link-card", href: "https://example.feishu.cn/sheets/SheetOkSemi?sheet=a%3Bb" },
  ]);
  reader.setInlineEnabled(true);
  reader.enhanceInline({
    querySelectorAll: () => [
      ...fixtures.flatMap((m) => m.anchors),
      ...validEncodedSemi.anchors,
    ],
  });

  for (let i = 0; i < badCards.length; i++) {
    const [label] = badCards[i];
    const [inlineAnchor, cardAnchor] = fixtures[i].anchors;
    assert.equal(inlineAnchor.inserted.filter((b) => b.isConnected).length, 1,
      `${label}: valid inline link must retain 阅读正文`);
    assert.equal(cardAnchor.card, null,
      `${label}: unreadable card must not receive a reader button`);
  }
  assert.equal(validEncodedSemi.anchors[0].inserted.filter((b) => b.isConnected).length, 0,
    "valid percent-encoded semicolon %3B is accepted and deduplicates matching inline link");
  assert.ok(validEncodedSemi.anchors[1].card);
});

test("R3 P1-3: percent-encoded equivalent fragments deduplicate while staying distinct from query params", () => {
  const h = loadReaderHarness();
  const reader = h.context.duomuLarkReader;
  const mCardFrag = buildMessageFixture("larkx:group1", "om_r3_frag_card", [
    { cls: "im-rich-link", href: "https://example.feishu.cn/docx/DocFrag1#%41bc" },
    { cls: "im-link-card", href: "https://example.feishu.cn/docx/DocFrag1#Abc" },
  ]);
  const mCardFragRev = buildMessageFixture("larkx:group1", "om_r3_frag_card_rev", [
    { cls: "im-rich-link", href: "https://example.feishu.cn/docx/DocFrag2#Abc" },
    { cls: "im-link-card", href: "https://example.feishu.cn/docx/DocFrag2#%41bc" },
  ]);
  const mInlineFrag = buildMessageFixture("larkx:group1", "om_r3_frag_inline", [
    { cls: "im-rich-link", href: "https://example.feishu.cn/sheets/SheetFragCol?sheet=Same" },
    { cls: "im-rich-link", href: "https://example.feishu.cn/sheets/SheetFragCol#Same" },
    { cls: "im-rich-link", href: "https://example.feishu.cn/sheets/SheetFragCol#%53ame" },
  ]);
  reader.setInlineEnabled(true);
  reader.enhanceInline({
    querySelectorAll: () => [
      ...mCardFrag.anchors,
      ...mCardFragRev.anchors,
      ...mInlineFrag.anchors,
    ],
  });

  assert.equal(mCardFrag.anchors[0].inserted.filter((b) => b.isConnected).length, 0,
    "#%41bc inline link deduplicates against #Abc card");
  assert.ok(mCardFrag.anchors[1].card);
  assert.equal(mCardFragRev.anchors[0].inserted.filter((b) => b.isConnected).length, 0,
    "#Abc inline link deduplicates against #%41bc card");
  assert.ok(mCardFragRev.anchors[1].card);
  assert.deepEqual(
    mInlineFrag.anchors.map((a) => a.inserted.filter((b) => b.isConnected).length),
    [1, 1, 0],
    "?sheet=Same stays distinct from #Same while #%53ame collapses into #Same",
  );
});

test("mixed message keeps inline read button for cardless docs while suppressing card-covered docs", () => {
  const h = loadReaderHarness();
  const reader = h.context.duomuLarkReader;
  const m = buildMessageFixture("larkx:group1", "om_mixed", [
    { cls: "im-rich-link", href: "https://example.feishu.cn/docx/DocA" },
    { cls: "im-rich-link", href: "https://example.feishu.cn/wiki/WikiB" },
    { cls: "im-link-card", href: "https://example.feishu.cn/docx/DocA" },
  ]);
  const scope = { querySelectorAll: () => m.anchors };

  reader.setInlineEnabled(true);
  reader.enhanceInline(scope);

  const [docAInline, wikiBInline, docACard] = m.anchors;
  assert.equal(docAInline.inserted.filter((b) => b.isConnected).length, 0);
  assert.equal(wikiBInline.inserted.filter((b) => b.isConnected).length, 1);
  assert.equal(wikiBInline.inserted[0].className, "lk-read-inline");
  assert.ok(docACard.card);
});

test("cardless message deduplicates identical doc links while keeping distinct sheet anchors and separate messages", () => {
  const h = loadReaderHarness();
  const reader = h.context.duomuLarkReader;
  const m1 = buildMessageFixture("larkx:group1", "om_multi", [
    { cls: "im-rich-link", href: "https://example.feishu.cn/docx/Doc1" },
    { cls: "im-rich-link", href: "https://example.feishu.cn/docx/Doc1?from=copy" },
    { cls: "im-rich-link", href: "https://example.feishu.cn/sheets/Sheet1?sheet=tabA" },
    { cls: "im-rich-link", href: "https://example.feishu.cn/sheets/Sheet1?sheet=tabB" },
    { cls: "url", href: "https://example.feishu.cn/wiki/WikiPlain" },
  ]);
  // Separate message referencing Doc1 with no card must NOT be suppressed by another message.
  const m2 = buildMessageFixture("larkx:group1", "om_other", [
    { cls: "url", href: "https://example.feishu.cn/docx/Doc1" },
  ]);
  // Anchor inside a <button> (e.g. reply quote button) must never receive a nested button.
  const m3 = buildMessageFixture("larkx:group1", "om_quote_btn", [
    { cls: "url", href: "https://example.feishu.cn/docx/DocInQuoteBtn", insideButton: true },
  ]);
  const scope = { querySelectorAll: () => [...m1.anchors, ...m2.anchors, ...m3.anchors] };

  reader.setInlineEnabled(true);
  reader.enhanceInline(scope);
  // Second pass must remain idempotent and not add a button to the duplicate link.
  reader.enhanceInline(scope);

  assert.deepEqual(
    m1.anchors.map((a) => a.inserted.filter((b) => b.isConnected).length),
    [1, 0, 1, 1, 1],
  );
  assert.equal(m2.anchors[0].inserted.filter((b) => b.isConnected).length, 1);
  assert.equal(m3.anchors[0].inserted.filter((b) => b.isConnected).length, 0);
});

test("late-arriving link-card cleans up only a matching target inline read button", () => {
  const h = loadReaderHarness();
  const reader = h.context.duomuLarkReader;
  const m = buildMessageFixture("larkx:group1", "om_late_card", [
    { cls: "im-rich-link", href: "https://example.feishu.cn/sheets/SheetLate?sheet=B" },
  ]);
  const otherCard = buildMessageFixture("larkx:group1", "om_late_card", [
    { cls: "im-link-card", href: "https://example.feishu.cn/sheets/SheetLate?sheet=A" },
  ]).anchors[0];
  const sameCard = buildMessageFixture("larkx:group1", "om_late_card", [
    { cls: "im-link-card", href: "https://example.feishu.cn/sheets/SheetLate?sheet=B" },
  ]).anchors[0];
  otherCard.closest = m.anchors[0].closest;
  sameCard.closest = m.anchors[0].closest;

  const list = [...m.anchors];
  const scope = { querySelectorAll: () => list };

  reader.setInlineEnabled(true);
  reader.enhanceInline(scope);
  assert.equal(m.anchors[0].inserted.filter((b) => b.isConnected).length, 1, "before card arrives, inline button exists");

  list.push(otherCard);
  reader.enhanceInline(scope);
  assert.equal(m.anchors[0].inserted.filter((b) => b.isConnected).length, 1, "late card for sheet=A must not remove inline button for sheet=B");
  assert.ok(otherCard.card);

  list.push(sameCard);
  reader.enhanceInline(scope);
  assert.equal(m.anchors[0].inserted.filter((b) => b.isConnected).length, 0, "once matching card for sheet=B arrives, stale inline button is removed");
  assert.ok(sameCard.card, "matching card gets compact book-open reader action");
});

test("forward dialog deduplicates within each forward entry independently", () => {
  const h = loadReaderHarness();
  const reader = h.context.duomuLarkReader;
  const entry1 = new FakeNode("article");
  const entry2 = new FakeNode("article");
  const m = buildMessageFixture("larkx:group1", "om_fwd", [
    { cls: "im-rich-link", href: "https://example.feishu.cn/docx/DocFwd", forwardEntry: entry1 },
    { cls: "im-link-card", href: "https://example.feishu.cn/docx/DocFwd", forwardEntry: entry1 },
    { cls: "im-rich-link", href: "https://example.feishu.cn/docx/DocFwd", forwardEntry: entry2 },
  ]);
  const scope = { querySelectorAll: () => m.anchors };

  reader.setInlineEnabled(true);
  reader.enhanceInline(scope);

  assert.equal(m.anchors[0].inserted.filter((b) => b.isConnected).length, 0, "entry 1 inline link covered by entry 1 card");
  assert.ok(m.anchors[1].card, "entry 1 card enhanced");
  assert.equal(m.anchors[2].inserted.filter((b) => b.isConnected).length, 1, "entry 2 has no card so keeps inline button");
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

test("C14-05: inline enhancement watches only the inbox host", () => {
  const autoBody = new FakeNode("div");
  const anchor = inboxAnchor("https://team.feishu.cn/docx/doc1", "larkx:chat");
  const detail = new FakeNode("div");
  detail.querySelectorAll = () => [anchor];
  const h = loadReaderHarness({ nodes: { "#auto-body": autoBody, "#inbox-detail": detail }, rafNow: true });
  assert.equal(h.observed.length, 1);
  assert.equal(h.observed[0].target, autoBody, "the observer must not watch the whole document body");
  h.context.duomuLarkReader.setInlineEnabled(true);
  h.observed[0].fn();
  assert.equal(anchor.inserted.length, 1);
});

test("C14-05: only readable links in Feishu conversations get the inline read button", () => {
  const h = loadReaderHarness();
  const reader = h.context.duomuLarkReader;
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

test("the extracted document card sends its own archived message proof to the reader", async () => {
  const h = loadReaderHarness();
  const reader = h.context.duomuLarkReader;
  const url = "https://team.feishu.cn/sheets/s1";
  const source = new FakeNode("div");
  source.setAttribute("data-conv-id", "larkx:archive");
  source.setAttribute("data-msg-id", "saved-message");
  source.dataset.kbReaderLinks = JSON.stringify({ [url]: "signed-proof" });
  const anchor = inboxAnchor(url, "");
  anchor.closest = (selector) => selector === "[data-conv-id]" ? source : null;
  source.querySelectorAll = () => [anchor];
  const reads = [];
  reader.configure({ api: async (body) => { reads.push(body); return sheetResponse(); } });
  reader.applyExtensionState([{ manifest: { id: "larkx" }, setting: { enabled: true } }]);
  reader.enhanceInline(source);
  assert.equal(anchor.inserted.length, 1);
  const [button] = anchor.inserted;
  button.closest = (selector) => selector === "[data-msg-id]" || selector === "[data-conv-id]" ? source : null;
  const event = { target: { closest: () => button }, preventDefault() {}, stopPropagation() {} };
  h.document.listeners.click[0](event);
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
