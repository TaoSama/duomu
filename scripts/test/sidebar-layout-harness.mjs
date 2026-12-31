// Opens the demo with its sidebar in view, for the sidebar layout suites.
// Opt-in: set COLLIE_TEST_PLAYWRIGHT or COLLIE_TEST_CHROMIUM.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { readFileSync } from "node:fs";
import path from "node:path";
import { demoDir, installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwrightPath = process.env.COLLIE_TEST_PLAYWRIGHT || "";
const executablePath = process.env.COLLIE_TEST_CHROMIUM || "";
export const hasBrowser = Boolean(playwrightPath || executablePath);
const require = createRequire(import.meta.url);
export function launchBrowser() {
  const { chromium } = require(playwrightPath || "playwright");
  const options = { headless: true, args: ["--no-sandbox"] };
  if (executablePath) options.executablePath = executablePath;
  return chromium.launch(options);
}
// A leader on the demo's working, scheduled shop-web session with a child, so
// the parent row carries both a status dot and a timer clock.
const LEADERS = [
  { id: "lt-parent", state: "running", primitive: "/goal", title: "Leader: 首页暗色模式改造", pane: "w2:p1@macbook", machine_name: "macbook", alias: "cc", created_at: new Date(Date.now() - 25 * 60000).toISOString() },
  { id: "lt-child", parent: "lt-parent", state: "running", primitive: "/loop", title: "子任务：发布说明", pane: "w6:p1@macbook", machine_name: "macbook", alias: "cc", created_at: new Date(Date.now() - 14 * 60000).toISOString() },
];

export async function openDemo(browser, [width, height, mobile], { leaders = false } = {}) {
  const context = await browser.newContext({ viewport: { width, height }, isMobile: mobile, hasTouch: mobile, serviceWorkers: "block", locale: "zh-CN", reducedMotion: "reduce" });
  await installDemoRoute(context);
  const page = await context.newPage();
  if (leaders) {
    const original = readFileSync(path.join(demoDir, "demo.js"), "utf8");
    const marker = "entries, read: readPosition()";
    assert.ok(original.includes(marker), "demo snapshot injection point exists");
    const body = original.replace(marker, `entries, leaders: ${JSON.stringify(LEADERS)}, read: readPosition()`);
    await page.route("**/demo.js", (route) => route.fulfill({ contentType: "text/javascript", body }));
  }
  const errors = [];
  page.on("pageerror", (error) => errors.push(error.message));
  await page.goto("http://collie-test.local/#/", { waitUntil: "networkidle" });
  await page.locator("#app:not([hidden])").waitFor({ state: "visible" });
  if (mobile && width >= 600 && width <= 1000 && await page.locator("#app.sidebar-collapsed").count()) {
    await page.locator(".sidebar-toggle").tap();
    await page.locator(".side").waitFor({ state: "visible" });
  }
  await page.waitForSelector("#side-groups .item[data-row]");
  await page.evaluate(() => { document.querySelector(".demo-badge")?.remove(); localStorage.removeItem("duomu.sideProjects"); });
  return { context, page, errors };
}
export const view = (page, v) => page.evaluate((v) => document.querySelector(`#side-view button[data-view="${v}"]`).click(), v);
