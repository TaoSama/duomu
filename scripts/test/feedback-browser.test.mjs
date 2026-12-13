import assert from "node:assert/strict";
import { mkdirSync, mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { createRequire } from "node:module";
import { test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const executablePath = process.env.COLLIE_TEST_CHROMIUM || "";
const preserveShots = !!process.env.COLLIE_FEEDBACK_SCREENSHOTS;
let shots = "";
const require = createRequire(import.meta.url);

async function openDemo(browser, { mobile = false, hash = "#/collie" } = {}) {
  const context = await browser.newContext({
    viewport: mobile ? { width: 390, height: 844 } : { width: 1440, height: 900 },
    isMobile: mobile, hasTouch: mobile, deviceScaleFactor: mobile ? 2 : 1,
    serviceWorkers: "block", locale: "zh-CN", reducedMotion: "reduce",
  });
  await installDemoRoute(context);
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", (error) => errors.push(error.message));
  page.on("console", (message) => { if (message.type() === "error" && !message.text().startsWith("Failed to load resource:")) errors.push(message.text()); });
  page.on("response", (response) => {
    const path = new URL(response.url()).pathname;
    if (response.status() >= 400 && /feedback|app-core|app-hubs|icons|shell-views|demo\.js/.test(path)) errors.push(`${response.status()} ${response.url()}`);
  });
  await page.goto(`http://collie-test.local/${hash}`, { waitUntil: "networkidle" });
  await page.waitForSelector("#feedback-side", { state: "attached" });
  await page.evaluate(() => {
    window.__feedbackRequests = [];
    const original = window.fetch;
    window.fetch = async (input, init = {}) => {
      const url = new URL(typeof input === "string" ? input : input.url, location.href);
      if (url.pathname.startsWith("/api/")) window.__feedbackRequests.push({
        path: url.pathname, query: Object.fromEntries(url.searchParams), method: (init.method || "GET").toUpperCase(),
        body: typeof init.body === "string" ? init.body : "",
      });
      if (url.pathname === "/api/super/feedback" && (window.__feedbackFailOnce || window.__feedbackUnauthorizedOnce)) {
        const unauthorized = !!window.__feedbackUnauthorizedOnce;
        window.__feedbackFailOnce = false;
        window.__feedbackUnauthorizedOnce = false;
        return new Response(JSON.stringify({ error: unauthorized ? "unauthorized" : "模拟网络失败" }), { status: unauthorized ? 401 : 500, headers: { "Content-Type": "application/json" } });
      }
      return original(input, init);
    };
  });
  return { context, page, errors };
}

async function checkOverflow(page) {
  const size = await page.evaluate(() => ({ scroll: document.documentElement.scrollWidth, width: innerWidth }));
  assert.ok(size.scroll <= size.width, `horizontal overflow: ${size.scroll} > ${size.width}`);
}

async function checkScreenshotPreview(page) {
  await page.waitForFunction(() => {
    const image = document.querySelector("#feedback-thumb");
    return image?.complete && image.naturalWidth > 0;
  });
  const size = await page.locator("#feedback-thumb").evaluate((image) => ({ width: image.naturalWidth, height: image.naturalHeight }));
  assert.ok(size.width >= 320 && size.height >= 400, `expected a real page screenshot, got ${size.width}x${size.height}`);
}

async function checkInvalidImageToast(page) {
  assert.match(await page.locator("#toasts").innerText(), /PNG、JPEG、GIF、WebP 或 SVG/);
  await page.locator("#toasts .toast").filter({ hasText: "PNG、JPEG" }).waitFor({ state: "hidden", timeout: 10000 });
}

async function dispatchFileEvent(page, selector, kind, { name, mime, screenshot }) {
  return page.locator(selector).evaluate((el, { kind, name, mime, base64 }) => {
    const bytes = Uint8Array.from(atob(base64), (c) => c.charCodeAt(0));
    const transfer = new DataTransfer();
    transfer.items.add(new File([bytes], name, { type: mime }));
    const init = { bubbles: true, cancelable: true, ...(kind === "drop" ? { dataTransfer: transfer } : { clipboardData: transfer }) };
    const event = kind === "drop" ? new DragEvent("drop", init) : new ClipboardEvent("paste", init);
    el.dispatchEvent(event);
    return event.defaultPrevented;
  }, { kind, name, mime, base64: screenshot.toString("base64") });
}

// The sidebar's feedback entry sits in the footer "more" menu.
async function openSideFeedback(page) {
  // The demo's corner badge sits over the footer's last button; it is not part of the app.
  await page.evaluate(() => document.querySelector(".demo-badge")?.remove());
  await page.locator("#foot-more").click();
  await page.locator("#feedback-side").click();
}

async function desktopFlow(browser) {
  const { context, page, errors } = await openDemo(browser);
  try {
    const previewMessage = page.locator("#super-thread .msg.assistant").filter({ has: page.locator("[data-feedback-entry]") }).first();
    await previewMessage.hover();
    const screenshot = await page.screenshot({ path: path.join(shots, "after-entry-desktop.png"), fullPage: true });
    await openSideFeedback(page);
    await page.waitForSelector("#feedback-dialog[open]");
    assert.equal(await page.locator("#feedback-anchor").isVisible(), false);
    await page.locator("#feedback-close").click();

    await page.locator('[data-menu="collie-menu"]').click();
    const menuLayout = await page.locator("#feedback-menu").evaluate((button) => {
      const style = getComputedStyle(button);
      const icon = button.querySelector("svg").getBoundingClientRect();
      return { display: style.display, align: style.alignItems, gap: style.gap, iconWidth: icon.width, iconHeight: icon.height };
    });
    assert.deepEqual(menuLayout, { display: "flex", align: "center", gap: "8px", iconWidth: 15, iconHeight: 15 });
    await page.screenshot({ path: path.join(shots, "after-menu-desktop.png"), fullPage: true });
    await page.locator("#feedback-menu").click();
    await page.waitForSelector("#feedback-dialog[open]");
    assert.equal(await page.locator("#collie-menu").isVisible(), false);
    await page.locator("#feedback-close").click();

    const message = page.locator("#super-thread .msg.assistant").filter({ has: page.locator("[data-feedback-entry]") }).first();
    await message.hover();
    await message.locator("[data-feedback-entry]").click();
    await page.waitForSelector("#feedback-dialog[open]");
    assert.match(await page.locator("#feedback-anchor-id").innerText(), /#e\d+/);
    await page.locator("#feedback-context-toggle").click();
    assert.match(await page.locator("#feedback-page").innerText(), /#\/collie/);
    await page.locator("#feedback-submit").click();
    assert.equal(await page.locator("#feedback-dialog").isVisible(), true, "native required validation must keep the sheet open");
    assert.equal(await page.evaluate(() => window.__feedbackRequests.filter((r) => r.path === "/api/super/feedback").length), 0);

    await page.locator("#feedback-description").fill("验收：消息操作栏在分享后消失");
    await page.locator("#feedback-file").setInputFiles({ name: "feedback.png", mimeType: "image/png", buffer: screenshot });
    await page.waitForSelector("#feedback-attachment:not([hidden])");
    await checkScreenshotPreview(page);
    await page.locator("#feedback-remove").click();
    assert.equal(await page.locator("#feedback-attachment").isVisible(), false);
    await page.locator("#feedback-file").setInputFiles({ name: "photo.heic", mimeType: "image/heic", buffer: screenshot });
    assert.equal(await page.locator("#feedback-attachment").isVisible(), false);
    await checkInvalidImageToast(page);
    const dropPrevented = await dispatchFileEvent(page, "#feedback-dialog", "drop", { name: "photo.heic", mime: "image/heic", screenshot });
    assert.equal(dropPrevented, true, "unsupported drops must not open the file in the browser");
    assert.equal(await page.locator("#feedback-description").inputValue(), "验收：消息操作栏在分享后消失");
    assert.equal(await page.locator("#feedback-attachment").isVisible(), false);
    await checkInvalidImageToast(page);
    await page.locator("#feedback-file").setInputFiles({ name: "feedback.png", mimeType: "image/png", buffer: screenshot });
    await checkScreenshotPreview(page);
    await page.evaluate(() => collieFeedbackDiagnostics.recordAPI("/api/example?token=automatic-secret", "GET", 500, 12));
    await checkOverflow(page);
    await page.screenshot({ path: path.join(shots, "after-dialog-desktop.png"), fullPage: true });
    await page.evaluate(() => { window.__feedbackFailOnce = true; });
    await page.locator("#feedback-description").press("Control+Enter");
    await page.waitForSelector("#feedback-error:not([hidden])");
    assert.equal(await page.locator("#feedback-dialog").isVisible(), true, "failed dispatch must preserve the draft");
    await page.locator("#feedback-submit").click();
    await page.waitForSelector("#feedback-dialog", { state: "hidden" });
    await page.waitForSelector("#toasts .toast");

    const requests = await page.evaluate(() => window.__feedbackRequests);
    const uploads = requests.filter((r) => r.path === "/api/uploads");
    assert.equal(uploads.length, 1, "retry must reuse the uploaded screenshot instead of uploading another copy");
    const upload = uploads[0];
    assert.equal(upload?.method, "POST", JSON.stringify(requests.map((r) => ({ path: r.path, method: r.method, query: r.query.machine }))));
    assert.equal(upload?.query.machine, "macbook");
    const feedbacks = requests.filter((r) => r.path === "/api/super/feedback");
    assert.equal(feedbacks.length, 2);
    const payload = JSON.parse(feedbacks[0].body);
    assert.equal(JSON.parse(feedbacks[1].body).client_id, payload.client_id);
    assert.equal(JSON.parse(feedbacks[1].body).screenshot, payload.screenshot);
    assert.equal(payload.description, "验收：消息操作栏在分享后消失");
    assert.match(payload.entry, /^e\d+$/);
    assert.ok(payload.client_id);
    assert.equal(payload.screenshot_machine, "macbook");
    assert.match(payload.screenshot, /^\/Users\/alex\/\.collie\/uploads\//);
    assert.equal(payload.diagnostics.route, "#/collie");
    assert.ok(!JSON.stringify(payload).includes("automatic-secret"));
    assert.ok(!JSON.stringify(payload).includes("?token="));

    const no = page.getByRole("button", { name: "不提交", exact: true }).last();
    await no.waitFor({ state: "visible" });
    await no.scrollIntoViewIfNeeded();
    await checkOverflow(page);
    await page.screenshot({ path: path.join(shots, "after-result-desktop.png"), fullPage: true });
    await no.click();
    await page.waitForFunction(() => window.__collieDemoFeedback && document.querySelector("#super-thread")?.textContent.includes("不提交"));
    const answer = (await page.evaluate(() => window.__feedbackRequests)).filter((r) => r.path === "/api/super/say").map((r) => JSON.parse(r.body)).find((body) => body.text === "不提交");
    assert.equal(answer.pick, true);
    await openSideFeedback(page);
    await page.locator("#feedback-description").fill("会话过期后的反馈草稿");
    await page.evaluate(() => { window.__feedbackUnauthorizedOnce = true; });
    await page.locator("#feedback-submit").click();
    await page.waitForSelector("#feedback-dialog", { state: "hidden" });
    assert.equal(await page.locator("#login").isVisible(), true);
    assert.equal(await page.locator("#app").isVisible(), false);
    assert.match(await page.locator("#toasts").innerText(), /登录已过期，请重新登录/);
    assert.deepEqual(errors, []);
  } finally {
    await context.close();
  }
}

async function mobileFlow(browser) {
  const { context, page, errors } = await openDemo(browser, { mobile: true, hash: "#/" });
  try {
    const screenshot = await page.screenshot({ path: path.join(shots, "after-entry-mobile.png"), fullPage: true });
    await openSideFeedback(page);
    await page.waitForSelector("#feedback-dialog[open]");
    await page.locator("#feedback-context-toggle").click();
    await page.locator("#feedback-description").fill("手机端反馈：设置页显示异常");
    const pastePrevented = await dispatchFileEvent(page, "#feedback-description", "paste", { name: "photo.heic", mime: "image/heic", screenshot });
    assert.equal(pastePrevented, true);
    assert.equal(await page.locator("#feedback-attachment").isVisible(), false);
    assert.equal(await page.locator("#feedback-description").inputValue(), "手机端反馈：设置页显示异常");
    await checkInvalidImageToast(page);
    await dispatchFileEvent(page, "#feedback-description", "paste", { name: "pasted.png", mime: "image/png", screenshot });
    await page.waitForSelector("#feedback-attachment:not([hidden])");
    await checkScreenshotPreview(page);
    const closeSize = await page.locator("#feedback-close").evaluate((el) => ({ width: el.getBoundingClientRect().width, height: el.getBoundingClientRect().height }));
    assert.ok(closeSize.width >= 44 && closeSize.height >= 44);
    await page.locator("#feedback-file").setInputFiles({
      name: "Screenshot_2026-12-10_21-15-30_com.example.longpackage.name.png", mimeType: "image/png", buffer: screenshot,
    });
    await checkScreenshotPreview(page);
    const remove = await page.locator("#feedback-remove").evaluate((el) => {
      const rect = el.getBoundingClientRect();
      return { left: rect.left, right: rect.right, width: rect.width, height: rect.height, viewport: innerWidth };
    });
    assert.ok(remove.width >= 44 && remove.height >= 44, `remove hit target=${remove.width}x${remove.height}`);
    assert.ok(remove.left >= 0 && remove.right <= remove.viewport, `remove button outside viewport: ${JSON.stringify(remove)}`);
    await checkOverflow(page);
    await page.screenshot({ path: path.join(shots, "after-dialog-mobile.png"), fullPage: true });
    await dispatchFileEvent(page, "#feedback-description", "paste", { name: "pasted.png", mime: "image/png", screenshot });
    await checkScreenshotPreview(page);
    await page.locator("#feedback-submit").click();
    await page.waitForSelector("#feedback-dialog", { state: "hidden" });
    assert.equal(await page.evaluate(() => location.hash), "#/collie", "global feedback entry must reveal the dispatched conversation");
    const feedback = (await page.evaluate(() => window.__feedbackRequests)).find((r) => r.path === "/api/super/feedback");
    const payload = JSON.parse(feedback.body);
    assert.equal(payload.entry, "");
    assert.equal(payload.screenshot_machine, "macbook");
    assert.match(payload.screenshot, /pasted\.(?:png|webp)$/);

    await page.getByRole("button", { name: "提交 issue", exact: true }).last().waitFor({ state: "visible" });
    await checkOverflow(page);
    await page.screenshot({ path: path.join(shots, "after-result-mobile.png"), fullPage: true });
    const message = page.locator("#super-thread .msg.assistant").filter({ has: page.locator("[data-feedback-entry]") }).first();
    await message.click();
    const button = message.locator("[data-feedback-entry]");
    await button.waitFor({ state: "visible" });
    const hitHeight = await button.evaluate((el) => parseFloat(getComputedStyle(el, "::after").height));
    assert.ok(hitHeight >= 44, `message feedback touch height=${hitHeight}`);
    await button.click();
    await page.waitForSelector("#feedback-dialog[open]");
    assert.equal(await page.locator("#feedback-anchor").isVisible(), true);
    assert.deepEqual(errors, []);
  } finally {
    await context.close();
  }
}

async function narrowDemoFlow(browser) {
  const { context, page, errors } = await openDemo(browser, { mobile: true, hash: "#/" });
  try {
    await page.setViewportSize({ width: 320, height: 700 });
    await openSideFeedback(page);
    await page.waitForSelector("#feedback-dialog[open]");
    await checkOverflow(page);
    assert.deepEqual(errors, []);
  } finally {
    await context.close();
  }
}

test("real browser feedback flow on desktop and mobile demo", { skip: !executablePath }, async () => {
  const { chromium } = require(process.env.COLLIE_TEST_PLAYWRIGHT || "playwright");
  shots = preserveShots ? process.env.COLLIE_FEEDBACK_SCREENSHOTS : mkdtempSync(path.join(tmpdir(), "collie-feedback-"));
  mkdirSync(shots, { recursive: true });
  const browser = await chromium.launch({ executablePath, headless: true, args: ["--no-sandbox"] });
  try {
    await desktopFlow(browser);
    await mobileFlow(browser);
    await narrowDemoFlow(browser);
    console.log(`feedback screenshots: ${shots}`);
  } finally {
    await browser.close();
    if (!preserveShots) rmSync(shots, { recursive: true, force: true });
  }
});
