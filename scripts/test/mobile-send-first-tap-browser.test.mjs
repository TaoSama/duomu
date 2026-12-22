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
      if (method === "POST" && /^\/api\/(super\/say|super\/aside|panes\/[^/]+\/submit|external\/[^/]+\/send|inbox\/reply|wb\/asks)$/.test(url.pathname)) {
        let body = null;
        try { body = init?.body ? JSON.parse(init.body) : null; } catch {}
        window.__mobileSendTest.sent.push({ path: url.pathname, body, at: performance.now() });
      }
      return prev(input, init);
    };
  });
}

async function openMobile(t, hash = "#/collie", simOpts = {}) {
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
  const { page, errors } = await openMobile(t, "#/collie", { jumpOnBlur: true });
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
  const { page, errors } = await openMobile(t, "#/collie", { jumpOnBlur: false });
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
  const { page, errors } = await openMobile(t, "#/collie", { jumpOnBlur: true });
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
  const { page, errors } = await openMobile(t, "#/collie", { jumpOnBlur: true });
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
  const { page, errors } = await openMobile(t, "#/collie", { jumpOnBlur: true });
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
  await page.goto("http://collie-test.local/?clean#/collie", { waitUntil: "networkidle" });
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
