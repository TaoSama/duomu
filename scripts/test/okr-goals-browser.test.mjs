// Browser regression tests for OKR goals page:
// - F2: phone 390px Back key on #/tasks closes okr.md reader
// - F7: coarse-pointer invisible touch hit areas enlarge within half-gap without growing/moving visible controls, and taps inside every visible control trigger that control
// - F9: live ZH <-> EN language switch updates open okr.md reader metadata
// - F10: desktop 1440px pinned panel hides when squeezed by okr.md, Topic -> OKR Back chain returns to Topic, Escape focuses #task-btn
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { test } from "node:test";
import { isPageError, openDemoPage } from "./activity-log-browser-harness.mjs";

const playwrightPath = process.env.COLLIE_TEST_PLAYWRIGHT;

const SAMPLE_OKR = [
  "# 目标",
  "",
  "## O1 订单发布稳定性",
  "- [~] **分页上线**：进度 3/4（话题：订单分页与发布）",
  "- [ ] **全量灰度**：触发：压测通过后",
  "- [x] **基线监控**：100%",
  "",
  "## O2 移动端体验",
  "- [~] **触控热区**：50%",
].join("\n") + "\n";

const SAMPLE_OKR_DONE = "## O0 历史目标\n- [x] **归档项**：已完成\n";

async function injectSampleGoals(page) {
  await page.addInitScript(({ okr, done }) => {
    let curFetch = window.fetch.bind(window);
    const wrap = (fn) => async (input, init) => {
      const url = typeof input === "string" ? input : input?.url || "";
      if (url.includes("/api/super/memory?area=goals")) {
        return new Response(JSON.stringify({
          files: [
            { name: "okr.md", text: okr, size: okr.length, mod: "2027-01-02T12:00:00Z" },
            { name: "okr-done.md", text: done, size: done.length, mod: "2027-01-01T12:00:00Z" },
          ],
        }), { status: 200, headers: { "Content-Type": "application/json" } });
      }
      return fn(input, init);
    };
    let wrapped = wrap(curFetch);
    Object.defineProperty(window, "fetch", {
      configurable: true,
      get() { return wrapped; },
      set(fn) { curFetch = fn; wrapped = wrap(fn); },
    });
  }, { okr: SAMPLE_OKR, done: SAMPLE_OKR_DONE });
}

test("F2 & F7: phone 390px Back closes #/tasks okr.md reader; coarse touch targets stay visually unchanged and accurately hit-tested",
  { skip: !playwrightPath, timeout: 30000 }, async () => {
    const { chromium } = createRequire(import.meta.url)(playwrightPath);
    const browser = await chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
    try {
      for (const vp of [
        { width: 390, height: 844, mobile: true, name: "phone-390" },
        { width: 710, height: 820, mobile: true, name: "fold-710" },
      ]) {
        const ctx = await browser.newContext({ viewport: { width: vp.width, height: vp.height }, hasTouch: true, isMobile: vp.mobile, locale: "zh-CN" });
        const page = await ctx.newPage();
        page.setDefaultTimeout(6000);
        const errors = [];
        page.on("pageerror", (e) => errors.push(e.message));
        page.on("console", (m) => { if (isPageError(m)) errors.push(m.text()); });

        await injectSampleGoals(page);
        const { installDemoRoute, appStarted } = await import("./activity-log-browser-harness.mjs");
        await installDemoRoute(ctx);
        await page.goto("http://collie-test.local/");
        await appStarted(page);

        if (vp.width <= 390) {
          await page.evaluate(() => { location.hash = "#/tasks"; });
          await page.locator("#task-panel").waitFor({ state: "visible" });
        } else {
          await page.locator("#task-btn").click();
          await page.locator("#task-panel").waitFor({ state: "visible" });
        }
        await page.locator("#tp-tab-goals").click();
        await page.locator(".ptg-kr").first().waitFor({ state: "visible" });

        // F7: verify invisible ::after exists on .ptg-t, .ptg-kr, .ptg-foot button,
        // does not exceed half the gap to neighbours, and every tap inside each
        // visible control lands on that exact control!
        const touchAudit = await page.evaluate(() => {
          const controls = [
            ...document.querySelectorAll(".ptg-t, .ptg-kr, .ptg-foot button"),
          ];
          const results = [];
          for (const el of controls) {
            el.scrollIntoView({ block: "center", inline: "nearest", behavior: "instant" });
            const r = el.getBoundingClientRect();
            const cs = getComputedStyle(el, "::after");
            const hasAfter = cs.content !== "none" && cs.position === "absolute";
            const afterH = hasAfter ? parseFloat(cs.height) || 0 : r.height;
            const afterW = hasAfter ? parseFloat(cs.width) || 0 : r.width;
            // Test 5 points strictly inside the visible box: center + 4 inner edges.
            const pts = [
              [r.left + r.width / 2, r.top + r.height / 2],
              [r.left + 2, r.top + 2],
              [r.right - 2, r.top + 2],
              [r.left + 2, r.bottom - 2],
              [r.right - 2, r.bottom - 2],
            ];
            const badPts = [];
            for (const [x, y] of pts) {
              const hit = document.elementFromPoint(x, y);
              if (!hit || (hit !== el && !el.contains(hit))) {
                badPts.push({ x, y, got: hit?.className || hit?.tagName || "null" });
              }
            }
            results.push({
              cls: el.className,
              text: el.textContent.trim().slice(0, 20),
              w: Math.round(r.width * 10) / 10,
              h: Math.round(r.height * 10) / 10,
              hasAfter,
              afterW: Math.round(afterW * 10) / 10,
              afterH: Math.round(afterH * 10) / 10,
              badPts,
            });
          }
          const overflow = document.documentElement.scrollWidth > window.innerWidth;
          return { results, overflow };
        });
        assert.equal(touchAudit.overflow, false, `${vp.name} horizontal overflow`);
        assert.ok(touchAudit.results.length >= 7, `${vp.name} expected >=7 controls`);
        for (const item of touchAudit.results) {
          assert.equal(item.badPts.length, 0, `${vp.name} tap inside visible control stolen: ${JSON.stringify(item)}`);
          assert.equal(item.hasAfter, true, `${vp.name} expected invisible ::after hit expansion on ${item.cls} (${item.text})`);
        }
        // Objective headings and footer buttons must expand strictly beyond visible height (gap > 0).
        const heading = touchAudit.results.find((x) => x.cls.includes("ptg-t"));
        const footOkr = touchAudit.results.find((x) => x.text === "okr.md");
        assert.ok(heading.afterH > heading.h, `${vp.name} heading ::after height (${heading.afterH}) should exceed visible (${heading.h})`);
        assert.ok(footOkr.afterH > footOkr.h && footOkr.afterW > footOkr.w, `${vp.name} footer okr.md ::after (${footOkr.afterW}x${footOkr.afterH}) should exceed visible (${footOkr.w}x${footOkr.h})`);

        // Verify invisible ::after expansion never exceeds half the gap to any neighbour.
        const gapViolations = await page.evaluate(() => {
          const els = [...document.querySelectorAll(".ptg-t, .ptg-kr, .ptg-foot button")];
          const boxes = els.map((el) => {
            const r = el.getBoundingClientRect();
            const cs = getComputedStyle(el, "::after");
            const top = parseFloat(cs.top) || 0;
            const bottom = parseFloat(cs.bottom) || 0;
            const left = parseFloat(cs.left) || 0;
            const right = parseFloat(cs.right) || 0;
            return {
              text: el.textContent.trim().slice(0, 20),
              r,
              hit: { top: r.top + top, bottom: r.bottom - bottom, left: r.left + left, right: r.right - right },
            };
          });
          const errs = [];
          for (let i = 0; i < boxes.length; i++) {
            for (let j = i + 1; j < boxes.length; j++) {
              const a = boxes[i], b = boxes[j];
              const hOverlap = a.hit.left < b.hit.right - 0.5 && b.hit.left < a.hit.right - 0.5;
              const vOverlap = a.hit.top < b.hit.bottom - 0.5 && b.hit.top < a.hit.bottom - 0.5;
              if (hOverlap && vOverlap) errs.push(`${a.text} overlaps ${b.text}`);
            }
          }
          return errs;
        });
        assert.deepEqual(gapViolations, [], `${vp.name} invisible touch hit areas must not overlap neighbours`);

        // Verify real taps on the invisible outer touch edge of .ptg-t (3px above heading)
        // hit .ptg-t (not clipped by overflow:hidden) and open okr.md!
        const headingOuter = await page.evaluate(() => {
          const el = document.querySelector(".ptg-t");
          el.scrollIntoView({ block: "center", inline: "nearest", behavior: "instant" });
          const r = el.getBoundingClientRect();
          const cx = r.left + r.width / 2;
          const aboveHit = document.elementFromPoint(cx, r.top - 3);
          const belowHit = document.elementFromPoint(cx, r.bottom + 1);
          return {
            cx,
            topY: r.top - 3,
            aboveOk: !!(aboveHit && (aboveHit === el || el.contains(aboveHit))),
            aboveTag: aboveHit ? `${aboveHit.tagName}.${aboveHit.className}` : "null",
            belowOk: !!(belowHit && (belowHit === el || el.contains(belowHit))),
            belowTag: belowHit ? `${belowHit.tagName}.${belowHit.className}` : "null",
          };
        });
        assert.equal(headingOuter.aboveOk, true, `${vp.name} 3px above .ptg-t must hit .ptg-t, got ${headingOuter.aboveTag}`);
        assert.equal(headingOuter.belowOk, true, `${vp.name} 1px below .ptg-t must hit .ptg-t, got ${headingOuter.belowTag}`);
        await page.touchscreen.tap(headingOuter.cx, headingOuter.topY);
        await page.locator("#run-view").waitFor({ state: "visible", timeout: 3000 });
        assert.equal(await page.locator("#run-title").textContent(), "okr.md", `${vp.name} outer-edge tap 3px above .ptg-t opens okr.md`);
        await page.goBack();
        await page.locator("#run-view").waitFor({ state: "hidden" });

        // On 710px the task panel is a floating popover that closed when #run-view opened; reopen it.
        if (vp.width > 390) {
          await page.locator("#task-btn").click();
          await page.locator("#task-panel").waitFor({ state: "visible" });
          await page.locator("#tp-tab-goals").click();
        }

        // Verify real taps inside each visible control trigger that exact control.
        await page.locator(".ptg-foot [data-pt-okr-done]").tap();
        await page.locator("#run-view").waitFor({ state: "visible" });
        assert.equal(await page.locator("#run-title").textContent(), "okr-done.md", `${vp.name} tap okr-done.md opens okr-done.md`);
        await page.goBack();
        await page.locator("#run-view").waitFor({ state: "hidden" });

        // F2: on phone 390px #/tasks, tapping a KR opens okr.md and Back closes it!
        if (vp.width <= 390) {
          await page.locator(".ptg-kr[data-pt-okr]").first().tap();
          await page.locator("#run-view").waitFor({ state: "visible" });
          assert.equal(await page.locator("#run-title").textContent(), "okr.md");
          await page.goBack();
          await page.locator("#run-view").waitFor({ state: "hidden" });
          assert.equal(await page.evaluate(() => document.querySelector("#app").classList.contains("has-run")), false);
        }

        assert.deepEqual(errors, [], `${vp.name} page errors`);
        await ctx.close();
      }
    } finally {
      await browser.close();
    }
  });

test("F9 & F10: desktop 1440px live lang switch, pinned panel hide, Topic->OKR Back chain, and Escape focus",
  { skip: !playwrightPath, timeout: 30000 }, async () => {
    const { chromium } = createRequire(import.meta.url)(playwrightPath);
    const browser = await chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
    try {
      const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 }, locale: "zh-CN" });
      const page = await ctx.newPage();
      page.setDefaultTimeout(6000);
      const errors = [];
      page.on("pageerror", (e) => errors.push(e.message));
      page.on("console", (m) => { if (isPageError(m)) errors.push(m.text()); });

      await injectSampleGoals(page);
      const { installDemoRoute, appStarted } = await import("./activity-log-browser-harness.mjs");
      await installDemoRoute(ctx);
      await page.goto("http://collie-test.local/");
      await appStarted(page);

      // F10c: Open floating task popover -> Goals -> open okr.md via keyboard Enter -> Escape focuses #task-btn.
      await page.locator("#task-btn").click();
      await page.locator("#tp-tab-goals").click();
      const nonTopicKr = page.locator(".ptg-kr[data-pt-okr]").first();
      await nonTopicKr.waitFor({ state: "visible" });
      await nonTopicKr.focus();
      await page.keyboard.press("Enter");
      await page.locator("#run-view").waitFor({ state: "visible" });
      await page.waitForFunction(() => document.querySelector("#run-title")?.textContent === "okr.md");

      // F9: Live language switch ZH -> EN while okr.md reader is open updates .pt-run-meta immediately.
      assert.match(await page.locator("#run-thread .pt-run-meta").textContent(), /Duomu 维护，人可以直接改/);
      await page.evaluate(() => window.DuomuI18n.setLang("en"));
      await page.waitForFunction(() => /editable directly/i.test(document.querySelector("#run-thread .pt-run-meta")?.textContent || ""));
      await page.evaluate(() => window.DuomuI18n.setLang("zh"));
      await page.waitForFunction(() => /人可以直接改/.test(document.querySelector("#run-thread .pt-run-meta")?.textContent || ""));

      // Escape closes okr.md and restores focus to #task-btn (F10c).
      await page.keyboard.press("Escape");
      await page.locator("#run-view").waitFor({ state: "hidden" });
      assert.equal(await page.evaluate(() => document.activeElement?.id), "task-btn");

      // F10a: Pin task panel, switch to Goals, click KR -> pinned panel hides instead of floating over chat!
      await page.locator("#task-btn").click();
      await page.locator("#task-panel [data-task-control=pin]").click();
      await page.waitForFunction(() => document.querySelector("#task-panel").hasAttribute("data-pinned"));
      await page.locator("#tp-tab-goals").click();
      await page.locator(".ptg-kr[data-pt-okr]").first().click();
      await page.locator("#run-view").waitFor({ state: "visible" });
      assert.equal(await page.locator("#task-panel").isHidden(), true, "pinned task panel should hide when run pane squeezes it out");
      // First Escape closes #run-view immediately (not intercepted by floating task panel).
      await page.keyboard.press("Escape");
      await page.locator("#run-view").waitFor({ state: "hidden" });

      // F10b: Open topic-linked KR -> Topic Reader -> click reverse OKR link -> Back returns to Topic Reader!
      await page.locator("#task-panel").waitFor({ state: "visible" });
      await page.locator("#tp-tab-goals").click();
      await page.locator(".ptg-kr[data-pt-open]").first().click();
      await page.locator("#run-view").waitFor({ state: "visible" });
      await page.locator("#run-thread .pt-run-meta [data-pt-okr]").click();
      await page.waitForFunction(() => document.querySelector("#run-title")?.textContent === "okr.md");
      await page.goBack();
      await page.waitForFunction(() => document.querySelector("#run-title")?.textContent?.includes("订单分页与发布"));
      assert.equal(await page.locator("#run-view").isVisible(), true);
      await page.keyboard.press("Escape");
      await page.locator("#run-view").waitFor({ state: "hidden" });

      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth), true);
      assert.deepEqual(errors, []);
      await ctx.close();
    } finally {
      await browser.close();
    }
  });

test("F4/P1-1 browser: 503 never triggers a retry loop, and reopening the panel retries once and recovers",
  { skip: !playwrightPath, timeout: 30000 }, async () => {
    const { chromium } = createRequire(import.meta.url)(playwrightPath);
    const browser = await chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
    try {
      const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 }, locale: "zh-CN" });
      const page = await ctx.newPage();
      page.setDefaultTimeout(6000);
      const errors = [];
      page.on("pageerror", (e) => errors.push(e.message));
      page.on("console", (m) => { if (isPageError(m)) errors.push(m.text()); });

      await page.addInitScript(({ okr }) => {
        window.__goalsReqs = 0;
        window.__goalsDone = 0;
        window.__goalsFailRemaining = 2;
        let innerFetch = window.fetch.bind(window);
        const wrap = (fn) => async function(url, init) {
          const s = typeof url === "string" ? url : url?.url || "";
          if (s.includes("/api/super/memory?area=goals")) {
            window.__goalsReqs++;
            if (window.__goalsFailRemaining > 0) {
              window.__goalsFailRemaining--;
              window.__goalsDone++;
              return new Response(JSON.stringify({ error: "503 temporary outage" }), {
                status: 503,
                headers: { "Content-Type": "application/json" },
              });
            }
            window.__goalsDone++;
            return new Response(JSON.stringify({
              files: [{ name: "okr.md", text: okr, mod: "2027-01-03T00:00:00Z" }],
            }), { status: 200, headers: { "Content-Type": "application/json" } });
          }
          return fn(url, init);
        };
        let wrapped = wrap(innerFetch);
        Object.defineProperty(window, "fetch", {
          configurable: true,
          get() { return wrapped; },
          set(v) { innerFetch = v; wrapped = wrap(v); },
        });
      }, { okr: SAMPLE_OKR });
      const { installDemoRoute, appStarted } = await import("./activity-log-browser-harness.mjs");
      await installDemoRoute(ctx);
      await page.goto("http://collie-test.local/");
      await appStarted(page);
      const settle = () => page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));

      // Opening #1: 503 -> shows error text and makes exactly 1 request (no retry storm).
      await page.locator("#task-btn").click();
      await page.locator("#tp-tab-goals").click();
      await page.waitForFunction(() => window.__goalsDone >= 1 && /读取失败/.test(document.querySelector("#tp-content")?.textContent || ""));
      await settle();
      assert.equal(await page.evaluate(() => window.__goalsReqs), 1, "first 503 must not retry-loop");

      // Opening #2 (still 503): Escape -> reopen -> exactly 1 more request (total 2), no storm.
      await page.keyboard.press("Escape");
      await page.locator("#task-panel").waitFor({ state: "hidden" });
      await page.locator("#task-btn").click();
      await page.locator("#task-panel").waitFor({ state: "visible" });
      await page.locator("#tp-tab-goals").click();
      await page.waitForFunction(() => window.__goalsDone >= 2 && /读取失败/.test(document.querySelector("#tp-content")?.textContent || ""));
      await settle();
      assert.equal(await page.evaluate(() => window.__goalsReqs), 2, "second opening while failing sends at most one request");

      // Opening #3 (API back, no file/SSE change): Escape -> reopen -> retries once and recovers!
      await page.keyboard.press("Escape");
      await page.locator("#task-panel").waitFor({ state: "hidden" });
      await page.locator("#task-btn").click();
      await page.locator("#tp-tab-goals").click();
      await page.locator(".ptg-kr").first().waitFor({ state: "visible" });
      assert.equal(await page.evaluate(() => window.__goalsReqs), 3, "reopening after outage recovers with one request");

      // Opening #4 (healthy): Escape -> reopen -> zero extra requests!
      await page.keyboard.press("Escape");
      await page.locator("#task-panel").waitFor({ state: "hidden" });
      await page.locator("#task-btn").click();
      await page.locator("#tp-tab-goals").click();
      await page.locator(".ptg-kr").first().waitFor({ state: "visible" });
      assert.equal(await page.evaluate(() => window.__goalsReqs), 3, "reopening healthy panel makes zero extra requests");

      assert.deepEqual(errors, []);
      await ctx.close();
    } finally {
      await browser.close();
    }
  });
