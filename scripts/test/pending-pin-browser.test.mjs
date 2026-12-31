import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { test } from "node:test";
import { fileURLToPath } from "node:url";
import { assertTappable } from "./touch-hit-assert.mjs";
import { pageWithScripts } from "./inline-scripts.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const screenshots = process.env.COLLIE_TEST_SCREENSHOTS;
const demo = new URL("../../docs/demo/", import.meta.url);
const origin = "http://duomu.test";
const fixture = `
  earlierEntries.length = pinnedIds.length = workers.length = 0;
  agents.forEach((a) => { if (a.status === "blocked") a.status = "idle"; });
  entries.splice(0, entries.length,
    entry("user", "首页更新得怎么样了？", { at: ago(2) }),
    entry("collie", "首页改版已通过验收。新版本什么时候发布？", {
      id: "e301", at: ago(1), options: ["今天发布", "明天发布"],
    }),
    entry("collie", "发布说明已经整理好，请过目。", { id: "e302", check: true }),
  );
  readID = entries.at(-1).id;
  if (location.search.includes("topic")) {
    entries.forEach((e) => { e.topic = "首页发布"; });
    allDemoEntries.splice(0, allDemoEntries.length, ...entries);
  }
  if (location.search.includes("rail")) {
    entries.push(entry("collie", "专属会话本轮没有回复。", { id: "e303", check: true, tone: "error", retry_trigger: "t9001", retry_ext: "larkx" }));
    entries.forEach((e, i) => { e.topic = ["首页改版", "首页发布", "发布说明", "专属会话"][i]; });
    allDemoEntries.splice(0, allDemoEntries.length, ...entries);
    readID = entries.at(-1).id;
  }
`;

async function openFixture(browser, viewport, theme, lang, { topic = false, rail = false, skin = "" } = {}) {
  const mobile = viewport.width < 600;
  const context = await browser.newContext({
    viewport, colorScheme: theme, deviceScaleFactor: 2,
    isMobile: mobile, hasTouch: mobile, offline: true, serviceWorkers: "block", reducedMotion: "reduce",
  });
  const errors = [];
  await context.addInitScript(({ theme, lang, skin }) => {
    localStorage.setItem("duomu.theme", JSON.stringify(theme));
    localStorage.setItem("duomu.lang", lang);
    if (skin) localStorage.setItem("duomu.skin", JSON.stringify(skin));
  }, { theme, lang, skin });
  await context.route("**/*", async (route) => {
    const url = new URL(route.request().url());
    if (url.origin !== origin) {
      errors.push("Unexpected external request: " + url.origin);
      await route.abort();
      return;
    }
    const asset = new URL(url.pathname === "/" ? "index.html" : "." + url.pathname, demo);
    if (url.pathname === "/demo.js") {
      const source = await readFile(asset, "utf8");
      const marker = "  // The demo opens light";
      assert.ok(source.includes(marker));
      await route.fulfill({ contentType: "text/javascript", body: source.replace(marker, fixture + marker) });
    } else {
      await route.fulfill(url.pathname === "/" ? { contentType: "text/html", body: pageWithScripts(fileURLToPath(demo)) } : { path: fileURLToPath(asset) });
    }
  });
  const page = await context.newPage();
  page.on("pageerror", (error) => errors.push(error.message));
  await page.goto(`${origin}/?clean${topic ? "&topic" : ""}${rail ? "&rail" : ""}#/duomu`, { waitUntil: "domcontentloaded" });
  await page.locator("#super-thread .reply-check").first().waitFor();
  return { page, context, errors, mobile };
}

async function geometry(page, selectors, mobile) {
  return page.evaluate(({ selectors, mobile }) => {
    const root = document.documentElement;
    const result = { scrollWidth: root.scrollWidth, clientWidth: root.clientWidth, controls: [], overflow: [] };
    for (const selector of selectors) {
      for (const element of document.querySelectorAll(selector)) {
        if (!element.getClientRects().length) continue;
        const r = element.getBoundingClientRect();
        if (element.scrollWidth > element.clientWidth + 1 || r.left < 0 || r.right > root.clientWidth + 1) {
          result.overflow.push(selector);
        }
        if (element.matches("button, a")) {
          const css = getComputedStyle(element);
          const bottom = mobile ? document.elementFromPoint(r.left + r.width / 2, r.bottom - 1) : null;
          result.controls.push({ selector, width: r.width, height: r.height, font: css.fontSize, hit: !!bottom && element.contains(bottom),
            ...(mobile && !element.contains(bottom) ? { bottom: r.bottom, obstruction: bottom?.className } : {}) });
        }
      }
    }
    return result;
  }, { selectors, mobile });
}

async function checkControls(page, controls, mobile) {
  for (const { selector, height } of mobile ? [] : controls) assert.ok(height >= 32 && height <= 34, `${selector} ${height}`);
  for (const { selector, hit, obstruction } of mobile ? controls : []) assert.ok(hit, `${selector} covered by ${obstruction}`);
  for (const selector of mobile ? new Set(controls.map((c) => c.selector)) : []) {
    for (const control of await page.locator(selector).all()) if (await control.isVisible()) await assertTappable(control, selector);
  }
}

async function pinColors(pin) {
  return pin.evaluate((button) => {
    const ctx = document.createElement("canvas").getContext("2d");
    const color = (value) => {
      ctx.clearRect(0, 0, 1, 1);
      ctx.fillStyle = value;
      ctx.fillRect(0, 0, 1, 1);
      return [...ctx.getImageData(0, 0, 1, 1).data];
    };
    const blend = (top, bottom) => top.slice(0, 3).map((v, i) => (v * top[3] + bottom[i] * (255 - top[3])) / 255);
    const lum = (rgb) => rgb.slice(0, 3).reduce((sum, n, i) => {
      const c = n / 255;
      return sum + [0.2126, 0.7152, 0.0722][i] * (c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4);
    }, 0);
    const contrast = (a, b) => (Math.max(lum(a), lum(b)) + 0.05) / (Math.min(lum(a), lum(b)) + 0.05);
    const ancestors = [];
    for (let parent = button.parentElement; parent; parent = parent.parentElement) ancestors.unshift(parent);
    const outside = ancestors.reduce((bg, el) => blend(color(getComputedStyle(el).backgroundColor), bg), [255, 255, 255]);
    const style = getComputedStyle(button);
    const inside = blend(color(style.backgroundColor), outside);
    const border = blend(color(style.borderTopColor), inside);
    return {
      text: contrast(color(style.color), inside),
      border: Math.min(contrast(border, inside), contrast(border, outside)),
      style: style.borderTopStyle,
      borderWidth: parseFloat(style.borderTopWidth),
      filled: getComputedStyle(button.querySelector(".pin-body")).fill !== "none",
      tint: inside[2] > inside[0],
    };
  });
}

test("card pin order, labels, contrast, live keyboard focus and tray geometry", { skip: !playwright, timeout: 120_000 }, async (t) => {
  const { chromium } = createRequire(import.meta.url)(playwright);
  const browser = await chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM });
  t.after(() => browser.close());
  for (const [width, themes] of [[1440, ["light", "dark"]], [960, ["light"]], [390, ["light", "dark"]]]) {
    for (const theme of themes) {
      const label = `${width}-${theme}`;
      await t.test(label, async (t) => {
        const lang = width === 960 ? "en" : "zh";
        const zh = lang === "zh";
        const viewport = { width, height: width === 390 ? 844 : 900 };
        const { page, context, errors, mobile } = await openFixture(browser, viewport, theme, lang);
        t.after(() => context.close());
        const pin = (id) => page.locator(`#super-thread [data-entry="${id}"] .reply-defer`);
        const tray = page.locator("#pending-wrap .pending-label");
        assert.match(await tray.textContent(), /\(2\)$/);
        for (const id of ["e301", "e302"]) {
          const control = pin(id);
          assert.deepEqual(await control.evaluate((el) =>
            [...el.closest(".reply-opts").querySelectorAll("button")].slice(el.closest(".reply-check") ? 0 : 2)
              .map((b) => b.className.split(" ").at(-1))),
          id === "e301"
            ? ["reply-opt-write", "reply-opt-delegate", "reply-dismiss", "reply-defer"]
            : ["reply-ack", "reply-dismiss", "reply-defer"]);
          assert.equal(await control.innerText(), zh ? "钉住免扰" : "Pin & mute");
          assert.equal(await control.getAttribute("aria-pressed"), "false");
          const unselected = await pinColors(control);
          assert.ok(unselected.text >= 4.5 && !unselected.filled);
          t.diagnostic(`${id} unselected ${JSON.stringify(unselected)}`);
          await control.focus();
          const original = await control.elementHandle();
          await original.evaluate((button) => {
            button.addEventListener("blur", () => { button.dataset.blurred = "yes"; });
          });
          for (const [key, selected] of [["Space", true], ["Enter", false], ["Space", true]]) {
            await page.keyboard.press(key);
            await page.waitForFunction(({ id, selected }) =>
              document.querySelector(`#super-thread [data-entry="${id}"] .reply-defer`)?.getAttribute("aria-pressed") === String(selected),
            { id, selected }, { timeout: 3000 });
            assert.ok(await original.evaluate((el) => el === document.activeElement && !el.dataset.blurred), `${id} kept focus after ${key}`);
          }
          assert.equal(await control.innerText(), zh ? "已钉住" : "Pinned");
          assert.equal(await control.getAttribute("title"), zh ? "恢复提醒" : "Restore reminders");
          for (const hover of mobile ? [false] : [false, true]) {
            if (hover) await control.hover();
            else await page.mouse.move(0, 0);
            await page.waitForFunction(({ id, hover }) =>
              document.querySelector(`#super-thread [data-entry="${id}"] .reply-defer`).matches(":hover") === hover, { id, hover });
            const stats = await pinColors(control);
            assert.ok(stats.text >= 4.5 && stats.border >= 3 && stats.style === "solid" && stats.borderWidth >= 1 && stats.filled && stats.tint,
              `${id} ${JSON.stringify(stats)}`);
            t.diagnostic(`${id} ${hover ? "hover" : "selected"} ${JSON.stringify(stats)}`);
          }
        }
        assert.equal(await tray.textContent(), zh ? "已钉住 (2)" : "Pinned (2)");
        await page.mouse.move(0, 0);
        await page.evaluate(() => document.activeElement.blur());
        await page.waitForFunction(() => !document.querySelector(".toast"), null, { timeout: 8000 });
        await page.locator("#super-thread [data-entry=e302]").scrollIntoViewIfNeeded();
        await page.evaluate(() => document.fonts.ready);
        const cardGeometry = await geometry(page, ["#super-thread .reply-opts", "#super-thread .reply-opts button", "#pending-wrap .pending-main"], mobile);
        assert.equal(cardGeometry.scrollWidth, cardGeometry.clientWidth);
        assert.deepEqual(cardGeometry.overflow, []);
        t.diagnostic(JSON.stringify(cardGeometry));
        await checkControls(page, cardGeometry.controls, mobile);
        if (screenshots && width !== 960) await page.screenshot({ path: `${screenshots}/${label}.png`, animations: "disabled" });
        await page.locator("#pending-wrap [data-toggle-pending]").click();
        const restore = page.locator("#pending-list [data-resume-pending=e302]");
        assert.equal(await restore.getAttribute("title"), zh ? "恢复提醒" : "Restore reminders");
        assert.equal(await restore.getAttribute("aria-label"), await restore.getAttribute("title"));
        const listGeometry = await geometry(page, ["#pending-list", "#pending-list .pending-jump", "#pending-list .pending-defer"], mobile);
        assert.deepEqual(listGeometry.overflow, []);
        await checkControls(page, listGeometry.controls, mobile);
        t.diagnostic(JSON.stringify(listGeometry));
        await restore.click();
        await page.locator("#pending-list [data-defer-pending=e302]").waitFor();
        assert.equal(await page.locator("#pending-list [data-defer-pending=e302]").getAttribute("title"), zh ? "钉住免扰" : "Pin & mute");
        assert.match(await tray.textContent(), /\(1\).+\(1\)/);
        await page.locator("#pending-list [data-goto-pending=e302]").click();
        await page.locator("#pending-list").waitFor({ state: "hidden" });
        await page.locator("#super-thread .msg[data-id=e302].flash").waitFor();
        assert.deepEqual(errors, []);
      });
    }
  }
});

test("topic reader retains the original pin button on a chat snapshot", { skip: !playwright, timeout: 20_000 }, async (t) => {
  const { chromium } = createRequire(import.meta.url)(playwright);
  const browser = await chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM });
  t.after(() => browser.close());
  const { page, context, errors } = await openFixture(browser, { width: 1440, height: 900 }, "light", "zh", { topic: true });
  t.after(() => context.close());
  await page.locator("#super-thread [data-pt-open]").first().click();
  const control = page.locator("#run-thread [data-entry=e301] .reply-defer");
  await control.focus();
  const original = await control.elementHandle();
  await original.evaluate((button) => {
    button.addEventListener("blur", () => { button.dataset.blurred = "yes"; });
  });
  for (const [key, selected] of [["Space", true], ["Enter", false]]) {
    await page.keyboard.press(key);
    await page.waitForFunction((selected) =>
      document.querySelector("#run-thread [data-entry=e301] .reply-defer")?.getAttribute("aria-pressed") === String(selected),
    selected, { timeout: 3000 });
    assert.ok(await original.evaluate((el) => el === document.activeElement && !el.dataset.blurred));
  }
  assert.deepEqual(errors, []);
});

test("mobile pin labels fit and meet contrast across skins", { skip: !playwright, timeout: 30_000 }, async (t) => {
  const { chromium } = createRequire(import.meta.url)(playwright);
  const browser = await chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM });
  t.after(() => browser.close());
  for (const skin of ["", "codex", "linear", "kami"]) {
    for (const theme of ["light", "dark"]) {
      const { page, context, errors } = await openFixture(browser, { width: 390, height: 844 }, theme, "en", { skin });
      try {
        assert.equal(await page.locator("html").getAttribute("data-skin"), skin || null);
        const control = page.locator("#super-thread [data-entry=e301] .reply-defer");
        assert.equal(await control.innerText(), "Mute");
        assert.ok((await pinColors(control)).text >= 4.5);
        const unselected = await geometry(page, ["#super-thread .reply-opts", "#super-thread .reply-defer"], true);
        assert.equal(unselected.scrollWidth, unselected.clientWidth);
        assert.deepEqual(unselected.overflow, []);
        await control.tap();
        await page.waitForFunction(() => document.querySelector("#super-thread [data-entry=e301] .reply-defer")?.getAttribute("aria-pressed") === "true");
        const selected = await pinColors(control);
        assert.ok(selected.text >= 4.5 && selected.border >= 3 && selected.filled, `${skin} ${theme} ${JSON.stringify(selected)}`);
        t.diagnostic(`${skin || "default"} ${theme} ${JSON.stringify(selected)}`);
        assert.deepEqual(errors, []);
      } finally {
        await context.close();
      }
    }
  }
});

test("framed buttons under a card keep their text off the frame and the actions on one line", { skip: !playwright, timeout: 60_000 }, async (t) => {
  const { chromium } = createRequire(import.meta.url)(playwright);
  const browser = await chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM });
  t.after(() => browser.close());
  const read = (page) => page.evaluate(() => {
    const buttons = [...document.querySelectorAll("#super-thread [data-entry=e301] .reply-more > button")];
    const middle = (r) => Math.round(r.top + r.height / 2);
    return {
      framed: buttons.filter((b) => b.matches(".reply-opt-write, [aria-pressed=true]")).map((b) => {
        const text = document.createRange(), box = b.getBoundingClientRect(), border = parseFloat(getComputedStyle(b).borderLeftWidth);
        text.selectNodeContents(b);
        const rects = [...text.getClientRects()].filter((r) => r.width);
        return { name: b.className, height: box.height,
          left: Math.min(...rects.map((r) => r.left)) - box.left - border, right: box.right - border - Math.max(...rects.map((r) => r.right)) };
      }),
      core: new Set(buttons.slice(0, 3).map((b) => middle(b.getBoundingClientRect()))).size,
      all: new Set(buttons.map((b) => middle(b.getBoundingClientRect()))).size,
    };
  });
  const cases = [360, 390, 710, 1440].flatMap((width) => ["zh", "en"].map((lang) => [width, lang]));
  await Promise.all([0, 1].map(async () => {
    for (let next; (next = cases.shift());) {
      const [width, lang] = next, label = `${width} ${lang}`;
      const { page, context, errors } = await openFixture(browser, { width, height: 844 }, "light", lang);
      try {
        const before = await read(page);
        if (width < 600) assert.equal(before.all, 1, `${label}: ${JSON.stringify(before)}`);
        await page.locator("#super-thread [data-entry=e301] .reply-defer").click();
        await page.waitForFunction(() => document.querySelector("#super-thread [data-entry=e301] .reply-defer")?.getAttribute("aria-pressed") === "true");
        const pinned = await read(page);
        assert.equal(pinned.framed.length, 2, label);
        for (const { framed, core } of [before, pinned]) {
          if (width < 600) assert.equal(core, 1, label);
          for (const b of framed) assert.ok(b.left >= 6.5 && b.right >= 6.5 && b.height === 32, `${label}: ${JSON.stringify(b)}`);
        }
        assert.deepEqual(errors, [], label);
      } finally {
        await context.close();
      }
    }
  }));
});

test("a pinned retry card keeps its buttons on one line on narrow phones", { skip: !playwright, timeout: 30_000 }, async (t) => {
  const { chromium } = createRequire(import.meta.url)(playwright);
  const browser = await chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM });
  t.after(() => browser.close());
  for (const width of [344, 360]) {
    const { page, context, errors } = await openFixture(browser, { width, height: 844 }, "light", "zh", { rail: true });
    try {
      const card = page.locator("#super-thread [data-entry=e303].has-retry");
      await card.locator(".reply-defer").click();
      await card.locator(".reply-defer[aria-pressed=true]").waitFor();
      const buttons = await card.evaluate((el) => [...el.querySelectorAll(":scope > button")].map((b) => {
        const css = getComputedStyle(b), box = b.getBoundingClientRect();
        return { name: b.innerText.trim(), middle: Math.round(box.top + box.height / 2), framed: b.matches(".reply-ack, [aria-pressed=true]"),
          left: parseFloat(css.paddingLeft), right: parseFloat(css.paddingRight) };
      }));
      const label = `${width}: ${JSON.stringify(buttons)}`;
      assert.equal(buttons.length, 4, label);
      assert.equal(new Set(buttons.map((b) => b.middle)).size, 1, label);
      for (const b of buttons.filter((x) => x.framed)) assert.ok(b.left >= 6 && b.right >= 6, label);
      assert.deepEqual(errors, [], label);
    } finally {
      await context.close();
    }
  }
});
