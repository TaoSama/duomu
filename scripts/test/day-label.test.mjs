// The day a reading counts, named from where the person is (web/time.js).
// node --test scripts/test/day-label.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "./page-vm.mjs";

function load(lang = "zh") {
  const ctx = { TextEncoder, AbortController, AbortSignal, URLSearchParams, Date, Intl, console };
  ctx.globalThis = ctx.window = ctx;
  ctx.document = { documentElement: { lang, dataset: { lang } }, addEventListener() {} };
  for (const file of ["i18n.js", "i18n-core.js", "time.js"]) {
    vm.runInNewContext(readFileSync(new URL("../../web/" + file, import.meta.url), "utf8"), ctx);
  }
  ctx.DuomuI18n.setLang(lang);
  return ctx;
}

const zone = process.env.TZ;
function inZone(tz, run) {
  process.env.TZ = tz;
  try { run(); } finally { if (zone === undefined) delete process.env.TZ; else process.env.TZ = zone; }
}

test("the last three days have names; the language decides which", () => inZone("Asia/Shanghai", () => {
  const now = Date.parse("2026-12-30T19:00:00+08:00");
  const days = ["2026-12-29", "2026-12-28", "2026-12-27"];
  const page = load();
  assert.deepEqual(days.map((day) => page.duomuTime.dayLabel(day, now)), ["昨天", "前天", "三天前"]);
  page.DuomuI18n.setLang("en");
  assert.deepEqual(days.map((day) => page.duomuTime.dayLabel(day, now)), ["Yesterday", "2 days ago", "3 days ago"]);
}));

test("names move on at local midnight, not at UTC's", () => inZone("Asia/Shanghai", () => {
  const { dayLabel } = load().duomuTime;
  assert.equal(dayLabel("2026-12-29", Date.parse("2026-12-30T23:59:59+08:00")), "昨天");
  assert.equal(dayLabel("2026-12-29", Date.parse("2026-12-31T00:00:00+08:00")), "前天");
  inZone("America/Los_Angeles", () => assert.equal(dayLabel("2026-12-29", Date.parse("2026-12-31T00:00:00+08:00")), "昨天"));
}));

test("late readings, today and the future are written as dates", () => inZone("Asia/Shanghai", () => {
  const now = Date.parse("2027-01-02T09:00:00+08:00");
  const zh = load().duomuTime, en = load("en").duomuTime;
  assert.equal(zh.dayLabel("2027-01-01", now), "昨天");
  assert.equal(zh.dayLabel("2026-12-30", now), "三天前");
  assert.equal(zh.dayLabel("2026-12-29", now), "2026年12月29日");
  assert.equal(zh.dayLabel("2027-01-02", now), "1月2日");
  assert.equal(zh.dayLabel("2027-01-03", now), "1月3日");
  assert.equal(en.dayLabel("2026-12-29", now), "Dec 29, 2026");
  assert.equal(en.dayLabel("2027-01-02", now), "Jan 2");
}));

test("a day the clocks change still counts as one", () => inZone("America/New_York", () => {
  const { dayLabel } = load().duomuTime;
  assert.equal(dayLabel("2026-03-07", Date.parse("2026-03-09T00:30:00-04:00")), "前天");
  assert.equal(dayLabel("2026-10-31", Date.parse("2026-11-02T23:30:00-05:00")), "前天");
}));

test("what is no calendar day has no label", () => {
  const { dayLabel, readingDay } = load().duomuTime;
  for (const day of ["", undefined, "2026-02-31", "2026-13-01", "2026-12-29T00:00:00Z", "yesterday"]) assert.equal(dayLabel(day), "");
  assert.equal(readingDay("数据日期 · 2026-12-29"), "2026-12-29");
  assert.equal(readingDay("2026-12-29"), "2026-12-29");
  assert.equal(readingDay("数据时间 · 2026-12-29T23:43:00Z"), "");
  assert.equal(readingDay("1 项待评审"), "");
  assert.equal(readingDay(undefined), "");
});
