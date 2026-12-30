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

test("hooksList places built-in extensions before marketplace and local extensions", () => {
  const html = ext.hooksList({
    extensions: [
      { manifest: { id: "aster-statusline", name: "Aster", market: { repo: "o/r" } }, setting: { enabled: false } },
      { manifest: { id: "workbench", name: "工作台", runtime: { feature: "workbench" } }, setting: { enabled: true } },
      { manifest: { id: "000-local", name: "本地", local: true }, setting: { enabled: false } },
      { manifest: { id: "wechat", name: "微信", runtime: { builtin: "wechat" } }, setting: { enabled: true } },
      { manifest: { id: "larkx", name: "飞书", runtime: { command: "bin/larkx" } }, setting: { enabled: true } },
      { manifest: { id: "usage", name: "订阅用量", runtime: { feature: "usage" } }, setting: { enabled: false } },
      { manifest: { id: "notes", name: "笔记", market: { repo: "o/r" } }, setting: { enabled: false } },
    ],
    machines: [],
  }, { convs: [] }, { markets: [] });
  const ids = [...html.matchAll(/href="#\/auto\/hooks\/ext\/([^"]+)"/g)].map((m) => m[1]);
  assert.deepEqual(ids, ["usage", "larkx", "wechat", "workbench", "aster-statusline", "notes", "000-local"]);
});

test("connection details keep their original status when incoming sync is reconnecting", () => {
  const v = {
    manifest: { id: "larkx", runtime: { command: "larkx" }, contributes: { connector: { login: "qr" } } },
    setting: { enabled: true },
    proc: { state: "running" },
    status: { state: "ok", account: "示例账号", sync_state: "disconnected" },
    problem: "node is reconnecting",
  };
  assert.equal(ext.stateOf(v).text, "已登录 · 示例账号");
  assert.equal(ext.stateOf({ ...v, status: { state: "not_signed_in" } }).label, "未登录");
  assert.equal(ext.stateOf({ ...v, proc: null }).label, "出错");
});

test("extPage shows WeChat nickname and avatar controls beside it, and not on other extensions", () => {
  const wechatManifest = JSON.parse(readFileSync(new URL("../../extensions/wechat/duomu-extension.json", import.meta.url), "utf8"));
  assert.equal(wechatManifest.configuration.properties.conversation_name.title, "昵称");

  const base = {
    manifest: { ...wechatManifest, icon_url: "/api/ext/wechat/icon?v=1" },
    setting: { id: "wechat", enabled: true, machine: "", config: { conversation_name: "微信ClawBot" } },
  };
  ext.learn({ extensions: [base] });

  const unsetHTML = ext.extPage(base, { machines: [] }, null, { convs: [] });
  assert.match(unsetHTML, /<label>昵称<input data-ext-config="conversation_name"/);
  assert.doesNotMatch(unsetHTML, /会话显示名/);
  assert.match(unsetHTML, /class="ext-avatar"><span>头像<\/span>/);
  assert.match(unsetHTML, /data-ext-avatar-pick>上传<\/button>/);
  assert.doesNotMatch(unsetHTML, /data-ext-avatar-clear/);

  const setHTML = ext.extPage({ ...base, avatar_url: "/api/ext/wechat/avatar?v=abc123" }, { machines: [] }, null, { convs: [] });
  assert.match(setHTML, /<img class="inbox-pic" src="\/api\/ext\/wechat\/avatar\?v=abc123"/);
  assert.match(setHTML, /data-ext-avatar-pick>更换<\/button>/);
  assert.match(setHTML, /data-ext-avatar-clear>恢复默认<\/button>/);

  const larkHTML = ext.extPage({
    manifest: { id: "larkx", name: "飞书", version: "1.0.0", runtime: { command: "bin/larkx" }, configuration: { type: "object", properties: { region: { type: "string", title: "站点" } } } },
    setting: { id: "larkx", enabled: true, machine: "" },
  }, { machines: [] }, null, { convs: [] });
  assert.doesNotMatch(larkHTML, /ext-avatar/);
});

test("hooksList and marketsHTML render loading skeletons and retry errors instead of blank or false empty states", () => {
  const hooksLoading = ext.hooksList(undefined, undefined, undefined, { extLoading: true, marketsLoading: true });
  assert.match(hooksLoading, /skel-row/);
  assert.match(hooksLoading, /正在读取扩展/);
  assert.match(hooksLoading, /正在读取市场/);
  assert.doesNotMatch(hooksLoading, /0 个市场/);
  assert.doesNotMatch(hooksLoading, /没有可用的扩展/);

  const hooksErr = ext.hooksList(undefined, undefined, undefined, { extErr: "503", marketsErr: "timeout" });
  assert.match(hooksErr, /读取扩展列表失败：503/);
  assert.match(hooksErr, /data-auto-retry="ext"/);
  assert.match(hooksErr, /读取市场失败/);

  const marketsLoading = ext.marketsHTML(undefined, { loading: true });
  assert.match(marketsLoading, /扩展市场/);
  assert.match(marketsLoading, /skel-row/);
  assert.match(marketsLoading, /正在读取扩展市场/);
  assert.doesNotMatch(marketsLoading, /还没有市场/);

  const marketsErr = ext.marketsHTML(undefined, { error: "network down" });
  assert.match(marketsErr, /读取扩展市场失败：network down/);
  assert.match(marketsErr, /data-auto-retry="markets"/);

  // Installed extension in market renders its official icon when known.
  ext.learn({ extensions: [{ manifest: { id: "demo-ext", name: "Demo", icon_url: "/api/ext/demo-ext/icon" } }] });
  const marketsLoaded = ext.marketsHTML({
    markets: [{
      repo: "o/r",
      name: "Market",
      installed: { "demo-ext": "1.0.0" },
      index: [{ id: "demo-ext", name: "Demo", version: "1.1.0", description: "desc" }],
    }],
  });
  assert.match(marketsLoaded, /src="\/api\/ext\/demo-ext\/icon"/);
});

test("disabled marketplace can be enabled or removed but cannot install extensions", () => {
  const market = { repo: "o/r", index: [{ id: "notes", version: "1.1.0" }] };
  const active = ext.marketsHTML({ markets: [market] });
  assert.match(active, /data-market-disable="true">停用/);
  assert.match(active, /data-market-install="notes">安装/);
  const disabled = ext.marketsHTML({ markets: [{ ...market, disabled: true }] });
  assert.match(disabled, /已停用/);
  assert.match(disabled, /data-market-disable="false">启用/);
  assert.match(disabled, /data-market-install="notes" disabled/);
  assert.match(disabled, /data-market-remove>移除/);
});

test("inbox search filters and highlights matches without dropping bot-chat DM exclusion", () => {
  const r = {
    trigger: "/ai",
    convs: [
      { id: "larkx:g1", ext: "larkx", chat: "g1", label: "飞书", name: "发布值班群", kind: "group", unread: 5, at_me: true, preview: "陈敏: 切 10% 流量", last_at: "2026-11-27T16:40:00+08:00" },
      { id: "larkx:g2", ext: "larkx", chat: "g2", label: "飞书", name: "数据库值班群", kind: "group", unread: 2, preview: "告警已恢复", last_at: "2026-11-27T16:30:00+08:00" },
      { id: "larkx:d1", ext: "larkx", chat: "d1", label: "飞书", name: "李四", kind: "dm", unread: 1, preview: "明天评审", last_at: "2026-11-27T16:20:00+08:00" },
      { id: "larkx:b1", ext: "larkx", chat: "b1", label: "飞书", name: "会议纪要助手", kind: "dm", tags: ["bot"], unread: 2, preview: "纪要已生成", last_at: "2026-11-27T16:10:00+08:00" },
    ],
  };
  assert.equal(ext.inboxShown(r, "larkx", "dm").length, 1);
  assert.equal(ext.inboxShown(r, "larkx", "", "值班").length, 2);
  const rows = ext.inboxListRowsHTML(r, "larkx:g1", "larkx", "", "值班");
  assert.match(rows, /<mark class="inbox-hl">值班<\/mark>/);
  const empty = ext.inboxListRowsHTML(r, "", "larkx", "", "不存在的词");
  assert.match(empty, /data-inbox-search-clear/);
  const helpHTML = ext.inboxHTML(r, "", null, "larkx", "", { helpOpen: true });
  assert.match(helpHTML, /交给专属 agent 时，\/ai 后可加 alias 指定 agent，如 \/ai agyn …；不写用默认/);
});

test("inbox document rows show type icons for Feishu and the line icon for other channels", () => {
  const doc = { kind: "doc", name: "示例", doc_type: "base" };
  const rows = (channel, fields = {}) => ext.inboxListRowsHTML({
    convs: [{ ...doc, id: channel + ":example", ext: channel, label: channel, ...fields }],
  }, "", channel, "", "");
  assert.match(rows("larkx"), /class="inbox-ava"[^>]*><svg class="lark-doc-icon" data-doc-icon="bitable"/);
  assert.match(rows("larkx", { doc_type: undefined }), /class="inbox-ava"[^>]*><svg class="lark-doc-icon" data-doc-icon="docx"/);
  const other = rows("wechat");
  assert.ok(other.includes(ctx.window.duomuIcons.svg("file-text")));
  assert.doesNotMatch(other, /lark-doc-icon/);
});

test("inbox pinned shows both read and unread chats in the active channel", () => {
  const data = { convs: [
    { id: "larkx:1", ext: "larkx", kind: "group", pinned: true, unread: 2 },
    { id: "larkx:2", ext: "larkx", kind: "dm", pinned: true, unread: 0, muted: true },
    { id: "larkx:3", ext: "larkx", kind: "dm", pinned: true, hidden: true, unread: 1 },
    { id: "larkx:4", ext: "larkx", kind: "dm", unread: 1 },
    { id: "wechat:1", ext: "wechat", kind: "dm", pinned: true },
  ] };
  assert.deepEqual(Array.from(ext.inboxShown(data, "larkx", "pinned"), (c) => c.id), ["larkx:1", "larkx:2"]);
  const html = ext.inboxHTML(data, "", null, "larkx", "pinned");
  assert.match(html, /data-inbox-sub="pinned" aria-current="true".*inbox-nav-n">2</);
  const filters = [...html.matchAll(/data-inbox-sub="([^"]*)"/g)].map((m) => m[1]);
  assert.deepEqual(filters, ["", "pinned", "unread", "dm", "at", "group", "doc"]);
});

test("bulk read sits next to search and is enabled only for unread search results", () => {
  const data = { convs: [
    { id: "1", ext: "larkx", name: "已读会话", kind: "dm" },
    { id: "2", ext: "larkx", name: "未读群", kind: "group", unread: 1 },
  ] };
  const html = (query) => ext.inboxHTML(data, "", null, "larkx", "", { query });
  assert.match(html(""), /class="inbox-search-actions"><div class="inbox-search input-group">[\s\S]*?<\/div><button[^>]+data-inbox-read-all[^>]*><svg[^>]*[\s\S]*?<span>全部已读<\/span><\/button><\/div>/);
  assert.match(html(""), /data-inbox-filters="larkx"[\s\S]*data-inbox-filter-arrow="-1"[\s\S]*data-inbox-filter-arrow="1"/);
  assert.doesNotMatch(html("未读群"), /data-inbox-read-all[^>]* disabled/);
  assert.match(html("已读会话"), /data-inbox-read-all[^>]* disabled/);
});

test("pinning old messages keeps the order in All, Unread, and Pinned", () => {
  const convs = [
    { id: "new", ext: "larkx", unread: 1, last_at: "2026-11-28T10:00:00Z" },
    { id: "recent", ext: "larkx", pinned: true, last_at: "2026-11-28T09:00:00Z" },
    { id: "old", ext: "larkx", pinned: true, unread: 1, last_at: "2026-11-20T10:00:00Z" },
  ];
  const list = (sub) => Array.from(ext.inboxShown({ convs }, "larkx", sub), (c) => c.id);
  assert.deepEqual(list(""), ["new", "recent", "old"]);
  assert.deepEqual(list("unread"), ["new", "old"]);
  assert.deepEqual(list("pinned"), ["recent", "old"]);
});

test("unread badge excludes muted chats while the unread filter still lists them", () => {
  const data = { convs: [
    { id: "larkx:1", ext: "larkx", kind: "dm", unread: 3 },
    { id: "larkx:2", ext: "larkx", kind: "group", unread: 7, muted: true },
    { id: "larkx:3", ext: "larkx", kind: "dm", unread: 0 },
  ] };
  // The channel badge counts active (non-muted) unread conversations — the same口径 as the
  // workbench shell badge and the Android home inbox cell (InboxCounts.unreadConversations).
  const html = ext.inboxHTML(data, "", null, "larkx", "unread");
  assert.match(html, /data-inbox-channel="larkx"[\s\S]*?inbox-ch-n[^"]*">1</);
  // The 未读 filter is a complete unread view: the muted conversation stays listed and its
  // chip count includes it (shared predicate with the workbench filters, locked in
  // workbench-messages.test.mjs).
  assert.deepEqual(Array.from(ext.inboxShown(data, "larkx", "unread"), (c) => c.id), ["larkx:1", "larkx:2"]);
  assert.match(html, /data-inbox-sub="unread"[^>]*>[\s\S]*?inbox-nav-n[^"]*">2</);
});

test("redrawing rows during search refreshes the pin and unread counts", () => {
  const app = readAppSource();
  const start = app.indexOf("  function drawInboxSearchRows(");
  const end = app.indexOf("  async function refreshInboxSearch(", start);
  const rows = {}, readAll = {}, count = {}, meta = {}, filters = { scrollLeft: 4 };
  const elements = {
    "#inbox-rows": rows, "#auto-body .inbox-search-cnt": count, "#auto-body .inbox-search-meta": meta,
    "#auto-body [data-inbox-read-all]": readAll, "#auto-body .inbox-chips": filters,
  };
  const draw = vm.runInNewContext(app.slice(start, end) + "\ndrawInboxSearchRows", {
    $: (p) => { assert.ok(p in elements, p); return elements[p]; },
    inboxFilters: {
      capture: () => ({ left: filters.scrollLeft, channel: "larkx" }),
      mount: (position) => assert.deepEqual(position, { left: 4, channel: "larkx" }),
    },
    workbenchInbox: () => false,
    duomuInboxHistory: { patchConversationSearchRows: (list, html) => { list.innerHTML = html; } },
    inboxControls: () => ({ querySelector: (s) => elements[`#auto-body ${s}`] }),
    shownInboxConvs: (r) => ext.inboxShown(r, "larkx", "", "匹配"), inboxWindow: undefined,
    duomuExt: ext, selectedInboxChannel: () => "larkx", selectedInboxFilter: () => "", inboxCur: "", inboxQuery: "匹配", inboxSearchMatches: new Set(),
  });
  const chat = { id: "1", chat: "1", ext: "larkx", name: "匹配", unread: 1 };
  draw({ convs: [chat] }, true);
  assert.match(rows.innerHTML, /class="row inbox-row unread"/);
  assert.equal(readAll.disabled, false);
  draw({ convs: [{ ...chat, pinned: true, unread: 0 }] }, true);
  assert.match(rows.innerHTML, /aria-label="已置顶"/);
  assert.doesNotMatch(rows.innerHTML, /class="row inbox-row unread"/);
  assert.match(filters.outerHTML, /data-inbox-sub="pinned".*inbox-nav-n">1</);
  assert.match(filters.outerHTML, /data-inbox-sub="unread".*inbox-nav-n">0</);
  assert.equal(count.textContent, "1");
  assert.equal(readAll.disabled, true);
  draw({ convs: [chat] }, true);
  assert.match(filters.outerHTML, /data-inbox-sub="pinned".*inbox-nav-n">0</);
  assert.equal(readAll.disabled, false);
});

test("a direct chat with a bot translates its kind in the list and the open chat", () => {
  const bot = { id: "larkx:b1", ext: "larkx", chat: "b1", label: "飞书", name: "示例机器人", kind: "dm", tags: ["bot"], unread: 1, preview: "合成消息", last_at: "2026-11-27T16:10:00+08:00" };
  try {
    const localeContext = vm.createContext({});
    for (const file of ["i18n.js", "i18n-core.js", "i18n-ext.js", "i18n-inbox.js"]) {
      vm.runInContext(readFileSync(new URL(`../../web/${file}`, import.meta.url), "utf8"), localeContext);
    }
    ctx.DuomuI18n = localeContext.DuomuI18n;
    for (const [lang, expected] of [["zh", /飞书 · 机器人/], ["en", /Feishu · Bot/]]) {
      ctx.DuomuI18n.setLang(lang, { persist: false });
      assert.match(ext.inboxListRowsHTML({ convs: [bot] }, "", "larkx", "", ""), expected);
      assert.match(ext.convHTML({ conv: bot, msgs: [], outbox: {} }, "/ai", {}), expected);
    }
  } finally {
    delete ctx.DuomuI18n;
  }
});

test("convHTML renders chronological order, unread anchor + jump controls, human vs AI replies, and honest WeChat bot labels", () => {
  const larkDetail = {
    conv: { id: "larkx:g1", ext: "larkx", chat: "g1", label: "飞书", name: "发布值班群", kind: "group", send_as: "self", on: false },
    msgs: [
      { id: "m1", at: "2026-11-27T15:00:00+08:00", sender_name: "赵六", text: "第一条旧消息" },
      { id: "m2", at: "2026-11-27T15:05:00+08:00", mine: true, human: true, ref: "o1", text: "我本人直接回复" },
      { id: "m3", at: "2026-11-27T15:06:00+08:00", mine: true, ref: "o2", text: "AI 确认回复" },
    ],
    outbox: {},
  };
  const html = ext.convHTML(larkDetail, "/ai", {
    unreadAnchor: "m2",
    unreadCount: 2,
    composerMode: "reply",
  });
  assert.ok(html.indexOf("第一条旧消息") < html.indexOf("我本人直接回复") && html.indexOf("我本人直接回复") < html.indexOf("AI 确认回复"), "chronological order");
  assert.match(html, /data-unread-anchor><span>未读范围参考/);
  assert.match(html, /data-conv-jump-unread[^>]*>.*2 条未读/);
  assert.match(html, /data-conv-jump-bottom/);
  assert.match(html, /我直接回复/);
  assert.match(html, /以你本人身份直接发送到飞书，不带 AI 尾标/);
  assert.doesNotMatch(html, /class="form conv-settings"/);

  // Direct human reply (human: true) has "你" and NOT "AI 代答"; AI reply (m3) has "AI 代答".
  const m2Chunk = html.slice(html.indexOf('data-msg-id="m2"'), html.indexOf('data-msg-id="m3"'));
  assert.match(m2Chunk, /<b>你<\/b>/);
  assert.doesNotMatch(m2Chunk, /AI 代答/);
  const m3Chunk = html.slice(html.indexOf('data-msg-id="m3"'));
  assert.match(m3Chunk, /AI 代答/);

  // AI draft confirmation card shows refine buttons, footer checkbox, and shared + attach button on Feishu.
  const aiHtml = ext.convHTML(larkDetail, "/ai", {
    composerMode: "ai",
    draft: { text: "收到，我会跟进。", footer: true, via: "Duomu" },
  });
  assert.match(aiHtml, /data-conv-draft-refine="shorter"/);
  assert.match(aiHtml, /data-conv-draft-refine="formal"/);
  assert.match(aiHtml, /data-conv-draft-footer/);
  assert.match(aiHtml, /data-conv-draft-send[^>]*title="直接发送到飞书"/);
  assert.match(aiHtml, />直接发送<\/span><\/button>/);
  assert.match(aiHtml, /data-conv-draft-refine="regenerate"/);
  assert.match(aiHtml, /class="cbox conv-cbox"/);
  assert.match(aiHtml, /class="icon-btn attach"/);
  assert.match(aiHtml, /data-conv-mode="ai"/);

  const waitingHTML = ext.convHTML(larkDetail, "/ai", {
    composerMode: "ai",
    draft: { loading: true, text: "" },
  });
  const refiningHTML = ext.convHTML(larkDetail, "/ai", {
    composerMode: "ai",
    draft: { loading: true, text: "保留旧稿。", footer: true },
  });
  for (const loadingHTML of [waitingHTML, refiningHTML]) {
    assert.match(loadingHTML, /data-draft-stage role="status"/);
    assert.match(loadingHTML, /data-draft-elapsed/);
  }
  assert.doesNotMatch(waitingHTML, /data-conv-draft-text/);
  assert.match(refiningHTML, /data-conv-draft-text[^>]*>保留旧稿。<\/textarea>/);
  assert.doesNotMatch(aiHtml, /data-draft-elapsed/);

  // Shared + attach button also present in reply, ai prompt, and collie modes.
  assert.match(html, /class="cbox conv-cbox"/);
  assert.match(html, /class="icon-btn attach"/);
  const duomuHtml = ext.convHTML(larkDetail, "/ai", { composerMode: "collie" });
  assert.match(duomuHtml, /class="cbox conv-cbox"/);
  assert.match(duomuHtml, /class="icon-btn attach"/);

  // WeChat bot chat omits AI 帮回 tab completely (only 2 tabs), honestly labels bot identity, and includes + attach button.
  const wxDetail = {
    conv: { id: "wechat:u1", ext: "wechat", chat: "u1", label: "微信", name: "微信ClawBot", kind: "dm", owner: true, send_as: "bot", send_media: "all", no_footer: true, on: true },
    msgs: [],
    outbox: {},
  };
  const wxHtml = ext.convHTML(wxDetail, "/ai", { composerMode: "reply" });
  assert.match(wxHtml, /class="conv-modes two"/);
  assert.doesNotMatch(wxHtml, /data-conv-mode="ai"/);
  assert.doesNotMatch(wxHtml, /AI 帮回/);
  assert.match(wxHtml, /机器人发送/);
  assert.match(wxHtml, /仅支持以机器人「微信ClawBot」身份发到你的微信（不能以你本人身份发送，支持文字\/图片\/文件）/);
  assert.match(wxHtml, /以机器人发送/);
  assert.match(wxHtml, /class="cbox conv-cbox" data-send-media="all"/);
  assert.match(wxHtml, /class="icon-btn attach"/);
  // Even if composerMode="ai" is requested on WeChat, it falls back to reply mode.
  const wxFallback = ext.convHTML(wxDetail, "/ai", { composerMode: "ai" });
  assert.match(wxFallback, /data-mode="reply"/);
  assert.doesNotMatch(wxFallback, /AI 帮回/);
});

test("composer distinguishes reminder drafts and reveals AI direct send only with text", () => {
  const detail = { conv: { id: "larkx:g1", ext: "larkx", chat: "g1", label: "飞书", name: "发布值班群", kind: "group", send_as: "self" }, msgs: [] };
  const reminder = ext.convHTML(detail, "/ai", {
    composerMode: "ai",
    draft: { text: "预填正文", footer: false, source: "reminder", reminderId: "e41" },
  });
  assert.match(reminder, /预填草稿/);
  assert.match(reminder, /来自主对话 · 将以你本人身份发往飞书，尚未发出/);
  assert.match(reminder, /data-conv-draft-refine="regenerate"/);
  assert.match(reminder, /data-conv-draft-refine="regenerate"[^>]*title="让 AI 按最近消息重新生成"/);
  assert.match(reminder, /class="btn small ghost conv-draft-discard-foot"/);

  const empty = ext.convHTML(detail, "/ai", { composerMode: "ai", inputText: "  " });
  assert.match(empty, /data-conv-send-reply data-conv-ai-direct[^>]*hidden/);
  assert.match(empty, /data-conv-draft-footer checked/);
  const filled = ext.convHTML(detail, "/ai", { composerMode: "ai", inputText: "直接发这条" });
  assert.match(filled, /data-conv-send-reply data-conv-ai-direct(?! hidden)[^>]*>/);
  assert.match(filled, /class="btn small conv-act-btn" data-conv-send-reply data-conv-ai-direct/);
  assert.match(filled, /data-conv-draft-footer checked/);
  assert.equal(filled.match(/class="btn primary small conv-act-btn"/g)?.length, 1);
  const unchecked = ext.convHTML(detail, "/ai", { composerMode: "ai", inputText: "直接发这条", aiFooter: false });
  assert.match(unchecked, /data-conv-draft-footer (?!checked)/);
  const noFooterDetail = { conv: { ...detail.conv, no_footer: true }, msgs: [] };
  assert.doesNotMatch(ext.convHTML(noFooterDetail, "/ai", { composerMode: "ai", inputText: "无尾标" }), /data-conv-draft-footer/);

  ctx.window.duomuWorkbenchMessages = { alert: () => false };
  const workbench = ext.convHTML(detail, "/ai", { workbench: true, composerMode: "ai", inputText: "工作台直发" });
  assert.match(workbench, /data-conv-send-reply data-conv-ai-direct/);
  assert.match(workbench, /data-conv-draft-footer checked/);
});

test("an active extension alert replaces raw diagnostics even during startup without hiding login actions", () => {
  const v = {
    manifest: { id: "sample", name: "Sample", runtime: { command: "sample" }, contributes: { connector: { login: "qr" } } },
    setting: { enabled: true }, proc: { state: "running", since: new Date().toISOString() },
    status: { state: "error", error: "raw diagnostic" },
  };
  const page = () => ext.extPage(v, { machines: [] }, null, null, { alertReason: "连接被拒绝" });
  assert.match(page(), /连接被拒绝/);
  assert.doesNotMatch(page(), /raw diagnostic/);
  v.status = { state: "ok", sync_state: "disconnected" };
  assert.match(page(), /连接被拒绝/);
  v.status = { state: "ok" };
  assert.doesNotMatch(page(), /连接被拒绝/);
  v.status = { state: "not_signed_in" };
  assert.match(page(), /data-ext-login/);
});

test("bot runtime drops the old alert reason as soon as the bot recovers", () => {
  vm.runInNewContext(readFileSync(new URL("../../web/lark-bot-settings.js", import.meta.url), "utf8"), ctx);
  ctx.duomuLarkBotSettings = ctx.window.duomuLarkBotSettings;
  const v = {
    manifest: { id: "lark-bot", name: "Bot", contributes: { connector: { capabilities: ["multi_bot"] } } },
    setting: { enabled: true }, proc: { state: "running" }, status: { state: "error", error: "raw diagnostic" },
  };
  const page = () => ext.extPage(v, { machines: [] }, null, { convs: [] }, { alertReason: "连接被拒绝" });
  assert.match(page(), /连接被拒绝/);
  assert.doesNotMatch(page(), /raw diagnostic/);
  v.status = { state: "ok" };
  assert.doesNotMatch(page(), /连接被拒绝/);
  v.setting.enabled = false;
  assert.doesNotMatch(page(), /连接被拒绝/);
});
