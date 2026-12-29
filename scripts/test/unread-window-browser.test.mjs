// Regression tests for main-chat unread windows when compact startup=1 (24 rows)
// or localStorage launch snapshots (80 rows) precede the full 200-row live stream.
import assert from "node:assert/strict";
import { createServer } from "node:http";
import { createRequire } from "node:module";
import { existsSync, readFileSync, statSync } from "node:fs";
import { extname, join, normalize } from "node:path";
import { fileURLToPath } from "node:url";
import { after, before, test } from "node:test";

const playwrightPath = process.env.COLLIE_TEST_PLAYWRIGHT;
const skip = !playwrightPath;
const webRoot = process.env.DUOMU_TEST_WEB_DIR || fileURLToPath(new URL("../../web/", import.meta.url));

const MIME = {
  ".html": "text/html; charset=utf-8",
  ".js": "text/javascript; charset=utf-8",
  ".css": "text/css; charset=utf-8",
  ".svg": "image/svg+xml",
  ".png": "image/png",
  ".woff2": "font/woff2",
  ".json": "application/json",
  ".webmanifest": "application/manifest+json",
};

const MOBILE = { viewport: { width: 390, height: 844 }, deviceScaleFactor: 2, isMobile: true, hasTouch: true };
const DESKTOP = { viewport: { width: 1280, height: 800 }, deviceScaleFactor: 1, isMobile: false, hasTouch: false };

function makeConversation({ readCount = 600, unreadTalk = 70, interleavedEvents = 0 } = {}) {
  const entries = [];
  const total = readCount + unreadTalk + interleavedEvents;
  const base = Date.now() - total * 60_000;
  let seq = 0;
  const push = (role, text, extra = {}) => {
    seq++;
    entries.push({
      id: "e" + seq,
      role,
      thread: "chat:main",
      text,
      at: new Date(base + seq * 60_000).toISOString(),
      ...extra,
    });
  };
  for (let i = 1; i <= readCount; i++) {
    push(i % 2 === 1 ? "user" : "collie", `read-msg-${i} body line for unread window layout`);
  }
  const readCursor = readCount;
  let eventsLeft = interleavedEvents;
  const interval = interleavedEvents > 0 ? Math.max(1, Math.floor(unreadTalk / interleavedEvents)) : 0;
  for (let i = 1; i <= unreadTalk; i++) {
    push(i % 2 === 1 ? "user" : "collie", `unread-msg-${i} body line for unread window layout`);
    if (eventsLeft > 0 && i % interval === 0) {
      push("event", `worker-step-${eventsLeft} completed`, { tone: "done", ref: "w1" });
      eventsLeft--;
    }
  }
  while (eventsLeft > 0) {
    push("event", `worker-step-${eventsLeft} completed`, { tone: "done", ref: "w1" });
    eventsLeft--;
  }
  return { entries, readCursor };
}

function startMockHub(initialEntries, initialReadCursor, { sseDelayMs = 80, fullSuperDelayMs = 80 } = {}) {
  const entries = [...initialEntries];
  let readCursor = initialReadCursor;
  const isTalk = (e) => !e.removed && (e.role === "user" || e.role === "collie");
  const entryNum = (id) => Number(String(id || "").match(/^e(\d+)$/)?.[1] || 0);
  const readObj = () => {
    let unread = 0, first = "", latest = readCursor > 0 ? "e" + readCursor : "";
    for (const e of entries) {
      if (!isTalk(e)) continue;
      const n = entryNum(e.id);
      if (n > readCursor) {
        unread++;
        if (!first) first = e.id;
        latest = e.id;
      }
    }
    return {
      id: readCursor > 0 ? "e" + readCursor : "",
      latest,
      first_unread: first,
      unread,
    };
  };
  const paneAgent = {
    pane_id: "pane-1",
    name: "worker-pane",
    kind: "claude",
    status: "idle",
    cwd: "/tmp/demo",
    machine: "",
  };
  const superSnap = (startup) => {
    let es = entries.slice(-200);
    let earlier = entries.length > 200;
    if (startup && es.length > 24) {
      es = es.slice(-24);
      earlier = true;
    }
    return {
      entries: es,
      earlier,
      read: readObj(),
      workers: [],
      pending: [],
      other_pending: [],
      pinned: [],
      inbox_pending: [],
      router: { status: "idle", kind: "claude", alive: true, used: 0 },
      topics: [],
      queued: 0,
      queued_router: 0,
      paused: false,
      workbench: false,
    };
  };
  const sseClients = new Set();
  const requests = [];
  const server = createServer((req, res) => {
    const url = new URL(req.url, "http://127.0.0.1");
    const p = url.pathname;
    if (p.startsWith("/api/")) {
      requests.push(p + url.search);
      if (p === "/api/events") {
        res.writeHead(200, {
          "content-type": "text/event-stream",
          "cache-control": "no-cache",
          connection: "keep-alive",
        });
        sseClients.add(res);
        res.write(`event: state\ndata: ${JSON.stringify({ ok: true, agents: [paneAgent], shells: [], machines: [] })}\n\n`);
        const tid = setTimeout(() => {
          if (!res.writableEnded) {
            res.write(`event: super\ndata: ${JSON.stringify(superSnap(false))}\n\n`);
          }
        }, sseDelayMs);
        req.on("close", () => { clearTimeout(tid); sseClients.delete(res); });
        return;
      }
      if (p.startsWith("/api/pane/") && p.endsWith("/events")) {
        res.writeHead(200, { "content-type": "text/event-stream", "cache-control": "no-cache", connection: "keep-alive" });
        sseClients.add(res);
        res.write(`event: chat\ndata: ${JSON.stringify({ messages: [{ kind: "assistant", text: "pane-1 ready" }] })}\n\n`);
        req.on("close", () => sseClients.delete(res));
        return;
      }
      const chunks = [];
      req.on("data", (c) => chunks.push(c));
      req.on("end", () => {
        res.setHeader("content-type", "application/json");
        if (p === "/api/session") return res.end(JSON.stringify({ ok: true, principal: "test" }));
        if (p === "/api/state") return res.end(JSON.stringify({ ok: true, agents: [paneAgent], shells: [], machines: [] }));
        if (p === "/api/super") {
          const isStartup = url.searchParams.get("startup") === "1";
          if (!isStartup && fullSuperDelayMs > 0) {
            setTimeout(() => res.end(JSON.stringify(superSnap(false))), fullSuperDelayMs);
            return;
          }
          return res.end(JSON.stringify(superSnap(isStartup)));
        }
        if (p === "/api/super/earlier") {
          const around = entryNum(url.searchParams.get("around"));
          const before = entryNum(url.searchParams.get("before"));
          const after = entryNum(url.searchParams.get("after"));
          let slice = [], more = false, newer = false;
          if (around > 0) {
            const idx = entries.findIndex((e) => entryNum(e.id) === around);
            if (idx >= 0) {
              const lo = Math.max(0, idx - 24);
              const hi = Math.min(entries.length, idx + 25);
              slice = entries.slice(lo, hi);
              more = lo > 0;
              newer = hi < entries.length;
            }
          } else if (after > 0) {
            const lo = entries.findIndex((e) => entryNum(e.id) > after);
            if (lo >= 0) {
              const hi = Math.min(entries.length, lo + 120);
              slice = entries.slice(lo, hi);
              newer = hi < entries.length;
            }
          } else if (before > 0) {
            const hi = entries.findIndex((e) => entryNum(e.id) >= before);
            const end = hi < 0 ? entries.length : hi;
            const lo = Math.max(0, end - 120);
            slice = entries.slice(lo, end);
            more = lo > 0;
          }
          return res.end(JSON.stringify({
            entries: slice,
            more,
            newer,
            before: slice[0]?.id || "",
            after: slice.at(-1)?.id || "",
          }));
        }
        if (p === "/api/super/read") {
          if (req.method === "POST") {
            try {
              const body = JSON.parse(Buffer.concat(chunks).toString("utf8") || "{}");
              const n = entryNum(body.id);
              if (n > readCursor) readCursor = n;
            } catch {}
          }
          return res.end(JSON.stringify(readObj()));
        }
        if (p === "/api/external") return res.end(JSON.stringify({ sessions: [] }));
        if (p === "/api/history") return res.end(JSON.stringify({ history: [] }));
        if (p === "/api/hubs") return res.end(JSON.stringify({ hubs: [] }));
        if (p === "/api/super/settings") return res.end(JSON.stringify({ settings: {} }));
        if (p === "/api/super/aliases") return res.end(JSON.stringify({ machines: [], aliases: [] }));
        if (p === "/api/super/prompt-history") return res.end(JSON.stringify({ items: [] }));
        if (p === "/api/bookmarks") return res.end(JSON.stringify({ bookmarks: [] }));
        if (p === "/api/ext/header-status") return res.end(JSON.stringify({ slots: [] }));
        return res.end(JSON.stringify({ ok: true }));
      });
      return;
    }
    const rel = decodeURIComponent(p.slice(1)) || "index.html";
    const file = normalize(join(webRoot, rel));
    if (!file.startsWith(webRoot) || !existsSync(file) || !statSync(file).isFile()) {
      res.statusCode = 404;
      return res.end("not found");
    }
    res.setHeader("content-type", MIME[extname(file)] || "application/octet-stream");
    res.end(readFileSync(file));
  });
  return new Promise((resolve) => {
    server.listen(0, "127.0.0.1", () => {
      resolve({
        url: `http://127.0.0.1:${server.address().port}`,
        requests,
        readObj,
        appendTalk(text, role = "collie", { push = true } = {}) {
          const id = "e" + (entryNum(entries.at(-1)?.id) + 1);
          const item = { id, role, thread: "chat:main", text, at: new Date().toISOString() };
          entries.push(item);
          if (push) {
            const payload = `event: super\ndata: ${JSON.stringify(superSnap(false))}\n\n`;
            for (const c of sseClients) if (!c.writableEnded) c.write(payload);
          }
          return item;
        },
        disconnectAll() {
          for (const c of sseClients) {
            if (!c.writableEnded) c.end();
          }
          sseClients.clear();
        },
        close: () => new Promise((r) => { for (const c of sseClients) c.end(); server.close(r); }),
      });
    });
  });
}

async function openContext(browser, t, device) {
  const ctx = await browser.newContext({
    ...device,
    serviceWorkers: "block",
    reducedMotion: "reduce",
    locale: "zh-CN",
  });
  t.after(() => ctx.close());
  const page = await ctx.newPage();
  const errors = [];
  page.on("pageerror", (err) => errors.push(err.message));
  return { ctx, page, errors };
}

async function chatState(page) {
  return page.evaluate(() => {
    const sc = document.querySelector("#super-thread")?.parentElement;
    const msgs = [...document.querySelectorAll("#super-thread .msg[data-id]")];
    const sep = document.querySelector("#super-unread-separator");
    const sr = sc ? sc.getBoundingClientRect() : { top: 0, bottom: 0 };
    const visibleIds = msgs
      .filter((el) => {
        const r = el.getBoundingClientRect();
        return r.bottom > sr.top && r.top < sr.bottom;
      })
      .map((el) => el.dataset.id);
    const sepTop = sep ? Math.round(sep.getBoundingClientRect().top - sr.top) : null;
    return {
      rows: msgs.length,
      firstId: msgs[0]?.dataset.id || "",
      lastId: msgs.at(-1)?.dataset.id || "",
      hasNewerBtn: !!document.querySelector("#super-thread [data-load-newer]"),
      hasUnreadSep: !!sep,
      sepTop,
      visibleIds,
      distBottom: sc ? Math.round(sc.scrollHeight - sc.scrollTop - sc.clientHeight) : -1,
      scrollTop: sc ? Math.round(sc.scrollTop) : -1,
    };
  });
}

async function saveSnapAndReload(page) {
  await page.evaluate(() => {
    Object.defineProperty(document, "hidden", { value: true, configurable: true });
    document.dispatchEvent(new Event("visibilitychange"));
  });
  await page.reload({ waitUntil: "load" });
}

let browser;
before(async () => {
  if (skip) return;
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await chromium.launch(options);
});
after(async () => { await browser?.close(); });

test("unread 0, 40, 70, 200 (and 200+events): cold open and warm reload always show latest while keeping unread anchor",
  { skip, timeout: 90000 }, async (t) => {
    const cases = [
      { label: "mobile-0", device: MOBILE, readCount: 300, unreadTalk: 0, interleavedEvents: 0 },
      { label: "mobile-40", device: MOBILE, readCount: 300, unreadTalk: 40, interleavedEvents: 0 },
      { label: "mobile-70", device: MOBILE, readCount: 600, unreadTalk: 70, interleavedEvents: 0 },
      { label: "desktop-70", device: DESKTOP, readCount: 600, unreadTalk: 70, interleavedEvents: 0 },
      { label: "mobile-200", device: MOBILE, readCount: 600, unreadTalk: 200, interleavedEvents: 0 },
      { label: "mobile-200+40ev", device: MOBILE, readCount: 600, unreadTalk: 200, interleavedEvents: 40 },
    ];
    for (const tc of cases) {
      const { entries, readCursor } = makeConversation(tc);
      const hub = await startMockHub(entries, readCursor, { sseDelayMs: 90, fullSuperDelayMs: 90 });
      t.after(() => hub.close());
      const { page, errors } = await openContext(browser, t, tc.device);
      const expectedLatest = hub.readObj().latest;
      const expectedAnchor = "e" + readCursor;

      // 1. First (cold) open via startup=1
      await page.goto(hub.url + "/#/collie", { waitUntil: "load" });
      await page.waitForFunction(
        (id) => document.querySelector("#super-thread .msg[data-id]:last-of-type")?.dataset.id === id ||
          [...document.querySelectorAll("#super-thread .msg[data-id]")].at(-1)?.dataset.id === id,
        expectedLatest,
        { timeout: 5000 },
      );
      await page.waitForTimeout(150);
      const cold = await chatState(page);
      assert.equal(cold.lastId, expectedLatest, `${tc.label} cold: latest message must be present`);
      assert.equal(cold.hasNewerBtn, false, `${tc.label} cold: must not stay stuck in a detached history window`);
      if (tc.unreadTalk === 0) {
        assert.ok(cold.distBottom <= 4, `${tc.label} cold: 0 unread should land at bottom (dist=${cold.distBottom})`);
      } else {
        assert.equal(cold.hasUnreadSep, true, `${tc.label} cold: unread separator must be rendered`);
        assert.ok(cold.visibleIds.includes(expectedAnchor) || cold.visibleIds.includes(hub.readObj().first_unread),
          `${tc.label} cold: should position at unread boundary (${expectedAnchor}), visible=${cold.visibleIds.slice(0, 6)}`);
      }

      // 2. Repeated (warm) open via localStorage snapshot
      await saveSnapAndReload(page);
      await page.waitForFunction(
        (id) => [...document.querySelectorAll("#super-thread .msg[data-id]")].at(-1)?.dataset.id === id,
        expectedLatest,
        { timeout: 5000 },
      );
      await page.waitForTimeout(150);
      const warm = await chatState(page);
      assert.equal(warm.lastId, expectedLatest, `${tc.label} warm reload: latest message must be present`);
      assert.equal(warm.hasNewerBtn, false, `${tc.label} warm reload: must not stay stuck in history window`);
      if (tc.unreadTalk === 0) {
        assert.ok(warm.distBottom <= 4, `${tc.label} warm reload: 0 unread should land at bottom`);
      } else {
        assert.ok(warm.visibleIds.includes(expectedAnchor) || warm.visibleIds.includes(hub.readObj().first_unread),
          `${tc.label} warm reload: should preserve unread positioning (${expectedAnchor}), visible=${warm.visibleIds.slice(0, 6)}`);
      }

      // 3. New live SSE message arrives right after open
      const liveMsg = hub.appendTalk(`live-after-${tc.label}`);
      await page.waitForFunction(
        (id) => [...document.querySelectorAll("#super-thread .msg[data-id]")].at(-1)?.dataset.id === id,
        liveMsg.id,
        { timeout: 3000 },
      );
      assert.deepEqual(errors, [], `${tc.label}: zero page errors`);
    }
  });

test("reading middle/unread messages: SSE live stitch & incoming messages never jump viewport or drop rows",
  { skip, timeout: 60000 }, async (t) => {
    const { entries, readCursor } = makeConversation({ readCount: 600, unreadTalk: 200 });
    const hub = await startMockHub(entries, readCursor, { sseDelayMs: 120 });
    t.after(() => hub.close());
    const { page, errors } = await openContext(browser, t, MOBILE);

    await page.goto(hub.url + "/#/collie", { waitUntil: "load" });
    // Wait until unread anchor e600 is rendered and positioned (before or after SSE).
    await page.waitForFunction(() => !!document.querySelector('#super-thread .msg[data-id="e600"]'), null, { timeout: 4000 });
    await page.waitForFunction(
      () => [...document.querySelectorAll("#super-thread .msg[data-id]")].at(-1)?.dataset.id === "e800",
      null,
      { timeout: 5000 },
    );
    await page.waitForTimeout(150);

    const anchorTopBefore = await page.evaluate(() => {
      const sc = document.querySelector("#super-thread").parentElement;
      const el = document.querySelector('#super-thread .msg[data-id="e600"]');
      return el ? el.getBoundingClientRect().top - sc.getBoundingClientRect().top : null;
    });
    assert.notEqual(anchorTopBefore, null, "e600 anchor should be in DOM");

    // Push 5 new messages so the 200-entry live window slides past e601..e605.
    let latest;
    for (let i = 1; i <= 5; i++) latest = hub.appendTalk(`incoming-while-reading-${i}`);
    await page.waitForFunction(
      (id) => [...document.querySelectorAll("#super-thread .msg[data-id]")].at(-1)?.dataset.id === id,
      latest.id,
      { timeout: 4000 },
    );
    await page.waitForTimeout(150);

    const after = await page.evaluate(() => {
      const sc = document.querySelector("#super-thread").parentElement;
      const el = document.querySelector('#super-thread .msg[data-id="e600"]');
      return {
        anchorTop: el ? el.getBoundingClientRect().top - sc.getBoundingClientRect().top : null,
        hasE601: !!document.querySelector('#super-thread .msg[data-id="e601"]'),
        hasE605: !!document.querySelector('#super-thread .msg[data-id="e605"]'),
      };
    });
    assert.equal(after.hasE601, true, "e601 must not disappear when live 200-entry window slides forward");
    assert.equal(after.hasE605, true, "e605 must not disappear when live 200-entry window slides forward");
    assert.ok(Math.abs(after.anchorTop - anchorTopBefore) <= 2,
      `reading anchor must not jump when new messages arrive (before=${anchorTopBefore}, after=${after.anchorTop})`);
    assert.deepEqual(errors, []);
  });

test("switching sessions, disconnect/reconnect, and deep history jump all behave correctly",
  { skip, timeout: 60000 }, async (t) => {
    const { entries, readCursor } = makeConversation({ readCount: 600, unreadTalk: 70 });
    const hub = await startMockHub(entries, readCursor, { sseDelayMs: 90 });
    t.after(() => hub.close());
    const { page, errors } = await openContext(browser, t, DESKTOP);

    await page.goto(hub.url + "/#/collie", { waitUntil: "load" });
    await page.waitForFunction(
      () => [...document.querySelectorAll("#super-thread .msg[data-id]")].at(-1)?.dataset.id === "e670",
      null,
      { timeout: 5000 },
    );

    // 1. Switch to a regular pane session, receive new messages while away, switch back.
    await page.evaluate(() => { location.hash = "#/p/pane-1"; });
    await page.waitForTimeout(250);
    const whileAway = hub.appendTalk("arrived-while-in-pane-session");
    await page.waitForTimeout(150);
    await page.evaluate(() => { location.hash = "#/collie"; });
    await page.waitForFunction(
      (id) => [...document.querySelectorAll("#super-thread .msg[data-id]")].at(-1)?.dataset.id === id,
      whileAway.id,
      { timeout: 4000 },
    );
    const afterSwitch = await chatState(page);
    assert.equal(afterSwitch.hasNewerBtn, false, "returning from pane session must remain live");

    // 2. Disconnect SSE, accumulate messages offline, reconnect.
    const topBeforeDrop = await page.evaluate(() => {
      const sc = document.querySelector("#super-thread").parentElement;
      const el = document.querySelector('#super-thread .msg[data-id="e600"]');
      return el ? el.getBoundingClientRect().top - sc.getBoundingClientRect().top : null;
    });
    hub.disconnectAll();
    let offlineLatest;
    for (let i = 1; i <= 10; i++) offlineLatest = hub.appendTalk(`offline-msg-${i}`, "collie", { push: false });
    // Trigger browser reconnect immediately (same as online/focus recovery).
    await page.evaluate(() => window.dispatchEvent(new Event("online")));
    await page.waitForFunction(
      (id) => [...document.querySelectorAll("#super-thread .msg[data-id]")].at(-1)?.dataset.id === id,
      offlineLatest.id,
      { timeout: 5000 },
    );
    await page.waitForTimeout(150);
    const afterReconnect = await chatState(page);
    assert.equal(afterReconnect.hasNewerBtn, false, "reconnecting must keep live window joined");
    const topAfterReconnect = await page.evaluate(() => {
      const sc = document.querySelector("#super-thread").parentElement;
      const el = document.querySelector('#super-thread .msg[data-id="e600"]');
      return el ? el.getBoundingClientRect().top - sc.getBoundingClientRect().top : null;
    });
    assert.ok(Math.abs(topAfterReconnect - topBeforeDrop) <= 2,
      `reconnect must not jump while reading unread anchor (before=${topBeforeDrop}, after=${topAfterReconnect})`);

    // 3. Deep history jump (#/collie?entry=e10) must stay a bounded history window (not auto-bridged).
    await page.evaluate(() => { location.hash = "#/collie?entry=e10"; });
    await page.waitForFunction(
      () => !!document.querySelector('#super-thread .msg[data-id="e10"]') &&
        !!document.querySelector("#super-thread [data-load-newer]"),
      null,
      { timeout: 4000 },
    );
    hub.appendTalk("live-while-reading-deep-history");
    await page.waitForTimeout(250);
    const deep = await chatState(page);
    assert.equal(deep.hasNewerBtn, true, "deep history jump must stay bounded with load-newer control");
    assert.ok(deep.rows <= 60, `deep history jump must stay bounded (got ${deep.rows} rows)`);
    assert.deepEqual(errors, []);
  });
