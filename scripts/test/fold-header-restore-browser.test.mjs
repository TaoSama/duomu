// Headless Chromium E2E regressions for restored classic two-section foldable
// header (600px-760px coarse touch):
// - Expanded split view keeps top row [sidebar-toggle, title+meta, actions] and
//   bottom full-width single-line quota row below a hairline divider (no 3-row
//   d2b151df reorder), matching 761px across the 760/761 boundary.
// - Overflow drops trailing header badges whole (never mid-word clipping like
//   "clau...") and restores them automatically when the sidebar narrows/collapses;
//   #v-duomu meta stays single-line with trailing ellipsis when expanded.
// - #v-ext and #detail stay collision-free across 600-760px and sidebar 222-360px
//   (including long badges, long quota, zh/en, mode-seg, and zero overlap between
//   .sidebar-toggle and .back).
// - Non-target viewports (phone 390, 761-1000 touch, 1024+ tablet, desktop
//   700/1440) keep their existing layouts unchanged.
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
    compact: "Claude 3/3 · 5H 65% · 7D 88% · 今日 434.74M · 缓存 94.8%",
    items: [
      { label: "Claude", value: "3/3" },
      { label: "5H", value: "65%", percent: 65 },
      { label: "7D", value: "88%", percent: 88 },
      { label: "今日", value: "434.74M" },
      { label: "缓存", value: "94.8%" },
    ],
  },
};

async function openPage(t, { width, height, touch = true, lang = "zh", collapsed = false, sideW = 251 }, hash = "#/collie") {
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
  await context.addInitScript(({ lg, col, sw, quota }) => {
    localStorage.setItem("duomu.lang", JSON.stringify(lg));
    localStorage.setItem("duomu.theme", JSON.stringify("light"));
    localStorage.removeItem("duomu.skin");
    if (col !== null) localStorage.setItem("duomu.sidebarCollapsed", String(col));
    if (sw !== null) localStorage.setItem("duomu.compactSideW", String(sw));
    const origFetch = window.fetch;
    window.fetch = async (input, init) => {
      const url = typeof input === "string" ? input : input?.url || "";
      if (url.includes("/api/ext/header-status")) {
        return new Response(JSON.stringify({ slots: [quota] }), {
          status: 200,
          headers: { "content-type": "application/json" },
        });
      }
      return origFetch(input, init);
    };
  }, { lg: lang, col: collapsed, sw: sideW, quota: LONG_QUOTA });
  const page = await context.newPage();
  page.setDefaultTimeout(5000);
  page.on("pageerror", (err) => errors.push(err.message));
  await page.goto(demo + hash, { waitUntil: "networkidle" });
  t.after(() => assert.deepEqual(errors, [], "zero page errors"));
  return page;
}

async function seedDuomu(page, { lang = "zh", kind = "claude", where = ["devsg", "alias ccx"], busy = true } = {}) {
  await page.locator("#v-duomu > .d-head").waitFor({ state: "visible" });
  await page.locator("#duomu-hdr-slots .hs-trigger").waitFor({ state: "visible" });
  await page.evaluate(({ lg, kind, where, busy }) => {
    const rk = document.querySelector("#router-kind");
    if (rk) rk.textContent = kind;
    const rw = document.querySelector("#router-where");
    if (rw) {
      rw.hidden = !where.length;
      rw.innerHTML = where.map((w) => `<span class="kind">${w}</span>`).join("");
    }
    const rs = document.querySelector("#router-status");
    if (rs) rs.hidden = busy;
    const rm = document.querySelector("#router-model");
    if (rm) rm.textContent = lg === "en" ? "Opus 5.6 · Effort high" : "Opus 5.6 · 思考 高";
    const rq = document.querySelector("#router-queue");
    if (rq) rq.textContent = lg === "en" ? "24 agents running" : "24 个 Agent 在跑";
    const rc = document.querySelector("#router-ctx");
    if (rc) rc.innerHTML = `<span class="ctx-l">${lg === "en" ? "Context " : "上下文 "}</span>81%`;
  }, { lg: lang, kind, where, busy });
  await page.waitForTimeout(40);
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
    const slots = h.querySelector("[data-hdr-slots]");
    const slotText = slots?.querySelector(".hs-mobile-t");
    const toggle = h.querySelector(":scope > .sidebar-toggle");
    const back = h.querySelector(":scope > .back");
    const seg = h.querySelector(":scope > .seg");
    const rightBtns = [...h.querySelectorAll(":scope > .icon-btn:not(.back):not(.sidebar-toggle), :scope > .menu-wrap > .icon-btn")].filter(vis);
    const visibleBadges = [...(name?.querySelectorAll(".kind, .tag") || [])].filter(vis).map((el) => {
      const r = el.getBoundingClientRect();
      const nr = name.getBoundingClientRect();
      return {
        text: el.textContent.trim(),
        clipped: el.scrollWidth > el.clientWidth + 1 || r.right > nr.right + 0.5,
      };
    });
    const slotCS = slots ? getComputedStyle(slots) : null;
    const slotTextCS = slotText ? getComputedStyle(slotText) : null;
    return {
      overflowX: document.documentElement.scrollWidth > window.innerWidth,
      head: box(h),
      title: box(title),
      name: box(name),
      nameText: box(nameText),
      nameTextClipped: nameText ? nameText.scrollWidth > nameText.clientWidth + 1 : false,
      meta: box(meta),
      metaLineHeight: meta ? (parseFloat(getComputedStyle(meta).lineHeight) || 18) : 18,
      toggle: box(toggle),
      back: box(back),
      seg: box(seg),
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
    };
  }, sel);
}

test("foldable 600-760 expanded keeps classic two-section header, whole-badge fallback, single-line meta and quota, and matches 761", async (t) => {
  const cases = [
    { name: "710-251-zh", width: 710, sideW: 251, lang: "zh" },
    { name: "710-222-zh", width: 710, sideW: 222, lang: "zh" },
    { name: "710-268-zh", width: 710, sideW: 268, lang: "zh" },
    { name: "710-330-zh", width: 710, sideW: 330, lang: "zh" },
    { name: "710-360-zh", width: 710, sideW: 360, lang: "zh" },
    { name: "710-251-en", width: 710, sideW: 251, lang: "en" },
    { name: "600-222-zh", width: 600, sideW: 222, lang: "zh" },
    { name: "600-222-en", width: 600, sideW: 222, lang: "en" },
    { name: "760-251-zh", width: 760, sideW: 251, lang: "zh" },
  ];

  const byName = {};
  for (const c of cases) {
    const page = await openPage(t, { width: c.width, height: 780, touch: true, lang: c.lang, collapsed: false, sideW: c.sideW });
    await seedDuomu(page, { lang: c.lang });
    const m = await measureHeader(page, "#v-duomu > .d-head");
    byName[c.name] = m;

    assert.equal(m.overflowX, false, `${c.name}: zero horizontal overflow`);
    assert.ok(m.toggle && m.title && m.meta && m.slots && m.slotText, `${c.name}: core header parts visible`);
    assert.equal(m.rightBtns.length, 3, `${c.name}: 3 right action buttons visible`);
    // Top row: sidebar toggle, title, and 3 right buttons share the same top band.
    assert.ok(m.toggle.top < m.title.bottom - 2 && m.title.top < m.toggle.bottom - 2, `${c.name}: toggle shares top row with title`);
    for (const btn of m.rightBtns) {
      assert.ok(btn.box.top < m.title.bottom - 2 && m.title.top < btn.box.bottom - 2, `${c.name}: ${btn.id} shares top row with title`);
      assert.equal(rectsOverlap(m.title, btn.box), false, `${c.name}: title must not overlap ${btn.id}`);
    }
    assert.equal(rectsOverlap(m.toggle, m.title), false, `${c.name}: toggle must not overlap title`);
    // Bottom row: hairline divider + full-width single-line quota below top row.
    assert.ok(m.slots.top >= m.title.bottom - 1, `${c.name}: quota row sits below title`);
    assert.ok(m.slots.top >= m.toggle.bottom - 1, `${c.name}: quota row sits below sidebar toggle`);
    assert.ok(m.slotsBorderTop >= 0.5, `${c.name}: hairline divider separates quota row`);
    assert.ok(m.slots.width >= m.head.width - 36, `${c.name}: quota spans full header inner width`);
    assert.equal(m.slotText.whiteSpace, "nowrap", `${c.name}: quota text stays nowrap`);
    assert.ok(m.slotText.box.height <= m.slotText.lineHeight * 1.45, `${c.name}: quota stays single-line`);
    assert.ok(m.slotText.text.includes("5H") && m.slotText.text.includes("7D"), `${c.name}: 5H and 7D stay visible`);
    // Title intact, zero mid-word badge clipping, single-line meta.
    assert.equal(m.nameTextClipped, false, `${c.name}: Duomu title never clips`);
    for (const badge of m.visibleBadges) {
      assert.equal(badge.clipped, false, `${c.name}: badge "${badge.text}" must never clip mid-word`);
    }
    assert.ok(m.meta.height <= m.metaLineHeight * 1.45, `${c.name}: expanded meta stays single-line (h=${m.meta.height})`);
  }

  // 760 and 761 parity across the breakpoint boundary.
  const page761 = await openPage(t, { width: 761, height: 780, touch: true, lang: "zh", collapsed: false, sideW: 251 });
  await seedDuomu(page761, { lang: "zh" });
  const m761 = await measureHeader(page761, "#v-duomu > .d-head");
  const m760 = byName["760-251-zh"];
  assert.ok(Math.abs(m760.head.height - m761.head.height) <= 1, `760/761 head height matches (${m760.head.height} vs ${m761.head.height})`);
  assert.ok(Math.abs(m760.slots.top - m761.slots.top) <= 1, `760/761 quota row top matches (${m760.slots.top} vs ${m761.slots.top})`);
  assert.ok(Math.abs(m760.toggle.top - m761.toggle.top) <= 1, `760/761 toggle top matches (${m760.toggle.top} vs ${m761.toggle.top})`);
});

test("foldable trailing badges auto-restore when sidebar narrows or collapses and handle ultra-long badges cleanly", async (t) => {
  const page = await openPage(t, { width: 710, height: 780, touch: true, lang: "zh", collapsed: false, sideW: 330 });
  await seedDuomu(page, { lang: "zh", kind: "claude", where: ["devsg", "alias ccx"] });
  const wide = await measureHeader(page, "#v-duomu > .d-head");
  assert.deepEqual(wide.visibleBadges.map((b) => b.text), ["claude"], "at sw=330 trailing machine/alias badges hide whole");

  // Narrow sidebar to 222 -> devsg restores automatically without mid-word clipping.
  await page.evaluate(() => {
    document.querySelector(".app").style.setProperty("--compact-side-w", "222px");
  });
  await page.waitForTimeout(80);
  const narrow = await measureHeader(page, "#v-duomu > .d-head");
  assert.deepEqual(narrow.visibleBadges.map((b) => b.text), ["claude", "devsg"], "narrowing sidebar restores devsg badge");
  assert.ok(narrow.visibleBadges.every((b) => !b.clipped), "restored badges stay unclipped");

  // Collapse sidebar -> all three badges return automatically.
  await page.locator("#v-duomu .sidebar-toggle").tap();
  await page.waitForTimeout(80);
  const collapsed = await measureHeader(page, "#v-duomu > .d-head");
  assert.deepEqual(collapsed.visibleBadges.map((b) => b.text), ["claude", "devsg", "alias ccx"], "collapsing sidebar restores all badges");
  assert.ok(collapsed.visibleBadges.every((b) => !b.clipped), "collapsed badges stay unclipped");

  // Re-expand and inject an ultra-long machine badge -> dropped whole instead of clipping.
  await page.locator("#v-duomu .sidebar-toggle").tap();
  await page.waitForTimeout(80);
  await seedDuomu(page, { lang: "zh", kind: "claude", where: ["ultra-long-production-workstation-cluster-01", "alias very-long-profile"] });
  const longM = await measureHeader(page, "#v-duomu > .d-head");
  assert.equal(longM.overflowX, false, "ultra-long badges cause zero overflow");
  assert.equal(longM.nameTextClipped, false, "Duomu title stays intact with ultra-long badges");
  assert.ok(longM.visibleBadges.every((b) => !b.clipped), "ultra-long badges never clip mid-word");
});

test("foldable #v-ext and #detail protect titles across 600-760 and eliminate sidebar-toggle/back overlap", async (t) => {
  for (const vp of [
    { width: 600, sideW: 222, lang: "zh" },
    { width: 600, sideW: 222, lang: "en" },
    { width: 710, sideW: 251, lang: "zh" },
    { width: 710, sideW: 330, lang: "zh" },
    { width: 760, sideW: 251, lang: "zh" },
  ]) {
    for (const [label, hash, sel] of [
      ["ext", "#/x/x1", "#v-ext > .d-head"],
      ["detail", "#/p/w6%3Ap1%40macbook", "#detail > .d-head"],
    ]) {
      const page = await openPage(t, { width: vp.width, height: 780, touch: true, lang: vp.lang, collapsed: false, sideW: vp.sideW }, hash);
      await page.locator(sel).waitFor({ state: "visible" });
      await page.waitForTimeout(60);
      const m = await measureHeader(page, sel);
      const tag = `${vp.width}/${vp.sideW}/${vp.lang}/${label}`;
      assert.equal(m.overflowX, false, `${tag}: zero overflow`);
      assert.ok(m.toggle && m.back && m.title, `${tag}: toggle, back, and title visible`);
      assert.equal(rectsOverlap(m.toggle, m.back), false, `${tag}: sidebar-toggle and back must not overlap (${m.toggle.right} vs ${m.back.left})`);
      assert.ok(m.toggle.width >= 43.9 && m.back.width >= 43.9, `${tag}: toggle and back keep 44px touch targets`);
      assert.ok(m.title.width >= 110, `${tag}: title never gets crushed (w=${m.title.width})`);
      assert.ok(m.slots && m.slots.top >= m.title.bottom - 1, `${tag}: quota row sits below title`);
      assert.ok(m.slotText && m.slotText.box.height <= m.slotText.lineHeight * 1.45, `${tag}: quota stays single-line`);
      for (const badge of m.visibleBadges) {
        assert.equal(badge.clipped, false, `${tag}: badge "${badge.text}" never clips mid-word`);
      }
      for (const btn of m.rightBtns) {
        assert.equal(rectsOverlap(m.title, btn.box), false, `${tag}: title must not overlap ${btn.id}`);
      }
    }
  }
});

test("non-target viewports keep existing layouts: phone 390, tablet 1024, desktop 700 and 1440", async (t) => {
  // Phone 390x844: sidebar-toggle hidden, back visible, two-section quota.
  const phone = await openPage(t, { width: 390, height: 844, touch: true, collapsed: null, sideW: null });
  await seedDuomu(phone);
  const pm = await measureHeader(phone, "#v-duomu > .d-head");
  assert.equal(pm.toggle, null, "phone 390 keeps sidebar-toggle hidden");
  assert.ok(pm.slots && pm.slots.top >= pm.title.bottom - 1, "phone 390 keeps bottom quota row");

  // Tablet 1024x768 touch: inline quota, sidebar-toggle hidden.
  const tab = await openPage(t, { width: 1024, height: 768, touch: true, collapsed: null, sideW: null });
  await seedDuomu(tab);
  const tm = await measureHeader(tab, "#v-duomu > .d-head");
  assert.equal(tm.toggle, null, "tablet 1024 keeps sidebar-toggle hidden");
  assert.ok(tm.slots && tm.slots.top < tm.title.bottom, "tablet 1024 keeps inline quota");

  // Desktop 700x900 mouse: keeps existing desktop narrow split stacked layout unchanged.
  const pc700 = await openPage(t, { width: 700, height: 900, touch: false, collapsed: false, sideW: null });
  await seedDuomu(pc700);
  const d700 = await measureHeader(pc700, "#v-duomu > .d-head");
  assert.ok(d700.toggle && d700.toggle.top >= d700.title.bottom - 1, "desktop 700 mouse keeps its existing stacked layout");

  // Desktop 1440x900 mouse: inline desktop quota bar.
  const pc1440 = await openPage(t, { width: 1440, height: 900, touch: false, collapsed: false, sideW: null });
  await seedDuomu(pc1440);
  const d1440 = await measureHeader(pc1440, "#v-duomu > .d-head");
  assert.ok(d1440.slots && d1440.slots.top < d1440.title.bottom, "desktop 1440 keeps inline quota");
});
