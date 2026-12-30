// The primary Hub's number in the connection popover is the round trip from this
// device to the Hub in use. It is measured only while the popover is open and visible.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";
import { DEMO_URL, launchChromium } from "./mobile-5tab-browser-harness.mjs";

const PRIMARY = "[data-pop-primary] .ha-pop-hub-r";
const WARM = "#ha-pop-warm-row .ha-pop-hub-r";

let browser;
before(async () => { browser = await launchChromium(); });
after(async () => { await browser?.close(); });

// delays: one per request, the last one repeats. An "error" stands for a broken connection.
async function open(t, { ha = "", lang = "zh", mobile = false, delays = [40] } = {}) {
  const context = await browser.newContext({
    viewport: mobile ? { width: 390, height: 844 } : { width: 1440, height: 900 },
    hasTouch: mobile, isMobile: mobile, serviceWorkers: "block", reducedMotion: "reduce",
  });
  t.after(() => context.close());
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context);
  await context.addInitScript((lg) => localStorage.setItem("duomu.lang", JSON.stringify(lg)), lang);
  const page = await context.newPage();
  page.setDefaultTimeout(12000);
  const errors = [];
  page.on("pageerror", (err) => errors.push(err.message));
  t.after(() => assert.deepEqual(errors, [], "page errors"));
  await page.goto(`${DEMO_URL}${ha ? `?ha=${ha}` : ""}#/collie`, { waitUntil: "networkidle" });
  await page.waitForFunction(() => !document.querySelector("#app").hidden);
  await page.evaluate((list) => {
    const demoFetch = window.fetch;
    window.probe = { delays: list, urls: [], aborted: 0 };
    window.fetch = (input, init) => {
      const url = new URL(typeof input === "string" ? input : input.url, location.href);
      if (url.pathname !== "/api/ha/probe") return demoFetch(input, init);
      const { probe } = window, delay = probe.delays[Math.min(probe.urls.length, probe.delays.length - 1)];
      probe.urls.push(url.origin);
      return new Promise((resolve, reject) => {
        if (delay === "error") { reject(new TypeError("Failed to fetch")); return; }
        const timer = setTimeout(() => resolve(new Response('{"ok":true}')), delay);
        init.signal.addEventListener("abort", () => { probe.aborted++; clearTimeout(timer); reject(init.signal.reason); });
      });
    };
  }, delays);
  return page;
}
const show = (page) => page.evaluate(() => document.querySelector("#nav-devices").click());
const text = (page, sel) => page.locator(sel).innerText();
const measured = (page, sel = PRIMARY) => page.waitForFunction((s) => /^\d+ms$/.test(document.querySelector(s)?.innerText.trim()), sel);
const calls = (page) => page.evaluate(() => window.probe.urls.length);
const setHidden = (page, hidden) => page.evaluate((value) => {
  Object.defineProperty(document, "hidden", { configurable: true, get: () => value });
  document.dispatchEvent(new Event("visibilitychange"));
}, hidden);

test("shows a placeholder, then the median without the first connection, and refreshes while open", async (t) => {
  const page = await open(t, { delays: [700, 40, 400, 60, 200] });
  assert.equal(await calls(page), 0, "nothing is measured while the popover is closed");
  await show(page);
  assert.equal(await text(page, PRIMARY), "…");
  await measured(page);
  const first = parseInt(await text(page, PRIMARY), 10);
  assert.ok(first >= 59 && first < 200, `expected the 60ms median, got ${first}`);
  assert.equal(await calls(page), 4);
  await page.waitForFunction(() => parseInt(document.querySelector("[data-device-latency]").textContent, 10) >= 199);
  assert.equal(await page.evaluate(() => new Set(window.probe.urls).size === 1 && window.probe.urls[0] === location.origin), true);

  const el = page.locator("[data-device-latency]");
  assert.equal(await el.getAttribute("title"), "这台设备到主 Hub");
  assert.match(await el.getAttribute("aria-label"), /^这台设备到主 Hub \d+ms$/);
  assert.equal(await text(page, WARM), "55ms", "the standby keeps the number the Hub reports");
  assert.equal(await text(page, '[data-pop-machine="macbook"] .ha-pop-m-ms'), "28ms");
});

test("a slow Hub keeps the placeholder until measured, on a phone and in English", async (t) => {
  const page = await open(t, { lang: "en", mobile: true, delays: [900] });
  await show(page);
  await page.waitForTimeout(1500);
  assert.equal(await text(page, PRIMARY), "…");
  await measured(page);
  assert.ok(parseInt(await text(page, PRIMARY), 10) >= 899);
  assert.equal(await page.locator("[data-device-latency]").getAttribute("title"), "This device to the primary Hub");
});

test("a broken connection shows a dash and recovers", async (t) => {
  const page = await open(t, { delays: ["error"] });
  await show(page);
  await page.waitForFunction((s) => document.querySelector(s)?.innerText.trim() === "—", PRIMARY);
  await page.evaluate(() => { window.probe.delays = [30]; });
  await measured(page);
});

test("closing the popover and hiding the page stop measuring", async (t) => {
  const page = await open(t, { delays: [300] });
  await show(page);
  await page.waitForFunction(() => window.probe.urls.length === 2);
  await setHidden(page, true);
  assert.equal(await page.evaluate(() => window.probe.aborted) > 0, true, "the request under way is cancelled");
  const hidden = await calls(page);
  await page.waitForTimeout(6000);
  assert.equal(await calls(page), hidden, "no request in the background");
  await setHidden(page, false);
  await measured(page);

  await page.keyboard.press("Escape");
  await page.locator("#ha-pop").waitFor({ state: "hidden" });
  const closed = await calls(page);
  await page.waitForTimeout(6000);
  assert.equal(await calls(page), closed, "no request after closing");
  await setHidden(page, false);
  assert.equal(await calls(page), closed, "returning to the page does not measure a closed popover");

  await show(page);
  assert.equal(await text(page, PRIMARY), "…", "reopening does not flash the old number");
  await measured(page);
});

test("a page on the standby measures the primary, and a switch moves the number to the active standby", async (t) => {
  const page = await open(t, { delays: [50] });
  // Any request creates the demo's HA state.
  await page.evaluate(async () => { await fetch("/api/ha/status"); window.__duomuDemoHA.role = "standby"; });
  await show(page);
  await page.waitForFunction(() => window.probe.urls.at(-1) === "https://hub.example.com");
  await measured(page);

  // The same page after its Hub was promoted.
  await page.evaluate(() => {
    const ha = window.__duomuDemoHA;
    ha.role = "primary";
    ha.lease = { epoch: 15, holder: "standby-east", holder_id: "ws-east" };
    ha.failover = { state: "standby", action: "drill", step: 4 };
    window.probe.urls = [];
    window.probe.delays = [250];
  });
  await page.keyboard.press("Escape");
  await show(page);
  await page.waitForFunction((s) => document.querySelector(s)?.innerText.trim() === "…", WARM);
  assert.equal(await text(page, PRIMARY), "—");
  await measured(page, WARM);
  assert.ok(parseInt(await text(page, WARM), 10) >= 249);
  assert.equal(await page.evaluate(() => window.probe.urls.at(-1) === location.origin), true);
  assert.equal(await page.locator("[data-device-latency]").count(), 1);
});

test("a page left on the old primary measures the active standby", async (t) => {
  const page = await open(t, { ha: "standby", delays: [50] });
  await show(page);
  await measured(page, WARM);
  assert.equal(await page.evaluate(() => window.probe.urls.every((url) => url === "https://standby-east.example.com")), true);
});

test("a page that does not know the primary's address shows a dash instead of measuring its own Hub", async (t) => {
  const page = await open(t);
  await page.evaluate(async () => { await fetch("/api/ha/status"); window.__duomuDemoHA.role = "standby"; window.__duomuDemoHA.primary.url = ""; });
  await page.evaluate(() => fetch("/api/ha/status"));
  await show(page);
  await page.waitForFunction((s) => document.querySelector(s)?.innerText.trim() === "—", PRIMARY);
  const before = await calls(page);
  await page.waitForTimeout(5500);
  assert.equal(await calls(page), before);
});
