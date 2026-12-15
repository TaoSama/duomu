import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const sources = ["app-core.js", "app-pane-header-stream.js"].map(name =>
  readFileSync(new URL("../../web/" + name, import.meta.url), "utf8"));

test("context display and warning share the session window", () => {
  const pane = { kind: "claude", status: "working" };
  const nodes = new Map();
  const querySelector = id => {
    if (!nodes.has(id)) {
      const flags = new Set();
      nodes.set(id, {
        innerHTML: "",
        addEventListener() {},
        setAttribute(name, value) { this[name] = value; },
        get textContent() { return this.innerHTML.replace(/<[^>]+>/g, ""); },
        set textContent(value) { this.innerHTML = value; },
        classList: {
          has: key => flags.has(key),
          toggle: (key, on) => on ? flags.add(key) : flags.delete(key),
        },
      });
    }
    return nodes.get(id);
  };
  const noop = () => {};
  const shared = {
    isAgyKind: kind => kind === "agy",
    queueSendKeys: kind => ({ agy: ["alt+m"], claude: ["ctrl+x", "ctrl+s"] })[kind],
    state: {}, find: () => pane, workerAtPane: noop, markSeen: noop, termName: () => "test",
    renderSessionCwd: noop, isWorker: () => false, hubOf: noop, setModelRetry: noop, syncPick: noop,
  };
  const modules = [];
  const sandbox = vm.createContext({
    duomuApp: { register(init) { modules.push(init(shared)); } },
    window: {
      duomuMarkdown: { esc: String },
      duomuScreenCache: { createScreenCache: noop },
      duomuWheel: { tracker: noop, sender: noop },
    },
    duomuIcons: {}, matchMedia: () => ({ matches: false }),
    document: { querySelector, querySelectorAll: () => [], addEventListener: noop },
    addEventListener: noop,
  });
  for (const source of sources) vm.runInContext(source, sandbox);
  for (const mod of modules) Object.defineProperties(shared, Object.getOwnPropertyDescriptors(mod.next().value));
  for (const mod of modules) mod.next();

  const badge = querySelector("#d-ctx");
  for (const [used, text, warn] of [
    [19_163, "上下文 4% · 19k / 475k", false],
    [379_999, "上下文 79% · 380k / 475k", false],
    [380_000, "上下文 80% · 380k / 475k", true],
    [3_000, "上下文 0% · 3k / 475k", false],
  ]) {
    pane.context = { used, window: 475_000 };
    shared.renderHead();
    assert.equal(badge.textContent, text);
    assert.equal(badge.title, text);
    assert.equal(badge.classList.has("warn"), warn);
  }
  const queue = querySelector("[data-queue-send]");
  assert.equal(queue.hidden, true);
  pane.is_agent = true;
  pane.is_router = true;
  shared.renderHead();
  assert.equal(queue.hidden, false);
  assert.equal(queue.textContent, "Ctrl+↵");
  pane.kind = "agy";
  shared.renderHead();
  assert.equal(queue.hidden, false);
  assert.equal(queue.textContent, "Alt+M");
  assert.match(queue["aria-label"], /排队.*立即发送/);
  pane.kind = "codex";
  shared.renderHead();
  assert.equal(queue.hidden, true);
});
