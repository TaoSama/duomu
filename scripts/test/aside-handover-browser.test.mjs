// Browser/CDP regressions for the side chat and the handover preview step.
// Skipped unless COLLIE_TEST_CDP is set; COLLIE_TEST_PLAYWRIGHT locates the
// Playwright install. The page is the built docs/demo tree, whose fake fetch
// answers /api/super/aside, /api/handover/preview and /api/handover/switch.
//
// COLLIE_TEST_CDP=http://127.0.0.1:10006 \
// COLLIE_TEST_PLAYWRIGHT=/path/to/node_modules/playwright \
//   node --test scripts/test/aside-handover-browser.test.mjs
import { after, before, test } from "node:test";
import assert from "node:assert/strict";
import { cdpEndpoint, connectBrowser, openDemoPage } from "./activity-log-browser-harness.mjs";
import { measureTouchHit } from "./touch-hit-helper.mjs";

const skip = !cdpEndpoint;
let browser;
before(async () => {
  if (cdpEndpoint) browser = await connectBrowser();
});
after(async () => {
  if (browser) await browser.close();
});

// Drags across the first line of a message, like a human selecting text.
// A thread still streaming in can redraw under the drag, so try a few times.
async function selectIn(page, message) {
  for (let attempt = 0; ; attempt++) {
    await message.evaluate((el) => el.scrollIntoView({ block: "center" }));
    await page.waitForTimeout(400);
    const box = await message.locator("p").first().boundingBox();
    await page.mouse.move(box.x + 4, box.y + 6);
    await page.mouse.down();
    await page.mouse.move(box.x + box.width * 0.6, box.y + 6, { steps: 8 });
    await page.mouse.up();
    try {
      await page.waitForSelector(".chat-quote-bar:not([hidden]) [data-aside]", { timeout: 2000 });
      await page.waitForTimeout(150);
      if (await page.isVisible(".chat-quote-bar [data-aside]")) return;
    } catch (err) {
      if (attempt >= 2) throw err;
    }
  }
}

async function askAside(page, question) {
  await page.click(".chat-quote-bar [data-aside]");
  await page.waitForSelector("dialog.aside-sheet[open]");
  await sendAside(page, question);
}

async function sendAside(page, question) {
  await page.fill("dialog.aside-sheet textarea", question);
  await page.click("dialog.aside-sheet .send");
  await page.waitForSelector("dialog.aside-sheet [data-aside-carry]", { timeout: 10000 });
}

test("desktop: the side chat docks beside the main chat and carries back as a quote", { skip }, async () => {
  const { context, page } = await openDemoPage(browser, { width: 1440, height: 960, hash: "#/duomu" });
  try {
    await page.waitForSelector("#super-thread .msg.assistant .chat-quote-body");
    await selectIn(page, page.locator("#super-thread .msg.assistant", { hasText: "结论：分页重复" }));
    const labels = await page.$$eval(".chat-quote-bar button", (bs) => bs.filter((b) => !b.hasAttribute("data-prompt-button")).map((b) => b.textContent.trim()));
    assert.equal(labels.at(-1), "侧边聊天", "the side chat sits last in the bar");
    await askAside(page, "这段是什么意思？");
    const docked = await page.evaluate(() => {
      const r = document.querySelector("dialog.aside-sheet").getBoundingClientRect();
      return { body: document.body.classList.contains("aside-docked"), right: r.right, width: r.width, modal: document.querySelector("dialog.aside-sheet").matches(":modal") };
    });
    assert.deepEqual(docked, { body: true, right: 1428, width: 400, modal: false });
    const log = await page.textContent("dialog.aside-sheet .aside-log");
    assert.match(log, /这段是什么意思/);
    assert.match(log, /只读回答/);
    await page.click("dialog.aside-sheet [data-aside-carry]");
    await page.waitForFunction(() => !document.querySelector("dialog.aside-sheet"));
    const after = await page.evaluate(() => ({
      docked: document.body.classList.contains("aside-docked"),
      reply: document.querySelector("#super-composer")?.textContent || "",
      resume: !document.querySelector("#v-duomu [data-aside-resume]").hidden,
    }));
    assert.equal(after.docked, false);
    assert.match(after.reply, /侧边聊天/);
    assert.equal(after.resume, true, "the header offers to continue the side chat");
    await page.click("#v-duomu [data-aside-resume]");
    await page.waitForSelector("dialog.aside-sheet[open] [data-aside-carry]");
  } finally {
    await context.close();
  }
});

test("a mid-width window: the side chat is modal, then docks once the window widens", { skip }, async () => {
  const { context, page } = await openDemoPage(browser, { width: 840, height: 900, hash: "#/duomu" });
  try {
    await page.waitForSelector("#super-thread .msg.assistant .chat-quote-body");
    await selectIn(page, page.locator("#super-thread .msg.assistant", { hasText: "结论：分页重复" }));
    await page.click(".chat-quote-bar [data-aside]");
    await page.waitForSelector("dialog.aside-sheet[open]");
    const state = () => page.evaluate(() => ({
      modal: document.querySelector("dialog.aside-sheet[open]").matches(":modal"),
      docked: document.body.classList.contains("aside-docked"),
      composer: Math.round(document.querySelector("#super-composer").getBoundingClientRect().width),
    }));
    const narrow = await state();
    assert.equal(narrow.modal, true, "too little room beside the chat: the side chat floats over it");
    assert.equal(narrow.docked, false);
    assert.ok(narrow.composer >= 560, `the main composer keeps its width (${narrow.composer})`);
    await page.setViewportSize({ width: 1440, height: 900 });
    await page.waitForFunction(() => document.body.classList.contains("aside-docked"));
    assert.equal((await state()).modal, false, "a wide window docks the same side chat");
  } finally {
    await context.close();
  }
});

test("mobile: the side chat is a bottom sheet with 44px targets", { skip }, async () => {
  const { context, page } = await openDemoPage(browser, { width: 390, height: 844, mobile: true, hash: "#/duomu" });
  try {
    await page.waitForSelector("#super-thread .msg.assistant .chat-quote-body");
    await page.evaluate(() => {
      const body = [...document.querySelectorAll("#super-thread .msg.assistant .chat-quote-body p")].find((p) => p.textContent.includes("结论：分页重复"));
      body.scrollIntoView({ block: "center" });
      const range = document.createRange();
      range.selectNodeContents(body);
      getSelection().removeAllRanges();
      getSelection().addRange(range);
    });
    await page.waitForSelector(".chat-quote-bar:not([hidden]) [data-aside]");
    await page.tap(".chat-quote-bar [data-aside]");
    await page.waitForSelector("dialog.aside-sheet[open]");
    const info = await page.evaluate((fnSrc) => {
      const measure = eval("(" + fnSrc + ")");
      const d = document.querySelector("dialog.aside-sheet");
      const r = d.getBoundingClientRect();
      const close = measure(d.querySelector("[data-aside-close]"));
      return { modal: d.matches(":modal"), width: r.width, bottom: Math.round(r.bottom), close, overflow: document.documentElement.scrollWidth - innerWidth };
    }, measureTouchHit.toString());
    assert.equal(info.modal, true);
    assert.equal(info.width, 390);
    assert.ok(info.bottom >= 843, `sheet hugs the bottom (${info.bottom})`);
    assert.equal(info.close.h, 32);
    assert.ok(info.close.hitH >= 44 && !info.close.clipped, `close touch hit >= 44px: ${JSON.stringify(info.close)}`);
    assert.ok(info.overflow <= 1);
  } finally {
    await context.close();
  }
});

test("a pane side chat folds away on leaving and carries into that pane's composer", { skip }, async () => {
  const { context, page } = await openDemoPage(browser, { width: 1440, height: 960, hash: `#/p/${encodeURIComponent("w6:p1@macbook")}` });
  try {
    await page.waitForSelector("#thread .msg.assistant p", { timeout: 20000 });
    await selectIn(page, page.locator("#thread .msg.assistant").filter({ has: page.locator("p") }).first());
    await askAside(page, "换个说法？");
    assert.match(await page.textContent("dialog.aside-sheet [data-aside-carry]"), /带回对话/);
    await page.click("dialog.aside-sheet [data-aside-carry]");
    await page.waitForFunction(() => !document.querySelector("dialog.aside-sheet"));
    assert.match(await page.evaluate(() => document.querySelector("#detail form")?.textContent || ""), /侧边聊天/);
    await page.click("#detail [data-aside-resume]");
    await page.waitForSelector("dialog.aside-sheet[open]");
    await page.evaluate(() => { location.hash = "#/duomu"; });
    await page.waitForFunction(() => !document.querySelector("dialog.aside-sheet"));
    assert.equal(await page.evaluate(() => document.querySelector("#v-duomu [data-aside-resume]").hidden), true,
      "another session does not show this pane's side chat");
  } finally {
    await context.close();
  }
});

async function openPreview(page, id, beforeNext = async () => {}) {
  await page.goto(`http://collie-test.local/?clean#/p/${encodeURIComponent(id)}`, { waitUntil: "networkidle" });
  await page.waitForSelector("#detail:not([hidden])", { timeout: 20000 });
  await page.waitForFunction(() => document.querySelector("#more-menu [data-handover-open]")?.hidden === false, null, { timeout: 10000 });
  await page.click('[data-menu="more-menu"]');
  await page.click("#more-menu [data-handover-open='pane']");
  await page.waitForSelector("#router-picker-go:not([disabled])", { timeout: 15000 });
  assert.equal(await page.textContent("#router-picker-go"), "下一步");
  await beforeNext();
  await page.click("#router-picker-go");
  await page.waitForSelector("#router-picker[data-handover-step='2'] [data-chars]", { timeout: 15000 });
}

test("handover preview: edit, keep turns, block an empty selection and go back", { skip }, async () => {
  const { context, page } = await openDemoPage(browser, { width: 1440, height: 960, hash: "#/duomu" });
  try {
    await openPreview(page, "w6:p1@macbook");
    const step2 = await page.evaluate(() => ({
      title: document.querySelector("#router-picker-title").textContent,
      go: document.querySelector("#router-picker-go").textContent,
      back: document.querySelector("#router-picker .sheet-foot [data-handover-back]")?.textContent,
      turns: document.querySelectorAll(".handover-turns input").length,
      count: document.querySelector("[data-turn-count]").textContent,
    }));
    assert.equal(step2.title, "确认交接内容");
    assert.equal(step2.go, "交接并切换");
    assert.equal(step2.back, "上一步");
    assert.ok(step2.turns > 0);
    assert.equal(step2.count, `近期对话 · ${step2.turns}/${step2.turns}`);

    await page.click("[data-turn-all]");
    await page.fill("textarea[name='handover_goal']", "");
    assert.equal(await page.isDisabled("#router-picker-go"), true, "nothing kept, nothing to send");
    await page.locator(".handover-turns input").last().check();
    assert.equal(await page.isDisabled("#router-picker-go"), false);
    await page.fill("textarea[name='handover_goal']", "只修分页");

    await page.click("#router-picker [data-handover-back]");
    assert.equal(await page.textContent("#router-picker-go"), "下一步");
    await page.click("#router-picker-go");
    assert.equal(await page.inputValue("textarea[name='handover_goal']"), "只修分页", "going back keeps the edits");

    await page.click("#router-picker-go");
    await page.waitForFunction(() => /#\/p\/h/.test(location.hash), null, { timeout: 20000 });
    const rec = await page.evaluate(() => window.__duomuHandoverCalls.at(-1));
    assert.equal(rec.selection.goal, "只修分页");
    assert.deepEqual(rec.selection.turns, [step2.turns - 1]);
  } finally {
    await context.close();
  }
});

test("handover preview: a changed source shows a refresh that asks before dropping edits", { skip }, async () => {
  const { context, page } = await openDemoPage(browser, { width: 1440, height: 960, hash: "#/duomu" });
  try {
    await openPreview(page, "w6:p1@macbook");
    await page.fill("textarea[name='handover_goal']", "改过的目标");
    await page.evaluate(() => { window.__demoHandoverSourceChanged = true; });
    await page.click("#router-picker-go");
    await page.waitForSelector(".handover-stale:not([hidden])");
    assert.match(await page.textContent(".handover-stale"), /预览已过期/);
    await page.click(".handover-stale [data-notice-close]");
    assert.equal(await page.isVisible(".handover-stale"), false);
    assert.equal(await page.inputValue("textarea[name='handover_goal']"), "改过的目标");
    await page.evaluate(() => { window.__demoHandoverSourceChanged = true; });
    await page.click("#router-picker-go");
    await page.waitForSelector(".handover-stale:not([hidden])");
    assert.equal(await page.evaluate(() => document.querySelector("#router-picker").open), true);

    await page.click("[data-preview-refresh]");
    await page.waitForSelector("#ask[open]");
    assert.equal(await page.textContent("#ask-title"), "刷新交接预览？");
    await page.click("[data-ask-cancel]");
    assert.equal(await page.inputValue("textarea[name='handover_goal']"), "改过的目标");

    await page.click("[data-preview-refresh]");
    await page.click("#ask-ok");
    await page.waitForSelector(".handover-stale", { state: "hidden" });
    assert.notEqual(await page.inputValue("textarea[name='handover_goal']"), "改过的目标");
  } finally {
    await context.close();
  }
});

const PANE_A = `#/p/${encodeURIComponent("w6:p1@macbook")}`;
const PANE_B = `#/p/${encodeURIComponent("w2:p1@macbook")}`;

async function openPaneAside(page) {
  await page.waitForSelector("#thread .msg.assistant p", { timeout: 20000 });
  await selectIn(page, page.locator("#thread .msg.assistant").filter({ has: page.locator("p") }).first());
  await page.click(".chat-quote-bar [data-aside]");
  await page.waitForSelector("dialog.aside-sheet[open]");
}

test("a question stays on screen while it is answered and survives folding the panel mid-answer", { skip }, async () => {
  const { context, page } = await openDemoPage(browser, { width: 1440, height: 960, hash: PANE_A });
  try {
    await openPaneAside(page);
    await page.fill("dialog.aside-sheet textarea", "答完之前别丢");
    await page.click("dialog.aside-sheet .send");
    const pending = await page.textContent("dialog.aside-sheet .aside-log .msg.user.aside-pending");
    assert.equal(pending, "答完之前别丢");
    await page.click("dialog.aside-sheet [data-aside-close]");
    await page.waitForFunction(() => !document.querySelector("dialog.aside-sheet"));
    await page.waitForTimeout(1200); // past the demo's answer delay: nothing lands
    await page.click("#detail [data-aside-resume]");
    await page.waitForSelector("dialog.aside-sheet[open]");
    assert.equal(await page.inputValue("dialog.aside-sheet textarea"), "答完之前别丢");
    assert.equal(await page.locator("dialog.aside-sheet .aside-log .msg").count(), 0);
  } finally {
    await context.close();
  }
});

for (const [label, from, to, thread, view] of [
  ["pane", PANE_A, PANE_B, "#thread", "#detail"],
  ["external session", "#/x/x1", "#/x/x3", "#x-thread", "#v-ext"],
]) {
  test(`switching ${label}s without a hashchange still folds the side chat away`, { skip }, async () => {
    const { context, page } = await openDemoPage(browser, { width: 1440, height: 960, hash: from });
    try {
      await page.waitForSelector(`${thread} .msg.assistant p`, { timeout: 20000 });
      await selectIn(page, page.locator(`${thread} .msg.assistant`).filter({ has: page.locator("p") }).first());
      await askAside(page, "先问一句");
      // popstate alone, the way back/forward and replaceHash()+route() switch sessions.
      await page.evaluate((hash) => {
        history.replaceState(history.state, "", hash);
        dispatchEvent(new PopStateEvent("popstate", { state: history.state }));
      }, to);
      await page.waitForFunction(() => !document.querySelector("dialog.aside-sheet"), null, { timeout: 3000 });
      assert.equal(await page.evaluate((v) => document.querySelector(`${v} [data-aside-resume]`).hidden, view), true,
        "the other session has no side chat of its own");
    } finally {
      await context.close();
    }
  });
}

test("a writable pane keeps 带回对话 even before its thread has drawn a message", { skip }, async () => {
  const { context, page } = await openDemoPage(browser, { width: 1440, height: 960, hash: PANE_A });
  try {
    await openPaneAside(page);
    await sendAside(page, "先问一句");
    await page.click("dialog.aside-sheet [data-aside-close]");
    await page.evaluate(() => document.querySelectorAll("#thread .msg").forEach((m) => m.remove()));
    await page.click("#detail [data-aside-resume]");
    assert.match(await page.textContent("dialog.aside-sheet [data-aside-carry]"), /带回对话/);
    await page.click("dialog.aside-sheet [data-aside-carry]");
    await page.waitForFunction(() => !document.querySelector("#pane-re-draft").hidden);
    assert.equal(await page.evaluate(() => location.hash), PANE_A, "stays in the pane");
    assert.match(await page.textContent("#pane-re-draft"), /侧边聊天/);
  } finally {
    await context.close();
  }
});

test("the docked side chat takes the pinned task panel's place instead of squeezing the chat twice", { skip }, async () => {
  const { context, page } = await openDemoPage(browser, { width: 1440, height: 900, hash: "#/duomu" });
  try {
    await page.evaluate(() => localStorage.setItem("duomu.taskDockPinned", "true"));
    await page.reload({ waitUntil: "networkidle" });
    await page.click("#task-btn");
    await page.waitForSelector("#v-duomu[data-task-docked] .task-panel[data-pinned]");
    await page.waitForSelector("#super-thread .msg.assistant .chat-quote-body");
    await selectIn(page, page.locator("#super-thread .msg.assistant", { hasText: "结论：分页重复" }));
    await page.click(".chat-quote-bar [data-aside]");
    await page.waitForSelector("dialog.aside-sheet[open]");
    const box = await page.evaluate(() => {
      const r = (s) => document.querySelector(s).getBoundingClientRect();
      return {
        panel: getComputedStyle(document.querySelector(".task-panel[data-pinned]")).visibility,
        chatRight: r("#v-duomu > .chatbg").right, aside: r("dialog.aside-sheet").left,
      };
    });
    assert.equal(box.panel, "hidden");
    assert.ok(box.aside - box.chatRight < 40, `chat ends right before the side chat (${box.chatRight} → ${box.aside})`);
    await page.click("dialog.aside-sheet [data-aside-close]");
    await page.waitForFunction(() => getComputedStyle(document.querySelector(".task-panel[data-pinned]")).visibility === "visible");
  } finally {
    await context.close();
  }
});

test("handover preview counts the real prompt and blocks one over the limit", { skip }, async () => {
  const { context, page } = await openDemoPage(browser, { width: 1440, height: 960, hash: "#/duomu" });
  try {
    // A long session: the hub keeps every recent turn but its prompt only fits some.
    await openPreview(page, "w6:p1@macbook", () => page.evaluate(() => {
      const real = window.fetch;
      window.fetch = async (url, opts) => {
        const res = await real(url, opts);
        if (!String(url?.url ?? url).includes("/api/handover/preview")) return res;
        const data = await res.json();
        data.brief.turns = Array.from({ length: 12 }, (_, i) => ({ role: i % 2 ? "assistant" : "user", text: `第${i}轮` + "长".repeat(1500) }));
        data.brief.truncated = true;
        return new Response(JSON.stringify(data), { status: 200, headers: { "content-type": "application/json" } });
      };
    }));
    const checked = await page.$$eval(".handover-turns input", (cs) => cs.map((c) => c.checked));
    assert.equal(checked.length, 12);
    assert.equal(checked[0], false, "the oldest turns start unticked");
    assert.equal(checked.at(-1), true);
    assert.doesNotMatch(await page.textContent("[data-chars]"), /超过上限/);
    assert.equal(await page.isDisabled("#router-picker-go"), false);
    await page.click("[data-turn-all]");
    assert.match(await page.textContent("[data-chars]"), /超过上限/);
    assert.equal(await page.isDisabled("#router-picker-go"), true);
    await page.click("[data-turn-all]");
    await page.locator(".handover-turns input").last().check();
    const count = () => page.evaluate(() => Number(document.querySelector("[data-chars]").textContent.match(/[\d,]+/)[0].replace(/,/g, "")));
    const base = await count();
    await page.fill("textarea[name='handover_note']", "补充");
    // The note adds its text plus the ## Added instructions (highest priority) frame.
    assert.equal(await count(), base + [..."\n## Added instructions (highest priority)\n补充\n"].length);
  } finally {
    await context.close();
  }
});

test("a read-only session's answer lands in the main chat labelled as a side chat", { skip }, async () => {
  const { context, page } = await openDemoPage(browser, { width: 1440, height: 960, hash: "#/x/x1" });
  try {
    await page.waitForSelector("#x-thread .msg.assistant p", { timeout: 20000 });
    await selectIn(page, page.locator("#x-thread .msg.assistant").filter({ has: page.locator("p") }).first());
    await askAside(page, "读一下");
    assert.match(await page.textContent("dialog.aside-sheet [data-aside-carry]"), /带回 Duomu 主会话/);
    await page.click("dialog.aside-sheet [data-aside-carry]");
    await page.waitForFunction(() => location.hash === "#/duomu" && !document.querySelector("#re-draft").hidden);
    assert.match(await page.textContent("#re-draft .re-who"), /^侧边聊天 · /);
  } finally {
    await context.close();
  }
});
