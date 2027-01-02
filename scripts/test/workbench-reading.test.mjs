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

test("days move on at midnight: non-electricity late data shows its date, while electricity stays relative", () => {
  const zh = load("zh").duomuWorkbenchReading, en = load("en").duomuWorkbenchReading;
  const steps = [
    { label: "步数 1", value: "6,200 步", date: "2026-12-29" },
    { label: "步数 2", value: "8,320 步", date: "2026-12-28" },
  ];
  const atSteps = (time) => text(zh.figuresHTML(steps, esc, { now: Date.parse(time) }));
  assert.match(atSteps("2026-12-30T23:59:59+08:00"), /^步数 昨天 .* 前天 /);
  assert.match(atSteps("2026-12-31T00:00:00+08:00"), /^步数 前天 .* 三天前 /);
  assert.match(atSteps("2027-01-01T08:00:00+08:00"), /^步数 三天前 .* 2026年12月28日 /);

  // Electricity never falls back to a calendar date, even at 4+ days old.
  assert.equal(
    text(zh.figuresHTML(power, esc, { now: Date.parse("2027-01-01T08:00:00+08:00"), tz: "Asia/Singapore" })),
    "用电 三天前 0 kWh 四天前 8.32 kWh 五天前 11.5 kWh"
  );
  assert.equal(
    text(en.figuresHTML(power, esc, { now: Date.parse("2027-01-01T08:00:00+08:00"), tz: "Asia/Singapore" })),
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

test("describeReading resolves label, day, pending state and number consistently", () => {
  const zh = load("zh").duomuWorkbenchReading, en = load("en").duomuWorkbenchReading;
  const now = Date.parse("2027-01-03T02:12:00+08:00");
  assert.deepEqual(
    { ...zh.describeReading({ label: "每日用电 1", value: "9.42 kWh", detail: "数据日期 · 2027-01-01" }, now, { tz: "+08:00" }) },
    { label: "每日用电", date: "2027-01-01", day: "前天", at: "", detail: "", missing: false, number: "9.42", unit: "kWh", text: "9.42 kWh", electric: true }
  );
  assert.deepEqual(
    { ...en.describeReading({ label: "Daily power 1", value: "unavailable", date: "2027-01-02" }, now, { tz: "Asia/Singapore" }) },
    { label: "Daily power", date: "2027-01-02", day: "Yesterday", at: "", detail: "", missing: true, number: "No data yet", unit: "", text: "No data yet", electric: true }
  );
  assert.deepEqual(
    { ...zh.describeReading({ label: "每日用电 3", value: "11.50 kWh", date: "2026-12-30" }, now, { tz: "+08:00" }) },
    { label: "每日用电", date: "2026-12-30", day: "四天前", at: "", detail: "", missing: false, number: "11.5", unit: "kWh", text: "11.5 kWh", electric: true }
  );
  // Four+ days old stays relative (never a calendar date) in both languages.
  const fourDaysLater = Date.parse("2027-01-06T09:00:00+08:00");
  assert.equal(zh.describeReading({ label: "每日用电 1", value: "9.42 kWh", date: "2027-01-02" }, fourDaysLater, { tz: "Asia/Singapore" }).day, "四天前");
  assert.equal(en.describeReading({ label: "每日用电 1", value: "9.42 kWh", date: "2027-01-02" }, fourDaysLater, { tz: "Asia/Singapore" }).day, "4 days ago");
  assert.equal(zh.describeReading({ label: "每日用电 2", value: "8.32 kWh", date: "2027-01-01" }, fourDaysLater, { tz: "Asia/Singapore" }).day, "五天前");
  assert.equal(en.describeReading({ label: "每日用电 2", value: "8.32 kWh", date: "2027-01-01" }, fourDaysLater, { tz: "Asia/Singapore" }).day, "5 days ago");
});

test("electricity uses the data source time zone even when the browser is in another time zone", () => {
  const prevTz = process.env.TZ;
  process.env.TZ = "America/Los_Angeles";
  try {
    const zh = load("zh").duomuWorkbenchReading, en = load("en").duomuWorkbenchReading;
    // Singapore 2027-01-03 07:30 is still 2027-01-02 15:30 in Los Angeles.
    const sg0730 = Date.parse("2027-01-03T07:30:00+08:00");
    const morningSummary = {
      time_zone: "Asia/Singapore",
      metrics: [
        { label: "每日用电 1", value: "", date: "2027-01-02" },
        { label: "每日用电 2", value: "3.14 kWh", date: "2027-01-01" },
      ],
    };
    assert.equal(zh.summaryText(morningSummary, sg0730), "每日用电（昨天 暂无数据 · 前天 3.14 kWh）");
    assert.equal(en.summaryText(morningSummary, sg0730), "每日用电 (Yesterday: No data yet · 2 days ago: 3.14 kWh)");
    // Singapore 2027-01-03 02:12 with 3 readings: 前天, 三天前, 四天前 (no calendar date).
    const sg0212 = Date.parse("2027-01-03T02:12:00+08:00");
    const three = [
      { label: "每日用电 1", value: "3.14 kWh", date: "2027-01-01" },
      { label: "每日用电 2", value: "8.32 kWh", date: "2026-12-31" },
      { label: "每日用电 3", value: "11.50 kWh", date: "2026-12-30" },
    ];
    assert.equal(text(zh.figuresHTML(three, esc, { now: sg0212, tz: "+08:00" })), "每日用电 前天 3.14 kWh 三天前 8.32 kWh 四天前 11.5 kWh");
    assert.equal(text(en.figuresHTML(three, esc, { now: sg0212, tz: "+08:00" })), "每日用电 2 days ago 3.14 kWh 3 days ago 8.32 kWh 4 days ago 11.5 kWh");
  } finally {
    process.env.TZ = prevTz;
  }
});

test("summaryText formats dated electricity consistently and keeps non-electricity summaries verbatim", () => {
  const zh = load("zh").duomuWorkbenchReading, en = load("en").duomuWorkbenchReading;
  const morning = Date.parse("2027-01-02T07:30:00+08:00");
  const evening = Date.parse("2027-01-02T19:45:00+08:00");
  const beforeMidnight = Date.parse("2027-01-02T23:59:00+08:00");
  const afterMidnight = Date.parse("2027-01-03T02:12:00+08:00");

  // 07:30 morning placeholder: Yesterday has not arrived yet, 2 days ago has arrived.
  const morningPair = {
    text: "每日用电（2027-01-01 暂无数据 · 2026-12-31 8.32 kWh）",
    time_zone: "+08:00",
    metrics: [
      { label: "每日用电 1", value: "", date: "2027-01-01" },
      { label: "每日用电 2", value: "8.32 kWh", date: "2026-12-31" },
    ],
  };
  assert.equal(zh.summaryText(morningPair, morning), "每日用电（昨天 暂无数据 · 前天 8.32 kWh）");
  assert.equal(en.summaryText(morningPair, morning), "每日用电 (Yesterday: No data yet · 2 days ago: 8.32 kWh)");
  assert.equal(
    en.summaryText({
      time_zone: "+08:00",
      metrics: [
        { label: "Daily power 1", value: "", date: "2027-01-01" },
        { label: "Daily power 2", value: "8.32 kWh", date: "2026-12-31" },
      ],
    }, morning),
    "Daily power (Yesterday: No data yet · 2 days ago: 8.32 kWh)"
  );

  // Single pending day when no earlier day exists
  const pendingOnly = { text: "每日用电（2027-01-01）暂无数据", empty: true, time_zone: "+08:00", metrics: [{ label: "每日用电 1", value: "", date: "2027-01-01" }] };
  assert.equal(zh.summaryText(pendingOnly, morning), "每日用电（昨天）暂无数据");
  assert.equal(en.summaryText(pendingOnly, morning), "每日用电 (Yesterday) No data yet");

  // 19:45 evening real reading + 23:59 -> 02:12 midnight rollover
  const live = { text: "每日用电（2027-01-01）9.42 kWh", time_zone: "+08:00", metrics: [{ label: "每日用电 1", value: "9.42 kWh", date: "2027-01-01" }] };
  assert.equal(zh.summaryText(live, evening), "每日用电（昨天）9.42 kWh");
  assert.equal(en.summaryText(live, evening), "每日用电 (Yesterday) 9.42 kWh");
  assert.equal(zh.summaryText(live, beforeMidnight), "每日用电（昨天）9.42 kWh");
  assert.equal(zh.summaryText(live, afterMidnight), "每日用电（前天）9.42 kWh");
  assert.equal(en.summaryText(live, afterMidnight), "每日用电 (2 days ago) 9.42 kWh");

  // 4-day-old electricity stays relative (四天前 / 4 days ago)
  assert.equal(zh.summaryText({ time_zone: "+08:00", metrics: [{ label: "每日用电 3", value: "11.50 kWh", date: "2026-12-30" }] }, afterMidnight), "每日用电（四天前）11.5 kWh");
  assert.equal(en.summaryText({ time_zone: "+08:00", metrics: [{ label: "每日用电 3", value: "11.50 kWh", date: "2026-12-30" }] }, afterMidnight), "每日用电 (4 days ago) 11.5 kWh");
  assert.equal(zh.summaryText({ time_zone: "+08:00", metrics: [{ label: "每日用电 1", value: "0 kWh", date: "2027-01-01" }] }, afterMidnight), "每日用电（前天）0 kWh");

  // Undated electricity sensor ending in digit never guesses a day and separates digit from reading
  assert.equal(zh.summaryText({ metrics: [{ label: "每日用电 1", value: "9.42 kWh" }] }, afterMidnight), "每日用电 1 · 9.42 kWh");
  assert.equal(en.summaryText({ metrics: [{ label: "Daily power 1", value: "9.42 kWh" }] }, afterMidnight), "Daily power 1 · 9.42 kWh");

  // Non-electricity summaries stay verbatim (no rounding, no dropping non-numeric text)
  assert.equal(zh.summaryText({ text: "阅读灯 开启 · 温度 22.0 °C" }, afterMidnight), "阅读灯 开启 · 温度 22.0 °C");
  assert.equal(zh.summaryText({ text: "电压 0.00367 V" }, afterMidnight), "电压 0.00367 V");
  assert.equal(zh.summaryText({ text: "库存 123456 件" }, afterMidnight), "库存 123456 件");
  assert.equal(zh.summaryText({ text: "天气 多云" }, afterMidnight), "天气 多云");
  assert.equal(zh.summaryText({ state: "阅读灯 开启", time_zone: "+08:00", metrics: [{ label: "每日用电 1", value: "9.42 kWh", date: "2027-01-01" }] }, afterMidnight), "阅读灯 开启 · 每日用电（前天）9.42 kWh");
});
