// The browser half of the shared search-field checks, one test file per screen size.
import assert from "node:assert/strict";
import { mkdir } from "node:fs/promises";
import { createRequire } from "node:module";
import path from "node:path";
import { test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";
import { measureTouchHit } from "./touch-hit-helper.mjs";

const executablePath = process.env.COLLIE_TEST_CHROMIUM || undefined;
const screenshotDir = process.env.COLLIE_TEST_SCREENSHOTS;
const origin = "http://collie-test.local/";
const query = "发布";
const click = async (page, selector) => page.locator(selector).filter({ visible: true }).first().click();
const inbox = (channel) => (page) => click(page, `[data-inbox-channel="${channel}"]`);

const surfaces = [
  { name: "inbox-feishu", route: "auto/inbox", input: "[data-inbox-search]", open: inbox("larkx") },
  { name: "inbox-wechat", route: "auto/inbox", input: "[data-inbox-search]", open: inbox("wechat") },
  { name: "inbox-feishu-bot", route: "auto/inbox", input: "[data-inbox-search]", open: inbox("lark-bot") },
  { name: "inbox-github", route: "auto/inbox", input: "[data-gh-search]", open: inbox("github") },
  { name: "logs", route: "auto/events/logs", input: "[data-log-search]",
    open: (page) => page.locator(".log-row").first().waitFor(),
    afterFill: (page) => page.locator("[data-log-clear]").waitFor(),
  },
  { name: "memory", route: "auto/memory", input: "[data-mem-search]" },
  { name: "knowledge", route: "auto/kb", input: "#kb-search-input" },
  { name: "sidebar", route: "", input: "#side-search-input" },
  { name: "main-search", route: "collie", input: "#super-search-input", open: (page) => click(page, "#super-search-btn") },
  { name: "topic-rail", route: "collie", input: ".tr-search-in", desktopOnly: true, open: (page) => click(page, "[data-rail-search]") },
  { name: "bookmarks", route: "collie", input: "#bm-panel-q", async open(page) {
    await click(page, "#task-btn");
    await click(page, '[data-task-tab="bookmarks"]');
  } },
  { name: "prompt-library", route: "collie", input: "[data-prompt-search]", async open(page) {
    await page.evaluate(async () => {
      const endpoint = "/api/super/saved-prompts";
      let { items } = await (await fetch(endpoint)).json();
      for (const title of ["运营周报", "发布检查", "复核计划", "会前汇总", "整理待办"]) {
        const response = await fetch(endpoint, { method: "POST", body: JSON.stringify({ action: "save", title, text: title, expected: items }) });
        if (!response.ok) throw new Error(`Prompt fixture: HTTP ${response.status}`);
        ({ items } = await response.json());
      }
    });
    await click(page, "#super-composer .attach");
    await click(page, '.attach-menu [data-attach="prompts"]');
  } },
  { name: "share", route: "", input: "#share-search", async open(page) {
    await page.evaluate(async () => {
      const id = "input-group-fixture";
      const storage = window.duomuShareStorage;
      await storage.putShare(id, {
        expires: Date.now() + storage.LIFETIME,
        items: [{ kind: "text", text: "分享示例" }],
      }, await storage.epoch());
      location.hash = "#/share?id=" + id;
    });
  } },
  { name: "workbench-messages", route: "wb/_/messages", input: "[data-inbox-search]", open: (page) => click(page, "[data-wb-inbox-search-toggle]") },
  { name: "workbench-palette", route: "wb/_/modules", input: "#wb-module-query", open: (page) => click(page, "[data-wb-switch]") },
  { name: "timer-clock", route: "auto/timers", input: "[data-custom-clock]", async open(page) {
    await click(page, '#timer-form button[data-mode="custom"]');
    await click(page, '#timer-form [data-add-clock]');
  } },
];

async function computedState(page, selector, focused) {
  // Search results can replace their toolbar. Resolve the visible input and
  // read both elements in the same frame after the focus transition settles.
  const snapshot = await page.waitForFunction(({ selector, focused }) => {
    const el = [...document.querySelectorAll(selector)].find((node) => node.getClientRects().length);
    if (!el || el.matches(":focus") !== focused) return null;
    const field = el.parentElement;
    const inner = getComputedStyle(el), outer = getComputedStyle(field);
    const state = {
      border: inner.borderWidth, radius: inner.borderRadius, background: inner.backgroundColor,
      shadow: inner.boxShadow, outline: inner.outlineStyle,
      focused: el.matches(":focus"), keyboardFocus: el.matches(":focus-visible"),
      outerFocused: field.matches(":focus-within"),
      outerHeight: outer.height, outerBorder: outer.borderTopWidth, outerColor: outer.borderTopColor,
      outerRadius: outer.borderRadius, outerBackground: outer.backgroundColor, outerShadow: outer.boxShadow,
    };
    return field.getAnimations().some((animation) => animation.playState === "running") ? null : state;
  }, { selector, focused });
  try {
    return await snapshot.jsonValue();
  } finally {
    await snapshot.dispose();
  }
}

async function screenshot(page, field, dir, name) {
  if (!dir) return;
  await field.scrollIntoViewIfNeeded();
  const { x, y, width, height } = await field.evaluate((el) => el.getBoundingClientRect().toJSON());
  const margin = 5, viewport = page.viewportSize();
  const left = Math.max(0, Math.floor(x - margin)), top = Math.max(0, Math.floor(y - margin));
  await page.screenshot({ path: path.join(dir, name + ".png"), clip: {
    x: left, y: top, width: Math.min(viewport.width, Math.ceil(x + width + margin)) - left,
    height: Math.min(viewport.height, Math.ceil(y + height + margin)) - top,
  } });
}

export const inputGroupSuite = (mobile) => test(`real composite inputs render one field across skins, themes and focus states (${mobile ? "phone" : "desktop"})`, {
  skip: !process.env.COLLIE_TEST_PLAYWRIGHT, timeout: 300_000, concurrency: 4,
}, async (t) => {
  const require = createRequire(import.meta.url);
  const { chromium } = require(process.env.COLLIE_TEST_PLAYWRIGHT || "playwright");
  const browser = await chromium.launch({ executablePath });
  t.after(() => browser.close());
  if (screenshotDir) await mkdir(screenshotDir, { recursive: true });

  const variants = [];
  for (const skin of ["default", "codex", "linear", "kami"]) {
    for (const theme of ["light", "dark"]) {
      const variant = `${skin}-${theme}-${mobile ? "mobile" : "desktop"}`;
      variants.push(t.test(variant, async (variantTest) => {
        const context = await browser.newContext({
          viewport: mobile ? { width: 390, height: 844 } : { width: 1440, height: 900 },
          isMobile: mobile, hasTouch: mobile, deviceScaleFactor: 2,
          reducedMotion: "reduce", serviceWorkers: "block", locale: "zh-CN",
        });
        try {
          await context.addInitScript(({ skin, theme }) => {
            for (const [k, v] of Object.entries({ skin, theme, lang: "zh" })) {
              localStorage.setItem("duomu." + k, JSON.stringify(v));
            }
          }, { skin, theme });
          await installDemoRoute(context);
          const page = await context.newPage();
          page.setDefaultTimeout(15_000);
          const errors = [];
          page.on("pageerror", (error) => errors.push(error.message));
          for (const surface of surfaces) {
            if (surface.desktopOnly && mobile) continue;
            await variantTest.test(surface.name, async () => {
              errors.length = 0;
              await page.goto(origin + "?search-fixture=" + surface.name + "#/" + surface.route);
              await page.locator("#app").waitFor({ state: "visible" });
              assert.deepEqual(await page.locator("html").evaluate((el) => [el.dataset.skin || "default", el.dataset.theme, devicePixelRatio]), [skin, theme, 2]);
              await surface.open?.(page);
              const input = page.locator(surface.input).filter({ visible: true }).first();
              await input.waitFor();
              const field = input.locator("..");
              assert.ok(await field.evaluate((el) => el.classList.contains("input-group")));
              await input.blur();
              const before = await computedState(page, surface.input, false);
              if (surface.name === "inbox-feishu") await screenshot(page, field, screenshotDir, variant + "-inbox-feishu-idle");
              await input.click();
              const pointerFocus = await computedState(page, surface.input, true);
              if (surface.name === "timer-clock") await input.fill("10:30");
              else await input.fill(query);
              await surface.afterFill?.(page);
              await page.keyboard.press("Tab");
              await input.focus();
              const focused = await computedState(page, surface.input, true);
              for (const [state, active] of [[before, false], [pointerFocus, true], [focused, true]]) {
                assert.deepEqual(
                  [state.border, state.radius, state.background, state.shadow, state.outline],
                  ["0px", "0px", "rgba(0, 0, 0, 0)", "none", "none"],
                );
                assert.equal(state.focused, active);
                assert.equal(state.outerFocused, active);
                assert.equal(state.outerHeight, skin === "kami" ? "34px" : "32px");
                assert.ok(parseFloat(state.outerBorder) > 0);
                assert.ok(parseFloat(state.outerRadius) > 0);
                assert.notEqual(state.outerBackground, "rgba(0, 0, 0, 0)");
              }
              if (mobile) {
                await input.scrollIntoViewIfNeeded();
                const hit = await input.evaluate(measureTouchHit);
                assert.ok(
                  hit.hitH >= 43.5 && hit.hitH + 1 >= hit.cssHitH,
                  `${variant}/${surface.name}: mobile input touch hit >= 44px: ${JSON.stringify(hit)}`,
                );
              }
              assert.equal(focused.keyboardFocus, true);
              assert.equal(before.outerShadow, "none");
              assert.notEqual(focused.outerShadow, "none");
              assert.equal(pointerFocus.outerShadow, focused.outerShadow);
              assert.notEqual(focused.outerColor, before.outerColor);
              assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true, "no horizontal viewport overflow");
              if (surface.name === "workbench-messages") {
                const panel = await field.locator("..").evaluate((el) => {
                  const style = getComputedStyle(el);
                  return [style.borderWidth, style.backgroundColor, style.boxShadow];
                });
                assert.deepEqual(panel, ["0px", "rgba(0, 0, 0, 0)", "none"], "the popup only positions the search field");
              }
              await screenshot(page, field, screenshotDir, variant + "-" + surface.name);
              if (surface.name === "inbox-feishu") {
                const count = field.locator(".inbox-search-cnt");
                assert.ok(Number(await count.innerText()) > 0);
                await click(page, ".inbox-search-clr");
                assert.equal(await input.inputValue(), "");
                assert.equal(await count.isVisible(), false);
              }
              assert.deepEqual(errors, [], "no page errors");
            });
          }
        } finally {
          await context.close();
        }
      }));
    }
  }
  await Promise.all(variants);
});
