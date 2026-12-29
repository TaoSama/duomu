// Regression test: mobile 5-tab #update-bar must stay a compact top-anchored pill
// (never stretched ~662px across the viewport by conflicting top + bottom rules)
// and must not overlap chat messages, composer, or the 5-tab bar across viewports.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);
const DEMO_ORIGIN = "http://collie-test.local/";

let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const { chromium } = require(playwright);
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await chromium.launch(options);
});
after(async () => { await browser?.close(); });

async function openWithUpdateBar(t, { width, height, mobile = false, lang = "zh", theme = "light" }, route = "#/collie") {
  const ctx = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
    hasTouch: mobile,
    isMobile: mobile,
    locale: lang === "en" ? "en-US" : "zh-CN",
    colorScheme: theme,
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  t.after(() => ctx.close());
  await ctx.route("**/*", (r) => r.abort());
  await installDemoRoute(ctx);
  await ctx.addInitScript(({ th, lg }) => {
    localStorage.setItem("duomu.theme", JSON.stringify(th));
    localStorage.removeItem("duomu.skin");
    localStorage.setItem("duomu.lang", JSON.stringify(lg));
  }, { th: theme, lg: lang });
  const page = await ctx.newPage();
  const errors = [];
  page.on("pageerror", (err) => errors.push(err.message));
  t.after(() => assert.deepEqual(errors, [], `zero pageerrors at ${width}x${height} ${route}`));
  await page.goto(DEMO_ORIGIN + route, { waitUntil: "networkidle" });
  await page.evaluate((lg) => {
    const bar = document.createElement("button");
    bar.id = "update-bar";
    bar.type = "button";
    bar.textContent = lg === "en" ? "New version ready — tap to reload" : "发现新版本，点击刷新";
    document.body.append(bar);
    document.body.classList.add("has-update");
  }, lang);
  await page.waitForTimeout(120);
  return page;
}

test("390px mobile 5-tab chat #update-bar stays compact and never covers messages, composer, or tab bar", async (t) => {
  for (const cfg of [
    { lang: "zh", theme: "light" },
    { lang: "en", theme: "dark" },
  ]) {
    const page = await openWithUpdateBar(t, { width: 390, height: 844, mobile: true, ...cfg }, "#/collie");
    const box = await page.evaluate(() => {
      const r = (el) => {
        if (!el) return null;
        const b = el.getBoundingClientRect();
        return { top: Math.round(b.top), bottom: Math.round(b.bottom), left: Math.round(b.left), right: Math.round(b.right), height: Math.round(b.height), width: Math.round(b.width) };
      };
      const bar = document.getElementById("update-bar");
      const cs = bar ? getComputedStyle(bar) : null;
      const head = document.querySelector("#v-duomu > .d-head");
      const viewer = document.querySelector("#v-duomu > .viewer");
      const comp = document.querySelector("#super-composer");
      const tab = document.querySelector("#mob-tabbar");
      const barRect = r(bar);
      const midX = barRect ? Math.round((barRect.left + barRect.right) / 2) : 195;
      const compRect = r(comp);
      const compMidY = compRect ? Math.round((compRect.top + compRect.bottom) / 2) : 700;
      const hitOnComp = document.elementFromPoint(midX, Math.min(compMidY, window.innerHeight - 80));
      return {
        bar: barRect,
        head: r(head),
        viewer: r(viewer),
        composer: compRect,
        tabbar: r(tab),
        composerBlockedByUpdateBar: Boolean(hitOnComp && hitOnComp.closest("#update-bar")),
        overflowX: document.documentElement.scrollWidth > window.innerWidth,
      };
    });

    assert.ok(box.bar, "update-bar must render");
    assert.ok(box.bar.height >= 28 && box.bar.height <= 56, `390px update-bar height must be compact (28-56px), got ${box.bar.height}px (${cfg.lang})`);
    assert.ok(box.head && box.bar.top >= box.head.bottom, `update-bar (${box.bar.top}) must sit below .d-head (${box.head?.bottom})`);
    assert.ok(box.bar.bottom <= box.head.bottom + 80, `update-bar must remain top-anchored under .d-head, got bottom=${box.bar.bottom} (${cfg.lang})`);
    assert.ok(box.viewer && box.bar.bottom <= box.viewer.top + 1, `update-bar (${box.bar.bottom}) must sit above #v-duomu .viewer (${box.viewer?.top}) without covering messages`);
    assert.ok(box.composer && box.bar.bottom <= box.composer.top, `update-bar (${box.bar.bottom}) must not overlap #super-composer (${box.composer?.top})`);
    assert.ok(box.tabbar && box.bar.bottom <= box.tabbar.top, `update-bar (${box.bar.bottom}) must not overlap #mob-tabbar (${box.tabbar?.top})`);
    assert.equal(box.composerBlockedByUpdateBar, false, "composer hit-test must not be occluded by #update-bar");
    assert.equal(box.overflowX, false, "zero horizontal overflow on 390px");
  }

  // Non-chat 5-tab view (#/auto) also stays compact and clears the bottom tab bar
  const autoPage = await openWithUpdateBar(t, { width: 390, height: 844, mobile: true, lang: "zh", theme: "light" }, "#/auto");
  const autoBox = await autoPage.evaluate(() => {
    const b = document.getElementById("update-bar")?.getBoundingClientRect();
    const tab = document.getElementById("mob-tabbar")?.getBoundingClientRect();
    return { h: b ? Math.round(b.height) : 0, bottom: b ? Math.round(b.bottom) : 0, tabTop: tab ? Math.round(tab.top) : 0 };
  });
  assert.ok(autoBox.h >= 28 && autoBox.h <= 56, `390px #/auto update-bar height ${autoBox.h}px`);
  assert.ok(autoBox.bottom < autoBox.tabTop, "390px #/auto update-bar stays clear of tab bar");
});

test("Foldable (760x900) and Desktop (1440x900) #update-bar stay compact and unaffected", async (t) => {
  for (const vp of [
    { name: "foldable-760", width: 760, height: 900, mobile: true, lang: "zh", theme: "light" },
    { name: "desktop-1440", width: 1440, height: 900, mobile: false, lang: "en", theme: "dark" },
  ]) {
    const page = await openWithUpdateBar(t, vp, "#/collie");
    const box = await page.evaluate(() => {
      const b = document.getElementById("update-bar")?.getBoundingClientRect();
      const comp = document.getElementById("super-composer")?.getBoundingClientRect();
      return {
        top: b ? Math.round(b.top) : -1,
        bottom: b ? Math.round(b.bottom) : -1,
        height: b ? Math.round(b.height) : -1,
        compTop: comp ? Math.round(comp.top) : -1,
        overflowX: document.documentElement.scrollWidth > window.innerWidth,
      };
    });
    assert.ok(box.height >= 28 && box.height <= 56, `${vp.name} update-bar height ${box.height}px`);
    assert.ok(box.top >= 0 && box.top <= 160, `${vp.name} update-bar stays top-anchored (top=${box.top})`);
    assert.ok(box.bottom <= box.compTop, `${vp.name} update-bar (${box.bottom}) must not touch composer (${box.compTop})`);
    assert.equal(box.overflowX, false, `${vp.name} zero horizontal overflow`);
  }
});
