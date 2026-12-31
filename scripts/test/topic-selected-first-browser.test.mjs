// Browser regression suite for selected-topic-first ordering in #ptx-bar:
// - 20+ topics: selected chip moves to leftmost while others keep relative order
// - Switching returns previous topic to its original slot; unselecting restores original order
// - Scroll resets to reveal selected chip; double-click / rapid click / double-tap never hits shifted-in chip
// - Keyboard focus follows the promoted chip; live SSE updates & page reload keep order stable
// - Desktop (1280x800), mobile portrait (360x800, 390x844), mobile landscape (844x390), zh & en
import assert from "node:assert/strict";
import { existsSync, readFileSync, statSync } from "node:fs";
import http from "node:http";
import { createRequire } from "node:module";
import path from "node:path";
import { after, before, test } from "node:test";
import { demoDir } from "./activity-log-browser-harness.mjs";
import { pageWithScripts } from "./inline-scripts.mjs";

const MIME = {
  ".html": "text/html; charset=utf-8",
  ".js": "application/javascript; charset=utf-8",
  ".css": "text/css; charset=utf-8",
  ".svg": "image/svg+xml",
  ".png": "image/png",
  ".woff2": "font/woff2",
  ".json": "application/json",
};

const origDemoJs = readFileSync(path.join(demoDir, "demo.js"), "utf8");
let browser;

function makeManyTopicsPatch() {
  return `;(() => {
    const origFetch = window.fetch.bind(window);
    const iso = (m) => new Date(Date.now() - m * 60e3).toISOString();
    const EXTRA = [
      { name: "构建缓存优化", color: 3, state: "doing", min: 8 },
      { name: "灰度发布检查", color: 4, state: "doing", min: 12 },
      { name: "告警降噪规则", color: 5, state: "doing", min: 16 },
      { name: "移动端手势适配", color: 6, state: "doing", min: 20 },
      { name: "日志检索提速", color: 7, state: "doing", min: 24 },
      { name: "权限模型重构", color: 8, state: "doing", min: 28 },
      { name: "推送回执追踪", color: 9, state: "doing", min: 32 },
      { name: "接口限流策略", color: 10, state: "doing", min: 36 },
      { name: "知识库索引同步", color: 11, state: "doing", min: 40 },
      { name: "国际化文案校对", color: 12, state: "doing", min: 44 },
      { name: "指标看板重构", color: 1, state: "doing", min: 48 },
      { name: "定时巡检汇总", color: 2, state: "doing", min: 52 },
      { name: "数据库连接池", color: 3, state: "doing", min: 56 },
      { name: "附件断点续传", color: 4, state: "doing", min: 60 },
      { name: "工单自动分流", color: 5, state: "doing", min: 64 },
      { name: "暗色主题细节", color: 6, state: "doing", min: 68 },
      { name: "离线草稿恢复", color: 7, state: "doing", min: 72 },
      { name: "发布回滚演练", color: 8, state: "doing", min: 76 },
    ];
    let lastSuper = null;
    const sources = [];

    function patchSuper(data) {
      if (!data || typeof data !== "object") return data;
      const entries = Array.isArray(data.entries) ? data.entries.map((e) => ({ ...e })) : [];
      const topics = Array.isArray(data.topics) ? data.topics.map((t) => ({ ...t })) : [];
      const have = new Set(topics.map((t) => t.name));
      for (let i = 0; i < EXTRA.length; i++) {
        const t = EXTRA[i];
        if (have.has(t.name)) continue;
        const at = iso(t.min);
        entries.push({ id: "e-many-" + (i + 1), role: "collie", topic: t.name, text: "Topic " + t.name + " update", at });
        topics.push({ name: t.name, color: t.color, state: t.state, count: 1, latest: at, last_chat_at: at });
      }
      lastSuper = { ...data, topics, entries };
      return lastSuper;
    }

    const origEmit = window.EventSource?.prototype?.emit;
    if (origEmit) {
      window.EventSource.prototype.emit = function(type, payload) {
        if (!sources.includes(this)) sources.push(this);
        if (type === "super") return origEmit.call(this, type, patchSuper(payload));
        return origEmit.call(this, type, payload);
      };
    }

    window.__emitLiveSuperPatch = (mutate) => {
      if (!lastSuper || !origEmit) return false;
      const next = structuredClone(lastSuper);
      mutate(next);
      lastSuper = next;
      for (const es of sources) origEmit.call(es, "super", next);
      return sources.length > 0;
    };

    window.fetch = async (input, init) => {
      const url = (typeof input === "string" ? input : input?.url || "").replace(/^https?:\\/\\/[^/]+/, "").split("?")[0];
      const res = await origFetch(input, init);
      if (url === "/api/super" && res.ok) {
        const json = await res.json();
        return new Response(JSON.stringify(patchSuper(json)), {
          status: res.status,
          headers: { "Content-Type": "application/json; charset=utf-8" },
        });
      }
      return res;
    };
  })();`;
}

async function startServer() {
  const demoBody = origDemoJs + "\n" + makeManyTopicsPatch();
  const server = http.createServer((req, res) => {
    const urlPath = (req.url || "/").split("?")[0];
    if (urlPath === "/demo.js") {
      res.writeHead(200, { "Content-Type": MIME[".js"] });
      res.end(demoBody);
      return;
    }
    const rel = urlPath === "/" ? "index.html" : urlPath.replace(/^\/+/, "");
    const filePath = path.join(demoDir, rel);
    if (existsSync(filePath) && statSync(filePath).isFile()) {
      const ext = path.extname(filePath);
      res.writeHead(200, { "Content-Type": MIME[ext] || "application/octet-stream" });
      res.end(rel === "index.html" ? pageWithScripts(demoDir) : readFileSync(filePath));
    } else {
      res.writeHead(404);
      res.end("Not found");
    }
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  return { server, baseUrl: `http://127.0.0.1:${server.address().port}/` };
}

before(async () => {
  const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const { chromium } = createRequire(import.meta.url)(playwright);
  browser = await chromium.launch({
    headless: true,
    args: ["--no-sandbox"],
    executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined,
  });
});

after(async () => {
  await browser?.close();
});

async function openPage({ baseUrl, viewport, isMobile = false, lang = "zh" }) {
  const ctx = await browser.newContext({
    viewport,
    isMobile,
    hasTouch: isMobile,
    locale: lang === "en" ? "en-US" : "zh-CN",
    serviceWorkers: "block",
  });
  const page = await ctx.newPage();
  const errors = [];
  page.on("pageerror", (e) => errors.push(String(e)));
  await page.addInitScript((l) => {
    localStorage.setItem("duomu.lang", JSON.stringify(l));
    localStorage.setItem("duomu.theme", JSON.stringify("light"));
  }, lang);
  await page.goto(baseUrl, { waitUntil: "networkidle" });
  await page.waitForSelector("#ptx-bar:not([hidden]) .ptx-chip");
  return { ctx, page, errors };
}

async function readBarState(page) {
  return page.evaluate(() => {
    const row = document.querySelector("#ptx-bar .ptx-bar-row");
    const scroller = document.querySelector("#ptx-bar .ptx-chips");
    const chips = [...document.querySelectorAll("#ptx-bar .ptx-chip")];
    const onChip = document.querySelector("#ptx-bar .ptx-chip.on");
    const eye = document.querySelector("#ptx-bar .ptx-eye");
    const more = document.querySelector("#ptx-bar .ptx-more");
    const pending = document.querySelector("#pending-wrap");
    const quick = document.querySelector("#super-composer .prompt-buttons-dock");
    return {
      names: chips.map((c) => c.dataset.ptxFilter),
      selected: onChip?.dataset.ptxFilter || "",
      selectedIndex: onChip ? chips.indexOf(onChip) : -1,
      hasX: !!onChip?.querySelector(".ptx-chip-x"),
      scrollLeft: Math.round(scroller?.scrollLeft || 0),
      rowHeight: Math.round(row?.getBoundingClientRect().height || 0),
      chipsHeight: Math.round(scroller?.getBoundingClientRect().height || 0),
      onLeft: onChip ? Math.round(onChip.getBoundingClientRect().left) : null,
      scrollerLeft: scroller ? Math.round(scroller.getBoundingClientRect().left) : null,
      eyeVisible: !!eye && eye.getBoundingClientRect().width > 0,
      moreVisible: !!more && more.getBoundingClientRect().width > 0,
      pendingVisible: !!pending && !pending.hidden,
      quickVisible: !!quick && quick.getBoundingClientRect().height > 0,
      overflowX: document.documentElement.scrollWidth > window.innerWidth + 1,
      activeFilter: document.activeElement?.dataset?.ptxFilter || "",
      activeIsOn: !!document.activeElement?.classList?.contains?.("on"),
    };
  });
}

test("desktop: selected topic moves first, switches cleanly, resists double-click misclick, keeps keyboard focus and SSE stability", async () => {
  const { server, baseUrl } = await startServer();
  const { ctx, page, errors } = await openPage({ baseUrl, viewport: { width: 1280, height: 800 }, lang: "zh" });
  try {
    const initial = await readBarState(page);
    assert.ok(initial.names.length >= 20, `expected >= 20 topics, got ${initial.names.length}`);
    assert.equal(initial.selected, "");

    // 1. Click a middle topic ("灰度发布检查", index 3): promotes to index 0, preserves rest order, keeps highlight & ×.
    const topicA = "灰度发布检查";
    const expectedAfterA = [topicA, ...initial.names.filter((n) => n !== topicA)];
    const boxA = await page.locator(`#ptx-bar .ptx-chip[data-ptx-filter="${topicA}"]`).boundingBox();
    assert.ok(boxA);
    // Double-click at topicA's coordinates: click 1 selects topicA, click 2 lands on shifted-in chip and MUST be ignored.
    await page.mouse.dblclick(boxA.x + boxA.width / 2, boxA.y + boxA.height / 2, { delay: 60 });
    const afterA = await readBarState(page);
    assert.equal(afterA.selected, topicA, "double-click must not accidentally select the shifted-in chip");
    assert.equal(afterA.selectedIndex, 0);
    assert.equal(afterA.hasX, true);
    assert.equal(afterA.scrollLeft, 0);
    assert.deepEqual(afterA.names, expectedAfterA);
    assert.equal(afterA.rowHeight, initial.rowHeight);
    assert.equal(afterA.eyeVisible, true);
    assert.equal(afterA.moreVisible, true);
    assert.equal(afterA.pendingVisible, true);

    // 2. Scroll far right and click topic #15 ("数据库连接池"): scrolls back to 0, promotes new topic, returns topicA to original slot.
    const topicB = "数据库连接池";
    await page.evaluate((name) => {
      const scroller = document.querySelector("#ptx-bar .ptx-chips");
      const el = document.querySelector(`#ptx-bar .ptx-chip[data-ptx-filter="${CSS.escape(name)}"]`);
      if (scroller && el) scroller.scrollLeft = Math.max(0, el.offsetLeft - 80);
    }, topicB);
    await page.locator(`#ptx-bar .ptx-chip[data-ptx-filter="${topicB}"]`).click();
    const afterB = await readBarState(page);
    assert.equal(afterB.selected, topicB);
    assert.equal(afterB.selectedIndex, 0);
    assert.equal(afterB.scrollLeft, 0, "selecting a scrolled-off topic must scroll bar back to left");
    assert.deepEqual(afterB.names, [topicB, ...initial.names.filter((n) => n !== topicB)]);
    assert.ok(Math.abs(afterB.onLeft - afterB.scrollerLeft) <= 2);

    // 3. While topicB is selected, emit SSE update (new message in another topic + new pending topic + removed topic): topicB stays first.
    const emitted = await page.evaluate(() => window.__emitLiveSuperPatch((data) => {
      const now = new Date(Date.now() + 60e3).toISOString();
      data.entries.push({ id: "e-live-1", role: "user", topic: "发布回滚演练", text: "最新消息", at: now });
      const target = data.topics.find((t) => t.name === "发布回滚演练");
      if (target) { target.last_chat_at = now; target.latest = now; }
      data.topics.push({ name: "紧急线上插队", color: 11, state: "pending", count: 1, latest: now, last_chat_at: now });
      data.topics = data.topics.filter((t) => t.name !== "定时巡检汇总");
    }));
    assert.equal(emitted, true);
    await page.waitForFunction(() => !!document.querySelector('#ptx-bar .ptx-chip[data-ptx-filter="紧急线上插队"]'));
    const afterSSE = await readBarState(page);
    assert.equal(afterSSE.selected, topicB);
    assert.equal(afterSSE.selectedIndex, 0, "SSE update must keep selected topic pinned at leftmost");
    assert.equal(afterSSE.names[1], "紧急线上插队", "new pending topic sorts first among remaining chips");
    assert.equal(afterSSE.names.includes("定时巡检汇总"), false);

    // 4. Double-click selected topicB at index 0 to deselect: click 2 lands on shifted-in topic #0 and must be ignored.
    const boxB0 = await page.locator(`#ptx-bar .ptx-chip[data-ptx-filter="${topicB}"]`).boundingBox();
    assert.ok(boxB0);
    await page.mouse.dblclick(boxB0.x + boxB0.width / 2, boxB0.y + boxB0.height / 2, { delay: 60 });
    const afterDeselect = await readBarState(page);
    assert.equal(afterDeselect.selected, "", "double-clicking selected chip to clear must not select the chip that slides into index 0");
    assert.equal(afterDeselect.names[0], "紧急线上插队");

    // 5. Keyboard focus follows promoted chip across Enter, and second Enter clears it.
    await page.keyboard.press("Tab"); // enter keyboard focus modality so :focus-visible activates
    await page.locator(`#ptx-bar .ptx-chip[data-ptx-filter="${topicA}"]`).focus();
    await page.keyboard.press("Enter");
    const afterKeySelect = await readBarState(page);
    assert.equal(afterKeySelect.selected, topicA);
    assert.equal(afterKeySelect.selectedIndex, 0);
    assert.equal(afterKeySelect.activeFilter, topicA, "keyboard focus must follow selected chip to leftmost");
    assert.equal(afterKeySelect.activeIsOn, true);

    await page.keyboard.press("Enter");
    const afterKeyClear = await readBarState(page);
    assert.equal(afterKeyClear.selected, "");

    // 6. Reload restores canonical unselected order.
    await page.reload({ waitUntil: "networkidle" });
    await page.waitForSelector("#ptx-bar:not([hidden]) .ptx-chip");
    const afterReload = await readBarState(page);
    assert.equal(afterReload.selected, "");
    assert.deepEqual(afterReload.names, initial.names);
    assert.deepEqual(errors, []);
  } finally {
    await ctx.close();
    server.close();
  }
});

test("rapid adjacent clicks and explicit × clear pass through on desktop (1440) and mobile (390), while in-place double-click still blocks shifted chip without renewing timer", async () => {
  const { server, baseUrl } = await startServer();
  try {
    // 1. Desktop 1440x900: select #1, rapidly click right edge of #2 then left edge of stationary #3 (~210ms apart).
    {
      const { ctx, page, errors } = await openPage({ baseUrl, viewport: { width: 1440, height: 900 }, lang: "zh" });
      try {
        await page.locator('#ptx-bar .ptx-chip[data-ptx-filter="订单分页与发布"]').click();
        await page.waitForTimeout(400);
        const box2 = await page.locator('#ptx-bar .ptx-chip[data-ptx-filter="首页性能优化"]').boundingBox();
        const box3 = await page.locator('#ptx-bar .ptx-chip[data-ptx-filter="构建缓存优化"]').boundingBox();
        assert.ok(box2 && box3);
        await page.mouse.click(box2.x + box2.width - 8, box2.y + box2.height / 2);
        await page.waitForTimeout(210);
        await page.mouse.click(box3.x + 8, box3.y + box3.height / 2);
        const stAdj = await readBarState(page);
        assert.equal(stAdj.selected, "构建缓存优化", "rapid adjacent switch from #2 right edge to #3 left edge must succeed");

        // Scroll 灰度发布检查 to ~33px from left edge, click it, then click × within 220ms -> must clear.
        await page.waitForTimeout(400);
        await page.evaluate(() => {
          const scroller = document.querySelector("#ptx-bar .ptx-chips");
          const el = document.querySelector('#ptx-bar .ptx-chip[data-ptx-filter="灰度发布检查"]');
          if (scroller && el) scroller.scrollLeft = Math.max(0, el.offsetLeft - 33);
        });
        const boxG = await page.locator('#ptx-bar .ptx-chip[data-ptx-filter="灰度发布检查"]').boundingBox();
        assert.ok(boxG);
        await page.mouse.click(boxG.x + boxG.width - 10, boxG.y + boxG.height / 2);
        await page.waitForTimeout(220);
        const boxX = await page.locator('#ptx-bar .ptx-chip.on .ptx-chip-x').boundingBox();
        assert.ok(boxX);
        await page.mouse.click(boxX.x + boxX.width / 2, boxX.y + boxX.height / 2);
        const stX = await readBarState(page);
        assert.equal(stX.selected, "", "clicking × within 220ms on desktop must clear filter");

        // Guard does not renew: while filtered (bar row stays at same Y), in-place clicks at 80ms and 220ms are blocked, retry at 420ms from click 1 succeeds.
        await page.waitForTimeout(400);
        await page.locator('#ptx-bar .ptx-chip[data-ptx-filter="订单分页与发布"]').click();
        await page.waitForTimeout(400);
        const box4 = await page.locator('#ptx-bar .ptx-chip[data-ptx-filter="灰度发布检查"]').boundingBox();
        assert.ok(box4);
        const cx = box4.x + box4.width / 2, cy = box4.y + box4.height / 2;
        await page.mouse.click(cx, cy);
        await page.waitForTimeout(80);
        await page.mouse.click(cx, cy);
        assert.equal((await readBarState(page)).selected, "灰度发布检查", "80ms in-place repeat must be blocked");
        await page.waitForTimeout(140);
        await page.mouse.click(cx, cy);
        assert.equal((await readBarState(page)).selected, "灰度发布检查", "220ms in-place repeat must still be blocked");
        await page.waitForTimeout(200);
        await page.mouse.click(cx, cy);
        assert.notEqual((await readBarState(page)).selected, "灰度发布检查", "420ms retry after original click must succeed (no timer renewal)");
        assert.deepEqual(errors, []);
      } finally {
        await ctx.close();
      }
    }

    // 2. Mobile 390x844: scrolled chip -> immediate × tap (220ms), immediate adjacent chip left-edge tap (220ms), and in-place double-tap block.
    {
      const { ctx, page, errors } = await openPage({ baseUrl, viewport: { width: 390, height: 844 }, isMobile: true, lang: "zh" });
      try {
        await page.locator('#ptx-bar .ptx-chip[data-ptx-filter="订单分页与发布"]').click();
        await page.waitForTimeout(400);
        await page.evaluate(() => {
          const scroller = document.querySelector("#ptx-bar .ptx-chips");
          const el = document.querySelector('#ptx-bar .ptx-chip[data-ptx-filter="灰度发布检查"]');
          if (scroller && el) scroller.scrollLeft = Math.max(0, el.offsetLeft - 33);
        });
        const boxG = await page.locator('#ptx-bar .ptx-chip[data-ptx-filter="灰度发布检查"]').boundingBox();
        assert.ok(boxG);
        await page.touchscreen.tap(boxG.x + boxG.width - 10, boxG.y + boxG.height / 2);
        await page.waitForTimeout(220);
        const boxX = await page.locator('#ptx-bar .ptx-chip.on .ptx-chip-x').boundingBox();
        assert.ok(boxX);
        await page.touchscreen.tap(boxX.x + boxX.width / 2, boxX.y + boxX.height / 2);
        assert.equal((await readBarState(page)).selected, "", "mobile 390: tapping × within 220ms must clear filter");

        // Now tap scrolled 灰度发布检查, then 220ms later tap left edge of adjacent 订单分页与发布 -> must switch.
        await page.waitForTimeout(400);
        await page.evaluate(() => {
          const scroller = document.querySelector("#ptx-bar .ptx-chips");
          const el = document.querySelector('#ptx-bar .ptx-chip[data-ptx-filter="灰度发布检查"]');
          if (scroller && el) scroller.scrollLeft = Math.max(0, el.offsetLeft - 33);
        });
        const boxG2 = await page.locator('#ptx-bar .ptx-chip[data-ptx-filter="灰度发布检查"]').boundingBox();
        assert.ok(boxG2);
        await page.touchscreen.tap(boxG2.x + boxG2.width - 10, boxG2.y + boxG2.height / 2);
        await page.waitForTimeout(220);
        const boxNext = await page.locator('#ptx-bar .ptx-chip[data-ptx-filter="订单分页与发布"]').boundingBox();
        assert.ok(boxNext);
        await page.touchscreen.tap(boxNext.x + 8, boxNext.y + boxNext.height / 2);
        assert.equal((await readBarState(page)).selected, "订单分页与发布", "mobile 390: tapping adjacent chip left edge within 220ms must switch");
        assert.deepEqual(errors, []);
      } finally {
        await ctx.close();
      }
    }
  } finally {
    server.close();
  }
});

test("mobile viewports (360, 390, landscape) and English locale keep single-row height and scroll-to-left", async () => {
  const { server, baseUrl } = await startServer();
  const cases = [
    { label: "phone-360-zh", viewport: { width: 360, height: 800 }, isMobile: true, lang: "zh" },
    { label: "phone-390-en", viewport: { width: 390, height: 844 }, isMobile: true, lang: "en" },
    { label: "landscape-844x390-zh", viewport: { width: 844, height: 390 }, isMobile: true, lang: "zh" },
    { label: "desktop-en", viewport: { width: 1280, height: 800 }, isMobile: false, lang: "en" },
  ];
  try {
    for (const c of cases) {
      const { ctx, page, errors } = await openPage({ baseUrl, viewport: c.viewport, isMobile: c.isMobile, lang: c.lang });
      try {
        const before = await readBarState(page);
        const topic = "移动端手势适配";
        await page.evaluate((name) => {
          const scroller = document.querySelector("#ptx-bar .ptx-chips");
          const el = document.querySelector(`#ptx-bar .ptx-chip[data-ptx-filter="${CSS.escape(name)}"]`);
          if (scroller && el) scroller.scrollLeft = Math.max(0, el.offsetLeft - 40);
        }, topic);
        const chipLoc = page.locator(`#ptx-bar .ptx-chip[data-ptx-filter="${topic}"]`);
        const box = await chipLoc.boundingBox();
        assert.ok(box, `${c.label}: target chip visible after scroll`);
        if (c.isMobile) {
          // Rapid double-tap on touch device must select target and ignore the shifted-in chip.
          await page.touchscreen.tap(box.x + box.width / 2, box.y + box.height / 2);
          await page.waitForTimeout(80);
          await page.touchscreen.tap(box.x + box.width / 2, box.y + box.height / 2);
        } else {
          await page.mouse.dblclick(box.x + box.width / 2, box.y + box.height / 2, { delay: 60 });
        }
        const after = await readBarState(page);
        assert.equal(after.selected, topic, `${c.label}: selected topic must stay ${topic}`);
        assert.equal(after.selectedIndex, 0, `${c.label}: selected topic must be index 0`);
        assert.equal(after.scrollLeft, 0, `${c.label}: .ptx-chips must scroll back to 0`);
        assert.ok(Math.abs(after.onLeft - after.scrollerLeft) <= 2, `${c.label}: selected chip flush at left`);
        assert.deepEqual(after.names, [topic, ...before.names.filter((n) => n !== topic)], `${c.label}: relative order preserved`);
        assert.ok(after.chipsHeight <= 48 && Math.abs(after.chipsHeight - before.chipsHeight) <= 2,
          `${c.label}: chips row must stay single-row without height increase (before=${before.chipsHeight}, after=${after.chipsHeight})`);
        assert.equal(after.overflowX, false, `${c.label}: zero horizontal page overflow`);
        assert.equal(after.eyeVisible, true, `${c.label}: wash toggle stays visible`);
        assert.equal(after.moreVisible, true, `${c.label}: topics count toggle stays visible`);
        assert.deepEqual(errors, [], `${c.label}: zero console/page errors`);
      } finally {
        await ctx.close();
      }
    }
  } finally {
    server.close();
  }
});
