/* Resumable OPFS Range downloader and cache hygiene for Duomu Web. */
(() => {
  "use strict";

  const xfer = globalThis.duomuXfer;
  const { createSha256, createAsyncSha256, sha256Bytes, CHUNK_SIZE } = xfer;
  const { DEFAULT_RETRY_DELAYS, withRetry, isRetryableStatus, readErrorMessage } = xfer._internal;

  const OPFS_PREFIX = "duomu-dl-";
  const OPFS_TTL_MS = 6 * 60 * 60 * 1000;
  const OPFS_QUOTA_BYTES = 512 * 1024 * 1024;
  const MEM_FALLBACK_MAX = 32 * 1024 * 1024;
  const FILE_HASH_HEADER = "X-Duomu-SHA256";
  const CAP_HEADER = "X-Duomu-Xfer";
  const HEX64_RE = /^[0-9a-f]{64}$/;
  const activeDownloadKeys = new Set();

  function sanitizeTag(v, fallback) {
    const p = String(v || "").trim().toLowerCase().replace(/[^0-9a-z_]/g, "");
    return p || fallback;
  }

  function sanitizePrincipal(principal) {
    return sanitizeTag(principal, "anon");
  }

  function sanitizeScope(scope) {
    return sanitizeTag(scope, "local");
  }

  async function isLockHeldCrossTab(key) {
    if (activeDownloadKeys.has(key)) return true;
    const locks = globalThis.navigator?.locks;
    if (typeof locks?.request !== "function") return false;
    try {
      return await locks.request(`duomu-dl-lock:${key}`, { ifAvailable: true }, (lock) => !lock);
    } catch {
      return false;
    }
  }

  async function withDownloadLock(key, fn) {
    activeDownloadKeys.add(key);
    const locks = globalThis.navigator?.locks;
    try {
      if (typeof locks?.request === "function") {
        return await locks.request(`duomu-dl-lock:${key}`, () => fn());
      }
      return await fn();
    } finally {
      activeDownloadKeys.delete(key);
    }
  }

  function parseContentRange(header) {
    const m = /^bytes (\d+)-(\d+)\/(\d+)$/.exec(String(header || "").trim());
    if (!m) return null;
    const start = Number(m[1]), end = Number(m[2]), total = Number(m[3]);
    if (start > end || end >= total) return null;
    return { start, end, total };
  }

  function validSha(s) {
    return HEX64_RE.test(String(s || "").trim().toLowerCase());
  }

  function withShaParam(url) {
    return url.includes("?") ? `${url}&sha256=1` : `${url}?sha256=1`;
  }

  async function sweepDownloadCache(opts = {}) {
    if (!globalThis.navigator?.storage?.getDirectory) return;
    const all = Boolean(opts.all);
    const keepPrincipal = opts.principal ? sanitizePrincipal(opts.principal) : "";
    const targetScope = opts.scope ? sanitizeScope(opts.scope) : "";
    const keepKey = opts.keepKey || "";
    const ttlMs = typeof opts.ttlMs === "number" ? opts.ttlMs : OPFS_TTL_MS;
    const maxBytes = typeof opts.maxBytes === "number" ? opts.maxBytes : OPFS_QUOTA_BYTES;
    const now = Date.now();
    try {
      const root = await globalThis.navigator.storage.getDirectory();
      if (typeof root.entries !== "function") return;
      const entries = [];
      for await (const [name, handle] of root.entries()) {
        if (!name.startsWith(OPFS_PREFIX)) continue;
        entries.push([name, handle]);
      }
      if (all) {
        for (const [name] of entries) {
          try { await root.removeEntry(name); } catch {}
        }
        return;
      }

      const groups = new Map();
      for (const [name, handle] of entries) {
        const isMeta = name.endsWith(".meta.json");
        const isPart = !isMeta && name.endsWith(".part");
        if (!isMeta && !isPart) continue;
        const base = name.slice(0, -(isMeta ? 10 : 5));
        let g = groups.get(base);
        if (!g) { g = { base, part: null, meta: null }; groups.set(base, g); }
        g[isMeta ? "meta" : "part"] = handle;
      }
      const removeGroup = async (base) => {
        try { await root.removeEntry(`${base}.meta.json`); } catch {}
        try { await root.removeEntry(`${base}.part`); } catch {}
      };
      const live = [];
      let totalBytes = 0;
      for (const g of groups.values()) {
        const key = g.base.slice(OPFS_PREFIX.length);
        if (keepKey && key === keepKey) continue;
        if (await isLockHeldCrossTab(key)) continue;
        let meta = null, partFile = null;
        if (g.meta) { try { meta = JSON.parse(await (await g.meta.getFile()).text()); } catch {} }
        if (g.part) { try { partFile = await g.part.getFile(); } catch {} }
        const mtime = Number(meta?.updatedAt) || partFile?.lastModified || 0;
        const parts = key.split("-");
        const nameOwner = parts.length >= 2 ? parts[0] : "";
        const nameScope = parts.length >= 3 ? parts[1] : "";
        const effOwner = meta?.principal ? sanitizePrincipal(meta.principal) : nameOwner;
        const effScope = meta?.scope ? sanitizeScope(meta.scope) : (nameScope || "local");

        // When sweeping for a specific Hub download (targetScope set), never
        // delete another Hub's active partition; only clean other principals
        // during account-level sweeps (boot/login/account-switch).
        if (targetScope && effScope !== targetScope) {
          continue;
        }
        const wrongPrincipal = Boolean(keepPrincipal && effOwner && effOwner !== keepPrincipal);
        const expired = !mtime || (now - mtime > ttlMs);
        const completedStale = Boolean(meta?.completed && now - mtime > 30000);
        if (wrongPrincipal || expired || completedStale || (!g.part && !meta)) {
          await removeGroup(g.base);
          continue;
        }
        const sz = partFile?.size || 0;
        totalBytes += sz;
        live.push({ base: g.base, key, mtime, size: sz });
      }
      if (maxBytes >= 0 && totalBytes > maxBytes) {
        live.sort((a, b) => a.mtime - b.mtime);
        for (const item of live) {
          if (totalBytes <= maxBytes) break;
          if (await isLockHeldCrossTab(item.key)) continue;
          await removeGroup(item.base);
          totalBytes -= item.size;
        }
      }
    } catch {
      // Ignore storage permission errors during background sweep.
    }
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
      const truncateTo = async (size) => {
        const w = await partHandle.createWritable({ keepExistingData: size > 0 });
        await w.truncate(size);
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
      const getFile = async () => partHandle.getFile();
      const cleanup = async () => {
        try { await root.removeEntry(metaName); } catch {}
        try { await root.removeEntry(partName); } catch {}
      };
      return { readMeta, writeMeta, currentSize, writeAt, truncateTo, streamAll, getFile, cleanup };
    } catch {
      return null;
    }
  }

  async function verifyOPFSPrefix(backend, meta, curSize, chunkSize) {
    if (curSize <= 0 || !Array.isArray(meta?.chunkHashes) || meta.chunkHashes.length === 0) {
      return 0;
    }
    const file = await backend.getFile();
    let validOff = 0;
    let idx = 0;
    while (validOff < curSize) {
      const end = Math.min(validOff + chunkSize, curSize);
      if (idx >= meta.chunkHashes.length || !validSha(meta.chunkHashes[idx])) break;
      const u8 = new Uint8Array(await file.slice(validOff, end).arrayBuffer());
      const sum = await sha256Bytes(u8);
      if (sum !== meta.chunkHashes[idx]) break;
      validOff = end;
      idx++;
    }
    if (validOff < curSize) {
      if (typeof backend.truncateTo === "function") {
        await backend.truncateTo(validOff);
        meta.chunkHashes = meta.chunkHashes.slice(0, idx);
      } else {
        await backend.writeAt(0, new Uint8Array(0), true);
        meta.chunkHashes = [];
        return 0;
      }
    }
    return validOff;
  }

  async function hashBlobStreaming(blob, chunkSize) {
    const h = createAsyncSha256();
    const step = chunkSize || CHUNK_SIZE;
    try {
      for (let pos = 0; pos < blob.size; pos += step) {
        const u8 = new Uint8Array(await blob.slice(pos, Math.min(pos + step, blob.size)).arrayBuffer());
        await h.update(u8, { transfer: true });
      }
      return await h.hex();
    } finally {
      h.dispose();
    }
  }

  async function probeRemote(fetchFn, url, headers, credentials, signal, wantSha) {
    const probeURL = wantSha ? withShaParam(url) : url;
    const res = await fetchFn(probeURL, { method: "HEAD", headers, credentials, signal });
    if (res.status === 401 || res.status === 403) {
      const msg = await readErrorMessage(res, "unauthorized");
      throw Object.assign(new Error(msg), { status: res.status, authError: true, nonRetryable: true });
    }
    if (res.status === 405 || res.status === 501) {
      return { unsupported: true };
    }
    if (!res.ok) {
      const msg = await readErrorMessage(res);
      throw Object.assign(new Error(msg), { status: res.status, nonRetryable: !isRetryableStatus(res.status) });
    }
    const cl = Number(res.headers.get("Content-Length"));
    const sha = String(res.headers.get(FILE_HASH_HEADER) || "").trim().toLowerCase();
    return {
      etag: res.headers.get("ETag") || "",
      size: Number.isFinite(cl) && cl >= 0 ? cl : null,
      sha256: validSha(sha) ? sha : "",
      modern: res.headers.get(CAP_HEADER) === "1" || validSha(sha),
    };
  }

  // Resumable Range downloader.
  // - Small same-hub files (<= chunkSize): 1-RTT native browser download.
  // - Without OPFS: native browser download (direct URL for Cookie auth,
  //   one-time short-lived ticket for header-authed cross-hub downloads; only
  //   falls back to bounded 32 MiB memory download if remote Hub is too old).
  // - With OPFS: partitioned by principal, always revalidates auth & version
  //   with the server before delivering cached files, verifies every resumed
  //   chunk hash and final trusted source SHA-256, and sweeps stale entries.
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
    const principal = sanitizePrincipal(opts.principal);
    const scope = sanitizeScope(opts.scope);
    const memLimit = typeof opts.memFallbackMax === "number" ? opts.memFallbackMax : MEM_FALLBACK_MAX;

    if (!hasAuth && !opts.forceChunked && sizeHint !== null && sizeHint <= chunkSize && opts.triggerURL) {
      opts.triggerURL(url, fileName);
      return { native: true };
    }

    const urlHash = createSha256().update(new TextEncoder().encode(url)).hex().slice(0, 32);
    const key = `${principal}-${scope}-${urlHash}`;
    if (!opts.backend) {
      sweepDownloadCache({ principal, scope, keepKey: key });
    }
    const backend = opts.backend || await openOPFSBackend(key);

    if (!backend) {
      if (!hasAuth && opts.triggerURL) {
        opts.triggerURL(url, fileName);
        return { native: true };
      }
      // Header-authed (cross-hub) without OPFS: mint a short-lived one-time
      // principal-bound ticket and submit proof via native POST form so the
      // browser streams straight to disk with zero JS memory and strict
      // caller ownership binding.
      if (hasAuth && typeof opts.mintTicket === "function") {
        const ticket = await opts.mintTicket();
        if (ticket && typeof ticket === "object" && ticket.url && ticket.proof && opts.triggerTicketPost) {
          opts.triggerTicketPost(ticket.url, ticket.proof, fileName);
          return { native: true, ticket: true };
        }
        if (typeof ticket === "string" && ticket && opts.triggerURL) {
          opts.triggerURL(ticket, fileName);
          return { native: true, ticket: true };
        }
      }
      // Legacy remote Hub without ticket route: bounded in-memory fallback.
      if (sizeHint !== null && sizeHint > memLimit) {
        const mb = Math.round(memLimit / (1024 * 1024));
        const msg = globalThis.DuomuI18n?.t("reader.downloadNoOpfsTooBig", { mb })
          ?? `当前浏览器不支持大文件离线暂存，跨节点直接下载上限为 ${mb} MB`;
        throw new Error(msg);
      }
      const memErr = () => Object.assign(new Error(`file exceeds ${Math.round(memLimit / (1024 * 1024))} MB memory fallback limit`), { nonRetryable: true });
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
            if (cr.total > memLimit) throw memErr();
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
            if (Number(res.headers.get("Content-Length")) > memLimit) throw memErr();
            parts.length = 0;
            const buf = new Uint8Array(await res.arrayBuffer());
            if (buf.byteLength > memLimit) throw memErr();
            parts.push(buf);
            total = offset = buf.byteLength;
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

    return withDownloadLock(key, async () => {
    for (let verifyAttempt = 0; verifyAttempt < 2; verifyAttempt++) {
      let meta = verifyAttempt === 0 ? await backend.readMeta() : null;
      let offset = verifyAttempt === 0 ? await backend.currentSize() : 0;
      const expired = Boolean(meta?.updatedAt && Date.now() - meta.updatedAt > OPFS_TTL_MS);
      const wrongOwner = Boolean(meta?.principal && meta.principal !== principal);
      const wrongScope = Boolean(meta?.scope && meta.scope !== scope);
      if (!meta || expired || wrongOwner || wrongScope || typeof meta.size !== "number" || offset > meta.size) {
        meta = { principal, scope, etag: "", sha256: "", size: null, chunkHashes: [], updatedAt: Date.now() };
        offset = 0;
      } else if (offset > 0) {
        // Revalidate auth + remote version whenever cached data exists on disk,
        // and verify persisted prefix chunks before trusting them.
        try {
          const probe = await withRetry(
            () => probeRemote(fetchFn, url, headers, credentials, signal, offset >= meta.size),
            { signal, delays },
          );
          if (!probe.unsupported) {
            const etagChanged = Boolean(probe.etag && meta.etag && probe.etag !== meta.etag);
            const sizeChanged = Boolean(probe.size !== null && probe.size !== meta.size);
            if (etagChanged || sizeChanged) {
              meta = { principal, scope, etag: probe.etag, sha256: probe.sha256, size: probe.size, chunkHashes: [], updatedAt: Date.now() };
              offset = 0;
            } else {
              if (probe.sha256) meta.sha256 = probe.sha256;
              if (probe.etag && !meta.etag) meta.etag = probe.etag;
              if (probe.modern) meta.modern = true;
              offset = await verifyOPFSPrefix(backend, meta, offset, chunkSize);
            }
          } else {
            // Server has no HEAD: never deliver 0-request cached file without
            // hitting the server for auth/freshness.
            if (offset >= meta.size) {
              meta = { principal, scope, etag: "", sha256: "", size: null, chunkHashes: [], updatedAt: Date.now() };
              offset = 0;
            } else {
              offset = await verifyOPFSPrefix(backend, meta, offset, chunkSize);
            }
          }
        } catch (err) {
          if (err?.authError) {
            await backend.cleanup();
          }
          throw err;
        }
      }

      const startedWithResume = offset > 0;
      let total = meta.size;
      let etag = meta.etag || "";
      let sourceSha = meta.sha256 || "";
      let sourceModern = Boolean(meta.modern || sourceSha);
      let chunkHashes = Array.isArray(meta.chunkHashes) ? meta.chunkHashes.slice() : [];
      let usedRange = false;
      let versionDrifted = false;

      if (offset > 0 && total) {
        onProgress?.({ loaded: offset, total, percent: Math.floor((offset * 100) / total), resumed: true });
      }

      while (total === null || offset < total) {
        const end = total !== null ? Math.min(offset + chunkSize - 1, total - 1) : offset + chunkSize - 1;
        const doneFull = await withRetry(async () => {
          const reqHeaders = { ...headers, Range: `bytes=${offset}-${end}` };
          if (offset > 0 && etag) reqHeaders["If-Range"] = etag;
          const res = await fetchFn(url, { headers: reqHeaders, credentials, signal });
          if (res.status === 401 || res.status === 403) {
            await backend.cleanup();
            const msg = await readErrorMessage(res, "unauthorized");
            throw Object.assign(new Error(msg), { status: res.status, authError: true, nonRetryable: true });
          }

          if (res.headers.get(CAP_HEADER) === "1") sourceModern = true;
          const hdrSha = String(res.headers.get(FILE_HASH_HEADER) || "").trim().toLowerCase();
          if (validSha(hdrSha)) {
            sourceModern = true;
            sourceSha = hdrSha;
          }

          if (res.status === 206) {
            usedRange = true;
            const cr = parseContentRange(res.headers.get("Content-Range"));
            if (!cr || cr.start !== offset) throw new Error("invalid Content-Range");
            const respETag = res.headers.get("ETag") || "";
            if ((total !== null && cr.total !== total) || (etag && respETag && respETag !== etag)) {
              versionDrifted = true;
              return true;
            }
            const buf = new Uint8Array(await res.arrayBuffer());
            const want = cr.end - cr.start + 1;
            if (buf.byteLength !== want) throw new Error("truncated chunk");
            total = cr.total;
            etag ||= respETag;
            const csum = await sha256Bytes(buf);
            await backend.writeAt(offset, buf, offset === 0);
            const idx = Math.floor(offset / chunkSize);
            chunkHashes[idx] = csum;
            offset += want;
            await backend.writeMeta({ principal, scope, modern: sourceModern, etag, sha256: sourceSha, size: total, offset, chunkHashes, updatedAt: Date.now() });
            onProgress?.({ loaded: offset, total, percent: total ? Math.floor((offset * 100) / total) : 100 });
            return false;
          }
          if (res.status === 200) {
            const cl = Number(res.headers.get("Content-Length"));
            etag = res.headers.get("ETag") || "";
            chunkHashes = [];
            let written = 0;
            if (res.body?.getReader && typeof backend.streamAll === "function") {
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
            await backend.writeMeta({ principal, scope, modern: sourceModern, etag, sha256: sourceSha, size: total, offset, chunkHashes, updatedAt: Date.now() });
            onProgress?.({ loaded: offset, total, percent: 100 });
            return true;
          }
          if (res.status === 416) {
            if (offset === 0) {
              await backend.writeAt(0, new Uint8Array(0), true);
              total = 0;
              return true;
            }
            versionDrifted = true;
            return true;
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

      if (versionDrifted) {
        await backend.cleanup();
        if (verifyAttempt === 0) continue;
        throw new Error("remote file changed during download");
      }

      const file = await backend.getFile(fileName);
      if (!sourceSha && (sourceModern || (usedRange && etag))) {
        let probe;
        try {
          probe = await withRetry(
            () => probeRemote(fetchFn, url, headers, credentials, signal, true),
            { signal, delays },
          );
        } catch (err) {
          if (err?.authError) {
            await backend.cleanup();
          }
          // Keep OPFS staging on transient verification outage and fail loudly
          // instead of silently delivering unverified or spliced bytes.
          throw err;
        }
        if (!probe.unsupported) {
          if (probe.etag && etag && probe.etag !== etag) {
            await backend.cleanup();
            if (verifyAttempt === 0) continue;
            throw new Error("remote file changed during download");
          }
          if (probe.sha256) {
            sourceSha = probe.sha256;
          } else if (sourceModern || probe.modern) {
            throw new Error("remote source did not provide authoritative file checksum");
          }
        } else if (sourceModern) {
          throw new Error("remote source checksum verification unsupported");
        }
      }
      if (validSha(sourceSha)) {
        const localSha = await hashBlobStreaming(file, chunkSize);
        if (localSha !== sourceSha) {
          await backend.cleanup();
          if (verifyAttempt === 0) continue;
          throw new Error("downloaded file checksum mismatch");
        }
      }

      await backend.writeMeta({ principal, scope, modern: sourceModern, etag, sha256: sourceSha, size: total, offset, chunkHashes, completed: true, updatedAt: Date.now() });
      opts.triggerBlob?.(file, fileName);
      const cleanDelay = typeof opts.cleanupDelayMs === "number" ? opts.cleanupDelayMs : 15000;
      if (cleanDelay === 0) {
        await backend.cleanup();
      } else {
        const timer = setTimeout(() => { backend.cleanup(); }, cleanDelay);
        timer?.unref?.();
      }
      return { file, size: offset, resumed: startedWithResume };
    }
    throw new Error("downloaded file checksum mismatch");
    });
  }

  globalThis.duomuXfer.MEM_FALLBACK_MAX = MEM_FALLBACK_MAX;
  globalThis.duomuXfer.downloadFile = downloadFile;
  globalThis.duomuXfer.sweepDownloadCache = sweepDownloadCache;
})();
