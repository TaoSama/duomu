// Today (#/wb): module summaries and readings that arrive late take the line
// held for them. Nothing already on the page moves, and nothing waits for them.
import assert from "node:assert/strict";
import { existsSync, readFileSync, statSync } from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import { after, before, test } from "node:test";
import { demoDir } from "./activity-log-browser-harness.mjs";

const require = createRequire(import.meta.url);
const ORIGIN = "http://collie-test.local";
const WIDTHS = [390, 710, 1440];
const LATE_MS = 700, SLOW_MS = 6000;
const TYPES = { ".html": "text/html", ".js": "application/javascript", ".mjs": "application/javascript", ".css": "text/css", ".svg": "image/svg+xml", ".woff2": "font/woff2" };
const SHORT = "每日用电 18.32 kWh";
const LONG = SHORT + " · 峰时 11.08 kWh · 谷时 7.24 kWh · 本月累计 412.6 kWh，较上月同期多 6% · 今日最高功率 3.2 kW 出现在 19:40 · 空调 6.1 kWh";
const ABOVE = ["capture", "brief", "attention"];
const BELOW = ["activity", "outcomes", "timeline"];

let browser;
before(async () => {
  const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  browser = await require(playwright).chromium.launch({ args: ["--no-sandbox"] });
});
after(() => browser?.close());

// Runs in the page after the demo's own mocks: delays and rewrites the answers.
function mockReplies({ mode, late, inbox, short, long }) {
  const demoFetch = window.fetch;
  const reply = (data, status = 200) => new Response(JSON.stringify(data), { status, headers: { "Content-Type": "application/json" } });
  window.fetch = async (input, init) => {
    const url = new URL(typeof input === "string" ? input : input.url, location.href);
    const summaries = url.pathname.endsWith("/api/wb/home-summaries"), isInbox = url.pathname.endsWith("/api/inbox");
    if (!summaries && !isInbox && !/\/render$|\/api\/super\/timers$/.test(url.pathname)) return demoFetch(input, init);
    await new Promise((resolve) => setTimeout(resolve, isInbox ? inbox : late));
    if (mode === "fail") return reply({ error: "unavailable" }, 500);
    if (isInbox && mode === "empty") return reply({ convs: [] });
    if (!summaries) return demoFetch(input, init);
    if (mode === "empty") return reply({ summaries: {} });
    return reply({ summaries: url.searchParams.get("source") === "feed" ? { books: { text: "5 条便签" }, ledger: { text: "共 12 条" } } : {
      "ext-11a0b2c3d4e5f60718293a4b5c6d": { text: mode === "long" ? long : short },
      "ext-22b1c3d4e5f60718293a4b5c6d7e": { text: "完成度 68%" }, "ext-33c2d4e5f60718293a4b5c6d7e8f": { text: "本周打卡 4 / 5 天" } } });
  };
}

// Records where every part of the page is, frame by frame, from its first one.
function trackPositions() {
  const frames = window.__frames = [];
  const parts = { capture: ".wb-agenda-capture", brief: ".wb-agenda-brief", attention: "#wb-today-attention", activity: "#wb-today-activity",
    outcomes: "#wb-today-outcomes", timeline: ".wb-agenda-scroll .wb-agenda-timeline", rail: ".wb-agenda-glance section" };
  const frame = () => {
    const tops = {};
    for (const [name, selector] of Object.entries(parts)) {
      const box = document.querySelector(selector)?.getBoundingClientRect();
      if (box?.height) tops[name] = box.top;
    }
    if (Object.keys(tops).length) frames.push([performance.now(), tops]);
    requestAnimationFrame(frame);
  };
  requestAnimationFrame(frame);
}

async function openToday(t, width, { mode = "short", late = LATE_MS, inbox = late, init } = {}) {
  const context = await browser.newContext({ viewport: { width, height: width === 390 ? 844 : 900 }, isMobile: width === 390, hasTouch: width === 390,
    locale: "zh-CN", serviceWorkers: "block", reducedMotion: "reduce" });
  t.after(() => context.close());
  await context.route("**/*", (route) => {
    const url = new URL(route.request().url());
    const file = path.join(demoDir, url.pathname === "/" ? "index.html" : url.pathname);
    if (url.origin !== ORIGIN) return route.abort();
    if (!file.startsWith(demoDir) || !existsSync(file) || statSync(file).isDirectory()) return route.fulfill({ status: 404, body: "" });
    let body = readFileSync(file);
    if (url.pathname === "/") {
      const html = body.toString(), last = html.lastIndexOf('-demo.js"></script>') + '-demo.js"></script>'.length;
      body = `${html.slice(0, last)}<script>(${mockReplies})(${JSON.stringify({ mode, late, inbox, short: SHORT, long: LONG })})</script>${html.slice(last)}`;
    }
    return route.fulfill({ status: 200, contentType: TYPES[path.extname(file)] || "application/octet-stream", body });
  });
  await context.addInitScript(trackPositions);
  if (init) await context.addInitScript(init);
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", (err) => errors.push(err.message));
  t.after(() => assert.deepEqual(errors, []));
  await page.goto(`${ORIGIN}/#/wb`);
  await page.waitForSelector(".wb-agenda-capture");
  return page;
}

const settle = (page, ms) => page.waitForTimeout(ms + 500);
const frames = (page) => page.evaluate(() => window.__frames);
function moved(list, part) {
  const tops = list.filter(([, at]) => part in at).map(([, at]) => at[part]);
  assert.ok(tops.length, `${part} is on the page`);
  return Math.max(...tops) - Math.min(...tops);
}
const summaryRow = (page) => page.locator(".wb-agenda-reading.is-module-summary:visible").filter({ hasText: "阅读书单" });

for (const mode of ["short", "long", "empty", "fail"]) {
  test(`late replies (${mode}) push nothing down, and nothing waits for them`, async (t) => {
    await Promise.all(WIDTHS.map(async (width) => {
      const page = await openToday(t, width, { mode });
      await settle(page, LATE_MS);
      const list = await frames(page), [start] = list[0];
      for (const part of ABOVE) assert.ok(moved(list, part) <= 1, `${width}px ${part} moved ${moved(list, part)}px`);
      if (mode === "fail") assert.ok(moved(list, "activity") <= 1, `${width}px activity moved ${moved(list, "activity")}px`);
      for (const part of [...BELOW, ...(width === 1440 ? ["rail"] : [])]) {
        const shown = list.find(([, at]) => part in at)[0] - start;
        assert.ok(shown < LATE_MS / 2, `${width}px ${part} came ${shown}ms after the page`);
      }
      const row = await summaryRow(page).last().innerText();
      const expected = { short: /18\.32 kWh/, long: /18\.32 kWh/, empty: /—/, fail: /暂时无法读取/ }[mode];
      assert.match(row, expected);
      assert.equal(await page.locator(".wb-agenda-wait").count(), 0, "no line is left waiting");
    }));
  });
}

test("an inbox that takes 6s moves only what is under its messages, once they are there", async (t) => {
  await Promise.all([...WIDTHS.map((width) => [width, "short"]), ...WIDTHS.map((width) => [width, "fail"])].map(async ([width, mode]) => {
    const page = await openToday(t, width, { mode, inbox: SLOW_MS });
    await settle(page, SLOW_MS);
    const list = await frames(page), [start] = list[0];
    for (const part of ABOVE) assert.ok(moved(list, part) <= 1, `${width}px ${mode}: ${part} moved ${moved(list, part)}px`);
    const waiting = mode === "fail" ? list : list.filter(([at]) => at - start < SLOW_MS - 1000);
    assert.ok(moved(waiting, "activity") <= 1, `${width}px ${mode}: activity moved ${moved(waiting, "activity")}px`);
  }));
});

test("a short summary ends where an immediate one does", async (t) => {
  await Promise.all(WIDTHS.map(async (width) => {
    const [late, now] = await Promise.all([openToday(t, width), openToday(t, width, { late: 0 })]);
    await settle(late, LATE_MS);
    const end = async (page) => {
      const [, tops] = (await frames(page)).at(-1);
      return { ...tops, row: (await summaryRow(page).last().boundingBox()).height };
    };
    assert.deepEqual(await end(late), await end(now), `${width}px`);
  }));
});

test("a long summary opens in full on a phone and is never cut on a desktop", async (t) => {
  const uncut = (row) => row.evaluate((el) => el.lastElementChild.scrollWidth <= el.lastElementChild.clientWidth + 1);
  const phone = await openToday(t, 390, { mode: "long", late: 0 }), row = summaryRow(phone);
  await phone.waitForFunction(() => document.querySelector("[data-wb-summary][role=button]"));
  assert.equal(await uncut(row), false);
  assert.equal(await phone.locator("[data-wb-summary][role=button]").count(), 1, "a summary that fits has nothing to open");
  await row.tap();
  assert.equal(await row.getAttribute("aria-expanded"), "true");
  assert.equal(await uncut(row), true);
  assert.match(await row.innerText(), /空调 6\.1 kWh/);
  await row.focus();
  await phone.keyboard.press("Enter");
  assert.equal(await row.getAttribute("aria-expanded"), "false");
  assert.equal(await row.evaluate((el) => el === document.activeElement), true, "focus stays on the summary");

  const desktop = await openToday(t, 1440, { mode: "long", late: 0 });
  await desktop.waitForFunction(() => /空调/.test(document.querySelector(".wb-agenda-glance").innerText));
  assert.equal(await uncut(summaryRow(desktop).last()), true);
});

function trackStatus() {
  window.__statusSnap = null;
  window.__status = null;
  window.__said = [];
  const docObserver = new MutationObserver(() => {
    const el = document.querySelector(".wb-agenda > [role=status]");
    if (!el || !el.textContent) return;
    docObserver.disconnect();
    window.__status = el;
    const waits = [...document.querySelectorAll(".wb-agenda-wait")];
    window.__statusSnap = {
      waits: waits.length,
      visibleWaits: waits.filter((n) => n.getBoundingClientRect().height > 0).length,
      readingStatuses: document.querySelectorAll(".wb-agenda-reading [role=status], .wb-agenda-reading[role=status]").length,
      statusCount: document.querySelectorAll(".wb-agenda > [role=status]").length,
      text: el.innerText,
    };
    new MutationObserver(() => window.__said.push(el.textContent)).observe(el, { childList: true, characterData: true, subtree: true });
  });
  docObserver.observe(document, { childList: true, subtree: true, characterData: true });
}

test("lines still loading are announced once as a whole, through repaints", async (t) => {
  await Promise.all(WIDTHS.map(async (width) => {
    const page = await openToday(t, width, { init: trackStatus });
    await page.waitForFunction(() => !!window.__statusSnap);
    const snap = await page.evaluate(() => window.__statusSnap);
    assert.ok(snap.visibleWaits >= 1, `${width}px loading placeholder is visible`);
    assert.ok(snap.waits > 1, `${width}px several lines are loading`);
    assert.equal(snap.readingStatuses, 0);
    assert.equal(snap.statusCount, 1);
    assert.equal(snap.text, "加载中…");
    await settle(page, LATE_MS);
    const status = page.locator(".wb-agenda > [role=status]");
    assert.equal(await status.evaluate((el) => el === window.__status), true, `${width}px the status outlives repaints`);
    assert.deepEqual(await page.evaluate(() => window.__said), [""], `${width}px it only clears`);
  }));
});

test("a reading that could not be read is as quiet as a summary that could not", async (t) => {
  await Promise.all([390, 710].map(async (width) => {
    const page = await openToday(t, width, { mode: "fail" });
    await settle(page, LATE_MS);
    const look = (row) => row.evaluate((el) => { const { color, fontWeight } = getComputedStyle(el.lastElementChild); return [el.lastElementChild.innerText, color, fontWeight]; });
    const reading = page.locator(".wb-agenda-mobile-glance .wb-agenda-reading:not(.is-module-summary)").filter({ hasText: "暂时无法读取" }).first();
    assert.deepEqual(await look(reading), await look(summaryRow(page)), `${width}px`);
  }));
});
