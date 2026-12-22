import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);
const demo = "http://collie-test.local/";

async function open(t, { width, height, mobile, lang = "zh", theme = "light" }, path) {
  const { chromium } = require(playwright);
  const browser = await chromium.launch({
    headless: true,
    executablePath: process.env.COLLIE_TEST_CHROMIUM,
    args: ["--no-sandbox"],
  });
  t.after(() => browser.close());
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
    hasTouch: mobile,
    isMobile: mobile,
    locale: lang === "en" ? "en-US" : "zh-CN",
    colorScheme: theme,
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  const errors = [];
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context);
  await context.addInitScript(({ th, lg }) => {
    localStorage.setItem("duomu.theme", th);
    localStorage.removeItem("duomu.skin");
    localStorage.setItem("duomu.lang", JSON.stringify(lg));
  }, { th: theme, lg: lang });
  const page = await context.newPage();
  page.setDefaultTimeout(5000);
  page.on("pageerror", (err) => errors.push(err.message));
  await page.goto(demo + path);
  t.after(() => assert.deepEqual(errors, [], "page errors"));
  return page;
}

const viewports = [
  { name: "desktop-1440", width: 1440, height: 900, mobile: false, expectBtnH: 32, maxBarH: 48 },
  { name: "foldable-720", width: 720, height: 900, mobile: true, expectBtnH: 30, maxBarH: 52 },
  { name: "mobile-390", width: 390, height: 844, mobile: true, expectBtnH: 30, maxBarH: 96 },
];

for (const vp of viewports) {
  test(`failover banner stays compact and unstretched at ${vp.name}`, { skip: !playwright }, async (t) => {
    for (const phase of ["active", "primary_ready", "exhausted", "same_alias_active"]) {
      const page = await open(t, vp, `?failover=${phase}#/collie`);
      const bar = page.locator("#router-failover-bar");
      await bar.waitFor({ state: "visible" });
      const metrics = await bar.evaluate((el) => {
        const br = el.getBoundingClientRect();
        const btns = [...el.querySelectorAll(".fb-bar-actions button")].map((b) => {
          const r = b.getBoundingClientRect();
          const after = getComputedStyle(b, "::after");
          return {
            label: b.textContent.trim() || b.getAttribute("aria-label"),
            w: r.width,
            h: r.height,
            top: r.top,
            bottom: r.bottom,
            left: r.left,
            right: r.right,
            isDanger: b.classList.contains("danger"),
            afterContent: after.content,
            afterTop: parseFloat(after.top) || 0,
            afterBottom: parseFloat(after.bottom) || 0,
          };
        });
        return {
          barW: br.width,
          barH: br.height,
          btns,
          overflowX: document.documentElement.scrollWidth > window.innerWidth,
        };
      });

      assert.equal(metrics.overflowX, false, `${vp.name}/${phase}: no horizontal overflow`);
      assert.ok(metrics.barH <= vp.maxBarH, `${vp.name}/${phase}: bar height ${metrics.barH} <= ${vp.maxBarH}`);
      assert.ok(metrics.btns.length >= 2, `${vp.name}/${phase}: expected action buttons`);
      for (const b of metrics.btns) {
        assert.equal(Math.round(b.h), vp.expectBtnH, `${vp.name}/${phase}/${b.label}: visual height ${b.h}`);
        assert.ok(b.w < metrics.barW * 0.45, `${vp.name}/${phase}/${b.label}: width ${b.w} should hug content, not stretch (${metrics.barW})`);
      }
      // Buttons stay on a single row with no overlap.
      assert.ok(Math.abs(metrics.btns[0].top - metrics.btns[1].top) <= 1, `${vp.name}/${phase}: buttons share one row`);
      assert.ok(metrics.btns[1].left >= metrics.btns[0].right + 4, `${vp.name}/${phase}: buttons keep horizontal gap`);
      if (phase === "exhausted") {
        assert.equal(metrics.btns[0].isDanger, true, `${vp.name}: exhausted settings button keeps .danger`);
      }
      if (vp.mobile) {
        // Verify ::after expands vertical touch target to >= 44px and real taps near the edge hit the button.
        const first = metrics.btns[0];
        const effectiveH = first.h - first.afterTop - first.afterBottom;
        assert.ok(effectiveH >= 44, `${vp.name}/${phase}: touch hit height ${effectiveH} >= 44`);
        const cx = first.left + first.w / 2;
        const hitTop = await page.evaluate(({ x, y }) => !!document.elementFromPoint(x, y)?.closest("[data-fallback-action], [data-fallback-settings-link]"), { x: cx, y: first.top - 5 });
        const hitBot = await page.evaluate(({ x, y }) => !!document.elementFromPoint(x, y)?.closest("[data-fallback-action], [data-fallback-settings-link]"), { x: cx, y: first.bottom + 5 });
        assert.equal(hitTop, true, `${vp.name}/${phase}: top touch extension hits button`);
        assert.equal(hitBot, true, `${vp.name}/${phase}: bottom touch extension hits button`);
      }
    }
  });

  test(`settings cooldown banner keeps compact button at ${vp.name}`, { skip: !playwright }, async (t) => {
    const page = await open(t, vp, "?failover=active#/auto/settings");
    const bar = page.locator("#router-failover-settings [data-fallback-cooldown]");
    await bar.waitFor({ state: "visible" });
    const m = await bar.evaluate((el) => {
      const br = el.getBoundingClientRect();
      const b = el.querySelector("button").getBoundingClientRect();
      return { barW: br.width, barH: br.height, btnW: b.width, btnH: b.height };
    });
    assert.equal(Math.round(m.btnH), vp.expectBtnH, `${vp.name} cooldown button height`);
    assert.ok(m.btnW < m.barW * 0.45, `${vp.name} cooldown button width ${m.btnW} should not stretch across ${m.barW}`);
  });
}

test("English failover labels stay single-row without overflow at 390px and 720px", { skip: !playwright }, async (t) => {
  for (const vp of [viewports[1], viewports[2]]) {
    const page = await open(t, { ...vp, lang: "en" }, "?failover=primary_ready#/collie");
    const bar = page.locator("#router-failover-bar");
    await bar.waitFor({ state: "visible" });
    const m = await bar.evaluate((el) => {
      const btns = [...el.querySelectorAll(".fb-bar-actions button")].map((b) => b.getBoundingClientRect());
      return {
        overflowX: document.documentElement.scrollWidth > window.innerWidth,
        sameRow: btns.length === 2 && Math.abs(btns[0].top - btns[1].top) <= 1,
      };
    });
    assert.equal(m.overflowX, false, `${vp.name} en overflow`);
    assert.equal(m.sameRow, true, `${vp.name} en buttons stay on one row`);
  }
});
