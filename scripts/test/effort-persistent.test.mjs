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
