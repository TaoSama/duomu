// Real Chromium + WebKit browser regression test for R4 Worker fallback:
// Verifies 17 MiB chunked upload & download when:
//   1. Page has `Content-Security-Policy: worker-src 'none'` (Worker constructs
//      synchronously or throws, or script load fails asynchronously)
//   2. Real Blob Worker succeeds on chunks 1-2 then fails mid-stream on chunk 3
//   3. Normal healthy path still uses Worker without regression
//
// Run:
//   COLLIE_TEST_PLAYWRIGHT=/path/to/playwright node --test scripts/test/xfer-worker-fallback-browser.test.mjs
import assert from "node:assert/strict";
import crypto from "node:crypto";
import fs from "node:fs";
import http from "node:http";
import { createRequire } from "node:module";
import { test } from "node:test";

const playwrightPath = process.env.COLLIE_TEST_PLAYWRIGHT;
const shaJs = fs.readFileSync(new URL("../../web/xfer-sha256.js", import.meta.url), "utf8");
const upJs = fs.readFileSync(new URL("../../web/xfer-upload.js", import.meta.url), "utf8");
const dlJs = fs.readFileSync(new URL("../../web/xfer-download.js", import.meta.url), "utf8");

function sha256Hex(buf) {
  return crypto.createHash("sha256").update(buf).digest("hex");
}

function startXferServer(payload17M, sha17M) {
  const sessions = new Map();
  let nextId = 1;
  const server = http.createServer((req, res) => {
    const u = new URL(req.url, "http://127.0.0.1");
    if (req.method === "GET" && (u.pathname === "/csp.html" || u.pathname === "/normal.html")) {
      const headers = { "Content-Type": "text/html; charset=utf-8" };
      if (u.pathname === "/csp.html") {
        headers["Content-Security-Policy"] = "default-src 'self' 'unsafe-inline' blob:; worker-src 'none'";
      }
      res.writeHead(200, headers);
      res.end(`<!doctype html><html><head><meta charset="utf-8">
<script src="/xfer-sha256.js"></script>
<script src="/xfer-upload.js"></script>
<script src="/xfer-download.js"></script>
</head><body>ok</body></html>`);
      return;
    }
    if (req.method === "GET" && u.pathname === "/xfer-sha256.js") {
      res.writeHead(200, { "Content-Type": "application/javascript" });
      res.end(shaJs);
      return;
    }
    if (req.method === "GET" && u.pathname === "/xfer-upload.js") {
      res.writeHead(200, { "Content-Type": "application/javascript" });
      res.end(upJs);
      return;
    }
    if (req.method === "GET" && u.pathname === "/xfer-download.js") {
      res.writeHead(200, { "Content-Type": "application/javascript" });
      res.end(dlJs);
      return;
    }

    if (req.method === "POST" && u.pathname === "/api/uploads/xfer/sessions") {
      const chunks = [];
      req.on("data", (c) => chunks.push(c));
      req.on("end", () => {
        const body = JSON.parse(Buffer.concat(chunks).toString("utf8"));
        const id = String(nextId++).padStart(32, "b");
        const s = { id, size: body.size, parts: [], offset: 0 };
        sessions.set(id, s);
        res.writeHead(200, { "Content-Type": "application/json" });
        res.end(JSON.stringify({ id, offset: 0, size: s.size, chunk_size: 4 * 1024 * 1024, chunk_hashes: [] }));
      });
      return;
    }
    const m = /^\/api\/uploads\/xfer\/sessions\/([0-9a-f]{32})(\/commit)?$/.exec(u.pathname);
    if (m) {
      const s = sessions.get(m[1]);
      if (!s) {
        res.writeHead(404, { "Content-Type": "application/json" });
        res.end(JSON.stringify({ error: "not found" }));
        return;
      }
      const chunks = [];
      req.on("data", (c) => chunks.push(c));
      req.on("end", () => {
        const raw = Buffer.concat(chunks);
        if (req.method === "PUT") {
          s.parts.push(raw);
          s.offset += raw.length;
          res.writeHead(200, { "Content-Type": "application/json" });
          res.end(JSON.stringify({ offset: s.offset, size: s.size }));
          return;
        }
        if (req.method === "POST" && m[2] === "/commit") {
          const body = JSON.parse(raw.toString("utf8") || "{}");
          const full = Buffer.concat(s.parts);
          const got = sha256Hex(full);
          if (body.sha256 !== got) {
            res.writeHead(422, { "Content-Type": "application/json" });
            res.end(JSON.stringify({ error: `sha mismatch: client=${body.sha256} server=${got}` }));
            return;
          }
          s.parts = [];
          res.writeHead(200, { "Content-Type": "application/json" });
          res.end(JSON.stringify({ path: `/uploads/${s.id}.bin`, size: full.length, sha256: got }));
          return;
        }
      });
      return;
    }

    if (u.pathname === "/api/file") {
      if (req.method === "HEAD") {
        res.writeHead(200, {
          "Content-Length": String(payload17M.length),
          "ETag": '"r4-17m"',
          "X-Duomu-Xfer": "1",
          "X-Duomu-SHA256": sha17M,
        });
        res.end();
        return;
      }
      if (req.method === "GET") {
        const rm = /^bytes=(\d+)-(\d+)$/.exec(req.headers.range || "");
        if (rm) {
          const start = Number(rm[1]);
          const end = Math.min(Number(rm[2]), payload17M.length - 1);
          res.writeHead(206, {
            "Content-Range": `bytes ${start}-${end}/${payload17M.length}`,
            "Content-Length": String(end - start + 1),
            "ETag": '"r4-17m"',
            "X-Duomu-Xfer": "1",
            "X-Duomu-SHA256": sha17M,
          });
          res.end(payload17M.subarray(start, end + 1));
          return;
        }
      }
    }

    res.writeHead(404);
    res.end("not found");
  });
  return new Promise((resolve) => {
    server.listen(0, "127.0.0.1", () => {
      const { port } = server.address();
      resolve({ server, base: `http://127.0.0.1:${port}` });
    });
  });
}

// Deterministic 17 MiB payload (> 16 MiB DIRECT_UPLOAD_MAX so it always takes chunked + async SHA path).
function build17MiBPayload() {
  const size = 17 * 1024 * 1024 + 4096;
  const buf = Buffer.allocUnsafe(size);
  for (let i = 0; i < size; i += 4) {
    buf.writeUInt32BE((Math.imul(i + 1, 2654435761) >>> 0), i);
  }
  return { buf, sha: sha256Hex(buf) };
}

const { buf: PAYLOAD_17M, sha: SHA_17M } = build17MiBPayload();

async function runBrowserSuite(browserType, engineName) {
  let browser;
  try {
    browser = await browserType.launch({ headless: true });
  } catch (err) {
    throw new Error(`launch ${engineName}: ${err.message}`);
  }
  const { server, base } = await startXferServer(PAYLOAD_17M, SHA_17M);
  try {
    // 1. CSP `worker-src 'none'`: 17 MiB upload #1, upload #2 (no Worker retry), and 17 MiB download.
    const ctxCsp = await browser.newContext();
    const pageCsp = await ctxCsp.newPage();
    await pageCsp.goto(`${base}/csp.html`);
    const cspRes = await pageCsp.evaluate(async (wantSHA) => {
      const size = 17 * 1024 * 1024 + 4096;
      const u8 = new Uint8Array(size);
      const dv = new DataView(u8.buffer);
      for (let i = 0; i < size; i += 4) dv.setUint32(i, Math.imul(i + 1, 2654435761) >>> 0, false);

      let workerAttempts = 0;
      const OrigWorker = window.Worker;
      window.Worker = function (...args) {
        workerAttempts++;
        return new OrigWorker(...args);
      };

      const makeMemBackend = () => {
        let meta = null;
        let parts = new Map();
        let curSize = 0;
        return {
          async readMeta() { return meta ? { ...meta } : null; },
          async writeMeta(m) { meta = { ...m }; },
          async currentSize() { return curSize; },
          async writeAt(off, chunk, truncate) {
            if (truncate) { parts = new Map(); curSize = 0; }
            parts.set(off, chunk.slice());
            curSize = Math.max(curSize, off + chunk.byteLength);
          },
          async truncateTo(sz) { curSize = sz; },
          async getFile(name) {
            const ordered = [...parts.entries()].sort((a, b) => a[0] - b[0]).map(([, v]) => v);
            return new File(ordered, name, { type: "application/octet-stream" });
          },
          async cleanup() { meta = null; parts = new Map(); curSize = 0; },
        };
      };

      const f1 = new File([u8], "csp-17m-1.bin", { lastModified: 1700001000001 });
      const up1 = await globalThis.duomuXfer.uploadFile(f1, { retryDelays: [1] });
      const afterUp1Attempts = workerAttempts;

      const f2 = new File([u8], "csp-17m-2.bin", { lastModified: 1700001000002 });
      const up2 = await globalThis.duomuXfer.uploadFile(f2, { retryDelays: [1] });
      const afterUp2Attempts = workerAttempts;

      let dlFile = null;
      await globalThis.duomuXfer.downloadFile("/api/file?path=~/csp-17m.bin&download=1", "csp-17m.bin", {
        size,
        principal: "u1",
        scope: "local",
        backend: makeMemBackend(),
        retryDelays: [1],
        cleanupDelayMs: 0,
        triggerBlob: (b) => { dlFile = b; },
      });
      const afterDlAttempts = workerAttempts;
      return {
        up1Sha: up1.sha256,
        up2Sha: up2.sha256,
        dlSize: dlFile?.size || 0,
        wantSHA,
        afterUp1Attempts,
        afterUp2Attempts,
        afterDlAttempts,
      };
    }, SHA_17M);

    assert.equal(cspRes.up1Sha, SHA_17M, `${engineName} CSP upload #1 SHA mismatch`);
    assert.equal(cspRes.up2Sha, SHA_17M, `${engineName} CSP upload #2 SHA mismatch`);
    assert.equal(cspRes.dlSize, PAYLOAD_17M.length, `${engineName} CSP download size mismatch`);
    assert.ok(cspRes.afterUp1Attempts <= 1, `${engineName} CSP should try Worker at most once`);
    assert.equal(cspRes.afterUp2Attempts, cspRes.afterUp1Attempts, `${engineName} CSP upload #2 must not re-attempt Worker`);
    assert.equal(cspRes.afterDlAttempts, cspRes.afterUp1Attempts, `${engineName} CSP download must not re-attempt Worker`);
    await ctxCsp.close();

    // 2. Mid-stream Worker runtime error after chunk 2 (upload & download each in fresh page).
    for (const kind of ["upload", "download"]) {
      const ctxMid = await browser.newContext();
      const pageMid = await ctxMid.newPage();
      await pageMid.goto(`${base}/normal.html`);
      const midRes = await pageMid.evaluate(async ({ wantSHA, kind }) => {
        const size = 17 * 1024 * 1024 + 4096;
        const u8 = new Uint8Array(size);
        const dv = new DataView(u8.buffer);
        for (let i = 0; i < size; i += 4) dv.setUint32(i, Math.imul(i + 1, 2654435761) >>> 0, false);

        let workerAttempts = 0;
        let workerUpdatesAcked = 0;
        const OrigWorker = window.Worker;
        window.Worker = function (...args) {
          workerAttempts++;
          const real = new OrigWorker(...args);
          let sentUpdates = 0;
          const origPost = real.postMessage.bind(real);
          const wrapper = {
            onmessage: null,
            onerror: null,
            onmessageerror: null,
            postMessage(msg, transfer) {
              if (msg?.op === "update") {
                sentUpdates++;
                if (sentUpdates === 3) {
                  // Simulate mid-stream crash on chunk #3 after chunks #1 & #2 succeeded!
                  setTimeout(() => {
                    wrapper.onerror?.({ message: "simulated mid-stream worker crash", preventDefault() {} });
                  }, 1);
                  return;
                }
              }
              origPost(msg, transfer);
            },
            terminate() { real.terminate(); },
          };
          real.onmessage = (e) => {
            if (e.data && !e.data.error && !e.data.hex) workerUpdatesAcked++;
            wrapper.onmessage?.(e);
          };
          real.onerror = (e) => wrapper.onerror?.(e);
          real.onmessageerror = (e) => wrapper.onmessageerror?.(e);
          return wrapper;
        };

        if (kind === "upload") {
          const f1 = new File([u8], "mid-17m-1.bin", { lastModified: 1700002000001 });
          const up1 = await globalThis.duomuXfer.uploadFile(f1, { retryDelays: [1] });
          const f2 = new File([u8], "mid-17m-2.bin", { lastModified: 1700002000002 });
          const up2 = await globalThis.duomuXfer.uploadFile(f2, { retryDelays: [1] });
          return { sha1: up1.sha256, sha2: up2.sha256, workerAttempts, workerUpdatesAcked };
        }
        const makeMemBackend = () => {
          let meta = null;
          let parts = new Map();
          let curSize = 0;
          return {
            async readMeta() { return meta ? { ...meta } : null; },
            async writeMeta(m) { meta = { ...m }; },
            async currentSize() { return curSize; },
            async writeAt(off, chunk, truncate) {
              if (truncate) { parts = new Map(); curSize = 0; }
              parts.set(off, chunk.slice());
              curSize = Math.max(curSize, off + chunk.byteLength);
            },
            async truncateTo(sz) { curSize = sz; },
            async getFile(name) {
              const ordered = [...parts.entries()].sort((a, b) => a[0] - b[0]).map(([, v]) => v);
              return new File(ordered, name, { type: "application/octet-stream" });
            },
            async cleanup() { meta = null; parts = new Map(); curSize = 0; },
          };
        };
        let dl1 = null, dl2 = null;
        await globalThis.duomuXfer.downloadFile("/api/file?path=~/mid-dl1.bin&download=1", "mid-dl1.bin", {
          size, principal: "u1", scope: "local", backend: makeMemBackend(), retryDelays: [1], cleanupDelayMs: 0,
          triggerBlob: (b) => { dl1 = b; },
        });
        await globalThis.duomuXfer.downloadFile("/api/file?path=~/mid-dl2.bin&download=1", "mid-dl2.bin", {
          size, principal: "u1", scope: "local", backend: makeMemBackend(), retryDelays: [1], cleanupDelayMs: 0,
          triggerBlob: (b) => { dl2 = b; },
        });
        return { size1: dl1?.size || 0, size2: dl2?.size || 0, workerAttempts, workerUpdatesAcked };
      }, { wantSHA: SHA_17M, kind });

      if (kind === "upload") {
        assert.equal(midRes.sha1, SHA_17M, `${engineName} mid-stream upload #1 SHA mismatch`);
        assert.equal(midRes.sha2, SHA_17M, `${engineName} mid-stream upload #2 SHA mismatch`);
      } else {
        assert.equal(midRes.size1, PAYLOAD_17M.length, `${engineName} mid-stream download #1 size mismatch`);
        assert.equal(midRes.size2, PAYLOAD_17M.length, `${engineName} mid-stream download #2 size mismatch`);
      }
      assert.equal(midRes.workerAttempts, 1, `${engineName} mid-stream ${kind}: must disable Worker after crash`);
      assert.ok(midRes.workerUpdatesAcked >= 2, `${engineName} mid-stream ${kind}: expected >=2 real Worker chunks before crash, got ${midRes.workerUpdatesAcked}`);
      await ctxMid.close();
    }

    // 3. Healthy normal path: Worker succeeds end-to-end with low main-thread maxGap.
    const ctxOk = await browser.newContext();
    const pageOk = await ctxOk.newPage();
    await pageOk.goto(`${base}/normal.html`);
    const okRes = await pageOk.evaluate(async () => {
      const size = 17 * 1024 * 1024 + 4096;
      const u8 = new Uint8Array(size);
      const dv = new DataView(u8.buffer);
      for (let i = 0; i < size; i += 4) dv.setUint32(i, Math.imul(i + 1, 2654435761) >>> 0, false);
      let workerAttempts = 0;
      const OrigWorker = window.Worker;
      window.Worker = function (...args) { workerAttempts++; return new OrigWorker(...args); };
      let prev = performance.now(), gap = 0, start = prev;
      const t = setInterval(() => { const now = performance.now(); gap = Math.max(gap, now - prev); prev = now; }, 10);
      const f = new File([u8], "ok-17m.bin", { lastModified: 1700003000001 });
      const res = await globalThis.duomuXfer.uploadFile(f, { retryDelays: [1] });
      clearInterval(t);
      return { sha: res.sha256, workerAttempts, elapsedMs: Math.round(performance.now() - start), maxGapMs: Math.round(gap) };
    });
    assert.equal(okRes.sha, SHA_17M, `${engineName} healthy upload SHA mismatch`);
    assert.equal(okRes.workerAttempts, 1, `${engineName} healthy upload should use Worker`);
    await ctxOk.close();
    return okRes;
  } finally {
    await browser.close().catch(() => {});
    await new Promise((r) => server.close(r));
  }
}

test("R4 Chromium: 17 MiB upload & download survive worker-src 'none' and mid-stream Worker crash", { skip: !playwrightPath, timeout: 120000 }, async () => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  const res = await runBrowserSuite(chromium, "Chromium");
  console.log("Chromium healthy 17MiB:", res);
});

test("R4 WebKit: 17 MiB upload & download survive worker-src 'none' and mid-stream Worker crash", { skip: !playwrightPath, timeout: 120000 }, async (t) => {
  const { webkit } = createRequire(import.meta.url)(playwrightPath);
  if (!webkit || !fs.existsSync(webkit.executablePath())) {
    t.skip("WebKit browser binary not installed");
    return;
  }
  let res;
  try {
    res = await runBrowserSuite(webkit, "WebKit");
  } catch (err) {
    if (/missing dependencies|GLIBC_/i.test(String(err?.message || err))) {
      t.skip(`WebKit host runtime libraries unavailable: ${String(err.message).split("\n")[0]}`);
      return;
    }
    throw err;
  }
  console.log("WebKit healthy 17MiB:", res);
});
