// How the workbench writes readings (web/workbench-reading.js).
// node --test scripts/test/workbench-reading.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "./page-vm.mjs";

process.env.TZ = "Asia/Shanghai";
const esc = (s) => String(s).replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" })[c]);
function load(lang = "zh") {
  const ctx = { TextEncoder, AbortController, AbortSignal, URLSearchParams, Date, Intl, console };
  ctx.globalThis = ctx.window = ctx;
  ctx.document = { documentElement: { lang, dataset: { lang } }, addEventListener() {} };
  for (const file of ["i18n.js", "i18n-core.js", "i18n-workbench.js", "time.js", "workbench-reading.js"]) {
    vm.runInNewContext(readFileSync(new URL("../../web/" + file, import.meta.url), "utf8"), ctx);
  }
  ctx.DuomuI18n.setLang(lang);
  return ctx;
}
const text = (html) => html.replace(/<span class="visually-hidden">.*?<\/span>/g, "").replace(/<[^>]+>/g, " ").replace(/\s+/g, " ").trim();
const NOW = Date.parse("2026-12-30T19:00:00+08:00");
const power = [
  { label: "用电 1", value: "0 kWh", date: "2026-12-29" },
  { label: "用电 2", value: "8.32 kWh", date: "2026-12-28" },
  { label: "用电 3", value: "11.50 kWh", date: "2026-12-27" },
];

test("daily figures go by the day they count, not by their place", () => {
  const zh = load().duomuWorkbenchReading, en = load("en").duomuWorkbenchReading;
  assert.equal(text(zh.figuresHTML(power, esc, { now: NOW })), "用电 昨天 0 kWh 前天 8.32 kWh 三天前 11.5 kWh");
  assert.equal(text(en.figuresHTML(power, esc, { now: NOW })), "用电 Yesterday 0 kWh 2 days ago 8.32 kWh 3 days ago 11.5 kWh");
  assert.equal(text(zh.figuresHTML([...power].reverse(), esc, { now: NOW })), "用电 三天前 11.5 kWh 前天 8.32 kWh 昨天 0 kWh");
  // The name stays for a screen reader.
  assert.equal(zh.figuresHTML(power, esc, { now: NOW }).match(/<span class="visually-hidden">用电<\/span>/g).length, 2);
});

test("days move on at midnight: non-electricity late data shows its date, while daily_electricity stays relative", () => {
  const zh = load("zh").duomuWorkbenchReading, en = load("en").duomuWorkbenchReading;
  // Without reading: "daily_electricity", even a kWh series follows main's calendar-date fallback unchanged.
  const at = (time) => text(zh.figuresHTML(power, esc, { now: Date.parse(time) }));
  assert.match(at("2026-12-30T23:59:59+08:00"), /^用电 昨天 .* 前天 .* 三天前 /);
  assert.match(at("2026-12-31T00:00:00+08:00"), /^用电 前天 .* 三天前 .* 12月27日 /);
  assert.match(at("2027-01-01T08:00:00+08:00"), /^用电 三天前 .* 2026年12月28日 /);

  // Declared daily_electricity readings never fall back to a calendar date, even at 4+ days old.
  const dailyPower = power.map((m) => ({ ...m, reading: "daily_electricity", time_zone: "Asia/Singapore" }));
  assert.equal(
    text(zh.figuresHTML(dailyPower, esc, { now: Date.parse("2027-01-01T08:00:00+08:00") })),
    "用电 三天前 0 kWh 四天前 8.32 kWh 五天前 11.5 kWh"
  );
  assert.equal(
    text(en.figuresHTML(dailyPower, esc, { now: Date.parse("2027-01-01T08:00:00+08:00") })),
    "用电 3 days ago 0 kWh 4 days ago 8.32 kWh 5 days ago 11.5 kWh"
  );
});

test("what has not arrived is said in words; a real zero stays 0", () => {
  const zh = load().duomuWorkbenchReading, en = load("en").duomuWorkbenchReading;
  for (const value of ["", undefined, "暂无数据", "unavailable"]) {
    const html = zh.figuresHTML([{ label: "用电", value, date: "2026-12-29" }], esc, { now: NOW });
    assert.equal(text(html), "用电 昨天 暂无数据");
    assert.match(html, /class="is-missing"/);
  }
  assert.equal(text(en.figuresHTML([{ label: "Power", value: "", date: "2026-12-29" }], esc, { now: NOW })), "Power Yesterday No data yet");
  assert.equal(text(zh.figuresHTML([{ label: "降雨", value: "0.00 mm" }], esc)), "降雨 0 mm");
});

test("numbers are grouped, shortened when long, and apart from their unit", () => {
  const zh = load().duomuWorkbenchReading, en = load("en").duomuWorkbenchReading;
  const parts = (page, value) => { const { number, unit } = page.splitValue(value); return [number, unit]; };
  assert.deepEqual(parts(zh, "11.50 kWh"), ["11.5", "kWh"]);
  assert.deepEqual(parts(zh, "1286"), ["1,286", ""]);
  assert.deepEqual(parts(zh, "0.001 kWh"), ["0.001", "kWh"]);
  assert.deepEqual(parts(zh, "-0.00456 kWh"), ["-0.0046", "kWh"]);
  assert.deepEqual(parts(zh, "0 kWh"), ["0", "kWh"]);
  assert.deepEqual(parts(en, "1e+26 B"), ["1E26", "B"]);
  assert.deepEqual(parts(en, "2.5e-9 A"), ["2.5E-9", "A"]);
  assert.deepEqual(parts(zh, "42600000"), ["4260", "万"]);
  assert.deepEqual(parts(en, "42600000 tokens"), ["42.6", "M tokens"]);
  assert.deepEqual(parts(zh, "3 / 5 本"), ["3 / 5", "本"]);
  assert.deepEqual(parts(zh, "19:30"), ["19:30", ""]);
  assert.deepEqual(parts(zh, "已就绪"), ["已就绪", ""]);
});

test("a reading its source left alone says how old it is", () => {
  const { figuresHTML } = load().duomuWorkbenchReading;
  const html = (at) => figuresHTML([{ label: "温度", value: "25.1 °C", at }], esc, { now: NOW });
  assert.equal(text(html("2026-12-30T18:30:00+08:00")), "温度 25.1 °C");
  assert.equal(text(html("2026-12-30T17:30:00+08:00")), "温度 1 小时前 25.1 °C");
  assert.doesNotMatch(html("2026-12-30T17:30:00+08:00"), /is-stale/);
  assert.match(html("2026-12-30T09:00:00+08:00"), /class="is-stale">10 小时前/);
});

test("the day or time an extension writes comes out of the detail; tones are escaped", () => {
  const { rowTime, figuresHTML } = load().duomuWorkbenchReading;
  assert.deepEqual({ ...rowTime("数据日期 · 2026-12-29") }, { detail: "", at: "", date: "2026-12-29" });
  assert.deepEqual({ ...rowTime("一楼 · 数据日期 · 2026-12-29") }, { detail: "一楼", at: "", date: "2026-12-29" });
  assert.deepEqual({ ...rowTime("数据时间 · 2026-12-29T23:43:00Z") }, { detail: "", at: "2026-12-29T23:43:00Z", date: "" });
  assert.deepEqual({ ...rowTime("1 项待评审") }, { detail: "1 项待评审", at: "", date: "" });
  assert.match(figuresHTML([{ label: "<b>", value: "1", tone: "warn" }], esc), /&lt;b&gt;.*data-tone="warn"/s);
});

test("describeDailyElectricity resolves label, day, pending state, missing timezone and number consistently", () => {
  const zh = load("zh").duomuWorkbenchReading, en = load("en").duomuWorkbenchReading;
  const now = Date.parse("2027-01-03T02:12:00+08:00");
  assert.deepEqual(
    { ...zh.describeDailyElectricity({ reading: "daily_electricity", time_zone: "Asia/Singapore", label: "每日用电 1", value: "9.42 kWh", detail: "数据日期 · 2027-01-01" }, now) },
    { label: "每日用电", date: "2027-01-01", day: "前天", at: "", detail: "", missing: false, number: "9.42", unit: "kWh", text: "9.42 kWh", zone: "Asia/Singapore" }
  );
  assert.deepEqual(
    { ...en.describeDailyElectricity({ reading: "daily_electricity", time_zone: "Asia/Singapore", label: "Daily power 1", value: "unavailable", date: "2027-01-02" }, now) },
    { label: "Daily power", date: "2027-01-02", day: "Yesterday", at: "", detail: "", missing: true, number: "No data yet", unit: "", text: "No data yet", zone: "Asia/Singapore" }
  );
  assert.deepEqual(
    { ...zh.describeDailyElectricity({ reading: "daily_electricity", time_zone: "Asia/Singapore", label: "每日用电 3", value: "11.50 kWh", date: "2026-12-30" }, now) },
    { label: "每日用电", date: "2026-12-30", day: "四天前", at: "", detail: "", missing: false, number: "11.5", unit: "kWh", text: "11.5 kWh", zone: "Asia/Singapore" }
  );
  // Missing or invalid source time_zone never guesses from browser timezone and never prints a calendar date.
  assert.deepEqual(
    { ...zh.describeDailyElectricity({ reading: "daily_electricity", label: "每日用电 1", value: "暂无数据", detail: "数据日期 · 2027-01-02" }, now) },
    { label: "每日用电 1", date: "2027-01-02", day: "", at: "", detail: "", missing: true, number: "暂无数据", unit: "", text: "暂无数据", zone: "" }
  );
  assert.equal(zh.describeDailyElectricity({ reading: "daily_electricity", time_zone: "Local", label: "每日用电 1", value: "9.42 kWh", date: "2027-01-01" }, now).day, "");
  // Daily sub-meter in 千瓦时 declared as daily_electricity stays relative at 4+ days.
  const fourDaysLater = Date.parse("2027-01-06T09:00:00+08:00");
  assert.equal(zh.describeDailyElectricity({ reading: "daily_electricity", time_zone: "Asia/Singapore", label: "分表 1", value: "3.14 千瓦时", date: "2027-01-02" }, fourDaysLater).day, "四天前");
  assert.equal(en.describeDailyElectricity({ reading: "daily_electricity", time_zone: "Asia/Singapore", label: "分表 1", value: "3.14 千瓦时", date: "2027-01-02" }, fourDaysLater).day, "4 days ago");
  assert.equal(zh.describeDailyElectricity({ reading: "daily_electricity", time_zone: "Asia/Singapore", label: "分表 2", value: "2.50 千瓦时", date: "2027-01-01" }, fourDaysLater).day, "五天前");
  assert.equal(en.describeDailyElectricity({ reading: "daily_electricity", time_zone: "Asia/Singapore", label: "分表 2", value: "2.50 千瓦时", date: "2027-01-01" }, fourDaysLater).day, "5 days ago");
});

test("daily electricity uses explicit source time_zone across UTC/SG/LA browser zones and never guesses when missing", () => {
  const prevTz = process.env.TZ;
  try {
    for (const browserTz of ["UTC", "Asia/Singapore", "America/Los_Angeles"]) {
      process.env.TZ = browserTz;
      const zh = load("zh").duomuWorkbenchReading, en = load("en").duomuWorkbenchReading;
      const sg0730 = Date.parse("2027-01-03T07:30:00+08:00");
      const morningSummary = {
        time_zone: "Asia/Singapore",
        metrics: [
          { reading: "daily_electricity", time_zone: "Asia/Singapore", label: "每日用电 1", value: "", date: "2027-01-02" },
          { reading: "daily_electricity", time_zone: "Asia/Singapore", label: "每日用电 2", value: "3.14 kWh", date: "2027-01-01" },
        ],
      };
      assert.equal(zh.summaryText(morningSummary, sg0730), "每日用电（昨天 暂无数据 · 前天 3.14 kWh）", browserTz);
      assert.equal(en.summaryText(morningSummary, sg0730), "每日用电 (Yesterday: No data yet · 2 days ago: 3.14 kWh)", browserTz);
      // Missing time_zone never guesses "今天 暂无数据" or a date in any browser timezone.
      const missingTzSummary = {
        metrics: [
          { reading: "daily_electricity", label: "每日用电 1", value: "", date: "2027-01-02" },
          { reading: "daily_electricity", label: "每日用电 2", value: "3.14 kWh", date: "2027-01-01" },
        ],
      };
      assert.equal(zh.summaryText(missingTzSummary, sg0730), "每日用电 1 暂无数据 · 每日用电 2 · 3.14 kWh", browserTz);
      assert.equal(en.summaryText(missingTzSummary, sg0730), "每日用电 1 No data yet · 每日用电 2 · 3.14 kWh", browserTz);
      const sg0212 = Date.parse("2027-01-03T02:12:00+08:00");
      const three = [
        { reading: "daily_electricity", time_zone: "Asia/Singapore", label: "每日用电 1", value: "3.14 kWh", date: "2027-01-01" },
        { reading: "daily_electricity", time_zone: "Asia/Singapore", label: "每日用电 2", value: "8.32 kWh", date: "2026-12-31" },
        { reading: "daily_electricity", time_zone: "Asia/Singapore", label: "每日用电 3", value: "11.50 kWh", date: "2026-12-30" },
      ];
      assert.equal(text(zh.figuresHTML(three, esc, { now: sg0212 })), "每日用电 前天 3.14 kWh 三天前 8.32 kWh 四天前 11.5 kWh", browserTz);
      assert.equal(text(en.figuresHTML(three, esc, { now: sg0212 })), "每日用电 2 days ago 3.14 kWh 3 days ago 8.32 kWh 4 days ago 11.5 kWh", browserTz);
    }
  } finally {
    process.env.TZ = prevTz;
  }
});

test("summaryText formats dated daily_electricity consistently and keeps all other summaries verbatim", () => {
  const zh = load("zh").duomuWorkbenchReading, en = load("en").duomuWorkbenchReading;
  const morning = Date.parse("2027-01-02T07:30:00+08:00");
  const evening = Date.parse("2027-01-02T19:45:00+08:00");
  const beforeMidnight = Date.parse("2027-01-02T23:59:00+08:00");
  const afterMidnight = Date.parse("2027-01-03T02:12:00+08:00");

  const dm = (label, value, date, tz = "Asia/Singapore") => ({ reading: "daily_electricity", time_zone: tz, label, value, date });
  const morningPair = {
    text: "每日用电 1 暂无数据 · 每日用电 2 · 8.32 kWh",
    time_zone: "Asia/Singapore",
    metrics: [dm("每日用电 1", "", "2027-01-01"), dm("每日用电 2", "8.32 kWh", "2026-12-31")],
  };
  assert.equal(zh.summaryText(morningPair, morning), "每日用电（昨天 暂无数据 · 前天 8.32 kWh）");
  assert.equal(en.summaryText(morningPair, morning), "每日用电 (Yesterday: No data yet · 2 days ago: 8.32 kWh)");

  const pendingOnly = { text: "每日用电 1 暂无数据", empty: true, time_zone: "Asia/Singapore", metrics: [dm("每日用电 1", "", "2027-01-01")] };
  assert.equal(zh.summaryText(pendingOnly, morning), "每日用电（昨天）暂无数据");
  assert.equal(en.summaryText(pendingOnly, morning), "每日用电 (Yesterday) No data yet");

  const live = { text: "每日用电 1 · 9.42 kWh", time_zone: "Asia/Singapore", metrics: [dm("每日用电 1", "9.42 kWh", "2027-01-01")] };
  assert.equal(zh.summaryText(live, evening), "每日用电（昨天）9.42 kWh");
  assert.equal(en.summaryText(live, evening), "每日用电 (Yesterday) 9.42 kWh");
  assert.equal(zh.summaryText(live, beforeMidnight), "每日用电（昨天）9.42 kWh");
  assert.equal(zh.summaryText(live, afterMidnight), "每日用电（前天）9.42 kWh");
  assert.equal(en.summaryText(live, afterMidnight), "每日用电 (2 days ago) 9.42 kWh");

  assert.equal(zh.summaryText({ time_zone: "Asia/Singapore", metrics: [dm("每日用电 3", "11.50 kWh", "2026-12-30")] }, afterMidnight), "每日用电（四天前）11.5 kWh");
  assert.equal(en.summaryText({ time_zone: "Asia/Singapore", metrics: [dm("每日用电 3", "11.50 kWh", "2026-12-30")] }, afterMidnight), "每日用电 (4 days ago) 11.5 kWh");
  assert.equal(zh.summaryText({ time_zone: "Asia/Singapore", metrics: [dm("每日用电 1", "0 kWh", "2027-01-01")] }, afterMidnight), "每日用电（前天）0 kWh");

  assert.equal(zh.summaryText({ metrics: [dm("每日用电 1", "9.42 kWh", "", "")] }, afterMidnight), "每日用电 1 · 9.42 kWh");
  assert.equal(en.summaryText({ metrics: [dm("Daily power 1", "9.42 kWh", "", "")] }, afterMidnight), "Daily power 1 · 9.42 kWh");

  // Non-electricity summaries stay verbatim (no rounding, no space insertion, no dropping non-numeric text).
  assert.equal(zh.summaryText({ text: "阅读灯 开启 · 温度 22.0 °C" }, afterMidnight), "阅读灯 开启 · 温度 22.0 °C");
  assert.equal(zh.summaryText({ text: "电池电量 68%" }, afterMidnight), "电池电量 68%");
  assert.equal(zh.summaryText({ text: "角度 12.50 度" }, afterMidnight), "角度 12.50 度");
  assert.equal(zh.summaryText({ text: "电压 0.00367 V" }, afterMidnight), "电压 0.00367 V");
  assert.equal(zh.summaryText({ text: "库存 123456 件" }, afterMidnight), "库存 123456 件");
  assert.equal(zh.summaryText({ text: "天气 多云" }, afterMidnight), "天气 多云");
  assert.equal(zh.summaryText({ state: "阅读灯 开启", time_zone: "Asia/Singapore", metrics: [dm("每日用电 1", "9.42 kWh", "2027-01-01")] }, afterMidnight), "阅读灯 开启 · 每日用电（前天）9.42 kWh");
});
