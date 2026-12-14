import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const web = (name) => readFileSync(new URL("../../web/" + name, import.meta.url), "utf8");

function loadCore() {
  const context = vm.createContext({ URL, window: {} });
  context.globalThis = context;
  for (const name of ["icons.js", "lark-doc-icons.js"]) vm.runInContext(web(name), context);
  context.collieIcons = context.window.collieIcons;
  context.collieLarkDocIcons = context.window.collieLarkDocIcons;
  vm.runInContext(web("app-lark-artifact-core.js"), context);
  return context;
}
const zh = (key, text) => text;

test("text links become one compact card per readable document, none for attached ones", () => {
  const { collieLarkCore: C, collieLarkDocIcons: icons } = loadCore();
  const doc = "https://team.feishu.cn/docx/Doc123?from=chat";
  const html = C.textLinkCards(["https://team.feishu.cn/docx/Att456"], [
    { url: doc, text: "team.feishu.cn/docx/Doc123?from=chat" },
    { url: "https://TEAM.feishu.cn/docx/Doc123#b1", text: "同一篇" },
    { url: "https://team.feishu.cn/docx/Att456?x=1", text: "已作附件" },
    { url: "https://team.feishu.cn/sheets/Sht1", text: "v1.4 核对表" },
    { url: "https://team.feishu.cn/wiki/Wik1", text: "https://team.feishu.cn/wiki/Wik1" },
    { url: "https://team.feishu.cn/base/Bas1", text: "多维表格不可点读" },
    { url: "https://team.feishu.cn/docx/Doc123/extra", text: "多余路径" },
    { url: "https://example.com/docx/Doc999", text: "非飞书" },
  ], zh, " data-lk-text-card");
  const cards = [...html.matchAll(/<li data-lk-text-card><a [^]*?<\/a><\/li>/g)].map(([card]) => card);
  assert.equal(cards.length, 3);
  assert.match(cards[0], /href="https:\/\/team\.feishu\.cn\/docx\/Doc123\?from=chat"/);
  assert.match(cards[0], /<span class="reply-file-name">飞书文档<\/span>/);
  assert.doesNotMatch(cards[0], /data-lark-title|reply-file-meta/);
  assert.ok(cards[0].includes(icons.svg("docx")));
  assert.match(cards[1], /data-lark-title="v1\.4 核对表"/);
  assert.match(cards[1], /<span class="reply-file-meta" aria-hidden="true">飞书电子表格<\/span>/);
  assert.match(cards[2], /data-lark-kind="wiki"[^>]*>[^]*知识库文档/);
  assert.equal(C.textLinkCards([doc], [{ url: doc + "#x", text: "t" }], zh), "");
});

test("document identity and labels follow the hub's readable shapes", () => {
  const { collieLarkCore: C } = loadCore();
  assert.deepEqual({ ...C.larkDocRef("https://X.larkoffice.com/sheets/S1?range=A1") },
    { canonical: "https://x.larkoffice.com/sheets/S1", kind: "sheet" });
  for (const raw of ["http://team.feishu.cn/docx/a", "https://team.feishu.cn/base/a", "https://team.feishu.cn/docx/a/b", "https://evil.com/docx/a"]) {
    assert.equal(C.larkDocRef(raw), null, raw);
  }
  assert.equal(C.kindLabel("bitable", zh), "多维表格");
  assert.equal(C.kindLabel("sheet", zh), "飞书电子表格");
  assert.equal(C.linkTitle("team.feishu.cn/docx/a"), "");
  assert.equal(C.linkTitle(" 升级指南 "), "升级指南");
});

function loadChat({ readable = true, known = true, external = "claude:abc" } = {}) {
  const core = loadCore();
  const listeners = {}, opened = [], fetched = [];
  const reader = {
    readable: () => readable, extensionKnown: () => known,
    onReadableChange() {}, openLink: (p) => opened.push(p),
  };
  const context = vm.createContext({
    collieLarkCore: core.collieLarkCore, collieLarkReader: reader, URL,
    document: {
      addEventListener: (type, fn) => { listeners[type] = fn; },
      querySelectorAll: () => [],
    },
    MutationObserver: class { observe() {} },
    requestAnimationFrame: (fn) => fn(),
  });
  context.globalThis = context;
  vm.runInContext(web("app-lark-artifact-chat.js"), context);
  context.collieLarkChat.configure({ pane: () => "w1:p2", external: () => external, fetchExtensions: () => fetched.push("ext") });
  // surface: the thread container id; entry: the message's data-id.
  const anchor = (href, { surface = "super-thread", entry = "e7", data = {}, text = href, card = false } = {}) => {
    const msg = {
      getAttribute: (k) => k === "data-id" ? entry : null,
      closest: (sel) => sel.split(", ").includes("#" + surface) ? {} : null,
    };
    return {
      textContent: text, dataset: data,
      classList: { contains: (name) => card && name === "reply-file-lark" },
      getAttribute: (k) => k === "href" ? href : null,
      closest: (sel) => sel === "a[href]" ? anchor.last : sel === ".msg.assistant" ? msg : null,
    };
  };
  const click = (a, extra = {}) => {
    anchor.last = a;
    const ev = { target: a, button: 0, prevented: false, preventDefault() { this.prevented = true; }, stopPropagation() {}, ...extra };
    listeners.click(ev);
    return ev.prevented;
  };
  return { anchor, click, opened, fetched };
}

test("chat Feishu links open the reader for Collie entries and agent sessions", () => {
  const { anchor, click, opened } = loadChat();
  const doc = "https://team.feishu.cn/docx/Doc123?from=chat";
  assert.equal(click(anchor(doc, { card: true, text: "升级指南 飞书文档", data: { larkUrl: doc, larkTitle: "升级指南" } })), true);
  assert.equal(click(anchor("https://team.feishu.cn/wiki/W1", { surface: "run-thread", entry: "e8", text: "知识库页" })), true);
  assert.equal(click(anchor(doc, { surface: "thread", entry: "" })), true);
  assert.equal(click(anchor(doc, { surface: "x-thread", entry: "virtual-1" })), true);
  // An untitled card shows its kind label; that label is not the document title.
  assert.equal(click(anchor(doc, { card: true, text: "飞书文档", data: { larkUrl: doc } })), true);
  assert.deepEqual(JSON.parse(JSON.stringify(opened.map(({ opener, ...p }) => p))), [
    { entry: "e7", url: doc, title: "升级指南", kind: "docx" },
    { entry: "e8", url: "https://team.feishu.cn/wiki/W1", title: "知识库页", kind: "wiki" },
    { session: "pane:w1:p2", url: doc, title: "", kind: "docx" },
    { session: "ext:claude:abc", url: doc, title: "", kind: "docx" },
    { entry: "e7", url: doc, title: "", kind: "docx" },
  ]);
  for (const [a, extra] of [
    [anchor(doc, { surface: "inbox-detail" })], [anchor(doc, { entry: "" })],
    [anchor("https://team.feishu.cn/base/B1")], [anchor("https://example.com/docx/D1")],
    [anchor(doc), { metaKey: true }], [anchor(doc), { button: 1 }],
  ]) assert.equal(click(a, extra), false);
  assert.equal(opened.length, 5);
});

test("an external thread without a session never reads as the open pane", () => {
  const { anchor, click, opened } = loadChat({ external: "" });
  assert.equal(click(anchor("https://team.feishu.cn/docx/Doc123", { surface: "x-thread" })), false);
  assert.equal(opened.length, 0);
});

test("without larkx confirmed on, chat Feishu links stay plain links", () => {
  const { anchor, click, opened } = loadChat({ readable: false, known: false });
  assert.equal(click(anchor("https://team.feishu.cn/docx/Doc123")), false);
  assert.equal(opened.length, 0);
});

test("the reader opens a chat link on behalf of its entry or session", async () => {
  const core = loadCore();
  const context = vm.createContext({ collieLarkCore: core.collieLarkCore, AbortController, setTimeout, clearTimeout });
  context.globalThis = context;
  vm.runInContext(web("app-lark-artifact-store.js"), context);
  const bodies = [];
  const store = context.collieLarkCore.createStore({ request: async (body) => { bodies.push(body); return { content: "<p>x</p>", format: "xml", title: "" }; } });
  await store.openLink({ entry: "e7", url: "https://team.feishu.cn/docx/D1", title: "升级指南", kind: "docx" });
  await store.openLink({ session: "pane:w1:p2", url: "https://team.feishu.cn/docx/D1", kind: "docx" });
  assert.deepEqual(JSON.parse(JSON.stringify(bodies)), [
    { entry: "e7", url: "https://team.feishu.cn/docx/D1" },
    { session: "pane:w1:p2", url: "https://team.feishu.cn/docx/D1" },
  ]);
  const tabs = store.snapshot().tabs;
  assert.equal(tabs.length, 2, "an entry and a session link are separate tabs");
  assert.equal(tabs[0].title, "升级指南", "an untitled document keeps the attachment title");
});
