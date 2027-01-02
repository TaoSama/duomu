// Headless Chromium E2E regressions for progressive topbar adaptation across
// foldable unfolded (600px–760px), medium-wide phone (431px–559px), and
// narrow phone (<= 430px) viewports in zh/en, covering #v-duomu, #v-ext,
// #detail, and #run-title.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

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

async function open(t, { width, height, mobile = true, lang = "zh", theme = "light", waitUntil = "networkidle" }, path = "#/duomu") {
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
  t.after(() => context.close());
  const errors = [];
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context);
  await context.addInitScript(({ th, lg }) => {
    localStorage.setItem("duomu.theme", JSON.stringify(th));
    localStorage.removeItem("duomu.skin");
    localStorage.setItem("duomu.lang", JSON.stringify(lg));
    localStorage.removeItem("duomu.topAlerts.snoozed.v1");
    window.__duomuTestES = [];
    window.__duomuTestPrimed = false;
    window.__duomuTestFreezeES = false;
    let wrappedES = window.EventSource;
    Object.defineProperty(window, "EventSource", {
      configurable: true,
      get() { return wrappedES; },
      set(Ctor) {
        if (typeof Ctor === "function" && Ctor.prototype && typeof Ctor.prototype.emit === "function" && !Ctor.__duomuWrapped) {
          const origEmit = Ctor.prototype.emit;
          Ctor.prototype.emit = function (type, data) {
            if (window.__duomuTestFreezeES) return;
            const res = origEmit.call(this, type, data);
            if (type === "super") window.__duomuTestPrimed = true;
            return res;
          };
          const ProxyES = new Proxy(Ctor, {
            construct(target, args, newTarget) {
              const inst = Reflect.construct(target, args, newTarget);
              window.__duomuTestES.push(inst);
              return inst;
            },
          });
          ProxyES.__duomuWrapped = true;
          wrappedES = ProxyES;
        } else {
          wrappedES = Ctor;
        }
      },
    });
  }, { th: theme, lg: lang });
  const page = await context.newPage();
  page.setDefaultTimeout(5000);
  page.on("pageerror", (err) => errors.push(err.message));
  await page.goto(demo + path, { waitUntil });
  t.after(() => assert.deepEqual(errors, [], "page errors"));
  return page;
}

// A page left open keeps running and slows every page opened after it.
const closePage = (page) => page.context().close();

function rectsOverlap(a, b) {
  return a.left < b.right - 0.5 && a.right > b.left + 0.5 && a.top < b.bottom - 0.5 && a.bottom > b.top + 0.5;
}

async function seedDuomuHeader(page, {
  lang = "zh",
  kind = "antigravity",
  where = "host-a",
  model = "",
  queue = "",
  statusText = "",
  idle = true,
  apply = false,
  pct = 23,
  badgeCount = 1,
} = {}) {
  const resolvedModel = model || (lang === "en" ? "Gemini Neon (High) · Effort high" : "Gemini Neon (High) · 思考 高");
  const resolvedStatus = statusText || (idle ? (lang === "en" ? "Idle" : "空闲") : "");
  // Wait for demo's initial FakeES prime + async renderRouterModel to finish, then freeze/close
  // all demo EventSource streams so background SSE pushes cannot overwrite seeded header DOM.
  await page.waitForFunction(() => (
    window.__duomuTestPrimed === true
    && Boolean(document.querySelector("#router-kind")?.textContent?.trim())
    && Boolean(document.querySelector("#router-model")?.textContent?.trim())
  ));
  await page.evaluate(({ lang, kind, where, model, queue, statusText, apply, pct, badgeCount }) => {
    window.__duomuTestFreezeES = true;
    for (const es of window.__duomuTestES || []) {
      try { es.close(); } catch {}
    }
    // A redraw the page started earlier can still land after this. The
    // measurement applies the seed again in its own turn.
    (window.__seedHeader = () => {
      const rk = document.querySelector("#router-kind");
      if (rk) rk.textContent = kind;
      const rw = document.querySelector("#router-where");
      if (rw) {
        rw.hidden = !where;
        rw.innerHTML = where ? `<span class="kind">${where}</span>` : "";
      }
      const rm = document.querySelector("#router-model");
      if (rm) rm.textContent = model;
      const rs = document.querySelector("#router-status");
      if (rs) {
        rs.hidden = !statusText;
        if (statusText) rs.innerHTML = `<span class="dot idle"></span>${statusText}`;
      }
      const ra = document.querySelector("#router-apply");
      if (ra) ra.hidden = !apply;
      const rq = document.querySelector("#router-queue");
      if (rq) rq.textContent = queue;
      const rc = document.querySelector("#router-ctx");
      if (rc) {
        const label = lang === "en" ? "Context " : "上下文 ";
        rc.innerHTML = `<span class="ctx-l">${label}</span>${pct}%<span class="ctx-n"> · 46k / 200k</span>`;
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
    })();
  }, { lang, kind, where, model: resolvedModel, queue, statusText: resolvedStatus, apply, pct, badgeCount });
}

async function inspectHeader(page, sel) {
  return page.evaluate((headerSel) => {
    window.__seedHeader?.();
    const head = document.querySelector(headerSel);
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
    const item = (el) => {
      const r = box(el);
      return r ? { ...r, fits: el.scrollWidth <= el.clientWidth + 1, scrollWidth: el.scrollWidth, clientWidth: el.clientWidth, text: el.textContent.trim() } : null;
    };
    const title = head.querySelector(".d-title");
    const name = head.querySelector(".d-name");
    const meta = head.querySelector(".d-meta");
    const rightControls = [...head.querySelectorAll(":scope > .icon-btn:not(.back):not(.sidebar-toggle), :scope > .menu-wrap > .icon-btn, :scope > .seg")].filter(vis);
    const allIconBtns = [...head.querySelectorAll(":scope > .icon-btn, :scope > .menu-wrap > .icon-btn")].filter(vis);
    const visibleText = [...head.querySelectorAll(".d-name, .d-meta, .d-name *, .d-meta *")]
      .filter((el) => el.childElementCount === 0 && vis(el))
      .map((el) => el.textContent.trim())
      .filter(Boolean)
      .join(" ");
    return {
      overflowX: document.documentElement.scrollWidth > window.innerWidth,
      head: box(head),
      title: box(title),
      name: box(name),
      meta: box(meta),
      metaFits: meta ? meta.scrollWidth <= meta.clientWidth + 1 : true,
      kind: item(head.querySelector(".d-name > .kind")),
      tag: item(head.querySelector(".d-name > .tag")),
      where: item(head.querySelector("#router-where")),
      model: item(head.querySelector("#router-model")),
      status: item(head.querySelector("#router-status")),
      apply: item(head.querySelector("#router-apply")),
      queue: item(head.querySelector("#router-queue")),
      ctx: item(head.querySelector("#router-ctx")),
      ctxLabelVisible: vis(head.querySelector("#router-ctx .ctx-l")),
      cwd: item(head.querySelector("#x-cwd, #d-cwd")),
      extStatus: item(head.querySelector("#x-status, #d-status")),
      recall: box(head.querySelector("#top-alert-recall-btn")),
      badge: box(head.querySelector(".ta-recall-badge")),
      rightControls: rightControls.map((el) => ({ id: el.id || el.className, box: box(el) })),
      allIconBtns: allIconBtns.map((el) => ({ id: el.id || el.className, box: box(el) })),
      visibleText,
    };
  }, sel);
}

test("foldable unfolded 560px/600px/680px/712px/740px zh/en (standard + dense): preserves model, where, status, queue, and full context label without clipping or overlap", async (t) => {
  const cases = [
    { name: "foldable-560-zh-dense", width: 560, height: 800, lang: "zh", theme: "light", queue: "2 条事件排队中", statusText: "等待交接", apply: true, badgeCount: 12, dense: true },
    { name: "foldable-560-en-dense", width: 560, height: 800, lang: "en", theme: "light", queue: "2 events queued", statusText: "Waiting for handover", apply: true, badgeCount: 12, dense: true },
    { name: "foldable-600-zh", width: 600, height: 800, lang: "zh", theme: "light", queue: "4 个 Agent 在跑", badgeCount: 1 },
    { name: "foldable-600-zh-dense", width: 600, height: 800, lang: "zh", theme: "light", queue: "2 条事件排队中", statusText: "等待交接", apply: true, badgeCount: 12, dense: true },
    { name: "foldable-600-en", width: 600, height: 800, lang: "en", theme: "light", queue: "4 agents running", badgeCount: 1 },
    { name: "foldable-600-en-dense", width: 600, height: 800, lang: "en", theme: "light", queue: "2 events queued", statusText: "Waiting for handover", apply: true, badgeCount: 12, dense: true },
    { name: "foldable-680-zh", width: 680, height: 760, lang: "zh", theme: "light", queue: "4 个 Agent 在跑", badgeCount: 1 },
    { name: "foldable-712-zh", width: 712, height: 800, lang: "zh", theme: "light", queue: "4 个 Agent 在跑", badgeCount: 1 },
    { name: "foldable-712-en", width: 712, height: 800, lang: "en", theme: "dark", queue: "4 agents running", badgeCount: 12 },
    { name: "foldable-740-zh", width: 740, height: 820, lang: "zh", theme: "light", queue: "4 个 Agent 在跑", badgeCount: 1 },
    { name: "foldable-740-en", width: 740, height: 820, lang: "en", theme: "light", queue: "4 agents running", badgeCount: 1 },
  ];

  for (const c of cases) {
    const page = await open(t, { width: c.width, height: c.height, mobile: true, lang: c.lang, theme: c.theme }, "#/duomu");
    await page.locator("#v-duomu > .d-head").waitFor({ state: "visible" });
    await seedDuomuHeader(page, {
      lang: c.lang,
      queue: c.queue,
      statusText: c.statusText || "",
      apply: Boolean(c.apply),
      badgeCount: c.badgeCount,
      where: "host-a",
    });
    const m = await inspectHeader(page, "#v-duomu > .d-head");

    assert.equal(m.overflowX, false, `${c.name}: zero horizontal overflow`);
    assert.ok(m.title && m.name && m.meta, `${c.name}: header title/name/meta visible`);
    assert.equal(m.metaFits, true, `${c.name}: .d-meta fits without horizontal overflow`);
    // The persistent sidebar leaves less than 520px for the whole chat.
    const maxHeight = c.width >= 680 ? 44 : 68;
    assert.ok(m.meta.height <= maxHeight, `${c.name}: metadata fits the split header (height=${m.meta.height})`);

    assert.ok(m.kind && m.kind.fits && m.kind.right <= m.title.right + 0.5, `${c.name}: #router-kind visible and unclipped`);
    assert.ok(m.where && m.where.width >= 30 && m.where.fits && m.where.right <= m.title.right + 0.5, `${c.name}: #router-where (host-a) visible and unclipped`);
    assert.ok(m.model && m.model.width >= 100 && m.model.fits && m.model.right <= m.title.right + 0.5, `${c.name}: #router-model genuinely readable without collapse (w=${m.model?.width}, sw=${m.model?.scrollWidth}, cw=${m.model?.clientWidth})`);
    assert.ok(m.status && m.status.fits && m.status.right <= m.title.right + 0.5, `${c.name}: #router-status visible and unclipped`);
    if (c.apply) {
      assert.ok(m.apply && m.apply.fits && m.apply.right <= m.title.right + 0.5, `${c.name}: #router-apply visible and unclipped`);
    }
    assert.ok(m.queue && m.queue.fits && m.queue.right <= m.title.right + 0.5, `${c.name}: #router-queue visible and unclipped (sw=${m.queue?.scrollWidth}, cw=${m.queue?.clientWidth})`);
    assert.ok(m.ctx && m.ctx.fits && m.ctx.right <= m.title.right + 0.5, `${c.name}: #router-ctx visible and unclipped (sw=${m.ctx?.scrollWidth}, cw=${m.ctx?.clientWidth}, text="${m.ctx?.text}")`);
    assert.ok(m.ctx.text.includes("23%"), `${c.name}: context percentage stays intact ("${m.ctx.text}")`);
    assert.equal(m.ctxLabelVisible, true, `${c.name}: full context label (上下文/Context) stays visible on foldable unfolded`);

    for (const ctrl of m.rightControls) {
      assert.equal(rectsOverlap(m.title, ctrl.box), false, `${c.name}: .d-title must not overlap ${ctrl.id}`);
      assert.equal(rectsOverlap(m.where, ctrl.box), false, `${c.name}: #router-where must not overlap ${ctrl.id}`);
      assert.equal(rectsOverlap(m.model, ctrl.box), false, `${c.name}: #router-model must not overlap ${ctrl.id}`);
    }
    assert.ok(m.recall && m.badge, `${c.name}: bell-off button and badge visible`);
    assert.equal(rectsOverlap(m.where, m.badge), false, `${c.name}: #router-where must not overlap bell-off badge`);
    assert.ok(m.badge.left >= m.recall.left && m.badge.right <= m.recall.right, `${c.name}: badge inside recall button`);
    for (const btn of m.allIconBtns) {
      if (c.width >= 600) {
        assert.ok(btn.box.width >= 43.9 && btn.box.width <= 45 && btn.box.height >= 43.9 && btn.box.height <= 45, `${c.name}: icon button ${btn.id} keeps 44x44 touch target (${btn.box.width}x${btn.box.height})`);
      } else {
        assert.ok(btn.box.width >= 31 && btn.box.width <= 34 && btn.box.height >= 31 && btn.box.height <= 34 && btn.box.hitH >= 43.9,
          `${c.name}: icon button ${btn.id} stays compact 32px with >=44px vertical touch hit (${btn.box.width}x${btn.box.height}, hitH=${btn.box.hitH})`);
      }
    }
    if (c.lang === "en") {
      assert.equal(/[\u4e00-\u9fff]/.test(m.visibleText), false, `${c.name}: zero Chinese leakage ("${m.visibleText}")`);
    }
    await closePage(page);
  }
});

test("medium-wide phone 431px/480px/500px/559px zh/en (standard + dense): drops machine tag first while keeping model, queue, and % readable without collapse", async (t) => {
  const cases = [
    { name: "med-431-zh", width: 431, height: 844, lang: "zh", queue: "1 条事件排队中", badgeCount: 1, minModelW: 120 },
    { name: "med-431-zh-dense", width: 431, height: 844, lang: "zh", queue: "2 条事件排队中", statusText: "等待交接", apply: true, badgeCount: 12, minModelW: 120 },
    { name: "med-431-en-dense", width: 431, height: 844, lang: "en", queue: "2 events queued", statusText: "Waiting for handover", apply: true, badgeCount: 12, minModelW: 120 },
    { name: "med-480-zh-dense", width: 480, height: 844, lang: "zh", queue: "2 条事件排队中", statusText: "等待交接", apply: true, badgeCount: 12, minModelW: 120 },
    { name: "med-480-en-dense", width: 480, height: 844, lang: "en", queue: "2 events queued", statusText: "Waiting for handover", apply: true, badgeCount: 12, minModelW: 120 },
    { name: "med-500-zh", width: 500, height: 844, lang: "zh", queue: "4 个 Agent 在跑", badgeCount: 1, minModelW: 120 },
    { name: "med-500-en", width: 500, height: 844, lang: "en", queue: "4 agents running", badgeCount: 1, minModelW: 120 },
    { name: "med-559-zh", width: 559, height: 800, lang: "zh", queue: "4 个 Agent 在跑", badgeCount: 1, minModelW: 120 },
    { name: "med-559-zh-dense", width: 559, height: 800, lang: "zh", queue: "2 条事件排队中", statusText: "等待交接", apply: true, badgeCount: 12, minModelW: 120 },
    { name: "med-559-en-dense", width: 559, height: 800, lang: "en", queue: "2 events queued", statusText: "Waiting for handover", apply: true, badgeCount: 12, minModelW: 120 },
  ];

  for (const c of cases) {
    const page = await open(t, { width: c.width, height: c.height, mobile: true, lang: c.lang }, "#/duomu");
    await page.locator("#v-duomu > .d-head").waitFor({ state: "visible" });
    await seedDuomuHeader(page, {
      lang: c.lang,
      where: "host-a",
      queue: c.queue,
      statusText: c.statusText || "",
      apply: Boolean(c.apply),
      badgeCount: c.badgeCount,
    });
    const m = await inspectHeader(page, "#v-duomu > .d-head");
    assert.equal(m.overflowX, false, `${c.name}: zero horizontal overflow`);
    assert.equal(m.metaFits, true, `${c.name}: .d-meta fits without horizontal overflow`);
    assert.ok(m.meta.height <= 80, `${c.name}: .d-meta stays bounded while wrapping cleanly (height=${m.meta.height})`);
    assert.equal(m.where, null, `${c.name}: lowest-priority #router-where hidden on medium-wide phone`);
    assert.ok(m.model && m.model.width >= c.minModelW && m.model.right <= m.title.right + 0.5, `${c.name}: #router-model genuinely readable without 0px collapse (w=${m.model?.width})`);
    assert.ok(m.status && m.status.fits && m.status.right <= m.title.right + 0.5, `${c.name}: #router-status unclipped`);
    if (c.apply) {
      assert.ok(m.apply && m.apply.fits && m.apply.right <= m.title.right + 0.5, `${c.name}: #router-apply unclipped`);
    }
    assert.ok(m.queue && m.queue.fits && m.queue.right <= m.title.right + 0.5, `${c.name}: #router-queue unclipped (sw=${m.queue?.scrollWidth}, cw=${m.queue?.clientWidth})`);
    assert.ok(m.kind && m.kind.right <= m.title.right + 0.5, `${c.name}: #router-kind stays inside .d-title`);
    assert.ok(m.ctx && m.ctx.fits && m.ctx.right <= m.title.right + 0.5, `${c.name}: #router-ctx unclipped inside .d-title`);
    assert.ok(m.ctx.text.includes("23%"), `${c.name}: context percentage intact ("${m.ctx.text}")`);
    for (const ctrl of m.rightControls) {
      assert.equal(rectsOverlap(m.title, ctrl.box), false, `${c.name}: .d-title must not overlap ${ctrl.id}`);
      assert.equal(rectsOverlap(m.kind, ctrl.box), false, `${c.name}: #router-kind must not overlap ${ctrl.id}`);
    }
    for (const btn of m.allIconBtns) {
      assert.ok(btn.box.width >= 31 && btn.box.width <= 34 && btn.box.height >= 31 && btn.box.height <= 34 && btn.box.hitH >= 43.9,
        `${c.name}: icon button ${btn.id} stays compact 32px with >=44px vertical touch hit (${btn.box.width}x${btn.box.height}, hitH=${btn.box.hitH})`);
    }
    if (c.lang === "en") {
      assert.equal(/[\u4e00-\u9fff]/.test(m.visibleText), false, `${c.name}: zero Chinese leakage ("${m.visibleText}")`);
    }
    await closePage(page);
  }
});

test("foldable unfolded 600px/720px preserves #v-ext, #detail, and #run-title metadata without collision", async (t) => {
  for (const vp of [
    { name: "ext-600-zh", width: 600, height: 800, lang: "zh", path: "#/x/x1", sel: "#v-ext > .d-head", expectTag: true },
    { name: "ext-720-zh", width: 720, height: 800, lang: "zh", path: "#/x/x1", sel: "#v-ext > .d-head", expectTag: true },
    { name: "ext-720-en", width: 720, height: 800, lang: "en", path: "#/x/x1", sel: "#v-ext > .d-head", expectTag: true },
    { name: "detail-720-zh", width: 720, height: 800, lang: "zh", path: "#/p/w6%3Ap1%40macbook", sel: "#detail > .d-head", expectTag: false },
  ]) {
    const page = await open(t, { width: vp.width, height: vp.height, mobile: true, lang: vp.lang }, vp.path);
    await page.locator(vp.sel).waitFor({ state: "visible" });
    // The header shows before its session has arrived, with the badge still empty.
    await page.waitForFunction((sel) => document.querySelector(`${sel} .d-name > .kind`).textContent, vp.sel);
    const m = await inspectHeader(page, vp.sel);
    assert.equal(m.overflowX, false, `${vp.name}: zero horizontal overflow`);
    assert.ok(m.kind && m.kind.fits && m.kind.right <= m.title.right + 0.5, `${vp.name}: engine badge preserved on foldable unfolded`);
    if (vp.expectTag) {
      assert.ok(m.tag && m.tag.fits && m.tag.right <= m.title.right + 0.5, `${vp.name}: read-only tag preserved`);
    }
    assert.ok(m.extStatus && m.extStatus.width > 20, `${vp.name}: subtitle status visible`);
    assert.ok(m.cwd && m.cwd.width > 30, `${vp.name}: subtitle cwd visible`);
    for (const ctrl of m.rightControls) {
      assert.equal(rectsOverlap(m.title, ctrl.box), false, `${vp.name}: .d-title must not overlap ${ctrl.id}`);
    }
    for (const btn of m.allIconBtns) {
      assert.ok(btn.box.width >= 43.9 && btn.box.width <= 45 && btn.box.height >= 43.9 && btn.box.height <= 45, `${vp.name}: icon button ${btn.id} keeps 44x44 touch target (${btn.box.width}x${btn.box.height})`);
    }
    await closePage(page);
  }

  // Topic reader header at 720x800 truncates long title cleanly without overlapping actions.
  const page = await open(t, { width: 720, height: 800, mobile: true, lang: "zh" }, "#/duomu");
  await page.locator("#v-duomu > .d-head").waitFor({ state: "visible" });
  await page.locator(".ptx-chip").first().click();
  await page.locator(".ptx-bar-note .pt-link").first().click();
  await page.locator("#run-view:not([hidden])").waitFor({ state: "visible" });
  const topicMetrics = await page.evaluate(() => {
    const title = document.querySelector("#run-title");
    const span = title?.querySelector("span:not(.pt-dot)");
    if (span) span.textContent = "超长话题标题用于验证折叠屏展开态顶栏零碰撞零横向溢出表现与自然省略效果";
    const head = document.querySelector("#run-view .fv-head");
    const back = head.querySelector(".fv-back");
    const acts = head.querySelector(".fv-actions");
    const tr = title.getBoundingClientRect();
    const sr = span ? span.getBoundingClientRect() : tr;
    const br = back && getComputedStyle(back).display !== "none" ? back.getBoundingClientRect() : null;
    const ar = acts ? acts.getBoundingClientRect() : null;
    return {
      overflowX: document.documentElement.scrollWidth > window.innerWidth,
      titleWidth: tr.width,
      titleLeft: tr.left,
      titleRight: tr.right,
      spanRight: sr.right,
      backRight: br ? br.right : 0,
      actsLeft: ar ? ar.left : window.innerWidth,
    };
  });
  assert.equal(topicMetrics.overflowX, false, "topic reader 720px: zero horizontal overflow");
  assert.ok(topicMetrics.titleWidth >= 300, `topic reader 720px: title uses available foldable width (${topicMetrics.titleWidth})`);
  assert.ok(topicMetrics.spanRight <= topicMetrics.titleRight + 0.5, "topic reader 720px: title span stays inside #run-title");
  assert.ok(topicMetrics.backRight <= topicMetrics.titleLeft + 0.5, "topic reader 720px: back button must not overlap title");
  assert.ok(topicMetrics.titleRight <= topicMetrics.actsLeft + 0.5, "topic reader 720px: title must not overlap right actions");
});

test("narrow phone 390px solo context preserves label when status and queue are absent", async (t) => {
  const page = await open(t, { width: 390, height: 844, mobile: true, lang: "zh" }, "#/duomu");
  await page.locator("#v-duomu > .d-head").waitFor({ state: "visible" });
  await seedDuomuHeader(page, { lang: "zh", idle: false, statusText: "", queue: "", badgeCount: 1, where: "host-a" });
  const m = await inspectHeader(page, "#v-duomu > .d-head");
  assert.equal(m.overflowX, false, "390px solo ctx: zero horizontal overflow");
  assert.equal(m.model, null, "390px solo ctx: #router-model hidden");
  assert.equal(m.where, null, "390px solo ctx: #router-where hidden");
  assert.equal(m.ctxLabelVisible, true, "390px solo ctx: keeps 上下文 label when #router-ctx is the only visible meta item");
});

test("foldable grip distinguishes scrolling, dragging and interrupted touches", async (t) => {
  const size = { width: 709, height: 735 };
  const page = await open(t, { ...size, waitUntil: "domcontentloaded" });
  const cdp = await page.context().newCDPSession(page);
  await page.waitForFunction(() => window.__duomuTestPrimed);
  const touch = (type, x, y = 400, timestamp) => cdp.send("Input.dispatchTouchEvent", {
    type, touchPoints: x === undefined ? [] : [{ x, y }], timestamp,
  });
  // The command can return before the page has handled the touch.
  const release = async (type, timestamp) => {
    await page.evaluate(() => {
      window.__released = new Promise((resolve) => {
        for (const name of ["pointerup", "pointercancel"]) {
          window.addEventListener(name, () => setTimeout(resolve), { once: true, capture: true });
        }
      });
    });
    await touch(type, undefined, undefined, timestamp);
    await page.evaluate(() => window.__released);
  };
  const check = async (width, saved) => {
    assert.deepEqual(await page.evaluate(() => [
      document.querySelector(".side").offsetWidth, localStorage.getItem("duomu.compactSideW"),
      !!document.querySelector("body.dragging, #side-grip.on"),
    ]), [width, saved, false]);
    assert.ok(await page.locator("#foot-more").evaluate(el => {
      const r = el.getBoundingClientRect();
      return el.contains(document.elementFromPoint(r.right - 2, r.top + r.height / 2));
    }), "the entire More button remains tappable");
  };
  assert.equal(await page.locator(".side").evaluate(el => el.offsetWidth), 0, "foldable starts with sidebar hidden");
  await page.locator("#v-duomu .sidebar-toggle").tap();
  // Loading is no sign that the page has drawn: wait for the panes the touches act on.
  await page.waitForFunction(() => document.querySelector("#side-grip").offsetWidth > 0
    && [".side-scroll", "#v-duomu .viewer"].every((selector) => {
      const el = document.querySelector(selector);
      return el.scrollHeight > el.clientHeight;
    }));
  await check(268, null);
  // Chromium gives a touch near two targets to the closer one, so a row that reaches under the grip takes its touches.
  const edge = await page.evaluate(() => ({
    grip: document.querySelector("#side-grip").getBoundingClientRect().left,
    rows: Math.max(...[...document.querySelectorAll("#side-groups .item")].map((el) => el.getBoundingClientRect().right)),
  }));
  assert.ok(edge.rows <= edge.grip, `rows end before the grip (${edge.rows} <= ${edge.grip})`);
  await page.evaluate(() => {
    addEventListener("pointerdown", (e) => { window.__pressed = e.target.id; }, { capture: true });
  });
  for (let y = 300; y <= 430; y += 10) {
    await touch("touchStart", edge.grip + 4, y);
    await release("touchCancel");
    assert.equal(await page.evaluate(() => window.__pressed), "side-grip", `a touch 4px inside the grip at y=${y} takes the grip`);
  }
  await check(268, null);
  for (const [x, selector] of [[266, ".side-scroll"], [272, "#v-duomu .viewer"]]) {
    const pane = page.locator(selector);
    await pane.evaluate(el => { el.scrollTop = 0; });
    await touch("touchStart", x);
    await touch("touchMove", x + 1, 340);
    await touch("touchMove", x + 2, 240);
    await release("touchEnd");
    assert.ok(await pane.evaluate(el => el.scrollTop > 0), selector + " scrolls from divider");
    await check(268, null);
  }
  await touch("touchStart", 274);
  await touch("touchMove", 275);
  await release("touchEnd");
  await check(268, null);
  const grip = page.locator("#side-grip");
  const ink = () => grip.evaluate(el => getComputedStyle(el, "::after").backgroundColor);
  const idle = await ink();
  assert.notEqual(idle, "rgba(0, 0, 0, 0)");
  await touch("touchStart", 274);
  await touch("touchMove", 306);
  await page.waitForFunction(() => document.querySelector(".side").offsetWidth === 300);
  assert.notEqual(await ink(), idle);
  await release("touchCancel");
  await check(268, null);
  await touch("touchStart", 264);
  await touch("touchMove", 296);
  await release("touchEnd");
  await check(300, "300");
  await touch("touchStart", 300);
  await touch("touchMove", 320);
  await page.waitForFunction(() => document.querySelector(".side").offsetWidth === 320);
  await page.setViewportSize({ ...size, width: 390 });
  await grip.waitFor({ state: "hidden" });
  await release("touchEnd");
  await page.setViewportSize(size);
  const toggle = page.locator(".sidebar-toggle");
  await toggle.waitFor();
  assert.equal(await toggle.getAttribute("aria-expanded"), "false");
  await toggle.tap();
  await grip.waitFor();
  await check(300, "300");
  await touch("touchStart", 300);
  await touch("touchMove", 120);
  await release("touchEnd");
  await check(222, "222");
  // Explicit input times keep the two taps inside the double-tap window.
  const tapAt = Date.now() / 1000;
  for (const at of [tapAt, tapAt + 0.1]) {
    await touch("touchStart", 222, 400, at);
    await release("touchEnd", at + 0.02);
  }
  await check(268, "0");
});
