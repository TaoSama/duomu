// Browser regression: a Duomu-sent row's trailing "· N 分钟前" stays visible
// at the normal sidebar width on desktop and phone, even when the subtitle is
// too long; only the text before it is cut. Opt-in: set COLLIE_TEST_CHROMIUM.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const executablePath = process.env.COLLIE_TEST_CHROMIUM || undefined;
const require = createRequire(import.meta.url);

const measure = (page) => page.evaluate(() => [...document.querySelectorAll("#side-groups .item")]
  .filter((item) => item.checkVisibility() && item.querySelector(".by-duomu"))
  .map((item) => {
    const sub = item.querySelector(".sub"), time = sub.querySelector(".sub-time"), lead = sub.querySelector(".sub-lead");
    const s = sub.getBoundingClientRect(), t = time?.getBoundingClientRect();
    return {
      row: item.dataset.row, text: time?.textContent || "", leadCut: lead ? lead.scrollWidth > lead.clientWidth : false,
      shown: !!t && t.width > 0 && t.left >= s.left - 0.5 && t.right <= s.right + 0.5,
      sameLine: !!t && Math.abs(t.top - (lead?.getBoundingClientRect().top ?? t.top)) < 1,
    };
  }));

test("a Duomu-sent row keeps its sent time visible when the subtitle is too long", { skip: !process.env.COLLIE_TEST_PLAYWRIGHT }, async () => {
  const { chromium } = require(process.env.COLLIE_TEST_PLAYWRIGHT || "playwright");
  const browser = await chromium.launch({ executablePath, headless: true, args: ["--no-sandbox"] });
  try {
    for (const [width, height, mobile] of [[1440, 900, false], [390, 844, true]]) {
      const context = await browser.newContext({ viewport: { width, height }, isMobile: mobile, hasTouch: mobile, serviceWorkers: "block", locale: "zh-CN" });
      await installDemoRoute(context);
      const page = await context.newPage();
      const errors = [];
      page.on("pageerror", (error) => errors.push(error.message));
      await page.goto("http://collie-test.local/#/", { waitUntil: "networkidle" });
      await page.waitForSelector("#side-groups .item .by-duomu");
      const rows = await measure(page);
      const timed = rows.filter((r) => r.text);
      assert.ok(timed.length >= 2, `${width}: Duomu-sent rows with a time: ${JSON.stringify(rows)}`);
      for (const r of timed) {
        assert.match(r.text, /^ · .+/, `${width} ${r.row}`);
        assert.ok(r.shown, `${width} ${r.row}: the time is fully inside the subtitle`);
        assert.ok(r.sameLine, `${width} ${r.row}: the time stays on the subtitle's line`);
      }
      assert.ok(timed.some((r) => r.leadCut), `${width}: at least one long subtitle is cut before its time`);
      assert.deepEqual(errors, []);
      await context.close();
    }
  } finally {
    await browser.close();
  }
});
