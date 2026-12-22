import { modelEffortHelpers, readAppSource } from "./app-source.cjs";
import assert from "node:assert/strict";
import { test } from "node:test";
import { runInNewContext } from "node:vm";

const app = readAppSource();
const start = app.indexOf("  const modelInfo =");
const end = app.indexOf("  // Model display names", start);
assert.ok(start >= 0 && end > start);

test("picker catalog expires failures, retains good options, and retries on the same machine", async () => {
  const calls = [];
  let now = 0;
  const modelsFor = runInNewContext(app.slice(start, end) + "\nmodelsFor", {
    URLSearchParams, Date: { now: () => now },
    shortKind: (kind) => kind === "antigravity" ? "agy" : kind,
    AGENT_KINDS: [], learnModels: (info) => info,
    api(path) {
      return new Promise((resolve, reject) => calls.push({ url: new URL(path, "https://collie.example"), resolve, reject }));
    },
  });

  const first = modelsFor("antigravity", "a");
  assert.equal(modelsFor("agy", "a"), first);
  calls[0].resolve({ models: [] });
  assert.equal((await first).stale, true);
  assert.equal((await modelsFor("agy", "a")).models.length, 0);
  assert.equal(calls.length, 1);

  now += 16_000;
  const ordinary = modelsFor("agy", "a");
  const refresh = modelsFor("agy", "a", true);
  assert.equal(modelsFor("agy", "a", true), refresh);
  assert.equal(calls[2].url.searchParams.get("refresh"), "1");
  assert.equal(calls[2].url.searchParams.get("machine"), "a");
  calls[1].resolve({ models: [] });
  calls[2].resolve({ models: [{ id: "available" }] });
  assert.equal((await refresh).models[0].id, "available");
  assert.equal((await ordinary).models[0].id, "available");

  const retry = modelsFor("agy", "a", true);
  calls[3].resolve({ models: [] });
  const fallback = await retry;
  assert.equal(fallback.models[0].id, "available");
  assert.equal(fallback.stale, true);
  assert.equal(fallback.cached, true);

  const failure = new Error("temporary model endpoint failure");
  const transport = modelsFor("agy", "a", true);
  calls[4].reject(failure);
  assert.equal((await transport).error, failure);
  assert.equal((await transport).models[0].id, "available");

  const other = modelsFor("agy", "b");
  calls[5].reject(failure);
  assert.equal((await other).error, failure);
  assert.equal((await other).models.length, 0);

  const recovered = modelsFor("agy", "b", true);
  assert.equal(calls[6].url.searchParams.get("refresh"), "1");
  calls[6].resolve({ models: [{ id: "different" }] });
  assert.equal((await recovered).error, undefined);
  assert.equal((await recovered).models[0].id, "different");
});

test("session model retry updates both picker buttons when their lock states stay the same", async () => {
  const nodes = Object.fromEntries(["#p-kind", "#p-alias", "#p-model", "#p-effort"].map((id) => [id, { button: {} }]));
  const sessionStart = app.indexOf("  let sess = null");
  const sessionEnd = app.indexOf("  async function switchSession", sessionStart);
  assert.ok(sessionStart >= 0 && sessionEnd > sessionStart);
  const render = runInNewContext(modelEffortHelpers(app) + app.slice(sessionStart, sessionEnd) + "\nrenderSessionChips", {
    $: (id) => nodes[id],
    syncPick: (sel) => Object.assign(sel.button, { value: sel.value, hidden: sel.hidden }),
    isWorker: () => false,
    isLocalRouter: () => false,
    hubOf: () => "",
    shortKind: (kind) => kind,
    AGENT_KINDS: [["codex"]],
    GLYPHS: {},
    KIND_LABEL: {},
    modelGen: 0,
    EFFORT_LABEL: {},
    modelName: (model) => model,
    esc: (value) => value,
    setModelRetry: (sel, info, load) => { sel._modelRetry = info?.stale ? { load } : null; },
    modelsFor: (kind, machine, refresh) => refresh
      ? { default: "new-model", default_effort: "high", models: [{ id: "new-model", efforts: ["high"] }] }
      : { default: "old-model", models: [{ id: "old-model", efforts: [] }], stale: true, cached: true },
    agentVersions: () => ({ codex: "0.167.0" }),
    cmpVer: () => 1,
    CODEX_INLINE_MODEL: "0.164",
    effortsOf: (info, model) => model.efforts,
    find: () => ({ status: "idle" }),
    SWITCH_OK: new Set(["idle"]),
  });
  const model = nodes["#p-model"], effort = nodes["#p-effort"];
  await render({ pane_id: "pane", kind: "codex", is_agent: true, run: ["", "high"] });
  assert.equal(model.button.value, "old-model");
  assert.equal(effort.button.hidden, true);
  const titles = [model.title, effort.title];

  await model._modelRetry.load();
  assert.deepEqual([model.title, effort.title], titles);
  assert.equal(model.button.value, "new-model");
  assert.equal(effort.button.value, "high");
  assert.equal(effort.button.hidden, false);
});
