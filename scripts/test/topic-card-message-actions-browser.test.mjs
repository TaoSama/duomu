import assert from "node:assert/strict";
import { mkdir, readFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { join } from "node:path";
import { after, before, test } from "node:test";
import { demoDir, installDemoRoute } from "./activity-log-browser-harness.mjs";
import { assertTappable } from "./touch-hit-assert.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const screenshots = process.env.DUOMU_TOPIC_ACTION_SCREENSHOTS;
let browser;
before(async () => {
  if (playwright) browser = await createRequire(import.meta.url)(playwright).chromium.launch();
});
after(async () => { await browser?.close(); });

function installTopics(snapshot, { shortcuts, content }) {
  const topic = "Release checklist";
  const nextTopic = "Documentation";
  const at = new Date(Date.now() - 60_000).toISOString();
  const answer = {
    id: "e2", at, topic, role: content === "user" ? "user" : "collie",
    text: "The release checklist is ready for review.",
  };
  if (content === "options") answer.options = ["Review now", "Review later"];
  if (content === "files") {
    answer.text += "\n\n```sh\ngo test ./...\n```";
    answer.files = [{ name: "report.txt", path: "/example/report.txt" }];
  }
  return {
    ...snapshot,
    entries: [
      { id: "e1", at, topic, role: "user", text: "Prepare the release checklist." },
      answer,
      { id: "e3", at, topic: nextTopic, role: "user", text: "Update the installation guide." },
    ],
    topics: [{ name: topic, color: 2 }, { name: nextTopic, color: 1 }],
    pending: answer.options ? [{ ...answer, summary: answer.text }] : [],
    pinned: [], earlier: false, prompt_buttons: shortcuts,
  };
}

// Serve the demo frontend with a deterministic main-chat response for both fetch and SSE.
async function routeTopics(context, scenario) {
  await installDemoRoute(context);
  const demo = await readFile(join(demoDir, "demo.js"), "utf8");
  await context.route("http://collie-test.local/demo.js", route =>
    route.fulfill({ contentType: "application/javascript", body: demo + `
;(() => {
  const fixture = snapshot => (${installTopics})(snapshot, ${JSON.stringify(scenario)});
  const fetchDemo = window.fetch.bind(window);
  window.fetch = async (input, init) => {
    const response = await fetchDemo(input, init);
    if (new URL(input, location.href).pathname === "/api/super") {
      return Response.json(fixture(await response.json()));
    }
    return response;
  };
  const emit = EventSource.prototype.emit;
  EventSource.prototype.emit = function (type, data) {
    return emit.call(this, type, type === "super" ? fixture(data) : data);
  };
})();
` }));
}

async function clickFromMessage(page, body, button, mobile) {
  const target = await button.evaluate(node => {
    const r = node.getBoundingClientRect();
    window.topicActionClick = null;
    document.addEventListener("click", event => {
      const hit = event.target.closest("button");
      window.topicActionClick = hit === node ? node.getAttribute("aria-label") : event.target.closest("[id]")?.id;
    }, { capture: true, once: true });
    return { x: r.x + r.width / 2, y: r.y + r.height / 2 };
  });
  if (mobile) {
    await page.touchscreen.tap(target.x, target.y);
  } else {
    const start = await body.boundingBox();
    await page.mouse.move(start.x + start.width / 2, start.y + start.height / 2);
    await page.mouse.move(target.x, target.y, { steps: 12 });
    await page.mouse.click(target.x, target.y);
  }
  return page.evaluate(() => window.topicActionClick);
}

const cases = [
  { name: "desktop-options-on", shortcuts: true, content: "options" },
  { name: "desktop-options-off", shortcuts: false, content: "options" },
  { name: "compact-dark-text", shortcuts: true, content: "text", width: 960, theme: "dark" },
  { name: "desktop-files", shortcuts: true, content: "files" },
  { name: "desktop-user", shortcuts: true, content: "user" },
  { name: "desktop-no-wash", shortcuts: true, content: "text", washes: false },
  { name: "mobile-options-on", shortcuts: true, content: "options", width: 390, height: 844, mobile: true },
];
for (const scenario of cases) {
  test(`topic message actions: ${scenario.name}`, { skip: !playwright }, async t => {
    const { width = 1440, height = 900, mobile = false, theme = "light", washes = true } = scenario;
    const context = await browser.newContext({
      viewport: { width, height }, deviceScaleFactor: 2, isMobile: mobile, hasTouch: mobile,
      locale: "en-US", serviceWorkers: "block", reducedMotion: "reduce",
    });
    t.after(() => context.close());
    await routeTopics(context, scenario);
    const page = await context.newPage();
    page.setDefaultTimeout(8000);
    const errors = [];
    page.on("pageerror", error => errors.push(error.message));
    await page.addInitScript(({ theme, washes }) => {
      localStorage.setItem("duomu.theme", JSON.stringify(theme));
      localStorage.setItem("duomu.topicWashes", JSON.stringify(washes));
    }, { theme, washes });
    await page.goto("http://collie-test.local/#/collie");
    const row = page.locator('#super-thread > [data-pt-end]:has([data-id="e2"])');
    const msg = row.locator('[data-id="e2"]');
    const body = msg.getByText("The release checklist is ready for review.", { exact: true });
    const acts = row.locator(".msg-acts");
    await row.waitFor();
    await page.evaluate(() => document.fonts.ready);
    if (scenario.content === "options") await msg.locator(".reply-opt[data-opt]").first().waitFor();
    if (scenario.content === "files") {
      await msg.locator(".md-code").waitFor();
      await msg.locator(".reply-file").waitFor();
    }
    if (mobile) await body.tap();
    else await body.hover();

    const cards = page.locator(".pt-washes > .pt-wash");
    if (washes) await cards.nth(1).waitFor();
    else assert.equal(await cards.count(), 0);
    const gap = await cards.evaluateAll(([upper, lower]) =>
      lower ? lower.getBoundingClientRect().top - upper.getBoundingClientRect().bottom : null);
    const margin = await acts.evaluate(node => getComputedStyle(node).marginBottom);
    const shortcut = acts.locator("[data-prompt-button]").first();
    const shortcutHeight = await shortcut.isVisible() ? (await shortcut.boundingBox()).height : 0;
    const overflow = await page.locator("#super-thread").evaluate(node => node.scrollWidth - node.clientWidth);
    if (screenshots) {
      await mkdir(screenshots, { recursive: true });
      await page.screenshot({ path: join(screenshots, scenario.name + ".png") });
    }

    const expected = ["Copy", "Quote reply"];
    const hits = [];
    if (washes) {
      for (const name of expected) {
        await page.evaluate(() => document.activeElement.blur());
        hits.push(await clickFromMessage(page, body, acts.getByRole("button", { name, exact: true }), mobile));
      }
    }
    t.diagnostic(JSON.stringify({ gap, margin, hits, shortcutHeight, overflow }));
    if (washes) {
      assert.ok(gap > 0, `adjacent topic cards must be separated (got ${gap}px)`);
      assert.deepEqual(hits, expected);
      assert.match(await page.locator("#re-draft").innerText(), /release checklist is ready/);
    }
    assert.equal(margin, "0px");
    const hasShortcuts = scenario.shortcuts && scenario.content !== "user";
    if (hasShortcuts && mobile) await assertTappable(shortcut, "shortcut");
    else assert.equal(shortcutHeight, hasShortcuts ? 32 : 0);
    assert.equal(overflow, 0);
    assert.deepEqual(errors, []);
  });
}
