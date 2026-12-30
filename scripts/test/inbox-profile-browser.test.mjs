import assert from "node:assert/strict";
import { mkdir } from "node:fs/promises";
import { createRequire } from "node:module";
import { join } from "node:path";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const screenshots = process.env.DUOMU_INBOX_PROFILE_SHOTS;

let browser;
before(async () => {
  if (screenshots) await mkdir(screenshots, { recursive: true });
  if (playwright) browser = await createRequire(import.meta.url)(playwright).chromium.launch();
});
after(async () => { await browser?.close(); });

async function openInbox(t, { width, height, touch = false, lang = "zh", theme = "light" }) {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
    serviceWorkers: "block",
    hasTouch: touch,
    isMobile: touch,
    locale: lang === "en" ? "en-US" : "zh-CN",
    reducedMotion: "reduce",
  });
  t.after(() => context.close());
  await context.addInitScript(({ theme, lang }) => {
    localStorage.setItem("duomu.theme", JSON.stringify(theme));
    localStorage.setItem("duomu.lang", JSON.stringify(lang));
  }, { theme, lang });
  await installDemoRoute(context);
  const page = await context.newPage();
  page.setDefaultTimeout(10000);
  const errors = [];
  page.on("pageerror", (e) => errors.push(e.message));
  page.on("console", (m) => { if (m.type() === "error") errors.push(m.text()); });
  await page.goto("http://collie-test.local/#/auto/inbox");
  await page.waitForSelector("#inbox-rows [data-conv]");
  return { page, errors };
}

async function openConv(page, convId) {
  const row = page.locator(`#inbox-rows [data-conv="${convId}"] .inbox-open`);
  await row.click();
  await page.waitForSelector(`#inbox-detail [data-conv-id="${convId}"] .conv-msgs`);
}

async function assertNoOverflow(page) {
  const overflow = await page.evaluate(() => ({
    docOverflow: document.documentElement.scrollWidth - window.innerWidth,
    bodyOverflow: document.body.scrollWidth - window.innerWidth,
  }));
  assert.ok(overflow.docOverflow <= 1, `document horizontal overflow: ${overflow.docOverflow}px`);
  assert.ok(overflow.bodyOverflow <= 1, `body horizontal overflow: ${overflow.bodyOverflow}px`);
}

test("desktop 1440px: DM and group message avatars open profile cards, bots/self stay non-clickable, and zh/en refreshes", { skip: !playwright, timeout: 60000 }, async (t) => {
  const { page, errors } = await openInbox(t, { width: 1440, height: 900 });

  // 1. DM conversation: clicking peer message bubble opens profile card anchored to the bubble
  await openConv(page, "larkx:oc_2");
  const dmHeadTrigger = page.locator('#inbox-detail .conv-head [data-inbox-profile]');
  const dmMsgTrigger = page.locator('#inbox-detail [data-msg-id="l1"] [data-inbox-profile]');
  assert.equal(await dmHeadTrigger.count(), 1);
  assert.equal(await dmMsgTrigger.count(), 1);
  assert.equal(await page.locator('#inbox-detail [data-msg-id="l-old-1"] [data-inbox-profile]').count(), 0);
  assert.equal(await dmMsgTrigger.evaluate((el) => getComputedStyle(el).cursor), "pointer");

  await dmMsgTrigger.click();
  const sheet = page.locator("dialog.inbox-profile[open]");
  await sheet.waitFor({ state: "visible" });
  await page.waitForSelector("dialog.inbox-profile .profile-fields");
  assert.equal(await sheet.locator(".profile-name").textContent(), "李四");
  assert.equal(await sheet.locator('[data-profile-action="dm"]').count(), 0);
  assert.equal(await dmMsgTrigger.getAttribute("aria-expanded"), "true");
  assert.equal(await dmHeadTrigger.getAttribute("aria-expanded"), "false");

  const dmLayout = await page.evaluate(() => {
    const dlg = document.querySelector("dialog.inbox-profile").getBoundingClientRect();
    const head = document.querySelector("#inbox-detail .conv-head [data-inbox-profile]").getBoundingClientRect();
    const msg = document.querySelector('#inbox-detail [data-msg-id="l1"] [data-inbox-profile]').getBoundingClientRect();
    return {
      inViewport: dlg.left >= 0 && dlg.right <= window.innerWidth && dlg.top >= 0 && dlg.bottom <= window.innerHeight,
      dlgTop: dlg.top,
      headBottom: head.bottom,
      msgTop: msg.top,
    };
  });
  assert.ok(dmLayout.inViewport, `DM profile sheet outside viewport: ${JSON.stringify(dmLayout)}`);
  await assertNoOverflow(page);
  if (screenshots) await page.screenshot({ path: join(screenshots, "dm-bubble-1440.png") });
  await sheet.locator('[data-profile-action="close"]').click();
  await sheet.waitFor({ state: "hidden" });

  // 2. Group conversation: human sender opens profile card; bot and self avatars stay inert
  await openConv(page, "larkx:oc_5");
  const botMsg = page.locator('#inbox-detail [data-msg-id="r12"]');
  assert.equal(await botMsg.locator("[data-inbox-profile]").count(), 0);
  assert.equal(await page.locator('#inbox-detail [data-msg-id="receipt-none"] [data-inbox-profile]').count(), 0);
  await botMsg.locator(".conv-ava").click();
  assert.equal(await page.locator("dialog.inbox-profile[open]").count(), 0);

  const groupTrigger = page.locator('#inbox-detail [data-msg-id="r13"] [data-inbox-profile]');
  await groupTrigger.scrollIntoViewIfNeeded();
  assert.equal(await groupTrigger.evaluate((el) => getComputedStyle(el).cursor), "pointer");
  await groupTrigger.click();
  await sheet.waitFor({ state: "visible" });
  await page.waitForSelector("dialog.inbox-profile .profile-fields");
  assert.equal(await sheet.locator(".profile-name").textContent(), "林悦");
  assert.equal(await sheet.locator('[data-profile-action="dm"]').count(), 1);
  await assertNoOverflow(page);
  if (screenshots) await page.screenshot({ path: join(screenshots, "group-bubble-1440.png") });

  // 3. Language switch refreshes open card and message avatar labels
  await page.evaluate(() => window.DuomuI18n.setLang("en"));
  await page.waitForFunction(() => document.querySelector("dialog.inbox-profile [data-profile-action='dm']")?.textContent?.includes("Open chat"));
  assert.equal(await groupTrigger.getAttribute("aria-label"), "View profile · 林悦");
  assert.equal(await groupTrigger.getAttribute("data-tip"), "View profile · 林悦");
  await sheet.locator('[data-profile-action="close"]').click();
  assert.deepEqual(errors, []);
});

test("desktop 960px half-screen: group avatar profile sheet fits cleanly without overflow", { skip: !playwright, timeout: 60000 }, async (t) => {
  const { page, errors } = await openInbox(t, { width: 960, height: 900 });
  await openConv(page, "larkx:oc_5");
  const groupTrigger = page.locator('#inbox-detail [data-msg-id="r18"] [data-inbox-profile]');
  await groupTrigger.scrollIntoViewIfNeeded();
  await groupTrigger.click();
  const sheet = page.locator("dialog.inbox-profile[open]");
  await sheet.waitFor({ state: "visible" });
  await page.waitForSelector("dialog.inbox-profile .profile-fields");
  assert.equal(await sheet.locator(".profile-name").textContent(), "陈敏");
  const fits = await page.evaluate(() => {
    const r = document.querySelector("dialog.inbox-profile").getBoundingClientRect();
    return r.left >= 0 && r.right <= window.innerWidth && r.top >= 0 && r.bottom <= window.innerHeight;
  });
  assert.ok(fits, "960px profile sheet overflowed viewport");
  await assertNoOverflow(page);
  if (screenshots) await page.screenshot({ path: join(screenshots, "group-bubble-960.png") });
  assert.deepEqual(errors, []);
});

test("mobile 390px: DM and group message avatars open bottom sheet with 44px touch targets", { skip: !playwright, timeout: 60000 }, async (t) => {
  const { page, errors } = await openInbox(t, { width: 390, height: 844, touch: true });

  await openConv(page, "larkx:oc_2");
  const dmMsgTrigger = page.locator('#inbox-detail [data-msg-id="l1"] [data-inbox-profile]');
  await dmMsgTrigger.scrollIntoViewIfNeeded();
  await dmMsgTrigger.tap();
  const sheet = page.locator("dialog.inbox-profile[open]");
  await sheet.waitFor({ state: "visible" });
  await page.waitForSelector("dialog.inbox-profile .profile-fields");
  assert.equal(await sheet.locator(".profile-name").textContent(), "李四");
  const mobileMetrics = await page.evaluate(() => {
    const closeEl = document.querySelector('dialog.inbox-profile [data-profile-action="close"]');
    const closeBtn = closeEl.getBoundingClientRect();
    const af = getComputedStyle(closeEl, "::after");
    const hasAf = af.content && af.content !== "none" && af.position === "absolute";
    const dlg = document.querySelector("dialog.inbox-profile").getBoundingClientRect();
    return {
      closeW: closeBtn.width, closeH: closeBtn.height,
      closeHitH: Math.max(closeBtn.height, hasAf ? (parseFloat(af.height) || 0) : 0),
      fits: dlg.left >= 0 && dlg.right <= window.innerWidth + 1 && dlg.bottom <= window.innerHeight + 1,
    };
  });
  assert.ok(mobileMetrics.closeW <= 34 && mobileMetrics.closeH <= 34 && mobileMetrics.closeHitH >= 44,
    `mobile close button compact + >=44px hit: ${JSON.stringify(mobileMetrics)}`);
  assert.ok(mobileMetrics.fits, `mobile sheet overflowed: ${JSON.stringify(mobileMetrics)}`);
  await assertNoOverflow(page);
  if (screenshots) await page.screenshot({ path: join(screenshots, "dm-bubble-390.png") });
  await sheet.locator('[data-profile-action="close"]').tap();
  await sheet.waitFor({ state: "hidden" });

  await page.locator("#inbox-detail [data-conv-close]").tap();
  await page.waitForSelector("#inbox-rows [data-conv]");
  await openConv(page, "larkx:oc_5");
  const groupTrigger = page.locator('#inbox-detail [data-msg-id="r13"] [data-inbox-profile]');
  await groupTrigger.scrollIntoViewIfNeeded();
  await groupTrigger.tap();
  await sheet.waitFor({ state: "visible" });
  await page.waitForSelector("dialog.inbox-profile .profile-fields");
  assert.equal(await sheet.locator(".profile-name").textContent(), "林悦");
  await assertNoOverflow(page);
  if (screenshots) await page.screenshot({ path: join(screenshots, "group-bubble-390.png") });
  assert.deepEqual(errors, []);
});

test("desktop 1440px: unconfirmed DM sender stays inert, live recall closes card, and topic reply & row replacement keep anchor", { skip: !playwright, timeout: 60000 }, async (t) => {
  const { page, errors } = await openInbox(t, { width: 1440, height: 900 });

  // Intercept fetch inside the demo page to inject:
  // 1) a DM message carrying only id/at/text (no sender / no profile_sender),
  // 2) a live-recall toggle for l1, and
  // 3) a group topic root + topic reply in larkx:oc_5.
  await page.evaluate(() => {
    const origFetch = window.fetch.bind(window);
    window.__profileRequests = [];
    window.__recallL1 = false;
    window.fetch = async (input, init) => {
      const url = typeof input === "string" ? input : input?.url || "";
      if (url.startsWith("/api/inbox/lark-action") && init?.body) {
        const body = JSON.parse(init.body);
        if (body.action === "get_user_profile") {
          window.__profileRequests.push(body);
          if (body.id === "larkx:oc_5" && body.message_id === "topic-reply-1") {
            return new Response(JSON.stringify({
              profile: { name: "陈敏", department: "平台工程", email: "chen@example.invalid" },
            }), { headers: { "Content-Type": "application/json" } });
          }
        }
        if (body.action === "topic" && body.id === "larkx:oc_5") {
          return new Response(JSON.stringify({
            msgs: [
              {
                id: "r13", conv: "larkx:oc_5", at: new Date(Date.now() - 38 * 60000).toISOString(),
                profile_sender: true, sender_name: "林悦", thread_id: "th_r13", reply_count: 1,
                text: "刚刚发现一个边界情况：已取消订单目前仍计入列表页眉 total_count，这个本次灰度先不动吧？",
              },
              {
                id: "topic-reply-1", conv: "larkx:oc_5", at: new Date(Date.now() - 20 * 60000).toISOString(),
                profile_sender: true, sender_name: "陈敏", thread_id: "th_r13", root_id: "r13",
                text: "收到，话题回复里也确认先不动，留给 v1.4.1。",
              },
            ],
          }), { headers: { "Content-Type": "application/json" } });
        }
      }
      const res = await origFetch(input, init);
      if (url.startsWith("/api/inbox/conv?id=larkx%3Aoc_2") || url.startsWith("/api/inbox/conv/open?id=larkx%3Aoc_2")) {
        const data = await res.json();
        const msgs = (data.msgs || []).map((m) => (window.__recallL1 && m.id === "l1")
          ? { ...m, profile_sender: false, text: "撤回了一条消息", view: { kind: "recalled", nodes: [{ kind: "text", text: "撤回了一条消息" }] } }
          : m);
        msgs.push({ id: "dm-no-sender", at: new Date().toISOString(), text: "无发送者消息" });
        return new Response(JSON.stringify({ ...data, msgs }), { headers: { "Content-Type": "application/json" } });
      }
      if (url.startsWith("/api/inbox/conv?id=larkx%3Aoc_5") || url.startsWith("/api/inbox/conv/open?id=larkx%3Aoc_5")) {
        const data = await res.json();
        const msgs = (data.msgs || []).map((m) => m.id === "r13" ? { ...m, thread_id: "th_r13", reply_count: 1 } : m);
        return new Response(JSON.stringify({ ...data, msgs }), { headers: { "Content-Type": "application/json" } });
      }
      return res;
    };
  });

  // 1. DM message with only id/at/text (no sender) must NOT expose a profile trigger or issue a profile request.
  await openConv(page, "larkx:oc_2");
  const missingSenderRow = page.locator('#inbox-detail [data-msg-id="dm-no-sender"]');
  await missingSenderRow.waitFor({ state: "visible" });
  assert.equal(await missingSenderRow.locator("[data-inbox-profile]").count(), 0);
  await missingSenderRow.locator(".conv-ava").click();
  await page.keyboard.press("Enter");
  assert.equal(await page.locator("dialog.inbox-profile[open]").count(), 0);
  assert.equal(await page.evaluate(() => window.__profileRequests.length), 0);
  if (await page.locator("dialog.lark-inbox-menu[open]").count()) {
    await page.keyboard.press("Escape");
    await page.locator("dialog.lark-inbox-menu[open]").waitFor({ state: "hidden" });
  }

  // 2. Open DM bubble profile card, replace the message row in-place while open, and verify anchor stays on the bubble (not header).
  const dmTrigger = page.locator('#inbox-detail [data-msg-id="l1"] [data-inbox-profile]');
  await dmTrigger.click();
  const sheet = page.locator("dialog.inbox-profile[open]");
  await sheet.waitFor({ state: "visible" });
  await page.waitForSelector("dialog.inbox-profile .profile-fields");
  const topBefore = await sheet.evaluate((el) => el.style.top);

  await page.evaluate(() => {
    const row = document.querySelector('#inbox-detail [data-msg-id="l1"]');
    const clone = row.cloneNode(true);
    clone.querySelector("[data-inbox-profile]").setAttribute("aria-expanded", "false");
    row.replaceWith(clone);
  });
  await page.waitForFunction(() => document.querySelector('#inbox-detail [data-msg-id="l1"] [data-inbox-profile]')?.getAttribute("aria-expanded") === "true");
  assert.equal(await sheet.count(), 1);
  assert.equal(await page.locator('#inbox-detail .conv-head [data-inbox-profile]').getAttribute("aria-expanded"), "false");
  assert.equal(await sheet.evaluate((el) => el.style.top), topBefore);

  // 3. Simulating a live recall removes the trigger and automatically closes the open profile card.
  await page.evaluate(() => {
    window.__recallL1 = true;
    const row = document.querySelector('#inbox-detail [data-msg-id="l1"]');
    const recalled = row.cloneNode(true);
    const btn = recalled.querySelector("[data-inbox-profile]");
    btn.replaceWith(btn.firstElementChild);
    recalled.querySelector(".conv-bubble").textContent = "撤回了一条消息";
    row.replaceWith(recalled);
  });
  await sheet.waitFor({ state: "hidden" });
  assert.equal(await page.locator('#inbox-detail [data-msg-id="l1"] [data-inbox-profile]').count(), 0);

  // 4. Group topic reply avatar opens profile card and stays anchored when the reply row is replaced while open.
  await openConv(page, "larkx:oc_5");
  const openTopicBtn = page.locator('#inbox-detail [data-msg-id="r13"] [data-lark-open-topic]');
  await openTopicBtn.scrollIntoViewIfNeeded();
  await openTopicBtn.click();
  const replyTrigger = page.locator('#inbox-detail [data-msg-id="topic-reply-1"] [data-inbox-profile]');
  await replyTrigger.waitFor({ state: "visible" });
  assert.equal(await replyTrigger.evaluate((el) => getComputedStyle(el).cursor), "pointer");
  assert.equal(await page.locator('#inbox-detail .lark-topic-card[data-msg-id="r13"] [data-inbox-profile] .conv-ava').evaluate((el) => getComputedStyle(el).cursor), "pointer");

  await replyTrigger.click();
  await sheet.waitFor({ state: "visible" });
  await page.waitForSelector("dialog.inbox-profile .profile-fields");
  assert.equal(await sheet.locator(".profile-name").textContent(), "陈敏");
  assert.equal(await replyTrigger.getAttribute("aria-expanded"), "true");

  await page.evaluate(() => {
    const row = document.querySelector('#inbox-detail [data-msg-id="topic-reply-1"]');
    const clone = row.cloneNode(true);
    clone.querySelector("[data-inbox-profile]").setAttribute("aria-expanded", "false");
    row.replaceWith(clone);
  });
  await page.waitForFunction(() => document.querySelector('#inbox-detail [data-msg-id="topic-reply-1"] [data-inbox-profile]')?.getAttribute("aria-expanded") === "true");
  assert.equal(await sheet.count(), 1);
  await assertNoOverflow(page);
  await sheet.locator('[data-profile-action="close"]').click();
  await sheet.waitFor({ state: "hidden" });
  assert.deepEqual(errors, []);
});

test("desktop 1440px and mobile 390px: group avatar API failure shows localized error hint and retry recovers", { skip: !playwright, timeout: 60000 }, async (t) => {
  for (const mode of [
    { name: "1440", width: 1440, height: 900, touch: false },
    { name: "390", width: 390, height: 844, touch: true },
  ]) {
    const { page, errors } = await openInbox(t, mode);
    await page.evaluate(() => {
      const origFetch = window.fetch.bind(window);
      window.__failProfile = true;
      window.fetch = async (input, init) => {
        const url = typeof input === "string" ? input : input?.url || "";
        if (url.startsWith("/api/inbox/lark-action") && init?.body) {
          const body = JSON.parse(init.body);
          if (body.action === "get_user_profile" && window.__failProfile) {
            return new Response(JSON.stringify({ error: "飞书名片暂不可用" }), {
              status: 502,
              headers: { "Content-Type": "application/json" },
            });
          }
        }
        return origFetch(input, init);
      };
    });

    await openConv(page, "larkx:oc_5");
    const groupTrigger = page.locator('#inbox-detail [data-msg-id="r13"] [data-inbox-profile]');
    await groupTrigger.scrollIntoViewIfNeeded();
    if (mode.touch) await groupTrigger.tap();
    else await groupTrigger.click();

    const sheet = page.locator("dialog.inbox-profile[open]");
    await sheet.waitFor({ state: "visible" });
    const errEl = sheet.locator(".profile-error");
    await errEl.waitFor({ state: "visible" });
    assert.equal(await sheet.locator(".profile-name").textContent(), "林悦");
    assert.equal(await errEl.textContent(), "个人信息暂时无法加载");
    const retryBtn = sheet.locator('[data-profile-action="retry"]');
    await retryBtn.waitFor({ state: "visible" });
    assert.ok((await retryBtn.textContent()).includes("重试"));

    if (mode.touch) {
      const retryMetrics = await page.evaluate(() => {
        const el = document.querySelector('dialog.inbox-profile [data-profile-action="retry"]');
        const r = el.getBoundingClientRect();
        const af = getComputedStyle(el, "::after");
        const hasAf = af.content && af.content !== "none" && af.position === "absolute";
        const afRect = hasAf ? { h: parseFloat(af.height) || 0, top: parseFloat(af.top) || 0, bottom: parseFloat(af.bottom) || 0 } : null;
        return {
          h: r.height,
          hitH: afRect ? Math.max(r.height, afRect.h || (r.height - afRect.top - afRect.bottom)) : r.height,
        };
      });
      assert.ok(retryMetrics.h <= 34 && retryMetrics.hitH >= 44,
        `mobile retry button compact + >=44px hit: ${JSON.stringify(retryMetrics)}`);
    }
    await assertNoOverflow(page);
    if (screenshots) await page.screenshot({ path: join(screenshots, `group-error-${mode.name}.png`) });

    // Switching language refreshes the error state into English.
    await page.evaluate(() => window.DuomuI18n.setLang("en"));
    await page.waitForFunction(() => document.querySelector("dialog.inbox-profile .profile-error")?.textContent === "Profile unavailable");
    assert.ok((await retryBtn.textContent()).includes("Retry"));

    // Retry recovers cleanly once the API succeeds.
    await page.evaluate(() => { window.__failProfile = false; });
    if (mode.touch) await retryBtn.tap();
    else await retryBtn.click();
    await page.waitForSelector("dialog.inbox-profile .profile-fields");
    assert.equal(await sheet.locator(".profile-error").count(), 0);
    await assertNoOverflow(page);
    if (mode.touch) await sheet.locator('[data-profile-action="close"]').tap();
    else await sheet.locator('[data-profile-action="close"]').click();
    await sheet.waitFor({ state: "hidden" });
    assert.deepEqual(errors, []);
  }
});

test("mobile 390px: topic reply avatar opens bottom profile sheet cleanly", { skip: !playwright, timeout: 60000 }, async (t) => {
  const { page, errors } = await openInbox(t, { width: 390, height: 844, touch: true });
  await page.evaluate(() => {
    const origFetch = window.fetch.bind(window);
    window.fetch = async (input, init) => {
      const url = typeof input === "string" ? input : input?.url || "";
      if (url.startsWith("/api/inbox/lark-action") && init?.body) {
        const body = JSON.parse(init.body);
        if (body.action === "get_user_profile" && body.id === "larkx:oc_5" && body.message_id === "topic-reply-m1") {
          return new Response(JSON.stringify({
            profile: { name: "陈敏", department: "平台工程", email: "chen@example.invalid" },
          }), { headers: { "Content-Type": "application/json" } });
        }
        if (body.action === "topic" && body.id === "larkx:oc_5") {
          return new Response(JSON.stringify({
            msgs: [
              {
                id: "r13", conv: "larkx:oc_5", at: new Date(Date.now() - 38 * 60000).toISOString(),
                profile_sender: true, sender_name: "林悦", thread_id: "th_r13", reply_count: 1,
                text: "刚刚发现一个边界情况：已取消订单目前仍计入列表页眉 total_count，这个本次灰度先不动吧？",
              },
              {
                id: "topic-reply-m1", conv: "larkx:oc_5", at: new Date(Date.now() - 15 * 60000).toISOString(),
                profile_sender: true, sender_name: "陈敏", thread_id: "th_r13", root_id: "r13",
                text: "收到，话题回复确认留给下个版本。",
              },
            ],
          }), { headers: { "Content-Type": "application/json" } });
        }
      }
      const res = await origFetch(input, init);
      if (url.startsWith("/api/inbox/conv?id=larkx%3Aoc_5") || url.startsWith("/api/inbox/conv/open?id=larkx%3Aoc_5")) {
        const data = await res.json();
        const msgs = (data.msgs || []).map((m) => m.id === "r13" ? { ...m, thread_id: "th_r13", reply_count: 1 } : m);
        return new Response(JSON.stringify({ ...data, msgs }), { headers: { "Content-Type": "application/json" } });
      }
      return res;
    };
  });

  await openConv(page, "larkx:oc_5");
  const openTopicBtn = page.locator('#inbox-detail [data-msg-id="r13"] [data-lark-open-topic]');
  await openTopicBtn.scrollIntoViewIfNeeded();
  await openTopicBtn.tap();
  const replyTrigger = page.locator('#inbox-detail [data-msg-id="topic-reply-m1"] [data-inbox-profile]');
  await replyTrigger.waitFor({ state: "visible" });
  await replyTrigger.scrollIntoViewIfNeeded();
  await replyTrigger.tap();
  const sheet = page.locator("dialog.inbox-profile[open]");
  await sheet.waitFor({ state: "visible" });
  await page.waitForSelector("dialog.inbox-profile .profile-fields");
  assert.equal(await sheet.locator(".profile-name").textContent(), "陈敏");
  await assertNoOverflow(page);
  await sheet.locator('[data-profile-action="close"]').tap();
  await sheet.waitFor({ state: "hidden" });
  assert.deepEqual(errors, []);
});
