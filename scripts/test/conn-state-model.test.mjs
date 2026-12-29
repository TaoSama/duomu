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

  // Downloading machine counts as updating transit, never offline.
  const dlSum = model.summarizeFleetConn([
    { id: "", online: true, effectiveState: "online" },
    { id: "n1", online: true, effectiveState: "downloading" },
    { id: "n2", online: true, effectiveState: "online" },
  ], { t });
  assert.equal(dlSum.isSplit, true);
  assert.equal(dlSum.category, "updating");
  assert.equal(dlSum.footerFullText, "2/3 在线 · 1 更新中");
  assert.equal(model.connDotClass("downloading"), "downloading");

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
      ["", 1, "waiting"],
      ["node-a", 2, "waiting"],
      ["node-b", 2, "waiting"],
      ["node-off", 2, "skipped"],
      ["router-mac", 3, "waiting"],
    ],
  );
});

test("normalizeUpgradeSnapshot + renderers surface all 5 steps (waiting/downloading/restarting/done/failed+reason) and Hub total", () => {
  const { i18n, model } = loadEnv();
  i18n.setLang("zh", { persist: false });
  const t = (k, v, fb) => i18n.t(k, v, fb);
  const esc = (x) => String(x);
  const ico = () => "";

  const snap = model.normalizeUpgradeSnapshot({
    target_version: "v2026.1229.18",
    active: true,
    running: true,
    done: 1,
    total: 4,
    failed: 1,
    active_phase: 2,
    items: [
      { id: "", name: "hub", local: true, phase: 1, status: "done", version: "v2026.1229.18" },
      { id: "n1", name: "node-1", local: false, phase: 2, status: "downloading" },
      { id: "n2", name: "node-2", local: false, phase: 2, status: "restarting" },
      { id: "n3", name: "node-3", local: false, phase: 2, status: "failed", error_code: "timeout", error: "等待重启超时" },
      { id: "n4", name: "node-4", local: false, phase: 2, status: "waiting" },
    ],
  });

  const s = model.rolloutStats(snap);
  assert.equal(s.done, 1);
  assert.equal(s.target, 4);
  assert.equal(s.running, true);

  const foot = model.renderHaPopFooterHTML({
    rollout: snap, rolloutActive: true, rolloutBusy: false,
    verText: "v2026.1229.18", latestVer: "v2026.1229.18", hasUpdate: false, t, esc, ico,
  });
  assert.equal(foot.progress, true);
  assert.match(foot.html, /升级中 1\/4/);

  assert.match(model.renderConnRightHTML({ id: "", effective: "online", ri: snap.items[0], rolloutLatest: snap.latest, rolloutBusy: false, latencyMs: 1, isPrimary: true, t, esc, ico }), /已升至 \.18/);
  assert.match(model.renderConnRightHTML({ id: "n1", effective: "downloading", ri: snap.items[1], rolloutLatest: snap.latest, rolloutBusy: false, latencyMs: 12, isPrimary: false, t, esc, ico }), /下载中/);
  assert.match(model.renderConnRightHTML({ id: "n2", effective: "restarting", ri: snap.items[2], rolloutLatest: snap.latest, rolloutBusy: false, latencyMs: 0, isPrimary: false, t, esc, ico }), /重启中/);
  assert.match(model.renderConnRightHTML({ id: "n3", effective: "online", ri: snap.items[3], rolloutLatest: snap.latest, rolloutBusy: false, latencyMs: 12, isPrimary: false, t, esc, ico }), /失败.*重试/);
  assert.match(model.renderConnSubErrorHTML(snap.items[3], t, esc), /等待重启超时/);
  assert.match(model.renderConnRightHTML({ id: "n4", effective: "online", ri: snap.items[4], rolloutLatest: snap.latest, rolloutBusy: false, latencyMs: 12, isPrimary: false, t, esc, ico }), /等待中/);

  // English error_code localization (zero CJK)
  i18n.setLang("en", { persist: false });
  const enErr = model.renderConnSubErrorHTML(snap.items[3], t, esc);
  assert.match(enErr, /Timed out waiting for restart/);
  assert.equal(/[\u4e00-\u9fff]/.test(enErr), false);
});

test("R1 P1 invariants: inter-machine gap stays running (hides Update All), no phase rail, warm standby excluded from Total, unified Devices banner", () => {
  const { i18n, model } = loadEnv();
  i18n.setLang("zh", { persist: false });
  const t = (k, v, fb) => i18n.t(k, v, fb);

  const hubFailStats = model.rolloutStats({
    latest: "v0.2.42",
    items: [
      { id: "", phase: 1, status: "failed" },
      { id: "n1", phase: 2, status: "waiting" },
    ],
  });
  assert.equal(hubFailStats.hubBlocked, true);
  assert.equal(hubFailStats.running, false);
  assert.equal(hubFailStats.failed, 1);

  // P1-1 + Standby: gap between sequential machines stays running=true, betweenSteps=true,
  // hides Update All, omits misleading phase rail (P1-3), and excludes warm standby from Total.
  const gapSnap = model.normalizeUpgradeSnapshot({
    target_version: "v0.2.42",
    active: true,
    running: true,
    between_steps: true,
    done: 1,
    total: 4,
    failed: 0,
    items: [
      { id: "", phase: 1, status: "waiting" },
      { id: "n1", phase: 2, status: "done", version: "v0.2.42" },
      { id: "n2", phase: 2, status: "waiting" },
      { id: "n3", phase: 2, status: "waiting" },
      { id: "ws-1", name: "standby-vps", standby: true, status: "restarting" },
    ],
  });
  const gs = model.rolloutStats(gapSnap);
  assert.equal(gs.running, true);
  assert.equal(gs.betweenSteps, true);
  assert.equal(gs.target, 4, "warm standby must not inflate Total");
  const gapFoot = model.renderHaPopFooterHTML({
    rollout: gapSnap, rolloutActive: true, rolloutBusy: false,
    verText: "v0.2.41", latestVer: "v0.2.42", hasUpdate: true, t, esc: String, ico: () => "",
  });
  assert.equal(gapFoot.progress, true);
  assert.match(gapFoot.html, /升级中 1\/4/);
  assert.match(gapFoot.html, /等待下一台/);
  assert.doesNotMatch(gapFoot.html, /全部更新/, "gap must never expose Update All");
  assert.doesNotMatch(gapFoot.html, /ha-upd-phases/, "misleading phase rail must be removed (P1-3)");

  // P1-4: Unified Devices > Machines banner renders Hub progress with zero second Update All
  const devBanner = model.renderFleetUpgradeBannerHTML({
    rollout: gapSnap, rolloutActive: true, rolloutBusy: false,
    outdated: [{ id: "", name: "hub" }], latestVer: "v0.2.42", t, esc: String,
  });
  assert.match(devBanner, /升级中 1\/4/);
  assert.match(devBanner, /等待下一台/);
  assert.doesNotMatch(devBanner, /data-fleet-up="start"/);

  // Dev Hub & newer Hub trust backend outdated=false
  const devHubPlan = model.planFleetRollout([
    { id: "", name: "hub", local: true, online: true, version: "dev", outdated: false },
    { id: "macbook", name: "macbook", local: false, online: true, version: "v0.2.41", outdated: true },
    { id: "studio", name: "studio", local: false, online: false, version: "v0.2.41", outdated: false },
  ], "v0.2.42", "");
  assert.equal(devHubPlan.targetCount, 1);
  assert.deepEqual(
    JSON.parse(JSON.stringify(devHubPlan.items.map((x) => [x.id, x.status]))),
    [["", "up_to_date"], ["macbook", "waiting"], ["studio", "skipped"]],
  );

  // Expired/offline effective state renders offline (never yellow restarting)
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
  assert.ok(keys.size >= 25);
  const vars = { on: 2, online: 2, total: 3, n: 1, done: 1, target: 2, ok: 1, fail: 1, ver: ".42", skipped: 1, unverified: 1 };
  for (const k of keys) {
    assert.equal(i18n.has(k), true, `missing i18n key: ${k}`);
    i18n.setLang("en", { persist: false });
    const en = i18n.t(k, vars);
    assert.equal(/[\u4e00-\u9fff]/.test(en), false, `EN CJK leak on ${k}: ${en}`);
    i18n.setLang("zh", { persist: false });
    assert.notEqual(i18n.t(k, vars), k);
  }
});
