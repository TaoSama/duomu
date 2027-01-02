import { readAppSource } from "./app-source.cjs";
// web/ext.js: extension list ordering and WeChat nickname/avatar settings.
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const ctx = { window: { addEventListener() {} }, document: { addEventListener() {} } };
ctx.duomuInboxMessage = ctx.window.duomuInboxMessage = {
  render: (v) => String(v?.text || ""),
  legacyPreview: (s) => String(s || ""),
  plainText: (s) => esc(s),
};
vm.runInNewContext(readFileSync(new URL("../../web/icons.js", import.meta.url), "utf8"), ctx);
vm.runInNewContext(readFileSync(new URL("../../web/machines.js", import.meta.url), "utf8"), ctx);
vm.runInNewContext(readFileSync(new URL("../../web/inbox-group-receipts.js", import.meta.url), "utf8"), ctx);
vm.runInNewContext(readFileSync(new URL("../../web/inbox-lark-render.js", import.meta.url), "utf8"), ctx);
vm.runInNewContext(readFileSync(new URL("../../web/inbox-lark.js", import.meta.url), "utf8"), ctx);
ctx.duomuInboxLark = ctx.window.duomuInboxLark;
for (const file of ["markdown.js", "inbox-emoji.js"]) {
  vm.runInNewContext(readFileSync(new URL(`../../web/${file}`, import.meta.url), "utf8"), ctx);
}
vm.runInNewContext(readFileSync(new URL("../../web/lark-doc-icons.js", import.meta.url), "utf8"), ctx);
vm.runInNewContext(readFileSync(new URL("../../web/ext-conv.js", import.meta.url), "utf8"), ctx);
vm.runInNewContext(readFileSync(new URL("../../web/ext-inbox.js", import.meta.url), "utf8"), ctx);
vm.runInNewContext(readFileSync(new URL("../../web/ext.js", import.meta.url), "utf8"), ctx);
const ext = ctx.window.duomuExt;
const esc = (s) => String(s ?? "").replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" }[c]));
ctx.duomuInboxLark.init(esc);
ext.init({
  esc,
  hhmm: String, calendarDate: String, fullTime: (t) => String(t ?? ""),
  md: (s) => String(s ?? ""),
  workerHref: () => "",
});

test("a conversation render shares one emoji catalog between topic cards and message rows", () => {
  const conv = { id: "larkx:g1", ext: "larkx", chat: "g1", kind: "group" };
  const message = { id: "m1", at: "2026-11-27T15:00:00+08:00", text: "消息", reactions: [{ key: "HEART", count: 1 }] };
  const topicRoot = { ...message, id: "root", thread_id: "thread" };
  let reads = 0, label = "旧爱心";
  const lark = {
    topic_mode: true,
    get emoji() {
      reads++;
      return [{ key: "HEART", label }];
    },
  };
  const detail = { conv, lark, msgs: [topicRoot, message] };
  let html = ext.convHTML(detail, "/ai");
  assert.equal(reads, 1);
  assert.equal([...html.matchAll(/aria-label="回应旧爱心，1 人"/g)].length, 2);

  label = "新爱心";
  html = ext.convHTML(detail, "/ai", { topicRoot, topicMsgs: [topicRoot, { ...message, root_id: topicRoot.id }] });
  assert.equal(reads, 2);
  assert.equal([...html.matchAll(/aria-label="回应新爱心，1 人"/g)].length, 2);
  assert.doesNotMatch(html, /旧爱心/);

  html = ext.convHTML({ ...detail, msgs: [{ ...message, reactions: [] }] }, "/ai");
  assert.equal(reads, 3, "the composer reads the catalog even without reactions");
  const composer = ext.convHTML({ ...detail, lark: { emoji: [{ key: "HEART", label: "爱心" }] } }, "/ai");
  assert.match(composer, /class="icon-btn attach"[^]*?<\/button>\s*<button[^>]+data-inline-emoji/);
  assert.doesNotMatch(ext.convHTML({ conv: { ...conv, ext: "wechat" }, msgs: [] }, "/ai"), /data-inline-emoji/);
});

function inboxBubbleText(source, messages) {
  const html = ext.convHTML({
    conv: { id: source + ":g1", ext: source, chat: "g1", label: source, name: "测试群", kind: "group" },
    msgs: messages.map((text, index) => ({ id: "m" + index, at: "2026-11-27T15:00:00+08:00", text })),
  }, "/ai", {});
  return [...html.matchAll(/<div class="msg conv-bubble "[^>]*>([^<]*)<\/div>/g)].map((match) => match[1]);
}

test("Feishu reactions render inside private, group, and topic reply bubbles", () => {
  const reactions = [{ key: "HEART", count: 1, names: ["同事"] }];
  const at = "2026-11-27T15:00:00+08:00";
  const root = { id: "root", thread_id: "t1", text: "话题首条", at, reactions };
  const reply = { id: "reply", root_id: "root", thread_id: "t1", text: "带表情的正文", at, reactions };
  for (const kind of ["dm", "group", "topic"]) {
    const conv = { id: "larkx:1", ext: "larkx", chat: "1", label: "飞书", name: "会话", kind: kind === "dm" ? "dm" : "group" };
    const html = ext.convHTML({ conv, msgs: [root, reply], lark: {} }, "/ai", kind === "topic" ? { topicRoot: root } : {});
    if (kind === "group") {
      assert.doesNotMatch(html, /data-msg-id="reply"/);
      assert.match(html, /话题首条<div class="lark-inbox-reactions">\s*<button[^>]*data-lark-reaction="HEART"/);
      assert.match(html, /class="conv-chip-btn lark-topic-link" title="带表情的正文"[^>]*>.*1 条评论/);
    } else {
      assert.match(html, /class="msg conv-bubble [^"]*"[^>]*>带表情的正文<div class="lark-inbox-reactions">\s*<button[^>]*data-lark-reaction="HEART"/);
    }
    if (kind === "topic") {
      assert.match(html, /class="lark-topic-body[^"]*"[^>]*>.*话题首条.*class="lark-inbox-reactions".*<div class="lark-topic-acts"/s);
    } else {
      assert.match(html, /class="lark-inbox-reactions".*<\/div><\/div>\s*<button[^>]*data-lark-open-topic/s);
    }
  }
});

test("Feishu missing forward payload falls back to the original message text", () => {
  const conv = { id: "larkx:1", ext: "larkx", chat: "1", label: "飞书", name: "会话", kind: "dm" };
  const result = ext.convHTML({ conv, msgs: [{
    id: "legacy-forward", at: "2026-11-27T15:00:00+08:00", view: { kind: "forward" },
    text: "[合并转发] 滑雪群 共1条:\n  123: [富文本] 原始正文",
  }] }, "/ai", {});
  assert.match(result, /class="msg conv-bubble ">\[合并转发\] 滑雪群 共1条:\n原始正文<\/div>/);
});

test("Feishu forwarded cards and attachments with reactions keep the card and strip in the same bare bubble", () => {
  const conv = { id: "larkx:1", ext: "larkx", chat: "1", label: "飞书", name: "会话", kind: "dm" };
  const at = "2026-11-27T15:00:00+08:00";
  const reactions = [{ key: "HEART", count: 1, names: ["同事"] }];
  const msgs = [
    { id: "media", at, reactions, view: { kind: "media", text: "两张图片" } },
    { id: "forward", at, reactions, view: { kind: "forward", forward: {}, text: "转发卡" } },
  ];
  const html = ext.convHTML({ conv, msgs, lark: {} }, "/ai", {});
  assert.match(html, /conv-bubble bare im-rich"[^>]*>两张图片<div class="lark-inbox-reactions">/);
  assert.match(html, /conv-bubble bare im-rich"[^>]*>转发卡<div class="lark-inbox-reactions">/);
});

test("Feishu merged forwards hide rich-text prefixes and preserve titles and bodies", () => {
  const noTitle = "[合并转发] 滑雪群 共1条:\n  1000000000000000002: [富文本] \n正文第一行\n  正文第二行";
  const withTitle = "[合并转发] 滑雪群 共1条:\r\n  1000000000000000002: [富文本] 原帖标题\r\n富文本正文";
  assert.deepEqual(inboxBubbleText("larkx", [noTitle, withTitle]), [
    "[合并转发] 滑雪群 共1条:\n正文第一行\n  正文第二行",
    "[合并转发] 滑雪群 共1条:\r\n原帖标题\r\n富文本正文",
  ]);
});

test("ordinary Feishu messages keep leading digits, rich-text labels, and incomplete forward headers", () => {
  const messages = [
    "123 正常开头",
    "  123: [富文本] 普通消息正文",
    "[富文本] 普通消息正文",
    "[合并转发] 手写说明\n  123: [富文本] 普通消息正文",
  ];
  assert.deepEqual(inboxBubbleText("larkx", messages), messages);
});

test("WeChat messages keep the same text even when it looks like a Feishu merged forward", () => {
  const text = "[合并转发] 滑雪群 共1条:\n  123: [富文本] 标题\n原样正文";
  assert.deepEqual(inboxBubbleText("wechat", [text]), [text]);
});

test("empty rich-text entries in Feishu merged forwards retain their placeholders and following entries", () => {
  const single = "[合并转发] 滑雪群 共1条:\n  123: [富文本]";
  const entries = "[合并转发] 滑雪群 共3条:\n  123: [富文本] \n  456: [图片]\n  789: [富文本] 下一条标题\n下一条正文";
  assert.deepEqual(inboxBubbleText("larkx", [single, entries]), [
    single,
    "[合并转发] 滑雪群 共3条:\n  123: [富文本] \n  456: [图片]\n下一条标题\n下一条正文",
  ]);
});

test("Feishu rich-text quotations align with the conversation bubble body", () => {
  const css = readFileSync(new URL("../../web/inbox-message.css", import.meta.url), "utf8");
  assert.match(css, /\.conv-msg\s+\.im-post\s+blockquote\s*\{[^}]*\bmargin-inline:\s*0\s*;/);
});

test("inbox search keeps a tagged link in the query on the current hub", async () => {
  const app = readAppSource();
  const query = "搜索 #/p/test!other-hub";
  const requests = [];
  const context = vm.createContext({
    AbortController,
    inboxQuery: query,
    inboxSearchRequest: null,
    inboxSearchMatches: new Set(),
    inboxOpen: () => true,
    showGitHubInbox: () => false,
    noteBuild() {},
    fetch: async (url, opts) => {
      requests.push([url, opts]);
      return new Response(JSON.stringify({ matches: [] }));
    },
  });
  vm.runInContext(app.slice(app.indexOf("  let hubs ="), app.indexOf("  async function readProgressFrames")), context);
  vm.runInContext(app.slice(app.indexOf("  async function refreshInboxSearch("), app.indexOf("  function setInboxQuery(")), context);
  await vm.runInContext(`
    hubs = [{ key: "other-hub", url: "https://other.invalid", token: "test-token" }];
    refreshInboxSearch();
  `, context);
  assert.equal(requests.length, 1);
  const [url, opts] = requests[0];
  assert.equal(url, "/api/inbox/search?q=" + encodeURIComponent(query));
  assert.equal(opts.credentials, "same-origin");
  assert.equal(opts.headers.Authorization, undefined);
  assert.equal(vm.runInContext('routeReq("/api/panes/test%21other-hub").url', context), "https://other.invalid/api/panes/test");
});

test("an outstanding conversation search cannot update the GitHub inbox", async () => {
  const app = readAppSource();
  const start = app.indexOf("  async function refreshInboxSearch(");
  const end = app.indexOf("  function setInboxQuery(", start);
  let github = false;
  let reply;
  const request = new Promise((resolve) => { reply = resolve; });
  const context = vm.createContext({
    AbortController, inboxQuery: "测试", inboxSearchRequest: null, inboxSearchMatches: new Set(),
    inboxOpen: () => true, showGitHubInbox: () => github,
    api: () => request,
    drawInboxSearchRows: () => assert.fail("GitHub has no conversation search result row"),
    toast: () => assert.fail("GitHub must not show errors from another channel's search"),
  });
  const done = vm.runInContext(app.slice(start, end) + "\nrefreshInboxSearch();", context);
  github = true;
  reply({ matches: ["larkx:c1"] });
  await done;
  assert.equal(context.inboxSearchMatches.size, 0);
  assert.equal(context.inboxSearchRequest, null);
});

test("lark-bot shows the selected login method", () => {
  const view = {
    manifest: { id: "lark-bot", label: "飞书机器人", runtime: { command: "fixture" },
      contributes: { connector: { login: "qr" } } },
    setting: { enabled: true, config: {} },
    proc: { state: "running" }, status: { state: "not_signed_in" },
  };
  const tests = [
    [{}, "登录飞书机器人", "二维码"],
    [{ login_method: "manual" }, "填写密钥", "密钥输入框"],
    [{ app_id: "cli_fixture" }, "填写密钥", "密钥输入框"],
  ];
  for (const [config, button, content] of tests) {
    view.setting.config = config;
    const render = (login) => ext.extPage(view, { machines: [] }, login, { convs: [] });
    assert.ok(render(null).includes(`data-ext-login>${button}</button>`));
    assert.ok(render({ id: "lark-bot", waiting: true }).includes(`会自动出现${content}`));
  }
});

test("Feishu bot profile shows an upload only for an eligible signed-in app", () => {
  const view = {
    manifest: { id: "lark-bot", name: "飞书机器人", runtime: { command: "fixture" },
      contributes: { connector: { capabilities: ["bot_profile"] } } },
    setting: { enabled: true, config: {} },
    proc: { state: "running" }, status: { state: "ok", detail: { profile_editable: true } },
  };
  const render = () => ext.extPage(view, { machines: [] }, null, { convs: [] });
  assert.match(render(), /<form class="form" data-bot-profile>/);
  assert.match(render(), /type="file" accept="image\/png,image\/jpeg"/);
  assert.match(render(), /提交发布/);
  view.status.detail.profile_editable = false;
  assert.doesNotMatch(render(), /data-bot-profile/);
  assert.match(render(), /可在创建时预填/);
  view.status.state = "not_signed_in";
  assert.doesNotMatch(render(), /机器人资料/);
});

test("an opening inbox conversation shows a read-only local preview", () => {
  const conv = { name: "<Group>", ext: "larkx", chat: "test", preview: "known summary" };
  const arrival = ext.detailHTML("larkx:test", null, "/ai", { preview: { conv } });
  assert.match(arrival, /&lt;Group&gt;/);
  assert.match(arrival, /known summary/);
  assert.match(arrival, /data-conv-close/);
  assert.match(arrival, /正在读取会话/);
  const retained = ext.detailHTML("larkx:test", null, "/ai", { preview: { conv, msgs: [{ text: "<locally retained>" }] } });
  assert.match(retained, /&lt;locally retained&gt;/);
  assert.match(retained, /正在同步完整历史/);
  assert.doesNotMatch(retained, /data-conv-input|data-unread-anchor|data-msg-id|data-im-act/);
});

test("Feishu signup avatar keeps link settings under the optional upload", () => {
  const view = {
    manifest: { id: "lark-bot", name: "飞书机器人", runtime: { command: "fixture" },
      contributes: { connector: { capabilities: ["signup_avatar"], login: "qr" } },
      configuration: { properties: { signup_avatar: { type: "string" } } } },
    setting: { enabled: true, config: { signup_avatar: "https://example.com/avatar.png" } },
    proc: { state: "running" }, status: { state: "not_signed_in" },
  };
  const render = (login = null, state = {}) => ext.extPage(view, { machines: [] }, login, { convs: [] }, state);
  assert.match(render(), /data-signup-avatar-pick\s*>上传/);
  assert.match(render(), /<details class="signup-avatar-advanced">.*高级选项/s);
  assert.match(render(), /data-ext-config="signup_avatar" value="https:\/\/example.com\/avatar.png"/);
  const preview = render({ id: "lark-bot", waiting: true }, { signupAvatarPreview: "blob:test/avatar" });
  assert.match(preview, /src="blob:test\/avatar"/);
  assert.match(preview, /data-signup-avatar-pick disabled>更换/);
});

test("Feishu replies show one escaped quotation and jump only to a loaded native message", () => {
  const conv = { id: "larkx:31", ext: "larkx", chat: "31", kind: "dm" };
  const at = "2026-11-27T15:00:00+08:00";
  const parent = { id: "out:local", source_id: "80", at, text: "原文" };
  const reply = { id: "81", at, text: "回复正文", reply_quote: { message_id: "80", sender_name: "甲<&", summary: '"原文"' } };
  const detail = { conv, msgs: [parent, reply], lark: {} };
  assert.match(ext.convHTML(detail, "/ai"), /data-conv-jump-quote="out:local"[^>]*>回复 甲&lt;&amp;：&quot;原文&quot;<\/button>回复正文/);
  assert.match(ext.convHTML({ ...detail, msgs: [reply] }, "/ai"), /<div class="lark-message-quote"[^>]*>回复 甲&lt;&amp;：&quot;原文&quot;<\/div>回复正文/);
  assert.doesNotMatch(ext.convHTML({ ...detail, msgs: [reply] }, "/ai"), /data-conv-jump-quote/);
  assert.doesNotMatch(ext.convHTML({ ...detail, conv: { ...conv, ext: "wechat" } }, "/ai"), /lark-message-quote/);
});

test("Feishu receipts render only confirmed outgoing human DM messages", () => {
  const conv = { id: "larkx:31", ext: "larkx", chat: "31", kind: "dm" };
  const at = "2026-11-27T15:00:00+08:00";
  const msgs = [
    { id: "81", at, text: "读过的", mine: true, peer_read: true },
    { id: "82", at, text: "尚未读", mine: true, peer_read: false },
    { id: "83", at, text: "无状态", mine: true, peer_read: null },
    { id: "84", at, text: "对方发出", peer_read: false },
    { id: "85", at, text: "撤回了", mine: true, peer_read: true, view: { kind: "recalled" } },
    { id: "out:pending", at, text: "尚未确认发送", mine: true, peer_read: false },
  ];
  const detail = { conv, msgs, lark: {} };
  const html = ext.convHTML(detail, "/ai");
  assert.match(html, /读过的<span class="lark-message-receipt read" role="img" aria-label="已读" title="已读">/);
  assert.match(html, /尚未读<span class="lark-message-receipt" role="img" aria-label="未读" title="未读">/);
  assert.equal([...html.matchAll(/class="lark-message-receipt/g)].length, 2);
  for (const fields of [{ ext: "wechat" }, { kind: "group" }, { kind: "self" }, { tags: ["bot"] }]) {
    assert.doesNotMatch(ext.convHTML({ ...detail, conv: { ...conv, ...fields } }, "/ai"), /lark-message-receipt/);
  }
});


test("group read progress is interactive only on available outgoing human messages", () => {
  const conv = { kind: "group" };
  const row = { id: "82", mine: true, group_read: { read: 6, unread: 9 } };
  const render = (m) => ctx.duomuInboxLark.messageReceipt(conv, m);
  assert.match(render(row), /data-lark-readers style="--receipt-progress:0.4turn"/);
  assert.match(render(row), /aria-label="已读 6 · 未读 9"/);
  assert.match(render({ ...row, group_read: { read: 15, unread: 0 } }), /<svg/);
  for (const fields of [{ mine: false }, { ref: "ai" }, { group_read: null }, { view: { kind: "recalled" } }]) {
    assert.equal(render({ ...row, ...fields }), "");
  }
});

test("the newest failure stays in the header only until a newer successful send", () => {
  const conv = { id: "larkx:dm", ext: "larkx", kind: "dm" };
  const failed = { ref: "failed", state: "failed", at: "2026-12-03T10:00:00Z", done_at: "2026-12-03T10:02:00Z", reason: "未登录" };
  const older = { ref: "older", state: "expired", at: "2026-12-03T10:01:00Z" };
  const sent = { ref: "sent", state: "sent", at: "2026-12-03T10:01:00Z" };
  const pending = { ref: "pending", state: "pending", at: "2026-12-03T10:04:00Z" };
  const msgs = [{ id: "msg", ref: failed.ref, mine: true, human: true, text: "测试", at: failed.at }];
  const render = () => ext.convHTML({ conv, msgs, outbox: { failed, sent, older, pending } }, "/ai");
  assert.match(render(), /class="conv-banner warn">.*未登录/);
  sent.done_at = failed.done_at;
  assert.match(render(), /class="conv-banner warn">.*未登录/);
  sent.done_at = "2026-12-03T10:03:00Z";
  assert.doesNotMatch(render(), /class="conv-banner warn"/);
  assert.match(render(), /class="ext-out bad">没发出：未登录/);
});

test("closing the failure banner persists that ref and a new failure still appears", async () => {
  const conv = { id: "larkx:dm", ext: "larkx", kind: "dm" };
  const first = { ref: "first", state: "failed", at: "2026-12-03T10:00:00Z" };
  const second = { ref: "second", state: "uncertain", at: "2026-12-03T10:01:00Z" };
  const outbox = { first };
  const saved = new Map();
  let click, html;
  const shared = {
    inboxCur: conv.id,
    autoData: {},
    store: { get: (key) => saved.get(key), set: (key, value) => saved.set(key, value) },
    $: () => ({ addEventListener: (_, handler) => { click = handler; } }),
    handleInboxToolbar: () => false,
    inboxLark: { opts: () => ({}), click: () => false },
    workbenchInbox: () => false,
    sendShortcut: () => "",
  };
  const runModule = (file) => vm.runInNewContext(readFileSync(new URL("../../web/" + file, import.meta.url), "utf8"), {
    duomuApp: { register: (module) => module(shared) },
  });
  const opts = runModule("app-inbox-message-position.js").next().value;
  const render = () => ext.convHTML({ conv, outbox }, "/ai", opts.inboxDetailOpts());
  shared.drawAuto = () => { html = render(); };
  const actions = runModule("app-automation-actions.js");
  actions.next();
  actions.next();

  const [, ref] = render().match(/data-conv-out-alert-close="([^"]+)" aria-label="关闭发件提示"/);
  assert.equal(ref, first.ref);
  const button = { dataset: { convOutAlertClose: ref }, hasAttribute: () => false };
  await click({ target: { closest: (selector) => selector === "button" ? button : null } });
  assert.doesNotMatch(html, /class="conv-banner warn"/);
  assert.doesNotMatch(render(), /class="conv-banner warn"/);
  outbox.second = second;
  assert.match(render(), /data-conv-out-alert-close="second"/);
});

test("topic detail title and the Feishu AI reply editor share the emoji catalog", () => {
  const conv = { id: "larkx:g1", ext: "larkx", chat: "g1", kind: "group" };
  const topicRoot = { id: "root", text: "发布 [皱眉]", at: "2026-11-27T15:00:00+08:00", thread_id: "thread" };
  const lark = { topic_mode: true, emoji: [{ key: "FROWN", label: "皱眉", url: "/api/inbox/avatar?id=frown" }] };
  const opts = { topicRoot, topicMsgs: [topicRoot], composerMode: "ai", draft: { text: "回复草稿" } };
  const html = ext.convHTML({ conv, lark, msgs: [topicRoot] }, "/ai", opts);
  assert.match(html, /class="conv-title-name"[^>]*>发布 <img[^>]+alt="\[皱眉\]"/);
  assert.match(html, /data-conv-draft-text[^]*?class="icon-btn attach"[^]*?<\/button>\s*<button[^>]+data-inline-emoji/);
});

test("conversation banner distinguishes connecting from history failure", () => {
  const conv = { id: "larkx:dm", ext: "larkx", kind: "dm" };
  const connecting = ext.convHTML({ conv, msgs: [], history_unavailable: true, history_connecting: true }, "/ai");
  assert.match(connecting, /<div class="conv-banner info" data-inline-notice role="status">正在连接飞书<\/div>/);
  assert.doesNotMatch(connecting, /暂时无法从飞书读取最近消息/);
  assert.doesNotMatch(connecting, /class="conv-banner warn"/);

  const failed = ext.convHTML({ conv, msgs: [], history_unavailable: true }, "/ai");
  assert.match(failed, /<div class="conv-banner warn" data-inline-notice role="status">暂时无法从飞书读取最近消息<\/div>/);
  assert.doesNotMatch(failed, /正在连接飞书/);
  assert.doesNotMatch(connecting + failed, /暂无消息/, "unread history is not an empty conversation");

  const ok = ext.convHTML({ conv, msgs: [], history_unavailable: false }, "/ai");
  assert.doesNotMatch(ok, /正在连接飞书|暂时无法从飞书读取最近消息/);
  assert.match(ok, /暂无消息/);
});

test("lark-bot group header shows the dedicated Agent label without the worker technical name", () => {
  const conv = {
    id: "lark-bot:demo-team/oc_1", ext: "lark-bot", chat: "demo-team/oc_1", label: "飞书机器人",
    name: "开发协作", kind: "group", on: true, bot_agent: true,
    worker: "lark-bot-demo", bot_name: "Duomu 助手", send_as: "bot", send_media: "all",
  };
  const detail = { conv, msgs: [], outbox: {} };
  const html = ext.convHTML(detail, "/ai", { composerMode: "reply" });
  const sub = html.match(/<div class="conv-title-sub">([\s\S]*?)<\/div>/)[1];
  assert.match(sub, /飞书机器人 · 群 · 专属 Agent/);
  assert.doesNotMatch(sub, /lark-bot-demo/);

  // The settings panel still exposes the worker entry.
  const settings = ext.convHTML(detail, "/ai", { composerMode: "reply", settingsOpen: true });
  assert.match(settings, /class="form conv-settings"/);
  assert.match(settings, /lark-bot-demo/);
});

test("the worker name stays a followable link inside conversation settings", () => {
  const convApi = ctx.window.duomuExtConv.create({
    esc, hhmm: String, fullTime: String, md: (s) => String(s ?? ""),
    workerHref: (w) => `#/workers/${w}`,
    ico: () => "", logo: () => "", extLabel: (e, l) => l || e, kindLabel: () => "群",
    outLine: () => "", dayLabel: () => "今天", avatar: () => "", workbenchAvatar: () => "", SQUARE: new Set(),
  });
  const conv = {
    id: "lark-bot:app1/g1", ext: "lark-bot", chat: "app1/g1", label: "飞书机器人",
    name: "开发协作", kind: "group", on: true, handler: "agent",
    worker: "lark-bot-demo", send_as: "bot",
  };
  const html = convApi.convHTML({ conv, msgs: [], outbox: {} }, "/ai", { settingsOpen: true });
  assert.match(html, /<a href="#\/workers\/lark-bot-demo">lark-bot-demo →<\/a>/);
  const sub = html.match(/<div class="conv-title-sub">([\s\S]*?)<\/div>/)[1];
  assert.doesNotMatch(sub, /lark-bot-demo/);
});

test("lark-bot send hint names the bot, never the group name", () => {
  const base = { id: "lark-bot:app1/g1", ext: "lark-bot", chat: "app1/g1", label: "飞书机器人", send_as: "bot" };
  const render = (conv) => ext.convHTML({ conv, msgs: [], outbox: {} }, "/ai", { composerMode: "reply" });

  const named = render({ ...base, kind: "group", name: "开发协作", bot_name: "Duomu 助手", send_media: "all" });
  assert.match(named, /以机器人「Duomu 助手」身份发送到飞书，支持文字、图片和文件/);
  assert.doesNotMatch(named, /以机器人「开发协作」/);

  // A group without bot_name falls back to the channel label, not the group name.
  const groupFallback = render({ ...base, kind: "group", name: "开发协作", send_media: "text" });
  assert.match(groupFallback, /以机器人「飞书机器人」身份发送到飞书，支持文字/);
  assert.doesNotMatch(groupFallback, /以机器人「开发协作」/);

  // A DM without bot_name keeps the old conv-name fallback (the DM name is the bot).
  const dmFallback = render({ ...base, kind: "dm", name: "飞书私聊", send_media: "all" });
  assert.match(dmFallback, /以机器人「飞书私聊」身份发送到飞书，支持文字、图片和文件/);
});

test("archived messages reuse the thread's bubbles without live conversation actions", () => {
  const conv = { id: "larkx:g1", ext: "larkx", chat: "g1", kind: "group", name: "Release" };
  const rich = { id: "m1", at: "2026-12-11T10:00:00Z", sender_name: "Lin", text: "flat", view: { kind: "post", text: "rich body" } };
  const later = { id: "m2", at: "2026-12-11T10:01:00Z", sender_name: "Lin", text: "<b>raw</b>" };
  const mine = { id: "m3", at: "2026-12-11T10:02:00Z", mine: true, text: "ack" };
  const thread = ext.convHTML({ conv, msgs: [rich, later, mine] }, "/ai");
  const archived = ext.archivedMessagesHTML(conv, [rich, later, mine]);
  for (const part of ["rich body", "&lt;b&gt;raw&lt;/b&gt;", "conv-msg them head", "conv-msg me head", "<b>Lin</b>", "<b>你</b>"]) {
    assert.ok(thread.includes(part) && archived.includes(part), `both draw ${part}`);
  }
  assert.match(archived, /data-conv-id="larkx:g1" data-msg-id="m1"/, "the shared reader can resolve the archive message");
  assert.doesNotMatch(archived, /data-lark-message|data-im-conv|lark-message-open/, "the archive carries no live write hooks");
  assert.match(ext.archivedMessagesHTML({ ...conv, ext: "wechat" }, [later]), /class="conv-ava sq"/, "square-avatar channels keep their shape");
  assert.match(ext.avatar(conv, "Lark"), /^<span class="inbox-ava" title="Lark">/);
  const undated = ext.archivedMessagesHTML(conv, [{ id: "m9", sender_name: "Lin", text: "old line" }]);
  assert.doesNotMatch(undated, /conv-day|<time/, "a line without its send time shows no date or time");
  assert.match(undated, /<b>Lin<\/b>/);
});

test("a recalled message with a kept original shows it in place, marked as recalled", () => {
  const conv = { id: "larkx:31", ext: "larkx", chat: "31", kind: "dm" };
  const at = "2026-11-27T15:00:00+08:00";
  const placeholder = { id: "85", at, text: "撤回了一条消息", view: { kind: "recalled", text: "撤回了一条消息" } };
  const kept = { ...placeholder, view: { ...placeholder.view, original: { kind: "post", text: "原消息" } } };
  const html = ext.convHTML({ conv, msgs: [kept], lark: {} }, "/ai");
  assert.match(html, /class="msg conv-bubble recalled im-rich"/);
  assert.match(html, /<div class="im-recalled">原消息<span class="im-recalled-tag">（已撤回）<\/span><\/div>/);
  assert.doesNotMatch(html, /撤回了一条消息/);
  const plain = ext.convHTML({ conv, msgs: [placeholder], lark: {} }, "/ai");
  assert.match(plain, /撤回了一条消息/);
  assert.doesNotMatch(plain, /recalled|im-recalled/);
});
