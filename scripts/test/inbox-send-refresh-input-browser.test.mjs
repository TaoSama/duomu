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
async function openChat(t, screen, mode, { group = false, draft = "" } = {}) {
  const { width, height, touch = false } = SCREENS[screen];
  const context = await browser.newContext({ viewport: { width, height }, hasTouch: touch, isMobile: touch, serviceWorkers: "block", locale: "zh-CN", reducedMotion: "reduce" });
  t.after(() => context.close());
  await context.addInitScript(({ group, draft }) => {
    localStorage.setItem("duomu.lang", JSON.stringify("zh"));
    const conv = { id: "larkx:7000000000000000300", ext: "larkx", chat: "7000000000000000300", name: "同事丙", kind: group ? "group" : "dm", label: "飞书", send_as: "self", send_media: "images", on: false, last_at: "2026-12-23T14:00:00Z", preview: "下午三点对一下方案？" };
    const other = { ...conv, id: "larkx:7000000000000000400", chat: "7000000000000000400", name: "同事丁", preview: "周报发我一下" };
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
          return json({ ...data, convs: [{ ...conv, preview: msgs.at(-1).text }, other, ...(data.convs || [])] });
        }
        if (url.pathname === "/api/inbox/conv" && url.searchParams.get("id") === conv.id) {
          await gate("conv");
          return json({ conv, msgs: [...msgs], outbox: {}, lark: { topic_mode: false, emoji: [], recent_emoji: [] } });
        }
        if (url.pathname === "/api/inbox/conv" && url.searchParams.get("id") === other.id) {
          return json({ conv: other, msgs: [{ ...msgs[0], id: "7000000000000000401", conv: other.id, text: other.preview }], outbox: {}, lark: { topic_mode: false, emoji: [], recent_emoji: [] } });
        }
        if (url.pathname === "/api/inbox/lark-action" && JSON.parse(init.body).action === "members") {
          return json({ members: [{ id: "u_example", name: "测试成员" }] });
        }
        if (url.pathname === "/api/inbox/reminder") {
          return json({ href: "#/inbox/larkx/7000000000000000300", draft, watch_rule_id: "w3", watch_no_ai_footer: true });
        }
        if (url.pathname === "/api/inbox/reply") {
          const body = JSON.parse(init.body);
          chat.replies.push(body.text);
          await gate("reply");
          if (chat.fenced) return json({ error: "read-only", code: "ha_fenced", role: "standby", lease: {} }, 503);
          if (chat.fail) return json({ error: "发送失败" }, 502);
          msgs.push({ id: `70000000000000004${chat.replies.length}`, conv: conv.id, at: "2026-12-23T14:05:00Z", mine: true, text: body.text });
          return json({ ok: true, ref: "out-test", state: "sent", conv });
        }
        return demo(input, init);
      };
    });
  }, { group, draft });
  await installDemoRoute(context);
  const page = await context.newPage();
  page.setDefaultTimeout(10000);
  await page.goto("http://collie-test.local/?clean#/auto/inbox");
  await page.locator('.inbox-row[data-conv="larkx:7000000000000000300"]').waitFor({ state: "visible" });
  await page.evaluate((query) => { location.hash = `#/inbox/larkx/7000000000000000300${query}`; }, draft ? "?draft=e1005" : "");
  await page.locator("#inbox-detail .conv-msgs [data-msg-id]").first().waitFor();
  if (!draft) await page.locator(`#inbox-detail [data-conv-mode="${mode}"]`).click();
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

for (const screen of Object.keys(SCREENS)) test(`${screen}: a reply refused by a stopped hub keeps its text and what was typed behind it`, async (t) => {
  const page = await openChat(t, screen, "reply");
  await page.evaluate(() => { window.__chat.fenced = true; });
  await sendHeld(page, "reply", "第一条");
  await page.keyboard.press("End");
  await page.keyboard.type("，后打的");
  await release(page, "reply");
  await page.locator("#toasts .toast", { hasText: "这里是备站，只有主站能改。" }).waitFor();
  assert.deepEqual(await box(page), { text: "第一条，后打的", same: true, focused: true });
  assert.equal(await page.evaluate(() => window.__chat.replies.length), 1, "not sent again by itself");
  await page.evaluate(() => { window.__chat.fenced = false; });
  await page.locator(SEND.reply).first().click();
  await page.waitForFunction((input) => document.querySelector(input).value === "", INPUT);
  assert.deepEqual(await page.evaluate(() => window.__chat.replies), ["第一条", "第一条，后打的"]);
});

// The first reply has no answer yet while these type on behind it.
for (const screen of Object.keys(SCREENS)) for (const mode of Object.keys(SEND)) {
  test(`${screen}, ${mode}: what is typed behind a reply on its way out is sent once, on its own`, async (t) => {
    const page = await openChat(t, screen, mode);
    await sendHeld(page, mode, "第一条");
    await page.keyboard.press("End");
    await page.keyboard.press("Enter");
    await page.keyboard.type("第二条");
    await page.keyboard.press("ArrowLeft");
    await release(page, "reply");
    await page.waitForFunction((input) => document.querySelector(input).value === "第二条", INPUT);
    await page.keyboard.type("x");
    await release(page, "conv");
    await release(page, "list");
    await shown(page, "第一条");
    assert.deepEqual(await box(page), { text: "第二x条", same: true, focused: true });
    await page.locator(SEND[mode]).first().click();
    await page.waitForFunction(() => window.__chat.replies.length === 2);
    assert.deepEqual(await page.evaluate(() => window.__chat.replies), ["第一条", "第二x条"]);
  });
}

test("Enter pressed again behind a reply on its way out leaves an empty box", async (t) => {
  const page = await openChat(t, "desktop", "reply");
  await sendHeld(page, "reply", "第一条");
  await page.keyboard.press("End");
  await page.keyboard.press("Enter");
  assert.equal((await box(page)).text, "第一条\n");
  await release(page, "reply");
  await page.waitForFunction((input) => document.querySelector(input).value === "", INPUT);
  assert.deepEqual(await page.evaluate(() => window.__chat.replies), ["第一条"]);
});

test("a word being composed behind a reply on its way out is finished before the sent text goes", async (t) => {
  const page = await openChat(t, "desktop", "reply");
  await sendHeld(page, "reply", "第一条");
  await page.keyboard.press("End");
  const keyboard = await page.context().newCDPSession(page);
  await keyboard.send("Input.imeSetComposition", { text: "ni", selectionStart: 2, selectionEnd: 2 });
  await release(page, "reply");
  await release(page, "conv");
  await release(page, "list");
  await shown(page, "第一条");
  assert.equal((await box(page)).text, "第一条ni");
  await keyboard.send("Input.imeSetComposition", { text: "nihao", selectionStart: 5, selectionEnd: 5 });
  await keyboard.send("Input.insertText", { text: "你好" });
  await page.waitForFunction((input) => document.querySelector(input).value === "你好", INPUT);
  assert.deepEqual(await box(page), { text: "你好", same: true, focused: true });
});

// A box whose sent text was touched since is a text of its own, even when it starts the same.
const compose = async (page, spelt, word) => {
  const keyboard = await page.context().newCDPSession(page);
  for (let n = 1; n <= spelt.length; n++) await keyboard.send("Input.imeSetComposition", { text: spelt.slice(0, n), selectionStart: n, selectionEnd: n });
  await keyboard.send("Input.insertText", { text: word });
};
const REWRITES = {
  "emptied and typed again": ["第一条", "第一条再说一遍", async (page) => {
    await page.keyboard.press("ControlOrMeta+a");
    await page.keyboard.press("Delete");
    await page.keyboard.type("第一条再说一遍");
  }],
  "selected and typed over": ["好", "好的，稍等", async (page) => {
    await page.keyboard.press("ControlOrMeta+a");
    await page.keyboard.type("好的，稍等");
  }],
  "pasted over": ["好", "好的，稍等", async (page) => {
    await page.context().grantPermissions(["clipboard-read", "clipboard-write"]);
    await page.locator(INPUT).fill("好的，稍等"); // copied from the box itself, then put back over what was sent
    await page.keyboard.press("ControlOrMeta+a");
    await page.keyboard.press("ControlOrMeta+c");
    await page.locator(INPUT).fill("好");
    await page.keyboard.press("ControlOrMeta+a");
    await page.keyboard.press("ControlOrMeta+v");
  }],
  "taken back by a letter and typed on": ["第一条", "第一条改了", async (page) => {
    await page.keyboard.press("End");
    await page.keyboard.press("Backspace");
    await page.keyboard.type("条改了");
  }],
  "selected and composed over": ["好", "好的", async (page) => {
    await page.keyboard.press("ControlOrMeta+a");
    await compose(page, "haode", "好的");
  }],
};
for (const [how, [sent, typed, edit]] of Object.entries(REWRITES)) {
  test(`a reply on its way out ${how} stays whole`, async (t) => {
    const page = await openChat(t, "desktop", "reply");
    await sendHeld(page, "reply", sent);
    await edit(page);
    assert.equal((await box(page)).text, typed);
    for (const what of ["reply", "conv", "list"]) await release(page, what);
    await shown(page, sent);
    assert.equal((await box(page)).text, typed);
    await page.locator(SEND.reply).first().click();
    await page.waitForFunction(() => window.__chat.replies.length === 2);
    assert.equal(await page.evaluate(() => window.__chat.replies[1]), typed);
  });
}

test("a member mentioned behind a reply on its way out is still mentioned in the next one", async (t) => {
  const page = await openChat(t, "desktop", "reply", { group: true });
  await sendHeld(page, "reply", "第一条");
  await page.keyboard.press("End");
  await page.keyboard.type(" ");
  await page.locator('[data-inline-mention="reply"]').click();
  await page.locator('.lark-mention-picker:popover-open [data-pick-mention="u_example"]').click();
  await page.keyboard.type("看一下");
  assert.equal((await box(page)).text, "第一条 @测试成员 看一下");
  await release(page, "reply");
  await release(page, "conv");
  await release(page, "list");
  await shown(page, "第一条");
  assert.equal(await page.locator('[data-mention-pills="reply"] .conv-mention-pill').count(), 1);
  await page.locator(SEND.reply).first().click();
  await page.waitForFunction(() => window.__chat.replies.length === 2);
  assert.equal(await page.evaluate(() => window.__chat.replies[1]), '<at user_id="u_example">测试成员</at> 看一下');
});

test("the refresh after a reply keeps every file input, and no more", async (t) => {
  const page = await openChat(t, "desktop", "reply");
  const inputs = () => page.locator('#inbox-detail .conv-cbox input[type="file"]').count();
  const start = await inputs();
  assert.ok(start > 1, `expected the box to have several file inputs, got ${start}`);
  await sendHeld(page, "reply", "第一条");
  for (const what of ["reply", "conv", "list"]) await release(page, what);
  await shown(page, "第一条");
  assert.equal(await inputs(), start);
});

test("picking the AI mode while a prefilled draft goes out is not undone by its answer", async (t) => {
  const page = await openChat(t, "desktop", "ai", { draft: "可以，下午三点见。" });
  await page.evaluate(() => { window.__chat.hold = true; });
  await page.locator("#inbox-detail [data-conv-draft-send]").click();
  await page.waitForFunction(() => window.__chat.replies.length === 1);
  await page.locator('#inbox-detail [data-conv-mode="reply"]').click();
  await page.locator('#inbox-detail [data-conv-mode="ai"]').click();
  for (const what of ["reply", "conv", "list"]) await release(page, what);
  await shown(page, "可以，下午三点见。");
  await page.locator('#inbox-detail .conv-dock[data-mode="ai"]').waitFor();
  assert.equal(await page.locator("#inbox-detail [data-conv-draft-text]").count(), 0);
});

test("a chat left while its reply goes out keeps waiting, and the other one keeps its own text", async (t) => {
  const page = await openChat(t, "desktop", "reply");
  const open = async (name, text) => {
    await page.locator(`.inbox-row[data-conv="larkx:${name}"]`).click();
    await shown(page, text);
  };
  await sendHeld(page, "reply", "第一条");
  await page.evaluate(() => { window.__chat.held.conv = null; });
  await open("7000000000000000400", "周报发我一下");
  assert.equal(await page.locator(SEND.reply).first().isDisabled(), false);
  await page.locator(INPUT).fill("给丁的");
  await open("7000000000000000300", "下午三点对一下方案？");
  assert.equal((await box(page)).text, "");
  assert.equal(await page.locator(SEND.reply).first().isDisabled(), true);
  await page.locator(INPUT).fill("第二条");
  for (const what of ["reply", "list"]) await release(page, what);
  await page.locator(SEND.reply).first().click();
  await page.waitForFunction(() => window.__chat.replies.length === 2);
  assert.deepEqual(await page.evaluate(() => window.__chat.replies), ["第一条", "第二条"]);
});
