import { measureBannerRow, measureTouchHit } from "./touch-hit-helper.mjs";
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { readFile } from "node:fs/promises";
import { after, before, test } from "node:test";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const demoDir = process.env.DUOMU_TEST_DEMO_DIR;
const require = createRequire(import.meta.url);
const origin = "https://collie-conv-retry-test.example";
const assets = demoDir ? new URL(`file://${demoDir.replace(/\/?$/, "/")}`) : new URL("../../docs/demo/", import.meta.url);
const types = {
  html: "text/html; charset=utf-8",
  js: "text/javascript; charset=utf-8",
  css: "text/css; charset=utf-8",
  svg: "image/svg+xml",
  png: "image/png",
  woff2: "font/woff2",
};
const hasChinese = (s) => /[\u4e00-\u9fff]/.test(String(s || ""));

let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const { chromium } = require(playwright);
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await chromium.launch(options);
});
after(async () => { await browser?.close(); });

async function mountConvRetryDemo(context) {
  const demo = await readFile(new URL("demo.js", assets), "utf8");
  const injectedWorker = {
    name: "larkx-dev-chat",
    kind: "claude",
    machine: "",
    status: "idle",
    recovery: "error",
    last_error: "API Error: 429 quota exceeded, weekly limit reached",
    failed_trigger: "t9001",
    conv: "larkx:oc_dev",
    conv_name: "Dev Group",
    thread: "ext:larkx:oc_dev",
    pane_id: "w-lark:p1",
    created_at: "2026-12-23T08:00:00Z",
  };
  const injectedEndedHardQuotaWorker = {
    name: "larkx-hq-ended",
    kind: "claude",
    machine: "",
    status: "error",
    ended: true,
    error_retries: 3,
    last_error: "API Error: 429 quota exhausted",
    failed_trigger: "t9003",
    conv: "larkx:oc_hq",
    conv_name: "Quota Group",
    thread: "ext:larkx:oc_hq",
    pane_id: "w-lark:p-ended",
    created_at: "2026-12-23T08:00:30Z",
  };
  const injectedAgent = {
    pane_id: "w-lark:p1",
    workspace_id: "w-lark",
    name: "larkx-dev-chat",
    kind: "claude",
    status: "idle",
    is_agent: true,
    cwd: "/tmp/demo",
    topic: "[collie] 1 new event #t9001 · ext:larkx",
  };
  const injectedCollieErr = {
    id: "e-conv-err-1",
    role: "collie",
    thread: "chat:main",
    text: "Dedicated agent larkx-dev-chat had no reply in this turn.",
    ref: "larkx-dev-chat",
    tone: "error",
    check: true,
    retry_trigger: "t9001",
    retry_ext: "larkx",
    at: "2026-12-23T08:01:00Z",
  };
  const injectedEventErr = {
    id: "e-conv-err-2",
    role: "event",
    thread: "chat:main",
    text: "Failed to start dedicated agent for Dev Group.",
    ref: "t9002",
    tone: "error",
    retry_trigger: "t9002",
    retry_ext: "larkx",
    at: "2026-12-23T08:02:00Z",
  };
  const injectedConflictErr = {
    id: "e-conv-err-409",
    role: "event",
    thread: "chat:main",
    text: "Already answered request.",
    ref: "t9409",
    tone: "error",
    retry_trigger: "t9409",
    retry_ext: "larkx",
    at: "2026-12-23T08:03:00Z",
  };
  const injectedOrdinaryOpt = {
    id: "e-ord-opt-1",
    role: "collie",
    thread: "chat:main",
    text: "Pick an option for ordinary card regression check.",
    options: ["Continue", "Cancel"],
    at: "2026-12-23T08:04:00Z",
  };
  const injectedOrdinaryCheck = {
    id: "e-ord-check-1",
    role: "collie",
    thread: "chat:main",
    text: "Ordinary check card without retry button.",
    check: true,
    at: "2026-12-23T08:05:00Z",
  };

  const injectedConfirmErr = {
    id: "e-conv-err-confirm",
    role: "collie",
    thread: "chat:main",
    text: "「Dev Group」这一轮发过消息，没有自动重答，避免重复执行，也没有发回飞书；请看一眼再决定要不要换通道重试",
    ref: "larkx-confirm-demo",
    tone: "error",
    retry_trigger: "t9500",
    retry_ext: "larkx",
    at: "2026-12-23T08:03:30Z",
  };
  const injectedAutoSwitched = {
    id: "e-conv-autoswitched",
    role: "event",
    thread: "chat:main",
    text: "已自动换到备用 #1（ccf）答完 · 「Dev Group Release Duty Chat」（原通道等首字超过 60 秒）",
    tone: "info",
    at: "2026-12-23T08:04:00Z",
  };
  const injectedNotSent = {
    id: "e-conv-notsent",
    role: "collie",
    thread: "chat:main",
    text: "「Dev Group」的回答已经写好，但没能发回飞书；请打开原会话查看",
    ref: "larkx-dev-chat",
    tone: "error",
    at: "2026-12-23T08:04:30Z",
  };

  let fixture = demo.replace("  const pinnedIds", `
    agents.push(agent(${JSON.stringify(injectedAgent)}));
    workers.unshift(${JSON.stringify(injectedWorker)}, ${JSON.stringify(injectedEndedHardQuotaWorker)});
    entries.push(${JSON.stringify(injectedCollieErr)}, ${JSON.stringify(injectedEventErr)}, ${JSON.stringify(injectedConflictErr)}, ${JSON.stringify(injectedConfirmErr)}, ${JSON.stringify(injectedAutoSwitched)}, ${JSON.stringify(injectedNotSent)}, ${JSON.stringify(injectedOrdinaryOpt)}, ${JSON.stringify(injectedOrdinaryCheck)});
    window.__convRetryCalls = [];
    const pinnedIds`);
  fixture = fixture.replace(
    'if (p === "/api/super/conv/retry-channel" && method === "POST") {',
    `if (p === "/api/super/conv/retry-channel" && method === "POST") {
      window.__convRetryCalls.push(body);
      if (body.trigger_id === "t9409") {
        return json({ error: "该请求已发出或正在发送答复，无法重复重试" }, 409);
      }
      if (body.trigger_id === "t9500" && !body.force) {
        return json({
          error: "这一轮已经发过消息，再试可能重发。确认继续换通道重试吗？",
          needs_confirm: true,
          reason_code: "outbound_action",
          step_summary: "发过消息",
          warning: "这一轮已经发过消息，再试可能重发。确认继续换通道重试吗？",
        }, 409);
      }`,
  );
  fixture = fixture.replace(
    "dispatch_fallback: demoDispatchFallbackView(),",
    `dispatch_fallback: {
      enabled: true,
      primary: { kind: "codex", machine: "", alias: "cx" },
      slots: [
        { id: "dfb_1", kind: "claude", machine: "", alias: "ccf", number: 1, status: "healthy" },
        { id: "dfb_2", kind: "antigravity", machine: "", alias: "agp", number: 2, status: "healthy" },
      ],
    },`,
  );
  assert.notEqual(fixture, demo, "demo.js fixture injection failed");

  await context.route("**/*", async (route) => {
    const url = new URL(route.request().url());
    if (url.origin !== origin) return route.abort();
    const rel = url.pathname.slice(1) || "index.html";
    if (rel === "demo.js") return route.fulfill({ contentType: types.js, body: fixture });
    const contentType = types[rel.split(".").pop()];
    if (!contentType || !/^[-\w./]+$/.test(rel) || rel.includes("..")) return route.fulfill({ status: 404 });
    try {
      return route.fulfill({ contentType, body: await readFile(new URL(rel, assets)) });
    } catch (error) {
      if (error.code !== "ENOENT") throw error;
      return route.fulfill({ status: 404 });
    }
  });
}

async function openPage(t, { width, height, mobile, lang }) {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
    hasTouch: mobile,
    isMobile: mobile,
    locale: lang === "en" ? "en-US" : "zh-CN",
    colorScheme: "light",
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  t.after(() => context.close());
  const errors = [];
  await mountConvRetryDemo(context);
  if (mobile) await context.addInitScript(() => localStorage.setItem("duomu.crewStrip.mobile", "true"));
  await context.addInitScript((lg) => {
    localStorage.setItem("duomu.theme", "light");
    localStorage.removeItem("duomu.skin");
    localStorage.setItem("duomu.lang", JSON.stringify(lg));
  }, lang);
  const page = await context.newPage();
  page.setDefaultTimeout(5000);
  page.on("pageerror", (err) => errors.push(err.message));
  await page.addInitScript(() => {
    document.addEventListener("DOMContentLoaded", () => {
      const style = document.createElement("style");
      style.textContent = ".demo-badge { display: none !important; }";
      document.head.appendChild(style);
    });
  });
  t.after(() => assert.deepEqual(errors, [], `${width}/${lang}: page errors`));
  return page;
}

const viewports = [
  { name: "desktop-1440", width: 1440, height: 900, mobile: false, narrowBtns: false },
  { name: "fold-768", width: 768, height: 1024, mobile: false, narrowBtns: false },
  { name: "mobile-390", width: 390, height: 844, mobile: true, narrowBtns: true },
  { name: "mobile-360", width: 360, height: 800, mobile: true, narrowBtns: true },
];

for (const vp of viewports) {
  for (const lang of ["zh", "en"]) {
    test(`conv retry inline check row, dispatch-only menu, 409 i18n, mobile 44px & banner clear at ${vp.name} (${lang})`, async (t) => {
      const page = await openPage(t, { ...vp, lang });
      await page.goto(origin + "/#/duomu", { waitUntil: "networkidle" });

      // 1. Top crew-strip: both active error chip AND ended hard-quota error chip appear with retry buttons (P1-5).
      const errorChip = page.locator('#crew a.chip.tier-error[href="#/p/w-lark%3Ap1"]');
      await errorChip.waitFor({ state: "visible" });
      const chipText = await errorChip.textContent();
      assert.match(chipText, /Dev Group/, `${vp.name}/${lang}: chip should show conv_name`);
      assert.doesNotMatch(chipText, /\[collie\] 1 new event/, `${vp.name}/${lang}: chip must hide raw prompt`);

      const endedChip = page.locator('#crew a.chip.tier-error[href="#/p/w-lark%3Ap-ended"]');
      await endedChip.waitFor({ state: "visible" });
      const endedRetryBtn = page.locator('#crew button.chip.tier-error-act[data-trigger="t9003"]');
      await endedRetryBtn.waitFor({ state: "visible" });

      const crewRetryBtn = page.locator('#crew button.chip.tier-error-act[data-trigger="t9001"]');
      await crewRetryBtn.waitFor({ state: "visible" });
      const crewBtnText = (await crewRetryBtn.textContent()).trim();
      if (lang === "en") {
        assert.equal(hasChinese(chipText), false, `EN chip leaked Chinese: ${chipText}`);
        assert.equal(hasChinese(crewBtnText), false, `EN crew retry button leaked Chinese: ${crewBtnText}`);
      } else {
        assert.equal(crewBtnText, "换通道重试");
      }

      // Open native .pick-pop picker from crew chip and verify dispatch-only items + Agent glyph + sheet on mobile.
      await crewRetryBtn.click();
      const menu = page.locator("#pick-pop");
      await menu.waitFor({ state: "visible" });
      const menuGeom = await page.evaluate(() => {
        const m = document.getElementById("pick-pop");
        const sel = document.getElementById("conv-retry-select");
        const r = m.getBoundingClientRect();
        const items = [...m.querySelectorAll('.po[role="option"]')].map((b) => {
          const opt = sel?.options?.[+b.dataset.i];
          const subEl = b.querySelector(".pl > small");
          const subRect = subEl?.getBoundingClientRect();
          const subLH = subEl ? (parseFloat(getComputedStyle(subEl).lineHeight) || 18) : 0;
          return {
            id: opt?.value || "",
            isSettings: opt?.dataset?.settings === "1",
            hasGlyph: !!b.querySelector(".pi svg"),
            title: b.querySelector(".pl > span")?.textContent?.trim() || "",
            sub: subEl?.textContent?.trim() || "",
            subSingleLine: !subEl || (subRect.height <= subLH * 1.45 && subEl.scrollWidth <= subEl.clientWidth + 1),
            text: b.textContent.trim(),
            h: b.getBoundingClientRect().height,
          };
        });
        return {
          isSheet: m.classList.contains("sheet"),
          left: r.left,
          right: r.right,
          bottom: r.bottom,
          vw: window.innerWidth,
          vh: window.innerHeight,
          overflowX: document.documentElement.scrollWidth > window.innerWidth,
          items,
        };
      });
      assert.equal(menuGeom.overflowX, false, `${vp.name}/${lang}: no horizontal overflow with picker open`);
      assert.ok(menuGeom.left >= -1 && menuGeom.right <= menuGeom.vw + 1, `${vp.name}/${lang}: picker fits viewport horizontally`);
      assert.equal(menuGeom.isSheet, vp.mobile, `${vp.name}/${lang}: mobile uses bottom sheet .pick-pop.sheet, desktop uses popover`);
      assert.deepEqual(menuGeom.items.map((it) => it.id), ["default", "dfb_1", "dfb_2"], `${vp.name}/${lang}: picker must list dispatch channel + dispatch fallback slots`);
      assert.equal(menuGeom.items[0].hasGlyph, true, `${vp.name}/${lang}: option must show agent glyph`);
      for (const it of menuGeom.items) {
        assert.equal(it.subSingleLine, true, `${vp.name}/${lang}: subtitle must stay on one line without truncation (${it.sub})`);
      }
      assert.equal(menuGeom.items.some((it) => it.isSettings), false, `${vp.name}/${lang}: must not expose unfinished settings link`);
      if (lang === "en") {
        for (const it of menuGeom.items) {
          assert.equal(hasChinese(it.text), false, `EN picker item leaked Chinese: ${it.text}`);
        }
      }
      if (vp.mobile) {
        for (const it of menuGeom.items) {
          assert.ok(it.h >= 43.5, `mobile picker item height ${it.h} >= 44`);
        }
      }

      // Close menu via Escape, then verify inline check row (single row at 360/390/fold/desktop, same pill style, zero bold).
      await page.keyboard.press("Escape");
      await menu.waitFor({ state: "hidden" });

      const checkRow = page.locator('.say [data-id="e-conv-err-1"] .reply-opts.reply-check.has-retry');
      await checkRow.waitFor({ state: "visible" });
      await checkRow.evaluate((el) => el.scrollIntoView({ block: "center" }));
      const rowCheck = await page.evaluate(() => {
        const msg = document.querySelector('.say [data-id="e-conv-err-1"]');
        const row = msg.querySelector(".reply-opts.reply-check.has-retry");
        const extraBlock = msg.querySelector(".conv-retry-actions");
        const btns = [...row.querySelectorAll("button")];
        const rects = btns.map((b) => {
          const r = b.getBoundingClientRect();
          const cs = getComputedStyle(b);
          return {
            cls: b.className,
            text: b.innerText.trim(),
            y: Math.round(r.y),
            h: Math.round(r.height),
            w: Math.round(r.width),
            fw: cs.fontWeight,
            hasSwap: !!b.querySelector("svg"),
          };
        });
        return {
          hasExtraBlock: !!extraBlock,
          btnCount: btns.length,
          rows: new Set(rects.map((r) => r.y)).size,
          overflowX: row.scrollWidth > row.clientWidth + 1,
          rects,
        };
      });
      assert.equal(rowCheck.hasExtraBlock, false, `${vp.name}/${lang}: must not render separate second-line .conv-retry-actions`);
      assert.equal(rowCheck.btnCount, 4, `${vp.name}/${lang}: expected 4 buttons in check row`);
      assert.equal(rowCheck.rows, 1, `${vp.name}/${lang}: all 4 buttons must stay on 1 row, got ${JSON.stringify(rowCheck.rects)}`);
      assert.equal(rowCheck.overflowX, false, `${vp.name}/${lang}: check row must not overflow`);
      assert.equal(rowCheck.rects[1].fw, rowCheck.rects[0].fw, `${vp.name}/${lang}: retry button must match ack font-weight`);
      assert.equal(rowCheck.rects[1].h, rowCheck.rects[0].h, `${vp.name}/${lang}: retry button must match ack height`);
      if (vp.narrowBtns || (vp.width <= 900 && lang === "en")) {
        assert.equal(rowCheck.rects[1].text, lang === "en" ? "Switch" : "换通道", `${vp.name}/${lang}: short retry label`);
        assert.equal(rowCheck.rects[3].text, lang === "en" ? "Mute" : "免扰", `${vp.name}/${lang}: short defer label`);
      } else {
        assert.equal(rowCheck.rects[1].text, lang === "en" ? "Switch channel & retry" : "换通道重试", `${vp.name}/${lang}: full retry label`);
        assert.equal(rowCheck.rects[3].text, lang === "en" ? "Pin & mute" : "钉住免扰", `${vp.name}/${lang}: full defer label`);
      }

      const collieRetry = page.locator('.say [data-id="e-conv-err-1"] .reply-opts.reply-check button[data-conv-retry-menu][data-trigger="t9001"]');
      await collieRetry.waitFor({ state: "visible" });
      const eventRetry = page.locator('.event[data-id="e-conv-err-2"] button[data-conv-retry-menu][data-trigger="t9002"]');
      await eventRetry.waitFor({ state: "visible" });
      if (lang === "en") {
        assert.equal(hasChinese(await collieRetry.innerText()), false);
        assert.equal(hasChinese(await eventRetry.innerText()), false);
      }
      if (vp.mobile) {
        const crewHit = await crewRetryBtn.evaluate(measureTouchHit);
        await collieRetry.evaluate((el) => el.scrollIntoView({ block: "center" }));
        const collieHit = await collieRetry.evaluate(measureTouchHit);
        await eventRetry.evaluate((el) => el.scrollIntoView({ block: "center" }));
        const eventHit = await eventRetry.evaluate(measureTouchHit);
        assert.ok(crewHit.h <= 34 && crewHit.hitH >= 43.5, `mobile crew retry compact + >=44px hit: ${JSON.stringify(crewHit)}`);
        assert.ok(collieHit.h <= 34 && collieHit.hitH >= 43.5 && !collieHit.clipped, `mobile collie-row retry compact + >=44px hit: ${JSON.stringify(collieHit)}`);
        assert.ok(eventHit.h <= 34 && eventHit.hitH >= 43.5 && !eventHit.clipped, `mobile event-row retry compact + >=44px hit: ${JSON.stringify(eventHit)}`);
      }

      // Verify quiet auto-switch .event line leads with target + outcome (visible even on 360px/390px)
      // and expands on click to reveal the full reason; verify answer-written-not-sent has zero retry button.
      const autoLine = page.locator('.event.conv-switch-ev[data-id="e-conv-autoswitched"]');
      await autoLine.waitFor({ state: "visible" });
      const autoText = (await autoLine.textContent()).trim();
      const leadCheck = await autoLine.evaluate((el, isEn) => {
        const span = el.querySelector("span:last-child");
        const r = span.getBoundingClientRect();
        const cs = getComputedStyle(span);
        const canvas = document.createElement("canvas");
        const ctx = canvas.getContext("2d");
        ctx.font = `${cs.fontWeight} ${cs.fontSize} ${cs.fontFamily}`;
        const lead = isEn ? "Backup #1 (ccf) answered" : "已自动换到备用 #1（ccf）答完";
        const leadW = ctx.measureText(lead).width;
        return { text: span.textContent.trim(), lead, leadW: Math.ceil(leadW), boxW: Math.floor(r.width), startsWithLead: span.textContent.trim().startsWith(lead) };
      }, lang === "en");
      assert.equal(leadCheck.startsWithLead, true, `${vp.name}/${lang}: auto-switch row must lead with target+outcome: ${leadCheck.text}`);
      assert.ok(leadCheck.leadW <= leadCheck.boxW, `${vp.name}/${lang}: target+outcome "${leadCheck.lead}" (${leadCheck.leadW}px) must fit inside visible row (${leadCheck.boxW}px)`);
      // Clicking expands to multi-line full reason.
      await autoLine.click();
      assert.equal(await autoLine.getAttribute("aria-expanded"), "true", `${vp.name}/${lang}: clicking auto-switch row should expand`);
      const expandedWhiteSpace = await autoLine.locator("span:last-child").evaluate((el) => getComputedStyle(el).whiteSpace);
      assert.equal(expandedWhiteSpace, "normal", `${vp.name}/${lang}: expanded row must wrap full reason`);
      await autoLine.click();
      assert.equal(await autoLine.getAttribute("aria-expanded"), "false");

      const notSentCard = page.locator('.say [data-id="e-conv-notsent"]');
      await notSentCard.waitFor({ state: "visible" });
      assert.equal(await notSentCard.locator("button[data-conv-retry-menu]").count(), 0, "answer-written-not-sent must have no retry button");
      const notSentText = (await notSentCard.textContent()).trim();
      if (lang === "en") {
        assert.equal(hasChinese(autoText), false, `EN auto-switch line leaked Chinese: ${autoText}`);
        assert.equal(hasChinese(notSentText), false, `EN not-sent card leaked Chinese: ${notSentText}`);
      }

      // Verify manual retry side-effect confirmation dialog (needs_confirm -> confirm -> force:true).
      const confirmRetry = page.locator('.say [data-id="e-conv-err-confirm"] button[data-conv-retry-menu][data-trigger="t9500"]');
      await confirmRetry.waitFor({ state: "visible" });
      await confirmRetry.click();
      await menu.waitFor({ state: "visible" });
      await menu.locator('.po[role="option"]').nth(1).click();
      await menu.waitFor({ state: "hidden" });
      const dlg = page.locator("#ask-dlg[open], dialog[open]");
      await dlg.waitFor({ state: "visible" });
      const dlgText = (await dlg.textContent()).trim();
      if (lang === "en") {
        assert.equal(hasChinese(dlgText), false, `EN confirm dialog leaked Chinese: ${dlgText}`);
      }
      await page.locator("#ask-ok").click();
      await page.waitForFunction(() => window.__convRetryCalls.length === 2);

      // P1-8: Trigger 409 server error and verify English toast has zero Chinese leakage!
      const conflictRetry = page.locator('.event[data-id="e-conv-err-409"] button[data-conv-retry-menu][data-trigger="t9409"]');
      await conflictRetry.waitFor({ state: "visible" });
      await conflictRetry.click();
      await menu.waitFor({ state: "visible" });
      await menu.locator('.po[role="option"]').nth(2).click();
      await menu.waitFor({ state: "hidden" });
      await page.waitForFunction(() => window.__convRetryCalls.length === 3);
      const toastEl = page.locator(".toast.attn").last();
      await toastEl.waitFor({ state: "visible" });
      const toastText409 = await toastEl.textContent();
      assert.ok(toastText409 && toastText409.trim().length > 0, `${vp.name}/${lang}: 409 toast must show`);
      if (lang === "en") {
        assert.equal(hasChinese(toastText409), false, `EN 409 toast leaked Chinese: ${toastText409}`);
      }

      // 2. Navigate to the ended hard-quota pane (P1-5) and confirm #worker-error + retry button render!
      await page.evaluate(() => { location.hash = "#/p/w-lark%3Ap-ended"; });
      const endedBanner = page.locator("#worker-error");
      const paneRetry = page.locator("#worker-error-retry");
      await endedBanner.waitFor({ state: "visible" });
      await paneRetry.waitFor({ state: "visible" });
      if (vp.mobile) {
        const row = endedBanner.locator(".worker-error-head");
        assert.deepEqual(await row.evaluate(measureBannerRow), { ellipsis: true, oneRow: true, separate: true });
        const title = row.locator("#worker-error-title");
        const full = await title.innerText();
        assert.match(full, /3/);
        await title.tap();
        await page.locator("#toasts .toast").filter({ hasText: full }).waitFor();
        assert.match(await endedBanner.locator("pre").innerText(), /429 quota exhausted/);
        const bannerHit = await paneRetry.evaluate(measureTouchHit);
        assert.ok(bannerHit.h <= 34 && bannerHit.hitH >= 43.5, `mobile #worker-error-retry compact + >=44px hit: ${JSON.stringify(bannerHit)}`);
      }

      // 3. Navigate to active failed pane, verify mobile 44px + zero overflow, click retry,
      // and assert #worker-error clears immediately after 202 success (P1-10)!
      await page.evaluate(() => { location.hash = "#/p/w-lark%3Ap1"; });
      await endedBanner.waitFor({ state: "visible" });
      await paneRetry.waitFor({ state: "visible" });
      const paneRetryText = (await paneRetry.textContent()).trim();
      if (lang === "en") {
        assert.equal(hasChinese(paneRetryText), false, `EN pane retry leaked Chinese: ${paneRetryText}`);
      }
      if (vp.mobile) {
        const bannerHit = await paneRetry.evaluate(measureTouchHit);
        assert.ok(bannerHit.h <= 34 && bannerHit.hitH >= 43.5, `mobile pane #worker-error-retry compact + >=44px hit: ${JSON.stringify(bannerHit)}`);
      }
      const paneOverflow = await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth);
      assert.equal(paneOverflow, false, `${vp.name}/${lang}: pane view has no horizontal overflow`);

      await paneRetry.click();
      await menu.waitFor({ state: "visible" });
      await menu.locator('.po[role="option"]').nth(1).click();
      await menu.waitFor({ state: "hidden" });
      await page.waitForFunction(() => window.__convRetryCalls.length === 4);
      // P1-10: Error banner MUST disappear immediately after retry succeeds!
      await endedBanner.waitFor({ state: "hidden" });

      const calls = await page.evaluate(() => window.__convRetryCalls);
      assert.equal(calls.length, 4, `${vp.name}/${lang}: expected 4 retry POST calls`);
      assert.deepEqual(calls[0], { trigger_id: "t9500", worker: "larkx-confirm-demo", channel_id: "dfb_1" });
      assert.deepEqual(calls[1], { trigger_id: "t9500", worker: "larkx-confirm-demo", channel_id: "dfb_1", force: true });
      assert.deepEqual(calls[2], { trigger_id: "t9409", worker: "", channel_id: "dfb_2" });
      assert.deepEqual(calls[3], { trigger_id: "t9001", worker: "larkx-dev-chat", channel_id: "dfb_1" });
    });
  }
}

test("runtime zh <-> en language switch re-renders inline retry row without wrapping at 360px", async (t) => {
  const page = await openPage(t, { width: 360, height: 800, mobile: true, lang: "zh" });
  await page.goto(origin + "/#/duomu", { waitUntil: "networkidle" });
  const checkRow = page.locator('.say [data-id="e-conv-err-1"] .reply-opts.reply-check.has-retry');
  await checkRow.waitFor({ state: "visible" });

  const readRow = () => page.evaluate(() => {
    const row = document.querySelector('.say [data-id="e-conv-err-1"] .reply-opts.reply-check.has-retry');
    const btns = [...row.querySelectorAll("button")];
    const ys = new Set(btns.map((b) => Math.round(b.getBoundingClientRect().y)));
    return { rows: ys.size, texts: btns.map((b) => b.innerText.trim()) };
  });

  assert.deepEqual(await readRow(), { rows: 1, texts: ["已看", "换通道", "忽略", "免扰"] });
  await page.evaluate(() => { globalThis.DuomuI18n.setLang("en"); });
  await page.waitForFunction(() => {
    const btn = document.querySelector('.say [data-id="e-conv-err-1"] .reply-retry');
    return btn && btn.innerText.trim() === "Switch";
  });
  assert.deepEqual(await readRow(), { rows: 1, texts: ["Got it", "Switch", "Dismiss", "Mute"] });
  await page.evaluate(() => { globalThis.DuomuI18n.setLang("zh"); });
  await page.waitForFunction(() => {
    const btn = document.querySelector('.say [data-id="e-conv-err-1"] .reply-retry');
    return btn && btn.innerText.trim() === "换通道";
  });
  assert.deepEqual(await readRow(), { rows: 1, texts: ["已看", "换通道", "忽略", "免扰"] });
});

test("ordinary option and check cards keep exact single pin label without duplicate short text", async (t) => {
  for (const vp of [
    { name: "desktop-1440", width: 1440, height: 900, mobile: false },
    { name: "mobile-390", width: 390, height: 844, mobile: true },
  ]) {
    for (const lang of ["zh", "en"]) {
      const page = await openPage(t, { ...vp, lang });
      await page.goto(origin + "/#/duomu", { waitUntil: "networkidle" });
      const optDefer = page.locator('.say [data-id="e-ord-opt-1"] .reply-opts .reply-defer');
      const chkDefer = page.locator('.say [data-id="e-ord-check-1"] .reply-opts.reply-check .reply-defer');
      await optDefer.waitFor({ state: "visible" });
      await chkDefer.waitFor({ state: "visible" });
      const expected = lang === "en" ? "Pin & mute" : "钉住免扰";
      for (const [kind, loc] of [["ordinary-opt", optDefer], ["ordinary-check", chkDefer]]) {
        const info = await loc.evaluate((el) => ({
          text: el.innerText.trim(),
          hasShort: !!el.querySelector(".lbl-short"),
          hasFull: !!el.querySelector(".lbl-full"),
        }));
        assert.equal(info.text, expected, `${vp.name}/${lang}/${kind}: expected exact "${expected}", got "${info.text}"`);
        assert.equal(info.hasShort, false, `${vp.name}/${lang}/${kind}: must not contain .lbl-short`);
        assert.equal(info.hasFull, false, `${vp.name}/${lang}/${kind}: must not contain .lbl-full`);
      }
    }
  }
});

test("switching language while crew or inline retry picker is open rebinds opener, updates text, and keeps anchor position", async (t) => {
  const page = await openPage(t, { width: 1440, height: 900, mobile: false, lang: "zh" });
  await page.goto(origin + "/#/duomu", { waitUntil: "networkidle" });
  const crewBtn = page.locator('#crew button.chip.tier-error-act[data-trigger="t9001"]');
  const menu = page.locator("#pick-pop");
  await crewBtn.waitFor({ state: "visible" });
  await crewBtn.click();
  await menu.waitFor({ state: "visible" });

  const readSnap = (selQuery) => page.evaluate((q) => {
    const pop = document.getElementById("pick-pop");
    const sel = document.getElementById("conv-retry-select");
    const liveBtn = document.querySelector(q);
    const pr = pop.getBoundingClientRect();
    const br = liveBtn ? liveBtn.getBoundingClientRect() : null;
    return {
      hidden: pop.hidden,
      pickConnected: Boolean(sel?._pick?.isConnected),
      sameAsLive: sel?._pick === liveBtn,
      header: pop.querySelector(".ph")?.textContent?.trim() || "",
      text: pop.innerText.trim(),
      popLeft: Math.round(pr.left),
      popTop: Math.round(pr.top),
      btnLeft: br ? Math.round(br.left) : -1,
      btnBottom: br ? Math.round(br.bottom) : -1,
    };
  }, selQuery);

  const crewQuery = '#crew button.chip.tier-error-act[data-trigger="t9001"]';
  const before = await readSnap(crewQuery);
  assert.equal(before.header, "换通道重试");
  assert.ok(before.popTop > 30, `initial crew picker should anchor below crew strip, got top=${before.popTop}`);

  // Switch ZH -> EN while picker is open
  await page.evaluate(() => { globalThis.DuomuI18n.setLang("en"); });
  const afterEn = await readSnap(crewQuery);
  assert.equal(afterEn.hidden, false, "crew picker should remain open after language switch");
  assert.equal(afterEn.pickConnected, true, "sel._pick must rebind to the live re-rendered crew button");
  assert.equal(afterEn.sameAsLive, true, "sel._pick must point to the matching live crew button");
  assert.equal(afterEn.header, "Switch channel & retry", "picker header must update to English");
  assert.equal(hasChinese(afterEn.text), false, `picker text leaked Chinese after switch: ${afterEn.text}`);
  assert.ok(afterEn.popTop > 30 && Math.abs(afterEn.popTop - (afterEn.btnBottom + 6)) <= 10,
    `picker jumped off anchor after ZH->EN: pop=(${afterEn.popLeft},${afterEn.popTop}) btn=(${afterEn.btnLeft},${afterEn.btnBottom})`);

  // Switch EN -> ZH while picker is open
  await page.evaluate(() => { globalThis.DuomuI18n.setLang("zh"); });
  const afterZh = await readSnap(crewQuery);
  assert.equal(afterZh.hidden, false);
  assert.equal(afterZh.pickConnected, true);
  assert.equal(afterZh.sameAsLive, true);
  assert.equal(afterZh.header, "换通道重试");
  assert.ok(afterZh.popTop > 30 && Math.abs(afterZh.popTop - (afterZh.btnBottom + 6)) <= 10,
    `picker jumped off anchor after EN->ZH: pop=(${afterZh.popLeft},${afterZh.popTop}) btn=(${afterZh.btnLeft},${afterZh.btnBottom})`);

  // Selecting an option after language switches must still submit the right trigger & worker
  await menu.locator('.po[role="option"]').first().click();
  await menu.waitFor({ state: "hidden" });
  await page.waitForFunction(() => window.__convRetryCalls.length === 1);
  assert.deepEqual(await page.evaluate(() => window.__convRetryCalls[0]), {
    trigger_id: "t9001", worker: "larkx-dev-chat", channel_id: "default",
  });

  // Also test inline event-row retry button when switching language while open
  const inlineQuery = '.event[data-id="e-conv-err-2"] button[data-conv-retry-menu][data-trigger="t9002"]';
  const inlineBtn = page.locator(inlineQuery);
  await inlineBtn.evaluate((el) => el.scrollIntoView({ block: "center" }));
  await inlineBtn.click();
  await menu.waitFor({ state: "visible" });
  await page.evaluate(() => { globalThis.DuomuI18n.setLang("en"); });
  const inlineAfterEn = await readSnap(inlineQuery);
  assert.equal(inlineAfterEn.hidden, false, "inline retry picker should remain open after language switch");
  assert.equal(inlineAfterEn.pickConnected, true, "inline retry sel._pick must stay bound to live button");
  assert.equal(inlineAfterEn.sameAsLive, true, "inline retry sel._pick must point to the live inline button");
  assert.equal(inlineAfterEn.header, "Switch channel & retry");
  assert.equal(hasChinese(inlineAfterEn.text), false, `inline picker leaked Chinese: ${inlineAfterEn.text}`);
  assert.ok(inlineAfterEn.popLeft > 20 && inlineAfterEn.popTop > 30,
    `inline picker must stay anchored instead of jumping to (8,8): pop=(${inlineAfterEn.popLeft},${inlineAfterEn.popTop})`);
  await page.keyboard.press("Escape");
  await menu.waitFor({ state: "hidden" });
});

test("original Agent picker still closes immediately on scroll while retry picker keeps its own open-scroll grace", async (t) => {
  const page = await openPage(t, { width: 1440, height: 900, mobile: false, lang: "zh" });
  await page.goto(origin + "/#/duomu", { waitUntil: "networkidle" });
  const menu = page.locator("#pick-pop");

  // 1. Original Agent dropdown (#t-kind): scrolling immediately (<30ms) MUST close it (exact origin/main behavior).
  const kindBtn = page.locator("#t-kind + button.pick");
  await kindBtn.waitFor({ state: "visible" });
  await kindBtn.click();
  await menu.waitFor({ state: "visible" });
  const closedImmediately = await page.evaluate(() => {
    const scroller = document.querySelector("#s-thread") || document.body;
    scroller.dispatchEvent(new Event("scroll", { bubbles: false }));
    return document.getElementById("pick-pop").hidden;
  });
  assert.equal(closedImmediately, true, "original Agent picker (#t-kind) must close immediately on scroll without 150ms delay");

  // 2. Retry picker: scrolling immediately (<30ms) stays open; scrolling after 180ms closes it.
  const crewBtn = page.locator('#crew button.chip.tier-error-act[data-trigger="t9001"]');
  await crewBtn.click();
  await menu.waitFor({ state: "visible" });
  const stayedOpenDuringGrace = await page.evaluate(() => {
    const scroller = document.querySelector("#s-thread") || document.body;
    scroller.dispatchEvent(new Event("scroll", { bubbles: false }));
    return !document.getElementById("pick-pop").hidden;
  });
  assert.equal(stayedOpenDuringGrace, true, "retry picker should tolerate immediate open-time scroll");
  await page.waitForTimeout(180);
  const closedAfterGrace = await page.evaluate(() => {
    const scroller = document.querySelector("#s-thread") || document.body;
    scroller.dispatchEvent(new Event("scroll", { bubbles: false }));
    return document.getElementById("pick-pop").hidden;
  });
  assert.equal(closedAfterGrace, true, "retry picker must close on scroll after its open grace window");
});
