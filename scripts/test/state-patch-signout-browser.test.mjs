// Sign-out clearing, sidebar arrangement, and unsent text across tabs.
import assert from "node:assert/strict";
import { describe, test } from "node:test";
import { createStatePatchHarness } from "./state-patch-browser-harness.mjs";

const { superOf, open, signIn, signOut, snapshot } = createStatePatchHarness();

for (const way of ["signing out", "the hub naming another account"]) {
  test(`${way} takes an open conversation off the page before the clearing is done`, async (t) => {
    const external = [{ id: "s1", session: "s1", title: "first account session", kind: "claude", cwd: "/srv/demo", status: "idle" }];
    const { page, until, account } = await open(t, { external, prepare: (context) => context.addInitScript(() => {
      const { keys } = CacheStorage.prototype;
      CacheStorage.prototype.keys = function () { return globalThis.holdClearing ? new Promise(() => {}) : keys.call(this); };
    }) });
    account.thread = [{ role: "user", text: "first account question" }, { role: "assistant", text: "first account answer" }];
    const opened = async () => {
      await page.evaluate(() => { location.hash = "#/x/s1"; globalThis.holdClearing = true; });
      await page.waitForFunction(() => document.querySelector("#x-thread").textContent.includes("first account answer"), null, { timeout: 8000 });
    };
    if (way === "signing out") {
      await opened();
      await page.evaluate(() => document.querySelector("#logout").click());
    } else {
      await page.waitForTimeout(500);
      await snapshot(page);
      const release = account.hold("/api/session");
      account.id = "second";
      await page.reload({ waitUntil: "domcontentloaded" });
      await opened();
      release();
    }
    await page.waitForFunction(() => document.querySelector("#app").hidden, null, { timeout: 8000 });
    await until(() => account.sessionStreams === 0, "the conversation's stream closed");
    assert.equal((await page.evaluate(() => document.querySelector("#app").textContent)).includes("first account answer"), false);
  });
}

// Everything here that says something about the account, by storage key.
const OWNED = ["snap", "sideOfflineCache", "account", "draft.x", "draft-pending.tab.x", "aside.v1.collie", "metricsSummary.v1", "share-targets", "share-recent", "last",
  "header-status-cache.v2.gen.usage", "sideProjects", "sideFold", "sideDerivedOpen", "sideLeaderFold", "paneModes", "recentDirs", "recentDirs:node-a", "machine",
  "pairAddr", "notified", "usedInboxReminders", "inboxSubs", "inboxChannel", "inboxOutAlert:c1", "wbReview", "wbHeroId", "settledAckAt.v1",
  "topAlerts.snoozed.v1", "fleetRollout.v1", "ha.lastSnapshot", "a-key-added-later"];
const DEVICE = { theme: "dark", text: "large", sideW: 333, taskDockWidth: 444, "crewStrip.desktop": false };
// The account's own arrangement and unsent text: signing out keeps it for the same account.
const KEPT = ["draft.x", "draft-pending.tab.x", "sideProjects", "sideFold", "sideDerivedOpen", "sideLeaderFold", "recentDirs", "recentDirs:node-a"];
const TAB_TEXT = "duomu.optComposeDrafts.v1";
const seed = (page) => page.evaluate(([owned, device, tab]) => {
  for (const key of owned) if (key !== "snap" && key !== "account") localStorage.setItem("duomu." + key, JSON.stringify({ v: 2, authGen: "gen", savedAt: Date.now(), slot: { id: "usage", label: "first account's" } }));
  for (const [key, value] of Object.entries(device)) localStorage.setItem("duomu." + key, JSON.stringify(value));
  sessionStorage.setItem(tab, JSON.stringify({ e1: "first account's reply" }));
}, [OWNED, DEVICE, TAB_TEXT]);
const kept = (page) => page.evaluate(([owned, tab]) => [
  ...owned.filter((key) => localStorage.getItem("duomu." + key)?.includes("first")), ...[tab].filter((key) => sessionStorage.getItem(key))], [OWNED, TAB_TEXT]);
const device = (page) => page.evaluate((keys) => Object.fromEntries(keys.map((key) => [key, JSON.parse(localStorage.getItem("duomu." + key))])), Object.keys(DEVICE));

for (const way of ["signing out", "the hub naming another account"]) {
  test(`${way} leaves only this device's preferences in the browser`, async (t) => {
    const { page, shown, account } = await open(t, { prepare: (context) => context.addInitScript(() => {
      const { keys } = CacheStorage.prototype;
      CacheStorage.prototype.keys = function () { return globalThis.holdClearing ? new Promise(() => {}) : keys.call(this); };
    }) });
    await page.waitForTimeout(500);
    if (way === "signing out") {
      await seed(page);
      await page.evaluate(() => { globalThis.holdClearing = true; document.querySelector("#logout").click(); });
    } else {
      await snapshot(page);
      const release = account.hold("/api/session");
      account.id = "second";
      await page.reload({ waitUntil: "domcontentloaded" });
      await shown("第一条 😀");
      await seed(page);
      await page.evaluate(() => { globalThis.holdClearing = true; });
      release();
    }
    await page.waitForFunction(() => document.querySelector("#app").hidden, null, { timeout: 8000 });
    await page.waitForTimeout(200);
    assert.deepEqual((await kept(page)).sort(), way === "signing out" ? [...KEPT].sort() : [], "gone before the page is loaded again");
    assert.deepEqual(await device(page), DEVICE);
    if (way === "signing out") return;
    await page.reload();
    await shown("第一条 😀");
    await page.waitForTimeout(500);
    assert.deepEqual(await kept(page), []);
    assert.deepEqual(await device(page), DEVICE);
  });
}

const agentIn = (dir, i) => ({ pane_id: `p${i}`, terminal_id: `t${i}`, name: `worker ${i}`, agent: "claude", agent_status: "idle", cwd: `/srv/${dir}` });
describe("the sidebar's arrangement", { concurrency: 4 }, () => {
  // What the sidebar shows, and what is stored for it.
  const layout = (page) => page.evaluate(() => {
    const keys = [...document.querySelectorAll("#side-groups [data-proj-more]")].map((el) => el.dataset.projMore);
    return {
      order: keys.map((key) => key.split("/").pop()),
      pinned: document.querySelectorAll("#side-groups .proj-pin-flag").length,
      folded: document.querySelectorAll('#side-groups details[data-fold^="p:"]:not([open])').length,
      recent: JSON.parse(localStorage.getItem("duomu.recentDirs") || "[]"),
      pins: localStorage.getItem("duomu.sideProjects"),
    };
  });
  const settled = async (page) => {
    await page.waitForFunction(() => document.querySelector("#app")?.hidden === false && document.querySelectorAll("#side-groups [data-proj-more]").length === 2, null, { timeout: 8000 });
    await page.waitForTimeout(500);
    return layout(page);
  };
  async function arranged(t) {
    const opened = await open(t, { agents: [agentIn("alpha", 1), agentIn("beta", 2)] });
    const { page } = opened, plain = await settled(page);
    await page.evaluate((last) => {
      const key = [...document.querySelectorAll("#side-groups [data-proj-more]")].map((el) => el.dataset.projMore).find((k) => k.endsWith(last));
      localStorage.setItem("duomu.sideProjects", JSON.stringify({ [key]: { p: true } }));
      localStorage.setItem("duomu.sideFold", JSON.stringify({ ["p:" + key]: true }));
      localStorage.setItem("duomu.recentDirs", '["/srv/private"]');
    }, plain.order[1]);
    await page.reload();
    const mine = await settled(page);
    assert.deepEqual([mine.order, mine.pinned, mine.folded, mine.recent], [[...plain.order].reverse(), 1, 1, ["/srv/private"]]);
    return { ...opened, plain, mine };
  }
  test("signing out and in again as the same account keeps it", async (t) => {
    const { page, account, mine } = await arranged(t);
    await signOut(page);
    await signIn(page, account, "first");
    assert.deepEqual(await settled(page), mine);
    await page.reload();
    assert.deepEqual(await settled(page), mine);
  });

  for (const way of ["on this page", "in another tab while this one shows the sign-in form", "without the last one signing out", "that the hub does not name"]) {
    test(`an account signing in ${way} does not get it`, async (t) => {
      const { page, account, plain } = await arranged(t);
      if (way === "without the last one signing out") {
        account.id = "second";
        await page.reload();
      } else {
        await signOut(page);
        if (way.startsWith("in another tab")) {
          account.signedIn = true;
          account.id = "second";
          const other = await page.context().newPage();
          await other.goto(account.url.replace("/#", "/?t=token#"));
          assert.deepEqual(await settled(other), plain);
        }
        await signIn(page, account, way === "that the hub does not name" ? "" : "second");
      }
      await page.waitForFunction(() => !localStorage.getItem("duomu.sideProjects"), null, { timeout: 8000 });
      assert.deepEqual(await settled(page), plain);
      // Nor does it come back for the first one.
      await signOut(page);
      await signIn(page, account, "first");
      assert.deepEqual(await settled(page), plain);
    });
  }

  test("one from an older build stays with the account that is signed in", async (t) => {
    const { page, account, plain, mine } = await arranged(t);
    await page.evaluate(() => { for (const key of ["account", "kept-account", "drafts-adopter"]) localStorage.removeItem("duomu." + key); });
    await page.reload();
    assert.deepEqual(await settled(page), mine);
    await signOut(page);
    await signIn(page, account, "second");
    assert.deepEqual(await settled(page), plain);
  });

  test("one whose account could not be recorded is not shown to the next sign-in", async (t) => {
    const { page, account, plain } = await arranged(t);
    await page.evaluate(() => localStorage.removeItem("duomu.kept-account"));
    await signOut(page);
    await signIn(page, account, "first");
    assert.deepEqual(await settled(page), plain);
  });
});

describe("unsent text and signing out", { concurrency: 3 }, () => {
  const input = (page) => page.locator("#super-input");
  const holds = (page, text) => page.waitForFunction((text) => document.querySelector("#app")?.hidden === false && document.querySelector("#super-input").value === text, text, { timeout: 8000 });
  const tabOf = async (page, account, link = "/?t=token#") => {
    const other = await page.context().newPage();
    await other.goto(account.url.replace("/#", link));
    await other.waitForFunction(() => document.querySelector("#app")?.hidden === false && localStorage.getItem("duomu.account"), null, { timeout: 8000 });
    return other;
  };

  test("the same account finds it again, up to the last key typed", async (t) => {
    const { page, account } = await open(t);
    await page.waitForTimeout(500);
    await input(page).fill("stored a while ago");
    await page.waitForTimeout(600);
    await page.evaluate(() => {
      const el = document.querySelector("#super-input");
      el.value += ", typed just now";
      el.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await signOut(page);
    assert.equal(await input(page).inputValue(), "", "not shown while nobody is signed in");
    await signIn(page, account, "first");
    await holds(page, "stored a while ago, typed just now");
    await page.reload();
    await holds(page, "stored a while ago, typed just now");
  });

  test("so does another tab of the same account, which was signed out with it", async (t) => {
    const { page, account } = await open(t);
    const other = await tabOf(page, account);
    await input(other).fill("typed in the other tab");
    await other.waitForTimeout(600);
    await signOut(page);
    await other.waitForFunction(() => document.querySelector("#login").hidden === false && document.querySelector("#app").hidden);
    await signIn(page, account, "first");
    await holds(page, "typed in the other tab");
    await signIn(other, account, "first");
    await holds(other, "typed in the other tab");
  });

  test("another account does not get it, nor does the first one after that", async (t) => {
    const { page, shown, account } = await open(t);
    await page.waitForTimeout(500);
    await input(page).fill("first account's text");
    await page.waitForTimeout(600);
    await signOut(page);
    await seed(page);
    for (const id of ["second", "first"]) {
      account.set(superOf(`chat of the ${id}, again`));
      await signIn(page, account, id);
      await shown(`chat of the ${id}, again`);
      for (let load = 0; load < 2; load++) {
        await page.waitForTimeout(600);
        assert.equal(await input(page).inputValue(), "");
        assert.deepEqual((await kept(page)).filter((key) => !["account", "snap"].includes(key)), []);
        await page.reload();
        await shown(`chat of the ${id}, again`);
      }
      await signOut(page);
    }
  });

  test("a tab still open when another account signs in stores nothing of the first one again", async (t) => {
    const { page, streams, until, shown, account } = await open(t);
    await page.waitForTimeout(500);
    await input(page).fill("first account's text");
    await page.waitForTimeout(600);
    account.id = "second";
    account.set(superOf("second account chat"));
    const release = account.hold("/api/session");
    const other = await page.context().newPage();
    await other.goto(account.url.replace("/#", "/?t=token#"));
    await other.waitForTimeout(300);
    await seed(page);
    release();
    await other.waitForFunction(() => localStorage.getItem("duomu.account") === '"second"' && document.querySelector("#app")?.hidden === false, null, { timeout: 8000 });
    await shown("second account chat"); // the first tab, by itself
    await until(() => streams[0].closed, "its old stream is closed");
    await page.evaluate(() => dispatchEvent(new Event("pagehide")));
    for (const tab of [page, other]) {
      await tab.waitForTimeout(600);
      assert.equal(await input(tab).inputValue(), "");
      assert.deepEqual(await kept(tab), []);
    }
    assert.equal((await snapshot(page)).includes("第一条"), false);
  });

  // The hub names another account in one tab: no sign-out, no ?t= link. The other
  // tab leaves right as that one has cleared up, before the new account is stored.
  for (const way of ["is hidden", "is closed"]) {
    test(`a tab that ${way} while another one clears up leaves nothing for the new account to see`, async (t) => {
      const { page, until, shown, account } = await open(t, { prepare: (context) => context.addInitScript(() => {
        const { keys } = CacheStorage.prototype;
        CacheStorage.prototype.keys = function () { return globalThis.holdClearing ? new Promise(() => {}) : keys.call(this); };
        addEventListener("storage", (e) => {
          if (e.key !== "duomu.account" || e.newValue || !globalThis.leaveBy) return;
          // The save on a timer may have crossed the clearing, which deletes the snapshot once more. Look only at what leaving stores.
          localStorage.removeItem("duomu.snap");
          if (globalThis.leaveBy === "is hidden") Object.defineProperty(document, "hidden", { configurable: true, value: true });
          (globalThis.leaveBy === "is hidden" ? document : globalThis).dispatchEvent(new Event(globalThis.leaveBy === "is hidden" ? "visibilitychange" : "pagehide"));
          localStorage.setItem("test.left", localStorage.getItem("duomu.snap") ? "stored a snapshot" : "stored none");
        });
        const look = () => { if (document.querySelector("#app")?.hidden === false && document.body.textContent.includes("第一条")) globalThis.sawFirst = true; };
        new MutationObserver(look).observe(document, { childList: true, subtree: true, attributes: true });
      }) });
      await input(page).fill("first account's text");
      await page.waitForTimeout(600);
      const other = await tabOf(page, account, "/#");
      await page.evaluate((way) => { globalThis.leaveBy = way; }, way);
      const release = account.hold("/api/session");
      account.id = "second";
      account.set(superOf("second account chat"));
      // The stored snapshot can show well before this load's own question gets to the hub.
      let send;
      if (way === "is closed") await other.route("**/api/session", async (route) => { await new Promise((ok) => { send = ok; }); await route.continue(); }, { times: 1 });
      await other.reload({ waitUntil: "domcontentloaded" });
      await other.waitForFunction(() => document.querySelector("#app")?.hidden === false);
      await other.evaluate(() => { globalThis.holdClearing = true; });
      const reloaded = way === "is closed" ? page.waitForEvent("domcontentloaded") : null;
      // A tab that learns whose the new account is stores it, and every other tab then loads
      // itself again. The one to be closed must not get that far: only its own question stays
      // unanswered, as holding the path for every tab could catch the other one's as well.
      if (way === "is closed") {
        await page.route("**/api/session", () => {});
        await until(() => send, "the reloaded tab asks who is signed in");
        setTimeout(send, 650);
      }
      release();
      await other.waitForFunction(() => localStorage.getItem("test.left"), null, { timeout: 8000 });
      assert.equal(await other.evaluate(() => localStorage.getItem("test.left")), "stored none");
      if (way === "is closed") {
        // Wait for the storage-triggered reload to commit before closing: Chromium can drop
        // Target.closeTarget if it arrives in the same millisecond as Page.frameNavigated.
        await reloaded;
        await page.close();
        assert.equal(page.isClosed(), true);
      }
      else {
        await shown("second account chat"); // by itself, though the other tab is still clearing up
        // The other tab now loads itself again. Loading it from here as well, before that is over, aborts one of the two.
        await other.waitForFunction(() => !globalThis.holdClearing && document.querySelector("#app")?.hidden === false, null, { timeout: 8000 });
      }
      const slow = account.hold("/api/session"); // what a stored snapshot shows, stays
      await other.reload({ waitUntil: "domcontentloaded" });
      await other.waitForTimeout(700);
      assert.equal(await other.evaluate(() => !!globalThis.sawFirst), false, "before the hub answers");
      slow();
      await other.locator("#super-thread", { hasText: "second account chat" }).first().waitFor({ timeout: 8000 });
      await other.waitForTimeout(500);
      for (const tab of way === "is hidden" ? [other, page] : [other]) {
        assert.equal(await tab.evaluate(() => !!globalThis.sawFirst), false);
        assert.equal(await input(tab).inputValue(), "");
      }
      // The new account's own text is stored: the clearing did not outlive it.
      await input(other).fill("second account's text");
      await other.waitForTimeout(600);
      await other.reload();
      await holds(other, "second account's text");
    });
  }

  test("a snapshot nobody is named for is not shown once accounts are", async (t) => {
    const { page, shown, account } = await open(t);
    await page.waitForTimeout(500);
    assert.ok((await snapshot(page)).includes("第一条"));
    const snap = await page.evaluate(() => localStorage.getItem("duomu.snap"));
    await page.goto(new URL("/icon.svg", account.url).href);
    await page.evaluate((snap) => { localStorage.removeItem("duomu.account"); localStorage.setItem("duomu.snap", snap); }, snap);
    account.set(superOf("second account chat"));
    account.id = "second";
    const release = account.hold("/api/session");
    await page.goto(account.url, { waitUntil: "domcontentloaded" });
    await page.waitForTimeout(700);
    assert.equal((await page.evaluate(() => document.querySelector("#app").textContent)).includes("第一条"), false);
    release();
    await shown("second account chat");
  });

  test("signing out drops received shares, and one received since waits for the next sign-in only", async (t) => {
    const { page } = await open(t);
    await page.waitForTimeout(500);
    const result = await page.evaluate(async () => {
      const storage = window.duomuShareStorage, empty = storage.emptyDraft();
      const share = { expires: Date.now() + 60000, items: [] };
      const session = await storage.claim("a");
      await storage.writeDraft("k", session, empty, { ...empty, text: "a's" }, false);
      await storage.putShare("before", share, session);
      await storage.signOut();
      await storage.putShare("since", share, await storage.epoch());
      const seen = async (s) => [!!await storage.getShare("before", false, s), !!await storage.getShare("since", false, s), (await storage.getDraft("k", s))?.text];
      return [await seen(await storage.claim("a")), (await storage.signOut(), await storage.putShare("since", share, await storage.epoch()), await seen(await storage.claim("b"))), await seen(await storage.claim("c"))];
    });
    assert.deepEqual(result, [[false, true, "a's"], [false, true, undefined], [false, false, undefined]]);
  });
});

