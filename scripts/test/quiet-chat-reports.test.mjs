import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

function loadHistoryModule() {
  const source = readFileSync(new URL("../../web/app-main-chat-history.js", import.meta.url), "utf8");
  const shared = {
    ROUTER: "collie",
    sup: { quiet_chat: true, entries: [], workers: [], pending: [] },
    state: { agents: [] },
  };
  let exportsObj = null;
  const ctx = vm.createContext({
    duomuApp: {
      register(genFn) {
        const it = genFn(shared);
        exportsObj = it.next().value;
        it.next();
      },
    },
    duomuThreads: { group: () => ({ folded: new Set(), member: new Map() }) },
    duomuIcons: { svg: () => "" },
    Set,
    Map,
    Date,
    Math,
    String,
    RegExp,
    Promise,
    setTimeout,
    clearTimeout,
  });
  vm.runInContext(source, ctx, { filename: "web/app-main-chat-history.js" });
  return exportsObj;
}

test("quietChatEvent folds routine progress reports but keeps blocked reports visible", () => {
  const { quietChatEvent } = loadHistoryModule();

  // New classified blocked report (tone: "blocked") stays visible.
  assert.equal(
    quietChatEvent({ role: "event", tone: "blocked", ref: "worker-a", text: "worker-a 回报：BLOCKED: need prod key · tried: mock · I'd pick: rotate" }),
    false,
  );

  // Legacy blocked report saved before classification (tone: "done") also stays visible.
  assert.equal(
    quietChatEvent({ role: "event", tone: "done", ref: "worker-a", text: "worker-a 回报：BLOCKED: need human approval" }),
    false,
  );
  assert.equal(
    quietChatEvent({ role: "event", tone: "done", ref: "worker-a", text: "worker-a 回报：  blocked：需要确认" }),
    false,
  );
  assert.equal(
    quietChatEvent({ role: "event", tone: "done", ref: "worker-a", text: "worker-a 回报：BLOCKED : waiting" }),
    false,
  );

  // A finished automatic switch is one folded line; a failure is not.
  assert.equal(quietChatEvent({ role: "event", tone: "info", text: "已自动换到 cc1 答完 · 「研发群」" }), true);
  assert.equal(quietChatEvent({ role: "event", tone: "error", text: "已自动换到 cc1 答完 · 「研发群」" }), false);

  // Routine progress reports remain folded in quiet chat mode.
  assert.equal(
    quietChatEvent({ role: "event", tone: "done", ref: "worker-a", text: "worker-a 回报：已完成单测并提交" }),
    true,
  );
  assert.equal(
    quietChatEvent({ role: "event", tone: "done", ref: "worker-a", text: "worker-a 回报：resolved previous BLOCKED: issue" }),
    true,
  );

  // Routine router maintenance (both current Duomu and legacy Collie copy) stays folded; non-event entries stay visible.
  assert.equal(
    quietChatEvent({ role: "event", tone: "info", ref: "", text: "Duomu 醒了，整理完记忆。" }),
    true,
  );
  assert.equal(
    quietChatEvent({ role: "event", tone: "info", ref: "", text: "Collie 醒了，整理完记忆。" }),
    true,
  );
  assert.equal(
    quietChatEvent({ role: "event", tone: "info", ref: "", text: "Collie 睡一会儿，回顾最近的对话。" }),
    true,
  );
  assert.equal(
    quietChatEvent({ role: "event", tone: "info", ref: "", text: "Collie 换了一个新会话，记忆已交接。" }),
    true,
  );
  assert.equal(
    quietChatEvent({ role: "collie", tone: "done", ref: "worker-a", text: "worker-a 回报：已完成" }),
    false,
  );
});

test("workerChatter hides status chatter without swallowing blocked or routine reports", () => {
  const { workerChatter } = loadHistoryModule();

  assert.equal(workerChatter({ role: "event", tone: "blocked", ref: "worker-a", text: "worker-a 等你确认" }), true);
  assert.equal(workerChatter({ role: "event", tone: "done", ref: "worker-a", text: "worker-a 完成了一轮" }), true);

  // Reports whose body happens to end with chatter words must stay visible.
  assert.equal(
    workerChatter({ role: "event", tone: "blocked", ref: "worker-a", text: "worker-a 回报：BLOCKED: 线上服务 已停止" }),
    false,
  );
  assert.equal(
    workerChatter({ role: "event", tone: "blocked", ref: "worker-a", text: "worker-a 回报：BLOCKED: 发布方案 等你确认" }),
    false,
  );
});
