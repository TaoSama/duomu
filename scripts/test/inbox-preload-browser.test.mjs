// On a phone, a conversation the list has read ahead opens with its messages while the
// network is still busy, and nothing is marked read before the person opens it.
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

// Runs in the page: records inbox requests; reads for an open conversation wait while window.held is set.
function watchInbox() {
  const demoFetch = window.fetch;
  window.ahead = [];
  window.writes = [];
  window.fetch = async (input, init) => {
    const url = new URL(typeof input === "string" ? input : input.url, location.href), method = init?.method || "GET";
    if (method !== "GET" && url.pathname.startsWith("/api/inbox")) window.writes.push(`${method} ${url.pathname}`);
    if (url.pathname !== "/api/inbox/conv" || method !== "GET") return demoFetch(input, init);
    const id = url.searchParams.get("id");
    if (url.searchParams.has("prefetch")) {
      const res = await demoFetch(input, init);
      window.ahead.push(id);
      return res;
    }
    if (window.held) await window.held;
    return demoFetch(input, init);
  };
}

async function openInbox(t) {
  const context = await browser.newContext({
    viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true, serviceWorkers: "block", locale: "zh-CN", reducedMotion: "reduce",
  });
  t.after(() => context.close());
  await installDemoRoute(context, { separateScripts: true });
  await context.route(`${ORIGIN}/${LAST_FETCH_SCRIPT}`, (route) => route.fulfill({
    contentType: "application/javascript; charset=utf-8",
    body: `${readFileSync(path.join(demoDir, LAST_FETCH_SCRIPT), "utf8")}\n;(${watchInbox})();`,
  }));
  const page = await context.newPage();
  page.setDefaultTimeout(10000);
  await page.goto(`${ORIGIN}/#/auto/inbox`);
  await page.locator("#inbox-rows .inbox-row[data-conv]").first().waitFor({ state: "visible" });
  return page;
}
const badges = (page) => page.evaluate(() => [...document.querySelectorAll("#inbox-rows .inbox-row[data-conv]")]
  .map((row) => [row.dataset.conv, row.querySelector(".inbox-unread")?.textContent || ""]));

test("reading ahead leaves badges and read state alone, and the conversation opens from it", async (t) => {
  const page = await openInbox(t);
  const before = await badges(page);
  assert.ok(before.some(([, n]) => n), "the list has unread conversations");
  const unread = before.find(([id, n]) => n && id.startsWith("larkx:") && !id.startsWith("larkx:doc:"))[0];
  await page.waitForFunction((id) => window.ahead.includes(id), unread);
  await page.waitForTimeout(500); // any write it caused would be on its way
  assert.deepEqual(await page.evaluate(() => window.writes), []);
  assert.deepEqual(await badges(page), before);

  await page.evaluate(() => { window.held = new Promise((resolve) => { window.release = resolve; }); });
  await page.locator(`#inbox-rows .inbox-row[data-conv="${unread}"]`).tap();
  await page.locator("#inbox-detail .conv-msgs [data-msg-id]").first().waitFor({ state: "visible" });
  assert.equal(await page.locator("#inbox-detail [data-conv-retry]").count(), 0);
  await page.evaluate(() => window.release());
});
