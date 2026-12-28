import { readAppSource } from "./app-source.cjs";
import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "node:vm";

const app = readAppSource();
const start = app.indexOf("  function bindFiles(");
const end = app.indexOf("  // Until its files are up", start);
const bindFilesSource = app.slice(start, end);
const wfStart = app.indexOf("  const attachText =");
const wfEnd = app.indexOf("  // Bare image paths", wfStart);
const withFilesSource = app.slice(wfStart, wfEnd);

function makeHarness(fetchImpl) {
  const savedCalls = [];
  const toasts = [];
  const form = {
    append() {},
    addEventListener() {},
    classList: { add() {}, remove() {} },
  };
  const box = { hidden: true, innerHTML: "", addEventListener() {} };
  const picker = { addEventListener() {}, click() {}, value: "" };
  const attach = { addEventListener() {} };
  const ta = { addEventListener() {} };
  const shared = {
    $(sel) {
      if (sel === ".files") return box;
      if (sel === ".attach") return attach;
      if (sel === "textarea") return ta;
      return picker;
    },
    esc: (s) => String(s ?? ""),
    hubSuffix: () => "",
    hubOf: () => null,
    hubsLoaded: Promise.resolve(),
    routeReq: (u) => ({ url: u, hub: null }),
    untag: (m) => m,
    seedImage() {},
    toast(msg, kind) { toasts.push({ msg, kind }); },
  };
  let idSeq = 0;
  const ctx = vm.createContext({
    ...shared,
    shared,
    File,
    Blob,
    URLSearchParams,
    AbortController,
    URL: { createObjectURL: () => "blob:mock", revokeObjectURL() {} },
    Date,
    Promise,
    console,
    navigator: { userAgent: "Mozilla/5.0" },
    window: {},
    fetch: fetchImpl,
    document: { createElement: () => ({ addEventListener() {}, setAttribute() {}, style: {} }) },
    duomuShareStorage: { newID: () => `id-${++idSeq}` },
    shrinkImage: async (file) => file,
    fmtSize: (n) => `${n}B`,
    RETRY_SVG: "",
  });
  const bindFiles = vm.runInContext(`(${bindFilesSource.trim()})`, ctx);
  const withFiles = vm.runInContext(`(() => { ${withFilesSource}; return withFiles; })()`, ctx);
  const draft = { machine: "", hub: null, files: [] };
  const fileBox = bindFiles(form, () => draft, () => draft.files, () => {}, (d) => savedCalls.push(d));
  return { fileBox, withFiles, draft, savedCalls, toasts };
}

test("restored draft file re-uploads transparently when HEAD /api/file?uploads=1 returns 404", async () => {
  const requests = [];
  const { fileBox, draft } = makeHarness(async (url, opts) => {
    requests.push({ url, method: opts.method });
    if (opts.method === "HEAD") {
      return { ok: false, status: 404 };
    }
    if (opts.method === "POST" && url.startsWith("/api/uploads?")) {
      return { ok: true, status: 200, json: async () => ({ path: "/root/.duomu/uploads/20261229/new123-shot.png" }) };
    }
    throw new Error(`unexpected request ${opts.method} ${url}`);
  });

  const blob = new File(["pngdata"], "shot.png", { type: "image/png" });
  fileBox.restore(draft, [{
    id: "f1",
    stamp: "s1",
    file: blob,
    name: "shot.png",
    size: blob.size,
    path: "/root/.duomu/uploads/20261226/old123-shot.png",
    uploadedAt: Date.now() - 48 * 3600 * 1000,
  }], false);

  await fileBox.ready(draft.files, draft);

  assert.equal(requests.length, 2);
  assert.equal(requests[0].method, "HEAD");
  assert.match(requests[0].url, /^\/api\/file\?path=.*old123-shot\.png&uploads=1$/);
  assert.equal(requests[1].method, "POST");
  assert.match(requests[1].url, /^\/api\/uploads\?name=shot\.png$/);
  assert.equal(draft.files[0].path, "/root/.duomu/uploads/20261229/new123-shot.png");
  assert.equal(draft.files[0].err, "");
});

test("restored draft file skips re-upload when HEAD /api/file?uploads=1 returns 200", async () => {
  const requests = [];
  const { fileBox, draft } = makeHarness(async (url, opts) => {
    requests.push({ url, method: opts.method });
    if (opts.method === "HEAD") {
      return { ok: true, status: 200 };
    }
    throw new Error(`unexpected request ${opts.method} ${url}`);
  });

  const blob = new File(["pngdata"], "alive.png", { type: "image/png" });
  fileBox.restore(draft, [{
    id: "f2",
    stamp: "s2",
    file: blob,
    name: "alive.png",
    size: blob.size,
    path: "/root/.duomu/uploads/20261228/keep12-alive.png",
    uploadedAt: Date.now() - 30 * 3600 * 1000,
  }], false);

  await fileBox.ready(draft.files, draft);

  assert.equal(requests.length, 1);
  assert.equal(requests[0].method, "HEAD");
  assert.equal(draft.files[0].path, "/root/.duomu/uploads/20261228/keep12-alive.png");
});

test("freshly uploaded file skips HEAD check on immediate send", async () => {
  const requests = [];
  const { fileBox, draft } = makeHarness(async (url, opts) => {
    requests.push({ url, method: opts.method });
    if (opts.method === "POST") {
      return { ok: true, status: 200, json: async () => ({ path: "/root/.duomu/uploads/20261229/fresh1-a.png" }) };
    }
    throw new Error(`unexpected request ${opts.method} ${url}`);
  });

  const blob = new File(["pngdata"], "a.png", { type: "image/png" });
  fileBox.add([blob], draft);
  await fileBox.ready(draft.files, draft);
  // Second ready call right away must not issue HEAD.
  await fileBox.ready(draft.files, draft);

  assert.equal(requests.length, 1);
  assert.equal(requests[0].method, "POST");
  assert.equal(draft.files[0].path, "/root/.duomu/uploads/20261229/fresh1-a.png");
});

test("HEAD 503 blocks send via withFiles and allows retry recovery", async () => {
  const requests = [];
  let headStatus = 503;
  const { fileBox, withFiles, draft } = makeHarness(async (url, opts) => {
    requests.push({ url, method: opts.method });
    if (opts.method === "HEAD") {
      return { ok: headStatus >= 200 && headStatus < 300, status: headStatus, statusText: headStatus === 503 ? "Service Unavailable" : "Not Found" };
    }
    if (opts.method === "POST") {
      return { ok: true, status: 200, json: async () => ({ path: "/root/.duomu/uploads/20261229/recovered-503.png" }) };
    }
    throw new Error(`unexpected ${opts.method} ${url}`);
  });

  const blob = new File(["pngdata"], "shot.png", { type: "image/png" });
  const aged = Date.now() - 49 * 3600 * 1000;
  fileBox.restore(draft, [{
    id: "f503",
    stamp: "s503",
    file: blob,
    name: "shot.png",
    size: blob.size,
    path: "/root/.duomu/uploads/20261226/old503-shot.png",
    uploadedAt: aged,
  }], false);

  await assert.rejects(() => withFiles(fileBox, draft.files, "hello", draft), /重传|移除/);
  assert.equal(requests.length, 1);
  assert.equal(requests[0].method, "HEAD");
  assert.ok(draft.files[0].err);

  // Retry after server recovers and GC removed the old file -> HEAD 404 -> POST /fresh.
  headStatus = 404;
  const sent = await withFiles(fileBox, draft.files, "hello", draft);
  assert.match(sent, /recovered-503\.png/);
  assert.deepEqual(requests.map((r) => r.method), ["HEAD", "HEAD", "POST"]);
  assert.equal(draft.files[0].err, "");
});

test("HEAD network failure blocks send via withFiles and recovers on retry", async () => {
  const requests = [];
  let offline = true;
  const { fileBox, withFiles, draft } = makeHarness(async (url, opts) => {
    requests.push({ url, method: opts.method });
    if (opts.method === "HEAD") {
      if (offline) throw new TypeError("Failed to fetch");
      return { ok: true, status: 200 };
    }
    throw new Error(`unexpected ${opts.method} ${url}`);
  });

  const blob = new File(["pngdata"], "net.png", { type: "image/png" });
  const aged = Date.now() - 49 * 3600 * 1000;
  fileBox.restore(draft, [{
    id: "fnet",
    stamp: "snet",
    file: blob,
    name: "net.png",
    size: blob.size,
    path: "/root/.duomu/uploads/20261226/oldnet-net.png",
    uploadedAt: aged,
  }], false);

  await assert.rejects(() => withFiles(fileBox, draft.files, "hi", draft), /重传|移除/);
  assert.equal(requests.length, 1);
  assert.ok(draft.files[0].err);

  offline = false;
  const sent = await withFiles(fileBox, draft.files, "hi", draft);
  assert.match(sent, /oldnet-net\.png/);
  assert.deepEqual(requests.map((r) => r.method), ["HEAD", "HEAD"]);
  assert.equal(draft.files[0].err, "");
});

test("HEAD 200 keeps original uploadedAt so subsequent retry still re-checks aged file after GC", async () => {
  const requests = [];
  let headCount = 0;
  const { fileBox, withFiles, draft } = makeHarness(async (url, opts) => {
    requests.push({ url, method: opts.method });
    if (opts.method === "HEAD") {
      headCount++;
      // First check sees file still present (200); GC removes it before retry (404).
      return headCount === 1 ? { ok: true, status: 200 } : { ok: false, status: 404 };
    }
    if (opts.method === "POST") {
      return { ok: true, status: 200, json: async () => ({ path: "/root/.duomu/uploads/20261229/fresh-after-gc.png" }) };
    }
    throw new Error(`unexpected ${opts.method} ${url}`);
  });

  const blob = new File(["pngdata"], "aged.png", { type: "image/png" });
  const aged = Date.now() - 49 * 3600 * 1000;
  fileBox.restore(draft, [{
    id: "faged",
    stamp: "saged",
    file: blob,
    name: "aged.png",
    size: blob.size,
    path: "/root/.duomu/uploads/20261226/oldaged-aged.png",
    uploadedAt: aged,
  }], false);

  const first = await withFiles(fileBox, draft.files, "try1", draft);
  assert.match(first, /oldaged-aged\.png/);
  assert.equal(draft.files[0].uploadedAt, aged, "HEAD 200 must not overwrite actual upload timestamp");
  assert.ok(draft.files[0].verifiedAt >= aged, "HEAD 200 should record verifiedAt separately");

  // Retry after GC deleted the 49h file: must re-probe HEAD, get 404, and re-upload.
  const second = await withFiles(fileBox, draft.files, "try2", draft);
  assert.match(second, /fresh-after-gc\.png/);
  assert.deepEqual(requests.map((r) => r.method), ["HEAD", "HEAD", "POST"]);
});
