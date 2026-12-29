// Unit regressions for SSE transient disconnect & planned Hub restart grace window
// in web/app-auth-state.js and its interaction with web/app-resource-alerts.js.
// node --test scripts/test/sse-disconnect-grace.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";
import { alert, loadAlerts } from "./resource-alerts-harness.mjs";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");

function makeAuthHarness({ alerts = [] } = {}) {
  let now = 1_700_000_000_000;
  let nextTimerId = 1;
  const timers = new Map();
  const fakeSetTimeout = (fn, ms = 0) => {
    const id = nextTimerId++;
    timers.set(id, { id, fn, at: now + Math.max(0, Number(ms) || 0) });
    return id;
  };
  const fakeClearTimeout = (id) => { timers.delete(id); };
  const advance = (ms) => {
    const target = now + ms;
    for (;;) {
      let earliest = null;
      for (const entry of timers.values()) {
        if (entry.at <= target && (!earliest || entry.at < earliest.at || (entry.at === earliest.at && entry.id < earliest.id))) {
          earliest = entry;
        }
      }
      if (!earliest) break;
      timers.delete(earliest.id);
      now = earliest.at;
      earliest.fn();
    }
    now = target;
  };

  const instances = [];
  class FakeEventSource {
    static CONNECTING = 0;
    static OPEN = 1;
    static CLOSED = 2;
    constructor(url) {
      this.url = url;
      this.readyState = FakeEventSource.CONNECTING;
      this.listeners = new Map();
      this.closed = 0;
      instances.push(this);
    }
    addEventListener(name, fn) {
      const list = this.listeners.get(name) || [];
      list.push(fn);
      this.listeners.set(name, list);
    }
    close() { this.closed++; this.readyState = FakeEventSource.CLOSED; }
    open() { this.readyState = FakeEventSource.OPEN; this.onopen?.({}); }
    error(closed = false) {
      this.readyState = closed ? FakeEventSource.CLOSED : FakeEventSource.CONNECTING;
      this.onerror?.({});
    }
    emit(name, data) {
      const payload = typeof data === "string" ? data : JSON.stringify(data);
      for (const fn of this.listeners.get(name) || []) fn({ data: payload });
    }
  }

  const alertHarness = loadAlerts({ alerts });
  const connEl = { className: "conn on" };
  const dummyEl = () => ({ className: "", hidden: false, textContent: "", addEventListener() {}, focus() {}, querySelectorAll: () => [] });
  let renderAlertCalls = 0;
  const shared = {
    $: (sel) => (sel === "#conn" ? connEl : dummyEl()),
    store: { get: () => null, set() {}, del() {} },
    duomuChatUnread: { create: () => ({ receive() {}, follow: () => false, seeLatest() {} }) },
    lifecycleChanged() {}, tasksVersionChanged() {}, resetTaskPanel() {}, dropSnap() {},
    sharePicker: { auth() {} }, remote: new Map(), missingSince: new Map(),
    workbench: { close() {}, clearAnswers() {} },
    jumpPinned: false, superAtBottom: () => true,
    normSup: (d, { live = true } = {}) => ({ ...d, live, liveAlerts: live && Array.isArray(d?.resource_alerts), liveFallback: live }),
    applyWorkbench() {}, notifyPending() {}, renderSide() {}, renderTaskPanel() {},
    drawBehindFile: (fn) => fn?.(),
    renderSuper() {}, openSuperRead() {}, saveSuperRead() {}, pruneSuperAsks() {},
    checkUpdates() {}, api: async () => ({}),
    renderResourceAlerts: () => {
      renderAlertCalls++;
      alertHarness.shared.sseDisconnected = exports.sseDisconnected;
      alertHarness.shared.sseTransportDown = exports.sseTransportDown;
      alertHarness.shared.sup.live = exports.sup.live;
      alertHarness.shared.sup.liveAlerts = exports.sup.liveAlerts;
      alertHarness.shared.sup.liveFallback = exports.sup.liveFallback;
      alertHarness.exported.renderResourceAlerts();
    },
  };

  class FakeDate extends Date {
    constructor(...args) { super(...(args.length ? args : [now])); }
    static now() { return now; }
  }

  let mod;
  const sandbox = {
    duomuApp: { register: (fn) => { mod = fn; } },
    duomuChatUnread: shared.duomuChatUnread,
    EventSource: FakeEventSource,
    Date: FakeDate,
    document: { addEventListener() {}, hidden: false, getElementById: () => null },
    navigator: { userAgent: "" },
    localStorage: {},
    setTimeout: fakeSetTimeout,
    clearTimeout: fakeClearTimeout,
    addEventListener() {},
  };
  vm.runInNewContext(readWeb("app-auth-state.js"), sandbox);
  const g = mod(shared);
  const exports = g.next().value;
  g.next();

  return {
    exports,
    shared,
    instances,
    connEl,
    alertHarness,
    advance,
    get renderAlertCalls() { return renderAlertCalls; },
  };
}

test("brief transient SSE disconnect during hub restart stays silent and never flashes top alert banner", () => {
  const h = makeAuthHarness();
  h.exports.connect();
  const ev = h.instances[0];
  ev.open();
  assert.equal(h.exports.sseDisconnected, false);

  // Hub restarts abruptly (no restarting frame): socket drops, reconnects 5s later.
  ev.error(false);
  assert.equal(h.exports.sseDisconnected, false, "must not flash sseDisconnected immediately on onerror");
  assert.equal(h.exports.sseTransportDown, true, "transport down is tracked immediately");
  assert.equal(h.alertHarness.bar.hidden, true, "top alert bar must stay hidden during transient disconnect");

  h.advance(5000);
  assert.equal(h.exports.sseDisconnected, false, "still within 15s transient grace");
  assert.equal(h.alertHarness.bar.hidden, true);

  ev.open();
  ev.emit("ping", "");
  assert.equal(h.exports.sseDisconnected, false);
  assert.equal(h.exports.sseTransportDown, false);
  assert.equal(h.alertHarness.bar.hidden, true);

  // Advancing past original grace after reconnect must never fire a stale alert.
  h.advance(30000);
  assert.equal(h.exports.sseDisconnected, false);
  assert.equal(h.alertHarness.bar.hidden, true);
});

test("sustained SSE outage across reconnect retries surfaces error banner after grace and clears on recovery", () => {
  const h = makeAuthHarness();
  h.exports.connect();
  const ev1 = h.instances[0];
  ev1.open();

  // t=0: stream closes with error (e.g. 502) -> schedules connect() retry at +2s
  ev1.error(true);
  assert.equal(h.exports.sseDisconnected, false);

  // t=2s..14s: multiple failed reconnect attempts must NOT reset the original disconnect deadline
  for (let i = 0; i < 6; i++) {
    h.advance(2000);
    const latest = h.instances.at(-1);
    assert.ok(latest, "retry created a fresh EventSource");
    latest.error(true);
    assert.equal(h.exports.sseDisconnected, false, `still inside grace at ${(i + 1) * 2}s`);
  }

  // t=15s (advance 3s more -> total 15s since first disconnect): real outage surfaces!
  h.advance(3000);
  assert.equal(h.exports.sseDisconnected, true, "prolonged outage must surface sseDisconnected after grace");
  assert.equal(h.alertHarness.bar.hidden, false);
  assert.match(h.alertHarness.bar.innerHTML, /data-alert-id="sse:disconnected"/);

  // Recovery with a real live frame clears banner immediately
  const latest = h.instances.at(-1);
  latest.open();
  latest.emit("ping", "");
  assert.equal(h.exports.sseDisconnected, false);
  assert.equal(h.alertHarness.bar.hidden, true);
});

test("planned Hub restart event extends silent grace past default window and still alerts if Hub never returns", () => {
  const h = makeAuthHarness();
  h.exports.connect();
  const ev1 = h.instances[0];
  ev1.open();

  // Hub announces planned upgrade restart with 45s grace before closing stream
  ev1.emit("restarting", { reason: "upgrade", grace_ms: 45000 });
  ev1.error(false);

  // At 20s (past 15s default grace, inside 45s planned grace): still silent!
  h.advance(20000);
  assert.equal(h.exports.sseDisconnected, false, "planned restart must stay silent past 15s default grace");
  assert.equal(h.alertHarness.bar.hidden, true);

  // At 45s (planned grace elapsed without recovery): real failure surfaces!
  h.advance(25000);
  assert.equal(h.exports.sseDisconnected, true, "broken planned restart must surface disconnect alert after 45s");
  assert.equal(h.alertHarness.bar.hidden, false);
  assert.match(h.alertHarness.bar.innerHTML, /data-alert-id="sse:disconnected"/);
});

test("proactive notePlannedHubRestart survives regular SSE frames arriving before the socket drops", () => {
  const h = makeAuthHarness();
  h.exports.connect();
  const ev = h.instances[0];
  ev.open();

  assert.equal(typeof h.exports.notePlannedHubRestart, "function");
  h.exports.notePlannedHubRestart();
  // Hub sends a normal ping/super during the 800ms window before exec
  ev.emit("ping", {});
  ev.emit("super", { entries: [], workers: [], pending: [], resource_alerts: [] });

  // Now Hub drops the socket
  ev.error(false);
  h.advance(20000);
  assert.equal(h.exports.sseDisconnected, false, "planned restart grace must survive pre-drop frames");

  // Reconnect at 25s with real live frame clears planned restart state cleanly
  h.advance(5000);
  ev.open();
  ev.emit("ping", "");
  assert.equal(h.exports.sseDisconnected, false);

  // A subsequent UNPLANNED disconnect uses the normal 15s grace, not 45s
  ev.error(false);
  h.advance(15000);
  assert.equal(h.exports.sseDisconnected, true, "subsequent unplanned disconnect must use normal 15s grace");
});

test("snoozed resource alerts are preserved during silent transient disconnect grace window", async () => {
  const a1 = alert({ id: "ra-1", kind: "resource_critical", summary: "hub 资源危险（已暂停新派活）" });
  const h = makeAuthHarness({ alerts: [a1] });
  h.alertHarness.exported.renderResourceAlerts();
  await h.alertHarness.clickSnoozeOpen("ra-1");
  await h.alertHarness.clickSnoozePick("ra-1", "1h");
  assert.equal(h.alertHarness.bar.hidden, true);
  assert.equal(Object.keys(h.alertHarness.model.readSnoozed(h.alertHarness.storage)).length, 1);

  h.exports.connect();
  const ev = h.instances[0];
  ev.open();
  ev.error(false);

  // Inside grace window: no sse:disconnected banner AND snoozed alert record is NOT pruned
  assert.equal(h.exports.sseDisconnected, false);
  assert.equal(h.alertHarness.bar.hidden, true);
  assert.equal(Object.keys(h.alertHarness.model.readSnoozed(h.alertHarness.storage)).length, 1, "snooze must survive silent disconnect grace");
});

test("showLogin cancels any pending SSE disconnect grace timer", () => {
  const h = makeAuthHarness();
  h.exports.connect();
  const ev = h.instances[0];
  ev.open();
  ev.error(false);

  h.exports.showLogin();
  h.advance(60000);
  assert.equal(h.exports.sseDisconnected, false, "showLogin must cancel pending disconnect timer");
  assert.equal(h.alertHarness.bar.hidden, true);
});

test("P1-1: repeated restarting + EOF reconnects must NOT extend the original 45s deadline", () => {
  const h = makeAuthHarness();
  h.exports.connect();
  const ev0 = h.instances[0];
  ev0.open();
  ev0.emit("ping", "");

  // t=0: Hub announces planned restart (45s) and closes stream.
  ev0.emit("restarting", { reason: "upgrade", grace_ms: 45000 });
  ev0.error(true);

  // 5 consecutive reconnects (at t=8s, 16s, 24s, 32s, 40s) that each only receive
  // 200 headers + `event: restarting` (45s) + EOF.
  for (let i = 1; i <= 5; i++) {
    h.advance(8000);
    const ev = h.instances.at(-1);
    assert.ok(ev, `reconnect #${i} exists`);
    ev.open();
    ev.emit("restarting", { reason: "upgrade", grace_ms: 45000 });
    ev.error(true);
    assert.equal(h.exports.sseDisconnected, false, `still inside original 45s grace at ${i * 8}s`);
  }

  // t=46s (6s after the 40s attempt -> 46s since first restart): MUST alert!
  h.advance(6000);
  assert.equal(h.exports.sseDisconnected, true, "repeated restarting + EOF must still alert at 45s");
  assert.equal(h.alertHarness.bar.hidden, false);
  assert.match(h.alertHarness.bar.innerHTML, /data-alert-id="sse:disconnected"/);

  // A 6th restarting frame after alert is already visible must not hide or reset it.
  h.advance(2000);
  const ev6 = h.instances.at(-1);
  ev6.open();
  ev6.emit("restarting", { reason: "upgrade", grace_ms: 45000 });
  ev6.error(true);
  assert.equal(h.exports.sseDisconnected, true, "restarting after expiry must keep disconnect alert visible");
  assert.equal(h.alertHarness.bar.hidden, false);
});

test("P1-2: bare 200 onopen without live stream data must NOT clear planned 45s restart grace", () => {
  const h = makeAuthHarness();
  h.exports.connect();
  const ev0 = h.instances[0];
  ev0.open();
  ev0.emit("ping", "");

  // t=0: Hub announces planned restart (45s) and disconnects.
  ev0.emit("restarting", { reason: "upgrade", grace_ms: 45000 });
  ev0.error(false);

  // t=5s: Reconnect receives ONLY bare HTTP 200 headers (onopen) and drops immediately (no live frame).
  h.advance(5000);
  ev0.open();
  ev0.error(false);

  // t=21s (16s after bare 200): MUST still be silent inside the original 45s planned grace!
  h.advance(16000);
  assert.equal(h.exports.sseDisconnected, false, "bare onopen must not downgrade 45s planned grace to 15s");
  assert.equal(h.alertHarness.bar.hidden, true);

  // t=45s (24s later): original 45s planned grace expires -> MUST alert on time!
  h.advance(24000);
  assert.equal(h.exports.sseDisconnected, true, "planned grace must still expire at 45s if no live frame arrives");
  assert.equal(h.alertHarness.bar.hidden, false);

  // Another bare 200 onopen + immediate error while alert is visible must NOT flicker it off!
  ev0.open();
  assert.equal(h.exports.sseDisconnected, true, "bare onopen must not clear visible disconnect alert before live frame");
  ev0.error(false);
  assert.equal(h.exports.sseDisconnected, true);

  // Real live frame clears alert and restores clean state.
  ev0.open();
  ev0.emit("state", { ok: true, agents: [], shells: [], machines: [] });
  assert.equal(h.exports.sseDisconnected, false, "real state frame must clear disconnect alert");
  assert.equal(h.exports.sseTransportDown, false);
  assert.equal(h.alertHarness.bar.hidden, true);
});

test("R2 P1-2: delayed first restarting(grace_ms=35000) arriving 10s after disconnect anchors at 45s (now+grace_ms) and ignores repeats", () => {
  const h = makeAuthHarness();
  h.exports.connect();
  const ev0 = h.instances[0];
  ev0.open();
  ev0.emit("ping", "");

  // t=0: client disconnects without having seen a restarting frame yet.
  ev0.error(true);
  assert.equal(h.exports.sseDisconnected, false);

  // t=10s: first reconnect hits alreadyRestarting hub, which sends decaying remaining grace_ms=35000 + EOF.
  h.advance(10000);
  const ev1 = h.instances.at(-1);
  assert.ok(ev1);
  ev1.open();
  ev1.emit("restarting", { reason: "upgrade", grace_ms: 35000 });
  ev1.error(true);

  // Repeated restarting frames at t=20s, 30s must NOT extend past 45s.
  for (const step of [10000, 10000]) {
    h.advance(step);
    const ev = h.instances.at(-1);
    ev.open();
    ev.emit("restarting", { reason: "upgrade", grace_ms: 35000 });
    ev.error(true);
  }

  // t=36s (+6s after t=30s): MUST STILL be silent (previously alerted early at 35s because 0+35s instead of 10s+35s)!
  h.advance(6000);
  assert.equal(h.exports.sseDisconnected, false, "must stay silent at 36s (inside 10s+35s=45s window)");
  assert.equal(h.alertHarness.bar.hidden, true);

  // t=44s (+8s): still silent 1s before 45s.
  h.advance(8000);
  assert.equal(h.exports.sseDisconnected, false, "still silent at 44s");

  // t=45s (+1s): alerts right on schedule at 45s!
  h.advance(1000);
  assert.equal(h.exports.sseDisconnected, true, "must alert on schedule at 45s");
  assert.equal(h.alertHarness.bar.hidden, false);
});

test("R2 P1-3: primarySSEConnState reflects planned restart, expires to offline at 45s, clears on reconnect, and treats shutdown as offline", () => {
  const h = makeAuthHarness();
  h.exports.connect();
  const ev = h.instances[0];
  ev.open();
  ev.emit("ping", "");
  assert.equal(h.exports.primarySSEConnState(), "online");

  ev.emit("restarting", { reason: "upgrade", grace_ms: 45000 });
  assert.equal(h.exports.primarySSEConnState(), "restarting");
  ev.error(false);
  assert.equal(h.exports.primarySSEConnState(), "restarting");

  h.advance(44000);
  assert.equal(h.exports.primarySSEConnState(), "restarting");
  h.advance(1000);
  assert.equal(h.exports.primarySSEConnState(), "offline");

  ev.open();
  ev.emit("ping", "");
  assert.equal(h.exports.primarySSEConnState(), "online");

  ev.emit("restarting", { reason: "shutdown", grace_ms: 45000 });
  assert.equal(h.exports.primarySSEConnState(), "offline", "shutdown must never display yellow restarting");
});
