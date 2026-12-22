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
    EFFORT_LABEL: { low: "低", medium: "中", high: "高", persistent: "持续" },
    esc: String,
    syncPick() {},
  };
  const fill = vm.runInNewContext(helpers + "\nObject.assign(shared, { effortsOf, modelOption, defaultEffortOf });\n" + render + "\nfillLaunchEfforts", { shared });
  const info = {
    default: "gpt-6.3-astra",
    default_effort: "persistent",
    efforts: ["low", "persistent"],
    models: [
      { id: "gpt-6.3-astra", efforts: ["low", "persistent"] },
      { id: "gpt-6.2-sol", efforts: ["low", "medium", "high"], default_effort: "medium" },
    ],
  };
  fill(info, "persistent", "gpt-6.2-sol");
  assert.match(select.innerHTML, /默认（中）/);
  assert.deepEqual([...select.innerHTML.matchAll(/value="([^"]*)"/g)].map((m) => m[1]), ["", "low", "medium", "high"]);
  assert.equal(select.value, "");

  fill(info, "persistent", "");
  assert.match(select.innerHTML, /默认（持续）/);
  assert.equal(select.value, "persistent");
});
