package duomu

import "testing"

// Every place a model shows uses its display name, learnt from the agents'
// model lists; an id no list names shows as it is.
func TestWebModelNames(t *testing.T) {
	runAppJS(t, `
const { modelName, learnModels, aliasPins, followAlias } = loadApp(
  "modelName, learnModels, aliasPins, followAlias", {}, { "app-model-pickers.js": ["learnModels"] },
);
const eq = (id, want) => assert.equal(modelName(id), want, id);

eq("claude-opus-5-5[1m]", "Opus 5.5");
eq("claude-fable-5-1", "Fable 5.1");
eq("claude-opus-5", "Opus 5");
eq("claude-haiku-4-5-20251001", "Haiku 4.5");
eq("claude-opus-4-20250514", "Opus 4");
eq("fable", "Fable"); // no list says which Fable yet
eq("gpt-6.2-astra[1m]", "GPT-6.2 Astra"); // a Gemini or GPT id no list has: by its words
eq("gemini-4-neon-high[1m]", "Gemini 4 Neon High");
eq("gpt-5.5", "GPT-5.5");
eq("traex/gpt-5.5[1m]", "traex/gpt-5.5[1m]"); // a gateway's route stays visible
eq("openrouter/some-model", "openrouter/some-model");
eq("", "");

learnModels({ models: [
  { id: "fable", label: "Fable" },
  { id: "gpt-6.2-sol", label: "GPT-6.2 Sol" },
  { id: "claude-fable-5-1", label: "Claude Fable 5.1" },
  { id: "claude-fable-5" },
  { id: "claude-opus-4-6", label: "Claude Opus 4.6" },
  { id: "claude-opus-5-5", label: "Claude Opus 5.5" },
  { id: "gemini-3.8-flash-high", label: "Gemini 3.8 Flash High" },
]});
learnModels({ models: [{ id: "auto", label: "Auto (best for the task)" }, { id: "gemini-4-neon", label: "Gemini 4 Neon" }, { id: "gemini-4-hydrogen", label: "Gemini 4 Hydrogen" }] });

eq("fable", "Fable 5.1");          // a Claude alias: its family's newest
eq("fable[1m]", "Fable 5.1");
eq("opus", "Opus 5.5");
eq("sonnet", "Sonnet");            // no Sonnet listed anywhere
eq("gpt-6.2-sol", "GPT-6.2 Sol");
eq("gemini-3.8-flash-high[1m]", "Gemini 3.8 Flash High");
eq("gemini-4-neon", "Gemini 4 Neon");
eq("gemini-4-hydrogen", "Gemini 4 Hydrogen");
eq("gemini-4-neon-high[1m]", "Gemini 4 Neon High"); // a listed model at a level
eq("gemini-4-hydrogen-xhigh", "Gemini 4 Hydrogen Xhigh");
eq("claude-fable-5-2[1m]", "Fable 5.2"); // newer than any list
eq("auto", "Auto (best for the task)"); // another agent's lowercase id keeps its label
eq("seed-unknown[1m]", "seed-unknown[1m]");

assert.equal(JSON.stringify(aliasPins({ model: "fable[1m]", effort: "high" })), JSON.stringify(["Fable 5.1", "高"]));
assert.equal(JSON.stringify(aliasPins({ model: "", effort: "" })), JSON.stringify(["", ""]));
assert.equal(JSON.stringify(aliasPins({ model: "", runs: "claude-opus-5-5[1m]", effort: "" })), JSON.stringify(["Opus 5.5", ""]));

// An alias's model picker shows the model it runs and can't be changed.
const sel = () => ({ disabled: false, title: "", value: "x" });
const shown = (s) => /data-short="([^"]*)"/.exec(s.innerHTML)[1];
let s = sel();
assert.equal(followAlias(s, { name: "ccx", model: "sonnet", runs: "claude-opus-5-5[1m]" }), true);
assert.equal(shown(s), "Opus 5.5");
assert.ok(s.disabled && s.value === "" && !s.innerHTML.includes("跟随"), s.innerHTML);
s = sel();
followAlias(s, { name: "ccf", model: "fable[1m]" }); // an older computer: what it pins
assert.equal(shown(s), "Fable 5.1");
s = sel();
followAlias(s, { name: "ag" }, { default: "gemini-4-neon" }); // nothing known: the agent's default
assert.equal(shown(s), "Gemini 4 Neon");
s = sel();
followAlias(s, { name: "gone" }, {});
assert.equal(shown(s), "默认模型");
s = sel();
assert.equal(followAlias(s, null), false);
assert.equal(s.disabled, false);
console.log("MODEL_NAMES_OK");
`, "MODEL_NAMES_OK")
}

func TestWebRouterModelUsesItsLauncherAlias(t *testing.T) {
	runAppJS(t, `
async function check() {
  const kind = "antigravity", machine = "remote";
  const { renderRouterModel, ctx } = loadApp("renderRouterModel", {
    fetch: async (path) => {
      const data = path === "/api/super/aliases" ? { machines: [
        { id: "", aliases: [{ name: "agy-neon", model: "gemini-4-hydrogen" }] },
        { id: machine, aliases: [{ name: "agy-neon", model: "gemini-4-neon", effort: "high" }] },
      ] } : { models: [], default: "gemini-4-hydrogen", default_effort: "low" };
      return { ok: true, headers: { get: () => null }, json: async () => data };
    },
  });
  const label = {}, apply = {};
  ctx.document.querySelector = (sel) => ({ "#router-model": label, "#router-apply": apply })[sel];
  const router = { kind, machine, alias: "agy-neon" };
  await renderRouterModel(router);
  assert.equal(label.innerHTML, "Gemini 4 Neon · 思考 高");
  await renderRouterModel({ ...router, effort: "medium" });
  assert.equal(label.innerHTML, "Gemini 4 Neon · 思考 中");
  await renderRouterModel({ ...router, model: "gemini-4-hydrogen", effort: "xhigh" });
  assert.equal(label.innerHTML, "Gemini 4 Hydrogen · 思考 很高");
  await renderRouterModel({ ...router, alias: "unreported" });
  assert.equal(label.innerHTML, "");
  await renderRouterModel({ kind, machine });
  assert.equal(label.innerHTML, "Gemini 4 Hydrogen（默认） · 思考 低（默认）");
  console.log("ROUTER_MODEL_OK");
}
check().catch((err) => { console.error(err); process.exitCode = 1; });
`, "ROUTER_MODEL_OK")
}

func TestWebRunningRouterDoesNotFabricateDefaultEffort(t *testing.T) {
	runAppJS(t, `
async function check() {
  const { renderRouterModel, ctx } = loadApp("renderRouterModel", {
    fetch: async () => ({
      ok: true,
      headers: { get: () => null },
      json: async () => ({
        kind: "codex",
        default: "fixture",
        default_effort: "high",
        models: [{ id: "fixture", default_effort: "high", efforts: ["low", "medium", "high"] }],
      }),
    }),
  });
  const label = {}, apply = {};
  ctx.document.querySelector = (sel) => ({ "#router-model": label, "#router-apply": apply })[sel];
  await renderRouterModel({ kind: "codex", alive: true, model: "fixture", effort: "" });
  assert.equal(label.innerHTML, "Fixture");
  await renderRouterModel({ kind: "codex", alive: true, model: "fixture", effort: "low" });
  assert.equal(label.innerHTML, "Fixture · 思考 低");
  await renderRouterModel({ kind: "codex", alive: false, model: "fixture", effort: "" });
  assert.equal(label.innerHTML, "Fixture · 思考 高（默认）");
  console.log("RUNNING_ROUTER_OK");
}
check().catch((err) => { console.error(err); process.exitCode = 1; });
`, "RUNNING_ROUTER_OK")
}

func TestWebRunningRouterAliasEditDoesNotMutateEffort(t *testing.T) {
	runAppJS(t, `
async function check() {
  let currentAliasEffort = "low";
  const { renderRouterModel, ctx } = loadApp("renderRouterModel", {
    fetch: async (path) => {
      const data = path.startsWith("/api/super/aliases")
        ? { machines: [{ id: "", aliases: [{ name: "wrapper", kind: "codex", model: "fixture", effort: currentAliasEffort }] }] }
        : { kind: "codex", default: "fixture", models: [{ id: "fixture", efforts: ["low", "medium", "high"] }] };
      return { ok: true, headers: { get: () => null }, json: async () => data };
    },
  });
  const label = {}, apply = {};
  ctx.document.querySelector = (sel) => ({ "#router-model": label, "#router-apply": apply })[sel];
  await renderRouterModel({ kind: "codex", alive: true, model: "fixture", effort: "", alias: "wrapper" });
  assert.equal(label.innerHTML, "Fixture");
  currentAliasEffort = "high";
  label._key = "";
  await renderRouterModel({ kind: "codex", alive: true, model: "fixture", effort: "", alias: "wrapper" });
  assert.equal(label.innerHTML, "Fixture");
  await renderRouterModel({ kind: "codex", alive: true, model: "fixture", effort: "medium", alias: "wrapper" });
  assert.equal(label.innerHTML, "Fixture · 思考 中");
  await renderRouterModel({ kind: "codex", alive: false, model: "", effort: "", alias: "wrapper" });
  assert.equal(label.innerHTML, "Fixture · 思考 高");
  console.log("RUNNING_ROUTER_ALIAS_OK");
}
check().catch((err) => { console.error(err); process.exitCode = 1; });
`, "RUNNING_ROUTER_ALIAS_OK")
}
