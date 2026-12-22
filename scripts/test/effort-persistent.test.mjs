import { modelEffortHelpers } from "./app-source.cjs";
import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import vm from "node:vm";

const WEB = path.resolve(import.meta.dirname, "../../web");
const read = (f) => fs.readFileSync(path.join(WEB, f), "utf8");

test("the persistent thinking level reads 持续 / Persistent", () => {
  const pickers = read("app-model-pickers.js");
  const zh = vm.runInNewContext("(" + /const EFFORT_LABEL_ZH = (\{[^}]*\})/.exec(pickers)[1] + ")");
  assert.equal(zh.persistent, "持续");
  assert.match(read("i18n-sessions.js"), /"effort\.persistent": \["持续", "Persistent"\]/);
});

test("a listed model at the persistent level keeps the model's name", () => {
  const pickers = read("app-model-pickers.js");
  const level = vm.runInNewContext(/const MODEL_LEVEL = (\/[^\n]*?\/),/.exec(pickers)[1]);
  assert.deepEqual([...level.exec("gpt-6.3-astra-persistent").slice(1)], ["gpt-6.3-astra", "persistent"]);
});

test("only a model that lists persistent offers it in the demo catalog", () => {
  const pickers = read("app-model-pickers.js");
  const effortsOf = vm.runInNewContext(/const effortsOf = ([^;]+);/.exec(pickers)[1]);
  const demo = fs.readFileSync(path.resolve(import.meta.dirname, "../demo/demo.js"), "utf8");
  const codex = vm.runInNewContext("(" + /^ {4}codex: (\{ models: .*\}),$/m.exec(demo)[1] + ")");
  const offers = (id) => effortsOf(codex, codex.models.find((m) => m.id === id)).includes("persistent");
  assert.equal(offers("gpt-6.3-astra"), true);
  for (const id of [undefined, codex.default, "gpt-6.1-mini"]) assert.equal(offers(id), false, String(id));
});

test("launcher shows the selected model's actual default and only its declared levels", () => {
  const pickers = read("app-model-pickers.js");
  const launcher = read("app-launcher.js");
  const efforts = /const effortsOf = [^;]+;/.exec(pickers)[0];
  const helpers = efforts + "\n" + modelEffortHelpers(pickers);
  const render = launcher.slice(launcher.indexOf("  function fillLaunchEfforts"), launcher.indexOf('  (0, shared.$)("#l-model").addEventListener'));
  const select = { innerHTML: "", value: "" };
  const shared = {
    $: () => select,
    EFFORT_LABEL: { low: "低", medium: "中", high: "高", xhigh: "很高", persistent: "持续" },
    esc: String,
    syncPick() {},
  };
  const fill = vm.runInNewContext(helpers + "\nObject.assign(shared, { effortsOf, modelOption, defaultEffortOf, aliasUsesOtherCodexConfig: typeof aliasUsesOtherCodexConfig === 'function' ? aliasUsesOtherCodexConfig : () => false });\n" + render + "\nfillLaunchEfforts", { shared });
  const info = {
    kind: "codex",
    default: "gpt-6.3-astra",
    default_effort: "persistent",
    efforts: ["low", "persistent"],
    models: [
      { id: "gpt-6.3-astra", efforts: ["low", "persistent"] },
      { id: "gpt-6.2-sol", efforts: ["low", "medium", "high"], default_effort: "low" },
    ],
  };
  fill(info, "persistent", "gpt-6.2-sol");
  assert.match(select.innerHTML, /默认（中）/);
  assert.deepEqual([...select.innerHTML.matchAll(/value="([^"]*)"/g)].map((m) => m[1]), ["", "low", "medium", "high"]);
  assert.equal(select.value, "");

  fill(info, "persistent", "");
  assert.match(select.innerHTML, /默认（持续）/);
  assert.equal(select.value, "persistent");

  // Custom Codex profile alias leaves effort to the profile instead of showing medium.
  fill(info, "", "gpt-6.2-sol", "", { kind: "codex", model: "gpt-6.2-sol", args: ["-p", "tuned", "-m", "gpt-6.2-sol"] });
  assert.match(select.innerHTML, /默认（继承 profile）/);
  assert.doesNotMatch(select.innerHTML, /默认（中）/);
  assert.equal(select.value, "");

  const claude = {
    kind: "claude",
    default: "sonnet[1m]",
    models: [
      { id: "sonnet", efforts: ["low", "medium", "high"], default_effort: "low" },
      { id: "sonnet[1m]", efforts: ["xhigh"], default_effort: "low" },
    ],
  };
  fill(claude, "medium", "");
  assert.match(select.innerHTML, /默认（很高）/);
  assert.deepEqual([...select.innerHTML.matchAll(/value="([^"]*)"/g)].map((m) => m[1]), ["", "xhigh"]);
  assert.equal(select.value, "");
  fill(claude, "", "sonnet");
  assert.match(select.innerHTML, /默认（低）/);
  assert.deepEqual([...select.innerHTML.matchAll(/value="([^"]*)"/g)].map((m) => m[1]), ["", "low", "medium", "high"]);
});


test("catalog effort labels align with launch default policy and preserve existing sessions", () => {
  const ctx = vm.runInNewContext(modelEffortHelpers(read("app-model-pickers.js")) + "\n({ defaultEffortOf, observedEffortOf: typeof observedEffortOf === 'function' ? observedEffortOf : null })");
  const getDefault = ctx.defaultEffortOf;
  const opus = { id: "opus", efforts: ["low", "medium", "high"] };
  const flash = { id: "gemini-3.8-flash", efforts: ["low", "medium"], default_effort: "medium" };
  const hydrogen = { id: "gemini-4-hydrogen", efforts: ["low", "high", "xhigh"] };
  const agy = { kind: "agy", default: flash.id, default_effort: "medium" };
  // P1 #1: known capabilities with no user config resolve to medium or closest higher.
  assert.equal(getDefault({ kind: "claude" }, opus), "medium");
  assert.equal(getDefault({ kind: "claude", default_effort: "max" }, opus), "medium");
  assert.equal(getDefault({ kind: "claude", default_effort: "max" }, { id: "low-high", efforts: ["low", "high"] }), "high");
  // P1 #2: Claude per-model user setting wins over incompatible global and default medium.
  assert.equal(getDefault({ kind: "claude", default_effort: "max" }, { id: "sonnet", efforts: ["low", "medium", "high"], default_effort: "low" }), "low");
  assert.equal(getDefault({ kind: "claude" }, { id: "sonnet", efforts: ["low", "medium", "high"], default_effort: "low" }), "low");
  // P1 #1: AGY cross-model resolves closest supported effort; default model keeps settings effort; no-effort stays empty.
  assert.equal(getDefault(agy, hydrogen), "high");
  assert.equal(getDefault(agy, { id: "claude-sonnet-4-6", efforts: [] }), "");
  assert.equal(getDefault(agy, undefined), "");
  assert.equal(getDefault(agy, flash), "medium");
  // P1 #1 & #3: Codex without global effort resolves medium/closest even for high, empty, none, or minimal catalog defaults.
  assert.equal(getDefault({ kind: "codex" }, { ...opus, default_effort: "high" }), "medium");
  assert.equal(getDefault({ kind: "codex" }, { ...opus, default_effort: "low" }), "medium");
  assert.equal(getDefault({ kind: "codex" }, { id: "low-high", efforts: ["low", "high"], default_effort: "none" }), "high");
  assert.equal(getDefault({ kind: "codex" }, { id: "low-high", efforts: ["low", "high"], default_effort: "minimal" }), "high");
  assert.equal(getDefault({ kind: "codex", default: "gpt-6.3-astra", default_effort: "persistent" }, { id: "gpt-6.2-sol", efforts: ["low", "medium", "high", "xhigh", "max", "ultra"], default_effort: "low" }), "medium");
  assert.equal(getDefault({ kind: "codex", default_effort: "persistent" }, { id: "no-medium", efforts: ["low", "high", "xhigh"], default_effort: "low" }), "high");
  assert.equal(getDefault({ kind: "codex", default_effort: "persistent" }, { id: "min-low", efforts: ["minimal", "low"] }), "low");
  assert.equal(getDefault({ kind: "codex" }, opus, "persistent"), "medium");
  // P1 #5: custom Codex profile / CODEX_HOME alias does not fabricate medium; existing sessions keep unknown when unobserved.
  assert.equal(getDefault({ kind: "codex" }, { ...opus, default_effort: "low" }, "", { kind: "codex", args: ["-p", "tuned"] }), "");
  assert.equal(getDefault({ kind: "codex" }, { ...opus, default_effort: "low" }, "", { kind: "codex", env: ["CODEX_HOME"] }), "");
  assert.equal(typeof ctx.observedEffortOf, "function");
  assert.equal(ctx.observedEffortOf(""), "");
  assert.equal(ctx.observedEffortOf("high"), "high");
  assert.equal(ctx.observedEffortOf({ kind: "codex", default_effort: "high" }, opus), "");
  assert.equal(ctx.observedEffortOf({ kind: "codex", default_effort: "" }, { ...opus, default_effort: "low" }), "");
  assert.equal(ctx.observedEffortOf({ kind: "codex", default_effort: "persistent" }, { ...opus, default_effort: "low" }), "");
  assert.equal(getDefault({ kind: "claude" }, opus, "", { kind: "claude", env: ["CLAUDE_CONFIG_DIR"] }), "");
  assert.equal(getDefault(agy, hydrogen, "", { kind: "agy", args: ["--settings", '{"model":"Gemini Fixture (Low)"}'] }), "");
});
