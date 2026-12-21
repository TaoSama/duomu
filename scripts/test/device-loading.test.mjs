import { readAppSource } from "./app-source.cjs";
import assert from "node:assert/strict";
import test from "node:test";
import vm from "node:vm";
import { readFileSync } from "node:fs";

const app = readAppSource();
const start = app.indexOf("  const DEVICE_PREVIEW_MS");
const end = app.indexOf('  $("#devices-body").addEventListener', start);
assert.ok(start >= 0 && end > start);

function fixture() {
  const requests = [];
  const draws = [];
  const pairing = { browser: null };
  const later = (kind, apply) => new Promise((resolve, reject) => requests.push({ kind, reject, resolve(data) { apply?.(data); resolve(data); } }));
  const ctx = {
    $: () => ({ clientHeight: 0 }), pairing, view: "devices", devTab: "connect",
    lastDevices: null, sysmAt: 0,
    api: () => later("devices"),
    newCode: () => later("code", (data) => { pairing.browser = data; }),
    DEV_VIEW: { connect: (r) => [r.devices.length, pairing.browser?.code], machines: () => ["machines"] },
    document: { querySelectorAll: () => [], activeElement: null },
    drawDevicesBody: (_body, html) => draws.push(Array.from(html)),
    syncUpdateNote() {},
    pickOpen: null, pollSysmon() {}, console: { warn() {} },
  };
  const { load, pairError } = vm.runInNewContext(app.slice(start, end) + "\n({ load: loadDevices, pairError: () => browserCodeError });", ctx);
  return { load, pairError, requests, draws, ctx };
}

test("device rows render while pairing runs and parallel requests are shared", async () => {
  const f = fixture();
  const first = f.load();
  const last = f.load();
  assert.deepEqual(f.requests.map((r) => r.kind), ["devices", "code"]);
  f.requests[0].resolve({ devices: [{ kind: "browser" }] });
  await new Promise((resolve) => setImmediate(resolve));
  assert.deepEqual(f.draws, [[1, undefined]]);
  f.requests[1].resolve({ code: "fixture", expires: Date.now() + 300_000 });
  await Promise.all([first, last]);
  assert.deepEqual(f.draws, [[1, undefined], [1, "fixture"]]);
});

test("a pairing response from a tab since left does not redraw that tab", async () => {
  const f = fixture();
  const pending = f.load();
  f.requests[0].resolve({ devices: [] });
  await new Promise((resolve) => setImmediate(resolve));
  f.ctx.view = "collie";
  f.requests[1].resolve({ code: "fixture" });
  await pending;
  assert.deepEqual(f.draws, [[0, undefined]]);
});

test("a failed QR request keeps the device list visible and can be retried", async () => {
  const f = fixture();
  const first = f.load();
  f.requests[0].resolve({ devices: [{ kind: "browser" }] });
  f.requests[1].reject(new Error("offline"));
  await first;
  assert.equal(f.pairError(), true);
  assert.deepEqual(f.draws.at(-1), [1, undefined]);

  const next = f.load();
  f.requests[2].resolve({ devices: [{ kind: "browser" }] });
  f.requests[3].resolve({ code: "retry", expires: Date.now() + 300_000 });
  await next;
  assert.equal(f.pairError(), false);
  assert.deepEqual(f.draws.at(-1), [1, "retry"]);
});

test("device polling pauses in hidden tabs and refreshes immediately on return", () => {
  const upgrades = readFileSync(new URL("../../web/app-devices-upgrades.js", import.meta.url), "utf8");
  assert.match(upgrades, /setInterval\(\(\) => \{\s*if \(document\.hidden\) return;/);
  const visibility = upgrades.slice(upgrades.indexOf('"visibilitychange"'));
  assert.match(visibility, /document\.hidden \|\| shared\.view !== "devices" \|\| !shared\.devTimer/);
  assert.match(visibility, /shared\.loadDevices\)\(\)/);
});

test("a device poll never restores the position from before the request", async () => {
  const { load, ctx, requests } = fixture();
  let top = 120, writes = 0;
  const body = {
    clientHeight: 400,
    scrollHeight: 1200,
    get scrollTop() { return top; },
    set scrollTop(value) { writes++; top = value; },
  };
  ctx.$ = () => body;
  ctx.AT_BOTTOM_PX = 48;
  ctx.markProgrammaticScroll = () => {};
  ctx.devTab = "devices";
  ctx.DEV_VIEW.devices = () => [];
  const pending = load();
  top = 530;
  requests[0].resolve({ devices: [] });
  await pending;
  assert.equal(top, 530);
  assert.equal(writes, 0);
});
