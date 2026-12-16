import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

function createStorage(entries = {}) {
  const backing = { ...entries };
  Object.defineProperty(backing, "getItem", {
    value(k) { return Object.prototype.hasOwnProperty.call(backing, k) ? backing[k] : null; },
  });
  Object.defineProperty(backing, "setItem", {
    value(k, v) { backing[k] = String(v); },
  });
  Object.defineProperty(backing, "removeItem", {
    value(k) { delete backing[k]; },
  });
  return backing;
}

test("app-core migrates legacy collie.* localStorage & sessionStorage keys idempotently without overwriting duomu.*", () => {
  const coreSrc = readFileSync(new URL("../../web/app-core.js", import.meta.url), "utf8");
  const localStorage = createStorage({
    "collie.theme": JSON.stringify("dark"),
    "collie.skin": JSON.stringify("paper"),
    "collie.lang": JSON.stringify("en"),
    "duomu.lang": JSON.stringify("zh"),
    "unrelated.key": "keep-me",
  });
  const sessionStorage = createStorage({
    "collie.optComposeDrafts.v1": JSON.stringify({ e1: "saved draft" }),
    "other.sess": "ok",
  });

  const runInit = () => {
    const registered = [];
    const sandbox = {
      duomuApp: { register(fn) { registered.push(fn); } },
      duomuIcons: {},
      window: { duomuMarkdown: {} },
      document: { querySelector: () => null, querySelectorAll: () => [], addEventListener() {} },
      localStorage,
      sessionStorage,
      navigator: { maxTouchPoints: 0 },
      matchMedia: () => ({ matches: false, addEventListener() {} }),
      addEventListener() {},
      setTimeout() {},
      clearTimeout() {},
    };
    sandbox.globalThis = sandbox;
    vm.runInNewContext(coreSrc, sandbox);
    const g = registered[0]({});
    const exp = g.next().value;
    g.next();
    return exp;
  };

  const exp = runInit();
  // Legacy keys migrated to duomu.* and removed.
  assert.equal(localStorage.getItem("duomu.theme"), JSON.stringify("dark"));
  assert.equal(localStorage.getItem("duomu.skin"), JSON.stringify("paper"));
  assert.equal(localStorage.getItem("collie.theme"), null);
  assert.equal(localStorage.getItem("collie.skin"), null);
  // Existing duomu.* key preserved (never clobbered by stale collie.* key).
  assert.equal(localStorage.getItem("duomu.lang"), JSON.stringify("zh"));
  assert.equal(localStorage.getItem("collie.lang"), null);
  // Unrelated keys untouched.
  assert.equal(localStorage.getItem("unrelated.key"), "keep-me");
  // sessionStorage migrated too.
  assert.equal(sessionStorage.getItem("duomu.optComposeDrafts.v1"), JSON.stringify({ e1: "saved draft" }));
  assert.equal(sessionStorage.getItem("collie.optComposeDrafts.v1"), null);
  assert.equal(sessionStorage.getItem("other.sess"), "ok");
  // Store helper reads migrated values.
  assert.equal(exp.store.get("theme"), "dark");

  // Re-running is idempotent.
  runInit();
  assert.equal(localStorage.getItem("duomu.theme"), JSON.stringify("dark"));
  assert.equal(localStorage.getItem("duomu.lang"), JSON.stringify("zh"));
});

test("service worker uses duomu-shell- prefix and cleans up legacy collie-shell-* caches on activate", async () => {
  const swSrc = readFileSync(new URL("../../web/sw.js", import.meta.url), "utf8").replace("__BUILD__", "new123");
  const listeners = new Map();
  const deleted = [];
  const existing = ["duomu-shell-new123", "duomu-shell-old999", "collie-shell-v1", "collie-shell-abc", "unrelated-cache"];
  let waitPromise = null;
  const selfObj = {
    location: { href: "https://hub.example/sw.js?v=new123", origin: "https://hub.example" },
    addEventListener(name, fn) { listeners.set(name, fn); },
    skipWaiting: async () => {},
    clients: { claim: async () => {}, matchAll: async () => [] },
    registration: { showNotification: async () => {} },
  };
  const cachesObj = {
    keys: async () => [...existing],
    delete: async (k) => { deleted.push(k); return true; },
    open: async () => ({ addAll: async () => {}, put: async () => {}, match: async () => null }),
    match: async () => null,
  };
  vm.runInNewContext(swSrc, {
    self: selfObj,
    caches: cachesObj,
    URL,
    importScripts() {},
    fetch: async () => ({ ok: true, clone: () => ({}) }),
  });

  const activate = listeners.get("activate");
  assert.equal(typeof activate, "function");
  activate({ waitUntil(p) { waitPromise = p; } });
  await waitPromise;

  assert.deepEqual(deleted.sort(), ["collie-shell-abc", "collie-shell-v1", "duomu-shell-old999"]);
});

test("app-file-feedback-message-actions matches both .duomu and legacy .collie image/upload paths", () => {
  const src = readFileSync(new URL("../../web/app-file-feedback-message-actions.js", import.meta.url), "utf8");
  const registered = [];
  const sandbox = {
    duomuApp: { register(fn) { registered.push(fn); } },
    window: {},
    document: { body: {}, querySelector: () => null, querySelectorAll: () => [], addEventListener() {} },
    MutationObserver: class { observe() {} },
    URL: { createObjectURL: () => "blob:x", revokeObjectURL() {} },
    addEventListener() {},
    setInterval() {},
    clearInterval() {},
    setTimeout() {},
    clearTimeout() {},
  };
  sandbox.globalThis = sandbox;
  vm.runInNewContext(src, sandbox);
  const shared = {
    $: () => null,
    esc: (s) => String(s),
  };
  const g = registered[0](shared);
  const exp = g.next().value;
  g.next();

  assert.equal(exp.IMG_FIXED.test("/home/u/.duomu/uploads/20261216/a.png"), true);
  assert.equal(exp.IMG_FIXED.test("/home/u/.duomu/images/0123456789abcdef0123.png"), true);
  assert.equal(exp.IMG_FIXED.test("/home/u/.collie/uploads/20261216/a.png"), true);
  assert.equal(exp.IMG_FIXED.test("/home/u/.collie/images/0123456789abcdef0123.png"), true);
  assert.equal(exp.IMG_FIXED.test("/home/u/project/a.png"), false);

  const duomuHtml = exp.withImages("[image:~/.duomu/images/0123456789abcdef0123.png]");
  assert.match(duomuHtml, /data-img="~\/\.duomu\/images\/0123456789abcdef0123\.png"/);
  const collieHtml = exp.withImages("[image:~/.collie/images/0123456789abcdef0123.png]");
  assert.match(collieHtml, /data-img="~\/\.collie\/images\/0123456789abcdef0123\.png"/);
  const devHomeHtml = exp.withImages("[image:~/work/.collie-dev/images/0123456789abcdef0123.png]");
  assert.match(devHomeHtml, /data-img="~\/work\/\.collie-dev\/images\/0123456789abcdef0123\.png"/);
  const absHomeHtml = exp.withImages("[image:/tmp/custom-home/images/0123456789abcdef0123.jpg]");
  assert.match(absHomeHtml, /data-img="\/tmp\/custom-home\/images\/0123456789abcdef0123\.jpg"/);
  assert.equal(exp.withImages("[image:review.png]"), "[image:review.png]");
});
