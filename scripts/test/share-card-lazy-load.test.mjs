import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import path from "node:path";
import vm from "node:vm";

const ROOT = path.resolve(import.meta.dirname, "../..");
const readWeb = (file) => readFileSync(path.join(ROOT, "web", file), "utf8");
const flush = () => new Promise((resolve) => setTimeout(resolve, 0));

// Slice the loader helpers out of the registered module body so they can run
// against a mocked DOM without booting the whole app.
function loadLoader() {
  const src = readWeb("app-file-feedback-message-actions.js");
  const start = src.indexOf("  let shareCardReady;");
  const end = src.indexOf("  const shareBlockSelectors = {");
  assert.ok(start > 0 && end > start);

  const created = [];
  const appended = [];
  const baseURI = "https://host/demo/index.html";
  const document = {
    baseURI,
    head: { appendChild(el) { appended.push(el); } },
    createElement(tag) {
      const el = { tag, rel: "", remove() { el.removed = true; } };
      created.push(el);
      return el;
    },
  };
  const toasts = [];
  let applyDOMCalls = 0;
  const ctx = {
    console,
    Promise,
    Error,
    URL,
    setTimeout,
    document,
    shareCardBridge: {},
    shared: { toast: (msg, kind) => toasts.push([msg, kind]) },
    DuomuI18n: { t: (key, vars, fallback) => fallback, applyDOM: () => { applyDOMCalls += 1; } },
  };
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  const slice = src.slice(start, end) + "\n({ ensure: ensureShareCardLoaded, failed: shareCardLoadFailed });";
  const api = vm.runInContext(slice, ctx);
  return { api, created, appended, toasts, ctx, applyDOM: () => applyDOMCalls };
}

test("lazy loader injects css then dictionaries then script, dedupes callers, and inits once", async () => {
  const { api, created, appended, ctx, applyDOM } = loadLoader();

  const first = api.ensure();
  const second = api.ensure();
  assert.equal(first, second, "concurrent callers share one loading promise");

  // Elements are created lazily and in dependency order. Relative names
  // resolve against the document base so sub-path hosting works.
  assert.equal(created.length, 1);
  assert.equal(created[0].tag, "link");
  assert.equal(created[0].rel, "stylesheet");
  assert.equal(created[0].href, "https://host/demo/share-card.css");
  created[0].onload();
  await flush();

  assert.equal(created[1].tag, "script");
  assert.equal(created[1].src, "https://host/demo/i18n-share-card.js");
  created[1].onload();
  await flush();

  let initCalls = 0;
  ctx.duomuShareCard = { init: () => { initCalls += 1; } };
  assert.equal(created[2].tag, "script");
  assert.equal(created[2].src, "https://host/demo/share-card.js");
  created[2].onload();

  const resolved = await first;
  await second;
  assert.equal(resolved, ctx.duomuShareCard);
  assert.equal(initCalls, 1, "bridge init runs once after the script lands");
  assert.equal(applyDOM(), 1, "the lazy dictionary triggers a DOM re-translation");
  assert.equal(created.length, 3);
  assert.deepEqual(appended.map((el) => el.tag), ["link", "script", "script"]);
});

test("a failed load resets the cached promise so the next click retries", async () => {
  const { api, created, ctx } = loadLoader();

  const failing = api.ensure();
  created[0].onerror();
  await assert.rejects(() => failing, /failed to load/);
  assert.equal(created[0].removed, true, "failed element is removed from the head");
  const afterFailure = created.length;

  // Retry rebuilds the whole asset chain and can then succeed.
  const retry = api.ensure();
  assert.equal(created.length, afterFailure + 1);
  assert.equal(created.at(-1).href, "https://host/demo/share-card.css");
  created.at(-1).onload();
  await flush();
  created.at(-1).onload();
  await flush();
  ctx.duomuShareCard = { init() {} };
  created.at(-1).onload();
  assert.equal(await retry, ctx.duomuShareCard);
});

test("an already present share-card api resolves without injecting anything", async () => {
  const { api, created, ctx } = loadLoader();
  const fake = { init() {} };
  ctx.duomuShareCard = fake;
  const got = await api.ensure();
  assert.equal(got, fake);
  assert.equal(created.length, 0);
});

test("load failure toast uses the bilingual fallback copy", () => {
  const { api, toasts } = loadLoader();
  api.failed();
  assert.equal(toasts.length, 1);
  assert.equal(toasts[0][0], "分享组件加载失败，请重试");
  assert.equal(toasts[0][1], "attn");
});
