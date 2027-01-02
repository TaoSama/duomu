import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import vm from "node:vm";
import {
  findPerCallToLocale,
  formatViolation,
} from "../check-web-tolocale.mjs";

const readWebJS = (name) => readFileSync(new URL(`../../web/${name}`, import.meta.url), "utf8");

test("rejects per-call toLocale*String and uncached new Intl.*Format allocations", () => {
  const bad = `
function price(n){const fmt=new Intl.NumberFormat();return fmt.format(n)}
const exprPrice = (n) => new Intl.NumberFormat().format(n);
(() => {
  const a = new Date(ts).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", hourCycle: "h23" });
  const b = d.toLocaleDateString("en-US", { month: "short", day: "numeric" });
  const c = new Date(ts).toLocaleString();
  const e = Math.round(n).toLocaleString("en-US");
  const f = new Date(ts).toLocaleString(
    loc,
    { year: "numeric", month: "numeric", day: "numeric" },
  );
  const g = \`<time>\${at.toLocaleDateString(lang, { dateStyle: "medium" })}</time>\`;
  function priceInIIFE(n){const fmt=new Intl.NumberFormat();return fmt.format(n)}
  function render(d, el) {
    const h = new Intl.DateTimeFormat(lang, { month: "short", day: "numeric" }).format(d);
    const parts = new Intl.NumberFormat(lang, { notation: "compact" }).formatToParts(n);
    const fmt = new Intl.DateTimeFormat("en-US", { month: "long", day: "numeric" });
    el.textContent = fmt.format(d);
    return h + parts.length;
  }
})();
`;
  const hits = findPerCallToLocale(bad, "web/sample.js");
  assert.deepEqual(
    hits.map(({ line, method }) => ({ line, method })),
    [
      { line: 2, method: "new Intl.NumberFormat" },
      { line: 3, method: "new Intl.NumberFormat" },
      { line: 5, method: "toLocaleTimeString" },
      { line: 6, method: "toLocaleDateString" },
      { line: 7, method: "toLocaleString" },
      { line: 8, method: "toLocaleString" },
      { line: 9, method: "toLocaleString" },
      { line: 13, method: "toLocaleDateString" },
      { line: 14, method: "new Intl.NumberFormat" },
      { line: 16, method: "new Intl.DateTimeFormat" },
      { line: 17, method: "new Intl.NumberFormat" },
      { line: 18, method: "new Intl.DateTimeFormat" },
    ],
  );
  assert.match(formatViolation(hits[0]), /shared\.hhmm.*Intl\.DateTimeFormat.*web-latency\.md/);
});

test("allows one-shot top-level formatters, cached formatters, factories, resolvedOptions probes, and comments or strings", () => {
  const valid = `
const initial = new Intl.DateTimeFormat().format(new Date());
const TOP_FMT = new Intl.DateTimeFormat("en-US", { month: "short", day: "numeric" });
const makeArrow = (loc) => new Intl.DateTimeFormat(loc);
function makeFmt(loc) {
  const fmt = new Intl.DateTimeFormat(loc);
  return fmt;
}
function makeDirect(loc) {
  return new Intl.DateTimeFormat(loc);
}
(() => {
  // new Date().toLocaleTimeString()
  /* d.toLocaleDateString("sv-SE") */
  const note = "new Intl.DateTimeFormat('en-US').format(d)";
  const multiline = "hello \\
    new Date().toLocaleTimeString()";
  const tpl = \`plain text .toLocaleTimeString() and new Intl.DateTimeFormat().format(d)\`;
  const initInIIFE = new Intl.DateTimeFormat().format(new Date());
  const FMT = new Intl.DateTimeFormat("en-US", { month: "short", day: "numeric" });
  const NUM = new Intl.NumberFormat("en-US");
  const bound = new Intl.NumberFormat(undefined, { maximumFractionDigits: 2 }).format;
  const cache = new Map();
  function getFmt(loc) {
    let f = cache.get(loc);
    if (!f) {
      const created = new Intl.DateTimeFormat(loc, { hour: "2-digit", minute: "2-digit" });
      cache.set(loc, created);
      f = created;
    }
    return f;
  }
  function probeTz() {
    return new Intl.DateTimeFormat().resolvedOptions().timeZone;
  }
  const label = FMT.format(new Date(ts)) + TOP_FMT.format(new Date(ts));
  const formatted = NUM.format(1234) + bound(1.25);
  const d = 12345;
  const chars = d.toLocaleString();
  const lower = query.toLocaleLowerCase();
  return initial + initInIIFE + label + formatted + chars + lower + getFmt("en-US").format(new Date()) + makeArrow("en").format(new Date()) + makeFmt("en").format(new Date()) + makeDirect("en").format(new Date()) + probeTz();
})();
`;
  assert.deepEqual(findPerCallToLocale(valid, "web/valid.js"), []);
});

test("cached formatters preserve ZH/EN output, invalid dates, language switches, and IANA timezone changes", () => {
  let lang = "zh";
  let nowMs = 1_700_000_000_000;
  let tzProbeCount = 0;
  const BaseDate = Date;
  class ClockDate extends BaseDate {
    constructor(...args) { super(...args); }
    static now() { return nowMs; }
  }
  class CountingDateTimeFormat extends Intl.DateTimeFormat {
    constructor(...args) {
      if (args.length === 0) tzProbeCount++;
      super(...args);
    }
  }
  const DuomuI18n = {
    isEn: () => lang === "en",
    locale: () => (lang === "en" ? "en-US" : "zh-CN"),
    t: (_key, vars, fallback) => (
      vars ? String(fallback).replace(/\{(\w+)\}/g, (_, k) => vars[k] ?? "") : String(fallback)
    ),
  };
  const sandbox = {
    window: { duomuIcons: { svg: () => "" } },
    DuomuI18n,
    Intl: { DateTimeFormat: CountingDateTimeFormat, NumberFormat: Intl.NumberFormat },
    Date: ClockDate,
    Map,
    Set,
    Proxy,
    TextEncoder,
    Math,
    Number,
    String,
    Array,
    Object,
    isNaN,
  };
  sandbox.globalThis = sandbox;
  vm.createContext(sandbox);
  vm.runInContext(readWebJS("time.js"), sandbox, { filename: "web/time.js" });
  vm.runInContext(readWebJS("diagnostics.js"), sandbox, { filename: "web/diagnostics.js" });
  vm.runInContext(readWebJS("topics.js"), sandbox, { filename: "web/topics.js" });

  const sampleAt = "2026-12-21T08:05:09Z";
  const d = new Date(sampleAt);
  const report = { at: sampleAt, checks: [{ id: "heartbeat", state: "ok", value: "ok", evidence: [] }] };
  const expectedDiagStamp = (iso, loc) => new Date(iso).toLocaleString(loc, {
    year: "numeric", month: "numeric", day: "numeric",
    hour: "2-digit", minute: "2-digit", second: "2-digit", hourCycle: "h23",
  });
  const expectedDiagClock = (iso, loc) => new Date(iso).toLocaleTimeString(loc, {
    hour: "2-digit", minute: "2-digit", hourCycle: "h23",
  });
  const expectedTopicDate = (iso, loc) => new Date(iso).toLocaleDateString(loc, { dateStyle: "medium" });
  const topicOpts = {
    esc: (s) => String(s ?? ""),
    hhmm: () => "08:05",
    quoteLine: () => "",
    talkHTML: () => "",
    showDates: true,
  };

  // Start in ZH
  lang = "zh";
  assert.equal(sandbox.window.duomuDiagnostics.copyReport("hub", report).split("\n")[2], expectedDiagStamp(sampleAt, "zh-CN"));
  assert.match(
    sandbox.window.duomuTopics.topicEntriesHTML([{ id: "e1", role: "user", at: sampleAt, text: "hi" }], topicOpts),
    new RegExp(`>${expectedTopicDate(sampleAt, "zh-CN").replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}</time>`),
  );

  // Batch calls within 1 second must reuse the cached IANA time zone (0 additional probes).
  const probesBeforeBatch = tzProbeCount;
  for (let i = 0; i < 50; i++) {
    sandbox.window.duomuDiagnostics.copyReport("hub", report);
  }
  assert.equal(tzProbeCount, probesBeforeBatch, "batch rendering within 1s must not re-read resolvedOptions()");

  // Switch to EN at runtime
  lang = "en";
  assert.equal(sandbox.window.duomuDiagnostics.copyReport("hub", report).split("\n")[2], expectedDiagStamp(sampleAt, "en-US"));
  assert.match(
    sandbox.window.duomuTopics.topicEntriesHTML([{ id: "e1", role: "user", at: sampleAt, text: "hi" }], topicOpts),
    new RegExp(`>${expectedTopicDate(sampleAt, "en").replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}</time>`),
  );

  // Invalid date must return "Invalid Date" instead of throwing RangeError
  const invalidReport = { at: "not-a-date", checks: [{ id: "heartbeat", state: "ok", value: "ok", evidence: [] }] };
  assert.equal(sandbox.window.duomuDiagnostics.copyReport("hub", invalidReport).split("\n")[2], "Invalid Date");
  const invalidHtml = sandbox.window.duomuDiagnostics.render(
    { id: "hub", name: "hub", online: true },
    { report: invalidReport, open: new Set() },
    { esc: String, bytesText: String, updateCmd: "" },
  );
  assert.match(invalidHtml, /Invalid Date/);

  // Real IANA zone changes whose winter/summer offsets collide must not return stale future dates.
  const prevTZ = process.env.TZ;
  try {
    lang = "zh";
    const switchCases = [
      // Cairo and Helsinki share winter/summer UTC+2/+3 offsets, but DST transition dates differ.
      ["Africa/Cairo", "Europe/Helsinki", "2027-04-10T21:30:00Z"],
      // Rome and Helsinki differ by 1 hour across the year.
      ["Europe/Rome", "Europe/Helsinki", "2027-04-10T21:30:00Z"],
      // Casablanca and Lagos share offset snapshots, but Ramadan DST rules differ.
      ["Africa/Casablanca", "Africa/Lagos", "2027-02-15T23:30:00Z"],
    ];
    for (const [fromTz, toTz, futureAt] of switchCases) {
      const futureReport = { at: futureAt, checks: [{ id: "heartbeat", state: "ok", value: "ok", evidence: [] }] };

      nowMs += 1000;
      process.env.TZ = fromTz;
      const fromStamp = sandbox.window.duomuDiagnostics.copyReport("hub", futureReport).split("\n")[2];
      assert.equal(fromStamp, expectedDiagStamp(futureAt, "zh-CN"), `${fromTz} warmup`);

      nowMs += 1000;
      process.env.TZ = toTz;
      const toStamp = sandbox.window.duomuDiagnostics.copyReport("hub", futureReport).split("\n")[2];
      const toHtml = sandbox.window.duomuDiagnostics.render(
        { id: "hub", name: "hub", online: true },
        { report: futureReport, open: new Set() },
        { esc: String, bytesText: String, updateCmd: "" },
      );
      assert.equal(toStamp, expectedDiagStamp(futureAt, "zh-CN"), `${fromTz} -> ${toTz} stamp`);
      assert.ok(toHtml.includes(expectedDiagClock(futureAt, "zh-CN")), `${fromTz} -> ${toTz} clock`);
      assert.notEqual(toStamp, fromStamp, `${fromTz} -> ${toTz} must differ on ${futureAt}`);
    }
  } finally {
    if (prevTZ === undefined) delete process.env.TZ;
    else process.env.TZ = prevTZ;
  }
});
