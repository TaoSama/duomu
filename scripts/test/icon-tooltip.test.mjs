import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";
import { readAppSource } from "./app-source.cjs";
import { findDesktopTouchSizes } from "../check-design-system.mjs";

const readWeb = (name) => readFileSync(new URL(`../../web/${name}`, import.meta.url), "utf8");

function loadTooltipModule() {
  const window = { addEventListener() {} };
  vm.runInNewContext(readWeb("app-icon-tooltip.js"), { window });
  return window.duomuIconTooltip;
}

test("icon tooltip positions above by default and clamps to viewport edges", () => {
  const { computePosition } = loadTooltipModule();
  const vp = { width: 960, height: 800 };

  // Centered above in normal space.
  const mid = computePosition({ left: 400, top: 300, right: 432, bottom: 332, width: 32, height: 32 }, { width: 80, height: 28 }, vp);
  assert.deepEqual({ ...mid }, { left: 376, top: 264, placement: "top" });

  // Left-edge dock button clamps to 8px margin.
  const leftEdge = computePosition({ left: 8, top: 720, right: 40, bottom: 752, width: 32, height: 32 }, { width: 96, height: 28 }, vp);
  assert.deepEqual({ ...leftEdge }, { left: 8, top: 684, placement: "top" });

  // Right-edge button clamps to vw - tipW - 8.
  const rightEdge = computePosition({ left: 924, top: 400, right: 956, bottom: 432, width: 32, height: 32 }, { width: 120, height: 28 }, vp);
  assert.deepEqual({ ...rightEdge }, { left: 832, top: 364, placement: "top" });

  // Top-edge button flips below.
  const topEdge = computePosition({ left: 300, top: 10, right: 332, bottom: 42, width: 32, height: 32 }, { width: 80, height: 28 }, vp);
  assert.deepEqual({ ...topEdge }, { left: 276, top: 50, placement: "bottom" });
});

test("tipText resolves data-tip or aria-label and suppresses disabled, busy, or done buttons", () => {
  const { tipText } = loadTooltipModule();
  assert.equal(tipText({ dataset: { tip: "复制" }, getAttribute: () => "Copy" }), "复制");
  assert.equal(tipText({ dataset: { tip: "" }, getAttribute: (k) => (k === "aria-label" ? "生成分享图" : null) }), "生成分享图");
  assert.equal(tipText({ disabled: true, dataset: { tip: "复制" } }), "");
  assert.equal(tipText({ dataset: { tip: "向左滚动筛选" }, getAttribute: (k) => (k === "aria-disabled" ? "true" : null) }), "");
  assert.equal(tipText({ dataset: { tip: "生成分享图" }, getAttribute: (k) => (k === "aria-busy" ? "true" : null) }), "");
  assert.equal(tipText({ dataset: { tip: "引用到主会话" }, classList: { contains: (c) => c === "done" } }), "");
  // data-tip-icon-only suppresses tooltip while a text span is visible, and activates when text is hidden.
  const wideBtn = {
    dataset: { tip: "复制" },
    hasAttribute: (k) => k === "data-tip-icon-only",
    querySelectorAll: () => [{ textContent: "复制", getClientRects: () => [{ width: 24, height: 16 }] }],
  };
  const narrowBtn = {
    dataset: { tip: "复制" },
    hasAttribute: (k) => k === "data-tip-icon-only",
    querySelectorAll: () => [{ textContent: "复制", getClientRects: () => [] }],
  };
  assert.equal(tipText(wideBtn), "");
  assert.equal(tipText(narrowBtn), "复制");
});

test("Escape suppresses re-opening on internal child-to-button pointerover until pointer leaves", () => {
  const docListeners = new Map();
  const winListeners = new Map();
  const tipNode = {
    id: "icon-hover-tip",
    className: "",
    hidden: true,
    isConnected: true,
    style: {},
    dataset: {},
    attrs: new Map(),
    strong: { textContent: "" },
    setAttribute(k, v) { this.attrs.set(k, v); },
    removeAttribute(k) { this.attrs.delete(k); },
    append(child) { this.strong = child; },
    querySelector() { return this.strong; },
    getBoundingClientRect: () => ({ left: 0, top: 0, width: 64, height: 28 }),
  };
  const svg = { closest: (sel) => (sel === "[data-tip]" ? button : null) };
  const button = {
    dataset: { tip: "拆方案" },
    isConnected: true,
    disabled: false,
    classList: { contains: () => false },
    getAttribute: (k) => (k === "aria-label" ? "拆方案" : null),
    hasAttribute: () => false,
    closest: (sel) => (sel === "[data-tip]" ? button : null),
    contains: (node) => node === button || node === svg,
    getBoundingClientRect: () => ({ left: 20, top: 200, right: 52, bottom: 232, width: 32, height: 32 }),
  };
  const outside = { closest: () => null };
  const document = {
    body: { append() {} },
    documentElement: { clientWidth: 1440, clientHeight: 900 },
    getElementById: () => null,
    createElement: (tag) => (tag === "div" ? tipNode : { textContent: "" }),
    addEventListener(type, fn) { (docListeners.get(type) || docListeners.set(type, []).get(type)).push(fn); },
  };
  const window = {
    innerWidth: 1440,
    innerHeight: 900,
    addEventListener(type, fn) { (winListeners.get(type) || winListeners.set(type, []).get(type)).push(fn); },
  };
  const emit = (type, ev) => {
    for (const fn of docListeners.get(type) || []) fn(ev);
  };
  vm.runInNewContext(readWeb("app-icon-tooltip.js"), { window, document, matchMedia: () => ({ matches: false }) });

  // Hover center svg -> opens.
  emit("pointerover", { pointerType: "mouse", target: svg, relatedTarget: outside });
  assert.equal(tipNode.hidden, false);
  assert.equal(tipNode.strong.textContent, "拆方案");

  // Press Escape -> hides.
  emit("keydown", { key: "Escape" });
  assert.equal(tipNode.hidden, true);

  // Move from svg to button padding (still inside same button) -> MUST stay hidden.
  emit("pointerout", { pointerType: "mouse", target: svg, relatedTarget: button });
  emit("pointerover", { pointerType: "mouse", target: button, relatedTarget: svg });
  assert.equal(tipNode.hidden, true);

  // Leave button completely, then re-enter -> re-opens.
  emit("pointerout", { pointerType: "mouse", target: button, relatedTarget: outside });
  emit("pointerover", { pointerType: "mouse", target: button, relatedTarget: outside });
  assert.equal(tipNode.hidden, false);
  assert.equal(tipNode.strong.textContent, "拆方案");
});

test("clicking a button rebuilt on re-render suppresses re-opening while pointer stays stationary", () => {
  const docListeners = new Map();
  const winListeners = new Map();
  const tipNode = {
    id: "icon-hover-tip",
    className: "",
    hidden: true,
    isConnected: true,
    style: {},
    dataset: {},
    attrs: new Map(),
    strong: { textContent: "" },
    setAttribute(k, v) { this.attrs.set(k, v); },
    removeAttribute(k) { this.attrs.delete(k); },
    append(child) { this.strong = child; },
    querySelector() { return this.strong; },
    getBoundingClientRect: () => ({ left: 0, top: 0, width: 64, height: 28 }),
  };
  const makeBtn = (tip) => {
    const btn = {
      dataset: { tip },
      isConnected: true,
      disabled: false,
      classList: { contains: () => false },
      getAttribute: (k) => (k === "aria-label" ? tip : null),
      hasAttribute: () => false,
      closest: (sel) => (sel === "[data-tip]" ? btn : null),
      contains: (node) => node === btn,
      getBoundingClientRect: () => ({ left: 1180, top: 70, right: 1212, bottom: 102, width: 32, height: 32 }),
    };
    return btn;
  };
  const oldBtn = makeBtn("搜索会话");
  const newBtn = makeBtn("搜索会话");
  const searchInput = { closest: () => null };
  const outside = { closest: () => null };
  const document = {
    body: { append() {} },
    documentElement: { clientWidth: 1440, clientHeight: 900 },
    getElementById: () => null,
    createElement: (tag) => (tag === "div" ? tipNode : { textContent: "" }),
    addEventListener(type, fn) { (docListeners.get(type) || docListeners.set(type, []).get(type)).push(fn); },
  };
  const window = {
    innerWidth: 1440,
    innerHeight: 900,
    addEventListener(type, fn) { (winListeners.get(type) || winListeners.set(type, []).get(type)).push(fn); },
  };
  const emit = (type, ev) => {
    for (const fn of docListeners.get(type) || []) fn(ev);
  };
  vm.runInNewContext(readWeb("app-icon-tooltip.js"), { window, document, matchMedia: () => ({ matches: false }) });

  // Hover old button -> opens.
  emit("pointerover", { pointerType: "mouse", clientX: 1196, clientY: 86, target: oldBtn, relatedTarget: outside });
  assert.equal(tipNode.hidden, false);
  assert.equal(tipNode.strong.textContent, "搜索会话");

  // Click old button -> hides; container re-renders replacing oldBtn with newBtn and focuses searchInput.
  emit("pointerdown", { pointerType: "mouse", clientX: 1196, clientY: 86, target: oldBtn });
  emit("click", { detail: 1, clientX: 1196, clientY: 86, target: oldBtn });
  oldBtn.isConnected = false;
  emit("focusout", { target: oldBtn, relatedTarget: searchInput });
  assert.equal(tipNode.hidden, true);

  // Browser dispatches pointerover on rebuilt newBtn at stationary coordinates -> MUST stay hidden.
  emit("pointerover", { pointerType: "mouse", clientX: 1196, clientY: 86, target: newBtn, relatedTarget: outside });
  assert.equal(tipNode.hidden, true);

  // Moving pointer away and back into newBtn -> tooltip recovers.
  emit("pointerout", { pointerType: "mouse", clientX: 100, clientY: 100, target: newBtn, relatedTarget: outside });
  emit("pointermove", { pointerType: "mouse", clientX: 100, clientY: 100, target: outside });
  emit("pointerover", { pointerType: "mouse", clientX: 1196, clientY: 86, target: newBtn, relatedTarget: outside });
  assert.equal(tipNode.hidden, false);
  assert.equal(tipNode.strong.textContent, "搜索会话");

  // Unrelated sibling scroll does NOT dismiss active tooltip; ancestor scroll DOES.
  emit("scroll", { target: { contains: () => false } });
  assert.equal(tipNode.hidden, false);
  emit("scroll", { target: { contains: (node) => node === newBtn } });
  assert.equal(tipNode.hidden, true);
});

test("message action timestamps preserve localized full-time title while icon buttons suppress ancestor title", () => {
  const app = readAppSource();
  const start = app.indexOf("  const ICON_COPY");
  const end = app.indexOf("  // What a message answers", start);
  const context = {
    esc: String,
    sepTime: () => "18:03",
    fullTime: () => "2026/12/22 18:03",
    ico: (name) => `[${name}]`,
    ICON_PIN: "[pin]",
    window: {},
    DuomuI18n: { t: (_k, _v, fb) => fb || _k },
  };
  const { main, mine, sideAsst } = vm.runInNewContext(
    app.slice(start, end) + `\n({
      main: msgActs({ id: "e1", text: "正文" }, 1766397780000, false),
      mine: mineActs({ id: "e2", text: "问" }, 1766397780000, false, true),
      sideAsst: sideMsgActs("nm:1", { user: false, at: 1766397780000, done: false, text: "答" }),
    })`,
    context,
  );
  for (const html of [main, mine, sideAsst]) {
    assert.match(html, /<span class="t" title="2026\/12\/22 18:03">18:03<\/span>/, html);
  }
});

test("inbox list, conversation chrome, emoji, and narrow selection bar icons use data-tip without native title", () => {
  const extInbox = readWeb("ext-inbox.js");
  assert.match(extInbox, /data-inbox-row-act="pin"[^>]*data-tip="/);
  assert.doesNotMatch(extInbox, /data-inbox-row-act="pin"[^>]*\btitle="/);
  assert.match(extInbox, /data-inbox-row-act="read"[^>]*data-tip="/);
  assert.doesNotMatch(extInbox, /data-inbox-row-act="read"[^>]*\btitle="/);

  const ghRead = readWeb("inbox-github-read.js");
  assert.match(ghRead, /data-inbox-row-act="read"[^>]*data-tip="/);
  assert.doesNotMatch(ghRead, /data-inbox-row-act="read"[^>]*\btitle="/);

  const extConv = readWeb("ext-conv.js");
  assert.match(extConv, /data-conv-cfg[^>]*data-tip="/);
  assert.doesNotMatch(extConv, /data-conv-cfg[^>]*\btitle="/);
  assert.match(extConv, /data-conv-jump-bottom[^>]*data-tip="/);
  assert.doesNotMatch(extConv, /data-conv-jump-bottom[^>]*\btitle="/);

  const emoji = readWeb("inbox-emoji.js");
  assert.match(emoji, /data-inline-emoji[^>]*data-tip="/);
  assert.doesNotMatch(emoji, /data-inline-emoji[^>]*\btitle="/);

  const quotes = readWeb("app-chat-quotes.js");
  assert.match(quotes, /data-tip="\$\{label\}" data-tip-icon-only/);
  assert.doesNotMatch(quotes, /data-bm-selection[^>]*\btitle="/);
  assert.match(quotes, /data-bm-selection[^>]*data-tip="\$\{qEsc\(bmSave\)\}" data-tip-icon-only/);

  // R2 P1-1: remaining inbox, doc-comment, filter-rail, lark, prompt-preview, and rich-block pure-icon controls.
  assert.match(extInbox, /class="inbox-help-btn[^"]*"[^>]*data-tip="[^"]*"[^>]*data-tip-icon-only/);
  assert.doesNotMatch(extInbox, /class="inbox-help-btn[^"]*"[^>]*\btitle="/);
  assert.match(extInbox, /class="inbox-filter-arrow"[^>]*data-tip="/);
  assert.doesNotMatch(extInbox, /class="inbox-filter-arrow"[^>]*\btitle="/);

  const inboxHistory = readWeb("inbox-history.js");
  assert.match(inboxHistory, /class="icon-btn conv-cfg-btn[^"]*"[^>]*data-tip="/);
  assert.doesNotMatch(inboxHistory, /class="icon-btn conv-cfg-btn[^"]*"[^>]*\btitle="/);

  const larkRender = readWeb("inbox-lark-render.js");
  assert.match(larkRender, /data-lark-cancel-reply[^>]*data-tip="/);
  assert.doesNotMatch(larkRender, /data-lark-cancel-reply[^>]*\btitle="/);

  const lark = readWeb("inbox-lark.js");
  assert.match(lark, /data-lark-more[^>]*data-tip="/);
  assert.doesNotMatch(lark, /data-lark-more[^>]*\btitle="/);

  const inboxMsg = readWeb("inbox-message.js");
  assert.match(inboxMsg, /class="im-file-dl"[^>]*data-tip="/);
  assert.doesNotMatch(inboxMsg, /class="im-file-dl"[^>]*\btitle="/);

  const inboxProfile = readWeb("inbox-profile.js");
  assert.doesNotMatch(inboxProfile, /data-profile-action="\$\{action\}"[\s\S]*?\btitle="/);
  assert.doesNotMatch(inboxProfile, /button\.title\s*=/);

  const promptButtonsApp = readWeb("app-prompt-buttons.js");
  assert.doesNotMatch(promptButtonsApp, /x\.title\s*=/);

  const richContent = readWeb("rich-content.js");
  assert.match(richContent, /data-rich-source[^>]*data-tip="/);
  assert.doesNotMatch(richContent, /data-rich-source[^>]*\btitle="/);
  assert.match(richContent, /data-share-block="mermaid"[^>]*data-i18n-tip="shareCard\.diagramModalTitle"/);
  assert.doesNotMatch(richContent, /data-share-block="mermaid"[^>]*\btitle="/);
  assert.match(richContent, /data-rich-expand[^>]*data-tip="/);
  assert.doesNotMatch(richContent, /data-rich-expand[^>]*\btitle="/);

  const richViewer = readWeb("rich-viewer.js");
  assert.doesNotMatch(richViewer, /button\.title\s*=/);
  assert.match(richViewer, /data-viewer-source[^>]*data-tip="/);
  assert.doesNotMatch(richViewer, /data-viewer-source[^>]*\btitle="/);
});

test("R3 P1-1: composer and shell pure-icon buttons use data-tip without native title", () => {
  const dialogs = readWeb("shell-dialogs.js");
  const reDraftTag = dialogs.match(/id="re-draft"[^\n]*<button[^>]*>/)?.[0] || "";
  assert.match(reDraftTag, /data-i18n-tip="common\.cancelQuote"[^>]*data-tip="取消引用"/);
  assert.doesNotMatch(reDraftTag, /\btitle="/);
  assert.match(dialogs, /class="icon-btn attach"[^>]*data-i18n-tip="common\.attach"[^>]*data-tip="添加图片或文件"/);
  assert.doesNotMatch(dialogs, /class="icon-btn attach"[^>]*\btitle="/);
  assert.match(dialogs, /class="send has-circle"[^>]*data-i18n-tip="common\.send"[^>]*data-tip="发送"/);
  assert.doesNotMatch(dialogs, /class="send has-circle"[^>]*\btitle="/);

  const views = readWeb("shell-views.js");
  for (const id of ["new-btn", "nav-wb", "nav-changelog", "nav-machines", "nav-prefs", "foot-more", "rv-copy", "fv-copy", "fv-wide"]) {
    const tag = views.match(new RegExp(`<(?:button|a)\\b[^>]*\\bid="${id}"[^>]*>`))?.[0] || "";
    assert.ok(tag, `missing #${id}`);
    assert.match(tag, /\bdata-tip="[^"]+"/, `#${id} missing data-tip`);
    assert.doesNotMatch(tag, /\btitle="/, `#${id} must not carry native title`);
    assert.doesNotMatch(tag, /\bdata-i18n-title="/, `#${id} must not carry data-i18n-title`);
  }
  for (const draftId of ["x-re-draft", "pane-re-draft", "run-re-draft"]) {
    const re = new RegExp(`id="${draftId}"[^>]*>[\\s\\S]*?<button[^>]*>`);
    const match = views.match(re)?.[0] || "";
    assert.match(match, /\bdata-tip="取消引用"/, `#${draftId} cancel button missing data-tip`);
    assert.doesNotMatch(match, /\btitle="/, `#${draftId} cancel button must not carry native title`);
  }
});

test("R3 P1-2: rich-content toolbar stops ancestor title inheritance and emoji picker images omit native title", () => {
  const rich = readWeb("rich-content.js");
  assert.match(rich, /<span class="rich-actions" title="">/);

  const emojiWin = {
    addEventListener() {},
    duomuMarkdown: { esc: (s) => String(s) },
    duomuIcons: { svg: (n) => `<svg data-ico="${n}"></svg>` },
  };
  let pickerHtml = "";
  const doc = {
    querySelector: () => null,
    addEventListener() {},
    createElement: () => ({
      style: {},
      setAttribute() {},
      after() {},
      showPopover() {},
      addEventListener() {},
      querySelector: () => null,
      set innerHTML(v) { pickerHtml = v; },
      get innerHTML() { return pickerHtml; },
    }),
  };
  vm.runInNewContext(readWeb("inbox-emoji.js"), { window: emojiWin, document: doc });
  const lark = {
    emoji: [{ key: "TEST7", label: "测试表情7", url: "/api/inbox/avatar?k=test7" }],
    recent_emoji: ["TEST7"],
  };
  // Inline text emojis still carry readable title on img.
  const inlineHtml = emojiWin.duomuInboxEmoji.text("收到 [测试表情7]", lark);
  assert.match(inlineHtml, /<img class="im-emoji"[^>]*title="测试表情7"/);
  // Picker grid buttons carry data-tip on the button and omit title on the decorative child img.
  const trigger = { hasAttribute: (k) => k === "data-inline-emoji", after() {}, setAttribute() {}, getBoundingClientRect: () => ({ left: 100, bottom: 500 }) };
  const input = { disabled: false, getBoundingClientRect: () => ({ top: 480 }) };
  emojiWin.duomuInboxEmoji.click(trigger, lark, input, { preventDefault() {} });
  assert.match(pickerHtml, /data-emoji-label="测试表情7"[^>]*data-tip="测试表情7"/);
  assert.doesNotMatch(pickerHtml, /<img\b[^>]*\btitle=/);
});

test("R3 P1-3: tooltip uses manual top-layer popover API and closes cleanly with ancestor dialogs/popovers", () => {
  const css = readWeb("app-icon-tooltip.css");
  assert.match(css, /\bmargin:\s*0;/);
  assert.match(css, /\binset:\s*auto;/);
  assert.match(css, /::backdrop\s*\{\s*display:\s*none;\s*\}/);

  const docListeners = new Map();
  let popOpen = false;
  let showCalls = 0;
  let hideCalls = 0;
  const tipNode = {
    id: "icon-hover-tip",
    className: "",
    hidden: true,
    isConnected: true,
    style: {},
    dataset: {},
    attrs: new Map(),
    strong: { textContent: "" },
    setAttribute(k, v) { this.attrs.set(k, v); },
    removeAttribute(k) { this.attrs.delete(k); },
    append(child) { this.strong = child; },
    querySelector() { return this.strong; },
    matches: (sel) => sel === ":popover-open" && popOpen,
    showPopover() { popOpen = true; showCalls++; },
    hidePopover() { popOpen = false; hideCalls++; },
    getBoundingClientRect: () => ({ left: 0, top: 0, width: 64, height: 28 }),
  };
  const modal = { contains: (node) => node === btn };
  const btn = {
    dataset: { tip: "关闭" },
    isConnected: true,
    disabled: false,
    classList: { contains: () => false },
    getAttribute: (k) => (k === "aria-label" ? "关闭" : null),
    hasAttribute: () => false,
    closest: (sel) => (sel === "[data-tip]" ? btn : null),
    contains: (node) => node === btn,
    getBoundingClientRect: () => ({ left: 900, top: 120, right: 932, bottom: 152, width: 32, height: 32 }),
  };
  const outside = { closest: () => null };
  const document = {
    body: { append() {} },
    documentElement: { clientWidth: 1440, clientHeight: 900 },
    getElementById: () => null,
    createElement: (tag) => (tag === "div" ? tipNode : { textContent: "" }),
    addEventListener(type, fn) { (docListeners.get(type) || docListeners.set(type, []).get(type)).push(fn); },
  };
  const window = { innerWidth: 1440, innerHeight: 900, addEventListener() {} };
  const emit = (type, ev) => { for (const fn of docListeners.get(type) || []) fn(ev); };
  vm.runInNewContext(readWeb("app-icon-tooltip.js"), { window, document, matchMedia: () => ({ matches: false }) });

  emit("pointerover", { pointerType: "mouse", clientX: 916, clientY: 136, target: btn, relatedTarget: outside });
  assert.equal(tipNode.attrs.get("popover"), "manual");
  assert.equal(popOpen, true);
  assert.equal(showCalls, 1);

  // Closing the containing modal dialog immediately closes the tooltip popover too.
  emit("close", { target: modal });
  assert.equal(tipNode.hidden, true);
  assert.equal(popOpen, false);
  assert.equal(hideCalls, 1);
});

test("all pure-icon message and prompt buttons use data-tip without native title and suppress ancestor title", () => {
  const promptWin = { duomuIcons: { svg: (name) => `<svg data-icon="${name}"></svg>` } };
  vm.runInNewContext(readWeb("prompt-buttons-presets.js"), { window: promptWin });
  vm.runInNewContext(readWeb("prompt-buttons.js"), { window: promptWin });
  const promptHtml = promptWin.duomuPromptButtons.buttons(Object.keys(promptWin.duomuPromptButtons.presets), "message");
  assert.match(promptHtml, /^<span class="prompt-buttons prompt-buttons-message" title="">/);
  const promptBtns = [...promptHtml.matchAll(/<button\b[^>]*>/g)].map((m) => m[0]);
  assert.equal(promptBtns.length, 15);
  for (const tag of promptBtns) {
    assert.match(tag, /\bdata-tip="[^"]+"/);
    assert.match(tag, /\baria-label="[^"]+"/);
    assert.doesNotMatch(tag, /\btitle="/);
  }

  const app = readAppSource();
  const start = app.indexOf("  const ICON_COPY");
  const end = app.indexOf("  // What a message answers", start);
  const context = {
    esc: String,
    sepTime: () => "17:30",
    ico: (name) => `[${name}]`,
    ICON_PIN: "[pin]",
    bookmarkActBtn: (id) => `<button type="button" class="bm-btn" data-bm-entry="${id}" data-tip="存为书签" aria-label="存为书签">[bm]</button>`,
    window: { duomuPromptButtons: promptWin.duomuPromptButtons },
    DuomuI18n: { t: (_k, _v, fb) => fb || _k },
  };
  const { main, mine, sideAsst, sideUser } = vm.runInNewContext(
    app.slice(start, end) + `\n({
      main: msgActs({ id: "e1", text: "正文\\n<!-- duomu:plan.ready -->" }, 1765809480000, false),
      mine: mineActs({ id: "e2", text: "问" }, 1765809480000, true, true),
      sideAsst: sideMsgActs("nm:1", { user: false, at: 1765809480000, done: false, text: "答" }),
      sideUser: sideMsgActs("nm:2", { user: true, at: 1765809480000, done: false }),
    })`,
    context,
  );
  for (const html of [main, mine, sideAsst, sideUser]) {
    assert.match(html, /^<div class="msg-acts" title="">/);
    const buttons = [...html.matchAll(/<button\b[^>]*>/g)].map((m) => m[0]);
    assert.ok(buttons.length >= 2, html);
    for (const tag of buttons) {
      assert.match(tag, /\bdata-tip="[^"]+"/, tag);
      assert.match(tag, /\baria-label="[^"]+"/, tag);
      assert.doesNotMatch(tag, /\btitle="/, tag);
      assert.doesNotMatch(tag, /\bdata-i18n-title="/, tag);
    }
  }
  assert.match(main, /data-i18n-tip="shareCard\.btnTitle"/);
});

test("app-icon-tooltip assets follow design-system rules and are wired for bundling", () => {
  const css = readWeb("app-icon-tooltip.css");
  assert.deepEqual(findDesktopTouchSizes(css, "web/app-icon-tooltip.css"), []);
  assert.doesNotMatch(css, /#[0-9a-fA-F]{3,8}\b|\brgba?\s*\(|\bhsla?\s*\(/);
  assert.match(css, /pointer-events:\s*none;/);
  assert.match(css, /@media \(hover: none\) and \(pointer: coarse\)[\s\S]*?display:\s*none !important;/);

  const html = readWeb("index.html");
  assert.match(html, /<link rel="stylesheet" href="\/app-icon-tooltip\.css">/);
  assert.match(html, /<script src="\/app-icon-tooltip\.js"><\/script>/);

  const js = readWeb("app-icon-tooltip.js");
  assert.match(js.trimStart(), /^\(\(\) => \{/);
});

test("i18n applyDOM updates data-i18n-tip without setting native title", () => {
  const window = { localStorage: { getItem: () => null, setItem() {}, removeItem() {} } };
  const ctx = { window, navigator: { language: "en-US" } };
  vm.runInNewContext(readWeb("i18n.js"), ctx);
  ctx.window.DuomuI18n.add({ "shareCard.btnTitle": ["生成分享图", "Export image"] });
  const el = {
    dataset: { tip: "生成分享图" },
    attrs: new Map([["data-i18n-tip", "shareCard.btnTitle"], ["data-i18n-aria", "shareCard.btnTitle"]]),
    getAttribute(k) { return this.attrs.get(k) ?? null; },
    setAttribute(k, v) { this.attrs.set(k, v); },
  };
  const doc = {
    querySelectorAll(sel) {
      if (sel === "[data-i18n-tip]" || sel === "[data-i18n-aria]") return [el];
      return [];
    },
    querySelector() { return null; },
  };
  ctx.window.DuomuI18n.applyDOM(doc);
  assert.equal(el.dataset.tip, "Export image");
  assert.equal(el.attrs.get("aria-label"), "Export image");
  assert.equal(el.title, undefined);
});

test("leftovers R1 P1-1: #super-jump updates data-tip across stages and locales without writing native title", () => {
  const src = readWeb("app-main-chat-history.js");
  const start = src.indexOf("  function superJumpStage(");
  const end = src.indexOf("  function superAtBottom(", start);
  assert.ok(start > 0 && end > start, "missing updateSuperJump block");

  let lang = "zh";
  const dict = {
    "collie.jumpLatest": { zh: "跳到最新消息", en: "Jump to latest" },
    "collie.jumpReturn": { zh: "返回上次阅读位置", en: "Back to where you were" },
    "collie.jumpUnread": { zh: "跳到未读起点", en: "Jump to unread" },
    "collie.jumpUnreadReturn": { zh: "回到未读（{n} 条）", en: "Back to unread ({n})" },
    "collie.jumpUnreadAria": { zh: "{label}，{n} 条未读", en: "{label}, {n} unread" },
  };
  const i18n = {
    t(key, vars = {}) {
      let s = dict[key]?.[lang] || key;
      for (const [k, v] of Object.entries(vars)) s = s.replace(`{${k}}`, String(v));
      return s;
    },
  };
  let stage = "bottom";
  let unreadCount = 0;
  const attrs = new Map([["title", "跳到最新消息"]]);
  const classes = new Set();
  const btn = {
    dataset: { tip: "跳到最新消息" },
    hidden: false,
    classList: {
      contains: (c) => classes.has(c),
      toggle: (c, on) => { on ? classes.add(c) : classes.delete(c); },
    },
    hasAttribute: (k) => attrs.has(k),
    getAttribute: (k) => attrs.get(k) ?? null,
    setAttribute: (k, v) => { attrs.set(k, String(v)); },
    removeAttribute: (k) => { attrs.delete(k); },
    get title() { return attrs.get("title") ?? ""; },
    set title(v) { attrs.set("title", String(v)); },
  };
  const badge = { hidden: true, textContent: "" };
  const text = { hidden: true, textContent: "" };
  const sc = { scrollHeight: 3000, clientHeight: 600, scrollTop: 400, getBoundingClientRect: () => ({ top: 0 }) };
  const shared = {
    $: (sel) => ({ "#super-jump": btn, "#super-thread": { parentElement: sc }, "#super-unread-count": badge, "#super-jump-label": text })[sel],
    view: "collie",
    readingHistory: false,
    superRead: {
      stage: () => (stage === "unread" || stage === "unread-return" ? stage : "bottom"),
      get unread() { return unreadCount; },
      waterline: () => ({ firstUnread: "e1", unread: unreadCount }),
    },
    chatEntries: () => [],
  };
  const ctx = {
    shared,
    globalThis: { DuomuI18n: i18n },
    document: { activeElement: null },
    pendingOpen: false,
    SUPER_JUMP_DIST: 160,
    superJumping: null,
    superJumpBack: null,
    superJumpBackTop: () => (stage === "return" ? 200 : null),
    superAtBottom: () => stage === "return",
  };
  vm.runInNewContext(src.slice(start, end) + "\nthis.updateSuperJump = updateSuperJump;", ctx);

  // Stage 1: bottom -> clears any stale native title, sets data-tip & aria-label
  ctx.updateSuperJump();
  assert.equal(btn.dataset.tip, "跳到最新消息");
  assert.equal(btn.getAttribute("aria-label"), "跳到最新消息");
  assert.equal(btn.hasAttribute("title"), false);

  // Stage 2: return -> updates data-tip to return label, never writes native title
  stage = "return";
  sc.scrollTop = 2400;
  ctx.superJumpBack = { anchorId: "e2", scrollTop: 200 };
  ctx.updateSuperJump();
  assert.equal(btn.dataset.stage, "return");
  assert.equal(btn.dataset.tip, "返回上次阅读位置");
  assert.equal(btn.getAttribute("aria-label"), "返回上次阅读位置");
  assert.equal(btn.hasAttribute("title"), false);

  // Locale change while in return stage updates data-tip and aria-label
  lang = "en";
  ctx.updateSuperJump();
  assert.equal(btn.dataset.tip, "Back to where you were");
  assert.equal(btn.getAttribute("aria-label"), "Back to where you were");
  assert.equal(btn.hasAttribute("title"), false);

  // Unread stage preserves unread count in aria-label and concise label in data-tip
  lang = "zh";
  stage = "unread";
  unreadCount = 5;
  sc.scrollTop = 400;
  ctx.updateSuperJump();
  assert.equal(btn.dataset.tip, "跳到未读起点");
  assert.equal(btn.getAttribute("aria-label"), "跳到未读起点，5 条未读");
  assert.equal(btn.hasAttribute("title"), false);

  // Verify app-main-chat-render.js re-syncs #super-jump on i18n change
  const renderSrc = readWeb("app-main-chat-render.js");
  assert.match(renderSrc, /DuomuI18n\?\.onChange\?\.\(shared\.updateSuperJump\)/);
});

test("leftovers R1 P1-2: modal dialog tooltip mounts inside dialog when Popover API is missing or throws", () => {
  for (const mode of ["missing", "throws"]) {
    const docListeners = new Map();
    const makeContainer = (name) => {
      const node = {
        name,
        children: [],
        append(child) {
          if (child.parentNode && child.parentNode !== node) {
            child.parentNode.children = child.parentNode.children.filter((c) => c !== child);
          }
          if (!node.children.includes(child)) node.children.push(child);
          child.parentNode = node;
        },
        contains(target) {
          return target === node || node.children.includes(target) || target === btn;
        },
      };
      return node;
    };
    const body = makeContainer("body");
    const modal = makeContainer("dialog");
    const tipNode = {
      id: "icon-hover-tip",
      className: "",
      hidden: true,
      isConnected: true,
      parentNode: null,
      style: {},
      dataset: {},
      attrs: new Map(),
      strong: { textContent: "" },
      hasAttribute(k) { return this.attrs.has(k); },
      setAttribute(k, v) { this.attrs.set(k, v); },
      removeAttribute(k) { this.attrs.delete(k); },
      append(child) { this.strong = child; },
      querySelector() { return this.strong; },
      matches: () => false,
      getBoundingClientRect: () => ({ left: 0, top: 0, width: 64, height: 28 }),
    };
    if (mode === "throws") {
      tipNode.showPopover = () => { throw new Error("Popover unsupported"); };
      tipNode.hidePopover = () => {};
    }
    const btn = {
      dataset: { tip: "关闭" },
      isConnected: true,
      disabled: false,
      classList: { contains: () => false },
      getAttribute: (k) => (k === "aria-label" ? "关闭" : null),
      hasAttribute: () => false,
      closest: (sel) => {
        if (sel === "[data-tip]") return btn;
        if (sel === "dialog:modal" || sel === "dialog[open]") return modal;
        return null;
      },
      contains: (node) => node === btn,
      getBoundingClientRect: () => ({ left: 900, top: 120, right: 932, bottom: 152, width: 32, height: 32 }),
    };
    const outside = { closest: () => null };
    const document = {
      body,
      documentElement: { clientWidth: 1440, clientHeight: 900 },
      getElementById: () => null,
      createElement: (tag) => (tag === "div" ? tipNode : { textContent: "" }),
      addEventListener(type, fn) { (docListeners.get(type) || docListeners.set(type, []).get(type)).push(fn); },
    };
    const window = { innerWidth: 1440, innerHeight: 900, addEventListener() {} };
    const emit = (type, ev) => { for (const fn of docListeners.get(type) || []) fn(ev); };
    vm.runInNewContext(readWeb("app-icon-tooltip.js"), { window, document, matchMedia: () => ({ matches: false }) });

    emit("pointerover", { pointerType: "mouse", clientX: 916, clientY: 136, target: btn, relatedTarget: outside });
    assert.equal(tipNode.hidden, false, `${mode}: tooltip must be visible`);
    assert.equal(tipNode.parentNode, modal, `${mode}: tooltip must mount inside open modal dialog`);
    assert.equal(tipNode.strong.textContent, "关闭");

    // Closing the modal dialog hides tooltip and returns it to document.body.
    emit("close", { target: modal });
    assert.equal(tipNode.hidden, true, `${mode}: tooltip must hide on dialog close`);
    assert.equal(tipNode.parentNode, body, `${mode}: tooltip must return to document.body after hide`);
  }
});
