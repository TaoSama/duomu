// The checks every page must pass, shared by the per-screen test files.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { SCREENS, eachPage, kind, launch, load, openApp, opened, pullDown, settle, visit } from "./crawl.mjs";
import { pinnedOnly } from "./pinned.mjs";
import { EVERY_PAGE, KNOWN_ISSUES } from "./known-issues.mjs";

const TABS = 3;
const MIN_PAGES = 40; // The crawl itself broke if it finds fewer.
const MIN_VIEWS = 6;
const MIN_OPENERS = 50;
const MIN_OPENED = 0.9; // Some depend on the time of day or on where the page came from.
const MIN_CHARS = 8; // Less readable text than an empty state's one line.

// Fails on every new problem, and on every exemption whose problem is gone.
export function judge(screen, found, check = "pages", known = KNOWN_ISSUES) {
  const mine = known.filter((k) => k.screen === screen && (k.check || "pages") === check);
  const matches = (k, v) => k.rule === v.rule && k.el === v.el && (k.where === EVERY_PAGE || k.where.includes(v.where));
  const open = found.filter((v) => !mine.some((k) => matches(k, v)));
  assert.equal(open.length, 0, `\n${report(open)}\n`);
  const fixed = mine.filter((k) => !found.some((v) => matches(k, v)));
  assert.deepEqual(fixed.map((k) => `${k.rule} ${k.el}`), [], "no longer broken: delete these lines from ui-invariants/known-issues.mjs");
}

// One line per broken element, however many pages show it.
export function report(found) {
  const groups = new Map();
  for (const { where, ...v } of found) {
    const key = `${v.rule}  ${v.el}`;
    if (!groups.has(key)) groups.set(key, { detail: v.detail, where: [] });
    groups.get(key).where.push(where);
  }
  return [...groups].map(([key, g]) => `${key}\n    ${g.detail}\n    on ${[...new Set(g.where)].slice(0, 4).join(", ")}${g.where.length > 4 ? ` and ${g.where.length - 4} more` : ""}`).join("\n");
}

// Every view after every other one: a b a c a, b c b, ...
const switches = (list) => list.map((a, i) => [a, ...list.slice(i + 1).flatMap((b) => [b, a])]);

const ink = (page) => page.evaluate(() => ({ ...__ui.ink(), hash: location.hash }));

// Whether `route` opened its page and the page shows something.
export async function reached(page, route, screen) {
  const shown = await ink(page), found = [];
  if (!opened(route, shown, screen)) found.push({ rule: "not-opened", el: route, detail: `shows ${shown.el || "nothing"} at ${shown.hash}` });
  if (shown.chars < MIN_CHARS) found.push({ rule: "blank", el: shown.el || "no view", detail: `${shown.chars} characters below the header` });
  return { shown, found: found.map((v) => ({ ...v, where: kind(route) })) };
}

// Everything wrong with the page that `route` opened.
export async function inspect(page, route, screen) {
  const audit = await page.evaluate(() => __ui.audit());
  const { shown, found } = await reached(page, route, screen);
  return { shown, found: [...audit.map((v) => ({ ...v, where: kind(route) })), ...found] };
}

// Ends a walk over all pages: it found them all, none logged an error, nothing is broken.
export function finish(screen, pages, tabs, found, check) {
  assert.ok(pages.length >= MIN_PAGES, `the crawl found only ${pages.length} pages`);
  const errors = tabs.flatMap((o) => o.errors).map((detail) => ({ rule: "page-error", el: detail.split("\n")[0], detail, where: "any page" }));
  judge(screen, [...found, ...errors], check);
}

export function pageSuite(screen, { switching = false } = {}) {
  let app;
  before(async () => { app = await launch(); });
  after(async () => { await app?.close(); });

  test(`${screen}: no page overlaps, clips, squeezes or loses its content`, async (t) => {
    const tabsOpen = await Promise.all(Array.from({ length: TABS }, () => openApp(app, SCREENS[screen])));
    t.after(() => Promise.all(tabsOpen.map((o) => o.context.close())));
    const tabs = tabsOpen.map((o) => o.page);
    const found = [], views = new Map();
    const pages = await eachPage(tabs, async (route, page) => {
      const { shown, found: problems } = await inspect(page, route, screen);
      found.push(...problems);
      if (views.has(shown.el)) return;
      views.set(shown.el, { route: shown.hash, chars: shown.chars });
      if (!SCREENS[screen].touch) return;
      await pullDown(page);
      const pulled = await ink(page);
      if (pulled.hash !== shown.hash || pulled.chars < shown.chars / 4) found.push({ rule: "blank-after-pull", el: shown.el, detail: `${shown.chars} → ${pulled.chars} characters, now at ${pulled.hash}`, where: route });
    });
    const walks = switching ? switches([...views.keys()].sort()) : [];
    await Promise.all(tabs.map(async (page, tab) => {
      for (let i = tab; i < walks.length; i += tabs.length) {
        let from = "";
        for (const el of walks[i]) {
          const to = views.get(el);
          await visit(page, to.route);
          const shown = await ink(page);
          if (shown.chars < Math.min(MIN_CHARS, to.chars)) found.push({ rule: "blank-after-switch", el, detail: `${shown.chars} characters`, where: `${from} → ${to.route}` });
          from = to.route;
        }
      }
    }));
    assert.ok(views.size >= MIN_VIEWS, `the crawl found only ${views.size} views`);
    finish(screen, pages, tabsOpen, found);
  });
}

// Opens every menu, tray and folded section once, on the first page that has it, and
// checks where taps land while it is open.
export function menuSuite(screen) {
  test(`${screen}: no touch area covers its neighbour in anything that opens`, async (t) => {
    const app = await launch();
    t.after(() => app.close());
    const tabs = await Promise.all(Array.from({ length: TABS }, () => openApp(app, SCREENS[screen])));
    const found = [], byPage = new Map();
    const pages = await eachPage(tabs.map((o) => o.page), async (route, page) => { byPage.set(route, await page.evaluate(() => __ui.openers())); });
    const seen = new Set();
    const jobs = pages.flatMap((route) => byPage.get(route).filter((el) => !seen.has(el) && seen.add(el)).map((el) => ({ route, el })));
    assert.ok(jobs.length >= MIN_OPENERS, `found only ${jobs.length} things to open`);
    let opened = 0;
    await Promise.all(tabs.map(async ({ page }, tab) => {
      for (let i = tab; i < jobs.length; i += tabs.length) {
        const { route, el } = jobs[i];
        await load(page, route, app.origin);
        if (!await page.evaluate((which) => __ui.open(which), el)) continue;
        opened++;
        await settle(page);
        found.push(...(await page.evaluate(() => __ui.taps())).map((v) => ({ ...v, where: `${kind(route)} with ${el} open` })));
      }
    }));
    t.diagnostic(`opened ${opened} of ${jobs.length}`);
    assert.ok(opened >= jobs.length * MIN_OPENED, `opened only ${opened} of ${jobs.length}`);
    finish(screen, pages, tabs, found, "menus");
  });

  // Rows of nothing but pinned messages have a style of their own.
  test(`${screen}: each pinned message in the tray is restored by its own button`, async (t) => {
    const app = await launch({ rewrite: pinnedOnly });
    t.after(() => app.close());
    const { page, errors } = await openApp(app, SCREENS[screen]);
    await page.locator(".pin-only [data-toggle-pending]").click();
    await settle(page);
    assert.equal(await page.locator("#pending-list .pending-item.is-pin").count(), 2);
    const found = (await page.evaluate(() => __ui.taps())).map((v) => ({ ...v, where: "#/collie with the tray open" }));
    judge(screen, found, "tray");
    assert.deepEqual(errors, []);
  });
}
