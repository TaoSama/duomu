// The checks every page must pass, shared by the per-screen test files.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { SCREENS, eachPage, launch, openApp, pullDown, visit } from "./crawl.mjs";
import { KNOWN_ISSUES } from "./known-issues.mjs";

const TABS = 3;
const MIN_PAGES = 40; // The crawl itself broke if it finds fewer.
const MIN_VIEWS = 6;
const MIN_CHARS = 8; // Less readable text than an empty state's one line.

const known = (screen, v) => KNOWN_ISSUES.some((k) => k.screen === screen && k.rule === v.rule && k.el === v.el);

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

export function pageSuite(screen, { switching = false } = {}) {
  let app;
  before(async () => { app = await launch(); });
  after(async () => { await app?.close(); });

  test(`${screen}: no page overlaps, clips, squeezes or loses its content`, async (t) => {
    const opened = await Promise.all(Array.from({ length: TABS }, () => openApp(app, SCREENS[screen])));
    t.after(() => Promise.all(opened.map((o) => o.context.close())));
    const tabs = opened.map((o) => o.page);
    const found = [], views = new Map();
    const ink = (page) => page.evaluate(() => ({ ...__ui.ink(), hash: location.hash }));
    const pages = await eachPage(tabs, async (route, page) => {
      const problems = await page.evaluate(() => __ui.audit());
      found.push(...problems.map((v) => ({ ...v, where: route })));
      const shown = await ink(page);
      if (shown.chars < MIN_CHARS) found.push({ rule: "blank", el: shown.el, detail: `${shown.chars} characters on the screen`, where: route });
      if (views.has(shown.el)) return;
      views.set(shown.el, { route, chars: shown.chars });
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
    assert.deepEqual([...new Set(opened.flatMap((o) => o.errors))], [], "page errors");
    const open = found.filter((v) => !known(screen, v));
    assert.equal(open.length, 0, `\n${report(open)}\n`);
  });
}
