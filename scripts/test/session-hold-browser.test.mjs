// What is being read on a session page stays put while a file opens or closes
// beside it, comes back exactly, and is let go as soon as someone scrolls.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { after, before, test } from "node:test";
import { demoDir, installDemoRoute } from "./activity-log-browser-harness.mjs";
import { DEMO_URL, launchChromium } from "./mobile-5tab-browser-harness.mjs";

let browser;
before(async () => { browser = await launchChromium(); });
after(async () => { await browser?.close(); });

const PANE = "w4:p1", OTHER = "w1:p1";
const hashOf = (pane) => "#/p/" + encodeURIComponent(pane);

// A long session, sent through the page's own chat stream.
async function openSession(t) {
  const context = await browser.newContext({ viewport: { width: 1440, height: 420 }, serviceWorkers: "block", reducedMotion: "no-preference" });
  t.after(() => context.close());
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context);
  const modules = readFileSync(`${demoDir}/app-modules.js`, "utf8").replace("const state = ", "const state = window.__app = ");
  await context.route("**/app-modules.js*", (route) => route.fulfill({ contentType: "text/javascript", body: modules }));
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  const errors = [];
  page.on("pageerror", (err) => errors.push(err.message));
  t.after(() => assert.deepEqual(errors, []));
  await page.goto(DEMO_URL + "?clean#/collie");
  await page.locator("#super-thread .msg").first().waitFor();
  await page.evaluate(() => {
    const words = "分页边界已经补齐，cursor 为空时返回第一页，limit 超过上限按上限处理；".repeat(12);
    const msgs = Array.from({ length: 60 }, (_, i) => i % 5
      ? { kind: "assistant", text: `第 ${i} 条。${words.slice(0, 60 + (i * 53) % 330)}\n\n${words.slice(3, 40 + (i * 37) % 260)}` }
      : { kind: "user", text: `第 ${i} 个问题：${words.slice(5, 30 + (i * 29) % 90)}` });
    window.__view = () => { let el = document.querySelector("#thread"); while (!/auto|scroll/.test(getComputedStyle(el).overflowY)) el = el.parentElement; return el; };
    window.EventSource = class extends window.EventSource {
      prime() {
        if (!/\/api\/panes\/[^/]+\/chat$/.test(this.path)) return super.prime();
        this.emit("patch", { base: 0, from: 0, msgs });
        window.__send = (text) => {
          msgs.push({ kind: "assistant", text: text + words.slice(0, 200) });
          this.emit("patch", { base: 0, from: msgs.length - 1, msgs: msgs.slice(-1) });
        };
        this.emit("live", { status: "idle" });
      }
    };
  });
  await visit(page, PANE);
  return page;
}
async function visit(page, pane) {
  await page.evaluate((hash) => { location.hash = hash; }, hashOf(pane));
  await page.waitForFunction(() => document.querySelectorAll("#thread > *").length > 50);
  await page.waitForTimeout(600);
}

// Read from px down the session, and follow the row at the top.
async function readAt(page, px) {
  await page.evaluate((px) => {
    const view = window.__view();
    view.dispatchEvent(new WheelEvent("wheel", { bubbles: true }));
    view.scrollTop = px;
    const edge = view.getBoundingClientRect().top + 40;
    window.__row = [...document.querySelectorAll("#thread > *")].find((row) => row.getBoundingClientRect().bottom > edge);
  }, px);
  await page.waitForTimeout(150);
}
const rowTop = (page) => page.evaluate(() => Math.round(window.__row.getBoundingClientRect().top));
const fromBottom = (page) => page.evaluate(() => { const view = window.__view(); return Math.round(view.scrollHeight - view.scrollTop - view.clientHeight); });
const settled = async (page) => {
  await page.waitForFunction(() => !document.querySelector("[data-offscreen]"));
  await page.waitForTimeout(120);
};
// Resolves while the column still moves.
const moving = (page) => page.waitForFunction(() => document.querySelector("#thread > [data-offscreen]"), null, { polling: 5 });
const openFile = async (page) => { await page.evaluate(() => void window.__app.openFile("perf-audit-v1.4.md")); await moving(page); };
const closeFile = async (page) => { await page.evaluate(() => document.querySelector("#file-view [data-fv-close]").click()); await moving(page); };

test("the same place comes back after a file opens and closes, from any position", async (t) => {
  const page = await openSession(t);
  // The edge just under a paragraph that wraps into more lines when the page
  // narrows: whichever part is taken for the place then grows under the edge.
  for (let step = 0; step < 8; step++) {
    await readAt(page, 0);
    await page.evaluate((step) => {
      const view = window.__view(), edge = view.getBoundingClientRect().top;
      window.__row = [...document.querySelectorAll("#thread p + p")][8 + step * 3];
      view.scrollTop += Math.ceil(window.__row.previousElementSibling.getBoundingClientRect().bottom - edge);
    }, step);
    await page.waitForTimeout(150);
    const was = await rowTop(page);
    await openFile(page);
    await settled(page);
    await closeFile(page);
    await settled(page);
    assert.equal(await rowTop(page), was, `step ${step}`);
  }
});

test("messages and late images do not move the reader, and the end is still followed", async (t) => {
  const page = await openSession(t);
  await readAt(page, 3000);
  await openFile(page);
  await settled(page);
  const was = await rowTop(page);
  await closeFile(page);
  await openFile(page);
  await page.evaluate(() => {
    window.__send("刚到的消息。");
    // Something above gets its real height late.
    window.__row.previousElementSibling.previousElementSibling.firstElementChild.style.paddingBottom = "140px";
  });
  await settled(page);
  assert.equal(await rowTop(page), was, "in the middle");

  await page.evaluate(() => { const view = window.__view(); view.scrollTop = view.scrollHeight; });
  await page.waitForTimeout(150);
  await closeFile(page);
  await page.evaluate(() => window.__send("又一条消息。"));
  await settled(page);
  assert.ok(await fromBottom(page) <= 1, `at the end: ${await fromBottom(page)}`);
});

test("scrolling while the column moves takes over at once", async (t) => {
  const page = await openSession(t);
  const ways = {
    wheel: async () => { await page.mouse.move(900, 250); await page.mouse.wheel(0, -400); },
    key: async () => { await page.evaluate(() => { const view = window.__view(); view.tabIndex = -1; view.focus({ preventScroll: true }); }); await page.keyboard.press("PageUp"); await page.keyboard.press("PageUp"); },
    scrollbar: () => page.evaluate(() => { window.__view().scrollTop -= 400; }),
  };
  for (const [way, scroll] of Object.entries(ways)) {
    await readAt(page, 3000);
    const was = await rowTop(page);
    await openFile(page);
    await scroll();
    await settled(page);
    assert.ok(await rowTop(page) - was > 60, `${way}: ${was} -> ${await rowTop(page)}`);
    await closeFile(page);
    await settled(page);
  }

  await readAt(page, 3000);
  await openFile(page);
  // The button slides along with the column: press it where it is right now.
  const end = await page.evaluate(() => {
    const button = document.querySelector("#detail .session-jump"), view = window.__view();
    button.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
    button.click();
    return view.scrollHeight - view.clientHeight;
  });
  await settled(page);
  await page.waitForTimeout(1000); // it scrolls there smoothly
  const reached = await page.evaluate(() => window.__view().scrollTop);
  assert.ok(reached > end - 20, `back to the end: ${reached} of ${end}`);
  await closeFile(page);
  await settled(page);

  await readAt(page, 3000);
  await openFile(page);
  const landed = await page.evaluate(() => {
    window.__row = document.querySelectorAll("#thread > *")[8];
    window.__row.scrollIntoView({ block: "center" });
    return Math.round(window.__row.getBoundingClientRect().top);
  });
  await settled(page);
  // Lines above it on the screen may still wrap; it does not leave the screen.
  assert.ok(Math.abs(await rowTop(page) - landed) < 200, `jump to a message: ${landed} -> ${await rowTop(page)}`);
});

test("another session opened while the column moves starts at its own place", async (t) => {
  const page = await openSession(t);
  await readAt(page, 3000);
  await openFile(page);
  await visit(page, OTHER);
  await settled(page);
  assert.ok(await fromBottom(page) < 1000, `${await fromBottom(page)} from its end`);
  // The file is still open: back in the first session, close and reopen it.
  await visit(page, PANE);
  await readAt(page, 2000);
  const was = await rowTop(page);
  await closeFile(page);
  await settled(page);
  await openFile(page);
  await settled(page);
  assert.equal(await rowTop(page), was);
});
