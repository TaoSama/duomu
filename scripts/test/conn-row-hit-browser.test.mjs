import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const origin = "http://collie-test.local";
let browser;

before(async () => {
  assert.ok(playwright, "Run scripts/check.sh to provision Chromium");
  browser = await createRequire(import.meta.url)(playwright).chromium.launch({
    executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined,
  });
});

after(async () => {
  await browser?.close();
});

async function withDemo({ width, height = 900, mobile = true }, run) {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
    isMobile: mobile,
    hasTouch: mobile,
    locale: "zh-CN",
    colorScheme: "light",
    reducedMotion: "reduce",
    serviceWorkers: "block",
  });
  const errors = [];
  try {
    await context.route("**/*", (route) => route.abort());
    await installDemoRoute(context);
    await context.route("http://collie-test.local/img/**", (route) =>
      route.fulfill({ status: 200, contentType: "image/svg+xml", body: "<svg xmlns='http://www.w3.org/2000/svg'/>" }));
    await context.addInitScript(() => {
      localStorage.setItem("duomu.lang", '"zh"');
      localStorage.setItem("duomu.theme", '"light"');
      localStorage.setItem("duomu.skin", '"default"');
    });
    const page = await context.newPage();
    page.setDefaultTimeout(8000);
    page.on("pageerror", (err) => errors.push(err.message));
    page.on("console", (msg) => { if (msg.type() === "error") errors.push(msg.text()); });
    await page.goto(origin + "/?clean#/collie");
    await page.locator("#app").waitFor();
    await run(page);
    assert.deepEqual(errors, [], `unexpected console/page errors: ${errors.join("; ")}`);
  } finally {
    await context.close();
  }
}

test("foldable/tablet open sidebar: #nav-devices pill never loses hit to footer icons and single-row footer geometry stays intact", async () => {
  for (const width of [600, 710, 820]) {
    await withDemo({ width, height: 900, mobile: true }, async (page) => {
      const toggle = page.locator("#v-duomu .sidebar-toggle, .sidebar-toggle").first();
      if (await toggle.isVisible().catch(() => false)) {
        if (!(await page.locator("#nav-devices").isVisible().catch(() => false))) {
          await toggle.click();
        }
      }
      await page.locator("#nav-devices").waitFor({ state: "visible" });
      await page.locator("#nav-wb").waitFor({ state: "visible" });

      const res = await page.evaluate(() => {
        const foot = document.querySelector(".side-foot");
        const dev = document.querySelector("#nav-devices");
        const wb = document.querySelector("#nav-wb");
        const mc = document.querySelector("#nav-machines");
        const cl = document.querySelector("#nav-changelog");
        const fr = foot.getBoundingClientRect();
        const dr = dev.getBoundingClientRect();
        const wr = wb.getBoundingClientRect();
        const mr = mc.getBoundingClientRect();
        const stolen = [];
        for (const dy of [1, 2, 4, 6, 8, Math.floor(dr.height / 2)]) {
          const y = dr.bottom - dy;
          if (y < dr.top) continue;
          for (let x = dr.left + 4; x <= dr.right - 4; x += 6) {
            const hit = document.elementFromPoint(x, y)?.closest("a, button");
            if (hit !== dev) {
              stolen.push({ dy, x: Math.round(x), hit: hit?.id || hit?.className || "null" });
            }
          }
        }
        const hitH = (el) => {
          const r = el.getBoundingClientRect();
          const cx = r.left + r.width / 2;
          let topY = r.top + r.height / 2;
          let botY = topY;
          for (let y = Math.floor(topY); y >= Math.max(0, Math.floor(r.top - 16)); y--) {
            if (document.elementFromPoint(cx, y)?.closest("a, button") === el) topY = y;
            else if (y < r.top) break;
          }
          for (let y = Math.ceil(botY); y <= Math.min(window.innerHeight - 1, Math.ceil(r.bottom + 16)); y++) {
            if (document.elementFromPoint(cx, y)?.closest("a, button") === el) botY = y;
            else if (y > r.bottom) break;
          }
          return botY - topY + 1;
        };
        const wbCenter = document.elementFromPoint(wr.left + wr.width / 2, wr.top + wr.height / 2)?.closest("a, button")?.id;
        const mcCenter = document.elementFromPoint(mr.left + mr.width / 2, mr.top + mr.height / 2)?.closest("a, button")?.id;
        const side = document.querySelector(".side");
        return {
          footH: Math.round(fr.height),
          devH: Math.round(dr.height),
          wbTop: Math.round(wr.top),
          wbH: Math.round(wr.height),
          clDisplay: getComputedStyle(cl).display,
          devHitH: hitH(dev),
          wbHitH: hitH(wb),
          mcHitH: hitH(mc),
          wbCenter,
          mcCenter,
          footOverflowY: foot.scrollHeight - foot.clientHeight,
          sideOverflowY: side ? side.scrollHeight - side.clientHeight : 0,
          docOverflowY: document.documentElement.scrollHeight - window.innerHeight,
          stolen,
        };
      });

      assert.deepEqual(res.stolen, [], `${width}px #nav-devices must not be stolen by footer icons: ${JSON.stringify(res.stolen.slice(0, 6))}`);
      assert.equal(res.wbCenter, "nav-wb", `${width}px #nav-wb center hits itself`);
      assert.equal(res.mcCenter, "nav-machines", `${width}px #nav-machines center hits itself`);
      assert.equal(res.clDisplay, "none", `${width}px #nav-changelog moves into More menu on foldable unfolded`);
      assert.equal(res.footH, 49, `${width}px .side-foot height must be single-row 49px, got ${res.footH}`);
      assert.equal(res.wbH, 32, `${width}px #nav-wb visible height stays 32px`);
      assert.equal(res.footOverflowY, 0, `${width}px .side-foot must not overflow vertically, got ${res.footOverflowY}`);
      assert.equal(res.sideOverflowY, 0, `${width}px .side must not overflow vertically, got ${res.sideOverflowY}`);
      assert.equal(res.docOverflowY, 0, `${width}px must not introduce document vertical overflow`);
      assert.ok(res.devHitH >= 43, `${width}px #nav-devices hit height stays >=44px, got ${res.devHitH}`);
      assert.ok(res.wbHitH >= 44, `${width}px #nav-wb hit height stays >=44px, got ${res.wbHitH}`);
      assert.ok(res.mcHitH >= 44, `${width}px #nav-machines hit height stays >=44px, got ${res.mcHitH}`);
    });
  }
});
