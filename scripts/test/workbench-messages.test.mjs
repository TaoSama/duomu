import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const esc = (s) => String(s ?? "").replace(/[&<>"]/g, (char) => ({
  "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;",
}[char]));
const ctx = {
  window: { duomuIcons: { svg: () => "" }, addEventListener() {} },
  document: { addEventListener() {} },
  duomuInboxMessage: { legacyPreview: (s) => s || "" },
};
for (const file of ["markdown.js", "inbox-emoji.js", "ext-conv.js", "ext-inbox.js", "ext.js", "time.js", "workbench-reading.js", "workbench-messages.js"]) {
  vm.runInNewContext(readFileSync(new URL(`../../web/${file}`, import.meta.url), "utf8"), ctx);
}
const ext = ctx.window.duomuExt;
const messages = ctx.window.duomuWorkbenchMessages;
const format = { esc, when: String };
ext.init({ esc, hhmm: String, calendarDate: String, fullTime: String, md: esc, workerHref: () => "" });

function conv(id, ext, kind, props = {}) {
  return { id, ext, kind, chat: id, name: id, label: ext === "larkx" ? "飞书" : "微信", ...props };
}

const convs = [
  conv("unread-dm", "larkx", "dm", { unread: 2, name: "示例甲", avatar: "/api/avatar/fixture" }),
  conv("unread-mention", "larkx", "group", { unread: 1, at_me: true }),
  conv("mute", "larkx", "dm", { unread: 1, muted: true }),
  conv("alarm", "larkx", "group", { unread: 1, tags: ["alert"] }),
  conv("old-alarm", "larkx", "group", { unread: 0, tags: ["alert"] }),
  conv("read", "wechat", "dm", { unread: 0, pinned: true }),
  conv("group", "wechat", "group", { unread: 1, name: "线上告警", preview: "普通会话" }),
  conv("bot", "larkx", "dm", { unread: 1, tags: ["bot"], on: true }),
  conv("owner", "wechat", "dm", { unread: 1, owner: true }),
  conv("self", "larkx", "self", { unread: 1 }),
  conv("hidden", "larkx", "dm", { unread: 3, hidden: true }),
  conv("hidden-alarm", "larkx", "group", { unread: 1, hidden: true, tags: ["alert"] }),
];
const data = { convs };
const ids = (items) => Array.from(items, (c) => c.id);

test("workbench filters use visible conversations across channels and require an explicit alert tag", () => {
  const pick = (filter) => ids(ext.inboxShown(data, messages.channel, filter));
  assert.deepEqual(pick(), ["unread-dm", "unread-mention", "alarm"]);
  assert.deepEqual(pick("all"), ids(convs.filter((c) => !c.hidden)));
  assert.deepEqual(pick("unread"), ["unread-dm", "unread-mention", "mute", "alarm", "group", "bot", "owner", "self"]);
  assert.deepEqual(pick("at"), ["unread-mention"]);
  assert.deepEqual(pick("dm"), ["unread-dm", "mute", "owner", "self"]);
  assert.deepEqual(pick("group"), ["unread-mention", "alarm", "group"]);
  assert.deepEqual(pick("alarm"), ["alarm", "old-alarm"]);
  assert.deepEqual(ids(ext.inboxShown(data, messages.channel, "need", "ordinary", new Set(["alarm"]))), ["alarm"]);
});

test("workbench and per-channel filters use the same rules for an isolated channel", () => {
  for (const channel of ["larkx", "wechat"]) {
    const r = { convs: convs.filter((c) => c.ext === channel) };
    for (const filter of ["all", "unread", "at", "dm", "group"]) {
      const legacy = filter === "all" ? "" : filter;
      assert.deepEqual(ids(ext.inboxShown(r, messages.channel, filter)), ids(ext.inboxShown(r, channel, legacy)));
    }
  }
});

test("document badges count unread documents while the filters keep every visible document", () => {
  const docs = [
    conv("unread-doc", "larkx", "doc", { unread: 3 }),
    conv("read-doc", "larkx", "doc", { unread: 0 }),
    conv("hidden-doc", "larkx", "doc", { unread: 1, hidden: true }),
  ];
  for (const unread of [3, 0]) {
    const r = { convs: [...convs, { ...docs[0], unread }, ...docs.slice(1)] };
    const inboxPlace = ext.inboxPlace(r, "larkx", "doc");
    const count = unread ? 1 : 0;
    const tone = unread ? " info" : "";
    const badge = new RegExp(`aria-label="文档评论，${count} 篇未读"[^>]*>.*class="inbox-nav-n${tone}">${count}</span>`);
    assert.match(ext.inboxFiltersHTML(inboxPlace), badge);
    assert.deepEqual(ids(ext.inboxShown(r, "larkx", "doc")), ["unread-doc", "read-doc"]);
    for (const scope of [messages.channel, "larkx"]) {
      assert.match(messages.header(r, "doc", format, { scope }), badge);
      assert.deepEqual(ids(messages.show(r, "doc", scope)), ["unread-doc", "read-doc"]);
    }
    assert.doesNotMatch(messages.header(r, "doc", format, { scope: "wechat" }), /data-inbox-sub="doc"/);
  }
});

test("workbench keeps channels and list actions in one toolbar without narrowing the legacy inbox", () => {
  assert.deepEqual(ids(ext.inboxShown(data, "wechat", "pinned")), ["read"]);
  assert.deepEqual(ids(ext.inboxShown(data, "larkx", "dm")), ["unread-dm", "mute", "self"]);
  assert.deepEqual(ids(ext.inboxShown(data, "on", "")), ["bot"]);
  const list = ext.inboxHTML(data, "", null, messages.channel, "need");
  assert.doesNotMatch(list, /data-inbox-channel|data-inbox-search|data-inbox-read-all|data-inbox-sub/);
  const toolbar = messages.header(data, "need", format);
  assert.match(toolbar, /class="wb-messages-toolbar"/);
  for (const channel of ["larkx", "wechat", "on", messages.channel]) {
    assert.match(toolbar, new RegExp(`data-inbox-channel="${channel}"`));
  }
  assert.match(toolbar, /data-wb-inbox-search-toggle/);
  assert.match(toolbar, /data-wb-inbox-search-panel hidden/);
  assert.match(toolbar, /data-inbox-search/);
  assert.match(toolbar, /data-inbox-read-all/);
  assert.match(toolbar, /data-inbox-help/);

  assert.match(list, /inbox-pic[^>]*fixture/);
  assert.doesNotMatch(list, /wb-message-avatar/);
  assert.match(ext.inboxListRowsHTML(data, "", "larkx", "unread"), /inbox-pic[^>]*fixture/);
  assert.match(ext.inboxListRowsHTML(data, "", "larkx", "unread"), /\[有人@我\]/);
  assert.match(list, /class="inbox-at">\[有人@我\]/);
  assert.match(list, /class="pill plain bad wb-messages-alert">告警/);
});

test("choosing a channel keeps the active workbench filter and provides that channel's pinned view", () => {
  const opts = { scope: "wechat", searchOpen: true };
  const header = messages.header(data, "need", format, opts);
  assert.match(header, /class="menu wb-messages-menu" id="wb-messages-menu" data-escape-menu hidden/);
  assert.match(header, /data-inbox-filters="wechat"/);
  assert.match(header, /data-inbox-channel="wechat" aria-current="true"/);
  assert.match(header, /data-wb-inbox-filter="need" aria-current="true"><span>需要看<\/span><span class="inbox-nav-n">0/);
  assert.match(header, /data-wb-inbox-filter="pinned"/);
  assert.doesNotMatch(header, /data-wb-inbox-search-panel hidden/);
  assert.equal(messages.filterFor(data, "pinned", messages.channel), "need");
  assert.deepEqual(ids(ext.inboxShown(data, "wechat", "need", "", undefined, true)), []);
  assert.deepEqual(ids(ext.inboxShown(data, "wechat", "pinned", "", undefined, true)), ["read"]);
  assert.deepEqual(ids(ext.inboxShown(data, "wechat", "group", "", undefined, true)), ["group"]);
});

test("GitHub keeps its own needs-me badge without contributing conversation rows or counts", () => {
  const r = { ...data, channels: { github: { label: "GitHub", view: { count: 2, items: [
    { id: "pr-review", needs_me: true }, { id: "issue", needs_me: true }, { id: "readback", needs_me: true, done_at: "today" },
  ] } } } };
  const list = ext.inboxHTML(r, "", null, messages.channel, "need");
  assert.match(messages.header(r, "need", format), /data-inbox-channel="github".*title="2 项需要我">2/);
  assert.match(ext.githubChannels(r).nav, /data-inbox-channel="github".*class="inbox-ch-n attn">2/);
  assert.doesNotMatch(ext.githubChannels(r).nav, /title="2 项需要我"/);
  assert.equal(ext.githubChannels(r, false, true).nav, "");
  assert.doesNotMatch(list, /pr-review|readback/);
  assert.deepEqual(ids(messages.show(r, "need")), ids(messages.show(data, "need")));
});

test("the alert filter disappears without a visible tagged conversation", () => {
  const r = { convs: convs.filter((c) => c.hidden || !messages.alert(c)) };
  const header = messages.header(r, "alarm", format);
  assert.doesNotMatch(header, /data-wb-inbox-filter="alarm"|线上告警单独一栏/);
  assert.equal(messages.filterFor(r, "alarm"), "need");
  assert.match(header, /data-wb-inbox-filter="need" aria-current="true"/);
  assert.match(messages.header(data, "alarm", format), /data-wb-inbox-filter="alarm" aria-current="true"/);
});

test("workbench header counts the visible filters and displays channel health without machine labels", () => {
  const checked = new Date(Date.now() - 125_000).toISOString();
  const header = messages.header({ ...data, channel_sync: {
    larkx: { state: "healthy", machine: "node<&", checked_at: checked },
    wechat: { state: "login", machine: "node-b" },
    disabled: { state: "off", machine: "not-shown", checked_at: checked },
  } }, "need", format);
  assert.match(header, /data-inbox-filters=":all".*data-inbox-filter-arrow="-1".*role="toolbar".*data-inbox-filter-arrow="1"/);
  assert.match(header, /class="inbox-chip on" data-inbox-sub="need" data-wb-inbox-filter="need" aria-current="true"><span>需要看<\/span><span class="inbox-nav-n info">3/);
  assert.match(header, /data-wb-inbox-filter="dm"><span>单聊<\/span>/);
  assert.match(header, /data-state="healthy"><span>飞书 · 正常<\/span> · <time .+>2 分钟前/);
  assert.match(header, /data-state="login".+微信 · 未登录/);
  assert.doesNotMatch(header, /<h1>|data-state="off"|node-b|node&lt;|not-shown/);
  assert.doesNotMatch(messages.header(data, undefined, format), /wb-messages-channel/);
});

test("compact workbench header leads with three filters and names the button after a chosen menu filter", () => {
  const keys = (html) => [...html.matchAll(/data-wb-inbox-filter="(\w+)"/g)].map((m) => m[1]);
  const wide = messages.header(data, "need", format);
  assert.deepEqual(keys(wide), ["need", "all", "unread", "at", "dm", "group", "doc", "alarm"]);
  assert.doesNotMatch(wide, /wb-messages-filter-menu/);
  const split = (html) => html.split('id="wb-messages-filter-menu"');
  const [row, menu] = split(messages.header(data, "need", format, { compact: true }));
  assert.deepEqual(keys(row), ["need", "unread", "all"]);
  assert.deepEqual(keys(menu), ["at", "dm", "group", "doc", "alarm"]);
  assert.match(row, /data-menu="wb-messages-filter-menu"[^>]* aria-label="更多筛选"><span>更多<\/span>/);
  assert.match(menu, /data-wb-inbox-filter="at"><span>@我<\/span><span class="inbox-nav-n attn">1</);
  const [picked, pickedMenu] = split(messages.header(data, "group", format, { compact: true }));
  assert.match(picked, /class="inbox-chip on" data-menu="wb-messages-filter-menu"[^>]*"><span>群聊<\/span><span class="inbox-nav-n info">3</);
  assert.match(pickedMenu, /data-wb-inbox-filter="group" class="on" aria-current="true"/);
  assert.deepEqual(keys(split(messages.header(data, "need", format, { compact: true, scope: "wechat" }))[1]), ["pinned", "at", "dm", "group"]);
});

test("workbench detail shares sender avatars, bubbles and conversation settings", () => {
  const conv = convs.find((c) => c.id === "read");
  const at = "2026-11-30T16:40:00+08:00";
  const detail = { conv, msgs: [
    { id: "received", at, text: "收到", sender_name: "示例甲", avatar: "/api/avatar/fixture" },
    { id: "sent", at, text: "好的", mine: true },
  ] };
  const workbench = ext.convHTML(detail, "", { workbench: true });
  const legacy = ext.convHTML(detail, "");
  for (const html of [workbench, legacy]) {
    assert.match(html, /class="conv-ava sq".+inbox-pic/);
    assert.match(html, /class="conv-body"><div class="meta"><b>你<\/b><time/);
    assert.match(html, /class="conv-ai-pill"/);
    assert.match(html, /class="icon-btn conv-cfg-btn"/);
  }
});

test("workbench detail reuses the Duomu action and keeps the explicit mark-read path", () => {
  const opts = { workbench: true, composerMode: "collie" };
  assert.match(ext.convHTML({ conv: convs[0] }, "", opts), /data-wb-inbox-done>不用回/);
  const alarm = ext.convHTML({ conv: convs[3] }, "", opts);
  assert.match(alarm, /data-wb-inbox-done>标为已看/);
  assert.match(alarm, /data-conv-send-collie data-wb-inbox-watch><span>交给 Duomu 盯着/);
  assert.match(alarm, /data-conv-mode="reply"/);
  assert.doesNotMatch(ext.convHTML({ conv: convs[3] }, "", { composerMode: "collie" }), /data-wb-inbox-done|交给 Duomu 盯着/);
});

test("workbench reply renders a real excerpt and leaves drafting under user control", () => {
  const detail = { conv: { ...convs[0], preview: "现有 <消息>" } };
  const opts = { workbench: true };
  const reply = ext.convHTML(detail, "", opts);
  assert.match(reply, /class="conv-dock-hint wb-conv-recent"><b>最近消息<\/b><span>现有 &lt;消息&gt;/);
  assert.match(reply, /data-conv-input[^>]*><\/textarea>/);
  assert.match(reply, /data-wb-inbox-done>不用回[\s\S]*data-conv-send-reply/);
  assert.match(reply, /class="conv-modes"[\s\S]*data-conv-mode="ai"[\s\S]*data-conv-mode="collie"/);
  assert.match(ext.convHTML(detail, "", { ...opts, inputText: "提醒所带草稿" }), /data-conv-input[^>]*>提醒所带草稿/);
  assert.match(ext.convHTML(detail, "", { ...opts, composerMode: "ai" }), /data-conv-draft-gen/);
});
