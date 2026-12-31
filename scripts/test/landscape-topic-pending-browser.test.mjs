// Browser regressions for landscape mobile filtered topic + pending list layout:
// - 844x390 and 667x375, unfiltered vs filtered, crew-strip on & off
// - 0 pending, 1 pending, and many pending items
// - many quick buttons in .prompt-buttons-dock
// - long topic name truncation with ellipsis
// - portrait <-> landscape rotation back and forth
// - soft keyboard open (iOS --vh shrink & Android short viewport)
// - zh & en, light & dark themes, 32-34px visual controls with 44px non-overlapping hit areas
import assert from "node:assert/strict";
import { existsSync, readFileSync, statSync } from "node:fs";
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

function makeDemoPatch({ pendingMode = "many", extraQuickButtons = 0, quickButtonCount = null, longTopic = false } = {}) {
  return `;(() => {
    const pendingMode = ${JSON.stringify(pendingMode)};
    const extraQuickButtons = ${JSON.stringify(extraQuickButtons)};
    const quickButtonCount = ${JSON.stringify(quickButtonCount)};
    const longTopic = ${JSON.stringify(longTopic)};
    const origFetch = window.fetch.bind(window);
    const iso = (m) => new Date(Date.now() - m * 60e3).toISOString();
    // Mix CJK with long ASCII segments so overflow/ellipsis holds even on hosts without Chinese fonts.
    const LONG_ZH = "订单分页与灰度发布-order-pagination-canary-rollout-verification-retry-policy-cross-device-sync-stability-audit-landscape-ellipsis-0123456789-超长话题名称验证用例";
    const LONG_EN = "Order pagination canary rollout end-to-end verification, retry policy, cross-device sync stability audit, and landscape truncation check ultra-long topic title";

    function patchSuper(data) {
      if (!data || typeof data !== "object") return data;
      const entries = Array.isArray(data.entries) ? data.entries.map((e) => ({ ...e })) : [];
      const topics = Array.isArray(data.topics) ? data.topics.map((t) => ({ ...t })) : [];
      let firstTopic = topics[0]?.name || "订单分页与发布";
      if (longTopic && topics[0]) {
        const lang = document.documentElement.dataset.lang || "zh";
        const renamed = lang === "en" ? LONG_EN : LONG_ZH;
        const oldName = topics[0].name;
        topics[0].name = renamed;
        for (const e of entries) {
          if (e.topic === oldName) e.topic = renamed;
        }
        firstTopic = renamed;
      }
      if (pendingMode === "zero") {
        return { ...data, topics, entries, pending: [], pinned: [], inbox_pending: [] };
      }
      if (pendingMode === "one") {
        const target = entries.find((e) => e.id) || { id: "e-one", role: "collie", at: iso(5), topic: firstTopic, text: "Single pending item", options: ["Approve", "Reject"] };
        if (!entries.includes(target)) entries.push(target);
        return {
          ...data,
          topics,
          entries,
          pending: [{ id: target.id, at: target.at || iso(5), summary: "Single pending decision waiting for review", options: ["Approve", "Reject"] }],
          pinned: [],
          inbox_pending: [],
        };
      }
      if (pendingMode === "many") {
        const basePending = Array.isArray(data.pending) ? data.pending.slice() : [];
        const extraPending = [];
        for (let i = 1; i <= 8; i++) {
          const id = "pend-extra-" + i;
          entries.push({
            id,
            role: "collie",
            at: iso(20 - i),
            topic: firstTopic,
            text: "Extra pending confirmation #" + i + " for landscape scroll check",
            options: ["Continue", "Cancel"],
          });
          extraPending.push({
            id,
            at: iso(20 - i),
            summary: "Pending item #" + i + " — verify visibility, scrolling, and clickability",
            options: ["Continue", "Cancel"],
          });
        }
        return { ...data, topics, entries, pending: [...basePending, ...extraPending] };
      }
      return { ...data, topics, entries };
    }

    function patchState(data) {
      if (!data || typeof data !== "object") return data;
      if (pendingMode === "zero" || pendingMode === "one") {
        const agents = Array.isArray(data.agents)
          ? data.agents.map((a) => (a.status === "blocked" ? { ...a, status: "idle" } : a))
          : data.agents;
        return { ...data, agents };
      }
      return data;
    }

    const origEmit = window.EventSource?.prototype?.emit;
    if (origEmit) {
      window.EventSource.prototype.emit = function(type, payload) {
        if (type === "super") return origEmit.call(this, type, patchSuper(payload));
        if (type === "state") return origEmit.call(this, type, patchState(payload));
        return origEmit.call(this, type, payload);
      };
    }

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
      if (url === "/api/state" && res.ok) {
        const json = await res.json();
        return new Response(JSON.stringify(patchState(json)), {
          status: res.status,
          headers: { "Content-Type": "application/json; charset=utf-8" },
        });
      }
      if ((quickButtonCount !== null || extraQuickButtons > 0) && url === "/api/prompt-buttons" && res.ok) {
        const json = await res.json();
        const icons = ["sparkles", "file-code", "clipboard-list", "terminal", "book-open", "globe", "pencil", "scroll-text", "text-search", "check"];
        const items = quickButtonCount !== null ? [] : (Array.isArray(json.items) ? json.items.slice() : []);
        const addCount = quickButtonCount !== null ? quickButtonCount : extraQuickButtons;
        for (let i = 0; i < addCount; i++) {
          items.push({
            id: "test-qb-" + i,
            enabled: true,
            label: "Quick " + (i + 1),
            icon: icons[i % icons.length],
            tone: "review",
            mode: "draft",
            mounts: { dock: "top" },
            prompt: "Run quick prompt #" + (i + 1),
          });
        }
        return new Response(JSON.stringify({ ...json, items }), {
          status: res.status,
          headers: { "Content-Type": "application/json; charset=utf-8" },
        });
      }
      return res;
    };
  })();`;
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

after(async () => { await browser?.close(); });

async function openMobileChat({
  width = 844,
  height = 390,
  lang = "zh",
  theme = "light",
  crewMobile = true,
  pendingMode = "many",
  extraQuickButtons = 0,
  quickButtonCount = null,
  longTopic = false,
  safeAreaInsets = null,
} = {}) {
  const context = await browser.newContext({
    viewport: { width, height },
    isMobile: true,
    hasTouch: true,
    deviceScaleFactor: 2,
    locale: lang === "en" ? "en-US" : "zh-CN",
    colorScheme: theme,
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  await context.addInitScript(({ lg, th, cm }) => {
    localStorage.setItem("duomu.theme", JSON.stringify(th));
    localStorage.removeItem("duomu.skin");
    localStorage.setItem("duomu.lang", JSON.stringify(lg));
    localStorage.setItem("duomu.crewStrip.mobile", JSON.stringify(cm));
  }, { lg: lang, th: theme, cm: crewMobile });
  const patch = makeDemoPatch({ pendingMode, extraQuickButtons, quickButtonCount, longTopic });
  await context.route("http://collie-test.local/**", (route) => {
    const rel = new URL(route.request().url()).pathname === "/" ? "/index.html" : new URL(route.request().url()).pathname;
    if (rel === "/demo.js") {
      return route.fulfill({ status: 200, contentType: MIME[".js"], body: origDemoJs + patch });
    }
    const full = path.join(demoDir, rel);
    if (!full.startsWith(demoDir) || !existsSync(full) || statSync(full).isDirectory()) {
      return route.fulfill({ status: 404, body: "not found" });
    }
    return route.fulfill({
      status: 200,
      contentType: MIME[path.extname(full)] || "application/octet-stream",
      body: rel === "/index.html" ? pageWithScripts(demoDir) : readFileSync(full),
    });
  });
  const errors = [];
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  page.on("pageerror", (err) => errors.push(err.message));
  if (safeAreaInsets) {
    const cdp = await context.newCDPSession(page);
    await cdp.send("Emulation.setSafeAreaInsetsOverride", { insets: safeAreaInsets });
  }
  await page.goto("http://collie-test.local/?clean#/duomu", { waitUntil: "networkidle" });
  await page.waitForSelector("#app:not([hidden])");
  await page.waitForSelector("#ptx-bar:not([hidden])");
  if (pendingMode !== "zero") await page.waitForSelector("#pending-wrap:not([hidden])");
  await page.waitForTimeout(150);
  return { context, page, errors };
}

async function assertFilteredLandscapeLayout(page, label, { expectPending = true, expectViewerMin = 95 } = {}) {
  const geom = await page.evaluate((withPending) => {
    const r = (sel) => {
      const el = document.querySelector(sel);
      if (!el) return null;
      const b = el.getBoundingClientRect();
      return {
        hidden: el.hidden,
        top: +b.top.toFixed(1),
        bottom: +b.bottom.toFixed(1),
        left: +b.left.toFixed(1),
        right: +b.right.toFixed(1),
        width: +b.width.toFixed(1),
        height: +b.height.toFixed(1),
      };
    };
    const hitProbe = (el) => {
      if (!el) return null;
      const b = el.getBoundingClientRect();
      if (b.width <= 0 || b.height <= 0) return null;
      const cx = Math.min(Math.max(b.left + b.width / 2, 1), innerWidth - 1);
      const cy = Math.min(Math.max(b.top + b.height / 2, 1), innerHeight - 1);
      const hitAt = (y) => {
        const yy = Math.min(Math.max(y, 1), innerHeight - 1);
        const h = document.elementFromPoint(cx, yy);
        return !!(h && (h === el || el.contains(h)));
      };
      // Measure actual vertical hit span by stepping up/down from center (handles ::before/::after touch expansion).
      let topY = cy;
      while (topY > 1 && hitAt(topY - 1)) topY -= 1;
      let botY = cy;
      while (botY < innerHeight - 1 && hitAt(botY + 1)) botY += 1;
      return {
        visualH: +b.height.toFixed(1),
        hitH: +(botY - topY + 1).toFixed(1),
        top: +b.top.toFixed(1),
        bottom: +b.bottom.toFixed(1),
        centerHitOk: hitAt(cy),
      };
    };
    const head = r("#v-duomu > .d-head");
    const viewer = r("#v-duomu > .viewer");
    const ptx = r("#ptx-bar");
    const note = r("#ptx-bar > .ptx-bar-note");
    const noteT = document.querySelector("#ptx-bar > .ptx-bar-note .ptx-bar-note-t");
    const noteTCS = noteT ? getComputedStyle(noteT) : null;
    const row = r("#ptx-bar > .ptx-bar-row");
    const pendingWrap = r("#pending-wrap");
    const pendingBar = r("#pending-bar");
    const cbox = r("#super-composer > .cbox");
    const topicDraft = r("#super-topic-draft");
    const dock = r("#super-composer > .cbox > .prompt-buttons-dock");
    const editor = r("#super-composer > .cbox > .composer-editor");
    const cbar = r("#super-composer > .cbox > .cbar");

    const targets = {};
    for (const [k, sel] of [
      ["readInPanel", "#ptx-bar .ptx-bar-note [data-pt-open]"],
      ["config", "#ptx-bar .ptx-bar-note [data-scope-sheet-open]"],
      ["closeTopic", "#ptx-bar .ptx-bar-note .pt-close-link"],
      ["activeChip", "#ptx-bar .ptx-chip.on"],
      ["eye", "#ptx-bar .ptx-eye"],
      ["more", "#ptx-bar .ptx-more"],
      ["firstQuickBtn", "#super-composer > .cbox > .prompt-buttons-dock [data-prompt-button]"],
      ["send", "#super-composer .send"],
    ]) {
      targets[k] = hitProbe(document.querySelector(sel));
    }
    if (withPending) targets.pendingMain = hitProbe(document.querySelector("#pending-bar .pending-main"));

    return {
      head,
      viewer,
      ptx,
      note,
      noteEllipsis: noteTCS ? { overflow: noteTCS.overflow, textOverflow: noteTCS.textOverflow, whiteSpace: noteTCS.whiteSpace } : null,
      row,
      pendingWrap,
      pendingBar,
      cbox,
      topicDraft,
      dock,
      editor,
      cbar,
      targets,
      overflowX: document.documentElement.scrollWidth > innerWidth + 1,
    };
  }, expectPending);

  assert.equal(geom.overflowX, false, `${label}: horizontal page overflow: ${JSON.stringify(geom)}`);
  assert.ok(geom.viewer.height >= expectViewerMin, `${label}: viewer too short (${geom.viewer.height}px < ${expectViewerMin}px): ${JSON.stringify(geom)}`);
  assert.ok(geom.ptx.height > 0 && geom.ptx.top >= geom.viewer.bottom - 1, `${label}: #ptx-bar lost its box: ${JSON.stringify(geom)}`);
  assert.ok(geom.note.height >= 44 && geom.note.height <= 48, `${label}: .ptx-bar-note wrapped or shrank: ${JSON.stringify(geom.note)}`);
  assert.deepEqual(geom.noteEllipsis, { overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }, `${label}: .ptx-bar-note-t missing ellipsis`);
  assert.ok(!geom.topicDraft.hidden && geom.topicDraft.height >= 24, `${label}: #super-topic-draft must remain visible: ${JSON.stringify(geom.topicDraft)}`);
  assert.ok(geom.topicDraft.bottom <= geom.editor.top + 1, `${label}: #super-topic-draft must sit above input row: ${JSON.stringify(geom)}`);
  if (geom.dock) {
    assert.ok(
      Math.abs((geom.dock.top + geom.dock.height / 2) - (geom.editor.top + geom.editor.height / 2)) <= 6,
      `${label}: .prompt-buttons-dock not inline with .composer-editor: ${JSON.stringify({ dock: geom.dock, editor: geom.editor, cbar: geom.cbar })}`,
    );
    assert.ok(
      Math.abs((geom.cbar.top + geom.cbar.height / 2) - (geom.editor.top + geom.editor.height / 2)) <= 6,
      `${label}: .cbar wrapped off the input row: ${JSON.stringify({ dock: geom.dock, editor: geom.editor, cbar: geom.cbar })}`,
    );
  }
  if (expectPending) {
    assert.ok(geom.row.right <= geom.pendingBar.left - 4, `${label}: topic row overlaps pending bar: ${JSON.stringify({ row: geom.row, pendingBar: geom.pendingBar })}`);
    assert.ok(
      Math.abs((geom.row.top + geom.row.height / 2) - (geom.pendingBar.top + geom.pendingBar.height / 2)) <= 4,
      `${label}: topic row and pending bar not aligned on row 2: ${JSON.stringify({ row: geom.row, pendingBar: geom.pendingBar })}`,
    );
    assert.ok(geom.pendingBar.top >= geom.note.bottom, `${label}: pending bar overlaps filter note: ${JSON.stringify({ note: geom.note, pendingBar: geom.pendingBar })}`);
  } else {
    assert.ok(geom.pendingWrap.hidden, `${label}: expected #pending-wrap hidden for 0 pending`);
    assert.ok(geom.row.width >= geom.ptx.width - 2, `${label}: topic row did not use full width when pending hidden: ${JSON.stringify({ ptx: geom.ptx, row: geom.row })}`);
  }
  for (const [name, t] of Object.entries(geom.targets)) {
    if (!t) continue;
    assert.ok(t.centerHitOk, `${label}: control ${name} occluded / stolen click: ${JSON.stringify(t)}`);
    const minHit = name === "closeTopic" ? 42 : 44;
    assert.ok(t.hitH >= minHit, `${label}: touch hit height for ${name} < ${minHit}px: ${JSON.stringify(t)}`);
  }
  return geom;
}

async function assertOpenPendingList(page, label, { expectScrollable = true } = {}) {
  const m = await page.evaluate(() => {
    const hd = document.querySelector("#v-duomu > .d-head").getBoundingClientRect();
    const hsEl = document.querySelector("#duomu-hdr-slots .hs-trigger");
    const hs = hsEl ? hsEl.getBoundingClientRect() : null;
    const ptx = document.querySelector("#ptx-bar").getBoundingClientRect();
    const list = document.querySelector("#pending-list");
    const lr = list.getBoundingClientRect();
    const firstRow = list.querySelector(".pending-item");
    const firstBtn = list.querySelector(".pending-item .pending-jump");
    const rowR = firstRow ? firstRow.getBoundingClientRect() : null;
    const fr = firstBtn ? firstBtn.getBoundingClientRect() : null;
    const firstHit = fr ? document.elementFromPoint(fr.left + Math.min(40, fr.width / 2), fr.top + fr.height / 2) : null;
    const hsHit = hs && hs.width > 0 ? document.elementFromPoint(hs.left + hs.width / 2, hs.top + hs.height / 2) : null;
    const firstSum = list.querySelector(".pending-item .pending-sum");
    return {
      headGap: +(lr.top - hd.bottom).toFixed(1),
      ptxGap: +(ptx.top - lr.bottom).toFixed(1),
      listHeight: +lr.height.toFixed(1),
      clientHeight: list.clientHeight,
      scrollHeight: list.scrollHeight,
      firstItemHeight: rowR ? +rowR.height.toFixed(1) : 0,
      firstInBox: !!(fr && fr.top >= lr.top - 1 && fr.bottom <= lr.bottom + 1),
      firstHitOk: !!(firstHit && firstBtn && (firstHit === firstBtn || firstBtn.contains(firstHit))),
      firstSumWidth: firstSum ? firstSum.clientWidth : 0,
      hsHitOk: !hs || hs.width === 0 || !!hsHit?.closest?.(".hs-trigger"),
    };
  });
  assert.ok(m.headGap >= 4, `${label}: pending list overlaps header: ${JSON.stringify(m)}`);
  assert.ok(m.ptxGap >= 4, `${label}: pending list overlaps #ptx-bar: ${JSON.stringify(m)}`);
  assert.ok(m.listHeight >= 76, `${label}: pending list too short (${m.listHeight}px): ${JSON.stringify(m)}`);
  assert.ok(m.firstItemHeight >= 44 && m.firstInBox && m.firstHitOk, `${label}: first item unusable: ${JSON.stringify(m)}`);
  assert.ok(m.firstSumWidth > 100, `${label}: first item summary clipped: ${JSON.stringify(m)}`);
  assert.ok(m.hsHitOk, `${label}: usage trigger occluded: ${JSON.stringify(m)}`);
  if (expectScrollable) {
    assert.ok(m.scrollHeight > m.clientHeight + 20, `${label}: expected scrollable list: ${JSON.stringify(m)}`);
    const scrolled = await page.evaluate(() => {
      const list = document.querySelector("#pending-list");
      list.scrollTop = list.scrollHeight;
      const lr = list.getBoundingClientRect();
      const items = list.querySelectorAll(".pending-item .pending-jump");
      const last = items[items.length - 1];
      const r = last.getBoundingClientRect();
      const hit = document.elementFromPoint(r.left + Math.min(40, r.width / 2), r.top + r.height / 2);
      return {
        scrollTop: list.scrollTop,
        inBox: r.top >= lr.top - 1 && r.bottom <= lr.bottom + 1,
        hitOk: !!(hit && (hit === last || last.contains(hit))),
      };
    });
    assert.ok(scrolled.scrollTop > 20 && scrolled.inBox && scrolled.hitOk, `${label}: scrolled last item not clickable: ${JSON.stringify(scrolled)}`);
    await page.evaluate(() => { document.querySelector("#pending-list").scrollTop = 0; });
  }
  return m;
}

for (const [width, height] of [[844, 390], [667, 375]]) {
  for (const [lang, theme] of [["zh", "light"], ["en", "dark"]]) {
    test(`${width}x${height} (${lang}/${theme}): many pending items stay visible, scrollable, and clickable before & after topic filter`, async () => {
      for (const crewMobile of [true, false]) {
        const { context, page, errors } = await openMobileChat({ width, height, lang, theme, crewMobile, pendingMode: "many" });
        try {
          const tag = `${width}x${height}/${lang}/${theme}/crew=${crewMobile}`;
          await page.locator("#pending-bar [data-toggle-pending]").click();
          await page.locator("#pending-list:not([hidden])").waitFor({ state: "visible" });
          await assertOpenPendingList(page, `${tag}/unfiltered`, { expectScrollable: true });
          await page.locator("#pending-bar [data-toggle-pending]").click();
          await page.locator("#pending-list").waitFor({ state: "hidden" });

          await page.locator("#ptx-bar .ptx-chip").first().click();
          await page.locator("#ptx-bar .ptx-bar-note").waitFor({ state: "visible" });
          await page.waitForTimeout(120);
          const minViewer = crewMobile ? (height >= 390 ? 105 : 90) : (height >= 390 ? 140 : 125);
          await assertFilteredLandscapeLayout(page, `${tag}/filtered`, { expectPending: true, expectViewerMin: minViewer });

          await page.locator("#pending-bar [data-toggle-pending]").click();
          await page.locator("#pending-list:not([hidden])").waitFor({ state: "visible" });
          await assertOpenPendingList(page, `${tag}/filtered-open`, { expectScrollable: true });
          await page.locator("#pending-list .pending-item .pending-jump").first().click();
          await page.locator("#pending-list").waitFor({ state: "hidden" });
          assert.deepEqual(errors, [], `${tag}: zero pageerror`);
        } finally {
          await context.close();
        }
      }
    });
  }
}

test("844x390 & 667x375: 0 pending items and 1 pending item work cleanly when filtered", async () => {
  for (const [width, height] of [[844, 390], [667, 375]]) {
    {
      const { context, page, errors } = await openMobileChat({ width, height, lang: "zh", crewMobile: true, pendingMode: "zero" });
      try {
        await page.locator("#ptx-bar .ptx-chip").first().click();
        await page.locator("#ptx-bar .ptx-bar-note").waitFor({ state: "visible" });
        await page.waitForTimeout(120);
        await assertFilteredLandscapeLayout(page, `${width}x${height}/zero-pending`, {
          expectPending: false,
          expectViewerMin: height >= 390 ? 105 : 90,
        });
        assert.deepEqual(errors, [], "zero pageerror");
      } finally {
        await context.close();
      }
    }
    {
      const { context, page, errors } = await openMobileChat({ width, height, lang: "en", crewMobile: true, pendingMode: "one" });
      try {
        await page.locator("#ptx-bar .ptx-chip").first().click();
        await page.locator("#ptx-bar .ptx-bar-note").waitFor({ state: "visible" });
        await page.waitForTimeout(120);
        await assertFilteredLandscapeLayout(page, `${width}x${height}/one-pending`, {
          expectPending: true,
          expectViewerMin: height >= 390 ? 105 : 90,
        });
        const directJump = page.locator("#pending-bar [data-goto-pending]");
        await directJump.waitFor({ state: "visible" });
        await directJump.click();
        assert.deepEqual(errors, [], "zero pageerror");
      } finally {
        await context.close();
      }
    }
  }
});

test("many quick buttons and long topic names truncate cleanly without breaking the input row", async () => {
  for (const [width, height, lang] of [[844, 390, "zh"], [667, 375, "en"]]) {
    const { context, page, errors } = await openMobileChat({
      width,
      height,
      lang,
      crewMobile: true,
      pendingMode: "many",
      extraQuickButtons: 10,
      longTopic: true,
    });
    try {
      await page.locator("#ptx-bar .ptx-chip").first().click();
      await page.locator("#ptx-bar .ptx-bar-note").waitFor({ state: "visible" });
      await page.waitForTimeout(150);
      await assertFilteredLandscapeLayout(page, `${width}x${height}/${lang}/many-qb-long-topic`, {
        expectPending: true,
        expectViewerMin: height >= 390 ? 105 : 90,
      });
      const detail = await page.evaluate(() => {
        const dock = document.querySelector("#super-composer > .cbox > .prompt-buttons-dock");
        const dockRect = dock.getBoundingClientRect();
        const btns = [...dock.querySelectorAll("[data-prompt-button], .pb-overflow-btn")];
        const noteT = document.querySelector("#ptx-bar > .ptx-bar-note .ptx-bar-note-t");
        const chipX = document.querySelector("#ptx-bar .ptx-chip.on .ptx-chip-x");
        const chips = document.querySelector("#ptx-bar .ptx-chips").getBoundingClientRect();
        const chipXR = chipX ? chipX.getBoundingClientRect() : null;
        return {
          btnCount: btns.length,
          dockScrolls: dock.scrollWidth > dock.clientWidth,
          dockSingleRow: dockRect.height <= 48,
          noteTruncated: noteT.scrollWidth > noteT.clientWidth,
          chipXVisible: !!(chipXR && chipXR.left >= chips.left - 1 && chipXR.right <= chips.right + 1),
        };
      });
      assert.ok(detail.btnCount >= 5, `expected >=5 dock buttons: ${JSON.stringify(detail)}`);
      assert.ok(detail.dockSingleRow && detail.dockScrolls, `quick buttons dock must scroll on one line: ${JSON.stringify(detail)}`);
      assert.ok(detail.noteTruncated, `long topic note should truncate with ellipsis: ${JSON.stringify(detail)}`);
      assert.ok(detail.chipXVisible, `selected long topic chip clear mark should remain visible: ${JSON.stringify(detail)}`);
      assert.deepEqual(errors, [], "zero pageerror");
    } finally {
      await context.close();
    }
  }
});

test("portrait <-> landscape rotation and soft keyboard open keep filtered layout intact", async () => {
  const { context, page, errors } = await openMobileChat({ width: 390, height: 844, lang: "zh", crewMobile: true, pendingMode: "many" });
  try {
    await page.locator("#ptx-bar .ptx-chip").first().click();
    await page.locator("#ptx-bar .ptx-bar-note").waitFor({ state: "visible" });
    await page.waitForTimeout(100);

    await page.setViewportSize({ width: 844, height: 390 });
    await page.waitForTimeout(180);
    await assertFilteredLandscapeLayout(page, "rotate-1-landscape", { expectPending: true, expectViewerMin: 105 });
    await page.locator("#pending-bar [data-toggle-pending]").click();
    await page.locator("#pending-list:not([hidden])").waitFor({ state: "visible" });
    await assertOpenPendingList(page, "rotate-1-pending-open", { expectScrollable: true });
    await page.locator("#pending-bar [data-toggle-pending]").click();

    await page.setViewportSize({ width: 390, height: 844 });
    await page.waitForTimeout(180);
    const portraitStacked = await page.evaluate(() => {
      const ptx = document.querySelector("#ptx-bar").getBoundingClientRect();
      const pb = document.querySelector("#pending-bar").getBoundingClientRect();
      return { ptxBottom: +ptx.bottom.toFixed(1), pbTop: +pb.top.toFixed(1) };
    });
    assert.ok(portraitStacked.pbTop >= portraitStacked.ptxBottom - 1, `portrait should stack #ptx-bar above #pending-bar: ${JSON.stringify(portraitStacked)}`);

    await page.setViewportSize({ width: 844, height: 390 });
    await page.waitForTimeout(180);
    await assertFilteredLandscapeLayout(page, "rotate-2-landscape", { expectPending: true, expectViewerMin: 105 });

    // Soft keyboard open in landscape (simulate iOS visualViewport shrink + focus)
    await page.locator("#super-input").focus();
    await page.evaluate(() => {
      document.documentElement.classList.add("kb-open");
      document.documentElement.style.setProperty("--vh", "190px");
      window.dispatchEvent(new Event("resize"));
    });
    await page.waitForTimeout(150);
    const kbState = await page.evaluate(() => {
      const ptxCS = getComputedStyle(document.querySelector("#ptx-bar"));
      const pbCS = getComputedStyle(document.querySelector("#pending-wrap"));
      const cbox = document.querySelector("#super-composer > .cbox").getBoundingClientRect();
      const draft = document.querySelector("#super-topic-draft").getBoundingClientRect();
      const editor = document.querySelector("#super-composer > .cbox > .composer-editor").getBoundingClientRect();
      const send = document.querySelector("#super-composer .send").getBoundingClientRect();
      return {
        ptxHidden: ptxCS.display === "none",
        pbHidden: pbCS.display === "none",
        draftAboveEditor: draft.bottom <= editor.top + 1,
        sendInside: send.bottom <= 195 && send.right <= 844,
        cboxH: +cbox.height.toFixed(1),
      };
    });
    assert.ok(kbState.ptxHidden && kbState.pbHidden && kbState.draftAboveEditor && kbState.sendInside, `kb-open broken: ${JSON.stringify(kbState)}`);

    await page.evaluate(() => {
      document.querySelector("#super-input").blur();
      document.documentElement.classList.remove("kb-open");
      document.documentElement.style.setProperty("--vh", "390px");
      window.dispatchEvent(new Event("resize"));
    });
    await page.waitForTimeout(180);
    await assertFilteredLandscapeLayout(page, "after-kb-close", { expectPending: true, expectViewerMin: 105 });
    assert.deepEqual(errors, [], "zero pageerror");
  } finally {
    await context.close();
  }
});

test("notched small landscape (812x375 & 740x360) with 3/5/7/10 quick buttons keeps input single-row and pending list visible", async () => {
  const cases = [
    { width: 812, height: 375, insets: { top: 0, bottom: 21, left: 44, right: 44 }, minListH: 72, lang: "zh" },
    { width: 740, height: 360, insets: { top: 0, bottom: 21, left: 44, right: 44 }, minListH: 56, lang: "zh" },
    { width: 740, height: 360, insets: { top: 0, bottom: 21, left: 59, right: 59 }, minListH: 56, lang: "en", counts: [7, 10] },
  ];
  for (const tc of cases) {
    for (const quickButtonCount of tc.counts || [3, 5, 7, 10]) {
      const { context, page, errors } = await openMobileChat({
        width: tc.width,
        height: tc.height,
        lang: tc.lang,
        crewMobile: true,
        pendingMode: "many",
        quickButtonCount,
        safeAreaInsets: tc.insets,
      });
      try {
        const tag = `${tc.width}x${tc.height}/safe=${tc.insets.left}/${tc.lang}/btns=${quickButtonCount}`;
        await page.locator("#ptx-bar .ptx-chip").first().click();
        await page.locator("#ptx-bar .ptx-bar-note").waitFor({ state: "visible" });
        await page.waitForTimeout(120);
        await page.locator("#pending-bar [data-toggle-pending]").click();
        await page.locator("#pending-list:not([hidden])").waitFor({ state: "visible" });
        await page.waitForTimeout(80);
        const m = await page.evaluate(() => {
          const hd = document.querySelector("#v-duomu > .d-head").getBoundingClientRect();
          const ptx = document.querySelector("#ptx-bar").getBoundingClientRect();
          const cbox = document.querySelector("#super-composer > .cbox");
          const dock = cbox.querySelector(".prompt-buttons-dock").getBoundingClientRect();
          const ed = cbox.querySelector(".composer-editor").getBoundingClientRect();
          const cbar = cbox.querySelector(".cbar").getBoundingClientRect();
          const list = document.querySelector("#pending-list");
          const lr = list.getBoundingClientRect();
          const firstRow = list.querySelector(".pending-item");
          const firstBtn = list.querySelector(".pending-item .pending-jump");
          const dockEl = cbox.querySelector(".prompt-buttons-dock");
          const ovBtn = dockEl.querySelector(".pb-overflow-btn");
          const ovR = ovBtn ? ovBtn.getBoundingClientRect() : null;
          const ovHit = ovR ? document.elementFromPoint(ovR.left + ovR.width / 2, ovR.top + ovR.height / 2) : null;
          const rowR = firstRow ? firstRow.getBoundingClientRect() : null;
          const fr = firstBtn ? firstBtn.getBoundingClientRect() : null;
          const visH = fr ? +(Math.min(fr.bottom, lr.bottom) - Math.max(fr.top, lr.top)).toFixed(1) : 0;
          const hitY = fr ? (Math.max(fr.top, lr.top) + Math.min(fr.bottom, lr.bottom)) / 2 : 0;
          const firstHit = fr && visH > 0 ? document.elementFromPoint(fr.left + Math.min(40, fr.width / 2), hitY) : null;
          let scrolledInBox = false;
          if (firstRow && firstBtn) {
            firstRow.scrollIntoView({ block: "nearest" });
            const fr2 = firstBtn.getBoundingClientRect();
            scrolledInBox = fr2.top >= lr.top - 1 && fr2.bottom <= lr.bottom + 1;
            list.scrollTop = 0;
          }
          return {
            sameRow: Math.abs(dock.top - ed.top) <= 8 && Math.abs(ed.top - cbar.top) <= 8,
            cboxH: +cbox.getBoundingClientRect().height.toFixed(1),
            edW: +ed.width.toFixed(1),
            headGap: +(lr.top - hd.bottom).toFixed(1),
            ptxGap: +(ptx.top - lr.bottom).toFixed(1),
            listHeight: +lr.height.toFixed(1),
            firstItemHeight: rowR ? +rowR.height.toFixed(1) : 0,
            firstVisibleH: visH,
            scrolledInBox,
            firstHitOk: !!(firstHit && firstBtn && (firstHit === firstBtn || firstBtn.contains(firstHit))),
            hasOverflowBtn: !!ovBtn,
            ovVisibleInDock: !ovR || (ovR.left >= dock.left - 1 && ovR.right <= dock.right + 1),
            ovHitOk: !ovBtn || !!(ovHit && (ovHit === ovBtn || ovBtn.contains(ovHit))),
          };
        });
        assert.ok(m.sameRow, `${tag}: input row wrapped onto 2 lines: ${JSON.stringify(m)}`);
        assert.ok(m.headGap >= 4, `${tag}: pending list overlaps header: ${JSON.stringify(m)}`);
        assert.ok(m.ptxGap >= 4, `${tag}: pending list overlaps #ptx-bar: ${JSON.stringify(m)}`);
        assert.ok(m.listHeight >= tc.minListH, `${tag}: pending list too short (${m.listHeight}px < ${tc.minListH}px): ${JSON.stringify(m)}`);
        assert.ok(m.firstItemHeight >= 44 && m.firstVisibleH >= 24 && m.scrolledInBox && m.firstHitOk, `${tag}: first pending row unusable: ${JSON.stringify(m)}`);
        if (m.hasOverflowBtn) {
          assert.ok(m.ovVisibleInDock && m.ovHitOk, `${tag}: +N overflow button scrolled out of view or unclickable: ${JSON.stringify(m)}`);
        }
        assert.deepEqual(errors, [], `${tag}: zero pageerror`);
      } finally {
        await context.close();
      }
    }
  }
});

test("visible #notify-stash-wrap does not push #pending-list onto the header in filtered landscape", async () => {
  for (const [width, height, crewMobile] of [[844, 390, true], [844, 390, false]]) {
    const { context, page, errors } = await openMobileChat({ width, height, lang: "zh", crewMobile, pendingMode: "many" });
    try {
      const tag = `notify-stash/${width}x${height}/crew=${crewMobile}`;
      await page.locator("#ptx-bar .ptx-chip").first().click();
      await page.locator("#ptx-bar .ptx-bar-note").waitFor({ state: "visible" });
      await page.evaluate(() => {
        const wrap = document.querySelector("#notify-stash-wrap");
        const bar = document.querySelector("#notify-stash-bar");
        wrap.hidden = false;
        bar.innerHTML = `<button type="button" class="pending-main" data-toggle-notify-stash aria-expanded="false"><span class="pending-dot"></span><span class="pending-label">后台通知</span><span class="pending-num">2</span></button>`;
        window.dispatchEvent(new Event("resize"));
      });
      await page.waitForTimeout(150);
      await page.locator("#pending-bar [data-toggle-pending]").click();
      await page.locator("#pending-list:not([hidden])").waitFor({ state: "visible" });
      await page.waitForTimeout(80);
      const m = await page.evaluate(() => {
        const hd = document.querySelector("#v-duomu > .d-head").getBoundingClientRect();
        const ns = document.querySelector("#notify-stash-wrap").getBoundingClientRect();
        const list = document.querySelector("#pending-list");
        const lr = list.getBoundingClientRect();
        const firstRow = list.querySelector(".pending-item");
        const firstBtn = list.querySelector(".pending-item .pending-jump");
        const fr = firstBtn ? firstBtn.getBoundingClientRect() : null;
        const visH = fr ? +(Math.min(fr.bottom, lr.bottom) - Math.max(fr.top, lr.top)).toFixed(1) : 0;
        const hitY = fr ? (Math.max(fr.top, lr.top) + Math.min(fr.bottom, lr.bottom)) / 2 : 0;
        const firstHit = fr && visH > 0 ? document.elementFromPoint(fr.left + Math.min(40, fr.width / 2), hitY) : null;
        let scrolledInBox = false;
        if (firstRow && firstBtn) {
          firstRow.scrollIntoView({ block: "nearest" });
          const fr2 = firstBtn.getBoundingClientRect();
          scrolledInBox = fr2.top >= lr.top - 1 && fr2.bottom <= lr.bottom + 1;
          list.scrollTop = 0;
        }
        return {
          headGap: +(lr.top - hd.bottom).toFixed(1),
          nsGap: +(ns.top - lr.bottom).toFixed(1),
          listHeight: +lr.height.toFixed(1),
          firstVisibleH: visH,
          scrolledInBox,
          firstHitOk: !!(firstHit && firstBtn && (firstHit === firstBtn || firstBtn.contains(firstHit))),
        };
      });
      assert.ok(m.headGap >= 4, `${tag}: pending list overlaps header: ${JSON.stringify(m)}`);
      assert.ok(m.nsGap >= 4, `${tag}: pending list overlaps #notify-stash-wrap: ${JSON.stringify(m)}`);
      assert.ok(m.listHeight >= 44, `${tag}: pending list too short (${m.listHeight}px): ${JSON.stringify(m)}`);
      assert.ok(m.firstVisibleH >= 24 && m.scrolledInBox && m.firstHitOk, `${tag}: first item unusable: ${JSON.stringify(m)}`);
      // Confirm 20 repeated topic-panel opens never trigger a collapse loop in filtered landscape.
      await page.locator("#pending-bar [data-toggle-pending]").click();
      const topicHeights = [];
      for (let i = 0; i < 20; i++) {
        await page.evaluate(() => document.querySelector("#ptx-bar .ptx-more").click());
        await page.waitForTimeout(20);
        const th = await page.evaluate(() => +document.querySelector("#ptx-bar .ptx-bar-panel").getBoundingClientRect().height.toFixed(1));
        topicHeights.push(th);
        await page.evaluate(() => document.querySelector("#ptx-bar .ptx-more").click());
        await page.waitForTimeout(15);
      }
      assert.equal(Math.min(...topicHeights), Math.max(...topicHeights), `${tag}: filtered landscape topic panel height drifted across 20 opens: ${JSON.stringify(topicHeights)}`);
      assert.ok(Math.min(...topicHeights) >= 44, `${tag}: filtered landscape topic panel collapsed: ${JSON.stringify(topicHeights)}`);
      assert.deepEqual(errors, [], `${tag}: zero pageerror`);
    } finally {
      await context.close();
    }
  }
});

test("visible #notify-stash-wrap keeps topic panel and pending list identical to main across portrait, foldable, tablet, desktop, and unfiltered landscape (20x repeats)", async () => {
  const cases = [
    { name: "portrait-390x844-filtered", width: 390, height: 844, touch: true, filter: true, expectTopicMin: 330, expectPendingMin: 270 },
    { name: "portrait-390x664-filtered", width: 390, height: 664, touch: true, filter: true, expectTopicMin: 165, expectPendingMin: 118 },
    { name: "foldable-709x844-filtered", width: 709, height: 844, touch: true, filter: true, expectTopicMin: 330, expectPendingMin: 270 },
    { name: "foldable-820x844-filtered", width: 820, height: 844, touch: true, filter: true, expectTopicMin: 298, expectPendingMin: 270 },
    { name: "tablet-1024x768-filtered", width: 1024, height: 768, touch: true, filter: true, expectTopicMin: 298, expectPendingMin: 270 },
    { name: "desktop-1440x900-filtered", width: 1440, height: 900, touch: false, filter: true, expectTopicMin: 298, expectPendingMin: 214 },
    { name: "landscape-844x390-unfiltered", width: 844, height: 390, touch: true, filter: false, expectTopicMin: 160, expectPendingMin: 146 },
  ];
  for (const tc of cases) {
    const context = await browser.newContext({
      viewport: { width: tc.width, height: tc.height },
      isMobile: tc.touch,
      hasTouch: tc.touch,
      deviceScaleFactor: tc.touch ? 2 : 1,
      locale: "zh-CN",
      colorScheme: "light",
      serviceWorkers: "block",
      reducedMotion: "reduce",
    });
    try {
      await context.addInitScript(() => {
        localStorage.setItem("duomu.theme", JSON.stringify("light"));
        localStorage.removeItem("duomu.skin");
        localStorage.setItem("duomu.lang", JSON.stringify("zh"));
        localStorage.setItem("duomu.crewStrip.mobile", JSON.stringify(true));
      });
      await context.route("http://collie-test.local/**", (route) => {
        const rel = new URL(route.request().url()).pathname === "/" ? "/index.html" : new URL(route.request().url()).pathname;
        const full = path.join(demoDir, rel);
        if (!full.startsWith(demoDir) || !existsSync(full) || statSync(full).isDirectory()) {
          return route.fulfill({ status: 404, body: "not found" });
        }
        return route.fulfill({
          status: 200,
          contentType: MIME[path.extname(full)] || "application/octet-stream",
          body: rel === "/index.html" ? pageWithScripts(demoDir) : readFileSync(full),
        });
      });
      const errors = [];
      const page = await context.newPage();
      page.setDefaultTimeout(8000);
      page.on("pageerror", (err) => errors.push(err.message));
      await page.goto("http://collie-test.local/?clean#/duomu", { waitUntil: "networkidle" });
      await page.waitForSelector("#ptx-bar:not([hidden])");
      if (tc.filter) {
        await page.locator("#ptx-bar .ptx-chip").first().click();
        await page.locator("#ptx-bar .ptx-bar-note").waitFor({ state: "visible" });
      }
      await page.evaluate(() => {
        const wrap = document.querySelector("#notify-stash-wrap");
        const bar = document.querySelector("#notify-stash-bar");
        wrap.hidden = false;
        bar.innerHTML = `<button type="button" class="pending-main" data-toggle-notify-stash aria-expanded="false"><span class="pending-dot"></span><span class="pending-label">后台通知</span><span class="pending-num">2</span></button>`;
        window.dispatchEvent(new Event("resize"));
      });
      await page.waitForTimeout(120);

      const topicHeights = [];
      for (let i = 0; i < 20; i++) {
        await page.evaluate(() => document.querySelector("#ptx-bar .ptx-more").click());
        await page.waitForTimeout(25);
        const th = await page.evaluate(() => {
          const p = document.querySelector("#ptx-bar .ptx-bar-panel");
          return p ? +p.getBoundingClientRect().height.toFixed(1) : 0;
        });
        topicHeights.push(th);
        await page.evaluate(() => document.querySelector("#ptx-bar .ptx-more").click());
        await page.waitForTimeout(15);
      }
      const topicMin = Math.min(...topicHeights);
      const topicMax = Math.max(...topicHeights);
      assert.ok(topicMin >= tc.expectTopicMin, `${tc.name}: topic panel collapsed across 20 opens (min=${topicMin}, max=${topicMax}, expect>=${tc.expectTopicMin})`);

      await page.evaluate(() => document.querySelector("#pending-bar [data-toggle-pending]").click());
      await page.waitForTimeout(60);
      const pendingH = await page.evaluate(() => +document.querySelector("#pending-list").getBoundingClientRect().height.toFixed(1));
      assert.ok(pendingH >= tc.expectPendingMin, `${tc.name}: pending list shrank with #notify-stash-wrap (got=${pendingH}, expect>=${tc.expectPendingMin})`);
      assert.deepEqual(errors, [], `${tc.name}: zero pageerror`);
    } finally {
      await context.close();
    }
  }
});
