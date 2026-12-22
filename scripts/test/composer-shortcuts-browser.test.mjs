import assert from "node:assert/strict";
import { mkdir } from "node:fs/promises";
import { createRequire } from "node:module";
import { basename, join } from "node:path";
import { after, before, test } from "node:test";
import { fileURLToPath } from "node:url";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const screenshots = process.env.DUOMU_COMPOSER_SCREENSHOTS;
let browser;
before(async () => {
  if (playwright) browser = await createRequire(import.meta.url)(playwright).chromium.launch();
});
after(async () => { await browser?.close(); });

function seedTopic(theme) {
  localStorage.setItem("duomu.theme", JSON.stringify(theme));
  const topic = "输入框按钮布局";
  const decision = {
    id: "e90001", role: "collie", at: new Date().toISOString(), topic,
    text: "输入框快捷按钮布局已准备好，请确认处理方式。",
    options: ["同意", "继续讨论"],
  };
  const unfiled = { id: "e90000", role: "collie", at: decision.at, text: "这条消息可以独立引用。" };
  const addDecision = (snapshot) => ({
    ...snapshot, entries: [...snapshot.entries, unfiled, decision],
    topics: [...snapshot.topics, { name: topic, color: 2, state: "pending" }],
    pending: [...snapshot.pending, { ...decision, summary: decision.text }],
  });
  let fetcher = window.fetch;
  Object.defineProperty(window, "fetch", {
    configurable: true,
    get: () => fetcher,
    set(demoFetch) {
      fetcher = async (input, init) => {
        const response = await demoFetch(input, init);
        if (new URL(input, location.href).pathname === "/api/super") {
          return Response.json(addDecision(await response.json()));
        }
        return response;
      };
    },
  });
  let source = window.EventSource;
  Object.defineProperty(window, "EventSource", {
    configurable: true,
    get: () => source,
    set(DemoSource) {
      source = class extends DemoSource {
        emit(type, data) { return super.emit(type, type === "super" ? addDecision(data) : data); }
      };
    },
  });
}

async function assertLayout(t, page, first, state) {
  const geometry = await page.locator("#super-composer .cbox").evaluate((box, first) => {
    const bar = box.querySelector(first);
    const { top, left, right } = box.getBoundingClientRect();
    const inner = bar.getBoundingClientRect();
    const css = getComputedStyle(box);
    return {
      topGap: inner.top - top - parseFloat(css.borderTopWidth),
      leftGap: inner.left - left - parseFloat(css.borderLeftWidth),
      rightGap: right - inner.right - parseFloat(css.borderRightWidth),
      dockHeight: box.querySelector(".prompt-buttons-dock").getBoundingClientRect().height,
      overflow: Math.max(
        document.documentElement.scrollWidth - innerWidth,
        box.scrollWidth - box.clientWidth,
        bar.scrollWidth - bar.clientWidth,
      ),
    };
  }, first);
  t.diagnostic(state + " " + JSON.stringify(geometry));
  if (state === "normal" || state === "restored") {
    assert.ok(geometry.dockHeight > 0);
  } else {
    assert.equal(geometry.dockHeight, 0);
    for (const gap of [geometry.topGap, geometry.leftGap, geometry.rightGap]) assert.ok(Math.abs(gap) < 1);
  }
  assert.equal(geometry.overflow, 0);
}

for (const width of [1440, 390]) {
  for (const theme of ["light", "dark"]) {
    test(`Chromium ${width}px ${theme}: shortcut dock follows quote and option replies`, { skip: !playwright }, async (t) => {
      const mobile = width === 390;
      const context = await browser.newContext({
        viewport: { width, height: mobile ? 844 : 900 }, deviceScaleFactor: 2,
        isMobile: mobile, hasTouch: mobile, locale: "zh-CN",
        serviceWorkers: "block", reducedMotion: "reduce",
      });
      t.after(() => context.close());
      await installDemoRoute(context);
      // The published demo loads its sample attachments from the sibling docs/img folder.
      const demoImages = fileURLToPath(new URL("../../docs/img/", import.meta.url));
      await context.route("http://collie-test.local/img/*", (route) =>
        route.fulfill({ path: join(demoImages, basename(new URL(route.request().url()).pathname)) }));
      const page = await context.newPage();
      page.setDefaultTimeout(8000);
      const errors = [];
      page.on("pageerror", (error) => errors.push(error.message));
      page.on("console", (message) => { if (message.type() === "error") errors.push(message.location().url + " " + message.text()); });
      await page.addInitScript(seedTopic, theme);
      await page.goto("http://collie-test.local/?clean#/collie");
      const box = page.locator("#super-composer .cbox");
      const dock = box.locator(".prompt-buttons-dock");
      const strip = box.locator(".topic-draft");
      const message = page.locator('#super-thread [data-id="e90001"]');
      const body = message.locator(".chat-quote-body p").first();
      const quote = page.locator('#super-thread .re-btn[data-re="e90001"]');
      const write = page.locator('#super-thread [data-opt-write="e90001"]');
      const input = box.locator("textarea");
      async function capture(state) {
        if (!screenshots) return;
        await mkdir(screenshots, { recursive: true });
        await box.screenshot({ path: join(screenshots, `${width}-${theme}-${state}.png`), animations: "disabled" });
      }
      async function enterQuote() {
        if (mobile) await body.tap();
        else await body.hover();
        await quote.click();
        await box.locator(".re-draft").waitFor();
      }

      await dock.waitFor();
      assert.equal(await page.locator("html").getAttribute("data-theme"), theme);
      await assertLayout(t, page, ".prompt-buttons-dock", "normal");
      await enterQuote();
      assert.match(await strip.innerText(), /随引用发到「输入框按钮布局」/);
      await assertLayout(t, page, ".topic-draft", "quote");
      await capture("quote");
      await box.locator(".re-draft button").click();

      await write.click();
      await box.locator(".opt-link-bar").waitFor();
      assert.match(await strip.innerText(), /随引用发到「输入框按钮布局」/);
      await assertLayout(t, page, ".topic-draft", "options");
      await capture("options");
      await box.locator(".opt-link-close").click();
      await dock.waitFor();
      await assertLayout(t, page, ".prompt-buttons-dock", "restored");
      await capture("restored");

      await enterQuote();
      await input.fill("验证引用发送后恢复快捷按钮");
      await box.locator(".send").click();
      await box.locator(".re-draft").waitFor({ state: "hidden" });
      await dock.waitFor();

      await write.click();
      await input.fill("验证回复选项发送后恢复快捷按钮");
      await box.locator(".send").click();
      await box.locator(".opt-link-bar").waitFor({ state: "hidden" });
      await dock.waitFor();

      await dock.locator("[data-prompt-button=plan]").click();
      const fill = page.locator("#prompt-library[open]");
      await fill.locator("[data-fill-field]").first().waitFor();
      // A modal blocks pointer input. Dispatch the real quote action to exercise a state change behind it.
      await quote.evaluate((button) => button.click());
      await box.locator(".re-draft").waitFor();
      await fill.waitFor({ state: "hidden" });
      await box.locator(".re-draft button").click();
      await dock.waitFor();

      if (!mobile && theme === "light") {
        const unfiled = page.locator('#super-thread [data-id="e90000"]');
        await unfiled.locator(".chat-quote-body p").first().hover();
        await unfiled.locator(".re-btn").click();
        await strip.waitFor({ state: "hidden" });
        await assertLayout(t, page, ".re-draft", "quote without topic");
        await box.locator(".re-draft button").click();
        await dock.waitFor();
      }
      assert.deepEqual(errors, []);
    });
  }
}
