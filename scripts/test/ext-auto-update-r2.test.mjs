import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const read = (p) => readFileSync(new URL("../../" + p, import.meta.url), "utf8");

function loadExt() {
  const ctx = { window: { addEventListener() {} }, document: { addEventListener() {} } };
  vm.runInNewContext(read("web/icons.js"), ctx);
  vm.runInNewContext(read("web/machines.js"), ctx);
  vm.runInNewContext(read("web/ext.js"), ctx);
  const ext = ctx.window.duomuExt;
  ext.init({ esc: (s) => String(s ?? "").replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" }[c])), hhmm: String, calendarDate: String, fullTime: String, ago: () => "刚刚" });
  return ext;
}

function oneMarket(over = {}) {
  return {
    markets: [{
      repo: "o/m", installed: { lark: "0.1.11" }, upgradable: { lark: true },
      index: [{ id: "lark", name: "飞书机器人", version: "0.1.13" }], ...over,
    }],
    auto_update: { enabled: true, interval_minutes: 30 },
    recent_updates: [],
    active_jobs: [],
  };
}

test("marketModel prefers the installed entry across duplicate market ids", () => {
  const ext = loadExt();
  const model = ext.marketModel({
    markets: [
      { repo: "o/uninstalled", index: [{ id: "tool", version: "9.0.0" }] },
      { repo: "o/installed", installed: { tool: "1.0.0" }, upgradable: { tool: true }, index: [{ id: "tool", version: "2.0.0" }] },
    ],
  });
  assert.equal(model.byId.get("tool")?.have, "1.0.0");
  assert.equal(model.byId.get("tool")?.target, "2.0.0");
  assert.equal(model.byId.get("tool")?.m.repo, "o/installed");
});

test("detail update and retry buttons inherit disabled and error market states", () => {
  const ext = loadExt();
  for (const marketState of [{ disabled: true }, { error: "offline" }]) {
    const update = ext.updateBarHTML("lark", { markets: oneMarket(marketState) });
    assert.match(update, /data-market-install="lark" disabled/);

    const failed = oneMarket(marketState);
    failed.recent_updates = [{ id: "lark", from: "0.1.11", to: "0.1.13", status: "failed", reason: "bad package" }];
    const retry = ext.updateBarHTML("lark", { markets: failed });
    assert.match(retry, /data-market-retry="lark" disabled/);
    assert.match(retry, /bad package/);
  }
});

test("update log summary distinguishes failure, deferral and success", () => {
  const ext = loadExt();
  const record = { id: "lark", name: "飞书机器人", from: "0.1.11", to: "0.1.13", trigger: "manual", at: "2026-12-10T00:00:00Z" };
  const failed = ext.marketsHTML({ ...oneMarket(), recent_updates: [{ ...record, status: "failed" }] });
  assert.match(failed, /更新失败（刚刚）/);
  assert.doesNotMatch(failed, /失败已回滚/);

  const deferred = ext.marketsHTML({ ...oneMarket(), recent_updates: [{ ...record, status: "deferred" }] });
  assert.match(deferred, /已延后（刚刚）/);
  assert.doesNotMatch(deferred, /上次手动更新/);

  const ok = ext.marketsHTML({ ...oneMarket(), recent_updates: [{ ...record, status: "ok" }] });
  assert.match(ok, /上次手动更新/);
});

test("focused switches allow redraw and reduced motion disables chevron transition", () => {
  const hooks = read("web/app-automation-hooks.js");
  assert.match(hooks, /input:not\(\.switch\):focus, textarea:focus/);
  assert.doesNotMatch(hooks, /querySelector\("input:focus, textarea:focus/);
  const css = read("web/app-inbox-detail.css");
  assert.match(css, /@media \(prefers-reduced-motion: reduce\) \{[\s\S]*?\.update-log-summary-r > svg \{ transition: none; \}/);
});
