import { loadavg } from "node:os";
import { writeFileSync } from "node:fs";
import { parseArgs } from "node:util";
import { openBench, percentile, sample } from "./lib.mjs";
import { SCENARIOS } from "./scenarios.mjs";

const { values } = parseArgs({ options: {
  demo: { type: "string", multiple: true }, profile: { type: "string", default: "desktop" }, cpu: { type: "string", default: "1" },
  rtt: { type: "string", default: "20" }, rounds: { type: "string", default: "20" }, only: { type: "string", default: "" },
  json: { type: "string" }, help: { type: "boolean", short: "h" },
} });
if (values.help || !values.demo?.length) {
  console.log("Usage: node run.mjs --demo DIR [--demo DIR_B] [--profile mobile|desktop] [--cpu 1|4] [--rtt MS] [--rounds 20] [--only REGEX] [--json FILE]\nBuild DIR with DUOMU_DEMO_OUTPUT=DIR sh scripts/demo.sh. Two directories are sampled alternately. Set PLAYWRIGHT_MODULE to a Playwright install.");
  process.exit(values.help ? 0 : 2);
}
const names = Object.keys(SCENARIOS[values.profile]).filter((n) => new RegExp(values.only).test(n));
const rows = [], failures = [];
const benches = [];
try {
  for (const demo of values.demo) benches.push(await openBench({ demo, profile: values.profile, rtt: Number(values.rtt), cpu: Number(values.cpu) }));
  for (const name of names) {
    for (let round = -1; round < Number(values.rounds); round++) { // round -1 warms code up
      for (const [variant, bench] of benches.entries()) {
        try {
          const row = await sample(bench, SCENARIOS[values.profile][name]);
          if (round >= 0) rows.push({ name, variant, round, load: loadavg()[0], ...row });
        } catch (error) {
          failures.push({ name, variant, round, error: String(error.message).split("\n")[0] });
        }
      }
      if (failures.filter((f) => f.name === name).length >= 2 * benches.length) break;
    }
    for (const variant of benches.keys()) {
      const mine = rows.filter((r) => r.name === name && r.variant === variant);
      if (!mine.length) continue;
      const pick = (k, p) => percentile(mine.map((r) => r[k]), p);
      console.log([name.padEnd(24), "AB"[variant], `n=${mine.length}`, `total p50=${pick("total", .5)} p95=${pick("total", .95)}`,
        `feedback p95=${pick("feedback", .95)}`, `script=${pick("script", .5)} style=${pick("style", .5)} layout=${pick("layout", .5)} task=${pick("task", .5)}`,
        `added=${pick("added", .5)}`, `api=${percentile(mine.map((r) => r.requests.length), .5)}`, `load=${percentile(mine.map((r) => r.load), .5)}`].join("  "));
    }
  }
  for (const [i, bench] of benches.entries()) if (bench.errors.length) console.log("page errors", "AB"[i], [...new Set(bench.errors)].slice(0, 5));
} finally {
  await Promise.all(benches.map((b) => b.close()));
}
for (const f of failures.slice(0, 20)) console.log("FAILED", JSON.stringify(f));
if (values.json) writeFileSync(values.json, JSON.stringify({ ...values, date: new Date().toISOString(), rows, failures }));
