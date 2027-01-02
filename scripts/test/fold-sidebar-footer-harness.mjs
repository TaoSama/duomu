// One browser and the page helpers for the foldable sidebar footer regressions.
import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { createRequire } from "node:module";
import path from "node:path";
import { after, before, test } from "node:test";
import { demoDir } from "./activity-log-browser-harness.mjs";
import { pageWithScripts } from "./inline-scripts.mjs";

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
let shown; // the context of the last page openDemo made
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

export async function openDemo(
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
  await shown?.close(); // the tests look at one page at a time, and every open one slows down the next
  const context = shown = await browser.newContext({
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
      return route.fulfill({ contentType, body: rel === "index.html" ? pageWithScripts(demoDir) : await readFile(path.join(demoDir, rel)) });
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
  if (!mobile || width >= 600) {
    const toggle = page.locator("#v-duomu .sidebar-toggle, .sidebar-toggle").first();
    if ((await page.locator("#app.sidebar-collapsed").count()) && (await toggle.isVisible())) {
      // The outage fixture covers the toggle with its full-screen recovery dialog.
      await toggle.evaluate(button => button.click());
    }
  }
  await page.locator("#nav-devices").waitFor({ state: "visible" });
  t.after(() => assert.deepEqual(errors, [], `zero page errors (${fullUrl})`));
  return page;
}

export async function readFooterLayout(page) {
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
export const measureWideBudget = (page) =>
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
export function assertPillForm(m, budget, tag) {
  const sizes = `avail=${budget.availW.toFixed(1)}, need=${budget.wideNeededW.toFixed(1)}`;
  if (budget.availW >= budget.wideNeededW + WIDE_PILL_HYST) {
    assert.equal(budget.isWide, true, `${tag}: the full text fits, so it shows (${sizes})`);
  } else if (budget.availW < budget.wideNeededW - WIDE_PILL_HYST) {
    assert.equal(budget.isWide, false, `${tag}: the full text does not fit, so the pill shortens (${sizes})`);
  }
  assert.equal(m.pill.text, budget.isWide ? budget.wideText : budget.narrowText, `${tag}: pill text matches its form`);
}
