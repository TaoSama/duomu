// An open memory card keeps its file name and time clear of Edit and Delete.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);

let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await require(playwright).chromium.launch(options);
});
after(async () => { await browser?.close(); });

test("the file name gives way to the buttons at every width", async (t) => {
  for (const lang of ["zh", "en"]) {
    const context = await browser.newContext({ viewport: { width: 360, height: 800 }, serviceWorkers: "block", reducedMotion: "reduce" });
    t.after(() => context.close());
    await context.route("**/*", (route) => route.abort());
    await installDemoRoute(context);
    await context.addInitScript((lg) => localStorage.setItem("duomu.lang", JSON.stringify(lg)), lang);
    const page = await context.newPage();
    page.setDefaultTimeout(10000);
    await page.goto("http://collie-test.local/#/auto/memory", { waitUntil: "networkidle" });
    const card = page.locator('.mem-fold[data-path^="tasks/"]').first();
    await card.locator("summary").click();
    for (const long of [false, true]) {
      if (long) await card.locator(".mem-file .mono").evaluate((node) => { node.textContent = "tasks/" + "a-rather-long-file-name-".repeat(8) + ".md"; });
      for (const width of [360, 390, 960, 1440]) {
        await page.setViewportSize({ width, height: 800 });
        const box = await card.evaluate((node) => {
          const file = node.querySelector(".mem-file").getBoundingClientRect(), acts = node.querySelector(".mem-actions").getBoundingClientRect();
          const time = node.querySelector(".mem-file > :last-child").getBoundingClientRect();
          const apart = file.right <= acts.left + 1 || file.bottom <= acts.top + 1 || acts.bottom <= file.top + 1;
          return { apart, time: time.right <= file.right + 1, page: document.documentElement.scrollWidth - innerWidth };
        });
        assert.ok(box.apart && box.time && box.page <= 1, `${lang} ${width} long=${long} ${JSON.stringify(box)}`);
      }
    }
  }
});
