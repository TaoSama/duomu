import { readAppSource } from "./app-source.cjs";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const app = readAppSource();
function section(start, end) {
  const first = app.indexOf(start);
  const last = app.indexOf(end, first + start.length);
  assert.ok(first >= 0 && last > first, `missing section: ${start}`);
  return app.slice(first, last);
}

const quoteSrc = [
  section("  // Markdown as one plain line, for quotes:", "  const draftStorage ="),
  section("  const FILE_RE =", "\n"),
  section("  const IMG_EXT =", "\n"),
  section("  const quoteLine = (q, attr = \"\")", "  // One of your messages or Duomu's"),
  section("  // Quoting a message: rides along with what you send next", "  function receiptSession("),
  section("  function revealMessageActions(", "  new MutationObserver("),
].join("\n");

export function makeEl(id = "", { classes = [], dataset = {}, text = "", parent = null, hidden = false, tag = "DIV" } = {}) {
  const listeners = new Map();
  const children = [];
  const cls = new Set(classes);
  const el = {
    id,
    tagName: tag,
    hidden,
    dataset: { ...dataset },
    value: "",
    textContent: text,
    innerText: text,
    scrollTop: 0,
    parentElement: parent,
    focused: 0,
    children,
    classList: {
      contains: (c) => cls.has(c),
      add: (c) => cls.add(c),
      remove: (c) => cls.delete(c),
      toggle(c) {
        if (cls.delete(c)) return false;
        cls.add(c);
        return true;
      },
    },
    addEventListener(type, cb) {
      listeners.set(type, [...(listeners.get(type) || []), cb]);
    },
    emit(type, ev = {}) {
      for (const cb of listeners.get(type) || []) cb(ev);
    },
    focus() { el.focused++; },
    setSelectionRange() {},
    cloneNode() {
      return {
        innerText: el.innerText,
        textContent: el.textContent,
        querySelectorAll: () => [],
      };
    },
    querySelector(sel) {
      if (sel === ":scope > .msg") return children.find((child) => child.classList.contains("msg")) || null;
      assert.equal(sel, ".msg-acts");
      const message = el.querySelector(":scope > .msg");
      return [...children, ...(message?.children || [])].find((child) => child.classList.contains("msg-acts")) || null;
    },
    closest(sel) {
      let cur = el;
      while (cur) {
        if (matches(cur, sel)) return cur;
        cur = cur.parentElement;
      }
      return null;
    },
  };
  if (parent) parent.children.push(el);
  return el;
}

function matches(el, sel) {
  if (sel.trim() === ":is(#super-thread, #run-thread, #thread, #x-thread) .msg") {
    return el.classList.contains("msg") && !!el.closest("#super-thread, #run-thread, #thread, #x-thread");
  }
  if (sel === ":is(#super-thread, #run-thread) > :is(.say, .mine)") {
    return ["super-thread", "run-thread"].includes(el.parentElement?.id)
      && (el.classList.contains("say") || el.classList.contains("mine"));
  }
  if (sel === ":is(#v-duomu, #run-view) :is(.msg[data-time], .say .msg, .mine .msg)") {
    return el.classList.contains("msg") && !!el.closest("#v-duomu, #run-view")
      && ("time" in el.dataset || !!el.parentElement?.closest(".say, .mine"));
  }
  for (const raw of sel.split(",").map((s) => s.trim())) {
    if (raw === ".re-btn[data-re]") {
      if (el.classList.contains("re-btn") && el.dataset.re) return true;
      continue;
    }
    if (raw === ".msg img" && el.tagName === "IMG" && el.parentElement?.closest(".msg")) return true;
    if (raw.startsWith("#") && el.id === raw.slice(1)) return true;
    if (raw.startsWith(".") && el.classList.contains(raw.slice(1))) return true;
    if (/^[a-z]+$/i.test(raw) && el.tagName === raw.toUpperCase()) return true;
  }
  return false;
}

export function createHarness() {
  const docListeners = new Map();
  let now = 0;
  let nextTimerId = 1;
  const timers = new Map();
  const fakeSetTimeout = (fn, ms) => {
    const id = nextTimerId++;
    timers.set(id, { fn, at: now + ms });
    return id;
  };
  const fakeClearTimeout = (id) => timers.delete(id);
  const advance = (ms) => {
    now += ms;
    for (const [id, t] of [...timers.entries()]) {
      if (t.at <= now) {
        timers.delete(id);
        t.fn();
      }
    }
  };

  let selectionText = "";
  let selectionCleared = 0;
  let textHit = false;

  function makeDraftUI(formId, boxId, inputId) {
    const form = makeEl(formId);
    const box = makeEl(boxId, { hidden: true });
    const who = makeEl("", { classes: ["re-who"], parent: box });
    const text = makeEl("", { classes: ["re-t"], parent: box });
    const cancel = makeEl("", { tag: "BUTTON", parent: box });
    const input = makeEl(inputId, { tag: "TEXTAREA" });
    const draft = { reply: null };
    form._selectDraft = () => draft;
    form._saveDraft = () => {};
    return { form, box, who, text, cancel, input, draft };
  }

  const supUI = makeDraftUI("super-composer", "re-draft", "super-input");
  const paneUI = makeDraftUI("composer", "pane-re-draft", "input");
  const extUI = makeDraftUI("x-composer", "x-re-draft", "x-input");
  const runUI = makeDraftUI("run-composer", "run-re-draft", "run-input");

  const jump = makeEl("super-jump", { hidden: true });
  const bySel = new Map([
    ["#super-composer", supUI.form], ["#re-draft", supUI.box], ["#re-draft button", supUI.cancel], ["#super-input", supUI.input],
    ["#composer", paneUI.form], ["#pane-re-draft", paneUI.box], ["#pane-re-draft button", paneUI.cancel], ["#input", paneUI.input],
    ["#x-composer", extUI.form], ["#x-re-draft", extUI.box], ["#x-re-draft button", extUI.cancel], ["#x-input", extUI.input],
    ["#run-composer", runUI.form], ["#run-re-draft", runUI.box], ["#run-re-draft button", runUI.cancel], ["#run-input", runUI.input],
  ]);

  const entries = [
    { id: "e1", role: "collie", text: "**方案说明**：先出样机再实现" },
    { id: "e2", role: "user", text: "好的，按这个来" },
  ];

  let hitTarget;
  let noHover = true;
  const messages = [];
  let scrollMarks = 0;
  const doc = {
    elementFromPoint: () => hitTarget,
    querySelectorAll(sel) {
      assert.equal(sel, ":is(#v-duomu, #run-view, #thread, #x-thread) .msg.show-time");
      return messages.filter((msg) => msg.classList.contains("show-time"));
    },
    addEventListener(type, cb, options) {
      const capture = options === true || options?.capture === true;
      docListeners.set(type, [...(docListeners.get(type) || []), { cb, capture }]);
    },
    emit(type, ev = {}) {
      hitTarget = ev.hitTarget ?? ev.target;
      const event = {
        isPrimary: true,
        pointerType: "mouse",
        button: 0,
        clientX: 100,
        clientY: 100,
        defaultPrevented: false,
        stopped: false,
        preventDefault() { this.defaultPrevented = true; },
        stopPropagation() { this.stopped = true; },
        ...ev,
      };
      const listeners = docListeners.get(type) || [];
      for (const { cb, capture } of listeners) if (capture) cb(event);
      if (!event.stopped) for (const { cb, capture } of listeners) if (!capture) cb(event);
      return event;
    },
  };

  const ctx = vm.createContext({
    $: (sel, root) => {
      if (root) {
        const ui = [supUI, paneUI, extUI, runUI].find((u) => u.box === root);
        if (ui && sel === ".re-who") return ui.who;
        if (ui && sel === ".re-t") return ui.text;
        return null;
      }
      if (sel === "#super-jump:not([hidden])") return jump.hidden ? null : jump;
      return bySel.get(sel) || null;
    },
    document: doc,
    markProgrammaticScroll() { scrollMarks++; },
    matchMedia: (query) => {
      assert.equal(query, "(hover: none)");
      return { matches: noHover };
    },
    window: {
      getSelection: () => ({
        toString: () => selectionText,
        removeAllRanges: () => { selectionText = ""; selectionCleared++; },
      }),
    },
    setTimeout: fakeSetTimeout,
    clearTimeout: fakeClearTimeout,
    withImages: (s) => s,
    thumbBtn: (p) => `[thumb:${p}]`,
    fileLinkAttrs: (p) => `data-path="${p}"`,
    chatEntries: () => entries,
    chatTextAt: () => textHit,
    ext: [{ id: "ext1", kind: "codex", name: "Codex Session" }],
    extCur: "ext1",
    current: "w1:p1",
    find: () => ({ pane_id: "w1:p1", kind: "claude", name: "worker-a" }),
    title: (v) => v.name,
    mentionParseSent: (text) => ({ text, refs: new Map() }),
    mentionRenderText: (text, plain) => `<span class="mention-echo">${plain(text)}</span>`,
  });

  for (const file of ["markdown", "html-selection", "file-quotes"]) {
    vm.runInContext(readFileSync(new URL(`../../web/${file}.js`, import.meta.url), "utf8"), ctx);
    Object.assign(ctx, ctx.window);
  }
  Object.assign(ctx, ctx.window.duomuMarkdown);
  ctx.fileQuotes = ctx.window.duomuFileQuotes;
  vm.runInContext(
    quoteSrc + "\nglobalThis.exports = { withQuotePrefix, userText, clipQuote, setReply };",
    ctx
  );

  return {
    ctx, doc, advance, supUI, paneUI, extUI, runUI, messages, jump,
    getScrollMarks: () => scrollMarks,
    setNoHover(value) { noHover = value; },
    setSelection(s) { selectionText = s; },
    setTextHit(hit) { textHit = hit; },
    getSelectionCleared: () => selectionCleared,
  };
}
