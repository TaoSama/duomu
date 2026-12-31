// What is typed and clicked while a GitHub comment, a task for Duomu or a chat
// handed to Duomu is still on its way.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
if (!playwright) throw new Error("Run sh scripts/check.sh --component frontend or set COLLIE_TEST_PLAYWRIGHT.");


let browser;
before(async () => { browser = await createRequire(import.meta.url)(playwright).chromium.launch(); });
after(async () => { await browser?.close(); });

async function open(t, hash, held) {
  const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, serviceWorkers: "block", locale: "zh-CN", reducedMotion: "reduce" });
  t.after(() => context.close());
  await context.addInitScript((held) => {
    localStorage.setItem("duomu.lang", JSON.stringify("zh"));
    const sent = window.__sent = { texts: [], fail: false, release: null };
    document.addEventListener("DOMContentLoaded", () => {
      const demo = window.fetch.bind(window);
      window.fetch = async (input, init = {}) => {
        const url = new URL(typeof input === "string" ? input : input.url, location.origin);
        if (!url.pathname.endsWith(held)) return demo(input, init);
        sent.texts.push(JSON.parse(init.body).text);
        await new Promise((go) => { sent.release = go; });
        if (sent.fail) return new Response(JSON.stringify({ error: "发送失败" }), { status: 400, headers: { "Content-Type": "application/json" } });
        return demo(input, init);
      };
    });
  }, held);
  await installDemoRoute(context);
  const page = await context.newPage();
  page.setDefaultTimeout(10000);
  await page.goto(`http://collie-test.local/?clean${hash}`);
  return page;
}

const sentCount = (page, n) => page.waitForFunction((n) => window.__sent.texts.length === n, n);
const release = (page) => page.evaluate(() => window.__sent.release());
const value = (page, input, want) => page.waitForFunction(([input, want]) => document.querySelector(input)?.value === want, [input, want]);

const GH = "#inbox-detail [data-gh-input]", GH_SEND = '#inbox-detail [data-gh="send"]';
const GITHUB = {
  comment: { path: "/github/comment", done: "评论已发布到 GitHub" },
  collie: { path: "/api/super/say", done: "已带上下文发给 Duomu" },
};

async function openGitHub(t, mode) {
  const page = await open(t, "#/inbox/github/example%2Fshop-api%23412", GITHUB[mode].path);
  await page.locator(`#inbox-detail [data-gh-mode="${mode}"]`).click();
  await page.locator(GH).fill("第一条");
  return page;
}

async function sendGitHub(page, mode, n = 1) {
  await page.locator(GH_SEND).click();
  if (mode === "comment") await page.locator("#ask-ok").click();
  await sentCount(page, n);
}

const settled = (page, mode) => page.locator("#toast, .toast", { hasText: GITHUB[mode].done }).first().waitFor();

for (const mode of Object.keys(GITHUB)) {
  test(`GitHub ${mode}: what is typed behind a sent text stays and goes out on its own`, async (t) => {
    const page = await openGitHub(t, mode);
    await sendGitHub(page, mode);
    await page.locator(GH).click();
    await page.keyboard.press("End");
    await page.keyboard.type(" 第二条");
    await page.keyboard.press("ArrowLeft");
    await release(page);
    await value(page, GH, "第二条");
    await settled(page, mode);
    await page.keyboard.type("x");
    assert.equal(await page.locator(GH).inputValue(), "第二x条");
    await sendGitHub(page, mode, 2);
    assert.match(await page.evaluate(() => window.__sent.texts[1]), mode === "comment" ? /^第二x条$/ : /\n第二x条\n/);
  });

  test(`GitHub ${mode}: the sent text alone leaves an empty box`, async (t) => {
    const page = await openGitHub(t, mode);
    await sendGitHub(page, mode);
    await release(page);
    await value(page, GH, "");
  });

  test(`GitHub ${mode}: a word being composed is finished first`, async (t) => {
    const page = await openGitHub(t, mode);
    await sendGitHub(page, mode);
    await page.locator(GH).click();
    await page.keyboard.press("End");
    const keyboard = await page.context().newCDPSession(page);
    await keyboard.send("Input.imeSetComposition", { text: "ni", selectionStart: 2, selectionEnd: 2 });
    await release(page);
    await settled(page, mode);
    assert.equal(await page.locator(GH).inputValue(), "第一条ni");
    await keyboard.send("Input.imeSetComposition", { text: "nihao", selectionStart: 5, selectionEnd: 5 });
    await keyboard.send("Input.insertText", { text: "你好" });
    await value(page, GH, "你好");
  });
}

for (const mode of Object.keys(GITHUB)) {
  const away = async (page) => {
    for (const m of [mode === "comment" ? "collie" : "comment", mode]) await page.locator(`#inbox-detail [data-gh-mode="${m}"]`).click();
  };

  test(`GitHub ${mode}: a text on its way out is not sent again after switching modes`, async (t) => {
    const page = await openGitHub(t, mode);
    await sendGitHub(page, mode);
    await away(page);
    assert.equal(await page.locator(GH_SEND).isDisabled(), true);
    await page.locator(GH_SEND).evaluate((b) => { b.disabled = false; b.click(); });
    assert.equal(await page.locator("#ask[open]").count(), 0);
    await release(page);
    await value(page, GH, "");
    assert.equal(await page.evaluate(() => window.__sent.texts.length), 1);
    await page.locator(GH).fill("第二条");
    await sendGitHub(page, mode, 2);
  });

  test(`GitHub ${mode}: a text that failed can be sent again`, async (t) => {
    const page = await openGitHub(t, mode);
    await page.evaluate(() => { window.__sent.fail = true; });
    await sendGitHub(page, mode);
    await away(page);
    assert.equal(await page.locator(GH_SEND).isDisabled(), true);
    await release(page);
    assert.equal(await page.locator(GH).inputValue(), "第一条");
    await sendGitHub(page, mode, 2);
  });
}

test("GitHub comment: a text typed over the one being sent stays whole", async (t) => {
  const page = await openGitHub(t, "comment");
  await sendGitHub(page, "comment");
  await page.locator(GH).click();
  await page.keyboard.press("ControlOrMeta+a");
  await page.keyboard.type("第一条改了");
  await release(page);
  await settled(page, "comment");
  assert.equal(await page.locator(GH).inputValue(), "第一条改了");
});

const INPUT = "#inbox-detail [data-conv-input]", HANDOFF = "#inbox-detail [data-conv-send-collie]";
const pick = (page, mode) => page.locator(`#inbox-detail [data-conv-mode="${mode}"]`).click();

async function openHandoff(t) {
  const page = await open(t, "#/auto/inbox", "/api/super/say");
  await page.locator('.inbox-row[data-conv="larkx:oc_5"]').click();
  await pick(page, "collie");
  await page.locator(INPUT).fill("第一条");
  return page;
}

test("a chat being handed to Duomu is not handed over again after switching modes", async (t) => {
  const page = await openHandoff(t);
  await page.locator(HANDOFF).click();
  await sentCount(page, 1);
  await pick(page, "reply");
  await pick(page, "collie");
  assert.equal(await page.locator(HANDOFF).isDisabled(), true);
  await page.locator(HANDOFF).evaluate((b) => b.click());
  await page.locator(INPUT).press("End");
  await page.keyboard.type("第二条");
  await release(page);
  await value(page, INPUT, "第二条");
  assert.equal(await page.evaluate(() => window.__sent.texts.length), 1);
  await page.locator(HANDOFF).click();
  await sentCount(page, 2);
  assert.match(await page.evaluate(() => window.__sent.texts[1]), /】\n第二条\n/);
});

test("a note typed over the one being handed to Duomu stays whole", async (t) => {
  const page = await openHandoff(t);
  await page.locator(HANDOFF).click();
  await sentCount(page, 1);
  await page.locator(INPUT).click();
  await page.keyboard.press("ControlOrMeta+a");
  await page.keyboard.type("第一条改了");
  await release(page);
  await page.waitForFunction((b) => !document.querySelector(b).disabled, HANDOFF);
  assert.equal(await page.locator(INPUT).inputValue(), "第一条改了");
});

test("a chat that could not be handed to Duomu can be handed over again", async (t) => {
  const page = await openHandoff(t);
  await page.evaluate(() => { window.__sent.fail = true; });
  await page.locator(HANDOFF).click();
  await sentCount(page, 1);
  assert.equal(await page.locator(HANDOFF).isDisabled(), true);
  await release(page);
  await page.locator(HANDOFF).click();
  await sentCount(page, 2);
  assert.equal(await page.locator(INPUT).inputValue(), "第一条");
});
