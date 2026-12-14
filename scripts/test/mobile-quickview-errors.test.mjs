import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const modelSource = readFileSync(new URL("../../web/app-mobile-quickview-model.js", import.meta.url), "utf8");
const viewSource = readFileSync(new URL("../../web/app-mobile-quickview.js", import.meta.url), "utf8");

class FakeElement {
  constructor(selector = "") {
    this.selector = selector;
    this.hidden = false;
    this.open = false;
    this.disabled = false;
    this.textContent = "";
    this.innerHTML = "";
    this.dataset = {};
    this.attributes = {};
    this.listeners = {};
    this.children = [];
    this.classList = { add() {}, remove() {}, toggle() {}, contains() { return false; } };
  }
  addEventListener(type, fn) { (this.listeners[type] ||= []).push(fn); }
  setAttribute(name, value) { this.attributes[name] = String(value); }
  getAttribute(name) { return name in this.attributes ? this.attributes[name] : null; }
  focus() {}
  showModal() { this.open = true; }
  close() { this.open = false; (this.listeners.close || []).forEach((fn) => fn()); }
  append(child) { this.children.push(child); }
  querySelector(selector) { return this.children.find((child) => child.selector === selector) || null; }
}

function flush() {
  return new Promise((resolve) => setTimeout(resolve, 0));
}

function scheduledTimeout(env, delay) {
  const entry = [...env.timeouts.entries()].find(([, timer]) => timer.delay === delay);
  assert.ok(entry, `missing ${delay}ms retry timer`);
  env.timeouts.delete(entry[0]);
  return entry[1].fn;
}

function mount(options = {}) {
  const factories = [];
  const entry = new FakeElement("#quickview-btn");
  entry.hidden = true;
  const dialog = new FakeElement("#quickview-dialog");
  const body = new FakeElement("#qv-body");
  const title = new FakeElement("#qv-title");
  const close = new FakeElement("#qv-close");
  const search = new FakeElement("#qv-search");
  const intervals = [];
  const timeouts = new Map();
  const windowListeners = {}, documentListeners = {};
  let timeoutSeq = 0;
  const fakeSetTimeout = (fn, delay = 0) => {
    const id = ++timeoutSeq;
    timeouts.set(id, { fn, delay });
    return id;
  };
  const fakeClearTimeout = (id) => timeouts.delete(id);
  const history = {
    state: null,
    backCalls: 0,
    back() { this.backCalls++; },
  };
  const replaceCalls = [];
  const shared = {
    navCur: 0,
    taskAuthenticated: true,
    signOutVersion: 0,
    sup: null,
    autoData: {},
    taskErr: "",
    activeTaskRows: () => [],
    taskStateLabel: (state) => state,
    when: () => "",
    workerHref: () => "",
    taskCompletions: { snapshot: () => null, refresh: async () => {} },
    loadTasks: async () => {},
    api: async () => ({ settings: { mobile_quickview: true } }),
    $: (selector, root) => {
      if (selector === "#quickview-btn") return entry;
      if (root === dialog || selector === "#qv-body") {
        if (selector === "#qv-body") return body;
        if (selector === "#qv-title") return title;
        if (selector === "#qv-close") return close;
        if (selector === "#qv-search") return search;
        if (selector === ".qv-search span") return search;
      }
      return null;
    },
    ico: () => "<svg></svg>",
    esc: (value) => String(value).replace(/[&<>"']/g, (ch) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[ch]),
    tx: (key, fallback, vars) => String(fallback || key).replace(/\{(\w+)\}/g, (_, name) => vars?.[name] ?? ""),
    captureQuickviewSource() {}, layerStep() {}, markQuickviewHistory() {}, restoreQuickviewReturn() {},
    recaptureQuickviewSource() {}, replaceHash: (...args) => replaceCalls.push(args),
    route() {}, replaceQuickviewTarget() {},
  };
  Object.assign(shared, options.shared);

  const sandbox = {
    console, history, location: { hash: "#/collie" },
    document: {
      documentElement: { dataset: { theme: "light" } },
      body: { append(node) { dialog.appended = node; } },
      createElement(tag) {
        if (tag === "dialog") return dialog;
        return new FakeElement(tag);
      },
      addEventListener(type, fn) { (documentListeners[type] ||= []).push(fn); },
      hidden: false,
    },
    matchMedia: () => ({ matches: true, addEventListener() {} }),
    addEventListener(type, fn) { (windowListeners[type] ||= []).push(fn); },
    setInterval(fn) { intervals.push(fn); return intervals.length; },
    clearInterval() {},
    setTimeout: fakeSetTimeout, clearTimeout: fakeClearTimeout,
    requestAnimationFrame: (fn) => { fn(); return 0; },
    URLSearchParams,
  };
  sandbox.window = { collieTasks: { compareCompletedTasks: () => 0 } };
  sandbox.collieApp = { register(fn) { factories.push(fn); } };
  vm.createContext(sandbox);
  vm.runInContext(modelSource, sandbox, { filename: "app-mobile-quickview-model.js" });
  vm.runInContext(viewSource, sandbox, { filename: "app-mobile-quickview.js" });

  const instantiate = (factory) => {
    const generator = factory(shared);
    const first = generator.next();
    if (first.value) Object.defineProperties(shared, Object.getOwnPropertyDescriptors(first.value));
    generator.next();
  };
  instantiate(factories[0]);
  instantiate(factories[1]);
  return { shared, entry, dialog, body, history, replaceCalls, intervals, timeouts, windowListeners, documentListeners, document: sandbox.document };
}

test("quickview setting failure keeps history and retries only after a successful read", async () => {
  let calls = 0;
  const env = mount({
    shared: {
      api: async () => {
        calls++;
        throw new Error("HTTP 502 Bad Gateway");
      },
    },
  });
  env.history.state = { quickView: { at: 1 } };
  await env.shared.refreshMobileQuickview();
  assert.equal(env.entry.hidden, true);
  assert.ok(env.history.state.quickView, "a transient failure must not discard the drawer history layer");
  assert.equal(env.replaceCalls.length, 0);

  env.shared.api = async () => ({ settings: { mobile_quickview: true } });
  await env.shared.refreshMobileQuickview();
  assert.equal(env.entry.hidden, true, "ordinary reconnect ticks stay throttled after a failure");
  await env.shared.refreshMobileQuickview(true);
  assert.equal(env.entry.hidden, false);
  assert.equal(env.dialog.open, true, "successful recovery restores the pending drawer");
});

test("quickview setting reads coalesce concurrent retries", async () => {
  let calls = 0, resolve;
  const env = mount({
    shared: {
      api: () => {
        calls++;
        return new Promise((ok) => { resolve = ok; });
      },
    },
  });
  const first = env.shared.refreshMobileQuickview();
  const second = env.shared.refreshMobileQuickview();
  assert.equal(calls, 1);
  resolve({ settings: { mobile_quickview: true } });
  await Promise.all([first, second]);
  assert.equal(calls, 1);
  assert.equal(env.entry.hidden, false);
});

test("setting retries back off and recover through the scheduled retry", async () => {
  let calls = 0, mode = "fail";
  const env = mount({
    shared: {
      api: async () => {
        calls++;
        if (mode === "fail") throw Object.assign(new Error("HTTP 502"), { status: 502 });
        return { settings: { mobile_quickview: true } };
      },
    },
  });
  await env.shared.refreshMobileQuickview();
  assert.equal(calls, 1);
  assert.deepEqual([...env.timeouts.values()].map((timer) => timer.delay), [15000]);
  await env.shared.refreshMobileQuickview();
  assert.equal(calls, 1, "an early reconnect event must not bypass backoff");

  await scheduledTimeout(env, 15000)();
  assert.equal(calls, 2);
  assert.deepEqual([...env.timeouts.values()].map((timer) => timer.delay), [30000]);

  mode = "ok";
  await scheduledTimeout(env, 30000)();
  assert.equal(calls, 3);
  assert.equal(env.entry.hidden, false);
  assert.equal(env.timeouts.size, 0);
});

test("a 401 setting failure does not schedule an automatic retry", async () => {
  const env = mount({
    shared: { api: async () => { throw Object.assign(new Error("unauthorized"), { status: 401 }); } },
  });
  await env.shared.refreshMobileQuickview();
  assert.equal(env.timeouts.size, 0);
});

test("logged-out focus, visibility and refresh events never fetch settings", async () => {
  let calls = 0;
  const env = mount({
    shared: {
      taskAuthenticated: false,
      signOutVersion: 2,
      api: async () => { calls++; return { settings: { mobile_quickview: true } }; },
    },
  });
  await env.shared.refreshMobileQuickview(true);
  for (const fn of env.windowListeners.focus || []) fn();
  for (const fn of env.documentListeners.visibilitychange || []) fn();
  await flush();
  assert.equal(calls, 0);
  assert.equal(env.timeouts.size, 0);
  assert.equal(env.entry.hidden, true);
});

test("a response from the previous auth generation cannot apply after login", async () => {
  const pending = [];
  let calls = 0;
  const env = mount({
    shared: {
      api: () => {
        calls++;
        return new Promise((resolve) => pending.push(resolve));
      },
    },
  });
  const oldLoad = env.shared.refreshMobileQuickview();
  assert.equal(calls, 1);

  env.shared.taskAuthenticated = false;
  env.shared.signOutVersion = 1;
  for (const fn of env.windowListeners.focus || []) fn();
  await flush();
  env.shared.taskAuthenticated = true;
  const newLoad = env.shared.refreshMobileQuickview();
  assert.equal(calls, 2);

  env.shared.applyMobileQuickviewSetting(true, 0);
  assert.equal(env.entry.hidden, true, "an old settings response cannot enable the new session");
  pending[0]({ settings: { mobile_quickview: false } });
  await oldLoad;
  assert.equal(env.entry.hidden, true);

  pending[1]({ settings: { mobile_quickview: true } });
  await newLoad;
  assert.equal(env.entry.hidden, false);
});

test("a successful setting read still keeps the quickview entry off by default", async () => {
  const env = mount();
  env.history.state = { quickView: { at: 1 } };
  env.shared.api = async () => ({ settings: { mobile_quickview: false } });
  await env.shared.refreshMobileQuickview();
  assert.equal(env.entry.hidden, true);
  assert.equal(env.dialog.open, false);
  assert.equal(env.replaceCalls.length, 1);
});

for (const [name, taskErr, done] of [
  ["active task API", "HTTP 502 Bad Gateway", { tasks: [] }],
  ["completed task API", "", { tasks: [], error: "HTTP 502 Bad Gateway" }],
]) {
  test(`quickview shows ${name} failure instead of a false empty task state`, async () => {
    const env = mount({
      shared: {
        taskAuthenticated: true,
        sup: {},
        taskErr,
        taskCompletions: { snapshot: () => done, refresh: async () => {} },
        loadTasks: async () => {},
        fetchAuto: async () => {},
      },
    });
    env.shared.applyMobileQuickviewSetting(true);
    env.entry.listeners.click[0]();
    await flush();
    assert.match(env.body.innerHTML, /读取失败/);
    assert.match(env.body.innerHTML, /502 Bad Gateway/);
    assert.doesNotMatch(env.body.innerHTML, /暂无进行中的任务/);

    env.shared.taskErr = "";
    env.shared.taskCompletions.snapshot = () => ({ tasks: [] });
    env.intervals[0]();
    assert.doesNotMatch(env.body.innerHTML, /读取失败/);
    assert.match(env.body.innerHTML, /暂无进行中的任务/);
  });
}

test("periodic quickview refresh keeps keyboard focus on the same link", async () => {
  const ext = (count) => ({ ext: { extensions: [{ manifest: { id: "mail", label: "邮件" }, setting: { enabled: true } }] }, inbox: { convs: Array.from({ length: count }, () => ({ ext: "mail", unread: 1 })) } });
  const env = mount({ shared: { sup: {}, fetchAuto: async () => {}, autoData: ext(1) } });
  const links = () => [...env.body.innerHTML.matchAll(/<a [^>]*href="([^"]*)" data-qv-link/g)].map(([, href]) => {
    const link = new FakeElement("a");
    link.attributes = { href, "data-qv-link": "" };
    link.hasAttribute = (name) => name in link.attributes;
    link.focus = () => { focused = href; };
    return link;
  });
  let focused = "";
  env.body.querySelectorAll = links;
  env.shared.applyMobileQuickviewSetting(true);
  env.entry.listeners.click[0]();
  await flush();
  const link = links().find((a) => a.getAttribute("href") === "#/auto/hooks/ext/mail");
  assert.ok(link);
  env.document.activeElement = link;
  env.shared.autoData = ext(2);
  env.intervals.at(-1)();
  assert.match(env.body.innerHTML, /qv-ext-count">2</);
  assert.equal(focused, "#/auto/hooks/ext/mail", "the focused link is restored after innerHTML replacement");
});
