import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import { after, before, test } from "node:test";
import { demoDir, installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const origin = "http://collie-test.local";
let browser;

before(async () => {
  assert.ok(playwright, "Run scripts/check.sh to provision Chromium");
  browser = await createRequire(import.meta.url)(playwright).chromium.launch({
    executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined,
  });
});

after(async () => {
  await browser?.close();
});

async function withDemo({ mobile = false, patchDemo } = {}, run) {
  const context = await browser.newContext({
    viewport: mobile ? { width: 390, height: 844 } : { width: 1440, height: 900 },
    deviceScaleFactor: 2, isMobile: mobile, hasTouch: mobile,
    serviceWorkers: "block", reducedMotion: "reduce",
  });
  try {
    await installDemoRoute(context);
    const page = await context.newPage();
    page.setDefaultTimeout(8000);
    if (patchDemo) {
      const demo = readFileSync(path.join(demoDir, "demo.js"), "utf8");
      const body = patchDemo(demo);
      assert.notEqual(body, demo, "expected to patch the demo fixture");
      await page.route(origin + "/demo.js", (route) => route.fulfill({ contentType: "text/javascript", body }));
    }
    const errors = [];
    page.on("pageerror", (error) => errors.push(error.message));
    await page.goto(origin + "/?clean#/");
    await page.locator("#side-groups details.proj").first().waitFor();
    await run(page);
    assert.deepEqual(errors, []);
  } finally {
    await context.close();
  }
}

test("project launcher summary follows directory navigation and the submitted machine", () =>
  withDemo({}, async (page) => {
    await page.evaluate(() => {
      localStorage.setItem("duomu.recentDirs:macbook", JSON.stringify(["~/recent"]));
      const fetchDemo = window.fetch;
      window.fetch = (input, init = {}) => {
        const p = new URL(typeof input === "string" ? input : input.url, location.href).pathname;
        if (init.method === "POST" && /\/api\/agents(?:\/launch)?$/.test(p)) {
          window.launchRequest = JSON.parse(init.body);
          return Promise.resolve(Response.json({ pane_id: "w3:p1" }));
        }
        return fetchDemo(input, init);
      };
    });
    const add = page.locator('[data-proj-add^="macbook"][data-proj-add$="/shop-web"]').first();
    const edit = page.locator("#l-locked-dir-edit");
    const cwd = page.locator("#l-cwd");
    const summary = page.locator("#l-locked-dir-path");
    const machine = page.locator("#l-locked-dir-machine .pm-name");
    await add.click();
    assert.equal(await add.getAttribute("aria-expanded"), "true");
    assert.equal(await summary.textContent(), "~/code/shop-web");
    assert.equal(await machine.textContent(), "macbook");

    await edit.click();
    await page.locator("#dir-up").click();
    assert.equal(await cwd.inputValue(), "/Users/alex/code");
    assert.equal(await summary.textContent(), "~/code");
    await page.locator('#dirs li[data-d="notes"]').click();
    assert.equal(await summary.textContent(), "~/code/notes");
    await page.locator('#recent button[data-d="~/recent"]').click();
    assert.equal(await summary.textContent(), "~/recent");
    await cwd.fill("  ~/typed  ");
    assert.equal(await summary.textContent(), "~/typed");

    await page.locator("#l-machine-field button.pick").click();
    await page.locator('.pick-pop:not([hidden]) [role="option"][title="devbox"]').click();
    await edit.click();
    const displayedCwd = await summary.textContent();
    assert.equal(displayedCwd, "~");
    assert.equal(await machine.textContent(), "devbox");
    await page.locator("#launch-go").click();
    await page.waitForFunction(() => !!window.launchRequest);
    const payload = await page.evaluate(() => window.launchRequest);
    assert.equal(payload.cwd, displayedCwd);
    assert.equal(payload.machine, "");
    assert.equal(payload.require_cwd, true);
  }));

const longProject = "shop-" + "inventory".repeat(9);
const menuCases = [
  { name: "390px long project", project: longProject, mobile: true, patchDemo: (demo) => demo.replaceAll("/home/alex/code/shop-api", "/home/alex/code/" + longProject) },
  { name: "single computer", project: "shop-api", patchDemo: (demo) => demo.replace("  const agent = ", "  machines.splice(1);\n  const agent = ") },
];

for (const scenario of menuCases) {
  test(`both project menus keep the computer visible with ${scenario.name}`, () =>
    withDemo(scenario, async (page) => {
      const summary = page.locator('#side-groups details.proj > summary').filter({
        has: page.locator(".gname", { hasText: new RegExp(`^${scenario.project}$`) }),
      }).first();
      await summary.locator("[data-proj-more]").click();
      await assertMenuHeader(page.locator("#proj-more-pop:not([hidden])"), scenario);
      await page.keyboard.press("Escape");
      await page.locator("#proj-more-pop[hidden]").waitFor({ state: "hidden" });
      await summary.focus();
      await page.keyboard.press("Shift+F10");
      await assertMenuHeader(page.locator("#ctx-pop:not([hidden])"), scenario);
    }));
}

async function assertMenuHeader(menu, scenario) {
  await menu.waitFor();
  const title = menu.locator(".dir-pop-name");
  const chip = menu.locator(".proj-machine");
  assert.equal(await title.textContent(), scenario.project);
  assert.equal(await chip.locator(".pm-name").textContent(), "devbox");
  const metrics = await menu.locator(".dir-pop-head-row").evaluate((row) => {
    const label = row.querySelector(".dir-pop-name");
    const badge = row.querySelector(".proj-machine").getBoundingClientRect();
    return {
      ellipsized: label.scrollWidth > label.clientWidth && getComputedStyle(label).textOverflow === "ellipsis",
      chipFits: badge.width > 0 && badge.left >= row.getBoundingClientRect().left &&
        badge.right <= Math.min(row.getBoundingClientRect().right + 1, innerWidth),
    };
  });
  assert.equal(metrics.chipFits, true);
  if (scenario.mobile) assert.equal(metrics.ellipsized, true);
}
