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
    signOutVersion: 0,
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

test("settings in-flight reads are shared only within one auth generation", async () => {
  const calls = [], quickviewUpdates = [];
  const ctx = {
    signOutVersion: 0,
    api() {
      return new Promise((resolve) => calls.push({ resolve }));
    },
    AbortController,
    AbortSignal: { timeout: () => new AbortController().signal },
    applyMobileQuickviewSetting(value) { quickviewUpdates.push(value); },
    shortKind: (kind) => kind,
  };
  const target = app.slice(app.indexOf("  let target = null, targetDefault"), app.indexOf("  async function renderTarget("));
  const auto = app.slice(app.indexOf("  const AUTO_PATH ="), app.indexOf("  function autoSources(")) +
    app.slice(app.indexOf("  function fetchAuto("), app.indexOf("\n  }", app.indexOf("  function fetchAuto(")) + 4);
  vm.runInNewContext(target + auto + `
    this.read = { fetchAuto, readSuperSettings };
  `, ctx);

  const oldRequest = ctx.read.fetchAuto("settings");
  assert.equal(calls.length, 1);

  ctx.signOutVersion = 1;
  const newRequest = ctx.read.fetchAuto("settings");
  assert.equal(calls.length, 2, "a new login generation must not reuse the old settings request");
  assert.notEqual(newRequest, oldRequest);

  calls[0].resolve({ settings: { mobile_quickview: true, worker_model: "session-a" } });
  await new Promise((resolve) => setImmediate(resolve));
  assert.deepEqual(quickviewUpdates, [], "session A's late response must not update session B");

  calls[1].resolve({ settings: { mobile_quickview: false, worker_model: "session-b" } });
  await Promise.all([oldRequest, newRequest]);
  assert.deepEqual(quickviewUpdates, [false], "only session B's response applies");
});

test("stale auto settings responses are dropped even before a replacement starts", async () => {
  const calls = [], quickviewUpdates = [];
  const ctx = {
    signOutVersion: 0,
    api() {
      return new Promise((resolve, reject) => calls.push({ resolve, reject }));
    },
    AbortController,
    AbortSignal: { timeout: () => new AbortController().signal },
    applyMobileQuickviewSetting(value) { quickviewUpdates.push(value); },
    shortKind: (kind) => kind,
  };
  const target = app.slice(app.indexOf("  let target = null, targetDefault"), app.indexOf("  async function renderTarget("));
  const auto = app.slice(app.indexOf("  const AUTO_PATH ="), app.indexOf("  function autoSources(")) +
    app.slice(app.indexOf("  function fetchAuto("), app.indexOf("\n  }", app.indexOf("  function fetchAuto(")) + 4);
  vm.runInNewContext(target + auto + `
    this.read = {
      fetchAuto,
      autoData: () => autoData,
      autoErr: () => autoErr,
    };
  `, ctx);

  const oldSuccess = ctx.read.fetchAuto("settings");
  ctx.signOutVersion = 1;
  calls[0].resolve({ settings: { mobile_quickview: true, worker_model: "session-a" } });
  await oldSuccess;
  assert.equal(ctx.read.autoData().settings, undefined, "a late success must not populate current autoData");
  assert.deepEqual(quickviewUpdates, []);

  const oldFailure = ctx.read.fetchAuto("settings");
  assert.equal(calls.length, 2);
  ctx.signOutVersion = 2;
  calls[1].reject(new Error("late old-session failure"));
  await oldFailure;
  assert.equal(ctx.read.autoErr().settings, undefined, "a late failure must not populate current autoErr");
});

test("target defaults and their in-flight request stay within one auth generation", async () => {
  const calls = [];
  const ctx = {
    signOutVersion: 0,
    api() {
      return new Promise((resolve) => calls.push({ resolve }));
    },
    AbortController,
    AbortSignal: { timeout: () => new AbortController().signal },
    shortKind: (kind) => kind,
  };
  const target = app.slice(app.indexOf("  let target = null, targetDefault"), app.indexOf("  async function renderTarget("));
  vm.runInNewContext(target + `
    this.read = { loadTargetDefault, current: () => targetDefault };
  `, ctx);

  const oldRequest = ctx.read.loadTargetDefault(true);
  assert.equal(calls.length, 1);
  ctx.signOutVersion = 1;
  calls[0].resolve({ settings: { worker_model: "session-a" } });
  await oldRequest;
  assert.equal(ctx.read.current(), null, "a late old-generation default must not be cached");

  const newRequest = ctx.read.loadTargetDefault(true);
  assert.equal(calls.length, 2, "the new generation must read its own settings");
  calls[1].resolve({ settings: { worker_model: "session-b" } });
  await newRequest;
  assert.equal(ctx.read.current().model, "session-b");
});

test("a failed default-target read falls back for now but is retried next time", async () => {
  let calls = 0, fail = true;
  const ctx = {
    signOutVersion: 0,
    api() {
      calls++;
      return fail ? Promise.reject(new Error("HTTP 502")) : Promise.resolve({ settings: { worker_machine: "m2", worker_kind: "codex" } });
    },
    AbortController,
    AbortSignal: { timeout: () => new AbortController().signal },
    shortKind: (kind) => kind,
    console: { warn() {} },
  };
  const target = app.slice(app.indexOf("  let target = null, targetDefault"), app.indexOf("  async function renderTarget("));
  vm.runInNewContext(target + `
    this.read = { loadTargetDefault, current: () => targetDefault };
  `, ctx);

  await ctx.read.loadTargetDefault();
  assert.equal(ctx.read.current().kind, "claude", "the fallback keeps the composer usable");
  fail = false;
  await ctx.read.loadTargetDefault();
  assert.equal(calls, 2, "the fallback must not be cached as a loaded default");
  assert.equal(ctx.read.current().machine, "m2");
  await ctx.read.loadTargetDefault();
  assert.equal(calls, 2, "a loaded default is cached");
});
