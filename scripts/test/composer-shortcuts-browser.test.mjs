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
  const filePath = "~/code/shop-api/internal/orders/list.go";
  const unfiled = {
    id: "e90000", role: "collie", at: decision.at, text: "这条消息可以独立引用。",
    options: ["查看文件", "继续讨论"], files: [{ name: "list.go", path: filePath }],
  };
  const addDecision = (snapshot) => ({
    ...snapshot, entries: [...snapshot.entries, unfiled, decision],
    topics: [...snapshot.topics, { name: topic, color: 2, state: "pending" }],
    pending: [...snapshot.pending, ...[unfiled, decision].map((entry) => ({ ...entry, summary: entry.text }))],
  });
  let fetcher = window.fetch;
  Object.defineProperty(window, "fetch", {
    configurable: true,
    get: () => fetcher,
    set(demoFetch) {
      fetcher = async (input, init) => {
        const response = await demoFetch(input, init);
        const url = new URL(input, location.href);
        if (url.pathname === "/api/super") {
          return Response.json(addDecision(await response.json()));
        }
        if (url.pathname === "/api/file" && url.searchParams.get("path")?.endsWith("/internal/orders/list.go")) {
          const headers = new Headers(response.headers);
          headers.set("X-File-Version", "abcdef0");
          return new Response(response.body, { status: response.status, headers });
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

async function assertLayout(t, page, first, state, { dockVisible = false, inset = [0, 0, 0] } = {}) {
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
      topLeftRadius: getComputedStyle(bar).borderTopLeftRadius,
      documentOverflow: document.documentElement.scrollWidth - innerWidth,
      composerOverflow: box.scrollWidth - box.clientWidth,
      barOverflow: bar.scrollWidth - bar.clientWidth,
    };
  }, first);
  t.diagnostic(state + " " + JSON.stringify(geometry));
  assert.equal(geometry.dockHeight > 0, dockVisible);
  const gaps = [geometry.topGap, geometry.leftGap, geometry.rightGap];
  for (const [index, expected] of inset.entries()) {
    assert.ok(Math.abs(gaps[index] - expected) < 0.5, `${state}: expected ${inset}, got ${gaps}`);
  }
  if (inset[0] > 0) assert.equal(geometry.topLeftRadius, "0px");
  assert.equal(geometry.documentOverflow, 0);
  assert.equal(geometry.composerOverflow, 0);
  assert.equal(geometry.barOverflow, 0);
}

for (const width of [1440, 960, 390]) {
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
      await page.goto("http://collie-test.local/?clean#/duomu");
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
      async function waitStablePosition(locator) {
        await locator.scrollIntoViewIfNeeded();
        await page.waitForFunction((el) => new Promise((resolve) => {
          const scroller = el.closest(".viewer, .thread");
          let last = null;
          let stable = 0;
          const step = () => {
            const top = Math.round(el.getBoundingClientRect().top);
            const st = scroller ? Math.round(scroller.scrollTop) : 0;
            const key = `${top}:${st}`;
            if (key === last) stable += 1;
            else { last = key; stable = 0; }
            if (stable >= 2) resolve(true);
            else requestAnimationFrame(step);
          };
          requestAnimationFrame(step);
        }), await locator.elementHandle());
      }
      async function enterQuote(messageBody = body, quoteButton = quote) {
        await waitStablePosition(messageBody);
        if (mobile) {
          // Under CPU throttling, locator.tap() awaits the main-thread touchStart
          // ACK before dispatching touchEnd; if that round-trip crosses Chromium's
          // long-press threshold, Blink selects the word under the finger instead
          // of toggling .show-time. click() runs the same hit-test/visibility
          // checks and triggers the same (hover: none) click handler cleanly.
          await messageBody.click();
          await quoteButton.waitFor({ state: "visible" });
          await waitStablePosition(quoteButton);
        } else {
          await messageBody.hover();
        }
        await quoteButton.click();
        await box.locator(".re-draft").waitFor();
      }

      await dock.waitFor();
      assert.equal(await page.locator("html").getAttribute("data-theme"), theme);
      await assertLayout(t, page, ".prompt-buttons-dock", "normal", { dockVisible: true });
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
      await assertLayout(t, page, ".prompt-buttons-dock", "restored", { dockVisible: true });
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
      assert.ok(await input.evaluate((node) => node === document.activeElement));
      await box.locator(".re-draft button").click();
      await dock.waitFor();

      const unfiled = page.locator('#super-thread [data-id="e90000"]');
      const unfiledQuote = page.locator('#super-thread .re-btn[data-re="e90000"]');
      await enterQuote(unfiled.locator(".chat-quote-body p").first(), unfiledQuote);
      await strip.waitFor({ state: "hidden" });
      await assertLayout(t, page, ".re-draft", "quote without topic", { inset: mobile ? [10, 10, 10] : [10, 12, 12] });
      await capture("quote-without-topic");
      await box.locator(".re-draft button").click();
      await dock.waitFor();

      await page.locator('#super-thread [data-opt-write="e90000"]').click();
      await box.locator(".opt-link-bar").waitFor();
      await strip.waitFor({ state: "hidden" });
      await assertLayout(t, page, ".opt-link-bar", "options without topic", { inset: mobile ? [6, 8, 8] : [8, 10, 10] });
      await capture("options-without-topic");
      await box.locator(".opt-link-close").click();
      await dock.waitFor();

      await unfiled.getByRole("link", { name: "list.go" }).click();
      await page.locator("#fv-body .fv-ln button").first().click();
      await page.locator(".qbar:not(.chat-quote-bar):visible .q-main").press("Enter");
      if (mobile) await page.getByRole("button", { name: "回去写意见" }).click();
      else await page.locator("#file-view [data-fv-close]:visible").first().click();
      await page.locator("#file-view").waitFor({ state: "hidden" });
      await box.locator(".qd").waitFor();
      await strip.waitFor({ state: "hidden" });
      await assertLayout(t, page, ".qd", "file quote without topic", { inset: [10, 10, 10] });
      await capture("file-quote-without-topic");
      const removeFileQuote = box.locator(".qd [data-q-remove='']");
      if (mobile && !await removeFileQuote.isVisible()) {
        await box.locator(".chat-quote-toggle").click();
      }
      await removeFileQuote.click();
      await dock.waitFor();
      assert.deepEqual(errors, []);
    });
  }
}
