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

function buildPatchedDemo({ offlineCount = 0 } = {}) {
  const extra = [
    { id: "devos", name: "devos", online: true },
    { id: "devsg", name: "devsg", online: true },
    { id: "devsg2", name: "devsg2", online: true },
    { id: "studio-arm", name: "studio-arm", online: offlineCount < 1 },
    { id: "edge-runner", name: "edge-runner", online: offlineCount < 2 },
  ];
  let body = cachedDemoJs.replace(
    '{ id: "studio", name: "studio", os: "darwin/arm64", online: false, latency_ms: 0, free_gb: 412, version: "v0.2.41" }',
    `{ id: "studio", name: "studio", os: "darwin/arm64", online: ${offlineCount < 3}, latency_ms: 19, free_gb: 412, version: "v0.2.41" },\n${extra
      .map(
        (m) =>
          `            { id: "${m.id}", name: "${m.name}", os: "linux/amd64", online: ${m.online}, latency_ms: ${m.online ? 16 : 0}, free_gb: 240, version: "v0.2.41" }`,
      )
      .join(",\n")}`,
  );
  body = body.replace(
    "const machines = [",
    `const machines = [\n${extra
      .map(
        (m) =>
          `      { id: "${m.id}", name: "${m.name}", os: "linux/amd64", home: "/home/dev", online: ${m.online}, version: "v0.2.41", agents: ["claude", "codex"] },`,
      )
      .join("\n")}\n`,
  );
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
    hash = "#/collie",
    query = "clean",
    offlineCount = 0,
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
    reducedMotion: "reduce",
  });
  t.after(() => context.close());
  const errors = [];
  const demoBody = buildPatchedDemo({ offlineCount });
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
  if (initScript) await context.addInitScript(initScript);

  const page = await context.newPage();
  page.setDefaultTimeout(12000);
  page.on("pageerror", (err) => errors.push(err.message));
  const fullUrl = `${origin}/?${effectiveQuery}${hash}`;
  await page.goto(fullUrl, { waitUntil: "domcontentloaded" });
  await page.locator("#app").waitFor();
  if (hash === "#/collie" && (!mobile || width >= 600)) {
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
    const m = await readFooterLayout(page);

    assert.equal(m.footOverflowX, false, `${tag}: no footer X overflow`);
    assert.equal(m.footOverflowY, false, `${tag}: no footer Y overflow`);
    assert.equal(m.docOverflowX, false, `${tag}: no page X overflow`);
    assert.ok(m.footH >= 46 && m.footH <= 52, `${tag}: single-row footer height ~49px (got ${m.footH}px)`);
    assert.deepEqual(
      m.icons.map((b) => b.id),
      ["nav-wb", "nav-machines", "nav-prefs", "foot-more"],
      `${tag}: exact 4 icons in order (changelog moved to More)`,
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
      assert.match(m.pill.text, cfg.lang === "en" ? /^\d+\/\d+ online$/ : /^\d+\/\d+ 在线$/, `${tag}: wide pill shows full short text (got "${m.pill.text}")`);
    }
    // Accessible name reads full online status
    assert.match(
      m.pill.ariaLabel,
      cfg.lang === "en" ? /\d+\/\d+\s+online/i : /\d+\/\d+\s*台电脑在线/,
      `${tag}: screen reader aria-label reads full online status (got "${m.pill.ariaLabel}")`,
    );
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
    await page.evaluate(() => { location.hash = "#/collie"; });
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

    await page.locator("#foot-more").click();
    await page.locator("#foot-menu:not([hidden])").waitFor({ state: "visible" });
    const foldedVisible = await page.evaluate(() =>
      [...document.querySelectorAll("#foot-menu .foot-menu-folded [role='menuitem']")].filter(
        (el) => getComputedStyle(el).display !== "none" && el.getBoundingClientRect().height > 0,
      ).length,
    );
    assert.equal(foldedVisible, 0, "desktop idle More menu must not show folded changelog");
  }

  // Ordinary phone portrait (390x844 #/) and landscape (844x390 #/): untouched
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
    await page.locator("#foot-more").tap();
    await page.locator("#foot-menu:not([hidden])").waitFor({ state: "visible" });
    const foldedVisible = await page.evaluate(() =>
      [...document.querySelectorAll("#foot-menu .foot-menu-folded [role='menuitem']")].filter(
        (el) => getComputedStyle(el).display !== "none" && el.getBoundingClientRect().height > 0,
      ).length,
    );
    assert.equal(foldedVisible, 0, `${vp.name}: idle More menu must not show folded changelog`);
  }
});
