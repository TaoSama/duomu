// Headless Chromium E2E regressions for Hub HA (Primary/Warm Standby + Cold Backup):
// - 3-section bottom-left connection popover with explicit dividers, preserving Version & Update Note
// - Single-Hub compatibility (collapses Standby section + divider in popover, keeps Warm & Cold pickers in Connect)
// - Devices -> Connect Warm Standby add/probe/cancel/block-on-fail/edit/delete & sanitized start command
// - Hard isolation: Warm Standby VPS never leaks into working machines or Cold Backup candidates
// - Cold Backup daily/weekly toggle preserves historical last_ok_at & dynamically recomputes overdue
// - R1 P2-2: Health check preserves keyboard focus inside popover
// - R2 P2: Switching to EN leaves 0 CJK chars across the entire DOM including hidden #pick-pop
// - Design System: 1440 desktop 32-34px controls, 1024 coarse pointer >=44px & 16px inputs,
//   720 foldable, 390 mobile bottom drawer & form >=44px & 0 horizontal overflow, light/dark themes
// - Outage recovery shell with 4-step out-of-band cold start guide
import { measureBannerRow } from "./touch-hit-helper.mjs";
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);
const demo = "http://collie-test.local/";

let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const { chromium } = require(playwright);
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await chromium.launch(options);
});
after(async () => { await browser?.close(); });

async function open(t, { width = 1440, height = 900, mobile = false, coarse = false, lang = "zh", theme = "light" }, path) {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
    hasTouch: mobile || coarse,
    isMobile: mobile,
    locale: lang === "en" ? "en-US" : "zh-CN",
    colorScheme: theme,
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  t.after(() => context.close());
  const errors = [];
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context);
  await context.addInitScript(({ th, lg }) => {
    localStorage.setItem("duomu.theme", JSON.stringify(th));
    localStorage.removeItem("duomu.skin");
    localStorage.setItem("duomu.lang", JSON.stringify(lg));
  }, { th: theme, lg: lang });
  const page = await context.newPage();
  page.setDefaultTimeout(6000);
  page.on("pageerror", (err) => errors.push(err.message));
  if (coarse && !mobile) {
    const cdp = await context.newCDPSession(page);
    await cdp.send("Emulation.setEmulatedMedia", {
      features: [{ name: "pointer", value: "coarse" }],
    });
  }
  await page.goto(demo + path, { waitUntil: "networkidle" });
  t.after(() => assert.deepEqual(errors, [], "page errors"));
  return page;
}

test("3-section bottom-left popover, update note sibling, focus retention on health check, and single-Hub collapse", async (t) => {
  // HA mode + update note visible
  const page = await open(t, { width: 1440, height: 900, lang: "zh", theme: "light" }, "?ha=update&clean#/devices/connect");
  await page.locator("#ha-connect-card").waitFor({ state: "visible" });
  await page.locator("#update-note").waitFor({ state: "visible" });

  // Open bottom-left connection popover
  await page.locator("#nav-devices").click();
  await page.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });

  const popInfo = await page.evaluate(() => {
    const pop = document.querySelector("#ha-pop");
    const sections = pop.querySelectorAll(".ha-pop-sec").length;
    const dividers = pop.querySelectorAll(".ha-pop-divider").length;
    const updateBtn = document.querySelector("#update-note");
    const navDev = document.querySelector("#nav-devices");
    const btns = [...pop.querySelectorAll("button.btn, button.icon-btn")]
      .filter((b) => b.getClientRects().length > 0)
      .map((b) => Math.round(b.getBoundingClientRect().height));
    return {
      sections,
      dividers,
      siblingUpdate: updateBtn && updateBtn.tagName === "BUTTON" && updateBtn.parentElement === navDev.parentElement && !navDev.contains(updateBtn),
      hasStandby: pop.textContent.includes("standby-east"),
      hasWorking: pop.textContent.includes("macbook") && pop.textContent.includes("studio"),
      btns,
    };
  });
  assert.equal(popInfo.sections, 3, "HA mode popover shows 3 sections (Primary / Standby / Working machines)");
  assert.equal(popInfo.dividers, 2, "HA mode popover shows 2 explicit dividers");
  assert.equal(popInfo.siblingUpdate, true, "#update-note is an independent sibling button next to #nav-devices");
  assert.equal(popInfo.hasStandby, true);
  assert.equal(popInfo.hasWorking, true);
  assert.ok(popInfo.btns.every((h) => h >= 28 && h <= 34), `desktop popover buttons stay 28-34px (${popInfo.btns})`);

  // Focus returns to the menu's opener and stays there while the check redraws the popover
  await page.locator("#ha-pop-more").click();
  await page.locator('#ha-pop-menu [data-ha-act="health-check"]').click();
  await page.waitForTimeout(150);
  assert.equal(await page.evaluate(() => document.activeElement?.id), "ha-pop-more", "health check must preserve keyboard focus");

  // Single-Hub mode: collapses Standby section + its divider in popover, keeps Warm & Cold pickers in Connect
  const singlePage = await open(t, { width: 1440, height: 900, lang: "zh", theme: "light" }, "?ha=single&clean#/devices/connect");
  await singlePage.locator("#ha-connect-card").waitFor({ state: "visible" });
  assert.equal(await singlePage.locator("#ha-warm-row .pick").isVisible(), true, "single-Hub keeps Warm picker in Connect");
  assert.equal(await singlePage.locator("#ha-cold-row .pick").isVisible(), true, "single-Hub keeps Cold picker in Connect");
  await singlePage.locator("#nav-devices").click();
  await singlePage.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });
  const singlePop = await singlePage.evaluate(() => ({
    sections: document.querySelectorAll("#ha-pop .ha-pop-sec").length,
    dividers: document.querySelectorAll("#ha-pop .ha-pop-divider").length,
  }));
  assert.equal(singlePop.sections, 2, "single-Hub popover collapses Standby section (2 sections remain)");
  assert.equal(singlePop.dividers, 1, "single-Hub popover shows 1 divider");
});

test("Warm add/probe cancellation/failure blocking, Cold schedule history preservation, and hard isolation", async (t) => {
  const page = await open(t, { width: 1440, height: 900, lang: "zh", theme: "light" }, "?ha=overdue&clean#/devices/connect");
  await page.locator("#ha-connect-card").waitFor({ state: "visible" });

  // Verify Cold Backup picker lists ONLY working machines (no warm standby VPS)
  await page.locator("#ha-cold-row .pick").click();
  await page.locator("#pick-pop:not([hidden])").waitFor({ state: "visible" });
  const coldOpts = await page.locator("#pick-pop .po").allTextContents();
  assert.equal(coldOpts.some((s) => s.includes("standby-east") || s.includes("standby-west")), false, "Warm Standby VPS must NEVER appear in Cold Backup picker");
  assert.equal(coldOpts.some((s) => s.includes("macbook")), true);
  assert.equal(coldOpts.some((s) => s.includes("studio")), true);
  await page.keyboard.press("Escape");

  // Cold Backup: studio is 72h old -> overdue under daily; switching to weekly preserves last_ok_at and clears overdue
  const beforeOverdue = await page.locator("#ha-cold-last-status").textContent();
  assert.ok(beforeOverdue.includes("已逾周期"), `72h snapshot under daily must show overdue (got ${beforeOverdue})`);
  await page.locator('[data-ha-cold-sched="weekly"]').click();
  await page.waitForTimeout(100);
  const afterWeekly = await page.locator("#ha-cold-last-status").textContent();
  assert.equal(afterWeekly.includes("已逾周期"), false, `switching to weekly must clear overdue (got ${afterWeekly})`);
  assert.equal(afterWeekly.includes("尚未备份"), false, `switching to weekly must preserve historical last_ok_at (got ${afterWeekly})`);
  await page.locator('[data-ha-cold-sched="daily"]').click();
  await page.waitForTimeout(100);
  assert.ok((await page.locator("#ha-cold-last-status").textContent()).includes("已逾周期"), "switching back to daily recomputes overdue");

  // Warm Standby: open inline "+ 添加温备" form
  await page.locator("#ha-add-warm-btn").click();
  await page.locator("#ha-warm-form").waitFor({ state: "visible" });

  // R1 P1-1: Start a slow probe, immediately edit URL while in-flight -> stale probe must NOT mark reachable
  await page.fill("#warm-form-name", "standby-north");
  await page.fill("#warm-form-url", "https://slow-probe.example.com");
  await page.locator("#warm-probe-btn").click();
  await page.waitForTimeout(60);
  await page.fill("#warm-form-url", "https://unreachable.example.com");
  await page.waitForTimeout(500);
  assert.equal(await page.locator("#warm-probe-res.ok").count(), 0, "editing URL mid-probe must NOT show stale reachable result");

  // Unreachable probe blocks save (form stays open, standby not added)
  await page.locator("#warm-probe-btn").click();
  await page.locator("#warm-probe-res.bad").waitFor({ state: "visible" });
  await page.locator("#warm-save-btn").click();
  await page.waitForTimeout(120);
  assert.equal(await page.locator("#ha-warm-form").isVisible(), true, "unreachable standby must block Save and keep form open");

  // Reachable probe enables Save, live sanitized command template never shows a real token
  await page.fill("#warm-form-url", "https://standby-north.example.com");
  const cmdText = await page.locator("#warm-cmd-text").textContent();
  assert.ok(cmdText.includes("--advertise https://standby-north.example.com --ha-token <HA_PEER_TOKEN>"));
  await page.locator("#warm-probe-btn").click();
  await page.locator("#warm-probe-res.ok").waitFor({ state: "visible" });
  await page.locator("#warm-save-btn").click();
  await page.locator("#ha-warm-form").waitFor({ state: "hidden" });
  assert.ok((await page.locator("#ha-warm-row .pick").textContent()).includes("standby-north"));

  // Switching to the standby uses native confirm dialog with coral paw / danger button, then transitions to standby & failback works
  await page.locator("#nav-devices").click();
  await page.locator("#ha-pop-more").click();
  await page.locator('#ha-pop-menu [data-ha-act="ask-switch"]').click();
  await page.locator("#ask[open]").waitFor({ state: "visible" });
  assert.equal(await page.locator("#ask-ok.warn").isVisible(), true, "drill confirm uses native danger (.warn) button");
  await page.locator("#ask-ok").click();
  // The preparation banner is visible before the standby has taken over.
  await page.locator('#dev-top-alert [data-ha-act="ask-failback"]').waitFor({ state: "visible" });
  assert.ok((await page.locator("#dev-top-alert").textContent()).includes("standby-north"));

  // Failback returns to primary
  await page.keyboard.press("Escape");
  await page.locator('#dev-top-alert [data-ha-act="ask-failback"]').click();
  await page.locator("#ask[open]").waitFor({ state: "visible" });
  await page.locator("#ask-ok").click();
  await page.locator("#dev-top-alert").waitFor({ state: "hidden" });
});

test("R2 P2: Switching ZH -> EN leaves 0 CJK chars across entire DOM including hidden #pick-pop", async (t) => {
  const page = await open(t, { width: 1440, height: 900, lang: "zh", theme: "dark" }, "?clean#/devices/connect");
  await page.locator("#ha-connect-card").waitFor({ state: "visible" });

  // Open & close a picker in ZH so #pick-pop was populated with Chinese text
  await page.locator("#ha-warm-row .pick").click();
  await page.locator("#pick-pop:not([hidden])").waitFor({ state: "visible" });
  await page.keyboard.press("Escape");

  // Switch language to EN at runtime via DuomuI18n.setLang("en")
  await page.evaluate(() => { globalThis.DuomuI18n.setLang("en", { persist: false }); });
  await page.waitForTimeout(150);

  // Also open popover and warm add form in EN to check every rendered surface
  await page.locator("#nav-devices").click();
  await page.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });
  const domAudit = await page.evaluate(() => {
    const pickPopText = document.querySelector("#pick-pop")?.textContent || "";
    const haCardText = document.querySelector("#ha-connect-card")?.textContent || "";
    const haPopText = document.querySelector("#ha-pop")?.textContent || "";
    const topAlertText = document.querySelector("#dev-top-alert")?.textContent || "";
    const cjk = /[\u4e00-\u9fff]/;
    return {
      pickPopCJK: cjk.test(pickPopText),
      haCardCJK: cjk.test(haCardText),
      haPopCJK: cjk.test(haPopText),
      topAlertCJK: cjk.test(topAlertText),
      pickPopLen: pickPopText.length,
    };
  });
  assert.equal(domAudit.pickPopCJK, false, "hidden #pick-pop must have 0 CJK chars after EN switch");
  assert.equal(domAudit.pickPopLen, 0, "closed #pick-pop must be emptied");
  assert.equal(domAudit.haCardCJK, false, "HA card must have 0 CJK chars in EN");
  assert.equal(domAudit.haPopCJK, false, "HA popover must have 0 CJK chars in EN");
  assert.equal(domAudit.topAlertCJK, false, "HA top alert must have 0 CJK chars in EN");
});

test("Responsive matrix: 1440 desktop, 1024 coarse pointer, 720 foldable, 390 mobile drawer & form, plus outage recovery shell", async (t) => {
  // 1. 1440 desktop fine pointer: controls 32-34px
  const p1440 = await open(t, { width: 1440, height: 900, lang: "zh", theme: "light" }, "?clean#/devices/connect");
  await p1440.locator("#ha-connect-card").waitFor({ state: "visible" });
  const m1440 = await p1440.evaluate(() => {
    const pickH = Math.round(document.querySelector("#ha-warm-row .pick").getBoundingClientRect().height);
    const btnH = Math.round(document.querySelector('#ha-connect-card [data-ha-act="ask-drill"]').getBoundingClientRect().height);
    return { pickH, btnH, overflowX: document.documentElement.scrollWidth > window.innerWidth };
  });
  assert.equal(m1440.overflowX, false);
  assert.ok(m1440.pickH >= 32 && m1440.pickH <= 34, `1440 desktop picker height 32-34px (got ${m1440.pickH})`);
  assert.ok(m1440.btnH >= 32 && m1440.btnH <= 34, `1440 desktop button height 32-34px (got ${m1440.btnH})`);

  // 2. 1024 coarse pointer (iPad): settings-row picker keeps ~32px visible height with >=44px transparent hit area; form inputs >=44px & 16px
  const p1024 = await open(t, { width: 1024, height: 900, coarse: true, lang: "zh", theme: "light" }, "?clean#/devices/connect");
  await p1024.locator("#ha-connect-card").waitFor({ state: "visible" });
  await p1024.locator("#ha-add-warm-btn").click();
  await p1024.locator("#ha-warm-form").waitFor({ state: "visible" });
  const m1024 = await p1024.evaluate(() => {
    const hitH = (el) => {
      const r = el.getBoundingClientRect();
      const af = getComputedStyle(el, "::after");
      const ah = af.content && af.content !== "none" && af.position === "absolute" ? (parseFloat(af.height) || 0) : 0;
      return { vis: Math.round(r.height), hit: Math.round(Math.max(r.height, ah)) };
    };
    const pick = hitH(document.querySelector("#ha-warm-row .pick"));
    return {
      pickH: pick.vis,
      pickHitH: pick.hit,
      inputFS: parseFloat(getComputedStyle(document.querySelector("#warm-form-url")).fontSize),
      inputH: Math.round(document.querySelector("#warm-form-url").getBoundingClientRect().height),
      overflowX: document.documentElement.scrollWidth > window.innerWidth,
    };
  });
  assert.equal(m1024.overflowX, false);
  assert.ok(m1024.pickH <= 34 && m1024.pickHitH >= 44, `1024 coarse picker compact + >=44px hit (got ${m1024.pickH}/${m1024.pickHitH})`);
  assert.ok(m1024.inputH >= 31 && m1024.inputH <= 34, `1024 coarse input height stays compact 32px (got ${m1024.inputH})`);
  assert.ok(m1024.inputFS >= 16, `1024 coarse input font-size >=16px (got ${m1024.inputFS})`);

  // 3. 680 & 720 foldable/split: zero horizontal overflow and no 240px flex-basis height stretch on column .pref > .pl
  const p680 = await open(t, { width: 680, height: 800, lang: "en", theme: "light" }, "?clean#/devices/connect");
  await p680.locator("#ha-connect-card").waitFor({ state: "visible" });
  const m680 = await p680.evaluate(() => ({
    overflowX: document.documentElement.scrollWidth > window.innerWidth,
    plHeights: [...document.querySelectorAll("#ha-connect-card .pref > :is(.pl, .set-row-main, .set-row-head)")].map((el) => {
      const h = Math.round(el.getBoundingClientRect().height);
      if (h > 0) return h;
      const title = el.querySelector(".set-row-head-title, .set-row-title");
      return Math.round((title || el.parentElement).getBoundingClientRect().height);
    }),
  }));
  assert.equal(m680.overflowX, false, "680 connect view zero horizontal overflow");
  assert.ok(m680.plHeights.length >= 3, `680 connect view renders HA pref rows (got ${m680.plHeights.length})`);
  assert.ok(m680.plHeights.every((h) => h > 0 && h < 160), `680 column .pref > .pl heights must stay compact, not stretched to 240px (got ${m680.plHeights})`);

  const p720 = await open(t, { width: 720, height: 900, lang: "en", theme: "dark" }, "?clean#/devices/connect");
  await p720.locator("#ha-connect-card").waitFor({ state: "visible" });
  const m720 = await p720.evaluate(() => ({
    overflowX: document.documentElement.scrollWidth > window.innerWidth,
    plHeights: [...document.querySelectorAll("#ha-connect-card .pref > :is(.pl, .set-row-main, .set-row-head)")].map((el) => {
      const h = Math.round(el.getBoundingClientRect().height);
      if (h > 0) return h;
      const title = el.querySelector(".set-row-head-title, .set-row-title");
      return Math.round((title || el.parentElement).getBoundingClientRect().height);
    }),
  }));
  assert.equal(m720.overflowX, false, "720 foldable zero horizontal overflow");
  assert.ok(m720.plHeights.every((h) => h > 0 && h < 160), `720 column .pref > .pl heights must stay compact (got ${m720.plHeights})`);

  // 4. 390 mobile: settings-row picker ~32px visible + >=44px transparent hit area; warm form >=44px & 16px input & zero overflow
  const p390 = await open(t, { width: 390, height: 844, mobile: true, lang: "zh", theme: "light" }, "?clean#/devices/connect");
  await p390.locator("#ha-connect-card").waitFor({ state: "visible" });
  await p390.locator("#ha-add-warm-btn").click();
  await p390.locator("#ha-warm-form").waitFor({ state: "visible" });
  const m390 = await p390.evaluate(() => {
    const hitH = (el) => {
      const r = el.getBoundingClientRect();
      const af = getComputedStyle(el, "::after");
      const ah = af.content && af.content !== "none" && af.position === "absolute" ? (parseFloat(af.height) || 0) : 0;
      return { vis: Math.round(r.height), hit: Math.round(Math.max(r.height, ah)) };
    };
    const pick = hitH(document.querySelector("#ha-warm-row .pick"));
    const save = hitH(document.querySelector("#warm-save-btn"));
    return {
      pickH: pick.vis,
      pickHitH: pick.hit,
      inputFS: parseFloat(getComputedStyle(document.querySelector("#warm-form-url")).fontSize),
      saveH: save.vis,
      saveHitH: save.hit,
      overflowX: document.documentElement.scrollWidth > window.innerWidth,
    };
  });
  assert.equal(m390.overflowX, false, "390 mobile zero horizontal overflow");
  assert.ok(m390.pickH <= 34 && m390.pickHitH >= 44, `390 mobile picker compact + >=44px hit (got ${m390.pickH}/${m390.pickHitH})`);
  assert.ok(m390.saveH <= 36 && m390.saveHitH >= 44, `390 mobile save button compact + >=44px hit (got ${m390.saveH}/${m390.saveHitH})`);
  assert.ok(m390.inputFS >= 16, `390 mobile input font-size >=16px (got ${m390.inputFS})`);

  // 5. Outage recovery shell (4-step out-of-band cold start guide + direct standby outage-promote)
  const pOutage = await open(t, { width: 1440, height: 900, lang: "zh", theme: "light" }, "?ha=outage&clean#/devices/connect");
  await pOutage.locator("#ha-recovery-shell:not([hidden])").waitFor({ state: "visible" });
  const outageInfo = await pOutage.evaluate(() => {
    const shell = document.querySelector("#ha-recovery-shell");
    const coldGuide = shell.querySelector("#ha-rec-cold-guide");
    if (coldGuide) coldGuide.open = true;
    const steps = shell.querySelectorAll("#ha-rec-cold-guide ol li").length;
    return {
      visible: !shell.hidden,
      hasGrace: shell.textContent.includes("10"),
      steps,
    };
  });
  assert.equal(outageInfo.visible, true, "outage recovery shell is visible");
  assert.equal(outageInfo.steps, 4, `outage recovery shell lists 4-step out-of-band cold guide (got ${outageInfo.steps})`);

  // P1-5 & R3 P0-2: Outage promotion MUST NOT send out_of_band_fenced:true from a generic cutover dialog.
  // In no-arbiter mode, the operator must go through the dedicated out-of-band isolation dialog (#ha-oob-dlg),
  // read explicit fencing/isolation warning text, and check the explicit attestation box before confirm enables.
  await pOutage.locator('[data-ha-act="rec-promote"]').click();
  await pOutage.locator("#ha-oob-dlg[open]").waitFor({ state: "visible" });
  const oobDialogInfo = await pOutage.evaluate(() => {
    const dlg = document.querySelector("#ha-oob-dlg");
    const txt = dlg?.textContent || "";
    const okBtn = dlg?.querySelector("#ha-oob-ok");
    const chk = dlg?.querySelector("#ha-oob-check");
    return {
      hasIsolationCopy: /停服|隔离|带外/.test(txt),
      okDisabledInitially: !!okBtn?.disabled,
      checkUncheckedInitially: chk ? !chk.checked : false,
    };
  });
  assert.equal(oobDialogInfo.hasIsolationCopy, true, "outage promote dialog must explicitly explain out-of-band isolation");
  assert.equal(oobDialogInfo.okDisabledInitially, true, "confirm button must stay disabled until operator attests out-of-band isolation");
  assert.equal(oobDialogInfo.checkUncheckedInitially, true, "out-of-band isolation checkbox must start unchecked");

  await pOutage.locator("#ha-oob-check").check();
  assert.equal(await pOutage.locator("#ha-oob-ok").isDisabled(), false, "checking isolation box enables confirm button");
  await pOutage.locator("#ha-oob-ok").click();
  await pOutage.locator("#ha-rec-open-standby").waitFor({ state: "visible" });
  const promoted = await pOutage.evaluate(() => ({
    promoteURL: window.__duomuLastOutagePromoteURL || "",
    promoteBody: window.__duomuLastOutagePromoteBody || null,
    standbyHref: document.querySelector("#ha-rec-open-standby")?.getAttribute("href") || "",
  }));
  assert.equal(promoted.promoteURL, "https://standby-east.example.com/api/ha/outage-promote", "outage promote must call standby direct endpoint, not dead primary");
  assert.equal(promoted.promoteBody?.out_of_band_fenced, true, "out_of_band_fenced:true sent only after explicit isolation attestation");
  assert.equal(promoted.promoteBody?.ticket, "demo-ticket", "what was confirmed is for the standby as it was then");
  assert.equal(promoted.standbyHref, "https://standby-east.example.com", "outage promote renders direct link to promoted standby");

  // Arbiter mode (?ha=outage-arbiter): relies on exclusive lease arbiter and NEVER sends out_of_band_fenced:true
  const pArb = await open(t, { width: 960, height: 800, lang: "en", theme: "dark" }, "?ha=outage-arbiter&clean#/devices/connect");
  await pArb.locator("#ha-recovery-shell:not([hidden])").waitFor({ state: "visible" });
  await pArb.locator('[data-ha-act="rec-promote"]').click();
  await pArb.locator("#ask[open]").waitFor({ state: "visible" });
  const arbDlgText = await pArb.locator("#ask").textContent();
  assert.match(arbDlgText, /arbiter|lease/i, "arbiter outage confirm dialog explains lease arbitration");
  assert.equal(/[\u4e00-\u9fff]/.test(arbDlgText), false, "EN arbiter confirm dialog has 0 CJK chars");
  await pArb.locator("#ask-ok").click();
  await pArb.locator("#ha-rec-open-standby").waitFor({ state: "visible" });
  const arbPromoted = await pArb.evaluate(() => ({
    promoteURL: window.__duomuLastOutagePromoteURL || "",
    promoteBody: window.__duomuLastOutagePromoteBody || null,
  }));
  assert.equal(arbPromoted.promoteURL, "https://standby-east.example.com/api/ha/outage-promote");
  assert.equal(Boolean(arbPromoted.promoteBody?.out_of_band_fenced), false, "arbiter mode must NOT send out_of_band_fenced:true");

  // 390px mobile viewport: outage isolation dialog has >=44px touch targets & zero horizontal overflow
  const pOutage390 = await open(t, { width: 390, height: 844, mobile: true, lang: "zh", theme: "light" }, "?ha=outage&clean#/devices/connect");
  await pOutage390.locator("#ha-recovery-shell:not([hidden])").waitFor({ state: "visible" });
  await pOutage390.locator('[data-ha-act="rec-promote"]').click();
  await pOutage390.locator("#ha-oob-dlg[open]").waitFor({ state: "visible" });
  const oob390 = await pOutage390.evaluate(() => {
    const ok = document.querySelector("#ha-oob-ok");
    const r = ok.getBoundingClientRect();
    const af = getComputedStyle(ok, "::after");
    const ah = af.content && af.content !== "none" && af.position === "absolute" ? (parseFloat(af.height) || 0) : 0;
    return {
      okH: Math.round(r.height),
      okHitH: Math.round(Math.max(r.height, ah)),
      chkRowH: Math.round(document.querySelector(".ha-oob-check").getBoundingClientRect().height),
      overflowX: document.documentElement.scrollWidth > window.innerWidth,
    };
  });
  assert.equal(oob390.overflowX, false, "390 mobile outage isolation dialog zero horizontal overflow");
  assert.ok(oob390.okH <= 36 && oob390.okHitH >= 44, `390 mobile outage isolation confirm button compact + >=44px hit (got ${oob390.okH}/${oob390.okHitH})`);
  assert.ok(oob390.chkRowH >= 44, `390 mobile outage isolation checkbox label >=44px (got ${oob390.chkRowH})`);
});

test("Lagging banner distinguishes lagging, unsynced (lag=-1), and unreachable states in ZH and EN", async (t) => {
  // 1. Measured lag > threshold (?ha=lagging): shows lag seconds and server threshold, no outdated 1-5s/WAL copy.
  const pZh = await open(t, { width: 1440, height: 900, lang: "zh", theme: "light" }, "?ha=lagging&clean#/devices/connect");
  await pZh.locator("#dev-top-alert:not([hidden])").waitFor({ state: "visible" });
  const zhText = await pZh.locator("#dev-top-alert").textContent();
  assert.match(zhText, /210s/);
  assert.match(zhText, /180s/);
  assert.equal(/1[–-]5s|\bWAL\b/.test(zhText), false, `ZH lagging banner leaked outdated copy: ${zhText}`);

  const pEn = await open(t, { width: 1440, height: 900, lang: "en", theme: "dark" }, "?ha=lagging&clean#/devices/connect");
  await pEn.locator("#dev-top-alert:not([hidden])").waitFor({ state: "visible" });
  const enText = await pEn.locator("#dev-top-alert").textContent();
  assert.match(enText, /210s/);
  assert.match(enText, /180s/);
  assert.equal(/1[–-]5s|\bWAL\b/.test(enText), false, `EN lagging banner leaked outdated copy: ${enText}`);
  assert.equal(/[\u4e00-\u9fff]/.test(enText), false, `EN lagging banner leaked CJK: ${enText}`);

  // 2. Reachable but unsynced (?ha=unsynced, synced=false, sync_lag_sec=-1): shows unsynced title ONLY, NO false "180s threshold" reason and NO "-1s" copy.
  const pUnsyncedZh = await open(t, { width: 390, height: 844, mobile: true, lang: "zh", theme: "light" }, "?ha=unsynced&clean#/devices/connect");
  await pUnsyncedZh.locator("#dev-top-alert:not([hidden])").waitFor({ state: "visible" });
  await pUnsyncedZh.waitForFunction(() => Boolean(document.querySelector("#ha-connect-card")?.textContent?.trim()));
  const unsyncedZh = await pUnsyncedZh.evaluate(() => ({
    title: document.querySelector("#dev-top-alert .ha-ta-title")?.textContent || "",
    reasonCount: document.querySelectorAll("#dev-top-alert .ha-ta-reason").length,
    alertText: document.querySelector("#dev-top-alert")?.textContent || "",
    cardText: document.querySelector("#ha-connect-card")?.textContent || "",
    overflowX: document.documentElement.scrollWidth > window.innerWidth,
  }));
  assert.match(unsyncedZh.title, /尚未完成同步/);
  assert.equal(unsyncedZh.reasonCount, 0, `ZH unsynced banner must not render threshold reason: ${unsyncedZh.alertText}`);
  assert.equal(/180s|阈值|-1s/.test(unsyncedZh.alertText), false, `ZH unsynced banner falsely claimed threshold or -1s: ${unsyncedZh.alertText}`);
  assert.equal(/-1s/.test(unsyncedZh.cardText), false, `ZH unsynced card leaked -1s: ${unsyncedZh.cardText}`);
  assert.match(unsyncedZh.cardText, /尚未同步/);
  assert.equal(unsyncedZh.overflowX, false, "390 mobile unsynced view zero horizontal overflow");
  // Clicking "Sync & recheck" on unsynced clears banner and marks synced=true in Demo.
  await pUnsyncedZh.locator('#dev-top-alert [data-ha-act="health-check"]').click();
  await pUnsyncedZh.locator("#dev-top-alert").waitFor({ state: "hidden" });
  const unsyncedZhAfter = await pUnsyncedZh.evaluate(() => ({
    synced: window.__duomuDemoHA?.warm_standbys?.[0]?.synced,
    subline: document.querySelector("#ha-warm-row .ha-subline")?.textContent || "",
  }));
  assert.equal(unsyncedZhAfter.synced, true, "ZH unsynced catchup must set synced=true");
  assert.match(unsyncedZhAfter.subline, /同步 1s 前/, `ZH unsynced subline must show synced after catchup: ${unsyncedZhAfter.subline}`);
  assert.equal(/尚未同步/.test(unsyncedZhAfter.subline), false, `ZH unsynced subline must clear after catchup: ${unsyncedZhAfter.subline}`);

  const pUnsyncedEn = await open(t, { width: 960, height: 900, lang: "en", theme: "dark" }, "?ha=unsynced&clean#/devices/connect");
  await pUnsyncedEn.locator("#dev-top-alert:not([hidden])").waitFor({ state: "visible" });
  await pUnsyncedEn.waitForFunction(() => Boolean(document.querySelector("#ha-connect-card")?.textContent?.trim()));
  const unsyncedEn = await pUnsyncedEn.evaluate(() => ({
    title: document.querySelector("#dev-top-alert .ha-ta-title")?.textContent || "",
    reasonCount: document.querySelectorAll("#dev-top-alert .ha-ta-reason").length,
    alertText: document.querySelector("#dev-top-alert")?.textContent || "",
    cardText: document.querySelector("#ha-connect-card")?.textContent || "",
  }));
  assert.match(unsyncedEn.title, /not synced yet/i);
  assert.equal(unsyncedEn.reasonCount, 0, `EN unsynced banner must not render threshold reason: ${unsyncedEn.alertText}`);
  assert.equal(/180s|threshold|-1s/i.test(unsyncedEn.alertText), false, `EN unsynced banner falsely claimed threshold or -1s: ${unsyncedEn.alertText}`);
  assert.equal(/-1s/.test(unsyncedEn.cardText), false, `EN unsynced card leaked -1s: ${unsyncedEn.cardText}`);
  assert.match(unsyncedEn.cardText, /Not synced yet/);
  assert.equal(/[\u4e00-\u9fff]/.test(unsyncedEn.alertText + unsyncedEn.cardText), false, "EN unsynced view must have 0 CJK chars");
  await pUnsyncedEn.locator('#dev-top-alert [data-ha-act="health-check"]').click();
  await pUnsyncedEn.locator("#dev-top-alert").waitFor({ state: "hidden" });
  const unsyncedEnAfter = await pUnsyncedEn.evaluate(() => ({
    synced: window.__duomuDemoHA?.warm_standbys?.[0]?.synced,
    subline: document.querySelector("#ha-warm-row .ha-subline")?.textContent || "",
  }));
  assert.equal(unsyncedEnAfter.synced, true, "EN unsynced catchup must set synced=true");
  assert.match(unsyncedEnAfter.subline, /Synced 1s ago/, `EN unsynced subline must show synced after catchup: ${unsyncedEnAfter.subline}`);
  assert.equal(/Not synced yet/i.test(unsyncedEnAfter.subline), false, `EN unsynced subline must clear after catchup: ${unsyncedEnAfter.subline}`);

  // 3. Unreachable (?ha=unreachable): shows unreachable title + probe-failed reason, no threshold claim; catchup returns healthy.
  const pUnreachZh = await open(t, { width: 1440, height: 900, lang: "zh", theme: "light" }, "?ha=unreachable&clean#/devices/connect");
  await pUnreachZh.locator("#dev-top-alert:not([hidden])").waitFor({ state: "visible" });
  await pUnreachZh.waitForFunction(() => Boolean(document.querySelector("#ha-connect-card")?.textContent?.trim()));
  const unreachZh = await pUnreachZh.evaluate(() => ({
    title: document.querySelector("#dev-top-alert .ha-ta-title")?.textContent || "",
    reason: document.querySelector("#dev-top-alert .ha-ta-reason")?.textContent || "",
  }));
  assert.match(unreachZh.title, /不可达/);
  assert.match(unreachZh.reason, /探测失败/);
  assert.equal(/180s|阈值/.test(unreachZh.reason), false);
  await pUnreachZh.locator('#dev-top-alert [data-ha-act="health-check"]').click();
  await pUnreachZh.locator("#dev-top-alert").waitFor({ state: "hidden" });
  const unreachZhAfter = await pUnreachZh.evaluate(() => ({
    reachable: window.__duomuDemoHA?.warm_standbys?.[0]?.reachable,
    synced: window.__duomuDemoHA?.warm_standbys?.[0]?.synced,
    subline: document.querySelector("#ha-warm-row .ha-subline")?.textContent || "",
  }));
  assert.equal(unreachZhAfter.reachable, true);
  assert.equal(unreachZhAfter.synced, true);
  assert.match(unreachZhAfter.subline, /同步 1s 前/, `ZH unreachable subline must show synced after catchup: ${unreachZhAfter.subline}`);
  assert.equal(/不可达|尚未同步/.test(unreachZhAfter.subline), false, `ZH unreachable subline must clear after catchup: ${unreachZhAfter.subline}`);

  const pUnreachEn = await open(t, { width: 1440, height: 900, lang: "en", theme: "dark" }, "?ha=unreachable&clean#/devices/connect");
  await pUnreachEn.locator("#dev-top-alert:not([hidden])").waitFor({ state: "visible" });
  await pUnreachEn.waitForFunction(() => Boolean(document.querySelector("#ha-connect-card")?.textContent?.trim()));
  const unreachEn = await pUnreachEn.evaluate(() => ({
    title: document.querySelector("#dev-top-alert .ha-ta-title")?.textContent || "",
    reason: document.querySelector("#dev-top-alert .ha-ta-reason")?.textContent || "",
  }));
  assert.match(unreachEn.title, /unreachable/i);
  assert.match(unreachEn.reason, /probe failed/i);
  assert.equal(/180s|threshold/i.test(unreachEn.reason), false);
  assert.equal(/[\u4e00-\u9fff]/.test(unreachEn.title + unreachEn.reason), false, "EN unreachable banner must have 0 CJK chars");
  await pUnreachEn.locator('#dev-top-alert [data-ha-act="health-check"]').click();
  await pUnreachEn.locator("#dev-top-alert").waitFor({ state: "hidden" });
  const unreachEnAfter = await pUnreachEn.evaluate(() => ({
    reachable: window.__duomuDemoHA?.warm_standbys?.[0]?.reachable,
    synced: window.__duomuDemoHA?.warm_standbys?.[0]?.synced,
    subline: document.querySelector("#ha-warm-row .ha-subline")?.textContent || "",
  }));
  assert.equal(unreachEnAfter.reachable, true);
  assert.equal(unreachEnAfter.synced, true);
  assert.match(unreachEnAfter.subline, /Synced 1s ago/, `EN unreachable subline must show synced after catchup: ${unreachEnAfter.subline}`);
  assert.equal(/Unreachable|Not synced yet/i.test(unreachEnAfter.subline), false, `EN unreachable subline must clear after catchup: ${unreachEnAfter.subline}`);
});

test("Router standby verification, lag, read-only reason, and legacy status on mobile", async (t) => {
  const page = await open(t, { width: 390, height: 844, mobile: true }, "?ha=healthy&clean#/devices/connect");
  const status = page.locator("#ha-warm-row .ha-router-status");
  await page.locator("#ha-health-btn").waitFor();
  assert.equal(await status.count(), 0);
  const refresh = async (router) => {
    await page.evaluate((r) => { window.__duomuDemoHA.warm_standbys[0].router = r; }, router);
    await page.locator("#ha-health-btn").click();
    await page.locator("#ha-health-btn:not([disabled])").waitFor();
  };
  await refresh({ supported: true, verified: true, epoch: 3, seq: 17, files: 2022, lag_sec: 8 });
  assert.match(await status.textContent(), /Router.*已校验.*3\.17.*2022.*落后 8 秒/);
  const error = "<img src=x>" + "x".repeat(120);
  await refresh({ supported: true, verified: false, read_only: true, error, lag_sec: -1 });
  assert.match(await status.textContent(), /只读.*未校验.*延迟未知/);
  assert.equal(await page.locator('[data-ha-act="verify-router"]').count(), 0);
  assert.ok(await page.locator("#ha-router-alert").evaluate(el => el.hidden));
  assert.ok((await status.textContent()).includes(error));
  assert.equal(await status.locator("img").count(), 0);
  assert.ok(await status.evaluate((el) => el.scrollWidth <= el.clientWidth));
  await refresh({ supported: false });
  assert.match(await status.textContent(), /不支持/);
  await page.evaluate(() => globalThis.DuomuI18n.setLang("en", { persist: false }));
  await refresh({ supported: true, verified: true, epoch: 3, seq: 18, files: 0, lag_sec: 0 });
  assert.match(await status.textContent(), /Verified.*3\.18.*Files: 0.*Lag: 0s/);
});

test("single primary shows read-only Router in chat and Connect, confirms each archive before recovery", async (t) => {
  const page = await open(t, { width: 390, height: 844, mobile: true }, "?ha=single&clean#/duomu");
  const reason = "Missing <img src=x> " + "a".repeat(100);
  await page.evaluate((reason) => {
    const original = window.fetch;
    let writable = false;
    window.verifyCalls = [];
    window.fetch = async (url, init) => {
      const path = new URL(url, location.href).pathname;
      const verify = path === "/api/ha/router/verify";
      if (!verify && path !== "/api/ha/status") return original(url, init);
      const status = await (await original("/api/ha/status")).json();
      if (verify) {
        const body = JSON.parse(init.body);
        window.verifyCalls.push(body);
        if (!body.confirm_archive) {
          return Response.json({ error: "Confirm archive", archive: "memory/tasks/alpha.md" }, { status: 409 });
        }
        writable = true;
      }
      status.router = { supported: true, read_only: !writable, verified: writable, error: writable ? "" : reason };
      return Response.json(verify ? { ok: true, status } : status);
    };
    location.hash = "#/devices/connect";
  }, reason);
  const card = page.locator("#ha-connect-card .ha-router-status.attn");
  await card.waitFor();
  assert.match(await card.innerText(), /只读/);
  assert.ok((await card.innerText()).includes(reason));
  assert.equal(await card.locator("img").count(), 0);
  assert.ok(await card.evaluate(el => el.scrollWidth <= el.clientWidth));
  await page.evaluate(() => { location.hash = "#/duomu"; });
  const banner = page.locator("#ha-router-alert");
  await banner.waitFor();
  assert.ok((await banner.innerText()).includes(reason));
  assert.equal(await banner.locator("img").count(), 0);
  assert.ok(await banner.evaluate(el => el.scrollWidth <= el.clientWidth));
  assert.deepEqual(await banner.locator(".ha-ta-row").evaluate(measureBannerRow),
    { ellipsis: true, oneRow: true, separate: true });
  await banner.locator(".ha-ta-main").tap();
  await page.locator("#toasts .toast").filter({ hasText: reason }).waitFor();
  await banner.locator('[data-ha-act="pop-goto-connect"]').click();
  const verify = page.locator('#ha-connect-card [data-ha-act="verify-router"]');
  await verify.click();
  const prompt = page.locator("#ask[open] #ask-text");
  assert.match(await prompt.innerText(), /memory\/tasks\/alpha\.md/);
  assert.match(await prompt.innerText(), /删除/);
  await page.locator("#ask [data-ask-cancel]").click();
  assert.deepEqual(await page.evaluate(() => window.verifyCalls), [{}]);
  await page.evaluate(() => globalThis.DuomuI18n.setLang("en", { persist: false }));
  assert.match(await card.innerText(), /Read-only/);
  await verify.click();
  assert.match(await prompt.innerText(), /delete/i);
  await page.locator("#ask-ok").click();
  await verify.waitFor({ state: "detached" });
  assert.deepEqual(await page.evaluate(() => window.verifyCalls), [{}, {}, { confirm_archive: "memory/tasks/alpha.md" }]);
  assert.equal(await card.count(), 0);
  assert.ok(await banner.evaluate(el => el.hidden));
});

test("Connect card folds details quietly when healthy, deduplicates standby Router/latency, and auto-expands with attn on issues", async (t) => {
  const page = await open(t, { width: 390, height: 844, mobile: true, lang: "zh", theme: "light" }, "?clean#/devices/connect");
  await page.locator("#ha-connect-card").waitFor({ state: "visible" });

  // Inject matching primary & standby Router (standby read_only=true, verified=true) and trigger refresh
  await page.evaluate(() => {
    const ha = window.__duomuDemoHA;
    ha.router = { supported: true, verified: true, read_only: false, epoch: 3, seq: 2735, files: 2182, lag_sec: 0 };
    ha.warm_standbys[0].router = { supported: true, verified: true, read_only: true, epoch: 3, seq: 2735, files: 2182, lag_sec: 2 };
    const origFetch = window.fetch;
    window.fetch = async (input, init) => {
      const u = new URL(typeof input === "string" ? input : input.url, location.href);
      const res = await origFetch(input, init);
      if (u.pathname.startsWith("/api/ha/")) {
        const body = await res.json();
        const target = body.status || body;
        if (target && typeof target === "object" && target.primary) {
          target.router = ha.router;
        }
        return Response.json(body);
      }
      return res;
    };
  });
  await page.locator("#ha-health-btn").click();
  await page.locator("#ha-health-btn:not([disabled])").waitFor();

  // Healthy state: details & prose stay collapsed; no duplicate 55ms on warm subline; no dangling dot on 390px cold meta
  const healthy = await page.evaluate(() => ({
    warmSub: document.querySelector("#ha-warm-row .ha-subline")?.textContent?.trim() || "",
    primaryRouterHidden: document.querySelector("#ha-connect-card .dev-row .ha-router-status")?.hidden,
    warmHealthHidden: document.querySelector("#ha-warm-row .ha-health-detail")?.hidden,
    warmRouterHidden: document.querySelector("#ha-warm-row .ha-router-status")?.hidden,
    warmRouterAttn: document.querySelector("#ha-warm-row .ha-router-status")?.classList.contains("attn"),
    warmRouterText: document.querySelector("#ha-warm-row .ha-router-status")?.textContent?.trim() || "",
    graceDescHidden: document.querySelector("#ha-grace-row .set-row-desc")?.hidden,
    coldDescHidden: document.querySelector("#ha-cold-row .pl > small")?.hidden,
    separateHealthRow: document.querySelectorAll("#ha-health-row").length,
    leaseIsFooter: document.querySelector("#ha-lease-row")?.classList.contains("ha-lease-foot"),
    coldDotSpans: document.querySelectorAll("#ha-cold-row .ha-cold-meta-inner > span").length,
    coldStandaloneDot: [...document.querySelectorAll("#ha-cold-row span")].some((s) => s.textContent.trim() === "·"),
  }));
  assert.equal(healthy.warmSub.includes("55ms"), false, `standby subline must not repeat latency: ${healthy.warmSub}`);
  assert.equal(healthy.primaryRouterHidden, true, "healthy primary Router detail is collapsed by default");
  assert.equal(healthy.warmHealthHidden, true, "healthy warm health detail is collapsed by default");
  assert.equal(healthy.warmRouterHidden, true, "healthy warm Router detail is collapsed by default");
  assert.equal(healthy.warmRouterAttn, false, "normal read-only standby Router must NOT be marked orange (.attn)");
  assert.match(healthy.warmRouterText, /只读.*已校验.*落后 2 秒/, "standby Router keeps read-only/verified/lag");
  assert.equal(healthy.warmRouterText.includes("3.2735"), false, "standby Router deduplicates identical generation");
  assert.equal(healthy.warmRouterText.includes("2182"), false, "standby Router deduplicates identical file count");
  assert.equal(healthy.graceDescHidden, true, "grace explanatory prose is collapsed by default");
  assert.equal(healthy.coldDescHidden, true, "cold backup explanatory prose is collapsed by default");
  assert.equal(healthy.separateHealthRow, 0, "separate health row is merged into warm standby section");
  assert.equal(healthy.leaseIsFooter, true, "lease lock renders as compact bottom footer");
  assert.equal(healthy.coldDotSpans, 2, "cold meta has 2 wrap-aware items");
  assert.equal(healthy.coldStandaloneDot, false, "cold meta must not use a standalone · span that dangles on wrap");

  // Issue 1: Lagging + diverged standby Router -> auto-expands & marks .attn & shows full generation/files
  await page.evaluate(() => {
    const ha = window.__duomuDemoHA;
    ha.warm_standbys[0].sync_lag_sec = 210;
    ha.warm_standbys[0].router = { supported: true, verified: true, read_only: true, epoch: 3, seq: 2718, files: 2179, lag_sec: 210 };
  });
  await page.evaluate(() => globalThis.duomuApp && document.querySelector("#ha-grace-seg [data-ha-grace='5']").click());
  await page.locator("#ha-warm-row .ha-router-status.attn").waitFor({ state: "visible" });
  const lagging = await page.evaluate(() => ({
    warmHealthVisible: !document.querySelector("#ha-warm-row .ha-health-detail")?.hidden,
    warmHealthAttn: document.querySelector("#ha-warm-row .ha-health-detail")?.classList.contains("attn"),
    warmRouterVisible: !document.querySelector("#ha-warm-row .ha-router-status")?.hidden,
    warmRouterAttn: document.querySelector("#ha-warm-row .ha-router-status")?.classList.contains("attn"),
    warmRouterText: document.querySelector("#ha-warm-row .ha-router-status")?.textContent?.trim() || "",
  }));
  assert.equal(lagging.warmHealthVisible, true, "lagging auto-expands merged health detail");
  assert.equal(lagging.warmHealthAttn, true, "lagging marks merged health detail orange");
  assert.equal(lagging.warmRouterVisible, true, "lagging auto-expands standby Router detail");
  assert.equal(lagging.warmRouterAttn, true, "lagging marks standby Router detail orange");
  assert.match(lagging.warmRouterText, /3\.2718.*2179/, "diverged standby Router shows full generation & file count");

  // Issue 2: Unreachable standby -> auto-expands & marks .attn
  await page.evaluate(() => {
    const ha = window.__duomuDemoHA;
    ha.warm_standbys[0].reachable = false;
    ha.warm_standbys[0].sync_lag_sec = -1;
    ha.warm_standbys[0].router = { supported: true, verified: false, read_only: true, error: "probe timeout", lag_sec: -1 };
  });
  await page.locator("#ha-grace-seg [data-ha-grace='10']").click();
  await page.waitForFunction(() => (document.querySelector("#ha-warm-row .ha-router-status.attn")?.textContent || "").includes("probe timeout"));
  assert.match(await page.locator("#ha-warm-row .ha-router-status").textContent(), /未校验.*probe timeout/);

  // Issue 3: Primary Router error -> auto-expands primary Router detail & marks .attn
  await page.evaluate(() => {
    window.__duomuDemoHA.router = { supported: true, verified: false, read_only: true, error: "checksum mismatch" };
  });
  await page.locator("#ha-grace-seg [data-ha-grace='0']").click();
  await page.locator("#ha-connect-card .dev-row .ha-router-status.attn").waitFor({ state: "visible" });
  assert.match(await page.locator("#ha-connect-card .dev-row .ha-router-status").textContent(), /checksum mismatch/);
});

test("Auto-failover that could not be turned on shows as manual and says why", async (t) => {
  for (const [lang, want] of [["zh", /没能打开自动切备/], ["en", /Auto-failover wasn't turned on/]]) {
    const page = await open(t, { width: 390, height: 844, mobile: true, lang, theme: "light" }, "?clean#/devices/connect");
    await page.locator("#ha-grace-seg [data-ha-grace='10']").waitFor();
    await page.evaluate(() => {
      window.__duomuDemoHA.grace_min = 10;
      const orig = window.fetch;
      window.fetch = (url, opts) => {
        if (!String(url).includes("/api/ha/grace")) return orig(url, opts);
        window.__duomuDemoHA.grace_min = 0;
        return Promise.resolve(new Response(JSON.stringify({ error: "x", code: "no_votes" }), { status: 409, headers: { "Content-Type": "application/json" } }));
      };
    });
    await page.locator("#ha-grace-seg [data-ha-grace='10']").click();
    await page.getByText(want).waitFor();
    assert.deepEqual(await page.locator("#ha-grace-seg [data-ha-grace].on, #ha-grace-seg [data-ha-grace][aria-pressed='true'], #ha-grace-seg [data-ha-grace][aria-checked='true']").evaluateAll((els) => els.map((el) => el.dataset.haGrace)), ["0"]);
  }
});

test("Auto-failover that is on but could not work says why in the banner", async (t) => {
  for (const width of [344, 390]) for (const lang of ["zh", "en"]) {
    const page = await open(t, { width, height: 844, mobile: true, lang, theme: "light" }, "?clean#/devices/connect");
    await page.locator("#ha-grace-seg").waitFor();
    await page.evaluate(() => { // the demo has no votes
      const orig = window.fetch;
      window.fetch = async (url, opts) => {
        const res = await orig(url, opts);
        if (!String(url?.url || url).includes("/api/ha/")) return res;
        const body = await res.json();
        (body.status || body).votes = window.__votes;
        return Response.json(body);
      };
    });
    const show = async (votes) => {
      await page.evaluate((votes) => { window.__votes = votes && { machine_id: window.__duomuDemoHA.machines[0].id, ...votes }; }, votes);
      await page.locator("#ha-grace-seg [data-ha-grace='10']").click(); // loads the status again
    };
    const banner = page.locator("#dev-top-alert");
    for (const [blocked, want] of [["voter", /连不上温备|can't reach warm standby/], ["address", /启动时用的地址|different address/]]) {
      await show({ on: true, blocked });
      await banner.getByText(want).waitFor();
      assert.doesNotMatch(await banner.innerText(), /[{}]|undefined/);
      assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), `${width} ${lang}: scrolls sideways`);
      if (process.env.HA_SHOTS) await page.screenshot({ path: `${process.env.HA_SHOTS}/${blocked}-${width}-${lang}.png` });
    }
    for (const votes of [{ on: false, blocked: "voter" }, { on: true }, undefined]) {
      await show(votes);
      await banner.waitFor({ state: "hidden" });
    }
  }
});

test("User-expanded folds and in-progress warm form survive automatic HA status refreshes", async (t) => {
  const page = await open(t, { width: 720, height: 900, mobile: true, lang: "zh", theme: "light" }, "?clean#/devices/connect");
  // Capture the real 15s HA polling interval on a fresh reload so we exercise the exact auto-refresh path.
  await page.addInitScript(() => {
    const orig = window.setInterval;
    window.__haIntervals = [];
    window.setInterval = function (fn, ms, ...rest) {
      if (ms === 15_000) window.__haIntervals.push(fn);
      return orig.call(this, fn, ms, ...rest);
    };
  });
  await page.reload({ waitUntil: "networkidle" });
  await page.locator("#ha-connect-card").waitFor({ state: "visible" });

  // Provide primary & standby Router so all 4 fold triggers exist
  await page.evaluate(() => {
    const ha = window.__duomuDemoHA;
    ha.router = { supported: true, verified: true, read_only: false, epoch: 3, seq: 2735, files: 2182, lag_sec: 0 };
    ha.warm_standbys[0].router = { supported: true, verified: true, read_only: true, epoch: 3, seq: 2735, files: 2182, lag_sec: 2 };
    window.__haStatusFetches = 0;
    const origFetch = window.fetch;
    window.fetch = async (input, init) => {
      const u = new URL(typeof input === "string" ? input : input.url, location.href);
      const res = await origFetch(input, init);
      if (u.pathname === "/api/ha/status" || u.pathname === "/api/ha/health-check") {
        if (u.pathname === "/api/ha/status") window.__haStatusFetches += 1;
        const body = await res.json();
        const target = body.status || body;
        if (target && typeof target === "object") target.router = ha.router;
        return Response.json(body);
      }
      return res;
    };
  });
  await page.locator("#ha-health-btn").click();
  await page.locator("#ha-health-btn:not([disabled])").waitFor();

  // User clicks all 4 fold buttons to open them
  for (const key of ["primary", "warm", "grace", "cold"]) {
    await page.locator(`#ha-connect-card [data-ha-fold="${key}"]`).click();
  }
  const beforeRefresh = await page.evaluate(() => ({
    primary: !document.querySelector("#ha-connect-card .dev-row .ha-router-status")?.hidden,
    warm: !document.querySelector("#ha-warm-row .ha-health-detail")?.hidden && !document.querySelector("#ha-warm-row .ha-router-status")?.hidden,
    grace: !document.querySelector("#ha-grace-row .set-row-desc")?.hidden,
    cold: !document.querySelector("#ha-cold-row .pl > small")?.hidden,
  }));
  assert.deepEqual(beforeRefresh, { primary: true, warm: true, grace: true, cold: true }, "all 4 user folds open on click");

  // Trigger the real 15s automatic HA refresh with updated lag
  const fetchesBefore = await page.evaluate(() => window.__haStatusFetches);
  await page.evaluate(() => {
    window.__duomuDemoHA.warm_standbys[0].sync_lag_sec = 4;
    for (const fn of window.__haIntervals) fn();
  });
  await page.waitForFunction((n) => window.__haStatusFetches > n, fetchesBefore);
  await page.waitForTimeout(80);

  const afterRefresh = await page.evaluate(() => ({
    primary: !document.querySelector("#ha-connect-card .dev-row .ha-router-status")?.hidden,
    warm: !document.querySelector("#ha-warm-row .ha-health-detail")?.hidden && !document.querySelector("#ha-warm-row .ha-router-status")?.hidden,
    grace: !document.querySelector("#ha-grace-row .set-row-desc")?.hidden,
    cold: !document.querySelector("#ha-cold-row .pl > small")?.hidden,
    warmSub: document.querySelector("#ha-warm-row .ha-subline")?.textContent?.trim() || "",
  }));
  assert.equal(afterRefresh.primary, true, "primary fold must stay open after automatic refresh");
  assert.equal(afterRefresh.warm, true, "warm fold must stay open after automatic refresh");
  assert.equal(afterRefresh.grace, true, "grace fold must stay open after automatic refresh");
  assert.equal(afterRefresh.cold, true, "cold fold must stay open after automatic refresh");
  assert.match(afterRefresh.warmSub, /同步 4s 前/, "automatic refresh still updates live card data");

  // Open warm standby form and type unsaved input -> automatic refresh must NOT discard the form
  await page.locator("#ha-add-warm-btn").click();
  await page.locator("#ha-warm-form").waitFor({ state: "visible" });
  await page.fill("#warm-form-name", "standby-draft");
  await page.fill("#warm-form-url", "https://draft.example.com");

  const fetchesBeforeForm = await page.evaluate(() => window.__haStatusFetches);
  await page.evaluate(() => {
    window.__duomuDemoHA.warm_standbys[0].sync_lag_sec = 7;
    for (const fn of window.__haIntervals) fn();
  });
  await page.waitForFunction((n) => window.__haStatusFetches > n, fetchesBeforeForm);
  await page.waitForTimeout(80);

  const formAfter = await page.evaluate(() => ({
    open: Boolean(document.querySelector("#ha-warm-form")),
    name: document.querySelector("#warm-form-name")?.value || "",
    url: document.querySelector("#warm-form-url")?.value || "",
  }));
  assert.deepEqual(formAfter, { open: true, name: "standby-draft", url: "https://draft.example.com" }, "in-progress warm form must survive automatic refresh");
});

test("R2-1: promoted standby probe failure, push-only error, fenced primary read-only, and auto-expanded fold toggle", async (t) => {
  // 1a. Promoted standby (sys=standby) with healthy Router, only reachable=false + last_error="Probe failed"
  const page = await open(t, { width: 720, height: 900, mobile: true, lang: "zh", theme: "light" }, "?ha=standby&clean#/devices/connect");
  await page.addInitScript(() => {
    window.__r2Patch = (target) => {
      target.router = { supported: true, verified: true, read_only: true, epoch: 3, seq: 2735, files: 2182, lag_sec: -1 };
      if (target.warm_standbys?.[0]) {
        target.warm_standbys[0].reachable = false;
        target.warm_standbys[0].latency_ms = 0;
        target.warm_standbys[0].last_error = "Probe failed";
        target.warm_standbys[0].router = { supported: true, verified: true, read_only: false, epoch: 3, seq: 2735, files: 2182, lag_sec: 0 };
      }
    };
    let real = window.fetch.bind(window);
    const wrap = (fn) => async (input, init) => {
      const u = new URL(typeof input === "string" ? input : input.url, location.href);
      const res = await fn(input, init);
      if (u.pathname.startsWith("/api/ha/")) {
        const body = await res.clone().json().catch(() => null);
        const target = body && (body.status || body);
        if (target && target.primary && window.__r2Patch) {
          window.__r2Patch(target);
          return Response.json(body);
        }
      }
      return res;
    };
    let cur = wrap(real);
    Object.defineProperty(window, "fetch", { configurable: true, get: () => cur, set: (fn) => { cur = wrap(fn); } });
  });
  await page.reload({ waitUntil: "networkidle" });
  await page.locator("#ha-connect-card").waitFor({ state: "visible" });

  const zhState = await page.evaluate(() => {
    const sub = document.querySelector("#ha-warm-row .ha-subline");
    const kv = sub?.querySelector(".ha-kv");
    const health = document.querySelector("#ha-warm-row .ha-health-detail");
    const router = document.querySelector("#ha-warm-row .ha-router-status");
    const primaryRouter = document.querySelector("#ha-connect-card .dev-row .ha-router-status");
    return {
      subText: sub?.textContent?.trim() || "",
      kvOk: kv?.classList.contains("ok") || false,
      kvAttn: kv?.classList.contains("attn") || false,
      healthVisible: Boolean(health && !health.hidden),
      healthAttn: health?.classList.contains("attn") || false,
      healthText: health?.textContent?.trim() || "",
      routerVisible: Boolean(router && !router.hidden),
      routerAttn: router?.classList.contains("attn") || false,
      primaryRouterHidden: Boolean(primaryRouter?.hidden),
      primaryRouterAttn: Boolean(primaryRouter?.classList.contains("attn")),
    };
  });
  assert.match(zhState.subText, /不可达/, `unreachable promoted standby must say 不可达 (got ${zhState.subText})`);
  assert.equal(zhState.subText.includes("运行中"), false, `unreachable promoted standby must not claim 运行中 (got ${zhState.subText})`);
  assert.equal(zhState.kvOk, false, "unreachable promoted standby must not be green (.ok)");
  assert.equal(zhState.kvAttn, true, "unreachable promoted standby must be highlighted (.attn)");
  assert.equal(zhState.healthVisible && zhState.healthAttn, true, "unreachable promoted standby must auto-expand health detail with .attn");
  assert.match(zhState.healthText, /Probe failed/, "health detail must surface warm.last_error");
  assert.equal(zhState.routerVisible && zhState.routerAttn, true, "unreachable promoted standby must auto-expand Router detail with .attn");
  assert.equal(zhState.primaryRouterHidden, true, "fenced primary normal read-only must stay collapsed");
  assert.equal(zhState.primaryRouterAttn, false, "fenced primary normal read-only must NOT be marked orange");

  // P2: clicking an auto-expanded fold button actually collapses it and flips aria-expanded
  const warmFold = page.locator('#ha-connect-card [data-ha-fold="warm"]');
  assert.equal(await warmFold.getAttribute("aria-expanded"), "true");
  await warmFold.click();
  assert.equal(await warmFold.getAttribute("aria-expanded"), "false", "auto-expanded fold button must actually collapse on click");
  assert.equal(await page.locator("#ha-warm-row .ha-health-detail").evaluate((el) => el.hidden), true);
  await warmFold.click();
  assert.equal(await warmFold.getAttribute("aria-expanded"), "true", "re-clicking fold button must expand again");

  await page.evaluate(() => { globalThis.DuomuI18n.setLang("en", { persist: false }); });
  await page.waitForTimeout(80);
  const enCard = await page.locator("#ha-warm-row").textContent();
  assert.match(enCard, /Unreachable/);
  assert.equal(/[\u4e00-\u9fff]/.test(enCard), false, "EN unreachable promoted standby must have 0 CJK chars");

  // 1b. Primary active, standby reachable & synced 8s ago, ONLY snapshot push failed (warm.last_error set)
  const pPush = await open(t, { width: 720, height: 900, mobile: true, lang: "zh", theme: "light" }, "?clean#/devices/connect");
  await pPush.addInitScript(() => {
    let real = window.fetch.bind(window);
    const wrap = (fn) => async (input, init) => {
      const u = new URL(typeof input === "string" ? input : input.url, location.href);
      const res = await fn(input, init);
      if (u.pathname.startsWith("/api/ha/")) {
        const body = await res.clone().json().catch(() => null);
        const target = body && (body.status || body);
        if (target && target.warm_standbys?.[0]) {
          target.warm_standbys[0].reachable = true;
          target.warm_standbys[0].synced = true;
          target.warm_standbys[0].sync_lag_sec = 8;
          target.warm_standbys[0].last_error = "snapshot push failed: EOF";
          return Response.json(body);
        }
      }
      return res;
    };
    let cur = wrap(real);
    Object.defineProperty(window, "fetch", { configurable: true, get: () => cur, set: (fn) => { cur = wrap(fn); } });
  });
  await pPush.reload({ waitUntil: "networkidle" });
  await pPush.locator("#ha-warm-row .ha-health-detail.attn").waitFor({ state: "visible" });
  const pushInfo = await pPush.evaluate(() => ({
    subAttn: document.querySelector("#ha-warm-row .ha-subline .ha-kv")?.classList.contains("attn") || false,
    healthText: document.querySelector("#ha-warm-row .ha-health-detail")?.textContent?.trim() || "",
  }));
  assert.equal(pushInfo.subAttn, true, "push-only error must highlight standby subline");
  assert.match(pushInfo.healthText, /snapshot push failed: EOF/, "push-only error must auto-expand and show last_error");
});

test("R2-2: transparent touch targets avoid overlap, warm chevron +7px above never opens Add Standby, and card height stays <= baseline", async (t) => {
  const maxHeightByWidth = { 390: 553, 720: 503, 1440: 363 }; // 7d834945ec4b healthy card heights (zh)
  for (const cfg of [
    { width: 390, mobile: true },
    { width: 720, mobile: true },
    { width: 1440, mobile: false },
  ]) {
    const { width, mobile } = cfg;
    const page = await open(t, { width, height: 960, mobile, lang: "zh", theme: "light" }, "?clean#/devices/connect");
    await page.addInitScript(() => {
      let real = window.fetch.bind(window);
      const wrap = (fn) => async (input, init) => {
        const u = new URL(typeof input === "string" ? input : input.url, location.href);
        const res = await fn(input, init);
        if (u.pathname.startsWith("/api/ha/")) {
          const body = await res.clone().json().catch(() => null);
          const target = body && (body.status || body);
          if (target && target.primary) {
            target.router = { supported: true, verified: true, read_only: false, epoch: 3, seq: 2735, files: 2182, lag_sec: 0 };
            if (target.warm_standbys?.[0]) {
              target.warm_standbys[0].router = { supported: true, verified: true, read_only: true, epoch: 3, seq: 2735, files: 2182, lag_sec: 2 };
            }
            return Response.json(body);
          }
        }
        return res;
      };
      let cur = wrap(real);
      Object.defineProperty(window, "fetch", { configurable: true, get: () => cur, set: (fn) => { cur = wrap(fn); } });
    });
    await page.reload({ waitUntil: "networkidle" });
    await page.locator("#ha-connect-card").waitFor({ state: "visible" });
    await page.waitForTimeout(100);

    const cardH = await page.locator("#ha-connect-card").evaluate((el) => Math.round(el.getBoundingClientRect().height));
    assert.ok(
      cardH <= maxHeightByWidth[width],
      `width ${width}: healthy card height (${cardH}px) must not exceed previous baseline (${maxHeightByWidth[width]}px)`,
    );

    if (!mobile) continue;

    const measured = await page.evaluate(() => {
      const btns = [...document.querySelectorAll("#ha-connect-card button")].filter((b) => b.getBoundingClientRect().height > 0);
      return btns.map((el) => {
        const r = el.getBoundingClientRect();
        const pr = el.parentElement.getBoundingClientRect();
        const xs = [
          Math.round(r.left + Math.min(20, r.width / 2)),
          Math.round(r.left + r.width / 2),
          Math.round(r.right - Math.min(10, r.width / 2)),
        ];
        const cy = Math.round(r.top + r.height / 2);
        const owns = (n) => Boolean(n && (n === el || el.contains(n)));
        let minSpan = 999, minUp = 999;
        for (const cx of xs) {
          let top = cy, bot = cy;
          for (let y = cy; y >= cy - 40; y--) { if (owns(document.elementFromPoint(cx, y))) top = y; else break; }
          for (let y = cy; y <= cy + 40; y++) { if (owns(document.elementFromPoint(cx, y))) bot = y; else break; }
          minSpan = Math.min(minSpan, bot - top + 1);
          minUp = Math.min(minUp, cy - top);
        }
        return {
          fold: el.dataset.haFold || "",
          label: el.dataset.haFold || el.id || el.textContent.trim().slice(0, 16),
          visH: Math.round(r.height),
          width: Math.round(r.width),
          parentWidth: Math.round(pr.width),
          minSpan,
          minUp,
        };
      });
    });

    const folds = measured.filter((m) => m.fold);
    assert.deepEqual(folds.map((f) => f.fold), ["primary", "warm", "grace", "cold"], `width ${width}: all 4 fold buttons present`);
    for (const f of folds) {
      assert.ok(f.visH <= 24, `width ${width} fold ${f.fold}: visible box stays compact (got ${f.visH}px)`);
      if (f.fold === "warm") {
        // Warm subline sits inside the fixed 31px gap between actions and standby picker; maximize transparent hit without expanding layout.
        assert.ok(f.width >= f.parentWidth - 1, `width ${width} fold warm: fills subline width (got ${f.width}/${f.parentWidth}px)`);
        assert.ok(f.minSpan >= 30, `width ${width} fold warm: fills available vertical clearance without overlap (got ${f.minSpan}px)`);
        assert.ok(f.minUp >= 10, `width ${width} fold warm: extends >=10px above center so +7px tap stays on warm fold (got ${f.minUp}px)`);
      } else if (f.fold === "grace") {
        // Grace title sits inside the 43px clearance between standby picker (44px hit) and seg top edge without expanding layout.
        assert.ok(f.minSpan >= 42, `width ${width} fold grace: fills available clearance without overlapping neighbors (got ${f.minSpan}px)`);
      } else {
        assert.ok(f.minSpan >= 44, `width ${width} fold ${f.fold}: elementFromPoint span must be >=44px (got ${f.minSpan}px)`);
      }
    }
    for (const b of measured.filter((m) => !m.fold)) {
      assert.ok(b.visH <= 34, `width ${width} control ${b.label}: visible box stays compact (got ${b.visH}px)`);
      assert.ok(b.minSpan >= 44, `width ${width} control ${b.label}: elementFromPoint span must be >=44px (got ${b.minSpan}px)`);
    }

    // Real tap 7px above the warm chevron SVG center must expand the warm fold and NEVER open #ha-warm-form
    if (width === 390) {
      const svgBox = await page.locator('#ha-connect-card [data-ha-fold="warm"] svg').boundingBox();
      assert.ok(svgBox, "warm fold chevron SVG visible on 390");
      await page.touchscreen.tap(svgBox.x + svgBox.width / 2, svgBox.y + svgBox.height / 2 - 7);
      await page.waitForTimeout(80);
      assert.equal(await page.locator("#ha-warm-form").count(), 0, "tapping 7px above warm chevron must NOT open Add Standby form");
      assert.equal(await page.locator('#ha-connect-card [data-ha-fold="warm"]').getAttribute("aria-expanded"), "true", "tapping 7px above warm chevron must toggle warm fold open");
      await page.locator('#ha-connect-card [data-ha-fold="warm"]').click();
      await page.waitForFunction(() => document.querySelector('#ha-connect-card [data-ha-fold="warm"]')?.getAttribute("aria-expanded") === "false");
      await page.waitForTimeout(50);
    }

    // Real taps on the edges of every visible button; the capture listener prevents side effects
    const singlePage = await open(t, { width, height: 960, mobile, lang: "zh", theme: "light" }, "?ha=single&clean#/devices/connect");
    await singlePage.locator("#ha-connect-card").waitFor({ state: "visible" });
    for (const [state, p] of [["normal", page], ["single", singlePage]]) {
      const edgeBtns = await p.evaluate(() => {
        const visible = () => [...document.querySelectorAll("#ha-connect-card button")].filter((b) => b.getBoundingClientRect().height > 0);
        document.addEventListener("click", (e) => {
          // A background refresh redraws the card, so look the buttons up again on every tap
          window.__edgeHit = visible().indexOf(e.target.closest("button"));
          e.preventDefault();
          e.stopImmediatePropagation();
        }, true);
        return visible().map((b) => {
          const r = b.getBoundingClientRect();
          return { label: b.dataset.haFold || b.dataset.haAct || b.id || b.textContent.trim().slice(0, 12), cx: r.left + Math.min(r.width / 2, 24), top: r.top, h: r.height };
        });
      });
      assert.ok(edgeBtns.length >= 4, `width ${width} ${state}: buttons present`);
      for (const [i, b] of edgeBtns.entries()) {
        for (const dy of [1, 3, Math.floor(b.h / 2), b.h - 3, b.h - 1]) {
          await p.touchscreen.tap(b.cx, b.top + dy);
          const hit = await p.evaluate(() => { const h = window.__edgeHit; window.__edgeHit = null; return h; });
          assert.equal(hit, i, `width ${width} ${state}: tap on ${b.label} dy=${dy.toFixed(1)} hit ${edgeBtns[hit]?.label ?? "nothing"}`);
        }
      }
    }

    // Primary read-only collapsed: tapping top edge (1/3/8/11/13/15/29/31px) of Verify button must ALWAYS hit verify-router, never primary fold
    const pVerify = await open(t, { width, height: 960, mobile: true, lang: "zh", theme: "light" }, "?clean#/devices/connect");
    await pVerify.addInitScript(() => {
      let real = window.fetch.bind(window);
      const wrap = (fn) => async (input, init) => {
        const u = new URL(typeof input === "string" ? input : input.url, location.href);
        const res = await fn(input, init);
        if (u.pathname.startsWith("/api/ha/")) {
          const body = await res.clone().json().catch(() => null);
          const target = body && (body.status || body);
          if (target && target.primary) {
            target.router = { supported: true, verified: false, read_only: true, epoch: 3, seq: 2735, files: 2182, lag_sec: 0, error: "read-only" };
            if (target.warm_standbys?.[0]) {
              target.warm_standbys[0].router = { supported: true, verified: true, read_only: true, epoch: 3, seq: 2735, files: 2182, lag_sec: 2 };
            }
            return Response.json(body);
          }
        }
        return res;
      };
      let cur = wrap(real);
      Object.defineProperty(window, "fetch", { configurable: true, get: () => cur, set: (fn) => { cur = wrap(fn); } });
    });
    await pVerify.reload({ waitUntil: "networkidle" });
    await pVerify.locator('#ha-connect-card [data-ha-act="verify-router"]').waitFor({ state: "visible" });
    await pVerify.locator('#ha-connect-card [data-ha-fold="primary"]').click();
    assert.equal(await pVerify.locator('#ha-connect-card [data-ha-fold="primary"]').getAttribute("aria-expanded"), "false");
    assert.equal(await pVerify.locator('#ha-connect-card [data-ha-fold="primary"] .attn').count(), 1, "collapsed primary issue must keep visible .attn highlight");
    await pVerify.evaluate(() => {
      window.__vHits = [];
      document.addEventListener("click", (e) => {
        const b = e.target.closest("button");
        window.__vHits.push(b ? (b.dataset.haFold ? `FOLD:${b.dataset.haFold}` : (b.dataset.haAct || b.id || "")) : "NONE");
        e.preventDefault();
        e.stopImmediatePropagation();
      }, true);
    });
    const vrBox = await pVerify.locator('#ha-connect-card [data-ha-act="verify-router"]').boundingBox();
    assert.ok(vrBox, "verify-router button visible");
    for (const dy of [1, 3, 8, 11, 13, 15, 29, 31]) {
      await pVerify.evaluate(() => { window.__vHits = []; });
      await pVerify.touchscreen.tap(vrBox.x + vrBox.width / 2, vrBox.y + dy);
      const hit = await pVerify.evaluate(() => window.__vHits[0]);
      assert.equal(hit, "verify-router", `width ${width} collapsed primary: verify-router dy=${dy} must hit verify-router (got ${hit})`);
    }
  }
});

test("R2-4: collapsed warning stays amber, same issue stays collapsed across refreshes, and new issue category or standby switch re-expands", async (t) => {
  const page = await open(t, { width: 720, height: 960, mobile: true, lang: "zh", theme: "light" }, "?ha=standby&clean#/devices/connect");
  await page.addInitScript(() => {
    const origSetInterval = window.setInterval;
    window.__haPolls = [];
    window.setInterval = function (fn, ms, ...rest) {
      if (ms === 15_000) return window.__haPolls.push(fn); // run only by pollRefresh
      return origSetInterval.call(this, fn, ms, ...rest);
    };
    window.__r24State = {
      sys: "standby",
      warmId: "warm-a",
      warmUrl: "https://standby-a.example.com",
      warmName: "standby-a",
      warmRouter: { supported: true, verified: true, read_only: true, epoch: 3, seq: 2735, files: 2182, lag_sec: 0 },
    };
    let real = window.fetch.bind(window);
    const wrap = (fn) => async (input, init) => {
      const u = new URL(typeof input === "string" ? input : input.url, location.href);
      const res = await fn(input, init);
      if (u.pathname.startsWith("/api/ha/")) {
        const body = await res.clone().json().catch(() => null);
        const target = body && (body.status || body);
        if (target && target.primary) {
          const s = window.__r24State;
          target.sys = s.sys;
          target.router = { supported: true, verified: true, read_only: s.sys === "standby", epoch: 3, seq: 2735, files: 2182, lag_sec: 0 };
          target.active_warm_id = s.warmId;
          target.warm_standbys = [{
            id: s.warmId,
            name: s.warmName,
            url: s.warmUrl,
            reachable: true,
            synced: true,
            sync_lag_sec: 2,
            latency_ms: 42,
            last_error: s.warmError || "",
            router: s.warmRouter,
          }];
          return Response.json(body);
        }
      }
      return res;
    };
    let cur = wrap(real);
    Object.defineProperty(window, "fetch", { configurable: true, get: () => cur, set: (fn) => { cur = wrap(fn); } });
  });
  await page.reload({ waitUntil: "networkidle" });
  const warmFold = page.locator('#ha-connect-card [data-ha-fold="warm"]');
  const warmKv = page.locator("#ha-warm-row .ha-subline .ha-kv");
  const pollRefresh = async () => {
    await page.evaluate(() => {
      window.__cardBeforePoll = document.querySelector("#ha-connect-card");
      for (const fn of window.__haPolls) fn();
    });
    await page.waitForFunction(() => {
      const card = document.querySelector("#ha-connect-card");
      return card && card !== window.__cardBeforePoll;
    });
  };

  // 1. Promoted standby with unexpected read_only=true -> auto-expanded & amber (NOT green)
  assert.equal(await warmFold.getAttribute("aria-expanded"), "true");
  assert.equal(await warmKv.evaluate((el) => el.classList.contains("attn") && !el.classList.contains("ok")), true, "promoted read_only standby subline must be amber (.attn), never green (.ok)");

  // Collapse it manually -> subline MUST stay amber even while collapsed; repeated refreshes of same issue keep it collapsed
  await warmFold.click();
  assert.equal(await warmFold.getAttribute("aria-expanded"), "false");
  assert.equal(await warmKv.evaluate((el) => el.classList.contains("attn") && !el.classList.contains("ok")), true, "collapsed Router issue must keep amber subline");
  await pollRefresh();
  assert.equal(await warmFold.getAttribute("aria-expanded"), "false", "same issue stays collapsed across refresh");

  // 2. Same promoted standby now also becomes verified=false -> new category MUST re-expand
  await page.evaluate(() => { window.__r24State.warmRouter = { ...window.__r24State.warmRouter, verified: false }; });
  await pollRefresh();
  assert.equal(await warmFold.getAttribute("aria-expanded"), "true", "adding verified=false on collapsed read-only standby must re-expand");

  // 3. Normal primary mode: router lag -> collapse -> switch to unverified -> re-expand -> collapse -> same stays collapsed -> switch to unsupported -> re-expand
  await page.evaluate(() => {
    window.__r24State.sys = "healthy";
    window.__r24State.warmRouter = { supported: true, verified: true, read_only: true, epoch: 3, seq: 2735, files: 2182, lag_sec: 210 };
  });
  await pollRefresh();
  assert.equal(await warmFold.getAttribute("aria-expanded"), "true");
  await warmFold.click();
  assert.equal(await warmFold.getAttribute("aria-expanded"), "false");
  assert.equal(await warmKv.evaluate((el) => el.classList.contains("attn")), true, "collapsed Router lag must keep amber subline");

  await page.evaluate(() => {
    window.__r24State.warmRouter = { supported: true, verified: false, read_only: true, epoch: 3, seq: 2735, files: 2182, lag_sec: 2 };
  });
  await pollRefresh();
  assert.equal(await warmFold.getAttribute("aria-expanded"), "true", "lag -> unverified category change must re-expand");

  await warmFold.click();
  assert.equal(await warmFold.getAttribute("aria-expanded"), "false");
  await pollRefresh();
  assert.equal(await warmFold.getAttribute("aria-expanded"), "false", "repeated refresh of same unverified issue stays collapsed");

  await page.evaluate(() => {
    window.__r24State.warmRouter = { supported: false };
  });
  await pollRefresh();
  assert.equal(await warmFold.getAttribute("aria-expanded"), "true", "unverified -> unsupported category change must re-expand");

  // 4. Standby A unverified -> collapse -> switch to standby B unverified -> re-expand -> switch back to standby A unverified -> re-expand again
  await page.evaluate(() => {
    window.__r24State.warmId = "warm-a";
    window.__r24State.warmName = "standby-a";
    window.__r24State.warmUrl = "https://standby-a.example.com";
    window.__r24State.warmRouter = { supported: true, verified: false, read_only: true, epoch: 3, seq: 2735, files: 2182, lag_sec: 2 };
  });
  await pollRefresh();
  assert.equal(await warmFold.getAttribute("aria-expanded"), "true");
  await warmFold.click();
  assert.equal(await warmFold.getAttribute("aria-expanded"), "false");

  await page.evaluate(() => {
    window.__r24State.warmId = "warm-b";
    window.__r24State.warmName = "standby-b";
    window.__r24State.warmUrl = "https://standby-b.example.com";
  });
  await pollRefresh();
  assert.equal(await warmFold.getAttribute("aria-expanded"), "true", "switching from collapsed standby A to standby B with same unverified issue must re-expand");

  await page.evaluate(() => {
    window.__r24State.warmId = "warm-a";
    window.__r24State.warmName = "standby-a";
    window.__r24State.warmUrl = "https://standby-a.example.com";
  });
  await pollRefresh();
  assert.equal(await warmFold.getAttribute("aria-expanded"), "true", "switching back to standby A must re-expand because prior dismissal was cleared");

  // 5. The same network error carries a new local port on every poll; only a different error re-expands
  const setError = (msg) => page.evaluate((m) => { window.__r24State.warmError = m; }, msg);
  await setError("read tcp 10.0.0.1:43210->203.0.113.7:443: connection reset by peer");
  await pollRefresh();
  assert.equal(await warmFold.getAttribute("aria-expanded"), "true");
  await warmFold.click();
  await setError("read tcp 10.0.0.1:51884->203.0.113.7:443: connection reset by peer");
  await pollRefresh();
  assert.equal(await warmFold.getAttribute("aria-expanded"), "false", "same network error with another local port stays collapsed");
  await setError("read tcp 10.0.0.1:51890->203.0.113.7:443: i/o timeout");
  await pollRefresh();
  assert.equal(await warmFold.getAttribute("aria-expanded"), "true", "a different network error must re-expand");
});

test("R2-3: lagging standby Router still shows generation and file count when they match primary", async (t) => {
  const page = await open(t, { width: 720, height: 900, mobile: true, lang: "zh", theme: "light" }, "?ha=lagging&clean#/devices/connect");
  await page.addInitScript(() => {
    let real = window.fetch.bind(window);
    const wrap = (fn) => async (input, init) => {
      const u = new URL(typeof input === "string" ? input : input.url, location.href);
      const res = await fn(input, init);
      if (u.pathname.startsWith("/api/ha/")) {
        const body = await res.clone().json().catch(() => null);
        const target = body && (body.status || body);
        if (target && target.primary && target.warm_standbys?.[0]) {
          target.router = { supported: true, verified: true, read_only: false, epoch: 3, seq: 2735, files: 2182, lag_sec: 0 };
          target.warm_standbys[0].router = { supported: true, verified: true, read_only: true, epoch: 3, seq: 2735, files: 2182, lag_sec: 210 };
          return Response.json(body);
        }
      }
      return res;
    };
    let cur = wrap(real);
    Object.defineProperty(window, "fetch", { configurable: true, get: () => cur, set: (fn) => { cur = wrap(fn); } });
  });
  await page.reload({ waitUntil: "networkidle" });
  const router = page.locator("#ha-warm-row .ha-router-status.attn");
  await router.waitFor({ state: "visible" });
  const txt = (await router.textContent()) || "";
  assert.match(txt, /3\.2735/, `lagging standby Router must keep generation even when matching primary (got ${txt})`);
  assert.match(txt, /2182/, `lagging standby Router must keep file count even when matching primary (got ${txt})`);
  assert.match(txt, /落后 210 秒/, `lagging standby Router must keep lag seconds (got ${txt})`);
});
