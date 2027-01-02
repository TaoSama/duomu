// Finds every page of the demo app by itself, from the routes in the web source
// and the links on the pages it opens.
import { existsSync, readFileSync, readdirSync, statSync } from "node:fs";
import http from "node:http";
import { createRequire } from "node:module";
import path from "node:path";
import { demoDir } from "../activity-log-browser-harness.mjs";
import { pageWithScripts } from "../inline-scripts.mjs";
import { pinLatinFonts } from "../latin-fonts.mjs";
import { duomuMainRoute } from "../page-vm.mjs";

const MIME = {
  ".html": "text/html", ".js": "text/javascript", ".mjs": "text/javascript", ".css": "text/css",
  ".svg": "image/svg+xml", ".png": "image/png", ".woff2": "font/woff2", ".json": "application/json",
};
export const PROBES = readFileSync(new URL("./probes.js", import.meta.url), "utf8");
const QUIET_MS = 120;
const SETTLE_MAX_MS = 2500;
// Every fixed route written anywhere in the web source; links found on the way add the rest.
const WEB = new URL("../../../web/", import.meta.url);
const ENTRIES = [...new Set([duomuMainRoute.home, ...readdirSync(WEB).filter((f) => /\.(js|html)$/.test(f))
  .flatMap((f) => [...readFileSync(new URL(f, WEB), "utf8").matchAll(/["'`](#\/[a-z0-9/_-]*[a-z0-9])["'`?]/g)].map((m) => duomuMainRoute.canonical(m[1])))])];

export const SCREENS = {
  phone: { width: 390, height: 844, touch: true },
  landscape: { width: 844, height: 390, touch: true },
  foldable: { width: 710, height: 780, touch: true },
  "foldable-sidebar": { width: 710, height: 780, touch: true, openSidebar: true },
  desktop: { width: 1440, height: 900, touch: false },
};

// A real local server lets Chromium keep its caches, so a reload costs a quarter
// of what intercepted requests do. It starts last, so a browser that cannot start
// leaves nothing listening.
export async function launch({ rewrite } = {}) {
  const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
  if (!playwright) throw new Error("Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const server = http.createServer((req, res) => {
    const { pathname } = new URL(req.url, "http://localhost");
    const file = path.join(demoDir, pathname === "/" ? "index.html" : pathname);
    if (!file.startsWith(demoDir) || !existsSync(file) || statSync(file).isDirectory()) { res.writeHead(404).end(); return; }
    res.writeHead(200, { "Content-Type": MIME[path.extname(file)] || "application/octet-stream", "Cache-Control": "max-age=3600" });
    // Every tab starts with an empty cache, so scripts fetched one by one cost it seconds.
    const body = ["/", "/index.html"].includes(pathname) ? pageWithScripts(demoDir) : readFileSync(file);
    res.end(rewrite && pathname === "/demo.js" ? rewrite(body.toString("utf8")) : body);
  });
  const browser = await createRequire(import.meta.url)(playwright).chromium.launch({
    executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined,
    args: ["--no-sandbox", "--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1"],
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  return {
    browser,
    origin: `http://127.0.0.1:${server.address().port}`,
    async close() { await browser.close(); server.closeAllConnections(); server.close(); },
  };
}

export async function openApp({ browser, origin }, { width, height, touch, lang = "zh", theme = "light", hash = "#/duomu", storage = {}, openSidebar = false }) {
  const context = await browser.newContext({
    viewport: { width, height }, hasTouch: touch, isMobile: touch, deviceScaleFactor: 1,
    locale: lang === "en" ? "en-US" : "zh-CN", colorScheme: theme, serviceWorkers: "block", reducedMotion: "reduce",
  });
  // Nothing leaves this computer: other sites answer with nothing.
  await context.route((url) => /^https?:$/.test(url.protocol) && url.origin !== origin, (route) => route.fulfill({ status: 204 }));
  await context.addInitScript(PROBES);
  await pinLatinFonts(context);
  await context.addInitScript((saved) => {
    if (location.origin === "null" || localStorage.getItem("duomu.lang")) return;
    for (const [key, value] of Object.entries(saved)) localStorage.setItem(key, JSON.stringify(value));
  }, { "duomu.lang": lang, "duomu.theme": theme, ...storage });
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  const errors = [];
  page.on("pageerror", (err) => errors.push(err.message));
  page.on("console", (msg) => { if (msg.type() === "error" && !msg.text().startsWith("Failed to load resource")) errors.push(msg.text()); });
  // Pictures inside sample documents may be missing, the app's own files may not.
  page.on("response", (res) => { if (res.status() >= 400 && /^(document|script|stylesheet)$/.test(res.request().resourceType())) errors.push(`${res.status()} ${new URL(res.url()).pathname}`); });
  context.on("page", (popup) => { if (popup !== page) popup.close().catch(() => {}); });
  await load(page, hash, origin, openSidebar);
  return { context, page, errors };
}

// One after the other: started together, they share the processor and each one's
// time limit has to cover them all.
export async function openTabs(app, screen, count) {
  const tabs = [];
  while (tabs.length < count) tabs.push(await openApp(app, screen));
  return tabs;
}

export async function load(page, hash, origin = new URL(page.url()).origin, openSidebar = false) {
  await page.goto("about:blank");
  // Some destinations hide the toggle. Open it in chat before visiting them.
  const start = openSidebar ? "#/duomu" : hash;
  await page.goto(`${origin}/?clean${start}`, { waitUntil: "load" });
  await page.locator("#app").waitFor();
  if (openSidebar) {
    await page.locator(".sidebar-toggle").tap();
    if (start !== hash) return visit(page, hash);
  }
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

// Addresses that open another page on purpose. Anything else has to stay where it
// was sent, or nobody would notice a page that is no longer connected.
const ALIASES = [
  { from: /^#\/d\/./, to: /^#\/duomu\?entry=/ },
  { from: /^#\/today$/, to: /^#\/wb$/ },
  { from: /^#\/kb$/, to: /^#\/auto\/kb$/ },
  { from: /^#\/(prefs|settings)$/, to: /^#\/settings\/general$/ },
  { from: /^#\/auto\/settings$/, to: /^#\/settings\/duomu$/ },
  // Pages of the phone's bottom bar, which wider screens do not have.
  { from: /^#\/(tasks|more|share)$/, to: /^#\/duomu$/, on: /^(foldable|desktop)/ },
];
// A phone shows its session list at one address, and for every address it does not know.
const SESSION_LIST = { el: "#session-sidebar", route: "#/share" };
export const opened = (route, { hash, el }, screen) => (el !== SESSION_LIST.el || route === SESSION_LIST.route)
  && (hash === route || ALIASES.some(({ from, to, on }) => from.test(route) && to.test(hash) && (!on || on.test(screen))));

export async function visit(page, route) {
  await page.evaluate((hash) => { location.hash = hash; }, route);
  await settle(page);
}

// One sample stands for all conversations, items and documents of the same kind.
export const kind = (route) => route.split("?")[0]
  .replace(/^#\/(p|x|h|d|duomu)\/.+/, "#/$1/*")
  .replace(/^#\/inbox\/([^/]+)\/(doc(?=%3A))?.+/, "#/inbox/$1/$2*")
  .replace(/\/item\/.+/, "/item/*");

// Each round of newly found pages is dealt out to the tabs in a fixed order, so a
// run is repeatable: most of a visit is waiting, and the tabs wait side by side.
export async function eachPage(tabs, run) {
  // Links to conversations come and go with the time of day, so their list decides.
  const inbox = await tabs[0].evaluate(async () => (await (await fetch("/api/inbox")).json()).convs
    .map((c) => `#/inbox/${c.ext}/${encodeURIComponent(c.chat)}`).sort());
  const seen = new Set(), entries = [...ENTRIES, ...inbox].filter((route) => !seen.has(kind(route)) && seen.add(kind(route)));
  const pages = [];
  for (let round = entries; round.length;) {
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
