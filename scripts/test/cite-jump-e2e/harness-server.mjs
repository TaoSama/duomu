// Shared real-browser harness for the reader e2e tests: serves the real web/
// tree with harness.js injected before boot, and opens a page on #/duomu.
import { createServer } from "node:http";
import { existsSync, readFileSync, statSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { join, normalize, extname } from "node:path";

const webRoot = fileURLToPath(new URL("../../../web/", import.meta.url));
const harnessScript = readFileSync(fileURLToPath(new URL("./harness.js", import.meta.url)), "utf8");

const MIME = {
  ".html": "text/html; charset=utf-8",
  ".js": "text/javascript; charset=utf-8",
  ".css": "text/css",
  ".svg": "image/svg+xml",
  ".png": "image/png",
  ".woff2": "font/woff2",
  ".json": "application/json",
  ".webmanifest": "application/manifest+json",
};

export function withServer(run) {
  const server = createServer((req, res) => {
    const url = new URL(req.url, "http://harness");
    if (url.pathname === "/__e2e/harness.js") {
      res.setHeader("content-type", MIME[".js"]);
      return res.end(harnessScript);
    }
    const rel = decodeURIComponent(url.pathname.slice(1)) || "index.html";
    const file = normalize(join(webRoot, rel));
    if (!file.startsWith(webRoot) || !existsSync(file) || !statSync(file).isFile()) {
      res.statusCode = 404;
      return res.end("not found: " + rel);
    }
    res.setHeader("content-type", MIME[extname(file)] || "application/octet-stream");
    let body = readFileSync(file);
    if (rel === "index.html") {
      body = body.toString("utf8").replace("<head>", '<head>\n<script src="/__e2e/harness.js"></script>');
    }
    res.end(body);
  });
  return new Promise((resolve, reject) => {
    server.listen(0, "127.0.0.1", async () => {
      const origin = `http://127.0.0.1:${server.address().port}`;
      try { await run(origin); resolve(); } catch (e) { reject(e); } finally { server.close(); }
    });
  });
}

export async function launch(chromium, viewport, touch = false) {
  const executablePath = process.env.COLLIE_TEST_CHROMIUM;
  const browser = await chromium.launch(executablePath ? { executablePath } : undefined);
  const context = await browser.newContext({ locale: "zh-CN", viewport, hasTouch: touch, isMobile: touch });
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", (e) => errors.push("pageerror: " + e.message));
  page.on("console", (m) => { if (m.type() === "error") errors.push("console: " + m.text()); });
  return {
    context, page, errors,
    async goto(origin) {
      await page.goto(origin + "/#/duomu", { waitUntil: "load" });
      await page.waitForFunction(() => document.querySelector("#app") && !document.querySelector("#app").hidden, { timeout: 8000 });
      await page.evaluate(() => window.__e2e.nextFrame());
    },
    close: () => browser.close(),
  };
}

// The reader has slid in: over the page in a narrow window, as a column of the page in
// a wide one. Only these two, because a transition of something out of sight, such as
// the scrollbar colour of the closed sidebar, may never end.
export const readerSettled = (page) => page.waitForFunction(
  () => ["#app", "#file-view"].every((selector) => !document.querySelector(selector).getAnimations().length),
  null, { timeout: 5000 });
