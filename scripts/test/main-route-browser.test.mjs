// The main chat opens at #/duomu; links under its old name, #/collie, keep
// working for good without leaving a trace in the address bar or the history.
import assert from "node:assert/strict";
import { after, before, describe, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";
import { launchChromium } from "./mobile-5tab-browser-harness.mjs";

// Secure, so the page listens to its service worker; served from the demo build.
const ORIGIN = "http://127.0.0.1:9";
const VIEWS = { desktop: { width: 1280, height: 900 }, phone: { width: 390, height: 844 } };
let browser;
before(async () => { browser = await launchChromium(); });
after(async () => { await browser?.close(); });

async function open(t, name, hash) {
  const phone = name === "phone";
  const context = await browser.newContext({ viewport: VIEWS[name], isMobile: phone, hasTouch: phone, locale: "zh-CN", serviceWorkers: "block", reducedMotion: "reduce" });
  t.after(() => context.close());
  let delayedScripts = 0;
  await installDemoRoute(context, ORIGIN, { separateScripts: true });
  // Scripts arrive late, so an address renamed too late is seen.
  await context.route(/\.js$/, async (route) => { delayedScripts++; await new Promise((done) => setTimeout(done, 150)); await route.fallback(); });
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", (err) => errors.push(err.message));
  // What the address bar says whenever something could be on screen.
  await page.addInitScript(() => {
    window.__seen = new Set();
    const look = () => { if (document.querySelector("#app")) window.__seen.add(location.hash); requestAnimationFrame(look); };
    requestAnimationFrame(look);
  });
  await page.goto(`${ORIGIN}/${hash}`);
  await page.waitForFunction(() => !document.querySelector("#app").hidden);
  assert.ok(delayedScripts > 0, "separate scripts must be delayed");
  await settle(page, hash);
  t.after(() => assert.deepEqual(errors, []));
  return page;
}
async function settle(page, targetHash = "") {
  const canonical = targetHash.replace(/^#\/collie(?=\?|$)/, "#/duomu");
  const isDelivery = canonical.includes("?delivery=");
  const isKnownDelivery = canonical.includes("e2e-linux");
  const isMissingDelivery = isDelivery && !isKnownDelivery;
  const isChat = canonical ? canonical.startsWith("#/duomu") : undefined;
  const entryId = canonical.match(/\?entry=(e\d+)/)?.[1] || "";
  await page.waitForFunction(({ targetHash, canonical, isChat, isKnownDelivery, isMissingDelivery, entryId }) => {
    if (document.querySelector("#app")?.hidden) return false;
    if (typeof history.state?.duomuIdx !== "number") return false;
    if (isMissingDelivery) {
      if (location.hash.includes("?delivery=")) return false;
    } else if (canonical && location.hash !== canonical && location.hash !== targetHash) {
      return false;
    }
    const chatOpen = !document.querySelector("#v-duomu")?.hidden;
    if (isChat === true) {
      if (!chatOpen) return false;
      const thread = document.querySelector("#super-thread");
      if (!thread || !thread.querySelector(".say, .mine")) return false;
      if (entryId === "e62" && !thread.querySelector(`[data-id="${entryId}"]`)) return false;
    } else if (isChat === false) {
      if (chatOpen) return false;
      if (canonical === "#/auto/timers" && document.querySelector("#v-auto")?.hidden) return false;
    }
    const sheet = document.querySelector("#task-delivery");
    if (isKnownDelivery) {
      if (!sheet?.open) return false;
      const body = sheet.querySelector(".task-delivery-body");
      if (!body || !body.children.length) return false;
      if (body.querySelector('[role="status"]') || body.textContent.includes("正在读取交付")) return false;
    } else if (sheet?.open) {
      const body = sheet.querySelector(".task-delivery-body");
      if (body?.querySelector('[role="status"]') || body?.textContent?.includes("正在读取交付")) return false;
    }
    return true;
  }, { targetHash, canonical, isChat, isKnownDelivery, isMissingDelivery, entryId });
}
const at = (page) => page.evaluate(() => ({
  hash: location.hash, length: history.length, idx: history.state?.duomuIdx, chat: !document.querySelector("#v-duomu").hidden,
  delivery: document.querySelector("#task-delivery")?.open ? document.querySelector("#task-delivery").innerText.slice(0, 80) : "",
}));
const go = async (page, hash) => { await page.evaluate((h) => { location.hash = h; }, hash); await settle(page, hash); };
const stepHistory = async (page, dir, expectedHash) => {
  const prevIdx = await page.evaluate(() => history.state?.duomuIdx);
  await page.evaluate((d) => { if (d < 0) history.back(); else history.forward(); }, dir);
  await page.waitForFunction((p) => typeof history.state?.duomuIdx === "number" && history.state.duomuIdx !== p, prevIdx);
  await settle(page, expectedHash);
};
const back = (page, expectedHash = "") => stepHistory(page, -1, expectedHash);

for (const view of Object.keys(VIEWS)) describe(view, () => {
  test("opening an old address equals opening the new one, and a refresh keeps it", async (t) => {
    // On a phone the delivery is a sheet with its own step back. Renaming does not depend on the screen.
    for (const rest of [...view === "phone" ? [] : ["", "?entry=e62", "?entry=e999999", "?delivery=tasks%2Fmissing.md"], "?delivery=tasks%2Fe2e-linux.md"]) {
      const fresh = await open(t, view, "#/duomu" + rest), old = await open(t, view, "#/collie" + rest);
      assert.deepEqual(await at(old), await at(fresh), rest);
      assert.equal((await at(old)).chat, true, rest);
      if (rest.includes("e2e-linux")) assert.ok((await at(old)).delivery, "the delivery opens");
      if (rest.startsWith("?entry")) assert.equal((await at(old)).hash, "#/duomu" + rest);
      assert.ok((await old.evaluate(() => [...window.__seen])).every((h) => !h.includes("collie")), "the old name shows");
      const before = await at(old);
      await old.reload();
      await old.waitForFunction(() => !document.querySelector("#app").hidden);
      await settle(old, "#/duomu" + rest);
      assert.deepEqual(await at(old), before, "refresh " + rest);
    }
  });

  if (view === "phone") return;

  test("an old link followed inside the page adds one step, and Back returns", async (t) => {
    for (const rest of ["", "?entry=e62"]) {
      const page = await open(t, view, "#/duomu");
      await go(page, "#/auto/timers");
      const from = await at(page);
      await go(page, "#/collie" + rest);
      const to = await at(page);
      assert.deepEqual([to.hash, to.length, to.idx, to.chat], ["#/duomu" + rest, from.length + 1, from.idx + 1, true]);
      await back(page, "#/auto/timers");
      assert.deepEqual([(await at(page)).hash, (await at(page)).chat], ["#/auto/timers", false]);
      await stepHistory(page, 1, "#/duomu" + rest);
      assert.equal((await at(page)).hash, "#/duomu" + rest);
    }
  });

  test("an old link to the address already open leaves Back alone", async (t) => {
    for (const rest of ["", "?entry=e62"]) {
      const page = await open(t, view, "#/duomu");
      await go(page, "#/auto/timers");
      await go(page, "#/duomu" + rest);
      const here = await at(page);
      await go(page, "#/collie" + rest);
      assert.deepEqual([(await at(page)).hash, (await at(page)).idx], [here.hash, here.idx]);
      await go(page, "#/collie" + rest); // again, over the dropped forward entry
      assert.equal((await at(page)).idx, here.idx);
      await back(page, "#/auto/timers");
      assert.equal((await at(page)).hash, "#/auto/timers");
    }
  });

  test("a notification sent under the old name opens the message", async (t) => {
    const page = await open(t, view, "#/auto/timers");
    const from = await at(page);
    const click = () => page.evaluate((url) => navigator.serviceWorker.dispatchEvent(new MessageEvent("message", { data: { type: "open", url } })), `${ORIGIN}/#/collie?entry=e62`);
    for (let i = 0; i < 2; i++) { // the second click is for what is already open
      await click();
      await settle(page, "#/duomu?entry=e62");
      const to = await at(page);
      assert.deepEqual([to.hash, to.length, to.chat], ["#/duomu?entry=e62", from.length + 1, true]);
    }
    await back(page, "#/auto/timers");
    assert.equal((await at(page)).hash, "#/auto/timers");
  });

  test("links on the page, including those an older hub or a message brings, open and copy as the new address", async (t) => {
    const page = await open(t, view, "#/auto/timers");
    assert.equal(await page.locator('a[href*="#/collie"]').count(), 0);
    await page.evaluate((origin) => {
      document.body.insertAdjacentHTML("beforeend", `<div style="position:fixed;inset:0 0 auto;z-index:99999">
        <a id="t-rel" href="#/collie?entry=e62">rel</a> <a id="t-abs" href="${origin}/#/collie?entry=e62">abs</a></div>`);
    }, ORIGIN);
    for (const id of ["#t-rel", "#t-abs"]) {
      await page.locator(id).click({ button: "right" });
      assert.equal(await page.locator(id).evaluate((a) => a.href), `${ORIGIN}/#/duomu?entry=e62`);
    }
    await page.locator("#t-rel").click();
    await settle(page, "#/duomu?entry=e62");
    assert.equal((await at(page)).hash, "#/duomu?entry=e62");
    assert.equal(await page.locator('a[href*="#/collie"]').count(), 0);
  });
});
