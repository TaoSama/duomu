import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute, measureOneSettled } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);
const demo = "http://collie-test.local/";

let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const { chromium } = require(playwright);
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await chromium.launch(options);
});
after(async () => { await browser?.close(); });

async function open(t, { width, height, mobile, lang = "zh", theme = "light", fixedTime }, path) {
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
  t.after(() => context.close());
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
  if (fixedTime) await page.clock.setFixedTime(fixedTime);
  page.on("pageerror", (err) => errors.push(err.message));
  await page.goto(demo + path, { waitUntil: "networkidle" });
  t.after(() => assert.deepEqual(errors, [], "page errors"));
  return page;
}

async function assertBannerButtons(page, barSelector, btnSelector, { label, expectBtnH, maxBarH, edgeOffset, checkHorizontalIcon = false }) {
  await page.locator(barSelector).waitFor({ state: "visible" });
  const result = await measureOneSettled(page, barSelector, (el, args) => {
    const br = el.getBoundingClientRect();
    const btns = [...el.querySelectorAll(args.btnSelector)];
    const items = btns.map((b) => {
      const r = b.getBoundingClientRect();
      const after = getComputedStyle(b, "::after");
      const cx = r.left + r.width / 2;
      const cy = r.top + r.height / 2;
      const hitTopEl = args.edgeOffset ? document.elementFromPoint(cx, r.top - args.edgeOffset) : null;
      const hitBotEl = args.edgeOffset ? document.elementFromPoint(cx, r.bottom + args.edgeOffset) : null;
      const hitLeftEl = args.checkHorizontalIcon && b.classList.contains("icon-btn")
        ? document.elementFromPoint(r.left - args.edgeOffset, cy) : null;
      const hitRightEl = args.checkHorizontalIcon && b.classList.contains("icon-btn")
        ? document.elementFromPoint(r.right + args.edgeOffset, cy) : null;
      return {
        text: b.textContent.trim() || b.getAttribute("aria-label"),
        w: r.width,
        h: r.height,
        top: r.top,
        bottom: r.bottom,
        left: r.left,
        right: r.right,
        isDanger: b.classList.contains("danger"),
        isIcon: b.classList.contains("icon-btn"),
        afterH: parseFloat(after.height) || 0,
        afterW: parseFloat(after.width) || 0,
        hitTopSame: hitTopEl === b,
        hitBotSame: hitBotEl === b,
        hitLeftSame: hitLeftEl === b,
        hitRightSame: hitRightEl === b,
      };
    });
    return {
      barW: br.width,
      barH: br.height,
      items,
      overflowX: document.documentElement.scrollWidth > window.innerWidth,
    };
  }, { btnSelector, edgeOffset, checkHorizontalIcon });

  assert.equal(result.overflowX, false, `${label}: no horizontal overflow`);
  if (maxBarH) assert.ok(result.barH <= maxBarH, `${label}: bar height ${result.barH} <= ${maxBarH}`);
  assert.ok(result.items.length >= 1, `${label}: expected at least 1 button`);
  for (const item of result.items) {
    assert.equal(Math.round(item.h), expectBtnH, `${label}/${item.text}: visual height ${item.h}`);
    assert.ok(item.w < result.barW * 0.45, `${label}/${item.text}: width ${item.w} should hug content, not stretch (${result.barW})`);
    if (edgeOffset) {
      assert.ok(item.afterH >= 43.9, `${label}/${item.text}: ::after height ${item.afterH} >= 44`);
      assert.equal(item.hitTopSame, true, `${label}/${item.text}: top -${edgeOffset}px must strictly hit button`);
      assert.equal(item.hitBotSame, true, `${label}/${item.text}: bottom +${edgeOffset}px must strictly hit button`);
      if (checkHorizontalIcon && item.isIcon) {
        assert.ok(item.afterW >= 43.9, `${label}/${item.text}: icon ::after width ${item.afterW} >= 44`);
        assert.equal(item.hitLeftSame, true, `${label}/${item.text}: icon left -${edgeOffset}px hits icon`);
        assert.equal(item.hitRightSame, true, `${label}/${item.text}: icon right +${edgeOffset}px hits icon`);
      }
    }
  }
  if (result.items.length >= 2) {
    assert.ok(Math.abs(result.items[0].top - result.items[1].top) <= 1, `${label}: buttons share one row`);
    assert.ok(result.items[1].left >= result.items[0].right + 4, `${label}: buttons keep horizontal gap`);
  }
  return result;
}

const viewports = [
  { name: "desktop-1440", width: 1440, height: 900, mobile: false, expectBtnH: 32, maxBarH: 48, edgeOffset: 0 },
  { name: "tablet-coarse-960", width: 960, height: 900, mobile: true, expectBtnH: 32, maxBarH: 52, edgeOffset: 5.5 },
  { name: "foldable-720", width: 720, height: 900, mobile: true, expectBtnH: 32, maxBarH: 52, edgeOffset: 5.5 },
  { name: "mobile-390", width: 390, height: 844, mobile: true, expectBtnH: 32, maxBarH: 45, edgeOffset: 5.5 },
];

for (const vp of viewports) {
  test(`failover banner stays compact with >=44px edge hit targets at ${vp.name}`, async (t) => {
    for (const phase of ["active", "primary_ready", "exhausted", "same_alias_active"]) {
      const page = await open(t, vp, `?failover=${phase}#/duomu`);
      const res = await assertBannerButtons(page, '#resource-alert-bar .ta-row[data-alert-source="failover"]', ".ta-acts button", {
        label: `${vp.name}/${phase}`,
        expectBtnH: vp.expectBtnH,
        maxBarH: vp.maxBarH,
        edgeOffset: vp.edgeOffset,
        checkHorizontalIcon: vp.mobile,
      });
      assert.ok(res.items.length >= 2, `${vp.name}/${phase}: expected action buttons`);
      if (phase === "exhausted") {
        assert.equal(res.items[0].isDanger, true, `${vp.name}: exhausted settings button keeps .danger`);
      }
    }
  });

  test(`settings cooldown banner keeps compact button and >=44px edge hit target at ${vp.name}`, async (t) => {
    const page = await open(t, vp, "?failover=active#/auto/settings");
    const bar = page.locator("#router-failover-settings [data-fallback-cooldown]");
    await bar.waitFor({ state: "visible" });
    await bar.evaluate((el) => el.scrollIntoView({ block: "center" }));
    await assertBannerButtons(page, "#router-failover-settings [data-fallback-cooldown]", "button", {
      label: `${vp.name}/settings-cooldown`,
      expectBtnH: vp.expectBtnH,
      edgeOffset: vp.edgeOffset,
    });
  });
}

for (const vp of [viewports[1], viewports[2], viewports[3]]) {
  test(`sibling top status banners (market, ext-update, offline monitor) hit >=44px outer edges at ${vp.name}`, async (t) => {
    const opts = { ...vp, lang: "en", theme: "dark" };

    // 1. Extension market top bar
    const marketPage = await open(t, opts, "#/auto/hooks/markets");
    await assertBannerButtons(marketPage, ".market-bar", ".market-bar-acts .btn", {
      label: `${vp.name}/market-bar`,
      expectBtnH: vp.expectBtnH,
      edgeOffset: vp.edgeOffset,
    });

    // 2. Extension update top bar
    const extPage = await open(t, opts, "#/auto/hooks/ext/github");
    await assertBannerButtons(extPage, ".ext-update-bar", ".btn", {
      label: `${vp.name}/ext-update-bar`,
      expectBtnH: vp.expectBtnH,
      edgeOffset: vp.edgeOffset,
    });

    // 3. Offline machine monitor banner (1h window shows "View pre-offline 24h" action)
    const devPage = await open(t, opts, "#/devices/machines");
    const openMon = devPage.locator('[data-machine-detail="studio"][data-machine-open-tab="monitor"]').first();
    await openMon.waitFor({ state: "visible" });
    await openMon.click();
    await devPage.locator(".mon-banner").waitFor({ state: "visible" });
    const range1h = devPage.locator('.mon-bar [data-mon-range="1h"]');
    if (await range1h.isVisible()) await range1h.click();
    await devPage.locator(".mon-banner-acts .btn").waitFor({ state: "visible" });
    await assertBannerButtons(devPage, ".mon-banner", ".mon-banner-acts .btn", {
      label: `${vp.name}/mon-banner`,
      expectBtnH: vp.expectBtnH,
      edgeOffset: vp.edgeOffset,
    });
  });
}

test("real touchscreen.tap on outer top and bottom 6.5px edges triggers actions at 390px and 720px", async (t) => {
  // 1. 390x844 zh exhausted "备用设置" opens #/settings/duomu on both top -5.5px and bottom +5.5px taps
  for (const edge of ["top", "bottom"]) {
    const page = await open(t, { width: 390, height: 844, mobile: true, lang: "zh", theme: "light" }, "?failover=exhausted#/duomu");
    const btn = page.locator('#resource-alert-bar [data-fallback-settings-link]');
    await btn.waitFor({ state: "visible" });
    await page.locator("#duomu-hdr-slots:not([hidden])").waitFor({ state: "visible", timeout: 3000 }).catch(() => {});
    const box = await btn.boundingBox();
    const x = box.x + box.width / 2;
    const y = edge === "top" ? box.y - 5.5 : box.y + box.height + 5.5;
    await page.touchscreen.tap(x, y);
    await page.waitForFunction(() => location.hash === "#/settings/duomu", null, { timeout: 3000 });
  }

  // 2. 390x844, 720x900 and 960x900 coarse (5px, 1px inside 6px vertical band for integer tap rounding) zh market "检查更新" triggers /api/ext-markets/check on both top and bottom edge taps
  for (const vp of [
    { width: 390, height: 844, offset: 5 },
    { width: 720, height: 900, offset: 5 },
    { width: 960, height: 900, offset: 5 },
  ]) {
    for (const edge of ["top", "bottom"]) {
      const page = await open(t, { width: vp.width, height: vp.height, mobile: true, lang: "zh", theme: "light" }, "#/auto/hooks/markets");
      const btn = page.locator(".market-bar-acts [data-market-check]");
      await btn.waitFor({ state: "visible" });
      await page.evaluate(() => {
        window.__marketChecks = 0;
        const orig = window.fetch.bind(window);
        window.fetch = (input, init) => {
          const url = typeof input === "string" ? input : input?.url || "";
          if (url.includes("/api/ext-markets/check")) window.__marketChecks++;
          return orig(input, init);
        };
      });
      const box = await btn.boundingBox();
      const x = box.x + box.width / 2;
      const y = edge === "top" ? box.y - vp.offset : box.y + box.height + vp.offset;
      await page.touchscreen.tap(x, y);
      await page.waitForFunction(() => window.__marketChecks >= 1, null, { timeout: 3000 });
    }
  }
});

test("English failover labels stay single-row without overflow at 390px and 720px", async (t) => {
  for (const vp of [viewports[2], viewports[3]]) {
    const page = await open(t, { ...vp, lang: "en", theme: "dark" }, "?failover=primary_ready#/duomu");
    await assertBannerButtons(page, '#resource-alert-bar .ta-row[data-alert-source="failover"]', ".ta-acts button", {
      label: `${vp.name}/en-primary_ready`,
      expectBtnH: vp.expectBtnH,
      edgeOffset: vp.edgeOffset,
    });
  }
});

test("foldable failover banner reveals the full clipped title on tap", async (t) => {
  const page = await open(t, { width: 720, height: 900, mobile: true }, "?failover=active#/duomu");
  await page.locator("#v-duomu .sidebar-toggle").tap();
  await page.locator(".side").waitFor({ state: "visible" });
  const title = page.locator('#resource-alert-bar [data-alert-source="failover"] .ta-title');
  const full = await title.evaluate(el => {
    el.textContent = el.textContent.repeat(3);
    return el.textContent;
  });
  assert.ok(await title.evaluate(el => el.scrollHeight > el.clientHeight));
  await title.tap();
  await page.locator("#toasts .toast").filter({ hasText: full }).waitFor();
});

test("phone alert keeps the attempt and actions on one line and reveals the failure reason", async (t) => {
  for (const lang of ["zh", "en"]) {
    const page = await open(t, { ...viewports[3], lang }, "?failover=same_alias_active#/duomu");
    const row = page.locator('#resource-alert-bar [data-alert-source="failover"]');
    await page.evaluate(() => {
      const render = window.duomuRouterRecovery.failoverBar;
      window.duomuRouterRecovery.failoverBar = (state, opts) =>
        render({ ...state, same_alias_attempts: 2, same_alias_max: 2 }, opts);
      window.demoFailoverPhase("same_alias_active");
    });
    await row.locator(".ta-title").filter({ hasText: "2/2" }).waitFor();
    for (const width of [360, 375, 390, 412, 430]) {
      await page.setViewportSize({ width, height: 844 });
      for (const scale of [1, 1.2]) {
        await page.evaluate(scale => {
          const root = document.documentElement;
          for (const [token, size] of [["--fs-meta", 13], ["--fs-small", 12]]) {
            root.style.setProperty(token, size * scale + "px");
          }
        }, scale);
        const metrics = await row.evaluate(el => {
          const title = el.querySelector(".ta-title");
          const buttons = [...el.querySelectorAll(".ta-acts button")];
          const center = node => node.getBoundingClientRect().top + node.getBoundingClientRect().height / 2;
          return {
            height: el.offsetHeight, fits: title.scrollWidth <= title.clientWidth,
            actions: buttons.length,
            aligned: buttons.every(b => Math.abs(center(b) - center(title)) < 1 &&
              b.getBoundingClientRect().right <= innerWidth && parseFloat(getComputedStyle(b, "::after").height) >= 44),
          };
        });
        assert.deepEqual(metrics, { height: 45, fits: true, actions: 3, aligned: true }, lang + "/" + width + "/" + scale);
      }
    }
    await row.locator(".ta-title").tap();
    await page.locator("#toasts .toast").filter({ hasText: lang === "zh" ? "第 2/2 次" : "Attempt 2/2" }).waitFor();
    const reason = "Backup connection timed out";
    await page.evaluate(reason => window.demoResourceAlerts([{
      id: "failure", kind: "router_problem", severity: "error", summary: "Switch failed", reason,
    }]), reason);
    await page.locator('[data-alert-id="failure"] .ta-title').tap();
    await page.locator("#toasts .toast").filter({ hasText: reason }).waitFor();
  }
});

for (const [selector, query, hash, ready] of [
  ["#worker-error", "worker-preview", "#/p/w6%3Ap1%40macbook", "#d-status .dot.error"],
  ["#dev-top-alert", "ha=lagging", "#/devices/connect", "#ha-connect-card"],
  ["#ha-router-alert", "ha=standby", "#/duomu", "#nav-devices.is-attn"],
]) {
  test(`${selector} stays closed after reload and returns after recovery`, async (t) => {
    // Keep the demo worker's creation time identical across reloads.
    const path = `?${query}&clean${hash}`;
    const page = await open(t, { ...viewports[3], fixedTime: new Date("2026-12-30T12:00:00Z") }, path);
    const banner = page.locator(selector);
    await banner.locator("[data-notice-close]").click();
    await banner.waitFor({ state: "hidden" });
    await page.reload({ waitUntil: "networkidle" });
    await page.locator(ready).waitFor({ state: "attached" });
    assert.equal(await banner.isVisible(), false, "same incident remains closed");
    await page.goto(demo + "?clean" + hash, { waitUntil: "networkidle" });
    await page.goto(demo + path, { waitUntil: "networkidle" });
    await banner.locator("[data-notice-close]").waitFor({ state: "visible" });
  });
}
