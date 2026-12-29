// Headless Chromium E2E regressions for restored classic two-section foldable
// header (600px-760px coarse touch):
// - Expanded split view keeps top row [sidebar-toggle, title+meta, actions] and
//   bottom full-width single-line quota row below a hairline divider (no 3-row
//   d2b151df reorder), strictly scoped to expanded session views so collapsed
//   session views and non-session pages (#/auto, #/devices, #/settings,
//   #/changelog) remain identical to main.
// - Overflow drops trailing header badges whole (never mid-word clipping like
//   "clau...") and restores them automatically when the sidebar narrows/collapses.
// - Expanded #v-duomu meta stays single-line while preserving #router-ctx
//   ("上下文 23%") at highest priority (even at sw=268/360 and 600px).
// - Expanded #detail #d-ctx token count (.ctx-n, e.g. "214k / 272k") either
//   renders completely or hides whole, never slicing mid-text ("214k / 2").
// - Non-target viewports (phone 390, 761-1000 touch, 1024+ tablet, desktop
//   700/1440) keep their existing layouts unchanged.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import { after, before, test } from "node:test";
import { demoDir, installDemoRoute } from "./activity-log-browser-harness.mjs";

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

function rectsOverlap(a, b) {
  return a.left < b.right - 0.5 && a.right > b.left + 0.5 && a.top < b.bottom - 0.5 && a.bottom > b.top + 0.5;
}

const LONG_QUOTA = {
  id: "usage",
  label: "Claude 额度",
  icon_url: "icon.svg",
  state: "ready",
  status: {
    title: "Claude 额度",
    compact: "Claude 3/3 · 5H 75% · 7D 89% · 今日 257.53M · 缓存 94.6%",
    items: [
      { label: "Claude", value: "3/3" },
      { label: "5H", value: "75%", percent: 75 },
      { label: "7D", value: "89%", percent: 89 },
      { label: "今日", value: "257.53M" },
      { label: "缓存", value: "94.6%" },
    ],
  },
};

async function openPage(t, { width, height, touch = true, lang = "zh", collapsed = false, sideW = 268 }, hash = "#/collie") {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
    hasTouch: touch,
    isMobile: touch,
    locale: lang === "en" ? "en-US" : "zh-CN",
    colorScheme: "light",
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  t.after(() => context.close());
  const errors = [];
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context);
  await context.route("http://collie-test.local/demo.js", (route) => {
    const body = readFileSync(path.join(demoDir, "demo.js"), "utf8").replace(
      "return json({ slots: [demoHeaderStatusSlot()] });",
      `return json({ slots: ${JSON.stringify([LONG_QUOTA])} });`,
    );
    return route.fulfill({ status: 200, contentType: "application/javascript; charset=utf-8", body });
  });
  await context.addInitScript(({ lg, col, sw }) => {
    localStorage.setItem("duomu.lang", JSON.stringify(lg));
    localStorage.setItem("duomu.theme", JSON.stringify("light"));
    localStorage.removeItem("duomu.skin");
    if (col !== null) localStorage.setItem("duomu.sidebarCollapsed", String(col));
    if (sw !== null) localStorage.setItem("duomu.compactSideW", String(sw));
  }, { lg: lang, col: collapsed, sw: sideW });
  const page = await context.newPage();
  page.setDefaultTimeout(10000);
  page.on("pageerror", (err) => errors.push(err.message));
  await page.goto(demo + hash, { waitUntil: "networkidle" });
  t.after(() => assert.deepEqual(errors, [], "zero page errors"));
  return page;
}

async function seedDuomu(page, { lang = "zh", kind = "claude", where = ["macbook", "alias ccl5"], busy = false, pct = 23 } = {}) {
  await page.locator("#v-duomu > .d-head").waitFor({ state: "visible" });
  await page.locator("#duomu-hdr-slots .hs-trigger").waitFor({ state: "visible" });
  await page.evaluate(({ lg, kind, where, busy, pct }) => {
    const rk = document.querySelector("#router-kind");
    if (rk) rk.textContent = kind;
    const rw = document.querySelector("#router-where");
    if (rw) {
      rw.hidden = !where.length;
      rw.innerHTML = where.map((w) => `<span class="kind">${w}</span>`).join("");
    }
    const rs = document.querySelector("#router-status");
    if (rs) {
      rs.hidden = busy;
      if (!busy) rs.innerHTML = `<span class="dot idle"></span>${lg === "en" ? "Idle" : "空闲"}`;
    }
    const rm = document.querySelector("#router-model");
    if (rm) rm.textContent = lg === "en" ? "Opus 5.5 · Effort Medium" : "Opus 5.5 · 思考 中";
    const rq = document.querySelector("#router-queue");
    if (rq) rq.textContent = lg === "en" ? "2 running" : "2 个 Agent 在跑";
    const rc = document.querySelector("#router-ctx");
    if (rc) rc.innerHTML = `<span class="ctx-l">${lg === "en" ? "Context " : "上下文 "}</span>${pct}%<span class="ctx-n"> · 230k / 1000k</span>`;
  }, { lg: lang, kind, where, busy, pct });
  await page.waitForTimeout(50);
}

async function measureHeader(page, sel) {
  return page.evaluate((headerSel) => {
    const h = document.querySelector(headerSel);
    const vis = (el) => {
      if (!el || el.hidden) return false;
      const cs = getComputedStyle(el);
      if (cs.display === "none" || cs.visibility === "hidden") return false;
      const r = el.getBoundingClientRect();
      return r.width > 0 && r.height > 0;
    };
    const box = (el) => {
      if (!vis(el)) return null;
      const r = el.getBoundingClientRect();
      return { left: r.left, right: r.right, top: r.top, bottom: r.bottom, width: r.width, height: r.height };
    };
    const title = h.querySelector(".d-title");
    const name = h.querySelector(".d-name");
    const nameText = name?.firstElementChild;
    const meta = h.querySelector(".d-meta");
    const metaRect = meta?.getBoundingClientRect();
    const slots = h.querySelector("[data-hdr-slots]");
    const slotText = slots?.querySelector(".hs-mobile-t");
    const toggle = h.querySelector(":scope > .sidebar-toggle");
    const back = h.querySelector(":scope > .back");
    const rightBtns = [...h.querySelectorAll(":scope > .icon-btn:not(.back):not(.sidebar-toggle), :scope > .menu-wrap > .icon-btn")].filter(vis);
    const visibleBadges = [...(name?.querySelectorAll(".kind, .tag") || [])].filter(vis).map((el) => {
      const r = el.getBoundingClientRect();
      const nr = name.getBoundingClientRect();
      return {
        text: el.textContent.trim(),
        clipped: el.scrollWidth > el.clientWidth + 1 || r.right > nr.right + 0.5,
      };
    });
    const ctxEl = h.querySelector("#router-ctx, #d-ctx");
    const ctxN = ctxEl?.querySelector(".ctx-n");
    const cwdEl = h.querySelector("#d-cwd, #x-cwd");
    const ctxInfo = ctxEl && vis(ctxEl) ? {
      text: ctxEl.textContent.trim(),
      clipped: ctxEl.scrollWidth > ctxEl.clientWidth + 1 || (metaRect && ctxEl.getBoundingClientRect().right > metaRect.right + 0.5),
      ctxNVisible: vis(ctxN),
      ctxNClipped: vis(ctxN) ? (ctxN.scrollWidth > ctxN.clientWidth + 1 || (metaRect && ctxN.getBoundingClientRect().right > metaRect.right + 0.5)) : false,
    } : null;
    const cwdBox = box(cwdEl);
    const titleText = nameText?.textContent?.trim() || "";
    const titleTotalChars = [...titleText].length;
    let titleVisibleChars = titleTotalChars;
    if (nameText && titleTotalChars > 0 && nameText.scrollWidth > nameText.clientWidth + 1) {
      const walker = document.createTreeWalker(nameText, NodeFilter.SHOW_TEXT);
      const textNode = walker.nextNode();
      titleVisibleChars = 0;
      if (textNode) {
        const range = document.createRange();
        let off = 0;
        for (const ch of [...textNode.data]) {
          off += ch.length;
          range.setStart(textNode, 0);
          range.setEnd(textNode, off);
          if (range.getBoundingClientRect().width > nameText.clientWidth + 0.5) break;
          titleVisibleChars++;
        }
      }
    }
    const titleFontSize = nameText ? (parseFloat(getComputedStyle(nameText).fontSize) || 15) : 15;
    const slotCS = slots ? getComputedStyle(slots) : null;
    const slotTextCS = slotText ? getComputedStyle(slotText) : null;
    return {
      overflowX: document.documentElement.scrollWidth > window.innerWidth,
      head: box(h),
      title: box(title),
      name: box(name),
      nameTextClipped: nameText ? nameText.scrollWidth > nameText.clientWidth + 1 : false,
      titleTotalChars,
      titleVisibleChars,
      titleFontSize,
      meta: box(meta),
      metaLineHeight: meta ? (parseFloat(getComputedStyle(meta).lineHeight) || 18) : 18,
      metaFits: meta ? meta.scrollWidth <= meta.clientWidth + 1 : true,
      toggle: box(toggle),
      back: box(back),
      rightBtns: rightBtns.map((el) => ({ id: el.id || el.className, box: box(el) })),
      slots: box(slots),
      slotsBorderTop: slotCS ? parseFloat(slotCS.borderTopWidth) : 0,
      slotText: slotText && vis(slotText) ? {
        text: slotText.textContent.trim(),
        box: box(slotText),
        lineHeight: parseFloat(slotTextCS.lineHeight) || 18,
        whiteSpace: slotTextCS.whiteSpace,
      } : null,
      visibleBadges,
      ctxInfo,
      cwdBox,
    };
  }, sel);
}

test("foldable 600-760 expanded keeps classic two-section header, whole-badge fallback, single-line meta preserving context %, and single-line quota", async (t) => {
  const cases = [
    { name: "710-268-zh", width: 710, sideW: 268, lang: "zh" },
    { name: "710-222-zh", width: 710, sideW: 222, lang: "zh" },
    { name: "710-330-zh", width: 710, sideW: 330, lang: "zh" },
    { name: "710-360-zh", width: 710, sideW: 360, lang: "zh" },
    { name: "710-268-en", width: 710, sideW: 268, lang: "en" },
    { name: "653-268-zh", width: 653, sideW: 268, lang: "zh" },
    { name: "600-222-zh", width: 600, sideW: 222, lang: "zh" },
    { name: "600-222-en", width: 600, sideW: 222, lang: "en" },
    { name: "760-268-zh", width: 760, sideW: 268, lang: "zh" },
  ];

  for (const c of cases) {
    const page = await openPage(t, { width: c.width, height: 780, touch: true, lang: c.lang, collapsed: false, sideW: c.sideW });
    await seedDuomu(page, { lang: c.lang });
    const m = await measureHeader(page, "#v-duomu > .d-head");

    assert.equal(m.overflowX, false, `${c.name}: zero horizontal overflow`);
    assert.ok(m.toggle && m.title && m.meta && m.slots && m.slotText, `${c.name}: core header parts visible`);
    assert.equal(m.rightBtns.length, 3, `${c.name}: 3 right action buttons visible`);
    assert.ok(m.toggle.top < m.title.bottom - 2 && m.title.top < m.toggle.bottom - 2, `${c.name}: toggle shares top row with title`);
    for (const btn of m.rightBtns) {
      assert.ok(btn.box.top < m.title.bottom - 2 && m.title.top < btn.box.bottom - 2, `${c.name}: ${btn.id} shares top row with title`);
      assert.equal(rectsOverlap(m.title, btn.box), false, `${c.name}: title must not overlap ${btn.id}`);
    }
    assert.equal(rectsOverlap(m.toggle, m.title), false, `${c.name}: toggle must not overlap title`);
    assert.ok(m.slots.top >= m.title.bottom - 1 && m.slots.top >= m.toggle.bottom - 1, `${c.name}: quota row sits below top row`);
    assert.ok(m.slotsBorderTop >= 0.5, `${c.name}: hairline divider separates quota row`);
    assert.ok(m.slots.width >= m.head.width - 36, `${c.name}: quota spans full header inner width`);
    assert.equal(m.slotText.whiteSpace, "nowrap", `${c.name}: quota text stays nowrap`);
    assert.ok(m.slotText.box.height <= m.slotText.lineHeight * 1.45, `${c.name}: quota stays single-line`);
    assert.ok(m.slotText.text.includes("5H") && m.slotText.text.includes("7D"), `${c.name}: 5H and 7D stay visible`);
    assert.equal(m.nameTextClipped, false, `${c.name}: Duomu title never clips`);
    for (const badge of m.visibleBadges) {
      assert.equal(badge.clipped, false, `${c.name}: badge "${badge.text}" must never clip mid-word`);
    }
    assert.ok(m.meta.height <= m.metaLineHeight * 1.45, `${c.name}: expanded meta stays single-line (h=${m.meta.height})`);
    assert.equal(m.metaFits, true, `${c.name}: expanded meta never slices text`);
    // P2: context % stays visible and unclipped across 600-760 and sidebar 222-360.
    assert.ok(m.ctxInfo && m.ctxInfo.text.includes("23%") && !m.ctxInfo.clipped, `${c.name}: context 23% stays visible and unclipped (${JSON.stringify(m.ctxInfo)})`);
  }
});

test("foldable trailing badges and meta auto-restore when sidebar narrows or collapses", async (t) => {
  const page = await openPage(t, { width: 710, height: 780, touch: true, lang: "zh", collapsed: false, sideW: 330 });
  await seedDuomu(page, { lang: "zh", kind: "claude", where: ["devsg", "alias ccx"] });
  const wide = await measureHeader(page, "#v-duomu > .d-head");
  assert.ok(wide.visibleBadges.length < 3 && wide.visibleBadges.every((b) => !b.clipped), "at sw=330 trailing badges hide whole");
  assert.ok(wide.ctxInfo && wide.ctxInfo.text.includes("23%") && !wide.ctxInfo.clipped, "at sw=330 context 23% stays visible");

  await page.evaluate(() => {
    document.querySelector(".app").style.setProperty("--compact-side-w", "222px");
  });
  await page.waitForTimeout(80);
  const narrow = await measureHeader(page, "#v-duomu > .d-head");
  assert.ok(narrow.visibleBadges.length >= wide.visibleBadges.length && narrow.visibleBadges.every((b) => !b.clipped), "narrowing sidebar restores badges without clipping");

  await page.locator("#v-duomu .sidebar-toggle").tap();
  await page.waitForTimeout(80);
  const collapsed = await measureHeader(page, "#v-duomu > .d-head");
  assert.deepEqual(collapsed.visibleBadges.map((b) => b.text), ["claude", "devsg", "alias ccx"], "collapsing sidebar restores all badges");
  assert.ok(collapsed.head.height <= 104, `collapsed foldable header stays compact 102px baseline (got ${collapsed.head.height})`);
});

function assertTitleReadable(m, tag) {
  assert.ok(m.title && m.title.width > 0, `${tag}: title visible`);
  const minChars = Math.min(m.titleTotalChars, 5);
  assert.ok(
    !m.nameTextClipped || m.titleVisibleChars >= minChars,
    `${tag}: title must show at least ${minChars} complete chars (got ${m.titleVisibleChars}/${m.titleTotalChars}, w=${Math.round(m.title.width)}, font=${m.titleFontSize}px)`,
  );
  assert.ok(
    m.title.width >= m.titleFontSize * 5,
    `${tag}: title box must stay at least 5em wide (got ${Math.round(m.title.width)}px vs 5em=${Math.round(m.titleFontSize * 5)}px)`,
  );
}

test("foldable #detail never slices token count (214k / 272k) mid-text and #v-ext/#detail protect titles", async (t) => {
  for (const vp of [
    { width: 600, sideW: 222, lang: "zh" },
    { width: 680, sideW: 222, lang: "zh", expectCwd: true },
    { width: 680, sideW: 268, lang: "zh", expectCwd: true },
    { width: 710, sideW: 222, lang: "zh" },
    { width: 710, sideW: 268, lang: "zh", expectCwd: true },
    { width: 710, sideW: 360, lang: "zh" },
    { width: 710, sideW: 268, lang: "en" },
    { width: 760, sideW: 268, lang: "zh" },
  ]) {
    const pane = await openPage(t, { width: vp.width, height: 780, touch: true, lang: vp.lang, collapsed: false, sideW: vp.sideW }, "#/p/w3%3Ap1");
    await pane.locator("#detail-hdr-slots .hs-trigger").waitFor({ state: "visible" });
    await pane.waitForTimeout(80);
    const pm = await measureHeader(pane, "#detail > .d-head");
    const ptag = `${vp.width}/${vp.sideW}/${vp.lang}/detail`;
    assert.equal(pm.overflowX, false, `${ptag}: zero overflow`);
    assertTitleReadable(pm, ptag);
    assert.ok(pm.slots && pm.slots.top >= pm.title.bottom - 1, `${ptag}: quota row below title`);
    assert.ok(pm.slotText && pm.slotText.box.height <= pm.slotText.lineHeight * 1.45, `${ptag}: quota single-line`);
    assert.ok(pm.ctxInfo && pm.ctxInfo.text.includes("78%") && !pm.ctxInfo.clipped, `${ptag}: #d-ctx 78% unclipped (${JSON.stringify(pm.ctxInfo)})`);
    assert.equal(pm.ctxInfo.ctxNClipped, false, `${ptag}: #d-ctx .ctx-n (214k / 272k) never slices mid-text (${JSON.stringify(pm.ctxInfo)})`);
    if (vp.expectCwd) assert.ok(pm.cwdBox && pm.cwdBox.width >= 36, `${ptag}: #d-cwd truncated path stays visible (got ${JSON.stringify(pm.cwdBox)})`);
    for (const badge of pm.visibleBadges) assert.equal(badge.clipped, false, `${ptag}: badge "${badge.text}" never clips mid-word`);

    // External session
    const ext = await openPage(t, { width: vp.width, height: 780, touch: true, lang: vp.lang, collapsed: false, sideW: vp.sideW }, "#/x/cd-2");
    await ext.locator("#ext-hdr-slots .hs-trigger").waitFor({ state: "visible" });
    await ext.waitForTimeout(80);
    const em = await measureHeader(ext, "#v-ext > .d-head");
    const etag = `${vp.width}/${vp.sideW}/${vp.lang}/ext`;
    assert.equal(em.overflowX, false, `${etag}: zero overflow`);
    assertTitleReadable(em, etag);
    assert.ok(em.slots && em.slots.top >= em.title.bottom - 1, `${etag}: quota row below title`);
    for (const badge of em.visibleBadges) assert.equal(badge.clipped, false, `${etag}: badge "${badge.text}" never clips mid-word`);
  }

  // External history (#/h/h2): hide #x-cwd whole when <5 chars fit (710/268), keep truncated path when >=5 chars fit (710/222, 710/360).
  for (const [sideW, expectCwd] of [[268, false], [222, true], [360, true]]) {
    const hist = await openPage(t, { width: 710, height: 780, touch: true, lang: "zh", collapsed: false, sideW }, "#/h/h2");
    await hist.locator("#ext-hdr-slots .hs-trigger").waitFor({ state: "visible" });
    await hist.waitForTimeout(80);
    const hm = await measureHeader(hist, "#v-ext > .d-head");
    assert.equal(Boolean(hm.cwdBox), expectCwd, `710/${sideW}/h2: #x-cwd visible=${expectCwd} (got ${JSON.stringify(hm.cwdBox)})`);
    assert.ok(hm.meta && hm.meta.height <= hm.metaLineHeight * 1.45, `710/${sideW}/h2: meta stays single-line`);
  }
});

test("non-session pages and collapsed foldable views keep baseline header heights unchanged", async (t) => {
  // Non-session pages at 710x780 (both collapsed and expanded) stay at 57px compact header height.
  for (const collapsed of [true, false]) {
    const page = await openPage(t, { width: 710, height: 780, touch: true, lang: "zh", collapsed, sideW: 268 }, "#/collie");
    await page.locator("#duomu-hdr-slots .hs-trigger").waitFor({ state: "visible" });
    if (collapsed) {
      const dm = await measureHeader(page, "#v-duomu > .d-head");
      assert.ok(Math.abs(dm.head.height - 102) <= 2, `710 collapsed duomu header keeps 102px baseline (got ${dm.head.height})`);
    }
    for (const [hash, sel] of [
      ["#/auto", "#v-auto > .d-head"],
      ["#/devices", "#v-devices > .d-head"],
      ["#/settings", "#v-settings > .d-head"],
      ["#/changelog", "#v-changelog > .d-head"],
    ]) {
      await page.evaluate((h) => { location.hash = h; }, hash);
      await page.locator(sel).waitFor({ state: "visible" });
      await page.waitForTimeout(60);
      const h = await page.locator(sel).evaluate((el) => el.getBoundingClientRect().height);
      assert.ok(h <= 58, `${hash} (${collapsed ? "collapsed" : "expanded"}) keeps 57px baseline height (got ${h})`);
    }
  }

  // Non-target devices: phone 390, tablet 1024, desktop 700 and 1440.
  const phone = await openPage(t, { width: 390, height: 844, touch: true, collapsed: null, sideW: null });
  await seedDuomu(phone);
  const pm = await measureHeader(phone, "#v-duomu > .d-head");
  assert.equal(pm.toggle, null, "phone 390 keeps sidebar-toggle hidden");
  assert.ok(pm.slots && pm.slots.top >= pm.title.bottom - 1, "phone 390 keeps bottom quota row");

  const tab = await openPage(t, { width: 1024, height: 768, touch: true, collapsed: null, sideW: null });
  await seedDuomu(tab);
  const tm = await measureHeader(tab, "#v-duomu > .d-head");
  assert.equal(tm.toggle, null, "tablet 1024 keeps sidebar-toggle hidden");
  assert.ok(tm.slots && tm.slots.top < tm.title.bottom, "tablet 1024 keeps inline quota");

  const pc700 = await openPage(t, { width: 700, height: 900, touch: false, collapsed: false, sideW: null });
  await seedDuomu(pc700);
  const d700 = await measureHeader(pc700, "#v-duomu > .d-head");
  assert.ok(d700.toggle && d700.toggle.top >= d700.title.bottom - 1, "desktop 700 mouse keeps its existing stacked layout");

  const pc1440 = await openPage(t, { width: 1440, height: 900, touch: false, collapsed: false, sideW: null });
  await seedDuomu(pc1440);
  const d1440 = await measureHeader(pc1440, "#v-duomu > .d-head");
  assert.ok(d1440.slots && d1440.slots.top < d1440.title.bottom, "desktop 1440 keeps inline quota");
});

test("foldable #v-duomu hides model whole (never Opu...) and prioritizes error/paused states over normal meta across 600-760 and 130% text", async (t) => {
  // 1. Model name must never shrink with ellipsis ("Opu..."); when tight it hides whole.
  for (const vp of [
    { width: 710, sideW: 222, lang: "zh" },
    { width: 710, sideW: 268, lang: "zh" },
    { width: 760, sideW: 268, lang: "zh" },
    { width: 710, sideW: 268, lang: "en" },
  ]) {
    const page = await openPage(t, { width: vp.width, height: 780, touch: true, lang: vp.lang, collapsed: false, sideW: vp.sideW });
    await seedDuomu(page, { lang: vp.lang });
    const mod = await page.evaluate(() => {
      const m = document.querySelector("#v-duomu .d-meta");
      const el = document.querySelector("#router-model");
      const vis = el && getComputedStyle(el).display !== "none" && el.getBoundingClientRect().width > 0;
      const mr = m.getBoundingClientRect();
      const er = el.getBoundingClientRect();
      return {
        vis,
        clipped: vis && (el.scrollWidth > el.clientWidth + 1 || er.right > mr.right + 0.5),
        metaSingleLine: mr.height <= (parseFloat(getComputedStyle(m).lineHeight) || 18) * 1.45,
      };
    });
    assert.equal(mod.clipped, false, `${vp.width}/${vp.sideW}/${vp.lang}: #router-model must hide whole instead of clipping`);
    assert.equal(mod.metaSingleLine, true, `${vp.width}/${vp.sideW}/${vp.lang}: meta stays single-line`);
  }

  // 2. Normal drop order: model -> worker count -> idle -> restart hint (preserving problem states last).
  const orderPage = await openPage(t, { width: 710, height: 780, touch: true, lang: "en", collapsed: false, sideW: 268 });
  await seedDuomu(orderPage, { lang: "en" });
  const orderCheck = await orderPage.evaluate(async () => {
    const q = (s) => document.querySelector("#v-duomu " + s);
    const vis = (s) => {
      const el = q(s);
      return Boolean(el && !el.hidden && getComputedStyle(el).display !== "none" && el.getBoundingClientRect().width > 0);
    };
    q("#router-apply").hidden = false;
    await new Promise((r) => setTimeout(r, 60));
    const at268 = { model: vis("#router-model"), queue: vis("#router-queue"), status: vis("#router-status"), apply: vis("#router-apply"), ctx: vis("#router-ctx") };
    document.querySelector(".app").style.setProperty("--compact-side-w", "360px");
    await new Promise((r) => setTimeout(r, 60));
    const at360 = { model: vis("#router-model"), queue: vis("#router-queue"), status: vis("#router-status"), apply: vis("#router-apply"), ctx: vis("#router-ctx") };
    return { at268, at360 };
  });
  assert.equal(orderCheck.at268.model, false, "en 710/268: model drops first");
  assert.equal(orderCheck.at268.queue, false, "en 710/268: worker count drops before restart hint & context");
  assert.equal(orderCheck.at268.apply, true, "en 710/268: restart hint stays when idle/workers drop");
  assert.equal(orderCheck.at360.status, false, "en 710/360: idle drops before context");
  assert.equal(orderCheck.at360.apply, false, "en 710/360: restart hint drops before context");
  assert.equal(orderCheck.at360.ctx, true, "en 710/360: context stays when normal items drop");

  // 3. Problem states ("已耗尽"/"Quota exhausted" & "已暂停投递"/"Delivery paused") stay visible across 600-760, 222/268/360, zh/en, and 130% text.
  for (const c of [
    { width: 600, sideW: 222, lang: "zh", zoom: 1.3 },
    { width: 600, sideW: 268, lang: "zh", zoom: 1.3 },
    { width: 600, sideW: 360, lang: "zh", zoom: 1.3 },
    { width: 710, sideW: 268, lang: "zh", zoom: 1.3 },
    { width: 710, sideW: 360, lang: "zh", zoom: 1.3 },
    { width: 760, sideW: 360, lang: "zh", zoom: 1.0 },
    { width: 600, sideW: 222, lang: "en", zoom: 1.3 },
    { width: 710, sideW: 360, lang: "en", zoom: 1.3 },
    { width: 760, sideW: 268, lang: "en", zoom: 1.0 },
  ]) {
    const page = await openPage(t, { width: c.width, height: 780, touch: true, lang: c.lang, collapsed: false, sideW: c.sideW });
    await seedDuomu(page, { lang: c.lang });
    if (c.zoom > 1) {
      await page.addStyleTag({
        content: `:root,body{--fs-micro:${10 * c.zoom}px!important;--fs-tiny:${11 * c.zoom}px!important;--fs-small:${12 * c.zoom}px!important;--fs-meta:${13 * c.zoom}px!important;--fs-body:${14 * c.zoom}px!important;--fs-lead:${16 * c.zoom}px!important;--fs-title:${20 * c.zoom}px!important}`,
      });
    }
    const res = await page.evaluate(async (lg) => {
      const q = (s) => document.querySelector("#v-duomu " + s);
      const run = async (statusTxt, queueTxt, applyOn) => {
        const st = q("#router-status");
        st.hidden = !statusTxt;
        st.className = "status " + (statusTxt && statusTxt !== "空闲" && statusTxt !== "Idle" ? "error" : "idle");
        st.innerHTML = statusTxt ? `<span class="dot ${statusTxt !== "空闲" && statusTxt !== "Idle" ? "error" : "idle"}"></span>${statusTxt}` : "";
        q("#router-queue").textContent = queueTxt;
        q("#router-apply").hidden = !applyOn;
        await new Promise((r) => setTimeout(r, 50));
        const meta = q(".d-meta"), mr = meta.getBoundingClientRect();
        const vis = (el) => Boolean(el && !el.hidden && getComputedStyle(el).display !== "none" && el.getBoundingClientRect().width > 0);
        const slots = q("#duomu-hdr-slots").getBoundingClientRect();
        const title = q(".d-title").getBoundingClientRect();
        return {
          statusVis: vis(st),
          queueVis: vis(q("#router-queue")),
          metaH: mr.height,
          metaLH: parseFloat(getComputedStyle(meta).lineHeight) || 18,
          twoSection: slots.top >= title.bottom - 1,
        };
      };
      const ex = lg === "en" ? "Quota exhausted" : "已耗尽";
      const pa = lg === "en" ? "Delivery paused" : "已暂停投递";
      const idle = lg === "en" ? "Idle" : "空闲";
      return {
        exhaustedOnly: await run(ex, "", true),
        pausedWithIdle: await run(idle, pa, true),
        bothProblem: lg === "zh" ? await run(ex, pa, true) : null,
      };
    }, c.lang);
    const tag = `${c.width}/${c.sideW}/${c.lang}/x${c.zoom}`;
    assert.equal(res.exhaustedOnly.statusVis, true, `${tag}: exhausted status stays visible`);
    assert.ok(res.exhaustedOnly.metaH <= res.exhaustedOnly.metaLH * 1.45 && res.exhaustedOnly.twoSection, `${tag}: exhausted keeps single-line two-section header`);
    assert.equal(res.pausedWithIdle.queueVis, true, `${tag}: delivery paused stays visible over idle/restart`);
    assert.ok(res.pausedWithIdle.metaH <= res.pausedWithIdle.metaLH * 1.45 && res.pausedWithIdle.twoSection, `${tag}: paused keeps single-line two-section header`);
    if (res.bothProblem) {
      assert.equal(res.bothProblem.statusVis && res.bothProblem.queueVis, true, `${tag}: zh keeps both exhausted and delivery paused visible`);
    }
  }
});
