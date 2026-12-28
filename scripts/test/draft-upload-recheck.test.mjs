import { readAppSource } from "./app-source.cjs";
import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "node:vm";

const app = readAppSource();
const start = app.indexOf("  function bindFiles(");
const end = app.indexOf("  // Until its files are up", start);
const bindFilesSource = app.slice(start, end);

function makeHarness(fetchImpl) {
  const savedCalls = [];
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
    toast() {},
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
  const draft = { machine: "", hub: null, files: [] };
  const fileBox = bindFiles(form, () => draft, () => draft.files, () => {}, (d) => savedCalls.push(d));
  return { fileBox, draft, savedCalls };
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
