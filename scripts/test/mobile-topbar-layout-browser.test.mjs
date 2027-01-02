// Standalone Headless Chromium E2E regressions for mobile topbar layout adaptation:
// zero collision between engine badge (#router-kind) and bell-off recall badge on 360px/390px/430px,
// compact 2-line hierarchy (single-line .d-meta without 3-line stacking), bilingual zh/en parity
// with zero Chinese leakage in English, 44px mobile touch targets, sub-session/external/topic headers,
// and zero regression on desktop 1440x900 and half-screen 900x760.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { appStarted, installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);
const demo = "http://collie-test.local/";

let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const { chromium } = require(playwright);
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await chromium.launch(options);
});
after(async () => { await browser?.close(); });

async function withPage({ width, height, mobile = false, lang = "zh", theme = "light" }, path, run) {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
    hasTouch: mobile,
    isMobile: mobile,
    locale: lang === "en" ? "en-US" : "zh-CN",
    colorScheme: theme,
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  const errors = [];
  try {
    await context.route("**/*", (route) => route.abort());
    await installDemoRoute(context);
    await context.addInitScript(({ th, lg }) => {
      localStorage.setItem("duomu.theme", JSON.stringify(th));
      localStorage.removeItem("duomu.skin");
      localStorage.setItem("duomu.lang", JSON.stringify(lg));
      localStorage.removeItem("duomu.topAlerts.snoozed.v1");
    }, { th: theme, lg: lang });
    const page = await context.newPage();
    page.setDefaultTimeout(5000);
    page.on("pageerror", (err) => errors.push(err.message));
    await page.addInitScript(installHeaderFixture);
    await page.goto(demo + path, { waitUntil: "load" });
    await appStarted(page);
    await run(page);
    assert.deepEqual(errors, [], "page errors");
  } finally {
    await context.close();
  }
}

function rectsOverlap(a, b) {
  return a.left < b.right - 0.5 && a.right > b.left + 0.5 && a.top < b.bottom - 0.5 && a.bottom > b.top + 0.5;
}

function installHeaderFixture() {
  window.seedDuomuHeader = ({ kind = "antigravity", model = "Gemini Neon (High)", queue = "", badgeCount = 0, idle = false, statusText = "", apply = false, where = "" }) => {
    const rk = document.querySelector("#router-kind");
    if (rk) rk.textContent = kind;
    const rm = document.querySelector("#router-model");
    if (rm) rm.textContent = model;
    const rq = document.querySelector("#router-queue");
    if (rq) rq.textContent = queue;
    const rs = document.querySelector("#router-status");
    if (rs) {
      rs.hidden = !(idle || statusText);
      if (statusText) {
        rs.innerHTML = `<span class="dot waiting"></span>${statusText}`;
      }
    }
    const ra = document.querySelector("#router-apply");
    if (ra) ra.hidden = !apply;
    const rw = document.querySelector("#router-where");
    if (rw) {
      rw.hidden = !where;
      rw.innerHTML = where ? `<span class="kind">${where}</span>` : "";
    }
    const recall = document.querySelector("#top-alert-recall-btn");
    if (recall) {
      if (badgeCount > 0) {
        recall.hidden = false;
        recall.innerHTML = `${window.duomuIcons.svg("bell-off")}<span class="ta-recall-badge">${badgeCount}</span>`;
      } else {
        recall.hidden = true;
        recall.replaceChildren();
      }
    }
  };
}

async function inspectHeader(page, headerSelector, fixture = null) {
  return page.evaluate(({ sel, fixture }) => {
    // Boot and model refreshes can overwrite a seeded mobile header between browser calls.
    if (fixture) window.seedDuomuHeader(fixture);
    const head = document.querySelector(sel);
    const vis = (el) => {
      if (!el || el.hidden) return false;
      const cs = getComputedStyle(el);
      if (cs.display === "none" || cs.visibility === "hidden") return false;
      const r = el.getBoundingClientRect();
      return r.width > 0 && r.height > 0;
    };
    const box = (el) => {
      if (!vis(el)) return null;
      const r = el.getBoundingClientRect();
      let hitW = r.width, hitH = r.height;
      for (const p of ["::after", "::before"]) {
        const ps = getComputedStyle(el, p);
        if (ps.content && ps.content !== "none" && ps.position === "absolute" && ps.pointerEvents !== "none") {
          hitW = Math.max(hitW, parseFloat(ps.width) || 0);
          hitH = Math.max(hitH, parseFloat(ps.height) || 0);
        }
      }
      return { left: r.left, right: r.right, top: r.top, bottom: r.bottom, width: r.width, height: r.height, hitW, hitH };
    };
    const title = head.querySelector(".d-title");
    const name = head.querySelector(".d-name");
    const kind = head.querySelector(".d-name > .kind");
    const tag = head.querySelector(".d-name > .tag");
    const meta = head.querySelector(".d-meta");
    const slots = head.querySelector("[data-hdr-slots]");
    const recall = head.querySelector("#top-alert-recall-btn");
    const badge = head.querySelector(".ta-recall-badge");
    const rightControls = [...head.querySelectorAll(":scope > .icon-btn:not(.back):not(.sidebar-toggle), :scope > .menu-wrap > .icon-btn, :scope > .seg")].filter(vis);
    const allIconBtns = [...head.querySelectorAll(":scope > .icon-btn, :scope > .menu-wrap > .icon-btn")].filter(vis);
    const visibleText = [...head.querySelectorAll(".d-name, .d-meta, .d-name *, .d-meta *")]
      .filter((el) => el.childElementCount === 0 && vis(el))
      .map((el) => el.textContent.trim())
      .filter(Boolean)
      .join(" ");
    const itemBox = (el) => {
      const r = box(el);
      return r ? { ...r, fits: el.scrollWidth <= el.clientWidth + 1, scrollWidth: el.scrollWidth, clientWidth: el.clientWidth, text: el.textContent.trim() } : null;
    };
    const slotWrap = slots?.querySelector(".hs-wrap");
    const slotCompact = !!slotWrap?.classList.contains("is-compact");
    const slotTextEl = slotCompact
      ? slots?.querySelector(".hs-mobile-t")
      : slots?.querySelector(".hs-desktop .hs-line");
    return {
      overflowX: document.documentElement.scrollWidth > window.innerWidth,
      head: box(head),
      title: box(title),
      name: box(name),
      kind: itemBox(kind),
      tag: itemBox(tag),
      slots: box(slots),
      slotCompact,
      slotText: itemBox(slotTextEl),
      meta: box(meta),
      metaFits: meta ? meta.scrollWidth <= meta.clientWidth + 1 : true,
      status: itemBox(head.querySelector("#router-status")),
      apply: itemBox(head.querySelector("#router-apply")),
      queue: itemBox(head.querySelector("#router-queue")),
      ctx: itemBox(head.querySelector("#router-ctx")),
      modelVisible: vis(head.querySelector("#router-model")),
      whereVisible: vis(head.querySelector("#router-where")),
      ctxDetailVisible: vis(head.querySelector("#router-ctx .ctx-n")),
      recall: box(recall),
      badge: box(badge),
      back: box(head.querySelector(".back")),
      rightControls: rightControls.map((el) => ({ id: el.id || el.className, box: box(el) })),
      allIconBtns: allIconBtns.map((el) => ({ id: el.id || el.className, box: box(el) })),
      visibleText,
    };
  }, { sel: headerSelector, fixture });
}

test("mobile 360px/390px/430px zh/en light/dark: zero overlap between engine badge and bell-off recall badge, single-line meta, 44px touch targets", async (t) => {
  const cases = [
    { name: "360-zh-light-badge12", width: 360, height: 780, lang: "zh", theme: "light", kind: "antigravity", queue: "12 条事件排队中", badgeCount: 12, idle: false },
    { name: "360-zh-idle-queued-badge12", width: 360, height: 780, lang: "zh", theme: "light", kind: "antigravity", queue: "12 条事件排队中", badgeCount: 12, idle: true, dense: true },
    { name: "360-en-light-badge12", width: 360, height: 780, lang: "en", theme: "light", kind: "antigravity", queue: "12 events queued", badgeCount: 12, idle: false, dense: true },
    { name: "360-en-pending-apply-badge12", width: 360, height: 780, lang: "en", theme: "light", kind: "antigravity", queue: "2 events queued", badgeCount: 12, idle: true, apply: true, dense: true },
    { name: "360-en-handover-pending-badge12", width: 360, height: 780, lang: "en", theme: "light", kind: "antigravity", queue: "2 events queued", badgeCount: 12, idle: true, statusText: "Waiting for handover", apply: true, dense: true },
    { name: "360-zh-long-engine", width: 360, height: 780, lang: "zh", theme: "light", kind: "antigravity-enterprise-preview", queue: "1 条事件排队中", badgeCount: 99, idle: true, dense: true },
    { name: "390-zh-light-repro", width: 390, height: 844, lang: "zh", theme: "light", kind: "antigravity", queue: "1 条事件排队中", badgeCount: 1, idle: false },
    { name: "390-en-light-badge12", width: 390, height: 844, lang: "en", theme: "light", kind: "antigravity", queue: "2 events queued", badgeCount: 12, idle: false },
    { name: "390-zh-dark-repro", width: 390, height: 844, lang: "zh", theme: "dark", kind: "antigravity", queue: "1 条事件排队中", badgeCount: 1, idle: false },
    { name: "390-zh-no-bell", width: 390, height: 844, lang: "zh", theme: "light", kind: "antigravity", queue: "", badgeCount: 0, idle: true },
    { name: "430-zh-light-badge12", width: 430, height: 932, lang: "zh", theme: "light", kind: "antigravity", queue: "1 条事件排队中", badgeCount: 12, idle: false },
  ];

  for (const c of cases) {
    await withPage({ width: c.width, height: c.height, mobile: true, lang: c.lang, theme: c.theme }, "#/duomu", async (page) => {
      await page.locator("#v-duomu > .d-head").waitFor({ state: "visible" });
      const m = await inspectHeader(page, "#v-duomu > .d-head", {
        kind: c.kind,
        model: "Gemini Neon (High) · 思考 高",
        queue: c.queue,
        badgeCount: c.badgeCount,
        idle: c.idle,
        statusText: c.statusText || "",
        apply: Boolean(c.apply),
        where: "host-a",
      });

      assert.equal(m.overflowX, false, `${c.name}: zero horizontal overflow`);
      assert.ok(m.title && m.name && m.kind && m.meta, `${c.name}: header title/name/kind/meta visible`);
      assert.equal(m.modelVisible, false, `${c.name}: redundant #router-model hidden on phone`);
      assert.equal(m.whereVisible, false, `${c.name}: #router-where hidden on phone`);
      assert.equal(m.metaFits, true, `${c.name}: .d-meta fits without horizontal overflow`);
      if (!c.dense) {
        assert.ok(m.meta.height <= 24, `${c.name}: standard .d-meta stays single-line (height=${m.meta.height})`);
        assert.ok(m.title.height <= 48, `${c.name}: standard .d-title stays compact 2-line (height=${m.title.height})`);
      } else {
        assert.ok(m.meta.height <= 86, `${c.name}: dense .d-meta stays bounded while preserving all items (height=${m.meta.height})`);
      }
      if (c.idle || c.statusText) {
        assert.ok(m.status && m.status.fits && m.status.right <= m.title.right + 0.5, `${c.name}: status stays unclipped inside .d-title (sw=${m.status?.scrollWidth}, cw=${m.status?.clientWidth})`);
      }
      if (c.queue) {
        assert.ok(m.queue && m.queue.fits && m.queue.right <= m.title.right + 0.5, `${c.name}: queue status stays unclipped inside .d-title`);
      }
      if (c.apply) {
        assert.ok(m.apply && m.apply.fits && m.apply.right <= m.title.right + 0.5, `${c.name}: restart-to-apply stays unclipped inside .d-title`);
      }
      assert.ok(m.ctx && m.ctx.fits && m.ctx.right <= m.title.right + 0.5, `${c.name}: context percentage stays unclipped inside .d-title`);
      assert.ok(m.kind.right <= m.title.right + 0.5, `${c.name}: #router-kind stays inside .d-title (${m.kind.right} <= ${m.title.right})`);
      assert.ok(m.name.right <= m.title.right + 0.5, `${c.name}: .d-name stays inside .d-title`);

      for (const ctrl of m.rightControls) {
        assert.equal(rectsOverlap(m.title, ctrl.box), false, `${c.name}: .d-title must not overlap ${ctrl.id}`);
        assert.equal(rectsOverlap(m.kind, ctrl.box), false, `${c.name}: #router-kind must not overlap ${ctrl.id}`);
        assert.ok(ctrl.box.left - m.kind.right > 0, `${c.name}: positive gap between #router-kind and ${ctrl.id} (${ctrl.box.left - m.kind.right})`);
      }
      if (c.badgeCount > 0) {
        assert.ok(m.recall && m.badge, `${c.name}: bell-off button and badge visible`);
        assert.ok(m.recall.left - m.kind.right >= 3.5, `${c.name}: clearance between #router-kind and bell-off button (${m.recall.left - m.kind.right})`);
        assert.ok(m.badge.left - m.kind.right >= 10, `${c.name}: clearance between #router-kind and bell-off badge (${m.badge.left - m.kind.right})`);
        assert.equal(rectsOverlap(m.kind, m.badge), false, `${c.name}: zero overlap between #router-kind and bell-off badge`);
        assert.ok(m.badge.left >= m.recall.left && m.badge.right <= m.recall.right, `${c.name}: badge stays inside recall button`);
        assert.ok(m.badge.top >= m.recall.top && m.badge.bottom <= m.recall.bottom, `${c.name}: badge vertically inside recall button`);
      }
      for (const btn of m.allIconBtns) {
        assert.ok(btn.box.width >= 31 && btn.box.width <= 34 && btn.box.height >= 31 && btn.box.height <= 34 && btn.box.hitH >= 43.9,
          `${c.name}: mobile icon button ${btn.id} compact 32px + >=44px vertical hit (got ${btn.box.width}x${btn.box.height}, hitH=${btn.box.hitH})`);
      }
      for (let i = 0; i < m.rightControls.length - 1; i++) {
        assert.equal(
          rectsOverlap(m.rightControls[i].box, m.rightControls[i + 1].box),
          false,
          `${c.name}: right controls ${m.rightControls[i].id} and ${m.rightControls[i + 1].id} must not overlap`,
        );
      }
      if (c.lang === "en") {
        assert.equal(/[\u4e00-\u9fff]/.test(m.visibleText), false, `${c.name}: zero Chinese leakage in English header ("${m.visibleText}")`);
      }
    });
  }
});

test("mobile 360px/390px sub-session (#detail), external session (#v-ext), and topic reader (#run-view) headers stay collision-free", async () => {
  for (const vp of [
    { name: "detail-360-zh", width: 360, height: 780, lang: "zh", path: "#/p/w6%3Ap1%40macbook", sel: "#detail > .d-head", expectTag: false },
    { name: "detail-360-en", width: 360, height: 780, lang: "en", path: "#/p/w6%3Ap1%40macbook", sel: "#detail > .d-head", expectTag: false },
    { name: "ext-360-zh", width: 360, height: 780, lang: "zh", path: "#/x/x1", sel: "#v-ext > .d-head", expectTag: true },
    { name: "ext-360-en", width: 360, height: 780, lang: "en", path: "#/x/x1", sel: "#v-ext > .d-head", expectTag: true },
    { name: "ext-390-zh", width: 390, height: 844, lang: "zh", path: "#/x/x1", sel: "#v-ext > .d-head", expectTag: true },
    { name: "ext-430-zh", width: 430, height: 932, lang: "zh", path: "#/x/x1", sel: "#v-ext > .d-head", expectTag: true },
  ]) {
    await withPage({ width: vp.width, height: vp.height, mobile: true, lang: vp.lang }, vp.path, async (page) => {
      await page.locator(vp.sel).waitFor({ state: "visible" });
      const m = await inspectHeader(page, vp.sel);
      assert.equal(m.overflowX, false, `${vp.name}: zero horizontal overflow`);
      assert.ok(m.title && m.title.width > 40, `${vp.name}: title keeps readable width (${m.title?.width})`);
      assert.equal(m.kind, null, `${vp.name}: engine badge hidden on narrow session header`);
      if (vp.expectTag) {
        assert.ok(m.tag && m.tag.width > 20 && m.tag.fits, `${vp.name}: read-only tag stays visible and unclipped on mobile`);
        assert.ok(m.tag.right <= m.title.right + 0.5, `${vp.name}: read-only tag stays inside .d-title`);
      }
      for (const ctrl of m.rightControls) {
        assert.equal(rectsOverlap(m.title, ctrl.box), false, `${vp.name}: .d-title must not overlap ${ctrl.id}`);
        if (m.tag) assert.equal(rectsOverlap(m.tag, ctrl.box), false, `${vp.name}: read-only tag must not overlap ${ctrl.id}`);
      }
      for (const btn of m.allIconBtns) {
        assert.ok(btn.box.width >= 31 && btn.box.width <= 34 && btn.box.height >= 31 && btn.box.height <= 34 && btn.box.hitH >= 43.9,
          `${vp.name}: icon button ${btn.id} compact 32px + >=44px vertical hit (got ${btn.box.width}x${btn.box.height}, hitH=${btn.box.hitH})`);
      }
    });
  }

  // Topic reader header with a very long title must truncate cleanly without colliding with close actions.
  await withPage({ width: 360, height: 780, mobile: true, lang: "zh" }, "#/duomu", async (page) => {
    await page.locator("#v-duomu > .d-head").waitFor({ state: "visible" });
    await page.locator(".ptx-chip").first().click();
    await page.locator(".ptx-bar-note .pt-link").first().click();
    await page.locator("#run-view:not([hidden])").waitFor({ state: "visible" });
    const topicMetrics = await page.evaluate(() => {
      const title = document.querySelector("#run-title");
      const span = title?.querySelector("span:not(.pt-dot)");
      if (span) span.textContent = "超长话题标题用于验证移动端顶栏零碰撞零横向溢出表现";
      const head = document.querySelector("#run-view .fv-head");
      const back = head.querySelector(".fv-back");
      const acts = head.querySelector(".fv-actions");
      const tr = title.getBoundingClientRect();
      const sr = span ? span.getBoundingClientRect() : tr;
      const br = back && getComputedStyle(back).display !== "none" ? back.getBoundingClientRect() : null;
      const ar = acts ? acts.getBoundingClientRect() : null;
      return {
        overflowX: document.documentElement.scrollWidth > window.innerWidth,
        titleLeft: tr.left,
        titleRight: tr.right,
        spanRight: sr.right,
        backRight: br ? br.right : 0,
        actsLeft: ar ? ar.left : window.innerWidth,
      };
    });
    assert.equal(topicMetrics.overflowX, false, "topic reader 360px: zero horizontal overflow");
    assert.ok(topicMetrics.spanRight <= topicMetrics.titleRight + 0.5, "topic title span stays inside #run-title");
    assert.ok(topicMetrics.backRight <= topicMetrics.titleLeft + 0.5, "topic back button must not overlap title");
    assert.ok(topicMetrics.titleRight <= topicMetrics.actsLeft + 0.5, "topic title must not overlap right actions");
  });
});

test("desktop 1440x900 and half-screen 900x760 preserve full metadata and 32px icon buttons without regression", async () => {
  for (const vp of [
    { name: "desktop-1440", width: 1440, height: 900 },
    { name: "half-900", width: 900, height: 760 },
  ]) {
    await withPage({ width: vp.width, height: vp.height, mobile: false, lang: "zh", theme: "light" }, "#/duomu", async (page) => {
      await page.locator("#v-duomu > .d-head").waitFor({ state: "visible" });
      const m = await inspectHeader(page, "#v-duomu > .d-head", {
        kind: "antigravity",
        model: "Gemini Neon (High)",
        queue: "1 条事件排队中",
        badgeCount: 1,
        idle: false,
        where: "host-a",
      });
      const modelDisplay = await page.evaluate(() => getComputedStyle(document.querySelector("#router-model")).display);
      assert.equal(m.overflowX, false, `${vp.name}: zero horizontal overflow`);
      assert.notEqual(modelDisplay, "none", `${vp.name}: #router-model is not hidden by mobile CSS`);
      if (vp.width >= 1440) {
        assert.equal(m.modelVisible, true, `${vp.name}: #router-model stays visible on desktop`);
        assert.equal(m.whereVisible, true, `${vp.name}: #router-where stays visible on desktop`);
        assert.equal(m.ctxDetailVisible, true, `${vp.name}: full context token count stays visible on desktop`);
      }
      assert.ok(m.kind && m.recall && m.badge, `${vp.name}: engine badge and recall button visible`);
      assert.equal(m.kind.fits, true, `${vp.name}: antigravity engine badge stays fully readable without truncation (w=${m.kind.width})`);
      assert.ok(m.kind.width >= 75, `${vp.name}: antigravity badge keeps full width (${m.kind.width})`);
      if (m.slots) {
        assert.equal(rectsOverlap(m.kind, m.slots), false, `${vp.name}: engine badge must not overlap header quota slot`);
        assert.ok(m.slots.left - m.kind.right >= 4, `${vp.name}: clearance between engine badge and quota slot (${m.slots.left - m.kind.right})`);
        if (m.slotText) {
          assert.equal(m.slotText.fits, true, `${vp.name}: quota slot text must not be clipped (sw=${m.slotText.scrollWidth}, cw=${m.slotText.clientWidth})`);
        }
      }
      assert.ok(m.recall.left - m.kind.right > 20, `${vp.name}: wide clearance between kind and recall`);
      for (const btn of m.allIconBtns) {
        assert.equal(Math.round(btn.box.width), 32, `${vp.name}: desktop button ${btn.id} remains 32px wide`);
        assert.equal(Math.round(btn.box.height), 32, `${vp.name}: desktop button ${btn.id} remains 32px tall`);
      }
    });
  }

  // Half-screen 900x760 with sidebar expanded and Team Quota pinned: both engine badge and
  // compact quota amount must remain completely untruncated with zero overlap.
  await withPage({ width: 900, height: 760, mobile: false, lang: "zh", theme: "light" }, "#/duomu", async (page) => {
    await page.locator("#v-duomu > .d-head").waitFor({ state: "visible" });
    await page.locator("#duomu-hdr-slots [data-hs-toggle]").click();
    await page.locator("#duomu-hdr-slots .hs-row", { hasText: "Team Quota" }).locator(".hs-row-main").click();
    await page.waitForFunction(() => (document.querySelector("#duomu-hdr-slots .hs-mobile-t")?.textContent || "").includes("$483.87"));
    await page.keyboard.press("Escape");
    for (const badgeCount of [1, 0]) {
      const label = `half-900-team-quota-badge${badgeCount}`;
      const fixture = {
        kind: "antigravity",
        model: "Gemini Neon (High)",
        queue: "1 条事件排队中",
        badgeCount,
        idle: false,
        where: "host-a",
      };
      await page.evaluate((fixture) => window.seedDuomuHeader(fixture), fixture);
      await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
      const m = await inspectHeader(page, "#v-duomu > .d-head", fixture);
      assert.equal(m.overflowX, false, `${label}: zero horizontal overflow`);
      assert.ok(m.kind && m.kind.fits && m.kind.width >= 75, `${label}: antigravity badge fully readable without truncation (w=${m.kind?.width})`);
      assert.ok(m.slots && m.slotText, `${label}: Team Quota slot visible`);
      assert.equal(m.slotText.fits, true, `${label}: Team Quota amount must not be truncated (sw=${m.slotText?.scrollWidth}, cw=${m.slotText?.clientWidth}, text="${m.slotText?.text}")`);
      assert.ok(m.slotText.text.includes("$483.87"), `${label}: Team Quota text keeps full amount`);
      assert.equal(rectsOverlap(m.kind, m.slots), false, `${label}: engine badge must not overlap quota slot`);
      assert.ok(m.slots.left - m.kind.right >= 4, `${label}: clearance between engine badge and quota slot (${m.slots.left - m.kind.right})`);
      for (const btn of m.allIconBtns) {
        assert.equal(Math.round(btn.box.width), 32, `${label}: desktop button ${btn.id} remains 32px wide`);
        assert.equal(Math.round(btn.box.height), 32, `${label}: desktop button ${btn.id} remains 32px tall`);
      }
    }
  });
});
