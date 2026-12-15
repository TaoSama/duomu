// web/app-task-dock.js: dock pin persistence, resize, and popover/docked height calculation.
// node --test scripts/test/task-dock.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

test("the task dock restores the pin and width after navigation and reload, until unpinned", () => {
  function element(rect = {}) {
    const attrs = new Map(), events = new Map(), style = new Map();
    return {
      attrs, events, style, hidden: false, classList: { toggle() {} },
      getBoundingClientRect: () => rect, setAttribute: (k, v) => attrs.set(k, String(v)),
      removeAttribute: (k) => attrs.delete(k),
      toggleAttribute(k, enabled) { if (enabled) attrs.set(k, ""); else attrs.delete(k); },
      addEventListener: (name, listener) => events.set(name, listener),
      focus() { focused = this; },
    };
  }
  let focused, narrow = false, composerTop = 850, composerOuterTop = 782;
  const settings = new Map([["taskDockWidth", 399]]);
  const panel = element(), handle = element(), opener = element();
  panel.offsetTop = 40;
  panel.offsetParent = { clientTop: 0, getBoundingClientRect: () => ({ top: 40 }) };
  const nodes = {
    "#v-duomu": element({ width: 1140, right: 1440, bottom: 960 }),
    "#v-duomu > .chatbg": element({ top: 100 }),
    "#task-panel": panel, "#task-dock-handle": handle, "#task-btn": opener,
    "#task-dock-restore": element(),
    "#super-composer": { ...element(), getBoundingClientRect: () => ({ top: composerOuterTop }) },
    ".cbox": { getBoundingClientRect: () => ({ top: composerTop }) },
  };
  const layout = nodes["#v-duomu"].style;
  layout.setProperty = (key, value) => layout.set(key, value);
  let dock;
  const shared = {
    $: (selector) => nodes[selector], ico: () => "", narrow: () => narrow, narrowMQ: { addEventListener() {} },
    view: "collie", taskAuthenticated: true,
    store: { get: (key, fallback) => settings.get(key) ?? fallback, set: (key, value) => settings.set(key, value) },
    dismissTaskPanel() {
      assert.equal(panel.attrs.has("data-pinned"), !narrow);
      panel.hidden = true;
      dock.syncPanel();
    },
  };
  function loadDock() {
    const module = vm.runInNewContext(readFileSync(new URL("../../web/app-task-dock.js", import.meta.url), "utf8"), {
      duomuApp: { register: (init) => init(shared) }, innerWidth: 1440,
      ResizeObserver: class { observe() {} },
    });
    const { value } = module.next();
    module.next();
    return value.taskDock;
  }
  dock = loadDock();
  assert.equal(dock.canRestore(), false);
  dock.syncPanel();
  assert.equal(layout.get("--task-panel-height"), "690px");
  dock.activate("pin");
  assert.equal(layout.get("--task-dock-top"), "112px");
  assert.equal(layout.get("--task-panel-height"), "726px");
  assert.equal(handle.attrs.get("aria-valuenow"), "399");
  assert.equal(panel.attrs.has("data-two-columns"), false);
  handle.events.get("keydown")({ key: "ArrowLeft", preventDefault() {} });
  assert.equal(handle.attrs.get("aria-valuenow"), "415");
  assert.equal(panel.attrs.has("data-two-columns"), true);

  narrow = true;
  dock.syncPanel();
  dock.activate("close");
  assert.equal(panel.hidden, true);
  assert.equal(settings.get("taskDockPinned"), true);
  narrow = false;
  panel.hidden = false;
  composerTop = 810;
  dock.syncPanel();
  assert.equal(dock.pinned, true);
  assert.equal(layout.get("--task-dock-top"), "112px");
  assert.equal(layout.get("--task-panel-height"), "686px");

  shared.view = "prefs";
  panel.hidden = true;
  dock.syncPanel();
  assert.equal(dock.pinned, false);
  assert.equal(dock.canRestore(), false);
  shared.view = "collie";
  narrow = true;
  assert.equal(dock.canRestore(), false);
  narrow = false;
  assert.equal(dock.canRestore(), true);
  panel.hidden = false;
  dock.syncPanel();
  assert.equal(dock.pinned, true);

  dock = loadDock();
  assert.equal(dock.canRestore(), true);
  dock.syncPanel();
  assert.equal(dock.pinned, true);
  assert.equal(handle.attrs.get("aria-valuenow"), "415");
  dock.activate("pin");
  assert.equal(panel.hidden, true);
  assert.equal(handle.hidden, true);
  assert.equal(opener.attrs.get("aria-expanded"), "false");
  assert.equal(focused, opener);
  assert.equal(nodes["#v-duomu"].attrs.has("data-task-docked"), false);

  dock = loadDock();
  assert.equal(dock.canRestore(), false);
  panel.hidden = false;
  dock.syncPanel();
  assert.equal(dock.pinned, false);
  dock.activate("pin");
  assert.equal(handle.attrs.get("aria-valuenow"), "415");
});

test("task dock pin button uses neutral gray when unpinned and pin-accent when active", () => {
  const css = readFileSync(new URL("../../web/app-task-panel.css", import.meta.url), "utf8");
  const baseRule = css.match(/\.btn\.tp-pin\s*\{([^}]*)\}/);
  const activeRule = css.match(/\.btn\.tp-pin\[aria-pressed="true"\]\s*\{([^}]*)\}/);
  const baseHover = css.match(/\.btn\.tp-pin:not\(\[aria-disabled="true"\]\):hover\s*\{([^}]*)\}/);
  const activeHover = css.match(/\.btn\.tp-pin\[aria-pressed="true"\]:not\(\[aria-disabled="true"\]\):hover\s*\{([^}]*)\}/);

  assert.ok(baseRule, "base .btn.tp-pin rule exists");
  assert.ok(activeRule, "active .btn.tp-pin[aria-pressed=\"true\"] rule exists");
  assert.ok(baseHover, "unpinned hover rule exists");
  assert.ok(activeHover, "pinned hover rule exists");

  assert.match(baseRule[1], /background:\s*var\(--bg-3\)/, "unpinned pin button uses neutral gray --bg-3 background");
  assert.match(baseRule[1], /border-color:\s*var\(--line-2\)/, "unpinned pin button uses neutral --line-2 border");
  assert.match(baseRule[1], /color:\s*var\(--t-secondary\)/, "unpinned pin button uses neutral --t-secondary ink");
  assert.doesNotMatch(baseRule[1], /--pin-accent/, "unpinned pin button does not reuse active --pin-accent tint");

  assert.match(activeRule[1], /color:\s*var\(--pin-accent\)/, "active pin button uses --pin-accent ink");
  assert.match(activeRule[1], /background:\s*color-mix\(in srgb,\s*var\(--pin-accent\)/, "active pin button uses --pin-accent background tint");
  assert.match(activeRule[1], /border-color:\s*color-mix\(in srgb,\s*var\(--pin-accent\)/, "active pin button uses --pin-accent border tint");

  assert.match(baseHover[1], /background:\s*color-mix\(/, "unpinned hover shifts neutral gray surface");
  assert.match(activeHover[1], /background:\s*color-mix\(in srgb,\s*var\(--pin-accent\)\s+10%,\s*var\(--bg\)\)/, "active hover keeps the resting 10% tint so text contrast does not drop");
  assert.match(activeHover[1], /border-color:\s*color-mix\(in srgb,\s*var\(--pin-accent\)\s+50%,\s*var\(--line\)\)/, "active hover deepens only the border");
});
