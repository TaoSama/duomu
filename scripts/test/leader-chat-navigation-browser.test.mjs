import assert from "node:assert/strict";
import { existsSync } from "node:fs";
import { mkdir, readFile, writeFile } from "node:fs/promises";
import { createServer } from "node:http";
import { createRequire } from "node:module";
import { extname, join } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

const playwrightPath = process.env.COLLIE_TEST_PLAYWRIGHT;
const legacy = process.env.COLLIE_TEST_LEADER_NAV_BEFORE === "1";
const screenshotRoot = process.env.COLLIE_TEST_SCREENSHOTS || "";
const demoRoot = process.env.COLLIE_DEMO_ROOT || fileURLToPath(new URL("../../docs/demo/", import.meta.url));
const MIME = {
  ".css": "text/css; charset=utf-8", ".html": "text/html; charset=utf-8",
  ".js": "text/javascript; charset=utf-8", ".json": "application/json",
  ".png": "image/png", ".svg": "image/svg+xml", ".webp": "image/webp",
  ".woff": "font/woff", ".woff2": "font/woff2",
};
const leader = [{
  id: "leader-nav", state: "running", primitive: "/goal",
  title: "Leader navigation fixture", card: "e109", pane: "w2:p1@macbook", machine_name: "devbox",
}, {
  id: "leader-nav-next", state: "running", primitive: "/loop",
  title: "Second Leader navigation fixture", card: "e110", pane: "w2:p1@macbook", machine_name: "devbox",
}];

async function startDemo() {
  const server = createServer(async (req, res) => {
    try {
      const pathname = decodeURIComponent(new URL(req.url, "http://fixture").pathname);
      const relative = pathname === "/" ? "index.html" : pathname.replace(/^\/+/, "");
      if (relative.includes("..")) {
        res.writeHead(400).end();
        return;
      }
      const path = join(demoRoot, relative);
      if (!existsSync(path)) {
        res.writeHead(404).end();
        return;
      }
      res.setHeader("content-type", MIME[extname(path)] || "application/octet-stream");
      res.end(await readFile(path));
    } catch (error) {
      res.writeHead(500, { "content-type": "text/plain" }).end(error.message);
    }
  });
  await new Promise((resolveListen) => server.listen(0, "127.0.0.1", resolveListen));
  return { server, origin: `http://127.0.0.1:${server.address().port}` };
}

async function instrument(page) {
  await page.route("**/app-modules.js", async (route) => {
    const response = await route.fetch();
    const body = (await response.text()).replace("start() {", "start() { window.__leaderTestShared = state;");
    await route.fulfill({ response, body });
  });
  await page.route("**/demo.js", async (route) => {
    const response = await route.fetch();
    const original = await response.text();
    const marker = "entries, read: readPosition()";
    assert.ok(original.includes(marker), "demo snapshot injection point exists");
    const body = original.replace(marker, `entries, leaders: ${JSON.stringify(leader)}, read: readPosition()`);
    await route.fulfill({ response, body });
  });
}

async function snapshot(page, cdp, label) {
  const browser = await page.evaluate(() => ({
    hash: location.hash,
    length: history.length,
    state: history.state,
    navigationIndex: globalThis.navigation?.currentEntry?.index ?? null,
    taskPanelOpen: !document.querySelector("#task-panel")?.hidden,
    fileVisible: document.querySelector("#app")?.classList.contains("has-file") || false,
  }));
  const navigation = await cdp.send("Page.getNavigationHistory");
  return {
    label, ...browser,
    cdpIndex: navigation.currentIndex,
    cdpLength: navigation.entries.length,
    cdpURL: navigation.entries[navigation.currentIndex]?.url || "",
  };
}

async function capture(page, cdp, output, label, steps) {
  await page.waitForTimeout(200);
  const step = await snapshot(page, cdp, label);
  steps.push(step);
  if (output) await page.screenshot({ path: join(output, `${String(steps.length - 1).padStart(2, "0")}-${label}.png`) });
  return step;
}

async function assertModifiedChatClick(page) {
  const link = '#task-panel a[href="#/collie?entry=e109"]';
  const url = page.url();
  const openedPromise = page.context().waitForEvent("page", { timeout: 5000 });
  await page.click(link, { modifiers: ["Control"] });
  const opened = await openedPromise;
  await opened.waitForLoadState("domcontentloaded");
  assert.equal(page.url(), url, "Ctrl+click leaves the source Leader detail unchanged");
  assert.ok(opened.url().includes("#/collie?entry=e109"), "Ctrl+click opens the conversation in a new tab");
  await opened.close();
}

async function exerciseNestedTaskPanel(page, cdp, output, steps, chat) {
  const narrow = await page.evaluate(() => matchMedia("(max-width: 760px), (max-height: 500px) and (pointer: coarse)").matches);
  await page.click("#task-btn");
  await page.waitForFunction(() => !document.querySelector("#task-panel")?.hidden);
  const reopened = await capture(page, cdp, output, "nested-task-list", steps);
  if (narrow) {
    assert.equal(reopened.cdpIndex, chat.cdpIndex + 1, "nested task list owns a real history step");
    assert.equal(reopened.state?.taskPanel?.layer, reopened.state?.collieIdx);
  }
  await page.evaluate(() => { window.__leaderPanelNoReload = true; });
  await page.click("#task-btn");
  await page.waitForFunction(() => document.querySelector("#task-panel")?.hidden && window.__leaderPanelNoReload);
  const closed = await capture(page, cdp, output, "nested-task-closed", steps);
  assert.equal(closed.hash, chat.hash, "closing the nested task panel stays in the Leader conversation");
  assert.equal(closed.cdpIndex, chat.cdpIndex);

  await page.click("#task-btn");
  await page.click("#tp-tab-active");
  await page.click("[data-leader-open=leader-nav]");
  await capture(page, cdp, output, "nested-leader-detail", steps);
  await page.click("[data-leader-back]");
  await page.waitForFunction(() => !document.querySelector("#task-panel")?.hidden && !document.querySelector("[data-leader-back]"));
  await page.click("[data-leader-open=leader-nav-next]");
  await page.click('#task-panel a[href="#/collie?entry=e110"]');
  await page.waitForFunction(() => location.hash === "#/collie?entry=e110" && document.querySelector("#task-panel")?.hidden);
  const switched = await capture(page, cdp, output, "nested-second-chat", steps);
  assert.equal(switched.state?.leaderChat, true);
  await page.evaluate(() => history.back());
  await page.waitForFunction(() => location.hash === "#/collie?entry=e109" && document.querySelector("#task-panel")?.hidden);
  const returned = await capture(page, cdp, output, "nested-original-chat", steps);
  assert.equal(returned.cdpIndex, chat.cdpIndex, "Back from the second conversation restores the original Leader chat");
}

async function exerciseLeaderScope(page, cdp, output, steps) {
  await page.locator("[data-fv-close]:visible").last().click();
  await page.waitForFunction(() => location.hash === "#/collie" && !document.querySelector("#app")?.classList.contains("has-file"));
  await page.click("#task-btn");
  await page.click("#tp-tab-active");
  await page.click("[data-leader-open=leader-nav]");
  await page.click('#task-panel a[href="#/collie?entry=e109"]');
  await page.waitForFunction(() => location.hash === "#/collie?entry=e109" && history.state?.leaderChat);
  const chat = await capture(page, cdp, output, "scope-leader-chat", steps);
  await page.locator("#super-thread a.fpath").filter({ hasText: "perf-audit-v1.4.md" }).first().click();
  await page.waitForFunction(() => history.state?.file?.path?.includes("perf-audit-v1.4.md"));
  await capture(page, cdp, output, "scope-leader-preview", steps);

  if (await page.locator("#nav-auto").isVisible()) await page.click("#nav-auto");
  else await page.evaluate(() => { location.hash = "#/auto"; });
  await page.waitForFunction(() => location.hash === "#/auto" && window.__leaderTestShared?.view === "auto");
  const native = await capture(page, cdp, output, "scope-native-auto", steps);
  assert.equal(native.cdpIndex, chat.cdpIndex + 1, "native sidebar/menu navigation keeps its own entry");
  assert.equal(native.state?.leaderChat, undefined, "native navigation leaves the Leader scope");
  await page.evaluate(() => history.back());
  await page.waitForFunction(() => location.hash === "#/collie?entry=e109" && history.state?.leaderChat && history.state?.file?.path?.includes("perf-audit-v1.4.md"));

  await page.evaluate(() => window.__leaderTestShared.followHash("#/auto"));
  await page.waitForFunction(() => location.hash === "#/auto" && window.__leaderTestShared?.view === "auto");
  const replaced = await capture(page, cdp, output, "scope-replaced-auto", steps);
  assert.equal(replaced.cdpIndex, chat.cdpIndex, "a page opened from the Leader conversation replaces its entry");
  assert.equal(replaced.state?.leaderChat, undefined, "the destination starts with ordinary navigation behavior");
  assert.equal(replaced.state?.file, undefined);
  assert.equal(replaced.state?.overlays, undefined);
  assert.equal(replaced.fileVisible, native.fileVisible, "replacement matches native cross-route preview behavior");
  await page.evaluate(() => { location.hash = "#/auto/timers"; });
  await page.waitForFunction(() => location.hash === "#/auto/timers" && window.__leaderTestShared?.view === "auto");
  const detail = await capture(page, cdp, output, "scope-auto-detail", steps);
  assert.equal(detail.cdpIndex, replaced.cdpIndex + 1, "navigation inside another mode pushes normally");
  assert.equal(detail.state?.collieIdx, replaced.state?.collieIdx + 1);
  assert.equal(detail.state?.leaderChat, undefined);
  await page.evaluate(() => history.back());
  await page.waitForFunction(() => location.hash === "#/auto" && window.__leaderTestShared?.view === "auto");
  await page.evaluate(() => history.back());
  await page.waitForFunction(() => location.hash === "#/collie" && window.__leaderTestShared?.view === "collie");
  const returned = await capture(page, cdp, output, "scope-back-before-task", steps);
  assert.equal(returned.cdpIndex, chat.cdpIndex - 1, "Back from the replaced destination skips the Leader conversation");
}

async function openLeaderPages(page, cdp, output) {
  const steps = [];
  const before = await capture(page, cdp, output, "before-task", steps);
  await page.click("#task-btn");
  await page.click("#tp-tab-active");
  await page.click("[data-leader-open=leader-nav]");
  await capture(page, cdp, output, "leader-detail", steps);
  if (!legacy) {
    await assertModifiedChatClick(page);
    if (await page.locator("#task-panel").isHidden()) {
      await page.click("#task-btn");
      await page.click("#tp-tab-active");
      await page.click("[data-leader-open=leader-nav]");
    }
    await capture(page, cdp, output, "modified-click-source", steps);
  }
  await page.click('#task-panel a[href="#/collie?entry=e109"]');
  await page.waitForFunction(() => location.hash === "#/collie?entry=e109");
  const chat = await capture(page, cdp, output, "leader-chat", steps);
  await page.locator("#super-thread a.fpath").filter({ hasText: "perf-audit-v1.4.md" }).first().click();
  await page.waitForFunction(() => history.state?.file?.path?.includes("perf-audit-v1.4.md"));
  const first = await capture(page, cdp, output, "first-preview", steps);
  await page.locator("#fv-body a.fpath").filter({ hasText: "internal/orders/list.go" }).first().click();
  await page.waitForFunction(() => history.state?.file?.path?.includes("internal/orders/list.go"));
  await page.waitForFunction(() => document.querySelector("#fv-body")?.textContent.includes("package orders"));
  const second = await capture(page, cdp, output, "second-preview", steps);
  if (!legacy) {
    await page.locator("[data-fv-close]:visible").last().click();
    await page.waitForFunction(() => !document.querySelector("#app")?.classList.contains("has-file") && history.state?.file === null);
    const closed = await capture(page, cdp, output, "preview-closed", steps);
    assert.equal(closed.cdpIndex, second.cdpIndex, "explicit preview close stays on the same history entry");
    assert.equal(closed.state?.leaderChat, true);
    await exerciseNestedTaskPanel(page, cdp, output, steps, chat);
  }
  return { steps, before, chat, first, second };
}

async function backToBeforeTask(page, cdp, output, steps, before) {
  let count = 0;
  while (true) {
    const current = await snapshot(page, cdp, "back-check");
    if (current.cdpIndex <= before.cdpIndex) break;
    assert.ok(count < 8, "Back reaches the pre-task entry in bounded steps");
    await page.evaluate(() => history.back());
    if (current.navigationIndex !== null) {
      await page.waitForFunction((index) => globalThis.navigation.currentEntry.index < index, current.navigationIndex);
    } else {
      await page.waitForFunction((index) => history.state?.collieIdx < index, current.state?.collieIdx);
    }
    count++;
    await capture(page, cdp, output, `back-${count}`, steps);
  }
  return count;
}

test("Leader task conversation pages stay out of Back history", { skip: !playwrightPath, timeout: 300000 }, async () => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  const { server, origin } = await startDemo();
  const browser = await chromium.launch({ headless: true, executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
  try {
    for (const [label, options] of [
      ["desktop", { viewport: { width: 1440, height: 900 } }],
      ["mobile", { viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true }],
    ]) {
      const output = screenshotRoot ? join(screenshotRoot, `${legacy ? "before" : "after"}-${label}`) : "";
      if (output) await mkdir(output, { recursive: true });
      const context = await browser.newContext({ ...options, locale: "zh-CN" });
      try {
        const page = await context.newPage();
        const pageErrors = [];
        page.on("pageerror", (error) => pageErrors.push(error.message));
        await instrument(page);
        const cdp = await context.newCDPSession(page);
        await page.goto(`${origin}/#/collie`, { waitUntil: "domcontentloaded" });
        await page.waitForFunction(() => window.__leaderTestShared?.sup?.leaders?.length === 2);
        const { steps, before, chat, first, second } = await openLeaderPages(page, cdp, output);
        const expectedLength = legacy ? chat.length + 2 : chat.length;
        assert.equal(first.length, legacy ? chat.length + 1 : chat.length, `${label} first preview history`);
        assert.equal(second.length, expectedLength, `${label} second preview history`);
        const backCount = await backToBeforeTask(page, cdp, output, steps, before);
        const returned = steps.at(-1);
        assert.equal(returned.hash, before.hash);
        assert.equal(returned.cdpIndex, before.cdpIndex);
        assert.equal(returned.taskPanelOpen, false);
        if (legacy) {
          assert.ok(backCount >= 3, `${label} baseline walks back through opened pages`);
          assert.ok(steps.find((step) => step.label === "back-1")?.state?.file?.path?.includes("perf-audit-v1.4.md"));
        } else {
          assert.equal(backCount, 1, `${label} returns directly to the pre-task entry`);
          assert.equal(returned.state?.leaderChat, undefined);
        }

        const ordinaryBefore = await snapshot(page, cdp, "ordinary-before");
        await page.locator("#super-thread a.fpath").filter({ hasText: "perf-audit-v1.4.md" }).first().click();
        await page.waitForFunction(() => history.state?.file?.path?.includes("perf-audit-v1.4.md"));
        const ordinary = await capture(page, cdp, output, "ordinary-preview", steps);
        assert.equal(ordinary.cdpIndex, ordinaryBefore.cdpIndex + 1, `${label} ordinary preview still pushes`);
        assert.equal(ordinary.state?.collieIdx, ordinaryBefore.state?.collieIdx + 1);
        assert.equal(ordinary.state?.leaderChat, undefined);
        if (!legacy) await exerciseLeaderScope(page, cdp, output, steps);
        assert.deepEqual(pageErrors, []);
        if (output) await writeFile(join(output, "history.json"), JSON.stringify({
          scenario: `${legacy ? "before" : "after"}-${label}`, backCount, steps, pageErrors,
        }, null, 2));
        console.log(`${legacy ? "before" : "after"}-${label}: pages ${chat.length} -> ${second.length}, Back steps ${backCount}`);
      } finally {
        await context.close();
      }
    }
  } finally {
    await browser.close();
    server.closeAllConnections();
    await new Promise((resolveClose) => server.close(resolveClose));
  }
});
