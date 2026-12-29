/* Streaming FIPS 180-4 SHA-256 and file fingerprint helpers for Duomu Web. */
(() => {
  "use strict";

  const SHA256_K = new Uint32Array([
    0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
    0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
    0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
    0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
    0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
    0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
    0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
    0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2,
  ]);

  function createSha256(initialState) {
    const H = new Uint32Array([
      0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a,
      0x510e527f, 0x9b05688c, 0x1f83d9ab, 0x5be0cd19,
    ]);
    const W = new Uint32Array(64);
    const block = new Uint8Array(64);
    let blockLen = 0;
    let totalLo = 0;
    let totalHi = 0;
    if (initialState) {
      H.set(initialState.H);
      if (initialState.blockLen > 0) block.set(initialState.block, 0);
      blockLen = initialState.blockLen;
      totalLo = initialState.totalLo >>> 0;
      totalHi = initialState.totalHi >>> 0;
    }

    function compress(src, off) {
      for (let i = 0; i < 16; i++) {
        const j = off + i * 4;
        W[i] = ((src[j] << 24) | (src[j + 1] << 16) | (src[j + 2] << 8) | src[j + 3]) >>> 0;
      }
      for (let i = 16; i < 64; i++) {
        const w15 = W[i - 15];
        const w2 = W[i - 2];
        const s0 = ((w15 >>> 7) | (w15 << 25)) ^ ((w15 >>> 18) | (w15 << 14)) ^ (w15 >>> 3);
        const s1 = ((w2 >>> 17) | (w2 << 15)) ^ ((w2 >>> 19) | (w2 << 13)) ^ (w2 >>> 10);
        W[i] = (W[i - 16] + s0 + W[i - 7] + s1) >>> 0;
      }
      let a = H[0], b = H[1], c = H[2], d = H[3], e = H[4], f = H[5], g = H[6], h = H[7];
      for (let i = 0; i < 64; i++) {
        const S1 = ((e >>> 6) | (e << 26)) ^ ((e >>> 11) | (e << 21)) ^ ((e >>> 25) | (e << 7));
        const ch = (e & f) ^ (~e & g);
        const t1 = (h + S1 + ch + SHA256_K[i] + W[i]) >>> 0;
        const S0 = ((a >>> 2) | (a << 30)) ^ ((a >>> 13) | (a << 19)) ^ ((a >>> 22) | (a << 10));
        const maj = (a & b) ^ (a & c) ^ (b & c);
        const t2 = (S0 + maj) >>> 0;
        h = g; g = f; f = e; e = (d + t1) >>> 0;
        d = c; c = b; b = a; a = (t1 + t2) >>> 0;
      }
      H[0] = (H[0] + a) >>> 0; H[1] = (H[1] + b) >>> 0; H[2] = (H[2] + c) >>> 0; H[3] = (H[3] + d) >>> 0;
      H[4] = (H[4] + e) >>> 0; H[5] = (H[5] + f) >>> 0; H[6] = (H[6] + g) >>> 0; H[7] = (H[7] + h) >>> 0;
    }

    return {
      update(bytes) {
        const u8 = bytes instanceof Uint8Array ? bytes : new Uint8Array(bytes);
        const prevLo = totalLo;
        totalLo = (totalLo + u8.length) >>> 0;
        if (totalLo < prevLo) totalHi = (totalHi + 1) >>> 0;
        let pos = 0;
        if (blockLen > 0) {
          const take = Math.min(64 - blockLen, u8.length);
          block.set(u8.subarray(0, take), blockLen);
          blockLen += take;
          pos += take;
          if (blockLen === 64) {
            compress(block, 0);
            blockLen = 0;
          }
        }
        while (pos + 64 <= u8.length) {
          compress(u8, pos);
          pos += 64;
        }
        if (pos < u8.length) {
          block.set(u8.subarray(pos), 0);
          blockLen = u8.length - pos;
        }
        return this;
      },
      snapshot() {
        return {
          H: Array.from(H),
          block: Array.from(block.subarray(0, blockLen)),
          blockLen,
          totalLo,
          totalHi,
        };
      },
      hex() {
        const bitLo = (totalLo << 3) >>> 0;
        const bitHi = ((totalHi << 3) | (totalLo >>> 29)) >>> 0;
        block[blockLen++] = 0x80;
        if (blockLen > 56) {
          block.fill(0, blockLen, 64);
          compress(block, 0);
          blockLen = 0;
        }
        block.fill(0, blockLen, 56);
        const dv = new DataView(block.buffer);
        dv.setUint32(56, bitHi, false);
        dv.setUint32(60, bitLo, false);
        compress(block, 0);
        let out = "";
        for (let i = 0; i < 8; i++) out += H[i].toString(16).padStart(8, "0");
        return out;
      },
    };
  }

  function bytesToHex(buf) {
    const u8 = buf instanceof Uint8Array ? buf : new Uint8Array(buf);
    let out = "";
    for (let i = 0; i < u8.length; i++) out += u8[i].toString(16).padStart(2, "0");
    return out;
  }

  async function sha256Bytes(u8) {
    if (globalThis.crypto?.subtle?.digest) {
      try {
        const digest = await globalThis.crypto.subtle.digest("SHA-256", u8);
        return bytesToHex(digest);
      } catch {
        // Fall through to pure JS on restricted contexts.
      }
    }
    return createSha256().update(u8).hex();
  }

  let shaWorkerURL = null;
  let shaWorkerDisabled = false;
  const WORKER_LOAD_TIMEOUT_MS = 3000;
  const WORKER_STEP_TIMEOUT_MS = 5000;

  function getShaWorkerURL() {
    if (shaWorkerURL !== null) return shaWorkerURL;
    if (typeof Worker !== "function" || typeof Blob !== "function" || typeof URL?.createObjectURL !== "function") {
      shaWorkerURL = "";
      return "";
    }
    const src = `"use strict";
const SHA256_K = new Uint32Array([${Array.from(SHA256_K).join(",")}]);
${createSha256.toString()}
const h = createSha256();
self.onmessage = (e) => {
  const { id, op, buf } = e.data;
  try {
    if (op === "update") {
      h.update(new Uint8Array(buf));
      self.postMessage({ id, state: h.snapshot() });
    } else if (op === "hex") {
      self.postMessage({ id, hex: h.hex() });
    }
  } catch (err) {
    self.postMessage({ id, error: err?.message || String(err) });
  }
};`;
    try {
      shaWorkerURL = URL.createObjectURL(new Blob([src], { type: "application/javascript" }));
    } catch {
      shaWorkerURL = "";
    }
    return shaWorkerURL;
  }

  function createYieldingSha256(initialState) {
    const h = createSha256(initialState);
    const shouldYield = typeof window !== "undefined";
    const sliceStep = 256 * 1024;
    let disposed = false;
    return {
      async update(bytes) {
        if (disposed) throw new Error("hasher disposed");
        const u8 = bytes instanceof Uint8Array ? bytes : new Uint8Array(bytes);
        if (!shouldYield || u8.byteLength <= sliceStep) {
          h.update(u8);
          return;
        }
        for (let off = 0; off < u8.byteLength; off += sliceStep) {
          if (disposed) throw new Error("hasher disposed");
          h.update(u8.subarray(off, Math.min(off + sliceStep, u8.byteLength)));
          if (off + sliceStep < u8.byteLength) {
            await new Promise((resolve) => setTimeout(resolve, 0));
          }
        }
      },
      async hex() {
        if (disposed) throw new Error("hasher disposed");
        return h.hex();
      },
      dispose() {
        disposed = true;
      },
    };
  }

  // createAsyncSha256 runs streaming SHA-256 off the UI main thread inside a
  // lightweight Blob Web Worker. If Worker script loading fails asynchronously
  // (e.g. CSP `worker-src 'none'`), fails mid-stream, or stops responding, it
  // seamlessly downgrades to time-sliced main-thread hashing from the last
  // acknowledged 108-byte SHA-256 checkpoint so the in-flight transfer finishes
  // without losing or duplicating bytes, and disables Worker retries for this page.
  function createAsyncSha256(opts) {
    if (shaWorkerDisabled) return createYieldingSha256();
    const url = getShaWorkerURL();
    if (!url) return createYieldingSha256();
    let worker;
    try {
      worker = new Worker(url);
    } catch {
      shaWorkerDisabled = true;
      return createYieldingSha256();
    }

    const customTimeout = typeof opts?.workerTimeoutMs === "number" && opts.workerTimeoutMs > 0
      ? opts.workerTimeoutMs
      : 0;
    let nextId = 1;
    let disposed = false;
    let workerAlive = false;
    let lastState = null;
    let fallback = null;
    let fallbackChain = Promise.resolve();
    let headTimer = null;
    const queue = [];

    const clearHeadTimer = () => {
      if (headTimer !== null) {
        clearTimeout(headTimer);
        headTimer = null;
      }
    };

    const armHeadTimer = () => {
      clearHeadTimer();
      if (disposed || fallback || queue.length === 0) return;
      const ms = customTimeout || (workerAlive ? WORKER_STEP_TIMEOUT_MS : WORKER_LOAD_TIMEOUT_MS);
      headTimer = setTimeout(() => {
        headTimer = null;
        downgradeToMain();
      }, ms);
    };

    const enqueueFallback = (item) => {
      fallbackChain = fallbackChain.then(async () => {
        if (disposed) {
          item.u8 = null;
          item.reject(new Error("hasher disposed"));
          return;
        }
        try {
          if (item.op === "update") {
            const u8 = item.u8;
            item.u8 = null;
            await fallback.update(u8);
            item.resolve();
          } else if (item.op === "hex") {
            const hex = await fallback.hex();
            disposed = true;
            fallback.dispose();
            item.resolve(hex);
          }
        } catch (err) {
          item.u8 = null;
          item.reject(err);
        }
      });
    };

    const downgradeToMain = () => {
      if (disposed || fallback) return;
      shaWorkerDisabled = true;
      clearHeadTimer();
      worker.onmessage = null;
      worker.onerror = null;
      worker.onmessageerror = null;
      try { worker.terminate(); } catch {}
      fallback = createYieldingSha256(lastState);
      const backlog = queue.splice(0, queue.length);
      for (const item of backlog) {
        enqueueFallback(item);
      }
    };

    worker.onmessage = (e) => {
      if (disposed || fallback) return;
      const { id, state, hex, error } = e.data || {};
      if (error || queue.length === 0 || queue[0].id !== id || (queue[0].op === "update" && !state)) {
        downgradeToMain();
        return;
      }
      const item = queue.shift();
      workerAlive = true;
      if (item.op === "update") {
        lastState = state;
        item.u8 = null;
        armHeadTimer();
        item.resolve();
      } else if (item.op === "hex") {
        disposed = true;
        clearHeadTimer();
        worker.onmessage = null;
        worker.onerror = null;
        worker.onmessageerror = null;
        try { worker.terminate(); } catch {}
        item.resolve(hex);
      }
    };
    worker.onerror = (e) => {
      e?.preventDefault?.();
      downgradeToMain();
    };
    worker.onmessageerror = () => {
      downgradeToMain();
    };

    return {
      update(bytes) {
        if (disposed) return Promise.reject(new Error("hasher disposed"));
        const u8 = bytes instanceof Uint8Array ? bytes : new Uint8Array(bytes);
        return new Promise((resolve, reject) => {
          if (fallback) {
            enqueueFallback({ op: "update", u8, resolve, reject });
            return;
          }
          const id = nextId++;
          const item = { id, op: "update", u8, resolve, reject };
          queue.push(item);
          if (queue.length === 1) armHeadTimer();
          try {
            // Keep u8 intact on the main thread until the Worker acknowledges
            // this chunk so a mid-run failure can replay it without data loss.
            const buf = u8.buffer.slice(u8.byteOffset, u8.byteOffset + u8.byteLength);
            worker.postMessage({ id, op: "update", buf }, [buf]);
          } catch {
            downgradeToMain();
          }
        });
      },
      hex() {
        if (disposed) return Promise.reject(new Error("hasher disposed"));
        return new Promise((resolve, reject) => {
          if (fallback) {
            enqueueFallback({ op: "hex", u8: null, resolve, reject });
            return;
          }
          const id = nextId++;
          const item = { id, op: "hex", u8: null, resolve, reject };
          queue.push(item);
          if (queue.length === 1) armHeadTimer();
          try {
            worker.postMessage({ id, op: "hex" });
          } catch {
            downgradeToMain();
          }
        });
      },
      dispose() {
        if (disposed) return;
        disposed = true;
        clearHeadTimer();
        if (fallback) {
          fallback.dispose();
        } else {
          worker.onmessage = null;
          worker.onerror = null;
          worker.onmessageerror = null;
          try { worker.terminate(); } catch {}
        }
        const err = new Error("hasher disposed");
        for (const item of queue.splice(0, queue.length)) {
          item.u8 = null;
          item.reject(err);
        }
      },
    };
  }

  async function fileFingerprint(file, name) {
    const enc = new TextEncoder();
    const meta = enc.encode(`${name}\0${file.size}\0${file.lastModified || 0}\0`);
    const sample = 64 * 1024;
    let head = null;
    let tail = null;
    if (file.size > 0) {
      head = new Uint8Array(await file.slice(0, Math.min(sample, file.size)).arrayBuffer());
      if (file.size > sample) {
        tail = new Uint8Array(await file.slice(Math.max(0, file.size - sample), file.size).arrayBuffer());
      }
    }
    const combined = new Uint8Array(meta.length + (head?.length || 0) + (tail?.length || 0));
    combined.set(meta, 0);
    let pos = meta.length;
    if (head) { combined.set(head, pos); pos += head.length; }
    if (tail) { combined.set(tail, pos); }
    return sha256Bytes(combined);
  }

  globalThis.duomuXferHash = { createSha256, createAsyncSha256, sha256Bytes, fileFingerprint };
})();
