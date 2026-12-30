// Layout of 定时, 记忆, 电脑 and the pages of 接入: contents come first, rows
// that fit keep one line, and small links take a whole finger.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const HIT_MIN = 44;

let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const { chromium } = createRequire(import.meta.url)(playwright);
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await chromium.launch(options);
});
after(async () => { await browser?.close(); });

async function openAt(t, hash, { width = 360, height = 800, lang = "zh", setup, reducedMotion = "reduce" } = {}) {
  const touch = width <= 1000;
  const context = await browser.newContext({
    viewport: { width, height }, hasTouch: touch, isMobile: touch,
    locale: lang === "en" ? "en-US" : "zh-CN", serviceWorkers: "block", reducedMotion,
  });
  t.after(() => context.close());
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context);
  await context.addInitScript((value) => localStorage.setItem("duomu.lang", JSON.stringify(value)), lang);
  await setup?.(context);
  const page = await context.newPage();
  page.setDefaultTimeout(6000);
  await page.goto("http://collie-test.local/" + hash, { waitUntil: "load" });
  return page;
}

// The selectors in page order, top to bottom.
const inOrder = (page, selectors) => page.evaluate((list) => {
  const tops = list.map((selector) => document.querySelector(selector).getBoundingClientRect().top);
  return tops.every((top, i) => !i || top > tops[i - 1]);
}, selectors);
const middles = (locator) => locator.evaluateAll((nodes) => nodes.map((node) => {
  const box = node.getBoundingClientRect();
  return box.top + box.height / 2;
}));
const oneLine = (values) => Math.max(...values) - Math.min(...values) <= 2;
// Finds the node as it measures: these pages redraw, and one held from before has no size.
const hitHeight = (page, selector) => page.evaluate((query) => {
  const node = document.querySelector(query), after = getComputedStyle(node, "::after");
  return node.getBoundingClientRect().height - parseFloat(after.top) - parseFloat(after.bottom);
}, selector);

test("timers lead with the list, and Edit brings the form into view", async (t) => {
  for (const width of [360, 1440]) {
    const page = await openAt(t, "#/wb/_/timers", { width });
    await page.locator("[data-edit-timer]").first().waitFor();
    assert.ok(await inOrder(page, ["#auto-body > .panel-intro", ".tm-filter-bar", "[data-edit-timer]", "#timer-form"]));
    await page.locator("[data-edit-timer]").first().click();
    await page.waitForFunction(() => {
      const box = document.querySelector("#timer-form textarea").getBoundingClientRect();
      return box.top > 0 && box.bottom < innerHeight;
    });
    assert.ok(await page.locator("#timer-form").getAttribute("data-edit-id"));
  }
});

// Answers are changed from the first request on, since pages are fetched ahead.
const openWith = (t, hash, lang, rewrite, options = {}) => openAt(t, hash, { ...options, lang, setup: (context) => context.addInitScript((source) => {
  const change = new Function("path", "data", source);
  const wrap = (answer) => async (input, init) => {
    const res = await answer(input, init);
    const { pathname } = new URL(typeof input === "string" ? input : input.url, location.href);
    if (!["/api/super/timers", "/api/super/memory"].includes(pathname) || (init?.method || "GET") !== "GET") return res;
    return Response.json(change(pathname, await res.json()), { status: res.status });
  };
  let current = wrap(window.fetch.bind(window));
  Object.defineProperty(window, "fetch", { configurable: true, get: () => current, set: (answer) => { current = wrap(answer); } });
}, rewrite) });
const switchTo = async (page, lang, sample) => {
  await page.evaluate((value) => globalThis.DuomuI18n.setLang(value), lang);
  await page.waitForFunction(([selector, text]) => document.querySelector(selector)?.textContent.trim() === text, sample);
};
const fitsWidth = (page) => page.evaluate(() => {
  const body = document.querySelector("#auto-body");
  return body.scrollWidth <= body.clientWidth && document.documentElement.scrollWidth <= innerWidth;
});
const NEW_TIMER = { zh: "新建定时", en: "New Timer" };
const other = (lang) => lang === "zh" ? "en" : "zh";

test("New timer above the list goes to an empty form, in either language", async (t) => {
  for (const lang of ["zh", "en"]) {
    const page = await openAt(t, "#/wb/_/timers", { lang });
    const button = page.locator("[data-new-timer]");
    for (const now of [lang, other(lang)]) {
      if (now !== lang) await switchTo(page, now, ["[data-new-timer]", NEW_TIMER[now]]);
      await button.waitFor();
      assert.equal((await button.textContent()).trim(), NEW_TIMER[now]);
      assert.ok(await inOrder(page, [".tm-filter-seg", ".row.tm-card", "#timer-form"]));
      assert.ok((await button.boundingBox()).y < (await page.locator(".row.tm-card").first().boundingBox()).y);
      assert.ok(await hitHeight(page, "[data-new-timer]") >= HIT_MIN);
      assert.ok(await fitsWidth(page), now);
    }
    // An edit left open gives way; a new timer half typed does not.
    await page.locator("[data-edit-timer]").first().click();
    assert.ok(await page.locator("#timer-form").getAttribute("data-edit-id"));
    await button.click();
    assert.equal(await page.locator("#timer-form").getAttribute("data-edit-id"), null);
    await page.waitForFunction(() => {
      const field = document.querySelector("#timer-form [name=title_text]"), box = field.getBoundingClientRect();
      return document.activeElement === field && box.top > 0 && box.bottom < innerHeight;
    });
    await page.keyboard.type("draft");
    await button.click();
    assert.equal(await page.locator("#timer-form [name=title_text]").inputValue(), "draft");
    await page.context().close();
  }
});

const SCREENS = [[360, 800], [712, 790], [1440, 900]];
const titleReady = () => {
  const field = document.querySelector("#timer-form [name=title_text]"), box = field.getBoundingClientRect();
  return document.activeElement === field && box.top > 0 && box.bottom < innerHeight;
};
const DISCARD = { zh: ["放弃未保存修改？", "放弃修改"], en: ["Discard unsaved changes?", "Discard changes"] };
const pickAnother = (select) => {
  select.value = [...select.options].map((option) => option.value).find((value) => value !== select.value);
  select.dispatchEvent(new Event("change", { bubbles: true }));
};
// One change to each part of the form.
const EDITS = {
  title: (form) => form.locator("[name=title_text]").fill("changed"),
  text: (form) => form.locator("[name=text]").fill("changed"),
  time: (form) => form.locator("[data-mode=every]").click(),
  target: (form) => form.locator("[name=target]").evaluate(pickAnother),
  channel: (form) => form.locator("[name=channel]").evaluate(pickAnother),
};

test("New timer asks before dropping changes to the timer being edited", async (t) => {
  await Promise.all(SCREENS.map(async ([width, height]) => { for (const lang of ["zh", "en"]) {
    const page = await openAt(t, "#/wb/_/timers", { width, height, lang });
    const form = page.locator("#timer-form"), button = page.locator("[data-new-timer]"), dialog = page.locator("dialog[open]");
    const contents = () => form.evaluate((f) => JSON.stringify([f.dataset.editId, f.dataset.mode, ...[...f.elements].map((el) => el.value)]));
    for (const [part, change] of Object.entries(EDITS).slice(0, width === 360 && lang === "zh" ? undefined : 1)) {
      const at = `${width}/${lang}/${part}`;
      await page.locator("[data-edit-timer]").first().click();
      await change(form);
      const typed = await contents();
      await button.click();
      await dialog.waitFor();
      const said = await dialog.innerText();
      for (const words of DISCARD[lang]) assert.ok(said.includes(words), `${at}: ${said}`);
      const top = await page.locator("#auto-body").evaluate((body) => body.scrollTop);
      await page.keyboard.press("Escape");
      await dialog.waitFor({ state: "hidden" });
      await page.waitForTimeout(300);
      assert.equal(await contents(), typed, at);
      assert.equal(await page.locator("#auto-body").evaluate((body) => body.scrollTop), top, at);
      await button.click();
      await dialog.getByRole("button", { name: DISCARD[lang][1] }).click();
      await page.waitForFunction(titleReady);
      assert.equal(await form.getAttribute("data-edit-id"), null, at);
      assert.equal(await form.locator("[name=title_text]").inputValue() + await form.locator("[name=text]").inputValue(), "", at);
    }
    // A new timer half written is kept, and nothing is asked.
    await form.locator("[name=text]").fill("draft");
    await form.locator("[data-mode=every]").click();
    const draft = await contents();
    await button.click();
    await page.waitForFunction(titleReady);
    assert.equal(await dialog.count(), 0);
    assert.equal(await contents(), draft);
    await page.context().close();
  } }));
});

test("a long list does not stop the scroll to the form halfway", async (t) => {
  const many = "return path.endsWith('timers') ? { ...data, timers: Array.from({ length: 30 }, (_, i) => ({ ...data.timers[i % 3], id: 'many' + i })) } : data;";
  await Promise.all(SCREENS.map(async ([width, height]) => { for (const lang of ["zh", "en"]) for (const opener of ["[data-new-timer]", "[data-edit-timer]"]) {
    const page = await openWith(t, "#/wb/_/timers", lang, many, { width, height, reducedMotion: "no-preference" });
    await page.locator(".row.tm-card").nth(29).waitFor({ state: "attached" });
    await page.locator(opener).first().click();
    const box = await page.evaluate(async () => {
      const body = document.querySelector("#auto-body"), until = performance.now() + 5000;
      let last = -1, since = performance.now();
      while (performance.now() - since < 600 && performance.now() < until) {
        if (body.scrollTop !== last) { last = body.scrollTop; since = performance.now(); }
        await new Promise(requestAnimationFrame);
      }
      const top = (node) => node.getBoundingClientRect().top;
      const card = document.querySelector("#timer-form").closest(".card");
      return { moved: last, off: top(card) - top(body), room: body.scrollHeight - body.clientHeight - last };
    });
    const at = `${width}/${lang}/${opener}: ${JSON.stringify(box)}`;
    assert.ok(box.moved > 0 && (Math.abs(box.off) <= 2 || box.off > 0 && box.room <= 1), at);
    if (opener === "[data-new-timer]") assert.ok(await page.evaluate(titleReady), at);
    await page.waitForFunction(() => getComputedStyle(document.querySelector(".row.tm-card")).contentVisibility === "auto");
    await page.waitForTimeout(200);
    const settled = await page.evaluate(() => document.querySelector("#timer-form").closest(".card").getBoundingClientRect().top - document.querySelector("#auto-body").getBoundingClientRect().top);
    assert.ok(Math.abs(settled - box.off) <= 2, `${at} then ${settled}`);
    await page.context().close();
  } }));
});

test("without timers the form leads and needs no button; the first one puts the list ahead", async (t) => {
  for (const lang of ["zh", "en"]) {
    const page = await openWith(t, "#/wb/_/timers", lang, "return path.endsWith('timers') && !window.withTimers ? { ...data, timers: [] } : data;");
    await page.locator("#timer-form").waitFor();
    for (const now of [lang, other(lang)]) {
      if (now !== lang) await switchTo(page, now, ["#auto-body .card-h", NEW_TIMER[now]]);
      assert.ok(await inOrder(page, ["#auto-body > .panel-intro", "#timer-form", "#tm-list-region"]));
      assert.equal(await page.locator("[data-new-timer]").count(), 0);
      assert.ok(await fitsWidth(page), now);
    }
    await page.evaluate(() => { window.withTimers = true; });
    await page.locator("#timer-form textarea").fill("first");
    await page.locator("#timer-form button[type=submit]").click();
    await page.locator("[data-new-timer]").waitFor();
    assert.ok(await inOrder(page, ["[data-new-timer]", ".row.tm-card", "#timer-form"]));
    await page.context().close();
  }
});

test("memory over its budget says so ahead of the contents", async (t) => {
  for (const lang of ["zh", "en"]) {
    for (const over of [true, false]) {
      const page = await openWith(t, "#/wb/_/memory", lang, `return path.endsWith('memory') ? { ...data, up_front: data.budget ${over ? "+" : "-"} 1024 } : data;`);
      await page.locator(".mem-meter").waitFor();
      for (const now of [lang, other(lang)]) {
        if (now !== lang) await switchTo(page, now, ['[data-act="dream-now"]', { zh: "现在整理", en: "Dream now" }[now]]);
        const contents = ['[data-path^="tasks/"]', '[data-path="instructions.md"]'];
        assert.ok(await inOrder(page, over ? [".mem-search-bar", ".mem-meter", ...contents] : [".mem-search-bar", ...contents, ".mem-meter"]), `${now} over=${over}`);
        assert.equal(await page.locator(".mem-meter").count(), 1);
        assert.equal(await page.locator(".mem-warn-note").count(), over ? 1 : 0);
        assert.ok(await fitsWidth(page), now);
      }
      await page.context().close();
    }
  }
});

test("memory leads with the search and its contents, and keeps the explanation", async (t) => {
  const page = await openAt(t, "#/wb/_/memory");
  await page.locator('[data-path="instructions.md"]').waitFor();
  assert.ok(await inOrder(page, [".mem-search-bar", '[data-path^="tasks/"]', '[data-path="instructions.md"]',
    '[data-act="dream-now"]', ".mem-meter", '[data-path="tasks/done/"]', ".mem-view-body > .panel-intro"]));
  assert.ok(await hitHeight(page, "summary.mem-h") >= HIT_MIN);
});

test("the title of a page in the workbench starts where its contents do", async (t) => {
  for (const [hash, view, body] of [["#/wb/_/timers", "#v-auto", ".tm-filter-bar"], ["#/wb/_/memory", "#v-auto", ".mem-search-bar"], ["#/wb/_/machines", "#v-devices", ".mc-ver-bar"]]) {
    for (const width of [712, 1440]) {
      const page = await openAt(t, hash, { width });
      await page.locator(body).waitFor();
      const [title, contents] = await Promise.all([page.locator(`${view} > .d-head .d-name`).boundingBox(), page.locator(body).boundingBox()]);
      assert.ok(Math.abs(title.x - contents.x) <= 1, `${hash}@${width}: ${title.x} ${contents.x}`);
      await page.context().close();
    }
  }
});

test("computer cards keep their buttons on one line", async (t) => {
  for (const [width, lang] of [[360, "zh"], [360, "en"], [712, "zh"], [712, "en"]]) {
    const page = await openAt(t, "#/wb/_/machines", { width, lang });
    const foot = page.locator(".mc-f").first();
    await foot.waitFor();
    assert.ok(oneLine(await middles(foot.locator("> button"))), `${width}/${lang}`);
    if (width === 360) assert.ok(oneLine(await middles(page.locator(".mc-tok-ic, .mc-tok-go"))), "the usage link sits beside the figures");
    await page.context().close();
  }
});

test("extension pages: heads keep one line and the way back takes a finger", async (t) => {
  for (const lang of ["zh", "en"]) {
    for (const [id, head] of [["small-model", "[data-sm-root] > .card-h > *"], ["prompt-buttons", "[data-pb-defaults-card] .pb-h-acts > *"]]) {
      const page = await openAt(t, `#/auto/hooks/ext/${id}`, { lang });
      await page.locator(head).first().waitFor();
      assert.ok(oneLine(await middles(page.locator(head))), `${id}/${lang}`);
      await page.context().close();
    }
    // Phones go back from the page bar; wider screens keep the link.
    for (const id of ["small-model", "prompt-buttons"]) {
      const page = await openAt(t, `#/auto/hooks/ext/${id}`, { lang, width: 712 });
      await page.locator(".sub-back").waitFor();
      const height = await hitHeight(page, ".sub-back");
      assert.ok(height >= HIT_MIN, `${id}/${lang}: ${height}`);
      await page.context().close();
    }
  }
});
