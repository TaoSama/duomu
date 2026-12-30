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
    await page.goto(origin + "/?clean#/duomu");
    await page.locator("#app").waitFor();
    await run(page);
    assert.deepEqual(errors, [], `unexpected console/page errors: ${errors.join("; ")}`);
  } finally {
    await context.close();
  }
}

test("foldable/tablet open sidebar: #nav-devices pill never loses hit to footer icons and single-row footer geometry stays intact", async () => {
  const cases = [
    { width: 600, compactSideW: 0, expectChangelog: false },
    { width: 673, compactSideW: 400, expectChangelog: true },
    { width: 710, compactSideW: 0, expectChangelog: false },
    { width: 710, compactSideW: 400, expectChangelog: true },
    { width: 820, compactSideW: 0, expectChangelog: false },
    { width: 820, compactSideW: 268, expectChangelog: false },
    { width: 820, compactSideW: 272, expectChangelog: true },
    { width: 820, compactSideW: 360, expectChangelog: true },
  ];
  for (const { width, compactSideW, expectChangelog } of cases) {
    const tag = `${width}px${compactSideW ? `-sw${compactSideW}` : ""}`;
    await withDemo({ width, height: 900, mobile: true }, async (page) => {
      if (compactSideW) {
        await page.evaluate((w) => {
          localStorage.setItem("duomu.compactSideW", JSON.stringify(w));
          document.querySelector("#app")?.style.setProperty("--compact-side-w", `${w}px`);
        }, compactSideW);
      }
      const toggle = page.locator("#v-duomu .sidebar-toggle, .sidebar-toggle").first();
      if (await toggle.isVisible().catch(() => false)) {
        if (!(await page.locator("#nav-devices").isVisible().catch(() => false))) {
          await toggle.click();
        }
      }
      await page.locator("#nav-devices").waitFor({ state: "visible" });
      await page.locator("#nav-wb").waitFor({ state: "visible" });
      if (expectChangelog) {
        await page.locator("#nav-changelog").waitFor({ state: "visible" });
      }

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
        const cr = cl.getBoundingClientRect();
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
        const clCenter = cr.width > 0 ? document.elementFromPoint(cr.left + cr.width / 2, cr.top + cr.height / 2)?.closest("a, button")?.id : "";
        const side = document.querySelector(".side");
        return {
          footH: Math.round(fr.height),
          devH: Math.round(dr.height),
          wbTop: Math.round(wr.top),
          wbH: Math.round(wr.height),
          clDisplay: getComputedStyle(cl).display,
          clH: Math.round(cr.height),
          clHitH: cr.width > 0 ? hitH(cl) : 0,
          clCenter,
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

      assert.deepEqual(res.stolen, [], `${tag} #nav-devices must not be stolen by footer icons: ${JSON.stringify(res.stolen.slice(0, 6))}`);
      assert.equal(res.wbCenter, "nav-wb", `${tag} #nav-wb center hits itself`);
      assert.equal(res.mcCenter, "nav-machines", `${tag} #nav-machines center hits itself`);
      if (expectChangelog) {
        assert.notEqual(res.clDisplay, "none", `${tag} #nav-changelog shows directly when sidebar is wide enough`);
        assert.equal(res.clCenter, "nav-changelog", `${tag} #nav-changelog center hits itself`);
        assert.equal(res.clH, 32, `${tag} #nav-changelog visible height stays 32px`);
        assert.ok(res.clHitH >= 44, `${tag} #nav-changelog hit height stays >=44px, got ${res.clHitH}`);
      } else {
        assert.equal(res.clDisplay, "none", `${tag} #nav-changelog folds into More menu when narrow`);
      }
      assert.equal(res.footH, 49, `${tag} .side-foot height must be single-row 49px, got ${res.footH}`);
      assert.equal(res.wbH, 32, `${tag} #nav-wb visible height stays 32px`);
      assert.equal(res.footOverflowY, 0, `${tag} .side-foot must not overflow vertically, got ${res.footOverflowY}`);
      assert.equal(res.sideOverflowY, 0, `${tag} .side must not overflow vertically, got ${res.sideOverflowY}`);
      assert.equal(res.docOverflowY, 0, `${tag} must not introduce document vertical overflow`);
      assert.ok(res.devHitH >= 43, `${tag} #nav-devices hit height stays >=44px, got ${res.devHitH}`);
      assert.ok(res.wbHitH >= 44, `${tag} #nav-wb hit height stays >=44px, got ${res.wbHitH}`);
      assert.ok(res.mcHitH >= 44, `${tag} #nav-machines hit height stays >=44px, got ${res.mcHitH}`);
    });
  }
});
