// Benchmark of the phone tab bar: how long from lifting the finger to the
// target tab's real content being painted. Starts one synthetic hub per
// front end (internal/duomu/perf_hub_test.go) and alternates between them, so
// drift on a shared machine hits both alike. See docs/runbook/web-perf.md.
import { spawn } from "node:child_process";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import { cpus, loadavg } from "node:os";
import path from "node:path";
import { parseArgs } from "node:util";

const TABS = ["today", "tasks", "chat", "inbox", "more"];
const COOKIE = { name: "duomu_token", value: "perf-hub-test-token" };
const PHONE = { width: 390, height: 844 };
const HUB_START_MS = 60000;
const SWITCH_TIMEOUT_MS = 5000;
const PAGE_TIMEOUT_MS = 20000;
const TARGET_MS = 20;
const NOISE_RATIO = 1.15;
const MUTATE = { tasks: "tasks", chat: "chat", inbox: "inbox", today: "tasks", more: "tasks" };
const SHOWS_CHANGE = new Set(["tasks", "chat", "inbox"]); // the others are only timed

const HELP = `Usage: node scripts/bench/mobile-tabs.mjs --hub-bin FILE --web LABEL=DIR [options]

  --hub-bin FILE       test binary: go test -c -o FILE ./internal/duomu
  --web LABEL=DIR      web/ directory to serve; repeat to compare front ends.
                       LABEL@FILE=DIR uses another hub binary for that label
  --browser NAME       chromium | webkit (default chromium)
  --cpu N              CPU slowdown, chromium only (default 1)
  --rtt MS[,MS...]     added round trip per request (default 20)
  --tabs A,B           tabs to measure (default ${TABS.join(",")})
  --scenarios A,B      first,repeat,changed,load (default first,repeat,changed)
  --runs N             samples per tab and scenario (default 20)
  --settle MS          wait after the page is usable before the first tap (default 1500)
  --pause MS           wait between taps (default 400)
  --change-wait MS     wait between a data change and the tap (default 0)
  --from TAB           tab to come from in scenario first (default chat; chat itself comes from more)
  --port N             first hub port (default 18920)
  --out DIR            write raw.json and summary.md here
  --trace              also save one chromium trace per tab
  -h, --help           show this help
`;

const { values: opt } = parseArgs({
  options: {
    "hub-bin": { type: "string" }, web: { type: "string", multiple: true }, browser: { type: "string", default: "chromium" },
    cpu: { type: "string", default: "1" }, rtt: { type: "string", default: "20" }, tabs: { type: "string", default: TABS.join(",") },
    scenarios: { type: "string", default: "first,repeat,changed" }, runs: { type: "string", default: "20" },
    settle: { type: "string", default: "1500" }, pause: { type: "string", default: "400" }, "change-wait": { type: "string", default: "0" },
    from: { type: "string", default: "chat" }, port: { type: "string", default: "18920" }, out: { type: "string" },
    trace: { type: "boolean", default: false }, help: { type: "boolean", short: "h", default: false },
  },
});
if (opt.help) { process.stdout.write(HELP); process.exit(0); }
if (!opt["hub-bin"] || !opt.web?.length) { process.stderr.write(HELP); process.exit(2); }

const num = (name) => {
  const n = Number(opt[name]);
  if (!Number.isFinite(n) || n < 0) throw new Error(`--${name} must be a non-negative number`);
  return n;
};
const runs = num("runs"), cpu = num("cpu"), settle = num("settle"), pause = num("pause"), changeWait = num("change-wait");
const tabs = opt.tabs.split(","), scenarios = opt.scenarios.split(","), rtts = opt.rtt.split(",").map(Number);
for (const tab of tabs) if (!TABS.includes(tab)) throw new Error(`unknown tab ${tab}`);
if (cpu > 1 && opt.browser !== "chromium") throw new Error("--cpu needs chromium");
const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

// Runs in the page. A tab counts as shown once its own rows, with text, sit
// inside the viewport of a visible, opaque view; the time is taken in the
// task after that frame, when it has been handed to the compositor.
function installProbe() {
  const READY = {
    today: ["#v-wb .wb-today-item, #v-wb .wb-agenda-reading, #v-today .mob-row", 1],
    tasks: ["#v-tasks .tp-item, #v-tasks .pt-row", 3],
    chat: ["#v-duomu .msg", 2],
    inbox: ["#v-auto .inbox-item", 6],
    more: ["#v-more .mob-row", 8],
  };
  const probe = window.__tabProbe = { lift: 0, wait: null, events: [], long: [], requests: 0 };
  const shown = (tab, marker) => {
    const [selector, min] = READY[tab];
    // Chat opens at the first unread message, so the newest one may be below
    // the fold: it counts once its row is in the list.
    let n = 0, found = !marker || (tab === "chat" && [...document.querySelectorAll(selector)].slice(-6).some((el) => el.textContent.includes(marker)));
    for (const el of document.querySelectorAll(selector)) {
      const r = el.getBoundingClientRect();
      if (!r.height || r.bottom <= 0 || r.top >= innerHeight) { if (n >= min && r.top >= innerHeight) break; continue; }
      if (!el.textContent.trim()) continue;
      if (n === 0 && !el.checkVisibility({ opacityProperty: true, visibilityProperty: true })) return false;
      n++;
      if (marker && el.textContent.includes(marker)) found = true;
      if (n >= min && found) return true;
    }
    return false;
  };
  const watch = (tab, marker, from) => new Promise((resolve) => {
    const result = probe.partial = { first: null, fresh: null, frames: 0 };
    const channel = new MessageChannel();
    let pending = "";
    channel.port1.onmessage = () => {
      const at = performance.now() - from();
      if (pending.includes("first")) result.first = at;
      if (pending.includes("fresh")) result.fresh = at;
      pending = "";
      if (result.first !== null && (!marker || result.fresh !== null)) resolve(result);
      else requestAnimationFrame(check);
    };
    const check = () => {
      if (from() === null) { requestAnimationFrame(check); return; }
      result.frames++;
      if (result.first === null && shown(tab, "")) pending += "first";
      if (marker && shown(tab, marker)) pending += "fresh";
      if (pending) channel.port2.postMessage(0);
      else requestAnimationFrame(check);
    };
    requestAnimationFrame(check);
  });
  probe.arm = (tab, marker) => {
    probe.lift = null;
    probe.events.length = probe.long.length = 0;
    probe.requests = performance.getEntriesByType("resource").length;
    probe.wait = watch(tab, marker, () => probe.lift);
  };
  probe.fromLoad = (tab) => watch(tab, "", () => 0);
  probe.shown = shown;
  const lift = (e) => { if (probe.lift === null && e.target.closest?.("[data-mob-tab]")) probe.lift = e.timeStamp; };
  addEventListener("touchend", lift, { capture: true, passive: true });
  addEventListener("click", lift, { capture: true });
  const observe = (type, options, add) => {
    if (PerformanceObserver.supportedEntryTypes?.includes(type)) new PerformanceObserver((list) => list.getEntries().forEach(add)).observe({ type, ...options });
  };
  observe("event", { durationThreshold: 16 }, (e) => { if (e.name === "click") probe.events.push(e.duration); });
  observe("longtask", {}, (e) => probe.long.push(e.duration));
}

async function startHub(label, bin, dir, port) {
  const env = { ...process.env, DUOMU_PERF_ADDR: `127.0.0.1:${port}`, DUOMU_PERF_WEB: path.resolve(dir) };
  for (const name of ["DUOMU_HUB_URL", "DUOMU_CALLER_TOKEN", "COLLIE_HUB_URL", "COLLIE_CALLER_TOKEN", "HERDR_PANE_ID", "ZDOTDIR", "CODEX_HOME"]) delete env[name];
  const child = spawn(path.resolve(bin), ["-test.run", "^TestPerfHub$", "-test.timeout", "0"], { env, stdio: ["ignore", "pipe", "pipe"] });
  const hub = { label, child, origin: `http://127.0.0.1:${port}`, log: "" };
  await new Promise((resolve, reject) => {
    const timer = setTimeout(() => reject(new Error(`hub ${label} did not start:\n${hub.log}`)), HUB_START_MS);
    const read = (data) => { hub.log += data; if (hub.log.includes("perf hub ready")) { clearTimeout(timer); resolve(); } };
    child.stdout.on("data", read);
    child.stderr.on("data", read);
    child.on("exit", (code) => { clearTimeout(timer); reject(new Error(`hub ${label} exited (${code}):\n${hub.log}`)); });
  });
  return hub;
}

async function control(hub, route) {
  const res = await fetch(hub.origin + "/__perf/" + route, { method: "POST" });
  if (!res.ok) throw new Error(`${route}: ${await res.text()}`);
  return res.headers.get("content-type")?.includes("json") ? res.json() : null;
}

async function openPage(browser, hub, hash) {
  const context = await browser.newContext({ viewport: PHONE, isMobile: true, hasTouch: true, deviceScaleFactor: 2, locale: "zh-CN", serviceWorkers: "block" });
  await context.addCookies([{ ...COOKIE, url: hub.origin }]);
  await context.addInitScript(installProbe);
  const page = await context.newPage();
  page.setDefaultTimeout(PAGE_TIMEOUT_MS);
  const errors = [];
  page.on("pageerror", (err) => errors.push(err.message));
  let cdp = null;
  if (opt.browser === "chromium") {
    cdp = await context.newCDPSession(page);
    await cdp.send("Performance.enable");
    if (cpu > 1) await cdp.send("Emulation.setCPUThrottlingRate", { rate: cpu });
  }
  await page.goto(hub.origin + "/" + hash, { waitUntil: "commit" });
  return { context, page, cdp, errors };
}

const metrics = async (cdp) => cdp ? Object.fromEntries((await cdp.send("Performance.getMetrics")).metrics.map((m) => [m.name, m.value])) : null;

async function tapTab(view, tab, marker = "") {
  const { page, cdp } = view;
  await page.evaluate(([t, m]) => window.__tabProbe.arm(t, m), [tab, marker]);
  const before = await metrics(cdp);
  const box = await page.locator(`[data-mob-tab="${tab}"]`).boundingBox();
  await page.touchscreen.tap(box.x + box.width / 2, box.y + box.height / 2);
  // A tab that never shows its content is a result too, not a reason to stop.
  const result = await page.evaluate((ms) => Promise.race([window.__tabProbe.wait,
    new Promise((resolve) => setTimeout(() => resolve({ ...window.__tabProbe.partial, blank: true }), ms))]), SWITCH_TIMEOUT_MS);
  await sleep(pause);
  const after = await metrics(cdp);
  const page_ = await page.evaluate(() => {
    const p = window.__tabProbe, entries = performance.getEntriesByType("resource").slice(p.requests);
    return { event: Math.max(0, ...p.events), long: [...p.long], requests: entries.length, bytes: entries.reduce((n, e) => n + e.transferSize, 0),
      nodes: document.querySelectorAll("*").length };
  });
  const delta = before && { script: (after.ScriptDuration - before.ScriptDuration) * 1000, layout: (after.LayoutDuration - before.LayoutDuration) * 1000,
    style: (after.RecalcStyleDuration - before.RecalcStyleDuration) * 1000, layouts: after.LayoutCount - before.LayoutCount, heap: after.JSHeapUsedSize };
  return { ...result, ...page_, ...delta };
}

async function usable(view, start) {
  await view.page.waitForFunction((tab) => window.__tabProbe?.shown(tab, ""), start);
  await sleep(settle);
}

// Same fixed work every time: a slow result means someone else had the CPU.
const calibrate = (page) => page.evaluate(() => {
  const start = performance.now();
  let x = 0;
  for (let i = 0; i < 2e7; i++) x = (x * 31 + i) | 0;
  return performance.now() - start + (x === 1 ? 1 : 0);
});

const HASH = { today: "#/wb", tasks: "#/tasks", chat: "#/collie", inbox: "#/auto/inbox", more: "#/more" };
const startOf = (tab) => (tab !== opt.from ? opt.from : tab === "more" ? "chat" : "more");

const measure = {
  async first(browser, hub, add) {
    for (const tab of tabs) {
      const start = startOf(tab), view = await openPage(browser, hub, HASH[start]);
      try {
        await usable(view, start);
        add(tab, await tapTab(view, tab), view.errors);
      } finally { await view.context.close(); }
    }
  },
  async load(browser, hub, add) {
    for (const tab of tabs) {
      const view = await openPage(browser, hub, HASH[tab]);
      try {
        const result = await view.page.evaluate((t) => window.__tabProbe.fromLoad(t), tab);
        await sleep(settle);
        const total = await view.page.evaluate(() => ({ nodes: document.querySelectorAll("*").length, long: [...window.__tabProbe.long],
          api: performance.getEntriesByType("resource").filter((e) => e.name.includes("/api/")).map((e) => ({ url: e.name.replace(location.origin, ""), ms: e.duration, bytes: e.transferSize })) }));
        const m = await metrics(view.cdp);
        add(tab, { ...result, ...total, heap: m?.JSHeapUsedSize }, view.errors);
      } finally { await view.context.close(); }
    }
  },
};

async function session(browser, hub, scenario, count, add) {
  const view = await openPage(browser, hub, "#/collie");
  try {
    await usable(view, "chat");
    for (const tab of TABS) await tapTab(view, tab); // first visits are measured on their own
    for (let i = 0; i < count; i++) {
      for (const tab of tabs) {
        const kind = scenario === "changed" ? MUTATE[tab] : "";
        if (scenario === "changed" && !kind) continue;
        if (tabs.length === 1 || kind) await tapTab(view, tab === "more" ? "chat" : "more");
        let marker = "";
        if (kind) {
          const change = await control(hub, "mutate?kind=" + kind);
          if (SHOWS_CHANGE.has(tab)) marker = change.marker;
          if (changeWait) await sleep(changeWait);
        }
        add(tab, await tapTab(view, tab, marker), view.errors);
      }
    }
  } finally { await view.context.close(); }
}

const quantile = (list, q) => { if (!list.length) return NaN; const s = [...list].sort((a, b) => a - b); return s[Math.min(s.length - 1, Math.ceil(q * s.length) - 1)]; };
const fixed = (n) => (Number.isFinite(n) ? n.toFixed(1) : "–");

function summarize(samples) {
  const groups = Map.groupBy(samples, (s) => [s.rtt, s.scenario, s.tab, s.label].join("|"));
  const best = Math.min(...samples.map((s) => s.calibration));
  const rows = [...groups].map(([key, list]) => {
    const [rtt, scenario, tab, label] = key.split("|");
    const of = (name) => list.map((s) => s[name]).filter((n) => typeof n === "number");
    const p95 = quantile(of("first"), 0.95), fresh = of("fresh"), blank = list.filter((s) => typeof s.first !== "number").length;
    const stale = list.filter((s) => s.blank && typeof s.first === "number").length;
    const noisy = list.filter((s) => s.calibration > best * NOISE_RATIO).length;
    return { rtt, scenario, tab, label, n: list.length, p50: quantile(of("first"), 0.5), p95, max: of("first").length ? Math.max(...of("first")) : NaN,
      freshP95: fresh.length ? quantile(fresh, 0.95) : NaN, event: quantile(of("event"), 0.95), script: quantile(of("script"), 0.5),
      layout: quantile(of("layout"), 0.5), style: quantile(of("style"), 0.5), long: Math.max(0, ...list.flatMap((s) => s.long || [])),
      requests: quantile(of("requests"), 0.5), nodes: quantile(of("nodes"), 0.5), heap: quantile(of("heap"), 0.5) / 1048576, blank, stale, noisy };
  });
  const lines = [`Browser ${opt.browser}, CPU slowdown ${cpu}x, ${PHONE.width}x${PHONE.height}. Times in ms; target p95 ≤ ${TARGET_MS} (scenario load has no target).`, "",
    "| RTT | scenario | tab | web | n | p50 | p95 | max | ok | fresh p95 | event p95 | script | layout | style | longest task | requests | nodes | heap MB | blank | stale | noisy |",
    "| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |",
    ...rows.map((r) => `| ${[r.rtt, r.scenario, r.tab, r.label, r.n, fixed(r.p50), fixed(r.p95), fixed(r.max), r.scenario === "load" ? "–" : !r.blank && !r.stale && r.p95 <= TARGET_MS ? "yes" : "no",
      fixed(r.freshP95), fixed(r.event), fixed(r.script), fixed(r.layout), fixed(r.style), fixed(r.long), r.requests ?? "–", r.nodes, fixed(r.heap), r.blank, r.stale, r.noisy].join(" | ")} |`)];
  return lines.join("\n") + "\n";
}

const playwright = createRequire(import.meta.url)(process.env.COLLIE_TEST_PLAYWRIGHT || "playwright");
const hubs = [], samples = [], started = new Date().toISOString();
let browser;
try {
  for (const [i, spec] of opt.web.entries()) {
    const at = spec.indexOf("="), [label, bin] = spec.slice(0, at).split("@");
    if (at < 1) throw new Error("--web needs LABEL=DIR");
    hubs.push(await startHub(label, bin || opt["hub-bin"], spec.slice(at + 1), num("port") + i));
  }
  const launch = opt.browser === "chromium" ? { args: ["--no-sandbox", "--no-proxy-server"] } : {};
  const executable = process.env["COLLIE_TEST_" + opt.browser.toUpperCase()];
  if (executable) launch.executablePath = executable;
  browser = await playwright[opt.browser].launch(launch);
  const probe = await browser.newPage();
  for (const rtt of rtts) {
    for (const hub of hubs) await control(hub, "latency?ms=" + rtt);
    for (const scenario of scenarios) {
      const perPage = scenario === "repeat" || scenario === "changed" ? Math.min(5, runs) : 1;
      for (let done = 0; done < runs; done += perPage) {
        const order = (done / perPage) % 2 ? [...hubs].reverse() : hubs;
        for (const hub of order) {
          const calibration = await calibrate(probe), load = loadavg()[0];
          const add = (tab, sample, errors) => {
            if (errors.length) throw new Error(`${hub.label} page error: ${errors[0]}`);
            samples.push({ rtt, scenario, tab, label: hub.label, calibration, load, ...sample });
          };
          if (measure[scenario]) await measure[scenario](browser, hub, add);
          else await session(browser, hub, scenario, Math.min(perPage, runs - done), add);
        }
        process.stderr.write(`rtt ${rtt} ${scenario} ${Math.min(done + perPage, runs)}/${runs} load ${loadavg()[0].toFixed(1)}\n`);
      }
    }
  }
  if (opt.trace && opt.browser === "chromium" && opt.out) {
    mkdirSync(opt.out, { recursive: true });
    for (const hub of hubs) {
      const view = await openPage(browser, hub, "#/collie");
      await usable(view, "chat");
      await browser.startTracing(view.page, { path: path.join(opt.out, `trace-${hub.label}.json`), categories: ["devtools.timeline", "disabled-by-default-v8.cpu_profiler", "disabled-by-default-devtools.timeline", "blink.user_timing", "v8.execute"] });
      for (const tab of [...TABS, ...TABS]) { await view.page.evaluate((t) => performance.mark("tap " + t), tab); await tapTab(view, tab); }
      await browser.stopTracing();
      await view.context.close();
    }
  }
  const summary = summarize(samples);
  process.stdout.write(summary);
  if (opt.out) {
    mkdirSync(opt.out, { recursive: true });
    const cpuList = readFileSync("/proc/self/status", "utf8").match(/Cpus_allowed_list:\s*(.*)/)?.[1];
    writeFileSync(path.join(opt.out, "raw.json"), JSON.stringify({ started, finished: new Date().toISOString(), options: opt, cpu: cpus()[0].model, cpuList, samples }));
    writeFileSync(path.join(opt.out, "summary.md"), summary);
  }
} finally {
  await browser?.close();
  for (const hub of hubs) { hub.child.removeAllListeners("exit"); hub.child.kill("SIGTERM"); }
}
