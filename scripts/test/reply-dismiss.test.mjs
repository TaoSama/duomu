import { readAppSource } from "./app-source.cjs";
import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "node:vm";

const app = readAppSource();
const history = app.slice(app.indexOf("  function answersPending("), app.indexOf("  function clientPinSummary("));
const render = app.slice(app.indexOf("  function replyOptsIn("), app.indexOf("  function renderSuper(opts)"));
const esc = (s) => String(s).replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));

function renderCards(sup, dismissedAt = new Map()) {
  const ctx = { sup, pendingSays: [], dismissedLocal: new Set(), dismissedAt, esc,
    hhmm: (iso) => String(iso).match(/T(\d{2}:\d{2})/)?.[1] || "" };
  const replyOptsIn = vm.runInNewContext(history + render + "({ replyOptsIn })", ctx).replyOptsIn;
  return (entries) => replyOptsIn(entries, null, null, { dismissedAt });
}

test("ordinary opt and check rows end with a labeled dismiss button, while required choices omit it", () => {
  const option = { id: "opt", options: ["按这版实现", "先不做"] };
  const check = { id: "check", check: true };
  const required = { id: "required", options: ["批准", "拒绝"], require_choice: true };
  const leader = { id: "leader", options: ["批准", "拒绝"], tone: "leader-decision" };
  const entries = [option, check, required, leader];
  const replyOpts = renderCards({ hasPending: true, pending: [option, check, required, leader] })(entries);

  const optHTML = replyOpts(option, 0);
  assert.match(optHTML, /data-delegate="1"[\s\S]*data-reply-dismiss="opt"/);
  assert.match(optHTML, /<button type="button" class="reply-dismiss" data-reply-dismiss="opt" title="忽略提醒（不代做选择）" aria-label="忽略这条回复提醒，不代做选择"><svg[\s\S]*?<\/svg><span class="reply-dismiss-txt">忽略<\/span><\/button><button type="button" class="reply-defer" data-reply-defer="opt"[\s\S]*?<\/button><\/div>$/);
  assert.match(replyOpts(check, 1), /data-ack="check"[\s\S]*data-reply-dismiss="check"[\s\S]*data-reply-defer="check"/);
  for (const [card, index] of [[required, 2], [leader, 3]]) {
    const html = replyOpts(card, index);
    assert.doesNotMatch(html, /data-reply-dismiss=/);
    assert.doesNotMatch(html, /data-opt-write=/);
    assert.doesNotMatch(html, /data-delegate=/);
  }
});

test("dismissed opt renders an in-place ignored record with four read-only actions", () => {
  const card = { id: "opt", options: ["按这版实现", "先不做"] };
  const dismissedAt = new Map([["opt", { at: "2026-12-10T23:34:00Z", kind: "reply" }]]);
  const ctx = { sup: { hasPending: true, pending: [] }, pendingSays: [], dismissedLocal: new Set(), dismissedAt, esc,
    hhmm: () => "23:34", trayOpen: new Set(["main:opt"]) };
  const { replyOptsIn } = vm.runInNewContext(history + render + "({ replyOptsIn })", ctx);
  const html = replyOptsIn([card], null, null, { dismissedAt, trayOpen: ctx.trayOpen })(card, 0);
  assert.match(html, /tabindex="-1" data-settled-record="opt" data-settled-kind="dismissed"/);
  assert.match(html, /class="settled-pill is-dismissed"/);
  assert.match(html, /<span class="settled-pill-txt">已忽略<\/span>/);
  assert.match(html, /<span class="settled-time">23:34<\/span>/);
  assert.match(html, /aria-expanded="true"><span>收起备选<\/span>/);
  for (const label of ["按这版实现", "先不做", "自己写", "交给 Duomu"]) assert.match(html, new RegExp(`<span class="ro-opt">${label}</span>`));
  assert.doesNotMatch(html, /is-picked|data-opt=|data-reply-dismiss=/);
});

test("check acknowledgement remains 已看, while only reply X becomes 已忽略", () => {
  const card = { id: "check", check: true };
  const acknowledged = new Map([["check", "2026-12-10T23:34:00Z"]]);
  const ignored = new Map([["check", { at: "2026-12-10T23:34:00Z", kind: "reply" }]]);
  const ackHTML = renderCards({ hasPending: true, pending: [] }, acknowledged)([card])(card, 0);
  assert.match(ackHTML, /data-settled-kind="check"/);
  assert.match(ackHTML, /已看/);
  assert.doesNotMatch(ackHTML, /已忽略/);
  const ignoredHTML = renderCards({ hasPending: true, pending: [] }, ignored)([card])(card, 0);
  assert.match(ignoredHTML, /data-settled-kind="dismissed"/);
  assert.match(ignoredHTML, /class="settled-pill is-dismissed"/);
  assert.match(ignoredHTML, /已忽略/);
  assert.doesNotMatch(ignoredHTML, /data-ack=/);
});

test("persisted reply records stay settled without pending snapshots", () => {
  const option = { id: "opt", options: ["按这版实现", "先不做"] };
  const check = { id: "check", check: true };
  const dismissedAt = new Map([
    ["opt", { at: "2026-12-10T23:34:00Z", kind: "reply" }],
    ["check", { at: "2026-12-10T23:35:00Z", kind: "reply" }],
  ]);
  const replyOpts = renderCards({ hasPending: false, pending: [] }, dismissedAt)([option, check]);
  for (const [card, index] of [[option, 0], [check, 1]]) {
    const html = replyOpts(card, index);
    assert.match(html, /data-settled-kind="dismissed"/);
    assert.match(html, /已忽略/);
    assert.doesNotMatch(html, /data-reply-dismiss=/);
  }
});

function loadDismissFunctions(api, extra = {}) {
  const start = app.indexOf("  async function dismissPending(");
  const end = app.indexOf("  async function confirmClearPending(", start);
  const toasts = [];
  const ctx = {
    view: "collie", dismissedLocal: new Set(), dismissedAt: new Map(), persistDismissedAt() {},
    justSettled: new Map(), mutedAsksLocal: new Map(), inboxClearedLocal: new Map(), state: { agents: [] },
    pendingBarSig: "", pendingListSig: "", superDraft: () => ({}), setReply() {}, renderSide() {}, renderSuper() {},
    toast(message, kind, opts) { toasts.push({ message, kind, opts }); },
    api,
    ...extra,
  };
  return { ...vm.runInNewContext(app.slice(start, end) + "({ dismissPending, dismissReplyReminder, restoreClearedPending })", ctx),
    dismissedLocal: ctx.dismissedLocal, dismissedAt: ctx.dismissedAt, toasts };
}

test("reply dismissal waits for hub success, rolls back failure, and undo restores state", async () => {
  const calls = [];
  let fail = true;
  const { dismissReplyReminder, dismissedLocal, dismissedAt, toasts } = loadDismissFunctions(async (path, opts) => {
    calls.push([path, opts.body]);
    if (path === "/api/super/dismiss" && fail) throw new Error("injected failure");
    if (path === "/api/super/restore-pending") return { restored: 1, skipped: 0 };
    return { ok: true };
  });

  assert.equal(await dismissReplyReminder("e1"), false);
  assert.equal(dismissedLocal.size, 0);
  assert.equal(dismissedAt.size, 0);
  assert.equal(toasts.filter((item) => item.opts?.action).length, 0);
  assert.equal(toasts.at(-1).kind, "attn");

  fail = false;
  assert.equal(await dismissReplyReminder("e1"), true);
  assert.equal(dismissedLocal.has("e1"), true);
  assert.equal(dismissedAt.get("e1").kind, "reply");
  const success = toasts.find((item) => item.opts?.action);
  assert.equal(success.message, "已忽略这条回复 · 未代做选择");
  assert.equal(success.opts.ms, 5000);
  assert.equal(success.opts.action.label, "撤销");

  assert.equal(await dismissReplyReminder("e1"), false);
  assert.equal(calls.filter(([path]) => path === "/api/super/dismiss").length, 2);
  await success.opts.action.onClick();
  assert.equal(dismissedLocal.has("e1"), false);
  assert.equal(dismissedAt.has("e1"), false);
  assert.equal(calls.at(-1)[0], "/api/super/restore-pending");
  assert.equal(JSON.stringify(calls.at(-1)[1]), JSON.stringify({ pending_ids: ["e1"], unmute_panes: [], inbox: [] }));
  assert.equal(toasts.at(-1).message, "已恢复 1 项提醒");
});

test("skipped reply undo preserves the ignored record and legacy bulk undo stays unchanged", async () => {
  let skipped = true;
  const { dismissReplyReminder, restoreClearedPending, dismissedLocal, dismissedAt, toasts } = loadDismissFunctions(async (path) => {
    if (path === "/api/super/dismiss") return { ok: true };
    if (path === "/api/super/restore-pending") return skipped ? { restored: 0, skipped: 1 } : { restored: 1, skipped: 0 };
    throw new Error(`unexpected request: ${path}`);
  });

  assert.equal(await dismissReplyReminder("e1"), true);
  const success = toasts.find((item) => item.opts?.action);
  await success.opts.action.onClick();
  assert.equal(dismissedLocal.has("e1"), false);
  assert.equal(dismissedAt.get("e1").kind, "reply");
  assert.equal(toasts.at(-1).message, "外部状态已同步，无法撤销");
  const card = { id: "e1", options: ["按这版实现", "先不做"] };
  const html = renderCards({ hasPending: true, pending: [] }, dismissedAt)([card])(card, 0);
  assert.match(html, /data-settled-kind="dismissed"/);
  assert.match(html, /已忽略/);

  const legacyAt = "2026-12-10T23:00:00Z";
  dismissedAt.set("legacy", legacyAt);
  skipped = false;
  await restoreClearedPending({ pending_ids: ["legacy"], unmute_panes: [], inbox: [] });
  assert.equal(dismissedAt.get("legacy"), legacyAt);
});

test("undo focuses the restored X after repaint and the ignored record when restore is skipped", async () => {
  let skipped = false;
  let xAvailable = false;
  const focused = [];
  const { dismissReplyReminder, dismissedAt, toasts } = loadDismissFunctions(async (path) => {
    if (path === "/api/super/dismiss") return { ok: true };
    if (path === "/api/super/restore-pending") return skipped ? { restored: 0, skipped: 1 } : { restored: 1, skipped: 0 };
    throw new Error(`unexpected request: ${path}`);
  }, {
    $(selector) {
      const settled = selector.match(/data-settled-record="([^"]+)"/);
      if (settled) {
        const id = settled[1];
        if (dismissedAt.get(id)?.kind !== "reply") return null;
        return { querySelector: () => ({ focus: () => focused.push(`settled:${id}`) }) };
      }
      const dismiss = selector.match(/data-reply-dismiss="([^"]+)"/);
      if (dismiss) return xAvailable ? { focus: () => focused.push(`dismiss:${dismiss[1]}`) } : null;
      return null;
    },
    CSS: { escape: (value) => value },
    sleep() { xAvailable = true; return Promise.resolve(); },
  });

  assert.equal(await dismissReplyReminder("e1"), true);
  await toasts.find((item) => item.opts?.action).opts.action.onClick();
  assert.equal(dismissedAt.has("e1"), false);
  assert.equal(focused.at(-1), "dismiss:e1");

  skipped = true;
  xAvailable = false;
  assert.equal(await dismissReplyReminder("e2"), true);
  await toasts.filter((item) => item.opts?.action).at(-1).opts.action.onClick();
  assert.equal(dismissedAt.get("e2").kind, "reply");
  assert.equal(focused.at(-1), "settled:e2");
});

test("reply X handler stops before option sending and preserves the caller scope", async () => {
  const start = app.indexOf("  async function submitSuperSay(");
  const end = app.indexOf('  $("#super-thread").addEventListener("click", onReplyOpt)', start);
  const calls = [];
  const ctx = { dismissReplyReminder: (...args) => calls.push(args) };
  const { onReplyOpt } = vm.runInNewContext(app.slice(start, end) + "({ onReplyOpt })", ctx);
  const button = { dataset: { replyDismiss: "e9" } };
  let prevented = false;
  await onReplyOpt({
    currentTarget: { id: "run-thread" },
    target: { closest: (selector) => selector === ".reply-dismiss[data-reply-dismiss]" ? button : null },
    preventDefault() { prevented = true; },
  });
  assert.equal(prevented, true);
  assert.deepEqual(calls, [["e9", "run"]]);
});

test("dismissed timestamp hydration accepts legacy ack strings and reply records only", () => {
  const start = app.indexOf("  const DISMISSED_AT_KEY");
  const end = app.indexOf("  const settledTrayOpen", start);
  const storage = new Map([["duomu.settledAckAt.v1", JSON.stringify({
    old: "2026-12-10T23:00:00Z",
    ignored: { at: "2026-12-10T23:34:00Z", kind: "reply" },
    unrelated: { at: "2026-12-10T23:35:00Z", kind: "other" },
  })]]);
  const ctx = {
    localStorage: {
      getItem: (key) => storage.get(key) ?? null,
      setItem: (key, value) => storage.set(key, value),
      removeItem: (key) => storage.delete(key),
    },
  };
  const { dismissedAt, persistDismissedAt } = vm.runInNewContext(app.slice(start, end) + "({ dismissedAt, persistDismissedAt })", ctx);
  assert.equal(dismissedAt.get("old"), "2026-12-10T23:00:00Z");
  assert.equal(dismissedAt.get("ignored").at, "2026-12-10T23:34:00Z");
  assert.equal(dismissedAt.get("ignored").kind, "reply");
  assert.equal(dismissedAt.has("unrelated"), false);
  dismissedAt.delete("old");
  persistDismissedAt();
  const saved = JSON.parse(storage.get("duomu.settledAckAt.v1"));
  assert.deepEqual(saved, { ignored: { at: "2026-12-10T23:34:00Z", kind: "reply" } });
});
