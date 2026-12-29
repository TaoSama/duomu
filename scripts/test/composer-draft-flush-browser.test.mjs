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

async function mountDemo(context) {
  const demoJs = await readFile(path.join(demoDir, "demo.js"), "utf8");
  const instrumented = demoJs.replace(
    "  const pinnedIds = [entries[1].id];",
    `  entries.push(
    entry("user", "回复串草稿首条问题", { at: ago(0.9), re: { entry: entries[0].id, who: "你", text: entries[0].text } }),
    entry("collie", "收到，正在处理回复串草稿问题。", { at: ago(0.8), re: { entry: entries[0].id, who: "你", text: entries[0].text } }),
  );
  const pinnedIds = [entries[1].id];`,
  );
  assert.notEqual(instrumented, demoJs, "demo.js should expose pinnedIds anchor");
  await context.route(`${ORIGIN}/**`, async (route) => {
    const url = new URL(route.request().url());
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
}

async function openContext(t, { width = 1280, height = 800, mobile = false } = {}) {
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
  await mountDemo(context);
  return context;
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

test("typing then reloading at 0/50/100/300ms preserves drafts across main chat, session pane, and reply thread", async (t) => {
  const context = await openContext(t);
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
      },
      reopenAfterReload: async () => {
        await page.locator("#super-input").waitFor({ state: "visible" });
      },
      input: "#super-input",
    },
    {
      name: "session-pane",
      open: async () => {
        await page.goto(`${ORIGIN}/#/p/${encodeURIComponent("w3:p1")}`, { waitUntil: "domcontentloaded" });
        await page.locator("#input").waitFor({ state: "visible" });
      },
      reopenAfterReload: async () => {
        await page.locator("#input").waitFor({ state: "visible" });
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
      },
      reopenAfterReload: async () => {
        await page.locator("#super-thread [data-run]").first().waitFor({ state: "visible" });
        if (await page.locator("#run-view").isHidden()) {
          await page.locator("#super-thread [data-run]").first().click();
        }
        await page.locator("#run-input").waitFor({ state: "visible" });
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
    // Clear draft cleanly before next target.
    await page.locator(target.input).fill("");
    await page.waitForTimeout(350);
  }
  assert.deepEqual(errors, []);
});

test("mobile visibilitychange background-kill, attachments + paste cards, sent-no-resurrect, logout isolation, and multi-tab merge", async (t) => {
  // 1. Mobile 390x844: visibilitychange hidden + blocked IDB (simulating OS killing backgrounded app).
  {
    const context = await openContext(t, { width: 390, height: 844, mobile: true });
    const page = await context.newPage();
    page.setDefaultTimeout(10000);
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));

    await page.goto(`${ORIGIN}/#/collie`, { waitUntil: "domcontentloaded" });
    await page.locator("#super-input").waitFor({ state: "visible" });
    await page.locator("#super-input").fill("手机切后台被杀草稿");
    // Block IndexedDB transactions right before hiding so only synchronous staging can save it.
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

  // 2. Attachment + edited paste card survive 50ms reload; sent content does not resurrect; logout clears drafts.
  {
    const context = await openContext(t);
    const page = await context.newPage();
    page.setDefaultTimeout(10000);
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));

    await page.goto(`${ORIGIN}/#/collie`, { waitUntil: "domcontentloaded" });
    await page.locator("#super-input").waitFor({ state: "visible" });

    // Attach a file (committed immediately to IDB).
    await page.evaluate(() => {
      const el = document.querySelector("#super-input");
      el.focus();
      const dt = new DataTransfer();
      dt.items.add(new File(["hello"], "design.txt", { type: "text/plain" }));
      el.dispatchEvent(new ClipboardEvent("paste", { clipboardData: dt, bubbles: true, cancelable: true }));
    });
    await page.locator("#super-composer .files .file").waitFor({ state: "visible" });
    await page.waitForTimeout(150);

    // Paste a long card, expand and edit it, type a note, and reload 50ms later.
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

    // Send the message, then immediately reload (0ms) -> must NOT resurrect as draft.
    await page.locator("#super-composer .send").click();
    await page.waitForFunction(() => document.querySelector("#super-input")?.value === "");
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
    // Even if a stale pending entry from the old epoch survived in localStorage, epoch check drops it.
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
    const context = await openContext(t);
    const tab1 = await context.newPage();
    const tab2 = await context.newPage();
    tab1.setDefaultTimeout(10000);
    tab2.setDefaultTimeout(10000);
    const errors = [];
    tab1.on("pageerror", (e) => errors.push(e.message));
    tab2.on("pageerror", (e) => errors.push(e.message));

    await tab1.goto(`${ORIGIN}/#/collie`, { waitUntil: "domcontentloaded" });
    await tab1.locator("#super-input").waitFor({ state: "visible" });
    await tab1.locator("#super-input").fill("共同开头");
    await tab1.waitForTimeout(350);

    await tab2.goto(`${ORIGIN}/#/collie`, { waitUntil: "domcontentloaded" });
    await tab2.locator("#super-input").waitFor({ state: "visible" });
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
