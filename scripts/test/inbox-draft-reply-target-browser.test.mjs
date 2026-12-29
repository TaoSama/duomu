import { measureTouchHit } from "./touch-hit-helper.mjs";
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
if (!playwright) throw new Error("Run sh scripts/check.sh --component frontend or set COLLIE_TEST_PLAYWRIGHT.");

let browser;
before(async () => {
  browser = await createRequire(import.meta.url)(playwright).chromium.launch();
});
after(async () => { await browser?.close(); });

async function openHarness(t, { width = 1440, height = 900, touch = false } = {}) {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
    serviceWorkers: "block",
    hasTouch: touch,
    isMobile: touch,
    locale: "zh-CN",
    reducedMotion: "reduce",
  });
  t.after(() => context.close());
  await context.addInitScript(() => {
    localStorage.setItem("duomu.theme", JSON.stringify("light"));
    localStorage.setItem("duomu.lang", JSON.stringify("zh"));
    window.__draftTargetTest = { replies: [], reminders: [], larkActions: [] };
    const origFetch = window.fetch.bind(window);
    const jsonResp = (data, status = 200) => new Response(JSON.stringify(data), {
      status, headers: { "Content-Type": "application/json" },
    });
    const GROUP_ID = "larkx:7000000000000000100";
    const TOPIC_GROUP_ID = "larkx:7000000000000000200";
    const DM_ID = "larkx:7000000000000000300";
    const normalGroup = { id: GROUP_ID, ext: "larkx", chat: "7000000000000000100", name: "后端值班群", kind: "group", label: "飞书", send_as: "self", send_media: "images", on: false, last_at: "2026-12-23T14:00:00Z", preview: "同事甲: 请帮忙确认上线窗口" };
    const topicGroup = { id: TOPIC_GROUP_ID, ext: "larkx", chat: "7000000000000000200", name: "发布话题群", kind: "group", label: "飞书", send_as: "self", send_media: "images", on: false, last_at: "2026-12-23T14:00:00Z", preview: "同事乙: 发布检查清单" };
    const dmConv = { id: DM_ID, ext: "larkx", chat: "7000000000000000300", name: "同事丙", kind: "dm", label: "飞书", send_as: "self", send_media: "images", on: false, last_at: "2026-12-23T14:00:00Z", preview: "同事丙: 下午三点对一下方案？" };
    const ordinaryMsg = (lang = "zh") => ({
      id: "7000000000000000379", conv: GROUP_ID, at: "2026-12-23T14:00:00Z", sender: "u_1", sender_name: "同事甲",
      text: lang === "en" ? "[Image] Please confirm release window" : "[图片] 请帮忙确认上线窗口",
    });
    const olderMsg = (lang = "zh") => ({
      id: "7000000000000000001", conv: GROUP_ID, at: "2026-12-23T11:00:00Z", sender: "u_2", sender_name: "同事丁",
      text: lang === "en" ? "[File] Earlier ordinary group message" : "[文件] 更早一条普通群消息",
    });
    const topicRoot = { id: "7000000000000000999", conv: TOPIC_GROUP_ID, at: "2026-12-23T13:30:00Z", sender: "u_3", sender_name: "同事乙", text: "发布检查清单", thread_id: "7000000000000000998", root_id: "7000000000000000999", reply_count: 1 };
    const reminders = {
      e1001: { href: "#/inbox/larkx/7000000000000000100/7000000000000000379", draft: "好的，今晚 20:00 窗口已确认。", watch_rule_id: "w1", watch_no_ai_footer: true },
      e1002: { href: "#/inbox/larkx/7000000000000000100/7000000000000000001", draft: "收到，更早这条我也一起跟进。", watch_rule_id: "w1", watch_no_ai_footer: true },
      e1003: { href: "#/inbox/larkx/7000000000000000100/7999999999999999999", draft: "不应被预填的跨会话草稿", watch_rule_id: "w1", watch_no_ai_footer: true },
      e1004: { href: "#/inbox/larkx/7000000000000000200/7000000000000000999", draft: "话题清单第 2 项已完成。", watch_rule_id: "w2", watch_no_ai_footer: true },
      e1005: { href: "#/inbox/larkx/7000000000000000300", draft: "可以，下午三点会议室见。", watch_rule_id: "w3", watch_no_ai_footer: true },
      e1006: { href: "#/inbox/larkx/7000000000000000300/7000000000000000301", draft: "不应预填的私聊三段草稿", watch_rule_id: "w3", watch_no_ai_footer: true },
      e1007: { href: "#/inbox/larkx/7000000000000000300", draft: "规则开启尾标后的旧草稿。", watch_rule_id: "w3", watch_no_ai_footer: false },
    };

    const installWrap = () => {
      const prev = window.fetch.bind(window);
      if (prev.__draftTargetWrapped) return;
      const wrapped = async (input, init = {}) => {
        const raw = typeof input === "string" ? input : input.url;
        const url = new URL(raw, location.origin);
        const p = url.pathname;
        const method = (init.method || "GET").toUpperCase();
        const body = init.body && typeof init.body === "string" ? JSON.parse(init.body) : {};
        if (p === "/api/inbox" && method === "GET") {
          const resp = await prev(input, init);
          const data = await resp.json();
          const extra = [normalGroup, topicGroup, dmConv].filter((c) => !data.convs?.some((x) => x.id === c.id));
          return jsonResp({ ...data, convs: [...extra, ...(data.convs || [])] });
        }
        if (p === "/api/inbox/conv" && method === "GET") {
          const id = url.searchParams.get("id");
          const lang = url.searchParams.get("lang") || "zh";
          if (id === GROUP_ID) return jsonResp({ conv: normalGroup, msgs: [ordinaryMsg(lang)], outbox: {}, lark: { topic_mode: false, emoji: [], recent_emoji: [] } });
          if (id === TOPIC_GROUP_ID) return jsonResp({ conv: topicGroup, msgs: [topicRoot], outbox: {}, lark: { topic_mode: true, emoji: [], recent_emoji: [] } });
          if (id === DM_ID) return jsonResp({ conv: dmConv, msgs: [{ id: "7000000000000000301", conv: DM_ID, at: "2026-12-23T14:00:00Z", sender: "u_4", sender_name: "同事丙", text: "下午三点对一下方案？" }], outbox: {}, lark: { topic_mode: false, emoji: [], recent_emoji: [] } });
        }
        if (p === "/api/inbox/lark-action" && method === "POST") {
          window.__draftTargetTest.larkActions.push(body);
          const lang = body.lang || "zh";
          if (body.action === "members") return jsonResp({ members: [{ id: "u_example", name: "测试成员" }] });
          if (body.action === "topic") {
            if (body.id === TOPIC_GROUP_ID && body.message_id === topicRoot.id) return jsonResp({ msgs: [topicRoot] });
            return jsonResp({ error: "该话题不可操作或不属于当前会话" }, 502);
          }
          if (body.action === "read_message") {
            if (body.id === GROUP_ID && body.message_id === "7000000000000000001") return jsonResp({ msgs: [olderMsg(lang)] });
            if (body.id === GROUP_ID && body.message_id === "7000000000000000379") return jsonResp({ msgs: [ordinaryMsg(lang)] });
            return jsonResp({ error: "该消息不可操作或不属于当前会话" }, 502);
          }
        }
        if (p === "/api/inbox/reminder" && method === "GET") {
          const id = url.searchParams.get("id");
          window.__draftTargetTest.reminders.push(id);
          if (reminders[id]) return jsonResp(reminders[id]);
          return jsonResp({ error: "找不到这条草稿" }, 404);
        }
        if (p === "/api/inbox/draft" && method === "POST" && body.id === TOPIC_GROUP_ID) {
          return jsonResp({ status: "done", draft: "测试草稿" });
        }
        if (p === "/api/inbox/draft" && method === "POST" && body.id === DM_ID) {
          return jsonResp({ status: "done", draft: "附件起草结果" });
        }
        if (p === "/api/uploads" && method === "POST" && window.__draftTargetTest.holdUpload) {
          window.__draftTargetTest.holdUpload = false;
          await new Promise((resolve) => { window.__draftTargetTest.releaseUpload = resolve; });
          return jsonResp({ path: "/uploads/delayed.png", name: "delayed.png" });
        }
        if (p === "/api/inbox/reply" && method === "POST") {
          const state = window.__draftTargetTest;
          state.replies.push(body);
          if (state.holdReply) {
            state.holdReply = false;
            await new Promise((resolve) => { state.releaseReply = resolve; });
          }
          return jsonResp({ ok: true, ref: "out-test", state: "sent", conv: body.id === GROUP_ID ? normalGroup : body.id === TOPIC_GROUP_ID ? topicGroup : dmConv });
        }
        return prev(input, init);
      };
      wrapped.__draftTargetWrapped = true;
      window.fetch = wrapped;
    };

    Object.defineProperty(window, "__installDraftTargetWrap", { value: installWrap });
    document.addEventListener("DOMContentLoaded", installWrap);
    const origDefine = Object.defineProperty;
    const timer = setInterval(() => {
      if (window.fetch !== origFetch && !window.fetch.__draftTargetWrapped) {
        installWrap();
        clearInterval(timer);
      }
    }, 5);
  });
  await installDemoRoute(context);
  const page = await context.newPage();
  page.setDefaultTimeout(10000);
  const errors = [];
  page.on("pageerror", (e) => errors.push(e.message));
  await page.goto("http://collie-test.local/?clean#/auto/inbox");
  await page.locator('.inbox-row[data-conv="larkx:7000000000000000100"]').waitFor({ state: "visible" });
  return { page, errors };
}

test("desktop: normal-group ordinary message draft, older fallback, foreign rejection, topic group, and DM draft", async (t) => {
  const { page, errors } = await openHarness(t);

  // 1. Ordinary group message draft: no error banner, quote bar + draft editable + live zh/en sync + 32x32 desktop cancel button + sends quote reply.
  await page.evaluate(() => { location.hash = "#/inbox/larkx/7000000000000000100/7000000000000000379?draft=e1001"; });
  const draftBox = page.locator("#inbox-detail [data-conv-draft-text]");
  await draftBox.waitFor({ state: "visible" });
  assert.equal(await draftBox.inputValue(), "好的，今晚 20:00 窗口已确认。");
  assert.equal(await page.locator("#inbox-detail .conv-banner", { hasText: "该话题不可操作或不属于当前会话" }).count(), 0);
  const quoteBar = page.locator("#inbox-detail .lark-inbox-quote");
  await quoteBar.waitFor({ state: "visible" });
  assert.match(await quoteBar.textContent(), /\[图片\] 请帮忙确认上线窗口/);
  const desktopCancelBox = await page.locator("#inbox-detail [data-lark-cancel-reply]").boundingBox();
  assert.ok(desktopCancelBox && Math.round(desktopCancelBox.width) === 32 && Math.round(desktopCancelBox.height) === 32, `desktop cancel-quote must stay 32x32, got ${JSON.stringify(desktopCancelBox)}`);

  await draftBox.fill("好的，今晚 20:00 窗口已确认（已更新）。");
  await page.evaluate(() => window.DuomuI18n.setLang("en"));
  await page.waitForFunction(() => document.querySelector("#inbox-detail .lark-inbox-quote")?.textContent?.includes("[Image] Please confirm release window"));
  assert.equal(await draftBox.inputValue(), "好的，今晚 20:00 窗口已确认（已更新）。");
  await page.evaluate(() => window.DuomuI18n.setLang("zh"));
  await page.waitForFunction(() => document.querySelector("#inbox-detail .lark-inbox-quote")?.textContent?.includes("[图片] 请帮忙确认上线窗口"));
  assert.equal(await draftBox.inputValue(), "好的，今晚 20:00 窗口已确认（已更新）。");

  await page.locator("#inbox-detail [data-conv-draft-send]").click();
  await page.waitForFunction(() => window.__draftTargetTest.replies.length === 1);
  const firstReply = await page.evaluate(() => window.__draftTargetTest.replies[0]);
  assert.equal(firstReply.id, "larkx:7000000000000000100");
  assert.equal(firstReply.reply_to, "7000000000000000379");
  assert.equal(firstReply.reply_mode, "quote");
  assert.equal(firstReply.reminder_entry_id, "e1001");
  assert.equal(firstReply.text, "好的，今晚 20:00 窗口已确认（已更新）。");

  // 2. Older normal-group message (outside recent window): resolves via read_message fallback and live-switches zh/en while preserving draft text.
  await page.evaluate(() => { location.hash = "#/inbox/larkx/7000000000000000100/7000000000000000001?draft=e1002"; });
  await draftBox.waitFor({ state: "visible" });
  assert.equal(await draftBox.inputValue(), "收到，更早这条我也一起跟进。");
  assert.match(await quoteBar.textContent(), /\[文件\] 更早一条普通群消息/);
  await draftBox.fill("收到，更早这条我也一起跟进（保留草稿）。");
  await page.evaluate(() => window.DuomuI18n.setLang("en"));
  await page.waitForFunction(() => document.querySelector("#inbox-detail .lark-inbox-quote")?.textContent?.includes("[File] Earlier ordinary group message"));
  assert.equal(await draftBox.inputValue(), "收到，更早这条我也一起跟进（保留草稿）。");
  await page.evaluate(() => window.DuomuI18n.setLang("zh"));
  await page.waitForFunction(() => document.querySelector("#inbox-detail .lark-inbox-quote")?.textContent?.includes("[文件] 更早一条普通群消息"));
  assert.equal(await draftBox.inputValue(), "收到，更早这条我也一起跟进（保留草稿）。");
  await page.locator("#inbox-detail [data-conv-draft-send]").click();
  await page.waitForFunction(() => window.__draftTargetTest.replies.length === 2);
  const secondReply = await page.evaluate(() => window.__draftTargetTest.replies[1]);
  assert.equal(secondReply.reply_to, "7000000000000000001");
  assert.equal(secondReply.reply_mode, "quote");
  assert.equal(secondReply.reminder_entry_id, "e1002");

  // 3. Cross-session / foreign target: rejected, composer hidden, reminder never fetched.
  await page.evaluate(() => { location.hash = "#/inbox/larkx/7000000000000000100/7999999999999999999?draft=e1003"; });
  await page.locator("#inbox-detail .conv-banner", { hasText: "不属于当前会话" }).waitFor({ state: "visible" });
  assert.equal(await page.locator("#inbox-detail .conv-dock").count(), 0);
  const fetchedForeign = await page.evaluate(() => window.__draftTargetTest.reminders.includes("e1003"));
  assert.equal(fetchedForeign, false);

  // 4. DM 3-segment link with recent DM message id + matching reminder: must reject with 0 reminder fetches.
  await page.evaluate(() => { location.hash = "#/inbox/larkx/7000000000000000300/7000000000000000301?draft=e1006"; });
  await page.locator("#inbox-detail .conv-banner", { hasText: "不属于当前会话" }).waitFor({ state: "visible" });
  assert.equal(await page.locator("#inbox-detail .conv-dock").count(), 0);
  assert.equal(await page.locator("#inbox-detail .lark-inbox-quote").count(), 0);
  assert.equal(await page.evaluate(() => window.__draftTargetTest.reminders.includes("e1006")), false);

  // 5. Real topic group topic draft: opens topic detail and sends comment.
  await page.evaluate(() => { location.hash = "#/inbox/larkx/7000000000000000200/7000000000000000999?draft=e1004"; });
  await draftBox.waitFor({ state: "visible" });
  assert.equal(await draftBox.inputValue(), "话题清单第 2 项已完成。");
  await page.locator("#inbox-detail [data-conv-draft-send]").click();
  await page.waitForFunction(() => window.__draftTargetTest.replies.length === 3);
  const topicReply = await page.evaluate(() => window.__draftTargetTest.replies[2]);
  assert.equal(topicReply.reply_to, "7000000000000000999");
  assert.equal(topicReply.reply_mode, "comment");

  // 6. DM 2-segment draft: opens DM and prefills draft cleanly.
  await page.evaluate(() => { location.hash = "#/inbox/larkx/7000000000000000300?draft=e1005"; });
  await draftBox.waitFor({ state: "visible" });
  assert.equal(await draftBox.inputValue(), "可以，下午三点会议室见。");
  await page.locator("#inbox-detail [data-conv-draft-send]").click();
  await page.waitForFunction(() => window.__draftTargetTest.replies.length === 4);
  const dmReply = await page.evaluate(() => window.__draftTargetTest.replies[3]);
  assert.equal(dmReply.id, "larkx:7000000000000000300");
  assert.equal(dmReply.reply_mode, undefined);

  assert.deepEqual(errors, []);
});

for (const aiDraft of [false, true]) {
  const editor = aiDraft ? "aiDraft" : "reply";
  test(`delayed reply preserves an edited ${editor} with the same visible mention text`, async (t) => {
    const { page, errors } = await openHarness(t);
    const conv = aiDraft ? "larkx:7000000000000000200" : "larkx:7000000000000000100";
    const input = page.locator(aiDraft ? "[data-conv-draft-text]" : "[data-conv-input]");
    const send = page.locator(aiDraft ? "[data-conv-draft-send]" : "[data-conv-send-reply]");
    const openTopic = page.locator("[data-lark-open-topic]").first();
    const leaveTopic = page.locator("[data-lark-back]");
    const openAI = () => page.locator('[data-conv-mode="ai"]').click();
    const visibleText = "@测试成员 ";
    const structuredText = '<at user_id="u_example">测试成员</at>';
    const serialized = () => input.evaluate((el, args) => window.duomuInboxMention.serialize(args.conv, args.editor, el.value), { conv, editor });

    await page.locator(`.inbox-row[data-conv="${conv}"]`).click();
    if (aiDraft) {
      await openTopic.click();
      await openAI();
      await page.locator("[data-conv-draft-gen]").click();
    }
    await input.fill(visibleText);
    await page.evaluate(() => { window.__draftTargetTest.holdReply = true; });
    const originalSend = await send.elementHandle();
    await send.click();
    await page.waitForFunction(() => typeof window.__draftTargetTest.releaseReply === "function");
    assert.equal(await page.evaluate(() => window.__draftTargetTest.replies[0].text), visibleText.trim());

    if (aiDraft) {
      await leaveTopic.click();
      await openTopic.click();
      await openAI();
    }
    await input.fill("");
    await page.locator(`[data-inline-mention="${editor}"]`).click();
    await page.locator('.lark-mention-picker:popover-open [data-pick-mention="u_example"]').click();
    assert.equal(await input.inputValue(), visibleText);
    assert.equal(await serialized(), structuredText);

    if (aiDraft) await leaveTopic.click();
    await page.evaluate(() => window.__draftTargetTest.releaseReply());
    await page.waitForFunction((button) => !button.disabled, originalSend);
    await originalSend.dispose();
    if (aiDraft) {
      await openTopic.click();
      await openAI();
    }
    assert.equal(await input.count(), 1);
    assert.equal(await input.inputValue(), visibleText);
    assert.equal(await serialized(), structuredText);
    assert.equal(await page.locator(`[data-mention-pills="${editor}"] .conv-mention-pill`).count(), 1);

    await send.click();
    await page.waitForFunction(() => window.__draftTargetTest.replies.length === 2);
    assert.equal(await page.evaluate(() => window.__draftTargetTest.replies[1].text), structuredText);
    if (aiDraft) await input.waitFor({ state: "detached" });
    else await page.waitForFunction(() => document.querySelector("[data-conv-input]")?.value === "");
    assert.deepEqual(errors, []);
  });
}

test("transient blur from empty aiDraft returning to .conv-dock keeps draft; real blur clears it", async (t) => {
  const { page, errors } = await openHarness(t);
  const conv = "larkx:7000000000000000200";
  const input = page.locator("[data-conv-draft-text]");
  const openTopic = page.locator("[data-lark-open-topic]").first();
  const leaveTopic = page.locator("[data-lark-back]");
  const openAI = () => page.locator('[data-conv-mode="ai"]').click();

  await page.locator(`.inbox-row[data-conv="${conv}"]`).click();
  await openTopic.click();
  await openAI();
  await page.locator("[data-conv-draft-gen]").click();
  await input.waitFor({ state: "visible" });

  // Clear draft, briefly blur with relatedTarget=null and immediately refocus before rAF runs.
  await input.fill("");
  await page.evaluate(() => {
    const ta = document.querySelector("[data-conv-draft-text]");
    ta.focus();
    ta.blur();
    ta.focus();
  });
  await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));

  await page.locator('[data-inline-mention="aiDraft"]').click();
  await page.locator('.lark-mention-picker:popover-open [data-pick-mention="u_example"]').click();
  assert.equal(await input.inputValue(), "@测试成员 ");

  await leaveTopic.click();
  await openTopic.click();
  await openAI();
  assert.equal(await input.count(), 1);
  assert.equal(await input.inputValue(), "@测试成员 ");
  assert.equal(
    await input.evaluate((el, id) => window.duomuInboxMention.serialize(id, "aiDraft", el.value), conv),
    '<at user_id="u_example">测试成员</at>',
  );

  // Truly leaving .conv-dock with an empty draft still clears inboxDraft and restores plain input.
  await input.fill("");
  await page.evaluate(() => document.querySelector("[data-conv-draft-text]")?.blur());
  await input.waitFor({ state: "detached" });
  await page.locator("[data-conv-input]").waitFor({ state: "visible" });
  assert.deepEqual(errors, []);
});

test("mobile 390: normal-group draft has >=44x44 cancel-quote hit area and DM 3-segment link stays rejected", async (t) => {
  const { page, errors } = await openHarness(t, { width: 390, height: 844, touch: true });
  await page.evaluate(() => { location.hash = "#/inbox/larkx/7000000000000000100/7000000000000000379?draft=e1001"; });
  const draftBox = page.locator("#inbox-detail [data-conv-draft-text]");
  await draftBox.waitFor({ state: "visible" });
  assert.equal(await draftBox.inputValue(), "好的，今晚 20:00 窗口已确认。");
  await page.locator("#inbox-detail .lark-inbox-quote").waitFor({ state: "visible" });
  assert.equal(await page.locator("#inbox-detail .conv-banner", { hasText: "不属于当前会话" }).count(), 0);
  const cancelBtn = page.locator("#inbox-detail [data-lark-cancel-reply]");
  const box = await cancelBtn.evaluate(measureTouchHit);
  assert.ok(box && box.w <= 34 && box.h <= 34 && box.hitH >= 44, `mobile cancel-quote stays compact with >=44px hit, got ${JSON.stringify(box)}`);
  const overflow = await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth);
  assert.equal(overflow, false, "mobile draft quote bar must not cause horizontal overflow");
  await cancelBtn.click();
  assert.equal(await page.locator("#inbox-detail .lark-inbox-quote").count(), 0);

  // DM 3-segment link on mobile must also reject with 0 reminder fetches.
  await page.evaluate(() => { location.hash = "#/inbox/larkx/7000000000000000300/7000000000000000301?draft=e1006"; });
  await page.locator("#inbox-detail .conv-banner", { hasText: "不属于当前会话" }).waitFor({ state: "visible" });
  assert.equal(await page.locator("#inbox-detail .conv-dock").count(), 0);
  assert.equal(await page.locator("#inbox-detail .lark-inbox-quote").count(), 0);
  assert.equal(await page.evaluate(() => window.__draftTargetTest.reminders.includes("e1006")), false);

  assert.deepEqual(errors, []);
});

test("C26-02: prefilled approval draft respects rule default while active and resets AI footer after send or discard", async (t) => {
  const { page, errors } = await openHarness(t);

  // 1. Open approval draft with watch_no_ai_footer=true -> checkbox unchecked; confirm untouched omits ai_footer.
  await page.evaluate(() => { location.hash = "#/inbox/larkx/7000000000000000300?draft=e1005"; });
  await page.locator("#inbox-detail [data-conv-draft-text]").waitFor({ state: "visible" });
  const footerBox = page.locator("#inbox-detail [data-conv-draft-footer]");
  assert.equal(await footerBox.isChecked(), false);
  await page.locator("#inbox-detail [data-conv-draft-send]").click();
  await page.waitForFunction(() => window.__draftTargetTest.replies.length === 1);
  const firstReply = await page.evaluate(() => window.__draftTargetTest.replies[0]);
  assert.equal(firstReply.reminder_entry_id, "e1005");
  assert.equal(Object.hasOwn(firstReply, "ai_footer"), false, `untouched approval draft must omit ai_footer, got ${JSON.stringify(firstReply)}`);

  // Staying in the same conversation and switching to AI mode resets the AI footer checkbox to checked (true).
  await page.locator('#inbox-detail [data-conv-mode="ai"]').click();
  await page.locator("#inbox-detail [data-conv-input]").waitFor({ state: "visible" });
  assert.equal(await footerBox.isChecked(), true, "AI footer must reset to checked after sending a no-footer reminder draft");
  await page.locator("#inbox-detail [data-conv-input]").fill("发出预填草稿后同会话继续 AI 直发");
  await page.locator("#inbox-detail [data-conv-ai-direct]").click();
  await page.waitForFunction(() => window.__draftTargetTest.replies.length === 2);
  const followUpReply = await page.evaluate(() => window.__draftTargetTest.replies[1]);
  assert.equal(Object.hasOwn(followUpReply, "reminder_entry_id"), false, `follow-up send must not reuse consumed reminder, got ${JSON.stringify(followUpReply)}`);
  assert.equal(followUpReply.ai_footer, true, `follow-up AI direct send must default to ai_footer: true, got ${JSON.stringify(followUpReply)}`);

  // 2. Open approval draft with watch_no_ai_footer=true, click Discard -> checkbox resets to checked (true),
  //    subsequent AI direct send defaults to ai_footer: true without stale reminder_entry_id, and manual uncheck sends false.
  await page.evaluate(() => { location.hash = "#/inbox/larkx/7000000000000000100/7000000000000000379?draft=e1001"; });
  await page.locator("#inbox-detail [data-conv-draft-text]").waitFor({ state: "visible" });
  assert.equal(await footerBox.isChecked(), false);
  await page.locator("#inbox-detail [data-conv-draft-cancel]").first().click();
  await page.locator("#inbox-detail [data-conv-input]").waitFor({ state: "visible" });
  assert.equal(await footerBox.isChecked(), true, "AI footer must reset to checked after discarding a no-footer reminder draft");
  await page.locator("#inbox-detail [data-conv-input]").fill("放弃预填草稿后直接发送");
  await page.locator("#inbox-detail [data-conv-ai-direct]").click();
  await page.waitForFunction(() => window.__draftTargetTest.replies.length === 3);
  const afterDiscardReply = await page.evaluate(() => window.__draftTargetTest.replies[2]);
  assert.equal(Object.hasOwn(afterDiscardReply, "reminder_entry_id"), false, `discarded reminder must not attach reminder_entry_id, got ${JSON.stringify(afterDiscardReply)}`);
  assert.equal(afterDiscardReply.ai_footer, true, `AI direct send after discard must default to ai_footer: true, got ${JSON.stringify(afterDiscardReply)}`);

  // User manual uncheck in the current turn is still respected.
  await footerBox.uncheck();
  assert.equal(await footerBox.isChecked(), false);
  await page.locator("#inbox-detail [data-conv-input]").fill("本轮手动取消尾标");
  await page.locator("#inbox-detail [data-conv-ai-direct]").click();
  await page.waitForFunction(() => window.__draftTargetTest.replies.length === 4);
  const manualOffReply = await page.evaluate(() => window.__draftTargetTest.replies[3]);
  assert.equal(manualOffReply.ai_footer, false, `manual uncheck must send ai_footer: false, got ${JSON.stringify(manualOffReply)}`);

  // 3. Manually checking AI footer on a watch_no_ai_footer=true approval draft sends explicit ai_footer: true.
  await page.evaluate(() => { location.hash = "#/inbox/larkx/7000000000000000100/7000000000000000001?draft=e1002"; });
  await page.locator("#inbox-detail [data-conv-draft-text]").waitFor({ state: "visible" });
  assert.equal(await footerBox.isChecked(), false);
  await footerBox.check();
  assert.equal(await footerBox.isChecked(), true);
  await page.locator("#inbox-detail [data-conv-draft-send]").click();
  await page.waitForFunction(() => window.__draftTargetTest.replies.length === 5);
  const manualOnDraftReply = await page.evaluate(() => window.__draftTargetTest.replies[4]);
  assert.equal(manualOnDraftReply.reminder_entry_id, "e1002");
  assert.equal(manualOnDraftReply.ai_footer, true, `manual check on prefilled draft must send ai_footer: true, got ${JSON.stringify(manualOnDraftReply)}`);

  // 4. R2 P1: rule flipped to include_ai_footer=true -> GET /api/inbox/reminder returns watch_no_ai_footer=false,
  // checkbox renders checked, and confirming without touching checkbox omits ai_footer (matching live rule true).
  await page.evaluate(() => { location.hash = "#/inbox/larkx/7000000000000000300?draft=e1007"; });
  await page.locator("#inbox-detail [data-conv-draft-text]").waitFor({ state: "visible" });
  assert.equal(await footerBox.isChecked(), true);
  await page.locator("#inbox-detail [data-conv-draft-send]").click();
  await page.waitForFunction(() => window.__draftTargetTest.replies.length === 6);
  const liveRuleOnReply = await page.evaluate(() => window.__draftTargetTest.replies[5]);
  assert.equal(liveRuleOnReply.reminder_entry_id, "e1007");
  assert.equal(Object.hasOwn(liveRuleOnReply, "ai_footer"), false, `untouched live-rule-on draft must omit ai_footer, got ${JSON.stringify(liveRuleOnReply)}`);

  assert.deepEqual(errors, []);
});

test("R1 P1-2: unchecking AI footer while attachment upload is pending stays unchecked on generated draft", async (t) => {
  const { page, errors } = await openHarness(t);
  await page.locator('.inbox-row[data-conv="larkx:7000000000000000300"]').click();
  await page.locator('[data-conv-mode="ai"]').click();
  const footerBox = page.locator("#inbox-detail [data-conv-draft-footer]");
  await footerBox.waitFor({ state: "visible" });
  assert.equal(await footerBox.isChecked(), true);

  // Hold /api/uploads so generateInboxDraft awaits file upload while user unchecks the footer box.
  await page.evaluate(() => { window.__draftTargetTest.holdUpload = true; });
  const png1x1 = Buffer.from("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=", "base64");
  await page.locator('#inbox-detail .conv-cbox input[type="file"]').first().setInputFiles({
    name: "sample.png", mimeType: "image/png", buffer: png1x1,
  });
  await page.locator("#inbox-detail [data-conv-draft-gen]").click();
  await page.waitForFunction(() => typeof window.__draftTargetTest.releaseUpload === "function");
  await footerBox.uncheck();
  assert.equal(await footerBox.isChecked(), false);

  await page.evaluate(() => window.__draftTargetTest.releaseUpload());
  await page.locator("#inbox-detail [data-conv-draft-text]").waitFor({ state: "visible" });
  assert.equal(await footerBox.isChecked(), false, "generated draft must preserve unchecked AI footer toggled during upload");

  assert.deepEqual(errors, []);
});

for (const mobile of [false, true]) {
  test(`R1 P1-3 (${mobile ? "mobile 390" : "desktop 1440"}): doc comment demo preview and simulated reply include AI footer`, async (t) => {
    const { page, errors } = await openHarness(t, mobile ? { width: 390, height: 844, touch: true } : {});
    await page.locator('.inbox-row[data-conv="larkx:doc:demo-release"]').click();
    const card = page.locator('.doc-card[data-doc-card="larkx:doc:demo-release"]');
    await card.waitFor({ state: "visible" });
    await card.locator('[data-doc-mode="ai"]').click();
    const footerBox = card.locator("[data-doc-draft-footer]");
    await footerBox.waitFor({ state: "visible" });
    assert.equal(await footerBox.isChecked(), true);
    await card.locator('[data-doc-action="generate"]').click();
    await card.locator("[data-doc-input].conv-draft-text").waitFor({ state: "visible" });
    await card.locator('[data-doc-action="review"]').click();

    const reviewDialog = page.locator("dialog.doc-review[open]");
    await reviewDialog.waitFor({ state: "visible" });
    assert.equal(await reviewDialog.locator("h3").textContent(), "确认附带 AI 尾标回复");
    const previewText = await reviewDialog.locator("blockquote").textContent();
    assert.match(previewText, /🤖 AI 代答/, `doc review preview must include AI footer, got: ${previewText}`);
    const beforeCount = await card.locator(".doc-messages .doc-message").count();
    await reviewDialog.locator('button[value="confirm"]').click();
    await reviewDialog.waitFor({ state: "detached" });
    await page.waitForFunction((n) => document.querySelectorAll(".doc-card .doc-messages .doc-message").length > n, beforeCount);

    const lastReply = card.locator(".doc-messages .doc-message .conv-bubble").last();
    await lastReply.waitFor({ state: "visible" });
    const replyText = await lastReply.textContent();
    assert.match(replyText, /🤖 AI 代答/, `simulated doc reply must include AI footer, got: ${replyText}`);
    assert.deepEqual(errors, []);
  });
}
