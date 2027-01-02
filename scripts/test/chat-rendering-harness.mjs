// Opens the demo with long made-up conversations (scripts/bench/chat-fixture.mjs);
// the app's own functions are at window.testShared.
import assert from "node:assert/strict";
import { existsSync, readFileSync, statSync } from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import { demoDir } from "./activity-log-browser-harness.mjs";
import { pageWithScripts } from "./inline-scripts.mjs";
import { demoScript } from "../bench/chat-fixture.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
export const skip = !playwright;
export const ORIGIN = "http://chat-rendering.local";
const MIME = { ".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".svg": "image/svg+xml", ".png": "image/png", ".woff2": "font/woff2" };
export const PHONE = { width: 390, height: 844 }, DESKTOP = { width: 1440, height: 900 };
export let browser;
export async function launchChatPages() {
  if (!skip) browser = await createRequire(import.meta.url)(playwright).chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
}
export async function closeChatPages() { await browser?.close(); }

// For suites that look at one message, not at a long chat.
export const SHORT = { messages: 10, earlier: 0, panes: 0 };
export async function openChat(t, viewport, hash = "#/duomu", { size } = {}) {
  const mobile = viewport.width <= 760;
  const context = await browser.newContext({ viewport, isMobile: mobile, hasTouch: mobile, serviceWorkers: "block", locale: "zh-CN" });
  t.after(() => context.close());
  const script = demoScript(demoDir, 10, size);
  await context.route("**/*", (route) => {
    const url = new URL(route.request().url());
    if (url.origin !== ORIGIN) return route.abort();
    const file = path.resolve(demoDir, "." + (url.pathname === "/" ? "/index.html" : url.pathname));
    if (!file.startsWith(demoDir + path.sep) || !existsSync(file) || statSync(file).isDirectory()) return route.fulfill({ status: 404, body: "" });
    let body = url.pathname === "/demo.js" ? script : url.pathname === "/" ? pageWithScripts(demoDir) : readFileSync(file);
    if (url.pathname === "/app-thread-keep.js") body += "\nduomuApp.register(function* (shared) { yield {}; window.testShared = shared; });";
    return route.fulfill({ contentType: MIME[path.extname(file)] || "application/octet-stream", body });
  });
  const page = await context.newPage(), errors = [];
  page.on("pageerror", (err) => errors.push(err.message));
  t.after(() => assert.deepEqual(errors, []));
  await page.goto(ORIGIN + "/" + hash);
  await page.waitForSelector("#super-thread .msg", { state: "attached" });
  await settle(page);
  return page;
}
// Long enough for snapshots to arrive and returned rows to be laid out.
export async function settle(page) {
  await page.evaluate(async () => {
    for (let i = 0; i < 10; i++) await new Promise((r) => requestAnimationFrame(() => setTimeout(r, 40)));
    await new Promise((r) => requestIdleCallback(r, { timeout: 1000 }));
  });
  await page.waitForFunction(() => !document.querySelector("[data-returning]"));
  await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
}
export async function goto(page, hash, sel) {
  await page.evaluate((h) => { location.hash = h; }, hash);
  await page.waitForFunction((s) => document.querySelector(s)?.clientHeight && document.querySelector(s + " .msg"), sel);
  await settle(page);
}
export const pane = (k) => `#/p/${encodeURIComponent(`b${k}:p1`)}`;
