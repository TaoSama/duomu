import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { readFile } from "node:fs/promises";
import { after, before, test } from "node:test";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const demoDir = process.env.DUOMU_TEST_DEMO_DIR;
const require = createRequire(import.meta.url);
const origin = "https://collie-conv-retry-test.example";
const assets = demoDir ? new URL(`file://${demoDir.replace(/\/?$/, "/")}`) : new URL("../../docs/demo/", import.meta.url);
const types = {
  html: "text/html; charset=utf-8",
  js: "text/javascript; charset=utf-8",
  css: "text/css; charset=utf-8",
  svg: "image/svg+xml",
  png: "image/png",
  woff2: "font/woff2",
};
const hasChinese = (s) => /[\u4e00-\u9fff]/.test(String(s || ""));

let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const { chromium } = require(playwright);
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await chromium.launch(options);
});
after(async () => { await browser?.close(); });

async function mountConvRetryDemo(context) {
  const demo = await readFile(new URL("demo.js", assets), "utf8");
  const injectedWorker = {
    name: "larkx-dev-chat",
    kind: "claude",
    machine: "",
    status: "idle",
    recovery: "error",
    last_error: "API Error: 429 quota exceeded, weekly limit reached",
    failed_trigger: "t9001",
    conv: "larkx:oc_dev",
    conv_name: "Dev Group",
    thread: "ext:larkx:oc_dev",
    pane_id: "w-lark:p1",
    created_at: "2026-12-23T08:00:00Z",
  };
  const injectedAgent = {
    pane_id: "w-lark:p1",
    workspace_id: "w-lark",
    name: "larkx-dev-chat",
    kind: "claude",
    status: "idle",
    is_agent: true,
    cwd: "/tmp/demo",
    topic: "[collie] 1 new event #t9001 · ext:larkx",
  };
  const injectedCollieErr = {
    id: "e-conv-err-1",
    role: "collie",
    thread: "chat:main",
    text: "Dedicated agent larkx-dev-chat hit quota limit.",
    ref: "larkx-dev-chat",
    tone: "error",
    retry_trigger: "t9001",
    at: "2026-12-23T08:01:00Z",
  };
  const injectedEventErr = {
    id: "e-conv-err-2",
    role: "event",
    thread: "chat:main",
    text: "Failed to start dedicated agent for Dev Group.",
    ref: "t9002",
    tone: "error",
    retry_trigger: "t9002",
    at: "2026-12-23T08:02:00Z",
  };

  let fixture = demo.replace("  const pinnedIds", `
    agents.push(agent(${JSON.stringify(injectedAgent)}));
    workers.unshift(${JSON.stringify(injectedWorker)});
    entries.push(${JSON.stringify(injectedCollieErr)}, ${JSON.stringify(injectedEventErr)});
    window.__convRetryCalls = [];
    const pinnedIds`);
  fixture = fixture.replace(
    'if (p === "/api/super/conv/retry-channel" && method === "POST") {',
    `if (p === "/api/super/conv/retry-channel" && method === "POST") {
      window.__convRetryCalls.push(body);`,
  );
  fixture = fixture.replace(
    "router: { alive: true,",
    `router: { fallback: {
      phase: "active",
      current_slot_id: "backup1",
      current_slot_number: 1,
      primary: { kind: "claude", machine: "", alias: "ccl-main" },
      current: { kind: "codex", machine: "", alias: "codex-b1" },
      slots: [
        { id: "backup1", kind: "codex", machine: "", alias: "codex-b1", number: 1, status: "active" },
        { id: "backup2", kind: "antigravity", machine: "", alias: "agy-b2", number: 2, status: "healthy" },
      ],
    }, alive: true,`,
  );
  assert.notEqual(fixture, demo, "demo.js fixture injection failed");

  await context.route("**/*", async (route) => {
    const url = new URL(route.request().url());
    if (url.origin !== origin) return route.abort();
    const rel = url.pathname.slice(1) || "index.html";
    if (rel === "demo.js") return route.fulfill({ contentType: types.js, body: fixture });
    const contentType = types[rel.split(".").pop()];
    if (!contentType || !/^[-\w./]+$/.test(rel) || rel.includes("..")) return route.fulfill({ status: 404 });
    try {
      return route.fulfill({ contentType, body: await readFile(new URL(rel, assets)) });
    } catch (error) {
      if (error.code !== "ENOENT") throw error;
      return route.fulfill({ status: 404 });
    }
  });
}

async function openPage(t, { width, height, mobile, lang }) {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
    hasTouch: mobile,
    isMobile: mobile,
    locale: lang === "en" ? "en-US" : "zh-CN",
    colorScheme: "light",
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  t.after(() => context.close());
  const errors = [];
  await mountConvRetryDemo(context);
  await context.addInitScript((lg) => {
    localStorage.setItem("duomu.theme", "light");
    localStorage.removeItem("duomu.skin");
    localStorage.setItem("duomu.lang", JSON.stringify(lg));
  }, lang);
  const page = await context.newPage();
  page.setDefaultTimeout(5000);
  page.on("pageerror", (err) => errors.push(err.message));
  t.after(() => assert.deepEqual(errors, [], `${width}/${lang}: page errors`));
  return page;
}

const viewports = [
  { name: "desktop-1440", width: 1440, height: 900, mobile: false },
  { name: "mobile-390", width: 390, height: 844, mobile: true },
];

for (const vp of viewports) {
  for (const lang of ["zh", "en"]) {
    test(`conv retry menu works across crew chip, main chat rows, and pane banner at ${vp.name} (${lang})`, async (t) => {
      const page = await openPage(t, { ...vp, lang });
      await page.goto(origin + "/#/collie", { waitUntil: "networkidle" });

      // 1. Top crew-strip error chip: clean conv title + adjacent retry button.
      const errorChip = page.locator('#crew a.chip.tier-error[href="#/p/w-lark%3Ap1"]');
      await errorChip.waitFor({ state: "visible" });
      const chipText = await errorChip.textContent();
      assert.match(chipText, /Dev Group/, `${vp.name}/${lang}: chip should show conv_name`);
      assert.doesNotMatch(chipText, /\[collie\] 1 new event/, `${vp.name}/${lang}: chip must hide raw prompt`);

      const crewRetryBtn = page.locator('#crew button.chip.tier-error-act[data-trigger="t9001"]');
      await crewRetryBtn.waitFor({ state: "visible" });
      const crewBtnText = (await crewRetryBtn.textContent()).trim();
      if (lang === "en") {
        assert.equal(hasChinese(chipText), false, `EN chip leaked Chinese: ${chipText}`);
        assert.equal(hasChinese(crewBtnText), false, `EN crew retry button leaked Chinese: ${crewBtnText}`);
      } else {
        assert.equal(crewBtnText, "换通道重试");
      }

      // Open popover from crew chip and verify geometry + i18n.
      await crewRetryBtn.click();
      const menu = page.locator("#conv-retry-menu");
      await menu.waitFor({ state: "visible" });
      const menuGeom = await page.evaluate(() => {
        const m = document.getElementById("conv-retry-menu");
        const r = m.getBoundingClientRect();
        const items = [...m.querySelectorAll('[role="menuitem"]')].map((b) => ({
          id: b.dataset.convRetryPick,
          text: b.textContent.trim(),
          h: b.getBoundingClientRect().height,
        }));
        return {
          left: r.left,
          right: r.right,
          bottom: r.bottom,
          vw: window.innerWidth,
          vh: window.innerHeight,
          overflowX: document.documentElement.scrollWidth > window.innerWidth,
          items,
        };
      });
      assert.equal(menuGeom.overflowX, false, `${vp.name}/${lang}: no horizontal overflow with menu open`);
      assert.ok(menuGeom.left >= 0 && menuGeom.right <= menuGeom.vw + 1, `${vp.name}/${lang}: menu fits viewport horizontally (${JSON.stringify(menuGeom)})`);
      assert.ok(menuGeom.items.length >= 3, `${vp.name}/${lang}: expected active/default/backup options`);
      if (lang === "en") {
        for (const it of menuGeom.items) {
          assert.equal(hasChinese(it.text), false, `EN menu item leaked Chinese: ${it.text}`);
        }
      }
      if (vp.mobile) {
        for (const it of menuGeom.items) {
          assert.ok(it.h >= 43.5, `mobile menu item height ${it.h} >= 44`);
        }
      }

      // Close menu via Escape, then test main-chat collie error row & event error row.
      await page.keyboard.press("Escape");
      await menu.waitFor({ state: "hidden" });

      const collieRetry = page.locator('.say [data-id="e-conv-err-1"] button[data-conv-retry-menu][data-trigger="t9001"]');
      await collieRetry.waitFor({ state: "visible" });
      const eventRetry = page.locator('.event[data-id="e-conv-err-2"] button[data-conv-retry-menu][data-trigger="t9002"]');
      await eventRetry.waitFor({ state: "visible" });
      if (lang === "en") {
        assert.equal(hasChinese(await collieRetry.textContent()), false);
        assert.equal(hasChinese(await eventRetry.textContent()), false);
      }

      // Click event row retry button and pick backup2.
      await eventRetry.click();
      await menu.waitFor({ state: "visible" });
      await menu.locator('[data-conv-retry-pick="backup2"]').click();
      await menu.waitFor({ state: "hidden" });
      await page.waitForFunction(() => window.__convRetryCalls.length === 1);

      // 2. Navigate to the failed pane and test #worker-error banner retry button.
      await page.evaluate(() => { location.hash = "#/p/w-lark%3Ap1"; });
      const paneRetry = page.locator("#worker-error-retry");
      await paneRetry.waitFor({ state: "visible" });
      const paneRetryText = (await paneRetry.textContent()).trim();
      if (lang === "en") {
        assert.equal(hasChinese(paneRetryText), false, `EN pane retry leaked Chinese: ${paneRetryText}`);
      }
      const paneOverflow = await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth);
      assert.equal(paneOverflow, false, `${vp.name}/${lang}: pane view has no horizontal overflow`);

      await paneRetry.click();
      await menu.waitFor({ state: "visible" });
      await menu.locator('[data-conv-retry-pick="active"]').click();
      await menu.waitFor({ state: "hidden" });
      await page.waitForFunction(() => window.__convRetryCalls.length === 2);

      const calls = await page.evaluate(() => window.__convRetryCalls);
      assert.equal(calls.length, 2, `${vp.name}/${lang}: expected 2 retry POST calls`);
      assert.deepEqual(calls[0], { trigger_id: "t9002", worker: "", channel_id: "backup2" });
      assert.deepEqual(calls[1], { trigger_id: "t9001", worker: "larkx-dev-chat", channel_id: "active" });
    });
  }
}
