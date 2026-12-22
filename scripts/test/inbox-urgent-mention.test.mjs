import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const source = (name) => readFileSync(new URL("../../web/" + name, import.meta.url), "utf8");
const nextTick = () => new Promise((resolve) => setImmediate(resolve));

function createMentionCtx() {
  const listeners = new Map();
  const win = {
    duomuIcons: { svg: (n) => `<i data-ico="${n}"></i>` },
    duomuMarkdown: { esc: (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c])) },
    addEventListener(type, fn) { listeners.set(type, fn); },
    innerWidth: 1280,
    innerHeight: 800,
  };
  const ctx = {
    window: win,
    globalThis: null,
    document: { body: { append() {} }, createElement: () => ({ setAttribute() {}, addEventListener() {}, style: {}, matches: () => false }) },
    DuomuI18n: {
      t: (_k, vars, zh) => vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh,
      onChange: () => {},
    },
  };
  ctx.globalThis = ctx;
  vm.runInNewContext(source("inbox-mention.js"), ctx);
  return ctx.duomuInboxMention;
}

function createLarkFixture({ kind = "group", message, targets, urgentResponse, urgentError, menuHistory = true } = {}) {
  let now = 1000, timer = null, step = 0, lang = "zh";
  const langListeners = new Set();
  const calls = [], toasts = [], entries = [null];
  const classes = new Set();
  const attrs = new Map();
  const handlers = new Map();
  const children = new Map();

  const makeEl = (extra = {}) => ({
    hidden: false,
    disabled: false,
    value: "",
    textContent: "",
    innerHTML: "",
    dataset: {},
    classList: {
      set: new Set(),
      toggle(c, force) {
        if (force === undefined) { if (this.set.has(c)) this.set.delete(c); else this.set.add(c); }
        else if (force) this.set.add(c);
        else this.set.delete(c);
      },
      contains(c) { return this.set.has(c); },
    },
    setAttribute(k, v) { this._attrs = this._attrs || new Map(); this._attrs.set(k, String(v)); },
    getAttribute(k) { return this._attrs?.get(k); },
    focus() {},
    closest() { return null; },
    ...extra,
  });

  const dialog = {
    open: false,
    isConnected: true,
    innerHTML: "",
    style: { setProperty() {} },
    classList: {
      toggle(c, force) {
        if (force === undefined) { if (classes.has(c)) classes.delete(c); else classes.add(c); }
        else if (force) classes.add(c);
        else classes.delete(c);
      },
      contains(c) { return classes.has(c); },
    },
    setAttribute(k, v) { attrs.set(k, String(v)); },
    getAttribute(k) { return attrs.get(k); },
    showModal() { this.open = true; },
    close() { this.open = false; },
    contains: () => true,
    addEventListener(name, fn) { handlers.set(name, fn); },
    dispatch(name, data = {}) {
      const ev = { target: this, preventDefault() { this.defaultPrevented = true; }, ...data };
      handlers.get(name)?.(ev);
      return ev;
    },
    querySelector(sel) {
      if (!children.has(sel)) children.set(sel, makeEl());
      return children.get(sel);
    },
    querySelectorAll() { return []; },
  };
  const docHandlers = new Map();
  const document = {
    activeElement: null,
    body: { append() {} },
    createElement: () => dialog,
    addEventListener(name, fn) { docHandlers.set(name, fn); },
    dispatch(name, data = {}) {
      const ev = { target: this, preventDefault() { this.defaultPrevented = true; }, ...data };
      docHandlers.get(name)?.(ev);
      return ev;
    },
  };
  const rootHandlers = new Map();
  const msgEl = {
    isConnected: true,
    getBoundingClientRect: () => ({ left: 10, top: 200, bottom: 260 }),
    closest(sel) {
      if (sel === "[data-lark-message]") return this;
      if (sel === "[data-msg-id]") return { dataset: { msgId: message.id } };
      return null;
    },
  };
  const root = {
    addEventListener(name, fn) { rootHandlers.set(name, fn); },
    dispatch(name, data = {}) {
      const ev = { target: this, preventDefault() { this.defaultPrevented = true; }, ...data };
      rootHandlers.get(name)?.(ev);
      return ev;
    },
    querySelector(sel) {
      if (sel === `[data-msg-id="${message.id}"]`) return { querySelector: () => msgEl };
      return null;
    },
  };
  const dict = {
    "lark.urgent": ["加急", "Urgent"],
    "lark.urgentTitle": ["消息加急", "Send urgent alert"],
    "lark.urgentPickAria": ["选择加急对象", "Choose urgent recipients"],
    "lark.urgentSend": ["发送加急", "Send urgent"],
    "lark.urgentSendSms": ["发送短信加急", "Send SMS urgent"],
    "lark.urgentSendPhone": ["发送电话加急", "Send phone urgent"],
    "lark.urgentConfirm": ["确认加急", "Send urgent"],
    "lark.urgentSmsWarn": ["将发送手机短信强提醒，消耗企业加急额度。", "Sends an SMS alert and uses your org's urgent quota."],
    "lark.urgentPhoneWarn": ["将外呼接收人手机电话，消耗企业加急额度。", "Calls recipients' phones and uses your org's urgent quota."],
    "lark.urgentSelectedCount": ["已选 {n} 人", "{n} selected"],
    "lark.urgentSentApp": ["已发送应用内加急", "In-app urgent sent"],
    "lark.urgentSentSms": ["已发送短信加急", "SMS urgent sent"],
    "lark.urgentSentPartial": ["已加急 {ok} 人（{skipped} 人未送达）", "Urgent sent to {ok} ({skipped} skipped)"],
    "lark.urgentUncertain": ["未收到加急回执，可能已发送，请到飞书确认", "Urgent status uncertain—please check Feishu"],
    "lark.urgentNoSms": ["不支持短信", "No SMS"],
    "lark.urgentNoPhone": ["不支持电话", "No phone"],
  };
  const i18n = {
    getLang: () => lang,
    t(k, vars, zh) {
      const entry = dict[k];
      const raw = entry ? entry[lang === "en" ? 1 : 0] : (zh ?? k);
      return vars ? String(raw).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : raw;
    },
    onChange(fn) { langListeners.add(fn); },
  };
  const win = {
    duomuIcons: { svg: (n) => `<i data-ico="${n}"></i>` },
    innerWidth: 1280,
    innerHeight: 800,
    getSelection: () => null,
    addEventListener() {},
  };
  const ctx = {
    window: win,
    globalThis: null,
    document,
    TypeError,
    DuomuI18n: i18n,
    crypto: globalThis.crypto,
    CSS: { escape: (v) => v },
    performance: { now: () => now },
    setTimeout: (fn) => { timer = fn; return 1; },
    clearTimeout: () => { timer = null; },
    duomuInboxMessage: {
      legacyPreview: (s) => String(s || ""),
      plainText: (s) => String(s || ""),
      forwardView: () => "",
    },
  };
  ctx.globalThis = ctx;
  for (const file of ["markdown.js", "inbox-emoji.js", "inbox-lark-render.js", "inbox-lark.js"]) {
    vm.runInNewContext(source(file), ctx);
  }
  const lark = win.duomuInboxLark;
  lark.init((s) => String(s ?? ""));
  const conv = { id: "larkx:c1", ext: "larkx", kind, name: kind === "dm" ? "李四" : "发布群" };
  const detail = { conv, msgs: [message], lark: { emoji: [{ key: "THUMBSUP", label: "赞" }] } };
  const binding = lark.bind(root, {
    detail: () => detail,
    convs: () => [conv],
    action: async (body) => {
      calls.push(body);
      if (body.action === "urgent_targets") return { urgent_targets: targets };
      if (body.action === "urgent") {
        if (urgentError) throw urgentError;
        return urgentResponse || { urgent: { status: "ok", type: body.urgent_type, chatter_ids: body.user_ids, skipped_ids: [] } };
      }
      return {};
    },
    menuSnapshot: () => entries[step],
    menuStep(snapshot, replace) {
      if (!menuHistory) return;
      if (replace) entries[step] = snapshot;
      else entries.splice(++step, entries.length, snapshot);
    },
    menuBack: () => menuHistory && step ? Promise.resolve().then(() => binding.syncMenu(entries[--step])) : undefined,
    draw() {},
    busy() {},
    replyMode() {},
    topicChanged() {},
    copy: () => true,
    topicBack: () => false,
    reload: async () => {},
    toast: (...args) => toasts.push(args),
  });
  binding.reset(conv.id);

  const btn = (dataset = {}, hasAttrs = []) => ({
    dataset,
    disabled: false,
    hasAttribute: (a) => hasAttrs.includes(a),
    closest: () => null,
  });
  const click = (b) => dialog.dispatch("click", { target: { closest: () => b } });
  const setLang = (next) => { lang = next; for (const fn of langListeners) fn(next); };
  const navigate = (delta) => {
    step += delta;
    while (binding.consumedForward(entries[step])) step += delta > 0 && step + 1 < entries.length ? 1 : -1;
    binding.syncMenu(entries[step]);
  };
  return { root, document, dialog, msgEl, binding, calls, toasts, btn, click, children, setLang, navigate, fireTimer: () => { timer?.(); timer = null; } };
}

test("context menu places urgent immediately after quote and forward only on own urgentable messages", () => {
  const own = { id: "m1", mine: true, can_urgent: true, can_recall: true, text: "已上线" };
  const f = createLarkFixture({ message: own });
  f.root.dispatch("contextmenu", { target: f.msgEl });
  const html = f.dialog.innerHTML;
  const iQuote = html.indexOf('data-lark-menu-action="quote"');
  const iForward = html.indexOf('data-lark-menu-action="forward"');
  const iUrgent = html.indexOf('data-lark-menu-action="urgent"');
  const iTopic = html.indexOf('data-lark-menu-action="create_topic"');
  const iRecall = html.indexOf('data-lark-menu-action="recall"');
  assert.ok(iQuote >= 0 && iForward > iQuote && iUrgent > iForward && iTopic > iUrgent && iRecall > iTopic, "menu order must be quote -> forward -> urgent -> create_topic -> ... -> recall");

  for (const hiddenCase of [
    { id: "m2", mine: false, can_urgent: true, text: "别人消息" },
    { id: "m3", mine: true, can_urgent: false, text: "不可加急" },
    { id: "out:pending", mine: true, can_urgent: true, text: "发送中" },
    { id: "m4", mine: true, can_urgent: true, view: { kind: "recalled" }, text: "已撤回" },
  ]) {
    const f2 = createLarkFixture({ message: hiddenCase });
    f2.root.dispatch("contextmenu", { target: f2.msgEl });
    assert.doesNotMatch(f2.dialog.innerHTML, /data-lark-menu-action="urgent"/);
  }
});

test("mobile long-press first tap on urgent inside dialog is never swallowed even if touchend was missed", async () => {
  const msg = { id: "m1", mine: true, can_urgent: true, text: "上线通知" };
  const f = createLarkFixture({
    message: msg,
    targets: { kind: "group", can_urgent: true, members: [{ id: "u1", name: "孙凯", mentioned: true, unread: true, sms_phone: true }] },
  });
  f.root.dispatch("pointerdown", { target: f.msgEl, pointerType: "touch", isPrimary: true });
  f.fireTimer();
  assert.equal(f.dialog.open, true);
  // Deliberately omit touchend (simulating touch/pointer edge case); first tap on dialog starts with pointerdown.
  f.dialog.dispatch("pointerdown");
  const ev = f.click(f.btn({ larkMenuAction: "urgent" }));
  assert.notEqual(ev.defaultPrevented, true, "first tap inside dialog must not be swallowed");
  await nextTick();
  assert.equal(f.calls[0].action, "urgent_targets");
  assert.equal(f.dialog.classList.contains("lark-urgent-dialog"), true);
});

test("group urgent modal pre-selects unread @ mentions, filters sms_phone on sms switch, and submits once", async () => {
  const msg = { id: "m10", mine: true, can_urgent: true, text: "@孙凯 @许宁 @林悦 请看" };
  const targets = {
    kind: "group",
    can_urgent: true,
    members: [
      { id: "u_sun", name: "孙凯", mentioned: true, unread: true, sms_phone: true },
      { id: "u_xu", name: "许宁", mentioned: true, unread: true, sms_phone: false },
      { id: "u_lin", name: "林悦", mentioned: true, unread: false, sms_phone: true },
      { id: "u_chen", name: "陈敏", mentioned: false, unread: true, sms_phone: true },
      { id: "u_zhao", name: "赵六", mentioned: false, unread: false, sms_phone: true },
    ],
  };
  const f = createLarkFixture({ message: msg, targets });
  f.root.dispatch("contextmenu", { target: f.msgEl });
  f.click(f.btn({ larkMenuAction: "urgent" }));
  await nextTick();

  assert.equal(f.calls[0].action, "urgent_targets");
  const listHTML = f.children.get("[data-urgent-list]").innerHTML;
  assert.match(listHTML, /消息中被 @/);
  assert.match(listHTML, /其他未读/);
  assert.match(listHTML, /<details class="urgent-read-group">/);
  assert.equal(f.children.get("[data-urgent-count]").textContent, "已选 2 人");

  // Switch to SMS -> shows warning and prunes sms_phone=false (u_xu)
  f.click(f.btn({ urgentType: "sms" }));
  assert.equal(f.children.get("[data-urgent-warn]").hidden, false);
  assert.match(f.children.get("[data-urgent-warn]").innerHTML, /短信强提醒/);
  assert.equal(f.children.get("[data-urgent-count]").textContent, "已选 1 人");
  assert.match(f.children.get("[data-urgent-list]").innerHTML, /不支持短信/);

  // Live language switch preserves channel & selection without re-fetching targets
  f.setLang("en");
  assert.equal(f.calls.length, 1, "language switch must not re-fetch urgent_targets");
  assert.equal(f.children.get("[data-urgent-count]").textContent, "1 selected");
  assert.match(f.children.get("[data-urgent-warn]").innerHTML, /SMS alert/);

  // Submit SMS urgent
  f.click(f.btn({}, ["data-lark-urgent-confirm"]));
  await nextTick();
  assert.equal(f.calls.length, 2);
  assert.deepEqual(JSON.parse(JSON.stringify(f.calls[1])), {
    id: "larkx:c1", action: "urgent", message_id: "m10", urgent_type: "sms", user_ids: ["u_sun"],
  });
  assert.equal(f.dialog.open, false);
  assert.equal(f.toasts[0][0], "SMS urgent sent");

  // Consumed urgent form is skipped by history navigation
  f.navigate(1);
  assert.equal(f.dialog.open, false);
});

test("urgent uncertain error closes dialog and never retries; DM urgent pre-selects peer", async () => {
  const dm = createLarkFixture({
    kind: "dm",
    message: { id: "dm1", mine: true, can_urgent: true, text: "评审改期了" },
    targets: { kind: "dm", can_urgent: true, peer: { id: "u_lisi", name: "李四", unread: true, sms_phone: true } },
    urgentError: new TypeError("Failed to fetch"),
  });
  dm.root.dispatch("contextmenu", { target: dm.msgEl });
  dm.click(dm.btn({ larkMenuAction: "urgent" }));
  await nextTick();
  assert.equal(dm.dialog.classList.contains("dm"), true);
  assert.match(dm.children.get("[data-urgent-list]").innerHTML, /李四/);
  dm.click(dm.btn({}, ["data-lark-urgent-confirm"]));
  await nextTick();
  assert.equal(dm.calls.length, 2);
  assert.deepEqual([...dm.calls[1].user_ids], ["u_lisi"]);
  assert.equal(dm.dialog.open, false);
  assert.equal(dm.toasts[0][0], "未收到加急回执，可能已发送，请到飞书确认");
});

test("mention reconcileSpans handles forward and reverse duplicate-name deletions without misbinding", () => {
  const M = createMentionCtx();

  // Case 1 (R2 edge case #3): bound "@林悦 " followed by manually typed "@林悦 你好" -> delete bound first copy
  const v1 = "@林悦 @林悦 你好";
  const spans1 = [{ id: "u_lin", name: "林悦", start: 0, end: 3 }];
  const afterDelBound = M.reconcileSpans(spans1, v1, "@林悦 你好", 0, 4, 0);
  assert.deepEqual(JSON.parse(JSON.stringify(afterDelBound)), [], "deleting bound @林悦 must NOT transfer binding to manually typed @林悦");

  // Case 2: manually typed "@林悦 " followed by bound "@林悦 你好" -> delete first manual copy
  const spans2 = [{ id: "u_lin", name: "林悦", start: 4, end: 7 }];
  const afterDelManual = M.reconcileSpans(spans2, v1, "@林悦 你好", 0, 4, 0);
  assert.deepEqual(JSON.parse(JSON.stringify(afterDelManual)), [{ id: "u_lin", name: "林悦", start: 0, end: 3 }], "deleting manual copy preserves bound second copy");

  // Case 3: backspace inside bound span drops binding
  const afterBs = M.reconcileSpans(spans1, "@林悦 你好", "@林 你好", 3, 3, 2);
  assert.deepEqual(JSON.parse(JSON.stringify(afterBs)), []);

  // Case 4: typing non-boundary character immediately after bound span drops binding
  const afterAttach = M.reconcileSpans(spans1, "@林悦", "@林悦啊", 3, 3, 4);
  assert.deepEqual(JSON.parse(JSON.stringify(afterAttach)), []);

  // Case 5: typing space after bound span preserves binding
  const afterSpace = M.reconcileSpans(spans1, "@林悦", "@林悦 ", 3, 3, 4);
  assert.deepEqual(JSON.parse(JSON.stringify(afterSpace)), spans1);
});

test("mention button/pills gating and serialization for @member and @all across reply and aiDraft", () => {
  const M = createMentionCtx();
  assert.equal(M.button({ id: "larkx:dm", ext: "larkx", kind: "dm" }), "");
  assert.equal(M.button({ id: "wechat:g1", ext: "wechat", kind: "group" }), "");
  assert.match(M.button({ id: "larkx:g1", ext: "larkx", kind: "group" }, "reply"), /data-inline-mention="reply"/);
  assert.match(M.button({ id: "larkx:g1", ext: "larkx", kind: "group" }, "aiDraft"), /data-inline-mention="aiDraft"/);

  // Plain untagged text stays plain (manual @ is never auto-converted)
  assert.equal(M.serialize("larkx:g1", "reply", "  @林悦 你好  "), "@林悦 你好");
});

test("CSS keeps 4-column override scoped to urgent and restricts 44px touch sizes to coarse/mobile media", () => {
  const css = source("inbox-message.css");
  assert.match(css, /\.lark-menu-actions:has\(\[data-lark-menu-action="urgent"\]\)\s*\{\s*grid-template-columns:\s*repeat\(4,\s*minmax\(0,\s*1fr\)\)/);
  assert.match(css, /\.lark-menu-actions\s+\[data-lark-menu-action="urgent"\]\s*\{\s*color:\s*var\(--attn\)/);
  assert.match(css, /\.lark-menu-actions\s+\[data-lark-menu-action="recall"\]\s*\{\s*color:\s*var\(--danger\)/);

  // Check our new CSS block (after "/* Feishu urgent recipient modal") has no 44px outside @media
  const start = css.indexOf("/* Feishu urgent recipient modal");
  const coarse = css.indexOf("@media (pointer: coarse)", start);
  assert.ok(start > 0 && coarse > start);
  const desktopSection = css.slice(start, coarse);
  assert.doesNotMatch(desktopSection, /\b44px\b/, "desktop urgent/mention styles must not use 44px touch sizing");
});
