// Browser geometry regressions for foldable unfolded (680/710/820) and phone
// drawer (390) sidebar/header compaction, plus 1024/1440 desktop/tablet guards.
import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { createRequire } from "node:module";
import path from "node:path";
import { after, before, test } from "node:test";
import { demoDir } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);
const origin = "http://collie-sidebar-leftovers.local";
const MIME = {
  html: "text/html; charset=utf-8",
  js: "text/javascript; charset=utf-8",
  css: "text/css; charset=utf-8",
  svg: "image/svg+xml",
  png: "image/png",
  woff2: "font/woff2",
};

const QUOTA_SLOT = {
  id: "usage",
  label: "Claude 额度",
  icon_url: "icon.svg",
  state: "ready",
  status: {
    title: "Claude 额度",
    compact: "Claude 3/3 · 5H 90% · 7D 92% · 今日 3.12B · 缓存 97.7%",
    items: [
      { label: "Claude", value: "3/3" },
      { label: "5H", value: "90%", percent: 90 },
      { label: "7D", value: "92%", percent: 92 },
      { label: "今日", value: "3.12B" },
      { label: "缓存", value: "97.7%" },
    ],
    sections: [
      {
        title: "Claude",
        rows: [
          {
            label: "Primary",
            meters: [
              { label: "5H", value: "90%", percent: 90 },
              { label: "7D", value: "92%", percent: 92 },
              { label: "今日", value: "3.12B" },
              { label: "缓存", value: "97.7%" },
            ],
          },
        ],
      },
    ],
  },
};

let browser;
let cachedDemoJs = "";

before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  cachedDemoJs = await readFile(path.join(demoDir, "demo.js"), "utf8");
  const { chromium } = require(playwright);
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await chromium.launch(options);
});

after(async () => { await browser?.close(); });

function buildPatchedDemo({ extraMachines = true, longProject = true } = {}) {
  let body = cachedDemoJs.replace(
    "return json({ slots: [demoHeaderStatusSlot()] });",
    `return json({ slots: ${JSON.stringify([QUOTA_SLOT])} });`,
  );
  if (extraMachines) {
    body = body.replace(
      "const machines = [",
      `const machines = [
        { name: "workstation", online: true, os: "linux", arch: "amd64", host: "workstation" },
        { name: "studio-arm", online: true, os: "darwin", arch: "arm64", host: "studio-arm" },
        { name: "build-vm-01", online: true, os: "linux", arch: "amd64", host: "build-vm-01" },
        { name: "edge-runner", online: true, os: "linux", arch: "arm64", host: "edge-runner" },`,
    );
  }
  if (longProject) {
    body = body.replace(
      'cwd: "/Users/me/code/shop-api"',
      'cwd: "/Users/me/code/enterprise-analytics-dashboard-monorepo"',
    );
  }
  return body;
}

async function openDemo(t, { width, height, mobile = true, lang = "zh", compactSideW = 0 } = {}) {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: mobile ? 2 : 1,
    isMobile: mobile,
    hasTouch: mobile,
    locale: lang === "en" ? "en-US" : "zh-CN",
    colorScheme: "light",
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  t.after(() => context.close());
  const errors = [];
  const demoBody = buildPatchedDemo();
  await context.route("**/*", async (route) => {
    const url = new URL(route.request().url());
    if (url.origin !== origin) return route.abort();
    const rel = url.pathname.slice(1) || "index.html";
    if (rel === "demo.js") return route.fulfill({ contentType: MIME.js, body: demoBody });
    const contentType = MIME[rel.split(".").pop()];
    if (!contentType || rel.includes("..")) return route.fulfill({ status: 404 });
    try {
      return route.fulfill({ contentType, body: await readFile(path.join(demoDir, rel)) });
    } catch {
      return route.fulfill({ status: 404 });
    }
  });
  await context.addInitScript(({ lg, csw }) => {
    localStorage.setItem("duomu.lang", JSON.stringify(lg));
    localStorage.setItem("duomu.theme", JSON.stringify("light"));
    localStorage.removeItem("duomu.skin");
    localStorage.removeItem("duomu.sideW");
    localStorage.removeItem("duomu.sideCollapsed");
    if (csw) localStorage.setItem("duomu.compactSideW", JSON.stringify(csw));
    else localStorage.removeItem("duomu.compactSideW");
  }, { lg: lang, csw: compactSideW });

  const page = await context.newPage();
  page.setDefaultTimeout(5000);
  page.on("pageerror", (err) => errors.push(err.message));
  await page.goto(origin + "/#/collie", { waitUntil: "networkidle" });
  await page.locator("#v-duomu .hs-trigger").waitFor({ state: "visible" });
  if (!mobile || width >= 600) {
    await page.locator("#side-groups .group.proj").first().waitFor({ state: "visible" });
  }
  t.after(() => assert.deepEqual(errors, [], "zero page errors"));
  return page;
}

function measureButtonGeometryExpr() {
  return `((el) => {
    const r = el.getBoundingClientRect();
    let hitLeft = r.left, hitRight = r.right, hitTop = r.top, hitBottom = r.bottom;
    const af = getComputedStyle(el, "::after");
    if (af.content && af.content !== "none" && af.position === "absolute") {
      const top = parseFloat(af.top);
      const left = parseFloat(af.left);
      const w = parseFloat(af.width);
      const h = parseFloat(af.height);
      if (Number.isFinite(top) && Number.isFinite(left) && Number.isFinite(w) && Number.isFinite(h)) {
        const aLeft = r.left + left;
        const aTop = r.top + top;
        hitLeft = Math.min(hitLeft, aLeft);
        hitRight = Math.max(hitRight, aLeft + w);
        hitTop = Math.min(hitTop, aTop);
        hitBottom = Math.max(hitBottom, aTop + h);
      }
    }
    return {
      id: el.id || el.className,
      left: r.left, right: r.right, top: r.top, bottom: r.bottom,
      width: r.width, height: r.height,
      cx: r.left + r.width / 2, cy: r.top + r.height / 2,
      hitLeft, hitRight, hitTop, hitBottom,
      hitW: hitRight - hitLeft, hitH: hitBottom - hitTop,
    };
  })`;
}

function assertCompactTouchRow(btns, label, { maxCenterGap = null } = {}) {
  assert.ok(btns.length >= 2, `${label}: expected >= 2 buttons, got ${btns.length}`);
  const sorted = [...btns].sort((a, b) => a.left - b.left);
  for (const b of sorted) {
    assert.ok(b.width >= 31.5 && b.width <= 34.5 && b.height >= 31.5 && b.height <= 34.5,
      `${label} ${b.id}: visible box stays 32-34px (got ${b.width.toFixed(1)}x${b.height.toFixed(1)})`);
    assert.ok(b.hitH >= 43.5, `${label} ${b.id}: touch hit height >= 44px via outer ::after (got ${b.hitH.toFixed(1)})`);
  }
  for (let i = 1; i < sorted.length; i++) {
    const prev = sorted[i - 1], cur = sorted[i];
    assert.ok(prev.hitRight <= cur.hitLeft + 0.5,
      `${label}: adjacent hit areas must not overlap (${prev.id}.hitRight=${prev.hitRight.toFixed(1)} > ${cur.id}.hitLeft=${cur.hitLeft.toFixed(1)})`);
    if (maxCenterGap !== null) {
      const dist = cur.cx - prev.cx;
      assert.ok(dist <= maxCenterGap, `${label}: icon spacing stays compact (${prev.id}->${cur.id} center distance=${dist.toFixed(1)}px > ${maxCenterGap}px)`);
    }
  }
}

test("foldable unfolded (680/710/820, zh/en, min/default/max sidebar): issues 1-5 geometry assertions", async (t) => {
  const desktopPage = await openDemo(t, { width: 1440, height: 900, mobile: false, lang: "zh" });
  const desktopFilterH = await desktopPage.locator(".side-filter-row").evaluate((el) => el.getBoundingClientRect().height);

  const matrix = [
    { width: 680, height: 780, lang: "zh", sideWidths: [222, 0, 300] },
    { width: 710, height: 780, lang: "zh", sideWidths: [222, 0, 330] },
    { width: 710, height: 780, lang: "en", sideWidths: [222, 0, 330] },
    { width: 820, height: 900, lang: "zh", sideWidths: [222, 0, 360] },
    { width: 820, height: 900, lang: "en", sideWidths: [0] },
  ];

  for (const cfg of matrix) {
    for (const sideW of cfg.sideWidths) {
      const tag = `${cfg.width}-${cfg.lang}-sw${sideW || "def"}`;
      const page = await openDemo(t, { width: cfg.width, height: cfg.height, mobile: true, lang: cfg.lang, compactSideW: sideW });
      const btnGeom = measureButtonGeometryExpr();
      const m = await page.evaluate((fnSrc) => {
        const btnInfo = eval(fnSrc);
        const side = document.querySelector(".side").getBoundingClientRect();
        const field = document.querySelector(".side-search-field").getBoundingClientRect();
        const searchBtns = [...document.querySelectorAll(".side-search-row > .icon-btn")]
          .filter((el) => el.getBoundingClientRect().width > 0)
          .map(btnInfo);
        const filterRow = document.querySelector(".side-filter-row").getBoundingClientRect();
        const viewsEl = document.querySelector("#side-view");
        const chipsEl = document.querySelector("#side-only");
        const views = viewsEl.getBoundingClientRect();
        const chips = chipsEl.getBoundingClientRect();

        const projs = [...document.querySelectorAll("#side-groups > .group.proj:not(.lark-task-fold)")].map((g) => {
          const s = g.querySelector(":scope > summary");
          const h2 = s.querySelector("h2");
          const gname = h2.querySelector(".gname");
          const pm = h2.querySelector(".proj-machine");
          const acts = s.querySelector(".proj-acts");
          const actBtns = [...acts.querySelectorAll(".proj-act-btn")]
            .filter((el) => el.getBoundingClientRect().width > 0)
            .map(btnInfo);
          const sr = s.getBoundingClientRect();
          const h2r = h2.getBoundingClientRect();
          const gnr = gname.getBoundingClientRect();
          const pmr = pm ? pm.getBoundingClientRect() : null;
          const ar = acts.getBoundingClientRect();
          return {
            name: gname.textContent.trim(),
            summaryH: sr.height,
            h2H: h2r.height,
            h2Right: h2r.right,
            gnameCy: gnr.top + gnr.height / 2,
            pmCy: pmr ? pmr.top + pmr.height / 2 : null,
            actsLeft: ar.left,
            actsCy: ar.top + ar.height / 2,
            actsRight: ar.right,
            actBtns,
          };
        });

        const conn = document.querySelector("#conn").getBoundingClientRect();
        const footStatus = document.querySelector(".foot-status").getBoundingClientRect();
        const foot = document.querySelector(".side-foot").getBoundingClientRect();
        const footBtns = [...document.querySelectorAll(".side-foot .foot-actions .icon-btn")]
          .filter((el) => el.getBoundingClientRect().width > 0)
          .map(btnInfo);

        const qEl = document.querySelector("#duomu-hdr-slots .hs-mobile-t");
        const qCs = getComputedStyle(qEl);
        const qr = qEl.getBoundingClientRect();
        const qTrig = document.querySelector("#duomu-hdr-slots .hs-trigger").getBoundingClientRect();

        return {
          overflowX: document.documentElement.scrollWidth > innerWidth,
          sideW: side.width,
          sideRight: side.right,
          field: { left: field.left, right: field.right, top: field.top, bottom: field.bottom, width: field.width, cy: field.top + field.height / 2 },
          searchBtns,
          filterH: filterRow.height,
          views: { top: views.top, height: views.height, scrollW: viewsEl.scrollWidth, clientW: viewsEl.clientWidth, scrollH: viewsEl.scrollHeight, clientH: viewsEl.clientHeight },
          chips: { top: chips.top, height: chips.height, scrollW: chipsEl.scrollWidth, clientW: chipsEl.clientWidth, scrollH: chipsEl.scrollHeight, clientH: chipsEl.clientHeight },
          projs,
          conn: { left: conn.left, right: conn.right },
          footStatus: { left: footStatus.left, right: footStatus.right },
          foot: { top: foot.top, left: foot.left, right: foot.right },
          footBtns,
          quota: {
            height: qr.height,
            lineHeight: parseFloat(qCs.lineHeight) || 16,
            whiteSpace: qCs.whiteSpace,
            textOverflow: qCs.textOverflow,
            trigTop: qTrig.top,
            trigBottom: qTrig.bottom,
          },
        };
      }, btnGeom);

      assert.equal(m.overflowX, false, `${tag}: zero horizontal page overflow`);

      // Issue 1: Search field and 3 icons on the same single row, 32-34px visible, 44px non-overlapping hit.
      assert.equal(m.searchBtns.length, 3, `${tag}: 3 search row icon buttons visible`);
      assert.ok(m.field.width >= 60, `${tag}: search field keeps usable width (${m.field.width.toFixed(1)}px)`);
      for (const b of m.searchBtns) {
        assert.ok(Math.abs(b.cy - m.field.cy) <= 3,
          `${tag}: ${b.id} shares row with search field (btn cy=${b.cy.toFixed(1)}, field cy=${m.field.cy.toFixed(1)})`);
        assert.ok(b.right <= m.sideRight + 0.5, `${tag}: ${b.id} stays inside sidebar`);
      }
      assertCompactTouchRow(m.searchBtns, `${tag} search-row`);

      // Issue 2: Filter row stays single-row horizontally scrollable (same height as desktop).
      assert.ok(Math.abs(m.filterH - desktopFilterH) <= 2,
        `${tag}: filter row matches single desktop row height (${m.filterH.toFixed(1)} vs ${desktopFilterH})`);
      assert.ok(Math.abs(m.views.top - m.chips.top) <= 2, `${tag}: view and chip strips share one row`);
      assert.ok(m.views.scrollW > m.views.clientW, `${tag}: many machines scroll horizontally inside #side-view`);
      assert.ok(m.views.scrollH <= m.views.clientH + 1, `${tag}: #side-view has no vertical wrapping`);
      assert.ok(m.chips.scrollH <= m.chips.clientH + 1, `${tag}: #side-only has no vertical wrapping`);

      // Issue 3a: Project summaries stay single-line (no wrapped machine tags or dropped +/- actions).
      assert.ok(m.projs.length >= 2, `${tag}: project groups rendered`);
      for (const p of m.projs) {
        assert.ok(p.h2H <= 28, `${tag} [${p.name}]: h2 stays single line (height=${p.h2H.toFixed(1)})`);
        assert.ok(p.summaryH <= 48, `${tag} [${p.name}]: summary stays compact single row (height=${p.summaryH.toFixed(1)})`);
        assert.ok(Math.abs(p.actsCy - p.gnameCy) <= 4,
          `${tag} [${p.name}]: +/... stay level with project name (actsCy=${p.actsCy.toFixed(1)}, gnameCy=${p.gnameCy.toFixed(1)})`);
        if (p.pmCy !== null) {
          assert.ok(Math.abs(p.pmCy - p.gnameCy) <= 4,
            `${tag} [${p.name}]: machine tag stays on same line as project name (pmCy=${p.pmCy.toFixed(1)}, gnameCy=${p.gnameCy.toFixed(1)})`);
        }
        assert.ok(p.h2Right <= p.actsLeft + 0.5, `${tag} [${p.name}]: h2 never overlaps .proj-acts`);
        assert.ok(p.actsRight <= m.sideRight + 0.5, `${tag} [${p.name}]: .proj-acts stays inside sidebar`);
        assertCompactTouchRow(p.actBtns, `${tag} [${p.name}] proj-acts`);
      }

      // Issue 3b: Scrolled to bottom, the last project group is completely above .side-foot (zero bottom clipping).
      const bottomCheck = await page.evaluate(() => {
        const scroller = document.querySelector(".side-scroll");
        const groups = [...document.querySelectorAll("#side-groups > details.group")];
        const last = groups.at(-1);
        if (last) last.open = false;
        scroller.scrollTop = scroller.scrollHeight;
        const footTop = document.querySelector(".side-foot").getBoundingClientRect().top;
        const lastRect = last.querySelector(":scope > summary").getBoundingClientRect();
        const actsRect = last.querySelector(":scope > summary .proj-acts")?.getBoundingClientRect();
        return { footTop, lastBottom: lastRect.bottom, actsBottom: actsRect ? actsRect.bottom : lastRect.bottom };
      });
      assert.ok(bottomCheck.lastBottom <= bottomCheck.footTop + 0.5 && bottomCheck.actsBottom <= bottomCheck.footTop + 0.5,
        `${tag}: last project row clears footer when scrolled to bottom (${JSON.stringify(bottomCheck)})`);

      // Issue 4: Footer online status dot is clearly inset from the left screen edge.
      assert.ok(m.conn.left >= 8, `${tag}: footer green dot not flush/clipped at left edge (left=${m.conn.left.toFixed(1)})`);
      assert.ok(m.footStatus.left >= 0, `${tag}: .foot-status stays inside viewport (left=${m.footStatus.left.toFixed(1)})`);
      assertCompactTouchRow(m.footBtns, `${tag} side-foot`);

      // Issue 5: Header quota summary stays single line; tapping reveals full details in panel.
      assert.equal(m.quota.whiteSpace, "nowrap", `${tag}: quota summary stays single line (white-space: nowrap)`);
      assert.equal(m.quota.textOverflow, "ellipsis", `${tag}: quota summary uses ellipsis when tight`);
      assert.ok(m.quota.height <= m.quota.lineHeight * 1.45,
        `${tag}: quota summary renders as one line (height=${m.quota.height.toFixed(1)}, lh=${m.quota.lineHeight})`);

      if (sideW === 0 && cfg.width === 710) {
        await page.locator("#duomu-hdr-slots .hs-trigger").tap();
        const panel = page.locator("#duomu-hdr-slots .hs-panel");
        await panel.waitFor({ state: "visible" });
        const panelText = await panel.textContent();
        for (const token of ["5H", "90%", "7D", "92%", "3.12B", "97.7%"]) {
          assert.ok(panelText.includes(token), `${tag}: opened quota panel shows full detail "${token}"`);
        }
        await page.keyboard.press("Escape");
        await panel.waitFor({ state: "hidden" });
      }
    }
  }
});

test("phone drawer (390x844, zh/en): issues 6 & 7 compact icon spacing and tight group spacing", async (t) => {
  for (const lang of ["zh", "en"]) {
    const tag = `phone-390-${lang}`;
    const page = await openDemo(t, { width: 390, height: 844, mobile: true, lang });
    await page.locator("#v-duomu .back").tap();
    await page.locator("body.mob-drawer-open #session-sidebar").waitFor({ state: "visible" });
    await page.locator("#side-groups .group.proj").first().waitFor({ state: "visible" });
    await page.evaluate(() => {
      for (const g of document.querySelectorAll("#side-groups > details.group")) g.open = false;
    });

    const btnGeom = measureButtonGeometryExpr();
    const m = await page.evaluate((fnSrc) => {
      const btnInfo = eval(fnSrc);
      const headBtns = [...document.querySelectorAll(".side-head-actions > button")]
        .filter((el) => el.getBoundingClientRect().width > 0)
        .map(btnInfo);
      const searchBtns = [...document.querySelectorAll(".side-search-row > .icon-btn")]
        .filter((el) => el.getBoundingClientRect().width > 0)
        .map(btnInfo);
      const field = document.querySelector(".side-search-field").getBoundingClientRect();
      const summaries = [...document.querySelectorAll("#side-groups > details.group > summary")].slice(0, 5).map((s) => {
        const r = s.getBoundingClientRect();
        return { text: s.textContent.trim().slice(0, 20), top: r.top, bottom: r.bottom, height: r.height, cy: r.top + r.height / 2 };
      });
      const projMore = [...document.querySelectorAll("#side-groups .proj-act-btn[data-proj-more]")]
        .filter((el) => el.getBoundingClientRect().width > 0)
        .slice(0, 2)
        .map(btnInfo);
      return {
        overflowX: document.documentElement.scrollWidth > innerWidth,
        headBtns,
        searchBtns,
        fieldCy: field.top + field.height / 2,
        summaries,
        projMore,
      };
    }, btnGeom);

    assert.equal(m.overflowX, false, `${tag}: zero horizontal overflow`);

    // Issue 6: Header & search row icons stay compact 32-34px with tight spacing (center-to-center <= 40px)
    // and non-overlapping >=44px outer touch hit areas.
    assertCompactTouchRow(m.headBtns, `${tag} drawer-head`, { maxCenterGap: 40 });
    assertCompactTouchRow(m.searchBtns, `${tag} drawer-search`, { maxCenterGap: 40 });
    for (const b of m.searchBtns) {
      assert.ok(Math.abs(b.cy - m.fieldCy) <= 3, `${tag}: ${b.id} aligned with search field`);
    }
    for (const b of m.projMore) {
      assert.ok(b.width >= 31.5 && b.width <= 34.5 && b.height >= 31.5 && b.height <= 34.5 && b.hitH >= 43.5,
        `${tag}: drawer project more button stays 32-34px with >=44px hit (${b.width}x${b.height}, hitH=${b.hitH})`);
    }

    // Issue 7: Collapsed group headers stay tightly spaced (no 14px double-margin void on top of 44px rows).
    assert.ok(m.summaries.length >= 4, `${tag}: at least 4 collapsed groups measured`);
    for (let i = 0; i < m.summaries.length; i++) {
      assert.ok(m.summaries[i].height >= 43.5 && m.summaries[i].height <= 45,
        `${tag}: group summary[${i}] keeps 44px touch height (${m.summaries[i].height.toFixed(1)})`);
      if (i > 0) {
        const gap = m.summaries[i].top - m.summaries[i - 1].bottom;
        const centerDist = m.summaries[i].cy - m.summaries[i - 1].cy;
        assert.ok(gap <= 4.5, `${tag}: tight vertical gap between groups ${i - 1}->${i} (gap=${gap.toFixed(1)}px)`);
        assert.ok(centerDist <= 48.5, `${tag}: compact group rhythm ${i - 1}->${i} (centerDist=${centerDist.toFixed(1)}px)`);
      }
    }
  }
});

test("desktop & tablet (1024/1440, mouse & touch, zh/en): zero visual regression", async (t) => {
  for (const vp of [
    { width: 1024, height: 768, mobile: false, lang: "zh" },
    { width: 1024, height: 768, mobile: true, lang: "en" },
    { width: 1440, height: 900, mobile: false, lang: "zh" },
    { width: 1440, height: 900, mobile: false, lang: "en" },
  ]) {
    const tag = `${vp.width}-${vp.mobile ? "touch" : "mouse"}-${vp.lang}`;
    const page = await openDemo(t, vp);
    const m = await page.evaluate(() => {
      const side = document.querySelector(".side").getBoundingClientRect();
      const field = document.querySelector(".side-search-field").getBoundingClientRect();
      const sBtns = [...document.querySelectorAll(".side-search-row > .icon-btn")].map((el) => el.getBoundingClientRect());
      const filter = document.querySelector(".side-filter-row").getBoundingClientRect();
      const projBtn = document.querySelector("#side-groups .proj-act-btn").getBoundingClientRect();
      const conn = document.querySelector("#conn").getBoundingClientRect();
      const g2 = document.querySelectorAll("#side-groups > .group")[1];
      return {
        overflowX: document.documentElement.scrollWidth > innerWidth,
        sideW: side.width,
        fieldCy: field.top + field.height / 2,
        sBtns: sBtns.map((r) => ({ w: r.width, h: r.height, cy: r.top + r.height / 2 })),
        filterH: filter.height,
        projBtnW: projBtn.width,
        projBtnH: projBtn.height,
        connLeft: conn.left,
        groupMarginTop: g2 ? parseFloat(getComputedStyle(g2).marginTop) : 0,
      };
    });
    assert.equal(m.overflowX, false, `${tag}: zero overflow`);
    assert.ok(m.filterH <= 36, `${tag}: filter row stays single line (${m.filterH})`);
    assert.ok(m.connLeft >= 8, `${tag}: footer status dot cleanly inset (${m.connLeft})`);
    for (const b of m.sBtns) {
      assert.ok(Math.abs(b.cy - m.fieldCy) <= 2, `${tag}: search icons aligned on one row`);
      assert.ok(b.w >= 31.5 && b.w <= 34.5 && b.h >= 31.5 && b.h <= 34.5, `${tag}: search icons stay 32px`);
    }
    if (!vp.mobile) {
      assert.equal(Math.round(m.projBtnW), 24, `${tag}: desktop project action stays 24px`);
      assert.equal(Math.round(m.projBtnH), 24, `${tag}: desktop project action height stays 24px`);
      assert.equal(m.groupMarginTop, 14, `${tag}: desktop group margin-top unchanged (14px)`);
    }
  }
});
