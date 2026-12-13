import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const source = readFileSync(new URL("../../web/app-decisions.js", import.meta.url), "utf8");

function decisionStatus({ previous = "", pane = "", current = null, waitForDecision, decisionError, ask = async () => ({ asking: true }) } = {}) {
  const bar = { hidden: true };
  const message = { textContent: "" };
  const button = new EventTarget();
  const elements = { "#decided": bar, ".t": message, "#decided button": button, "#live": { hidden: true } };
  const location = { hash: "#/collie" };
  const timers = new Map();
  const jumps = [], pushes = [], replacements = [], requests = [], toasts = [], openToasts = [];
  let now = 0, nextTimer = 0;
  const shared = {
    $: (selector) => elements[selector],
    view: "collie",
    current,
    navCur: 2,
    prevHistoryHash: () => previous,
    replaceHash(hash) { replacements.push(hash); location.hash = hash; },
    followHash(hash) { location.hash = hash; },
    paneURL: () => "/pane/ask",
    route() {},
    find: (id) => id === "w1:p1" ? { id } : null,
    title: () => "session",
    toast(message) {
      toasts.push(message);
      const entry = { message };
      openToasts.push(entry);
      return () => {
        const index = openToasts.indexOf(entry);
        if (index >= 0) openToasts.splice(index, 1);
      };
    },
    jumpToEntry: (id) => jumps.push(id),
    async api(path) {
      if (path === "/pane/ask") return ask();
      const id = new URL(path, "https://example.test").searchParams.get("id");
      requests.push(id);
      if (waitForDecision) await waitForDecision;
      const err = typeof decisionError === "function" ? decisionError(id) : decisionError;
      if (err) throw err;
      if (pane) return { pane, task: "worker", kind: "dialog", status: "open" };
      return { id, task: id, kind: "options", status: "done", answer: { dismissed: true } };
    },
  };
  vm.runInNewContext(source, {
    location, URLSearchParams, addEventListener() {}, document: { addEventListener() {} },
    history: { pushState(_state, _title, hash) { pushes.push(hash); location.hash = hash; } },
    collieApp: {
      register(init) {
        const module = init(shared);
        const { value: bindings } = module.next();
        Object.defineProperties(shared, Object.getOwnPropertyDescriptors(bindings));
        module.next();
      },
    },
    setTimeout(callback, delay) {
      timers.set(++nextTimer, { callback, at: now + delay });
      return nextTimer;
    },
    clearTimeout: (timer) => timers.delete(timer),
  });
  return {
    bar, message, timers, location, jumps, pushes, replacements, requests, toasts,
    get activeToasts() { return openToasts.map((entry) => entry.message); },
    follow: (id) => shared.followDecision(id),
    open(id) {
      location.hash = "#/d/" + id;
      return shared.openDecision(id);
    },
    back() {
      location.hash = "#/collie";
      shared.navCur--;
    },
    close: () => button.dispatchEvent(new Event("click")),
    advance(ms) {
      now += ms;
      for (const [timer, { callback, at }] of timers) {
        if (at > now) continue;
        timers.delete(timer);
        callback();
      }
    },
  };
}

test("a settled decision status hides after five seconds", async () => {
  const status = decisionStatus();
  await status.open("first");
  status.advance(4999);
  assert.equal(status.bar.hidden, false);
  status.advance(1);
  assert.equal(status.bar.hidden, true);
});

test("closing a settled decision status cancels its pending timeout", async () => {
  const status = decisionStatus();
  await status.open("first");
  assert.equal(status.timers.size, 1);
  status.close();
  assert.equal(status.bar.hidden, true);
  assert.equal(status.timers.size, 0);
});

test("opening another settled decision gives it a fresh five seconds", async () => {
  const status = decisionStatus();
  await status.open("first");
  status.advance(3000);
  await status.open("second");
  assert.match(status.message.textContent, /^second · /);
  status.advance(2000);
  assert.equal(status.bar.hidden, false);
  status.advance(2999);
  assert.equal(status.bar.hidden, false);
  status.advance(1);
  assert.equal(status.bar.hidden, true);
});

test("following a task's decision in the current chat leaves its history entry intact", async () => {
  const status = decisionStatus();
  await status.follow("e21");
  assert.equal(status.location.hash, "#/collie");
  assert.deepEqual(status.pushes, []);
  assert.deepEqual(status.replacements, []);
  assert.deepEqual(status.jumps, ["e21"]);
});

test("a decision hash opened from chat records its target for Forward", async () => {
  const status = decisionStatus({ previous: "#/collie" });
  await status.open("e21");
  assert.deepEqual(status.replacements, ["#/collie?entry=e21"]);
  assert.deepEqual(status.jumps, []); // The chat entry route jumps to the target.
});

test("reopening the decision for the current entry jumps to it again", async () => {
  const status = decisionStatus({ current: "e21" });
  status.location.hash = "#/collie?entry=e21";
  await status.open("e21");
  assert.deepEqual(status.replacements, ["#/collie?entry=e21"]);
  assert.deepEqual(status.jumps, ["e21"]);
});

test("a decision opened on launch skips the chat read position while resolving", async () => {
  let respond;
  const waitForDecision = new Promise((resolve) => { respond = resolve; });
  const status = decisionStatus({ waitForDecision });
  const first = status.open("e21");
  const duplicate = status.open("e21");
  assert.deepEqual(status.replacements, []);
  assert.deepEqual(status.requests, ["e21"]);
  respond();
  await Promise.all([first, duplicate]);
  assert.deepEqual(status.replacements, ["#/collie?entry=e21"]);
  assert.deepEqual(status.jumps, []);
});

test("duplicate route events make one decision request and its response leaves Back intact", async () => {
  let respond;
  const waitForDecision = new Promise((resolve) => { respond = resolve; });
  const status = decisionStatus({ previous: "#/collie", waitForDecision });
  const first = status.open("e21");
  const duplicate = status.open("e21");
  status.back();
  respond();
  await Promise.all([first, duplicate]);
  assert.deepEqual(status.requests, ["e21"]);
  assert.deepEqual(status.replacements, []);
  assert.equal(status.location.hash, "#/collie");
});

test("a decision opened from a different route keeps the normal hash navigation", async () => {
  const status = decisionStatus();
  status.location.hash = "#/devices";
  await status.follow("e21");
  assert.equal(status.location.hash, "#/d/e21");
  assert.deepEqual(status.jumps, []);
});

test("following a worker dialog from chat still adds its session as a separate history entry", async () => {
  const status = decisionStatus({ pane: "w1:p1" });
  await status.follow("e21");
  assert.deepEqual(status.pushes, ["#/p/w1%3Ap1"]);
  assert.deepEqual(status.replacements, []);
});

test("a dialog deep link routes with the origin-bearing live payload in one probe", async () => {
  const live = { asking: true, sig: "raw-sig", approval: { origin: { entry: "e9", text: "original request" } } };
  let probes = 0;
  const status = decisionStatus({ pane: "w1:p1", ask: async () => { probes++; return live; } });
  await status.follow("e21");
  assert.equal(probes, 1);
  assert.deepEqual(status.pushes, ["#/p/w1%3Ap1"]);
  assert.equal(live.approval.origin.entry, "e9");
});

const unavailable = "暂时无法核对这个决策，请稍后重试";
const httpError = (status) => Object.assign(new Error(String(status)), { status });

test("transient decision lookup failures retain either kind of deep link", async () => {
  for (const id of ["e21", "pane/w1%3Ap1"]) {
    for (const decisionError of [httpError(502), httpError(503), new TypeError("offline")]) {
      const status = decisionStatus({ decisionError, ask: () => assert.fail("lookup failed before the pane probe") });
      await status.open(id);
      assert.equal(status.location.hash, "#/d/" + id);
      assert.deepEqual(status.replacements, []);
      assert.deepEqual(status.toasts, [unavailable]);
      assert.equal(status.bar.hidden, true);
    }
  }
});

test("a 404 entry falls back to chat with the missing decision message", async () => {
  const status = decisionStatus({ decisionError: httpError(404) });
  await status.open("e21");
  assert.deepEqual(status.replacements, ["#/collie"]);
  assert.deepEqual(status.toasts, ["找不到这个决策"]);
});

test("an unrecorded pane shows the settled banner only after its live check confirms no dialog", async () => {
  for (const asking of [true, false]) {
    const status = decisionStatus({ decisionError: httpError(404), ask: async () => ({ asking }) });
    await status.open("pane/w1%3Ap1");
    assert.deepEqual(status.replacements, ["#/p/w1%3Ap1"]);
    assert.deepEqual(status.toasts, []);
    assert.equal(status.bar.hidden, asking);
    if (!asking) assert.equal(status.message.textContent, "session · 已处理：在终端里答过了");
  }
});

test("a failed live dialog lookup keeps its link and leaves decision status unset", async () => {
  for (const source of [{ decisionError: httpError(404) }, { pane: "w1:p1" }]) {
    for (const error of [httpError(502), httpError(503), new TypeError("offline")]) {
      const status = decisionStatus({ ...source, ask: async () => { throw error; } });
      await status.open("pane/w1%3Ap1");
      assert.equal(status.location.hash, "#/d/pane/w1%3Ap1");
      assert.deepEqual(status.replacements, []);
      assert.deepEqual(status.toasts, [unavailable]);
      assert.equal(status.bar.hidden, true);
    }
  }
});

test("a missing live pane shows an ended banner for recorded and unrecorded dialogs", async () => {
  for (const [id, source, task] of [
    ["e21", { pane: "w1:p1" }, "worker · "],
    ["pane/w1%3Ap1", { decisionError: httpError(404) }, "session · "],
    ["pane/w2%3Ap1", { decisionError: httpError(404) }, ""],
  ]) {
    const status = decisionStatus({ ...source, ask: async () => { throw httpError(404); } });
    await status.open(id);
    assert.deepEqual(status.replacements, ["#/collie"]);
    assert.deepEqual(status.toasts, []);
    assert.equal(status.bar.hidden, false);
    assert.equal(status.message.textContent, task + "已处理：它已经结束了");
  }
});

test("repeated decision lookup errors replace the previous error toast", async () => {
  let decisionError = httpError(404);
  let askError = null;
  const status = decisionStatus({
    decisionError: () => decisionError,
    ask: async () => {
      if (askError) throw askError;
      return { asking: true };
    },
  });

  await status.open("e21");
  assert.deepEqual(status.activeToasts, ["找不到这个决策"]);

  await status.open("e21");
  assert.deepEqual(status.activeToasts, ["找不到这个决策"]);
  assert.equal(status.toasts.length, 2);

  decisionError = httpError(503);
  await status.open("e21");
  assert.deepEqual(status.activeToasts, [unavailable]);

  await status.open("e21");
  assert.deepEqual(status.activeToasts, [unavailable]);

  decisionError = httpError(404);
  askError = httpError(503);
  await status.open("pane/w1%3Ap1");
  assert.deepEqual(status.activeToasts, [unavailable]);

  askError = null;
  await status.open("e21");
  assert.deepEqual(status.activeToasts, ["找不到这个决策"]);
  assert.equal(status.toasts.length, 6);
});
