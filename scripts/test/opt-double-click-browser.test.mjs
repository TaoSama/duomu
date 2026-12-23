import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { test } from "node:test";
import { fileURLToPath, pathToFileURL } from "node:url";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const demo = process.env.DUOMU_TEST_DEMO_DIR
  ? pathToFileURL(process.env.DUOMU_TEST_DEMO_DIR.replace(/\/?$/, "/"))
  : new URL("../../docs/demo/", import.meta.url);
const origin = "http://duomu.test";

const fixture = `
  earlierEntries.length = pinnedIds.length = workers.length = 0;
  agents.forEach((a) => { if (a.status === "blocked") a.status = "idle"; });
  entries.splice(0, entries.length,
    entry("user", "帮忙查下旧容器不清理的问题", { id: "e77809", at: ago(3), topic: "日志清理运维" }),
    entry("collie", "已查清升级后旧容器不清理的根因，并在零中断前提下准备了方案。", {
      id: "e77810", at: ago(2), topic: "日志清理运维",
      options: ["改脚本根治自动清理并配日志轮转（推荐）", "仅手工清理一次"],
    }),
    entry("collie", "另一张模拟多端竞争的确认卡：", {
      id: "e77820", at: ago(1), topic: "日志清理运维",
      options: ["继续", "取消"],
    }),
    entry("collie", "另一张模拟弱网丢包的确认卡：", {
      id: "e77830", at: ago(1), topic: "日志清理运维",
      options: ["方案 A", "方案 B"],
    }),
    entry("collie", "另一张模拟手打精确选项引用竞争的确认卡：", {
      id: "e77840", at: ago(1), topic: "日志清理运维",
      options: ["保持现状", "立即重构"],
    }),
    entry("collie", "另一张模拟代选倒计时取消冲突的确认卡：", {
      id: "e77850", at: ago(1), topic: "日志清理运维",
      options: ["自动执行", "暂缓"],
      auto_pick: {
        state: "scheduled",
        choice: "自动执行",
        deadline: new Date(Date.now() + 300_000).toISOString(),
        rollback: "git revert HEAD",
      },
    }),
    entry("collie", "/goal 执行确认", {
      id: "e77860", at: ago(1), topic: "日志清理运维",
      tone: "leader-decision", options: ["批准执行", "结束任务"],
    }),
  );
  if (typeof autoPickDeadlines !== "undefined") {
    autoPickDeadlines.set("e77850", Date.now() + 300_000);
  }
  const blockedAgent = agents.find((a) => approvals[a.pane_id]);
  if (blockedAgent) blockedAgent.status = "blocked";
  allDemoEntries.splice(0, allDemoEntries.length, ...entries);
  readID = entries.at(-1).id;
`;

const slowSayPatch = `
    if (p === "/api/super/say") {
      window.__sayRequests = window.__sayRequests || [];
      window.__sayRequests.push({ re: body.re || "", text: body.text || "", pick: !!body.pick, answer: !!body.answer, client_id: body.client_id || "" });
      const delay = Number(window.__sayDelayMs || 0);
      if (delay > 0) await new Promise((resolve) => setTimeout(resolve, delay));
      if (window.__sayDropFor && window.__sayDropFor.has(body.re)) {
        throw new TypeError("Failed to fetch");
      }
      if (window.__sayServerErrorFor?.has(body.re)) {
        return json({ error: "Internal Server Error" }, 500);
      }
      if (window.__sayPlainConflictFor && window.__sayPlainConflictFor.has(body.re)) {
        return new Response(JSON.stringify({
          error: "普通非决策引用冲突",
        }), { status: 409, headers: { "Content-Type": "application/json" } });
      }
      if (body.re === "e77860") {
        return json({ error: "Leader 模式设置已更新，请重试" }, 409);
      }
      if (window.__sayConflictFor && window.__sayConflictFor.has(body.re)) {
        const opts = body.re === "e77840" ? ["保持现状", "立即重构"] : ["继续", "取消"];
        return new Response(JSON.stringify({
          error: "已经处理过了",
          decision: {
            id: body.re,
            kind: "options",
            status: "done",
            options: opts,
            answer: { choice: opts[0], by: "你", at: new Date().toISOString() },
          },
        }), { status: 409, headers: { "Content-Type": "application/json" } });
      }
      const text = demoExpandMentions(body.text || "", body.mentions);
      return json({ ok: true, entry: duomuSay(text, body.re, body.client_id, !!body.answer), trigger: "t-demo-say", text });
    }
`;

async function openFixture(browser, viewport, { lang = "zh" } = {}) {
  const mobile = viewport.width === 390;
  const context = await browser.newContext({
    viewport,
    colorScheme: "light",
    deviceScaleFactor: 2,
    isMobile: mobile,
    hasTouch: mobile,
    offline: true,
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  const errors = [];
  await context.addInitScript((initialLang) => {
    localStorage.setItem("duomu.theme", JSON.stringify("light"));
    if (!localStorage.getItem("duomu.lang")) {
      localStorage.setItem("duomu.lang", JSON.stringify(initialLang));
    }
    window.__sayDelayMs = 260;
    window.__sayRequests = [];
    window.__sayConflictFor = new Set(["e77820", "e77840"]);
    window.__sayPlainConflictFor = new Set(["e77809"]);
    window.__sayDropFor = new Set(["e77830"]);
  }, lang);
  await context.route("**/*", async (route) => {
    const url = new URL(route.request().url());
    if (url.origin !== origin) {
      errors.push("Unexpected external request: " + url.origin);
      await route.abort();
      return;
    }
    const asset = new URL(url.pathname === "/" ? "index.html" : "." + url.pathname, demo);
    if (url.pathname === "/demo.js") {
      let source = await readFile(asset, "utf8");
      const marker = "  // The demo opens light";
      assert.ok(source.includes(marker));
      source = source.replace(marker, fixture + marker);
      const sayOrig = `    if (p === "/api/super/say") {\n      const text = demoExpandMentions(body.text || "", body.mentions);\n      return json({ ok: true, entry: duomuSay(text, body.re, body.client_id, !!body.answer), trigger: "t-demo-say", text });\n    }`;
      assert.ok(source.includes(sayOrig), "demo.js /api/super/say block not found");
      source = source.replace(sayOrig, slowSayPatch.trim());
      const cancelOrig = `    if (p === "/api/super/auto-pick/cancel" && method === "POST") {`;
      assert.ok(source.includes(cancelOrig), "demo.js auto-pick/cancel block not found");
      source = source.replace(cancelOrig, `    if (p === "/api/super/auto-pick/cancel" && method === "POST") {\n      if (body.id === "e77850") return json({ error: "倒计时已结束或不存在" }, 409);`);
      const decideOrig = `    if (p === "/api/super/decide" && body.pane) {`;
      assert.ok(source.includes(decideOrig), "demo.js /api/super/decide block not found");
      source = source.replace(decideOrig, `    if (p === "/api/super/decide" && body.pane) {\n      return json({ error: "对话框已经变化，请重新查看后再选" }, 409);`);
      await route.fulfill({ contentType: "text/javascript", body: source });
    } else {
      await route.fulfill({ path: fileURLToPath(asset) });
    }
  });
  const page = await context.newPage();
  page.on("pageerror", (error) => errors.push("pageerror: " + error.message));
  page.on("console", (msg) => {
    if (msg.type() === "error") errors.push("console.error: " + msg.text());
  });
  await page.goto(origin + "/?clean#/collie", { waitUntil: "domcontentloaded" });
  await page.locator('#super-thread .reply-opts[data-entry="e77810"] .reply-opt').first().waitFor();
  return { page, context, errors, mobile };
}

test("option buttons prevent double-click, handle slow-network unknown receipts and 409 conflicts on 1440px and 390px", { skip: !playwright, timeout: 120_000 }, async (t) => {
  const { chromium } = createRequire(import.meta.url)(playwright);
  const browser = await chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM });
  t.after(() => browser.close());

  for (const viewport of [{ width: 1440, height: 900 }, { width: 390, height: 844 }]) {
    await t.test(`${viewport.width}x${viewport.height}`, async (t) => {
      const { page, context, errors, mobile } = await openFixture(browser, viewport);
      t.after(() => context.close());

      // Activate topic filter "日志清理运维" (mirrors filtered-topic main chat).
      const topicChip = page.locator('#ptx-bar [data-ptx-filter="日志清理运维"]');
      if (await topicChip.count()) {
        await topicChip.first().click();
      }

      // 1. Rapid double-click / double-tap on e77810 under slow network (260ms).
      const optSelector = '#super-thread .reply-opts[data-entry="e77810"] .reply-opt[data-opt="改脚本根治自动清理并配日志轮转（推荐）"]';
      const optBtn = page.locator(optSelector);
      await optBtn.scrollIntoViewIfNeeded();

      // Dispatch two back-to-back clicks (second via DOM evaluate to simulate fastest possible double-tap / stale button click).
      await page.evaluate((sel) => {
        const b = document.querySelector(sel);
        if (!b) throw new Error("missing opt button");
        b.click();
        b.click();
      }, optSelector);

      // Immediately after click 1, card must already be settled (no clickable .reply-opt for e77810).
      assert.equal(await page.locator('#super-thread .reply-opts[data-entry="e77810"]').count(), 0);
      await page.waitForTimeout(420);

      const e77810Reqs = await page.evaluate(() => window.__sayRequests.filter((r) => r.re === "e77810"));
      assert.equal(e77810Reqs.length, 1, `expected exactly 1 /api/super/say for e77810, got ${e77810Reqs.length}`);

      const e77810Bubbles = await page.evaluate(() => {
        const msgs = [...document.querySelectorAll("#super-thread .mine .msg.user")];
        return msgs.filter((m) => m.textContent.includes("改脚本根治自动清理并配日志轮转（推荐）")).length;
      });
      assert.equal(e77810Bubbles, 1, `expected exactly 1 reply bubble for e77810, got ${e77810Bubbles}`);
      assert.equal(await page.locator('#super-thread .run-more').count(), 0, "must not fold into 2 replies");
      await page.locator('#super-thread [data-settled-record="e77810"]').waitFor();

      // 2. Backend 409 Conflict (e.g. another tab settled e77820 first):
      // clicking e77820 must NOT leave a duplicate/failed bubble and must settle the card.
      const conflictBtn = page.locator('#super-thread .reply-opts[data-entry="e77820"] .reply-opt[data-opt="继续"]');
      await conflictBtn.scrollIntoViewIfNeeded();
      if (mobile) await conflictBtn.tap();
      else await conflictBtn.click();
      await page.waitForTimeout(420);

      const conflictBubbles = await page.evaluate(() => {
        const msgs = [...document.querySelectorAll("#super-thread .mine .msg.user")];
        return msgs.filter((m) => m.textContent.includes("继续")).length;
      });
      assert.equal(conflictBubbles, 0, "409 Conflict must drop duplicate optimistic bubble");
      assert.equal(await page.locator('#super-thread .reply-opts[data-entry="e77820"]').count(), 0, "409 Conflict must not reopen option buttons");
      await page.locator('#super-thread [data-settled-record="e77820"]').waitFor();
      const zhToast = await page.evaluate(() => [...document.querySelectorAll("#toasts .toast")].map((n) => n.textContent.trim()));
      assert.ok(zhToast.some((t) => t === "已经处理过了"), `expected zh 409 toast, got ${JSON.stringify(zhToast)}`);

      // 3. Network drop (unknown receipt) on e77830:
      // option buttons must stay closed/settled rather than reappearing to invite a new client_id click.
      const dropBtn = page.locator('#super-thread .reply-opts[data-entry="e77830"] .reply-opt[data-opt="方案 A"]');
      await dropBtn.scrollIntoViewIfNeeded();
      if (mobile) await dropBtn.tap();
      else await dropBtn.click();
      await page.waitForTimeout(420);

      assert.equal(await page.locator('#super-thread .reply-opts[data-entry="e77830"]').count(), 0, "unknown receipt must not reopen option buttons");
      await page.locator('#super-thread [data-settled-record="e77830"]').waitFor();
      const dropBubble = page.locator("#super-thread .mine").filter({ hasText: "方案 A" });
      const receiptDetails = dropBubble.locator('.delivery-receipt.warn [data-receipt-action="detail"]');
      const resend = page.locator('#receipt-dialog [data-receipt-action="resend"]');
      await page.evaluate(() => {
        window.__sayDropFor.delete("e77830");
        window.__sayServerErrorFor = new Set(["e77830"]);
      });
      await receiptDetails.click();
      await resend.click();
      await resend.waitFor({ state: "hidden" });
      await receiptDetails.waitFor();
      assert.equal(await page.locator('#super-thread .reply-opts[data-entry="e77830"]').count(), 0);

      await page.evaluate(() => window.__sayServerErrorFor.delete("e77830"));
      await receiptDetails.click();
      await resend.click();
      await dropBubble.locator(".delivery-receipt.ok").waitFor({ timeout: 5000 });
      const dropRequests = await page.evaluate(() => window.__sayRequests.filter((r) => r.re === "e77830"));
      assert.equal(dropRequests.length, 3);
      assert.ok(dropRequests[0].client_id);
      assert.deepEqual(dropRequests.slice(1), [dropRequests[0], dropRequests[0]], "resends after network and 500 failures must reuse the original client_id");
      assert.equal(await dropBubble.count(), 1);

      // 4. Manual quoted exact option label hitting 409 Conflict (e77840):
      // quoting the card and typing its exact option text must NOT leave a failed bubble.
      await page.evaluate(() => {
        const btn = document.querySelector('#super-thread .re-btn[data-re="e77840"]');
        if (!btn) throw new Error("missing quote button for e77840");
        btn.click();
      });
      await page.locator("#re-draft:not([hidden])").waitFor();
      await page.locator("#super-input").fill("保持现状");
      await page.evaluate(() => document.querySelector("#super-composer")?.requestSubmit());
      await page.waitForTimeout(420);

      const manualConflictBubbles = await page.evaluate(() => {
        const msgs = [...document.querySelectorAll("#super-thread .mine .msg.user")];
        return msgs.filter((m) => m.textContent.includes("保持现状")).length;
      });
      assert.equal(manualConflictBubbles, 0, "manual quoted exact option 409 must drop duplicate/failed optimistic bubble");
      assert.equal(await page.locator('#super-thread .reply-opts[data-entry="e77840"]').count(), 0, "manual quoted 409 must settle option card");
      await page.locator('#super-thread [data-settled-record="e77840"]').waitFor();

      // 4b. Ordinary non-decision quote (e77809, no options) hitting a generic 409 without decision:
      // must preserve the failed optimistic bubble and must NOT mark e77809 settled.
      await page.evaluate(() => {
        const btn = document.querySelector('#super-thread .re-btn[data-re="e77809"]');
        if (!btn) throw new Error("missing quote button for e77809");
        btn.click();
      });
      await page.locator("#re-draft:not([hidden])").waitFor();
      await page.locator("#super-input").fill("普通引用补充");
      await page.evaluate(() => document.querySelector("#super-composer")?.requestSubmit());
      const plainBubble = page.locator("#super-thread .mine").filter({ hasText: "普通引用补充" });
      const plainRetry = plainBubble.locator('[data-receipt-action="retry"]');
      await plainRetry.waitFor();
      assert.equal(await plainBubble.count(), 1);
      assert.equal(await page.locator('#super-thread [data-settled-record="e77809"]').count(), 0, "ordinary non-decision message must not be marked settled");
      await page.evaluate(() => window.__sayPlainConflictFor.delete("e77809"));
      if (mobile) await plainRetry.tap();
      else await plainRetry.click();
      await plainBubble.locator(".delivery-receipt.ok").waitFor({ timeout: 5000 });
      const plainRequests = await page.evaluate(() => window.__sayRequests.filter((r) => r.re === "e77809"));
      assert.equal(plainRequests.length, 2);
      assert.ok(plainRequests[0].client_id);
      assert.deepEqual(plainRequests[1], plainRequests[0], "retry must resend the same quote and client_id");
      assert.equal(await plainBubble.count(), 1);

      // A Leader version conflict leaves the preset choice open and the failed reply retryable.
      const goalBtn = page.locator('#super-thread .reply-opts[data-entry="e77860"] .reply-opt[data-opt="批准执行"]');
      if (mobile) await goalBtn.tap();
      else await goalBtn.click();
      await page.locator("#super-thread .receipt-reason, #toasts .toast")
        .filter({ hasText: "Leader 模式设置已更新，请重试" }).waitFor();
      const goalRequests = await page.evaluate(() => window.__sayRequests.filter((r) => r.re === "e77860"));
      assert.equal(goalRequests.length, 1);
      assert.equal(goalRequests[0].pick, true);
      const goalBubble = page.locator("#super-thread .mine").filter({ hasText: "批准执行" });
      assert.equal(await goalBubble.count(), 1, "Leader 409 must preserve the failed choice bubble");
      assert.equal(await goalBubble.locator('[data-receipt-action="retry"]').count(), 1);
      assert.equal(await page.locator('#super-thread [data-settled-record="e77860"]').count(), 0);
      assert.ok(await goalBtn.isEnabled(), "Leader 409 must reopen the preset choice");

      // 5. English UI (after language switch + reload): 409 Conflict toasts must be English with zero Chinese characters,
      // covering preset option click (e77820), manual quoted exact option (e77840), cancel auto-pick (e77850),
      // and terminal dialog conflict (/api/super/decide).
      await page.evaluate(() => window.DuomuI18n.setLang("en"));
      await page.reload({ waitUntil: "domcontentloaded" });
      await page.locator('#super-thread .reply-opts[data-entry="e77820"] .reply-opt').first().waitFor();
      assert.equal(await page.evaluate(() => document.documentElement.lang), "en");

      const enConflictBtn = page.locator('#super-thread .reply-opts[data-entry="e77820"] .reply-opt[data-opt="继续"]');
      await enConflictBtn.scrollIntoViewIfNeeded();
      if (mobile) await enConflictBtn.tap();
      else await enConflictBtn.click();
      await page.waitForTimeout(420);

      const enBtnToasts = await page.evaluate(() => [...document.querySelectorAll("#toasts .toast")].map((n) => n.textContent.trim()));
      assert.ok(enBtnToasts.some((t) => t === "Already resolved"), `expected English 409 toast, got ${JSON.stringify(enBtnToasts)}`);
      assert.ok(enBtnToasts.every((t) => !/[\u4e00-\u9fff]/.test(t)), `English 409 toast leaked Chinese: ${JSON.stringify(enBtnToasts)}`);
      assert.equal(await page.locator('#super-thread [data-settled-record="e77820"]').count(), 1);

      await page.evaluate(() => {
        const toastsEl = document.querySelector("#toasts");
        if (toastsEl) toastsEl.innerHTML = "";
        const btn = document.querySelector('#super-thread .re-btn[data-re="e77840"]');
        if (!btn) throw new Error("missing quote button for e77840 after reload");
        btn.click();
      });
      await page.locator("#re-draft:not([hidden])").waitFor();
      await page.locator("#super-input").fill("保持现状");
      await page.evaluate(() => document.querySelector("#super-composer")?.requestSubmit());
      await page.waitForTimeout(420);

      const enManualToasts = await page.evaluate(() => [...document.querySelectorAll("#toasts .toast")].map((n) => n.textContent.trim()));
      assert.ok(enManualToasts.some((t) => t === "Already resolved"), `expected English manual-quote 409 toast, got ${JSON.stringify(enManualToasts)}`);
      assert.ok(enManualToasts.every((t) => !/[\u4e00-\u9fff]/.test(t)), `English manual-quote 409 toast leaked Chinese: ${JSON.stringify(enManualToasts)}`);
      const enManualBubbles = await page.evaluate(() => {
        const msgs = [...document.querySelectorAll("#super-thread .mine .msg.user")];
        return msgs.filter((m) => m.textContent.includes("保持现状")).length;
      });
      assert.equal(enManualBubbles, 0, "manual quoted 409 in English mode must leave 0 failed bubbles");
      await page.locator('#super-thread [data-settled-record="e77840"]').waitFor();

      // 5b. Auto-pick cancel 409 in English mode: toast must be localized with zero Chinese.
      await page.evaluate(() => {
        const toastsEl = document.querySelector("#toasts");
        if (toastsEl) toastsEl.innerHTML = "";
      });
      const cancelAutoBtn = page.locator('#super-thread [data-auto-pick-cancel="e77850"]');
      await cancelAutoBtn.waitFor();
      await cancelAutoBtn.scrollIntoViewIfNeeded();
      if (mobile) await cancelAutoBtn.tap();
      else await cancelAutoBtn.click();
      await page.waitForTimeout(250);

      const enCancelToasts = await page.evaluate(() => [...document.querySelectorAll("#toasts .toast")].map((n) => n.textContent.trim()));
      assert.ok(enCancelToasts.some((t) => t === "Countdown has ended or does not exist"), `expected English cancel auto-pick 409 toast, got ${JSON.stringify(enCancelToasts)}`);
      assert.ok(enCancelToasts.every((t) => !/[\u4e00-\u9fff]/.test(t)), `English cancel auto-pick toast leaked Chinese: ${JSON.stringify(enCancelToasts)}`);

      // 5c. Terminal dialog conflict 409 in English mode: clicking a blocked agent's .ask choice must show English toast with zero Chinese.
      await page.evaluate(() => {
        const toastsEl = document.querySelector("#toasts");
        if (toastsEl) toastsEl.innerHTML = "";
      });
      const askChoice = page.locator("#super-thread .ask[data-pane] .choice").first();
      await askChoice.waitFor();
      await askChoice.scrollIntoViewIfNeeded();
      if (mobile) await askChoice.tap();
      else await askChoice.click();
      await page.waitForTimeout(250);

      const enDialogToasts = await page.evaluate(() => [...document.querySelectorAll("#toasts .toast")].map((n) => n.textContent.trim()));
      assert.ok(enDialogToasts.some((t) => t === "The dialog has changed — review it again before choosing"), `expected English dialog conflict 409 toast, got ${JSON.stringify(enDialogToasts)}`);
      assert.ok(enDialogToasts.every((t) => !/[\u4e00-\u9fff]/.test(t)), `English dialog conflict toast leaked Chinese: ${JSON.stringify(enDialogToasts)}`);

      // 6. Zero console/page errors and zero horizontal overflow.
      const overflow = await page.evaluate(() => ({
        scrollWidth: document.documentElement.scrollWidth,
        clientWidth: document.documentElement.clientWidth,
      }));
      assert.ok(overflow.scrollWidth <= overflow.clientWidth + 1, `horizontal overflow: ${JSON.stringify(overflow)}`);
      assert.deepEqual(errors, [], `unexpected browser errors: ${errors.join("; ")}`);
    });
  }
});
