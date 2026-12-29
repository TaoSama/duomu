import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import http from "node:http";
import { createRequire } from "node:module";
import { test } from "node:test";

const endpoint = process.env.COLLIE_TEST_CDP;
const playwrightPath = process.env.COLLIE_TEST_PLAYWRIGHT;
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

const TIMEOUT_ZH = "强制刷新超时，请稍后重试";
const TIMEOUT_EN = "Force refresh timed out, please retry";
const OTHER_ERROR_SLOT = { id: "other", label: "Other", state: "error", error: "Other extension failed" };

function usageSlot(pct) {
  return {
    id: "usage",
    name: "订阅用量",
    label: "用量",
    state: "ok",
    status: {
      title: "订阅用量",
      compact: `Claude · 5H ${pct}%`,
      subline: `5H ${pct}%`,
      items: [{ label: "Claude", value: "" }, { label: "5H", value: `${pct}%`, percent: pct }],
      sections: [
        {
          title: "订阅额度",
          rows: [{
            label: "Claude",
            badges: [{ text: "Pro" }, { text: "可用", tone: "ok" }],
            meters: [{ label: "5H", value: `剩 ${pct}%`, percent: pct }],
          }],
        },
        { title: "今日用量", rows: [{ label: "合计", value: `${pct}k tokens` }] },
      ],
    },
  };
}

function timeoutErrorSlot() {
  return {
    id: "usage",
    name: "订阅用量",
    label: "用量",
    state: "error",
    error: TIMEOUT_ZH,
  };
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

async function startFixtureServer(onHeaderStatus) {
  const sseResponses = new Set();
  const server = http.createServer(async (req, res) => {
    const url = new URL(req.url, "http://127.0.0.1");
    if (url.pathname === "/sw.js") {
      res.writeHead(200, { "Content-Type": MIME.js });
      res.end("self.addEventListener('install',()=>self.skipWaiting());");
      return;
    }
    if (url.pathname === "/api/ext/header-status") {
      const slots = await onHeaderStatus(url);
      res.writeHead(200, { "Content-Type": MIME.json });
      res.end(JSON.stringify({ slots }));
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

test("warm-cached usage shows its own localized timeout toast and banner when multiple extensions fail", { skip: !canRunBrowser, timeout: 120000 }, async () => {
  let mode = "warm";
  let freshHits = 0;
  const server = await startFixtureServer((url) => {
    const isFresh = url.searchParams.get("fresh") === "1";
    if (isFresh) freshHits++;
    if (mode === "timeout" && isFresh) return [OTHER_ERROR_SLOT, timeoutErrorSlot()];
    if (mode === "recovered" && isFresh) return [OTHER_ERROR_SLOT, usageSlot(91)];
    if (mode === "bg-error" && !isFresh) {
      return [{ id: "usage", name: "订阅用量", label: "用量", state: "error", error: "暂不可达，稍后自动重试" }];
    }
    return [usageSlot(86)];
  });
  let browser;
  const toastMismatches = [];
  try {
    browser = await openBrowser();
    const cases = [
      { lang: "zh", width: 1440, height: 900, mobile: false, wantErr: TIMEOUT_ZH },
      { lang: "en", width: 1440, height: 900, mobile: false, wantErr: TIMEOUT_EN },
      { lang: "zh", width: 960, height: 900, mobile: false, wantErr: TIMEOUT_ZH },
      { lang: "en", width: 960, height: 900, mobile: false, wantErr: TIMEOUT_EN },
      { lang: "zh", width: 390, height: 844, mobile: true, wantErr: TIMEOUT_ZH },
      { lang: "en", width: 390, height: 844, mobile: true, wantErr: TIMEOUT_EN },
    ];

    for (const tc of cases) {
      mode = "warm";
      freshHits = 0;
      const pageErrors = [];
      const context = await browser.newContext({
        viewport: { width: tc.width, height: tc.height },
        hasTouch: tc.mobile,
        isMobile: tc.mobile,
        serviceWorkers: "block",
      });
      await context.addInitScript((lang) => {
        localStorage.setItem("duomu.lang", lang);
      }, tc.lang);
      const page = await context.newPage();
      page.on("pageerror", (err) => pageErrors.push(err.message));

      try {
        await page.goto(server.origin + "/#/collie", { waitUntil: "domcontentloaded" });
        const wrap = page.locator('#v-duomu .hs-wrap[data-hs-id="usage"]');
        const toggle = wrap.locator('[data-hs-toggle="usage"]');
        await toggle.waitFor({ state: "visible", timeout: 15000 });
        await page.waitForFunction(() => {
          const el = document.querySelector('#v-duomu [data-hs-toggle="usage"]');
          return !!el && /86%/.test(el.textContent || "");
        }, { timeout: 10000 });

        // Open drawer and confirm warm 86% quota is shown without error banner.
        await toggle.click();
        const panel = wrap.locator(".hs-panel");
        await panel.waitFor({ state: "visible", timeout: 10000 });
        assert.equal(await panel.locator('.hs-err[data-hs-key="error"]').count(), 0, `${tc.lang}@${tc.width}: warm panel should have no error`);

        // 1. Trigger manual forced refresh (?fresh=1) that returns HTTP 200 state=error timeout.
        mode = "timeout";
        const refBtn = panel.locator('[data-hs-refresh="usage"]');
        const reqDone = page.waitForResponse((res) => res.url().includes("/api/ext/header-status") && res.url().includes("fresh=1"));
        await refBtn.click();
        await reqDone;
        assert.ok(freshHits >= 1, `${tc.lang}@${tc.width}: manual refresh must call fresh=1`);

        // Localized timeout banner must appear in the panel alongside the preserved warm 86% quota.
        const errBanner = panel.locator('.hs-err[data-hs-key="error"]');
        await errBanner.waitFor({ state: "visible", timeout: 2500 });
        const errText = (await errBanner.textContent() || "").trim();
        const toasts = page.locator("#toasts .toast.attn");
        const messages = await toasts.allTextContents();
        if (messages.length !== 1 || messages[0] !== tc.wantErr) {
          toastMismatches.push({ lang: tc.lang, width: tc.width, expected: tc.wantErr, actual: messages });
        }
        assert.equal(errText, tc.wantErr, `${tc.lang}@${tc.width}: expected localized timeout error`);
        const panelText = (await panel.textContent()) || "";
        assert.match(panelText, /86%/, `${tc.lang}@${tc.width}: warm cached 86% quota must remain visible alongside error`);

        // Verify action error prefix also localizes consistently via DuomuI18n.localizeServerText.
        const localizedActionErr = await page.evaluate((raw) => globalThis.DuomuI18n?.localizeServerText?.(raw) ?? raw, `timeout: ${TIMEOUT_ZH}`);
        assert.equal(localizedActionErr, tc.lang === "en" ? TIMEOUT_EN : `timeout: ${TIMEOUT_ZH}`);

        // Zero horizontal overflow at all 3 viewports.
        const overflow = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);
        assert.ok(overflow <= 1, `${tc.lang}@${tc.width}: horizontal overflow ${overflow}px`);

        // 2. Usage recovers while the other extension is still failing.
        await toasts.evaluateAll((elements) => elements.forEach((element) => element.remove()));
        mode = "recovered";
        const recDone = page.waitForResponse((res) => res.url().includes("/api/ext/header-status") && res.url().includes("fresh=1"));
        await refBtn.click();
        await recDone;
        await page.waitForFunction(() => {
          const p = document.querySelector('#v-duomu .hs-wrap[data-hs-id="usage"] .hs-panel');
          return !!p && !p.querySelector('.hs-err[data-hs-key="error"]') && /91%/.test(p.textContent || "");
        }, { timeout: 5000 });
        const recoveryMessages = await toasts.allTextContents();
        if (recoveryMessages.length) {
          toastMismatches.push({ lang: tc.lang, width: tc.width, expected: [], actual: recoveryMessages });
        }

        // 3. Background (non-fresh) error with warm localStorage cache preserves cached fallback silently without .hs-err.
        mode = "bg-error";
        const bgErrResp = page.waitForResponse((res) => res.url().includes("/api/ext/header-status") && !res.url().includes("fresh=1"));
        await page.reload({ waitUntil: "domcontentloaded" });
        await bgErrResp;
        await toggle.waitFor({ state: "visible", timeout: 10000 });
        await toggle.click();
        await panel.waitFor({ state: "visible", timeout: 10000 });
        assert.equal(await panel.locator('.hs-err[data-hs-key="error"]').count(), 0, `${tc.lang}@${tc.width}: background poll error must keep quiet warm-cache fallback`);
        assert.match((await panel.textContent()) || "", /91%/, `${tc.lang}@${tc.width}: background poll error must retain warm cached 91%`);

        assert.deepEqual(pageErrors, [], `${tc.lang}@${tc.width}: unexpected page errors`);
      } finally {
        await context.close();
      }
    }
    assert.deepEqual(toastMismatches, []);
  } finally {
    if (browser) await browser.close();
    await server.close();
  }
});
