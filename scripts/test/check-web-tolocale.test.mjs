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
  function render(d) {
    const h = new Intl.DateTimeFormat(lang, { month: "short", day: "numeric" }).format(d);
    const parts = new Intl.NumberFormat(lang, { notation: "compact" }).formatToParts(n);
    const fmt = new Intl.DateTimeFormat("en-US", { month: "long", day: "numeric" });
    return h + parts.length + fmt.format(d);
  }
})();
`;
  const hits = findPerCallToLocale(bad, "web/sample.js");
  assert.deepEqual(
    hits.map(({ line, method }) => ({ line, method })),
    [
      { line: 3, method: "toLocaleTimeString" },
      { line: 4, method: "toLocaleDateString" },
      { line: 5, method: "toLocaleString" },
      { line: 6, method: "toLocaleString" },
      { line: 7, method: "toLocaleString" },
      { line: 11, method: "toLocaleDateString" },
      { line: 13, method: "new Intl.DateTimeFormat" },
      { line: 14, method: "new Intl.NumberFormat" },
      { line: 15, method: "new Intl.DateTimeFormat" },
    ],
  );
  assert.match(formatViolation(hits[0]), /shared\.hhmm.*Intl\.DateTimeFormat.*web-latency\.md/);
});

test("allows cached Intl formatters, resolvedOptions probes, zero-arg identifier toLocaleString, and comments or strings", () => {
  const valid = `
(() => {
  // new Date().toLocaleTimeString()
  /* d.toLocaleDateString("sv-SE") */
  const note = "new Intl.DateTimeFormat('en-US').format(d)";
  const multiline = "hello \\
    new Date().toLocaleTimeString()";
  const tpl = \`plain text .toLocaleTimeString() and new Intl.DateTimeFormat().format(d)\`;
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
  const label = FMT.format(new Date(ts));
  const formatted = NUM.format(1234) + bound(1.25);
  const d = 12345;
  const chars = d.toLocaleString();
  const lower = query.toLocaleLowerCase();
  return label + formatted + chars + lower + getFmt("en-US").format(new Date()) + probeTz();
})();
`;
  assert.deepEqual(findPerCallToLocale(valid, "web/valid.js"), []);
});

test("cached formatters preserve ZH/EN output, invalid dates, language switches, and system timezone changes", () => {
  let lang = "zh";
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
    Intl,
    Date,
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
  vm.runInContext(readWebJS("diagnostics.js"), sandbox, { filename: "web/diagnostics.js" });
  vm.runInContext(readWebJS("topics.js"), sandbox, { filename: "web/topics.js" });

  const sampleAt = "2026-12-21T08:05:09Z";
  const d = new Date(sampleAt);
  const report = { at: sampleAt, checks: [{ id: "heartbeat", state: "ok", value: "ok", evidence: [] }] };
  const expectedDiagStamp = (loc) => d.toLocaleString(loc, {
    year: "numeric", month: "numeric", day: "numeric",
    hour: "2-digit", minute: "2-digit", second: "2-digit", hourCycle: "h23",
  });
  const expectedDiagClock = (loc) => d.toLocaleTimeString(loc, {
    hour: "2-digit", minute: "2-digit", hourCycle: "h23",
  });
  const expectedTopicDate = (loc) => d.toLocaleDateString(loc, { dateStyle: "medium" });
  const topicOpts = {
    esc: (s) => String(s ?? ""),
    hhmm: () => "08:05",
    quoteLine: () => "",
    talkHTML: () => "",
    showDates: true,
  };

  // Start in ZH
  lang = "zh";
  assert.equal(sandbox.window.duomuDiagnostics.copyReport("hub", report).split("\n")[2], expectedDiagStamp("zh-CN"));
  assert.match(
    sandbox.window.duomuTopics.topicEntriesHTML([{ id: "e1", role: "user", at: sampleAt, text: "hi" }], topicOpts),
    new RegExp(`>${expectedTopicDate("zh-CN").replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}</time>`),
  );

  // Switch to EN at runtime
  lang = "en";
  assert.equal(sandbox.window.duomuDiagnostics.copyReport("hub", report).split("\n")[2], expectedDiagStamp("en-US"));
  assert.match(
    sandbox.window.duomuTopics.topicEntriesHTML([{ id: "e1", role: "user", at: sampleAt, text: "hi" }], topicOpts),
    new RegExp(`>${expectedTopicDate("en").replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}</time>`),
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

  // System timezone change while page is open must update cached formatters
  const prevTZ = process.env.TZ;
  try {
    lang = "zh";
    process.env.TZ = "Asia/Shanghai";
    const shanghaiStamp = sandbox.window.duomuDiagnostics.copyReport("hub", report).split("\n")[2];
    const shanghaiHtml = sandbox.window.duomuDiagnostics.render(
      { id: "hub", name: "hub", online: true },
      { report, open: new Set() },
      { esc: String, bytesText: String, updateCmd: "" },
    );
    assert.equal(shanghaiStamp, expectedDiagStamp("zh-CN"));
    assert.ok(shanghaiHtml.includes(expectedDiagClock("zh-CN")));

    process.env.TZ = "America/New_York";
    const nyStamp = sandbox.window.duomuDiagnostics.copyReport("hub", report).split("\n")[2];
    const nyHtml = sandbox.window.duomuDiagnostics.render(
      { id: "hub", name: "hub", online: true },
      { report, open: new Set() },
      { esc: String, bytesText: String, updateCmd: "" },
    );
    assert.equal(nyStamp, expectedDiagStamp("zh-CN"));
    assert.ok(nyHtml.includes(expectedDiagClock("zh-CN")));
    assert.notEqual(nyStamp, shanghaiStamp);
  } finally {
    if (prevTZ === undefined) delete process.env.TZ;
    else process.env.TZ = prevTZ;
  }
});
