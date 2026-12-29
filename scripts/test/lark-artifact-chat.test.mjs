import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const web = (name) => readFileSync(new URL("../../web/" + name, import.meta.url), "utf8");

function loadCore() {
  const context = vm.createContext({ URL, window: {} });
  context.globalThis = context;
  for (const name of ["icons.js", "lark-doc-icons.js", "markdown.js", "inbox-message.js"]) vm.runInContext(web(name), context);
  context.duomuIcons = context.window.duomuIcons;
  context.duomuLarkDocIcons = context.window.duomuLarkDocIcons;
  context.duomuInboxMessage = context.window.duomuInboxMessage;
  vm.runInContext(web("app-lark-artifact-core.js"), context);
  return context;
}
const zh = (key, text) => text;

test("text links become one compact card per readable document, none for attached ones", () => {
  const { duomuLarkCore: C, duomuLarkDocIcons: icons } = loadCore();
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
  assert.match(cards[0], /<a class="im-link-card reply-file-lark" href="https:\/\/team\.feishu\.cn\/docx\/Doc123\?from=chat"/);
  assert.match(cards[0], /<strong class="im-link-title">飞书文档<\/strong>/);
  assert.doesNotMatch(cards[0], /data-lark-title|im-link-meta/);
  assert.ok(cards[0].includes(icons.svg("docx")));
  assert.match(cards[1], /data-lark-title="v1\.4 核对表"/);
  assert.match(cards[1], /<strong class="im-link-title">v1\.4 核对表<\/strong><span class="im-link-meta"><span class="im-link-seg im-link-type">飞书电子表格<\/span>/);
  assert.match(cards[2], /data-lark-kind="wiki"[^>]*>[^]*知识库文档/);
  assert.equal(C.textLinkCards([doc], [{ url: doc + "#x", text: "t" }], zh), "");
});

test("document identity and labels follow the hub's readable shapes", () => {
  const { duomuLarkCore: C } = loadCore();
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

// The inbox's link-card from the extension paints over the message's own card.
test("a card takes the extension's preview: Feishu's title, type, owner and update time", () => {
  const { duomuLarkCore: C } = loadCore();
  const card = (title) => ({ dataset: title ? { larkTitle: title } : {}, innerHTML: "",
    getAttribute: (k) => k === "href" ? "https://team.feishu.cn/docx/D1?from=chat" : null });
  const found = { kind: "link-card", url: "https://team.feishu.cn/docx/D1?from=chat", text: "升级指南",
    tone: "docx", name: "飞书文档", meta: "示例用户", updated_at: "2026-12-14T08:00:00Z", resolved: true };
  const titled = card("附件名");
  C.paintLinkPreview(titled, found);
  assert.match(titled.innerHTML, /<strong class="im-link-title">升级指南<\/strong><span class="im-link-meta"><span class="im-link-seg im-link-type">飞书文档<\/span><span class="im-link-sep" aria-hidden="true">·<\/span><span class="im-link-seg im-link-author" title="示例用户">示例用户<\/span><span class="im-link-sep" aria-hidden="true">·<\/span><time class="im-link-seg im-link-time" datetime="2026-12-14T08:00:00Z" title="更新于 [^"]+" aria-label="更新于 [^"]+"><span class="visually-hidden">更新于 [^<]+<\/span><span class="im-link-time-text" aria-hidden="true">[^<]+<\/span><\/time>/);
  assert.equal(titled.dataset.larkTitle, "升级指南", "the reader tab gets Feishu's title");
  const painted = titled.innerHTML;
  C.paintLinkPreview(titled, { ...found, text: "改了" });
  assert.equal(titled.innerHTML, painted, "painted once");
  // Unanswered: the message's title stays, and a type-only fallback adds nothing.
  for (const [el, fallback] of [[card("附件名"), { ...found, text: "飞书文档", meta: "", resolved: false }],
    [card(""), { ...found, text: "飞书文档", meta: "", resolved: false }]]) {
    C.paintLinkPreview(el, fallback);
    assert.equal(el.innerHTML, "");
  }
  const blocked = card("");
  C.paintLinkPreview(blocked, { ...found, text: "飞书文档（无权限访问）", meta: "", updated_at: "", resolved: false });
  assert.match(blocked.innerHTML, /飞书文档（无权限访问）/);
  assert.equal(blocked.dataset.larkTitle, undefined);
});

function loadChat({ readable = true, known = true, external = "claude:abc" } = {}) {
  const core = loadCore();
  const listeners = {}, opened = [], fetched = [];
  const reader = {
    readable: () => readable, extensionKnown: () => known,
    onReadableChange() {}, openLink: (p) => opened.push(p),
  };
  const context = vm.createContext({
    duomuLarkCore: core.duomuLarkCore, duomuLarkReader: reader, URL,
    document: {
      addEventListener: (type, fn) => { listeners[type] = fn; },
      querySelectorAll: () => [],
    },
    MutationObserver: class { observe() {} },
    requestAnimationFrame: (fn) => fn(),
  });
  context.globalThis = context;
  vm.runInContext(web("app-lark-artifact-chat.js"), context);
  context.duomuLarkChat.configure({ pane: () => "w1:p2", external: () => external, fetchExtensions: () => fetched.push("ext") });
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

test("chat Feishu links open the reader for Duomu entries and agent sessions", () => {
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
  const context = vm.createContext({ duomuLarkCore: core.duomuLarkCore, AbortController, setTimeout, clearTimeout });
  context.globalThis = context;
  vm.runInContext(web("app-lark-artifact-store.js"), context);
  const bodies = [];
  const store = context.duomuLarkCore.createStore({ request: async (body) => { bodies.push(body); return { content: "<p>x</p>", format: "xml", title: "" }; } });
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

// A Duomu reply in the main chat holding the given link cards.
function chatSurface(cards) {
  const select = (sel) => sel.startsWith("a.reply-file-lark")
    ? cards.filter((a) => !sel.includes(":not([data-lk-preview])") || !a.dataset.lkPreview)
    : sel === "a[href]" ? cards : [];
  const msg = {
    isConnected: true, querySelectorAll: select, querySelector: () => null,
    getAttribute: (k) => k === "data-id" ? "e1" : null,
    closest: (sel) => sel === ".msg.assistant" ? msg : sel.includes("#super-thread") ? {} : null,
  };
  const surface = { querySelectorAll: (sel) => sel === ".msg.assistant" ? [msg] : select(sel) };
  return { msg, surface };
}
const linkCard = (url, data = {}) => ({ dataset: { larkUrl: url, ...data }, innerHTML: "",
  getAttribute: (k) => k === "href" ? url : null, closest: (sel) => sel.startsWith(".reply-files") ? {} : null });

function loadChatWithCards(surface, cards, retryLater = () => 0) {
  const core = loadCore();
  const context = vm.createContext({
    duomuLarkCore: core.duomuLarkCore, URL, console: { warn() {} }, setTimeout: retryLater,
    duomuLarkReader: { readable: () => true, extensionKnown: () => true, onReadableChange() {}, openLink() {} },
    document: { addEventListener() {}, querySelectorAll: () => [surface] },
    MutationObserver: class { observe() {} },
    requestAnimationFrame: (fn) => fn(),
  });
  context.globalThis = context;
  vm.runInContext(web("app-lark-artifact-chat.js"), context);
  context.duomuLarkChat.configure({ cards });
  return context.duomuLarkChat;
}
const settle = () => new Promise((resolve) => setTimeout(resolve, 0));

test("chat cards ask the Feishu extension once for the inbox's preview of their links", async () => {
  const doc = "https://team.feishu.cn/docx/Doc1", sheet = "https://team.feishu.cn/sheets/Sht1";
  const cards = [linkCard(doc), linkCard(sheet, { larkTitle: "核对表" }), linkCard(doc)];
  const asked = [], later = [];
  const answers = [
    // The sheet is not settled yet (e.g. the extension is still signing in).
    [{ kind: "link-card", url: doc, text: "升级指南", tone: "docx", name: "飞书文档", meta: "示例用户", resolved: true },
      { kind: "link-card", url: "https://team.feishu.cn/docx/Other", text: "没问过", resolved: true }],
    [{ kind: "link-card", url: sheet, text: "发布核对表", tone: "sheet", name: "电子表格", resolved: true }],
  ];
  const chat = loadChatWithCards(chatSurface(cards).surface, async (urls) => {
    asked.push(urls);
    return { cards: answers.shift() };
  }, (fn) => later.push(fn));
  await settle();
  const seen = () => JSON.parse(JSON.stringify(asked));
  assert.deepEqual(seen(), [[doc, sheet]]);
  for (const card of [cards[0], cards[2]]) {
    assert.match(card.innerHTML, /升级指南[^]*示例用户/);
    assert.equal(card.dataset.larkTitle, "升级指南");
  }
  assert.equal(cards[1].innerHTML, "", "an unsettled card keeps its own title");
  assert.equal(cards[1].dataset.lkPreview, undefined);
  cards.push(linkCard(doc));
  chat.rescan();
  await settle();
  assert.deepEqual(seen(), [[doc, sheet]], "nothing asked again before the pause");
  assert.match(cards[3].innerHTML, /升级指南/, "a card drawn later is painted from the answer");
  later.forEach((fn) => fn());
  await settle();
  assert.deepEqual(seen(), [[doc, sheet], [sheet]], "after the pause only the unsettled link is asked again");
  assert.match(cards[1].innerHTML, /发布核对表/);
});

test("without an answer from the extension, chat cards stay as drawn and ask again later", async () => {
  const doc = "https://team.feishu.cn/docx/D1";
  const cards = [linkCard(doc)];
  let asked = 0;
  const later = [];
  const chat = loadChatWithCards(chatSurface(cards).surface, async () => { asked++; throw new Error("503"); },
    (fn) => later.push(fn));
  await settle();
  chat.rescan();
  await settle();
  assert.equal(asked, 1, "a failed ask waits before asking again");
  assert.equal(cards[0].innerHTML, "");
  assert.equal(cards[0].dataset.lkPreview, undefined);
  later.forEach((fn) => fn());
  await settle();
  assert.equal(asked, 2, "the page asks again by itself after the pause");
});

test("a sign-in prompt in place of the extension state asks for it again later", async () => {
  const { surface } = chatSurface([linkCard("https://team.feishu.cn/docx/D1")]);
  let known = false, asked = 0;
  const context = vm.createContext({
    duomuLarkCore: loadCore().duomuLarkCore, URL, console: { warn() {} }, setTimeout: () => 0,
    duomuLarkReader: { readable: () => false, extensionKnown: () => known, onReadableChange() {}, openLink() {} },
    document: { addEventListener() {}, querySelectorAll: () => [surface] },
    MutationObserver: class { observe() {} },
    requestAnimationFrame: (fn) => fn(),
  });
  context.globalThis = context;
  vm.runInContext(web("app-lark-artifact-chat.js"), context);
  // A 401 shows the sign-in box and the fetch resolves without an answer.
  context.duomuLarkChat.configure({ fetchExtensions: async () => { asked++; } });
  await settle();
  context.duomuLarkChat.rescan();
  await settle();
  assert.equal(asked, 2, "asked again after signing in");
  known = true;
  context.duomuLarkChat.rescan();
  await settle();
  assert.equal(asked, 2, "a known state is not asked for again");
});

test("chat link cards fill the message column at uniform width on desktop and mobile", () => {
  const css = web("rich-text.css");
  assert.match(css, /\.msg\s+ul\.reply-files:has\(>\s*li\s*>\s*\.im-link-card\)\s*\{[^}]*\bwidth:\s*100%\s*;/);
  assert.match(css, /\.msg\s+\.reply-files\s*>\s*li:has\(>\s*\.im-link-card\)\s*\{[^}]*\bflex:\s*1\s+0\s+100%\s*;[^}]*\bwidth:\s*100%\s*;/);
  assert.match(css, /\.msg\s+\.reply-files\s*>\s*li\s*>\s*\.im-link-card\s*\{[^}]*\bwidth:\s*100%\s*;/);
  assert.doesNotMatch(css, /\.im-link-card\s*\{[^}]*420px/);
  assert.match(css, /@media\s*\(max-width:\s*760px\)[^]*?\.msg\s+ul\.reply-files\s*\{[^}]*\bwidth:\s*100%\s*;/);
});
