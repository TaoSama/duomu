// The demo's tasks completed "today" are counted by the day the page is in. Right
// after midnight they must still be today's, or every suite that counts them fails.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

let browser;
before(async () => {
  const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
  assert.ok(playwright, "Run scripts/check.sh to provision Playwright");
  browser = await createRequire(import.meta.url)(playwright).chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
});
after(async () => { await browser?.close(); });

for (const [hour, minute] of [[0, 0], [0, 2], [23, 58]]) {
  const name = `${String(hour).padStart(2, "0")}:${String(minute).padStart(2, "0")}`;
  test(`tasks completed today are there at ${name}`, async (t) => {
    const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, serviceWorkers: "block", reducedMotion: "reduce" });
    t.after(() => context.close());
    const time = new Date();
    time.setHours(hour, minute, 1, 0);
    await context.clock.install({ time });
    await installDemoRoute(context);
    const page = await context.newPage();
    page.setDefaultTimeout(10000);
    await page.goto("http://collie-test.local/#/collie");
    await page.locator("#task-btn").click();
    await page.locator("#task-panel .tp-tally > .done", { hasText: /^2 / }).waitFor();
    const times = await page.evaluate(async (dayStart) => {
      const query = new URLSearchParams({ from: new Date(dayStart).toISOString(), to: new Date(Date.now() + 1).toISOString() });
      return (await (await fetch("/api/super/tasks/completed?" + query)).json()).tasks.map((task) => task.at);
    }, new Date(time).setHours(0, 0, 0, 0));
    assert.equal(times.length, 2);
    assert.ok(times[0] > times[1], "still the latest first");
  });
}
