import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const source = readFileSync(new URL("../../web/app-pane-thread-render.js", import.meta.url), "utf8");

function harness({ selectedInElement }) {
  const anchorNode = { name: "anchor" };
  const el = {
    id: "x-thread",
    contains: (node) => selectedInElement && node === anchorNode,
    _deferredThreadDraw: false,
    childElementCount: 0,
    innerHTML: "",
    dataset: {},
    querySelectorAll: () => [],
    addEventListener: () => {},
  };
  const selection = {
    isCollapsed: !selectedInElement,
    anchorNode: selectedInElement ? anchorNode : null,
  };
  let drawThread;
  const shared = {
    $: () => el, $$: () => [],
    nearBottom: () => true, t: (_k, _p, fallback) => fallback,
    workerAtPane: () => null,
    selectionWithin: (node) => !selection.isCollapsed && node === el && el.contains(selection.anchorNode),
  };
  vm.runInNewContext(source, {
    window: {
      duomuWorkerTurns: {},
      duomuHighlight: { createHighlighter: () => ({ detectCodeLang: () => "", highlightCode: () => "", HL_MAX_BYTES: 1, HL_MAX_LINES: 1 }) },
    },
    document: { querySelector: () => null, addEventListener: () => {} },
    duomuApp: { register(init) { const m = init(shared); drawThread = m.next().value.drawThread; m.next(); } },
  });
  return { drawThread: (...args) => drawThread(...args), el };
}

test("drawThread defers while a selection lives inside the thread", () => {
  const h = harness({ selectedInElement: true });
  h.drawThread([{ kind: "assistant", text: "x" }], h.el, "empty");
  assert.equal(h.el._deferredThreadDraw, true);
  // The gate returns before the normal render prologue runs.
  assert.equal(h.el._anchored, undefined);
  assert.equal(h.el.innerHTML, "");
});

test("drawThread proceeds and clears the deferred flag when nothing is selected", () => {
  const h = harness({ selectedInElement: false });
  h.drawThread([], h.el, "empty");
  assert.equal(h.el._deferredThreadDraw, false);
  assert.notEqual(h.el.innerHTML, "");
});
