import assert from "node:assert/strict";
import test from "node:test";
import { cdpEndpoint, connectBrowser, installDemoRoute, openDemoPage } from "./activity-log-browser-harness.mjs";

test("device polling leaves wheel scrolling in place while a response is delayed", { skip: !cdpEndpoint }, async () => {
  const browser = await connectBrowser();
  try {
    const { context, page } = await openDemoPage(browser, { hash: "#/auto" });
    try {
      await page.evaluate(() => {
        const requestOriginal = window.fetch;
        window.holdDevices = false;
        window.fetch = async (request, ...args) => {
          if (new URL(request, location.href).pathname !== "/api/devices") return requestOriginal(request, ...args);
          const result = await (await requestOriginal(request, ...args)).json();
          result.devices = Array.from({ length: 24 }, (_, i) => ({
            id: "fixture-" + i, name: "Computer " + i, kind: "machine", online: false,
          }));
          if (window.holdDevices) {
            await new Promise((resolve) => { window.releaseDevices = resolve; });
            result.devices[23].name = "Computer 23 updated";
          }
          return Response.json(result);
        };
        location.hash = "#/devices/machines";
      });
      const scroller = page.locator("#devices-body");
      await scroller.getByText("Computer 23", { exact: true }).waitFor({ state: "attached" });
      await scroller.evaluate((el) => { el.scrollTop = 120; });
      await page.evaluate(() => { window.holdDevices = true; });
      await page.waitForFunction(() => !!window.releaseDevices);
      const box = await scroller.boundingBox();
      await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
      await page.mouse.wheel(0, 410);
      await page.waitForFunction(() => document.querySelector("#devices-body").scrollTop >= 500);
      const position = await scroller.evaluate((el) => el.scrollTop);
      await page.evaluate(() => { window.releaseDevices(); });
      await scroller.getByText("Computer 23 updated", { exact: true }).waitFor({ state: "attached" });
      assert.equal(await scroller.evaluate((el) => el.scrollTop), position);
    } finally { await context.close(); }
  } finally { await browser.close(); }
});

test("knowledge search keeps focus and waits for IME commit", { skip: !cdpEndpoint }, async () => {
  const browser = await connectBrowser();
  try {
    const { context, page } = await openDemoPage(browser, { hash: "#/auto/kb" });
    try {
      const input = page.locator("#kb-search-input");
      await input.focus();
      const original = await input.elementHandle();
      await page.evaluate(() => {
        window.searchQueries = [];
        const fetchOriginal = window.fetch;
        window.fetch = (request, ...args) => {
          const url = new URL(request, location.href);
          if (url.pathname === "/api/kb/search") window.searchQueries.push(url.searchParams.get("q"));
          return fetchOriginal(request, ...args);
        };
      });
      const cdp = await context.newCDPSession(page);
      await cdp.send("Input.imeSetComposition", { text: "zhong", selectionStart: 5, selectionEnd: 5 });
      await page.waitForTimeout(420);
      assert.equal(await original.evaluate((el) => el === document.activeElement), true);
      assert.deepEqual(await page.evaluate(() => window.searchQueries), []);
      await cdp.send("Input.insertText", { text: "中" });
      await page.waitForFunction(() => window.searchQueries.length === 1);
      assert.deepEqual(await page.evaluate(() => window.searchQueries), ["中"]);
      assert.equal(await original.evaluate((el) => el === document.activeElement && el.value === "中"), true);
      await input.fill("");
      await input.pressSequentially("a");
      assert.equal(await original.evaluate((el) => el === document.activeElement && el.value === "a"), true);
    } finally { await context.close(); }
  } finally { await browser.close(); }
});

async function checkInboxPoll(options) {
  const browser = await connectBrowser();
  try {
    const { context, page } = await openDemoPage(browser, { hash: "#/auto", ...options });
    try {
      await page.evaluate(() => {
        window.holdInbox = false;
        const original = window.fetch;
        window.fetch = async (request, ...args) => {
          if (new URL(request, location.href).pathname !== "/api/inbox") return original(request, ...args);
          const reorder = window.holdInbox;
          if (reorder) await new Promise((resolve) => { window.releaseInbox = resolve; });
          const convs = Array.from({ length: 60 }, (_, i) => ({
            id: "fixture-" + i, chat: "chat-" + i, name: "Group " + i, kind: "group", ext: "larkx",
            preview: i === 59 && reorder ? "updated preview" : "Preview",
            unread: i === 59 && reorder ? 3 : 0,
            last_at: new Date(Date.UTC(2024, 0, i === 59 && reorder ? 62 : 61 - i)).toISOString(),
          }));
          if (reorder) convs.unshift(convs.pop());
          return Response.json({ convs });
        };
        location.hash = "#/auto/inbox";
      });
      const list = page.locator("#auto-body .inbox-list");
      const anchor = list.locator('[data-conv="fixture-20"]');
      await anchor.waitFor();
      const originalList = await list.elementHandle();
      const originalRow = await anchor.elementHandle();
      const originalChanged = await list.locator('[data-conv="fixture-59"]').elementHandle();
      await page.evaluate(() => { window.holdInbox = true; });
      await page.waitForFunction(() => !!window.releaseInbox);
      const offset = await originalRow.evaluate(async (el) => {
        const scroller = el.closest(".inbox-list");
        const align = () => { scroller.scrollTop += el.getBoundingClientRect().top - scroller.getBoundingClientRect().top + 8; };
        const settle = () => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
        // Mobile content-visibility resolves estimated heights when rows reach the viewport.
        align();
        await settle();
        align();
        await settle();
        return el.getBoundingClientRect().top - scroller.getBoundingClientRect().top;
      });
      assert.ok(Math.abs(offset) < 14, "fixture must place the reading row at the top of the viewport");
      await page.evaluate(() => { window.releaseInbox(); });
      await list.getByText("updated preview").waitFor({ state: "attached" });
      assert.equal(await originalList.evaluate((el) => el.isConnected), true);
      assert.equal(await originalRow.evaluate((el) => el.isConnected), true);
      assert.equal(await originalChanged.evaluate((el) => el.isConnected), false);
      assert.equal(await list.locator(".inbox-row").first().getAttribute("data-conv"), "fixture-59");
      const nextOffset = await originalRow.evaluate(async (el) => {
        await new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
        return el.getBoundingClientRect().top - el.closest(".inbox-list").getBoundingClientRect().top;
      });
      assert.ok(Math.abs(nextOffset - offset) <= 1, `reading offset moved from ${offset} to ${nextOffset}`);
      await anchor.getByRole("button", { name: "Group 20" }).focus();
      assert.equal(await originalRow.evaluate((el) => el.contains(document.activeElement)), true);
    } finally { await context.close(); }
  } finally { await browser.close(); }
}

test("inbox poll preserves the reading row and scroll on desktop", { skip: !cdpEndpoint }, () => checkInboxPoll({}));
test("inbox poll preserves the reading row and scroll on mobile", { skip: !cdpEndpoint }, () =>
  checkInboxPoll({ width: 390, height: 844, mobile: true }));

test("draft typing coalesces IDB writes and updates unrelated tabs without a read", { skip: !cdpEndpoint }, async () => {
  const browser = await connectBrowser();
  try {
    const { context, page } = await openDemoPage(browser);
    try {
      const other = await context.newPage();
      await other.goto("http://collie-test.local/#/auto/kb");
      await other.locator("#kb-search-input").waitFor();
      const input = page.locator("#super-input");
      await input.waitFor();
      const instrument = () => {
        window.draftOps = [];
        for (const name of ["put", "get", "getAll"]) {
          const original = IDBObjectStore.prototype[name];
          IDBObjectStore.prototype[name] = function (...args) {
            if (this.name.startsWith("draft")) window.draftOps.push([name, this.name, this.transaction.mode]);
            return original.apply(this, args);
          };
        }
        const channel = new BroadcastChannel("duomu-drafts");
        channel.onmessage = ({ data }) => { if (data.key) window.draftOps.push(["notice", data.key]); };
      };
      await page.evaluate(instrument);
      await other.evaluate(instrument);
      const paste = "Draft attachment text\n".repeat(100);
      await input.evaluate((el, text) => {
        const clipboardData = new DataTransfer();
        clipboardData.setData("text/plain", text);
        el.dispatchEvent(new ClipboardEvent("paste", { bubbles: true, cancelable: true, clipboardData }));
      }, paste);
      const seenNotice = () => window.draftOps.some(([op]) => op === "notice");
      await other.waitForFunction(seenNotice);
      await page.evaluate(() => { window.draftOps.length = 0; });
      await other.evaluate(() => { window.draftOps.length = 0; });
      await input.pressSequentially("quick draft");
      await other.waitForFunction(seenNotice);
      const local = await page.evaluate(() => window.draftOps);
      const remote = await other.evaluate(() => window.draftOps);
      assert.equal(local.filter(([op, store]) => op === "put" && store === "draftIndex").length, 1);
      assert.equal(local.filter(([op, store]) => op === "put" && store === "draftParts").length, 0);
      assert.equal(remote.filter(([op]) => op === "notice").length, 1);
      assert.equal(remote.filter(([op, store, mode]) => op === "getAll" && store === "draftIndex" && mode === "readonly").length, 0);
      assert.equal(remote.filter(([op, store]) => op === "get" && store === "draftFiles").length, 0);
      const [, key] = remote.find(([op]) => op === "notice");
      const persisted = await page.evaluate(async (id) => {
        const draft = await window.duomuShareStorage.getDraft(id, await window.duomuShareStorage.epoch());
        return { text: draft.text, paste: draft.pastes[0].text };
      }, key);
      assert.deepEqual(persisted, { text: "quick draft", paste });
      await page.reload();
      await page.waitForFunction(() => document.querySelector("#super-input")?.value === "quick draft");
      assert.equal(await page.locator("#super-composer .paste-card").count(), 1);
    } finally { await context.close(); }
  } finally { await browser.close(); }
});


test("existing IndexedDB drafts keep files and pastes across text-only writes and logout", { skip: !cdpEndpoint }, async () => {
  const browser = await connectBrowser();
  try {
    const context = await browser.newContext({ serviceWorkers: "block" });
    try {
      await installDemoRoute(context);
      await context.route("http://collie-test.local/fixture", (route) => route.fulfill({ contentType: "text/html", body: "<!doctype html>" }));
      const page = await context.newPage();
      await page.goto("http://collie-test.local/fixture");
      const key = '["composer","fixture",""]';
      await page.evaluate((id) => new Promise((resolve, reject) => {
        const open = indexedDB.open("collie-compose", 2);
        open.onupgradeneeded = () => {
          const db = open.result;
          db.createObjectStore("shares").createIndex("expires", "expires");
          db.createObjectStore("composeSession").put("demo", "owner");
          db.createObjectStore("draftIndex").put({ key: id, at: Date.now(), text: true, bytes: 32 }, id);
          db.createObjectStore("draftFiles").put({
            key: id, at: Date.now(), text: "old", reply: null, quotes: [],
            files: [{ id: "file", stamp: "file", file: new File(["contents"], "fixture.txt") }],
            pastes: [{ id: "paste", text: "saved paste" }],
          }, id);
        };
        open.onerror = () => reject(open.error);
        open.onsuccess = () => { open.result.close(); resolve(); };
      }), key);
      await page.goto("http://collie-test.local/#/collie");
      const result = await page.evaluate(async (id) => {
        const storage = window.duomuShareStorage;
        const session = await storage.epoch(), before = await storage.getDraft(id, session);
        await storage.writeDraft(id, session, before, { ...before, text: "updated" }, false);
        const writes = [];
        const put = IDBObjectStore.prototype.put;
        IDBObjectStore.prototype.put = function (value, ...args) {
          if (this.name.startsWith("draft")) writes.push({ store: this.name, heavy: !!(value.files?.length || value.pastes?.length) });
          return put.call(this, value, ...args);
        };
        const migrated = await storage.getDraft(id, session);
        await storage.writeDraft(id, session, migrated, { ...migrated, text: "updated again" }, false);
        const stored = await storage.getDraft(id, session);
        const file = await stored.files[0].file.text();
        await storage.claim("another account");
        const staleWrite = await storage.writeDraft(id, session, before, { ...before, text: "stale" }, false);
        return { writes, text: stored.text, paste: stored.pastes[0].text, file,
          cleared: !staleWrite && !await storage.getDraft(id, session) && !(await storage.draftIndex(session)).length };
      }, key);
      assert.deepEqual(result, {
        writes: [{ store: "draftFiles", heavy: false }, { store: "draftIndex", heavy: false }],
        file: "contents", text: "updated again", paste: "saved paste", cleared: true,
      });
    } finally { await context.close(); }
  } finally { await browser.close(); }
});
