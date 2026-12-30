// Browser regressions for foldable unfolded single-row pill sidebar footer:
// single row, 4-icon order (wb/machines/prefs/more), changelog as first More item,
// 3 targeted fixes (sticky hover gray bg, 673px upgrade icon disappearance, partial-offline dot),
// narrow-to-wide widths, ZH/EN, light/dark, large text, all states, keyboard/a11y,
// and 0-change guard on desktop & ordinary phone (portrait/landscape).
import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { createRequire } from "node:module";
import path from "node:path";
import { after, before, test } from "node:test";
import { demoDir } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);
const origin = "http://collie-fold-footer.local";
const MIME = {
  html: "text/html; charset=utf-8",
  js: "text/javascript; charset=utf-8",
  css: "text/css; charset=utf-8",
  svg: "image/svg+xml",
  png: "image/png",
  woff2: "font/woff2",
};

let browser;
let cachedDemoJs = "";

before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  cachedDemoJs = await readFile(path.join(demoDir, "demo.js"), "utf8");
  const { chromium } = require(playwright);
  const options = { headless: true, args: ["--no-sandbox", "--disable-dev-shm-usage"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await chromium.launch(options);
});

after(async () => {
  await browser?.close();
});

function buildPatchedDemo({
  total = 8,
  offlineCount = 0,
  primaryOffline = false,
  forceLagging = false,
  forceSwitching = false,
  upgradeProgress = null,
  apiDelayMs = 0,
} = {}) {
  const remoteTotal = Math.max(0, total - 1);
  const remoteOffline = primaryOffline ? Math.max(0, offlineCount - 1) : offlineCount;
  const remotes = Array.from({ length: remoteTotal }, (_, i) => {
    const online = i < remoteTotal - remoteOffline;
    const id = i === 0 ? "macbook" : i === 1 ? "studio" : `node-${i + 1}`;
    return { id, name: id, os: i < 2 ? "darwin/arm64" : "linux/amd64", online };
  });
  const haMachinesCode = remotes
    .map(
      (m) =>
        `            { id: "${m.id}", name: "${m.name}", os: "${m.os}", online: ${m.online}, latency_ms: ${m.online ? 16 : 0}, free_gb: 240, version: "v0.2.41" }`,
    )
    .join(",\n");
  const sseMachinesCode = [
    `    { id: "", name: "devbox", os: "linux/amd64", home: "/home/alex", local: true, online: ${!primaryOffline}, version: "v0.2.41", agents: ["claude", "codex", "agy"] }`,
    ...remotes.map(
      (m) =>
        `    { id: "${m.id}", name: "${m.name}", os: "${m.os}", home: "/home/dev", online: ${m.online}, version: "v0.2.41", agents: ["claude", "codex"] }`,
    ),
  ].join(",\n");

  let body = cachedDemoJs.replace(
    /machines:\s*\[\s*\{ id: "macbook"[\s\S]*?\{ id: "studio"[^\]]*\],/,
    `machines: [\n${haMachinesCode}\n          ],`,
  );
  body = body.replace(
    /const machines = \[\s*\{ id: ""[\s\S]*?\{ id: "macbook"[^\]]*\];/,
    `const machines = [\n${sseMachinesCode}\n  ];`,
  );
  if (primaryOffline) {
    body = body.replace(
      'primary: { name: "hub-primary", url: "https://hub.example.com", host: "hub.example.com", online: !isStandby,',
      'primary: { name: "hub-primary", url: "https://hub.example.com", host: "hub.example.com", online: false, conn_state: "offline",',
    );
    body = body.replace(
      "    return {\n      ok: true,\n      agents:",
      "    return {\n      ok: false,\n      agents:",
    );
  }
  if (forceLagging) {
    body = body.replace(
      'const isLagging = haModeParam === "lagging";',
      "const isLagging = true;",
    );
  }
  if (forceSwitching) {
    body = body.replace(
      'failover: isStandby ? { state: "standby", action: "drill", step: 4 } : { state: "idle" },',
      'failover: { state: "switching", action: "drill", step: 2, to_name: "standby-east" },',
    );
  }
  if (upgradeProgress) {
    const items = [
      { id: "", name: "devbox", local: true, phase: 1, status: upgradeProgress.done > 0 ? "done" : "downloading", version: upgradeProgress.done > 0 ? "v0.2.42" : "v0.2.41" },
      ...remotes.map((m, i) => ({
        id: m.id,
        name: m.name,
        local: false,
        phase: 2,
        status: i + 1 < upgradeProgress.done ? "done" : "downloading",
        version: i + 1 < upgradeProgress.done ? "v0.2.42" : "v0.2.41",
      })),
    ];
    const wave = {
      target_version: "v0.2.42",
      updated_at: new Date().toISOString(),
      items,
    };
    body = body.replace(
      "  const demoUpgradeSnapshot = () => {",
      `  window.__duomuDemoUpgrade = ${JSON.stringify(wave)};\n  const demoUpgradeSnapshot = () => {`,
    );
  }
  if (apiDelayMs > 0) {
    body = body.replace(
      'if (p === "/api/ha/status") return json(haStatus());',
      `if (p === "/api/ha/status") { await new Promise((r) => setTimeout(r, ${apiDelayMs})); return json(haStatus()); }`,
    );
    body = body.replace(
      'if (p === "/api/devices") {',
      `if (p === "/api/devices") { await new Promise((r) => setTimeout(r, ${apiDelayMs}));`,
    );
  }
  return body;
}

async function openDemo(
  t,
  {
    width = 673,
    height = 730,
    mobile = true,
    lang = "zh",
    theme = "light",
    textScale = "",
    compactSideW = 222,
    hash = "#/duomu",
    query = "clean",
    total = 8,
    offlineCount = 0,
    primaryOffline = false,
    forceLagging = false,
    forceSwitching = false,
    upgradeProgress = null,
    apiDelayMs = 0,
    reducedMotion = "reduce",
    initScript = null,
  } = {},
) {
  const effectiveQuery = query ? (query.includes("clean") ? query : `${query}&clean`) : "clean";
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: mobile ? 2 : 1,
    isMobile: mobile,
    hasTouch: mobile,
    locale: lang === "en" ? "en-US" : "zh-CN",
    colorScheme: theme,
    serviceWorkers: "block",
    reducedMotion,
  });
  t.after(() => context.close());
  const errors = [];
  const demoBody = buildPatchedDemo({ total, offlineCount, primaryOffline, forceLagging, forceSwitching, upgradeProgress, apiDelayMs });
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
  await context.addInitScript(
    ({ lg, th, csw, ts }) => {
      localStorage.setItem("duomu.lang", JSON.stringify(lg));
      localStorage.setItem("duomu.theme", JSON.stringify(th));
      localStorage.removeItem("duomu.skin");
      localStorage.removeItem("duomu.sideW");
      localStorage.setItem("duomu.sidebarCollapsed", "false");
      if (csw) localStorage.setItem("duomu.compactSideW", JSON.stringify(csw));
      else localStorage.removeItem("duomu.compactSideW");
      if (ts) localStorage.setItem("duomu.text", JSON.stringify(ts));
      else localStorage.removeItem("duomu.text");
    },
    { lg: lang, th: theme, csw: compactSideW, ts: textScale },
  );
  if (initScript) {
    if (Array.isArray(initScript)) await context.addInitScript(initScript[0], initScript[1]);
    else await context.addInitScript(initScript);
  }

  const page = await context.newPage();
  page.setDefaultTimeout(12000);
  page.on("pageerror", (err) => errors.push(err.message));
  const fullUrl = `${origin}/?${effectiveQuery}${hash}`;
  await page.goto(fullUrl, { waitUntil: "domcontentloaded" });
  await page.locator("#app").waitFor();
  if (hash === "#/duomu" && (!mobile || width >= 600)) {
    const toggle = page.locator("#v-duomu .sidebar-toggle, .sidebar-toggle").first();
    if ((await page.locator("#app.sidebar-collapsed").count()) && (await toggle.isVisible())) {
      await toggle.click();
    }
  }
  await page.locator("#nav-devices").waitFor({ state: "visible" });
  t.after(() => assert.deepEqual(errors, [], `zero page errors (${fullUrl})`));
  return page;
}

async function readFooterLayout(page) {
  return page.evaluate(() => {
    const foot = document.querySelector(".side-foot");
    const dev = document.querySelector("#nav-devices");
    const conn = document.querySelector("#conn");
    const upd = document.querySelector("#update-note");
    const fr = foot.getBoundingClientRect();
    const dr = dev.getBoundingClientRect();
    const dcs = getComputedStyle(dev);
    const ccs = getComputedStyle(conn);
    const hitBox = (el) => {
      const r = el.getBoundingClientRect();
      let left = r.left, right = r.right, top = r.top, bottom = r.bottom;
      const af = getComputedStyle(el, "::after");
      if (af.content && af.content !== "none" && af.position === "absolute") {
        const at = parseFloat(af.top), al = parseFloat(af.left);
        const aw = parseFloat(af.width), ah = parseFloat(af.height);
        if ([at, al, aw, ah].every(Number.isFinite)) {
          left = Math.min(left, r.left + al);
          right = Math.max(right, r.left + al + aw);
          top = Math.min(top, r.top + at);
          bottom = Math.max(bottom, r.top + at + ah);
        }
      }
      return {
        id: el.id,
        left: r.left, right: r.right, top: r.top, bottom: r.bottom,
        width: r.width, height: r.height,
        cx: r.left + r.width / 2, cy: r.top + r.height / 2,
        hitLeft: left, hitRight: right, hitTop: top, hitBottom: bottom,
        hitW: right - left, hitH: bottom - top,
      };
    };
    const icons = [...foot.querySelectorAll(".foot-actions .icon-btn")]
      .filter((el) => el.getBoundingClientRect().width > 0)
      .map(hitBox);
    const visTextEl = [...dev.querySelectorAll("#herdr-status, #herdr-status-short, .foot-pill-text")]
      .find((el) => getComputedStyle(el).display !== "none");
    const pillHit = hitBox(dev);
    // Real elementFromPoint check on centers of pill and each visible icon
    const ownHit = (el) => {
      const r = el.getBoundingClientRect();
      const h = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
      return Boolean(h && (h === el || el.contains(h)));
    };
    const rootCs = getComputedStyle(document.documentElement);
    const resolveVar = (name) => {
      const probe = document.createElement("span");
      probe.style.color = `var(${name})`;
      document.body.append(probe);
      const val = getComputedStyle(probe).color;
      probe.remove();
      return val;
    };
    return {
      footH: Math.round(fr.height),
      footW: Math.round(fr.width),
      footOverflowX: foot.scrollWidth > foot.clientWidth + 1,
      footOverflowY: foot.scrollHeight > foot.clientHeight + 1,
      docOverflowX: document.documentElement.scrollWidth > window.innerWidth,
      pill: {
        ...pillHit,
        radius: dcs.borderRadius,
        bg: dcs.backgroundColor,
        color: dcs.color,
        tone: dev.dataset.pillTone || "",
        mode: dev.dataset.pillMode || "",
        ariaLabel: dev.getAttribute("aria-label") || "",
        ownHit: ownHit(dev),
        text: visTextEl?.textContent.trim() || "",
        textClipped: visTextEl ? visTextEl.scrollWidth > visTextEl.clientWidth + 1 : true,
        pillClipped: dev.scrollWidth > dev.clientWidth + 2,
      },
      connBg: ccs.backgroundColor,
      connDisplay: ccs.display,
      spinDisplay: document.querySelector("#foot-pill-spin") ? getComputedStyle(document.querySelector("#foot-pill-spin")).display : "none",
      upDisplay: document.querySelector("#foot-pill-up") ? getComputedStyle(document.querySelector("#foot-pill-up")).display : "none",
      updVisible: Boolean(upd && upd.getBoundingClientRect().width > 0),
      icons,
      iconsOwnHit: icons.every((b) => ownHit(document.getElementById(b.id))),
      colorOk: resolveVar("--ok"),
      colorAttn: resolveVar("--attn"),
      colorInfo: resolveVar("--info"),
      colorDanger: resolveVar("--danger"),
      colorBg3: resolveVar("--bg-3"),
    };
  });
}

// Room in the footer and the room the wide pill needs, both measured with the font in use.
const measureWideBudget = (page) =>
  page.evaluate(() => {
    const px = (v, fb = 0) => {
      const n = parseFloat(v);
      return Number.isFinite(n) ? n : fb;
    };
    const reserveRatio = (tx) =>
      String(tx || "").replace(/(\d+)\/(\d+)/g, (_, num, den) => `${"8".repeat(Math.max(num.length, den.length))}/${den}`);
    const foot = document.querySelector(".side-foot");
    const link = document.querySelector("#nav-devices");
    const wideEl = document.querySelector("#foot-pill-wide");
    const narrowEl = document.querySelector("#foot-pill-narrow");
    const actions = foot.querySelector(".foot-actions");
    const footCS = getComputedStyle(foot);
    const pillCS = getComputedStyle(link);
    const availW = foot.getBoundingClientRect().width
      - px(footCS.paddingLeft) - px(footCS.paddingRight)
      - px(footCS.borderLeftWidth) - px(footCS.borderRightWidth);
    const footGap = px(footCS.columnGap, px(footCS.gap, 4));
    const pillGap = px(pillCS.columnGap, px(pillCS.gap, 5));
    let fixedW = 0;
    let fixedCount = 0;
    for (const child of link.children) {
      if (child === narrowEl || child === wideEl) continue;
      const cs = getComputedStyle(child);
      if (cs.display === "none") continue;
      const cssW = parseFloat(cs.width);
      const w = Number.isFinite(cssW) && cssW > 0
        ? (cs.boxSizing === "border-box" ? cssW : cssW + px(cs.paddingLeft) + px(cs.paddingRight) + px(cs.borderLeftWidth) + px(cs.borderRightWidth))
        : (child.offsetWidth || child.getBoundingClientRect().width);
      fixedW += w + px(cs.marginLeft) + px(cs.marginRight);
      fixedCount++;
    }
    const pillChromeW = fixedW + fixedCount * pillGap
      + px(pillCS.paddingLeft) + px(pillCS.paddingRight)
      + px(pillCS.borderLeftWidth) + px(pillCS.borderRightWidth);
    const probe = document.createElement("span");
    probe.style.cssText = "position:fixed;left:-9999px;top:-9999px;visibility:hidden;pointer-events:none;white-space:nowrap;";
    probe.style.fontFamily = pillCS.fontFamily;
    probe.style.fontSize = pillCS.fontSize;
    probe.style.fontWeight = pillCS.fontWeight;
    probe.style.fontStyle = pillCS.fontStyle;
    probe.style.fontVariantNumeric = pillCS.fontVariantNumeric;
    probe.style.fontFeatureSettings = pillCS.fontFeatureSettings;
    probe.style.letterSpacing = pillCS.letterSpacing;
    document.body.appendChild(probe);
    const measure = (tx) => {
      probe.textContent = tx;
      return Math.ceil(probe.getBoundingClientRect().width || 0);
    };
    const wideText = wideEl.textContent.trim();
    const narrowText = narrowEl.textContent.trim();
    const wideTextW = measure(reserveRatio(wideText));
    const narrowTextW = measure(reserveRatio(narrowText));
    probe.remove();

    const iconW = document.querySelector("#foot-more")?.getBoundingClientRect().width || 32;
    let slotCount = 0;
    for (const child of actions.children) {
      if (child.hidden) continue;
      if (child.id !== "nav-changelog" && getComputedStyle(child).display === "none") continue;
      slotCount++;
    }
    const actionsWideW = slotCount * iconW + Math.max(0, slotCount - 1) * 2;
    const actionsNarrowW = slotCount * iconW;
    const margin = 4; // FOLD_CHANGELOG_MARGIN in app-conn-update.js
    return {
      availW,
      footGap,
      wideText,
      narrowText,
      wideNeededW: pillChromeW + wideTextW + footGap + actionsWideW + margin,
      narrowNeededW: pillChromeW + narrowTextW + footGap + actionsNarrowW + margin,
      isWide: foot.classList.contains("has-fold-wide-pill"),
    };
  });

// The pill keeps its current form within 2px of the switch (FOLD_CHANGELOG_HYST), so either is right there.
const WIDE_PILL_HYST = 2;
function assertPillForm(m, budget, tag) {
  const sizes = `avail=${budget.availW.toFixed(1)}, need=${budget.wideNeededW.toFixed(1)}`;
  if (budget.availW >= budget.wideNeededW + WIDE_PILL_HYST) {
    assert.equal(budget.isWide, true, `${tag}: the full text fits, so it shows (${sizes})`);
  } else if (budget.availW < budget.wideNeededW - WIDE_PILL_HYST) {
    assert.equal(budget.isWide, false, `${tag}: the full text does not fit, so the pill shortens (${sizes})`);
  }
  assert.equal(m.pill.text, budget.isWide ? budget.wideText : budget.narrowText, `${tag}: pill text matches its form`);
}

test("foldable unfolded (673px, 222-360px, zh/en, light/dark, large text): single-row pill, 4 icons, 44px non-overlapping hit, a11y", async (t) => {
  const cases = [
    { width: 673, height: 730, compactSideW: 222, lang: "zh", theme: "light", textScale: "" },
    { width: 673, height: 730, compactSideW: 268, lang: "zh", theme: "light", textScale: "" },
    { width: 673, height: 730, compactSideW: 293, lang: "zh", theme: "light", textScale: "" },
    { width: 820, height: 900, compactSideW: 360, lang: "zh", theme: "light", textScale: "" },
    { width: 673, height: 730, compactSideW: 222, lang: "en", theme: "light", textScale: "" },
    { width: 673, height: 730, compactSideW: 293, lang: "en", theme: "dark", textScale: "" },
    { width: 673, height: 730, compactSideW: 222, lang: "zh", theme: "dark", textScale: "large" },
    { width: 673, height: 730, compactSideW: 222, lang: "en", theme: "dark", textScale: "large" },
  ];

  for (const cfg of cases) {
    const tag = `${cfg.width}-sw${cfg.compactSideW}-${cfg.lang}-${cfg.theme}-${cfg.textScale || "std"}`;
    const page = await openDemo(t, { ...cfg, mobile: true, offlineCount: 0 });
    if (cfg.compactSideW >= 292) {
      await page.locator("#nav-changelog").waitFor({ state: "visible" });
    }
    const m = await readFooterLayout(page);

    assert.equal(m.footOverflowX, false, `${tag}: no footer X overflow`);
    assert.equal(m.footOverflowY, false, `${tag}: no footer Y overflow`);
    assert.equal(m.docOverflowX, false, `${tag}: no page X overflow`);
    assert.ok(m.footH >= 46 && m.footH <= 52, `${tag}: single-row footer height ~49px (got ${m.footH}px)`);
    const expectedIcons = cfg.compactSideW >= 292
      ? ["nav-wb", "nav-changelog", "nav-machines", "nav-prefs", "foot-more"]
      : ["nav-wb", "nav-machines", "nav-prefs", "foot-more"];
    assert.deepEqual(
      m.icons.map((b) => b.id),
      expectedIcons,
      `${tag}: expected ${expectedIcons.length} icons in order`,
    );
    assert.equal(m.updVisible, false, `${tag}: separate #update-note hidden on foldable`);
    assert.equal(m.pill.ownHit, true, `${tag}: pill center hits itself`);
    assert.equal(m.iconsOwnHit, true, `${tag}: all 4 icon centers hit themselves`);
    assert.equal(m.pill.textClipped, false, `${tag}: pill text not clipped ("${m.pill.text}")`);
    assert.equal(m.pill.pillClipped, false, `${tag}: pill box not clipped`);
    assert.ok(m.pill.hitH >= 43.5 && m.pill.hitW >= 43.5, `${tag}: pill touch hit >=44x44 (got ${m.pill.hitW.toFixed(1)}x${m.pill.hitH.toFixed(1)})`);
    assert.ok(m.pill.hitRight <= m.icons[0].hitLeft + 0.5, `${tag}: pill hit does not overlap first icon`);

    for (let i = 0; i < m.icons.length; i++) {
      const b = m.icons[i];
      assert.ok(Math.abs(b.cy - m.pill.cy) <= 2, `${tag}: ${b.id} shares single row with pill`);
      assert.ok(b.width >= 31.5 && b.width <= 34.5 && b.height >= 31.5 && b.height <= 34.5, `${tag}: ${b.id} visible 32-34px`);
      assert.ok(b.hitH >= 43.5, `${tag}: ${b.id} hit height >=44px (got ${b.hitH.toFixed(1)})`);
      if (i > 0) {
        assert.ok(m.icons[i - 1].hitRight <= b.hitLeft + 0.5, `${tag}: adjacent icon hit areas must not overlap`);
      }
    }

    // Pill narrow vs wide copy
    if (cfg.compactSideW < 268) {
      assert.match(m.pill.text, /^\d+\/\d+$/, `${tag}: narrow pill shows compact ratio (got "${m.pill.text}")`);
    } else if (cfg.compactSideW >= 293) {
      const budget = await measureWideBudget(page);
      assert.match(budget.wideText, cfg.lang === "en" ? /^\d+\/\d+ online$/ : /^\d+\/\d+ 在线$/, `${tag}: full text names the state`);
      assertPillForm(m, budget, tag);
    }
    // Accessible name reads full online status
    assert.match(
      m.pill.ariaLabel,
      cfg.lang === "en" ? /\d+\/\d+\s+online/i : /\d+\/\d+\s*台电脑在线/,
      `${tag}: screen reader aria-label reads full online status (got "${m.pill.ariaLabel}")`,
    );
  }
});

test("foldable unfolded: the pill shows its full text above the measured switch width and only the ratio below it", async (t) => {
  const CLEARANCE = 8;
  for (const lang of ["zh", "en"]) {
    const page = await openDemo(t, { width: 760, height: 760, mobile: true, compactSideW: 360, lang });
    await page.waitForFunction(() => document.querySelector("#nav-devices")?.dataset.pillMode === "normal");
    const { footW } = await readFooterLayout(page);
    const start = await measureWideBudget(page);
    const switchW = 360 - (start.availW - start.wideNeededW);
    const sides = [
      { sideW: Math.floor(switchW - CLEARANCE), wide: false },
      { sideW: Math.ceil(switchW + CLEARANCE), wide: true },
    ];
    assert.ok(sides[0].sideW > 222 && sides[1].sideW < 360, `${lang}: both sides of ${switchW.toFixed(1)}px are reachable`);
    // Arrive at each width from the other form, so neither result is left over from before.
    for (const { sideW, wide } of [...sides, ...sides]) {
      await page.evaluate((w) => document.querySelector(".app").style.setProperty("--compact-side-w", `${w}px`), sideW);
      await page.waitForFunction((w) => Math.abs(document.querySelector(".side-foot").getBoundingClientRect().width - w) < 0.6, footW - 360 + sideW);
      await page.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done))));
      const tag = `${lang}@${sideW} (switch ${switchW.toFixed(1)})`;
      const budget = await measureWideBudget(page);
      const m = await readFooterLayout(page);
      assert.equal(budget.isWide, wide, `${tag}: ${wide ? "full text" : "ratio only"}`);
      assertPillForm(m, budget, tag);
      assert.equal(m.footOverflowX, false, `${tag}: no footer X overflow`);
      assert.equal(m.pill.textClipped, false, `${tag}: pill text not clipped`);
    }
  }
});

test("foldable unfolded: 3 targeted fixes (sticky hover gray bg, partial-offline amber dot, upgrade icons) + More changelog + workbench-off + keyboard focus", async (t) => {
  // 1) Sticky :hover gray bg fix + Changelog as first item in More menu + keyboard focus
  {
    const page = await openDemo(t, { width: 673, height: 730, mobile: true, compactSideW: 222, lang: "zh" });
    await page.locator("#foot-more").tap();
    await page.locator("#foot-menu:not([hidden])").waitFor({ state: "visible" });
    const openState = await page.evaluate(() => {
      const more = document.querySelector("#foot-more");
      const menu = document.querySelector("#foot-menu");
      const visibleItems = [...menu.querySelectorAll('[role="menuitem"]')].filter(
        (el) => getComputedStyle(el).display !== "none" && el.getBoundingClientRect().height > 0,
      );
      return {
        ariaExp: more.getAttribute("aria-expanded"),
        bgOpen: getComputedStyle(more).backgroundColor,
        firstItemId: visibleItems[0]?.id || "",
        foldedIds: visibleItems.filter((el) => el.closest(".foot-menu-folded")).map((el) => el.id),
      };
    });
    assert.equal(openState.ariaExp, "true");
    assert.equal(openState.firstItemId, "menu-fold-changelog", "changelog must be first item in More menu on foldable");
    assert.deepEqual(openState.foldedIds, ["menu-fold-changelog"], "only changelog is folded in More menu");

    // Tap #foot-more again to close -> must NOT leave gray --bg-3 sticky hover background!
    await page.locator("#foot-more").tap();
    await page.locator("#foot-menu").waitFor({ state: "hidden" });
    const closedBg = await page.evaluate(() => getComputedStyle(document.querySelector("#foot-more")).backgroundColor);
    assert.equal(closedBg, "rgba(0, 0, 0, 0)", `closing More must not leave sticky gray hover bg (got ${closedBg})`);

    // Navigate to changelog via More menu
    await page.locator("#foot-more").tap();
    await page.locator("#menu-fold-changelog").tap();
    await page.waitForFunction(() => location.hash === "#/changelog");

    // Keyboard focus on pill
    await page.evaluate(() => { location.hash = "#/duomu"; });
    await page.locator("#nav-devices").focus();
    const activeId = await page.evaluate(() => document.activeElement?.id || "");
    assert.equal(activeId, "nav-devices", "status pill must be keyboard focusable");
  }

  // 2) Partial offline (6/8) -> amber dot (NOT green!) and amber pill tint
  {
    const page = await openDemo(t, { width: 673, height: 730, mobile: true, compactSideW: 222, lang: "zh", offlineCount: 2 });
    const m = await readFooterLayout(page);
    assert.equal(m.connBg, m.colorAttn, `partial offline dot must be amber --attn (${m.colorAttn}), not green (${m.colorOk}); got ${m.connBg}`);
    assert.equal(m.pill.tone, "attn", "partial offline pill uses attn tone");
    assert.equal(m.pill.textClipped, false);
    assert.equal(m.footOverflowX, false);
  }

  // 3) Update available + Upgrading + Failed at 673px / 222px: icons NEVER disappear, pill reflects each state cleanly
  {
    const page = await openDemo(t, {
      width: 673, height: 730, mobile: true, compactSideW: 222, lang: "zh",
      query: "ha=update&clean",
      initScript: () => { window.__duomuDemoUpdateDelayMs = 60000; },
    });
    await page.waitForFunction(() => !document.querySelector("#update-note")?.hidden);
    const updReady = await readFooterLayout(page);
    assert.equal(updReady.pill.mode, "update", "update-ready mode on pill");
    assert.equal(updReady.pill.tone, "attn", "update-ready pill uses attn tone");
    assert.notEqual(updReady.upDisplay, "none", "update-ready pill shows inline up-arrow icon");
    assert.equal(updReady.updVisible, false, "separate #update-note hidden on foldable");
    assert.deepEqual(updReady.icons.map((b) => b.id), ["nav-wb", "nav-machines", "nav-prefs", "foot-more"]);
    assert.equal(updReady.footOverflowX, false);

    // Tap pill -> opens #ha-pop -> click Update All -> close popover -> check upgrading state at 673px / 222px
    await page.locator("#nav-devices").tap();
    await page.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });
    await page.locator('#ha-pop [data-ha-act="update-all"]').click();
    await page.locator("#ha-pop-foot.is-progress").waitFor({ state: "visible" });
    await page.keyboard.press("Escape");

    const upgrading = await readFooterLayout(page);
    assert.equal(upgrading.pill.mode, "updating", "upgrading mode on pill");
    assert.equal(upgrading.pill.tone, "info", "upgrading pill uses info tone");
    assert.notEqual(upgrading.spinDisplay, "none", "upgrading pill shows spinner");
    assert.equal(upgrading.connDisplay, "none", "upgrading pill hides static dot in favor of spinner");
    assert.deepEqual(
      upgrading.icons.map((b) => b.id),
      ["nav-wb", "nav-machines", "nav-prefs", "foot-more"],
      "Fix #2: upgrading at 673px must NOT hide footer icons",
    );
    assert.equal(upgrading.footOverflowX, false);
    assert.equal(upgrading.pill.textClipped, false);
  }

  // 4) Update failed state at 673px / 222px
  {
    const page = await openDemo(t, {
      width: 673, height: 730, mobile: true, compactSideW: 222, lang: "zh",
      query: "ha=update&clean",
      initScript: () => { window.__duomuDemoUpdateFail = new Set([""]); },
    });
    await page.waitForFunction(() => !document.querySelector("#update-note")?.hidden);
    await page.locator("#nav-devices").tap();
    await page.locator('#ha-pop [data-ha-act="update-all"]').click();
    await page.locator('#ha-pop [data-ha-act="retry-failed"]').waitFor({ state: "visible", timeout: 8000 });
    await page.keyboard.press("Escape");
    const failed = await readFooterLayout(page);
    assert.equal(failed.pill.mode, "failed");
    assert.equal(failed.pill.tone, "bad");
    assert.deepEqual(failed.icons.map((b) => b.id), ["nav-wb", "nav-machines", "nav-prefs", "foot-more"]);
    assert.equal(failed.footOverflowX, false);
    assert.equal(failed.pill.textClipped, false);
  }

  // 5) Workbench disabled (#nav-wb hidden) -> 3 icons cleanly aligned
  {
    const page = await openDemo(t, { width: 673, height: 730, mobile: true, compactSideW: 222, lang: "zh" });
    await page.evaluate(() => { document.querySelector("#nav-wb").hidden = true; });
    const m = await readFooterLayout(page);
    assert.deepEqual(m.icons.map((b) => b.id), ["nav-machines", "nav-prefs", "foot-more"]);
    assert.equal(m.footOverflowX, false);
    assert.equal(m.pill.textClipped, false);
  }
});

test("desktop (1440x900) and ordinary phone (390x844 portrait, 844x390 landscape) stay untouched", async (t) => {
  // Desktop 1440x900 mouse: all 5 icons visible, no pill style, partial-offline dot untouched, More menu has no folded changelog
  {
    const page = await openDemo(t, { width: 1440, height: 900, mobile: false, compactSideW: 0, lang: "zh", offlineCount: 2 });
    const m = await readFooterLayout(page);
    assert.deepEqual(
      m.icons.map((b) => b.id),
      ["nav-wb", "nav-changelog", "nav-machines", "nav-prefs", "foot-more"],
      "desktop keeps all 5 icons including changelog",
    );
    assert.notEqual(m.pill.radius, "999px", "desktop status must not turn into foldable pill");
    assert.equal(m.connBg, m.colorOk, "desktop partial-offline dot stays unchanged");
    assert.equal(m.spinDisplay, "none");
    assert.equal(m.upDisplay, "none");
    assert.equal(m.pill.ariaLabel, "", "P2-2: desktop #nav-devices must NOT get foldable aria-label");

    await page.locator("#foot-more").click();
    await page.locator("#foot-menu:not([hidden])").waitFor({ state: "visible" });
    const foldedVisible = await page.evaluate(() =>
      [...document.querySelectorAll("#foot-menu .foot-menu-folded [role='menuitem']")].filter(
        (el) => getComputedStyle(el).display !== "none" && el.getBoundingClientRect().height > 0,
      ).length,
    );
    assert.equal(foldedVisible, 0, "desktop idle More menu must not show folded changelog");
  }

  // Ordinary phone portrait (390x844 #/) and landscape (844x390 #/): untouched (including no aria-label override)
  for (const vp of [
    { width: 390, height: 844, name: "phone-portrait" },
    { width: 844, height: 390, name: "phone-landscape" },
  ]) {
    const page = await openDemo(t, { width: vp.width, height: vp.height, mobile: true, compactSideW: 0, hash: "#/", lang: "zh" });
    const m = await readFooterLayout(page);
    assert.deepEqual(
      m.icons.map((b) => b.id),
      ["nav-wb", "nav-changelog", "nav-machines", "nav-prefs", "foot-more"],
      `${vp.name}: keeps all 5 icons`,
    );
    assert.notEqual(m.pill.radius, "999px", `${vp.name}: must not use foldable pill style`);
    assert.equal(m.pill.ariaLabel, "", `${vp.name}: P2-2 #nav-devices must NOT get foldable aria-label`);
    await page.locator("#foot-more").tap();
    await page.locator("#foot-menu:not([hidden])").waitFor({ state: "visible" });
    const foldedVisible = await page.evaluate(() =>
      [...document.querySelectorAll("#foot-menu .foot-menu-folded [role='menuitem']")].filter(
        (el) => getComputedStyle(el).display !== "none" && el.getBoundingClientRect().height > 0,
      ).length,
    );
    assert.equal(foldedVisible, 0, `${vp.name}: idle More menu must not show folded changelog`);
  }

  // Breakpoint crossing: foldable 673 -> phone 390 removes aria-label, back to 673 restores it
  {
    const page = await openDemo(t, { width: 673, height: 730, mobile: true, compactSideW: 222, hash: "#/", lang: "zh" });
    const onFold = await page.evaluate(() => document.querySelector("#nav-devices").getAttribute("aria-label") || "");
    assert.ok(onFold.includes("8/8"), `foldable sets descriptive aria-label (got "${onFold}")`);
    await page.setViewportSize({ width: 390, height: 844 });
    await page.waitForTimeout(100);
    const onPhone = await page.evaluate(() => document.querySelector("#nav-devices").getAttribute("aria-label"));
    assert.equal(onPhone, null, "crossing from foldable to 390 phone must remove foldable aria-label");
    await page.setViewportSize({ width: 673, height: 730 });
    await page.waitForTimeout(100);
    const backFold = await page.evaluate(() => document.querySelector("#nav-devices").getAttribute("aria-label") || "");
    assert.ok(backFold.includes("8/8"), `crossing back to foldable restores aria-label (got "${backFold}")`);
  }
});

test("R1 fixes (P1-1, P1-2, P2-1): 222px 2/3-digit counts never clip, lagging+upgrade/fail priority, 0/8 offline, outage & switching", async (t) => {
  const assertNoClipWith4Icons = (m, label) => {
    assert.equal(m.footOverflowX, false, `${label}: footer must not overflow X`);
    assert.equal(m.pill.textClipped, false, `${label}: pill text "${m.pill.text}" must not clip`);
    assert.deepEqual(
      m.icons.map((b) => b.id),
      ["nav-wb", "nav-machines", "nav-prefs", "foot-more"],
      `${label}: keeps all 4 icons intact`,
    );
    for (const b of m.icons) {
      assert.ok(b.width >= 31.5 && b.width <= 34.5 && b.height >= 31.5 && b.height <= 34.5, `${label} ${b.id}: stays 32px (${b.width}x${b.height})`);
      assert.ok(b.hitH >= 43.5, `${label} ${b.id}: vertical hit >=44px (got ${b.hitH})`);
    }
    assert.ok(m.pill.right <= m.icons[0].left + 0.5, `${label}: pill never overlaps #nav-wb (${m.pill.right} > ${m.icons[0].left})`);
    assert.ok(m.pill.hitH >= 43.5 && m.pill.hitW >= 43.5, `${label}: pill hit >=44x44 (${m.pill.hitW}x${m.pill.hitH})`);
  };

  // P1-1: 222px counts: 8/8, 12/12 (normal + update), 10/12 upgrading, 100/100 (normal + update + upgrading)
  for (const sc of [
    { label: "222-8of8-normal", total: 8, query: "clean", expectText: "8/8" },
    { label: "222-8of8-update", total: 8, query: "ha=update&clean", expectText: "8/8", expectMode: "update" },
    { label: "222-12of12-normal", total: 12, query: "clean", expectText: "12/12" },
    { label: "222-12of12-update", total: 12, query: "ha=update&clean", expectText: "12/12", expectMode: "update" },
    { label: "222-100of100-normal", total: 100, query: "clean", expectText: "100/100" },
    { label: "222-100of100-update", total: 100, query: "ha=update&clean", expectText: "100/100", expectMode: "update" },
  ]) {
    const page = await openDemo(t, { width: 673, height: 730, mobile: true, compactSideW: 222, lang: "zh", total: sc.total, query: sc.query });
    if (sc.expectMode === "update") await page.waitForFunction(() => !document.querySelector("#update-note")?.hidden);
    const m = await readFooterLayout(page);
    assert.equal(m.pill.text, sc.expectText, `${sc.label}: pill text exact`);
    if (sc.expectMode) assert.equal(m.pill.mode, sc.expectMode, `${sc.label}: mode`);
    assertNoClipWith4Icons(m, sc.label);
  }

  // P1-1: 222px 10/12 upgrading & 100/101 (3-digit) upgrading
  for (const sc of [
    { label: "222-10of12-updating", total: 12, done: 10 },
    { label: "222-100of101-updating", total: 101, done: 100 },
  ]) {
    const page = await openDemo(t, {
      width: 673, height: 730, mobile: true, compactSideW: 222, lang: "zh", total: sc.total,
      query: "ha=update&clean",
      upgradeProgress: { done: sc.done },
    });
    await page.waitForFunction(() => document.querySelector("#nav-devices")?.dataset.pillMode === "updating");
    const m = await readFooterLayout(page);
    assert.equal(m.pill.mode, "updating", `${sc.label}: mode`);
    assert.equal(m.pill.tone, "info", `${sc.label}: tone`);
    assert.equal(m.pill.text, `${sc.done}/${sc.total}`, `${sc.label}: exact ratio`);
    assertNoClipWith4Icons(m, sc.label);
  }

  // P2-1: Lagging only (12/12 online) -> 222px shows amber dot + "滞后" / "Lag", aria-label has consistent 12/12 + lagging
  for (const lang of ["zh", "en"]) {
    const page = await openDemo(t, { width: 673, height: 730, mobile: true, compactSideW: 222, lang, total: 12, query: "ha=lagging&clean" });
    await page.waitForFunction(() => document.querySelector("#nav-devices")?.dataset.pillTone === "attn");
    const m = await readFooterLayout(page);
    assert.equal(m.pill.tone, "attn", `lagging-${lang}: amber pill`);
    assert.equal(m.connBg, m.colorAttn, `lagging-${lang}: amber dot`);
    assert.equal(m.pill.text, lang === "zh" ? "滞后" : "Lag", `lagging-${lang}: concise narrow cue instead of bare 12/12`);
    assert.ok(m.pill.ariaLabel.includes("12/12"), `lagging-${lang}: aria-label uses consistent 12/12 fleet count (got "${m.pill.ariaLabel}")`);
    assert.ok(lang === "zh" ? /滞后/.test(m.pill.ariaLabel) : /lag/i.test(m.pill.ariaLabel), `lagging-${lang}: aria-label mentions lagging`);
    assertNoClipWith4Icons(m, `lagging-${lang}`);
  }

  // P1-2: Lagging + Upgrading -> pill prioritizes blue updating, aria-label & #ha-pop keep BOTH lagging and updating
  {
    const page = await openDemo(t, {
      width: 673, height: 730, mobile: true, compactSideW: 222, lang: "zh", total: 8,
      query: "ha=update&clean", forceLagging: true,
      initScript: () => { window.__duomuDemoUpdateDelayMs = 4000; },
    });
    await page.waitForFunction(() => !document.querySelector("#update-note")?.hidden);
    await page.locator("#nav-devices").tap();
    await page.locator('#ha-pop [data-ha-act="update-all"]').click();
    await page.waitForFunction(() => document.querySelector("#nav-devices")?.dataset.pillMode === "updating");
    const popText = await page.locator("#ha-pop").textContent();
    assert.ok(/滞后/.test(popText) && /升级/.test(popText), `lag+updating popover keeps both states (got "${popText.slice(0, 120)}")`);
    await page.keyboard.press("Escape");
    const m = await readFooterLayout(page);
    assert.equal(m.pill.mode, "updating", "P1-2: lagging+updating prioritizes updating pill");
    assert.equal(m.pill.tone, "info");
    assert.ok(/升级/.test(m.pill.ariaLabel) && /滞后/.test(m.pill.ariaLabel), `P1-2: aria-label includes both updating and lagging (got "${m.pill.ariaLabel}")`);
    assertNoClipWith4Icons(m, "lag-updating");
  }

  // P1-2: Lagging + Failed -> pill prioritizes red failed, aria-label & #ha-pop keep BOTH lagging and failed
  {
    const page = await openDemo(t, {
      width: 673, height: 730, mobile: true, compactSideW: 222, lang: "zh", total: 8,
      query: "ha=update&clean", forceLagging: true,
      initScript: () => { window.__duomuDemoUpdateFail = new Set([""]); },
    });
    await page.waitForFunction(() => !document.querySelector("#update-note")?.hidden);
    await page.locator("#nav-devices").tap();
    await page.locator('#ha-pop [data-ha-act="update-all"]').click();
    await page.locator('#ha-pop [data-ha-act="retry-failed"]').waitFor({ state: "visible", timeout: 8000 });
    const popText = await page.locator("#ha-pop").textContent();
    assert.ok(/滞后/.test(popText) && /重试|失败/.test(popText), "lag+failed popover keeps both states");
    await page.keyboard.press("Escape");
    const m = await readFooterLayout(page);
    assert.equal(m.pill.mode, "failed", "P1-2: lagging+failed prioritizes failed pill");
    assert.equal(m.pill.tone, "bad");
    assert.ok(/失败/.test(m.pill.ariaLabel) && /滞后/.test(m.pill.ariaLabel), `P1-2: aria-label includes both failed and lagging (got "${m.pill.ariaLabel}")`);
    assertNoClipWith4Icons(m, "lag-failed");
  }

  // 0/8 all offline at 222px
  {
    const page = await openDemo(t, { width: 673, height: 730, mobile: true, compactSideW: 222, lang: "zh", total: 8, offlineCount: 8, primaryOffline: true });
    await page.waitForFunction(() => document.querySelector("#foot-pill-narrow")?.textContent?.trim() === "0/8");
    const m = await readFooterLayout(page);
    assert.equal(m.pill.mode, "offline");
    assert.equal(m.pill.tone, "attn");
    assert.equal(m.connBg, m.colorAttn);
    assert.equal(m.pill.text, "0/8");
    assert.ok(m.pill.ariaLabel.includes("0/8"), `0/8 aria-label (got "${m.pill.ariaLabel}")`);
    assertNoClipWith4Icons(m, "222-0of8-offline");
  }

  // Primary hub down (?ha=outage) & failover switching (forceSwitching) at 222px
  {
    const page = await openDemo(t, { width: 673, height: 730, mobile: true, compactSideW: 222, lang: "zh", query: "ha=outage&clean" });
    await page.waitForFunction(() => document.querySelector("#nav-devices")?.dataset.pillMode === "ha" && document.querySelector("#nav-devices")?.dataset.pillTone === "bad");
    // Hide the full-screen outage recovery shell overlay so elementFromPoint can verify footer hit boxes underneath
    await page.evaluate(() => { const sh = document.querySelector("#ha-recovery-shell"); if (sh) sh.hidden = true; });
    const m = await readFooterLayout(page);
    assert.equal(m.pill.tone, "bad");
    assert.equal(m.pill.text, "断开");
    assert.ok(/主服失联|断开/.test(m.pill.ariaLabel), `primary down aria-label (got "${m.pill.ariaLabel}")`);
    assertNoClipWith4Icons(m, "222-primary-down");
  }
  {
    const page = await openDemo(t, { width: 673, height: 730, mobile: true, compactSideW: 222, lang: "zh", forceSwitching: true });
    await page.waitForFunction(() => document.querySelector("#nav-devices")?.dataset.pillMode === "switching");
    const m = await readFooterLayout(page);
    assert.equal(m.pill.tone, "info");
    assert.equal(m.pill.text, "切换");
    assert.notEqual(m.spinDisplay, "none");
    assertNoClipWith4Icons(m, "222-switching");
  }
});

test("R2 P1: outage recovery Retry restores footer text, dot, and pill on desktop (1440), phone (390), and foldable (673)", async (t) => {
  for (const vp of [
    { name: "desktop-1440", width: 1440, height: 900, mobile: false, compactSideW: 0, hash: "#/duomu", fold: false },
    { name: "phone-390", width: 390, height: 844, mobile: true, compactSideW: 0, hash: "#/", fold: false },
    { name: "foldable-673", width: 673, height: 730, mobile: true, compactSideW: 222, hash: "#/duomu", fold: true },
  ]) {
    const page = await openDemo(t, {
      width: vp.width,
      height: vp.height,
      mobile: vp.mobile,
      compactSideW: vp.compactSideW,
      hash: vp.hash,
      lang: "zh",
      total: 8,
      query: "ha=outage&clean",
    });
    await page.locator("#ha-recovery-shell:not([hidden])").waitFor({ state: "visible" });
    await page.locator('#ha-recovery-shell [data-ha-act="rec-retry"]').click();
    await page.locator("#ha-recovery-shell").waitFor({ state: "hidden" });
    if (vp.fold) {
      const toggle = page.locator("#v-duomu .sidebar-toggle, .sidebar-toggle").first();
      if ((await page.locator("#app.sidebar-collapsed").count()) && (await toggle.isVisible())) {
        await toggle.tap();
      }
      await page.locator("#nav-devices").waitFor({ state: "visible" });
    }
    const state = await page.evaluate(() => {
      const dev = document.querySelector("#nav-devices");
      const conn = document.querySelector("#conn");
      const full = document.querySelector("#herdr-status");
      const narrow = document.querySelector("#foot-pill-narrow");
      const probe = (v) => {
        const d = document.createElement("span");
        d.style.backgroundColor = `var(${v})`;
        document.body.appendChild(d);
        const bg = getComputedStyle(d).backgroundColor;
        d.remove();
        return bg;
      };
      return {
        isBad: dev.classList.contains("is-bad"),
        connClass: conn.className,
        connBg: getComputedStyle(conn).backgroundColor,
        colorOk: probe("--ok"),
        fullText: full?.textContent?.trim() || "",
        pillText: narrow?.textContent?.trim() || "",
        pillMode: dev.dataset.pillMode || "",
        pillTone: dev.dataset.pillTone || "",
        ariaLabel: dev.getAttribute("aria-label"),
      };
    });
    assert.equal(state.isBad, false, `${vp.name}: #nav-devices must clear is-bad after retry`);
    assert.equal(state.connBg, state.colorOk, `${vp.name}: #conn dot must return to green --ok (class="${state.connClass}")`);
    assert.ok(!/失联|断开/.test(state.fullText), `${vp.name}: #herdr-status must not stay stuck on outage text (got "${state.fullText}")`);
    assert.ok(state.fullText.includes("8/8"), `${vp.name}: #herdr-status restores 8/8 online (got "${state.fullText}")`);
    if (vp.fold) {
      assert.equal(state.pillMode, "normal", `${vp.name}: pill mode returns to normal`);
      assert.equal(state.pillTone, "", `${vp.name}: pill tone clears`);
      assert.equal(state.pillText, "8/8", `${vp.name}: pill text restores 8/8`);
      assert.ok((state.ariaLabel || "").includes("8/8"), `${vp.name}: foldable aria-label restores 8/8`);
    } else {
      assert.equal(state.ariaLabel, null, `${vp.name}: non-foldable keeps main aria-label behavior (null)`);
    }
  }
});

test("footer transition/updating text matches normal online font-weight on desktop (1440), phone (390), and foldable (673)", async (t) => {
  const readWeight = (page) => page.evaluate(() => {
    const dev = document.querySelector("#nav-devices");
    const visText = [...dev.querySelectorAll("#herdr-status, #herdr-status-short, .foot-pill-text")]
      .find((el) => getComputedStyle(el).display !== "none");
    const transit = visText?.querySelector(".foot-transit-part") || null;
    const probe = (v) => {
      const d = document.createElement("span");
      d.style.color = `var(${v})`;
      document.body.appendChild(d);
      const c = getComputedStyle(d).color;
      d.remove();
      return c;
    };
    return {
      text: visText?.textContent?.trim() || "",
      baseWeight: visText ? getComputedStyle(visText).fontWeight : "",
      transitText: transit?.textContent?.trim() || "",
      transitWeight: transit ? getComputedStyle(transit).fontWeight : "",
      transitColor: transit ? getComputedStyle(transit).color : "",
      colorAttn: probe("--attn"),
    };
  });

  for (const vp of [
    { name: "desktop-1440", width: 1440, height: 900, mobile: false, compactSideW: 0, hash: "#/collie" },
    { name: "phone-390", width: 390, height: 844, mobile: true, compactSideW: 0, hash: "#/" },
    { name: "foldable-673", width: 673, height: 730, mobile: true, compactSideW: 222, hash: "#/collie" },
  ]) {
    const pNorm = await openDemo(t, {
      width: vp.width, height: vp.height, mobile: vp.mobile, compactSideW: vp.compactSideW, hash: vp.hash,
      lang: "zh", total: 8, query: "clean",
    });
    const norm = await readWeight(pNorm);

    // Mixed transition state (downloading + restarting -> "3/8 在线 · 5 过渡中")
    const pTrans = await openDemo(t, {
      width: vp.width, height: vp.height, mobile: vp.mobile, compactSideW: vp.compactSideW, hash: vp.hash,
      lang: "zh", total: 8, query: "ha=update&clean",
      upgradeProgress: { done: 3 },
    });
    const trans = await readWeight(pTrans);
    assert.equal(trans.baseWeight, norm.baseWeight, `${vp.name}: transition base weight matches normal (${trans.baseWeight} vs ${norm.baseWeight})`);
    if (vp.name !== "foldable-673") {
      assert.ok(trans.transitText.length > 0, `${vp.name}: expected .foot-transit-part during transition (got "${trans.text}")`);
      assert.equal(trans.transitWeight, norm.baseWeight, `${vp.name}: "${trans.transitText}" must not bold vs normal (${trans.transitWeight} vs ${norm.baseWeight})`);
      assert.equal(trans.transitColor, trans.colorAttn, `${vp.name}: transit text keeps --attn color`);
    }
  }
});

test("foldable unfolded: dragging sidebar wider reveals #nav-changelog (deduping More), dragging narrower folds it back, and longest status texts never clip", async (t) => {
  const readMoreItems = async (page) => {
    await page.locator("#foot-more").tap();
    await page.locator("#foot-menu:not([hidden])").waitFor({ state: "visible" });
    const info = await page.evaluate(() => {
      const menu = document.querySelector("#foot-menu");
      const vis = [...menu.querySelectorAll('[role="menuitem"]')].filter(
        (el) => getComputedStyle(el).display !== "none" && el.getBoundingClientRect().height > 0,
      );
      const sep = menu.querySelector(".foot-menu-folded-sep");
      return {
        firstId: vis[0]?.id || "",
        hasFoldChangelog: vis.some((el) => el.id === "menu-fold-changelog"),
        sepVisible: Boolean(sep && getComputedStyle(sep).display !== "none" && sep.getBoundingClientRect().height > 0),
      };
    });
    await page.locator("#foot-more").tap();
    await page.locator("#foot-menu").waitFor({ state: "hidden" });
    return info;
  };

  const setCompactW = async (page, w) => {
    await page.evaluate((val) => {
      document.querySelector("#app").style.setProperty("--compact-side-w", `${val}px`);
    }, w);
    await page.waitForFunction(
      (target) => Math.abs(document.querySelector(".side").getBoundingClientRect().width - target) < 0.05,
      w,
      { timeout: 1500 },
    );
  };

  // 1) Drag wider & drag narrower via real pointer drag on #side-grip (820x900, zh)
  {
    const page = await openDemo(t, { width: 820, height: 900, mobile: true, compactSideW: 222, lang: "zh" });
    const narrow = await readFooterLayout(page);
    assert.deepEqual(narrow.icons.map((b) => b.id), ["nav-wb", "nav-machines", "nav-prefs", "foot-more"], "narrow 222px hides #nav-changelog");
    const moreNarrow = await readMoreItems(page);
    assert.equal(moreNarrow.firstId, "menu-fold-changelog", "narrow More puts changelog first");
    assert.equal(moreNarrow.hasFoldChangelog, true);
    assert.equal(moreNarrow.sepVisible, true);

    // Drag #side-grip right from 222px to ~356px
    const grip = await page.locator("#side-grip").boundingBox();
    assert.ok(grip, "side-grip exists");
    await page.mouse.move(grip.x + grip.width / 2, grip.y + grip.height / 2);
    await page.mouse.down();
    for (let dx = 16; dx <= 140; dx += 16) {
      await page.mouse.move(grip.x + grip.width / 2 + dx, grip.y + grip.height / 2);
    }
    await page.mouse.up();
    await page.waitForTimeout(60);

    const wide = await readFooterLayout(page);
    assert.ok(wide.footW >= 340, `dragged wider (got footW=${wide.footW})`);
    assert.equal(wide.footH, 49, "row height stays 49px after dragging wider");
    assert.equal(wide.footOverflowX, false);
    assert.equal(wide.pill.textClipped, false);
    assert.deepEqual(
      wide.icons.map((b) => b.id),
      ["nav-wb", "nav-changelog", "nav-machines", "nav-prefs", "foot-more"],
      "wide sidebar reveals #nav-changelog in exact order",
    );
    // Check identical icon size and uniform gaps across all 5 icons
    const gaps = [];
    for (let i = 0; i < wide.icons.length; i++) {
      const b = wide.icons[i];
      assert.ok(Math.abs(b.width - 32) <= 0.5 && Math.abs(b.height - 32) <= 0.5, `${b.id} stays 32x32`);
      assert.ok(b.hitH >= 43.5, `${b.id} keeps >=44px vertical touch hit`);
      if (i > 0) gaps.push(Math.round((b.left - wide.icons[i - 1].right) * 10) / 10);
    }
    assert.ok(gaps.every((g) => Math.abs(g - gaps[0]) <= 0.5), `uniform icon spacing across all 5 icons: ${JSON.stringify(gaps)}`);

    const moreWide = await readMoreItems(page);
    assert.equal(moreWide.hasFoldChangelog, false, "wide More must NOT duplicate changelog");
    assert.equal(moreWide.sepVisible, false, "wide More hides folded separator");
    assert.equal(moreWide.firstId, "menu-connect", "wide More starts directly with Connect");

    // Drag #side-grip back narrower to ~230px -> changelog hides and reappears in More
    const grip2 = await page.locator("#side-grip").boundingBox();
    await page.mouse.move(grip2.x + grip2.width / 2, grip2.y + grip2.height / 2);
    await page.mouse.down();
    for (let dx = -16; dx >= -130; dx -= 16) {
      await page.mouse.move(grip2.x + grip2.width / 2 + dx, grip2.y + grip2.height / 2);
    }
    await page.mouse.up();
    await page.waitForTimeout(60);

    const backNarrow = await readFooterLayout(page);
    assert.deepEqual(
      backNarrow.icons.map((b) => b.id),
      ["nav-wb", "nav-machines", "nav-prefs", "foot-more"],
      "dragging narrower hides #nav-changelog again",
    );
    assert.equal(backNarrow.footH, 49);
    const moreBack = await readMoreItems(page);
    assert.equal(moreBack.firstId, "menu-fold-changelog", "dragging narrower restores changelog in More");
  }

  // 2) R1 #1: Real pointer drag 288<->289px & default boundary 268<->269px / 271<->272px with ZH 8/8 online: zero oscillation
  {
    const page = await openDemo(t, { width: 820, height: 900, mobile: true, compactSideW: 288, lang: "zh" });
    const grip = await page.locator("#side-grip").boundingBox();
    assert.ok(grip, "side-grip exists at 288px");
    await page.mouse.move(grip.x + grip.width / 2, grip.y + grip.height / 2);
    await page.mouse.down();
    for (let i = 0; i < 4; i++) {
      await page.mouse.move(grip.x + grip.width / 2 + 1, grip.y + grip.height / 2);
      await page.waitForTimeout(20);
      const w1 = await page.evaluate(() => Math.round(document.querySelector("#nav-changelog").getBoundingClientRect().width));
      assert.equal(w1, 32, `288->289px pass ${i}: #nav-changelog stays steadily shown`);
      await page.mouse.move(grip.x + grip.width / 2, grip.y + grip.height / 2);
      await page.waitForTimeout(20);
      const w0 = await page.evaluate(() => Math.round(document.querySelector("#nav-changelog").getBoundingClientRect().width));
      assert.equal(w0, 32, `289->288px pass ${i}: #nav-changelog stays steadily shown`);
    }
    await page.mouse.up();

    // Default width (268px) stays folded; dragging past 271px reveals #nav-changelog and hysteresis keeps it open at 270px
    await setCompactW(page, 268);
    assert.equal(await page.evaluate(() => Math.round(document.querySelector("#nav-changelog").getBoundingClientRect().width)), 0, "default 268px stays folded");
    await setCompactW(page, 269);
    assert.equal(await page.evaluate(() => Math.round(document.querySelector("#nav-changelog").getBoundingClientRect().width)), 0, "269px stays folded inside default deadband");
    await setCompactW(page, 272);
    assert.equal(await page.evaluate(() => Math.round(document.querySelector("#nav-changelog").getBoundingClientRect().width)), 32, "272px reveals #nav-changelog");
    for (let i = 0; i < 3; i++) {
      await setCompactW(page, 270);
      assert.equal(await page.evaluate(() => Math.round(document.querySelector("#nav-changelog").getBoundingClientRect().width)), 32, `272->270px pass ${i}: hysteresis keeps #nav-changelog open`);
      await setCompactW(page, 272);
      assert.equal(await page.evaluate(() => Math.round(document.querySelector("#nav-changelog").getBoundingClientRect().width)), 32, `270->272px pass ${i}: stays open`);
    }
    await setCompactW(page, 268);
    assert.equal(await page.evaluate(() => Math.round(document.querySelector("#nav-changelog").getBoundingClientRect().width)), 0, "returning to default 268px folds #nav-changelog");
  }

  // 3) R1 #2: Focus handoff when #menu-fold-changelog or #nav-changelog hides across breakpoint (never drops to BODY)
  {
    const page = await openDemo(t, { width: 640, height: 900, mobile: true, compactSideW: 340, lang: "zh" });
    await page.locator("#foot-more").tap();
    await page.locator("#foot-menu:not([hidden])").waitFor({ state: "visible" });
    await page.keyboard.press("Home");
    assert.equal(await page.evaluate(() => document.activeElement?.id), "menu-fold-changelog", "Home focuses #menu-fold-changelog when clamped narrow (260px)");
    // Widen viewport -> 340px unclamped -> #menu-fold-changelog hides while menu stays open -> focus hands off to next visible menuitem (#menu-connect)
    await page.setViewportSize({ width: 820, height: 900 });
    await page.waitForFunction(() => document.activeElement?.id === "menu-connect");
    assert.equal(await page.evaluate(() => !document.querySelector("#foot-menu").hidden), true, "More menu stays open on widen");
    assert.equal(await page.evaluate(() => document.activeElement?.id), "menu-connect", "focus hands off from hidden #menu-fold-changelog to #menu-connect");
    await page.keyboard.press("Escape");

    // Reverse: focus #nav-changelog at 820x900 (340px), narrow viewport to 640x900 (260px) -> focus hands off to #foot-more
    await page.locator("#nav-changelog").focus();
    assert.equal(await page.evaluate(() => document.activeElement?.id), "nav-changelog");
    await page.setViewportSize({ width: 640, height: 900 });
    await page.waitForFunction(() => document.activeElement?.id === "foot-more");
    assert.equal(await page.evaluate(() => document.activeElement?.id), "foot-more", "focus hands off from hidden #nav-changelog to #foot-more");
  }

  // 4) R1 #3: First-paint / refresh stability with 650ms delayed /api/ha/status & /api/devices (no show-then-hide flash)
  for (const cfg of [
    { sideW: 295, expectW: 32, label: "295px-delayed-update" },
    { sideW: 340, expectW: 32, label: "340px-delayed-update" },
  ]) {
    const page = await openDemo(t, {
      width: 820, height: 900, mobile: true, compactSideW: cfg.sideW, lang: "zh",
      query: "ha=update&clean", apiDelayMs: 650,
    });
    const samples = [];
    for (let i = 0; i < 16; i++) {
      samples.push(await page.evaluate(() => Math.round(document.querySelector("#nav-changelog").getBoundingClientRect().width)));
      await page.waitForTimeout(60);
    }
    await page.waitForFunction(() => !document.querySelector("#update-note")?.hidden);
    samples.push(await page.evaluate(() => Math.round(document.querySelector("#nav-changelog").getBoundingClientRect().width)));
    assert.ok(
      samples.every((w) => w === cfg.expectW),
      `${cfg.label}: #nav-changelog width must stay constant (${cfg.expectW}) across 650ms delayed load, got [${samples.join(",")}]`,
    );
  }

  // 5) R1 #4: English "Upd 10/12" with NORMAL animations (not reducedMotion) dragging 297<->299px & 330px: zero spinner-bbox flicker
  {
    const page = await openDemo(t, {
      width: 820, height: 900, mobile: true, compactSideW: 297, lang: "en", total: 12,
      query: "ha=update&clean", upgradeProgress: { done: 10 }, reducedMotion: "no-preference",
    });
    await page.waitForFunction(() => document.querySelector("#nav-devices")?.dataset.pillMode === "updating");
    const grip = await page.locator("#side-grip").boundingBox();
    await page.mouse.move(grip.x + grip.width / 2, grip.y + grip.height / 2);
    await page.mouse.down();
    const widths = [];
    for (let i = 0; i < 12; i++) {
      const dx = i % 2 === 0 ? 2 : 0;
      await page.mouse.move(grip.x + grip.width / 2 + dx, grip.y + grip.height / 2);
      await page.waitForTimeout(25);
      widths.push(await page.evaluate(() => Math.round(document.querySelector("#nav-changelog").getBoundingClientRect().width)));
    }
    await page.mouse.up();
    // Once revealed at 299px, dragging back to 297px stays open (at most one 0->32 transition, never 32->0 oscillation)
    let flips = 0;
    for (let i = 1; i < widths.length; i++) if (widths[i] !== widths[i - 1]) flips++;
    assert.ok(flips <= 1, `EN Upd 10/12 live-spin drag 297<->299 must not oscillate (flips=${flips}, widths=[${widths.join(",")}])`);

    await setCompactW(page, 330);
    for (let i = 0; i < 8; i++) {
      await page.waitForTimeout(35);
      const m = await readFooterLayout(page);
      assert.ok(m.icons.some((b) => b.id === "nav-changelog"), `EN Upd 10/12 live-spin @330px frame ${i} stays visible`);
      assert.equal(m.pill.textClipped, false, `EN Upd 10/12 live-spin @330px frame ${i} pill never clips`);
    }
  }

  // 6) Longest status texts (online, syncing, partial offline, updating 10/12, update 12/12 & 100/100, failed) in both ZH and EN
  const scenarios = [
    { name: "syncing-zh", lang: "zh", setup: "syncing" },
    { name: "syncing-en", lang: "en", setup: "syncing" },
    { name: "partial-offline-en", lang: "en", setup: "normal", total: 12, offlineCount: 2 },
    { name: "updating-10of12-zh", lang: "zh", setup: "updating", total: 12, upgradeProgress: { done: 10 } },
    { name: "updating-10of12-en", lang: "en", setup: "updating", total: 12, upgradeProgress: { done: 10 } },
    { name: "update-12of12-zh", lang: "zh", setup: "update", total: 12, query: "ha=update&clean" },
    { name: "update-12of12-en", lang: "en", setup: "update", total: 12, query: "ha=update&clean" },
    { name: "update-100of100-en", lang: "en", setup: "update", total: 100, query: "ha=update&clean" },
    { name: "failed-en", lang: "en", setup: "failed", total: 8, query: "ha=update&clean" },
  ];

  for (const sc of scenarios) {
    const page = await openDemo(t, {
      width: 820, height: 900, mobile: true, compactSideW: 222,
      lang: sc.lang,
      total: sc.total || 8,
      offlineCount: sc.offlineCount || 0,
      query: sc.query || "clean",
      upgradeProgress: sc.upgradeProgress || null,
      initScript: sc.setup === "failed"
        ? () => { window.__duomuDemoUpdateFail = new Set([""]); }
        : sc.setup === "syncing"
          ? () => {
              const origES = window.EventSource;
              window.EventSource = class extends origES {
                constructor() { super("about:blank"); }
              };
            }
          : null,
    });
    if (sc.setup === "syncing") {
      await page.evaluate(() => {
        const dev = document.querySelector("#nav-devices");
        dev.dataset.pillMode = "syncing";
        dev.dataset.pillTone = "";
        document.querySelector("#foot-pill-narrow").textContent = "…";
        document.querySelector("#foot-pill-wide").textContent = document.documentElement.lang === "en" ? "Syncing…" : "同步中…";
      });
    } else if (sc.setup === "update") {
      await page.waitForFunction(() => !document.querySelector("#update-note")?.hidden);
    } else if (sc.setup === "updating") {
      await page.waitForFunction(() => document.querySelector("#nav-devices")?.dataset.pillMode === "updating");
    } else if (sc.setup === "failed") {
      await page.waitForFunction(() => !document.querySelector("#update-note")?.hidden);
      await page.locator("#nav-devices").tap();
      await page.locator('#ha-pop [data-ha-act="update-all"]').click();
      await page.locator('#ha-pop [data-ha-act="retry-failed"]').waitFor({ state: "visible", timeout: 8000 });
      await page.keyboard.press("Escape");
    }

    // Sweep narrow (222, 268) -> mid (293, 330) -> max (360): pill NEVER clips, More stays deduped, monotonic reveal
    let revealed = false;
    for (const w of [222, 268, 293, 330, 360]) {
      await setCompactW(page, w);
      const m = await readFooterLayout(page);
      assert.equal(m.footOverflowX, false, `${sc.name}@${w}: no footer X overflow`);
      assert.equal(m.pill.textClipped, false, `${sc.name}@${w}: pill "${m.pill.text}" must never clip to ellipsis`);
      assert.equal(m.pill.pillClipped, false, `${sc.name}@${w}: pill box not clipped`);
      assert.equal(m.footH, 49, `${sc.name}@${w}: row height stays 49px`);
      assert.ok(m.pill.right <= m.icons[0].left + 0.5, `${sc.name}@${w}: pill never overlaps first icon`);
      const hasCl = m.icons.some((b) => b.id === "nav-changelog");
      if (w <= 268) {
        assert.equal(hasCl, false, `${sc.name}@${w}: default/narrow keeps 4 icons`);
      } else {
        assert.ok(!revealed || hasCl, `${sc.name}@${w}: once revealed while widening, must not fold back`);
        revealed = hasCl;
      }
      if (w === 360) {
        assert.deepEqual(
          m.icons.map((b) => b.id),
          ["nav-wb", "nav-changelog", "nav-machines", "nav-prefs", "foot-more"],
          `${sc.name}@360: max width shows all 5 icons including changelog`,
        );
        const more = await readMoreItems(page);
        assert.equal(more.hasFoldChangelog, false, `${sc.name}@360: More must not duplicate changelog`);
        assert.equal(more.sepVisible, false, `${sc.name}@360: More hides folded separator`);
      }
    }
  }
});

test("foldable unfolded (710, 673, 720, 760): default width stays folded, dragged-to-max reveals #nav-changelog for common states (ZH/EN) and folds only when long status truly cannot fit", async (t) => {
  const readMore = async (page) => {
    await page.locator("#foot-more").tap();
    await page.locator("#foot-menu:not([hidden])").waitFor({ state: "visible" });
    const info = await page.evaluate(() => {
      const menu = document.querySelector("#foot-menu");
      const vis = [...menu.querySelectorAll('[role="menuitem"]')].filter(
        (el) => getComputedStyle(el).display !== "none" && el.getBoundingClientRect().height > 0,
      );
      const sep = menu.querySelector(".foot-menu-folded-sep");
      return {
        firstId: vis[0]?.id || "",
        hasFoldChangelog: vis.some((el) => el.id === "menu-fold-changelog"),
        sepVisible: Boolean(sep && getComputedStyle(sep).display !== "none" && sep.getBoundingClientRect().height > 0),
      };
    });
    await page.locator("#foot-more").tap();
    await page.locator("#foot-menu").waitFor({ state: "hidden" });
    return info;
  };

  // 1) All 4 foldable widths (user's 710, 673, 720, 760): default width stays folded; dragged-to-max reveals #nav-changelog in ZH & EN
  for (const vp of [
    { width: 710, maxSide: 330 },
    { width: 673, maxSide: 293 },
    { width: 720, maxSide: 340 },
    { width: 760, maxSide: 360 },
  ]) {
    for (const lang of ["zh", "en"]) {
      // Default width (268px): keeps changelog folded in More
      {
        const page = await openDemo(t, { width: vp.width, height: 760, mobile: true, compactSideW: 0, lang });
        const m = await readFooterLayout(page);
        assert.deepEqual(
          m.icons.map((b) => b.id),
          ["nav-wb", "nav-machines", "nav-prefs", "foot-more"],
          `${vp.width}-${lang}-default: default width keeps 4 icons`,
        );
        const more = await readMore(page);
        assert.equal(more.hasFoldChangelog, true, `${vp.width}-${lang}-default: More keeps changelog`);
        assert.equal(more.firstId, "menu-fold-changelog", `${vp.width}-${lang}-default: changelog first in More`);
      }

      // Dragged all the way to max via real pointer drag on #side-grip
      {
        const page = await openDemo(t, { width: vp.width, height: 760, mobile: true, compactSideW: 0, lang });
        const grip = await page.locator("#side-grip").boundingBox();
        assert.ok(grip, `${vp.width}-${lang}: side-grip visible`);
        await page.mouse.move(grip.x + grip.width / 2, grip.y + grip.height / 2);
        await page.mouse.down();
        for (let x = grip.x + grip.width / 2 + 20; x <= vp.width - 100; x += 24) {
          await page.mouse.move(x, grip.y + grip.height / 2);
        }
        await page.mouse.up();
        await page.waitForTimeout(80);

        const m = await readFooterLayout(page);
        assert.ok(Math.abs(m.footW - (vp.maxSide - 1)) <= 2, `${vp.width}-${lang}-max: sidebar clamped to max ${vp.maxSide} (footW=${m.footW})`);
        assert.deepEqual(
          m.icons.map((b) => b.id),
          ["nav-wb", "nav-changelog", "nav-machines", "nav-prefs", "foot-more"],
          `${vp.width}-${lang}-max: common status reveals #nav-changelog at max width`,
        );
        assert.equal(m.footOverflowX, false, `${vp.width}-${lang}-max: no X overflow`);
        assert.equal(m.pill.textClipped, false, `${vp.width}-${lang}-max: pill text not clipped`);
        assert.equal(m.pill.pillClipped, false, `${vp.width}-${lang}-max: pill box not clipped`);
        assert.equal(m.iconsOwnHit, true, `${vp.width}-${lang}-max: all 5 icons hit themselves cleanly`);
        for (let i = 0; i < m.icons.length; i++) {
          assert.ok(m.icons[i].hitH >= 43.5, `${vp.width}-${lang}-max ${m.icons[i].id}: >=44px hit height`);
          if (i > 0) assert.ok(m.icons[i - 1].hitRight <= m.icons[i].hitLeft + 0.5, `${vp.width}-${lang}-max: adjacent icons do not steal hits`);
        }
        const more = await readMore(page);
        assert.equal(more.hasFoldChangelog, false, `${vp.width}-${lang}-max: More removes changelog when icon is shown`);
        assert.equal(more.sepVisible, false, `${vp.width}-${lang}-max: More hides folded separator`);
      }
    }
  }

  // 2) Long & 710px status matrix at max width (ZH/EN, with/without update, single-digit & 100/100):
  //    prefer showing #nav-changelog by shortening to compact pill when wide text won't fit the live font's
  //    measured remaining width, expanding to wide pill when space permits, never overflowing/overlapping/clipping
  //    or duplicating changelog in More.
  const longCases = [
    // 673 max (293px side / 272px content): update copy is too wide for any font -> compact pill + 5 icons
    { width: 673, lang: "zh", total: 8, query: "ha=update&clean", label: "673-max-zh-update" },
    { width: 673, lang: "en", total: 12, query: "ha=update&clean", label: "673-max-en-12-update" },
    // 710 max (330px side / 309px content): ZH/EN, normal & update, single-digit & 100/100, plus Upd 10/12
    { width: 710, lang: "zh", total: 8, query: "clean", label: "710-max-zh-8-normal" },
    { width: 710, lang: "en", total: 8, query: "clean", label: "710-max-en-8-normal" },
    { width: 710, lang: "zh", total: 100, query: "clean", label: "710-max-zh-100-normal" },
    { width: 710, lang: "en", total: 100, query: "clean", label: "710-max-en-100-normal" },
    { width: 710, lang: "zh", total: 8, query: "ha=update&clean", label: "710-max-zh-8-update" },
    { width: 710, lang: "en", total: 8, query: "ha=update&clean", label: "710-max-en-8-update" },
    { width: 710, lang: "zh", total: 100, query: "ha=update&clean", label: "710-max-zh-100-update" },
    { width: 710, lang: "en", total: 100, query: "ha=update&clean", label: "710-max-en-100-update" },
    { width: 710, lang: "en", total: 12, query: "ha=update&clean", upgradeProgress: { done: 10 }, label: "710-max-en-upd-10of12" },
    // 720 max (340px side / 319px content) & 760 max (360px side / 339px content): 100/100 · New
    { width: 720, lang: "en", total: 100, query: "ha=update&clean", label: "720-max-en-100-update" },
    { width: 760, lang: "en", total: 100, query: "ha=update&clean", label: "760-max-en-100-update" },
  ];
  let sawWide = 0;
  let sawCompact = 0;
  for (const sc of longCases) {
    const page = await openDemo(t, {
      width: sc.width, height: 760, mobile: true, compactSideW: 400,
      lang: sc.lang, total: sc.total, query: sc.query, upgradeProgress: sc.upgradeProgress || null,
    });
    if (sc.upgradeProgress) {
      await page.waitForFunction(() => document.querySelector("#nav-devices")?.dataset.pillMode === "updating");
    } else if (sc.query.includes("ha=update")) {
      await page.waitForFunction(() => !document.querySelector("#update-note")?.hidden);
    } else {
      await page.waitForFunction(() => document.querySelector("#nav-devices")?.dataset.pillMode === "normal");
    }
    const m = await readFooterLayout(page);
    const budget = await measureWideBudget(page);
    assert.equal(m.footOverflowX, false, `${sc.label}: no X overflow`);
    assert.equal(m.footOverflowY, false, `${sc.label}: no Y overflow`);
    assert.equal(m.docOverflowX, false, `${sc.label}: no page X overflow`);
    assert.equal(m.pill.textClipped, false, `${sc.label}: pill "${m.pill.text}" never clips`);
    assert.equal(m.pill.pillClipped, false, `${sc.label}: pill box never clips`);
    assert.deepEqual(
      m.icons.map((b) => b.id),
      ["nav-wb", "nav-changelog", "nav-machines", "nav-prefs", "foot-more"],
      `${sc.label}: #nav-changelog revealed in 5-icon order (pill="${m.pill.text}", avail=${budget.availW.toFixed(1)}, narrowNeed=${budget.narrowNeededW.toFixed(1)})`,
    );
    assert.ok(m.pill.right <= m.icons[0].left + 0.5, `${sc.label}: pill does not overlap #nav-wb`);
    assert.ok(m.pill.hitRight <= m.icons[0].hitLeft + 0.5, `${sc.label}: pill hit does not overlap #nav-wb hit`);
    assert.equal(m.pill.ownHit, true, `${sc.label}: pill hits itself cleanly`);
    assert.equal(m.iconsOwnHit, true, `${sc.label}: all 5 icons hit themselves cleanly`);
    for (let i = 0; i < m.icons.length; i++) {
      assert.ok(m.icons[i].hitH >= 43.5, `${sc.label} ${m.icons[i].id}: >=44px hit height`);
      if (i > 0) assert.ok(m.icons[i - 1].hitRight <= m.icons[i].hitLeft + 0.5, `${sc.label}: adjacent icons do not steal hits`);
    }
    assertPillForm(m, budget, sc.label);
    if (budget.isWide) {
      sawWide++;
      assert.ok(
        m.icons[0].left - m.pill.right >= budget.footGap - 0.5,
        `${sc.label}: wide pill keeps >=${budget.footGap}px gap before #nav-wb (got ${(m.icons[0].left - m.pill.right).toFixed(1)}px)`,
      );
    } else {
      sawCompact++;
    }
    const more = await readMore(page);
    assert.equal(more.hasFoldChangelog, false, `${sc.label}: More menu removes changelog when icon is shown`);
    assert.equal(more.sepVisible, false, `${sc.label}: More menu hides folded separator`);
  }
  assert.ok(sawWide > 0 && sawCompact > 0, `longCases must exercise both wide (${sawWide}) and compact (${sawCompact}) modes`);

  // 3) Cross-branch resilience (#t109310 / R1 P1-1): all 4 foldable widths (673, 710, 720, 760)
  //    dragged from default to max with +6px left padding (12px -> 18px) still reveal #nav-changelog (shortening pill if needed)
  for (const vp of [
    { width: 673, maxSide: 293 },
    { width: 710, maxSide: 330 },
    { width: 720, maxSide: 340 },
    { width: 760, maxSide: 360 },
  ]) {
    for (const lang of ["zh", "en"]) {
      const page = await openDemo(t, { width: vp.width, height: 760, mobile: true, compactSideW: 0, lang });
      await page.evaluate(() => {
        document.querySelector(".side-foot").style.paddingLeft = "18px";
      });
      await page.waitForTimeout(40);
      const beforeDrag = await readFooterLayout(page);
      assert.deepEqual(
        beforeDrag.icons.map((b) => b.id),
        ["nav-wb", "nav-machines", "nav-prefs", "foot-more"],
        `${vp.width}-${lang}-pad18-default: default width stays folded`,
      );
      const grip = await page.locator("#side-grip").boundingBox();
      await page.mouse.move(grip.x + grip.width / 2, grip.y + grip.height / 2);
      await page.mouse.down();
      for (let x = grip.x + grip.width / 2 + 20; x <= vp.width - 100; x += 24) {
        await page.mouse.move(x, grip.y + grip.height / 2);
      }
      await page.mouse.up();
      await page.waitForTimeout(80);
      const m = await readFooterLayout(page);
      assert.deepEqual(
        m.icons.map((b) => b.id),
        ["nav-wb", "nav-changelog", "nav-machines", "nav-prefs", "foot-more"],
        `${vp.width}-${lang}-max-pad18: #nav-changelog reveals with +6px left padding`,
      );
      assert.equal(m.footOverflowX, false, `${vp.width}-${lang}-max-pad18: no X overflow`);
      assert.equal(m.pill.textClipped, false, `${vp.width}-${lang}-max-pad18: pill "${m.pill.text}" not clipped`);
      assert.equal(m.iconsOwnHit, true, `${vp.width}-${lang}-max-pad18: all 5 icons hit cleanly`);
      const more = await readMore(page);
      assert.equal(more.hasFoldChangelog, false, `${vp.width}-${lang}-max-pad18: More removes changelog`);
    }
  }
});

test("R1 P1-2: online count crossing digits (9/10 <-> 10/10 at 710px EN fixed 300px) never toggles #nav-changelog or shifts #nav-wb", async (t) => {
  const page = await openDemo(t, {
    width: 710, height: 900, mobile: true, compactSideW: 300, lang: "en", total: 10, offlineCount: 1,
  });
  await page.waitForTimeout(80);
  const s9 = await readFooterLayout(page);

  const page10 = await openDemo(t, {
    width: 710, height: 900, mobile: true, compactSideW: 300, lang: "en", total: 10, offlineCount: 0,
  });
  await page10.waitForTimeout(80);
  const s10 = await readFooterLayout(page10);

  assert.deepEqual(
    s9.icons.map((b) => b.id),
    s10.icons.map((b) => b.id),
    `9/10 and 10/10 at 300px must keep identical icon set (9/10=${s9.icons.map((b) => b.id).join(",")}, 10/10=${s10.icons.map((b) => b.id).join(",")})`,
  );
  const wb9 = s9.icons.find((b) => b.id === "nav-wb");
  const wb10 = s10.icons.find((b) => b.id === "nav-wb");
  assert.ok(wb9 && wb10, "workbench icon visible in both states");
  assert.ok(
    Math.abs(wb9.left - wb10.left) <= 1,
    `#nav-wb x must not jump between 9/10 and 10/10 (got ${wb9.left.toFixed(1)} vs ${wb10.left.toFixed(1)})`,
  );
  assert.equal(s9.pill.textClipped, false, `9/10 pill "${s9.pill.text}" must not clip`);
  assert.equal(s10.pill.textClipped, false, `10/10 pill "${s10.pill.text}" must not clip`);
  assert.equal(s9.footOverflowX, false);
  assert.equal(s10.footOverflowX, false);
});
