// Headless Chromium E2E geometry regressions for:
// 1. Thread rail (#collie-rail, #pane-rail, #ext-rail) & mobile topic scrubber
//    (#mobile-topic-scrub) staying strictly within the message viewport (.viewer)
//    across viewports, sidebar toggles, composer growth, pinned-list expand/collapse,
//    and keyboard popups — never entering topic/pinned/composer/bottom bars.
// 2. #super-jump and its #super-unread-count badge never overlapping the text of
//    #super-unread-separator, while keeping desktop button size & position unchanged.
import assert from "node:assert/strict";
import { existsSync, readFileSync, statSync } from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import { after, before, test } from "node:test";
import { demoDir } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);
const DEMO_ORIGIN = "http://collie-test.local";

const MIME = {
  ".html": "text/html; charset=utf-8",
  ".js": "application/javascript; charset=utf-8",
  ".mjs": "application/javascript; charset=utf-8",
  ".css": "text/css; charset=utf-8",
  ".svg": "image/svg+xml",
  ".png": "image/png",
  ".woff2": "font/woff2",
  ".json": "application/json",
};

// Enrich demo /api/super + SSE with 42 extra topics (>= 44 total), pinned items,
// and an on-demand unread message trigger so geometry assertions exercise dense dots
// (even at 1440x900), pinned expand/collapse, active-dot scrolling, and unread separator.
const DEMO_PATCH = `
;(() => {
  let lastSuperPayload = null;
  const superListeners = [];
  const extra = [];
  const extraTopics = [];
  for (let i = 1; i <= 42; i++) {
    const tname = "话题 " + String(i).padStart(2, "0");
    const uid = "e" + (900 + i * 2);
    const cid = "e" + (901 + i * 2);
    const at = new Date(Date.now() - (50 - i) * 60000).toISOString();
    extra.push({ id: uid, role: "user", text: "第 " + i + " 个话题的示例提问，验证右侧圆点与输入框、钉住栏边界。", at, topic: tname });
    extra.push({ id: cid, role: "collie", text: "已收到第 " + i + " 个话题的处理进展摘要。", at, topic: tname });
    extraTopics.push({ name: tname, color: ((i - 1) % 12) + 1, state: i <= 6 ? "doing" : "done", count: 2, latest: at, pending_ids: [] });
  }
  function enrichSuper(data, withUnread = false) {
    if (!data || !Array.isArray(data.entries)) return data;
    const baseEntries = data.__baseEntries || data.entries;
    const baseTopics = data.__baseTopics || data.topics || [];
    const entries = [...baseEntries, ...extra];
    const topics = [...baseTopics, ...extraTopics];
    const lastId = entries[entries.length - 1].id;
    let read = { id: lastId, latest: lastId, first_unread: "", unread: 0 };
    if (withUnread) {
      entries.push({
        id: "e999",
        role: "collie",
        text: "最新一条未读回复：验证未读消息分隔线与回到底部按钮角标不重叠。",
        at: new Date().toISOString(),
        topic: extraTopics[extraTopics.length - 1].name,
      });
      read = { id: lastId, latest: "e999", first_unread: "e999", unread: 1 };
    }
    const out = {
      ...data,
      __baseEntries: baseEntries,
      __baseTopics: baseTopics,
      entries,
      topics,
      read,
      pending: [],
      other_pending: [],
      inbox_pending: [],
      pinned: [
        { id: baseEntries[1]?.id || lastId, at: entries[entries.length - 1].at, summary: "2027 规划的示例文档建好了：打开文档即可查看详情" },
        { id: extra[0].id, at: extra[0].at, summary: "第二条已钉住示例消息" },
      ],
    };
    lastSuperPayload = out;
    window.__demoSuperReady = true;
    return out;
  }
  window.__pushDemoUnread = () => {
    if (!lastSuperPayload) return false;
    const next = enrichSuper(lastSuperPayload, true);
    const ev = new MessageEvent("super", { data: JSON.stringify(next) });
    for (const fn of superListeners) fn(ev);
    return true;
  };
  const origFetch = window.fetch.bind(window);
  window.fetch = async (...args) => {
    const url = String(args[0]?.url || args[0] || "");
    const p = new URL(url, location.href).pathname;
    if (p === "/api/super/read" && lastSuperPayload?.read?.unread) {
      return new Response(JSON.stringify(lastSuperPayload.read), {
        status: 200, headers: { "Content-Type": "application/json" },
      });
    }
    const res = await origFetch(...args);
    if (p === "/api/super") {
      const data = enrichSuper(await res.json(), false);
      return new Response(JSON.stringify(data), { status: res.status, headers: { "Content-Type": "application/json" } });
    }
    return res;
  };
  const OrigES = window.EventSource;
  if (OrigES) {
    window.EventSource = class extends OrigES {
      addEventListener(type, fn, opts) {
        if (type === "super") {
          superListeners.push(fn);
          return super.addEventListener(type, (ev) => {
            try {
              const patched = enrichSuper(JSON.parse(ev.data), !!lastSuperPayload?.read?.unread);
              fn(new MessageEvent("super", { data: JSON.stringify(patched) }));
            } catch { fn(ev); }
          }, opts);
        }
        return super.addEventListener(type, fn, opts);
      }
    };
  }
})();
`;

let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const { chromium } = require(playwright);
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await chromium.launch(options);
});
after(async () => { await browser?.close(); });

function rectsOverlap(a, b, tol = 0.5) {
  if (!a || !b) return false;
  return !(a.right <= b.left + tol || a.left >= b.right - tol || a.bottom <= b.top + tol || a.top >= b.bottom - tol);
}

async function openPatchedDemo(t, { width, height, touch = false, hash = "#/collie", enrich = true }) {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: touch ? 2 : 1,
    hasTouch: touch,
    isMobile: touch,
    locale: "zh-CN",
    colorScheme: "light",
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  t.after(() => context.close());
  const errors = [];
  await context.route("**/*", (route) => route.abort());
  await context.route(`${DEMO_ORIGIN}/**`, (route) => {
    const url = new URL(route.request().url());
    const rel = url.pathname === "/" ? "/index.html" : url.pathname;
    const full = path.join(demoDir, rel);
    if (!full.startsWith(demoDir) || !existsSync(full) || statSync(full).isDirectory()) {
      return route.fulfill({ status: 404, body: "not found" });
    }
    let body = readFileSync(full);
    if (enrich && rel === "/demo.js") body = Buffer.from(body.toString("utf8") + DEMO_PATCH);
    return route.fulfill({
      status: 200,
      contentType: MIME[path.extname(full)] || "application/octet-stream",
      body,
    });
  });
  await context.addInitScript(() => {
    localStorage.setItem("duomu.theme", JSON.stringify("light"));
    localStorage.setItem("duomu.lang", JSON.stringify("zh"));
  });
  const page = await context.newPage();
  page.on("pageerror", (err) => errors.push(err.message));
  await page.goto(`${DEMO_ORIGIN}/?clean${hash}`, { waitUntil: "domcontentloaded" });
  await page.locator("#app").waitFor({ state: "visible", timeout: 10000 });
  return { context, page, errors };
}

async function readMainGeometry(page) {
  return page.evaluate(() => {
    const box = (sel) => {
      const el = document.querySelector(sel);
      if (!el || el.hidden) return null;
      const cs = getComputedStyle(el);
      if (cs.display === "none" || cs.visibility === "hidden") return null;
      const r = el.getBoundingClientRect();
      if (r.width <= 0 && r.height <= 0) return null;
      return { top: r.top, bottom: r.bottom, left: r.left, right: r.right, width: r.width, height: r.height };
    };
    const sepEl = document.querySelector("#super-unread-separator");
    let sepText = null;
    if (sepEl && !sepEl.hidden && getComputedStyle(sepEl).display !== "none") {
      const range = document.createRange();
      range.selectNodeContents(sepEl);
      const r = range.getBoundingClientRect();
      if (r.width > 0 && r.height > 0) {
        sepText = { top: r.top, bottom: r.bottom, left: r.left, right: r.right, width: r.width, height: r.height };
      }
    }
    const dotsEl = document.querySelector("#collie-rail-dots");
    const viewEl = document.querySelector("#v-duomu");
    const railEl = document.querySelector("#collie-rail");
    const scrubEl = document.querySelector("#mobile-topic-scrub");
    const firstDot = document.querySelector("#collie-rail .tr-dot");
    const firstPip = document.querySelector("#collie-rail .tr-pip");
    const lastDot = dotsEl?.querySelector(".tr-dot:last-of-type");
    const lastDotRect = lastDot ? lastDot.getBoundingClientRect() : null;
    return {
      head: box("#v-duomu > .d-head"),
      viewer: box("#v-duomu > .viewer"),
      rail: box("#collie-rail"),
      dots: box("#collie-rail-dots"),
      scrub: box("#mobile-topic-scrub"),
      ptxBar: box("#ptx-bar"),
      pendingWrap: box("#pending-wrap"),
      pendingList: box("#pending-list"),
      composer: box("#super-composer"),
      cbox: box("#super-composer .cbox"),
      tabbar: box("#mob-tabbar"),
      jump: box("#super-jump"),
      badge: box("#super-unread-count"),
      sep: box("#super-unread-separator"),
      sepText,
      dotsScrollable: dotsEl ? dotsEl.scrollHeight > dotsEl.clientHeight : false,
      dotsScrollTop: dotsEl ? dotsEl.scrollTop : 0,
      lastDotRect: lastDotRect ? { top: lastDotRect.top, bottom: lastDotRect.bottom } : null,
      viewHasBoundVar: !!(viewEl?.style.getPropertyValue("--rail-bound-mid") || viewEl?.style.getPropertyValue("--rail-bound-h")),
      railHasBoundVar: !!(railEl?.style.getPropertyValue("--rail-bound-mid") && railEl?.style.getPropertyValue("--rail-bound-h")),
      scrubHasBoundVar: !!(scrubEl?.style.getPropertyValue("--rail-bound-mid") && scrubEl?.style.getPropertyValue("--rail-bound-h")),
      dotHeight: firstDot ? firstDot.getBoundingClientRect().height : 0,
      pipHeight: firstPip ? firstPip.getBoundingClientRect().height : 0,
      docOverflow: document.documentElement.scrollWidth > innerWidth + 1,
    };
  });
}

function assertRailAndScrubBounds(g, label) {
  assert.ok(g.viewer, `${label}: .viewer must be visible`);
  assert.equal(g.docOverflow, false, `${label}: no horizontal document overflow`);
  const forbidden = [
    ["header", g.head],
    ["topic bar", g.ptxBar],
    ["pinned bar", g.pendingWrap],
    ["pinned list", g.pendingList],
    ["composer", g.composer],
    ["composer box", g.cbox],
    ["mobile tabbar", g.tabbar],
  ];
  if (g.rail) {
    assert.ok(g.rail.top >= g.viewer.top - 0.5, `${label}: rail.top (${g.rail.top}) < viewer.top (${g.viewer.top})`);
    assert.ok(g.rail.bottom <= g.viewer.bottom + 0.5, `${label}: rail.bottom (${g.rail.bottom}) > viewer.bottom (${g.viewer.bottom})`);
    for (const [name, rect] of forbidden) {
      assert.equal(rectsOverlap(g.rail, rect), false, `${label}: rail overlaps ${name} (${JSON.stringify(g.rail)} vs ${JSON.stringify(rect)})`);
    }
    if (g.dots) {
      assert.ok(g.dotHeight >= 12, `${label}: dot height shrunk too small (${g.dotHeight})`);
      assert.ok(g.pipHeight >= 5, `${label}: pip height shrunk too small (${g.pipHeight})`);
    }
  }
  if (g.scrub) {
    assert.ok(g.scrub.top >= g.viewer.top - 0.5, `${label}: scrub.top (${g.scrub.top}) < viewer.top (${g.viewer.top})`);
    assert.ok(g.scrub.bottom <= g.viewer.bottom + 0.5, `${label}: scrub.bottom (${g.scrub.bottom}) > viewer.bottom (${g.viewer.bottom})`);
    for (const [name, rect] of forbidden) {
      assert.equal(rectsOverlap(g.scrub, rect), false, `${label}: scrub overlaps ${name} (${JSON.stringify(g.scrub)} vs ${JSON.stringify(rect)})`);
    }
  }
}

function assertUnreadJumpClearance(g, label) {
  assert.ok(g.sepText, `${label}: unread separator text must be visible`);
  assert.ok(g.jump, `${label}: #super-jump must be visible`);
  assert.ok(g.badge, `${label}: #super-unread-count badge must be visible`);
  assert.equal(rectsOverlap(g.jump, g.sepText), false, `${label}: #super-jump overlaps unread separator text (${JSON.stringify(g.jump)} vs ${JSON.stringify(g.sepText)})`);
  assert.equal(rectsOverlap(g.badge, g.sepText), false, `${label}: #super-unread-count badge overlaps unread separator text (${JSON.stringify(g.badge)} vs ${JSON.stringify(g.sepText)})`);
}

function assertDesktopUnreadCentered(g, label) {
  assert.ok(g.sep && g.sepText, `${label}: unread separator and text must be visible`);
  const sepCenter = (g.sep.left + g.sep.right) / 2;
  const textCenter = (g.sepText.left + g.sepText.right) / 2;
  assert.ok(Math.abs(textCenter - sepCenter) <= 3, `${label}: desktop unread separator text must stay centered (textCenter=${textCenter}, sepCenter=${sepCenter})`);
  assert.ok(g.sepText.left - g.sep.left > 40, `${label}: desktop unread separator ::before line must stay visible (offset=${g.sepText.left - g.sep.left})`);
}

async function setupDenseComposerAndUnread(page) {
  await page.locator("#v-duomu").waitFor({ state: "visible", timeout: 10000 });
  await page.waitForSelector("#ptx-bar", { state: "visible", timeout: 10000 });
  await page.evaluate(() => {
    const files = document.querySelector("#super-composer .files");
    if (files) {
      files.hidden = false;
      files.innerHTML = `<span class="file"><span class="fn">screenshot-demo.jpg</span><span class="fs">428 KB</span><button type="button" aria-label="移除">×</button></span>`;
    }
    const ta = document.querySelector("#super-input");
    if (ta) {
      ta.value = "第一行示例输入内容\n第二行示例输入内容\n第三行示例输入内容";
      ta.dispatchEvent(new Event("input", { bubbles: true }));
    }
  });
  await page.waitForFunction(() => !!window.__demoSuperReady, { timeout: 5000 });
  // Leave the bottom the way a reader does. The page treats a bare scrollTop write
  // while the composer grows as its own, returns to the bottom and marks e999 read.
  const viewer = await page.locator("#v-duomu > .viewer").boundingBox();
  await page.mouse.move(viewer.x + viewer.width / 2, viewer.y + viewer.height / 2);
  await page.mouse.wheel(0, -240);
  await page.waitForFunction(() => {
    const sc = document.querySelector("#v-duomu > .viewer");
    return sc.scrollHeight - sc.clientHeight - sc.scrollTop >= 150;
  }, { timeout: 5000 });
  await page.evaluate(() => window.__pushDemoUnread());
  await page.waitForSelector("#super-unread-separator", { state: "visible", timeout: 5000 });
  // Scroll unread separator directly into the vertical band of #super-jump + badge
  await page.evaluate(() => {
    const sc = document.querySelector("#v-duomu > .viewer");
    const sep = document.querySelector("#super-unread-separator");
    if (sc && sep) {
      const sr = sc.getBoundingClientRect();
      const er = sep.getBoundingClientRect();
      sc.scrollTop += (er.bottom - (sr.bottom - 42));
    }
  });
  await page.waitForTimeout(150);
}

test("thread rail bounds and unread jump clearance across foldable, mobile, tablet, and desktop viewports", { timeout: 180000 }, async (t) => {
  const matrix = [
    { name: "390-touch", width: 390, height: 844, touch: true, expectScrub: true },
    { name: "680-touch", width: 680, height: 780, touch: true, expectRail: true, checkSidebarToggle: true },
    { name: "710-touch", width: 710, height: 780, touch: true, expectRail: true, checkSidebarToggle: true, checkPinnedExpand: true, checkKeyboard: true, checkActiveDotScroll: true },
    { name: "710-mouse", width: 710, height: 780, touch: false, expectRail: true, checkSidebarToggle: true },
    { name: "820-touch", width: 820, height: 780, touch: true, expectRail: true, checkSidebarToggle: true },
    { name: "820-mouse", width: 820, height: 780, touch: false, expectRail: true, desktopUnreadCentered: true },
    { name: "1024-desktop", width: 1024, height: 768, touch: false, expectRail: true, checkDesktopJump: true, desktopUnreadCentered: true, checkSidebarToggle: true, checkActiveDotScroll: true },
    { name: "1440-desktop", width: 1440, height: 900, touch: false, expectRail: true, checkDesktopJump: true, desktopUnreadCentered: true, checkActiveDotScroll: true },
  ];

  for (const cfg of matrix) {
    await t.test(cfg.name, async (st) => {
      const { page, errors } = await openPatchedDemo(st, cfg);
      await setupDenseComposerAndUnread(page);
      const g = await readMainGeometry(page);

      assert.equal(g.viewHasBoundVar, false, `${cfg.name}: --rail-bound-* must not be written on #v-duomu`);
      assert.equal(g.railHasBoundVar, true, `${cfg.name}: --rail-bound-* must be written on #collie-rail`);
      assert.equal(g.scrubHasBoundVar, true, `${cfg.name}: --rail-bound-* must be written on #mobile-topic-scrub`);

      if (cfg.expectRail) {
        assert.ok(g.rail, `${cfg.name}: #collie-rail should be visible`);
        assert.ok(g.dots, `${cfg.name}: #collie-rail-dots should be visible`);
        assert.equal(g.dotsScrollable, true, `${cfg.name}: 44+ topic dots should scroll inside bounded .tr-dots`);
      }
      if (cfg.expectScrub) {
        assert.ok(g.scrub, `${cfg.name}: #mobile-topic-scrub should be visible`);
      }
      assertRailAndScrubBounds(g, `${cfg.name} initial`);
      if (cfg.desktopUnreadCentered) {
        assertDesktopUnreadCentered(g, `${cfg.name} initial`);
      } else {
        assertUnreadJumpClearance(g, `${cfg.name} initial`);
      }

      if (cfg.checkActiveDotScroll) {
        // 1. Scroll conversation to bottom and verify active last dot scrolls into view inside .tr-dots
        //    without moving window scroll or pulling viewer off the bottom.
        await page.evaluate(() => {
          const sc = document.querySelector("#v-duomu > .viewer");
          sc.scrollTop = sc.scrollHeight;
        });
        await page.waitForTimeout(150);
        const atBottom = await readMainGeometry(page);
        assert.ok(atBottom.dots && atBottom.lastDotRect, `${cfg.name}: dots and active last dot must exist`);
        assert.ok(
          atBottom.lastDotRect.top >= atBottom.dots.top - 0.5 && atBottom.lastDotRect.bottom <= atBottom.dots.bottom + 0.5,
          `${cfg.name}: active last topic dot must scroll into visible .tr-dots (${JSON.stringify(atBottom.lastDotRect)} vs ${JSON.stringify(atBottom.dots)})`
        );
        const bottomScroll = await page.evaluate(() => {
          const sc = document.querySelector("#v-duomu > .viewer");
          return { winY: window.scrollY, gap: sc.scrollHeight - sc.scrollTop - sc.clientHeight };
        });
        assert.equal(bottomScroll.winY, 0, `${cfg.name}: scrolling dots must not scroll window`);
        assert.ok(bottomScroll.gap <= 2, `${cfg.name}: scrolling dots must not pull viewer away from bottom (gap=${bottomScroll.gap})`);

        // 2. Scroll conversation near top (avoiding earlier-history auto-load at scrollTop=0)
        //    and verify first dot scrolls back into view without moving viewer/window.
        await page.evaluate(() => {
          const sc = document.querySelector("#v-duomu > .viewer");
          sc.scrollTop = 220;
        });
        await page.waitForTimeout(150);
        const atTop = await page.evaluate(() => {
          const sc = document.querySelector("#v-duomu > .viewer");
          const d = document.querySelector("#collie-rail-dots");
          const first = d.querySelector(".tr-dot");
          const dr = d.getBoundingClientRect(), fr = first.getBoundingClientRect();
          return { winY: window.scrollY, viewerTop: sc.scrollTop, drTop: dr.top, drBottom: dr.bottom, frTop: fr.top, frBottom: fr.bottom };
        });
        assert.equal(atTop.winY, 0, `${cfg.name}: scrolling dots up must not scroll window`);
        assert.equal(atTop.viewerTop, 220, `${cfg.name}: scrolling dots up must not move viewer.scrollTop`);
        assert.ok(atTop.frTop >= atTop.drTop - 0.5 && atTop.frBottom <= atTop.drBottom + 0.5, `${cfg.name}: first dot must scroll back into view`);

        // Return to bottom so dots scroll down again, then verify manual scroll / hover protection.
        await page.evaluate(() => {
          const sc = document.querySelector("#v-duomu > .viewer");
          sc.scrollTop = sc.scrollHeight;
        });
        await page.waitForTimeout(150);
        if (!cfg.touch) await page.locator("#collie-rail-dots").hover();
        await page.evaluate(() => {
          const d = document.querySelector("#collie-rail-dots");
          d.scrollTop = 0;
          d.dispatchEvent(new Event("scroll"));
          const sc = document.querySelector("#v-duomu > .viewer");
          sc.dispatchEvent(new Event("scroll"));
        });
        await page.waitForTimeout(150);
        const manualScrollTop = await page.evaluate(() => document.querySelector("#collie-rail-dots").scrollTop);
        assert.equal(manualScrollTop, 0, `${cfg.name}: manual .tr-dots scroll must not be hijacked back to bottom`);
        if (!cfg.touch) await page.mouse.move(10, 10);
      }

      if (cfg.checkDesktopJump) {
        const jumpCenter = (g.jump.left + g.jump.right) / 2;
        const composerCenter = (g.composer.left + g.composer.right) / 2;
        assert.ok(Math.abs(jumpCenter - composerCenter) <= 2, `${cfg.name}: desktop #super-jump must stay centered (${jumpCenter} vs ${composerCenter})`);
        assert.ok(Math.abs(g.jump.width - 36) <= 1 && Math.abs(g.jump.height - 36) <= 1, `${cfg.name}: desktop #super-jump must stay 36x36 (got ${g.jump.width}x${g.jump.height})`);
      }

      if (cfg.checkSidebarToggle) {
        const toggle = page.locator("#v-duomu .sidebar-toggle");
        if (await toggle.isVisible()) {
          await toggle.click();
          await page.waitForTimeout(150);
          assertRailAndScrubBounds(await readMainGeometry(page), `${cfg.name} sidebar collapsed`);
          await toggle.click();
          await page.waitForTimeout(150);
          assertRailAndScrubBounds(await readMainGeometry(page), `${cfg.name} sidebar reopened`);
        }
      }

      if (cfg.checkPinnedExpand) {
        const pendingMain = page.locator("#pending-bar .pending-main");
        await pendingMain.click();
        await page.locator("#pending-list").waitFor({ state: "visible", timeout: 5000 });
        await page.waitForTimeout(150);
        const expanded = await readMainGeometry(page);
        assert.ok(expanded.pendingList, `${cfg.name}: #pending-list must open`);
        assertRailAndScrubBounds(expanded, `${cfg.name} pinned expanded`);
        await pendingMain.click();
        await page.locator("#pending-list").waitFor({ state: "hidden", timeout: 5000 });
        await page.waitForTimeout(150);
        const collapsed = await readMainGeometry(page);
        assertRailAndScrubBounds(collapsed, `${cfg.name} pinned collapsed`);
        assert.ok(collapsed.rail.height > expanded.rail.height, `${cfg.name}: rail should reclaim height after pinned list collapses`);
      }

      if (cfg.checkKeyboard) {
        // Simulate Android / visualViewport keyboard shrink (moderate + extreme cramped)
        await page.setViewportSize({ width: cfg.width, height: 500 });
        await page.waitForTimeout(150);
        assertRailAndScrubBounds(await readMainGeometry(page), `${cfg.name} keyboard open 500px`);
        await page.setViewportSize({ width: cfg.width, height: 400 });
        await page.waitForTimeout(150);
        assertRailAndScrubBounds(await readMainGeometry(page), `${cfg.name} keyboard cramped 400px`);
        await page.setViewportSize({ width: cfg.width, height: cfg.height });
        await page.waitForTimeout(150);
        const restored = await readMainGeometry(page);
        assert.ok(restored.rail && restored.dots, `${cfg.name}: rail and dots should restore after keyboard closes`);
        assertRailAndScrubBounds(restored, `${cfg.name} keyboard closed`);
      }

      assert.deepEqual(errors, [], `${cfg.name}: zero page errors`);
    });
  }

  await t.test("390-touch keyboard popup keeps mobile scrubber inside message area", async (st) => {
    const { page, errors } = await openPatchedDemo(st, { width: 390, height: 844, touch: true });
    await setupDenseComposerAndUnread(page);
    await page.setViewportSize({ width: 390, height: 520 });
    await page.waitForTimeout(150);
    assertRailAndScrubBounds(await readMainGeometry(page), "390-touch keyboard 520px");
    await page.setViewportSize({ width: 390, height: 844 });
    await page.waitForTimeout(150);
    assertRailAndScrubBounds(await readMainGeometry(page), "390-touch keyboard restored");
    assert.deepEqual(errors, [], "390-touch keyboard: zero page errors");
  });

  await t.test("pane and external query rails stay inside their viewer when composer grows", async (st) => {
    const { page, errors } = await openPatchedDemo(st, { width: 710, height: 780, touch: true, hash: "#/p/w3%3Ap1", enrich: false });
    await page.locator("#pane-rail").waitFor({ state: "visible", timeout: 10000 });
    // Expand pane composer to multiline + trigger lazy history index so rail has 39 dots
    await page.locator("#pane-rail .tr-dot").first().hover();
    await page.waitForFunction(() => document.querySelectorAll("#pane-rail .tr-dot").length >= 20, { timeout: 5000 }).catch(() => {});
    await page.mouse.move(10, 10);
    await page.evaluate(() => {
      const ta = document.querySelector("#detail textarea");
      if (ta) {
        ta.value = "行 1\n行 2\n行 3\n行 4\n行 5";
        ta.dispatchEvent(new Event("input", { bubbles: true }));
      }
      const v = document.querySelector("#viewer");
      if (v) v.scrollTop = v.scrollHeight;
    });
    await page.waitForTimeout(150);
    const paneGeo = await page.evaluate(() => {
      const detail = document.querySelector("#detail");
      const v = document.querySelector("#viewer").getBoundingClientRect();
      const rail = document.querySelector("#pane-rail");
      const r = rail.getBoundingClientRect();
      const dots = rail.querySelector(".tr-dots");
      const dr = dots.getBoundingClientRect();
      const lastDot = dots.querySelector(".tr-dot:last-of-type")?.getBoundingClientRect();
      return {
        vTop: v.top, vBottom: v.bottom, rTop: r.top, rBottom: r.bottom,
        drTop: dr.top, drBottom: dr.bottom,
        lastDotTop: lastDot?.top ?? 0, lastDotBottom: lastDot?.bottom ?? 0,
        detailHasBoundVar: !!(detail?.style.getPropertyValue("--rail-bound-mid") || detail?.style.getPropertyValue("--rail-bound-h")),
        railHasBoundVar: !!(rail?.style.getPropertyValue("--rail-bound-mid") && rail?.style.getPropertyValue("--rail-bound-h")),
      };
    });
    assert.ok(paneGeo.rTop >= paneGeo.vTop - 0.5 && paneGeo.rBottom <= paneGeo.vBottom + 0.5, `pane-rail escaped #viewer: ${JSON.stringify(paneGeo)}`);
    assert.equal(paneGeo.detailHasBoundVar, false, "pane-rail: --rail-bound-* must not be written on #detail");
    assert.equal(paneGeo.railHasBoundVar, true, "pane-rail: --rail-bound-* must be written on #pane-rail");
    assert.ok(paneGeo.lastDotTop >= paneGeo.drTop - 0.5 && paneGeo.lastDotBottom <= paneGeo.drBottom + 0.5, `pane-rail active last dot must be visible in .tr-dots: ${JSON.stringify(paneGeo)}`);
    assert.deepEqual(errors, [], "pane rail: zero page errors");
  });
});
