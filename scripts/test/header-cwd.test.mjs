import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "./page-vm.mjs";

const source = readFileSync(new URL("../../web/app-session-cwd.js", import.meta.url), "utf8");
const navigation = readFileSync(new URL("../../web/app-navigation.js", import.meta.url), "utf8");
const cwd = "/home/example/workspaces/a long & <literal> directory";
const subtitle = "test-computer · ~/workspaces/a long & <literal> directory";

function node(id) {
  const attrs = new Map();
  return Object.assign(new EventTarget(), {
    id, textContent: "", hidden: true, attrs,
    matches: () => false,
    setAttribute: (name, value) => attrs.set(name, value),
    removeAttribute: (name) => attrs.delete(name),
  });
}

function fixture({ routing = false } = {}) {
  const labels = [node("d-cwd"), node("x-cwd")];
  const tips = new Map(labels.map(({ id }) => [`#${id}-tip`, node(`${id}-tip`)]));
  const document = new EventTarget();
  const window = new EventTarget();
  const media = Object.assign(new EventTarget(), { matches: true });
  const classList = { contains: () => false, toggle() {} };
  document.body = { classList };
  const location = { hash: "#/x/first" };
  let now = 100;
  const shared = {
    $$: () => labels,
    $: (selector) => selector.startsWith(".main >") ? null : tips.get(selector) || { classList },
    programmaticScrollUntil: 0,
    store: { set() {} }, sharePicker: { sync() {} }, taskDelivery: { reset() {} },
    hdrStatus: {}, view: "ext", extCur: "first", current: null,
    syncFileSwipeState() {}, syncFile() {}, syncHeaderStatus() {}, inboxOpen: () => false,
    closeRouteOverlays() {}, restoreRouteOverlays() {}, skipClosedPane: () => false, inboxLark: { syncMenu() {} },
    closeExt() {}, workbenchInbox: () => false, inboxLink: () => false, hideSearchPanel() {}, closeRun() {},
    renderSide() {}, openSettings() {}, fitHeaderStatus() {}, maybeRefreshHeaderStatus() {},
    openExt(id) { shared.extCur = id; shared.renderSessionCwd("x-cwd", "/example/" + id, "/example/" + id); },
  };
  const modules = [];
  const context = {
    document, window, location,
    addEventListener: window.addEventListener.bind(window),
    history: { state: { duomuIdx: 0 } },
    duomuShare: { request: () => false },
    duomuTaskDelivery: { deliveryLink: /^#\/duomu\?delivery=/ },
    performance: { now: () => now },
    matchMedia(query) {
      assert.equal(query, "(hover: hover)");
      return media;
    },
    duomuApp: { register(init) { modules.push(init(shared)); } },
  };
  const sandbox = vm.createContext(context);
  if (routing) vm.runInContext(navigation, sandbox);
  vm.runInContext(source, sandbox);
  for (const mod of modules) Object.defineProperties(shared, Object.getOwnPropertyDescriptors(mod.next().value));
  for (const mod of modules) mod.next();
  return { document, window, labels, tips, render: shared.renderSessionCwd, media, location, shared, setNow: (value) => { now = value; } };
}

const pointer = (type, pointerType = "mouse") => Object.assign(new Event(type), { pointerType });

test("both session headers expose the literal path and dismiss it on pointer leave or Escape", () => {
  const { document, labels, tips, render } = fixture();
  for (const label of labels) {
    const tip = tips.get(`#${label.id}-tip`);
    render(label.id, subtitle, cwd);
    assert.equal(label.textContent, subtitle);
    assert.equal(tip.textContent, cwd);
    assert.equal(label.attrs.get("aria-describedby"), tip.id);
    assert.equal(label.attrs.get("tabindex"), "0");
    assert.equal(tip.hidden, true);
    label.dispatchEvent(pointer("pointerenter"));
    assert.equal(tip.hidden, false);
    label.dispatchEvent(pointer("pointerleave"));
    assert.equal(tip.hidden, true);
    label.dispatchEvent(pointer("pointerenter"));
    document.dispatchEvent(Object.assign(new Event("keydown"), { key: "Escape" }));
    assert.equal(tip.hidden, true);
  }
});

test("an open tooltip updates for a new directory and clears when the directory disappears", () => {
  const { labels: [, label], tips, render } = fixture();
  const tip = tips.get("#x-cwd-tip");
  render(label.id, subtitle, cwd);
  label.matches = (selector) => selector === ":focus-visible";
  label.dispatchEvent(new Event("focus"));
  assert.equal(tip.hidden, false);
  render(label.id, "test-computer · /example/next", "/example/next");
  assert.equal(tip.textContent, "/example/next");
  assert.equal(tip.hidden, false);
  label.dispatchEvent(new Event("blur"));
  assert.equal(tip.hidden, true);
  label.dispatchEvent(new Event("focus"));
  render(label.id, "test-computer");
  assert.equal(label.textContent, "test-computer");
  assert.equal(tip.textContent, "");
  assert.equal(tip.hidden, true);
  assert.equal(label.attrs.has("aria-describedby"), false);
  assert.equal(label.attrs.has("tabindex"), false);
});

test("touch never opens the tooltip and switching to hoverless input removes the tab stop", () => {
  const { labels: [label], tips, render, media } = fixture();
  const tip = tips.get("#d-cwd-tip");
  render(label.id, subtitle, cwd);
  label.dispatchEvent(pointer("pointerenter", "touch"));
  assert.equal(tip.hidden, true);
  label.dispatchEvent(pointer("pointerenter"));
  assert.equal(tip.hidden, false);
  media.matches = false;
  media.dispatchEvent(new Event("change"));
  assert.equal(label.attrs.has("tabindex"), false);
  label.dispatchEvent(pointer("pointerenter"));
  assert.equal(tip.hidden, true);
  assert.equal(label.attrs.get("aria-describedby"), tip.id);
});

test("routing closes the tooltip on session or view changes and leaves it open on the same route", () => {
  const { labels: [, label], tips, render, location, shared } = fixture({ routing: true });
  const tip = tips.get("#x-cwd-tip");
  render(label.id, subtitle, cwd);
  label.dispatchEvent(pointer("pointerenter"));
  shared.route();
  assert.equal(tip.hidden, false);

  location.hash = "#/x/second";
  shared.route();
  assert.equal(tip.textContent, "/example/second");
  assert.equal(tip.hidden, true);

  label.dispatchEvent(pointer("pointerenter"));
  assert.equal(tip.hidden, false);
  location.hash = "#/settings/general";
  shared.route();
  assert.equal(tip.hidden, true);
});

test("window blur closes both directory tooltips", () => {
  const { window, labels, tips, render } = fixture();
  for (const label of labels) {
    render(label.id, subtitle, cwd);
    label.dispatchEvent(pointer("pointerenter"));
  }
  for (const tip of tips.values()) assert.equal(tip.hidden, false);
  window.dispatchEvent(new Event("blur"));
  for (const tip of tips.values()) assert.equal(tip.hidden, true);
});

test("scroll dismisses a focused tooltip after the programmatic scroll window", () => {
  const { document, labels: [label], tips, render, shared, setNow } = fixture();
  const tip = tips.get("#d-cwd-tip");
  render(label.id, subtitle, cwd);
  label.matches = (selector) => selector === ":focus-visible";
  label.dispatchEvent(new Event("focus"));

  shared.programmaticScrollUntil = 120;
  document.dispatchEvent(new Event("scroll"));
  assert.equal(tip.hidden, false);
  setNow(120);
  document.dispatchEvent(new Event("scroll"));
  assert.equal(tip.hidden, true);
});
