import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import vm from "./page-vm.mjs";

const ROOT = path.resolve(import.meta.dirname, "../..");
const WEB_DIR = path.join(ROOT, "web");
const I18N_FILES = [
  "i18n.js",
  "i18n-core.js",
  "i18n-chat.js",
  "i18n-sessions.js",
  "i18n-settings.js",
  "i18n-automation.js",
  "i18n-stats.js",
  "i18n-reader.js",
  "i18n-ext.js",
  "i18n-prompt-buttons.js",
  "i18n-triggers.js",
  "i18n-inbox.js",
  "i18n-inbox-ext.js",
  "i18n-workbench.js",
  "i18n-kb.js",
  "i18n-server.js",
];

function createEnv(lang = "zh") {
  const store = new Map([["duomu.lang", JSON.stringify(lang)]]);
  const storage = {
    getItem: (k) => (store.has(k) ? store.get(k) : null),
    setItem: (k, v) => store.set(k, String(v)),
    removeItem: (k) => store.delete(k),
  };
  const doc = {
    documentElement: { lang: lang === "en" ? "en" : "zh-CN", dataset: {} },
    body: {},
    title: "Duomu",
    createTextNode: (v) => ({ nodeType: 3, nodeValue: v }),
    querySelectorAll: () => [],
    querySelector: () => null,
    addEventListener() {},
    removeEventListener() {},
  };
  const ctx = {
    window: null,
    globalThis: null,
    document: doc,
    navigator: { language: lang === "en" ? "en-US" : "zh-CN", languages: [lang === "en" ? "en-US" : "zh-CN"] },
    localStorage: storage,
    location: { hash: "#/wb", replace() {} },
    Intl, URL, Date, RegExp, Map, Set, Array, Object, String, Number, Boolean, JSON, Math, Promise, console,
    AbortController,
    CSS: { escape: (s) => String(s) },
    addEventListener() {},
    removeEventListener() {},
    setTimeout: () => 0,
    clearTimeout() {},
    setInterval: () => 0,
    clearInterval() {},
  };
  ctx.window = ctx;
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  const run = (file) => vm.runInContext(fs.readFileSync(path.join(WEB_DIR, file), "utf8"), ctx, { filename: file });
  for (const file of I18N_FILES) run(file);
  return { ctx, I: ctx.DuomuI18n, run };
}

const esc = (s) => String(s ?? "").replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" }[c]));

test("Phase 3: extension manifest & label localizers switch live without mutating input", () => {
  const { I } = createEnv("zh");
  const raw = JSON.parse(fs.readFileSync(path.join(ROOT, "extensions/larkx/duomu-extension.json"), "utf8"));
  const before = JSON.stringify(raw);

  assert.equal(I.localizeExtManifest(raw).name, raw.name);
  assert.equal(I.localizeExtLabel("larkx", "飞书"), "飞书");
  assert.equal(I.localizeExtLabel("wechat", "微信"), "微信");

  I.setLang("en");
  const enManifest = I.localizeExtManifest(raw);
  assert.equal(enManifest.label, "Feishu");
  assert.equal(enManifest.name, "Feishu (as yourself)");
  assert.doesNotMatch(enManifest.description, /[\u4e00-\u9fff]/);
  assert.doesNotMatch(enManifest.warning, /[\u4e00-\u9fff]/);
  assert.equal(enManifest.configuration.properties.region.title, "Region");
  assert.deepEqual([...enManifest.configuration.properties.region["x-labels"]], ["Feishu", "Lark (International)"]);
  assert.equal(enManifest.configuration.properties.personal_tone.title, "Personal tone");
  assert.match(enManifest.configuration.properties.personal_tone["x-placeholder"], /Brief and direct/);
  assert.doesNotMatch(enManifest.configuration.properties.personal_tone.description, /[\u4e00-\u9fff]/);
  assert.equal(enManifest.configuration.properties.instructions.title, "Additional rules");
  assert.match(enManifest.configuration.properties.instructions["x-placeholder"], /Allowed scope/);
  assert.match(enManifest.configuration.properties.instructions.description, /session logs/i);
  assert.doesNotMatch(enManifest.configuration.properties.instructions.description, /Stored locally/i);
  assert.doesNotMatch(enManifest.configuration.properties.instructions.description, /[\u4e00-\u9fff]/);
  for (const act of enManifest.contributes.connector.actions) {
    assert.doesNotMatch(act.description, /[\u4e00-\u9fff]/);
  }
  const home = I.localizeExtManifest({ id: "homeassistant", name: "Home Assistant", configuration: { properties: { base_url: { title: "地址" }, web_url: { title: "网页地址", description: "说明", default: "" } } } });
  assert.equal(home.name, "Home Assistant");
  assert.equal(home.configuration.properties.base_url.title, "地址");
  assert.equal(home.configuration.properties.web_url.title, "Web page address");
  assert.match(home.configuration.properties.web_url.description, /^Only used to open/);
  assert.equal(I.localizeExtLabel("larkx", "飞书"), "Feishu");
  assert.equal(I.localizeExtLabel("wechat", "微信"), "WeChat");
  assert.equal(I.localizeExtLabel("workbench", "工作台"), "Workbench");
  assert.equal(JSON.stringify(raw), before, "localizeExtManifest must not mutate input");

  I.setLang("zh");
  assert.equal(I.localizeExtLabel("larkx", "飞书"), "飞书");
});

test("Phase 3: extensions list, detail, markets, and Lark bot settings render zh & en cleanly", () => {
  const { ctx, I, run } = createEnv("zh");
  for (const f of ["icons.js", "machines.js", "markdown.js", "inbox-emoji.js", "inbox-group-receipts.js", "inbox-lark-render.js", "inbox-lark.js", "lark-doc-icons.js", "lark-bot-settings.js", "ext-conv.js", "ext-inbox.js", "ext.js"]) run(f);
  ctx.duomuInboxLark.init(esc);
  ctx.duomuExt.init({ esc, hhmm: String, calendarDate: String, fullTime: String, md: esc, workerHref: () => "" });

  const usageManifest = JSON.parse(fs.readFileSync(path.join(ROOT, "extensions/usage/duomu-extension.json"), "utf8"));
  const extResp = {
    trigger: "/ai",
    default_trigger: "/ai",
    footer: "",
    default_footer: "{agent}",
    machines: [{ id: "", name: "hub", local: true, online: true }],
    extensions: [
      { manifest: usageManifest, setting: { id: "usage", enabled: true, config: {} }, status: { state: "ok" } },
    ],
  };

  const zhList = ctx.duomuExt.hooksList(extResp, { convs: [] }, { markets: [] });
  assert.match(zhList, /订阅用量/);
  assert.match(zhList, /唤起与回复/);
  assert.match(zhList, /扩展市场/);
  const zhReply = ctx.duomuExt.replyPage(extResp);
  assert.match(zhReply, /他人定向唤起/);
  assert.match(zhReply, /name="other_trigger"/);
  assert.match(zhReply, /name="other_trigger_enabled"/);

  I.setLang("en");
  const enList = ctx.duomuExt.hooksList(extResp, { convs: [] }, { markets: [] });
  assert.match(enList, /Subscription Usage/);
  assert.match(enList, /Triggers &amp; Replies/);
  assert.match(enList, /Extension Marketplace/);
  assert.doesNotMatch(enList, /[\u4e00-\u9fff]/);

  const enPage = ctx.duomuExt.extPage(extResp.extensions[0], extResp, null, { convs: [] });
  assert.match(enPage, /Actions for Agents/);
  assert.match(enPage, /Settings/);
  assert.doesNotMatch(enPage, /[\u4e00-\u9fff]/);

  const enReply = ctx.duomuExt.replyPage(extResp);
  assert.match(enReply, /Trigger prefix/);
  assert.match(enReply, /Directed triggers from others/);
  assert.match(enReply, /Trigger prefix for others/);
  assert.match(enReply, /Reply footer/);
  assert.doesNotMatch(enReply, /[\u4e00-\u9fff]/);

  const enMarkets = ctx.duomuExt.marketsHTML({ markets: [] });
  assert.match(enMarkets, /Add marketplace/);
  assert.doesNotMatch(enMarkets, /[\u4e00-\u9fff]/);

  const botView = {
    manifest: { id: "lark-bot", name: "Feishu Bot", label: "Feishu Bot", runtime: { builtin: "lark-bot" }, contributes: { connector: { id: "lark-bot", login: "qr", capabilities: ["multi_bot"] } } },
    setting: { id: "lark-bot", enabled: true, config: {} },
    proc: { state: "running" },
    status: { state: "ok", bots: [{ id: "b1", name: "OpsBot", state: "ok", mode: "create" }] },
  };
  const enBotPage = ctx.duomuExt.extPage(botView, { ...extResp, extensions: [botView] }, null, { convs: [] }, {});
  assert.match(enBotPage, /1 connected/);
  assert.match(enBotPage, /Add bot/);
  assert.doesNotMatch(enBotPage, /[\u4e00-\u9fff]/);
});

test("Phase 3: inbox channels, filters, conversation dock, docs, github, and messages switch live", () => {
  const { ctx, I, run } = createEnv("zh");
  for (const f of ["icons.js", "machines.js", "markdown.js", "inbox-emoji.js", "inbox-message.js", "inbox-group-receipts.js", "inbox-lark-render.js", "inbox-lark.js", "lark-doc-icons.js", "inbox-docs.js", "inbox-list.js", "inbox-github-read.js", "inbox-history.js", "ext-conv.js", "ext-inbox.js", "ext.js", "workbench-messages.js"]) run(f);
  ctx.duomuInboxLark.init(esc);
  ctx.duomuExt.init({ esc, hhmm: () => "10:30", calendarDate: () => "Dec 8", fullTime: () => "2026-12-08 10:30", md: esc, workerHref: () => "" });

  const conv = {
    id: "larkx:c1", ext: "larkx", label: "飞书", chat: "c1", name: "Alpha Team",
    kind: "group", unread: 2, at_me: true, on: true, handler: "collie",
    last_at: "2026-12-08T02:30:00Z", preview: "hello", send_as: "self",
  };
  const inboxData = { trigger: "/ai", convs: [conv] };
  const detail = { conv, msgs: [{ id: "m1", at: "2026-12-08T02:30:00Z", sender_name: "Alex", text: "Ping" }], outbox: {} };

  const ghRead = ctx.duomuGitHubRead.bind(
    { addEventListener() {}, querySelector: () => null },
    { data: () => ({ items: [] }), api: async () => ({}), ask: async () => true, toast() {}, busy() {}, redraw() {}, refresh() {} },
  );
  const zhInbox = ctx.duomuExt.inboxHTML(inboxData, conv.id, detail, "larkx", "", { helpOpen: true });
  assert.match(zhInbox, /全部已读/);
  assert.match(zhInbox, /AI 帮回/);
  assert.match(ghRead.swipe, /标为已读/);

  I.setLang("en");
  const enInbox = ctx.duomuExt.inboxHTML(inboxData, conv.id, detail, "larkx", "", { helpOpen: true });
  assert.match(enInbox, /Read all/);
  assert.match(enInbox, /AI draft/);
  assert.match(enInbox, /Send to Duomu/);
  assert.match(enInbox, /Feishu/);
  assert.doesNotMatch(enInbox, /[\u4e00-\u9fff]/);

  // Live getters on inbox-github-read.js
  assert.match(ghRead.swipe, /Mark read/);
  assert.doesNotMatch(ghRead.swipe, /[\u4e00-\u9fff]/);
  assert.match(ghRead.action, /Mark read/);
  assert.doesNotMatch(ghRead.action, /[\u4e00-\u9fff]/);
  assert.match(ghRead.badge, /Unread/);
  assert.doesNotMatch(ghRead.badge, /[\u4e00-\u9fff]/);

  // Rich message & history rendering in English
  const calCard = ctx.duomuInboxMessage.render({ kind: "calendar", title: "" });
  assert.match(calCard, /Event/);
  assert.doesNotMatch(calCard, /[\u4e00-\u9fff]/);
  const docAi = ctx.duomuInboxHistory.docAIHeader({ detail: { doc: { ai: { available: true, enabled: false } } }, settingsOpen: false, busy: false });
  assert.match(docAi, /Chat settings/);
  assert.doesNotMatch(docAi, /[\u4e00-\u9fff]/);

  // Docs rendering in English
  const docHtml = ctx.duomuInboxDocs.render({
    conv: { id: "larkx:doc1", ext: "larkx", kind: "doc", name: "API Spec", doc_type: "docx", unread: 1 },
    msgs: [],
  });
  assert.match(docHtml, /Doc comments/);
  assert.doesNotMatch(docHtml, /[\u4e00-\u9fff]/);
});

test("Phase 3: workbench proxies, shell, today data/status/views, messages, and tools switch live", () => {
  const { ctx, I, run } = createEnv("zh");
  for (const f of ["icons.js", "markdown.js", "inbox-emoji.js", "ext-conv.js", "ext-inbox.js", "ext.js", "workbench-views.js", "workbench-shell.js", "workbench-triage.js", "workbench-snooze.js", "workbench-today-data.js", "workbench-today-status.js", "workbench-today.js", "workbench-text.js", "workbench-readouts.js", "workbench-tools.js", "workbench-add.js", "workbench-messages.js", "workbench-edit.js", "workbench.js"]) run(f);

  const views = ctx.duomuWorkbenchViews.mount({ api: async () => ({}), esc, ico: () => "" });

  // zh checks
  assert.equal(ctx.duomuWorkbench.LINKS["auto:events"][2], "自动化 · 事件");
  assert.equal(ctx.duomuWorkbench.SHARE.keep, "每天存档");
  assert.equal(ctx.duomuWorkbenchShell.pages[""], "今天");
  assert.equal(views.states.offline, "所在电脑不在线，恢复后会自动更新");
  assert.equal(ctx.duomuWorkbenchMessages.emptyText("need"), "没有需要看的消息");

  // Live switch to en
  I.setLang("en");
  assert.equal(ctx.duomuWorkbench.LINKS["auto:events"][2], "Automation · Events");
  assert.equal(ctx.duomuWorkbench.SHARE.keep, "Save daily");
  assert.equal(ctx.duomuWorkbenchShell.pages[""], "Today");
  assert.equal(ctx.duomuWorkbenchShell.pages["_/messages"], "Messages");
  assert.equal(views.states.offline, "Its computer is offline. Updates resume when it's back");
  assert.doesNotMatch(ctx.duomuWorkbenchMessages.emptyText("need"), /[\u4e00-\u9fff]/);

  // workbench-today-data preserves language-independent fields & translates labels
  const now = new Date();
  const snap = {
    pending: [{ id: "p1", summary: "Approve deploy?", at: now.toISOString(), options: ["Ship", "Wait"] }],
    entries: [{ id: "e1", role: "event", tone: "error", ref: "build-bot", text: "Deploy check failed", at: now.toISOString() }],
    workers: [{ name: "build-bot", created_at: now.toISOString() }],
    router: { alive: true },
    machines: [{ id: "", name: "hub", local: true, online: true }],
    activity: [],
    inboxAttention: [],
    sessionReplies: [],
  };
  const timers = [{ text: "Morning check", enabled: true, next_run: new Date(now.getTime() + 3600e3).toISOString() }];
  const agenda = ctx.duomuWorkbenchTodayData.agendaItems(snap, timers, now, true);
  assert.equal(agenda.ordered.some((r) => r.sourceKind === "timer" && r.source === "Timer"), true);
  assert.doesNotMatch(JSON.stringify(agenda.ordered), /[\u4e00-\u9fff]/);
  const dayStart = new Date(now.getFullYear(), now.getMonth(), now.getDate());
  const dayEnd = new Date(dayStart.getTime() + 86400e3);
  const outcomes = ctx.duomuWorkbenchTodayData.outcomeItems(
    snap,
    [{ name: "tasks/report.md", text: "# Build report\nAll green", mod: now.toISOString() }],
    dayStart,
    dayEnd,
  );
  assert.equal(outcomes[0].outcomeKind, "closed");
  assert.equal(outcomes[0].tag, "Closed");
  assert.doesNotMatch(outcomes[0].tag, /[\u4e00-\u9fff]/);

  // workbench-today-status renders English without CJK
  const statusHtml = ctx.duomuWorkbenchTodayStatus.render({
    esc,
    ico: () => "",
    rows: agenda.ordered,
    pending: agenda.pending,
    state: snap,
    now,
    outcomes,
    filesState: { items: [] },
    detail: {},
  });
  assert.match(statusHtml, /Confirm &amp; Reply|Inbox|Needs attention|Activity|Results/);
  assert.doesNotMatch(statusHtml, /[\u4e00-\u9fff]/);
});

test("Phase 3: web/index.html static workbench & github-settings markup carries data-i18n attributes", () => {
  const html = fs.readFileSync(path.join(WEB_DIR, "index.html"), "utf8");
  for (const key of [
    "wb.title", "wb.searchPh", "wb.shareLabel", "wb.hubLoginHint",
    "wb.moveUp", "gh.settingsTitle", "gh.settingsRepos", "gh.settingsSync",
  ]) {
    assert.ok(html.includes(`"${key}"`), `web/index.html missing data-i18n key ${key}`);
  }
});

test("Phase 3: AI/Duomu quick prompts stay unchanged in en while UI labels and wb built-in shortcuts localize", () => {
  const { ctx, I, run } = createEnv("en");
  for (const f of ["icons.js", "machines.js", "markdown.js", "inbox-emoji.js", "inbox-message.js", "inbox-group-receipts.js", "inbox-lark-render.js", "inbox-lark.js", "lark-doc-icons.js", "ext-conv.js", "ext-inbox.js", "ext.js", "workbench-messages.js"]) run(f);
  ctx.duomuInboxLark.init(esc);
  ctx.duomuExt.init({ esc, hhmm: () => "10:30", calendarDate: () => "Dec 8", fullTime: () => "2026-12-08 10:30", md: esc, workerHref: () => "" });

  const conv = { id: "larkx:c1", ext: "larkx", label: "飞书", chat: "c1", name: "Ops", kind: "dm", send_as: "self" };
  const aiDock = ctx.duomuExt.convHTML({ conv, msgs: [] }, "/ai", { composerMode: "ai" });
  assert.match(aiDock, /data-conv-ai-quick="先回复收到，告知我会跟进">Acknowledge</);
  const duomuDock = ctx.duomuExt.convHTML({ conv, msgs: [] }, "/ai", { composerMode: "collie" });
  assert.match(duomuDock, /data-conv-duomu-quick="帮我总结这个会话的重点结论和待办">Summarize</);

  // Workbench built-in shortcut/group titles localize in en while custom titles remain untouched
  assert.equal(I.localizeWbModuleTitle({ kind: "link", url: "devices:machines", title: "电脑" }), "Computers");
  assert.equal(I.localizeWbModuleTitle({ kind: "link", url: "auto:inbox", title: "收件箱" }), "Inbox");
  assert.equal(I.localizeWbModuleTitle({ kind: "link", url: "devices:machines", title: "My Mac" }), "My Mac");
  assert.equal(I.localizeWbGroupTitle({ id: "fav", title: "收藏" }), "Favorites");
  assert.equal(I.localizeWbGroupTitle({ id: "collie", title: "工作" }), "Work");
  assert.equal(I.localizeWbGroupTitle({ id: "collie", title: "Duomu" }), "Duomu");
  assert.equal(I.localizeWbGroupTitle({ id: "collie", title: "自定义" }), "自定义");
  assert.equal(I.localizeWbGroupTitle({ id: "life", title: "生活" }), "生活");
  assert.equal(I.canonicalWbLinkTitle("auto:events"), "事件");

  // Switching back to zh also maps previously saved default English link titles cleanly
  I.setLang("zh");
  assert.equal(I.localizeWbModuleTitle({ kind: "link", url: "auto:events", title: "Events" }), "事件");
  assert.equal(I.localizeWbModuleTitle({ kind: "link", url: "auto:events", title: "My Events" }), "My Events");
  assert.equal(I.localizeWbGroupTitle({ id: "collie", title: "工作" }), "工作");
});
