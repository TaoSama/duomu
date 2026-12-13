import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { createServer } from "node:http";
import { createRequire } from "node:module";
import { join, extname } from "node:path";
import { test } from "node:test";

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

async function serveRelease(t) {
  let build = "old";
  const precache = Promise.withResolvers();
  // Use the real app and service worker. The demo supplies chat data, and
  // one API endpoint supplies the live build header during the release.
  const index = (await readFile(new URL("index.html", demo), "utf8"))
    .replace("</head>", '<link rel="manifest" href="/manifest.webmanifest"></head>')
    .replace('<script src="app.js"></script>', '<script src="/fixture-release.js"></script><script src="app.js"></script>');
  const worker = await readFile(new URL("sw.js", web), "utf8");
  const demoJS = (await readFile(new URL("demo.js", demo), "utf8"))
    .replace('if (i < 0)', 'if (i < 0 || u.pathname === "/api/test-build")');
  const releaseScript = `collieApp.register(function* (shared) {
    yield {};
    window.checkRelease = () => shared.api("/api/test-build");
  });`;

  const server = createServer(async (req, res) => {
    const path = new URL(req.url, "http://localhost").pathname;
    res.setHeader("Cache-Control", "no-cache");
    try {
      if (path === "/api/test-build") {
        res.setHeader("X-Collie-Web", build);
        res.setHeader("Content-Type", "application/json");
        return res.end("{}");
      }
      res.setHeader("Content-Type", path === "/" ? types[".html"] : types[extname(path)] || "application/octet-stream");
      if (path === "/demo.js") return res.end(demoJS);
      if (path === "/fixture-release.js") return res.end(releaseScript);
      if (path === "/") return res.end(index.replace("<html ", `<html data-fixture-build="${build}" `));
      if (path === "/sw.js") {
        return res.end(worker.replace('"__BUILD__"', JSON.stringify(build))
          .replace('["__SHELL__"]', JSON.stringify(["/", "/app-core.js", "/fixture-precache.css"])));
      }
      if (path === "/fixture-precache.css") {
        if (build === "new") await precache.promise;
        return res.end("");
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
    activate: precache.resolve,
  };
}

const scenarios = [
  { name: "phone", width: 390, height: 844, touch: true, worker: true },
  { name: "tablet", width: 820, height: 1000, touch: true, worker: true },
  { name: "browser", width: 1280, height: 850, touch: false, worker: false },
  { name: "stalled-install", width: 390, height: 844, touch: true, worker: true, stalled: true },
];

test("the update toast reloads the released chat after a tap", { skip: !playwright, timeout: 100_000 }, async (t) => {
  const { chromium } = createRequire(import.meta.url)(playwright);
  const browser = endpoint ? await chromium.connectOverCDP(endpoint, { noDefaults: true }) : await chromium.launch();
  t.after(() => browser.close());

  for (const { name, width, height, touch, worker, stalled } of scenarios) {
    await t.test(name, { timeout: stalled ? 35_000 : 22_000 }, async (subtest) => {
      const release = await serveRelease(subtest);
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
      await page.goto(release.url);
      await page.locator("#super-thread .msg").first().waitFor({ timeout: 8000 });
      if (worker) {
        await page.waitForFunction(() => navigator.serviceWorker.controller, null, { timeout: 8000 });
        await page.reload();
      }
      await page.evaluate(async () => {
        await window.checkRelease();
        localStorage.setItem("update-fixture-local", "keep");
        sessionStorage.setItem("update-fixture-session", "keep");
        const cache = await caches.open("update-fixture");
        await cache.put("/fixture-state", new Response("keep"));
      });
      if (touch) await page.touchscreen.tap(width - 4, height / 2);
      else await page.mouse.click(width - 4, height / 2);

      release.release();
      await page.evaluate(() => window.checkRelease());
      const toast = page.locator("#update-bar");
      await toast.waitFor({ timeout: 4000 });
      if (worker) {
        await page.waitForFunction(async () => (await navigator.serviceWorker.getRegistration())?.installing,
          null, { timeout: 5000 });
      }
      await toast.click({ trial: true, timeout: 2000 });
      await save("offered");
      const originalDocument = worker && await page.evaluate(() => performance.timeOrigin);
      const observeNavigation = worker && page.waitForEvent("framenavigated", {
        predicate: (frame) => frame === page.mainFrame(), timeout: 3000,
      }).then(() => true, (error) => {
        if (error.name !== "TimeoutError") throw error;
        return false;
      });
      await (touch ? toast.tap({ timeout: 2000 }) : toast.click({ timeout: 2000 }));

      if (worker) {
        const earlyNavigation = await observeNavigation;
        if (earlyNavigation) {
          await page.waitForLoadState("domcontentloaded");
          subtest.diagnostic("Build after premature reload: " + await page.locator("html").getAttribute("data-fixture-build"));
        }
        await save("while-installing");
        assert.equal(earlyNavigation, false, "tapping must not reload the old cached page while the new worker installs");
        assert.equal(await toast.isDisabled(), true);
        assert.match(await toast.textContent(), /正在刷新到最新版本/);
        if (stalled) {
          await page.waitForFunction((origin) => performance.timeOrigin !== origin, originalDocument, { timeout: 13_000 });
          await page.locator("#super-thread .msg").first().waitFor({ timeout: 8000 });
          assert.equal(await page.locator("html").getAttribute("data-fixture-build"), "old");
          const shellCaches = await page.evaluate(async () => (await caches.keys())
            .filter((key) => key.startsWith("collie-shell-")).sort());
          assert.deepEqual(shellCaches, ["collie-shell-new", "collie-shell-old"]);
          assert.ok(await page.evaluate(async () => (await navigator.serviceWorker.getRegistration())?.installing),
            "the normal fallback reload completes even while precaching is blocked");
          subtest.diagnostic("Fallback reloaded the old shell and preserved both shell caches.");
          await save("fallback");
        }
        release.activate();
      }

      await page.waitForFunction(() => document.documentElement.dataset.fixtureBuild === "new", null, { timeout: 8000 });
      await page.locator("#super-thread .msg").first().waitFor({ timeout: 8000 });
      assert.equal(await toast.count(), 0);
      assert.deepEqual(deletedCaches, [], "the page must not delete shell caches");
      const state = await page.evaluate(async () => ({
        local: localStorage.getItem("update-fixture-local"),
        session: sessionStorage.getItem("update-fixture-session"),
        cached: await (await caches.match("/fixture-state")).text(),
        shellCaches: (await caches.keys()).filter((key) => key.startsWith("collie-shell-")).sort(),
      }));
      assert.deepEqual(state, {
        local: "keep", session: "keep", cached: "keep",
        shellCaches: worker ? ["collie-shell-new"] : [],
      });
      subtest.diagnostic("Loaded the new build with local storage, session storage and unrelated cache intact.");
      await save("updated");
    });
  }
});
