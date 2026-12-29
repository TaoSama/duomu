// The checks every page must pass, shared by the per-screen test files.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { SCREENS, eachPage, kind, launch, openApp, opened, pullDown, visit } from "./crawl.mjs";
import { KNOWN_ISSUES } from "./known-issues.mjs";

const TABS = 3;
const MIN_PAGES = 40; // The crawl itself broke if it finds fewer.
const MIN_VIEWS = 6;
const MIN_CHARS = 8; // Less readable text than an empty state's one line.

// Fails on every new problem, and on every exemption whose problem is gone.
export function judge(screen, found, check = "pages", known = KNOWN_ISSUES) {
  const mine = known.filter((k) => k.screen === screen && (k.check || "pages") === check);
  const matches = (k, v) => k.rule === v.rule && k.el === v.el && k.where.includes(v.where);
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

// Everything wrong with the page that `route` opened.
export async function inspect(page, route, screen) {
  const found = await page.evaluate(() => __ui.audit());
  const shown = await ink(page);
  if (!opened(route, shown, screen)) found.push({ rule: "not-opened", el: route, detail: `shows ${shown.el || "nothing"} at ${shown.hash}` });
  if (shown.chars < MIN_CHARS) found.push({ rule: "blank", el: shown.el || "no view", detail: `${shown.chars} characters below the header` });
  return { shown, found: found.map((v) => ({ ...v, where: kind(route) })) };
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
    assert.ok(pages.length >= MIN_PAGES && views.size >= MIN_VIEWS, `the crawl found only ${pages.length} pages in ${views.size} views`);
    found.push(...tabsOpen.flatMap((o) => o.errors).map((detail) => ({ rule: "page-error", el: detail.split("\n")[0], detail, where: "any page" })));
    judge(screen, found);
  });
}
