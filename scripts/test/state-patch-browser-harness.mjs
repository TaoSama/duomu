// Shared browser harness for state-patch browser tests.
import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import http from "node:http";
import { createRequire } from "node:module";
import { after, before } from "node:test";
import { fileURLToPath } from "node:url";
import { pageWithScripts } from "./inline-scripts.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);
const webRoot = new URL("../../web/", import.meta.url);
const MIME = { html: "text/html; charset=utf-8", js: "text/javascript; charset=utf-8", css: "text/css; charset=utf-8", svg: "image/svg+xml", png: "image/png" };


export function createStatePatchHarness() {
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
        const body = file === "index.html" ? pageWithScripts(fileURLToPath(webRoot)) : await readFile(new URL(file, webRoot));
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

  return { superOf, patchOf, otherHub, STORAGE_FULL, open, signOutElsewhere, signIn, signOut, snapshot, storages, typeThenExpire };
}
