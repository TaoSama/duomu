// Regression tests for main-chat unread windows when compact startup=1 (24 rows)
// or localStorage launch snapshots (80 rows) precede the full 200-row live stream.
import assert from "node:assert/strict";
import { createServer } from "node:http";
import { createRequire } from "node:module";
import { existsSync, readFileSync, statSync } from "node:fs";
import { extname, join, normalize } from "node:path";
import { fileURLToPath } from "node:url";
import { after, before, test } from "node:test";
import { pageWithScripts } from "./inline-scripts.mjs";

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

function startMockHub(initialEntries, initialReadCursor, { sseDelayMs = 80, fullSuperDelayMs = 80, failAround = false, hangAround = false, aroundDelayMs = 0 } = {}) {
  let shouldFailAround = !!failAround;
  let shouldHangAround = !!hangAround;
  let delayAroundMs = aroundDelayMs;
  const pendingAround = new Set();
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
            if (shouldHangAround) {
              pendingAround.add(res);
              res.on("close", () => pendingAround.delete(res));
              return;
            }
            if (shouldFailAround) {
              res.statusCode = 502;
              return res.end(JSON.stringify({ error: "bad gateway" }));
            }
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
          const reply = JSON.stringify({
            entries: slice,
            more,
            newer,
            before: slice[0]?.id || "",
            after: slice.at(-1)?.id || "",
          });
          if (around > 0 && delayAroundMs > 0) {
            setTimeout(() => { if (!res.writableEnded) res.end(reply); }, delayAroundMs);
            return;
          }
          return res.end(reply);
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
        if (p === "/api/super/say") {
          const body = JSON.parse(Buffer.concat(chunks).toString("utf8") || "{}");
          const item = {
            id: "e" + (entryNum(entries.at(-1)?.id) + 1),
            role: "user",
            thread: "chat:main",
            text: body.text || "sent",
            client_id: body.client_id || "",
            at: new Date().toISOString(),
          };
          entries.push(item);
          const payload = `event: super\ndata: ${JSON.stringify(superSnap(false))}\n\n`;
          for (const c of sseClients) if (!c.writableEnded) c.write(payload);
          return res.end(JSON.stringify({ entry: item.id, trigger: "t1" }));
        }
        if (p === "/api/super/decision") {
          const id = url.searchParams.get("id") || "";
          return res.end(JSON.stringify({ kind: "opt", status: "open", id }));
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
    res.end(rel === "index.html" ? pageWithScripts(webRoot) : readFileSync(file));
  });
  return new Promise((resolve) => {
    server.listen(0, "127.0.0.1", () => {
      resolve({
        url: `http://127.0.0.1:${server.address().port}`,
        requests,
        readObj,
        setFailAround(v) { shouldFailAround = !!v; },
        setHangAround(v) { shouldHangAround = !!v; },
        pendingAroundCount: () => pendingAround.size,
        markReadElsewhere(id) {
          const n = entryNum(id);
          if (n > readCursor) readCursor = n;
          const payload = `event: super\ndata: ${JSON.stringify(superSnap(false))}\n\n`;
          for (const c of sseClients) if (!c.writableEnded) c.write(payload);
        },
        appendTalk(text, role = "collie", { push = true, markRead = false } = {}) {
          const id = "e" + (entryNum(entries.at(-1)?.id) + 1);
          const item = { id, role, thread: "chat:main", text, at: new Date().toISOString() };
          entries.push(item);
          if (markRead) readCursor = entryNum(id);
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
        close: () => new Promise((r) => { for (const c of pendingAround) c.end(); pendingAround.clear(); for (const c of sseClients) c.end(); server.closeAllConnections?.(); server.close(r); }),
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

// The first paint (startup rows or the saved snapshot) already ends at the latest message, then
// the window around the read boundary replaces it until live data arrives and the rows between are
// loaded. Only a list holding both ends, with neither the load-newer button nor its loading line
// left below, is the finished one.
async function waitForUnreadToLatest(page, anchorId, latestId, label) {
  await page.waitForFunction(
    ([anchor, latest]) => {
      const ids = [...document.querySelectorAll("#super-thread .msg[data-id]")].map((el) => el.dataset.id);
      return ids.at(-1) === latest && ids.includes(anchor) && !document.querySelector("#super-thread .newer-row");
    },
    [anchorId, latestId],
    { timeout: 5000 },
  ).catch(async (err) => {
    const { firstId, lastId, hasNewerBtn } = await chatState(page);
    throw new Error(`${label}: list never filled from ${anchorId} to ${latestId}, stuck at ${firstId}..${lastId}, load-newer=${hasNewerBtn}, loading=${await newerLoading(page)}`, { cause: err });
  });
}

function newerLoading(page) {
  return page.evaluate(() => !!document.querySelector('#super-thread .newer-row[role="status"]'));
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
      await page.goto(hub.url + "/#/duomu", { waitUntil: "load" });
      await waitForUnreadToLatest(page, expectedAnchor, expectedLatest, `${tc.label} cold`);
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
      await waitForUnreadToLatest(page, expectedAnchor, expectedLatest, `${tc.label} warm reload`);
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

    await page.goto(hub.url + "/#/duomu", { waitUntil: "load" });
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

    await page.goto(hub.url + "/#/duomu", { waitUntil: "load" });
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
    await page.evaluate(() => { location.hash = "#/duomu"; });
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

    // 3. Deep history jump (#/duomu?entry=e10) must stay a bounded history window (not auto-bridged).
    await page.evaluate(() => { location.hash = "#/duomu?entry=e10"; });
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

async function domContiguity(page) {
  return page.evaluate(() => {
    const sc = document.querySelector("#super-thread")?.parentElement;
    const msgs = [...document.querySelectorAll("#super-thread .msg[data-id]")];
    const nums = msgs.map((el) => Number(String(el.dataset.id || "").slice(1)));
    const gaps = [];
    const dups = [];
    for (let i = 1; i < nums.length; i++) {
      if (nums[i] === nums[i - 1]) dups.push(nums[i]);
      else if (nums[i] !== nums[i - 1] + 1) gaps.push([nums[i - 1], nums[i]]);
    }
    const sr = sc ? sc.getBoundingClientRect() : { top: 0, bottom: 0 };
    const visibleIds = msgs
      .filter((el) => {
        const r = el.getBoundingClientRect();
        return r.bottom > sr.top && r.top < sr.bottom;
      })
      .map((el) => el.dataset.id);
    return {
      count: nums.length,
      first: nums[0] || 0,
      last: nums.at(-1) || 0,
      gaps,
      dups,
      hasNewerBtn: !!document.querySelector("#super-thread [data-load-newer]"),
      visibleIds,
      distBottom: sc ? Math.round(sc.scrollHeight - sc.scrollTop - sc.clientHeight) : -1,
    };
  });
}

test("P1-1: leaving 120 unread, closing page, adding 300/400 messages, and reopening never creates a silent gap",
  { skip, timeout: 90000 }, async (t) => {
    for (const tc of [
      { label: "mobile-120+300", device: MOBILE, addWhileClosed: 300 },
      { label: "desktop-120+300", device: DESKTOP, addWhileClosed: 300 },
      { label: "mobile-120+400", device: MOBILE, addWhileClosed: 400 },
    ]) {
      const { entries, readCursor } = makeConversation({ readCount: 700, unreadTalk: 120 });
      const hub = await startMockHub(entries, readCursor, { sseDelayMs: 80, fullSuperDelayMs: 40 });
      t.after(() => hub.close());
      const { page, errors } = await openContext(browser, t, tc.device);

      await page.goto(hub.url + "/#/duomu", { waitUntil: "load" });
      await waitForUnreadToLatest(page, "e700", "e820", `${tc.label} before closing`);
      await page.waitForTimeout(150);

      // Save launch snapshot (simulates closing the page with 120 unread)
      await page.evaluate(() => {
        Object.defineProperty(document, "hidden", { value: true, configurable: true });
        document.dispatchEvent(new Event("visibilitychange"));
      });

      // Accumulate 300 or 400 new messages while page is closed
      let latest;
      for (let i = 1; i <= tc.addWhileClosed; i++) {
        latest = hub.appendTalk(`closed-msg-${i}`, i % 2 === 1 ? "user" : "collie", { push: false });
      }
      const latestNum = Number(latest.id.slice(1));

      await page.reload({ waitUntil: "load" });
      // Pages are filled in by themselves once live data is there, up to a limit. Until then the
      // button shows for a moment too, so only a list that still has it after 5 seconds has stopped.
      await waitForUnreadToLatest(page, "e700", latest.id, tc.label).catch(async (err) => {
        if (err.cause?.name !== "TimeoutError" || !(await domContiguity(page)).hasNewerBtn) throw err;
      });
      await page.waitForTimeout(150);
      const st = await domContiguity(page);
      assert.deepEqual(st.gaps, [], `${tc.label}: DOM must have zero silent gaps (got ${JSON.stringify(st.gaps)})`);
      assert.equal(await newerLoading(page), false, `${tc.label}: no loading line left below the list`);
      assert.deepEqual(st.dups, [], `${tc.label}: DOM must have zero duplicate entries`);
      if (st.last < latestNum) {
        assert.equal(st.hasNewerBtn, true, `${tc.label}: stopped before ${latest.id} (at e${st.last}) so load-newer button must be visible`);
        // Clicking "load newer" must bridge the remaining gap cleanly without silent holes
        for (let clicks = 0; clicks < 4; clicks++) {
          const cur = await domContiguity(page);
          assert.deepEqual(cur.gaps, [], `${tc.label} click ${clicks}: zero silent gaps`);
          if (cur.last === latestNum && !cur.hasNewerBtn) break;
          await page.evaluate(() => document.querySelector("#super-thread [data-load-newer]")?.click());
          await page.waitForTimeout(350);
        }
        const afterClick = await domContiguity(page);
        assert.deepEqual(afterClick.gaps, [], `${tc.label}: zero silent gaps after clicking load-newer`);
        assert.equal(afterClick.last, latestNum, `${tc.label}: clicking load-newer reaches latest ${latest.id}`);
        assert.equal(afterClick.hasNewerBtn, false, `${tc.label}: joined live after bridging`);
        assert.equal(await newerLoading(page), false, `${tc.label}: no loading line left after clicking load-newer`);
      } else {
        assert.equal(st.last, latestNum, `${tc.label}: bridged to latest ${latest.id}`);
        assert.equal(st.hasNewerBtn, false, `${tc.label}: no leftover load-newer button once joined`);
      }
      assert.equal(hub.readObj().id, "e700", `${tc.label}: persisted read cursor must not advance past e700`);
      assert.ok(st.visibleIds.includes("e700") || st.visibleIds.includes("e701"),
        `${tc.label}: viewport must stay at unread boundary e700/e701, got ${st.visibleIds.slice(0, 6)}`);
      assert.deepEqual(errors, [], `${tc.label}: zero page errors`);
    }
  });

test("P1-2: disconnect with >200 new messages keeps reading position, shows load-newer button, and never advances read cursor",
  { skip, timeout: 90000 }, async (t) => {
    for (const tc of [
      { label: "mobile-70+260", device: MOBILE, unreadTalk: 70, offlineAdd: 260 },
      { label: "mobile-70+210", device: MOBILE, unreadTalk: 70, offlineAdd: 210 },
      { label: "desktop-70+260", device: DESKTOP, unreadTalk: 70, offlineAdd: 260 },
      { label: "mobile-200+260-with-older", device: MOBILE, unreadTalk: 200, offlineAdd: 260 },
    ]) {
      const { entries, readCursor } = makeConversation({ readCount: 700, unreadTalk: tc.unreadTalk });
      const hub = await startMockHub(entries, readCursor, { sseDelayMs: 80 });
      t.after(() => hub.close());
      const { page, errors } = await openContext(browser, t, tc.device);
      const initLatest = hub.readObj().latest;

      await page.goto(hub.url + "/#/duomu", { waitUntil: "load" });
      await waitForUnreadToLatest(page, "e700", initLatest, tc.label);
      await page.waitForTimeout(200);

      const topBefore = await page.evaluate(() => {
        const sc = document.querySelector("#super-thread").parentElement;
        const el = document.querySelector('#super-thread .msg[data-id="e700"]');
        return el ? el.getBoundingClientRect().top - sc.getBoundingClientRect().top : null;
      });
      assert.notEqual(topBefore, null, `${tc.label}: e700 must be rendered before disconnect`);

      // Disconnect SSE, add >200 messages while offline, then reconnect
      hub.disconnectAll();
      let latest;
      for (let i = 1; i <= tc.offlineAdd; i++) {
        latest = hub.appendTalk(`offline-burst-${i}`, i % 2 === 1 ? "user" : "collie", { push: false });
      }
      const latestNum = Number(latest.id.slice(1));
      await page.evaluate(() => window.dispatchEvent(new Event("online")));
      await page.waitForFunction(() => !!document.querySelector("#super-thread [data-load-newer]"), null, { timeout: 5000 });
      await page.waitForTimeout(150);

      const afterReconnect = await domContiguity(page);
      assert.deepEqual(afterReconnect.gaps, [], `${tc.label}: zero silent gaps after >200 reconnect`);
      assert.equal(afterReconnect.hasNewerBtn, true, `${tc.label}: detached window must expose load-newer button at gap`);
      assert.ok(afterReconnect.visibleIds.includes("e700") || afterReconnect.visibleIds.includes("e701"),
        `${tc.label}: viewport must NOT jump to tail after >200 reconnect (visible=${afterReconnect.visibleIds.slice(0, 6)})`);
      const topAfter = await page.evaluate(() => {
        const sc = document.querySelector("#super-thread").parentElement;
        const el = document.querySelector('#super-thread .msg[data-id="e700"]');
        return el ? el.getBoundingClientRect().top - sc.getBoundingClientRect().top : null;
      });
      assert.notEqual(topAfter, null, `${tc.label}: e700 must still be in DOM after >200 reconnect`);
      assert.ok(Math.abs(topAfter - topBefore) <= 2,
        `${tc.label}: e700 anchor must not move on reconnect (before=${topBefore}, after=${topAfter})`);
      assert.equal(hub.readObj().id, "e700", `${tc.label}: read cursor must stay at e700`);
      assert.equal(hub.readObj().unread, tc.unreadTalk + tc.offlineAdd,
        `${tc.label}: all ${tc.unreadTalk + tc.offlineAdd} unreads must remain intact`);

      // Clicking "load newer" must bridge the gap smoothly to latest without moving e700 or advancing read cursor
      for (let clicks = 0; clicks < 4; clicks++) {
        const cur = await domContiguity(page);
        assert.deepEqual(cur.gaps, [], `${tc.label} bridge click ${clicks}: zero silent gaps`);
        if (cur.last === latestNum && !cur.hasNewerBtn) break;
        await page.evaluate(() => document.querySelector("#super-thread [data-load-newer]")?.click());
        await page.waitForTimeout(350);
      }
      const afterBridge = await domContiguity(page);
      assert.deepEqual(afterBridge.gaps, [], `${tc.label}: zero silent gaps after bridging`);
      assert.equal(afterBridge.last, latestNum, `${tc.label}: reaches latest ${latest.id} after load-newer`);
      assert.equal(afterBridge.hasNewerBtn, false, `${tc.label}: load-newer button disappears once joined`);
      assert.equal(hub.readObj().id, "e700", `${tc.label}: read cursor must stay at e700 after bridging`);
      assert.deepEqual(errors, [], `${tc.label}: zero page errors`);
    }
  });

test("switching principal in the same page without reload clears prior user's main-chat messages",
  { skip, timeout: 60000 }, async (t) => {
    const alice = makeConversation({ readCount: 300, unreadTalk: 70 });
    const bob = makeConversation({ readCount: 5, unreadTalk: 2 });
    for (const e of alice.entries) e.text = `ALICE-SECRET-${e.id}`;
    for (const e of bob.entries) e.text = `BOB-ONLY-${e.id}`;
    let activePrincipal = "alice";
    let authed = true;
    const active = () => (activePrincipal === "alice" ? alice : bob);
    const num = (id) => Number(String(id || "").match(/^e(\d+)$/)?.[1] || 0);
    const readObj = () => {
      const { entries, readCursor } = active();
      const unread = Math.max(0, entries.length - readCursor);
      return {
        id: readCursor > 0 ? "e" + readCursor : "",
        latest: entries.at(-1)?.id || "",
        first_unread: unread > 0 ? "e" + (readCursor + 1) : "",
        unread,
      };
    };
    const superSnap = (startup) => {
      const { entries } = active();
      let es = entries.slice(-200);
      let earlier = entries.length > 200;
      if (startup && es.length > 24) { es = es.slice(-24); earlier = true; }
      return {
        entries: es, earlier, read: readObj(),
        workers: [], pending: [], other_pending: [], pinned: [], inbox_pending: [],
        router: { status: "idle", kind: "claude", alive: true, used: 0 },
        topics: [], queued: 0, queued_router: 0, paused: false, workbench: false,
      };
    };
    const sse = new Set();
    const server = createServer((req, res) => {
      const url = new URL(req.url, "http://127.0.0.1");
      const p = url.pathname;
      if (p.startsWith("/api/")) {
        if (p === "/api/login") {
          const chunks = [];
          req.on("data", (c) => chunks.push(c));
          req.on("end", () => {
            const body = JSON.parse(Buffer.concat(chunks).toString("utf8") || "{}");
            activePrincipal = body.token === "bob-token" ? "bob" : "alice";
            authed = true;
            res.setHeader("content-type", "application/json");
            res.end(JSON.stringify({ ok: true }));
          });
          return;
        }
        if (!authed) {
          res.statusCode = 401;
          res.setHeader("content-type", "application/json");
          return res.end(JSON.stringify({ error: "unauthorized" }));
        }
        if (p === "/api/events") {
          res.writeHead(200, { "content-type": "text/event-stream", "cache-control": "no-cache", connection: "keep-alive" });
          sse.add(res);
          res.write(`event: state\ndata: ${JSON.stringify({ ok: true, agents: [], shells: [], machines: [] })}\n\n`);
          const tid = setTimeout(() => { if (!res.writableEnded) res.write(`event: super\ndata: ${JSON.stringify(superSnap(false))}\n\n`); }, 40);
          req.on("close", () => { clearTimeout(tid); sse.delete(res); });
          return;
        }
        res.setHeader("content-type", "application/json");
        if (p === "/api/session") return res.end(JSON.stringify({ ok: true, principal: activePrincipal, account: activePrincipal }));
        if (p === "/api/state") return res.end(JSON.stringify({ ok: true, agents: [], shells: [], machines: [] }));
        if (p === "/api/super") return res.end(JSON.stringify(superSnap(url.searchParams.get("startup") === "1")));
        if (p === "/api/super/earlier") {
          const { entries } = active();
          const around = num(url.searchParams.get("around"));
          const idx = entries.findIndex((e) => num(e.id) === around);
          const lo = Math.max(0, idx - 24), hi = Math.min(entries.length, idx + 25);
          const slice = idx >= 0 ? entries.slice(lo, hi) : [];
          return res.end(JSON.stringify({ entries: slice, more: lo > 0, newer: hi < entries.length, before: slice[0]?.id || "", after: slice.at(-1)?.id || "" }));
        }
        return res.end(JSON.stringify({ ok: true, sessions: [], history: [], hubs: [], settings: {}, machines: [], aliases: [], items: [], bookmarks: [], slots: [] }));
      }
      const rel = decodeURIComponent(p.slice(1)) || "index.html";
      const file = normalize(join(webRoot, rel));
      res.setHeader("content-type", MIME[extname(file)] || "application/octet-stream");
      res.end(rel === "index.html" ? pageWithScripts(webRoot) : readFileSync(file));
    });
    await new Promise((r) => server.listen(0, "127.0.0.1", r));
    t.after(() => new Promise((r) => { for (const c of sse) c.end(); server.closeAllConnections?.(); server.close(r); }));
    const url = `http://127.0.0.1:${server.address().port}`;
    const { page, errors } = await openContext(browser, t, DESKTOP);

    // 1. Alice opens main chat and loads a deep history window.
    await page.goto(url + "/#/duomu", { waitUntil: "load" });
    await page.waitForFunction(() => document.body.textContent.includes("ALICE-SECRET-e370"), null, { timeout: 5000 });
    await page.evaluate(() => { location.hash = "#/duomu?entry=e10"; });
    await page.waitForFunction(() => document.body.textContent.includes("ALICE-SECRET-e10"), null, { timeout: 4000 });

    // 2. Session expires (401) -> login form appears in the same page without reload.
    authed = false;
    for (const c of sse) c.end();
    sse.clear();
    await page.evaluate(() => { fetch("/api/session"); });
    await page.waitForFunction(() => {
      const el = document.querySelector("#login");
      return el && !el.hidden;
    }, null, { timeout: 5000 });

    // 3. Bob signs in on the same page (account switch clears/reloads Alice's state).
    await page.fill("#login-token", "bob-token");
    await page.click('#login-form button[type="submit"]');
    await page.waitForFunction(() => !!document.body?.textContent?.includes("BOB-ONLY-e7"), null, { timeout: 8000 });
    await page.waitForTimeout(200);
    const bodyText = await page.evaluate(() => document.querySelector("#super-thread")?.textContent || "");
    assert.ok(bodyText.includes("BOB-ONLY-e7"), "Bob's messages must be displayed");
    assert.equal(bodyText.includes("ALICE-SECRET"), false, "Alice's history/live messages must NOT remain after switching to Bob");
    assert.deepEqual(errors, []);
  });

test("R2 matrix: at-bottom / scrolled-up / had-unread x +190/+210 on mobile and desktop",
  { skip, timeout: 120000 }, async (t) => {
    const devices = [
      { name: "mobile", cfg: MOBILE },
      { name: "desktop", cfg: DESKTOP },
    ];
    const bursts = [190, 210]; // either side of the 200 the live window holds
    const modes = ["bottom", "scrolled-up", "had-unread"];

    for (const dev of devices) {
      for (const mode of modes) {
        for (const burst of bursts) {
          const label = `${dev.name}-${mode}-+${burst}`;
          const initUnread = mode === "had-unread" ? 70 : 0;
          const { entries, readCursor } = makeConversation({ readCount: 700, unreadTalk: initUnread });
          const hub = await startMockHub(entries, readCursor, { sseDelayMs: 40, fullSuperDelayMs: 40 });
          const { ctx, page, errors } = await openContext(browser, t, dev.cfg);
          const initLatest = hub.readObj().latest;

          try {
            await page.goto(hub.url + "/#/duomu", { waitUntil: "load" });
            // The first 24 rows already end at the latest message; e600 comes with the live 200.
            await waitForUnreadToLatest(page, mode === "had-unread" ? "e700" : "e600", initLatest, label);
            await page.waitForTimeout(100);

            let anchorId = "e700";
            if (mode === "bottom") {
              const st = await chatState(page);
              assert.ok(st.distBottom <= 4, `${label}: expected to start at bottom (dist=${st.distBottom})`);
              assert.equal(hub.readObj().unread, 0, `${label}: expected 0 unread before disconnect`);
            } else if (mode === "scrolled-up") {
              anchorId = "e600";
              await page.evaluate(() => {
                const sc = document.querySelector("#super-thread").parentElement;
                const el = document.querySelector('#super-thread .msg[data-id="e600"]');
                if (sc && el) {
                  sc.scrollTop += el.getBoundingClientRect().top - sc.getBoundingClientRect().top - 40;
                  sc.dispatchEvent(new Event("scroll"));
                }
              });
              // Let mainChatScroll's 200ms idle timer settle into reading-anchored mode.
              await page.waitForTimeout(260);
            }

            const anchorTopBefore = mode === "bottom" ? null : await page.evaluate((id) => {
              const sc = document.querySelector("#super-thread").parentElement;
              const el = document.querySelector(`#super-thread .msg[data-id="${id}"]`);
              return el ? el.getBoundingClientRect().top - sc.getBoundingClientRect().top : null;
            }, anchorId);
            if (mode !== "bottom") {
              assert.notEqual(anchorTopBefore, null, `${label}: anchor ${anchorId} must be rendered before disconnect`);
            }

            // Disconnect SSE, accumulate `burst` messages, reconnect.
            hub.disconnectAll();
            let latest;
            for (let i = 1; i <= burst; i++) {
              latest = hub.appendTalk(`${label}-msg-${i}`, i % 2 === 1 ? "user" : "collie", { push: false });
            }
            const latestNum = Number(latest.id.slice(1));
            await page.evaluate(() => window.dispatchEvent(new Event("online")));

            if (mode === "bottom") {
              // At bottom with 0 unread before disconnect: MUST follow to latest for ALL burst sizes (including >200).
              await page.waitForFunction(
                (id) => [...document.querySelectorAll("#super-thread .msg[data-id]")].at(-1)?.dataset.id === id &&
                  !document.querySelector("#super-thread [data-load-newer]"),
                latest.id,
                { timeout: 4000 },
              );
              await page.waitForFunction(() => {
                const sc = document.querySelector("#super-thread")?.parentElement;
                return !!sc && Math.round(sc.scrollHeight - sc.scrollTop - sc.clientHeight) <= 4;
              }, null, { timeout: 3000 });
              // Wait briefly for POST /api/super/read to commit.
              await page.waitForTimeout(120);
              const after = await domContiguity(page);
              assert.deepEqual(after.gaps, [], `${label}: zero silent gaps`);
              assert.equal(after.last, latestNum, `${label}: must show latest ${latest.id}`);
              assert.equal(after.hasNewerBtn, false, `${label}: must not detach into historyWindow`);
              assert.ok(after.distBottom <= 4, `${label}: must stay at bottom (dist=${after.distBottom})`);
              assert.equal(hub.readObj().id, latest.id, `${label}: read cursor must advance to ${latest.id}`);
              assert.equal(hub.readObj().unread, 0, `${label}: unread count must be 0 after following to latest`);

              // Subsequent live message MUST appear automatically and advance read cursor.
              const followUp = hub.appendTalk(`${label}-followup`);
              await page.waitForFunction(
                (id) => [...document.querySelectorAll("#super-thread .msg[data-id]")].at(-1)?.dataset.id === id,
                followUp.id,
                { timeout: 3000 },
              );
              await page.waitForTimeout(120);
              assert.equal(hub.readObj().id, followUp.id, `${label}: read cursor must follow subsequent live message`);
              assert.equal(hub.readObj().unread, 0, `${label}: unread must remain 0 after follow-up`);
            } else {
              // Scrolled up or already had unread: preserve reading anchor & read cursor.
              if (burst <= 190) {
                await page.waitForFunction(
                  (id) => [...document.querySelectorAll("#super-thread .msg[data-id]")].at(-1)?.dataset.id === id,
                  latest.id,
                  { timeout: 4000 },
                );
              } else {
                await page.waitForFunction(
                  () => !!document.querySelector("#super-thread [data-load-newer]"),
                  null,
                  { timeout: 4000 },
                );
              }
              await page.waitForTimeout(120);
              const after = await domContiguity(page);
              assert.deepEqual(after.gaps, [], `${label}: zero silent gaps`);
              assert.equal(after.hasNewerBtn, burst > 200,
                `${label}: hasNewerBtn must be ${burst > 200} (got ${after.hasNewerBtn})`);
              const anchorTopAfter = await page.evaluate((id) => {
                const sc = document.querySelector("#super-thread").parentElement;
                const el = document.querySelector(`#super-thread .msg[data-id="${id}"]`);
                return el ? el.getBoundingClientRect().top - sc.getBoundingClientRect().top : null;
              }, anchorId);
              assert.notEqual(anchorTopAfter, null, `${label}: anchor ${anchorId} must remain in DOM`);
              assert.ok(Math.abs(anchorTopAfter - anchorTopBefore) <= 2,
                `${label}: anchor ${anchorId} must not jump (before=${anchorTopBefore}, after=${anchorTopAfter})`);
              assert.equal(hub.readObj().id, "e700", `${label}: read cursor must stay at e700`);
              assert.equal(hub.readObj().unread, initUnread + burst,
                `${label}: unread count must stay ${initUnread + burst}`);
            }
            assert.deepEqual(errors, [], `${label}: zero page errors`);
          } finally {
            await ctx.close();
            await hub.close();
          }
        }
      }
    }
  });

test("R2 self-check: background/lock-screen return and reload/reopen use pre-snapshot state consistently",
  { skip, timeout: 90000 }, async (t) => {
    // 1. Background / screen lock -> SSE disconnects -> +260 messages -> return via visibilitychange
    for (const dev of [{ name: "mobile", cfg: MOBILE }, { name: "desktop", cfg: DESKTOP }]) {
      const { entries, readCursor } = makeConversation({ readCount: 700, unreadTalk: 0 });
      const hub = await startMockHub(entries, readCursor, { sseDelayMs: 40, fullSuperDelayMs: 40 });
      const { ctx, page, errors } = await openContext(browser, t, dev.cfg);
      try {
        await page.goto(hub.url + "/#/duomu", { waitUntil: "load" });
        await page.waitForFunction(
          () => [...document.querySelectorAll("#super-thread .msg[data-id]")].at(-1)?.dataset.id === "e700",
          null,
          { timeout: 5000 },
        );
        await page.waitForTimeout(100);

        // Hide page (background / screen lock) and drop SSE.
        await page.evaluate(() => {
          Object.defineProperty(document, "hidden", { value: true, configurable: true });
          document.dispatchEvent(new Event("visibilitychange"));
        });
        hub.disconnectAll();
        let latest;
        for (let i = 1; i <= 260; i++) {
          latest = hub.appendTalk(`bg-return-${dev.name}-${i}`, i % 2 === 1 ? "user" : "collie", { push: false });
        }
        // Return to foreground: visibilitychange reconnects the dead SSE stream.
        await page.evaluate(() => {
          Object.defineProperty(document, "hidden", { value: false, configurable: true });
          document.dispatchEvent(new Event("visibilitychange"));
        });
        await page.waitForFunction(
          (id) => [...document.querySelectorAll("#super-thread .msg[data-id]")].at(-1)?.dataset.id === id &&
            !document.querySelector("#super-thread [data-load-newer]"),
          latest.id,
          { timeout: 5000 },
        );
        await page.waitForTimeout(120);
        const st = await domContiguity(page);
        assert.deepEqual(st.gaps, [], `bg-return-${dev.name}: zero gaps`);
        assert.ok(st.distBottom <= 4, `bg-return-${dev.name}: at bottom after return (dist=${st.distBottom})`);
        assert.equal(hub.readObj().id, latest.id, `bg-return-${dev.name}: read cursor caught up`);

        const liveNext = hub.appendTalk(`bg-return-${dev.name}-next`);
        await page.waitForFunction(
          (id) => [...document.querySelectorAll("#super-thread .msg[data-id]")].at(-1)?.dataset.id === id,
          liveNext.id,
          { timeout: 3000 },
        );
        assert.deepEqual(errors, [], `bg-return-${dev.name}: zero page errors`);
      } finally {
        await ctx.close();
        await hub.close();
      }
    }

    // 2. Reload / reopen from snap after closing at bottom (0 unread) while +260 messages arrive:
    //    reopen must position at unread boundary e700/e701, bridge to latest e960 with zero gaps,
    //    keep read cursor at e700, and receive subsequent live messages.
    {
      const { entries, readCursor } = makeConversation({ readCount: 700, unreadTalk: 0 });
      const hub = await startMockHub(entries, readCursor, { sseDelayMs: 60, fullSuperDelayMs: 60 });
      const { ctx, page, errors } = await openContext(browser, t, MOBILE);
      try {
        await page.goto(hub.url + "/#/duomu", { waitUntil: "load" });
        await page.waitForFunction(
          () => [...document.querySelectorAll("#super-thread .msg[data-id]")].at(-1)?.dataset.id === "e700",
          null,
          { timeout: 5000 },
        );
        await page.waitForTimeout(100);
        // Save snap as if closing the app at bottom with 0 unread.
        await page.evaluate(() => {
          Object.defineProperty(document, "hidden", { value: true, configurable: true });
          document.dispatchEvent(new Event("visibilitychange"));
        });
        let latest;
        for (let i = 1; i <= 260; i++) {
          latest = hub.appendTalk(`closed-after-bottom-${i}`, i % 2 === 1 ? "user" : "collie", { push: false });
        }
        await page.reload({ waitUntil: "load" });
        await page.waitForFunction(
          (id) => [...document.querySelectorAll("#super-thread .msg[data-id]")].at(-1)?.dataset.id === id &&
            !document.querySelector("#super-thread [data-load-newer]"),
          latest.id,
          { timeout: 5000 },
        );
        await page.waitForTimeout(150);
        const st = await domContiguity(page);
        assert.deepEqual(st.gaps, [], "reload-after-bottom+260: zero gaps");
        assert.ok(st.visibleIds.includes("e700") || st.visibleIds.includes("e701"),
          `reload-after-bottom+260: must position at unread boundary e700/e701 (visible=${st.visibleIds.slice(0, 6)})`);
        assert.equal(hub.readObj().id, "e700", "reload-after-bottom+260: read cursor must remain e700");

        const afterReload = hub.appendTalk("reload-after-bottom-next");
        await page.waitForFunction(
          (id) => [...document.querySelectorAll("#super-thread .msg[data-id]")].at(-1)?.dataset.id === id,
          afterReload.id,
          { timeout: 3000 },
        );
        assert.deepEqual(errors, [], "reload-after-bottom+260: zero page errors");
      } finally {
        await ctx.close();
        await hub.close();
      }
    }
  });

test("parked on old message when >1 page (+260) arrives: jump-to-latest, search/notification jump, and manual scroll-down all reach target",
  { skip, timeout: 120000 }, async (t) => {
    const setupParked = async (devCfg, { markReadOnBurst = false } = {}) => {
      const { entries, readCursor } = makeConversation({ readCount: 700, unreadTalk: 0 });
      const hub = await startMockHub(entries, readCursor, { sseDelayMs: 40, fullSuperDelayMs: 40 });
      t.after(() => hub.close());
      const { ctx, page, errors } = await openContext(browser, t, devCfg);
      await page.goto(hub.url + "/#/duomu", { waitUntil: "load" });
      await waitForUnreadToLatest(page, "e501", "e700", "parked setup");
      // Park reader on an older message and prepend one older page (same shape as real reading).
      await page.evaluate(() => { location.hash = "#/duomu?entry=e550"; });
      await page.waitForTimeout(250);
      await page.evaluate(() => document.querySelector("#super-thread")._loadMore());
      await page.waitForFunction(() => !!document.querySelector('#super-thread .msg[data-id="e381"]'), null, { timeout: 4000 });
      // Disconnect, burst +260 messages (>1 live page), reconnect -> detaches into historyWindow.
      hub.disconnectAll();
      let latest;
      for (let i = 1; i <= 260; i++) {
        latest = hub.appendTalk(`parked-burst-${i}`, i % 2 === 1 ? "user" : "collie", {
          push: false,
          markRead: markReadOnBurst && i === 260,
        });
      }
      await page.evaluate(() => window.dispatchEvent(new Event("online")));
      await page.waitForFunction(() => !!document.querySelector("#super-thread [data-load-newer]"), null, { timeout: 4000 });
      return { hub, ctx, page, errors, latest };
    };

    const isVisibleInThread = (page, id) => page.evaluate((targetId) => {
      const sc = document.querySelector("#super-thread")?.parentElement;
      const el = document.querySelector(`#super-thread .msg[data-id="${targetId}"]`);
      if (!sc || !el) return false;
      const sr = sc.getBoundingClientRect(), mr = el.getBoundingClientRect();
      return mr.bottom > sr.top && mr.top < sr.bottom;
    }, id);

    for (const [devName, devCfg] of [["desktop", DESKTOP], ["mobile", MOBILE]]) {
      // 1a. Click "jump to latest" directly when unread === 0.
      {
        const s = await setupParked(devCfg, { markReadOnBurst: true });
        try {
          await s.page.click("#super-jump");
          await s.page.waitForFunction(
            (id) => [...document.querySelectorAll("#super-thread .msg[data-id]")].at(-1)?.dataset.id === id &&
              !document.querySelector("#super-thread [data-load-newer]"),
            s.latest.id,
            { timeout: 5000 },
          );
          const st = await domContiguity(s.page);
          assert.deepEqual(st.gaps, [], `${devName} jump-latest(unread=0): zero gaps`);
          assert.equal(await isVisibleInThread(s.page, s.latest.id), true, `${devName} jump-latest(unread=0): latest visible`);
          assert.ok(st.distBottom <= 4, `${devName} jump-latest(unread=0): landed at bottom (dist=${st.distBottom})`);
          assert.deepEqual(s.errors, []);
        } finally { await s.ctx.close(); await s.hub.close(); }
      }

      // 1b. Click jump button with 260 unread: 1st click -> unread start e701, 2nd click -> latest e960.
      {
        const s = await setupParked(devCfg, { markReadOnBurst: false });
        try {
          await s.page.click("#super-jump");
          await s.page.waitForFunction(() => !!document.querySelector('#super-thread .msg[data-id="e701"]'), null, { timeout: 5000 });
          assert.equal(await isVisibleInThread(s.page, "e701"), true, `${devName} jump-unread: e701 visible`);
          await s.page.click("#super-jump");
          await s.page.waitForFunction(
            (id) => [...document.querySelectorAll("#super-thread .msg[data-id]")].at(-1)?.dataset.id === id &&
              !document.querySelector("#super-thread [data-load-newer]"),
            s.latest.id,
            { timeout: 5000 },
          );
          await s.page.waitForTimeout(120);
          const st = await domContiguity(s.page);
          assert.deepEqual(st.gaps, [], `${devName} jump-unread->latest: zero gaps`);
          assert.equal(await isVisibleInThread(s.page, s.latest.id), true, `${devName} jump-unread->latest: latest visible`);
          assert.equal(s.hub.readObj().id, s.latest.id, `${devName} jump-unread->latest: read cursor caught up`);
          assert.deepEqual(s.errors, []);
        } finally { await s.ctx.close(); await s.hub.close(); }
      }

      // 2. Search/entry jump (#/duomu?entry=e950 in live, #/duomu?entry=e730 in gap) and notification link (#/d/e950).
      for (const [tag, hash, targetId] of [
        ["entry-live", "#/duomu?entry=e950", "e950"],
        ["entry-gap", "#/duomu?entry=e730", "e730"],
        ["decision-notify", "#/d/e950", "e950"],
      ]) {
        const s = await setupParked(devCfg, { markReadOnBurst: false });
        try {
          await s.page.evaluate((h) => { location.hash = h; }, hash);
          await s.page.waitForFunction(
            (id) => {
              const sc = document.querySelector("#super-thread")?.parentElement;
              const el = document.querySelector(`#super-thread .msg[data-id="${id}"]`);
              if (!sc || !el) return false;
              const sr = sc.getBoundingClientRect(), mr = el.getBoundingClientRect();
              return mr.bottom > sr.top && mr.top < sr.bottom;
            },
            targetId,
            { timeout: 5000 },
          );
          const st = await domContiguity(s.page);
          assert.deepEqual(st.gaps, [], `${devName} ${tag}: zero gaps`);
          assert.deepEqual(s.errors, []);
        } finally { await s.ctx.close(); await s.hub.close(); }
      }

      // 3. Manual scroll down after >1 page burst auto-loads newer pages and joins live seamlessly.
      {
        const s = await setupParked(devCfg, { markReadOnBurst: false });
        try {
          for (let step = 0; step < 12; step++) {
            const done = await s.page.evaluate((latestId) => {
              const sc = document.querySelector("#super-thread").parentElement;
              sc.scrollTop = sc.scrollHeight;
              sc.dispatchEvent(new Event("scroll"));
              const msgs = [...document.querySelectorAll("#super-thread .msg[data-id]")];
              return msgs.at(-1)?.dataset.id === latestId &&
                !document.querySelector("#super-thread [data-load-newer]") &&
                Math.round(sc.scrollHeight - sc.scrollTop - sc.clientHeight) <= 4;
            }, s.latest.id);
            await s.page.waitForTimeout(250);
            if (done) break;
          }
          const st = await domContiguity(s.page);
          assert.deepEqual(st.gaps, [], `${devName} scroll-down: zero gaps after joining live`);
          assert.equal(st.last, Number(s.latest.id.slice(1)), `${devName} scroll-down: reached latest`);
          assert.equal(st.hasNewerBtn, false, `${devName} scroll-down: load-newer button cleared`);
          assert.equal(await isVisibleInThread(s.page, s.latest.id), true, `${devName} scroll-down: latest visible`);
          assert.equal(s.hub.readObj().id, s.latest.id, `${devName} scroll-down: read cursor caught up`);
          assert.deepEqual(s.errors, []);
        } finally { await s.ctx.close(); await s.hub.close(); }
      }
    }
  });

test("SE30-01: >200 unread history load failure preserves unread, cancels landing, shows zh/en hint, and recovers on retry",
  { skip, timeout: 60000 }, async (t) => {
    for (const tc of [
      { label: "zh-mobile", device: MOBILE, locale: "zh-CN", lang: "zh", toastRe: /未读.*失败|保留未读/ },
      { label: "en-desktop", device: DESKTOP, locale: "en-US", lang: "en", toastRe: /Failed to load unread history/i },
    ]) {
      const { entries, readCursor } = makeConversation({ readCount: 600, unreadTalk: 280 });
      const hub = await startMockHub(entries, readCursor, { sseDelayMs: 60, fullSuperDelayMs: 60, failAround: true });
      t.after(() => hub.close());
      const ctx = await browser.newContext({
        ...tc.device,
        serviceWorkers: "block",
        reducedMotion: "reduce",
        locale: tc.locale,
      });
      t.after(() => ctx.close());
      const page = await ctx.newPage();
      const errors = [];
      page.on("pageerror", (err) => errors.push(err.message));
      await page.addInitScript((lang) => { localStorage.setItem("duomu.lang", lang); }, tc.lang);

      // Start at bottom of an empty/earlier view or cold open directly into #/duomu with 280 unreads while around= fails.
      await page.goto(hub.url + "/#/duomu", { waitUntil: "load" });
      await page.waitForFunction(
        () => [...document.querySelectorAll("#toasts .toast")].some((el) => el.textContent.trim().length > 0),
        null,
        { timeout: 5000 },
      );
      const toastText = await page.evaluate(() =>
        [...document.querySelectorAll("#toasts .toast")].map((el) => el.textContent.trim()).join(" | "));
      // Wait for full SSE snapshot (e681..e880) and verify unread is NEVER wiped even if scrolled to bottom.
      await page.waitForFunction(
        () => [...document.querySelectorAll("#super-thread .msg[data-id]")].at(-1)?.dataset.id === "e880",
        null,
        { timeout: 5000 },
      );
      await page.waitForTimeout(200);
      assert.equal(hub.readObj().id, "e600", `${tc.label}: read cursor must remain e600 after loadAround failure`);
      assert.equal(hub.readObj().unread, 280, `${tc.label}: all 280 unreads must stay preserved`);

      // Simulate scrolling to bottom and scrolling up to top of the 200-row live tail: unread must STILL stay protected.
      await page.evaluate(() => {
        const sc = document.querySelector("#super-thread").parentElement;
        sc.scrollTop = sc.scrollHeight;
        sc.dispatchEvent(new Event("scroll"));
      });
      await page.waitForTimeout(350);
      assert.equal(hub.readObj().id, "e600", `${tc.label}: reaching bottom after failed unread load must not clear unread`);

      await page.evaluate(() => {
        const sc = document.querySelector("#super-thread").parentElement;
        sc.scrollTop = 0;
        sc.dispatchEvent(new Event("scroll"));
      });
      await page.waitForTimeout(350);
      await page.evaluate(() => {
        const sc = document.querySelector("#super-thread").parentElement;
        sc.scrollTop = sc.scrollHeight;
        sc.dispatchEvent(new Event("scroll"));
      });
      await page.waitForTimeout(350);
      assert.equal(hub.readObj().id, "e600", `${tc.label}: scrolling to live-tail top must not falsely release unread hold`);

      assert.match(toastText, tc.toastRe, `${tc.label}: should show understandable localized hint (got: ${toastText})`);

      // Once history endpoint recovers, clicking #super-jump loads e601 cleanly.
      hub.setFailAround(false);
      await page.click("#super-jump");
      await page.waitForFunction(() => !!document.querySelector('#super-thread .msg[data-id="e601"]'), null, { timeout: 5000 });
      const recovered = await chatState(page);
      assert.ok(recovered.visibleIds.includes("e601") || recovered.visibleIds.includes("e600"),
        `${tc.label}: clicking jump after recovery must land at e600/e601 (visible=${recovered.visibleIds.slice(0, 6)})`);
      assert.equal(hub.readObj().id, "e600", `${tc.label}: landing at unread start must not clear unread`);
      assert.deepEqual(errors, [], `${tc.label}: zero page errors`);
    }
  });

test("SE30-01 P1-1: hanging around= protects 280 unreads on bottom scroll & leave/return, times out with hint above #super-jump",
  { skip, timeout: 90000 }, async (t) => {
    const { entries, readCursor } = makeConversation({ readCount: 600, unreadTalk: 280 });
    const hub = await startMockHub(entries, readCursor, { sseDelayMs: 50, fullSuperDelayMs: 50, hangAround: true });
    t.after(() => hub.close());
    const { page, errors } = await openContext(browser, t, DESKTOP);

    await page.goto(hub.url + "/#/duomu", { waitUntil: "load" });
    await page.waitForFunction(
      () => !!document.querySelector('#super-thread .msg[data-id="e681"]') &&
        [...document.querySelectorAll("#super-thread .msg[data-id]")].at(-1)?.dataset.id === "e880",
      null,
      { timeout: 5000 },
    );
    for (let i = 0; i < 40 && hub.pendingAroundCount() < 1; i++) await page.waitForTimeout(25);
    assert.ok(hub.pendingAroundCount() >= 1, "around= request should still be hanging");

    // 1. Real user wheel + scroll all the way to bottom while request is hanging: unread MUST NOT be cleared.
    await page.evaluate(() => {
      const sc = document.querySelector("#super-thread").parentElement;
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: 800, bubbles: true }));
      sc.scrollTop = sc.scrollHeight;
      sc.dispatchEvent(new Event("scroll"));
    });
    await page.waitForTimeout(350);
    assert.equal(hub.readObj().id, "e600", "scrolling to bottom during hanging request must not clear read cursor");
    assert.equal(hub.readObj().unread, 280, "all 280 unreads must stay preserved during hang");

    // 2. Leave chat mid-load and return, then user-scroll to bottom again: unread MUST STILL stay preserved.
    await page.evaluate(() => { location.hash = "#/auto/inbox"; });
    await page.waitForTimeout(200);
    await page.evaluate(() => { location.hash = "#/duomu"; });
    await page.waitForTimeout(250);
    await page.evaluate(() => {
      const sc = document.querySelector("#super-thread").parentElement;
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: 800, bubbles: true }));
      sc.scrollTop = sc.scrollHeight;
      sc.dispatchEvent(new Event("scroll"));
    });
    await page.waitForTimeout(350);
    assert.equal(hub.readObj().id, "e600", "leaving mid-load and returning must not clear read cursor");
    assert.equal(hub.readObj().unread, 280, "all 280 unreads must stay preserved after leave & return");

    // 3. Wait for 30s request timeout -> localized hint toast appears and does NOT cover #super-jump (P2-3).
    await page.waitForFunction(
      () => [...document.querySelectorAll("#toasts .toast")].some((el) => /未读.*失败|保留未读/.test(el.textContent)),
      null,
      { timeout: 35000 },
    );
    const geom = await page.evaluate(() => {
      const toast = document.querySelector("#toasts .toast");
      const jump = document.querySelector("#super-jump");
      return {
        toastCount: document.querySelectorAll("#toasts .toast").length,
        toastBottom: toast?.getBoundingClientRect().bottom ?? 0,
        jumpTop: jump && !jump.hidden ? jump.getBoundingClientRect().top : 0,
      };
    });
    assert.equal(geom.toastCount, 1, "timeout must show single localized hint toast");
    assert.ok(geom.jumpTop > 0 && geom.toastBottom <= geom.jumpTop + 1,
      `toast must sit above #super-jump without covering it (toastBottom=${geom.toastBottom}, jumpTop=${geom.jumpTop})`);
    assert.equal(hub.readObj().id, "e600");
    assert.equal(hub.readObj().unread, 280);

    // 4. Remote partial read elsewhere advances held anchor so 1 click lands directly on new first_unread (P2-4).
    hub.setHangAround(false);
    hub.markReadElsewhere("e750");
    await page.waitForFunction(
      () => document.querySelector("#super-unread-separator")?.textContent.includes("130"),
      null,
      { timeout: 3000 },
    );
    await page.click("#super-jump");
    await page.waitForFunction(() => {
      const sc = document.querySelector("#super-thread")?.parentElement;
      const el = document.querySelector('#super-thread .msg[data-id="e751"]');
      if (!sc || !el) return false;
      const sr = sc.getBoundingClientRect(), mr = el.getBoundingClientRect();
      return mr.bottom > sr.top && mr.top < sr.bottom;
    }, null, { timeout: 4000 });
    assert.equal(hub.readObj().id, "e750");
    assert.deepEqual(errors, []);
  });

test("SE30-01 P1-2: desktop 200 unread with first_unread in window and read.id pushed out lands at first_unread on around= failure",
  { skip, timeout: 60000 }, async (t) => {
    const { entries, readCursor } = makeConversation({ readCount: 600, unreadTalk: 0 });
    const hub = await startMockHub(entries, readCursor, { sseDelayMs: 40, fullSuperDelayMs: 40, failAround: true });
    t.after(() => hub.close());
    const { page, errors } = await openContext(browser, t, DESKTOP);

    // 1. User is caught up at bottom of chat (e600), then leaves for another view.
    await page.goto(hub.url + "/#/duomu", { waitUntil: "load" });
    await page.waitForFunction(
      () => [...document.querySelectorAll("#super-thread .msg[data-id]")].at(-1)?.dataset.id === "e600",
      null,
      { timeout: 5000 },
    );
    await page.waitForTimeout(150);
    await page.evaluate(() => { location.hash = "#/auto/inbox"; });
    await page.waitForTimeout(150);

    // 2. While away, 200 new messages arrive (e601..e800): e601 is in live window, e600 just fell off edge.
    for (let i = 1; i <= 200; i++) {
      hub.appendTalk(`away-msg-${i}`, i % 2 === 1 ? "user" : "collie", { push: i === 200 });
    }
    await page.waitForTimeout(200);

    // 3. Return to chat while around=e600 fails: must land at first_unread e601 (NOT stay at bottom e800).
    await page.evaluate(() => { location.hash = "#/duomu"; });
    await page.waitForFunction(() => !!document.querySelector('#super-thread .msg[data-id="e800"]'), null, { timeout: 5000 });
    await page.waitForTimeout(350);

    const landed = await chatState(page);
    assert.ok(landed.visibleIds.includes("e601"),
      `desktop 200-unread boundary must position at first_unread e601 (visible=${landed.visibleIds.slice(0, 6)})`);
    assert.equal(hub.readObj().id, "e600");
    assert.equal(hub.readObj().unread, 200);
    const toastCount = await page.evaluate(() => document.querySelectorAll("#toasts .toast").length);
    assert.equal(toastCount, 0, "should not show failure toast when first_unread is already in window");

    // 4. Scroll up by 30px: unread must stay 200 (must NOT drop to ~9 as in ca735db1).
    await page.evaluate(() => {
      const sc = document.querySelector("#super-thread").parentElement;
      sc.scrollTop = Math.max(0, sc.scrollTop - 30);
      sc.dispatchEvent(new Event("scroll"));
    });
    await page.waitForTimeout(400);
    assert.equal(hub.readObj().id, "e600", "scrolling up 30px must not advance read cursor");
    assert.equal(hub.readObj().unread, 200, "all 200 unreads must remain intact after scrolling up 30px");
    assert.deepEqual(errors, []);
  });

test("SE30-01 R2 P1-1: normal unread load never flashes unread-return pill before positioning completes",
  { skip, timeout: 60000 }, async (t) => {
    const { entries, readCursor } = makeConversation({ readCount: 600, unreadTalk: 280 });
    const hub = await startMockHub(entries, readCursor, { sseDelayMs: 40, fullSuperDelayMs: 40, aroundDelayMs: 250 });
    t.after(() => hub.close());
    const { page, errors } = await openContext(browser, t, DESKTOP);

    await page.addInitScript(() => {
      window.__jumpStages = [];
      const record = () => {
        const btn = document.querySelector("#super-jump");
        if (btn && !btn.hidden && btn.dataset.stage) window.__jumpStages.push(btn.dataset.stage);
      };
      new MutationObserver(record).observe(document, {
        subtree: true, childList: true, attributes: true, attributeFilter: ["data-stage", "hidden"],
      });
    });

    await page.goto(hub.url + "/#/duomu", { waitUntil: "load" });
    await page.waitForFunction(() => !!document.querySelector('#super-thread .msg[data-id="e601"]'), null, { timeout: 5000 });
    await page.waitForTimeout(200);

    const stages = await page.evaluate(() => window.__jumpStages);
    assert.equal(stages.includes("unread-return"), false,
      `normal healthy unread load must not flash unread-return pill (observed stages=${JSON.stringify(stages)})`);
    assert.deepEqual(errors, []);
  });

test("SE30-01 R2 P1-2: after scrolling mid-hang and landing via #super-jump, sending a message and leaving/returning keeps position",
  { skip, timeout: 60000 }, async (t) => {
    const { entries, readCursor } = makeConversation({ readCount: 600, unreadTalk: 280 });
    const hub = await startMockHub(entries, readCursor, { sseDelayMs: 40, fullSuperDelayMs: 40, hangAround: true });
    t.after(() => hub.close());
    const { page, errors } = await openContext(browser, t, DESKTOP);

    // 1. Open chat while around= hangs, then user scrolls mid-load (cancels openSuperRead nav).
    await page.goto(hub.url + "/#/duomu", { waitUntil: "load" });
    await page.waitForFunction(() => !!document.querySelector('#super-thread .msg[data-id="e681"]'), null, { timeout: 5000 });
    for (let i = 0; i < 40 && hub.pendingAroundCount() < 1; i++) await page.waitForTimeout(25);
    await page.evaluate(() => {
      const sc = document.querySelector("#super-thread").parentElement;
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: 600, bubbles: true }));
      sc.scrollTop = sc.scrollHeight;
      sc.dispatchEvent(new Event("scroll"));
    });
    await page.waitForTimeout(250);

    // 2. Network recovers -> click #super-jump to land at unread start e601.
    hub.setHangAround(false);
    await page.click("#super-jump");
    await page.waitForFunction(() => !!document.querySelector('#super-thread .msg[data-id="e601"]'), null, { timeout: 5000 });
    await page.waitForTimeout(200);

    // 3. Send a message while above bottom (jumps to latest & holds skippedUnread), scroll slightly up near bottom, leave & return.
    await page.fill("#super-input", "hello after recovery");
    await page.click('#super-composer button[type="submit"]');
    await page.waitForFunction(
      () => [...document.querySelectorAll("#super-thread .msg[data-id]")].at(-1)?.dataset.id === "e881",
      null,
      { timeout: 5000 },
    );
    await page.waitForTimeout(150);
    // Scroll slightly off bottom near latest (e.g. reading around e860) so captureViewScroll saves a non-bottom anchor.
    await page.evaluate(() => {
      const sc = document.querySelector("#super-thread").parentElement;
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -200, bubbles: true }));
      sc.scrollTop = Math.max(0, sc.scrollHeight - sc.clientHeight - 300);
      sc.dispatchEvent(new Event("scroll"));
    });
    await page.waitForTimeout(250);
    const beforeLeave = await chatState(page);
    assert.ok(beforeLeave.visibleIds.some((id) => Number(id.slice(1)) >= 850),
      `expected to be near latest before leaving (visible=${beforeLeave.visibleIds.slice(0, 6)})`);

    // Leave to another view and return: must stay near latest (NOT get yanked back to e601).
    await page.evaluate(() => { location.hash = "#/auto/inbox"; });
    await page.waitForTimeout(200);
    await page.evaluate(() => { location.hash = "#/duomu"; });
    await page.waitForTimeout(350);
    const afterReturn = await chatState(page);
    assert.ok(afterReturn.visibleIds.some((id) => Number(id.slice(1)) >= 850),
      `returning after jump-button recovery and send must stay near saved position, not yank back to unread start (visible=${afterReturn.visibleIds.slice(0, 6)})`);
    assert.deepEqual(errors, []);
  });
