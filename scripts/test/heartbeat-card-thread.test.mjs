import { readFileSync } from "node:fs";
import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "node:vm";

import { readAppSource } from "./app-source.cjs";

// Load the real support modules the heartbeat branch composes, mirroring
// worker-turn-files.test.mjs's sandbox.
const window = {
  duomuMarkdown: {
    esc: (v) => String(v).replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;"),
    unesc: (s) => s.replace(/&(amp|lt|gt|quot|#39);/g, (m) => ({ "&amp;": "&", "&lt;": "<", "&gt;": ">", "&quot;": '"', "&#39;": "'" }[m])),
  },
};
const context = vm.createContext({ window, URL, console });
for (const file of ["markdown.js", "rich-content.js", "icons.js", "highlight.js", "worker-turn-files.js", "heartbeat-card.js"]) {
  vm.runInContext(readFileSync(new URL("../../web/" + file, import.meta.url), "utf8"), context);
}

const app = readAppSource();
const drawThreadAt = app.indexOf("  function drawThread(");
const drawFallbackAt = app.indexOf("\n  function drawFallback(", drawThreadAt);
assert.ok(drawThreadAt >= 0 && drawFallbackAt > drawThreadAt);

const envelope = (message) =>
  `<heartbeat>\n  <automation_id>demo</automation_id>\n  <decision>NOTIFY</decision>\n  <message>${message}</message>\n</heartbeat>`;

function render(messages, { managed = false } = {}) {
  const workerTurns = window.duomuWorkerTurns;
  const ctx = {
    window,
    $$: () => [],
    nearBottom: () => false,
    stick: () => {},
    esc: (v) => v ?? "",
    prefs: { fold: () => true },
    userText: (t) => t,
    md: (t) => `<p>${t}</p>`,
    took: () => "7m 0s",
    ICON_STEPS: "",
    ICON_MORE: "",
    current: "pane-1",
    workerAtPane: () => (managed ? { status: "idle" } : null),
    find: () => ({ status: "idle" }),
    drawWorkerPlan: () => {},
    syncWorkerStep: () => {},
    rememberRow: () => {},
    $: () => ({}),
    retryNoticeKind: (m) => workerTurns.retryKind(m),
    isRealUserTurn: (m) => workerTurns.isRealUserTurn(m),
    isTurnBoundary: (m) => workerTurns.isTurnBoundary(m),
  };
  vm.runInNewContext(app.slice(drawThreadAt, drawFallbackAt), ctx);
  const el = {
    id: "thread", childElementCount: 0, children: [], lastElementChild: null,
    addEventListener() {}, querySelector: () => null,
  };
  ctx.drawThread(messages, el);
  return el.innerHTML;
}

test("a managed worker's heartbeat final answer gets worker-turn-answer (P1-4)", () => {
  const hb = { kind: "assistant", text: envelope("done"), turn_ms: 1000 };
  const html = render([{ kind: "user", text: "run" }, hb], { managed: true });
  assert.match(html, /class="msg assistant session-markdown worker-turn-answer"/);
  assert.match(html, /class="hb-card" data-decision="NOTIFY"/);
});

test("a managed heartbeat without a turn boundary keeps the ordinary assistant class", () => {
  const hb = { kind: "assistant", text: envelope("progress") };
  const html = render([hb], { managed: true });
  assert.doesNotMatch(html, /worker-turn-answer/);
  assert.match(html, /class="msg assistant session-markdown"/);
});

test("an external (unmanaged) heartbeat never gets worker-turn-answer", () => {
  const hb = { kind: "assistant", text: envelope("seen"), turn_done: true };
  const html = render([hb], { managed: false });
  assert.doesNotMatch(html, /worker-turn-answer/);
  assert.match(html, /class="msg assistant session-markdown"/);
});

test("a malformed envelope in a managed thread falls back to ordinary markdown", () => {
  const html = render([{ kind: "assistant", text: "not an envelope", turn_ms: 500 }], { managed: true });
  assert.match(html, /worker-turn-answer/);
  assert.doesNotMatch(html, /hb-card/);
});
