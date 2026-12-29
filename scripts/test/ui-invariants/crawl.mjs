// Finds every page and panel of the demo app by itself: pages come from the
// app's own links, panels from tapping each kind of button once per screen size.
import { existsSync, readFileSync, readdirSync, statSync } from "node:fs";
import http from "node:http";
import { createRequire } from "node:module";
import path from "node:path";
import { demoDir } from "../activity-log-browser-harness.mjs";

const MIME = {
  ".html": "text/html", ".js": "text/javascript", ".mjs": "text/javascript", ".css": "text/css",
  ".svg": "image/svg+xml", ".png": "image/png", ".woff2": "font/woff2", ".json": "application/json",
};
const PROBES = readFileSync(new URL("./probes.js", import.meta.url), "utf8");
const QUIET_MS = 120;
const SETTLE_MAX_MS = 2500;
// Every fixed route written anywhere in the web source; links found on the way add the rest.
const WEB = new URL("../../../web/", import.meta.url);
const ENTRIES = [...new Set(["#/collie", ...readdirSync(WEB).filter((f) => /\.(js|html)$/.test(f))
  .flatMap((f) => [...readFileSync(new URL(f, WEB), "utf8").matchAll(/["'`](#\/[a-z0-9/_-]*[a-z0-9])["'`?]/g)].map((m) => m[1]))])];

export const SCREENS = {
  phone: { width: 390, height: 844, touch: true },
  landscape: { width: 844, height: 390, touch: true },
  foldable: { width: 710, height: 780, touch: true },
  // The same phone after someone opened the sidebar, which stays open from then on.
  "foldable-sidebar": { width: 710, height: 780, touch: true, storage: { "duomu.sidebarCollapsed": false } },
  desktop: { width: 1440, height: 900, touch: false },
};

// A real local server lets Chromium keep its caches, so a reload costs a quarter
// of what intercepted requests do. Nothing else on the network resolves.
export async function launch({ rewrite } = {}) {
  const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
  if (!playwright) throw new Error("Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const server = http.createServer((req, res) => {
    const { pathname } = new URL(req.url, "http://localhost");
    const file = path.join(demoDir, pathname === "/" ? "index.html" : pathname);
    if (!file.startsWith(demoDir) || !existsSync(file) || statSync(file).isDirectory()) { res.writeHead(404).end(); return; }
    res.writeHead(200, { "Content-Type": MIME[path.extname(file)] || "application/octet-stream", "Cache-Control": "max-age=3600" });
    const body = readFileSync(file);
    res.end(rewrite && pathname === "/demo.js" ? rewrite(body.toString("utf8")) : body);
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  const browser = await createRequire(import.meta.url)(playwright).chromium.launch({
    executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined,
    args: ["--no-sandbox", "--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1"],
  });
  return {
    browser,
    origin: `http://127.0.0.1:${server.address().port}`,
    async close() { await browser.close(); server.closeAllConnections(); server.close(); },
  };
}

export async function openApp({ browser, origin }, { width, height, touch, lang = "zh", theme = "light", hash = "#/collie", storage = {} }) {
  const context = await browser.newContext({
    viewport: { width, height }, hasTouch: touch, isMobile: touch, deviceScaleFactor: 1,
    locale: lang === "en" ? "en-US" : "zh-CN", colorScheme: theme, serviceWorkers: "block", reducedMotion: "reduce",
  });
  await context.addInitScript(PROBES);
  await context.addInitScript((saved) => {
    if (location.origin === "null" || localStorage.getItem("duomu.lang")) return;
    for (const [key, value] of Object.entries(saved)) localStorage.setItem(key, JSON.stringify(value));
  }, { "duomu.lang": lang, "duomu.theme": theme, ...storage });
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  const errors = [];
  page.on("pageerror", (err) => errors.push(err.message));
  context.on("page", (popup) => { if (popup !== page) popup.close().catch(() => {}); });
  await load(page, hash, origin);
  return { context, page, errors };
}

export async function load(page, hash, origin = new URL(page.url()).origin) {
  await page.goto("about:blank");
  await page.goto(`${origin}/?clean${hash}`, { waitUntil: "load" });
  await page.locator("#app").waitFor();
  await settle(page);
}

// Waits until nothing is loading, moving or being added, instead of a fixed sleep.
export function settle(page) {
  return page.evaluate(([quiet, max]) => new Promise((resolve) => {
    const start = performance.now();
    const shape = () => `${document.getElementsByTagName("*").length} ${document.body.innerText.length}`;
    let last = start, prev = shape();
    const tick = () => {
      const now = performance.now(), next = shape();
      const moving = document.getAnimations().some((a) => a.playState === "running" && a.effect?.getTiming().iterations !== Infinity);
      if (next !== prev || moving) { prev = next; last = now; }
      if (now - last >= quiet || now - start >= max) requestAnimationFrame(() => resolve()); else setTimeout(tick, 30);
    };
    setTimeout(tick, 30);
  }), [QUIET_MS, SETTLE_MAX_MS]);
}

export async function visit(page, route) {
  await page.evaluate(() => __ui.reset());
  await page.evaluate((hash) => { location.hash = hash; }, route);
  await settle(page);
}

// One sample stands for all conversations, items and documents of the same kind.
export const kind = (route) => route.split("?")[0]
  .replace(/^#\/(p|x|h|d|collie)\/.+/, "#/$1/*")
  .replace(/^#\/inbox\/([^/]+)\/.+/, "#/inbox/$1/*")
  .replace(/\/item\/.+/, "/item/*");

// Each round of newly found pages is dealt out to the tabs in a fixed order, so a
// run is repeatable: most of a visit is waiting, and the tabs wait side by side.
export async function eachPage(tabs, run) {
  const seen = new Set(ENTRIES.map(kind)), pages = [];
  for (let round = ENTRIES; round.length;) {
    const links = new Map();
    await Promise.all(tabs.map(async (page, tab) => {
      for (let i = tab; i < round.length; i += tabs.length) {
        await visit(page, round[i]);
        links.set(i, await page.evaluate(() => __ui.routes()));
        await run(round[i], page);
      }
    }));
    pages.push(...round);
    const next = [];
    for (const route of [...links].sort(([a], [b]) => a - b).flatMap(([, list]) => list)) {
      if (seen.has(kind(route))) continue;
      seen.add(kind(route));
      next.push(route);
    }
    round = next;
  }
  return pages;
}

// A finger dragged down from just below the page header, on the real touch path.
export async function pullDown(page) {
  const cdp = await page.context().newCDPSession(page);
  const { width, height } = page.viewportSize();
  const x = Math.round(width / 2), from = Math.round(height * 0.2), to = Math.round(height * 0.85);
  const send = (type, y) => cdp.send("Input.dispatchTouchEvent", { type, touchPoints: type === "touchEnd" ? [] : [{ x, y, id: 1 }] });
  await send("touchStart", from);
  for (let i = 1; i <= 6; i++) await send("touchMove", from + (to - from) * i / 6);
  await send("touchEnd", to);
  await cdp.detach();
  await settle(page);
}

// Taps every kind of button not tapped before and reports each panel it opens.
export async function eachPanel(page, route, tapped, run) {
  await visit(page, route);
  const home = await page.evaluate(() => location.hash);
  for (const trigger of await page.evaluate(() => __ui.triggers())) {
    if (tapped.has(trigger.key)) continue;
    tapped.add(trigger.key);
    if (!await page.evaluate((key) => __ui.tap(key), trigger.key)) continue;
    await settle(page);
    const opened = await page.evaluate(() => __ui.opened());
    if (opened.panel) await run({ route: home, trigger, panel: opened.panel });
    if (!opened.changed) continue;
    // The next tap starts from the page as it was.
    if (opened.panel && opened.hash === home) {
      await page.keyboard.press("Escape");
      await settle(page);
    }
    if ((await page.evaluate(() => __ui.opened())).changed) await load(page, route);
  }
}
