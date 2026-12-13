import { readAppSource } from "./app-source.cjs";
import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "node:vm";

const app = readAppSource();

test("composer and settings share in-flight reads, discard stale responses, and bound hangs", async () => {
  const calls = [];
  const quickviewUpdates = [];
  let abortSettingsRead, settingsTimeoutMs = 0;
  const ctx = {
    api(path, opts = {}) {
      assert.equal(path, "/api/super/settings");
      return new Promise((resolve, reject) => {
        calls.push({ resolve, reject, signal: opts.signal });
        opts.signal?.addEventListener("abort", () => reject(opts.signal.reason), { once: true });
      });
    },
    AbortController,
    AbortSignal: {
      timeout(ms) {
        settingsTimeoutMs = ms;
        const controller = new AbortController();
        abortSettingsRead = () => controller.abort(new Error("settings read timeout"));
        return controller.signal;
      },
    },
    applyMobileQuickviewSetting(value) { quickviewUpdates.push(value); },
    shortKind: (kind) => kind,
  };
  const target = app.slice(app.indexOf("  let target = null, targetDefault"), app.indexOf("  async function renderTarget("));
  const auto = app.slice(app.indexOf("  const AUTO_PATH ="), app.indexOf("  function autoSources(")) +
    app.slice(app.indexOf("  function fetchAuto("), app.indexOf("\n  }", app.indexOf("  function fetchAuto(")) + 4);
  vm.runInNewContext(target + auto + `
    this.read = { fetchAuto, loadTargetDefault, invalidateSuperSettings, current: () => targetDefault };
  `, ctx);

  const oldSettings = ctx.read.fetchAuto("settings");
  const oldTarget = ctx.read.loadTargetDefault(true);
  assert.equal(calls.length, 1);

  ctx.read.invalidateSuperSettings();
  const freshTarget = ctx.read.loadTargetDefault(true);
  const freshSettings = ctx.read.fetchAuto("settings");
  assert.equal(calls.length, 2);
  calls[0].resolve({ settings: { worker_model: "old", mobile_quickview: false } });
  calls[1].resolve({ settings: { worker_model: "fresh", mobile_quickview: true } });
  assert.equal((await oldSettings).settings.worker_model, "fresh");
  assert.equal((await freshSettings).settings.worker_model, "fresh");
  await Promise.all([oldTarget, freshTarget]);
  assert.equal(ctx.read.current().model, "fresh");
  assert.deepEqual(quickviewUpdates, [true], "only the current settings response updates quickview");

  const failed = ctx.read.fetchAuto("settings");
  calls[2].reject(new Error("temporary failure"));
  await assert.rejects(failed, /temporary failure/);
  const retry = ctx.read.fetchAuto("settings");
  calls[3].resolve({ settings: { worker_model: "retry", mobile_quickview: false } });
  assert.equal((await retry).settings.worker_model, "retry");
  assert.deepEqual(quickviewUpdates, [true, false]);

  const hangingIndex = calls.length;
  const hanging = ctx.read.fetchAuto("settings");
  assert.equal(calls.length, hangingIndex + 1);
  abortSettingsRead();
  await assert.rejects(hanging, /settings read timeout/);
  assert.equal(settingsTimeoutMs, 10000);

  const afterTimeout = ctx.read.fetchAuto("settings");
  assert.equal(calls.length, hangingIndex + 2, "a timed-out shared request must not be reused");
  calls[hangingIndex + 1].resolve({ settings: { worker_model: "after-timeout", mobile_quickview: true } });
  assert.equal((await afterTimeout).settings.worker_model, "after-timeout");
  assert.deepEqual(quickviewUpdates, [true, false, true]);
});
