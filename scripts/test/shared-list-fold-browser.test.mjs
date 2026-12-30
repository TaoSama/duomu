// Real-browser tests for the shared inline list-fold module (web/list-fold.js +
// web/list-fold.css) across non-Today pages using real routes and real views:
// - Sidebar session lists (data-act="ext-more"), including mobile touch non-overlap
// - Stats project groups (data-tu-more)
// - Knowledge Base detail timeline & long people list (data-kb-tl-toggle,
//   data-kb-people-toggle), including listener-leak regression
// - Real pane session (#/p/<id>) worker turn changed files (65 files) across
//   1440 / 960 / 390px, including park/unpark fold reset regression
// - Real Mobile Quickview drawer (data-qv-more) and real Query Rail panel
//   (#pane-query-jump-panel / data-query-more)
// - Unchanged native <details> sections (Timers closed, Memory done, KB stale)
import test from "node:test";
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import path from "node:path";
import { readFileSync } from "node:fs";
import { demoDir, installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwrightPath = process.env.COLLIE_TEST_PLAYWRIGHT || "";
const executablePath = process.env.COLLIE_TEST_CHROMIUM || "";
const hasBrowser = Boolean(playwrightPath || executablePath);
const require = createRequire(import.meta.url);

let browser;
async function getBrowser() {
  if (browser) return browser;
  const { chromium } = require(playwrightPath || "playwright");
  const opts = { headless: true, args: ["--no-sandbox"] };
  if (executablePath) opts.executablePath = executablePath;
  browser = await chromium.launch(opts);
  return browser;
}

test.after(async () => {
  await browser?.close();
});

const waitFrames = (page, n = 3) => page.evaluate(
  (count) => new Promise((resolve) => {
    let left = count;
    const step = () => (--left <= 0 ? resolve() : requestAnimationFrame(step));
    requestAnimationFrame(step);
  }),
  n,
);

function buildExtraDemoScript({ idlePane = false } = {}) {
  let source = readFileSync(path.join(demoDir, "demo.js"), "utf8");
  const now = Date.now();
  const extraHistory = Array.from({ length: 34 }, (_, i) => ({
    id: "fold-h-" + i,
    kind: "codex",
    cwd: "/home/alex/code/shop-api",
    name: "fold-hist-" + (i + 1),
    session: "s-fold-" + i,
    ended: new Date(now - (i + 2) * 3600000).toISOString(),
    topic: "折叠测试历史会话 #" + (i + 1),
    machine: "devbox",
  }));
  const extraPending = Array.from({ length: 24 }, (_, i) => ({
    id: "qv-pend-" + i,
    at: new Date(now - (i + 1) * 60000).toISOString(),
    summary: "待确认事项 #" + (i + 1) + "：请确认是否继续执行",
    options: ["继续", "暂停"],
  }));
  const extraTurnFiles = Array.from({ length: 63 }, (_, i) => ({
    path: `internal/orders/mod_${String(i + 1).padStart(2, "0")}.go`,
    added: 12 + (i % 9),
    removed: 2 + (i % 4),
    lines: [
      "@@ -1,3 +1,5 @@",
      " package orders",
      `+var foldFile${i + 1} = true`,
    ],
  }));
  const extraQueryMsgs = Array.from({ length: 38 }, (_, i) => ([
    { kind: "user", text: `第 ${i + 1} 条提问：请检查迁移脚本 #${i + 1} 的回滚路径`, at: new Date(now - (45 - i) * 60000).toISOString() },
    { kind: "assistant", text: `已核对第 ${i + 1} 项迁移脚本，结论清晰。`, at: new Date(now - (45 - i) * 60000 + 15000).toISOString() },
  ])).flat();

  if (idlePane) {
    source = source.replace(
      'pane_id: "w3:p1", workspace_id: "w3", name: "codex-1", kind: "codex", status: "blocked"',
      'pane_id: "w3:p1", workspace_id: "w3", name: "codex-1", kind: "codex", status: "idle"',
    );
    source = source.replace(
      'const approvals = { "w3:p1": demoApproval };',
      "const approvals = {};",
    );
  }

  source = source.replace(
    "  const history = [",
    `  const history = [\n    ...${JSON.stringify(extraHistory)},`,
  );
  source = source.replace(
    "    entries, read: readPosition(), pending: computePending(),",
    `    entries, read: readPosition(), pending: [...computePending(), ...${JSON.stringify(extraPending)}],`,
  );
  source = source.replace(
    '      { kind: "assistant", text: "改好了，跑一下测试确认。", turn_done: true },',
    `      { ...tool("Edit", "internal/orders/batch.go", "+63 files"), tool_files: ${JSON.stringify(extraTurnFiles)} },\n      { kind: "assistant", text: "改好了，跑一下测试确认。", turn_done: true },`,
  );
  source = source.replace(
    '      { kind: "user", text: "migrations/ 里有不少重复和废弃的脚本，整理一下，保证从空库能一路升到最新。" },',
    `      ...${JSON.stringify(extraQueryMsgs)},\n      { kind: "user", text: "migrations/ 里有不少重复和废弃的脚本，整理一下，保证从空库能一路升到最新。" },`,
  );

  const patch = `
;(() => {
  const origFetch = window.fetch.bind(window);
  const now = Date.now();
  const makeUsageSummary = () => {
    const devProjects = Array.from({ length: 32 }, (_, i) => ({
      key: "dev-proj-" + i,
      name: "demo-project-" + (i + 1),
      place: "dev",
      total: (40 - i) * 12000,
      input: (40 - i) * 8000,
      output: (40 - i) * 4000,
      sessions: 3 + (i % 5),
    }));
    const total = devProjects.reduce((s, p) => s + p.total, 0);
    const range = { total, projects: devProjects, models: [{ name: "claude-sonnet", total }] };
    return {
      now_hour: 15,
      ranges: { "1d": range, "3d": range, "7d": range },
      heatmap_7d: Array.from({ length: 7 }, (_, d) => ({
        date: "2026-12-" + String(24 + d).padStart(2, "0"),
        recorded: true,
        hours: Array.from({ length: 24 }, () => 1000),
      })),
    };
  };
  const makeTimers = () => ({
    timers: [
      { id: "tm-active-1", name: "活跃定时", kind: "every", schedule: "every 30m", text: "巡检", enabled: true, paused: false, next_run: new Date(now + 600000).toISOString() },
      ...Array.from({ length: 12 }, (_, i) => ({
        id: "tm-closed-" + i,
        name: "已关闭定时 #" + (i + 1),
        kind: "once",
        schedule: "once",
        text: "历史定时任务说明 #" + (i + 1),
        enabled: false,
        paused: false,
        last_run: new Date(now - (i + 1) * 86400000).toISOString(),
      })),
    ],
  });
  const makeMemory = () => ({
    budget_bytes: 65536,
    upfront_bytes: 2048,
    messages_bytes: 1024,
    done_count: 12,
    files: [
      { name: "instructions.md", text: "# 指令\\n测试指令", bytes: 32 },
      ...Array.from({ length: 12 }, (_, i) => ({
        name: "tasks/done/2026-12-" + String(i + 1).padStart(2, "0") + "-task-" + (i + 1) + ".md",
        text: "# 已完成任务 #" + (i + 1) + "\\n详细记录内容",
        bytes: 128,
      })),
    ],
    dreams: [],
  });

  window.fetch = async (input, init = {}) => {
    const u = new URL(String(input?.url || input), location.href);
    const p = u.pathname;
    if (p === "/api/usage/summary") {
      return new Response(JSON.stringify(makeUsageSummary()), { headers: { "Content-Type": "application/json" } });
    }
    if (p === "/api/super/timers" && (!init.method || init.method === "GET")) {
      return new Response(JSON.stringify(makeTimers()), { headers: { "Content-Type": "application/json" } });
    }
    if (p === "/api/super/memory" && (!init.method || init.method === "GET")) {
      return new Response(JSON.stringify(makeMemory()), { headers: { "Content-Type": "application/json" } });
    }
    if (p === "/api/super/settings" && (!init.method || init.method === "GET")) {
      const resp = await origFetch(input, init);
      const data = await resp.json();
      data.settings = { ...(data.settings || {}), mobile_quickview: true };
      return new Response(JSON.stringify(data), { headers: { "Content-Type": "application/json" } });
    }
    return origFetch(input, init);
  };
})();`;
  return source + patch;
}

function buildExtraKBDemoScript() {
  let source = readFileSync(path.join(demoDir, "kb-demo.js"), "utf8");
  const nowSec = Math.floor(Date.now() / 1000);
  const extraStale = Array.from({ length: 12 }, (_, i) => ({
    object_id: "stale-fold-" + i,
    kind: "doc",
    path: "docs/stale-fold-" + i,
    title: "久未用归档条目 #" + (i + 1),
    parent_id: "",
    status: "fading",
    revision: 1,
    private: false,
    updated_at: nowSec - (90 + i) * 86400,
    last_seen_at: nowSec - (90 + i) * 86400,
  }));
  const projEntry = {
    object_id: "proj-fold-1",
    kind: "project",
    path: "projects/proj-fold-1",
    title: "折叠测试项目",
    parent_id: "",
    status: "active",
    revision: 2,
    private: false,
    pinned: true,
    updated_at: nowSec - 60,
    last_seen_at: nowSec - 60,
  };
  source = source.replace(
    "  const mockEntries = [",
    `  const mockEntries = [\n    ${JSON.stringify(projEntry)},\n    ...${JSON.stringify(extraStale)},`,
  );
  const patch = `
;(() => {
  const origFetch = window.fetch.bind(window);
  const nowSec = Math.floor(Date.now() / 1000);
  const makeKBDetail = () => ({
    entry: ${JSON.stringify(projEntry)},
    meta: { project_status: "active", importance: "p0", one_line: "包含长时间线与大量关联人员" },
    links: Array.from({ length: 210 }, (_, i) => ({
      from_id: "proj-fold-1",
      to_id: "person-fold-" + i,
      target_id: "person-fold-" + i,
      relation: "member",
      state: "active",
      kind: "person",
      title: "成员-" + String(i + 1).padStart(3, "0"),
    })),
    provenance: [],
  });
  const makeKBTimeline = () => ({
    entries: Array.from({ length: 30 }, (_, i) => ({
      created_at: nowSec - (i + 1) * 3600,
      entry_text: "时间线里程碑节点 #" + (i + 1) + "：完成了模块验证与状态同步。",
      source_name: "项目群",
    })),
  });
  window.fetch = async (input, init = {}) => {
    const u = new URL(String(input?.url || input), location.href);
    const p = u.pathname;
    if (p === "/api/kb/entries/proj-fold-1/timeline" && (!init.method || init.method === "GET")) {
      return new Response(JSON.stringify(makeKBTimeline()), { headers: { "Content-Type": "application/json" } });
    }
    if (p === "/api/kb/entries/proj-fold-1" && (!init.method || init.method === "GET")) {
      return new Response(JSON.stringify(makeKBDetail()), { headers: { "Content-Type": "application/json" } });
    }
    return origFetch(input, init);
  };
})();`;
  return source + patch;
}

async function openApp(t, { width = 1440, height = 900, isMobile = false, hasTouch = false, hash = "#/duomu", idlePane = false } = {}) {
  const b = await getBrowser();
  const context = await b.newContext({
    viewport: { width, height },
    isMobile,
    hasTouch,
    reducedMotion: "reduce",
    serviceWorkers: "block",
    locale: "zh-CN",
  });
  await installDemoRoute(context, "http://collie-test.local", { separateScripts: true });
  await context.addInitScript(() => {
    localStorage.setItem("duomu.lang", JSON.stringify("zh"));
    const tracked = { win: new Set(), vv: new Set() };
    const origWinAdd = window.addEventListener.bind(window);
    const origWinRem = window.removeEventListener.bind(window);
    window.addEventListener = function (type, listener, opts) {
      if (type === "resize" && listener) tracked.win.add(listener);
      return origWinAdd(type, listener, opts);
    };
    window.removeEventListener = function (type, listener, opts) {
      if (type === "resize" && listener) tracked.win.delete(listener);
      return origWinRem(type, listener, opts);
    };
    if (window.visualViewport) {
      const vv = window.visualViewport;
      const origVVAdd = vv.addEventListener.bind(vv);
      const origVVRem = vv.removeEventListener.bind(vv);
      vv.addEventListener = function (type, listener, opts) {
        if (type === "resize" && listener) tracked.vv.add(listener);
        return origVVAdd(type, listener, opts);
      };
      vv.removeEventListener = function (type, listener, opts) {
        if (type === "resize" && listener) tracked.vv.delete(listener);
        return origVVRem(type, listener, opts);
      };
    }
    window.__foldResizeTracked = tracked;
  });
  const page = await context.newPage();
  page.setDefaultTimeout(15000);
  const patchedDemo = buildExtraDemoScript({ idlePane });
  const patchedKBDemo = buildExtraKBDemoScript();
  await page.route("**/demo.js", (route) => route.fulfill({ contentType: "text/javascript; charset=utf-8", body: patchedDemo }));
  await page.route("**/kb-demo.js", (route) => route.fulfill({ contentType: "text/javascript; charset=utf-8", body: patchedKBDemo }));
  const errors = [];
  page.on("pageerror", (err) => errors.push(err.message));
  t.after(async () => { await context.close(); });
  await page.goto(`http://collie-test.local/${hash}`, { waitUntil: "networkidle" });
  await page.locator("#app:not([hidden])").waitFor({ state: "visible" });
  await page.evaluate(() => { document.querySelector(".demo-badge")?.remove(); });
  return { page, errors };
}

test("Sidebar ext-more sticks mid-scroll on PC (1440px) and Mobile (390px), does not steal taps from previous row, and disables on landscape", { skip: !hasBrowser }, async (t) => {
  for (const vp of [
    { name: "desktop", width: 1440, height: 900, isMobile: false, hasTouch: false },
    { name: "mobile", width: 390, height: 844, isMobile: true, hasTouch: true },
  ]) {
    const { page, errors } = await openApp(t, vp);
    if (vp.isMobile) {
      await page.evaluate(() => { location.hash = "#/sessions"; });
    }
    await page.waitForSelector("#side-groups [data-act=ext-more]");
    await waitFrames(page);

    const before = await page.evaluate(() => {
      const btn = document.querySelector("#side-groups [data-act=ext-more]");
      return { expanded: btn.getAttribute("aria-expanded"), text: btn.innerText.trim() };
    });
    assert.equal(before.expanded, "false", `${vp.name}: collapsed aria-expanded must be false`);
    assert.match(before.text, /还有 \d+ 个/);

    // Regression #3: on 390px touch, tapping 4px above the toggle (bottom edge of
    // the previous ended session row) must hit that session row, NOT expand ext-more.
    if (vp.isMobile) {
      const probe = await page.evaluate(() => {
        const btn = document.querySelector("#side-groups [data-act=ext-more]");
        btn.scrollIntoView({ block: "center" });
        const br = btn.getBoundingClientRect();
        const x = Math.round(br.left + br.width / 2);
        const y = Math.round(br.top - 4);
        const stack = document.elementsFromPoint(x, y);
        const topEl = stack[0];
        return {
          x,
          y,
          btnTop: Math.round(br.top),
          hitMore: Boolean(topEl?.closest?.("[data-act=ext-more]")),
          hitPrevItem: Boolean(topEl?.closest?.("a.item")),
        };
      });
      assert.equal(probe.hitMore, false, `390px touch 4px above ext-more (y=${probe.y}, btnTop=${probe.btnTop}) must NOT hit ext-more`);
      assert.equal(probe.hitPrevItem, true, "390px touch 4px above ext-more must hit the previous session item");
      await page.touchscreen.tap(probe.x, probe.y);
      await waitFrames(page, 4);
      const afterEdgeTap = await page.evaluate(() => ({
        hash: location.hash,
        extAll: JSON.parse(localStorage.getItem("duomu.extAll") || "false"),
      }));
      assert.equal(afterEdgeTap.extAll, false, "tapping bottom 4px of previous row must not expand ext-more");
      assert.notEqual(afterEdgeTap.hash, "#/sessions", "tapping bottom 4px of previous row must open that session");

      await page.evaluate(() => { location.hash = "#/sessions"; });
      await page.waitForSelector("#side-groups [data-act=ext-more]");
      await waitFrames(page);
    }

    const moreLoc = page.locator("#side-groups [data-act=ext-more]").first();
    if (vp.hasTouch) await moreLoc.tap();
    else await moreLoc.click();
    await page.waitForSelector('#side-groups [data-act=ext-more][aria-expanded="true"]');
    await waitFrames(page);

    const mid = await page.evaluate(() => {
      const btn = document.querySelector('#side-groups [data-act=ext-more][aria-expanded="true"]');
      const li = btn.closest("[data-list-fold-sticky]");
      const ul = li.parentElement;
      const scroller = window.duomuListFold.findScroller(btn);
      const rows = [...ul.querySelectorAll(":scope > li")];
      rows[Math.floor(rows.length / 3)].scrollIntoView({ block: "center" });
      return new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => {
        const sr = scroller.getBoundingClientRect();
        const lr = li.getBoundingClientRect();
        resolve({
          isStuck: li.classList.contains("is-stuck"),
          text: btn.innerText.trim(),
          bottomDiff: Math.abs(lr.bottom - sr.bottom),
        });
      })));
    });
    assert.equal(mid.text, "收起", `${vp.name}: expanded sidebar toggle text must be 收起`);
    assert.equal(mid.isStuck, true, `${vp.name}: expanded sidebar toggle must stick mid-scroll`);
    assert.ok(mid.bottomDiff <= 4, `${vp.name}: stuck sidebar bar must sit at scroller bottom (diff=${mid.bottomDiff})`);

    if (vp.isMobile) {
      await page.setViewportSize({ width: 844, height: 390 });
      await waitFrames(page, 4);
      const land = await page.evaluate(() => {
        const li = document.querySelector('#side-groups [data-act=ext-more][aria-expanded="true"]')?.closest("[data-list-fold-sticky]");
        return { isSticky: !!li?.classList.contains("is-sticky"), isStuck: !!li?.classList.contains("is-stuck") };
      });
      assert.equal(land.isSticky, false, "landscape must disable sidebar sticky");
      assert.equal(land.isStuck, false, "landscape must clear sidebar stuck");
      await page.setViewportSize({ width: 390, height: 844 });
      await waitFrames(page, 4);
    }

    const collapseLoc = page.locator('#side-groups [data-act=ext-more][aria-expanded="true"]').first();
    if (vp.hasTouch) await collapseLoc.tap();
    else await collapseLoc.click();
    await page.waitForSelector('#side-groups [data-act=ext-more][aria-expanded="false"]');
    await waitFrames(page);
    const after = await page.evaluate(() => {
      const btn = document.querySelector('#side-groups [data-act=ext-more][aria-expanded="false"]');
      const scroller = window.duomuListFold.findScroller(btn);
      const sr = scroller.getBoundingClientRect();
      const br = btn.getBoundingClientRect();
      return { visible: br.top >= sr.top - 1 && br.bottom <= sr.bottom + 1, text: btn.innerText.trim() };
    });
    assert.equal(after.visible, true, `${vp.name}: collapsed sidebar toggle must stay visible`);
    assert.match(after.text, /还有 \d+ 个/);
    assert.deepEqual(errors, [], `${vp.name}: no page errors`);
  }
});

test("Stats project group fold sticks mid-scroll and aligns cleanly on collapse", { skip: !hasBrowser }, async (t) => {
  const { page, errors } = await openApp(t, { width: 1440, height: 900, hash: "#/devices/stats" });
  await page.waitForSelector('.tu-more-btn[data-tu-group="dev"]');
  await waitFrames(page);

  await page.locator('.tu-more-btn[data-tu-group="dev"]').click();
  await page.waitForSelector('.tu-more-btn[data-tu-group="dev"][aria-expanded="true"]');
  await waitFrames(page);

  const mid = await page.evaluate(() => {
    const scroller = document.querySelector("#devices-body");
    const rows = [...document.querySelectorAll(".tu-rows .tu-row-btn")];
    rows[Math.floor(rows.length / 2)].scrollIntoView({ block: "center" });
    return new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => {
      const btn = document.querySelector('.tu-more-btn[data-tu-group="dev"]');
      const sr = scroller.getBoundingClientRect();
      const br = btn.getBoundingClientRect();
      resolve({
        isStuck: btn.classList.contains("is-stuck"),
        text: btn.innerText.trim(),
        bottomDiff: Math.abs(br.bottom - sr.bottom),
      });
    })));
  });
  assert.equal(mid.isStuck, true, "Stats project collapse button must stick mid-scroll");
  assert.equal(mid.text, "收起其余项");
  assert.ok(mid.bottomDiff <= 4, `Stats sticky button must sit at bottom (diff=${mid.bottomDiff})`);

  await page.locator('.tu-more-btn[data-tu-group="dev"]').click();
  await page.waitForSelector('.tu-more-btn[data-tu-group="dev"][aria-expanded="false"]');
  await waitFrames(page);
  const after = await page.evaluate(() => {
    const sr = document.querySelector("#devices-body").getBoundingClientRect();
    const br = document.querySelector('.tu-more-btn[data-tu-group="dev"]').getBoundingClientRect();
    return { visible: br.top >= sr.top - 1 && br.bottom <= sr.bottom + 1 };
  });
  assert.equal(after.visible, true, "Collapsed stats toggle must remain visible in viewport");
  assert.deepEqual(errors, []);
});

test("KB detail timeline & tall people list stick mid-scroll without leaking listeners, and native <details> groups stay untouched", { skip: !hasBrowser }, async (t) => {
  const { page, errors } = await openApp(t, { width: 1440, height: 900, hash: "#/auto/kb" });
  await page.waitForSelector('[data-kb-open="proj-fold-1"]');
  await page.locator('[data-kb-open="proj-fold-1"]').click();
  await page.waitForSelector("[data-kb-tl-toggle]");
  await waitFrames(page);

  // 1) KB Timeline fold
  await page.locator("[data-kb-tl-toggle]").click();
  await page.waitForSelector('[data-kb-tl-toggle][aria-expanded="true"]');
  await waitFrames(page);
  const tlMid = await page.evaluate(() => {
    const scroller = document.querySelector(".kb-detail-scroll");
    const rows = [...document.querySelectorAll(".kb-tl-row")];
    rows[Math.floor(rows.length / 2)].scrollIntoView({ block: "center" });
    return new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => {
      const btn = document.querySelector("[data-kb-tl-toggle]");
      const sr = scroller.getBoundingClientRect();
      const br = btn.getBoundingClientRect();
      resolve({
        isStuck: btn.classList.contains("is-stuck"),
        text: btn.innerText.trim(),
        bottomDiff: Math.abs(br.bottom - sr.bottom),
      });
    })));
  });
  assert.equal(tlMid.isStuck, true, "KB timeline collapse button must stick mid-scroll");
  assert.equal(tlMid.text, "收起时间线");
  assert.ok(tlMid.bottomDiff <= 4, `KB timeline sticky button must sit at bottom (diff=${tlMid.bottomDiff})`);
  await page.locator("[data-kb-tl-toggle]").click();
  await page.waitForSelector('[data-kb-tl-toggle][aria-expanded="false"]');
  await waitFrames(page);
  const tlAfter = await page.evaluate(() => {
    const sr = document.querySelector(".kb-detail-scroll").getBoundingClientRect();
    const br = document.querySelector("[data-kb-tl-toggle]").getBoundingClientRect();
    return { visible: br.top >= sr.top - 1 && br.bottom <= sr.bottom + 1 };
  });
  assert.equal(tlAfter.visible, true, "Collapsed KB timeline toggle must stay visible");

  // 2) KB People fold (210 people so group is genuinely taller than .kb-detail-scroll)
  await page.locator("[data-kb-people-toggle]").scrollIntoViewIfNeeded();
  await page.locator("[data-kb-people-toggle]").click();
  await page.waitForSelector('[data-kb-people-toggle][aria-expanded="true"]');
  await waitFrames(page);
  const pplMid = await page.evaluate(() => {
    const scroller = document.querySelector(".kb-detail-scroll");
    const chips = [...document.querySelectorAll(".kb-person")];
    chips[Math.floor(chips.length / 2)].scrollIntoView({ block: "center" });
    return new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => {
      const btn = document.querySelector("[data-kb-people-toggle]");
      const sr = scroller.getBoundingClientRect();
      const br = btn.getBoundingClientRect();
      resolve({
        text: btn.innerText.trim(),
        expanded: btn.getAttribute("aria-expanded"),
        isStuck: btn.classList.contains("is-stuck"),
        bottomDiff: Math.abs(br.bottom - sr.bottom),
      });
    })));
  });
  assert.equal(pplMid.expanded, "true");
  assert.equal(pplMid.text, "收起人员");
  assert.equal(pplMid.isStuck, true, "KB tall people group collapse button must stick mid-scroll");
  assert.ok(pplMid.bottomDiff <= 4, `KB people sticky button must sit at bottom (diff=${pplMid.bottomDiff})`);
  await page.locator("[data-kb-people-toggle]").click();
  await page.waitForSelector('[data-kb-people-toggle][aria-expanded="false"]');
  await waitFrames(page);
  const pplAfter = await page.evaluate(() => {
    const sr = document.querySelector(".kb-detail-scroll").getBoundingClientRect();
    const br = document.querySelector("[data-kb-people-toggle]").getBoundingClientRect();
    return { visible: br.top >= sr.top - 1 && br.bottom <= sr.bottom + 1 };
  });
  assert.equal(pplAfter.visible, true, "Collapsed KB people toggle must stay visible");

  // 3) Regression #4: repeated expand/collapse rounds on KB timeline must NOT
  // leak window/visualViewport resize listeners or read detached detail nodes.
  const leakRes = await page.evaluate(async () => {
    const wait2 = () => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
    let detachedRectReads = 0;
    const seenScrollers = new Set();
    const wrapScroller = () => {
      const s = document.querySelector(".kb-detail-scroll");
      if (!s || seenScrollers.has(s)) return;
      seenScrollers.add(s);
      const orig = s.getBoundingClientRect.bind(s);
      s.getBoundingClientRect = () => {
        if (!s.isConnected) detachedRectReads++;
        return orig();
      };
    };
    wrapScroller();
    const beforeWin = window.__foldResizeTracked.win.size;
    const beforeVV = window.__foldResizeTracked.vv.size;

    for (let round = 0; round < 4; round++) {
      document.querySelector("[data-kb-tl-toggle]")?.click();
      await wait2();
      wrapScroller();
      document.querySelector("[data-kb-tl-toggle]")?.click();
      await wait2();
      wrapScroller();
    }

    window.dispatchEvent(new Event("resize"));
    await wait2();

    return {
      beforeWin,
      afterWin: window.__foldResizeTracked.win.size,
      beforeVV,
      afterVV: window.__foldResizeTracked.vv.size,
      seenCount: seenScrollers.size,
      detachedRectReads,
    };
  });
  assert.ok(leakRes.seenCount >= 5, `expected multiple rebuilt .kb-detail-scroll instances, got ${leakRes.seenCount}`);
  assert.equal(leakRes.afterWin, leakRes.beforeWin, `window resize listener count grew: ${leakRes.beforeWin} -> ${leakRes.afterWin}`);
  assert.equal(leakRes.afterVV, leakRes.beforeVV, `visualViewport resize listener count grew: ${leakRes.beforeVV} -> ${leakRes.afterVV}`);
  assert.equal(leakRes.detachedRectReads, 0, `resize read ${leakRes.detachedRectReads} detached .kb-detail-scroll nodes`);

  // 4) Native whole-group <details> (KB stale, Timers closed, Memory done) stay
  // unchanged (no extra .list-fold-close button added).
  await page.locator("details.kb-sec-fold > summary").click();
  await page.waitForSelector("details.kb-sec-fold[open]");
  assert.equal(await page.locator("details.kb-sec-fold .list-fold-close").count(), 0, "KB stale <details> must not add extra collapse bar");

  await page.evaluate(() => { location.hash = "#/auto/timers"; });
  await page.waitForSelector("details[data-ended-timers] > summary");
  await page.locator("details[data-ended-timers] > summary").click();
  await page.waitForSelector("details[data-ended-timers][open]");
  assert.equal(await page.locator("details[data-ended-timers] .list-fold-close").count(), 0, "Timers closed <details> must not add extra collapse bar");

  await page.evaluate(() => { location.hash = "#/auto/memory"; });
  await page.waitForSelector('details.mem-done[data-path="tasks/done/"] > summary');
  await page.locator('details.mem-done[data-path="tasks/done/"] > summary').click();
  await page.waitForSelector('details.mem-done[data-path="tasks/done/"][open]');
  assert.equal(await page.locator('details.mem-done[data-path="tasks/done/"] .list-fold-close').count(), 0, "Memory done <details> must not add extra collapse bar");
  assert.deepEqual(errors, []);
});

test("Real pane session (#/p/<id>) worker turn changed files (65 files) sticks mid-scroll across 1440/960/390px, resets on switch-away, and does not steal previous row taps", { skip: !hasBrowser }, async (t) => {
  for (const vp of [
    { name: "desktop-1440", width: 1440, height: 900, isMobile: false, hasTouch: false },
    { name: "desktop-960", width: 960, height: 760, isMobile: false, hasTouch: false },
    { name: "mobile-390", width: 390, height: 844, isMobile: true, hasTouch: true },
  ]) {
    const { page, errors } = await openApp(t, { ...vp, hash: "#/p/w3:p1" });
    await page.waitForSelector("#detail:not([hidden]) #thread [data-turn-files-toggle]");
    await waitFrames(page);

    const before = await page.evaluate(() => {
      const thread = document.querySelector("#thread");
      const btn = thread.querySelector("[data-turn-files-toggle]");
      btn.scrollIntoView({ block: "center" });
      const br = btn.getBoundingClientRect();
      const topEl = document.elementsFromPoint(Math.round(br.left + br.width / 2), Math.round(br.top - 4))[0];
      return {
        text: btn.innerText.trim(),
        expanded: btn.getAttribute("aria-expanded"),
        foundSelf: window.duomuListFold.findScroller(thread) === thread,
        foundFromBtn: window.duomuListFold.findScroller(btn) === thread,
        edgeHitsToggle: Boolean(topEl?.closest?.("[data-turn-files-toggle]")),
        edgeHitsPrevFile: Boolean(topEl?.closest?.(".worker-turn-file")),
      };
    });
    assert.equal(before.expanded, "false", `${vp.name}: initially collapsed`);
    assert.match(before.text, /其余 60 个文件/, `${vp.name}: shows remaining count`);
    assert.equal(before.foundSelf, true, `${vp.name}: findScroller(#thread) must return #thread itself`);
    assert.equal(before.foundFromBtn, true, `${vp.name}: findScroller(btn) must return #thread`);
    assert.equal(before.edgeHitsToggle, false, `${vp.name}: 4px above toggle must not hit toggle`);
    assert.equal(before.edgeHitsPrevFile, true, `${vp.name}: 4px above toggle must hit previous file row`);

    const toggleLoc = page.locator("#thread [data-turn-files-toggle]");
    if (vp.hasTouch) await toggleLoc.tap();
    else await toggleLoc.click();
    await page.waitForSelector('#thread [data-turn-files-toggle][aria-expanded="true"]');
    await waitFrames(page);

    const mid = await page.evaluate(() => {
      const thread = document.querySelector("#thread");
      const btn = thread.querySelector('[data-turn-files-toggle][aria-expanded="true"]');
      const rowsWrap = thread.querySelector(".worker-turn-more-rows");
      const rows = [...rowsWrap.querySelectorAll(".worker-turn-file")];
      rows[Math.floor(rows.length / 2)].scrollIntoView({ block: "center" });
      return new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => {
        const tr = thread.getBoundingClientRect();
        const br = btn.getBoundingClientRect();
        const cx = Math.round(br.left + br.width / 2);
        const cy = Math.round(br.top + br.height / 2);
        const hitEl = document.elementsFromPoint(cx, cy)[0];
        const jumpBtn = document.querySelector("#pane-jump:not([hidden])");
        const jr = jumpBtn?.getBoundingClientRect() || null;
        resolve({
          text: btn.innerText.trim(),
          afterRows: !!(rowsWrap.compareDocumentPosition(btn) & Node.DOCUMENT_POSITION_FOLLOWING),
          isSticky: btn.classList.contains("is-sticky"),
          isStuck: btn.classList.contains("is-stuck"),
          btnTop: Math.round(br.top),
          btnBottom: Math.round(br.bottom),
          threadTop: Math.round(tr.top),
          threadBottom: Math.round(tr.bottom),
          bottomDiff: Math.abs(br.bottom - tr.bottom),
          inThread: br.top >= tr.top - 1 && br.bottom <= tr.bottom + 2,
          hitToggle: Boolean(hitEl?.closest?.("[data-turn-files-toggle]")),
          jumpVisible: Boolean(jr),
          jumpClear: !jr || jr.bottom <= br.top - 10,
          cx,
          cy,
        });
      })));
    });
    assert.equal(mid.text, "收起", `${vp.name}: expanded text must be 收起`);
    assert.equal(mid.afterRows, true, `${vp.name}: toggle must sit AFTER expanded file rows`);
    assert.equal(mid.isSticky, true, `${vp.name}: toggle must get .is-sticky`);
    assert.equal(mid.isStuck, true, `${vp.name}: toggle must get .is-stuck mid-scroll`);
    assert.equal(mid.inThread, true, `${vp.name}: sticky toggle must stay inside #thread (btn=${mid.btnTop}..${mid.btnBottom}, thread=${mid.threadTop}..${mid.threadBottom})`);
    assert.ok(mid.bottomDiff <= 4, `${vp.name}: sticky toggle must sit at #thread bottom (diff=${mid.bottomDiff})`);
    assert.equal(mid.hitToggle, true, `${vp.name}: center of sticky toggle must hit toggle, not jump button`);
    assert.equal(mid.jumpClear, true, `${vp.name}: #pane-jump must stay clearly above sticky toggle`);

    // Regression #2: switching away to another pane and returning resets the
    // expanded file list back to collapsed, matching main's <details> park behavior.
    await page.evaluate(() => { location.hash = "#/p/w1:p1"; });
    await page.waitForFunction(() => document.querySelector("#d-name")?.textContent && !document.querySelector("#thread [data-turn-files-toggle]"));
    await waitFrames(page);
    await page.evaluate(() => { location.hash = "#/p/w3:p1"; });
    await page.waitForSelector("#detail:not([hidden]) #thread [data-turn-files-toggle]");
    await waitFrames(page);
    const returned = await page.evaluate(() => {
      const wrap = document.querySelector("#thread .worker-turn-more");
      const rows = wrap?.querySelector(".worker-turn-more-rows");
      const btn = wrap?.querySelector("[data-turn-files-toggle]");
      return {
        hasOpen: wrap?.hasAttribute("data-open"),
        rowsHidden: rows?.hidden,
        expanded: btn?.getAttribute("aria-expanded"),
        text: btn?.innerText?.trim(),
        isStuck: btn?.classList.contains("is-stuck"),
      };
    });
    assert.equal(returned.hasOpen, false, `${vp.name}: returning to parked pane must clear data-open`);
    assert.equal(returned.rowsHidden, true, `${vp.name}: returning to parked pane must hide extra file rows`);
    assert.equal(returned.expanded, "false", `${vp.name}: returning to parked pane must reset aria-expanded`);
    assert.match(returned.text, /其余 60 个文件/, `${vp.name}: returning to parked pane must restore collapsed label`);
    assert.equal(returned.isStuck, false, `${vp.name}: returning to parked pane must not leave stuck class`);

    // Expand again, scroll mid-list, and tap/click the exact center of the stuck bar to collapse.
    const reToggle = page.locator("#thread [data-turn-files-toggle]");
    if (vp.hasTouch) await reToggle.tap();
    else await reToggle.click();
    await page.waitForSelector('#thread [data-turn-files-toggle][aria-expanded="true"]');
    await waitFrames(page);
    const tapCoords = await page.evaluate(() => {
      const rows = [...document.querySelectorAll("#thread .worker-turn-more-rows .worker-turn-file")];
      rows[Math.floor(rows.length / 2)].scrollIntoView({ block: "center" });
      return new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => {
        const br = document.querySelector('#thread [data-turn-files-toggle][aria-expanded="true"]').getBoundingClientRect();
        resolve({ x: Math.round(br.left + br.width / 2), y: Math.round(br.top + br.height / 2) });
      })));
    });
    if (vp.hasTouch) await page.touchscreen.tap(tapCoords.x, tapCoords.y);
    else await page.mouse.click(tapCoords.x, tapCoords.y);
    await page.waitForSelector('#thread [data-turn-files-toggle][aria-expanded="false"]');
    await waitFrames(page);

    const after = await page.evaluate(() => {
      const thread = document.querySelector("#thread");
      const btn = thread.querySelector('[data-turn-files-toggle][aria-expanded="false"]');
      const tr = thread.getBoundingClientRect();
      const br = btn.getBoundingClientRect();
      return {
        text: btn.innerText.trim(),
        visible: br.top >= tr.top - 1 && br.bottom <= tr.bottom + 1,
      };
    });
    assert.match(after.text, /其余 60 个文件/, `${vp.name}: collapsed text restored`);
    assert.equal(after.visible, true, `${vp.name}: collapsed toggle stays visible inside #thread`);
    assert.deepEqual(errors, [], `${vp.name}: no page errors`);
  }
});

test("Idle pane (#/p/w3:p1 without decision card) lifts #pane-jump above stuck collapse bar with zero overlap across 390/412/1440px", { skip: !hasBrowser }, async (t) => {
  for (const vp of [
    { name: "phone-390", width: 390, height: 844, isMobile: true, hasTouch: true },
    { name: "phone-412", width: 412, height: 915, isMobile: true, hasTouch: true },
    { name: "desktop-1440", width: 1440, height: 900, isMobile: false, hasTouch: false },
  ]) {
    const { page, errors } = await openApp(t, { ...vp, hash: "#/p/w3:p1", idlePane: true });
    await page.waitForSelector("#detail:not([hidden]) #thread [data-turn-files-toggle]");
    await waitFrames(page);

    // Baseline when NOT stuck: scrolling up shows #pane-jump at bottom: 12px.
    // Not all the way up: within 40px of the top the page before is loaded, and
    // when it lands the file list is drawn again under the click below.
    const baseJump = await page.evaluate(() => {
      const thread = document.querySelector("#thread");
      thread.scrollTop = 60;
      return new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => {
        const tr = thread.getBoundingClientRect();
        const jump = document.querySelector("#pane-jump");
        const jr = jump.getBoundingClientRect();
        resolve({
          stuckAttr: thread.dataset.listFoldStuck || "",
          jumpHidden: jump.hidden,
          bottomOffset: Math.round(tr.bottom - jr.bottom),
        });
      })));
    });
    assert.equal(baseJump.stuckAttr, "", `${vp.name}: baseline must not set data-list-fold-stuck`);
    assert.equal(baseJump.jumpHidden, false, `${vp.name}: #pane-jump appears when scrolled up`);
    assert.ok(Math.abs(baseJump.bottomOffset - 12) <= 2, `${vp.name}: unstuck #pane-jump stays at baseline 12px (got ${baseJump.bottomOffset})`);

    // Expand 65 files and scroll row 31 to middle so both stuck bar and #pane-jump show.
    const toggleLoc = page.locator("#thread [data-turn-files-toggle]");
    await toggleLoc.scrollIntoViewIfNeeded();
    if (vp.hasTouch) await toggleLoc.tap();
    else await toggleLoc.click();
    await page.waitForSelector('#thread [data-turn-files-toggle][aria-expanded="true"]');
    await waitFrames(page);

    const mid = await page.evaluate(() => {
      const thread = document.querySelector("#thread");
      const rows = [...thread.querySelectorAll(".worker-turn-more-rows .worker-turn-file")];
      rows[30].scrollIntoView({ block: "center" });
      return new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => {
        const btn = thread.querySelector('[data-turn-files-toggle][aria-expanded="true"]');
        const jump = document.querySelector("#pane-jump");
        const br = btn.getBoundingClientRect();
        const jr = jump.getBoundingClientRect();
        const btnCx = Math.round(br.left + br.width / 2);
        const btnCy = Math.round(br.top + br.height / 2);
        const jumpCx = Math.round(jr.left + jr.width / 2);
        const jumpCy = Math.round(jr.top + jr.height / 2);
        resolve({
          isStuck: btn.classList.contains("is-stuck"),
          stuckAttr: thread.dataset.listFoldStuck || "",
          jumpHidden: jump.hidden,
          btnRect: { top: Math.round(br.top), bottom: Math.round(br.bottom) },
          jumpRect: { top: Math.round(jr.top), bottom: Math.round(jr.bottom) },
          gap: Math.round(br.top - jr.bottom),
          centerHitsToggle: Boolean(document.elementsFromPoint(btnCx, btnCy)[0]?.closest?.("[data-turn-files-toggle]")),
          jumpCenterHitsJump: Boolean(document.elementsFromPoint(jumpCx, jumpCy)[0]?.closest?.("#pane-jump")),
          btnCx,
          btnCy,
          jumpCx,
          jumpCy,
          scrollBefore: Math.round(thread.scrollTop),
        });
      })));
    });
    assert.equal(mid.isStuck, true, `${vp.name}: collapse bar must stick mid-scroll`);
    assert.equal(mid.stuckAttr, "1", `${vp.name}: #thread must set data-list-fold-stuck="1"`);
    assert.equal(mid.jumpHidden, false, `${vp.name}: #pane-jump must remain visible mid-scroll`);
    assert.ok(mid.gap >= 10, `${vp.name}: #pane-jump (bottom=${mid.jumpRect.bottom}) must sit strictly above collapse bar (top=${mid.btnRect.top}, gap=${mid.gap})`);
    assert.equal(mid.centerHitsToggle, true, `${vp.name}: center of collapse bar must hit toggle, not #pane-jump`);
    assert.equal(mid.jumpCenterHitsJump, true, `${vp.name}: center of #pane-jump must hit #pane-jump`);

    // Tap/click the exact center of the collapse bar -> must collapse (NOT jump to bottom).
    if (vp.hasTouch) await page.touchscreen.tap(mid.btnCx, mid.btnCy);
    else await page.mouse.click(mid.btnCx, mid.btnCy);
    await page.waitForSelector('#thread [data-turn-files-toggle][aria-expanded="false"]');
    await waitFrames(page);
    const afterCollapse = await page.evaluate(() => {
      const thread = document.querySelector("#thread");
      const btn = thread.querySelector('[data-turn-files-toggle][aria-expanded="false"]');
      const tr = thread.getBoundingClientRect();
      const br = btn.getBoundingClientRect();
      return {
        stuckAttr: thread.dataset.listFoldStuck || "",
        visible: br.top >= tr.top - 1 && br.bottom <= tr.bottom + 1,
      };
    });
    assert.equal(afterCollapse.stuckAttr, "", `${vp.name}: collapse clears data-list-fold-stuck`);
    assert.equal(afterCollapse.visible, true, `${vp.name}: collapsed toggle stays visible`);

    // Re-expand, scroll mid-list, and tap/click #pane-jump center -> jumps to thread bottom and clears stuck state.
    if (vp.hasTouch) await toggleLoc.tap();
    else await toggleLoc.click();
    await page.waitForSelector('#thread [data-turn-files-toggle][aria-expanded="true"]');
    await waitFrames(page);
    const jumpPt = await page.evaluate(() => {
      const rows = [...document.querySelectorAll("#thread .worker-turn-more-rows .worker-turn-file")];
      rows[30].scrollIntoView({ block: "center" });
      return new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => {
        const jr = document.querySelector("#pane-jump").getBoundingClientRect();
        resolve({ x: Math.round(jr.left + jr.width / 2), y: Math.round(jr.top + jr.height / 2) });
      })));
    });
    if (vp.hasTouch) await page.touchscreen.tap(jumpPt.x, jumpPt.y);
    else await page.mouse.click(jumpPt.x, jumpPt.y);
    await waitFrames(page, 4);
    const afterJump = await page.evaluate(() => {
      const thread = document.querySelector("#thread");
      return {
        atBottom: thread.scrollHeight - thread.scrollTop - thread.clientHeight < 10,
        stuckAttr: thread.dataset.listFoldStuck || "",
        expanded: thread.querySelector("[data-turn-files-toggle]")?.getAttribute("aria-expanded"),
      };
    });
    assert.equal(afterJump.atBottom, true, `${vp.name}: tapping lifted #pane-jump scrolls to bottom`);
    assert.equal(afterJump.expanded, "true", `${vp.name}: tapping #pane-jump keeps files expanded`);
    assert.equal(afterJump.stuckAttr, "", `${vp.name}: reaching bottom clears stuck state`);
    assert.deepEqual(errors, [], `${vp.name}: no page errors`);
  }
});

test("Real Mobile Quickview and real Query Rail panel expand/stick/collapse cleanly on 390px touch", { skip: !hasBrowser }, async (t) => {
  const { page, errors } = await openApp(t, { width: 390, height: 844, isMobile: true, hasTouch: true, hash: "#/p/w4:p1" });
  await page.waitForSelector("#detail:not([hidden]) #pane-query-jump-btn:not([hidden])");
  await waitFrames(page);

  // 1) Real Query Rail panel (#pane-query-jump-panel) on real pane w4:p1 (39 user queries)
  await page.locator("#pane-query-jump-btn").tap();
  await page.waitForSelector("#pane-query-jump-panel:not([hidden]) [data-query-more]");
  await waitFrames(page);

  await page.locator("#pane-query-jump-panel [data-query-more]").tap();
  await page.waitForSelector('#pane-query-jump-panel [data-query-more][aria-expanded="true"]');
  await waitFrames(page);

  const qrMid = await page.evaluate(() => {
    const panel = document.querySelector("#pane-query-jump-panel");
    const items = [...panel.querySelectorAll(".qj-item")];
    items[Math.floor(items.length / 2)].scrollIntoView({ block: "center" });
    return new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => {
      const btn = panel.querySelector("[data-query-more]");
      const sr = panel.getBoundingClientRect();
      const br = btn.getBoundingClientRect();
      resolve({
        text: btn.innerText.trim(),
        expanded: btn.getAttribute("aria-expanded"),
        isStuck: btn.classList.contains("is-stuck"),
        bottomDiff: Math.abs(br.bottom - sr.bottom),
        focused: document.activeElement === btn,
      });
    })));
  });
  assert.equal(qrMid.expanded, "true");
  assert.equal(qrMid.text, "收起");
  assert.equal(qrMid.isStuck, true, "Real Query Rail collapse button must stick mid-scroll inside #pane-query-jump-panel");
  assert.ok(qrMid.bottomDiff <= 4, `Real Query Rail sticky button must sit at panel bottom (diff=${qrMid.bottomDiff})`);
  assert.equal(qrMid.focused, true, "Expanding Query Rail keeps focus on toggle for keyboard collapse");

  await page.locator('#pane-query-jump-panel [data-query-more][aria-expanded="true"]').tap();
  await page.waitForSelector('#pane-query-jump-panel [data-query-more][aria-expanded="false"]');
  await waitFrames(page);
  const qrAfter = await page.evaluate(() => {
    const panel = document.querySelector("#pane-query-jump-panel");
    const btn = panel.querySelector("[data-query-more]");
    const sr = panel.getBoundingClientRect();
    const br = btn.getBoundingClientRect();
    return {
      text: btn.innerText.trim(),
      visible: br.top >= sr.top - 1 && br.bottom <= sr.bottom + 1,
      focused: document.activeElement === btn,
    };
  });
  assert.match(qrAfter.text, /展开更早的 \d+ 条/);
  assert.equal(qrAfter.visible, true, "Collapsed Query Rail toggle must stay visible inside panel");
  assert.equal(qrAfter.focused, true, "Collapsed Query Rail toggle must keep focus");

  // 2) Real Mobile Quickview: pending list (24 items) -> tap expand -> sticky 收起 -> tap collapse
  await page.evaluate(() => { location.hash = "#/sessions"; });
  await page.waitForSelector("#quickview-btn");
  await page.locator("#quickview-btn").tap();
  await page.waitForSelector("#quickview-dialog[open] [data-qv-more=pending]");
  await waitFrames(page);
  await page.locator("#quickview-dialog [data-qv-more=pending]").tap();
  await page.waitForSelector('#quickview-dialog [data-qv-more="pending"][aria-expanded="true"]');
  await waitFrames(page);
  const qvMid = await page.evaluate(() => {
    const rows = [...document.querySelectorAll("#qv-pending .qv-pending-item")];
    rows[Math.floor(rows.length / 2)].scrollIntoView({ block: "center" });
    return new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => {
      const btn = document.querySelector('#qv-pending [data-qv-more="pending"]');
      const sr = document.querySelector("#qv-body").getBoundingClientRect();
      const br = btn.getBoundingClientRect();
      resolve({
        isStuck: btn.classList.contains("is-stuck"),
        text: btn.innerText.trim(),
        expanded: btn.getAttribute("aria-expanded"),
        bottomDiff: Math.abs(br.bottom - sr.bottom),
      });
    })));
  });
  assert.equal(qvMid.expanded, "true");
  assert.equal(qvMid.text, "收起");
  assert.equal(qvMid.isStuck, true, "Mobile Quickview collapse button must stick mid-scroll");
  assert.ok(qvMid.bottomDiff <= 4, `Mobile Quickview sticky button must sit at drawer bottom (diff=${qvMid.bottomDiff})`);

  await page.locator('#quickview-dialog [data-qv-more="pending"]').tap();
  await page.waitForSelector('#quickview-dialog [data-qv-more="pending"][aria-expanded="false"]');
  await waitFrames(page);
  const qvAfter = await page.evaluate(() => {
    const sr = document.querySelector("#qv-body").getBoundingClientRect();
    const btn = document.querySelector('#qv-pending [data-qv-more="pending"]');
    const br = btn.getBoundingClientRect();
    return { text: btn.innerText.trim(), visible: br.top >= sr.top - 1 && br.bottom <= sr.bottom + 1 };
  });
  assert.match(qvAfter.text, /还有 \d+ 项/);
  assert.equal(qvAfter.visible, true, "Collapsed Quickview toggle must stay visible");
  assert.deepEqual(errors, []);
});
