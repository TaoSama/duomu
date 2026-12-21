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
    window: {}, console, document: { documentElement: { dataset: {} }, addEventListener(type, handler) { events[type] = handler; } },
    duomuApp: { register: (mod) => { registered = mod; } },
    DuomuI18n: {
      add() {},
      t: (key, vars) => [key, vars && Object.values(vars).join(",")].filter(Boolean).join(" "),
    },
  });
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
  const fields = { enabled: { checked: true }, kind: option("codex"), alias: option(""), machine: option(""), retry: option(0) };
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
  assert.match(display("active").actions.join(""), /data-fallback-action="probe-primary".*data-fallback-action="restore"/);
  assert.equal(display("primary_ready", { ready_dismissed_at: "0001-01-01T00:00:00Z" }).tone, "ready");
  assert.equal(display("primary_ready", { ready_dismissed_at: new Date().toISOString() }).tone, "neutral");
  assert.equal(display("exhausted").tone, "danger");
  assert.match(display("exhausted").actions.join(""), /data-fallback-settings-link/);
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
    const fallback = { phase: "exhausted", switch_gen: 2 };
    const { events } = fixture({
      sup: { router: { fallback } }, busy() {}, toast() {},
      api: async (path) => {
        calls.push(path.split("/").at(-1));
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
  const routerCss = readWeb("app-router.css");
  const i18nSettings = readWeb("i18n-settings.js");
  const autoSettings = readWeb("app-automation-settings.js");

  assert.doesNotMatch(settingsCss, /\.fb-cell\s+select\[data-native\]/, "native select padding-inline override causes chevron collision");
  assert.match(settingsCss, /\.fb-status\s+small\s*\{[^}]*font-size:\s*var\(--fs-small\)/, "helper hint under status pill must stay >= 12px (--fs-small)");
  assert.match(settingsCss, /\.fb-list-head\s*\{[^}]*font-weight:\s*var\(--fw-strong\)/, "table header weight must match sibling settings labels");
  assert.match(settingsCss, /\.fb-row\s+\.fb-idx\s*\{[^}]*font-size:\s*var\(--fs-meta\)/, "slot index should use --fs-meta to match .set-sec .check");
  assert.match(settingsCss, /\.set-grid\.three\.fb-primary\s*\{[^}]*grid-template-columns:/, "3-column primary failover grid must outrank .set-grid.three");
  assert.match(settingsCss, /@container\s+settings\s*\(max-width:\s*680px\)\s*\{[\s\S]*?\.fb-row\s*\{\s*grid-template-columns:\s*repeat\(2,\s*minmax\(0,\s*1fr\)\)/, "half-screen container must switch backup rows to 2 columns");
  assert.match(settingsCss, /\.set-sec\.router-settings\s+\.pick:not\(\.compact\),[\s\S]*?#router-failover-settings\s+\.pick\s*\{[^}]*width:\s*100%/, "mobile failover and router pickers must align full-width");
  assert.match(routerCss, /\.router-failover-bar\s*\{[^}]*padding:\s*6px\s+16px/);
  assert.match(routerCss, /@media\s*\(max-width:\s*760px\)[\s\S]*?\.router-failover-bar\s*\{[^}]*padding:\s*8px\s+12px/);
  assert.match(i18nSettings, /"fallback\.onBackup":\s*\["当前由\{backup\}运行"/);
  assert.match(autoSettings, /set-grid\$\{hasRouterMachine \? " three" : ""\} fb-primary/);
});
