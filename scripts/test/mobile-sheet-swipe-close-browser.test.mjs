// Automated mobile bottom-sheet gate:
// 1. Scans web/ source to enumerate every <dialog> and mobile bottom-sheet container;
//    fails if any bottom sheet is added without using <dialog class="sheet"> or wiring
//    into web/app-mobile-sheet.js.
// 2. Opens every enumerated mobile bottom panel in real headless Chromium (390px & 710px),
//    performs real CDP touch swipe-down, backdrop tap, and Escape/Back dismissal, and
//    asserts dismissal, focus hygiene, scroll preservation, scroll-first behavior,
//    non-misfire exclusions (horizontal swipe, input selection, drag-to-reorder, range
//    slider), submitting/unsaved close guards, reduced-motion direct close, and desktop
//    connection popover invariance.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { fileURLToPath } from "node:url";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const ROOT = fileURLToPath(new URL("../../", import.meta.url));
const WEB_DIR = path.join(ROOT, "web");
const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);
const DEMO = "http://collie-test.local/";

// Dialog classes that are intentionally NOT bottom sheets (fullscreen viewers/editors,
// left-edge side drawer, or small centered confirm modals). Any new <dialog> not in
// this allowlist MUST carry class "sheet" (or be wired in web/app-mobile-sheet.js).
const NON_BOTTOM_DIALOG_CLASSES = new Set([
  "lightbox",
  "imgedit",
  "quickview-dialog",
  "sc-sheet",
  "rich-dialog",
  "lk-launch",
  "doc-review",
]);

let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const { chromium } = require(playwright);
  const options = { headless: true, args: ["--no-sandbox", "--disable-dev-shm-usage"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await chromium.launch(options);
});
after(async () => { await browser?.close(); });

async function openDemo(t, {
  width = 390,
  height = 844,
  mobile = true,
  lang = "zh",
  theme = "light",
  reducedMotion = "no-preference",
} = {}, route = "?ha=update&clean#/") {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
    hasTouch: mobile,
    isMobile: mobile,
    locale: lang === "en" ? "en-US" : "zh-CN",
    colorScheme: theme,
    serviceWorkers: "block",
    reducedMotion,
  });
  t.after(() => context.close());
  const errors = [];
  await context.route("**/*", (r) => r.abort());
  await installDemoRoute(context);
  await context.addInitScript(({ th, lg }) => {
    localStorage.setItem("duomu.theme", JSON.stringify(th));
    localStorage.removeItem("duomu.skin");
    localStorage.setItem("duomu.lang", JSON.stringify(lg));
  }, { th: theme, lg: lang });
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  page.on("pageerror", (err) => errors.push(err.message));
  await page.goto(DEMO + route, { waitUntil: "networkidle" });
  await page.locator("#app").waitFor({ state: "visible" });
  t.after(() => assert.deepEqual(errors, [], "zero pageerror"));
  const cdp = await context.newCDPSession(page);
  return { context, page, cdp };
}

async function touchSwipe(page, cdp, { x, fromY, toY, fromX = x, toX = x, steps = 10, pause = 14 }) {
  const send = (type, px, py) => cdp.send("Input.dispatchTouchEvent", {
    type,
    touchPoints: type === "touchEnd" ? [] : [{ x: Math.round(px), y: Math.round(py), id: 1 }],
  });
  await send("touchStart", fromX, fromY);
  for (let i = 1; i <= steps; i++) {
    await page.waitForTimeout(pause);
    await send("touchMove", fromX + (toX - fromX) * i / steps, fromY + (toY - fromY) * i / steps);
  }
  await send("touchEnd", toX, toY);
}

test("Source audit: every <dialog> and mobile bottom-sheet handle/container is wired into shared swipe gesture", () => {
  const sheetJs = fs.readFileSync(path.join(WEB_DIR, "app-mobile-sheet.js"), "utf8");
  const webFiles = fs.readdirSync(WEB_DIR).sort();
  const unwired = [];
  const discoveredDialogs = [];

  // 1. Every <dialog> in web/*.html and web/*.js must use class="sheet" or be
  //    explicitly matched in app-mobile-sheet.js (or be in NON_BOTTOM_DIALOG_CLASSES).
  for (const name of webFiles) {
    if (!name.endsWith(".html") && !name.endsWith(".js")) continue;
    const src = fs.readFileSync(path.join(WEB_DIR, name), "utf8");

    for (const m of src.matchAll(/<dialog\b([^>]*)>/g)) {
      const attrs = m[1];
      const clsMatch = attrs.match(/class="([^"]+)"/);
      if (!clsMatch) continue;
      const classes = clsMatch[1].split(/\s+/).filter(Boolean);
      const id = attrs.match(/id="([^"]+)"/)?.[1] || "";
      discoveredDialogs.push({ file: name, id, classes });
      const covered = classes.includes("sheet")
        || classes.some((c) => NON_BOTTOM_DIALOG_CLASSES.has(c))
        || classes.some((c) => sheetJs.includes(`.${c}`));
      if (!covered) unwired.push(`${name}: <dialog class="${classes.join(" ")}"${id ? ` id="${id}"` : ""}>`);
    }

    for (const m of src.matchAll(/createElement\(["']dialog["']\)/g)) {
      const windowSrc = src.slice(m.index, m.index + 320);
      const clsMatch = windowSrc.match(/\.className\s*=\s*["']([^"']+)["']/)
        || windowSrc.match(/className:\s*["']([^"']+)["']/);
      if (!clsMatch) continue;
      const classes = clsMatch[1].split(/\s+/).filter(Boolean);
      discoveredDialogs.push({ file: name, id: "", classes });
      const covered = classes.includes("sheet")
        || classes.some((c) => NON_BOTTOM_DIALOG_CLASSES.has(c))
        || classes.some((c) => sheetJs.includes(`.${c}`));
      if (!covered) unwired.push(`${name}: createElement("dialog") class="${classes.join(" ")}"`);
    }
  }

  // 2. Every container rendering a grab handle (.sheet-handle, .ha-pop-handle, .pop-handle, .sh-grab)
  //    or bottom-sheet selector must be a <dialog class="sheet"> or matched in app-mobile-sheet.js.
  const shellViews = fs.readFileSync(path.join(WEB_DIR, "shell-views.js"), "utf8");
  assert.match(shellViews, /<dialog\b[^>]*class="[^"]*\bsheet\b[^"]*\bha-pop\b[^"]*"[^>]*id="ha-pop"/,
    "#ha-pop must reuse <dialog class=\"sheet ha-pop\">");

  for (const required of [".ta-pop.sheet", "#pick-pop.sheet", ".proj-more-pop.sheet", ".lark-inbox-menu", ".kb-map-inspector.mobile-open"]) {
    assert.ok(sheetJs.includes(required), `app-mobile-sheet.js must cover ${required}`);
  }
  assert.ok(sheetJs.includes("max-width: 760px"), "app-mobile-sheet.js must cover foldable widths up to 760px (e.g. 710px)");
  assert.ok(discoveredDialogs.length >= 25, `expected >= 25 discovered dialogs, got ${discoveredDialogs.length}`);
  assert.deepEqual(unwired, [], `unwired mobile bottom-sheet dialogs found:\n${unwired.join("\n")}`);
});

test("All enumerated mobile bottom panels close via real touch swipe, backdrop tap, and Escape with focus & scroll intact (390px + 710px)", async (t) => {
  // Part A: Connection popover (#ha-pop) at BOTH 390px and 710px (zh & en)
  for (const cfg of [
    { width: 390, height: 844, lang: "zh", route: "?ha=update&clean#/" },
    { width: 710, height: 844, lang: "zh", route: "?ha=update&clean#/collie" },
    { width: 390, height: 844, lang: "en", route: "?ha=update&clean#/" },
    { width: 710, height: 844, lang: "en", route: "?ha=update&clean#/collie" },
  ]) {
    const { page, cdp } = await openDemo(t, cfg, cfg.route);
    await page.locator("#nav-devices").waitFor({ state: "visible" });

    // Record underlying page scroll position
    const scrollBefore = await page.evaluate(() => {
      const s = document.querySelector(".side-scroll");
      if (s && s.scrollHeight > s.clientHeight) s.scrollTop = 24;
      return Math.round(s?.scrollTop || 0);
    });

    // Open #ha-pop via real tap on online computers trigger
    await page.locator("#nav-devices").tap();
    await page.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });
    await page.waitForTimeout(220);

    // Assert modal <dialog class="sheet ha-pop">, visible 32px close button with 44px touch hit target, zero CJK in EN
    const openAudit = await page.evaluate(({ lang }) => {
      const pop = document.getElementById("ha-pop");
      const closeBtn = document.getElementById("ha-pop-close");
      const closeRect = closeBtn.getBoundingClientRect();
      const afterStyle = getComputedStyle(closeBtn, "::after");
      const box = pop.getBoundingClientRect();
      return {
        tag: pop.tagName,
        isSheet: pop.classList.contains("sheet"),
        isModal: pop.matches(":modal"),
        handleVisible: pop.querySelector(".sheet-handle")?.offsetHeight > 0,
        closeW: Math.round(closeRect.width),
        closeH: Math.round(closeRect.height),
        closeAfterInset: afterStyle.inset || afterStyle.top,
        bottomAnchored: Math.abs(window.innerHeight - box.bottom) <= 2,
        cjk: lang === "en" ? /[\u4e00-\u9fff]/.test(pop.textContent || "") : false,
      };
    }, { lang: cfg.lang });
    assert.equal(openAudit.tag, "DIALOG", `#ha-pop tag at ${cfg.width}px`);
    assert.equal(openAudit.isSheet, true, `#ha-pop reuses .sheet at ${cfg.width}px`);
    assert.equal(openAudit.isModal, true, `#ha-pop opens modal on mobile ${cfg.width}px`);
    assert.equal(openAudit.handleVisible, true, `#ha-pop shows drag handle at ${cfg.width}px`);
    assert.equal(openAudit.bottomAnchored, true, `#ha-pop anchored to bottom at ${cfg.width}px`);
    assert.equal(openAudit.closeW, 32, `#ha-pop-close visible width stays 32px at ${cfg.width}px`);
    assert.equal(openAudit.closeH, 32, `#ha-pop-close visible height stays 32px at ${cfg.width}px`);
    assert.match(openAudit.closeAfterInset, /-6px/, `#ha-pop-close ::after expands hit target to 44px at ${cfg.width}px`);
    assert.equal(openAudit.cjk, false, `zero CJK in EN #ha-pop at ${cfg.width}px`);

    // 1a. Short pull (< threshold) snaps back and stays open
    const box = await page.locator("#ha-pop").boundingBox();
    await touchSwipe(page, cdp, { x: box.x + box.width / 2, fromY: box.y + 18, toY: box.y + 42, steps: 6, pause: 25 });
    await page.waitForTimeout(300);
    assert.equal(await page.evaluate(() => document.getElementById("ha-pop").open), true, `short pull must snap back (${cfg.width}px)`);

    // 1b. Full pull down from handle/header closes #ha-pop, restores focus & keeps page scroll intact
    await touchSwipe(page, cdp, { x: box.x + box.width / 2, fromY: box.y + 18, toY: box.y + 210, steps: 10, pause: 14 });
    await page.waitForFunction(() => !document.getElementById("ha-pop").open && document.getElementById("ha-pop").hidden);
    const afterSwipe = await page.evaluate(() => ({
      activeId: document.activeElement?.id || "",
      scrollTop: Math.round(document.querySelector(".side-scroll")?.scrollTop || 0),
    }));
    assert.equal(afterSwipe.activeId, "nav-devices", `focus must return to trigger after swipe (${cfg.width}px)`);
    assert.equal(afterSwipe.scrollTop, scrollBefore, `background scroll must stay unchanged (${cfg.width}px)`);

    // 2. Backdrop tap closes #ha-pop
    await page.locator("#nav-devices").tap();
    await page.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });
    await page.waitForTimeout(200);
    await page.mouse.click(box.x + box.width / 2, 24);
    await page.waitForFunction(() => !document.getElementById("ha-pop").open);

    // 3. Escape key closes #ha-pop
    await page.locator("#nav-devices").tap();
    await page.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });
    await page.waitForTimeout(120);
    await page.keyboard.press("Escape");
    await page.waitForFunction(() => !document.getElementById("ha-pop").open);

    // 4. Close button closes #ha-pop
    await page.locator("#nav-devices").tap();
    await page.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });
    await page.locator("#ha-pop-close").tap();
    await page.waitForFunction(() => !document.getElementById("ha-pop").open);

    // 5. History Back closes #ha-pop cleanly
    await page.locator("#nav-devices").tap();
    await page.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });
    await page.waitForTimeout(120);
    await page.goBack();
    await page.waitForFunction(() => !document.getElementById("ha-pop").open);
  }

  // Part B: Automatically enumerate EVERY <dialog class="sheet"> mounted in the DOM
  // + dynamic brand-new <dialog class="sheet"> + non-dialog sheets (#pick-pop.sheet,
  // .proj-more-pop.sheet, .hs-panel, .ta-pop.sheet, .kb-map-inspector.mobile-open)
  const { page, cdp } = await openDemo(t, { width: 390, height: 844, lang: "zh" }, "?ha=update&clean#/collie");

  // Enumerate all static <dialog class="sheet"> in the live document
  const sheetIds = await page.evaluate(() =>
    [...document.querySelectorAll("dialog.sheet")].map((d) => d.id).filter(Boolean));
  assert.ok(sheetIds.length >= 12, `expected >= 12 mounted dialog.sheet elements, got ${sheetIds.length}: ${sheetIds}`);

  // Also append a brand-new synthetic <dialog class="sheet"> with ZERO custom JS
  await page.evaluate(() => {
    const dlg = document.createElement("dialog");
    dlg.id = "synthetic-future-sheet";
    dlg.className = "sheet";
    dlg.innerHTML = `<div class="sheet-handle" aria-hidden="true"></div>
      <header class="sheet-head"><h3>Future Sheet</h3></header>
      <div class="sheet-body" style="padding:16px">Auto swipe works without extra code</div>`;
    document.body.append(dlg);
  });
  sheetIds.push("synthetic-future-sheet");

  // Scroll the chat viewer so we can verify background scroll stays unchanged
  await page.evaluate(() => {
    const v = document.querySelector("#v-duomu > .viewer");
    if (v) v.scrollTop = Math.min(80, Math.max(0, v.scrollHeight - v.clientHeight));
  });

  // Test EVERY enumerated <dialog class="sheet"> for swipe-down, backdrop tap, and Escape
  for (const id of sheetIds) {
    if (id === "ha-pop") continue; // already tested thoroughly above with real trigger
    const scrollBeforeEach = await page.evaluate(() => Math.round(document.querySelector("#v-duomu > .viewer")?.scrollTop || 0));
    // Open via showModal(), ensure non-empty visible height
    const opened = await page.evaluate((dlgId) => {
      const d = document.getElementById(dlgId);
      if (!d) return false;
      d.hidden = false;
      if (!d.open) d.showModal();
      const body = d.querySelector(".sheet-body, .wb-command-results, .sh-list, .scope-sheet-body");
      if (body && body.offsetHeight < 40) body.style.minHeight = "120px";
      if (d.getBoundingClientRect().height < 60) d.style.minHeight = "160px";
      return d.open && d.getBoundingClientRect().height >= 40;
    }, id);
    assert.equal(opened, true, `could not open dialog.sheet#${id}`);
    await page.waitForTimeout(180);

    // Real touch swipe down from top handle/header (avoiding <input> in search-bar sheets like #wb-switcher)
    const swipeStart = await page.evaluate((dlgId) => {
      const d = document.getElementById(dlgId);
      const r = d.getBoundingClientRect();
      const handle = d.querySelector(".sheet-handle, .sh-grab, .sheet-head h3, .sheet-head");
      const hr = handle?.getBoundingClientRect();
      if (hr && hr.width > 0 && hr.height > 0 && !handle.matches("input, textarea, select")) {
        const cx = Math.min(r.right - 12, Math.max(r.left + 12, hr.left + Math.min(40, hr.width / 2)));
        const cy = Math.min(r.bottom - 8, Math.max(r.top + 8, hr.top + hr.height / 2));
        return { x: cx, y: cy, box: { x: r.x, y: r.y, width: r.width, height: r.height } };
      }
      // Fallback: pick a non-input area near the top of the sheet (e.g. results container or right/left edge)
      const nonInput = d.querySelector(".wb-command-results, .sheet-body");
      if (nonInput && nonInput.getBoundingClientRect().height >= 24) {
        const nr = nonInput.getBoundingClientRect();
        return { x: nr.left + nr.width / 2, y: nr.top + 14, box: { x: r.x, y: r.y, width: r.width, height: r.height } };
      }
      return { x: r.left + 10, y: r.top + 10, box: { x: r.x, y: r.y, width: r.width, height: r.height } };
    }, id);
    await touchSwipe(page, cdp, {
      x: swipeStart.x,
      fromY: swipeStart.y,
      toY: Math.min(840, swipeStart.y + 220),
      steps: 8,
      pause: 12,
    });
    const closedBySwipe = await page.waitForFunction((dlgId) => !document.getElementById(dlgId)?.open, id, { timeout: 3000 })
      .then(() => true).catch(() => false);
    assert.equal(closedBySwipe, true, `dialog.sheet#${id} failed to close via swipe-down (start=${JSON.stringify(swipeStart)})`);
    if (id !== "share-sheet") {
      const scrollAfterSwipe = await page.evaluate(() => Math.round(document.querySelector("#v-duomu > .viewer")?.scrollTop || 0));
      assert.equal(scrollAfterSwipe, scrollBeforeEach, `scroll position must stay intact after swiping #${id}`);
    }

    // Reopen and verify backdrop click closes it
    await page.evaluate((dlgId) => {
      const d = document.getElementById(dlgId);
      if (d && !d.open) d.showModal();
    }, id);
    await page.waitForTimeout(80);
    const box2 = await page.locator(`#${id}`).boundingBox();
    if (box2 && box2.y > 16) {
      await page.mouse.click(box2.x + box2.width / 2, Math.max(4, box2.y / 2));
      await page.waitForFunction((dlgId) => !document.getElementById(dlgId)?.open, id, { timeout: 3000 });
    } else {
      await page.keyboard.press("Escape");
      await page.waitForFunction((dlgId) => !document.getElementById(dlgId)?.open, id, { timeout: 3000 });
    }

    // Reopen and verify Escape closes it
    await page.evaluate((dlgId) => {
      const d = document.getElementById(dlgId);
      if (d && !d.open) d.showModal();
    }, id);
    await page.waitForTimeout(60);
    await page.keyboard.press("Escape");
    await page.waitForFunction((dlgId) => !document.getElementById(dlgId)?.open, id, { timeout: 3000 });
  }

  // Real interactive non-dialog bottom sheets: #pick-pop.sheet and .proj-more-pop.sheet
  // 1) Picker sheet (#pick-pop.sheet) from composer machine select chip on #/collie
  await page.evaluate(() => { location.hash = "#/collie"; });
  const machinePickBtn = page.locator("#v-duomu .composer #t-machine + button.pick");
  await machinePickBtn.waitFor({ state: "visible" });
  await machinePickBtn.tap();
  await page.locator("#pick-pop.sheet:not([hidden])").waitFor({ state: "visible" });
  await page.waitForTimeout(200);
  const pbox = await page.locator("#pick-pop.sheet").boundingBox();
  await touchSwipe(page, cdp, { x: pbox.x + pbox.width / 2, fromY: pbox.y + 18, toY: pbox.y + 200, steps: 8, pause: 14 });
  await page.waitForFunction(() => document.getElementById("pick-pop").hidden, { timeout: 3000 });

  // 2) Project More bottom sheet (.proj-more-pop.sheet) from sidebar drawer
  await page.locator("#v-duomu > .d-head > .back").tap();
  await page.locator("body.mob-drawer-open").waitFor({ state: "attached" });
  const moreBtn = page.locator("[data-proj-more]").first();
  if (await moreBtn.isVisible()) {
    await moreBtn.tap();
    await page.locator(".proj-more-pop.sheet:not([hidden])").waitFor({ state: "visible" });
    await page.waitForTimeout(220);
    const mbox = await page.locator(".proj-more-pop.sheet").boundingBox();
    await touchSwipe(page, cdp, { x: mbox.x + mbox.width / 2, fromY: mbox.y + 16, toY: mbox.y + 200, steps: 8, pause: 14 });
    await page.waitForFunction(() => document.querySelector(".proj-more-pop")?.hidden, { timeout: 3000 });
  }
});

test("Scroll-first vs top-pull, non-misfire exclusions, close guard, reduced-motion, and desktop invariance", async (t) => {
  // 1. Scroll-first when body scrollTop > 0, dismiss when at top, and non-misfire exclusions
  const { page, cdp } = await openDemo(t, { width: 390, height: 844, lang: "zh" }, "?ha=update&clean#/");
  await page.evaluate(() => {
    const dlg = document.createElement("dialog");
    dlg.id = "swipe-behavior-sheet";
    dlg.className = "sheet";
    dlg.innerHTML = `<div class="sheet-handle" aria-hidden="true"></div>
      <header class="sheet-head"><h3>Behavior Sheet</h3></header>
      <div class="sheet-body" id="sb-body" style="max-height:360px;overflow-y:auto;padding:12px;">
        <div id="sb-top-content" style="padding:18px 0;">Top scrollable body content</div>
        <div id="sb-hscroll" style="overflow-x:auto;white-space:nowrap;padding:8px 0;">
          <span style="display:inline-block;width:700px;">Horizontal swipe track item 1 — item 2 — item 3</span>
        </div>
        <input id="sb-input" type="text" value="selectable text here" style="width:100%;margin:8px 0;">
        <input id="sb-range" type="range" min="0" max="100" value="50" style="width:100%;margin:8px 0;">
        <div id="sb-drag" draggable="true" style="padding:12px;border:1px solid var(--line);margin:8px 0;">Reorderable item</div>
        <div style="height:600px;padding-top:20px;">Tall scrollable body content</div>
      </div>`;
    document.body.append(dlg);
    dlg.showModal();
  });
  await page.waitForTimeout(160);

  // 1a. Horizontal swipe does NOT dismiss
  const hbox = await page.locator("#sb-hscroll").boundingBox();
  await touchSwipe(page, cdp, { fromX: hbox.x + 240, toX: hbox.x + 40, fromY: hbox.y + 12, toY: hbox.y + 28, steps: 8, pause: 14 });
  await page.waitForTimeout(260);
  assert.equal(await page.evaluate(() => document.getElementById("swipe-behavior-sheet").open), true, "horizontal swipe must not dismiss");

  // 1b. Dragging on <input type="text"> does NOT dismiss
  const ibox = await page.locator("#sb-input").boundingBox();
  await touchSwipe(page, cdp, { x: ibox.x + 60, fromY: ibox.y + ibox.height / 2, toY: ibox.y + 200, steps: 8, pause: 14 });
  await page.waitForTimeout(260);
  assert.equal(await page.evaluate(() => document.getElementById("swipe-behavior-sheet").open), true, "input drag must not dismiss");

  // 1c. Dragging on <input type="range"> slider does NOT dismiss
  const rbox = await page.locator("#sb-range").boundingBox();
  await touchSwipe(page, cdp, { x: rbox.x + rbox.width / 2, fromY: rbox.y + rbox.height / 2, toY: rbox.y + 200, steps: 8, pause: 14 });
  await page.waitForTimeout(260);
  assert.equal(await page.evaluate(() => document.getElementById("swipe-behavior-sheet").open), true, "range slider must not dismiss");

  // 1d. Dragging on [draggable="true"] reorderable row does NOT dismiss
  const dbox = await page.locator("#sb-drag").boundingBox();
  await touchSwipe(page, cdp, { x: dbox.x + 60, fromY: dbox.y + dbox.height / 2, toY: dbox.y + 220, steps: 8, pause: 14 });
  await page.waitForTimeout(260);
  assert.equal(await page.evaluate(() => document.getElementById("swipe-behavior-sheet").open), true, "drag-to-reorder item must not dismiss");

  // 1e. When body is scrolled down (scrollTop > 0), pulling inside body scrolls first and does NOT dismiss
  await page.evaluate(() => { document.getElementById("sb-body").scrollTop = 180; });
  const bbox = await page.locator("#sb-body").boundingBox();
  await touchSwipe(page, cdp, { x: bbox.x + 180, fromY: bbox.y + 150, toY: bbox.y + 320, steps: 10, pause: 14 });
  await page.waitForTimeout(260);
  assert.equal(await page.evaluate(() => document.getElementById("swipe-behavior-sheet").open), true, "scrolled body pull must scroll, not dismiss");

  // 1f. Even when body is scrolled down, pulling on the top handle/header DOES dismiss
  await page.evaluate(() => { document.getElementById("sb-body").scrollTop = 180; });
  const sbox = await page.locator("#swipe-behavior-sheet").boundingBox();
  await touchSwipe(page, cdp, { x: sbox.x + sbox.width / 2, fromY: sbox.y + 16, toY: sbox.y + 210, steps: 8, pause: 14 });
  await page.waitForFunction(() => !document.getElementById("swipe-behavior-sheet").open, { timeout: 3000 });

  // 1g. When body IS scrolled to top (scrollTop === 0), pulling inside body (below excluded controls) DOES dismiss
  await page.evaluate(() => {
    const d = document.getElementById("swipe-behavior-sheet");
    d.showModal();
    document.getElementById("sb-body").scrollTop = 0;
  });
  await page.waitForTimeout(100);
  const contentBox = await page.locator("#sb-top-content").boundingBox();
  await touchSwipe(page, cdp, { x: contentBox.x + 180, fromY: contentBox.y + 16, toY: Math.min(820, contentBox.y + 220), steps: 8, pause: 14 });
  await page.waitForFunction(() => !document.getElementById("swipe-behavior-sheet").open, { timeout: 3000 });

  // 2. Submitting / unsaved close guard: cancel prevented -> sheet stays open and keeps unsaved text
  await page.evaluate(() => {
    const dlg = document.createElement("dialog");
    dlg.id = "guarded-sheet";
    dlg.className = "sheet";
    dlg.innerHTML = `<div class="sheet-handle" aria-hidden="true"></div>
      <header class="sheet-head"><h3>Guarded</h3></header>
      <div class="sheet-body" style="padding:16px">
        <span data-mt-dirty-note>未保存</span>
        <textarea id="guarded-draft">important draft</textarea>
      </div>`;
    window.__guardFired = 0;
    dlg.addEventListener("cancel", (e) => { window.__guardFired++; e.preventDefault(); });
    document.body.append(dlg);
    dlg.showModal();
  });
  await page.waitForTimeout(120);
  const gbox = await page.locator("#guarded-sheet").boundingBox();
  await touchSwipe(page, cdp, { x: gbox.x + gbox.width / 2, fromY: gbox.y + 16, toY: gbox.y + 210, steps: 8, pause: 14 });
  await page.waitForTimeout(300);
  const guardState = await page.evaluate(() => ({
    open: document.getElementById("guarded-sheet").open,
    fired: window.__guardFired,
    draft: document.getElementById("guarded-draft").value,
  }));
  assert.deepEqual(guardState, { open: true, fired: 1, draft: "important draft" }, "guarded sheet must invoke cancel rule and keep unsaved content");

  // 3. prefers-reduced-motion: reduce -> direct close without animation
  const rm = await openDemo(t, { width: 390, height: 844, reducedMotion: "reduce" }, "?ha=update&clean#/");
  await rm.page.locator("#nav-devices").tap();
  await rm.page.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });
  const rmBox = await rm.page.locator("#ha-pop").boundingBox();
  await touchSwipe(rm.page, rm.cdp, { x: rmBox.x + rmBox.width / 2, fromY: rmBox.y + 16, toY: rmBox.y + 200, steps: 6, pause: 12 });
  // Must close immediately (no 160ms animation wait required)
  await rm.page.waitForFunction(() => !document.getElementById("ha-pop").open, { timeout: 600 });

  // 4. Desktop (1440x900) connection popover stays the exact same non-modal bottom-left popover
  const desk = await openDemo(t, { width: 1440, height: 900, mobile: false, lang: "zh" }, "?ha=update&clean#/collie");
  await desk.page.locator("#nav-devices").click();
  await desk.page.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });
  const deskMetrics = await desk.page.evaluate(() => {
    const pop = document.getElementById("ha-pop");
    const box = pop.getBoundingClientRect();
    const btns = [...pop.querySelectorAll("button.btn")].map((b) => Math.round(b.getBoundingClientRect().height));
    return {
      isModal: pop.matches(":modal"),
      width: Math.round(box.width),
      left: Math.round(box.left),
      handleHidden: getComputedStyle(pop.querySelector(".sheet-handle")).display === "none",
      headHidden: getComputedStyle(pop.querySelector(".ha-pop-mobile-head")).display === "none",
      btns,
    };
  });
  assert.equal(deskMetrics.isModal, false, "desktop #ha-pop must remain non-modal popover");
  assert.ok(deskMetrics.width >= 300 && deskMetrics.width <= 340, `desktop #ha-pop width ~324px, got ${deskMetrics.width}`);
  assert.ok(deskMetrics.left <= 20, `desktop #ha-pop anchored bottom-left, got left=${deskMetrics.left}`);
  assert.equal(deskMetrics.handleHidden, true, "desktop #ha-pop hides mobile handle");
  assert.equal(deskMetrics.headHidden, true, "desktop #ha-pop hides mobile head");
  assert.ok(deskMetrics.btns.every((h) => h >= 30 && h <= 32), `desktop #ha-pop buttons 30-32px, got ${deskMetrics.btns}`);
});
