// Real browser coverage for the Plan A colleague-search settings card and sheets.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { test } from "node:test";
import { openDemoPage } from "./activity-log-browser-harness.mjs";
import { assertTappable } from "./touch-hit-assert.mjs";

const playwrightPath = process.env.COLLIE_TEST_PLAYWRIGHT;

test("colleague search summary card and editor sheets work across phone, foldable, desktop, EN and dark", { skip: !playwrightPath, timeout: 90000 }, async () => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  const browser = await chromium.launch({ headless: true, executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
  try {
    const viewports = [
      { name: "desktop-1440", width: 1440, height: 900, mobile: false },
      { name: "foldable-710", width: 710, height: 844, mobile: true },
      { name: "phone-390", width: 390, height: 844, mobile: true },
    ];
    for (const vp of viewports) {
      const { context, page } = await openDemoPage(browser, { hash: "#/auto/hooks/ext/kb", width: vp.width, height: vp.height, mobile: vp.mobile });
      const errors = [];
      page.on("pageerror", (err) => errors.push(err.message));
      try {
        const card = page.locator("#kb-group-card");
        await card.waitFor({ state: "visible" });
        await page.locator("#kb-group-open-depts").waitFor({ state: "visible" });

        // Neighboring KB settings cards remain untouched.
        assert.equal(await page.locator("#kb-sets-general").isVisible(), true);
        assert.equal(await page.locator("#kb-model-card").isVisible(), true);
        assert.equal(await page.locator("#kb-rules-mount").count(), 1);

        // Switch defaults off and card fits without horizontal overflow.
        const sw = page.locator("#kb-group-enabled");
        assert.equal(await sw.getAttribute("aria-checked"), "false");
        assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), vp.width, `${vp.name}: no page overflow`);

        // Compact phone height check + visible control height check.
        const inspectBtn = page.locator("#kb-group-inspect");
        const box = await inspectBtn.boundingBox();
        assert.ok(box && box.height >= 31 && box.height <= 34.5, `${vp.name}: inspect btn height ${box?.height}`);
        if (vp.mobile) await assertTappable(inspectBtn, `${vp.name} inspect`);

        // Open 116-department sheet: search, bulk paste, remove, save.
        await page.locator("#kb-group-open-depts").click();
        const dlg = page.locator("#kb-grp-sheet");
        await dlg.waitFor({ state: "visible" });
        assert.match(await dlg.locator("#kb-grp-dept-count").textContent(), /116/);
        assert.equal(await dlg.locator("#kb-grp-dept-save").isDisabled(), true);

        await dlg.locator("#kb-grp-dept-search").fill("内核与驱动");
        assert.match(await dlg.locator("#kb-grp-dept-list").textContent(), /内核与驱动组/);
        await dlg.locator("#kb-grp-dept-search").fill("");

        await dlg.locator("#kb-grp-dept-paste-toggle").click();
        await dlg.locator("#kb-grp-dept-paste").fill("示例组织 / 新增一部门\n示例组织 / 新增二部门");
        await dlg.locator("#kb-grp-dept-paste-apply").click();
        assert.match(await dlg.locator("#kb-grp-dept-count").textContent(), /118/);
        await dlg.locator('[data-kb-grp-rm-dept="0"]').click();
        assert.match(await dlg.locator("#kb-grp-dept-count").textContent(), /117/);

        // No horizontal overflow inside sheet.
        const sheetOv = await dlg.evaluate((el) => el.scrollWidth - el.clientWidth);
        assert.ok(sheetOv <= 1, `${vp.name}: dept sheet overflow ${sheetOv}`);

        await dlg.locator("#kb-grp-dept-save").click();
        await dlg.waitFor({ state: "hidden" });
        assert.match(await page.locator("#kb-group-open-depts").textContent(), /117 个/);

        // Enable search first (pending is real 0), then edit withheld list while ON:
        // sheet warns saving turns search off, and one Save tap turns off then saves.
        await sw.click();
        await page.waitForFunction(() => document.querySelector("#kb-group-enabled")?.getAttribute("aria-checked") === "true");

        // Open withheld content sheet: pre-save turns-off note (no paid model until mention changes), bulk paste, unapplied paste guard, EN switch, phone kb-open, conflict merge, save -> uncounted -> checking progress.
        await page.locator("#kb-group-open-block").click();
        await dlg.waitFor({ state: "visible" });
        assert.match(await dlg.locator("#kb-grp-recheck-note").textContent(), /保存先关搜索，需手动再开/);
        assert.equal(await dlg.locator("#kb-grp-block-save").isDisabled(), true);

        await dlg.locator("#kb-grp-block-paste-toggle").click();
        await dlg.locator("#kb-grp-block-paste").fill("示例屏蔽词-新");
        await dlg.locator("#kb-grp-block-paste-apply").click();
        assert.match(await dlg.locator("#kb-grp-recheck-note").textContent(), /先关搜索.*付费小模型重判.*手动再开/);
        await dlg.locator("#kb-grp-block-paste-toggle").click();
        await dlg.locator("#kb-grp-block-paste").fill("保留中的草稿行");

        // Regression #3: switching language to English while sheet is open preserves draft at all three widths (1440/710/390).
        await page.evaluate(() => { globalThis.DuomuI18n?.setLang("en"); });
        await page.waitForFunction(() =>
          /Colleague search/.test(document.querySelector("#kb-group-card")?.textContent || "") &&
          /Withheld content/.test(document.querySelector("#kb-grp-sheet h3")?.textContent || ""),
          null, { timeout: 5000 });
        assert.equal(await dlg.isVisible(), true, `${vp.name}: sheet stays open after switching to EN`);
        assert.match(await dlg.locator("#kb-grp-block-list").textContent(), /示例屏蔽词-新/, `${vp.name}: added item survives EN switch`);
        assert.equal(await dlg.locator("#kb-grp-block-paste").inputValue(), "保留中的草稿行", `${vp.name}: paste draft survives EN switch`);
        const recheckNote = dlg.locator("#kb-grp-recheck-note");
        await recheckNote.waitFor({ state: "visible" });
        assert.equal(await recheckNote.textContent(), "Turns off search · Paid recheck · Restart manually", `${vp.name}: compact EN cost line`);
        if (vp.name === "phone-390") {
          const noteBox = await recheckNote.boundingBox();
          assert.ok(noteBox && noteBox.height <= 22, `phone-390 EN cost line must stay single-line, got height ${noteBox?.height}`);
        }
        await page.evaluate(() => { globalThis.DuomuI18n?.setLang("zh"); });
        await page.waitForFunction(() =>
          /同事搜知识库/.test(document.querySelector("#kb-group-card")?.textContent || "") &&
          /不给的内容/.test(document.querySelector("#kb-grp-sheet h3")?.textContent || ""),
          null, { timeout: 5000 });
        assert.equal(await dlg.locator("#kb-grp-block-paste").inputValue(), "保留中的草稿行", `${vp.name}: paste draft survives ZH switch`);

        // Regression #4: on a phone, opening the virtual keyboard (kb-open + --vh: 440px) lifts the sheet above the keyboard.
        if (vp.name === "phone-390") {
          await page.evaluate(() => {
            document.documentElement.classList.add("kb-open");
            document.documentElement.style.setProperty("--vh", "440px");
            document.documentElement.style.setProperty("--vtop", "0px");
            document.querySelector("#kb-grp-block-paste")?.scrollIntoView({ block: "nearest" });
          });
          const rects = await page.evaluate(() => {
            const r = (sel) => {
              const el = document.querySelector(sel);
              const b = el.getBoundingClientRect();
              return { top: b.top, bottom: b.bottom, mb: getComputedStyle(el).marginBottom };
            };
            return { sheet: r("#kb-grp-sheet"), paste: r("#kb-grp-block-paste"), save: r("#kb-grp-block-save") };
          });
          assert.ok(rects.sheet.top >= 0 && rects.sheet.bottom <= 441, `phone kb-open sheet rect: ${JSON.stringify(rects.sheet)}`);
          assert.ok(rects.save.top >= 0 && rects.save.bottom <= 441, `phone kb-open save rect: ${JSON.stringify(rects.save)}`);
          assert.ok(rects.paste.top >= 0 && rects.paste.bottom <= 441, `phone kb-open paste rect: ${JSON.stringify(rects.paste)}`);
          await page.evaluate(() => {
            document.documentElement.classList.remove("kb-open");
            document.documentElement.style.removeProperty("--vh");
            document.documentElement.style.removeProperty("--vtop");
          });
        }

        // Regression #7 (paste guard): clicking Save while unapplied text sits in paste box must NOT discard it.
        await dlg.locator("#kb-grp-block-save").click();
        await dlg.locator(".kb-grp-alert").waitFor({ state: "visible" });
        assert.match(await dlg.locator(".kb-grp-alert").textContent(), /未加入名单/);
        assert.equal(await dlg.locator("#kb-grp-block-paste").inputValue(), "保留中的草稿行");
        await dlg.locator("#kb-grp-block-paste").fill("");

        // Inject a 409 conflict on step 2 (the block-list save after turn-off): search stays OFF, sheet stays open and keeps edits.
        await page.evaluate(() => {
          const prev = window.fetch;
          let postN = 0;
          window.fetch = async (input, init) => {
            const url = typeof input === "string" ? input : input.url;
            if (init?.method === "POST" && url.includes("/api/super/kb/group")) {
              postN++;
              if (postN === 2) {
                return new Response(JSON.stringify({ error: "changed", code: "changed" }), { status: 409, headers: { "Content-Type": "application/json" } });
              }
            }
            return prev(input, init);
          };
        });
        await dlg.locator("#kb-grp-block-save").click();
        await dlg.locator(".kb-grp-alert").waitFor({ state: "visible" });
        assert.equal(await dlg.isVisible(), true);
        assert.equal(await page.locator("#kb-group-enabled").getAttribute("aria-checked"), "false", `${vp.name}: stayed off after step 2 failure`);
        assert.match(await dlg.locator("#kb-grp-block-list").textContent(), /示例屏蔽词-新/);

        // Retry succeeds: stays off, pending is "not counted yet" (never 0) and the switch is unavailable.
        await dlg.locator("#kb-grp-block-save").click();
        await dlg.waitFor({ state: "hidden" });
        await card.locator(".kb-grp-prog").waitFor({ state: "visible" });
        assert.equal(await page.locator("#kb-group-enabled").getAttribute("aria-checked"), "false", `${vp.name}: never turned back on automatically`);
        assert.match(await card.locator(".kb-grp-prog").textContent(), /未统计/);
        assert.match(await card.locator(".kb-grp-stats").textContent(), /未统计/);
        assert.doesNotMatch(await card.locator(".kb-grp-stats").textContent(), /待判\s*0/);
        assert.equal(await page.locator("#kb-group-enabled").isDisabled(), true, `${vp.name}: switch unavailable while uncounted`);

        // Wait for next poll (~3s) or trigger inspect; once pending > 0 arrives, switch stays unavailable.
        await page.waitForFunction(() => /未判完的 340 条暂不给/.test(document.querySelector("#kb-group-card .kb-grp-prog")?.textContent || ""), null, { timeout: 6000 });
        assert.equal(await page.locator("#kb-group-enabled").isDisabled(), true, `${vp.name}: switch unavailable while pending > 0`);

        // Browser regressions for concurrent writers & slow save (run on desktop-1440).
        if (vp.name === "desktop-1440") {
          // Concurrent writer #1 (P0): open withheld sheet during polling; another device saves a newer version with a new restriction;
          // polling fetches the newer version, then Save MUST still send the draft's base version, hit 409, and merge both restrictions.
          await page.locator("#kb-group-open-block").click();
          await dlg.waitFor({ state: "visible" });
          await dlg.locator("#kb-grp-block-paste-toggle").click();
          await dlg.locator("#kb-grp-block-paste").fill("本端新增词");
          await dlg.locator("#kb-grp-block-paste-apply").click();

          // Simulate second device adding "另一端屏蔽词" directly on the mock server before the next poll.
          await page.evaluate(async () => {
            const cur = await (await fetch("/api/super/kb/group")).json();
            const dep = await (await fetch("/api/super/asker-departments")).json();
            const res = await fetch("/api/super/kb/group", {
              method: "POST",
              headers: { "Content-Type": "application/json" },
              body: JSON.stringify({
                enabled: false,
                version: cur.version,
                takeover: cur.takeover,
                departments: dep.digest,
                block: [{ text: "另一端屏蔽词", mention: true }, ...cur.block],
              }),
            });
            if (!res.ok) throw new Error("second writer failed: " + res.status);
          });
          // Let at least one poll tick fire before saving.
          await page.waitForTimeout(3300);
          await dlg.locator("#kb-grp-block-save").click();
          await dlg.locator(".kb-grp-alert").waitFor({ state: "visible" });
          assert.match(await dlg.locator(".kb-grp-alert").textContent(), /合并/);
          const mergedText = await dlg.locator("#kb-grp-block-list").textContent();
          assert.match(mergedText, /另一端屏蔽词/, "concurrent writer's restriction merged into sheet");
          assert.match(mergedText, /本端新增词/, "local addition kept after merge");

          // Slow save regression (#7): delay POST, assert controls lock, close + open depts sheet -> stale reply must not close depts sheet.
          await page.evaluate(() => {
            const prev = window.fetch;
            window.__releaseSlowSave = null;
            let delayed = false;
            window.fetch = (input, init) => {
              const url = typeof input === "string" ? input : input.url;
              if (!delayed && init?.method === "POST" && url.includes("/api/super/kb/group")) {
                delayed = true;
                return new Promise((resolve) => {
                  window.__releaseSlowSave = () => resolve(prev(input, init));
                });
              }
              return prev(input, init);
            };
          });
          await dlg.locator("#kb-grp-block-save").click();
          await page.waitForFunction(() => typeof window.__releaseSlowSave === "function");
          assert.equal(await dlg.locator("#kb-grp-block-search").isDisabled(), true, "search locked during slow save");
          assert.equal(await dlg.locator('[data-kb-grp-rm-block="0"]').isDisabled(), true, "remove button locked during slow save");
          assert.equal(await dlg.locator('[data-kb-grp-tab="names"]').isDisabled(), true, "tab locked during slow save");

          // Close withheld sheet and open departments sheet while slow save is still in flight.
          await dlg.locator('[data-kb-grp-act="close"]').first().click();
          await dlg.waitFor({ state: "hidden" });
          await page.locator("#kb-group-open-depts").click();
          await dlg.waitFor({ state: "visible" });
          assert.match(await dlg.locator("h3").textContent(), /可提问部门/);
          await page.evaluate(() => window.__releaseSlowSave());
          await page.waitForTimeout(200);
          assert.equal(await dlg.isVisible(), true, "old slow save must not close newly opened departments sheet");
          assert.match(await dlg.locator("h3").textContent(), /可提问部门/);

          // Concurrent writer #2 (departments): another device removes a department -> 409 merges without resurrecting removed dept.
          const firstDept = (await dlg.locator(".kb-grp-item-name").first().textContent()).trim();
          await dlg.locator("#kb-grp-dept-paste-toggle").click();
          await dlg.locator("#kb-grp-dept-paste").fill("示例组织 / 并发新增部门");
          await dlg.locator("#kb-grp-dept-paste-apply").click();
          await page.evaluate(async (rmName) => {
            const cur = await (await fetch("/api/super/asker-departments")).json();
            const res = await fetch("/api/super/asker-departments", {
              method: "POST",
              headers: { "Content-Type": "application/json" },
              body: JSON.stringify({
                digest: cur.digest,
                departments: cur.departments.filter((d) => d !== rmName),
              }),
            });
            if (!res.ok) throw new Error("dept writer failed: " + res.status);
          }, firstDept);
          await dlg.locator("#kb-grp-dept-save").click();
          await dlg.locator(".kb-grp-alert").waitFor({ state: "visible" });
          assert.match(await dlg.locator(".kb-grp-alert").textContent(), /合并/);
          await dlg.locator("#kb-grp-dept-search").fill(firstDept);
          assert.match(await dlg.locator("#kb-grp-dept-list").textContent(), /没有匹配项/, "removed dept must not be resurrected");
          await dlg.locator("#kb-grp-dept-search").fill("");
          await dlg.locator("#kb-grp-dept-save").click();
          await dlg.waitFor({ state: "hidden" });
        }

        // Inspect ("查原因") sheet opens and filters.
        await inspectBtn.click();
        await dlg.waitFor({ state: "visible" });
        await dlg.locator(".kb-grp-hit-row").first().waitFor({ state: "visible" });
        await dlg.locator('[data-kb-grp-act="close"]').first().click();
        await dlg.waitFor({ state: "hidden" });

        // Dark mode + English check on desktop & phone.
        if (vp.name !== "foldable-710") {
          await page.evaluate(() => {
            document.documentElement.setAttribute("data-theme", "dark");
            globalThis.DuomuI18n?.setLang("en");
          });
          assert.match(await card.textContent(), /Colleague search/);
          assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), vp.width, `${vp.name} EN dark: no overflow`);
        }

        assert.deepEqual(errors, [], `${vp.name}: page errors`);
      } finally {
        await context.close();
      }
    }
  } finally {
    await browser.close();
  }
});

test("round 3 P2: language switch during delayed two-step save (turn off then save) updates new card from 18 to 17 mentions", { skip: !playwrightPath, timeout: 60000 }, async () => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  const browser = await chromium.launch({ headless: true, executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
  try {
    const { context, page } = await openDemoPage(browser, { hash: "#/auto/hooks/ext/kb", width: 1440, height: 900, mobile: false });
    const errors = [];
    page.on("pageerror", (err) => errors.push(err.message));
    try {
      const card = page.locator("#kb-group-card");
      await card.waitFor({ state: "visible" });
      const sw = page.locator("#kb-group-enabled");
      await page.waitForFunction(() => document.querySelector("#kb-group-enabled")?.disabled === false);
      assert.match(await page.locator("#kb-group-open-block").textContent(), /提到 18 · 按名 14/);

      // Enable search first from real pending=0 so saving a withheld change runs the real 2-step flow.
      await sw.click();
      await page.waitForFunction(() => document.querySelector("#kb-group-enabled")?.getAttribute("aria-checked") === "true");

      // Record every POST /api/super/kb/group and delay step 1 (turn-off).
      await page.evaluate(() => {
        const prev = window.fetch;
        window.__twoStepPosts = [];
        window.__releaseStep1 = null;
        window.fetch = async (input, init) => {
          const url = typeof input === "string" ? input : input.url;
          if (init?.method === "POST" && url.includes("/api/super/kb/group")) {
            const body = JSON.parse(init.body);
            const mentions = (body.block || []).filter((b) => b.mention).length;
            const rec = { enabled: body.enabled, version: body.version, mentions };
            window.__twoStepPosts.push(rec);
            if (window.__twoStepPosts.length === 1) {
              return new Promise((resolve) => {
                window.__releaseStep1 = () => resolve(prev(input, init));
              });
            }
          }
          return prev(input, init);
        };
      });

      await page.locator("#kb-group-open-block").click();
      const dlg = page.locator("#kb-grp-sheet");
      await dlg.waitFor({ state: "visible" });
      await dlg.locator('[data-kb-grp-rm-block="0"]').click();
      await dlg.locator("#kb-grp-block-save").click();
      await page.waitForFunction(() => typeof window.__releaseStep1 === "function");

      // Switch to English while step 1 is still in flight.
      await page.evaluate(() => { globalThis.DuomuI18n?.setLang("en"); });
      await page.waitForFunction(() => /Colleague search/.test(document.querySelector("#kb-group-card")?.textContent || ""), null, { timeout: 5000 });

      // Release step 1 -> step 2 runs -> new card MUST reflect off, 17 mentions, uncounted, and start polling.
      await page.evaluate(() => window.__releaseStep1());
      await dlg.waitFor({ state: "hidden" });
      await page.waitForFunction(() => /17 mention · 14 exact/.test(document.querySelector("#kb-group-open-block")?.textContent || ""), null, { timeout: 5000 });
      assert.equal(await page.locator("#kb-group-enabled").getAttribute("aria-checked"), "false");
      assert.equal(await page.locator("#kb-group-enabled").isDisabled(), true);
      assert.match(await card.textContent(), /Not counted yet/);

      const posts = await page.evaluate(() => window.__twoStepPosts);
      assert.equal(posts.length, 2, `must execute 2-step save, got ${JSON.stringify(posts)}`);
      assert.deepEqual(posts[0], { enabled: false, version: posts[0].version, mentions: 18 }, "step 1 turns off with old 18 mentions");
      assert.deepEqual(posts[1], { enabled: false, version: posts[0].version + 1, mentions: 17 }, "step 2 saves new 17 mentions on bumped version");

      // Polling must also be running on the new card and advance from uncounted to 340 pending.
      await page.waitForFunction(() => /340 unchecked items/.test(document.querySelector("#kb-group-card")?.textContent || ""), null, { timeout: 6000 });
      assert.deepEqual(errors, []);
    } finally {
      await context.close();
    }
  } finally {
    await browser.close();
  }
});

test("round 3 P1 #1 & #2 (two real tabs): delayed pre-leave GET and delayed OFF receipt cannot regress state", { skip: !playwrightPath, timeout: 90000 }, async () => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  const browser = await chromium.launch({ headless: true, executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
  try {
    // Shared mock server wired into both real tabs via window.__kbSharedBridge exposed on the BrowserContext.
    const { context, page: pageA } = await openDemoPage(browser, { hash: "#/auto/hooks/ext/kb", width: 1280, height: 844, mobile: false });
    try {
      const server = {
        cfg: {
          enabled: false, version: 1, takeover: 1, allowed: 18, blocked: 6, pending: 0,
          block: [{ text: "示例屏蔽词-一", mention: true }, { text: "示例按名-一" }],
        },
        depts: {
          digest: "d-shared", count: 2, at: "2026-12-01T10:00:00Z",
          departments: ["示例组织 / 部门甲", "示例组织 / 部门乙"],
        },
        posts: [],
        aGets: 0,
        delayNextAGet: false,
        releaseAGet: null,
        delayNextAPost: false,
        releaseAPost: null,
        nextEnablePending: 0,
      };

      const installBridge = async (page, tabName) => {
        await page.exposeFunction("__kbBridge", async (method, path, rawBody) => {
          if (path === "/api/super/asker-departments") {
            return { status: 200, data: structuredClone(server.depts) };
          }
          if (method === "GET") {
            if (tabName === "A") server.aGets++;
            const snap = structuredClone(server.cfg);
            if (tabName === "A" && server.delayNextAGet) {
              server.delayNextAGet = false;
              await new Promise((resolve) => { server.releaseAGet = resolve; });
            }
            return { status: 200, data: snap };
          }
          const body = JSON.parse(rawBody);
          server.posts.push({ tab: tabName, enabled: body.enabled, version: body.version });
          if (body.version !== server.cfg.version || body.departments !== server.depts.digest) {
            return { status: 409, data: { error: "changed", code: "changed" } };
          }
          if (body.enabled && server.cfg.pending !== 0) {
            return { status: 409, data: { error: "pending", code: "pending" } };
          }
          server.cfg = {
            ...server.cfg,
            enabled: Boolean(body.enabled),
            block: body.block,
            version: server.cfg.version + 1,
            pending: body.enabled ? server.nextEnablePending : null,
          };
          const receipt = structuredClone(server.cfg);
          if (tabName === "A" && server.delayNextAPost) {
            server.delayNextAPost = false;
            await new Promise((resolve) => { server.releaseAPost = resolve; });
          }
          return { status: 200, data: receipt };
        });
        await page.evaluate(() => {
          const origFetch = window.fetch.bind(window);
          window.fetch = async (input, init) => {
            const url = new URL(typeof input === "string" ? input : input.url, location.href);
            if (url.pathname === "/api/super/kb/group" || url.pathname === "/api/super/asker-departments") {
              const method = (init?.method || "GET").toUpperCase();
              const res = await window.__kbBridge(method, url.pathname, init?.body || "");
              return new Response(JSON.stringify(res.data), { status: res.status, headers: { "Content-Type": "application/json" } });
            }
            return origFetch(input, init);
          };
        });
      };

      const baseUrl = pageA.url().split("#")[0];
      await pageA.goto(baseUrl + "#/auto/timers");
      await pageA.waitForFunction(() => typeof window.fetch === "function" && !document.querySelector("#kb-group-card"));
      await installBridge(pageA, "A");

      const pageB = await context.newPage();
      await pageB.goto(baseUrl + "#/auto/timers");
      await pageB.waitForFunction(() => typeof window.fetch === "function" && !document.querySelector("#kb-group-card"));
      await installBridge(pageB, "B");

      // === Scenario 1 (P1 #1): Delayed pre-leave GET on Tab A while Tab B enables search (v2, pending: 9) ===
      server.delayNextAGet = true;
      await pageA.evaluate(() => { location.hash = "#/auto/hooks/ext/kb"; });
      await pageA.locator("#kb-group-card").waitFor({ state: "visible" });
      await pageA.waitForTimeout(150);
      assert.equal(typeof server.releaseAGet, "function", "Tab A initial GET is delayed");

      // Tab A navigates away from KB settings.
      await pageA.evaluate(() => { location.hash = "#/auto/timers"; });
      await pageA.waitForFunction(() => !document.querySelector("#kb-group-card"));

      // Tab B opens KB settings and enables search (v1 -> v2, enabled: true, pending: 9).
      server.nextEnablePending = 9;
      await pageB.evaluate(() => { location.hash = "#/auto/hooks/ext/kb"; });
      await pageB.locator("#kb-group-enabled").waitFor({ state: "visible" });
      await pageB.waitForFunction(() => document.querySelector("#kb-group-enabled")?.disabled === false);
      await pageB.locator("#kb-group-enabled").click();
      await pageB.waitForFunction(() => document.querySelector("#kb-group-enabled")?.getAttribute("aria-checked") === "true");
      assert.equal(server.cfg.version, 2);
      assert.equal(server.cfg.enabled, true);

      // Tab A returns to KB settings and loads v2 (on, pending: 9).
      await pageA.evaluate(() => { location.hash = "#/auto/hooks/ext/kb"; });
      await pageA.locator("#kb-group-enabled").waitFor({ state: "visible" });
      await pageA.waitForFunction(() => document.querySelector("#kb-group-enabled")?.getAttribute("aria-checked") === "true");

      // Release Tab A's old delayed v1 GET!
      server.releaseAGet();
      const getsBeforePoll = server.aGets;
      await pageA.waitForTimeout(3600);
      assert.ok(server.aGets > getsBeforePoll, `Tab A must keep polling after stale GET, gets ${getsBeforePoll} -> ${server.aGets}`);
      assert.equal(await pageA.locator("#kb-group-enabled").getAttribute("aria-checked"), "true");

      // Tab A taps OFF -> must send enabled: false with version 2 and turn server OFF.
      await pageA.locator("#kb-group-enabled").click();
      await pageA.waitForFunction(() => document.querySelector("#kb-group-enabled")?.getAttribute("aria-checked") === "false");
      const offPost = server.posts.at(-1);
      assert.deepEqual(offPost, { tab: "A", enabled: false, version: 2 });
      assert.equal(server.cfg.enabled, false);

      // === Scenario 2 (P1 #2): Delayed OFF receipt on Tab A after Tab B re-enables to newer version ===
      // Advance monotonically (v4 ON -> Tab A commits v5 OFF delayed -> Tab B enables v6 ON).
      server.cfg = { ...server.cfg, enabled: true, version: 4, pending: 0 };
      server.nextEnablePending = 0;
      await pageA.evaluate(() => { location.hash = "#/auto/timers"; });
      await pageA.waitForFunction(() => !document.querySelector("#kb-group-card"));
      await pageA.evaluate(() => { location.hash = "#/auto/hooks/ext/kb"; });
      await pageA.locator("#kb-group-enabled").waitFor({ state: "visible" });
      await pageA.waitForFunction(() => document.querySelector("#kb-group-enabled")?.getAttribute("aria-checked") === "true" && document.querySelector("#kb-group-enabled")?.disabled === false);

      // Tab A clicks OFF (commits v5 on server, response delayed).
      server.delayNextAPost = true;
      await pageA.locator("#kb-group-enabled").click();
      await pageA.waitForTimeout(150);
      assert.equal(typeof server.releaseAPost, "function", "Tab A OFF receipt is delayed");
      assert.equal(server.cfg.version, 5);

      // Tab A leaves page; Tab B sees v5 with pending=0 and re-enables to v6 ON.
      await pageA.evaluate(() => { location.hash = "#/auto/timers"; });
      await pageA.waitForFunction(() => !document.querySelector("#kb-group-card"));
      server.cfg.pending = 0;
      await pageB.evaluate(() => { location.hash = "#/auto/timers"; });
      await pageB.waitForFunction(() => !document.querySelector("#kb-group-card"));
      await pageB.evaluate(() => { location.hash = "#/auto/hooks/ext/kb"; });
      await pageB.locator("#kb-group-enabled").waitFor({ state: "visible" });
      await pageB.waitForFunction(() => document.querySelector("#kb-group-enabled")?.getAttribute("aria-checked") === "false" && document.querySelector("#kb-group-enabled")?.disabled === false);
      await pageB.locator("#kb-group-enabled").click();
      await pageB.waitForFunction(() => document.querySelector("#kb-group-enabled")?.getAttribute("aria-checked") === "true");
      assert.equal(server.cfg.version, 6);
      assert.equal(server.cfg.enabled, true);

      // Tab A returns and loads v6 ON -> switch must be ON and enabled (not stuck busy).
      await pageA.evaluate(() => { location.hash = "#/auto/hooks/ext/kb"; });
      await pageA.locator("#kb-group-enabled").waitFor({ state: "visible" });
      await pageA.waitForFunction(() => document.querySelector("#kb-group-enabled")?.getAttribute("aria-checked") === "true" && document.querySelector("#kb-group-enabled")?.disabled === false);

      // Release Tab A's old delayed v5 OFF receipt -> Tab A MUST stay ON and enabled!
      server.releaseAPost();
      await pageA.waitForTimeout(450);
      assert.equal(await pageA.locator("#kb-group-enabled").getAttribute("aria-checked"), "true", "old v5 OFF receipt must not overwrite v6 ON");
      assert.equal(await pageA.locator("#kb-group-enabled").isDisabled(), false, "switch must stay enabled");
    } finally {
      await context.close();
    }
  } finally {
    await browser.close();
  }
});

test("round 4 P1 (browser): delayed turn-off across language switch + plain 503 on step 2 keeps rebuilt card OFF after closing sheet", { skip: !playwrightPath, timeout: 60000 }, async () => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  const browser = await chromium.launch({ headless: true, executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
  try {
    const { context, page } = await openDemoPage(browser, { hash: "#/auto/hooks/ext/kb", width: 1440, height: 900, mobile: false });
    const errors = [];
    page.on("pageerror", (err) => errors.push(err.message));
    try {
      const card = page.locator("#kb-group-card");
      await card.waitFor({ state: "visible" });
      await page.waitForFunction(() => document.querySelector("#kb-group-enabled")?.disabled === false);

      // Enable search first so saving a withheld change runs step 1 (turn off) then step 2 (save list).
      await page.locator("#kb-group-enabled").click();
      await page.waitForFunction(() => document.querySelector("#kb-group-enabled")?.getAttribute("aria-checked") === "true");

      // Delay step 1 POST; return plain-text HTTP 503 on step 2 POST.
      await page.evaluate(() => {
        const prev = window.fetch;
        window.__r4Posts = 0;
        window.__r4ReleaseStep1 = null;
        window.fetch = async (input, init) => {
          const url = typeof input === "string" ? input : input.url;
          if (init?.method === "POST" && url.includes("/api/super/kb/group")) {
            window.__r4Posts++;
            if (window.__r4Posts === 1) {
              return new Promise((resolve) => {
                window.__r4ReleaseStep1 = () => resolve(prev(input, init));
              });
            }
            if (window.__r4Posts === 2) {
              return new Response("Service Unavailable", { status: 503, statusText: "Service Unavailable", headers: { "Content-Type": "text/plain" } });
            }
          }
          return prev(input, init);
        };
      });

      await page.locator("#kb-group-open-block").click();
      const dlg = page.locator("#kb-grp-sheet");
      await dlg.waitFor({ state: "visible" });
      await dlg.locator('[data-kb-grp-rm-block="0"]').click();
      await dlg.locator("#kb-grp-block-save").click();
      await page.waitForFunction(() => typeof window.__r4ReleaseStep1 === "function");

      // Switch page to English while step 1 is delayed.
      await page.evaluate(() => { globalThis.DuomuI18n?.setLang("en"); });
      await page.waitForFunction(() => /Colleague search/.test(document.querySelector("#kb-group-card")?.textContent || ""), null, { timeout: 5000 });

      // Release step 1 -> step 2 returns plain 503.
      await page.evaluate(() => window.__r4ReleaseStep1());
      await page.waitForFunction(() => /Search was turned off, but the new list was not saved/i.test(document.querySelector("#kb-grp-sheet")?.textContent || ""), null, { timeout: 5000 });

      // Wait ~3.8s and close the sheet, matching the reported sequence.
      await page.waitForTimeout(3800);
      await dlg.locator('[data-kb-grp-act="close"]').first().click();
      await dlg.waitFor({ state: "hidden" });

      const serverState = await page.evaluate(async () => (await fetch("/api/super/kb/group")).json());
      assert.equal(serverState.enabled, false, "server is OFF");
      assert.equal(await page.locator("#kb-group-enabled").getAttribute("aria-checked"), "false", "card switch MUST show OFF matching server");
      assert.deepEqual(errors, []);
    } finally {
      await context.close();
    }
  } finally {
    await browser.close();
  }
});
