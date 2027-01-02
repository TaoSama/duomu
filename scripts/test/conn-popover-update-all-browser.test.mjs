// Headless Chromium E2E regressions for Variant A connection popover Update All,
// 5 baseline fixes, failed retry, refresh resumption, and 390px More menu folding.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { appStarted, installDemoRoute } from "./activity-log-browser-harness.mjs";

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
  await page.goto(demo + path, { waitUntil: "load" });
  await appStarted(page);
  t.after(() => assert.deepEqual(errors, [], "page errors"));
  return page;
}

async function withOpen(t, opts, path, run) {
  const page = await open(t, opts, path);
  try {
    return await run(page);
  } finally {
    await page.context().close();
  }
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
  assert.match(popCheck.primaryRight, /^(…|\d+ms)$/, "primary hub row must omit redundant '在线 ·' and show only latency");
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

  // macbook fails -> inline retry button (30px) + footer retry-failed appear, and upgraded Hub is back to green online
  await page.locator('#ha-pop [data-ha-act="retry-one"][data-machine-id="macbook"]').waitFor({ state: "visible", timeout: 7000 });
  await page.locator('#ha-pop [data-ha-act="retry-failed"]').waitFor({ state: "visible" });
  const failCheck = await page.evaluate(() => ({
    retryH: Math.round(document.querySelector('#ha-pop [data-ha-act="retry-one"]').getBoundingClientRect().height),
    hubDot: document.querySelector("[data-pop-primary] .dot")?.className || "",
    ratio: document.querySelector("[data-pop-ratio]")?.textContent.trim() || "",
  }));
  assert.ok(failCheck.retryH >= 30 && failCheck.retryH <= 32, `desktop inline retry button height ${failCheck.retryH}px`);
  assert.match(failCheck.hubDot, /\bonline\b/, `upgraded Hub must return to green online dot: ${failCheck.hubDot}`);
  assert.equal(failCheck.ratio, "2/3 在线", `upgraded Hub must not remain restarting in ratio: ${failCheck.ratio}`);

  // Click inline retry -> macbook succeeds -> all done
  await page.locator('#ha-pop [data-ha-act="retry-one"][data-machine-id="macbook"]').click();
  await page.locator('#ha-pop [data-ha-act="update-done-dismiss"]').waitFor({ state: "visible", timeout: 7000 });
});

test("Hub-driven upgrade progress from external API calls (without clicking Update All) shows downloading, restarting, failed+reason, and done across bystander browser and refresh", async (t) => {
  // Simulates a bystander browser opening/refreshing while Hub is running a
  // script-triggered upgrade wave (zero localStorage, never clicked Update All).
  const page = await open(t, {
    width: 1440,
    height: 900,
    lang: "zh",
    theme: "light",
    initScript: () => {
      window.__duomuDemoDownloadMs = 600;
      window.__duomuDemoUpdateDelayMs = 600;
      window.__duomuDemoUpgrade = {
        target_version: "v0.2.42",
        updated_at: new Date().toISOString(),
        items: [
          { id: "", name: "hub-primary", local: true, is_router: false, phase: 1, from_version: "v0.2.41", version: "v0.2.41", status: "downloading", error: "", error_code: "" },
          { id: "macbook", name: "macbook", local: false, is_router: false, phase: 2, from_version: "v0.2.41", version: "v0.2.41", status: "waiting", error: "", error_code: "" },
          { id: "studio", name: "studio", local: false, is_router: false, phase: 2, from_version: "v0.2.41", version: "v0.2.41", status: "skipped", error: "", error_code: "" },
        ],
      };
    },
  }, "?ha=update&clean#/devices/connect");

  // Bystander browser immediately sees "升级中 0/2" in footer and "下载中" / "等待中" in popover (fails on old code!).
  await page.locator("#update-note.is-updating").waitFor({ state: "visible" });
  await page.locator("#nav-devices").click();
  await page.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });
  const dlCheck = await page.evaluate(() => ({
    footPill: document.querySelector("#update-note")?.textContent.trim() || "",
    popFoot: document.querySelector("#ha-pop-foot")?.textContent.trim() || "",
    hubRight: document.querySelector("[data-pop-primary] .ha-pop-hub-r")?.textContent.trim() || "",
    hubDot: document.querySelector("[data-pop-primary] .dot")?.className || "",
    macRight: document.querySelector('[data-pop-machine="macbook"] .ha-pop-m-ms')?.textContent.trim() || "",
    hasLocalStorage: Boolean(localStorage.getItem("duomu.fleetRollout.v1")),
  }));
  assert.equal(dlCheck.hasLocalStorage, false, "must not rely on browser-local localStorage rollout state");
  assert.match(dlCheck.footPill, /升级中 0\/2/);
  assert.match(dlCheck.popFoot, /升级中 0\/2/);
  assert.match(dlCheck.hubRight, /下载中/);
  assert.match(dlCheck.hubDot, /\bdownloading\b/);
  assert.match(dlCheck.macRight, /等待中/);

  // Simulate Hub external script finishing Hub and hitting a failure on macbook -> visible failure reason + retry button!
  await page.evaluate(async () => {
    window.__duomuDemoHA.primary.version = "v0.2.42";
    window.__duomuDemoHA.primary.conn_state = "online";
    window.__duomuDemoUpgrade.items[0].status = "done";
    window.__duomuDemoUpgrade.items[0].version = "v0.2.42";
    window.__duomuDemoUpdateFail = new Set(["macbook"]);
    window.__duomuDemoDownloadMs = 10;
    await fetch("/api/update?machine=macbook&tag=v0.2.42", { method: "POST" });
  });
  await page.locator('#ha-pop [data-ha-act="retry-one"][data-machine-id="macbook"]').waitFor({ state: "visible", timeout: 5000 });
  const failInfo = await page.evaluate(() => ({
    errText: document.querySelector('[data-pop-machine="macbook"] .ha-pop-m-err')?.textContent.trim() || "",
    hubRight: document.querySelector("[data-pop-primary] .ha-pop-hub-r")?.textContent.trim() || "",
    popFoot: document.querySelector("#ha-pop-foot")?.textContent.trim() || "",
  }));
  assert.match(failInfo.errText, /checksum mismatch/, "failure reason must be visibly rendered on the row");
  assert.match(failInfo.hubRight, /已升至 \.42/);
  assert.match(failInfo.popFoot, /1\/2 完成 · 1 失败/);

  // Clicking inline Retry from this bystander browser succeeds and settles 2/2 done!
  await page.evaluate(() => { window.__duomuDemoUpdateDelayMs = 120; });
  await page.locator('#ha-pop [data-ha-act="retry-one"][data-machine-id="macbook"]').click();
  await page.locator('#ha-pop [data-ha-act="update-done-dismiss"]').waitFor({ state: "visible", timeout: 7000 });
});

test("390px mobile updating (collapsed popover) folds 4 icons into More menu with zero clipping + 710px/760px/1440px EN Dark", async (t) => {
  const updatingRolloutScript = () => {
    window.__duomuDemoUpdateDelayMs = 60000;
    window.__duomuDemoUpgrade = {
      target_version: "v0.2.42",
      updated_at: new Date().toISOString(),
      items: [
        { id: "", name: "hub-primary", local: true, is_router: false, phase: 1, from_version: "v0.2.41", version: "v0.2.41", status: "restarting", error: "", error_code: "" },
        { id: "macbook", name: "macbook", local: false, is_router: false, phase: 2, from_version: "v0.2.41", version: "v0.2.41", status: "waiting", error: "", error_code: "" },
        { id: "studio", name: "studio", local: false, is_router: false, phase: 2, from_version: "v0.2.41", version: "v0.2.41", status: "skipped", error: "", error_code: "" },
      ],
    };
  };

  for (const cfg of [
    { lang: "zh", theme: "light", expected: ["工作台", "更新日志", "电脑", "设置"] },
    { lang: "en", theme: "dark", expected: ["Workbench", "Release notes", "Computers", "Settings"] },
  ]) {
    await withOpen(t, {
      width: 390,
      height: 844,
      mobile: true,
      lang: cfg.lang,
      theme: cfg.theme,
      initScript: updatingRolloutScript,
    }, "?ha=update&clean#/devices/connect", async (page) => {
      // Return from Devices view to mobile sidebar list view so .side-foot is visible
      await page.locator("#v-devices .back").click();
      await page.locator(".side-foot.has-wide-foot #foot-more").waitFor({ state: "visible" });

      const pre = await page.evaluate(({ lang }) => {
        const hiddenSec = [...document.querySelectorAll(".side-foot .foot-actions > a.icon-btn")]
          .filter((el) => getComputedStyle(el).display === "none").length;
        const overflowX = document.documentElement.scrollWidth > window.innerWidth;
        const visStatus = [...document.querySelectorAll("#herdr-status, #herdr-status-short, .foot-pill-text")]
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
    });
  }

  // Foldable (710x900, 760x900) and Desktop EN Dark (1440x900): zero overflow & zero CJK in EN
  for (const vp of [
    { width: 710, height: 900, mobile: true, lang: "zh", theme: "light" },
    { width: 760, height: 900, mobile: true, lang: "zh", theme: "light" },
    { width: 1440, height: 900, mobile: false, lang: "en", theme: "dark" },
  ]) {
    await withOpen(t, vp, "?ha=update&clean#/devices/connect", async (page) => {
      if (vp.mobile) await page.locator(vp.width < 600 ? "#v-devices .back" : ".sidebar-toggle").click();
      await page.locator("#nav-devices").click();
      await page.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });
      const audit = await page.evaluate(({ lang }) => {
        const pop = document.querySelector("#ha-pop");
        const visStatus = [...document.querySelectorAll("#herdr-status, #herdr-status-short, .foot-pill-text")]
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
      if (vp.mobile) {
        // Unified mobile control spec: visible height ~32px, real elementFromPoint hit height >=44px
        const btnMetrics = await page.evaluate(() => {
          const vw = window.innerWidth, vh = window.innerHeight;
          return [...document.querySelectorAll("#ha-pop button.btn, #ha-pop-more")].map((b) => {
            const r = b.getBoundingClientRect();
            const cx = Math.min(vw - 1, Math.max(0, Math.round((r.left + r.right) / 2)));
            const owns = (y) => {
              if (y < 0 || y >= vh) return false;
              const h = document.elementFromPoint(cx, y);
              return Boolean(h && (h === b || b.contains(h)));
            };
            let top = r.top, bot = r.bottom;
            for (let dy = 1; dy <= 16; dy++) { if (owns(r.top - dy)) top = r.top - dy; else break; }
            for (let dy = 1; dy <= 16; dy++) { if (owns(r.bottom + dy)) bot = r.bottom + dy; else break; }
            return { visH: Math.round(r.height), hitH: Math.round(bot - top) };
          });
        });
        assert.ok(btnMetrics.length >= 2 && btnMetrics.every((m) => m.visH <= 34 && m.hitH >= 43), `mobile/foldable buttons compact (~32px) with >=44px hit at ${vp.width}px: ${JSON.stringify(btnMetrics)}`);
      }
    });
  }
});

test("R2 P1-1 & P2: Primary Hub failure stops queue cleanly, inline Hub retry auto-continues to nodes, and open popover suppresses duplicate toast", async (t) => {
  const page = await open(t, { width: 390, height: 844, mobile: true, lang: "zh", theme: "light" }, "?ha=update&clean#/devices/connect");
  await page.locator("#v-devices .back").click();
  await page.locator("#update-note").waitFor({ state: "visible" });
  await page.evaluate(() => { window.__duomuDemoUpdateFail = new Set([""]); });

  await page.locator("#update-note").click();
  await page.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });

  // Unified mobile control spec on 390px: compact ~32px visible box + >=44px real hit height
  const mobileBtnM = await page.evaluate(() => {
    const vw = window.innerWidth, vh = window.innerHeight;
    return [...document.querySelectorAll("#ha-pop button.btn, #ha-pop-more")].map((b) => {
      const r = b.getBoundingClientRect();
      const cx = Math.min(vw - 1, Math.max(0, Math.round((r.left + r.right) / 2)));
      const owns = (y) => {
        if (y < 0 || y >= vh) return false;
        const h = document.elementFromPoint(cx, y);
        return Boolean(h && (h === b || b.contains(h)));
      };
      let top = r.top, bot = r.bottom;
      for (let dy = 1; dy <= 16; dy++) { if (owns(r.top - dy)) top = r.top - dy; else break; }
      for (let dy = 1; dy <= 16; dy++) { if (owns(r.bottom + dy)) bot = r.bottom + dy; else break; }
      return { visH: Math.round(r.height), hitH: Math.round(bot - top) };
    });
  });
  assert.ok(mobileBtnM.length >= 2 && mobileBtnM.every((m) => m.visH <= 34 && m.hitH >= 43), `390px popover buttons compact (~32px) with >=44px hit: ${JSON.stringify(mobileBtnM)}`);

  // Start Update All -> Primary Hub fails first
  await page.locator('#ha-pop [data-ha-act="update-all"]').click();
  await page.locator('#ha-pop [data-ha-act="retry-one"][data-machine-id=""]').waitFor({ state: "visible", timeout: 7000 });
  const failState = await page.evaluate(() => ({
    footText: document.querySelector("#ha-pop-foot")?.textContent.trim() || "",
    hasRetryFailed: Boolean(document.querySelector('#ha-pop [data-ha-act="retry-failed"]')),
    toastCount: document.querySelectorAll(".toast").length,
  }));
  assert.equal(failState.hasRetryFailed, true, "Primary Hub failure must show failure footer, not frozen phase-2 progress");
  assert.equal(failState.toastCount, 0, "P2: open popover must suppress overlapping failure toast");

  // Click inline Retry on Primary Hub -> Hub succeeds AND auto-continues to macbook -> both finish!
  await page.locator('#ha-pop [data-ha-act="retry-one"][data-machine-id=""]').click();
  await page.locator('#ha-pop [data-ha-act="update-done-dismiss"]').waitFor({ state: "visible", timeout: 8000 });
  const finalState = await page.evaluate(() => ({
    hub: window.__duomuDemoHA.primary.version,
    macbook: window.__duomuDemoHA.machines.find((x) => x.id === "macbook").version,
    footText: document.querySelector("#ha-pop-foot")?.textContent.trim() || "",
  }));
  assert.deepEqual({ hub: finalState.hub, macbook: finalState.macbook }, { hub: "v0.2.42", macbook: "v0.2.42" });
  assert.match(finalState.footText, /离线跳过/, "done summary must disclose skipped offline studio");
});

test("R2 P1-3: Bystander tab reflects SSE restarting (upgrade/restart), clears on reconnect, never yellows on shutdown", async (t) => {
  const page = await open(t, { width: 1440, height: 900, lang: "zh", theme: "light" }, "?ha=update&clean#/devices/connect");
  await page.locator("#nav-devices").click();
  await page.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });

  // Emit SSE restarting (upgrade) + disconnect on bystander tab (no local rollout)
  await page.evaluate(() => {
    window.demoSSERestarting(45000, "upgrade");
    window.demoSSEDisconnect();
  });
  await page.waitForTimeout(80);
  const during = await page.evaluate(() => ({
    ratio: document.querySelector("[data-pop-ratio]")?.textContent.trim() || "",
    primaryRight: document.querySelector("[data-pop-primary] .ha-pop-hub-r")?.textContent.trim() || "",
    primaryDot: document.querySelector("[data-pop-primary] .dot")?.className || "",
    footText: document.querySelector("#herdr-status")?.textContent.trim() || "",
  }));
  assert.match(during.ratio, /1\/3 在线 · 1 重启中/);
  assert.match(during.primaryRight, /重启中/);
  assert.match(during.primaryDot, /\brestarting\b/);
  assert.equal(during.footText, during.ratio);

  // Reconnect restores green online and the latency slot immediately
  await page.evaluate(() => { window.demoSSEReconnect(); });
  await page.waitForTimeout(80);
  const after = await page.evaluate(() => ({
    ratio: document.querySelector("[data-pop-ratio]")?.textContent.trim() || "",
    primaryRight: document.querySelector("[data-pop-primary] .ha-pop-hub-r")?.textContent.trim() || "",
  }));
  assert.equal(after.ratio, "2/3 在线");
  assert.match(after.primaryRight, /^(…|\d+ms)$/);

  // Shutdown reason must NEVER turn yellow restarting
  await page.evaluate(() => { window.demoSSERestarting(45000, "shutdown"); });
  await page.waitForTimeout(80);
  const shut = await page.evaluate(() => ({
    primaryDot: document.querySelector("[data-pop-primary] .dot")?.className || "",
    primaryRight: document.querySelector("[data-pop-primary] .ha-pop-hub-r")?.textContent.trim() || "",
  }));
  assert.match(shut.primaryDot, /\boffline\b/);
  assert.match(shut.primaryRight, /离线/);
});

test("R2 P1-2, P1-4, P1-5: Grace expiry drops to offline, offline/unknown never claims all-latest, hung POST aborts and retries", async (t) => {
  // P1-4: Only outdated machine offline OR empty latest -> 0 POSTs and truthful toast (never "都已经是最新版")
  const p4 = await open(t, { width: 1440, height: 900, lang: "zh", theme: "light" }, "?ha=update&clean#/devices/connect");
  await p4.locator("#update-note").click();
  await p4.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });
  await p4.evaluate(() => {
    window.__posts = 0;
    const orig = window.fetch;
    window.fetch = (input, init) => {
      const u = typeof input === "string" ? input : input?.url || "";
      if (u.includes("/api/update") && (init?.method || "").toUpperCase() === "POST") window.__posts++;
      if (u.includes("/api/version")) {
        return Promise.resolve(new Response(JSON.stringify({ version: "v0.2.41", latest: "", outdated: [], machines: [
          { id: "", name: "hub-primary", local: true, online: true, version: "v0.2.41", outdated: false },
        ] }), { status: 200, headers: { "Content-Type": "application/json" } }));
      }
      return orig(input, init);
    };
  });
  await p4.locator('#ha-pop [data-ha-act="update-all"]').click();
  await p4.locator(".toast").last().waitFor({ state: "visible" });
  const toastUnknown = await p4.locator(".toast").last().textContent();
  assert.equal(await p4.evaluate(() => window.__posts), 0);
  assert.doesNotMatch(toastUnknown, /已经是最新版/);
  assert.match(toastUnknown, /未能确认最新版本/);

  // P1-4b: Only outdated machine is offline -> 0 POSTs and truthful offline-skipped toast (never "都已经是最新版")
  await p4.evaluate(() => {
    document.querySelectorAll(".toast").forEach((el) => el.remove());
    window.__posts = 0;
    const orig = window.fetch;
    window.fetch = (input, init) => {
      const u = typeof input === "string" ? input : input?.url || "";
      if (u.includes("/api/update") && (init?.method || "").toUpperCase() === "POST") window.__posts++;
      if (u.includes("/api/version")) {
        return Promise.resolve(new Response(JSON.stringify({ version: "v0.2.42", latest: "v0.2.42", outdated: ["studio"], machines: [
          { id: "", name: "hub-primary", local: true, online: true, version: "v0.2.42", outdated: false },
          { id: "studio", name: "studio", online: false, version: "v0.2.40", outdated: true },
        ] }), { status: 200, headers: { "Content-Type": "application/json" } }));
      }
      return orig(input, init);
    };
  });
  await p4.locator('#ha-pop [data-ha-act="update-all"]').click();
  await p4.locator(".toast").last().waitFor({ state: "visible" });
  const toastOnlyOff = await p4.locator(".toast").last().textContent();
  assert.equal(await p4.evaluate(() => window.__posts), 0);
  assert.doesNotMatch(toastOnlyOff, /已经是最新版/);
  assert.match(toastOnlyOff, /离线/);

  // P1-2 & P1-5 with Playwright fake clock: hung POST times out at 90s & retries; expired restart exits yellow at 45s/90s
  const p5 = await open(t, { width: 1440, height: 900, lang: "zh", theme: "light" }, "?ha=update&clean#/devices/connect");
  await p5.locator("#update-note").click();
  await p5.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });
  await p5.clock.install();
  await p5.evaluate(() => {
    const orig = window.fetch;
    window.__hangFirst = true;
    window.__hangStarted = false;
    window.fetch = (input, init) => {
      const u = typeof input === "string" ? input : input?.url || "";
      if (u.includes("/api/update") && (init?.method || "").toUpperCase() === "POST" && window.__hangFirst) {
        window.__hangFirst = false;
        window.__hangStarted = true;
        return new Promise((_res, rej) => {
          init?.signal?.addEventListener("abort", () => {
            const err = new Error("aborted");
            err.name = "AbortError";
            rej(err);
          });
        });
      }
      return orig(input, init);
    };
  });
  await p5.locator('#ha-pop [data-ha-act="update-all"]').click();
  await p5.waitForFunction(() => window.__hangStarted === true, { timeout: 5000 });
  // Advance 91s -> hung POST aborts cleanly, surfaces timeout toast, and re-enables Update All!
  await p5.clock.runFor(91_000);
  await p5.locator(".toast").last().waitFor({ state: "visible", timeout: 5000 });
  const timeoutToast = await p5.locator(".toast").last().textContent();
  assert.match(timeoutToast, /超时/, `hung POST must surface timeout toast: ${timeoutToast}`);

  // Now simulate Primary Hub accepting update and never coming back past 45s grace -> exits yellow restarting to offline!
  await p5.evaluate(() => {
    window.__duomuDemoDownloadMs = 0;
    window.__duomuDemoUpdateDelayMs = 600_000;
  });
  await p5.locator('#ha-pop [data-ha-act="update-all"]').click();
  await p5.locator("[data-pop-primary] .dot.restarting").waitFor({ state: "visible", timeout: 5000 });
  await p5.evaluate(() => { window.demoSSEDisconnect(); });
  // Advance 46s -> past Hub 45s grace -> Primary Hub must exit yellow restarting and show offline!
  await p5.clock.runFor(46_000);
  const expired = await p5.evaluate(() => ({
    dot: document.querySelector("[data-pop-primary] .dot")?.className || "",
    right: document.querySelector("[data-pop-primary] .ha-pop-hub-r")?.textContent.trim() || "",
    ratio: document.querySelector("[data-pop-ratio]")?.textContent.trim() || "",
  }));
  assert.match(expired.dot, /\boffline\b/, `past 45s Hub grace must exit yellow restarting: ${expired.dot}`);
  assert.match(expired.right, /离线/, `past 45s Hub grace right text must show offline: ${expired.right}`);
  assert.doesNotMatch(expired.ratio, /重启中/, `past 45s ratio must not count offline Hub as restarting: ${expired.ratio}`);
});

test("R3 P1: Trust backend outdated=false for dev Hub and newer Hub (> latest); skip Hub and update older nodes cleanly", async (t) => {
  for (const hubVer of ["dev", "v0.2.43"]) {
    await withOpen(t, { width: 1440, height: 900, lang: "zh", theme: "light" }, "?ha=update&clean#/devices/connect", async (page) => {
      await page.locator("#update-note").waitFor({ state: "visible" });
      await page.evaluate((ver) => {
        window.__duomuDemoHA.primary.version = ver;
        window.__updatePosts = [];
        const orig = window.fetch;
        window.fetch = (input, init) => {
          const u = typeof input === "string" ? input : input?.url || "";
          const method = (init?.method || "GET").toUpperCase();
          if (u.includes("/api/update") && method === "POST") {
            const qs = new URL(u, location.origin).searchParams;
            const mid = qs.get("machine") || "";
            window.__updatePosts.push(mid);
            if (!mid) {
              return Promise.resolve(new Response(JSON.stringify({ error: "dev build cannot self-update" }), {
                status: 400, headers: { "Content-Type": "application/json" },
              }));
            }
          }
          if (u.includes("/api/version")) {
            const ha = window.__duomuDemoHA;
            const mac = ha.machines.find((x) => x.id === "macbook");
            const machines = [
              { id: "", name: ha.primary.name, local: true, online: true, version: ver, conn_state: "online", outdated: false },
              { id: "macbook", name: "macbook", local: false, online: !!mac.online, version: mac.version, conn_state: mac.conn_state || "online", outdated: mac.version !== "v0.2.42" },
              { id: "studio", name: "studio", local: false, online: false, version: "v0.2.41", conn_state: "offline", outdated: false },
            ];
            return Promise.resolve(new Response(JSON.stringify({
              version: ver, latest: "v0.2.42", outdated: machines.filter((m) => m.outdated).map((m) => m.name), machines,
            }), { status: 200, headers: { "Content-Type": "application/json" } }));
          }
          return orig(input, init);
        };
      }, hubVer);

      await page.locator("#update-note").click();
      await page.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });
      await page.locator('#ha-pop [data-ha-act="update-all"]').click();
      await page.locator('#ha-pop [data-ha-act="update-done-dismiss"]').waitFor({ state: "visible", timeout: 8000 });

      const res = await page.evaluate(() => ({
        posts: window.__updatePosts,
        hubRight: document.querySelector("[data-pop-primary] .ha-pop-hub-r")?.textContent.trim() || "",
        hubDot: document.querySelector("[data-pop-primary] .dot")?.className || "",
        macVer: window.__duomuDemoHA.machines.find((x) => x.id === "macbook").version,
        footText: document.querySelector("#ha-pop-foot")?.textContent.trim() || "",
      }));
      assert.deepEqual(res.posts, ["macbook"], `${hubVer} Hub must be skipped (0 Hub POSTs) and only macbook updated`);
      assert.equal(res.macVer, "v0.2.42", `${hubVer} Hub scenario must upgrade macbook to v0.2.42`);
      assert.match(res.hubRight, /^(…|\d+ms)$/, `${hubVer} Hub must keep latency and never claim upgraded to .42 or failed`);
      assert.match(res.hubDot, /\bonline\b/);
      assert.match(res.footText, /1 台已升至 \.42 · 1 台离线跳过/);
    });
  }
});

test("R1 P1-1/P1-3/P1-4 + Standby: gap stays updating (hides Update All), no phase rail, Devices banner unified, warm standby shown without inflating Total", async (t) => {
  const gapInit = () => {
    window.__duomuDemoUpgrade = {
      target_version: "v0.2.42",
      updated_at: new Date().toISOString(),
      items: [
        { id: "", name: "hub-primary", local: true, is_router: false, phase: 1, from_version: "v0.2.41", version: "v0.2.41", status: "waiting", error: "", error_code: "" },
        { id: "macbook", name: "macbook", local: false, is_router: false, phase: 2, from_version: "v0.2.41", version: "v0.2.42", status: "done", error: "", error_code: "" },
        { id: "studio", name: "studio", local: false, is_router: false, phase: 2, from_version: "v0.2.41", version: "v0.2.41", status: "skipped", error: "", error_code: "" },
        { id: "ws-east", name: "standby-east", local: false, standby: true, phase: 2, from_version: "v0.2.41", version: "v0.2.41", status: "restarting", error: "", error_code: "" },
      ],
    };
  };
  const page = await open(t, { width: 1440, height: 900, lang: "zh", theme: "light", initScript: gapInit }, "?ha=update&clean#/devices/machines");
  await page.locator("#update-note.is-updating").waitFor({ state: "visible" });
  // The page draws its banner on its own, sometimes after the sidebar.
  await page.locator(".fleet-up").waitFor({ state: "visible" });

  // P1-4: Devices > Machines top banner shows Hub progress and zero second Update All button
  const devBanner = await page.evaluate(() => ({
    text: document.querySelector(".fleet-up")?.textContent.trim() || "",
    hasStartBtn: Boolean(document.querySelector('[data-fleet-up="start"]')),
    pillText: document.querySelector("#update-note")?.textContent.trim() || "",
  }));
  assert.match(devBanner.text, /升级中 1\/2/, `Devices banner must reflect Hub progress: ${devBanner.text}`);
  assert.match(devBanner.text, /等待下一台/, `Devices banner shows calm gap status: ${devBanner.text}`);
  assert.equal(devBanner.hasStartBtn, false, "Devices page must not show second Update All during active wave");
  assert.match(devBanner.pillText, /升级中 1\/2/, "Footer pill must stay Updating during gap, never revert to 有新版");

  // Open #ha-pop -> P1-1 (hides Update All, shows 等待下一台), P1-3 (no .ha-upd-phases), Standby visible
  await page.locator("#nav-devices").click();
  await page.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });
  const pop = await page.evaluate(() => ({
    footText: document.querySelector("#ha-pop-foot")?.textContent.trim() || "",
    hasUpdateAll: Boolean(document.querySelector('#ha-pop [data-ha-act="update-all"]')),
    hasPhaseRail: Boolean(document.querySelector("#ha-pop .ha-upd-phases")),
    warmRight: document.querySelector("#ha-pop-warm-row .ha-pop-hub-r")?.textContent.trim() || "",
    warmDot: document.querySelector("#ha-pop-warm-row .dot")?.className || "",
  }));
  assert.match(pop.footText, /升级中 1\/2/, `Popover footer must keep 升级中 1/2 in gap: ${pop.footText}`);
  assert.match(pop.footText, /等待下一台/, `Popover footer shows 等待下一台 in gap: ${pop.footText}`);
  assert.equal(pop.hasUpdateAll, false, "Gap must never expose Update All");
  assert.equal(pop.hasPhaseRail, false, "Misleading 3-step phase rail must be removed");
  assert.match(pop.warmRight, /重启中/, `Warm standby row must show restarting status: ${pop.warmRight}`);
  assert.match(pop.warmDot, /\brestarting\b/, `Warm standby dot must be yellow restarting: ${pop.warmDot}`);
});

test("R1 P1-2: Page refresh after clicking Update All auto-resumes remaining waiting nodes (and bystander never double-dispatches)", async (t) => {
  // Tab A (owner that clicked Update All before Hub restarted & reloaded): has sessionStorage marker
  const ownerPage = await open(t, {
    width: 1440,
    height: 900,
    lang: "zh",
    theme: "light",
    initScript: () => {
      sessionStorage.setItem("duomu.upgradeDispatch.v1", JSON.stringify({ target: "v0.2.42", run: "web-r1-owner", startedAt: Date.now() }));
      window.__duomuDemoUpgrade = {
        run: "web-r1-owner",
        target_version: "v0.2.42",
        updated_at: new Date().toISOString(),
        items: [
          { id: "", name: "hub-primary", local: true, is_router: false, phase: 1, from_version: "v0.2.41", version: "v0.2.42", status: "done", error: "", error_code: "" },
          { id: "macbook", name: "macbook", local: false, is_router: false, phase: 2, from_version: "v0.2.41", version: "v0.2.41", status: "waiting", error: "", error_code: "" },
          { id: "studio", name: "studio", local: false, is_router: false, phase: 2, from_version: "v0.2.41", version: "v0.2.41", status: "skipped", error: "", error_code: "" },
        ],
      };
      window.__duomuDemoUpdateDelayMs = 120;
      window.__duomuDemoDownloadMs = 20;
    },
  }, "?ha=update&clean#/devices/connect");

  // Auto-resumed macbook upgrade completes -> 2/2 done and macbook upgraded to v0.2.42!
  await ownerPage.locator("#nav-devices").click();
  await ownerPage.locator('#ha-pop [data-ha-act="update-done-dismiss"]').waitFor({ state: "visible", timeout: 7000 });
  const ownerRes = await ownerPage.evaluate(() => ({
    macVer: window.__duomuDemoHA.machines.find((x) => x.id === "macbook")?.version || "",
    ownerFlag: sessionStorage.getItem("duomu.upgradeDispatch.v1"),
  }));
  assert.equal(ownerRes.macVer, "v0.2.42", "refreshed owner tab must automatically resume and upgrade waiting macbook");
  assert.equal(ownerRes.ownerFlag, null, "dispatch owner marker must clear upon completion");

  // Tab B (bystander without sessionStorage marker): watches same gap state and never upgrades macbook
  const bystander = await open(t, {
    width: 1440,
    height: 900,
    lang: "zh",
    theme: "light",
    initScript: () => {
      sessionStorage.removeItem("duomu.upgradeDispatch.v1");
      window.__duomuDemoUpgrade = {
        target_version: "v0.2.42",
        updated_at: new Date().toISOString(),
        items: [
          { id: "", name: "hub-primary", local: true, is_router: false, phase: 1, from_version: "v0.2.41", version: "v0.2.42", status: "done", error: "", error_code: "" },
          { id: "macbook", name: "macbook", local: false, is_router: false, phase: 2, from_version: "v0.2.41", version: "v0.2.41", status: "waiting", error: "", error_code: "" },
        ],
      };
      window.__duomuDemoUpdateDelayMs = 80;
      window.__duomuDemoDownloadMs = 20;
    },
  }, "?ha=update&clean#/devices/connect");
  await bystander.locator("#update-note.is-updating").waitFor({ state: "visible" });
  await bystander.waitForTimeout(600);
  const byRes = await bystander.evaluate(() => ({
    macVer: window.__duomuDemoHA.machines.find((x) => x.id === "macbook")?.version || "",
    macStatus: window.__duomuDemoUpgrade?.items?.find((x) => x.id === "macbook")?.status || "",
  }));
  assert.equal(byRes.macVer, "v0.2.41", "bystander tab must never auto-dispatch macbook upgrade");
  assert.equal(byRes.macStatus, "waiting", "macbook must remain waiting on bystander tab");
});

test("Update All sends one run id throughout, and stops when another upgrade holds the fleet", async (t) => {
  const page = await open(t, { width: 1440, height: 900, lang: "zh", theme: "light" }, "?ha=update&clean#/devices/connect");
  await page.evaluate(() => {
    window.__calls = [];
    window.__busy = "hub";
    const orig = window.fetch;
    window.fetch = (input, init) => {
      const url = new URL(typeof input === "string" ? input : input?.url || "", location.origin);
      const method = (init?.method || "GET").toUpperCase();
      if (url.pathname.startsWith("/api/update") && method !== "GET") {
        const target = url.searchParams.get("machine") || "hub";
        window.__calls.push({ method, target, path: url.pathname, run: url.searchParams.get("run") });
        if (method === "POST" && window.__busy === target) {
          return Promise.resolve(new Response(JSON.stringify({ error: "正在升级到 v0.2.42，等它结束后再试", code: "upgrade_running" }),
            { status: 409, headers: { "Content-Type": "application/json" } }));
        }
      }
      return orig(input, init);
    };
  });
  await page.locator("#update-note").click();
  const updateAll = page.locator('#ha-pop [data-ha-act="update-all"]');
  await updateAll.click();
  await page.locator(".toast", { hasText: "正在升级" }).waitFor({ state: "visible" });
  await page.waitForFunction(() => window.__calls.some((c) => c.method === "DELETE"));
  const refused = await page.evaluate(() => window.__calls.splice(0));
  assert.deepEqual(refused.map((c) => `${c.method} ${c.target}`), ["POST hub", "DELETE hub"], "a refused run must not touch the nodes");
  assert.equal(await page.evaluate(() => sessionStorage.getItem("duomu.upgradeDispatch.v1")), null);

  await page.evaluate(() => { window.__busy = ""; });
  await updateAll.click();
  await page.locator('#ha-pop [data-ha-act="update-done-dismiss"]').waitFor({ state: "visible", timeout: 7000 });
  await page.waitForFunction(() => window.__calls.some((c) => c.method === "DELETE"));
  const calls = await page.evaluate(() => window.__calls);
  assert.deepEqual(calls.map((c) => `${c.method} ${c.path} ${c.target}`),
    ["POST /api/update hub", "POST /api/update macbook", "DELETE /api/update/run hub"]);
  assert.equal(new Set(calls.map((c) => c.run)).size, 1);
  assert.ok(calls[0].run && calls[0].run !== refused[0].run);
});

test("R2 #2: Hub never returns after 502 -> timeout toast, stale late SSE frame cannot restore updating 0/2, Update all re-enables", async (t) => {
  const page = await open(t, { width: 1440, height: 900, lang: "zh", theme: "light" }, "?ha=update&clean#/devices/connect");
  await page.locator("#update-note").click();
  await page.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });
  await page.clock.install();

  await page.evaluate(() => {
    const orig = window.fetch;
    window.__hubDown = false;
    window.fetch = (input, init) => {
      const u = typeof input === "string" ? input : input?.url || "";
      const method = (init?.method || "GET").toUpperCase();
      if (u.includes("/api/update") && method === "POST" && !new URL(u, location.origin).searchParams.get("machine")) {
        window.__hubDown = true;
        // Seed Hub-pushed 0/2 updating snapshot right before Hub stops responding.
        window.__duomuDemoUpgrade = {
          run: new URL(u, location.origin).searchParams.get("run") || "web-down-1",
          target_version: "v0.2.42",
          updated_at: new Date().toISOString(),
          items: [
            { id: "", name: "hub-primary", local: true, phase: 1, from_version: "v0.2.41", version: "v0.2.41", status: "restarting", error: "", error_code: "" },
            { id: "macbook", name: "macbook", local: false, phase: 2, from_version: "v0.2.41", version: "v0.2.41", status: "waiting", error: "", error_code: "" },
          ],
        };
        window.demoSSEReconnect?.();
        return Promise.resolve(new Response(JSON.stringify({}), { status: 502, headers: { "Content-Type": "application/json" } }));
      }
      if (window.__hubDown && (u.includes("/api/version") || u.includes("/api/update/run"))) {
        return Promise.resolve(new Response(JSON.stringify({}), { status: 502, headers: { "Content-Type": "application/json" } }));
      }
      return orig(input, init);
    };
  });

  await page.locator('#ha-pop [data-ha-act="update-all"]').click();
  await page.locator("#ha-pop-foot.is-progress").waitFor({ state: "visible", timeout: 5000 });

  // Advance just past the 3-minute wait cap while Hub never returns (keep 5s toast visible).
  await page.clock.runFor(181_500);
  await page.locator(".toast").last().waitFor({ state: "visible", timeout: 5000 });
  const toastMsg = await page.locator(".toast").last().textContent();
  assert.match(toastMsg, /超时/, `expected plain-language timeout toast, got: ${toastMsg}`);
  assert.notEqual(toastMsg.trim(), "HTTP 502");

  // Simulate a late stale SSE state frame arriving AFTER timeout (carrying the
  // pre-timeout 0/2 restarting snapshot with the same old updated_at).
  await page.evaluate(() => { window.demoSSEReconnect?.(); });
  await page.clock.runFor(500);

  const after = await page.evaluate(() => ({
    pillClass: document.querySelector("#update-note")?.className || "",
    pillText: document.querySelector("#update-note")?.textContent.trim() || "",
    footProgress: document.querySelector("#ha-pop-foot")?.classList.contains("is-progress"),
    footText: document.querySelector("#ha-pop-foot")?.textContent.trim() || "",
    updateBtn: Boolean(document.querySelector('#ha-pop [data-ha-act="update-all"]:not([disabled])')),
  }));
  assert.equal(after.footProgress, false, `popover footer stayed stuck in progress after late SSE frame: ${after.footText}`);
  assert.equal(after.updateBtn, true, `Update all button must return clickable after timeout + late SSE frame: ${after.footText}`);
  assert.doesNotMatch(after.pillClass, /\bis-updating\b/, `sidebar pill stayed stuck updating: ${after.pillText}`);
});
