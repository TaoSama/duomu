import assert from "node:assert/strict";
import { execFile, spawn } from "node:child_process";
import { createHash, randomBytes } from "node:crypto";
import { once } from "node:events";
import { copyFile, mkdir, mkdtemp, readFile, rm, symlink, writeFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { setTimeout as wait } from "node:timers/promises";
import { after, before, describe, test } from "node:test";
import { promisify } from "node:util";

// For a devbox Chrome container, set COLLIE_TEST_PREVIEW_HOST to its host gateway.
// COLLIE_TEST_CDP=http://127.0.0.1:9222 node --test scripts/test/html-multifile.test.mjs
// The 20 MB report takes a while to open, so each screen size has its own test file
// and every part opens its own page sequentially on one hub built once (running all
// four 20 MB srcdoc loads concurrently starves Chromium on single-core runners).
const endpoint = process.env.COLLIE_TEST_CDP;
const fixtureStart = `<!doctype html>
<link rel="stylesheet" href="style.css">
<script defer src="app.js"></script>
<script type="module" src="mod.mjs"></script>
<h1>Prototype</h1>
<img id="icon" src="assets/icon.svg" alt="">
<input type="range" aria-label="Prototype slider">
<button id="action">Run</button><output id="classic"></output><output id="module"></output>
<button id="probe">Check isolation</button><output id="result"></output>
<button id="leave" onclick="location.href = 'https://outside.invalid/preview-check'">Leave</button>
<script>
const localURL = new URL("./assets/data.json", location.href);
history.replaceState(null, "", "#prototype");
document.querySelector("h1").dataset.boot = String(!navigator.serviceWorker && localURL.pathname.endsWith("/assets/data.json"));
document.querySelector("#probe").onclick = async () => {
  const denied = read => {
    try { return read() === ""; }
    catch (error) { return error.name === "SecurityError"; }
  };
  const checkFetch = async url => {
    try { return (await fetch(url, {credentials: "include"})).status; }
    catch (error) { return error.name; }
  };
  const probe = {
    origin: self.origin,
    cookie: denied(() => document.cookie),
    parent: denied(() => parent.document.body),
    storage: denied(() => localStorage.length),
    api: await checkFetch("/api/state"),
    escaped: await checkFetch("../secret.txt"),
    external: await checkFetch("https://outside.invalid/preview-check"),
    other: await checkFetch(new URL(document.baseURI).searchParams.get("other")),
    symlink: (await fetch("./escape.txt")).status,
  };
  document.querySelector("#result").textContent = JSON.stringify(probe);
};
</script><!--`;
const fixture = fixtureStart + " ".repeat((20 << 20) - Buffer.byteLength(fixtureStart) - 3) + "-->";
assert.equal(Buffer.byteLength(fixture), 20 << 20);

async function setup() {
  const temp = await mkdtemp(join(tmpdir(), "collie-preview-"));
  let stop = async () => {};
  const close = async () => {
    try { await stop(); }
    finally { await rm(temp, { recursive: true }); }
  };
  try { return { ...await startHub(temp, (fn) => { stop = fn; }), close }; }
  catch (err) { await close(); throw err; }
}

async function startHub(temp, onStop) {
  const prototype = join(temp, "prototype"), assets = join(prototype, "assets");
  await mkdir(assets, { recursive: true });
  const files = {
    "review.md": "# Reader history\n\n[Open report](report.html)",
    "report.html": fixture,
    "style.css": `@import "./assets/theme.css"; h1 { color: rgb(1, 67, 120); }`,
    "app.js": `document.querySelector("#action").onclick = () => document.querySelector("#classic").textContent = "classic clicked";`,
    "mod.mjs": `import { message } from "./assets/dep.mjs"; const data = await (await fetch("./assets/data.json")).json(); await document.fonts.load("16px Report"); document.querySelector("#module").textContent = message + data.text;`,
    "assets/dep.mjs": `export const message = "module: ";`,
    "assets/data.json": '{"text":"loaded JSON"}',
    "assets/theme.css": `@font-face { font-family: Report; src: url("./report.woff2"); } h1 { font-family: Report; }`,
    "assets/icon.svg": `<svg xmlns="http://www.w3.org/2000/svg" width="32" height="32"><rect width="32" height="32" fill="blue"/></svg>`,
  };
  await Promise.all(Object.entries(files).map(([name, content]) => writeFile(join(prototype, name), content)));
  await copyFile(new URL("../../web/vendor/katex/fonts/KaTeX_Main-Regular.woff2", import.meta.url), join(assets, "report.woff2"));
  await writeFile(join(temp, "secret.txt"), "outside the preview");
  await symlink("../secret.txt", join(prototype, "escape.txt"));

  const binary = join(temp, "collie"), data = join(temp, "data");
  await promisify(execFile)("go", ["build", "-o", binary, "."], { cwd: new URL("../../", import.meta.url) });
  const token = randomBytes(24).toString("hex");
  const host = process.env.COLLIE_TEST_PREVIEW_HOST || "127.0.0.1";
  const childEnv = Object.fromEntries(Object.entries(process.env).filter(([k]) =>
    !k.startsWith("DUOMU_") && !k.startsWith("COLLIE_") && !k.startsWith("HERDR_") &&
    !k.startsWith("APNS_") && !k.startsWith("CLAUDE_CODE_") && !k.startsWith("ANTIGRAVITY_") &&
    !["ZDOTDIR", "CODEX_HOME", "CLAUDE_CONFIG_DIR", "CLAUDECODE", "LARK_PROFILE",
      "ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN", "OPENAI_BASE_URL", "OPENAI_API_KEY",
      "GH_TOKEN", "GITHUB_TOKEN", "XPC_SERVICE_NAME"].includes(k)
  ));
  const child = spawn(binary, ["--addr", host + ":0", "--socket", join(temp, "missing.sock"), "--token", token], {
    env: { ...childEnv, DUOMU_HOME: data, COLLIE_HOME: data, DUOMU_NO_AUTO_HERDR: "1", COLLIE_NO_AUTO_HERDR: "1" },
    stdio: ["ignore", "ignore", "pipe"],
  });
  const exited = once(child, "exit");
  let stderr = "";
  child.stderr.setEncoding("utf8").on("data", text => { stderr = (stderr + text).slice(-3000); });
  onStop(async () => {
    child.kill("SIGTERM");
    await exited;
  });
  let port;
  for (let attempt = 0; attempt < 100 && !port; attempt++) {
    if (child.exitCode !== null) throw new Error("Duomu exited: " + stderr);
    try { port = (await readFile(join(data, "addr"), "utf8")).trim().split(":").pop(); }
    catch (err) { if (err.code !== "ENOENT") throw err; }
    if (!port) await wait(50);
  }
  assert.ok(port, "Duomu bound a local port");
  return { origin: "http://" + host + ":" + port, report: join(prototype, "report.html"), token };
}

function watchPreview(page) {
  const errors = [];
  page.on("console", message => {
    const url = message.location().url;
    if (message.type() === "error" && (url.startsWith("about:srcdoc") || url.includes("/preview/"))) {
      errors.push(message.text());
    }
  });
  page.on("pageerror", err => errors.push(err.message));
  page.on("requestfailed", req => {
    if (req.url().includes("/preview/")) errors.push(req.failure().errorText);
  });
  page.on("response", res => {
    if (res.url().includes("/preview/") && res.status() >= 400) errors.push(String(res.status()));
  });
  return errors;
}

async function assertPrototype(frame) {
  await frame.locator("#module").filter({ hasText: "module: loaded JSON" }).waitFor();
  assert.equal(await frame.locator("h1").getAttribute("data-boot"), "true");
  await frame.locator("#action").click();
  assert.equal(await frame.locator("#classic").textContent(), "classic clicked");
  assert.equal(await frame.locator("h1").evaluate(el => getComputedStyle(el).color), "rgb(1, 67, 120)");
  await frame.locator("#icon").evaluate(img => img.decode());
  assert.equal(await frame.locator("#icon").evaluate(img => img.naturalWidth), 32);
  const fontLoaded = await frame.locator("h1").evaluate(el =>
    [...el.ownerDocument.fonts].some(face => face.family === "Report" && face.status === "loaded"));
  assert.equal(fontLoaded, true);
}

async function assertIsolation(page, frame) {
  await frame.locator("#probe").click();
  const result = frame.locator("#result").filter({ hasText: "symlink" });
  await result.waitFor();
  assert.deepEqual(JSON.parse(await result.textContent()), {
    origin: "null", cookie: true, parent: true, storage: true, api: "TypeError",
    escaped: "TypeError", external: "TypeError", other: "TypeError", symlink: 404,
  });
  const navBlocked = page.waitForEvent("console", { predicate: msg => msg.text().includes("frame-src") });
  await frame.locator("#leave").click();
  await navBlocked;
}

const sandboxed = "iframe[sandbox='allow-scripts']";
const reportFrame = (reader) => reader.frameLocator(sandboxed);
const horizontalWheelClaimed = (locator, deltaX) => locator.evaluate((el, dx) =>
  !el.dispatchEvent(new WheelEvent("wheel", { deltaX: dx, bubbles: true, cancelable: true })), deltaX);

export const htmlMultifileSuite = (mobile) => describe(`the live Duomu HTML reader loads a scoped multi-file prototype (${mobile ? "phone" : "desktop"})`, { skip: !endpoint }, () => {
  let hub, browser;
  before(async () => {
    hub = await setup();
    const { chromium } = createRequire(import.meta.url)(process.env.COLLIE_TEST_PLAYWRIGHT || "playwright");
    browser = await chromium.connectOverCDP(endpoint, { noDefaults: true });
    const context = await signedIn();
    const review = join(hub.report, "..", "review.md");
    assert.equal((await api(context, "/api/super/say", { text: hub.report + "\n" + review })).status(), 200);
    hub.review = review;
    await context.close();
  });
  after(async () => {
    try { await browser?.close(); }
    finally { await hub?.close(); }
  });

  const api = (context, route, data) => context.request.post(hub.origin + route, { data, headers: { Origin: hub.origin } });
  async function signedIn() {
    const context = await browser.newContext({
      viewport: mobile ? { width: 390, height: 844 } : { width: 1360, height: 870 },
      isMobile: mobile, hasTouch: mobile, reducedMotion: "reduce", locale: "zh-CN",
    });
    assert.equal((await api(context, "/api/login", { token: hub.token })).status(), 200);
    return context;
  }
  // The chat with links to both files, in a session of its own.
  async function openChat(t) {
    const context = await signedIn();
    t.after(() => context.close());
    const outside = [];
    await context.route("https://outside.invalid/**", (route) => {
      outside.push("external");
      return route.abort();
    });
    const page = await context.newPage();
    const errors = watchPreview(page);
    await page.addInitScript(() => {
      addEventListener("message", ({ data }) => {
        if (data?.type === "collie-file-swipe-state") {
          document.documentElement.dataset.swipes = data.back + ":" + data.forward;
        }
      });
    });
    await page.goto(hub.origin + "/#/duomu");
    const openFile = (path) => page.locator("a.fpath").filter({ hasText: path }).last().click();
    return { context, page, errors, outside, openFile, modal: page.frameLocator(`#fv-body > ${sandboxed}`) };
  }
  const part = (name, run) => test(name, { timeout: 120_000 }, run);

  part("the reader shows the report and quotes from it", async (t) => {
    const { page, errors, openFile, modal } = await openChat(t);
    await openFile(hub.report);
    await assertPrototype(reportFrame(modal));
    const heading = reportFrame(modal).locator("h1");
    await reportFrame(modal).locator('html[data-swipes="false:false"]').waitFor({ state: "attached" });
    assert.equal(await horizontalWheelClaimed(heading, -100), false, "a standalone report has no reader back gesture");
    await heading.evaluate((el) => {
      const range = el.ownerDocument.createRange();
      range.selectNodeContents(el);
      const selection = el.ownerDocument.getSelection();
      selection.removeAllRanges();
      selection.addRange(range);
    });
    const version = createHash("sha256").update(fixture).digest("hex").slice(0, 7);
    const versionLabel = page.locator("#fv-path .fv-ver");
    await versionLabel.waitFor();
    assert.equal(await versionLabel.textContent(), version);
    const selected = page.locator(".q-where");
    await selected.waitFor();
    assert.equal(await selected.textContent(), "第 5 行（按原文匹配）");
    await page.getByRole("button", { name: "引用到输入框" }).click();
    const quote = page.locator("#super-composer .qd-q");
    await quote.waitFor({ state: "attached" });
    assert.equal(await quote.textContent(), "Prototype");
    assert.deepEqual(errors, [], "no modal resource or script errors");

    await page.locator("#file-view [data-fv-close]:visible").first().click();
    await page.locator("#file-view").waitFor({ state: "hidden" });
    assert.equal(await page.locator("#fv-body iframe").count(), 0);
  });

  part("a new tab shows the report and the download is the original file", async (t) => {
    const { context, page, openFile } = await openChat(t);
    await openFile(hub.report);
    const popupPromise = page.waitForEvent("popup");
    await page.getByRole("link", { name: "在浏览器中打开" }).click();
    const popup = await popupPromise, popupErrors = watchPreview(popup);
    await assertPrototype(reportFrame(popup.frameLocator(`#rv-body > ${sandboxed}`)));
    assert.equal(await popup.evaluate(() => window.opener), null);
    assert.deepEqual(popupErrors, [], "no new-tab resource or script errors");
    await popup.close();

    assert.equal(await page.locator("#fv-dl").isVisible(), true);
    const browserDownload = page.waitForEvent("download");
    await page.locator("#fv-dl").click();
    const download = await browserDownload;
    assert.equal(download.suggestedFilename(), "report.html");
    assert.equal(await download.failure(), null);
    const attachment = await context.request.get(hub.origin + "/api/file?" + new URLSearchParams({ path: hub.report, download: "1" }));
    assert.equal(await attachment.text(), fixture);
  });

  part("the report's own address reaches nothing outside its folder", async (t) => {
    const { context, page, outside, openFile } = await openChat(t);
    const another = await api(context, "/api/file/preview", { path: hub.report });
    assert.equal(another.status(), 200);
    const { url: other } = await another.json();
    await openFile(hub.report);
    const cap = await page.locator("#fv-body > iframe").getAttribute("src");
    const direct = await context.newPage();
    const directErrors = watchPreview(direct);
    const securityRequests = [];
    direct.on("request", (request) => {
      const path = new URL(request.url()).pathname;
      if (path === "/api/state" || path === "/preview/secret.txt" || path === other) securityRequests.push(path);
    });
    const response = await direct.goto(cap + "?other=" + encodeURIComponent(other));
    assert.match(response.headers()["content-security-policy"], /^sandbox allow-scripts;/);
    await assertPrototype(reportFrame(direct));
    assert.deepEqual(directErrors, [], "no direct reader resource or script errors");
    await assertIsolation(direct, reportFrame(direct));
    assert.deepEqual(securityRequests, [], "CSP blocks out-of-scope requests before dispatch");
    assert.deepEqual(outside, [], "no external subresource or frame navigation left the reader");
    assert.equal((await context.request.get(hub.origin + "/preview/secret.txt")).status(), 404);
  });

  part("a report opened from another file can go back to it", async (t) => {
    const { page, errors, openFile, modal } = await openChat(t);
    await openFile(hub.review);
    await page.locator("#fv-body").getByRole("link", { name: "Open report" }).click();
    await reportFrame(modal).locator('html[data-swipes="true:false"]').waitFor({ state: "attached" });
    const heading = reportFrame(modal).locator("h1");
    const slider = reportFrame(modal).getByRole("slider");
    assert.equal(await horizontalWheelClaimed(slider, -100), false, "the report slider keeps its own input");
    assert.equal(await horizontalWheelClaimed(heading, -100), true, "the linked report can go back");
    await page.locator("#fv-body").getByText("Reader history").waitFor();
    assert.deepEqual(errors, []);
  });
});
