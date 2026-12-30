// Headless Chromium E2E regressions for unified settings-row layout (feat/settings-row-layout).
// Fails on origin/main (which enlarges controls to 44-48px and stacks them full-width on mobile)
// and verifies all 5 layout rules + non-overlapping 44px transparent hit targets across viewports.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";
import { pinLatinFonts } from "./latin-fonts.mjs";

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

async function open(t, { width = 390, height = 844, mobile = width <= 760, lang = "zh", theme = "light", text = "normal" }, hash) {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
    hasTouch: mobile,
    isMobile: mobile,
    locale: lang === "en" ? "en-US" : "zh-CN",
    colorScheme: theme,
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  t.after(() => context.close());
  const errors = [];
  await pinLatinFonts(context);
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context);
  await context.addInitScript(({ th, lg, tx }) => {
    if (sessionStorage.getItem("__test_seeded__")) return;
    sessionStorage.setItem("__test_seeded__", "1");
    localStorage.setItem("duomu.theme", JSON.stringify(th));
    localStorage.removeItem("duomu.skin");
    localStorage.setItem("duomu.lang", JSON.stringify(lg));
    if (tx && tx !== "normal") localStorage.setItem("duomu.text", JSON.stringify(tx));
    else localStorage.removeItem("duomu.text");
  }, { th: theme, lg: lang, tx: text });
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  page.on("pageerror", (err) => errors.push(err.message));
  await page.goto(demo + "?clean" + hash, { waitUntil: "networkidle" });
  t.after(() => assert.deepEqual(errors, [], "page errors"));
  return page;
}

async function auditControls(page, rootSel, expectTouchHit) {
  return page.evaluate(({ rootSel, expectTouchHit }) => {
    const root = document.querySelector(rootSel);
    if (!root) return { missing: true };
    const overflowX = Math.max(0, document.documentElement.scrollWidth - window.innerWidth);
    const items = [];
    const hitBoxes = [];
    const sel = ".set-row .btn.small, .set-row-group .btn.small, .set-row-head .btn.small, .set-row-field .btn.small, .ha-card-h-acts .btn.small, .set-row .pick, .set-row-group .pick, .set-row-field .pick, .set-row .seg > button, .set-row-group .seg > button, .set-row-field .seg > button, .set-row .switch, .set-row-group .switch, .set-row-field .switch";
    for (const el of root.querySelectorAll(sel)) {
      const r = el.getBoundingClientRect();
      if (r.width === 0 || r.height === 0) continue;
      const isSwitch = el.classList.contains("switch");
      const isSegBtn = el.parentElement?.classList.contains("seg");
      const pseudo = isSwitch ? "::before" : "::after";
      const cs = getComputedStyle(el);
      const ps = getComputedStyle(el, pseudo);
      let top = r.top, bottom = r.bottom, left = r.left, right = r.right;
      if (ps.content && ps.content !== "none") {
        const bt = parseFloat(cs.borderTopWidth) || 0;
        const bb = parseFloat(cs.borderBottomWidth) || 0;
        const bl = parseFloat(cs.borderLeftWidth) || 0;
        const br = parseFloat(cs.borderRightWidth) || 0;
        top = r.top + bt + (parseFloat(ps.top) || 0);
        bottom = r.bottom - bb - (parseFloat(ps.bottom) || 0);
        left = r.left + bl + (parseFloat(ps.left) || 0);
        right = r.right - br - (parseFloat(ps.right) || 0);
      }
      const hitH = Math.round((bottom - top) * 10) / 10;
      const h = Math.round(r.height * 10) / 10;
      const w = Math.round(r.width * 10) / 10;
      items.push({ cls: el.className || el.tagName, isSwitch, isSegBtn, w, h, hitH });
      if (expectTouchHit) {
        hitBoxes.push({ el: el.textContent?.trim() || el.className, top, bottom, left, right });
      }
    }
    const overlaps = [];
    for (let i = 0; i < hitBoxes.length; i++) {
      for (let j = i + 1; j < hitBoxes.length; j++) {
        const a = hitBoxes[i], b = hitBoxes[j];
        const ox = Math.min(a.right, b.right) - Math.max(a.left, b.left);
        const oy = Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top);
        if (ox > 0.5 && oy > 0.5) {
          overlaps.push({ a: a.el, b: b.el, ox: Math.round(ox * 10) / 10, oy: Math.round(oy * 10) / 10 });
        }
      }
    }
    return { missing: false, overflowX, count: items.length, items, overlaps };
  }, { rootSel, expectTouchHit });
}

test("Devices -> Connect HA card obeys all 5 rules on 360/390/710/860/1440 with zero overlap and bilingual reload", async (t) => {
  for (const width of [360, 390, 710, 860, 1440]) {
    const mobile = width <= 760;
    const page = await open(t, { width, mobile, lang: "zh", theme: width === 360 ? "dark" : "light" }, "#/devices/connect");
    await page.locator("#ha-connect-card").waitFor({ state: "visible" });
    const audit = await auditControls(page, "#ha-connect-card", mobile);
    assert.equal(audit.missing, false);
    assert.equal(audit.overflowX, 0, `width ${width}: zero horizontal overflow`);
    assert.ok(audit.count >= 8, `width ${width}: expected controls in HA card`);
    assert.deepEqual(audit.overlaps, [], `width ${width}: transparent hit areas must not overlap`);
    for (const item of audit.items) {
      if (item.isSegBtn) assert.ok(item.h >= 26 && item.h <= 30, `width ${width}: seg btn height ~28px (got ${item.h})`);
      else if (!item.isSwitch) assert.ok(item.h >= 30 && item.h <= 34, `width ${width}: control ${item.cls} visible height ~32px (got ${item.h})`);
      if (mobile) assert.ok(item.hitH >= 43.5, `width ${width}: mobile touch hit height >=44px for ${item.cls} (got ${item.hitH})`);
    }
    const structure = await page.evaluate((isMobile) => {
      const warmKeys = [...document.querySelectorAll("#ha-warm-row .set-row-key")].map((e) => e.textContent.trim());
      const coldKeys = [...document.querySelectorAll("#ha-cold-row .set-row-key")].map((e) => e.textContent.trim());
      const alignedRight = (rowSel, btnSel) => {
        const title = document.querySelector(`${rowSel} .set-row-head-title`);
        const btn = document.querySelector(btnSel);
        if (!title || !btn) return false;
        if (!isMobile) return btn.getBoundingClientRect().width > 0;
        const tr = title.getBoundingClientRect(), br = btn.getBoundingClientRect();
        return br.left >= tr.right - 2 && Math.abs((br.top + br.height / 2) - (tr.top + tr.height / 2)) < 20;
      };
      const snapInHead = alignedRight("#ha-cold-row", "#ha-cold-snap-btn");
      const addInHead = alignedRight("#ha-warm-row", "#ha-add-warm-btn");
      const coldPickR = document.querySelector("#ha-cold-row .pick").getBoundingClientRect();
      const coldRowR = document.querySelector("#ha-cold-row").getBoundingClientRect();
      const graceTitleR = document.querySelector("#ha-grace-row .set-row-title").getBoundingClientRect();
      const graceSegR = document.querySelector("#ha-grace-seg").getBoundingClientRect();
      const coldSegR = document.querySelector("#ha-cold-seg").getBoundingClientRect();
      const coldHowOftenR = document.querySelectorAll("#ha-cold-row .set-row-key")[1].getBoundingClientRect();
      const coldSnapR = document.querySelector("#ha-cold-snap-btn").getBoundingClientRect();
      return {
        warmKeys, coldKeys, snapInHead, addInHead,
        coldPickNotFull: coldPickR.width < coldRowR.width - 40,
        graceWrapped: graceSegR.top > graceTitleR.bottom - 2,
        coldSegOneLine: coldHowOftenR.width > 0
          ? Math.abs(coldSegR.top - coldHowOftenR.top) < 12
          : Math.abs(coldSegR.top - coldSnapR.top) < 12,
      };
    }, mobile);
    assert.deepEqual(structure.warmKeys, ["备机"]);
    assert.deepEqual(structure.coldKeys, ["存到", "多久一次"]);
    assert.equal(structure.snapInHead, true, `width ${width}: snapshot button sits in header right`);
    assert.equal(structure.addInHead, true, `width ${width}: add-warm button sits in header right`);
    assert.equal(structure.coldPickNotFull, true, `width ${width}: cold picker is compact, not full-width`);
    assert.equal(structure.coldSegOneLine, true, `width ${width}: daily/weekly seg stays single-line`);
    if (width >= 710) {
      assert.equal(structure.graceWrapped, false, `width ${width}: 4-item grace seg stays single-line on wide viewport`);
    }
  }

  // Verify Rule 4 in English (deterministic Latin glyph widths on Linux CI & macOS):
  // On 360px "Auto-failover grace period" + 4-item seg cannot fit on 1 line -> wraps to full row width;
  // On 760px (foldable two-pane main column ~426px, still inside <=760px Rule 4) it fits on 1 line -> stays compact desktop width.
  for (const width of [360, 760]) {
    const pRule4 = await open(t, { width, mobile: width <= 760, lang: "en", theme: "light" }, "#/devices/connect");
    await pRule4.locator("#ha-grace-seg").waitFor({ state: "visible" });
    const r4 = await pRule4.evaluate(() => {
      const row = document.querySelector("#ha-grace-row");
      const cs = getComputedStyle(row);
      const mainW = Math.round(row.getBoundingClientRect().width - parseFloat(cs.paddingLeft) - parseFloat(cs.paddingRight));
      const title = document.querySelector("#ha-grace-row .set-row-title").getBoundingClientRect();
      const seg = document.querySelector("#ha-grace-seg").getBoundingClientRect();
      return { wrapped: seg.top > title.bottom - 2, segW: Math.round(seg.width), mainW };
    });
    if (width === 360) {
      assert.equal(r4.wrapped, true, `EN 360px grace seg must wrap onto its own row (${JSON.stringify(r4)})`);
      assert.ok(r4.segW >= r4.mainW - 2, `EN 360px wrapped grace seg must fill full row (${JSON.stringify(r4)})`);
    } else {
      assert.equal(r4.wrapped, false, `EN 760px grace seg must stay single-line (${JSON.stringify(r4)})`);
      assert.ok(r4.segW < r4.mainW - 40, `EN 760px single-line grace seg must stay compact (${JSON.stringify(r4)})`);
    }
  }

  // Narrow desktop (780 & 900px, pointer: fine, EN for font-deterministic glyph widths):
  // HA Connect and Prompt Buttons must wrap controls onto the next line like main
  // instead of crushing the title/description column.
  for (const width of [780, 900]) {
    const pNarrow = await open(t, { width, height: 900, mobile: false, lang: "en", theme: "light" }, "#/devices/connect");
    await pNarrow.locator("#ha-connect-card").waitFor({ state: "visible" });
    const haWrap = await pNarrow.evaluate(() => {
      const warmPl = document.querySelector("#ha-warm-row .pl").getBoundingClientRect();
      const warmVal = document.querySelector("#ha-warm-row .ha-pref-val").getBoundingClientRect();
      const coldPl = document.querySelector("#ha-cold-row .pl").getBoundingClientRect();
      const coldVal = document.querySelector("#ha-cold-row .ha-pref-val").getBoundingClientRect();
      return {
        warmPlW: Math.round(warmPl.width),
        warmWrapped: warmVal.top >= warmPl.bottom - 1,
        coldPlW: Math.round(coldPl.width),
        coldWrapped: coldVal.top >= coldPl.bottom - 1,
      };
    });
    assert.ok(haWrap.warmPlW >= 360, `desktop ${width}px HA warm label must not be crushed (got ${haWrap.warmPlW}px)`);
    assert.equal(haWrap.warmWrapped, true, `desktop ${width}px HA warm controls must wrap below label`);
    assert.ok(haWrap.coldPlW >= 360, `desktop ${width}px HA cold label must not be crushed (got ${haWrap.coldPlW}px)`);
    assert.equal(haWrap.coldWrapped, true, `desktop ${width}px HA cold controls must wrap below label`);

    await pNarrow.evaluate(() => { location.hash = "#/auto/hooks/ext/prompt-buttons"; });
    await pNarrow.locator("[data-pb-prefs-card]").waitFor({ state: "visible" });
    const pbWrap = await pNarrow.evaluate(() => {
      const rows = [...document.querySelectorAll("[data-pb-prefs-card] .pb-pref-row")];
      return rows.map((r) => {
        const lb = r.querySelector(".pb-pref-label").getBoundingClientRect();
        const ct = r.querySelector(".pb-pref-ctrl").getBoundingClientRect();
        return { lbW: Math.round(lb.width), wrapped: ct.top >= lb.bottom - 1 };
      });
    });
    assert.ok(pbWrap[0].lbW >= 220, `desktop ${width}px prompt-buttons preview label must stay >=220px (got ${pbWrap[0].lbW}px)`);
    if (width === 780) assert.equal(pbWrap[0].wrapped, true, `desktop 780px EN prompt-buttons preview must wrap (${JSON.stringify(pbWrap[0])})`);
    assert.ok(pbWrap[1].lbW >= 360 && pbWrap[1].wrapped, `desktop ${width}px EN prompt-buttons quick entries must wrap cleanly (${JSON.stringify(pbWrap[1])})`);
  }

  // Switch to EN, persist, reload, and verify 0 CJK + EN plain-language labels
  const pEn = await open(t, { width: 390, mobile: true, lang: "zh", theme: "dark" }, "#/devices/connect");
  await pEn.locator("#ha-connect-card").waitFor({ state: "visible" });
  await pEn.evaluate(() => { globalThis.DuomuI18n.setLang("en"); });
  await pEn.reload({ waitUntil: "networkidle" });
  await pEn.locator("#ha-connect-card").waitFor({ state: "visible" });
  const enCheck = await pEn.evaluate(() => {
    const text = document.querySelector("#ha-connect-card").textContent;
    const keys = [...document.querySelectorAll("#ha-connect-card .set-row-key")].map((e) => e.textContent.trim());
    return { hasCjk: /[\u4e00-\u9fff]/.test(text), keys, overflowX: Math.max(0, document.documentElement.scrollWidth - window.innerWidth) };
  });
  assert.equal(enCheck.hasCjk, false, "EN reload must leave 0 CJK in HA card");
  assert.deepEqual(enCheck.keys, ["Standby", "Save to", "How often"]);
  assert.equal(enCheck.overflowX, 0);
});

test("Settings -> General pure-CSS Rule 4 wraps only 4-item Skin on 390px and keeps all single-line on 710/860px", async (t) => {
  for (const width of [360, 390, 710, 860, 1440]) {
    const mobile = width <= 760;
    const page = await open(t, { width, mobile, lang: "zh", text: width === 360 ? "large" : "normal" }, "#/settings/general");
    await page.locator("#prefs-body .card").first().waitFor({ state: "visible" });
    const audit = await auditControls(page, "#prefs-body", mobile);
    assert.equal(audit.overflowX, 0, `general width ${width}: zero overflow`);
    assert.deepEqual(audit.overlaps, [], `general width ${width}: zero hit-area overlap`);
    const segs = await page.evaluate(() => [...document.querySelectorAll("#prefs-body .set-row-has-seg")].map((row) => {
      const mainR = row.querySelector(".set-row-main").getBoundingClientRect();
      const rowR = row.getBoundingClientRect();
      const mainW = mainR.width > 0 ? mainR.width : rowR.width;
      const tr = row.querySelector(".set-row-title").getBoundingClientRect();
      const sr = row.querySelector(".seg").getBoundingClientRect();
      return {
        key: row.querySelector(".seg").dataset.pref,
        wrapped: sr.top > tr.bottom - 2,
        segW: Math.round(sr.width),
        mainW: Math.round(mainW),
        segH: Math.round(sr.height),
      };
    }));
    for (const s of segs) {
      assert.ok(s.segH >= 30 && s.segH <= 36, `width ${width} ${s.key}: single-line seg height ~32px (got ${s.segH})`);
      if (s.wrapped) {
        assert.ok(s.segW >= s.mainW - 2, `width ${width} ${s.key}: wrapped seg fills full row (${s.segW}/${s.mainW})`);
      } else {
        assert.ok(s.segW < s.mainW - 10, `width ${width} ${s.key}: 1-line seg stays compact (${s.segW}/${s.mainW})`);
      }
    }
    if (width >= 710) {
      assert.ok(segs.every((s) => !s.wrapped), `width ${width}: all general segs stay single-line`);
    }
  }
  // EN 360px: 4-item Skin wraps to full row while compact Theme stays 1-line
  const pEnGen = await open(t, { width: 360, mobile: true, lang: "en" }, "#/settings/general");
  await pEnGen.locator("#prefs-body .card").first().waitFor({ state: "visible" });
  const enGen = await pEnGen.evaluate(() => Object.fromEntries(
    [...document.querySelectorAll("#prefs-body .set-row-has-seg")].map((row) => {
      const main = row.querySelector(".set-row-main").getBoundingClientRect();
      const tr = row.querySelector(".set-row-title").getBoundingClientRect();
      const sr = row.querySelector(".seg").getBoundingClientRect();
      return [row.querySelector(".seg").dataset.pref, { wrapped: sr.top > tr.bottom - 2, segW: Math.round(sr.width), mainW: Math.round(main.width) }];
    }),
  ));
  assert.equal(enGen.skin.wrapped, true, `EN 360px skin wraps to full row (${JSON.stringify(enGen.skin)})`);
  assert.ok(enGen.skin.segW >= enGen.skin.mainW - 2, "EN 360px wrapped skin fills row");
  assert.equal(enGen.theme.wrapped, false, `EN 360px theme stays 1-line (${JSON.stringify(enGen.theme)})`);
});

test("Remaining settings areas (Duomu, Scopes, Prompt Buttons, KB, Ext Detail, Inbox Conv, Timers) keep 32px visible controls and 0 overflow on 360/390/860px", async (t) => {
  const routes = [
    { name: "duomu", hash: "#/settings/duomu", wait: "#settings-form .set-row-field", root: "#settings-form" },
    { name: "scopes", hash: "#/settings/scopes", wait: "#scopes-settings-body .scopes-form", root: "#scopes-settings-body .scopes-editor-card" },
    { name: "prompt-buttons", hash: "#/auto/hooks/ext/prompt-buttons", wait: "[data-pb-prefs-card] .set-row", root: "[data-pb-prefs-card]" },
    { name: "kb", hash: "#/auto/hooks/ext/kb", wait: "#kb-sets-general .set-row-group", root: "#kb-panel-mount" },
    { name: "ext-larkx", hash: "#/auto/hooks/ext/larkx", wait: ".ext-config .set-row-field", root: "#auto-body" },
    { name: "timers", hash: "#/auto/timers", wait: "#timer-form .tm-mode", root: "#timer-form" },
  ];
  for (const r of routes) {
    for (const width of [360, 390, 860]) {
      const mobile = width <= 760;
      const page = await open(t, { width, mobile, lang: width === 360 ? "en" : "zh", theme: width === 360 ? "dark" : "light" }, r.hash);
      await page.locator(r.wait).first().waitFor({ state: "visible" });
      const audit = await auditControls(page, r.root, mobile);
      assert.equal(audit.missing, false, `${r.name}@${width}: root found`);
      assert.equal(audit.overflowX, 0, `${r.name}@${width}: zero overflow`);
      assert.ok(audit.count > 0, `${r.name}@${width}: has settings controls`);
      assert.deepEqual(audit.overlaps, [], `${r.name}@${width}: zero hit-area overlap`);
      for (const item of audit.items) {
        if (item.isSegBtn) assert.ok(item.h >= 26 && item.h <= 30, `${r.name}@${width}: seg btn height ~28px (got ${item.h})`);
        else if (!item.isSwitch) assert.ok(item.h >= 30 && item.h <= 34, `${r.name}@${width}: ${item.cls} visible height ~32px (got ${item.h})`);
        if (mobile) assert.ok(item.hitH >= 43.5, `${r.name}@${width}: mobile touch hit >=44px for ${item.cls} (got ${item.hitH})`);
      }
    }
  }
});

test("Review R1 P1/P2 regressions: elementFromPoint 44px hits, Timers summary & desktop pickers, Scope box padding, Lease right-ellipsis, Inbox Conv, and out-of-scope modal guard", async (t) => {
  const measureHitSpan = async (page, selector) => page.evaluate((sel) => {
    const el = document.querySelector(sel);
    if (!el) return null;
    el.scrollIntoView({ block: "center" });
    const r = el.getBoundingClientRect();
    const cx = r.left + r.width / 2;
    const ownerLabel = el.closest("label");
    const isHit = (node) => {
      if (!node) return false;
      if (node === el || el.contains(node)) return true;
      if (ownerLabel && (node === ownerLabel || (ownerLabel.contains(node) && !node.closest("button, select")))) return true;
      return false;
    };
    const cy = Math.round(r.top + r.height / 2);
    let top = cy, bottom = cy;
    for (let y = cy; y >= cy - 30; y--) {
      if (isHit(document.elementFromPoint(cx, y))) top = y;
      else break;
    }
    for (let y = cy; y <= cy + 30; y++) {
      if (isHit(document.elementFromPoint(cx, y))) bottom = y;
      else break;
    }
    const bottomEdgeNode = document.elementFromPoint(cx, r.bottom - 1);
    return {
      visH: Math.round(r.height * 10) / 10,
      hitSpan: bottom - top + 1,
      bottomEdgeHitsSelf: isHit(bottomEdgeNode),
      bottomEdgeTag: bottomEdgeNode?.textContent?.trim() || bottomEdgeNode?.className || "",
    };
  }, selector);

  // 1. Timers on 360px & 390px (ZH & EN): summary stays inside card, weekly/custom elementFromPoint hits >= 43px with 0 overlap, custom clock 32px
  for (const [width, lang] of [[360, "zh"], [390, "zh"], [390, "en"]]) {
    const page = await open(t, { width, mobile: true, lang }, "#/auto/timers");
    await page.locator("#timer-form .tm-mode button").first().waitFor({ state: "visible" });
    const sumCheck = await page.evaluate(() => {
      const form = document.querySelector("#timer-form").getBoundingClientRect();
      const sum = document.querySelector("#timer-form .tm-sum");
      const r = sum.getBoundingClientRect();
      return { text: sum.textContent.trim(), inView: r.width > 20 && r.left >= form.left - 1 && r.right <= form.right + 1 && r.right <= window.innerWidth };
    });
    assert.ok(sumCheck.text.length > 0 && sumCheck.inView, `timers@${width}/${lang}: summary visible inside form (${JSON.stringify(sumCheck)})`);

    const clockHit = await measureHitSpan(page, '#timer-form input[name="clock"]');
    assert.ok(clockHit.visH >= 30 && clockHit.visH <= 34, `timers@${width}/${lang}: clock visible 32px (${JSON.stringify(clockHit)})`);
    assert.ok(clockHit.hitSpan >= 43, `timers@${width}/${lang}: clock elementFromPoint >= 43px (${JSON.stringify(clockHit)})`);

    // Switch to custom mode: check mode button, Monday button (incl. bottom edge), All-days chip, and custom clock
    await page.locator('#timer-form .tm-mode button[data-mode="custom"]').click();
    await page.locator("#timer-form .tm-days-wrap").waitFor({ state: "visible" });
    const customCheck = await page.evaluate(() => {
      const itemH = Math.round(document.querySelector("#timer-form .tm-clock-item").getBoundingClientRect().height);
      const addH = Math.round(document.querySelector("#timer-form .tm-add-clock").getBoundingClientRect().height);
      return { itemH, addH };
    });
    assert.equal(customCheck.itemH, 32, `timers@${width}/${lang}: custom clock item visible height is 32px`);
    assert.equal(customCheck.addH, 32, `timers@${width}/${lang}: add-clock button visible height is 32px`);

    for (const sel of [
      '#timer-form .tm-mode button[data-mode="custom"]',
      '#timer-form .tm-days[data-days="custom"] button:first-child',
      "#timer-form .tm-days-wrap [data-all-days]",
      "#timer-form [data-custom-clock]",
    ]) {
      const h = await measureHitSpan(page, sel);
      assert.ok(h && h.hitSpan >= 43, `timers custom@${width}/${lang} ${sel}: elementFromPoint >= 43px (${JSON.stringify(h)})`);
      assert.equal(h.bottomEdgeHitsSelf, true, `timers custom@${width}/${lang} ${sel}: bottom edge must hit self (${JSON.stringify(h)})`);
    }

    // Uncheck the only selected day in custom mode -> inline error hint must stay inside form
    await page.locator('#timer-form .tm-days[data-days="custom"] button.on').first().click();
    const errCheck = await page.evaluate(() => {
      const form = document.querySelector("#timer-form").getBoundingClientRect();
      const sum = document.querySelector("#timer-form .tm-sum");
      const r = sum.getBoundingClientRect();
      return { text: sum.textContent.trim(), inView: r.width > 10 && r.left >= form.left - 1 && r.right <= form.right + 1 && r.right <= window.innerWidth };
    });
    assert.ok(errCheck.text.length > 0 && errCheck.inView, `timers custom@${width}/${lang}: inline day-required error stays inside form (${JSON.stringify(errCheck)})`);
  }

  // 2. Desktop 1440px Timers: channel & target pickers show full "Duomu" without truncation
  for (const lang of ["zh", "en"]) {
    const pDesk = await open(t, { width: 1440, mobile: false, lang }, "#/auto/timers");
    await pDesk.locator("#timer-form .tm-target .pick").first().waitFor({ state: "visible" });
    const targets = await pDesk.evaluate(() => [...document.querySelectorAll("#timer-form .tm-target .pick .pt")].map((pt) => ({
      text: pt.textContent.trim(),
      clipped: pt.scrollWidth > pt.clientWidth + 1,
    })));
    assert.ok(targets.length >= 1);
    for (const item of targets) {
      assert.equal(item.text, "Duomu", `desktop timers/${lang}: full Duomu label`);
      assert.equal(item.clipped, false, `desktop timers/${lang}: picker not truncated (${JSON.stringify(item)})`);
    }
  }

  // 3. Projects & Topics: .scopes-pref-row keeps >=12px left/right padding on 390px and 1440px
  for (const width of [390, 1440]) {
    const pScope = await open(t, { width, mobile: width <= 760, lang: "zh" }, "#/settings/scopes");
    await pScope.locator("#scopes-settings-body .scopes-pref-row").first().waitFor({ state: "visible" });
    const pad = await pScope.evaluate(() => {
      const cs = getComputedStyle(document.querySelector("#scopes-settings-body .scopes-pref-row"));
      return { left: parseFloat(cs.paddingLeft), right: parseFloat(cs.paddingRight) };
    });
    assert.ok(pad.left >= 12 && pad.right >= 12, `scopes@${width}: gray box keeps >=12px horizontal padding (${JSON.stringify(pad)})`);
  }

  // 4. Duomu Settings: reply_chars & stall_minutes elementFromPoint >= 43px, Notify .check has bottom padding, Switch Agent modal untouched
  {
    const pDuomu = await open(t, { width: 390, mobile: true, lang: "zh" }, "#/settings/duomu");
    await pDuomu.locator('#settings-form input[name="reply_chars"]').waitFor({ state: "visible" });
    for (const sel of ['#settings-form input[name="reply_chars"]', '#settings-form input[name="stall_minutes"]']) {
      const h = await measureHitSpan(pDuomu, sel);
      assert.ok(h && h.visH >= 30 && h.visH <= 34, `duomu ${sel}: visible 32px (${JSON.stringify(h)})`);
      assert.ok(h && h.hitSpan >= 43, `duomu ${sel}: elementFromPoint >= 43px (${JSON.stringify(h)})`);
    }
    const notifyPad = await pDuomu.evaluate(() => {
      const el = document.querySelector('#settings-form .set-row-divided > label.check');
      return el ? parseFloat(getComputedStyle(el).paddingBottom) : 0;
    });
    assert.ok(notifyPad >= 8, `duomu notify check keeps breathing room above divider (got ${notifyPad}px)`);

    // Out-of-scope guard: Switch Agent modal keeps original non-.set-row-field layout
    await pDuomu.evaluate(() => {
      const html = globalThis.__duomuShared?.agentKindHTML?.("router", "claude", "Agent") || "";
      return html;
    });
    await pDuomu.goto(demo + "?clean#/collie", { waitUntil: "networkidle" });
    const menuBtn = pDuomu.locator("#v-duomu .d-head [data-menu]").first();
    if (await menuBtn.count()) {
      await menuBtn.click();
      const swBtn = pDuomu.locator('#v-duomu [data-act="switch-router"], [data-act="router-picker"]').first();
      if (await swBtn.count()) {
        await swBtn.click();
        await pDuomu.locator("#router-picker[open]").waitFor({ state: "visible" });
        const modalSrowCount = await pDuomu.locator("#router-picker-fields .set-row-field").count();
        assert.equal(modalSrowCount, 0, "Switch Agent modal must remain untouched (0 .set-row-field)");
      }
    }
  }

  // 5. HA Lease lock: long machine name truncates on the RIGHT (keeps epoch prefix visible)
  {
    const pHa = await open(t, { width: 360, mobile: true, lang: "zh" }, "#/devices/connect");
    await pHa.locator("#ha-lease-row .ha-kv").waitFor({ state: "visible" });
    const lease = await pHa.evaluate(() => {
      const row = document.querySelector("#ha-lease-row");
      const kv = row.querySelector(".ha-kv");
      kv.textContent = "epoch #14 · prod-backup-macbook-pro-16-m4-max-studio-01 持有";
      const rr = row.getBoundingClientRect();
      const kr = kv.getBoundingClientRect();
      const cs = getComputedStyle(kv);
      return { leftOk: kr.left >= rr.left, rightOk: kr.right <= rr.right, ellipsis: cs.textOverflow, overflow: cs.overflow };
    });
    assert.equal(lease.leftOk && lease.rightOk, true, `lease lock stays inside row bounds (${JSON.stringify(lease)})`);
    assert.equal(lease.ellipsis, "ellipsis", "lease lock truncates on right with ellipsis");
  }

  // 6. Inbox Conversation AI settings on 360px/390px (ZH & EN): 32px controls, 44px hits, 0 overflow, baseline non-red danger label
  for (const [width, lang] of [[360, "en"], [390, "zh"]]) {
    const pInb = await open(t, { width, mobile: true, lang }, "#/auto/inbox");
    await pInb.locator(".inbox-row").first().waitFor({ state: "visible" });
    const grp = pInb.locator(".inbox-row").filter({ hasText: "产品周会" }).first();
    if (await grp.count()) await grp.click();
    else await pInb.locator(".inbox-row").first().click();
    await pInb.locator("[data-conv-cfg]").waitFor({ state: "visible" });
    await pInb.locator("[data-conv-cfg]").click();
    await pInb.locator(".conv-settings").waitFor({ state: "visible" });
    const anyoneBtn = pInb.locator('.conv-settings .seg[data-conv-seg="anyone"] button').nth(1);
    if (await anyoneBtn.count()) await anyoneBtn.click();
    await pInb.waitForTimeout(100);
    const audit = await auditControls(pInb, ".conv-settings", true);
    assert.equal(audit.overflowX, 0, `inbox-conv@${width}/${lang}: zero overflow`);
    assert.deepEqual(audit.overlaps, [], `inbox-conv@${width}/${lang}: zero hit overlap`);
    const dangerColor = await pInb.evaluate(() => {
      const lbl = document.querySelector(".conv-settings .conv-danger-label");
      const title = document.querySelector(".conv-settings .set-row-title");
      if (!lbl || !title) return null;
      return { lbl: getComputedStyle(lbl).color, fg: getComputedStyle(title).color };
    });
    if (dangerColor) {
      assert.equal(dangerColor.lbl, dangerColor.fg, `inbox-conv@${width}/${lang}: allowDanger label keeps baseline fg color`);
    }
  }
});

test("Desktop keeps original multi-column settings layout while mobile uses single-column rows, plus EN weekday fit & wrapped custom clocks >=44px hit", async (t) => {
  // 1. Desktop 1440px Duomu Settings: Agent / Alias / Model / Effort sit side-by-side in 4 columns
  const pDesk = await open(t, { width: 1440, height: 900, mobile: false, lang: "zh" }, "#/settings/duomu");
  await pDesk.locator("#settings-form .router-settings .set-grid.four .set-row-field").first().waitFor({ state: "visible" });
  const deskCols = await pDesk.evaluate(() => [...document.querySelectorAll("#settings-form .router-settings .set-grid.four > .set-row-field")].map((el) => {
    const r = el.getBoundingClientRect();
    return { x: Math.round(r.left), y: Math.round(r.top), w: Math.round(r.width) };
  }));
  assert.equal(deskCols.length, 4, "desktop router card renders 4 fields in top multi-column grid");
  assert.ok(deskCols.every((c) => Math.abs(c.y - deskCols[0].y) <= 2), `desktop 4 fields share one row: ${JSON.stringify(deskCols)}`);
  assert.ok(deskCols[0].x < deskCols[1].x && deskCols[1].x < deskCols[2].x && deskCols[2].x < deskCols[3].x,
    `desktop 4 fields flow left-to-right in 4 columns: ${JSON.stringify(deskCols)}`);

  // 2. Phone 390px Duomu Settings: same 4 fields stack 1-item-per-row
  const pMob = await open(t, { width: 390, height: 844, mobile: true, lang: "zh" }, "#/settings/duomu");
  await pMob.locator("#settings-form .router-settings .set-grid.four .set-row-field").first().waitFor({ state: "visible" });
  const mobRows = await pMob.evaluate(() => [...document.querySelectorAll("#settings-form .router-settings .set-grid.four > .set-row-field")].map((el) => {
    const r = el.getBoundingClientRect();
    return { x: Math.round(r.left), y: Math.round(r.top), h: Math.round(r.height) };
  }));
  assert.equal(mobRows.length, 4);
  assert.ok(mobRows[0].y < mobRows[1].y && mobRows[1].y < mobRows[2].y && mobRows[2].y < mobRows[3].y,
    `phone 4 fields stack vertically 1-per-row: ${JSON.stringify(mobRows)}`);

  // 3. Phone EN Timers: Mon/Wed weekday buttons never clip text, and wrapped custom clocks keep >=44px elementFromPoint hit
  const pEnTm = await open(t, { width: 360, height: 844, mobile: true, lang: "en" }, "#/auto/timers");
  await pEnTm.locator('#timer-form .tm-mode button[data-mode="custom"]').click();
  await pEnTm.locator("#timer-form .tm-days-wrap").waitFor({ state: "visible" });
  const dayClip = await pEnTm.evaluate(() => [...document.querySelectorAll('#timer-form .tm-days[data-days="custom"] button')].map((b) => {
    const range = document.createRange();
    range.selectNodeContents(b);
    const tr = range.getBoundingClientRect();
    const br = b.getBoundingClientRect();
    return {
      text: b.textContent.trim(),
      textW: Math.round(tr.width * 10) / 10,
      btnW: Math.round(br.width * 10) / 10,
      fits: tr.left >= br.left + 1 && tr.right <= br.right - 1,
      h: Math.round(br.height),
    };
  }));
  for (const d of dayClip) {
    assert.equal(d.fits, true, `EN phone weekday '${d.text}' text must fit inside button (${d.textW}/${d.btnW})`);
    assert.equal(d.h, 32, `EN phone weekday '${d.text}' keeps 32px height`);
  }
  await pEnTm.locator("#timer-form [data-add-clock]").click();
  await pEnTm.locator("#timer-form [data-add-clock]").click();
  await pEnTm.locator("#timer-form [data-add-clock]").click();
  const wrappedHits = await pEnTm.evaluate(() => {
    const els = [...document.querySelectorAll("#timer-form [data-custom-clock], #timer-form [data-add-clock]")];
    const initialTops = els.map((el) => Math.round(el.getBoundingClientRect().top));
    return els.map((el, i) => {
      el.scrollIntoView({ block: "center" });
      const r = el.getBoundingClientRect();
      const cx = r.left + r.width / 2;
      const cy = Math.round(r.top + r.height / 2);
      const owner = el.closest("label");
      const owns = (n) => !!n && (n === el || el.contains(n) || (owner && (n === owner || (owner.contains(n) && !n.closest("button")))));
      let top = cy, bot = cy;
      for (let y = cy; y >= cy - 28; y--) { if (owns(document.elementFromPoint(cx, y))) top = y; else break; }
      for (let y = cy; y <= cy + 28; y++) { if (owns(document.elementFromPoint(cx, y))) bot = y; else break; }
      return { tag: el.tagName, top: initialTops[i], hitSpan: bot - top + 1 };
    });
  });
  assert.ok(wrappedHits.some((w) => w.top > wrappedHits[0].top + 20), `custom clocks wrapped onto 2nd row: ${JSON.stringify(wrappedHits)}`);
  for (const w of wrappedHits) {
    assert.ok(w.hitSpan >= 43, `wrapped custom clock/add button must keep >=44px hit: ${JSON.stringify(w)}`);
  }
});
