import { readAppSource } from "./app-source.cjs";
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const source = (name) => readFileSync(new URL("../../web/" + name, import.meta.url), "utf8");
const topic = { id: "root", thread_id: "thread", text: "发布说明", reactions: [{ key: "THUMBSUP", count: 2 }, { key: "HEART", count: 1 }] };
const nextTick = () => new Promise((resolve) => setImmediate(resolve));

function eventTarget(props = {}) {
  const handlers = new Map();
  return {
    ...props,
    addEventListener: (name, listener) => handlers.set(name, listener),
    dispatch(name, data = {}) {
      const event = { target: this, preventDefault() { this.defaultPrevented = true; }, ...data };
      handlers.get(name)?.(event);
      return event;
    },
  };
}

function fixture({ topicMode = false, menuHistory = false, forwardError, recallError, message = topic, topicRows = [topic], readTopic } = {}) {
  let now = 1000, timer, focusCount = 0, step = 0, lang = "zh";
  const calls = [], toasts = [], copies = [];
  const entries = [null], draws = [];
  const select = { value: "larkx:destination" };
  const dialog = eventTarget({
    open: false,
    style: { setProperty() {} },
    classList: { toggle() {} },
    setAttribute() {},
    showModal() { this.open = true; },
    close() { this.open = false; },
    querySelector(sel) { return sel === "[data-lark-forward-target]" ? select : null; },
    contains: () => true,
  });
  const document = eventTarget({ body: { append() {} }, createElement: () => dialog });
  const root = eventTarget({
    querySelector(sel) {
      if (sel === `[data-msg-id="${message.id}"]`) return { querySelector: () => msg };
      if (sel.includes("[data-conv-input]")) return { focus: () => focusCount++ };
      return null;
    },
  });
  const window = { duomuIcons: { svg: () => "" }, innerWidth: 400, innerHeight: 800, getSelection: () => null, addEventListener() {} };
  const ctx = {
    window, document, TypeError, DuomuI18n: { getLang: () => lang, t: (_key, _vars, fallback) => fallback }, crypto: globalThis.crypto, CSS: { escape: (value) => value }, performance: { now: () => now },
    setTimeout: (fn) => { timer = fn; return 1; },
    clearTimeout: () => { timer = null; },
    duomuInboxMessage: {
      legacyPreview: (s) => String(s || ""),
      plainText: (s) => String(s || ""),
      forwardView: (view, detail) => detail ? view.title : "",
    },
  };
  for (const file of ["markdown.js", "inbox-emoji.js", "inbox-lark-render.js", "inbox-lark.js"]) vm.runInNewContext(source(file), ctx);
  const lark = window.duomuInboxLark;
  lark.init((s) => String(s ?? ""));
  const conv = { id: "larkx:g", ext: "larkx", kind: "group" };
  const detail = { conv, msgs: [message], lark: { topic_mode: topicMode, emoji: [{ key: "HEART", label: "爱心" }] } };
  const binding = lark.bind(root, {
    detail: () => detail,
    convs: () => [{ id: select.value, ext: "larkx" }],
    action: async (body) => {
      calls.push(body);
      if (body.action === "forward" && forwardError) throw forwardError;
      if (body.action === "recall" && recallError) throw recallError;
      return body.action === "topic" && readTopic ? readTopic(body) : { msgs: topicRows };
    },
    menuSnapshot: () => entries[step],
    menuStep(snapshot, replace) {
      if (!menuHistory) return;
      if (replace) entries[step] = snapshot;
      else entries.splice(++step, entries.length, snapshot);
    },
    menuBack: () => menuHistory && step ? Promise.resolve().then(() => binding.syncMenu(entries[--step])) : undefined,
    draw() { draws.push({ menu: dialog.open, topic: binding.opts().topicRoot?.id }); },
    busy() {}, replyMode() {}, topicChanged() {},
    copy(text) { copies.push({ text, open: dialog.open, step }); return true; },
    topicBack: () => false,
    reload: async () => {},
    toast: (...args) => toasts.push(args),
  });
  binding.reset(conv.id);
  const msg = {
    isConnected: true,
    getBoundingClientRect: () => ({ left: 0, top: 700, bottom: 760 }),
    closest(sel) {
      if (sel === "[data-lark-message]") return this;
      if (sel === "[data-msg-id]") return { dataset: { msgId: message.id } };
      return null;
    },
  };
  const button = (dataset = {}, attrs = []) => ({
    dataset,
    closest: (sel) => sel === "[data-msg-id]" ? msg.closest(sel) : null,
    hasAttribute: (attr) => attrs.includes(attr),
    getBoundingClientRect: msg.getBoundingClientRect,
  });
  const click = (b) => dialog.dispatch("click", { target: { closest: () => b } });
  return {
    root, document, dialog, msg, button, click, binding, calls, toasts, copies, lark, detail, draws,
    setLanguage(next) { lang = next; },
    navigate(stepDelta) {
      step += stepDelta;
      while (binding.consumedForward(entries[step])) {
        step += stepDelta > 0 && step + 1 < entries.length ? 1 : -1;
      }
      binding.syncMenu(entries[step]);
    },
    pushPage() { entries.splice(++step, entries.length, null); binding.syncMenu(null); },
    menuStep: () => step,
    focusCount: () => focusCount,
    fireTimer: () => { timer?.(); timer = null; },
    advance: (ms) => { now += ms; },
  };
}

test("releasing a long touch on a menu button is swallowed even after the initial guard window", async () => {
  const f = fixture();
  const reaction = f.button({ larkEmoji: "HEART" });
  f.root.dispatch("pointerdown", { target: f.msg, pointerType: "touch", isPrimary: true });
  f.fireTimer();
  assert.equal(f.dialog.open, true);
  f.advance(1500);
  assert.equal(f.click(reaction).defaultPrevented, true, "menu is guarded while the finger is still down");
  f.document.dispatch("pointerup");
  assert.equal(f.document.dispatch("touchend").defaultPrevented, true);
  assert.equal(f.click(reaction).defaultPrevented, true, "the release's click is also guarded");
  assert.equal(f.calls.length, 0);
  f.dialog.dispatch("pointerdown");
  f.click(reaction);
  await nextTick();
  assert.equal(f.calls[0].action, "reaction");
});

test("forward cards open locally and long-touch still opens the message menu", () => {
  const f = fixture({ message: { id: "merged", view: { kind: "forward", title: "拼车话题", forward: { type: "topic" } } } });
  const card = f.button({ larkForwardView: "" });
  const closest = card.closest;
  card.closest = (sel) => sel === "[data-lark-message]" ? f.msg : closest(sel);
  f.root.dispatch("pointerdown", { target: card, pointerType: "touch", isPrimary: true });
  f.fireTimer();
  assert.match(f.dialog.innerHTML, /data-lark-menu-action="forward"/);
  assert.equal(f.binding.click(card), true);
  assert.match(f.dialog.innerHTML, /data-lark-menu-action="forward"/);
  f.document.dispatch("touchend");
  f.advance(500);
  f.binding.close();
  assert.equal(f.binding.click(card), true);
  assert.equal(f.dialog.open, true);
  assert.equal(f.dialog.innerHTML, "拼车话题");
  f.click(f.button({}, ["data-lark-forward-close"]));
  assert.equal(f.dialog.open, false);
  assert.deepEqual(f.calls, []);
});

test("following and undoing a reaction preserves the message action payload", async () => {
  for (const mine of [false, true]) {
    const f = fixture({ message: { id: "bubble", reactions: [{ key: "HEART", count: 1, mine }] } });
    assert.equal(f.binding.click(f.button({ larkReaction: "HEART" })), true);
    await nextTick();
    assert.equal(f.calls[0].message_id, "bubble");
    assert.equal(f.calls[0].action, "reaction");
    assert.equal(f.calls[0].active, !mine);
  }
});

test("scrolling the conversation cancels a pending long touch", () => {
  const f = fixture();
  f.root.dispatch("pointerdown", { target: f.msg, pointerType: "touch", isPrimary: true });
  f.root.dispatch("scroll");
  f.fireTimer();
  assert.equal(f.dialog.open, false);
  assert.equal(f.document.dispatch("touchend").defaultPrevented, undefined);
});

test("forward closes the dialog on a structured uncertain result regardless of wording", async () => {
  for (const status of ["uncertain", "rejected"]) {
    const err = Object.assign(new Error("请先到目标会话查看"), { code: status });
    const f = fixture({ forwardError: err });
    f.root.dispatch("contextmenu", { target: f.msg });
    f.click(f.button({ larkMenuAction: "forward" }));
    f.click(f.button({}, ["data-lark-forward-confirm"]));
    await nextTick();
    assert.equal(f.calls.length, 1);
    assert.equal(f.calls[0].action, "forward");
    assert.equal(f.dialog.open, status !== "uncertain");
    assert.equal(f.toasts[0][0], err.message);
  }
});

test("forward history only restores forms without a successful or uncertain receipt", async () => {
  for (const forwardError of [undefined, Object.assign(new Error("请核对"), { code: "uncertain" }), new Error("发送失败")]) {
    const f = fixture({ menuHistory: true, forwardError });
    f.root.dispatch("contextmenu", { target: f.msg });
    f.click(f.button({ larkMenuAction: "forward" }));
    const confirm = f.button({}, ["data-lark-forward-confirm"]);
    f.click(confirm);
    f.navigate(-1); // The reply can arrive after the user has gone back.
    await nextTick();
    f.navigate(1);
    const retryable = !!forwardError && forwardError.code !== "uncertain";
    assert.equal(f.dialog.open, retryable);
    assert.equal(f.menuStep(), retryable ? 1 : 0);
    if (retryable) assert.match(f.dialog.innerHTML, /确认转发/);
    assert.equal(f.calls.length, 1);
  }
});

test("Back and Forward skip a consumed forward form between pages", async () => {
  const f = fixture({ menuHistory: true });
  f.root.dispatch("contextmenu", { target: f.msg });
  f.click(f.button({ larkMenuAction: "forward" }));
  f.click(f.button({}, ["data-lark-forward-confirm"]));
  f.pushPage();
  await nextTick();
  f.navigate(-1);
  assert.equal(f.menuStep(), 0);
  f.navigate(1);
  assert.equal(f.menuStep(), 2);
  assert.equal(f.dialog.open, false);
  assert.equal(f.calls.length, 1);
});

test("recall is hidden for other senders, sends awaiting readback, recalled rows and group announcements", () => {
  const cases = [
    { id: "123", mine: false, can_recall: true },
    { id: "out:pending", mine: true, can_recall: true },
    { id: "123", mine: true, can_recall: true, view: { kind: "recalled" } },
    { id: "123", mine: true, text: "测试公告", view: { kind: "post", title: "测试公告" } },
  ];
  for (const message of cases) {
    const f = fixture({ message });
    f.root.dispatch("contextmenu", { target: f.msg });
    assert.doesNotMatch(f.dialog.innerHTML || "", /data-lark-menu-action="recall"/, message.text || message.id);
  }
});

test("recall confirms the native ID once and closes with a toast for uncertain results", async () => {
  const uncertain = Object.assign(new Error("飞书未确认撤回"), { code: "uncertain" });
  const message = { id: "out:sent", source_id: "123", text: "测试消息", mine: true, can_recall: true };
  for (const [recallError, toast] of [
    [undefined, null],
    [uncertain, uncertain.message],
    [new TypeError("Failed to fetch"), "撤回结果不确定，请到飞书确认"],
  ]) {
    const f = fixture({ message, recallError });
    f.root.dispatch("contextmenu", { target: f.msg });
    assert.match(f.dialog.innerHTML, /data-lark-menu-action="recall"/);
    f.click(f.button({ larkMenuAction: "recall" }));
    assert.match(f.dialog.innerHTML, /测试消息/);
    assert.equal(f.calls.length, 0, "opening the confirmation must not write");
    const confirm = f.button({}, ["data-lark-recall-confirm"]);
    f.click(confirm);
    f.click(confirm);
    await nextTick();
    assert.deepEqual(f.calls.map((body) => ({ ...body })), [{ id: "larkx:g", action: "recall", message_id: "123" }]);
    assert.equal(f.dialog.open, false);
    assert.deepEqual(f.toasts, toast ? [[toast, "attn"]] : []);
  }
});

test("topic-card reply opens and focuses comments without leaving a quote on the feed", async () => {
  const f = fixture({ topicMode: true });
  f.root.dispatch("contextmenu", { target: f.msg });
  f.click(f.button({ larkMenuAction: "quote" }));
  await nextTick();
  assert.equal(f.focusCount() > 0, true);
  assert.equal(f.binding.opts().topicRoot.id, topic.id);
  assert.equal(f.binding.opts().larkReply, null);
  assert.deepEqual({ ...f.binding.sendOpts() }, { reply_to: topic.id, reply_mode: "comment" });
  f.binding.click(f.button({ larkBack: "" }));
  assert.deepEqual({ ...f.binding.sendOpts() }, { reply_mode: "publish" });
});

test("the message menu occupies one step and forward restores its current mode", async () => {
  const f = fixture({ topicMode: true, menuHistory: true });
  f.binding.syncTopic(topic.thread_id);
  await nextTick();
  f.root.dispatch("contextmenu", { target: f.msg });
  assert.equal(f.menuStep(), 1);
  f.click(f.button({}, ["data-lark-more"]));
  assert.equal(f.menuStep(), 1);
  f.navigate(-1);
  assert.equal(f.dialog.open, false);
  assert.equal(f.binding.opts().topicRoot.id, topic.id);
  f.navigate(1);
  assert.equal(f.dialog.open, true);
  assert.match(f.dialog.innerHTML, /全部表情/);
  f.click(f.button({}, ["data-lark-menu-close"]));
  await nextTick();
  assert.equal(f.menuStep(), 0);
  assert.equal(f.dialog.open, false);
  assert.equal(f.binding.opts().topicRoot.id, topic.id);
});

test("leaving a topic closes its message menu before redrawing the inbox", async () => {
  const f = fixture({ topicMode: true });
  f.binding.syncTopic(topic.thread_id);
  await nextTick();
  f.root.dispatch("contextmenu", { target: f.msg });
  assert.equal(f.binding.interacting(), true);
  f.binding.syncTopic("");
  assert.ok(!f.binding.interacting());
  assert.deepEqual(f.draws.at(-1), { menu: false, topic: undefined });
});

test("copy still runs in the click after closing the modal and before browser back", async () => {
  const f = fixture({ menuHistory: true });
  f.root.dispatch("contextmenu", { target: f.msg });
  f.click(f.button({ larkMenuAction: "copy" }));
  assert.deepEqual(f.copies, [{ text: topic.text, open: false, step: 1 }]);
  await nextTick();
  assert.equal(f.menuStep(), 0);
});

test("the topic feed orders roots chronologically and marks the unread card", () => {
  const f = fixture({ topicMode: true });
  const older = { id: "old-root", thread_id: "old-thread", text: "早期话题" };
  const unreadComment = { id: "comment", thread_id: topic.thread_id, root_id: topic.id };
  const html = f.lark.topicFeed([older, topic, unreadComment], f.detail.conv, f.detail.lark, f.lark.reactionRenderer(f.detail.lark),
    () => "", () => "", "all", unreadComment.id, 1, '<li class="conv-history"></li>');
  assert.match(html, /data-msg-id="root" data-unread-anchor/);
  assert.match(html, /class="lark-topic-content">发布说明<\/div>/);
  assert.doesNotMatch(html, /<h3>/);
  assert.ok(html.indexOf('class="conv-history"') < html.indexOf('data-msg-id="old-root"'));
  assert.ok(html.indexOf('data-msg-id="old-root"') < html.indexOf('data-msg-id="root"'));
  assert.doesNotMatch(html, /conv-unread-line|以下是|data-lark-reaction="THUMBSUP"/);
  assert.match(html, /data-lark-reaction="HEART"/);
  assert.match(html, /data-lark-like[^>]*><span>点赞 2/);
});

test("the topic feed truncates card text and renders only explicit post titles", () => {
  const f = fixture({ topicMode: true });
  const excerpt = "正文".repeat(120);
  const card = { id: "card", thread_id: "card", text: excerpt + "更多",
    view: { kind: "card", title: "卡片标题", nodes: [{ kind: "button", text: "处理" }] } };
  const post = { id: "post", thread_id: "post", text: "真实标题 这段是正文",
    view: { kind: "post", title: "真实标题" } };
  const html = f.lark.topicFeed([card, post], f.detail.conv, f.detail.lark, () => "", () => "", () => "", "all");
  assert.ok(html.includes(`class="lark-topic-content">${excerpt}…</div>`));
  assert.doesNotMatch(html, /更多|卡片标题|处理/);
  assert.equal(html.match(/<h3>/g)?.length, 1);
  assert.match(html, /data-lark-open-topic>真实标题<\/button>/);
  assert.match(html, /class="lark-topic-content">这段是正文<\/div>/);
});

test("confirming an AI draft retains the selected topic reply or publish payload", async () => {
  const app = readAppSource();
  const start = app.indexOf("  const inboxReplies = new Set();");
  const end = app.indexOf("  const inboxCardActions = new Set();", start);
  assert.ok(start >= 0 && end > start);
  for (const sendOpts of [{ reply_to: topic.id, reply_mode: "comment" }, { reply_mode: "publish" }]) {
    const calls = [];
    const ctx = {
      inboxCur: "larkx:g", inboxDetail: { conv: { label: "飞书" } }, inboxDraft: { text: "AI 草稿" },
      inboxInput: "", inboxDraftSeq: 0, inboxTopicContext: "", inboxMode: "ai", activeInboxLink: null,
      inboxEditorRevisions: { reply: 0, aiDraft: 0 },
      inboxLark: { sendOpts: () => sendOpts, sent() {} },
      $: (sel) => sel.includes("draft-text") ? { value: "AI 草稿" } : { checked: true },
      selectInboxFiles: () => ({ files: [] }), inboxFileBox: null,
      inboxReferenceOnly: () => true, busy() {}, toast() {},
      api: async (path, opts) => { calls.push({ path, body: { ...opts.body, files: [...opts.body.files] } }); return { state: "sent" }; },
      inboxUnread: null, inboxNeedBottom: false, inboxNeedTop: false, inboxLoading: null,
      loadConv() {}, fetchAuto() {}, view: "auto", autoTab: "inbox", autoData: {}, drawAuto() {},
      inboxOpen: () => ctx.view === "auto" && ctx.autoTab === "inbox",
    };
    await vm.runInNewContext(app.slice(start, end) + "\nsendInboxReply({}, true)", ctx);
    assert.deepEqual(calls, [{
      path: "/api/inbox/reply",
      body: { id: "larkx:g", text: "AI 草稿", ai_footer: true, files: [], seen: true, ...sendOpts },
    }]);
  }
});


test("a linked Feishu root outside recent history opens the native topic and sends to its root", async () => {
  const native = { ...topic, id: "out:1", source_id: "root", root_id: "root", thread_id: "native-thread" };
  for (const topicMode of [false, true]) {
    const f = fixture({ topicMode, message: { id: "recent" }, topicRows: [native] });
    assert.equal(await f.binding.openLinkedTopic("root", () => true), true);
    assert.deepEqual({ ...f.calls[0] }, { id: "larkx:g", action: "topic", lang: "zh", message_id: "root" });
    assert.equal(f.binding.opts().topicRoot.thread_id, "native-thread");
    assert.deepEqual({ ...f.binding.sendOpts() }, { reply_to: "out:1", reply_mode: "comment" });
  }
});

test("a missing or superseded linked root leaves the topic composer closed", async () => {
  const f = fixture({ topicRows: [{ ...topic, id: "other-root" }] });
  assert.equal(await f.binding.openLinkedTopic("root", () => true), false);
  assert.equal(f.binding.opts().topicRoot, null);
  const g = fixture();
  let active = true;
  const opening = g.binding.openLinkedTopic("root", () => active);
  active = false;
  assert.equal(await opening, false);
  assert.equal(g.binding.opts().topicRoot, null);
});


test("conversation quotes read source IDs once and retain the first match", () => {
  const window = { duomuIcons: { svg: () => "" }, addEventListener() {} };
  const ctx = { window, document: { addEventListener() {} }, duomuInboxMessage: { legacyPreview: String, plainText: String } };
  for (const file of ["markdown.js", "inbox-emoji.js", "inbox-lark-render.js", "inbox-lark.js", "ext-conv.js", "ext-inbox.js", "ext.js"]) vm.runInNewContext(source(file), ctx);
  ctx.duomuInboxLark = window.duomuInboxLark;
  ctx.duomuInboxLark.init(String);
  const ext = window.duomuExt;
  ext.init({ esc: String, hhmm: String, fullTime: String, calendarDate: String });
  let reads = 0;
  const msgs = Array.from({ length: 320 }, (_, i) => ({
    id: "row-" + i, get source_id() { reads++; return i < 2 ? "duplicate" : "source-" + i; },
    at: "2026-12-02T03:00:00Z", text: "正文",
    ...(i < 160 ? {} : { reply_quote: { message_id: i === 160 ? "duplicate" : "missing", sender_name: "甲", summary: "原文" } }),
  }));
  const html = ext.convHTML({ conv: { id: "example", ext: "larkx", kind: "group" }, msgs });
  assert.equal(reads, 320);
  assert.deepEqual([...html.matchAll(/data-conv-jump-quote="([^"]+)"/g)].map((m) => m[1]), ["row-0"]);
  assert.equal(html.match(/<div class="lark-message-quote"/g).length, 159);
  const topicRoot = { id: "root", source_id: "duplicate", thread_id: "topic", text: "原文" };
  const topicHTML = ext.convHTML({ conv: { id: "example", ext: "larkx", kind: "group" }, lark: { topic_mode: true } }, "", {
    topicRoot, topicMsgs: [topicRoot, { ...msgs[160], thread_id: "topic" }],
  });
  assert.match(topicHTML, /data-conv-jump-quote="root"/);
});

test("topic previews and quoted messages render catalog labels without turning code into emoji", () => {
  const f = fixture({ topicMode: true });
  const emoji = { key: "HEART", label: "爱心", url: "/api/inbox/avatar?id=heart" };
  const lark = { topic_mode: true, emoji: [emoji] };
  const msg = { ...topic, text: "[爱心] `[爱心]`" };
  const html = f.lark.topicFeed([msg], f.detail.conv, lark, () => "", () => "", () => "", "", "", 0);
  assert.equal((html.match(/class="im-emoji"/g) || []).length, 1);
  assert.match(html, /`\[爱心\]`/);
  const quote = f.lark.messageQuote({ sender_name: "同事", message_id: "m", summary: msg.text }, new Map(), null, lark);
  assert.match(quote, /alt="\[爱心\]"/);
});

test("Feishu image-only conversations use the same attachment rules for direct replies and AI drafts", async () => {
  const app = readAppSource();
  const composer = app.slice(app.indexOf("  function inboxImageError("), app.indexOf("  function bindInboxComposer("));
  const send = app.slice(app.indexOf("  const inboxReplies = new Set();"), app.indexOf("  const inboxCardActions = new Set();"));
  const format = "飞书仅支持 PNG、JPEG、GIF 和 WebP 图片";
  const other = "飞书扩展目前支持文字和图片，暂不支持发送其他文件";
  const cases = [
    ["screen.png", "image/png"], ["photo.jpg", "image/jpeg"],
    ["clip.gif", "image/gif"], ["screen.webp", "image/webp"],
    ["screen.PNG", ""], ["photo.jpg", "application/octet-stream"],
    ["vector.svg", "image/svg+xml", format], ["old.bmp", "image/bmp", format],
    ["report.pdf", "application/pdf", other], ["note.txt", "text/plain", other],
    ["pretend.png", "application/pdf", other],
  ];
  for (const confirm of [false, true]) {
    for (const [name, type, error] of cases) {
      const path = "/uploads/" + name;
      const fileDraft = { files: [{ file: { type }, name, path, thumb: "blob:" + name }] };
      const warn = {};
      const box = { dataset: { sendMedia: "images" }, querySelector: () => warn };
      const conv = { label: "飞书", send_media: "images" };
      const caption = confirm ? "草稿" : "";
      const calls = [], toasts = [];
      const ctx = {
        inboxCur: "larkx:g", inboxDetail: { conv }, inboxDraft: { text: caption },
        inboxInput: caption, inboxDraftSeq: 0, inboxTopicContext: "", inboxMode: confirm ? "ai" : "reply",
        inboxEditorRevisions: { reply: 0, aiDraft: 0 },
        inboxLark: { sendOpts: () => ({}), sent() {} }, inboxDetails: new Map(), activeInboxLink: null,
        $: (sel) => sel.endsWith(".conv-cbox") ? box : { value: caption, checked: true },
        selectInboxFiles: () => fileDraft, inboxFileBox: { ready: async () => {}, release() {} },
        inboxReferenceOnly: () => false, busy() {}, toast: (...args) => toasts.push(args),
        api: async (_, { body }) => {
          calls.push({ ...body, files: Array.from(body.files, (item) => ({ ...item })) });
          return { state: "pending" };
        },
        loadConv() {}, fetchAuto() {}, inboxOpen: () => false,
      };
      await vm.runInNewContext(composer + send + `\nsyncInboxMediaWarn(); sendInboxReply({ hasAttribute: () => false }, ${confirm});`, ctx);
      assert.equal(warn.hidden, !error, name);
      assert.equal(warn.textContent, error || "", name);
      if (error) {
        assert.deepEqual(calls, []);
        assert.deepEqual(toasts, [[error, "attn"]]);
      } else {
        assert.deepEqual(calls, [{ id: "larkx:g", text: caption, ai_footer: confirm, files: [{ path, name, mime: type }], seen: true }]);
        assert.deepEqual(toasts, [["已提交，稍后送达", "attn"]]);
      }
    }
  }
});

test("a comment with no root in the current window stays out of the topic feed", () => {
  const f = fixture({ topicMode: true });
  const orphan = { id: "orphan", root_id: "older-root", thread_id: "older-thread", text: "orphan comment" };
  const plain = { id: "plain", text: "ordinary message" };
  const comment = { id: "comment", root_id: topic.id, thread_id: topic.thread_id, text: "new comment" };
  const html = f.lark.topicFeed([topic, orphan, plain, comment], f.detail.conv, f.detail.lark, () => "", () => "",
    (m) => `<li data-msg-id="${m.id}">${m.text}</li>`, "all");
  assert.match(html, /data-msg-id="plain"/);
  assert.doesNotMatch(html, /data-msg-id="orphan"|data-msg-id="comment"/);
  assert.match(html, /title="new comment"[^>]*><span>评论 1/);
});

test("the latest comment target opens a topic outside the window", async () => {
  const target = { root_id: "root", thread_id: "thread", message_id: "latest" };
  const comment = { ...target, id: target.message_id, text: "latest comment" };
  const f = fixture({ message: { id: "recent" }, topicRows: [topic, comment] });
  assert.equal(await f.binding.openLinkedTopic(target.root_id, () => true, target, false), true);
  assert.deepEqual({ ...f.calls[0] }, { id: "larkx:g", action: "topic", lang: "zh", message_id: "root", thread_id: "thread", comment_id: "latest" });
  assert.equal(f.binding.opts().topicMsgs[1], comment);
});

test("topic actions pass the UI language and a stale topic refresh cannot overwrite the new locale", async () => {
  const pending = [];
  const f = fixture({ readTopic: (body) => new Promise((resolve) => pending.push({ body, resolve })) });
  const open = f.binding.openLinkedTopic("root", () => true);
  assert.equal(pending[0].body.lang, "zh");
  pending[0].resolve({ msgs: [topic] });
  assert.equal(await open, true);

  const chinese = f.binding.refreshTopic();
  f.setLanguage("en");
  const english = f.binding.refreshTopic();
  assert.deepEqual(pending.map(({ body }) => body.lang), ["zh", "zh", "en"]);
  pending[2].resolve({ msgs: [{ ...topic, text: "Release notes" }] });
  await english;
  pending[1].resolve({ msgs: [topic] });
  await chinese;
  assert.equal(f.binding.opts().topicRoot.text, "Release notes");
});
