// A conversation that cannot be read stays open on a phone, says why, and opens on 重试.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import path from "node:path";
import { after, before, test } from "node:test";
import { demoDir, installDemoRoute } from "./activity-log-browser-harness.mjs";
import { launchChromium } from "./mobile-5tab-browser-harness.mjs";

const ORIGIN = "http://collie-test.local";
const LAST_FETCH_SCRIPT = "machine-monitor-demo.js"; // the last demo script to wrap window.fetch

let browser;
before(async () => { browser = await launchChromium(); });
after(async () => { await browser?.close(); });

// Runs in the page: conversation reads fail while window.convDown is set. The preview still answers.
// Reading ahead always fails, or the list would have the messages before the line goes down.
function failConvReads() {
  const demoFetch = window.fetch;
  window.convDown = false;
  window.convReads = 0;
  window.fetch = async (input, init) => {
    const url = new URL(typeof input === "string" ? input : input.url, location.href);
    if (url.searchParams.has("prefetch")) return new Response("{}", { status: 504 });
    if (url.pathname === "/api/inbox/conv" && !url.searchParams.has("preview") && (init?.method || "GET") === "GET") {
      window.convReads++;
      if (window.convDown) return new Response(JSON.stringify({ error: "网关超时" }), { status: 504, headers: { "Content-Type": "application/json" } });
    }
    return demoFetch(input, init);
  };
}

const larkRow = (page) => page.locator('#inbox-rows .inbox-row[data-conv^="larkx:"]:not([data-conv^="larkx:doc:"])').first();
async function openInbox(t) {
  const context = await browser.newContext({
    viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true, serviceWorkers: "block", locale: "zh-CN", reducedMotion: "reduce",
  });
  t.after(() => context.close());
  await installDemoRoute(context, { separateScripts: true });
  await context.route(`${ORIGIN}/${LAST_FETCH_SCRIPT}`, (route) => route.fulfill({
    contentType: "application/javascript; charset=utf-8",
    body: `${readFileSync(path.join(demoDir, LAST_FETCH_SCRIPT), "utf8")}\n;(${failConvReads})();`,
  }));
  const page = await context.newPage();
  page.setDefaultTimeout(10000);
  await page.goto(`${ORIGIN}/#/auto/inbox`);
  await page.addStyleTag({ content: ".demo-badge { display: none; }" }); // only the demo has it
  await larkRow(page).waitFor({ state: "visible" });
  return page;
}

test("a failed read keeps the conversation open with its reason, and 重试 opens it", async (t) => {
  const page = await openInbox(t);
  await page.evaluate(() => { window.convDown = true; window.convReads = 0; });
  await larkRow(page).click();

  const retry = page.locator("#inbox-detail [data-conv-retry]");
  await retry.waitFor({ state: "visible" });
  assert.ok(await page.evaluate(() => window.convReads) >= 2, "it is tried once more by itself");
  assert.equal(await page.locator("#inbox-detail .conv-banner.warn span").textContent(), "网关超时");
  assert.ok((await page.locator("#inbox-detail .conv-title-name").textContent()).trim());
  const box = await retry.boundingBox();
  assert.ok(box.x + box.width <= 390 && box.y + box.height <= 844, "the button is on the screen");
  if (process.env.COLLIE_TEST_SHOTS) await page.screenshot({ path: path.join(process.env.COLLIE_TEST_SHOTS, "inbox-load-failure.png") });

  await page.evaluate(() => { window.convDown = false; });
  await retry.click();
  await page.locator("#inbox-detail .conv-msgs [data-msg-id]").first().waitFor({ state: "visible" });
  assert.equal(await retry.count(), 0);

  // A poll that fails later leaves the messages and the text being written alone.
  await page.evaluate(() => { window.convDown = true; window.convReads = 0; });
  const input = page.locator("#inbox-detail [data-conv-input]");
  const typed = await input.count() ? "写到一半" : "";
  if (typed) await input.fill(typed);
  await page.waitForFunction(() => window.convReads > 0);
  assert.ok(await page.locator("#inbox-detail .conv-msgs [data-msg-id]").count());
  if (typed) assert.equal(await input.inputValue(), typed);
});

test("a read whose body hangs says it is slow after 5 s, then times out; 重试 gives up the one under way", async (t) => {
  const page = await openInbox(t);
  await page.evaluate(() => {
    const before = window.fetch;
    window.hang = true;
    window.writes = [];
    window.told = []; // whether each read says that the one before timed out
    window.fetch = async (input, init) => {
      const url = new URL(typeof input === "string" ? input : input.url, location.href);
      if ((init?.method || "GET") !== "GET") window.writes.push(url.pathname);
      if (!window.hang || url.pathname !== "/api/inbox/conv" || url.searchParams.has("preview")) return before(input, init);
      window.told.push(url.searchParams.get("timed_out"));
      // The headers are here, the body never comes.
      return new Response(new ReadableStream({ start(c) {
        init.signal.addEventListener("abort", () => c.error(init.signal.reason), { once: true });
      } }), { headers: { "Content-Type": "application/json" } });
    };
  });
  const started = Date.now();
  await larkRow(page).click();
  const banner = page.locator("#inbox-detail .conv-banner"), retry = page.locator("#inbox-detail [data-conv-retry]");
  await retry.waitFor({ state: "visible" });
  const slowAfter = Date.now() - started;
  assert.ok(slowAfter >= 4500 && slowAfter < 7500, `the retry was offered after ${slowAfter} ms`);
  assert.match(await banner.textContent(), /比平时慢，还在读取/);
  await page.locator("#inbox-detail .conv-banner.warn").waitFor({ state: "visible", timeout: 25_000 });
  const failedAfter = Date.now() - started;
  assert.ok(failedAfter > 14_000 && failedAfter < 24_500, `it took ${failedAfter} ms to fail`);
  assert.match(await banner.textContent(), /读取会话超时/);
  assert.deepEqual(await page.evaluate(() => window.told.slice(0, 2)), [null, "1"], "the hub is told of the timeout");
  await page.evaluate(() => { window.hang = false; });
  await retry.click();
  await page.locator("#inbox-detail .conv-msgs [data-msg-id]").first().waitFor({ state: "visible" });
  assert.deepEqual(await page.evaluate(() => window.writes.filter((p) => p.startsWith("/api/inbox"))), []);
});

// The first read is given up at 重试 and still answers, or times out, seconds later.
for (const late of ["answers", "times out"]) {
  test(`after 重试 the first read ${late} late and nothing is marked read`, async (t) => {
    const page = await openInbox(t);
    await page.evaluate((late) => {
      const before = window.fetch;
      let first = true;
      window.writes = [];
      window.fetch = async (input, init) => {
        const url = new URL(typeof input === "string" ? input : input.url, location.href), method = init?.method || "GET";
        if (method !== "GET") window.writes.push(`${method} ${url.pathname}`);
        if (url.pathname !== "/api/inbox/conv" || method !== "GET" || url.searchParams.has("preview") || url.searchParams.has("prefetch")) return before(input, init);
        const held = first;
        first = false;
        const data = await (await before(input, { ...init, signal: undefined })).json();
        delete data.history; // no read boundary: opening it would mark all of it read
        // It ignores being cancelled, as one already answered does.
        if (held) setTimeout(() => { window.firstDone = true; }, 9100);
        if (held && late === "answers") await new Promise((resolve) => setTimeout(resolve, 8500));
        if (held && late === "times out") await new Promise((_, reject) => setTimeout(() => reject(new DOMException("timed out", "TimeoutError")), 9000));
        return new Response(JSON.stringify(data), { headers: { "Content-Type": "application/json" } });
      };
      addEventListener("unhandledrejection", (e) => window.writes.push("unhandled " + e.reason));
    }, late);
    await larkRow(page).click();
    await page.locator("#inbox-detail [data-conv-retry]").click();
    await page.locator("#inbox-detail .conv-msgs [data-msg-id]").first().waitFor({ state: "visible" });
    await page.waitForFunction(() => window.firstDone || window.writes.length || performance.now() > 60_000);
    await page.waitForTimeout(1000);
    assert.deepEqual(await page.evaluate(() => window.writes), []);
    assert.ok(await page.locator("#inbox-detail .conv-msgs [data-msg-id]").count());
  });
}
