import assert from "node:assert/strict";
import crypto from "node:crypto";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const shaSource = readFileSync(new URL("../../web/xfer-sha256.js", import.meta.url), "utf8");
const xferSource = readFileSync(new URL("../../web/xfer-upload.js", import.meta.url), "utf8");

function loadXfer(overrides = {}) {
  const ctx = {
    Uint8Array, Uint32Array, DataView, ArrayBuffer, TextEncoder, Blob, File,
    URLSearchParams, AbortController, DOMException, Promise, Number, Math, JSON,
    Object, String, Error, Boolean, setTimeout, clearTimeout,
    console,
    navigator: { onLine: true },
    ...overrides,
  };
  ctx.globalThis = ctx;
  vm.runInNewContext(shaSource, ctx);
  vm.runInNewContext(xferSource, ctx);
  return ctx.duomuXfer;
}

function sha256Hex(buf) {
  return crypto.createHash("sha256").update(buf).digest("hex");
}

function makeMemoryBackend() {
  let meta = null;
  let data = new Uint8Array(0);
  let cleaned = false;
  return {
    get cleaned() { return cleaned; },
    get size() { return data.byteLength; },
    async readMeta() { return meta ? { ...meta } : null; },
    async writeMeta(m) { meta = { ...m }; },
    async currentSize() { return data.byteLength; },
    async writeAt(offset, u8, truncate) {
      const base = truncate ? new Uint8Array(0) : data;
      const next = new Uint8Array(Math.max(base.byteLength, offset + u8.byteLength));
      next.set(base);
      next.set(u8, offset);
      data = next;
    },
    async streamAll(reader, onChunk) {
      const chunks = [];
      let total = 0;
      for (;;) {
        const { value, done } = await reader.read();
        if (done) break;
        chunks.push(value);
        total += value.byteLength;
        onChunk?.(total);
      }
      const next = new Uint8Array(total);
      let pos = 0;
      for (const c of chunks) {
        next.set(c, pos);
        pos += c.byteLength;
      }
      data = next;
      return total;
    },
    async getFile(name) {
      return new File([data], name, { type: "application/octet-stream" });
    },
    async cleanup() {
      cleaned = true;
      meta = null;
      data = new Uint8Array(0);
    },
  };
}

test("pure-JS SHA-256 matches Node crypto across empty, small, and multi-chunk payloads", () => {
  const xfer = loadXfer();
  for (const size of [0, 1, 55, 56, 64, 65, 1024, 131072]) {
    const buf = crypto.randomBytes(size);
    assert.equal(xfer.createSha256().update(buf).hex(), sha256Hex(buf), `size=${size}`);
  }
  const big = crypto.randomBytes(50000);
  const h = xfer.createSha256();
  for (let off = 0; off < big.length; off += 777) {
    h.update(big.subarray(off, Math.min(off + 777, big.length)));
  }
  assert.equal(h.hex(), sha256Hex(big));
});

test("uploadFile uses 1-RTT legacy POST for small files", async () => {
  const xfer = loadXfer();
  const calls = [];
  const data = crypto.randomBytes(1024);
  const file = new File([data], "small.txt", { type: "text/plain" });
  const res = await xfer.uploadFile(file, {
    chunkSize: 4096,
    fetch: async (url, opts) => {
      calls.push({ url, method: opts.method });
      return new Response(JSON.stringify({ path: "/tmp/uploads/small.txt", size: data.length }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      });
    },
  });
  assert.equal(calls.length, 1);
  assert.equal(calls[0].method, "POST");
  assert.equal(calls[0].url, "/api/uploads?name=small.txt");
  assert.equal(res.path, "/tmp/uploads/small.txt");
});

test("uploadFile chunks, resumes across disconnect and reload, and verifies final SHA-256", async () => {
  const xfer = loadXfer();
  const chunkSize = 8192;
  const payload = crypto.randomBytes(chunkSize * 3 + 1234);
  const wantSHA = sha256Hex(payload);
  const file = new File([payload], "archive.bin", { type: "application/octet-stream", lastModified: 1700000000000 });

  const sessions = new Map();
  let putAttempts = 0;
  let disconnectOnce = true;

  const mockFetch = async (url, opts) => {
    const u = new URL(url, "https://hub.test");
    if (opts.method === "POST" && u.pathname === "/api/uploads/xfer/sessions") {
      const body = JSON.parse(opts.body);
      const id = sha256Hex(Buffer.from(`${body.key}:${body.name}:${body.size}`)).slice(0, 32);
      let s = sessions.get(id);
      if (!s) {
        s = { id, size: body.size, buf: Buffer.alloc(0), committed: false };
        sessions.set(id, s);
      }
      return new Response(JSON.stringify({
        id: s.id, offset: s.buf.length, size: s.size, chunk_size: chunkSize, resumed: s.buf.length > 0,
      }), { status: 200, headers: { "Content-Type": "application/json" } });
    }
    const m = /^\/api\/uploads\/xfer\/sessions\/([0-9a-f]{32})(\/commit)?$/.exec(u.pathname);
    assert.ok(m, `unexpected url ${url}`);
    const s = sessions.get(m[1]);
    assert.ok(s, "session missing");
    if (opts.method === "PUT") {
      putAttempts++;
      const off = Number(u.searchParams.get("offset"));
      if (disconnectOnce && off === chunkSize) {
        disconnectOnce = false;
        throw new TypeError("network disconnected");
      }
      const chunk = Buffer.from(opts.body);
      assert.equal(opts.headers["X-Duomu-Chunk-SHA256"], sha256Hex(chunk));
      if (off !== s.buf.length) {
        return new Response(JSON.stringify({ expected_offset: s.buf.length }), {
          status: 409, headers: { "Content-Type": "application/json" },
        });
      }
      s.buf = Buffer.concat([s.buf, chunk]);
      return new Response(JSON.stringify({ offset: s.buf.length, size: s.size }), {
        status: 200, headers: { "Content-Type": "application/json" },
      });
    }
    if (opts.method === "POST" && m[2] === "/commit") {
      const body = JSON.parse(opts.body || "{}");
      const gotSHA = sha256Hex(s.buf);
      if (body.sha256) assert.equal(body.sha256, gotSHA);
      assert.equal(gotSHA, wantSHA);
      s.committed = true;
      return new Response(JSON.stringify({ path: "/tmp/uploads/archive.bin", size: s.size, sha256: gotSHA }), {
        status: 200, headers: { "Content-Type": "application/json" },
      });
    }
    throw new Error(`unexpected ${opts.method} ${url}`);
  };

  // Phase 1: abort mid-upload (simulates page reload after chunk 0 & chunk 1).
  const ctl = new AbortController();
  const progress = [];
  await assert.rejects(() => xfer.uploadFile(file, {
    chunkSize,
    retryDelays: [1, 1],
    signal: ctl.signal,
    fetch: mockFetch,
    onProgress: (p) => {
      progress.push(p);
      if (p.loaded >= chunkSize * 2) ctl.abort(new DOMException("reload", "AbortError"));
    },
  }));
  const [sess] = [...sessions.values()];
  assert.equal(sess.committed, false, "interrupted upload must not commit");
  assert.equal(sess.buf.length, chunkSize * 2, "first two chunks persisted on server");

  // Phase 2: fresh uploadFile call (simulates resumed upload after page reload).
  const putsBefore = putAttempts;
  const res = await xfer.uploadFile(file, {
    chunkSize,
    retryDelays: [1, 1],
    fetch: mockFetch,
  });
  assert.equal(res.path, "/tmp/uploads/archive.bin");
  assert.equal(res.sha256, wantSHA);
  assert.equal(putAttempts - putsBefore, 2, "resumed upload should send only remaining 2 chunks");
  assert.ok(progress.some((p) => p.retrying), "should report retrying during disconnect");
});

test("uploadFile falls back to legacy POST /api/uploads on 404 from older server", async () => {
  const xfer = loadXfer();
  const payload = crypto.randomBytes(10000);
  const file = new File([payload], "legacy.bin");
  const seen = [];
  const res = await xfer.uploadFile(file, {
    chunkSize: 4096,
    retryDelays: [1],
    fetch: async (url, opts) => {
      seen.push(`${opts.method} ${url}`);
      if (url.startsWith("/api/uploads/xfer/")) {
        return new Response("404 page not found\n", { status: 404, headers: { "Content-Type": "text/plain; charset=utf-8" } });
      }
      return new Response(JSON.stringify({ path: "/tmp/uploads/legacy.bin", size: payload.length }), {
        status: 200, headers: { "Content-Type": "application/json" },
      });
    },
  });
  assert.equal(res.path, "/tmp/uploads/legacy.bin");
  assert.deepEqual(seen, [
    "POST /api/uploads/xfer/sessions",
    "POST /api/uploads?name=legacy.bin",
  ]);
});

test("downloadFile resumes Range chunks across disconnect and reload without emitting half file", async () => {
  const xfer = loadXfer();
  const chunkSize = 8192;
  const payload = crypto.randomBytes(chunkSize * 3 + 500);
  const wantSHA = sha256Hex(payload);
  const etag = `"${payload.length.toString(16)}-1"`;
  const backend = makeMemoryBackend();

  let rangeCalls = 0;
  let dropSecondChunk = true;
  const mockFetch = async (url, opts) => {
    rangeCalls++;
    const m = /^bytes=(\d+)-(\d+)$/.exec(opts.headers.Range || "");
    assert.ok(m, "expected Range header");
    const start = Number(m[1]);
    const end = Math.min(Number(m[2]), payload.length - 1);
    if (start > 0) assert.equal(opts.headers["If-Range"], etag);
    if (dropSecondChunk && start === chunkSize) {
      dropSecondChunk = false;
      throw new TypeError("connection reset");
    }
    const slice = payload.subarray(start, end + 1);
    return new Response(slice, {
      status: 206,
      headers: {
        "Content-Range": `bytes ${start}-${end}/${payload.length}`,
        "Accept-Ranges": "bytes",
        "ETag": etag,
      },
    });
  };

  let emitted = null;
  const ctl = new AbortController();
  // Interrupt after 2 chunks (simulates tab close / restart).
  await assert.rejects(() => xfer.downloadFile("/api/file?path=~/big.bin&download=1", "big.bin", {
    size: payload.length,
    chunkSize,
    retryDelays: [1, 1],
    backend,
    signal: ctl.signal,
    fetch: mockFetch,
    triggerBlob: (b) => { emitted = b; },
    onProgress: (p) => {
      if (p.loaded >= chunkSize * 2) ctl.abort(new DOMException("stop", "AbortError"));
    },
  }));
  assert.equal(emitted, null, "interrupted download must not emit partial file");
  assert.equal(backend.size, chunkSize * 2);

  // Resume with a new downloadFile call against the persisted OPFS backend.
  const callsBefore = rangeCalls;
  const result = await xfer.downloadFile("/api/file?path=~/big.bin&download=1", "big.bin", {
    size: payload.length,
    chunkSize,
    retryDelays: [1, 1],
    backend,
    cleanupDelayMs: 0,
    fetch: mockFetch,
    triggerBlob: (b) => { emitted = b; },
  });
  assert.equal(rangeCalls - callsBefore, 2, "resumed download should fetch only remaining 2 chunks");
  assert.ok(emitted, "completed download should emit file");
  const gotBytes = Buffer.from(await emitted.arrayBuffer());
  assert.equal(sha256Hex(gotBytes), wantSHA);
  assert.equal(result.resumed, true);
  assert.equal(backend.cleaned, true);
});
