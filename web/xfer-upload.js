/* Resumable chunked file upload helpers for Duomu Web. */
(() => {
  "use strict";

  const CHUNK_SIZE = 4 * 1024 * 1024;
  const CHUNK_HASH_HEADER = "X-Duomu-Chunk-SHA256";
  const DEFAULT_RETRY_DELAYS = [400, 1000, 2000, 4000, 8000, 12000];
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
      const timer = setTimeout(() => { cleanup(); resolve(); }, 5000);
      window.addEventListener("online", onOnline, { once: true });
      signal?.addEventListener("abort", onAbort, { once: true });
    });
  }

  function isAbortError(err, signal) {
    return Boolean(signal?.aborted || err?.name === "AbortError");
  }

  function isRetryableStatus(status) {
    return status === 408 || status === 422 || status === 429 || (status >= 500 && status <= 599 && status !== 507);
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

  async function readErrorMessage(res, fallback) {
    if (res.status === 507) {
      return globalThis.DuomuI18n?.t("upload.quotaExceeded") ?? "服务器暂存空间已满，请稍后再试";
    }
    try {
      const d = await res.json();
      if (d?.error) return d.error;
    } catch {}
    return res.statusText || fallback || `HTTP ${res.status}`;
  }

  async function hashFileFull(file, chunkSize, signal) {
    const h = createSha256();
    const step = chunkSize || CHUNK_SIZE;
    for (let pos = 0; pos < file.size; pos += step) {
      if (signal?.aborted) throw signal.reason || new DOMException("Aborted", "AbortError");
      const u8 = new Uint8Array(await file.slice(pos, Math.min(pos + step, file.size)).arrayBuffer());
      h.update(u8);
    }
    return h.hex();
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
    const fullHasher = createSha256();
    if (offset <= 0) return { ok: true, fullHasher };
    if (!Array.isArray(serverChunkHashes) || serverChunkHashes.length === 0) {
      return { ok: false, fullHasher: null };
    }
    let pos = 0;
    let idx = 0;
    while (pos < offset) {
      if (signal?.aborted) throw signal.reason || new DOMException("Aborted", "AbortError");
      const end = Math.min(pos + chunkSize, offset);
      const u8 = new Uint8Array(await file.slice(pos, end).arrayBuffer());
      const sum = await sha256Bytes(u8);
      if (idx >= serverChunkHashes.length || serverChunkHashes[idx] !== sum) {
        return { ok: false, fullHasher: null };
      }
      fullHasher.update(u8);
      pos = end;
      idx++;
    }
    return { ok: true, fullHasher };
  }

  // Upload a File/Blob. Small files (<= chunkSize) take the 1-RTT single POST
  // fast path; larger files use resumable 4 MiB chunks with per-chunk SHA-256,
  // verified prefix hashing on resume (never splicing mismatched files),
  // full-file SHA-256 on commit, automatic restart on failover session loss,
  // and transparent fallback to legacy POST /api/uploads on older servers.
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
      let hashedEnd = offset;
      let resets = 0;
      let needRestart = false;

      onProgress?.({ loaded: offset, total: file.size, percent: file.size ? Math.floor((offset * 100) / file.size) : 100 });

      while (offset < file.size) {
        const end = Math.min(offset + serverChunkSize, file.size);
        const u8 = new Uint8Array(await file.slice(offset, end).arrayBuffer());
        const chunkSum = await sha256Bytes(u8);
        if (offset === hashedEnd) {
          fullHasher.update(u8);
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

        if (next?.restart) {
          needRestart = true;
          break;
        }
        if (next?.committed && next.result?.path) {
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

      if (needRestart) {
        continue;
      }

      knownFullSha = fullHasher.hex();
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
          return { _restart: true, _freshKey: true };
        }
        if (!res.ok) {
          const msg = await readErrorMessage(res);
          throw Object.assign(new Error(msg), { status: res.status, nonRetryable: !isRetryableStatus(res.status) });
        }
        return res.json();
      }, { signal, delays });

      if (commitRes?._restart) {
        if (commitRes._freshKey) key = `${key}-${randomKey().slice(0, 8)}`;
        continue;
      }
      if (typeof commitRes?.path !== "string" || !commitRes.path) throw new Error("missing upload path");
      onProgress?.({ loaded: file.size, total: file.size, percent: 100 });
      return commitRes;
    }
    throw new Error("upload restarted too many times");
  }

  globalThis.duomuXfer = {
    ...(globalThis.duomuXfer || {}),
    CHUNK_SIZE,
    CHUNK_HASH_HEADER,
    createSha256,
    sha256Bytes,
    fileFingerprint,
    uploadFile,
    _internal: {
      DEFAULT_RETRY_DELAYS,
      withRetry,
      isRetryableStatus,
      isMissingRouteResponse,
      readErrorMessage,
    },
  };
})();
