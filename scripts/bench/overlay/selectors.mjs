// Per-selector style cost for one scenario, from Chrome's selector statistics.
import { parseArgs } from "node:util";
import { openBench } from "./lib.mjs";
import { SCENARIOS } from "./scenarios.mjs";

const { values } = parseArgs({ options: {
  demo: { type: "string" }, profile: { type: "string", default: "desktop" }, only: { type: "string" }, top: { type: "string", default: "30" }, help: { type: "boolean", short: "h" },
} });
if (values.help || !values.demo || !values.only) {
  console.log("Usage: node selectors.mjs --demo DIR --only SCENARIO [--profile mobile|desktop] [--top 30]");
  process.exit(values.help ? 0 : 2);
}
const scenario = SCENARIOS[values.profile][values.only];
const bench = await openBench({ demo: values.demo, profile: values.profile, rtt: 20, cpu: 1 });
try {
  const { page, cdp } = bench;
  const total = await page.evaluate(() => ({ elements: document.querySelectorAll("*").length,
    big: [...document.querySelectorAll("#app > *, #app > .main > *, body > *")].map((e) => [e.id || e.className, e.querySelectorAll("*").length]).sort((a, b) => b[1] - a[1]).slice(0, 8) }));
  console.log(JSON.stringify(total));
  await scenario.reset?.(page);
  await page.waitForTimeout(600);
  const events = [];
  cdp.on("Tracing.dataCollected", (e) => events.push(...e.value));
  await cdp.send("Tracing.start", { transferMode: "ReportEvents", traceConfig: { includedCategories: ["devtools.timeline", "blink", "disabled-by-default-blink.debug", "disabled-by-default-devtools.timeline.stack", "disabled-by-default-devtools.timeline", "disabled-by-default-devtools.timeline.invalidationTracking"] } });
  await page.evaluate(([e, r]) => window.__benchArm(e, r, ""), [scenario.event || "click", scenario.ready]);
  await scenario.act(page);
  await page.evaluate(() => window.__benchDone);
  const done = new Promise((resolve) => cdp.once("Tracing.tracingComplete", resolve));
  await cdp.send("Tracing.end");
  await done;
  for (const e of events.filter((e) => e.name === "UpdateLayoutTree" && (e.dur || 0) > 2000)) console.log("recalc", (e.dur / 1000).toFixed(1) + "ms", "elements", e.args?.elementCount);
  const by = new Map();
  for (const e of events) for (const t of e.args?.selector_stats?.selector_timings || []) {
    const row = by.get(t.selector) || { ms: 0, tries: 0, hits: 0 };
    row.ms += t["elapsed (us)"] / 1000; row.tries += t.match_attempts; row.hits += t.match_count;
    by.set(t.selector, row);
  }
  const top = [...by].sort((a, b) => b[1].ms - a[1].ms).slice(0, Number(values.top));
  console.log("selector total ms", [...by.values()].reduce((s, r) => s + r.ms, 0).toFixed(1), "selectors", by.size);
  for (const [selector, r] of top) console.log(r.ms.toFixed(2).padStart(8), String(r.tries).padStart(8), String(r.hits).padStart(6), selector.slice(0, 170));
  const inv = new Map();
  for (const e of events.filter((e) => e.name === "StyleRecalcInvalidationTracking" || e.name === "StyleInvalidatorInvalidationTracking")) {
    const d = e.args.data, k = [d.reason, d.extraData, (d.nodeName || "").slice(0, 60), JSON.stringify(d.invalidationList || "").slice(0, 120)].join(" | ");
    inv.set(k, (inv.get(k) || 0) + 1);
  }
  const wide = events.filter((e) => /InvalidationTracking$/.test(e.name) && /^(BODY|HTML|DIV id='app')/.test(e.args.data.nodeName || ""));
  const seen = new Set();
  for (const e of wide) {
    const { frame, nodeId, stackTrace, ...data } = e.args.data;
    const text = JSON.stringify(data) + " @ " + (stackTrace || []).slice(0, 4).map((f) => f.functionName + " " + f.url.split("/").pop() + ":" + f.lineNumber).join(" < ");
    if (!seen.has(text)) seen.add(text), console.log("WIDE", text.slice(0, 900));
  }
  for (const e of events.filter((e) => e.name === "UpdateLayoutTree" && (e.args?.elementCount || 0) > 1000)) {
    console.log("RECALC", e.args.elementCount, (e.args.beginData?.stackTrace || []).slice(0, 5).map((f) => f.functionName + " " + f.url.split("/").pop() + ":" + f.lineNumber).join(" < "));
  }
  console.log("-- invalidations");
  for (const [k, n] of [...inv].sort((a, b) => b[1] - a[1]).slice(0, 25)) console.log(n, k);
} finally {
  await bench.close();
}
