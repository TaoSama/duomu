import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
let browser;
before(async () => {
  if (playwright) browser = await createRequire(import.meta.url)(playwright).chromium.launch();
});
after(async () => { await browser?.close(); });

// Install a deterministic mobile soft-keyboard simulator + API call recorder.
// On textarea focus, visualViewport shrinks (844 -> 500) so the composer sits
// above the virtual keyboard. On textarea blur (e.g. when a tap on the send
// button shifts focus before click), the keyboard dismisses and the viewport
// jumps back to full height (500 -> 844), moving the composer ~344px downward
// just like iOS Safari (setVH / kb-open) and Android interactive-widget=resizes-content.
function installMobileKeyboard({ fullHeight = 844, kbHeight = 500, jumpOnBlur = true } = {}) {
  window.__mobileSendTest = { sent: [], kbOpen: false, ghostClicks: 0 };

  // Emulate visualViewport height transitions + synchronous layout jump on blur.
  let curHeight = fullHeight;
  const vv = window.visualViewport;
  const listeners = new Map([["resize", new Set()], ["scroll", new Set()]]);
  if (vv) {
    const origAdd = vv.addEventListener.bind(vv);
    const origRemove = vv.removeEventListener.bind(vv);
    vv.addEventListener = (type, fn, opts) => {
      if (listeners.has(type)) listeners.get(type).add(fn);
      return origAdd(type, fn, opts);
    };
    vv.removeEventListener = (type, fn, opts) => {
      if (listeners.has(type)) listeners.get(type).delete(fn);
      return origRemove(type, fn, opts);
    };
    Object.defineProperty(vv, "height", { configurable: true, get: () => curHeight });
  }
  const applyViewport = (h, syncStyle = false) => {
    curHeight = h;
    const kb = h < fullHeight - 120;
    window.__mobileSendTest.kbOpen = kb;
    if (syncStyle) {
      document.documentElement.style.setProperty("--vh", h + "px");
      document.documentElement.classList.toggle("kb-open", kb);
      // Force synchronous layout flush so hit-testing sees the shifted button immediately.
      void document.documentElement.offsetHeight;
    }
    for (const fn of listeners.get("resize") || []) {
      try { fn(new Event("resize")); } catch {}
    }
  };

  document.addEventListener("focusin", (e) => {
    if (e.target instanceof HTMLTextAreaElement) applyViewport(kbHeight, true);
  }, true);
  document.addEventListener("blur", (e) => {
    if (e.target instanceof HTMLTextAreaElement && jumpOnBlur) {
      applyViewport(fullHeight, true);
    }
  }, true);
}

async function installSendRecorder(page) {
  await page.evaluate(() => {
    const prev = window.fetch;
    window.fetch = async (input, init) => {
      const url = new URL(typeof input === "string" ? input : input.url, location.href);
      const method = (init?.method || (typeof input === "object" && input.method) || "GET").toUpperCase();
      if (method === "POST" && /^\/api\/(super\/say|super\/aside|panes\/[^/]+\/submit|external\/[^/]+\/send|inbox\/reply|inbox\/channel\/github\/comment|wb\/asks)$/.test(url.pathname)) {
        let body = null;
        try { body = init?.body ? JSON.parse(init.body) : null; } catch {}
        window.__mobileSendTest.sent.push({ path: url.pathname, body, at: performance.now() });
      }
      return prev(input, init);
    };
  });
}

async function openMobile(t, hash = "#/duomu", simOpts = {}) {
  const context = await browser.newContext({
    viewport: { width: 390, height: 844 },
    deviceScaleFactor: 2,
    isMobile: true,
    hasTouch: true,
    locale: "zh-CN",
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  t.after(() => context.close());
  await installDemoRoute(context);
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  const errors = [];
  page.on("pageerror", (e) => errors.push(e.message));
  await page.addInitScript(installMobileKeyboard, simOpts);
  await page.goto(`http://collie-test.local/?clean${hash}`, { waitUntil: "networkidle" });
  await installSendRecorder(page);
  return { context, page, errors };
}

const waitForSends = (page, count) => page.waitForFunction((n) => window.__mobileSendTest.sent.length >= n, count);

// Stops the page's clock, so it stays in the moment when a word may still be committed.
const holdClock = (page) => page.evaluate(() => { const at = performance.now(); performance.now = () => at; });

async function realTouchTap(page, locator) {
  const box = await locator.boundingBox();
  assert.ok(box && box.width > 0 && box.height > 0, "target button must be visible");
  const x = box.x + box.width / 2;
  const y = box.y + box.height / 2;
  await page.touchscreen.tap(x, y);
  return { x, y };
}

async function cdpTouchGesture(page, startX, startY, endX, endY, { steps = 4 } = {}) {
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("Input.dispatchTouchEvent", {
    type: "touchStart",
    touchPoints: [{ x: startX, y: startY, id: 1 }],
  });
  for (let i = 1; i <= steps; i++) {
    const x = startX + ((endX - startX) * i) / steps;
    const y = startY + ((endY - startY) * i) / steps;
    await cdp.send("Input.dispatchTouchEvent", {
      type: "touchMove",
      touchPoints: [{ x, y, id: 1 }],
    });
  }
  await cdp.send("Input.dispatchTouchEvent", {
    type: "touchEnd",
    touchPoints: [],
  });
  await cdp.detach();
}

test("mobile main chat: first tap sends immediately and dismisses keyboard despite viewport jump, no duplicate or ghost click, fast second tap works", { skip: !playwright }, async (t) => {
  const { page, errors } = await openMobile(t, "#/duomu", { jumpOnBlur: true });
  const input = page.locator("#super-input");
  const sendBtn = page.locator("#super-composer .send");
  await input.waitFor();

  await input.tap();
  await input.fill("手机端首点即发测试");
  await page.waitForTimeout(50);
  assert.equal(await page.evaluate(() => document.activeElement?.id), "super-input");
  assert.equal(await page.evaluate(() => document.documentElement.classList.contains("kb-open")), true);

  // Track any ghost clicks landing on the message list after composer drops down.
  await page.evaluate(() => {
    document.querySelector("#super-thread")?.addEventListener("click", () => {
      window.__mobileSendTest.ghostClicks++;
    }, true);
  });

  await realTouchTap(page, sendBtn);
  await page.waitForTimeout(350);

  let state = await page.evaluate(() => ({
    sent: window.__mobileSendTest.sent,
    ghostClicks: window.__mobileSendTest.ghostClicks,
    activeId: document.activeElement?.id || "",
    value: document.querySelector("#super-input")?.value || "",
    kbOpen: document.documentElement.classList.contains("kb-open"),
  }));
  assert.equal(state.sent.length, 1, `expected exactly 1 send on first tap, got ${state.sent.length}`);
  assert.equal(state.sent[0].path, "/api/super/say");
  assert.equal(state.sent[0].body.text, "手机端首点即发测试");
  assert.equal(state.value, "", "textarea should be cleared after send");
  assert.notEqual(state.activeId, "super-input", "textarea should blur so soft keyboard dismisses");
  assert.equal(state.kbOpen, false, "kb-open should clear once keyboard dismisses");
  assert.equal(state.ghostClicks, 0, "no ghost click should hit message thread beneath the shifted send button");

  // Rapidly focus again, type a second message, and first-tap send within the suppression window.
  await input.tap();
  await input.fill("第二条连续发送");
  await realTouchTap(page, sendBtn);
  await page.waitForTimeout(350);

  state = await page.evaluate(() => ({
    sent: window.__mobileSendTest.sent,
    activeId: document.activeElement?.id || "",
    value: document.querySelector("#super-input")?.value || "",
  }));
  assert.equal(state.sent.length, 2, `expected 2 total sends, got ${state.sent.length}`);
  assert.equal(state.sent[1].body.text, "第二条连续发送");
  assert.equal(state.value, "");
  assert.notEqual(state.activeId, "super-input");
  assert.deepEqual(errors, []);
});

test("mobile main chat: no duplicate send when viewport does not jump and native click also fires", { skip: !playwright }, async (t) => {
  const { page, errors } = await openMobile(t, "#/duomu", { jumpOnBlur: false });
  const input = page.locator("#super-input");
  const sendBtn = page.locator("#super-composer .send");
  await input.waitFor();

  await input.tap();
  await input.fill("防重复发送测试");
  await realTouchTap(page, sendBtn);
  await page.waitForTimeout(350);

  const state = await page.evaluate(() => ({
    sent: window.__mobileSendTest.sent,
    activeId: document.activeElement?.id || "",
    value: document.querySelector("#super-input")?.value || "",
  }));
  assert.equal(state.sent.length, 1, `expected exactly 1 send without duplicate, got ${state.sent.length}`);
  assert.equal(state.sent[0].body.text, "防重复发送测试");
  assert.equal(state.value, "");
  assert.notEqual(state.activeId, "super-input");
  assert.deepEqual(errors, []);
});

test("mobile managed agent pane (#composer): first tap sends immediately and blurs keyboard", { skip: !playwright }, async (t) => {
  const { page, errors } = await openMobile(t, "#/p/w5%3Ap1", { jumpOnBlur: true });
  const input = page.locator("#input");
  const sendBtn = page.locator("#composer .send");
  await input.waitFor();

  await input.tap();
  await input.fill("受管会话首点发送");
  await realTouchTap(page, sendBtn);
  await page.waitForTimeout(350);

  const state = await page.evaluate(() => ({
    sent: window.__mobileSendTest.sent,
    activeId: document.activeElement?.id || "",
    value: document.querySelector("#input")?.value || "",
  }));
  assert.equal(state.sent.length, 1, `expected 1 pane submit, got ${state.sent.length}`);
  assert.match(state.sent[0].path, /^\/api\/panes\/.+\/submit$/);
  assert.equal(state.sent[0].body.text, "受管会话首点发送");
  assert.equal(state.value, "");
  assert.notEqual(state.activeId, "input");
  assert.deepEqual(errors, []);
});

test("mobile external session (#x-composer): first tap sends immediately and blurs keyboard", { skip: !playwright }, async (t) => {
  const { page, errors } = await openMobile(t, "#/x/cd-2", { jumpOnBlur: true });
  const input = page.locator("#x-input");
  const sendBtn = page.locator("#x-composer .send");
  await input.waitFor();

  await input.tap();
  await input.fill("外部会话首点发送");
  await realTouchTap(page, sendBtn);
  await page.waitForTimeout(350);

  const state = await page.evaluate(() => ({
    sent: window.__mobileSendTest.sent,
    activeId: document.activeElement?.id || "",
    value: document.querySelector("#x-input")?.value || "",
  }));
  assert.equal(state.sent.length, 1, `expected 1 external send, got ${state.sent.length}`);
  assert.equal(state.sent[0].path, "/api/external/cd-2/send");
  assert.equal(state.sent[0].body.text, "外部会话首点发送");
  assert.equal(state.value, "");
  assert.notEqual(state.activeId, "x-input");
  assert.deepEqual(errors, []);
});

test("mobile reply thread (#run-composer) & linked decision custom reply: first tap sends once and blurs keyboard", { skip: !playwright }, async (t) => {
  const { page, errors } = await openMobile(t, "#/duomu", { jumpOnBlur: true });
  await page.locator("#super-input").waitFor();

  // 1. Linked decision option custom reply inside #super-composer.
  const writeBtn = page.locator("#super-thread [data-opt-write]").first();
  await writeBtn.scrollIntoViewIfNeeded();
  await writeBtn.tap();
  await page.locator("#super-composer .opt-link-bar").waitFor();
  const sendBtn = page.locator("#super-composer .send");
  const input = page.locator("#super-input");

  // Empty linked reply keeps send disabled and does not send on tap.
  assert.equal(await sendBtn.isDisabled(), true);
  await realTouchTap(page, sendBtn);
  await page.waitForTimeout(150);
  assert.equal(await page.evaluate(() => window.__mobileSendTest.sent.length), 0);

  // Typing enables send; first tap sends immediately and blurs keyboard.
  await input.fill("自定义决策回复首点即发");
  assert.equal(await sendBtn.isDisabled(), false);
  await realTouchTap(page, sendBtn);
  await page.waitForTimeout(350);
  let state = await page.evaluate(() => ({
    sent: window.__mobileSendTest.sent,
    activeId: document.activeElement?.id || "",
  }));
  assert.equal(state.sent.length, 1);
  assert.equal(state.sent[0].body.text, "自定义决策回复首点即发");
  assert.notEqual(state.activeId, "super-input");

  // 2. Reply thread (#run-composer) if a run toggle exists in demo data.
  const runToggle = page.locator("#super-thread [data-run]").first();
  if (await runToggle.count()) {
    await runToggle.scrollIntoViewIfNeeded();
    await runToggle.tap();
    const runInput = page.locator("#run-input");
    const runSend = page.locator("#run-composer .send");
    await runInput.waitFor();
    await runInput.tap();
    await runInput.fill("回复串首点发送");
    await realTouchTap(page, runSend);
    await page.waitForTimeout(350);
    state = await page.evaluate(() => ({
      sent: window.__mobileSendTest.sent,
      activeId: document.activeElement?.id || "",
      value: document.querySelector("#run-input")?.value || "",
    }));
    assert.equal(state.sent.length, 2);
    assert.equal(state.sent[1].body.text, "回复串首点发送");
    assert.equal(state.value, "");
    assert.notEqual(state.activeId, "run-input");
  }
  assert.deepEqual(errors, []);
});

test("mobile side chat (dialog.aside-sheet): first tap sends once and blurs keyboard", { skip: !playwright }, async (t) => {
  const { page, errors } = await openMobile(t, "#/duomu", { jumpOnBlur: true });
  await page.locator("#super-input").waitFor();

  // Open side chat through an existing assistant message selection or saved aside resume.
  const opened = await page.evaluate(() => {
    const owner = "collie";
    localStorage.setItem("duomu.aside.v1." + owner, JSON.stringify({
      owner, kind: "super", quote: "用于测试侧边聊天首点发送的引用片段", history: [], draft: "", model: "",
    }));
    return true;
  });
  assert.equal(opened, true);
  await page.reload({ waitUntil: "networkidle" });
  await installSendRecorder(page);
  const resumeBtn = page.locator("#v-duomu [data-aside-resume]");
  await resumeBtn.waitFor();
  await resumeBtn.tap();

  const sheet = page.locator("dialog.aside-sheet[open]");
  await sheet.waitFor();
  const input = sheet.locator("textarea");
  const sendBtn = sheet.locator(".send");

  // Disabled while empty: tapping does not send.
  assert.equal(await sendBtn.isDisabled(), true);
  await realTouchTap(page, sendBtn);
  await page.waitForTimeout(150);
  assert.equal(await page.evaluate(() => window.__mobileSendTest.sent.length), 0);

  await input.tap();
  await input.fill("侧边聊首点提问");
  assert.equal(await sendBtn.isDisabled(), false);
  await realTouchTap(page, sendBtn);
  await page.waitForTimeout(350);

  const state = await page.evaluate(() => ({
    sent: window.__mobileSendTest.sent,
    activeTag: document.activeElement?.tagName || "",
  }));
  assert.equal(state.sent.length, 1, `expected 1 aside send, got ${state.sent.length}`);
  assert.equal(state.sent[0].path, "/api/super/aside");
  assert.equal(state.sent[0].body.question, "侧边聊首点提问");
  assert.notEqual(state.activeTag, "TEXTAREA");
  assert.deepEqual(errors, []);
});

test("mobile inbox conversation composer: first tap sends immediately and blurs keyboard", { skip: !playwright }, async (t) => {
  const { page, errors } = await openMobile(t, "#/auto", { jumpOnBlur: true });
  const convRow = page.locator('[data-conv="larkx:oc_2"]').first();
  await convRow.waitFor();
  await convRow.tap();
  const input = page.locator("#inbox-detail [data-conv-input]");
  const sendBtn = page.locator("#inbox-detail [data-conv-send-reply]").first();
  await input.waitFor();

  await input.tap();
  await input.fill("收件箱首点回复");
  await realTouchTap(page, sendBtn);
  await page.waitForTimeout(350);

  const state = await page.evaluate(() => ({
    sent: window.__mobileSendTest.sent,
    activeTag: document.activeElement?.tagName || "",
  }));
  assert.equal(state.sent.length, 1, `expected 1 inbox reply, got ${state.sent.length}`);
  assert.equal(state.sent[0].path, "/api/inbox/reply");
  assert.equal(state.sent[0].body.text, "收件箱首点回复");
  assert.notEqual(state.activeTag, "TEXTAREA");
  assert.deepEqual(errors, []);
});

test("mobile IME composition + drag-off cancel + empty/disabled boundaries", { skip: !playwright }, async (t) => {
  const { page, errors } = await openMobile(t, "#/duomu", { jumpOnBlur: true });
  const input = page.locator("#super-input");
  const sendBtn = page.locator("#super-composer .send");
  await input.waitFor();

  // 1. Empty text tap does not send anything.
  await input.tap();
  await realTouchTap(page, sendBtn);
  await page.waitForTimeout(200);
  assert.equal(await page.evaluate(() => window.__mobileSendTest.sent.length), 0);

  // 2. Dragging finger off the send button cancels the tap and does not send.
  await input.tap();
  await input.fill("滑出不发送");
  const box = await sendBtn.boundingBox();
  await cdpTouchGesture(page, box.x + box.width / 2, box.y + box.height / 2, box.x - 40, box.y - 40);
  await page.waitForTimeout(200);
  assert.equal(await page.evaluate(() => window.__mobileSendTest.sent.length), 0);
  assert.equal(await input.inputValue(), "滑出不发送");

  // 3. Active IME composition: blur commits final text before sending once.
  await input.tap();
  await input.fill("");
  await page.evaluate(() => {
    const ta = document.querySelector("#super-input");
    ta.dispatchEvent(new CompositionEvent("compositionstart", { data: "" }));
    ta.value = "nihao";
    // Simulate OS IME committing final Chinese characters when textarea blurs.
    ta.addEventListener("blur", () => {
      ta.value = "你好";
      ta.dispatchEvent(new CompositionEvent("compositionend", { data: "你好" }));
      ta.dispatchEvent(new Event("input", { bubbles: true }));
    }, { once: true });
  });
  await realTouchTap(page, sendBtn);
  await page.waitForTimeout(350);
  const state = await page.evaluate(() => ({
    sent: window.__mobileSendTest.sent,
    activeId: document.activeElement?.id || "",
    value: document.querySelector("#super-input")?.value || "",
  }));
  assert.equal(state.sent.length, 1, `expected 1 IME-committed send, got ${state.sent.length}`);
  assert.equal(state.sent[0].body.text, "你好");
  assert.equal(state.value, "");
  assert.notEqual(state.activeId, "super-input");
  assert.deepEqual(errors, []);
});

test("desktop mouse click, Enter, and IME Enter do not regress", { skip: !playwright }, async (t) => {
  const context = await browser.newContext({
    viewport: { width: 1440, height: 900 },
    isMobile: false,
    hasTouch: false,
    locale: "zh-CN",
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  t.after(() => context.close());
  await installDemoRoute(context);
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  const errors = [];
  page.on("pageerror", (e) => errors.push(e.message));
  await page.addInitScript(installMobileKeyboard, { jumpOnBlur: false });
  await page.goto("http://collie-test.local/?clean#/duomu", { waitUntil: "networkidle" });
  await installSendRecorder(page);

  const input = page.locator("#super-input");
  const sendBtn = page.locator("#super-composer .send");
  await input.waitFor();

  // Desktop mouse click sends once.
  await input.fill("桌面点击发送");
  await sendBtn.click();
  await page.waitForTimeout(200);
  assert.equal(await page.evaluate(() => window.__mobileSendTest.sent.length), 1);

  // Desktop IME Enter must not send.
  await input.click();
  await input.fill("中文选词中");
  await page.evaluate(() => {
    const ta = document.querySelector("#super-input");
    ta.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", isComposing: true, keyCode: 229, bubbles: true, cancelable: true }));
  });
  await page.waitForTimeout(150);
  assert.equal(await page.evaluate(() => window.__mobileSendTest.sent.length), 1);

  // Desktop plain Enter sends once.
  await input.press("Enter");
  await page.waitForTimeout(200);
  assert.equal(await page.evaluate(() => window.__mobileSendTest.sent.length), 2);
  assert.deepEqual(errors, []);
});

test("mobile P1-1: multi-touch second finger, pen secondary button, short drag-off, and long-press never send", { skip: !playwright }, async (t) => {
  const { page, errors } = await openMobile(t, "#/duomu", { jumpOnBlur: true });
  const input = page.locator("#super-input");
  const sendBtn = page.locator("#super-composer .send");
  await input.waitFor();

  // 1. Two-finger gesture: finger 1 presses send, finger 2 lands elsewhere, both lift -> 0 sends.
  await input.tap();
  await input.fill("draft");
  const box1 = await sendBtn.boundingBox();
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("Input.dispatchTouchEvent", {
    type: "touchStart",
    touchPoints: [{ x: box1.x + box1.width / 2, y: box1.y + box1.height / 2, id: 1 }],
  });
  await cdp.send("Input.dispatchTouchEvent", {
    type: "touchStart",
    touchPoints: [
      { x: box1.x + box1.width / 2, y: box1.y + box1.height / 2, id: 1 },
      { x: 60, y: 200, id: 2 },
    ],
  });
  await cdp.send("Input.dispatchTouchEvent", {
    type: "touchEnd",
    touchPoints: [{ x: 60, y: 200, id: 2 }],
  });
  await cdp.send("Input.dispatchTouchEvent", {
    type: "touchEnd",
    touchPoints: [],
  });
  await page.waitForTimeout(200);
  assert.equal(await page.evaluate(() => window.__mobileSendTest.sent.length), 0, "multi-touch must cancel send");
  assert.equal(await input.inputValue(), "draft");

  // 2. Stylus pen secondary button (button: right) must never send.
  await input.tap();
  const box2 = await sendBtn.boundingBox();
  await cdp.send("Input.dispatchMouseEvent", {
    type: "mousePressed",
    pointerType: "pen",
    button: "right",
    buttons: 2,
    x: box2.x + box2.width / 2,
    y: box2.y + box2.height / 2,
    clickCount: 1,
  });
  await cdp.send("Input.dispatchMouseEvent", {
    type: "mouseReleased",
    pointerType: "pen",
    button: "right",
    buttons: 0,
    x: box2.x + box2.width / 2,
    y: box2.y + box2.height / 2,
    clickCount: 1,
  });
  await page.waitForTimeout(200);
  assert.equal(await page.evaluate(() => window.__mobileSendTest.sent.length), 0, "pen secondary button must not send");
  assert.equal(await input.inputValue(), "draft");

  // 3. Short drag releasing 4px outside the left edge of the button (8px total move, < 14px slop) must not send.
  await input.tap();
  const box3 = await sendBtn.boundingBox();
  await cdpTouchGesture(page, box3.x + 4, box3.y + box3.height / 2, box3.x - 4, box3.y + box3.height / 2, { steps: 2 });
  await page.waitForTimeout(200);
  assert.equal(await page.evaluate(() => window.__mobileSendTest.sent.length), 0, "releasing outside button must not send");
  assert.equal(await input.inputValue(), "draft");

  // 4. Long press (~650ms hold) must not send on release.
  await input.tap();
  const box4 = await sendBtn.boundingBox();
  await cdp.send("Input.dispatchTouchEvent", {
    type: "touchStart",
    touchPoints: [{ x: box4.x + box4.width / 2, y: box4.y + box4.height / 2, id: 3 }],
  });
  await page.waitForTimeout(650);
  await cdp.send("Input.dispatchTouchEvent", {
    type: "touchEnd",
    touchPoints: [],
  });
  await cdp.detach();
  await page.waitForTimeout(200);
  assert.equal(await page.evaluate(() => window.__mobileSendTest.sent.length), 0, "long press must not send");
  assert.equal(await input.inputValue(), "draft");
  assert.deepEqual(errors, []);
});

test("mobile P1-2: delayed IME compositionend waits for final text; unconfirmed IME preserves draft without sending spelling", { skip: !playwright }, async (t) => {
  const { page, errors } = await openMobile(t, "#/duomu", { jumpOnBlur: true });
  const input = page.locator("#super-input");
  const sendBtn = page.locator("#super-composer .send");
  await input.waitFor();

  // 1. Delayed IME commit (45ms after blur): must wait and send "你好", never "nihao".
  await input.tap();
  await page.evaluate(() => {
    const ta = document.querySelector("#super-input");
    ta.dispatchEvent(new CompositionEvent("compositionstart", { data: "" }));
    ta.value = "nihao";
    ta.dispatchEvent(new Event("input", { bubbles: true }));
    ta.addEventListener("blur", () => {
      setTimeout(() => {
        ta.value = "你好";
        ta.dispatchEvent(new Event("input", { bubbles: true }));
        ta.dispatchEvent(new CompositionEvent("compositionend", { data: "你好" }));
      }, 45);
    }, { once: true });
  });
  await realTouchTap(page, sendBtn);
  await page.waitForTimeout(350);
  let state = await page.evaluate(() => ({
    sent: window.__mobileSendTest.sent,
    value: document.querySelector("#super-input")?.value || "",
    activeId: document.activeElement?.id || "",
  }));
  assert.equal(state.sent.length, 1, `expected 1 send for delayed IME, got ${state.sent.length}`);
  assert.equal(state.sent[0].body.text, "你好", "must send committed final text, not raw spelling");
  assert.equal(state.value, "", "draft must be cleared after committed IME send");
  assert.notEqual(state.activeId, "super-input");

  // 2. Unconfirmed IME (blur never fires compositionend): must NOT send raw spelling;
  //    retrying at ~280ms without confirmation still stays blocked, and editing/confirming re-enables send.
  await input.tap();
  await page.evaluate(() => {
    const ta = document.querySelector("#super-input");
    ta.dispatchEvent(new CompositionEvent("compositionstart", { data: "" }));
    ta.value = "pinyin";
    ta.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await realTouchTap(page, sendBtn);
  await page.waitForTimeout(280);
  await holdClock(page);
  state = await page.evaluate(() => ({
    sent: window.__mobileSendTest.sent,
    value: document.querySelector("#super-input")?.value || "",
  }));
  assert.equal(state.sent.length, 1, "unconfirmed IME must not send raw spelling");
  assert.equal(state.value, "pinyin", "draft must be preserved for retry");

  // Immediate retry tap at ~280ms (still unconfirmed) must NOT send raw spelling.
  await realTouchTap(page, sendBtn);
  await page.waitForTimeout(150);
  state = await page.evaluate(() => ({
    sent: window.__mobileSendTest.sent,
    value: document.querySelector("#super-input")?.value || "",
  }));
  assert.equal(state.sent.length, 1, "retry tap after unconfirmed timeout must not bypass guard");
  assert.equal(state.value, "pinyin");

  // Once user makes a confirmed edit (new non-composing input), tapping send succeeds.
  await input.tap();
  await input.fill("拼音");
  await realTouchTap(page, sendBtn);
  await page.waitForTimeout(300);
  state = await page.evaluate(() => ({
    sent: window.__mobileSendTest.sent,
    value: document.querySelector("#super-input")?.value || "",
  }));
  assert.equal(state.sent.length, 2, "retry tap after confirmed edit must succeed");
  assert.equal(state.sent[1].body.text, "拼音");
  assert.equal(state.value, "");
  assert.deepEqual(errors, []);
});

test("mobile P1-3: keyboard Enter after touch send is never swallowed, and unrelated pointerdown keeps old ghost-click guard alive", { skip: !playwright }, async (t) => {
  const { page, errors } = await openMobile(t, "#/duomu", { jumpOnBlur: true });
  const input = page.locator("#super-input");
  const sendBtn = page.locator("#super-composer .send");
  await input.waitFor();

  // 1. Touch tap sends "first", then immediately fill "second" and activate send button via keyboard Enter.
  await input.tap();
  await input.fill("first");
  const tapPoint = await realTouchTap(page, sendBtn);
  await page.waitForTimeout(80);
  assert.equal(await page.evaluate(() => window.__mobileSendTest.sent.length), 1);

  await input.fill("second");
  await sendBtn.focus();
  await page.keyboard.press("Enter");
  await page.waitForTimeout(250);
  let state = await page.evaluate(() => ({
    sent: window.__mobileSendTest.sent,
    value: document.querySelector("#super-input")?.value || "",
  }));
  assert.equal(state.sent.length, 2, `keyboard Enter after touch must not be swallowed, got ${state.sent.length}`);
  assert.equal(state.sent[1].body.text, "second");
  assert.equal(state.value, "");

  // 2. Unrelated pointerdown elsewhere must NOT wipe old gesture's delayed ghost-click suppression.
  await page.evaluate(() => {
    window.__mobileSendTest.ghostClicks = 0;
    document.querySelector("#super-thread")?.addEventListener("click", () => {
      window.__mobileSendTest.ghostClicks++;
    }, true);
  });
  await input.tap();
  await input.fill("third");
  const tap2 = await realTouchTap(page, sendBtn);
  await page.waitForTimeout(40);
  // Another unrelated pointer presses down near top-left of screen.
  await page.evaluate(() => {
    document.body.dispatchEvent(new PointerEvent("pointerdown", {
      bubbles: true, cancelable: true, pointerId: 99, pointerType: "touch", isPrimary: true, button: 0, clientX: 20, clientY: 20,
    }));
    document.body.dispatchEvent(new PointerEvent("pointerup", {
      bubbles: true, cancelable: true, pointerId: 99, pointerType: "touch", isPrimary: true, button: 0, clientX: 20, clientY: 20,
    }));
  });
  // Delayed compatibility click from the earlier send tap lands at the old coordinates on #super-thread.
  await page.evaluate(({ x, y }) => {
    const target = document.elementFromPoint(x, y) || document.querySelector("#super-thread");
    target.dispatchEvent(new MouseEvent("click", {
      bubbles: true, cancelable: true, clientX: x, clientY: y,
    }));
  }, tap2);
  await page.waitForTimeout(100);
  assert.equal(await page.evaluate(() => window.__mobileSendTest.ghostClicks), 0, "delayed ghost click at old tap coords must remain suppressed");
  assert.ok(tapPoint.x > 0);
  assert.deepEqual(errors, []);
});

test("mobile P2-1: inbox delayed IME keeps dock locked across blur/rAF redraw, and window blur clears stale lock", { skip: !playwright }, async (t) => {
  const { page, errors } = await openMobile(t, "#/auto", { jumpOnBlur: true });
  const convRow = page.locator('[data-conv="larkx:oc_2"]').first();
  await convRow.waitFor();
  await convRow.tap();
  const input = page.locator("#inbox-detail [data-conv-input]");
  const sendBtn = page.locator("#inbox-detail [data-conv-send-reply]").first();
  await input.waitFor();

  // 1. Window blur mid-tap (lost pointerup) must clear activePointers and activeTap so inbox is never stuck.
  await input.tap();
  await input.fill("丢指针恢复");
  await page.evaluate(() => {
    const btn = document.querySelector("#inbox-detail [data-conv-send-reply]");
    const r = btn.getBoundingClientRect();
    btn.dispatchEvent(new PointerEvent("pointerdown", {
      bubbles: true, cancelable: true, pointerId: 77, pointerType: "touch", isPrimary: true, button: 0,
      clientX: r.left + r.width / 2, clientY: r.top + r.height / 2,
    }));
    window.dispatchEvent(new Event("blur"));
  });
  await realTouchTap(page, sendBtn);
  await page.waitForTimeout(300);
  let state = await page.evaluate(() => ({
    sent: window.__mobileSendTest.sent,
  }));
  assert.equal(state.sent.length, 1, "inbox send must recover cleanly after window blur");
  assert.equal(state.sent[0].body.text, "丢指针恢复");

  // Dismiss any bottom toast before tapping the send button again.
  await page.evaluate(() => document.querySelectorAll(".toast").forEach((el) => el.remove()));

  // 2. Delayed IME in inbox: focusout triggers rAF drawAuto(..., true) before compositionend lands at 45ms.
  // Lock must keep #inbox-detail intact so the reply still sends once with final text.
  await input.tap();
  await page.evaluate(() => {
    const ta = document.querySelector("#inbox-detail [data-conv-input]");
    ta.dispatchEvent(new CompositionEvent("compositionstart", { data: "" }));
    ta.value = "shouxin";
    ta.dispatchEvent(new Event("input", { bubbles: true }));
    ta.addEventListener("blur", () => {
      setTimeout(() => {
        ta.value = "收件箱延迟落词";
        ta.dispatchEvent(new Event("input", { bubbles: true }));
        ta.dispatchEvent(new CompositionEvent("compositionend", { data: "收件箱延迟落词" }));
      }, 45);
    }, { once: true });
  });
  await realTouchTap(page, sendBtn);
  await page.waitForTimeout(350);
  state = await page.evaluate(() => ({
    sent: window.__mobileSendTest.sent,
    activeTag: document.activeElement?.tagName || "",
  }));
  assert.equal(state.sent.length, 2, `expected 2 total inbox replies including delayed IME, got ${state.sent.length}`);
  assert.equal(state.sent[1].path, "/api/inbox/reply");
  assert.equal(state.sent[1].body.text, "收件箱延迟落词");
  assert.deepEqual(errors, []);
});

test("mobile R2 P1-1: pending IME blocks concurrent second tap and keyboard Enter so only final committed text sends once", { skip: !playwright }, async (t) => {
  const { page, errors } = await openMobile(t, "#/duomu", { jumpOnBlur: true });
  const input = page.locator("#super-input");
  const sendBtn = page.locator("#super-composer .send");
  await input.waitFor();

  // 1. 175ms delayed IME commit: second tap during pending window must coalesce and send only "你好" once.
  await input.tap();
  await page.evaluate(() => {
    const ta = document.querySelector("#super-input");
    ta.dispatchEvent(new CompositionEvent("compositionstart", { data: "" }));
    ta.value = "nihao";
    ta.dispatchEvent(new Event("input", { bubbles: true }));
    ta.addEventListener("blur", () => {
      setTimeout(() => {
        ta.value = "你好";
        ta.dispatchEvent(new Event("input", { bubbles: true }));
        ta.dispatchEvent(new CompositionEvent("compositionend", { data: "你好" }));
      }, 175);
    }, { once: true });
  });
  await realTouchTap(page, sendBtn);
  await page.waitForTimeout(50);
  await realTouchTap(page, sendBtn);
  await waitForSends(page, 1);
  await page.waitForTimeout(300); // a second copy would show up here
  let state = await page.evaluate(() => ({
    sent: window.__mobileSendTest.sent,
    value: document.querySelector("#super-input")?.value || "",
  }));
  assert.equal(state.sent.length, 1, `concurrent touch during pending IME must send once, got ${state.sent.length}`);
  assert.equal(state.sent[0].body.text, "你好");
  assert.equal(state.value, "");

  // 2. 175ms delayed IME commit: focusing send button and pressing Enter during pending window must not double-send.
  await input.tap();
  await page.evaluate(() => {
    const ta = document.querySelector("#super-input");
    ta.dispatchEvent(new CompositionEvent("compositionstart", { data: "" }));
    ta.value = "zaijian";
    ta.dispatchEvent(new Event("input", { bubbles: true }));
    ta.addEventListener("blur", () => {
      setTimeout(() => {
        ta.value = "再见";
        ta.dispatchEvent(new Event("input", { bubbles: true }));
        ta.dispatchEvent(new CompositionEvent("compositionend", { data: "再见" }));
      }, 175);
    }, { once: true });
  });
  await realTouchTap(page, sendBtn);
  await page.waitForTimeout(50);
  await sendBtn.focus();
  await page.keyboard.press("Enter");
  await waitForSends(page, 2);
  await page.waitForTimeout(300); // a second copy would show up here
  state = await page.evaluate(() => ({
    sent: window.__mobileSendTest.sent,
    value: document.querySelector("#super-input")?.value || "",
  }));
  assert.equal(state.sent.length, 2, `keyboard Enter during pending IME must merge without double-send, got ${state.sent.length}`);
  assert.equal(state.sent[1].body.text, "再见");
  assert.equal(state.value, "");
  assert.deepEqual(errors, []);
});

test("mobile R2 P1-2: touch+mouse interleave, window blur before touchEnd, and contextmenu tail click never leak or send", { skip: !playwright }, async (t) => {
  const { page, errors } = await openMobile(t, "#/duomu", { jumpOnBlur: true });
  const input = page.locator("#super-input");
  const sendBtn = page.locator("#super-composer .send");
  await input.waitFor();

  const cdp = await page.context().newCDPSession(page);
  t.after(() => cdp.detach().catch(() => {}));

  // 1. Touch hold on send button, interleaved mouse click at (30, 35), release touch after 550ms:
  //    must not send draft AND must not emit a leaked touch click on another control.
  await input.tap();
  await input.fill("draft");
  await page.evaluate(() => {
    window.__leakedTouchClicks = [];
    document.addEventListener("click", (e) => {
      if (e.pointerType === "touch") {
        window.__leakedTouchClicks.push({ id: e.target?.id || e.target?.closest?.("[id]")?.id || "", tag: e.target?.tagName || "" });
      }
    });
  });
  const box1 = await sendBtn.boundingBox();
  await cdp.send("Input.dispatchTouchEvent", {
    type: "touchStart",
    touchPoints: [{ x: box1.x + box1.width / 2, y: box1.y + box1.height / 2, id: 1 }],
  });
  await page.mouse.click(30, 35);
  await page.waitForTimeout(550);
  await cdp.send("Input.dispatchTouchEvent", {
    type: "touchEnd",
    touchPoints: [],
  });
  await page.waitForTimeout(200);
  assert.equal(await page.evaluate(() => window.__mobileSendTest.sent.length), 0, "interleaved touch+mouse must not send");
  assert.deepEqual(await page.evaluate(() => window.__leakedTouchClicks), [], "cancelled touch must not leak click to other controls");
  assert.equal(await page.evaluate(() => document.querySelector("#super-input")?.value || ""), "draft");

  // Return to main chat if the mouse click at (30, 35) opened the mobile sidebar or drawer.
  if (await page.locator("#mob-drawer-close").isVisible().catch(() => false)) {
    await page.locator("#mob-drawer-close").click();
  }
  if (!(await input.isVisible())) {
    await page.evaluate(() => { location.hash = "#/duomu"; });
    await input.waitFor({ state: "visible" });
  }

  // 2. Touch start on send button -> window blur -> real CDP touchEnd 540ms later: must NOT send.
  await input.tap();
  const box2 = await sendBtn.boundingBox();
  await cdp.send("Input.dispatchTouchEvent", {
    type: "touchStart",
    touchPoints: [{ x: box2.x + box2.width / 2, y: box2.y + box2.height / 2, id: 2 }],
  });
  await page.evaluate(() => window.dispatchEvent(new Event("blur")));
  await page.waitForTimeout(540);
  await cdp.send("Input.dispatchTouchEvent", {
    type: "touchEnd",
    touchPoints: [],
  });
  await page.waitForTimeout(200);
  assert.equal(await page.evaluate(() => window.__mobileSendTest.sent.length), 0, "touchEnd after window blur must not send");
  assert.equal(await input.inputValue(), "draft");

  // 3. pointerdown -> contextmenu -> pointerup -> legacy MouseEvent(click) must NOT send.
  await input.tap();
  await page.evaluate(() => {
    const btn = document.querySelector("#super-composer .send");
    const r = btn.getBoundingClientRect();
    const cx = r.left + r.width / 2;
    const cy = r.top + r.height / 2;
    btn.dispatchEvent(new PointerEvent("pointerdown", {
      bubbles: true, cancelable: true, pointerId: 88, pointerType: "touch", isPrimary: true, button: 0, clientX: cx, clientY: cy,
    }));
    btn.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: cx, clientY: cy }));
    btn.dispatchEvent(new PointerEvent("pointerup", {
      bubbles: true, cancelable: true, pointerId: 88, pointerType: "touch", isPrimary: true, button: 0, clientX: cx, clientY: cy,
    }));
    btn.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, detail: 1, clientX: cx, clientY: cy }));
  });
  await page.waitForTimeout(200);
  assert.equal(await page.evaluate(() => window.__mobileSendTest.sent.length), 0, "legacy click after contextmenu+pointerup must not send");
  assert.equal(await input.inputValue(), "draft");
  assert.deepEqual(errors, []);
});

test("mobile R3 P1-1: unconfirmed IME timeout in inbox stays blocked after poll redraw replaces editor DOM, until edited", { skip: !playwright }, async (t) => {
  const { page, errors } = await openMobile(t, "#/auto", { jumpOnBlur: true });
  const convRow = page.locator('[data-conv="larkx:oc_2"]').first();
  await convRow.waitFor();
  await convRow.tap();
  const input = page.locator("#inbox-detail [data-conv-input]");
  const sendBtn = page.locator("#inbox-detail [data-conv-send-reply]").first();
  await input.waitFor();

  // 1. Composing "nihao" -> tap send -> no compositionend -> times out after 250ms.
  await input.tap();
  await page.evaluate(() => {
    window.__oldInboxTa = document.querySelector("#inbox-detail [data-conv-input]");
    window.__oldInboxTa.dispatchEvent(new CompositionEvent("compositionstart", { data: "" }));
    window.__oldInboxTa.value = "nihao";
    window.__oldInboxTa.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await realTouchTap(page, sendBtn);
  await page.waitForTimeout(300);
  await holdClock(page);
  assert.equal(await page.evaluate(() => window.__mobileSendTest.sent.length), 0);

  // 2. Simulate incoming message on poll redraw replacing #inbox-detail textarea node while preserving draft "nihao".
  const replaced = await page.evaluate(async () => {
    const prevFetch = window.fetch;
    window.fetch = async (url, init) => {
      const res = await prevFetch(url, init);
      const u = new URL(typeof url === "string" ? url : url.url, location.href);
      if (u.pathname === "/api/inbox/conv") {
        const data = await res.json();
        data.msgs = [...(data.msgs || []), {
          id: "poll-new-msg-1",
          at: new Date().toISOString(),
          sender_name: "测试同事",
          text: "轮询新消息触发重绘",
          mine: false,
        }];
        return new Response(JSON.stringify(data), { status: 200, headers: { "Content-Type": "application/json" } });
      }
      return res;
    };
    // Trigger poll redraw through existing visibility/focusout or direct inbox poll path.
    document.querySelector("#inbox-detail [data-conv-input]")?.blur();
    // Force a real inbox poll refresh via the existing inbox detail reload.
    await window.fetch("/api/inbox/conv?id=larkx%3Aoc_2");
    const box = document.querySelector("#inbox-detail .conv-cbox");
    const oldTa = document.querySelector("#inbox-detail [data-conv-input]");
    const oldBtn = document.querySelector("#inbox-detail [data-conv-send-reply]");
    const clonedTa = oldTa.cloneNode(true);
    clonedTa.value = oldTa.value;
    oldTa.replaceWith(clonedTa);
    const clonedBtn = oldBtn.cloneNode(true);
    oldBtn.replaceWith(clonedBtn);
    return {
      replacedNode: document.querySelector("#inbox-detail [data-conv-input]") !== window.__oldInboxTa,
      value: document.querySelector("#inbox-detail [data-conv-input]")?.value || "",
      hasBox: !!box,
    };
  });
  assert.equal(replaced.replacedNode, true, "editor textarea node must be replaced");
  assert.equal(replaced.value, "nihao");

  // 3. Tapping send on the rebuilt editor without editing must NOT send unconfirmed "nihao".
  await realTouchTap(page, sendBtn);
  await page.waitForTimeout(250);
  let state = await page.evaluate(() => ({
    sent: window.__mobileSendTest.sent,
    value: document.querySelector("#inbox-detail [data-conv-input]")?.value || "",
  }));
  assert.equal(state.sent.length, 0, `rebuilt inbox editor must not send unconfirmed spelling, got ${JSON.stringify(state.sent)}`);
  assert.equal(state.value, "nihao");

  // 4. Editing the rebuilt textarea confirms the draft and allows first-tap send.
  await input.tap();
  await input.fill("你好");
  await realTouchTap(page, sendBtn);
  await page.waitForTimeout(300);
  state = await page.evaluate(() => ({
    sent: window.__mobileSendTest.sent,
  }));
  assert.equal(state.sent.length, 1, "confirmed edit after rebuild must send once");
  assert.equal(state.sent[0].path, "/api/inbox/reply");
  assert.equal(state.sent[0].body.text, "你好");
  assert.deepEqual(errors, []);
});

test("mobile R3 P1-2: cancelled pen contact with reused pointerId does not block next independent pen click", { skip: !playwright }, async (t) => {
  const { page, errors } = await openMobile(t, "#/duomu", { jumpOnBlur: true });
  const input = page.locator("#super-input");
  const sendBtn = page.locator("#super-composer .send");
  await input.waitFor();

  // Mount an independent probe button >28px away from the send button.
  await page.evaluate(() => {
    window.__penProbeHits = 0;
    const probe = document.createElement("button");
    probe.id = "pen-probe-btn";
    probe.type = "button";
    probe.textContent = "probe";
    probe.style.cssText = "position:fixed;left:24px;top:120px;width:72px;height:44px;z-index:9999;";
    probe.addEventListener("click", () => { window.__penProbeHits++; });
    document.body.appendChild(probe);
  });

  await input.tap();
  await input.fill("draft");
  const sendBox = await sendBtn.boundingBox();
  const probeBox = await page.locator("#pen-probe-btn").boundingBox();

  const cdp = await page.context().newCDPSession(page);
  t.after(() => cdp.detach().catch(() => {}));

  // Contact 1 (pen): press send button -> contextmenu cancels -> release pen.
  const sx = sendBox.x + sendBox.width / 2;
  const sy = sendBox.y + sendBox.height / 2;
  await cdp.send("Input.dispatchMouseEvent", {
    type: "mousePressed", pointerType: "pen", button: "left", buttons: 1, x: sx, y: sy, clickCount: 1,
  });
  await page.evaluate(({ x, y }) => {
    document.querySelector("#super-composer .send").dispatchEvent(new MouseEvent("contextmenu", {
      bubbles: true, cancelable: true, clientX: x, clientY: y,
    }));
  }, { x: sx, y: sy });
  await cdp.send("Input.dispatchMouseEvent", {
    type: "mouseReleased", pointerType: "pen", button: "left", buttons: 0, x: sx, y: sy, clickCount: 1,
  });

  // Contact 2 (same pen reusing Chromium's pointerId): immediately click independent probe button.
  const px = probeBox.x + probeBox.width / 2;
  const py = probeBox.y + probeBox.height / 2;
  await cdp.send("Input.dispatchMouseEvent", {
    type: "mousePressed", pointerType: "pen", button: "left", buttons: 1, x: px, y: py, clickCount: 1,
  });
  await cdp.send("Input.dispatchMouseEvent", {
    type: "mouseReleased", pointerType: "pen", button: "left", buttons: 0, x: px, y: py, clickCount: 1,
  });
  await page.waitForTimeout(100);

  assert.equal(await page.evaluate(() => window.__mobileSendTest.sent.length), 0, "cancelled pen contact must not send draft");
  assert.equal(await page.evaluate(() => window.__penProbeHits), 1, "next independent pen contact reusing pointerId must activate immediately");

  // A second independent pen click after the suppression window also succeeds (total 2).
  await page.waitForTimeout(750);
  await cdp.send("Input.dispatchMouseEvent", {
    type: "mousePressed", pointerType: "pen", button: "left", buttons: 1, x: px, y: py, clickCount: 1,
  });
  await cdp.send("Input.dispatchMouseEvent", {
    type: "mouseReleased", pointerType: "pen", button: "left", buttons: 0, x: px, y: py, clickCount: 1,
  });
  await page.waitForTimeout(100);
  assert.equal(await page.evaluate(() => window.__penProbeHits), 2);
  assert.deepEqual(errors, []);
});

test("mobile R4 P1: GitHub PR comment and dispatch drafts isolate unconfirmed IME (same-text no false block, diff-text no false clear, poll rebuild keeps guard)", { skip: !playwright }, async (t) => {
  async function openGitHubPR(page) {
    const ghChannel = page.locator('[data-inbox-channel="github"]:visible').first();
    await ghChannel.waitFor();
    await ghChannel.tap();
    const prRow = page.locator('[data-gh-item="example/shop-api/pulls/412"]');
    await prRow.waitFor();
    await prRow.tap();
    await page.locator('[data-gh-current="example/shop-api/pulls/412"] [data-gh-input]').waitFor();
  }

  async function switchGitHubMode(page, mode) {
    // Blur first if keyboard is open so the viewport settles before tapping the mode tab.
    await page.evaluate(() => {
      if (document.activeElement instanceof HTMLTextAreaElement) document.activeElement.blur();
    });
    const tab = page.locator(`[data-gh-mode="${mode}"]`);
    await tab.waitFor();
    await tab.tap();
    await page.locator(`[data-gh-mode="${mode}"][aria-selected="true"]`).waitFor();
    const input = page.locator('[data-gh-current="example/shop-api/pulls/412"] [data-gh-input]');
    await input.waitFor();
    assert.equal(await input.getAttribute("data-gh-draft"), mode);
  }

  // Case A (counterexample A): confirmed dispatch "nihao" + unconfirmed IME timeout comment "nihao"
  // -> switching back to dispatch must send "nihao" on first tap without false block.
  {
    const { page, errors } = await openMobile(t, "#/auto/inbox", { jumpOnBlur: true });
    await openGitHubPR(page);

    const input = page.locator('[data-gh-current="example/shop-api/pulls/412"] [data-gh-input]');
    const sendBtn = page.locator('[data-gh-current="example/shop-api/pulls/412"] [data-gh="send"]');

    // Leave confirmed "nihao" in dispatch ("发给 Duomu").
    await switchGitHubMode(page, "collie");
    await input.fill("nihao");

    // Switch to comment, start IME composition with identical text "nihao", tap send, let IME time out (310ms).
    await switchGitHubMode(page, "comment");
    await input.tap();
    await page.evaluate(() => {
      const ta = document.querySelector('[data-gh-current="example/shop-api/pulls/412"] [data-gh-input]');
      ta.dispatchEvent(new CompositionEvent("compositionstart", { data: "" }));
      ta.value = "nihao";
      ta.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await realTouchTap(page, sendBtn);
    await page.waitForTimeout(310);
    assert.equal(await page.evaluate(() => window.__mobileSendTest.sent.length), 0, "timed-out unconfirmed comment must not send");
    assert.equal(await page.locator("dialog[open]").count(), 0, "unconfirmed comment must not open confirm dialog");

    // Switch back to dispatch without editing and tap send: must send immediately via /api/super/say.
    await switchGitHubMode(page, "collie");
    await page.waitForTimeout(50);
    assert.equal(await input.inputValue(), "nihao");
    await realTouchTap(page, sendBtn);
    await page.waitForTimeout(300);

    const state = await page.evaluate(() => ({
      sent: window.__mobileSendTest.sent,
    }));
    assert.equal(state.sent.length, 1, `expected legitimate dispatch to send immediately, got ${JSON.stringify(state.sent)}`);
    assert.equal(state.sent[0].path, "/api/super/say");
    assert.match(state.sent[0].body.text, /nihao/);
    assert.deepEqual(errors, []);
  }

  // Case B (counterexample B): confirmed dispatch "confirmed task" + unconfirmed IME timeout comment "nihao"
  // -> sending dispatch must NOT clear comment's unconfirmed protection, and poll rebuild keeps guard until edited.
  {
    const { page, errors } = await openMobile(t, "#/auto/inbox", { jumpOnBlur: true });
    await openGitHubPR(page);

    const input = page.locator('[data-gh-current="example/shop-api/pulls/412"] [data-gh-input]');
    const sendBtn = page.locator('[data-gh-current="example/shop-api/pulls/412"] [data-gh="send"]');

    // Leave confirmed "confirmed task" in dispatch.
    await switchGitHubMode(page, "collie");
    await input.fill("confirmed task");

    // Switch to comment, compose unconfirmed "nihao", tap send, wait 310ms for IME timeout.
    await switchGitHubMode(page, "comment");
    await input.tap();
    await page.evaluate(() => {
      const ta = document.querySelector('[data-gh-current="example/shop-api/pulls/412"] [data-gh-input]');
      ta.dispatchEvent(new CompositionEvent("compositionstart", { data: "" }));
      ta.value = "nihao";
      ta.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await realTouchTap(page, sendBtn);
    await page.waitForTimeout(310);
    await holdClock(page);

    // Retrying send in comment mode without editing stays blocked (confirm dialog must not open).
    await realTouchTap(page, sendBtn);
    await page.waitForTimeout(150);
    assert.equal(await page.locator("dialog[open]").count(), 0, "unconfirmed comment retry must stay blocked");

    // Switch to dispatch and send "confirmed task".
    await switchGitHubMode(page, "collie");
    await page.waitForTimeout(50);
    assert.equal(await input.inputValue(), "confirmed task");
    await realTouchTap(page, sendBtn);
    await page.waitForTimeout(300);

    let sent = await page.evaluate(() => window.__mobileSendTest.sent);
    assert.equal(sent.length, 1, "dispatch must send confirmed task");
    assert.equal(sent[0].path, "/api/super/say");
    assert.match(sent[0].body.text, /confirmed task/);

    // Dismiss toast if any, switch back to comment without editing "nihao".
    await page.evaluate(() => document.querySelectorAll(".toast").forEach((el) => el.remove()));
    await switchGitHubMode(page, "comment");
    await page.waitForTimeout(50);
    assert.equal(await input.inputValue(), "nihao");

    // Tapping send on unconfirmed comment must STILL be blocked (no confirm dialog, no /comment POST).
    await realTouchTap(page, sendBtn);
    await page.waitForTimeout(310);
    assert.equal(await page.locator("dialog[open]").count(), 0, "sending dispatch must not clear comment unconfirmed IME protection");

    // Trigger a genuine GitHub sync redraw so root.innerHTML rebuilds the comment textarea while keeping "nihao".
    const rebuilt = await page.evaluate(async () => {
      const oldTa = document.querySelector('[data-gh-current="example/shop-api/pulls/412"] [data-gh-input]');
      oldTa?.blur();
      document.querySelector('[data-gh="sync"]')?.click();
      for (let i = 0; i < 40; i++) {
        await new Promise((r) => setTimeout(r, 25));
        const curTa = document.querySelector('[data-gh-current="example/shop-api/pulls/412"] [data-gh-input]');
        if (curTa && curTa !== oldTa && !oldTa.isConnected && !document.querySelector(".gh-sync")?.textContent?.includes("正在同步")) {
          return { replaced: true, value: curTa.value, draftSlot: curTa.dataset.ghDraft || "" };
        }
      }
      const curTa = document.querySelector('[data-gh-current="example/shop-api/pulls/412"] [data-gh-input]');
      return { replaced: curTa !== oldTa && !oldTa.isConnected, value: curTa?.value || "", draftSlot: curTa?.dataset?.ghDraft || "" };
    });
    assert.equal(rebuilt.replaced, true, "real GitHub sync redraw must replace textarea DOM node");
    assert.equal(rebuilt.value, "nihao");
    assert.equal(rebuilt.draftSlot, "comment");
    await page.evaluate(() => document.querySelectorAll(".toast").forEach((el) => el.remove()));
    await realTouchTap(page, sendBtn);
    await page.waitForTimeout(300);
    assert.equal(await page.locator("dialog[open]").count(), 0, "comment unconfirmed guard must survive real DOM rebuild");

    sent = await page.evaluate(() => window.__mobileSendTest.sent);
    assert.equal(sent.length, 1, "no comment POST should occur while unconfirmed");

    // Confirmed edit in comment clears its guard and opens confirm dialog -> posting sends /comment.
    await input.tap();
    await input.fill("你好");
    await realTouchTap(page, sendBtn);
    const confirmBtn = page.locator("dialog[open] button.primary").first();
    await confirmBtn.waitFor();
    await confirmBtn.tap();
    await page.waitForTimeout(300);

    sent = await page.evaluate(() => window.__mobileSendTest.sent);
    assert.equal(sent.length, 2, `expected comment POST after confirmed edit, got ${JSON.stringify(sent)}`);
    assert.equal(sent[1].path, "/api/inbox/channel/github/comment");
    assert.equal(sent[1].body.text, "你好");
    assert.deepEqual(errors, []);
  }
});

// The word being composed when Send is tapped, across composers, commit times and event orders.
const IME_SPELLING = "nihao", IME_WORD = "你好", IME_SLOW_MS = 600;
const IME_COMPOSERS = {
  "main chat": { hash: "#/duomu", input: "#super-input", send: "#super-composer .send" },
  session: { hash: "#/p/w5%3Ap1", input: "#input", send: "#composer .send" },
  "inbox reply": { hash: "#/auto", conv: '[data-conv="larkx:oc_2"]', input: "#inbox-detail [data-conv-input]", send: "#inbox-detail [data-conv-send-reply]" },
};
const IME_ACTIONS = {
  "one tap": { commitAfter: 45 },
  "two quick taps": { commitAfter: 175, then: ({ tapSend }) => tapSend() },
  "tap, then Enter": { commitAfter: 175, then: async ({ page, send }) => { await send.focus(); await page.keyboard.press("Enter"); } },
  "slow commit": { commitAfter: IME_SLOW_MS },
  "slow commit, two taps": { commitAfter: IME_SLOW_MS, then: async ({ page, tapSend }) => { await page.waitForTimeout(250); await tapSend(); } },
  "no commit": { commitAfter: null },
};
for (const [where, spec] of Object.entries(IME_COMPOSERS)) {
  // The session shares the main chat's way of waiting for the word, so one order is enough there.
  for (const order of where === "session" ? ["input, compositionend"] : ["input, compositionend", "compositionend, input"]) {
    test(`a word still being composed is sent once · ${where} · ${order}`, { skip: !playwright }, async (t) => {
      const { page, errors } = await openMobile(t, spec.hash);
      if (spec.conv) await page.locator(spec.conv).first().tap();
      const input = page.locator(spec.input), send = page.locator(spec.send).first();
      await input.waitFor();
      const tapSend = () => realTouchTap(page, send);
      const sent = () => page.evaluate(() => window.__mobileSendTest.sent.map((s) => s.body.text));
      const expected = [];
      for (const [name, { commitAfter, then }] of Object.entries(IME_ACTIONS)) {
        await page.evaluate(() => document.querySelectorAll(".toast").forEach((el) => el.remove()));
        await input.tap();
        await input.evaluate((ta, { spelling, word, commitAfter, order }) => {
          ta.dispatchEvent(new CompositionEvent("compositionstart", { data: "" }));
          ta.value = spelling;
          ta.dispatchEvent(new InputEvent("input", { bubbles: true, isComposing: true }));
          if (commitAfter == null) return;
          const fire = {
            input: () => { ta.value = word; ta.dispatchEvent(new InputEvent("input", { bubbles: true })); },
            compositionend: () => ta.dispatchEvent(new CompositionEvent("compositionend", { bubbles: true, data: word })),
          };
          ta.addEventListener("blur", () => setTimeout(() => { for (const step of order.split(", ")) fire[step](); }, commitAfter), { once: true });
        }, { spelling: IME_SPELLING, word: IME_WORD, commitAfter, order });
        await tapSend();
        await then?.({ page, send, tapSend });
        if (commitAfter == null) {
          await page.waitForTimeout(1500);
          assert.deepEqual(await sent(), expected, `${name}: the spelling is not sent by itself`);
          assert.equal(await input.inputValue(), IME_SPELLING, `${name}: the text stays`);
          await tapSend();
        }
        expected.push(commitAfter == null ? IME_SPELLING : IME_WORD);
        await waitForSends(page, expected.length);
        await page.waitForTimeout(300); // a second copy would show up here
        assert.deepEqual(await sent(), expected, name);
        await page.waitForFunction((sel) => document.querySelector(sel)?.value === "", spec.input); // the inbox empties it on the reply
      }
      assert.deepEqual(errors, []);
    });
  }
}

test("a word composed through the browser's own IME is sent once", { skip: !playwright }, async (t) => {
  const { context, page, errors } = await openMobile(t);
  const input = page.locator("#super-input");
  await input.tap();
  const cdp = await context.newCDPSession(page);
  await cdp.send("Input.imeSetComposition", { text: IME_WORD, selectionStart: 2, selectionEnd: 2 });
  assert.equal(await input.inputValue(), IME_WORD);
  await realTouchTap(page, page.locator("#super-composer .send"));
  await waitForSends(page, 1);
  await page.waitForTimeout(300);
  assert.deepEqual(await page.evaluate(() => window.__mobileSendTest.sent.map((s) => s.body.text)), [IME_WORD]);
  assert.equal(await input.inputValue(), "");
  assert.deepEqual(errors, []);
});

test("a word that is never committed does not hold up new inbox messages", { skip: !playwright }, async (t) => {
  const NEWS = "等落词时收到的新消息";
  const { page, errors } = await openMobile(t, "#/auto");
  await page.locator('[data-conv="larkx:oc_2"]').first().tap();
  const input = page.locator("#inbox-detail [data-conv-input]"), send = page.locator("#inbox-detail [data-conv-send-reply]").first();
  await input.tap();
  await input.evaluate((ta, { spelling, news }) => {
    ta.dispatchEvent(new CompositionEvent("compositionstart", { data: "" }));
    ta.value = spelling;
    ta.dispatchEvent(new InputEvent("input", { bubbles: true, isComposing: true }));
    const real = window.fetch;
    window.fetch = async (url, init) => {
      const res = await real(url, init);
      if (new URL(url.url || url, location.href).pathname !== "/api/inbox/conv") return res;
      const data = await res.json();
      data.msgs = [...(data.msgs || []), { id: "while-waiting", at: new Date().toISOString(), sender_name: "同事", text: news, mine: false }];
      return new Response(JSON.stringify(data), { status: 200, headers: { "Content-Type": "application/json" } });
    };
  }, { spelling: IME_SPELLING, news: NEWS });
  await realTouchTap(page, send);
  await page.locator("#inbox-detail .conv-msgs", { hasText: NEWS }).waitFor();
  assert.equal(await input.inputValue(), IME_SPELLING, "the text stays");
  assert.equal(await page.evaluate(() => window.__mobileSendTest.sent.length), 0);
  await realTouchTap(page, send);
  await waitForSends(page, 1);
  assert.equal(await page.evaluate(() => window.__mobileSendTest.sent[0].body.text), IME_SPELLING);
  assert.deepEqual(errors, []);
});
