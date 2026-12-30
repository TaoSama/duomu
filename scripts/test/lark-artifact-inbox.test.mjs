import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import path from "node:path";
import vm from "node:vm";

const here = path.dirname(fileURLToPath(import.meta.url));
const source = readFileSync(path.resolve(here, "../../web/app-lark-artifact-inbox.js"), "utf8");

function harness(options = {}) {
  let register, locator, onVisibility;
  const reader = {
    applyExtensionState() {},
    configure(deps) { reader.deps = deps; onVisibility = deps.onVisibility; },
    setMessageLocator(fn) { locator = fn; },
    close() { reader.closeCalls = (reader.closeCalls || 0) + 1; },
  };
  const listeners = {};
  const context = vm.createContext({
    duomuApp: { register(fn) { register = fn; } },
    window: {
      duomuLarkReader: reader,
      duomuLarkCore: {
        resolveShareURLs: (res) => ({ browser: res.browser_url }),
        kindLabel: (kind, t) => kind === "docx" ? t("larkReader.kindDoc", "飞书文档") : "",
      },
      addEventListener(type, fn) { listeners[type] = fn; },
    },
    document: { querySelector() { return options.node?.() || null; } },
    location: { hash: "#/auto" },
    CSS: { escape: String },
    requestAnimationFrame: (fn) => fn(),
  });
  vm.runInContext(source, context, { filename: "app-lark-artifact-inbox.js" });
  const shared = {
    autoData: {}, autoTab: "", inboxCur: "", inboxDetail: null,
    inboxOlder: { next: "", error: "" },
    store: { set() {} },
    openAuto() { shared.openAutoCalls = (shared.openAutoCalls || 0) + 1; },
    async openInboxConv(conv) { shared.inboxCur = conv; },
    async loadInboxOlder() {},
  };
  Object.assign(shared, options.shared);
  const iterator = register(shared);
  const { value: bindings } = iterator.next();
  if (bindings) Object.defineProperties(shared, Object.getOwnPropertyDescriptors(bindings));
  iterator.next();
  return { shared, locator, listeners, reader, visibility: (visible, root) => onVisibility(visible, root) };
}

function messageNode(conv) {
  return { closest: () => ({ getAttribute: () => conv }) };
}

test("source locator opens the real conversation and returns its mounted message", async () => {
  const node = messageNode("larkx:chat");
  const h = harness({ node: () => node });
  const result = await h.locator("larkx:chat", "om1");
  assert.equal(result, node);
  assert.equal(h.shared.inboxCur, "larkx:chat");
  assert.equal(h.shared.openAutoCalls, 1);
});

test("source locator paginates older history until the message is mounted", async () => {
  const node = messageNode("larkx:chat");
  let mounted = false, loads = 0;
  const h = harness({
    node: () => mounted ? node : null,
    shared: {
      inboxOlder: { next: "older", error: "" },
      async loadInboxOlder() {
        loads++;
        mounted = true;
        h.shared.inboxOlder.next = "";
      },
    },
  });
  const result = await h.locator("larkx:chat", "om-old");
  assert.equal(result, node);
  assert.equal(loads, 1);
});

test("source locator reports unavailable initial history instead of a missing message", async () => {
  for (const flags of [{ history_unavailable: true }, { history_connecting: true }]) {
    const h = harness({ shared: { inboxDetail: flags } });
    await assert.rejects(h.locator("larkx:chat", "om1"), /history/i);
  }
});

test("source locator reports older-history errors instead of a missing message", async () => {
  const h = harness({
    node: () => null,
    shared: {
      inboxOlder: { next: "older", error: "" },
      async loadInboxOlder() { h.shared.inboxOlder.error = "HTTP 502"; },
    },
  });
  await assert.rejects(h.locator("larkx:chat", "om-missing"), /502|history/i);
});

test("an explicit locator retries a valid cursor after an older-page failure", async () => {
  const node = messageNode("larkx:chat");
  let mounted = false, loads = 0;
  const h = harness({
    node: () => mounted ? node : null,
    shared: {
      inboxOlder: { next: "older-cursor", error: "HTTP 502" },
      async loadInboxOlder() {
        loads++;
        h.shared.inboxOlder.error = "";
        h.shared.inboxOlder.next = "";
        mounted = true;
      },
    },
  });
  assert.equal(await h.locator("larkx:chat", "om-old"), node);
  assert.equal(loads, 1);
});

test("a failed explicit older-page retry stays unavailable without looping", async () => {
  let loads = 0;
  const h = harness({
    node: () => null,
    shared: {
      inboxOlder: { next: "older-cursor", error: "HTTP 502" },
      async loadInboxOlder() {
        loads++;
        h.shared.inboxOlder.error = "HTTP 502 again";
      },
    },
  });
  await assert.rejects(h.locator("larkx:chat", "om-old"), /502/);
  assert.equal(loads, 1);
});

test("source locator reports pagination that cannot advance instead of a missing message", async () => {
  let loads = 0;
  const h = harness({
    node: () => null,
    shared: {
      inboxOlder: { next: "stuck", error: "" },
      async loadInboxOlder() { loads++; },
    },
  });
  await assert.rejects(h.locator("larkx:chat", "om-missing"), /history|cursor/i);
  assert.equal(loads, 1);
});

test("source locator reports the twelve-page limit with a remaining cursor", async () => {
  let loads = 0;
  const h = harness({
    node: () => null,
    shared: {
      inboxOlder: { next: "page-0", error: "" },
      async loadInboxOlder() {
        loads++;
        h.shared.inboxOlder.next = `page-${loads}`;
      },
    },
  });
  await assert.rejects(h.locator("larkx:chat", "om-old"), /history|page/i);
  assert.equal(loads, 12);
});

test("source locator accepts a message mounted by the final allowed page", async () => {
  const node = messageNode("larkx:chat");
  let loads = 0;
  const h = harness({
    node: () => (loads >= 12 ? node : null),
    shared: {
      inboxOlder: { next: "page-0", error: "" },
      async loadInboxOlder() {
        loads++;
        h.shared.inboxOlder.next = `page-${loads}`;
      },
    },
  });
  const result = await h.locator("larkx:chat", "om-old");
  assert.equal(result, node);
  assert.equal(loads, 12);
});

test("source locator returns null only after history is fully exhausted", async () => {
  let loads = 0;
  const h = harness({
    node: () => null,
    shared: {
      inboxOlder: { next: "older", error: "" },
      async loadInboxOlder() { loads++; h.shared.inboxOlder.next = ""; },
    },
  });
  assert.equal(await h.locator("larkx:chat", "om-missing"), null);
  assert.equal(loads, 1);
});

test("source locator rejects a different extension without opening anything", async () => {
  const h = harness({ node: () => null });
  assert.equal(await h.locator("other:chat", "om1"), null);
  assert.equal(h.shared.inboxCur, "");
  assert.equal(h.shared.openAutoCalls, undefined);
});

test("reader API uses the shared hub client and forwards cancellation", async () => {
  const calls = [];
  const h = harness({ shared: { api: async (path, opts) => { calls.push({ path, opts }); return { ok: true }; } } });
  const signal = { aborted: false };
  assert.deepEqual(await h.reader.deps.api({ task: "t" }, { signal }), { ok: true });
  assert.equal(calls.length, 1);
  assert.equal(calls[0].path, "/api/super/lark-artifact/read");
  assert.equal(calls[0].opts.body.task, "t");
  assert.equal(calls[0].opts.signal, signal);
});

test("Feishu content opens in the file reader and closes with it", () => {
  const el = (id) => ({ id, textContent: "", classList: { list: new Set(), add(...c) { c.forEach((x) => this.list.add(x)); }, remove(...c) { c.forEach((x) => this.list.delete(x)); }, contains(c) { return this.list.has(c); }, toggle(c, on) { on ? this.list.add(c) : this.list.delete(c); } } });
  const app = el("app"), name = el("fv-name"), pathEl = el("fv-path");
  const body = Object.assign(el("fv-body"), { replaceChildren(node) { node.parentNode = body; } });
  const nodes = { "#app": app, "#fv-body": body, "#fv-name": name, "#fv-path": pathEl };
  const panes = [], dismissed = [], feedback = [], bars = [];
  const h = harness({
    shared: {
      $: (sel) => nodes[sel],
      fileSeq: 0, fvCur: {}, quoteSelection: { clear() {} },
      abortFileLoad() {}, closeFeedbackMenu() {}, syncFileBar(prefix, opts) { bars.push(opts); },
      tx: (key, zh) => zh, toast() {}, feedbackContext: () => "collie", loadTargetDefault() {},
      drawFeedback() { feedback.push(h.shared.fvCur); },
      showFilePane(path, fromHistory, options) { panes.push([path, fromHistory, options]); app.classList.add("has-file"); },
      // The real close steps history back first, then releases the tabs.
      dismissFile() { dismissed.push(true); },
      closeFilePane() { app.classList.remove("has-file"); h.shared.releaseLarkPane(true); },
    },
  });
  const root = el("lark-artifact-reader");
  h.visibility(true, root);
  assert.equal(root.parentNode, body);
  assert.equal(panes.length, 1);
  assert.equal(panes[0][2].lark, true);
  assert.equal(app.classList.contains("has-lark-file"), true);
  assert.equal(h.shared.fvCur, null);
  assert.deepEqual(feedback, [null]); // the quote bar follows: no file to quote
  h.visibility(true, root); // already showing
  assert.equal(panes.length, 1);

  // The title shows in the file reader's own header, the browser link in its
  // header actions, and the body quotes like a file: by section, to the block.
  const block = (tagName, id, text) => ({ tagName, dataset: { lkBlock: id }, textContent: text });
  const blocks = [block("H2", "h1", "背景"), block("P", "p1", "第一段"), block("P", "p2", "第二段")];
  const content = { querySelectorAll: (sel) => sel === "[data-lk-block]" ? blocks : [] };
  const tab = { title: "Doc", kind: "docx", format: "xml",
    response: { url: "https://team.feishu.cn/docx/D1#old", browser_url: "https://team.feishu.cn/docx/D1?web", revision_id: 7 } };
  feedback.length = 0;
  h.reader.deps.onRender({ title: "Doc", subtitle: "飞书文档", tab, body: content });
  assert.equal(name.textContent, "Doc");
  assert.equal(pathEl.textContent, "飞书文档");
  assert.equal(bars.at(-1).wideHref, "https://team.feishu.cn/docx/D1?web");
  assert.equal(bars.at(-1).wideTitle, "在浏览器中打开");
  assert.equal(bars.at(-1).wideKey, "reader.openInBrowser");
  const cur = h.shared.fvCur;
  assert.equal(cur.kind, "lark");
  assert.equal(cur.node, "飞书文档");
  assert.equal(cur.path, "https://team.feishu.cn/docx/D1");
  assert.equal(cur.root, content);
  assert.deepEqual(blocks.map((b) => b.dataset.sourceLine), ["1", "2", "3"]);
  assert.equal(JSON.stringify(cur.quoteAt(3)), JSON.stringify({ kind: "lark", heading: "背景", url: "https://team.feishu.cn/docx/D1#p2" }));
  assert.equal(feedback.length, 1); // the quote bar redraws for the new content

  // Closing the last tab closes the file reader.
  h.visibility(false, root);
  assert.equal(dismissed.length, 1);
  // Until then both classes stay, so no frame shows one without the other.
  assert.equal(app.classList.contains("has-file"), true);
  assert.equal(app.classList.contains("has-lark-file"), true);
  h.shared.closeFilePane();
  assert.equal(app.classList.contains("has-file"), false);
  assert.equal(app.classList.contains("has-lark-file"), false);
  assert.equal(h.reader.closeCalls, undefined); // it had closed by itself

  // Closing the file reader, or showing a file in it, closes the tabs.
  h.visibility(true, root);
  h.shared.releaseLarkPane(true);
  h.shared.releaseLarkPane(true);
  assert.equal(h.reader.closeCalls, 1);
  assert.equal(app.classList.contains("has-lark-file"), false);
  h.visibility(false, root);
  assert.equal(dismissed.length, 1);
});

test("reader media click forwards gallery items to the shared image lightbox", () => {
  const opened = [];
  const h = harness({
    shared: {
      openLightbox(items, index) { opened.push({ items, index }); },
    },
  });
  const items = [{ url: "/api/super/lark-artifact/media?type=image&token=IMG1", alt: "独立页" }];
  h.reader.deps.onMediaOpen(items, 0);
  assert.deepEqual(opened, [{ items, index: 0 }]);
});
