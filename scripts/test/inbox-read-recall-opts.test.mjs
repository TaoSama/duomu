import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const load = (name) => readFileSync(new URL(`../../web/${name}`, import.meta.url), "utf8");

function createInboxContext() {
  const window = {
    collieIcons: { svg: (name) => `<svg data-ico="${name}"></svg>` },
    addEventListener() {},
  };
  const ctx = vm.createContext({
    window,
    document: { addEventListener() {}, createElement: () => ({ addEventListener() {} }), body: { append() {} } },
    URL,
  });
  for (const file of [
    "lark-doc-icons.js",
    "markdown.js",
    "rich-content.js",
    "inbox-emoji.js",
    "inbox-message.js",
    "inbox-group-receipts.js",
    "inbox-lark-render.js",
    "ext-conv.js",
  ]) {
    vm.runInContext(load(file), ctx);
  }
  const esc = (s) => String(s ?? "").replace(/[&<>"]/g, (ch) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" }[ch]));
  window.collieInboxLarkRender.init(esc);
  ctx.collieInboxMessage = window.collieInboxMessage;
  ctx.collieInboxLark = window.collieInboxLarkRender;
  window.collieWorkbenchMessages = { alert: () => false };
  const conv = window.collieExtConv.create({
    esc,
    hhmm: () => "14:15",
    fullTime: () => "2026-12-15 14:15",
    md: (s) => esc(s),
    workerHref: () => "",
    ico: (name) => `<svg data-ico="${name}"></svg>`,
    logo: () => "",
    extLabel: () => "飞书",
    kindLabel: (c) => (c.kind === "dm" ? "私聊" : "群聊"),
    outLine: () => "",
    dayLabel: () => "今天",
    avatar: () => "",
    workbenchAvatar: () => "",
    SQUARE: new Set(),
  });
  return { window, conv };
}

test("renders cached recalled text, image, file without redundant icons and keeps default-off layout unchanged", () => {
  const { window, conv } = createInboxContext();
  const { render } = window.collieInboxMessage;

  // Unit check for inbox-message.js cached recalled renderer when showRecalled=true.
  const textHtml = render({
    kind: "recalled",
    tone: "cached",
    subtitle: "text",
    nodes: [{ kind: "text", text: "看 https://example.com <script>" }],
  }, { showRecalled: true });
  assert.match(textHtml, /class="im-recalled"/);
  assert.match(textHtml, /https:\/\/example\.com &lt;script&gt;/);
  assert.doesNotMatch(textHtml, /<a /);
  assert.match(textHtml, /<span class="im-recalled-tag">（已撤回）<\/span>/);

  const imgHtml = render({
    kind: "recalled",
    tone: "cached",
    subtitle: "image",
    nodes: [{ kind: "text", text: "[图片]" }],
  }, { showRecalled: true });
  assert.match(imgHtml, /<span class="im-recalled-orig">\[图片\]<\/span><span class="im-recalled-tag">（已撤回）<\/span>/);
  assert.doesNotMatch(imgHtml, /im-recalled-ico|data-ico=/);

  const fileHtml = render({
    kind: "recalled",
    tone: "cached",
    subtitle: "file",
    nodes: [{ kind: "text", text: "[文件] spec.pdf · 2.4 MB" }],
  }, { showRecalled: true });
  assert.match(fileHtml, /<span class="im-recalled-orig">\[文件\] spec\.pdf · 2\.4 MB<\/span><span class="im-recalled-tag">（已撤回）<\/span>/);
  assert.doesNotMatch(fileHtml, /im-recalled-ico|data-ico=/);

  // Even if a stale cached recalled object reaches render() when showRecalled=false, it MUST output plain placeholder.
  const staleCachedOff = render({
    kind: "recalled",
    tone: "cached",
    subtitle: "text",
    nodes: [{ kind: "text", text: "绝密旧页原文" }],
  }, { showRecalled: false });
  assert.doesNotMatch(staleCachedOff, /绝密旧页原文|im-recalled/);
  assert.match(staleCachedOff, /class="im-content im-post".*class="im-body".*撤回了一条消息/s);

  // Default OFF plain recalled view keeps main's .im-content.im-post > .im-body structure.
  const plainView = { kind: "recalled", nodes: [{ kind: "text", text: "撤回了一条消息" }] };
  const plainOffHtml = render(plainView, { showRecalled: false });
  assert.match(plainOffHtml, /class="im-content im-post".*class="im-body".*撤回了一条消息/s);
  assert.doesNotMatch(plainOffHtml, /im-recalled/);

  // Conversation bubble behavior when show_recalled is OFF vs ON (including Workbench ref layout and stale cached rows).
  const plainRecalled = {
    id: "m1", at: "2026-12-15T06:15:00Z", sender: "u1", sender_name: "林青",
    text: "撤回了一条消息",
    view: plainView,
  };
  const plainOwnRef = {
    id: "out:r1", ref: "r1", human: true, mine: true, at: "2026-12-15T06:15:30Z", sender: "me", sender_name: "你",
    text: "撤回了一条消息",
    view: plainView,
  };
  const cachedOwnOutbox = {
    id: "m2", ref: "out:1", human: true, mine: true, at: "2026-12-15T06:16:00Z", sender: "me", sender_name: "你",
    text: "刚发错会话了（已撤回）",
    view: { kind: "recalled", tone: "cached", subtitle: "text", nodes: [{ kind: "text", text: "刚发错会话了" }] },
  };

  // Default OFF in Workbench: plain recalled keeps .im-post, own ref keeps meta inside bubble, and stale cached row hides original text.
  const wbOff = conv.convHTML({
    conv: { id: "larkx:1", ext: "larkx", chat: "1", kind: "dm", name: "林青", show_recalled: false },
    msgs: [plainRecalled, plainOwnRef, cachedOwnOutbox],
    lark: { topic_mode: false, emoji: [] },
  }, "/ai", { workbench: true });
  assert.doesNotMatch(wbOff, /conv-bubble[^"]*recalled/);
  assert.doesNotMatch(wbOff, /im-recalled/);
  assert.doesNotMatch(wbOff, /刚发错会话了/);
  assert.match(wbOff, /data-msg-id="out:r1".*<div class="msg conv-bubble "[^>]*><div class="meta">.*撤回了一条消息<\/div>/s);
  assert.doesNotMatch(wbOff, /data-lark-message/);

  // Enabled ON: Scheme B recalled styles apply to both plain fallback and cached own outbox.
  const htmlOn = conv.convHTML({
    conv: { id: "larkx:1", ext: "larkx", chat: "1", kind: "dm", name: "林青", show_recalled: true },
    msgs: [plainRecalled, cachedOwnOutbox],
    lark: { topic_mode: false, emoji: [] },
  }, "/ai");
  assert.match(htmlOn, /conv-bubble recalled recalled-plain/);
  assert.match(htmlOn, /conv-bubble recalled im-rich.*刚发错会话了.*<span class="im-recalled-tag">（已撤回）<\/span>/s);
  assert.doesNotMatch(htmlOn, /data-lark-message/);
});

test("demo bundle exposes read_back default true and show_recalled right after it, synced with docs/demo", () => {
  const srcDemo = readFileSync(new URL("../../scripts/demo/demo.js", import.meta.url), "utf8");
  const builtDemo = readFileSync(new URL("../../docs/demo/demo.js", import.meta.url), "utf8");
  assert.equal(srcDemo, builtDemo, "docs/demo/demo.js should match scripts/demo/demo.js");
  assert.doesNotMatch(srcDemo, /hide_read_receipt/);
  assert.match(srcDemo, /read_back:\s*\{[^}]*default:\s*true[^}]*"x-read-back":\s*true/);
  assert.match(srcDemo, /show_recalled:\s*\{[^}]*default:\s*false[^}]*"x-collie-only":\s*true[^}]*"x-after":\s*"read_back"/);
  assert.match(srcDemo, /_demo_recalled_orig/);
});

test("ext.js defaults read_back checked, respects saved false, and places show_recalled right after read_back", () => {
  const window = {
    collieIcons: {
      svg: (name) => `<svg data-ico="${name}"></svg>`,
      title: (ico, label) => `${ico}:${label}`,
    },
    collieMachines: {
      choices: () => [],
      options: () => "",
    },
    addEventListener() {},
  };
  const ctx = vm.createContext({
    window,
    document: { addEventListener() {}, createElement: () => ({ addEventListener() {} }), body: { append() {} } },
    URL,
  });
  vm.runInContext(load("ext.js"), ctx);
  const esc = (s) => String(s ?? "").replace(/[&<>"]/g, (ch) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" }[ch]));
  window.collieExt.init({
    esc, hhmm: () => "", calendarDate: () => "", fullTime: () => "", md: esc, workerHref: () => "",
  });
  const render = (config) => {
    const extView = {
      manifest: {
        id: "larkx", name: "飞书", version: "0.4.80",
        configuration: {
          type: "object",
          properties: {
            doc_read_back: { type: "boolean", title: "文档已读", default: true },
            group_topics: { type: "boolean", title: "群话题", default: true },
            main_pending_chat: { type: "boolean", title: "私聊未读", default: false },
            read_back: { type: "boolean", title: "在 Duomu 里读过的同步为飞书已读", default: true },
            show_recalled: { type: "boolean", title: "显示已撤回的消息", default: false, "x-after": "read_back" },
          },
        },
      },
      setting: { id: "larkx", enabled: true, config },
      proc: { state: "running" },
      status: { state: "ok", account: "测试" },
    };
    return window.collieExt.extPage(extView, { extensions: [extView], machines: [] }, null, null, {});
  };

  const defaultHtml = render({});
  const keys = [...defaultHtml.matchAll(/data-ext-config="([^"]+)"/g)].map((m) => m[1]);
  const readIdx = keys.indexOf("read_back");
  assert.ok(readIdx >= 0, "read_back switch missing");
  assert.equal(keys[readIdx + 1], "show_recalled", `expected show_recalled immediately after read_back, got order: ${keys.join(", ")}`);
  assert.match(defaultHtml, /data-ext-config="read_back"\s+checked/);
  assert.doesNotMatch(defaultHtml, /data-ext-config="show_recalled"\s+checked/);

  const savedFalseHtml = render({ read_back: false });
  assert.doesNotMatch(savedFalseHtml, /data-ext-config="read_back"\s+checked/);
});

test("app-inbox-history scrubs cached recalled messages from paged older history and cancels prefetch when show_recalled turns off", async () => {
  const window = {
    addEventListener() {},
  };
  let prefetchCancelled = 0;
  const cachedOlderMsg = {
    id: "m_old_rec",
    at: "2026-12-15T05:00:00Z",
    text: "旧页里的撤回原文（已撤回）",
    view: { kind: "recalled", tone: "cached", subtitle: "text", nodes: [{ kind: "text", text: "旧页里的撤回原文" }] },
  };
  const shared = {
    inboxCur: "larkx:oc_1",
    inboxDetail: {
      conv: { id: "larkx:oc_1", ext: "larkx", show_recalled: true },
      msgs: [cachedOlderMsg],
    },
    inboxPreview: null,
    inboxDetails: new Map([["larkx:oc_1", { detail: { conv: { id: "larkx:oc_1", ext: "larkx", show_recalled: true }, msgs: [cachedOlderMsg] } }]]),
    inboxOlder: { next: "cursor-1", paged: true, loading: false, pages: [cachedOlderMsg] },
    inboxOlderPrefetch: { cancel() { prefetchCancelled++; }, get() { return null; }, prime() {} },
    inboxLark: { refreshTopic: async () => {}, reset() {} },
    inboxOpen: () => false,
    autoData: { inbox: { convs: [] } },
    api: async () => ({
      conv: { id: "larkx:oc_1", ext: "larkx", show_recalled: false },
      msgs: [{ id: "m_new", at: "2026-12-15T06:00:00Z", text: "最新消息" }],
      history: { next: "cursor-1" },
    }),
    toast() {},
    drawAuto() {},
    INBOX_DETAIL_TTL_MS: 60000,
    INBOX_DETAIL_CACHE_SIZE: 8,
    closeInboxConv() {},
    inboxUnread: null,
    inboxNeedBottom: false,
  };
  let mod;
  const ctx = vm.createContext({
    window,
    globalThis: window,
    document: { addEventListener() {}, querySelector: () => null },
    URL,
    AbortSignal,
    collieApp: {
      register(gen) {
        const it = gen(shared);
        mod = it.next().value;
        it.next();
      },
    },
    collieInboxHistory: {
      merge(a, b) {
        const seen = new Map();
        for (const m of [...(a || []), ...(b || [])]) seen.set(m.id, m);
        return [...seen.values()];
      },
      applyReceipts(msgs) { return msgs; },
      unreadMention() { return {}; },
    },
  });
  vm.runInContext(load("app-inbox-history.js"), ctx);

  // 1. Poll returns show_recalled=false: paged older history must scrub cached original text and cancel prefetch.
  await mod.loadConv();
  assert.ok(prefetchCancelled >= 1, "expected prefetch cancellation when show_recalled changed");
  const oldRow = shared.inboxDetail.msgs.find((m) => m.id === "m_old_rec");
  assert.ok(oldRow, "older recalled row should remain in place");
  assert.equal(oldRow.text, "撤回了一条消息");
  assert.equal(oldRow.view.tone, undefined);
  assert.doesNotMatch(JSON.stringify(shared.inboxDetail.msgs), /旧页里的撤回原文/);

  // 2. clearInboxDetails("larkx") also scrubs paged older history and cancels prefetch.
  shared.inboxOlder.pages = [cachedOlderMsg];
  const beforeCancel = prefetchCancelled;
  mod.clearInboxDetails("larkx");
  assert.equal(prefetchCancelled, beforeCancel + 1);
  assert.doesNotMatch(JSON.stringify(shared.inboxOlder.pages), /旧页里的撤回原文/);

  // 3. Unpaged fallback when history_unavailable=true and show_recalled=false scrubs merged previous detail.
  shared.inboxOlder = null;
  shared.inboxDetail = {
    conv: { id: "larkx:oc_1", ext: "larkx", show_recalled: true },
    msgs: [cachedOlderMsg],
    history_loaded: true,
  };
  shared.api = async () => ({
    conv: { id: "larkx:oc_1", ext: "larkx", show_recalled: false },
    msgs: [{ id: "m_new2", at: "2026-12-15T06:05:00Z", text: "离线期消息" }],
    history_unavailable: true,
  });
  await mod.loadConv();
  assert.doesNotMatch(JSON.stringify(shared.inboxDetail.msgs), /旧页里的撤回原文/);
  const fallbackRow = shared.inboxDetail.msgs.find((m) => m.id === "m_old_rec");
  assert.ok(fallbackRow, "recalled row remains in fallback detail");
  assert.equal(fallbackRow.text, "撤回了一条消息");
  assert.equal(fallbackRow.view.tone, undefined);
});

test("collieInboxHistory.merge keeps recalled state over stale non-recalled snapshot on paging", () => {
  const win = {};
  const ctx = vm.createContext({ window: win, globalThis: win, document: {} });
  vm.runInContext(load("inbox-history.js"), ctx);
  const { merge } = win.collieInboxHistory;

  const recalledOlder = [
    {
      id: "m_10",
      at: "2026-12-15T05:00:00Z",
      text: "撤回了一条消息",
      view: { kind: "recalled", nodes: [{ kind: "text", text: "撤回了一条消息" }] },
    },
    {
      id: "m_11",
      at: "2026-12-15T05:01:00Z",
      text: "撤回了一条消息",
      view: { kind: "recalled", nodes: [{ kind: "text", text: "撤回了一条消息" }] },
    },
  ];
  const staleRecent = [
    {
      id: "m_10",
      at: "2026-12-15T05:00:00Z",
      text: "旧快照里的原正文",
      view: { kind: "post", nodes: [{ kind: "text", text: "旧快照里的原正文" }] },
    },
    {
      id: "out:r_11",
      ref: "r_11",
      source_id: "m_11",
      at: "2026-12-15T05:01:00Z",
      text: "旧出箱里的原正文",
    },
  ];

  const merged = merge(recalledOlder, staleRecent);
  assert.equal(merged.length, 2);
  assert.doesNotMatch(JSON.stringify(merged), /旧快照里的原正文|旧出箱里的原正文/);
  for (const row of merged) {
    assert.equal(row.view?.kind, "recalled");
    assert.equal(row.text, "撤回了一条消息");
  }

  // Reverse direction: stale non-recalled outbox row in older, newly recalled native row in recent.
  const mergedRev = merge(
    [{ id: "out:r_12", ref: "r_12", source_id: "m_12", at: "2026-12-15T05:02:00Z", text: "旧出箱未撤回" }],
    [{ id: "m_12", at: "2026-12-15T05:02:00Z", text: "撤回了一条消息", view: { kind: "recalled", nodes: [{ kind: "text", text: "撤回了一条消息" }] } }],
  );
  assert.equal(mergedRev.length, 1);
  assert.equal(mergedRev[0].view?.kind, "recalled");
  assert.doesNotMatch(JSON.stringify(mergedRev), /旧出箱未撤回/);
});

test("refreshOlderPreviews applies recalled updates and scrubs cached text when show_recalled is off", async () => {
  const win = {};
  const histCtx = vm.createContext({ window: win, globalThis: win, document: {} });
  vm.runInContext(load("inbox-history.js"), histCtx);

  let apiCall = 0;
  let drawCount = 0;
  const shared = {
    inboxCur: "larkx:oc_preview",
    inboxOlder: { next: "cursor-1", loading: false, paged: false, pages: [], error: "" },
    inboxDetail: {
      conv: { id: "larkx:oc_preview", ext: "larkx", show_recalled: false },
      msgs: [{ id: "m_newest", at: "2026-12-15T06:00:00Z", text: "最新" }],
    },
    inboxDetails: new Map(),
    inboxOlderPrefetch: { cancel() {}, get() { return null; }, prime() {} },
    inboxLark: { refreshTopic: async () => {}, reset() {} },
    inboxOpen: () => true,
    autoData: { inbox: { convs: [] } },
    sleep: () => Promise.resolve(),
    api: async () => {
      apiCall += 1;
      if (apiCall === 1) {
        return {
          history: { next: "cursor-2", preview_pending: true },
          msgs: [{
            id: "m_older_1",
            at: "2026-12-15T05:00:00Z",
            text: "即将被撤回的旧页正文",
            view: { kind: "post", nodes: [{ kind: "text", text: "即将被撤回的旧页正文" }] },
          }],
        };
      }
      return {
        history: { next: "cursor-2", preview_pending: false },
        msgs: [{
          id: "m_older_1",
          at: "2026-12-15T05:00:00Z",
          text: "即将被撤回的旧页正文（已撤回）",
          view: { kind: "recalled", tone: "cached", nodes: [{ kind: "text", text: "即将被撤回的旧页正文" }] },
        }],
      };
    },
    toast() {},
    drawAuto() { drawCount += 1; },
    INBOX_DETAIL_TTL_MS: 60000,
    INBOX_DETAIL_CACHE_SIZE: 8,
    closeInboxConv() {},
    inboxUnread: null,
    inboxNeedBottom: false,
  };
  let mod;
  const ctx = vm.createContext({
    window: win,
    globalThis: win,
    document: { addEventListener() {}, querySelector: () => null },
    URL,
    AbortSignal,
    collieApp: {
      register(gen) {
        const it = gen(shared);
        mod = it.next().value;
        it.next();
      },
    },
    collieInboxHistory: win.collieInboxHistory,
  });
  vm.runInContext(load("app-inbox-history.js"), ctx);

  await mod.loadInboxOlder();
  // Allow the background refreshOlderPreviews loop (sleep resolved immediately) to settle.
  for (let i = 0; i < 6; i += 1) await Promise.resolve();

  assert.ok(apiCall >= 2, "expected refreshOlderPreviews to poll");
  const row = shared.inboxDetail.msgs.find((m) => m.id === "m_older_1");
  assert.ok(row, "older row should remain in detail");
  assert.equal(row.view?.kind, "recalled");
  assert.equal(row.view?.tone, undefined);
  assert.equal(row.text, "撤回了一条消息");
  assert.doesNotMatch(JSON.stringify(shared.inboxDetail.msgs), /即将被撤回的旧页正文/);
  assert.ok(drawCount >= 1);

  // Bidirectional check: when show_recalled is ON, newer cached recalled response replaces older plain placeholder.
  let apiCall2 = 0;
  shared.inboxDetail = {
    conv: { id: "larkx:oc_preview", ext: "larkx", show_recalled: true },
    msgs: [{ id: "m_newest", at: "2026-12-15T06:00:00Z", text: "最新" }],
  };
  shared.inboxOlder = { next: "cursor-3", loading: false, paged: false, pages: [], error: "" };
  shared.api = async () => {
    apiCall2 += 1;
    if (apiCall2 === 1) {
      return {
        history: { next: "cursor-4", preview_pending: true },
        msgs: [{
          id: "m_older_2",
          at: "2026-12-15T05:05:00Z",
          text: "撤回了一条消息",
          view: { kind: "recalled", nodes: [{ kind: "text", text: "撤回了一条消息" }] },
        }],
      };
    }
    return {
      history: { next: "cursor-4", preview_pending: false },
      msgs: [{
        id: "m_older_2",
        at: "2026-12-15T05:05:00Z",
        text: "开启开关后补出的缓存原文（已撤回）",
        view: { kind: "recalled", tone: "cached", nodes: [{ kind: "text", text: "开启开关后补出的缓存原文" }] },
      }],
    };
  };
  await mod.loadInboxOlder();
  for (let i = 0; i < 6; i += 1) await Promise.resolve();
  const upgraded = shared.inboxDetail.msgs.find((m) => m.id === "m_older_2");
  assert.ok(upgraded, "older recalled row should remain");
  assert.equal(upgraded.view?.tone, "cached");
  assert.match(upgraded.text, /开启开关后补出的缓存原文/);
});
