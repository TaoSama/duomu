import assert from "node:assert/strict";
import crypto from "node:crypto";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const shaSource = readFileSync(new URL("../../web/xfer-sha256.js", import.meta.url), "utf8");
const xferSource = readFileSync(new URL("../../web/xfer-upload.js", import.meta.url), "utf8");
const dlSource = readFileSync(new URL("../../web/xfer-download.js", import.meta.url), "utf8");
const i18nSource = readFileSync(new URL("../../web/i18n.js", import.meta.url), "utf8");
const i18nReaderSource = readFileSync(new URL("../../web/i18n-reader.js", import.meta.url), "utf8");

function loadXfer(overrides = {}) {
  const ctx = {
    Uint8Array, Uint32Array, DataView, ArrayBuffer, TextEncoder, TextDecoder, Blob, File,
    URLSearchParams, AbortController, DOMException, Promise, Number, Math, JSON,
    Object, String, Error, Boolean, setTimeout, clearTimeout,
    console,
    navigator: { onLine: true },
    ...overrides,
  };
  ctx.globalThis = ctx;
  vm.runInNewContext(shaSource, ctx);
  vm.runInNewContext(xferSource, ctx);
  vm.runInNewContext(dlSource, ctx);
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
    async truncateTo(size) {
      data = data.slice(0, size);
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
        s = { id, size: body.size, buf: Buffer.alloc(0), chunkHashes: [], committed: false };
        sessions.set(id, s);
      }
      return new Response(JSON.stringify({
        id: s.id, offset: s.buf.length, size: s.size, chunk_size: chunkSize, chunk_hashes: s.chunkHashes, resumed: s.buf.length > 0,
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
      const csum = sha256Hex(chunk);
      assert.equal(opts.headers["X-Duomu-Chunk-SHA256"], csum);
      if (off !== s.buf.length) {
        return new Response(JSON.stringify({ expected_offset: s.buf.length }), {
          status: 409, headers: { "Content-Type": "application/json" },
        });
      }
      s.buf = Buffer.concat([s.buf, chunk]);
      s.chunkHashes.push(csum);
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
    if ((opts?.method || "GET") === "HEAD") {
      return new Response(null, {
        status: 200,
        headers: { "Content-Length": String(payload.length), "Accept-Ranges": "bytes", "ETag": etag, "X-Duomu-SHA256": wantSHA },
      });
    }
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
        "X-Duomu-SHA256": wantSHA,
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

test("R1 P0-2: OPFS cached download revalidates auth & ETag before delivering and clears on 401", async () => {
  const xfer = loadXfer();
  const chunkSize = 1024 * 1024;
  const v1 = crypto.randomBytes(chunkSize * 2);
  const v2 = crypto.randomBytes(chunkSize * 2);
  const sha1 = sha256Hex(v1);
  const sha2 = sha256Hex(v2);
  const backend = makeMemoryBackend();

  let current = v1;
  let currentETag = `"${sha1}"`;
  let currentSHA = sha1;
  let authed = true;
  let fetchCalls = 0;

  const mockFetch = async (url, opts = {}) => {
    fetchCalls++;
    if (!authed) {
      return new Response(JSON.stringify({ error: "unauthorized" }), { status: 401, headers: { "Content-Type": "application/json" } });
    }
    if ((opts.method || "GET") === "HEAD") {
      return new Response(null, {
        status: 200,
        headers: { "Content-Length": String(current.length), "Accept-Ranges": "bytes", "ETag": currentETag, "X-Duomu-SHA256": currentSHA },
      });
    }
    const m = /^bytes=(\d+)-(\d+)$/.exec(opts.headers?.Range || "");
    const start = m ? Number(m[1]) : 0;
    const end = m ? Math.min(Number(m[2]), current.length - 1) : current.length - 1;
    if (start > 0 && opts.headers?.["If-Range"] && opts.headers["If-Range"] !== currentETag) {
      return new Response(current, { status: 200, headers: { "Content-Length": String(current.length), "ETag": currentETag, "X-Duomu-SHA256": currentSHA } });
    }
    return new Response(current.subarray(start, end + 1), {
      status: 206,
      headers: { "Content-Range": `bytes ${start}-${end}/${current.length}`, "Accept-Ranges": "bytes", "ETag": currentETag, "X-Duomu-SHA256": currentSHA },
    });
  };

  // First download completes, leave OPFS entry around (simulating reload before delayed cleanup).
  await xfer.downloadFile("/api/file?path=~/secret.bin&download=1", "secret.bin", {
    size: v1.length,
    chunkSize,
    retryDelays: [1],
    backend,
    cleanupDelayMs: 60000,
    fetch: mockFetch,
    triggerBlob: () => {},
  });

  // Case A: User logs out -> server returns 401 -> MUST NOT deliver cached file with 0 fetches!
  authed = false;
  let deliveredAfterLogout = null;
  const callsBeforeLogout = fetchCalls;
  await assert.rejects(() => xfer.downloadFile("/api/file?path=~/secret.bin&download=1", "secret.bin", {
    size: v1.length,
    chunkSize,
    retryDelays: [1],
    backend,
    cleanupDelayMs: 0,
    fetch: mockFetch,
    triggerBlob: (b) => { deliveredAfterLogout = b; },
  }));
  assert.ok(fetchCalls > callsBeforeLogout, "must revalidate against server before delivering cached OPFS file");
  assert.equal(deliveredAfterLogout, null, "must never deliver cached file when logged out");
  assert.equal(backend.cleaned, true, "must purge OPFS cache on 401");

  // Case B: Re-download v1, then server replaces file with v2 (same length, new ETag).
  authed = true;
  const backend2 = makeMemoryBackend();
  await xfer.downloadFile("/api/file?path=~/secret.bin&download=1", "secret.bin", {
    size: v1.length,
    chunkSize,
    retryDelays: [1],
    backend: backend2,
    cleanupDelayMs: 60000,
    fetch: mockFetch,
    triggerBlob: () => {},
  });
  current = v2;
  currentETag = `"${sha2}"`;
  currentSHA = sha2;
  let gotV2 = null;
  await xfer.downloadFile("/api/file?path=~/secret.bin&download=1", "secret.bin", {
    size: v2.length,
    chunkSize,
    retryDelays: [1],
    backend: backend2,
    cleanupDelayMs: 0,
    fetch: mockFetch,
    triggerBlob: (b) => { gotV2 = b; },
  });
  assert.ok(gotV2, "should deliver updated v2");
  assert.equal(sha256Hex(Buffer.from(await gotV2.arrayBuffer())), sha2, "must not deliver stale v1 from OPFS when ETag changed");
});

test("R1 P1-1: re-selecting modified file with same name/size/head/tail never splices mixed bytes", async () => {
  const xfer = loadXfer();
  const chunkSize = 4 * 1024 * 1024;
  const size = chunkSize * 2;
  const fileA = Buffer.alloc(size, 1);
  const fileB = Buffer.alloc(size, 1);
  // Same head 64 KiB and tail 64 KiB; different middle bytes in both chunks!
  fileB.fill(2, 100000, 101000);
  fileB.fill(3, 5000000, 5001000);
  const shaB = sha256Hex(fileB);

  const sessions = new Map();
  const mockFetch = async (url, opts) => {
    const u = new URL(url, "http://localhost");
    if (opts.method === "POST" && u.pathname === "/api/uploads/xfer/sessions") {
      const body = JSON.parse(opts.body);
      const id = sha256Hex(Buffer.from(`${body.key}:${body.name}:${body.size}`)).slice(0, 32);
      let s = sessions.get(id);
      if (!s) {
        s = { id, size: body.size, parts: [], chunkHashes: [], offset: 0 };
        sessions.set(id, s);
      }
      return new Response(JSON.stringify({
        id: s.id,
        offset: s.offset,
        size: s.size,
        chunk_size: chunkSize,
        chunk_hashes: s.chunkHashes,
        resumed: s.offset > 0,
      }), { status: 200, headers: { "Content-Type": "application/json" } });
    }
    if (opts.method === "DELETE" && u.pathname.startsWith("/api/uploads/xfer/sessions/")) {
      const id = u.pathname.split("/").pop();
      sessions.delete(id);
      return new Response(JSON.stringify({ ok: true }), { status: 200, headers: { "Content-Type": "application/json" } });
    }
    if (opts.method === "PUT") {
      const id = u.pathname.split("/").pop();
      const s = sessions.get(id);
      const off = Number(u.searchParams.get("offset"));
      const chunk = Buffer.from(opts.body);
      const sum = opts.headers[xfer.CHUNK_HASH_HEADER];
      assert.equal(sha256Hex(chunk), sum);
      assert.equal(off, s.offset);
      s.parts.push(chunk);
      s.chunkHashes.push(sum);
      s.offset += chunk.length;
      return new Response(JSON.stringify({ offset: s.offset, size: s.size }), { status: 200, headers: { "Content-Type": "application/json" } });
    }
    if (opts.method === "POST" && u.pathname.endsWith("/commit")) {
      const id = u.pathname.split("/").slice(-2, -1)[0];
      const s = sessions.get(id);
      const full = Buffer.concat(s.parts);
      const actualSHA = sha256Hex(full);
      const body = JSON.parse(opts.body || "{}");
      if (body.sha256 && body.sha256 !== actualSHA) {
        return new Response(JSON.stringify({ error: "file checksum mismatch" }), { status: 422, headers: { "Content-Type": "application/json" } });
      }
      return new Response(JSON.stringify({ path: `/uploads/${id}.bin`, name: "same.bin", size: full.length, sha256: actualSHA }), {
        status: 200, headers: { "Content-Type": "application/json" },
      });
    }
    throw new Error(`unexpected ${opts.method} ${url}`);
  };

  // Upload chunk 0 of file A, then abort before chunk 1.
  const fA = new File([fileA], "same.bin", { lastModified: 1700000000000 });
  const ctl = new AbortController();
  await assert.rejects(() => xfer.uploadFile(fA, {
    chunkSize,
    retryDelays: [1],
    signal: ctl.signal,
    fetch: mockFetch,
    onProgress: (p) => { if (p.loaded >= chunkSize) ctl.abort(new DOMException("stop", "AbortError")); },
  }));

  // Now re-select file B (same name, lastModified, head & tail 64 KiB) and upload!
  const fB = new File([fileB], "same.bin", { lastModified: 1700000000000 });
  const res = await xfer.uploadFile(fB, {
    chunkSize,
    retryDelays: [1],
    fetch: mockFetch,
  });
  assert.equal(res.sha256, shaB, "resumed upload spliced bytes from stale file A instead of uploading file B cleanly");
});

test("R1 P1-4: OPFS resume detects corrupted local prefix and redownloads cleanly", async () => {
  const xfer = loadXfer();
  const chunkSize = 1024 * 1024;
  const payload = crypto.randomBytes(chunkSize * 2);
  const wantSHA = sha256Hex(payload);
  const etag = `"${wantSHA}"`;

  let meta = null;
  let data = new Uint8Array(0);
  const backend = {
    async readMeta() { return meta ? { ...meta } : null; },
    async writeMeta(m) { meta = { ...m }; },
    async currentSize() { return data.byteLength; },
    async writeAt(offset, u8, truncate) {
      if (truncate) data = new Uint8Array(0);
      const next = new Uint8Array(Math.max(data.byteLength, offset + u8.byteLength));
      next.set(data, 0);
      next.set(u8, offset);
      data = next;
    },
    async getFile() { return new Blob([data]); },
    async cleanup() { meta = null; data = new Uint8Array(0); },
  };

  const mockFetch = async (url, opts = {}) => {
    if ((opts.method || "GET") === "HEAD") {
      return new Response(null, { status: 200, headers: { "Content-Length": String(payload.length), "Accept-Ranges": "bytes", "ETag": etag, "X-Duomu-SHA256": wantSHA } });
    }
    const m = /^bytes=(\d+)-(\d+)$/.exec(opts.headers?.Range || "");
    const start = Number(m[1]);
    const end = Math.min(Number(m[2]), payload.length - 1);
    return new Response(payload.subarray(start, end + 1), {
      status: 206,
      headers: { "Content-Range": `bytes ${start}-${end}/${payload.length}`, "Accept-Ranges": "bytes", "ETag": etag, "X-Duomu-SHA256": wantSHA },
    });
  };

  // Download chunk 0, then abort.
  const ctl = new AbortController();
  await assert.rejects(() => xfer.downloadFile("/api/file?path=~/corrupt.bin&download=1", "corrupt.bin", {
    size: payload.length,
    chunkSize,
    retryDelays: [1],
    backend,
    signal: ctl.signal,
    fetch: mockFetch,
    onProgress: (p) => { if (p.loaded >= chunkSize) ctl.abort(new DOMException("stop", "AbortError")); },
  }));
  // Corrupt the persisted OPFS prefix bytes!
  for (let i = 0; i < 1000; i++) data[i] ^= 0xff;

  let delivered = null;
  await xfer.downloadFile("/api/file?path=~/corrupt.bin&download=1", "corrupt.bin", {
    size: payload.length,
    chunkSize,
    retryDelays: [1],
    backend,
    cleanupDelayMs: 0,
    fetch: mockFetch,
    triggerBlob: (b) => { delivered = b; },
  });
  assert.ok(delivered);
  assert.equal(sha256Hex(Buffer.from(await delivered.arrayBuffer())), wantSHA, "OPFS resume delivered corrupted prefix bytes");
});

test("R1 P1-7: download without OPFS hands off to native/ticket streaming and bounds legacy memory fallback", async () => {
  const xfer = loadXfer({ navigator: { onLine: true } }); // no navigator.storage.getDirectory (e.g. iOS Safari)
  const bigSize = 256 * 1024 * 1024; // 256 MiB

  // Case A: Cookie-authed same-hub without OPFS -> direct native browser download (0 JS RAM).
  let nativeURL = "";
  const rCookie = await xfer.downloadFile("/api/file?path=~/huge.bin&download=1", "huge.bin", {
    size: bigSize,
    triggerURL: (u) => { nativeURL = u; },
    fetch: () => { throw new Error("must not fetch in JS when handing off to native download"); },
  });
  assert.equal(rCookie.native, true);
  assert.equal(nativeURL, "/api/file?path=~/huge.bin&download=1");

  // Case B: Header-authed cross-hub without OPFS -> mints one-time proof-bound ticket and submits native POST form (0 JS RAM).
  let ticketPost = null;
  const rTicket = await xfer.downloadFile("https://remote.example/api/file?path=~/huge.bin&download=1", "huge.bin", {
    size: bigSize,
    headers: { Authorization: "Bearer remote-tok" },
    mintTicket: async () => ({ url: "https://remote.example/api/file/dl/one-time-tok-123", proof: "a".repeat(64) }),
    triggerTicketPost: (u, proof) => { ticketPost = { u, proof }; },
    triggerURL: () => { throw new Error("should use triggerTicketPost when proof is present"); },
    fetch: () => { throw new Error("must not buffer chunks in JS when one-time ticket is available"); },
  });
  assert.equal(rTicket.native, true);
  assert.equal(rTicket.ticket, true);
  assert.deepEqual(ticketPost, { u: "https://remote.example/api/file/dl/one-time-tok-123", proof: "a".repeat(64) });

  // Case C: Legacy remote Hub without ticket route -> enforces 32 MiB bounded memory cap.
  let fetched = 0;
  await assert.rejects(
    () => xfer.downloadFile("https://remote.example/api/file?path=~/huge.bin&download=1", "huge.bin", {
      size: 40 * 1024 * 1024,
      headers: { Authorization: "Bearer remote-tok" },
      mintTicket: async () => "",
      triggerURL: () => {},
      retryDelays: [1],
      fetch: async () => { fetched++; return new Response(new Uint8Array(1)); },
      triggerBlob: () => {},
    }),
    /OPFS|内存|memory|上限|limit|打开/i,
    "legacy remote Hub without ticket must enforce bounded memory fallback cap",
  );
  assert.equal(fetched, 0, "should reject upfront when known size exceeds memory fallback cap");
});

test("R1 Failover: web upload auto-restarts from byte 0 when server loses session (JSON 404)", async () => {
  const xfer = loadXfer();
  const chunkSize = 8192;
  const payload = crypto.randomBytes(chunkSize * 2 + 500);
  const wantSHA = sha256Hex(payload);
  const file = new File([payload], "failover.bin", { lastModified: 1700000000001 });

  let sessions = new Map();
  let wipedOnce = false;
  let creates = 0;

  const mockFetch = async (url, opts) => {
    const u = new URL(url, "https://hub.test");
    if (opts.method === "POST" && u.pathname === "/api/uploads/xfer/sessions") {
      creates++;
      const body = JSON.parse(opts.body);
      const id = sha256Hex(Buffer.from(`${body.key}:${creates}`)).slice(0, 32);
      const s = { id, size: body.size, buf: Buffer.alloc(0), chunkHashes: [] };
      sessions.set(id, s);
      return new Response(JSON.stringify({ id, offset: 0, size: s.size, chunk_size: chunkSize, chunk_hashes: [] }), {
        status: 200, headers: { "Content-Type": "application/json" },
      });
    }
    const m = /^\/api\/uploads\/xfer\/sessions\/([0-9a-f]{32})(\/commit)?$/.exec(u.pathname);
    if (opts.method === "PUT") {
      const off = Number(u.searchParams.get("offset"));
      if (!wipedOnce && off === chunkSize) {
        wipedOnce = true;
        sessions = new Map(); // simulate HA failover wiping .xfer/
      }
      const s = sessions.get(m[1]);
      if (!s) {
        return new Response(JSON.stringify({ error: "upload session not found" }), {
          status: 404, headers: { "Content-Type": "application/json" },
        });
      }
      const chunk = Buffer.from(opts.body);
      s.buf = Buffer.concat([s.buf, chunk]);
      s.chunkHashes.push(sha256Hex(chunk));
      return new Response(JSON.stringify({ offset: s.buf.length, size: s.size }), {
        status: 200, headers: { "Content-Type": "application/json" },
      });
    }
    if (opts.method === "POST" && m[2] === "/commit") {
      const s = sessions.get(m[1]);
      const body = JSON.parse(opts.body || "{}");
      const got = sha256Hex(s.buf);
      assert.equal(body.sha256, got);
      assert.equal(got, wantSHA);
      return new Response(JSON.stringify({ path: "/uploads/failover.bin", size: s.size, sha256: got }), {
        status: 200, headers: { "Content-Type": "application/json" },
      });
    }
    throw new Error(`unexpected ${opts.method} ${url}`);
  };

  const res = await xfer.uploadFile(file, { chunkSize, retryDelays: [1], fetch: mockFetch });
  assert.equal(creates, 2, "must recreate session once after failover 404");
  assert.equal(res.sha256, wantSHA);
});

test("R1 P1-8: file reader download progress preserves #fv-path breadcrumb buttons", async () => {
  const src = readFileSync(new URL("../../web/app-file-preview-rendering.js", import.meta.url), "utf8");
  assert.equal(
    /metaEl\.textContent\s*=/.test(src),
    false,
    "app-file-preview-rendering.js must not overwrite metaEl.textContent because that destroys #fv-path button.fv-crumb DOM and listeners",
  );
  assert.match(src, /fv-dl-progress/, "download progress should render into dedicated .fv-dl-progress badge inside metaEl");
});

test("R1 P1-9: OPFS sweeps expired and cross-principal staging entries on startup/download", async () => {
  const files = new Map();
  const makeHandle = (name) => ({
    kind: "file",
    name,
    async getFile() {
      const entry = files.get(name);
      if (!entry) throw new Error("NotFoundError");
      return {
        size: entry.data.byteLength,
        lastModified: entry.mtime,
        async text() { return new TextDecoder().decode(entry.data); },
        async arrayBuffer() { return entry.data.buffer.slice(entry.data.byteOffset, entry.data.byteOffset + entry.data.byteLength); },
      };
    },
    async createWritable() {
      let buf = new Uint8Array(0);
      return {
        async write(chunk) {
          const u8 = typeof chunk === "string" ? new TextEncoder().encode(chunk) : new Uint8Array(chunk);
          buf = u8;
        },
        async close() { files.set(name, { data: buf, mtime: Date.now() }); },
        async abort() {},
      };
    },
  });
  const root = {
    async getFileHandle(name, opts) {
      if (!files.has(name)) {
        if (!opts?.create) throw new Error("NotFoundError");
        files.set(name, { data: new Uint8Array(0), mtime: Date.now() });
      }
      return makeHandle(name);
    },
    async removeEntry(name) { files.delete(name); },
    async *entries() {
      for (const name of [...files.keys()]) yield [name, makeHandle(name)];
    },
  };

  const expiredAt = Date.now() - 8 * 60 * 60 * 1000;
  files.set("duomu-dl-otheruser-aaaa.part", { data: new Uint8Array(1024), mtime: Date.now() });
  files.set("duomu-dl-otheruser-aaaa.meta.json", { data: new TextEncoder().encode(JSON.stringify({ principal: "otheruser", updatedAt: Date.now(), size: 1024 })), mtime: Date.now() });
  files.set("duomu-dl-curuser-bbbb.part", { data: new Uint8Array(1024), mtime: expiredAt });
  files.set("duomu-dl-curuser-bbbb.meta.json", { data: new TextEncoder().encode(JSON.stringify({ principal: "curuser", updatedAt: expiredAt, size: 1024 })), mtime: expiredAt });

  const xfer = loadXfer({
    TextDecoder,
    navigator: { onLine: true, storage: { getDirectory: async () => root } },
  });
  assert.equal(typeof xfer.sweepDownloadCache, "function", "duomuXfer must expose sweepDownloadCache for startup/logout/quota cleanup");
  await xfer.sweepDownloadCache({ principal: "curuser" });
  assert.equal(files.has("duomu-dl-otheruser-aaaa.part"), false, "cross-principal OPFS entry must be purged");
  assert.equal(files.has("duomu-dl-curuser-bbbb.part"), false, "expired OPFS entry must be purged");
});

test("R2 P1-1: concurrent same-fingerprint upload never delivers A's committed file to B", async () => {
  const xfer = loadXfer();
  const chunkSize = 4 * 1024 * 1024;
  const size = chunkSize * 2;
  const bufA = Buffer.alloc(size, 1);
  const bufB = Buffer.alloc(size, 1);
  bufB[100000] = 2;
  bufB[5000000] = 3;
  const shaA = sha256Hex(bufA);
  const shaB = sha256Hex(bufB);

  const sessions = new Map();
  let seq = 0;
  let releaseB;
  const bPaused = new Promise((r) => { releaseB = r; });
  let bCreated = false;
  let bCreatedResolve;
  const waitBCreated = new Promise((r) => { bCreatedResolve = r; });
  let bPausedFirstPut = false;

  const mockFetch = async (url, opts = {}) => {
    const u = new URL(url, "https://hub.test");
    if (opts.method === "POST" && u.pathname === "/api/uploads/xfer/sessions") {
      const body = JSON.parse(opts.body);
      const id = sha256Hex(Buffer.from(`${body.key}:${body.name}:${body.size}:${body.sha256 || ""}`)).slice(0, 32);
      let s = sessions.get(id);
      if (!s) {
        s = { id, size: body.size, parts: [], chunkHashes: [], offset: 0, committed: false, result: null };
        sessions.set(id, s);
      }
      if (!bCreated) {
        bCreated = true;
        bCreatedResolve();
      }
      if (s.committed) {
        return new Response(JSON.stringify({ id: s.id, offset: s.size, size: s.size, chunk_size: chunkSize, committed: true, result: s.result }), {
          status: 200, headers: { "Content-Type": "application/json" },
        });
      }
      return new Response(JSON.stringify({ id: s.id, offset: s.offset, size: s.size, chunk_size: chunkSize, chunk_hashes: s.chunkHashes }), {
        status: 200, headers: { "Content-Type": "application/json" },
      });
    }
    const m = /^\/api\/uploads\/xfer\/sessions\/([0-9a-f]{32})(\/commit)?$/.exec(u.pathname);
    const s = sessions.get(m[1]);
    if (opts.method === "PUT") {
      // Pause B's first PUT so A uploads and commits the shared session first!
      const chunk = Buffer.from(opts.body);
      if (!bPausedFirstPut && chunk[100000] === 2) {
        bPausedFirstPut = true;
        await bPaused;
      }
      if (s.committed) {
        return new Response(JSON.stringify({ error: "upload session already committed", committed: true, expected_offset: s.size, result: s.result }), {
          status: 409, headers: { "Content-Type": "application/json" },
        });
      }
      const off = Number(u.searchParams.get("offset"));
      if (off !== s.offset) {
        return new Response(JSON.stringify({ expected_offset: s.offset }), { status: 409, headers: { "Content-Type": "application/json" } });
      }
      s.parts.push(chunk);
      s.chunkHashes.push(sha256Hex(chunk));
      s.offset += chunk.length;
      return new Response(JSON.stringify({ offset: s.offset, size: s.size }), { status: 200, headers: { "Content-Type": "application/json" } });
    }
    if (opts.method === "POST" && m[2] === "/commit") {
      const body = JSON.parse(opts.body || "{}");
      if (s.committed) {
        if (body.sha256 && body.sha256 !== s.result.sha256) {
          return new Response(JSON.stringify({ error: "file checksum mismatch" }), { status: 422, headers: { "Content-Type": "application/json" } });
        }
        return new Response(JSON.stringify(s.result), { status: 200, headers: { "Content-Type": "application/json" } });
      }
      const full = Buffer.concat(s.parts);
      const got = sha256Hex(full);
      s.committed = true;
      s.result = { path: `/uploads/${++seq}-same.bin`, size: full.length, sha256: got };
      return new Response(JSON.stringify(s.result), { status: 200, headers: { "Content-Type": "application/json" } });
    }
    throw new Error(`unexpected ${opts.method} ${url}`);
  };

  const fileA = new File([bufA], "same.bin", { lastModified: 1700000000000 });
  const fileB = new File([bufB], "same.bin", { lastModified: 1700000000000 });

  const pB = xfer.uploadFile(fileB, { chunkSize, retryDelays: [1], fetch: mockFetch });
  await waitBCreated;
  const resA = await xfer.uploadFile(fileA, { chunkSize, retryDelays: [1], fetch: mockFetch });
  assert.equal(resA.sha256, shaA);
  releaseB();
  const resB = await pB;
  assert.equal(resB.sha256, shaB, "B must never receive A's committed file on concurrent same-fingerprint 409");
  assert.notEqual(resB.path, resA.path, "B must publish its own distinct artifact path");
});

test("R2 P1-2: OPFS download fails on final HEAD outage and retries on version drift without delivering mixed bytes", async () => {
  const xfer = loadXfer();
  const chunkSize = 1024 * 1024;
  const v1 = Buffer.alloc(chunkSize * 2, 1);
  const v2 = Buffer.alloc(chunkSize * 2, 1);
  v2[100000] = 2;
  v2[chunkSize + 100000] = 3;
  const sha2 = sha256Hex(v2);

  // Case A: new server (X-Duomu-Xfer: 1), no X-Duomu-SHA256 on GET, final HEAD fails -> MUST reject & keep staging!
  const backendA = makeMemoryBackend();
  let deliveredA = null;
  const mockFailHead = async (url, opts = {}) => {
    if ((opts.method || "GET") === "HEAD") {
      throw new TypeError("network down during final sha256 check");
    }
    const m = /^bytes=(\d+)-(\d+)$/.exec(opts.headers?.Range || "");
    const start = Number(m[1]), end = Math.min(Number(m[2]), v1.length - 1);
    const src = start === 0 ? v1 : v2; // mixed!
    return new Response(src.subarray(start, end + 1), {
      status: 206,
      headers: {
        "Content-Range": `bytes ${start}-${end}/${v1.length}`,
        "Accept-Ranges": "bytes",
        "ETag": '"v1-tag"',
        "X-Duomu-Xfer": "1",
      },
    });
  };
  await assert.rejects(() => xfer.downloadFile("/api/file?path=~/mix.bin&download=1", "mix.bin", {
    size: v1.length,
    chunkSize,
    retryDelays: [1],
    backend: backendA,
    cleanupDelayMs: 0,
    fetch: mockFailHead,
    triggerBlob: (b) => { deliveredA = b; },
  }));
  assert.equal(deliveredA, null, "must NEVER deliver unverified/mixed file when final HEAD fails");
  assert.equal(backendA.cleaned, false, "transient HEAD failure should keep OPFS staging for retry");

  // Case B: final HEAD returns new ETag -> must discard mixed file and re-pull v2 cleanly!
  const backendB = makeMemoryBackend();
  let round = 0;
  let deliveredB = null;
  const mockDrift = async (url, opts = {}) => {
    if ((opts.method || "GET") === "HEAD") {
      return new Response(null, {
        status: 200,
        headers: {
          "Content-Length": String(v2.length),
          "Accept-Ranges": "bytes",
          "ETag": '"v2-tag"',
          "X-Duomu-Xfer": "1",
          "X-Duomu-SHA256": sha2,
        },
      });
    }
    const m = /^bytes=(\d+)-(\d+)$/.exec(opts.headers?.Range || "");
    const start = Number(m[1]), end = Math.min(Number(m[2]), v2.length - 1);
    if (start === 0) round++;
    const isMixedFirstRound = round === 1;
    const src = isMixedFirstRound && start === 0 ? v1 : v2;
    return new Response(src.subarray(start, end + 1), {
      status: 206,
      headers: {
        "Content-Range": `bytes ${start}-${end}/${v2.length}`,
        "Accept-Ranges": "bytes",
        "ETag": isMixedFirstRound ? '"v1-tag"' : '"v2-tag"',
        "X-Duomu-Xfer": "1",
      },
    });
  };
  await xfer.downloadFile("/api/file?path=~/drift.bin&download=1", "drift.bin", {
    size: v2.length,
    chunkSize,
    retryDelays: [1],
    backend: backendB,
    cleanupDelayMs: 0,
    fetch: mockDrift,
    triggerBlob: (b) => { deliveredB = b; },
  });
  assert.ok(deliveredB);
  assert.equal(sha256Hex(Buffer.from(await deliveredB.arrayBuffer())), sha2, "must discard drifted bytes and deliver clean v2");
});

test("R2 P1-5: downloading from another Hub does not wipe active local Hub OPFS staging", async () => {
  const files = new Map();
  const makeHandle = (name) => ({
    kind: "file",
    name,
    async getFile() {
      const entry = files.get(name);
      if (!entry) throw new Error("NotFoundError");
      const data = entry.data;
      return {
        size: data.byteLength,
        lastModified: entry.mtime,
        slice(s, e) {
          const sub = data.subarray(s, e);
          return { async arrayBuffer() { return sub.buffer.slice(sub.byteOffset, sub.byteOffset + sub.byteLength); } };
        },
        async text() { return new TextDecoder().decode(data); },
        async arrayBuffer() { return data.buffer.slice(data.byteOffset, data.byteOffset + data.byteLength); },
      };
    },
    async createWritable(opts = {}) {
      const prev = opts.keepExistingData && files.has(name) ? new Uint8Array(files.get(name).data) : new Uint8Array(0);
      let buf = prev;
      let pos = 0;
      return {
        async seek(off) { pos = off; },
        async truncate(sz) { buf = buf.slice(0, sz); },
        async write(chunk) {
          const u8 = typeof chunk === "string" ? new TextEncoder().encode(chunk) : new Uint8Array(chunk);
          const next = new Uint8Array(Math.max(buf.byteLength, pos + u8.byteLength));
          next.set(buf, 0);
          next.set(u8, pos);
          buf = next;
          pos += u8.byteLength;
        },
        async close() { files.set(name, { data: buf, mtime: Date.now() }); },
        async abort() {},
      };
    },
  });
  const root = {
    async getFileHandle(name, opts) {
      if (!files.has(name)) {
        if (!opts?.create) throw new Error("NotFoundError");
        files.set(name, { data: new Uint8Array(0), mtime: Date.now() });
      }
      return makeHandle(name);
    },
    async removeEntry(name) { files.delete(name); },
    async *entries() {
      for (const name of [...files.keys()]) yield [name, makeHandle(name)];
    },
  };

  const xfer = loadXfer({
    navigator: { onLine: true, storage: { getDirectory: async () => root } },
  });

  const chunkSize = 1024 * 1024;
  const payloadA = crypto.randomBytes(chunkSize * 2);
  const payloadB = crypto.randomBytes(chunkSize * 2);
  const shaA = sha256Hex(payloadA);
  const shaB = sha256Hex(payloadB);

  let releaseA;
  const pauseA = new Promise((r) => { releaseA = r; });
  let aChunk0Done;
  const waitAChunk0 = new Promise((r) => { aChunk0Done = r; });

  const servePayload = (buf, sha, tag, onRange) => async (url, opts = {}) => {
    if ((opts.method || "GET") === "HEAD") {
      return new Response(null, { status: 200, headers: { "Content-Length": String(buf.length), "ETag": tag, "X-Duomu-SHA256": sha, "X-Duomu-Xfer": "1" } });
    }
    const m = /^bytes=(\d+)-(\d+)$/.exec(opts.headers?.Range || "");
    const start = Number(m[1]), end = Math.min(Number(m[2]), buf.length - 1);
    if (onRange) await onRange(start);
    return new Response(buf.subarray(start, end + 1), {
      status: 206,
      headers: { "Content-Range": `bytes ${start}-${end}/${buf.length}`, "ETag": tag, "X-Duomu-SHA256": sha, "X-Duomu-Xfer": "1" },
    });
  };

  let gotA = null, gotB = null;
  const pA = xfer.downloadFile("/api/file?path=~/a.bin&download=1", "a.bin", {
    size: payloadA.length,
    chunkSize,
    principal: "user-1",
    scope: "local",
    retryDelays: [1],
    cleanupDelayMs: 0,
    fetch: servePayload(payloadA, shaA, '"etagA"', async (start) => {
      if (start === chunkSize) {
        aChunk0Done();
        await pauseA;
      }
    }),
    triggerBlob: (b) => { gotA = b; },
  });

  await waitAChunk0;
  // While A is paused between chunk 0 and chunk 1 on local Hub, B downloads from a remote Hub!
  await xfer.downloadFile("https://remote.example/api/file?path=~/b.bin&download=1", "b.bin", {
    size: payloadB.length,
    chunkSize,
    principal: "user-1",
    scope: "hub-remote",
    headers: { Authorization: "Bearer rtok" },
    retryDelays: [1],
    cleanupDelayMs: 0,
    fetch: servePayload(payloadB, shaB, '"etagB"'),
    triggerBlob: (b) => { gotB = b; },
  });
  assert.ok(gotB);
  assert.equal(sha256Hex(Buffer.from(await gotB.arrayBuffer())), shaB);

  // Release A: its OPFS files must still be intact and A must complete cleanly!
  releaseA();
  await pA;
  assert.ok(gotA);
  assert.equal(sha256Hex(Buffer.from(await gotA.arrayBuffer())), shaA);

  // Also verify app-file-preview-rendering.js separates principal from hub scope
  // instead of overwriting principal with `hub-${r.hub.key}` (which wiped local OPFS).
  const previewSrc = readFileSync(new URL("../../web/app-file-preview-rendering.js", import.meta.url), "utf8");
  assert.equal(
    /principal:\s*r\.hub\s*\?\s*`hub-/.test(previewSrc),
    false,
    "app-file-preview-rendering.js must pass hub partition via scope, not overwrite principal",
  );
});

test("R2 P1-6: HTTP 507 quota exceeded fails immediately without retry storm", async () => {
  const xfer = loadXfer();
  const chunkSize = 4096;
  const payload = crypto.randomBytes(chunkSize * 2);
  const file = new File([payload], "huge.bin", { lastModified: 1700000000002 });
  let putCalls = 0;

  await assert.rejects(() => xfer.uploadFile(file, {
    chunkSize,
    retryDelays: [1, 1, 1, 1, 1, 1],
    fetch: async (url, opts) => {
      if (opts.method === "POST") {
        return new Response(JSON.stringify({ id: "0123456789abcdef0123456789abcdef", offset: 0, size: payload.length, chunk_size: chunkSize, chunk_hashes: [] }), {
          status: 200, headers: { "Content-Type": "application/json" },
        });
      }
      putCalls++;
      return new Response(JSON.stringify({ error: "transfer staging quota exceeded" }), {
        status: 507, headers: { "Content-Type": "application/json" },
      });
    },
  }));
  assert.equal(putCalls, 1, "507 Insufficient Storage must fail fast without retrying 7 times");
});

test("R3 Web Download: equal-length mutation + final HEAD 503 + retry/reload never delivers spliced bytes", async () => {
  const xfer = loadXfer();
  const chunkSize = 8192;
  const size = chunkSize * 2;
  const v1 = Buffer.alloc(size, 1);
  const v2 = Buffer.alloc(size, 1);
  v2[500] = 2;
  v2[chunkSize + 500] = 3;
  const shaV2 = sha256Hex(v2);

  let current = Buffer.from(v1);
  let head503 = true;
  let mutated = false;
  let headCalls = 0;
  let delivered = null;
  const backend = makeMemoryBackend();

  const mockFetch = async (url, opts = {}) => {
    const method = (opts.method || "GET").toUpperCase();
    if (method === "HEAD") {
      headCalls++;
      if (head503) return new Response("unavailable", { status: 503 });
      return new Response(null, {
        status: 200,
        headers: {
          "Content-Length": String(current.length),
          "ETag": '"same-etag"',
          "X-Duomu-Xfer": "1",
          "X-Duomu-SHA256": sha256Hex(current),
        },
      });
    }
    const m = /^bytes=(\d+)-(\d+)$/.exec(opts.headers?.Range || "");
    const start = Number(m[1]), end = Math.min(Number(m[2]), current.length - 1);
    if (start === chunkSize && !mutated) {
      mutated = true;
      current = Buffer.from(v2);
    }
    const slice = current.subarray(start, end + 1);
    return new Response(slice, {
      status: 206,
      headers: {
        "Content-Range": `bytes ${start}-${end}/${current.length}`,
        "ETag": '"same-etag"',
        "X-Duomu-Xfer": "1",
      },
    });
  };

  // Round 1: chunk 0 gets [1], chunk 1 mutates to [2,3] and reads [3], final HEAD 503 -> must fail.
  await assert.rejects(() => xfer.downloadFile("https://hub.test/api/file?path=~/r3.bin&download=1", "r3.bin", {
    size,
    chunkSize,
    principal: "u1",
    scope: "local",
    backend,
    retryDelays: [1],
    cleanupDelayMs: 0,
    fetch: mockFetch,
    triggerBlob: (b) => { delivered = b; },
  }));
  assert.equal(delivered, null, "round 1 must not deliver spliced file");

  // Round 2 (HEAD still 503, simulating reload/fresh call against same OPFS): must still probe and fail!
  const headsBefore = headCalls;
  await assert.rejects(() => xfer.downloadFile("https://hub.test/api/file?path=~/r3.bin&download=1", "r3.bin", {
    size,
    chunkSize,
    principal: "u1",
    scope: "local",
    backend,
    retryDelays: [1],
    cleanupDelayMs: 0,
    fetch: mockFetch,
    triggerBlob: (b) => { delivered = b; },
  }));
  assert.ok(headCalls > headsBefore, "round 2 must re-verify source with HEAD");
  assert.equal(delivered, null, "round 2 must never deliver spliced file while HEAD is 503");

  // Round 3: HEAD recovers -> detects SHA mismatch, wipes OPFS, re-pulls clean [2,3].
  head503 = false;
  await xfer.downloadFile("https://hub.test/api/file?path=~/r3.bin&download=1", "r3.bin", {
    size,
    chunkSize,
    principal: "u1",
    scope: "local",
    backend,
    retryDelays: [1],
    cleanupDelayMs: 0,
    fetch: mockFetch,
    triggerBlob: (b) => { delivered = b; },
  });
  assert.ok(delivered, "round 3 must deliver clean file after HEAD recovers");
  assert.equal(sha256Hex(Buffer.from(await delivered.arrayBuffer())), shaV2);
});

test("R3 P1-2: everyday files <= 16 MiB use 1-RTT direct POST, fail loudly on drop/truncation, and async SHA matches Node crypto", async () => {
  const xfer = loadXfer();
  assert.equal(xfer.DIRECT_UPLOAD_MAX, 16 * 1024 * 1024, "DIRECT_UPLOAD_MAX should be 16 MiB");

  // 5 MiB, 8 MiB, and 16 MiB (default opts, no chunkSize override) take 1-RTT direct POST /api/uploads.
  for (const mb of [5, 8, 16]) {
    const calls = [];
    const buf = new Uint8Array(mb * 1024 * 1024);
    buf[0] = mb;
    buf[buf.length - 1] = mb + 1;
    const file = new File([buf], `everyday-${mb}m.bin`);
    const res = await xfer.uploadFile(file, {
      fetch: async (url, opts) => {
        calls.push({ url, method: opts.method });
        return new Response(JSON.stringify({ path: `/uploads/everyday-${mb}m.bin`, size: buf.length }), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        });
      },
    });
    assert.equal(calls.length, 1, `${mb} MiB must use single direct POST`);
    assert.equal(calls[0].method, "POST");
    assert.ok(calls[0].url.startsWith("/api/uploads?"), `${mb} MiB must not hit /xfer/sessions`);
    assert.equal(res.path, `/uploads/everyday-${mb}m.bin`);
  }

  // Direct upload network drop or truncated server size fails loudly and succeeds on retry.
  const buf8 = crypto.randomBytes(8 * 1024 * 1024);
  const file8 = new File([buf8], "drop-8m.bin");
  let attempt = 0;
  const flakyDirectFetch = async () => {
    attempt++;
    if (attempt === 1) throw new TypeError("Failed to fetch");
    if (attempt === 2) {
      return new Response(JSON.stringify({ path: "/uploads/drop-8m.bin", size: 1024 }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      });
    }
    return new Response(JSON.stringify({ path: "/uploads/drop-8m.bin", size: buf8.length }), {
      status: 200,
      headers: { "Content-Type": "application/json" },
    });
  };
  await assert.rejects(() => xfer.uploadFile(file8, { fetch: flakyDirectFetch }), /Failed to fetch/);
  await assert.rejects(() => xfer.uploadFile(file8, { fetch: flakyDirectFetch }), /不完整|incomplete/i);
  const retried = await xfer.uploadFile(file8, { fetch: flakyDirectFetch });
  assert.equal(retried.size, buf8.length);
  assert.equal(attempt, 3);

  // createAsyncSha256 matches Node crypto across multi-chunk streaming updates.
  const big = crypto.randomBytes(512 * 1024 + 123);
  const asyncH = xfer.createAsyncSha256();
  await asyncH.update(big.subarray(0, 200000));
  await asyncH.update(big.subarray(200000));
  assert.equal(await asyncH.hex(), sha256Hex(big));
});

function makeUploadDownloadHarness(chunkSize) {
  const sessions = new Map();
  let nextId = 1;
  const uploadFetch = async (url, opts = {}) => {
    const u = new URL(url, "https://hub.test");
    if (opts.method === "POST" && u.pathname === "/api/uploads/xfer/sessions") {
      const body = JSON.parse(opts.body);
      const id = String(nextId++).padStart(32, "a");
      const s = { id, size: body.size, parts: [], chunkHashes: [], offset: 0 };
      sessions.set(id, s);
      return new Response(JSON.stringify({ id, offset: 0, size: s.size, chunk_size: chunkSize, chunk_hashes: [] }), {
        status: 200, headers: { "Content-Type": "application/json" },
      });
    }
    const m = /^\/api\/uploads\/xfer\/sessions\/([0-9a-f]{32})(\/commit)?$/.exec(u.pathname);
    const s = sessions.get(m[1]);
    if (opts.method === "PUT") {
      const chunk = Buffer.from(opts.body);
      s.parts.push(chunk);
      s.chunkHashes.push(sha256Hex(chunk));
      s.offset += chunk.length;
      return new Response(JSON.stringify({ offset: s.offset, size: s.size }), {
        status: 200, headers: { "Content-Type": "application/json" },
      });
    }
    if (opts.method === "POST" && m[2] === "/commit") {
      const body = JSON.parse(opts.body || "{}");
      const full = Buffer.concat(s.parts);
      const got = sha256Hex(full);
      if (body.sha256 !== got) {
        return new Response(JSON.stringify({ error: `sha mismatch: client=${body.sha256} server=${got}` }), {
          status: 422, headers: { "Content-Type": "application/json" },
        });
      }
      return new Response(JSON.stringify({ path: `/uploads/${s.id}.bin`, size: full.length, sha256: got }), {
        status: 200, headers: { "Content-Type": "application/json" },
      });
    }
    throw new Error(`unexpected ${opts.method} ${url}`);
  };
  const makeDownloadFetch = (payload, wantSHA) => async (url, opts = {}) => {
    const method = (opts.method || "GET").toUpperCase();
    if (method === "HEAD") {
      return new Response(null, {
        status: 200,
        headers: { "Content-Length": String(payload.length), "ETag": '"v1"', "X-Duomu-Xfer": "1", "X-Duomu-SHA256": wantSHA },
      });
    }
    const m = /^bytes=(\d+)-(\d+)$/.exec(opts.headers?.Range || "");
    const start = Number(m[1]), end = Math.min(Number(m[2]), payload.length - 1);
    return new Response(payload.subarray(start, end + 1), {
      status: 206,
      headers: {
        "Content-Range": `bytes ${start}-${end}/${payload.length}`,
        "ETag": '"v1"',
        "X-Duomu-Xfer": "1",
        "X-Duomu-SHA256": wantSHA,
      },
    });
  };
  return { uploadFetch, makeDownloadFetch };
}

test("R4: Worker async load failure (e.g. worker-src 'none') downgrades in-flight for upload & download and disables further Worker attempts", async () => {
  const chunkSize = 8192;
  const payload = crypto.randomBytes(chunkSize * 3 + 777);
  const wantSHA = sha256Hex(payload);
  const { uploadFetch, makeDownloadFetch } = makeUploadDownloadHarness(chunkSize);

  let workerCreates = 0;
  let workerTerminates = 0;
  class LoadFailWorker {
    constructor() {
      workerCreates++;
      // Constructor succeeds synchronously (just like Chromium/WebKit under CSP worker-src 'none'),
      // then script load fails asynchronously via error event.
      setTimeout(() => {
        this.onerror?.({ message: "Refused to load worker script (CSP worker-src 'none')", preventDefault() {} });
      }, 2);
    }
    postMessage() {}
    terminate() { workerTerminates++; }
  }

  const xfer = loadXfer({
    Worker: LoadFailWorker,
    URL: { createObjectURL: () => "blob:mock-sha-worker" },
  });

  // Upload #1: fails to load Worker asynchronously, must seamlessly finish on main thread in the SAME call.
  const file1 = new File([payload], "load-fail-1.bin", { lastModified: 1700000100001 });
  const up1 = await xfer.uploadFile(file1, { chunkSize, retryDelays: [1], fetch: uploadFetch });
  assert.equal(up1.sha256, wantSHA);
  assert.equal(workerCreates, 1, "first transfer attempts Worker once before degrading");
  assert.ok(workerTerminates >= 1, "failed Worker must be terminated on fallback");

  // Upload #2: page-level latch prevents retrying Worker again.
  const file2 = new File([payload], "load-fail-2.bin", { lastModified: 1700000100002 });
  const up2 = await xfer.uploadFile(file2, { chunkSize, retryDelays: [1], fetch: uploadFetch });
  assert.equal(up2.sha256, wantSHA);
  assert.equal(workerCreates, 1, "must not re-attempt Worker after page-level downgrade");

  // Download (fresh page sandbox where download hits Worker load failure first):
  let dlWorkerCreates = 0;
  class DlLoadFailWorker {
    constructor() {
      dlWorkerCreates++;
      setTimeout(() => {
        this.onerror?.({ message: "worker load failed", preventDefault() {} });
      }, 2);
    }
    postMessage() {}
    terminate() {}
  }
  const xferDl = loadXfer({
    Worker: DlLoadFailWorker,
    URL: { createObjectURL: () => "blob:mock-sha-worker-dl" },
  });
  let delivered1 = null;
  await xferDl.downloadFile("https://hub.test/api/file?path=~/r4-dl1.bin&download=1", "r4-dl1.bin", {
    size: payload.length,
    chunkSize,
    principal: "u1",
    scope: "local",
    backend: makeMemoryBackend(),
    retryDelays: [1],
    cleanupDelayMs: 0,
    fetch: makeDownloadFetch(payload, wantSHA),
    triggerBlob: (b) => { delivered1 = b; },
  });
  assert.ok(delivered1);
  assert.equal(sha256Hex(Buffer.from(await delivered1.arrayBuffer())), wantSHA);
  assert.equal(dlWorkerCreates, 1);

  // Second download on same page must not construct another Worker.
  let delivered2 = null;
  await xferDl.downloadFile("https://hub.test/api/file?path=~/r4-dl2.bin&download=1", "r4-dl2.bin", {
    size: payload.length,
    chunkSize,
    principal: "u1",
    scope: "local",
    backend: makeMemoryBackend(),
    retryDelays: [1],
    cleanupDelayMs: 0,
    fetch: makeDownloadFetch(payload, wantSHA),
    triggerBlob: (b) => { delivered2 = b; },
  });
  assert.ok(delivered2);
  assert.equal(sha256Hex(Buffer.from(await delivered2.arrayBuffer())), wantSHA);
  assert.equal(dlWorkerCreates, 1, "download page must not retry Worker after downgrade");
});

test("R4: Worker mid-stream runtime error and unresponsive timeout preserve already-hashed chunks without duplication or omission", async () => {
  const chunkSize = 8192;
  const payload = crypto.randomBytes(chunkSize * 4 + 333);
  const wantSHA = sha256Hex(payload);
  const { uploadFetch, makeDownloadFetch } = makeUploadDownloadHarness(chunkSize);

  // Build a mock Worker that executes real Worker source in a VM context,
  // completes chunk #1 normally (returning state checkpoint), then crashes or
  // hangs on chunk #2!
  function makeFlakyWorkerClass(failMode, counter) {
    let scriptText = "";
    const fakeURL = {
      createObjectURL(blob) {
        blob.text().then((t) => { scriptText = t; });
        return "blob:real-worker-sim";
      },
    };
    class FlakyWorker {
      constructor() {
        counter.creates++;
        this.updates = 0;
        this.terminated = false;
        this.selfCtx = {
          Uint32Array, Uint8Array, DataView, ArrayBuffer, Math, Error, String, Array,
          postMessage: (msg) => {
            if (this.terminated) return;
            setTimeout(() => {
              if (!this.terminated) this.onmessage?.({ data: msg });
            }, 1);
          },
        };
        this.selfCtx.self = this.selfCtx;
        this.loaded = false;
      }
      postMessage(msg) {
        if (this.terminated) return;
        const run = () => {
          if (this.terminated) return;
          if (!this.loaded) {
            vm.runInNewContext(scriptText, this.selfCtx);
            this.loaded = true;
          }
          if (msg.op === "update") {
            this.updates++;
            if (this.updates === 2) {
              if (failMode === "onerror") {
                setTimeout(() => {
                  if (!this.terminated) this.onerror?.({ message: "worker crashed mid-stream", preventDefault() {} });
                }, 1);
                return;
              }
              if (failMode === "msg-error") {
                setTimeout(() => {
                  if (!this.terminated) this.onmessage?.({ data: { id: msg.id, error: "runtime boom" } });
                }, 1);
                return;
              }
              if (failMode === "hang") {
                // Never reply -> watchdog timeout must downgrade and finish!
                return;
              }
            }
          }
          this.selfCtx.onmessage?.({ data: msg });
        };
        if (scriptText) run();
        else setTimeout(run, 5);
      }
      terminate() { this.terminated = true; }
    }
    return { Worker: FlakyWorker, URL: fakeURL };
  }

  for (const mode of ["onerror", "msg-error"]) {
    const upCounter = { creates: 0 };
    const xferUp = loadXfer(makeFlakyWorkerClass(mode, upCounter));
    const file = new File([payload], `mid-${mode}.bin`, { lastModified: 1700000200001 });
    const res = await xferUp.uploadFile(file, { chunkSize, retryDelays: [1], fetch: uploadFetch });
    assert.equal(res.sha256, wantSHA, `upload mid-stream ${mode} must produce exact full-file SHA`);
    assert.equal(upCounter.creates, 1);

    const dlCounter = { creates: 0 };
    const xferDl = loadXfer(makeFlakyWorkerClass(mode, dlCounter));
    let delivered = null;
    await xferDl.downloadFile(`https://hub.test/api/file?path=~/mid-${mode}.bin&download=1`, `mid-${mode}.bin`, {
      size: payload.length,
      chunkSize,
      principal: "u1",
      scope: "local",
      backend: makeMemoryBackend(),
      retryDelays: [1],
      cleanupDelayMs: 0,
      fetch: makeDownloadFetch(payload, wantSHA),
      triggerBlob: (b) => { delivered = b; },
    });
    assert.ok(delivered);
    assert.equal(sha256Hex(Buffer.from(await delivered.arrayBuffer())), wantSHA, `download mid-stream ${mode} must produce exact full-file SHA`);
    assert.equal(dlCounter.creates, 1);
  }

  // Hang / unresponsive Worker timeout test (fast 40ms watchdog override).
  const hangCounter = { creates: 0 };
  const xferHang = loadXfer(makeFlakyWorkerClass("hang", hangCounter));
  const h = xferHang.createAsyncSha256({ workerTimeoutMs: 40 });
  await h.update(payload.subarray(0, chunkSize));
  await h.update(payload.subarray(chunkSize, chunkSize * 2));
  await h.update(payload.subarray(chunkSize * 2));
  assert.equal(await h.hex(), wantSHA, "unresponsive Worker timeout must downgrade cleanly without losing chunk 0");
  assert.equal(hangCounter.creates, 1);
  // Subsequent createAsyncSha256 on same page must not construct a new Worker.
  const h2 = xferHang.createAsyncSha256({ workerTimeoutMs: 40 });
  await h2.update(payload);
  assert.equal(await h2.hex(), wantSHA);
  assert.equal(hangCounter.creates, 1);
});

test("SE30-03: uploadFile stops immediately with reason on 507/500 and preserves server reason on repeated commit 422", async () => {
  const xfer = loadXfer();
  const chunkSize = 4096;
  const payload = crypto.randomBytes(chunkSize * 2);
  const file = new File([payload], "disk-err.bin", { lastModified: 1700000300001 });

  // 1. Commit 507 (disk full) stops immediately without restarting from byte 0.
  {
    let createCalls = 0, commitCalls = 0;
    await assert.rejects(
      () => xfer.uploadFile(file, {
        chunkSize,
        retryDelays: [1, 1, 1, 1],
        fetch: async (url, opts) => {
          const u = new URL(url, "http://localhost");
          if (opts.method === "POST" && u.pathname.endsWith("/sessions")) {
            createCalls++;
            return new Response(JSON.stringify({ id: "0123456789abcdef0123456789abcdef", offset: 0, size: payload.length, chunk_size: chunkSize, chunk_hashes: [] }), {
              status: 200, headers: { "Content-Type": "application/json" },
            });
          }
          if (opts.method === "PUT") {
            const off = Number(u.searchParams.get("offset"));
            return new Response(JSON.stringify({ offset: off + chunkSize, size: payload.length }), {
              status: 200, headers: { "Content-Type": "application/json" },
            });
          }
          if (opts.method === "POST" && u.pathname.endsWith("/commit")) {
            commitCalls++;
            return new Response(JSON.stringify({ error: "no space left on server" }), {
              status: 507, headers: { "Content-Type": "application/json" },
            });
          }
          throw new Error(`unexpected ${opts.method} ${url}`);
        },
      }),
      /暂存空间已满|space.*full/i,
    );
    assert.equal(createCalls, 1, "commit 507 must not restart upload session");
    assert.equal(commitCalls, 1, "commit 507 must fail immediately without retries");
  }

  // 2. PUT 500 (storage I/O error) stops immediately with server reason.
  {
    let putCalls = 0;
    await assert.rejects(
      () => xfer.uploadFile(file, {
        chunkSize,
        retryDelays: [1, 1, 1, 1],
        fetch: async (url, opts) => {
          if (opts.method === "POST") {
            return new Response(JSON.stringify({ id: "0123456789abcdef0123456789abcdef", offset: 0, size: payload.length, chunk_size: chunkSize, chunk_hashes: [] }), {
              status: 200, headers: { "Content-Type": "application/json" },
            });
          }
          putCalls++;
          return new Response(JSON.stringify({ error: "upload storage I/O error" }), {
            status: 500, headers: { "Content-Type": "application/json" },
          });
        },
      }),
      /读写文件失败|read\/write failed/i,
    );
    assert.equal(putCalls, 1, "PUT 500 must fail immediately without retrying");
  }

  // 3. Commit 500 (storage I/O error) stops immediately with server reason.
  {
    let createCalls = 0, commitCalls = 0;
    await assert.rejects(
      () => xfer.uploadFile(file, {
        chunkSize,
        retryDelays: [1, 1, 1, 1],
        fetch: async (url, opts) => {
          const u = new URL(url, "http://localhost");
          if (opts.method === "POST" && u.pathname.endsWith("/sessions")) {
            createCalls++;
            return new Response(JSON.stringify({ id: "0123456789abcdef0123456789abcdef", offset: 0, size: payload.length, chunk_size: chunkSize, chunk_hashes: [] }), {
              status: 200, headers: { "Content-Type": "application/json" },
            });
          }
          if (opts.method === "PUT") {
            const off = Number(u.searchParams.get("offset"));
            return new Response(JSON.stringify({ offset: off + chunkSize, size: payload.length }), {
              status: 200, headers: { "Content-Type": "application/json" },
            });
          }
          commitCalls++;
          return new Response(JSON.stringify({ error: "upload storage I/O error" }), {
            status: 500, headers: { "Content-Type": "application/json" },
          });
        },
      }),
      /读写文件失败|read\/write failed/i,
    );
    assert.equal(createCalls, 1, "commit 500 must not restart upload session");
    assert.equal(commitCalls, 1, "commit 500 must fail immediately without retries");
  }

  // 4. Repeated commit 422 (real checksum mismatch) restarts up to 3 times and surfaces server reason.
  {
    let createCalls = 0, commitCalls = 0;
    await assert.rejects(
      () => xfer.uploadFile(file, {
        chunkSize,
        retryDelays: [1],
        fetch: async (url, opts) => {
          const u = new URL(url, "http://localhost");
          if (opts.method === "POST" && u.pathname.endsWith("/sessions")) {
            createCalls++;
            return new Response(JSON.stringify({ id: `0123456789abcdef0123456789abcde${createCalls}`, offset: 0, size: payload.length, chunk_size: chunkSize, chunk_hashes: [] }), {
              status: 200, headers: { "Content-Type": "application/json" },
            });
          }
          if (opts.method === "PUT") {
            const off = Number(u.searchParams.get("offset"));
            return new Response(JSON.stringify({ offset: off + chunkSize, size: payload.length }), {
              status: 200, headers: { "Content-Type": "application/json" },
            });
          }
          commitCalls++;
          return new Response(JSON.stringify({ error: "file checksum mismatch, restarting transfer" }), {
            status: 422, headers: { "Content-Type": "application/json" },
          });
        },
      }),
      /file checksum mismatch/,
    );
    assert.equal(createCalls, 3, "commit 422 should still attempt clean restarts");
    assert.equal(commitCalls, 3, "commit 422 should run once per restart attempt");
  }
});

test("SE30-03 review: 500 i18n (zh/en) for chunked & direct uploads, 520-530 retry, and old-node path sanitization", async () => {
  function loadXferWithI18n(lang) {
    const store = new Map([["duomu_lang", lang]]);
    const ctx = {
      Uint8Array, Uint32Array, DataView, ArrayBuffer, TextEncoder, TextDecoder, Blob, File,
      URLSearchParams, AbortController, DOMException, Promise, Number, Math, JSON,
      Object, String, Error, Boolean, RegExp, setTimeout, clearTimeout,
      console,
      navigator: { onLine: true, language: lang === "en" ? "en-US" : "zh-CN" },
      localStorage: {
        getItem: (k) => store.get(k) ?? null,
        setItem: (k, v) => store.set(k, String(v)),
        removeItem: (k) => store.delete(k),
      },
      document: { documentElement: { lang: "", dataset: {} }, querySelectorAll: () => [] },
      CustomEvent: class CustomEvent { constructor(t, o) { this.type = t; this.detail = o?.detail; } },
      dispatchEvent: () => {},
    };
    ctx.globalThis = ctx;
    ctx.window = ctx;
    vm.runInNewContext(i18nSource, ctx);
    vm.runInNewContext(i18nReaderSource, ctx);
    vm.runInNewContext(shaSource, ctx);
    vm.runInNewContext(xferSource, ctx);
    vm.runInNewContext(dlSource, ctx);
    return { xfer: ctx.duomuXfer, i18n: ctx.DuomuI18n };
  }

  const chunkSize = 4096;
  const bigPayload = crypto.randomBytes(chunkSize * 2);
  const bigFile = new File([bigPayload], "big.bin", { lastModified: 1700000400001 });
  const smallFile = new File([Buffer.from("small")], "small.txt", { lastModified: 1700000400002 });

  // 1. HTTP 500 shows Chinese in zh and English in en (both chunked and <= 16 MiB direct).
  {
    const { xfer, i18n } = loadXferWithI18n("zh");
    const mock500Chunked = async (url, opts) => {
      if (opts.method === "POST") {
        return new Response(JSON.stringify({ id: "0123456789abcdef0123456789abcdef", offset: 0, size: bigPayload.length, chunk_size: chunkSize, chunk_hashes: [] }), {
          status: 200, headers: { "Content-Type": "application/json" },
        });
      }
      return new Response(JSON.stringify({ error: "upload storage I/O error" }), {
        status: 500, headers: { "Content-Type": "application/json" },
      });
    };
    await assert.rejects(
      () => xfer.uploadFile(bigFile, { chunkSize, retryDelays: [1], fetch: mock500Chunked }),
      (err) => {
        assert.match(err.message, /读写.*失败|存储.*失败/);
        assert.doesNotMatch(err.message, /upload storage I\/O error/);
        return true;
      },
    );
    await assert.rejects(
      () => xfer.uploadFile(smallFile, {
        fetch: async () => new Response(JSON.stringify({ error: "upload storage I/O error" }), {
          status: 500, headers: { "Content-Type": "application/json" },
        }),
      }),
      (err) => {
        assert.match(err.message, /读写.*失败|存储.*失败/);
        return true;
      },
    );

    // Switch language to English -> 500 message switches to English!
    i18n.setLang("en");
    await assert.rejects(
      () => xfer.uploadFile(bigFile, { chunkSize, retryDelays: [1], fetch: mock500Chunked }),
      (err) => {
        assert.match(err.message, /read\/write failed|storage/i);
        assert.doesNotMatch(err.message, /失败/);
        return true;
      },
    );
    await assert.rejects(
      () => xfer.uploadFile(smallFile, {
        fetch: async () => new Response(JSON.stringify({ error: "no space left on server" }), {
          status: 507, headers: { "Content-Type": "application/json" },
        }),
      }),
      (err) => {
        assert.match(err.message, /space is full/i);
        return true;
      },
    );
  }

  // 2. Proxy transient statuses 520-530 must be retried automatically.
  {
    const { xfer } = loadXferWithI18n("zh");
    for (const status of [520, 522, 524, 530]) {
      assert.equal(xfer._internal.isRetryableStatus(status), true, `HTTP ${status} must be retryable`);
    }
    let putCalls = 0;
    const wantSHA = sha256Hex(bigPayload);
    const res = await xfer.uploadFile(bigFile, {
      chunkSize,
      retryDelays: [1, 1],
      fetch: async (url, opts) => {
        const u = new URL(url, "http://localhost");
        if (opts.method === "POST" && u.pathname.endsWith("/sessions")) {
          return new Response(JSON.stringify({ id: "0123456789abcdef0123456789abcdef", offset: 0, size: bigPayload.length, chunk_size: chunkSize, chunk_hashes: [] }), {
            status: 200, headers: { "Content-Type": "application/json" },
          });
        }
        if (opts.method === "PUT") {
          putCalls++;
          if (putCalls === 1) {
            return new Response("origin unreachable", { status: 522 });
          }
          const off = Number(u.searchParams.get("offset"));
          return new Response(JSON.stringify({ offset: off + chunkSize, size: bigPayload.length }), {
            status: 200, headers: { "Content-Type": "application/json" },
          });
        }
        return new Response(JSON.stringify({ path: "/uploads/ok.bin", size: bigPayload.length, sha256: wantSHA }), {
          status: 200, headers: { "Content-Type": "application/json" },
        });
      },
    });
    assert.equal(res.path, "/uploads/ok.bin");
    assert.equal(putCalls, 3, "should retry 522 once and finish both chunks");
  }

  // 3. Old-node errors leaking local paths must be sanitized on browser side (chunked & direct).
  {
    const { xfer } = loadXferWithI18n("zh");
    await assert.rejects(
      () => xfer.uploadFile(smallFile, {
        fetch: async () => new Response(JSON.stringify({ error: "open /data00/home/user/.duomu/.xfer/uploads/abc.part: read-only file system" }), {
          status: 502, headers: { "Content-Type": "application/json" },
        }),
      }),
      (err) => {
        assert.doesNotMatch(err.message, /\/data00\/home|\.xfer/);
        assert.match(err.message, /读写.*失败|存储.*失败/);
        return true;
      },
    );
    await assert.rejects(
      () => xfer.uploadFile(smallFile, {
        fetch: async () => new Response(JSON.stringify({ error: "write /home/u/.duomu/uploads/20261230/f.bin: no space left on device" }), {
          status: 502, headers: { "Content-Type": "application/json" },
        }),
      }),
      (err) => {
        assert.doesNotMatch(err.message, /\/home\/u|\.duomu/);
        assert.match(err.message, /空间已满/);
        return true;
      },
    );
  }
});

test("a hub that takes no writes ends an upload at once, other 503s are tried again", async () => {
  for (const [code, calls] of [["ha_fenced", 1], ["", 3]]) {
    let n = 0;
    await assert.rejects(loadXfer().uploadFile(new File([new Uint8Array(64)], "big.bin"), {
      chunkSize: 16, retryDelays: [1, 1],
      fetch: async () => { n++; return new Response(JSON.stringify({ error: "no writes", code }), { status: 503, headers: { "Content-Type": "application/json" } }); },
    }), (err) => err.message === "no writes" && err.status === 503);
    assert.equal(n, calls, code || "plain 503");
  }
});
