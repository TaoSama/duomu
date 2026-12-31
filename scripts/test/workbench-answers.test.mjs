import assert from "node:assert/strict";
import { webcrypto } from "node:crypto";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const storageKey = "duomu.workbench.asks";
const settle = () => new Promise(setImmediate);

function harness(api, storage = new Map()) {
  let now = new Date("2026-12-01T00:00:00Z").getTime(), timerID = 0;
  const timers = new Map(), nodes = new Map();
  function element() {
    const selectors = new Map();
    return {
      children: [], html: [], textContent: "", scrollHeight: 0, scrollTop: 0, clientHeight: 100,
      append(node) { this.children.push(node); node.parent = this; },
      replaceChildren() { this.children = []; },
      remove() { this.parent.children = this.parent.children.filter((node) => node !== this); },
      get lastElementChild() { return this.children.at(-1); },
      insertAdjacentHTML(_where, html) { this.html.push(html); this.append(element()); },
      scrollIntoView() {},
      querySelector(selector) {
        if (!selectors.has(selector)) selectors.set(selector, element());
        return selectors.get(selector);
      },
    };
  }
  const $ = (selector) => {
    if (!nodes.has(selector)) nodes.set(selector, element());
    return nodes.get(selector);
  };
  const context = vm.createContext({
    crypto: webcrypto, console, document: { createElement: element },
    Date: class extends Date { static now() { return now; } },
    setTimeout(fn) { timers.set(++timerID, fn); return timerID; },
    clearTimeout(id) { timers.delete(id); },
    window: { sessionStorage: {
      getItem: (key) => storage.get(key), setItem: (key, value) => storage.set(key, value),
      removeItem: (key) => storage.delete(key),
    } },
  });
  for (const file of ["markdown.js", "rich-content.js", "workbench-tools.js"]) {
    vm.runInContext(readFileSync(new URL(`../../web/${file}`, import.meta.url), "utf8"), context);
  }
  const { duomuWorkbenchTools, duomuMarkdown } = context.window;
  const answers = duomuWorkbenchTools.mountAnswers({ api, $, esc: duomuMarkdown.esc });
  return { answers, storage, timers, turnNodes: () => $("#wb-assistant-turns").children,
    async poll(ms = 0) {
      now += ms;
      const current = [...timers.values()];
      timers.clear();
      for (const fn of current) fn();
      await settle();
    },
  };
}

test("workbench answers use explicit private submission and append late, safe replies only once", async () => {
  const starts = [], reads = [];
  const delivered = "2026-12-01T00:00:00Z";
  const questions = new Map([["qa", "问题 A"], ["qb", "问题 B"]]);
  const states = new Map([["qa", { state: "delivered", delivered_at: delivered, waited_ms: 89_999, replies: [], next: 0 }],
    ["qb", { state: "offline", replies: [], next: 0 }]]);
  const ui = harness(async (path, { body, signal }) => {
    if (body) {
      starts.push([path, body]);
      return { id: body.module ? "qa" : "qb", state: "queued" };
    }
    const [, id] = /\/asks\/(\w+)\?after=(\d+)$/.exec(path);
    reads.push([path, signal]);
    return { question: questions.get(id), ...states.get(id) };
  });
  const life = new AbortController();
  const opened = ui.answers.open("books", life.signal);
  assert.equal(starts.length, 0);
  assert.equal(reads.length, 0);
  await ui.answers.submit(opened, "问题 A", "books", "摘要 A");
  await ui.answers.submit(opened, "问题 B", null);
  await settle();
  assert.deepEqual(starts.map(([path, body]) => [path, body.question, body.module, body.summary]), [
    ["/api/wb/asks", "问题 A", "books", "摘要 A"], ["/api/wb/asks", "问题 B", undefined, undefined],
  ]);
  assert.match(starts[0][1].client_id, /^[a-f0-9]{32}$/);
  assert.notEqual(starts[0][1].client_id, starts[1][1].client_id);
  assert.equal(ui.storage.get(storageKey), '[["books",["qa","qb"]]]');
  const [a, b] = ui.turnNodes();
  assert.match(a.innerHTML, /class="say wb-ask-status" role="status"><span class="avatar"><img src="icon\.svg"/);
  assert.equal(a.querySelector(".wb-ask-status .msg.assistant").textContent, "已交给 Duomu，等待回答…");
  assert.equal(b.querySelector(".wb-ask-status .msg.assistant").textContent, "Duomu 当前离线，已排队");
  await ui.poll(24 * 60 * 60 * 1000);
  assert.equal(a.querySelector(".wb-ask-status .msg.assistant").textContent, "已交给 Duomu，等待回答…");
  states.get("qa").waited_ms = 90_000;
  await ui.poll();
  assert.equal(a.querySelector(".wb-ask-status .msg.assistant").textContent, "暂未收到回复");
  assert.match(b.querySelector(".wb-ask-status .msg.assistant").textContent, /离线/);
  states.set("qa", { state: "delivered", delivered_at: delivered, waited_ms: 90_000, next: 2, replies: [
    { seq: 2, text: "**第二条** ![外部图](https://example.invalid/a.png)" },
    { seq: 1, text: "第一条\n\n```js\n<script>x</script>\n```" },
  ] });
  await ui.poll();
  const replies = a.querySelector(".wb-ask-replies");
  assert.match(replies.html[0], /^<div class="say"><span class="avatar"><img /);
  assert.match(replies.html[1], /^<div class="say cont"><span class="avatar"><\/span>/);
  assert.match(replies.html[0], /第一条[\s\S]*&lt;script&gt;x/);
  assert.match(replies.html[1], /<strong>第二条<\/strong> 外部图/);
  assert.doesNotMatch(replies.html[1], /example\.invalid|\.msg-acts/);
  assert.equal(a.querySelector(".wb-ask-status").hidden, true);
  await ui.poll();
  assert.ok(reads.some(([path]) => path.endsWith("/qa?after=2")));
  assert.equal(replies.html.length, 2);
  assert.equal(b.querySelector(".wb-ask-replies").html.length, 0);
  life.abort();
  assert.equal(ui.timers.size, 0);
  assert.equal(ui.turnNodes().length, 0);
});

test("workbench answers explain failed delivery, unknown delivery, offline, and read failure", async () => {
  const storage = new Map([[storageKey, '[["books",["failed","unknown","offline","read"]]]']]);
  const states = { failed: "failed", unknown: "unknown", offline: "offline", read: "queued" };
  let readFails = true;
  const ui = harness(async (path) => {
    const [, id] = /\/asks\/(\w+)\?after=\d+$/.exec(path);
    if (id === "read" && readFails) throw Object.assign(new Error("unavailable"), { status: 503 });
    return { question: id, state: states[id], replies: [], next: 0 };
  }, storage);
  const life = new AbortController();
  ui.answers.open("books", life.signal);
  await settle();
  const labels = () => ui.turnNodes().map((turn) => turn.querySelector(".wb-ask-status .msg.assistant").textContent);
  assert.deepEqual(labels(), ["发送失败", "发送结果未确认", "Duomu 当前离线，已排队", "暂时无法读取回复…"]);
  assert.equal(ui.timers.size, 3);
  readFails = false;
  await ui.poll();
  assert.equal(labels()[3], "已排队，等待 Duomu 回答…");
  life.abort();
});

test("workbench answers cancel stale reads and clear unauthorized or signed-out references", async () => {
  const storage = new Map([[storageKey, '[["books",["qa"]],["other",["qb"]]]']]);
  let oldRead, readSignal;
  const ui = harness(async (path, { signal }) => {
    if (path.includes("/qa?")) return new Promise((resolve) => { oldRead = resolve; readSignal = signal; });
    throw Object.assign(new Error("forbidden"), { status: 403 });
  }, storage);
  const first = new AbortController(), second = new AbortController();
  ui.answers.open("books", first.signal);
  first.abort();
  assert.equal(readSignal.aborted, true);
  ui.answers.open("other", second.signal);
  oldRead({ question: "旧页", replies: [{ seq: 1, text: "旧页答案" }] });
  await settle();
  assert.equal(ui.turnNodes().length, 0);
  assert.equal(storage.get(storageKey), '[["books",["qa"]]]');
  ui.answers.clear();
  assert.equal(storage.has(storageKey), false);
  second.abort();
});

test("an uncertain ask only reuses its client ID after the user explicitly resubmits", async () => {
  const bodies = [];
  const ui = harness(async (_path, { body }) => {
    if (!body) return { question: "同一问题", state: "failed", replies: [] };
    bodies.push(body);
    if (bodies.length === 1) throw new TypeError("connection lost");
    return { id: "qa", state: "queued" };
  });
  const life = new AbortController();
  const opened = ui.answers.open("books", life.signal);
  await assert.rejects(ui.answers.submit(opened, "同一问题", "books", "首次摘要"), /发送结果未确认/);
  await ui.poll(100_000);
  assert.equal(bodies.length, 1);
  assert.equal(ui.storage.size, 0);
  await ui.answers.submit(opened, "同一问题", "books", "刷新后的摘要");
  assert.equal(bodies.length, 2);
  assert.equal(bodies[0], bodies[1]);
  assert.equal(ui.turnNodes().length, 1);
  life.abort();
});

test("a refused try between a lost answer and the next one keeps the client ID", async () => {
  const bodies = [];
  const ui = harness(async (_path, { body }) => {
    if (!body) return { question: "同一问题", state: "queued", replies: [] };
    bodies.push(body);
    if (bodies.length === 1) throw new TypeError("connection lost");
    if (bodies.length === 2) throw Object.assign(new Error("read-only here"), { status: 503, code: "ha_fenced" });
    return { id: "qa", state: "queued" };
  });
  const life = new AbortController();
  const opened = ui.answers.open("books", life.signal);
  await assert.rejects(ui.answers.submit(opened, "同一问题", null), /发送结果未确认/);
  await assert.rejects(ui.answers.submit(opened, "同一问题", null), /read-only here/);
  await ui.answers.submit(opened, "同一问题", null);
  assert.equal(new Set(bodies.map((b) => b.client_id)).size, 1);
  life.abort();
});
