// Always-on node regressions for the activity-log layout contracts that the
// CDP suite also checks visually: the 44px mobile clear-button hit extension,
// desktop control heights, alert bar sizing, and the task-dock top formula
// that tracks the chat top when the resource alert bar inserts/removes.
// node --test scripts/test/activity-log-layout.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");
const automationCSS = readWeb("app-automation.css");
const decisionsCSS = readWeb("app-decisions-search.css");
const dockSource = readWeb("app-task-dock.js");

function mediaBlocks(css, queryPrefix) {
  const blocks = [];
  let from = 0;
  while (true) {
    const start = css.indexOf(queryPrefix, from);
    if (start < 0) break;
    const open = css.indexOf("{", start);
    let depth = 0;
    let end = -1;
    for (let i = open; i < css.length; i++) {
      if (css[i] === "{") depth++;
      else if (css[i] === "}") {
        depth--;
        if (depth === 0) { end = i; break; }
      }
    }
    if (end < 0) break;
    blocks.push(css.slice(open + 1, end));
    from = end + 1;
  }
  return blocks;
}

function mediaBlockContaining(css, queryPrefix, selector) {
  const block = mediaBlocks(css, queryPrefix).find((body) => body.includes(selector));
  assert.ok(block, `no ${queryPrefix} block contains ${selector}`);
  return block;
}

test("clear button stays visually small (24px) but extends a centered 44px hit area on mobile", () => {
  const base = automationCSS.match(/\.log-search-clear\s*\{([^}]*)\}/);
  assert.ok(base, "base .log-search-clear rule exists");
  assert.match(base[1], /width:\s*24px/);
  assert.match(base[1], /height:\s*24px/);

  const mobile = mediaBlockContaining(automationCSS, "@media (max-width: 760px)", ".log-search-clear::after");
  const pseudo = mobile.match(/\.log-search-clear::after\s*\{([^}]*)\}/);
  assert.ok(pseudo, "mobile .log-search-clear::after hit extension exists");
  assert.match(pseudo[1], /width:\s*(?:44px|var\(--hit-min\))/);
  assert.match(pseudo[1], /height:\s*(?:44px|var\(--hit-min\))/);
  assert.match(pseudo[1], /left:\s*50%/);
  assert.match(pseudo[1], /top:\s*50%/);
  assert.match(pseudo[1], /translate\(-50%,\s*-50%\)/);
  assert.match(pseudo[1], /content:\s*""|content:\s*''/);
});

test("desktop log chips are 30px and the mobile breakpoint uses unified --chip-h with ::after hit area", () => {
  const chip = automationCSS.match(/\.log-chip\s*\{([^}]*)\}/);
  assert.ok(chip);
  assert.match(chip[1], /height:\s*30px/);
  const mobile = mediaBlockContaining(automationCSS, "@media (max-width: 760px)", ".log-chip { height: var(--chip-h)");
  assert.match(mobile, /\.log-chip\s*\{[^}]*height:\s*var\(--chip-h\)/);
  assert.match(mobile, /\.log-chip::after\s*\{[^}]*inset:/);
  assert.match(mobile, /\.log-machine\s*\{[^}]*height:\s*var\(--input-h\)/);
});

test("unified top alert bar keeps compact desktop rows and >=44px mobile hit extensions", () => {
  const row = decisionsCSS.match(/\.ta-row\s*\{([^}]*)\}/);
  assert.ok(row);
  assert.match(row[1], /min-height:\s*36px/);
  const mobile = mediaBlockContaining(decisionsCSS, "@media (max-width: 760px)", ".ta-acts .btn.small");
  assert.match(mobile, /\.ta-acts \.btn\.small\s*\{[^}]*height:\s*(?:30px|var\(--ctl-h\))/);
  assert.match(mobile, /\.ta-acts \.btn\.small::after\s*\{[^}]*inset:\s*calc\(/);
});

test("task dock top is chat top plus the 12px inset and exposes the INSET constant", () => {
  assert.match(dockSource, /const INSET = 12/);
  assert.match(dockSource, /const top = chat\.getBoundingClientRect\(\)\.top \+ INSET;/);
  assert.match(dockSource, /view\.style\.setProperty\("--task-dock-top", top \+ "px"\)/);
});

function loadDock(chatTop) {
  const styleProps = new Map();
  const view = {
    hidden: false,
    style: {
      setProperty: (k, v) => styleProps.set(k, v),
      getPropertyValue: (k) => styleProps.get(k) ?? "",
    },
    toggleAttribute() {},
    setAttribute() {},
    getBoundingClientRect: () => ({ width: 1200, right: 1200, top: 0 }),
  };
  const chat = { getBoundingClientRect: () => ({ top: chatTop }) };
  const rect = () => ({ top: 700, height: 32, bottom: 732 });
  const panel = { hidden: false, inert: false, toggleAttribute() {}, setAttribute() {}, offsetParent: null };
  const opener = { setAttribute() {}, classList: { toggle() {} } };
  const handle = {
    hidden: false, inert: false, attrs: new Map(),
    addEventListener() {}, setAttribute(k, v) { this.attrs.set(k, v); },
    toggleAttribute() {}, hasPointerCapture: () => false, releasePointerCapture() {},
  };
  const restore = { hidden: false, inert: false, innerHTML: "", addEventListener() {}, toggleAttribute() {} };
  const inputBox = { getBoundingClientRect: rect };
  const composer = { getBoundingClientRect: rect };
  const nodes = {
    "#app": { classList: { contains: () => false } },
    "#v-duomu": view,
    "#v-duomu > .chatbg": chat,
    "#task-panel": panel,
    "#task-btn": opener,
    "#super-composer": composer,
    ".cbox": inputBox,
    "#task-dock-handle": handle,
    "#task-dock-restore": restore,
  };
  const storeData = new Map([["taskDockPinned", true], ["taskDockWidth", 314]]);
  const shared = {
    $: (sel) => nodes[sel] ?? null,
    ico: () => "",
    store: { get: (k, d) => (storeData.has(k) ? storeData.get(k) : d), set: (k, v) => storeData.set(k, v) },
    narrow: () => false,
    narrowMQ: { addEventListener() {} },
    view: "collie",
    taskAuthenticated: true,
  };
  let iterator;
  const sandbox = {
    console,
    innerWidth: 1280,
    globalThis: undefined,
    DuomuI18n: { t: () => undefined, onChange() {} },
    ResizeObserver: class { observe() {} unobserve() {} },
    duomuApp: { register: (gen) => { iterator = gen(shared); } },
  };
  sandbox.globalThis = sandbox;
  sandbox.document = {
    getElementById: () => null,
    body: { setAttribute() {}, removeAttribute() {} },
    documentElement: { style: { setProperty() {}, removeProperty() {} } },
  };
  vm.createContext(sandbox);
  vm.runInContext(dockSource, sandbox);
  const exported = iterator.next().value;
  iterator.next();
  return { dock: exported.taskDock, styleProps, view };
}

test("pinned task dock top follows the chat top when the alert bar shifts layout", () => {
  const first = loadDock(118.5);
  first.dock.syncPanel();
  assert.equal(first.styleProps.get("--task-dock-top"), "130.5px");

  // The resource alert bar inserts 34px above the chat; renderResourceAlerts
  // calls syncPanel and the ResizeObserver also re-runs syncSize.
  const second = loadDock(152.5);
  second.dock.syncPanel();
  assert.equal(second.styleProps.get("--task-dock-top"), "164.5px");
});
