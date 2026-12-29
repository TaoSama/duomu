// What is being read stays put while the column beside it opens, closes or is
// dragged to another width, and comes back exactly.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { after, before, test } from "node:test";
import { demoDir, installDemoRoute } from "./activity-log-browser-harness.mjs";
import { DEMO_URL, launchChromium } from "./mobile-5tab-browser-harness.mjs";

let browser;
before(async () => { browser = await launchChromium(); });
after(async () => { await browser?.close(); });

const SESSION = "#/p/" + encodeURIComponent("w4:p1");

async function openPage(t) {
  const context = await browser.newContext({ viewport: { width: 1440, height: 420 }, serviceWorkers: "block", reducedMotion: "no-preference" });
  t.after(() => context.close());
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context);
  const modules = readFileSync(`${demoDir}/app-modules.js`, "utf8").replace("const state = ", "const state = window.__app = ");
  await context.route("**/app-modules.js*", (route) => route.fulfill({ contentType: "text/javascript", body: modules }));
  const page = await context.newPage();
  page.setDefaultTimeout(20_000);
  // DUOMU_TEST_CPU_RATE=4 runs it as on a slow computer.
  const rate = Number(process.env.DUOMU_TEST_CPU_RATE || 1);
  if (rate > 1) await (await context.newCDPSession(page)).send("Emulation.setCPUThrottlingRate", { rate });
  const errors = [];
  page.on("pageerror", (err) => errors.push(err.message));
  t.after(() => assert.deepEqual(errors, []));
  await page.goto(DEMO_URL + "?clean#/collie");
  await page.locator("#super-thread .msg").first().waitFor();
  return page;
}

// A long session, sent through the page's own chat stream.
async function openLongSession(page) {
  await page.evaluate((hash) => {
    const words = "分页边界已经补齐，cursor 为空时返回第一页，limit 超过上限按上限处理；".repeat(12);
    const msgs = Array.from({ length: 60 }, (_, i) => i % 5
      ? { kind: "assistant", text: `第 ${i} 条。${words.slice(0, 60 + (i * 53) % 330)}\n\n${words.slice(3, 40 + (i * 37) % 260)}` }
      : { kind: "user", text: `第 ${i} 个问题：${words.slice(5, 30 + (i * 29) % 90)}` });
    window.EventSource = class extends window.EventSource {
      prime() {
        if (!/\/api\/panes\/[^/]+\/chat$/.test(this.path)) return super.prime();
        this.emit("patch", { base: 0, from: 0, msgs });
        this.emit("live", { status: "idle" });
      }
    };
    location.hash = hash;
  }, SESSION);
  await page.waitForFunction(() => document.querySelectorAll("#thread > *").length > 50);
}

// Puts one of these parts, nth of the way down, first under the top edge and
// follows it: what is before it, just above the edge, wraps into more lines when
// the page narrows.
async function read(page, parts, nth) {
  await page.evaluate(({ parts, nth }) => {
    const all = [...document.querySelectorAll(parts)].filter((part) => part.checkVisibility());
    window.__part = all[Math.floor(all.length * nth)];
    let view = window.__part.parentElement;
    while (!/auto|scroll/.test(getComputedStyle(view).overflowY)) view = view.parentElement;
    window.__view = view;
    view.dispatchEvent(new WheelEvent("wheel", { bubbles: true }));
    view.scrollTop += Math.ceil(window.__part.previousElementSibling.getBoundingClientRect().bottom - view.getBoundingClientRect().top);
  }, { parts, nth });
  await still(page);
  return place(page);
}
const place = (page) => page.evaluate(() => window.__part.getBoundingClientRect().top - window.__view.getBoundingClientRect().top);

// Resolves once nothing on the page has moved for a while. For a moment after
// each scroll the main chat leaves its place to the reader's hand.
const still = (page) => page.evaluate(() => new Promise((done) => {
  let last = "", same = 0;
  const look = () => {
    const now = [window.__view.clientWidth, window.__view.scrollTop, window.__view.scrollHeight].join();
    const busy = document.querySelector("body:not(.dragging) [data-offscreen]") || document.getElementById("app").getAnimations().length ||
      window.__app.mainChatScroll.userInteracting;
    same = now === last && !busy ? same + 1 : 0;
    last = now;
    if (same >= 12) done(); else requestAnimationFrame(look);
  };
  look();
}));
const width = (page) => page.evaluate(() => window.__view.clientWidth);
async function resized(page, from, act) {
  await act();
  await page.waitForFunction((from) => Math.abs(window.__view.clientWidth - from) > 20, from);
  await still(page);
  return width(page);
}

async function staysPut(page, parts) {
  for (const nth of [0.18, 0.27, 0.36, 0.45, 0.54, 0.63, 0.72]) {
    const was = await read(page, parts, nth), wide = await width(page);
    const check = async (what, slack = 1) => {
      const now = await place(page);
      assert.ok(Math.abs(now - was) <= slack, `${what}, at ${nth}: ${was} -> ${now}`);
    };
    for (let round = 1; round <= 2; round++) {
      const beside = await resized(page, wide, () => page.evaluate(() => void window.__app.openFile("perf-audit-v1.4.md")));
      await check(`file opened (${round})`);
      const grip = await page.locator("#fv-grip").boundingBox(), x = grip.x + grip.width / 2;
      const dragged = await resized(page, beside, async () => {
        await page.mouse.move(x, 200);
        await page.mouse.down();
        await page.mouse.move(x + 90, 200, { steps: 6 });
      });
      await check(`column dragged (${round})`);
      await resized(page, dragged, () => page.mouse.move(x, 200, { steps: 6 }));
      await page.mouse.up();
      await still(page);
      await check(`column dragged back (${round})`);
      await resized(page, beside, () => page.locator("#file-view [data-fv-close]:visible").click());
      await check(`file closed (${round})`);
    }
  }
}

test("a long session stays where it is being read while the file column opens, closes and is dragged", async (t) => {
  const page = await openPage(t);
  await openLongSession(page);
  await staysPut(page, "#thread p + p");
});

test("the main chat stays where it is being read while the file column opens, closes and is dragged", async (t) => {
  const page = await openPage(t);
  await staysPut(page, "#super-thread > .say");
});
