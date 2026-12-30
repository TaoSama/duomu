// The primary Hub's number in the connection popover is the round trip from this
// device to the Hub in use, shared with the Connect card. It is measured only while on screen.
import assert from "node:assert/strict";
import { after, before, describe, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";
import { DEMO_URL, launchChromium } from "./mobile-5tab-browser-harness.mjs";

const PRIMARY = "[data-pop-primary] .ha-pop-hub-r";
const WARM = "#ha-pop-warm-row .ha-pop-hub-r";

let browser;
before(async () => { browser = await launchChromium(); });
after(async () => { await browser?.close(); });

// delays: one per request, the last one repeats. Instead of a number: "error" is a broken
// connection, "login" a redirect to a sign-in service, "html" a web page served with 200.
async function open(t, { ha = "", lang = "zh", mobile = false, delays = [40], hash = "#/collie" } = {}) {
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
  await page.goto(`${DEMO_URL}${ha ? `?ha=${ha}` : ""}${hash}`, { waitUntil: "networkidle" });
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
        if (delay === "login" && init.redirect === "error") { reject(new TypeError("Failed to fetch")); return; }
        const body = delay === "html" ? "<!doctype html><title>Sign in</title>" : '{"ok":true}';
        const timer = setTimeout(() => resolve(new Response(body)), Number(delay) || 20);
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
const staysQuiet = async (page, why) => {
  await page.waitForTimeout(400);
  const n = await calls(page);
  await page.waitForTimeout(5600);
  assert.equal(await calls(page), n, why);
  return n;
};
const setHidden = (page, hidden) => page.evaluate((value) => {
  Object.defineProperty(document, "hidden", { configurable: true, get: () => value });
  document.dispatchEvent(new Event("visibilitychange"));
}, hidden);

// Each case waits out the refresh interval in its own context.
describe("device latency", { concurrency: 3 }, () => {
  test("shows a placeholder, then the median without the first connection, and refreshes while open", async (t) => {
    const page = await open(t, { delays: [1500, 40, 3000, 60, 200] });
    assert.equal(await calls(page), 0, "nothing is measured while the popover is closed");
    await show(page);
    assert.equal(await text(page, PRIMARY), "…");
    await measured(page);
    const first = parseInt(await text(page, PRIMARY), 10);
    // The average, the slowest and a count with the first connection are all above a second.
    assert.ok(first >= 59 && first < 1000, `expected the 60ms median, got ${first}`);
    assert.equal(await calls(page), 4);
    await page.waitForFunction(() => window.probe.urls.length >= 8 && parseInt(document.querySelector("[data-device-latency]").textContent, 10) >= 199);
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
    await staysQuiet(page, "no request in the background");
    await setHidden(page, false);
    await measured(page);

    await page.keyboard.press("Escape");
    await page.locator("#ha-pop").waitFor({ state: "hidden" });
    const closed = await staysQuiet(page, "no request after closing");
    await setHidden(page, false);
    assert.equal(await calls(page), closed, "returning to the page does not measure a closed popover");

    await show(page);
    assert.equal(await text(page, PRIMARY), "…", "reopening does not flash the old number");
    await measured(page);
  });

  test("a page on the standby measures the primary, and a switch moves the number to the active standby", async (t) => {
    const page = await open(t, { delays: [50] });
    // Any request creates the demo's HA state.
    await page.evaluate(async () => { await fetch("/api/ha/status"); window.__duomuDemoHA.role = "standby"; window.__duomuDemoHA.primary.url += "/"; });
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
    const urls = await page.evaluate(() => window.probe.urls);
    assert.ok(urls.length >= 4, `expected a full round, got ${urls.length}`);
    assert.deepEqual([...new Set(urls)], ["https://standby-east.example.com"]);
  });

  test("a page that does not know the primary's address shows a dash instead of measuring its own Hub", async (t) => {
    const page = await open(t);
    await page.evaluate(async () => { await fetch("/api/ha/status"); window.__duomuDemoHA.role = "standby"; window.__duomuDemoHA.primary.url = ""; });
    await page.evaluate(() => fetch("/api/ha/status"));
    await show(page);
    await page.waitForFunction((s) => document.querySelector(s)?.innerText.trim() === "—", PRIMARY);
    await staysQuiet(page, "no request without an address");
  });

  test("a page opened from the primary uses its own address, not the configured one", async (t) => {
    const page = await open(t);
    await page.evaluate(async () => {
      await fetch("/api/ha/status");
      window.__duomuDemoHA.role = "standby";
      window.__duomuDemoHA.primary.url = `https://${location.host}/`;
    });
    await show(page);
    await measured(page);
    const urls = await page.evaluate(() => window.probe.urls);
    assert.ok(urls.length >= 4, `expected a full round, got ${urls.length}`);
    assert.deepEqual([...new Set(urls)], ["http://collie-test.local"]);
  });

  for (const [answer, name] of [["login", "a redirect to a sign-in page"], ["html", "a web page answering 200"]]) {
    test(`${name} is not a latency`, async (t) => {
      const page = await open(t, { delays: [answer] });
      await show(page);
      await page.waitForFunction((s) => /^(—|\d+ms)$/.test(document.querySelector(s)?.innerText.trim()), PRIMARY);
      assert.equal(await text(page, PRIMARY), "—");
      assert.ok(await calls(page) >= 1);
    });
  }

  const CARD = "#ha-connect-card .ha-node-end";
  test("the Connect card shows the same number, only measures on screen, and does not redraw for it", async (t) => {
    // Opened from the chat, so that no request leaves before the test counts them.
    const page = await open(t, { delays: [120] });
    await page.evaluate(() => {
      const later = window.setTimeout;
      window.setTimeout = (run, ms, ...args) => {
        if (run?.name !== "measure") return later(run, ms, ...args);
        window.nextRound = () => { window.setTimeout = later; return run(); };
        return 0;
      };
      location.hash = "#/devices/connect";
    });
    await page.waitForFunction((s) => /^在线 · \d+ms$/.test(document.querySelector(s)?.innerText.trim()), CARD);
    await page.waitForFunction(() => window.probe.urls.length >= 4);
    await page.waitForFunction((s) => parseInt(document.querySelector(s).textContent, 10) >= 119, `${CARD} [data-device-latency]`);
    assert.match(await page.evaluate(() => document.querySelector("#devices-body")._html), /data-device-latency[^>]*><\/span>/,
      "a changing number must stay out of the markup the page compares before redrawing");

    // Both places at once take one round of requests between them.
    await page.waitForFunction(() => window.nextRound);
    await show(page);
    await page.waitForTimeout(300);
    assert.equal(await calls(page), 4, "opening the popover does not start another round");
    // Until the round is over: the number of the round before may be as high.
    await page.evaluate(() => { window.probe.delays = [240]; return window.nextRound(); });
    assert.ok(parseInt(await text(page, `${CARD} [data-device-latency]`), 10) >= 239, "the card shows the new round");
    assert.equal(await text(page, PRIMARY), await text(page, `${CARD} [data-device-latency]`));
    assert.equal(await calls(page), 8, "one round serves both places");
    await page.keyboard.press("Escape");
    await page.locator("#ha-pop").waitFor({ state: "hidden" });

    await setHidden(page, true);
    await staysQuiet(page, "no request in the background");
    await setHidden(page, false);
    await measured(page, `${CARD} [data-device-latency]`);

    await page.evaluate(() => { location.hash = "#/collie"; });
    await staysQuiet(page, "no request after leaving the page");
    await page.evaluate(() => { window.probe.delays = ["error"]; location.hash = "#/devices/connect"; });
    await page.waitForFunction((s) => document.querySelector(s)?.innerText.trim() === "在线 · —", CARD);
  });

  test("the Connect card stops measuring when scrolled away and follows a switch", async (t) => {
    const page = await open(t, { ha: "standby", mobile: true, delays: [60], hash: "#/devices/connect" });
    const active = "#ha-warm-row .ha-subline";
    await page.waitForFunction((s) => /运行中 · \d+ms$/.test(document.querySelector(s)?.innerText.trim()), active);
    assert.equal(await text(page, CARD), "已恢复待命 · —");
    await page.evaluate(() => { document.querySelector("#devices-body").scrollTop = 1e6; });
    assert.equal(await page.evaluate(() => document.querySelector("[data-device-latency]").getBoundingClientRect().bottom < 0), true, "the card is out of sight");
    const n = await staysQuiet(page, "no request while out of sight");
    await page.evaluate(() => { document.querySelector("#devices-body").scrollTop = 0; });
    await page.waitForFunction((count) => window.probe.urls.length > count, n);
  });
});
