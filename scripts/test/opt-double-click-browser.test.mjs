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
  );
  allDemoEntries.splice(0, allDemoEntries.length, ...entries);
  readID = entries.at(-1).id;
`;

const slowSayPatch = `
    if (p === "/api/super/say") {
      window.__sayRequests = window.__sayRequests || [];
      window.__sayRequests.push({ re: body.re || "", text: body.text || "", pick: !!body.pick, client_id: body.client_id || "" });
      const delay = Number(window.__sayDelayMs || 0);
      if (delay > 0) await new Promise((resolve) => setTimeout(resolve, delay));
      if (window.__sayDropFor && window.__sayDropFor.has(body.re)) {
        throw new TypeError("Failed to fetch");
      }
      if (window.__sayConflictFor && window.__sayConflictFor.has(body.re)) {
        return new Response(JSON.stringify({
          error: "已经处理过了",
          decision: {
            id: body.re,
            kind: "options",
            status: "done",
            options: ["继续", "取消"],
            answer: { choice: "继续", by: "你", at: new Date().toISOString() },
          },
        }), { status: 409, headers: { "Content-Type": "application/json" } });
      }
      const text = demoExpandMentions(body.text || "", body.mentions);
      return json({ ok: true, entry: duomuSay(text, body.re, body.client_id, !!body.answer), trigger: "t-demo-say", text });
    }
`;

async function openFixture(browser, viewport) {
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
  await context.addInitScript(() => {
    localStorage.setItem("duomu.theme", JSON.stringify("light"));
    localStorage.setItem("duomu.lang", "zh");
    window.__sayDelayMs = 260;
    window.__sayRequests = [];
    window.__sayConflictFor = new Set(["e77820"]);
    window.__sayDropFor = new Set(["e77830"]);
  });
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

      // 3. Network drop (unknown receipt) on e77830:
      // option buttons must stay closed/settled rather than reappearing to invite a new client_id click.
      const dropBtn = page.locator('#super-thread .reply-opts[data-entry="e77830"] .reply-opt[data-opt="方案 A"]');
      await dropBtn.scrollIntoViewIfNeeded();
      if (mobile) await dropBtn.tap();
      else await dropBtn.click();
      await page.waitForTimeout(420);

      assert.equal(await page.locator('#super-thread .reply-opts[data-entry="e77830"]').count(), 0, "unknown receipt must not reopen option buttons");
      await page.locator('#super-thread [data-settled-record="e77830"]').waitFor();

      // 4. Zero console/page errors and zero horizontal overflow.
      const overflow = await page.evaluate(() => ({
        scrollWidth: document.documentElement.scrollWidth,
        clientWidth: document.documentElement.clientWidth,
      }));
      assert.ok(overflow.scrollWidth <= overflow.clientWidth + 1, `horizontal overflow: ${JSON.stringify(overflow)}`);
      assert.deepEqual(errors, [], `unexpected browser errors: ${errors.join("; ")}`);
    });
  }
});
