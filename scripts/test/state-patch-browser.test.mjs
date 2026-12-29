// The page rebuilds the hub's state from patches (internal/duomu/sse_patch.go)
// and falls back to whole texts when one does not fit.
import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import http from "node:http";
import { createRequire } from "node:module";
import { after, before, describe, test } from "node:test";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);
const webRoot = new URL("../../web/", import.meta.url);
const MIME = { html: "text/html; charset=utf-8", js: "text/javascript; charset=utf-8", css: "text/css; charset=utf-8", svg: "image/svg+xml", png: "image/png" };

let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await require(playwright).chromium.launch(options);
});
after(async () => { await browser?.close(); });

const hubState = { ok: true, agents: [], shells: [], machines: [{ id: "hub", name: "hub", local: true, online: true }] };
const superOf = (...texts) => ({
  read: { id: `e${texts.length}`, latest: `e${texts.length}` },
  router: { status: "idle", fallback: null }, workers: [], pending: [], pinned: [], resource_alerts: [], queued: 0, settings: {}, sources: {}, timers: [],
  entries: texts.map((text, i) => ({ id: `e${i + 1}`, role: "collie", thread: "chat:main", text, at: new Date(1.7e12 + i * 6e4).toISOString() })),
});
const sum = (text) => { let h = 0x811c9dc5; for (let i = 0; i < text.length; i++) h = Math.imul(h ^ text.charCodeAt(i), 0x01000193); return h >>> 0; };
// Keep the common start and end, insert the middle.
function patchOf(from, to, seq) {
  let a = 0, b = 0;
  while (a < Math.min(from.length, to.length) && from[a] === to[a]) a++;
  while (b < Math.min(from.length, to.length) - a && from.at(-1 - b) === to.at(-1 - b)) b++;
  return { seq, from: from.length, len: to.length, sum: sum(to), ops: [[0, a], to.slice(a, to.length - b), [from.length - b, from.length]] };
}

// Another hub this page follows directly, with one agent of its own.
async function otherHub(t, agent, { down = false } = {}) {
  const hub = { asked: 0, streams: 0 };
  const server = http.createServer((req, res) => {
    const url = new URL(req.url, "http://127.0.0.1"), cors = { "Access-Control-Allow-Origin": "*", "Access-Control-Allow-Headers": "*" };
    if (req.method === "OPTIONS") { res.writeHead(204, cors); res.end(); return; }
    if (url.pathname !== "/api/events") { res.writeHead(200, { ...cors, "Content-Type": "application/json" }); res.end('{"sessions":[]}'); return; }
    hub.asked++;
    if (down && hub.asked === 1) { res.writeHead(503, cors); res.end(); return; } // closes an EventSource for good
    res.writeHead(200, { ...cors, "Content-Type": "text/event-stream" });
    hub.streams++;
    req.on("close", () => { hub.streams--; });
    res.write(`event: state\ndata: ${JSON.stringify({ ...hubState, agents: [{ pane_id: "p1", name: agent, topic: agent, status: "idle", kind: "claude", cwd: "/srv/demo", machine: "", is_agent: true }] })}\n\n`);
  });
  await new Promise((ok) => server.listen(0, "127.0.0.1", ok));
  t.after(async () => { server.closeAllConnections(); await new Promise((ok) => server.close(ok)); });
  hub.entry = { key: "other", name: "other", url: `http://127.0.0.1:${server.address().port}`, token: agent };
  return hub;
}

// account.hold(path) keeps answers back until the function it returns is called.
const STORAGE_FULL = "the test's storage is full";
async function open(t, { hash = "#/collie", hubs = [], external = [], history = [], tasks = { files: [] }, completed = { tasks: [] }, hold = [], agents = [], prepare } = {}) {
  const state = { ...hubState, agents };
  const held = new Map(), asked = [];
  const streams = [], account = {
    signedIn: true, id: "first", hubs, external, asked, history, tasks, completed, failing: [], thread: [], sessionStreams: 0,
    set(value) { current = value; },
    hold(path) { let release; held.set(path, new Promise((ok) => { release = ok; })); return () => { held.delete(path); release(); }; },
  };
  account.release = Object.fromEntries(hold.map((path) => [path, account.hold(path)]));
  let current = superOf("第一条 😀");
  const server = http.createServer(async (req, res) => {
    const url = new URL(req.url, "http://127.0.0.1");
    if (url.pathname.startsWith("/api/")) asked.push(url.pathname);
    if (/^\/api\/external\/.+\/chat$/.test(url.pathname) && account.signedIn && !account.failing.includes(url.pathname)) {
      res.writeHead(200, { "Content-Type": "text/event-stream" });
      res.write(`: open\n\nevent: messages\ndata: ${JSON.stringify({ msgs: account.thread })}\n\n`);
      account.sessionStreams++;
      req.on("close", () => { account.sessionStreams--; });
      return;
    }
    if (url.pathname === "/api/events" && account.signedIn) {
      res.writeHead(200, { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" });
      const stream = {
        query: url.searchParams, closed: false, last: "", seq: 0,
        frame(event, data) { res.write(`event: ${event}\ndata: ${data}\n\n`); },
        whole(value) { stream.last = JSON.stringify(current = value); stream.seq = 0; stream.frame("super", stream.last); },
        patch(value, change = {}) {
          const next = JSON.stringify(current = value);
          stream.frame("super-patch", JSON.stringify({ ...patchOf(stream.last, next, ++stream.seq), ...change }));
          stream.last = next;
        },
        drop() { res.write("retry: 50\n\n", () => res.end()); },
      };
      req.on("close", () => { stream.closed = true; });
      stream.frame("state", JSON.stringify(state));
      if (!account.quiet) stream.whole(current);
      streams.push(stream);
      return;
    }
    const json = { "/api/session": { ok: true, account: account.id }, "/api/state": state, "/api/super": current, "/api/super/settings": { policies: [], settings: {} }, "/api/hubs": { hubs: account.hubs }, "/api/external": { sessions: account.external }, "/api/history": { sessions: account.history }, "/api/super/memory": account.tasks, "/api/super/tasks/completed": account.completed, "/api/ext": { extensions: [] }, "/api/super/aliases": { machines: [] }, "/api/models": { models: [], efforts: [] } };
    if (url.pathname === "/api/logout") account.signedIn = false;
    if (!account.signedIn && url.pathname.startsWith("/api/") && url.pathname !== "/api/logout") {
      res.writeHead(401, { "Content-Type": "application/json" });
      res.end('{"error":"unauthorized"}');
      return;
    }
    if (account.failing.includes(url.pathname)) {
      res.writeHead(503, { "Content-Type": "application/json" });
      res.end('{"error":"busy"}');
      return;
    }
    if (url.pathname.startsWith("/api/")) {
      const body = JSON.stringify(json[url.pathname] ?? {});
      await held.get(url.pathname);
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(body);
      return;
    }
    const file = url.pathname === "/" ? "index.html" : url.pathname.slice(1);
    try {
      const body = await readFile(new URL(file, webRoot));
      res.writeHead(200, { "Content-Type": MIME[file.split(".").pop()] || "application/octet-stream" });
      res.end(body);
    } catch {
      res.writeHead(404);
      res.end();
    }
  });
  await new Promise((ok) => server.listen(0, "127.0.0.1", ok));
  const context = await browser.newContext({ viewport: { width: 390, height: 844 }, serviceWorkers: "block", reducedMotion: "reduce" });
  t.after(async () => {
    await context.close();
    server.closeAllConnections();
    await new Promise((ok) => server.close(ok));
  });
  await prepare?.(context);
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", (err) => { if (err.message !== STORAGE_FULL) errors.push(err.message); });
  t.after(() => assert.deepEqual(errors, []));
  account.url = `http://127.0.0.1:${server.address().port}/${hash}`;
  await page.goto(account.url, { waitUntil: "domcontentloaded" });
  const until = async (ok, what) => {
    for (const end = Date.now() + 8000; !ok(); await new Promise((r) => setTimeout(r, 20))) assert.ok(Date.now() < end, what);
  };
  const shown = (text) => page.locator("#super-thread", { hasText: text }).first().waitFor({ timeout: 8000 });
  await until(() => streams.length === 1, "the page follows the hub");
  if (hash === "#/collie") await shown("第一条 😀");
  return { page, streams, until, shown, account };
}
async function signOutElsewhere(page, account) {
  account.signedIn = false;
  const other = await page.context().newPage();
  await other.goto(new URL("/icon.svg", page.url()).href);
  await other.evaluate(() => new BroadcastChannel("duomu-drafts").postMessage({ key: null }));
  await page.waitForFunction(() => !document.querySelector("#login").hidden && document.querySelector("#app").hidden);
  await other.close();
}
async function signIn(page, account, id = "second") {
  account.signedIn = true;
  account.id = id;
  await page.evaluate(() => { document.querySelector("#login-token").value = "token"; document.querySelector("#login-form").requestSubmit(); });
  await page.waitForFunction(() => document.querySelector("#app")?.hidden === false && document.querySelector("#login")?.hidden === true);
}
// As a person does: with the button, which loads the page again.
async function signOut(page) {
  await Promise.all([page.waitForEvent("load"), page.evaluate(() => { document.querySelector("#logout").click(); })]);
  await page.waitForFunction(() => document.querySelector("#login")?.hidden === false && document.querySelector("#app")?.hidden, null, { timeout: 8000 });
}
const snapshot = (page) => page.evaluate(() => { dispatchEvent(new Event("pagehide")); return localStorage.getItem("duomu.snap") || ""; });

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

// Where drafts cannot be stored, the page holds the only copy.
const storages = {
  "drafts stored": undefined,
  "no IndexedDB": (context) => context.addInitScript(() => Object.defineProperty(window, "indexedDB", { value: undefined })),
  "storage full": (context) => context.addInitScript((message) => {
    const full = () => { throw new DOMException(message, "QuotaExceededError"); };
    const put = IDBObjectStore.prototype.put;
    IDBObjectStore.prototype.put = function (...args) { return this.name.startsWith("draft") ? full() : put.apply(this, args); };
    Storage.prototype.setItem = full;
  }, STORAGE_FULL),
};
async function typeThenExpire(page, streams, account) {
  await page.evaluate(() => { globalThis.samePage = true; });
  await page.locator("#super-input").fill("not sent yet");
  await page.waitForTimeout(600); // past the draft's save delay
  account.signedIn = false;
  streams.at(-1).drop();
  await page.waitForFunction(() => !document.querySelector("#login").hidden && document.querySelector("#app").hidden);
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
      const { page, shown, account } = await open(t, { prepare: (context) => context.addInitScript(() => {
        const { keys } = CacheStorage.prototype;
        CacheStorage.prototype.keys = function () { return globalThis.holdClearing ? new Promise(() => {}) : keys.call(this); };
        addEventListener("storage", (e) => {
          if (e.key !== "duomu.account" || e.newValue || !globalThis.leaveBy) return;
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
      await other.reload({ waitUntil: "domcontentloaded" });
      await other.waitForFunction(() => document.querySelector("#app")?.hidden === false);
      await other.evaluate(() => { globalThis.holdClearing = true; });
      release();
      await other.waitForFunction(() => localStorage.getItem("test.left"), null, { timeout: 8000 });
      assert.equal(await other.evaluate(() => localStorage.getItem("test.left")), "stored none");
      if (way === "is closed") await page.close();
      else await shown("second account chat"); // by itself, though the other tab is still clearing up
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
