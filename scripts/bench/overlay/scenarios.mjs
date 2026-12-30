// Each scenario returns to the same start state, then performs one real input.
// `ready` runs in the page and must describe usable content, not a shell.
const shown = (selector) => `[...document.querySelectorAll(${JSON.stringify(selector)})].some((el) => el.getClientRects().length)`;
const tap = (selector, last = false) => async (page) => {
  const all = page.locator(selector).locator("visible=true");
  const box = await (last ? all.last() : all.first()).boundingBox();
  const x = box.x + box.width / 2, y = box.y + box.height / 2;
  if (await page.evaluate(() => matchMedia("(pointer: coarse)").matches)) await page.touchscreen.tap(x, y);
  else await page.mouse.click(x, y);
};
const point = (selector) => async (page) => {
  const box = await page.locator(selector).locator("visible=true").first().boundingBox();
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
  await page.waitForTimeout(300);
};
const go = (hash, waitFor) => async (page) => {
  await page.evaluate((h) => { document.querySelectorAll("dialog[open]").forEach((d) => d.close()); if (location.hash !== h) location.hash = h; }, hash);
  if (waitFor) await page.locator(waitFor).first().waitFor();
};
const key = (combo) => (page) => page.keyboard.press(combo);
const closeSearch = async (page) => {
  if (await page.locator("#super-search[open]").count()) await page.keyboard.press("Escape");
  if (await page.locator("#super-search[open]").count()) await page.keyboard.press("Escape");
};
const searchReady = `document.querySelector("#super-search")?.open && ${shown("#super-search-list [role=option]")}`;
const openFile = (path, ready) => ({
  reset: async (page) => {
    await go("#/collie", "#super-thread .msg")(page);
    // Closing goes back a history step, which arrives later.
    const close = page.locator("#file-view [data-fv-close]:visible");
    if (await close.count()) {
      await close.first().click();
      await page.locator("#file-view").waitFor({ state: "hidden" });
      await page.waitForTimeout(150);
    }
    await page.evaluate((p) => {
      let link = document.querySelector("#bench-file");
      if (!link) {
        link = document.createElement("a");
        link.id = "bench-file"; link.className = "fpath"; link.href = "#"; link.textContent = "bench";
        link.style.cssText = "position:fixed;left:40%;top:40%;z-index:50;padding:12px;background:#fff";
        document.querySelector("#super-thread").append(link);
      }
      link.dataset.path = p; link.dataset.fileMachine = ""; link.hidden = false;
    }, path);
  },
  act: tap("#bench-file"), ready,
  feedback: shown("#fv-name"),
});

const search = {
  "search.open": { reset: closeSearch, event: "keydown", act: key("Control+k"), ready: searchReady, feedback: `document.querySelector("#super-search")?.open` },
  "search.type": {
    reset: async (page) => {
      if (!await page.locator("#super-search[open]").count()) await page.keyboard.press("Control+k");
      await page.locator("#super-search-input").fill("cach");
      await page.locator("#super-search-list mark, #super-search-list [role=option]").first().waitFor();
    },
    settle: 700, event: "input", act: key("e"),
    ready: `${searchReady} && [...document.querySelectorAll("#super-search-list mark")].some((m) => m.textContent.toLowerCase() === "cache")`,
  },
  "search.scope-all": {
    reset: async (page) => {
      if (!await page.locator("#super-search[open]").count()) await page.keyboard.press("Control+k");
      await page.locator("#super-search-input").fill("");
      await page.locator("[data-search-scope=main]").click();
      await page.locator("#super-search-list .ss-item").first().waitFor();
    },
    act: tap("[data-search-scope=all]"), ready: shown("#super-search-list .ts-hit"),
  },
};

const files = {
  "file.md": openFile("/home/alex/code/bench-doc.md", shown("#fv-body .fv-md h3")),
  "file.code": openFile("/home/alex/code/bench-small.go", shown("#fv-body .fv-line")),
  "file.code-mid": openFile("/home/alex/code/bench-mid.go", shown("#fv-body .fv-line")),
  "file.code-large": openFile("/home/alex/code/bench-code.go", shown("#fv-body :is(.fv-line, .fv-large)")),
  "file.diff": {
    ...openFile("/home/alex/code/bench-code.go"),
    reset: async (page) => {
      const file = openFile("/home/alex/code/bench-code.go");
      if (!await page.locator("#fv-diff:visible").count()) { await file.reset(page); await file.act(page); }
      await page.locator("#fv-diff:visible").waitFor();
      if (await page.locator("#fv-diff[aria-pressed=true]").count()) await page.locator("#fv-diff").click();
    },
    act: tap("#fv-diff"), ready: shown("#fv-body :is(.fv-diff-row, .fv-diff-large)"), feedback: "",
  },
};

const PAGES = [
  ["hooks", "#/auto/hooks", "#auto-body :is(.ext-row, .ext-item, [data-ext-open], .card)"],
  ["timers", "#/auto/timers", "#auto-body .card"],
  ["memory", "#/auto/memory", "#auto-body .card, #auto-body details"],
  ["events", "#/auto/events", "#auto-body .card, #auto-body details, #auto-body .trow"],
  ["settings-general", "#/settings/general", "#v-settings .card"],
  ["settings-duomu", "#/settings/duomu", "#v-settings .card"],
  ["settings-scopes", "#/settings/scopes", "#v-settings .card"],
  ["settings-shortcuts", "#/settings/shortcuts", "#v-settings :is(.card, kbd)"],
  ["changelog", "#/changelog", "#v-changelog article, #v-changelog .card, #v-changelog h2"],
  ["machines", "#/devices/machines", "#devices-body .mc"],
  ["connect", "#/devices/connect", "#devices-body .card"],
  ["stats", "#/devices/stats", "#devices-body .tu-card, #devices-body .card, #devices-body [class^=tu-]"],
  ["workbench", "#/wb", "#v-wb :is(.wb-today-item, .wb-agenda-row)"],
  ["wb-overview", "#/wb/_/overview", "#v-wb .wb-tile"],
  ["wb-messages", "#/wb/_/messages", "#v-wb [data-conv]"],
];
const openPage = (from, hash, ready) => ({
  reset: async (page) => {
    await closeSearch(page);
    await go(from)(page);
    // A real link keeps this an ordinary tap that the router handles.
    await page.evaluate((h) => {
      let a = document.querySelector("#bench-nav");
      if (!a) {
        a = document.createElement("a"); a.id = "bench-nav"; a.textContent = "bench";
        a.style.cssText = "position:fixed;left:45%;top:2px;z-index:9999;padding:14px;background:#fff";
        document.body.append(a);
      }
      a.href = h;
    }, hash);
  },
  settle: 500, act: tap("#bench-nav"), ready: `location.hash.startsWith(${JSON.stringify(hash)}) && ${shown(ready)}`,
});
const pages = {
  ...Object.fromEntries(PAGES.map(([name, hash, ready]) => ["page." + name, openPage("#/collie", hash, ready)])),
  "page.chat": openPage("#/settings/general", "#/collie", "#super-thread .msg"),
};

const desktop = {
  ...search, ...files, ...pages,
  "side.filter": {
    reset: async (page) => { await closeSearch(page); await go("#/collie", "#super-thread .msg")(page); await page.locator("#side-search-input").fill(""); await page.locator("#side-search-input").focus(); },
    event: "input", act: key("7"), ready: `document.querySelectorAll("#side-groups mark").length > 0`,
  },
  "side.fold": {
    reset: async (page) => { await page.locator("#side-search-input").fill(""); await page.waitForTimeout(500); await page.evaluate(() => { document.querySelector("#side-groups details.proj").scrollIntoView({ block: "center" }); }); },
    point: point("#side-groups details.proj > summary h2"),
    act: async (page) => {
      await page.evaluate(() => { window.__benchOpen = document.querySelectorAll("#side-groups details[open]").length; });
      await tap("#side-groups details.proj > summary h2")(page);
    },
    ready: `document.querySelectorAll("#side-groups details[open]").length !== window.__benchOpen`,
  },
  "menu.foot": { reset: key("Escape"), point: point("#foot-more"), act: tap("#foot-more"), ready: shown("#foot-menu") },
  "menu.project": { reset: key("Escape"), act: async (page) => { await page.locator("#side-groups details.proj > summary").first().hover(); await tap("[data-proj-more]")(page); }, ready: shown("#proj-more-pop .po") },
  "menu.session": {
    reset: key("Escape"), event: "contextmenu",
    act: async (page) => { await page.locator("#side-groups .item[data-row]").locator("visible=true").nth(3).click({ button: "right" }); },
    ready: shown("#ctx .po, .ctx-menu .po, .ctx .po, [role=menu] .po, #ctx button"),
  },
  "dialog.launch": { reset: async (page) => { await page.evaluate(() => document.querySelectorAll("dialog[open]").forEach((d) => d.close())); }, settle: 1200, point: point("#new-btn"), act: tap("#new-btn"), ready: `document.querySelector("#launch")?.open` },
  "pop.connection": { reset: key("Escape"), point: point("#nav-devices"), act: tap("#nav-devices"), ready: `!!document.querySelector("#ha-pop:not([hidden]) .ha-pop-sec") || ${shown("#devices-body .card")}` },
};
const mobile = {
  ...files, ...pages,
  "search.open": { ...search["search.open"], reset: async (page) => { await closeSearch(page); await go("#/collie", "#super-thread .msg")(page); }, event: "click", act: tap("#super-search-btn") },
  "search.type": search["search.type"],
  "search.scope-all": search["search.scope-all"],
  "drawer.open": {
    reset: async (page) => { await go("#/collie", "#super-thread .msg")(page); if (await page.evaluate(() => document.body.className.includes("drawer"))) await page.keyboard.press("Escape"); },
    act: tap("#v-duomu .back"), ready: `document.querySelector("#session-sidebar").getBoundingClientRect().left > -8 && ${shown("#side-groups .item")}`,
  },
};
export const SCENARIOS = { mobile, desktop };
