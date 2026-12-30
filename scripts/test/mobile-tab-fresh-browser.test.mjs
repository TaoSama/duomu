// A phone tab that comes back shows current data in its very first frame,
// whatever changed while it was parked, and also when the day did.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { launchChromium, openMobile5TabDemo } from "./mobile-5tab-browser-harness.mjs";

const engines = { Chromium: launchChromium };
if (process.env.COLLIE_TEST_WEBKIT) {
  engines.WebKit = () => createRequire(import.meta.url)(process.env.COLLIE_TEST_PLAYWRIGHT).webkit.launch({ executablePath: process.env.COLLIE_TEST_WEBKIT });
}
const PARTS = {
  today: "#v-wb .wb-agenda-reading, #v-wb .wb-today-item",
  inbox: "#inbox-rows .inbox-item:nth-child(-n+6)",
  tasks: "#task-panel #tp-content",
};

for (const [name, launch] of Object.entries(engines)) {
  let browser;
  before(async () => { browser = await launch(); });
  after(async () => { await browser?.close(); });

  // Tabs drawn ahead are parked. The page's clock can be moved and answers replaced.
  async function open(t, { hash = "#/collie", parked = 2, setup = () => {} } = {}) {
    const { context, page } = await openMobile5TabDemo(browser, t, {}, hash);
    await context.addInitScript(() => {
      const Real = Date;
      window.__shift = 0;
      window.Date = class extends Real {
        constructor(...args) { if (args.length) super(...args); else super(Real.now() + window.__shift); }
        static now() { return Real.now() + window.__shift; }
      };
      // [path, change(data)]: rewrites what the demo answers.
      window.__answers = new Map();
      window.__held = new Map();
      // The demo puts its own fetch in place later: whichever is set gets wrapped.
      const wrap = (inner) => async (input, init) => {
        const { pathname } = new URL(String(input?.url || input), location.href);
        await window.__held.get(pathname);
        const res = await inner.call(window, input, init), change = window.__answers.get(pathname);
        return change ? new Response(JSON.stringify(change(await res.json())), { headers: { "Content-Type": "application/json" } }) : res;
      };
      let current = wrap(window.fetch);
      Object.defineProperty(window, "fetch", { configurable: true, get: () => current, set: (fn) => { current = wrap(fn); } });
    });
    await context.addInitScript(setup);
    await page.reload();
    await page.waitForFunction((n) => window.__testEventsES?.readyState === 1 && document.querySelectorAll("[data-parked]").length >= n, parked);
    return page;
  }
  const tap = async (page, tab) => { await page.locator(`[data-mob-tab="${tab}"]`).tap(); await page.waitForTimeout(500); };
  // No quiet moment to catch up in: what the frame shows was drawn for it.
  const busy = (page) => page.evaluate(() => { const touch = () => dispatchEvent(new Event("scroll")); touch(); setInterval(touch, 100); });
  const read = (page, tab) => page.evaluate((selector) => [...document.querySelectorAll(selector)].map((el) => el.innerText.trim()), PARTS[tab]);
  // Left while its numbers are still being read, a page goes on reading them on return.
  async function settled(page, tab) {
    for (let last = await read(page, tab), same = 0; ;) {
      await page.waitForTimeout(250);
      const now = await read(page, tab);
      same = JSON.stringify(now) === JSON.stringify(last) ? same + 1 : 0;
      if (same === 4) return now;
      last = now;
    }
  }
  const firstFrame = (page, tab) => page.evaluate(([tab, selector]) => new Promise((done) => {
    const text = () => [...document.querySelectorAll(selector)].map((el) => el.innerText.trim());
    addEventListener("hashchange", () => requestAnimationFrame(() => {
      const first = text();
      setTimeout(() => done({ first, later: text() }), 1200);
    }), { once: true });
    document.querySelector(`[data-mob-tab="${tab}"]`).click();
  }), [tab, PARTS[tab]]);
  const allRead = (page) => page.evaluate(() => window.__answers.set("/api/inbox", (r) => ({ ...r, convs: r.convs.map((c) => ({ ...c, unread: 0, at_me: false })) })));

  test(`${name}: Today comes back without the messages read meanwhile`, async (t) => {
    const page = await open(t);
    await tap(page, "today");
    const old = await settled(page, "today");
    await tap(page, "chat");
    await busy(page);
    await allRead(page);
    await tap(page, "inbox"); // reads the inbox again
    const shown = await firstFrame(page, "today");
    assert.notDeepEqual(shown.first, old);
    assert.deepEqual(shown.first, shown.later);
  });

  test(`${name}: Today caught up behind another tab keeps the cards of its messages`, async (t) => {
    const page = await open(t);
    await tap(page, "today");
    await tap(page, "chat");
    const cards = () => page.evaluate(() => [...document.querySelectorAll('#v-wb .wb-today-item[data-tone="inbox"]')].map((el) => el.textContent.trim()));
    const old = await cards();
    assert.ok(old.length, "messages waiting for a reply");
    await page.evaluate(async () => {
      const state = await (await fetch("/api/state")).json();
      window.__testEventsES.emit("state", { ...state, agents: state.agents.map((a) => ({ ...a, status: "working" })) });
    });
    await page.waitForTimeout(6000); // quiet: it is redrawn while parked
    assert.deepEqual(await cards(), old);
  });

  test(`${name}: Today drawn ahead of a late inbox opens with its number`, async (t) => {
    const page = await open(t, { hash: "#/auto/inbox", setup: () => {
      window.__held.set("/api/inbox", new Promise((release) => { window.__release = release; }));
    } });
    await busy(page);
    await page.evaluate(() => window.__release());
    await page.waitForTimeout(500);
    const shown = await firstFrame(page, "today");
    const ofInbox = (rows) => rows.filter((row) => /^未读会话|\n待回\n/.test(row));
    assert.ok(ofInbox(shown.later).length > 1, "the unread number and messages to answer");
    assert.deepEqual(ofInbox(shown.first), ofInbox(shown.later));
  });

  test(`${name}: the inbox left while typing in its search box comes back with what arrived meanwhile`, async (t) => {
    const page = await open(t);
    await tap(page, "inbox");
    await busy(page);
    await page.locator("#auto-body [data-inbox-search]").focus();
    await page.evaluate(() => window.__answers.set("/api/inbox", (r) => ({ ...r, convs: r.convs.map((c) => ({ ...c, name: "New " + (c.name || c.id) })) })));
    await page.waitForTimeout(4500); // read again behind the keyboard
    // A link followed from the keyboard, so the box still has the focus as the page changes.
    await page.evaluate(() => { location.hash = "#/collie"; });
    await page.waitForTimeout(400);
    const shown = await firstFrame(page, "inbox");
    assert.ok(shown.first.length && shown.first.every((row) => row.includes("New ")), shown.first.join(" / ").slice(0, 200));
  });

  // Two minutes to midnight, everything read again on that day; later(): past it, with no quiet moment since.
  const evening = (page) => page.evaluate(() => {
    const night = new Date();
    night.setHours(23, 58, 0, 0);
    window.__shift = night.getTime() - Date.now();
    const at = new Date(night.getTime() - 3 * 60_000).toISOString();
    window.__answers.set("/api/inbox", (r) => ({ ...r, convs: r.convs.map((c, i) => i < 3 ? { ...c, last_at: at } : c) }));
    window.__answers.set("/api/super/tasks/completed", () => ({ tasks: Date.now() < night.getTime() + 120_000
      ? [{ path: "tasks/done/late.md", title: "Finished late", at, projects: [] }] : [] }));
  });
  async function later(page) {
    await page.waitForTimeout(6000); // caught up while it was still the same day
    await busy(page);
    await page.evaluate(() => { window.__shift += 4 * 60_000; });
  }

  test(`${name}: the inbox left before midnight comes back with the new day's dates`, async (t) => {
    const page = await open(t);
    await evening(page);
    await tap(page, "inbox");
    await page.waitForTimeout(4500);
    assert.ok((await read(page, "inbox")).some((row) => row.includes("23:55")), "a time of the evening is on screen");
    await tap(page, "chat");
    await later(page);
    const shown = await firstFrame(page, "inbox");
    assert.ok(!shown.first.some((row) => row.includes("23:55")), "yesterday's message has a date, not a time");
    assert.deepEqual(shown.first, shown.later);
  });

  test(`${name}: tasks finished before midnight are gone from today's on the new day`, async (t) => {
    const page = await open(t);
    await evening(page);
    await tap(page, "tasks");
    await page.locator("#tp-tab-done").tap();
    await page.evaluate(() => { for (const v of ["v1", "v2"]) window.__testEventsES.emit("tasks-version", v); });
    await page.waitForFunction(() => document.querySelector("#tp-content")?.textContent.includes("Finished late"));
    await tap(page, "chat");
    await later(page);
    const shown = await firstFrame(page, "tasks");
    assert.ok(!shown.first.join().includes("Finished late"));
  });
}
