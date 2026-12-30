// Stored drafts stay isolated per account across reloads, sign-out, and failures.
import assert from "node:assert/strict";
import { describe, test } from "node:test";
import { createStatePatchHarness } from "./state-patch-browser-harness.mjs";

const { superOf, STORAGE_FULL, open, signOutElsewhere, signIn, signOut, typeThenExpire } = createStatePatchHarness();

// Mostly waiting, each in a context of its own: four at a time.
describe("stored drafts", { concurrency: 4 }, () => {
  // A draft that was stored must not come back once somebody else signed in,
  // however they do it and whatever goes wrong on the way.
  const failing = (context) => context.addInitScript((message) => {
    const { clear } = IDBObjectStore.prototype, { setItem } = Storage.prototype;
    IDBObjectStore.prototype.clear = function () {
      const request = clear.call(this);
      if (localStorage.getItem("test.fail-clearing")) request.addEventListener("success", () => this.transaction.abort(), { once: true });
      return request;
    };
    Storage.prototype.setItem = function (key, value) {
      if (key === "duomu.account" && localStorage.getItem("test.fail-account")) throw new DOMException(message, "QuotaExceededError");
      return setItem.call(this, key, value);
    };
  }, STORAGE_FULL);
  const leaving = {
    "in the same page": (page, account, id) => signIn(page, account, id),
    "in a new page": async (page, account, id) => {
      await page.goto("about:blank");
      await page.goto(account.url);
      await page.waitForFunction(() => document.querySelector("#login")?.hidden === false);
      await signIn(page, account, id);
    },
    "by a link": async (page, account, id) => {
      await page.goto("about:blank");
      Object.assign(account, { signedIn: true, id });
      await page.goto(account.url.replace("/#", "/?t=token#"));
    },
  };
  const seeSecond = (page) => page.locator("#super-thread", { hasText: "second account chat" }).first().waitFor({ timeout: 8000 });
  for (const [way, enter] of Object.entries(leaving)) {
    for (const [name, id, flags] of [
      ["nothing fails", "second", []],
      ["clearing them is cut short", "second", ["test.fail-clearing"]],
      ["this browser lost the old id and cannot store the new one", "second", ["test.fail-account"]],
      ["the hub does not say who it is", null, []],
      ["the hub does not say and clearing is cut short", null, ["test.fail-clearing"]],
    ]) {
      test(`somebody else signing in ${way} does not get stored drafts: ${name}`, async (t) => {
        const { page, streams, account } = await open(t, { prepare: failing });
        await typeThenExpire(page, streams, account);
        await page.evaluate((flags) => { localStorage.setItem("duomu.aside.v1.collie", '{"quote":"","history":[],"draft":"aside"}'); for (const flag of flags) localStorage.setItem(flag, "1"); if (flags.includes("test.fail-account")) localStorage.removeItem("duomu.account"); }, flags);
        account.set(superOf("second account chat"));
        await enter(page, account, id);
        for (let load = 0; load < 3; load++) {
          await seeSecond(page);
          await page.waitForTimeout(700);
          assert.equal(await page.locator("#super-input").inputValue(), "", `load ${load}`);
          assert.equal(await page.evaluate(() => localStorage.getItem("duomu.aside.v1.collie")), null);
          await page.reload();
        }
        if (!id) return;
        // Once it works again, the second account keeps drafts of its own.
        await page.evaluate((flags) => { for (const flag of flags) localStorage.removeItem(flag); }, flags);
        await page.reload();
        await seeSecond(page);
        await page.waitForTimeout(500);
        await page.locator("#super-input").fill("the second account's own");
        await page.waitForTimeout(600);
        await page.reload();
        await page.waitForFunction(() => document.querySelector("#super-input")?.value === "the second account's own");
      });
    }
    test(`the same account signing in ${way} finds its stored drafts`, async (t) => {
      const { page, streams, account } = await open(t);
      await typeThenExpire(page, streams, account);
      account.set(superOf("second account chat"));
      await enter(page, account, "first");
      await seeSecond(page);
      await page.waitForFunction(() => document.querySelector("#super-input").value === "not sent yet");
    });
  }

  // What an older build leaves: text, and no word of whose it is.
  async function makeLegacy(page) {
    await page.locator("#super-input").fill("from the older build");
    await page.waitForTimeout(600); // past the draft's save delay
    await page.evaluate(() => new Promise((resolve, reject) => {
      for (const key of ["duomu.account", "duomu.drafts-adopter"]) localStorage.removeItem(key);
      localStorage.setItem("duomu.aside.v1.collie", '{"quote":"","history":[],"draft":"aside"}');
      const request = indexedDB.open("collie-compose");
      request.onerror = () => reject(request.error);
      request.onsuccess = () => {
        const tx = request.result.transaction("composeSession", "readwrite");
        tx.objectStore("composeSession").delete("owner");
        tx.oncomplete = () => { request.result.close(); resolve(); };
      };
    }));
  }
  const legacyText = (page) => page.evaluate(() => [document.querySelector("#super-input").value, !!localStorage.getItem("duomu.aside.v1.collie")]);
  const hasLegacy = (page) => page.waitForFunction(() => document.querySelector("#super-input")?.value === "from the older build");
  async function loadedAs(page, text) {
    await page.locator("#super-thread", { hasText: text }).first().waitFor({ timeout: 8000 });
    await page.waitForTimeout(700);
  }
  // The adoption writes the owner and nothing else.
  const failAdopting = (context) => context.addInitScript((message) => {
    const { put } = IDBObjectStore.prototype, { setItem } = Storage.prototype;
    IDBObjectStore.prototype.put = function (value, key) {
      const request = put.call(this, value, key);
      if (key === "owner" && localStorage.getItem("test.fail-owner")) request.addEventListener("success", () => this.transaction.abort(), { once: true });
      return request;
    };
    Storage.prototype.setItem = function (key, value) {
      if (key === "duomu.drafts-adopter" && localStorage.getItem("test.fail-adopter")) throw new DOMException(message, "QuotaExceededError");
      return setItem.call(this, key, value);
    };
  }, STORAGE_FULL);

  test("text from an older build stays with the account that is signed in, and only with it", async (t) => {
    const { page, account } = await open(t);
    await makeLegacy(page);
    for (let load = 0; load < 3; load++) {
      await page.reload();
      await hasLegacy(page);
      assert.deepEqual(await legacyText(page), ["from the older build", true]);
    }
    account.set(superOf("second account chat"));
    await leaving["by a link"](page, account, "second");
    for (let load = 0; load < 2; load++) {
      await loadedAs(page, "second account chat");
      assert.deepEqual(await legacyText(page), ["", false]);
      await page.reload();
    }
    account.set(superOf("first again"));
    await leaving["by a link"](page, account, "first");
    await loadedAs(page, "first again");
    assert.deepEqual(await legacyText(page), ["", false]);
  });

  test("text from an older build survives an expired sign-in", async (t) => {
    const { page, account } = await open(t);
    await makeLegacy(page);
    account.signedIn = false;
    await page.reload();
    await page.waitForFunction(() => document.querySelector("#login")?.hidden === false);
    await signIn(page, account, "first");
    await hasLegacy(page);
  });

  test("a failed adoption hides the text, and leaves it to the same account only", async (t) => {
    const { page, account } = await open(t, { prepare: failAdopting });
    await makeLegacy(page);
    await page.evaluate(() => localStorage.setItem("test.fail-owner", "1"));
    await page.reload();
    await page.waitForTimeout(1500);
    assert.equal((await legacyText(page))[0], "");
    await page.evaluate(() => localStorage.removeItem("test.fail-owner"));
    await page.reload();
    await hasLegacy(page);
  });

  for (const flag of ["test.fail-owner", "test.fail-adopter"]) {
    test(`after a failed adoption another account does not get the text (${flag})`, async (t) => {
      const { page, account } = await open(t, { prepare: failAdopting });
      await makeLegacy(page);
      await page.evaluate((flag) => localStorage.setItem(flag, "1"), flag);
      await page.reload();
      await page.waitForTimeout(1500);
      assert.equal((await legacyText(page))[0], "");
      account.set(superOf("second account chat"));
      await leaving["by a link"](page, account, "second");
      for (let load = 0; load < 3; load++) {
        await loadedAs(page, "second account chat");
        assert.deepEqual(await legacyText(page), ["", false], `load ${load}`);
        if (load === 1) await page.evaluate((flag) => localStorage.removeItem(flag), flag);
        await page.reload();
      }
    });
  }

  test("a cleared or unnamed owner is not adopted", async (t) => {
    const { page } = await open(t);
    await makeLegacy(page);
    for (const owner of [null, ""]) {
      const opened = await page.evaluate(async (owner) => {
        const storage = window.duomuShareStorage;
        const db = await new Promise((resolve) => { const r = indexedDB.open("collie-compose"); r.onsuccess = () => resolve(r.result); });
        const tx = db.transaction(["composeSession", "draftIndex"], "readwrite");
        tx.objectStore("composeSession").put(owner, "owner");
        tx.objectStore("draftIndex").put({ key: "k", at: 1, text: true, bytes: 1 }, "k");
        await new Promise((resolve) => { tx.oncomplete = resolve; });
        db.close();
        return (await storage.draftIndex(await storage.claim("first", true))).length;
      }, owner);
      assert.equal(opened, 0);
    }
  });

  test("text kept while the hub named nobody is not taken for an older build's", async (t) => {
    const { page, account } = await open(t);
    await makeLegacy(page);
    account.id = null;
    await page.reload();
    await loadedAs(page, "");
    assert.deepEqual(await legacyText(page), ["", false]);
    await page.evaluate(() => localStorage.setItem("duomu.aside.v1.collie", '{"quote":"","history":[],"draft":"aside"}'));
    account.set(superOf("second account chat"));
    await leaving["by a link"](page, account, "second");
    await loadedAs(page, "second account chat");
    assert.deepEqual(await legacyText(page), ["", false]);
  });

  test("two pages opening an older build's text at once: one account keeps it, two do not share it", async (t) => {
    const { page } = await open(t);
    await makeLegacy(page);
    const other = await page.context().newPage();
    await Promise.all([page.reload(), other.goto(page.url())]);
    await Promise.all([hasLegacy(page), hasLegacy(other)]);
    await makeLegacy(page);
    const seen = await page.evaluate(async () => {
      const { claim, draftIndex } = window.duomuShareStorage;
      const sessions = await Promise.all([claim("first", true), claim("second", true)]);
      return Promise.all(sessions.map(async (session) => (await draftIndex(session)).length));
    });
    assert.deepEqual(seen, [0, 0], "the second clears it, which also ends the first one's session");
  });
});

// The page is loaded again only after the clearing, which may take its time.
