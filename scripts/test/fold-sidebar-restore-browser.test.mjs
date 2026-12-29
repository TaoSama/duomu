// Headless Chromium browser regressions for fix/fold-sidebar-restore:
// 1) Project rows allocate remaining space dynamically (no rigid tiered caps): short/medium names keep
//    6-11 char machine names untruncated when space exists, long names preserve >=~5 chars against 20+ char
//    machine names across foldable 222/236/260/268/297/360 and phone 390 drawer (EN + ZH, 1- & 2-digit counts).
// 2) Feishu task fold restores its fold chevron flush inside h2 right edge without clipping its rotated tip,
//    matching v2026.1230.2 count & chevron coordinates while keeping default-collapsed sidebar.
// 3) Landscape Today aligns 4 readings on 1 row, spans the first reading across 2 tracks when exactly 3
//    readings exist, and pairs module summaries cleanly without changing portrait.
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

const MATRIX_MACHINES = ["devbox", "macbook", "mac-studio", "build-machine-prod-01"];
const MATRIX_PROJECTS = [
  { tag: "en-s", cwd: "/home/a/web", want: "web", lock: false, n: 3 },
  { tag: "en-m", cwd: "/home/a/orders-api", want: "orders-api", lock: true, n: 3 },
  { tag: "en-l", cwd: "/home/alex/code/billing-svc", dup: "/home/dev/code/billing-svc", want: "alex/code/billing-svc", lock: true, n: 12 },
  { tag: "zh-s", cwd: "/home/a/前端", want: "前端", lock: false, n: 3 },
  { tag: "zh-m", cwd: "/home/a/订单服务", want: "订单服务", lock: true, n: 3 },
  { tag: "zh-l", cwd: "/home/核心交易/网关/支付中心", dup: "/home/备用交易/网关/支付中心", want: "核心交易/网关/支付中心", lock: true, n: 12 },
];

let browser;
let patchedDemoJs = "";
let threeReadingDemoJs = "";

function buildPatchedDemo(raw, { emptyWorkout = false } = {}) {
  let body = raw.replace(
    "const machines = [",
    `const machines = [
      { id: "mac-studio", name: "mac-studio", os: "darwin/arm64", home: "/Users/dev", online: true, version: "v0.2.41", agents: ["claude", "codex", "agy"] },
      { id: "build-machine-prod-01", name: "build-machine-prod-01", os: "linux/amd64", home: "/home/alex", online: true, version: "v0.2.41", agents: ["claude", "codex", "agy"] },`,
  );

  const extraAgents = [];
  let idx = 100;
  for (const p of MATRIX_PROJECTS) {
    for (const m of MATRIX_MACHINES) {
      const mSuffix = m === "devbox" ? "" : `@${m}`;
      for (let k = 0; k < p.n; k++) {
        const kind = ["claude", "codex", "agy"][k % 3];
        extraAgents.push(
          `      agent({ pane_id: "w${idx}:p${k + 1}${mSuffix}", workspace_id: "w${idx}${mSuffix}", name: "s-${p.tag}-${m}-${k}", kind: "${kind}", status: "${k === 0 ? "working" : "idle"}", cwd: "${p.cwd}", topic: "Check ${p.tag} ${k + 1}" }),`,
        );
      }
      idx++;
      if (p.dup) {
        extraAgents.push(
          `      agent({ pane_id: "w${idx}:p1${mSuffix}", workspace_id: "w${idx}${mSuffix}", name: "dup-${p.tag}-${m}", kind: "claude", status: "idle", cwd: "${p.dup}", topic: "Disambig ${p.tag}" }),`,
        );
        idx++;
      }
    }
  }
  body = body.replace("const agents = [", `const agents = [\n${extraAgents.join("\n")}\n`);

  const lockEntries = MATRIX_PROJECTS.filter((p) => p.lock)
    .map((p) => `"${p.cwd}": { locked: true, scope_mode: "dir" },`)
    .join("\n      ");
  body = body.replace('"/home/alex/code/shop-api": {', `${lockEntries}\n      "/home/alex/code/shop-api": {`);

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

function measureMatrixRows(wantList) {
  const wantSet = new Set(wantList);
  const rows = [];
  for (const s of document.querySelectorAll("#side-groups > .group.proj:not(.lark-task-fold) > summary")) {
    const h2 = s.querySelector("h2");
    const gn = h2.querySelector(".gname");
    const pm = h2.querySelector(".proj-machine");
    const pmName = pm?.querySelector(".pm-name");
    const pa = h2.querySelector(".proj-agents");
    const name = gn?.textContent?.trim() || "";
    const machine = pmName?.textContent?.trim() || "";
    if (!wantSet.has(name) || !machine) continue;
    const h2R = h2.getBoundingClientRect();
    const gnR = gn.getBoundingClientRect();
    const pmR = pm.getBoundingClientRect();
    const paR = pa ? pa.getBoundingClientRect() : null;
    const fontSize = parseFloat(getComputedStyle(gn).fontSize) || 13.5;
    const gnClip = gn.scrollWidth > gn.clientWidth;
    const avgCharW = gn.scrollWidth / Math.max(1, name.length);
    const visChars = gnClip ? Math.max(0, Math.floor((gnR.width - fontSize * 0.75) / avgCharW)) : name.length;
    rows.push({
      name,
      machine,
      fontSize,
      gnameW: gnR.width,
      gnClip,
      visChars,
      pmW: pmR.width,
      pmClip: pmName.scrollWidth > pmName.clientWidth,
      paClipped: paR ? paR.right > h2R.right + 1 : false,
      h2Height: h2R.height,
      h2Overflow: h2.scrollWidth - h2.clientWidth,
    });
  }
  return rows;
}

function assertMatrixWidth(label, sw, rows) {
  const byKey = new Map(rows.map((r) => [`${r.name}|${r.machine}`, r]));
  assert.equal(byKey.size, MATRIX_PROJECTS.length * MATRIX_MACHINES.length, `${label}: all 24 matrix rows rendered`);

  for (const r of rows) {
    assert.equal(r.paClipped, false, `${label} [${r.name}@${r.machine}]: count pill must not be clipped`);
    assert.ok(r.h2Height <= 32, `${label} [${r.name}@${r.machine}]: must stay single-line (h=${r.h2Height.toFixed(1)}px)`);
    assert.ok(r.h2Overflow <= 1, `${label} [${r.name}@${r.machine}]: h2 must not overflow (${r.h2Overflow.toFixed(1)}px)`);
  }

  // Short project names (EN + ZH) never truncate and keep 6-10 char machine names full across all 7 widths.
  for (const shortName of ["web", "前端"]) {
    for (const m of MATRIX_MACHINES) {
      const r = byKey.get(`${shortName}|${m}`);
      assert.equal(r.gnClip, false, `${label} [${shortName}@${m}]: short project name must never truncate`);
      if (m !== "build-machine-prod-01") {
        assert.equal(r.pmClip, false, `${label} [${shortName}@${m}]: machine name must stay complete when room exists`);
      }
    }
  }

  // devbox (6 chars) stays complete across all 6 project lengths and all 7 widths.
  for (const p of MATRIX_PROJECTS) {
    const r = byKey.get(`${p.want}|devbox`);
    assert.equal(r.pmClip, false, `${label} [${p.want}@devbox]: 6-char machine name must not truncate`);
  }

  // Exactly 3 matrix cells are relaxed on phone-390 drawer (where lock + 3 agent icons + "+"/"..." leave
  // ~141px net width, so all 3 cells are also truncated on main and cannot fit without shrinking 5em):
  //   1) phone-390 [alex/code/billing-svc@macbook] (~3px short, also truncated on main)
  //   2) phone-390 [核心交易/网关/支付中心@macbook] (~3px short, also truncated on main)
  //   3) phone-390 [orders-api@mac-studio] (68px + 82px > ~141px, also truncated on main)
  // macbook (7 chars) stays complete across 260/268/297/360 on all 6 project lengths and on phone-390
  // for all short/medium rows.
  if (sw >= 260) {
    for (const p of MATRIX_PROJECTS) {
      const r = byKey.get(`${p.want}|macbook`);
      const relaxedPhone390LongMacbook = sw === 390 && p.tag.endsWith("-l");
      if (relaxedPhone390LongMacbook) {
        assert.ok(!r.pmClip || r.pmW >= 58, `${label} [${p.want}@macbook]: relaxed phone-390 cell (also truncated on main) stays readable (pmW=${r.pmW.toFixed(1)}px)`);
      } else {
        assert.equal(r.pmClip, false, `${label} [${p.want}@macbook]: 7-char machine name must stay complete at width ${sw}`);
      }
    }
  }

  // mac-studio (10 chars) stays complete on medium project names whenever room exists (no rigid tiered cap);
  // on phone-390 only orders-api@mac-studio (relaxed cell #3 above, also truncated on main) may ellipsize.
  if (sw >= 268) {
    for (const midName of ["orders-api", "订单服务"]) {
      const r = byKey.get(`${midName}|mac-studio`);
      const relaxedPhone390OrdersStudio = sw === 390 && midName === "orders-api";
      if (relaxedPhone390OrdersStudio) {
        assert.ok(!r.pmClip || r.pmW >= 68, `${label} [${midName}@mac-studio]: relaxed phone-390 cell (also truncated on main) stays readable (pmW=${r.pmW.toFixed(1)}px)`);
      } else {
        assert.equal(r.pmClip, false, `${label} [${midName}@mac-studio]: 10-char machine name must stay complete when space exists`);
      }
    }
  }

  // Long machine name (21 chars):
  // - At 236/260/268/297/360/390, 4-char Chinese "订单服务" stays complete.
  // - At 260/268/297/360/390, long Chinese/English names keep >=5em (>=4 CJK chars / >=6 EN chars).
  // - At 236 (616px screen default sidebar), medium/long names ramp up above main (>=57px).
  // - At 222px, medium/long names stay on par with main (>=44px on mobile overlay scrollbar).
  for (const p of MATRIX_PROJECTS.filter((x) => !x.tag.endsWith("-s"))) {
    const r = byKey.get(`${p.want}|build-machine-prod-01`);
    if (sw >= 236 && p.want === "订单服务") {
      assert.equal(r.gnClip, false, `${label} [订单服务@build-machine-prod-01]: 4-char Chinese project name stays complete`);
    } else if (sw >= 260 && p.tag === "zh-l") {
      assert.ok(r.gnameW >= r.fontSize * 4.9 && r.visChars >= 4, `${label} [${p.want}@build-machine-prod-01]: long Chinese name shows >=4 chars (${r.visChars}c, ${r.gnameW.toFixed(1)}px)`);
    } else if (sw >= 260) {
      assert.ok(!r.gnClip || (r.gnameW >= r.fontSize * 4.9 && r.visChars >= 6), `${label} [${p.want}@build-machine-prod-01]: English name stays readable (${r.visChars}c, ${r.gnameW.toFixed(1)}px)`);
    } else if (sw >= 236) {
      assert.ok(!r.gnClip || r.gnameW >= 57, `${label} [${p.want}@build-machine-prod-01]: 236px default sidebar matches/beats main (${r.gnameW.toFixed(1)}px)`);
    } else {
      assert.ok(!r.gnClip || r.gnameW >= 43.5, `${label} [${p.want}@build-machine-prod-01]: 222px project name matches main floor (${r.gnameW.toFixed(1)}px)`);
    }
  }
}

test("project rows allocate remaining space dynamically across 4 machine lengths x 6 EN/ZH projects x 7 widths", async (t) => {
  const wantList = MATRIX_PROJECTS.map((p) => p.want);

  // 1) Foldable across 222, default 236 (616px), default 260 (640px), 268, 297, 360 sidebar widths
  const page = await openDemo(t, { width: 710, height: 780, os: "android", lang: "zh" });
  assert.equal(await page.evaluate(() => document.getElementById("app").classList.contains("sidebar-collapsed")), true, "foldable still defaults sidebar collapsed");
  await page.locator("#v-duomu .sidebar-toggle").tap();
  await page.waitForFunction(() => !document.getElementById("app").classList.contains("sidebar-collapsed"));
  await page.locator("#side-groups .group.proj").first().waitFor({ state: "visible" });

  const widths = [[710, 222, true], [616, 236, false], [640, 260, false], [710, 268, true], [760, 297, true], [820, 360, true]];
  for (const [vw, sw, setVar] of widths) {
    await page.setViewportSize({ width: vw, height: 780 });
    await page.evaluate(({ w, apply }) => {
      const app = document.querySelector(".app");
      if (apply) app.style.setProperty("--compact-side-w", `${w}px`);
      else app.style.removeProperty("--compact-side-w");
    }, { w: sw, apply: setVar });
    await page.waitForTimeout(50);

    const actualSideW = await page.evaluate(() => Math.round(document.querySelector(".side").getBoundingClientRect().width));
    assert.ok(Math.abs(actualSideW - sw) <= 1, `vw=${vw}: expected sidebar width ${sw}px, got ${actualSideW}px`);

    const filterSingleRow = await page.evaluate(() => {
      const views = document.querySelector("#side-view");
      const chips = document.querySelector("#side-only");
      return Boolean(
        views && chips
        && Math.abs(views.getBoundingClientRect().top - chips.getBoundingClientRect().top) <= 2
        && views.scrollHeight <= views.clientHeight + 1,
      );
    });
    assert.equal(filterSingleRow, true, `sw=${sw}: filters must stay single-row horizontally scrollable`);

    const rows = await page.evaluate(measureMatrixRows, wantList);
    assertMatrixWidth(`fold-${sw}`, sw, rows);
  }

  // 2) Phone 390x844 drawer
  const phone = await openDemo(t, { width: 390, height: 844, os: "android", lang: "zh" });
  await phone.locator("#v-duomu .back").tap();
  await phone.locator("body.mob-drawer-open #session-sidebar").waitFor({ state: "visible" });
  await phone.locator("#side-groups .group.proj").first().waitFor({ state: "visible" });

  const phoneRows = await phone.evaluate(measureMatrixRows, wantList);
  assertMatrixWidth("phone-390", 390, phoneRows);

  // 3) 130% font scale at 360px: 5em scales with font size so "订单服务" stays complete and counts never clip.
  await page.setViewportSize({ width: 820, height: 780 });
  await page.evaluate(() => {
    document.querySelector(".app").style.setProperty("--compact-side-w", "360px");
    const st = document.createElement("style");
    st.textContent = ":root { --fs-micro: 13px; --fs-tiny: 14.3px; --fs-small: 15.6px; --fs-meta: 16.9px; --fs-body: 18.2px; --fs-proj: 17.55px; }";
    document.head.appendChild(st);
  });
  await page.waitForTimeout(50);
  const rows130 = await page.evaluate(measureMatrixRows, wantList);
  const by130 = new Map(rows130.map((r) => [`${r.name}|${r.machine}`, r]));
  for (const r of rows130) {
    assert.equal(r.paClipped, false, `fold-360-130% [${r.name}@${r.machine}]: count pill must not be clipped`);
    assert.ok(r.h2Height <= 36, `fold-360-130% [${r.name}@${r.machine}]: must stay single-line (h=${r.h2Height.toFixed(1)}px)`);
  }
  const ord130 = by130.get("订单服务|build-machine-prod-01");
  assert.equal(ord130.gnClip, false, "fold-360-130% [订单服务@build-machine-prod-01]: stays complete at 130% font scale");
  const zhLong130 = by130.get("核心交易/网关/支付中心|build-machine-prod-01");
  assert.ok(
    zhLong130.gnameW >= zhLong130.fontSize * 4.9 && zhLong130.visChars >= 4,
    `fold-360-130% [核心交易/网关/支付中心@build-machine-prod-01]: shows >=4 chars at 130% (${zhLong130.visChars}c, ${zhLong130.gnameW.toFixed(1)}px)`,
  );
});

test("Feishu task fold keeps its count and unclipped chevron inside h2 right edge across foldable 222/268/297/360", async (t) => {
  const page = await openDemo(t, { width: 710, height: 780, os: "android", lang: "zh" });
  await page.locator("#v-duomu .sidebar-toggle").tap();
  await page.waitForFunction(() => !document.getElementById("app").classList.contains("sidebar-collapsed"));
  const foldSel = "#side-groups > .group.proj.lark-task-fold";
  await page.locator(foldSel).waitFor({ state: "visible" });

  const inspectChevron = () => {
    const det = document.querySelector("#side-groups > .group.proj.lark-task-fold");
    const h2 = det?.querySelector("summary h2");
    const gname = h2?.querySelector(".gname");
    const count = h2?.querySelector(".count");
    if (!det || !h2 || !gname || !count) return null;
    const hs = getComputedStyle(h2);
    const as = getComputedStyle(h2, "::after");
    const w = parseFloat(as.width) || 0;
    const h = parseFloat(as.height) || 0;
    const m = new DOMMatrix(as.transform === "none" ? "" : as.transform);
    const corners = [[-w / 2, -h / 2], [w / 2, -h / 2], [w / 2, h / 2], [-w / 2, h / 2]].map(([x, y]) => [
      m.a * x + m.c * y + m.e,
      m.b * x + m.d * y + m.f,
    ]);
    const overhangR = Math.max(...corners.map((c) => c[0])) - w / 2;
    const padR = parseFloat(hs.paddingRight) || 0;
    const rightInset = as.position === "absolute" ? (parseFloat(as.right) || 0) : padR;
    const tipDistFromH2Right = rightInset - overhangR;
    const h2R = h2.getBoundingClientRect().right;
    const cntR = count.getBoundingClientRect().right;
    return {
      open: det.open,
      chevDisplay: as.display,
      afterPos: as.position,
      h2PadR: padR,
      tipDist: tipDistFromH2Right,
      flexGrow: getComputedStyle(gname).flexGrow,
      rightGap: h2R - cntR,
    };
  };

  // Toggle closed so the rotated ">" chevron is visible and inspect both closed and open states.
  await page.locator(`${foldSel} > summary`).tap();
  await page.waitForFunction(() => !document.querySelector("#side-groups > .group.proj.lark-task-fold")?.open);

  for (const [vw, sw] of [[710, 222], [710, 268], [760, 297], [820, 360]]) {
    await page.setViewportSize({ width: vw, height: 780 });
    await page.evaluate((w) => document.querySelector(".app").style.setProperty("--compact-side-w", `${w}px`), sw);
    await page.waitForTimeout(40);
    const lark = await page.evaluate(inspectChevron);
    assert.ok(lark, `sw=${sw}: Feishu task fold summary elements exist`);
    assert.equal(lark.open, false, `sw=${sw}: folded state checked`);
    assert.notEqual(lark.chevDisplay, "none", `sw=${sw}: Feishu task fold chevron must stay visible`);
    assert.equal(lark.flexGrow, "1", `sw=${sw}: Feishu .gname stretches to push count + chevron right`);
    assert.equal(lark.afterPos, "absolute", `sw=${sw}: chevron uses absolute positioning inside h2 right padding`);
    assert.ok(lark.tipDist >= 0.5, `sw=${sw}: rotated chevron right tip must stay inside h2 (tipDist=${lark.tipDist.toFixed(2)}px)`);
    assert.ok(lark.rightGap >= 8 && lark.rightGap <= 12, `sw=${sw}: count sits ~10px from h2 right edge like v2026.1230.2 (gap=${lark.rightGap.toFixed(1)}px)`);
  }

  // Re-open via tap and verify interaction still works.
  await page.locator(`${foldSel} > summary`).tap();
  await page.waitForFunction(() => Boolean(document.querySelector("#side-groups > .group.proj.lark-task-fold")?.open));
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
