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
    read_state_known: true,
    members: [
      { id: "u_sun", name: "孙凯", mentioned: true, unread: true, sms_phone: true },
      { id: "u_xu", name: "许宁", mentioned: true, unread: true, sms_phone: false },
      { id: "u_lin", name: "林悦", mentioned: true, unread: false, sms_phone: true },
      { id: "u_chen", name: "陈敏", mentioned: false, unread: true, sms_phone: true },
      { id: "u_zhao", name: "赵六", mentioned: false, unread: false, sms_phone: true },
    ],
    unread_ids: ["u_sun", "u_xu", "u_chen"],
    read_ids: ["u_lin", "u_zhao"],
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
  // P2-1: zero duplicated avatar hex palette or #fff in urgent/mention code; palette in CSS tokens >= 4.5:1
  assert.doesNotMatch(source("inbox-lark.js"), /#0f766e/, "inbox-lark.js must reuse R.avatarColor");
  assert.doesNotMatch(source("inbox-mention.js"), /#0f766e/, "inbox-mention.js must reuse duomuInboxLarkRender.avatarColor");
  assert.doesNotMatch(source("inbox-lark-render.js"), /#0f766e|#a66c38/, "inbox-lark-render.js must use CSS avatar tokens");
  assert.match(source("inbox-lark-render.js"), /var\(--lark-ava-0\)/, "inbox-lark-render.js must use --lark-ava-* design tokens");
  assert.doesNotMatch(desktopSection, /color:\s*#fff/i, "avatar text must use var(--lark-on-avatar)");
  const appCss = source("app.css");
  const relLum = (hex) => {
    const ch = [1, 3, 5].map((i) => parseInt(hex.slice(i, i + 2), 16) / 255)
      .map((c) => (c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4));
    return 0.2126 * ch[0] + 0.7152 * ch[1] + 0.0722 * ch[2];
  };
  for (let i = 0; i < 6; i++) {
    const m = appCss.match(new RegExp(`--lark-ava-${i}:\\s*(#[0-9a-fA-F]{6})`));
    assert.ok(m, `app.css must define --lark-ava-${i}`);
    const ratio = (1.0 + 0.05) / (relLum(m[1]) + 0.05);
    assert.ok(ratio >= 4.5, `--lark-ava-${i} (${m[1]}) contrast ${ratio.toFixed(2)}:1 must be >= 4.5:1`);
  }
});

test("P1-1/P1-2/P1-3: tri-state read/unread/unknown, unknown read state disables unread quick-select, and restrictions_unknown blocks SMS/phone", async () => {
  // Unknown read state (read_state_known=false, unread omitted) must NOT pre-select @ members and must disable unread quick-select
  const fUnk = createLarkFixture({
    message: { id: "m20", mine: true, can_urgent: true, text: "@孙凯 请看" },
    targets: {
      kind: "group", can_urgent: true, read_state_known: false, restrictions_unknown: true,
      members: [
        { id: "u_sun", name: "孙凯", mentioned: true, sms_phone: false, sms_phone_reason: "restriction_unknown" },
        { id: "u_chen", name: "陈敏", mentioned: false, sms_phone: false, sms_phone_reason: "restriction_unknown" },
      ],
    },
  });
  fUnk.root.dispatch("contextmenu", { target: fUnk.msgEl });
  fUnk.click(fUnk.btn({ larkMenuAction: "urgent" }));
  await nextTick();
  assert.equal(fUnk.children.get("[data-urgent-count]").textContent, "已选 0 人", "unknown read state must not auto-preselect");
  assert.match(fUnk.children.get("[data-urgent-quick]").innerHTML, /data-urgent-quick-unread disabled/);
  assert.match(fUnk.children.get("[data-urgent-list]").innerHTML, /其他成员/);
  assert.doesNotMatch(fUnk.children.get("[data-urgent-list]").innerHTML, /其他未读/);
  // Switching to SMS when restrictions_unknown=true shows restriction warning and disables submit
  fUnk.click(fUnk.btn({ urgentType: "sms" }));
  assert.match(fUnk.children.get("[data-urgent-warn]").innerHTML, /暂时无法核验短信\/电话加急限制/);
  assert.equal(fUnk.children.get("[data-lark-urgent-confirm]").disabled, true);
});

test("P1-7: partial urgent receipts distinguish confirmed, skipped and unconfirmed without ever backfilling 0 confirmed", async () => {
  const cases = [
    [{ status: "partial", type: "app", chatter_ids: ["u1"], unconfirmed_ids: ["u2"] }, "已加急 1 人（1 人未确认）"],
    [{ status: "partial", type: "app", chatter_ids: [], skipped_ids: ["u1", "u2"] }, "已加急 0 人（2 人未送达）"],
    [{ status: "partial", type: "app", chatter_ids: ["u1"], skipped_ids: ["u2"], unconfirmed_ids: ["u3"] }, "已加急 1 人（1 人未送达，1 人未确认）"],
  ];
  for (const [urgentRes, expectedToast] of cases) {
    const f = createLarkFixture({
      message: { id: "m30", mine: true, can_urgent: true, text: "通知" },
      targets: {
        kind: "group", can_urgent: true, read_state_known: true,
        members: [
          { id: "u1", name: "甲", mentioned: true, unread: true, sms_phone: true },
          { id: "u2", name: "乙", mentioned: true, unread: true, sms_phone: true },
        ],
      },
      urgentResponse: { urgent: urgentRes },
    });
    f.root.dispatch("contextmenu", { target: f.msgEl });
    f.click(f.btn({ larkMenuAction: "urgent" }));
    await nextTick();
    f.click(f.btn({}, ["data-lark-urgent-confirm"]));
    await nextTick();
    assert.equal(f.toasts[0][0], expectedToast);
  }
});

test("P1-8: urgent modal caps selection at 200 recipients and reports limit on 201st", async () => {
  const members = Array.from({ length: 205 }, (_, i) => ({
    id: String(1000 + i), name: `成员${i}`, mentioned: false, unread: true, sms_phone: true,
  }));
  const f = createLarkFixture({
    message: { id: "m40", mine: true, can_urgent: true, text: "全员" },
    targets: { kind: "group", can_urgent: true, read_state_known: true, members },
  });
  f.root.dispatch("contextmenu", { target: f.msgEl });
  f.click(f.btn({ larkMenuAction: "urgent" }));
  await nextTick();
  // Quick-select unread caps at 200 and surfaces explicit message
  f.click(f.btn({}, ["data-urgent-quick-unread"]));
  assert.equal(f.children.get("[data-urgent-count]").textContent, "已选 200 / 200 人");
  assert.match(f.children.get("[data-lark-urgent-error]").textContent, /200/);
  // Checking 201st member is blocked
  const cb201 = { hasAttribute: (a) => a === "data-urgent-uid", dataset: { urgentUid: "1204" }, checked: true };
  f.dialog.dispatch("change", { target: cb201 });
  assert.equal(cb201.checked, false);
  assert.match(f.children.get("[data-lark-urgent-error]").textContent, /200/);
});

test("P1-5: mention serialize reversibly encodes special characters in display names", async () => {
  const names = [
    ["123", "A < B", '<at user_id="123">A &lt; B</at>'],
    ["124", "A > B", '<at user_id="124">A &gt; B</at>'],
    ["125", "R&D", '<at user_id="125">R&amp;D</at>'],
    ["126", "@Ops", '<at user_id="126">&#64;Ops</at>'],
  ];
  for (const [id, name, expected] of names) {
    const rootHandlers = new Map();
    const root = { addEventListener: (ev, fn) => rootHandlers.set(ev, fn) };
    let pickerClick;
    const pickerEl = {
      isConnected: true, innerHTML: "", style: {},
      setAttribute() {},
      matches: () => true,
      showPopover() {},
      hidePopover() {},
      querySelector: () => null,
      addEventListener(ev, fn) { if (ev === "click") pickerClick = fn; },
    };
    const ctx = {
      window: {
        duomuIcons: { svg: () => "" },
        duomuMarkdown: { esc: (s) => String(s ?? "") },
        addEventListener() {},
        innerWidth: 1280, innerHeight: 800,
      },
      globalThis: null,
      document: { body: { append() {} }, createElement: () => pickerEl },
      DuomuI18n: { t: (_k, _v, zh) => zh, onChange: () => {} },
      Event: class { constructor(type) { this.type = type; } },
    };
    ctx.globalThis = ctx;
    vm.runInNewContext(source("inbox-mention.js"), ctx);
    const mod = ctx.duomuInboxMention;
    const ta = {
      isConnected: true, disabled: false, value: "@", selectionStart: 1, selectionEnd: 1,
      matches: (s) => s.includes("data-conv-input"),
      hasAttribute: () => false,
      closest: () => ({ getBoundingClientRect: () => ({ left: 0, top: 300, bottom: 340 }), querySelector: () => null, isConnected: true }),
      setSelectionRange(a, b) { this.selectionStart = a; this.selectionEnd = b; },
      focus() {},
      dispatchEvent() {},
    };
    mod.attach(root, {
      detail: () => ({ conv: { id: "larkx:g_spec", ext: "larkx", kind: "group" } }),
      action: async () => ({ members: [{ id, name }], can_at_all: false }),
    });
    rootHandlers.get("input")({ target: ta });
    await nextTick();
    pickerClick({ target: { closest: () => ({ dataset: { pickMention: id } }) } });
    assert.equal(mod.serialize("larkx:g_spec", "reply", ta.value), expected);
  }
});

test("pillsHTML and remove-mention validate span text match and never truncate mismatched body", async () => {
  const rootHandlers = new Map();
  let pickerClick = null;
  const root = { addEventListener: (ev, fn) => rootHandlers.set(ev, fn) };
  const pickerEl = {
    isConnected: true, className: "", innerHTML: "", style: {},
    setAttribute() {},
    addEventListener(ev, fn) { if (ev === "click") pickerClick = fn; },
    matches: () => false,
    showPopover() {}, hidePopover() {},
    querySelector: () => null,
    getBoundingClientRect: () => ({ width: 220, height: 180 }),
  };
  const pillHost = { hidden: true, innerHTML: "" };
  const ctx = {
    window: {
      duomuIcons: { svg: (n) => `<i data-ico="${n}"></i>` },
      duomuMarkdown: { esc: (s) => String(s ?? "") },
      addEventListener() {},
      innerWidth: 1280, innerHeight: 800,
    },
    globalThis: null,
    document: { body: { append() {} }, createElement: () => pickerEl },
    DuomuI18n: { t: (_k, _v, zh) => zh, onChange: () => {} },
    Event: class { constructor(type) { this.type = type; } },
  };
  ctx.globalThis = ctx;
  vm.runInNewContext(source("inbox-mention.js"), ctx);
  const mod = ctx.duomuInboxMention;
  const conv = { id: "larkx:g_stale", ext: "larkx", kind: "group" };
  const cbox = {
    getBoundingClientRect: () => ({ left: 0, top: 300, bottom: 340 }),
    querySelector: (sel) => {
      if (sel.includes("data-mention-pills")) return pillHost;
      if (sel.includes("data-conv-input")) return ta;
      return null;
    },
    isConnected: true,
  };
  const ta = {
    isConnected: true, disabled: false, value: "@", selectionStart: 1, selectionEnd: 1,
    matches: (s) => s.includes("data-conv-input"),
    hasAttribute: () => false,
    closest: () => cbox,
    setSelectionRange(a, b) { this.selectionStart = a; this.selectionEnd = b; },
    focus() {},
    dispatchEvent() {},
  };
  mod.attach(root, {
    detail: () => ({ conv }),
    action: async () => ({ members: [{ id: "u_sun", name: "孙凯" }], can_at_all: true }),
  });

  // Insert @所有人
  rootHandlers.get("input")({ target: ta });
  await nextTick();
  pickerClick({ target: { closest: () => ({ dataset: { pickMention: "all" } }) } });
  assert.equal(ta.value, "@所有人 ");
  assert.match(mod.pillsHTML(conv, "reply", ta.value), /class="conv-mention-pill"/);

  // Simulate composer text replaced externally without clear -> clicking stale remove must NOT delete body
  ta.value = "新的重要草稿正文";
  const remBtn = {
    dataset: { removeMention: "reply", mentionIdx: "0" },
    closest: (sel) => (sel === "[data-remove-mention]" ? remBtn : sel === ".conv-cbox" ? cbox : null),
  };
  rootHandlers.get("click")({
    preventDefault() {},
    target: { closest: (sel) => (sel === "[data-remove-mention]" ? remBtn : null) },
  });
  assert.equal(ta.value, "新的重要草稿正文", "clicking stale remove button must never truncate body");
  assert.equal(pillHost.hidden, true);
  assert.equal(pillHost.innerHTML, "");

  // Re-insert @孙凯, then verify pillsHTML with mismatched text prunes the stale span
  ta.value = "@";
  ta.selectionStart = ta.selectionEnd = 1;
  rootHandlers.get("input")({ target: ta });
  await nextTick();
  pickerClick({ target: { closest: () => ({ dataset: { pickMention: "u_sun" } }) } });
  assert.equal(ta.value, "@孙凯 ");
  const staleHtml = mod.pillsHTML(conv, "reply", "完全不同的正文");
  assert.doesNotMatch(staleHtml, /class="conv-mention-pill"/);
  assert.match(staleHtml, /hidden/);

  // snapshot & restore preserve bindings independently across topic switches
  ta.value = "@";
  ta.selectionStart = ta.selectionEnd = 1;
  rootHandlers.get("input")({ target: ta });
  await nextTick();
  pickerClick({ target: { closest: () => ({ dataset: { pickMention: "u_sun" } }) } });
  assert.equal(ta.value, "@孙凯 ");
  const mainSnap = mod.snapshot(conv.id);
  assert.ok(mainSnap?.reply?.spans?.length === 1);

  // Switch to empty topic: clear live state so no ghost pills leak
  mod.clear(conv.id);
  assert.equal(mod.serialize(conv.id, "reply", "@孙凯 "), "@孙凯");
  assert.doesNotMatch(mod.pillsHTML(conv, "reply", ""), /class="conv-mention-pill"/);

  // Bind different mention in topic, then restore main snapshot
  ta.value = "@";
  ta.selectionStart = ta.selectionEnd = 1;
  rootHandlers.get("input")({ target: ta });
  await nextTick();
  pickerClick({ target: { closest: () => ({ dataset: { pickMention: "all" } }) } });
  const topicSnap = mod.snapshot(conv.id);
  assert.match(mod.serialize(conv.id, "reply", "@所有人 "), /<at user_id="all">所有人<\/at>/);

  mod.restore(conv.id, mainSnap);
  assert.match(mod.serialize(conv.id, "reply", "@孙凯 "), /<at user_id="u_sun">孙凯<\/at>/);
  assert.match(mod.pillsHTML(conv, "reply", "@孙凯 "), /class="conv-mention-pill"/);

  mod.restore(conv.id, topicSnap);
  assert.match(mod.serialize(conv.id, "reply", "@所有人 "), /<at user_id="all">所有人<\/at>/);
});
