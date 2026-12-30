// Unit tests for web/workbench-collage.js (fused-v3 Bento Collage, all user modules preserved,
// pastel washes, hero pinning, filtering, quick peek, and bilingual document.title).
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

function loadCollage(lang = "zh") {
  const ctx = vm.createContext({
    window: {},
    globalThis: {},
    URL,
    Intl,
  });
  ctx.globalThis = ctx;
  for (const file of ["i18n.js", "i18n-core.js", "i18n-workbench.js", "icons.js", "time.js", "workbench-reading.js", "workbench-cards.js", "workbench-collage.js"]) {
    vm.runInNewContext(readFileSync(new URL(`../../web/${file}`, import.meta.url), "utf8"), ctx);
  }
  ctx.DuomuI18n.setLang(lang, { persist: false, notify: false });
  return ctx;
}

test("workbench-collage renders all user modules (web, extension, link) without dropping any", () => {
  const ctx = loadCollage("zh");
  const { renderOverview } = ctx.window.duomuWorkbenchCollage;
  const groups = [
    {
      id: "fav",
      title: "收藏",
      modules: [
        { id: "ext-reading", title: "阅读书单", kind: "extension", share: "keep", ext_view: { state: "ready", capabilities: ["render", "read", "action"] } },
        { id: "custom-site", title: "自建面板", kind: "web", url: "https://panel.example.com", embed: "iframe", share: "read" },
      ],
    },
    {
      id: "life",
      title: "生活",
      modules: [
        { id: "ledger", title: "账本", kind: "web", url: "https://ledger.example.com", embed: "tab", share: "read", sensitive: true },
        { id: "custom-tool", title: "工具箱", kind: "web", url: "https://tool.example.com", embed: "tab", share: "off" },
      ],
    },
    {
      id: "work",
      title: "工作",
      modules: [
        { id: "inbox", title: "消息", kind: "link", url: "auto:inbox", share: "off" },
        { id: "timers", title: "定时", kind: "link", url: "auto:timers", share: "off" },
        { id: "machines", title: "电脑", kind: "link", url: "devices:machines", share: "off" },
        { id: "errors", title: "事件", kind: "link", url: "auto:events", share: "off" },
      ],
    },
  ];
  const html = renderOverview({
    groups,
    title: "概览",
    dateText: "12 月 28 日 · 周一",
    options: {
      moduleViews: {
        "ext-reading": {
          summary: "本月在读 2 本",
          sections: [{ rows: [{ kind: "metric", label: "岛屿的形状", value: "3 / 5 本", trend: [2, 3, 5], action: { id: "mark-read", label: "标记读完" } }] }],
        },
      },
      moduleMetrics: { errors: { label: "今日错误", value: "1", tone: "bad", kind: "metric" } },
      linkFigures: {
        "auto:inbox": [{ label: "未读会话", value: "4" }],
        "auto:timers": [{ label: "今日定时", value: "3" }],
        "devices:machines": [{ label: "电脑在线", value: "3 / 3" }],
      },
      cards: (id) => ({
        "ext-reading": { state: "ready", at: new Date().toISOString(), metrics: [{ label: "本月读完", value: "3 / 5 本", trend: [2, 3, 5] }] },
        "custom-site": { state: "ready", at: new Date().toISOString(), metrics: [{ label: "可用率", value: "99.9%" }] },
        ledger: { state: "empty", metrics: [{ key: "records", label: "记录", value: "0" }] },
        "custom-tool": { state: "unset" },
      })[id],
      collie: { running: 2, pending: 1, href: "#/duomu" },
    },
    state: { groupFilter: "all", peekModId: "ext-reading", heroId: "ext-reading" },
    esc: (s) => String(s ?? ""),
    ico: (n) => `<svg data-ico="${n}"></svg>`,
    icon: (m) => `<span data-mod-ico="${m.id}"></span>`,
    href: (m) => (m.url === "auto:inbox" ? "#/wb/_/messages" : "#/wb/" + m.id),
    linkAttr: (m) => (m.kind === "link" && m.url !== "auto:inbox" ? ` data-wb-link="${m.url}"` : ""),
    host: (u) => { try { return new URL(u).host; } catch { return ""; } },
    share: { off: "不给", read: "按需读", keep: "沉淀" },
    links: {
      "auto:inbox": ["auto", "inbox", "自动化 · 收件箱"],
      "auto:timers": ["auto", "timers", "自动化 · 定时"],
      "devices:machines": ["devices", "machines", "设备 · 电脑"],
    },
    states: {},
    modTitle: (m) => m.title,
    grpTitle: (g) => g.title,
    moduleReading: (_m, metric) => metric.value,
    duomuStatusHTML: (c) => `<div class="wb-duomu-status">${c.running}/${c.pending}</div>`,
  });

  // All 4 primary modules rendered as Bento tiles + 3 link modules (incl. auto:inbox) as shortcut cards.
  assert.match(html, /data-wb-tile="ext-reading"/);
  assert.match(html, /data-wb-tile="custom-site"/);
  assert.match(html, /data-wb-tile="ledger"/);
  assert.match(html, /data-wb-tile="custom-tool"/);
  assert.match(html, /data-wb-shortcut="inbox"/);
  assert.match(html, /data-wb-shortcut="timers"/);
  assert.match(html, /data-wb-shortcut="machines"/);
  // Hero has quick peek, primary action, meter, sparkline, and expanded peek panel right after hero.
  assert.match(html, /class="wb-tile is-hero is-peeked" /);
  assert.match(html, /data-wb-collage-action="mark-read"/);
  assert.match(html, /class="wb-fig-spark"/);
  assert.match(html, /data-wb-peek-panel="ext-reading"/);
  assert.ok(
    html.indexOf('data-wb-peek-panel="ext-reading"') < html.indexOf('data-wb-tile="custom-site"'),
    "quick peek panel is placed immediately after hero tile before remaining tiles",
  );
  // A card says its own figures and state; what it cannot show names a way to fix it.
  const tile = (id) => html.slice(html.indexOf(`data-wb-tile="${id}"`)).split("</article>")[0];
  assert.match(tile("custom-site"), /可用率[\s\S]*<b>99\.9<\/b><span>%<\/span>/);
  assert.match(tile("ledger"), /<b>0<\/b>/);
  assert.match(tile("ledger"), /还没有记录/);
  assert.match(tile("custom-tool"), /还没连接数据[\s\S]*data-wb-edit="custom-tool" data-wb-field="feed">去连接/);
  assert.match(html, /data-wb-shortcut="errors"[\s\S]*?今日错误[\s\S]*?data-tone="bad"><b>1<\/b>/, "a target without its own set keeps its one figure");
  assert.match(html, /data-wb-shortcut="inbox"[\s\S]*?未读会话[\s\S]*?<b>4<\/b>/);
});

test("workbench-collage supports group and Agent-readable filters and English mode with zero Han chars", () => {
  const ctx = loadCollage("en");
  const { renderOverview } = ctx.window.duomuWorkbenchCollage;
  const groups = [
    {
      id: "fav",
      title: "Favorites",
      modules: [
        { id: "m1", title: "Reading", kind: "web", url: "https://read.example.com", embed: "tab", share: "keep" },
        { id: "m2", title: "Router", kind: "web", url: "https://router.example.com", embed: "tab", share: "off" },
      ],
    },
  ];
  const html = renderOverview({
    groups,
    title: "Overview",
    dateText: "Mon, Dec 28",
    options: { cards: (id) => id === "m1" ? { state: "ready", at: new Date().toISOString(), metrics: [{ label: "Read", value: "3 books" }] } : undefined },
    state: { groupFilter: "agent", peekModId: "", heroId: "" },
    esc: (s) => String(s ?? ""),
    ico: () => "",
    icon: () => "",
    href: (m) => "#/wb/" + m.id,
    linkAttr: () => "",
    host: (u) => new URL(u).host,
    share: { off: "Off", read: "On demand", keep: "Archive" },
    links: {},
    states: {},
    modTitle: (m) => m.title,
    grpTitle: (g) => g.title,
    moduleReading: (_m, metric) => metric.value,
    duomuStatusHTML: () => "",
  });

  assert.match(html, /data-wb-tile="m1"/);
  assert.doesNotMatch(html, /data-wb-tile="m2"/);
  assert.doesNotMatch(html, /[\u4e00-\u9fff]/, "EN collage HTML must contain zero Han characters");
});

test("only pages the hub matched to an extension share its card, and stepping follows what is shown", () => {
  const { companions } = loadCollage().window.duomuWorkbenchCards;
  const { visibleCards } = loadCollage().window.duomuWorkbenchCollage;
  const web = (id, more) => ({ id, title: "Meter", kind: "web", share: "off", ...more });
  const view = (id, more) => ({ id, title: "Meter", kind: "extension", share: "off", ...more });
  assert.equal(companions([web("a"), web("b"), view("v")]).size, 0, "a name does not make one site of two");
  assert.deepEqual([...companions([web("a"), web("b"), view("v", { open_web_id: "b" })])].map(String), ["v,b"]);
  assert.equal(companions([web("b", { feed: "https://x.example.com" }), view("v", { open_web_id: "b" })]).size, 0);

  const groups = [
    { id: "one", modules: [web("gateway"), view("v", { open_web_id: "page" }), web("trips")] },
    { id: "two", modules: [web("page"), { id: "l", kind: "link", url: "auto:inbox", share: "off" }] },
  ];
  const cards = (id) => id === "v" ? { metrics: [{ label: "T", value: "1" }] } : undefined;
  const step = (state) => { const { shown, hero } = visibleCards(groups, state, cards); return shown[(shown.indexOf(hero) + 1) % shown.length].id; };
  assert.equal(visibleCards(groups, {}, cards).hero.id, "v", "the first card with figures leads");
  assert.equal(step({}), "trips", "the first press moves on from the card on top");
  assert.equal(step({ heroId: "trips" }), "gateway", "and never lands on the hidden page");
  assert.equal(visibleCards(groups, { groupFilter: "two" }, cards).shown.map((m) => m.id).join(), "v");
});
