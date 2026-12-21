import { readAppSource } from "./app-source.cjs";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const app = readAppSource();
const demo = readFileSync(new URL("../demo/demo.js", import.meta.url), "utf8");
function section(source, start, end) {
  const from = source.indexOf(start), to = source.indexOf(end, from + start.length);
  assert.ok(from >= 0 && to > from, start);
  return source.slice(from, to);
}
const esc = (value) => String(value).replaceAll('"', "&quot;");
const marshalled = (value) => JSON.parse(JSON.stringify(value));

function cards(sup) {
  const ctx = {
    sup, esc, pendingSays: [], pinnedLocal: new Map(), dismissedLocal: new Set(),
    ICON_PIN: "<svg></svg>", ICON_X: "<svg></svg>", hhmm: () => "",
  };
  const api = vm.runInNewContext([
    section(app, "  function answersPending(", "  const pinDisplaySummary"),
    section(app, "  function deferPinButton(", "  function panePrompts("),
    section(app, "  function replyOptsIn(", "  function renderSuper(opts)"),
    "({ replyOptsIn, activePinned, deferPending })",
  ].join("\n"), ctx);
  return { ...api, ctx };
}

test("parked options stay actionable in the reply view; pane records have no button", () => {
  const card = { id: "e2", role: "collie", text: "Review", options: ["Accept", "Rework"] };
  const check = { id: "e3", role: "collie", check: true };
  const pane = { id: "e4", role: "collie", ask: { pane: "w1:p1" }, options: ["Allow"] };
  const sup = { hasPending: true, pending: [], other_pending: [check], pinned: [{ ...card, deferred: true, regular: true }] };
  const { replyOptsIn, activePinned, ctx } = cards(sup);
  const render = replyOptsIn([card, check, pane]);
  const html = render(card, 0, "run");
  for (const markup of [/data-opt="Accept"/, /data-opt-write="e2"/, /data-delegate="1"/, /data-resume-pending="e2"/, /data-reply-dismiss="e2"/]) {
    assert.match(html, markup);
  }
  assert.match(html, /data-opt-write="e2"[\s\S]*data-delegate="1"[\s\S]*data-reply-dismiss="e2"[\s\S]*data-resume-pending="e2"[^>]*aria-pressed="true"[\s\S]*已钉住/);
  assert.match(render(check, 1), /data-ack="e3"[\s\S]*data-reply-dismiss="e3"[\s\S]*data-defer-pending="e3"[^>]*aria-pressed="false"[\s\S]*钉住免扰/);
  assert.equal(render(pane, 2), "");

  ctx.pendingSays.push({ pending: true, role: "user", text: "Accept", re: { entry: "e2" } });
  assert.deepEqual(marshalled(activePinned().map((p) => [p.id, p.deferred])), [["e2", false]]);
  ctx.pendingSays.length = 0;
  ctx.pinnedLocal.set("e2", { pinned: false });
  assert.deepEqual(marshalled(activePinned().map((p) => [p.id, p.deferred, p.regular])), [["e2", true, false]]);
});

test("delayed transfer and undo leave the newer snapshot authoritative", async () => {
  const { ctx, deferPending, activePinned } = cards({ pending: [], pinned: [] });
  const calls = [], toasts = [];
  let resolve;
  ctx.api = (path, options) => {
    calls.push([path, marshalled(options.body)]);
    return new Promise((ok) => { resolve = ok; });
  };
  ctx.toast = (...args) => toasts.push(args);

  // The binding can be activated while the page still has a cached snapshot.
  const attrs = new Map();
  const button = { dataset: { deferPending: "e20" }, setAttribute: attrs.set.bind(attrs), removeAttribute: attrs.delete.bind(attrs) };
  const transferring = deferPending(button);
  assert.equal(attrs.get("aria-disabled"), "true");
  await deferPending(button);
  assert.deepEqual(calls, [["/api/super/defer-pending", { id: "e20", deferred: true }]]);
  ctx.sup = { pending: [], pinned: [{ id: "e20", deferred: true, regular: true }, { id: "e21" }] };
  resolve({ ok: true });
  await transferring;
  assert.equal(attrs.has("aria-disabled"), false);
  assert.equal(toasts[0][1], "pending-defer-toast");
  assert.equal(toasts[0][2].ms, 5000);
  const undo = toasts[0][2].action.onClick();
  assert.deepEqual(calls.at(-1), ["/api/super/defer-pending", { id: "e20", deferred: false }]);
  ctx.sup = { pending: [{ id: "e20" }], pinned: [{ id: "e20" }, { id: "e21" }, { id: "e22" }] };
  resolve({ ok: true });
  await undo;
  assert.deepEqual(marshalled(activePinned().map((p) => p.id)), ["e20", "e21", "e22"]);
});

test("the demo handler rejects both directions for pane inputs and historical Ask IDs", () => {
  const fixture = { id: "e9", role: "collie", ask: { pane: "w1:p1" }, options: ["Allow"], check: true };
  const ctx = {
    json: (data, status = 200) => ({ data, status }),
    entries: [], earlierEntries: [fixture], deferredIds: new Set(), pinnedIds: [],
    computePending: () => [{ id: "e9" }],
    pushAll: () => assert.fail("terminal requests must not publish state"),
  };
  const run = vm.runInNewContext("(body, p = '/api/super/defer-pending', method = 'POST') => {" +
    section(demo, '    if (p === "/api/super/defer-pending"', '    if (p === "/api/super/auto-pick/cancel"') + "}", ctx);
  for (const deferred of [true, false]) {
    for (const request of [{ id: "e9" }, { id: "pane" }, { id: "pane:w1:p1" }, { pane: "w1:p1", id: "e9" }]) {
      assert.equal(run({ ...request, deferred }).status, 400);
    }
  }
  assert.equal(ctx.deferredIds.size, 0);
  assert.equal(ctx.pinnedIds.length, 0);
});

test("background notification follows the active reminder snapshot", () => {
  const notifications = [];
  const ctx = {
    sup: { hasPending: true, pending: [] },
    document: { hidden: true }, store: { get: () => [], set() {} },
    canNotify: () => true, pushSub: null, needLine: () => "Review",
    systemNotify: (notice) => notifications.push(notice),
  };
  const notify = vm.runInNewContext(section(app, "  const NOTIFIED_KEEP", "  // ───────────────────────────── push") + "\nnotifyPending", ctx);
  notify();
  ctx.sup = { hasPending: true, pending: [{ id: "e21", check: true }], pinned: [{ id: "e20", deferred: true }] };
  notify();
  assert.deepEqual(notifications.map((notice) => notice.tag), ["d:e21"]);
});
