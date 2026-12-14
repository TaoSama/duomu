// ⌘-click (macOS) / Ctrl-click (elsewhere) and middle-click open what Collie
// would open in place in a new browser tab, with the same file, computer and
// single-computer limit the in-place reader uses.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const source = readFileSync(new URL("../../web/app-link-new-tab.js", import.meta.url), "utf8");

// A tiny DOM: compound selectors (tag, #id, .class, [attr], [attr='v'],
// :not(...)), descendant combinators and comma lists are all the module uses.
class Element {
  constructor(tag, attrs = {}, parent = null) {
    this.tag = tag;
    this.attrs = attrs;
    this.parent = parent;
    this.dataset = {};
    for (const [name, value] of Object.entries(attrs)) {
      if (name.startsWith("data-")) this.dataset[name.slice(5).replace(/-(\w)/g, (_, c) => c.toUpperCase())] = value;
    }
  }
  getAttribute(name) { return this.attrs[name] ?? null; }
  child(tag, attrs) { return new Element(tag, attrs, this); }
  matchesCompound(sel) {
    const not = [...sel.matchAll(/:not\(([^)]*)\)/g)].map((m) => m[1]);
    sel = sel.replace(/:not\([^)]*\)/g, "");
    const tag = sel.match(/^[a-z]+/)?.[0];
    if (tag && tag !== this.tag) return false;
    for (const [, id] of sel.matchAll(/#([\w-]+)/g)) if (this.attrs.id !== id) return false;
    const classes = String(this.attrs.class || "").split(/\s+/);
    for (const [, cls] of sel.matchAll(/\.([\w-]+)/g)) if (!classes.includes(cls)) return false;
    for (const [, name, value] of sel.matchAll(/\[([\w-]+)(?:=['"]([^'"]*)['"])?\]/g)) {
      if (!(name in this.attrs) || (value !== undefined && this.attrs[name] !== value)) return false;
    }
    return not.every((inner) => !this.matchesCompound(inner));
  }
  matches(selector) {
    return selector.split(",").some((one) => {
      const parts = one.trim().split(/\s+/);
      if (!this.matchesCompound(parts.pop())) return false;
      let node = this.parent;
      for (const part of parts.reverse()) {
        while (node && !node.matchesCompound(part)) node = node.parent;
        if (!node) return false;
        node = node.parent;
      }
      return true;
    });
  }
  closest(selector) {
    for (let node = this; node; node = node.parent) if (node.matches(selector)) return node;
    return null;
  }
}

function app({ platform = "Linux x86_64", shared: extra = {}, selection = "" } = {}) {
  const listeners = {}, opened = [];
  const shared = {
    // Records exactly what the module asks of the full-page reader route.
    wideFileHash: (path, machine, handoff, same) =>
      "#/file?" + new URLSearchParams({ path, machine: String(machine), same: String(same) }),
    fileLinkTarget: (link) => ({ path: link.dataset.path, machine: link.dataset.fileMachine }),
    relativeFilePath: (base, rel) => base.replace(/[^/]*$/, "") + rel,
    resolveCiteMachine: (machine) => ({ machine }),
    fileContextMachine: () => undefined,
    LOCAL_PATH: "/collie-local/",
    ...extra,
  };
  const context = {
    Element, URL, URLSearchParams,
    navigator: { platform },
    location: { href: "https://collie.test/#/collie" },
    // `selection` is the element the selected text sits in.
    getSelection: () => ({ isCollapsed: !selection,
      containsNode: (node) => { for (let n = selection; n; n = n.parent) if (n === node) return true; return false; } }),
    window: {
      addEventListener: (type, fn) => { (listeners[type] ||= []).push(fn); },
      open: (...args) => opened.push(args),
    },
    collieApp: { register(factory) { const m = factory(shared); m.next(); m.next(); } },
  };
  context.globalThis = context;
  vm.runInNewContext(source, context);
  // Dispatches one event through the module's window capture listeners.
  function fire(target, init = {}) {
    const e = { type: "click", button: 0, metaKey: false, ctrlKey: false, altKey: false, shiftKey: false, target,
      prevented: false, stopped: false,
      preventDefault() { this.prevented = true; }, stopImmediatePropagation() { this.stopped = true; }, ...init };
    for (const fn of listeners[e.type] || []) fn(e);
    return e;
  }
  const mod = platform.startsWith("Mac") ? { metaKey: true } : { ctrlKey: true };
  const open = (target, init) => {
    const before = opened.length;
    const e = fire(target, { ...mod, ...init });
    return { e, url: opened.length > before ? opened.at(-1)[0] : null };
  };
  return { fire, open, opened, shared, mod };
}

const root = () => new Element("body");
const params = (url) => Object.fromEntries(new URL(url).hash.slice("#/file?".length).split("&").map((p) => p.split("=").map(decodeURIComponent)));

test("a file path opens on the computer the in-place reader would read from", () => {
  const remote = app({ shared: { fileContextMachine: () => "devbox", rvCur: { path: "/tmp/cite.go", machine: "macbook" }, fvCur: { path: "/a/b.md", machine: "node" } } });
  const body = root();
  // A message in a remote session: the session's computer, not locked to it.
  const thread = body.child("div", { id: "thread" }).child("div", { class: "msg" });
  assert.deepEqual(params(remote.open(thread.child("a", { class: "fpath", href: "#", "data-path": "/tmp/x.go" })).url),
    { path: "/tmp/x.go", machine: "devbox", same: "false" });
  // The full-page reader: the open file's computer.
  const rv = body.child("div", { id: "rv-body" });
  assert.deepEqual(params(remote.open(rv.child("a", { class: "fpath", href: "#", "data-path": "/tmp/other.go" })).url),
    { path: "/tmp/other.go", machine: "macbook", same: "false" });
  // The side reader keeps the open file's computer and stays on it.
  const fv = body.child("div", { id: "fv-body" });
  assert.deepEqual(params(remote.open(fv.child("a", { class: "fpath", href: "#", "data-path": "/a/c.md" })).url),
    { path: "/a/c.md", machine: "node", same: "true" });
  // A machine named on the link wins and locks it.
  assert.deepEqual(params(remote.open(thread.child("a", { class: "fpath", href: "#", "data-path": "/y", "data-file-machine": "mini" })).url),
    { path: "/y", machine: "mini", same: "true" });
  // A message thumbnail without its own computer reads from the session's.
  assert.deepEqual(params(remote.open(thread.child("button", { class: "thumb", "data-img": "/tmp/s.png" })).url),
    { path: "/tmp/s.png", machine: "devbox", same: "false" });
});

test("folders and images still being sent stay in the in-place reader", () => {
  const a = app({ shared: { fvCur: { path: "/a/b.md", machine: "node" } } });
  const msg = root().child("div", { class: "msg", "data-file-cwd": "/repo" });
  const fv = root().child("div", { id: "fv-body" });
  for (const el of [
    msg.child("a", { class: "fpath", href: "#", "data-path": "/tmp/mydir/" }),
    msg.child("a", { class: "fpath", href: "#", "data-chat-file": "dir/" }),
    fv.child("a", { class: "fpath", href: "#", "data-relative-file": "dir/" }),
    msg.child("button", { class: "thumb", "data-img": "/collie-local/ab12cd-shot.png" }),
  ]) {
    const { e, url } = a.open(el);
    assert.equal(url, null);
    assert.equal(e.prevented || e.stopped, false);
  }
  // A file next to them still opens.
  assert.ok(a.open(msg.child("a", { class: "fpath", href: "#", "data-chat-file": "dir/a.go" })).url);
});

test("only the platform's own new-tab gesture counts", () => {
  const body = root();
  const file = body.child("a", { class: "fpath", href: "#", "data-path": "/tmp/x.go" });
  const nav = body.child("a", { href: "#/devices" });

  const linux = app();
  // Meta-click on Linux/Windows is not a new tab: the app keeps the click.
  const meta = linux.fire(nav, { metaKey: true });
  assert.equal(meta.stopped, false);
  assert.equal(linux.fire(file, { metaKey: true }).prevented, false);
  assert.equal(linux.fire(nav, { ctrlKey: true }).stopped, true, "Ctrl-click: the browser opens the tab, the app stays out");
  assert.equal(linux.fire(file, { ctrlKey: true, altKey: true }).prevented, false, "Alt is a download");
  assert.equal(linux.opened.length, 0);
  assert.ok(linux.open(file).url);

  const mac = app({ platform: "MacIntel" });
  assert.equal(mac.fire(file, { ctrlKey: true }).prevented, false, "Ctrl-click on a Mac is the context menu");
  assert.equal(mac.fire(nav, { ctrlKey: true }).stopped, false);
  assert.equal(mac.opened.length, 0);
  assert.ok(mac.open(file).url);
  assert.equal(mac.fire(nav, { metaKey: true }).stopped, true);

  // Middle click opens on both.
  const middle = linux.fire(file, { type: "auxclick", button: 1 });
  assert.equal(middle.prevented, true);
  assert.equal(linux.opened.length, 2);
});

test("memory search hits and the task panel's memory link open the memory view", () => {
  const a = app();
  const body = root();
  assert.equal(a.open(body.child("div", { class: "mem-search-hit", "data-path": "tasks/done/a.md" }).child("span", {})).url,
    "https://collie.test/#/auto/memory?file=tasks%2Fdone%2Fa.md");
  assert.equal(a.open(body.child("button", { class: "tp-more", "data-task-memory": "" })).url, "https://collie.test/#/auto/memory");
  assert.equal(a.open(body.child("button", { class: "tp-mem", "data-task-memory": "tasks/x.md" })).url,
    "https://collie.test/#/auto/memory?file=tasks%2Fx.md");
});

test("only web addresses open, and a modifier-drag that selects text is not a click", () => {
  const a = app();
  const body = root();
  for (const url of ["http://[::1", "javascript:alert(1)"]) {
    const { e, url: opened } = a.open(body.child("button", { "data-tab-url": url }));
    assert.equal(opened, null, url);
    assert.equal(e.prevented, false, url);
  }
  const card = body.child("button", { "data-tab-url": "#/auto" });
  assert.equal(app({ selection: card.child("span", {}) }).open(card).url, null, "a drag across the card");
  // Text selected elsewhere on the page does not stop a button from opening.
  assert.equal(app({ selection: body.child("p", {}) }).open(card).url, "https://collie.test/#/auto");
  assert.equal(a.open(body.child("button", { "data-tab-url": "https://team.feishu.cn/docx/D1" })).url, "https://team.feishu.cn/docx/D1");
});
