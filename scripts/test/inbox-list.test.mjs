import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const code = readFileSync(new URL("../../web/inbox-list.js", import.meta.url), "utf8");

function fixture({ sending, committing, drawing, listOptions } = {}) {
  const timers = new Map(), notices = [], sent = [], listeners = new Map();
  const data = { convs: [{ id: "chat", ext: "wechat", last_at: "old", unread: 1, app_unread: 1 }] };
  let next = 0;
  const ctx = {
    window: {}, innerWidth: 390, console: { debug() {} },
    setTimeout: (callback) => { timers.set(++next, callback); return next; },
    clearTimeout: (id) => timers.delete(id),
  };
  vm.runInNewContext(code, ctx);
  const list = ctx.window.duomuInboxList.bind({
    addEventListener: (type, listener) => listeners.set(type, listener),
    querySelector: () => null,
  }, {
    data: () => data, active: () => "chat",
    api: sending || (async (_path, { body }) => { sent.push(body.if_current); }),
    commit: async (_, change) => {
      if (committing) await committing;
      data.convs[0] = change(data.convs[0]);
    },
    draw: drawing || (() => {}),
    toast: (text, _kind, opts) => {
      const notice = { text, action: opts?.action, closed: false };
      notices.push(notice);
      return () => { notice.closed = true; };
    },
    ...listOptions,
  });
  return { data, list, timers, notices, sent, listeners };
}

test("undo and opening a conversation both cancel a delayed read", () => {
  const f = fixture();
  f.list.act("chat", "read");
  assert.equal(f.list.present(f.data).convs[0].unread, 0);
  f.notices[0].action.onClick();
  assert.equal(f.list.present(f.data).convs[0].unread, 1);
  f.list.act("chat", "read");
  f.list.cancelRead("chat");
  assert.equal(f.timers.size, 0);
  assert.ok(f.notices.every((n) => n.closed));
  assert.deepEqual(f.sent, []);
});

for (const action of ["present", "read", "pointermove"]) {
  test(`new unread messages retire the old timer during ${action}`, async () => {
    const f = fixture();
    f.list.act("chat", "read");
    const oldTimer = [...f.timers.keys()][0];
    f.data.convs[0] = { ...f.data.convs[0], last_at: "new", unread: 2, app_unread: 2 };
    if (action === "present") {
      assert.equal(f.list.present(f.data).convs[0].unread, 2);
    } else if (action === "pointermove") {
      const shifts = [];
      const row = {
        dataset: { conv: "chat" }, setPointerCapture() {},
        parentElement: { classList: { add() {} }, style: { setProperty: (_, value) => shifts.push(value) } },
      };
      f.listeners.get("pointerdown")({
        isPrimary: true, pointerType: "touch", pointerId: 1, clientX: 130, clientY: 100,
        target: { closest: (selector) => selector === ".inbox-row" ? row : null },
      });
      f.listeners.get("pointermove")({ pointerId: 1, clientX: 215, clientY: 100 });
      assert.deepEqual(shifts, ["85px"]);
    }
    f.list.act("chat", "read");
    assert.equal(f.timers.has(oldTimer), false);
    assert.ok(f.notices[0].closed);
    assert.equal(f.timers.size, 1);
    f.notices[0].action.onClick();
    assert.equal(f.timers.size, 1);
    await [...f.timers.values()][0]();
    assert.equal(f.sent.length, 1);
    assert.equal(f.sent[0].last_at, "new");
    assert.equal(f.sent[0].unread, 2);
  });
}

test("opening applies the read acknowledgement while a stale list request finishes", async () => {
  let finishList, didDraw;
  const drawn = new Promise((resolve) => { didDraw = resolve; });
  const f = fixture({
    sending: async () => ({ conv: { id: "chat", last_at: "old", unread: 0 } }),
    committing: new Promise((resolve) => { finishList = resolve; }),
    drawing: didDraw,
  });
  const saving = f.list.seen("chat");
  await drawn;
  assert.equal(f.data.convs[0].unread, 1);
  assert.equal(f.list.present(f.data).convs[0].unread, 0);
  finishList();
  await saving;
  assert.equal(f.data.convs[0].unread, 0);
});

test("an older read acknowledgement preserves newly unread messages", async () => {
  let confirmRead;
  const f = fixture({ sending: () => new Promise((resolve) => { confirmRead = resolve; }) });
  const saving = f.list.seen("chat");
  // Some feeds update their unread count before repairing the last message preview.
  f.data.convs[0] = { ...f.data.convs[0], unread: 2, app_unread: 2 };
  confirmRead({ conv: { id: "chat", last_at: "old", unread: 0 } });
  await saving;
  assert.equal(f.list.present(f.data).convs[0].unread, 2);
});

test("reopening during a read shows the latest without hiding the inbox badge or sending a duplicate", async () => {
  let finishRead, count = 0;
  const f = fixture({ sending: () => {
    count++;
    return new Promise((resolve) => { finishRead = resolve; });
  } });
  const saving = f.list.seen("chat");
  assert.equal(f.list.forOpen(f.data.convs[0]).unread, 0);
  assert.equal(f.list.present(f.data).convs[0].unread, 1);
  assert.equal(f.list.forOpen({ ...f.data.convs[0], unread: 2 }).unread, 2);
  await f.list.seen("chat");
  assert.equal(count, 1);
  finishRead({ conv: { id: "chat", last_at: "old", unread: 0 } });
  await saving;
});

for (const changed of [false, true]) {
  test(`failed automatic reads stay quiet and retry only the same position (changed=${changed})`, async () => {
    const requests = [];
    const f = fixture({ sending: async (path, { body }) => {
      requests.push({ path, body });
      if (path === "/api/inbox/conv") throw new TypeError("connection interrupted");
      return { read: 1 };
    } });
    await f.list.seen("chat");
    assert.equal(f.list.forOpen(f.data.convs[0]).unread, 1);
    if (changed) f.data.convs[0] = { ...f.data.convs[0], unread: 2, app_unread: 2 };
    await f.list.retrySeen("chat");
    assert.equal(f.list.present(f.data).convs[0].unread, changed ? 2 : 0);
    assert.equal(f.notices.length, 0);
    assert.equal(requests.length, changed ? 1 : 2);
    if (!changed) {
      assert.equal(requests[1].path, "/api/inbox/read");
      assert.equal(requests[1].body.if_current.unread, 1);
    }
  });
}

test("swiping a document read uses the row snapshot and the document sync setting", async () => {
  const calls = [];
  const f = fixture({ sending: async (path, { body }) => calls.push({ path, body }) });
  Object.assign(f.data.convs[0], { kind: "doc", ext: "larkx", label: "飞书", unread: 2, app_unread: 2 });
  f.data.doc_read_back = true;
  const row = {
    dataset: { conv: "chat" }, offsetWidth: 360, setPointerCapture() {},
    parentElement: { classList: { add() {}, remove() {} }, style: { setProperty() {}, removeProperty() {} } },
  };
  f.listeners.get("pointerdown")({
    isPrimary: true, pointerType: "touch", pointerId: 1, clientX: 130, clientY: 100,
    target: { closest: (selector) => selector === ".inbox-row" ? row : null },
  });
  f.listeners.get("pointermove")({ pointerId: 1, clientX: 230, clientY: 100 });
  f.listeners.get("pointerup")({ type: "pointerup", pointerId: 1, clientX: 230 });
  assert.match(f.notices[0].text, /将同步飞书/);
  assert.equal(calls.length, 0);
  await [...f.timers.values()][0]();
  assert.equal(calls[0].path, "/api/inbox/read");
  assert.equal(calls[0].body.if_current.app_unread, 2);
  assert.equal(f.data.convs[0].unread, 0);
});

test("a read-only swipe uses its supplied save and read-back label", async () => {
  const saved = [], shifts = [];
  const f = fixture({ listOptions: {
    canPin: false, row: ".gh-row", rowID: (row) => row.dataset.ghItem,
    saveRead: async (item) => saved.push(item), readBackLabel: () => " GitHub",
  } });
  const row = {
    dataset: { ghItem: "chat" }, offsetWidth: 360, setPointerCapture() {},
    parentElement: { classList: { add() {}, remove() {} }, style: { setProperty: (_, value) => shifts.push(value), removeProperty() {} } },
  };
  const swipe = (clientX) => {
    f.listeners.get("pointerdown")({
      isPrimary: true, pointerType: "touch", pointerId: 1, clientX: 145, clientY: 100,
      target: { closest: (selector) => selector === ".gh-row" ? row : null },
    });
    f.listeners.get("pointermove")({ pointerId: 1, clientX, clientY: 100 });
    f.listeners.get("pointerup")({ type: "pointerup", pointerId: 1, clientX });
  };
  swipe(45);
  assert.deepEqual(shifts, []);
  assert.equal(f.timers.size, 0);
  assert.equal(f.notices.length, 0);
  swipe(245);
  assert.deepEqual(shifts, ["96px"]);
  assert.equal(f.notices[0].text, "已标为已读 · 将同步 GitHub");
  assert.equal(saved.length, 0);
  await [...f.timers.values()][0]();
  assert.deepEqual(saved, [f.data.convs[0]]);
  assert.deepEqual(f.sent, []);
});
