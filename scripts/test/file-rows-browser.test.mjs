// Long files and diffs draw their first screens at once and the rest right
// after. These cases count rows; they do not time anything.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { after, before, test } from "node:test";
import { demoDir, installDemoRoute } from "./activity-log-browser-harness.mjs";
import { DEMO_URL, launchChromium } from "./mobile-5tab-browser-harness.mjs";

const LINES = 3000;
const ROW = "#fv-body :is(.fv-line, .fv-diff-row)";

let browser;
before(async () => { browser = await launchChromium(); });
after(async () => { await browser?.close(); });

// Runs in the page after the demo has replaced fetch.
function serveLongFiles(lines) {
  const code = (name) => Array.from({ length: lines }, (_, i) => `const ${name}${i + 1} = ${i + 1};`);
  const fetchNow = window.fetch.bind(window);
  window.fetch = async (input, init) => {
    const url = new URL(typeof input === "string" ? input : input.url, location.href);
    if (url.pathname === "/api/file" && url.searchParams.get("path") === "~/long/guide.md") {
      return new Response(init?.method === "HEAD" ? null : Array.from({ length: lines }, (_, i) => `## Part ${i + 1}\n\nText of part ${i + 1} with \`code\`.\n`).join("\n"), { headers: {
        "Content-Type": "application/octet-stream", "X-File-Kind": "text", "X-File-Size": "150000",
        "X-File-Path": encodeURIComponent("~/long/guide.md"), "X-File-Version": "a1b2c3d",
      } });
    }
    const name = (url.searchParams.get("path") || "").match(/^~\/long\/(\w+)\.js$/)?.[1];
    if (name && url.pathname === "/api/file") {
      return new Response(init?.method === "HEAD" ? null : code(name).join("\n") + "\n", { headers: {
        "Content-Type": "application/octet-stream", "X-File-Kind": "text", "X-File-Size": "60000",
        "X-File-Path": encodeURIComponent(`~/long/${name}.js`), "X-File-Version": "a1b2c3d",
      } });
    }
    if (name && url.pathname === "/api/file/diff") {
      return Response.json({ status: "modified", path: `${name}.js`, added: lines, removed: 0,
        patch: [`--- a/${name}.js`, `+++ b/${name}.js`, `@@ -0,0 +1,${lines} @@`, ...code(name).map((line) => "+" + line), ""].join("\n") });
    }
    return fetchNow(input, init);
  };
  // The row count each time the preview changes.
  window.__rows = [];
  new MutationObserver(() => window.__rows.push(document.querySelectorAll("#fv-body :is(.fv-line, .fv-diff-row)").length))
    .observe(document.querySelector("#fv-body"), { childList: true, subtree: true });
}

async function openPage(t, viewport) {
  const context = await browser.newContext({ viewport, serviceWorkers: "block", reducedMotion: "reduce" });
  t.after(() => context.close());
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context);
  const modules = readFileSync(`${demoDir}/app-modules.js`, "utf8").replace("const state = ", "const state = window.__app = ");
  await context.route("**/app-modules.js*", (route) => route.fulfill({ contentType: "text/javascript", body: modules }));
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  const errors = [];
  page.on("pageerror", (err) => errors.push(err.message));
  await page.goto(DEMO_URL + "?clean#/collie");
  await page.locator("#super-thread .msg").first().waitFor();
  await page.evaluate(serveLongFiles, LINES);
  t.after(() => assert.deepEqual(errors, []));
  return page;
}
const openFile = (page, name, options) => page.evaluate(([name, options]) => { window.__rows.length = 0; window.__app.openFile(`~/long/${name}.js`, false, options); }, [name, options]);
const drawn = (page) => page.evaluate(() => window.__rows.filter(Boolean));
const allDrawn = (page, count = LINES) => page.waitForFunction(([row, n]) => document.querySelectorAll(row).length === n, [ROW, count]);
const numbers = (page) => page.locator("#fv-body .fv-line").evaluateAll((els) => els.map((el) => Number(el.dataset.sourceLine)));

for (const viewport of [{ width: 390, height: 844 }, { width: 1440, height: 900 }]) {
  const size = `${viewport.width}px`;

  test(`${size}: a long file draws its first screens, then every line in order`, async (t) => {
    const page = await openPage(t, viewport);
    await openFile(page, "a");
    await allDrawn(page);
    const steps = await drawn(page);
    assert.ok(steps[0] < 300, `rows in the first draw: ${steps[0]}`);
    const filled = await page.evaluate(() => {
      const body = document.querySelector("#fv-body");
      const rows = body.querySelectorAll(".fv-line");
      const height = rows[0].getBoundingClientRect().height;
      return height * 160 > body.clientHeight;
    });
    assert.ok(filled, "the first rows cover the preview");
    assert.deepEqual(await numbers(page), Array.from({ length: LINES }, (_, i) => i + 1));
  });

  test(`${size}: a link to a far line lands there in the first draw`, async (t) => {
    const page = await openPage(t, viewport);
    await openFile(page, "a", { line: 2900 });
    await allDrawn(page);
    assert.equal((await drawn(page))[0], LINES);
    await page.waitForFunction(() => {
      const row = document.querySelector('#fv-body [data-source-line="2900"]').getBoundingClientRect();
      return row.top >= 0 && row.bottom <= innerHeight;
    });
  });

  test(`${size}: opening another file stops the first one from adding lines`, async (t) => {
    const page = await openPage(t, viewport);
    await openFile(page, "a");
    await page.waitForFunction((row) => document.querySelector(row), ROW);
    await openFile(page, "b");
    await page.waitForFunction(() => /const b1 /.test(document.querySelector("#fv-body").textContent));
    await allDrawn(page);
    assert.doesNotMatch(await page.locator("#fv-body").textContent(), /const a\d/);
    assert.deepEqual(await numbers(page), Array.from({ length: LINES }, (_, i) => i + 1));
  });

  test(`${size}: a long diff fills in the same way and keeps its place when reopened`, async (t) => {
    const page = await openPage(t, viewport);
    await openFile(page, "a");
    await allDrawn(page);
    await page.evaluate(() => { window.__rows.length = 0; });
    const toggle = page.locator("#fv-diff");
    await toggle.click();
    await allDrawn(page, LINES + 1); // the hunk header is a row too
    assert.ok((await drawn(page))[0] < 300, `rows in the first draw: ${(await drawn(page))[0]}`);
    const scrollTop = () => page.evaluate(() => document.querySelector("#fv-body").scrollTop);
    await page.evaluate(() => { document.querySelector("#fv-body").scrollTop = 20000; });
    const at = await scrollTop();
    assert.ok(at > 10000);
    await toggle.click();
    await allDrawn(page);
    await toggle.click();
    await allDrawn(page, LINES + 1);
    assert.equal(await scrollTop(), at);
  });

  test(`${size}: a long document draws its first screens, then the rest in order`, async (t) => {
    const page = await openPage(t, viewport);
    const headings = () => document.querySelectorAll("#fv-body .fv-md > h3").length;
    await page.evaluate(() => {
      window.__headings = [];
      new MutationObserver(() => window.__headings.push(document.querySelectorAll("#fv-body .fv-md > h3").length))
        .observe(document.querySelector("#fv-body"), { childList: true, subtree: true });
      window.__app.openFile("~/long/guide.md");
    });
    await page.waitForFunction((n) => document.querySelectorAll("#fv-body .fv-md > h3").length === n, LINES);
    const steps = (await page.evaluate(() => window.__headings)).filter(Boolean);
    assert.ok(steps[0] < 200, `headings in the first draw: ${steps[0]}`);
    assert.deepEqual(await page.locator("#fv-body .fv-md > h3").evaluateAll((els) => els.map((el) => el.textContent)),
      Array.from({ length: LINES }, (_, i) => `Part ${i + 1}`));

    // A link to a far line draws everything first.
    await page.evaluate(() => { window.__headings.length = 0; window.__app.openFile("~/long/guide.md", false, { line: 4000 }); });
    await page.waitForFunction(() => window.__headings.some(Boolean));
    assert.equal((await page.evaluate(() => window.__headings)).find(Boolean), LINES);
    assert.equal(await page.evaluate(headings), LINES);
  });
}
