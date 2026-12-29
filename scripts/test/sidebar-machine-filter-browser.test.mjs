// The unfolded sidebar shows every computer that has a session: no filter
// button is cut off below the strip or scrolled out of sight, at any sidebar
// width or text size, in whichever order the device was folded.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import { after, before, test } from "node:test";
import { demoDir, installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);
const FOLDED = { width: 390, height: 844 };
const UNFOLDED = { width: 710, height: 780 };
const EXTRA = ["linux-a", "linux-b", "linux-c", "laptop-air", "laptop-pro"];
const COMPUTERS = 8; // the demo's own three and these
const LAST = `#side-view [data-view="m:${EXTRA.at(-1)}"]`;

let browser;
let demo;

before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const insert = (body, anchor, code) => {
    assert.ok(body.includes(anchor), `demo.js still has "${anchor}"`);
    return body.replace(anchor, () => anchor + code);
  };
  demo = readFileSync(path.join(demoDir, "demo.js"), "utf8");
  // After the demo's own computers, so the last one here is the last button before the hub's.
  demo = insert(demo, "const state = () => {", `
    if (!machines.some((m) => m.id === "${EXTRA[0]}")) machines.push(...${JSON.stringify(EXTRA.map((id) => ({
      id, name: id, os: "linux/amd64", home: "/home/alex", online: true, version: "v0.2.41", agents: ["claude"] })))});`);
  demo = insert(demo, "const agents = [", EXTRA.map((id, i) => `agent(${JSON.stringify({
    pane_id: `m${i}:p1@${id}`, workspace_id: `m${i}@${id}`, name: `task-${i}`, kind: "claude", status: "idle", cwd: "/home/alex/code/tool", topic: `Task ${i}`, run: ["", ""] })}),`).join(""));
  const { chromium } = require(playwright);
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await chromium.launch(options);
});

after(async () => { await browser?.close(); });

async function openDemo(t, { viewport = UNFOLDED, lang = "zh", sideWidth = 251 } = {}) {
  const context = await browser.newContext({ viewport, isMobile: true, hasTouch: true, serviceWorkers: "block",
    locale: lang === "en" ? "en-US" : "zh-CN", reducedMotion: "reduce" });
  t.after(() => context.close());
  await installDemoRoute(context);
  await context.route("http://collie-test.local/demo.js*", (route) => route.fulfill({ contentType: "application/javascript; charset=utf-8", body: demo }));
  await context.addInitScript(({ lang, sideWidth }) => {
    localStorage.setItem("duomu.lang", JSON.stringify(lang));
    localStorage.setItem("duomu.sidebarCollapsed", "false");
    localStorage.setItem("duomu.compactSideW", JSON.stringify(sideWidth));
  }, { lang, sideWidth });
  const page = await context.newPage();
  page.setDefaultTimeout(15000);
  await page.goto("http://collie-test.local/#/collie", { waitUntil: "domcontentloaded" });
  await page.locator(LAST).waitFor({ state: "attached" });
  return page;
}

async function showSidebar(page) {
  const toggle = page.locator("#v-duomu .sidebar-toggle");
  if (await page.locator("#app.sidebar-collapsed").count() && await toggle.isVisible()) await toggle.click();
  await page.locator("#side-view").waitFor({ state: "visible" });
}

// The buttons someone cannot see whole, or cannot tap, without scrolling first.
const outOfSight = (page) => page.evaluate(() => {
  const hidden = [];
  for (const strip of document.querySelectorAll("#side-view, #side-only")) {
    const box = strip.getBoundingClientRect();
    for (const button of strip.querySelectorAll("button")) {
      const r = button.getBoundingClientRect();
      const inside = r.left >= box.left - 1 && r.right <= box.right + 1 && r.top >= box.top - 1 && r.bottom <= box.bottom + 1;
      // Both ends of the height: a neighbouring row must not take the tap.
      const taps = [r.top + 2, r.bottom - 2].every((y) => button.contains(document.elementFromPoint(r.left + r.width / 2, y)));
      if (!inside || !taps) hidden.push(button.textContent.trim());
    }
  }
  return hidden;
});

async function assertAllInSight(page, tag) {
  assert.equal(await page.locator('#side-view [data-view^="m:"]').count(), COMPUTERS, `${tag}: one button per computer`);
  assert.deepEqual(await outOfSight(page), [], `${tag}: filter buttons out of sight`);
}

for (const lang of ["zh", "en"]) {
  test(`every computer is in sight at each sidebar width and text size (${lang})`, async (t) => {
    for (const sideWidth of [222, 251, 300, 360]) {
      const page = await openDemo(t, { viewport: sideWidth === 360 ? { width: 820, height: 900 } : UNFOLDED, lang, sideWidth });
      await showSidebar(page);
      assert.equal(await page.evaluate(() => Math.round(document.querySelector(".side").getBoundingClientRect().width)), sideWidth, "sidebar width");
      for (const textScale of [1, 1.15, 1.3]) {
        // The phone's own text size setting enlarges the text, not the layout.
        await page.addStyleTag({ content: `.side-filter-row button { font-size: calc(var(--fs-meta) * ${textScale}) !important; }` });
        await assertAllInSight(page, `${lang} ${sideWidth}px x${textScale}`);
      }
      await page.context().close();
    }
  });
}

test("the filters leave room for three whole sessions below them", async (t) => {
  const page = await openDemo(t);
  await showSidebar(page);
  const sessions = await page.evaluate(() => {
    const list = document.querySelector(".side-scroll").getBoundingClientRect();
    return [...document.querySelectorAll("#side-groups .item")].filter((row) => {
      const r = row.getBoundingClientRect();
      return r.height > 0 && r.top >= list.top && r.bottom <= list.bottom;
    }).length;
  });
  assert.ok(sessions >= 3, `${sessions} whole sessions in sight`);
});

test("the last computer filters and clears after unfolding, and the folded drawer keeps its one-row strip", async (t) => {
  const page = await openDemo(t, { viewport: FOLDED });
  await page.setViewportSize(UNFOLDED);
  await showSidebar(page);
  await assertAllInSight(page, "unfolded from narrow");
  await page.locator(LAST).tap();
  await page.locator(`${LAST}.on`).waitFor();
  await assertAllInSight(page, "with the last computer picked");
  await page.locator('#side-view [data-view="all"]').tap();
  await page.locator('#side-view [data-view="all"].on').waitFor();

  await page.setViewportSize(FOLDED);
  await page.locator("#v-duomu .back").tap();
  await page.locator("body.mob-drawer-open #side-view").waitFor();
  const strip = await page.locator("#side-view").evaluate((el) => ({ wrap: getComputedStyle(el).flexWrap, scrolls: el.scrollWidth > el.clientWidth }));
  assert.deepEqual(strip, { wrap: "nowrap", scrolls: true });
});
