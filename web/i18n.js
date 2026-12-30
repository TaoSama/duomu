/* Duomu — Lightweight zero-dependency bilingual i18n (zh / en, auto system detection).
   Loaded before all app modules; dictionaries register via DuomuI18n.add(pairs). */
(() => {
  "use strict";

  const STORAGE_KEY = "duomu.lang";
  const LEGACY_STORAGE_KEY = "collie.lang";
  const VALID_PREFS = new Set(["auto", "zh", "en"]);
  const ZH_LOCALE_RE = /^zh(?:[-_]|$)/i;

  function normalizePref(v) {
    const s = String(v ?? "").trim().toLowerCase();
    if (s === "zh-cn" || s === "zh-hans") return "zh";
    if (s === "en-us" || s === "en-gb") return "en";
    return VALID_PREFS.has(s) ? s : "auto";
  }

  function isZhLocale(value) {
    return ZH_LOCALE_RE.test(String(value ?? "").trim());
  }

  // Resolve the system language for "auto" mode.
  // - Explicit argument: deterministic contract for tests / callers.
  // - No argument: combine navigator.language, navigator.languages and Intl locale;
  //   any Chinese signal wins so Chinese devices with English-first lists stay Chinese.
  function detectSystemLang(navLang) {
    if (navLang !== undefined) {
      if (Array.isArray(navLang)) return navLang.some(isZhLocale) ? "zh" : "en";
      return isZhLocale(navLang) ? "zh" : "en";
    }
    const signals = [];
    try {
      if (typeof navigator !== "undefined") {
        if (navigator.language) signals.push(navigator.language);
        if (Array.isArray(navigator.languages)) signals.push(...navigator.languages);
      }
    } catch {}
    try {
      if (typeof Intl !== "undefined" && Intl && typeof Intl.DateTimeFormat === "function") {
        const intlLocale = Intl.DateTimeFormat().resolvedOptions().locale;
        if (intlLocale) signals.push(intlLocale);
      }
    } catch {}
    return signals.some(isZhLocale) ? "zh" : "en";
  }

  function readPref() {
    try {
      let raw = localStorage.getItem(STORAGE_KEY);
      if (raw == null || raw === "") {
        const legacy = localStorage.getItem(LEGACY_STORAGE_KEY);
        if (legacy != null && legacy !== "") {
          raw = legacy;
          try {
            localStorage.setItem(STORAGE_KEY, legacy);
            localStorage.removeItem(LEGACY_STORAGE_KEY);
          } catch {}
        }
      }
      if (raw == null || raw === "") return "auto";
      try {
        return normalizePref(JSON.parse(raw));
      } catch {
        return normalizePref(raw);
      }
    } catch {
      return "auto";
    }
  }

  function writePref(pref) {
    try {
      localStorage.setItem(STORAGE_KEY, JSON.stringify(normalizePref(pref)));
    } catch {}
  }

  function resolveLang(pref = readPref(), navLang) {
    const p = normalizePref(pref);
    if (p === "zh" || p === "en") return p;
    return detectSystemLang(navLang);
  }

  function htmlLang(lang) {
    return lang === "en" ? "en" : "zh-CN";
  }

  function localeFor(lang) {
    return lang === "en" ? "en-US" : "zh-CN";
  }

  function interpolate(tpl, vars) {
    if (!vars || typeof tpl !== "string") return String(tpl ?? "");
    return tpl.replace(/\{([a-zA-Z0-9_]+)\}/g, (m, k) => (
      Object.prototype.hasOwnProperty.call(vars, k) && vars[k] !== undefined && vars[k] !== null
        ? String(vars[k])
        : m
    ));
  }

  const D = { zh: Object.create(null), en: Object.create(null) };
  // Bumped whenever a dictionary adds entries, so renderers caching
  // language-dependent output (e.g. Markdown) can invalidate stale HTML built
  // before a lazy dictionary arrived.
  let dictVersion = 0;

  function add(pairs) {
    if (!pairs || typeof pairs !== "object") return;
    let added = false;
    for (const [key, pair] of Object.entries(pairs)) {
      if (!Array.isArray(pair) || pair.length !== 2) continue;
      D.zh[key] = pair[0];
      D.en[key] = pair[1];
      added = true;
    }
    if (added) dictVersion++;
  }

  let curPref = readPref();
  let curLang = resolveLang(curPref);
  const listeners = new Set();

  function t(key, vars, fallback) {
    const dict = D[curLang] || D.zh;
    let raw = dict[key];
    if (raw === undefined) raw = D.zh[key];
    if (raw === undefined) raw = fallback !== undefined ? fallback : key;
    return interpolate(raw, vars);
  }

  // tIfKnown resolves a key in one lookup pass and returns null when neither
  // the active nor fallback dictionary has it, so callers can preserve existing
  // content instead of falling back to the raw key name.
  function tIfKnown(key, vars) {
    const dict = D[curLang] || D.zh;
    let raw = dict[key];
    if (raw === undefined) raw = D.zh[key];
    return raw === undefined ? null : interpolate(raw, vars);
  }

  // has reports whether a key is known by either the active or fallback
  // dictionary, so callers (e.g. applyDOM) can leave existing content untouched
  // instead of overwriting it with the raw key name when a lazy dictionary has
  // not loaded yet.
  function has(key) {
    return tIfKnown(key) !== null;
  }

  function tx(key, zh, vars) {
    return t(key, vars, zh);
  }

  function setLeadingText(el, text) {
    if (!el) return;
    const first = el.firstChild;
    if (first && first.nodeType === 3) {
      const want = text + " ";
      if (first.nodeValue !== want) first.nodeValue = want;
    } else if (typeof document !== "undefined" && document.createTextNode) {
      el.insertBefore(document.createTextNode(text + " "), first || null);
    }
  }

  function syncHtmlAttrs() {
    if (typeof document === "undefined" || !document.documentElement) return;
    document.documentElement.lang = htmlLang(curLang);
    document.documentElement.dataset.lang = curLang;
    document.documentElement.dataset.langPref = curPref;
  }

  function syncLoginLang(doc) {
    doc.querySelectorAll?.(".login-lang [data-lang-opt]").forEach((btn) => {
      const active = btn.dataset.langOpt === curLang;
      btn.classList.toggle("on", active);
      btn.setAttribute("aria-checked", String(active));
      btn.tabIndex = active ? 0 : -1;
    });
  }

  function applyDOM(root) {
    const doc = root || (typeof document !== "undefined" ? document : null);
    if (!doc || typeof doc.querySelectorAll !== "function") return;
    // Translate only when the key exists; a missing key (lazy dictionary not
    // loaded yet) leaves the element's existing content/attribute untouched
    // instead of exposing the raw key string.
    const tr = (key) => (key ? tIfKnown(key) : null);
    syncHtmlAttrs();
    doc.querySelectorAll("[data-i18n]").forEach((el) => {
      const k = el.getAttribute("data-i18n");
      const v = k ? tr(k) : null;
      if (v !== null) el.textContent = v;
    });
    doc.querySelectorAll("[data-i18n-html]").forEach((el) => {
      const k = el.getAttribute("data-i18n-html");
      const v = k ? tr(k) : null;
      if (v !== null) el.innerHTML = v;
    });
    doc.querySelectorAll("[data-i18n-placeholder]").forEach((el) => {
      const k = el.getAttribute("data-i18n-placeholder");
      const v = k ? tr(k) : null;
      if (v !== null) el.setAttribute("placeholder", v);
    });
    doc.querySelectorAll("[data-i18n-title]").forEach((el) => {
      const k = el.getAttribute("data-i18n-title");
      const v = k ? tr(k) : null;
      if (v !== null) el.title = v;
    });
    doc.querySelectorAll("[data-i18n-tip]").forEach((el) => {
      const k = el.getAttribute("data-i18n-tip");
      const v = k ? tr(k) : null;
      if (v !== null) el.dataset.tip = v;
    });
    doc.querySelectorAll("[data-i18n-aria]").forEach((el) => {
      const k = el.getAttribute("data-i18n-aria");
      const v = k ? tr(k) : null;
      if (v !== null) el.setAttribute("aria-label", v);
    });
    doc.querySelectorAll("[data-i18n-pick-title]").forEach((el) => {
      const k = el.getAttribute("data-i18n-pick-title");
      const v = k ? tr(k) : null;
      if (v !== null) el.dataset.title = v;
    });
    doc.querySelectorAll("[data-i18n-lead]").forEach((el) => {
      const k = el.getAttribute("data-i18n-lead");
      const v = k ? tr(k) : null;
      if (v !== null) setLeadingText(el, v);
    });
    const forceRestartBtn = doc.querySelector?.('#duomu-menu [data-act="router-restart"]');
    if (forceRestartBtn) (forceRestartBtn.querySelector?.("[data-menu-label]") || forceRestartBtn).textContent = t("collie.menuForceRestart");
    const demoBadge = doc.querySelector?.(".demo-badge");
    if (demoBadge) demoBadge.textContent = t("demo.badge", null, "演示 · 数据是虚构的 · 返回主页");
    syncLoginLang(doc);
    if (typeof document !== "undefined" && doc === document && typeof document.title === "string") {
      if (typeof window !== "undefined" && window.__duomuDemo) document.title = t("demo.title", null, "Duomu 演示");
      else if (!document.title || document.title === "Duomu" || document.title === "Duomu 演示" || document.title === "Duomu Demo") {
        document.title = t("app.title", null, "Duomu");
      }
    }
  }

  function notifyListeners() {
    const detail = { pref: curPref, lang: curLang };
    for (const fn of listeners) {
      try { fn(detail); } catch (err) {
        try { console.error("DuomuI18n listener failed:", err); } catch {}
      }
    }
    try {
      if (typeof window !== "undefined" && typeof window.dispatchEvent === "function" && typeof CustomEvent === "function") {
        window.dispatchEvent(new CustomEvent("duomu:lang", { detail }));
      }
    } catch (err) {
      try { console.error("DuomuI18n event dispatch failed:", err); } catch {}
    }
  }

  function setLang(pref, opts = {}) {
    const { persist = true, notify = true, navLang } = opts;
    const nextPref = normalizePref(pref);
    const nextLang = resolveLang(nextPref, navLang);
    const changed = nextPref !== curPref || nextLang !== curLang;
    curPref = nextPref;
    curLang = nextLang;
    if (persist) writePref(curPref);
    applyDOM();
    if (notify && changed) notifyListeners();
    return curLang;
  }

  function onChange(fn) {
    if (typeof fn !== "function") return () => {};
    listeners.add(fn);
    return () => listeners.delete(fn);
  }

  syncHtmlAttrs();

  if (typeof window !== "undefined" && typeof window.addEventListener === "function") {
    window.addEventListener("storage", (ev) => {
      if (!ev || !ev.key || ev.key === STORAGE_KEY) {
        setLang(readPref(), { persist: false, notify: true });
      }
    });
    window.addEventListener("languagechange", () => {
      if (curPref === "auto") {
        setLang("auto", { persist: false, notify: true });
      }
    });
    window.addEventListener("DOMContentLoaded", () => {
      queueMicrotask(() => applyDOM());
    });
  }

  const pass = (v) => String(v ?? "");
  const api = {
    STORAGE_KEY,
    D,
    add,
    t,
    tx,
    has,
    tIfKnown,
    getLang: () => curLang,
    getPref: () => curPref,
    isEn: () => curLang === "en",
    dictVersion: () => dictVersion,
    locale: () => localeFor(curLang),
    htmlLang: () => htmlLang(curLang),
    detectSystemLang,
    resolveLang,
    normalizePref,
    setLang,
    applyDOM,
    onChange,
    localizeQuotaText: pass,
    localizeEventText: pass,
    localizeDraftNotice: pass,
    localizeServerText: pass,
    localizeAlertText: pass,
    registerLocalizers(fns) {
      if (!fns || typeof fns !== "object") return;
      for (const [k, fn] of Object.entries(fns)) {
        if (typeof fn === "function") api[k] = fn;
      }
    },
  };

  if (typeof window !== "undefined") window.DuomuI18n = api;
  if (typeof globalThis !== "undefined") globalThis.DuomuI18n = api;
})();
