import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const readWeb = (name) => readFileSync(new URL("../../web/" + name, import.meta.url), "utf8");
const esc = (value) => String(value).replaceAll("&", "&amp;").replaceAll('"', "&quot;").replaceAll("<", "&lt;").replaceAll(">", "&gt;");
const labels = { claude: "Claude", codex: "Codex" };
const ico = () => "";

function fixture(shared = {}) {
  const events = {};
  const console = { warn() {} };
  let registered;
  const ctx = vm.createContext({
    window: {}, console, crypto,
    document: { documentElement: { dataset: {} }, addEventListener(type, handler) { events[type] = handler; } },
    duomuApp: { register: (mod) => { registered = mod; } },
    DuomuI18n: {
      add() {},
      t: (key, vars) => [key, vars && Object.values(vars).join(",")].filter(Boolean).join(" "),
    },
  });
  ctx.globalThis = ctx;
  ctx.window = ctx;
  vm.runInContext(readWeb("router-recovery.js"), ctx);
  vm.runInContext(readWeb("app-router-failover.js"), ctx);
  const mod = registered({ esc, ico, ...shared });
  const exports = mod.next().value;
  mod.next();
  return { recovery: ctx.window.duomuRouterRecovery, exports, events };
}

test("primary account mode has mutually exclusive retry choices", () => {
  const { exports } = fixture();
  const retries = (mode, n) => exports.routerFailoverPrimaryHTML({ primary_account_mode: mode, primary_same_alias_retries: n })
    .split('name="failover_primary_retry"')[1];
  assert.match(retries("single", 2), /disabled>\s*<option value="0" selected>/);
  assert.deepEqual([...retries("single", 2).matchAll(/<option value="(-?\d+)"/g)].map((m) => m[1]), ["0"]);
  assert.deepEqual([...retries("pool", 0).matchAll(/<option value="(-?\d+)"/g)].map((m) => m[1]), ["1", "2", "3", "-1"]);
  assert.match(retries("pool", 0), /<option value="2" selected>/);
  assert.match(retries("pool", -1), /<option value="-1" selected>/);
});

test("each backup retry value maps to exactly one account mode in the save payload", () => {
  const { exports } = fixture();
  const option = (value) => ({ value: String(value) });
  const fields = { enabled: { checked: true }, kind: option("codex"), alias: option(""), model: { value: "", dataset: { value: "selected-model" } }, machine: option(""), retry: option(0) };
  const row = {
    dataset: { slotId: "fb_1", initial: JSON.stringify({ kind: "codex", model: "selected-model", args: ["--sample"] }) },
    querySelector: (selector) => fields[selector.match(/"([^"]+)"/)?.[1]],
  };
  const section = { querySelectorAll: () => [row] };
  const form = {
    querySelector: () => section, failover_enabled: { checked: true }, failover_primary_mode: option("pool"),
    failover_primary_retry: option(0), failover_base_cooldown: option(15), failover_auto_restore: option("prompt"),
  };
  for (const value of [0, 1, 2, 3, -1, 4, -2]) {
    fields.retry = option(value);
    const policy = exports.routerFailoverValues(form);
    const config = policy.chain[0];
    const validPool = [1, 2, 3, -1].includes(value);
    assert.equal(config.account_mode, validPool ? "pool" : "single");
    assert.equal(config.same_alias_max_retries, validPool ? value : 0);
    assert.equal(config.id, "fb_1");
    assert.equal(config.model, "selected-model");
    assert.equal(policy.primary_same_alias_retries, 2);
  }
  // Once the list is in, the picker itself has the model.
  fields.model = { value: "another-model", dataset: {} };
  assert.equal(exports.routerFailoverValues(form).chain[0].model, "another-model");
  fields.model = { value: "", dataset: {} };
  assert.equal("model" in exports.routerFailoverValues(form).chain[0], false);
  fields.alias = option("backup");
  assert.equal(exports.routerFailoverValues(form).chain[0].model, undefined);
  assert.equal(exports.routerFailoverValues(form).chain[0].args, undefined);
});

test("router failover renders progress, steady backup, ready and exhausted actions", () => {
  const { recovery } = fixture();
  const display = (phase, extra) => recovery.failoverBar({
    phase, current: { kind: "codex", alias: "backup" }, current_slot_number: 1,
    primary: { kind: "claude", alias: "primary" }, first_spare: { id: "fb_2", number: 2 },
    same_alias_attempts: 1, same_alias_max: 2, primary_cooldown_end: new Date(Date.now() + 86400000).toISOString(), ...extra,
  }, { esc, ico, labels });
  assert.equal(display(""), null);
  const rotating = display("rotating_same_alias", { same_alias_max: -1, same_alias_total_rotations: 8 });
  assert.equal(rotating.dot, "working");
  assert.match(rotating.text, /countUnlimited 8/);
  assert.equal(rotating.actions.join(""), "");
  assert.match(display("same_alias_active").actions.join(""), /data-fallback-id="fb_2"/);
  assert.equal(display("same_alias_active", { same_alias_banner_dismiss: true }), null);
  assert.equal(display("active").tone, "active");
  assert.match(display("active").actions.join(""), /data-fallback-action="probe-primary".*data-fallback-action="restore"[^>]*data-fallback-skip-probe="true"/);
  const readyBar = display("primary_ready", { ready_dismissed_at: "0001-01-01T00:00:00Z" });
  assert.equal(readyBar.tone, "ready");
  assert.equal(readyBar.dismissible, false);
  assert.equal(display("primary_ready", { ready_dismissed_at: new Date().toISOString() }).tone, "neutral");
  assert.equal(display("exhausted").tone, "danger");
  assert.match(display("exhausted").actions.join(""), /data-fallback-settings-link/);

  // Primary without isolated quota probe replaces probe actions with explicit skip-probe restore.
  const activeSkip = display("active", { primary_probe_unsupported: true }).actions.join("");
  assert.doesNotMatch(activeSkip, /data-fallback-action="probe-primary"/);
  assert.match(activeSkip, /data-fallback-action="restore"[^>]*data-fallback-skip-probe="true"[^>]*>fallback\.skipProbeRestore</);
  const readySkip = display("primary_ready", { primary_probe_unsupported: true, ready_dismissed_at: "0001-01-01T00:00:00Z" }).actions.join("");
  assert.match(readySkip, /data-fallback-action="restore"[^>]*data-fallback-skip-probe="true"[^>]*>fallback\.skipProbeRestore</);
  assert.match(readySkip, /data-fallback-action="dismiss"/);
  const exhaustedSkip = display("exhausted", { primary_probe_unsupported: true }).actions.join("");
  assert.doesNotMatch(exhaustedSkip, /data-fallback-action="probe-primary"/);
  assert.match(exhaustedSkip, /data-fallback-action="restore"[^>]*data-fallback-skip-probe="true"[^>]*>fallback\.skipProbeRestore</);
});

test("only the current recovery card offers actions and the chosen option persists in history", () => {
  const { recovery } = fixture();
  const options = [{ id: 'alias"<', label: "<unsafe>" }];
  const event = { id: "entry-1", tone: "quota-switch", text: "<quota>", switch_options: options };
  const fallback = { phase: "exhausted", recovery_entry_id: "entry-1", recent_recovery_at: new Date().toISOString() };
  const html = recovery.quotaCard(event, fallback, esc);
  assert.match(html, /data-fallback-id="alias&quot;&lt;" data-fallback-entry="entry-1"/);
  assert.match(html, /&lt;quota&gt;/);
  assert.match(html, /&lt;unsafe&gt;/);
  assert.match(html, /fallback.nextRecovery/);
  assert.doesNotMatch(html, /<unsafe>|<quota>/);
  assert.equal(recovery.quotaCard({ ...event, tone: "error" }, fallback, esc), "");
  assert.doesNotMatch(recovery.quotaCard(event, { ...fallback, recovery_entry_id: "entry-2" }, esc), /<button/);
  const chosen = recovery.quotaCard({ ...event, switch_choice: options[0].id }, { phase: "active" }, esc);
  assert.match(chosen, /fallback.choice &lt;unsafe&gt;/);
  assert.doesNotMatch(chosen, /<button/);
});

test("an exhausted primary probe requests restore only after explicit confirmation within the same outage", async () => {
  for (const [status, confirm, generationChanged, expected] of [
    ["healthy", true, false, ["probe-primary", "confirm", "restore"]],
    ["healthy", false, false, ["probe-primary", "confirm"]],
    ["healthy", true, true, ["probe-primary", "confirm"]],
    ["limited", true, false, ["probe-primary"]],
  ]) {
    const calls = [];
    const fallback = { phase: "exhausted", switch_gen: 2, primary: { kind: "codex" } };
    const { events } = fixture({
      sup: { router: { fallback } }, busy() {}, toast() {},
      api: async (path, { body }) => {
        calls.push(path.split("/").at(-1));
        if (path.endsWith("/restore")) {
          assert.equal(body.skip_probe, true);
          assert.equal(body.switch_gen, 2);
          assert.deepEqual(body.primary, fallback.primary);
        }
        return { status };
      },
      ask: async () => {
        calls.push("confirm");
        if (generationChanged) fallback.switch_gen++;
        return confirm;
      },
    });
    const button = { dataset: { fallbackAction: "probe-primary" } };
    await events.click({ target: { closest: (selector) => selector === "[data-fallback-action]" ? button : null } });
    assert.deepEqual(calls, expected);
  }
});

test("direct restore can run while an early quota probe is still pending", async () => {
  const primary = { kind: "codex", alias: "pool" };
  const calls = [];
  const messages = [];
  let finishProbe;
  const { events } = fixture({
    sup: { router: { fallback: { phase: "active", switch_gen: 4, primary } } },
    busy() {}, toast(msg) { messages.push(msg); },
    api: async (path, { body }) => {
      calls.push([path.split("/").at(-1), body]);
      if (path.endsWith("/probe-primary")) return new Promise(resolve => { finishProbe = resolve; });
      return { status: "requested" };
    },
  });
  const click = dataset => events.click({ target: { closest: selector => selector === "[data-fallback-action]" ? { dataset } : null } });
  const probe = click({ fallbackAction: "probe-primary" });
  await click({ fallbackAction: "restore", fallbackSkipProbe: "true" });
  finishProbe({ status: "limited" });
  await probe;
  assert.deepEqual(messages, ["fallback.restoreRequested"]);
  assert.deepEqual(JSON.parse(JSON.stringify(calls)), [
    ["probe-primary", {}], ["restore", { skip_probe: true, switch_gen: 4, primary }],
  ]);
});

test("unsupported primary probe prompts to skip probe and restore directly without error toast", async () => {
  const primary = { kind: "antigravity", machine: "mac", model: "gemini-4-neon" };
  for (const [initialAction, phase, confirm, expectedCalls, expectedToasts] of [
    ["probe-primary", "active", true, ["probe-primary:{}", "confirm", "restore:skip"], [["fallback.restoreRequested", ""]]],
    ["probe-primary", "active", false, ["probe-primary:{}", "confirm"], []],
    ["probe-primary", "exhausted", true, ["probe-primary:{}", "confirm", "restore:skip"], [["fallback.restoreRequested", ""]]],
    // Only the explicit "probe and restore" action asks again when probing is unsupported.
    ["restore", "primary_ready", true, ["restore:{}", "confirm", "restore:skip"], [["fallback.restoreRequested", ""]]],
    ["restore", "primary_ready", false, ["restore:{}", "confirm"], []],
  ]) {
    const calls = [];
    const toasts = [];
    const fallback = { phase, switch_gen: 4, primary };
    const { events } = fixture({
      sup: { router: { fallback } }, busy() {},
      toast: (msg, tone) => toasts.push([msg, tone || ""]),
      api: async (path, opts) => {
        const ep = path.split("/").at(-1);
        const body = opts?.body || {};
        if (body.skip_probe) {
          assert.equal(body.switch_gen, 4);
          assert.deepEqual(body.primary, primary);
          calls.push(`${ep}:skip`);
        } else {
          calls.push(`${ep}:{}`);
        }
        return { status: "unsupported" };
      },
      ask: async (opts) => {
        calls.push("confirm");
        assert.equal(opts.title, "fallback.skipProbeRestoreAsk");
        assert.equal(opts.ok, "fallback.skipProbeRestore");
        assert.equal(opts.compact, true);
        return confirm;
      },
    });
    const button = { dataset: { fallbackAction: initialAction } };
    await events.click({ target: { closest: (selector) => selector === "[data-fallback-action]" ? button : null } });
    assert.deepEqual(calls, expectedCalls);
    assert.deepEqual(toasts, expectedToasts);
  }

  // Explicit skip-probe restore button sends skip_probe bound to switch_gen and primary without re-prompting.
  const directBodies = [];
  const directToasts = [];
  const { events } = fixture({
    sup: { router: { fallback: { phase: "active", switch_gen: 4, primary, primary_probe_unsupported: true } } }, busy() {},
    toast: (msg, tone) => directToasts.push([msg, tone || ""]),
    api: async (_path, opts) => {
      directBodies.push(opts?.body);
      return { status: "unsupported", handover: true };
    },
    ask: async () => { throw new Error("explicit skip-probe button should not re-prompt"); },
  });
  const restoreBtn = { dataset: { fallbackAction: "restore", fallbackSkipProbe: "true" } };
  await events.click({ target: { closest: (selector) => selector === "[data-fallback-action]" ? restoreBtn : null } });
  assert.deepEqual(JSON.parse(JSON.stringify(directBodies)), [{ skip_probe: true, switch_gen: 4, primary }]);
  assert.deepEqual(directToasts, [["fallback.restoreRequested", ""]]);
});

test("settings check renders unsupported slot as plain pill and swaps cooldown action to skip-probe restore", async () => {
  const statusEl = { innerHTML: "", _html: "" };
  const cooldownEl = { hidden: true, dataset: {}, innerHTML: "", _html: "" };
  const row = {
    dataset: { slotId: "fb_1", initial: JSON.stringify({ id: "fb_1", kind: "antigravity", alias: "", machine: "", enabled: true }) },
    isConnected: true,
    classList: { toggle() {} },
    querySelector(sel) {
      if (sel === '[data-slot-field="enabled"]') return { checked: true, setAttribute() {} };
      if (sel === '[data-slot-field="kind"]') return { value: "antigravity", dataset: { title: "Agent" }, setAttribute() {}, selectedOptions: [{ textContent: "Antigravity" }] };
      if (sel === '[data-slot-field="alias"]') return { value: "", dataset: { title: "Alias" }, setAttribute() {}, selectedOptions: [{ textContent: "-" }] };
      if (sel === '[data-slot-field="model"]') return { value: "", dataset: { title: "Model" }, setAttribute() {}, selectedOptions: [{ textContent: "Default" }] };
      if (sel === '[data-slot-field="machine"]') return { value: "", dataset: { title: "Computer" }, setAttribute() {}, selectedOptions: [{ textContent: "hub" }] };
      if (sel === '[data-slot-field="retry"]') return { value: "0", dataset: { title: "Retries" }, setAttribute() {}, selectedOptions: [{ textContent: "0" }] };
      if (sel === "[data-slot-status]") return statusEl;
      if (sel.startsWith('[data-slot-action="')) return { disabled: false, setAttribute() {} };
      if (sel === ".fb-idx span") return { textContent: "#1" };
      return null;
    },
  };
  let clickHandler = null;
  const section = {
    addEventListener(type, fn) { if (type === "click") clickHandler = fn; },
    querySelector(sel) {
      if (sel === ".fb-chain") return { addEventListener() {}, querySelectorAll: () => [row] };
      if (sel === ".fb-empty") return { hidden: true };
      if (sel === ".fb-list-head") return { hidden: false };
      if (sel === '[data-slot-action="add"]') return { disabled: false };
      if (sel === "[data-fallback-cooldown]") return cooldownEl;
      return null;
    },
    querySelectorAll: (sel) => sel === ".fb-row" ? [row] : [],
  };
  const form = {
    isConnected: true,
    reportValidity: () => true,
    router_kind: { value: "antigravity" },
    router_alias: { value: "" },
    router_machine: { value: "" },
    failover_enabled: { checked: true },
    failover_primary_mode: { value: "single", addEventListener() {} },
    failover_primary_retry: { value: "0", dataset: {} },
    addEventListener() {},
    querySelector(sel) {
      if (sel === "#router-failover-settings") return section;
      if (sel === "[data-fallback-primary-hint]") return { hidden: true };
      return null;
    },
  };
  const toasts = [];
  const fallback = {
    phase: "active",
    current_slot_id: "other",
    primary_probe_unsupported: true,
    primary_cooldown_end: new Date(Date.now() + 3600000).toISOString(),
  };
  const { exports } = fixture({
    AGENT_KINDS: [["claude", "Claude"], ["codex", "Codex"], ["agy", "Antigravity"]],
    aliasKind: (k) => k === "agy" ? "antigravity" : k,
    aliasOpts: () => `<option value="">-</option>`,
    aliasesOn: async () => [],
    aliasesOfKind: () => [],
    keptAlias: () => "",
    fillModelPicker: async () => null,
    sup: { router: { fallback } },
    $: (sel) => sel === "#router-failover-settings" ? section : null,
    busy() {},
    syncPick() {},
    toast: (msg, tone) => toasts.push([msg, tone || ""]),
    api: async () => ({
      primary: { status: "unsupported" },
      chain: [{ id: "fb_1", status: "unsupported" }],
    }),
  });
  exports.bindRouterFailoverSettings(form, () => ({ router_kind: "antigravity" }));
  assert.match(cooldownEl.innerHTML, /data-fallback-action="restore"[^>]*data-fallback-skip-probe="true"[^>]*>fallback\.skipProbeRestore</);
  assert.doesNotMatch(cooldownEl.innerHTML, /data-fallback-action="probe-primary"/);

  const checkBtn = { dataset: { slotAction: "check" }, disabled: false, getAttribute: () => null };
  await clickHandler({ target: { closest: (s) => s === "[data-slot-action]" ? checkBtn : null } });
  assert.match(statusEl.innerHTML, /class="pill plain"[^>]*>fallback\.skipProbe</);
  assert.deepEqual(toasts, [["fallback.primarySkipProbe", ""]]);
});

test("failover settings controls use enhanced pickers without data-native and keep agent glyphs", () => {
  const { exports } = fixture({
    AGENT_KINDS: [["claude", "Claude"], ["codex", "Codex"], ["agy", "Antigravity"]],
    aliasKind: (kind) => kind === "agy" ? "antigravity" : kind,
    aliasOpts: (_list, alias) => `<option value="${esc(alias)}" selected>${esc(alias || "-")}</option>`,
    machineChoices: () => [{ id: "", name: "hub" }],
    machineOptions: () => `<option value="" selected>hub</option>`,
  });
  const primary = exports.routerFailoverPrimaryHTML({ primary_account_mode: "pool", primary_same_alias_retries: -1 });
  const settings = exports.routerFailoverSettingsHTML({
    enabled: true,
    base_cooldown_minutes: 15,
    auto_restore: false,
    chain: [{ id: "fb_1", enabled: true, kind: "antigravity", alias: "gemini-pool", machine: "", account_mode: "pool", same_alias_max_retries: -1 }],
  });
  for (const html of [primary, settings]) {
    assert.doesNotMatch(html, /\bdata-native\b/, "failover selects must use .pick to match sibling settings typography on desktop and mobile");
    const selects = [...html.matchAll(/<select\b[^>]*>/g)].map((m) => m[0]);
    assert.ok(selects.length > 0);
    for (const tag of selects) {
      assert.match(tag, /\bdata-title="/, `select should provide data-title for picker header: ${tag}`);
    }
  }
  assert.match(settings, /value="claude" data-glyph="claude"/);
  assert.match(settings, /value="codex" data-glyph="codex"/);
  assert.match(settings, /value="antigravity" data-glyph="agy"/);
});

test("restoreRouterFailoverDraft syncs enhanced picker state for primary and policy selects", () => {
  const synced = [];
  const { exports } = fixture({
    AGENT_KINDS: [["claude", "Claude"], ["codex", "Codex"]],
    aliasKind: (kind) => kind,
    aliasOpts: () => `<option value="">-</option>`,
    machineChoices: () => [],
    machineOptions: () => `<option value="">hub</option>`,
    syncPick: (sel) => { synced.push(sel); },
  });
  const makeSelect = (value) => ({ value: String(value), dataset: {}, innerHTML: "", disabled: false });
  const mode = makeSelect("single");
  const retry = makeSelect("0");
  const backoff = makeSelect("15");
  const autoRestore = makeSelect("prompt");
  const chainEl = { innerHTML: "" };
  const section = { querySelector: (sel) => sel === ".fb-chain" ? chainEl : null };
  const form = {
    querySelector: () => section,
    failover_primary_mode: mode,
    failover_primary_retry: retry,
    failover_base_cooldown: backoff,
    failover_auto_restore: autoRestore,
  };
  exports.restoreRouterFailoverDraft(form, {
    primary_account_mode: "pool",
    primary_same_alias_retries: 2,
    chain: [{ id: "fb_1", enabled: true, kind: "codex", alias: "", machine: "", account_mode: "single", same_alias_max_retries: 0 }],
  });
  assert.equal(mode.value, "pool");
  assert.equal(retry.disabled, false);
  assert.equal(retry.value, 2);
  assert.ok(synced.includes(mode));
  assert.ok(synced.includes(retry));
  assert.ok(synced.includes(backoff));
  assert.ok(synced.includes(autoRestore));
});

test("failover CSS enforces design-system type scale, half-screen 2-col layout, and mobile touch consistency", () => {
  const settingsCss = readWeb("app-settings.css");
  const pickersCss = readWeb("app-pickers.css");
  const routerCss = readWeb("app-router.css");
  const i18nSettings = readWeb("i18n-settings.js");
  const autoSettings = readWeb("app-automation-settings.js");

  assert.doesNotMatch(settingsCss, /\.fb-cell\s+select\[data-native\]/, "native select padding-inline override causes chevron collision");
  assert.match(settingsCss, /\.fb-status\s+small\s*\{[^}]*font-size:\s*var\(--fs-small\)/, "helper hint under status pill must stay >= 12px (--fs-small)");
  assert.match(settingsCss, /\.fb-list-head\s*\{[^}]*font-weight:\s*var\(--fw-strong\)/, "table header weight must match sibling settings labels");
  assert.match(settingsCss, /\.fb-row\s+\.fb-idx\s*\{[^}]*font-size:\s*var\(--fs-meta\)/, "slot index should use --fs-meta to match .set-sec .check");
  assert.match(settingsCss, /\.set-grid\.three\.fb-primary\s*\{[^}]*grid-template-columns:/, "3-column primary failover grid must outrank .set-grid.three");
  assert.match(settingsCss, /--fb-columns:\s*minmax\(\d+px,\s*auto\)\s+minmax\(13[4-9]px,/, "desktop Agent column must reserve >=134px so Antigravity does not truncate at 1440px");
  assert.match(settingsCss, /@container\s+settings\s*\(max-width:\s*78[0-9]px\)\s*\{[\s\S]*?\.fb-list-head\s*\{\s*display:\s*none;/, "wide-table breakpoint must switch before minimum tracks squeeze right padding");
  assert.match(settingsCss, /@container\s+settings\s*\(max-width:\s*680px\)\s*\{[\s\S]*?\.fb-row\s*\{\s*grid-template-columns:\s*repeat\(2,\s*minmax\(0,\s*1fr\)\)/, "half-screen container must switch backup rows to 2 columns");
  assert.match(settingsCss, /@media\s*\(max-width:\s*599\.98px\)\s*\{[\s\S]*?\.fb-cell\s*\{[^}]*grid-template-columns:\s*minmax\(0,\s*1fr\)[\s\S]*?\.set-sec\s+\.fb-cell\s+\.pick:not\(\.compact\)\s*\{[^}]*width:\s*100%;[^}]*min-width:\s*0;/, "narrow-screen (<600px) failover cell pickers must outrank .set-sec .pick:not(.compact) without affecting 600-720px foldables");
  assert.doesNotMatch(settingsCss.split("@media (max-width: 599.98px)")[0], /\.set-sec\s+\.fb-cell\s+\.pick:not\(\.compact\)/, "foldable/desktop CSS must not override .set-sec .pick:not(.compact) outside <600px");
  const appCss = readWeb("app.css");
  const rowCss = readWeb("app-settings-row.css");
  assert.match(appCss, /--ctl-h:\s*32px/, "shared app.css keeps 32px visible control height");
  assert.match(appCss, /--hit-min:\s*44px/, "shared app.css expands mobile touch hit area transparently to >=44px");
  assert.match(rowCss, /var\(--ctl-h\)/, "unified settings rows consume shared --ctl-h token");
  assert.match(pickersCss, /\.pick-pop\s+\.ph\s*\{[^}]*font-size:\s*var\(--fs-small\)/, "picker menu header must be >= 12px (--fs-small)");
  assert.match(pickersCss, /\.po\s+small\s*\{[^}]*font-size:\s*var\(--fs-small\)/, "picker menu subtitle must be >= 12px (--fs-small)");
  assert.match(routerCss, /\.router-failover-bar\s*\{[^}]*padding:\s*6px\s+16px/);
  assert.match(routerCss, /\.router-failover-bar\s*\{[^}]*flex-wrap:\s*wrap/);
  assert.match(routerCss, /@media\s*\(max-width:\s*760px\)[\s\S]*?\.router-failover-bar\s*\{[^}]*padding:\s*8px\s+12px/);
  assert.match(i18nSettings, /"fallback\.onBackup":\s*\["当前由\{backup\}运行"/);
  assert.match(i18nSettings, /"fallback\.slotField":\s*\["备用 #\{n\} \{field\}",\s*"Backup #\{n\} \{field\}"\]/);
  assert.match(autoSettings, /routerFailoverPrimaryHTML/);
});

test("failover and sibling status banners keep compact content-width buttons without full-width slabs", () => {
  const routerCss = readWeb("app-router.css");
  const settingsCss = readWeb("app-settings.css");
  const inboxDetailCss = readWeb("app-inbox-detail.css");
  const monitorCss = readWeb("machine-monitor.css");

  // Desktop rules outside @media must not declare 44px controls.
  const firstMedia = routerCss.indexOf("@media");
  assert.doesNotMatch(routerCss.slice(0, firstMedia), /44px/, "desktop router CSS must not declare 44px heights");

  // Failover & cooldown banners: never stretch buttons to full width; keep compact visual height with ::after hit extension.
  assert.doesNotMatch(routerCss, /\.fb-bar-actions\s+\.btn\s*\{[^}]*flex:\s*1/, "failover actions must not stretch to 50%/100% width");
  assert.doesNotMatch(routerCss, /\.router-failover-bar\s*\{[^}]*flex-direction:\s*column/, "failover bar should flex-wrap so foldable/half-screen stays single-row");
  assert.match(routerCss, /:is\(\.router-failover-bar,\s*\.fb-cooldown\)\s+\.fb-bar-actions\s+\.btn\s*\{[^}]*flex:\s*0\s+0\s+auto/);

  // Settings cooldown banner inherits compact wrapping without 100% stretched action bar.
  assert.doesNotMatch(settingsCss, /\.fb-cooldown\s+\.fb-bar-actions\s*\{[^}]*width:\s*100%/);
  assert.match(settingsCss, /\.fb-section\s+\.fb-cooldown\s+\.fb-bar-actions\s+\.btn\.small\s*\{\s*height:\s*var\(--ctl-h\);\s*\}/);

  // Sibling top status banners (.ext-update-bar, .market-bar, .mon-banner) follow the same compact pattern on coarse and mobile.
  assert.doesNotMatch(inboxDetailCss, /\.market-bar-acts\s+\.btn\s*\{[^}]*flex:\s*1/);
  assert.doesNotMatch(inboxDetailCss, /\.ext-update-bar\s*\{[^}]*flex-direction:\s*column/);
  assert.match(inboxDetailCss, /\.market-bar-acts\s+\.btn,\s*\.ext-update-bar\s+\.btn\s*\{[^}]*flex:\s*0\s+0\s+auto[^}]*height:\s*var\(--ctl-h\)/);
  assert.match(inboxDetailCss, /\.market-bar-acts\s+\.btn::after,\s*\.ext-update-bar\s+\.btn::after\s*\{[^}]*--hit-min/);

  assert.doesNotMatch(monitorCss, /\.mon-banner-acts\s+\.btn\s*\{[^}]*flex:\s*1\b/);
  assert.match(monitorCss, /\.mon-banner-acts\s+\.btn\s*\{[^}]*flex:\s*0\s+0\s+auto[^}]*height:\s*var\(--ctl-h\)/);
  assert.match(monitorCss, /\.mon-banner-acts\s+\.btn::after\s*\{[^}]*--hit-min/);
});

function makePickerHarness({ isEn = false } = {}) {
  let langEn = isEn;
  let registered = null;
  let activeElement = null;
  let popItems = [];
  const makeEl = (tag) => {
    const attrs = new Map();
    const classes = new Set();
    const listeners = new Map();
    const el = {
      tagName: tag.toUpperCase(),
      className: "",
      dataset: {},
      hidden: false,
      disabled: false,
      title: "",
      tabIndex: 0,
      innerHTML: "",
      textContent: "",
      style: {},
      isConnected: true,
      parentNode: null,
      children: [],
      options: [],
      selectedOptions: [],
      selectedIndex: 0,
      offsetWidth: 120,
      offsetHeight: 160,
      _pv: { innerHTML: "" },
      _dispatched: [],
      classList: {
        add(...xs) { xs.forEach((x) => classes.add(x)); },
        remove(...xs) { xs.forEach((x) => classes.delete(x)); },
        toggle(x, on) { if (on === undefined) { classes.has(x) ? classes.delete(x) : classes.add(x); } else if (on) classes.add(x); else classes.delete(x); },
        contains(x) { return classes.has(x); },
      },
      setAttribute(k, v) { attrs.set(k, String(v)); },
      getAttribute(k) { return attrs.has(k) ? attrs.get(k) : null; },
      removeAttribute(k) { attrs.delete(k); },
      hasAttribute(k) { return attrs.has(k); },
      addEventListener(type, fn) { listeners.set(type, fn); },
      dispatchEvent(ev) {
        el._dispatched.push(ev.type);
        listeners.get(ev.type)?.(ev);
      },
      triggerKey(key, extra = {}) {
        let prevented = false;
        const ev = { key, ctrlKey: false, metaKey: false, altKey: false, shiftKey: false, preventDefault() { prevented = true; }, stopPropagation() {}, ...extra };
        listeners.get("keydown")?.(ev);
        return { prevented };
      },
      append(...nodes) { for (const n of nodes) { n.parentNode = el; el.children.push(n); } },
      after() {},
      closest() { return null; },
      focus() { activeElement = el; },
      scrollIntoView() {},
      getBoundingClientRect() { return { left: 20, top: 200, bottom: 228, width: 120, height: 32 }; },
      querySelector(sel) {
        if (sel === ".pv") return el._pv;
        if (sel === ".pl > span") return { textContent: el.textContent };
        return null;
      },
      querySelectorAll() { return []; },
    };
    return el;
  };
  const body = makeEl("body");
  const doc = {
    body,
    get activeElement() { return activeElement; },
    set activeElement(v) { activeElement = v; },
    createElement: (tag) => makeEl(tag),
    addEventListener() {},
  };
  const ctx = {
    document: doc,
    window: null,
    globalThis: null,
    innerWidth: 1280,
    innerHeight: 800,
    setTimeout,
    clearTimeout,
    addEventListener() {},
    MutationObserver: class { observe() {} },
    Event: class { constructor(type, opts) { this.type = type; this.bubbles = !!opts?.bubbles; } },
    DuomuI18n: { isEn: () => langEn, t: (k) => k },
    duomuApp: { register(fn) { registered = fn; } },
  };
  ctx.window = ctx;
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  vm.runInContext(readWeb("app-pickers.js"), ctx, { filename: "app-pickers.js" });
  const shared = {
    GLYPHS: { claude: "<svg>c</svg>", codex: "<svg>x</svg>", agy: "<svg>a</svg>" },
    ico: () => "",
    esc,
    $: (sel, root) => {
      if (root === exports.pickPop && sel.includes(".po.on")) return popItems.find((it) => it.classList.contains("on")) || null;
      if (root === exports.pickPop && sel.includes(".po")) return popItems[0] || null;
      return null;
    },
    $$: (sel, root) => (root === exports.pickPop && sel.startsWith(".po") ? popItems.filter((it) => !it.disabled) : []),
    narrow: () => false,
    closeAttach() {},
    trackOverlay() {},
    untrackOverlay() {},
  };
  const gen = registered(shared);
  const exports = gen.next().value;
  gen.next();
  const buildPopItems = (sel) => {
    popItems = sel.options.map((o, idx) => {
      const btn = makeEl("button");
      btn.textContent = o.textContent;
      btn.dataset = { i: String(idx) };
      btn.disabled = !!o.disabled;
      if (idx === sel.selectedIndex) btn.classList.add("on");
      return btn;
    });
  };
  const origOpenPick = exports.openPick;
  return {
    ...exports,
    doc,
    setLangEn(v) { langEn = v; },
    getPopItems: () => popItems,
    openWithItems(sel) {
      buildPopItems(sel);
      origOpenPick(sel);
    },
    makeSelect({ dataset = {}, ariaLabel = "", title = "", options = [], groups = null, selectedIndex = 0 } = {}) {
      const sel = makeEl("select");
      sel.dataset = { ...dataset };
      sel.title = title;
      if (ariaLabel) sel.setAttribute("aria-label", ariaLabel);
      const makeOpt = (o, idx, parentGroup = null) => ({
        tagName: "OPTION",
        index: idx,
        value: o.value ?? "",
        textContent: o.text ?? "",
        dataset: { ...(o.dataset || {}) },
        get selected() { return sel.selectedIndex === idx; },
        disabled: !!o.disabled,
        title: o.title || "",
        parentElement: parentGroup,
        closest(selector) {
          if (selector === "optgroup[disabled]") return parentGroup?.disabled ? parentGroup : null;
          return null;
        },
      });
      if (groups) {
        const flat = [];
        sel.children = groups.map((g) => {
          const og = {
            tagName: "OPTGROUP",
            label: g.label,
            disabled: !!g.disabled,
            dataset: { ...(g.dataset || {}) },
            children: [],
            contains(node) { return this.children.includes(node); },
          };
          og.children = (g.options || []).map((o) => {
            const opt = makeOpt(o, flat.length, og);
            flat.push(opt);
            return opt;
          });
          return og;
        });
        sel.options = flat;
      } else {
        sel.options = options.map((o, idx) => makeOpt(o, idx, null));
        sel.children = sel.options;
      }
      sel.selectedIndex = selectedIndex;
      Object.defineProperty(sel, "selectedOptions", {
        get() { return sel.options[sel.selectedIndex] ? [sel.options[sel.selectedIndex]] : []; },
      });
      return sel;
    },
  };
}

test("enhanced pickers preserve field accessible names and row context across locales", () => {
  const h = makePickerHarness({ isEn: false });
  const primary = h.makeSelect({
    dataset: { title: "主通道账号" },
    options: [{ value: "single", text: "单账号" }, { value: "pool", text: "多账号池" }],
    selectedIndex: 1,
  });
  h.enhance(primary);
  assert.equal(primary._pick.getAttribute("aria-label"), "主通道账号：多账号池");

  const slotAgent = h.makeSelect({
    dataset: { title: "Agent" },
    ariaLabel: "备用 #1 Agent",
    title: "Codex",
    options: [{ value: "claude", text: "Claude" }, { value: "codex", text: "Codex" }, { value: "antigravity", text: "Antigravity" }],
    selectedIndex: 1,
  });
  h.enhance(slotAgent);
  assert.equal(slotAgent._pick.getAttribute("aria-label"), "备用 #1 Agent：Codex");
  assert.equal(slotAgent._pick.title, "Codex");

  h.setLangEn(true);
  slotAgent.setAttribute("aria-label", "Backup #2 Agent");
  slotAgent.selectedIndex = 2;
  h.syncPick(slotAgent);
  assert.equal(slotAgent._pick.getAttribute("aria-label"), "Backup #2 Agent: Antigravity");

  const { exports } = fixture({
    AGENT_KINDS: [["claude", "Claude"], ["codex", "Codex"], ["agy", "Antigravity"]],
    aliasKind: (kind) => kind === "agy" ? "antigravity" : kind,
    aliasOpts: (_list, alias) => `<option value="${esc(alias)}" selected>${esc(alias || "-")}</option>`,
    machineChoices: () => [{ id: "", name: "hub" }],
    machineOptions: () => `<option value="" selected>hub</option>`,
  });
  const html = exports.routerFailoverSettingsHTML({
    enabled: true,
    chain: [{ id: "fb_1", enabled: true, kind: "codex", alias: "codex-pool", machine: "", account_mode: "pool", same_alias_max_retries: 2 }],
  });
  assert.match(html, /data-slot-field="kind"[^>]*aria-label="fallback\.slotField 1,Agent"/);
  assert.match(html, /data-slot-field="alias"[^>]*aria-label="fallback\.slotField 1,Alias"/);
});

test("enhanced pickers support Home, End, first-letter jump and single-Tab handoff", () => {
  const h = makePickerHarness();
  const sel = h.makeSelect({
    dataset: { title: "Agent" },
    ariaLabel: "备用 #1 Agent",
    options: [
      { value: "claude", text: "Claude" },
      { value: "codex", text: "Codex" },
      { value: "antigravity", text: "Antigravity" },
    ],
    selectedIndex: 1,
  });
  h.enhance(sel);

  // Closed button supports typeahead, Home and End just like native <select>.
  sel._pick.focus();
  assert.equal(sel._pick.triggerKey("a").prevented, true);
  assert.equal(sel.selectedIndex, 2);
  assert.equal(sel._pick.getAttribute("aria-label"), "备用 #1 Agent：Antigravity");
  assert.ok(sel._dispatched.includes("change"));

  assert.equal(sel._pick.triggerKey("Home").prevented, true);
  assert.equal(sel.selectedIndex, 0);

  assert.equal(sel._pick.triggerKey("End").prevented, true);
  assert.equal(sel.selectedIndex, 2);

  // Open menu supports typeahead, Home, End, Escape and non-blocking Tab handoff.
  sel.selectedIndex = 1;
  h.syncPick(sel);
  h.openWithItems(sel);
  const items = h.getPopItems();
  assert.equal(h.doc.activeElement, items[1]);

  assert.equal(h.pickPop.triggerKey("a").prevented, true);
  assert.equal(h.doc.activeElement, items[2]);

  assert.equal(h.pickPop.triggerKey("Home").prevented, true);
  assert.equal(h.doc.activeElement, items[0]);

  assert.equal(h.pickPop.triggerKey("End").prevented, true);
  assert.equal(h.doc.activeElement, items[2]);

  // Tab closes menu, restores focus to the trigger button synchronously, and lets browser advance focus once.
  const tab = h.pickPop.triggerKey("Tab");
  assert.equal(tab.prevented, false);
  assert.equal(h.pickPop.hidden, true);
  assert.equal(h.doc.activeElement, sel._pick);

  // Escape prevents default and keeps focus on the trigger button.
  h.openWithItems(sel);
  const escRes = h.pickPop.triggerKey("Escape");
  assert.equal(escRes.prevented, true);
  assert.equal(h.pickPop.hidden, true);
  assert.equal(h.doc.activeElement, sel._pick);
});

test("enhanced pickers never navigate into or select options inside disabled optgroups", () => {
  const h = makePickerHarness();
  const sel = h.makeSelect({
    dataset: { title: "派活 Agent" },
    groups: [
      {
        label: "Disabled First",
        disabled: true,
        options: [{ value: "first:a", text: "Alpha Disabled" }],
      },
      {
        label: "Codex",
        disabled: false,
        options: [
          { value: "codex:a:cx", text: "cx" },
          { value: "codex:m:gpt", text: "GPT-5" },
        ],
      },
      {
        label: "Antigravity",
        disabled: true,
        options: [
          { value: "agy:m:gemini-4-pro", text: "Gemini 4 Pro" },
          { value: "agy:m:gemini-4-flash", text: "Gemini 4 Flash" },
        ],
      },
    ],
    selectedIndex: 1,
  });
  h.enhance(sel);
  sel._pick.focus();

  // Closed End must stop on last enabled option (GPT-5), not enter disabled Antigravity optgroup.
  assert.equal(sel._pick.triggerKey("End").prevented, true);
  assert.equal(sel.options[sel.selectedIndex].value, "codex:m:gpt");

  // Closed Home must stop on first enabled option (cx), not enter disabled first optgroup.
  assert.equal(sel._pick.triggerKey("Home").prevented, true);
  assert.equal(sel.options[sel.selectedIndex].value, "codex:a:cx");

  // Closed typeahead for disabled optgroup labels ('a' for Alpha, 'g' for Gemini) must only match enabled options, never disabled optgroups.
  assert.equal(sel._pick.triggerKey("a").prevented, true);
  assert.equal(sel.options[sel.selectedIndex].value, "codex:a:cx");
  assert.equal(sel._pick.triggerKey("g").prevented, true);
  assert.equal(sel.options[sel.selectedIndex].value, "codex:m:gpt");
  assert.equal(sel._pick.triggerKey("g").prevented, true);
  assert.equal(sel.options[sel.selectedIndex].value, "codex:m:gpt");

  // Open non-drill menu renders disabled attribute on options inside disabled optgroups.
  h.openPick(sel);
  assert.match(h.pickPop.innerHTML, /data-i="0"\s+disabled/);
  assert.match(h.pickPop.innerHTML, /data-i="3"\s+disabled/);
  assert.match(h.pickPop.innerHTML, /data-i="4"\s+disabled/);
  assert.doesNotMatch(h.pickPop.innerHTML, /data-i="1"\s+disabled/);
  assert.doesNotMatch(h.pickPop.innerHTML, /data-i="2"\s+disabled/);
  h.closePick();

  // Drill mode keeps disabled optgroups disabled and skips them on Home/End/typeahead.
  sel.dataset.drill = "";
  h.openPick(sel);
  assert.match(h.pickPop.innerHTML, /data-g="0"[^>]*disabled/);
  assert.doesNotMatch(h.pickPop.innerHTML, /data-g="1"[^>]*disabled/);
  assert.match(h.pickPop.innerHTML, /data-g="2"[^>]*disabled/);
  h.closePick();
});

test("adding and removing failover backup slots restores focus to visible picker or add button", async () => {
  const focusLog = [];
  const makeButton = (id) => ({
    id,
    disabled: false,
    attrs: new Map(),
    setAttribute(k, v) { this.attrs.set(k, String(v)); },
    getAttribute(k) { return this.attrs.get(k) ?? null; },
    focus() { focusLog.push(id); },
  });
  const makeSelect = (field, id) => {
    const attrs = new Map([["data-slot-field", field]]);
    const sel = {
      value: field === "kind" ? "codex" : field === "retry" ? "0" : "",
      dataset: { slotField: field, title: field === "kind" ? "Agent" : field },
      options: [{ textContent: "Codex" }],
      selectedOptions: [{ textContent: "Codex" }],
      innerHTML: "",
      title: "",
      _pick: null,
      setAttribute(k, v) { attrs.set(k, String(v)); },
      getAttribute(k) { return attrs.get(k) ?? null; },
      focus() {
        // Hidden <select class="picked"> cannot take focus in real browsers.
        if (!this._pick) focusLog.push(`hidden:${id}`);
      },
    };
    return sel;
  };
  let rowSeq = 0;
  const makeRow = (id, chain) => {
    const rowId = id || `row_${++rowSeq}`;
    const enabled = { checked: true, setAttribute() {}, focus() { focusLog.push(`enabled:${rowId}`); } };
    const fields = {
      enabled,
      kind: makeSelect("kind", rowId),
      alias: makeSelect("alias", rowId),
      model: makeSelect("model", rowId),
      machine: makeSelect("machine", rowId),
      retry: makeSelect("retry", rowId),
    };
    const actions = { up: makeButton(`up:${rowId}`), down: makeButton(`down:${rowId}`), remove: makeButton(`remove:${rowId}`) };
    const idxSpan = { textContent: "#1" };
    const status = { innerHTML: "", _html: "" };
    const row = {
      dataset: { slotId: rowId, initial: JSON.stringify({ id: rowId, kind: "codex", alias: "", machine: "", enabled: true }) },
      isConnected: true,
      classList: { toggle() {} },
      get nextElementSibling() { const i = chain.children.indexOf(row); return chain.children[i + 1] || null; },
      get previousElementSibling() { const i = chain.children.indexOf(row); return chain.children[i - 1] || null; },
      remove() {
        const i = chain.children.indexOf(row);
        if (i >= 0) chain.children.splice(i, 1);
        row.isConnected = false;
      },
      querySelector(sel) {
        const field = sel.match(/\[data-slot-field="([^"]+)"\]/)?.[1];
        if (field) return fields[field];
        const act = sel.match(/\[data-slot-action="([^"]+)"\]/)?.[1];
        if (act) return actions[act];
        if (sel === ".fb-idx span") return idxSpan;
        if (sel === "[data-slot-status]") return status;
        return null;
      },
      querySelectorAll(sel) {
        if (sel === "select") return [fields.kind, fields.alias, fields.model, fields.machine, fields.retry];
        return [];
      },
    };
    return row;
  };

  const chain = {
    children: [],
    get lastElementChild() { return this.children.at(-1) || null; },
    insertAdjacentHTML(_pos, _html) { this.children.push(makeRow(null, this)); },
    insertBefore() {},
    addEventListener() {},
    querySelectorAll(sel) { return sel === ".fb-row" ? [...this.children] : []; },
  };
  const addBtn = makeButton("add-slot");
  const emptyEl = { hidden: false };
  const headEl = { hidden: true };
  let clickHandler = null;
  const section = {
    addEventListener(type, fn) { if (type === "click") clickHandler = fn; },
    querySelector(sel) {
      if (sel === ".fb-chain") return chain;
      if (sel === ".fb-empty") return emptyEl;
      if (sel === ".fb-list-head") return headEl;
      if (sel === '[data-slot-action="add"]') return addBtn;
      if (sel === "[data-fallback-cooldown]") return null;
      return null;
    },
    querySelectorAll(sel) { return sel === ".fb-row" ? [...chain.children] : []; },
  };
  const enhance = (sel) => {
    if (!sel._pick) sel._pick = makeButton(`pick:${sel.dataset.slotField}:${sel._rowTag || rowSeq}`);
  };
  const form = {
    isConnected: true,
    router_kind: { value: "claude" },
    router_alias: { value: "" },
    router_machine: { value: "" },
    failover_enabled: { checked: true },
    failover_primary_mode: { value: "single", addEventListener() {} },
    failover_primary_retry: { value: "0", dataset: {} },
    failover_base_cooldown: { value: "15" },
    failover_auto_restore: { value: "prompt" },
    addEventListener() {},
    querySelector(sel) {
      if (sel === "#router-failover-settings") return section;
      if (sel === "[data-fallback-primary-hint]") return { hidden: true };
      return null;
    },
    _updateSettingsActions() {},
  };

  const { exports } = fixture({
    AGENT_KINDS: [["claude", "Claude"], ["codex", "Codex"]],
    aliasKind: (k) => k,
    aliasOpts: () => `<option value="">-</option>`,
    aliasesOn: async () => [],
    aliasesOfKind: () => [],
    keptAlias: () => "",
    fillModelPicker: async () => null,
    machineChoices: () => [{ id: "", name: "hub" }],
    machineOptions: () => `<option value="">hub</option>`,
    sup: { router: { fallback: {} } },
    $: () => null,
    enhance,
    syncPick() {},
    ask: async () => true,
  });

  exports.bindRouterFailoverSettings(form, () => ({}));

  // 1) Add from empty chain -> focuses visible kind .pick of row 1
  const addClick = { target: { closest: (s) => s === "[data-slot-action]" ? { dataset: { slotAction: "add" }, disabled: false, getAttribute: () => null } : null } };
  await clickHandler(addClick);
  assert.equal(focusLog.at(-1), "pick:kind:1");

  // 2) Add second row -> focuses visible kind .pick of row 2
  await clickHandler(addClick);
  assert.equal(focusLog.at(-1), "pick:kind:2");

  // 3) Remove second row -> focuses adjacent row 1's visible kind .pick
  const row2 = chain.children[1];
  const removeBtn2 = { dataset: { slotAction: "remove" }, disabled: false, getAttribute: () => null, closest: (s) => s === ".fb-row" ? row2 : null };
  await clickHandler({ target: { closest: (s) => s === "[data-slot-action]" ? removeBtn2 : null } });
  assert.equal(focusLog.at(-1), "pick:kind:1");

  // 4) Remove last remaining row -> focuses enabled add button
  const row1 = chain.children[0];
  const removeBtn1 = { dataset: { slotAction: "remove" }, disabled: false, getAttribute: () => null, closest: (s) => s === ".fb-row" ? row1 : null };
  await clickHandler({ target: { closest: (s) => s === "[data-slot-action]" ? removeBtn1 : null } });
  assert.equal(focusLog.at(-1), "add-slot");
  assert.equal(addBtn.disabled, false);
});

test("complex_alias probe error distinguishes active backup from exhausted and settings check in zh/en", async () => {
  const runBar = async (phase, action = "probe-primary") => {
    const toasts = [];
    const { events } = fixture({
      sup: { router: { fallback: { phase, switch_gen: 2, primary: { kind: "agy", alias: "complex" } } } },
      api: async () => ({ status: "error", reason: "raw", reason_code: "complex_alias" }),
      busy() {},
      toast(msg, tone) { toasts.push({ msg, tone }); },
      ask: async () => { throw new Error("complex_alias must not open confirmation"); },
    });
    const button = {
      disabled: false,
      textContent: "Probe",
      dataset: { fallbackAction: action },
      closest(sel) { return sel === "[data-fallback-action]" ? button : null; },
    };
    await events.click({ target: button });
    return toasts;
  };

  assert.deepEqual(await runBar("active", "probe-primary"), [{ msg: "fallback.complexAliasKeepBackup", tone: "attn" }]);
  assert.deepEqual(await runBar("primary_ready", "restore"), [{ msg: "fallback.complexAliasKeepBackup", tone: "attn" }]);
  assert.deepEqual(await runBar("exhausted", "probe-primary"), [{ msg: "fallback.complexAlias", tone: "attn" }]);

  // In-flight probe when SSE clears router.fallback or transitions to exhausted before response/error arrives.
  const runInFlightTransition = async ({ nextFallback, reject = false }) => {
    const toasts = [];
    const sup = { router: { fallback: { phase: "active", switch_gen: 2, primary: { kind: "agy", alias: "complex" } } } };
    let settle;
    const { events } = fixture({
      sup,
      api: () => new Promise((resolve, rejectFn) => { settle = { resolve, rejectFn }; }),
      busy() {},
      toast(msg, tone) { toasts.push({ msg, tone }); },
      ask: async () => { throw new Error("complex_alias must not open confirmation"); },
    });
    const button = {
      disabled: false,
      textContent: "Probe",
      dataset: { fallbackAction: "probe-primary" },
      closest(sel) { return sel === "[data-fallback-action]" ? button : null; },
    };
    const clickPromise = events.click({ target: button });
    if (nextFallback === undefined) delete sup.router.fallback;
    else sup.router.fallback = nextFallback;
    if (reject) {
      const err = new Error("failed");
      err.data = { status: "error", reason: "raw", reason_code: "complex_alias" };
      settle.rejectFn(err);
    } else {
      settle.resolve({ status: "error", reason: "raw", reason_code: "complex_alias" });
    }
    await clickPromise;
    return toasts;
  };

  assert.deepEqual(await runInFlightTransition({ nextFallback: undefined }), [{ msg: "fallback.complexAlias", tone: "attn" }]);
  assert.deepEqual(await runInFlightTransition({ nextFallback: null }), [{ msg: "fallback.complexAlias", tone: "attn" }]);
  assert.deepEqual(
    await runInFlightTransition({ nextFallback: { phase: "exhausted", switch_gen: 3, primary: { kind: "agy", alias: "complex" } } }),
    [{ msg: "fallback.complexAlias", tone: "attn" }],
  );
  assert.deepEqual(await runInFlightTransition({ nextFallback: undefined, reject: true }), [{ msg: "fallback.complexAlias", tone: "attn" }]);
  assert.deepEqual(
    await runInFlightTransition({ nextFallback: { phase: "active", switch_gen: 2, primary: { kind: "agy", alias: "complex" } }, reject: true }),
    [{ msg: "fallback.complexAliasKeepBackup", tone: "attn" }],
  );

  // Settings draft check must also use the neutral copy even if fallback is active or normal.
  let clickHandler;
  const toasts = [];
  const section = {
    querySelector(sel) {
      if (sel === ".fb-chain") return { addEventListener() {}, querySelectorAll: () => [] };
      if (sel === ".fb-empty") return { hidden: true };
      if (sel === ".fb-list-head") return { hidden: true };
      if (sel === '[data-slot-action="add"]') return { disabled: false };
      if (sel === "[data-fallback-cooldown]") return { hidden: true, dataset: {}, innerHTML: "" };
      return null;
    },
    querySelectorAll: () => [],
    addEventListener(type, fn) { if (type === "click") clickHandler = fn; },
  };
  const form = {
    isConnected: true,
    reportValidity: () => true,
    router_kind: { value: "antigravity" },
    router_alias: { value: "complex" },
    router_machine: { value: "" },
    failover_enabled: { checked: true },
    failover_primary_mode: { value: "single", addEventListener() {} },
    failover_primary_retry: { value: "0", dataset: {} },
    addEventListener() {},
    querySelector(sel) {
      if (sel === "#router-failover-settings") return section;
      if (sel === "[data-fallback-primary-hint]") return { hidden: true };
      return null;
    },
  };
  const { exports } = fixture({
    AGENT_KINDS: [["claude", "Claude"], ["codex", "Codex"], ["agy", "Antigravity"]],
    aliasKind: (k) => k === "agy" ? "antigravity" : k,
    aliasesOn: async () => [],
    sup: { router: { fallback: { phase: "exhausted" } } },
    $: (sel) => sel === "#router-failover-settings" ? section : null,
    busy() {},
    toast: (msg, tone) => toasts.push({ msg, tone }),
    api: async () => ({ primary: { status: "error", reason: "raw", reason_code: "complex_alias" }, chain: [] }),
  });
  exports.bindRouterFailoverSettings(form, () => ({ router_kind: "antigravity" }));
  const checkBtn = { dataset: { slotAction: "check" }, disabled: false, getAttribute: () => null };
  await clickHandler({ target: { closest: (s) => s === "[data-slot-action]" ? checkBtn : null } });
  assert.deepEqual(toasts, [{ msg: "fallback.complexAlias", tone: "attn" }]);

  // Verify actual zh/en i18n strings: neutral copy never claims backup is running.
  const dict = {};
  const i18nSrc = readFileSync(new URL("../../web/i18n-chat.js", import.meta.url), "utf8");
  vm.runInNewContext(i18nSrc, { globalThis: { DuomuI18n: { add(entries) { Object.assign(dict, entries); } } } });
  const [zhNeutral, enNeutral] = dict["fallback.complexAlias"] || [];
  const [zhKeep, enKeep] = dict["fallback.complexAliasKeepBackup"] || [];
  assert.ok(zhNeutral && enNeutral, "neutral fallback.complexAlias must exist in zh and en");
  assert.doesNotMatch(zhNeutral, /备用/);
  assert.doesNotMatch(enNeutral, /backup/i);
  assert.ok(zhKeep && enKeep, "fallback.complexAliasKeepBackup must exist in zh and en");
  assert.match(zhKeep, /备用/);
  assert.match(enKeep, /backup/i);
});

test("dispatch failover section reuses .fb-section without auto_restore, uses .pick, and probes dispatch API", async () => {
  const { exports } = fixture({
    AGENT_KINDS: [["claude", "Claude"], ["codex", "Codex"], ["agy", "Antigravity"]],
    aliasKind: (kind) => kind === "agy" ? "antigravity" : kind,
    aliasOpts: (_list, alias) => `<option value="${esc(alias)}" selected>${esc(alias || "-")}</option>`,
    machineChoices: () => [{ id: "", name: "hub" }],
    machineOptions: () => `<option value="" selected>hub</option>`,
  });
  const primary = exports.dispatchFailoverPrimaryHTML({ primary_account_mode: "pool", primary_same_alias_retries: 2 });
  const settings = exports.dispatchFailoverSettingsHTML({
    enabled: true,
    base_cooldown_minutes: 15,
    chain: [{ id: "dfb_1", enabled: true, kind: "claude", alias: "ccf", machine: "", account_mode: "pool", same_alias_max_retries: 2 }],
  });
  assert.match(primary, /name="dispatch_failover_primary_mode"/);
  assert.match(primary, /name="dispatch_failover_primary_retry"/);
  assert.match(settings, /id="dispatch-failover-settings"/);
  assert.match(settings, /class="card set-sec fb-section"/);
  assert.match(settings, /name="dispatch_failover_enabled"/);
  assert.match(settings, /name="dispatch_failover_base_cooldown"/);
  assert.doesNotMatch(settings, /dispatch_failover_auto_restore/, "dispatch fallback must omit auto_restore");
  assert.doesNotMatch(settings, /\bdata-native\b/, "dispatch fallback must use .pick");
  assert.doesNotMatch(primary, /\bdata-native\b/, "dispatch primary row must use .pick");

  // values() omits auto_restore and reads dispatch_failover_* form fields cleanly.
  const option = (value) => ({ value: String(value) });
  const fields = { enabled: { checked: true }, kind: option("claude"), alias: option("ccf"), model: { value: "", dataset: {} }, machine: option(""), retry: option(2) };
  const row = {
    dataset: { slotId: "dfb_1", initial: JSON.stringify({ kind: "claude", alias: "ccf" }) },
    querySelector: (selector) => fields[selector.match(/"([^"]+)"/)?.[1]],
  };
  const section = { querySelectorAll: () => [row] };
  const form = {
    querySelector: (sel) => sel === "#dispatch-failover-settings" ? section : null,
    dispatch_failover_enabled: { checked: true },
    dispatch_failover_primary_mode: option("pool"),
    dispatch_failover_primary_retry: option(2),
    dispatch_failover_base_cooldown: option(30),
  };
  const val = exports.dispatchFailoverValues(form);
  assert.equal(val.enabled, true);
  assert.equal(val.primary_account_mode, "pool");
  assert.equal(val.primary_same_alias_retries, 2);
  assert.equal(val.base_cooldown_minutes, 30);
  assert.equal("auto_restore" in val, false);
  assert.equal(val.chain.length, 1);
  assert.equal(val.chain[0].id, "dfb_1");
});
