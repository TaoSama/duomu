import { existsSync, readFileSync, statSync } from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import { fileURLToPath } from "node:url";

const require = createRequire(import.meta.url);
const ORIGIN = "http://collie-bench.local";
const MIME = { ".html": "text/html; charset=utf-8", ".js": "text/javascript; charset=utf-8", ".css": "text/css; charset=utf-8",
  ".svg": "image/svg+xml", ".png": "image/png", ".webp": "image/webp", ".woff2": "font/woff2", ".json": "application/json" };
const fixture = readFileSync(fileURLToPath(new URL("fixture.js", import.meta.url)), "utf8");

export const PROFILES = {
  mobile: { viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true, deviceScaleFactor: 2 },
  desktop: { viewport: { width: 1440, height: 900 }, deviceScaleFactor: 1 },
};

// The demo keeps its data in a closure, so scale it where the tables are made.
function scaledDemo(source) {
  const swap = (text, from, to) => {
    if (!text.includes(from)) throw new Error("demo.js changed, cannot find: " + from);
    return text.replace(from, to);
  };
  let out = swap(source, "    await wait(60);\n", "    await wait(window.__benchRTT ?? 20);\n");
  out = swap(out, "  // ───────────────────────────── streams\n",
    "  window.__benchScaleDemo({ agents, workers, external, history, entries, agent });\n  // ───────────────────────────── streams\n");
  return fixture + "\n" + out + "\nwindow.__benchWrapFetch();\n";
}

// demo.sh appends body:has() rules for its badge. They dominate style
// recalculation and do not exist in the real app.
const withoutDemoCSS = (css) => css.split("/* demo only */")[0] + "\n.demo-badge { display: none; }\n";

export async function openBench({ demo, profile, rtt, cpu, hash = "#/collie", scale }) {
  const { chromium } = require(process.env.PLAYWRIGHT_MODULE || "playwright");
  const browser = await chromium.launch();
  const context = await browser.newContext({ ...PROFILES[profile], serviceWorkers: "block", locale: "zh-CN" });
  const root = path.resolve(demo);
  await context.route("**/*", (route) => {
    const url = new URL(route.request().url());
    if (url.origin !== ORIGIN) return route.abort();
    const rel = url.pathname === "/" ? "/index.html" : url.pathname;
    let file = path.join(root, rel);
    if (rel.startsWith("/img/")) file = path.join(root, "..", rel);
    if (!existsSync(file) || statSync(file).isDirectory()) return route.fulfill({ status: 404, body: "" });
    const body = readFileSync(file);
    return route.fulfill({ contentType: MIME[path.extname(file)] || "application/octet-stream",
      body: rel === "/demo.js" ? scaledDemo(body.toString("utf8")) : rel === "/app-router.css" ? withoutDemoCSS(body.toString("utf8")) : body });
  });
  await context.addInitScript(installProbe);
  await context.addInitScript((v) => { window.__benchRTT = v.rtt; if (v.scale) window.__benchScale = v.scale; }, { rtt, scale });
  const page = await context.newPage();
  page.setDefaultTimeout(30000);
  const errors = [];
  page.on("pageerror", (e) => errors.push(e.message));
  await page.goto(ORIGIN + "/?clean" + hash, { waitUntil: "load" });
  await page.locator("#app").waitFor();
  await page.waitForTimeout(2500); // boot, prefetches and idle work settle
  const cdp = await context.newCDPSession(page);
  await cdp.send("Performance.enable");
  if (cpu > 1) await cdp.send("Emulation.setCPUThrottlingRate", { rate: cpu });
  return { browser, page, cdp, errors, close: () => browser.close() };
}

// `click` to the frame that shows the content: the check runs in rAF, and a
// message posted from there arrives after that frame has been painted.
function installProbe() {
  window.__benchArm = (event, ready, feedback, limit = 20000) => {
    const test = (src) => src ? new Function("return (" + src + ")") : null;
    const isReady = test(ready), isFeedback = test(feedback);
    let requestsAt = 0;
    window.__benchDone = new Promise((resolve, reject) => {
      const onEvent = (e) => {
        removeEventListener(event, onEvent, true);
        const start = e.timeStamp, delay = performance.now() - start, nodes = { n: 0 };
        requestsAt = (window.__benchRequests || []).length;
        const seen = new MutationObserver((list) => { for (const m of list) nodes.n += m.addedNodes.length; });
        seen.observe(document.documentElement, { childList: true, subtree: true });
        let feedbackAt = null;
        // A busy page starts the next frame before it hands out the message.
        const after = (fn) => { let ran = false; const once = () => { if (!ran) { ran = true; fn(); } }; const c = new MessageChannel(); c.port1.onmessage = once; c.port2.postMessage(0); requestAnimationFrame(once); };
        const frame = () => {
          const now = performance.now();
          if (feedbackAt === null && isFeedback?.()) { feedbackAt = -1; after(() => { feedbackAt = performance.now() - start; }); }
          if (isReady()) {
            after(() => {
              const total = performance.now() - start;
              seen.disconnect();
              resolve({ total, delay, feedback: feedbackAt > 0 ? feedbackAt : null, added: nodes.n,
                requests: (window.__benchRequests || []).slice(requestsAt).map((r) => ({ path: r.path, start: r.start - start, end: r.end && r.end - start })) });
            });
          } else if (now - start > limit) { seen.disconnect(); reject(new Error("content did not appear")); }
          else requestAnimationFrame(frame);
        };
        requestAnimationFrame(frame);
      };
      addEventListener(event, onEvent, true);
    });
    window.__benchDone.catch(() => {});
  };
}

async function metrics(cdp) {
  const { metrics: rows } = await cdp.send("Performance.getMetrics");
  return Object.fromEntries(rows.map((r) => [r.name, r.value]));
}

export async function sample(bench, scenario) {
  const { page, cdp } = bench;
  await scenario.reset?.(page);
  await page.waitForTimeout(scenario.settle ?? 250);
  await scenario.point?.(page); // the pointer is there before the click
  await page.evaluate(([e, r, f]) => window.__benchArm(e, r, f), [scenario.event || "click", scenario.ready, scenario.feedback || ""]);
  const before = await metrics(cdp);
  await scenario.act(page);
  const row = await page.evaluate(() => window.__benchDone);
  const after = await metrics(cdp);
  for (const [name, key] of [["script", "ScriptDuration"], ["style", "RecalcStyleDuration"], ["layout", "LayoutDuration"], ["task", "TaskDuration"]]) {
    row[name] = (after[key] - before[key]) * 1000;
  }
  return row;
}

export function percentile(values, p) {
  const sorted = values.filter(Number.isFinite).sort((a, b) => a - b);
  return sorted.length ? Math.round(sorted[Math.min(sorted.length - 1, Math.ceil(sorted.length * p) - 1)] * 10) / 10 : null;
}
