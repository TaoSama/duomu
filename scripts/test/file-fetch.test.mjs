import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import http from "node:http";
import vm from "./page-vm.mjs";

function fileFetch(fetch, options = {}) {
  let shared;
  const context = {
    AbortController, AbortSignal, URLSearchParams, fetch, setTimeout, clearTimeout,
    duomuApp: { register(factory) {
      const module = factory({ routeReq: (url) => ({ url }), hubOf: () => null, IMG_FIXED: /$^/, state: { machines: [] }, ...options });
      shared = module.next().value;
      module.next();
    } },
  };
  vm.runInNewContext(readFileSync(new URL("../../web/app-file-fetch.js", import.meta.url), "utf8"), context);
  return shared;
}

const fileSearch = (fetch, machines = []) => fileFetch(fetch, { state: { machines } }).findFile;

test("file lookup falls back to the hub when the first computer returns 502", async () => {
  const attempted = [];
  const findFile = fileSearch(async (url) => {
    attempted.push(url);
    return url.includes("machine=")
      ? new Response('{"error":"computer offline"}', { status: 502 })
      : new Response("sample", { headers: { "X-File-Kind": "text" } });
  });
  const file = await findFile("/notes.md", ["runner", ""], { preferFirst: true });
  assert.equal(file.machine, "");
  assert.equal(await file.blob.text(), "sample");
  assert.deepEqual(attempted, ["/api/file?path=%2Fnotes.md&machine=runner", "/api/file?path=%2Fnotes.md"]);
});

test("file lookup preserves the origin error after misses and skips empty or cancelled searches", async () => {
  const failure = new Error("origin offline"), ctl = new AbortController();
  const attempted = [];
  const findFile = fileSearch(async (url, { signal }) => {
    attempted.push(url);
    if (signal?.aborted) throw signal.reason;
    if (url.includes("machine=")) throw failure;
    return new Response(null, { status: 404 });
  });
  assert.equal(await findFile("/notes.md", [], { preferFirst: true }), null);
  assert.deepEqual(attempted, []);
  await assert.rejects(findFile("/notes.md", ["runner", ""], { preferFirst: true }), (err) => err === failure);
  assert.equal(attempted.length, 2);
  ctl.abort();
  await assert.rejects(findFile("/notes.md", ["runner", ""], { preferFirst: true, signal: ctl.signal }),
    (err) => err === ctl.signal.reason);
  assert.equal(attempted.length, 3);
});

test("file lookup prefers live content over a cached response from an earlier machine", async () => {
  const findFile = fileSearch(async (url) => {
    const headers = { "X-File-Kind": "text" };
    if (url.includes("machine=runner")) {
      headers["X-File-Cached"] = "1";
      return new Response("old", { headers });
    }
    return new Response("fresh", { headers });
  });
  for (const preferFirst of [true, false]) {
    const file = await findFile("/notes.md", ["runner", ""], { preferFirst, cacheReader: true });
    assert.equal(file.machine, "");
    assert.equal(file.cached, false);
    assert.equal(await file.blob.text(), "fresh");
  }
});

test("file lookup checks known offline machines only after the normal candidates miss", async () => {
  const attempted = [];
  const findFile = fileSearch(async (url) => {
    const query = new URL(url, "https://hub.example").searchParams;
    const machine = query.get("machine") || "";
    attempted.push(machine);
    assert.equal(query.get("reader"), "1");
    if (machine !== "runner") return new Response(null, { status: 404 });
    return new Response("last successful read", {
      headers: { "X-File-Kind": "text", "X-File-Cached": "1" },
    });
  }, [
    { id: "earlier", online: false },
    { id: "runner", online: false },
    { id: "online", online: true },
    { id: "linked", hub: "remote", online: false },
  ]);
  const wanted = ["earlier", "", "online"];
  assert.equal(await findFile("/notes.md", wanted, { preferFirst: true, cacheReader: true }), null);
  assert.deepEqual(attempted.splice(0), wanted);
  const file = await findFile("/notes.md", wanted, { preferFirst: true, cacheReader: true, searchOffline: true });
  assert.deepEqual(attempted, [...wanted, "runner"]);
  assert.equal(file.machine, "runner");
  assert.equal(file.cached, true);
  assert.equal(await file.blob.text(), "last successful read");
});

test("a directory gateway error stays retryable while missing endpoints remain unsupported", async () => {
  for (const [status, code] of [[502, undefined], [404, "unsupported"], [405, "unsupported"]]) {
    const { fetchDirectory } = fileFetch(async () => new Response("proxy response", { status }));
    await assert.rejects(fetchDirectory("/shots", "", "", new AbortController().signal), { status, code });
  }
});

test("only a local directory 401 opens the login dialog", async () => {
  for (const remote of [false, true]) {
    let logins = 0;
    const hub = remote ? { url: "https://example.test" } : null;
    const { fetchDirectory } = fileFetch(async () => new Response(null, { status: 401 }), {
      hubOf: () => hub, untag: () => "", showLogin: () => { logins++; },
    });
    await assert.rejects(fetchDirectory("/shots", "", "", new AbortController().signal), { status: 401 });
    assert.equal(logins, remote ? 0 : 1);
  }
});

function abortablePending(signals, key, signal) {
  signals.set(key, signal);
  return new Promise((_, reject) => {
    if (signal?.aborted) reject(signal.reason);
    else signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
  });
}

test("file lookup returns cached content after budget expires instead of waiting on hanging backups", async () => {
  for (const [preferFirst, tries] of [
    [true, ["runner", "", "slow"]],
    [false, ["slow", "runner", ""]],
  ]) {
    const signals = new Map();
    const findFile = fileSearch(async (url, { signal }) => {
      const machine = new URL(url, "https://hub.example").searchParams.get("machine") || "";
      if (machine === "runner") {
        return new Response("cached copy", { headers: { "X-File-Kind": "text", "X-File-Cached": "1" } });
      }
      if (machine === "slow") return abortablePending(signals, machine, signal);
      return new Response(null, { status: 404 });
    });
    const file = await findFile("/notes.md", tries, { preferFirst, cacheReader: true, fallbackBudgetMs: 25 });
    assert.equal(file.machine, "runner");
    assert.equal(file.cached, true);
    assert.equal(await file.blob.text(), "cached copy");
    assert.equal(signals.get("slow")?.aborted, true);
  }
});

test("file lookup falls back when the preferred origin or an earlier backup hangs", async () => {
  const originSignals = new Map();
  const findOriginFallback = fileSearch(async (url, { signal }) => {
    const machine = new URL(url, "https://hub.example").searchParams.get("machine") || "";
    if (machine === "slow-origin") return abortablePending(originSignals, machine, signal);
    return new Response("live backup", { headers: { "X-File-Kind": "text" } });
  });
  const live = await findOriginFallback("/notes.md", ["slow-origin", ""], {
    preferFirst: true, cacheReader: true, fallbackBudgetMs: 25,
  });
  assert.equal(live.machine, "");
  assert.equal(live.cached, false);
  assert.equal(await live.blob.text(), "live backup");
  assert.equal(originSignals.get("slow-origin")?.aborted, true);

  const onlineSignals = new Map();
  const findOfflineFallback = fileSearch(async (url, { signal }) => {
    const machine = new URL(url, "https://hub.example").searchParams.get("machine") || "";
    if (machine === "slow-online") return abortablePending(onlineSignals, machine, signal);
    if (machine === "offline-node") {
      return new Response("offline cache", { headers: { "X-File-Kind": "text", "X-File-Cached": "1" } });
    }
    return new Response(null, { status: 404 });
  }, [
    { id: "slow-online", online: true },
    { id: "offline-node", online: false },
  ]);
  const offline = await findOfflineFallback("/notes.md", ["slow-online", ""], {
    cacheReader: true, searchOffline: true, fallbackBudgetMs: 25,
  });
  assert.equal(offline.machine, "offline-node");
  assert.equal(offline.cached, true);
  assert.equal(await offline.blob.text(), "offline cache");
  assert.equal(onlineSignals.get("slow-online")?.aborted, true);

  const parallelSignals = new Map();
  const findParallelLive = fileSearch(async (url, { signal }) => {
    const machine = new URL(url, "https://hub.example").searchParams.get("machine") || "";
    if (machine === "slow") return abortablePending(parallelSignals, machine, signal);
    return new Response("fast live", { headers: { "X-File-Kind": "text" } });
  });
  const parallelLive = await findParallelLive("/notes.md", ["slow", ""], {
    cacheReader: true, fallbackBudgetMs: 25,
  });
  assert.equal(parallelLive.machine, "");
  assert.equal(parallelLive.cached, false);
  assert.equal(await parallelLive.blob.text(), "fast live");
  assert.equal(parallelSignals.get("slow")?.aborted, true);
});

test("single-machine lookup waits past the fallback budget unless cancelled", async () => {
  const findSlow = fileSearch(async (url, { signal }) => new Promise((resolve, reject) => {
    const timer = setTimeout(() => resolve(new Response("slow ok", { headers: { "X-File-Kind": "text" } })), 40);
    signal?.addEventListener("abort", () => { clearTimeout(timer); reject(signal.reason); }, { once: true });
  }));
  const file = await findSlow("/notes.md", ["slow"], { cacheReader: true, fallbackBudgetMs: 10 });
  assert.equal(file.machine, "slow");
  assert.equal(await file.blob.text(), "slow ok");
});

test("caller cancellation aborts hanging fallback and offline file requests immediately", async () => {
  const signals = new Map();
  let backupStarted;
  const backupReady = new Promise((resolve) => { backupStarted = resolve; });
  const findFile = fileSearch(async (url, { signal }) => {
    const machine = new URL(url, "https://hub.example").searchParams.get("machine") || "";
    if (machine === "runner") {
      return new Response("cached copy", { headers: { "X-File-Kind": "text", "X-File-Cached": "1" } });
    }
    backupStarted();
    return abortablePending(signals, machine, signal);
  });
  const ctl = new AbortController();
  const reason = new Error("preview closed");
  const lookup = findFile("/notes.md", ["runner", "slow"], {
    preferFirst: true, cacheReader: true, fallbackBudgetMs: 5000, signal: ctl.signal,
  });
  await backupReady;
  ctl.abort(reason);
  await assert.rejects(lookup, (err) => err === reason);
  assert.equal(signals.get("slow")?.aborted, true);

  const offSignals = new Map();
  let offlineStarted;
  const offlineReady = new Promise((resolve) => { offlineStarted = resolve; });
  const findOffline = fileSearch(async (url, { signal }) => {
    const machine = new URL(url, "https://hub.example").searchParams.get("machine") || "";
    if (machine === "offline-node") {
      offlineStarted();
      return abortablePending(offSignals, machine, signal);
    }
    return new Response(null, { status: 404 });
  }, [{ id: "offline-node", online: false }]);
  const offCtl = new AbortController();
  const offReason = new Error("wide reader left");
  const offLookup = findOffline("/notes.md", [""], {
    cacheReader: true, searchOffline: true, fallbackBudgetMs: 5000, signal: offCtl.signal,
  });
  await offlineReady;
  offCtl.abort(offReason);
  await assert.rejects(offLookup, (err) => err === offReason);
  assert.equal(offSignals.get("offline-node")?.aborted, true);
});

test("closing or replacing the file preview aborts in-flight lookup requests", async () => {
  const signals = new Map();
  let slowStarted;
  const slowReady = new Promise((resolve) => { slowStarted = resolve; });
  const nodes = new Map();
  const node = (sel) => {
    if (!nodes.has(sel)) {
      nodes.set(sel, {
        hidden: false, textContent: "", innerHTML: "", scrollTop: 0, scrollLeft: 0,
        classList: { add() {}, remove() {}, toggle() {}, contains: () => false },
        addEventListener() {}, setAttribute() {}, removeAttribute() {}, after() {}, append() {}, remove() {},
        _draftFor: () => ({ quotes: [] }),
      });
    }
    return nodes.get(sel);
  };
  const shared = {
    $: node,
    routeReq: (url) => ({ url }),
    hubOf: () => null,
    IMG_FIXED: /$^/,
    state: { machines: [{ id: "runner", online: true }, { id: "slow", online: true }] },
    view: "collie",
    navCur: 1,
    fileHistory: new Map(),
    directOfMachine: () => false,
    machineName: String,
    fmtSize: String,
    esc: String,
    ico: () => "",
    targetNow: () => ({ machine: "" }),
    untrackOverlay() {},
    updateFeedbackVersion() {},
    fileQuotes: {
      relay: () => () => false,
      bindSelection: () => ({ clear() {}, pending: () => null }),
      version: () => "",
      versionLabel: () => "",
      fileKey: () => "",
      mark() {},
    },
    quoteSelection: { clear() {} },
    closeFeedbackMenu() {},
    clearDirectoryView() {},
    feedbackContext: () => "collie",
    loadTargetDefault() {},
    feedbackFileLink: (p) => "#/file?path=" + encodeURIComponent(p),
    readQuoteFile: async (f) => ({ text: await f.blob.text(), version: "" }),
    initQuoteFile() {},
    bindQuoteRoot() {},
    detectCodeLang: () => null,
    md: (t) => t,
    dragGrip() {},
    store: { get: (_, d) => d, set() {} },
    narrow: () => false,
    roomFor: () => true,
    setBesideW() {},
    layerStep() {},
  };
  const fetchImpl = async (url, { signal }) => {
    const q = new URL(url, "https://hub.example").searchParams;
    const machine = q.get("machine") || "";
    const path = q.get("path") || "";
    if (path === "/second.md") {
      return new Response("second body", { headers: { "X-File-Kind": "text" } });
    }
    if (machine === "runner") {
      return new Response("cached body", { headers: { "X-File-Kind": "text", "X-File-Cached": "1" } });
    }
    if (machine === "slow") {
      slowStarted?.();
      return abortablePending(signals, path + "@" + machine, signal);
    }
    return new Response(null, { status: 404 });
  };
  const context = vm.createContext({
    AbortController, AbortSignal, URLSearchParams, URL, Blob, crypto, fetch: fetchImpl,
    setTimeout, clearTimeout, innerWidth: 1200,
    window: {}, location: { href: "https://hub.example/" },
    history: { state: {}, replaceState() {} },
    document: {
      title: "",
      body: { append() {} },
      addEventListener() {},
      querySelector: () => null,
      createElement: () => ({ className: "", hidden: false, setAttribute() {}, addEventListener() {}, append() {} }),
    },
    addEventListener() {},
    navigator: {},
    duomuHTMLSelection: { bindSwipe() {} },
    duomuApp: { register(factory) {
      const mod = factory(shared);
      Object.defineProperties(shared, Object.getOwnPropertyDescriptors(mod.next().value));
      mod.next();
    } },
  });
  for (const name of ["app-file-fetch.js", "app-file-rows.js", "app-file-preview-rendering.js", "app-file-preview-controls.js", "app-file-reader-feedback.js"]) {
    vm.runInContext(readFileSync(new URL("../../web/" + name, import.meta.url), "utf8"), context);
  }

  const opening = shared.openFile("/first.md", false, { machine: "runner", fallback: true });
  await slowReady;
  shared.closeFilePane();
  await opening;
  assert.equal(signals.get("/first.md@slow")?.aborted, true);
  assert.match(node("#fv-body").innerHTML, /读取中/);

  let wideStarted;
  const wideReady = new Promise((resolve) => { wideStarted = resolve; });
  slowStarted = wideStarted;
  shared.view = "file";
  const wideOpening = shared.openWideFile("path=%2Fwide.md&machine=runner&fallback=1");
  await wideReady;
  shared.abortWideFileLoad();
  await wideOpening;
  assert.equal(signals.get("/wide.md@slow")?.aborted, true);

  let replaceStarted;
  const replaceReady = new Promise((resolve) => { replaceStarted = resolve; });
  slowStarted = replaceStarted;
  const first = shared.openFile("/replace.md", false, { machine: "runner", fallback: true });
  await replaceReady;
  await shared.openFile("/second.md", false, { machine: "runner" });
  await first;
  assert.equal(signals.get("/replace.md@slow")?.aborted, true);
  assert.match(node("#fv-body").innerHTML, /second body/);
});

test("cancelling a direct image read after headers aborts the underlying HTTP body stream", async (t) => {
  let markSocketClosed;
  let socketClosed = new Promise((resolve) => { markSocketClosed = resolve; });
  const sockets = new Set();
  const server = http.createServer((req, res) => {
    const path = new URL(req.url, "http://127.0.0.1").searchParams.get("path");
    if (path === "/missing-bad.png") {
      res.socket.end("HTTP/1.1 404 Not Found\r\nTransfer-Encoding: chunked\r\n\r\n1\r\na\r\nZZZ\r\n");
      return;
    }
    const status = path === "/missing-abort.png" ? 404 : 200;
    res.writeHead(status, {
      "Content-Type": "image/png",
      "X-File-Kind": "image",
      "X-File-Size": path === "/done.png" ? "4" : "4096",
    });
    res.write(Buffer.from([0x89, 0x50, 0x4e, 0x47]));
    if (path === "/done.png") { res.end(); return; }
    req.on("close", () => { if (!res.writableEnded) markSocketClosed(true); });
    res.on("close", () => { if (!res.writableEnded) markSocketClosed(true); });
  });
  server.on("connection", (sock) => {
    sockets.add(sock);
    sock.on("close", () => sockets.delete(sock));
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  t.after(() => new Promise((resolve) => {
    for (const sock of sockets) sock.destroy();
    server.close(() => resolve());
  }));

  const { port } = server.address();
  const baseUrl = `http://127.0.0.1:${port}`;
  let networkSignal = null, markBlobStarted, onHeaders = null;
  let blobStarted = new Promise((resolve) => { markBlobStarted = resolve; });
  const wrappedFetch = async (url, init) => {
    if (String(url).startsWith(baseUrl)) {
      networkSignal = init?.signal || null;
      const res = await fetch(url, init);
      onHeaders?.();
      const origBlob = res.blob.bind(res);
      res.blob = () => { markBlobStarted(); return origBlob(); };
      return res;
    }
    return new Response("hub image", { headers: { "X-File-Kind": "image", "X-File-Size": "9" } });
  };
  const { findFile } = fileFetch(wrappedFetch, {
    DIRECT_TIMEOUT_MS: 5000,
    directOfMachine: (m) => (m === "direct-node" ? { url: baseUrl } : null),
    directAt: (d, q) => d.url + q,
    dropDirectMachine() {},
  });

  const waitClosed = async () => {
    let timer;
    try {
      return await Promise.race([
        socketClosed,
        new Promise((resolve) => { timer = setTimeout(() => resolve(false), 1500); }),
      ]);
    } finally { clearTimeout(timer); }
  };

  // 1. Caller aborts after headers arrive while body is still streaming.
  const ctl = new AbortController();
  const reason = new Error("lightbox closed");
  const lookup = findFile("/photo.png", ["direct-node"], { preferFirst: true, signal: ctl.signal });
  await blobStarted;
  assert.equal(networkSignal?.aborted, false);
  ctl.abort(reason);
  await assert.rejects(lookup, (err) => err === reason);
  assert.equal(networkSignal?.aborted, true);
  assert.equal(await waitClosed(), true);

  // 2. Another source wins after fallback budget while direct body is streaming.
  socketClosed = new Promise((resolve) => { markSocketClosed = resolve; });
  blobStarted = new Promise((resolve) => { markBlobStarted = resolve; });
  networkSignal = null;
  const winner = await findFile("/photo.png", ["direct-node", ""], { fallbackBudgetMs: 25 });
  assert.equal(winner.machine, "");
  assert.equal(networkSignal?.aborted, true);
  assert.equal(await waitClosed(), true);

  // 3. Normal direct completion finishes body and detaches the caller abort listener.
  blobStarted = new Promise((resolve) => { markBlobStarted = resolve; });
  networkSignal = null;
  const doneCtl = new AbortController();
  const done = await findFile("/done.png", ["direct-node"], { preferFirst: true, signal: doneCtl.signal });
  assert.equal(done.machine, "direct-node");
  assert.equal(done.blob.size, 4);
  doneCtl.abort();
  assert.equal(networkSignal?.aborted, false);

  // 4. Aborting right after 404 headers arrive discards body cleanly without unhandled rejection.
  socketClosed = new Promise((resolve) => { markSocketClosed = resolve; });
  networkSignal = null;
  const ctl404 = new AbortController(), reason404 = new Error("closed on 404");
  onHeaders = () => { onHeaders = null; ctl404.abort(reason404); };
  await assert.rejects(
    findFile("/missing-abort.png", ["direct-node"], { preferFirst: true, signal: ctl404.signal }),
    (err) => err === reason404,
  );
  assert.equal(networkSignal?.aborted, true);
  assert.equal(await waitClosed(), true);

  // 5. A corrupted 404 body stream still falls back to hub without unhandled rejection.
  const fallback = await findFile("/missing-bad.png", ["direct-node", ""], { preferFirst: true });
  assert.equal(fallback.machine, "");
  assert.equal(await fallback.blob.text(), "hub image");
});
