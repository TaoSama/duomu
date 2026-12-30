// "Ask Duomu" on a module page: one entry, privacy notes under the module name,
// common questions sent in one tap, and a retry when the summary cannot be read.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { openDemoPage } from "./activity-log-browser-harness.mjs";

let browser;

before(async () => {
  const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
  assert.ok(playwright, "Run scripts/check.sh to provision Playwright");
  const { chromium } = createRequire(import.meta.url)(playwright);
  browser = await chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
});
after(async () => { await browser?.close(); });

const SHAPES = [
  { width: 1440, height: 900 },
  { width: 884, height: 780, mobile: true },
  { width: 390, height: 844, mobile: true },
  { width: 360, height: 800, mobile: true },
];
const questions = "#wb-assistant-questions button";

const EXTENSION = "ext-11a0b2c3d4e5f60718293a4b5c6d";
async function openModule(t, shape, id = "books") {
  const { context, page } = await openDemoPage(browser, { ...shape, hash: `#/wb/${id}` });
  t.after(() => context.close());
  page.setDefaultTimeout(8000);
  await page.locator("[data-wb-assist]").waitFor({ state: "visible" });
  // Counts what is asked, and fails summary reads while failReads is set.
  await page.evaluate(() => {
    window.asked = [];
    window.failReads = false;
    const real = window.fetch;
    window.fetch = (input, init) => {
      const url = String(input?.url ?? input);
      if (window.failReads && url.includes("/wb/read/")) {
        return Promise.resolve(new Response(JSON.stringify({ error: "读取超时" }), { status: 502, headers: { "Content-Type": "application/json" } }));
      }
      if (/\/api\/wb\/asks$/.test(url)) window.asked.push(JSON.parse(init.body));
      return real(input, init);
    };
  });
  return page;
}

const setLang = (page, lang) => page.evaluate((value) => window.DuomuI18n.setLang(value), lang);
const overflows = (page) => page.evaluate(() => {
  const dialog = document.querySelector("#wb-assistant").getBoundingClientRect();
  return [...document.querySelectorAll("#wb-assistant :is(button, p, textarea)")].filter((el) => {
    const box = el.getBoundingClientRect();
    return box.width && (box.left < dialog.left - 1 || box.right > dialog.right + 1);
  }).map((el) => el.id || el.textContent);
});

for (const shape of SHAPES) {
  test(`${shape.width}px: a common question goes out in one tap with the summary`, async (t) => {
    const page = await openModule(t, shape);
    await page.locator('[data-menu="wb-more-menu"]').click();
    assert.doesNotMatch(await page.locator("#wb-more-menu").innerText(), /发给 Duomu/, "no second way to send in the menu");
    await page.keyboard.press("Escape");
    const entry = page.locator("[data-wb-assist]");
    assert.equal(await entry.getAttribute("aria-label"), "问 Duomu");
    await entry.click();
    await page.locator(`${questions}:enabled`).first().waitFor();
    assert.equal(await page.locator("#wb-assistant-title").innerText(), "问 Duomu");
    assert.equal(await page.getByText("把内容发给 Duomu").count(), 0);
    const order = await page.evaluate(() => ["#wb-assistant-source", "#wb-assistant-sharing", "#wb-assistant-preview", "#wb-assistant-suggestions", "#wb-assistant-question"]
      .map((id) => document.querySelector(id).getBoundingClientRect().top));
    assert.deepEqual(order, [...order].sort((a, b) => a - b), "name, privacy notes, summary, questions, input");
    assert.match(await page.locator("#wb-assistant-sharing").innerText(), /^允许 Duomu 查看 · /);

    await page.locator("#wb-assistant-question").fill("写到一半");
    await page.locator(questions).nth(1).click();
    await page.locator("#wb-assistant-turns .msg.user").waitFor();
    assert.equal(await page.locator("#wb-assistant-turns .msg.user").innerText(), "有没有异常");
    const asked = await page.evaluate(() => window.asked);
    assert.equal(asked.length, 1);
    assert.equal(await page.locator("#wb-confirm").isVisible(), false, "only an extension asks first");
    assert.equal(asked[0].module, "books");
    assert.ok(asked[0].summary, "the summary goes with the question");
    assert.equal(await page.locator("#wb-assistant-question").inputValue(), "写到一半");

    await setLang(page, "en");
    assert.equal(await page.locator("#wb-assistant-title").innerText(), "Ask Duomu");
    await page.waitForFunction(() => document.querySelector("#wb-assistant-questions button").innerText === "Summarize Quick Notes");
    assert.deepEqual(await page.locator(questions).allInnerTexts(), ["Summarize Quick Notes", "Anything unusual?", "What should I do?"]);
    assert.match(await page.locator("#wb-assistant-sharing").innerText(), /^Duomu access · /);
    assert.equal(await page.locator("#wb-assistant-question").inputValue(), "写到一半");
    assert.deepEqual(await overflows(page), []);
    const beside = await page.evaluate(() => {
      const dialog = document.querySelector("#wb-assistant");
      return dialog.matches(":modal") || document.querySelector("[data-wb-assist]").getBoundingClientRect().right <= dialog.getBoundingClientRect().left;
    });
    assert.ok(beside, "the panel does not cover the button that opened it");
  });
}

test("a failed read shows why and offers a retry, and nothing can be asked until it works", async (t) => {
  const page = await openModule(t, { width: 390, height: 844, mobile: true });
  await page.evaluate(() => { window.failReads = true; });
  await page.locator("[data-wb-assist]").click();
  const retry = page.locator("#wb-assistant-retry");
  await retry.waitFor({ state: "visible" });
  assert.match(await page.locator("#wb-assistant-preview").innerText(), /读取超时/);
  assert.equal(await page.locator(`${questions}:enabled`).count(), 0);
  assert.equal(await page.locator(`${questions}:disabled`).count(), 3);
  assert.equal(await page.locator("#wb-assistant-send").isDisabled(), true);
  assert.match(await page.locator("#wb-assistant-sharing").innerText(), /^允许 Duomu 查看 · /, "the privacy notes stay");
  await setLang(page, "en");
  assert.equal(await retry.innerText(), "Retry");
  assert.equal(await page.locator(`${questions}:enabled`).count(), 0, "changing the language does not enable them");

  await page.locator("#wb-assistant-question").fill("my draft");
  await page.evaluate(() => { window.failReads = false; });
  await retry.click();
  await page.locator(`${questions}:enabled`).first().waitFor();
  assert.equal(await retry.isVisible(), false);
  assert.equal(await page.locator("#wb-assistant-question").inputValue(), "my draft");
});

test("the notes for a sensitive module that is not shared keep their wording", async (t) => {
  const page = await openModule(t, { width: 360, height: 800, mobile: true });
  const id = await page.evaluate(async () => {
    const { groups, modules } = await (await fetch("/api/wb")).json();
    const sensitive = modules.find((m) => m.sensitive);
    sensitive.share = "off";
    await fetch("/api/wb", { method: "POST", body: JSON.stringify({ groups, modules }) });
    return sensitive.id;
  });
  await page.evaluate((value) => { location.hash = `#/wb/${value}`; }, id);
  // The page first draws the module from the settings it had. Ask only once it shows the new ones.
  await page.locator("#wb-main").getByText("允许 Duomu 查看：不允许").waitFor();
  await page.locator("[data-wb-assist]").click();
  const notes = page.locator("#wb-assistant-sharing");
  await notes.waitFor({ state: "visible" });
  assert.match(await notes.innerText(), /（你仍可手动发送）.*隐私内容：只在你和 Duomu 的对话里使用/);
  await setLang(page, "en");
  assert.match(await notes.innerText(), /you can still send manually.*Private: only used in your chat with Duomu/);
});

const confirmBox = "#wb-confirm[open]";
const WORDING = {
  "zh-CN": ["把内容发给 Duomu？", "把内容发给 Duomu", "取消"],
  "en-US": ["Send this to Duomu?", "Send this to Duomu", "Cancel"],
};
const wording = async (page) => [await page.locator("#wb-confirm h3").innerText(),
  ...(await page.locator("#wb-confirm .sheet-foot button").allInnerTexts()).reverse()];
const asked = (page) => page.evaluate(() => window.asked);

async function openExtension(t, shape) {
  const page = await openModule(t, shape, EXTENSION);
  await page.locator("[data-wb-assist]").click();
  await page.locator(`${questions}:enabled`).first().waitFor();
  return page;
}

for (const locale of ["zh-CN", "en-US"]) {
  for (const shape of [{ width: 360, height: 800, mobile: true }, { width: 1440, height: 900 }]) {
    test(`${shape.width}px ${locale}: an extension's summary is shown before it is sent`, async (t) => {
      const page = await openExtension(t, { ...shape, locale });
      const button = page.locator(questions).nth(1), question = await button.innerText();
      const preview = await page.locator("#wb-assistant-preview").innerText();
      await page.locator("#wb-assistant-question").fill("draft");
      await button.click();
      await page.locator(confirmBox).waitFor();
      assert.deepEqual(await wording(page), WORDING[locale]);
      assert.equal(await page.locator("#wb-confirm-detail").innerText(), preview);

      await page.locator('#wb-confirm [value="cancel"]').click();
      await page.locator(confirmBox).waitFor({ state: "detached" });
      await page.waitForFunction((text) => document.activeElement.textContent === text, question);
      assert.deepEqual(await asked(page), []);
      assert.equal(await page.locator("#wb-assistant").isVisible(), true);
      assert.equal(await page.locator("#wb-assistant-question").inputValue(), "draft");

      await button.click();
      await page.locator('#wb-confirm [value="ok"]').dblclick();
      await page.locator("#wb-assistant-turns .msg.user").waitFor();
      const sent = await asked(page);
      assert.deepEqual(sent.map((ask) => [ask.module, ask.question, ask.summary]), [[EXTENSION, question, preview]]);
      assert.equal(await page.locator("#wb-assistant-question").inputValue(), "draft");
    });
  }
}

test("a typed question about an extension goes out without the confirmation", async (t) => {
  const page = await openExtension(t, { width: 360, height: 800, mobile: true });
  await page.locator("#wb-assistant-question").fill("打字的问题");
  await page.locator("#wb-assistant-send").click();
  await page.locator("#wb-assistant-turns .msg.user").waitFor();
  assert.equal(await page.locator(confirmBox).count(), 0);
  assert.deepEqual((await asked(page)).map((ask) => ask.question), ["打字的问题"]);
});

test("the confirmation follows the language and a refresh, and still sends the summary it lists once", async (t) => {
  const page = await openExtension(t, { width: 1440, height: 900 });
  await page.locator(questions).nth(1).dblclick();
  await page.locator(confirmBox).waitFor();
  const listed = await page.locator("#wb-confirm-detail").innerText();
  await setLang(page, "en");
  assert.deepEqual(await wording(page), WORDING["en-US"]);
  // New data arrives and the module is renamed while the question is open.
  await page.evaluate(async (id) => {
    const real = window.fetch;
    window.fetch = (input, init) => String(input?.url ?? input).includes("/wb/read/")
      ? Promise.resolve(new Response(JSON.stringify({ summary: "newer", text: "newer", read_at: new Date().toISOString() }), { headers: { "Content-Type": "application/json" } }))
      : real(input, init);
    const { groups, modules } = await (await fetch("/api/wb")).json();
    modules.find((m) => m.id === id).title = "Renamed";
    await fetch("/api/wb", { method: "POST", body: JSON.stringify({ groups, modules }) });
  }, EXTENSION);
  await setLang(page, "zh");
  await page.waitForFunction(() => document.querySelector("#wb-assistant-source").textContent === "Renamed");
  assert.deepEqual(await wording(page), WORDING["zh-CN"]);
  assert.equal(await page.locator("#wb-confirm-detail").innerText(), listed);
  await page.keyboard.press("Escape");
  await page.locator(confirmBox).waitFor({ state: "detached" });
  await page.waitForFunction((selector) => document.activeElement === document.querySelectorAll(selector)[1], questions);
  assert.deepEqual(await asked(page), []);
  await page.locator(questions).nth(1).click();
  await page.locator('#wb-confirm [value="ok"]').click();
  await page.locator("#wb-assistant-turns .msg.user").waitFor();
  assert.deepEqual((await asked(page)).map((ask) => ask.summary), [listed]);
});

test("leaving the module, or folding the screen, closes the confirmation and sends nothing", async (t) => {
  const page = await openExtension(t, { width: 1440, height: 900 });
  await page.locator(questions).first().click();
  await page.locator(confirmBox).waitFor();
  await page.setViewportSize({ width: 390, height: 844 });
  await page.locator(confirmBox).waitFor({ state: "detached" });
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.locator(questions).first().click();
  await page.locator(confirmBox).waitFor();
  await page.evaluate(() => { location.hash = "#/wb/books"; });
  await page.locator(confirmBox).waitFor({ state: "detached" });
  await page.waitForFunction(() => /灵感速记/.test(document.querySelector("#wb-assistant-source").textContent));
  await page.locator(`${questions}:enabled`).first().waitFor();
  assert.deepEqual(await asked(page), []);
  await page.locator(questions).nth(1).click();
  await page.locator("#wb-assistant-turns .msg.user").waitFor();
  assert.deepEqual((await asked(page)).map((ask) => ask.module), ["books"]);
});
