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
  return openIn(t, "zh", hash, ...held);
}
async function openIn(t, lang, hash, ...held) {
  const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, serviceWorkers: "block", locale: "zh-CN", reducedMotion: "reduce" });
  t.after(() => context.close());
  await context.addInitScript(([lang, held]) => {
    localStorage.setItem("duomu.lang", JSON.stringify(lang));
    const sent = window.__sent = { texts: [], ids: [], items: [], logins: [], bodies: [], inboxLogins: [], login: "", baseLogin: "", reminders: {}, reminderPosts: [], reminderDelayMs: 0, holdReminderSave: false, releaseReminderSave: null, fail: false, release: null, releases: {} }, arrived = new Set();
    document.addEventListener("DOMContentLoaded", () => {
      const demo = window.fetch.bind(window);
      const rewriteBody = (init, body) => ({ ...init, body: JSON.stringify(body) });
      window.fetch = async (input, init = {}) => {
        const url = new URL(typeof input === "string" ? input : input.url, location.origin);
        if (url.pathname === "/api/inbox/reminder") {
          if (init?.body) {
            if (sent.failReminderSave) return Response.json({ error: "保存失败" }, { status: 503 });
            const body = JSON.parse(init.body), rec = sent.reminders[body.id];
            sent.reminderPosts.push(body);
            if (sent.holdReminderSave) await new Promise((go) => { sent.releaseReminderSave = go; });
            else if (sent.reminderDelayMs) await new Promise((go) => setTimeout(go, sent.reminderDelayMs));
            if (!rec) return Response.json({ error: "not found" }, { status: 404 });
            if (body.text_rev != null && body.text_rev !== (rec.text_rev || 0)) {
              return Response.json({ error: "草稿在别处改过", code: "draft_changed", draft: rec.draft, text_rev: rec.text_rev || 0 }, { status: 409 });
            }
            rec.text_rev = (rec.text_rev || 0) + 1;
            if (body.discard) rec.send = { state: "discarded" };
            else rec.draft = body.draft;
            return Response.json({ text_rev: rec.text_rev });
          }
          const rec = sent.reminders[url.searchParams.get("id")];
          return rec ? Response.json(rec) : Response.json({ error: "not found" }, { status: 404 });
        }
        if (url.pathname === "/api/inbox") {
          const res = await demo(input, init);
          const body = await res.json();
          const view = body?.channels?.github?.view;
          if (view?.login && !sent.baseLogin) sent.baseLogin = view.login;
          if (view && sent.login) view.login = sent.login;
          if (view) sent.inboxLogins.push(view.login || "");
          return Response.json(body, { status: res.status });
        }
        if (url.pathname === "/api/inbox/channel/github/sync") {
          const res = await demo(input, init);
          const body = await res.json();
          if (sent.login) body.login = sent.login;
          return Response.json(body, { status: res.status });
        }
        const path = held.find((end) => url.pathname.endsWith(end));
        if (!path) {
          if (sent.login && sent.baseLogin && url.pathname.startsWith("/api/inbox/channel/github/") && typeof init?.body === "string") {
            const body = JSON.parse(init.body);
            if (body.login === sent.login) return demo(input, rewriteBody(init, { ...body, login: sent.baseLogin }));
          }
          return demo(input, init);
        }
        const said = JSON.parse(init.body);
        sent.texts.push(said.text);
        sent.ids.push(said.client_id);
        sent.items.push(said.id || "");
        sent.logins.push(said.login || "");
        sent.bodies.push(said);
        await new Promise((go) => { sent.release = sent.releases[path] = go; });
        const replayed = said.report_replay && arrived.has(said.client_id);
        if (sent.lost === "request") throw new TypeError("Failed to fetch");
        if (said.client_id && !sent.fail) arrived.add(said.client_id);
        if (sent.lost === "answer") throw new TypeError("Failed to fetch");
        if (replayed && !sent.fail) return Response.json({ entry: "e-before", text: said.text, replayed });
        if (sent.fail) return new Response(JSON.stringify({ error: "发送失败" }), { status: 400, headers: { "Content-Type": "application/json" } });
        if (sent.login && sent.baseLogin && url.pathname.startsWith("/api/inbox/channel/github/") && said.login === sent.login) {
          return demo(input, rewriteBody(init, { ...said, login: sent.baseLogin }));
        }
        return demo(input, init);
      };
    });
  }, [lang, held]);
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
const switchLogin = async (page, nextLogin) => {
  const n = await page.evaluate((nextLogin) => {
    window.__sent.login = nextLogin;
    return window.__sent.inboxLogins.length + 1;
  }, nextLogin);
  await page.locator('[data-gh="sync"]').click();
  await page.waitForFunction(([n, login]) => window.__sent.inboxLogins.length >= n && window.__sent.inboxLogins.at(-1) === login, [n, nextLogin]);
  await page.locator('[data-gh="sync"]').waitFor();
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

  test(`GitHub ${mode}: text typed before receipt stays on its item across switches before receipt`, async (t) => {
    const page = await openGitHub(t, mode);
    await sendGitHub(page, mode);
    await page.locator(GH).click();
    await page.keyboard.press("End");
    await page.keyboard.type(" 第二条");
    await openItem(page, OTHER, mode);
    assert.doesNotMatch(await page.locator(GH).inputValue(), /第一条|第二条/);
    assert.equal(await page.locator(GH_SEND).isDisabled(), false);
    await page.locator(GH).fill("另一条事项");
    await openItem(page, FIRST, mode);
    assert.equal(await page.locator(GH).inputValue(), "第一条 第二条");
    assert.equal(await page.locator(GH_SEND).isDisabled(), true);
    await release(page);
    await value(page, GH, "第二条");
    await settled(page, mode);
    assert.equal(await page.evaluate(() => window.__sent.texts.length), 1);
    await sendGitHub(page, mode, 2);
    const second = await page.evaluate(() => ({ text: window.__sent.texts[1], item: window.__sent.items[1] }));
    assert.match(second.text, mode === "comment" ? /^第二条$/ : /【GitHub · example\/shop-api#412】\n第二条\n/);
    if (mode === "comment") assert.equal(second.item, FIRST);
    await release(page);
    await value(page, GH, "");
    await openItem(page, OTHER, mode);
    assert.equal(await page.locator(GH).inputValue(), "另一条事项");
  });

  test(`GitHub ${mode}: text typed before receipt settles on its own item while viewing another`, async (t) => {
    const page = await openGitHub(t, mode);
    await sendGitHub(page, mode);
    await page.locator(GH).click();
    await page.keyboard.press("End");
    await page.keyboard.type(" 第二条");
    await openItem(page, OTHER, mode);
    await page.locator(GH).fill("另一条事项");
    await release(page);
    await settled(page, mode);
    assert.equal(await page.locator(GH).inputValue(), "另一条事项");
    await sendGitHub(page, mode, 2);
    const otherSent = await page.evaluate(() => ({ text: window.__sent.texts[1], item: window.__sent.items[1] }));
    assert.match(otherSent.text, mode === "comment" ? /^另一条事项$/ : /【GitHub · example\/shop-web#91】\n另一条事项\n/);
    if (mode === "comment") assert.equal(otherSent.item, OTHER);
    await release(page);
    await value(page, GH, "");
    await openItem(page, FIRST, mode);
    assert.equal(await page.locator(GH).inputValue(), "第二条");
    assert.equal(await page.locator(GH_SEND).isDisabled(), false);
    await sendGitHub(page, mode, 3);
    const firstNext = await page.evaluate(() => ({ text: window.__sent.texts[2], item: window.__sent.items[2] }));
    assert.match(firstNext.text, mode === "comment" ? /^第二条$/ : /【GitHub · example\/shop-api#412】\n第二条\n/);
    if (mode === "comment") assert.equal(firstNext.item, FIRST);
    await release(page);
    await value(page, GH, "");
  });

  test(`GitHub ${mode}: text rewritten over the one being sent stays whole across item switches`, async (t) => {
    const page = await openGitHub(t, mode);
    await sendGitHub(page, mode);
    await page.locator(GH).click();
    await page.keyboard.press("ControlOrMeta+a");
    await page.keyboard.type("第一条改了");
    await openItem(page, OTHER, mode);
    await openItem(page, FIRST, mode);
    assert.equal(await page.locator(GH).inputValue(), "第一条改了");
    assert.equal(await page.locator(GH_SEND).isDisabled(), true);
    await release(page);
    await settled(page, mode);
    assert.equal(await page.locator(GH).inputValue(), "第一条改了");
  });

  test(`GitHub ${mode}: clearing the box while sending stays empty after switching items and confirmation`, async (t) => {
    const page = await openGitHub(t, mode);
    await sendGitHub(page, mode);
    await page.locator(GH).fill("");
    await openItem(page, OTHER, mode);
    await openItem(page, FIRST, mode);
    assert.equal(await page.locator(GH).inputValue(), "");
    assert.equal(await page.locator(GH_SEND).isDisabled(), true);
    await release(page);
    await settled(page, mode);
    await page.waitForFunction((b) => !document.querySelector(b)?.disabled, GH_SEND);
    assert.equal(await page.locator(GH).inputValue(), "");
    assert.equal(await page.evaluate(() => window.__sent.texts.length), 1);
  });

  test(`GitHub ${mode}: clearing the box while sending stays isolated across account change`, async (t) => {
    const page = await openGitHub(t, mode);
    await sendGitHub(page, mode);
    await page.locator(GH).fill("");
    await switchLogin(page, "maya");
    await openItem(page, FIRST, mode);
    assert.doesNotMatch(await page.locator(GH).inputValue(), /第一条/);
    if (mode === "comment") assert.equal(await page.locator(GH).inputValue(), "");
    assert.equal(await page.locator(GH_SEND).isDisabled(), false);
    await release(page);
    await settled(page, mode);
    assert.doesNotMatch(await page.locator(GH).inputValue(), /第一条/);
    await switchLogin(page, "you");
    await openItem(page, FIRST, mode);
    assert.doesNotMatch(await page.locator(GH).inputValue(), /第一条/);
    if (mode === "comment") assert.equal(await page.locator(GH).inputValue(), "");
  });

  test(`GitHub ${mode}: switching account while sending hides the old text and isolates late receipt`, async (t) => {
    const page = await openGitHub(t, mode);
    await sendGitHub(page, mode);
    await switchLogin(page, "maya");
    await openItem(page, FIRST, mode);
    assert.doesNotMatch(await page.locator(GH).inputValue(), /第一条/);
    if (mode === "comment") assert.equal(await page.locator(GH).inputValue(), "");
    assert.equal(await page.locator(GH_SEND).isDisabled(), false);
    await page.locator(GH).fill("新账号内容");
    await release(page);
    await settled(page, mode);
    assert.equal(await page.locator(GH).inputValue(), "新账号内容");
    await sendGitHub(page, mode, 2);
    const second = await page.evaluate(() => ({ text: window.__sent.texts[1], login: window.__sent.logins[1] }));
    assert.match(second.text, mode === "comment" ? /^新账号内容$/ : /【GitHub · example\/shop-api#412】\n新账号内容\n/);
    if (mode === "comment") assert.equal(second.login, "maya");
    await release(page);
    await value(page, GH, "");
    await switchLogin(page, "you");
    await openItem(page, FIRST, mode);
    assert.doesNotMatch(await page.locator(GH).inputValue(), /第一条|新账号内容/);
    if (mode === "comment") assert.equal(await page.locator(GH).inputValue(), "");
  });

  test(`GitHub ${mode}: text typed while sending stays isolated across account change`, async (t) => {
    const page = await openGitHub(t, mode);
    await sendGitHub(page, mode);
    await page.locator(GH).click();
    await page.keyboard.press("End");
    await page.keyboard.type(" 第二条");
    await switchLogin(page, "maya");
    await openItem(page, FIRST, mode);
    assert.doesNotMatch(await page.locator(GH).inputValue(), /第一条|第二条/);
    assert.equal(await page.locator(GH_SEND).isDisabled(), false);
    await page.locator(GH).fill("新账号草稿");
    await release(page);
    await settled(page, mode);
    assert.equal(await page.locator(GH).inputValue(), "新账号草稿");
    await switchLogin(page, "you");
    await openItem(page, FIRST, mode);
    assert.equal(await page.locator(GH).inputValue(), "第二条");
    assert.equal(await page.locator(GH_SEND).isDisabled(), false);
    await sendGitHub(page, mode, 2);
    const second = await page.evaluate(() => ({ text: window.__sent.texts[1], login: window.__sent.logins[1] }));
    assert.match(second.text, mode === "comment" ? /^第二条$/ : /【GitHub · example\/shop-api#412】\n第二条\n/);
    if (mode === "comment") assert.equal(second.login, "you");
    await release(page);
    await value(page, GH, "");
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

test("GitHub comment: reopening an edited reminder draft keeps its origin IDs and a different draft does not inherit them", async (t) => {
  const href = "#/inbox/github/example%2Fshop-api%23412";
  const page = await open(t, "#/inbox/github/example%2Fshop-web%2391", GITHUB.comment.path);
  await page.evaluate((href) => {
    window.__sent.reminders = {
      e990001: { href, draft: "建议合并。", text_rev: 0 },
      e990002: { href, draft: "另一份草稿。", text_rev: 0 },
    };
    location.hash = `${href}?draft=e990001`;
  }, href);
  await value(page, GH, "建议合并。");
  assert.equal(await page.locator(GH).getAttribute("data-reminder"), "e990001");
  await page.locator(GH).fill("建议合并，稍后上线。");
  await openItem(page, OTHER, "comment");
  await page.evaluate((href) => { location.hash = `${href}?draft=e990001`; }, href);
  await page.locator(`[data-gh-current="${FIRST}"] [data-gh-input]`).waitFor();
  await value(page, GH, "建议合并，稍后上线。");
  await page.waitForFunction((sel) => document.querySelector(sel)?.dataset.reminder === "e990001", GH);
  await sendGitHub(page, "comment", 1);
  const firstBody = await page.evaluate(() => window.__sent.bodies[0]);
  assert.equal(firstBody.text, "建议合并，稍后上线。");
  assert.equal(firstBody.reminder_entry_id, "e990001");
  assert.equal(typeof firstBody.draft_text_rev, "number");
  assert.ok(firstBody.draft_text_rev >= 1, `expected draft_text_rev >= 1, got ${firstBody.draft_text_rev}`);
  await release(page);
  await value(page, GH, "");
  await settled(page, "comment");

  // A new comment typed afterward must not inherit the settled reminder's origin.
  await page.locator(GH).fill("全新评论");
  assert.equal(await page.locator(GH).getAttribute("data-reminder"), "");
  await sendGitHub(page, "comment", 2);
  const secondBody = await page.evaluate(() => window.__sent.bodies[1]);
  assert.equal(secondBody.text, "全新评论");
  assert.equal(secondBody.reminder_entry_id, undefined);
  assert.equal(secondBody.draft_text_rev, undefined);
  await release(page);
  await value(page, GH, "");

  // Opening a different reminder link while a manual draft exists must not attach its origin.
  await page.locator(GH).fill("手动草稿");
  await openItem(page, OTHER, "comment");
  await page.evaluate((href) => { location.hash = `${href}?draft=e990002`; }, href);
  await page.locator("#toast, .toast", { hasText: "评论框已有编辑" }).first().waitFor();
  assert.equal(await page.locator(GH).inputValue(), "手动草稿");
  assert.equal(await page.locator(GH).getAttribute("data-reminder"), "");
  await sendGitHub(page, "comment", 3);
  const thirdBody = await page.evaluate(() => window.__sent.bodies[2]);
  assert.equal(thirdBody.text, "手动草稿");
  assert.equal(thirdBody.reminder_entry_id, undefined);
  assert.equal(thirdBody.draft_text_rev, undefined);
  await release(page);
  await value(page, GH, "");
});

test("GitHub comment: two-tab reminder updates show newer text when unedited and conflict when locally edited", async (t) => {
  const href = "#/inbox/github/example%2Fshop-api%23412";
  const page = await open(t, "#/inbox/github/example%2Fshop-web%2391", GITHUB.comment.path);
  await page.evaluate((href) => {
    window.__sent.reminders = {
      e990003: { href, draft: "v1", text_rev: 1 },
      e990004: { href, draft: "v1", text_rev: 1 },
    };
    location.hash = `${href}?draft=e990003`;
  }, href);
  // Part 1: unedited since v2 was saved — reopening shows Tab B's v3 and publishes v3.
  await value(page, GH, "v1");
  await page.locator(GH).fill("v2");
  await page.waitForFunction(() => window.__sent.reminders.e990003.text_rev === 2);
  await page.evaluate(() => {
    window.__sent.reminders.e990003.draft = "v3";
    window.__sent.reminders.e990003.text_rev = 3;
  });
  await openItem(page, OTHER, "comment");
  await page.evaluate((href) => { location.hash = `${href}?draft=e990003`; }, href);
  await page.locator(`[data-gh-current="${FIRST}"] [data-gh-input]`).waitFor();
  await value(page, GH, "v3");
  await sendGitHub(page, "comment", 1);
  const unedited = await page.evaluate(() => ({ body: window.__sent.bodies[0], rec: window.__sent.reminders.e990003 }));
  assert.equal(unedited.body.text, "v3");
  assert.equal(unedited.body.reminder_entry_id, "e990003");
  assert.equal(unedited.body.draft_text_rev, 3);
  assert.equal(unedited.rec.draft, "v3");
  assert.equal(unedited.rec.text_rev, 3);
  await release(page);
  await value(page, GH, "");
  await settled(page, "comment");

  // Part 2: locally edited based on v2 while Tab B saved v3 — publishing sends rev=2 and hits conflict handling.
  await openItem(page, OTHER, "comment");
  await page.evaluate((href) => { location.hash = `${href}?draft=e990004`; }, href);
  await value(page, GH, "v1");
  await page.locator(GH).fill("v2");
  await page.waitForFunction(() => window.__sent.reminders.e990004.text_rev === 2);
  await page.evaluate(() => {
    window.__sent.reminders.e990004.draft = "v3";
    window.__sent.reminders.e990004.text_rev = 3;
    window.__sent.failReminderSave = true;
  });
  await page.locator(GH).fill("v2 本地修改");
  await openItem(page, OTHER, "comment");
  await page.evaluate((href) => { location.hash = `${href}?draft=e990004`; }, href);
  await page.locator(`[data-gh-current="${FIRST}"] [data-gh-input]`).waitFor();
  await page.locator("#toast, .toast", { hasText: "草稿的修改没有存上" }).first().waitFor();
  assert.equal(await page.locator(GH).inputValue(), "v2 本地修改");
  await page.evaluate(() => { window.__sent.failReminderSave = false; });
  await page.locator(GH_SEND).click();
  await page.locator("#ask-ok").click();
  await value(page, GH, "v3");
  await page.locator("#toast, .toast", { hasText: "草稿在别处改过" }).first().waitFor();
  await page.waitForFunction((b) => !document.querySelector(b)?.disabled, GH_SEND);
  const afterConflict = await page.evaluate(() => ({ count: window.__sent.bodies.length, rec: window.__sent.reminders.e990004 }));
  assert.equal(afterConflict.count, 1, "stale edited text must not be published");
  assert.equal(afterConflict.rec.draft, "v3");
  assert.equal(afterConflict.rec.text_rev, 3);
  await sendGitHub(page, "comment", 2);
  const resolved = await page.evaluate(() => window.__sent.bodies[1]);
  assert.equal(resolved.text, "v3");
  assert.equal(resolved.reminder_entry_id, "e990004");
  assert.equal(resolved.draft_text_rev, 3);
  await release(page);
  await value(page, GH, "");
});

for (const [label, holdMode] of [["250ms delay", "delay"], ["blocked response", "block"]]) {
  test(`GitHub comment: typing while a reminder autosave is in flight advances its revision (${label})`, async (t) => {
    const href = "#/inbox/github/example%2Fshop-api%23412";
    const page = await open(t, "#/inbox/github/example%2Fshop-web%2391", GITHUB.comment.path);
    await page.evaluate(([href, holdMode]) => {
      window.__sent.reminders = { e990005: { href, draft: "v1", text_rev: 1 } };
      if (holdMode === "delay") window.__sent.reminderDelayMs = 250;
      else window.__sent.holdReminderSave = true;
      location.hash = `${href}?draft=e990005`;
    }, [href, holdMode]);
    await value(page, GH, "v1");
    await page.locator(GH).fill("第一段");
    await page.waitForFunction(() => window.__sent.reminderPosts.length === 1);
    await page.locator(GH).click();
    await page.keyboard.press("End");
    await page.keyboard.type(" 第二段");
    if (holdMode === "block") {
      await page.evaluate(() => {
        window.__sent.holdReminderSave = false;
        window.__sent.releaseReminderSave();
      });
    }
    await page.waitForFunction(() => window.__sent.reminders.e990005.text_rev === 3);
    const state = await page.evaluate(() => ({
      val: document.querySelector("#inbox-detail [data-gh-input]")?.value,
      rec: window.__sent.reminders.e990005,
      revs: window.__sent.reminderPosts.map((p) => p.text_rev),
      toasts: document.querySelector("#toasts")?.textContent || "",
    }));
    assert.equal(state.val, "第一段 第二段");
    assert.equal(state.rec.draft, "第一段 第二段");
    assert.deepEqual(state.revs, [1, 2]);
    assert.doesNotMatch(state.toasts, /别处改过/);
    await sendGitHub(page, "comment", 1);
    const body = await page.evaluate(() => window.__sent.bodies[0]);
    assert.equal(body.text, "第一段 第二段");
    assert.equal(body.reminder_entry_id, "e990005");
    assert.equal(body.draft_text_rev, 3);
    await release(page);
    await value(page, GH, "");
  });
}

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

// The places that hand something to Duomu; what they send again is up to one helper.
const DRAFT = "#wb-triage-draft", SAY = "/api/super/say";
const wbItem = async (page) => {
  await page.evaluate(async () => {
    const { pending } = await (await fetch("/api/super")).json();
    window.wbItem ||= pending.find((p) => p.options?.length && !p.require_choice).id;
    location.hash = `#/wb/_/item/${window.wbItem}`;
  });
  await page.locator(DRAFT).waitFor();
};
const PLACES = {
  "GitHub task": {
    input: GH, send: GH_SEND, hash: "#/inbox/github/example%2Fshop-api%23412", done: ["已带上下文发给 Duomu", "Sent to Duomu with context"],
    enter: (page) => page.locator('#inbox-detail [data-gh-mode="collie"]').click(),
    leave: async (page) => { await openItem(page, OTHER, "collie"); await openItem(page, FIRST, "collie"); },
  },
  "chat handed to Duomu": {
    input: INPUT, send: HANDOFF, hash: "#/auto/inbox", done: ["已带上下文发给 Duomu", "Sent to Duomu with context"],
    enter: async (page) => { await page.locator('.inbox-row[data-conv="larkx:oc_5"]').click(); await pick(page, "collie"); },
    leave: async (page) => {
      await page.locator('.inbox-row[data-conv]:not([data-conv="larkx:oc_5"])').first().click();
      await page.locator('.inbox-row[data-conv="larkx:oc_5"]').click();
      await pick(page, "collie");
    },
  },
  "workbench item": {
    input: DRAFT, send: '[data-wb-triage-action="delegate"]', hash: "#/wb", done: ["已交给 Duomu", "Handed off to Duomu"], confirm: true,
    enter: wbItem,
    leave: async (page) => {
      await page.evaluate(() => { location.hash = "#/wb"; });
      await page.locator(DRAFT).waitFor({ state: "detached" });
      await wbItem(page);
    },
  },
};
for (const [where, { input, send, hash, done, confirm, enter, leave }] of Object.entries(PLACES)) {
  const start = async (t, lang = "zh") => {
    const page = await openIn(t, lang, hash, SAY);
    await enter(page);
    await page.locator(input).fill("第一条");
    // Every notice, however soon the next one takes its place.
    await page.evaluate(() => {
      window.notices = [];
      const box = document.querySelector("#toasts") || document.body;
      new MutationObserver((list) => list.forEach(({ addedNodes }) => addedNodes.forEach((n) => n.textContent && window.notices.push(n.textContent))))
        .observe(box, { childList: true, subtree: true });
    });
    return page;
  };
  // One click, answered: how is "", "request" or "answer" lost, or "refused".
  const click = async (page, how = "") => {
    const n = await page.evaluate((how) => {
      const { __sent: sent } = window;
      sent.lost = how === "refused" ? "" : how;
      sent.fail = how === "refused";
      window.notices.length = 0;
      return sent.texts.length + 1;
    }, how);
    await page.locator(send).click();
    if (confirm) await page.locator("#ask-ok").click();
    await sentCount(page, n);
    await release(page);
    await page.waitForFunction(([b, away]) => window.notices.length && (away || !document.querySelector(b)?.disabled), [send, confirm && !how]);
    return page.evaluate(() => ({ ids: window.__sent.ids, texts: window.__sent.texts, notices: window.notices.join("|") }));
  };
  const AGAIN = { zh: "上次已送到，没有重发", en: "Already sent last time; not sent again" };

  for (const lang of ["zh", "en"]) test(`${where}: arrived but unanswered, the next click says so and the one after is new (${lang})`, async (t) => {
    const page = await start(t, lang);
    await click(page, "answer");
    assert.equal(await page.locator(input).inputValue(), "第一条");
    // The answer that says so may be lost as well.
    await click(page, "answer");
    const again = await click(page);
    assert.ok(again.ids[0], "has a client_id");
    assert.equal(new Set(again.ids).size, 1);
    assert.ok(again.notices.includes(AGAIN[lang]), again.notices);
    for (const words of done) assert.ok(!again.notices.includes(words), again.notices);
    assert.equal(await page.getByText(/已附带「|Sent to Duomu with last/).count(), 0);
    assert.equal(await page.locator(input).inputValue(), "第一条", "still there to send again");
    const next = await click(page);
    assert.notEqual(next.ids[3], next.ids[0]);
    assert.ok(next.notices.includes(done[lang === "en" ? 1 : 0]), next.notices);
    if (!confirm) await value(page, input, "");
  });

  if (input === GH) test("GitHub task: returning to an unchanged default task starts a new handoff", async (t) => {
    const page = await open(t, hash, SAY);
    await enter(page);
    const original = await page.locator(input).inputValue();
    assert.ok(original);
    await page.evaluate(() => { window.__sent.lost = "answer"; });
    await sendGitHub(page, "collie");
    await release(page);
    await page.waitForFunction((b) => !document.querySelector(b).disabled, send);
    await leave(page);
    assert.equal(await page.locator(input).inputValue(), original);
    await page.evaluate(() => { window.__sent.lost = ""; });
    await sendGitHub(page, "collie", 2);
    const ids = await page.evaluate(() => window.__sent.ids);
    assert.ok(ids[0] && ids[1] && ids[0] !== ids[1]);
    await release(page);
    await settled(page, "collie");
    await value(page, input, "");
  });

  if (input === GH) test("GitHub task: retrying a typed task after switching items reuses its client_id", async (t) => {
    const page = await start(t);
    await click(page, "answer");
    await leave(page);
    assert.equal(await page.locator(input).inputValue(), "第一条");
    const again = await click(page);
    assert.ok(again.ids[0], "has a client_id");
    assert.equal(again.ids[1], again.ids[0]);
    assert.ok(again.notices.includes(AGAIN.zh), again.notices);
    for (const words of done) assert.ok(!again.notices.includes(words), again.notices);
    assert.equal(await page.locator(input).inputValue(), "第一条");
    const next = await click(page);
    assert.notEqual(next.ids[2], next.ids[0]);
    assert.ok(next.notices.includes(done[0]), next.notices);
    await value(page, input, "");
  });

  if (input === GH) test("GitHub task: lost receipt stays isolated across account change", async (t) => {
    const page = await start(t);
    await click(page, "answer");
    await switchLogin(page, "maya");
    await openItem(page, FIRST, "collie");
    assert.notEqual(await page.locator(input).inputValue(), "第一条");
    await page.locator(input).fill("第一条");
    const otherAcct = await click(page);
    assert.ok(otherAcct.ids[0] && otherAcct.ids[1] && otherAcct.ids[1] !== otherAcct.ids[0]);
    assert.ok(otherAcct.notices.includes(done[0]) && !otherAcct.notices.includes(AGAIN.zh), otherAcct.notices);
    await value(page, input, "");
    await switchLogin(page, "you");
    await openItem(page, FIRST, "collie");
    assert.equal(await page.locator(input).inputValue(), "第一条");
    const again = await click(page);
    assert.equal(again.ids[2], again.ids[0]);
    assert.ok(again.notices.includes(AGAIN.zh), again.notices);
    for (const words of done) assert.ok(!again.notices.includes(words), again.notices);
    assert.equal(await page.locator(input).inputValue(), "第一条");
  });

  test(`${where}: the same words typed again, or after leaving, are a message of their own`, async (t) => {
    const page = await start(t);
    await click(page, "answer");
    await page.locator(input).fill("");
    await page.locator(input).fill("第一条");
    await click(page, "answer");
    await leave(page);
    await page.locator(input).fill("第一条");
    const { ids, notices } = await click(page);
    assert.equal(new Set(ids).size, 3);
    assert.ok(notices.includes(done[0]) && !notices.includes(AGAIN.zh), notices);
  });

  test(`${where}: a refusal after an unanswered try keeps that message, a first one does not`, async (t) => {
    const page = await start(t);
    await click(page, "refused");
    await click(page, "answer");
    await click(page, "refused");
    const { ids, notices } = await click(page);
    assert.notEqual(ids[0], ids[1]);
    assert.deepEqual([ids[2], ids[3]], [ids[1], ids[1]]);
    assert.ok(notices.includes(AGAIN.zh), notices);
  });
}

test("a chat handed over again after a lost request carries what came in since", async (t) => {
  const { hash, enter } = PLACES["chat handed to Duomu"], page = await open(t, hash, SAY);
  await enter(page);
  await page.locator(INPUT).fill("第一条");
  const go = async (n, lost) => {
    await page.evaluate((lost) => { window.__sent.lost = lost; }, lost);
    await page.locator(HANDOFF).click();
    await sentCount(page, n);
    await release(page);
    await page.waitForFunction((b) => !document.querySelector(b).disabled, HANDOFF);
  };
  await go(1, "request");
  // A message comes in and the page draws it, with the note still in the box.
  await page.evaluate(() => {
    const before = window.fetch;
    window.fetch = async (input, init) => {
      const res = await before(input, init), url = String(input?.url || input);
      if (init?.method === "POST" || !/\/api\/inbox\/conv/.test(url)) return res;
      const body = await res.json();
      if (body.msgs?.length) body.msgs = [...body.msgs, { ...body.msgs.at(-1), id: "m-new", mine: false, text: "刚来的新消息", at: new Date().toISOString() }];
      return Response.json(body);
    };
  });
  await page.waitForFunction(() => document.querySelector("#inbox-detail")?.textContent.includes("刚来的新消息"));
  await go(2, "");
  const { ids, texts } = await page.evaluate(() => window.__sent);
  assert.equal(ids[0], ids[1]);
  assert.ok(!texts[0].includes("刚来的新消息") && texts[1].includes("刚来的新消息"), texts[1]);
});
