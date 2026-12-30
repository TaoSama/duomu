import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";
import { readAppSource } from "./app-source.cjs";

const source = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");
function loadDocs(globals) {
  const context = vm.createContext({
    setTimeout: (fn, delay) => setTimeout(fn, delay).unref(), clearTimeout, document: { addEventListener() {} }, ...globals,
    window: Object.assign(globals.window, { addEventListener() {} }),
  });
  for (const file of ["inbox-emoji.js", "lark-doc-icons.js", "inbox-docs.js", "inbox-history.js"]) vm.runInContext(source(file), context);
  return context;
}

test("document redraws release the previous scroll handler and mount the next card once", async () => {
  const handlers = new Map();
  const window = { duomuMarkdown: { esc: (text) => String(text ?? "") }, duomuIcons: { svg: () => "" } };
  let current, focused;
  class Editor {
    attributes = [{ name: "data-doc-input", value: "" }];
    focus() { focused = this; }
    setSelectionRange(start, end) {
      this.selectionStart = start;
      this.selectionEnd = end;
    }
  }
  function card() {
    const scroller = {
      scrollTop: 0,
      listeners: new Set(),
      querySelector: () => ({}),
      addEventListener(type, handler) { assert.equal(type, "scroll"); this.listeners.add(handler); },
      removeEventListener(type, handler) { assert.equal(type, "scroll"); this.listeners.delete(handler); },
    };
    const editor = new Editor();
    const context = { open: false, setAttribute() { this.open = true; } };
    return {
      scroller, editor, context,
      dataset: { docCard: "doc:example" },
      querySelector(selector) {
        if (selector === ".doc-scroll") return scroller;
        if (selector === '[data-doc-input=""]') return editor;
        if (selector === ".doc-context" || (selector === ".doc-context[open]" && context.open)) return context;
        if (selector === '[data-doc-mode][aria-pressed="true"]') {
          return { focus: () => { this.focused = true; } };
        }
        return null;
      },
      replaceWith(next) { current = next; },
      contains: (node) => node === editor,
    };
  }
  const detail = {
    conv: { id: "doc:example", name: "Notes" },
    msgs: [{ id: "row", doc_notice: { id: "notice", unread: true, comment_id: "thread" } }],
    doc: { url: "https://example.test/doc", result: { comments: [{ id: "thread", replies: [{ id: "reply", text: "Comment" }] }] } },
  };
  const document = {
    get activeElement() { return focused; },
    querySelector: () => current,
    addEventListener: (type, handler) => handlers.set(type, handler),
    createElement: () => ({
      set innerHTML(html) {
        const next = html ? card() : null;
        this.content = {
          firstElementChild: next,
          querySelector: (selector) => selector === ".doc-card" ? next : null,
        };
      },
    }),
  };
  loadDocs({
    window, document, URL, CSS: { escape: String }, HTMLTextAreaElement: Editor,
  });
  const docs = window.duomuInboxDocs, history = window.duomuInboxHistory;
  const root = {
    querySelector: (selector) => selector === ".doc-card" ? current : null,
    replaceChildren(next) { current = next.firstElementChild; },
  };
  history.patchList(root, docs.render(detail));
  docs.bind();
  const checkMounted = () => {
    docs.mount(current);
    assert.equal(current.scroller.listeners.size, 1);
  };
  checkMounted();
  current.scroller.scrollTop = 24;
  for (const listener of current.scroller.listeners) listener();
  for (const mode of ["ai", "direct", "collie"]) {
    const previous = current;
    const button = { dataset: { docMode: mode }, closest: () => current };
    await handlers.get("click")({ target: { closest: () => button } });
    assert.notEqual(current, previous);
    assert.equal(previous.scroller.listeners.size, 0);
    assert.equal(current.scroller.scrollTop, 24);
    assert.equal(current.focused, true);
    checkMounted();
  }
  const beforePrefill = current;
  assert.equal(docs.prefill(detail, "Draft"), true);
  assert.equal(beforePrefill.scroller.listeners.size, 0);
  checkMounted();
  const beforePatch = current;
  beforePatch.editor.focus();
  beforePatch.editor.setSelectionRange(1, 3);
  beforePatch.context.open = true;
  history.patchDetail(root, docs.render(detail), true);
  assert.equal(beforePatch.scroller.listeners.size, 0);
  assert.equal(focused, current.editor);
  assert.deepEqual([focused.selectionStart, focused.selectionEnd], [1, 3]);
  assert.equal(current.context.open, true);
  checkMounted();
  const beforeClose = current;
  history.patchDetail(root, "", false);
  assert.equal(beforeClose.scroller.listeners.size, 0);
});

test("document discussions render safe links, reply counts and unavailable notices", () => {
  const escape = (value) => String(value ?? "").replace(/[&<>"']/g, (c) =>
    ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c]);
  const window = { duomuMarkdown: { esc: escape }, duomuIcons: { svg: () => "" } };
  loadDocs({ window, URL, TypeError });
  const render = window.duomuInboxDocs.render;
  const conv = { id: "doc:example-rich", name: "示例文档 <草稿>" };
  const url = "https://example.test/wiki/file?view=full";
  const msgs = [
    { id: "notice-1", text: "第一条评论摘要", doc_notice: { id: "notice-1", kind: "comment" } },
    { id: "notice-2", text: "后续回复摘要", doc_notice: { id: "notice-2", kind: "reply" } },
  ];
  const comments = { status: "ok", can_reply: true, comments: [{
    id: "thread", quote: "批注原文", block: "example_block", next: "page",
    replies: [
      { id: "root", author: "示例作者", text: "请查阅说明", parts: [
        { text: "请查阅\n" }, { text: "<说明>", url: "http://example.test/docx/reference" },
        { text: "失效链接", url: "javascript:alert(1)" }, { text: "无协议链接", url: "//example.test" },
        { text: "含空格", url: "https://example.test/raw space" }, { text: "含制表符", url: "https://example.test/raw\tpath" },
        { text: "已编码空格", url: "https://example.test/encoded%20space" },
      ] },
      { id: "second", text: "已补充", at_me: true },
    ],
  }, { id: "whole", whole: true, title: "另一条讨论", replies: [] }] };
  const html = render({ conv, msgs, doc: { url, result: comments } });
  assert.match(html, /示例文档 &lt;草稿&gt;/);
  assert.match(html, /href="https:\/\/example.test\/wiki\/file\?view=full"/);
  assert.match(html, /href="https:\/\/example.test\/wiki\/file\?view=full&amp;preview_comment_id=thread#example_block"/);
  assert.match(html, /href="http:\/\/example.test\/docx\/reference"[^>]*>&lt;说明&gt;<\/a>/);
  assert.match(html, /请查阅\n/);
  assert.doesNotMatch(html, /href="(?:javascript:|\/\/|https:\/\/example.test\/raw)/);
  assert.match(html, /href="https:\/\/example.test\/encoded%20space"/);
  for (const text of ["批注原文", "1+ 条回复", "另一条讨论", "加载更多回复", "@你", "已补充"]) {
    assert.ok(html.includes(text), text);
  }
  const result = { status: "web_unavailable" };
  const setup = render({ conv, msgs, doc: { url, result } });
  assert.match(setup, /暂时无法读取完整评论/);
  assert.doesNotMatch(setup, /授权|#\/auto\/hooks/);
  assert.match(setup, /第一条评论摘要/);
  assert.match(setup, /后续回复摘要/);
  assert.match(setup, /href="https:\/\/example.test\/wiki\/file\?view=full"/);
  assert.doesNotMatch(setup, /#example_block/);
});

test("AI drafts display the comment excerpts used for drafting", async () => {
  const handlers = new Map();
  const window = { duomuMarkdown: { esc: (text) => String(text ?? "") }, duomuIcons: { svg: () => "" } };
  const document = {
    querySelector: () => null,
    addEventListener: (type, handler) => handlers.set(type, handler),
  };
  loadDocs({ window, document, URL, CSS: { escape: String } });
  const docs = window.duomuInboxDocs;
  const detail = { conv: { id: "doc:example", name: "示例文档" }, doc: { result: {
    status: "ok", can_draft: true, comments: [{ id: "thread", block: "block", quote: "批注示例", replies: [] }],
  } } };
  const actions = [];
  docs.bind(async (url, options) => {
    if (url === "/api/inbox/draft?id=draft") return { status: "done", draft: "回复草稿示例" };
    const action = options.body.action;
    actions.push(action);
    assert.equal(action, "draft");
    return { id: "draft", context: ["引用：批注示例", "示例作者：评论内容"] };
  });
  const click = (dataset) => {
    const button = { dataset, closest: () => ({ dataset: { docCard: detail.conv.id } }) };
    return handlers.get("click")({ target: { closest: () => button } });
  };

  docs.render(detail);
  await click({ docMode: "ai" });
  await click({ docAction: "generate" });
  await new Promise(setImmediate);
  const drafted = docs.render(detail);
  assert.match(drafted, /<details class="doc-context">[^]*示例作者：评论内容[^]*<\/details>/);
  assert.deepEqual(actions, ["draft"]);
});

function documentFixture() {
  const handlers = new Map(), timers = new Map(), calls = [];
  let now = 1, activeCard, finishPrepare;
  const window = { duomuMarkdown: { esc: (text) => String(text ?? "") }, duomuIcons: { svg: () => "" } };
  const dialog = { close: (value) => calls.push({ dialog: value }) };
  const context = loadDocs({
    window, URL, CSS: { escape: String }, Date: { now: () => now },
    document: {
      querySelector: (selector) => selector === ".doc-card" ? activeCard : null,
      querySelectorAll: () => [dialog],
      addEventListener: (type, handler) => handlers.set(type, handler),
    },
    setTimeout: (fn, delay) => { timers.set(fn, now + delay); return fn; },
    clearTimeout: (fn) => timers.delete(fn),
  });
  const docs = window.duomuInboxDocs;
  docs.bind(async (_url, { body }) => {
    calls.push(body);
    if (body.action === "ai_settings") {
      const { on, ...settings } = body.settings;
      return { available: true, enabled: on ?? true, trigger: "/ask", handler: "agent", ...settings };
    }
    if (body.action === "prepare_reply") return new Promise((resolve) => { finishPrepare = resolve; });
    if (body.action === "replies") return { next: body.cursor === "reply-first" ? "reply-next" : "", replies: [{ id: "loaded", text: "Loaded reply" }] };
    assert.equal(body.action, "list");
    return { next: "comments-next", comments: [{ id: "loaded-thread", title: "Loaded discussion" }] };
  });
  const detail = (id) => ({
    conv: { id: "larkx:doc:" + id, name: "Sample document", kind: "doc" },
    doc: { result: { status: "ok", next: "comments-first", can_reply: true, comments: [
      { id: "thread", replies: [{ id: "first", text: "First reply" }], next: "reply-first" },
    ] } },
  });
  const card = (detail) => {
    const scroller = { querySelector: () => null, addEventListener() {}, removeEventListener() {} };
    return {
      dataset: { docCard: detail.conv.id },
      querySelector: () => scroller,
      remove() { activeCard = null; calls.push({ removed: detail.conv.id }); },
    };
  };
  return {
    docs, context, detail, calls, timers, ...window.duomuInboxHistory,
    finishPrepare: () => finishPrepare({ ref: "reply", account: "account-a" }),
    mount(detail) { activeCard = card(detail); docs.mount(activeCard); return activeCard; },
    click(detail, docAction, fields) {
      const button = { dataset: { docAction, ...fields }, closest: () => card(detail) };
      return handlers.get("click")({ target: { closest: () => button } });
    },
    advance(ms) {
      now += ms;
      for (const [fn, at] of [...timers]) {
        if (at > now) continue;
        timers.delete(fn);
        fn();
      }
    },
  };
}

test("document headers prefer the resolved Wiki target and fall back to the conversation type", () => {
  const { docs, detail } = documentFixture();
  const wiki = detail("wiki-icon");
  wiki.conv.doc_type = "wiki";
  const icon = (input) => docs.render(input).match(/class="inbox-ava"><svg class="lark-doc-icon" data-doc-icon="([^"]+)"/)?.[1];
  assert.equal(icon(wiki), "wiki");
  wiki.doc.result.target_type = "sheets";
  assert.equal(icon(wiki), "sheet");
  wiki.doc.result.target_type = "";
  assert.equal(icon(wiki), "wiki");
});

test("releasing a document starts expiration and preserves its draft after reclaiming pages", async () => {
  const f = documentFixture(), doc = f.detail("first");
  f.docs.render(doc);
  const card = f.mount(doc);
  assert.equal(f.docs.prefill(doc, "Independent draft"), true);
  await f.click(doc, "replies");
  await f.click(doc, "list");
  f.advance(f.DETAIL_TTL_MS + 1);
  const refreshed = f.docs.render(f.detail("first"));
  assert.match(refreshed, /Loaded reply/);
  assert.match(refreshed, /Loaded discussion/);
  await f.click(doc, "replies");
  await f.click(doc, "list");
  assert.deepEqual(f.calls.map((body) => body.cursor), ["reply-first", "comments-first", "reply-next", "comments-next"]);

  f.docs.release(card);
  assert.equal(f.timers.size, 1);
  f.advance(f.DETAIL_TTL_MS);
  assert.equal(f.timers.size, 0);
  const reopened = f.docs.render(f.detail("first"));
  assert.doesNotMatch(reopened, /Loaded reply|Loaded discussion/);
  assert.match(reopened, /Independent draft/);
  await f.click(doc, "replies");
  await f.click(doc, "list");
  assert.deepEqual(f.calls.slice(-2).map((body) => body.cursor), ["reply-first", "comments-first"]);
});

test("opening beyond the document limit discards the least recently used pages", async () => {
  const f = documentFixture();
  const docs = Array.from({ length: f.DETAIL_CACHE_SIZE + 1 }, (_, index) => f.detail(index));
  for (const doc of docs.slice(0, -1)) {
    f.docs.render(doc);
    await f.click(doc, "replies");
  }
  f.docs.render(docs[0]);
  f.docs.render(docs.at(-1));
  assert.match(f.docs.render(docs[0]), /Loaded reply/);
  assert.doesNotMatch(f.docs.render(docs[1]), /Loaded reply/);
});

test("an account switch observed on inbox refresh clears mounted and cached document data", async () => {
  const f = documentFixture(), detail = f.detail("first"), id = detail.conv.id;
  let channel = { account_key: "first-account" };
  const inboxDetails = new Map([
    [id, { detail }],
    ["chat", { detail: { conv: { id: "chat" } } }],
    ["larkx:chat", { detail: { conv: { id: "larkx:chat", ext: "larkx" } } }],
  ]);
  const closed = [];
  Object.assign(f.context, {
    inboxPreload: { stop() {} }, forgetClosedInboxConvs() {},
    inboxDetails, inboxCur: id, autoData: { inbox: { channel_sync: { larkx: channel } } },
    api: async () => ({ channel_sync: { larkx: channel } }),
    duomuExt: { learn() {} },
    closeInboxConv: (...args) => closed.push(args),
  });
  const app = readAppSource();
  const part = (from, to) => app.slice(app.indexOf(from), app.indexOf(to, app.indexOf(from)));
  const { fetchAuto, activeRequest } = vm.runInContext([
    'const AUTO_PATH = { inbox: "/api/inbox" }; const autoInflight = {}, autoErr = {}; const view = "auto", hostedPage = null;',
    'let inboxDocAccount, signedInAccount, inboxKnown = {}, inboxLoading = { id: inboxCur }; const tabShell = undefined;',
    part("  function forgetInboxAccount(", "  function forgetInboxExtension("),
    part("  function fetchAuto(", "  let activeInboxLink"),
    "({fetchAuto, activeRequest: () => inboxLoading})",
  ].join("\n"), f.context);

  f.docs.render(detail);
  const card = f.mount(detail);
  f.docs.prefill(detail, "Account draft");
  await f.click(detail, "replies");
  const preparing = f.click(detail, "review");

  channel = { state: "pending" };
  await fetchAuto("inbox");
  assert.equal(inboxDetails.has(id), true);
  assert.deepEqual(closed, []);

  channel = { account_key: "second-account" };
  await fetchAuto("inbox");
  assert.equal(activeRequest(), null);
  assert.equal(card._releaseDoc, undefined);
  assert.deepEqual([...inboxDetails.keys()], ["chat"]);
  assert.deepEqual(closed, [[true, false]]);
  assert.deepEqual(f.calls.slice(-2), [{ removed: id }, { dialog: "cancel" }]);
  f.finishPrepare();
  await preparing;
  assert.deepEqual(f.calls.slice(-2), [{ removed: id }, { dialog: "cancel" }]);
  assert.doesNotMatch(f.docs.render(f.detail("first")), /Loaded reply|Account draft/);
});


test("whole-comment reply input follows the current action capabilities", () => {
  const handlers = new Map();
  const window = { duomuMarkdown: { esc: (text) => String(text ?? "") }, duomuIcons: { svg: () => "" } };
  const document = { addEventListener: (type, handler) => handlers.set(type, handler) };
  loadDocs({ window, document, URL });
  const docs = window.duomuInboxDocs;
  const result = { status: "ok", can_reply: true, can_reply_whole: true,
    comments: [{ id: "whole", whole: true, replies: [] }] };
  const conv = { id: "doc:whole", name: "示例文档" };
  const preview = { disabled: true };
  const card = { dataset: { docCard: conv.id }, querySelector: () => preview };
  const input = (value) => handlers.get("input")({ target: { value, matches: () => true, closest: () => card } });
  docs.bind(async () => {});
  docs.render({ conv, doc: { result } });
  input("全文评论回复");
  assert.equal(preview.disabled, false);
  input(" ");
  assert.equal(preview.disabled, true);
  docs.render({ conv, doc: { result: { ...result, can_reply_whole: false } } });
  input("全文评论回复");
  assert.equal(preview.disabled, true);
});

test("a switched scan account displays a prompt to reopen the document", () => {
  const window = { duomuMarkdown: { esc: (text) => String(text ?? "") }, duomuIcons: { svg: () => "" } };
  loadDocs({ window, URL });
  const html = window.duomuInboxDocs.render({
    conv: { id: "doc:switched", name: "示例文档" },
    doc: { result: { status: "account_mismatch" } },
  });
  assert.match(html, /扫码账号已变更，请重新打开文档/);
});

test("comment links replace old preview IDs and locate threads without blocks", async () => {
  const handlers = new Map();
  const window = { duomuMarkdown: { esc: (text) => String(text ?? "").replaceAll("&", "&amp;") }, duomuIcons: { svg: () => "" } };
  const document = { querySelector: () => null, addEventListener: (type, handler) => handlers.set(type, handler) };
  loadDocs({ window, document, URL, CSS: { escape: String } });
  const docs = window.duomuInboxDocs;
  docs.bind(async () => {});
  for (const route of ["docx", "wiki", "sheets", "base"]) {
    const conv = { id: "doc:links-" + route, name: "示例文档" };
    const url = "https://example.test/" + route + "/file?preview_comment_id=old&view=full#old_block";
    const result = { status: "ok", comments: [{ id: "one", block: "new_block", replies: [] }, { id: "two", replies: [] }] };
    const detail = { conv, doc: { result, url } };
    const anchor = (html) => html.match(/href="([^"]+)"[^>]*>定位到评论<\/a>/)[1];
    const first = anchor(docs.render(detail));
    const base = "https://example.test/" + route + "/file?preview_comment_id=";
    assert.equal(first, base + "one&amp;view=full" + (["docx", "wiki"].includes(route) ? "#new_block" : ""));
    const button = { dataset: { docThread: "two" }, closest: () => ({ dataset: { docCard: conv.id } }) };
    await handlers.get("click")({ target: { closest: () => button } });
    assert.equal(anchor(docs.render(detail)), base + "two&amp;view=full");
  }
});

test("document detail shows unconfirmed read-back only when needed", () => {
  const window = { duomuMarkdown: { esc: (text) => String(text ?? "") }, duomuIcons: { svg: () => "" } };
  loadDocs({ window, URL });
  const render = window.duomuInboxDocs.render;
  const detail = { conv: { id: "doc:read", name: "示例文档", unread: 0, app_unread: 2 },
    msgs: [{ id: "notice", text: "文档通知", doc_notice: { unread: true, seen: true } }],
    doc: { read_back: true, result: { status: "ok" } } };
  assert.match(render(detail), /飞书仍有未读通知。重新打开文档可同步/);
  assert.match(render({ ...detail, read_error: "飞书已读尚未确认" }), /飞书已读尚未确认/);
  assert.doesNotMatch(render({ ...detail, doc: { ...detail.doc, read_back: false } }), /重新打开文档|同步为飞书已读/);
  assert.doesNotMatch(render({ ...detail, conv: { ...detail.conv, app_unread: 0 } }), /重新打开文档|同步为飞书已读/);
});

test("document AI switch and receipts stay on the anchored comment thread", async () => {
  const { docs, detail } = documentFixture();
  const input = detail("doc:ai");
  input.doc.ai = { available: true, enabled: true, trigger: "/ask", threads: {
    second: [{ reply: "r2", state: "sent", text: "示例回执" }, { reply: "r3", state: "working" }],
    first: [{ reply: "r1", state: "failed", reason: "无评论写入权限" }],
  } };
  input.msgs = [{ id: "doc:7", doc_notice: { id: "7", comment_id: "second", kind: "reply" } }];
  input.doc.result.comments = [{ id: "first", title: "第一串", replies: [] }, { id: "second", title: "第二串", replies: [] }];
  const html = docs.render(input);
  assert.match(html, /role="switch" aria-checked="true"/);
  assert.match(html, /conv-ai-lab">AI<\/span>/);
  assert.match(html, /conv-cfg-btn.*aria-expanded="false"/);
  assert.match(html, /第二串.*待处理/s);
  assert.match(html, /AI 已回发.*示例回执.*AI 回评进行中/s);
  assert.doesNotMatch(html, /无评论写入权限/);
});

test("document settings reuse the chat controls and post a document-only patch", async () => {
  const { docs, detail, click, calls } = documentFixture();
  const input = detail("settings");
  input.doc.ai = { available: true, enabled: true, trigger: "/ask", all: true, anyone: true, handler: "agent", worker: "larkx-document" };
  docs.render(input);
  await click(input, "ai-panel");
  const open = docs.render(input);
  assert.match(open, /conv-settings/);
  assert.match(open, /忽略 \/ask 开头（全量触发）/);
  assert.match(open, /谁能唤起.*只有我.*任何人/s);
  assert.match(open, /允许危险操作/);
  assert.match(open, /交给.*Duomu.*专属 agent.*larkx-document/s);
  assert.match(open, /保存文档上下文/);
  await click(input, "ai-toggle", { docSetting: "handler", docValue: "collie" });
  assert.equal(calls.at(-1).action, "ai_settings");
  assert.equal(JSON.stringify(calls.at(-1).settings), '{"handler":"collie"}');
  assert.match(docs.render(input), /由 Duomu 处理并回复原评论串/);
});

test("initial document poll preserves an expanded receipt when another thread changes", async () => {
  const { context, refreshDocAI } = documentFixture();
  context.document.visibilityState = "visible";
  const receipt = { state: "sent", text: "回执" };
  const ai = { available: true, enabled: true, threads: { current: [receipt] } };
  const state = { detail: { doc: { ai } }, thread: "current", threads: new Map() };
  let replacements = 0;
  const status = { set innerHTML(_html) { replacements++; } };
  const card = { isConnected: true, querySelector: (key) => key === "[data-doc-ai-status]" ? status : null };
  await refreshDocAI(async () => ({ ...ai, threads: { ...ai.threads, other: [{ state: "working" }] } }))(card, state);
  assert.equal(replacements, 0);
});

test("document AI mode renders AI footer toggle and forwards ai_footer on preview/reply", async () => {
  const handlers = new Map();
  const requests = [];
  const reviewTitles = [];
  const reviewQuotes = [];
  const dialog = {
    className: "",
    innerHTML: "",
    returnValue: "confirm",
    addEventListener(type, fn) { if (type === "close") this._close = fn; },
    querySelectorAll: () => [],
    remove() {},
    showModal() {
      reviewTitles.push(/<h3>([^<]+)<\/h3>/.exec(this.innerHTML)?.[1] || "");
      reviewQuotes.push(/<blockquote>([^<]*)<\/blockquote>/.exec(this.innerHTML)?.[1] || "");
      this._close?.();
    },
  };
  const window = {
    duomuMarkdown: { esc: (text) => String(text ?? "") },
    duomuIcons: { svg: () => "" },
    duomuInboxEmoji: { button: () => "", text: (t) => String(t ?? "") },
  };
  const document = {
    body: { append() {} },
    createElement: () => ({ ...dialog }),
    querySelector: () => null,
    querySelectorAll: () => [],
    addEventListener: (type, handler) => handlers.set(type, handler),
  };
  loadDocs({ window, document, URL, CSS: { escape: String } });
  const docs = window.duomuInboxDocs;
  const detail = {
    conv: { id: "larkx:doc:ai-footer", name: "文档示例", kind: "doc" },
    doc: {
      no_footer: false,
      result: {
        status: "ok", can_draft: true, can_reply: true,
        comments: [{ id: "thread1", block: "b1", quote: "原文", replies: [] }],
      },
    },
  };
  docs.bind(async (url, options) => {
    if (url === "/api/inbox/draft?id=d1") return { status: "done", draft: "AI 草稿正文" };
    requests.push(options.body);
    if (options.body.action === "draft") return { id: "d1", context: [] };
    if (options.body.action === "prepare_reply") {
      return {
        account: "测试用户", ref: "r1", proof: "p1",
        text: options.body.ai_footer ? `${options.body.text}\n\n🤖 AI 代答` : options.body.text,
      };
    }
    return { reply: { id: "rep1", text: options.body.text } };
  });
  const card = { dataset: { docCard: detail.conv.id } };
  const click = (dataset) => handlers.get("click")({ target: { closest: () => ({ dataset, closest: () => card }) } });
  const toggleFooter = (checked) => handlers.get("change")({
    target: { matches: (s) => s === "[data-doc-draft-footer]", checked, closest: () => card },
  });

  // Direct mode has no footer checkbox.
  assert.doesNotMatch(docs.render(detail), /data-doc-draft-footer/);

  // AI mode renders checked footer toggle before and after generating a draft.
  await click({ docMode: "ai" });
  assert.match(docs.render(detail), /data-doc-draft-footer checked/);
  assert.doesNotMatch(docs.render({ ...detail, doc: { ...detail.doc, no_footer: true } }), /data-doc-draft-footer/);

  await click({ docAction: "generate" });
  await new Promise(setImmediate);
  assert.match(docs.render(detail), /data-doc-draft-footer checked/);

  // Checked -> prepare_reply sends ai_footer: true, confirmation previews footered text, reply sends prepared text.
  await click({ docAction: "review" });
  const prepOn = requests.find((r) => r.action === "prepare_reply");
  const replyOn = requests.find((r) => r.action === "reply");
  assert.equal(prepOn.ai_footer, true);
  assert.equal(reviewTitles[0], "确认附带 AI 尾标回复");
  assert.match(reviewQuotes[0], /🤖 AI 代答/);
  assert.equal(replyOn.text, "AI 草稿正文\n\n🤖 AI 代答");

  // Re-generate, uncheck footer -> prepare_reply omits ai_footer and sends raw text.
  requests.length = 0;
  await click({ docAction: "generate" });
  await new Promise(setImmediate);
  toggleFooter(false);
  assert.match(docs.render(detail), /data-doc-draft-footer(?! checked)/);
  await click({ docAction: "review" });
  const prepOff = requests.find((r) => r.action === "prepare_reply");
  const replyOff = requests.find((r) => r.action === "reply");
  assert.equal(Object.hasOwn(prepOff, "ai_footer"), false);
  assert.equal(reviewTitles[1], "确认以本人身份回复");
  assert.equal(replyOff.text, "AI 草稿正文");
});

test("inbox-docs demo returns footered preview text and validates/saves the same footered reply", () => {
  const demoWindow = {};
  const ctx = vm.createContext({ window: demoWindow, Date, Map, BigInt, structuredClone, Array });
  vm.runInContext(readFileSync(new URL("../demo/inbox-docs-demo.js", import.meta.url), "utf8"), ctx);
  const demo = demoWindow.duomuDemoDocs;
  const id = demo.convs[0].id;
  const comment = "threshold";

  // With ai_footer=true: prepare_reply returns footered text, reply rejects raw text and saves footered text.
  const prepFooter = demo.action({ id, action: "prepare_reply", comment, text: "已补齐自动回滚阈值。", ai_footer: true });
  assert.match(prepFooter.text || "", /^已补齐自动回滚阈值。\n\n🤖 AI 代答/);
  const mismatch = demo.action({ id, action: "reply", comment, text: "已补齐自动回滚阈值。", ref: prepFooter.ref, proof: prepFooter.proof });
  assert.match(mismatch.error || "", /重新确认/);
  const prevAt = demo.detail(id).doc.result.comments[0].replies.at(-1).at;
  const sentFooter = demo.action({ id, action: "reply", comment, text: prepFooter.text, ref: prepFooter.ref, proof: prepFooter.proof });
  assert.equal(sentFooter.reply.text, prepFooter.text);
  assert.ok(sentFooter.reply.at > prevAt, "simulated reply timestamp must sort after seeded demo replies");
  assert.match(demo.detail(id).doc.result.comments[0].replies.at(-1).text, /🤖 AI 代答/);

  // Without ai_footer: prepare_reply returns raw text without footer.
  const prepPlain = demo.action({ id, action: "prepare_reply", comment, text: "纯人工回复。" });
  assert.equal(prepPlain.text, "纯人工回复。");
  const sentPlain = demo.action({ id, action: "reply", comment, text: prepPlain.text, ref: prepPlain.ref, proof: prepPlain.proof });
  assert.equal(sentPlain.reply.text, "纯人工回复。");
});

test("doc draft localizes all four failure codes in zh and en without leaking internal errors", async () => {
  const i18nSource = readFileSync(new URL("../../web/i18n-inbox-ext.js", import.meta.url), "utf8");
  const dict = {};
  vm.runInNewContext(i18nSource, { globalThis: { DuomuI18n: { add(map) { Object.assign(dict, map); } } } });

  const codes = [
    ["not_signed_in", "未登录", /sign(?:ed)? in/i],
    ["rate_limited", "限流", /rate.?limit|quota/i],
    ["timeout", "超时", /timed? ?out/i],
    ["empty_reply", "空", /empty/i],
  ];

  for (const lang of ["zh", "en"]) {
    const handlers = new Map();
    const window = { duomuMarkdown: { esc: (text) => String(text ?? "") }, duomuIcons: { svg: () => "" } };
    const document = { querySelector: () => null, addEventListener: (type, handler) => handlers.set(type, handler) };
    const DuomuI18n = {
      t(key, _vars, fallback) {
        const pair = dict[key];
        if (!pair) return fallback;
        return lang === "en" ? pair[1] : pair[0];
      },
    };
    loadDocs({ window, document, URL, CSS: { escape: String }, DuomuI18n });
    const docs = window.duomuInboxDocs;

    for (const [code, zhPart, enRe] of codes) {
      const detail = {
        conv: { id: `doc:err:${lang}:${code}`, name: "示例文档" },
        doc: { result: { status: "ok", can_draft: true, comments: [{ id: "t1", quote: "原文", replies: [] }] } },
      };
      docs.bind(async (url, options) => {
        if (url.startsWith("/api/inbox/draft")) {
          return { status: "error", error_code: code, error: "raw /etc/secret sk-leak-123" };
        }
        assert.equal(options.body.action, "draft");
        return { id: `d-${code}`, context: [] };
      });
      const click = (dataset) => handlers.get("click")({
        target: { closest: () => ({ dataset, closest: () => ({ dataset: { docCard: detail.conv.id } }) }) },
      });
      docs.render(detail);
      await click({ docMode: "ai" });
      await click({ docAction: "generate" });
      await new Promise(setImmediate);
      const html = docs.render(detail);
      assert.doesNotMatch(html, /\/etc\/secret|sk-leak-123/);
      if (lang === "zh") {
        assert.ok(html.includes(zhPart), `zh ${code}: ${html}`);
      } else {
        assert.match(html, enRe, `en ${code}: ${html}`);
      }
    }
  }
});

test("doc draft dedupes double-click, cancels cleanly, and isolates drafts across comments and documents", async () => {
  const handlers = new Map();
  const window = { duomuMarkdown: { esc: (text) => String(text ?? "") }, duomuIcons: { svg: () => "" } };
  const document = { querySelector: () => null, addEventListener: (type, handler) => handlers.set(type, handler) };
  loadDocs({ window, document, URL, CSS: { escape: String } });
  const docs = window.duomuInboxDocs;

  const docA = {
    conv: { id: "doc:A", name: "文档 A" },
    doc: {
      result: {
        status: "ok", can_draft: true, can_reply: true,
        comments: [
          { id: "c1", quote: "A1", replies: [{ id: "r1", text: "评论 1" }] },
          { id: "c2", quote: "A2", replies: [{ id: "r2", text: "评论 2" }] },
        ],
      },
    },
  };
  const docB = {
    conv: { id: "doc:B", name: "文档 B" },
    doc: {
      result: {
        status: "ok", can_draft: true, can_reply: true,
        comments: [{ id: "c1", quote: "B1", replies: [{ id: "r1", text: "文档 B 评论" }] }],
      },
    },
  };

  let draftCalls = 0;
  const cancels = [];
  let resolvePoll;
  docs.bind(async (url, options) => {
    if (url.startsWith("/api/inbox/draft")) {
      return new Promise((resolve) => { resolvePoll = resolve; });
    }
    if (options.body.action === "draft") {
      draftCalls++;
      return { id: `draft-${draftCalls}`, context: ["引用：A1"] };
    }
    if (options.body.action === "cancel_draft") {
      cancels.push(options.body.ref);
      return {};
    }
    return {};
  });
  const click = (detail, dataset) => handlers.get("click")({
    target: { closest: () => ({ dataset, closest: () => ({ dataset: { docCard: detail.conv.id } }) }) },
  });

  docs.render(docA);
  await click(docA, { docMode: "ai" });
  // Rapid double-click must only start one draft.
  await Promise.all([click(docA, { docAction: "generate" }), click(docA, { docAction: "generate" })]);
  await new Promise(setImmediate);
  assert.equal(draftCalls, 1);

  // Switch to another comment in docA and to docB: old draft must not bleed across.
  await click(docA, { docThread: "c2" });
  await click(docA, { docMode: "ai" });
  assert.doesNotMatch(docs.render(docA), /正在起草|A1 草稿/);
  docs.render(docB);
  await click(docB, { docMode: "ai" });
  assert.doesNotMatch(docs.render(docB), /正在起草|A1 草稿/);

  // Switch back to docA c1 and cancel while poll is in flight; late done response must be ignored.
  await click(docA, { docThread: "c1" });
  await click(docA, { docMode: "ai" });
  await click(docA, { docAction: "discard" });
  assert.deepEqual(cancels, ["draft-1"]);
  resolvePoll({ status: "done", draft: "迟到的旧草稿" });
  await new Promise(setImmediate);
  assert.doesNotMatch(docs.render(docA), /迟到的旧草稿/);
});

test("doc draft cancel then immediate retry sends distinct attempt refs and survives delayed old cancel", async () => {
  const handlers = new Map();
  const window = { duomuMarkdown: { esc: (text) => String(text ?? "") }, duomuIcons: { svg: () => "" } };
  const document = { querySelector: () => null, addEventListener: (type, handler) => handlers.set(type, handler) };
  loadDocs({ window, document, URL, CSS: { escape: String } });
  const docs = window.duomuInboxDocs;

  const detail = {
    conv: { id: "doc:retry-race", name: "重试竞态文档" },
    doc: {
      result: {
        status: "ok", can_draft: true, can_reply: true,
        comments: [{ id: "c1", quote: "原文", replies: [{ id: "r1", text: "评论" }] }],
      },
    },
  };

  // Simulate server that dedupes by (comment, text, ref) and honors delayed cancel_draft.
  const serverDrafts = new Map();
  const byKey = new Map();
  let seq = 0;
  let releaseCancel;
  const draftRequests = [];
  const cancelRequests = [];
  docs.bind(async (url, options) => {
    if (url.startsWith("/api/inbox/draft?id=")) {
      const id = decodeURIComponent(url.split("id=")[1]);
      const entry = serverDrafts.get(id);
      if (entry.canceled) return { status: "error", error_code: "canceled", error: "已取消起草" };
      if (entry.ready) return { status: "done", draft: entry.text };
      return { status: "pending" };
    }
    if (options.body.action === "draft") {
      draftRequests.push(options.body);
      const key = `${options.body.comment}|${options.body.text || ""}|${options.body.ref || ""}`;
      if (byKey.has(key) && !byKey.get(key).canceled) {
        return { id: byKey.get(key).id, context: ["引用：原文"] };
      }
      const id = `d-${++seq}`;
      const entry = { id, ref: options.body.ref || "", canceled: false, ready: false, text: `草稿 #${seq}` };
      serverDrafts.set(id, entry);
      byKey.set(key, entry);
      return { id, context: ["引用：原文"] };
    }
    if (options.body.action === "cancel_draft") {
      cancelRequests.push(options.body.ref);
      // Delay cancel arrival until after retry has started.
      await new Promise((resolve) => { releaseCancel = resolve; });
      const entry = serverDrafts.get(options.body.ref) || [...serverDrafts.values()].find((e) => e.ref === options.body.ref);
      if (entry) entry.canceled = true;
      return {};
    }
    return {};
  });

  const click = (dataset) => handlers.get("click")({
    target: { closest: () => ({ dataset, closest: () => ({ dataset: { docCard: detail.conv.id } }) }) },
  });

  docs.render(detail);
  await click({ docMode: "ai" });
  // Start attempt 1.
  await click({ docAction: "generate" });
  await new Promise(setImmediate);

  // Click cancel (cancel_draft is delayed in flight), then immediately click retry!
  const discardPromise = click({ docAction: "discard" });
  await click({ docAction: "generate" });
  await new Promise(setImmediate);

  // Each generate attempt must carry its own distinct ref.
  assert.equal(draftRequests.length, 2);
  assert.ok(draftRequests[0].ref, "attempt 1 must send a ref");
  assert.ok(draftRequests[1].ref, "attempt 2 must send a ref");
  assert.notEqual(draftRequests[0].ref, draftRequests[1].ref, "retry must use a distinct ref");

  // Now the delayed cancel for attempt 1 arrives on the server.
  releaseCancel();
  await discardPromise;
  assert.deepEqual(cancelRequests, ["d-1"]);

  // Attempt 2 completes cleanly and is NOT canceled by attempt 1's cancel.
  assert.equal(serverDrafts.get("d-1").canceled, true);
  assert.equal(serverDrafts.get("d-2").canceled, false);
  serverDrafts.get("d-2").ready = true;
  // Wait for poll timer (or trigger completion).
  await new Promise((resolve) => setTimeout(resolve, 1100));
  const html = docs.render(detail);
  assert.match(html, /草稿 #2/);
  assert.doesNotMatch(html, /已取消/);
});

test("doc draft delayed first response after cancel+retry never cancels retry, and renders ext_upgrade_required & busy copy", async () => {
  const i18nSource = readFileSync(new URL("../../web/i18n-inbox-ext.js", import.meta.url), "utf8");
  const dict = {};
  vm.runInNewContext(i18nSource, { globalThis: { DuomuI18n: { add(map) { Object.assign(dict, map); } } } });
  assert.equal(dict["doc.draftErrBusy"][0], "调度模型正忙，请稍后重试");
  assert.match(dict["doc.draftErrBusy"][1], /dispatch model is busy/i);

  const handlers = new Map();
  const window = { duomuMarkdown: { esc: (text) => String(text ?? "") }, duomuIcons: { svg: () => "" } };
  const document = { querySelector: () => null, addEventListener: (type, handler) => handlers.set(type, handler) };
  loadDocs({ window, document, URL, CSS: { escape: String } });
  const docs = window.duomuInboxDocs;

  // Old extension without lark_doc capability shows upgrade message instead of generic unavailable.
  const oldExtHtml = docs.render({
    conv: { id: "doc:old-ext", name: "旧扩展文档" },
    doc: { result: { status: "ext_upgrade_required", comments: [] } },
  });
  assert.match(oldExtHtml, /飞书扩展版本过旧/);
  assert.doesNotMatch(oldExtHtml, /暂时无法读取完整评论/);

  // Delayed first draft response race: start #1 (pending POST draft), cancel, immediately start #2 (#2 resolves first),
  // then #1's delayed POST draft resolves and triggers cancel_draft for #1 only.
  const detail = {
    conv: { id: "doc:delayed-first", name: "延迟首请求竞态" },
    doc: { result: { status: "ok", can_draft: true, can_reply: true, comments: [{ id: "c1", quote: "原文", replies: [] }] } },
  };
  let resolveFirstDraft;
  const cancels = [];
  let draftNum = 0;
  docs.bind(async (url, options) => {
    if (url.startsWith("/api/inbox/draft?id=")) {
      const id = decodeURIComponent(url.split("id=")[1]);
      return { status: "done", draft: `结果 ${id}` };
    }
    if (options.body.action === "draft") {
      draftNum++;
      if (draftNum === 1) {
        return new Promise((resolve) => { resolveFirstDraft = () => resolve({ id: "d-first", context: [] }); });
      }
      return { id: "d-second", context: [] };
    }
    if (options.body.action === "cancel_draft") {
      cancels.push(options.body.ref);
      return {};
    }
    return {};
  });
  const click = (dataset) => handlers.get("click")({
    target: { closest: () => ({ dataset, closest: () => ({ dataset: { docCard: detail.conv.id } }) }) },
  });

  docs.render(detail);
  await click({ docMode: "ai" });
  await click({ docAction: "generate" }); // #1 in flight (no draft.id yet)
  await click({ docAction: "discard" });  // cancel #1 by clientRef
  await click({ docAction: "generate" }); // #2 resolves immediately to d-second
  await new Promise(setImmediate);
  resolveFirstDraft();                    // #1 delayed response returns d-first
  await new Promise(setImmediate);

  assert.ok(cancels.includes("d-first"), `expected d-first cancel, got ${JSON.stringify(cancels)}`);
  assert.ok(!cancels.includes("d-second"), `must never cancel d-second, got ${JSON.stringify(cancels)}`);
  assert.match(docs.render(detail), /结果 d-second/);
});

test("doc draft retry after failure clears stale draft.id so early cancel uses new clientRef", async () => {
  const handlers = new Map();
  const window = { duomuMarkdown: { esc: (text) => String(text ?? "") }, duomuIcons: { svg: () => "" } };
  const document = { querySelector: () => null, addEventListener: (type, handler) => handlers.set(type, handler) };
  loadDocs({ window, document, URL, CSS: { escape: String } });
  const docs = window.duomuInboxDocs;

  const detail = {
    conv: { id: "doc:retry-after-err", name: "失败后重试取消" },
    doc: { result: { status: "ok", can_draft: true, can_reply: true, comments: [{ id: "c1", quote: "原文", replies: [] }] } },
  };
  const draftRefs = [];
  const cancels = [];
  let resolveSecond;
  let draftCalls = 0;
  docs.bind(async (url, options) => {
    if (url === "/api/inbox/draft?id=first-error-id") {
      return { status: "error", error_code: "busy", error: "调度模型正忙，请稍后重试" };
    }
    if (options.body.action === "draft") {
      draftCalls++;
      draftRefs.push(options.body.ref);
      if (draftCalls === 1) return { id: "first-error-id", context: [] };
      return new Promise((resolve) => { resolveSecond = () => resolve({ id: "second-id", context: [] }); });
    }
    if (options.body.action === "cancel_draft") {
      cancels.push(options.body.ref);
      return {};
    }
    return {};
  });
  const click = (dataset) => handlers.get("click")({
    target: { closest: () => ({ dataset, closest: () => ({ dataset: { docCard: detail.conv.id } }) }) },
  });

  docs.render(detail);
  await click({ docMode: "ai" });
  // Attempt 1 fails with busy, leaving draft.id = "first-error-id".
  await click({ docAction: "generate" });
  await new Promise(setImmediate);
  assert.match(docs.render(detail), /调度模型正忙/);

  // Attempt 2 starts (POST draft is still in flight); click cancel immediately.
  await click({ docAction: "generate" });
  await click({ docAction: "discard" });
  await new Promise(setImmediate);

  assert.equal(draftRefs.length, 2);
  assert.deepEqual(cancels, [draftRefs[1]]);
  assert.ok(!cancels.includes("first-error-id"), `cancel sent stale first-error-id: ${JSON.stringify(cancels)}`);

  resolveSecond();
  await new Promise(setImmediate);
});
