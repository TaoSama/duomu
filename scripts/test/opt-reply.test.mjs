import { readAppSource } from "./app-source.cjs";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "node:vm";

const app = readAppSource();
const history = app.slice(app.indexOf("  function answersPending("), app.indexOf("  function clientPinSummary("));
const render = app.slice(app.indexOf("  function replyOptsIn("), app.indexOf("  function renderSuper(opts)"));

function loadOptHelpers(sup = { hasPending: true, pending: [] }, pendingSays = [], dismissedLocal = new Set()) {
  return vm.runInNewContext(
    history + render + "({ answersPending, activePending, replyOptsIn })",
    { sup, pendingSays, dismissedLocal, esc: (s) => String(s).replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" }[c])) },
  );
}

test("option card renders write and delegate chips under expected rules", () => {
  const two = { id: "e1", options: ["移到 archive 留档", "直接删掉"] };
  const single = { id: "e2", options: ["继续"] };
  const dupZh = { id: "e3", options: ["移到 archive", "「你来定」吧！"] };
  const dupEn = { id: "e4", options: ["Keep", "**Up to you**."] };
  const dupDuomu = { id: "e5", options: ["留档", "交给 Duomu"] };
  const leader = { id: "e6", tone: "leader-decision", options: ["继续", "停止"] };
  const check = { id: "e7", check: true };
  const pending = [
    two,
    single,
    dupZh,
    dupEn,
    dupDuomu,
    { ...leader, require_choice: true },
    check,
  ];
  const { replyOptsIn } = loadOptHelpers({ hasPending: true, pending });
  const renderOpts = replyOptsIn(pending);

  const twoHTML = renderOpts(two, 0);
  assert.match(twoHTML, /class="reply-opt-write" data-opt-write="e1" aria-expanded="false"/);
  assert.match(twoHTML, /<span class="narrow-hide">自己写<\/span>/);
  assert.match(twoHTML, /class="reply-opt reply-opt-delegate" data-opt="交给 Duomu" data-delegate="1"/);
  assert.match(twoHTML, /class="reply-delegate-paw"/);
  assert.ok(twoHTML.indexOf("data-opt-write") < twoHTML.indexOf("reply-opt-delegate"));

  const singleHTML = renderOpts(single, 1);
  assert.match(singleHTML, /data-opt-write="e2"/);
  assert.doesNotMatch(singleHTML, /reply-opt-delegate/);

  for (const [idx, item] of [[2, dupZh], [3, dupEn], [4, dupDuomu]]) {
    const html = renderOpts(item, idx);
    assert.match(html, /reply-opt-write/);
    assert.doesNotMatch(html, /reply-opt-delegate/);
  }

  const leaderHTML = renderOpts(leader, 5);
  assert.match(leaderHTML, /data-opt="继续"/);
  assert.doesNotMatch(leaderHTML, /reply-opt-write/);
  assert.doesNotMatch(leaderHTML, /reply-opt-delegate/);

  const checkHTML = renderOpts(check, 6);
  assert.match(checkHTML, /data-ack="e7"/);
  assert.doesNotMatch(checkHTML, /reply-opt-write/);
  assert.doesNotMatch(checkHTML, /reply-opt-delegate/);
});

test("linked card sets aria-expanded without inline .reply-write and unlinked card echoes saved draft", () => {
  const two = { id: "e1", options: ["移到 archive 留档", "直接删掉"] };
  const leader = { id: "e2", tone: "leader-decision", options: ["继续", "停止"] };
  const { replyOptsIn } = loadOptHelpers({ hasPending: true, pending: [two, { ...leader, require_choice: true }] });
  const openHTML = replyOptsIn([two, leader], { entry: "e1", scope: "main" }, () => "保留三天")(two, 0, "main");
  assert.match(openHTML, /aria-expanded="true"/);
  assert.doesNotMatch(openHTML, /class="reply-write"/);
  assert.doesNotMatch(openHTML, /class="draft-dot"/);

  const draftHTML = replyOptsIn([two], null, (id) => id === "e1" ? "先保留三天，等 CI 过" : "")(two, 0, "main");
  assert.match(draftHTML, /class="reply-opt-write has-draft" data-opt-write="e1" aria-expanded="false"/);
  assert.match(draftHTML, /class="draft-dot"/);
  assert.match(draftHTML, /<span class="draft-preview">· 先保留三天，等 CI 过<\/span>/);

  const otherScopeHTML = replyOptsIn([two], { entry: "e1", scope: "main" })(two, 0, "run");
  assert.match(otherScopeHTML, /aria-expanded="false"/);
  assert.doesNotMatch(otherScopeHTML, /class="reply-write"/);

  const leaderHTML = replyOptsIn([two, leader], { entry: "e2", scope: "main" })(leader, 1, "main");
  assert.doesNotMatch(leaderHTML, /reply-opt-write/);
  assert.doesNotMatch(leaderHTML, /class="reply-write"/);
});

test("answersPending accepts answer=true for free-text and delegate replies and restores on failure", () => {
  const opt = { id: "e1", options: ["移到 archive 留档", "直接删掉"] };
  const pendingSays = [];
  const sup = { hasPending: true, pending: [opt] };
  const { answersPending, activePending, replyOptsIn } = loadOptHelpers(sup, pendingSays);

  // Plain quoted follow-up without answer=true keeps card pending.
  const followUp = { role: "user", text: "先帮我看一下 CI", re: { entry: "e1" }, pending: true };
  assert.equal(answersPending(followUp, "e1", opt.options), false);
  pendingSays.push(followUp);
  assert.deepEqual(activePending().map((p) => p.id), ["e1"]);

  // Custom reply with answer=true optimistically resolves pending card.
  const custom = { role: "user", text: "先别删，挪到 archive 前查下 CI", re: { entry: "e1" }, answer: true, pending: true };
  assert.equal(answersPending(custom, "e1", opt.options), true);
  pendingSays.push(custom);
  assert.equal(activePending().length, 0);
  const settledHTML = replyOptsIn([opt, custom])(opt, 0);
  assert.doesNotMatch(settledHTML, /class="reply-opts\b/);
  assert.match(settledHTML, /data-settled-record="e1" data-settled-kind="custom"/);
  assert.match(settledHTML, /先别删，挪到 archive 前查下 CI/);
  assert.doesNotMatch(settledHTML, /自定义/);

  // When delivery fails (pending=false), the card reappears while text stays in pendingSays for retry.
  custom.pending = false;
  assert.deepEqual(activePending().map((p) => p.id), ["e1"]);
  assert.match(replyOptsIn([opt])(opt, 0), /data-opt-write="e1"/);

  // Delegate ("交给 Duomu") with answer=true also resolves optimistically.
  const delegated = { role: "user", text: "交给 Duomu", re: { entry: "e1" }, answer: true, pending: true };
  pendingSays.push(delegated);
  assert.equal(activePending().length, 0);
});

test("CSS and HTML include bottom-composer link bar, draft echo, 44px mobile send box, and a11y rules", () => {
  const msgCss = readFileSync(new URL("../../web/app-messages.css", import.meta.url), "utf8");
  const compCss = readFileSync(new URL("../../web/app-composer.css", import.meta.url), "utf8");
  const html = readFileSync(new URL("../../web/index.html", import.meta.url), "utf8");
  assert.match(msgCss, /\.reply-opt-write\b[\s\S]*dashed var\(--line-2\)/);
  assert.match(msgCss, /\.reply-opt-write\[aria-expanded="true"\]/);
  assert.match(msgCss, /\.reply-opt-write\.has-draft\b/);
  assert.doesNotMatch(msgCss, /\.reply-write\b/);
  assert.match(msgCss, /\.reply-opt\.reply-opt-delegate\b[\s\S]*border-color:\s*transparent/);
  assert.match(msgCss, /@media \(forced-colors: active\)[\s\S]*outline-color:\s*Highlight/);
  assert.match(msgCss, /@media \(prefers-reduced-motion: reduce\)[\s\S]*transform:\s*none/);
  assert.match(compCss, /\.opt-link-bar\b/);
  assert.match(compCss, /\.cbox\.linked\s*>\s*\.re-draft,\s*\n\.cbox\.linked\s+\.cbar\s*>\s*\.chips\s*\{\s*display:\s*none;\s*\}/);
  assert.doesNotMatch(compCss, /\.cbox\.linked[^>]*:is\([^)]*\.(?:files|qd|attach)/);
  assert.match(compCss, /\.send\.has-circle\b[\s\S]*\.send-circle\b/);
  assert.match(compCss, /\.send\.has-circle::after\s*\{\s*content:\s*none;\s*\}/);
  assert.match(html, /<div class="thread-collapse-pad" id="thread-collapse-pad"/);
  assert.match(html, /<script src="\/app-opt-compose\.js"><\/script>/);
});

test("onReplyOpt delegates write chip to optCompose.link, sends answer=true for delegate, blocks reentry, and restores on failure", async () => {
  const start = app.indexOf("  async function submitSuperSay(");
  const end = app.indexOf('  $("#super-thread").addEventListener("click", onReplyOpt)');
  assert.ok(start >= 0 && end > start);
  const posts = [];
  const linked = [];
  const unlinked = [];
  const settled = [];
  let failNext = false;
  let resolveSlow;
  let slowMode = false;
  const pendingSays = [];
  const ctx = vm.createContext({
    crypto: { getRandomValues: (arr) => arr.fill(1) },
    AbortSignal: { timeout: () => undefined },
    Date,
    console,
    view: "collie",
    viewScroller: () => ({ scrollTop: 0, scrollHeight: 100, clientHeight: 100 }),
    superAtBottom: () => true,
    rememberSuperJumpBack() {},
    duomuAnchorGuard: { arm() {}, disarm() {} },
    superRead: { skippedUnread: null, waterline: () => ({ firstUnread: "", unread: 0 }) },
    jumpSeq: 0,
    flashEntry: { id: "", until: 0 },
    activeDuomuRestore: null,
    readPlacement: 0,
    targetNow: () => ({}),
    target: null,
    modelNow: () => ({}),
    pendingSays,
    renderSide() {},
    renderSuper() {},
    markSuperRead() {},
    superDraft: () => ({}),
    setReply() {},
    toast() {},
    optCompose: {
      link: (id, scope) => linked.push([id, scope]),
      unlinkIfEntry: (id, reason) => unlinked.push([id, reason]),
      onCardSettled: (id) => settled.push(id),
      resetCollapsePad() {},
    },
    chatEntries: () => [{ id: "e1", text: "旧回滚脚本怎么处理？" }],
    async api(path, { body }) {
      posts.push([path, body]);
      if (slowMode) {
        await new Promise((r) => { resolveSlow = r; });
      }
      if (failNext) {
        const err = new Error("Hub 没能保存这条消息");
        err.status = 500;
        err.code = "queue_write_failed";
        throw err;
      }
      return { entry: "e99" };
    },
  });
  const { onReplyOpt } = vm.runInContext(
    app.slice(start, end) + "({ onReplyOpt })",
    ctx,
  );

  // Clicking "自己写" delegates to optCompose.link with correct scope.
  const writeBtn = { dataset: { optWrite: "e1" } };
  await onReplyOpt({
    currentTarget: { id: "super-thread" },
    preventDefault() {},
    target: { closest: (s) => s === "[data-opt-write]" ? writeBtn : null },
  });
  assert.deepEqual(linked, [["e1", "main"]]);

  await onReplyOpt({
    currentTarget: { id: "run-thread" },
    preventDefault() {},
    target: { closest: (s) => s === "[data-opt-write]" ? writeBtn : null },
  });
  assert.deepEqual(linked, [["e1", "main"], ["e1", "run"]]);

  // Delegate click unlinks without clearing draft before server confirms; 4xx/failure never calls onCardSettled.
  const btn = { dataset: { opt: "交给 Duomu", delegate: "1" }, disabled: false, closest: (s) => s.includes("reply-opts") ? grp : null };
  const grp = { dataset: { entry: "e1" }, isConnected: true, querySelectorAll: () => [btn] };
  slowMode = true;
  const first = onReplyOpt({ target: { closest: (s) => s === ".reply-opt[data-opt]" ? btn : null } });
  const second = onReplyOpt({ target: { closest: (s) => s === ".reply-opt[data-opt]" ? btn : null } });
  assert.equal(btn.disabled, true);
  assert.equal(grp.dataset.busy, "1");
  assert.deepEqual(unlinked, [["e1", "preset"]]);
  assert.deepEqual(settled, []);
  await Promise.resolve();
  assert.equal(posts.length, 1);
  assert.equal(posts[0][1].text, "交给 Duomu");
  assert.equal(posts[0][1].re, "e1");
  assert.equal(posts[0][1].answer, true);
  assert.equal(pendingSays[0].answer, true);
  assert.equal(pendingSays[0].pending, true);
  failNext = true;
  resolveSlow();
  await Promise.all([first, second]);
  assert.equal(pendingSays[0].pending, false);
  assert.equal(pendingSays[0].receipt.state, "failed");
  assert.deepEqual(settled, []);
  assert.equal(btn.disabled, false);
  assert.equal(grp.dataset.busy, undefined);

  // Confirmed 200 ("queued") calls onCardSettled once.
  slowMode = false;
  failNext = false;
  await onReplyOpt({ target: { closest: (s) => s === ".reply-opt[data-opt]" ? btn : null } });
  assert.equal(pendingSays[1].receipt.state, "queued");
  assert.deepEqual(settled, ["e1"]);
});


test("write chip cancels the auto-pick countdown before the draft box opens", async () => {
  const start = app.indexOf("  async function submitSuperSay(");
  const end = app.indexOf('  $("#super-thread").addEventListener("click", onReplyOpt)');
  const linked = [];
  const cancels = [];
  let finishCancel;
  const ctx = vm.createContext({
    console,
    renderSuper() {},
    optCompose: { link: (id, scope) => linked.push([id, scope]) },
    cancelAutoPickOnDraft: (id) => {
      cancels.push(id);
      return new Promise((resolve) => { finishCancel = resolve; });
    },
  });
  const { onReplyOpt } = vm.runInContext(app.slice(start, end) + "({ onReplyOpt })", ctx);
  const writeBtn = { dataset: { optWrite: "e1" } };
  const click = () => onReplyOpt({
    currentTarget: { id: "super-thread" },
    preventDefault() {},
    target: { closest: (s) => s === "[data-opt-write]" ? writeBtn : null },
  });
  const first = click();
  await click();
  assert.deepEqual(cancels, ["e1"]);
  assert.deepEqual(linked, []);
  finishCancel(true);
  await first;
  assert.deepEqual(linked, [["e1", "main"]]);

  const refused = click();
  finishCancel(false);
  await refused;
  assert.deepEqual(linked, [["e1", "main"]], "a failed cancel must not open the box");
});
