// Mobile platform detection & override (iOS / Android) for native-feel bottom tab bars.
// Sets <html data-mobile-platform="ios"|"android"> on mobile platforms or explicit
// test/preview overrides, leaving desktop & unfolded foldable layouts untouched.
(() => {
  "use strict";
  const STORAGE_KEY = "duomu.mobilePlatform";
  const VALID = new Set(["ios", "android"]);

  function normalize(value) {
    const v = String(value || "").trim().toLowerCase();
    return VALID.has(v) ? v : "";
  }

  function detectFromEnv(nav = typeof navigator !== "undefined" ? navigator : null) {
    if (!nav) return "";
    const ua = String(nav.userAgent || "");
    const platform = String(nav.platform || "");
    const uadPlatform = String(nav.userAgentData?.platform || "");
    if (/iPhone|iPad|iPod/i.test(ua) || /iPhone|iPad|iPod/i.test(platform)) return "ios";
    if (/Macintosh/i.test(ua) && Number(nav.maxTouchPoints || 0) > 1) return "ios";
    if (/Android/i.test(ua) || /^Android$/i.test(uadPlatform)) return "android";
    return "";
  }

  function readQueryOverride(search = typeof location !== "undefined" ? location.search : "") {
    if (!search) return "";
    try {
      const params = new URLSearchParams(search);
      return normalize(params.get("mobile_platform") || params.get("platform"));
    } catch {
      return "";
    }
  }

  function readStorageOverride(storage = typeof localStorage !== "undefined" ? localStorage : null) {
    if (!storage) return "";
    try {
      const raw = storage.getItem(STORAGE_KEY);
      if (!raw) return "";
      try {
        return normalize(JSON.parse(raw));
      } catch {
        return normalize(raw);
      }
    } catch {
      return "";
    }
  }

  function resolve({ search, storage, navigator: nav } = {}) {
    return readQueryOverride(search) || readStorageOverride(storage) || detectFromEnv(nav);
  }

  function apply(root = typeof document !== "undefined" ? document.documentElement : null, opts = {}) {
    const resolved = opts.override !== undefined ? normalize(opts.override) : resolve(opts);
    if (root?.dataset) {
      if (resolved) root.dataset.mobilePlatform = resolved;
      else delete root.dataset.mobilePlatform;
    }
    return resolved;
  }

  function set(value, { persist = true, root } = {}) {
    const v = value === "auto" ? "" : normalize(value);
    if (persist) {
      try {
        if (v) localStorage.setItem(STORAGE_KEY, JSON.stringify(v));
        else localStorage.removeItem(STORAGE_KEY);
      } catch { /* storage blocked */ }
    }
    return apply(root, v ? { override: v } : {});
  }

  function get(root = typeof document !== "undefined" ? document.documentElement : null) {
    return normalize(root?.dataset?.mobilePlatform) || resolve();
  }

  apply();

  window.duomuMobilePlatform = {
    STORAGE_KEY,
    detectFromEnv,
    readQueryOverride,
    readStorageOverride,
    resolve,
    apply,
    get,
    set,
  };
})();
