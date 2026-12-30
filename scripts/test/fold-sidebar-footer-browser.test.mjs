// Browser regressions for foldable unfolded single-row pill sidebar footer:
// single row, 4-icon order (wb/machines/prefs/more), changelog as first More item,
// 3 targeted fixes (sticky hover gray bg, 673px upgrade icon disappearance, partial-offline dot),
// narrow-to-wide widths, ZH/EN, light/dark, large text, all states, keyboard/a11y,
// and 0-change guard on desktop & ordinary phone (portrait/landscape).
import assert from "node:assert/strict";
import { test } from "node:test";
import { assertPillForm, measureWideBudget, openDemo, readFooterLayout } from "./fold-sidebar-footer-harness.mjs";

test("foldable unfolded (673px, 222-360px, zh/en, light/dark, large text): single-row pill, 4 icons, 44px non-overlapping hit, a11y", async (t) => {
  const cases = [
    { width: 673, height: 730, compactSideW: 222, lang: "zh", theme: "light", textScale: "" },
    { width: 673, height: 730, compactSideW: 268, lang: "zh", theme: "light", textScale: "" },
    { width: 673, height: 730, compactSideW: 293, lang: "zh", theme: "light", textScale: "" },
    { width: 820, height: 900, compactSideW: 360, lang: "zh", theme: "light", textScale: "" },
    { width: 673, height: 730, compactSideW: 222, lang: "en", theme: "light", textScale: "" },
    { width: 673, height: 730, compactSideW: 293, lang: "en", theme: "dark", textScale: "" },
    { width: 673, height: 730, compactSideW: 222, lang: "zh", theme: "dark", textScale: "large" },
    { width: 673, height: 730, compactSideW: 222, lang: "en", theme: "dark", textScale: "large" },
  ];

  for (const cfg of cases) {
    const tag = `${cfg.width}-sw${cfg.compactSideW}-${cfg.lang}-${cfg.theme}-${cfg.textScale || "std"}`;
    const page = await openDemo(t, { ...cfg, mobile: true, offlineCount: 0 });
    if (cfg.compactSideW >= 292) {
      await page.locator("#nav-changelog").waitFor({ state: "visible" });
    }
    const m = await readFooterLayout(page);

    assert.equal(m.footOverflowX, false, `${tag}: no footer X overflow`);
    assert.equal(m.footOverflowY, false, `${tag}: no footer Y overflow`);
    assert.equal(m.docOverflowX, false, `${tag}: no page X overflow`);
    assert.ok(m.footH >= 46 && m.footH <= 52, `${tag}: single-row footer height ~49px (got ${m.footH}px)`);
    const expectedIcons = cfg.compactSideW >= 292
      ? ["nav-wb", "nav-changelog", "nav-machines", "nav-prefs", "foot-more"]
      : ["nav-wb", "nav-machines", "nav-prefs", "foot-more"];
    assert.deepEqual(
      m.icons.map((b) => b.id),
      expectedIcons,
      `${tag}: expected ${expectedIcons.length} icons in order`,
    );
    assert.equal(m.updVisible, false, `${tag}: separate #update-note hidden on foldable`);
    assert.equal(m.pill.ownHit, true, `${tag}: pill center hits itself`);
    assert.equal(m.iconsOwnHit, true, `${tag}: all 4 icon centers hit themselves`);
    assert.equal(m.pill.textClipped, false, `${tag}: pill text not clipped ("${m.pill.text}")`);
    assert.equal(m.pill.pillClipped, false, `${tag}: pill box not clipped`);
    assert.ok(m.pill.hitH >= 43.5 && m.pill.hitW >= 43.5, `${tag}: pill touch hit >=44x44 (got ${m.pill.hitW.toFixed(1)}x${m.pill.hitH.toFixed(1)})`);
    assert.ok(m.pill.hitRight <= m.icons[0].hitLeft + 0.5, `${tag}: pill hit does not overlap first icon`);

    for (let i = 0; i < m.icons.length; i++) {
      const b = m.icons[i];
      assert.ok(Math.abs(b.cy - m.pill.cy) <= 2, `${tag}: ${b.id} shares single row with pill`);
      assert.ok(b.width >= 31.5 && b.width <= 34.5 && b.height >= 31.5 && b.height <= 34.5, `${tag}: ${b.id} visible 32-34px`);
      assert.ok(b.hitH >= 43.5, `${tag}: ${b.id} hit height >=44px (got ${b.hitH.toFixed(1)})`);
      if (i > 0) {
        assert.ok(m.icons[i - 1].hitRight <= b.hitLeft + 0.5, `${tag}: adjacent icon hit areas must not overlap`);
      }
    }

    // Pill narrow vs wide copy
    if (cfg.compactSideW < 268) {
      assert.match(m.pill.text, /^\d+\/\d+$/, `${tag}: narrow pill shows compact ratio (got "${m.pill.text}")`);
    } else if (cfg.compactSideW >= 293) {
      const budget = await measureWideBudget(page);
      assert.match(budget.wideText, cfg.lang === "en" ? /^\d+\/\d+ online$/ : /^\d+\/\d+ 在线$/, `${tag}: full text names the state`);
      assertPillForm(m, budget, tag);
    }
    // Accessible name reads full online status
    assert.match(
      m.pill.ariaLabel,
      cfg.lang === "en" ? /\d+\/\d+\s+online/i : /\d+\/\d+\s*台电脑在线/,
      `${tag}: screen reader aria-label reads full online status (got "${m.pill.ariaLabel}")`,
    );
  }
});

test("foldable unfolded: the pill shows its full text above the measured switch width and only the ratio below it", async (t) => {
  const CLEARANCE = 8;
  for (const lang of ["zh", "en"]) {
    const page = await openDemo(t, { width: 760, height: 760, mobile: true, compactSideW: 360, lang });
    await page.waitForFunction(() => document.querySelector("#nav-devices")?.dataset.pillMode === "normal");
    const { footW } = await readFooterLayout(page);
    const start = await measureWideBudget(page);
    const switchW = 360 - (start.availW - start.wideNeededW);
    const sides = [
      { sideW: Math.floor(switchW - CLEARANCE), wide: false },
      { sideW: Math.ceil(switchW + CLEARANCE), wide: true },
    ];
    assert.ok(sides[0].sideW > 222 && sides[1].sideW < 360, `${lang}: both sides of ${switchW.toFixed(1)}px are reachable`);
    // Arrive at each width from the other form, so neither result is left over from before.
    for (const { sideW, wide } of [...sides, ...sides]) {
      await page.evaluate((w) => document.querySelector(".app").style.setProperty("--compact-side-w", `${w}px`), sideW);
      await page.waitForFunction((w) => Math.abs(document.querySelector(".side-foot").getBoundingClientRect().width - w) < 0.6, footW - 360 + sideW);
      await page.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done))));
      const tag = `${lang}@${sideW} (switch ${switchW.toFixed(1)})`;
      const budget = await measureWideBudget(page);
      const m = await readFooterLayout(page);
      assert.equal(budget.isWide, wide, `${tag}: ${wide ? "full text" : "ratio only"}`);
      assertPillForm(m, budget, tag);
      assert.equal(m.footOverflowX, false, `${tag}: no footer X overflow`);
      assert.equal(m.pill.textClipped, false, `${tag}: pill text not clipped`);
    }
  }
});

test("foldable unfolded: 3 targeted fixes (sticky hover gray bg, partial-offline amber dot, upgrade icons) + More changelog + workbench-off + keyboard focus", async (t) => {
  // 1) Sticky :hover gray bg fix + Changelog as first item in More menu + keyboard focus
  {
    const page = await openDemo(t, { width: 673, height: 730, mobile: true, compactSideW: 222, lang: "zh" });
    await page.locator("#foot-more").tap();
    await page.locator("#foot-menu:not([hidden])").waitFor({ state: "visible" });
    const openState = await page.evaluate(() => {
      const more = document.querySelector("#foot-more");
      const menu = document.querySelector("#foot-menu");
      const visibleItems = [...menu.querySelectorAll('[role="menuitem"]')].filter(
        (el) => getComputedStyle(el).display !== "none" && el.getBoundingClientRect().height > 0,
      );
      return {
        ariaExp: more.getAttribute("aria-expanded"),
        bgOpen: getComputedStyle(more).backgroundColor,
        firstItemId: visibleItems[0]?.id || "",
        foldedIds: visibleItems.filter((el) => el.closest(".foot-menu-folded")).map((el) => el.id),
      };
    });
    assert.equal(openState.ariaExp, "true");
    assert.equal(openState.firstItemId, "menu-fold-changelog", "changelog must be first item in More menu on foldable");
    assert.deepEqual(openState.foldedIds, ["menu-fold-changelog"], "only changelog is folded in More menu");

    // Tap #foot-more again to close -> must NOT leave gray --bg-3 sticky hover background!
    await page.locator("#foot-more").tap();
    await page.locator("#foot-menu").waitFor({ state: "hidden" });
    const closedBg = await page.evaluate(() => getComputedStyle(document.querySelector("#foot-more")).backgroundColor);
    assert.equal(closedBg, "rgba(0, 0, 0, 0)", `closing More must not leave sticky gray hover bg (got ${closedBg})`);

    // Navigate to changelog via More menu
    await page.locator("#foot-more").tap();
    await page.locator("#menu-fold-changelog").tap();
    await page.waitForFunction(() => location.hash === "#/changelog");

    // Keyboard focus on pill
    await page.evaluate(() => { location.hash = "#/duomu"; });
    await page.locator("#nav-devices").focus();
    const activeId = await page.evaluate(() => document.activeElement?.id || "");
    assert.equal(activeId, "nav-devices", "status pill must be keyboard focusable");
  }

  // 2) Partial offline (6/8) -> amber dot (NOT green!) and amber pill tint
  {
    const page = await openDemo(t, { width: 673, height: 730, mobile: true, compactSideW: 222, lang: "zh", offlineCount: 2 });
    const m = await readFooterLayout(page);
    assert.equal(m.connBg, m.colorAttn, `partial offline dot must be amber --attn (${m.colorAttn}), not green (${m.colorOk}); got ${m.connBg}`);
    assert.equal(m.pill.tone, "attn", "partial offline pill uses attn tone");
    assert.equal(m.pill.textClipped, false);
    assert.equal(m.footOverflowX, false);
  }

  // 3) Update available + Upgrading + Failed at 673px / 222px: icons NEVER disappear, pill reflects each state cleanly
  {
    const page = await openDemo(t, {
      width: 673, height: 730, mobile: true, compactSideW: 222, lang: "zh",
      query: "ha=update&clean",
      initScript: () => { window.__duomuDemoUpdateDelayMs = 60000; },
    });
    await page.waitForFunction(() => !document.querySelector("#update-note")?.hidden);
    const updReady = await readFooterLayout(page);
    assert.equal(updReady.pill.mode, "update", "update-ready mode on pill");
    assert.equal(updReady.pill.tone, "attn", "update-ready pill uses attn tone");
    assert.notEqual(updReady.upDisplay, "none", "update-ready pill shows inline up-arrow icon");
    assert.equal(updReady.updVisible, false, "separate #update-note hidden on foldable");
    assert.deepEqual(updReady.icons.map((b) => b.id), ["nav-wb", "nav-machines", "nav-prefs", "foot-more"]);
    assert.equal(updReady.footOverflowX, false);

    // Tap pill -> opens #ha-pop -> click Update All -> close popover -> check upgrading state at 673px / 222px
    await page.locator("#nav-devices").tap();
    await page.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });
    await page.locator('#ha-pop [data-ha-act="update-all"]').click();
    await page.locator("#ha-pop-foot.is-progress").waitFor({ state: "visible" });
    await page.keyboard.press("Escape");

    const upgrading = await readFooterLayout(page);
    assert.equal(upgrading.pill.mode, "updating", "upgrading mode on pill");
    assert.equal(upgrading.pill.tone, "info", "upgrading pill uses info tone");
    assert.notEqual(upgrading.spinDisplay, "none", "upgrading pill shows spinner");
    assert.equal(upgrading.connDisplay, "none", "upgrading pill hides static dot in favor of spinner");
    assert.deepEqual(
      upgrading.icons.map((b) => b.id),
      ["nav-wb", "nav-machines", "nav-prefs", "foot-more"],
      "Fix #2: upgrading at 673px must NOT hide footer icons",
    );
    assert.equal(upgrading.footOverflowX, false);
    assert.equal(upgrading.pill.textClipped, false);
  }

  // 4) Update failed state at 673px / 222px
  {
    const page = await openDemo(t, {
      width: 673, height: 730, mobile: true, compactSideW: 222, lang: "zh",
      query: "ha=update&clean",
      initScript: () => { window.__duomuDemoUpdateFail = new Set([""]); },
    });
    await page.waitForFunction(() => !document.querySelector("#update-note")?.hidden);
    await page.locator("#nav-devices").tap();
    await page.locator('#ha-pop [data-ha-act="update-all"]').click();
    await page.locator('#ha-pop [data-ha-act="retry-failed"]').waitFor({ state: "visible", timeout: 8000 });
    await page.keyboard.press("Escape");
    const failed = await readFooterLayout(page);
    assert.equal(failed.pill.mode, "failed");
    assert.equal(failed.pill.tone, "bad");
    assert.deepEqual(failed.icons.map((b) => b.id), ["nav-wb", "nav-machines", "nav-prefs", "foot-more"]);
    assert.equal(failed.footOverflowX, false);
    assert.equal(failed.pill.textClipped, false);
  }

  // 5) Workbench disabled (#nav-wb hidden) -> 3 icons cleanly aligned
  {
    const page = await openDemo(t, { width: 673, height: 730, mobile: true, compactSideW: 222, lang: "zh" });
    await page.evaluate(() => { document.querySelector("#nav-wb").hidden = true; });
    const m = await readFooterLayout(page);
    assert.deepEqual(m.icons.map((b) => b.id), ["nav-machines", "nav-prefs", "foot-more"]);
    assert.equal(m.footOverflowX, false);
    assert.equal(m.pill.textClipped, false);
  }
});

test("desktop (1440x900) and ordinary phone (390x844 portrait, 844x390 landscape) stay untouched", async (t) => {
  // Desktop 1440x900 mouse: all 5 icons visible, no pill style, partial-offline dot untouched, More menu has no folded changelog
  {
    const page = await openDemo(t, { width: 1440, height: 900, mobile: false, compactSideW: 0, lang: "zh", offlineCount: 2 });
    const m = await readFooterLayout(page);
    assert.deepEqual(
      m.icons.map((b) => b.id),
      ["nav-wb", "nav-changelog", "nav-machines", "nav-prefs", "foot-more"],
      "desktop keeps all 5 icons including changelog",
    );
    assert.notEqual(m.pill.radius, "999px", "desktop status must not turn into foldable pill");
    assert.equal(m.connBg, m.colorOk, "desktop partial-offline dot stays unchanged");
    assert.equal(m.spinDisplay, "none");
    assert.equal(m.upDisplay, "none");
    assert.equal(m.pill.ariaLabel, "", "P2-2: desktop #nav-devices must NOT get foldable aria-label");

    await page.locator("#foot-more").click();
    await page.locator("#foot-menu:not([hidden])").waitFor({ state: "visible" });
    const foldedVisible = await page.evaluate(() =>
      [...document.querySelectorAll("#foot-menu .foot-menu-folded [role='menuitem']")].filter(
        (el) => getComputedStyle(el).display !== "none" && el.getBoundingClientRect().height > 0,
      ).length,
    );
    assert.equal(foldedVisible, 0, "desktop idle More menu must not show folded changelog");
  }

  // Ordinary phone portrait (390x844 #/) and landscape (844x390 #/): untouched (including no aria-label override)
  for (const vp of [
    { width: 390, height: 844, name: "phone-portrait" },
    { width: 844, height: 390, name: "phone-landscape" },
  ]) {
    const page = await openDemo(t, { width: vp.width, height: vp.height, mobile: true, compactSideW: 0, hash: "#/", lang: "zh" });
    const m = await readFooterLayout(page);
    assert.deepEqual(
      m.icons.map((b) => b.id),
      ["nav-wb", "nav-changelog", "nav-machines", "nav-prefs", "foot-more"],
      `${vp.name}: keeps all 5 icons`,
    );
    assert.notEqual(m.pill.radius, "999px", `${vp.name}: must not use foldable pill style`);
    assert.equal(m.pill.ariaLabel, "", `${vp.name}: P2-2 #nav-devices must NOT get foldable aria-label`);
    await page.locator("#foot-more").tap();
    await page.locator("#foot-menu:not([hidden])").waitFor({ state: "visible" });
    const foldedVisible = await page.evaluate(() =>
      [...document.querySelectorAll("#foot-menu .foot-menu-folded [role='menuitem']")].filter(
        (el) => getComputedStyle(el).display !== "none" && el.getBoundingClientRect().height > 0,
      ).length,
    );
    assert.equal(foldedVisible, 0, `${vp.name}: idle More menu must not show folded changelog`);
  }

  // Breakpoint crossing: foldable 673 -> phone 390 removes aria-label, back to 673 restores it
  {
    const page = await openDemo(t, { width: 673, height: 730, mobile: true, compactSideW: 222, hash: "#/", lang: "zh" });
    const onFold = await page.evaluate(() => document.querySelector("#nav-devices").getAttribute("aria-label") || "");
    assert.ok(onFold.includes("8/8"), `foldable sets descriptive aria-label (got "${onFold}")`);
    await page.setViewportSize({ width: 390, height: 844 });
    await page.waitForTimeout(100);
    const onPhone = await page.evaluate(() => document.querySelector("#nav-devices").getAttribute("aria-label"));
    assert.equal(onPhone, null, "crossing from foldable to 390 phone must remove foldable aria-label");
    await page.setViewportSize({ width: 673, height: 730 });
    await page.waitForTimeout(100);
    const backFold = await page.evaluate(() => document.querySelector("#nav-devices").getAttribute("aria-label") || "");
    assert.ok(backFold.includes("8/8"), `crossing back to foldable restores aria-label (got "${backFold}")`);
  }
});

test("R1 fixes (P1-1, P1-2, P2-1): 222px 2/3-digit counts never clip, lagging+upgrade/fail priority, 0/8 offline, outage & switching", async (t) => {
  const assertNoClipWith4Icons = (m, label) => {
    assert.equal(m.footOverflowX, false, `${label}: footer must not overflow X`);
    assert.equal(m.pill.textClipped, false, `${label}: pill text "${m.pill.text}" must not clip`);
    assert.deepEqual(
      m.icons.map((b) => b.id),
      ["nav-wb", "nav-machines", "nav-prefs", "foot-more"],
      `${label}: keeps all 4 icons intact`,
    );
    for (const b of m.icons) {
      assert.ok(b.width >= 31.5 && b.width <= 34.5 && b.height >= 31.5 && b.height <= 34.5, `${label} ${b.id}: stays 32px (${b.width}x${b.height})`);
      assert.ok(b.hitH >= 43.5, `${label} ${b.id}: vertical hit >=44px (got ${b.hitH})`);
    }
    assert.ok(m.pill.right <= m.icons[0].left + 0.5, `${label}: pill never overlaps #nav-wb (${m.pill.right} > ${m.icons[0].left})`);
    assert.ok(m.pill.hitH >= 43.5 && m.pill.hitW >= 43.5, `${label}: pill hit >=44x44 (${m.pill.hitW}x${m.pill.hitH})`);
  };

  // P1-1: 222px counts: 8/8, 12/12 (normal + update), 10/12 upgrading, 100/100 (normal + update + upgrading)
  for (const sc of [
    { label: "222-8of8-normal", total: 8, query: "clean", expectText: "8/8" },
    { label: "222-8of8-update", total: 8, query: "ha=update&clean", expectText: "8/8", expectMode: "update" },
    { label: "222-12of12-normal", total: 12, query: "clean", expectText: "12/12" },
    { label: "222-12of12-update", total: 12, query: "ha=update&clean", expectText: "12/12", expectMode: "update" },
    { label: "222-100of100-normal", total: 100, query: "clean", expectText: "100/100" },
    { label: "222-100of100-update", total: 100, query: "ha=update&clean", expectText: "100/100", expectMode: "update" },
  ]) {
    const page = await openDemo(t, { width: 673, height: 730, mobile: true, compactSideW: 222, lang: "zh", total: sc.total, query: sc.query });
    if (sc.expectMode === "update") await page.waitForFunction(() => !document.querySelector("#update-note")?.hidden);
    const m = await readFooterLayout(page);
    assert.equal(m.pill.text, sc.expectText, `${sc.label}: pill text exact`);
    if (sc.expectMode) assert.equal(m.pill.mode, sc.expectMode, `${sc.label}: mode`);
    assertNoClipWith4Icons(m, sc.label);
  }

  // P1-1: 222px 10/12 upgrading & 100/101 (3-digit) upgrading
  for (const sc of [
    { label: "222-10of12-updating", total: 12, done: 10 },
    { label: "222-100of101-updating", total: 101, done: 100 },
  ]) {
    const page = await openDemo(t, {
      width: 673, height: 730, mobile: true, compactSideW: 222, lang: "zh", total: sc.total,
      query: "ha=update&clean",
      upgradeProgress: { done: sc.done },
    });
    await page.waitForFunction(() => document.querySelector("#nav-devices")?.dataset.pillMode === "updating");
    const m = await readFooterLayout(page);
    assert.equal(m.pill.mode, "updating", `${sc.label}: mode`);
    assert.equal(m.pill.tone, "info", `${sc.label}: tone`);
    assert.equal(m.pill.text, `${sc.done}/${sc.total}`, `${sc.label}: exact ratio`);
    assertNoClipWith4Icons(m, sc.label);
  }

  // P2-1: Lagging only (12/12 online) -> 222px shows amber dot + "滞后" / "Lag", aria-label has consistent 12/12 + lagging
  for (const lang of ["zh", "en"]) {
    const page = await openDemo(t, { width: 673, height: 730, mobile: true, compactSideW: 222, lang, total: 12, query: "ha=lagging&clean" });
    await page.waitForFunction(() => document.querySelector("#nav-devices")?.dataset.pillTone === "attn");
    const m = await readFooterLayout(page);
    assert.equal(m.pill.tone, "attn", `lagging-${lang}: amber pill`);
    assert.equal(m.connBg, m.colorAttn, `lagging-${lang}: amber dot`);
    assert.equal(m.pill.text, lang === "zh" ? "滞后" : "Lag", `lagging-${lang}: concise narrow cue instead of bare 12/12`);
    assert.ok(m.pill.ariaLabel.includes("12/12"), `lagging-${lang}: aria-label uses consistent 12/12 fleet count (got "${m.pill.ariaLabel}")`);
    assert.ok(lang === "zh" ? /滞后/.test(m.pill.ariaLabel) : /lag/i.test(m.pill.ariaLabel), `lagging-${lang}: aria-label mentions lagging`);
    assertNoClipWith4Icons(m, `lagging-${lang}`);
  }

  // P1-2: Lagging + Upgrading -> pill prioritizes blue updating, aria-label & #ha-pop keep BOTH lagging and updating
  {
    const page = await openDemo(t, {
      width: 673, height: 730, mobile: true, compactSideW: 222, lang: "zh", total: 8,
      query: "ha=update&clean", forceLagging: true,
      initScript: () => { window.__duomuDemoUpdateDelayMs = 4000; },
    });
    await page.waitForFunction(() => !document.querySelector("#update-note")?.hidden);
    await page.locator("#nav-devices").tap();
    await page.locator('#ha-pop [data-ha-act="update-all"]').click();
    await page.waitForFunction(() => document.querySelector("#nav-devices")?.dataset.pillMode === "updating");
    const popText = await page.locator("#ha-pop").textContent();
    assert.ok(/滞后/.test(popText) && /升级/.test(popText), `lag+updating popover keeps both states (got "${popText.slice(0, 120)}")`);
    await page.keyboard.press("Escape");
    const m = await readFooterLayout(page);
    assert.equal(m.pill.mode, "updating", "P1-2: lagging+updating prioritizes updating pill");
    assert.equal(m.pill.tone, "info");
    assert.ok(/升级/.test(m.pill.ariaLabel) && /滞后/.test(m.pill.ariaLabel), `P1-2: aria-label includes both updating and lagging (got "${m.pill.ariaLabel}")`);
    assertNoClipWith4Icons(m, "lag-updating");
  }

  // P1-2: Lagging + Failed -> pill prioritizes red failed, aria-label & #ha-pop keep BOTH lagging and failed
  {
    const page = await openDemo(t, {
      width: 673, height: 730, mobile: true, compactSideW: 222, lang: "zh", total: 8,
      query: "ha=update&clean", forceLagging: true,
      initScript: () => { window.__duomuDemoUpdateFail = new Set([""]); },
    });
    await page.waitForFunction(() => !document.querySelector("#update-note")?.hidden);
    await page.locator("#nav-devices").tap();
    await page.locator('#ha-pop [data-ha-act="update-all"]').click();
    await page.locator('#ha-pop [data-ha-act="retry-failed"]').waitFor({ state: "visible", timeout: 8000 });
    const popText = await page.locator("#ha-pop").textContent();
    assert.ok(/滞后/.test(popText) && /重试|失败/.test(popText), "lag+failed popover keeps both states");
    await page.keyboard.press("Escape");
    const m = await readFooterLayout(page);
    assert.equal(m.pill.mode, "failed", "P1-2: lagging+failed prioritizes failed pill");
    assert.equal(m.pill.tone, "bad");
    assert.ok(/失败/.test(m.pill.ariaLabel) && /滞后/.test(m.pill.ariaLabel), `P1-2: aria-label includes both failed and lagging (got "${m.pill.ariaLabel}")`);
    assertNoClipWith4Icons(m, "lag-failed");
  }

  // 0/8 all offline at 222px
  {
    const page = await openDemo(t, { width: 673, height: 730, mobile: true, compactSideW: 222, lang: "zh", total: 8, offlineCount: 8, primaryOffline: true });
    await page.waitForFunction(() => document.querySelector("#foot-pill-narrow")?.textContent?.trim() === "0/8");
    const m = await readFooterLayout(page);
    assert.equal(m.pill.mode, "offline");
    assert.equal(m.pill.tone, "attn");
    assert.equal(m.connBg, m.colorAttn);
    assert.equal(m.pill.text, "0/8");
    assert.ok(m.pill.ariaLabel.includes("0/8"), `0/8 aria-label (got "${m.pill.ariaLabel}")`);
    assertNoClipWith4Icons(m, "222-0of8-offline");
  }

  // Primary hub down (?ha=outage) & failover switching (forceSwitching) at 222px
  {
    const page = await openDemo(t, { width: 673, height: 730, mobile: true, compactSideW: 222, lang: "zh", query: "ha=outage&clean" });
    await page.waitForFunction(() => document.querySelector("#nav-devices")?.dataset.pillMode === "ha" && document.querySelector("#nav-devices")?.dataset.pillTone === "bad");
    // Hide the full-screen outage recovery shell overlay so elementFromPoint can verify footer hit boxes underneath
    await page.evaluate(() => { const sh = document.querySelector("#ha-recovery-shell"); if (sh) sh.hidden = true; });
    const m = await readFooterLayout(page);
    assert.equal(m.pill.tone, "bad");
    assert.equal(m.pill.text, "断开");
    assert.ok(/主服失联|断开/.test(m.pill.ariaLabel), `primary down aria-label (got "${m.pill.ariaLabel}")`);
    assertNoClipWith4Icons(m, "222-primary-down");
  }
  {
    const page = await openDemo(t, { width: 673, height: 730, mobile: true, compactSideW: 222, lang: "zh", forceSwitching: true });
    await page.waitForFunction(() => document.querySelector("#nav-devices")?.dataset.pillMode === "switching");
    const m = await readFooterLayout(page);
    assert.equal(m.pill.tone, "info");
    assert.equal(m.pill.text, "切换");
    assert.notEqual(m.spinDisplay, "none");
    assertNoClipWith4Icons(m, "222-switching");
  }
});

test("R2 P1: outage recovery Retry restores footer text, dot, and pill on desktop (1440), phone (390), and foldable (673)", async (t) => {
  for (const vp of [
    { name: "desktop-1440", width: 1440, height: 900, mobile: false, compactSideW: 0, hash: "#/duomu", fold: false },
    { name: "phone-390", width: 390, height: 844, mobile: true, compactSideW: 0, hash: "#/", fold: false },
    { name: "foldable-673", width: 673, height: 730, mobile: true, compactSideW: 222, hash: "#/duomu", fold: true },
  ]) {
    const page = await openDemo(t, {
      width: vp.width,
      height: vp.height,
      mobile: vp.mobile,
      compactSideW: vp.compactSideW,
      hash: vp.hash,
      lang: "zh",
      total: 8,
      query: "ha=outage&clean",
    });
    await page.locator("#ha-recovery-shell:not([hidden])").waitFor({ state: "visible" });
    await page.locator('#ha-recovery-shell [data-ha-act="rec-retry"]').click();
    await page.locator("#ha-recovery-shell").waitFor({ state: "hidden" });
    if (vp.fold) {
      const toggle = page.locator("#v-duomu .sidebar-toggle, .sidebar-toggle").first();
      if ((await page.locator("#app.sidebar-collapsed").count()) && (await toggle.isVisible())) {
        await toggle.tap();
      }
      await page.locator("#nav-devices").waitFor({ state: "visible" });
    }
    const state = await page.evaluate(() => {
      const dev = document.querySelector("#nav-devices");
      const conn = document.querySelector("#conn");
      const full = document.querySelector("#herdr-status");
      const narrow = document.querySelector("#foot-pill-narrow");
      const probe = (v) => {
        const d = document.createElement("span");
        d.style.backgroundColor = `var(${v})`;
        document.body.appendChild(d);
        const bg = getComputedStyle(d).backgroundColor;
        d.remove();
        return bg;
      };
      return {
        isBad: dev.classList.contains("is-bad"),
        connClass: conn.className,
        connBg: getComputedStyle(conn).backgroundColor,
        colorOk: probe("--ok"),
        fullText: full?.textContent?.trim() || "",
        pillText: narrow?.textContent?.trim() || "",
        pillMode: dev.dataset.pillMode || "",
        pillTone: dev.dataset.pillTone || "",
        ariaLabel: dev.getAttribute("aria-label"),
      };
    });
    assert.equal(state.isBad, false, `${vp.name}: #nav-devices must clear is-bad after retry`);
    assert.equal(state.connBg, state.colorOk, `${vp.name}: #conn dot must return to green --ok (class="${state.connClass}")`);
    assert.ok(!/失联|断开/.test(state.fullText), `${vp.name}: #herdr-status must not stay stuck on outage text (got "${state.fullText}")`);
    assert.ok(state.fullText.includes("8/8"), `${vp.name}: #herdr-status restores 8/8 online (got "${state.fullText}")`);
    if (vp.fold) {
      assert.equal(state.pillMode, "normal", `${vp.name}: pill mode returns to normal`);
      assert.equal(state.pillTone, "", `${vp.name}: pill tone clears`);
      assert.equal(state.pillText, "8/8", `${vp.name}: pill text restores 8/8`);
      assert.ok((state.ariaLabel || "").includes("8/8"), `${vp.name}: foldable aria-label restores 8/8`);
    } else {
      assert.equal(state.ariaLabel, null, `${vp.name}: non-foldable keeps main aria-label behavior (null)`);
    }
  }
});

test("footer transition/updating text matches normal online font-weight on desktop (1440), phone (390), and foldable (673)", async (t) => {
  const readWeight = (page) => page.evaluate(() => {
    const dev = document.querySelector("#nav-devices");
    const visText = [...dev.querySelectorAll("#herdr-status, #herdr-status-short, .foot-pill-text")]
      .find((el) => getComputedStyle(el).display !== "none");
    const transit = visText?.querySelector(".foot-transit-part") || null;
    const probe = (v) => {
      const d = document.createElement("span");
      d.style.color = `var(${v})`;
      document.body.appendChild(d);
      const c = getComputedStyle(d).color;
      d.remove();
      return c;
    };
    return {
      text: visText?.textContent?.trim() || "",
      baseWeight: visText ? getComputedStyle(visText).fontWeight : "",
      transitText: transit?.textContent?.trim() || "",
      transitWeight: transit ? getComputedStyle(transit).fontWeight : "",
      transitColor: transit ? getComputedStyle(transit).color : "",
      colorAttn: probe("--attn"),
    };
  });

  for (const vp of [
    { name: "desktop-1440", width: 1440, height: 900, mobile: false, compactSideW: 0, hash: "#/collie" },
    { name: "phone-390", width: 390, height: 844, mobile: true, compactSideW: 0, hash: "#/" },
    { name: "foldable-673", width: 673, height: 730, mobile: true, compactSideW: 222, hash: "#/collie" },
  ]) {
    const pNorm = await openDemo(t, {
      width: vp.width, height: vp.height, mobile: vp.mobile, compactSideW: vp.compactSideW, hash: vp.hash,
      lang: "zh", total: 8, query: "clean",
    });
    const norm = await readWeight(pNorm);

    // Mixed transition state (downloading + restarting -> "3/8 在线 · 5 过渡中")
    const pTrans = await openDemo(t, {
      width: vp.width, height: vp.height, mobile: vp.mobile, compactSideW: vp.compactSideW, hash: vp.hash,
      lang: "zh", total: 8, query: "ha=update&clean",
      upgradeProgress: { done: 3 },
    });
    const trans = await readWeight(pTrans);
    assert.equal(trans.baseWeight, norm.baseWeight, `${vp.name}: transition base weight matches normal (${trans.baseWeight} vs ${norm.baseWeight})`);
    if (vp.name !== "foldable-673") {
      assert.ok(trans.transitText.length > 0, `${vp.name}: expected .foot-transit-part during transition (got "${trans.text}")`);
      assert.equal(trans.transitWeight, norm.baseWeight, `${vp.name}: "${trans.transitText}" must not bold vs normal (${trans.transitWeight} vs ${norm.baseWeight})`);
      assert.equal(trans.transitColor, trans.colorAttn, `${vp.name}: transit text keeps --attn color`);
    }
  }
});

test("R1 P1-2: online count crossing digits (9/10 <-> 10/10 at 710px EN fixed 300px) never toggles #nav-changelog or shifts #nav-wb", async (t) => {
  const page = await openDemo(t, {
    width: 710, height: 900, mobile: true, compactSideW: 300, lang: "en", total: 10, offlineCount: 1,
  });
  await page.waitForTimeout(80);
  const s9 = await readFooterLayout(page);

  const page10 = await openDemo(t, {
    width: 710, height: 900, mobile: true, compactSideW: 300, lang: "en", total: 10, offlineCount: 0,
  });
  await page10.waitForTimeout(80);
  const s10 = await readFooterLayout(page10);

  assert.deepEqual(
    s9.icons.map((b) => b.id),
    s10.icons.map((b) => b.id),
    `9/10 and 10/10 at 300px must keep identical icon set (9/10=${s9.icons.map((b) => b.id).join(",")}, 10/10=${s10.icons.map((b) => b.id).join(",")})`,
  );
  const wb9 = s9.icons.find((b) => b.id === "nav-wb");
  const wb10 = s10.icons.find((b) => b.id === "nav-wb");
  assert.ok(wb9 && wb10, "workbench icon visible in both states");
  assert.ok(
    Math.abs(wb9.left - wb10.left) <= 1,
    `#nav-wb x must not jump between 9/10 and 10/10 (got ${wb9.left.toFixed(1)} vs ${wb10.left.toFixed(1)})`,
  );
  assert.equal(s9.pill.textClipped, false, `9/10 pill "${s9.pill.text}" must not clip`);
  assert.equal(s10.pill.textClipped, false, `10/10 pill "${s10.pill.text}" must not clip`);
  assert.equal(s9.footOverflowX, false);
  assert.equal(s10.footOverflowX, false);
});
