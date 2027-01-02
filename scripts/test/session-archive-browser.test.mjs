import assert from "node:assert/strict";
import { mkdirSync } from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const origin = "http://collie-test.local";
const screenshotDir = process.env.ARCHIVE_SCREENSHOT_DIR || "";
let browser;

before(async () => {
  assert.ok(playwright, "Run scripts/check.sh to provision Chromium");
  if (screenshotDir) mkdirSync(screenshotDir, { recursive: true });
  browser = await createRequire(import.meta.url)(playwright).chromium.launch({
    executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined,
  });
});

after(async () => {
  await browser?.close();
});

async function withDemo({ width = 1440, height = 900, mobile = false, lang = "zh-CN" } = {}, run) {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
    isMobile: mobile,
    hasTouch: mobile,
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  try {
    await installDemoRoute(context);
    const page = await context.newPage();
    page.setDefaultTimeout(8000);
    await page.addInitScript((chosenLang) => {
      localStorage.setItem("duomu.lang", chosenLang);
    }, lang);
    const errors = [];
    page.on("pageerror", (error) => errors.push(error.message));
    await page.goto(origin + "/?clean#/");
    await page.locator("#app:not([hidden])").waitFor({ state: "visible" });
    const toggle = page.locator("#v-duomu .sidebar-toggle, .sidebar-toggle").first();
    if (await page.locator("#app.sidebar-collapsed").count() && await toggle.isVisible()) {
      await toggle.click();
    }
    await page.locator("#side-groups details.proj").first().waitFor({ state: "visible" });
    await run(page);
    assert.deepEqual(errors, []);
  } finally {
    await context.close();
  }
}

async function installFetchSpy(page, { failStopMessage = "" } = {}) {
  await page.evaluate((failMsg) => {
    window.__archiveCalls = [];
    const origFetch = window.fetch.bind(window);
    window.fetch = async (input, init = {}) => {
      const url = new URL(typeof input === "string" ? input : input.url, location.href).pathname;
      const body = typeof init.body === "string" ? JSON.parse(init.body) : null;
      if (init.method === "POST" && (
        url === "/api/marks" ||
        url === "/api/super/stop" ||
        /\/api\/panes\/.+\/close$/.test(url) ||
        /\/api\/sessions\/.+\/(?:archive|unarchive)$/.test(url)
      )) {
        window.__archiveCalls.push({ url, body });
        if (failMsg && (url === "/api/super/stop" || /\/api\/panes\/.+\/close$/.test(url))) {
          return Response.json({ error: failMsg }, { status: 502 });
        }
        if (/\/api\/panes\/.+\/close$/.test(url) || url === "/api/super/stop") {
          return Response.json({ ok: true });
        }
        if (/\/api\/sessions\/.+\/(?:archive|unarchive)$/.test(url)) {
          return Response.json({ ok: true, note: "" });
        }
      }
      return origFetch(input, init);
    };
  }, failStopMessage);
}

async function openRowArchiveDialog(page, rowId) {
  const row = page.locator(`#side-groups .item[data-row="${rowId}"]`).first();
  await row.waitFor();
  await row.click({ button: "right" });
  const archiveBtn = page.locator('#ctx-pop:not([hidden]) [data-ctx="archive"]');
  await archiveBtn.waitFor();
  await archiveBtn.click();
  await page.locator("#ask[open]").waitFor();
  await page.waitForFunction(() => {
    const dlg = document.querySelector("#ask");
    return !!dlg?.open && parseFloat(getComputedStyle(dlg).opacity) >= 0.99 &&
      dlg.getAnimations().every((a) => a.playState === "finished");
  });
}

async function openProjectArchiveDialog(page, projectName) {
  const summary = page.locator("#side-groups details.proj > summary").filter({
    has: page.locator(".gname", { hasText: new RegExp(`^${projectName}$`) }),
  }).first();
  await summary.waitFor();
  await summary.locator("[data-proj-more]").click();
  const archiveBtn = page.locator('#proj-more-pop:not([hidden]) [data-more-proj="archive"]');
  await archiveBtn.waitFor();
  await archiveBtn.click();
  await page.locator("#ask[open]").waitFor();
  await page.waitForFunction(() => {
    const dlg = document.querySelector("#ask");
    return !!dlg?.open && parseFloat(getComputedStyle(dlg).opacity) >= 0.99 &&
      dlg.getAnimations().every((a) => a.playState === "finished");
  });
}

async function assertDialogLayout(page, { twoChoice = true } = {}) {
  const metrics = await page.evaluate(() => {
    const dlg = document.querySelector("#ask");
    const ok = document.querySelector("#ask-ok");
    const alt = document.querySelector("#ask-alt");
    const cancel = document.querySelector("[data-ask-cancel]");
    const dr = dlg.getBoundingClientRect();
    const btnTokenH = parseFloat(getComputedStyle(document.documentElement).getPropertyValue("--btn-h"));
    const rects = [ok, alt, cancel].filter((el) => !el.hidden).map((el) => {
      const r = el.getBoundingClientRect();
      return {
        id: el.id || "cancel",
        height: r.height,
        width: r.width,
        clipped: el.scrollWidth > el.clientWidth + 1,
        fontSize: parseFloat(getComputedStyle(el).fontSize),
        top: r.top,
        bottom: r.bottom,
      };
    });
    return {
      overflowX: document.documentElement.scrollWidth > document.documentElement.clientWidth,
      dlgTop: dr.top,
      dlgBottom: dr.bottom,
      dlgHeight: dr.height,
      innerHeight: window.innerHeight,
      innerWidth: window.innerWidth,
      btnTokenH,
      hasChoiceClass: dlg.classList.contains("ask-choice"),
      rects,
    };
  });
  assert.equal(metrics.overflowX, false, "page must not overflow horizontally");
  assert.ok(metrics.dlgTop >= 0 && metrics.dlgBottom <= metrics.innerHeight, `dialog must fit vertically (${metrics.dlgTop}..${metrics.dlgBottom} in ${metrics.innerHeight})`);
  for (const btn of metrics.rects) {
    if (twoChoice) {
      assert.ok(
        Math.abs(btn.height - metrics.btnTokenH) <= 0.5,
        `${btn.id} height ${btn.height}px must match --btn-h (${metrics.btnTokenH}px)`,
      );
    }
    assert.equal(btn.clipped, false, `${btn.id} label must not clip`);
  }
  assert.equal(metrics.hasChoiceClass, twoChoice, `ask-choice class expected ${twoChoice}`);
  return metrics;
}

test("running Codex and Claude archive choices execute keep-running vs stop-and-archive cleanly", () =>
  withDemo({}, async (page) => {
    await installFetchSpy(page);

    // Running Codex: keep running skips pane/close and native archive.
    await openRowArchiveDialog(page, "w3:p1");
    assert.equal(await page.locator("#ask-ok").textContent(), "仅归档，后台继续");
    assert.equal(await page.locator("#ask-alt").textContent(), "停止并归档");
    assert.equal(await page.locator("#ask-alt").isHidden(), false);
    assert.equal(await page.locator("#ask-alt").evaluate((el) => el.classList.contains("danger")), true);
    await page.locator("#ask-ok").click();
    await page.locator("#ask:not([open])").waitFor({ state: "attached" });
    await page.waitForFunction(() => window.__archiveCalls.length >= 1);
    const codexKeepCalls = await page.evaluate(() => window.__archiveCalls.splice(0));
    assert.deepEqual(codexKeepCalls.map((c) => c.url), ["/api/marks"]);
    assert.equal(codexKeepCalls[0].body.collie_archived, true);

    // Running Claude: stop-and-archive closes pane first, then marks and archives.
    await openRowArchiveDialog(page, "w2:p1@macbook");
    await page.locator("#ask-alt").click();
    await page.locator("#ask:not([open])").waitFor({ state: "attached" });
    await page.waitForFunction(() => window.__archiveCalls.length >= 3);
    const claudeStopCalls = await page.evaluate(() => window.__archiveCalls.splice(0));
    assert.equal(claudeStopCalls.length, 3);
    assert.match(claudeStopCalls[0].url, /\/api\/panes\/.+\/close$/);
    assert.equal(claudeStopCalls[1].url, "/api/marks");
    assert.match(claudeStopCalls[2].url, /\/api\/sessions\/.+\/archive$/);
    assert.equal(claudeStopCalls[2].body.just_closed, true);

    // Idle Codex keeps today's single-choice confirmation and existing ask button height on desktop.
    await openRowArchiveDialog(page, "w9:p1");
    assert.equal(await page.locator("#ask-alt").isHidden(), true);
    assert.equal(await page.locator("#ask-ok").textContent(), "归档");
    const singleMetrics = await assertDialogLayout(page, { twoChoice: false });
    assert.ok(singleMetrics.rects[0].height > singleMetrics.btnTokenH, "other desktop ask dialogs keep their existing height");
    await page.locator("[data-ask-cancel]").click();
    await page.locator("#ask:not([open])").waitFor({ state: "attached" });
  }));

test("failed stop aborts archive without marking archived and reports the reason", () =>
  withDemo({}, async (page) => {
    await installFetchSpy(page, { failStopMessage: "pane busy" });
    await openRowArchiveDialog(page, "w2:p1@macbook");
    await page.locator("#ask-alt").click();
    await page.locator("#ask:not([open])").waitFor({ state: "attached" });

    const toast = page.locator("#toasts .toast").last();
    await toast.waitFor();
    assert.match(await toast.textContent(), /停止失败，未归档：pane busy/);
    assert.equal(await toast.locator(".toast-act").count(), 0);
    const calls = await page.evaluate(() => window.__archiveCalls);
    assert.equal(calls.length, 1);
    assert.match(calls[0].url, /\/api\/panes\/.+\/close$/);
    assert.equal(await page.locator('#side-groups .item[data-row="w2:p1@macbook"]').count(), 1);
  }));

const viewports = [
  { label: "390", width: 390, height: 844, mobile: true },
  { label: "710", width: 710, height: 900, mobile: true },
  { label: "1440", width: 1440, height: 900, mobile: false },
];

for (const vp of viewports) {
  test(`running archive dialogs (single & batch, zh & en) fit cleanly at ${vp.label}px`, async () => {
    await withDemo({ ...vp, lang: "zh-CN" }, async (page) => {
      await openRowArchiveDialog(page, "w3:p1");
      await assertDialogLayout(page, { twoChoice: true });
      if (screenshotDir) {
        await page.screenshot({ path: path.join(screenshotDir, `archive-single-zh-${vp.label}.png`) });
      }
      await page.locator("[data-ask-cancel]").click();
      await page.locator("#ask:not([open])").waitFor({ state: "attached" });

      await openProjectArchiveDialog(page, "shop-api");
      assert.match(await page.locator("#ask-text").textContent(), /还在运行/);
      assert.equal(await page.locator("#ask-alt").isHidden(), false);
      await assertDialogLayout(page, { twoChoice: true });
      if (screenshotDir) {
        await page.screenshot({ path: path.join(screenshotDir, `archive-batch-zh-${vp.label}.png`) });
      }
      await page.locator("[data-ask-cancel]").click();
      await page.locator("#ask:not([open])").waitFor({ state: "attached" });
    });

    await withDemo({ ...vp, lang: "en" }, async (page) => {
      await openRowArchiveDialog(page, "w3:p1");
      assert.equal(await page.locator("#ask-text").textContent(), "This session is still running.");
      assert.equal(await page.locator("#ask-ok").textContent(), "Archive, keep running");
      assert.equal(await page.locator("#ask-alt").textContent(), "Stop and archive");
      await assertDialogLayout(page, { twoChoice: true });
      if (screenshotDir) {
        await page.screenshot({ path: path.join(screenshotDir, `archive-single-en-${vp.label}.png`) });
      }
      await page.locator("[data-ask-cancel]").click();
      await page.locator("#ask:not([open])").waitFor({ state: "attached" });
    });
  });
}
