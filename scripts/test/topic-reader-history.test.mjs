import test from "node:test";
import assert from "node:assert/strict";
import { createTopicReplyHarness } from "./topic-reply-harness.mjs";

function topicReaderHistory(length = 3) {
  const { shared, win, ids, openTopicBtn } = createTopicReplyHarness();
  const { history } = win;
  const chat = { duomuIdx: 1, taskPanel: { tab: "topics" } };
  shared.navCur = chat.duomuIdx;
  Object.assign(history, { length, state: chat });
  shared.layerStep = (state) => {
    history.state = { ...history.state, ...state, duomuIdx: ++shared.navCur };
  };
  const backListeners = new Set(), timers = new Map();
  let timerId = 0;
  win.addEventListener = (name, cb) => { if (name === "popstate") backListeners.add(cb); };
  win.removeEventListener = (name, cb) => { if (name === "popstate") backListeners.delete(cb); };
  win.setTimeout = (cb) => { timers.set(++timerId, cb); return timerId; };
  win.clearTimeout = (id) => timers.delete(id);
  const visit = (state) => {
    history.state = { ...state };
    shared.navCur = state.duomuIdx;
    shared.syncRun();
    for (const cb of backListeners) cb({ state: history.state });
  };
  return {
    chat, history, shared, win, visit, openTopicBtn,
    finishTimers: () => { for (const [id, cb] of timers) { timers.delete(id); cb(); } },
    close: () => ids["#run-view"].dispatch("click", { target: { closest: (sel) => sel === "[data-run-close]" } }),
  };
}

for (const [name, length, navigation] of [
  ["no previous top-level entry", 3, { canGoBack: false }],
  ["a previous entry in another document", 3, {
    canGoBack: true, currentEntry: { index: 1 }, entries: () => [{ sameDocument: false }],
  }],
  ["legacy history with a single entry", 1, undefined],
  ["legacy Back without top-level popstate", 3, undefined],
  ["top-level traversal rejected", 3, {
    canGoBack: true,
    currentEntry: { index: 1 },
    entries: () => [{ key: "chat", sameDocument: true }],
    traverseTo: () => ({ finished: Promise.reject(new DOMException("Aborted", "AbortError")) }),
  }],
]) {
  test(`closing topic reader clears its saved entry with ${name}`, async (t) => {
    const h = topicReaderHistory(length);
    h.win.navigation = navigation;
    const back = t.mock.method(h.history, "back");
    h.openTopicBtn("登录改版");
    const original = h.history.state;
    h.close();
    assert.equal(h.shared.topicReaderName, "");

    if (name === "legacy Back without top-level popstate") {
      assert.equal(h.history.state.reader?.name, "登录改版");
      h.shared.syncRun();
      assert.equal(h.shared.topicReaderName, "", "sync must not reopen the reader while Back is pending");
    }
    await Promise.resolve();
    h.finishTimers();
    assert.equal(back.mock.callCount(), !navigation && length > 1 ? 1 : 0);
    assert.equal(h.history.state.reader, undefined);
    assert.equal(h.history.state.readerStart, undefined);
    assert.deepEqual(h.history.state.taskPanel, h.chat.taskPanel);

    // An older layered entry can still carry this reader's opening index.
    h.visit({ ...original, duomuIdx: original.duomuIdx + 1 });
    assert.equal(h.history.state.reader, undefined);
    assert.equal(h.history.state.closedPane, true);
    assert.equal(h.shared.topicReaderName, "");
  });
}

for (const modern of [false, true]) {
  test(`successful ${modern ? "top-level traversal" : "legacy Back"} preserves Forward into the topic reader`, async (t) => {
    const h = topicReaderHistory();
    const back = t.mock.method(h.history, "back", () => h.visit(h.chat));
    const chatEntry = { key: "chat", index: 0, sameDocument: true };
    let traverse;
    if (modern) {
      const nav = h.win.navigation = {
        canGoBack: true,
        currentEntry: { key: "reader", index: 1 },
        entries: () => [chatEntry, nav.currentEntry],
        traverseTo() {
          nav.currentEntry = chatEntry;
          h.visit(h.chat);
          return { finished: Promise.resolve() };
        },
      };
      traverse = t.mock.method(nav, "traverseTo");
    }
    h.openTopicBtn("登录改版");
    const forward = h.history.state;
    h.close();
    await Promise.resolve();
    h.finishTimers();
    assert.equal(h.shared.topicReaderName, "");
    assert.equal(h.history.state.duomuIdx, h.chat.duomuIdx);
    assert.equal(back.mock.callCount(), modern ? 0 : 1);
    if (modern) assert.equal(traverse.mock.calls[0].arguments[0], "chat");
    h.visit(forward);
    assert.equal(h.shared.topicReaderName, "登录改版");
  });
}

test("opening another topic during a stalled Back retires the old reader only", () => {
  const h = topicReaderHistory();
  h.openTopicBtn("登录改版");
  const original = h.history.state;
  h.close();
  h.openTopicBtn("数据迁移");
  const next = h.history.state;
  h.finishTimers();
  assert.equal(h.shared.topicReaderName, "数据迁移");
  assert.equal(h.history.state.reader.name, "数据迁移");

  h.visit(original);
  assert.equal(h.shared.topicReaderName, "");
  assert.equal(h.history.state.reader, undefined);
  h.visit(next);
  assert.equal(h.shared.topicReaderName, "数据迁移");
});

function replyRunHistory(length) {
  const h = topicReaderHistory(length);
  const root = { id: "root", role: "collie", text: "Root" };
  h.shared.runs.threads.set(root.id, { root, items: [], latest: root, parentOf: () => "" });
  assert.equal(h.shared.openRun(root.id), true);
  return h;
}

test("legacy reply dismissal restores the parent and preserves Forward", (t) => {
  const h = replyRunHistory();
  const opening = h.history.state;
  const back = t.mock.method(h.history, "back");
  h.close();
  assert.equal(h.shared.runOpen, null);
  assert.equal(back.mock.callCount(), 1);
  h.visit(h.chat);
  h.finishTimers();
  assert.deepEqual(h.history.state, h.chat);
  h.visit(opening);
  assert.equal(h.shared.runOpen?.root, opening.run);
});

for (const scenario of ["a child-frame Back", "no history", "rejected traversal"]) {
  test(`dismissing a reply run with ${scenario} clears only the run layer`, async (t) => {
    const h = replyRunHistory(scenario === "no history" ? 1 : 3);
    const opening = h.history.state;
    const back = t.mock.method(h.history, "back");
    if (scenario === "rejected traversal") {
      h.win.navigation = {
        currentEntry: { key: "run", index: 1 },
        entries: () => [{ key: "chat", sameDocument: true }],
        traverseTo: () => ({ finished: Promise.reject(new DOMException("Aborted", "AbortError")) }),
      };
    }

    h.close();
    assert.equal(h.shared.runOpen, null);
    if (scenario === "a child-frame Back") {
      assert.equal(h.history.state.run, opening.run, "wait for a top-level popstate before clearing the step");
      h.visit(opening);
      assert.equal(h.shared.runOpen, null, "the pending dismissal suppresses another render of its opening step");
    }
    await Promise.resolve();
    h.finishTimers();
    assert.equal(back.mock.callCount(), scenario === "a child-frame Back" ? 1 : 0);
    assert.equal(h.history.state.run, undefined);
    assert.equal(h.history.state.runStart, undefined);
    assert.deepEqual(h.history.state.taskPanel, h.chat.taskPanel);

    h.visit({ ...opening, duomuIdx: opening.duomuIdx + 1 });
    assert.equal(h.shared.runOpen, null);
    assert.equal(h.history.state.run, undefined);
  });
}
