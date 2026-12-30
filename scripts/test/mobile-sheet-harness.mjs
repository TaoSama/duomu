// Opens the demo and drags its mobile bottom panels for the mobile-sheet-*-browser suites.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);
const DEMO = "http://collie-test.local/";

let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const { chromium } = require(playwright);
  const options = { headless: true, args: ["--no-sandbox", "--disable-dev-shm-usage"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await chromium.launch(options);
});
after(async () => { await browser?.close(); });

export async function openDemo(t, {
  width = 390,
  height = 844,
  mobile = true,
  lang = "zh",
  theme = "light",
  reducedMotion = "no-preference",
} = {}, route = "?ha=update&clean#/") {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
    hasTouch: mobile,
    isMobile: mobile,
    locale: lang === "en" ? "en-US" : "zh-CN",
    colorScheme: theme,
    serviceWorkers: "block",
    reducedMotion,
  });
  t.after(() => context.close());
  const errors = [];
  await context.route("**/*", (r) => r.abort());
  await installDemoRoute(context);
  await context.addInitScript(({ th, lg }) => {
    localStorage.setItem("duomu.theme", JSON.stringify(th));
    localStorage.removeItem("duomu.skin");
    localStorage.setItem("duomu.lang", JSON.stringify(lg));
  }, { th: theme, lg: lang });
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  page.on("pageerror", (err) => errors.push(err.message));
  await page.goto(DEMO + route, { waitUntil: "networkidle" });
  await page.locator("#app").waitFor({ state: "visible" });
  t.after(() => assert.deepEqual(errors, [], "zero pageerror"));
  const cdp = await context.newCDPSession(page);
  return { context, page, cdp };
}

export async function touchSwipe(page, cdp, { x, fromY, toY, fromX = x, toX = x, steps = 10, pause = 14 }) {
  const send = (type, px, py) => cdp.send("Input.dispatchTouchEvent", {
    type,
    touchPoints: type === "touchEnd" ? [] : [{ x: Math.round(px), y: Math.round(py), id: 1 }],
  });
  await send("touchStart", fromX, fromY);
  for (let i = 1; i <= steps; i++) {
    await page.waitForTimeout(pause);
    await send("touchMove", fromX + (toX - fromX) * i / steps, fromY + (toY - fromY) * i / steps);
  }
  await send("touchEnd", toX, toY);
}

export const swipeDialogDown = async (page, cdp, selector) => {
  // Read in one step: a page redraw can replace the dialog between finding and measuring it.
  const box = await (await page.waitForFunction((sel) => {
    const r = document.querySelector(sel)?.getBoundingClientRect();
    return r && r.height > 20 && { x: r.x, y: r.y, width: r.width, height: r.height };
  }, selector)).jsonValue();
  await touchSwipe(page, cdp, {
    x: box.x + box.width / 2,
    fromY: box.y + Math.min(20, box.height / 4),
    toY: Math.min(838, box.y + 230),
    steps: 10,
    pause: 14,
  });
};
export const waitSettle = (page, selector) =>
  page.waitForFunction((sel) => !document.querySelector(sel)?.classList.contains("sheet-pulling"), selector, { timeout: 3000 });

// After an edit is put back: a pull still springs back, the panel's own close works.
export async function staysAfterUndo(page, selector, closeButton = "") {
  await waitSettle(page, selector);
  await page.waitForTimeout(300);
  assert.equal(await page.evaluate((sel) => Boolean(document.querySelector(sel)?.open), selector), true,
    `${selector}: undoing an edit must not let a pull close it`);
  if (closeButton) await page.locator(`${selector} ${closeButton}`).tap();
  else await page.evaluate((sel) => document.querySelector(sel).close(), selector);
  await page.waitForFunction((sel) => !document.querySelector(sel)?.open, selector, { timeout: 3000 });
}

export async function ensureNavDevicesVisible(page) {
  const nav = page.locator("#nav-devices");
  if (await nav.isVisible()) return;
  const toggle = page.locator("#v-duomu .sidebar-toggle, .view:not([hidden]) .sidebar-toggle, .sidebar-toggle").first();
  await toggle.waitFor({ state: "visible" });
  await toggle.tap();
  await nav.waitFor({ state: "visible" });
}
