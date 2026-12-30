// Today (#/wb): expanded list groups place the collapse row at the end, keep it
// reachable above the bottom navigation bar while scrolling long groups (at most
// one stuck at a time, never in short landscape), keep viewport anchored on
// expand/collapse/SSE refresh, and cover all Today/Yesterday/Tomorrow folds.
import assert from "node:assert/strict";
import { existsSync, readFileSync, statSync } from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import { after, before, test } from "node:test";
import { demoDir } from "./activity-log-browser-harness.mjs";

const require = createRequire(import.meta.url);
const ORIGIN = "http://collie-test.local";
const TYPES = {
  ".html": "text/html",
  ".js": "application/javascript",
  ".mjs": "application/javascript",
  ".css": "text/css",
  ".svg": "image/svg+xml",
  ".woff2": "font/woff2",
  ".json": "application/json",
  ".png": "image/png",
};

let browser;
before(async () => {
  const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const options = { args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await require(playwright).chromium.launch(options);
});
after(() => browser?.close());

function installDemoFixture({ lang = "zh", theme = "light", largeFont = false } = {}) {
  localStorage.setItem("duomu.lang", lang);
  localStorage.setItem("duomu.theme", theme);
  if (largeFont) {
    document.documentElement.style.fontSize = "20px";
  }

  const now = Date.now();
  const extraWorkersCount = 12;
  const extraInboxCount = 12;
  const extraOutcomesCount = 12;
  const extraTimersCount = 14;
  const extraYesterdayCount = 16;

  const extraAgents = Array.from({ length: extraWorkersCount }, (_, i) => ({
    pane_id: `w99:p${i + 1}`,
    workspace_id: "w99",
    name: `fold-worker-${i + 1}`,
    kind: i % 2 === 0 ? "codex" : "claude",
    cwd: "/home/demo/code/app",
    status: "working",
    machine: "",
  }));
  const extraWorkers = Array.from({ length: extraWorkersCount }, (_, i) => ({
    name: `fold-worker-${i + 1}`,
    kind: i % 2 === 0 ? "codex" : "claude",
    status: "working",
    ended: false,
    pane_id: `w99:p${i + 1}`,
    workspace_id: "w99",
    cwd: "/home/demo/code/app",
    task: `演示任务 ${i + 1}：核对今日页长列表展开收起与视口锚点`,
    last_report: `步骤 ${i + 1} 正在校验长列表滚动与触控热区`,
    report_at: new Date(now - (i + 2) * 60_000).toISOString(),
    created_at: new Date(now - (i + 5) * 60_000).toISOString(),
  }));
  const extraSpawnEntries = extraWorkers.map((w, i) => ({
    id: `spawn-fold-${i + 1}`,
    role: "event",
    tone: "spawn",
    ref: w.name,
    text: `已派出 ${w.name}（codex）：${w.task}`,
    at: w.created_at,
  }));

  let activeStreams = [];
  let lastStatePayload = null;
  let lastSuperPayload = null;
  let extraPending = [];
  let removedWorkers = new Set();

  const patchState = (data) => {
    if (!data || !Array.isArray(data.agents)) return data;
    lastStatePayload = data;
    return {
      ...data,
      agents: [...data.agents, ...extraAgents.filter((a) => !removedWorkers.has(a.name))],
    };
  };
  const patchSuper = (data) => {
    if (!data || !Array.isArray(data.workers)) return data;
    lastSuperPayload = data;
    return {
      ...data,
      workers: [...data.workers, ...extraWorkers.filter((w) => !removedWorkers.has(w.name))],
      entries: [...(data.entries || []), ...extraSpawnEntries],
      pending: [...extraPending, ...(data.pending || [])],
    };
  };

  const origEmit = window.EventSource.prototype.emit;
  window.EventSource.prototype.emit = function (t, data) {
    if (!activeStreams.includes(this) && this.path === "/api/events") activeStreams.push(this);
    if (t === "state") data = patchState(data);
    else if (t === "super") data = patchSuper(data);
    return origEmit.call(this, t, data);
  };

  window.__testPushUpdate = ({ addPending = 0, removeWorker = "" } = {}) => {
    for (let i = 0; i < addPending; i++) {
      const id = `live-pending-${extraPending.length + 1}`;
      extraPending.push({
        id,
        at: new Date(Date.now() - 10_000).toISOString(),
        summary: `新增待确认事项 ${extraPending.length + 1}：核对刷新后页面位置是否保持稳定`,
        options: ["确认", "稍后"],
      });
    }
    if (removeWorker) removedWorkers.add(removeWorker);
    for (const s of activeStreams) {
      if (s.readyState !== 1) continue;
      if (lastStatePayload) origEmit.call(s, "state", patchState(lastStatePayload));
      if (lastSuperPayload) origEmit.call(s, "super", patchSuper(lastSuperPayload));
    }
  };

  const origFetch = window.fetch;
  window.fetch = async (input, init) => {
    const url = new URL(typeof input === "string" ? input : input.url, location.href);
    const res = await origFetch(input, init);
    if (url.pathname.endsWith("/api/state")) {
      const data = patchState(await res.clone().json());
      return new Response(JSON.stringify(data), { status: res.status, headers: { "Content-Type": "application/json" } });
    }
    if (url.pathname.endsWith("/api/super")) {
      const data = patchSuper(await res.clone().json());
      return new Response(JSON.stringify(data), { status: res.status, headers: { "Content-Type": "application/json" } });
    }
    if (url.pathname.endsWith("/api/inbox")) {
      const data = await res.clone().json();
      const convs = [...(data.convs || [])];
      for (let i = 0; i < extraInboxCount; i++) {
        convs.push({
          id: `larkx:fold-chat-${i + 1}`,
          ext: "larkx",
          kind: "group",
          chat: `fold-chat-${i + 1}`,
          name: `产品体验反馈群 ${i + 1}`,
          preview: `待确认的消息条目 #${i + 1}，用于验证展开和收起交互`,
          label: "飞书",
          unread: 2 + i,
          at_me: true,
          last_at: new Date(now - (i + 3) * 120_000).toISOString(),
        });
      }
      data.convs = convs;
      return new Response(JSON.stringify(data), { status: res.status, headers: { "Content-Type": "application/json" } });
    }
    if (url.pathname.endsWith("/api/super/memory") && url.searchParams.get("area") === "closed-tasks") {
      const data = await res.clone().json();
      const files = [...(data.files || [])];
      const base = new Date();
      base.setHours(9, 0, 0, 0);
      for (let i = 0; i < extraOutcomesCount; i++) {
        const at = new Date(base.getTime() + i * 15 * 60_000).toISOString();
        files.push({
          name: `closed-tasks/fold-outcome-${i + 1}.md`,
          closed_at: at,
          mod: at,
          detail: `结案摘要 #${i + 1}：完成检查并归档记录`,
          text: `# 今日结案事项 ${i + 1}\n结案摘要 #${i + 1}：完成检查并归档记录`,
        });
      }
      data.files = files;
      return new Response(JSON.stringify(data), { status: res.status, headers: { "Content-Type": "application/json" } });
    }
    if (url.pathname.endsWith("/api/super/timers")) {
      const data = await res.clone().json();
      const timers = [...(data.timers || [])];
      const tomorrow = new Date();
      tomorrow.setDate(tomorrow.getDate() + 1);
      tomorrow.setHours(8, 0, 0, 0);
      for (let i = 0; i < extraTimersCount; i++) {
        timers.push({
          id: `fold-timer-${i + 1}`,
          enabled: true,
          paused: false,
          title: `明日定时安排 ${i + 1}`,
          next_run: new Date(tomorrow.getTime() + i * 30 * 60_000).toISOString(),
        });
      }
      data.timers = timers;
      return new Response(JSON.stringify(data), { status: res.status, headers: { "Content-Type": "application/json" } });
    }
    if (url.pathname.endsWith("/api/wb/agenda")) {
      const mode = url.searchParams.get("mode");
      const from = Date.parse(url.searchParams.get("from") || "");
      const rows = [];
      const count = mode === "history" ? extraYesterdayCount : 12;
      for (let i = 0; i < count; i++) {
        rows.push({
          key: `${mode}-row-${i + 1}`,
          at: new Date(from + (9 * 60 + i * 25) * 60_000).toISOString(),
          title: mode === "history" ? `昨日已完成事项 ${i + 1}` : `明日已完成预演 ${i + 1}`,
          source: mode === "history" ? "任务已结案" : "定时 · 已触发",
          kind: "done",
          href: "#/collie",
        });
      }
      return new Response(JSON.stringify({ rows }), { status: 200, headers: { "Content-Type": "application/json" } });
    }
    return res;
  };
}

async function openToday(t, {
  width = 390,
  height = 844,
  isMobile = width <= 760 || height <= 500,
  hasTouch = isMobile,
  lang = "zh",
  theme = "light",
  largeFont = false,
  reducedMotion = "no-preference",
} = {}) {
  const context = await browser.newContext({
    viewport: { width, height },
    isMobile,
    hasTouch,
    locale: lang === "en" ? "en-US" : "zh-CN",
    serviceWorkers: "block",
    reducedMotion,
  });
  t.after(() => context.close());
  await context.route("**/*", (route) => {
    const url = new URL(route.request().url());
    if (url.origin !== ORIGIN) return route.abort();
    const file = path.join(demoDir, url.pathname === "/" ? "index.html" : url.pathname);
    if (!file.startsWith(demoDir) || !existsSync(file) || statSync(file).isDirectory()) {
      return route.fulfill({ status: 404, body: "" });
    }
    let body = readFileSync(file);
    if (url.pathname === "/") {
      const html = body.toString();
      const idx = html.lastIndexOf('-demo.js"></script>') + '-demo.js"></script>'.length;
      body = `${html.slice(0, idx)}<script>(${installDemoFixture})(${JSON.stringify({ lang, theme, largeFont })})</script>${html.slice(idx)}`;
    }
    return route.fulfill({ status: 200, contentType: TYPES[path.extname(file)] || "application/octet-stream", body });
  });
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", (err) => errors.push(err.message));
  t.after(() => assert.deepEqual(errors, []));
  await page.goto(`${ORIGIN}/#/wb`);
  await page.waitForSelector('#wb-today-activity [data-wb-more-toggle="activity"], #wb-today-activity [data-wb-agenda-panel="activity"]');
  await page.waitForTimeout(500);
  return page;
}

const panelToggle = (page, key) => page.locator(`[data-wb-more-toggle="${key}"]`);

test("phone 390px: expand grows downward without jump, sticky collapse works mid-scroll, collapse keeps toggle visible, and at most one bar sticks", async (t) => {
  const page = await openToday(t, { width: 390, height: 844, isMobile: true, hasTouch: true });

  for (const key of ["attention-1", "activity", "outcomes"]) {
    const btn = panelToggle(page, key);
    assert.equal(await btn.count(), 1, `${key}: expected [data-wb-more-toggle] button`);
    assert.equal(await btn.getAttribute("aria-expanded"), "false");
    assert.match(await btn.innerText(), /另有 \d+ 项/);

    // Position the collapsed toggle near the middle of the viewport
    const preExpand = await page.evaluate((k) => {
      const scroller = document.querySelector(".wb-agenda-scroll");
      const b = document.querySelector(`[data-wb-more-toggle="${k}"]`);
      b.scrollIntoView({ block: "center" });
      return { scrollTop: scroller.scrollTop, btnTop: b.getBoundingClientRect().top, btnHeight: b.getBoundingClientRect().height };
    }, key);
    assert.ok(preExpand.btnHeight >= 44, `${key}: mobile touch target height ${preExpand.btnHeight} must be >= 44px`);

    await btn.tap();
    await page.waitForTimeout(120);

    // Requirement 4: page does not jump when expanding
    const afterExpand = await page.evaluate((k) => {
      const scroller = document.querySelector(".wb-agenda-scroll");
      const panel = document.querySelector(`[data-wb-agenda-panel="${k}"]`);
      const b = document.querySelector(`[data-wb-more-toggle="${k}"]`);
      const list = panel.querySelector(".wb-today-more-rows");
      const items = [...panel.querySelectorAll("li.wb-today-item")];
      return {
        scrollTop: scroller.scrollTop,
        text: b.innerText.trim(),
        expanded: b.getAttribute("aria-expanded"),
        controls: b.getAttribute("aria-controls"),
        listId: list?.id || "",
        toggleAfterListInDOM: !!(list && (list.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING)),
        itemCount: items.length,
        firstItemTop: items[0]?.getBoundingClientRect().top ?? 0,
      };
    }, key);

    assert.ok(Math.abs(afterExpand.scrollTop - preExpand.scrollTop) <= 2, `${key}: expanding must not jump scrollTop (before=${preExpand.scrollTop}, after=${afterExpand.scrollTop})`);
    assert.equal(afterExpand.expanded, "true");
    assert.equal(afterExpand.text, "收起");
    assert.ok(afterExpand.controls && afterExpand.controls === afterExpand.listId, `${key}: aria-controls must match expanded list id`);
    assert.equal(afterExpand.toggleAfterListInDOM, true, `${key}: collapse toggle must be placed after expanded rows`);
    assert.ok(afterExpand.itemCount >= 10, `${key}: expected >=10 expanded items, got ${afterExpand.itemCount}`);

    // Requirement 2: scroll to middle of expanded group -> sticky collapse visible above bottom nav & tappable
    const midState = await page.evaluate((k) => {
      const scroller = document.querySelector(".wb-agenda-scroll");
      const panel = document.querySelector(`[data-wb-agenda-panel="${k}"]`);
      const items = [...panel.querySelectorAll("li.wb-today-item")];
      items[Math.floor(items.length / 2)].scrollIntoView({ block: "center" });
      return new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => {
        const sr = scroller.getBoundingClientRect();
        const tabbar = document.querySelector("#mob-tabbar")?.getBoundingClientRect();
        const b = document.querySelector(`[data-wb-more-toggle="${k}"]`);
        const br = b.getBoundingClientRect();
        const stuckCount = document.querySelectorAll(".is-stuck").length;
        const hit = document.elementFromPoint(br.left + br.width / 2, br.top + br.height / 2);
        resolve({
          scrollerBottom: sr.bottom,
          tabbarTop: tabbar?.top ?? sr.bottom,
          btnRect: { top: br.top, bottom: br.bottom, height: br.height },
          isStuck: b.classList.contains("is-stuck"),
          stuckCount,
          hitInsideBtn: !!(hit && b.contains(hit)),
        });
      })));
    }, key);

    assert.equal(midState.isStuck, true, `${key}: collapse button should stick to bottom at mid-scroll`);
    assert.equal(midState.stuckCount, 1, `${key}: at most one sticky bar should be stuck`);
    assert.ok(midState.btnRect.height >= 44, `${key}: sticky collapse button must keep >=44px touch height`);
    assert.ok(midState.btnRect.bottom <= midState.tabbarTop + 1, `${key}: sticky bar bottom (${midState.btnRect.bottom}) must stay above nav bar (${midState.tabbarTop})`);
    assert.ok(Math.abs(midState.btnRect.bottom - midState.scrollerBottom) <= 2, `${key}: sticky bar should rest flush at bottom of scroll viewport`);
    assert.equal(midState.hitInsideBtn, true, `${key}: sticky collapse button must be directly hittable`);

    // Scroll to the end of the group -> returns to normal flow position (not stuck)
    const endState = await page.evaluate((k) => {
      const panel = document.querySelector(`[data-wb-agenda-panel="${k}"]`);
      const items = [...panel.querySelectorAll("li.wb-today-item")];
      const b = document.querySelector(`[data-wb-more-toggle="${k}"]`);
      const last = items[items.length - 1];
      const scroller = document.querySelector(".wb-agenda-scroll");
      // Scroll far enough that the panel bottom is well inside the viewport
      scroller.scrollTop += panel.getBoundingClientRect().bottom - scroller.getBoundingClientRect().bottom + 80;
      return new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => {
        const br = b.getBoundingClientRect();
        const lr = last.getBoundingClientRect();
        resolve({
          isStuck: b.classList.contains("is-stuck"),
          belowLastItem: br.top >= lr.bottom - 2,
        });
      })));
    }, key);
    assert.equal(endState.isStuck, false, `${key}: reaching end of group should release sticky state`);
    assert.equal(endState.belowLastItem, true, `${key}: collapse row should sit directly after last item`);

    // Scroll back to mid-scroll and tap sticky collapse button -> Requirement 3: "另有 N 项" stays in view!
    await page.evaluate((k) => {
      const panel = document.querySelector(`[data-wb-agenda-panel="${k}"]`);
      const items = [...panel.querySelectorAll("li.wb-today-item")];
      items[Math.floor(items.length / 2)].scrollIntoView({ block: "center" });
    }, key);
    await page.waitForTimeout(80);
    await btn.tap();
    await page.waitForTimeout(120);

    const afterCollapse = await page.evaluate((k) => {
      const scroller = document.querySelector(".wb-agenda-scroll");
      const sr = scroller.getBoundingClientRect();
      const days = document.querySelector(".wb-agenda-mobile-days")?.getBoundingClientRect();
      const safeTop = days && days.height > 0 ? days.bottom : sr.top;
      const b = document.querySelector(`[data-wb-more-toggle="${k}"]`);
      const br = b.getBoundingClientRect();
      return {
        text: b.innerText.trim(),
        expanded: b.getAttribute("aria-expanded"),
        safeTop,
        scrollerBottom: sr.bottom,
        btnTop: br.top,
        btnBottom: br.bottom,
      };
    }, key);

    assert.equal(afterCollapse.expanded, "false");
    assert.match(afterCollapse.text, /另有 \d+ 项/);
    assert.ok(afterCollapse.btnTop >= afterCollapse.safeTop - 1, `${key}: collapsed toggle top (${afterCollapse.btnTop}) must stay below sticky day header (${afterCollapse.safeTop})`);
    assert.ok(afterCollapse.btnBottom <= afterCollapse.scrollerBottom + 1, `${key}: collapsed toggle bottom (${afterCollapse.btnBottom}) must stay inside scroll viewport (${afterCollapse.scrollerBottom})`);
  }

  // Scrolling completely past an expanded group hides its sticky collapse bar
  await panelToggle(page, "attention-1").tap();
  await page.waitForTimeout(100);
  await panelToggle(page, "activity").tap();
  await page.waitForTimeout(100);
  const pastState = await page.evaluate(() => {
    const scroller = document.querySelector(".wb-agenda-scroll");
    const outcomes = document.querySelector("#wb-today-outcomes");
    outcomes.scrollIntoView({ block: "start" });
    return new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => {
      const sr = scroller.getBoundingClientRect();
      const attBtn = document.querySelector('[data-wb-more-toggle="attention-1"]');
      const actBtn = document.querySelector('[data-wb-more-toggle="activity"]');
      resolve({
        attStuck: attBtn.classList.contains("is-stuck"),
        actStuck: actBtn.classList.contains("is-stuck"),
        attBottom: attBtn.getBoundingClientRect().bottom,
        actBottom: actBtn.getBoundingClientRect().bottom,
        scrollerTop: sr.top,
        totalStuck: document.querySelectorAll(".is-stuck").length,
      });
    })));
  });
  assert.equal(pastState.attStuck, false, "scrolling past attention-1 must release its sticky bar");
  assert.equal(pastState.actStuck, false, "scrolling past activity must release its sticky bar");
  assert.ok(pastState.attBottom <= pastState.scrollerTop + 1, "scrolled-past attention-1 collapse bar must not remain in viewport");
  assert.ok(pastState.totalStuck <= 1, "at most one sticky bar at a time");
});

test("Requirement 5: auto-refresh & item additions/removals preserve fold state and reading position", async (t) => {
  const page = await openToday(t, { width: 390, height: 844, isMobile: true, hasTouch: true });

  await panelToggle(page, "activity").tap();
  await page.waitForTimeout(120);

  // Scroll to item #6 inside expanded activity
  const anchorBefore = await page.evaluate(() => {
    const items = [...document.querySelectorAll('#wb-today-activity .wb-today-more-rows li.wb-today-item')];
    const target = items[5];
    target.scrollIntoView({ block: "center" });
    return {
      key: target.dataset.wbAnchorKey || target.innerText.trim(),
      top: target.getBoundingClientRect().top,
    };
  });

  // Trigger SSE update adding 2 pending items above activity AND removing worker #1 above item #6
  await page.evaluate(() => window.__testPushUpdate({ addPending: 2, removeWorker: "fold-worker-1" }));
  await page.waitForTimeout(200);

  const anchorAfter = await page.evaluate((expectedKey) => {
    const actBtn = document.querySelector('[data-wb-more-toggle="activity"]');
    const attBtn = document.querySelector('[data-wb-more-toggle="attention-1"]');
    const match = [...document.querySelectorAll("#wb-today-activity li.wb-today-item")]
      .find((el) => (el.dataset.wbAnchorKey || el.innerText.trim()) === expectedKey);
    return {
      activityExpanded: actBtn?.getAttribute("aria-expanded"),
      attention1Expanded: attBtn?.getAttribute("aria-expanded"),
      found: !!match,
      top: match?.getBoundingClientRect().top ?? -9999,
    };
  }, anchorBefore.key);

  assert.equal(anchorAfter.activityExpanded, "true", "expanded panel must remain expanded after SSE refresh");
  assert.equal(anchorAfter.attention1Expanded, "false", "collapsed panel must remain collapsed after SSE refresh");
  assert.equal(anchorAfter.found, true, "anchored item must remain present");
  assert.ok(Math.abs(anchorAfter.top - anchorBefore.top) <= 3, `reading position must stay stable across item changes above viewport (before=${anchorBefore.top}, after=${anchorAfter.top})`);
});

test("all other Today folds: upcoming (.wb-agenda-later) and Yesterday/Tomorrow completed timeline rows", async (t) => {
  const page = await openToday(t, { width: 390, height: 844, isMobile: true, hasTouch: true });

  // 1) Today's upcoming (.wb-agenda-later)
  const laterBtn = page.locator("[data-wb-agenda-later]");
  await laterBtn.scrollIntoViewIfNeeded();
  await page.evaluate(() => {
    window.__preLaterScrollTop = null;
    document.addEventListener("click", () => {
      window.__preLaterScrollTop = document.querySelector(".wb-agenda-scroll").scrollTop;
    }, { capture: true, once: true });
  });
  await laterBtn.tap();
  await page.waitForTimeout(120);

  const laterExpanded = await page.evaluate(() => {
    const scroller = document.querySelector(".wb-agenda-scroll");
    const btn = document.querySelector("[data-wb-agenda-later]");
    const list = document.querySelector("#wb-agenda-upcoming");
    return {
      preScrollTop: window.__preLaterScrollTop,
      scrollTop: scroller.scrollTop,
      text: btn.innerText.trim(),
      expanded: btn.getAttribute("aria-expanded"),
      afterList: !!(list && (list.compareDocumentPosition(btn) & Node.DOCUMENT_POSITION_FOLLOWING)),
      rows: list?.querySelectorAll(".wb-agenda-row").length ?? 0,
    };
  });
  assert.ok(Math.abs(laterExpanded.scrollTop - laterExpanded.preScrollTop) <= 2, `expanding upcoming must not jump page (before=${laterExpanded.preScrollTop}, after=${laterExpanded.scrollTop})`);
  assert.equal(laterExpanded.expanded, "true");
  assert.equal(laterExpanded.text, "收起");
  assert.equal(laterExpanded.afterList, true, "upcoming collapse button must sit after #wb-agenda-upcoming");
  assert.ok(laterExpanded.rows >= 12);

  // Mid-scroll sticky check on upcoming
  const laterMid = await page.evaluate(() => {
    const rows = [...document.querySelectorAll("#wb-agenda-upcoming .wb-agenda-row")];
    rows[Math.floor(rows.length / 2)].scrollIntoView({ block: "center" });
    return new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => {
      const btn = document.querySelector("[data-wb-agenda-later]");
      resolve({ isStuck: btn.classList.contains("is-stuck"), top: btn.getBoundingClientRect().top });
    })));
  });
  assert.equal(laterMid.isStuck, true, "upcoming collapse button should stick mid-scroll");
  await laterBtn.tap();
  await page.waitForTimeout(120);
  const laterCollapsed = await page.evaluate(() => {
    const scroller = document.querySelector(".wb-agenda-scroll");
    const sr = scroller.getBoundingClientRect();
    const days = document.querySelector(".wb-agenda-mobile-days")?.getBoundingClientRect();
    const safeTop = days && days.height > 0 ? days.bottom : sr.top;
    const btn = document.querySelector("[data-wb-agenda-later]");
    const br = btn.getBoundingClientRect();
    return { text: btn.innerText.trim(), top: br.top, bottom: br.bottom, safeTop, scrollerBottom: sr.bottom };
  });
  assert.match(laterCollapsed.text, /明天及以后 \d+ 项/);
  assert.ok(laterCollapsed.top >= laterCollapsed.safeTop - 1 && laterCollapsed.bottom <= laterCollapsed.scrollerBottom + 1, "collapsed upcoming toggle must stay visible in viewport");

  // 2) Yesterday (-1) completed timeline fold
  await page.locator('.wb-agenda-mobile-days [data-wb-agenda-day="-1"]').tap();
  await page.waitForSelector(".wb-agenda-fold[data-wb-agenda-done]");
  await page.waitForTimeout(150);
  await page.locator(".wb-agenda-fold[data-wb-agenda-done]").tap();
  await page.waitForTimeout(150);

  const yestExpanded = await page.evaluate(() => {
    const bottomBtn = document.querySelector('.wb-agenda-fold[data-wb-agenda-done="bottom"]');
    const rows = [...document.querySelectorAll(".wb-agenda-timeline .wb-agenda-row:not(.wb-agenda-fold)")];
    if (rows.length > 4) rows[Math.floor(rows.length / 2)].scrollIntoView({ block: "center" });
    return new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => {
      const lastRow = rows[rows.length - 1];
      resolve({
        hasBottomBtn: !!bottomBtn,
        text: bottomBtn?.innerText.trim() || "",
        afterLastRow: !!(bottomBtn && lastRow && (lastRow.compareDocumentPosition(bottomBtn) & Node.DOCUMENT_POSITION_FOLLOWING)),
        isStuck: !!bottomBtn?.classList.contains("is-stuck"),
        rowCount: rows.length,
      });
    })));
  });
  assert.equal(yestExpanded.hasBottomBtn, true, "Yesterday expanded timeline must render bottom collapse row");
  assert.equal(yestExpanded.text, "收起");
  assert.equal(yestExpanded.afterLastRow, true, "Yesterday collapse row must be after expanded completed rows");
  assert.equal(yestExpanded.isStuck, true, "Yesterday collapse row should stick mid-scroll when timeline exceeds viewport");

  await page.locator('.wb-agenda-fold[data-wb-agenda-done="bottom"]').tap();
  await page.waitForTimeout(150);
  const yestCollapsed = await page.evaluate(() => {
    const sr = document.querySelector(".wb-agenda-scroll").getBoundingClientRect();
    const days = document.querySelector(".wb-agenda-mobile-days")?.getBoundingClientRect();
    const safeTop = days && days.height > 0 ? days.bottom : sr.top;
    const fold = document.querySelector(".wb-agenda-fold[data-wb-agenda-done]");
    const br = fold.getBoundingClientRect();
    return { text: fold.innerText.trim(), top: br.top, bottom: br.bottom, safeTop, scrollerBottom: sr.bottom };
  });
  assert.match(yestCollapsed.text, /已完成 \d+ 条/);
  assert.ok(yestCollapsed.top >= yestCollapsed.safeTop - 1 && yestCollapsed.bottom <= yestCollapsed.scrollerBottom + 1, "Yesterday collapsed fold row must stay in viewport");

  // 3) Tomorrow (+1) completed timeline fold
  await page.locator('.wb-agenda-mobile-days [data-wb-agenda-day="1"]').tap();
  await page.waitForSelector(".wb-agenda-fold[data-wb-agenda-done]");
  await page.waitForTimeout(150);
  await page.locator(".wb-agenda-fold[data-wb-agenda-done]").tap();
  await page.waitForTimeout(150);
  const tomExpanded = await page.evaluate(() => {
    const bottomBtn = document.querySelector('.wb-agenda-fold[data-wb-agenda-done="bottom"]');
    const rows = [...document.querySelectorAll(".wb-agenda-timeline .wb-agenda-row:not(.wb-agenda-fold)")];
    const lastRow = rows[rows.length - 1];
    return {
      hasBottomBtn: !!bottomBtn,
      text: bottomBtn?.innerText.trim() || "",
      afterLastRow: !!(bottomBtn && lastRow && (lastRow.compareDocumentPosition(bottomBtn) & Node.DOCUMENT_POSITION_FOLLOWING)),
    };
  });
  assert.equal(tomExpanded.hasBottomBtn, true, "Tomorrow expanded timeline must render bottom collapse row");
  assert.equal(tomExpanded.text, "收起");
  assert.equal(tomExpanded.afterLastRow, true);
});

test("desktop (1440px), unfolded foldable (768px), and short phone landscape (844x390)", async (t) => {
  // Desktop 1440x900: button stays compact (not 44px), collapse at end, at most 1 stuck across 2 columns
  const desktop = await openToday(t, { width: 1440, height: 900, isMobile: false, hasTouch: false });
  const deskBtnH = await panelToggle(desktop, "activity").evaluate((el) => el.getBoundingClientRect().height);
  assert.ok(deskBtnH <= 38, `desktop toggle button must keep compact height (got ${deskBtnH}px, not 44px)`);
  await panelToggle(desktop, "activity").click();
  await panelToggle(desktop, "outcomes").click();
  await desktop.waitForTimeout(120);
  const deskTwoCol = await desktop.evaluate(() => {
    const items = [...document.querySelectorAll("#wb-today-activity .wb-today-more-rows li.wb-today-item")];
    items[Math.floor(items.length / 2)].scrollIntoView({ block: "center" });
    return new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve({
      stuckCount: document.querySelectorAll(".is-stuck").length,
      actText: document.querySelector('[data-wb-more-toggle="activity"]').innerText.trim(),
      outText: document.querySelector('[data-wb-more-toggle="outcomes"]').innerText.trim(),
    }))));
  });
  assert.equal(deskTwoCol.actText, "收起");
  assert.equal(deskTwoCol.outText, "收起");
  assert.ok(deskTwoCol.stuckCount <= 1, `2-column desktop must stick at most 1 row, got ${deskTwoCol.stuckCount}`);

  // Unfolded foldable 768x820
  const foldable = await openToday(t, { width: 768, height: 820, isMobile: false, hasTouch: true });
  await panelToggle(foldable, "activity").tap();
  await foldable.waitForTimeout(120);
  const foldAtEnd = await foldable.evaluate(() => {
    const b = document.querySelector('[data-wb-more-toggle="activity"]');
    const l = document.querySelector("#wb-today-more-activity");
    return !!(l && (l.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING)) && b.innerText.trim() === "收起";
  });
  assert.equal(foldAtEnd, true, "unfolded foldable puts collapse row at end");

  // Short phone landscape 844x390: collapse at end, NEVER sticks
  const landscape = await openToday(t, { width: 844, height: 390, isMobile: true, hasTouch: true });
  await panelToggle(landscape, "activity").tap();
  await landscape.waitForTimeout(120);
  const landState = await landscape.evaluate(() => {
    const items = [...document.querySelectorAll("#wb-today-activity .wb-today-more-rows li.wb-today-item")];
    items[Math.floor(items.length / 2)].scrollIntoView({ block: "center" });
    return new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => {
      const b = document.querySelector('[data-wb-more-toggle="activity"]');
      const l = document.querySelector("#wb-today-more-activity");
      resolve({
        afterList: !!(l && (l.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING)),
        isSticky: b.classList.contains("is-sticky"),
        isStuck: b.classList.contains("is-stuck"),
        position: getComputedStyle(b).position,
      });
    })));
  });
  assert.equal(landState.afterList, true, "landscape puts collapse row at end");
  assert.equal(landState.isSticky, false, "short landscape must NOT enable sticky collapse");
  assert.equal(landState.isStuck, false, "short landscape must NOT stick collapse");
  assert.notEqual(landState.position, "sticky", "short landscape computed position must not be sticky");
});

test("keyboard, screen-reader attrs, English i18n, dark theme, large font, and reduced motion", async (t) => {
  const page = await openToday(t, {
    width: 390,
    height: 844,
    isMobile: true,
    hasTouch: true,
    lang: "en",
    theme: "dark",
    largeFont: true,
    reducedMotion: "reduce",
  });

  const btn = panelToggle(page, "activity");
  assert.match(await btn.innerText(), /\d+ more/);
  await btn.focus();
  await page.keyboard.press("Enter");
  await page.waitForTimeout(120);

  const enExpanded = await page.evaluate(() => {
    const scroller = document.querySelector(".wb-agenda-scroll");
    const items = [...document.querySelectorAll("#wb-today-activity .wb-today-more-rows li.wb-today-item")];
    items[Math.floor(items.length / 2)].scrollIntoView({ block: "center" });
    return new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => {
      const b = document.querySelector('[data-wb-more-toggle="activity"]');
      const svg = b.querySelector("svg");
      const bg = getComputedStyle(b).backgroundColor;
      const dur = getComputedStyle(svg).transitionDuration;
      resolve({
        text: b.innerText.trim(),
        ariaExpanded: b.getAttribute("aria-expanded"),
        focused: document.activeElement === b,
        bg,
        dur,
        overflowX: scroller.scrollWidth > scroller.clientWidth + 1,
        isStuck: b.classList.contains("is-stuck"),
      });
    })));
  });

  assert.equal(enExpanded.text, "Show less");
  assert.equal(enExpanded.ariaExpanded, "true");
  assert.equal(enExpanded.focused, true, "keyboard expand should retain focus on toggle button");
  assert.equal(enExpanded.isStuck, true, "dark + large font should still stick cleanly mid-scroll");
  assert.notEqual(enExpanded.bg, "rgba(0, 0, 0, 0)", "stuck dark-mode toggle must have solid theme background");
  assert.equal(enExpanded.dur, "0s", "reduced motion must disable chevron transition");
  assert.equal(enExpanded.overflowX, false, "large font must not cause horizontal overflow");

  await page.keyboard.press("Space");
  await page.waitForTimeout(120);
  const enCollapsed = await page.evaluate(() => {
    const b = document.querySelector('[data-wb-more-toggle="activity"]');
    return {
      text: b.innerText.trim(),
      ariaExpanded: b.getAttribute("aria-expanded"),
      focused: document.activeElement === b,
    };
  });
  assert.match(enCollapsed.text, /\d+ more/);
  assert.equal(enCollapsed.ariaExpanded, "false");
  assert.equal(enCollapsed.focused, true, "keyboard collapse should retain focus on toggle button");
});
