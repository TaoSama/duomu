import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import vm from "node:vm";
import {
  findPerCallToLocale,
  formatViolation,
} from "../check-web-tolocale.mjs";

const readWebJS = (name) => readFileSync(new URL(`../../web/${name}`, import.meta.url), "utf8");

test("rejects per-call toLocaleTimeString, toLocaleDateString, and formatted/Date toLocaleString", () => {
  const bad = `
const a = new Date(ts).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", hourCycle: "h23" });
const b = d.toLocaleDateString("en-US", { month: "short", day: "numeric" });
const c = new Date(ts).toLocaleString();
const e = Math.round(n).toLocaleString("en-US");
const f = new Date(ts).toLocaleString(
  loc,
  { year: "numeric", month: "numeric", day: "numeric" },
);
const g = \`<time>\${at.toLocaleDateString(lang, { dateStyle: "medium" })}</time>\`;
`;
  const hits = findPerCallToLocale(bad, "web/sample.js");
  assert.deepEqual(
    hits.map(({ line, method }) => ({ line, method })),
    [
      { line: 2, method: "toLocaleTimeString" },
      { line: 3, method: "toLocaleDateString" },
      { line: 4, method: "toLocaleString" },
      { line: 5, method: "toLocaleString" },
      { line: 6, method: "toLocaleString" },
      { line: 10, method: "toLocaleDateString" },
    ],
  );
  assert.match(formatViolation(hits[0]), /shared\.hhmm.*Intl\.DateTimeFormat.*web-latency\.md/);
});

test("allows cached Intl formatters, zero-arg number toLocaleString, and comments or strings", () => {
  const valid = `
// new Date().toLocaleTimeString()
/* d.toLocaleDateString("sv-SE") */
const note = "d.toLocaleDateString('en-US')";
const tpl = \`plain text .toLocaleTimeString()\`;
const FMT = new Intl.DateTimeFormat("en-US", { month: "short", day: "numeric" });
const NUM = new Intl.NumberFormat("en-US");
const label = FMT.format(new Date(ts));
const formatted = NUM.format(1234);
const chars = count.toLocaleString();
const lower = query.toLocaleLowerCase();
`;
  assert.deepEqual(findPerCallToLocale(valid, "web/valid.js"), []);
});

test("cached formatters in diagnostics.js and topics.js preserve ZH/EN output and follow language switches", () => {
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

  // Switch back to ZH
  lang = "zh";
  assert.equal(sandbox.window.duomuDiagnostics.copyReport("hub", report).split("\n")[2], expectedDiagStamp("zh-CN"));
});
