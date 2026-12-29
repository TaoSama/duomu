/* Resumable chunked file upload and Range download helpers for Duomu Web. */
(() => {
  "use strict";

  const CHUNK_SIZE = 4 * 1024 * 1024;
  const CHUNK_HASH_HEADER = "X-Duomu-Chunk-SHA256";
  const DEFAULT_RETRY_DELAYS = [400, 1000, 2000, 4000, 8000, 12000];
  const OPFS_PREFIX = "duomu-dl-";
  const { createSha256, sha256Bytes, fileFingerprint } = globalThis.duomuXferHash;

  function sleepAbortable(ms, signal) {
    if (signal?.aborted) return Promise.reject(signal.reason || new DOMException("Aborted", "AbortError"));
    return new Promise((resolve, reject) => {
      const onAbort = () => {
        clearTimeout(timer);
        reject(signal.reason || new DOMException("Aborted", "AbortError"));
      };
      const timer = setTimeout(() => {
        signal?.removeEventListener("abort", onAbort);
        resolve();
      }, ms);
      signal?.addEventListener("abort", onAbort, { once: true });
    });
  }

  async function waitOnlineIfOffline(signal) {
    if (typeof navigator === "undefined" || navigator.onLine !== false || typeof window === "undefined" || typeof window.addEventListener !== "function") {
      return;
    }
    await new Promise((resolve, reject) => {
      if (signal?.aborted) {
        reject(signal.reason || new DOMException("Aborted", "AbortError"));
        return;
      }
      const cleanup = () => {
        window.removeEventListener("online", onOnline);
        signal?.removeEventListener("abort", onAbort);
        clearTimeout(timer);
      };
      const onOnline = () => { cleanup(); resolve(); };
      const onAbort = () => { cleanup(); reject(signal.reason || new DOMException("Aborted", "AbortError")); };
      // Don't hang forever if the browser misreports navigator.onLine.
      const timer = setTimeout(() => { cleanup(); resolve(); }, 5000);
      window.addEventListener("online", onOnline, { once: true });
      signal?.addEventListener("abort", onAbort, { once: true });
    });
  }

  function isAbortError(err, signal) {
    return Boolean(signal?.aborted || err?.name === "AbortError");
  }

  function isRetryableStatus(status) {
    return status === 408 || status === 422 || status === 429 || (status >= 500 && status <= 599);
  }

  async function withRetry(fn, { signal, delays = DEFAULT_RETRY_DELAYS, onRetry } = {}) {
    let lastErr;
    for (let attempt = 0; attempt <= delays.length; attempt++) {
      if (signal?.aborted) throw signal.reason || new DOMException("Aborted", "AbortError");
      try {
        return await fn(attempt);
      } catch (err) {
        if (isAbortError(err, signal) || err?.nonRetryable) throw err;
        lastErr = err;
        if (attempt >= delays.length) throw err;
        onRetry?.(attempt + 1, err);
        await waitOnlineIfOffline(signal);
        await sleepAbortable(delays[attempt], signal);
      }
    }
    throw lastErr;
  }

  function isMissingRouteResponse(res) {
    const ct = res.headers?.get?.("Content-Type") || "";
    return (res.status === 404 || res.status === 405) && !ct.startsWith("application/json");
  }

  function buildURL(base, path, params) {
    const q = new URLSearchParams(params || {});
    const qs = q.toString();
    return (base || "") + path + (qs ? "?" + qs : "");
  }

  async function readErrorMessage(res, fallback) {
    try {
      const d = await res.json();
      if (d?.error) return d.error;
    } catch {}
    return res.statusText || fallback || `HTTP ${res.status}`;
  }

  // Upload a File/Blob. Small files (<= chunkSize) take the 1-RTT single POST
  // fast path; larger files use resumable 4 MiB chunks with per-chunk SHA-256
  // and transparently fall back to legacy POST /api/uploads on older servers.
  async function uploadFile(file, opts = {}) {
    const fetchFn = opts.fetch || globalThis.fetch;
    const base = opts.baseURL || "";
    const name = opts.name || file.name || "file";
    const machine = opts.machine || "";
    const headers = opts.headers || {};
    const credentials = opts.credentials || "same-origin";
    const signal = opts.signal;
    const chunkSize = opts.chunkSize || CHUNK_SIZE;
    const delays = opts.retryDelays || DEFAULT_RETRY_DELAYS;
    const onProgress = opts.onProgress;

    const legacyUpload = async () => {
      const params = { name };
      if (machine) params.machine = machine;
      const res = await fetchFn(buildURL(base, "/api/uploads", params), {
        method: "POST",
        body: file,
        signal,
        credentials,
        headers: { ...headers },
      });
      const d = await res.json().catch(() => ({}));
      if (!res.ok) throw Object.assign(new Error(d.error || res.statusText || `HTTP ${res.status}`), { status: res.status });
      if (typeof d.path !== "string" || !d.path) throw new Error("missing upload path");
      onProgress?.({ loaded: file.size, total: file.size, percent: 100 });
      return d;
    };

    if (file.size <= chunkSize) {
      return legacyUpload();
    }

    const key = opts.key || await fileFingerprint(file, name);
    const machineParams = machine ? { machine } : {};

    let session;
    try {
      session = await withRetry(async () => {
        const res = await fetchFn(buildURL(base, "/api/uploads/xfer/sessions", machineParams), {
          method: "POST",
          signal,
          credentials,
          headers: { "Content-Type": "application/json", ...headers },
          body: JSON.stringify({ key, name, size: file.size }),
        });
        if (isMissingRouteResponse(res)) {
          throw Object.assign(new Error("xfer unsupported"), { unsupported: true, nonRetryable: true });
        }
        if (!res.ok) {
          const msg = await readErrorMessage(res);
          throw Object.assign(new Error(msg), { status: res.status, nonRetryable: !isRetryableStatus(res.status) });
        }
        return res.json();
      }, { signal, delays, onRetry: () => onProgress?.({ loaded: 0, total: file.size, percent: 0, retrying: true }) });
    } catch (err) {
      if (err?.unsupported) {
        return legacyUpload();
      }
      throw err;
    }

    if (session?.committed && session.result?.path) {
      onProgress?.({ loaded: file.size, total: file.size, percent: 100 });
      return session.result;
    }
    const id = session?.id;
    const serverChunkSize = Number(session?.chunk_size) > 0 ? Number(session.chunk_size) : chunkSize;
    let offset = Number(session?.offset) || 0;
    if (!id) throw new Error("empty upload session id");

    onProgress?.({ loaded: offset, total: file.size, percent: file.size ? Math.floor((offset * 100) / file.size) : 100 });

    // Stream full-file SHA-256 only when uploading contiguously from byte 0.
    let fullHasher = offset === 0 ? createSha256() : null;
    let hashedEnd = 0;
    let resets = 0;

    while (offset < file.size) {
      const end = Math.min(offset + serverChunkSize, file.size);
      const u8 = new Uint8Array(await file.slice(offset, end).arrayBuffer());
      const chunkSum = await sha256Bytes(u8);
      if (fullHasher && offset === hashedEnd) {
        fullHasher.update(u8);
        hashedEnd = end;
      } else if (offset !== hashedEnd) {
        fullHasher = null;
      }

      const next = await withRetry(async () => {
        const params = { offset: String(offset) };
        if (machine) params.machine = machine;
        const res = await fetchFn(buildURL(base, `/api/uploads/xfer/sessions/${id}`, params), {
          method: "PUT",
          signal,
          credentials,
          headers: {
            "Content-Type": "application/octet-stream",
            [CHUNK_HASH_HEADER]: chunkSum,
            ...headers,
          },
          body: u8,
        });
        if (res.ok) {
          return res.json();
        }
        if (res.status === 409) {
          const d = await res.json().catch(() => ({}));
          if (d?.committed && d.result?.path) return { committed: true, result: d.result, offset: file.size };
          if (typeof d?.expected_offset === "number") return { offset: d.expected_offset, conflict: true };
        }
        const msg = await readErrorMessage(res);
        throw Object.assign(new Error(msg), { status: res.status, nonRetryable: !isRetryableStatus(res.status) });
      }, {
        signal,
        delays,
        onRetry: () => onProgress?.({
          loaded: offset,
          total: file.size,
          percent: file.size ? Math.floor((offset * 100) / file.size) : 0,
          retrying: true,
        }),
      });

      if (next?.committed && next.result?.path) {
        onProgress?.({ loaded: file.size, total: file.size, percent: 100 });
        return next.result;
      }
      const nextOffset = Number(next?.offset);
      if (!Number.isFinite(nextOffset) || nextOffset < 0 || nextOffset > file.size) {
        throw new Error("invalid server offset");
      }
      if (nextOffset <= offset) {
        resets++;
        if (resets > 3) throw new Error(`upload stalled at offset ${offset}`);
        fullHasher = null;
      } else {
        resets = 0;
      }
      offset = nextOffset;
      onProgress?.({ loaded: offset, total: file.size, percent: file.size ? Math.floor((offset * 100) / file.size) : 100 });
    }

    const commitBody = fullHasher && hashedEnd === file.size ? { sha256: fullHasher.hex() } : {};
    const result = await withRetry(async () => {
      const res = await fetchFn(buildURL(base, `/api/uploads/xfer/sessions/${id}/commit`, machineParams), {
        method: "POST",
        signal,
        credentials,
        headers: { "Content-Type": "application/json", ...headers },
        body: JSON.stringify(commitBody),
      });
      if (!res.ok) {
        const msg = await readErrorMessage(res);
        throw Object.assign(new Error(msg), { status: res.status, nonRetryable: !isRetryableStatus(res.status) });
      }
      return res.json();
    }, { signal, delays });

    if (typeof result?.path !== "string" || !result.path) throw new Error("missing upload path");
    onProgress?.({ loaded: file.size, total: file.size, percent: 100 });
    return result;
  }

  function parseContentRange(header) {
    const m = /^bytes (\d+)-(\d+)\/(\d+)$/.exec(String(header || "").trim());
    if (!m) return null;
    const start = Number(m[1]), end = Number(m[2]), total = Number(m[3]);
    if (start > end || end >= total) return null;
    return { start, end, total };
  }

  async function openOPFSBackend(key) {
    if (!globalThis.navigator?.storage?.getDirectory) return null;
    try {
      const root = await globalThis.navigator.storage.getDirectory();
      const partName = `${OPFS_PREFIX}${key}.part`;
      const metaName = `${OPFS_PREFIX}${key}.meta.json`;
      const partHandle = await root.getFileHandle(partName, { create: true });
      if (typeof partHandle.createWritable !== "function") return null;
      const readMeta = async () => {
        try {
          const mh = await root.getFileHandle(metaName);
          const f = await mh.getFile();
          return JSON.parse(await f.text());
        } catch {
          return null;
        }
      };
      const writeMeta = async (meta) => {
        const mh = await root.getFileHandle(metaName, { create: true });
        const w = await mh.createWritable();
        await w.write(JSON.stringify(meta));
        await w.close();
      };
      const currentSize = async () => (await partHandle.getFile()).size;
      const writeAt = async (offset, u8, truncate) => {
        const w = await partHandle.createWritable({ keepExistingData: !truncate });
        if (!truncate && offset > 0) await w.seek(offset);
        await w.write(u8);
        await w.close();
      };
      const streamAll = async (bodyReader, onChunk) => {
        const w = await partHandle.createWritable({ keepExistingData: false });
        let written = 0;
        try {
          for (;;) {
            const { value, done } = await bodyReader.read();
            if (done) break;
            if (value?.byteLength) {
              await w.write(value);
              written += value.byteLength;
              onChunk?.(written);
            }
          }
          await w.close();
        } catch (err) {
          try { await w.abort(); } catch {}
          throw err;
        }
        return written;
      };
      const getFile = async (fileName) => {
        const f = await partHandle.getFile();
        return f;
      };
      const cleanup = async () => {
        try { await root.removeEntry(metaName); } catch {}
        try { await root.removeEntry(partName); } catch {}
      };
      return { readMeta, writeMeta, currentSize, writeAt, streamAll, getFile, cleanup };
    } catch {
      return null;
    }
  }

  // Resumable Range downloader. Uses OPFS when available so hundreds of MBs
  // stream directly to disk with constant JS heap and resume across network
  // drops, server restarts, and page reloads without leaving half-finished
  // files in the user's Downloads directory.
  async function downloadFile(url, fileName, opts = {}) {
    const fetchFn = opts.fetch || globalThis.fetch;
    const headers = opts.headers || {};
    const hasAuth = Object.keys(headers).some((k) => k.toLowerCase() === "authorization");
    const credentials = opts.credentials || (hasAuth ? "omit" : "same-origin");
    const signal = opts.signal;
    const chunkSize = opts.chunkSize || CHUNK_SIZE;
    const delays = opts.retryDelays || DEFAULT_RETRY_DELAYS;
    const onProgress = opts.onProgress;
    const sizeHint = typeof opts.size === "number" && opts.size >= 0 ? opts.size : null;

    // Fast path for small same-hub files: native browser download (1 RTT).
    if (!hasAuth && !opts.forceChunked && sizeHint !== null && sizeHint <= chunkSize && opts.triggerURL) {
      opts.triggerURL(url, fileName);
      return { native: true };
    }

    const key = createSha256().update(new TextEncoder().encode(url)).hex().slice(0, 32);
    const backend = opts.backend || await openOPFSBackend(key);

    if (!backend) {
      if (!hasAuth && opts.triggerURL) {
        opts.triggerURL(url, fileName);
        return { native: true };
      }
      // Cross-hub fallback without OPFS: Range-chunked retry in memory.
      const parts = [];
      let offset = 0, total = sizeHint, etag = "";
      while (total === null || offset < total) {
        const end = total !== null ? Math.min(offset + chunkSize - 1, total - 1) : offset + chunkSize - 1;
        const done = await withRetry(async () => {
          const reqHeaders = { ...headers, Range: `bytes=${offset}-${end}` };
          if (offset > 0 && etag) reqHeaders["If-Range"] = etag;
          const res = await fetchFn(url, { headers: reqHeaders, credentials, signal });
          if (res.status === 206) {
            const cr = parseContentRange(res.headers.get("Content-Range"));
            if (!cr || cr.start !== offset) throw new Error("invalid Content-Range");
            const buf = new Uint8Array(await res.arrayBuffer());
            if (buf.byteLength !== cr.end - cr.start + 1) throw new Error("truncated chunk");
            total = cr.total;
            etag ||= res.headers.get("ETag") || "";
            parts.push(buf);
            offset += buf.byteLength;
            onProgress?.({ loaded: offset, total, percent: total ? Math.floor((offset * 100) / total) : 100 });
            return false;
          }
          if (res.status === 200) {
            parts.length = 0;
            const buf = new Uint8Array(await res.arrayBuffer());
            parts.push(buf);
            total = buf.byteLength;
            offset = buf.byteLength;
            onProgress?.({ loaded: offset, total, percent: 100 });
            return true;
          }
          if (res.status === 416 && offset === 0) {
            total = 0;
            return true;
          }
          const msg = await readErrorMessage(res);
          throw Object.assign(new Error(msg), { status: res.status, nonRetryable: !isRetryableStatus(res.status) });
        }, { signal, delays });
        if (done) break;
      }
      const blob = new Blob(parts, { type: "application/octet-stream" });
      opts.triggerBlob?.(blob, fileName);
      return { blob, size: offset };
    }

    let meta = await backend.readMeta();
    let offset = await backend.currentSize();
    if (!meta || typeof meta.size !== "number" || offset > meta.size) {
      meta = { etag: "", size: null };
      offset = 0;
    } else if (offset > 0 && offset < meta.size && offset % chunkSize !== 0) {
      offset -= offset % chunkSize;
    }
    let total = meta.size;
    let etag = meta.etag || "";
    if (offset > 0 && total) {
      onProgress?.({ loaded: offset, total, percent: Math.floor((offset * 100) / total), resumed: true });
    }

    while (total === null || offset < total) {
      const end = total !== null ? Math.min(offset + chunkSize - 1, total - 1) : offset + chunkSize - 1;
      const doneFull = await withRetry(async () => {
        const reqHeaders = { ...headers, Range: `bytes=${offset}-${end}` };
        if (offset > 0 && etag) reqHeaders["If-Range"] = etag;
        const res = await fetchFn(url, { headers: reqHeaders, credentials, signal });

        if (res.status === 206) {
          const cr = parseContentRange(res.headers.get("Content-Range"));
          if (!cr || cr.start !== offset) throw new Error("invalid Content-Range");
          if (total !== null && cr.total !== total) {
            offset = 0; total = null; etag = "";
            throw new Error("remote file size changed");
          }
          const buf = new Uint8Array(await res.arrayBuffer());
          const want = cr.end - cr.start + 1;
          if (buf.byteLength !== want) throw new Error("truncated chunk");
          total = cr.total;
          etag ||= res.headers.get("ETag") || "";
          await backend.writeAt(offset, buf, offset === 0);
          offset += want;
          await backend.writeMeta({ etag, size: total, offset });
          onProgress?.({ loaded: offset, total, percent: total ? Math.floor((offset * 100) / total) : 100 });
          return false;
        }
        if (res.status === 200) {
          const cl = Number(res.headers.get("Content-Length"));
          etag = res.headers.get("ETag") || "";
          let written = 0;
          if (res.body?.getReader) {
            written = await backend.streamAll(res.body.getReader(), (n) => {
              onProgress?.({ loaded: n, total: cl > 0 ? cl : n, percent: cl > 0 ? Math.floor((n * 100) / cl) : 0 });
            });
          } else {
            const buf = new Uint8Array(await res.arrayBuffer());
            await backend.writeAt(0, buf, true);
            written = buf.byteLength;
          }
          if (cl > 0 && written !== cl) throw new Error("truncated download");
          total = written;
          offset = written;
          await backend.writeMeta({ etag, size: total, offset });
          onProgress?.({ loaded: offset, total, percent: 100 });
          return true;
        }
        if (res.status === 416) {
          if (offset === 0) {
            await backend.writeAt(0, new Uint8Array(0), true);
            total = 0;
            return true;
          }
          offset = 0; total = null; etag = "";
          throw new Error("range out of bounds");
        }
        const msg = await readErrorMessage(res);
        throw Object.assign(new Error(msg), { status: res.status, nonRetryable: !isRetryableStatus(res.status) });
      }, {
        signal,
        delays,
        onRetry: () => onProgress?.({
          loaded: offset,
          total: total || sizeHint || 0,
          percent: total ? Math.floor((offset * 100) / total) : 0,
          retrying: true,
        }),
      });
      if (doneFull) break;
    }

    const file = await backend.getFile(fileName);
    opts.triggerBlob?.(file, fileName);
    // Clean up OPFS staging after browser starts reading the object URL.
    const cleanDelay = typeof opts.cleanupDelayMs === "number" ? opts.cleanupDelayMs : 60000;
    if (cleanDelay === 0) {
      await backend.cleanup();
    } else {
      setTimeout(() => { backend.cleanup(); }, cleanDelay);
    }
    return { file, size: offset, resumed: Boolean(meta?.offset > 0) };
  }

  globalThis.duomuXfer = {
    CHUNK_SIZE,
    CHUNK_HASH_HEADER,
    createSha256,
    sha256Bytes,
    fileFingerprint,
    uploadFile,
    downloadFile,
  };
})();
