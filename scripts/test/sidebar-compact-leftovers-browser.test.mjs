// Browser geometry regressions for foldable unfolded (680/710/820), phone
// drawer (390), narrow mouse window (700), phone standalone list (#/), and
// desktop/tablet (1024/1440) sidebar/header compaction.
import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { createRequire } from "node:module";
import path from "node:path";
import { after, before, test } from "node:test";
import { demoDir } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);
const origin = "http://collie-sidebar-leftovers.local";
const MIME = { html: "text/html; charset=utf-8", js: "text/javascript; charset=utf-8", css: "text/css; charset=utf-8", svg: "image/svg+xml", png: "image/png", woff2: "font/woff2" };

const QUOTA_SLOT = {
  id: "usage", label: "Claude 额度", icon_url: "icon.svg", state: "ready",
  status: {
    title: "Claude 额度",
    compact: "Claude 3/3 · 5H 90% · 7D 92% · 今日 3.12B · 缓存 97.7%",
    items: [
      { label: "Claude", value: "3/3" }, { label: "5H", value: "90%", percent: 90 },
      { label: "7D", value: "92%", percent: 92 }, { label: "今日", value: "3.12B" }, { label: "缓存", value: "97.7%" },
    ],
    sections: [{
      title: "Claude",
      rows: [{
        label: "Primary",
        meters: [
          { label: "5H", value: "90%", percent: 90 }, { label: "7D", value: "92%", percent: 92 },
          { label: "今日", value: "3.12B" }, { label: "缓存", value: "97.7%" },
        ],
      }],
    }],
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

function buildPatchedDemo() {
  let body = cachedDemoJs.replace(
    "return json({ slots: [demoHeaderStatusSlot()] });",
    `return json({ slots: ${JSON.stringify([QUOTA_SLOT])} });`,
  );
  // Expand to 8 online machines with distinct names and add cross-machine
  // same-name + long-name projects for sidebar geometry stress testing.
  body = body.replace(
    "const machines = [",
    `const machines = [
      { id: "devos", name: "devos", os: "linux/amd64", home: "/home/dev", online: true, version: "v0.2.41", agents: ["claude", "codex"] },
      { id: "devsg", name: "devsg", os: "linux/amd64", home: "/home/sg", online: true, version: "v0.2.41", agents: ["claude", "codex"] },
      { id: "studio-arm", name: "studio-arm", os: "darwin/arm64", home: "/Users/dev", online: true, version: "v0.2.41", agents: ["claude", "codex"] },
      { id: "edge-runner", name: "edge-runner", os: "linux/arm64", home: "/home/edge", online: true, version: "v0.2.41", agents: ["claude", "agy"] },
      { id: "lab-node", name: "lab-node", os: "linux/amd64", home: "/home/lab", online: true, version: "v0.2.41", agents: ["claude"] },
      { id: "cloud-box", name: "cloud-box", os: "linux/amd64", home: "/home/cloud", online: true, version: "v0.2.41", agents: ["codex"] },`,
  );
  body = body.replace(
    'const agents = [',
    `const agents = [
      agent({ pane_id: "w81:p1@devos", workspace_id: "w81@devos", name: "api-worker", kind: "codex", status: "working", cwd: "/home/dev/code/shop-api", topic: "Compare query plans" }),
      agent({ pane_id: "w82:p1@studio-arm", workspace_id: "w82@studio-arm", name: "analytics-1", kind: "claude", status: "idle", cwd: "/Users/dev/code/enterprise-analytics-dashboard", topic: "Audit metrics pipeline" }),
      agent({ pane_id: "w83:p1@edge-runner", workspace_id: "w83@edge-runner", name: "edge-agent", kind: "agy", status: "working", cwd: "/home/edge/code/duomu", topic: "Verify mobile layout" }),
      agent({ pane_id: "w84:p1@devsg", workspace_id: "w84@devsg", name: "sg-runner", kind: "codex", status: "idle", cwd: "/home/sg/code/shop-web", topic: "Run nightly checks" }),
      agent({ pane_id: "w85:p1@lab-node", workspace_id: "w85@lab-node", name: "lab-agent", kind: "claude", status: "idle", cwd: "/home/lab/code/docs-site", topic: "Check guides" }),
      agent({ pane_id: "w86:p1@cloud-box", workspace_id: "w86@cloud-box", name: "cloud-agent", kind: "codex", status: "idle", cwd: "/home/cloud/code/billing-svc", topic: "Audit webhook retries" }),`,
  );
  return body;
}

async function openDemo(t, { width, height, mobile = true, lang = "zh", compactSideW = 0, hash = "#/collie" } = {}) {
  const context = await browser.newContext({
    viewport: { width, height }, deviceScaleFactor: mobile ? 2 : 1, isMobile: mobile, hasTouch: mobile,
    locale: lang === "en" ? "en-US" : "zh-CN", colorScheme: "light", serviceWorkers: "block", reducedMotion: "reduce",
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
    localStorage.setItem("duomu.sidebarCollapsed", "false");
    if (csw) localStorage.setItem("duomu.compactSideW", JSON.stringify(csw));
    else localStorage.removeItem("duomu.compactSideW");
  }, { lg: lang, csw: compactSideW });

  const page = await context.newPage();
  page.setDefaultTimeout(15000);
  page.on("pageerror", (err) => errors.push(err.message));
  await page.goto(origin + "/" + hash, { waitUntil: "domcontentloaded" });
  if (hash === "#/collie") await page.locator("#v-duomu .hs-trigger").waitFor({ state: "visible" });
  if (hash === "#/collie" && (!mobile || width >= 600)) {
    const toggle = page.locator("#v-duomu .sidebar-toggle");
    if (await page.locator("#app.sidebar-collapsed").count() && await toggle.isVisible()) await toggle.click();
  }
  if (!mobile || width >= 600 || hash === "#/") await page.locator("#side-groups .group.proj").first().waitFor({ state: "visible" });
  t.after(() => assert.deepEqual(errors, [], "zero page errors"));
  return page;
}

const BTN_GEOM_FN = `((el) => {
  const r = el.getBoundingClientRect();
  let hitLeft = r.left, hitRight = r.right, hitTop = r.top, hitBottom = r.bottom;
  const af = getComputedStyle(el, "::after");
  if (af.content && af.content !== "none" && af.position === "absolute") {
    const top = parseFloat(af.top), left = parseFloat(af.left);
    const w = parseFloat(af.width), h = parseFloat(af.height);
    if (Number.isFinite(top) && Number.isFinite(left) && Number.isFinite(w) && Number.isFinite(h)) {
      hitLeft = Math.min(hitLeft, r.left + left);
      hitRight = Math.max(hitRight, r.left + left + w);
      hitTop = Math.min(hitTop, r.top + top);
      hitBottom = Math.max(hitBottom, r.top + top + h);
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

function assertCompactTouchRow(btns, label, { minCount = 2, maxCenterGap = null, minHitH = 43.5 } = {}) {
  assert.ok(btns.length >= minCount, `${label}: expected >= ${minCount} buttons, got ${btns.length}`);
  const sorted = [...btns].sort((a, b) => a.left - b.left);
  for (const b of sorted) {
    assert.ok(b.width >= 31.5 && b.width <= 34.5 && b.height >= 31.5 && b.height <= 34.5,
      `${label} ${b.id}: visible box stays 32-34px (got ${b.width.toFixed(1)}x${b.height.toFixed(1)})`);
    assert.ok(b.hitH >= minHitH, `${label} ${b.id}: touch hit height >= ${Math.ceil(minHitH)}px via outer ::after (got ${b.hitH.toFixed(1)})`);
  }
  for (let i = 1; i < sorted.length; i++) {
    const prev = sorted[i - 1], cur = sorted[i];
    assert.ok(prev.hitRight <= cur.hitLeft + 0.5,
      `${label}: adjacent hit areas must not overlap (${prev.hitRight.toFixed(1)} > ${cur.hitLeft.toFixed(1)})`);
    if (maxCenterGap !== null) {
      const dist = cur.cx - prev.cx;
      assert.ok(dist <= maxCenterGap, `${label}: center distance=${dist.toFixed(1)}px > ${maxCenterGap}px`);
    }
  }
}

async function readDesktopFilter(page) {
  return page.evaluate(() => {
    const row = document.querySelector(".side-filter-row"), rowCs = getComputedStyle(row);
    const snap = (sel) => {
      const b = document.querySelector(sel), cs = getComputedStyle(b);
      return { h: b.getBoundingClientRect().height, fontSize: cs.fontSize, padLeft: cs.paddingLeft, gap: cs.gap };
    };
    return { rowH: row.getBoundingClientRect().height, rowGap: rowCs.columnGap || rowCs.gap, view: snap("#side-view button"), chip: snap("#side-only button") };
  });
}

async function assertFilterMatchesDesktopAndHit44(page, desktopFilter, label) {
  const f = await page.evaluate(() => {
    const row = document.querySelector(".side-filter-row"), rowCs = getComputedStyle(row);
    const check = (sel) => {
      const btn = document.querySelector(sel);
      if (!btn) return null;
      const r = btn.getBoundingClientRect(), cs = getComputedStyle(btn);
      const cx = r.left + r.width / 2, cy = r.top + r.height / 2;
      const hit = (y) => { const el = document.elementFromPoint(cx, y); return Boolean(el && (el === btn || btn.contains(el))); };
      return { h: r.height, fontSize: cs.fontSize, padLeft: cs.paddingLeft, gap: cs.gap, topHit: hit(cy - 20), midHit: hit(cy), botHit: hit(cy + 20) };
    };
    return { rowH: row.getBoundingClientRect().height, rowGap: rowCs.columnGap || rowCs.gap, view: check("#side-view button"), chip: check("#side-only button") };
  });
  assert.ok(Math.abs(f.rowH - desktopFilter.rowH) <= 2, `${label}: filter row height matches 1440 desktop (${f.rowH} vs ${desktopFilter.rowH})`);
  assert.equal(f.rowGap, desktopFilter.rowGap, `${label}: filter row gap matches 1440 desktop`);
  for (const [k, v] of [["view", f.view], ["chip", f.chip]]) {
    assert.ok(v, `${label} ${k}: button present`);
    assert.ok(Math.abs(v.h - desktopFilter[k].h) <= 1, `${label} ${k}: button height matches desktop (${v.h} vs ${desktopFilter[k].h})`);
    assert.equal(v.fontSize, desktopFilter[k].fontSize, `${label} ${k}: fontSize matches desktop`);
    assert.equal(v.padLeft, desktopFilter[k].padLeft, `${label} ${k}: padding matches desktop`);
    assert.equal(v.gap, desktopFilter[k].gap, `${label} ${k}: gap matches desktop`);
    assert.ok(v.topHit && v.midHit && v.botHit, `${label} ${k}: 44px transparent hit reaches cy+-20px (${JSON.stringify(v)})`);
  }
}

test("foldable unfolded (680/710/820, zh/en, 222/268/330/360, 8 machines): issues 1-5 + P1-1/P1-2/P2-1", async (t) => {
  const desktopFilter = await readDesktopFilter(await openDemo(t, { width: 1440, height: 900, mobile: false, lang: "zh" }));

  const matrix = [
    { width: 680, height: 780, lang: "zh", sideWidths: [222, 268, 300] },
    { width: 710, height: 780, lang: "zh", sideWidths: [222, 268, 330] },
    { width: 710, height: 780, lang: "en", sideWidths: [222, 268, 330] },
    { width: 820, height: 900, lang: "zh", sideWidths: [222, 268, 360] },
    { width: 820, height: 900, lang: "en", sideWidths: [222, 268, 360] },
  ];

  for (const cfg of matrix) {
    for (const sideW of cfg.sideWidths) {
      const tag = `${cfg.width}-${cfg.lang}-sw${sideW}`;
      const page = await openDemo(t, { width: cfg.width, height: cfg.height, mobile: true, lang: cfg.lang, compactSideW: sideW });
      const m = await page.evaluate((fnSrc) => {
        const btnInfo = eval(fnSrc);
        const side = document.querySelector(".side").getBoundingClientRect();
        const field = document.querySelector(".side-search-field").getBoundingClientRect();
        const headBtns = [...document.querySelectorAll(".side-head-actions > button")]
          .filter((el) => el.getBoundingClientRect().width > 0).map(btnInfo);
        const searchBtns = [...document.querySelectorAll(".side-search-row > .icon-btn")]
          .filter((el) => el.getBoundingClientRect().width > 0).map(btnInfo);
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
          const pmName = pm?.querySelector(".pm-name");
          const pa = h2.querySelector(".proj-agents");
          const paN = pa?.querySelector(".pa-n");
          const acts = s.querySelector(".proj-acts");
          const addBtn = acts.querySelector("[data-proj-add]");
          const actBtns = [...acts.querySelectorAll(".proj-act-btn")]
            .filter((el) => el.getBoundingClientRect().width > 0).map(btnInfo);
          const sr = s.getBoundingClientRect(), h2r = h2.getBoundingClientRect();
          const gnr = gname.getBoundingClientRect(), pmr = pm?.getBoundingClientRect();
          const pmnr = pmName?.getBoundingClientRect(), par = pa?.getBoundingClientRect();
          const panr = paN?.getBoundingClientRect(), ar = acts.getBoundingClientRect();
          return {
            name: gname.textContent.trim(),
            machine: pmName?.textContent.trim() || "",
            summaryH: sr.height, h2H: h2r.height, h2Right: h2r.right,
            h2Overflow: h2.scrollWidth - h2.clientWidth,
            gnameW: gnr.width, gnameRight: gnr.right, gnameCy: gnr.top + gnr.height / 2, gnameClipped: gname.scrollWidth > gname.clientWidth + 1,
            pmW: pmr?.width || 0, pmLeft: pmr?.left ?? Infinity, pmRight: pmr?.right || 0, pmCy: pmr ? pmr.top + pmr.height / 2 : null,
            pmNameW: pmnr?.width || 0, pmNameRight: pmnr?.right || 0, pmNameClipped: pmName ? pmName.scrollWidth > pmName.clientWidth + 1 : false,
            paW: par?.width || 0, paRight: par?.right || 0, paNW: panr?.width || 0,
            actsLeft: ar.left, actsCy: ar.top + ar.height / 2, actsRight: ar.right,
            addVisible: Boolean(addBtn && addBtn.getBoundingClientRect().width > 0),
            actBtns,
          };
        });

        const conn = document.querySelector("#conn").getBoundingClientRect();
        const footStatus = document.querySelector(".foot-status").getBoundingClientRect();
        const footBtns = [...document.querySelectorAll(".side-foot .foot-actions .icon-btn")]
          .filter((el) => el.getBoundingClientRect().width > 0).map(btnInfo);
        const qEl = document.querySelector("#duomu-hdr-slots .hs-mobile-t");
        const qCs = getComputedStyle(qEl);
        const qr = qEl.getBoundingClientRect();

        return {
          overflowX: document.documentElement.scrollWidth > innerWidth,
          sideW: side.width, sideRight: side.right,
          machineChips: viewsEl.querySelectorAll("button.vm").length,
          field: { width: field.width, cy: field.top + field.height / 2 },
          headBtns,
          searchBtns,
          filterH: filterRow.height,
          views: { top: views.top, scrollW: viewsEl.scrollWidth, clientW: viewsEl.clientWidth, scrollH: viewsEl.scrollHeight, clientH: viewsEl.clientHeight },
          chips: { top: chips.top, scrollH: chipsEl.scrollHeight, clientH: chipsEl.clientHeight },
          projs,
          connLeft: conn.left, footStatusLeft: footStatus.left, footBtns,
          quota: {
            text: qEl.textContent.trim(),
            height: qr.height,
            lineHeight: parseFloat(qCs.lineHeight) || 16,
            whiteSpace: qCs.whiteSpace,
            scrollW: qEl.scrollWidth,
            clientW: qEl.clientWidth,
          },
        };
      }, BTN_GEOM_FN);

      assert.equal(m.overflowX, false, `${tag}: zero horizontal page overflow`);
      assert.ok(m.machineChips >= 8, `${tag}: 8 machines rendered in filter strip (got ${m.machineChips})`);

      // Issue 1: Full-text search sits in .side-head-actions right of +; search field + 2 icons share one row.
      assert.deepEqual(m.headBtns.map((b) => b.id), ["new-btn", "side-search-fulltext"], `${tag}: header holds + and fulltext search`);
      assertCompactTouchRow(m.headBtns, `${tag} side-head`, { maxCenterGap: 40 });
      assert.deepEqual(m.searchBtns.map((b) => b.id), ["side-select-btn", "side-batch-read"], `${tag}: 2 search row icon buttons remain`);
      assert.ok(m.field.width >= 90, `${tag}: search field usable width (${m.field.width.toFixed(1)}px)`);
      for (const b of m.searchBtns) {
        assert.ok(Math.abs(b.cy - m.field.cy) <= 3, `${tag}: ${b.id} aligned with search field`);
        assert.ok(b.right <= m.sideRight + 0.5, `${tag}: ${b.id} inside sidebar`);
      }
      assertCompactTouchRow(m.searchBtns, `${tag} search-row`);

      // Issue 2 + P2-1: Single-row scrollable filters matching 1440 desktop with real 44px transparent hit area.
      assert.ok(Math.abs(m.views.top - m.chips.top) <= 2, `${tag}: view & chip strips share one row`);
      assert.ok(m.views.scrollW > m.views.clientW, `${tag}: 8 machines scroll horizontally`);
      assert.ok(m.views.scrollH <= m.views.clientH + 1 && m.chips.scrollH <= m.chips.clientH + 1, `${tag}: no filter wrapping`);
      await assertFilterMatchesDesktopAndHit44(page, desktopFilter, tag);

      // Issue 3 + P1-1: Single-line project row; readable name + machine tag + count; [+] folded into [...].
      assert.ok(m.projs.length >= 4, `${tag}: project groups rendered`);
      for (const p of m.projs) {
        assert.ok(p.h2H <= 28 && p.summaryH <= 48, `${tag} [${p.name}]: single-line summary`);
        assert.ok(p.h2Overflow <= 1, `${tag} [${p.name}]: h2 must not overflow (overflow=${p.h2Overflow.toFixed(1)}px)`);
        assert.ok(Math.abs(p.actsCy - p.gnameCy) <= 4, `${tag} [${p.name}]: [...] stays level with name`);
        assert.ok((p.gnameW > 0 && !p.gnameClipped) || p.gnameW >= 24, `${tag} [${p.name}]: project name readable (${p.gnameW.toFixed(1)}px)`);
        assert.ok(p.pmNameW > 0, `${tag} [${p.name}/${p.machine}]: machine name visible`);
        if (p.machine.length <= 6) assert.equal(p.pmNameClipped, false, `${tag} [${p.name}/${p.machine}]: <=6-char machine name must not truncate`);
        else assert.ok(!p.pmNameClipped || (p.pmW >= 46 && p.pmNameW >= 30), `${tag} [${p.name}/${p.machine}]: machine tag stays distinguishable (pmW=${p.pmW.toFixed(1)}, pmNameW=${p.pmNameW.toFixed(1)})`);
        assert.ok(p.pmNameRight <= p.pmRight + 0.5 && p.gnameRight <= p.pmLeft + 0.5, `${tag} [${p.name}/${p.machine}]: machine text inside tag and clear of name`);
        assert.ok(Math.abs(p.pmCy - p.gnameCy) <= 4, `${tag} [${p.name}]: machine tag on same line`);
        assert.ok(p.paNW >= 5 && p.paRight <= p.h2Right + 0.5,
          `${tag} [${p.name}]: session count stays visible and unclipped (paNW=${p.paNW.toFixed(1)}, paRight=${p.paRight.toFixed(1)}, h2Right=${p.h2Right.toFixed(1)})`);
        assert.equal(p.addVisible, false, `${tag} [${p.name}]: [+] folded into [...] menu`);
        assert.ok(p.h2Right <= p.actsLeft + 0.5 && p.actsRight <= m.sideRight + 0.5, `${tag} [${p.name}]: acts clear h2 & sidebar`);
        assertCompactTouchRow(p.actBtns, `${tag} [${p.name}] proj-acts`, { minCount: 1 });
        assert.ok(p.actBtns[0].hitW >= 43.5, `${tag} [${p.name}]: [...] gets 44x44 touch hit`);
      }

      // Issue 3b: Last group clears footer when scrolled to bottom.
      const bottom = await page.evaluate(() => {
        const scroller = document.querySelector(".side-scroll");
        const last = [...document.querySelectorAll("#side-groups > details.group")].at(-1);
        if (last) last.open = false;
        scroller.scrollTop = scroller.scrollHeight;
        const footTop = document.querySelector(".side-foot").getBoundingClientRect().top;
        const lastRect = last.querySelector(":scope > summary").getBoundingClientRect();
        return { footTop, lastBottom: lastRect.bottom };
      });
      assert.ok(bottom.lastBottom <= bottom.footTop + 0.5, `${tag}: last project clears footer`);

      // Issue 4: Footer online green dot inset from left screen edge.
      assert.ok(m.connLeft >= 8 && m.footStatusLeft >= 0, `${tag}: footer green dot inset (${m.connLeft.toFixed(1)})`);
      // Without bottom safe-area inset, footer geometry has 2+32+8=42px clearance below #nav-devices.
      assertCompactTouchRow(m.footBtns, `${tag} side-foot`, { minHitH: 41.5 });

      // Issue 5 + P1-2: Single-line quota ALWAYS shows both 5H 90% and 7D 92% without ellipsis clipping 7D.
      assert.equal(m.quota.whiteSpace, "nowrap", `${tag}: quota stays single line`);
      assert.ok(m.quota.height <= m.quota.lineHeight * 1.45, `${tag}: quota height fits 1 line`);
      assert.ok(m.quota.text.includes("5H 90%") && m.quota.text.includes("7D 92%"),
        `${tag}: quota keeps both 5H and 7D visible (got "${m.quota.text}")`);
      assert.ok(m.quota.scrollW <= m.quota.clientW + 1,
        `${tag}: quota fits without clipping 7D (text="${m.quota.text}", scrollW=${m.quota.scrollW}, clientW=${m.quota.clientW})`);

      if (cfg.width === 710 && sideW === 268) {
        // Verify [...] menu exposes New Session in project, and quota panel shows full metrics.
        await page.locator("#side-groups .proj-act-btn[data-proj-more]").first().tap();
        await page.locator('.proj-more-pop [data-more-proj="add"]').waitFor({ state: "visible" });
        await page.keyboard.press("Escape");

        await page.locator("#duomu-hdr-slots .hs-trigger").tap();
        const panel = page.locator("#duomu-hdr-slots .hs-panel");
        await panel.waitFor({ state: "visible" });
        const panelText = await panel.textContent();
        for (const tok of ["5H", "90%", "7D", "92%", "3.12B", "97.7%"]) {
          assert.ok(panelText.includes(tok), `${tag}: quota panel keeps full "${tok}"`);
        }
        await page.keyboard.press("Escape");
        await panel.waitFor({ state: "hidden" });
      }
    }
  }
});

test("phone drawer (390x844, zh/en): issues 6 & 7 + P2-1 filter matches 1440 desktop with 44px hit", async (t) => {
  const desktopFilter = await readDesktopFilter(await openDemo(t, { width: 1440, height: 900, mobile: false, lang: "zh" }));
  for (const lang of ["zh", "en"]) {
    const tag = `phone-390-${lang}`;
    const page = await openDemo(t, { width: 390, height: 844, mobile: true, lang });
    await page.locator("#v-duomu .back").tap();
    await page.locator("body.mob-drawer-open #session-sidebar").waitFor({ state: "visible" });
    await page.locator("#side-groups .group.proj").first().waitFor({ state: "visible" });
    await page.evaluate(() => {
      for (const g of document.querySelectorAll("#side-groups > details.group")) g.open = false;
    });

    await assertFilterMatchesDesktopAndHit44(page, desktopFilter, tag);
    const m = await page.evaluate((fnSrc) => {
      const btnInfo = eval(fnSrc);
      const headBtns = [...document.querySelectorAll(".side-head-actions > button")]
        .filter((el) => el.getBoundingClientRect().width > 0).map(btnInfo);
      const searchBtns = [...document.querySelectorAll(".side-search-row > .icon-btn")]
        .filter((el) => el.getBoundingClientRect().width > 0).map(btnInfo);
      const field = document.querySelector(".side-search-field").getBoundingClientRect();
      const summaries = [...document.querySelectorAll("#side-groups > details.group > summary")].slice(0, 5).map((s) => {
        const r = s.getBoundingClientRect();
        return { top: r.top, bottom: r.bottom, height: r.height, cy: r.top + r.height / 2 };
      });
      const projMore = [...document.querySelectorAll("#side-groups .proj-act-btn[data-proj-more]")]
        .filter((el) => el.getBoundingClientRect().width > 0).slice(0, 2).map(btnInfo);
      return { overflowX: document.documentElement.scrollWidth > innerWidth, headBtns, searchBtns, fieldCy: field.top + field.height / 2, summaries, projMore };
    }, BTN_GEOM_FN);

    assert.equal(m.overflowX, false, `${tag}: zero overflow`);
    assertCompactTouchRow(m.headBtns, `${tag} drawer-head`, { maxCenterGap: 40 });
    assertCompactTouchRow(m.searchBtns, `${tag} drawer-search`, { maxCenterGap: 40 });
    for (const b of m.searchBtns) assert.ok(Math.abs(b.cy - m.fieldCy) <= 3, `${tag}: search icon aligned`);
    for (const b of m.projMore) {
      assert.ok(b.width >= 31.5 && b.width <= 34.5 && b.hitW >= 43.5 && b.hitH >= 43.5, `${tag}: drawer [...] 32px + 44x44 hit`);
    }
    assert.ok(m.summaries.length >= 4);
    for (let i = 0; i < m.summaries.length; i++) {
      assert.ok(m.summaries[i].height >= 43.5 && m.summaries[i].height <= 45, `${tag}: summary[${i}] 44px height`);
      if (i > 0) {
        assert.ok(m.summaries[i].top - m.summaries[i - 1].bottom <= 4.5, `${tag}: tight group gap`);
        assert.ok(m.summaries[i].cy - m.summaries[i - 1].cy <= 48.5, `${tag}: compact group rhythm`);
      }
    }
  }
});

test("non-target devices stay identical to main: 700/960 mouse, 844x390 landscape, 390 #/, 1024/1440", async (t) => {
  // P1-3 & P1-2b: 700x900 and 960x900 mouse windows preserve baseline full quota (with cache).
  for (const [w, h, expectWrap] of [[700, 900, true], [960, 900, false]]) {
    const p = await openDemo(t, { width: w, height: h, mobile: false, lang: "zh" });
    const q = await p.evaluate(() => {
      const m = document.querySelector("#duomu-hdr-slots .hs-mobile-t");
      const d = document.querySelector("#duomu-hdr-slots .hs-desktop");
      const useMob = getComputedStyle(d).display === "none";
      const el = useMob ? m : d;
      return { whiteSpace: getComputedStyle(m).whiteSpace, text: el.textContent.trim(), scrollW: m.scrollWidth, clientW: m.clientWidth };
    });
    if (expectWrap) assert.equal(q.whiteSpace, "normal", `${w}px mouse preserves wrapped quota`);
    assert.ok(q.text.includes("5H") && q.text.includes("90%") && q.text.includes("7D") && q.text.includes("92%") && q.text.includes("97.7%"),
      `${w}px mouse preserves full quota incl. cache (${q.text})`);
    if (expectWrap) assert.ok(q.scrollW <= q.clientW + 1, `${w}px mouse quota has no horizontal truncation`);
  }

  // P1-1 (R2): 844x390 wide touch phone landscape keeps single-row 44px scrollable filter strip (not 146px wrapped).
  const land844 = await openDemo(t, { width: 844, height: 390, mobile: true, lang: "zh", hash: "#/" });
  const l844 = await land844.evaluate(() => {
    const row = document.querySelector(".side-filter-row").getBoundingClientRect();
    const v = document.querySelector("#side-view");
    return { filterH: row.height, scrollW: v.scrollWidth, clientW: v.clientWidth, scrollH: v.scrollHeight, clientH: v.clientHeight };
  });
  assert.ok(l844.filterH <= 50, `844x390 landscape filter stays single-row 44px (got ${l844.filterH.toFixed(1)}px)`);
  assert.ok(l844.scrollW > l844.clientW && l844.scrollH <= l844.clientH + 1, "844x390 landscape filter scrolls horizontally");

  // P2-2: Standalone phone list (#/, not drawer) keeps unified 32px visible icons + >=44px hit and 14px group margin.
  const phoneList = await openDemo(t, { width: 390, height: 844, mobile: true, lang: "zh", hash: "#/" });
  const pl = await phoneList.evaluate(() => {
    const m = (s) => {
      const el = document.querySelector(s);
      const r = el.getBoundingClientRect();
      const af = getComputedStyle(el, "::after");
      const ah = af.content && af.content !== "none" && af.position === "absolute" ? (parseFloat(af.height) || 0) : 0;
      return { w: Math.round(r.width), hitH: Math.round(Math.max(r.height, ah)) };
    };
    const g2 = document.querySelectorAll("#side-groups > .group")[1];
    return {
      drawerOpen: document.body.classList.contains("mob-drawer-open"),
      head: m(".side-head-actions #new-btn"), search: m(".side-search-row > .icon-btn"),
      more: m("#side-groups .proj-act-btn[data-proj-more]"), groupMarginTop: g2 ? parseFloat(getComputedStyle(g2).marginTop) : 0,
    };
  });
  assert.equal(pl.drawerOpen, false);
  assert.deepEqual([pl.head.w, pl.search.w, pl.more.w, pl.groupMarginTop], [32, 32, 32, 14], "standalone phone list #/ unified 32px visible icons");
  assert.ok(pl.head.hitH >= 44 && pl.search.hitH >= 44 && pl.more.hitH >= 44, `standalone phone list #/ >=44px touch hit (${JSON.stringify(pl)})`);

  // Desktop & >1000px touch tablet (1024/1440): zero regression vs main.
  for (const vp of [
    { width: 1024, height: 768, mobile: false, lang: "zh" },
    { width: 1024, height: 768, mobile: true, lang: "en" },
    { width: 1440, height: 900, mobile: false, lang: "zh" },
    { width: 1440, height: 900, mobile: false, lang: "en" },
  ]) {
    const tag = `${vp.width}-${vp.mobile ? "touch" : "mouse"}-${vp.lang}`;
    const page = await openDemo(t, vp);
    const m = await page.evaluate(() => {
      const hitH = (el) => {
        const r = el.getBoundingClientRect();
        const af = getComputedStyle(el, "::after");
        const ah = af.content && af.content !== "none" && af.position === "absolute" ? (parseFloat(af.height) || 0) : 0;
        return Math.round(Math.max(r.height, ah));
      };
      const field = document.querySelector(".side-search-field").getBoundingClientRect();
      const sBtns = [...document.querySelectorAll(".side-search-row > .icon-btn")].map((el) => {
        const r = el.getBoundingClientRect();
        return { w: Math.round(r.width), h: Math.round(r.height), cy: r.top + r.height / 2, hitH: hitH(el) };
      });
      const filter = document.querySelector(".side-filter-row").getBoundingClientRect();
      const projEl = document.querySelector("#side-groups .proj-act-btn");
      const projBtn = projEl.getBoundingClientRect();
      const conn = document.querySelector("#conn").getBoundingClientRect();
      const g2 = document.querySelectorAll("#side-groups > .group")[1];
      return {
        overflowX: document.documentElement.scrollWidth > innerWidth, fieldCy: field.top + field.height / 2,
        sBtns,
        filterH: Math.round(filter.height), projBtnW: Math.round(projBtn.width), projBtnH: Math.round(projBtn.height), projHitH: hitH(projEl),
        connLeft: conn.left, groupMarginTop: g2 ? parseFloat(getComputedStyle(g2).marginTop) : 0,
      };
    });
    assert.equal(m.overflowX, false, `${tag}: zero overflow`);
    assert.ok(m.connLeft >= 8, `${tag}: conn inset`);
    assert.equal(m.groupMarginTop, 14, `${tag}: group margin stays baseline 14px`);
    assert.ok(vp.mobile ? m.filterH >= 43 : m.filterH <= 36, `${tag}: filter height matches main (${m.filterH})`);
    for (const b of m.sBtns) {
      assert.ok(Math.abs(b.cy - m.fieldCy) <= 2 && b.w === 32 && b.h === 32, `${tag}: search icon 32px visible (got ${b.w}x${b.h})`);
      if (vp.mobile) assert.ok(b.hitH >= 44, `${tag}: search icon >=44px hit (got ${b.hitH})`);
    }
    const expProj = vp.mobile ? 32 : 24;
    assert.equal(m.projBtnW, expProj, `${tag}: project action width ${expProj}px`);
    assert.equal(m.projBtnH, expProj, `${tag}: project action height ${expProj}px`);
    if (vp.mobile) assert.ok(m.projHitH >= 44, `${tag}: project action >=44px hit (got ${m.projHitH})`);
  }
});
