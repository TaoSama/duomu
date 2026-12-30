// Typing in the sidebar search draws the part on screen first and complete, and
// the rest of the list in short pieces after that. Folding a project changes that
// project only.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { after, before, test } from "node:test";
import { demoDir, installDemoRoute } from "./activity-log-browser-harness.mjs";
import { DEMO_URL, launchChromium } from "./mobile-5tab-browser-harness.mjs";

let browser;
before(async () => { browser = await launchChromium(); });
after(async () => { await browser?.close(); });

const VIEWPORTS = { desktop: { width: 1440, height: 420 }, phone: { width: 390, height: 844 }, unfolded: { width: 800, height: 720 } };

async function openSidebar(t, name) {
  const touch = name !== "desktop";
  const context = await browser.newContext({ viewport: VIEWPORTS[name], isMobile: touch, hasTouch: touch, serviceWorkers: "block", reducedMotion: "reduce" });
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
  if (name === "phone") await page.evaluate(() => window.__app.openMobileDrawer());
  if (name === "unfolded" && !await page.locator("#side-groups").isVisible()) await page.locator(".sidebar-toggle:visible").first().click();
  await page.locator("#side-groups .item[data-row]").first().waitFor();
  // The lists of the other computers arrive a little later.
  await page.evaluate(() => new Promise((done) => {
    const box = document.querySelector("#side-groups");
    let timer = setTimeout(done, 600);
    new MutationObserver(() => { clearTimeout(timer); timer = setTimeout(done, 600); }).observe(box, { subtree: true, childList: true });
  }));
  await page.evaluate(() => {
    const box = document.querySelector("#side-groups"), view = box.closest(".side-scroll"), input = document.querySelector("#side-search-input");
    window.__side = {
      box, view,
      type(text) { input.value = text; input.dispatchEvent(new Event("input", { bubbles: true })); },
      frame: () => new Promise((done) => requestAnimationFrame(() => setTimeout(done))),
      async rest() { do await window.__side.frame(); while (box.style.height); },
      // Everything in the list: what it says, whether it is open, where it is.
      all: () => [...box.querySelectorAll("summary, li, .empty-hint")].filter((el) => el.checkVisibility()).map((el) => [el.textContent.trim().slice(0, 60), !!el.parentElement.open, Math.round(el.getBoundingClientRect().top), Math.round(el.getBoundingClientRect().height)].join("|")),
      shown: () => window.__side.all().filter((row) => Number(row.split("|").at(-2)) < view.getBoundingClientRect().bottom),
      // The same list drawn from nothing.
      fresh() { box.innerHTML = box._groupsSig = box._emptySig = ""; window.__app.renderSessions(); return window.__side.all(); },
    };
  });
  return page;
}

for (const name of Object.keys(VIEWPORTS)) {
  test(`${name}: a typed search shows its first screen complete, then the whole list, and the scrollbar moves once`, async (t) => {
    const page = await openSidebar(t, name);
    let split = 0;
    for (const text of ["7", "7", "a", "api", "ap", "", "worktree", "zzzz-none", "a", ""]) {
      const seen = await page.evaluate(async (text) => {
        const side = window.__side, height = Math.max(side.view.scrollHeight, side.view.clientHeight + 1);
        side.type(text);
        const first = { shown: side.shown(), height: side.view.scrollHeight, partial: side.box.style.height !== "", cut: side.view.getBoundingClientRect().bottom - side.box.getBoundingClientRect().bottom };
        await side.rest();
        const then = { all: side.all(), shown: side.shown(), style: side.box.getAttribute("style") || "", top: side.view.scrollTop };
        return { height, first, then, fresh: side.fresh() };
      }, text);
      if (seen.first.partial) {
        split++;
        assert.ok(seen.first.cut <= 0.5, `"${text}": rows are cut off ${seen.first.cut}px above the end of the sidebar`);
        assert.equal(seen.first.height, seen.height, `"${text}": the scrollbar waits for the whole list, which can be scrolled at once`);
      }
      assert.ok(seen.first.shown.length, `"${text}": something is shown at once`);
      assert.deepEqual(seen.first.shown, seen.then.shown, `"${text}": what is on screen does not change again`);
      assert.deepEqual(seen.then.all, seen.fresh, `"${text}": the whole list, in order`);
      assert.equal(seen.then.style, "");
      assert.equal(seen.then.top, 0);
    }
    assert.ok(split >= 2, `the list was drawn in two steps ${split} times`);
  });
}

test("typing again, clearing, folding or scrolling before the rest is drawn leaves nothing out", async (t) => {
  const page = await openSidebar(t, "desktop");
  const cases = {
    "types on": (side) => { side.type("a"); side.type("ap"); },
    "clears": (side) => { side.type("a"); document.querySelector("#side-search-clear").click(); },
    "folds": (side) => { side.type("a"); side.box.querySelector("details.proj > summary").click(); },
    "gets an update": (side) => { side.type("a"); window.__app.renderSessions(); },
    "scrolls": (side) => { side.type("7"); window.__app.renderSessions(); side.type(""); side.view.scrollTop = side.view.scrollHeight; side.at = side.view.scrollTop; },
  };
  for (const [name, act] of Object.entries(cases)) {
    const seen = await page.evaluate(async (act) => {
      const side = window.__side;
      side.type("");
      await side.rest();
      new Function("side", "return (" + act + ")(side)")(side);
      await side.rest();
      const all = side.all(), moved = side.view.scrollTop - side.at;
      side.view.scrollTop = 0;
      await side.rest();
      const top = side.all();
      return { count: all.length, top, fresh: side.fresh(), style: side.box.getAttribute("style") || "", moved };
    }, act.toString());
    assert.deepEqual(seen.top, seen.fresh, name);
    assert.equal(seen.style, "", name);
    assert.ok(seen.count > 3, name);
    if (name === "scrolls") assert.equal(seen.moved, 0, "it stays where it was scrolled to");
  }
  // Scrolled down already: the whole list is drawn at once, as before.
  assert.equal(await page.evaluate(async () => {
    const side = window.__side;
    side.type(""); await side.rest();
    side.view.scrollTop = 500;
    side.type("a");
    return side.box.style.height;
  }), "");
});

test("scrolling before the rest is drawn shows no row of the old list", async (t) => {
  const page = await openSidebar(t, "desktop");
  const seen = await page.evaluate(async () => {
    const side = window.__side;
    side.type("7"); await side.rest();
    side.type("");
    const partial = side.box.style.height !== "";
    side.view.scrollTop = 100;
    const shown = await new Promise((done) => requestAnimationFrame(() => done(side.all())));
    return { partial, shown, top: side.view.scrollTop, fresh: side.fresh() };
  });
  assert.equal(seen.partial, true);
  assert.equal(seen.top, 100);
  assert.deepEqual(seen.shown, seen.fresh);
});

test("a swipe right after typing scrolls, even when the list was short", async (t) => {
  const page = await openSidebar(t, "phone");
  const cdp = await page.context().newCDPSession(page);
  const before = await page.evaluate(async () => {
    const side = window.__side;
    side.type("7"); await side.rest();
    const short = side.view.scrollHeight === side.view.clientHeight;
    // The rest waits long enough for the whole swipe.
    window.__setTimeout = window.setTimeout;
    window.setTimeout = (fn, ms, ...args) => window.__setTimeout(fn, ms === 200 ? 5000 : ms, ...args);
    side.type("a"); await side.frame();
    return { short, partial: side.box.style.height !== "" };
  });
  assert.deepEqual(before, { short: true, partial: true });
  await cdp.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [{ x: 150, y: 600 }] });
  for (let y = 580; y >= 300; y -= 20) {
    await cdp.send("Input.dispatchTouchEvent", { type: "touchMove", touchPoints: [{ x: 150, y }] });
    await page.evaluate(() => window.__side.frame());
  }
  await cdp.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
  const seen = await page.evaluate(() => ({ top: window.__side.view.scrollTop, all: window.__side.all(), fresh: window.__side.fresh() }));
  assert.ok(seen.top > 200, `scrolled ${seen.top}px`);
  assert.deepEqual(seen.all, seen.fresh);
});

test("the rest is drawn in pieces, and a key pressed between two of them starts over", async (t) => {
  const page = await openSidebar(t, "desktop");
  const seen = await page.evaluate(async () => {
    const side = window.__side, now = performance.now;
    side.type("7"); await side.rest();
    // Every look at the clock takes a second: each piece is as short as it gets.
    let clock = 0;
    performance.now = () => clock += 1000;
    side.type("");
    // Each piece is its own task, and this hears of every one however long a frame takes.
    const sizes = [], pieces = new MutationObserver(() => sizes.push(side.box.querySelectorAll("li").length));
    pieces.observe(side.box, { subtree: true, childList: true });
    await side.rest();
    pieces.disconnect();
    const whole = side.all();
    side.type("7"); await side.rest();
    side.type("");
    await new Promise((done) => new MutationObserver((_, piece) => { piece.disconnect(); done(); }).observe(side.box, { subtree: true, childList: true }));
    const partial = side.box.style.height !== "";
    side.type("a"); await side.rest();
    performance.now = now;
    const next = side.all(), fresh = side.fresh();
    side.type(""); await side.rest();
    return { sizes, partial, next, fresh, whole, wholeFresh: side.fresh() };
  });
  assert.ok(new Set(seen.sizes).size > 2, `the list grew like this: ${seen.sizes}`);
  assert.equal(seen.partial, true);
  assert.deepEqual(seen.next, seen.fresh);
  assert.deepEqual(seen.whole, seen.wholeFresh);
});

test("while selecting, select all right after typing picks every match", async (t) => {
  for (const name of ["desktop", "phone"]) {
    const page = await openSidebar(t, name);
    const seen = await page.evaluate(async () => {
      const side = window.__side, picked = () => [...side.box.querySelectorAll('.item[data-pick="1"]')].filter((el) => el.checkVisibility()).map((el) => el.dataset.row);
      side.type("7"); await side.rest();
      document.querySelector("#side-select-btn").click();
      side.type("a");
      document.querySelector('#side-select-bar [data-sel="all"]').click();
      const first = picked();
      await side.rest();
      const matches = [...side.box.querySelectorAll(".item[data-pick]")].filter((el) => el.checkVisibility()).map((el) => el.dataset.row);
      return { first, then: picked(), matches };
    });
    assert.ok(seen.matches.length > 5, `${name}: ${seen.matches.length} matches`);
    assert.deepEqual(seen.first, seen.matches, name);
    assert.deepEqual(seen.then, seen.matches, name);
  }
});

test("a screen reader finds every result of a typed search", async (t) => {
  const page = await openSidebar(t, "desktop");
  await page.evaluate(async () => { window.__side.type("a"); await window.__side.rest(); });
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("DOM.enable");
  await cdp.send("Accessibility.enable");
  await page.evaluate(() => document.querySelectorAll("#side-groups .item[data-row]").forEach((row) => row.toggleAttribute("data-shown", row.checkVisibility())));
  const { nodes } = await cdp.send("Accessibility.getFullAXTree");
  const exposed = new Set(nodes.filter((node) => !node.ignored).map((node) => node.backendDOMNodeId));
  const { root } = await cdp.send("DOM.getDocument");
  const { nodeIds } = await cdp.send("DOM.querySelectorAll", { nodeId: root.nodeId, selector: "[data-shown]" });
  assert.ok(nodeIds.length > 10);
  for (const nodeId of nodeIds) assert.ok(exposed.has((await cdp.send("DOM.describeNode", { nodeId })).node.backendNodeId));
});

test("folding a project redraws nothing else, and the next full render agrees with it", async (t) => {
  for (const name of ["desktop", "phone"]) {
    const page = await openSidebar(t, name);
    const seen = await page.evaluate(async () => {
      const side = window.__side, out = [];
      const nested = side.box.querySelector(".has-projects > details.proj"), top = side.box.querySelector(":scope > details.proj");
      for (const det of [top, nested].filter(Boolean)) {
        for (let turn = 0; turn < 2; turn++) {
          const changes = [], watch = new MutationObserver((list) => changes.push(...list));
          watch.observe(side.box, { subtree: true, childList: true, attributes: true, characterData: true });
          const was = det.open;
          det.querySelector("summary").click();
          changes.push(...watch.takeRecords());
          const other = changes.filter((c) => !(c.target === det && c.attributeName === "open")).length;
          const all = side.all(), saved = window.__app.sideFold[det.dataset.fold] || false;
          window.__app.renderSessions();
          changes.length = 0;
          changes.push(...watch.takeRecords());
          watch.disconnect();
          out.push({ flipped: det.open !== was, other, saved: saved === was, redrawn: changes.length, same: JSON.stringify(all) === JSON.stringify(side.all()), focus: document.activeElement === det.firstElementChild });
        }
      }
      return out;
    });
    assert.ok(seen.length >= 2, name);
    for (const turn of seen) assert.deepEqual(turn, { flipped: true, other: 0, saved: true, redrawn: 0, same: true, focus: true }, name);

    // A fold made while searching ends with the search.
    const back = await page.evaluate(async () => {
      const side = window.__side;
      side.type("a"); await side.rest();
      side.box.querySelector(":scope > details.proj > summary").click();
      side.type(""); await side.rest();
      return { after: side.all(), fresh: side.fresh() };
    });
    assert.deepEqual(back.after, back.fresh, name);
  }
});

test("a click without an on-screen keyboard does not search the page for an open picker", async (t) => {
  const page = await openSidebar(t, "desktop");
  const asked = await page.evaluate(async () => {
    const list = [], ask = document.querySelector;
    document.querySelector = function (selector) { list.push(selector); return ask.call(this, selector); };
    document.querySelector("#side-search-input").focus();
    document.querySelector("#side-select-btn").click();
    await new Promise((done) => setTimeout(done, 50));
    delete document.querySelector;
    return list;
  });
  assert.ok(asked.length);
  assert.deepEqual(asked.filter((selector) => selector.includes(".pick-pop")), []);
});
