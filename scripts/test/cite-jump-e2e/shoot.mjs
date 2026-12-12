// One-off screenshot tool for the cite-jump delivery: drives the same harness
// server as the e2e test and saves desktop/mobile evidence under the path in
// SHOOT_OUT (not committed to the repo).
import { createServer } from "node:http";
import { createRequire } from "node:module";
import { existsSync, mkdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { join, normalize, extname } from "node:path";

const playwrightPath = process.env.COLLIE_TEST_PLAYWRIGHT;
const outDir = process.env.SHOOT_OUT;
if (!playwrightPath || !outDir) {
  console.error("set COLLIE_TEST_PLAYWRIGHT and SHOOT_OUT");
  process.exit(1);
}
const { chromium } = createRequire(import.meta.url)(playwrightPath);
const webRoot = fileURLToPath(new URL("../../../web/", import.meta.url));
const harnessScript = readFileSync(fileURLToPath(new URL("./harness.js", import.meta.url)), "utf8");
mkdirSync(outDir, { recursive: true });

const MIME = { ".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".svg": "image/svg+xml", ".png": "image/png", ".woff2": "font/woff2", ".json": "application/json", ".webmanifest": "application/manifest+json" };
const server = createServer((req, res) => {
  const url = new URL(req.url, "http://harness");
  if (url.pathname === "/__e2e/harness.js") { res.setHeader("content-type", MIME[".js"]); return res.end(harnessScript); }
  const rel = decodeURIComponent(url.pathname.slice(1)) || "index.html";
  const file = normalize(join(webRoot, rel));
  if (!file.startsWith(webRoot) || !existsSync(file) || !statSync(file).isFile()) { res.statusCode = 404; return res.end("not found"); }
  res.setHeader("content-type", MIME[extname(file)] || "application/octet-stream");
  let body = readFileSync(file);
  if (rel === "index.html") body = body.toString("utf8").replace("<head>", '<head>\n<script src="/__e2e/harness.js"></script>');
  res.end(body);
});

const seedQuote = (page, node = "hub") => page.evaluate((n) => {
  const e = window.__e2e;
  e.setEntries([e.talkEntry("user", e.quoteText(n), { ago: 2 }), e.talkEntry("collie", "收到，这就看。", { ago: 1 })]);
}, node);
const seedBareHeader = (page) => page.evaluate(() => {
  const e = window.__e2e;
  e.setEntries([e.talkEntry("user", e.legacyQuoteText("hub").replace("[引用 1] hub:", "[引用 1] "), { ago: 2 })]);
});
const nextFrame = (page) => page.evaluate(() => window.__e2e.nextFrame());

await new Promise((r) => server.listen(0, "127.0.0.1", r));
const origin = `http://127.0.0.1:${server.address().port}`;
const executablePath = process.env.COLLIE_TEST_CHROMIUM;
const browser = await chromium.launch(executablePath ? { executablePath } : undefined);
const overflows = [];

async function shoot(name, { width, height, touch, scenario, node, bare = false, hubs = false, action }) {
  const context = await browser.newContext({ locale: "zh-CN", viewport: { width, height }, hasTouch: touch, isMobile: touch, deviceScaleFactor: 2 });
  const page = await context.newPage();
  await page.goto(origin + (hubs ? "/?e2e_hubs=1" : "") + "/#/collie", { waitUntil: "load" });
  await page.waitForFunction(() => document.querySelector("#app") && !document.querySelector("#app").hidden);
  if (hubs) await page.waitForFunction(() => window.__e2eES.instances.length >= 2);
  await page.evaluate((s) => window.__e2e.setFileScenario(s), scenario);
  if (bare) await seedBareHeader(page); else await seedQuote(page, node);
  await nextFrame(page);
  if (action) await action(page);
  await page.waitForTimeout(400);
  const overflow = await page.evaluate(() => {
    const doc = document.documentElement;
    return { width: doc.clientWidth, scrollWidth: doc.scrollWidth, overflowX: doc.scrollWidth > doc.clientWidth };
  });
  if (overflow.overflowX) overflows.push(`${name} @${width}px`);
  await page.screenshot({ path: join(outDir, name) });
  await context.close();
  console.log("shot", name, JSON.stringify(overflow));
}

await shoot("impl-before-desktop.png", { width: 1440, height: 900, touch: false, scenario: "match" });
await shoot("impl-jump-desktop.png", {
  width: 1440, height: 900, touch: false, scenario: "match",
  action: (p) => p.locator("#super-thread a[data-cite-path]").first().click().then(() => p.waitForSelector("#app.has-file .fv-line[data-located-line]")),
});
await shoot("impl-stale-desktop.png", {
  width: 1440, height: 900, touch: false, scenario: "updated",
  action: (p) => p.locator("#super-thread a[data-cite-path]").first().click().then(() => p.waitForSelector(".stale-wrap")),
});
await shoot("impl-unresolved-desktop.png", {
  width: 1440, height: 900, touch: false, scenario: "match", bare: true,
  action: (p) => p.locator("#super-thread a[data-cite-path]").first().click().then(() => p.waitForSelector(".stale-wrap")),
});
await shoot("impl-binary-desktop.png", {
  width: 1440, height: 900, touch: false, scenario: "binary",
  action: (p) => p.locator("#super-thread a[data-cite-path]").first().click().then(() => p.waitForSelector(".stale-wrap")),
});
await shoot("impl-outofrange-desktop.png", {
  width: 1440, height: 900, touch: false, scenario: "truncated",
  action: (p) => p.evaluate(() => {
    const e = window.__e2e;
    e.setEntries([e.talkEntry("user", e.quoteText("hub", { a: 150, b: 160 }), { ago: 2 })]);
  }).then(() => nextFrame(p))
    .then(() => p.locator("#super-thread a[data-cite-path]").first().click())
    .then(() => p.waitForSelector(".cite-out-of-range")),
});
await shoot("impl-crosshub-desktop.png", {
  width: 1440, height: 900, touch: false, scenario: "match", hubs: true,
  action: (p) => p.evaluate(() => {
    const e = window.__e2e;
    e.setEntries([e.talkEntry("user", e.quoteText("remote-box", { machine: "node-a!hub-a" }), { ago: 2 })]);
  }).then(() => nextFrame(p))
    .then(() => p.locator("#super-thread a[data-cite-path]").first().click())
    .then(() => p.waitForSelector("#app.has-file .fv-line[data-located-line]")),
});
await shoot("impl-jump-tablet.png", {
  width: 834, height: 1112, touch: false, scenario: "match",
  action: (p) => p.locator("#super-thread a[data-cite-path]").first().click().then(() => p.waitForSelector("#app.has-file .fv-line[data-located-line]")),
});
await shoot("impl-lost-mobile.png", {
  width: 390, height: 844, touch: true, scenario: "lost",
  action: (p) => p.locator("#super-thread a[data-cite-path]").first().click().then(() => p.waitForSelector(".stale-wrap")),
});
await shoot("impl-jump-mobile.png", {
  width: 390, height: 844, touch: true, scenario: "match",
  action: (p) => p.locator("#super-thread a[data-cite-path]").first().click().then(() => p.waitForSelector("#app.has-file .fv-line[data-located-line]")),
});
await shoot("impl-unresolved-mobile.png", {
  width: 390, height: 844, touch: true, scenario: "match", bare: true,
  action: (p) => p.locator("#super-thread a[data-cite-path]").first().click().then(() => p.waitForSelector(".stale-wrap")),
});

await browser.close();
server.close();
writeFileSync(join(outDir, "shoot-done.txt"), JSON.stringify({ overflows }, null, 2));
if (overflows.length) { console.error("horizontal overflow:", overflows); process.exit(1); }
