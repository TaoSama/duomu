// Answering from the workbench answers the chat's own card: the pending list
// the hub sends to every device loses the item, and handing over keeps it.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);
const DEMO = "http://collie-test.local/";
const SIZES = [["zh", 1440, 900], ["en", 712, 790], ["zh", 390, 844], ["en", 390, 844]];

let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await require(playwright).chromium.launch(options);
});
after(async () => { await browser?.close(); });

async function open(t, lang, width, height, query = "") {
  const context = await browser.newContext({
    viewport: { width, height }, hasTouch: width < 760, isMobile: width < 600,
    serviceWorkers: "block", reducedMotion: "reduce",
  });
  t.after(() => context.close());
  const errors = [];
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context);
  await context.addInitScript((lg) => localStorage.setItem("duomu.lang", JSON.stringify(lg)), lang);
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  page.on("pageerror", (err) => errors.push(err.message));
  await page.goto(`${DEMO}${query}#/wb`, { waitUntil: "networkidle" });
  await page.waitForSelector("#wb-today-attention");
  t.after(() => assert.deepEqual(errors, [], "unexpected page errors"));
  return page;
}

const pending = (page) => page.evaluate(async () => (await (await fetch("/api/super")).json()).pending);
const show = async (page, id) => {
  await page.evaluate((item) => { location.hash = `#/wb/_/item/${item}`; }, id);
  await page.waitForSelector('.wb-triage [data-wb-triage-action="snooze"]');
};
const names = (page) => page.$$eval("[data-wb-triage-action]", (nodes) => nodes.map((n) => n.dataset.wbTriageAction));
const home = (page) => page.waitForFunction(() => location.hash === "#/wb");

for (const [lang, width, height] of SIZES) {
  test(`workbench answers settle the shared decision (${width}px ${lang})`, async (t) => {
    const page = await open(t, lang, width, height);
    const before = await pending(page);
    const choice = before.find((item) => item.options?.length && !item.require_choice);
    assert.ok(choice, "demo has a question with options");

    // Handing over is a message: the question stays and says it was handed over.
    await show(page, choice.id);
    assert.ok(!(await names(page)).includes("done"));
    await page.click('[data-wb-triage-action="delegate"]');
    await page.click("#ask-ok");
    await home(page);
    assert.ok((await pending(page)).some((item) => item.id === choice.id), "still open after handing over");
    await show(page, choice.id);
    const handed = lang === "en" ? "Handed off to Duomu" : "已交给 Duomu";
    await page.waitForFunction((text) => document.querySelector(".wb-triage-source")?.textContent.includes(text), handed);

    const fit = await page.evaluate(() => ({
      doc: document.documentElement.scrollWidth - innerWidth,
      cut: [...document.querySelectorAll(".wb-triage-options .btn, .wb-triage-actions .btn")].filter((n) => n.scrollWidth > n.clientWidth + 1).length,
    }));
    assert.ok(fit.doc <= 1 && fit.cut === 0, JSON.stringify(fit));

    // Switching language redraws the buttons in place.
    await page.evaluate((next) => window.DuomuI18n.setLang(next), lang === "en" ? "zh" : "en");
    await page.waitForFunction((text) => document.querySelector('[data-wb-triage-action="ignore"]')?.textContent === text, lang === "en" ? "忽略" : "Dismiss");

    const pick = page.locator('[data-wb-triage-action="pick"]').first();
    const text = await pick.getAttribute("data-wb-choice");
    assert.equal(text, choice.options[0]);
    await pick.click();
    await home(page);
    await page.waitForFunction(async (id) => !(await (await fetch("/api/super")).json()).pending.some((item) => item.id === id), choice.id);
    const answer = await page.evaluate(async (id) => (await (await fetch("/api/super")).json()).entries.find((entry) => entry.re?.entry === id), choice.id);
    assert.equal(answer.text, text);

    const report = before.find((item) => item.check && !item.options?.length);
    if (report) {
      await show(page, report.id);
      assert.ok(!(await names(page)).includes("ignore"));
      await page.click('[data-wb-triage-action="ack"]');
      await home(page);
      assert.ok(!(await pending(page)).some((item) => item.id === report.id));
    }
    assert.equal(await page.evaluate(() => localStorage.getItem("duomu.wbReview")), null, "no per-browser answer is kept");
  });
}

for (const [lang, width, height] of [["zh", 1440, 900], ["en", 390, 844]]) {
  test(`a terminal dialog shows what it will run before offering an answer (${width}px ${lang})`, async (t) => {
    const page = await open(t, lang, width, height, "?worker-dialog");
    await show(page, "e190");
    const card = page.locator(".wb-triage .ask");
    await card.waitFor();
    assert.match(await card.innerText(), /go test \.\/internal\/orders\/\.\.\./, "the command itself");
    assert.equal(await page.locator('[data-wb-triage-action="pick"]').count(), 0, "no answer apart from the card");
    const fit = await page.evaluate(() => {
      const ctx = document.querySelector(".wb-triage .ask .ctx");
      return { cut: ctx.scrollHeight - ctx.clientHeight, doc: document.documentElement.scrollWidth - innerWidth };
    });
    assert.ok(fit.cut <= 1 && fit.doc <= 1, JSON.stringify(fit));

    const sent = page.evaluate(() => new Promise((done) => {
      const real = window.fetch;
      window.fetch = (input, init) => {
        if (String(input?.url || input).includes("/api/super/decide")) done(JSON.parse(init.body));
        return real(input, init);
      };
    }));
    await card.locator(".choice").first().click();
    const body = await sent;
    assert.deepEqual([body.pane, body.choice, Boolean(body.sig)], ["w3:p1", "允许", true], "bound to the dialog on screen");
    await card.waitFor({ state: "detached" });
  });
}

test("a dialog that cannot be read offers no answer, only its session", async (t) => {
  const page = await open(t, "zh", 390, 844, "?worker-dialog=gone");
  await show(page, "e190");
  await page.waitForFunction(() => document.querySelector(".wb-triage-dialog-note")?.textContent === "这里读不到要确认的内容");
  assert.equal(await page.locator('.wb-triage .choice, [data-wb-triage-action="pick"]').count(), 0);
  assert.equal(await page.locator(".wb-triage-actions .btn.primary").innerText(), "去会话里看");
});

const choices = (page) => page.locator(".wb-triage .ask .choice");
// Rewrites what the hub answers when asked for the dialog: a value, or a function of the real one.
const answerAsk = (page, how) => page.evaluate((mode) => {
  window.__ask = mode;
  if (window.__askPatched) return;
  window.__askPatched = true;
  const real = window.fetch;
  window.fetch = async (input, init) => {
    if (!/\/panes\/[^/]+\/ask/.test(String(input?.url || input)) || window.__ask === "real") return real(input, init);
    if (window.__ask === "offline") throw new TypeError("network down");
    if (window.__ask === "gone") return new Response(JSON.stringify({ asking: false }), { headers: { "content-type": "application/json" } });
    const body = await (await real(input, init)).json();
    body.approval.truncated = true;
    return new Response(JSON.stringify(body), { headers: { "content-type": "application/json" } });
  };
}, how);

for (const how of ["offline", "gone"]) {
  test(`choices close at the first read that finds no dialog, and come back with it (${how})`, async (t) => {
    const page = await open(t, "zh", 390, 844, "?worker-dialog");
    await show(page, "e190");
    await choices(page).first().waitFor();
    await answerAsk(page, how);
    await page.waitForFunction(() => !document.querySelector(".wb-triage .ask .choice"));
    assert.match(await page.locator(".wb-triage .ask").innerText(), /go test/, "what it asked stays readable");
    await answerAsk(page, "real");
    await choices(page).first().waitFor();
  });
}

test("a dialog cut short is only answered in its session", async (t) => {
  const page = await open(t, "en", 390, 844, "?worker-dialog");
  await answerAsk(page, "cut");
  await show(page, "e190");
  const link = page.locator(".wb-triage .ask-keys a");
  await link.waitFor();
  assert.equal(await link.getAttribute("href"), "#/p/w3%3Ap1");
  assert.equal(await choices(page).count(), 0);
  assert.equal(await page.locator(".wb-triage .ask-keys button").count(), 0);
  await page.evaluate(() => window.DuomuI18n.setLang("zh"));
  await page.waitForFunction(() => document.querySelector(".wb-triage .ask-keys")?.textContent.includes("内容没有显示完整"));
  await page.evaluate(() => { location.hash = "#/collie"; });
  await page.waitForSelector("#super-thread .ask");
  assert.equal(await page.locator("#super-thread .ask .choice").count(), 0, "nor from the chat");
});

test("an unconfirmed answer says so and can only be sent again as it was", async (t) => {
  const page = await open(t, "zh", 390, 844);
  const item = (await pending(page)).find((p) => p.options?.length && !p.require_choice);
  await show(page, item.id);
  await page.evaluate(() => {
    const real = window.fetch;
    window.__says = [];
    window.__down = true;
    window.fetch = async (input, init) => {
      if (String(input?.url || input).includes("/api/super/say")) {
        window.__says.push(JSON.parse(init.body));
        if (window.__down) throw new TypeError("network down");
      }
      return real(input, init);
    };
  });
  await page.locator('[data-wb-triage-action="pick"]').first().click();
  const retry = page.locator('[data-wb-triage-action="resend"]');
  await retry.waitFor();
  assert.match(await page.locator(".wb-triage").innerText(), new RegExp(`已选「${item.options[0]}」，没有收到 Hub 的确认`));
  assert.deepEqual(await names(page), ["resend"], "nothing else can answer it meanwhile");
  await page.evaluate(() => { window.__down = false; });
  await retry.click();
  await home(page);
  const says = await page.evaluate(() => window.__says);
  assert.equal(says.length, 2);
  assert.equal(says[0].client_id, says[1].client_id, "the hub can tell it is the same answer");
});

test("wrapped options do not share their touch area", async (t) => {
  const page = await open(t, "zh", 390, 844);
  const item = (await pending(page)).find((p) => p.options?.length);
  await show(page, item.id);
  const wrong = await page.evaluate(() => {
    const list = document.querySelector(".wb-triage-options");
    const again = list.firstElementChild.cloneNode(true);
    list.style.width = "1px"; // every option on its own line
    list.append(again);
    const [a, b] = [...list.querySelectorAll(".btn")].slice(-2);
    a.scrollIntoView({ block: "center" });
    const top = a.getBoundingClientRect(), below = b.getBoundingClientRect(), x = top.left + top.width / 2;
    const at = (y) => document.elementFromPoint(x, y)?.closest("button");
    return [at(top.bottom + 2.5) !== a && "just under the first", at(below.top - 2.5) !== b && "just above the second"].filter(Boolean);
  });
  assert.deepEqual(wrong, []);
});
