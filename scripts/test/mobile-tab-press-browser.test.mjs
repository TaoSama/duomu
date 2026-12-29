// A finger that only comes down on a tab button changes nothing: the page it
// belongs to is drawn, shown and refreshed when the tab opens, not before.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { launchChromium, openMobile5TabDemo } from "./mobile-5tab-browser-harness.mjs";

const engines = { Chromium: launchChromium };
if (process.env.COLLIE_TEST_WEBKIT) {
  engines.WebKit = () => createRequire(import.meta.url)(process.env.COLLIE_TEST_PLAYWRIGHT).webkit.launch({ executablePath: process.env.COLLIE_TEST_WEBKIT });
}
const CLOCK_MS = 10_000;

for (const [name, launch] of Object.entries(engines)) {
  let browser;
  before(async () => { browser = await launch(); });
  after(async () => { await browser?.close(); });

  // A demo page with every tab parked, a clock to run by hand, a list of the
  // requests made, and a tasks file the test can change.
  async function open(t) {
    const { context, page } = await openMobile5TabDemo(browser, t);
    await context.addInitScript((clock) => {
      const every = window.setInterval;
      window.__clocks = [];
      window.setInterval = (fn, ms, ...args) => { if (ms === clock) window.__clocks.push(fn); return every(fn, ms, ...args); };
    }, CLOCK_MS);
    await page.reload();
    await page.waitForFunction(() => window.__testEventsES?.readyState === 1 && document.querySelectorAll("[data-parked]").length >= 4);
    await page.evaluate(() => {
      const real = window.fetch;
      window.__calls = [];
      window.fetch = async (input, init) => {
        const url = new URL(String(input?.url || input), location.href);
        window.__calls.push(url.pathname + url.search);
        if (!window.__tasks || url.pathname !== "/api/super/memory" || url.searchParams.get("area") !== "tasks") return real(input, init);
        return new Response(JSON.stringify(window.__tasks), { headers: { "Content-Type": "application/json" } });
      };
      // One finger on a tab button, in both engines.
      window.__finger = (type, tab, up = 0) => {
        const target = document.querySelector(`[data-mob-tab="${tab}"]`), box = target.getBoundingClientRect();
        const at = { identifier: 1, target, clientX: box.x + box.width / 2, clientY: box.y + box.height / 2 - up }, e = new Event(type, { bubbles: true, cancelable: true });
        Object.defineProperty(e, "touches", { value: type === "touchend" ? [] : [at] });
        Object.defineProperty(e, "changedTouches", { value: [at] });
        target.dispatchEvent(e);
      };
    });
    return page;
  }
  const tap = async (page, tab) => { await page.locator(`[data-mob-tab="${tab}"]`).tap(); await page.waitForTimeout(400); };
  const tick = (page) => page.evaluate(() => { for (const fn of window.__clocks) fn(); });
  const busy = (page) => page.evaluate(() => { const touch = () => dispatchEvent(new Event("scroll")); touch(); setInterval(touch, 100); });
  async function pressAndSlideOff(page, tab) {
    await page.evaluate((id) => window.__finger("touchstart", id), tab);
    await page.waitForTimeout(80);
    await page.evaluate((id) => { for (const up of [30, 80, 120]) window.__finger("touchmove", id, up); window.__finger("touchend", id, 120); }, tab);
    await page.waitForTimeout(200);
  }
  const chatState = (page) => page.evaluate(() => {
    const button = document.querySelector("#task-btn"), panel = document.querySelector("#task-panel");
    return { hash: location.hash, on: button.classList.contains("on"), expanded: button.getAttribute("aria-expanded"), hidden: panel.hidden, style: document.querySelector("#v-duomu").getAttribute("style") || "" };
  });

  test(`${name}: pressing Tasks and sliding off leaves the chat's own Tasks button working`, async (t) => {
    const page = await open(t);
    await busy(page); // no quiet moment to redraw the parked page in
    const before = await chatState(page);
    assert.deepEqual([before.on, before.expanded, before.hidden], [false, "false", true]);
    await tick(page);
    await pressAndSlideOff(page, "tasks");
    assert.deepEqual(await chatState(page), before);
    await page.locator("#task-btn").tap();
    await page.waitForTimeout(300);
    assert.equal(await page.locator("#v-duomu #task-panel").isVisible(), true, "the first tap opens the popover");
  });

  test(`${name}: pressing More and sliding off sends no request`, async (t) => {
    const page = await open(t);
    await busy(page);
    // The parked page is out of date, and the timers it counts are to be read again.
    await page.evaluate(() => {
      globalThis.DuomuI18n.setLang("en");
      for (const version of ["t1", "t2"]) window.__testEventsES.emit("timers-version", version);
    });
    await page.waitForTimeout(300);
    await page.evaluate(() => { window.__calls = []; });
    await pressAndSlideOff(page, "more");
    const calls = await page.evaluate(() => window.__calls);
    assert.deepEqual(calls.filter((call) => /timers|\/api\/ext\b/.test(call)), []);
    assert.equal(await page.evaluate(() => location.hash), "#/collie");
  });

  test(`${name}: a task's status that changed while parked is current in the first frame after a press`, async (t) => {
    const page = await open(t);
    await page.evaluate(async () => {
      const [state, sup] = await Promise.all(["/api/state", "/api/super"].map(async (url) => (await fetch(url)).json()));
      const worker = sup.workers.find((w) => !w.ended && state.agents.some((a) => a.name === w.name && (!w.pane_id || a.pane_id === w.pane_id)));
      const file = "tasks/sample.md", followup = { [file]: { status: "review", created_at: new Date().toISOString(), version: 1, worker: worker.name, worker_created: worker.created_at } };
      window.__tasks = { files: [{ name: file, text: `# sample · Sample task\n- 10:00 ${worker.name}`, projects: [] }], followup, followup_deliveries: {}, timezone: "UTC" };
      window.__setStatus = (status) => window.__testEventsES.emit("state", { ...state, agents: state.agents.map((a) => a.name === worker.name ? { ...a, status } : a) });
      window.__setStatus("working");
      for (const version of ["v1", "v2"]) window.__testEventsES.emit("tasks-version", version);
    });
    await tap(page, "tasks");
    await page.locator("#tp-tab-active").tap();
    const row = page.locator('#task-panel [data-task="tasks/sample.md"]');
    await row.waitFor();
    await tap(page, "chat");
    await page.waitForTimeout(1500);
    await busy(page);
    const old = await row.evaluate((el) => el.outerHTML);
    await page.evaluate(() => window.__setStatus("blocked"));
    await page.waitForTimeout(300);
    assert.equal(await row.evaluate((el) => el.outerHTML), old, "not redrawn before the press");
    const shown = await page.evaluate(() => new Promise((done) => {
      const html = () => document.querySelector('#task-panel [data-task="tasks/sample.md"]').outerHTML;
      window.__finger("touchstart", "tasks");
      setTimeout(() => {
        addEventListener("hashchange", () => requestAnimationFrame(() => {
          const first = html();
          setTimeout(() => done({ first, later: html() }), 600);
        }), { once: true });
        window.__finger("touchend", "tasks");
      }, 60);
    }));
    assert.notEqual(shown.first, old);
    assert.equal(shown.first, shown.later);
  });

  test(`${name}: the third return to the chat does not restyle all of it`, async (t) => {
    const page = await open(t);
    const style = (await chatState(page)).style, counts = [];
    for (let round = 1; round <= 3; round++) {
      await tap(page, "today");
      if (round === 3) await tick(page);
      await tap(page, "tasks");
      if (name === "Chromium") await browser.startTracing(page, { categories: ["devtools.timeline", "disabled-by-default-devtools.timeline"] });
      await tap(page, "chat");
      if (name !== "Chromium") continue;
      const { traceEvents } = JSON.parse(await browser.stopTracing());
      counts.push(Math.max(0, ...traceEvents.filter((e) => e.name === "UpdateLayoutTree").map((e) => e.args.elementCount || 0)));
    }
    // What is set on the view itself, every message inherits.
    assert.equal((await chatState(page)).style, style);
    const all = await page.evaluate(() => document.querySelectorAll("#v-duomu *").length);
    t.diagnostic(`restyled per return: ${counts} of ${all}`);
    if (counts.length) assert.ok(counts[2] < all / 2, `restyled per return: ${counts} of ${all}`);
  });

  test(`${name}: the first opening of a chat drawn ahead of time does not have to size its input`, async (t) => {
    const { page } = await openMobile5TabDemo(browser, t, {}, "#/more");
    await page.waitForFunction(() => document.querySelectorAll("[data-parked]").length >= 4);
    await page.waitForTimeout(2500);
    const lift = () => page.evaluate(() => document.querySelector("#super-composer").style.getPropertyValue("--pending-list-lift"));
    const before = await lift();
    await tap(page, "chat");
    assert.notEqual(await lift(), "0px", "the demo has something pending above the input");
    assert.equal(before, await lift());
  });
}
