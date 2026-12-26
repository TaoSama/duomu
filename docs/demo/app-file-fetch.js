duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get IMG_EXT() { return IMG_EXT; },
    get MD_EXT() { return MD_EXT; },
    get HTML_EXT() { return HTML_EXT; },
    get VIDEO_EXT() { return VIDEO_EXT; },
    get AUDIO_EXT() { return AUDIO_EXT; },
    get PDF_EXT() { return PDF_EXT; },
    get STRUCTURED_EXT() { return STRUCTURED_EXT; },
    get fileLinkAttrs() { return fileLinkAttrs; },
    get fileLinkTarget() { return fileLinkTarget; },
    get IMG_TYPE() { return IMG_TYPE; },
    get imgMime() { return imgMime; },
    get fileContextMachine() { return fileContextMachine; },
    get fileReadRoute() { return fileReadRoute; },
    get fileRequestPath() { return fileRequestPath; },
    get fetchDirectory() { return fetchDirectory; },
    get fetchFileDiff() { return fetchFileDiff; },
    get fetchFile() { return fetchFile; },
    get fileTries() { return fileTries; },
    get findFile() { return findFile; },
  };

  // ───────────────────────────── file viewer
  // A file an agent mentions opens here, read-only, from the computer it is on.
  const IMG_EXT = /\.(png|jpe?g|gif|webp|svg|bmp|ico)$/i;
  const MD_EXT = /\.(md|markdown|mdx)$/i;
  const HTML_EXT = /\.html?$/i;
  const VIDEO_EXT = /\.(mp4|webm|mov|m4v|ogv|mkv)$/i;
  const AUDIO_EXT = /\.(mp3|wav|m4a|ogg|opus|aac|flac|weba)$/i;
  const PDF_EXT = /\.pdf$/i;
  const STRUCTURED_EXT = /\.(xlsx|csv|tsv|docx|pptx|zip|tar|tgz|tar\.gz)$/i;
  // Main chat keeps .csv/.tsv in its text/code reader (copy, wrap, offline cache).
  const MAIN_STRUCTURED_EXT = /\.(xlsx|docx|pptx|zip|tar|tgz|tar\.gz)$/i;
  const fileLinkAttrs = (rawPath, escapedPath, titleText) => IMG_EXT.test(rawPath)
    ? `class="fpath img-link" href="#" data-path="${escapedPath}" title="${(0, shared.esc)(globalThis.DuomuI18n?.t("reader.viewImage", { name: rawPath.split("/").pop() || rawPath }) ?? ("查看大图 " + (rawPath.split("/").pop() || rawPath)))}"`
    : `class="fpath" href="#" data-path="${escapedPath}" title="${titleText}"`;
  function fileLinkTarget(link) {
    const { path, fileMachine, fileFallback } = link.dataset;
    if (fileMachine !== undefined) {
      const name = fileMachine.toLowerCase();
      const machines = shared.state.machines || [];
      const match = machines.find((m) => m.id.toLowerCase() === name) ?? machines.find((m) => m.name?.toLowerCase() === name);
      const machine = !name || name === "hub" || name === "local" || match?.local ? "" : match?.id ?? fileMachine;
      return { path, machine, fallback: fileFallback === "1" };
    }
    if (fileFallback !== "1") return { path };
    const source = link.closest("#fv-body") ? shared.fvCur : link.closest("#rv-body") ? shared.rvCur : null;
    const machine = source?.machine ?? link.closest(".msg")?.dataset.fileOrigin ?? fileContextMachine() ?? "";
    return { path, machine, fallback: true };
  }
  const IMG_TYPE = { svg: "image/svg+xml", jpg: "image/jpeg", jpeg: "image/jpeg", ico: "image/x-icon" };
  const imgMime = (p) => {
    const ext = String(p || "").split(".").pop().toLowerCase();
    return IMG_TYPE[ext] || "image/" + ext;
  };
  function fileContextMachine() {
    let v;
    if (shared.view === "pane") v = (0, shared.find)(shared.current);
    if (shared.view === "ext") {
      const id = shared.extCur || "";
      v = id.startsWith("h:") ? shared.hist.find((h) => h.id === id.slice(2)) : shared.ext.find((x) => x.id === id);
    }
    if (v) return v.machine || (v.hub ? "!" + v.hub : "");
  }
  const FILE_HTML_MAX = 20 << 20; // fileHTMLMax in files.go
  const FILE_IMG_MAX = 20 << 20; // fileImageMax in files.go
  const FILE_MEDIA_MAX = 100 << 20; // fileMediaMax in files.go
  const FILE_STRUCTURED_MAX = 20 << 20; // structuredPreviewFileMax in file_structured_preview.go
  async function discardBody(res) {
    try { await res?.body?.cancel(); } catch {}
  }
  async function fetchHTMLPreview(path, machine, signal, reader, cacheReader) {
    const hub = (0, shared.hubOf)(machine || "");
    if (machine?.includes("!") && !hub) throw new Error(globalThis.DuomuI18n?.t("reader.noHub") ?? "找不到文件所在的 Duomu");
    const r = (0, shared.routeReq)("/api/file/preview", undefined, hub || false);
    const res = await fetch(r.url, {
      method: "POST", signal, redirect: "error",
      headers: { "Content-Type": "application/json", ...(hub ? { Authorization: "Bearer " + hub.token } : {}) },
      credentials: hub ? "omit" : "same-origin",
      body: JSON.stringify({ path, machine: hub ? (0, shared.untag)(machine, hub) : machine, reader: cacheReader || undefined }),
    });
    if (res.headers.get("X-File-Cached") === "1") return readFileResponse(res, path, machine);
    const json = res.headers.get("Content-Type")?.startsWith("application/json");
    // The original single-file viewer also works with hubs and nodes from
    // before this endpoint existed. It cannot request local resources.
    if ((!json && [404, 405].includes(res.status)) || res.status === 501) {
      await discardBody(res);
      if (signal?.aborted) throw signal.reason;
      return fetchFile(path, machine, { signal, singleHTML: true, reader, cacheReader });
    }
    if (res.status === 404) {
      return reader && res.headers.get("X-File-Kind") === "directory" ? { kind: "directory", machine } : null;
    }
    const data = json ? await res.json() : {};
    if (res.status === 413) return oversizedHTML(path, machine);
    if (!res.ok) throw new Error(data.error || (globalThis.DuomuI18n?.t("reader.cantOpen") ?? "打不开这个文件"));
    const previewPath = /^\/preview\/[a-f0-9]{48}\/[^/\\?#]+\.html?$/i;
    if (typeof data.url !== "string" || !previewPath.test(data.url) || typeof data.path !== "string" ||
        !Number.isInteger(data.size) || data.size < 0 || data.size > FILE_HTML_MAX) {
      throw new Error(globalThis.DuomuI18n?.t("reader.badHtmlPreview") ?? "HTML 预览链接无效");
    }
    const previewURL = new URL(data.url, new URL(r.url, location.href)).href;
    return { kind: "html", path: data.path, size: data.size, machine, previewURL };
  }
  const oversizedHTML = (path, machine, size) => ({ kind: "html", path, machine, size, oversized: true });
  // The API cleans the path after trimming the input. An explicit final
  // component preserves whitespace in a name obtained from a directory.
  const fileRequestPath = (path) => path.trimEnd() === path ? path : path + "/.";
  function fileReadRoute(query, machine, scoped) {
    if (!scoped) return (0, shared.routeReq)("/api/file?" + query + (machine ? "&machine=" + encodeURIComponent(machine) : ""));
    const hub = (0, shared.hubOf)(machine || "");
    if (machine?.includes("!") && !hub) throw new Error(globalThis.DuomuI18n?.t("reader.noHub") ?? "找不到文件所在的 Duomu");
    const target = hub ? (0, shared.untag)(machine, hub) : machine ?? "";
    return { url: (hub?.url || "") + "/api/file?machine=" + encodeURIComponent(target) + "&" + query, hub };
  }
  const DIRECTORY_TIMEOUT_MS = 12_000;
  async function fetchDirectory(path, machine, cursor, signal) {
    const hub = (0, shared.hubOf)(machine || "");
    if (machine?.includes("!") && !hub) throw Object.assign(new Error(), { status: 503 });
    const q = new URLSearchParams({ machine: hub ? (0, shared.untag)(machine, hub) : machine ?? "" });
    const base = hub ? hub.url : "";
    q.set("path", fileRequestPath(path));
    if (cursor) q.set("cursor", cursor);
    const res = await fetch(base + "/api/file/directory?" + q, {
      signal: AbortSignal.any([signal, AbortSignal.timeout(DIRECTORY_TIMEOUT_MS)]), credentials: hub ? "omit" : "same-origin",
      headers: hub ? { Authorization: "Bearer " + hub.token } : {},
    });
    if (res.status === 401 && !hub) {
      (0, shared.showLogin)();
      throw Object.assign(new Error("unauthorized"), { status: res.status });
    }
    const json = res.headers.get("Content-Type")?.startsWith("application/json");
    const data = json ? await res.json() : {};
    if (!res.ok) {
      const unsupported = data.code === "directory_unsupported" || (!json && [404, 405].includes(res.status));
      throw Object.assign(new Error(data.error), {
        status: res.status, code: unsupported ? "unsupported" : data.code,
      });
    }
    return data;
  }
  const FILE_DIFF_TIMEOUT_MS = 8_000;
  async function fetchFileDiff(path, machine, signal) {
    const hub = (0, shared.hubOf)(machine || "");
    if (machine?.includes("!") && !hub) return null;
    const target = hub ? (0, shared.untag)(machine, hub) : machine ?? "";
    const q = new URLSearchParams({ path: fileRequestPath(path) });
    if (target) q.set("machine", target);
    const base = hub ? hub.url : "";
    const reqSignal = signal && typeof AbortSignal?.any === "function" && typeof AbortSignal?.timeout === "function"
      ? AbortSignal.any([signal, AbortSignal.timeout(FILE_DIFF_TIMEOUT_MS)])
      : (signal || (typeof AbortSignal?.timeout === "function" ? AbortSignal.timeout(FILE_DIFF_TIMEOUT_MS) : undefined));
    try {
      const res = await fetch(base + "/api/file/diff?" + q, {
        signal: reqSignal,
        credentials: hub ? "omit" : "same-origin",
        headers: hub ? { Authorization: "Bearer " + hub.token } : {},
      });
      if (!res.ok) {
        await discardBody(res);
        return null;
      }
      if (!res.headers.get("Content-Type")?.startsWith("application/json")) {
        await discardBody(res);
        return null;
      }
      const data = await res.json();
      if (!data || typeof data.status !== "string") return null;
      return data;
    } catch {
      return null;
    }
  }
  // thumb: a picture comes shrunk by the computer it is on (X-File-Thumb).
  async function fetchFile(path, machine, { thumb = false, signal, singleHTML = false, versionOnly = false, sameMachine = false, reader = false, cacheReader = false, structured = false } = {}) {
    const isImage = IMG_EXT.test(path), isHTML = HTML_EXT.test(path);
    const isStructured = !versionOnly && structured && MAIN_STRUCTURED_EXT.test(path);
    const isAV = !versionOnly && (VIDEO_EXT.test(path) || AUDIO_EXT.test(path));
    const isPDF = !versionOnly && PDF_EXT.test(path);
    const isMedia = isAV || isPDF;
    if (isHTML && !versionOnly && !singleHTML && !window.__duomuDemo) return fetchHTMLPreview(path, machine, signal, reader, cacheReader);
    const as = isImage ? (thumb ? "&as=thumb" : "&as=image") : isHTML ? "&as=html" : isStructured ? "&as=structured" : isMedia ? "&as=media" : "";
    const cache = cacheReader && !thumb && !versionOnly && !isMedia && !isStructured;
    const q = `path=${encodeURIComponent(sameMachine ? fileRequestPath(path) : path)}${as}${cache ? "&reader=1" : ""}`;
    // Reader previews pass through the hub cache. Inline images can use the
    // faster local original when the browser has direct access.
    const direct = isImage && !versionOnly && !cache ? await directFile(machine, "/api/file?" + q.replace("&as=thumb", "&as=image"), signal) : null;
    let res = direct?.res || null, route = null, method = "GET";
    try {
      if (!res) {
        route = fileReadRoute(q, machine, isHTML || sameMachine);
        method = versionOnly || (isMedia && !route.hub) ? "HEAD" : "GET";
        res = await fetch(route.url, { method, headers: route.hub ? { Authorization: "Bearer " + route.hub.token } : {}, credentials: route.hub ? "omit" : "same-origin", signal });
      }
      if (versionOnly) {
        const kind = res.headers.get("X-File-Kind"), version = res.headers.get("X-File-Version");
        return res.ok && (kind === "text" || kind === "html") && /^[0-9a-f]{7}$/.test(version) ? { version } : null;
      }
      if (res.status === 404) {
        await discardBody(res);
        if (signal?.aborted) throw signal.reason;
        return null;
      }
      if (isHTML && res.status === 413) {
        await discardBody(res);
        if (signal?.aborted) throw signal.reason;
        return oversizedHTML(path, machine);
      }
      if (isStructured && res.status === 413) {
        await discardBody(res);
        if (signal?.aborted) throw signal.reason;
        return { kind: "binary", path, machine, size: +res.headers.get("X-File-Size") || (FILE_STRUCTURED_MAX + 1), oversizedStructured: true };
      }
      if (isStructured && res.status === 415) {
        await discardBody(res);
        if (signal?.aborted) throw signal.reason;
        return { kind: "binary", path, machine, size: +res.headers.get("X-File-Size") || 0 };
      }
      if (isMedia && res.status === 413) {
        await discardBody(res);
        if (signal?.aborted) throw signal.reason;
        return { kind: "binary", path, machine, size: +res.headers.get("X-File-Size") || (FILE_MEDIA_MAX + 1), oversizedMedia: true };
      }
      if (isMedia && res.status === 415) {
        await discardBody(res);
        if (signal?.aborted) throw signal.reason;
        return { kind: "binary", path, machine, size: +res.headers.get("X-File-Size") || 0 };
      }
      if (!res.ok) {
        if (method === "HEAD" && route) {
          await discardBody(res);
          if (signal?.aborted) throw signal.reason;
          res = await fetch(route.url, { method: "GET", headers: route.hub ? { Authorization: "Bearer " + route.hub.token } : {}, credentials: route.hub ? "omit" : "same-origin", signal });
          if (res.ok) {
            await discardBody(res);
            if (signal?.aborted) throw signal.reason;
            throw new Error(globalThis.DuomuI18n?.t("reader.cantOpen") ?? "打不开这个文件");
          }
        }
        let e = {};
        if (res.headers.get("Content-Type")?.startsWith("application/json")) {
          try { e = await res.json(); } catch {}
        }
        if (reader && res.status === 400 && e.error === "这是一个文件夹") return { kind: "directory", machine };
        throw new Error(e.error || (globalThis.DuomuI18n?.t("reader.cantOpen") ?? "打不开这个文件"));
      }
      if (isStructured && res.headers.get("Content-Type")?.startsWith("application/json")) {
        const data = await res.json();
        return {
          kind: "structured", structured: data, size: +res.headers.get("X-File-Size") || 0,
          path: decodeURIComponent(res.headers.get("X-File-Path") || path), machine,
        };
      }
      const kind = res.headers.get("X-File-Kind"), size = +res.headers.get("X-File-Size") || 0;
      if (isMedia && !route?.hub && (kind === "video" || kind === "audio" || kind === "pdf")) {
        await discardBody(res);
        return {
          kind, size, path: decodeURIComponent(res.headers.get("X-File-Path") || path),
          machine, mediaURL: route.url, mime: res.headers.get("Content-Type") || "",
        };
      }
      // A computer on an older Duomu doesn't know as=thumb: ask it for the original.
      if (thumb && isImage && kind !== "image" && size <= FILE_IMG_MAX) {
        await discardBody(res);
        direct?.release();
        if (signal?.aborted) throw signal.reason;
        return await fetchFile(path, machine, { signal, sameMachine, reader });
      }
      if (isHTML && size > FILE_HTML_MAX) {
        await discardBody(res);
        if (signal?.aborted) throw signal.reason;
        return oversizedHTML(path, machine, size);
      }
      if (isHTML && kind !== "html") {
        await discardBody(res);
        if (signal?.aborted) throw signal.reason;
        throw new Error(globalThis.DuomuI18n?.t("reader.noHtmlSupport") ?? "文件所在的电脑暂不支持 HTML 预览");
      }
      const out = await readFileResponse(res, path, machine);
      if (isPDF && kind === "pdf" && !route?.hub) out.mediaURL = route?.url || "";
      if (isAV && (kind === "video" || kind === "audio")) out.mime = res.headers.get("Content-Type") || "";
      return out;
    } finally {
      direct?.release();
    }
  }
  async function readFileResponse(res, path, machine) {
    const kind = res.headers.get("X-File-Kind"), size = +res.headers.get("X-File-Size") || 0;
    const blob = await res.blob();
    if (kind === "html" && (blob.size !== size || blob.size > FILE_HTML_MAX)) throw new Error(globalThis.DuomuI18n?.t("reader.htmlIncomplete") ?? "HTML 文件读取不完整");
    return { kind, size, version: res.headers.get("X-File-Version"), thumb: res.headers.get("X-File-Thumb") === "1",
      path: decodeURIComponent(res.headers.get("X-File-Path") || path), blob, machine,
      cached: res.headers.get("X-File-Cached") === "1" };
  }
  // A picture on the computer this browser runs on comes from its node's
  // local port (direct.go), not round the hub, once findFile has found out
  // the computer that had one can be reached that way.
  async function directFile(machine, q, signal) {
    if (signal?.aborted) throw signal.reason;
    const d = machine && !(0, shared.hubOf)(machine) && (0, shared.directOfMachine)(machine);
    if (!d) return null;
    const ctl = new AbortController(), stop = () => ctl.abort(signal?.reason);
    const release = () => signal?.removeEventListener("abort", stop);
    signal?.addEventListener("abort", stop, { once: true });
    const timer = setTimeout(() => ctl.abort(), shared.DIRECT_TIMEOUT_MS); // till it answers; reading the picture may take longer
    let keep = false;
    try {
      const res = await fetch((0, shared.directAt)(d, q), { signal: ctl.signal });
      if (res.ok || res.status === 404) {
        keep = true;
        return { res, release };
      }
      await discardBody(res);
      if (signal?.aborted) throw signal.reason;
    } catch (err) {
      if (signal?.aborted) throw err;
    } finally {
      clearTimeout(timer);
      if (!keep) release();
    }
    (0, shared.dropDirectMachine)(machine);
    return null;
  }
  // Where the message came from first, then the computer this browser runs
  // on (reached directly: no need to wait on the others' "not here"), then
  // the hub, then every other computer.
  const fileTries = (from = fileContextMachine()) => {
    const ms = (shared.state.machines || []).filter((m) => !m.hub && (m.local || m.online)).map((m) => m.local ? "" : m.id);
    return [...new Set([...(from == null ? [] : [from]), ...ms.filter((m) => (0, shared.directOfMachine)(m)), "", ...ms])];
  };
  // Every computer is asked at once (one after another took a round trip
  // each); the first in `tries` order that has the file wins, or for a name
  // Duomu made up (on one computer only), the first to answer with it. A
  // computer that fails only matters when none has it.
  // The computer that had it may be this one: next time, ask it directly.
  // Only once local network access is allowed (a terminal of this computer
  // asked for it): looking at a picture must never bring up Chrome's prompt.
  const lanAllowed = async () => {
    try { return (await navigator.permissions.query({ name: "local-network-access" })).state === "granted"; } catch { return false; }
  };
  const found = (f) => {
    if (f.machine && !(0, shared.hubOf)(f.machine)) lanAllowed().then((ok) => ok && (0, shared.probeDirectMachine)(f.machine));
    return f;
  };
  const FILE_FALLBACK_BUDGET_MS = 1500;
  function waitFileAsk(ask, ctl, external, budgetMs) {
    return new Promise((resolve, reject) => {
      let done = false, timer;
      const finish = (fn, value) => {
        if (done) return;
        done = true;
        if (timer !== undefined) clearTimeout(timer);
        ctl.signal.removeEventListener("abort", onAbort);
        fn(value);
      };
      const onAbort = () => {
        if (external?.aborted) finish(reject, external.reason);
      };
      if (external?.aborted) return finish(reject, external.reason);
      ctl.signal.addEventListener("abort", onAbort, { once: true });
      ask.then((value) => finish(resolve, { settled: true, value }));
      if (budgetMs > 0 && typeof setTimeout === "function") {
        timer = setTimeout(() => { timer = undefined; finish(resolve, { settled: false }); }, budgetMs);
      }
    });
  }
  function raceFileAsks(asks, { ctl, external, budgetMs, initialCached = null, anyLive = false, deferred = null, onBudget = null } = {}) {
    if (!asks.length && !deferred) {
      return Promise.resolve({ file: initialCached, err: null, extraRan: false });
    }
    return new Promise((resolve, reject) => {
      const slots = new Array(asks.length);
      let remaining = asks.length;
      let err = null, cached = initialCached, expired = !(budgetMs > 0);
      let extraStarted = false, extraDone = true;
      let done = false, timer;

      const finish = (fn, value) => {
        if (done) return;
        done = true;
        if (timer !== undefined) clearTimeout(timer);
        ctl.signal.removeEventListener("abort", onAbort);
        fn(value);
      };
      const onAbort = () => {
        if (external?.aborted) finish(reject, external.reason);
      };
      const firstCached = () => {
        if (cached) return cached;
        for (const s of slots) {
          if (s?.value?.cached) return s.value;
        }
        return null;
      };
      const startExtra = () => {
        if (extraStarted || !onBudget) return;
        extraStarted = true;
        const more = onBudget();
        if (!more?.length) return;
        extraDone = false;
        let extraLeft = more.length;
        more.forEach((p) => p.then((f) => {
          extraLeft--;
          if (f && !f.err && !f.cached) {
            finish(resolve, { file: f, err, extraRan: true });
            return;
          }
          if (f?.cached) cached ||= f;
          if (!extraLeft) extraDone = true;
          check();
        }));
      };
      const check = () => {
        if (done) return;
        if (external?.aborted) return finish(reject, external.reason);
        if (anyLive) {
          for (const s of slots) {
            if (s?.value && !s.value.err && !s.value.cached) return finish(resolve, { file: s.value, err, extraRan: extraStarted });
          }
        }
        for (let i = 0; i < slots.length; i++) {
          if (!slots[i]) break;
          const v = slots[i].value;
          if (v && !v.err && !v.cached) return finish(resolve, { file: v, err, extraRan: extraStarted });
        }
        if (expired) {
          for (const s of slots) {
            if (s?.value && !s.value.err && !s.value.cached) return finish(resolve, { file: s.value, err, extraRan: extraStarted });
          }
          const bestCached = firstCached();
          if (bestCached) return finish(resolve, { file: bestCached, err, extraRan: extraStarted });
          startExtra();
        }
        if (remaining === 0 && extraDone) {
          const bestCached = firstCached();
          if (bestCached) return finish(resolve, { file: bestCached, err, extraRan: extraStarted });
          for (const s of slots) {
            if (s?.value?.err) { err ||= s.value.err; break; }
          }
          finish(resolve, { file: null, err, extraRan: extraStarted });
        }
      };

      if (external?.aborted) return finish(reject, external.reason);
      ctl.signal.addEventListener("abort", onAbort, { once: true });

      if (deferred) {
        deferred.then((f) => {
          if (done) return;
          if (f?.err) err ||= f.err;
          else if (f?.cached) cached ||= f;
          else if (f) return finish(resolve, { file: f, err, extraRan: extraStarted });
          check();
        });
      }
      asks.forEach((p, idx) => p.then((value) => {
        slots[idx] = { value };
        remaining--;
        check();
      }));

      if (!expired && typeof setTimeout === "function") {
        timer = setTimeout(() => {
          timer = undefined;
          expired = true;
          check();
        }, budgetMs);
      }
      check();
    });
  }
  async function findFile(path, tries = fileTries(), { preferFirst = false, searchOffline = false, fallbackBudgetMs = FILE_FALLBACK_BUDGET_MS, ...opts } = {}) {
    let err = null, cached = null, pendingFirst = null;
    const requested = tries, external = opts.signal;
    const ctl = new AbortController();
    if (external) {
      const onAbort = () => ctl.abort(external.reason);
      if (external.aborted) onAbort();
      else {
        external.addEventListener("abort", onAbort, { once: true });
        ctl.signal.addEventListener("abort", () => external.removeEventListener("abort", onAbort), { once: true });
      }
    }
    const reqOpts = { ...opts, signal: ctl.signal };
    const offlineList = () => searchOffline
      ? (shared.state.machines || []).filter((m) => !m.hub && !m.local && !m.online && !requested.includes(m.id))
      : [];
    const launchOffline = () => offlineList().map((m) => fetchFile(path, m.id, reqOpts).catch(() => null));
    try {
      if (preferFirst && tries.length) {
        const [first, ...rest] = tries;
        const firstAsk = fetchFile(path, first, reqOpts).catch((e) => ({ err: e }));
        const hasFallback = rest.length > 0 || offlineList().length > 0;
        const firstRes = await waitFileAsk(firstAsk, ctl, external, hasFallback ? fallbackBudgetMs : 0);
        if (firstRes.settled) {
          const file = firstRes.value;
          if (file?.err) err = file.err;
          else if (file?.cached) cached = file;
          else if (file) return found(file);
        } else {
          pendingFirst = firstAsk;
        }
        tries = rest;
      }
      if (external?.aborted) throw external.reason;
      const asks = tries.map((m) => fetchFile(path, m, reqOpts).catch((e) => ({ err: e })));
      const res = await raceFileAsks(asks, {
        ctl, external, budgetMs: fallbackBudgetMs, initialCached: cached,
        anyLive: shared.IMG_FIXED.test(path), deferred: pendingFirst,
        onBudget: searchOffline ? launchOffline : null,
      });
      if (res.file) return res.file.cached ? res.file : found(res.file);
      err ||= res.err;
      if (searchOffline && !res.extraRan) {
        if (external?.aborted) throw external.reason;
        const offlineAsks = launchOffline();
        if (offlineAsks.length) {
          const offRes = await raceFileAsks(offlineAsks, {
            ctl, external, budgetMs: fallbackBudgetMs, deferred: pendingFirst,
          });
          if (offRes.file) return offRes.file.cached ? offRes.file : found(offRes.file);
        }
      }
      if (pendingFirst) {
        const firstRes = await waitFileAsk(pendingFirst, ctl, external, 0);
        const file = firstRes.value;
        if (file?.err) err ||= file.err;
        else if (file) return file.cached ? file : found(file);
      }
      if (external?.aborted) throw external.reason;
      if (err) throw err;
      return null;
    } finally { ctl.abort(); }
  }
});
