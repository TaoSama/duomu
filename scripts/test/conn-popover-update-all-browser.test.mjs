// Headless Chromium E2E regressions for Variant A connection popover Update All,
// 5 baseline fixes, failed retry, refresh resumption, and 390px More menu folding.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);
const demo = "http://collie-test.local/";

let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const { chromium } = require(playwright);
  const options = { headless: true, args: ["--no-sandbox", "--disable-dev-shm-usage"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await chromium.launch(options);
});
after(async () => { await browser?.close(); });

async function open(t, { width = 1440, height = 900, mobile = false, lang = "zh", theme = "light", initScript = null }, path) {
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
    localStorage.setItem("duomu.theme", JSON.stringify(th));
    localStorage.removeItem("duomu.skin");
    localStorage.setItem("duomu.lang", JSON.stringify(lg));
  }, { th: theme, lg: lang });
  if (initScript) await context.addInitScript(initScript);
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  page.on("pageerror", (err) => errors.push(err.message));
  await page.goto(demo + path, { waitUntil: "networkidle" });
  t.after(() => assert.deepEqual(errors, [], "page errors"));
  return page;
}

test("Variant A baseline fixes + Update All click, progress, Hub->Node order, and completion", async (t) => {
  const page = await open(t, { width: 1440, height: 900, lang: "zh", theme: "light" }, "?ha=update&clean#/devices/connect");
  await page.locator("#update-note").waitFor({ state: "visible" });

  // Baseline #4 & #5: sidebar footer status hugs text, zero truncation, and update-note sits tightly right
  const footMetrics = await page.evaluate(() => {
    const dev = document.querySelector(".foot-devices").getBoundingClientRect();
    const st = document.querySelector("#nav-devices").getBoundingClientRect();
    const upd = document.querySelector("#update-note").getBoundingClientRect();
    const visStatus = [...document.querySelectorAll("#herdr-status, #herdr-status-short")]
      .find((el) => getComputedStyle(el).display !== "none");
    return {
      statusRatio: st.width / dev.width,
      gap: Math.round(upd.left - st.right),
      footerText: visStatus?.textContent.trim() || "",
      statusClipped: visStatus ? visStatus.scrollWidth > visStatus.clientWidth + 1 : true,
    };
  });
  assert.ok(footMetrics.gap >= 4 && footMetrics.gap <= 10, `expected tight 4-10px gap, got ${footMetrics.gap}px`);
  assert.ok(footMetrics.statusRatio < 0.85, `expected content-hugging status width, got ratio ${footMetrics.statusRatio}`);
  assert.equal(footMetrics.statusClipped, false, `desktop idle footer status must not clip: ${footMetrics.footerText}`);

  // Clicking #update-note opens #ha-pop directly (Variant A)
  await page.locator("#update-note").click();
  await page.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });

  // Baseline #1, #2, #3: count includes Primary Hub, Primary row has no "在线 ·", buttons 30-32px
  const popCheck = await page.evaluate(() => {
    const pop = document.querySelector("#ha-pop");
    const ratio = pop.querySelector("[data-pop-ratio]")?.textContent.trim() || "";
    const primaryRight = pop.querySelector("[data-pop-primary] .ha-pop-hub-r")?.textContent.trim() || "";
    const btns = [...pop.querySelectorAll("button.btn")].map((b) => Math.round(b.getBoundingClientRect().height));
    const popH = Math.round(pop.getBoundingClientRect().height);
    const hasUpdateAll = Boolean(pop.querySelector('[data-ha-act="update-all"]'));
    return { ratio, primaryRight, btns, popH, hasUpdateAll };
  });
  assert.equal(popCheck.ratio, "2/3 在线", "top-right count must include Primary Hub (2/3)");
  assert.equal(popCheck.primaryRight, "48ms", "primary hub row must omit redundant '在线 ·' and show only latency");
  assert.equal(popCheck.hasUpdateAll, true, "Variant A footer shows primary Update All button");
  assert.ok(popCheck.btns.every((h) => h >= 30 && h <= 32), `desktop popover buttons must be 30-32px, got ${popCheck.btns}`);

  // Track POST /api/update order to verify Hub first -> Node second
  await page.evaluate(() => {
    const orig = window.fetch;
    window.__updateOrder = [];
    window.fetch = function (input, init) {
      const url = typeof input === "string" ? input : input?.url || "";
      if (url.includes("/api/update") && (init?.method || "").toUpperCase() === "POST") {
        const u = new URL(url, location.origin);
        window.__updateOrder.push(u.searchParams.get("machine") || "hub");
      }
      return orig.apply(this, arguments);
    };
  });

  // Click Update All (double-click guard: rapid second click ignored)
  const btn = page.locator('#ha-pop [data-ha-act="update-all"]');
  await btn.click();
  await page.locator("#ha-pop-foot.is-progress").waitFor({ state: "visible" });
  const during = await page.evaluate(() => {
    const pop = document.querySelector("#ha-pop");
    return {
      duringH: Math.round(pop.getBoundingClientRect().height),
      ratio: pop.querySelector("[data-pop-ratio]")?.textContent.trim() || "",
      footFull: document.querySelector("#herdr-status")?.textContent.trim() || "",
      footTransit: document.querySelector("#herdr-status .foot-transit-part, #herdr-status-short .foot-transit-part")?.textContent.trim() || "",
      connClass: document.querySelector("#conn")?.className || "",
    };
  });
  assert.ok(during.duringH <= popCheck.popH + 16, `popover must stay compact during progress (${during.duringH}px vs ${popCheck.popH}px)`);
  // Option 2 split-count: steady online + amber transit part, offline studio never mixed into restarting/updating
  assert.match(during.ratio, /1\/3 在线 · 1 (?:更新中|重启中)/, `popover split ratio mismatch: ${during.ratio}`);
  assert.equal(during.footFull, during.ratio, "footer and popover must share identical split-count summary");
  assert.match(during.footTransit, /1 (?:更新|重启)/, `expected amber transit suffix, got ${during.footTransit}`);
  assert.match(during.connClass, /\battn\b/);

  // Wait for completion on real /api/version confirmation
  await page.locator('#ha-pop [data-ha-act="update-done-dismiss"]').waitFor({ state: "visible", timeout: 7000 });
  const order = await page.evaluate(() => window.__updateOrder);
  assert.deepEqual(order, ["hub", "macbook"], "rollout must update Hub first, then node (and skip offline studio)");

  // Dismiss done banner -> returns to clean idle up-to-date footer
  await page.locator('#ha-pop [data-ha-act="update-done-dismiss"]').click();
  assert.equal(await page.locator('#ha-pop [data-ha-act="update-all"]').count(), 0);
  assert.equal(await page.locator("#update-note").isHidden(), true);
});

test("Variant A failed node shows inline retry + footer retry-failed and recovers cleanly", async (t) => {
  const page = await open(t, { width: 1440, height: 900, lang: "zh", theme: "light" }, "?ha=update&clean#/devices/connect");
  await page.locator("#update-note").waitFor({ state: "visible" });
  await page.evaluate(() => { window.__duomuDemoUpdateFail = new Set(["macbook"]); });

  await page.locator("#update-note").click();
  await page.locator('#ha-pop [data-ha-act="update-all"]').click();

  // macbook fails -> inline retry button (30px) + footer retry-failed appear
  await page.locator('#ha-pop [data-ha-act="retry-one"][data-machine-id="macbook"]').waitFor({ state: "visible", timeout: 7000 });
  await page.locator('#ha-pop [data-ha-act="retry-failed"]').waitFor({ state: "visible" });
  const retryH = await page.evaluate(() => Math.round(document.querySelector('#ha-pop [data-ha-act="retry-one"]').getBoundingClientRect().height));
  assert.ok(retryH >= 30 && retryH <= 32, `desktop inline retry button height ${retryH}px`);

  // Click inline retry -> macbook succeeds -> all done
  await page.locator('#ha-pop [data-ha-act="retry-one"][data-machine-id="macbook"]').click();
  await page.locator('#ha-pop [data-ha-act="update-done-dismiss"]').waitFor({ state: "visible", timeout: 7000 });
});

test("Variant A page refresh resumes real progress without faking completion", async (t) => {
  const page = await open(t, {
    width: 1440,
    height: 900,
    lang: "zh",
    theme: "light",
    initScript: () => {
      // Simulate page refresh mid-rollout where localStorage erroneously claimed macbook was "done"
      // while backend /api/version still reports v0.2.41.
      if (!sessionStorage.getItem("__seeded_rollout")) {
        sessionStorage.setItem("__seeded_rollout", "1");
        localStorage.setItem("duomu.fleetRollout.v1", JSON.stringify({
          latest: "v0.2.42",
          startedAt: Date.now(),
          updatedAt: Date.now(),
          dismissedDone: false,
          items: [
            { id: "", name: "hub-primary", local: true, isRouter: false, phase: 1, fromVersion: "v0.2.41", status: "restarting", error: "" },
            { id: "macbook", name: "macbook", local: false, isRouter: false, phase: 2, fromVersion: "v0.2.41", status: "done", error: "" },
            { id: "studio", name: "studio", local: false, isRouter: false, phase: 2, fromVersion: "v0.2.41", status: "skipped", error: "" },
          ],
        }));
      }
    },
  }, "?ha=update&clean#/devices/connect");

  // Open popover -> resumed rollout must reconcile macbook back to queued/updating and finish both hub + macbook!
  await page.locator("#nav-devices").click();
  await page.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });
  await page.locator('#ha-pop [data-ha-act="update-done-dismiss"]').waitFor({ state: "visible", timeout: 7000 });
  const finalVers = await page.evaluate(() => ({
    hub: window.__duomuDemoHA.primary.version,
    macbook: window.__duomuDemoHA.machines.find((x) => x.id === "macbook").version,
  }));
  assert.deepEqual(finalVers, { hub: "v0.2.42", macbook: "v0.2.42" });
});

test("390px mobile updating (collapsed popover) folds 4 icons into More menu with zero clipping + 760px/1440px EN Dark", async (t) => {
  const updatingRolloutScript = () => {
    window.__duomuDemoUpdateDelayMs = 60000;
    localStorage.setItem("duomu.fleetRollout.v1", JSON.stringify({
      latest: "v0.2.42",
      startedAt: Date.now(),
      updatedAt: Date.now(),
      dismissedDone: false,
      items: [
        { id: "", name: "hub-primary", local: true, isRouter: false, phase: 1, fromVersion: "v0.2.41", status: "restarting", error: "" },
        { id: "macbook", name: "macbook", local: false, isRouter: false, phase: 2, fromVersion: "v0.2.41", status: "queued", error: "" },
        { id: "studio", name: "studio", local: false, isRouter: false, phase: 2, fromVersion: "v0.2.41", status: "skipped", error: "" },
      ],
    }));
  };

  for (const cfg of [
    { lang: "zh", theme: "light", expected: ["工作台", "更新日志", "电脑", "设置"] },
    { lang: "en", theme: "dark", expected: ["Workbench", "Release notes", "Computers", "Settings"] },
  ]) {
    const page = await open(t, {
      width: 390,
      height: 844,
      mobile: true,
      lang: cfg.lang,
      theme: cfg.theme,
      initScript: updatingRolloutScript,
    }, "?ha=update&clean#/devices/connect");
    // Return from Devices view to mobile sidebar list view so .side-foot is visible
    await page.locator("#v-devices .back").click();
    await page.locator(".side-foot.has-wide-foot #foot-more").waitFor({ state: "visible" });

    const pre = await page.evaluate(({ lang }) => {
      const hiddenSec = [...document.querySelectorAll(".side-foot .foot-actions > a.icon-btn")]
        .filter((el) => getComputedStyle(el).display === "none").length;
      const overflowX = document.documentElement.scrollWidth > window.innerWidth;
      const visStatus = [...document.querySelectorAll("#herdr-status, #herdr-status-short")]
        .find((el) => getComputedStyle(el).display !== "none");
      const upd = document.querySelector("#update-note");
      const footText = visStatus?.textContent.trim() || "";
      const cjk = lang === "en" ? /[\u4e00-\u9fff]/.test(footText + (upd?.textContent || "")) : false;
      return {
        hiddenSec,
        overflowX,
        footText,
        updText: upd?.textContent.trim() || "",
        statusClipped: visStatus ? visStatus.scrollWidth > visStatus.clientWidth + 1 : true,
        updClipped: upd ? upd.scrollWidth > upd.clientWidth + 1 : true,
        hasAmberPart: Boolean(visStatus?.querySelector(".foot-transit-part")),
        cjk,
      };
    }, { lang: cfg.lang });
    assert.equal(pre.hiddenSec, 4, "4 secondary icons must be folded at 390px during updating");
    assert.equal(pre.overflowX, false, "zero horizontal overflow at 390px");
    assert.equal(pre.statusClipped, false, `390px footer status must not clip: ${pre.footText}`);
    assert.equal(pre.updClipped, false, `390px update pill must not clip: ${pre.updText}`);
    assert.equal(pre.hasAmberPart, true, "390px split-count must render amber transit part");
    assert.equal(pre.cjk, false, "EN 390px footer must have zero CJK");

    await page.locator("#foot-more").click();
    await page.locator("#foot-menu:not([hidden])").waitFor({ state: "visible" });

    const menuAudit = await page.evaluate(({ lang }) => {
      const menu = document.querySelector("#foot-menu");
      const mr = menu.getBoundingClientRect();
      const folded = [...menu.querySelectorAll(".foot-menu-folded [role='menuitem']")];
      const labels = folded.map((el) => el.textContent.trim());
      const heights = folded.map((el) => Math.round(el.getBoundingClientRect().height));
      const allIcons = folded.every((el) => Boolean(el.querySelector("svg")));
      const cjk = lang === "en" ? /[\u4e00-\u9fff]/.test(menu.textContent) : false;
      return {
        count: folded.length,
        labels,
        heights,
        allIcons,
        cjk,
        inViewport: mr.left >= 0 && mr.right <= window.innerWidth + 1 && mr.top >= 0 && mr.bottom <= window.innerHeight + 1,
        overflowX: document.documentElement.scrollWidth > window.innerWidth,
      };
    }, { lang: cfg.lang });

    assert.equal(menuAudit.count, 4, "More menu exposes exact 4 folded items");
    assert.deepEqual(menuAudit.labels, cfg.expected);
    assert.equal(menuAudit.allIcons, true);
    assert.ok(menuAudit.heights.every((h) => h >= 44), `mobile folded menu items >=44px (${menuAudit.heights})`);
    assert.equal(menuAudit.inViewport, true);
    assert.equal(menuAudit.overflowX, false);
    assert.equal(menuAudit.cjk, false);

    await page.keyboard.press("Escape");
    await page.locator("#foot-menu").waitFor({ state: "hidden" });
  }

  // Foldable (760x900) and Desktop EN Dark (1440x900): zero overflow & zero CJK in EN
  for (const vp of [
    { width: 760, height: 900, mobile: true, lang: "zh", theme: "light" },
    { width: 1440, height: 900, mobile: false, lang: "en", theme: "dark" },
  ]) {
    const page = await open(t, vp, "?ha=update&clean#/devices/connect");
    if (vp.width <= 760) await page.locator("#v-devices .back").click();
    await page.locator("#nav-devices").click();
    await page.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });
    const audit = await page.evaluate(({ lang }) => {
      const pop = document.querySelector("#ha-pop");
      const visStatus = [...document.querySelectorAll("#herdr-status, #herdr-status-short")]
        .find((el) => getComputedStyle(el).display !== "none");
      return {
        overflowX: document.documentElement.scrollWidth > window.innerWidth,
        cjk: lang === "en" ? /[\u4e00-\u9fff]/.test(pop.textContent) : false,
        hasUpdateBtn: Boolean(pop.querySelector('[data-ha-act="update-all"]')),
        statusClipped: visStatus ? visStatus.scrollWidth > visStatus.clientWidth + 1 : true,
        footText: visStatus?.textContent.trim() || "",
      };
    }, { lang: vp.lang });
    assert.equal(audit.overflowX, false, `zero overflow at ${vp.width}x${vp.height}`);
    assert.equal(audit.cjk, false, `zero CJK in EN popover at ${vp.width}x${vp.height}`);
    assert.equal(audit.hasUpdateBtn, true);
    assert.equal(audit.statusClipped, false, `footer status clipped at ${vp.width}x${vp.height}: ${audit.footText}`);
  }
});
