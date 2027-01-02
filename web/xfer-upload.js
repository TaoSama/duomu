/* Resumable chunked file upload helpers for Duomu Web. */
(() => {
  "use strict";

  const CHUNK_SIZE = 4 * 1024 * 1024;
  // Files up to 16 MiB (4 chunks, well under the 25 MiB legacy single-shot
  // server limit) take the direct 1-RTT POST /api/uploads path without upfront
  // hashing or session handshakes so everyday attachments stay as fast as main.
  const DIRECT_UPLOAD_MAX = 16 * 1024 * 1024;
  const CHUNK_HASH_HEADER = "X-Duomu-Chunk-SHA256";
  const DEFAULT_RETRY_DELAYS = [400, 1000, 2000, 4000, 8000, 12000];
  const { createSha256, createAsyncSha256, sha256Bytes, fileFingerprint } = globalThis.duomuXferHash;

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
      const timer = setTimeout(() => { cleanup(); resolve(); }, 5000);
      window.addEventListener("online", onOnline, { once: true });
      signal?.addEventListener("abort", onAbort, { once: true });
    });
  }

  function isAbortError(err, signal) {
    return Boolean(signal?.aborted || err?.name === "AbortError");
  }

  function isRetryableStatus(status) {
    return status === 408 || status === 422 || status === 429 ||
      status === 502 || status === 503 || status === 504 ||
      (status >= 520 && status <= 530);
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

  function isSessionGoneResponse(res) {
    const ct = res.headers?.get?.("Content-Type") || "";
    return res.status === 404 && ct.startsWith("application/json");
  }

  function buildURL(base, path, params) {
    const q = new URLSearchParams(params || {});
    const qs = q.toString();
    return (base || "") + path + (qs ? "?" + qs : "");
  }

  const SERVER_PATH_RE = /(?:^|[\s"'(])(?:\/[A-Za-z0-9._-]+(?:\/[^\s:"')]*)+|[A-Za-z]:\\[^\s:"')]+)/;
  const SPACE_FULL_RE = /no space left|disk full|enospc|edquot|disk quota exceeded|quota exceeded/i;

  function quotaExceededMessage() {
    return globalThis.DuomuI18n?.t("upload.quotaExceeded") ?? "服务器暂存空间已满，请稍后再试";
  }

  function storageErrorMessage() {
    return globalThis.DuomuI18n?.t("upload.storageError") ?? "服务器读写文件失败，请检查目标电脑磁盘后重试";
  }

  function sanitizeErrorMessage(msg) {
    if (typeof msg !== "string" || !msg) return msg;
    if (SERVER_PATH_RE.test(msg)) {
      return SPACE_FULL_RE.test(msg) ? quotaExceededMessage() : storageErrorMessage();
    }
    return msg;
  }

  async function readErrorMessage(res, fallback) {
    if (res.status === 507) {
      return quotaExceededMessage();
    }
    if (res.status === 500) {
      return storageErrorMessage();
    }
    try {
      const d = await res.json();
      if (d?.error) return sanitizeErrorMessage(d.error);
    } catch {}
    return res.statusText || fallback || `HTTP ${res.status}`;
  }

  // A hub that stopped writing says so with a 503 that no retry gets past.
  async function responseError(res) {
    let code = "";
    if (res.status === 503) {
      try { code = (await res.clone().json()).code; } catch {} // not the hub's own answer
    }
    return Object.assign(new Error(await readErrorMessage(res)),
      { status: res.status, code, nonRetryable: code === "ha_fenced" || !isRetryableStatus(res.status) });
  }

  async function hashFileFull(file, chunkSize, signal) {
    const h = createAsyncSha256();
    const step = chunkSize || CHUNK_SIZE;
    try {
      for (let pos = 0; pos < file.size; pos += step) {
        if (signal?.aborted) throw signal.reason || new DOMException("Aborted", "AbortError");
        const u8 = new Uint8Array(await file.slice(pos, Math.min(pos + step, file.size)).arrayBuffer());
        await h.update(u8, { transfer: true });
      }
      return await h.hex();
    } finally {
      h.dispose();
    }
  }

  function randomKey() {
    const buf = new Uint8Array(16);
    if (globalThis.crypto?.getRandomValues) {
      globalThis.crypto.getRandomValues(buf);
    } else {
      for (let i = 0; i < buf.length; i++) buf[i] = Math.floor(Math.random() * 256);
    }
    let out = "";
    for (let i = 0; i < buf.length; i++) out += buf[i].toString(16).padStart(2, "0");
    return out;
  }

  async function hashPrefixAndVerify(file, offset, chunkSize, serverChunkHashes, signal) {
    const fullHasher = createAsyncSha256();
    if (offset <= 0) return { ok: true, fullHasher };
    if (!Array.isArray(serverChunkHashes) || serverChunkHashes.length === 0) {
      fullHasher.dispose();
      return { ok: false, fullHasher: null };
    }
    let pos = 0;
    let idx = 0;
    try {
      while (pos < offset) {
        if (signal?.aborted) throw signal.reason || new DOMException("Aborted", "AbortError");
        const end = Math.min(pos + chunkSize, offset);
        const u8 = new Uint8Array(await file.slice(pos, end).arrayBuffer());
        const sum = await sha256Bytes(u8);
        if (idx >= serverChunkHashes.length || serverChunkHashes[idx] !== sum) {
          fullHasher.dispose();
          return { ok: false, fullHasher: null };
        }
        await fullHasher.update(u8, { transfer: true });
        pos = end;
        idx++;
      }
      return { ok: true, fullHasher };
    } catch (err) {
      fullHasher.dispose();
      throw err;
    }
  }

  // Upload a File/Blob. Everyday files (<= DIRECT_UPLOAD_MAX, 16 MiB) take the
  // 1-RTT single POST fast path with zero upfront hashing; larger files use
  // resumable 4 MiB chunks with off-main-thread streaming SHA-256, verified
  // prefix hashing on resume (never splicing mismatched files), full-file
  // SHA-256 on commit, automatic restart on failover session loss, and
  // transparent fallback to legacy POST /api/uploads on older servers.
  let active = 0; // uploads under way
  async function uploadFile(file, opts = {}) {
    const fetchFn = opts.fetch || globalThis.fetch;
    const base = opts.baseURL || "";
    const name = opts.name || file.name || "file";
    const machine = opts.machine || "";
    const headers = opts.headers || {};
    const credentials = opts.credentials || "same-origin";
    const signal = opts.signal;
    const chunkSize = opts.chunkSize || CHUNK_SIZE;
    const directMax = typeof opts.directMax === "number"
      ? opts.directMax
      : (typeof opts.chunkSize === "number" ? opts.chunkSize : DIRECT_UPLOAD_MAX);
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
      if (!res.ok) throw Object.assign(new Error(await readErrorMessage(res)), { status: res.status });
      const d = await res.json().catch(() => ({}));
      if (typeof d.path !== "string" || !d.path) throw new Error("missing upload path");
      if (typeof d.size === "number" && d.size !== file.size) {
        const msg = globalThis.DuomuI18n?.t("upload.incomplete") ?? "上传不完整，请重试";
        throw new Error(msg);
      }
      onProgress?.({ loaded: file.size, total: file.size, percent: 100 });
      return d;
    };

    if (file.size <= directMax) {
      return legacyUpload();
    }

    const machineParams = machine ? { machine } : {};
    let key = opts.key || await fileFingerprint(file, name);
    let knownFullSha = "";

    const verifyCommittedResult = async (result, step) => {
      const gotSha = String(result?.sha256 || "").trim().toLowerCase();
      if (!gotSha) return false;
      if (!knownFullSha) {
        knownFullSha = await hashFileFull(file, step, signal);
      }
      return gotSha === knownFullSha;
    };

    let lastRestartError = "";
    for (let restart = 0; restart < 3; restart++) {
      let session;
      try {
        session = await withRetry(async () => {
          const payload = { key, name, size: file.size };
          if (knownFullSha) payload.sha256 = knownFullSha;
          const res = await fetchFn(buildURL(base, "/api/uploads/xfer/sessions", machineParams), {
            method: "POST",
            signal,
            credentials,
            headers: { "Content-Type": "application/json", ...headers },
            body: JSON.stringify(payload),
          });
          if (isMissingRouteResponse(res)) {
            throw Object.assign(new Error("xfer unsupported"), { unsupported: true, nonRetryable: true });
          }
          if (!res.ok) {
            throw await responseError(res);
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
        if (await verifyCommittedResult(session.result, chunkSize)) {
          onProgress?.({ loaded: file.size, total: file.size, percent: 100 });
          return session.result;
        }
        key = `${key}-${randomKey().slice(0, 8)}`;
        continue;
      }
      const id = session?.id;
      const serverChunkSize = Number(session?.chunk_size) > 0 ? Number(session.chunk_size) : chunkSize;
      let offset = Number(session?.offset) || 0;
      if (!id) throw new Error("empty upload session id");

      // Stream-verify already-uploaded prefix of the currently selected file so
      // re-selecting a modified file with identical fingerprint never splices
      // stale server bytes, and so commit always sends the full-file SHA-256.
      const prefixCheck = await hashPrefixAndVerify(file, offset, serverChunkSize, session?.chunk_hashes, signal);
      if (!prefixCheck.ok) {
        try {
          await fetchFn(buildURL(base, `/api/uploads/xfer/sessions/${id}`, machineParams), {
            method: "DELETE",
            signal,
            credentials,
            headers: { ...headers },
          });
        } catch {}
        key = `${key}-${randomKey().slice(0, 8)}`;
        continue;
      }

      let fullHasher = prefixCheck.fullHasher;
      let pendingHash = Promise.resolve();
      let hashedEnd = offset;
      let resets = 0;
      let needRestart = false;

      onProgress?.({ loaded: offset, total: file.size, percent: file.size ? Math.floor((offset * 100) / file.size) : 100 });

      try {
        while (offset < file.size) {
          const end = Math.min(offset + serverChunkSize, file.size);
          const u8 = new Uint8Array(await file.slice(offset, end).arrayBuffer());
          const chunkSum = await sha256Bytes(u8);
          if (offset === hashedEnd) {
            // Backpressure depth=1: wait for the previous chunk's off-thread
            // digest before queuing the next so memory stays bounded while
            // hashing overlaps with the network PUT.
            await pendingHash;
            pendingHash = fullHasher.update(u8);
            hashedEnd = end;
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
            if (res.ok) return res.json();
            if (isSessionGoneResponse(res)) {
              return { restart: true };
            }
            if (res.status === 409) {
              const d = await res.json().catch(() => ({}));
              if (d?.committed && d.result?.path) return { committed: true, result: d.result, offset: file.size };
              if (typeof d?.expected_offset === "number") return { offset: d.expected_offset, conflict: true };
            }
            throw await responseError(res);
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

          if (next?.restart) {
            needRestart = true;
            break;
          }
          if (next?.committed && next.result?.path) {
            fullHasher.dispose();
            fullHasher = null;
            if (await verifyCommittedResult(next.result, serverChunkSize)) {
              onProgress?.({ loaded: file.size, total: file.size, percent: 100 });
              return next.result;
            }
            key = `${key}-${randomKey().slice(0, 8)}`;
            needRestart = true;
            break;
          }
          const nextOffset = Number(next?.offset);
          if (!Number.isFinite(nextOffset) || nextOffset < 0 || nextOffset > file.size) {
            throw new Error("invalid server offset");
          }
          if (nextOffset !== end) {
            // Server offset diverged (e.g. concurrent tab or partial rollback);
            // restart session cleanly so full-file SHA-256 stays exact.
            resets++;
            if (resets > 2) throw new Error(`upload stalled at offset ${offset}`);
            needRestart = true;
            break;
          }
          resets = 0;
          offset = nextOffset;
          onProgress?.({ loaded: offset, total: file.size, percent: file.size ? Math.floor((offset * 100) / file.size) : 100 });
        }

        if (!needRestart) {
          await pendingHash;
          knownFullSha = await fullHasher.hex();
        }
      } finally {
        fullHasher?.dispose?.();
      }

      if (needRestart) {
        continue;
      }

      const commitBody = { sha256: knownFullSha };
      const commitRes = await withRetry(async () => {
        const res = await fetchFn(buildURL(base, `/api/uploads/xfer/sessions/${id}/commit`, machineParams), {
          method: "POST",
          signal,
          credentials,
          headers: { "Content-Type": "application/json", ...headers },
          body: JSON.stringify(commitBody),
        });
        if (isSessionGoneResponse(res)) {
          return { _restart: true };
        }
        if (res.status === 422) {
          // Server-side checksum mismatch (e.g. stale server prefix): restart cleanly.
          const msg = await readErrorMessage(res);
          return { _restart: true, _freshKey: true, _error: msg };
        }
        if (!res.ok) {
          throw await responseError(res);
        }
        return res.json();
      }, { signal, delays });

      if (commitRes?._restart) {
        if (commitRes._error) lastRestartError = commitRes._error;
        if (commitRes._freshKey) key = `${key}-${randomKey().slice(0, 8)}`;
        continue;
      }
      if (typeof commitRes?.path !== "string" || !commitRes.path) throw new Error("missing upload path");
      onProgress?.({ loaded: file.size, total: file.size, percent: 100 });
      return commitRes;
    }
    throw new Error(lastRestartError || "upload restarted too many times");
  }

  globalThis.duomuXfer = {
    ...(globalThis.duomuXfer || {}),
    CHUNK_SIZE,
    DIRECT_UPLOAD_MAX,
    CHUNK_HASH_HEADER,
    createSha256,
    createAsyncSha256,
    sha256Bytes,
    fileFingerprint,
    active: () => active,
    async uploadFile(file, opts) {
      active++;
      try { return await uploadFile(file, opts); } finally { active--; }
    },
    _internal: {
      DEFAULT_RETRY_DELAYS,
      withRetry,
      isRetryableStatus,
      isMissingRouteResponse,
      readErrorMessage,
    },
  };
})();
