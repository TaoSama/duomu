import assert from "node:assert/strict";
import { test } from "node:test";
import vm from "node:vm";
import { readAppSource } from "./app-source.cjs";

const source = readAppSource();

function aliasFixture() {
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
    targetNow: () => ({ machine: "machine-a", kind: "claude", alias: "" }),
    $: (selector) => {
      assert.equal(selector, "#t-alias");
      return sel;
    },
    aliasKind: (kind) => kind,
    aliasesOfKind: (all) => all,
    keptAlias: (_all, _list, alias) => alias,
    aliasOpts: () => "",
    syncPick: () => picks.push("sync"),
    renderModelChips: () => picks.push("models"),
  };
  const start = source.indexOf("  let aliasSeq = 0;");
  const end = source.indexOf("  // The default model and effort", start);
  assert.ok(start >= 0 && end > start);
  vm.runInNewContext(`
    let signOutVersion = 0;
    let targetDefault = { kind: "claude", alias: "" };
    let target = { alias: undefined };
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

test("an alias response from the previous auth generation cannot render", async () => {
  await assertStaleResponseIgnored((f) => f.changeAuth());
});

test("an alias response cannot read defaults cleared in the same auth generation", async () => {
  await assertStaleResponseIgnored((f) => f.clearDefaults());
});
