// What a page says while it loads or cannot reach the hub:
// - a lost connection reads in the page's language, not the browser's "Failed to fetch"
// - the knowledge base shows it is loading instead of a blank page
// - an ended session that failed to load can be retried in place
// - the knowledge map opens without a blank side while the other side is cut off
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { openDemoPage } from "./activity-log-browser-harness.mjs";

const PHONE = { width: 390, height: 844, mobile: true };
const FOLDABLE = { width: 710, height: 790, mobile: true };
const LOST = { "zh-CN": "连不上 hub，请检查网络后重试", "en-US": "Can't reach the hub. Check your connection and try again" };
let browser;

before(async () => {
  const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
  assert.ok(playwright, "Run scripts/check.sh to provision Playwright");
  const { chromium } = createRequire(import.meta.url)(playwright);
  browser = await chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
});
after(async () => { await browser?.close(); });

// Start on a page that needs nothing, break the API, then open the page under test.
async function withPage(options, hash, mode, run) {
  const { context, page } = await openDemoPage(browser, { ...options, hash: "#/changelog" });
  page.setDefaultTimeout(8000);
  try {
    await page.evaluate((state) => {
      const real = window.fetch;
      window.apiMode = state;
      window.fetch = async (...args) => {
        if (!String(args[0]?.url || args[0]).includes("/api/") || window.apiMode === "up") return real(...args);
        if (window.apiMode === "lost") throw new TypeError("Failed to fetch");
        return new Promise(() => {});
      };
    }, mode);
    await page.evaluate((to) => { location.hash = to; }, hash);
    await run(page);
  } finally { await context.close(); }
}

for (const [locale, text] of Object.entries(LOST)) {
  test(`${locale}: a lost connection reads in the page's language`, () => withPage({ ...PHONE, locale }, "#/auto/kb", "lost", async (page) => {
    await page.locator("#auto-body .kb-empty").getByText(text, { exact: true }).waitFor({ state: "visible" });
    assert.equal(await page.getByText("Failed to fetch").filter({ visible: true }).count(), 0);
  }));
}

test("the knowledge base shows that it is loading", () => withPage(PHONE, "#/auto/kb", "loading", async (page) => {
  await page.locator('#auto-body [role="status"]').first().waitFor({ state: "visible" });
}));

const GONE = "这条记录已经不在了";

// Opens a page whose requests can be lost from the first one on: the list of
// ended sessions is asked for while the page starts.
async function openLossy(page, hash, lost) {
  await page.addInitScript((path) => {
    localStorage.removeItem("duomu.snap"); // it brings the list back
    window.lost = path;
    window.asked = [];
    let real = window.fetch;
    // The demo wraps fetch several times: each read is bound to what is there by then.
    const lossy = (send) => async (...args) => {
      const url = String(args[0]?.url || args[0]);
      if (window.lost && url.includes(window.lost)) {
        window.failures = (window.failures || 0) + 1;
        throw new TypeError("Failed to fetch");
      }
      const res = await send(...args);
      if (!/\/api\/(history|external|transcript)(\?|$)/.test(url)) return res;
      window.asked.push(new URL(url, location.href).pathname);
      if (url.includes("/api/transcript")) return Response.json({ messages: [{ role: "user", text: "图片懒加载做好了吗" }], earlier: 0 });
      return url.includes("/api/external") && window.external ? Response.json({ sessions: window.external }) : res;
    };
    Object.defineProperty(window, "fetch", { get: () => lossy(real), set: (value) => { real = value; } });
  }, lost);
  await page.evaluate((to) => { location.hash = to; }, hash);
  await page.reload();
}

// The list of ended sessions says which transcript to read, so either one can fail to load.
for (const lost of ["/api/history", "/api/transcript"]) {
  test(`an ended session can be retried in place when ${lost} is lost`, () => withPage(PHONE, "#/changelog", "up", async (page) => {
    await openLossy(page, "#/h/h2", lost);
    const thread = page.locator("#x-thread");
    await thread.locator(".thread-empty").getByText(LOST["zh-CN"], { exact: true }).waitFor({ state: "visible" });
    assert.equal(await page.getByText(GONE).filter({ visible: true }).count(), 0, "not reported as gone");
    const read = () => page.evaluate(() => window.asked.filter((path) => path === "/api/transcript").length);
    assert.equal(await read(), 0, "nothing was read yet");
    await page.evaluate(() => { window.lost = ""; });
    await thread.locator(".thread-empty button").click();
    await thread.getByText("图片懒加载做好了吗").waitFor({ state: "visible" });
    assert.ok(await read() > 0, "the transcript was read again");
    assert.equal(await page.getByText(LOST["zh-CN"]).filter({ visible: true }).count(), 0);
  }));
}

test("a session known to be gone still says so after a later refresh fails", () => withPage(PHONE, "#/changelog", "up", async (page) => {
  // The page refreshes both lists by itself every few seconds; here it does so sooner.
  await page.addInitScript(() => {
    const every = window.setInterval;
    window.setInterval = (run, ms, ...args) => every(run, ms === 3000 ? 200 : ms, ...args);
  });
  await openLossy(page, "#/h/no-such-history", "");
  const gone = page.locator("#x-note").getByText(GONE);
  await gone.waitFor({ state: "visible" });
  // One list fails, then the other one brings something new, which draws the header again.
  await page.evaluate(() => {
    window.lost = "/api/history";
    window.failures = 0;
  });
  await page.waitForFunction(() => window.failures > 0);
  await page.evaluate(() => { window.external = []; window.asked = []; });
  await page.waitForFunction(() => window.asked.filter((path) => path === "/api/external").length > 1);
  assert.equal(await gone.isVisible(), true, "still reported as gone");
}));

for (const shape of [PHONE, FOLDABLE]) {
  test(`${shape.width}px: the knowledge map uses the width it has`, () => withPage(shape, "#/auto/kb/map", "up", async (page) => {
    await page.locator("svg[data-map] .kbm-node").first().waitFor({ state: "visible" });
    await page.waitForTimeout(400);
    const { left, right } = await page.evaluate(() => {
      const host = document.querySelector("#kb-map-canvas").getBoundingClientRect();
      const boxes = [...document.querySelectorAll("svg[data-map] .kbm-node")].map((el) => el.getBoundingClientRect());
      return { left: Math.min(...boxes.map((b) => b.left)) - host.left, right: host.right - Math.max(...boxes.map((b) => b.right)) };
    });
    const blank = 40;
    assert.ok(!(left > blank && right < 0) && !(right > blank && left < 0), JSON.stringify({ left, right }));
  }));
}
