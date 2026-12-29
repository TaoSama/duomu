// Headless Chromium browser regressions for fix/fold-sidebar-restore:
// 1) Locked disambiguated project rows keep >=6-char machine names untruncated across foldable 222/268/360 and phone 390 drawer.
// 2) Feishu task fold restores its fold chevron on foldable while keeping default-collapsed sidebar.
// 3) Landscape Today aligns all 4 readings on one row and pairs module summaries cleanly without touching portrait/desktop.
// 4) Foldable 800x680 split-typing hides #pending-wrap to give the message viewer extra room.
import assert from "node:assert/strict";
import { existsSync, readFileSync, statSync } from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import { after, before, test } from "node:test";
import { demoDir } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);
const ORIGIN = "http://collie-fold-restore.local";
const MIME = {
  ".html": "text/html; charset=utf-8",
  ".js": "application/javascript; charset=utf-8",
  ".mjs": "application/javascript; charset=utf-8",
  ".css": "text/css; charset=utf-8",
  ".svg": "image/svg+xml",
  ".png": "image/png",
  ".woff2": "font/woff2",
};
const UA = {
  android: "Mozilla/5.0 (Linux; Android 15; SM-S921B) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Mobile Safari/537.36",
  ios: "Mozilla/5.0 (iPhone; CPU iPhone OS 18_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.5 Mobile/15E148 Safari/604.1",
};

let browser;
let patchedDemoJs = "";

function buildPatchedDemo(raw) {
  let body = raw.replace(
    "const machines = [",
    `const machines = [
      { id: "build1", name: "build1", os: "linux/amd64", home: "/home/dev", online: true, version: "v0.2.41", agents: ["claude", "codex"] },
      { id: "stage1", name: "stage1", os: "linux/amd64", home: "/home/sg", online: true, version: "v0.2.41", agents: ["claude", "agy"] },`,
  );
  // Two locked same-basename repos on local devbox force path disambiguation
  // (alex/code/shop-api + dev/code/shop-api) alongside lock icon and 6-char machine name.
  body = body.replace(
    "const agents = [",
    `const agents = [
      agent({ pane_id: "w91:p1", workspace_id: "w91", name: "api-dup-a", kind: "codex", status: "working", cwd: "/home/dev/code/shop-api", topic: "Compare query plans" }),
      agent({ pane_id: "w92:p1@build1", workspace_id: "w92@build1", name: "api-dup-b", kind: "claude", status: "idle", cwd: "/home/dev/code/shop-api", topic: "Audit pagination" }),
      agent({ pane_id: "w93:p1@stage1", workspace_id: "w93@stage1", name: "web-stage", kind: "agy", status: "idle", cwd: "/home/sg/code/shop-web", topic: "Check mobile layout" }),`,
  );
  // Add project scope config for the extra /home/dev/code/shop-api so both disambiguated rows carry the lock icon.
  body = body.replace(
    '"/home/alex/code/shop-api": {',
    '"/home/dev/code/shop-api": { locked: true, scope_mode: "dir" },\n      "/home/alex/code/shop-api": {',
  );
  return body;
}

before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  patchedDemoJs = buildPatchedDemo(readFileSync(path.join(demoDir, "demo.js"), "utf8"));
  const { chromium } = require(playwright);
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await chromium.launch(options);
});

after(async () => { await browser?.close(); });

async function openDemo(t, { width, height, os = "android", lang = "zh", hash = "#/collie", safe = null } = {}) {
  const mobile = Boolean(os);
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
    isMobile: mobile,
    hasTouch: mobile,
    ...(os ? { userAgent: UA[os] } : {}),
    locale: lang === "en" ? "en-US" : "zh-CN",
    colorScheme: "light",
    reducedMotion: "reduce",
    serviceWorkers: "block",
  });
  t.after(() => context.close());

  await context.route("**/*", (r) => r.abort());
  await context.route(`${ORIGIN}/**`, (route) => {
    const url = new URL(route.request().url());
    if (url.pathname === "/demo.js") {
      return route.fulfill({ status: 200, contentType: MIME[".js"], body: patchedDemoJs });
    }
    if (url.pathname.startsWith("/img/")) {
      return route.fulfill({ status: 200, contentType: MIME[".svg"], body: "<svg xmlns='http://www.w3.org/2000/svg'/>" });
    }
    const rel = url.pathname === "/" ? "/index.html" : url.pathname;
    const full = path.join(demoDir, rel);
    if (!full.startsWith(demoDir) || !existsSync(full) || statSync(full).isDirectory()) {
      return route.fulfill({ status: 404, body: "not found" });
    }
    return route.fulfill({ status: 200, contentType: MIME[path.extname(full)] || "application/octet-stream", body: readFileSync(full) });
  });

  await context.addInitScript(({ lg }) => {
    localStorage.clear();
    localStorage.setItem("duomu.lang", JSON.stringify(lg));
    localStorage.setItem("duomu.theme", JSON.stringify("light"));
    localStorage.removeItem("duomu.skin");
  }, { lg: lang });

  const page = await context.newPage();
  page.setDefaultTimeout(10000);
  const errors = [];
  page.on("pageerror", (e) => errors.push(e.message));
  if (safe) {
    const cdp = await context.newCDPSession(page);
    await cdp.send("Emulation.setSafeAreaInsetsOverride", {
      insets: {
        top: safe.top || 0, topMax: safe.top || 0,
        right: safe.right || 0, rightMax: safe.right || 0,
        bottom: safe.bottom || 0, bottomMax: safe.bottom || 0,
        left: safe.left || 0, leftMax: safe.left || 0,
      },
    });
  }
  await page.goto(`${ORIGIN}/?clean${hash}`, { waitUntil: "load" });
  await page.locator("#app").waitFor({ state: "visible" });
  await page.evaluate(() => document.querySelector(".demo-badge")?.remove());
  t.after(() => assert.deepEqual(errors, [], `zero page errors: ${errors.join("; ")}`));
  return page;
}

test("locked disambiguated project rows keep >=6-char machine names untruncated on foldable 222/268/360 and phone drawer", async (t) => {
  // 1) Foldable 710/820 across 222, 268, 360 sidebar widths
  const page = await openDemo(t, { width: 710, height: 780, os: "android", lang: "zh" });
  assert.equal(
    await page.evaluate(() => document.getElementById("app").classList.contains("sidebar-collapsed")),
    true,
    "foldable still defaults sidebar collapsed",
  );
  await page.locator("#v-duomu .sidebar-toggle").tap();
  await page.waitForFunction(() => !document.getElementById("app").classList.contains("sidebar-collapsed"));
  await page.locator("#side-groups .group.proj").first().waitFor({ state: "visible" });

  for (const [vw, sw] of [[710, 222], [710, 268], [820, 360]]) {
    await page.setViewportSize({ width: vw, height: 780 });
    await page.evaluate((w) => document.querySelector(".app").style.setProperty("--compact-side-w", `${w}px`), sw);
    await page.waitForTimeout(60);

    const res = await page.evaluate(() => {
      const views = document.querySelector("#side-view");
      const chips = document.querySelector("#side-only");
      const rows = [...document.querySelectorAll("#side-groups > .group.proj:not(.lark-task-fold) > summary")].map((s) => {
        const h2 = s.querySelector("h2");
        const gn = h2.querySelector(".gname");
        const pm = h2.querySelector(".proj-machine");
        const pmName = pm?.querySelector(".pm-name");
        return {
          name: gn?.textContent?.trim() || "",
          hasSlash: (gn?.textContent || "").includes("/"),
          hasLock: Boolean(h2.querySelector(".proj-lock-ico")),
          gnameW: gn ? gn.getBoundingClientRect().width : 0,
          machine: pmName?.textContent?.trim() || "",
          pmClip: pmName ? pmName.scrollWidth > pmName.clientWidth + 1 : false,
          h2Overflow: h2.scrollWidth - h2.clientWidth,
        };
      });
      return {
        filterSingleRow: views && chips
          ? Math.abs(views.getBoundingClientRect().top - chips.getBoundingClientRect().top) <= 2
            && views.scrollHeight <= views.clientHeight + 1
          : false,
        rows,
      };
    });

    assert.equal(res.filterSingleRow, true, `sw=${sw}: filters must stay single-row horizontally scrollable`);

    const disambiguated = res.rows.filter((r) => r.hasSlash && r.machine.length <= 6);
    assert.ok(disambiguated.length >= 2, `sw=${sw}: fixture must render >=2 disambiguated path rows (got ${JSON.stringify(res.rows)})`);
    for (const r of disambiguated) {
      assert.equal(r.pmClip, false, `sw=${sw} [${r.name}@${r.machine}]: 6-char machine name must not truncate`);
      assert.ok(r.gnameW >= 24, `sw=${sw} [${r.name}@${r.machine}]: project name stays readable (${r.gnameW.toFixed(1)}px)`);
      assert.ok(r.h2Overflow <= 1, `sw=${sw} [${r.name}@${r.machine}]: h2 must not overflow (${r.h2Overflow.toFixed(1)}px)`);
    }
  }

  // 2) Phone 390x844 drawer
  const phone = await openDemo(t, { width: 390, height: 844, os: "android", lang: "zh" });
  await phone.locator("#v-duomu .back").tap();
  await phone.locator("body.mob-drawer-open #session-sidebar").waitFor({ state: "visible" });
  await phone.locator("#side-groups .group.proj").first().waitFor({ state: "visible" });

  const phoneRows = await phone.evaluate(() =>
    [...document.querySelectorAll("#side-groups > .group.proj:not(.lark-task-fold) > summary")].map((s) => {
      const h2 = s.querySelector("h2");
      const gn = h2.querySelector(".gname");
      const pmName = h2.querySelector(".proj-machine .pm-name");
      return {
        name: gn?.textContent?.trim() || "",
        hasSlash: (gn?.textContent || "").includes("/"),
        gnameW: gn ? gn.getBoundingClientRect().width : 0,
        machine: pmName?.textContent?.trim() || "",
        pmClip: pmName ? pmName.scrollWidth > pmName.clientWidth + 1 : false,
        h2Overflow: h2.scrollWidth - h2.clientWidth,
      };
    }),
  );
  const phoneDisambig = phoneRows.filter((r) => r.hasSlash && r.machine.length <= 6);
  assert.ok(phoneDisambig.length >= 2, `phone drawer renders >=2 disambiguated path rows`);
  for (const r of phoneDisambig) {
    assert.equal(r.pmClip, false, `phone drawer [${r.name}@${r.machine}]: 6-char machine name must not truncate`);
    assert.ok(r.gnameW >= 24, `phone drawer [${r.name}@${r.machine}]: project name stays readable`);
    assert.ok(r.h2Overflow <= 1, `phone drawer [${r.name}@${r.machine}]: h2 must not overflow`);
  }
});

test("Feishu task fold keeps its fold chevron visible across foldable 222/268/360", async (t) => {
  const page = await openDemo(t, { width: 710, height: 780, os: "android", lang: "zh" });
  await page.locator("#v-duomu .sidebar-toggle").tap();
  await page.waitForFunction(() => !document.getElementById("app").classList.contains("sidebar-collapsed"));
  await page.locator("#side-groups > .group.proj.lark-task-fold").waitFor({ state: "visible" });
  for (const [vw, sw] of [[710, 222], [710, 268], [820, 360]]) {
    await page.setViewportSize({ width: vw, height: 780 });
    await page.evaluate((w) => document.querySelector(".app").style.setProperty("--compact-side-w", `${w}px`), sw);
    await page.waitForTimeout(40);
    const larkChev = await page.evaluate(() => {
      const h2 = document.querySelector("#side-groups > .group.proj.lark-task-fold > summary h2");
      return h2 ? getComputedStyle(h2, "::after").display : "missing";
    });
    assert.notEqual(larkChev, "none", `sw=${sw}: Feishu task fold chevron must stay visible (got ${larkChev})`);
  }
});

test("landscape Today aligns 4 readings on 1 row and pairs summaries cleanly without changing portrait", async (t) => {
  for (const cfg of [
    { label: "844x390-zh", width: 844, height: 390, os: "android", lang: "zh" },
    { label: "800x360-zh", width: 800, height: 360, os: "android", lang: "zh" },
    { label: "844x390-en-ios", width: 844, height: 390, os: "ios", lang: "en", safe: { left: 47, right: 47, bottom: 21 } },
  ]) {
    const page = await openDemo(t, { ...cfg, hash: "#/wb" });
    await page.waitForFunction(() => document.querySelectorAll("#v-wb .wb-agenda-mobile-glance .wb-agenda-reading").length >= 4);
    const m = await page.evaluate(() => {
      const glance = document.querySelector("#v-wb .wb-agenda-mobile-glance");
      const all = [...glance.querySelectorAll(".wb-agenda-reading")].map((el) => {
        const r = el.getBoundingClientRect();
        return {
          text: el.textContent.trim(),
          summary: el.classList.contains("is-module-summary"),
          top: Math.round(r.top),
          height: Math.round(r.height),
          left: Math.round(r.left),
          right: Math.round(r.right),
          trunc: [...el.children].some((c) => c.scrollWidth > c.clientWidth + 1),
        };
      });
      return {
        cols: getComputedStyle(glance).gridTemplateColumns.trim().split(/\s+/).length,
        overflowX: document.documentElement.scrollWidth > window.innerWidth,
        readings: all.filter((x) => !x.summary),
        summaries: all.filter((x) => x.summary),
      };
    });

    assert.equal(m.cols, 4, `${cfg.label}: 4-column grid preserved`);
    assert.equal(m.overflowX, false, `${cfg.label}: zero horizontal overflow`);
    assert.equal(m.readings.length, 4, `${cfg.label}: 4 top readings rendered`);
    const tops = m.readings.map((r) => r.top);
    assert.ok(Math.max(...tops) - Math.min(...tops) <= 2, `${cfg.label}: all 4 readings must sit on 1 aligned row (tops=${JSON.stringify(tops)})`);
    assert.ok(m.readings.every((r) => !r.trunc && r.height <= 32), `${cfg.label}: readings single-line & untruncated (${JSON.stringify(m.readings)})`);
    if (m.summaries.length >= 2) {
      assert.ok(Math.abs(m.summaries[0].top - m.summaries[1].top) <= 2, `${cfg.label}: first 2 summaries share one aligned row (${JSON.stringify(m.summaries.slice(0, 2))})`);
      assert.ok(m.summaries.every((s) => s.height <= 34), `${cfg.label}: module summaries stay compact single-line rows (${JSON.stringify(m.summaries)})`);
    }
  }

  // Portrait 390x844 remains 2-column grid (unchanged).
  const port = await openDemo(t, { width: 390, height: 844, os: "android", lang: "zh", hash: "#/wb" });
  await port.locator("#v-wb .wb-agenda-mobile-glance .wb-agenda-reading").first().waitFor({ state: "visible" });
  const portCols = await port.evaluate(() =>
    getComputedStyle(document.querySelector("#v-wb .wb-agenda-mobile-glance")).gridTemplateColumns.trim().split(/\s+/).length,
  );
  assert.equal(portCols, 2, "portrait 390x844 Today remains 2-column");
});

test("foldable 800x680 split-typing hides #pending-wrap to give the message viewer more height", async (t) => {
  const page = await openDemo(t, { width: 800, height: 680, os: "android", lang: "zh" });
  if (await page.locator("#app.sidebar-collapsed").count()) {
    await page.locator("#v-duomu .sidebar-toggle").tap();
    await page.waitForFunction(() => !document.getElementById("app").classList.contains("sidebar-collapsed"));
  }
  await page.locator("#super-input").tap();
  await page.evaluate(() => {
    document.documentElement.style.setProperty("--vh", "360px");
    document.documentElement.classList.add("kb-open");
    Object.defineProperty(window.visualViewport, "height", { configurable: true, get: () => 360 });
    window.visualViewport.dispatchEvent(new Event("resize"));
  });
  await page.waitForFunction(() => document.documentElement.classList.contains("split-typing"));

  const kb = await page.evaluate(() => ({
    pendingH: Math.round(document.getElementById("pending-wrap").getBoundingClientRect().height),
    viewerH: Math.round(document.querySelector("#v-duomu > .viewer").getBoundingClientRect().height),
    sideW: Math.round(document.querySelector(".side").getBoundingClientRect().width),
  }));
  assert.equal(kb.pendingH, 0, `800x680 split-typing hides #pending-wrap (got ${kb.pendingH}px)`);
  assert.ok(kb.viewerH >= 110, `800x680 split-typing reclaims viewer height >=110px (got ${kb.viewerH}px)`);
  assert.ok(kb.sideW >= 220, `800x680 split-typing keeps sidebar visible (${kb.sideW}px)`);
});
