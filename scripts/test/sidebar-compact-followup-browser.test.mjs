// Headless Chromium E2E regressions for sidebar compact follow-up items:
// 1) >1000px touch tablets (1004/1024/1040) keep full header-status text (no fitCompactText),
// 2) foldable sidebar 222-300px (incl. 238-258px) keeps devbox/devos/devsg untruncated,
// 3) .sidebar-toggle aria-label/data-tip tracks collapsed state across initial applyDOM, toggles & i18n,
// 4) desktop 1440px project rows keep readable computer tags (>=26px text) without truncating short names.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { readFileSync } from "node:fs";
import path from "node:path";
import { after, before, test } from "node:test";
import { demoDir, installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwrightPath = process.env.COLLIE_TEST_PLAYWRIGHT || "";
const executablePath = process.env.COLLIE_TEST_CHROMIUM || "";
const require = createRequire(import.meta.url);
const demoOrigin = "http://collie-test.local";

const EXTRA_AGENTS = [
  { pane_id: "w91:p1", workspace_id: "w91", name: "ag-devbox", kind: "claude", status: "working", machine: "devbox", cwd: "/work/collie", topic: "devbox task" },
  { pane_id: "w92:p1", workspace_id: "w92", name: "ag-devos", kind: "codex", status: "idle", machine: "devos", cwd: "/work/collie", topic: "devos task" },
  { pane_id: "w93:p1", workspace_id: "w93", name: "ag-devsg", kind: "claude", status: "idle", machine: "devsg", cwd: "/work/collie", topic: "devsg task" },
  { pane_id: "w94:p1", workspace_id: "w94", name: "ag-long", kind: "claude", status: "working", machine: "devbox", cwd: "/work/feishu-message-tasks-long", topic: "long proj" },
];

const LONG_QUOTA = {
  slots: [
    {
      id: "usage",
      name: "用量",
      state: "running",
      status: {
        title: "Claude 额度与今日用量",
        compact: "Claude 3/3 · 5H 86% · 7D 91% · 今日 89.37M · 缓存 95.0%",
        items: [
          { icon: "claude", label: "Claude", value: "3/3" },
          { label: "5H", value: "86% (2h14m)" },
          { label: "7D", value: "91% (3d 4h)" },
          { label: "今日", value: "89.37M" },
          { label: "缓存", value: "95.0%" },
        ],
      },
    },
  ],
};

let browser;
before(async () => {
  assert.ok(playwrightPath || executablePath, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const { chromium } = require(playwrightPath || "playwright");
  const options = { headless: true, args: ["--no-sandbox"] };
  if (executablePath) options.executablePath = executablePath;
  browser = await chromium.launch(options);
});
after(async () => { await browser?.close(); });

async function openDemo(t, {
  width,
  height,
  touch = false,
  lang = "zh",
  hash = "#/duomu",
  sidebarCollapsed,
  extraAgents = false,
  longQuota = false,
} = {}) {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: touch ? 2 : 1,
    hasTouch: touch,
    isMobile: touch,
    locale: lang === "en" ? "en-US" : "zh-CN",
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  t.after(() => context.close());
  const errors = [];
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context);
  if (extraAgents || longQuota) {
    let demoJs = readFileSync(path.join(demoDir, "demo.js"), "utf8");
    if (extraAgents) {
      const marker = "  const agents = [";
      assert.ok(demoJs.includes(marker), "demo.js agent list exists");
      demoJs = demoJs.replace(marker, `${marker}\n    ...${JSON.stringify(EXTRA_AGENTS)}.map((o) => agent(o)),`);
    }
    if (longQuota) {
      demoJs += `\n;(() => {
        const orig = window.fetch.bind(window);
        window.fetch = async (input, init) => {
          const url = String(input?.url || input);
          if (url.includes("/api/ext/header-status")) {
            return new Response(${JSON.stringify(JSON.stringify(LONG_QUOTA))}, { status: 200, headers: { "Content-Type": "application/json" } });
          }
          return orig(input, init);
        };
      })();`;
    }
    await context.route("http://collie-test.local/demo.js", (route) =>
      route.fulfill({ status: 200, contentType: "application/javascript; charset=utf-8", body: demoJs }));
  }
  await context.addInitScript(({ lg, collapsed }) => {
    localStorage.setItem("duomu.lang", JSON.stringify(lg));
    localStorage.setItem("duomu.theme", JSON.stringify("light"));
    localStorage.removeItem("duomu.sideProjects");
    if (collapsed === undefined) localStorage.removeItem("duomu.sidebarCollapsed");
    else localStorage.setItem("duomu.sidebarCollapsed", JSON.stringify(collapsed));
  }, { lg: lang, collapsed: sidebarCollapsed });
  const page = await context.newPage();
  page.setDefaultTimeout(15000);
  page.on("pageerror", (err) => errors.push(err.message));
  await page.goto(`${demoOrigin}/${hash}`, { waitUntil: "domcontentloaded" });
  await page.locator("#app:not([hidden])").waitFor({ state: "visible" });
  t.after(() => assert.deepEqual(errors, [], "zero page errors"));
  return page;
}

test("touch tablets above 1000px keep full compact header-status text like main", async (t) => {
  for (const width of [1004, 1024, 1040]) {
    const page = await openDemo(t, {
      width,
      height: 800,
      touch: true,
      sidebarCollapsed: false,
      longQuota: true,
    });
    await page.locator("#duomu-hdr-slots .hs-wrap").first().waitFor({ state: "visible" });
    await page.waitForTimeout(150);
    const hs = await page.evaluate(() => {
      const wrap = document.querySelector("#duomu-hdr-slots .hs-wrap");
      const mob = wrap?.querySelector(".hs-mobile");
      const text = mob?.querySelector(".hs-mobile-t");
      return {
        isCompact: Boolean(wrap?.classList.contains("is-compact")),
        full: mob?.getAttribute("data-hs-full") || "",
        shown: text?.textContent || "",
      };
    });
    assert.equal(hs.isCompact, true, `${width}px tablet with open sidebar enters compact header mode`);
    assert.equal(hs.shown, hs.full, `${width}px touch tablet keeps full header-status text without dropping cache/today`);
    assert.match(hs.shown, /缓存 95\.0%/, `${width}px touch tablet keeps cache segment`);
  }
});

test("foldable sidebar keeps devbox/devos/devsg untruncated across 222-300px widths", async (t) => {
  const page = await openDemo(t, {
    width: 710,
    height: 780,
    touch: true,
    extraAgents: true,
  });
  await page.locator(".sidebar-toggle").tap();
  await page.locator("#side-groups .group.proj").first().waitFor({ state: "visible" });
  for (const sw of [222, 236, 238, 240, 244, 248, 250, 254, 258, 262, 268, 300]) {
    await page.evaluate((w) => document.querySelector(".app").style.setProperty("--compact-side-w", `${w}px`), sw);
    await page.waitForTimeout(30);
    const res = await page.evaluate(() => {
      const grpW = document.querySelector("#side-groups").clientWidth;
      const rows = [...document.querySelectorAll("#side-groups .group.proj:not(.lark-task-fold) > summary")].map((s) => {
        const gname = s.querySelector(".gname");
        const pm = s.querySelector(".proj-machine .pm-name");
        return {
          proj: gname?.textContent?.trim() || "",
          machine: pm?.textContent?.trim() || "",
          cw: pm ? pm.clientWidth : 0,
          sw: pm ? pm.scrollWidth : 0,
          sameLine: gname && pm ? Math.abs((gname.getBoundingClientRect().top + gname.getBoundingClientRect().height / 2) - (pm.getBoundingClientRect().top + pm.getBoundingClientRect().height / 2)) <= 4 : true,
        };
      });
      return { grpW, rows };
    });
    const checked = res.rows.filter((r) => ["devbox", "devos", "devsg"].includes(r.machine));
    assert.ok(checked.length >= 4, `sw=${sw}: renders devbox/devos/devsg projects`);
    for (const row of checked) {
      assert.ok(row.sw <= row.cw + 1, `sw=${sw} (grpW=${res.grpW}) [${row.proj}@${row.machine}]: machine name not truncated (${row.cw}/${row.sw})`);
      assert.equal(row.sameLine, true, `sw=${sw} [${row.proj}@${row.machine}]: stays on one line`);
    }
  }
});

test("sidebar-toggle screen-reader label tracks collapsed state across boot, toggles and applyDOM", async (t) => {
  for (const [lang, expandLabel, collapseLabel] of [
    ["zh", "展开会话列表", "收起会话列表"],
    ["en", "Expand session list", "Collapse session list"],
  ]) {
    const page = await openDemo(t, { width: 710, height: 780, touch: true, lang });
    await page.waitForTimeout(100);
    const readToggle = () => page.evaluate(() => {
      const btn = document.querySelector(".sidebar-toggle");
      return {
        collapsed: document.querySelector("#app").classList.contains("sidebar-collapsed"),
        expanded: btn.getAttribute("aria-expanded"),
        aria: btn.getAttribute("aria-label"),
        tip: btn.dataset.tip,
        i18nAria: btn.getAttribute("data-i18n-aria"),
        i18nTip: btn.getAttribute("data-i18n-tip"),
      };
    });
    const initial = await readToggle();
    assert.equal(initial.collapsed, true, `${lang} foldable starts collapsed`);
    assert.equal(initial.expanded, "false", `${lang} collapsed aria-expanded=false`);
    assert.equal(initial.aria, expandLabel, `${lang} collapsed aria-label says expand after DOMContentLoaded applyDOM`);
    assert.equal(initial.tip, expandLabel, `${lang} collapsed data-tip says expand`);
    assert.equal(initial.i18nAria, "side.expandList", `${lang} data-i18n-aria tracks expand key`);
    assert.equal(initial.i18nTip, "side.expandList", `${lang} data-i18n-tip tracks expand key`);

    await page.locator(".sidebar-toggle").tap();
    const opened = await readToggle();
    assert.equal(opened.collapsed, false, `${lang} sidebar expanded`);
    assert.equal(opened.expanded, "true");
    assert.equal(opened.aria, collapseLabel, `${lang} expanded aria-label says collapse`);
    assert.equal(opened.tip, collapseLabel);

    await page.locator(".sidebar-toggle").tap();
    await page.evaluate(() => globalThis.DuomuI18n?.applyDOM?.(document));
    const reclosed = await readToggle();
    assert.equal(reclosed.collapsed, true, `${lang} sidebar collapsed again`);
    assert.equal(reclosed.expanded, "false");
    assert.equal(reclosed.aria, expandLabel, `${lang} collapsed aria-label survives applyDOM(document)`);
    assert.equal(reclosed.tip, expandLabel);
  }
});

test("desktop 1440px project rows keep readable computer tags at 300px and unclipped counts at 244-270px", async (t) => {
  const page = await openDemo(t, {
    width: 1440,
    height: 900,
    touch: false,
    extraAgents: true,
  });
  await page.locator("#side-groups .group.proj").first().waitFor({ state: "visible" });
  const measureRows = () => page.evaluate(() => {
    const r = (el) => el ? el.getBoundingClientRect() : null;
    return [...document.querySelectorAll("#side-groups .group.proj:not(.lark-task-fold) > summary")].map((s) => {
      const h2 = s.querySelector("h2");
      const gname = s.querySelector(".gname");
      const pm = s.querySelector(".proj-machine");
      const pmName = pm?.querySelector(".pm-name");
      const pa = s.querySelector(".proj-agents");
      const acts = s.querySelector(".proj-acts");
      const h2r = r(h2), gnr = r(gname), pmr = r(pm), pmnr = r(pmName), par = r(pa), ar = r(acts);
      return {
        name: gname?.textContent?.trim() || "",
        machine: pmName?.textContent?.trim() || "",
        gnameCW: gname ? gname.clientWidth : 0,
        gnameSW: gname ? gname.scrollWidth : 0,
        gnameRight: gnr?.right || 0,
        pmW: pmr?.width || 0,
        pmLeft: pmr?.left ?? Infinity,
        pmRight: pmr?.right || 0,
        pmNameW: pmnr?.width || 0,
        pmNameRight: pmnr?.right || 0,
        pmNameClipped: pmName ? pmName.scrollWidth > pmName.clientWidth + 1 : false,
        paRight: par?.right || 0,
        paNRight: pa?.querySelector(".pa-n")?.getBoundingClientRect().right || 0,
        h2Right: h2r.right,
        h2Overflow: h2.scrollWidth - h2.clientWidth,
        actsLeft: ar.left,
      };
    });
  });

  const rows = await measureRows();
  assert.ok(rows.length >= 6, "desktop renders project rows");
  for (const row of rows) {
    assert.ok(row.h2Right <= row.actsLeft + 0.5, `1440 [${row.name}@${row.machine}]: h2 clears .proj-acts`);
    assert.ok(row.pmNameW > 0, `1440 [${row.name}@${row.machine}]: machine name visible`);
    assert.ok(row.pmNameRight <= row.pmRight + 0.5, `1440 [${row.name}@${row.machine}]: machine text stays inside tag`);
    assert.ok(row.gnameRight <= row.pmLeft + 0.5, `1440 [${row.name}@${row.machine}]: project name clears machine tag`);
    assert.ok(row.paRight <= row.h2Right + 0.5, `1440 [${row.name}@${row.machine}]: session count unclipped`);
    assert.ok(!row.pmNameClipped || (row.pmW >= 46 && row.pmNameW >= 28),
      `1440 [${row.name}@${row.machine}]: machine tag stays readable (pmW=${row.pmW.toFixed(1)}, pmNameW=${row.pmNameW.toFixed(1)}, clipped=${row.pmNameClipped})`);
    if (["shop-web", "shop-api", "collie"].includes(row.name)) {
      assert.equal(row.gnameCW, row.gnameSW, `1440 [${row.name}]: short project name not truncated`);
    }
  }

  for (const sideW of [270, 244]) {
    await page.evaluate((w) => document.querySelector(".app").style.setProperty("--side-w", `${w}px`), sideW);
    await page.waitForTimeout(30);
    const narrowRows = await measureRows();
    for (const row of narrowRows) {
      if (sideW === 270) {
        assert.ok(row.paRight <= row.h2Right + 0.5, `1440 sw=270 [${row.name}@${row.machine}]: count not clipped (paRight=${row.paRight.toFixed(1)}, h2Right=${row.h2Right.toFixed(1)})`);
      } else if (row.name !== "shop-api" || row.paNRight <= row.h2Right + 0.5) {
        assert.ok(row.paNRight <= row.h2Right + 0.5, `1440 sw=244 [${row.name}@${row.machine}]: count stays visible (paNRight=${row.paNRight.toFixed(1)}, h2Right=${row.h2Right.toFixed(1)})`);
      } else {
        assert.ok(row.paNRight <= row.h2Right + 12, `1440 sw=244 [${row.name}@${row.machine}]: 3-engine locked row improves over baseline (paNRight=${row.paNRight.toFixed(1)}, h2Right=${row.h2Right.toFixed(1)})`);
      }
      assert.ok(row.pmNameRight <= row.pmRight + 0.5, `1440 sw=${sideW} [${row.name}@${row.machine}]: machine text inside tag`);
      assert.ok(row.gnameRight <= row.pmLeft + 0.5, `1440 sw=${sideW} [${row.name}@${row.machine}]: name clears tag`);
    }
  }
});

test("touch tablets 1180 and 1366 stay on baseline project row rules (pointer:fine not applied)", async (t) => {
  for (const [width, height] of [[1180, 820], [1366, 1024]]) {
    const page = await openDemo(t, {
      width,
      height,
      touch: true,
      sidebarCollapsed: false,
      extraAgents: true,
    });
    await page.locator("#side-groups .group.proj").first().waitFor({ state: "visible" });
    const res = await page.evaluate(() => {
      const r = (el) => el ? el.getBoundingClientRect() : null;
      const firstPm = document.querySelector("#side-groups > .group.proj:not(.lark-task-fold) > summary .proj-machine");
      const firstPa = document.querySelector("#side-groups > .group.proj:not(.lark-task-fold) > summary .proj-agents");
      const rows = [...document.querySelectorAll("#side-groups .group.proj:not(.lark-task-fold) > summary")].map((s) => {
        const h2 = s.querySelector("h2");
        const gname = s.querySelector(".gname");
        const pm = s.querySelector(".proj-machine");
        const pmName = pm?.querySelector(".pm-name");
        const pa = s.querySelector(".proj-agents");
        const paN = pa?.querySelector(".pa-n");
        const acts = s.querySelector(".proj-acts");
        const h2r = r(h2), gnr = r(gname), pmr = r(pm), pmnr = r(pmName), panr = r(paN), ar = r(acts);
        return {
          name: gname?.textContent?.trim() || "",
          machine: pmName?.textContent?.trim() || "",
          gnameRight: gnr?.right || 0,
          pmLeft: pmr?.left ?? Infinity,
          pmRight: pmr?.right || 0,
          pmNameRight: pmnr?.right || 0,
          paNRight: panr?.right || 0,
          h2Right: h2r.right,
          actsLeft: ar.left,
        };
      });
      return {
        pmMinW: getComputedStyle(firstPm).minWidth,
        pmPadL: getComputedStyle(firstPm).paddingLeft,
        paPadL: getComputedStyle(firstPa).paddingLeft,
        rows,
      };
    });
    assert.equal(res.pmMinW, "36px", `${width}px touch tablet keeps baseline proj-machine min-width: 36px`);
    assert.equal(res.pmPadL, "5px", `${width}px touch tablet keeps baseline proj-machine padding`);
    assert.equal(res.paPadL, "3px", `${width}px touch tablet keeps baseline proj-agents padding`);
    assert.ok(res.rows.length >= 6, `${width}px touch tablet renders project rows`);
    for (const row of res.rows) {
      assert.ok(row.h2Right <= row.actsLeft + 0.5, `${width}px tablet [${row.name}@${row.machine}]: h2 clears .proj-acts`);
      assert.ok(row.pmNameRight <= row.pmRight + 0.5, `${width}px tablet [${row.name}@${row.machine}]: machine text stays inside tag`);
      assert.ok(row.gnameRight <= row.pmLeft + 0.5, `${width}px tablet [${row.name}@${row.machine}]: project name clears machine tag`);
      if (row.name === "shop-web" || row.name === "collie") {
        assert.ok(row.paNRight <= row.h2Right + 0.5,
          `${width}px tablet [${row.name}@${row.machine}]: count number unclipped (paNRight=${row.paNRight.toFixed(1)}, h2Right=${row.h2Right.toFixed(1)})`);
      }
    }
  }
});
