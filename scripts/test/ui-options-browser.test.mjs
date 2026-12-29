// Every filter, tab and button of a group can be seen or scrolled to, with eight
// computers, long names, larger text and any sidebar width.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { SCREENS, eachPage, launch, openApp, settle } from "./ui-invariants/crawl.mjs";
import { COMPUTERS, crowd, scaleText } from "./ui-invariants/crowded.mjs";
import { known } from "./ui-invariants/known-issues.mjs";
import { report } from "./ui-invariants/pages.mjs";

const TEXT_SCALES = [1, 1.3];

let app;
before(async () => { app = await launch({ rewrite: crowd }); });
after(async () => { await app?.close(); });

const hidden = (page, where) => page.evaluate(() => __ui.options()).then((list) => list.map((v) => ({ ...v, where })));

for (const width of [222, 268, 360]) {
  test(`the ${width}px sidebar shows every filter`, async (t) => {
    const screen = SCREENS["foldable-sidebar"];
    const { context, page } = await openApp(app, { ...screen, width: width === 360 ? 820 : screen.width, storage: { ...screen.storage, "duomu.compactSideW": width } });
    t.after(() => context.close());
    assert.equal(await page.locator('#side-view [data-view^="m:"]').count(), COMPUTERS, "one filter per computer");
    assert.equal(await page.evaluate(() => Math.round(document.querySelector(".side").getBoundingClientRect().width)), width);
    const found = [];
    for (const scale of TEXT_SCALES) {
      await scaleText(page, scale);
      await settle(page);
      found.push(...await hidden(page, `text ×${scale}`));
    }
    assert.equal(found.length, 0, `\n${report(found)}\n`);
  });
}

for (const name of ["phone", "foldable", "desktop"]) {
  test(`${name}: no page hides an option when it is crowded`, async (t) => {
    const opened = await Promise.all([1, 2, 3].map(() => openApp(app, SCREENS[name])));
    t.after(() => Promise.all(opened.map((o) => o.context.close())));
    await Promise.all(opened.map((o) => scaleText(o.page, TEXT_SCALES.at(-1))));
    const found = [];
    await eachPage(opened.map((o) => o.page), async (route, page) => { found.push(...(await hidden(page, route)).filter((v) => !known(name, v))); });
    assert.equal(found.length, 0, `\n${report(found)}\n`);
  });
}
