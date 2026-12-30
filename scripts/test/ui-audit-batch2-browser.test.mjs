// Headless Chromium browser regressions for UI Audit Batch 2 (rail, items 1/2/6/7/10/11 + R1 P1/P2 fixes).
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const ORIGIN = "http://collie-test.local";
const UA = {
  ios: "Mozilla/5.0 (iPhone; CPU iPhone OS 18_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.5 Mobile/15E148 Safari/604.1",
  android: "Mozilla/5.0 (Linux; Android 15; SM-S921B) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Mobile Safari/537.36",
};

let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const { chromium } = createRequire(import.meta.url)(playwright);
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await chromium.launch(options);
});
after(async () => { await browser?.close(); });

async function withDemo({ width = 800, height = 360, os = "android", dpr = 1, safe = null, lang = "zh", theme = "light", hash = "#/collie" } = {}, run) {
  const mobile = Boolean(os);
  const context = await browser.newContext({
    viewport: { width, height }, deviceScaleFactor: dpr, isMobile: mobile, hasTouch: mobile,
    ...(os ? { userAgent: UA[os] } : {}), locale: lang === "en" ? "en-US" : "zh-CN",
    colorScheme: theme, reducedMotion: "reduce", serviceWorkers: "block",
  });
  const errors = [];
  try {
    await context.route("**/*", (route) => route.abort());
    await installDemoRoute(context);
    await context.route(`${ORIGIN}/img/**`, (route) =>
      route.fulfill({ status: 200, contentType: "image/svg+xml", body: "<svg xmlns='http://www.w3.org/2000/svg'/>" }));
    await context.addInitScript(({ lg, th }) => {
      localStorage.setItem("duomu.lang", JSON.stringify(lg));
      localStorage.setItem("duomu.theme", JSON.stringify(th));
      localStorage.removeItem("duomu.skin");
    }, { lg: lang, th: theme });
    const page = await context.newPage();
    page.setDefaultTimeout(8000);
    page.on("pageerror", (err) => errors.push(`pageerror: ${err.message}`));
    page.on("console", (msg) => {
      if (msg.type() === "error" && !/Failed to load resource|ERR_|interactive-widget/.test(msg.text())) errors.push(`console: ${msg.text()}`);
    });
    if (safe) {
      const cdp = await context.newCDPSession(page);
      await cdp.send("Emulation.setSafeAreaInsetsOverride", {
        insets: { top: safe.top || 0, topMax: safe.top || 0, right: safe.right || 0, rightMax: safe.right || 0, bottom: safe.bottom || 0, bottomMax: safe.bottom || 0, left: safe.left || 0, leftMax: safe.left || 0 },
      });
    }
    await page.goto(`${ORIGIN}/?clean${hash}`, { waitUntil: "load" });
    await page.locator("#app").waitFor({ state: "visible" });
    await page.waitForFunction(() => !!document.getElementById("mob-tabbar"));
    await run(page);
    assert.deepEqual(errors, [], `unexpected browser errors: ${errors.join("; ")}`);
  } finally {
    await context.close();
  }
}

test("landscape rail + P1-1: 52px rail, 44x44 targets, 99+ badge, rotation, drawer search >100px, absent on foldable/desktop", async () => {
  await withDemo({ width: 800, height: 360, os: "android", hash: "#/collie" }, async (page) => {
    const checkRail = () => page.evaluate(() => {
      const bar = document.getElementById("mob-tabbar"), br = bar?.getBoundingClientRect();
      const tabs = [...document.querySelectorAll("#mob-tabbar .mob-tab")].map((el) => {
        const r = el.getBoundingClientRect();
        return { id: el.dataset.mobTab, w: Math.round(r.width), h: Math.round(r.height), label: el.getAttribute("aria-label") || "", current: el.getAttribute("aria-current") || "" };
      });
      return { mob5tab: document.body.classList.contains("mob-5tab"), bar: br ? { l: Math.round(br.left), w: Math.round(br.width), h: Math.round(br.height) } : null, tabs, overflowX: document.documentElement.scrollWidth > window.innerWidth };
    });

    const m = await checkRail();
    assert.equal(m.mob5tab, true);
    assert.ok(m.bar && m.bar.l === 0 && m.bar.w === 52 && m.bar.h >= 358, `52px left rail: ${JSON.stringify(m.bar)}`);
    assert.equal(m.tabs.length, 5);
    for (const tab of m.tabs) { assert.equal(tab.w, 44); assert.equal(tab.h, 44); assert.ok(tab.label.length > 0); }
    assert.equal(m.tabs.find((x) => x.id === "chat")?.current, "page");
    assert.equal(m.overflowX, false);

    // 99+ badge and icon remain inside the 52px rail without clipping, and inbox badge stays neutral gray with or without @me.
    const badgeFit = await page.evaluate(() => {
      const badge = document.getElementById("mob-badge-inbox"), rail = document.getElementById("mob-tabbar").getBoundingClientRect();
      badge.hidden = false; badge.classList.remove("is-dot"); badge.textContent = "99+";
      const probe = document.createElement("span"); probe.style.cssText = "background:var(--fg-3);color:var(--bg)"; document.body.append(probe);
      const p = getComputedStyle(probe), isGray = () => { const cs = getComputedStyle(badge); return cs.backgroundColor === p.backgroundColor && cs.color === p.color; };
      badge.classList.remove("is-info"); const grayMention = isGray(); badge.classList.add("is-info"); const grayPlain = isGray(); probe.remove();
      return { railL: rail.left, railR: rail.right, icoL: badge.closest(".mob-tab-ico").getBoundingClientRect().left, badgeR: badge.getBoundingClientRect().right, gray: grayMention && grayPlain };
    });
    assert.ok(badgeFit.icoL >= badgeFit.railL && badgeFit.badgeR <= badgeFit.railR + 1 && badgeFit.gray, `99+ badge fits and is gray (${JSON.stringify(badgeFit)})`);

    // Rail stays visible on file view and inbox detail.
    for (const route of ["#/file?path=list.go", "#/tasks", "#/more", "#/wb"]) {
      await page.evaluate((h) => { location.hash = h; }, route);
      await page.waitForTimeout(60);
      const r = await checkRail();
      assert.ok(r.bar && r.bar.w === 52, `rail visible on ${route}: ${JSON.stringify(r.bar)}`);
    }

    // Rotating portrait (390x844) -> landscape (800x360) keeps route on Tasks, More, Inbox, Today.
    for (const hash of ["#/tasks", "#/more", "#/auto/inbox", "#/wb"]) {
      await page.setViewportSize({ width: 390, height: 844 });
      await page.evaluate((h) => { location.hash = h; }, hash);
      await page.waitForTimeout(60);
      const beforeHash = await page.evaluate(() => location.hash);
      await page.setViewportSize({ width: 800, height: 360 });
      await page.waitForFunction(() => Math.round(document.getElementById("mob-tabbar")?.getBoundingClientRect().width || 0) === 52);
      assert.equal(await page.evaluate(() => location.hash), beforeHash, `rotation keeps ${hash}`);
    }

    // P1-1: landscape left drawer keeps single-column search box (> 100px) and accepts typing.
    await page.setViewportSize({ width: 667, height: 375 });
    await page.evaluate(() => { location.hash = "#/collie"; });
    await page.locator("#v-duomu > .d-head > .back").click();
    await page.waitForFunction(() => document.body.classList.contains("mob-drawer-open"));
    const drawerSearch = await page.evaluate(() => {
      const inp = document.getElementById("side-search-input");
      return { w: Math.round(inp?.getBoundingClientRect().width || 0), navCols: getComputedStyle(document.querySelector(".side-nav")).gridTemplateColumns };
    });
    assert.ok(drawerSearch.w > 100, `landscape drawer search box > 100px (got ${drawerSearch.w})`);
    await page.locator("#side-search-input").fill("shop");
    assert.equal(await page.locator("#side-search-input").inputValue(), "shop");
    await page.locator("#mob-drawer-close").click();
    await page.waitForFunction(() => !document.body.classList.contains("mob-drawer-open"));

    // Unfolded foldable (710x790) does not render the 5-tab rail.
    await page.setViewportSize({ width: 710, height: 790 });
    await page.waitForFunction(() => !document.body.classList.contains("mob-5tab"));
    assert.equal(await page.evaluate(() => getComputedStyle(document.getElementById("mob-tabbar")).display), "none");
  });

  // iOS landscape with 47px left/right notches: rail absorbs left notch; inbox detail has no double inset.
  await withDemo({ width: 844, height: 390, os: "ios", safe: { left: 47, right: 47, bottom: 21 }, hash: "#/auto/inbox" }, async (page) => {
    await page.locator(".inbox-open").first().click();
    await page.locator("#inbox-detail .conv-head").waitFor({ state: "visible" });
    const ios = await page.evaluate(() => ({
      barW: Math.round(document.getElementById("mob-tabbar").getBoundingClientRect().width),
      convL: Math.round(document.querySelector("#inbox-detail .conv-head").getBoundingClientRect().left),
      overflowX: document.documentElement.scrollWidth > window.innerWidth,
    }));
    assert.equal(ios.barW, 99, `52px rail + 47px left notch = 99px (${ios.barW})`);
    assert.equal(ios.convL, 99, `inbox detail flush beside rail (${ios.convL})`);
    assert.equal(ios.overflowX, false);
  });

  // Desktop (1440x900) does not render the 5-tab rail.
  await withDemo({ width: 1440, height: 900, os: null }, async (page) => {
    const hidden = await page.evaluate(() => ({
      mob5tab: document.body.classList.contains("mob-5tab"),
      display: getComputedStyle(document.getElementById("mob-tabbar")).display,
    }));
    assert.equal(hidden.mob5tab, false, "no mob-5tab on 1440x900");
    assert.equal(hidden.display, "none", "no tabbar on 1440x900");
  });
});

test("item 1: landscape chat shows messages at rest and expands composer on tap (ZH & EN)", async () => {
  for (const cfg of [
    { width: 746, height: 297, os: "android", lang: "zh", theme: "light", minViewer: 120 },
    { width: 800, height: 360, os: "android", lang: "en", theme: "dark", minViewer: 180 },
    { width: 844, height: 390, os: "ios", safe: { left: 47, right: 47, bottom: 21 }, lang: "zh", theme: "light", minViewer: 200 },
  ]) {
    await withDemo(cfg, async (page) => {
      const rest = await page.evaluate(() => ({
        viewerH: Math.round(document.querySelector("#v-duomu > .viewer").getBoundingClientRect().height),
        cboxH: Math.round(document.querySelector("#super-composer .cbox").getBoundingClientRect().height),
        machineVis: getComputedStyle(document.querySelector('#super-composer .pick[data-for="t-machine"], #t-machine')).display !== "none",
        overflowX: document.documentElement.scrollWidth > window.innerWidth,
      }));
      assert.ok(rest.viewerH >= cfg.minViewer, `${cfg.width}x${cfg.height} ${cfg.lang} viewerH=${rest.viewerH} >= ${cfg.minViewer}`);
      assert.ok(rest.cboxH <= 56, `${cfg.width}x${cfg.height} ${cfg.lang} one-line composer at rest (cboxH=${rest.cboxH})`);
      assert.equal(rest.overflowX, false);

      // Tapping input expands composer; clicking machine picker keeps it open; clicking outside empty collapses.
      await page.locator("#super-input").click();
      await page.waitForTimeout(100);
      const writing = await page.evaluate(() => {
        const comp = document.getElementById("super-composer");
        const pick = comp.querySelector(".cbar .pick:not(#t-router)");
        return {
          isWriting: comp.classList.contains("is-writing"),
          pickH: pick ? Math.round(pick.getBoundingClientRect().height) : 0,
        };
      });
      assert.equal(writing.isWriting, true);
      assert.ok(writing.pickH > 0, "dispatch machine/model pickers visible when writing");

      await page.locator("#super-composer .cbar .pick:not(#t-router)").first().click();
      await page.locator("#pick-pop").waitFor({ state: "visible" });
      assert.equal(await page.evaluate(() => document.getElementById("super-composer").classList.contains("is-writing")), true);
      await page.keyboard.press("Escape");

      // Empty draft collapses on outside click; non-empty draft stays expanded.
      await page.locator("#v-duomu > .viewer").click({ position: { x: 40, y: 20 } });
      await page.waitForTimeout(80);
      assert.equal(await page.evaluate(() => document.getElementById("super-composer").classList.contains("is-writing")), false);

      await page.locator("#super-input").click();
      await page.locator("#super-input").fill("draft text");
      await page.locator("#v-duomu > .viewer").click({ position: { x: 40, y: 20 } });
      await page.waitForTimeout(80);
      assert.equal(await page.evaluate(() => document.getElementById("super-composer").classList.contains("is-writing")), true);

      // P2-1: sending clears draft and collapses composer back to one line.
      await page.locator("#super-composer .send").click();
      await page.waitForFunction(() => !document.getElementById("super-composer").classList.contains("is-writing"));
      const afterSendH = await page.evaluate(() => Math.round(document.querySelector("#super-composer .cbox").getBoundingClientRect().height));
      assert.ok(afterSendH <= 56, `composer collapses to one line after send (${afterSendH}px)`);
    });
  }
});

test("item 2: keyboard keeps composer & send visible on S24 746x99, restores header on back dismiss, and keeps portrait header + 24% draft scroll", async () => {
  await withDemo({ width: 746, height: 297, os: "android", hash: "#/collie" }, async (page) => {
    await page.locator("#super-input").click();
    await page.setViewportSize({ width: 746, height: 99 });
    await page.waitForFunction(() => document.documentElement.classList.contains("kb-open"));
    await page.waitForTimeout(80);
    const kb = await page.evaluate(() => {
      const r = (s) => document.querySelector(s).getBoundingClientRect();
      return { viewerH: Math.round(r("#v-duomu > .viewer").height), headH: Math.round(r("#v-duomu > .d-head").height), inputT: Math.round(r("#super-input").top), inputB: Math.round(r("#super-input").bottom), sendB: Math.round(r("#super-composer .send").bottom) };
    });
    assert.ok(kb.headH === 0 && kb.viewerH >= 35 && kb.inputT >= 0 && kb.inputB <= 99 && kb.sendB <= 99, `S24 746x99 keyboard (${JSON.stringify(kb)})`);
    // Android Back dismisses keyboard while textarea keeps focus: header MUST return.
    await page.setViewportSize({ width: 746, height: 297 });
    await page.waitForFunction(() => !document.documentElement.classList.contains("kb-open"));
    await page.waitForTimeout(80);
    const restored = await page.evaluate(() => ({ activeId: document.activeElement?.id || "", headH: Math.round(document.querySelector("#v-duomu > .d-head").getBoundingClientRect().height) }));
    assert.equal(restored.activeId, "super-input");
    assert.ok(restored.headH >= 40, `header returns when keyboard closes (${restored.headH}px)`);
  });

  await withDemo({ width: 360, height: 700, os: "android", hash: "#/collie" }, async (page) => {
    await page.locator("#super-input").click();
    await page.setViewportSize({ width: 360, height: 355 });
    await page.waitForFunction(() => document.documentElement.classList.contains("kb-open"));
    await page.waitForTimeout(80);
    const port = await page.evaluate(() => {
      const h = (s) => Math.round(document.querySelector(s).getBoundingClientRect().height);
      return { headH: h("#v-duomu > .d-head"), slotsH: h("#duomu-hdr-slots"), ptxH: h("#ptx-bar"), viewerH: h("#v-duomu > .viewer"), sendB: Math.round(document.querySelector("#super-composer .send").getBoundingClientRect().bottom), railW: Math.round(document.getElementById("mob-tabbar").getBoundingClientRect().width) };
    });
    assert.ok(port.headH >= 40 && port.slotsH === 0 && port.ptxH === 0 && port.viewerH >= 70 && port.sendB <= 355 && port.railW === 0, `portrait 360x355 (${JSON.stringify(port)})`);
  });

  await withDemo({ width: 390, height: 844, os: "ios", hash: "#/collie" }, async (page) => {
    await page.locator("#super-input").click();
    await page.locator("#super-input").fill(Array.from({ length: 14 }, (_, i) => `Line ${i + 1}: long mobile draft content`).join("\n"));
    const m = await page.evaluate(() => {
      document.documentElement.style.setProperty("--vh", "420px");
      document.documentElement.classList.add("kb-open");
      const ta = document.getElementById("super-input");
      return { h: Math.round(ta.getBoundingClientRect().height), scrollH: ta.scrollHeight, clientH: ta.clientHeight };
    });
    assert.ok(m.h <= Math.ceil(420 * 0.24) + 2 && m.scrollH > m.clientH, `long draft 24% vh cap (${JSON.stringify(m)})`);
  });
});

test("items 6 & 7 + P1-2: foldable & touch tablets (710/800/1024/1180/1280) use resizes-visual, keep split columns, never show landscape rail, and skip auto-focus", async () => {
  for (const [width, height] of [[800, 680], [710, 790]]) {
    await withDemo({ width, height, os: "android", hash: "#/collie" }, async (page) => {
      const initial = await page.evaluate(() => ({
        activeId: document.activeElement?.id || "",
        meta: document.querySelector("meta[name=viewport]")?.content || "",
        collapsed: document.getElementById("app").classList.contains("sidebar-collapsed"),
      }));
      assert.notEqual(initial.activeId, "super-input", `foldable ${width}x${height} does not auto-focus #super-input`);
      assert.match(initial.meta, /interactive-widget=resizes-visual/, `foldable ${width}x${height} switches to resizes-visual`);

      // P2-4: unfolded foldable defaults sidebar hidden; open it explicitly before verifying split typing.
      if (initial.collapsed) {
        await page.locator("#v-duomu .sidebar-toggle").click();
        await page.waitForFunction(() => !document.getElementById("app").classList.contains("sidebar-collapsed"));
      }
      await page.locator(".side a[href^='#/p/']").first().click();
      await page.locator("#input").waitFor({ state: "visible" });
      assert.notEqual(await page.evaluate(() => document.activeElement?.id || ""), "input", `foldable ${width}x${height} does not auto-focus #input`);

      await page.evaluate(() => { location.hash = "#/collie"; });
      await page.locator("#super-input").waitFor({ state: "visible" });
      await page.locator("#super-input").click();
      await page.evaluate(() => {
        document.documentElement.style.setProperty("--vh", "360px");
        document.documentElement.classList.add("kb-open");
        Object.defineProperty(window.visualViewport, "height", { configurable: true, get: () => 360 });
        window.visualViewport.dispatchEvent(new Event("resize"));
      });
      await page.waitForTimeout(80);
      const typing = await page.evaluate(() => ({
        splitTyping: document.documentElement.classList.contains("split-typing"),
        sideW: Math.round(document.getElementById("session-sidebar").getBoundingClientRect().width),
        headH: Math.round(document.querySelector("#v-duomu > .d-head").getBoundingClientRect().height),
        slotsH: Math.round(document.getElementById("duomu-hdr-slots").getBoundingClientRect().height),
        ptxH: Math.round(document.getElementById("ptx-bar").getBoundingClientRect().height),
      }));
      assert.equal(typing.splitTyping, true, `foldable ${width}x${height} sets split-typing`);
      assert.ok(typing.sideW >= 220 && typing.headH >= 40 && typing.slotsH === 0 && typing.ptxH === 0, `foldable ${width}x${height} split typing (${JSON.stringify(typing)})`);

      // Follow-up #1: picker stays open while keyboard is up on 800x680 (no split-typing flash/scroll close).
      if (width === 800) {
        await page.locator("#super-composer .cbar .pick:not(#t-router)").first().click();
        await page.waitForTimeout(100);
        const pick = await page.evaluate(() => ({ open: !document.getElementById("pick-pop")?.hidden, split: document.documentElement.classList.contains("split-typing") }));
        assert.deepEqual(pick, { open: true, split: true }, "800x680 picker stays open with keyboard up");
        await page.keyboard.press("Escape");
      }

      await page.evaluate(() => document.activeElement?.blur());
      await page.setViewportSize({ width: 390, height: 844 });
      await page.waitForTimeout(80);
      const folded = await page.evaluate(() => ({ meta: document.querySelector("meta[name=viewport]")?.content || "", split: document.documentElement.classList.contains("split-typing") }));
      assert.match(folded.meta, /interactive-widget=resizes-content/);
      assert.equal(folded.split, false);
    });
  }

  // P1-2 + Follow-up #1/#2: tablets >1000px stay out of landscape rail, keep picker open, and give inbox messages room.
  await withDemo({ width: 1280, height: 800, os: "android", hash: "#/collie" }, async (page) => {
    await page.locator("#super-input").click();
    await page.evaluate(() => {
      document.documentElement.style.setProperty("--vh", "440px"); document.documentElement.classList.add("kb-open");
      Object.defineProperty(window.visualViewport, "height", { configurable: true, get: () => 440 });
      window.visualViewport.dispatchEvent(new Event("resize"));
    });
    await page.waitForTimeout(60);
    await page.locator("#super-composer .cbar .pick:not(#t-router)").first().click();
    await page.waitForTimeout(100);
    const pick = await page.evaluate(() => ({ open: !document.getElementById("pick-pop")?.hidden, split: document.documentElement.classList.contains("split-typing") }));
    assert.deepEqual(pick, { open: true, split: true }, "1280x800 picker stays open with keyboard up");
    // Closing the picker steps back in history; leaving before that lands would undo the move to the inbox.
    const steppedBack = page.evaluate(() => new Promise((resolve) => { addEventListener("popstate", () => setTimeout(resolve), { once: true }); setTimeout(resolve, 500); }));
    await page.keyboard.press("Escape");
    await steppedBack;

    // Follow-up #2: 1280x800 inbox typing hides #v-auto header/tabs so .conv-stage has >=150px (was 39px).
    await page.evaluate(() => { location.hash = "#/auto/inbox"; });
    await page.locator(".inbox-open").first().click();
    await page.locator("#inbox-detail .conv-input").click();
    await page.waitForTimeout(80);
    const inboxKb = await page.evaluate(() => ({
      split: document.documentElement.classList.contains("split-typing"),
      headH: Math.round(document.querySelector("#v-auto > .d-head").getBoundingClientRect().height),
      tabsH: Math.round(document.getElementById("auto-tabs").getBoundingClientRect().height),
      stageH: Math.round(document.querySelector("#inbox-detail .conv-stage").getBoundingClientRect().height),
    }));
    assert.equal(inboxKb.split, true, "1280x800 inbox typing activates split-typing");
    assert.equal(inboxKb.headH, 0, "1280x800 inbox typing hides #v-auto header");
    assert.equal(inboxKb.tabsH, 0, "1280x800 inbox typing hides #auto-tabs");
    assert.ok(inboxKb.stageH >= 150, `1280x800 inbox messages >=150px (got ${inboxKb.stageH})`);

    await page.evaluate(() => { location.hash = "#/collie"; });
    for (const [w, h, kbH] of [[1280, 800, 440], [1180, 820, 470], [1024, 768, 430]]) {
      await page.evaluate(() => document.activeElement?.blur());
      await page.setViewportSize({ width: w, height: h });
      await page.waitForFunction(() => /interactive-widget=resizes-visual/.test(document.querySelector("meta[name=viewport]")?.content || ""));
      await page.locator("#super-input").click();
      await page.setViewportSize({ width: w, height: kbH });
      await page.waitForTimeout(60);
      const tab = await page.evaluate(() => ({ mob5tab: document.body.classList.contains("mob-5tab"), bar: getComputedStyle(document.getElementById("mob-tabbar")).display }));
      assert.deepEqual(tab, { mob5tab: false, bar: "none" }, `tablet ${w}x${kbH} stays out of landscape rail`);
    }
  });

  // Desktop 1440x900 still auto-focuses #super-input and #input.
  await withDemo({ width: 1440, height: 900, os: null, hash: "#/collie" }, async (page) => {
    assert.equal(await page.evaluate(() => document.activeElement?.id || ""), "super-input", "desktop auto-focuses #super-input");
    await page.locator(".side a[href^='#/p/']").first().click();
    await page.locator("#input").waitFor({ state: "visible" });
    assert.equal(await page.evaluate(() => document.activeElement?.id || ""), "input", "desktop auto-focuses #input");
  });
});

test("item 10: landscape menus and task panel fit inside viewport and scroll (S24 746x297 & 844x390 EN)", async () => {
  for (const cfg of [
    { width: 746, height: 297, os: "android", lang: "zh" },
    { width: 844, height: 390, os: "ios", safe: { left: 47, right: 47, bottom: 21 }, lang: "en" },
  ]) {
    await withDemo(cfg, async (page) => {
      await page.locator('[data-menu="duomu-menu"]').click();
      await page.locator("#duomu-menu").waitFor({ state: "visible" });
      const menu = await page.evaluate(() => {
        const m = document.getElementById("duomu-menu");
        const r = m.getBoundingClientRect();
        const cs = getComputedStyle(m);
        const cols = cs.gridTemplateColumns.trim().split(/\s+/).length;
        m.scrollTop = m.scrollHeight;
        const hit = (sel) => {
          const el = m.querySelector(sel), er = el?.getBoundingClientRect();
          if (!er || !er.width) return false;
          const topEl = document.elementFromPoint(er.left + er.width / 2, er.top + er.height / 2);
          return er.bottom <= r.bottom + 2 && (topEl === el || el.contains(topEl));
        };
        return { t: Math.round(r.top), b: Math.round(r.bottom), cols, overflowY: cs.overflowY, autoHit: hit('[data-act="auto"]'), fbHit: hit("#feedback-menu") };
      });
      assert.equal(menu.cols, 2, `${cfg.width}x${cfg.height} menu uses 2 columns`);
      assert.equal(menu.overflowY, "auto");
      assert.ok(menu.b <= cfg.height, `${cfg.width}x${cfg.height} menu bottom (${menu.b}) <= ${cfg.height}`);
      assert.equal(menu.autoHit, true, `${cfg.width}x${cfg.height} Automation & settings clickable`);
      assert.equal(menu.fbHit, true, `${cfg.width}x${cfg.height} Feedback clickable`);
      await page.keyboard.press("Escape");

      await page.locator("#task-btn").click();
      await page.locator("#task-panel").waitFor({ state: "visible" });
      const tp = await page.evaluate(() => {
        const r = document.getElementById("task-panel").getBoundingClientRect();
        return { t: Math.round(r.top), b: Math.round(r.bottom), h: Math.round(r.height) };
      });
      assert.ok(tp.h >= 220, `${cfg.width}x${cfg.height} task panel height >= 220px (got ${tp.h})`);
      assert.ok(tp.b <= cfg.height - (cfg.safe?.bottom || 0) + 1, `${cfg.width}x${cfg.height} task panel bottom (${tp.b}) stays inside safe area`);
    });
  }
});

test("item 11: landscape lists maximize visible rows (inbox, settings/devices EN, Today) without enlarging buttons", async () => {
  await withDemo({ width: 800, height: 360, os: "android", hash: "#/auto/inbox" }, async (page) => {
    await page.locator("#v-auto .inbox-open").first().waitFor({ state: "visible" });
    const m = await page.evaluate(() => {
      const items = [...document.querySelectorAll("#v-auto .inbox-open")];
      const fullyVisible = items.filter((el) => {
        const r = el.getBoundingClientRect();
        return r.top >= 0 && r.bottom <= window.innerHeight + 1;
      }).length;
      const chs = document.querySelector("#v-auto .inbox-chs");
      const search = document.querySelector("#v-auto .inbox-search-actions");
      const chH = Math.round(document.querySelector("#v-auto .inbox-ch").getBoundingClientRect().height);
      chs.scrollLeft = chs.scrollWidth;
      const lastCh = [...chs.querySelectorAll(".inbox-ch")].at(-1).getBoundingClientRect();
      return {
        fullyVisible,
        chH,
        sameRow: Math.abs(chs.getBoundingClientRect().top - search.getBoundingClientRect().top) <= 6,
        lastChVisible: lastCh.right <= chs.getBoundingClientRect().right + 2,
        overflowX: document.documentElement.scrollWidth > window.innerWidth,
      };
    });
    assert.ok(m.fullyVisible >= 4, `800x360 inbox shows >= 4 full convs (got ${m.fullyVisible})`);
    assert.equal(m.sameRow, true, "channels and search share one row");
    assert.ok(m.chH <= 36, `channel pill height not enlarged (got ${m.chH})`);
    assert.equal(m.lastChVisible, true, "channels scroll horizontally to last item");
    assert.equal(m.overflowX, false);

    // Today 800x360 keeps 4 readings on 1 compact row without enlarging day buttons.
    await page.evaluate(() => { location.hash = "#/wb"; });
    await page.locator("#v-wb .wb-agenda-mobile-glance .wb-agenda-reading").first().waitFor({ state: "visible" });
    await page.waitForFunction(() => {
      const rs = [...document.querySelectorAll("#v-wb .wb-agenda-mobile-glance .wb-agenda-reading")].slice(0, 4);
      return rs.length === 4 && rs.every((el) => el.getBoundingClientRect().height > 0);
    });
    const today = await page.evaluate(() => {
      const glance = document.querySelector("#v-wb .wb-agenda-mobile-glance");
      const cols = getComputedStyle(glance).gridTemplateColumns.trim().split(/\s+/).length;
      const rs = [...glance.querySelectorAll(".wb-agenda-reading")].slice(0, 4).map((el) => {
        const r = el.getBoundingClientRect();
        return { t: Math.round(r.top), h: Math.round(r.height), summary: el.classList.contains("is-module-summary") };
      });
      const dayH = Math.round(document.querySelector("#v-wb .wb-agenda-mobile-days button")?.getBoundingClientRect().height || 0);
      return { cols, rs, dayH, overflowX: document.documentElement.scrollWidth > window.innerWidth };
    });
    assert.equal(today.cols, 4, `Today glance uses 4 columns (got ${today.cols})`);
    assert.equal(today.rs.length, 4);
    assert.ok(today.rs.every((r) => r.h <= 32), `Today readings stay plain compact rows (${JSON.stringify(today.rs)})`);
    assert.ok(today.dayH <= 40, `Today day buttons not enlarged (got ${today.dayH})`);
    assert.equal(today.overflowX, false);

    // S24 746x297 inbox shows >= 3 full convs.
    await page.evaluate(() => { location.hash = "#/auto/inbox"; });
    await page.setViewportSize({ width: 746, height: 297 });
    await page.locator("#v-auto .inbox-open").first().waitFor({ state: "visible" });
    await page.waitForFunction(() => window.innerWidth === 746 && window.innerHeight === 297);
    const vis = await page.evaluate(() => [...document.querySelectorAll("#v-auto .inbox-open")].filter((el) => {
      const r = el.getBoundingClientRect();
      return r.top >= 0 && r.bottom <= window.innerHeight + 1;
    }).length);
    assert.ok(vis >= 3, `S24 746x297 inbox shows >= 3 full convs (got ${vis})`);
  });

  await withDemo({ width: 844, height: 390, os: "ios", dpr: 2, safe: { left: 47, right: 47, bottom: 21 }, lang: "en", hash: "#/wb" }, async (page) => {
    await page.waitForFunction(() => [...document.querySelectorAll("#v-wb .wb-agenda-mobile-glance .wb-agenda-reading")].some((el) => /68%/.test(el.textContent || "")));
    const trunc = await page.evaluate(() => [...document.querySelectorAll("#v-wb .wb-agenda-mobile-glance .wb-agenda-reading")]
      .filter((el) => [...el.children].some((s) => s.scrollWidth > s.clientWidth + 1))
      .map((el) => el.textContent.trim()));
    assert.deepEqual(trunc, [], `P2-2 EN Today readings must not truncate on 844x390 with notches: ${JSON.stringify(trunc)}`);
    for (const hash of ["#/settings/general", "#/devices/machines"]) {
      await page.evaluate((h) => { location.hash = h; }, hash);
      await page.waitForTimeout(60);
      const row = await page.evaluate(() => {
        const view = document.querySelector("#app > .main > .view:not([hidden])");
        const h = view.querySelector(":scope > .d-head").getBoundingClientRect();
        const tabs = view.querySelector(":scope > .tabs").getBoundingClientRect();
        return { sameRow: Math.abs(h.top - tabs.top) <= 4, overflowX: document.documentElement.scrollWidth > window.innerWidth };
      });
      assert.equal(row.sameRow, true, `${hash} EN title and tabs share one row`);
      assert.equal(row.overflowX, false);
    }
  });
});
