#!/usr/bin/env node
// Root-level :has() style-invalidation benchmark.
//
// Compares two stylesheet variants on a large static DOM:
//   old — the selectors at --base-ref (default origin/main)
//   new — the narrowed sibling/component selectors in this worktree
//
// Workloads:
//   focus  — toggle :focus on the quote-note input (qd-note)
//   mutate — append/remove message rows inside the thread region
//
// Headline numbers come from untraced performance.now() samples taken after a
// warm-up, with variants run in alternating ABBA order per paired round. CDP
// tracing is a separate mechanism pass (it adds overhead, so it never times
// the headline samples) and reports RecalcStyles/UpdateLayoutTree time plus the
// recalculated element count.
//
// The harness page inlines every local stylesheet referenced by
// web/index.html in document order. It is a manual tool only; check.sh does
// not invoke it. Machine-specific Playwright/chromium locations are injected
// via flags or the PLAYWRIGHT_MODULE / DUOMU_TEST_PLAYWRIGHT /
// DUOMU_TEST_CHROMIUM environment variables (legacy COLLIE_TEST_* fallback).

import { createServer } from "node:http";
import { readFileSync, existsSync } from "node:fs";
import { execFileSync } from "node:child_process";
import { fileURLToPath } from "node:url";
import { dirname, resolve, join } from "node:path";
import { createRequire } from "node:module";
import { parseArgs } from "node:util";

const here = dirname(fileURLToPath(import.meta.url));
const repoRoot = resolve(here, "..", "..");
const webDir = join(repoRoot, "web");

const { values } = parseArgs({
  options: {
    iterations: { type: "string", default: "60" },
    rounds: { type: "string", default: "3" },
    threads: { type: "string", default: "2000" },
    variant: { type: "string", default: "both" }, // both | old | new
    workload: { type: "string", default: "all" }, // all | focus | mutate
    "base-ref": { type: "string", default: "origin/main" },
    "playwright-module": {
      type: "string",
      default: process.env.PLAYWRIGHT_MODULE || process.env.DUOMU_TEST_PLAYWRIGHT || process.env.COLLIE_TEST_PLAYWRIGHT || "playwright",
    },
    "chromium-path": {
      type: "string",
      default: process.env.DUOMU_TEST_CHROMIUM || process.env.COLLIE_TEST_CHROMIUM || process.env.PLAYWRIGHT_CHROMIUM_PATH || "",
    },
    help: { type: "boolean", short: "h" },
  },
});

if (values.help) {
  console.log(`Usage: node scripts/bench/root-has-style-invalidation.mjs [options]

Options:
  --iterations N   toggles/mutations per round per workload (default 60; reported runs use >= 50)
  --rounds N       paired ABBA rounds per variant (default 3)
  --threads N      message rows seeded inside #super-thread (default 2000)
  --variant V      old | new | both (default both)
  --workload W     focus | mutate | all (default all)
  --base-ref R     git ref supplying the old stylesheets (default origin/main)
  --playwright-module P  require() path/name for playwright (env PLAYWRIGHT_MODULE / DUOMU_TEST_PLAYWRIGHT)
  --chromium-path P      chromium executable (env DUOMU_TEST_CHROMIUM / PLAYWRIGHT_CHROMIUM_PATH);
                         omit to use Playwright's bundled browser
  -h, --help       show this help`);
  process.exit(0);
}

const iterations = Number(values.iterations);
const rounds = Number(values.rounds);
const threadCount = Number(values.threads);
if (!Number.isInteger(iterations) || iterations < 1) throw new Error("--iterations must be a positive integer");
if (!Number.isInteger(rounds) || rounds < 1) throw new Error("--rounds must be a positive integer");
if (!Number.isInteger(threadCount) || threadCount < 1) throw new Error("--threads must be a positive integer");
if (!["old", "new", "both"].includes(values.variant)) throw new Error("--variant must be old, new or both");
if (!["focus", "mutate", "all"].includes(values.workload)) throw new Error("--workload must be focus, mutate or all");
if (values["chromium-path"] && !existsSync(values["chromium-path"])) {
  throw new Error(`chromium executable not found: ${values["chromium-path"]}`);
}

// ── stylesheet loading ──────────────────────────────────────────────────────

function referencedCssFiles() {
  const html = readFileSync(join(webDir, "index.html"), "utf8");
  const files = [];
  const re = /<link[^>]+rel="stylesheet"[^>]*href="([^"]+)"/g;
  let m;
  while ((m = re.exec(html))) {
    const href = m[1];
    if (href.startsWith("/") && href.endsWith(".css")) files.push(href.slice(1).split("?")[0]);
  }
  return files;
}

// The two files whose root-level :has selectors this change rewrites. The old
// variant takes their exact base-ref text; every other stylesheet is the
// worktree file for both variants so the A/B difference is isolated.
const SWAPPED = ["app-chat-quotes.css", "file-quotes.css"];
const OLD_MARKERS = ["#v-duomu:has(.qd-note:focus)", "body:has(#app.has-file)"];

function loadCss(variant, files) {
  const parts = [];
  for (const rel of files) {
    let css;
    if (variant === "old" && SWAPPED.includes(rel)) {
      css = execFileSync("git", ["show", `${values["base-ref"]}:web/${rel}`], { cwd: repoRoot, encoding: "utf8" });
    } else {
      css = readFileSync(join(webDir, rel), "utf8");
    }
    parts.push(`/* ===== ${rel} ===== */\n${css}`);
  }
  const bundled = parts.join("\n");
  if (variant === "old") {
    for (const marker of OLD_MARKERS) {
      if (!bundled.includes(marker)) {
        throw new Error(`base ref ${values["base-ref"]} no longer contains ${marker}; pass --base-ref <rev before the narrowing>`);
      }
    }
  }
  return bundled;
}

// ── fixture DOM ────────────────────────────────────────────────────────────

function rowHtml(i) {
  return `<div class="msg user mine" data-i="${i}">
    <div class="qs"><div class="chat-quote-sent"><span class="re-who">Duomu</span><span class="q-t">引用的上文消息内容 ${i}</span></div></div>
    <div class="bubble"><div class="md"><p>这是第 ${i} 条压测消息，包含<strong>粗体</strong>、<a href="#">链接</a>与<code>code</code>。</p><p>第二段文本，用来撑大样式树与布局树。</p></div></div>
    <div class="msg-acts"><button type="button" aria-label="回复"></button><button type="button" aria-label="引用"></button><button type="button" aria-label="更多"></button></div>
  </div>`;
}

function buildPageHtml(css, threads) {
  const rows = Array.from({ length: threads }, (_, i) => rowHtml(i)).join("");
  return `<!doctype html>
<html lang="zh">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>root-has bench</title>
<style>${css}</style>
</head>
<body class="show-main">
<div id="app" class="app has-file">
  <main class="main">
    <div class="decided" id="decided" role="status" hidden><span class="dot done"></span><span class="t">一条已处理的决策</span><button type="button" aria-label="关闭">×</button></div>
    <section class="view" id="v-duomu">
      <header class="d-head">
        <button type="button" class="icon-btn sidebar-toggle" aria-label="收起会话列表"></button>
        <button type="button" class="icon-btn back" aria-label="返回"></button>
        <div class="d-title"><div class="d-name">Duomu <span class="kind"></span></div></div>
        <div class="hdr-slots" id="duomu-hdr-slots"></div>
        <button type="button" class="icon-btn" id="super-search-btn" aria-label="搜索"></button>
        <div class="menu-wrap task-wrap"><button type="button" class="icon-btn" id="task-btn" aria-label="任务"></button></div>
        <div class="menu-wrap"><button type="button" class="icon-btn" data-menu="duomu-menu" aria-label="更多"></button></div>
      </header>
      <div class="thread" id="super-thread">${rows}</div>
      <div class="working-row" id="super-working" hidden></div>
      <form class="composer" id="super-composer">
        <button type="button" class="super-jump" id="super-jump" hidden>跳到最新消息</button>
        <div class="pending-wrap" id="pending-wrap" hidden></div>
        <div class="cbox">
          <div class="chat-quotes-draft chat-quotes-open">
            <div class="qd-head"><b class="qd-count">2 段引用</b><button type="button" class="chat-quote-toggle">2 段引用</button><span class="qd-destination">· 发到「Duomu」</span><span class="spacer"></span><button type="button" data-q-remove>全部移除</button></div>
            <div class="qd-rows">
              <div class="qd-it"><div class="qd-src"><span class="n">1</span><a class="f chat-quote-source">Duomu · 刚才</a></div><div class="qd-q">被引用的第一段原文，足够长以产生换行与裁剪。</div><input class="qd-note" data-id="q1" placeholder="写意见（可不填）" aria-label="对第 1 段的意见"></div>
              <div class="qd-it"><div class="qd-src"><span class="n">2</span><a class="f chat-quote-source">Duomu · 刚才</a></div><div class="qd-q">被引用的第二段原文，同样包含一些文本。</div><input class="qd-note" data-id="q2" placeholder="写意见（可不填）" aria-label="对第 2 段的意见"></div>
            </div>
          </div>
          <div class="composer-editor"><textarea id="super-input" rows="1" placeholder="告诉 Duomu 你要做什么…"></textarea></div>
        </div>
        <div class="cbar"><button type="button" class="icon-btn attach" aria-label="添加"></button></div>
      </form>
    </section>
  </main>
</div>
<div class="toasts" id="toasts"><div class="toast for-file">文件预览提示</div></div>
</body>
</html>`;
}

// ── in-page workloads (self-contained, serialized by Playwright) ───────────

async function focusBatch(n) {
  const input = document.querySelector(".qd-note");
  const dHead = document.querySelector(".d-head");
  const qdHead = document.querySelector(".qd-head");
  const samples = [];
  const focus = [];
  const blur = [];
  const flush = () => {
    void dHead.offsetHeight;
    void qdHead.offsetHeight;
    void getComputedStyle(dHead).display;
    void getComputedStyle(qdHead).display;
  };
  input.blur();
  flush();
  for (let i = 0; i < n; i += 1) {
    const phase = i % 2 === 0 ? "focus" : "blur";
    const t0 = performance.now();
    if (phase === "focus") input.focus({ preventScroll: true });
    else input.blur();
    flush();
    const dt = performance.now() - t0;
    samples.push(dt);
    (phase === "focus" ? focus : blur).push(dt);
  }
  input.blur();
  flush();
  return { samples, focus, blur };
}

async function mutateBatch(n) {
  const thread = document.getElementById("super-thread");
  const samples = [];
  for (let i = 0; i < n; i += 1) {
    const row = document.createElement("div");
    row.className = "msg user mine bench-row";
    row.innerHTML = '<div class="bubble"><div class="md"><p>动态插入的压测消息 ' + i + "</p></div></div>" +
      '<div class="msg-acts"><button type="button"></button><button type="button"></button></div>';
    const t0 = performance.now();
    thread.appendChild(row);
    void thread.offsetHeight;
    row.remove();
    void thread.offsetHeight;
    samples.push(performance.now() - t0);
  }
  return { samples };
}

async function correctnessProbe() {
  const input = document.querySelector(".qd-note");
  const dHead = document.querySelector(".d-head");
  const qdHead = document.querySelector(".qd-head");
  const toasts = document.querySelector(".toasts");
  const out = { media: window.matchMedia("(max-height: 500px) and (pointer: coarse)").matches };
  input.focus({ preventScroll: true });
  void dHead.offsetHeight;
  out.activeIsNote = document.activeElement === input;
  out.noteMatchesFocus = input.matches(":focus");
  out.domRootHas = !!document.querySelector("#v-duomu:has(.qd-note:focus)");
  out.domSiblingHas = !!document.querySelector("#v-duomu > .d-head:has(~ #super-composer .qd-note:focus)");
  out.dHeadDisplayFocused = getComputedStyle(dHead).display;
  out.qdHeadDisplayFocused = getComputedStyle(qdHead).display;
  input.blur();
  void dHead.offsetHeight;
  out.dHeadDisplayBlurred = getComputedStyle(dHead).display;
  out.toastsBottom = getComputedStyle(toasts).bottom;
  return out;
}

// ── stats ──────────────────────────────────────────────────────────────────

function quantile(sorted, p) {
  if (!sorted.length) return NaN;
  const idx = Math.min(sorted.length - 1, Math.ceil((p / 100) * sorted.length) - 1);
  return sorted[idx];
}

function summarize(samples) {
  if (!samples || !samples.length) return { n: 0, median: NaN, p90: NaN, mean: NaN };
  const sorted = [...samples].sort((a, b) => a - b);
  return { n: sorted.length, median: quantile(sorted, 50), p90: quantile(sorted, 90), mean: sorted.reduce((a, b) => a + b, 0) / sorted.length };
}

function deltaPct(next, prev) {
  if (!Number.isFinite(prev) || prev === 0) return NaN;
  return ((next - prev) / prev) * 100;
}

// ── CDP trace (mechanism pass; never used for headline wall time) ──────────

async function traceBatch(page, fn) {
  const client = await page.context().newCDPSession(page);
  const events = [];
  client.on("Tracing.dataCollected", (e) => events.push(...(e.value || [])));
  let resolveComplete;
  const complete = new Promise((r) => { resolveComplete = r; });
  client.once("Tracing.tracingComplete", resolveComplete);
  await client.send("Tracing.start", { categories: "devtools.timeline,disabled-by-default-devtools.timeline,blink" });
  const result = await fn();
  await client.send("Tracing.end");
  await complete;
  await client.detach().catch((e) => console.warn("bench: CDP detach failed:", e?.message || e));
  const raw = {};
  for (const ev of events) {
    if (ev.ph === "X" && typeof ev.dur === "number") raw[ev.name] = (raw[ev.name] || 0) + ev.dur / 1000;
  }
  const styleName = raw.RecalcStyles > 0 ? "RecalcStyles" : "Document::recalcStyle";
  const layoutName = raw.UpdateLayoutTree > 0 ? "UpdateLayoutTree" : "Document::rebuildLayoutTree";
  // In current Chromium the DevTools RecalcStyles slice is folded into the
  // UpdateLayoutTree event, which carries args.elementCount (elements whose
  // layout tree was rebuilt) — the direct proxy for invalidation scope.
  const elementCount = events
    .filter((e) => e.ph === "X" && e.name === "UpdateLayoutTree" && Number.isFinite(e.args?.elementCount))
    .reduce((a, e) => a + e.args.elementCount, 0);
  return {
    result,
    totals: { RecalcStyles: raw[styleName] || 0, UpdateLayoutTree: raw[layoutName] || 0 },
    elementCount,
    styleName,
  };
}

// ── server ────────────────────────────────────────────────────────────────

function startServer(pages) {
  return new Promise((resolve, reject) => {
    const server = createServer((req, res) => {
      const variant = new URL(req.url, "http://127.0.0.1").searchParams.get("v") || "new";
      const html = pages[variant];
      if (!html) {
        res.writeHead(404);
        res.end("unknown variant");
        return;
      }
      res.writeHead(200, { "content-type": "text/html; charset=utf-8" });
      res.end(html);
    });
    server.on("error", reject);
    server.listen(0, "127.0.0.1", () => resolve(server));
  });
}

function readLoadAvg() {
  try { return readFileSync("/proc/loadavg", "utf8").trim(); } catch { return "n/a"; }
}

async function main() {
  const require = createRequire(import.meta.url);
  const { chromium } = require(values["playwright-module"]);
  const files = referencedCssFiles();
  const cssOld = loadCss("old", files);
  const cssNew = loadCss("new", files);
  const pages = { old: buildPageHtml(cssOld, threadCount), new: buildPageHtml(cssNew, threadCount) };
  const server = await startServer(pages);
  const port = server.address().port;
  const base = `http://127.0.0.1:${port}/`;

  const launchOpts = { args: ["--no-sandbox", "--disable-dev-shm-usage"] };
  if (values["chromium-path"]) launchOpts.executablePath = values["chromium-path"];
  const browser = await chromium.launch(launchOpts);

  const variantOrder = values.variant === "both" ? ["old", "new"] : [values.variant];
  const workloads = values.workload === "all" ? ["focus", "mutate"] : [values.workload];
  const allResults = {};
  const loadAvg = readLoadAvg();

  try {
    const context = await browser.newContext({ viewport: { width: 844, height: 380 }, deviceScaleFactor: 2, isMobile: true, hasTouch: true });
    const page = await context.newPage();
    const cdp = await context.newCDPSession(page);
    await cdp.send("Emulation.setDeviceMetricsOverride", { width: 844, height: 380, deviceScaleFactor: 2, mobile: true });
    await cdp.send("Emulation.setTouchEmulationEnabled", { enabled: true, maxTouchPoints: 5 });

    const probes = {};
    for (const variant of variantOrder) {
      await page.goto(`${base}?v=${variant}`, { waitUntil: "load" });
      await page.waitForFunction((n) => document.querySelectorAll("#super-thread .msg").length === n, threadCount);
      const probe = await page.evaluate(correctnessProbe);
      if (!probe.media) throw new Error(`[${variant}] short-coarse media query did not match`);
      probes[variant] = probe;
    }
    if (variantOrder.length === 2) assertEquivalence(probes.old, probes.new);

    for (const workload of workloads) {
      for (const variant of variantOrder) allResults[variant] ??= {};
      for (const variant of variantOrder) {
        allResults[variant][workload] = { rounds: [] };
      }
      const batch = workload === "focus" ? focusBatch : mutateBatch;
      for (let r = 0; r < rounds; r += 1) {
        // ABBA: alternate which variant goes first to cancel thermal drift.
        const order = r % 2 === 0 ? variantOrder : [...variantOrder].reverse();
        for (const variant of order) {
          await page.goto(`${base}?v=${variant}`, { waitUntil: "load" });
          await page.waitForFunction((n) => document.querySelectorAll("#super-thread .msg").length === n, threadCount);
          await page.evaluate(batch, Math.min(10, iterations)); // warm-up on this fresh document
          const timed = await page.evaluate(batch, iterations); // headline: no tracing
          const traced = await traceBatch(page, () => page.evaluate(batch, iterations));
          allResults[variant][workload].rounds.push({
            timed,
            trace: traced.totals,
            elementCount: traced.elementCount,
            styleName: traced.styleName,
          });
        }
      }
      for (const variant of variantOrder) aggregateVariant(allResults[variant][workload]);
    }

    printReport({ probes, allResults, variantOrder, workloads, iterations, rounds, threadCount, cssFiles: files.length, loadAvg, baseRef: values["base-ref"] });
  } finally {
    await browser.close();
    await new Promise((r) => server.close(r));
  }
}

function assertEquivalence(oldP, newP) {
  const checks = [
    ["dHeadFocus", oldP.dHeadDisplayFocused, newP.dHeadDisplayFocused],
    ["dHeadBlur", oldP.dHeadDisplayBlurred, newP.dHeadDisplayBlurred],
    ["qdHeadFocus", oldP.qdHeadDisplayFocused, newP.qdHeadDisplayFocused],
    ["toastsBottom", oldP.toastsBottom, newP.toastsBottom],
  ];
  for (const [name, a, b] of checks) {
    if (a !== b) throw new Error(`visual equivalence broke for ${name}: old=${a} new=${b}`);
  }
  for (const p of [oldP, newP]) {
    if (p.dHeadDisplayFocused !== "none" || p.qdHeadDisplayFocused !== "none") {
      throw new Error("focus-hide rule did not apply in the emulated short-coarse viewport");
    }
  }
}

function aggregateVariant(data) {
  const rounds = data.rounds;
  const all = rounds.flatMap((r) => r.timed.samples);
  data.pooled = summarize(all);
  if (Array.isArray(rounds[0].timed.focus)) {
    data.pooledFocus = summarize(rounds.flatMap((r) => r.timed.focus));
    data.pooledBlur = summarize(rounds.flatMap((r) => r.timed.blur));
  }
  data.traceSum = {
    RecalcStyles: rounds.reduce((a, r) => a + r.trace.RecalcStyles, 0),
    UpdateLayoutTree: rounds.reduce((a, r) => a + r.trace.UpdateLayoutTree, 0),
    elementCount: rounds.reduce((a, r) => a + r.elementCount, 0),
  };
  data.roundMedians = rounds.map((r) => summarize(r.timed.samples).median);
}

function fmt(n, digits = 3) {
  return Number.isFinite(n) ? n.toFixed(digits) : "n/a";
}

function printReport(ctx) {
  const { probes, allResults, variantOrder, workloads, iterations, rounds, threadCount, cssFiles, loadAvg, baseRef } = ctx;
  console.log("=== root-level :has() narrowing benchmark ===");
  console.log(`base ref: ${baseRef}; css inlined: ${cssFiles}; rows: ${threadCount}; iterations/round: ${iterations}/${rounds} (ABBA)`);
  console.log(`loadavg at start: ${loadAvg}`);
  console.log("correctness probe (short-landscape coarse emulation; old/new computed styles asserted equal):");
  for (const v of variantOrder) {
    const p = probes[v];
    console.log(`  ${v}: media=${p.media} focus=${p.noteMatchesFocus} domRootHas=${p.domRootHas} domSiblingHas=${p.domSiblingHas}`);
    console.log(`       dHead(focus)=${p.dHeadDisplayFocused} dHead(blur)=${p.dHeadDisplayBlurred} qdHead(focus)=${p.qdHeadDisplayFocused} toasts.bottom=${p.toastsBottom}`);
  }
  console.log("");

  for (const workload of workloads) {
    const label = workload === "focus" ? "focus/blur qd-note (untraced headline)" : "thread append/remove (untraced headline)";
    console.log(`--- workload: ${label} ---`);
    console.log("variant | round medians (ms) | pooled median | p90 | RecalcStyles ms | LayoutTree ms | recalc elements");
    for (const v of variantOrder) {
      const d = allResults[v][workload];
      const perRound = d.roundMedians.map((x) => fmt(x)).join(", ");
      console.log(`${v} | ${perRound} | ${fmt(d.pooled.median)} | ${fmt(d.pooled.p90)} | ${fmt(d.traceSum.RecalcStyles, 1)} | ${fmt(d.traceSum.UpdateLayoutTree, 1)} | ${d.traceSum.elementCount}`);
      if (d.pooledFocus) {
        console.log(`  ${v} phase split: focus median ${fmt(d.pooledFocus.median)} ms | blur median ${fmt(d.pooledBlur.median)} ms`);
      }
    }
    if (variantOrder.length === 2) {
      const o = allResults.old[workload];
      const n = allResults.new[workload];
      const dMed = deltaPct(n.pooled.median, o.pooled.median);
      const dP90 = deltaPct(n.pooled.p90, o.pooled.p90);
      const dRecalc = deltaPct(n.traceSum.RecalcStyles, o.traceSum.RecalcStyles);
      const dLayout = deltaPct(n.traceSum.UpdateLayoutTree, o.traceSum.UpdateLayoutTree);
      const dElems = deltaPct(n.traceSum.elementCount, o.traceSum.elementCount);
      const paired = o.roundMedians.map((om, i) => deltaPct(n.roundMedians[i], om));
      console.log(`delta new vs old: median ${signed(dMed, 1)}% | p90 ${signed(dP90, 1)}% | RecalcStyles ${signed(dRecalc, 1)}% | LayoutTree ${signed(dLayout, 1)}% | recalc elements ${signed(dElems, 1)}%`);
      console.log(`paired round median deltas: ${paired.map((x) => `${signed(x, 1)}%`).join(", ")}`);
      if (o.pooledFocus) {
        console.log(`focus-phase median delta ${signed(deltaPct(n.pooledFocus.median, o.pooledFocus.median), 1)}% | blur-phase ${signed(deltaPct(n.pooledBlur.median, o.pooledBlur.median), 1)}%`);
      }
      console.log(`(negative = faster/fewer; trace is a separate pass and overlaps events, so its ms are corroboration only)`);
    }
    console.log("");
  }
}

function signed(n, digits) {
  if (!Number.isFinite(n)) return "n/a";
  return `${n >= 0 ? "+" : ""}${n.toFixed(digits)}`;
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});
