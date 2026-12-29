import assert from "node:assert/strict";
import { readFile, writeFile, mkdir } from "node:fs/promises";
import http from "node:http";
import { createRequire } from "node:module";
import path from "node:path";
import { test } from "node:test";

const endpoint = process.env.COLLIE_TEST_CDP;
const playwrightPath = process.env.COLLIE_TEST_PLAYWRIGHT;
const artifacts = process.env.COLLIE_TEST_ARTIFACTS || "";
const canRunBrowser = !!(endpoint || playwrightPath);
const webRoot = new URL("../../web/", import.meta.url);
const MIME = {
  html: "text/html; charset=utf-8",
  js: "text/javascript; charset=utf-8",
  css: "text/css; charset=utf-8",
  svg: "image/svg+xml",
  png: "image/png",
  woff2: "font/woff2",
  webmanifest: "application/manifest+json",
  json: "application/json",
};
const SECTION_TITLES = ["订阅额度", "今日用量", "Machine-A", "Machine-B"];
const PARTIAL_SECTION_TITLES = SECTION_TITLES.slice(0, 3);
const SECTION_TITLES_WITH_C = ["订阅额度", "今日用量", "Machine-C", "Machine-A", "Machine-B"];
const PARTIAL_ERROR = "Machine-B 暂不可用";

function usageSlot(pct) {
  return {
    id: "usage", name: "订阅用量", label: "用量", state: "ok",
    status: {
      title: "订阅用量",
      compact: `Claude · 5H ${pct}%`,
      subline: `5H ${pct}%`,
      items: [{ label: "Claude", value: "" }, { label: "5H", value: `${pct}%`, percent: pct }],
      sections: [
        {
          title: "订阅额度",
          rows: [{ label: "Claude", badges: [{ text: "Pro" }], meters: [{ label: "5H", value: `剩 ${pct}%`, percent: pct }] }],
        },
        { title: "今日用量", rows: [{ label: "合计", value: `${pct}k tokens` }] },
        { title: "Machine-A", rows: [{ label: "Claude", value: `${pct}%` }] },
        { title: "Machine-B", rows: [{ label: "Claude", value: `${pct}%` }] },
      ],
    },
  };
}

function partialFailureSlot(pct) {
  const slot = usageSlot(pct);
  slot.status.error = PARTIAL_ERROR;
  slot.status.sections = slot.status.sections.slice(0, 3);
  return slot;
}

const STUB_API = {
  "/api/session": '{"ok":true,"account":"first"}',
  "/api/state": '{"ok":true,"agents":[],"shells":[],"machines":[{"id":"hub","name":"hub","local":true,"online":true}]}',
  "/api/super": '{"router":{"status":"asleep"},"entries":[],"workers":[],"queued":0,"settings":{},"sources":{},"timers":[]}',
  "/api/super/settings": '{"policies":[],"settings":{}}',
  "/api/super/aliases": '{"machines":[]}',
  "/api/super/tasks": '{"tasks":[],"version":"0"}',
  "/api/models": '{"models":[],"efforts":[]}',
  "/api/ext": '{"extensions":[]}',
  "/api/external": '{"sessions":[]}',
  "/api/hubs": '{"hubs":[]}',
};

async function startFixtureServer(getSlot) {
  const sseResponses = new Set();
  const server = http.createServer(async (req, res) => {
    const url = new URL(req.url, "http://127.0.0.1");
    if (url.pathname === "/sw.js") {
      res.writeHead(200, { "Content-Type": MIME.js });
      res.end("self.addEventListener('install',()=>self.skipWaiting());");
      return;
    }
    if (url.pathname === "/api/ext/header-status") {
      const slot = await getSlot();
      res.writeHead(200, { "Content-Type": MIME.json });
      res.end(JSON.stringify({ slots: [slot] }));
      return;
    }
    if (STUB_API[url.pathname]) {
      res.writeHead(200, { "Content-Type": MIME.json });
      res.end(STUB_API[url.pathname]);
      return;
    }
    if (url.pathname === "/api/events") {
      res.writeHead(200, { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" });
      res.write('event: state\ndata: {"ok":true,"agents":[],"shells":[],"machines":[{"id":"hub","name":"hub","local":true,"online":true}]}\n\n');
      sseResponses.add(res);
      req.on("close", () => sseResponses.delete(res));
      return;
    }
    if (url.pathname.startsWith("/api/")) {
      res.writeHead(200, { "Content-Type": MIME.json });
      res.end("{}");
      return;
    }
    const relative = url.pathname === "/" ? "index.html" : url.pathname.replace(/^\/+/, "");
    try {
      const data = await readFile(new URL(relative, webRoot));
      const extension = relative.split(".").pop();
      res.writeHead(200, { "Content-Type": MIME[extension] || "application/octet-stream" });
      res.end(data);
    } catch {
      res.writeHead(404);
      res.end("not found");
    }
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  return {
    origin: `http://127.0.0.1:${server.address().port}`,
    async close() {
      for (const response of sseResponses) {
        if (!response.writableEnded && !response.destroyed) response.end();
      }
      server.closeAllConnections?.();
      await new Promise((resolve) => server.close(resolve));
    },
  };
}

async function openBrowser() {
  const require = createRequire(import.meta.url);
  const { chromium } = require(playwrightPath || "playwright");
  if (endpoint) return chromium.connectOverCDP(endpoint, { noDefaults: true });
  const launchOptions = { headless: true };
  if (process.env.COLLIE_TEST_CHROMIUM) launchOptions.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  return chromium.launch(launchOptions);
}

function installClock() {
  let offset = 0;
  const OriginalDate = Date;
  class MockDate extends OriginalDate {
    constructor(...args) { super(...(args.length ? args : [OriginalDate.now() + offset])); }
    static now() { return OriginalDate.now() + offset; }
  }
  window.__advanceUsageClock = (ms) => { offset += ms; };
  window.Date = MockDate;
}

test("usage panel restores exact section order after failures, expiry, and repeated refreshes", { skip: !canRunBrowser, timeout: 120000 }, async () => {
  if (artifacts) await mkdir(artifacts, { recursive: true });
  let currentSlot = usageSlot(82);
  let responseGate = null;
  let releaseResponse = null;
  let browser;
  const server = await startFixtureServer(async () => {
    if (responseGate) await responseGate;
    return currentSlot;
  });
  const failures = [];
  const observations = [];
  try {
    browser = await openBrowser();
    for (const viewport of [
      { name: "desktop", width: 1366, height: 900, mobile: false },
      { name: "mobile", width: 390, height: 844, mobile: true },
    ]) {
      const context = await browser.newContext({
        viewport: { width: viewport.width, height: viewport.height },
        isMobile: viewport.mobile,
        hasTouch: viewport.mobile,
        locale: "zh-CN",
        reducedMotion: "reduce",
        serviceWorkers: "block",
      });
      const page = await context.newPage();
      const pageErrors = [];
      const consoleErrors = [];
      page.on("pageerror", (error) => pageErrors.push(error.message));
      page.on("console", (message) => { if (message.type() === "error") consoleErrors.push(message.text()); });
      await page.addInitScript(installClock);
      currentSlot = usageSlot(82);
      responseGate = null;
      await page.goto(`${server.origin}/#/collie`, { waitUntil: "domcontentloaded" });
      const wrap = page.locator("#v-duomu .hs-wrap[data-hs-id='usage']");
      const toggle = wrap.locator("[data-hs-toggle='usage']");
      const body = wrap.locator(".hs-body");
      const refreshButton = wrap.locator("[data-hs-refresh='usage']");
      const openPanel = async () => {
        await toggle.waitFor({ state: "visible" });
        await toggle.click();
        await wrap.locator(".hs-panel").waitFor({ state: "visible" });
      };
      const waitIdle = () => page.waitForFunction(() => !document.querySelector("#v-duomu [data-hs-refresh='usage']").classList.contains("spinning"));
      await openPanel();

      const snapshot = async () => ({
        order: await body.locator(":scope > *").evaluateAll((nodes) => nodes.map((node) => node.classList.contains("hs-err") ? "error"
          : node.getAttribute("data-hs-key") || node.getAttribute("data-hs-sec-box")?.replace(/^usage:/, "") || node.className)),
        errors: await body.locator(".hs-err").allTextContents(),
        text: await body.textContent(),
        triggerText: await toggle.textContent(),
        horizontalOverflow: await page.evaluate(() => document.documentElement.scrollWidth > innerWidth),
      });
      const capture = async (name) => {
        if (artifacts) await page.screenshot({ path: path.join(artifacts, `${viewport.name}-${name}.png`), fullPage: true });
      };
      const check = async (name, expectedSections, expectedErrors, expectedText = "") => {
        const state = await snapshot();
        const expectedOrder = [...expectedErrors.map(() => "error"), ...expectedSections];
        observations.push({ viewport: viewport.name, name, expectedOrder, ...state });
        const matches = JSON.stringify(state.order) === JSON.stringify(expectedOrder)
          && JSON.stringify(state.errors) === JSON.stringify(expectedErrors)
          && (!expectedText || state.text.includes(expectedText))
          && !state.horizontalOverflow;
        if (!matches) failures.push({ viewport: viewport.name, name, expectedOrder, expectedErrors, expectedText, actual: state });
        await capture(name);
      };
      const refresh = async () => {
        const responsePromise = page.waitForResponse((response) => new URL(response.url()).pathname === "/api/ext/header-status");
        await refreshButton.click();
        const response = await responsePromise;
        assert.equal(response.status(), 200);
        await response.finished();
        await waitIdle();
      };

      await check("01-normal", SECTION_TITLES, [], "剩 82%");

      currentSlot = partialFailureSlot(79);
      await refresh();
      await check("02-partial-failure", PARTIAL_SECTION_TITLES, [PARTIAL_ERROR]);

      currentSlot = usageSlot(76);
      await refresh();
      await check("03-retry-after-partial", SECTION_TITLES, [], "剩 76%");

      currentSlot = partialFailureSlot(77);
      await page.evaluate(() => localStorage.clear());
      await page.reload({ waitUntil: "domcontentloaded" });
      await openPanel();
      await check("04-partial-reload-baseline", PARTIAL_SECTION_TITLES, [PARTIAL_ERROR]);
      currentSlot = usageSlot(74);
      await refresh();
      await check("05-retry-after-partial-reload", SECTION_TITLES, [], "剩 74%");

      responseGate = new Promise((resolve) => { releaseResponse = resolve; });
      currentSlot = usageSlot(71);
      const heldResponse = page.waitForResponse((response) => new URL(response.url()).pathname === "/api/ext/header-status");
      await page.evaluate(() => window.__advanceUsageClock(31 * 60 * 1000));
      await refreshButton.click();
      await body.locator(".hs-err").waitFor({ state: "visible" });
      await check("06-total-expiry", [], ["暂不可用"]);
      responseGate = null;
      releaseResponse();
      releaseResponse = null;
      const recoveredResponse = await heldResponse;
      assert.equal(recoveredResponse.status(), 200);
      await recoveredResponse.finished();
      await waitIdle();
      await check("07-retry-after-expiry", SECTION_TITLES, [], "剩 71%");

      for (const pct of [68, 65, 62]) {
        currentSlot = usageSlot(pct);
        await refresh();
        await check(`08-continuous-${pct}`, SECTION_TITLES, [], `剩 ${pct}%`);
      }

      currentSlot = usageSlot(61);
      currentSlot.status.sections.splice(2, 0, { title: "Machine-C", rows: [{ label: "Claude", value: "61%" }] });
      await refresh();
      await check("09-new-machine-order", SECTION_TITLES_WITH_C, [], "剩 61%");

      currentSlot = usageSlot(91);
      const reloadResponse = page.waitForResponse((response) => new URL(response.url()).pathname === "/api/ext/header-status");
      await page.reload({ waitUntil: "domcontentloaded" });
      await openPanel();
      const reloaded = await reloadResponse;
      assert.equal(reloaded.status(), 200);
      await reloaded.finished();
      await waitIdle();
      await page.waitForFunction((text) => document.querySelector("#v-duomu .hs-body")?.textContent.includes(text), "剩 91%");
      await check("10-full-reload-control", SECTION_TITLES, [], "剩 91%");

      if (pageErrors.length) failures.push({ viewport: viewport.name, pageErrors });
      if (consoleErrors.length) failures.push({ viewport: viewport.name, consoleErrors });
      await context.close();
    }
  } finally {
    responseGate = null;
    releaseResponse?.();
    releaseResponse = null;
    try { await browser?.close(); } finally { await server.close(); }
  }
  if (artifacts) await writeFile(path.join(artifacts, "observations.json"), JSON.stringify({ observations, failures }, null, 2));
  assert.deepEqual(failures, []);
});
