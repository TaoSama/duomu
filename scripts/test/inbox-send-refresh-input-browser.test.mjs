// What happens to the box and its buttons between sending a reply in the inbox
// and the page having caught up with it.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
if (!playwright) throw new Error("Run sh scripts/check.sh --component frontend or set COLLIE_TEST_PLAYWRIGHT.");

const ALPHABET = "abcdefghijklmnopqrstuvwxyz";
const INPUT = "#inbox-detail [data-conv-input]";
const SEND = { reply: "#inbox-detail [data-conv-send-reply]", ai: "#inbox-detail [data-conv-ai-direct]" };
const SCREENS = { desktop: { width: 1440, height: 900 }, phone: { width: 390, height: 844, touch: true } };

let browser;
before(async () => { browser = await createRequire(import.meta.url)(playwright).chromium.launch(); });
after(async () => { await browser?.close(); });

// The answers to the send, the conversation and the list each wait to be let through.
async function openChat(t, screen, mode) {
  const { width, height, touch = false } = SCREENS[screen];
  const context = await browser.newContext({ viewport: { width, height }, hasTouch: touch, isMobile: touch, serviceWorkers: "block", locale: "zh-CN", reducedMotion: "reduce" });
  t.after(() => context.close());
  await context.addInitScript(() => {
    localStorage.setItem("duomu.lang", JSON.stringify("zh"));
    const conv = { id: "larkx:7000000000000000300", ext: "larkx", chat: "7000000000000000300", name: "同事丙", kind: "dm", label: "飞书", send_as: "self", send_media: "images", on: false, last_at: "2026-12-23T14:00:00Z", preview: "下午三点对一下方案？" };
    const msgs = [{ id: "7000000000000000301", conv: conv.id, at: "2026-12-23T14:00:00Z", sender: "u_4", sender_name: "同事丙", text: "下午三点对一下方案？" }];
    const json = (data, status = 200) => new Response(JSON.stringify(data), { status, headers: { "Content-Type": "application/json" } });
    const chat = window.__chat = { replies: [], held: {}, hold: false, fail: false };
    chat.release = (what) => { for (const go of chat.held[what] || []) go(); chat.held[what] = null; };
    const gate = (what) => chat.hold && chat.held[what] !== null ? new Promise((go) => { (chat.held[what] ||= []).push(go); }) : null;
    document.addEventListener("DOMContentLoaded", () => {
      const demo = window.fetch.bind(window);
      window.fetch = async (input, init = {}) => {
        const url = new URL(typeof input === "string" ? input : input.url, location.origin);
        if (url.pathname === "/api/inbox") {
          const data = await (await demo(input, init)).json();
          await gate("list");
          return json({ ...data, convs: [{ ...conv, preview: msgs.at(-1).text }, ...(data.convs || [])] });
        }
        if (url.pathname === "/api/inbox/conv" && url.searchParams.get("id") === conv.id) {
          await gate("conv");
          return json({ conv, msgs: [...msgs], outbox: {}, lark: { topic_mode: false, emoji: [], recent_emoji: [] } });
        }
        if (url.pathname === "/api/inbox/reply") {
          const body = JSON.parse(init.body);
          chat.replies.push(body.text);
          await gate("reply");
          if (chat.fail) return json({ error: "发送失败" }, 502);
          msgs.push({ id: `70000000000000004${chat.replies.length}`, conv: conv.id, at: "2026-12-23T14:05:00Z", mine: true, text: body.text });
          return json({ ok: true, ref: "out-test", state: "sent", conv });
        }
        return demo(input, init);
      };
    });
  });
  await installDemoRoute(context);
  const page = await context.newPage();
  page.setDefaultTimeout(10000);
  await page.goto("http://collie-test.local/?clean#/auto/inbox");
  await page.locator('.inbox-row[data-conv="larkx:7000000000000000300"]').waitFor({ state: "visible" });
  await page.evaluate(() => { location.hash = "#/inbox/larkx/7000000000000000300"; });
  await page.locator("#inbox-detail .conv-msgs [data-msg-id]").first().waitFor();
  await page.locator(`#inbox-detail [data-conv-mode="${mode}"]`).click();
  await page.locator(`#inbox-detail .conv-dock[data-mode="${mode}"]`).waitFor();
  return page;
}

async function sendHeld(page, mode, text) {
  await page.locator(INPUT).fill(text);
  await page.evaluate(() => { window.__chat.hold = true; });
  await page.locator(SEND[mode]).first().click();
  await page.waitForFunction(() => window.__chat.replies.length === 1);
  await page.locator(INPUT).click();
  await page.locator(INPUT).evaluate((el) => { el.__typedIn = true; });
}

const release = (page, what) => page.evaluate((name) => window.__chat.release(name), what);
const box = (page) => page.locator(INPUT).evaluate((el) => ({ text: el.value, same: !!el.__typedIn, focused: el === document.activeElement }));
const shown = (page, text) => page.locator("#inbox-detail .conv-msgs [data-msg-id]", { hasText: text }).waitFor();

for (const screen of Object.keys(SCREENS)) for (const mode of Object.keys(SEND)) {
  test(`${screen}, ${mode}: nothing typed after sending is lost while the page catches up`, async (t) => {
    const page = await openChat(t, screen, mode);
    await sendHeld(page, mode, "第一条");
    await release(page, "reply");
    await page.waitForFunction((input) => document.querySelector(input).value === "", INPUT);
    await page.keyboard.type(ALPHABET.slice(0, 9));
    await release(page, "conv");
    await page.keyboard.type(ALPHABET.slice(9, 18));
    await release(page, "list");
    await shown(page, "第一条");
    await page.keyboard.type(ALPHABET.slice(18));
    assert.deepEqual(await box(page), { text: ALPHABET, same: true, focused: true });

    await page.locator(SEND[mode]).first().click();
    await page.waitForFunction(() => window.__chat.replies.length === 2);
    assert.equal(await page.evaluate(() => window.__chat.replies[1]), ALPHABET);
  });

  test(`${screen}, ${mode}: a half-composed word survives the refresh`, async (t) => {
    const page = await openChat(t, screen, mode);
    await sendHeld(page, mode, "第一条");
    await release(page, "reply");
    await page.waitForFunction((input) => document.querySelector(input).value === "", INPUT);
    await page.locator(INPUT).evaluate((el) => {
      el.__ended = [];
      el.addEventListener("compositionend", (e) => el.__ended.push(e.data));
    });
    const keyboard = await page.context().newCDPSession(page);
    await keyboard.send("Input.imeSetComposition", { text: "ni", selectionStart: 2, selectionEnd: 2 });
    await release(page, "conv");
    await release(page, "list");
    await shown(page, "第一条");
    assert.deepEqual(await page.locator(INPUT).evaluate((el) => el.__ended), [], "the refresh ended the composition");
    await keyboard.send("Input.imeSetComposition", { text: "nihao", selectionStart: 5, selectionEnd: 5 });
    await keyboard.send("Input.insertText", { text: "你好" });
    assert.deepEqual(await box(page), { text: "你好", same: true, focused: true });
  });

  test(`${screen}, ${mode}: send takes no click until the last reply has an answer`, async (t) => {
    const page = await openChat(t, screen, mode);
    const send = page.locator(SEND[mode]).first();
    await sendHeld(page, mode, "第一条");
    await page.locator(INPUT).fill("第二条");
    assert.equal(await send.isDisabled(), true);
    // Another look at the conversation makes new buttons; they wait as well.
    const other = mode === "ai" ? "reply" : "ai";
    await page.locator(`#inbox-detail [data-conv-mode="${other}"]`).click();
    assert.equal(await page.locator(SEND[other]).first().isDisabled(), true);
    await page.locator(`#inbox-detail [data-conv-mode="${mode}"]`).click();
    assert.equal(await send.isDisabled(), true);
    // The lists have not answered yet and need not.
    await release(page, "reply");
    await send.click();
    await page.waitForFunction(() => window.__chat.replies.length === 2);
    assert.equal(await page.evaluate(() => window.__chat.replies[1]), "第二条");
  });

  test(`${screen}, ${mode}: a reply that failed can be sent again`, async (t) => {
    const page = await openChat(t, screen, mode);
    const send = page.locator(SEND[mode]).first();
    await page.evaluate(() => { window.__chat.fail = true; });
    await sendHeld(page, mode, "第一条");
    assert.equal(await send.isDisabled(), true);
    await release(page, "reply");
    await send.click();
    await page.waitForFunction(() => window.__chat.replies.length === 2);
    assert.deepEqual(await page.evaluate(() => window.__chat.replies), ["第一条", "第一条"]);
  });
}
