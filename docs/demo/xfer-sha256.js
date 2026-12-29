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

  function createSha256() {
    const H = new Uint32Array([
      0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a,
      0x510e527f, 0x9b05688c, 0x1f83d9ab, 0x5be0cd19,
    ]);
    const W = new Uint32Array(64);
    const block = new Uint8Array(64);
    let blockLen = 0;
    let totalLo = 0;
    let totalHi = 0;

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

  async function fileFingerprint(file, name) {
    const h = createSha256();
    const enc = new TextEncoder();
    h.update(enc.encode(`${name}\0${file.size}\0${file.lastModified || 0}\0`));
    const sample = 64 * 1024;
    if (file.size > 0) {
      const head = new Uint8Array(await file.slice(0, Math.min(sample, file.size)).arrayBuffer());
      h.update(head);
      if (file.size > sample) {
        const tail = new Uint8Array(await file.slice(Math.max(0, file.size - sample), file.size).arrayBuffer());
        h.update(tail);
      }
    }
    return h.hex();
  }

  globalThis.duomuXferHash = { createSha256, sha256Bytes, fileFingerprint };
})();
