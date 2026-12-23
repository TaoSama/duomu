import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import vm from "node:vm";

function loadAuthBootHarness() {
  const ops = [];
  const makeNode = (id, cls = []) => {
    const classes = new Set(cls);
    const attrs = new Map();
    let hidden = true;
    let textContent = "";
    return {
      id,
      get hidden() { return hidden; },
      set hidden(v) {
        hidden = Boolean(v);
        ops.push(`${id}.hidden=${hidden}`);
      },
      get textContent() { return textContent; },
      set textContent(v) {
        textContent = String(v);
        ops.push(`${id}.text=${textContent}`);
      },
      dataset: {},
      classList: {
        add(c) { classes.add(c); },
        remove(c) { classes.delete(c); },
        contains(c) { return classes.has(c); },
      },
      setAttribute(k, v) {
        attrs.set(k, String(v));
        ops.push(`${id}.setAttr(${k}=${v})`);
      },
      removeAttribute(k) {
        attrs.delete(k);
        ops.push(`${id}.rmAttr(${k})`);
      },
      getAttribute(k) { return attrs.get(k) ?? null; },
      addEventListener() {},
    };
  };

  const nodes = {
    "boot-screen": makeNode("boot-screen"),
    "boot-title": makeNode("boot-title", ["boot-title", "visually-hidden"]),
    "boot-detail": makeNode("boot-detail"),
    "boot-actions": makeNode("boot-actions"),
    "boot-retry": makeNode("boot-retry"),
  };

  let exportsObj;
  const authSrc = readFileSync(new URL("../../web/app-auth-state.js", import.meta.url), "utf8");
  const authCtx = vm.createContext({
    document: {
      getElementById: (id) => nodes[id] || null,
      addEventListener() {},
      hidden: false,
    },
    navigator: { userAgent: "Chrome" },
    addEventListener() {},
    location: { hash: "" },
    duomuChatUnread: { create: () => ({}) },
    duomuApp: {
      register(fn) {
        const g = fn({
          $: () => ({ addEventListener() {}, hidden: true, value: "", textContent: "", focus() {} }),
          $$: () => [],
          remote: new Map(),
          store: { get: () => null, set() {}, del() {} },
          hubs: [],
        });
        exportsObj = g.next().value;
        g.next();
      },
    },
    globalThis: {
      DuomuI18n: {
        t: (k) => ({
          "boot.loading": "Connecting to Duomu…",
          "boot.retryingTitle": "Unable to connect",
          "boot.retryingDetail": "Retrying automatically.",
          "boot.offlineTitle": "You're offline",
          "boot.offlineDetail": "Will reconnect automatically.",
          "boot.failedTitle": "Unable to connect",
          "boot.failedDetail": "Check your connection.",
        })[k],
      },
    },
  });
  vm.runInContext(authSrc, authCtx);
  return { exportsObj, nodes, ops };
}

test("boot screen markup and CSS render inline Duomu paw logo without spinner", () => {
  const html = readFileSync(new URL("../../web/index.html", import.meta.url), "utf8");
  const css = readFileSync(new URL("../../web/app.css", import.meta.url), "utf8");
  const bootSection = html.match(/<section id="boot-screen"[\s\S]*?<\/section>/)?.[0] || "";
  assert.ok(bootSection.includes('id="boot-logo"'), "#boot-screen includes #boot-logo");
  assert.ok(bootSection.includes('class="boot-logo-coral"'), "#boot-logo uses Duomu coral paw toe mark");
  assert.equal((bootSection.match(/<path\b/g) || []).length, 5, "#boot-logo inlines all 5 Duomu paw paths");
  assert.ok(!bootSection.includes("boot-spinner") && !bootSection.includes('class="spinner"'), "#boot-screen removes the old spinner");
  assert.match(css, /\.boot-logo\s+svg\s*\{[^}]*stroke:\s*none;/, "inline paw SVG disables global icon stroke");
  assert.match(
    css,
    /@media\s*\(prefers-reduced-motion:\s*no-preference\)\s*\{[^}]*\.boot-screen\[data-state="loading"\]\s+\.boot-logo,\s*\.boot-screen\[data-state="retrying"\]\s+\.boot-logo/,
    "logo breathe animation runs only for active loading/retrying under no-preference",
  );
});

test("renderBootScreen sets aria-busy only in loading, clears it before recovery announcements and before hiding", () => {
  const { exportsObj, nodes, ops } = loadAuthBootHarness();

  // 1. Initial silent loading sets aria-busy="true" and hides visible title behind logo.
  ops.length = 0;
  exportsObj.setBootScreen("loading");
  assert.equal(nodes["boot-screen"].hidden, false);
  assert.equal(nodes["boot-screen"].dataset.state, "loading");
  assert.equal(nodes["boot-screen"].getAttribute("aria-busy"), "true");
  assert.equal(nodes["boot-title"].classList.contains("visually-hidden"), true, "loading keeps sr-only status");
  assert.equal(nodes["boot-title"].textContent, "Connecting to Duomu…");
  assert.equal(nodes["boot-detail"].hidden, true);
  assert.equal(nodes["boot-actions"].hidden, true);

  // 2. Transitioning loading -> retrying clears aria-busy BEFORE mutating announced text.
  ops.length = 0;
  exportsObj.setBootScreen("retrying");
  assert.equal(nodes["boot-screen"].dataset.state, "retrying");
  assert.equal(nodes["boot-screen"].getAttribute("aria-busy"), null, "retrying clears aria-busy so AT announces recovery status");
  assert.equal(nodes["boot-title"].classList.contains("visually-hidden"), false, "retrying reveals recovery heading");
  assert.equal(nodes["boot-detail"].hidden, false);
  assert.equal(nodes["boot-actions"].hidden, false);
  const retryClearIdx = ops.indexOf("boot-screen.rmAttr(aria-busy)");
  const retryTitleIdx = ops.findIndex((entry) => entry.startsWith("boot-title.text="));
  assert.ok(retryClearIdx !== -1 && retryTitleIdx !== -1 && retryClearIdx < retryTitleIdx, "retrying removes aria-busy before updating title text");

  // 3. Offline and failed states also clear aria-busy before updating announced copy.
  for (const state of ["offline", "failed"]) {
    exportsObj.setBootScreen("loading");
    assert.equal(nodes["boot-screen"].getAttribute("aria-busy"), "true");
    ops.length = 0;
    exportsObj.setBootScreen(state);
    assert.equal(nodes["boot-screen"].dataset.state, state);
    assert.equal(nodes["boot-screen"].getAttribute("aria-busy"), null, `${state} clears aria-busy`);
    assert.equal(nodes["boot-title"].classList.contains("visually-hidden"), false);
    assert.equal(nodes["boot-actions"].hidden, false);
    const clearIdx = ops.indexOf("boot-screen.rmAttr(aria-busy)");
    const titleIdx = ops.findIndex((entry) => entry.startsWith("boot-title.text="));
    assert.ok(clearIdx !== -1 && titleIdx !== -1 && clearIdx < titleIdx, `${state} removes aria-busy before updating title text`);
  }

  // 4. Settling to hidden clears aria-busy BEFORE setting screen.hidden = true.
  exportsObj.setBootScreen("loading");
  ops.length = 0;
  exportsObj.setBootScreen("hidden");
  assert.equal(nodes["boot-screen"].hidden, true);
  assert.equal(nodes["boot-screen"].dataset.state, undefined);
  assert.equal(nodes["boot-screen"].getAttribute("aria-busy"), null);
  const hideClearIdx = ops.indexOf("boot-screen.rmAttr(aria-busy)");
  const hideIdx = ops.indexOf("boot-screen.hidden=true");
  assert.ok(hideClearIdx !== -1 && hideIdx !== -1 && hideClearIdx < hideIdx, "hidden clears aria-busy before hiding container");
});
