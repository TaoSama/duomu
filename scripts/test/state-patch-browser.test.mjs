// The page rebuilds the hub's state from patches (internal/duomu/sse_patch.go)
// and falls back to whole texts when one does not fit.
import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import http from "node:http";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";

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

const state = { ok: true, agents: [], shells: [], machines: [{ id: "hub", name: "hub", local: true, online: true }] };
const superOf = (...texts) => ({
  read: { id: `e${texts.length}`, latest: `e${texts.length}` },
  router: { status: "idle", fallback: null }, workers: [], pending: [], pinned: [], resource_alerts: [], queued: 0, settings: {}, sources: {}, timers: [],
  entries: texts.map((text, i) => ({ id: `e${i + 1}`, role: "collie", thread: "chat:main", text, at: new Date(1.7e12 + i * 6e4).toISOString() })),
});
// Keep the common start and end, insert the middle.
function patchOf(from, to, seq) {
  let a = 0, b = 0;
  while (a < Math.min(from.length, to.length) && from[a] === to[a]) a++;
  while (b < Math.min(from.length, to.length) - a && from.at(-1 - b) === to.at(-1 - b)) b++;
  return { seq, from: from.length, len: to.length, ops: [[0, a], to.slice(a, to.length - b), [from.length - b, from.length]] };
}

async function open(t) {
  const streams = [];
  let current = superOf("第一条 😀");
  const server = http.createServer(async (req, res) => {
    const url = new URL(req.url, "http://127.0.0.1");
    if (url.pathname === "/api/events") {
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
      stream.whole(current);
      streams.push(stream);
      return;
    }
    const json = { "/api/session": { ok: true }, "/api/state": state, "/api/super": current, "/api/super/settings": { policies: [], settings: {} }, "/api/hubs": { hubs: [] }, "/api/external": { sessions: [] }, "/api/ext": { extensions: [] }, "/api/super/aliases": { machines: [] }, "/api/models": { models: [], efforts: [] } };
    if (url.pathname.startsWith("/api/")) {
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify(json[url.pathname] ?? {}));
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
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", (err) => errors.push(err.message));
  t.after(() => assert.deepEqual(errors, []));
  await page.goto(`http://127.0.0.1:${server.address().port}/#/collie`, { waitUntil: "domcontentloaded" });
  const until = async (ok, what) => {
    for (const end = Date.now() + 8000; !ok(); await new Promise((r) => setTimeout(r, 20))) assert.ok(Date.now() < end, what);
  };
  const shown = (text) => page.locator("#super-thread", { hasText: text }).first().waitFor({ timeout: 8000 });
  await until(() => streams.length === 1, "the page follows the hub");
  await shown("第一条 😀");
  return { page, streams, until, shown };
}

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
