// Real Chromium regression suite for Today page inline quick-capture ("就地长高").
// Covers all 6 behavioral contracts + responsive viewports, dark theme, and zh/en i18n.
import assert from "node:assert/strict";
import { test } from "node:test";
import {
  BAD, DELIVERED, FILE_CHIP, INPUT, SEND, TEXT, box, compose, empty, lossPage, message, newContext, openToday,
  pause, playwrightPath, press, received, reload, startMockHub, unsent,
} from "./today-capture-harness.mjs";
import { noonNow } from "./activity-log-browser-harness.mjs";

test("Behavior 1 & 2: shared main chat pipeline, attachment, strict reply matching, multi-reply, long clamp, options, and retry client_id", { skip: !playwrightPath }, async () => {
  const hub = await startMockHub();
  const { context, page, errors } = await openToday(hub.url);
  try {
    // Idle bar matches live standard pixel-for-pixel
    const idleMetrics = await page.evaluate(() => {
      const el = document.querySelector(".wb-agenda-capture");
      const cs = getComputedStyle(el);
      const after = getComputedStyle(el, "::after");
      return {
        h: Math.round(el.getBoundingClientRect().height),
        bg: cs.backgroundColor,
        border: cs.borderTopWidth,
        radius: cs.borderRadius,
        afterH: after.height,
      };
    });
    assert.deepEqual(idleMetrics, {
      h: 32,
      bg: "rgb(247, 247, 246)",
      border: "0px",
      radius: "8px",
      afterH: "44px",
    });

    // Open, attach file via +, type and send
    await page.click("[data-wb-cap-open]");
    await page.waitForSelector("[data-wb-cap-input]");
    const [chooser] = await Promise.all([
      page.waitForEvent("filechooser"),
      page.click("[data-wb-cap-attach]"),
    ]);
    await chooser.setFiles({ name: "checklist.txt", mimeType: "text/plain", buffer: Buffer.from("release-check") });
    await page.waitForSelector(".wb-cap-files .file:not(.busy)");
    assert.equal(hub.uploadCalls.length, 1);

    await page.fill("[data-wb-cap-input]", "检查今晚发布清单");
    await page.click("[data-wb-cap-send]");
    await page.waitForSelector('.wb-cap-expanded [data-wb-cap-open-chat][href*="?entry="]');
    await page.waitForSelector(".wb-cap-expanded .pill.info.busy");
    assert.equal(hub.sayCalls.length, 1);
    assert.match(hub.sayCalls[0].text, /检查今晚发布清单/);
    assert.match(hub.sayCalls[0].text, /附件：\n\/home\/demo\/\.duomu\/uploads\/.*checklist\.txt/);

    // Get confirmed user entry id from the "View in chat" link
    const sentHref = await page.locator("[data-wb-cap-open-chat]").getAttribute("href");
    const sentId = new URLSearchParams(sentHref.split("?")[1]).get("entry");
    assert.ok(sentId, "open-chat link carries confirmed entry id");

    // Push unrelated concurrent reply + unquoted broadcast + two sequential replies for sentId
    hub.pushEntry({ role: "collie", text: "无关回复不能显示", re: { entry: "e10", who: "你", text: "other" } });
    hub.pushEntry({ role: "collie", text: "无引用广播不能显示" });
    hub.pushEntry({ role: "collie", text: "收到，正在核对发布清单…", re: { entry: sentId, who: "你", text: "检查今晚发布清单" } });

    await page.waitForFunction(() => document.querySelector(".wb-cap-body")?.textContent?.includes("收到，正在核对发布清单…"));
    const body1 = await page.locator(".wb-cap-body").textContent();
    assert.ok(!body1.includes("无关回复不能显示"), "unrelated reply must be excluded");
    assert.ok(!body1.includes("无引用广播不能显示"), "unquoted broadcast must be excluded");

    // Second reply (final result, long text >5 lines + options)
    const longReply = [
      "发布清单核对完成，详见以下要点：",
      "1. 支付网关断线重连已通过 14 条弱网回归用例；",
      "2. 订单导出游标分页峰值内存下降 62%；",
      "3. 灰度放量计划按 5% -> 25% -> 100% 阶梯推进；",
      "4. 回滚开关已在预发演练并确认 30 秒内生效；",
      "5. 旧接口保留 7 天兼容窗口，下周三确认下线；",
      "6. 是否现在合并并进入今晚 20:00 灰度窗口？",
    ].join("\n");
    hub.pushEntry({
      role: "collie",
      text: longReply,
      re: { entry: sentId, who: "你", text: "检查今晚发布清单" },
      options: ["直接合并并走灰度", "先发报告再定"],
    }, { addPending: true });

    await page.waitForSelector(".wb-cap-opts .reply-opt");
    // Both replies visible in order
    const itemsCount = await page.locator(".wb-cap-reply-item").count();
    assert.equal(itemsCount, 2, "both progress reply and final result reply are shown");
    // Long reply clamped with expand button
    const expandBtn = page.locator("[data-wb-cap-expand]").last();
    await expandBtn.waitFor({ state: "visible" });
    await expandBtn.click();
    assert.equal(await expandBtn.getAttribute("aria-expanded"), "true");

    // Click option -> settles in Today and sends via /api/super/say
    await page.locator(".wb-cap-opts .reply-opt").first().click();
    await page.waitForSelector(".wb-cap-settled");
    assert.equal(hub.sayCalls.length, 2);
    assert.equal(hub.sayCalls[1].text, "直接合并并走灰度");
    assert.equal(hub.sayCalls[1].pick, true);

    // Navigate to main chat -> exact same user message & reply exist
    await page.click("[data-wb-cap-open-chat]");
    await page.waitForSelector("#super-thread .msg");
    const chatText = await page.locator("#super-thread").textContent();
    assert.ok(chatText.includes("检查今晚发布清单"), "main chat has the same user message");
    assert.ok(chatText.includes("发布清单核对完成"), "main chat has the same reply");

    // Back to Today and test failed send -> retry reuses exact client_id
    await page.goto(`${hub.url}/#/wb`, { waitUntil: "domcontentloaded" });
    await page.waitForSelector(".wb-cap-wrap");
    hub.setFailNextSay(true);
    await page.fill("[data-wb-cap-input]", "测试失败重试幂等");
    await page.click("[data-wb-cap-send]");
    await page.waitForSelector(".wb-cap-expanded .pill.bad");
    const failedCid = hub.sayCalls[2].client_id;
    assert.ok(failedCid, "failed send has client_id");

    await page.click("[data-wb-cap-retry]");
    await page.waitForSelector('.wb-cap-expanded [data-wb-cap-open-chat][href*="?entry="]');
    await page.waitForSelector(".wb-cap-expanded .pill.info.busy");
    assert.equal(hub.sayCalls.length, 4);
    assert.equal(hub.sayCalls[3].client_id, failedCid, "retry reuses exact same client_id");
    assert.equal(errors.length, 0, `unexpected errors: ${errors.join("; ")}`);
  } finally {
    await context.close();
    await hub.close();
  }
});

test("Behavior 3 & 4: consecutive sends show only latest; collapse stays quiet on late reply", { skip: !playwrightPath }, async () => {
  const hub = await startMockHub();
  const { context, page, errors } = await openToday(hub.url);
  try {
    await page.click("[data-wb-cap-open]");
    await page.fill("[data-wb-cap-input]", "第一条消息");
    await page.click("[data-wb-cap-send]");
    await page.waitForSelector('.wb-cap-expanded [data-wb-cap-open-chat][href*="?entry="]');
    const id1 = new URLSearchParams((await page.locator("[data-wb-cap-open-chat]").getAttribute("href")).split("?")[1]).get("entry");
    hub.pushEntry({ role: "collie", text: "第一条回复", re: { entry: id1, who: "你", text: "第一条消息" } });
    await page.waitForFunction(() => document.querySelector(".wb-cap-body")?.textContent?.includes("第一条回复"));

    // Send second follow-up message
    await page.fill("[data-wb-cap-input]", "第二条消息");
    await page.click("[data-wb-cap-send]");
    await page.waitForFunction((prev) => {
      const a = document.querySelector("[data-wb-cap-open-chat]");
      const txt = document.querySelector(".wb-cap-prompt-txt")?.textContent || "";
      return txt.includes("第二条消息") && a && a.getAttribute("href")?.includes("?entry=") && !a.getAttribute("href")?.includes(`entry=${prev}`);
    }, id1);
    const bodyText = await page.locator(".wb-cap-body").textContent();
    assert.ok(!bodyText.includes("第一条回复"), "only latest exchange is expanded inline");
    const id2 = new URLSearchParams((await page.locator("[data-wb-cap-open-chat]").getAttribute("href")).split("?")[1]).get("entry");
    assert.notEqual(id1, id2);

    // Collapse back to idle bar
    await page.click("[data-wb-cap-collapse]");
    await page.waitForSelector('.wb-cap-wrap[data-cap-mode="idle"] .wb-agenda-capture');

    // Focus another element and scroll down slightly
    await page.evaluate(() => {
      const sc = document.querySelector(".wb-agenda-scroll");
      if (sc) sc.scrollTop = 90;
      document.querySelector(".wb-agenda-mobile-days button")?.focus();
    });
    const beforeScroll = await page.evaluate(() => document.querySelector(".wb-agenda-scroll")?.scrollTop || 0);

    // 1) Plain late reply arrives for collapsed message #2 -> zero scroll jump, no expand, no focus steal
    hub.pushEntry({
      role: "collie",
      text: "收起后晚到的普通回复",
      re: { entry: id2, who: "你", text: "第二条消息" },
    });
    await page.waitForTimeout(120);
    const afterPlain = await page.evaluate(() => ({
      mode: document.querySelector(".wb-cap-wrap")?.dataset.capMode,
      focusedInCap: !!document.querySelector(".wb-cap-wrap")?.contains(document.activeElement),
      scrollTop: document.querySelector(".wb-agenda-scroll")?.scrollTop || 0,
    }));
    assert.equal(afterPlain.mode, "idle", "late reply must not auto-expand collapsed capture");
    assert.equal(afterPlain.focusedInCap, false, "late reply must not steal focus");
    assert.equal(afterPlain.scrollTop, beforeScroll, "plain late reply must not shift scroll at all");

    // 2) Late reply with pending option updates existing Today pending count without expanding capture
    // Measure the first visible reading anchor in the viewport (matching Today's
    // captureScrollAnchor after today-fold-toggle, which anchors [data-wb-anchor-key]
    // and .wb-agenda-row[data-wb-row-key] visible inside .wb-agenda-scroll).
    const anchorBefore = await page.evaluate(() => {
      const sc = document.querySelector(".wb-agenda-scroll");
      const sr = sc?.getBoundingClientRect();
      if (!sc || !sr) return null;
      const days = sc.querySelector(".wb-agenda-mobile-days");
      const dr = days?.getBoundingClientRect();
      const sticky = dr && dr.height > 0 && dr.top <= sr.top + 2 && dr.bottom > sr.top ? dr.bottom - sr.top : 0;
      const effectiveTop = sr.top + sticky;
      for (const el of sc.querySelectorAll("[data-wb-anchor-key], .wb-agenda-row[data-wb-row-key]")) {
        const rr = el.getBoundingClientRect();
        if (rr.height <= 0 || rr.bottom <= effectiveTop + 1 || rr.top >= sr.bottom - 1) continue;
        const ak = el.getAttribute("data-wb-anchor-key");
        const rk = el.getAttribute("data-wb-row-key");
        return { attr: ak ? "data-wb-anchor-key" : "data-wb-row-key", key: ak || rk, top: Math.round(rr.top) };
      }
      return null;
    });
    hub.pushEntry({
      role: "collie",
      text: "收起后晚到的待确认回复",
      re: { entry: id2, who: "你", text: "第二条消息" },
      options: ["知道了"],
    }, { addPending: true });

    // Wait for Today's existing pending count to reflect the new pending item (1 -> 2)
    await page.waitForFunction(() => document.querySelector(".wb-agenda-sub")?.textContent?.includes("2"));

    // Capture bar MUST stay idle, not steal focus, and keep existing scroll anchor steady
    const afterState = await page.evaluate((anchor) => {
      const sc = document.querySelector(".wb-agenda-scroll");
      const el = anchor && sc ? sc.querySelector(`[${anchor.attr}="${CSS.escape(anchor.key)}"]`) : null;
      return {
        mode: document.querySelector(".wb-cap-wrap")?.dataset.capMode,
        focusedInCap: !!document.querySelector(".wb-cap-wrap")?.contains(document.activeElement),
        anchorTop: el ? Math.round(el.getBoundingClientRect().top) : null,
      };
    }, anchorBefore);
    assert.equal(afterState.mode, "idle", "late pending reply must not auto-expand collapsed capture");
    assert.equal(afterState.focusedInCap, false, "late pending reply must not steal focus");
    assert.ok(anchorBefore !== null && afterState.anchorTop !== null, "visible scroll anchor must exist before and after late pending reply");
    assert.ok(Math.abs(afterState.anchorTop - anchorBefore.top) <= 4, `anchor row stays steady (before=${anchorBefore.top}, after=${afterState.anchorTop})`);

    // Verify neither message #1 nor #2 was lost in main chat
    await page.goto(`${hub.url}/#/collie`, { waitUntil: "domcontentloaded" });
    await page.waitForSelector("#super-thread .msg");
    const threadText = await page.locator("#super-thread").textContent();
    assert.ok(threadText.includes("第一条消息") && threadText.includes("第二条消息"), "no messages lost");
    assert.equal(errors.length, 0);
  } finally {
    await context.close();
    await hub.close();
  }
});

test("Behavior 5 & 6: draft survives tab switch & reload, no duplicate send, IME guard, keyboard visibility, i18n, and responsive viewports", { skip: !playwrightPath }, async () => {
  const hub = await startMockHub();
  const { context, page, errors } = await openToday(hub.url);
  try {
    // Draft survives tab switch and full reload
    await page.click("[data-wb-cap-open]");
    await page.fill("[data-wb-cap-input]", "未发送草稿保留验证");
    await page.goto(`${hub.url}/#/collie`, { waitUntil: "domcontentloaded" });
    await page.waitForSelector("#v-duomu:not([hidden])");
    await page.goto(`${hub.url}/#/wb`, { waitUntil: "domcontentloaded" });
    await page.waitForSelector("[data-wb-cap-input]");
    assert.equal(await page.locator("[data-wb-cap-input]").inputValue(), "未发送草稿保留验证");

    await page.reload({ waitUntil: "domcontentloaded" });
    await page.waitForSelector("[data-wb-cap-input]");
    assert.equal(await page.locator("[data-wb-cap-input]").inputValue(), "未发送草稿保留验证");

    // Chinese IME Enter must NOT submit while composing
    await page.locator("[data-wb-cap-input]").focus();
    await page.evaluate(() => {
      const ta = document.querySelector("[data-wb-cap-input]");
      ta.dispatchEvent(new CompositionEvent("compositionstart", { data: "nihao" }));
      ta.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", keyCode: 229, bubbles: true, cancelable: true }));
    });
    assert.equal(hub.sayCalls.length, 0, "IME Enter must not send");

    // Keyboard shrink keeps capture bar visible in viewport
    await page.setViewportSize({ width: 390, height: 460 });
    await page.locator("[data-wb-cap-input]").focus();
    await page.waitForTimeout(100);
    const box = await page.locator(".wb-cap-bar").boundingBox();
    assert.ok(box && box.y >= 0 && box.y + box.height <= 460, "capture bar remains visible above keyboard");
    await page.setViewportSize({ width: 390, height: 844 });

    // End composition, then Enter submits once
    await page.evaluate(() => {
      const ta = document.querySelector("[data-wb-cap-input]");
      ta.dispatchEvent(new CompositionEvent("compositionend", { data: "你好" }));
    });
    await page.waitForTimeout(60);
    await page.locator("[data-wb-cap-input]").press("Enter");
    await page.waitForSelector('.wb-cap-expanded [data-wb-cap-open-chat][href*="?entry="]');
    assert.equal(hub.sayCalls.length, 1);

    // Reload + SSE reconnect must NOT duplicate the sent message
    hub.closeAllSSE();
    await page.reload({ waitUntil: "domcontentloaded" });
    await page.waitForSelector(".wb-cap-expanded");
    assert.equal(hub.sayCalls.length, 1, "reload/reconnect must never re-send");

    // Instant zh -> en i18n switch
    await page.evaluate(() => globalThis.DuomuI18n?.setLang?.("en"));
    await page.waitForFunction(() => document.querySelector("[data-wb-cap-open-chat]")?.textContent?.includes("View in chat"));
    assert.ok((await page.locator("[data-wb-cap-collapse]").textContent()).includes("Collapse"));
    await page.evaluate(() => globalThis.DuomuI18n?.setLang?.("zh"));
    await page.waitForFunction(() => document.querySelector("[data-wb-cap-open-chat]")?.textContent?.includes("在对话里看"));

    // Check responsive viewports in both themes: zero overflow & 32px desktop controls
    for (const theme of ["light", "dark"]) {
      await page.addInitScript((t) => localStorage.setItem("duomu.theme", JSON.stringify(t)), theme);
      await page.reload({ waitUntil: "domcontentloaded" });
      await page.waitForSelector(".wb-cap-expanded");
      assert.equal(await page.evaluate(() => document.documentElement.dataset.theme), theme);
      for (const vp of [
        { width: 673, height: 740, isMobile: true },
        { width: 667, height: 375, isMobile: true },
        { width: 1440, height: 900, isMobile: false },
      ]) {
        await page.setViewportSize({ width: vp.width, height: vp.height });
        await page.waitForTimeout(100);
        const overflow = await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth + 1);
        assert.equal(overflow, false, `no horizontal overflow at ${vp.width}x${vp.height}`);
        if (vp.width === 1440) {
          const sendH = await page.locator("[data-wb-cap-send]").evaluate((el) => Math.round(el.getBoundingClientRect().height));
          assert.equal(sendH, 32, "desktop send button stays 32px (no 44px inflation)");
        }
      }
    }
    assert.equal(errors.length, 0);
  } finally {
    await context.close();
    await hub.close();
  }
});

test("R1 P1-1: unquoted turn_reply_to shows inline, proactive stays out, legacy hub avoids infinite spinner", { skip: !playwrightPath }, async () => {
  const hub = await startMockHub();
  const { context, page, errors } = await openToday(hub.url);
  try {
    await page.click("[data-wb-cap-open]");
    await page.fill("[data-wb-cap-input]", "查一下不带引用的回复");
    await page.click("[data-wb-cap-send]");
    await page.waitForSelector('.wb-cap-expanded [data-wb-cap-open-chat][href*="?entry="]');
    const id1 = new URLSearchParams((await page.locator("[data-wb-cap-open-chat]").getAttribute("href")).split("?")[1]).get("entry");

    // Proactive / timer-only reply (no re, no turn_reply_to) must NOT display as answer
    hub.pushEntry({ role: "collie", text: "定时巡检主动消息" });
    await page.waitForTimeout(150);
    const bodyAfterProactive = await page.locator(".wb-cap-body").textContent();
    assert.ok(!bodyAfterProactive.includes("定时巡检主动消息"), "proactive reply must not leak into inline capture");
    // Legacy hub fallback: stops spinning on 处理中 and offers View in chat cue
    assert.equal(await page.locator(".wb-cap-expanded .pill.info.busy").count(), 0, "must not spin forever when newer unattributed collie reply arrived");
    assert.ok(await page.locator("[data-wb-cap-legacy-hint]").isVisible(), "shows calm view-in-chat hint for legacy unattributed replies");

    // Now an attributed unquoted reply (turn_reply_to = id1, re = null) arrives -> renders inline!
    hub.pushEntry({ role: "collie", text: "好的，不带 --re 也能精准显示", turn_reply_to: id1 });
    await page.waitForFunction(() => document.querySelector(".wb-cap-body")?.textContent?.includes("好的，不带 --re 也能精准显示"));
    assert.equal(await page.locator("[data-wb-cap-legacy-hint]").count(), 0);
    assert.equal(errors.length, 0, `unexpected errors: ${errors.join("; ")}`);
  } finally {
    await context.close();
    await hub.close();
  }
});

test("R1 P1-2: real CDP IME typing while prior send finishes does not duplicate text or stick composing", { skip: !playwrightPath }, async () => {
  const hub = await startMockHub();
  const { context, page, errors } = await openToday(hub.url);
  const cdp = await context.newCDPSession(page);
  try {
    await page.click("[data-wb-cap-open]");
    const release = hub.holdNextSay();
    await page.fill("[data-wb-cap-input]", "第一条慢请求");
    await page.click("[data-wb-cap-send]");
    await page.waitForSelector(".wb-cap-expanded [data-wb-cap-input]");

    // Start real IME composition in the follow-up input while send #1 is still in flight
    await page.locator("[data-wb-cap-input]").focus();
    await cdp.send("Input.imeSetComposition", { text: "nihao", selectionStart: 5, selectionEnd: 5 });
    // Release send #1 mid-composition!
    release();
    await page.waitForTimeout(250);

    // Finish IME composition cleanly with "你好"
    await cdp.send("Input.insertText", { text: "你好" });
    await page.waitForTimeout(100);

    const val = await page.locator("[data-wb-cap-input]").inputValue();
    assert.equal(val, "你好", `IME text must not duplicate to nihao你好, got: ${JSON.stringify(val)}`);

    // Enter must submit message #2 cleanly (composing was NOT stuck true)
    await page.locator("[data-wb-cap-input]").press("Enter");
    await page.waitForFunction(() => document.querySelector(".wb-cap-prompt-txt")?.textContent?.includes("你好"));
    assert.equal(hub.sayCalls.length, 2, "Enter after IME must send second message");

    // Today page must NOT be frozen by stuck composing
    hub.pushEntry({ role: "collie", text: "新增待确认项", options: ["好"] }, { addPending: true });
    await page.waitForFunction(() => document.querySelector(".wb-agenda-sub")?.textContent?.includes("2"));

    // Custom-reply ("自己写") IME composition while a new reply arrives must also stay intact
    const id2 = new URLSearchParams((await page.locator("[data-wb-cap-open-chat]").getAttribute("href")).split("?")[1]).get("entry");
    hub.pushEntry({ role: "collie", text: "请确认方案", turn_reply_to: id2, options: ["甲", "乙"] }, { addPending: true });
    await page.waitForSelector("[data-wb-cap-write]");
    await page.click("[data-wb-cap-write]");
    await page.waitForSelector("[data-wb-cap-custom-input]");
    await page.locator("[data-wb-cap-custom-input]").focus();
    await cdp.send("Input.imeSetComposition", { text: "fangan", selectionStart: 6, selectionEnd: 6 });
    hub.pushEntry({ role: "collie", text: "补充说明：也可以自定义", turn_reply_to: id2 });
    await page.waitForTimeout(150);
    await cdp.send("Input.insertText", { text: "方案" });
    await page.waitForTimeout(100);
    const customVal = await page.locator("[data-wb-cap-custom-input]").inputValue();
    assert.equal(customVal, "方案", `custom-reply IME must not corrupt text, got: ${JSON.stringify(customVal)}`);
    assert.equal(errors.length, 0, `unexpected errors: ${errors.join("; ")}`);
  } finally {
    await context.close();
    await hub.close();
  }
});

test("R1 P1-3, P1-4, P1-5, P1-6: edit-failed preserves attachments & merges draft, unknown forbids edit & survives reload with idempotent retry, attachment drafts persist", { skip: !playwrightPath }, async () => {
  const hub = await startMockHub();
  const { context, page, errors } = await openToday(hub.url);
  try {
    // P1-6: Unsent attachment + text survive full page reload
    await page.click("[data-wb-cap-open]");
    const [chooser1] = await Promise.all([
      page.waitForEvent("filechooser"),
      page.click("[data-wb-cap-attach]"),
    ]);
    await chooser1.setFiles({ name: "spec.md", mimeType: "text/markdown", buffer: Buffer.from("draft-body") });
    await page.waitForSelector(".wb-cap-files .file:not(.busy)");
    await page.fill("[data-wb-cap-input]", "草稿带附件");
    await page.waitForTimeout(200);

    await page.reload({ waitUntil: "domcontentloaded" });
    await page.waitForSelector("[data-wb-cap-input]");
    assert.equal(await page.locator("[data-wb-cap-input]").inputValue(), "草稿带附件");
    await page.waitForSelector(".wb-cap-files .file:not(.busy)");
    assert.match(await page.locator(".wb-cap-files").textContent(), /spec\.md/);

    // P1-3a: Text + attachment fails with explicit 400 (failed) -> type new draft -> 改字 restores attachment & merges text
    hub.setFailNextSay(true, 400);
    await page.click("[data-wb-cap-send]");
    await page.waitForSelector(".wb-cap-expanded .pill.bad");
    assert.equal(await page.locator("[data-wb-cap-edit]").count(), 1, "explicit 400 failed shows 改字");
    // P2-6: prompt line must NOT say (添加附件)
    const promptLine = await page.locator(".wb-cap-prompt-line").textContent();
    assert.ok(!promptLine.includes("添加附件"), `prompt line must not misuse button label, got: ${promptLine}`);

    await page.fill("[data-wb-cap-input]", "补充一句新内容");
    await page.click("[data-wb-cap-edit]");
    await page.waitForSelector(".wb-cap-files .file:not(.busy)");
    assert.match(await page.locator(".wb-cap-files").textContent(), /spec\.md/, "改字 must restore failed attachment");
    const merged = await page.locator("[data-wb-cap-input]").inputValue();
    assert.ok(merged.includes("草稿带附件") && merged.includes("补充一句新内容"), `改字 must merge instead of overwrite, got: ${merged}`);

    // P1-3b: Attachment-only send fails (400) -> 改字 restores attachment with empty text (no server path leak!)
    await page.fill("[data-wb-cap-input]", "");
    hub.setFailNextSay(true, 400);
    await page.click("[data-wb-cap-send]");
    await page.waitForSelector("[data-wb-cap-edit]");
    await page.click("[data-wb-cap-edit]");
    await page.waitForSelector(".wb-cap-files .file:not(.busy)");
    const attOnlyText = await page.locator("[data-wb-cap-input]").inputValue();
    assert.equal(attOnlyText, "", `attachment-only 改字 must not leak server path, got: ${attOnlyText}`);
    await page.click("[data-wb-cap-file-rm]");

    // P1-4 & P1-5: Lost response (server saved message, returned 500, SSE silent) -> unknown state:
    // 1) NO 改字 button; 2) survives reload as 未确认送达 (not infinite 发送中); 3) Retry reuses exact client_id -> only 1 entry!
    hub.setLostResponseNextSay(true);
    await page.fill("[data-wb-cap-input]", "防重复发送测试");
    await page.click("[data-wb-cap-send]");
    await page.waitForSelector(".wb-cap-expanded .pill.bad");
    assert.equal(await page.locator("[data-wb-cap-edit]").count(), 0, "unknown state must NOT offer 改字");
    assert.equal(await page.locator("[data-wb-cap-retry]").count(), 1, "unknown state must offer 重试");
    const lostCid = hub.sayCalls[hub.sayCalls.length - 1].client_id;

    // Reload while pendingSays is lost from memory!
    hub.closeAllSSE();
    // Simulate hub NOT having returned the entry in initial snapshot yet by checking unknown recovery on fresh failure too:
    await page.reload({ waitUntil: "domcontentloaded" });
    await page.waitForSelector(".wb-cap-expanded");
    // Here hub already saved it -> after reload it resolves to confirmed entry!
    // Now test a genuinely unsaved 500 failure followed by reload -> must show 未确认送达 + 重试, NOT 发送中!
    hub.setFailNextSay(true, 500);
    await page.fill("[data-wb-cap-input]", "失败后刷新恢复测试");
    await page.click("[data-wb-cap-send]");
    await page.waitForSelector(".wb-cap-expanded .pill.bad");
    const unsavedCid = hub.sayCalls[hub.sayCalls.length - 1].client_id;
    await page.reload({ waitUntil: "domcontentloaded" });
    await page.waitForSelector(".wb-cap-expanded .pill.bad");
    assert.equal(await page.locator(".wb-cap-expanded .pill.info.busy").count(), 0, "failed send after reload must not stay stuck in 发送中");
    assert.equal(await page.locator("[data-wb-cap-retry]").count(), 1, "failed send after reload must still allow retry");
    await page.click("[data-wb-cap-retry]");
    await page.waitForSelector('.wb-cap-expanded [data-wb-cap-open-chat][href*="?entry="]');
    assert.equal(hub.sayCalls[hub.sayCalls.length - 1].client_id, unsavedCid, "post-reload retry must reuse exact original client_id");

    // Verify lost-response message appeared ONLY ONCE in hub entries
    const dupes = hub.getEntries().filter((e) => e.role === "user" && e.client_id === lostCid);
    assert.equal(dupes.length, 1, "lost response must never create duplicate entries");
    assert.equal(errors.length, 0, `unexpected errors: ${errors.join("; ")}`);
  } finally {
    await context.close();
    await hub.close();
  }
});

test("R1 P2-2, P2-3, P2-4: reply scrollTop preserved on new reply, touch input >=16px, idle bar at 300px matches main", { skip: !playwrightPath }, async () => {
  const hub = await startMockHub();
  const { context, page, errors } = await openToday(hub.url, { width: 300, height: 844, isMobile: true, hasTouch: true });
  try {
    // P2-4: Idle bar at 300px does not force nowrap/ellipsis override
    const idleSpan = await page.locator(".wb-agenda-capture > span").evaluate((el) => {
      const cs = getComputedStyle(el);
      return { whiteSpace: cs.whiteSpace, overflow: cs.overflow };
    });
    assert.equal(idleSpan.whiteSpace, "normal", "idle bar span at 300px must match main (no nowrap override)");

    // P2-3: Touch input font-size >= 16px to prevent iOS Safari focus zoom
    await page.setViewportSize({ width: 390, height: 844 });
    await page.click("[data-wb-cap-open]");
    const fontSize = await page.locator("[data-wb-cap-input]").evaluate((el) => parseFloat(getComputedStyle(el).fontSize));
    assert.ok(fontSize >= 16, `touch capture input font-size must be >=16px, got ${fontSize}px`);

    // P2-2: Scrolling reply body down is preserved when a new reply arrives
    await page.fill("[data-wb-cap-input]", "测试回复滚动不回顶");
    await page.click("[data-wb-cap-send]");
    await page.waitForSelector('.wb-cap-expanded [data-wb-cap-open-chat][href*="?entry="]');
    const id = new URLSearchParams((await page.locator("[data-wb-cap-open-chat]").getAttribute("href")).split("?")[1]).get("entry");
    for (let i = 1; i <= 5; i++) {
      hub.pushEntry({ role: "collie", text: `阶段 ${i}：\n第一行内容\n第二行内容\n第三行内容`, turn_reply_to: id });
    }
    await page.waitForFunction(() => document.querySelectorAll(".wb-cap-reply-item").length === 5);
    await page.evaluate(() => {
      const body = document.querySelector(".wb-cap-body");
      body.scrollTop = 96;
    });
    const beforeTop = await page.evaluate(() => document.querySelector(".wb-cap-body").scrollTop);
    assert.ok(beforeTop >= 80, `expected body to scroll, got ${beforeTop}`);

    hub.pushEntry({ role: "collie", text: "阶段 6：新来一条回复", turn_reply_to: id });
    await page.waitForFunction(() => document.querySelectorAll(".wb-cap-reply-item").length === 6);
    const afterTop = await page.evaluate(() => document.querySelector(".wb-cap-body").scrollTop);
    assert.ok(Math.abs(afterTop - beforeTop) <= 4, `new reply must preserve scrollTop (before=${beforeTop}, after=${afterTop})`);
    assert.equal(errors.length, 0, `unexpected errors: ${errors.join("; ")}`);
  } finally {
    await context.close();
    await hub.close();
  }
});

test("R2 P1-2: aged (>24h) attachment draft probes HEAD /api/file?uploads=1, re-uploads on 404, blocks on 503 and recovers", { skip: !playwrightPath }, async () => {
  const hub = await startMockHub();
  const { context, page, errors } = await openToday(hub.url);
  try {
    await page.click("[data-wb-cap-open]");
    const [chooser] = await Promise.all([
      page.waitForEvent("filechooser"),
      page.click("[data-wb-cap-attach]"),
    ]);
    await chooser.setFiles({
      name: "aged-report.md",
      mimeType: "text/markdown",
      buffer: Buffer.from("stale-attachment-content"),
    });
    await page.waitForSelector(".wb-cap-files .file:not(.busy)");
    await page.fill("[data-wb-cap-input]", "帮我看下这份过期附件");
    await page.waitForTimeout(250);

    assert.equal(hub.uploadCalls.length, 1);
    const oldPath = hub.uploadCalls[0].path;
    const agedAt = noonNow() - 48 * 3600 * 1000;

    // Age uploadedAt to 48h ago in localStorage & IndexedDB, and simulate Hub 24h GC removing oldPath.
    await page.evaluate(async (ts) => {
      const raw = localStorage.getItem("duomu.draft-wb-capture");
      if (raw) {
        const parsed = JSON.parse(raw);
        for (const f of parsed.files || []) f.uploadedAt = ts;
        localStorage.setItem("duomu.draft-wb-capture", JSON.stringify(parsed));
      }
      const dbs = await indexedDB.databases?.();
      for (const info of dbs || []) {
        if (!info.name) continue;
        await new Promise((resolve) => {
          const req = indexedDB.open(info.name);
          req.onsuccess = () => {
            const db = req.result;
            if (!db.objectStoreNames.contains("draftParts")) { db.close(); resolve(); return; }
            const tx = db.transaction("draftParts", "readwrite");
            const st = tx.objectStore("draftParts");
            const cur = st.openCursor();
            cur.onsuccess = () => {
              const c = cur.result;
              if (!c) return;
              if (Array.isArray(c.value) && c.key?.[1] === "files") {
                const updated = c.value.map((f) => ({ ...f, uploadedAt: ts }));
                c.update(updated);
              }
              c.continue();
            };
            tx.oncomplete = () => { db.close(); resolve(); };
            tx.onerror = () => { db.close(); resolve(); };
          };
          req.onerror = () => resolve();
        });
      }
    }, agedAt);
    hub.deleteUploadPath(oldPath);

    // Reload so attachment is restored after >24h.
    await page.reload({ waitUntil: "domcontentloaded" });
    await page.waitForSelector(".wb-cap-files .file:not(.busy)");
    await page.waitForTimeout(150);

    // 1) Transient HEAD 503 must fail closed (block send, mark file err, preserve draft).
    hub.setFileHeadOverrideStatus(503);
    await page.click("[data-wb-cap-send]");
    await page.waitForSelector(".wb-cap-files .file.err");
    assert.equal(hub.sayCalls.length, 0, "HEAD 503 must block send and not emit stale path");
    assert.ok(hub.fileHeadCalls.some((c) => c.path === oldPath && c.uploads === "1"), "must probe HEAD /api/file?uploads=1");

    // 2) Server recovers -> HEAD returns 404 (GC'd) -> re-uploads from IndexedDB Blob -> sends NEW path!
    hub.setFileHeadOverrideStatus(0);
    await page.click("[data-wb-cap-send]");
    await page.waitForSelector('.wb-cap-expanded [data-wb-cap-open-chat][href*="?entry="]');

    assert.equal(hub.uploadCalls.length, 2, "404 on HEAD must trigger transparent re-upload");
    assert.equal(hub.uploadCalls[1].body, "stale-attachment-content", "re-upload must use real local Blob from IndexedDB");
    const newPath = hub.uploadCalls[1].path;
    assert.notEqual(newPath, oldPath);
    assert.equal(hub.sayCalls.length, 1);
    assert.ok(hub.sayCalls[0].text.includes(newPath), `sent message must contain fresh path ${newPath}, got: ${hub.sayCalls[0].text}`);
    assert.ok(!hub.sayCalls[0].text.includes(oldPath), `sent message must NOT contain GC'd stale path ${oldPath}`);
    const unexpected = errors.filter((e) => !/status of (404|503)\b/.test(e));
    assert.equal(unexpected.length, 0, `unexpected errors: ${unexpected.join("; ")}`);
  } finally {
    await context.close();
    await hub.close();
  }
});

// ── Nothing typed or attached is ever lost ─────────────────────────────────
// Every cell of content × interruption: what the hub got, what the box holds,
// and what a reload brings back. "L" is typed after Send was pressed.
test("no loss · a word being composed survives content coming back", { skip: !playwrightPath }, async () => {
  const hub = await startMockHub();
  const { context, page, net } = await lossPage(hub);
  try {
    await compose(page, "both");
    await reload(page);
    net.head = "hold";
    await press(page);
    await page.locator(INPUT).focus();
    const cdp = await context.newCDPSession(page);
    await cdp.send("Input.imeSetComposition", { text: "nihao", selectionStart: 5, selectionEnd: 5 });
    hub.setFileHeadOverrideStatus(503);
    net.release("head");
    await pause(300);
    assert.deepEqual(await box(page), { text: "nihao", files: [] }, "the box is left alone meanwhile");
    await cdp.send("Input.insertText", { text: "你好" });
    await page.waitForSelector(`${FILE_CHIP}.err`);
    assert.deepEqual(await box(page), unsent("both", "你好"));
    await reload(page);
    assert.deepEqual(await box(page), unsent("both", "你好"));
  } finally {
    await context.close();
    await hub.close();
  }
});

test("no loss · an own answer that is refused goes back into its box, and drafts of it stay", { skip: !playwrightPath }, async () => {
  const hub = await startMockHub();
  const { context, page, net } = await lossPage(hub);
  try {
    await compose(page, "text");
    await press(page);
    await page.waitForSelector(DELIVERED);
    const id = new URLSearchParams((await page.locator("[data-wb-cap-open-chat]").getAttribute("href")).split("?")[1]).get("entry");
    hub.pushEntry({ role: "collie", text: "选哪个", turn_reply_to: id, options: ["甲", "乙"] }, { addPending: true });
    const write = "[data-wb-cap-write]", own = "[data-wb-cap-custom-input]";
    await page.click(write);
    await page.fill(own, "我自己的答案");
    await page.click(write);
    await reload(page);
    await page.click(write);
    assert.equal(await page.locator(own).inputValue(), "我自己的答案", "closing the box and reloading keep it");
    net.say = "refuse";
    await page.click("[data-wb-cap-custom-send]");
    await pause(300);
    assert.equal(await page.locator(own).inputValue(), "我自己的答案", "refused: the words are back");
    net.say = "";
    await page.click("[data-wb-cap-custom-send]");
    await page.waitForSelector(".wb-cap-settled");
    assert.deepEqual(received(hub).map((m) => m.text), [TEXT, "我自己的答案"]);
  } finally {
    await context.close();
    await hub.close();
  }
});

test("no loss · storage that never answers does not hold the message back", { skip: !playwrightPath }, async () => {
  const hub = await startMockHub();
  const context = await newContext({ viewport: { width: 390, height: 844 }, locale: "zh-CN", serviceWorkers: "block" });
  await context.addInitScript(() => { IDBFactory.prototype.open = () => ({}); });
  const { page } = await lossPage(hub, { context });
  try {
    await compose(page, "text");
    await press(page);
    await page.waitForSelector(DELIVERED);
    assert.deepEqual(received(hub), [message("text")]);
  } finally {
    await context.close();
    await hub.close();
  }
});

test("no loss · attachments go to the computer Duomu runs on", { skip: !playwrightPath }, async () => {
  const hub = await startMockHub();
  const context = await newContext({ viewport: { width: 390, height: 844 }, locale: "zh-CN", serviceWorkers: "block" });
  hub.setRouterMachine("studio");
  const { page } = await lossPage(hub, { context });
  try {
    await compose(page, "both");
    await press(page);
    await page.waitForSelector(DELIVERED);
    assert.deepEqual(hub.uploadCalls.map((u) => u.machine), ["studio"]);
  } finally {
    await context.close();
    await hub.close();
  }
});

test("no loss · retrying a refused message keeps the uploaded attachment", { skip: !playwrightPath }, async () => {
  const hub = await startMockHub();
  const { context, page, net } = await lossPage(hub);
  try {
    net.say = "refuse";
    await compose(page, "both");
    await press(page);
    await page.waitForSelector(BAD);
    net.say = "";
    await page.click("[data-wb-cap-retry]");
    await page.waitForSelector(DELIVERED);
    assert.deepEqual(received(hub), [message("both")]);
    assert.equal(hub.uploadCalls.length, 1);
  } finally {
    await context.close();
    await hub.close();
  }
});

test("no loss · editing a refused message keeps its attachments in front of the newer ones", { skip: !playwrightPath }, async () => {
  const hub = await startMockHub();
  const { context, page, net } = await lossPage(hub);
  const attach = async (name, tab = page) => {
    const [chooser] = await Promise.all([tab.waitForEvent("filechooser"), tab.click("[data-wb-cap-attach]")]);
    await chooser.setFiles({ name, mimeType: "text/plain", buffer: Buffer.from(`body of ${name}`) });
    await tab.waitForFunction((n) => [...document.querySelectorAll(".wb-cap-files .file:not(.busy) .fn")].some((e) => e.textContent === n), name);
  };
  try {
    await page.click("[data-wb-cap-open]");
    await attach("a.txt");
    await page.fill(INPUT, "图一");
    net.say = "refuse";
    await press(page);
    await page.waitForSelector(BAD);
    await attach("b.txt");
    await page.fill(INPUT, "图二");
    await pause(400);
    const { page: other } = await lossPage(hub, { context });
    await attach("c.txt", other);
    await pause(400);
    await page.bringToFront();
    await page.click("[data-wb-cap-edit]");
    const both = { text: "图一\n图二", files: ["a.txt", "b.txt", "c.txt"] };
    assert.deepEqual(await box(page), both);
    await pause(400);
    assert.deepEqual(await box(page), both, "still in order once it is stored");
    await reload(page);
    assert.deepEqual(await box(page), both, "and after a reload");
    net.say = "";
    await press(page);
    await page.waitForSelector(DELIVERED);
    assert.deepEqual(received(hub), [{ text: both.text, files: ["body of a.txt", "body of b.txt", "body of c.txt"] }]);
  } finally {
    await context.close();
    await hub.close();
  }
});

test("no loss · a refused own answer is there again after collapsing the card and reloading", { skip: !playwrightPath }, async () => {
  const hub = await startMockHub();
  const { context, page, net } = await lossPage(hub);
  const own = "[data-wb-cap-custom-input]", answer = "我自己的答案";
  try {
    await compose(page, "text");
    await press(page);
    await page.waitForSelector(DELIVERED);
    const id = new URLSearchParams((await page.locator("[data-wb-cap-open-chat]").getAttribute("href")).split("?")[1]).get("entry");
    hub.pushEntry({ role: "collie", text: "选哪个", turn_reply_to: id, options: ["甲", "乙"] }, { addPending: true });
    await page.click("[data-wb-cap-write]");
    await page.fill(own, answer);
    net.say = "refuse";
    await page.click("[data-wb-cap-custom-send]");
    await page.waitForSelector(own);
    await page.click("[data-wb-cap-collapse]");
    await reload(page);
    hub.pushEntry({ role: "collie", text: "迟到的回复", turn_reply_to: id });
    await pause(300);
    assert.equal(await page.locator("[data-wb-cap-open]").count(), 1, "stays collapsed until it is opened");
    await page.click("[data-wb-cap-open]");
    await page.waitForSelector(own, { timeout: 2000 });
    assert.equal(await page.locator(own).inputValue(), answer);
    net.say = "";
    await page.click("[data-wb-cap-custom-send]");
    await page.waitForSelector(".wb-cap-settled");
    assert.deepEqual(received(hub).map((m) => m.text), [TEXT, answer]);
    await page.click("[data-wb-cap-collapse]");
    await page.click("[data-wb-cap-open]");
    assert.deepEqual(await box(page), empty);
    assert.equal(await page.locator(".wb-cap-expanded").count(), 0, "an answered card does not come back");
  } finally {
    await context.close();
    await hub.close();
  }
});

// Send tapped while a word is still being composed. The keyboard commits it some time after the box loses focus.
const SPELLING = "nihao", WORD = "你好";
const tapOn = async (page, selector) => {
  const at = await page.locator(selector).boundingBox();
  await page.touchscreen.tap(at.x + at.width / 2, at.y + at.height / 2);
};
async function composeWord(page, selector, { commitAfter, order }) {
  await page.locator(selector).tap();
  await page.locator(selector).evaluate((ta, { spelling, word, commitAfter, order }) => {
    ta.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true, data: "" }));
    ta.value = spelling;
    ta.dispatchEvent(new InputEvent("input", { bubbles: true, isComposing: true }));
    if (commitAfter == null) return;
    const fire = {
      input: () => { ta.value = word; ta.dispatchEvent(new InputEvent("input", { bubbles: true })); },
      compositionend: () => ta.dispatchEvent(new CompositionEvent("compositionend", { bubbles: true, data: word })),
    };
    ta.addEventListener("blur", () => setTimeout(() => { for (const step of order.split(", ")) fire[step](); }, commitAfter), { once: true });
  }, { spelling: SPELLING, word: WORD, commitAfter, order });
}
const arrived = async (hub, count) => {
  const until = Date.now() + 8000;
  while (received(hub).length < count && Date.now() < until) await pause(20);
  await pause(300); // a second copy would show up here
  return received(hub).map((m) => m.text);
};
const COMPOSED_SENDS = {
  "one tap": { commitAfter: 45 },
  "two quick taps": { commitAfter: 175, then: (page) => tapOn(page, SEND) },
  "tap, then Enter": { commitAfter: 175, then: async (page) => { await page.locator(SEND).focus(); await page.keyboard.press("Enter"); } },
  "slow commit": { commitAfter: 600 },
  "no commit": { commitAfter: null },
};
for (const order of ["input, compositionend", "compositionend, input"]) {
  test(`a word still being composed is sent once, as committed · ${order}`, { skip: !playwrightPath }, async () => {
    const hub = await startMockHub();
    const { context, page } = await lossPage(hub);
    try {
      await page.click("[data-wb-cap-open]");
      const expected = [];
      for (const [name, { commitAfter, then }] of Object.entries(COMPOSED_SENDS)) {
        await composeWord(page, INPUT, { commitAfter, order });
        await tapOn(page, SEND);
        await then?.(page);
        if (commitAfter == null) {
          await pause(1500);
          assert.deepEqual(received(hub).map((m) => m.text), expected, `${name}: the spelling is not sent by itself`);
          assert.deepEqual(await box(page), { text: SPELLING, files: [] }, `${name}: the text stays`);
          await tapOn(page, SEND);
        }
        expected.push(commitAfter == null ? SPELLING : WORD);
        assert.deepEqual(await arrived(hub, expected.length), expected, name);
        await page.waitForSelector(DELIVERED);
        assert.deepEqual(await box(page), empty, name);
      }

      const id = new URLSearchParams((await page.locator("[data-wb-cap-open-chat]").getAttribute("href")).split("?")[1]).get("entry");
      hub.pushEntry({ role: "collie", text: "选哪个", turn_reply_to: id, options: ["甲", "乙"] }, { addPending: true });
      await page.click("[data-wb-cap-write]");
      await composeWord(page, "[data-wb-cap-custom-input]", { commitAfter: 300, order });
      await tapOn(page, "[data-wb-cap-custom-send]");
      expected.push(WORD);
      assert.deepEqual(await arrived(hub, expected.length), expected, "an own answer");
    } finally {
      await context.close();
      await hub.close();
    }
  });
}

test("a reply that arrives while an own answer waits for its word shows up without dropping the answer", { skip: !playwrightPath }, async () => {
  const hub = await startMockHub();
  const { context, page } = await lossPage(hub);
  const own = "[data-wb-cap-custom-input]", ownSend = "[data-wb-cap-custom-send]";
  const replyShown = (text) => page.waitForFunction((t) => document.querySelector("[data-wb-cap-reply-region]")?.textContent.includes(t), text);
  try {
    await compose(page, "text");
    await press(page);
    await page.waitForSelector(DELIVERED);
    const id = new URLSearchParams((await page.locator("[data-wb-cap-open-chat]").getAttribute("href")).split("?")[1]).get("entry");
    const ask = async (text) => {
      hub.pushEntry({ role: "collie", text, turn_reply_to: id, options: ["甲", "乙"] }, { addPending: true });
      await replyShown(text);
      await page.locator("[data-wb-cap-write]").last().click();
    };
    const expected = [TEXT];

    for (const [name, early] of [["补充：点发送之后才到", false], ["补充：还在输入时就到", true]]) {
      const push = () => hub.pushEntry({ role: "collie", text: name, turn_reply_to: id });
      await ask(`问题（${name}）`);
      await composeWord(page, own, { commitAfter: 600, order: "input, compositionend" });
      if (early) { push(); await pause(300); }
      await tapOn(page, ownSend);
      if (!early) push();
      expected.push(WORD);
      assert.deepEqual(await arrived(hub, expected.length), expected, name);
      await replyShown(name);
    }

    await ask("不落词的问题");
    await composeWord(page, own, { commitAfter: null });
    await tapOn(page, ownSend);
    hub.pushEntry({ role: "collie", text: "补充：一直不落词", turn_reply_to: id });
    await replyShown("补充：一直不落词"); // though the word never comes
    assert.equal(await page.locator(own).inputValue(), SPELLING, "the answer stays");
    assert.deepEqual(received(hub).map((m) => m.text), expected);
    await tapOn(page, ownSend);
    expected.push(SPELLING);
    assert.deepEqual(await arrived(hub, expected.length), expected);
  } finally {
    await context.close();
    await hub.close();
  }
});
