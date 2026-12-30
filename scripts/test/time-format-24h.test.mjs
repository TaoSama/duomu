import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const webPath = (name) => new URL(`../../web/${name}`, import.meta.url);
const readWeb = (name) => readFileSync(webPath(name), "utf8");

function section(file, start, end) {
  const src = readWeb(file);
  const from = src.indexOf(start);
  const to = src.indexOf(end, from);
  assert.ok(from >= 0 && to > from, `${file}: missing section ${start} .. ${end}`);
  return src.slice(from, to);
}

const NO_12H_RE = /\b(?:AM|PM|a\.m\.|p\.m\.)\b|上午|下午|凌晨|中午|晚上|傍晚/i;
const NO_24H_BUG_RE = /\b24:\d{2}/;

function assert24h(text, label) {
  assert.doesNotMatch(text, NO_12H_RE, `${label} must not contain 12h meridiem: ${text}`);
  assert.doesNotMatch(text, NO_24H_BUG_RE, `${label} must not emit 24:xx at midnight: ${text}`);
}

function makeLocaleContext(locale, now) {
  const BaseDate = Date;
  class FixedDate extends BaseDate {
    constructor(...args) {
      super(...(args.length ? args : [now.getTime()]));
    }
    static now() { return now.getTime(); }
    toLocaleString(loc, opts) { return super.toLocaleString(loc || locale, opts); }
    toLocaleTimeString(loc, opts) { return super.toLocaleTimeString(loc || locale, opts); }
  }
  class FixedDateTimeFormat extends Intl.DateTimeFormat {
    constructor(loc, opts) {
      const resolved = Array.isArray(loc) && loc.length === 0 ? locale : (loc || locale);
      super(resolved, opts);
    }
  }
  return {
    Date: FixedDate,
    Intl: { DateTimeFormat: FixedDateTimeFormat, NumberFormat: Intl.NumberFormat },
    DuomuI18n: {
      locale: () => locale,
      isEn: () => locale.startsWith("en"),
      t: (_k, vars, zh) => (vars ? String(zh || "").replace(/\{(\w+)\}/g, (_, m) => vars[m] ?? "") : (zh || "")),
    },
  };
}

for (const locale of ["en-US", "zh-CN"]) {
  test(`app-core & Feishu inbox/conv/topic cards always use 24h (${locale})`, () => {
    const now = new Date(2026, 11, 9, 15, 0, 0);
    const midnight = new Date(2026, 11, 9, 0, 5, 0);
    const afternoon = new Date(2026, 11, 9, 14, 54, 0);
    const lateNight = new Date(2026, 11, 9, 23, 59, 0);
    const prevDay = new Date(2026, 11, 8, 14, 54, 0);

    const base = makeLocaleContext(locale, now);
    const ctx = vm.createContext({
      ...base,
      URL,
      window: {
        duomuIcons: { svg: () => "" },
        duomuLarkDocIcons: { svg: () => "" },
        duomuInboxEmoji: { text: (t) => String(t ?? ""), button: () => "" },
        addEventListener() {},
      },
      document: { addEventListener() {} },
    });
    for (const file of ["markdown.js", "rich-content.js", "inbox-message.js", "inbox-lark-render.js", "inbox-lark.js", "ext-conv.js", "ext-inbox.js", "ext.js"]) {
      vm.runInContext(readWeb(file), ctx);
    }
    ctx.duomuInboxMessage = ctx.window.duomuInboxMessage;
    ctx.duomuInboxLark = ctx.window.duomuInboxLark;
    const format = vm.runInContext(
      section("app-core.js", "  const HHMM", "  // ───────────────────────────── icons") +
      "({ hhmm, calendarDate, sepTime, fullTime, when });",
      ctx,
    );

    assert.equal(format.hhmm(midnight), "00:05");
    assert.equal(format.hhmm(afternoon), "14:54");
    assert.equal(format.hhmm(lateNight), "23:59");
    for (const d of [midnight, afternoon, lateNight, prevDay]) {
      assert24h(format.hhmm(d), `hhmm(${d.toISOString()})`);
      assert24h(format.sepTime(d), `sepTime(${d.toISOString()})`);
      assert24h(format.fullTime(d), `fullTime(${d.toISOString()})`);
      assert24h(format.when(d), `when(${d.toISOString()})`);
    }
    assert.ok(format.fullTime(midnight).includes("00:05"), format.fullTime(midnight));
    assert.ok(format.fullTime(afternoon).includes("14:54"), format.fullTime(afternoon));

    const ext = ctx.window.duomuExt;
    ext.init({ ...format, esc: String, md: String, workerHref: () => "" });
    ctx.window.duomuInboxLark.init(String);

    // Feishu DM conversation bubble (matches screenshot area: "02:54 PM" -> "14:54")
    const conv = { id: "larkx:oc_demo", ext: "larkx", chat: "oc_demo", label: "飞书", name: "测试会话", kind: "dm", send_as: "self" };
    const html = ext.convHTML({
      conv,
      msgs: [
        { id: "m1", at: midnight.toISOString(), text: "msg-midnight", sender_name: "甲", mine: false },
        { id: "m2", at: afternoon.toISOString(), text: "msg-1454", sender_name: "你", mine: true },
        { id: "m3", at: lateNight.toISOString(), text: "msg-2359", sender_name: "甲", mine: false },
      ],
    }, "/ai", {});
    assert.ok(html.includes(`>${"00:05"}</time>`), `expected 00:05 in convHTML: ${html}`);
    assert.ok(html.includes(`>${"14:54"}</time>`), `expected 14:54 in convHTML: ${html}`);
    assert.ok(html.includes(`>${"23:59"}</time>`), `expected 23:59 in convHTML: ${html}`);
    assert24h(html, `Feishu convHTML (${locale})`);

    // Feishu inbox list row timestamp
    assert.equal(ext.shortTime(midnight), "00:05");
    assert.equal(ext.shortTime(afternoon), "14:54");
    assert.equal(ext.shortTime(lateNight), "23:59");

    // Feishu topic card clock
    const topicHTML = ctx.window.duomuInboxLark.topicFeed(
      [{ id: "t1", thread_id: "th1", at: afternoon.toISOString(), sender_name: "甲", text: "话题正文" }],
      conv,
      {},
      () => "",
      format.hhmm,
      () => "",
      "all",
    );
    assert.ok(topicHTML.includes("<time>14:54</time>"), topicHTML);
    assert24h(topicHTML, `Feishu topicFeed (${locale})`);
  });

  test(`Feishu rich link card and calendar card use 24h (${locale})`, () => {
    const now = new Date(2026, 11, 9, 15, 0, 0);
    const midnight = new Date(2026, 11, 9, 0, 5, 0);
    const start = new Date(2026, 11, 9, 14, 30, 0);
    const end = new Date(2026, 11, 9, 16, 0, 0);
    const nextDayEnd = new Date(2026, 11, 10, 0, 15, 0);

    const base = makeLocaleContext(locale, now);
    const ctx = vm.createContext({
      ...base,
      URL,
      window: {
        duomuIcons: { svg: () => "" },
        duomuLarkDocIcons: { svg: () => "" },
        addEventListener() {},
      },
      document: { addEventListener() {} },
    });
    for (const file of ["markdown.js", "rich-content.js", "inbox-emoji.js", "inbox-message.js"]) {
      vm.runInContext(readWeb(file), ctx);
    }
    const { render } = ctx.window.duomuInboxMessage;

    const linkHtml = render({
      kind: "post",
      nodes: [{
        kind: "link-card",
        url: "https://example.feishu.cn/docx/abc",
        text: "设计评审文档",
        tone: "docx",
        name: "张三",
        updated_at: midnight.toISOString(),
      }, {
        kind: "link-card",
        url: "https://example.feishu.cn/docx/def",
        text: "需求文档",
        tone: "docx",
        name: "李四",
        updated_at: start.toISOString(),
      }],
    });
    assert.ok(linkHtml.includes("00:05"), linkHtml);
    assert.ok(linkHtml.includes("14:30"), linkHtml);
    assert24h(linkHtml, `link-card (${locale})`);

    const sameDayCal = render({
      kind: "calendar",
      title: "方案评审",
      start: start.toISOString(),
      end: end.toISOString(),
    });
    assert.ok(sameDayCal.includes("14:30"), sameDayCal);
    assert.ok(sameDayCal.includes("16:00"), sameDayCal);
    assert24h(sameDayCal, `same-day calendar (${locale})`);

    const crossDayCal = render({
      kind: "calendar",
      title: "跨夜值班",
      start: start.toISOString(),
      end: nextDayEnd.toISOString(),
    });
    assert.ok(crossDayCal.includes("14:30"), crossDayCal);
    assert.ok(crossDayCal.includes("00:15"), crossDayCal);
    assert24h(crossDayCal, `cross-day calendar (${locale})`);
  });

  test(`diagnostics render and copyReport use 24h (${locale})`, () => {
    const now = new Date(2026, 11, 9, 15, 0, 0);
    const midnight = new Date(2026, 11, 9, 0, 5, 9);
    const afternoon = new Date(2026, 11, 9, 14, 54, 7);

    const base = makeLocaleContext(locale, now);
    const ctx = vm.createContext({
      ...base,
      window: { duomuIcons: { svg: () => "" } },
    });
    vm.runInContext(readWeb("diagnostics.js"), ctx);
    const { render, copyReport } = ctx.window.duomuDiagnostics;

    for (const [d, hhmm, hms] of [[midnight, "00:05", "00:05:09"], [afternoon, "14:54", "14:54:07"]]) {
      const report = { at: d.toISOString(), ms: 1200, checks: [{ id: "heartbeat", state: "ok", value: "20 ms" }] };
      const html = render({ name: "hub", online: true }, { report, open: new Set() }, { esc: String, bytesText: String, updateCmd: "" });
      assert.ok(html.includes(hhmm), html);
      assert24h(html, `diagnostics.render (${locale})`);

      const copied = copyReport("hub", report);
      assert.ok(copied.includes(hms), copied);
      assert24h(copied, `diagnostics.copyReport (${locale})`);
    }
  });

  test(`workbench-views data time uses 24h for today and prior days (${locale})`, async () => {
    const now = new Date(2026, 11, 9, 15, 0, 0);
    const midnight = new Date(2026, 11, 9, 0, 5, 9);
    const yesterday = new Date(2026, 11, 8, 14, 54, 7);

    const base = makeLocaleContext(locale, now);
    const main = { innerHTML: "", contains: () => false, querySelector: () => null, querySelectorAll: () => [] };
    const ctx = vm.createContext({
      ...base,
      window: {},
      document: { querySelector: () => ({ open: false }) },
      AbortController,
      setInterval: () => 0,
      clearInterval() {},
    });
    ctx.window.addEventListener = ctx.document.addEventListener = () => {};
    for (const file of ["time.js", "workbench-reading.js", "workbench-cards.js", "workbench-views.js"]) vm.runInContext(readWeb(file), ctx);

    for (const [d, expectedDisplay, expectedTitle] of [
      [midnight, "14 小时前", "00:05:09"],
      [yesterday, "1 天前", "14:54:07"],
    ]) {
      const views = ctx.window.duomuWorkbenchViews.mount({
        esc: (x) => String(x ?? ""),
        api: () => Promise.resolve({ state: "ready", view: { updated_at: d.toISOString(), sections: [] } }),
      });
      views.showExtension({ id: "ext:demo", title: "Demo" }, main);
      await new Promise(setImmediate);
      assert.ok(main.innerHTML.includes(`${expectedDisplay}</time>`), main.innerHTML);
      assert.ok(main.innerHTML.includes(expectedTitle), main.innerHTML);
      assert24h(main.innerHTML, `workbench-views (${locale})`);
    }
  });

  test(`file-quotes timeLabel and delivery receiptDetailTime use 24h without 24:xx (${locale})`, () => {
    const now = new Date(2026, 11, 9, 15, 0, 0);
    const midnight = new Date(2026, 11, 9, 0, 5, 9);
    const afternoon = new Date(2026, 11, 9, 14, 54, 7);

    const base = makeLocaleContext(locale, now);
    const fqCtx = vm.createContext({
      ...base,
      duomuMarkdown: { esc: String },
      duomuHTMLSelection: { headingOf() {}, matchHTML() {}, validSelection() {} },
    });
    const timeLabel = vm.runInContext(
      section("file-quotes.js", "  const timeLabel", "  const fileKey") + "timeLabel;",
      fqCtx,
    );
    assert.equal(timeLabel(midnight), "00:05");
    assert.equal(timeLabel(afternoon), "14:54");
    assert24h(timeLabel(midnight), `file-quotes midnight (${locale})`);
    assert24h(timeLabel(afternoon), `file-quotes afternoon (${locale})`);

    const rcptCtx = vm.createContext({ ...base });
    const receiptDetailTime = vm.runInContext(
      section("app-main-chat-receipts.js", "  const receiptDetailTime", "  const receiptActions") + "receiptDetailTime;",
      rcptCtx,
    );
    assert.equal(receiptDetailTime(midnight), "00:05:09");
    assert.equal(receiptDetailTime(afternoon), "14:54:07");
    assert24h(receiptDetailTime(midnight), `receiptDetailTime midnight (${locale})`);
    assert24h(receiptDetailTime(afternoon), `receiptDetailTime afternoon (${locale})`);

    const wbCtx = vm.createContext({
      ...base,
      tx: (_k, zh, vars) => (vars ? String(zh || "").replace(/\{(\w+)\}/g, (_, m) => vars[m] ?? "") : (zh || "")),
      esc: String,
      icon: () => "",
      host: () => "example.com",
      SHARE: { keep: "保留" },
      views: { frameHTML: () => "" },
      FRAME_SANDBOX: "",
      FRAME_ALLOW: "",
    });
    const pageHTML = vm.runInContext(
      section("workbench.js", "    function pageHTML(", "    function render(") + "pageHTML;",
      wbCtx,
    );
    for (const [d, expected] of [[midnight, "00:05:09"], [afternoon, "14:54:07"]]) {
      const html = pageHTML({ title: "Docs", url: "https://example.com", share: "keep", snap_at: d.toISOString() });
      assert.ok(html.includes(expected), html);
      assert24h(html, `workbench.pageHTML (${locale})`);
    }
  });
}

test("web/*.js has no hour12:false or 12h Date formatting regressions", () => {
  const webDir = new URL("../../web/", import.meta.url);
  for (const name of readdirSync(webDir)) {
    if (!name.endsWith(".js")) continue;
    const src = readWeb(name);
    assert.doesNotMatch(src, /\bhour12\s*:\s*false\b/, `${name}: use hourCycle: "h23" instead of hour12: false`);
    // Every Intl.DateTimeFormat / toLocaleTimeString with `hour:` must specify hourCycle: "h23".
    for (const m of src.matchAll(/(?:Intl\.DateTimeFormat|toLocaleTimeString)\s*\([^;{}]*\{[^}]*\bhour\s*:[^}]*\}/g)) {
      assert.match(m[0], /\bhourCycle\s*:\s*["']h23["']/, `${name}: missing hourCycle: "h23" in ${m[0]}`);
    }
    // Every Date.prototype.toLocaleString(...) call must specify hourCycle: "h23".
    for (const m of src.matchAll(/(?:new Date\([^)]*\)|\bat)\.toLocaleString\([^;]+/g)) {
      assert.match(m[0], /\bhourCycle\s*:\s*["']h23["']/, `${name}: missing hourCycle: "h23" in ${m[0]}`);
    }
  }
});
