import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { createRequire } from "node:module";
import path from "node:path";
import { after, before, test } from "node:test";
import { demoDir } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
if (!playwright) throw new Error("Run sh scripts/check.sh --component browser or set COLLIE_TEST_PLAYWRIGHT.");

const ORIGIN = "http://collie-draft-flush.local";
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

  const sessionAnchor = '    if (p === "/api/session") return json({ ok: true });';
  assert.ok(instrumented.includes(sessionAnchor), "demo.js should expose /api/session anchor");
  instrumented = instrumented.replace(
    sessionAnchor,
    `    if (p === "/api/session") {
      const cfg = await (await realFetch("/__test/session")).json();
      if (cfg.delayMs > 0) await wait(cfg.delayMs);
      return json({ ok: true, principal: cfg.principal });
    }`,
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
        body: JSON.stringify({ principal: server.principal, delayMs: server.sessionDelayMs }),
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

async function waitForAuthReady(page) {
  await page.waitForFunction(() => document.querySelector("#app") && !document.querySelector("#app").hidden, null, { timeout: 5000 });
  await page.waitForTimeout(100);
}

test("typing then reloading at 0/50/100/300ms preserves drafts across main chat, session pane, and reply thread", async (t) => {
  const { context } = await openContext(t);
  const page = await context.newPage();
  page.setDefaultTimeout(10000);
  const errors = [];
  page.on("pageerror", (e) => errors.push(e.message));

  const delays = [0, 50, 100, 300];
  const targets = [
    {
      name: "main-chat",
      open: async () => {
        await page.goto(`${ORIGIN}/#/collie`, { waitUntil: "domcontentloaded" });
        await page.locator("#super-input").waitFor({ state: "visible" });
        await waitForAuthReady(page);
      },
      reopenAfterReload: async () => {
        await page.locator("#super-input").waitFor({ state: "visible" });
        await waitForAuthReady(page);
      },
      input: "#super-input",
    },
    {
      name: "session-pane",
      open: async () => {
        await page.goto(`${ORIGIN}/#/p/${encodeURIComponent("w3:p1")}`, { waitUntil: "domcontentloaded" });
        await page.locator("#input").waitFor({ state: "visible" });
        await waitForAuthReady(page);
      },
      reopenAfterReload: async () => {
        await page.locator("#input").waitFor({ state: "visible" });
        await waitForAuthReady(page);
      },
      input: "#input",
    },
    {
      name: "reply-thread",
      open: async () => {
        await page.goto(`${ORIGIN}/#/collie`, { waitUntil: "domcontentloaded" });
        await page.locator("#super-thread [data-run]").first().waitFor({ state: "visible" });
        await page.locator("#super-thread [data-run]").first().click();
        await page.locator("#run-input").waitFor({ state: "visible" });
        await waitForAuthReady(page);
      },
      reopenAfterReload: async () => {
        await page.locator("#super-thread [data-run]").first().waitFor({ state: "visible" });
        if (await page.locator("#run-view").isHidden()) {
          await page.locator("#super-thread [data-run]").first().click();
        }
        await page.locator("#run-input").waitFor({ state: "visible" });
        await waitForAuthReady(page);
      },
      input: "#run-input",
    },
  ];

  for (const target of targets) {
    await target.open();
    for (const ms of delays) {
      const value = `${target.name}-draft-${ms}ms-内容`;
      await page.locator(target.input).fill(value);
      if (ms > 0) await page.waitForTimeout(ms);
      await page.reload({ waitUntil: "domcontentloaded" });
      await target.reopenAfterReload();
      await page.waitForFunction(
        ({ sel, want }) => document.querySelector(sel)?.value === want,
        { sel: target.input, want: value },
        { timeout: 5000 },
      ).catch(async () => {
        const got = await page.locator(target.input).inputValue();
        assert.equal(got, value, `${target.name} lost draft after ${ms}ms reload`);
      });
    }
    await page.locator(target.input).fill("");
    await page.waitForTimeout(350);
  }
  assert.deepEqual(errors, []);
});

test("mobile visibilitychange background-kill, attachments + paste cards, confirmed send clear, logout isolation, and multi-tab merge", async (t) => {
  // 1. Mobile 390x844: visibilitychange hidden + blocked IDB (simulating OS killing backgrounded app).
  {
    const { context } = await openContext(t, { width: 390, height: 844, mobile: true });
    const page = await context.newPage();
    page.setDefaultTimeout(10000);
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));

    await page.goto(`${ORIGIN}/#/collie`, { waitUntil: "domcontentloaded" });
    await page.locator("#super-input").waitFor({ state: "visible" });
    await waitForAuthReady(page);
    await page.locator("#super-input").fill("手机切后台被杀草稿");
    await page.evaluate(() => {
      IDBDatabase.prototype.transaction = function () { throw new Error("suspended"); };
      Object.defineProperty(document, "hidden", { configurable: true, get: () => true });
      document.dispatchEvent(new Event("visibilitychange"));
    });
    const stagedCount = await page.evaluate(() => Object.keys(localStorage).filter((k) => k.startsWith("duomu.draft-pending.")).length);
    assert.equal(stagedCount, 1, "visibilitychange(hidden) must synchronously stage draft");

    await page.reload({ waitUntil: "domcontentloaded" });
    await page.locator("#super-input").waitFor({ state: "visible" });
    await page.waitForFunction(() => document.querySelector("#super-input")?.value === "手机切后台被杀草稿", null, { timeout: 5000 });
    assert.deepEqual(errors, []);
  }

  // 2. Attachment + edited paste card survive 50ms reload; confirmed send clears cleanly; logout clears drafts.
  {
    const { context, server } = await openContext(t);
    const page = await context.newPage();
    page.setDefaultTimeout(10000);
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));

    await page.goto(`${ORIGIN}/#/collie`, { waitUntil: "domcontentloaded" });
    await page.locator("#super-input").waitFor({ state: "visible" });
    await waitForAuthReady(page);

    await attachFile(page, "#super-input", "design.txt", "hello");
    await page.locator("#super-composer .files .file").waitFor({ state: "visible" });
    await page.waitForTimeout(150);

    const longPaste = Array.from({ length: 12 }, (_, i) => `paste-line-${i + 1}`).join("\n");
    await dispatchPasteText(page, "#super-input", longPaste);
    await page.locator("#super-composer .paste-toggle").first().click();
    const editedPaste = longPaste + "\npaste-line-13-edited";
    await page.locator("#super-composer .paste-editor").fill(editedPaste);
    await page.locator("#super-input").fill("带附件和卡片的草稿");
    await page.waitForTimeout(50);

    await page.reload({ waitUntil: "domcontentloaded" });
    await page.locator("#super-input").waitFor({ state: "visible" });
    await page.waitForFunction(() => document.querySelectorAll("#super-composer .paste-card").length === 1);
    await page.waitForSelector("#super-composer .files .file", { state: "visible" });
    assert.equal(await page.locator("#super-input").inputValue(), "带附件和卡片的草稿");
    assert.match(await page.locator("#super-composer .files").textContent(), /design\.txt/);
    await page.locator("#super-composer .paste-toggle").first().click();
    assert.equal(await page.locator("#super-composer .paste-editor").inputValue(), editedPaste);

    // Send and wait for server ack + IDB clear -> reload must NOT resurrect as draft.
    await page.locator("#super-composer .send").click();
    await page.waitForFunction(() => (window.__sentSays || []).length >= 1);
    await page.waitForFunction(async () => {
      const idx = await window.duomuShareStorage.draftIndex();
      return !idx.some((item) => JSON.parse(item.key)[0] === "super-composer");
    }, null, { timeout: 5000 });
    assert.equal(server.sayCalls, 1);

    await page.reload({ waitUntil: "domcontentloaded" });
    await page.locator("#super-input").waitFor({ state: "visible" });
    await page.waitForTimeout(200);
    assert.equal(await page.locator("#super-input").inputValue(), "");
    assert.equal(await page.locator("#super-composer .paste-card").count(), 0);
    assert.equal(await page.locator("#super-composer .files .file").count(), 0);

    // Type again, then simulate logout epoch bump + clear -> next load must NOT see old draft.
    await page.locator("#super-input").fill("上一个人的草稿");
    await page.waitForTimeout(50);
    await page.evaluate(async () => {
      window.dispatchEvent(new Event("pagehide"));
      await window.duomuShareStorage.clear();
    });
    const hadStale = await page.evaluate(() => Object.keys(localStorage).some((k) => k.startsWith("duomu.draft-pending.")));
    assert.equal(hadStale, true);
    await page.reload({ waitUntil: "domcontentloaded" });
    await page.locator("#super-input").waitFor({ state: "visible" });
    await page.waitForTimeout(200);
    assert.equal(await page.locator("#super-input").inputValue(), "");
    assert.equal(await page.evaluate(() => Object.keys(localStorage).some((k) => k.startsWith("duomu.draft-pending."))), false);

    assert.deepEqual(errors, []);
  }

  // 3. Multi-tab: two tabs edit the same conversation and reload quickly without overwriting each other.
  {
    const { context } = await openContext(t);
    const tab1 = await context.newPage();
    const tab2 = await context.newPage();
    tab1.setDefaultTimeout(10000);
    tab2.setDefaultTimeout(10000);
    const errors = [];
    tab1.on("pageerror", (e) => errors.push(e.message));
    tab2.on("pageerror", (e) => errors.push(e.message));

    await tab1.goto(`${ORIGIN}/#/collie`, { waitUntil: "domcontentloaded" });
    await tab1.locator("#super-input").waitFor({ state: "visible" });
    await waitForAuthReady(tab1);
    await tab1.locator("#super-input").fill("共同开头");
    await tab1.waitForTimeout(350);

    await tab2.goto(`${ORIGIN}/#/collie`, { waitUntil: "domcontentloaded" });
    await tab2.locator("#super-input").waitFor({ state: "visible" });
    await waitForAuthReady(tab2);
    await tab2.waitForFunction(() => document.querySelector("#super-input")?.value === "共同开头");

    await tab1.locator("#super-input").fill("共同开头\n\n标签一补充");
    await tab2.locator("#super-input").fill("共同开头\n\n标签二补充");
    await Promise.all([tab1.close(), tab2.close()]);

    const tab3 = await context.newPage();
    tab3.setDefaultTimeout(10000);
    tab3.on("pageerror", (e) => errors.push(e.message));
    await tab3.goto(`${ORIGIN}/#/collie`, { waitUntil: "domcontentloaded" });
    await tab3.locator("#super-input").waitFor({ state: "visible" });
    await tab3.waitForFunction(() => {
      const v = document.querySelector("#super-input")?.value || "";
      return v.includes("标签一补充") && v.includes("标签二补充");
    }, null, { timeout: 5000 });
    assert.deepEqual(errors, []);
  }
});

test("mid-send paste card refresh (uploading, stuck request, delivered without receipt) preserves draft and never duplicates sends", async (t) => {
  const longPaste = Array.from({ length: 12 }, (_, i) => `mid-send-paste-line-${i + 1}`).join("\n");

  async function seedPasteDraft(page, note, fileName) {
    await attachFile(page, "#super-input", fileName, "attachment-body");
    await page.locator("#super-composer .files .file").waitFor({ state: "visible" });
    await dispatchPasteText(page, "#super-input", longPaste);
    await page.locator("#super-composer .paste-card").waitFor({ state: "visible" });
    await page.locator("#super-input").fill(note);
    await page.waitForTimeout(350);
  }

  async function assertDraftPreserved(page, note, fileName) {
    await page.locator("#super-input").waitFor({ state: "visible" });
    await page.waitForFunction(() => document.querySelectorAll("#super-composer .paste-card").length === 1, null, { timeout: 5000 });
    await page.waitForSelector("#super-composer .files .file", { state: "visible", timeout: 5000 });
    assert.equal(await page.locator("#super-input").inputValue(), note);
    assert.match(await page.locator("#super-composer .files").textContent(), new RegExp(fileName.replace(".", "\\.")));
    await page.locator("#super-composer .paste-toggle").first().click();
    assert.equal(await page.locator("#super-composer .paste-editor").inputValue(), longPaste);
  }

  // Case A: Refresh while attachment is still uploading (before /api/super/say is sent).
  {
    const server = makeServerState({ principal: "acct-p0-a" });
    const { context } = await openContext(t, { server });
    const page = await context.newPage();
    page.setDefaultTimeout(10000);
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));

    await page.goto(`${ORIGIN}/#/collie`, { waitUntil: "domcontentloaded" });
    await page.locator("#super-input").waitFor({ state: "visible" });
    await waitForAuthReady(page);
    // Hold uploads open BEFORE attaching the file so the send stays blocked in upload.
    server.uploadMode = "hang";
    await seedPasteDraft(page, "上传途中刷新保留草稿", "upload-mid.txt");

    await page.locator("#super-composer .send").click();
    await page.waitForFunction(() => document.querySelector("#super-input")?.value === "");
    await page.waitForTimeout(120);
    assert.equal(server.uploadCalls >= 1, true, "upload request should be in flight");
    assert.equal(server.sayCalls, 0, "/api/super/say must not fire while upload hangs");

    // Simulate background kill + reload mid-upload.
    await page.evaluate(() => {
      Object.defineProperty(document, "hidden", { configurable: true, get: () => true });
      document.dispatchEvent(new Event("visibilitychange"));
    });
    assert.equal(
      await page.evaluate(() => Object.keys(localStorage).filter((k) => k.startsWith("duomu.draft-pending.")).length),
      0,
      "mid-upload leave must NOT stage a deletion patch",
    );

    server.uploadMode = "ok";
    await page.reload({ waitUntil: "domcontentloaded" });
    await assertDraftPreserved(page, "上传途中刷新保留草稿", "upload-mid.txt");
    await page.waitForTimeout(150);
    assert.equal(server.sayCalls, 0, "reload must not send or duplicate /api/super/say");
    assert.deepEqual(errors, []);
  }

  // Case B: Refresh while /api/super/say is stuck (never delivered to server).
  {
    const server = makeServerState({ principal: "acct-p0-b" });
    const { context } = await openContext(t, { server });
    const page = await context.newPage();
    page.setDefaultTimeout(10000);
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));

    await page.goto(`${ORIGIN}/#/collie`, { waitUntil: "domcontentloaded" });
    await page.locator("#super-input").waitFor({ state: "visible" });
    await waitForAuthReady(page);
    await seedPasteDraft(page, "请求卡住未送达保留草稿", "stuck-mid.txt");

    server.sayMode = "hang";
    await page.locator("#super-composer .send").click();
    await page.waitForFunction(() => (window.__sentSays || []).length === 1);
    assert.equal(server.sayCalls, 1);
    assert.equal(server.deliveredTexts.length, 0);

    await page.reload({ waitUntil: "domcontentloaded" });
    await assertDraftPreserved(page, "请求卡住未送达保留草稿", "stuck-mid.txt");
    await page.waitForTimeout(150);
    assert.equal(server.sayCalls, 1, "reload must not duplicate a stuck send");
    assert.equal(server.deliveredTexts.length, 0);
    assert.deepEqual(errors, []);
  }

  // Case C: Request delivered to server, but client reloads before receiving ack/receipt.
  {
    const server = makeServerState({ principal: "acct-p0-c" });
    const { context } = await openContext(t, { server });
    const page = await context.newPage();
    page.setDefaultTimeout(10000);
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));

    await page.goto(`${ORIGIN}/#/collie`, { waitUntil: "domcontentloaded" });
    await page.locator("#super-input").waitFor({ state: "visible" });
    await waitForAuthReady(page);
    await seedPasteDraft(page, "已送达但无回执刷新测试", "delivered-no-ack.txt");

    server.sayMode = "deliver-no-receipt";
    await page.locator("#super-composer .send").click();
    await page.waitForFunction(() => (window.__sentSays || []).length === 1);
    assert.equal(server.sayCalls, 1);
    assert.equal(server.deliveredTexts.length, 1);

    await page.reload({ waitUntil: "domcontentloaded" });
    // Delivered message appears in thread once and is NOT re-sent automatically.
    await page.waitForFunction(
      () => (document.querySelector("#super-thread")?.textContent || "").includes("已送达但无回执刷新测试"),
      null,
      { timeout: 5000 },
    );
    // Unconfirmed client side did not stage a deletion patch, so existing IDB draft remains intact.
    await assertDraftPreserved(page, "已送达但无回执刷新测试", "delivered-no-ack.txt");
    await page.waitForTimeout(150);
    assert.equal(server.sayCalls, 1, "reload must not duplicate an already-delivered message");
    assert.equal(server.deliveredTexts.length, 1);
    assert.deepEqual(errors, []);
  }
});

test("switching accounts without clicking logout never leaks A's unstaged/staged draft to B, and returning to A follows existing rules", async (t) => {
  const server = makeServerState({ principal: "acct-alice", sessionDelayMs: 0 });
  const { context } = await openContext(t, { server });
  const page = await context.newPage();
  page.setDefaultTimeout(10000);
  const errors = [];
  page.on("pageerror", (e) => errors.push(e.message));

  // 1. Account A logs in, types an unpersisted draft (<250ms), and leaves page (triggers synchronous staging with principal=acct-alice).
  await page.goto(`${ORIGIN}/#/collie`, { waitUntil: "domcontentloaded" });
  await page.locator("#super-input").waitFor({ state: "visible" });
  await waitForAuthReady(page);

  await page.locator("#super-input").fill("账号A未落盘机密内容");
  await page.evaluate(() => {
    // Prevent IDB commit so only localStorage staging holds A's unsaved draft.
    IDBDatabase.prototype.transaction = function () { throw new Error("suspended"); };
    window.dispatchEvent(new Event("pagehide"));
  });
  const stagedByA = await page.evaluate(() => {
    const keys = Object.keys(localStorage).filter((k) => k.startsWith("duomu.draft-pending."));
    return keys.map((k) => JSON.parse(localStorage.getItem(k)));
  });
  assert.equal(stagedByA.length, 1);
  assert.equal(stagedByA[0].principal, "acct-alice");

  // 2. Switch to account B WITHOUT clicking logout; delay /api/session to prove B never sees A's draft even during startup.
  server.principal = "acct-bob";
  server.sessionDelayMs = 150;
  await page.reload({ waitUntil: "domcontentloaded" });
  await page.waitForTimeout(60);
  const duringAuthValue = await page.evaluate(() => document.querySelector("#super-input")?.value || "");
  assert.equal(duringAuthValue, "", "account B must not see A's staged draft before /api/session resolves");

  await page.locator("#super-input").waitFor({ state: "visible" });
  await page.waitForTimeout(250);
  assert.equal(await page.locator("#super-input").inputValue(), "", "account B must never see A's unstaged draft");
  const remainingAfterB = await page.evaluate(() => Object.keys(localStorage).filter((k) => k.startsWith("duomu.draft-pending.")));
  assert.deepEqual(remainingAfterB, [], "mismatched principal staged draft must be discarded and removed");

  // 3. Switch back to account A (without logout): discarded staged draft must stay gone (existing rules).
  server.principal = "acct-alice";
  server.sessionDelayMs = 0;
  await page.reload({ waitUntil: "domcontentloaded" });
  await page.locator("#super-input").waitFor({ state: "visible" });
  await page.waitForTimeout(250);
  assert.equal(await page.locator("#super-input").inputValue(), "");
  assert.deepEqual(errors, []);
});

test("corrupt staged draft is discarded without blocking good drafts, and consecutive IDB outages do not duplicate text", async (t) => {
  // 1. Corrupt valid-JSON entry (wrong field types) is dropped while later valid entry recovers cleanly.
  {
    const server = makeServerState({ principal: "acct-corrupt" });
    const { context } = await openContext(t, { server });
    const page = await context.newPage();
    page.setDefaultTimeout(10000);
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));

    await page.goto(`${ORIGIN}/#/collie`, { waitUntil: "domcontentloaded" });
    await page.locator("#super-input").waitFor({ state: "visible" });
    await waitForAuthReady(page);

    // Discover the real draft key used by #super-composer in demo (includes router machine).
    await page.locator("#super-input").fill("probe");
    await page.waitForTimeout(350);
    const superKey = await page.evaluate(async () => {
      const idx = await window.duomuShareStorage.draftIndex();
      const found = idx.find((item) => JSON.parse(item.key)[0] === "super-composer");
      return found ? found.key : window.duomuShareStorage.draftKey("super-composer", "", "");
    });
    await page.locator("#super-input").fill("");
    await page.waitForTimeout(350);

    await page.evaluate((key) => {
      localStorage.setItem("duomu.draft-pending.bad:" + key, JSON.stringify({
        key,
        tab: "bad",
        epoch: 0,
        principal: "acct-corrupt",
        at: 1000,
        patches: [{
          patchId: "p-bad",
          before: { text: null, reply: null, quotes: "not-array", pastes: [] },
          next: { text: "broken", reply: null, quotes: [], pastes: [] },
        }],
      }));
      localStorage.setItem("duomu.draft-pending.good:" + key, JSON.stringify({
        key,
        tab: "good",
        epoch: 0,
        principal: "acct-corrupt",
        openedAt: 1500,
        at: 2000,
        patches: [{
          patchId: "p-good",
          before: { text: "", reply: null, quotes: [], pastes: [] },
          next: { text: "坏条目后面的好草稿", reply: null, quotes: [], pastes: [] },
        }],
      }));
    }, superKey);

    await page.reload({ waitUntil: "domcontentloaded" });
    await page.locator("#super-input").waitFor({ state: "visible" });
    await page.waitForFunction(() => document.querySelector("#super-input")?.value === "坏条目后面的好草稿", null, { timeout: 5000 });
    assert.deepEqual(
      await page.evaluate(() => Object.keys(localStorage).filter((k) => k.startsWith("duomu.draft-pending."))),
      [],
    );
    assert.deepEqual(errors, []);
  }

  // 2. Existing IDB draft + two consecutive IDB-unavailable reloads recover cleanly without duplicating/reversing versions.
  {
    const server = makeServerState({ principal: "acct-outage" });
    const { context } = await openContext(t, { server });
    const page = await context.newPage();
    page.setDefaultTimeout(10000);
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));

    await page.goto(`${ORIGIN}/#/collie`, { waitUntil: "domcontentloaded" });
    await page.locator("#super-input").waitFor({ state: "visible" });
    await waitForAuthReady(page);
    await page.locator("#super-input").fill("已有");
    await page.waitForTimeout(350);

    await page.evaluate(async () => {
      const idx = await window.duomuShareStorage.draftIndex();
      const found = idx.find((item) => JSON.parse(item.key)[0] === "super-composer");
      const key = found ? found.key : window.duomuShareStorage.draftKey("super-composer", "", "");
      const now = Date.now();
      localStorage.setItem("duomu.draft-pending.out1:" + key, JSON.stringify({
        key,
        tab: "out1",
        epoch: 0,
        principal: "acct-outage",
        openedAt: now - 3000,
        at: now - 2500,
        patches: [{
          patchId: "p-out-1",
          before: { text: "", reply: null, quotes: [], pastes: [] },
          next: { text: "断库新写", reply: null, quotes: [], pastes: [] },
        }],
      }));
      localStorage.setItem("duomu.draft-pending.out2:" + key, JSON.stringify({
        key,
        tab: "out2",
        epoch: 0,
        principal: "acct-outage",
        openedAt: now - 2000,
        at: now - 1500,
        patches: [{
          patchId: "p-out-2",
          before: { text: "", reply: null, quotes: [], pastes: [] },
          next: { text: "断库新写第二版", reply: null, quotes: [], pastes: [] },
        }],
      }));
    });

    await page.reload({ waitUntil: "domcontentloaded" });
    await page.locator("#super-input").waitFor({ state: "visible" });
    await page.waitForFunction(
      () => document.querySelector("#super-input")?.value === "已有\n\n断库新写第二版",
      null,
      { timeout: 5000 },
    );
    assert.deepEqual(errors, []);
  }
});
