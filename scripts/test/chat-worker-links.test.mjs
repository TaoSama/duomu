import { readAppFiles } from "./app-source.cjs";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const files = readAppFiles();
const at = (hour) => `2026-12-01T${String(hour).padStart(2, "0")}:00:00Z`;
const worker = { name: "build-site", kind: "codex", pane_id: "new-pane", session: "new-session", created_at: at(14), status: "working" };
const past = { name: worker.name, kind: "codex", session: "old-session", id: "old-history", worker_created_at: at(9), ended: at(12) };
const entry = (hour) => ({ role: "collie", text: "Progress on build-site.", at: at(hour) });

function fixture(workers, hist) {
  const shared = {
    sup: { workers }, hist, KIND_LABEL: {}, STATUS_LABEL: {}, fullTime: () => "",
    $: () => ({ addEventListener() {} }), imagesIn: () => "",
    workerLabel: (w) => w.name, workerStatus: (w) => w.status,
    liveWorkerPane: (w) => !w.ended && w,
  };
  const context = vm.createContext({
    window: {}, setInterval() {}, addEventListener() {}, document: { addEventListener() {} }, MutationObserver: class { observe() {} },
    duomuApp: { register(fn) {
      const module = fn(shared);
      Object.defineProperties(shared, Object.getOwnPropertyDescriptors(module.next().value));
      module.next();
    } },
  });
  for (const name of ["markdown.js", "rich-content.js"]) {
    vm.runInContext(readFileSync(new URL("../../web/" + name, import.meta.url), "utf8"), context);
  }
  shared.esc = context.window.duomuMarkdown.esc;
  shared.md = context.window.duomuMarkdown.createRenderer({});
  vm.runInContext(files.find(({ name }) => name === "app-memory-events-timers.js").source, context);
  vm.runInContext(files.find(({ name }) => name === "app-file-feedback-message-actions.js").source, context);
  const resolve = shared.chatWorkerLinks();
  return { resolve, render: (e) => shared.talkHTML(e, { workers: resolve(e) }) };
}

test("reused worker name links old and new message bodies to their respective sessions", () => {
  const { render, resolve } = fixture([worker], [past]);
  const old = entry(10);
  assert.match(render(old), /href="#\/h\/old-history"/);
  assert.match(render(entry(15)), /href="#\/p\/new-pane"/);
  assert.doesNotMatch(render(entry(8)), /chat-ref/);
  assert.doesNotMatch(render(entry(13)), /chat-ref/);
  assert.strictEqual(resolve(old), resolve(old));
});

test("legacy and ambiguous historical mentions stay plain without a matching instance", () => {
  const legacy = { ...past, worker_created_at: undefined };
  assert.doesNotMatch(fixture([worker], [legacy]).render(entry(10)), /chat-ref/);
  const other = { ...past, id: "other-history", session: "other-session" };
  assert.doesNotMatch(fixture([worker], [past, other]).render(entry(10)), /chat-ref/);
  assert.doesNotMatch(fixture([worker], [{ ...past, hub: "another-hub" }]).render(entry(10)), /chat-ref/);
  assert.match(fixture([{ ...worker, created_at: at(9), ended: true, session: past.session }], [legacy]).render(entry(10)), /href="#\/h\/old-history"/);
  assert.doesNotMatch(fixture([{ ...worker, ended: true, session: past.session }], [legacy]).render(entry(15)), /chat-ref/);
});

test("a Worker awaiting its session ID uses the recorded start, and a resumed pane wins over stale history", () => {
  const waiting = { ...worker, created_at: past.worker_created_at, session: "", pane_id: "" };
  assert.match(fixture([waiting], [past]).render(entry(13)), /href="#\/h\/old-history"/);
  assert.doesNotMatch(fixture([waiting], [{ ...past, worker_created_at: undefined }]).render(entry(10)), /chat-ref/);
  const resumed = { ...waiting, pane_id: worker.pane_id, session: worker.session };
  const shown = fixture([resumed], [past]).render(entry(10));
  assert.match(shown, /href="#\/p\/new-pane"/);
  assert.doesNotMatch(shown, /href="#\/h\/old-history"/);
});
