import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { createServer } from "node:http";
import { createRequire } from "node:module";
import { join, extname } from "node:path";
import { test } from "node:test";
import { setTimeout as delay } from "node:timers/promises";
import { gzipSync } from "node:zlib";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const endpoint = process.env.COLLIE_TEST_CDP;
const screenshots = process.env.COLLIE_TEST_SCREENSHOTS;
const web = new URL("../../web/", import.meta.url);
const demo = new URL("../../docs/demo/", import.meta.url);
const docs = new URL("../../docs/", import.meta.url);
const types = {
  ".html": "text/html", ".js": "text/javascript", ".css": "text/css",
  ".svg": "image/svg+xml", ".png": "image/png", ".woff2": "font/woff2",
  ".webmanifest": "application/manifest+json",
};

const mermaid = "/vendor/mermaid/mermaid.min.js";
const PRE_CACHE_BYTES_PER_SECOND = 96 * 1024;
const SLOW_INSTALL_OBSERVATION_MS = 12_500;

async function serveRelease(t, slow, { deferTakeover = false } = {}) {
  let build = "old";
  let failPrecache = false;
  let workerChecks = 0;
  const precache = Promise.withResolvers();
  const installing = Promise.withResolvers();
  const shell = ["/", "/app-core.js", "/fixture-precache.css"];
  const bundle = slow ? gzipSync(await readFile(new URL("." + mermaid, web))) : null;
  if (slow) {
    assert.ok(bundle.length > PRE_CACHE_BYTES_PER_SECOND * (SLOW_INSTALL_OBSERVATION_MS / 1000 + 1));
    shell.push(mermaid);
  }
  // Use the real app and service worker. The demo supplies chat data, and
  // one API endpoint supplies the live build header during the release.
  const index = (await readFile(new URL("index.html", demo), "utf8"))
    .replace("</head>", '<link rel="manifest" href="/manifest.webmanifest"></head>')
    .replace('<script src="app.js"></script>', '<script src="/fixture-release.js"></script><script src="app.js"></script>');
  const worker = await readFile(new URL("sw.js", web), "utf8");
  const demoJS = (await readFile(new URL("demo.js", demo), "utf8"))
    .replace('if (i < 0)', 'if (i < 0 || u.pathname === "/api/test-build")');
  const releaseScript = `duomuApp.register(function* (shared) {
    yield {};
    window.checkRelease = () => shared.api("/api/test-build");
  });`;

  const server = createServer(async (req, res) => {
    const path = new URL(req.url, "http://localhost").pathname;
    res.setHeader("Cache-Control", "no-cache");
    try {
      if (path === "/api/test-build") {
        res.setHeader("X-Duomu-Web", build);
        res.setHeader("Content-Type", "application/json");
        return res.end("{}");
      }
      res.setHeader("Content-Type", path === "/" ? types[".html"] : types[extname(path)] || "application/octet-stream");
      if (path === "/demo.js") return res.end(demoJS);
      if (path === "/fixture-release.js") return res.end(releaseScript);
      if (path === "/") return res.end(index.replace("<html ", `<html data-fixture-build="${build}" `));
      if (path === "/sw.js") {
        workerChecks += 1;
        let script = worker.replace('"__BUILD__"', JSON.stringify(build))
          .replace('["__SHELL__"]', JSON.stringify(shell));
        if (deferTakeover && build === "new") {
          assert.ok(script.includes(".then(() => self.skipWaiting())"), "sw.js install must call skipWaiting()");
          script = script.replace(".then(() => self.skipWaiting())", "");
        }
        return res.end(script);
      }
      if (path === "/fixture-precache.css") {
        if (build === "new") {
          installing.resolve();
          await precache.promise;
          if (failPrecache) {
            failPrecache = false;
            res.statusCode = 500;
          }
        }
        return res.end("");
      }
      if (slow && path === mermaid) {
        const throttle = build === "new";
        if (throttle) await precache.promise;
        res.setHeader("Content-Encoding", "gzip");
        res.setHeader("Content-Length", bundle.length);
        for (let offset = 0; offset < bundle.length; offset += PRE_CACHE_BYTES_PER_SECOND) {
          if (throttle && offset > 0) await delay(1000);
          if (res.destroyed) return;
          res.write(bundle.subarray(offset, offset + PRE_CACHE_BYTES_PER_SECOND));
        }
        return res.end();
      }
      const assets = path.startsWith("/img/") ? docs :
        ["/app-core.js", "/share-storage.js", "/manifest.webmanifest"].includes(path) ? web : demo;
      return res.end(await readFile(new URL("." + path, assets)));
    } catch (error) {
      if (error.code !== "ENOENT" && error.code !== "EISDIR") {
        t.diagnostic(error.stack);
        res.statusCode = 500;
      } else {
        res.statusCode = 404;
      }
      res.end();
    }
  });
  await new Promise((resolve, reject) => server.listen(0, "127.0.0.1", resolve).once("error", reject));
  t.after(() => {
    precache.resolve();
    return new Promise((resolve) => {
      server.close(resolve);
      server.closeAllConnections();
    });
  });
  return {
    url: `http://127.0.0.1:${server.address().port}/#/collie`,
    release: () => { build = "new"; },
    allowPrecache: precache.resolve,
    failNextPrecache: () => { failPrecache = true; },
    workerChecks: () => workerChecks,
    installing: installing.promise,
    bundleBytes: bundle?.length,
  };
}

const scenarios = [
  { name: "phone", width: 390, height: 844, touch: true, worker: true },
  { name: "tablet", width: 820, height: 1000, touch: true, worker: true },
  { name: "browser", width: 1280, height: 850, touch: false, worker: false },
  { name: "first-visit", width: 1280, height: 850, touch: false, worker: true, firstVisit: true },
  { name: "shift-reload", width: 1280, height: 850, touch: false, worker: true, bypass: true },
  { name: "slow-mermaid", width: 390, height: 844, touch: true, worker: true, slow: true },
];

async function bypassWorker(context, page) {
  const cdp = await context.newCDPSession(page);
  const loaded = page.waitForEvent("load");
  await cdp.send("Page.reload", { ignoreCache: true });
  await loaded;
  const bypassed = await page.evaluate(async () => ({
    hasController: !!navigator.serviceWorker.controller,
    hasActive: !!(await navigator.serviceWorker.getRegistration())?.active,
  }));
  assert.deepEqual(bypassed, { hasController: false, hasActive: true });
}

test("the update toast reloads the released chat after a tap", { skip: !playwright, timeout: 100_000 }, async (t) => {
  const { chromium } = createRequire(import.meta.url)(playwright);
  const browser = endpoint ? await chromium.connectOverCDP(endpoint, { noDefaults: true }) : await chromium.launch();
  t.after(() => browser.close());

  for (const { name, width, height, touch, worker, slow, firstVisit, bypass } of scenarios) {
    await t.test(name, { timeout: slow ? 45_000 : 22_000 }, async (subtest) => {
      const release = await serveRelease(subtest, slow);
      const context = await browser.newContext({
        viewport: { width, height }, isMobile: touch, hasTouch: touch, locale: "zh-CN",
        serviceWorkers: worker ? "allow" : "block",
      });
      subtest.after(() => context.close());
      const deletedCaches = [];
      await context.exposeBinding("recordCacheDeletion", (_, key) => { deletedCaches.push(key); });
      await context.addInitScript(() => {
        const remove = CacheStorage.prototype.delete;
        CacheStorage.prototype.delete = async function (key) {
          await window.recordCacheDeletion(key);
          return remove.call(this, key);
        };
      });
      const page = await context.newPage();
      page.on("pageerror", (error) => subtest.diagnostic(error.stack));
      const save = (stage) => screenshots && page.screenshot({ path: join(screenshots, `${name}-${stage}.png`), animations: "disabled" });
      const navigations = [];
      page.on("request", (request) => {
        if (request.isNavigationRequest() && request.frame() === page.mainFrame()) navigations.push(Date.now());
      });
      await page.goto(release.url);
      await page.locator("#super-thread .msg").first().waitFor({ timeout: 8000 });
      if (worker) {
        await page.waitForFunction(() => navigator.serviceWorker.controller?.state === "activated", null, { timeout: 8000 });
        assert.equal(navigations.length, 1, "first installation does not reload");
        if (bypass) {
          await bypassWorker(context, page);
        } else if (!firstVisit) {
          await page.reload();
        }
      }
      await page.evaluate(async () => {
        await window.checkRelease();
        localStorage.setItem("update-fixture-local", "keep");
        sessionStorage.setItem("update-fixture-session", "keep");
        const cache = await caches.open("update-fixture");
        await cache.put("/fixture-state", new Response("keep"));
      });
      if (touch) await page.touchscreen.tap(width - 4, height / 2);
      else await page.keyboard.press("Shift");

      const originalDocument = await page.evaluate(() => performance.timeOrigin);
      navigations.length = 0;
      release.release();
      await page.evaluate(() => window.checkRelease());
      const toast = page.locator("#update-bar");
      if (worker) {
        const firstSignal = await Promise.race([
          release.installing.then(() => "installing"),
          toast.waitFor({ timeout: 6000 }).then(() => "toast", (err) => {
            if (err.name === "TimeoutError") return "neither";
            throw err;
          }),
        ]);
        assert.equal(firstSignal, "installing", "the worker must start installing before the toast appears");
        assert.equal(await toast.count(), 0, "the build header must not offer updates while installing");
        await save("while-installing");
        release.allowPrecache();
        if (slow) {
          await assert.rejects(toast.waitFor({ timeout: SLOW_INSTALL_OBSERVATION_MS }), { name: "TimeoutError" });
          assert.ok(await page.evaluate(async () => (await navigator.serviceWorker.getRegistration())?.installing));
          subtest.diagnostic(`Still installing the ${release.bundleBytes}-byte Mermaid bundle after ${SLOW_INSTALL_OBSERVATION_MS}ms.`);
        }
      }
      await toast.waitFor({ timeout: 9000 }).catch(async (err) => {
        subtest.diagnostic(JSON.stringify(await page.evaluate(async (before) => {
          const registration = await navigator.serviceWorker?.getRegistration();
          return {
            reloaded: performance.timeOrigin !== before, build: document.documentElement.dataset.fixtureBuild, hidden: document.hidden,
            installing: registration?.installing?.state, waiting: registration?.waiting?.state, active: registration?.active?.state,
            controlled: !!registration?.active && registration.active === navigator.serviceWorker.controller,
          };
        }, originalDocument).catch((failure) => failure.message)));
        throw err;
      });
      assert.equal(await page.evaluate(() => performance.timeOrigin), originalDocument);
      if (worker) {
        const ready = await page.evaluate(async () => {
          const registration = await navigator.serviceWorker.getRegistration();
          return registration.active === navigator.serviceWorker.controller && registration.active.state === "activated";
        });
        assert.equal(ready, true, "the toast only appears once the new worker controls the page");
      }
      await save("offered");
      const clickedAt = Date.now();
      await (touch ? toast.tap({ timeout: 2000 }) : toast.click({ timeout: 2000 }));
      await page.waitForFunction(() => document.documentElement.dataset.fixtureBuild === "new", null, { timeout: 8000 });
      assert.equal(navigations.length, 1);
      assert.ok(navigations[0] - clickedAt < 2500, "the tap must reload without a takeover wait");
      subtest.diagnostic(`Click to single reload: ${navigations[0] - clickedAt}ms.`);
      await page.locator("#super-thread .msg").first().waitFor({ timeout: 8000 });
      assert.equal(await toast.count(), 0);
      assert.deepEqual(deletedCaches, [], "the page must not delete shell caches");
      const state = await page.evaluate(async () => ({
        local: localStorage.getItem("update-fixture-local"),
        session: sessionStorage.getItem("update-fixture-session"),
        cached: await (await caches.match("/fixture-state")).text(),
        shellCaches: (await caches.keys()).filter((key) => key.startsWith("duomu-shell-") || key.startsWith("collie-shell-")).sort(),
      }));
      assert.deepEqual(state, {
        local: "keep", session: "keep", cached: "keep",
        shellCaches: worker ? ["duomu-shell-new"] : [],
      });
      subtest.diagnostic("Loaded the new build with local storage, session storage and unrelated cache intact.");
      await save("updated");
    });
  }
  await t.test("two tabs recover from a failed install and offer after either event order", { timeout: 25_000 }, async (subtest) => {
    const release = await serveRelease(subtest, false);
    const context = await browser.newContext();
    subtest.after(() => context.close());
    const a = await context.newPage();
    await a.goto(release.url);
    await a.waitForFunction(() => navigator.serviceWorker.controller?.state === "activated");
    const b = await context.newPage();
    await b.goto(release.url);
    await bypassWorker(context, b);
    const tabs = [a, b];
    const navs = new Map();
    const errors = [];
    for (const page of tabs) {
      await page.evaluate(() => window.checkRelease());
      await page.keyboard.press("Shift");
      navs.set(page, []);
      page.on("pageerror", (error) => errors.push(error.message));
      page.on("request", (request) => {
        if (request.isNavigationRequest() && request.frame() === page.mainFrame()) navs.get(page).push(Date.now());
      });
    }
    await a.evaluate(async () => {
      const registration = await navigator.serviceWorker.getRegistration();
      window.failedInstall = new Promise((resolve) => {
        registration.addEventListener("updatefound", () => {
          const worker = registration.installing;
          worker.addEventListener("statechange", () => {
            if (worker.state === "redundant") resolve();
          });
        }, { once: true });
      });
    });
    release.failNextPrecache();
    release.release();
    await a.evaluate(() => window.checkRelease());
    await release.installing;
    assert.deepEqual(await Promise.all(tabs.map((page) => page.locator("#update-bar").count())), [0, 0]);
    release.allowPrecache();
    await a.evaluate(() => window.failedInstall);
    assert.deepEqual(await Promise.all(tabs.map((page) => page.locator("#update-bar").count())), [0, 0]);
    assert.deepEqual(await Promise.all(tabs.map((page) => page.locator("html").getAttribute("data-fixture-build"))), ["old", "old"]);

    await a.evaluate(() => window.checkRelease());
    await b.waitForFunction(() => navigator.serviceWorker.controller?.state === "activated");
    await a.bringToFront();
    await a.keyboard.press("Shift");
    await a.locator("#update-bar").waitFor({ timeout: 5000 });
    assert.equal(await b.locator("#update-bar").count(), 0, "B has not seen the new build header yet");
    await b.bringToFront();
    await b.keyboard.press("Shift");
    const checksAtTakeover = release.workerChecks();
    const toastB = b.locator("#update-bar");
    for (const page of [b, a, b, a, b, a]) await page.evaluate(() => window.checkRelease());
    await toastB.waitFor({ timeout: 5000 });
    assert.equal(release.workerChecks(), checksAtTakeover, "same-build headers must not request another worker");
    for (const [i, page] of tabs.entries()) {
      const toast = page.locator("#update-bar");
      assert.deepEqual(navs.get(page), []);
      if (screenshots) await page.screenshot({ path: join(screenshots, `two-tabs-${i + 1}-offered.png`) });
      const clickedAt = Date.now();
      await toast.click();
      await page.waitForFunction(() => document.documentElement.dataset.fixtureBuild === "new");
      assert.equal(navs.get(page).length, 1);
      subtest.diagnostic(`Tab ${i + 1} click to single reload: ${navs.get(page)[0] - clickedAt}ms.`);
      assert.equal(await toast.count(), 0);
    }
    assert.deepEqual(errors, []);
  });
  await t.test("a worker left waiting in installed is promoted and offers the reload", { timeout: 22_000 }, async (subtest) => {
    const release = await serveRelease(subtest, false, { deferTakeover: true });
    const context = await browser.newContext({
      viewport: { width: 820, height: 1000 }, isMobile: true, hasTouch: true, locale: "zh-CN",
      serviceWorkers: "allow",
    });
    subtest.after(() => context.close());
    const page = await context.newPage();
    page.on("pageerror", (error) => subtest.diagnostic(error.stack));
    const navigations = [];
    page.on("request", (request) => {
      if (request.isNavigationRequest() && request.frame() === page.mainFrame()) navigations.push(Date.now());
    });
    await page.goto(release.url);
    await page.locator("#super-thread .msg").first().waitFor({ timeout: 8000 });
    await page.waitForFunction(() => navigator.serviceWorker.controller?.state === "activated", null, { timeout: 8000 });
    await page.reload();
    await page.evaluate(() => window.checkRelease());
    await page.touchscreen.tap(820 - 4, 500);

    const originalDocument = await page.evaluate(() => performance.timeOrigin);
    navigations.length = 0;
    release.release();
    await page.evaluate(() => window.checkRelease());
    await release.installing;
    release.allowPrecache();

    const toast = page.locator("#update-bar");
    await toast.waitFor({ timeout: 9000 });
    assert.equal(await page.evaluate(() => performance.timeOrigin), originalDocument);
    const ready = await page.evaluate(async () => {
      const registration = await navigator.serviceWorker.getRegistration();
      return !registration.waiting && registration.active === navigator.serviceWorker.controller && registration.active.state === "activated";
    });
    assert.equal(ready, true, "the waiting worker must be promoted and activated before offering");
    await toast.tap({ timeout: 2000 });
    await page.waitForFunction(() => document.documentElement.dataset.fixtureBuild === "new", null, { timeout: 8000 });
    assert.equal(navigations.length, 1);
    assert.equal(await toast.count(), 0);
  });
});
