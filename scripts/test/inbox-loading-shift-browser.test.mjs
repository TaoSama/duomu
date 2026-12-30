// While the inbox waits for its first answer, its placeholder holds the place of the list:
// the first conversation appears where the first placeholder row was, and the rows stay put.
// Only movement inside #auto-body counts, so the sidebar settling next to it is not measured here.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import path from "node:path";
import { after, before, test } from "node:test";
import { demoDir, installDemoRoute } from "./activity-log-browser-harness.mjs";
import { launchChromium } from "./mobile-5tab-browser-harness.mjs";

const ORIGIN = "http://collie-test.local";
// The last demo script to wrap window.fetch: what is appended here sees every request first.
const LAST_FETCH_SCRIPT = "machine-monitor-demo.js";
const FIRST_ROW = "#auto-body .inbox-row";
const SHAPES = [
  { width: 390, height: 844, mobile: true },
  { width: 844, height: 390, mobile: true },
  { width: 710, height: 900, mobile: true },
  { width: 710, height: 900, mobile: false },
  { width: 1440, height: 900, mobile: false },
];

let browser;
before(async () => { browser = await launchChromium(); });
after(async () => { await browser?.close(); });

// Runs in the page. Holds every /api/inbox answer until the test calls answerInbox(), then
// answers with the first `keep` conversations, or with an error for `fail`.
function holdInbox({ keep, fail }) {
  const demoFetch = window.fetch;
  const answered = new Promise((resolve) => { window.answerInbox = resolve; });
  window.fetch = async (input, init) => {
    const url = new URL(typeof input === "string" ? input : input.url, location.href);
    if (url.pathname !== "/api/inbox") return demoFetch(input, init);
    await answered;
    const headers = { "Content-Type": "application/json" };
    if (fail) return new Response(JSON.stringify({ error: "offline" }), { status: 500, headers });
    const body = await (await demoFetch(input, init)).json();
    if (keep !== undefined) body.convs = body.convs.slice(0, keep);
    return new Response(JSON.stringify(body), { headers });
  };
  window.inboxShift = 0;
  new PerformanceObserver((list) => {
    for (const entry of list.getEntries()) {
      if (entry.sources.some(({ node }) => (node?.nodeType === Node.ELEMENT_NODE ? node : node?.parentElement)?.closest("#auto-body"))) window.inboxShift += entry.value;
    }
  }).observe({ type: "layout-shift", buffered: true });
}

async function openLoading(t, { width, height, mobile }, answer = {}) {
  const context = await browser.newContext({
    viewport: { width, height }, isMobile: mobile, hasTouch: mobile, serviceWorkers: "block", locale: "zh-CN", reducedMotion: "reduce",
  });
  t.after(() => context.close());
  await installDemoRoute(context, { separateScripts: true });
  await context.route(`${ORIGIN}/${LAST_FETCH_SCRIPT}`, (route) => route.fulfill({
    contentType: "application/javascript; charset=utf-8",
    body: `${readFileSync(path.join(demoDir, LAST_FETCH_SCRIPT), "utf8")}\n;(${holdInbox})(${JSON.stringify(answer)});`,
  }));
  const page = await context.newPage();
  page.setDefaultTimeout(10000);
  await page.goto(`${ORIGIN}/#/auto/inbox`);
  await page.locator("#auto-body [aria-busy=true]").waitFor({ state: "visible" });
  return page;
}

const top = (page, selector) => page.locator(selector).first().evaluate((el) => el.getBoundingClientRect().top);
const settle = (page) => page.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(done, 100)))));

for (const shape of SHAPES) {
  for (const keep of [undefined, 1]) {
    test(`${shape.width}x${shape.height} ${shape.mobile ? "touch" : "mouse"}, ${keep ?? "all"} conversations: the first row stays where its placeholder was`, async (t) => {
      const page = await openLoading(t, shape, { keep });
      await settle(page);
      assert.ok(await page.locator(FIRST_ROW).count(), "the placeholder shows conversation rows");
      const held = await top(page, FIRST_ROW);
      await page.evaluate(() => window.answerInbox());
      await page.locator(`${FIRST_ROW}[data-conv]`).first().waitFor({ state: "visible" });
      await settle(page);
      const shown = await top(page, FIRST_ROW);
      assert.ok(Math.abs(shown - held) <= 1, `first row moved from ${held}px to ${shown}px`);
      const shift = await page.evaluate(() => window.inboxShift);
      assert.ok(shift <= 0.01, `the inbox shifted by ${shift.toFixed(3)}`);
      assert.equal(await page.locator("#auto-body .skel-row").count(), 0);
    });
  }
}

test("an empty inbox and a failed one leave nothing of the placeholder behind", async (t) => {
  for (const [answer, selector] of [[{ keep: 0 }, ".empty-row"], [{ fail: true }, ".load-err"]]) {
    const page = await openLoading(t, SHAPES.at(-1), answer);
    await page.evaluate(() => window.answerInbox());
    const shown = page.locator(`#auto-body ${selector}`);
    await shown.waitFor({ state: "visible" });
    await settle(page);
    assert.equal(await page.locator("#auto-body :is(.skel-row, [aria-busy=true])").count(), 0);
    const { width, height } = await shown.boundingBox();
    assert.ok(height < 160 && width > height, `${selector} is ${width}x${height}`);
  }
});
