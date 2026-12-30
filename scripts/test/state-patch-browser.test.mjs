// The page rebuilds the hub's state from patches (internal/duomu/sse_patch.go)
// and falls back to whole texts when one does not fit.
import assert from "node:assert/strict";
import { test } from "node:test";
import { createStatePatchHarness } from "./state-patch-browser-harness.mjs";

const { superOf, patchOf, otherHub, open, signOutElsewhere, signIn, signOut, snapshot, storages, typeThenExpire } = createStatePatchHarness();

test("patches show new, changed and removed messages", async (t) => {
  const { page, streams: [stream], shown } = await open(t);
  assert.equal(stream.query.get("patch"), "1");
  stream.patch(superOf("第一条 😀", "second \"quoted\" 👩‍💻"));
  await shown("second \"quoted\" 👩‍💻");
  stream.patch(superOf("第一条 😀", "second, edited"));
  await shown("second, edited");
  assert.equal(await page.locator("#super-thread", { hasText: "quoted" }).count(), 0);
  assert.equal(stream.closed, false);
});

for (const [name, change] of [["a skipped number", { seq: 3 }], ["another base text", { from: 7 }], ["a wrong result length", { len: 7 }]]) {
  test(`${name} makes the page ask for whole texts`, async (t) => {
    const { page, streams, until, shown } = await open(t);
    streams[0].patch(superOf("第一条 😀", "never shown from this patch"), change);
    await until(() => streams.length === 2, "the page opened a new stream");
    await until(() => streams[0].closed, "the old stream closed");
    assert.equal(streams[1].query.has("patch"), false);
    await shown("never shown from this patch");
    streams[1].whole(superOf("第一条 😀", "whole again"));
    await shown("whole again");
    await page.waitForTimeout(300);
    assert.equal(streams.length, 2, "one reconnection is enough");
  });
}

for (const [name, data] of [["cut short", '{"seq":1,"from"'], ["without a list of ops", null], ["with a broken op", [null]]]) {
  test(`a patch ${name} makes the page ask for whole texts`, async (t) => {
    const { page, streams, until, shown } = await open(t);
    const next = JSON.stringify(superOf("第一条 😀", "only in a whole text"));
    streams[0].frame("super-patch", typeof data === "string" ? data : JSON.stringify({ ...patchOf(streams[0].last, next, 1), ops: data }));
    await until(() => streams.length === 2 && streams[0].closed, "the page opened a new stream");
    assert.equal(streams[1].query.has("patch"), false);
    streams[1].whole(superOf("第一条 😀", "only in a whole text"));
    await shown("only in a whole text");
    assert.equal(await page.evaluate(() => document.querySelector("#login").hidden), true);
  });
}

for (const late of [false, true]) {
  test(`a patch to an equally long whole text the page ${late ? "gets only afterwards" : "never got"} is not applied`, async (t) => {
    const { page, streams, until, shown } = await open(t);
    streams[0].whole(superOf("text A", "count 0"));
    await shown("text A");
    const missed = JSON.stringify(superOf("text B", "count 0"));
    Object.assign(streams[0], { last: missed, seq: 0 });
    streams[0].patch(superOf("text B", "count 1")); // copies "text B", inserts the 1
    if (late) streams[0].frame("super", missed);
    await until(() => streams.length === 2, "the page opened a new stream");
    assert.equal(streams[1].query.has("patch"), false);
    await shown("text B");
    await shown("count 1");
    assert.equal(await page.locator("#super-thread", { hasText: /text A|count 0/ }).count(), 0);
  });
}

// Nothing of the first account may come back through the stream it left open.
for (const how of ["here", "in another tab"]) {
  test(`after signing out ${how} and in to another account, the old stream is closed and shows nothing`, async (t) => {
    const { page, streams, until, shown, account } = await open(t);
    streams[0].patch(superOf("first account"));
    await shown("first account");
    account.signedIn = false;
    if (how === "here") {
      await Promise.all([page.waitForNavigation(), page.evaluate(() => document.querySelector("#logout").click())]);
    } else {
      const other = await page.context().newPage();
      await other.goto(new URL("/icon.svg", page.url()).href);
      await other.evaluate(() => new BroadcastChannel("duomu-drafts").postMessage({ key: null }));
    }
    await page.waitForFunction(() => !document.querySelector("#login").hidden && document.querySelector("#app").hidden);
    await until(() => streams[0].closed, "the first account's stream closed");
    account.signedIn = true;
    account.id = "second";
    account.set(superOf("second account"));
    await page.evaluate(() => { document.querySelector("#login-token").value = "token"; document.querySelector("#login-form").requestSubmit(); });
    await until(() => streams.length === 2, "the second account has its own stream");
    await shown("second account");
    streams[1].patch(superOf("second account", "patched"));
    await shown("patched");
    assert.equal((await page.evaluate(() => document.body.textContent + JSON.stringify({ ...localStorage }))).includes("first account"), false);
  });
}

test("a new account whose chat fails to load does not get the previous one's", async (t) => {
  const { page, streams, until, shown, account } = await open(t);
  streams[0].patch(superOf("first account"));
  await shown("first account");
  account.signedIn = false;
  await page.evaluate(() => dispatchEvent(new Event("focus")));
  streams[0].drop(); // the page checks its session and is turned away
  await page.waitForFunction(() => !document.querySelector("#login").hidden);
  account.signedIn = account.quiet = true;
  account.id = "second";
  account.failing = ["/api/super"];
  await page.evaluate(() => { document.querySelector("#login-token").value = "token"; document.querySelector("#login-form").requestSubmit(); });
  await page.waitForFunction(() => document.querySelector("#app")?.hidden === false && document.querySelector("#login")?.hidden === true);
  await until(() => streams.length === 2, "the second account has its own stream");
  assert.equal((await page.evaluate(() => document.body.textContent)).includes("first account"), false);
});

// What the first sign-in left running must not act for the second one.
for (const due of ["on the sign-in form", "after the next sign-in"]) test(`a reconnection from before the sign-out, due ${due}, does not replace the new account's hub`, async (t) => {
  const before = await otherHub(t, "first-account-agent", { down: true }), after = await otherHub(t, "second-account-agent");
  const { page, until, account } = await open(t, { hubs: [before.entry] });
  await until(() => before.asked === 1, "the page asked the other hub");
  await page.waitForTimeout(300); // its retry is due 5 s after the 503
  await signOutElsewhere(page, account);
  if (due === "on the sign-in form") {
    await page.waitForTimeout(5500);
    assert.equal(before.asked, 1, "the sign-in form does not ask the first account's hub");
  }
  account.hubs = [after.entry];
  await signIn(page, account);
  await until(() => after.streams === 1, "the second account's hub is followed");
  await page.waitForTimeout(5500);
  assert.equal(before.asked, 1, "the first account's hub is not asked again");
  assert.equal(after.streams, 1, "the new stream stays open");
  const snap = await snapshot(page);
  assert.ok(snap.includes("second-account-agent"));
  assert.equal(snap.includes("first-account-agent"), false);
});

test("answers asked for before the sign-out are not used after it", async (t) => {
  const before = await otherHub(t, "first-account-agent");
  const history = [{ id: "h1", session: "h1", title: "first account history", kind: "claude", cwd: "/srv/demo", ended: Date.now() }];
  const { page, until, account } = await open(t, { hubs: [before.entry], history, hold: ["/api/hubs", "/api/history"] });
  await until(() => account.asked.includes("/api/history"), "the page asked for the history");
  await signOutElsewhere(page, account);
  account.release["/api/hubs"]();
  await page.waitForTimeout(500);
  assert.equal(before.asked, 0, "the first account's hub is not followed from the sign-in form");
  account.hubs = account.history = [];
  await signIn(page, account);
  account.release["/api/history"]();
  await page.waitForTimeout(500);
  assert.equal(before.asked, 0);
  assert.equal((await snapshot(page)).includes("first account"), false);
});

// The hub turns the page away: the device was removed, or its sign-in ran out.
for (const failing of [false, true]) {
  test(`after the sign-in ends elsewhere, no page shows the next account the previous one's text${failing ? " while its own fails to load" : ""}`, async (t) => {
    const external = [{ id: "s1", session: "s1", title: "first account session", kind: "claude", cwd: "/srv/demo", status: "idle" }];
    const { page, streams, until, shown, account } = await open(t, {
      external,
      tasks: { files: [{ name: "tasks/demo.md", text: "# demo · first account task\n\n- 目标：first account goal" }] },
      completed: { tasks: [{ path: "tasks/done/old.md", title: "first account done", at: new Date().toISOString() }] },
    });
    account.thread = [{ role: "user", text: "first account question" }, { role: "assistant", text: "first account answer" }];
    streams[0].patch(superOf("first account chat"));
    await shown("first account chat");
    const visit = async (hash) => { await page.evaluate((to) => { location.hash = to; }, hash); await page.waitForTimeout(400); };
    const text = () => page.evaluate(() => document.body.innerText + [...document.querySelectorAll("#app, dialog")].map((el) => el.textContent).join(" "));
    // What each tab of the tasks page shows, all together.
    const tasksPage = async () => {
      let all = "";
      await visit("#/tasks");
      for (const tab of await page.locator("#task-panel [data-task-tab]").evaluateAll((tabs) => tabs.map((el) => el.dataset.taskTab))) {
        await page.evaluate((name) => document.querySelector(`#task-panel [data-task-tab="${name}"]`).click(), tab);
        await page.waitForTimeout(150);
        all += await text();
      }
      return all;
    };
    const before = await tasksPage();
    for (const what of ["first account task", "first account done"]) assert.ok(before.includes(what), what);
    await visit("#/x/s1");
    assert.ok((await text()).includes("first account answer"));
    account.signedIn = false; // the next list refresh is answered 401
    await page.waitForFunction(() => !document.querySelector("#login").hidden && document.querySelector("#app").hidden);
    account.external = [{ ...external[0], title: "second account session" }];
    Object.assign(account, { tasks: { files: [] }, completed: { tasks: [] }, thread: [] });
    account.set(superOf("second account chat"));
    if (failing) { account.failing = ["/api/super", "/api/super/memory", "/api/super/tasks/completed", "/api/external/s1/chat"]; account.quiet = true; }
    await signIn(page, account);
    await until(() => streams.length === 2, "the second account has its own stream");
    for (const hash of ["#/x/s1", "#/tasks", "#/collie", "#/more", "#/x/s1"]) {
      const all = hash === "#/tasks" ? await tasksPage() : (await visit(hash), await text());
      assert.equal(all.includes("first account"), false, `${hash}: ${all.slice(Math.max(0, all.indexOf("first account") - 80), all.indexOf("first account") + 60)}`);
    }
    await snapshot(page);
    assert.equal((await page.evaluate(() => JSON.stringify({ ...localStorage }))).includes("first account"), false);
  });
}


for (const [storage, prepare] of Object.entries(storages)) {
  test(`signing in again as the same account keeps the page and its unsent text (${storage})`, async (t) => {
    const { page, streams, until, shown, account } = await open(t, { prepare });
    for (const round of [1, 2]) {
      await typeThenExpire(page, streams, account);
      account.set(superOf(`new since, ${round}`));
      await signIn(page, account, "first");
      await until(() => streams.length === 1 + round, "the page follows the hub again");
      await shown(`new since, ${round}`);
      assert.equal(await page.evaluate(() => globalThis.samePage), true);
      assert.equal(await page.locator("#super-input").inputValue(), "not sent yet");
    }
    streams.at(-1).patch(superOf("new since, 2", "patched"));
    await shown("patched");
  });

  test(`another account does not get the unsent text (${storage})`, async (t) => {
    const { page, streams, shown, account } = await open(t, { prepare });
    await typeThenExpire(page, streams, account);
    account.set(superOf("second account chat"));
    await page.evaluate(() => {
      new MutationObserver(() => { if (!document.querySelector("#app").hidden) document.title = "leaked"; }).observe(document.querySelector("#app"), { attributes: true });
    });
    await signIn(page, account);
    await shown("second account chat");
    assert.equal(await page.evaluate(() => globalThis.samePage), undefined);
    for (let i = 0; i < 2; i++) {
      await page.waitForTimeout(500);
      assert.equal(await page.locator("#super-input").inputValue(), "");
      assert.notEqual(await page.title(), "leaked");
      await page.reload();
      await shown("second account chat");
    }
  });
}

test("a hub that does not say who signed in counts as another account", async (t) => {
  const { page, streams, shown, account } = await open(t);
  await typeThenExpire(page, streams, account);
  account.set(superOf("some account"));
  await signIn(page, account, null);
  await shown("some account");
  assert.equal(await page.evaluate(() => globalThis.samePage), undefined);
  assert.equal(await page.locator("#super-input").inputValue(), "");
});


test("a tab left open by the previous account keeps nothing of it for the next one", async (t) => {
  const { page, shown, account } = await open(t);
  const key = "duomu.workbench.asks"; // the questions asked in this tab
  const asked = () => page.evaluate((key) => sessionStorage.getItem(key), key);
  await page.waitForTimeout(500);
  await page.evaluate((key) => sessionStorage.setItem(key, '[["home",["q1"]]]'), key);
  await page.reload();
  await shown("第一条 😀");
  assert.ok(await asked(), "the same account keeps them");
  account.id = "second";
  const other = await page.context().newPage();
  await other.goto(account.url.replace("/#", "/?t=token#"));
  await other.waitForFunction(() => localStorage.getItem("duomu.account") === '"second"');
  await page.reload();
  await page.waitForFunction((key) => document.querySelector("#app")?.hidden === false && !sessionStorage.getItem(key), key, { timeout: 8000 });
  await page.waitForTimeout(500);
  assert.equal(await asked(), null);
});

test("the account changing again during a sign-in shows only the last one", async (t) => {
  const { page, streams, shown, account } = await open(t);
  await typeThenExpire(page, streams, account);
  account.set(superOf("first account, later"));
  const release = account.hold("/api/session");
  account.signedIn = true;
  await page.evaluate(() => { document.querySelector("#login-token").value = "token"; document.querySelector("#login-form").requestSubmit(); });
  await page.waitForTimeout(300); // boot waits for the session, its chat is here
  await signOutElsewhere(page, account);
  account.set(superOf("second account chat"));
  release();
  await signIn(page, account);
  await shown("second account chat");
  await page.waitForTimeout(500);
  assert.equal((await page.evaluate(() => document.body.textContent)).includes("first account"), false);
  assert.equal(await page.locator("#super-input").inputValue(), "");
});

test("the sign-in form leaves no stream or list refresh running", async (t) => {
  const external = [{ id: "s1", session: "s1", title: "a session", kind: "claude", cwd: "/srv/demo", status: "idle" }];
  const { page, streams, until, account } = await open(t, { hash: "#/x/s1", external });
  await until(() => account.sessionStreams === 1, "the open session has a stream");
  await signOutElsewhere(page, account);
  await until(() => account.sessionStreams === 0 && streams[0].closed, "both streams closed");
  await page.waitForTimeout(300);
  const asked = account.asked.length;
  await page.evaluate(() => { dispatchEvent(new Event("focus")); dispatchEvent(new Event("online")); });
  await page.waitForTimeout(3500); // the lists are read every 3 s
  assert.deepEqual(account.asked.slice(asked).filter((path) => ["/api/events", "/api/external", "/api/history", "/api/session"].includes(path)), []);
});

test("a dropped stream starts over with a whole text, then patches", async (t) => {
  const { streams, until, shown } = await open(t);
  streams[0].patch(superOf("第一条 😀", "before the drop"));
  await shown("before the drop");
  streams[0].drop();
  await until(() => streams.length === 2, "the browser reconnected");
  assert.equal(streams[1].query.get("patch"), "1");
  streams[1].patch(superOf("第一条 😀", "after the drop"));
  await shown("after the drop");
});

test("an older hub that only sends whole texts still works", async (t) => {
  const { streams, shown } = await open(t);
  streams[0].whole(superOf("第一条 😀", "a second whole text"));
  await shown("a second whole text");
  assert.equal(streams[0].closed, false);
});

test("thousands of patches do not keep old texts alive", async (t) => {
  const { page, streams: [stream], shown } = await open(t);
  const cdp = await page.context().newCDPSession(page);
  const heap = async () => {
    await cdp.send("HeapProfiler.collectGarbage");
    return (await cdp.send("Runtime.getHeapUsage")).usedSize / 1e6;
  };
  const filler = "text ".repeat(20000); // 100 KB a frame
  const send = async (from, to) => {
    for (let i = from; i <= to; i++) {
      stream.patch(superOf("第一条 😀", filler, `tick ${i}.`));
      if (i % 50 === 0) await shown(`tick ${i}.`);
    }
  };
  stream.whole(superOf("第一条 😀", filler, "tick 0."));
  await send(1, 300);
  const early = await heap();
  await send(301, 1500);
  const late = await heap();
  t.diagnostic(`heap ${early.toFixed(1)} MB after 300 patches, ${late.toFixed(1)} MB after 1500`);
  // Keeping every text would add about 120 MB.
  assert.ok(late - early < 20, `heap grew from ${early.toFixed(1)} to ${late.toFixed(1)} MB`);
});
