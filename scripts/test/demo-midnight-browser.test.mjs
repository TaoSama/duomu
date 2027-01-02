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
    await page.goto("http://collie-test.local/#/duomu");
    await page.locator("#task-btn").click();
    await page.locator("#task-panel .tp-tally > .done", { hasText: /^2 / }).waitFor();
    const res = await page.evaluate(async (dayStart) => {
      const query = new URLSearchParams({ from: new Date(dayStart).toISOString(), to: new Date(Date.now() + 1).toISOString() });
      const completed = await (await fetch("/api/super/tasks/completed?" + query)).json();
      const watches = await (await fetch("/api/super/watches?window=today")).json();
      const searchToday = await (await fetch("/api/search/sessions", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ query: "", browse: true, since: "today", limit: 200 }),
      })).json();
      const searchAll = await (await fetch("/api/search/sessions", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ query: "", browse: true, since: "", limit: 200 }),
      })).json();
      const activeCount = (r) => (r.results || []).filter((item) => item.source_type !== "history").length;
      return {
        times: completed.tasks.map((task) => task.at),
        watchTotal: watches.total_stats,
        watchDuty: watches.stats?.w_demo_duty,
        watchFaq: watches.stats?.w_demo_faq,
        searchTodayActive: activeCount(searchToday),
        searchAllActive: activeCount(searchAll),
      };
    }, new Date(time).setHours(0, 0, 0, 0));
    assert.equal(res.times.length, 2);
    assert.ok(res.times[0] > res.times[1], "still the latest first");
    assert.equal(res.watchTotal?.consumed, 5, "watch stats today keeps all 5 today hits");
    assert.equal(res.watchTotal?.matched, 2, "watch stats today keeps both today matches");
    assert.equal(res.watchDuty?.consumed, 3, "duty watch keeps its 3 today hits");
    assert.equal(res.watchFaq?.consumed, 2, "faq watch keeps its 2 today hits");
    assert.ok(res.searchAllActive > 50, "active demo sessions have >50 searchable messages");
    assert.equal(res.searchTodayActive, res.searchAllActive, "today session search does not lose active demo messages right after midnight");
  });
}
