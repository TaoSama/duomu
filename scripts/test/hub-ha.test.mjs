import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import path from "node:path";
import test from "node:test";
import vm from "node:vm";
import { fileURLToPath } from "node:url";

const root = path.resolve(fileURLToPath(new URL("../..", import.meta.url)));

function loadI18n() {
  const ctx = { window: {}, globalThis: {} };
  ctx.window = ctx;
  ctx.globalThis = ctx;
  for (const name of ["i18n.js", "i18n-core.js", "i18n-settings.js", "i18n-ha.js"]) {
    vm.runInNewContext(readFileSync(path.join(root, "web", name), "utf8"), ctx);
  }
  return ctx.DuomuI18n;
}

test("every t(...) key referenced in web/app-ha.js and app-ha-drill.js exists in DuomuI18n dictionary", () => {
  const i18n = loadI18n();
  const src = ["app-ha.js", "app-ha-drill.js"].map((f) => readFileSync(path.join(root, "web", f), "utf8")).join("\n");
  const keys = [...src.matchAll(/\bt\("([a-zA-Z0-9_.-]+)"/g)].map((m) => m[1]);
  assert.ok(keys.length >= 60);
  for (const k of new Set(keys)) {
    assert.equal(i18n.has(k), true, `missing i18n key referenced in app-ha.js: ${k}`);
  }
});

test("HA i18n dictionary provides complete zh/en parity with zero Chinese chars in EN", () => {
  const i18n = loadI18n();
  const src = readFileSync(path.join(root, "web/i18n-ha.js"), "utf8");
  assert.doesNotMatch(src, /主站|主 Hub|主入口|primary (?:hub|site|server)\b/i);
  const keyMatches = [...src.matchAll(/"((?:ha|haDrill)\.[^"]+)":/g)].map((m) => m[1]);
  assert.ok(keyMatches.length >= 60, `expected >= 60 HA i18n keys, got ${keyMatches.length}`);

  i18n.setLang("en", { persist: false });
  for (const key of new Set(keyMatches)) {
    const val = i18n.t(key, {
      n: 2, sec: 3, min: 10, ms: 48, days: 3, hm: "12:00", size: "241 MB",
      name: "standby-a", from: "hub-a", to: "standby-a", host: "hub.example.com",
      primary: "hub-a", standby: "standby-a", ver: "v0.2.42", step: "1",
      dir: "~/.duomu-cold-backup", when: "today 12:00", machine: "macbook",
      free: "186", err: "timeout", a: "4.6", b: "1.5", reason: "-", time: "3",
    });
    assert.notEqual(val, key, `missing EN translation for ${key}`);
    assert.equal(/[\u4e00-\u9fff]/.test(val), false, `EN translation for ${key} leaked CJK: ${val}`);
  }

  i18n.setLang("zh", { persist: false });
  for (const key of new Set(keyMatches)) {
    const val = i18n.t(key, {
      n: 2, sec: 3, min: 10, ms: 48, days: 3, hm: "12:00", size: "241 MB",
      name: "standby-a", from: "hub-a", to: "standby-a", host: "hub.example.com",
      primary: "hub-a", standby: "standby-a", ver: "v0.2.42", step: "1",
      dir: "~/.duomu-cold-backup", when: "今天 12:00", machine: "macbook",
      free: "186", err: "timeout", a: "4.6", b: "1.5", reason: "-", time: "3",
    });
    assert.notEqual(val, key, `missing ZH translation for ${key}`);
  }
});

test("index.html includes HA static assets for automatic SW shell precaching", () => {
  const html = readFileSync(path.join(root, "web/index.html"), "utf8");
  assert.match(html, /href="\/app-ha\.css"/);
  assert.match(html, /src="\/i18n-ha\.js"/);
  assert.match(html, /src="\/app-ha\.js"/);
});

test("app-pickers.js assigns #pick-pop and clears DOM on closePick and language change (R2 P2)", () => {
  const src = readFileSync(path.join(root, "web/app-pickers.js"), "utf8");
  assert.match(src, /pickPop\.id\s*=\s*"pick-pop"/);
  assert.match(src, /function closePick\([^)]*\)[\s\S]*?pickPop\.innerHTML\s*=\s*""/);
  assert.match(src, /DuomuI18n\?\.onChange\?\.\(\(\)\s*=>\s*\{[\s\S]*?pickPop\.innerHTML\s*=\s*""/);
});

test("app-ha.js sanitizes standby startup command template with <HA_PEER_TOKEN>", () => {
  const src = readFileSync(path.join(root, "web/app-ha.js"), "utf8");
  assert.match(src, /--ha-token <HA_PEER_TOKEN>/);
  assert.match(src, /https:\/\/standby\.example\.com/);
});

test("HA i18n dictionary removes outdated 1-5s RPO and WAL lag copy in zh and en", () => {
  const src = readFileSync(path.join(root, "web/i18n-ha.js"), "utf8");
  assert.equal(/1[–-]5s/.test(src), false, "i18n-ha.js must not promise outdated 1-5s RPO");
  assert.equal(/\bWAL\b/.test(src), false, "i18n-ha.js must not refer to outdated WAL lag target");
  const i18n = loadI18n();
  i18n.setLang("zh", { persist: false });
  assert.match(i18n.t("haBanner.lagReason", { threshold: 180 }), /180s/);
  i18n.setLang("en", { persist: false });
  assert.match(i18n.t("haBanner.lagReason", { threshold: 180 }), /180s/);
  assert.equal(/[\u4e00-\u9fff]/.test(i18n.t("haBanner.lagReason", { threshold: 180 })), false);
  assert.equal(i18n.has("ha.statusUnsynced"), true);
  assert.equal(i18n.has("ha.statusUnsyncedNoMs"), true);
  assert.equal(/[\u4e00-\u9fff]/.test(i18n.t("ha.statusUnsynced", { ms: 55 })), false);
  assert.equal(/[\u4e00-\u9fff]/.test(i18n.t("ha.statusUnsyncedNoMs")), false);
});
