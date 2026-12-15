import { mkdir, readFile } from "node:fs/promises";
import { resolve, sep } from "node:path";
import { createRequire } from "node:module";
import { parseArgs } from "node:util";

// Run against a Duomu hub or a freshly built docs/demo fixture.
const { values } = parseArgs({ options: {
  url: { type: "string" },
  auth: { type: "boolean" },
  mobile: { type: "boolean" },
  rounds: { type: "string", default: "3" },
  lark: { type: "string", default: "6" },
  wechat: { type: "string", default: "3" },
  agents: { type: "string", default: "2" },
  screenshots: { type: "string" },
  proxy: { type: "string" },
  cdp: { type: "string" },
  fixture: { type: "string" },
  delay: { type: "string", default: "330" },
  help: { type: "boolean", short: "h" },
} });
if (values.help || !values.url) {
  console.log("Usage: node conv-open.mjs --url URL [--auth] [--mobile] [--rounds 3] [--lark 6] [--wechat 3] [--agents 2] [--cdp URL] [--proxy URL] [--fixture docs/demo] [--delay 330] [--screenshots DIR]");
  console.log("Use --auth to read the Duomu token from stdin. PLAYWRIGHT_MODULE can point to an existing Playwright installation.");
  process.exitCode = values.help ? 0 : 2;
} else {
  await run();
}

async function run() {
  const base = new URL(values.url);
  const fixture = values.fixture && resolve(values.fixture);
  const delay = Number(values.delay);
  if (!Number.isFinite(delay) || delay < 0) throw new Error("Invalid fixture delay");
  if ((fixture || values.screenshots) && !["localhost", "127.0.0.1", "[::1]"].includes(base.hostname)) {
    throw new Error("Screenshots require a local fixture");
  }
  const token = values.auth ? (await readFile("/dev/stdin", "utf8")).trim() : "";
  if (values.auth && !token) throw new Error("No token on stdin");
  const require = createRequire(import.meta.url);
  const { chromium, devices } = require(process.env.PLAYWRIGHT_MODULE || "playwright");
  const browser = values.cdp ? await chromium.connectOverCDP(values.cdp, { noDefaults: true }) : await chromium.launch();
  const samples = [], blocked = new Map(), failures = [];
  let context;
  try {
    context = await browser.newContext({
      proxy: values.proxy && { server: values.proxy },
      ...(values.mobile ? devices["Pixel 7"] : { viewport: { width: 1440, height: 900 } }),
      serviceWorkers: "block",
    });
    if (token) await context.addCookies([{ name: "collie_token", value: token, url: base.origin, httpOnly: true }]);
    const fixtureSource = fixture && await readFile(resolve(fixture, "demo.js"), "utf8");
    await context.route("**/*", async (route) => {
      const req = route.request(), url = new URL(req.url());
      if (["GET", "HEAD", "OPTIONS"].includes(req.method())) {
        if (fixture && url.origin === base.origin) {
          const path = resolve(fixture, url.pathname.slice(1) || "index.html");
          if (!path.startsWith(fixture + sep)) return route.abort();
          if (url.pathname === "/demo.js") {
            return route.fulfill({
              contentType: "text/javascript",
              body: fixtureSource + "\n(" + extendDemo.toString() + ")(" + delay + ");",
            });
          }
          return route.fulfill({ path }).catch(() => route.abort());
        }
        return route.continue();
      }
      const path = url.pathname;
      blocked.set(path, (blocked.get(path) || 0) + 1);
      await route.fulfill({ json: { ok: true } });
    });
    const page = await context.newPage();
    page.setDefaultTimeout(25000);
    const inbox = "#inbox-detail .conv-msgs";
    const main = "#super-thread .msg";
    const agent = "#thread :is(.msg, .termcard), #live .live-working";
    await context.addInitScript(() => {
      window.convOpenStreams = [];
      const NativeEventSource = window.EventSource;
      window.EventSource = class extends NativeEventSource {
        constructor(url, options) {
          super(url, options);
          if (!/\/api\/panes\/[^/]+\/chat(?:[?#]|$)/.test(url)) return;
          const stream = { started: performance.now() };
          window.convOpenStreams.push(stream);
          const first = (e) => {
            if (stream.first !== undefined) return;
            stream.first = performance.now() - stream.started;
            stream.bytes = new TextEncoder().encode(e.data).length;
          };
          for (const event of ["patch", "messages", "log", "live"]) this.addEventListener(event, first);
        }
      };
    });
    const observed = "#inbox-detail .conv-card, #v-duomu:not([hidden]), #detail:not([hidden]) .thread > *";
    const counts = [Number(values.lark), Number(values.wechat), Number(values.agents), Number(values.rounds)];
    if (!counts.every((n) => Number.isSafeInteger(n) && n >= 0) || !counts[3]) throw new Error("Invalid sample counts");

    async function open(selector, target) {
      await page.evaluate(({ selector, target, observed }) => {
        performance.clearResourceTimings();
        const visible = (el) => !!el?.getClientRects().length;
        window.convOpenMeasurement = new Promise((resolve, reject) => {
          const missingClick = setTimeout(() => reject(new Error("Click was not captured")), 24000);
          const click = (e) => {
            if (!e.target.closest(selector)) return;
            document.removeEventListener("click", click, true);
            clearTimeout(missingClick);
            const start = e.timeStamp;
            let stateFrame;
            const frame = (now) => {
              if (visible(document.querySelector(observed))) stateFrame ??= performance.now() - start;
              const el = document.querySelector(target);
              if (visible(el)) {
                resolve({ content: performance.now() - start, stateFrame, clickAt: start });
              } else if (now - start > 23000) {
                reject(new Error("Content did not render"));
              } else {
                requestAnimationFrame(frame);
              }
            };
            requestAnimationFrame(frame);
          };
          document.addEventListener("click", click, true);
        });
        window.convOpenMeasurement.catch(() => {});
      }, { selector, target, observed });
      await page.locator(selector).first().click();
      return page.evaluate(() => window.convOpenMeasurement);
    }

    const href = (hash) => new URL(hash, base).href;
    const sidebar = async () => { if (values.mobile) await page.evaluate(() => { location.hash = ""; }); };
    const closeDetail = async () => {
      const back = page.locator("[data-conv-close]").first();
      if (await back.isVisible()) {
        await back.click();
        await page.locator("#inbox-rows [data-conv]").first().waitFor();
      }
    };
    const showInbox = async () => {
      await page.evaluate(() => { location.hash = "#/auto"; });
      await page.locator("#v-auto:not([hidden])").waitFor();
      await closeDetail();
      await page.locator("#inbox-rows [data-conv]").first().waitFor();
    };
    const go = async () => {
      await page.goto(href("#/auto"), { waitUntil: "domcontentloaded" });
      await page.locator("#app").waitFor();
    };
    await go();
    if (values.screenshots) await mkdir(values.screenshots, { recursive: true });

    for (const [channel, count] of [["larkx", counts[0]], ["wechat", counts[1]]]) {
      if (!count) continue;
      try {
        await showInbox();
        await page.locator('[data-inbox-channel="' + channel + '"]').click();
        const ids = await page.locator("#inbox-rows [data-conv]").evaluateAll((rows, limit) =>
          rows.slice(0, limit).map((row) => row.dataset.conv), count);
        for (const [i, id] of ids.entries()) {
          for (let round = 0; round < counts[3]; round++) {
            try {
              const selector = '#inbox-rows [data-conv=' + JSON.stringify(id) + ']';
              await closeDetail();
              const { clickAt, ...res } = await open(selector, inbox);
              const metrics = await page.evaluate(({ id, clickAt, content }) => {
                const msgs = document.querySelector("#inbox-detail .conv-msgs");
                const entry = performance.getEntriesByType("resource").findLast((r) => {
                  const url = new URL(r.name);
                  return url.pathname === "/api/inbox/conv" && url.searchParams.get("id") === id;
                });
                const demo = performance.getEntriesByName("bench:" + id).findLast((r) => r.startTime >= clickAt);
                const end = entry?.responseEnd ?? (demo && demo.startTime + demo.duration);
                return {
                  topic: msgs.classList.contains("lark-topic-list"),
                  records: msgs.querySelectorAll("[data-msg-id]").length,
                  nodes: msgs.querySelectorAll("*").length,
                  api: entry?.duration ?? demo?.duration,
                  afterApi: end && clickAt + content - end,
                  ttfb: entry && entry.responseStart - entry.requestStart,
                  bytes: entry?.encodedBodySize,
                  timing: entry && Object.fromEntries(entry.serverTiming.map((e) => [e.name, e.duration])),
                };
              }, { id, clickAt, content: res.content });
              samples.push({ kind: metrics.topic ? "lark-topic" : channel, case: i + 1, round, ...res, ...metrics });
              if (process.env.BENCH_PROGRESS) console.error(JSON.stringify(samples.at(-1)));
              if (values.screenshots && round === 1) {
                await page.screenshot({ path: values.screenshots + "/" + channel + "-" + (i + 1) + ".png" });
              }
            } catch (err) {
              failures.push({ kind: channel, case: i + 1, round, error: failure(err) });
              break;
            }
          }
        }
      } catch (err) {
        failures.push({ kind: channel, error: failure(err) });
      }
    }

    if (counts[2]) {
      try {
        await sidebar();
        if (!values.mobile) await page.evaluate(() => { location.hash = "#/devices"; });
        for (let round = 0; round < counts[3]; round++) {
          const { clickAt, ...res } = await open("#nav-duomu", main);
          const nodes = await page.locator("#super-thread *").count();
          samples.push({ kind: "collie", round, ...res, nodes });
          await sidebar();
          if (!values.mobile) await page.evaluate(() => { location.hash = "#/devices"; });
        }
        const panes = await page.locator('#side-groups a[href^="#/p/"]:has(.by-duomu)').evaluateAll((links, n) =>
          links.slice(0, n).map((link) => link.getAttribute("href")), counts[2]);
        for (const [i, pane] of panes.entries()) {
          for (let round = 0; round < counts[3]; round++) {
            const selector = '#side-groups a[href=' + JSON.stringify(pane) + ']';
            if (!values.mobile) await page.evaluate(() => { location.hash = "#/devices"; });
            try {
              const { clickAt, ...res } = await open(selector, agent);
              const stream = await page.evaluate((at) => window.convOpenStreams.findLast((s) => s.started >= at), clickAt);
              samples.push({ kind: "agent", case: i + 1, round, ...res, api: stream?.first, bytes: stream?.bytes });
              await sidebar();
            } catch (err) {
              failures.push({ kind: "agent", case: i + 1, round, error: failure(err) });
              await sidebar();
              break;
            }
          }
        }
      } catch (err) {
        failures.push({ kind: "sessions", error: failure(err) });
      }
    }
  } finally {
    if (context) await context.close();
    await browser.close();
    console.log(JSON.stringify({ mobile: !!values.mobile, summary: summarize(samples), samples, blocked: Object.fromEntries(blocked), failures }, null, 2));
    if (failures.length) process.exitCode = 1;
  }
}

function failure(err) {
  return (err instanceof Error ? err.message : String(err)).split("\n")[0];
}

function summarize(samples) {
  const groups = Map.groupBy(samples, (s) => s.kind + (s.round === 0 ? "/first" : "/reopen"));
  const summary = {};
  for (const [kind, rows] of groups) {
    const fields = {};
    for (const key of ["stateFrame", "content", "api", "ttfb", "afterApi", "bytes", "records", "nodes", "hub", "connector", "extension", "relay"]) {
      const values = rows.map((r) => r[key] ?? r.timing?.[key]).filter(Number.isFinite).sort((a, b) => a - b);
      if (values.length) fields[key] = [0.5, 0.95].map((p) => Math.round(values[Math.ceil(values.length * p) - 1] * 10) / 10);
    }
    summary[kind] = { n: rows.length, ...fields };
  }
  return summary;
}

// Added to the demo in the isolated fixture browser. The topic and WeChat
// histories are long enough to exercise the existing 50-message UI window.
function extendDemo(delay) {
  const fetchDemo = window.fetch;
  const topic = { id: "larkx:bench-topic", chat: "bench-topic", ext: "larkx", label: "飞书", name: "话题群演示", kind: "group" };
  const wechat = { id: "wechat:bench-long", chat: "bench-long", ext: "wechat", label: "微信", name: "微信长会话演示", kind: "dm" };
  const now = Date.now();
  window.fetch = async (input, opts) => {
    const url = new URL(typeof input === "string" ? input : input.url, location.href);
    const method = opts?.method || "GET";
    if (url.pathname === "/api/inbox" && method === "GET") {
      const res = await (await fetchDemo(input, opts)).json();
      return Response.json({ ...res, convs: [topic, wechat, ...res.convs] });
    }
    if (url.pathname !== "/api/inbox/conv" || method !== "GET") return fetchDemo(input, opts);
    const start = performance.now();
    const id = url.searchParams.get("id");
    await new Promise((resolve) => setTimeout(resolve, delay));
    const conv = [topic, wechat].find((c) => c.id === id);
    let res;
    if (conv) {
      const msgs = Array.from({ length: 50 }, (_, i) => ({
        id: String(i + 1), conv: id, at: new Date(now - (50 - i) * 60_000).toISOString(),
        sender_name: "测试成员", text: "第 " + (i + 1) + " 条演示消息。用于测量渲染与首屏。",
        ...(conv === topic && { thread_id: String(i + 1), root_id: String(i + 1), reply_count: i % 4 }),
      }));
      res = Response.json({ conv, msgs, outbox: {}, ...(conv === topic && { lark: { topic_mode: true } }) });
    } else {
      res = await fetchDemo(input, opts);
    }
    performance.measure("bench:" + id, { start, end: performance.now() });
    return res;
  };
}
