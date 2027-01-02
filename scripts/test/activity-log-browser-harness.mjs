// Shared CDP/Playwright harness for the activity-log tab browser regressions.
// Browser cases are opt-in: set COLLIE_TEST_CDP (e.g. http://127.0.0.1:10006)
// and optionally COLLIE_TEST_PLAYWRIGHT to the playwright package path.
import { existsSync, readFileSync, statSync } from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { pageWithScripts } from "./inline-scripts.mjs";

export const cdpEndpoint = process.env.COLLIE_TEST_CDP || "";
export const demoDir = process.env.DUOMU_TEST_DEMO_DIR
  ? path.resolve(process.env.DUOMU_TEST_DEMO_DIR)
  : fileURLToPath(new URL("../../docs/demo", import.meta.url));
const require = createRequire(import.meta.url);

const MIME = {
  ".html": "text/html; charset=utf-8",
  ".js": "application/javascript; charset=utf-8",
  ".mjs": "application/javascript; charset=utf-8",
  ".css": "text/css; charset=utf-8",
  ".svg": "image/svg+xml",
  ".png": "image/png",
  ".woff2": "font/woff2",
  ".json": "application/json",
};

export async function connectBrowser() {
  const { chromium } = require(process.env.COLLIE_TEST_PLAYWRIGHT || "playwright");
  return chromium.connectOverCDP(cdpEndpoint, { noDefaults: true });
}

// Serve the generated demo tree over a stable host so route/hash handling
// behaves like a real static deploy; the demo's own fake fetch/SSE stays in
// charge of /api and /api/events.
// Pictures that sample documents show from docs/img, which the test site leaves out.
// Their 404 can arrive long after the page opened.
const UNSERVED_PICTURES = new Set(["agent.webp", "architecture-light.svg", "hero-dark.webp", "hero-light.webp", "screen.webp"]
  .map((name) => `http://collie-test.local/img/${name}`));

// Whether the console reports an error, other than one of those pictures missing.
export const isPageError = (message) => message.type() === "error"
  && !(message.text().startsWith("Failed to load resource") && UNSERVED_PICTURES.has(message.location().url));

// separateScripts is for suites that watch the page while it loads.
export function installDemoRoute(context, originOrOpts = "http://collie-test.local", maybeOpts = {}) {
  const opts = typeof originOrOpts === "string"
    ? { origin: originOrOpts, ...maybeOpts }
    : { origin: "http://collie-test.local", ...(originOrOpts || {}) };
  const { origin, separateScripts = false } = opts;
  return context.route(origin + "/**", (route) => {
    const url = new URL(route.request().url());
    const rel = url.pathname === "/" ? "/index.html" : url.pathname;
    const full = path.join(demoDir, rel);
    if (!full.startsWith(demoDir) || !existsSync(full) || statSync(full).isDirectory()) {
      return route.fulfill({ status: 404, body: "not found" });
    }
    return route.fulfill({
      status: 200,
      contentType: MIME[path.extname(full)] || "application/octet-stream",
      body: rel === "/index.html" && !separateScripts ? pageWithScripts(demoDir) : readFileSync(full),
    });
  });
}

// The demo answers /api without the network, so an idle network does not mean the app has
// started. Until it has, a click on a link is not handled and leaves the page.
export const appStarted = (page, options) =>
  page.waitForFunction(() => document.querySelector("#app")?.hidden === false, null, options);

// Navigate or reload a Duomu page and wait for the app shell to finish starting.
// Uses waitUntil: "load" instead of "networkidle" because demo/SSE mocks answer
// without network traffic and live SSE streams never become idle.
export async function gotoApp(page, url, options = {}) {
  const { waitUntil = "load", ...rest } = options;
  await page.goto(url, { waitUntil, ...rest });
  await appStarted(page, rest.timeout ? { timeout: rest.timeout } : undefined);
  return page;
}

export async function reloadApp(page, options = {}) {
  const { waitUntil = "load", ...rest } = options;
  await page.reload({ waitUntil, ...rest });
  await appStarted(page, rest.timeout ? { timeout: rest.timeout } : undefined);
  return page;
}

// Taps an option in the open value picker. On a phone the picker slides up half a row as it
// opens: a finger that lands during the slide can lift over the next option.
export async function tapPickOption(page, index) {
  await page.waitForFunction(() => {
    const pop = document.querySelector("#pick-pop");
    return pop && !pop.hidden && !pop.getAnimations().length;
  });
  await page.locator("#pick-pop [role=option]").nth(index).tap();
}

// A clock that was at noon when the suite started and runs from there. The demo dates its
// data "N minutes ago", so right after midnight part of it is yesterday's. Made-up hubs read
// noonNow(), and startAtNoon gives the pages of a context the same time. Only Date moves:
// context.clock would also replace timers and animation frames, which suites that measure
// scrolling rely on.
const NOON_OFFSET = new Date(2026, 11, 9, 12).getTime() - Date.now();
export const noonNow = () => Date.now() + NOON_OFFSET;
export const startAtNoon = (context) => context.addInitScript((offset) => {
  const RealDate = Date;
  window.Date = class extends RealDate {
    constructor(...args) { super(...(args.length ? args : [RealDate.now() + offset])); }
    static now() { return RealDate.now() + offset; }
  };
}, NOON_OFFSET);

export async function openDemoPage(browser, options = {}) {
  const {
    width = 1280, height = 900, mobile = false, locale = "zh-CN",
    query = "", hash = "#/duomu", noon = false,
  } = options;
  const context = await browser.newContext({
    viewport: { width, height },
    isMobile: mobile,
    hasTouch: mobile,
    deviceScaleFactor: mobile ? 2 : 1,
    serviceWorkers: "block",
    locale,
    reducedMotion: "reduce",
  });
  if (noon) await startAtNoon(context);
  await installDemoRoute(context);
  const page = await context.newPage();
  const suffix = query ? `?${query}` : "";
  await gotoApp(page, `http://collie-test.local/${suffix}${hash}`);
  return { context, page };
}

// Open a demo page for one case and close its browser context when fn finishes or throws.
export async function withDemoPage(browser, options, fn) {
  const opened = await openDemoPage(browser, options);
  try {
    return await fn(opened);
  } finally {
    await opened.context.close();
  }
}

export async function openLogs(browser, options = {}) {
  const { query = "", hash = "#/auto/events/logs", ...rest } = options;
  const opened = await openDemoPage(browser, { ...rest, query, hash });
  await opened.page.waitForSelector("[data-log-search]", { timeout: 20000 });
  await opened.page.waitForTimeout(500);
  return opened;
}

const SETTLE_LIMIT_MS = 8000;

// Runs measure(elements, arg) on the elements a CSS selector finds, once the fonts are in and
// the same elements have kept their place for three frames. It all happens inside the page, in
// one step: locator.evaluate() takes the element first and measures it later, and a page that
// draws again in between leaves it with an old element that has no size.
// measure() sees nothing from outside but arg.
export async function measureSettled(page, selector, measure, arg = null) {
  const measured = page.evaluate(`(async (selector, arg) => {
    await document.fonts.ready;
    for (let last = [], frames = 0; ; ) {
      await new Promise(requestAnimationFrame);
      const elements = [...document.querySelectorAll(selector)];
      const now = elements.filter((el) => el.checkVisibility()).map((el) => ({ el, place: JSON.stringify(el.getBoundingClientRect()) }));
      const same = now.length === last.length && now.every(({ el, place }, i) => el === last[i].el && place === last[i].place);
      frames = same ? frames + 1 : 1;
      last = now;
      if (now.length && frames >= 3) return (${measure})(elements, arg);
    }
  })(${JSON.stringify(selector)}, ${JSON.stringify(arg)})`);
  // Timed out here, the limit covers the fonts and a page too busy to draw as well.
  let timer;
  const limit = new Promise((_, reject) => { timer = setTimeout(() => reject(new Error(`${selector} did not settle in ${SETTLE_LIMIT_MS} ms`)), SETTLE_LIMIT_MS); });
  try { return await Promise.race([measured, limit]); } finally { clearTimeout(timer); }
}

// The same for a selector that must find exactly one element: measure(element, arg).
export const measureOneSettled = (page, selector, measure, arg = null) => measureSettled(page, selector, `(elements, arg) => {
  if (elements.length !== 1) throw new Error("expected one element, found " + elements.length + ": " + ${JSON.stringify(selector)});
  return (${measure})(elements[0], arg);
}`, arg);

export const flush = (ms = 300) => new Promise((resolve) => setTimeout(resolve, ms));
