import assert from "node:assert/strict";
import { mkdir } from "node:fs/promises";
import { createRequire } from "node:module";
import { join } from "node:path";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
if (!playwright) throw new Error("Run sh scripts/check.sh --component frontend or set COLLIE_TEST_PLAYWRIGHT.");
const evidence = process.env.DUOMU_URGENT_EVIDENCE;

let browser;
before(async () => {
  if (evidence) await mkdir(evidence, { recursive: true });
  browser = await createRequire(import.meta.url)(playwright).chromium.launch();
});
after(async () => { await browser?.close(); });

async function openApp(t, { width, height, theme = "light", lang = "zh", touch = false }) {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
    serviceWorkers: "block",
    hasTouch: touch,
    isMobile: touch,
    locale: lang === "en" ? "en-US" : "zh-CN",
    reducedMotion: "reduce",
  });
  t.after(() => context.close());
  await context.addInitScript(({ theme, lang }) => {
    localStorage.setItem("duomu.theme", JSON.stringify(theme));
    localStorage.setItem("duomu.lang", JSON.stringify(lang));
    window.__duomuTestES = [];
    window.__duomuTestPrimed = false;
    window.__duomuTestFreezeES = false;
    let wrappedES = window.EventSource;
    Object.defineProperty(window, "EventSource", {
      configurable: true,
      get() { return wrappedES; },
      set(Ctor) {
        if (typeof Ctor === "function" && Ctor.prototype && typeof Ctor.prototype.emit === "function" && !Ctor.__duomuWrapped) {
          const origEmit = Ctor.prototype.emit;
          Ctor.prototype.emit = function (type, data) {
            if (window.__duomuTestFreezeES) return;
            const res = origEmit.call(this, type, data);
            if (type === "super") window.__duomuTestPrimed = true;
            return res;
          };
          const ProxyES = new Proxy(Ctor, {
            construct(target, args, newTarget) {
              const inst = Reflect.construct(target, args, newTarget);
              window.__duomuTestES.push(inst);
              return inst;
            },
          });
          ProxyES.__duomuWrapped = true;
          wrappedES = ProxyES;
        } else {
          wrappedES = Ctor;
        }
      },
    });
  }, { theme, lang });
  await installDemoRoute(context);
  const page = await context.newPage();
  page.setDefaultTimeout(10000);
  const errors = [];
  page.on("pageerror", (e) => errors.push(e.message));
  page.on("console", (m) => { if (m.type() === "error") errors.push(m.text()); });
  await page.goto("http://collie-test.local/#/auto/inbox");
  await page.locator('.inbox-row[data-conv="larkx:oc_5"]').waitFor({ state: "visible" });
  return { page, errors };
}

async function shot(page, name) {
  if (!evidence) return;
  await page.screenshot({ path: join(evidence, name), animations: "disabled" });
}

test("desktop 1440: context menu, urgent picker, keyboard focus, search, SMS, live zh/en, DM, and @ mention (reply + AI draft)", async (t) => {
  const { page, errors } = await openApp(t, { width: 1440, height: 900, theme: "light", lang: "zh" });
  await page.locator('.inbox-row[data-conv="larkx:oc_5"]').click();
  const msgBubble = page.locator('[data-msg-id="receipt-part"] [data-lark-message]');
  await msgBubble.waitFor({ state: "visible" });

  // 1. Context menu order & 4-col grid
  await msgBubble.click({ button: "right" });
  const menu = page.locator("dialog.lark-inbox-menu[open]");
  await menu.waitFor({ state: "visible" });
  const actions = await menu.locator("[data-lark-menu-action]").evaluateAll((els) => els.map((el) => el.dataset.larkMenuAction));
  assert.equal(actions[0], "quote");
  assert.equal(actions[1], "forward");
  assert.equal(actions[2], "urgent");
  assert.ok(actions.includes("recall"));
  const cols = await menu.locator(".lark-menu-actions").evaluate((el) => getComputedStyle(el).gridTemplateColumns.split(" ").length);
  assert.equal(cols, 4, "menu with urgent must use 4 columns");
  await shot(page, "e2e-1440-light-menu.png");

  // 2. Open group urgent modal -> initial focus, @ pinned & pre-selected, desktop heights
  await menu.locator('[data-lark-menu-action="urgent"]').click();
  const urgentDialog = page.locator("dialog.lark-urgent-dialog[open]");
  await urgentDialog.waitFor({ state: "visible" });
  await urgentDialog.locator('input[data-urgent-uid="u_sun"]').waitFor({ state: "visible" });

  const initialFocus = await page.evaluate(() => document.activeElement?.dataset?.urgentType || "");
  assert.equal(initialFocus, "app", "initial focus should land on active channel button");
  assert.equal(await urgentDialog.locator('input[data-urgent-uid="u_sun"]').isChecked(), true);
  assert.equal(await urgentDialog.locator('input[data-urgent-uid="u_xu"]').isChecked(), true);
  assert.equal(await urgentDialog.locator('input[data-urgent-uid="u_lin"]').isChecked(), false, "read @ member unchecked by default");
  assert.equal(await urgentDialog.locator("details.urgent-read-group").evaluate((el) => el.open), false, "read section collapsed by default");
  assert.equal(await urgentDialog.locator("[data-urgent-count]").textContent(), "已选 2 人");

  // Verify desktop control heights & typography (outer .seg = 32px, search = 32-34px & 13px font)
  const measureDesktop = () => urgentDialog.evaluate((d) => {
    const seg = d.querySelector(".lark-urgent-type").getBoundingClientRect();
    const segBtn = d.querySelector(".lark-urgent-type button").getBoundingClientRect();
    return {
      segOuter: Math.round(seg.height),
      segBtn: Math.round(segBtn.height),
      segFits: segBtn.bottom <= seg.bottom + 1,
      search: Math.round(d.querySelector(".lark-urgent-search").getBoundingClientRect().height),
      searchFont: getComputedStyle(d.querySelector(".lark-urgent-search input")).fontSize,
      submit: Math.round(d.querySelector("[data-lark-urgent-confirm]").getBoundingClientRect().height),
    };
  });
  const heights = await measureDesktop();
  assert.equal(heights.segOuter, 32, `desktop 1440 zh .seg outer height=${heights.segOuter}`);
  assert.equal(heights.segBtn, 28, `desktop 1440 zh .seg button height=${heights.segBtn}`);
  assert.equal(heights.segFits, true, "desktop .seg button must fit inside 32px outer container");
  assert.ok(heights.search >= 32 && heights.search <= 36, `desktop search height=${heights.search}`);
  assert.equal(heights.searchFont, "13px", `desktop search input fontSize=${heights.searchFont}`);
  assert.ok(heights.submit >= 30 && heights.submit <= 38, `desktop submit height=${heights.submit}`);

  // 3. R2 edge case #2: Space toggling checkbox keeps focus on the checkbox (not lost to BODY)
  const sunCb = urgentDialog.locator('input[data-urgent-uid="u_sun"]');
  await sunCb.focus();
  await page.keyboard.press("Space");
  assert.equal(await sunCb.isChecked(), false);
  assert.equal(await urgentDialog.locator("[data-urgent-count]").textContent(), "已选 1 人");
  assert.equal(await page.evaluate(() => document.activeElement?.dataset?.urgentUid), "u_sun", "Space toggle must retain focus on checkbox");
  await page.keyboard.press("Space");
  assert.equal(await sunCb.isChecked(), true);
  assert.equal(await page.evaluate(() => document.activeElement?.dataset?.urgentUid), "u_sun");

  // 4. R1 P1-3: Multi-char search keeps focus and handles long names with zero overflow
  const searchInput = urgentDialog.locator("[data-urgent-search]");
  await searchInput.focus();
  await page.keyboard.type("欧阳明日");
  assert.equal(await searchInput.inputValue(), "欧阳明日");
  assert.equal(await page.evaluate(() => document.activeElement?.hasAttribute?.("data-urgent-search")), true);
  const longRowOverflow = await urgentDialog.locator('[data-urgent-row="u_long"]').evaluate((el) => el.scrollWidth > el.clientWidth + 1);
  assert.equal(longRowOverflow, false, "long member name must truncate without horizontal overflow");
  await urgentDialog.locator("[data-urgent-search-clear]").click();
  assert.equal(await searchInput.inputValue(), "");

  // 5. Switch to SMS -> warning visible, sms_phone=false disabled & removed from count
  await urgentDialog.locator('[data-urgent-type="sms"]').click();
  await urgentDialog.locator("[data-urgent-warn]").waitFor({ state: "visible" });
  assert.equal(await urgentDialog.locator('input[data-urgent-uid="u_xu"]').isDisabled(), true);
  assert.equal(await urgentDialog.locator("[data-urgent-count]").textContent(), "已选 1 人");
  await shot(page, "e2e-1440-light-urgent-sms.png");

  // 6. Live switch zh -> en while urgent dialog is open
  await page.evaluate(() => window.DuomuI18n.setLang("en"));
  assert.equal(await urgentDialog.locator("[data-urgent-count]").textContent(), "1 selected");
  assert.match(await urgentDialog.locator("[data-urgent-warn]").textContent(), /SMS alert/);
  assert.equal(await urgentDialog.locator("[data-lark-urgent-confirm]").textContent(), "Send SMS urgent");
  const enHeights = await measureDesktop();
  assert.equal(enHeights.segOuter, 32, `desktop 1440 en .seg outer height=${enHeights.segOuter}`);
  assert.equal(enHeights.segBtn, 28, `desktop 1440 en .seg button height=${enHeights.segBtn}`);
  await shot(page, "e2e-1440-light-urgent-en.png");
  await page.evaluate(() => window.DuomuI18n.setLang("zh"));

  // 7. Submit SMS urgent
  await urgentDialog.locator("[data-lark-urgent-confirm]").click();
  await urgentDialog.waitFor({ state: "hidden" });

  // 8. DM urgent modal
  await page.locator('.inbox-row[data-conv="larkx:oc_2"]').click();
  const dmBubble = page.locator('[data-msg-id="l-old-3"] [data-lark-message]');
  await dmBubble.waitFor({ state: "visible" });
  await dmBubble.click({ button: "right" });
  await page.locator('dialog.lark-inbox-menu[open] [data-lark-menu-action="urgent"]').click();
  await page.locator("dialog.lark-urgent-dialog.dm[open]").waitFor({ state: "visible" });
  await page.locator(".urgent-dm-peer").waitFor({ state: "visible" });
  await shot(page, "e2e-1440-light-urgent-dm.png");
  await page.keyboard.press("Escape");
  await page.locator("dialog.lark-urgent-dialog[open]").waitFor({ state: "hidden" });

  // 9. Composer @ mention in group (reply + @所有人 + empty-enter guard + duplicate-name deletion + AI draft)
  await page.locator('.inbox-row[data-conv="larkx:oc_5"]').click();
  const ta = page.locator("#inbox-detail [data-conv-input]");
  await ta.waitFor({ state: "visible" });
  await page.locator('[data-inline-mention="reply"]').click();
  const picker = page.locator(".lark-mention-picker:popover-open");
  await picker.waitFor({ state: "visible" });
  const firstPickId = await picker.locator("[data-pick-mention]").first().getAttribute("data-pick-mention");
  assert.equal(firstPickId, "all", "@所有人 must be first option when allowed");
  await shot(page, "e2e-1440-light-mention.png");

  // P1-4: IME composition (isComposing=true) Enter/ArrowDown/Escape must NOT be intercepted by mention picker
  const imeRes = await ta.evaluate((el) => {
    el.focus();
    el.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true }));
    const results = {};
    for (const key of ["Enter", "ArrowDown", "Escape"]) {
      const ev = new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true, isComposing: true });
      el.dispatchEvent(ev);
      results[key] = ev.defaultPrevented;
    }
    el.dispatchEvent(new CompositionEvent("compositionend", { bubbles: true, data: "" }));
    return { results, val: el.value };
  });
  assert.deepEqual(imeRes.results, { Enter: false, ArrowDown: false, Escape: false }, "IME composing keys must not be intercepted");
  assert.equal(imeRes.val, "@", "IME Enter must not auto-insert @所有人");

  // Pick @所有人 then @林悦
  await picker.locator('[data-pick-mention="all"]').click();
  await page.keyboard.type("@林悦");
  await picker.waitFor({ state: "visible" });
  await page.keyboard.press("Enter");
  const serializedBoth = await page.evaluate(() => {
    const el = document.querySelector("#inbox-detail [data-conv-input]");
    return window.duomuInboxMention.serialize("larkx:oc_5", "reply", el.value);
  });
  assert.match(serializedBoth, /<at user_id="all">所有人<\/at>/);
  assert.match(serializedBoth, /<at user_id="u_lin">林悦<\/at>/);

  // R1 P1-4: Enter on empty candidates must NOT send the message
  const msgCountBefore = await page.locator(".conv-msgs > li.conv-msg").count();
  await page.keyboard.type("@不存在的成员xyz");
  await picker.locator(".lark-mention-empty").waitFor({ state: "visible" });
  await page.keyboard.press("Enter");
  await page.waitForTimeout(100);
  assert.equal(await page.locator(".conv-msgs > li.conv-msg").count(), msgCountBefore, "Enter on empty @ list must not send");
  await page.keyboard.press("Escape");
  await picker.waitFor({ state: "hidden" });

  // R2 edge case #3: Deleting bound @林悦 before manually typed @林悦 must NOT transfer binding
  await ta.fill("");
  await page.evaluate(() => window.duomuInboxMention.clear("larkx:oc_5", "reply"));
  await page.locator('[data-inline-mention="reply"]').click();
  await picker.locator('[data-pick-mention="u_lin"]').click();
  await page.keyboard.type("@林悦 测试");
  await page.keyboard.press("Escape");
  await page.evaluate(() => {
    const el = document.querySelector("#inbox-detail [data-conv-input]");
    el.focus();
    el.setSelectionRange(0, 4);
  });
  await page.keyboard.press("Backspace");
  const afterDel = await page.evaluate(() => {
    const el = document.querySelector("#inbox-detail [data-conv-input]");
    return { val: el.value, wire: window.duomuInboxMention.serialize("larkx:oc_5", "reply", el.value) };
  });
  assert.equal(afterDel.val, "@林悦 测试");
  assert.equal(afterDel.wire, "@林悦 测试", "manual @林悦 must remain plain text after deleting bound copy");

  // AI draft @ mention support
  await page.locator('[data-conv-mode="ai"]').click();
  await page.locator("[data-conv-draft-gen]").click();
  const draftTa = page.locator("#inbox-detail [data-conv-draft-text]");
  await draftTa.waitFor({ state: "visible" });
  await page.locator('[data-inline-mention="aiDraft"]').click();
  await picker.locator('[data-pick-mention="u_sun"]').click();
  const draftWire = await page.evaluate(() => {
    const el = document.querySelector("#inbox-detail [data-conv-draft-text]");
    return window.duomuInboxMention.serialize("larkx:oc_5", "aiDraft", el.value);
  });
  assert.match(draftWire, /<at user_id="u_sun">孙凯<\/at>/);

  const overflow = await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth + 1);
  assert.equal(overflow, false, "desktop 1440 must have zero horizontal overflow");
  assert.deepEqual(errors, []);
});

test("desktop 1440 dark + tablet 960 en: screenshots and zero overflow", async (t) => {
  const dark = await openApp(t, { width: 1440, height: 900, theme: "dark", lang: "zh" });
  await dark.page.locator('.inbox-row[data-conv="larkx:oc_5"]').click();
  const bubble = dark.page.locator('[data-msg-id="receipt-part"] [data-lark-message]');
  await bubble.waitFor({ state: "visible" });
  await bubble.click({ button: "right" });
  await dark.page.locator('dialog.lark-inbox-menu[open] [data-lark-menu-action="urgent"]').click();
  await dark.page.locator('dialog.lark-urgent-dialog[open] [data-urgent-type="sms"]').click();
  await dark.page.locator("[data-urgent-warn]").waitFor({ state: "visible" });
  await shot(dark.page, "e2e-1440-dark-urgent-sms.png");
  await dark.page.keyboard.press("Escape");
  await dark.page.locator('[data-inline-mention="reply"]').click();
  await dark.page.locator(".lark-mention-picker:popover-open").waitFor({ state: "visible" });
  await shot(dark.page, "e2e-1440-dark-mention.png");
  assert.deepEqual(dark.errors, []);

  const tab = await openApp(t, { width: 960, height: 900, theme: "light", lang: "en" });
  await tab.page.locator('.inbox-row[data-conv="larkx:oc_5"]').click();
  const tb = tab.page.locator('[data-msg-id="receipt-part"] [data-lark-message]');
  await tb.waitFor({ state: "visible" });
  await tb.click({ button: "right" });
  await tab.page.locator('dialog.lark-inbox-menu[open] [data-lark-menu-action="urgent"]').click();
  const tabDialog = tab.page.locator("dialog.lark-urgent-dialog[open]");
  await tabDialog.locator('input[data-urgent-uid="u_sun"]').waitFor({ state: "visible" });
  const tabSegEn = await tabDialog.evaluate((d) => ({
    outer: Math.round(d.querySelector(".lark-urgent-type").getBoundingClientRect().height),
    btn: Math.round(d.querySelector(".lark-urgent-type button").getBoundingClientRect().height),
  }));
  assert.equal(tabSegEn.outer, 32, `desktop 960 en .seg outer height=${tabSegEn.outer}`);
  assert.equal(tabSegEn.btn, 28, `desktop 960 en .seg button height=${tabSegEn.btn}`);
  await shot(tab.page, "e2e-960-light-urgent-en.png");
  await tab.page.evaluate(() => window.DuomuI18n.setLang("zh"));
  const tabSegZh = await tabDialog.evaluate((d) => ({
    outer: Math.round(d.querySelector(".lark-urgent-type").getBoundingClientRect().height),
    btn: Math.round(d.querySelector(".lark-urgent-type button").getBoundingClientRect().height),
  }));
  assert.equal(tabSegZh.outer, 32, `desktop 960 zh .seg outer height=${tabSegZh.outer}`);
  assert.equal(tabSegZh.btn, 28, `desktop 960 zh .seg button height=${tabSegZh.btn}`);
  const tabOverflow = await tab.page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth + 1);
  assert.equal(tabOverflow, false);
  assert.deepEqual(tab.errors, []);
});

test("mobile 390 touch: long-press first tap opens urgent sheet immediately, >=44px targets, zero overflow", async (t) => {
  const { page, errors } = await openApp(t, { width: 390, height: 844, theme: "dark", lang: "zh", touch: true });
  await page.locator('.inbox-row[data-conv="larkx:oc_5"]').click();
  const bubble = page.locator('[data-msg-id="receipt-part"] [data-lark-message]');
  await bubble.waitFor({ state: "visible" });
  await bubble.scrollIntoViewIfNeeded();
  await page.waitForTimeout(150);

  // Simulate touch long-press WITHOUT dispatching touchend (R2 edge case #1)
  await bubble.evaluate((el) => {
    const r = el.getBoundingClientRect();
    el.dispatchEvent(new PointerEvent("pointerdown", {
      bubbles: true, cancelable: true, isPrimary: true, pointerType: "touch",
      clientX: r.left + r.width / 2, clientY: r.top + r.height / 2,
    }));
  });
  const menu = page.locator("dialog.lark-inbox-menu[open]");
  await menu.waitFor({ state: "visible" });
  await shot(page, "e2e-390-dark-menu.png");

  // VERY FIRST tap on urgent inside dialog must immediately open urgent bottom sheet!
  await menu.locator('[data-lark-menu-action="urgent"]').tap();
  const sheet = page.locator("dialog.lark-urgent-dialog[open]");
  await sheet.waitFor({ state: "visible" });
  await sheet.locator('input[data-urgent-uid="u_sun"]').waitFor({ state: "visible" });
  await shot(page, "e2e-390-dark-urgent.png");

  // Verify mobile >=44px touch targets AND outer container alignment (P1-6)
  const touchMetrics = await sheet.evaluate((d) => {
    const hitH = (el) => {
      const r = el.getBoundingClientRect();
      const af = getComputedStyle(el, "::after");
      const ah = af.content && af.content !== "none" && af.position === "absolute" ? (parseFloat(af.height) || 0) : 0;
      return Math.round(Math.max(r.height, ah));
    };
    const seg = d.querySelector(".lark-urgent-type").getBoundingClientRect();
    const segBtnEl = d.querySelector(".lark-urgent-type button");
    const segBtn = segBtnEl.getBoundingClientRect();
    const search = d.querySelector(".lark-urgent-search").getBoundingClientRect();
    const searchInputEl = d.querySelector(".lark-urgent-search input");
    const searchInput = searchInputEl.getBoundingClientRect();
    const row = d.querySelector("label.urgent-row").getBoundingClientRect();
    const submitEl = d.querySelector("[data-lark-urgent-confirm]");
    const submit = submitEl.getBoundingClientRect();
    return {
      segOuter: Math.round(seg.height),
      segBtn: Math.round(segBtn.height),
      segBtnHitH: hitH(segBtnEl),
      segFits: segBtn.bottom <= seg.bottom + 1,
      search: Math.round(search.height),
      searchInput: Math.round(searchInput.height),
      searchInputFS: parseFloat(getComputedStyle(searchInputEl).fontSize),
      row: Math.round(row.height),
      submit: Math.round(submit.height),
      submitHitH: hitH(submitEl),
    };
  });
  assert.ok(touchMetrics.segOuter >= 30 && touchMetrics.segOuter <= 34, `mobile seg outer compact 32px, got ${touchMetrics.segOuter}`);
  assert.ok(touchMetrics.segBtn >= 26 && touchMetrics.segBtn <= 30 && touchMetrics.segBtnHitH >= 44,
    `mobile seg button compact + >=44px hit: ${touchMetrics.segBtn}/${touchMetrics.segBtnHitH}`);
  assert.equal(touchMetrics.segFits, true, "mobile seg buttons must fit inside outer .seg container");
  assert.ok(touchMetrics.search >= 31 && touchMetrics.search <= 34, `mobile search compact 32px, got ${touchMetrics.search}`);
  assert.ok(touchMetrics.searchInputFS >= 16, `mobile search input font-size >= 16px, got ${touchMetrics.searchInputFS}`);
  assert.ok(touchMetrics.row >= 44, `mobile row height=${touchMetrics.row}`);
  assert.ok(touchMetrics.submit >= 31 && touchMetrics.submit <= 36 && touchMetrics.submitHitH >= 44,
    `mobile submit compact + >=44px hit: ${touchMetrics.submit}/${touchMetrics.submitHitH}`);

  const overflow = await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth + 1);
  assert.equal(overflow, false, "mobile 390 must have zero horizontal overflow");
  assert.deepEqual(errors, []);

  // Light mobile mention picker + pill remove button >=44px hit target (P1-6)
  const lightMob = await openApp(t, { width: 390, height: 844, theme: "light", lang: "zh", touch: true });
  await lightMob.page.locator('.inbox-row[data-conv="larkx:oc_5"]').click();
  await lightMob.page.locator('[data-inline-mention="reply"]').waitFor({ state: "visible" });
  await lightMob.page.locator('[data-inline-mention="reply"]').tap();
  await lightMob.page.locator(".lark-mention-picker:popover-open").waitFor({ state: "visible" });
  const mentionItemH = await lightMob.page.locator(".lark-mention-item").first().evaluate((el) => Math.round(el.getBoundingClientRect().height));
  assert.ok(mentionItemH >= 44, `mobile mention item height=${mentionItemH}`);
  await shot(lightMob.page, "e2e-390-light-mention.png");
  // Pick a member so the pill renders, then verify remove button is >=44x44 and hit-testable
  await lightMob.page.locator('.lark-mention-picker:popover-open [data-pick-mention="u_sun"]').tap();
  const remBtn = lightMob.page.locator('[data-remove-mention="reply"]').first();
  await remBtn.waitFor({ state: "visible" });
  const remHit = await remBtn.evaluate((el) => {
    const r = el.getBoundingClientRect();
    const af = getComputedStyle(el, "::after");
    const hasAf = af.content && af.content !== "none" && af.position === "absolute";
    const hit = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
    return {
      w: Math.round(r.width), h: Math.round(r.height),
      hitW: Math.round(Math.max(r.width, hasAf ? (parseFloat(af.width) || 0) : 0)),
      hitH: Math.round(Math.max(r.height, hasAf ? (parseFloat(af.height) || 0) : 0)),
      hitOk: el === hit || el.contains(hit),
    };
  });
  assert.ok(remHit.hitW >= 44 && remHit.hitH >= 44, `mobile remove-mention hit=${remHit.hitW}x${remHit.hitH} (vis=${remHit.w}x${remHit.h})`);
  assert.equal(remHit.hitOk, true, "mobile remove-mention button must pass elementFromPoint hit test");
  assert.deepEqual(lightMob.errors, []);
});

test("desktop 1440: mention pills clear on conv switch, draft discard/refine, and stale remove never deletes body", async (t) => {
  const { page, errors } = await openApp(t, { width: 1440, height: 900, theme: "light", lang: "zh" });

  // Wait for initial Demo FakeES prime, freeze background SSE, and settle two rAF frames
  // before manipulating inbox composer DOM fixtures.
  await page.waitForFunction(() => window.__duomuTestPrimed === true);
  await page.evaluate(async () => {
    window.__duomuTestFreezeES = true;
    for (const es of window.__duomuTestES || []) {
      try { es.close(); } catch {}
    }
    window.__duomuFailNextDraft = false;
    window.__duomuLastReply = null;
    window.__duomuHoldReply = false;
    window.__duomuReplyPending = null;
    window.__duomuReplyDoneCount = 0;
    const origFetch = window.fetch;
    window.fetch = async function (input, init) {
      const url = typeof input === "string" ? input : input?.url || "";
      const method = (init?.method || "GET").toUpperCase();
      if (window.__duomuFailNextDraft && url.includes("/api/inbox/draft") && method === "POST") {
        window.__duomuFailNextDraft = false;
        return new Response(JSON.stringify({ status: "error", error: "模拟改写失败" }), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        });
      }
      if (url.includes("/api/inbox/reply") && method === "POST") {
        if (init?.body) {
          try { window.__duomuLastReply = JSON.parse(init.body); } catch {}
        }
        if (window.__duomuHoldReply) {
          window.__duomuHoldReply = false;
          await new Promise((resolve) => { window.__duomuReleaseReply = resolve; });
        }
        const replyRes = await origFetch.apply(this, arguments);
        window.__duomuReplyDoneCount++;
        return replyRes;
      }
      if (url.includes("/api/inbox/lark-action") && method === "POST" && init?.body) {
        try {
          const body = JSON.parse(init.body);
          if (body.action === "topic" && body.id === "larkx:oc_5") {
            return new Response(JSON.stringify({
              msgs: [{ id: "receipt-part", conv: "larkx:oc_5", mine: true, thread_id: "omt_demo_1", reply_count: 1, text: "10% 灰度已开启，先观察 15 分钟。" }],
            }), { status: 200, headers: { "Content-Type": "application/json" } });
          }
        } catch {}
      }
      const res = await origFetch.apply(this, arguments);
      if (url.includes("/api/inbox/conv") && url.includes("larkx%3Aoc_5") && res.ok) {
        const data = await res.clone().json();
        const root = data?.msgs?.find((m) => m.id === "receipt-part");
        if (root) {
          root.thread_id = "omt_demo_1";
          root.reply_count = 1;
        }
        return new Response(JSON.stringify(data), {
          status: res.status,
          headers: { "Content-Type": "application/json" },
        });
      }
      return res;
    };
    await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
  });

  // 1. Open group conv, insert @所有人, switch to another conv and back -> no ghost pill.
  await page.locator('.inbox-row[data-conv="larkx:oc_5"]').click();
  const ta = page.locator("#inbox-detail [data-conv-input]");
  await ta.waitFor({ state: "visible" });
  const picker = page.locator(".lark-mention-picker:popover-open");
  await page.locator('[data-inline-mention="reply"]').click();
  await picker.locator('[data-pick-mention="all"]').click();
  assert.equal(await page.locator('#inbox-detail [data-mention-pills="reply"] .conv-mention-pill').count(), 1);

  await page.locator('.inbox-row[data-conv="larkx:oc_2"]').click();
  await page.locator('[data-msg-id="l-old-3"]').waitFor({ state: "visible" });
  await page.locator('.inbox-row[data-conv="larkx:oc_5"]').click();
  await ta.waitFor({ state: "visible" });
  assert.equal(await ta.inputValue(), "");
  assert.equal(await page.locator('#inbox-detail [data-mention-pills="reply"] .conv-mention-pill').count(), 0);
  assert.equal(await page.locator('#inbox-detail [data-mention-pills="reply"]').isHidden(), true);

  // 2. Topic switch round-trip: binding in main chat stays hidden in empty topic,
  // preserves structured @ on return to main chat, and keeps topic mentions independent.
  await page.locator('[data-inline-mention="reply"]').click();
  await picker.locator('[data-pick-mention="u_sun"]').click();
  await page.keyboard.type("请看下进度");
  assert.equal(await page.locator('#inbox-detail [data-mention-pills="reply"] .conv-mention-pill').count(), 1);

  await page.locator('[data-msg-id="receipt-part"] [data-lark-open-topic]').first().click();
  const topicBack = page.locator("#inbox-detail [data-lark-back]");
  await topicBack.waitFor({ state: "visible" });

  // Inside new empty topic: no ghost pills from main chat
  assert.equal(await ta.inputValue(), "");
  assert.equal(await page.locator('#inbox-detail [data-mention-pills="reply"] .conv-mention-pill').count(), 0);
  assert.equal(await page.locator('#inbox-detail [data-mention-pills="reply"]').isHidden(), true);

  // Bind a separate mention in topic, then return to main chat
  await page.locator('[data-inline-mention="reply"]').click();
  await picker.locator('[data-pick-mention="all"]').click();
  assert.equal(await page.locator('#inbox-detail [data-mention-pills="reply"] .conv-mention-pill').count(), 1);
  await topicBack.click();
  await topicBack.waitFor({ state: "hidden" });

  // Main chat draft text, pill, AND structured <at> serialization are all restored
  const restoredMain = await page.evaluate(() => {
    const el = document.querySelector("#inbox-detail [data-conv-input]");
    return {
      val: el.value,
      wire: window.duomuInboxMention.serialize("larkx:oc_5", "reply", el.value),
    };
  });
  assert.equal(restoredMain.val, "@孙凯 请看下进度");
  assert.equal(restoredMain.wire, '<at user_id="u_sun">孙凯</at> 请看下进度', "returning from topic must preserve structured @ mention");
  assert.equal(await page.locator('#inbox-detail [data-mention-pills="reply"] .conv-mention-pill').count(), 1);

  // Re-enter topic to confirm topic mention was also preserved independently, then return and send main reply
  await page.locator('[data-msg-id="receipt-part"] [data-lark-open-topic]').first().click();
  await topicBack.waitFor({ state: "visible" });
  const restoredTopic = await page.evaluate(() => {
    const el = document.querySelector("#inbox-detail [data-conv-input]");
    return window.duomuInboxMention.serialize("larkx:oc_5", "reply", el.value);
  });
  assert.equal(restoredTopic, '<at user_id="all">所有人</at>');
  await topicBack.click();
  await topicBack.waitFor({ state: "hidden" });
  await page.locator("[data-conv-send-reply]").click();
  await page.waitForFunction(() => !!window.__duomuLastReply);
  assert.equal(await page.evaluate(() => window.__duomuLastReply?.text), '<at user_id="u_sun">孙凯</at> 请看下进度');

  // 3. AI draft: failed rewrite rollback preserves original text + @ binding;
  // successful rewrite replaces body and clears old mention pills cleanly.
  await page.locator('[data-conv-mode="ai"]').click();
  await page.locator("[data-conv-draft-gen]").click();
  const draftTa = page.locator("#inbox-detail [data-conv-draft-text]");
  await draftTa.waitFor({ state: "visible" });
  await page.locator('[data-inline-mention="aiDraft"]').click();
  await picker.locator('[data-pick-mention="u_sun"]').click();
  assert.equal(await page.locator('#inbox-detail [data-mention-pills="aiDraft"] .conv-mention-pill').count(), 1);

  // Inject one-shot failure on /api/inbox/draft POST
  await page.evaluate(() => { window.__duomuFailNextDraft = true; });
  await page.locator('[data-conv-draft-refine="shorter"]').click();
  await page.waitForFunction(() => {
    const el = document.querySelector("#inbox-detail [data-conv-draft-text]");
    return el && !el.disabled && !window.__duomuFailNextDraft;
  });
  const afterFailDraft = await page.evaluate(() => {
    const el = document.querySelector("#inbox-detail [data-conv-draft-text]");
    return {
      val: el.value,
      wire: window.duomuInboxMention.serialize("larkx:oc_5", "aiDraft", el.value),
    };
  });
  assert.match(afterFailDraft.val, /@孙凯/, "failed rewrite must keep original draft text");
  assert.match(afterFailDraft.wire, /<at user_id="u_sun">孙凯<\/at>/, "failed rewrite rollback must keep structured @ binding");
  assert.equal(await page.locator('#inbox-detail [data-mention-pills="aiDraft"] .conv-mention-pill').count(), 1);

  // Subsequent successful rewrite replaces text and clears old mention pills
  await page.locator('[data-conv-draft-refine="shorter"]').click();
  await page.waitForFunction(() => {
    const el = document.querySelector("#inbox-detail [data-conv-draft-text]");
    return el && !el.disabled && !el.value.includes("@孙凯") && el.value.includes("20:00");
  });
  assert.equal(await page.locator('#inbox-detail [data-mention-pills="aiDraft"] .conv-mention-pill').count(), 0);
  assert.equal(await page.locator('#inbox-detail [data-mention-pills="aiDraft"]').isHidden(), true);

  // 4. AI draft discard clears mention spans cleanly on subsequent regenerate.
  await page.locator('[data-inline-mention="aiDraft"]').click();
  await picker.locator('[data-pick-mention="u_sun"]').click();
  assert.equal(await page.locator('#inbox-detail [data-mention-pills="aiDraft"] .conv-mention-pill').count(), 1);
  await page.locator("[data-conv-draft-cancel]").first().click();
  await page.locator("[data-conv-draft-gen]").waitFor({ state: "visible" });
  await page.locator("[data-conv-draft-gen]").click();
  await draftTa.waitFor({ state: "visible" });
  assert.equal(await page.locator('#inbox-detail [data-mention-pills="aiDraft"] .conv-mention-pill').count(), 0);

  // 5. Stale pill click guard: even if textarea value was replaced externally without clear,
  // clicking a stale pill's remove button removes only the stale span and NEVER truncates body.
  await page.locator('[data-conv-mode="reply"]').click();
  await ta.waitFor({ state: "visible" });
  await page.locator('[data-inline-mention="reply"]').click();
  await picker.locator('[data-pick-mention="all"]').click();
  await page.locator('#inbox-detail [data-remove-mention="reply"]').first().waitFor({ state: "visible" });
  const freshBody = "新的重要草稿正文内容";
  await page.evaluate((body) => {
    const el = document.querySelector("#inbox-detail [data-conv-input]");
    el.value = body;
  }, freshBody);
  await page.locator('#inbox-detail [data-remove-mention="reply"]').first().click();
  assert.equal(await ta.inputValue(), freshBody, "stale pill remove must never delete new body text");
  assert.equal(await page.locator('#inbox-detail [data-mention-pills="reply"] .conv-mention-pill').count(), 0);
  assert.equal(await page.locator('#inbox-detail [data-mention-pills="reply"]').isHidden(), true);

  // 6. Delayed reply receipt must NEVER clear @ mentions added while the previous send was in flight
  // (including switching out to a topic and back to the same composer, or editing in place).
  await ta.fill("");
  await ta.dispatchEvent("input");
  await page.locator('[data-inline-mention="reply"]').click();
  await picker.locator('[data-pick-mention="u_sun"]').click();
  await page.keyboard.type("第一条消息");
  const doneBefore = await page.evaluate(() => window.__duomuReplyDoneCount);
  await page.evaluate(() => { window.__duomuHoldReply = true; window.__duomuReleaseReply = null; });
  await page.locator("[data-conv-send-reply]").click();
  await page.waitForFunction(() => typeof window.__duomuReleaseReply === "function");

  // While the first reply is still in-flight, switch into topic and back, then append a second @ mention.
  await page.locator('[data-msg-id="receipt-part"] [data-lark-open-topic]').first().click();
  await topicBack.waitFor({ state: "visible" });
  await topicBack.click();
  await topicBack.waitFor({ state: "hidden" });
  await ta.focus();
  await page.evaluate(() => {
    const el = document.querySelector("#inbox-detail [data-conv-input]");
    el.setSelectionRange(el.value.length, el.value.length);
  });
  await page.locator('[data-inline-mention="reply"]').click();
  await picker.locator('[data-pick-mention="u_lin"]').click();
  await page.keyboard.type("补充说明");
  assert.equal(await page.locator('#inbox-detail [data-mention-pills="reply"] .conv-mention-pill').count(), 2);

  // Resolve the delayed reply and allow post-send callbacks to run.
  await page.evaluate(() => { window.__duomuReleaseReply(); });
  await page.waitForFunction((prev) => window.__duomuReplyDoneCount > prev, doneBefore);
  await page.waitForFunction(() => {
    const btn = document.querySelector("[data-conv-send-reply]");
    return btn && !btn.disabled;
  });

  const afterDelayedSend = await page.evaluate(() => {
    const el = document.querySelector("#inbox-detail [data-conv-input]");
    return {
      val: el.value,
      wire: window.duomuInboxMention.serialize("larkx:oc_5", "reply", el.value),
    };
  });
  assert.match(afterDelayedSend.wire, /<at user_id="u_sun">孙凯<\/at>/, "delayed send callback must preserve first @ when composer changed");
  assert.match(afterDelayedSend.wire, /<at user_id="u_lin">林悦<\/at>/, "delayed send callback must never clear newly added @ mention");
  assert.equal(await page.locator('#inbox-detail [data-mention-pills="reply"] .conv-mention-pill').count(), 2);

  assert.deepEqual(errors, []);
});
