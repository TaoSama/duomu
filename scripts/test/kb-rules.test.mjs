import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");

function makeI18n() {
  const en = new Map();
  return {
    add(dict) { for (const [k, pair] of Object.entries(dict)) en.set(k, pair[1]); },
    t(key, vars, fallback) {
      const v = en.get(key) ?? fallback;
      if (typeof v === "string" && vars) return v.replace(/\{(\w+)\}/g, (_, m) => String(vars[m] ?? ""));
      return v;
    },
    isEn: () => true,
    applyDOM() {},
  };
}

function makeEl(id) {
  return {
    id, innerHTML: "", hidden: false, value: "", dataset: {},
    classList: { add() {}, remove() {}, toggle() {}, contains: () => false },
    attrs: {},
    setAttribute(k, v) { this.attrs[k] = String(v); },
    getAttribute(k) { return this.attrs[k] ?? null; },
    addEventListener() {}, append() {}, remove() {}, replaceWith() {},
    querySelector: () => null, querySelectorAll: () => [], focus() {}, closest: () => null,
    contains: () => true, isConnected: true,
  };
}

function rulesFixture({ schedule = setTimeout } = {}) {
  const calls = [];
  const hosts = new Map();
  const listeners = { click: [], change: [], keydown: [] };
  const shared = {
    sup: { kb: true, kb_status: "on" },
    autoTab: "kb",
    view: "auto",
    esc: String,
    ico: (name) => `<i data-ico="${name}"></i>`,
    $: (sel) => {
      const id = sel.replace(/[#.]/g, "");
      if (!hosts.has(id)) hosts.set(id, makeEl(id));
      return hosts.get(id);
    },
    $$: () => [],
    store: { get: () => null, set() {} },
    toast() {},
    ask: async () => true,
    location: { hash: "#/auto/kb/settings" },
    replaceHash() {},
  };
  const history = { state: {}, back() {} };
  const sandbox = {
    collieApp: { register: (fn) => { modules.push(fn); } },
    addEventListener() {},
    document: {
      addEventListener(type, fn) { (listeners[type] ||= []).push(fn); },
      createElement: () => makeEl("dynamic"), body: makeEl("body"),
    },
    globalThis: {},
    history,
    location: shared.location,
    window: {},
    structuredClone: (v) => JSON.parse(JSON.stringify(v)),
    setTimeout: schedule, clearTimeout, URLSearchParams,
  };
  const modules = [];
  sandbox.globalThis.CollieI18n = makeI18n();
  sandbox.window.collieI18n = sandbox.globalThis.CollieI18n;
  sandbox.window.collieIcons = { svg: shared.ico };
  for (const file of ["i18n-kb.js", "machines.js", "ext.js", "kb-map-layout.js"]) vm.runInNewContext(readWeb(file), sandbox);
  for (const file of ["app-kb.js", "app-kb-library.js", "app-kb-detail.js", "app-kb-map.js", "app-kb-map-panel.js", "app-kb-map-topics.js", "app-kb-settings.js", "app-kb-placement.js", "app-kb-settings-page.js"]) {
    vm.runInNewContext(readWeb(file), sandbox);
  }
  for (const fn of modules) {
    const gen = fn(shared);
    Object.defineProperties(shared, Object.getOwnPropertyDescriptors(gen.next().value));
    gen.next();
  }
  shared.api = async (path, opts) => {
    calls.push([path, opts]);
    if (path === "/api/super/kb/rules") {
      return { kb_rules: {
        version: 2,
        chat_layers: [["mentions", "mine"], ["dm"], ["group"], ["bot"], ["official"], ["muted"], ["collapsed"], ["done"]],
        doc_layers: [["mentions", "comment_mentions"], ["authored"], ["viewed"]],
        chat_rules: {
          mentions: { enabled: true, include_all: true }, mine: { enabled: true, context: 50 },
          dm: { enabled: true }, group: { enabled: false }, bot: { enabled: false },
          official: { enabled: false }, muted: { enabled: false }, collapsed: { enabled: false }, done: { enabled: false },
        },
        doc_rules: { mentions: { enabled: true }, comment_mentions: { enabled: true }, authored: { enabled: true }, viewed: { enabled: true } },
        overrides: [],
        retention: { text_days: 365, attachment_days: 30 },
      } };
    }
    if (path === "/api/super/kb/settings") {
      return { settings: { enabled: true, version: 1, auto_fade: true, provider_id: "", model: "" }, status: "on" };
    }
    return {};
  };
  const click = (button) => {
    const b = { setAttribute() {}, getAttribute: () => null, dataset: {}, ...button };
    const ev = { target: { closest: (sel) => (sel === "button" ? b : null) } };
    for (const fn of listeners.click) fn(ev);
    return b;
  };
  return { shared, calls, hosts, history, click };
}

test("the rules mount renders every layered rule and the retention inputs", async () => {
  const { shared, hosts } = rulesFixture();
  const mount = makeEl("kb-rules-mount");
  await shared.hydrateKBRules(mount);
  const html = mount.innerHTML;
  for (const name of ["mentions", "mine", "dm", "group", "bot", "official", "muted", "collapsed", "done"]) {
    assert.match(html, new RegExp(`data-kb-rule-switch="chat:${name}"`), `missing chat rule ${name}`);
  }
  for (const name of ["mentions", "comment_mentions", "authored", "viewed"]) {
    assert.match(html, new RegExp(`data-kb-rule-switch="doc:${name}"`), `missing doc rule ${name}`);
  }
  assert.match(html, /id="kb-text-days"[^>]*value="365"/);
  assert.match(html, /id="kb-attachment-days"[^>]*value="30"/);
  await shared.renderKBSettingsPage();
  const page = hosts.get("auto-body").innerHTML;
  assert.match(page, /id="kb-model-provider"/);
  assert.match(page, /id="kb-model-name"/);
  assert.match(page, /id="kb-machine" disabled[^>]*data-pick="compact"/);
  assert.ok(page.indexOf('id="kb-sets-general"') < page.indexOf('id="kb-machine"'));
  assert.ok(page.indexOf('id="kb-machine"') < page.indexOf('id="kb-model-card"'));
  assert.doesNotMatch(page, /id="kb-model-machine"/);
  assert.match(page, /id="kb-model-save" disabled/);
  assert.ok(page.indexOf('id="kb-model-card"') < page.indexOf('id="kb-rules-mount"'));
});

test("snake_case rule ids render translated labels instead of bare internal keys", async () => {
  const { shared } = rulesFixture();
  const mount = makeEl("kb-rules-mount");
  await shared.hydrateKBRules(mount);
  const html = mount.innerHTML;
  assert.match(html, /Comment mentions/);
  assert.doesNotMatch(html, />\s*comment_mentions\s*</);
  assert.match(html, /Mentions of you/);
});

test("saving posts the full rules document with its optimistic version", async () => {
  const { shared, calls } = rulesFixture();
  // Access the internal draft through a render cycle, then call the API shape
  // the save button uses, locking the wire contract.
  await shared.kbAPI.rules();
  const payload = { version: 2, kb_rules: { version: 2, chat_layers: [], doc_layers: [], chat_rules: {}, doc_rules: {}, overrides: [], retention: { text_days: 100, attachment_days: 20 } } };
  await shared.kbAPI.saveRules(2, payload.kb_rules);
  const post = calls.find(([p, o]) => p === "/api/super/kb/rules" && o?.body);
  assert.ok(post, "rules must be posted to the dedicated endpoint");
  assert.equal(post[1].body.version, 2);
  assert.equal(post[1].body.kb_rules.retention.text_days, 100);
});

test("layer move buttons are disabled only at the chat and doc boundaries", async () => {
  const { shared, hosts } = rulesFixture();
  const mount = makeEl("kb-rules-mount");
  await shared.hydrateKBRules(mount);
  const html = mount.innerHTML;
  // Chat: 8 layers — first cannot move up, last cannot move down.
  assert.match(html, /data-kb-layer="chat:0:-1"[^>]*disabled/);
  assert.match(html, /data-kb-layer="chat:7:1"[^>]*disabled/);
  // Doc: 3 layers, all movable inside their range, boundary buttons disabled.
  assert.match(html, /data-kb-layer="doc:0:-1"[^>]*disabled/);
  assert.match(html, /data-kb-layer="doc:2:1"[^>]*disabled/);
  const middleUp = html.match(/data-kb-layer="doc:1:-1"([^>]*)>/);
  assert.ok(middleUp && !middleUp[1].includes("disabled"), "middle doc layers move both ways");
  // Sanity: the rendered rules still own the hosts map through a real mount.
  assert.ok(hosts);
});

test("override removal renders with the danger button semantics", async () => {
  const f = rulesFixture();
  f.shared.api = async (path) => {
    if (path === "/api/super/kb/rules") {
      return { kb_rules: {
        version: 1,
        chat_layers: [["mentions"]],
        doc_layers: [["mentions"]],
        chat_rules: { mentions: { enabled: true } },
        doc_rules: { mentions: { enabled: true } },
        overrides: [{ source: "ext:larkx", ref: "conv-1", mode: "skip", days: 0 }],
        retention: { text_days: 365, attachment_days: 30 },
      } };
    }
    return { settings: { enabled: true, version: 1, auto_fade: true }, status: "on" };
  };
  const mount = makeEl("kb-rules-mount");
  await f.shared.hydrateKBRules(mount);
  assert.match(mount.innerHTML, /class="btn small danger" data-kb-override-del="0"/);
});

test("rule events are delegated from the sub-page container and redraws stay inside the rules mount", () => {
  const source = readFileSync(new URL("../../web/app-kb-settings.js", import.meta.url), "utf8");
  assert.match(source, /#kb-settings-page/);
  // The mount stays as the render target, but no rule action may replace the
  // whole sub-page shell anymore.
  assert.match(source, /#kb-rules-mount/);
  assert.doesNotMatch(source, /root\.innerHTML/);
});

test("the sub-page bar shows no steady-state badge but keeps the auto-fade control", async () => {
  const { shared, hosts } = rulesFixture();
  await shared.renderKBSettingsPage();
  const html = hosts.get("auto-body").innerHTML;
  // Steady on carries no green pill; the status slot stays mounted so a later
  // off/error frame can insert the single status point without a rebuild.
  assert.doesNotMatch(html, /id="kb-sets-pill"/, "the running state renders no green badge");
  assert.match(html, /id="kb-sets-pill-slot"/);
  assert.match(html, /id="kb-auto-fade"/);
  assert.match(html, /id="kb-sets-back"/);
  assert.doesNotMatch(html, /id="kb-switch"/, "the engine switch is not duplicated on the sub-page");
});

test("an error state keeps the single pill in the bar and puts only text plus retry in the card", async () => {
  const f = rulesFixture();
  // The live frame is the authoritative status source for the bar pill.
  f.shared.sup.kb_status = "error";
  f.shared.api = async (path) => {
    if (path === "/api/super/kb/settings") {
      return { settings: { enabled: false, version: 2, auto_fade: true }, status: "error", status_error: "engine boom" };
    }
    if (path === "/api/super/kb/rules") {
      return { kb_rules: {
        version: 0,
        chat_layers: [["mentions"]], doc_layers: [["mentions"]],
        chat_rules: { mentions: { enabled: true } }, doc_rules: { mentions: { enabled: true } },
        overrides: [], retention: { text_days: 365, attachment_days: 30 },
      } };
    }
    return {};
  };
  await f.shared.renderKBSettingsPage();
  const html = f.shared.$("#auto-body").innerHTML;
  assert.match(html, /<span class="pill bad" id="kb-sets-pill">Error<\/span>/);
  assert.equal((html.match(/class="pill /g) || []).length, 1, "the general card adds no second pill");
  assert.match(html, /engine boom/);
  assert.match(html, /id="kb-retry"/);
});

test("rule operations repaint only the rules mount and never replace the sub-page shell", async () => {
  const { shared, click } = rulesFixture();
  // Use the same host the module resolves through shared.$ so redraws land on
  // the object under test instead of a detached look-alike.
  const mount = shared.$("#kb-rules-mount");
  await shared.hydrateKBRules(mount);
  const page = shared.$("#kb-settings-page");
  assert.equal(page.innerHTML, "");
  const before = mount.innerHTML.length;
  assert.ok(before > 0, "the initial hydrate painted the rules mount");

  await click({ id: "", dataset: { kbLayer: "doc:0:1" } });
  assert.notEqual(mount.innerHTML.length, before, "the layer move repainted the rules mount");
  assert.equal(page.innerHTML, "", "the back bar, banner and general card stay untouched");

  await click({ id: "kb-rules-reload", dataset: {} });
  assert.equal(page.innerHTML, "", "discarding changes still stays inside the rules mount");

  const orig = shared.api;
  shared.api = async (path, opts) => {
    if (path === "/api/super/kb/rules" && opts?.body) return { kb_rules: opts.body.kb_rules };
    return orig(path, opts);
  };
  await click({ id: "kb-rules-save", dataset: {} });
  assert.equal(page.innerHTML, "", "saving rules also stays inside the rules mount");
});

test("a dirty draft restores the dirty action bar after a history-driven re-paint", async () => {
  const { shared, click } = rulesFixture();
  const mount = shared.$("#kb-rules-mount");
  await shared.hydrateKBRules(mount);
  const status = shared.$("#kb-rules-status");
  let writes = 0;
  Object.defineProperty(status, "textContent", {
    get() { return this._t || ""; },
    set(v) { this._t = v; writes++; },
    configurable: true,
  });

  // Re-painting with no draft changes must keep the synced bar.
  await shared.hydrateKBRules(mount);
  assert.equal(writes, 0, "a clean draft does not mark the bar dirty");

  // Flip one rule: the bar enters the dirty state through markDirty.
  await click({ id: "", dataset: { kbRuleSwitch: "chat:group" } });
  assert.equal(writes, 1);
  assert.equal(shared.$("#kb-rules-save").disabled, false);

  // Browser back/forward re-hydrates the sub-page while the in-memory draft
  // still carries the edit; the bar must not claim "synced".
  await shared.hydrateKBRules(mount);
  assert.equal(writes, 2, "the re-paint re-derives the dirty state from the draft");
  assert.match(status.textContent, /Unsaved rule changes/);
  assert.equal(shared.$("#kb-rules-save").disabled, false);

  // Discarding resets the snapshot; later repaints stay synced.
  await click({ id: "kb-rules-reload", dataset: {} });
  await new Promise((resolve) => setImmediate(resolve));
  await shared.hydrateKBRules(mount);
  assert.equal(writes, 2, "no dirty marking after the draft is reset");
});

test("a frame patch skips the auto-fade switch while its save is in flight, then adopts the echo", async () => {
  const { shared, click } = rulesFixture();
  shared.autoTab = "kb";
  shared.location.hash = "#/auto/kb/settings";
  await shared.renderKBSettingsPage();
  let resolvePost;
  const orig = shared.api;
  shared.api = (path, opts) => {
    if (path === "/api/super/kb/settings" && opts?.body) {
      return new Promise((resolve) => { resolvePost = resolve; });
    }
    if (path === "/api/super/kb/settings") {
      // A stale pre-POST document still carrying the old auto_fade value.
      return Promise.resolve({ settings: { enabled: true, auto_fade: true, version: 7 }, status: "on" });
    }
    return orig(path, opts);
  };
  // Use the same host the light patch writes to: the click wrapper borrows
  // this element's setAttribute/getAttribute, so both paths are observable.
  const fadeHost = shared.$("#kb-auto-fade");
  fadeHost.attrs["aria-checked"] = "true";
  const fadeBtn = click(fadeHost);
  await new Promise((r) => setImmediate(r));
  assert.equal(fadeHost.attrs["aria-checked"], "false", "optimistic flip applied");
  assert.equal(fadeBtn.disabled, true);

  // The frame-driven light patch must not overwrite the in-flight switch.
  await shared.refreshKBSettingsPage();
  assert.equal(fadeHost.attrs["aria-checked"], "false");
  assert.equal(fadeBtn.disabled, true);

  // Resolving with the POST echo settles the switch and releases the guard.
  resolvePost({ settings: { enabled: true, auto_fade: false, version: 8 }, status: "on" });
  await new Promise((r) => setImmediate(r));
  assert.equal(fadeBtn.disabled, false);
  assert.equal(fadeHost.attrs["aria-checked"], "false", "echo value written back");

  // The in-flight GET can still return an older version after the POST.
  await shared.refreshKBSettingsPage();
  assert.equal(fadeHost.attrs["aria-checked"], "false");
  shared.api = async () => ({ settings: { enabled: true, auto_fade: true, version: 9 }, status: "on" });
  await shared.refreshKBSettingsPage();
  assert.equal(fadeHost.attrs["aria-checked"], "true");
});


function modelCardFixture() {
  const pollers = [];
  const f = rulesFixture({ schedule: (callback) => pollers.push(callback) });
  const fields = new Map();
  for (const selector of ["#kb-model-provider", "#kb-model-name", "#kb-model-save", "#kb-model-retry", ".kb-model-status"]) {
    const field = makeEl(selector);
    field.addEventListener = (event, callback) => { field[event] = callback; };
    fields.set(selector, field);
  }
  const modelCard = makeEl("kb-model-card");
  modelCard.querySelector = (selector) => fields.get(selector);
  f.shared.$("#auto-body").querySelector = (selector) => selector === "#kb-model-card" ? modelCard : null;
  const settle = () => new Promise((resolve) => setImmediate(resolve));
  return { ...f, fields, pollers, settle };
}

function placementFixture() {
  const f = modelCardFixture();
  const placement = makeEl("kb-placement");
  const fields = new Map();
  for (const selector of ["#kb-machine", "#kb-machine-move", "#kb-placement-status", "#kb-engine-error", "#kb-engine-error-text"]) {
    const field = makeEl(selector);
    field.addEventListener = (event, callback) => { field[event] = callback; };
    fields.set(selector, field);
  }
  placement.querySelector = (selector) => fields.get(selector);
  const body = f.shared.$("#auto-body");
  const originalQuery = body.querySelector;
  body.querySelector = (selector) => selector === "#kb-placement" ? placement : originalQuery(selector);
  return { ...f, placementFields: fields };
}

test("changing the knowledge base computer posts only on the migration action", async () => {
  const { shared, placementFields, settle, pollers } = placementFixture();
  let response = {
    settings: { version: 1, enabled: true, machine: "" },
    placement: { machine: "", state: "ready", legacy_target: "node" },
    machines: [{ id: "", local: true, name: "server" }, { id: "node", online: true, name: "Laptop" }],
  };
  const moves = [];
  const originalAPI = shared.api;
  shared.api = async (path, opts) => {
    if (path === "/api/super/kb/settings") return response;
    if (path === "/api/super/kb/machine") {
      moves.push(JSON.parse(JSON.stringify(opts.body)));
      response = { ...response, placement: { machine: "", target: "node", state: "moving" } };
      return response;
    }
    return originalAPI(path, opts);
  };
  await shared.renderKBSettingsPage();
  await settle();

  const machine = placementFields.get("#kb-machine");
  const move = placementFields.get("#kb-machine-move");
  const status = placementFields.get("#kb-placement-status");
  assert.equal(machine.value, "node", "legacy setting suggests but does not move the library");
  assert.match(machine.innerHTML, /value=""[^>]*>hub/);
  assert.match(status.textContent, /Currently running on hub/);
  assert.deepEqual(moves, []);

  machine.value = "";
  machine.change();
  assert.equal(move.disabled, false);
  assert.equal(move.textContent, "Keep current computer");
  machine.value = "node";
  machine.change();
  assert.equal(move.disabled, false);
  assert.deepEqual(moves, []);

  await move.click();
  assert.deepEqual(moves, [{ machine: "node" }]);
  assert.equal(machine.value, "node");
  assert.equal(move.disabled, true);
  assert.equal(status.textContent, "Moving to Laptop");

  response = { ...response, settings: { ...response.settings, machine: "node" },
    placement: { machine: "node", state: "offline" },
    machines: [{ id: "", local: true, name: "server" }, { id: "node", online: false, name: "Laptop" }],
  };
  await pollers.shift()();
  assert.equal(status.textContent, "The knowledge base computer is offline");
  assert.equal(move.disabled, true);
  assert.match(machine.innerHTML, /value="node" data-dot="offline"[^>]*selected>Laptop/);

  response = { ...response, placement: { machine: "node", state: "ready" },
    machines: response.machines.map((entry) => ({ ...entry, online: true })),
  };
  await pollers.shift()();
  assert.equal(status.hidden, true);
  assert.equal(machine.disabled, false);
});

for (const { name, original, expected } of [
  { name: "retains the current hub and clears an old model machine", original: { machine: "", state: "ready", legacy_target: "node" }, expected: "Keep current computer" },
  { name: "cancels a failed migration back to the hub", original: { machine: "node", target: "", state: "error", error: "move failed" }, expected: "Cancel migration" },
]) {
  test(name, async () => {
    const { shared, placementFields, settle } = placementFixture();
    const originalAPI = shared.api;
    let response = {
      settings: { enabled: true, version: 1, machine: original.machine },
      status: "on",
      placement: original,
      machines: [{ id: "", local: true, name: "server" }, { id: "node", online: true, name: "Laptop" }],
    };
    const moves = [];
    shared.api = async (path, opts) => {
      if (path === "/api/super/kb/settings") return response;
      if (path === "/api/super/kb/machine") {
        moves.push(opts.body.machine);
        response = { ...response, placement: { machine: original.machine, state: "ready" } };
        return response;
      }
      return originalAPI(path, opts);
    };
    await shared.renderKBSettingsPage();
    await settle();
    const machine = placementFields.get("#kb-machine");
    const move = placementFields.get("#kb-machine-move");
    assert.equal(machine.value, original.target ?? original.legacy_target);
    machine.value = original.machine;
    machine.change();
    assert.equal(move.textContent, expected);
    assert.equal(move.disabled, false);
    assert.deepEqual(moves, []);
    await move.click();
    assert.deepEqual(moves, [original.machine]);
    assert.equal(machine.value, original.machine);
    assert.equal(move.disabled, true);
    assert.equal(placementFields.get("#kb-placement-status").hidden, true);
  });
}

test("engine errors appear once while an actual migration error stays on the machine field", async () => {
  const { shared, placementFields, settle, pollers } = placementFixture();
  const originalAPI = shared.api;
  let response = {
    settings: { enabled: true, version: 1, machine: "" }, status: "error", status_error: "engine failure",
    placement: { machine: "", state: "error", error: "engine failure" },
  };
  shared.api = (path, opts) => path === "/api/super/kb/settings" ? Promise.resolve(response) : originalAPI(path, opts);
  await shared.renderKBSettingsPage();
  await settle();
  const engine = placementFields.get("#kb-engine-error");
  const engineText = placementFields.get("#kb-engine-error-text");
  const migration = placementFields.get("#kb-placement-status");
  assert.equal(engine.hidden, false);
  assert.equal(engineText.textContent, "engine failure");
  assert.equal(migration.hidden, true);
  assert.equal(placementFields.get("#kb-machine-move").disabled, true);

  response = { ...response, placement: { machine: "", target: "node", state: "error", error: "migration failure" } };
  await pollers.shift()();
  assert.equal(engine.hidden, true);
  assert.equal(migration.hidden, false);
  assert.equal(migration.textContent, "migration failure");
});

test("a model save conflict bypasses an older GET and the next save keeps the draft", async () => {
  const { shared, fields, pollers, settle } = modelCardFixture();
  const originalAPI = shared.api;
  const response = (version, model = "first", machine = "") => ({
    settings: { version, enabled: true, provider_id: "example", model, machine },
    machines: [{ id: "", local: true, name: "server" }, { id: "node", online: true, name: "Laptop" }],
    generation: { state: "ready" },
  });
  let releaseOld, releaseNew;
  const versions = [];
  let gets = 0;
  shared.api = async (path, opts) => {
    if (path === "/api/ext/small-model/providers") return { providers: [{ id: "example", models: ["first", "second"] }] };
    if (path === "/api/super/kb/settings") {
      gets++;
      if (gets === 1) return response(1);
      if (gets === 2) return new Promise((resolve) => { releaseOld = () => resolve(response(1)); });
      if (gets === 3) return new Promise((resolve) => { releaseNew = () => resolve(response(2)); });
      return response(2);
    }
    if (path === "/api/super/kb/model") {
      versions.push(opts.body.version);
      assert.equal(opts.body.model, "second");
      assert.equal(Object.hasOwn(opts.body, "machine"), false);
      if (opts.body.version !== 2) throw Object.assign(new Error("settings changed"), { status: 409 });
      return response(3, "second", "node");
    }
    return originalAPI(path, opts);
  };
  await shared.renderKBSettingsPage();
  await settle();
  const field = fields.get("#kb-model-name");
  field.value = "second";
  field.change();
  const olderPoll = pollers.shift()();
  await settle();

  const save = fields.get("#kb-model-save");
  const firstSave = save.click();
  await settle();
  assert.deepEqual(versions, [1]);
  assert.equal(gets, 3, "the conflict must start a fresh GET while the old GET is held");
  releaseOld();
  await olderPoll;
  const joined = shared.loadKBSettingsCard();
  assert.equal(gets, 3, "an older completion must not clear the pending refresh");
  releaseNew();
  assert.equal((await joined).settings.version, 2);
  await firstSave;
  assert.equal(field.value, "second");
  assert.equal(save.disabled, false);

  await save.click();
  assert.deepEqual(versions, [1, 2]);
  assert.equal(shared.kbState.settingsData.settings.version, 3);
  assert.equal(save.disabled, true);
});

test("an off engine shows paused before a missing-model hint", async () => {
  const { shared, fields, settle } = modelCardFixture();
  const originalAPI = shared.api;
  shared.sup.kb = false;
  shared.sup.kb_status = "off";
  shared.api = async (path, opts) => {
    if (path === "/api/super/kb/settings") return {
      settings: { enabled: false, version: 2, provider_id: "", model: "" }, generation: { state: "paused" },
    };
    if (path === "/api/ext/small-model/providers") return { providers: [] };
    return originalAPI(path, opts);
  };
  await shared.renderKBSettingsPage();
  await settle();
  assert.equal(fields.get(".kb-model-status").textContent, "Organization paused");
});

test("organization status renders only localized diagnostics and updates them while polling", async () => {
  const { shared, fields, pollers, settle } = modelCardFixture();
  const originalAPI = shared.api;
  const errorTime = 1797132420;
  shared.fullTime = (ms) => `time(${ms})`;
  let generation = {
    state: "error", last_error_code: "rate_limited", last_error_at: errorTime,
    last_error_http_status: 429, last_run_at: errorTime - 60,
  };
  shared.api = async (path, opts) => {
    if (path === "/api/super/kb/settings") return {
      settings: { enabled: true, version: 1, provider_id: "example", model: "first", machine: "node" }, generation,
      machines: [{ id: "", local: true, name: "server" }, { id: "node", online: false, name: "Laptop" }],
    };
    if (path === "/api/ext/small-model/providers") return { providers: [{ id: "example", models: ["first"] }] };
    return originalAPI(path, opts);
  };
  await shared.renderKBSettingsPage();
  await settle();
  const status = fields.get(".kb-model-status");
  const retry = fields.get("#kb-model-retry");
  assert.equal(status.textContent, "Organization ran into an error. You can retry. · " +
    "Last completed at time(1797132360000) · Most recent organization failure · " +
    "Model service rate limit reached (HTTP 429) · time(1797132420000)");
  assert.equal(retry.hidden, false);

  generation = { state: "running", last_error_code: "<private upstream message>", last_error_at: errorTime,
    last_error_http_status: "500 <private upstream message>" };
  await pollers.shift()();
  assert.equal(status.textContent, "Organizing · Most recent organization failure · Reason unavailable · time(1797132420000)");
  assert.equal(retry.hidden, true);

  generation = { state: "error", last_error_code: "machine_offline", last_error_at: errorTime };
  await pollers.shift()();
  assert.match(status.textContent, /The computer running organization is offline/);

  generation = { state: "error", last_error_code: "network_error", last_error_at: errorTime };
  await pollers.shift()();
  assert.equal(status.textContent, "Organization ran into an error. You can retry. · Most recent organization failure · " +
    "Network connection to the model service failed · time(1797132420000)");

  generation = { state: "ready" };
  await pollers.shift()();
  assert.equal(status.textContent, "Ready to organize");
});
