// A reload whose read of the stored draft fails must not send the text without its attachment unnoticed.
import assert from "node:assert/strict";
import { test } from "node:test";
import {
  DELIVERED, FILE, FILE_BODY, FILE_CHIP, LATER, OPEN_MS, SEND, TEXT, box, compose, empty, lossPage, message,
  newContext, pause, playwrightPath, press, received, reload, startMockHub, typeLater, unsent,
} from "./today-capture-harness.mjs";
import { slowDown } from "./column-slide-harness.mjs";

const DEVICES = {
  phone: { viewport: { width: 360, height: 800 }, isMobile: true, hasTouch: true },
  desktop: { viewport: { width: 1440, height: 900 } },
};
const TOAST = "#toasts .toast.attn", ZH = "附件没读出来，再点发送就只发文字", EN = "Files didn't load. Send again for text only";
const MAIN_INPUT = "#super-input", MAIN_FILE = "#super-composer .files .file";
const today = "wb-today-capture", main = "super-composer";

// Reads of one stored draft break off (or never answer) as often as asked, also after a reload.
// "open" breaks off where the drafts are opened for the account instead.
const breakReads = () => {
  const { transaction } = IDBDatabase.prototype;
  IDBDatabase.prototype.transaction = function (names, ...args) {
    const left = Number(sessionStorage.getItem("brokenOpen"));
    if (left && names.includes("shares") && names.includes("draftFiles")) {
      sessionStorage.setItem("brokenOpen", left - 1);
      globalThis.brokenReads = 1;
      throw new DOMException("broken", "UnknownError");
    }
    return transaction.call(this, names, ...args);
  };
  const { get } = IDBObjectStore.prototype;
  IDBObjectStore.prototype.get = function (key) {
    const { scope, left, hang } = JSON.parse(sessionStorage.getItem("brokenReads") || "{}");
    const request = get.call(this, key);
    if (!left || this.name !== "draftFiles" || this.transaction.mode !== "readonly" || !String(key).includes(scope)) return request;
    sessionStorage.setItem("brokenReads", JSON.stringify({ scope, left: left - 1, hang }));
    globalThis.brokenReads = (globalThis.brokenReads || 0) + 1;
    if (hang) {
      this.transaction.oncomplete = null;
      return {}; // nobody calls back
    }
    this.transaction.abort();
    return request;
  };
};
const breakNext = (page, scope, left, hang = false) =>
  page.evaluate((v) => sessionStorage.setItem("brokenReads", JSON.stringify(v)), { scope, left, hang });
const broken = (page) => page.evaluate(() => globalThis.brokenReads || 0);
const repair = (page) => page.evaluate(() => ["brokenReads", "brokenOpen"].forEach((k) => sessionStorage.removeItem(k)));
const breakWhat = (page, scope, what, left) => (what === "open" ? page.evaluate((n) => sessionStorage.setItem("brokenOpen", n), left)
  : breakNext(page, scope, left, what === "hang"));
const ALWAYS = 1000, SETTLE_MS = 300;

// The Today page with a stored text and attachment that could not be read back.
async function unread(page, what = "read") {
  await compose(page, "both");
  await breakWhat(page, today, what, ALWAYS);
  await reload(page);
  await page.waitForFunction(() => globalThis.brokenReads);
  await pause(SETTLE_MS);
  assert.deepEqual(await box(page), { text: TEXT, files: [] });
}

const madeUpFor = (what) => ({
  [`one failed ${what} is made up for`]: async ({ hub, page }) => {
    await compose(page, "both");
    await breakWhat(page, today, what, 1);
    await reload(page);
    await page.waitForSelector(FILE_CHIP);
    assert.equal(await broken(page), 1);
    assert.deepEqual(await box(page), unsent("both"));
    await press(page);
    await page.waitForSelector(DELIVERED);
    assert.deepEqual(received(hub), [message("both")]);
  },
  [`one failed ${what} is made up for in the main chat`]: async ({ hub, page }) => {
    const open = async () => {
      await page.waitForSelector(MAIN_INPUT);
      await page.waitForFunction(() => document.querySelector("#super-composer")._selectDraft?.().loading === null);
    };
    await page.goto(`${hub.url}/#/collie`, { timeout: OPEN_MS });
    await open();
    await page.locator("#super-composer input[type=file]").first().setInputFiles({ name: FILE, mimeType: "text/plain", buffer: Buffer.from(FILE_BODY) });
    await page.waitForSelector(`${MAIN_FILE}:not(.busy)`);
    await page.fill(MAIN_INPUT, TEXT);
    await page.evaluate(() => { const form = document.querySelector("#super-composer"); form._saveDraft(); return form._selectDraft().writing; });
    await breakWhat(page, main, what, 1);
    await page.reload({ waitUntil: "domcontentloaded", timeout: OPEN_MS });
    await open();
    assert.equal(await broken(page), 1);
    assert.equal(await page.inputValue(MAIN_INPUT), TEXT);
    assert.equal(await page.locator(MAIN_FILE).count(), 1);
    await page.evaluate(() => document.querySelector("#super-composer").requestSubmit());
    await page.waitForFunction(() => !document.querySelector("#super-composer")._hasDraft());
    assert.deepEqual(received(hub), [message("both")]);
  },
});

const readAgain = async ({ hub, page }, what) => {
  await unread(page, what);
  await repair(page);
  await press(page);
  await page.waitForSelector(FILE_CHIP);
  assert.deepEqual(await box(page), unsent("both"));
  assert.deepEqual(received(hub), []);
  await page.waitForSelector(`${SEND}:not([disabled])`);
  await press(page);
  await page.waitForSelector(DELIVERED);
  assert.deepEqual(received(hub), [message("both")]);
  await reload(page);
  assert.deepEqual(await box(page), empty);
  assert.equal(hub.sayCalls.length, 1);
};

const CASES = {
  ...madeUpFor("read"),
  ...madeUpFor("open"),
  "read again on the first press, sent once on the second": (opened) => readAgain(opened, "read"),
  "opened again on the first press, sent once on the second": (opened) => readAgain(opened, "open"),
  "typing and attaching while it is read again": async ({ hub, page }) => {
    await unread(page);
    await repair(page);
    await press(page);
    await typeLater(page);
    const [chooser] = await Promise.all([page.waitForEvent("filechooser"), page.click("[data-wb-cap-attach]")]);
    await chooser.setFiles({ name: "second.txt", mimeType: "text/plain", buffer: Buffer.from("second-body") });
    await page.waitForFunction((sel) => document.querySelectorAll(sel).length === 2, `${FILE_CHIP}:not(.busy)`);
    assert.deepEqual(received(hub), []);
    await page.waitForSelector(`${SEND}:not([disabled])`);
    const now = await box(page);
    assert.equal(now.text, TEXT + LATER);
    assert.deepEqual(now.files.sort(), [FILE, "second.txt"]);
    await press(page);
    await page.waitForSelector(DELIVERED);
    const [sent, ...more] = received(hub);
    assert.deepEqual(more, []);
    assert.equal(sent.text, TEXT + LATER);
    assert.deepEqual(sent.files.sort(), [FILE_BODY, "second-body"]);
  },
  "still unreadable: says so, then sends the text and keeps the attachment": async ({ hub, page }) => {
    await unread(page);
    await page.locator(SEND).dblclick();
    await page.waitForSelector(TOAST);
    assert.deepEqual(await page.locator(TOAST).allTextContents(), [ZH]);
    assert.deepEqual(received(hub), [], "a double click is one press");
    const lines = () => page.locator(TOAST).evaluate((el) => {
      const range = document.createRange();
      range.selectNodeContents(el);
      return new Set([...range.getClientRects()].map((r) => Math.round(r.top))).size;
    });
    assert.equal(await lines(), 1);
    await page.evaluate(() => globalThis.DuomuI18n.setLang("en"));
    assert.deepEqual(await page.locator(TOAST).allTextContents(), [EN]);
    assert.equal(await lines(), 1);
    await press(page);
    await page.waitForSelector(DELIVERED);
    assert.deepEqual(received(hub), [message("text")]);
    await repair(page);
    await reload(page);
    await page.waitForSelector(FILE_CHIP);
    assert.deepEqual(await box(page), { text: "", files: [FILE] });
  },
  "storage that never answers": async ({ hub, page }) => {
    await unread(page, "hang");
    await press(page);
    await page.waitForSelector(TOAST);
    assert.deepEqual(received(hub), []);
    await press(page);
    await page.waitForSelector(DELIVERED);
    assert.deepEqual(received(hub), [message("text")]);
  },
  "without an attachment nothing is asked": async ({ hub, page }) => {
    await compose(page, "text");
    await breakNext(page, today, ALWAYS);
    await reload(page);
    await page.waitForFunction(() => globalThis.brokenReads);
    await pause(SETTLE_MS);
    const reads = await broken(page);
    await press(page);
    await page.waitForSelector(DELIVERED);
    assert.deepEqual(received(hub), [message("text")]);
    assert.equal(await page.locator(TOAST).count(), 0);
    assert.equal(await broken(page), reads, "nothing is read again");
  },
};

test("stored attachments that fail to load", { skip: !playwrightPath, concurrency: 3 }, async (t) => {
  const cells = Object.keys(DEVICES).flatMap((device) => Object.entries(CASES).map(([name, run]) => ({ device, name, run })));
  await Promise.all(cells.map(({ device, name, run }) => t.test(`${name} · ${device}`, { timeout: 60_000 }, async () => {
    const hub = await startMockHub();
    const context = await newContext({ ...DEVICES[device], locale: "zh-CN", serviceWorkers: "block" });
    try {
      await context.addInitScript(breakReads);
      const { page } = await lossPage(hub, { context });
      page.setDefaultTimeout(20_000);
      await slowDown(page);
      await run({ hub, page });
    } finally {
      await context.close();
      await hub.close();
    }
  })));
});
