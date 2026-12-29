import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import path from "node:path";
import test from "node:test";
import vm from "node:vm";
import { fileURLToPath } from "node:url";

const root = path.resolve(fileURLToPath(new URL("../..", import.meta.url)));

function loadEnv() {
  const ctx = { window: {}, globalThis: {} };
  ctx.window = ctx;
  ctx.globalThis = ctx;
  vm.runInNewContext(readFileSync(path.join(root, "web/i18n.js"), "utf8"), ctx);
  for (const name of readdirSync(path.join(root, "web")).filter((f) => f.startsWith("i18n-") && f.endsWith(".js")).sort()) {
    vm.runInNewContext(readFileSync(path.join(root, "web", name), "utf8"), ctx);
  }
  vm.runInNewContext(readFileSync(path.join(root, "web/conn-state-model.js"), "utf8"), ctx);
  return { i18n: ctx.DuomuI18n, model: ctx.duomuConnState };
}

test("summarizeFleetConn defaults to Option 2 split-count and never mixes offline into restarting", () => {
  const { i18n, model } = loadEnv();
  assert.equal(model.FOOTER_CONN_STYLE, "split-count");
  const items = [
    { id: "", online: true, conn_state: "online" },
    { id: "n1", online: true, conn_state: "online" },
    { id: "n2", online: false, conn_state: "restarting" },
    { id: "n3", online: false, conn_state: "offline" },
  ];

  i18n.setLang("zh", { persist: false });
  const t = (k, v, fb) => i18n.t(k, v, fb);
  const opt2 = model.summarizeFleetConn(items, { t });
  assert.equal(opt2.isSplit, true);
  assert.equal(opt2.steady, 2);
  assert.equal(opt2.transit, 1);
  assert.equal(opt2.offline, 1);
  assert.equal(opt2.footerFullText, "2/4 在线 · 1 重启中");
  assert.equal(opt2.footerShortText, "2/4 · 1 重启");
  assert.equal(opt2.footerFullParts.prefix, "2/4 在线 ");
  assert.equal(opt2.footerFullParts.transit, "· 1 重启中");
  assert.equal(opt2.popoverRatioText, "2/4 在线 · 1 重启中");

  // No restarting machines (only online + offline): never split, never amber
  const idle = model.summarizeFleetConn([
    { id: "", online: true, conn_state: "online" },
    { id: "n1", online: true, conn_state: "online" },
    { id: "n3", online: false, conn_state: "offline" },
  ], { t });
  assert.equal(idle.isSplit, false);
  assert.equal(idle.hasTransit, false);
  assert.equal(idle.footerFullText, "2/3 台电脑在线");
  assert.equal(idle.popoverRatioText, "2/3 在线");

  // Option 1 yellow-total remains available if toggled
  const opt1 = model.summarizeFleetConn(items, { style: "yellow-total", t });
  assert.equal(opt1.activeTotal, 3);
  assert.equal(opt1.hasTransit, true);
  assert.equal(opt1.isSplit, false);
  assert.equal(opt1.footerFullText, "3/4 台电脑在线");
  assert.equal(opt1.popoverRatioText, "3/4 在线");

  i18n.setLang("en", { persist: false });
  const opt2En = model.summarizeFleetConn(items, { t });
  assert.equal(/[\u4e00-\u9fff]/.test(opt2En.footerFullText), false);
  assert.equal(/[\u4e00-\u9fff]/.test(opt2En.footerShortText), false);
  assert.equal(/[\u4e00-\u9fff]/.test(opt2En.popoverRatioText), false);
  assert.match(opt2En.footerFullText, /2\/4.*1 restarting/);
  assert.match(opt2En.footerShortText, /2\/4.*1 rst/);
  assert.equal(model.connDotClass("restarting"), "restarting");
  assert.equal(model.connBadgeInfo({ online: false, conn_state: "restarting" }, t).cls, "is-restarting");
});

test("planFleetRollout orders Hub first, non-Router nodes second, Router node last, offline skipped", () => {
  const { model } = loadEnv();
  const plan = model.planFleetRollout([
    { id: "router-mac", name: "router-mac", local: false, online: true, version: "v0.2.41", outdated: true, is_router: true },
    { id: "node-b", name: "node-b", local: false, online: true, version: "v0.2.41", outdated: true, is_router: false },
    { id: "node-off", name: "node-off", local: false, online: false, version: "v0.2.41", outdated: true, is_router: false },
    { id: "", name: "hub-main", local: true, online: true, version: "v0.2.41", outdated: true, is_router: false },
    { id: "node-a", name: "node-a", local: false, online: true, version: "v0.2.41", outdated: true, is_router: false },
  ], "v0.2.42", "router-mac");

  assert.equal(plan.targetCount, 4);
  assert.deepEqual(
    JSON.parse(JSON.stringify(plan.items.map((x) => [x.id, x.phase, x.status]))),
    [
      ["", 1, "queued"],
      ["node-a", 2, "queued"],
      ["node-b", 2, "queued"],
      ["node-off", 2, "skipped"],
      ["router-mac", 3, "queued"],
    ],
  );
});

test("reconcileRollout never fakes completion and resumes restarting nodes truthfully", () => {
  const { model } = loadEnv();
  const saved = {
    latest: "v0.2.42",
    items: [
      { id: "", name: "hub-main", local: true, phase: 1, status: "done", error: "" },
      { id: "n1", name: "n1", local: false, phase: 2, status: "done", error: "" },
      { id: "n2", name: "n2", local: false, phase: 2, status: "updating", error: "" },
    ],
  };
  const reconciled = model.reconcileRollout(saved, [
    { id: "", local: true, online: true, version: "v0.2.42", conn_state: "online" },
    // n1 was falsely marked done in storage, but backend still reports v0.2.41 -> must revert to queued!
    { id: "n1", local: false, online: true, version: "v0.2.41", conn_state: "online" },
    // n2 is actively restarting on backend -> must stay restarting!
    { id: "n2", local: false, online: false, version: "v0.2.41", conn_state: "restarting" },
  ]);

  assert.equal(reconciled.items[0].status, "done");
  assert.equal(reconciled.items[1].status, "queued");
  assert.equal(reconciled.items[2].status, "restarting");
  const stats = model.rolloutStats(reconciled);
  assert.equal(stats.done, 1);
  assert.equal(stats.running, true);
  assert.equal(stats.allDone, false);
});

test("R2 P1-1/P1-2/P1-4: Hub failure blocks running, offline/unknown never claims all-latest, expired restarting renders offline", () => {
  const { i18n, model } = loadEnv();
  i18n.setLang("zh", { persist: false });
  const t = (k, v, fb) => i18n.t(k, v, fb);

  // P1-1: Primary Hub failed while downstream node still queued -> hubBlocked=true, running=false!
  const hubFailStats = model.rolloutStats({
    latest: "v0.2.42",
    items: [
      { id: "", phase: 1, status: "failed" },
      { id: "n1", phase: 2, status: "queued" },
    ],
  });
  assert.equal(hubFailStats.hubBlocked, true);
  assert.equal(hubFailStats.running, false);
  assert.equal(hubFailStats.activePhase, 0);
  assert.equal(hubFailStats.failed, 1);

  // P1-4a: Only outdated machine is offline -> targetCount=0, skippedCount=1
  const onlyOff = model.planFleetRollout([
    { id: "", local: true, online: true, version: "v0.2.42", outdated: false },
    { id: "n1", local: false, online: false, version: "v0.2.41", outdated: true },
  ], "v0.2.42", "");
  assert.equal(onlyOff.targetCount, 0);
  assert.equal(onlyOff.skippedCount, 1);
  assert.equal(onlyOff.knownLatest, true);

  // P1-4b: Empty latest or empty version -> knownLatest=false / unknownCount>0 (never up_to_date!)
  const unknownLatest = model.planFleetRollout([
    { id: "", local: true, online: true, version: "v0.2.41", outdated: false },
  ], "", "");
  assert.equal(unknownLatest.knownLatest, false);
  assert.equal(unknownLatest.unknownCount, 1);
  assert.equal(unknownLatest.items[0].status, "unknown");

  // R3 P1: Trust backend outdated=false for dev Hub and newer Hub (> latest); skip Hub and queue older node
  const devHubPlan = model.planFleetRollout([
    { id: "", name: "hub", local: true, online: true, version: "dev", outdated: false },
    { id: "macbook", name: "macbook", local: false, online: true, version: "v0.2.41", outdated: true },
    { id: "studio", name: "studio", local: false, online: false, version: "v0.2.41", outdated: false },
  ], "v0.2.42", "");
  assert.equal(devHubPlan.targetCount, 1);
  assert.deepEqual(
    JSON.parse(JSON.stringify(devHubPlan.items.map((x) => [x.id, x.status]))),
    [["", "up_to_date"], ["macbook", "queued"], ["studio", "skipped"]],
  );

  const newerHubPlan = model.planFleetRollout([
    { id: "", name: "hub", local: true, online: true, version: "v0.2.43", outdated: false },
    { id: "macbook", name: "macbook", local: false, online: true, version: "v0.2.41", outdated: true },
  ], "v0.2.42", "");
  assert.equal(newerHubPlan.targetCount, 1);
  assert.deepEqual(
    JSON.parse(JSON.stringify(newerHubPlan.items.map((x) => [x.id, x.status]))),
    [["", "up_to_date"], ["macbook", "queued"]],
  );

  // R3 P2-b: Mixed rollout with unknown-version node finishes cleanly with unverified summary
  const mixedStats = model.rolloutStats({
    latest: "v0.2.42",
    items: [
      { id: "", phase: 1, status: "done" },
      { id: "macbook", phase: 2, status: "unknown" },
      { id: "studio", phase: 2, status: "skipped" },
    ],
  });
  assert.equal(mixedStats.allDone, true);
  assert.equal(mixedStats.unknown, 1);
  assert.match(model.formatRolloutDoneText(mixedStats, "v0.2.42", t), /1 台已升至 v0\.2\.42 · 2 台未确认/);

  // P1-4c: Done banner with skipped offline node discloses skipped count
  const foot = model.renderHaPopFooterHTML({
    rollout: { latest: "v0.2.42", items: [{ id: "", phase: 1, status: "done" }, { id: "off", phase: 2, status: "skipped" }] },
    rolloutActive: true,
    rolloutBusy: false,
    verText: "v0.2.42",
    latestVer: "v0.2.42",
    hasUpdate: false,
    t,
    esc: (x) => String(x),
    ico: () => "",
  });
  assert.match(foot.html, /离线跳过/);

  // P1-2: Expired/offline effective state renders offline (never yellow restarting)
  const rightHtml = model.renderConnRightHTML({
    id: "n1",
    effective: "offline",
    ri: { id: "n1", status: "restarting" },
    rolloutLatest: "v0.2.42",
    rolloutBusy: true,
    latencyMs: 0,
    isPrimary: false,
    t,
    esc: (x) => String(x),
    ico: () => "",
  });
  assert.match(rightHtml, /离线/);
  assert.doesNotMatch(rightHtml, /重启中/);
});

test("all i18n keys referenced by app-conn-update.js and conn-state-model.js exist in ZH & EN with zero CJK leak", () => {
  const { i18n } = loadEnv();
  const sources = [
    readFileSync(path.join(root, "web/app-conn-update.js"), "utf8"),
    readFileSync(path.join(root, "web/conn-state-model.js"), "utf8"),
  ].join("\n");
  const keys = new Set([...sources.matchAll(/\b(?:t|tr)\("([a-zA-Z0-9_.-]+)"/g)].map((m) => m[1]));
  assert.ok(keys.size >= 20);
  const vars = { on: 2, online: 2, total: 3, n: 1, done: 1, target: 2, ok: 1, fail: 1, ver: ".42" };
  for (const k of keys) {
    assert.equal(i18n.has(k), true, `missing i18n key: ${k}`);
    i18n.setLang("en", { persist: false });
    const en = i18n.t(k, vars);
    assert.equal(/[\u4e00-\u9fff]/.test(en), false, `EN CJK leak on ${k}: ${en}`);
    i18n.setLang("zh", { persist: false });
    assert.notEqual(i18n.t(k, vars), k);
  }
});
