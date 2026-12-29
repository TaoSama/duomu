import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { createRequire } from "node:module";
import path from "node:path";
import { after, before, test } from "node:test";
import { demoDir } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
if (!playwright) throw new Error("Run sh scripts/check.sh --component browser or set COLLIE_TEST_PLAYWRIGHT.");

const ORIGIN = "http://duomu-draft-flush.local";
const MIME = {
  ".html": "text/html; charset=utf-8",
  ".js": "application/javascript; charset=utf-8",
  ".css": "text/css; charset=utf-8",
  ".svg": "image/svg+xml",
  ".png": "image/png",
  ".woff2": "font/woff2",
  ".json": "application/json",
};

let browser;
before(async () => {
  browser = await createRequire(import.meta.url)(playwright).chromium.launch({ headless: true });
});
after(async () => { await browser?.close(); });

function makeServerState({ principal = "acct-default", sessionDelayMs = 0 } = {}) {
  return {
    principal,
    sessionDelayMs,
    sessionStatus: 200,
    uploadMode: "ok", // "ok" | "hang"
    sayMode: "ok", // "ok" | "hang" | "deliver-no-receipt"
    uploadCalls: 0,
    sayCalls: 0,
    deliveredTexts: [],
  };
}

async function mountDemo(context, server = makeServerState()) {
  const demoJs = await readFile(path.join(demoDir, "demo.js"), "utf8");
  let instrumented = demoJs.replace(
    "  const pinnedIds = [entries[1].id];",
    `  entries.push(
    entry("user", "回复串草稿首条问题", { at: ago(0.9), re: { entry: entries[0].id, who: "你", text: entries[0].text } }),
    entry("collie", "收到，正在处理回复串草稿问题。", { at: ago(0.8), re: { entry: entries[0].id, who: "你", text: entries[0].text } }),
  );
  const pinnedIds = [entries[1].id];`,
  );
  assert.notEqual(instrumented, demoJs, "demo.js should expose pinnedIds anchor");

  const sessionAnchor = '    if (p === "/api/session")';
  assert.ok(instrumented.includes(sessionAnchor), "demo.js should expose /api/session anchor");
  instrumented = instrumented.replace(
    sessionAnchor,
    `    if (p === "/api/session") {
      const cfg = await (await realFetch("/__test/session")).json();
      if (cfg.delayMs > 0) await wait(cfg.delayMs);
      if (cfg.status !== 200) return json({ error: "down" }, cfg.status);
      return json({ ok: true, principal: cfg.principal, account: cfg.principal });
    }
${sessionAnchor}`,
  );

  const superAnchor = '    if (p === "/api/super") return json(sup());';
  assert.ok(instrumented.includes(superAnchor), "demo.js should expose /api/super anchor");
  instrumented = instrumented.replace(
    superAnchor,
    `    if (p === "/api/super") {
      const extra = await (await realFetch("/__test/delivered")).json();
      const base = sup();
      if (Array.isArray(extra.texts) && extra.texts.length) {
        const extraEntries = extra.texts.map((text, idx) => ({
          id: "e-delivered-" + (idx + 1),
          role: "user",
          text,
          at: new Date().toISOString(),
        }));
        base.entries = [...base.entries, ...extraEntries];
      }
      return json(base);
    }`,
  );

  const uploadAnchor = '    if (p === "/api/uploads" && method === "POST") {';
  assert.ok(instrumented.includes(uploadAnchor), "demo.js should expose /api/uploads anchor");
  instrumented = instrumented.replace(
    uploadAnchor,
    `    if (p === "/api/uploads" && method === "POST") {
      const ctl = await (await realFetch("/__test/upload", { method: "POST" })).json();
      if (ctl.mode === "hang") return new Promise(() => {});`,
  );

  const sayAnchor = '    if (p === "/api/super/say") {';
  assert.ok(instrumented.includes(sayAnchor), "demo.js should expose /api/super/say anchor");
  instrumented = instrumented.replace(
    sayAnchor,
    `    if (p === "/api/super/say") {
      const text = demoExpandMentions(body.text || "", body.mentions);
      const ctl = await (await realFetch("/__test/say", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ text, client_id: body.client_id || "" }),
      })).json();
      window.__sentSays = window.__sentSays || [];
      window.__sentSays.push({ text, client_id: body.client_id || "", mode: ctl.mode });
      if (ctl.mode === "hang" || ctl.mode === "deliver-no-receipt") return new Promise(() => {});
      return json({ ok: true, entry: duomuSay(text, body.re, body.client_id, !!body.answer), trigger: "t-demo-say", text });
    }
    if (false) {`,
  );

  await context.route(`${ORIGIN}/**`, async (route) => {
    const url = new URL(route.request().url());
    if (url.pathname === "/__test/session") {
      return route.fulfill({
        status: 200,
        contentType: MIME[".json"],
        body: JSON.stringify({ principal: server.principal, delayMs: server.sessionDelayMs, status: server.sessionStatus }),
      });
    }
    if (url.pathname === "/__test/delivered") {
      return route.fulfill({
        status: 200,
        contentType: MIME[".json"],
        body: JSON.stringify({ texts: server.deliveredTexts }),
      });
    }
    if (url.pathname === "/__test/upload") {
      server.uploadCalls++;
      return route.fulfill({
        status: 200,
        contentType: MIME[".json"],
        body: JSON.stringify({ mode: server.uploadMode }),
      });
    }
    if (url.pathname === "/__test/say") {
      server.sayCalls++;
      const payload = route.request().postDataJSON?.() || {};
      if (server.sayMode === "deliver-no-receipt" || server.sayMode === "ok") {
        server.deliveredTexts.push(payload.text || "");
      }
      return route.fulfill({
        status: 200,
        contentType: MIME[".json"],
        body: JSON.stringify({ mode: server.sayMode }),
      });
    }
    const rel = url.pathname === "/" ? "index.html" : url.pathname.slice(1);
    if (rel === "demo.js") return route.fulfill({ status: 200, contentType: MIME[".js"], body: instrumented });
    const full = path.join(demoDir, rel);
    if (!full.startsWith(demoDir)) return route.fulfill({ status: 404 });
    try {
      const body = await readFile(full);
      return route.fulfill({ status: 200, contentType: MIME[path.extname(full)] || "application/octet-stream", body });
    } catch {
      return route.fulfill({ status: 404 });
    }
  });
  return server;
}

async function openContext(t, { width = 1280, height = 800, mobile = false, server = makeServerState() } = {}) {
  const context = await browser.newContext({
    viewport: { width, height },
    isMobile: mobile,
    hasTouch: mobile,
    locale: "zh-CN",
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  t.after(() => context.close());
  await context.addInitScript(() => {
    document.addEventListener("DOMContentLoaded", () => {
      const style = document.createElement("style");
      style.textContent = ".demo-badge { display: none !important; }";
      document.head.appendChild(style);
    });
  });
  await mountDemo(context, server);
  return { context, server };
}

async function dispatchPasteText(page, selector, text) {
  await page.evaluate(({ selector, text }) => {
    const el = document.querySelector(selector);
    el.focus();
    const dt = new DataTransfer();
    dt.setData("text/plain", text);
    el.dispatchEvent(new ClipboardEvent("paste", { clipboardData: dt, bubbles: true, cancelable: true }));
  }, { selector, text });
}

async function attachFile(page, selector, name, content = "hello") {
  await page.evaluate(({ selector, name, content }) => {
    const el = document.querySelector(selector);
    el.focus();
    const dt = new DataTransfer();
    dt.items.add(new File([content], name, { type: "text/plain" }));
    el.dispatchEvent(new ClipboardEvent("paste", { clipboardData: dt, bubbles: true, cancelable: true }));
  }, { selector, name, content });
}

const MAIN = "#super-input", CARDS = "#super-composer .paste-card", FILES = "#super-composer .files .file";
const LONG = Array.from({ length: 12 }, (_, i) => `card line ${i}`).join("\n");
const staged = (page) => page.evaluate(() => Object.keys(localStorage).filter((k) => k.startsWith("duomu.draft-staged.")).length);
const submit = (page) => page.evaluate(() => document.querySelector("#super-composer").requestSubmit());

async function openPage(context, hash = "#/collie", input = MAIN) {
  const page = await context.newPage();
  page.setDefaultTimeout(10000);
  await page.goto(`${ORIGIN}/${hash}`, { waitUntil: "domcontentloaded" });
  await ready(page, input);
  return page;
}
// The account is confirmed once the page has recorded it.
async function ready(page, input = MAIN) {
  await page.locator(input).waitFor({ state: "visible" });
  await page.waitForFunction(() => localStorage.getItem("duomu.draft-account"));
  await page.waitForTimeout(150);
}
async function reload(page, input = MAIN) {
  await page.reload({ waitUntil: "domcontentloaded" });
  await ready(page, input);
}
// The snapshot is what lets a page open without an answer about the account.
const saveSnapshot = (page) => page.waitForFunction(() => localStorage.getItem("duomu.snap"));
const shows = (page, text, input = MAIN) => page.waitForFunction(([input, text]) => document.querySelector(input).value === text, [input, text])
  .catch(async () => assert.equal(await page.locator(input).inputValue(), text));

for (const [name, hash, input] of [["main chat", "#/collie", MAIN], ["session", `#/p/${encodeURIComponent("w3:p1")}`, "#input"]]) {
  test(`${name}: text typed just before a reload or a close is kept once`, async (t) => {
    const { context } = await openContext(t);
    let page = await openPage(context, hash, input), text = "draft";
    for (const ms of [0, 100, 250, 260]) {
      text += ` ${ms}`;
      await page.locator(input).fill(text);
      await page.waitForTimeout(ms);
      await reload(page, input);
      await shows(page, text, input);
    }
    await page.locator(input).fill("closed at once");
    const next = await context.newPage();
    await page.close({ runBeforeUnload: true });
    page = next;
    page.setDefaultTimeout(10000);
    await page.goto(`${ORIGIN}/${hash}`, { waitUntil: "domcontentloaded" });
    await ready(page, input);
    await shows(page, "closed at once", input);
    assert.equal(await staged(page), 0);
  });
}

test("text of a hidden page that another tab took over is not added twice", async (t) => {
  const { context } = await openContext(t);
  const hidden = await openPage(context);
  await hidden.evaluate(() => {
    const later = window.setTimeout;
    window.setTimeout = (run, ms, ...args) => later(run, ms === 250 ? 2500 : ms, ...args);
  });
  await hidden.locator(MAIN).fill("first");
  await hidden.evaluate(() => {
    Object.defineProperty(document, "hidden", { configurable: true, get: () => true });
    document.dispatchEvent(new Event("visibilitychange"));
  });
  const other = await openPage(context);
  await shows(other, "first");
  await other.locator(MAIN).fill("first and more");
  await other.waitForTimeout(2800);
  await reload(other);
  await shows(other, "first and more");
});

test("what is typed before the hub confirms the account comes back with that account only", async (t) => {
  const { context, server } = await openContext(t, { server: makeServerState({ principal: "alice" }) });
  const page = await openPage(context);
  await saveSnapshot(page);
  server.sessionStatus = 503;
  await reload(page);
  await page.locator(MAIN).fill("typed during the outage");
  server.sessionStatus = 200;
  server.principal = "bob";
  await reload(page);
  await shows(page, "");
  assert.equal(await staged(page), 1);
  server.principal = "alice";
  await reload(page);
  await shows(page, "typed during the outage");
  assert.equal(await staged(page), 0);
});

test("one failed session answer at the start does not leave the page unprotected", async (t) => {
  const { context, server } = await openContext(t);
  const page = await openPage(context);
  await saveSnapshot(page);
  await page.locator(MAIN).fill("before");
  server.sessionStatus = 503;
  await reload(page);
  await shows(page, "");
  server.sessionStatus = 200;
  await shows(page, "before"); // same page, no reload
  await page.locator(MAIN).fill("before and after");
  await reload(page);
  await shows(page, "before and after");
});

test("another account neither sees nor keeps what the last one typed on leaving", async (t) => {
  const { context, server } = await openContext(t, { server: makeServerState({ principal: "alice" }) });
  const page = await openPage(context);
  await page.locator(MAIN).fill("alice only");
  server.principal = "bob";
  await reload(page);
  await shows(page, "");
  assert.equal(await page.evaluate(() => Object.values(localStorage).some((v) => v.includes("alice only"))), false);
});

test("a message with a card or a file survives a reload until it is out, and so does the next one", async (t) => {
  for (const [mode, card] of [["uploadMode", true], ["uploadMode", false], ["sayMode", true], ["sayMode", false]]) {
    const { context, server } = await openContext(t);
    server[mode] = "hang";
    const page = await openPage(context);
    if (card) await dispatchPasteText(page, MAIN, LONG);
    await attachFile(page, MAIN, "a.txt");
    await page.locator(MAIN).fill("first");
    await page.waitForTimeout(500);
    await submit(page);
    await page.waitForTimeout(200);
    await page.locator(MAIN).fill("second");
    await page.waitForTimeout(card ? 0 : 500);
    await reload(page);
    await shows(page, "first\n\nsecond");
    assert.equal(await page.locator(CARDS).count(), card ? 1 : 0, mode);
    assert.equal(await page.locator(FILES).count(), 1, mode);
  }
});

test("a delivered message does not come back as a draft, and what was typed meanwhile stays", async (t) => {
  const { context, server } = await openContext(t);
  const page = await openPage(context);
  await dispatchPasteText(page, MAIN, LONG);
  await attachFile(page, MAIN, "a.txt");
  await page.locator(MAIN).fill("sent");
  await page.waitForTimeout(500);
  await submit(page);
  await page.locator(MAIN).fill("next");
  await page.waitForTimeout(600);
  assert.equal(server.sayCalls, 1);
  await reload(page);
  await shows(page, "next");
  assert.equal(await page.locator(CARDS).count() + await page.locator(FILES).count(), 0);
});

test("a second message sent meanwhile does not drop the draft of one still uploading", async (t) => {
  const { context, server } = await openContext(t);
  server.uploadMode = "hang";
  const page = await openPage(context);
  await attachFile(page, MAIN, "a.txt");
  await page.locator(MAIN).fill("first");
  await page.waitForTimeout(500);
  await submit(page);
  await page.locator(MAIN).fill("second");
  await submit(page);
  await page.waitForTimeout(500);
  await reload(page);
  await shows(page, "first");
  assert.equal(await page.locator(FILES).count(), 1);
});

test("an edit undone after the page was hidden does not come back", async (t) => {
  const { context } = await openContext(t);
  const page = await openPage(context);
  await page.locator(MAIN).fill("kept");
  await page.waitForTimeout(500);
  await page.locator(MAIN).fill("kept, then not");
  await page.evaluate(() => {
    Object.defineProperty(document, "hidden", { configurable: true, get: () => true });
    document.dispatchEvent(new Event("visibilitychange"));
  });
  assert.equal(await staged(page), 1);
  await page.locator(MAIN).fill("kept");
  await page.waitForTimeout(500);
  assert.equal(await staged(page), 0);
  await reload(page);
  await shows(page, "kept");
});

test("signing in again on the same page after another tab signed out restores staged text", async (t) => {
  const { context, server } = await openContext(t, { server: makeServerState({ principal: "alice" }) });
  const page = await openPage(context);
  server.principal = "bob";
  await page.evaluate(() => {
    localStorage.setItem("duomu.draft-staged.gone.x", JSON.stringify({ key: JSON.stringify(["super-composer", "", "macbook"]), account: "bob", sure: true, at: Date.now(), text: "staged", pastes: [], from: "", seen: [""] }));
    new BroadcastChannel("duomu-drafts").postMessage({ key: null });
  });
  await page.locator("#login").waitFor({ state: "visible" });
  await page.locator("#login-token").fill("demo-token");
  await page.evaluate(() => document.querySelector("#login-form").requestSubmit());
  await page.waitForFunction(() => localStorage.getItem("duomu.draft-account") === JSON.stringify("bob"));
  await page.locator(MAIN).waitFor({ state: "visible" });
  await shows(page, "staged");
});
