import { test } from "node:test";
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { fileURLToPath } from "node:url";
import path from "node:path";

const here = path.dirname(fileURLToPath(import.meta.url));
const web = path.resolve(here, "../../web");
const require = createRequire(import.meta.url);

function loadCore() {
  // Loaded in the test realm so strict deep-equal sees identical prototypes.
  const mdPath = path.join(web, "markdown.js");
  const corePath = path.join(web, "app-lark-artifact-core.js");
  const storePath = path.join(web, "app-lark-artifact-store.js");
  delete require.cache[require.resolve(mdPath)];
  delete require.cache[require.resolve(corePath)];
  delete require.cache[require.resolve(storePath)];
  require(mdPath);
  const core = require(corePath);
  require(storePath); // attaches createStore to the same core namespace
  for (const name of ["app-lark-artifact-doc.js", "app-lark-artifact-sheet.js", "app-lark-artifact-lookup.js"]) {
    const extra = path.join(web, name);
    delete require.cache[require.resolve(extra)];
    require(extra); // attaches the doc and sheet renderers
  }
  return core;
}

function loadView() {
  const gridPath = path.join(web, "app-sheet-grid.js");
  const viewPath = path.join(web, "app-lark-artifact-view.js");
  delete require.cache[require.resolve(gridPath)];
  delete require.cache[require.resolve(viewPath)];
  require(gridPath);
  return require(viewPath);
}

const C = loadCore();
const V = loadView();

function deferred() {
  let resolve, reject;
  const promise = new Promise((res, rej) => { resolve = res; reject = rej; });
  return { promise, resolve, reject };
}

function sheetResponse(over = {}) {
  return {
    artifact: "lark-art", share: "shr-sheet", kind: "sheet", format: "csv",
    url: "https://team.feishu.cn/sheets/sht1?sheet=tab1&range=A1:H5",
    browser_url: "https://team.feishu.cn/sheets/sht1?sheet=tab1&range=A1:H5&lk_jump_to_browser=true",
    app_url: "https://applink.feishu.cn/client/docs/open?url=...",
    desktop_app_url: "https://team.feishu.cn/sheets/sht1?sheet=tab1&range=A1:H5",
    title: "分工表",
    content: "[row=1] 一级模块,需求,,,,,,状态\n[row=4] [模块3],[需求3],,,,,,H4完成\n[row=5] [模块4],[需求4],,,,,,H5完成",
    row_indices: [1, 4, 5],
    col_indices: ["A", "B", "C", "D", "E", "F", "G", "H"],
    location: { sheet_id: "tab1", sheet_title: "分工", requested_range: "A1:H5", actual_range: "A1:H5" },
    ...over,
  };
}

function docResponse(over = {}) {
  return {
    artifact: "lark-doc", share: "shr-doc", kind: "docx", format: "xml",
    url: "https://team.feishu.cn/docx/doc1#embed-one",
    browser_url: "https://team.feishu.cn/docx/doc1?lk_jump_to_browser=true",
    app_url: "https://applink.feishu.cn/client/docs/open?url=x",
    desktop_app_url: "https://team.feishu.cn/docx/doc1",
    title: "分工文档",
    content: '<h1 id="heading">分工</h1><sheet id="embed-one" token="e1" sheet-id="t1" range="A1:H5"></sheet>' +
      '<p id="embed-two">后续 <cite type="doc" file-type="sheets" token="e2" sheet-id="t2" cell="H5"></cite></p>',
    location: { block_id: "embed-one" },
    embedded_sheets: [
      sheetResponse({
        artifact: "lark-child1", share: "shr-child1",
        url: "https://team.feishu.cn/sheets/e1?sheet=t1&range=A1:H5",
        location: { block_id: "embed-one", sheet_id: "t1", sheet_title: "分工", requested_range: "A1:H5", actual_range: "A1:H5" },
        parent: { artifact: "lark-doc", share: "shr-doc", url: "https://team.feishu.cn/docx/doc1", block_id: "embed-one" },
      }),
      sheetResponse({
        artifact: "lark-child2", share: "shr-child2",
        url: "https://team.feishu.cn/sheets/e2?sheet=t2&range=H5",
        content: "[row=5] H5后续", row_indices: [5], col_indices: ["H"],
        location: { block_id: "embed-two", sheet_id: "t2", sheet_title: "后续", requested_range: "H5", actual_range: "H5" },
        parent: { artifact: "lark-doc", share: "shr-doc", url: "https://team.feishu.cn/docx/doc1", block_id: "embed-two" },
      }),
    ],
    ...over,
  };
}

test("composite child keys separate multiple embeds of one document", () => {
  const doc = docResponse();
  const k1 = C.childTabKey(doc.embedded_sheets[0]);
  const k2 = C.childTabKey(doc.embedded_sheets[1]);
  assert.notEqual(k1, k2);
  assert.ok(k1.includes("shr-doc"));
  assert.ok(k1.includes("embed-one") && k1.includes("shr-child1"));
  assert.ok(k2.includes("embed-two") && k2.includes("shr-child2"));
  // Same parent/block/share is idempotent; a different block must not collide.
  assert.equal(C.childTabKey({ parent: { share: "p" }, location: { block_id: "b" }, share: "s" }),
    C.childTabKey({ parent: { share: "p" }, location: { block_id: "b" }, share: "s" }));
  assert.notEqual(
    C.childTabKey({ parent: { share: "p" }, location: { block_id: "b1" }, share: "s" }),
    C.childTabKey({ parent: { share: "p" }, location: { block_id: "b2" }, share: "s" }),
  );
  assert.equal(C.taskTabKey("a", "s"), C.taskTabKey("a", "s"));
});

test("sheet grid uses real coordinates and expresses A/B/H with a C–G gap", () => {
  const sparse = sheetResponse({ col_indices: ["A", "B", "H"] });
  const model = C.buildSheetModel(sparse);
  const kinds = model.columns.map((c) => c.kind === "gap" ? c.label : c.letter);
  assert.deepEqual(kinds, ["A", "B", "C–G", "H"]);
  const gap = model.columns.find((c) => c.kind === "gap");
  assert.match(gap.title, /C–G/);

  const full = C.buildSheetModel(sheetResponse());
  assert.deepEqual(full.columns.filter((c) => c.kind === "col").map((c) => c.letter),
    ["A", "B", "C", "D", "E", "F", "G", "H"]);
  // Sparse row indices become a row-gap marker between row 1 and 4.
  assert.ok(full.rows.some((r) => r.kind === "rowgap" && r.label === "2–3"));
  const h4 = full.rows.find((r) => r.kind === "row" && r.num === 4);
  assert.equal(h4.cells.get("H"), "H4完成");
  assert.equal(h4.cells.get("A"), "[模块3]");
  assert.equal(model.selected, "A1"); // requested range start
});

test("annotated CSV parses quoted commas and [row=n] markers", () => {
  const records = C.parseAnnotatedCSV('[row=1] a,"b,c"\n[row=2] x,y');
  assert.equal(records[0].row, 1);
  assert.deepEqual(records[0].cells, ["a", "b,c"]);
  assert.equal(records[1].row, 2);
});

test("XML rendering escapes all dynamic content and drops dangerous markup", () => {
  const ctx = { icon: () => "", t: (k, zh) => zh, embeddedSheet: () => "<table><tr><td>Cell</td></tr></table>" };
  const html = C.xmlToSafeHTML(
    '<p id="b1">hi <script>alert(1)</script><img src=x onerror="alert(2)"></p>' +
    '<a href="javascript:alert(3)">x</a><a href="https://ok.example/a">ok</a>' +
    '<sheet id="embed-one" token="t" sheet-id="s"></sheet>', ctx);
  assert.doesNotMatch(html, /<script/i);
  assert.doesNotMatch(html, /onerror/i);
  assert.doesNotMatch(html, /alert\(1\)/); // dangerous raw element dropped with its text
  // Without a media route an image is only a placeholder; with one, its
  // token goes through the route and nothing else from the tag survives.
  assert.doesNotMatch(html, /<img/i);
  const withMedia = C.xmlToSafeHTML('<img id="i1" src="tok_1" onerror="x()" caption="c"/><img src="bad/../x"/>',
    { ...ctx, media: (t, k) => `/m?type=${k}&token=${t}` });
  assert.match(withMedia, /<img data-lk-src="\/m\?type=image&amp;token=tok_1"/);
  assert.equal((withMedia.match(/<img/g) || []).length, 1);
  assert.doesNotMatch(withMedia, /onerror/);
  assert.doesNotMatch(html, /href="javascript:/i);
  assert.match(html, /href="https:\/\/ok\.example\/a"/);
  assert.match(html, /data-lk-block="b1"/);
  assert.match(html, /data-lk-embed="embed-one"[^>]*><table>/);
  // Entity text is decoded then safely re-escaped.
  assert.match(C.xmlToSafeHTML("<p>a &lt; b &amp; c</p>", ctx), /a &lt; b &amp; c/);
});

test("return geometry only fills the gap and never over-scrolls", () => {
  const view = { top: 100, bottom: 700 };
  assert.equal(C.returnScrollDelta({ top: 650, bottom: 740 }, view), 40);
  assert.equal(C.returnScrollDelta({ top: 60, bottom: 90 }, view), -40);
  assert.equal(C.returnScrollDelta({ top: 200, bottom: 400 }, view), 0);
});

test("source resolution handles found, missing and transport failure", async () => {
  const src = { conv: "larkx:c1", messageId: "m1" };
  assert.deepEqual(await C.locateSourceMessage(src, { findLoaded: async () => ({ id: "el" }) }),
    { ok: true, node: { id: "el" }, loaded: true });
  const missing = await C.locateSourceMessage(src, { findLoaded: async () => null, load: async () => null });
  assert.equal(missing.ok, false);
  assert.equal(missing.reason, "missing");
  const bad = await C.locateSourceMessage(src, { findLoaded: async () => null, load: async () => { throw new Error("boom"); } });
  assert.equal(bad.ok, false);
  assert.equal(bad.reason, "unavailable");
  const locatorDown = await C.locateSourceMessage(src, { findLoaded: async () => { throw new Error("history unavailable"); } });
  assert.equal(locatorDown.ok, false);
  assert.equal(locatorDown.reason, "unavailable");
  assert.equal((await C.locateSourceMessage({})).reason, "missing-ref");
});

test("failed read creates no tab or body for 401/403/404/409", async () => {
  for (const status of [401, 403, 404, 409, 502]) {
    const store = C.createStore({ request: async () => { throw Object.assign(new Error("e"), { status }); } });
    const tab = await store.openTask({ task: "tasks/t.md", artifact: "a", share: "s" });
    assert.equal(tab, null);
    assert.equal(store.tabs.size, 0, `status ${status} must not commit a tab`);
    assert.deepEqual(store.order, []);
    assert.equal(store.current(), null);
    assert.equal(store.snapshot().error.status, status);
  }
});

test("rapid switching keeps each tab; a late response cannot overwrite active tab", async () => {
  const dA = deferred(), dB = deferred();
  const store = C.createStore({
    request: (body) => body.share === "sA" ? dA.promise : dB.promise,
  });
  const pA = store.openTask({ task: "t", artifact: "a", share: "sA" });
  const pB = store.openTask({ task: "t", artifact: "a", share: "sB" });
  await Promise.resolve();
  // B resolves first and becomes active; A resolves late.
  dB.resolve(sheetResponse({ share: "sB", title: "B" }));
  await pB;
  dA.resolve(sheetResponse({ share: "sA", title: "A" }));
  await pA;
  assert.equal(store.snapshot().activeKey, C.taskTabKey("a", "sB"));
  assert.equal(store.current().title, "B");
  assert.equal(store.tabs.size, 2);
  store.switchTo(C.taskTabKey("a", "sA"));
  assert.equal(store.current().title, "A");
});

test("a worksheet that finishes loading after the user switched tabs does not pull them back", async () => {
  const d = deferred();
  let calls = 0;
  const store = C.createStore({ request: () => (++calls <= 2 ? Promise.resolve(calls === 1 ? sheetResponse({ title: "表" }) : docResponse()) : d.promise) });
  await store.openTask({ task: "t", artifact: "a", share: "sA" });
  await store.openTask({ task: "t", artifact: "a", share: "sB" });
  const sheetKey = C.taskTabKey("a", "sA"), docKey = C.taskTabKey("a", "sB");
  store.switchTo(sheetKey);
  const pending = store.openSheet("tab2");
  store.switchTo(docKey);
  d.resolve(sheetResponse({ title: "表" }));
  const next = await pending;
  assert.ok(next);
  assert.equal(store.snapshot().activeKey, docKey);
  assert.ok(store.order.includes(next.key) && !store.order.includes(sheetKey), "the new worksheet still replaces the old one");
});

test("closing a pending tab drops its late response and cannot resurrect it", async () => {
  const d = deferred();
  const store = C.createStore({ request: () => d.promise });
  const key = C.taskTabKey("a", "s");
  const p = store.openTask({ task: "t", artifact: "a", share: "s" });
  store.closeTab(key);
  d.resolve(sheetResponse());
  const tab = await p;
  assert.equal(tab, null);
  assert.equal(store.tabs.size, 0);
  assert.equal(store.order.length, 0);
  assert.equal(store.snapshot().visible, false);
});

test("closeReader aborts the in-flight request including a not-yet-committed tab", async () => {
  const d = deferred();
  let signal;
  const store = C.createStore({ request: (_, opts) => { signal = opts.signal; return d.promise; } });
  const pending = store.openTask({ task: "t", artifact: "a", share: "s" });
  assert.equal(signal.aborted, false);
  store.closeReader();
  assert.equal(signal.aborted, true);
  d.reject(Object.assign(new Error("aborted"), { name: "AbortError" }));
  assert.equal(await pending, null);
  assert.equal(store.snapshot().error, null);
});

test("closeReader and disable clear bodies and defeat late replies", async () => {
  const d = deferred();
  const store = C.createStore({ request: () => d.promise });
  const pending = store.openTask({ task: "t", artifact: "a", share: "s" });
  store.closeReader();
  d.resolve(docResponse());
  const result = await pending;
  assert.equal(result, null);
  assert.equal(store.tabs.size, 0);
  assert.equal(store.children.size, 0);
  assert.equal(store.snapshot().visible, false);

  // Explicit disable latches and clears.
  const store2 = C.createStore({ request: async () => docResponse() });
  await store2.openTask({ task: "t", artifact: "a", share: "s" });
  assert.equal(store2.tabs.size, 1);
  store2.disable();
  assert.equal(store2.isEnabled(), false);
  assert.equal(store2.tabs.size, 0);
  assert.equal(await store2.openTask({ task: "t", artifact: "a", share: "s" }), null);
});

test("each tab keeps its own scroll and cell independently", async () => {
  const store = C.createStore({ request: async (b) => sheetResponse({ share: b.share }) });
  await store.openTask({ task: "t", artifact: "a", share: "s1" });
  const k1 = C.taskTabKey("a", "s1");
  store.rememberView({ scrollY: 111, scrollX: 222 });
  store.selectCell("C4");
  await store.openTask({ task: "t", artifact: "a", share: "s2" });
  const k2 = C.taskTabKey("a", "s2");
  store.rememberView({ scrollY: 333, scrollX: 444 });
  store.selectCell("H5");
  store.switchTo(k1);
  assert.deepEqual([store.current().scrollY, store.current().scrollX, store.current().cell], [111, 222, "C4"]);
  store.switchTo(k2);
  assert.deepEqual([store.current().scrollY, store.current().scrollX, store.current().cell], [333, 444, "H5"]);
});

test("embedded children open as separate tabs and back restores the parent block", async () => {
  const store = C.createStore({ request: async () => docResponse() });
  await store.openTask({ task: "t", artifact: "lark-doc", share: "shr-doc" });
  const parentKey = C.taskTabKey("lark-doc", "shr-doc");
  const doc = docResponse();
  const k1 = C.childTabKey(doc.embedded_sheets[0]);
  const k2 = C.childTabKey(doc.embedded_sheets[1]);
  assert.ok(store.children.has(k1) && store.children.has(k2));
  const child1 = store.openChild(k1);
  assert.equal(child1.parentKey, parentKey);
  assert.equal(store.snapshot().activeKey, k1);
  assert.equal(store.backToParent(k1), true);
  assert.equal(store.snapshot().activeKey, parentKey);
  assert.equal(store.current().pendingBlock, "embed-one");
  // Second embed restores its own block, not the first.
  store.openChild(k2);
  store.backToParent(k2);
  assert.equal(store.current().pendingBlock, "embed-two");
});

test("closing a parent tab releases embedded payloads without deleting an open child tab", async () => {
  const store = C.createStore({ request: async () => docResponse() });
  await store.openTask({ task: "t", artifact: "lark-doc", share: "shr-doc" });
  const parentKey = C.taskTabKey("lark-doc", "shr-doc");
  const childKey = C.childTabKey(docResponse().embedded_sheets[0]);
  store.openChild(childKey);
  assert.ok(store.children.size > 0);
  store.closeTab(parentKey);
  assert.equal(store.children.size, 0);
  assert.equal(store.tabs.has(childKey), true);
  assert.equal(store.current().key, childKey);
});

test("embedded child from a message returns to the message parent key", async () => {
  const requests = [];
  const store = C.createStore({ request: async (body) => { requests.push(body); return docResponse(); } });
  const url = "https://team.feishu.cn/docx/doc1#embed-one";
  await store.openMessage({ conv: "larkx:c", messageId: "m1", url, lang: "en" });
  assert.equal(requests[0].lang, "en");
  const parentKey = C.messageTabKey("larkx:c", "m1", url);
  const childKey = C.childTabKey(docResponse().embedded_sheets[0]);
  const child = store.openChild(childKey);
  assert.equal(child.parentKey, parentKey);
  assert.equal(store.backToParent(childKey), true);
  assert.equal(store.snapshot().activeKey, parentKey);
  assert.equal(store.current().pendingBlock, "embed-one");
});

test("reopening the same task share dedupes to one tab and preserves state", async () => {
  const store = C.createStore({ request: async () => sheetResponse() });
  const t1 = await store.openTask({ task: "t", artifact: "a", share: "s" });
  store.rememberView({ scrollY: 90 });
  const t2 = await store.openTask({ task: "t", artifact: "a", share: "s" });
  assert.equal(t1, t2);
  assert.equal(store.order.length, 1);
  assert.equal(store.current().scrollY, 90);
});

test("dual open buttons use independent URLs and never move the sheet position", async () => {
  const res = sheetResponse();
  const store = C.createStore({ request: async () => res });
  await store.openTask({ task: "t", artifact: "a", share: "s" });
  store.rememberView({ scrollY: 120, scrollX: 60 });
  store.selectCell("H4");
  const tab = store.current();
  const urls = C.resolveShareURLs(tab.response, tab.shareMeta);
  assert.ok(urls.browser.includes("lk_jump_to_browser=true"));
  assert.ok(urls.app.startsWith("https://applink.feishu.cn/"));
  // Desktop only has an https URL -> must not claim the app launched.
  const desktopPlan = C.launchPlan(urls, false);
  assert.equal(desktopPlan.mode, "confirm-web");
  assert.equal(C.desktopLaunchKind(urls.desktop), "web-only");
  // Mobile uses the app link; browser remains independently available.
  const mobilePlan = C.launchPlan(urls, true);
  assert.equal(mobilePlan.mode, "open");
  assert.equal(mobilePlan.url, urls.app);
  assert.notEqual(urls.browser, urls.app);
  // A real custom scheme can be requested.
  const schemePlan = C.launchPlan({ ...urls, desktop: "feishu://docs/open?x=1" }, false);
  assert.equal(schemePlan.mode, "open");
  // Neither plan mutates the tab position.
  assert.deepEqual([tab.scrollY, tab.scrollX, tab.cell], [120, 60, "H4"]);
  assert.equal(store.current().cell, "H4");
});

test("share URL anchor fills missing location cell and block once", async () => {
  const store = C.createStore({
    request: async () => ({
      artifact: "a", share: "s", kind: "sheet", format: "csv",
      url: "https://team.feishu.cn/sheets/s1?sheet=t&range=H4",
      content: "[row=4] H4", row_indices: [4], col_indices: ["H"],
      // Deliberately no location object.
    }),
  });
  await store.openTask({
    task: "t", artifact: "a", share: "s",
    shareMeta: { url: "https://team.feishu.cn/sheets/s1?sheet=t&range=H4" },
  });
  const tab = store.current();
  assert.equal(tab.cell, "H4");
  assert.equal(tab.pendingBlock, null);

  const docStore = C.createStore({
    request: async () => ({
      artifact: "d", share: "ds", kind: "docx", format: "xml",
      url: "https://team.feishu.cn/docx/d1#block-abc",
      content: "<p id=\"block-abc\">x</p>",
    }),
  });
  await docStore.openTask({ task: "t", artifact: "d", share: "ds" });
  assert.equal(docStore.current().blockId, "block-abc");
  assert.equal(docStore.current().pendingBlock, "block-abc");
});

test("browser jump keeps sheet/range and adds the web flag", () => {
  const u = C.browserJumpURL("https://team.feishu.cn/sheets/s1?sheet=t&range=B2:C4&utm_source=x");
  const parsed = new URL(u);
  assert.equal(parsed.searchParams.get("range"), "B2:C4");
  assert.equal(parsed.searchParams.get("sheet"), "t");
  assert.equal(parsed.searchParams.get("lk_jump_to_browser"), "true");
});

test("view composes the sheet grid, gap labels and safe doc body", () => {
  const tx = (k, zh, vars) => vars ? zh.replace(/\{(\w+)\}/g, (_, m) => vars[m] ?? "") : zh;
  const view = V.createLarkView({ tx, svg: () => "" });
  const tab = { key: "k", title: "分工表", format: "csv", kind: "sheet", cell: "A1", response: sheetResponse() };
  const html = view.sheetHTML(tab);
  assert.match(html, /class="lk-grid"/);
  assert.match(html, /data-lk-cell="H4"/);
  assert.match(html, /省略行 2–3/);
  assert.match(html, /A1:H5/);

  const sparse = { ...tab, cell: "A1", response: sheetResponse({ col_indices: ["A", "B", "H"] }) };
  const sparseHtml = view.sheetHTML(sparse);
  assert.match(sparseHtml, /lk-gap[^>]*>…/);
  assert.match(sparseHtml, /C–G 列已省略/);

  const doc = { key: "d", title: "分工文档", format: "xml", kind: "docx", response: docResponse() };
  const docHtml = view.docHTML(doc);
  assert.match(docHtml, /data-lk-block="heading"/);
  assert.match(docHtml, /data-lk-embed="embed-one"[\s\S]*data-lk-embed-open="embed-one"[\s\S]*class="lk-grid"/);
  assert.equal((docHtml.match(/class="lk-grid"/g) || []).length, 1, "document mentions remain inline links");
  assert.doesNotMatch(docHtml, /id="lk-cell-/);
  assert.doesNotMatch(docHtml, /<script/i);
  assert.doesNotMatch(docHtml, /lk-doc-meta/);
  assert.equal(view.sourceBox({ source: { kind: "task", task: "t" } }), "");
  assert.match(view.errorHTML({ error: { status: 403 } }), /无权读取/);
  assert.match(view.errorHTML({ error: { status: 403 } }, true), /lk-error-inline/);
  assert.match(view.errorHTML({ error: { status: 418 } }), /读取飞书内容失败/);
  const tabs = view.tabsHTML({ keys: ["k"], activeKey: "k", tabs: [tab] });
  assert.match(tabs, /aria-selected="true"/);
  assert.match(tabs, /tabindex="0"/);
  assert.match(tabs, /data-lk-tab-x="k"/);
  const inactiveTabs = view.tabsHTML({ keys: ["k", "d"], activeKey: "d", tabs: [tab, doc] });
  assert.match(inactiveTabs.split("</span>")[0], /tabindex="-1"/);
});

test("reader error view shows clear reason, actionable hint and Feishu open link", () => {
  const tx = (k, zh) => zh;
  const view = V.createLarkView({ tx, svg: (n) => `<svg data-i="${n}"></svg>` });

  // 403 shows the native-style no-access card with inline permission request form and Feishu open link.
  const denied = view.errorHTML({
    error: {
      status: 403,
      message: "当前飞书用户无权读取此内容",
      request: { source: { kind: "message", url: "https://team.feishu.cn/docx/doc1" } },
      permissionApply: { supported: true, user_name: "Alice <script>" },
      permForm: { perm: "view", remark: "", submitting: false, reapplying: false, error: "" },
    },
  });
  assert.match(denied, /class="lk-perm-title">没有权限访问</);
  assert.match(denied, /<strong>Alice &lt;script&gt;<\/strong>/);
  assert.doesNotMatch(denied, /<script>/);
  assert.match(denied, /data-lk-perm-select/);
  assert.match(denied, /data-lk-perm-remark/);
  assert.match(denied, /class="btn primary block"[^>]*data-lk-perm-submit/);
  assert.match(denied, /class="btn small"[^>]*href="https:\/\/team\.feishu\.cn\/docx\/doc1\?lk_jump_to_browser=true"[^>]*data-lk-error-open/);
  assert.match(denied, /data-lk-retry/);

  // 403 applied state renders confirmation, remark summary, retry CTA, and reapply action.
  const txVars = (k, zh, vars) => (vars ? zh.replace(/\{(\w+)\}/g, (_, m) => vars[m] ?? "") : zh);
  const viewVars = V.createLarkView({ tx: txVars, svg: (n) => `<svg data-i="${n}"></svg>` });
  const applied = viewVars.errorHTML({
    error: {
      status: 403,
      request: { source: { kind: "message", url: "https://team.feishu.cn/wiki/w1" } },
      permissionApply: { supported: true, user_name: "Bob", applied: { perm: "view", remark: "<b>hi</b>", applied_at: 1 } },
      permForm: { perm: "view", remark: "", submitting: false, reapplying: false, error: "" },
    },
  });
  assert.match(applied, /已申请阅读权限/);
  assert.match(applied, /备注：&lt;b&gt;hi&lt;\/b&gt;/);
  assert.match(applied, /data-lk-perm-reapply/);
  assert.doesNotMatch(applied, /data-lk-perm-submit/);

  // 404 shows not-found guidance and Feishu link from shareMeta.
  const missing = view.errorHTML({
    error: {
      status: 404,
      message: "飞书内容不存在或已删除",
      request: { shareMeta: { url: "https://team.feishu.cn/wiki/w1" } },
    },
  });
  assert.match(missing, /飞书内容不存在或已删除/);
  assert.match(missing, /核对原链接/);
  assert.match(missing, /data-lk-error-open/);

  // 503 with specific server reason keeps detail and hint separate, and hides raw technical fallbacks.
  const busy = view.errorHTML({
    error: {
      status: 503,
      message: "飞书读取请求较多，请稍后重试",
      request: { source: { url: "https://team.feishu.cn/docx/doc1" } },
    },
  });
  assert.match(busy, /class="lk-error-msg">飞书读取请求较多，请稍后重试</);
  assert.match(busy, /class="lk-error-hint">/);

  const technical = view.errorHTML({
    error: {
      status: 502,
      message: "Bad Gateway",
      request: { source: { url: "javascript:alert(1)" } },
    },
  });
  assert.doesNotMatch(technical, /Bad Gateway/);
  assert.doesNotMatch(technical, /data-lk-error-open/, "non-Feishu URLs must not become open links");
});

test("reader tabs use the inbox's Feishu document icons", async () => {
  const { readFileSync } = await import("node:fs");
  const vm = await import("node:vm");
  globalThis.window = globalThis;
  try {
    vm.runInThisContext(readFileSync(path.join(web, "lark-doc-icons.js"), "utf8"));
    const tx = (k, zh) => zh;
    const view = V.createLarkView({ tx, svg: () => "<svg lucide></svg>" });
    const kinds = ["docx", "sheet", "bitable", "wiki", "slides"];
    const tabs = kinds.map((kind) => ({ key: kind, title: kind, kind, format: kind === "sheet" ? "csv" : "xml", response: {} }));
    const html = view.tabsHTML({ keys: kinds, activeKey: "docx", tabs });
    for (const kind of kinds) assert.match(html, new RegExp(`data-lk-tab="${kind}"[^>]*><svg class="lark-doc-icon" data-doc-icon="${kind}"`));
    assert.doesNotMatch(html, /class="lk-tab-name"[^>]*><svg lucide/);
  } finally {
    delete globalThis.duomuLarkDocIcons;
    delete globalThis.window;
  }
});

test("doc XML renders Feishu blocks: tables, mentions, cards, todos, code, callouts and columns", () => {
  const ctx = { icon: () => "", t: (k, zh) => zh, embedBlocks: new Set(), host: "team.feishu.cn",
    docURL: "https://team.feishu.cn/docx/D1", media: (t, k) => `/m?type=${k}&token=${t}` };
  const xml = '<title id="D1">文档标题</title>' +
    '<table id="t1"><colgroup><col width="170"/><col width="180"/></colgroup><thead><tr><th background-color="rgba(245,246,247,0.9)"><p id="p1">版本</p></th><th><p>用途</p></th></tr></thead>' +
    '<tbody><tr><td rowspan="2" vertical-align="top"><p>一期</p></td><td><chat_card id="c1" name="项目群" chat-id="oc_abc"></chat_card></td></tr></tbody></table>' +
    '<p>负责人：<cite type="user" user-id="ou_1" user-name="成员甲"></cite> 见 <cite type="doc" doc-id="DOC9" file-type="wiki" title="环境说明"></cite></p>' +
    '<checkbox id="x1" done="false">调研 <cite type="user" user-id="ou_2" user-name="成员乙"></cite></checkbox><checkbox id="x2" done="true">完成</checkbox>' +
    '<pre id="code1" lang="bash"><code>a<br/>b</code></pre>' +
    '<callout id="co" background-color="rgb(240,244,255)" border-color="javascript:alert(1)" emoji="💡"><p>一句话</p></callout>' +
    '<grid id="g"><column id="c1" width-ratio="0.8"><p>左</p></column><column id="c2" width-ratio="0.2"><p>右</p></column></grid>' +
    '<ul><li id="l1" folded="true">文字记录<ul><li>子项</li></ul></li></ul>' +
    '<html5-block id="h5" alt="时间线摘要"></html5-block><whiteboard id="wb" token="WB1" width="820" height="713"></whiteboard>' +
    '<p><code>curl https://x.example/i.sh</code><span text-color="rgb(46,161,33)">绿</span></p>';
  const html = C.xmlToSafeHTML(xml, ctx);
  assert.doesNotMatch(html, /文档标题/, "the title renders once, in the header");
  assert.equal(C.docTitle(xml), "文档标题");
  assert.match(html, /<table class="lk-table" style="width:350px"><colgroup><col style="width:170px">/);
  assert.match(html, /<td rowspan="2" data-lk-col0="1" style="vertical-align:top"><p>一期<\/p><\/td>/);
  assert.match(html, /<th class="lk-tint" style="--lk-bg:rgba\(245,246,247,0.9\)">/);
  assert.match(html, /class="lk-chat"[^>]*data-lk-block="c1"[\s\S]*项目群[\s\S]*openChatId=oc_abc/);
  assert.match(html, /class="lk-mention"[^>]*>.*成员甲<\/span>/);
  assert.match(html, /<a class="lk-mention-doc" href="https:\/\/team\.feishu\.cn\/wiki\/DOC9"/);
  assert.match(html, /<div class="lk-todo" data-lk-block="x1">[\s\S]*成员乙/);
  assert.match(html, /<div class="lk-todo done" data-lk-block="x2">/);
  assert.match(html, /lk-code-head">Bash<\/div><pre><code><span class="lk-code-line">a<\/span><span class="lk-code-line">b<\/span>/);
  assert.match(html, /class="lk-callout" data-lk-block="co" style="--lk-bg:rgb\(240,244,255\)">/);
  assert.doesNotMatch(html, /javascript:/);
  assert.match(html, /style="flex:0\.800 1 0"/);
  assert.match(html, /<details class="lk-fold"><summary>文字记录<\/summary><ul>/);
  assert.match(html, /class="lk-ph" data-lk-block="h5"[\s\S]*时间线摘要[\s\S]*href="https:\/\/team\.feishu\.cn\/docx\/D1#h5"/);
  assert.match(html, /data-lk-src="\/m\?type=whiteboard&amp;token=WB1"/);
  assert.match(html, /data-lk-media><\/div><template data-lk-fallback><div class="lk-ph" data-lk-block="wb">[\s\S]*画板[\s\S]*data-lk-media-retry[\s\S]*#wb"/,
    "a whiteboard that fails to load has Feishu's placeholder ready");
  assert.match(html, /<code>curl <a href="https:\/\/x\.example\/i\.sh"/);
  assert.match(html, /class="lk-ink" style="--lk-fg:rgb\(46,161,33\)"/);
  assert.deepEqual(C.docOutline('<h1 id="a">一</h1><table><h2 id="z">表内</h2></table><h2 id="b">二</h2>').map((h) => h.id), ["a", "b"]);
});

test("sheet look applies widths, heights, merges, fills, chips, mentions and links", () => {
  const res = {
    ...sheetResponse({ col_indices: ["A", "B"], content: "[row=1] 名称,负责人\n[row=2] O,@成员丙 x@y.com" }),
    sheets: [{ id: "tab1", title: "一" }, { id: "tab2", title: "二" }],
    location: { sheet_id: "tab1", sheet_title: "一", actual_range: "A1:B2" },
    sheet_style: {
      layout: { column_widths: [{ cols: "A:A", width: 37 }, { cols: "B:B", width: 149 }], row_heights: [{ rows: "2:2", type: "custom", height: 228 }],
        frozen_rows: 1, merged_cells: [] },
      cells: { ranges: [{ row_indices: [1, 2], col_indices: ["A", "B"], cells: [
        [{ b: 1, bg: "#faf1d1", ha: "center" }, {}],
        [{ dv: [["O", "#f8e6ab"]] }, { rt: [["mention", "@成员丙", null], ["link", "x@y.com", "mailto:x@y.com"]] }],
      ] }] },
    },
  };
  const view = V.createLarkView({ tx: (k, zh, v) => v ? zh.replace(/\{(\w+)\}/g, (_, m) => v[m] ?? "") : zh, svg: () => "" });
  const html = view.sheetHTML({ key: "s", format: "csv", kind: "sheet", response: res });
  assert.match(html, /<col style="width:37px"><col style="width:149px">/);
  assert.match(html, /<tr class="lk-frozen">/);
  assert.match(html, /<tr class="" style="height:228px">/);
  assert.match(html, /<td class="lk-tint lk-bold" style="--lk-bg:#faf1d1;text-align:center">/);
  assert.match(html, /<span class="lk-chip" style="--lk-bg:#f8e6ab">O<\/span>/);
  assert.match(html, /<span class="lk-at">@成员丙<\/span> <a href="mailto:x@y\.com"/);
  assert.match(html, /data-lk-sheet="tab2"/);
  assert.doesNotMatch(html, /data-lk-sheet="tab1"/);
});

test("lookup asks again for what the hub could not answer, and keeps what it did", async () => {
  const el = (dataset) => ({ dataset, querySelector: () => null });
  const body = {
    querySelectorAll: (sel) => sel === "[data-lk-user]" ? [el({ lkUser: "ou_1" }), el({ lkUser: "ou_2" })]
      : sel === "[data-lk-chat]" ? [el({ lkChat: "oc_1" })] : [],
    querySelector: () => null,
  };
  const asked = [];
  const lookup = C.createLookup({
    tx: (_k, zh) => zh,
    currentBody: () => body,
    post: async (req) => {
      asked.push(req);
      // ou_2's name is known, ou_1 and the group could not be read this time.
      return { users: { ou_2: { name: "Two" } }, chats: {}, retry: { users: req.pictures ? [] : ["ou_1"], chats: ["oc_1"] } };
    },
  });
  const settle = () => new Promise((resolve) => setTimeout(resolve, 0));
  lookup.fill();
  await settle();
  lookup.fill();
  await settle();
  const names = asked.filter((r) => !r.pictures);
  assert.deepEqual(names.map((r) => [r.users, r.chats]), [[["ou_1", "ou_2"], ["oc_1"]], [["ou_1"], ["oc_1"]]]);
});

test("unsupported embeds keep compact links while returned synced content renders", () => {
  const html = C.xmlToSafeHTML('<synced_reference id="sync"><p>Synced text</p></synced_reference>' +
    '<synced-reference id="missing"></synced-reference><bitable id="base"></bitable>' +
    '<readonly-block id="app"><p>Readable app text</p></readonly-block><sheet id="unavailable"></sheet>', {
    icon: () => "", t: (k, zh) => zh, docURL: "https://team.feishu.cn/docx/D1",
  });
  assert.match(html, /class="lk-synced" data-lk-block="sync"><p>Synced text<\/p>/);
  assert.match(html, /class="lk-ph" data-lk-block="missing"[^>]*>.*#missing/);
  assert.match(html, /class="lk-ph" data-lk-block="base"[^>]*>.*#base/);
  assert.match(html, /data-lk-block="app"><p>Readable app text<\/p>/);
  assert.match(html, /class="lk-ph" data-lk-block="unavailable"[^>]*>.*#unavailable/);
});

test("tabTitle falls back to XML docTitle when response title is absent", () => {
  const view = V.createLarkView({ tx: (k, zh) => zh, svg: () => "" });
  const tab = {
    key: "m", kind: "docx", format: "xml", title: "",
    response: { kind: "docx", format: "xml", content: '<title id="d1">虚构方案文档</title><p>正文</p>' },
  };
  assert.equal(view.tabTitle(tab), "虚构方案文档");
  const untitled = { key: "m2", kind: "docx", format: "xml", title: "", response: { kind: "docx", format: "xml", content: "<p>正文</p>" } };
  assert.equal(view.tabTitle(untitled), "飞书内容");
});

test("captioned images in columns and callouts include captions and failure-reason placeholders", () => {
  const ctx = { icon: () => "", t: (k, zh) => zh, host: "team.feishu.cn",
    docURL: "https://team.feishu.cn/docx/D1", media: (t, k) => `/m?type=${k}&token=${t}` };
  const xml = '<grid id="g1"><column id="c1" width-ratio="0.5"><img id="i1" src="TOK1" width="1170" height="2532" caption="通话独立页&#xA;"/></column>' +
    '<column id="c2" width-ratio="0.5"><img id="i2" token="TOK2" width="1170" height="2532" caption="打开字幕"/></column></grid>' +
    '<callout id="co1" emoji="📋"><h5 id="h1"><span text-color="rgb(143,149,158)">参考</span></h5><img id="i3" src="TOK3" width="600" height="400" caption="块内附图"/></callout>' +
    '<img id="i4" caption="缺失图"/>';
  const html = C.xmlToSafeHTML(xml, ctx);
  assert.match(html, /data-lk-src="\/m\?type=image&amp;token=TOK1"[\s\S]*?<figcaption>通话独立页<\/figcaption>/);
  assert.match(html, /data-lk-src="\/m\?type=image&amp;token=TOK2"[\s\S]*?<figcaption>打开字幕<\/figcaption>/);
  assert.match(html, /class="lk-callout"[\s\S]*?data-lk-src="\/m\?type=image&amp;token=TOK3"[\s\S]*?<figcaption>块内附图<\/figcaption>/);
  assert.match(html, /<template data-lk-fallback><div class="lk-ph" data-lk-block="i1"[\s\S]*?<p data-lk-ph-reason>[^<]+<\/p>[\s\S]*?data-lk-media-retry/);
  assert.match(html, /class="lk-ph" data-lk-block="i4"[\s\S]*?缺失图[\s\S]*?<p data-lk-ph-reason>[^<]+<\/p>/);
});

test("video and file attachment blocks render view-only placeholder cards with name, type, size and Feishu link", () => {
  const ctx = {
    icon: (name) => `<i data-ico="${name}"></i>`,
    t: (k, zh) => zh,
    docURL: "https://team.feishu.cn/docx/D1",
    media: () => { throw new Error("attachments must not request hub media route"); },
  };
  const xml = '<figure id="vid1" view-type="Preview"><source id="vidsrc" name="demo-clip.mp4" mime="video/mp4" size="46792" token="TOK_V"/></figure>' +
    '<figure id="file1" view-type="Preview"><source id="filesrc" name="trace-log.jsonl" mime="application/octet-stream" size="5771" token="TOK_F"/></figure>' +
    '<source id="aud1" name="voice-note.m4a" mime="audio/mp4" size="1048576"/>';
  const html = C.xmlToSafeHTML(xml, ctx);
  assert.match(html, /class="lk-ph" data-lk-block="vid1"[\s\S]*?data-ico="video"[\s\S]*?<strong>demo-clip\.mp4<\/strong><p>视频 · MP4 · 45\.7 KB<\/p>[\s\S]*?href="https:\/\/team\.feishu\.cn\/docx\/D1#vid1"/);
  assert.match(html, /class="lk-ph" data-lk-block="file1"[\s\S]*?data-ico="file"[\s\S]*?<strong>trace-log\.jsonl<\/strong><p>文件附件 · JSONL · 5\.6 KB<\/p>[\s\S]*?href="https:\/\/team\.feishu\.cn\/docx\/D1#file1"/);
  assert.match(html, /class="lk-ph" data-lk-block="aud1"[\s\S]*?data-ico="volume-2"[\s\S]*?<strong>voice-note\.m4a<\/strong><p>音频 · M4A · 1 MB<\/p>[\s\S]*?href="https:\/\/team\.feishu\.cn\/docx\/D1#aud1"/);
  assert.doesNotMatch(html, /<video|<audio|download=/);
});

test("auto-numbered headings preserve seq-marker in both body and outline", () => {
  const xml = '<title id="D1">方案文档</title>' +
    '<h1 id="h1" seq="auto" seq-marker="1.">总体目标</h1>' +
    '<h2 id="h2" seq="auto" seq-marker="1.1.">接口契约</h2>' +
    '<h1 id="h3">附录</h1>';
  const html = C.xmlToSafeHTML(xml, { icon: () => "", t: (k, zh) => zh, docURL: "https://team.feishu.cn/docx/D1" });
  assert.match(html, /<h1 data-lk-block="h1"><span class="lk-h-seq">1\.<\/span> 总体目标<\/h1>/);
  assert.match(html, /<h2 data-lk-block="h2"><span class="lk-h-seq">1\.1\.<\/span> 接口契约<\/h2>/);
  assert.match(html, /<h1 data-lk-block="h3">附录<\/h1>/);
  assert.deepEqual(C.docOutline(xml), [
    { level: 1, id: "h1", text: "1. 总体目标" },
    { level: 2, id: "h2", text: "1.1. 接口契约" },
    { level: 1, id: "h3", text: "附录" },
  ]);
});

test("plain-text http(s) URLs reuse markdown.js rules: stop before Chinese text, ellipses, dashes, and skip links/code", () => {
  const xml = '<p id="p1">设计稿：https://example.com/design/abc?node=1&amp;t=2，参考 (https://example.com/wiki/Foo_(bar))。</p>' +
    '<p id="p1b">访问https://a.com即可，见https://b.com/p……以及https://c.com/q——结束</p>' +
    '<p id="p2">忽略 ftp://example.com/a、javascript:alert(1) 和 www.example.com。</p>' +
    '<p id="p3">已有链接：<a href="https://example.com/keep">https://example.com/keep</a> 与 <a href="https://example.com/c"><code>https://example.com/c</code></a></p>' +
    '<pre id="c1" lang="json"><code>{"url": "https://example.com/in-code"}</code></pre>';
  const html = C.xmlToSafeHTML(xml, { icon: () => "", t: (k, zh) => zh, docURL: "https://team.feishu.cn/docx/D1" });
  assert.match(html, /设计稿：<a href="https:\/\/example\.com\/design\/abc\?node=1&amp;t=2" target="_blank" rel="noopener noreferrer">https:\/\/example\.com\/design\/abc\?node=1&amp;t=2<\/a>，参考 \(<a href="https:\/\/example\.com\/wiki\/Foo_\(bar\)" target="_blank" rel="noopener noreferrer">https:\/\/example\.com\/wiki\/Foo_\(bar\)<\/a>\)。/);
  assert.match(html, /访问<a href="https:\/\/a\.com\/" target="_blank" rel="noopener noreferrer">https:\/\/a\.com<\/a>即可，见<a href="https:\/\/b\.com\/p" target="_blank" rel="noopener noreferrer">https:\/\/b\.com\/p<\/a>……以及<a href="https:\/\/c\.com\/q" target="_blank" rel="noopener noreferrer">https:\/\/c\.com\/q<\/a>——结束/);
  assert.doesNotMatch(html, /href="ftp:|href="javascript:|href="http:\/\/www\.example\.com/);
  assert.match(html, /<a href="https:\/\/example\.com\/keep" target="_blank" rel="noopener noreferrer">https:\/\/example\.com\/keep<\/a>/);
  assert.match(html, /<a href="https:\/\/example\.com\/c" target="_blank" rel="noopener noreferrer"><code>https:\/\/example\.com\/c<\/code><\/a>/);
  assert.doesNotMatch(html, /lk-code-line[^>]*>[\s\S]*?<a /);
});

test("table header_column marks only true column-0 cells even with rowspan and emits async lookup hooks", () => {
  const xml = '<table id="tbl1"><colgroup><col width="120"/><col width="240"/></colgroup><tbody>' +
    '<tr><td rowspan="2"><p>PRD</p></td><td><p>第一行</p></td></tr>' +
    '<tr><td><p>第二行</p></td></tr>' +
    '<tr><td background-color="rgb(255,245,157)"><p>备注</p></td><td><p>第三行</p></td></tr>' +
    '</tbody></table>';
  const html = C.xmlToSafeHTML(xml, {
    icon: () => "", t: (k, zh) => zh, docURL: "https://team.feishu.cn/docx/D1",
    tableMeta: { tbl1: { header_column: true } },
  });
  assert.match(html, /<td rowspan="2" data-lk-row0="1" data-lk-col0="1" class="lk-th-col"><p>PRD<\/p><\/td><td data-lk-row0="1"><p>第一行<\/p><\/td>/);
  assert.match(html, /<tr><td><p>第二行<\/p><\/td><\/tr>/);
  assert.match(html, /<td data-lk-col0="1" class="lk-tint lk-th-col" style="--lk-bg:rgb\(255,245,157\)"><p>备注<\/p><\/td>/);
  assert.match(html, /<div class="lk-table-box" data-lk-block="tbl1" data-lk-table="tbl1"><div class="lk-table-wrap"><table class="lk-table"/);
});

test("neutral gray text and callout map to semantic classes while authored fg/bg combos stay intact", () => {
  const xml = '<callout id="co1" background-color="rgb(245,246,247)" border-color="rgb(239,240,241)" emoji="📋">' +
    '<h5 id="h5"><span text-color="rgb(143,149,158)">灰字标题</span></h5>' +
    '<p><span text-color="rgb(216,57,49)">红字</span><span text-color="rgb(31,35,41)" background-color="rgb(255,245,157)">黄底黑字</span>' +
    '<span text-color="rgb(143,149,158)" background-color="rgb(255,245,157)">黄底灰字</span></p></callout>' +
    '<callout id="co2" background-color="rgb(240,244,255)" border-color="rgb(186,206,253)" emoji="💡"><p>蓝框</p></callout>' +
    '<h7 id="h7" seq="auto" seq-marker="1.1.1.">七级标题</h7><h9 id="h9">九级标题</h9>';
  const html = C.xmlToSafeHTML(xml, { icon: () => "", t: (k, zh) => zh, docURL: "https://team.feishu.cn/docx/D1" });
  assert.match(html, /<div class="lk-callout" data-lk-block="co1">/);
  assert.match(html, /<span class="lk-ink-muted">灰字标题<\/span>/);
  assert.match(html, /<span class="lk-ink" style="--lk-fg:rgb\(216,57,49\)">红字<\/span>/);
  assert.match(html, /<span class="lk-ink lk-tint" style="--lk-fg:rgb\(31,35,41\);--lk-bg:rgb\(255,245,157\)">黄底黑字<\/span>/);
  assert.match(html, /<span class="lk-ink lk-tint" style="--lk-fg:rgb\(143,149,158\);--lk-bg:rgb\(255,245,157\)">黄底灰字<\/span>/);
  assert.match(html, /<div class="lk-callout" data-lk-block="co2" style="--lk-bg:rgb\(240,244,255\);--lk-line:rgb\(186,206,253\)">/);
  assert.match(html, /<div class="lk-h lk-h7" role="heading" aria-level="7" data-lk-block="h7"><span class="lk-h-seq">1\.1\.1\.<\/span> 七级标题<\/div>/);
  assert.match(html, /<div class="lk-h lk-h9" role="heading" aria-level="9" data-lk-block="h9">九级标题<\/div>/);
  assert.deepEqual(C.docOutline(xml), [
    { level: 5, id: "h5", text: "灰字标题" },
    { level: 7, id: "h7", text: "1.1.1. 七级标题" },
    { level: 9, id: "h9", text: "九级标题" },
  ]);
});

test("table lookup runs in its own cancellable request after names/owner and never delays switching documents", async () => {
  const makeBody = (docId, docRev, userId, tableId) => {
    const classes = new Set();
    const td = { classList: { add: (c) => classes.add(c) }, _classes: classes };
    const box = { dataset: { lkTable: tableId }, querySelectorAll: (s) => (s === "td[data-lk-col0]" ? [td] : []) };
    const nameNode = { textContent: "" };
    const userEl = { dataset: { lkUser: userId }, querySelector: (s) => (s === ".lk-mention-name" ? nameNode : null) };
    const metaEl = { dataset: { lkDocMeta: docId, lkDocRev: String(docRev) }, childElementCount: 0, append() {}, ownerDocument: { createElement: () => ({ className: "", dataset: {}, append() {}, textContent: "" }) } };
    return {
      td,
      nameNode,
      querySelector: (s) => (s === "[data-lk-doc-meta]" ? metaEl : null),
      querySelectorAll: (s) => (s === "[data-lk-user]" ? [userEl] : s === "[data-lk-table]" ? [box] : []),
    };
  };
  const bodyA = makeBody("DOC_A", 3, "ou_a", "tbl_a");
  const bodyB = makeBody("DOC_B", 1, "ou_b", "tbl_b");
  let active = bodyA;
  const calls = [];
  const tableA = deferred();
  const tableASignals = [];
  const lookup = C.createLookup({
    tx: (_k, zh) => zh,
    currentBody: () => active,
    post: (req, opts = {}) => {
      calls.push(req);
      if (req.tables_only && req.doc === "DOC_A") {
        tableASignals.push(opts.signal);
        return tableA.promise;
      }
      if (req.tables_only && req.doc === "DOC_B") {
        return Promise.resolve({ users: {}, chats: {}, tables: { tbl_b: { header_column: true } }, retry: {} });
      }
      if (req.pictures) return Promise.resolve({ users: {}, chats: {}, retry: {} });
      const users = {};
      if (req.users?.includes("ou_a")) users.ou_a = { name: "甲" };
      if (req.users?.includes("ou_b")) users.ou_b = { name: "乙" };
      return Promise.resolve({ users, chats: {}, doc: req.doc ? { owner: req.users?.[0] || "" } : undefined, retry: {} });
    },
  });

  // 1. Open Doc A: first request has users/doc WITHOUT tables; owner/name lands even while tables_only stays pending.
  lookup.fill();
  await new Promise((r) => setTimeout(r, 20));
  assert.equal(calls[0].tables, undefined, "initial names/owner lookup must not bundle tables");
  assert.equal(bodyA.nameNode.textContent, "甲", "names must land before slow tables_only resolves");
  const tblCallA = calls.find((c) => c.tables_only && c.doc === "DOC_A");
  assert.ok(tblCallA, "tables_only request should start after names/owner");
  assert.equal(tableASignals[0]?.aborted, false);

  // 2. Switch to Doc B while Doc A's tables_only is still pending: Doc A's table fetch aborts immediately, Doc B finishes right away.
  active = bodyB;
  lookup.fill();
  assert.equal(tableASignals[0]?.aborted, true, "switching documents must abort previous tables_only request");
  await new Promise((r) => setTimeout(r, 20));
  assert.equal(bodyB.nameNode.textContent, "乙");
  assert.equal(bodyB.td._classes.has("lk-th-col"), true);

  // 3. Switching back to Doc A retries its previously aborted tables_only request cleanly.
  tableA.resolve({ users: {}, chats: {}, tables: { tbl_a: { header_column: true } }, retry: {} });
  active = bodyA;
  lookup.fill();
  await new Promise((r) => setTimeout(r, 20));
  assert.equal(tableASignals.length, 2, "reopening Doc A after abort should retry tables_only");
  assert.equal(bodyA.td._classes.has("lk-th-col"), true);
});
