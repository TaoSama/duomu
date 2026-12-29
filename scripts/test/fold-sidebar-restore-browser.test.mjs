// Headless Chromium browser regressions for fix/fold-sidebar-restore:
// 1) Locked disambiguated project rows keep >=6-char machine names untruncated while preventing long machine names from crushing project names across foldable 222/268/360 and phone 390 drawer.
// 2) Feishu task fold restores its fold chevron flush at the right edge on foldable while keeping default-collapsed sidebar.
// 3) Landscape Today aligns 4 readings on 1 row, spans the first reading across 2 tracks when exactly 3 readings exist, and pairs module summaries cleanly without changing portrait.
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
let threeReadingDemoJs = "";

function buildPatchedDemo(raw, { emptyWorkout = false } = {}) {
  let body = raw.replace(
    "const machines = [",
    `const machines = [
      { id: "build1", name: "build1", os: "linux/amd64", home: "/home/dev", online: true, version: "v0.2.41", agents: ["claude", "codex"] },
      { id: "stage1", name: "stage1", os: "linux/amd64", home: "/home/sg", online: true, version: "v0.2.41", agents: ["claude", "agy"] },
      { id: "build-machine-prod-01", name: "build-machine-prod-01", os: "linux/amd64", home: "/home/alex", online: true, version: "v0.2.41", agents: ["claude", "codex", "agy"] },`,
  );
  // Two locked same-basename repos on local devbox force path disambiguation
  // (alex/code/shop-api + dev/code/shop-api) alongside lock icon, 6-char machine name,
  // and a long machine name with a 2-digit session count + 3 agent kinds.
  const longMachineAgents = Array.from({ length: 12 }, (_, i) => {
    const kind = ["claude", "codex", "agy"][i % 3];
    return `      agent({ pane_id: "w95:p${i + 1}@build-machine-prod-01", workspace_id: "w95@build-machine-prod-01", name: "prod-api-${i + 1}", kind: "${kind}", status: "${i === 0 ? "working" : "idle"}", cwd: "/home/alex/code/shop-api", topic: "Check prod shard ${i + 1}" }),`;
  }).join("\n");
  const devboxExtraAgents = Array.from({ length: 6 }, (_, i) =>
    `      agent({ pane_id: "w96:p${i + 1}", workspace_id: "w96", name: "api-extra-${i + 1}", kind: "codex", status: "idle", cwd: "/home/alex/code/shop-api", topic: "Extra check ${i + 1}" }),`,
  ).join("\n");

  body = body.replace(
    "const agents = [",
    `const agents = [
      agent({ pane_id: "w91:p1", workspace_id: "w91", name: "api-dup-a", kind: "codex", status: "working", cwd: "/home/dev/code/shop-api", topic: "Compare query plans" }),
      agent({ pane_id: "w92:p1@build1", workspace_id: "w92@build1", name: "api-dup-b", kind: "claude", status: "idle", cwd: "/home/dev/code/shop-api", topic: "Audit pagination" }),
      agent({ pane_id: "w93:p1@stage1", workspace_id: "w93@stage1", name: "web-stage", kind: "agy", status: "idle", cwd: "/home/sg/code/shop-web", topic: "Check mobile layout" }),
      agent({ pane_id: "w94:p1@build-machine-prod-01", workspace_id: "w94@build-machine-prod-01", name: "prod-dup", kind: "claude", status: "idle", cwd: "/home/dev/code/shop-api", topic: "Check prod replica" }),
${longMachineAgents}
${devboxExtraAgents}`,
  );
  // Add project scope config for the extra /home/dev/code/shop-api so both disambiguated rows carry the lock icon.
  body = body.replace(
    '"/home/alex/code/shop-api": {',
    '"/home/dev/code/shop-api": { locked: true, scope_mode: "dir" },\n      "/home/alex/code/shop-api": {',
  );
  if (emptyWorkout) {
    body = body.replace(
      "if (p === `/api/wb/${wbDemoWorkout.route_id}/render`) {",
      "if (p === `/api/wb/${wbDemoWorkout.route_id}/render`) { return json({ state: 'ready', view: { version: 1, sections: [] } });",
    );
  }
  return body;
}

before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const rawDemo = readFileSync(path.join(demoDir, "demo.js"), "utf8");
  patchedDemoJs = buildPatchedDemo(rawDemo);
  threeReadingDemoJs = buildPatchedDemo(rawDemo, { emptyWorkout: true });
  const { chromium } = require(playwright);
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await chromium.launch(options);
});

after(async () => { await browser?.close(); });

async function openDemo(t, { width, height, os = "android", lang = "zh", hash = "#/collie", safe = null, demoBody = patchedDemoJs } = {}) {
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
      return route.fulfill({ status: 200, contentType: MIME[".js"], body: demoBody });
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

function measureProjectRows() {
  return [...document.querySelectorAll("#side-groups > .group.proj:not(.lark-task-fold) > summary")].map((s) => {
    const h2 = s.querySelector("h2");
    const gn = h2.querySelector(".gname");
    const pm = h2.querySelector(".proj-machine");
    const pmName = pm?.querySelector(".pm-name");
    const pa = h2.querySelector(".proj-agents");
    const h2R = h2.getBoundingClientRect().right;
    const paR = pa ? pa.getBoundingClientRect().right : 0;
    return {
      name: gn?.textContent?.trim() || "",
      hasSlash: (gn?.textContent || "").includes("/"),
      hasLock: Boolean(h2.querySelector(".proj-lock-ico")),
      gnameW: gn ? gn.getBoundingClientRect().width : 0,
      machine: pmName?.textContent?.trim() || "",
      pmClip: pmName ? pmName.scrollWidth > pmName.clientWidth : false,
      paClipped: pa ? paR > h2R + 1 : false,
      h2Overflow: h2.scrollWidth - h2.clientWidth,
    };
  });
}

test("locked disambiguated project rows preserve 6-char machine names and protect project names against long machine names", async (t) => {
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
        const pa = h2.querySelector(".proj-agents");
        return {
          name: gn?.textContent?.trim() || "",
          hasSlash: (gn?.textContent || "").includes("/"),
          hasLock: Boolean(h2.querySelector(".proj-lock-ico")),
          gnameW: gn ? gn.getBoundingClientRect().width : 0,
          machine: pmName?.textContent?.trim() || "",
          pmClip: pmName ? pmName.scrollWidth > pmName.clientWidth : false,
          paClipped: pa ? pa.getBoundingClientRect().right > h2.getBoundingClientRect().right + 1 : false,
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

    const shortDisambig = res.rows.filter((r) => r.hasSlash && r.machine.length <= 6);
    assert.ok(shortDisambig.length >= 2, `sw=${sw}: fixture must render >=2 short-machine disambiguated rows`);
    const minNameW = sw <= 248 ? 26 : 44;
    for (const r of shortDisambig) {
      assert.equal(r.pmClip, false, `sw=${sw} [${r.name}@${r.machine}]: 6-char machine name must not truncate`);
      assert.ok(r.gnameW >= minNameW - 0.5, `sw=${sw} [${r.name}@${r.machine}]: project name stays readable (${r.gnameW.toFixed(1)}px)`);
      assert.equal(r.paClipped, false, `sw=${sw} [${r.name}@${r.machine}]: count pill must not be clipped`);
      assert.ok(r.h2Overflow <= 1, `sw=${sw} [${r.name}@${r.machine}]: h2 must not overflow (${r.h2Overflow.toFixed(1)}px)`);
    }

    const longDisambig = res.rows.filter((r) => r.hasSlash && r.machine === "build-machine-prod-01");
    assert.ok(longDisambig.length >= 2, `sw=${sw}: fixture must render >=2 long-machine disambiguated rows`);
    for (const r of longDisambig) {
      assert.ok(r.gnameW >= minNameW - 0.5, `sw=${sw} [${r.name}@${r.machine}]: long machine must not crush project name below ${minNameW}px (got ${r.gnameW.toFixed(1)}px)`);
      assert.equal(r.paClipped, false, `sw=${sw} [${r.name}@${r.machine}]: count pill must not be clipped`);
      assert.ok(r.h2Overflow <= 1, `sw=${sw} [${r.name}@${r.machine}]: h2 must not overflow (${r.h2Overflow.toFixed(1)}px)`);
    }
  }

  // 2) Phone 390x844 drawer
  const phone = await openDemo(t, { width: 390, height: 844, os: "android", lang: "zh" });
  await phone.locator("#v-duomu .back").tap();
  await phone.locator("body.mob-drawer-open #session-sidebar").waitFor({ state: "visible" });
  await phone.locator("#side-groups .group.proj").first().waitFor({ state: "visible" });

  const phoneRows = await phone.evaluate(measureProjectRows);
  const phoneShort = phoneRows.filter((r) => r.hasSlash && r.machine.length <= 6);
  assert.ok(phoneShort.length >= 2, "phone drawer renders >=2 short-machine disambiguated rows");
  for (const r of phoneShort) {
    assert.equal(r.pmClip, false, `phone drawer [${r.name}@${r.machine}]: 6-char machine name must not truncate`);
    assert.ok(r.gnameW >= 43.5, `phone drawer [${r.name}@${r.machine}]: project name stays readable (${r.gnameW.toFixed(1)}px)`);
    assert.equal(r.paClipped, false, `phone drawer [${r.name}@${r.machine}]: count pill must not be clipped`);
    assert.ok(r.h2Overflow <= 1, `phone drawer [${r.name}@${r.machine}]: h2 must not overflow`);
  }

  const phoneLong = phoneRows.filter((r) => r.hasSlash && r.machine === "build-machine-prod-01");
  assert.ok(phoneLong.length >= 2, "phone drawer renders >=2 long-machine disambiguated rows");
  for (const r of phoneLong) {
    assert.ok(r.gnameW >= 43.5, `phone drawer [${r.name}@${r.machine}]: long machine must not crush project name below 44px (got ${r.gnameW.toFixed(1)}px)`);
    assert.equal(r.paClipped, false, `phone drawer [${r.name}@${r.machine}]: count pill must not be clipped`);
    assert.ok(r.h2Overflow <= 1, `phone drawer [${r.name}@${r.machine}]: h2 must not overflow`);
  }
});

test("Feishu task fold keeps its count and fold chevron flush at the right edge across foldable 222/268/360", async (t) => {
  const page = await openDemo(t, { width: 710, height: 780, os: "android", lang: "zh" });
  await page.locator("#v-duomu .sidebar-toggle").tap();
  await page.waitForFunction(() => !document.getElementById("app").classList.contains("sidebar-collapsed"));
  await page.locator("#side-groups > .group.proj.lark-task-fold").waitFor({ state: "visible" });
  for (const [vw, sw] of [[710, 222], [710, 268], [820, 360]]) {
    await page.setViewportSize({ width: vw, height: 780 });
    await page.evaluate((w) => document.querySelector(".app").style.setProperty("--compact-side-w", `${w}px`), sw);
    await page.waitForTimeout(40);
    const lark = await page.evaluate(() => {
      const h2 = document.querySelector("#side-groups > .group.proj.lark-task-fold > summary h2");
      const gname = h2?.querySelector(".gname");
      const count = h2?.querySelector(".count");
      if (!h2 || !gname || !count) return null;
      const h2R = h2.getBoundingClientRect().right;
      const cntR = count.getBoundingClientRect().right;
      return {
        chevDisplay: getComputedStyle(h2, "::after").display,
        flexGrow: getComputedStyle(gname).flexGrow,
        rightGap: Math.round(h2R - cntR),
      };
    });
    assert.ok(lark, `sw=${sw}: Feishu task fold summary elements exist`);
    assert.notEqual(lark.chevDisplay, "none", `sw=${sw}: Feishu task fold chevron must stay visible`);
    assert.equal(lark.flexGrow, "1", `sw=${sw}: Feishu .gname stretches to push count + chevron right`);
    assert.ok(lark.rightGap <= 20, `sw=${sw}: Feishu count + chevron sit flush at h2 right edge (gap=${lark.rightGap}px)`);
  }
});

test("landscape Today aligns 4 readings on 1 row, spans first item when exactly 3 readings exist, and keeps portrait unchanged", async (t) => {
  const measureGlance = () => {
    const glance = document.querySelector("#v-wb .wb-agenda-mobile-glance");
    const gRect = glance.getBoundingClientRect();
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
      glanceRight: Math.round(gRect.right),
      overflowX: document.documentElement.scrollWidth > window.innerWidth,
      readings: all.filter((x) => !x.summary),
      summaries: all.filter((x) => x.summary),
    };
  };

  // A) 4 readings
  for (const cfg of [
    { label: "4r-844x390-zh", width: 844, height: 390, os: "android", lang: "zh" },
    { label: "4r-800x360-zh", width: 800, height: 360, os: "android", lang: "zh" },
    { label: "4r-844x390-en-ios", width: 844, height: 390, os: "ios", lang: "en", safe: { left: 47, right: 47, bottom: 21 } },
  ]) {
    const page = await openDemo(t, { ...cfg, hash: "#/wb" });
    await page.waitForFunction(() => document.querySelectorAll("#v-wb .wb-agenda-mobile-glance .wb-agenda-reading:not(.is-module-summary)").length === 4);
    const m = await page.evaluate(measureGlance);

    assert.equal(m.cols, 4, `${cfg.label}: 4-column grid preserved`);
    assert.equal(m.overflowX, false, `${cfg.label}: zero horizontal overflow`);
    assert.equal(m.readings.length, 4, `${cfg.label}: 4 top readings rendered`);
    const tops = m.readings.map((r) => r.top);
    assert.ok(Math.max(...tops) - Math.min(...tops) <= 2, `${cfg.label}: all 4 readings must sit on 1 aligned row (tops=${JSON.stringify(tops)})`);
    assert.ok(m.readings.every((r) => !r.trunc && r.height <= 32), `${cfg.label}: readings single-line & untruncated`);
    if (m.summaries.length >= 2) {
      assert.ok(Math.abs(m.summaries[0].top - m.summaries[1].top) <= 2, `${cfg.label}: first 2 summaries share one aligned row`);
      assert.ok(m.summaries.every((s) => s.height <= 34), `${cfg.label}: module summaries stay compact single-line rows`);
    }
  }

  // B) Exactly 3 readings: first reading spans 2 columns so the 3rd reading reaches the right edge (no empty 4th column).
  for (const cfg of [
    { label: "3r-844x390-zh", width: 844, height: 390, os: "android", lang: "zh" },
    { label: "3r-844x390-en", width: 844, height: 390, os: "android", lang: "en" },
    { label: "3r-932x430-zh", width: 932, height: 430, os: "ios", lang: "zh", safe: { left: 47, right: 47, bottom: 21 } },
  ]) {
    const page = await openDemo(t, { ...cfg, hash: "#/wb", demoBody: threeReadingDemoJs });
    await page.waitForFunction(() => document.querySelectorAll("#v-wb .wb-agenda-mobile-glance .wb-agenda-reading:not(.is-module-summary)").length === 3);
    const m = await page.evaluate(measureGlance);

    assert.equal(m.cols, 4, `${cfg.label}: 4-column grid preserved`);
    assert.equal(m.overflowX, false, `${cfg.label}: zero horizontal overflow`);
    assert.equal(m.readings.length, 3, `${cfg.label}: exactly 3 readings rendered`);
    const tops = m.readings.map((r) => r.top);
    assert.ok(Math.max(...tops) - Math.min(...tops) <= 2, `${cfg.label}: all 3 readings sit on 1 aligned row (tops=${JSON.stringify(tops)})`);
    const trailingGap = m.glanceRight - m.readings[2].right;
    assert.ok(trailingGap <= 8, `${cfg.label}: 3rd reading reaches right edge with no blank 4th column (gap=${trailingGap}px)`);
  }

  // C) Portrait 390x844 remains 2-column grid (unchanged).
  const port = await openDemo(t, { width: 390, height: 844, os: "android", lang: "zh", hash: "#/wb" });
  await port.locator("#v-wb .wb-agenda-mobile-glance .wb-agenda-reading").first().waitFor({ state: "visible" });
  const portCols = await port.evaluate(() =>
    getComputedStyle(document.querySelector("#v-wb .wb-agenda-mobile-glance")).gridTemplateColumns.trim().split(/\s+/).length,
  );
  assert.equal(portCols, 2, "portrait 390x844 Today remains 2-column");
});
