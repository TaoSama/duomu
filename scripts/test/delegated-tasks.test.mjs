import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const source = readFileSync(new URL("../../web/app-delegated-tasks.js", import.meta.url), "utf8");

function fixture(view = "pane", { width = 900, left = 0, right = width, dialogWidth = 780 } = {}) {
  const dom = new Map(), timers = new Map(), requests = [];
  let failingEndpoint;
  const tasks = [
    { id: "claude-active", status: "blocked", source: "claude_agent", title: "Review checks", has_log: true },
    { id: "claude-done", status: "done", source: "claude_agent", title: "Finished checks", has_log: true },
  ];
  const element = () => {
    const children = new Map(), listeners = new Map();
    return {
      hidden: true, children: [], dataset: {}, style: { setProperty(name, value) { this[name] = value; } },
      classList: { toggle() {} },
      querySelector(selector) {
        if (!children.has(selector)) children.set(selector, element());
        return children.get(selector);
      },
      querySelectorAll: () => [],
      closest: () => ({ getBoundingClientRect: () => ({ left, right }) }),
      contains: () => false,
      addEventListener(type, callback) { listeners.set(type, callback); },
      click(action, task) {
        const button = { dataset: { vc: action, task } };
        listeners.get("click")({ target: { closest: () => button } });
      },
      setAttribute(name, value) { this[name] = value; },
      append() {}, prepend() {}, before() {}, scrollIntoView() {}, focus() {},
      showModal() { this.open = true; },
      close() { this.open = false; },
    };
  };
  const get = (selector) => {
    if (!dom.has(selector)) dom.set(selector, element());
    return dom.get(selector);
  };
  const made = [];
  let rangeTarget;
  let selection;
  const document = {
    body: element(), hidden: false, addEventListener() {},
    createElement() {
      const el = element();
      made.push(el);
      return el;
    },
    createRange: () => ({ selectNodeContents: (el) => { rangeTarget = el; } }),
  };
  get("#viewer").dataset.mode = "chat";
  const pane = { is_agent: true, kind: "claude", machine: "" };
  const shared = {
    $: get, esc: String, current: "pane", view, extCur: "external",
    state: { machines: [] }, find: () => pane, workerAtPane: () => false, isLocalRouter: () => false,
    async api(url) {
      requests.push(url);
      const endpoint = url.includes("/log?") ? "log" : "list";
      if (endpoint === failingEndpoint) throw Object.assign(new Error("unavailable"), { status: 503 });
      return endpoint === "log" ? { mode: "replace", text: "Excerpt", steps: [] } :
        { tasks, observed_at: "2026-12-20T10:00:00Z", rev: "list" };
    },
    copyText: async () => false,
  };
  let seq = 0, bindings;
  vm.runInNewContext(source, {
    duomuApp: { register(init) {
      const generator = init(shared);
      bindings = generator.next().value.delegated;
      generator.next();
    } },
    DuomuI18n: { t: (key) => key }, duomuIcons: { svg: () => "" }, document, URLSearchParams, AbortController,
    window: { getSelection: () => ({ removeAllRanges() {}, addRange(range) { selection = range; } }) },
    addEventListener() {}, innerWidth: width,
    setTimeout(callback) { timers.set(++seq, callback); return seq; },
    clearTimeout(id) { timers.delete(id); }
  });
  const [dock,,,dialog] = made;
  dialog.offsetWidth = dialogWidth;
  const pop = dock.querySelector(".vc-popover");
  return {
    bindings, dock, pop, dialog, requests, timers,
    fail(endpoint) { failingEndpoint = endpoint; },
    async refresh() {
      const next = timers.entries().next().value;
      assert.ok(next, "list refresh scheduled");
      timers.delete(next[0]);
      await next[1]();
    },
    selection: () => ({ rangeTarget, selection }),
  };
}

test("learning the pane session preserves the open filtered list and qualifies subsequent requests", async () => {
  const f = fixture();
  f.bindings.pane();
  await f.refresh();
  f.dock.click("toggle");
  f.dock.click("filter");
  f.bindings.signal("pane", "list", { kind: "claude", session: "parent" });
  f.bindings.pane(); // A header refresh should also keep the established scope.
  assert.equal(f.timers.size, 0, "unchanged first revision should not request another list");
  assert.equal(f.pop.hidden, false);
  assert.match(f.pop.querySelector(".vc-pop-body").innerHTML, /Review checks/);
  assert.doesNotMatch(f.pop.querySelector(".vc-pop-body").innerHTML, /Finished checks/);
  f.bindings.signal("pane", "changed");
  await f.refresh();
  assert.equal(new URL(f.requests.at(-1), "http://local").searchParams.get("session"), "parent");
});

test("learning the pane session does not close an open reader, but switching sessions does", async () => {
  const f = fixture();
  f.bindings.pane();
  await f.refresh();
  f.dock.click("select", "claude-active");
  assert.equal(f.dialog.open, true);
  f.bindings.signal("pane", "first", { kind: "claude", session: "parent" });
  assert.equal(f.dialog.open, true);
  f.bindings.signal("pane", "new", { kind: "claude", session: "another-parent" });
  assert.equal(f.dialog.open, false);
  await f.refresh();
  assert.equal(new URL(f.requests.at(-1), "http://local").searchParams.get("session"), "another-parent");
});

test("offline external sessions keep their snapshot, and a gone event clears it for the ended view", async () => {
  const f = fixture("ext");
  const row = { id: "external", kind: "claude", session: "parent" };
  f.bindings.external(row);
  await f.refresh();
  f.bindings.external(undefined, false);
  assert.equal(f.dock.hidden, false);
  assert.match(f.dock.querySelector(".vc-bar-main").innerHTML, /delegated.stale/);
  assert.match(f.dock.querySelector(".vc-bar-main").innerHTML, /dot unknown/);

  f.bindings.external(row, true);
  f.bindings.external(row); // Ignore a stale header refresh after the gone event.
  assert.equal(f.dock.hidden, true);
  assert.equal(f.pop.hidden, true);
});

test("list and log 503s keep the task dock and open detail", async () => {
  for (const endpoint of ["list", "log"]) {
    const f = fixture();
    f.bindings.pane();
    await f.refresh();
    if (endpoint === "log") f.fail(endpoint);
    f.dock.click("select", "claude-active");
    await new Promise(setImmediate);
    if (endpoint === "list") {
      f.fail(endpoint);
      f.bindings.signal("pane", "changed");
      await f.refresh();
      assert.match(f.dialog.querySelector(".vc-reader").innerHTML, /Excerpt/);
    }
    assert.equal(f.dock.hidden, false, endpoint);
    assert.equal(f.dialog.open, true, endpoint);
    assert.match(f.dock.querySelector(".vc-bar-main").innerHTML, /delegated.stale/);
  }
});

test("clipboard denial selects the displayed excerpt and offers manual copy", async () => {
  const f = fixture();
  f.bindings.pane();
  await f.refresh();
  f.dock.click("select", "claude-active");
  await new Promise(setImmediate);
  f.dialog.click("copy");
  await new Promise(setImmediate);
  assert.equal(f.selection().rangeTarget, f.dialog.querySelector(".vc-reader"));
  assert.ok(f.selection().selection);
  assert.equal(f.dialog.querySelector(".vc-copy-status").textContent, "delegated.copyFallback");
});

test("mobile segmented controls inherit shared --seg-h track and transparent vertical ::after hit area", () => {
  const css = readFileSync(new URL("../../web/app-delegated-tasks.css", import.meta.url), "utf8");
  const appCss = readFileSync(new URL("../../web/app.css", import.meta.url), "utf8");
  const mobile = css.slice(css.indexOf("@media (max-width: 760px)"));
  assert.doesNotMatch(mobile, /\.vc-toolbar \.seg button\s*\{[^}]*min-height:\s*44px/);
  assert.match(appCss, /@media \(pointer: coarse\)[\s\S]*?\.seg > button/);
});

test("delegated detail constrains its offset to the free viewport width", async () => {
  for (const [width, left, right, dialogWidth, offset] of [
    [761, 268, 761, 729, "0px"],
    [960, 268, 960, 780, "148px"],
    [960, 0, 692, 780, "-148px"],
    [1079, 268, 1079, 780, "267px"],
    [1280, 268, 1280, 780, "268px"],
  ]) {
    const f = fixture("pane", { width, left, right, dialogWidth });
    f.bindings.pane();
    await f.refresh();
    f.dock.click("select", "claude-active");
    assert.equal(f.dialog.style["--vc-offset"], offset, String(width));
  }
});
