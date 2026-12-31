// Today (#/wb): expanded list groups place the collapse row at the end, keep it
// reachable above the bottom navigation bar while scrolling long groups (at most
// one stuck at a time, never in short landscape), keep viewport anchored on
// expand/collapse/SSE refresh, and cover all Today/Yesterday/Tomorrow folds.
import assert from "node:assert/strict";
import { existsSync, readFileSync, statSync } from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import { after, before, test } from "node:test";
import { demoDir, startAtNoon } from "./activity-log-browser-harness.mjs";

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
  let customInboxConvs = null;
  let wbLoadFn = null;

  const patchMount = () => {
    if (!window.duomuWorkbench || window.duomuWorkbench.__testPatched) return;
    const origMount = window.duomuWorkbench.mount;
    window.duomuWorkbench.mount = function (opts) {
      if (typeof opts?.load === "function") wbLoadFn = opts.load;
      return origMount.call(this, opts);
    };
    window.duomuWorkbench.__testPatched = true;
  };
  document.addEventListener("DOMContentLoaded", patchMount);
  const origDefineProp = Object.defineProperty;
  let wbVal = window.duomuWorkbench;
  if (wbVal) {
    patchMount();
  } else {
    origDefineProp(window, "duomuWorkbench", {
      configurable: true,
      get() { return wbVal; },
      set(v) { wbVal = v; patchMount(); },
    });
  }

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

  window.__testMutateInbox = async (op) => {
    if (!customInboxConvs) throw new Error("inbox not loaded yet");
    const ts = Date.now();
    const sortByLastAt = () => {
      customInboxConvs.sort((a, b) => (Date.parse(b.last_at || 0) || 0) - (Date.parse(a.last_at || 0) || 0));
    };
    if (op.kind === "promoteToTop") {
      const c = customInboxConvs.find((x) => x.id === op.id);
      if (!c) throw new Error(`conv not found: ${op.id}`);
      c.last_at = new Date(ts + 60_000).toISOString();
      c.preview = `刚收到一条新消息（重排至顶部） ${ts}`;
      c.unread = (c.unread || 0) + 1;
      sortByLastAt();
    } else if (op.kind === "insertAt") {
      const ref = customInboxConvs[op.index];
      const prev = customInboxConvs[Math.max(0, op.index - 1)];
      const refMs = ref ? Date.parse(ref.last_at) : ts - 600_000;
      const prevMs = prev ? Date.parse(prev.last_at) : refMs + 60_000;
      const midMs = Math.round((refMs + prevMs) / 2);
      const id = op.id || `larkx:inserted-${ts}`;
      customInboxConvs.splice(op.index, 0, {
        id,
        ext: "larkx",
        kind: "group",
        chat: id.split(":")[1] || `inserted-${ts}`,
        name: op.name || `新插入会话 ${ts}`,
        preview: "中间插入一条新消息，校验正在看的行不跳动",
        label: "飞书",
        unread: 1,
        at_me: true,
        last_at: new Date(midMs).toISOString(),
      });
    } else if (op.kind === "deleteId") {
      customInboxConvs = customInboxConvs.filter((x) => x.id !== op.id);
    } else if (op.kind === "reorderMulti") {
      const [idA, idB, idC] = op.ids;
      const a = customInboxConvs.find((x) => x.id === idA);
      const b = customInboxConvs.find((x) => x.id === idB);
      const c = customInboxConvs.find((x) => x.id === idC);
      if (!a || !b || !c) throw new Error("reorderMulti ids missing");
      a.last_at = new Date(ts + 120_000).toISOString();
      a.preview = `多条重排 A 置顶 ${ts}`;
      b.last_at = new Date(ts - 90 * 60_000).toISOString();
      b.preview = `多条重排 B 沉底 ${ts}`;
      c.last_at = new Date(ts + 90_000).toISOString();
      c.preview = `多条重排 C 置顶 ${ts}`;
      sortByLastAt();
    }
    if (!wbLoadFn) throw new Error("wbLoadFn not captured");
    await wbLoadFn("inbox");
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
      if (!customInboxConvs) {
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
        customInboxConvs = convs;
      }
      data.convs = customInboxConvs.map((c) => ({ ...c }));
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
          href: "#/duomu",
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
  await startAtNoon(context);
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
  // Hide the demo-only floating badge (which does not exist in production web/
  // and overlaps bottom-right controls at 390px, matching other demo browser tests).
  await page.addStyleTag({ content: ".demo-badge { display: none !important; }" });
  // Wait for all async Today cards (attention/inbox, activity, outcomes/closed-tasks,
  // timers/upcoming) to render and settle instead of a fixed sleep.
  await page.waitForFunction(() => {
    const scroller = document.querySelector(".wb-agenda-scroll");
    if (!scroller) return false;
    return !!(
      document.querySelector('[data-wb-more-toggle="attention-1"]')
      && document.querySelector('[data-wb-more-toggle="activity"]')
      && document.querySelector('[data-wb-more-toggle="outcomes"]')
      && document.querySelector("[data-wb-agenda-later]")
    );
  });
  await page.waitForFunction(() => new Promise((resolve) => {
    const scroller = document.querySelector(".wb-agenda-scroll");
    let prev = -1, stable = 0;
    const tick = () => {
      const h = scroller?.scrollHeight || 0;
      if (h > 0 && h === prev) {
        if (++stable >= 2) { resolve(true); return; }
      } else {
        prev = h;
        stable = 0;
      }
      requestAnimationFrame(tick);
    };
    requestAnimationFrame(tick);
  }));
  return page;
}

const waitFrames = (page, count = 2) => page.evaluate((n) => new Promise((resolve) => {
  const step = (left) => (left <= 0 ? resolve() : requestAnimationFrame(() => step(left - 1)));
  step(n);
}), count);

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
    await page.waitForSelector(`[data-wb-more-toggle="${key}"][aria-expanded="true"]`);
    await waitFrames(page);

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
    await waitFrames(page);
    await btn.tap();
    await page.waitForSelector(`[data-wb-more-toggle="${key}"][aria-expanded="false"]`);
    await waitFrames(page);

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
  await page.waitForSelector('[data-wb-more-toggle="attention-1"][aria-expanded="true"]');
  await panelToggle(page, "activity").tap();
  await page.waitForSelector('[data-wb-more-toggle="activity"][aria-expanded="true"]');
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
  await page.waitForSelector('[data-wb-more-toggle="activity"][aria-expanded="true"]');
  await waitFrames(page);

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
  await page.waitForFunction(() => {
    const hasPending = document.body.innerText.includes("新增待确认事项");
    const removedGone = !document.querySelector('#wb-today-activity [data-wb-anchor-key*="fold-worker-1"]');
    return hasPending && removedGone;
  });
  await waitFrames(page);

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
  await waitFrames(page);
  await page.evaluate(() => {
    window.__preLaterScrollTop = null;
    document.addEventListener("click", () => {
      window.__preLaterScrollTop = document.querySelector(".wb-agenda-scroll").scrollTop;
    }, { capture: true, once: true });
  });
  await laterBtn.tap();
  await page.waitForSelector('[data-wb-agenda-later][aria-expanded="true"]');
  await waitFrames(page);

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
  await page.waitForSelector('[data-wb-agenda-later][aria-expanded="false"]');
  await waitFrames(page);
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
  await page.waitForFunction(() => {
    const active = document.querySelector('.wb-agenda-mobile-days [data-wb-agenda-day="-1"]')?.getAttribute("aria-pressed") === "true";
    const fold = document.querySelector(".wb-agenda-fold[data-wb-agenda-done]");
    const count = Number(fold?.innerText.match(/已完成 (\d+) 条/)?.[1] || 0);
    return active && count >= 16;
  });
  await waitFrames(page);
  await page.locator(".wb-agenda-fold[data-wb-agenda-done]").tap();
  await page.waitForSelector('.wb-agenda-fold[data-wb-agenda-done="bottom"]');
  await waitFrames(page);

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
  await page.waitForFunction(() => !document.querySelector('.wb-agenda-fold[data-wb-agenda-done="bottom"]') && !!document.querySelector(".wb-agenda-fold[data-wb-agenda-done]"));
  await waitFrames(page);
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
  await page.waitForFunction(() => {
    const active = document.querySelector('.wb-agenda-mobile-days [data-wb-agenda-day="1"]')?.getAttribute("aria-pressed") === "true";
    const fold = document.querySelector(".wb-agenda-fold[data-wb-agenda-done]");
    const count = Number(fold?.innerText.match(/已完成 (\d+) 条/)?.[1] || 0);
    return active && count >= 12;
  });
  await waitFrames(page);
  await page.locator(".wb-agenda-fold[data-wb-agenda-done]").tap();
  await page.waitForSelector('.wb-agenda-fold[data-wb-agenda-done="bottom"]');
  await waitFrames(page);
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
  await desktop.waitForSelector('[data-wb-more-toggle="activity"][aria-expanded="true"]');
  await panelToggle(desktop, "outcomes").click();
  await desktop.waitForSelector('[data-wb-more-toggle="outcomes"][aria-expanded="true"]');
  await waitFrames(desktop);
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
  assert.equal(deskTwoCol.stuckCount, 2, `2-column desktop must stick both side-by-side columns independently, got ${deskTwoCol.stuckCount}`);

  // Unfolded foldable 768x820
  const foldable = await openToday(t, { width: 768, height: 820, isMobile: false, hasTouch: true });
  await panelToggle(foldable, "activity").tap();
  await foldable.waitForSelector('[data-wb-more-toggle="activity"][aria-expanded="true"]');
  await waitFrames(foldable);
  const foldAtEnd = await foldable.evaluate(() => {
    const b = document.querySelector('[data-wb-more-toggle="activity"]');
    const l = document.querySelector("#wb-today-more-activity");
    return !!(l && (l.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING)) && b.innerText.trim() === "收起";
  });
  assert.equal(foldAtEnd, true, "unfolded foldable puts collapse row at end");

  // Short phone landscape 844x390: collapse at end, NEVER sticks
  const landscape = await openToday(t, { width: 844, height: 390, isMobile: true, hasTouch: true });
  await panelToggle(landscape, "activity").tap();
  await landscape.waitForSelector('[data-wb-more-toggle="activity"][aria-expanded="true"]');
  await waitFrames(landscape);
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
  await page.waitForSelector('[data-wb-more-toggle="activity"][aria-expanded="true"]');
  await waitFrames(page);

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
  await page.waitForSelector('[data-wb-more-toggle="activity"][aria-expanded="false"]');
  await waitFrames(page);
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

test("P1 reorder regression: top item promoted, middle insert, delete, and multi-item reorder keep reading rows steady", async (t) => {
  const page = await openToday(t, { width: 390, height: 844, isMobile: true, hasTouch: true });

  await panelToggle(page, "attention-1").tap();
  await page.waitForSelector('[data-wb-more-toggle="attention-1"][aria-expanded="true"]');
  await waitFrames(page);

  // Scroll down inside expanded 消息 (attention-1) so only attention-1 rows are at the top of viewport
  await page.evaluate(() => {
    const items = [...document.querySelectorAll('#wb-today-more-attention-1 li.wb-today-item')];
    items[6].scrollIntoView({ block: "start" });
    const scroller = document.querySelector(".wb-agenda-scroll");
    // Ensure sticky day bar doesn't hide item[6], and no attention-0 row is visible above
    scroller.scrollTop += 10;
  });
  await waitFrames(page);

  const visibleInboxRows = () => page.evaluate(() => {
    const scroller = document.querySelector(".wb-agenda-scroll");
    const sr = scroller.getBoundingClientRect();
    const days = document.querySelector(".wb-agenda-mobile-days")?.getBoundingClientRect();
    const effTop = days && days.height > 0 && days.top <= sr.top + 2 ? days.bottom : sr.top;
    const rows = [...document.querySelectorAll('#wb-today-attention li.wb-today-item[data-wb-anchor-key^="item:attention-1:"]')];
    const vis = [];
    for (let idx = 0; idx < rows.length; idx++) {
      const r = rows[idx].getBoundingClientRect();
      if (r.bottom > effTop + 1 && r.top < sr.bottom - 1) {
        const key = rows[idx].dataset.wbAnchorKey;
        vis.push({ idx, key, id: key.replace(/^item:attention-1:/, ""), top: r.top, bottom: r.bottom });
      }
    }
    return { scrollTop: scroller.scrollTop, vis };
  });

  // 1) Top visible conversation receives a new message and sorts to the very top of 消息
  const beforePromote = await visibleInboxRows();
  assert.ok(beforePromote.vis.length >= 5, `expected at least 5 visible inbox rows, got ${beforePromote.vis.length}`);
  const topVisibleId = beforePromote.vis[0].id;
  const readingRows1 = beforePromote.vis.slice(1, 5);
  await page.evaluate((id) => window.__testMutateInbox({ kind: "promoteToTop", id }), topVisibleId);
  await waitFrames(page);
  const afterPromote = await page.evaluate((keys) => {
    const map = {};
    for (const k of keys) {
      const el = document.querySelector(`[data-wb-anchor-key="${CSS.escape(k)}"]`);
      map[k] = el ? el.getBoundingClientRect().top : null;
    }
    return map;
  }, readingRows1.map((r) => r.key));
  for (const r of readingRows1) {
    assert.ok(afterPromote[r.key] !== null, `reading row ${r.key} must remain rendered`);
    assert.ok(
      Math.abs(afterPromote[r.key] - r.top) <= 3,
      `promoting top visible row must not jump reading row ${r.key} (before=${r.top}, after=${afterPromote[r.key]})`,
    );
  }

  // 2) Insert a new item in the middle of the list above the currently visible reading rows
  const beforeInsert = await visibleInboxRows();
  const insertIndex = Math.max(1, beforeInsert.vis[0].idx - 1);
  const readingRows2 = beforeInsert.vis.slice(1, 5);
  await page.evaluate((index) => window.__testMutateInbox({ kind: "insertAt", index, id: "larkx:mid-insert-1", name: "中间插入测试群" }), insertIndex);
  await waitFrames(page);
  const afterInsert = await page.evaluate((keys) => {
    const map = {};
    for (const k of keys) {
      const el = document.querySelector(`[data-wb-anchor-key="${CSS.escape(k)}"]`);
      map[k] = el ? el.getBoundingClientRect().top : null;
    }
    return map;
  }, readingRows2.map((r) => r.key));
  for (const r of readingRows2) {
    assert.ok(
      Math.abs(afterInsert[r.key] - r.top) <= 3,
      `inserting above reading rows must keep ${r.key} steady (before=${r.top}, after=${afterInsert[r.key]})`,
    );
  }

  // 3) Delete one item (the top visible row)
  const beforeDelete = await visibleInboxRows();
  const deleteId = beforeDelete.vis[0].id;
  const readingRows3 = beforeDelete.vis.slice(1, 5);
  await page.evaluate((id) => window.__testMutateInbox({ kind: "deleteId", id }), deleteId);
  await waitFrames(page);
  const afterDelete = await page.evaluate((keys) => {
    const map = {};
    for (const k of keys) {
      const el = document.querySelector(`[data-wb-anchor-key="${CSS.escape(k)}"]`);
      map[k] = el ? el.getBoundingClientRect().top : null;
    }
    return map;
  }, readingRows3.map((r) => r.key));
  for (const r of readingRows3) {
    assert.ok(
      Math.abs(afterDelete[r.key] - r.top) <= 3,
      `deleting top visible row must keep remaining reading row ${r.key} steady (before=${r.top}, after=${afterDelete[r.key]})`,
    );
  }

  // 4) Multiple items change positions simultaneously (3 moved while remaining reading rows stay put)
  const beforeMulti = await visibleInboxRows();
  assert.ok(beforeMulti.vis.length >= 6, `expected at least 6 visible rows for multi-reorder, got ${beforeMulti.vis.length}`);
  const movedIds = [beforeMulti.vis[0].id, beforeMulti.vis[1].id, beforeMulti.vis[beforeMulti.vis.length - 1].id];
  const steadyRows = beforeMulti.vis.slice(2, beforeMulti.vis.length - 1);
  await page.evaluate((ids) => window.__testMutateInbox({ kind: "reorderMulti", ids }), movedIds);
  await waitFrames(page);
  const afterMulti = await page.evaluate((keys) => {
    const map = {};
    for (const k of keys) {
      const el = document.querySelector(`[data-wb-anchor-key="${CSS.escape(k)}"]`);
      map[k] = el ? el.getBoundingClientRect().top : null;
    }
    return map;
  }, steadyRows.map((r) => r.key));
  for (const r of steadyRows) {
    assert.ok(
      Math.abs(afterMulti[r.key] - r.top) <= 3,
      `multi-item reorder must keep unmoved reading row ${r.key} steady (before=${r.top}, after=${afterMulti[r.key]})`,
    );
  }
});

test("P2 viewport height drop <= 500 and recovery restores sticky collapse immediately without scrolling", async (t) => {
  const page = await openToday(t, { width: 390, height: 844, isMobile: true, hasTouch: true });

  await panelToggle(page, "activity").tap();
  await page.waitForSelector('[data-wb-more-toggle="activity"][aria-expanded="true"]');
  await waitFrames(page);

  // Scroll into middle of expanded activity so collapse bar sticks
  const stuckInitial = await page.evaluate(() => {
    const items = [...document.querySelectorAll('#wb-today-activity .wb-today-more-rows li.wb-today-item')];
    items[Math.floor(items.length / 2)].scrollIntoView({ block: "center" });
    return new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => {
      const btn = document.querySelector('[data-wb-more-toggle="activity"]');
      resolve({ isSticky: btn.classList.contains("is-sticky"), isStuck: btn.classList.contains("is-stuck") });
    })));
  });
  assert.equal(stuckInitial.isSticky, true);
  assert.equal(stuckInitial.isStuck, true);

  // 1) Viewport height shrinks below 500 (e.g. keyboard open / split resize)
  await page.setViewportSize({ width: 390, height: 420 });
  await page.waitForFunction(() => {
    const btn = document.querySelector('[data-wb-more-toggle="activity"]');
    return !!btn && !btn.classList.contains("is-sticky") && !btn.classList.contains("is-stuck");
  });
  const stuckShort = await page.evaluate(() => {
    const btn = document.querySelector('[data-wb-more-toggle="activity"]');
    return { isSticky: btn.classList.contains("is-sticky"), isStuck: btn.classList.contains("is-stuck") };
  });
  assert.equal(stuckShort.isSticky, false, "sticky must disable when height drops <= 500");
  assert.equal(stuckShort.isStuck, false, "stuck must clear when height drops <= 500");

  // 2) Viewport height recovers > 500 WITHOUT any scroll event — sticky must return immediately
  await page.setViewportSize({ width: 390, height: 844 });
  await page.waitForFunction(() => {
    const btn = document.querySelector('[data-wb-more-toggle="activity"]');
    return !!btn && btn.classList.contains("is-sticky") && btn.classList.contains("is-stuck");
  }, null, { timeout: 5000 });
  await waitFrames(page);
  const stuckRecovered = await page.evaluate(() => {
    const btn = document.querySelector('[data-wb-more-toggle="activity"]');
    const scroller = document.querySelector(".wb-agenda-scroll");
    const sr = scroller.getBoundingClientRect();
    const br = btn.getBoundingClientRect();
    return {
      isSticky: btn.classList.contains("is-sticky"),
      isStuck: btn.classList.contains("is-stuck"),
      btnBottom: br.bottom,
      scrollerBottom: sr.bottom,
    };
  });
  assert.equal(stuckRecovered.isSticky, true, "sticky must restore immediately after height recovers > 500 without scrolling");
  assert.equal(stuckRecovered.isStuck, true, "stuck collapse bar must reappear immediately without scrolling");
  assert.ok(Math.abs(stuckRecovered.btnBottom - stuckRecovered.scrollerBottom) <= 4, "restored sticky bar must sit at bottom of scroll viewport");
});

test("Desktop 1440px 2-column side-by-side: activity and outcomes stick and collapse independently", async (t) => {
  const page = await openToday(t, { width: 1440, height: 900, isMobile: false, hasTouch: false });

  // Expand both side-by-side cards ("我正在做的" on left, "今天做了什么" on right)
  await panelToggle(page, "activity").click();
  await page.waitForSelector('[data-wb-more-toggle="activity"][aria-expanded="true"]');
  await panelToggle(page, "outcomes").click();
  await page.waitForSelector('[data-wb-more-toggle="outcomes"][aria-expanded="true"]');
  await waitFrames(page);

  // Scroll to middle where both columns span across the bottom of the scroll viewport
  const mid = await page.evaluate(() => {
    const scroller = document.querySelector(".wb-agenda-scroll");
    const act = document.querySelector("#wb-today-activity");
    const out = document.querySelector("#wb-today-outcomes");
    scroller.scrollTop = Math.max(0, Math.min(act.offsetTop, out.offsetTop) + 260);
    return new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => {
      const sr = scroller.getBoundingClientRect();
      const actBtn = document.querySelector('[data-wb-more-toggle="activity"]');
      const outBtn = document.querySelector('[data-wb-more-toggle="outcomes"]');
      const ar = actBtn.getBoundingClientRect();
      const or = outBtn.getBoundingClientRect();
      resolve({
        sideBySide: ar.right <= or.left - 8,
        scrollerBottom: sr.bottom,
        act: { sticky: actBtn.classList.contains("is-sticky"), stuck: actBtn.classList.contains("is-stuck"), bottom: ar.bottom, text: actBtn.innerText.trim() },
        out: { sticky: outBtn.classList.contains("is-sticky"), stuck: outBtn.classList.contains("is-stuck"), bottom: or.bottom, text: outBtn.innerText.trim() },
      });
    })));
  });

  assert.equal(mid.sideBySide, true, "activity and outcomes must be side-by-side columns at 1440px");
  assert.equal(mid.act.sticky, true, "left column collapse bar must be sticky");
  assert.equal(mid.act.stuck, true, "left column collapse bar must stick while mid-scroll");
  assert.equal(mid.out.sticky, true, "right column collapse bar must be sticky");
  assert.equal(mid.out.stuck, true, "right column collapse bar must stick simultaneously with left column");
  assert.ok(Math.abs(mid.act.bottom - mid.scrollerBottom) <= 4, `left bar must align to scroller bottom (${mid.act.bottom} vs ${mid.scrollerBottom})`);
  assert.ok(Math.abs(mid.out.bottom - mid.scrollerBottom) <= 4, `right bar must align to scroller bottom (${mid.out.bottom} vs ${mid.scrollerBottom})`);

  // Collapse left column -> left toggle stays in viewport, right column stays expanded
  await panelToggle(page, "activity").click();
  await page.waitForSelector('[data-wb-more-toggle="activity"][aria-expanded="false"]');
  await waitFrames(page);
  const afterLeft = await page.evaluate(() => {
    const sr = document.querySelector(".wb-agenda-scroll").getBoundingClientRect();
    const actBtn = document.querySelector('[data-wb-more-toggle="activity"]');
    const outBtn = document.querySelector('[data-wb-more-toggle="outcomes"]');
    const ar = actBtn.getBoundingClientRect();
    return {
      actVisible: ar.top >= sr.top - 1 && ar.bottom <= sr.bottom + 1,
      actText: actBtn.innerText.trim(),
      outExpanded: outBtn.getAttribute("aria-expanded"),
    };
  });
  assert.equal(afterLeft.actVisible, true, "collapsed left toggle must remain visible in viewport");
  assert.match(afterLeft.actText, /另有 \d+ 项/);
  assert.equal(afterLeft.outExpanded, "true", "collapsing left column must not collapse right column");

  // Scroll back into middle of right column and collapse it too
  await page.evaluate(() => {
    const items = [...document.querySelectorAll('#wb-today-outcomes .wb-today-more-rows li.wb-today-item')];
    items[Math.floor(items.length / 2)].scrollIntoView({ block: "center" });
  });
  await waitFrames(page);
  await panelToggle(page, "outcomes").click();
  await page.waitForSelector('[data-wb-more-toggle="outcomes"][aria-expanded="false"]');
  await waitFrames(page);
  const afterRight = await page.evaluate(() => {
    const sr = document.querySelector(".wb-agenda-scroll").getBoundingClientRect();
    const outBtn = document.querySelector('[data-wb-more-toggle="outcomes"]');
    const or = outBtn.getBoundingClientRect();
    return {
      outVisible: or.top >= sr.top - 1 && or.bottom <= sr.bottom + 1,
      outText: outBtn.innerText.trim(),
    };
  });
  assert.equal(afterRight.outVisible, true, "collapsed right toggle must remain visible in viewport");
  assert.match(afterRight.outText, /另有 \d+ 项/);
});
