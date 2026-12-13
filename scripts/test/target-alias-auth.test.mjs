import assert from "node:assert/strict";
import { test } from "node:test";
import vm from "node:vm";
import { readAppSource } from "./app-source.cjs";

const source = readAppSource();

function aliasFixture({ target: t = { machine: "machine-a", kind: "claude", alias: "" }, pickedAlias } = {}) {
  let resolveAliases;
  const picks = [];
  const sel = {
    hidden: false,
    value: "",
    _html: null,
    _pick: { classList: { toggle() {} } },
  };
  const context = {
    aliasesOn: () => new Promise((resolve) => { resolveAliases = resolve; }),
    targetNow: () => t,
    $: (selector) => {
      assert.equal(selector, "#t-kind");
      return sel;
    },
    aliasKind: (kind) => kind,
    aliasesOfKind: (all, kind) => all.filter((a) => a.kind === kind),
    keptAlias: (_all, list, alias) => (list.some((a) => a.name === alias) ? alias : ""),
    machineChoices: () => [{ id: "machine-a", agents: ["claude", "codex"] }],
    AGENT_KINDS: [["claude", "Claude"], ["codex", "Codex"], ["agy", "Antigravity"]],
    KIND_LABEL: { claude: "claude", codex: "codex", agy: "antigravity" },
    esc: (v) => String(v),
    aliasSub: (a) => a.model || "",
    aliasRuns: (a) => a?.model || "",
    modelName: (id) => id,
    modelsFor: (kind) => Promise.resolve({ default: { claude: "Sonnet", codex: "GPT-6.2-Sol", agy: "" }[kind], models: kind === "codex" ? [{ id: "GPT-6.2-Sol" }, { id: "GPT-6.2-Mini" }] : [] }),
    setModelRetry: () => {},
    syncPick: () => picks.push("sync"),
    renderModelChips: () => picks.push("models"),
  };
  const start = source.indexOf("  let aliasSeq = 0;");
  const end = source.indexOf("  // The effort chip follows", start);
  assert.ok(start >= 0 && end > start);
  vm.runInNewContext(`
    let signOutVersion = 0;
    let targetDefault = { kind: "claude", alias: "", model: "", effort: "" };
    let target = { alias: ${JSON.stringify(pickedAlias)} };
    function settingsAuthVersion() { return signOutVersion; }
    ${source.slice(start, end)}
    this.render = renderAliasChip;
    this.changeAuth = () => { signOutVersion = 1; };
    this.clearDefaults = () => { targetDefault = null; };
  `, context);
  return {
    render: context.render,
    changeAuth: context.changeAuth,
    clearDefaults: context.clearDefaults,
    resolveAliases: (value) => resolveAliases(value),
    picks,
    sel,
  };
}

async function assertStaleResponseIgnored(invalidate) {
  const f = aliasFixture();
  const oldRender = f.render();
  invalidate(f);
  f.resolveAliases([{ name: "old-alias" }]);
  await oldRender;
  assert.deepEqual(f.picks, [], "the stale callback must not update models or the picker");
  assert.equal(f.sel._html, null);
}

test("the agent picker groups each agent's aliases and models under it", async () => {
  const f = aliasFixture({ target: { machine: "machine-a", kind: "codex", alias: "cx" } });
  const rendering = f.render();
  f.resolveAliases([{ name: "ccl5", kind: "claude", model: "Opus 5.5" }, { name: "cx", kind: "codex", model: "GPT-6.2-Sol" }]);
  await rendering;
  const html = f.sel._html;
  assert.match(html, /<optgroup label="Claude" data-glyph="claude"><option value="claude:a:ccl5"[^>]*data-sec="Alias"[^>]*>ccl5<\/option><option value="claude:m:"[^>]*data-short="claude · Sonnet"/);
  assert.match(html, /<optgroup label="Codex" data-glyph="codex" data-sub="cx · GPT-6.2-Sol">/, "the open agent's row says what is picked in it");
  assert.match(html, /<option value="codex:a:cx"[^>]*data-short="cx · GPT-6.2-Sol"[^>]* selected>cx<\/option>/);
  assert.match(html, /<option value="codex:m:GPT-6.2-Mini"[^>]*data-model="GPT-6.2-Mini"[^>]*data-sec="不用 alias"/);
  assert.match(html, /<optgroup label="Antigravity" data-glyph="agy" data-sub="[^"]+" disabled>/, "an agent that computer lacks stays listed but cannot be opened");
});

test("without an alias the picked model shows under the agent's name", async () => {
  const f = aliasFixture({ target: { machine: "machine-a", kind: "codex", alias: "", model: "GPT-6.2-Mini" } });
  const rendering = f.render();
  f.resolveAliases([{ name: "cx", kind: "codex" }]);
  await rendering;
  assert.match(f.sel._html, /<option value="codex:m:GPT-6.2-Mini"[^>]*data-short="codex · GPT-6.2-Mini"[^>]* selected>/);
  assert.doesNotMatch(f.sel._html, /value="codex:a:cx"[^>]* selected/);
});

test("an alias response from the previous auth generation cannot render", async () => {
  await assertStaleResponseIgnored((f) => f.changeAuth());
});

test("an alias response cannot read defaults cleared in the same auth generation", async () => {
  await assertStaleResponseIgnored((f) => f.clearDefaults());
});
