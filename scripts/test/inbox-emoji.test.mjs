import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

function makeHarness({ coarse = false, vh = "" } = {}) {
  const queued = [];
  const docListeners = new Map();
  let shown;
  let createdCount = 0;

  class Picker extends EventTarget {
    style = {};
    attributes = new Map();
    offsetWidth = 294;
    offsetHeight = 200;
    hasFailedImg = false;
    constructor() {
      super();
      this.idIndex = ++createdCount;
    }
    setAttribute(name, value) { this.attributes.set(name, value); }
    querySelector(sel) {
      if (sel === "button") return { focus: () => { this.firstButtonFocused = true; } };
      if (sel === "img.im-emoji.failed") return this.hasFailedImg ? {} : null;
      return null;
    }
    querySelectorAll() { return []; }
    showPopover({ source }) {
      assert.equal(this.attributes.get("popover"), "auto");
      assert.equal(source, trigger);
      this.open = true;
      this.removed = false;
      shown = this;
    }
    hidePopover() {
      if (!this.open) return;
      this.dispatchEvent(Object.assign(new Event("beforetoggle"), { newState: "closed" }));
      this.open = false;
      queued.push(() => this.dispatchEvent(Object.assign(new Event("toggle"), { newState: "closed" })));
    }
    matches(sel) { return sel.includes(":popover-open") ? !!this.open : true; }
    remove() { this.removed = true; }
    press(label, { detail = 1, clientX = 100, clientY = 300 } = {}) {
      const target = { closest: () => ({ dataset: { emojiLabel: label } }) };
      const click = new Event("click");
      Object.defineProperty(click, "target", { value: target });
      Object.defineProperty(click, "detail", { value: detail });
      Object.defineProperty(click, "clientX", { value: clientX });
      Object.defineProperty(click, "clientY", { value: clientY });
      this.dispatchEvent(click);
    }
  }

  const trigger = {
    expanded: "false",
    hasAttribute: (name) => name === "data-inline-emoji",
    setAttribute(_name, value) { this.expanded = value; },
    after() {},
    getBoundingClientRect: () => ({ left: 24, top: 600, bottom: 632 }),
  };

  const input = {
    value: "前旧后", selectionStart: 1, selectionEnd: 2, inputs: 0, focusCalls: 0,
    setRangeText(token, start, end, mode) {
      assert.equal(mode, "end");
      this.value = this.value.slice(0, start) + token + this.value.slice(end);
      this.selectionStart = this.selectionEnd = start + token.length;
    },
    focus() { this.focused = true; this.focusCalls++; document.activeElement = this; },
    blur() { this.focused = false; if (document.activeElement === this) document.activeElement = null; },
    getBoundingClientRect: () => ({ top: 550 }),
    dispatchEvent(event) { assert.equal(event.type, "input"); assert.ok(event.bubbles); this.inputs++; },
  };

  const document = {
    activeElement: null,
    documentElement: { style: { getPropertyValue: (k) => (k === "--vh" ? vh : "0px") } },
    createElement: () => new Picker(),
    addEventListener(type, fn) {
      if (!docListeners.has(type)) docListeners.set(type, []);
      docListeners.get(type).push(fn);
    },
  };

  const window = {
    duomuMarkdown: { esc: String },
    addEventListener() {},
    matchMedia: (q) => ({ matches: coarse && q.includes("pointer: coarse") }),
    innerWidth: 390,
    innerHeight: 844,
  };

  const context = vm.createContext({ window, Event, document });
  vm.runInContext(readFileSync(new URL("../../web/inbox-emoji.js", import.meta.url), "utf8"), context);

  function pressTrigger(lark, detail = 1) {
    if (shown?.open && shown !== trigger.popoverTargetElement) shown.hidePopover();
    const event = new Event("click", { cancelable: true });
    Object.defineProperty(event, "detail", { value: detail });
    assert.equal(window.duomuInboxEmoji.click(trigger, lark, input, event), true);
    assert.equal(event.defaultPrevented, true);
  }

  return {
    window, document, trigger, input, queued, pressTrigger, docListeners,
    getCreatedCount: () => createdCount,
  };
}

test("emoji picker closes immediately on single pick, keeps cursor after emoji, and reuses cached DOM on reopen", () => {
  const { trigger, input, queued, pressTrigger, getCreatedCount } = makeHarness({ coarse: false });
  const lark = {
    emoji: [
      { key: "FROWN", label: "皱眉", url: "/api/inbox/avatar?ext=larkx&u=1&sig=a" },
      { key: "HEART", label: "爱心", url: "/api/inbox/avatar?ext=larkx&u=2&sig=b" },
    ],
  };

  // Toggle open and close
  pressTrigger(lark);
  const first = trigger.popoverTargetElement;
  assert.equal(trigger.expanded, "true");
  assert.equal(first.open, true);
  pressTrigger(lark);
  assert.equal(first.open, false);
  assert.equal(trigger.expanded, "false");

  // Rapid reopen before the previous popover's queued toggle(closed) must use a distinct picker.
  pressTrigger(lark);
  const picker = trigger.popoverTargetElement;
  assert.notEqual(picker, first);
  queued.shift()();
  assert.ok(first.removed && picker.open);
  assert.equal(trigger.popoverTargetElement, picker);
  assert.equal(trigger.expanded, "true");

  // Picking one emoji inserts at selection, leaves cursor right after it, and closes immediately.
  picker.press("皱眉");
  assert.equal(input.value, "前[皱眉]后");
  assert.equal(input.selectionStart, 5);
  assert.equal(input.selectionEnd, 5);
  assert.equal(picker.open, false, "picker must close immediately after selecting one emoji");
  assert.equal(trigger.expanded, "false");
  assert.equal(input.inputs, 1);
  assert.ok(input.focused, "desktop input stays focused after pick");

  // Finish queued toggle(closed) so picker enters reuse cache.
  queued.shift()();
  assert.equal(trigger.popoverTargetElement, null);
  assert.ok(picker.removed);

  // Reopen for a second emoji: reuses the cached picker without creating a new DOM subtree.
  const countBeforeReopen = getCreatedCount();
  pressTrigger(lark);
  const reopened = trigger.popoverTargetElement;
  assert.equal(reopened, picker, "reopening with the same catalog should reuse cached picker DOM");
  assert.equal(getCreatedCount(), countBeforeReopen);
  assert.equal(reopened.open, true);
  reopened.press("爱心");
  assert.equal(input.value, "前[皱眉][爱心]后");
  assert.equal(input.selectionStart, 9);
  assert.equal(input.selectionEnd, 9);
  assert.equal(reopened.open, false);
  assert.equal(input.inputs, 2);
});

test("mobile coarse pointer preserves pre-open keyboard focus state (never pops up or dismisses keyboard)", () => {
  const { document, trigger, input, queued, pressTrigger } = makeHarness({ coarse: true });
  const lark = { emoji: [{ key: "FROWN", label: "皱眉", url: "/api/inbox/avatar?ext=larkx&u=1&sig=a" }] };

  // Case 1: keyboard was CLOSED before tapping smiley button (input not focused).
  document.activeElement = null;
  pressTrigger(lark, 1);
  const p1 = trigger.popoverTargetElement;
  assert.equal(p1.firstButtonFocused, undefined, "touch open must not steal focus to picker button");
  p1.press("皱眉");
  assert.equal(input.value, "前[皱眉]后");
  assert.equal(input.selectionStart, 5);
  assert.equal(input.selectionEnd, 5);
  assert.equal(p1.open, false);
  assert.equal(input.focusCalls, 0, "must NOT focus input on mobile when keyboard was closed");
  queued.shift()();

  // Case 2: keyboard was OPEN before tapping smiley button (input focused).
  input.focus();
  const focusCallsBefore = input.focusCalls;
  pressTrigger(lark, 1);
  const p2 = trigger.popoverTargetElement;
  assert.equal(document.activeElement, input, "opening on mobile must not blur focused input");
  assert.equal(p2.firstButtonFocused, undefined, "opening with focused input on mobile must not steal focus");
  p2.press("皱眉");
  assert.equal(input.value, "前[皱眉][皱眉]后");
  assert.equal(input.selectionStart, 9);
  assert.equal(p2.open, false);
  assert.equal(document.activeElement, input, "focused input must remain focused after pick");
  assert.equal(input.focusCalls, focusCallsBefore, "no extra blur/focus bounce needed when focus never left input");
});

test("emoji picker separates fixed recent section, defers offscreen images, and clamps within short viewport", () => {
  const { trigger, input, pressTrigger } = makeHarness({ coarse: true, vh: "340px" });
  trigger.getBoundingClientRect = () => ({ left: 260, top: 280, bottom: 312 });
  input.getBoundingClientRect = () => ({ top: 250 });
  const lark = {
    emoji: Array.from({ length: 80 }, (_, i) => ({
      key: `E${i}`,
      label: `表情${i}`,
      url: `/api/inbox/avatar?ext=larkx&u=${i}&sig=s${i}`,
    })),
    recent_emoji: ["E0", "E1"],
  };
  pressTrigger(lark, 1);
  const created = trigger.popoverTargetElement;
  assert.match(created.innerHTML, /class="inline-emoji-grid inline-emoji-recent"/);
  assert.match(created.innerHTML, /class="inline-emoji-all-wrap"[^>]*><div class="inline-emoji-all"><div class="inline-emoji-grid">/);
  const eagerImgs = (created.innerHTML.match(/<img\b/g) || []).length;
  const deferredBtns = (created.innerHTML.match(/data-emoji-src=/g) || []).length;
  assert.equal(eagerImgs, 42, `only first-screen emojis (6 recent + 36 all) should render eager <img> (got ${eagerImgs})`);
  assert.ok(deferredBtns >= 40, `offscreen emojis should defer image loading via data-emoji-src (got ${deferredBtns})`);
  const top = Number.parseFloat(created.style.top);
  const maxH = Number.parseFloat(created.style.maxHeight);
  assert.ok(top >= 8, `picker top ${top} must stay inside viewport`);
  assert.ok(top + created.offsetHeight <= 340 - 8, `picker bottom must stay within --vh (340px)`);
  assert.ok(maxH <= 340 - 16, `picker maxHeight ${maxH} must stay within --vh`);
});

test("failed images invalidate picker cache, mid-catalog rename invalidates cache, desktop pointerdown is not prevented, and double-click bleed is swallowed", () => {
  const { trigger, queued, pressTrigger, docListeners } = makeHarness({ coarse: false });
  const lark = {
    emoji: Array.from({ length: 10 }, (_, i) => ({
      key: `K${i}`,
      label: `原名${i}`,
      url: `/api/inbox/avatar?ext=larkx&u=${i}&sig=s${i}`,
    })),
  };

  // 1. Desktop mouse pointerdown on [data-inline-emoji] must NOT be prevented (prevents spurious :focus-visible ring).
  const dispatchDocPointerDown = (pointerType) => {
    const ev = new Event("pointerdown", { cancelable: true });
    Object.defineProperty(ev, "pointerType", { value: pointerType });
    Object.defineProperty(ev, "target", { value: { closest: (s) => (s.includes("data-inline-emoji") ? trigger : null) } });
    for (const fn of docListeners.get("pointerdown") || []) fn(ev);
    return ev.defaultPrevented;
  };
  assert.equal(dispatchDocPointerDown("mouse"), false, "desktop mouse pointerdown on smiley button must not call preventDefault");
  assert.equal(dispatchDocPointerDown("touch"), true, "touch pointerdown on smiley button must preventDefault to preserve mobile keyboard");

  // 2. If any image failed in the picker, closing and reopening must NOT reuse the broken DOM.
  pressTrigger(lark);
  const broken = trigger.popoverTargetElement;
  broken.hasFailedImg = true;
  pressTrigger(lark);
  queued.shift()();
  pressTrigger(lark);
  const fresh = trigger.popoverTargetElement;
  assert.notEqual(fresh, broken, "picker containing failed emoji images must not be reused");

  // Close fresh cleanly so it enters cache.
  pressTrigger(lark);
  queued.shift()();

  // 3. Renaming a middle catalog entry (not first/mid/last) must invalidate cached picker.
  const renamed = {
    emoji: lark.emoji.map((item, i) => (i === 2 ? { ...item, label: "新名2" } : item)),
  };
  pressTrigger(renamed);
  const rebuilt = trigger.popoverTargetElement;
  assert.notEqual(rebuilt, fresh, "renaming a middle catalog entry must rebuild picker instead of reusing stale labels");
  assert.match(rebuilt.innerHTML, /新名2/);

  // 4. Desktop rapid second click at the same spot after pick must be swallowed so it does not hit messages underneath.
  rebuilt.press("新名2", { detail: 1, clientX: 120, clientY: 320 });
  const strayDown = new Event("pointerdown", { cancelable: true });
  let stopped = false;
  strayDown.stopPropagation = () => { stopped = true; };
  Object.defineProperty(strayDown, "pointerType", { value: "mouse" });
  Object.defineProperty(strayDown, "clientX", { value: 121 });
  Object.defineProperty(strayDown, "clientY", { value: 321 });
  Object.defineProperty(strayDown, "target", { value: { closest: () => null } });
  for (const fn of docListeners.get("pointerdown") || []) fn(strayDown);
  assert.equal(strayDown.defaultPrevented, true, "second click at same spot right after pick must be prevented");
  assert.equal(stopped, true, "second click at same spot right after pick must stop propagation");
});

test("preloadInbox waits 1500ms, caps concurrency at 4, aborts cleanly on stopPreload, skips saveData, and only tries once per account on empty/500/timeout", async () => {
  const makePreloadEnv = ({ saveData = false, mode = "ok" } = {}) => {
    const timers = [];
    const fetched = [];
    const inflight = new Set();
    const allImages = [];
    let maxConcurrent = 0;
    let now = 0;

    class FakeImage {
      _src = "";
      get src() { return this._src; }
      set src(v) {
        if (!v && this._src) {
          inflight.delete(this);
          this._src = "";
          return;
        }
        this._src = v;
        if (v) {
          inflight.add(this);
          allImages.push(this);
          if (inflight.size > maxConcurrent) maxConcurrent = inflight.size;
        }
      }
      completeNow() {
        inflight.delete(this);
        this.onload?.();
      }
    }

    const window = {
      duomuMarkdown: { esc: String },
      addEventListener() {},
      matchMedia: () => ({ matches: false }),
      innerWidth: 390,
      innerHeight: 844,
    };
    const document = { addEventListener() {} };
    const urls = Array.from({ length: 12 }, (_, i) => `/api/inbox/avatar?ext=larkx&u=${i}&sig=s${i}&v=1`);

    const ctx = vm.createContext({
      window, Event, document, Image: FakeImage, AbortController,
      navigator: { connection: { saveData } },
      requestAnimationFrame: (fn) => { fn(); return 1; },
      cancelAnimationFrame() {},
      setTimeout: (fn, ms = 0) => {
        const entry = { id: timers.length + 1, fn, at: now + ms, cleared: false };
        timers.push(entry);
        return entry.id;
      },
      clearTimeout: (id) => {
        const entry = timers.find((t) => t.id === id);
        if (entry) entry.cleared = true;
      },
      fetch: (url, init) => {
        fetched.push(url);
        if (mode === "empty") return Promise.resolve({ ok: true, json: async () => ({ urls: [] }) });
        if (mode === "500") return Promise.resolve({ ok: false, status: 500, json: async () => ({}) });
        if (mode === "timeout") {
          return new Promise((_resolve, reject) => {
            init?.signal?.addEventListener?.("abort", () => reject(new Error("aborted")));
          });
        }
        return Promise.resolve({ ok: true, json: async () => ({ urls }) });
      },
    });
    vm.runInContext(readFileSync(new URL("../../web/inbox-emoji.js", import.meta.url), "utf8"), ctx);

    const advance = async (ms) => {
      const target = now + ms;
      while (true) {
        const next = timers.filter((t) => !t.cleared && t.at <= target).sort((a, b) => a.at - b.at)[0];
        if (!next) break;
        next.cleared = true;
        now = next.at;
        next.fn();
        await Promise.resolve();
        await Promise.resolve();
      }
      now = target;
      await Promise.resolve();
      await Promise.resolve();
    };

    return { api: window.duomuInboxEmoji, fetched, inflight, allImages, getMaxConcurrent: () => maxConcurrent, advance };
  };

  // 1. saveData skips completely.
  {
    const env = makePreloadEnv({ saveData: true });
    env.api.preloadInbox("acct1");
    await env.advance(5000);
    assert.equal(env.fetched.length, 0, "preloadInbox must not fetch under saveData");
  }

  // 2. Waits 1500ms before fetching, caps concurrent images at 4, refills 1-by-1, and stops on stopPreload().
  {
    const env = makePreloadEnv({ mode: "ok" });
    assert.equal(typeof env.api.stopPreload, "function", "duomuInboxEmoji.stopPreload must be exposed");
    env.api.preloadInbox("acct1");
    await env.advance(1400);
    assert.equal(env.fetched.length, 0, "must not fire /api/inbox/emoji-preload before 1500ms");
    await env.advance(200);
    assert.deepEqual(env.fetched, ["/api/inbox/emoji-preload"]);
    assert.equal(env.getMaxConcurrent(), 4, `concurrency must be capped at 4, got ${env.getMaxConcurrent()}`);
    assert.equal(env.inflight.size, 4);

    // Finish 1 image -> refills exactly 1 more (still <= 4).
    const firstImg = [...env.inflight][0];
    firstImg.completeNow();
    assert.equal(env.inflight.size, 4);
    assert.equal(env.allImages.length, 5);

    // Entering chat / leaving inbox stops remaining inflight images immediately.
    env.api.stopPreload();
    assert.equal(env.inflight.size, 0, "stopPreload must abort all in-flight preload images");
    assert.equal(env.allImages.length, 5, "stopPreload must not start any further images");
  }

  // 3. Empty, 500, and timeout responses: polling repeatedly over 13s must only request once per account.
  for (const mode of ["empty", "500", "timeout"]) {
    const env = makePreloadEnv({ mode });
    env.api.preloadInbox("acct1");
    await env.advance(2000);
    assert.equal(env.fetched.length, 1, `${mode}: initial attempt should fire once`);
    for (let poll = 0; poll < 3; poll++) {
      await env.advance(4000);
      env.api.preloadInbox("acct1");
      await env.advance(200);
    }
    assert.equal(env.fetched.length, 1, `${mode}: repeated inbox polls over 13s must not retry preload`);
  }
});
