// The session list skips groups far from the visible part, and the phone
// drawer moves before the page behind it is restyled.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { after, before, test } from "node:test";
import { demoDir, installDemoRoute } from "./activity-log-browser-harness.mjs";
import { DEMO_URL, launchChromium } from "./mobile-5tab-browser-harness.mjs";

let browser;
before(async () => { browser = await launchChromium(); });
after(async () => { await browser?.close(); });

async function openPage(t, viewport, touch) {
  const context = await browser.newContext({ viewport, hasTouch: touch, isMobile: touch, serviceWorkers: "block", reducedMotion: "reduce" });
  t.after(() => context.close());
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context);
  const modules = readFileSync(`${demoDir}/app-modules.js`, "utf8").replace("const state = ", "const state = window.__app = ");
  await context.route("**/app-modules.js*", (route) => route.fulfill({ contentType: "text/javascript", body: modules }));
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  const errors = [];
  page.on("pageerror", (err) => errors.push(err.message));
  await page.goto(DEMO_URL + "?clean#/collie");
  await page.locator("#super-thread .msg").first().waitFor();
  t.after(() => assert.deepEqual(errors, []));
  return page;
}

// Every open group: how far it is from the visible part, and whether it is
// marked and actually skipped.
const groups = (page) => page.evaluate(() => {
  const view = document.querySelector(".side-scroll").getBoundingClientRect();
  return [...document.querySelectorAll("#side-groups > .group[open]")].map((el) => {
    const box = el.getBoundingClientRect(), row = el.querySelector(".item");
    return {
      fold: el.dataset.fold, far: el.hasAttribute("data-far"),
      skipped: !row.checkVisibility({ contentVisibilityAuto: true }),
      away: Math.max(0, box.top - view.bottom, view.top - box.bottom),
    };
  });
});
const settled = (page) => page.waitForFunction(() => {
  const view = document.querySelector(".side-scroll").getBoundingClientRect();
  return [...document.querySelectorAll("#side-groups > .group[open]")].every((el) => {
    const box = el.getBoundingClientRect(), away = Math.max(0, box.top - view.bottom, view.top - box.bottom);
    return el.hasAttribute("data-far") === away > 600;
  });
});

test("session groups far from the visible part are skipped until they come near", async (t) => {
  const page = await openPage(t, { width: 1440, height: 420 }, false);
  // More groups than fit in the kept range, whatever the demo holds.
  const add = (n, from = 0) => page.evaluate(([n, from]) => {
    const { state, renderSide } = window.__app;
    const like = state.agents.find((a) => a.cwd && !a.hub);
    for (let i = from; i < from + n; i++) state.agents.push({ ...like, pane_id: `far${i}:p1`, workspace_id: `far${i}`, name: `far-${i}`, topic: `Far ${i}`, status: "idle", cwd: `/home/alex/code/far-${String(i).padStart(2, "0")}`, git: null });
    renderSide();
  }, [n, from]);
  await add(30);
  await settled(page);
  const top = await groups(page);
  assert.ok(top.some((g) => g.far) && top.some((g) => !g.far));
  for (const g of top) {
    assert.equal(g.skipped, g.far, `${g.fold}: only marked groups are skipped`);
    if (!g.away) assert.equal(g.far, false, `${g.fold}: a visible group is never marked`);
  }

  // Groups drawn later are watched too, and the marks follow the scrolling.
  await add(5, 30);
  await settled(page);
  await page.evaluate(() => { const box = document.querySelector(".side-scroll"); box.scrollTop = box.scrollHeight; });
  await settled(page);
  const end = await groups(page);
  assert.equal(end[0].far, true);
  assert.equal(end.at(-1).far, false);

  // A skipped row can still be reached from the keyboard.
  await page.evaluate(() => document.querySelector("#side-groups > .group[open] .item").focus());
  await settled(page);
  const first = (await groups(page))[0];
  assert.equal(first.far, false);
  assert.equal(first.away, 0);
});

test("the phone drawer blocks the page behind it only while it is open", async (t) => {
  const page = await openPage(t, { width: 390, height: 844 }, true);
  const inert = () => page.evaluate(() => document.querySelector(".main").inert);
  const waitInert = (want) => page.waitForFunction((want) => document.querySelector(".main").inert === want, want);
  const opener = page.locator("#v-duomu .d-head .back");

  const during = await page.evaluate(() => {
    document.querySelector("#v-duomu .d-head .back").click();
    return { open: document.body.classList.contains("mob-drawer-open"), scrim: !document.querySelector("#mob-drawer-scrim").hidden, inert: document.querySelector(".main").inert };
  });
  assert.deepEqual(during, { open: true, scrim: true, inert: false }, "the drawer opens before the page is restyled");
  await waitInert(true);
  await page.locator("#mob-drawer-close").click();
  await waitInert(false);
  await page.waitForFunction(() => document.activeElement === document.querySelector("#v-duomu .d-head .back"));

  // Closing before the page was blocked, and reopening before it was released.
  await page.evaluate(() => { window.__app.openMobileDrawer(); window.__app.closeMobileDrawer(); });
  await page.waitForTimeout(200);
  assert.equal(await inert(), false);
  await opener.click();
  await waitInert(true);
  await page.evaluate(() => { window.__app.closeMobileDrawer(); window.__app.openMobileDrawer(); });
  await page.waitForTimeout(200);
  assert.equal(await inert(), true);
  await page.evaluate(() => { location.hash = "#/tasks"; });
  await waitInert(false);
});
