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
  json: "application/json",
};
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

function makeSlot(pct) {
  return {
    id: "usage", name: "订阅用量", label: "用量", state: "ok",
    status: {
      title: "订阅用量",
      compact: `Claude · 5H ${pct}%`,
      subline: `5H ${pct}%`,
      items: [{ label: "Claude", value: "" }, { label: "5H", value: `${pct}%`, percent: pct }],
      sections: [{
        title: "订阅额度",
        rows: [{
          label: "Claude",
          badges: [{ text: "Pro" }, { text: "可用", tone: "ok" }],
          meters: [{ label: "5H", value: `剩 ${pct}%`, percent: pct }],
        }],
      }],
    },
  };
}

async function startFixtureServer(onHeaderStatus) {
  const sseRes = new Set();
  const server = http.createServer(async (req, res) => {
    const u = new URL(req.url, "http://127.0.0.1");
    if (u.pathname === "/sw.js") {
      res.writeHead(200, { "Content-Type": MIME.js });
      res.end("self.addEventListener('install',()=>self.skipWaiting());");
      return;
    }
    if (u.pathname === "/api/ext/header-status") return onHeaderStatus(req, res);
    if (STUB_API[u.pathname]) {
      res.writeHead(200, { "Content-Type": MIME.json });
      res.end(STUB_API[u.pathname]);
      return;
    }
    if (u.pathname === "/api/events") {
      res.writeHead(200, { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" });
      res.write('event: state\ndata: {"ok":true,"agents":[],"shells":[],"machines":[{"id":"hub","name":"hub","local":true,"online":true}]}\n\n');
      sseRes.add(res);
      req.on("close", () => sseRes.delete(res));
      return;
    }
    if (u.pathname.startsWith("/api/")) {
      res.writeHead(200, { "Content-Type": MIME.json });
      res.end("{}");
      return;
    }
    const rel = u.pathname === "/" ? "index.html" : u.pathname.replace(/^\/+/, "");
    try {
      const data = await readFile(new URL(rel, webRoot));
      const ext = rel.split(".").pop();
      res.writeHead(200, { "Content-Type": MIME[ext] || "application/octet-stream" });
      res.end(data);
    } catch {
      res.writeHead(404);
      res.end("not found");
    }
  });
  await new Promise((r) => server.listen(0, "127.0.0.1", r));
  const { port } = server.address();
  return {
    origin: `http://127.0.0.1:${port}`,
    lanOrigin: `http://lan.collie.test:${port}`,
    async close() {
      for (const r of sseRes) try { r.end(); } catch {}
      server.closeAllConnections?.();
      await new Promise((r) => server.close(r));
    },
  };
}

async function openBrowser(args = []) {
  const require = createRequire(import.meta.url);
  const { chromium } = require(playwrightPath || "playwright");
  const launchOpts = { headless: true, args };
  // Chromium takes the shell's http_proxy even with --no-proxy-server, and a proxy cannot reach lan.collie.test.
  launchOpts.env = Object.fromEntries(Object.entries(process.env).filter(([name]) => !/_proxy$/i.test(name)));
  if (process.env.COLLIE_TEST_CHROMIUM) launchOpts.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  const browser = await chromium.launch(launchOpts);
  return { browser, close: () => browser.close() };
}

test("Browser R4 P1-1 full localStorage quota preserves valid 82% cache when 86% write fails", { skip: !canRunBrowser || !!endpoint }, async () => {
  let step = 0;
  const pendingRes = [];
  const srv = await startFixtureServer((_req, res) => {
    step++;
    if (step === 1) {
      res.writeHead(200, { "Content-Type": MIME.json });
      res.end(JSON.stringify({ slots: [makeSlot(82)] }));
      return;
    }
    if (step === 2) {
      res.writeHead(200, { "Content-Type": MIME.json });
      res.end(JSON.stringify({ slots: [makeSlot(86)] }));
      return;
    }
    pendingRes.push(res);
  });
  let close = async () => {};
  try {
    const opened = await openBrowser();
    const browser = opened.browser; close = opened.close;
    const ctx = await browser.newContext({ viewport: { width: 1366, height: 900 } });
    const errors = [];
    const tabA = await ctx.newPage();
    tabA.on("pageerror", (e) => errors.push(e.stack || e.message));

    await tabA.goto(`${srv.origin}/#/collie`, { waitUntil: "domcontentloaded" });
    await tabA.waitForFunction(() => Object.keys(localStorage).some((k) => k.startsWith("duomu.header-status-cache.") && (localStorage.getItem(k) || "").includes("82%")));

    // Fill remaining same-origin localStorage quota so a new cache key hits real QuotaExceededError.
    const filled = await tabA.evaluate(() => {
      let idx = 0;
      for (const size of [262144, 32768, 4096, 512, 64, 8]) {
        const chunk = "x".repeat(size);
        while (true) {
          try { localStorage.setItem(`pad_${idx++}`, chunk); } catch { break; }
        }
      }
      let probeFailed = false;
      try { localStorage.setItem("duomu.header-status-cache.probe", "y".repeat(600)); } catch { probeFailed = true; }
      localStorage.removeItem("duomu.header-status-cache.probe");
      return probeFailed;
    });
    assert.equal(filled, true, "test fixture must fill real browser localStorage quota");

    // Refresh to equal-length 86%: live view shows 86%, QuotaExceededError must NOT delete valid 82%.
    await tabA.locator("#v-duomu [data-hs-toggle='usage']").click();
    await tabA.locator("#v-duomu [data-hs-refresh='usage']").click();
    await tabA.waitForFunction(() => (document.querySelector("#v-duomu [data-hdr-slots]")?.textContent || "").includes("86%"));
    await tabA.waitForTimeout(150);

    const remaining = await tabA.evaluate(() => Object.keys(localStorage)
      .filter((k) => k === "duomu.header-status-cache" || k.startsWith("duomu.header-status-cache."))
      .map((k) => localStorage.getItem(k)));
    assert.equal(remaining.length, 1, "quota-full write failure must retain 1 valid cache record");
    assert.equal(remaining[0].includes("82%"), true);

    // Cold Tab B with hanging request must still hydrate 82% (never blank).
    const tabB = await ctx.newPage();
    tabB.on("pageerror", (e) => errors.push(e.stack || e.message));
    await tabB.goto(`${srv.origin}/#/collie`, { waitUntil: "domcontentloaded" });
    await tabB.waitForFunction(() => (document.querySelector("#v-duomu [data-hdr-slots]")?.textContent || "").includes("82%"));
    assert.deepEqual(errors, []);
    await ctx.close();
  } finally {
    for (const r of pendingRes) try { r.end(); } catch {}
    await close();
    await srv.close();
  }
});

test("Browser R4 P1-2 cold load on plain LAN HTTP re-enumerates vanished key and hydrates 86% with zero gap", { skip: !canRunBrowser || !!endpoint }, async () => {
  let serveFresh = false;
  const pendingRes = [];
  const srv = await startFixtureServer((_req, res) => {
    if (serveFresh) {
      serveFresh = false;
      res.writeHead(200, { "Content-Type": MIME.json });
      res.end(JSON.stringify({ slots: [makeSlot(86)] }));
      return;
    }
    pendingRes.push(res);
  });
  let close = async () => {};
  try {
    const opened = await openBrowser([
      "--no-proxy-server",
      "--host-resolver-rules=MAP lan.collie.test 127.0.0.1",
    ]);
    const browser = opened.browser; close = opened.close;
    const ctx = await browser.newContext({ viewport: { width: 1366, height: 900 } });
    const errors = [];
    const tabA = await ctx.newPage();
    tabA.on("pageerror", (e) => errors.push(e.stack || e.message));
    const cdpA = await ctx.newCDPSession(tabA);
    await cdpA.send("Debugger.enable");

    const seedTs = Date.now() - 60_000;
    await tabA.addInitScript(({ ts, slot }) => {
      localStorage.setItem("duomu.header-status-auth-gen", JSON.stringify("gen-r4"));
      localStorage.setItem("duomu.header-status-cache.old-82", JSON.stringify({ v: 2, authGen: "gen-r4", savedAt: ts, slot }));
      const origGet = Storage.prototype.getItem;
      let armed = true;
      Storage.prototype.getItem = function (k) {
        if (armed && k === "duomu.header-status-cache.old-82") {
          armed = false;
          debugger; // Pause Tab A right after enumerating old-82 and before reading its value.
        }
        return origGet.call(this, k);
      };
    }, { ts: seedTs, slot: makeSlot(82) });

    const paused = new Promise((res, rej) => {
      const t = setTimeout(() => rej(new Error("Tab A did not pause before getItem")), 10_000);
      cdpA.once("Debugger.paused", () => { clearTimeout(t); res(); });
    });
    const gotoA = tabA.goto(`${srv.lanOrigin}/#/collie`, { waitUntil: "domcontentloaded" });
    await Promise.race([paused, gotoA.catch((e) => { throw e; }).then(() => paused)]);

    // While Tab A is frozen between key enumeration and value read, Tab B writes 86% and deletes old-82.
    const tabB = await ctx.newPage();
    tabB.on("pageerror", (e) => errors.push(e.stack || e.message));
    serveFresh = true;
    await tabB.goto(`${srv.lanOrigin}/#/collie`, { waitUntil: "domcontentloaded" });
    const envB = await tabB.evaluate(() => ({ secure: window.isSecureContext, locks: typeof navigator.locks }));
    assert.equal(envB.secure, false);
    assert.equal(envB.locks, "undefined");
    await tabB.waitForFunction(() => localStorage.getItem("duomu.header-status-cache.old-82") === null
      && Object.keys(localStorage).some((k) => k.startsWith("duomu.header-status-cache.") && (localStorage.getItem(k) || "").includes("86%")));

    // Resume Tab A: must re-enumerate and hydrate 86% on its very first hydration while request stays pending!
    await cdpA.send("Debugger.resume");
    await gotoA;
    await tabA.waitForFunction(() => (document.querySelector("#v-duomu [data-hdr-slots]")?.textContent || "").includes("86%"));
    assert.deepEqual(errors, []);
    await ctx.close();
  } finally {
    for (const r of pendingRes) try { r.end(); } catch {}
    await close();
    await srv.close();
  }
});

test("Browser R5 snapshot key enumeration never calls Storage.key(i) and survives concurrent pref-padded replacement on plain LAN HTTP", { skip: !canRunBrowser || !!endpoint }, async () => {
  let serveFresh = false;
  const pendingRes = [];
  const srv = await startFixtureServer((_req, res) => {
    if (serveFresh) {
      serveFresh = false;
      res.writeHead(200, { "Content-Type": MIME.json });
      res.end(JSON.stringify({ slots: [makeSlot(86)] }));
      return;
    }
    pendingRes.push(res);
  });
  let close = async () => {};
  try {
    const opened = await openBrowser([
      "--no-proxy-server",
      "--host-resolver-rules=MAP lan.collie.test 127.0.0.1",
    ]);
    const browser = opened.browser; close = opened.close;
    const ctx = await browser.newContext({ viewport: { width: 1366, height: 900 } });
    const errors = [];
    const tabA = await ctx.newPage();
    tabA.on("pageerror", (e) => errors.push(e.stack || e.message));
    const cdpA = await ctx.newCDPSession(tabA);
    await cdpA.send("Debugger.enable");

    const seedTs = Date.now() - 60_000;
    await tabA.addInitScript(({ ts, slot }) => {
      localStorage.setItem("duomu.last", JSON.stringify("p0"));
      localStorage.setItem("duomu.test-pref-0", JSON.stringify("a"));
      localStorage.setItem("duomu.test-pref-1", JSON.stringify("b"));
      localStorage.setItem("duomu.test-pref-2", JSON.stringify("c"));
      localStorage.setItem("duomu.header-status-auth-gen", JSON.stringify("gen-r5"));
      localStorage.setItem("duomu.header-status-cache.old-82", JSON.stringify({ v: 2, authGen: "gen-r5", savedAt: ts, slot }));

      window.__storageKeyCalls = 0;
      const origKey = Storage.prototype.key;
      Storage.prototype.key = function (i) {
        window.__storageKeyCalls++;
        return origKey.call(this, i);
      };

      // Pause Tab A immediately after Object.keys(localStorage) snapshot returns the cache key.
      const origKeys = Object.keys;
      let armed = true;
      Object.keys = function (obj) {
        const res = origKeys.call(this, obj);
        if (armed && obj === localStorage && res.includes("duomu.header-status-cache.old-82")) {
          armed = false;
          debugger;
        }
        return res;
      };
    }, { ts: seedTs, slot: makeSlot(82) });

    const paused = new Promise((res, rej) => {
      const t = setTimeout(() => rej(new Error("Tab A did not pause after Object.keys(localStorage) snapshot")), 10_000);
      cdpA.once("Debugger.paused", () => { clearTimeout(t); res(); });
    });
    const gotoA = tabA.goto(`${srv.lanOrigin}/#/collie`, { waitUntil: "domcontentloaded" });
    await Promise.race([paused, gotoA.catch((e) => { throw e; }).then(() => paused)]);

    // While Tab A is frozen right after taking its key snapshot, Tab B replaces old-82 with 86%.
    const tabB = await ctx.newPage();
    tabB.on("pageerror", (e) => errors.push(e.stack || e.message));
    serveFresh = true;
    await tabB.goto(`${srv.lanOrigin}/#/collie`, { waitUntil: "domcontentloaded" });
    const envB = await tabB.evaluate(() => ({ secure: window.isSecureContext, locks: typeof navigator.locks }));
    assert.equal(envB.secure, false);
    assert.equal(envB.locks, "undefined");
    await tabB.waitForFunction(() => localStorage.getItem("duomu.header-status-cache.old-82") === null
      && Object.keys(localStorage).some((k) => k.startsWith("duomu.header-status-cache.") && (localStorage.getItem(k) || "").includes("86%")));

    // Resume Tab A: detects vanished old-82 from snapshot, takes fresh snapshot, hydrates 86% with zero Storage.key() calls!
    await cdpA.send("Debugger.resume");
    await gotoA;
    await tabA.waitForFunction(() => (document.querySelector("#v-duomu [data-hdr-slots]")?.textContent || "").includes("86%"));
    assert.equal(await tabA.evaluate(() => window.__storageKeyCalls), 0, "must not use live Storage.key(i) enumeration");
    assert.deepEqual(errors, []);
    await ctx.close();
  } finally {
    for (const r of pendingRes) try { r.end(); } catch {}
    await close();
    await srv.close();
  }
});
