import { readAppSource } from "./app-source.cjs";
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const web = (name) => readFileSync(new URL("../../web/" + name, import.meta.url), "utf8");
const app = readAppSource();
const slice = (start, end, from = 0) => {
  const a = app.indexOf(start, from), b = app.indexOf(end, a);
  assert.ok(a >= 0 && b > a, `missing source section ${start}`);
  return app.slice(a, b);
};

function createHarness({
  conv = { id: "larkx:7000000000000000100", ext: "larkx", chat: "7000000000000000100", name: "项目协作群", kind: "group", send_as: "self", label: "飞书" },
  msgs = [],
  msgsByLang = null,
  topicMode = false,
  actionHandler,
  reminder = { draft: "好的，我马上核对", watch_rule_id: "w1", watch_no_ai_footer: true },
} = {}) {
  const calls = [], toasts = [], highlights = [], stored = new Map();
  let lang = "zh";
  const currentMsgs = () => (msgsByLang?.[lang] || msgs).map((m) => ({ ...m }));
  const dialog = {
    open: false, style: { setProperty() {} }, classList: { toggle() {} },
    setAttribute() {}, showModal() { this.open = true; }, close() { this.open = false; },
    addEventListener() {}, querySelector: () => null, contains: () => false,
  };
  const targetRow = { dataset: { msgId: "" }, classList: { add() {}, remove() {} } };
  const msgList = {
    querySelector(sel) {
      const m = /\[data-msg-id="([^"]+)"\]/.exec(sel);
      if (m && msgs.some((row) => row.id === m[1])) {
        targetRow.dataset.msgId = m[1];
        return targetRow;
      }
      return null;
    },
  };
  const root = {
    addEventListener() {},
    querySelector: () => null,
  };
  const ctx = {
    window: { duomuIcons: { svg: () => "" }, innerWidth: 1280, innerHeight: 800, getSelection: () => null, addEventListener() {} },
    document: { body: { append() {} }, createElement: () => dialog, addEventListener() {} },
    DuomuI18n: { getLang: () => lang, t: (_k, vars, fb) => fb ? String(fb).replace(/\{(\w+)\}/g, (_, k) => vars?.[k] ?? "") : _k },
    CSS: { escape: (v) => v },
    TypeError,
    performance: { now: () => 1000 },
    setTimeout, clearTimeout,
    duomuInboxMessage: { legacyPreview: (s) => String(s || ""), plainText: (s) => String(s || ""), render: () => "", forwardView: () => "" },
    autoData: { inbox: { convs: [conv] } },
    autoTab: "inbox", inboxChannel: "", inboxSubs: {}, inboxQuery: "",
    inboxMode: "reply", inboxInput: "", inboxDraft: null, inboxCur: "", inboxDetail: null, inboxTopicContext: "",
    inboxEditorRevisions: { reply: 0, aiDraft: 0 },
    inboxDetails: new Map(), inboxUnread: null, inboxNeedBottom: false, inboxTopicDrafts: new Map(), inboxLoading: null,
    activeInboxLink: null,
    store: { get: (k, fb) => stored.has(k) ? stored.get(k) : fb, set: (k, v) => stored.set(k, v) },
    inboxList: { present: (data) => data },
    githubInbox: { endLink() {}, prefillLink() {} },
    workbenchInbox: () => false,
    inboxOpen: () => true,
    sendShortcut: () => "",
    closeInboxConv() {
      ctx.inboxCur = "";
      ctx.inboxDetail = null;
      ctx.inboxDraft = null;
      ctx.inboxInput = "";
      ctx.inboxTopicContext = "";
      ctx.inboxLark.reset();
    },
    openInboxConv: async (id) => {
      await new Promise((r) => setTimeout(r, 0));
      ctx.inboxCur = id;
      ctx.inboxDetail = { conv, msgs: currentMsgs(), lark: { topic_mode: topicMode, emoji: [] }, inboxLang: lang };
      ctx.inboxLark.reset(id);
    },
    drawAuto() {},
    loadConv: async () => {},
    fetchAuto: async () => {},
    advanceAfterInboxAction() {},
    busy() {},
    toast: (...args) => toasts.push(args),
    highlightInboxMessage: (_list, row) => highlights.push(row.dataset.msgId),
    selectInboxFiles: () => ({ files: [] }),
    inboxFileBox: null,
    inboxReferenceOnly: () => true,
    $: (sel) => {
      if (sel === "#inbox-detail .conv-msgs") return msgList;
      if (sel === "#inbox-detail [data-conv-draft-text]") return { value: ctx.inboxDraft?.text || "" };
      if (sel === "#inbox-detail [data-conv-input]") return { value: ctx.inboxInput || "" };
      if (sel === "#inbox-detail [data-conv-draft-footer]") return { checked: !!ctx.inboxDraft?.footer };
      return null;
    },
    api: async (path, options) => {
      calls.push({ path, body: options?.body });
      if (path.startsWith("/api/inbox/reminder")) {
        return { href: ctx.activeTestLink.href, ...reminder };
      }
      if (path === "/api/inbox/reply") {
        return { state: "sent" };
      }
      throw new Error("unexpected API " + path);
    },
  };
  for (const file of ["markdown.js", "inbox-emoji.js", "inbox-lark-render.js", "inbox-lark.js", "ext-conv.js"]) {
    vm.runInNewContext(web(file), ctx);
  }
  ctx.duomuInboxLark = ctx.window.duomuInboxLark;
  ctx.duomuInboxLark.init((s) => String(s ?? ""));
  ctx.inboxLark = ctx.duomuInboxLark.bind(root, {
    detail: () => ctx.inboxDetail,
    convs: () => [conv],
    action: async (body) => {
      calls.push({ path: "/api/inbox/lark-action", body });
      if (actionHandler) return actionHandler(body);
      throw new Error("unexpected lark action " + body.action);
    },
    menuSnapshot: () => null,
    menuStep() {},
    menuBack() {},
    draw() {},
    busy() {},
    replyMode: () => { ctx.inboxMode = "reply"; },
    topicChanged: (threadID) => { ctx.inboxTopicContext = threadID; },
    topicBack: () => false,
    copy: () => true,
    reload: async () => {},
    toast: (...args) => toasts.push(args),
  });
  const posMod = vm.runInNewContext(web("app-inbox-message-position.js"), {
    duomuApp: { register: (fn) => fn(ctx) },
    DuomuI18n: ctx.DuomuI18n,
  });
  const { inboxDetailOpts } = posMod.next().value;
  const linkCode = "let inboxDraftSeq = 0;\n" +
    slice("  let activeInboxLink = null;", "  function updateWorkbenchInboxHeader") +
    "\nawait openInboxLink(activeTestLink);\nthis.activeInboxLink = activeInboxLink;";
  const sendCode = slice("  const inboxReplies = new Map();", "  const inboxCardActions = new Set();") +
    "\nawait sendInboxReply(testButton, testConfirmDraft);";
  const convRenderer = ctx.window.duomuExtConv.create({
    esc: (s) => String(s ?? ""), hhmm: () => "10:00", fullTime: () => "10:00", md: (s) => s,
    workerHref: () => "", ico: () => "", logo: () => "", extLabel: () => "飞书",
    kindLabel: () => "群聊", outLine: () => "", dayLabel: () => "今天",
    avatar: () => "", avatarImage: () => "", SQUARE: new Set(),
  });
  return {
    ctx, calls, toasts, highlights, inboxDetailOpts,
    setLang: async (nextLang) => {
      lang = nextLang;
      if (ctx.inboxDetail) {
        ctx.inboxDetail = { ...ctx.inboxDetail, msgs: currentMsgs(), inboxLang: lang };
        await ctx.inboxLark.refreshTopic();
        await ctx.inboxLark.refreshReply?.();
      }
    },
    renderConv: () => convRenderer.convHTML(ctx.inboxDetail, "/ai", inboxDetailOpts()),
    open: (link) => vm.runInNewContext("(async () => {\n" + linkCode + "\n})()", Object.assign(ctx, { activeTestLink: link })),
    send: (confirmDraft = true) => {
      const button = { hasAttribute: () => false, innerHTML: "发送", disabled: false, closest: () => null };
      ctx.inboxDraftSeq = 0;
      ctx.reminderClaim = async (id) => ({ reminder_entry_id: id, draft_text_rev: 0 });
      ctx.markInboxReminderUsed = (id) => stored.set("usedInboxReminders", [...(stored.get("usedInboxReminders") || []), id]);
      return vm.runInNewContext("(async () => {\n" + sendCode + "\n})()", Object.assign(ctx, { testButton: button, testConfirmDraft: confirmDraft }));
    },
  };
}

test("ordinary normal-group message draft opens composer with quote bar and sends quote reply", async () => {
  const msg = { id: "7000000000000000379", sender_name: "同事甲", text: "请确认一下线上发布窗口" };
  const h = createHarness({
    msgs: [msg],
    actionHandler: () => { throw new Error("该话题不可操作或不属于当前会话"); },
  });
  const link = {
    href: "#/inbox/larkx/7000000000000000100/7000000000000000379",
    channel: "larkx", id: "7000000000000000100", topic: "7000000000000000379", draft: "e1001",
  };
  await h.open(link);

  const opts = h.inboxDetailOpts();
  assert.equal(opts.linkedTopicStatus, "", "must not show linked topic error banner");
  assert.equal(h.ctx.inboxMode, "ai");
  assert.equal(h.ctx.inboxDraft?.text, "好的，我马上核对");
  assert.equal(h.ctx.inboxDraft?.reminderId, "e1001");
  assert.equal(opts.larkReply?.mode, "quote");
  assert.equal(opts.larkReply?.message?.id, "7000000000000000379");
  assert.deepEqual(h.highlights, ["7000000000000000379"]);
  assert.equal(h.calls.some((c) => c.path === "/api/inbox/lark-action"), false, "recent ordinary message needs no topic RPC");

  const html = h.renderConv();
  assert.match(html, /class="conv-dock"/);
  assert.match(html, /class="lark-inbox-quote"/);
  assert.match(html, /好的，我马上核对/);
  assert.doesNotMatch(html, /该话题不可操作或不属于当前会话/);

  await h.send(true);
  const replyCall = h.calls.find((c) => c.path === "/api/inbox/reply");
  assert.ok(replyCall, "confirming draft must call /api/inbox/reply");
  assert.equal(replyCall.body.reply_to, "7000000000000000379");
  assert.equal(replyCall.body.reply_mode, "quote");
  assert.equal(replyCall.body.reminder_entry_id, "e1001");
});

test("older normal-group ordinary message falls back to verified read_message even when legacy larkx throws topic error", async () => {
  const older = { id: "7000000000000000001", sender_name: "同事乙", text: "更早的一条普通群消息" };
  const h = createHarness({
    msgs: [{ id: "7000000000000000500", sender_name: "同事丙", text: "最新消息" }],
    actionHandler: (body) => {
      if (body.action === "topic") throw new Error("该话题不可操作或不属于当前会话");
      if (body.action === "read_message" && body.message_id === older.id) return { msgs: [older] };
      throw new Error("该消息不可操作或不属于当前会话");
    },
  });
  const link = {
    href: "#/inbox/larkx/7000000000000000100/7000000000000000001",
    channel: "larkx", id: "7000000000000000100", topic: "7000000000000000001", draft: "e1002",
  };
  await h.open(link);

  const opts = h.inboxDetailOpts();
  assert.equal(opts.linkedTopicStatus, "");
  assert.equal(opts.larkReply?.mode, "quote");
  assert.equal(opts.larkReply?.message?.id, older.id);
  assert.equal(h.ctx.inboxDraft?.text, "好的，我马上核对");

  await h.send(true);
  const replyCall = h.calls.find((c) => c.path === "/api/inbox/reply");
  assert.equal(replyCall?.body?.reply_to, older.id);
  assert.equal(replyCall?.body?.reply_mode, "quote");
  assert.equal(replyCall?.body?.reminder_entry_id, "e1002");
});

test("cross-session foreign target is still blocked and never prefills or sends draft", async () => {
  const h = createHarness({
    msgs: [{ id: "7000000000000000379", sender_name: "同事甲", text: "本群消息" }],
    actionHandler: () => { throw new Error("该消息不可操作或不属于当前会话"); },
  });
  const link = {
    href: "#/inbox/larkx/7000000000000000100/7999999999999999999",
    channel: "larkx", id: "7000000000000000100", topic: "7999999999999999999", draft: "e1003",
  };
  await h.open(link);

  const opts = h.inboxDetailOpts();
  assert.equal(opts.linkedTopicStatus, "该消息不可操作或不属于当前会话");
  assert.equal(h.ctx.inboxDraft, null);
  assert.equal(h.calls.some((c) => c.path.startsWith("/api/inbox/reminder")), false);
  const html = h.renderConv();
  assert.doesNotMatch(html, /class="conv-dock"/);
  assert.match(html, /该消息不可操作或不属于当前会话/);

  await h.send(false);
  assert.equal(h.calls.some((c) => c.path === "/api/inbox/reply"), false);
});

test("topic group rejects unknown target without falling back to read_message and opens valid topics", async () => {
  const root = { id: "7000000000000000900", thread_id: "7000000000000000901", sender_name: "同事甲", text: "话题正文" };
  const valid = createHarness({
    topicMode: true,
    msgs: [root],
    actionHandler: (body) => body.action === "topic" ? { msgs: [root] } : (() => { throw new Error("unexpected"); })(),
  });
  await valid.open({
    href: "#/inbox/larkx/7000000000000000100/7000000000000000900",
    channel: "larkx", id: "7000000000000000100", topic: "7000000000000000900", draft: "e1004",
  });
  assert.equal(valid.inboxDetailOpts().linkedTopicStatus, "");
  assert.equal(valid.ctx.inboxTopicContext, "7000000000000000901");
  await valid.send(true);
  const replyCall = valid.calls.find((c) => c.path === "/api/inbox/reply");
  assert.equal(replyCall?.body?.reply_to, "7000000000000000900");
  assert.equal(replyCall?.body?.reply_mode, "comment");

  const invalid = createHarness({
    topicMode: true,
    msgs: [root],
    actionHandler: () => { throw new Error("该话题不可操作或不属于当前会话"); },
  });
  await invalid.open({
    href: "#/inbox/larkx/7000000000000000100/7999999999999999999",
    channel: "larkx", id: "7000000000000000100", topic: "7999999999999999999", draft: "e1005",
  });
  assert.equal(invalid.inboxDetailOpts().linkedTopicStatus, "该话题不可操作或不属于当前会话");
  assert.equal(invalid.calls.some((c) => c.body?.action === "read_message"), false);
});

test("ordinary normal-group link without draft still unlocks composer with quote bar", async () => {
  const msg = { id: "7000000000000000379", sender_name: "同事甲", text: "看守命中提醒消息" };
  const h = createHarness({ msgs: [msg] });
  await h.open({
    href: "#/inbox/larkx/7000000000000000100/7000000000000000379",
    channel: "larkx", id: "7000000000000000100", topic: "7000000000000000379", draft: undefined,
  });
  const opts = h.inboxDetailOpts();
  assert.equal(opts.linkedTopicStatus, "");
  assert.equal(opts.larkReply?.mode, "quote");
  assert.equal(opts.larkReply?.message?.id, msg.id);
});

test("real topic inside a normal group opens topic detail and canceling quote keeps reminder sendable", async () => {
  const topicRoot = { id: "7000000000000000800", thread_id: "7000000000000000801", sender_name: "同事甲", text: "普通群内话题" };
  const t = createHarness({
    topicMode: false,
    msgs: [topicRoot],
    actionHandler: (body) => body.action === "topic" ? { msgs: [topicRoot] } : (() => { throw new Error("unexpected"); })(),
  });
  await t.open({
    href: "#/inbox/larkx/7000000000000000100/7000000000000000800",
    channel: "larkx", id: "7000000000000000100", topic: "7000000000000000800", draft: "e1006",
  });
  assert.equal(t.inboxDetailOpts().linkedTopicStatus, "");
  assert.equal(t.ctx.inboxTopicContext, "7000000000000000801");
  await t.send(true);
  const topicReply = t.calls.find((c) => c.path === "/api/inbox/reply");
  assert.equal(topicReply?.body?.reply_to, "7000000000000000800");
  assert.equal(topicReply?.body?.reply_mode, "comment");

  const msg = { id: "7000000000000000379", sender_name: "同事甲", text: "普通消息" };
  const q = createHarness({ msgs: [msg] });
  await q.open({
    href: "#/inbox/larkx/7000000000000000100/7000000000000000379",
    channel: "larkx", id: "7000000000000000100", topic: "7000000000000000379", draft: "e1007",
  });
  assert.equal(q.inboxDetailOpts().larkReply?.message?.id, msg.id);
  q.ctx.inboxLark.click({ dataset: { larkCancelReply: "" }, closest: () => null });
  assert.equal(q.inboxDetailOpts().larkReply, null);
  await q.send(true);
  const plainReply = q.calls.find((c) => c.path === "/api/inbox/reply");
  assert.equal(plainReply?.body?.reply_to, undefined);
  assert.equal(plainReply?.body?.reply_mode, undefined);
  assert.equal(plainReply?.body?.reminder_entry_id, "e1007");
});

test("DM 3-segment link rejects recent DM message id without fetching or prefilling draft", async () => {
  const dmConv = { id: "larkx:7000000000000000300", ext: "larkx", chat: "7000000000000000300", name: "同事丙", kind: "dm", send_as: "self", label: "飞书" };
  const dmMsg = { id: "7000000000000000301", sender_name: "同事丙", text: "下午三点对一下方案？" };
  const h = createHarness({
    conv: dmConv,
    msgs: [dmMsg],
    actionHandler: () => { throw new Error("该话题不可操作或不属于当前会话"); },
    reminder: { draft: "不应预填的私聊三段草稿", watch_rule_id: "w3", watch_no_ai_footer: true },
  });
  await h.open({
    href: "#/inbox/larkx/7000000000000000300/7000000000000000301",
    channel: "larkx", id: "7000000000000000300", topic: "7000000000000000301", draft: "e1008",
  });

  const opts = h.inboxDetailOpts();
  assert.equal(opts.linkedTopicStatus, "该话题不可操作或不属于当前会话");
  assert.equal(opts.larkReply, null);
  assert.equal(h.ctx.inboxDraft, null);
  assert.equal(h.calls.some((c) => c.path.startsWith("/api/inbox/reminder")), false, "must not fetch draft reminder for rejected DM 3-segment link");
  assert.equal(h.calls.some((c) => c.body?.action === "read_message"), false, "must not fall back to read_message for DM");
  const html = h.renderConv();
  assert.doesNotMatch(html, /class="conv-dock"/);
  assert.doesNotMatch(html, /class="lark-inbox-quote"/);
});

test("live language switch refreshes quote preview for both recent and older ordinary-group messages while keeping edited draft text", async () => {
  const recent = createHarness({
    msgsByLang: {
      zh: [{ id: "7000000000000000379", sender_name: "同事甲", text: "[图片] 发布排期表" }],
      en: [{ id: "7000000000000000379", sender_name: "同事甲", text: "[Image] Release schedule" }],
    },
  });
  await recent.open({
    href: "#/inbox/larkx/7000000000000000100/7000000000000000379",
    channel: "larkx", id: "7000000000000000100", topic: "7000000000000000379", draft: "e1009",
  });
  recent.ctx.inboxDraft.text = "用户已编辑的近期草稿";
  assert.match(recent.renderConv(), /\[图片\] 发布排期表/);

  await recent.setLang("en");
  assert.equal(recent.inboxDetailOpts().larkReply?.message?.text, "[Image] Release schedule");
  const recentEnHtml = recent.renderConv();
  assert.match(recentEnHtml, /\[Image\] Release schedule/);
  assert.match(recentEnHtml, /用户已编辑的近期草稿/);

  const older = createHarness({
    msgsByLang: {
      zh: [{ id: "7000000000000000500", sender_name: "同事丙", text: "最新消息" }],
      en: [{ id: "7000000000000000500", sender_name: "同事丙", text: "Latest message" }],
    },
    actionHandler: (body) => {
      if (body.action === "topic") throw new Error("该话题不可操作或不属于当前会话");
      if (body.action === "read_message" && body.message_id === "7000000000000000001") {
        return {
          msgs: [{
            id: "7000000000000000001",
            sender_name: "同事丁",
            text: body.lang === "en" ? "[File] Legacy plan.pdf" : "[文件] 历史方案.pdf",
          }],
        };
      }
      throw new Error("unexpected");
    },
  });
  await older.open({
    href: "#/inbox/larkx/7000000000000000100/7000000000000000001",
    channel: "larkx", id: "7000000000000000100", topic: "7000000000000000001", draft: "e1010",
  });
  older.ctx.inboxDraft.text = "用户已编辑的历史草稿";
  assert.match(older.renderConv(), /\[文件\] 历史方案\.pdf/);

  await older.setLang("en");
  assert.equal(older.inboxDetailOpts().larkReply?.message?.text, "[File] Legacy plan.pdf");
  const olderEnHtml = older.renderConv();
  assert.match(olderEnHtml, /\[File\] Legacy plan\.pdf/);
  assert.match(olderEnHtml, /用户已编辑的历史草稿/);
});

test("inbox-message.css keeps cancel-quote .icon-btn compact on desktop and inherits shared coarse ::after hit target", () => {
  const css = web("inbox-message.css");
  const appCss = web("app.css");
  const coarseIdx = css.lastIndexOf("@media (pointer: coarse)");
  assert.ok(coarseIdx > 0);
  const desktopPart = css.slice(0, coarseIdx);
  assert.doesNotMatch(desktopPart, /\.lark-inbox-quote\s+\.icon-btn[^{]*\{[^}]*44px/);
  assert.doesNotMatch(css, /\.lark-inbox-quote\s+\.icon-btn[^{]*\{[^}]*min-height:\s*44px/);
  assert.match(appCss, /@media \(pointer: coarse\)[\s\S]*?\.icon-btn[\s\S]*?::after/);
});

test("confirming AI draft while switching topics clears saved original topic input, reply mentions, draft, and resets reminder footer", async () => {
  const root = { id: "7000000000000000900", thread_id: "topic_A", sender_name: "同事甲", text: "话题 A" };
  let releaseReply;
  const h = createHarness({
    topicMode: true,
    msgs: [root],
    actionHandler: (body) => body.action === "topic" ? { msgs: [root] } : (() => { throw new Error("unexpected"); })(),
  });
  await h.open({
    href: "#/inbox/larkx/7000000000000000100/7000000000000000900",
    channel: "larkx", id: "7000000000000000100", topic: "7000000000000000900", draft: "e2001",
  });
  const baseApi = h.ctx.api;
  h.ctx.api = async (path, options) => {
    if (path === "/api/inbox/reply") {
      await new Promise((resolve) => { releaseReply = resolve; });
    }
    return baseApi(path, options);
  };

  // Case 1: Original topic input and @ mentions untouched while request is in flight -> both cleared on cross-topic completion.
  h.ctx.inboxTopicContext = "topic_A";
  h.ctx.inboxMode = "ai";
  h.ctx.inboxInput = "@同事甲 请同步确认下";
  h.ctx.inboxDraft = { text: "好的，我马上核对", reminderId: "e2001", footer: false };
  h.ctx.inboxEditorRevisions = { reply: 3, aiDraft: 4 };

  const sending = h.send(true);
  await new Promise((r) => setTimeout(r, 0));

  // User switches to topic_B while /api/inbox/reply is in flight (mirroring switchInboxTopic snapshot).
  const savedA = {
    input: h.ctx.inboxInput,
    draft: h.ctx.inboxDraft,
    aiFooter: false,
    aiFooterManual: true,
    mentions: {
      reply: { value: "@同事甲 请同步确认下", selStart: 4, selEnd: 4, spans: [{ id: "ou_1", name: "同事甲", start: 0, end: 4 }] },
      aiDraft: { value: "好的，我马上核对", selStart: 0, selEnd: 0, spans: [{ id: "ou_2", name: "同事乙", start: 0, end: 4 }] },
    },
    revisions: { reply: 3, aiDraft: 4 },
  };
  h.ctx.inboxTopicDrafts.set("topic_A", savedA);
  h.ctx.inboxTopicContext = "topic_B";
  h.ctx.inboxInput = "话题 B 新输入";
  h.ctx.inboxDraft = null;
  h.ctx.inboxEditorRevisions = { reply: 5, aiDraft: 6 };

  releaseReply();
  await sending;

  assert.equal(savedA.draft, null, "cross-topic confirmDraft must clear saved draft");
  assert.equal(savedA.input, "", "cross-topic confirmDraft must clear saved original reply input");
  assert.equal(savedA.mentions, null, "cross-topic confirmDraft must clear both aiDraft and reply mentions");
  assert.equal(savedA.aiFooter, true, "cross-topic reminder send must reset saved aiFooter");
  assert.equal(savedA.aiFooterManual, false, "cross-topic reminder send must reset saved aiFooterManual");
  assert.equal(h.ctx.inboxInput, "话题 B 新输入", "active topic B input must stay untouched");

  // Case 2: If user edited topic_A reply input (bumping revisions.reply) before send completed, preserve new input & reply mentions.
  h.ctx.inboxTopicContext = "topic_A";
  h.ctx.inboxMode = "ai";
  h.ctx.inboxInput = "旧起草指令";
  h.ctx.inboxDraft = { text: "第二版草稿", footer: true };
  h.ctx.inboxEditorRevisions = { reply: 10, aiDraft: 11 };

  const sending2 = h.send(true);
  await new Promise((r) => setTimeout(r, 0));

  const savedAEdited = {
    input: "@同事丙 新写的内容",
    draft: h.ctx.inboxDraft,
    aiFooter: true,
    aiFooterManual: false,
    mentions: {
      reply: { value: "@同事丙 新写的内容", selStart: 4, selEnd: 4, spans: [{ id: "ou_3", name: "同事丙", start: 0, end: 4 }] },
      aiDraft: { value: "第二版草稿", selStart: 0, selEnd: 0, spans: [{ id: "ou_4", name: "同事丁", start: 0, end: 4 }] },
    },
    revisions: { reply: 12, aiDraft: 11 }, // reply revision bumped after send started
  };
  h.ctx.inboxTopicDrafts.set("topic_A", savedAEdited);
  h.ctx.inboxTopicContext = "topic_B";

  releaseReply();
  await sending2;

  assert.equal(savedAEdited.draft, null, "unchanged draft must still be cleared");
  assert.equal(savedAEdited.input, "@同事丙 新写的内容", "newly edited input must be preserved");
  assert.equal(savedAEdited.mentions?.aiDraft, undefined, "sent aiDraft mentions must be cleared");
  assert.ok(savedAEdited.mentions?.reply, "newly edited reply mentions must be preserved");
});

test("a direct reply answered after switching topics takes only the sent text out of the saved input and moves its mentions", async () => {
  const root = { id: "7000000000000000900", thread_id: "topic_A", sender_name: "同事甲", text: "话题 A" };
  let releaseReply;
  const h = createHarness({ topicMode: true, msgs: [root], actionHandler: () => ({ msgs: [root] }) });
  await h.open({
    href: "#/inbox/larkx/7000000000000000100/7000000000000000900",
    channel: "larkx", id: "7000000000000000100", topic: "7000000000000000900", draft: "e2001",
  });
  h.ctx.api = () => new Promise((resolve) => { releaseReply = () => resolve({ state: "sent" }); });
  // The mention module only needs a page once it draws, which nothing here does.
  const page = { document: { addEventListener() {} }, window: { addEventListener() {} } };
  page.window.window = page.window;
  vm.runInNewContext(web("inbox-mention.js"), page);
  h.ctx.duomuInboxMention = page.duomuInboxMention || page.window.duomuInboxMention;

  for (const [sinceEmptied, input, start] of [[1, "@同事丙 第二条", 0], [9, "第一条\n@同事丙 第二条", 4]]) {
    h.ctx.inboxTopicContext = "topic_A";
    h.ctx.inboxMode = "reply";
    h.ctx.inboxDraft = null;
    h.ctx.inboxInput = "第一条";
    h.ctx.inboxEditorRevisions = { reply: 1, aiDraft: 0, emptied: 1 };
    const sending = h.send(false);
    await new Promise((r) => setTimeout(r, 0));
    const typed = "第一条\n@同事丙 第二条";
    const saved = {
      input: typed, draft: null, aiFooter: true, aiFooterManual: false,
      mentions: { reply: { value: typed, selStart: typed.length, selEnd: typed.length, spans: [{ id: "ou_3", name: "同事丙", start: 4, end: 8 }] } },
      revisions: { reply: 10, aiDraft: 0, emptied: sinceEmptied },
    };
    h.ctx.inboxTopicDrafts.set("topic_A", saved);
    h.ctx.inboxTopicContext = "topic_B";
    h.ctx.inboxInput = "话题 B 新输入";
    releaseReply();
    await sending;
    assert.equal(saved.input, input);
    const { value, spans } = JSON.parse(JSON.stringify(saved.mentions.reply));
    assert.deepEqual({ value, spans: spans.map((s) => [s.start, s.end]) }, { value: input, spans: [[start, start + 4]] });
    assert.equal(h.ctx.inboxInput, "话题 B 新输入");
  }
});
