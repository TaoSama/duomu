// What nobody can see costs nothing: a "running" ring out of sight does not
// animate, and the icons of a hidden action bar are not laid out. Both come
// back the moment they show.
import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";
import { DEMO_URL, launchChromium } from "./mobile-5tab-browser-harness.mjs";

let browser;
before(async () => { browser = await launchChromium(); });
after(async () => { await browser?.close(); });

async function openPage(t) {
  const context = await browser.newContext({ viewport: { width: 1440, height: 600 }, serviceWorkers: "block", reducedMotion: "no-preference" });
  t.after(() => context.close());
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context);
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  await page.goto(DEMO_URL + "?clean#/collie");
  await page.locator("#super-thread .msg-acts").first().waitFor({ state: "attached" });
  return page;
}

test("a running ring starts to spin once it comes into sight, and is not cut off there", async (t) => {
  const page = await openPage(t);
  await page.evaluate(() => {
    const strip = document.createElement("div");
    strip.id = "zz-strip";
    strip.style.cssText = "position: fixed; top: 100px; left: 300px; width: 200px; height: 40px; overflow-x: auto; white-space: nowrap; z-index: 9; background: var(--bg)";
    strip.innerHTML = Array.from({ length: 200 }, () => `<span class="dot working" style="display: inline-block; margin: 14px"></span>`).join("");
    document.body.append(strip);
  });
  const spinning = () => page.evaluate(() => [...document.querySelectorAll("#zz-strip .dot")].map((dot) => dot.getAnimations({ subtree: true }).length > 0));
  await page.waitForFunction(() => !document.querySelector("#zz-strip .dot:last-child").getAnimations({ subtree: true }).length);
  const start = await spinning();
  assert.equal(start[0], true);
  assert.ok(start.filter(Boolean).length < 120, `${start.filter(Boolean).length} of 200 spin`); // browsers keep a screen or so ready
  await page.evaluate(() => { document.querySelector("#zz-strip").scrollLeft = 1e5; });
  await page.waitForFunction(() => document.querySelector("#zz-strip .dot:last-child").getAnimations({ subtree: true }).length);

  const shot = async () => {
    await page.evaluate(() => { for (const a of document.querySelector("#zz-strip .dot:last-child").getAnimations({ subtree: true })) { a.pause(); a.currentTime = 200; } });
    return page.locator("#zz-strip").screenshot();
  };
  await page.addStyleTag({ content: "#zz-strip .dot:not(:last-child) { visibility: hidden; }" });
  const drawn = await shot();
  await page.addStyleTag({ content: "#zz-strip .dot { content-visibility: visible !important; }" });
  assert.ok(drawn.equals(await shot()), "the ring outside the dot is whole");
});

test("a hidden action bar keeps its buttons but not its icons until it shows", async (t) => {
  const page = await openPage(t);
  const state = (row, bar) => page.locator(row).first().evaluate((node, bar) => {
    const acts = node.querySelector(bar), buttons = [...acts.querySelectorAll("button")].filter((button) => button.offsetWidth);
    return {
      shown: getComputedStyle(acts).opacity !== "0",
      buttons: buttons.map((button) => [button.offsetWidth, button.offsetHeight].join("x")).join(),
      icons: buttons.filter((button) => button.querySelector("svg")?.getClientRects().length).length, of: buttons.length,
    };
  }, bar);
  for (const [row, bar] of [["#super-thread .say:has(.msg-acts)", ".msg-acts"], ["#super-thread .mine:has(.msg-acts)", ".msg-acts"], ["#side-groups .srow:has(.row-acts):not(:has(.item.active))", ".row-acts"]]) {
    await page.locator(row).first().scrollIntoViewIfNeeded();
    await page.mouse.move(720, 2);
    await page.waitForFunction(([row, bar]) => getComputedStyle(document.querySelector(row).querySelector(bar)).opacity === "0", [row, bar]);
    await page.waitForTimeout(200);
    const hidden = await state(row, bar);
    assert.equal(hidden.icons, 0, `${row}: hidden icons have no boxes`);
    assert.ok(hidden.of > 0, "buttons stay for the keyboard and screen readers");
    await page.locator(row).first().hover();
    const hovered = await state(row, bar);
    assert.equal(hovered.icons, hovered.of, `${row}: every icon is there on hover`);
    assert.equal(hovered.buttons, hidden.buttons, "and nothing changed size");
    await page.mouse.move(720, 2);
    await page.waitForTimeout(300);
    await page.locator(row).first().locator(bar + " button").first().focus();
    const focused = await state(row, bar);
    assert.equal(focused.icons, focused.of, `${row}: and on keyboard focus`);
    await page.evaluate(() => document.activeElement.blur());
  }
});

test("whatever shows an action bar shows its icons", () => {
  const web = new URL("../../web/", import.meta.url);
  let shows = 0;
  for (const name of readdirSync(web).filter((name) => name.endsWith(".css"))) {
    const css = readFileSync(new URL(name, web), "utf8").replace(/\/\*[\s\S]*?\*\//g, "");
    for (const [, selector, body] of css.matchAll(/([^{}]+)\{([^{}]*)\}/g)) {
      if (!/\.(?:msg|row)-acts(?![\w-])[^,]*$/.test(selector.trim()) || !/opacity:\s*1\b/.test(body)) continue;
      shows++;
      assert.match(body, /--acts-icon:\s*block/, `${name}: ${selector.trim()}`);
    }
  }
  assert.ok(shows >= 8, `${shows} rules`);
});
