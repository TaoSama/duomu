// Regression test: mobile 5-tab #update-bar must participate in normal document
// flow above #app across all 5 tabs (Today, Tasks, Chat, Inbox, More) in ZH & EN,
// never stretching or occluding any clickable control (including Today Search and
// Inbox Read all), keeping list top/bottom reachable, leaving zero whitespace when
// dismissed, and leaving Foldable (760px) and Desktop (1440px) untouched.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { appStarted, installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);
const DEMO_ORIGIN = "http://collie-test.local/";

let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const { chromium } = require(playwright);
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await chromium.launch(options);
});
after(async () => { await browser?.close(); });

async function openApp(t, { width, height, mobile = false, lang = "zh", theme = "light" }, route = "?clean#/duomu") {
  const ctx = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
    hasTouch: mobile,
    isMobile: mobile,
    locale: lang === "en" ? "en-US" : "zh-CN",
    colorScheme: theme,
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  t.after(() => ctx.close());
  await ctx.route("**/*", (r) => r.abort());
  await installDemoRoute(ctx);
  await ctx.addInitScript(({ th, lg }) => {
    localStorage.setItem("duomu.theme", JSON.stringify(th));
    localStorage.removeItem("duomu.skin");
    localStorage.setItem("duomu.lang", JSON.stringify(lg));
  }, { th: theme, lg: lang });
  const page = await ctx.newPage();
  const errors = [];
  page.on("pageerror", (err) => errors.push(err.message));
  t.after(() => assert.deepEqual(errors, [], `zero pageerrors at ${width}x${height} ${route}`));
  await page.goto(DEMO_ORIGIN + route, { waitUntil: "networkidle" });
  await appStarted(page);
  return page;
}

async function showRealUpdateBar(page) {
  await page.evaluate(() => {
    if (document.getElementById("update-bar")) return;
    const bar = document.createElement("button");
    bar.id = "update-bar";
    bar.type = "button";
    // Use the exact production i18n text (wraps to 2 lines in EN at 390px).
    bar.textContent = globalThis.DuomuI18n?.t("common.updateAvailableBar") ?? "Duomu 有新版本，点这里刷新";
    document.body.append(bar);
    document.body.classList.add("has-update");
  });
  await page.waitForTimeout(100);
}

const FIVE_TABS = [
  { id: "today", sel: '#mob-tabbar [data-mob-tab="today"]', view: "#v-wb" },
  { id: "tasks", sel: '#mob-tabbar [data-mob-tab="tasks"]', view: "#v-tasks" },
  { id: "chat", sel: '#mob-tabbar [data-mob-tab="chat"]', view: "#v-duomu" },
  { id: "inbox", sel: '#mob-tabbar [data-mob-tab="inbox"]', view: "#v-auto" },
  { id: "more", sel: '#mob-tabbar [data-mob-tab="more"]', view: "#v-more" },
];

test("390px 5-tab in-flow #update-bar (ZH & EN): zero control occlusion across all 5 tabs, top/bottom reachable, zero leftover gap on removal", async (t) => {
  for (const cfg of [
    { lang: "zh", theme: "light" },
    { lang: "en", theme: "dark" },
  ]) {
    const page = await openApp(t, { width: 390, height: 844, mobile: true, ...cfg }, "?clean#/duomu");
    await showRealUpdateBar(page);

    for (const tab of FIVE_TABS) {
      await page.locator(tab.sel).click();
      await page.waitForTimeout(140);

      const audit = await page.evaluate(({ viewSel }) => {
        const rect = (el) => {
          if (!el) return null;
          const b = el.getBoundingClientRect();
          return { top: Math.round(b.top), bottom: Math.round(b.bottom), left: Math.round(b.left), right: Math.round(b.right), height: Math.round(b.height), width: Math.round(b.width) };
        };
        const bar = document.getElementById("update-bar");
        const main = document.querySelector("#app > .main");
        const tabbar = document.getElementById("mob-tabbar");
        const view = document.querySelector(viewSel);
        const barR = rect(bar);
        const mainR = rect(main);
        const tabR = rect(tabbar);
        const occluded = [];
        const controls = view ? [...view.querySelectorAll("button, a[href], input, textarea, [role='tab'], [role='button']")] : [];
        for (const el of controls) {
          const b = el.getBoundingClientRect();
          if (b.width < 8 || b.height < 8) continue;
          // Respect ancestor overflow clipping (ignore items scrolled out of their scrollport)
          let clipTop = 0, clipBottom = window.innerHeight, clipLeft = 0, clipRight = window.innerWidth;
          for (let p = el.parentElement; p && p !== document.body; p = p.parentElement) {
            const ov = getComputedStyle(p);
            if (ov.overflowY !== "visible" || ov.overflowX !== "visible") {
              const pr = p.getBoundingClientRect();
              clipTop = Math.max(clipTop, pr.top);
              clipBottom = Math.min(clipBottom, pr.bottom);
              clipLeft = Math.max(clipLeft, pr.left);
              clipRight = Math.min(clipRight, pr.right);
            }
          }
          const visTop = Math.max(b.top, clipTop), visBottom = Math.min(b.bottom, clipBottom);
          const visLeft = Math.max(b.left, clipLeft), visRight = Math.min(b.right, clipRight);
          if (visBottom - visTop < 4 || visRight - visLeft < 4) continue;
          const cx = Math.round((visLeft + visRight) / 2);
          const cy = Math.round((visTop + visBottom) / 2);
          const hit = document.elementFromPoint(cx, cy);
          if (hit && hit.closest("#update-bar")) {
            occluded.push({ tag: el.tagName, cls: el.className, text: (el.textContent || "").trim().slice(0, 30), top: Math.round(b.top), bottom: Math.round(b.bottom) });
          }
        }
        // Verify primary scrollable area fits between bar.bottom and tabbar.top and can scroll to both top & bottom
        const scrollers = view ? [...view.querySelectorAll("*")].filter((el) => {
          const cs = getComputedStyle(el);
          const b = el.getBoundingClientRect();
          return (cs.overflowY === "auto" || cs.overflowY === "scroll") && b.height > 100 && b.width > 150;
        }) : [];
        const scroller = scrollers[0] || view;
        let topReachable = true;
        let bottomReachable = true;
        if (scroller) {
          const sr = scroller.getBoundingClientRect();
          topReachable = sr.top >= (barR?.bottom || 0) - 1;
          bottomReachable = sr.bottom <= (tabR?.top || window.innerHeight) + 2;
          if (scroller.scrollHeight > scroller.clientHeight + 4) {
            scroller.scrollTop = scroller.scrollHeight;
            const maxReach = Math.abs(scroller.scrollTop + scroller.clientHeight - scroller.scrollHeight) <= 3;
            scroller.scrollTop = 0;
            bottomReachable = bottomReachable && maxReach;
          }
        }
        const chatHeadMarginBottom = viewSel === "#v-duomu"
          ? parseFloat(getComputedStyle(document.querySelector("#v-duomu > .d-head")).marginBottom || "0")
          : 0;
        return {
          bar: barR,
          main: mainR,
          tabbar: tabR,
          occluded,
          topReachable,
          bottomReachable,
          chatHeadMarginBottom,
          overflowX: document.documentElement.scrollWidth > window.innerWidth,
        };
      }, { viewSel: tab.view });

      assert.ok(audit.bar && audit.bar.height >= 44 && audit.bar.height <= 80, `${cfg.lang}/${tab.id}: update-bar height ${audit.bar?.height}px`);
      assert.equal(audit.bar.top, 0, `${cfg.lang}/${tab.id}: update-bar starts at y=0`);
      assert.ok(audit.main && Math.abs(audit.main.top - audit.bar.bottom) <= 1, `${cfg.lang}/${tab.id}: .main (${audit.main?.top}) pushed cleanly below update-bar (${audit.bar.bottom})`);
      assert.ok(audit.tabbar && audit.tabbar.bottom <= 845, `${cfg.lang}/${tab.id}: #mob-tabbar stays inside 844px viewport (${audit.tabbar?.bottom})`);
      assert.deepEqual(audit.occluded, [], `${cfg.lang}/${tab.id}: zero clickable controls occluded by #update-bar`);
      assert.equal(audit.topReachable, true, `${cfg.lang}/${tab.id}: list top clears #update-bar`);
      assert.equal(audit.bottomReachable, true, `${cfg.lang}/${tab.id}: list bottom clears #mob-tabbar and reaches last item`);
      assert.equal(audit.overflowX, false, `${cfg.lang}/${tab.id}: zero horizontal overflow`);
      if (tab.id === "chat") {
        assert.equal(audit.chatHeadMarginBottom, 0, `${cfg.lang}/chat: no double header margin-bottom under in-flow bar`);
      }

      // Real Playwright click verification on Today search & Inbox Read-all (previously intercepted!)
      if (tab.id === "today") {
        const searchBtn = page.locator("#v-wb button[data-wb-switch]:visible, #v-wb .wb-today-head button:visible").first();
        assert.equal(await searchBtn.count(), 1, `${cfg.lang}/today: visible search button must exist`);
        await searchBtn.click({ trial: true });
      }
      if (tab.id === "inbox") {
        const readAll = page.locator('#v-auto [data-inbox-read-all]:visible, #v-auto button:visible:has-text("全部已读"), #v-auto button:visible:has-text("Read all")').first();
        assert.equal(await readAll.count(), 1, `${cfg.lang}/inbox: Read all button must exist`);
        await readAll.click({ trial: true });
        const searchInput = page.locator('#v-auto input[type="search"]:visible, #v-auto .inbox-search input:visible').first();
        if (await searchInput.count()) {
          await searchInput.click({ trial: true });
        }
      }
    }

    // Removing #update-bar must immediately eliminate all reserved space (.main snaps back to y=0, paddingTop=0)
    await page.evaluate(() => {
      document.getElementById("update-bar")?.remove();
      document.body.classList.remove("has-update");
    });
    await page.waitForTimeout(100);
    const afterRemove = await page.evaluate(() => {
      const m = document.querySelector("#app > .main").getBoundingClientRect();
      const padTop = parseFloat(getComputedStyle(document.getElementById("app")).paddingTop || "0");
      return { mainTop: Math.round(m.top), padTop: Math.round(padTop) };
    });
    assert.deepEqual(afterRemove, { mainTop: 0, padTop: 0 }, `${cfg.lang}: removing #update-bar leaves zero residual whitespace`);
  }

  // Multi-line wrapped text on 344px cover screen: dynamic --update-bar-h adapts without hardcoded height
  const narrow = await openApp(t, { width: 344, height: 740, mobile: true, lang: "en", theme: "dark" }, "?clean#/auto/inbox");
  await showRealUpdateBar(narrow);
  await narrow.evaluate(() => {
    const bar = document.getElementById("update-bar");
    bar.textContent = "A new version of Duomu is available with fixes. Tap here to reload now";
  });
  await narrow.waitForTimeout(100);
  const narrowAudit = await narrow.evaluate(() => {
    const b = document.getElementById("update-bar").getBoundingClientRect();
    const m = document.querySelector("#app > .main").getBoundingClientRect();
    return { barH: Math.round(b.height), barBottom: Math.round(b.bottom), mainTop: Math.round(m.top) };
  });
  assert.ok(narrowAudit.barH > 44 && narrowAudit.barH <= 96, `344px multi-line bar height adapts dynamically (${narrowAudit.barH}px)`);
  assert.ok(Math.abs(narrowAudit.mainTop - narrowAudit.barBottom) <= 1, `344px .main (${narrowAudit.mainTop}) clears multi-line bar (${narrowAudit.barBottom})`);
});

test("Short landscape (568x390) with/without #update-bar preserves all header/composer entries, >=44px touch hit heights, 210px keyboard send, and nav restore", async (t) => {
  for (const withBar of [false, true]) {
    for (const cfg of [
      { name: `568x390-en-light-${withBar ? "on" : "off"}`, width: 568, height: 390, mobile: true, lang: "en", theme: "light" },
      { name: `568x390-zh-dark-${withBar ? "on" : "off"}`, width: 568, height: 390, mobile: true, lang: "zh", theme: "dark" },
    ]) {
      const page = await openApp(t, { width: 390, height: 844, mobile: cfg.mobile, lang: cfg.lang, theme: cfg.theme }, "?clean#/duomu");
      await page.locator("#duomu-hdr-slots .hs-trigger").waitFor({ state: "visible", timeout: 5000 });
      if (withBar) await showRealUpdateBar(page);
      await page.setViewportSize({ width: cfg.width, height: cfg.height });
      await page.waitForTimeout(160);

      const pre = await page.evaluate(({ expectBar }) => {
        const apply = document.getElementById("router-apply");
        if (apply) { apply.hidden = false; apply.disabled = false; }
        const rect = (el) => {
          if (!el) return null;
          const b = el.getBoundingClientRect();
          return { top: Math.round(b.top), bottom: Math.round(b.bottom), left: Math.round(b.left), right: Math.round(b.right), height: Math.round(b.height), width: Math.round(b.width) };
        };
        // Pixel-by-pixel vertical hit height along center column using elementFromPoint
        // (includes transparent ::before/::after hit expansion outside the visible box)
        const hitHeight = (el) => {
          if (!el) return 0;
          const b = el.getBoundingClientRect();
          if (b.width < 4 || b.height < 4) return 0;
          const cx = Math.min(window.innerWidth - 1, Math.max(0, Math.round((b.left + b.right) / 2)));
          const y0 = Math.max(0, Math.floor(b.top) - 10);
          const y1 = Math.min(window.innerHeight - 1, Math.ceil(b.bottom) + 10);
          let hits = 0;
          for (let y = y0; y < y1; y++) {
            const h = document.elementFromPoint(cx, y);
            if (h && (h === el || el.contains(h) || h.contains(el))) hits++;
          }
          return hits;
        };
        const bar = document.getElementById("update-bar");
        const hdrTrigger = document.querySelector("#duomu-hdr-slots .hs-trigger");
        const dMeta = document.querySelector("#v-duomu .d-meta");
        const routerApply = document.getElementById("router-apply");
        const promptBtns = [...document.querySelectorAll("#super-composer .prompt-buttons-dock [data-prompt-button]")];
        const ptxChip = document.querySelector("#ptx-bar .ptx-chip");
        const pendingMain = document.querySelector("#pending-wrap .pending-main");
        const pendingClear = document.querySelector("#pending-wrap .pending-clear-all");
        const input = document.getElementById("super-input");
        const send = document.querySelector("#super-composer .send");
        const tabs = document.getElementById("mob-tabbar");
        const tabBtns = [...document.querySelectorAll("#mob-tabbar .mob-tab")];
        const inR = rect(input);
        const hitAtCenter = inR
          ? document.elementFromPoint(Math.round((inR.left + inR.right) / 2), Math.round((inR.top + inR.bottom) / 2))
          : null;
        return {
          bar: expectBar ? rect(bar) : null,
          barHitH: expectBar ? hitHeight(bar) : 0,
          hdrTrigger: rect(hdrTrigger),
          hdrTriggerHitH: hitHeight(hdrTrigger),
          dMeta: rect(dMeta),
          routerApply: rect(routerApply),
          promptCount: promptBtns.length,
          promptHitHs: promptBtns.map(hitHeight),
          ptxChipHitH: hitHeight(ptxChip),
          pendingMainHitH: hitHeight(pendingMain),
          pendingClearHitH: hitHeight(pendingClear),
          input: inR,
          inputHitH: hitHeight(input),
          send: rect(send),
          sendHitH: hitHeight(send),
          tabs: rect(tabs),
          tabHitHs: tabBtns.map(hitHeight),
          hitTag: hitAtCenter?.tagName || "",
          hitId: hitAtCenter?.id || "",
          overflowX: document.documentElement.scrollWidth > window.innerWidth,
        };
      }, { expectBar: withBar });

      if (withBar) {
        assert.ok(pre.bar && pre.bar.top === 0 && pre.barHitH >= 44, `${cfg.name}: #update-bar visible at y=0 with >=44px hit height (got ${pre.barHitH}px)`);
      }
      assert.ok(pre.hdrTrigger && pre.hdrTrigger.height >= 30 && pre.hdrTriggerHitH >= 44, `${cfg.name}: .hdr-slots trigger visible & >=44px hit height (got box=${pre.hdrTrigger?.height}px, hit=${pre.hdrTriggerHitH}px)`);
      assert.ok(pre.dMeta && pre.dMeta.height > 0, `${cfg.name}: .d-meta visible`);
      assert.ok(pre.routerApply && pre.routerApply.width > 0 && pre.routerApply.height > 0, `${cfg.name}: #router-apply ("Restart to apply") visible`);
      assert.ok(pre.promptCount >= 3 && pre.promptHitHs.every((h) => h >= 44), `${cfg.name}: .prompt-buttons-dock buttons visible & >=44px hit height (${pre.promptHitHs})`);
      assert.ok(pre.ptxChipHitH >= 44, `${cfg.name}: #ptx-bar chip >=44px hit height (got ${pre.ptxChipHitH}px)`);
      assert.ok(pre.pendingMainHitH >= 44, `${cfg.name}: #pending-wrap main >=44px hit height (got ${pre.pendingMainHitH}px)`);
      assert.ok(pre.pendingClearHitH >= 44, `${cfg.name}: #pending-wrap clear-all >=44px hit height (got ${pre.pendingClearHitH}px)`);
      const minTop = withBar ? pre.bar.bottom : 0;
      assert.ok(pre.tabs && pre.tabs.left <= 1 && Math.abs(pre.tabs.top - minTop) <= 1 && pre.tabHitHs.length === 5 && pre.tabHitHs.every((h) => h >= 44), `${cfg.name}: 5 rail tabs visible & >=44px hit height (${pre.tabHitHs})`);
      assert.ok(pre.input && pre.input.top >= minTop && pre.input.bottom <= cfg.height + 1 && pre.input.left >= pre.tabs.right - 1 && pre.inputHitH >= 44, `${cfg.name}: #super-input (${pre.input?.top}..${pre.input?.bottom}, hit=${pre.inputHitH}px) sits cleanly beside #mob-tabbar (${pre.tabs?.right})`);
      assert.ok(pre.send && pre.send.bottom <= cfg.height + 1 && pre.send.left >= pre.tabs.right - 1 && pre.sendHitH >= 44, `${cfg.name}: send button (${pre.send?.top}..${pre.send?.bottom}, hit=${pre.sendHitH}px) sits beside #mob-tabbar (${pre.tabs?.right})`);
      assert.equal(pre.hitId, "super-input", `${cfg.name}: center of #super-input hits TEXTAREA#super-input, got ${pre.hitTag}#${pre.hitId}`);
      assert.equal(pre.overflowX, false, `${cfg.name}: zero horizontal overflow`);

      // Real clicks on previously hidden entries:
      // 1. .hdr-slots trigger opens subscription/usage drawer
      await page.locator("#duomu-hdr-slots .hs-trigger").click({ timeout: 3000 });
      await page.locator("#duomu-hdr-slots .hs-panel").waitFor({ state: "visible", timeout: 3000 });
      await page.keyboard.press("Escape");
      await page.waitForTimeout(80);

      // 2. #router-apply ("Restart to apply") opens confirmation dialog
      await page.evaluate(() => {
        const apply = document.getElementById("router-apply");
        if (apply) { apply.hidden = false; apply.disabled = false; }
      });
      await page.locator("#router-apply").click({ timeout: 3000 });
      await page.waitForFunction(() => document.getElementById("ask")?.open === true, null, { timeout: 3000 });
      await page.keyboard.press("Escape");
      await page.waitForTimeout(80);

      // 3. .prompt-buttons-dock buttons are directly clickable (trial-click all 3)
      const pBtns = page.locator("#super-composer .prompt-buttons-dock [data-prompt-button]");
      for (let i = 0; i < 3; i++) await pBtns.nth(i).click({ trial: true, timeout: 3000 });

      // 4. Real click on #super-input focuses textarea; simulate 210px remaining keyboard height and verify send button stays actionable, then dismiss keyboard and verify 5-tab bar restores
      await page.locator("#super-input").click({ timeout: 3000 });
      assert.equal(await page.evaluate(() => document.activeElement?.id || ""), "super-input", `${cfg.name}: clicking #super-input focuses textarea`);
      await page.locator("#super-input").fill("landscape check");
      await page.setViewportSize({ width: cfg.width, height: 210 });
      await page.waitForFunction(() => document.documentElement.classList.contains("kb-open"), null, { timeout: 3000 });
      await page.waitForTimeout(100);
      const kbBox = await page.evaluate(() => {
        const s = document.querySelector("#super-composer .send")?.getBoundingClientRect();
        const i = document.getElementById("super-input")?.getBoundingClientRect();
        return { sendBottom: s ? Math.round(s.bottom) : 999, inputTop: i ? Math.round(i.top) : -1, tabVis: !document.getElementById("mob-tabbar")?.offsetParent };
      });
      assert.ok(kbBox.sendBottom <= 211, `${cfg.name}: send button (${kbBox.sendBottom}) fits inside 210px keyboard viewport`);
      await page.locator("#super-composer .send").click({ timeout: 3000 });

      await page.evaluate(() => document.activeElement?.blur());
      await page.setViewportSize({ width: cfg.width, height: cfg.height });
      await page.waitForFunction(() => !document.documentElement.classList.contains("kb-open"), null, { timeout: 3000 });
      await page.locator("#mob-tabbar").waitFor({ state: "visible", timeout: 3000 });
    }
  }
});

test("Devices secondary tabs (#/devices/machines & #/devices/connect), subpages, open session drawer, and 844x390 landscape keep #update-bar compact and non-occluding", async (t) => {
  // Regression for v2026.1229.13/.14 where top:64px + bottom:64px stretched #update-bar to ~716px on #/devices/*.
  for (const route of ["?clean#/devices/machines", "?clean#/devices/connect", "?clean#/auto/timers", "?clean#/auto/settings"]) {
    const page = await openApp(t, { width: 390, height: 844, mobile: true, lang: "zh", theme: "light" }, route);
    await showRealUpdateBar(page);
    const m = await page.evaluate(() => {
      const b = document.getElementById("update-bar")?.getBoundingClientRect();
      const t = document.getElementById("mob-tabbar")?.getBoundingClientRect();
      const h = document.querySelector("#app > .main > .view:not([hidden]) > .d-head")?.getBoundingClientRect();
      return {
        barTop: b ? Math.round(b.top) : -1,
        barBottom: b ? Math.round(b.bottom) : -1,
        barH: b ? Math.round(b.height) : -1,
        tabTop: t ? Math.round(t.top) : -1,
        headTop: h ? Math.round(h.top) : -1,
        overflowX: document.documentElement.scrollWidth > window.innerWidth,
      };
    });
    assert.ok(m.barH >= 44 && m.barH <= 80, `${route}: #update-bar height stays compact (got ${m.barH}px; old .13/.14 stretched to 716px)`);
    assert.equal(m.barTop, 0, `${route}: #update-bar pinned at y=0`);
    assert.ok(m.barBottom < m.tabTop, `${route}: #update-bar (${m.barBottom}) never reaches #mob-tabbar (${m.tabTop})`);
    assert.ok(m.headTop >= m.barBottom - 1, `${route}: view header (${m.headTop}) clears #update-bar (${m.barBottom})`);
    assert.equal(m.overflowX, false, `${route}: zero horizontal overflow`);
  }

  // Open session drawer on 390x844 must sit below #update-bar so #mob-drawer-close remains clickable
  const drawerPage = await openApp(t, { width: 390, height: 844, mobile: true, lang: "zh", theme: "light" }, "?clean#/duomu");
  await showRealUpdateBar(drawerPage);
  await drawerPage.locator("#v-duomu > .d-head > .back:visible").click({ timeout: 3000 });
  await drawerPage.locator("#mob-drawer-close").waitFor({ state: "visible", timeout: 3000 });
  const drawerBox = await drawerPage.evaluate(() => {
    const b = document.getElementById("update-bar")?.getBoundingClientRect();
    const c = document.getElementById("mob-drawer-close")?.getBoundingClientRect();
    return { barH: b ? Math.round(b.height) : -1, barBottom: b ? Math.round(b.bottom) : -1, closeTop: c ? Math.round(c.top) : -1 };
  });
  assert.ok(drawerBox.barH >= 44 && drawerBox.barH <= 80, `drawer open: #update-bar height ${drawerBox.barH}px`);
  assert.ok(drawerBox.closeTop >= drawerBox.barBottom - 1, `drawer close (${drawerBox.closeTop}) clears #update-bar (${drawerBox.barBottom})`);
  await drawerPage.locator("#mob-drawer-close").click({ timeout: 3000 });

  // Wide phone landscape (844x390 coarse) stays compact floating pill without stretching
  const wide = await openApp(t, { width: 844, height: 390, mobile: true, lang: "zh", theme: "light" }, "?clean#/devices/machines");
  await showRealUpdateBar(wide);
  const wideH = await wide.evaluate(() => Math.round(document.getElementById("update-bar")?.getBoundingClientRect()?.height || -1));
  assert.ok(wideH >= 28 && wideH <= 64, `844x390 landscape #update-bar height stays compact (${wideH}px)`);
});

test("Foldable (760x900) and Desktop (1440x900) #update-bar stay floating, compact, and unaffected", async (t) => {
  for (const vp of [
    { name: "foldable-760", width: 760, height: 900, mobile: true, lang: "zh", theme: "light" },
    { name: "desktop-1440", width: 1440, height: 900, mobile: false, lang: "en", theme: "dark" },
  ]) {
    const page = await openApp(t, vp, "?clean#/duomu");
    await showRealUpdateBar(page);
    const box = await page.evaluate(() => {
      const bar = document.getElementById("update-bar");
      const b = bar?.getBoundingClientRect();
      const comp = document.getElementById("super-composer")?.getBoundingClientRect();
      return {
        position: bar ? getComputedStyle(bar).position : "",
        top: b ? Math.round(b.top) : -1,
        bottom: b ? Math.round(b.bottom) : -1,
        height: b ? Math.round(b.height) : -1,
        compTop: comp ? Math.round(comp.top) : -1,
        overflowX: document.documentElement.scrollWidth > window.innerWidth,
      };
    });
    assert.equal(box.position, "fixed", `${vp.name}: remains floating fixed pill`);
    assert.ok(box.height >= 28 && box.height <= 64, `${vp.name} update-bar height ${box.height}px`);
    assert.ok(box.top >= 0 && box.top <= 160, `${vp.name} update-bar stays top-anchored (top=${box.top})`);
    assert.ok(box.bottom <= box.compTop, `${vp.name} update-bar (${box.bottom}) must not touch composer (${box.compTop})`);
    assert.equal(box.overflowX, false, `${vp.name} zero horizontal overflow`);
  }
});
