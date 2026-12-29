// Unit tests for web/mobile-platform.js (iOS / iPadOS / Android detection,
// desktop non-interference, and query/storage/runtime test overrides).
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

function loadPlatform({ ua = "", platform = "", maxTouchPoints = 0, uadPlatform = "", search = "", stored = null } = {}) {
  const store = new Map();
  if (stored !== null) store.set("duomu.mobilePlatform", stored);
  const root = { dataset: {} };
  const ctx = vm.createContext({
    window: {},
    document: { documentElement: root },
    location: { search },
    navigator: {
      userAgent: ua,
      platform,
      maxTouchPoints,
      userAgentData: uadPlatform ? { platform: uadPlatform } : undefined,
    },
    localStorage: {
      getItem: (k) => (store.has(k) ? store.get(k) : null),
      setItem: (k, v) => store.set(k, String(v)),
      removeItem: (k) => store.delete(k),
    },
    URLSearchParams,
  });
  vm.runInNewContext(readFileSync(new URL("../../web/mobile-platform.js", import.meta.url), "utf8"), ctx);
  return { api: ctx.window.duomuMobilePlatform, root, store };
}

test("detects iPhone, iPadOS desktop-UA Safari, and Android accurately", () => {
  const iphone = loadPlatform({
    ua: "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1",
  });
  assert.equal(iphone.root.dataset.mobilePlatform, "ios");

  const ipados = loadPlatform({
    ua: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Safari/605.1.15",
    maxTouchPoints: 5,
  });
  assert.equal(ipados.root.dataset.mobilePlatform, "ios");

  const android = loadPlatform({
    ua: "Mozilla/5.0 (Linux; Android 15; Pixel 9) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Mobile Safari/537.36",
  });
  assert.equal(android.root.dataset.mobilePlatform, "android");
});

test("leaves desktop browsers unset unless explicitly overridden", () => {
  const macDesktop = loadPlatform({
    ua: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36",
    maxTouchPoints: 0,
  });
  assert.equal(macDesktop.root.dataset.mobilePlatform, undefined);

  const queryOverride = loadPlatform({
    ua: "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36",
    search: "?mobile_platform=ios",
  });
  assert.equal(queryOverride.root.dataset.mobilePlatform, "ios");

  queryOverride.api.set("android");
  assert.equal(queryOverride.root.dataset.mobilePlatform, "android");
  assert.equal(queryOverride.store.get("duomu.mobilePlatform"), '"android"');

  queryOverride.api.set("auto");
  // Query param still wins when set("auto") re-resolves on same location.search
  assert.equal(queryOverride.root.dataset.mobilePlatform, "ios");
});

test("mobile-tabbar-platform.css scopes rules strictly inside <600px width breakpoint (no short-landscape bypass for >=600px foldables) and covers 5-tab #mob-tabbar", () => {
  const css = readFileSync(new URL("../../web/mobile-tabbar-platform.css", import.meta.url), "utf8");
  assert.doesNotMatch(css, /max-width:\s*760px/, "must not apply platform tab override to 720-760px unfolded foldable");
  assert.doesNotMatch(css, /max-height:\s*500px/, "must not bypass <600px width cap on short-landscape >=600px foldables");
  assert.match(css, /@media\s*\(max-width:\s*599\.98px\)/);
  assert.match(css, /:root\[data-mobile-platform="ios"\]\s+#wb-tabs\.wb-tabs/);
  assert.match(css, /backdrop-filter:\s*blur\(/);
  assert.match(css, /:root:not\(\[data-mobile-platform="ios"\]\)\s+#wb-tabs\.wb-tabs/);
  assert.match(css, /body\.mob-5tab\.show-main\s+#mob-tabbar\.mob-tabbar/);
});
