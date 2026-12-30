// The page as people load it, one request per script, next to the page with its
// scripts inside that most browser suites open (inline-scripts.mjs).
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const ORIGIN = "http://collie-test.local";
const PANE = "w4:p1";
let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  browser = await createRequire(import.meta.url)(playwright).chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
});
after(async () => { await browser?.close(); });

async function open(t, { separateScripts, hash = "#/collie", prepare } = {}) {
  const context = await browser.newContext({ viewport: { width: 1280, height: 900 }, serviceWorkers: "block", locale: "zh-CN", reducedMotion: "reduce" });
  t.after(() => context.close());
  await installDemoRoute(context, { separateScripts });
  await prepare?.(context);
  const page = await context.newPage(), errors = [], fetched = [];
  page.on("pageerror", (err) => errors.push(err.message));
  page.on("request", (req) => { if (req.resourceType() === "script") fetched.push(new URL(req.url()).pathname.slice(1)); });
  t.after(() => assert.deepEqual(errors, []));
  await page.goto(`${ORIGIN}/${hash}`, { waitUntil: "networkidle" });
  await page.waitForFunction(() => !document.querySelector("#app").hidden);
  return { page, fetched };
}

// Names in the order the browser ran them, wherever each script came from.
const ranScripts = (page) => page.evaluate(() => [...document.scripts].flatMap((node) => {
  const name = node.src ? new URL(node.src).pathname.slice(1) : node.dataset.from;
  return name ? [name] : [];
}));

test("both ways of loading run the same scripts in the same order", async (t) => {
  const separate = await open(t, { separateScripts: true }), inside = await open(t);
  const names = await ranScripts(separate.page);
  assert.ok(names.length > 200, `${names.length} scripts`);
  assert.deepEqual([...new Set(separate.fetched)].sort(), [...new Set(names)].sort(), "each script has its own request");
  assert.deepEqual(await ranScripts(inside.page), names);
  // Suites search the page's text, so it must hold no source code.
  const sourceText = (page) => page.evaluate(() => [...document.scripts].reduce((sum, node) => sum + node.text.length, 0));
  assert.equal(await sourceText(inside.page), await sourceText(separate.page));
  assert.ok(inside.fetched.length < names.length / 10, `${inside.fetched.length} scripts still have a request`);
});

test("a terminal script that fails to load says so, and loads after a retry", async (t) => {
  let failing = true, asked = 0;
  const { page } = await open(t, {
    separateScripts: true,
    hash: `#/p/${encodeURIComponent(PANE)}`,
    prepare: async (context) => {
      await context.addInitScript((pane) => localStorage.setItem("duomu.paneModes", JSON.stringify([[pane, "screen"]])), PANE);
      await context.route("**/vendor/xterm.js", (route) => { asked++; return failing ? route.abort() : route.fallback(); });
    },
  });
  const retry = page.locator("#screen").getByRole("button", { name: "重新加载终端" });
  await retry.waitFor();
  await page.getByText("终端组件加载失败").first().waitFor();
  assert.equal(await page.evaluate(() => typeof window.Terminal), "undefined");
  failing = false;
  await retry.click();
  await page.locator("#screen .xterm").waitFor();
  assert.equal(await retry.count(), 0);
  assert.equal(asked, 2);
});
