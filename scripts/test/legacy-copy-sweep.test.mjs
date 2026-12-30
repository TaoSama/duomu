import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import vm from "./page-vm.mjs";

const ROOT = path.resolve(import.meta.dirname, "../..");
const readWeb = (name) => fs.readFileSync(path.join(ROOT, "web", name), "utf8");

function makeI18n(lang) {
  const store = new Map([["duomu.lang", lang]]);
  const ctx = {
    window: {},
    globalThis: null,
    document: { documentElement: { lang: lang === "en" ? "en" : "zh-CN", dataset: {} }, querySelectorAll: () => [], querySelector: () => null },
    navigator: { language: lang, languages: [lang] },
    localStorage: { getItem: (k) => store.get(k) ?? null, setItem: (k, v) => store.set(k, String(v)) },
    Intl,
  };
  ctx.globalThis = ctx;
  for (const file of ["i18n.js", "i18n-core.js", "i18n-chat.js", "i18n-automation.js", "i18n-workbench.js"]) {
    vm.runInNewContext(readWeb(file), ctx);
  }
  return ctx.DuomuI18n;
}

function loadRegistered(file, sharedOverrides = {}, lang = "zh") {
  const i18n = makeI18n(lang);
  let exported = null;
  const shared = {
    $: () => ({ addEventListener() {}, querySelector: () => null }),
    $$: () => [],
    esc: (s) => String(s ?? "").replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;"),
    ico: (name) => `<svg data-ico="${name}"></svg>`,
    cardTitle: (_i, title) => `<span>${title}</span>`,
    sepTime: () => "09:00",
    fullTime: () => "2026-12-21 09:00",
    hhmm: () => "09:00",
    convName: (th) => th,
    wechatThreadName: (th) => th,
    sourceMark: () => "",
    SOURCE_LABEL: { chat: "对话", timer: "定时", system: "Duomu", worker: "派出的 agent" },
    ROUTER: "collie",
    KIND_LABEL: { claude: "claude", codex: "codex" },
    tx: (k, zh, vars) => i18n.t(k, vars, zh),
    sup: { workers: [] },
    autoData: { inbox: null },
    state: { machines: [], agents: [] },
    eventsSub: "events",
    view: "auto",
    autoTab: "timers",
    store: { get: () => "", set() {} },
    ...sharedOverrides,
  };
  const ctx = {
    window: {},
    globalThis: null,
    document: {
      addEventListener() {},
      querySelector: () => null,
      createElement: () => ({ addEventListener() {}, querySelector: () => null, setAttribute() {}, classList: { add() {}, remove() {}, toggle() {} } }),
    },
    location: { origin: "http://127.0.0.1:7788", hash: "#/auto/timers" },
    URLSearchParams,
    setTimeout: () => 0,
    clearTimeout: () => {},
    addEventListener() {},
    DuomuI18n: i18n,
    duomuExt: { timerChannels: () => "", label: (s) => s },
    duomuApp: {
      register(gen) {
        const it = gen(shared);
        exported = it.next().value;
        it.next();
      },
    },
  };
  ctx.globalThis = ctx;
  vm.runInNewContext(readWeb(file), ctx);
  return { exported, shared, i18n };
}

test("timersHTML maps legacy collie/router/duomu owners and targets to Duomu in zh and en", () => {
  const timers = [
    { id: "m1", spec: "daily 09:00", title: "每日检查", text: "巡检", target: "", enabled: true, next_run: "2026-12-22T09:00:00+08:00", owner: "collie" },
    { id: "m2", spec: "daily 10:00", title: "历史大写", text: "巡检", target: "collie", enabled: true, next_run: "2026-12-22T10:00:00+08:00", owner: "Collie" },
    { id: "m3", spec: "daily 11:00", title: "路由别名", text: "巡检", target: "router", enabled: true, next_run: "2026-12-22T11:00:00+08:00", owner: "router" },
    { id: "m4", spec: "daily 12:00", title: "本人创建", text: "巡检", target: "worker-a", enabled: true, next_run: "2026-12-22T12:00:00+08:00", owner: "you" },
    { id: "m5", spec: "daily 13:00", title: "CLI创建", text: "巡检", target: "", enabled: true, next_run: "2026-12-22T13:00:00+08:00", owner: "cli" },
    { id: "m6", spec: "daily 14:00", title: "普通worker名", text: "巡检", target: "collie-fix", enabled: true, next_run: "2026-12-22T14:00:00+08:00", owner: "collie-fix" },
  ];

  const zh = loadRegistered("app-timers.js", {}, "zh").exported.timersHTML(timers);
  assert.doesNotMatch(zh, /collie 设的|Collie 设的|router 设的/);
  assert.doesNotMatch(zh, /→ collie<\/span>|→ router<\/span>/);
  assert.equal((zh.match(/Duomu 设的/g) || []).length, 3);
  assert.match(zh, /你设的/);
  assert.match(zh, /cli 设的/);
  assert.match(zh, /collie-fix 设的/);
  assert.match(zh, /→ collie-fix/);
  assert.match(zh, /→ worker-a/);

  const en = loadRegistered("app-timers.js", {}, "en").exported.timersHTML(timers);
  assert.doesNotMatch(en, /Set by (?:collie|router)<\/span>/i);
  assert.equal((en.match(/Set by Duomu/g) || []).length, 3);
  assert.match(en, /Set by you/);
  assert.match(en, /Set by cli/);
  assert.match(en, /Set by collie-fix/);
});

test("events and threads views map collie/Collie/router senders, targets, and subscribers to Duomu", () => {
  const { exported } = loadRegistered("app-memory-events-timers.js", {}, "zh");
  const evHtml = exported.inboxHTML([
    { id: "t1", source: "system", thread: "chat:main", from: "collie", targets: ["collie", "worker-1"], status: "delivered", text: "a", at: "2026-12-21T09:00:00Z" },
    { id: "t2", source: "auto_pick", thread: "chat:main", from: "Collie", targets: ["router"], status: "delivered", text: "b", at: "2026-12-21T09:01:00Z" },
  ]);
  assert.doesNotMatch(evHtml, /from collie|from Collie|→ collie|→ router/);
  assert.equal((evHtml.match(/from Duomu/g) || []).length, 2);
  assert.match(evHtml, /→ Duomu, worker-1/);
  assert.match(evHtml, /→ Duomu<\/span>/);

  const thHtml = exported.threadsHTML(
    [{ id: "t:1", subscribers: ["collie", "worker-1"], last_at: "2026-12-21T09:00:00Z" }],
    { "t:1": 3 },
    {},
    new Map(),
  );
  assert.doesNotMatch(thHtml, /订阅：collie/);
  assert.match(thHtml, /订阅：Duomu, worker-1/);
});

test("decisions banner maps legacy collie/Collie/router actor and task labels to Duomu", async () => {
  let bannerText = "";
  const { exported } = loadRegistered("app-decisions.js", {
    $: (sel) => {
      if (sel === "#decided") return { hidden: true };
      if (sel === ".t") return { set textContent(v) { bannerText = v; }, get textContent() { return bannerText; } };
      if (sel === "#decided button") return { addEventListener() {} };
      return null;
    },
    api: async () => ({
      id: "e1",
      kind: "options",
      task: "collie",
      options: ["同意", "拒绝"],
      status: "done",
      answer: { choice: "同意", by: "collie" },
    }),
    replaceHash() {},
    followHash() {},
    route() {},
    jumpToEntry() {},
    narrow: () => false,
    find: () => null,
    view: "collie",
    current: "e1",
  }, "zh");
  await exported.openDecision("e1");
  assert.match(bannerText, /^Duomu · 已处理：选了「同意」（Duomu 替你选的）$/);
});

test("workbench today and triage normalize legacy collie refs, tasks, quotes, and sources", () => {
  const ctx = {
    window: {},
    globalThis: null,
    Intl,
    DuomuI18n: makeI18n("zh"),
  };
  ctx.globalThis = ctx;
  vm.runInNewContext(readWeb("workbench-text.js"), ctx);
  vm.runInNewContext(readWeb("workbench-snooze.js"), ctx);
  vm.runInNewContext(readWeb("workbench-today-data.js"), ctx);
  vm.runInNewContext(readWeb("workbench-triage.js"), ctx);

  const now = new Date("2026-12-21T10:00:00+08:00");
  const { ordered, pending } = ctx.window.duomuWorkbenchTodayData.agendaItems({
    entries: [
      { id: "e1", role: "event", tone: "error", ref: "collie", text: "Duomu 启动失败", at: "2026-12-21T09:30:00+08:00" },
      { id: "e2", role: "collie", text: "请选择方案", options: ["A", "B"], re: { who: "Collie", text: "上文" }, at: "2026-12-21T09:40:00+08:00" },
    ],
    workers: [],
    pending: [{ id: "e2", task: "Collie", summary: "请选择方案", options: ["A", "B"], at: "2026-12-21T09:40:00+08:00" }],
  }, [], now, true);

  const alert = ordered.find((r) => r.kind === "alert");
  assert.equal(alert.source, "Duomu · 事件");

  const item = pending.get("e2");
  assert.equal(item.context[0].text, "Duomu");
  assert.equal(item.quote.who, "Duomu");

  const html = ctx.window.duomuWorkbenchTriage.render({
    esc: (s) => String(s ?? ""),
    ico: () => "",
    item: { ...item, source: "Collie · 待确认", quote: { who: "Collie", text: "原句" } },
  });
  assert.doesNotMatch(html, /Collie/);
  assert.match(html, /Duomu · 待确认/);
});

test("demo fixture contains no user-visible legacy collie paths, owners, or handles", () => {
  const demo = fs.readFileSync(path.join(ROOT, "scripts/demo/demo.js"), "utf8");
  assert.doesNotMatch(demo, /owner:\s*["']collie["']/i);
  assert.doesNotMatch(demo, /dir:\s*["']~\/\.collie["']/);
  assert.doesNotMatch(demo, /router_dir:\s*["']~\/\.collie\/router["']/);
  assert.doesNotMatch(demo, /bin:\s*["']collie["']/);
  assert.doesNotMatch(demo, /@collie\b/);
});
