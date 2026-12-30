// Two browsers on one hub: putting a decision off in one hides it in the other,
// and it comes back in both. Only the hub's record decides.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);
const DEMO = "http://collie-test.local/";
const HOUR = 3_600_000;
const SIZES = [["zh", 1440, 900], ["en", 712, 790], ["en", 390, 844], ["zh", 360, 780]];

let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await require(playwright).chromium.launch(options);
});
after(async () => { await browser?.close(); });

// One store behind every page opened on it, pushed to all of them on a change.
// Its clock decides what is due, as the hub's does.
function sharedHub() {
  const pages = [], until = new Map(), revs = new Map();
  let rev = 10;
  const put = (id, at) => { until.set(id, at); rev += 1; revs.set(id, rev); };
  const hub = {
    until, failing: false, ahead: 0, saves: [],
    view: () => ({ rev, items: Object.fromEntries([...until].map(([id, at]) => [id, { until: at, rev: revs.get(id), due: at > 0 && at <= Date.now() + hub.ahead }])) }),
    push: () => Promise.all(pages.map((page) => page.evaluate((view) => window.demoWbSnoozes(view), hub.view()))),
    async set(id, at) { put(id, at); await hub.push(); },
    async tick(ahead) { hub.ahead = ahead; rev += 1; await hub.push(); },
    async save(body) {
      hub.saves.push(body);
      if (hub.failing) return { status: 503, data: { error: "没有保存成功，请稍后重试", code: "snooze_save" } };
      if (body.undoes && body.undoes !== revs.get(body.id)) {
        return { status: 409, data: { error: "稍后的时间已在别处改过，没有撤销", code: "snooze_changed", wb_snoozes: hub.view() } };
      }
      const replaced = until.get(body.id) || 0;
      if (!(body.migrate && until.has(body.id))) {
        put(body.id, body.cancel ? 0 : body.until || Date.now() + body.for_sec * 1000);
        setTimeout(() => hub.push().catch(() => {}), 0); // pages may have closed
      }
      return { status: 200, data: { ...hub.view(), replaced } };
    },
    async open(t, lang, width, height, marks, query = "") {
      const context = await browser.newContext({ viewport: { width, height }, hasTouch: width < 760, isMobile: width < 600,
        serviceWorkers: "block", reducedMotion: "reduce" });
      t.after(() => context.close());
      const errors = [];
      await context.route("**/*", (route) => route.abort());
      await installDemoRoute(context);
      await context.exposeFunction("hubSnooze", (body) => hub.save(body));
      await context.addInitScript(([lg, old]) => {
        localStorage.setItem("duomu.lang", JSON.stringify(lg));
        if (old) localStorage.setItem("duomu.wbReview", JSON.stringify(old));
        addEventListener("DOMContentLoaded", () => {
          const real = window.fetch;
          window.fetch = async (input, init) => {
            if (!String(input?.url || input).includes("/api/wb/snooze")) return real(input, init);
            const { status, data } = await window.hubSnooze(JSON.parse(init.body));
            return new Response(JSON.stringify(data), { status, headers: { "Content-Type": "application/json" } });
          };
        });
      }, [lang, marks]);
      const page = await context.newPage();
      page.setDefaultTimeout(8000);
      page.on("pageerror", (err) => errors.push(err.message));
      await page.goto(`${DEMO}${query}#/wb`, { waitUntil: "networkidle" });
      await page.waitForSelector("#wb-today-attention");
      await page.addStyleTag({ content: ".demo-badge { display: none !important; }" }); // it covers the toast on a phone
      pages.push(page);
      await hub.push();
      t.after(() => assert.deepEqual(errors, [], "unexpected page errors"));
      return page;
    },
  };
  return hub;
}

const row = (page, id) => page.locator(`#wb-today-attention [href="#/wb/_/item/${id}"]`);
const listed = (page, id) => row(page, id).first().waitFor({ state: "attached" });
const hidden = (page, id) => page.waitForFunction((href) => !document.querySelector(`#wb-today-attention [href="${href}"]`), `#/wb/_/item/${id}`);
const show = async (page, id) => {
  await page.evaluate((item) => { location.hash = `#/wb/_/item/${item}`; }, id);
  await page.waitForSelector('.wb-triage [data-wb-triage-action="snooze"]');
};
const back = (page) => page.evaluate(() => { location.hash = "#/wb"; });
const snooze = async (page, id, option = 0) => {
  await show(page, id);
  await page.click('[data-wb-triage-action="snooze"]');
  await page.locator("#wb-snooze [data-wb-snooze-at]").nth(option).click();
};
const firstItem = (page) => page.evaluate(async () => (await (await fetch("/api/super")).json()).pending.find((item) => item.options?.length).id);

for (const [lang, width, height] of SIZES) {
  test(`later applies to both browsers and comes back in both (${width}px ${lang})`, async (t) => {
    const hub = sharedHub();
    const here = await hub.open(t, lang, width, height), there = await hub.open(t, lang === "en" ? "zh" : "en", 1280, 800);
    const id = await firstItem(here);
    await Promise.all([listed(here, id), listed(there, id)]);

    const before = Date.now();
    await snooze(here, id);
    await here.waitForFunction(() => location.hash === "#/wb");
    await Promise.all([hidden(here, id), hidden(there, id)]);
    assert.ok(hub.until.get(id) >= before + HOUR && hub.until.get(id) <= Date.now() + HOUR);
    assert.equal(await here.evaluate(() => localStorage.getItem("duomu.wbReview")), null, "nothing is kept in the browser");

    // Undoing here brings it back there.
    await here.locator(".toast-act").click();
    await Promise.all([listed(here, id), listed(there, id)]);

    // The other browser's later choice is the one both keep, until it comes due.
    await hub.set(id, Date.now() + HOUR);
    await Promise.all([hidden(here, id), hidden(there, id)]);

    // The label is the same everywhere, so it no longer says it is local.
    await show(there, id);
    const label = lang === "en" ? "已稍后" : "Snoozed";
    await there.waitForFunction((text) => [...document.querySelectorAll(".wb-triage-source > span")].some((n) => n.textContent === text), label);
    await there.evaluate((next) => window.DuomuI18n.setLang(next), lang);
    await there.waitForFunction((text) => [...document.querySelectorAll(".wb-triage-source > span")].some((n) => n.textContent === text), lang === "en" ? "Snoozed" : "已稍后");
    await back(there);

    // The hub's clock says it is due, though its time is still ahead by both pages'.
    const at = hub.until.get(id);
    await hub.tick(2 * HOUR);
    await Promise.all([listed(here, id), listed(there, id)]);
    assert.equal(hub.until.get(id), at);
  });
}

test("an undo that another browser has overtaken says so and follows that change", async (t) => {
  const hub = sharedHub(), page = await hub.open(t, "en", 390, 844), id = await firstItem(page);
  await snooze(page, id);
  const undo = page.locator(".toast-act").first();
  await undo.waitFor();
  const at = hub.until.get(id);
  await hub.set(id, at); // the same time, picked elsewhere
  await undo.click();
  await page.getByText("Snooze was changed elsewhere, so it was not undone").waitFor();
  assert.equal(hub.until.get(id), at);
  await hidden(page, id);
});

test("a terminal dialog is put off in this browser only", async (t) => {
  const hub = sharedHub(), id = "e190";
  const [here, there] = await Promise.all([hub.open(t, "zh", 390, 844, null, "?worker-dialog"), hub.open(t, "en", 1280, 800, null, "?worker-dialog")]);
  const waiting = (page) => page.locator("[data-wb-today-count]").first().textContent();
  const counts = (page, n) => page.waitForFunction((want) => document.querySelector("[data-wb-today-count]")?.textContent === want, String(n));
  const all = Number(await waiting(here));
  await counts(there, all);
  await snooze(here, id);
  await counts(here, all - 1);
  await show(here, id);
  await here.waitForFunction(() => [...document.querySelectorAll(".wb-triage-source > span")].some((n) => n.textContent === "本机已稍后"));
  await hub.push();
  await counts(there, all);
  await show(there, id);
  await there.locator(".wb-triage .ask .choice").first().waitFor();
  assert.deepEqual(hub.saves, [], "nothing was sent to the hub");
  await here.reload({ waitUntil: "networkidle" });
  await counts(here, all - 1);
});

test("a dialog this browser has no room to remember stays put and says so", async (t) => {
  const page = await sharedHub().open(t, "en", 390, 844, null, "?worker-dialog");
  await page.evaluate(() => {
    const real = Storage.prototype.setItem;
    Storage.prototype.setItem = function (key, value) {
      if (key === "duomu.wbReview") throw new DOMException("full", "QuotaExceededError");
      return real.call(this, key, value);
    };
  });
  await snooze(page, "e190");
  await page.getByText("Not saved. Please try again later").waitFor();
  assert.match(await page.evaluate(() => location.hash), /item\/e190$/);
});

test("a save that fails keeps the item and says so", async (t) => {
  const hub = sharedHub(), page = await hub.open(t, "en", 390, 844), id = await firstItem(page);
  hub.failing = true;
  await snooze(page, id);
  await page.getByText("Not saved. Please try again later").waitFor();
  assert.match(await page.evaluate(() => location.hash), new RegExp(`/item/${id}$`));
  assert.equal(await page.locator('[data-wb-triage-action="snooze"]').isEnabled(), true);
  await back(page);
  await listed(page, id);
});

test("an old browser's snooze hides nothing the hub has cancelled or could not take", async (t) => {
  const hub = sharedHub(), other = await hub.open(t, "zh", 1280, 800), id = await firstItem(other);
  hub.failing = true;
  const mark = { [id]: { state: "snoozed", at: Date.now() + 2 * HOUR } };
  const page = await hub.open(t, "zh", 390, 844, mark);
  await listed(page, id); // the hub could not take it
  await hub.set(id, 0);
  await Promise.all([listed(page, id), listed(other, id)]);
});

test("an old browser's snooze moves to the hub and then hides everywhere", async (t) => {
  const hub = sharedHub(), other = await hub.open(t, "zh", 1280, 800), id = await firstItem(other), at = Date.now() + 2 * HOUR;
  const page = await hub.open(t, "zh", 390, 844, { [id]: { state: "snoozed", at } });
  await Promise.all([hidden(page, id), hidden(other, id)]);
  assert.equal(hub.until.get(id), at);
  await page.waitForFunction(() => localStorage.getItem("duomu.wbReview") === null);
});

// On a phone the closed sheet gives its history step back a moment later; going
// home must wait for that, however fast the hub answers.
test("a saved snooze always returns to Today on a phone", async (t) => {
  const hub = sharedHub(), page = await hub.open(t, "zh", 390, 844), id = await firstItem(page);
  await page.addStyleTag({ content: "#toasts, #toasts *, .toast { pointer-events: none !important; }" }); // the last round's toast covers the button
  await page.evaluate(() => {
    const real = window.fetch;
    window.fetch = async (input, init) => {
      if (!String(input?.url || input).includes("/api/wb/snooze")) return real(input, init);
      const { id: item, for_sec } = JSON.parse(init.body);
      if (window.answerAfter) await new Promise((done) => setTimeout(done, window.answerAfter));
      return new Response(JSON.stringify({ rev: Date.now(), items: { [item]: { until: Date.now() + for_sec * 1000 } } }), { headers: { "Content-Type": "application/json" } });
    };
  });
  for (const delay of [0, 2, 5, 12, 40]) {
    await page.evaluate((ms) => { window.answerAfter = ms; }, delay);
    await snooze(page, id);
    await page.waitForFunction((ms) => location.hash === "#/wb" && window.answerAfter === ms, delay, { timeout: 3000 })
      .catch(() => assert.fail(`still on the item when the hub answers after ${delay} ms`));
    await page.waitForTimeout(150);
    assert.equal(await page.evaluate(() => location.hash), "#/wb", `left Today again after ${delay} ms`);
  }
});

// The last ones stand in for phones whose font runs wider than this machine's: up
// to a point the bar stays on one line, and past that it wraps.
for (const [lang, width, spacing] of [["zh", 360], ["en", 360], ["zh", 390], ["en", 390], ["en", 360, "0.2px"], ["en", 360, "0.6px"]]) {
  test(`every action under an item shows its whole label (${width}px ${lang}${spacing ? `, ${spacing} wider font` : ""})`, async (t) => {
    const page = await sharedHub().open(t, lang, width, 844);
    if (spacing) await page.addStyleTag({ content: `.wb-triage-actions .btn { letter-spacing: ${spacing}; }` });
    await show(page, await firstItem(page));
    const bar = await page.evaluate(() => {
      const box = document.querySelector(".wb-triage-actions").getBoundingClientRect();
      const buttons = [...document.querySelectorAll(".wb-triage-actions .btn")].map((button) => {
        const range = document.createRange();
        range.selectNodeContents(button);
        const { left, right, top, bottom } = button.getBoundingClientRect(), text = range.getBoundingClientRect();
        const tap = getComputedStyle(button, "::after");
        return { label: button.textContent, left, right, top, font: getComputedStyle(button).fontSize, textWidth: text.width,
          room: Math.min(text.left - left, right - text.right), tap: bottom - top - parseFloat(tap.top) - parseFloat(tap.bottom) };
      });
      return { left: box.left, right: box.right, buttons };
    });
    const seen = JSON.stringify(bar);
    assert.equal(bar.buttons.length, 4, seen);
    bar.buttons.forEach((button, i) => {
      assert.ok(button.room >= 3, `${button.label} touches its edge: ${seen}`);
      assert.ok(button.tap >= 44, `${button.label} is too low to tap: ${seen}`);
      const before = bar.buttons[i - 1], sameRow = before?.top === button.top;
      assert.ok(button.left >= (sameRow ? before.right : bar.left) - 0.01, `${button.label} overlaps: ${seen}`);
      assert.ok(!before || sameRow || button.top >= before.top + 44, `${button.label} shares a tap area with the row above: ${seen}`);
      assert.ok(button.right <= bar.right, `${button.label} is cut off: ${seen}`);
    });
    assert.ok(bar.buttons[0].room >= 6, `the filled button is cramped: ${seen}`);
    if (spacing !== "0.6px") assert.equal(new Set(bar.buttons.map((button) => button.top)).size, 1, `more than one row: ${seen}`);
  });
}

test("snooze sheet fills the phone width edge-to-edge while staying compact on wider screens", async (t) => {
  for (const [width, height, mobile] of [[360, 780, true], [390, 844, true], [710, 800, false], [1440, 900, false]]) {
    const page = await sharedHub().open(t, "zh", width, height);
    await show(page, await firstItem(page));
    await page.click('[data-wb-triage-action="snooze"]');
    await page.locator("#wb-snooze[open] [data-wb-snooze-at]").first().waitFor();
    const box = await page.evaluate(() => {
      const r = document.querySelector("#wb-snooze").getBoundingClientRect();
      return { left: r.left, right: r.right, width: r.width, viewport: window.innerWidth };
    });
    const seen = `${width}x${height}: ${JSON.stringify(box)}`;
    if (mobile) {
      assert.ok(Math.abs(box.left) <= 0.5, `phone sheet should touch the left edge (${seen})`);
      assert.ok(Math.abs(box.right - box.viewport) <= 0.5, `phone sheet should touch the right edge (${seen})`);
    } else {
      assert.ok(Math.abs(box.width - 320) <= 1, `wider sheet should keep its compact width (${seen})`);
      assert.ok(Math.abs((box.left + box.right) / 2 - box.viewport / 2) <= 1, `wider sheet should stay centered (${seen})`);
    }
  }
});
