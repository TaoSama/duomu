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

async function open(t, hash, ...held) {
  const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, serviceWorkers: "block", locale: "zh-CN", reducedMotion: "reduce" });
  t.after(() => context.close());
  await context.addInitScript((held) => {
    localStorage.setItem("duomu.lang", JSON.stringify("zh"));
    const sent = window.__sent = { texts: [], ids: [], fail: false, release: null, releases: {} };
    document.addEventListener("DOMContentLoaded", () => {
      const demo = window.fetch.bind(window);
      window.fetch = async (input, init = {}) => {
        const url = new URL(typeof input === "string" ? input : input.url, location.origin);
        const path = held.find((end) => url.pathname.endsWith(end));
        if (!path) return demo(input, init);
        const said = JSON.parse(init.body);
        sent.texts.push(said.text);
        sent.ids.push(said.client_id);
        await new Promise((go) => { sent.release = sent.releases[path] = go; });
        if (sent.cut) { demo(input, init); throw new TypeError("Failed to fetch"); } // it arrived, the answer did not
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

  // Firefox reports the end of a composition before the input event that carries its text.
  test(`GitHub ${mode}: a word whose composition ends before its input event is kept as chosen`, async (t) => {
    const page = await openGitHub(t, mode);
    await sendGitHub(page, mode);
    await page.locator(GH).evaluate((box) => {
      box.focus();
      box.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true }));
      box.value += "nihao";
      box.dispatchEvent(new InputEvent("input", { bubbles: true, isComposing: true }));
    });
    await release(page);
    await settled(page, mode);
    assert.equal(await page.locator(GH).inputValue(), "第一条nihao");
    await page.locator(GH).evaluate((box) => {
      box.value = "第一条你好";
      box.dispatchEvent(new CompositionEvent("compositionend", { bubbles: true, data: "你好" }));
      box.dispatchEvent(new InputEvent("input", { bubbles: true }));
    });
    await value(page, GH, "你好");
    await sendGitHub(page, mode, 2);
    assert.match(await page.evaluate(() => window.__sent.texts[1]), mode === "comment" ? /^你好$/ : /】\n你好\n/);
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

for (const mode of Object.keys(GITHUB)) for (const hold of [0, 120]) {
  test(`GitHub ${mode}: one click ${hold}ms long sends a word still being composed, alone and once`, async (t) => {
    const page = await openGitHub(t, mode);
    await sendGitHub(page, mode);
    await page.locator(GH).click();
    await page.keyboard.press("End");
    const keyboard = await page.context().newCDPSession(page);
    await keyboard.send("Input.imeSetComposition", { text: "你好", selectionStart: 2, selectionEnd: 2 });
    await release(page);
    await settled(page, mode);
    await page.locator(GH_SEND).click({ delay: hold });
    if (mode === "comment") await page.locator("#ask-ok").click();
    await sentCount(page, 2);
    assert.match(await page.evaluate(() => window.__sent.texts[1]), mode === "comment" ? /^你好$/ : /】\n你好\n/);
    await release(page);
    await value(page, GH, "");
    assert.equal(await page.evaluate(() => window.__sent.texts.length), 2);
  });
}

const OTHER = "example/shop-web/issues/91", FIRST = "example/shop-api/pulls/412";
const openItem = async (page, id, mode) => {
  await page.locator(`[data-gh-item="${id}"] .inbox-open`).click();
  await page.locator(`[data-gh-current="${id}"] [data-gh-mode="${mode}"]`).click();
};
for (const mode of Object.keys(GITHUB)) {
  test(`GitHub ${mode}: coming back to an item does not send its text again, and the other item is free`, async (t) => {
    const page = await openGitHub(t, mode);
    await sendGitHub(page, mode);
    await openItem(page, OTHER, mode);
    assert.equal(await page.locator(GH_SEND).isDisabled(), false);
    await openItem(page, FIRST, mode);
    assert.equal(await page.locator(GH_SEND).isDisabled(), true);
    assert.equal(await page.locator(GH).inputValue(), "第一条");
    await release(page);
    await value(page, GH, "");
    assert.equal(await page.evaluate(() => window.__sent.texts.length), 1);
    assert.equal(await page.locator(GH_SEND).isDisabled(), false);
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
  const page = await open(t, "#/auto/inbox", "/api/super/say", "/api/inbox/reply");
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

for (const [how, submit] of Object.entries({
  "with Enter": (page) => page.locator(INPUT).press("Enter"),
  "after a click elsewhere": async (page) => {
    await page.locator("#inbox-detail .conv-msgs").click({ position: { x: 4, y: 4 } });
    await page.locator(HANDOFF).click();
  },
})) test(`a chat handed over ${how} that failed can be handed over with a click`, async (t) => {
  const page = await openHandoff(t);
  await page.evaluate(() => { window.__sent.fail = true; });
  await submit(page);
  await sentCount(page, 1);
  await release(page);
  await page.waitForFunction((b) => !document.querySelector(b).disabled, HANDOFF);
  await page.locator(HANDOFF).click({ timeout: 3000 });
  await sentCount(page, 2);
});

// The second text goes out with the first still in front of it, by the other way.
const WAYS = { collie: ["/api/super/say", HANDOFF], reply: ["/api/inbox/reply", "#inbox-detail [data-conv-send-reply]"] };
for (const [first, second] of [["collie", "reply"], ["reply", "collie"]]) for (const order of [[first, second], [second, first]]) {
  test(`a text sent by ${first}, then more by ${second}, leaves nothing when ${order[0]} answers first`, async (t) => {
    const page = await openHandoff(t);
    await pick(page, first);
    await page.locator(WAYS[first][1]).click();
    await sentCount(page, 1);
    await pick(page, second);
    await page.locator(INPUT).press("End");
    await page.keyboard.type("第二条");
    await page.locator(WAYS[second][1]).click();
    await sentCount(page, 2);
    for (const way of order) {
      await page.evaluate((path) => window.__sent.releases[path](), WAYS[way][0]);
      await page.waitForFunction((b) => document.querySelector(b)?.disabled !== true, WAYS[way][1]);
    }
    await value(page, INPUT, "");
  });
}

for (const [where, start, input, send] of [
  ["GitHub task", (t) => openGitHub(t, "collie"), GH, GH_SEND],
  ["chat handed to Duomu", openHandoff, INPUT, HANDOFF],
]) {
  const lose = async (t) => {
    const page = await start(t);
    await page.evaluate(() => { window.__sent.cut = true; });
    await page.locator(send).click();
    await sentCount(page, 1);
    await release(page);
    await page.waitForFunction((b) => !document.querySelector(b).disabled, send);
    assert.equal(await page.locator(input).inputValue(), "第一条");
    return page;
  };
  const again = async (page, n) => {
    await page.locator(send).click();
    await sentCount(page, n);
    await release(page);
    return page.evaluate(() => window.__sent);
  };

  test(`${where}: arrived but unanswered, the next click sends the same message once`, async (t) => {
    const page = await lose(t);
    const lost = await again(page, 2);
    await page.waitForFunction((b) => !document.querySelector(b).disabled, send);
    await page.evaluate(() => { window.__sent.cut = false; });
    await again(page, 3);
    await value(page, input, "");
    const { ids, texts } = await page.evaluate(() => window.__sent);
    assert.ok(ids[0], "has a client_id");
    assert.deepEqual([new Set(ids).size, new Set(texts).size, lost.ids.length], [1, 1, 2]);
    // It went through, so the same words are a new message now.
    await page.locator(input).fill("第一条");
    const next = await again(page, 4);
    assert.notEqual(next.ids[3], ids[0]);
  });

  test(`${where}: words changed after an unanswered try are a message of their own`, async (t) => {
    const page = await lose(t);
    await page.evaluate(() => { window.__sent.cut = false; });
    await page.locator(input).fill("第二条");
    const { ids, texts } = await again(page, 2);
    assert.ok(ids[1] && ids[1] !== ids[0]);
    assert.match(texts[1], /\n第二条\n/);
  });
}
