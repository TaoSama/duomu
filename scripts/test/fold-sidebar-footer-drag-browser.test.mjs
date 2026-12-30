// Browser regressions for the foldable sidebar footer while its width changes:
// dragging wider reveals changelog, dragging narrower folds it, and no status text clips.
import assert from "node:assert/strict";
import { test } from "node:test";
import { assertPillForm, measureWideBudget, openDemo, readFooterLayout } from "./fold-sidebar-footer-harness.mjs";

test("foldable unfolded: dragging sidebar wider reveals #nav-changelog (deduping More), dragging narrower folds it back, and longest status texts never clip", async (t) => {
  const readMoreItems = async (page) => {
    await page.locator("#foot-more").tap();
    await page.locator("#foot-menu:not([hidden])").waitFor({ state: "visible" });
    const info = await page.evaluate(() => {
      const menu = document.querySelector("#foot-menu");
      const vis = [...menu.querySelectorAll('[role="menuitem"]')].filter(
        (el) => getComputedStyle(el).display !== "none" && el.getBoundingClientRect().height > 0,
      );
      const sep = menu.querySelector(".foot-menu-folded-sep");
      return {
        firstId: vis[0]?.id || "",
        hasFoldChangelog: vis.some((el) => el.id === "menu-fold-changelog"),
        sepVisible: Boolean(sep && getComputedStyle(sep).display !== "none" && sep.getBoundingClientRect().height > 0),
      };
    });
    await page.locator("#foot-more").tap();
    await page.locator("#foot-menu").waitFor({ state: "hidden" });
    return info;
  };

  const setCompactW = async (page, w) => {
    await page.evaluate((val) => {
      document.querySelector("#app").style.setProperty("--compact-side-w", `${val}px`);
    }, w);
    await page.waitForFunction(
      (target) => Math.abs(document.querySelector(".side").getBoundingClientRect().width - target) < 0.05,
      w,
      { timeout: 1500 },
    );
  };

  // 1) Drag wider & drag narrower via real pointer drag on #side-grip (820x900, zh)
  {
    const page = await openDemo(t, { width: 820, height: 900, mobile: true, compactSideW: 222, lang: "zh" });
    const narrow = await readFooterLayout(page);
    assert.deepEqual(narrow.icons.map((b) => b.id), ["nav-wb", "nav-machines", "nav-prefs", "foot-more"], "narrow 222px hides #nav-changelog");
    const moreNarrow = await readMoreItems(page);
    assert.equal(moreNarrow.firstId, "menu-fold-changelog", "narrow More puts changelog first");
    assert.equal(moreNarrow.hasFoldChangelog, true);
    assert.equal(moreNarrow.sepVisible, true);

    // Drag #side-grip right from 222px to ~356px
    const grip = await page.locator("#side-grip").boundingBox();
    assert.ok(grip, "side-grip exists");
    await page.mouse.move(grip.x + grip.width / 2, grip.y + grip.height / 2);
    await page.mouse.down();
    for (let dx = 16; dx <= 140; dx += 16) {
      await page.mouse.move(grip.x + grip.width / 2 + dx, grip.y + grip.height / 2);
    }
    await page.mouse.up();
    await page.waitForTimeout(60);

    const wide = await readFooterLayout(page);
    assert.ok(wide.footW >= 340, `dragged wider (got footW=${wide.footW})`);
    assert.equal(wide.footH, 49, "row height stays 49px after dragging wider");
    assert.equal(wide.footOverflowX, false);
    assert.equal(wide.pill.textClipped, false);
    assert.deepEqual(
      wide.icons.map((b) => b.id),
      ["nav-wb", "nav-changelog", "nav-machines", "nav-prefs", "foot-more"],
      "wide sidebar reveals #nav-changelog in exact order",
    );
    // Check identical icon size and uniform gaps across all 5 icons
    const gaps = [];
    for (let i = 0; i < wide.icons.length; i++) {
      const b = wide.icons[i];
      assert.ok(Math.abs(b.width - 32) <= 0.5 && Math.abs(b.height - 32) <= 0.5, `${b.id} stays 32x32`);
      assert.ok(b.hitH >= 43.5, `${b.id} keeps >=44px vertical touch hit`);
      if (i > 0) gaps.push(Math.round((b.left - wide.icons[i - 1].right) * 10) / 10);
    }
    assert.ok(gaps.every((g) => Math.abs(g - gaps[0]) <= 0.5), `uniform icon spacing across all 5 icons: ${JSON.stringify(gaps)}`);

    const moreWide = await readMoreItems(page);
    assert.equal(moreWide.hasFoldChangelog, false, "wide More must NOT duplicate changelog");
    assert.equal(moreWide.sepVisible, false, "wide More hides folded separator");
    assert.equal(moreWide.firstId, "menu-connect", "wide More starts directly with Connect");

    // Drag #side-grip back narrower to ~230px -> changelog hides and reappears in More
    const grip2 = await page.locator("#side-grip").boundingBox();
    await page.mouse.move(grip2.x + grip2.width / 2, grip2.y + grip2.height / 2);
    await page.mouse.down();
    for (let dx = -16; dx >= -130; dx -= 16) {
      await page.mouse.move(grip2.x + grip2.width / 2 + dx, grip2.y + grip2.height / 2);
    }
    await page.mouse.up();
    await page.waitForTimeout(60);

    const backNarrow = await readFooterLayout(page);
    assert.deepEqual(
      backNarrow.icons.map((b) => b.id),
      ["nav-wb", "nav-machines", "nav-prefs", "foot-more"],
      "dragging narrower hides #nav-changelog again",
    );
    assert.equal(backNarrow.footH, 49);
    const moreBack = await readMoreItems(page);
    assert.equal(moreBack.firstId, "menu-fold-changelog", "dragging narrower restores changelog in More");
  }

  // 2) R1 #1: Real pointer drag 288<->289px & default boundary 268<->269px / 271<->272px with ZH 8/8 online: zero oscillation
  {
    const page = await openDemo(t, { width: 820, height: 900, mobile: true, compactSideW: 288, lang: "zh" });
    const grip = await page.locator("#side-grip").boundingBox();
    assert.ok(grip, "side-grip exists at 288px");
    await page.mouse.move(grip.x + grip.width / 2, grip.y + grip.height / 2);
    await page.mouse.down();
    for (let i = 0; i < 4; i++) {
      await page.mouse.move(grip.x + grip.width / 2 + 1, grip.y + grip.height / 2);
      await page.waitForTimeout(20);
      const w1 = await page.evaluate(() => Math.round(document.querySelector("#nav-changelog").getBoundingClientRect().width));
      assert.equal(w1, 32, `288->289px pass ${i}: #nav-changelog stays steadily shown`);
      await page.mouse.move(grip.x + grip.width / 2, grip.y + grip.height / 2);
      await page.waitForTimeout(20);
      const w0 = await page.evaluate(() => Math.round(document.querySelector("#nav-changelog").getBoundingClientRect().width));
      assert.equal(w0, 32, `289->288px pass ${i}: #nav-changelog stays steadily shown`);
    }
    await page.mouse.up();

    // Default width (268px) stays folded; dragging past 271px reveals #nav-changelog and hysteresis keeps it open at 270px
    await setCompactW(page, 268);
    assert.equal(await page.evaluate(() => Math.round(document.querySelector("#nav-changelog").getBoundingClientRect().width)), 0, "default 268px stays folded");
    await setCompactW(page, 269);
    assert.equal(await page.evaluate(() => Math.round(document.querySelector("#nav-changelog").getBoundingClientRect().width)), 0, "269px stays folded inside default deadband");
    await setCompactW(page, 272);
    assert.equal(await page.evaluate(() => Math.round(document.querySelector("#nav-changelog").getBoundingClientRect().width)), 32, "272px reveals #nav-changelog");
    for (let i = 0; i < 3; i++) {
      await setCompactW(page, 270);
      assert.equal(await page.evaluate(() => Math.round(document.querySelector("#nav-changelog").getBoundingClientRect().width)), 32, `272->270px pass ${i}: hysteresis keeps #nav-changelog open`);
      await setCompactW(page, 272);
      assert.equal(await page.evaluate(() => Math.round(document.querySelector("#nav-changelog").getBoundingClientRect().width)), 32, `270->272px pass ${i}: stays open`);
    }
    await setCompactW(page, 268);
    assert.equal(await page.evaluate(() => Math.round(document.querySelector("#nav-changelog").getBoundingClientRect().width)), 0, "returning to default 268px folds #nav-changelog");
  }

  // 3) R1 #2: Focus handoff when #menu-fold-changelog or #nav-changelog hides across breakpoint (never drops to BODY)
  {
    const page = await openDemo(t, { width: 640, height: 900, mobile: true, compactSideW: 340, lang: "zh" });
    await page.locator("#foot-more").tap();
    await page.locator("#foot-menu:not([hidden])").waitFor({ state: "visible" });
    await page.keyboard.press("Home");
    assert.equal(await page.evaluate(() => document.activeElement?.id), "menu-fold-changelog", "Home focuses #menu-fold-changelog when clamped narrow (260px)");
    // Widen viewport -> 340px unclamped -> #menu-fold-changelog hides while menu stays open -> focus hands off to next visible menuitem (#menu-connect)
    await page.setViewportSize({ width: 820, height: 900 });
    await page.waitForFunction(() => document.activeElement?.id === "menu-connect");
    assert.equal(await page.evaluate(() => !document.querySelector("#foot-menu").hidden), true, "More menu stays open on widen");
    assert.equal(await page.evaluate(() => document.activeElement?.id), "menu-connect", "focus hands off from hidden #menu-fold-changelog to #menu-connect");
    await page.keyboard.press("Escape");

    // Reverse: focus #nav-changelog at 820x900 (340px), narrow viewport to 640x900 (260px) -> focus hands off to #foot-more
    await page.locator("#nav-changelog").focus();
    assert.equal(await page.evaluate(() => document.activeElement?.id), "nav-changelog");
    await page.setViewportSize({ width: 640, height: 900 });
    await page.waitForFunction(() => document.activeElement?.id === "foot-more");
    assert.equal(await page.evaluate(() => document.activeElement?.id), "foot-more", "focus hands off from hidden #nav-changelog to #foot-more");
  }

  // 4) R1 #3: First-paint / refresh stability with 650ms delayed /api/ha/status & /api/devices (no show-then-hide flash)
  for (const cfg of [
    { sideW: 295, expectW: 32, label: "295px-delayed-update" },
    { sideW: 340, expectW: 32, label: "340px-delayed-update" },
  ]) {
    const page = await openDemo(t, {
      width: 820, height: 900, mobile: true, compactSideW: cfg.sideW, lang: "zh",
      query: "ha=update&clean", apiDelayMs: 650,
    });
    const samples = [];
    for (let i = 0; i < 16; i++) {
      samples.push(await page.evaluate(() => Math.round(document.querySelector("#nav-changelog").getBoundingClientRect().width)));
      await page.waitForTimeout(60);
    }
    await page.waitForFunction(() => !document.querySelector("#update-note")?.hidden);
    samples.push(await page.evaluate(() => Math.round(document.querySelector("#nav-changelog").getBoundingClientRect().width)));
    assert.ok(
      samples.every((w) => w === cfg.expectW),
      `${cfg.label}: #nav-changelog width must stay constant (${cfg.expectW}) across 650ms delayed load, got [${samples.join(",")}]`,
    );
  }

  // 5) R1 #4: English "Upd 10/12" with NORMAL animations (not reducedMotion) dragging 297<->299px & 330px: zero spinner-bbox flicker
  {
    const page = await openDemo(t, {
      width: 820, height: 900, mobile: true, compactSideW: 297, lang: "en", total: 12,
      query: "ha=update&clean", upgradeProgress: { done: 10 }, reducedMotion: "no-preference",
    });
    await page.waitForFunction(() => document.querySelector("#nav-devices")?.dataset.pillMode === "updating");
    const grip = await page.locator("#side-grip").boundingBox();
    await page.mouse.move(grip.x + grip.width / 2, grip.y + grip.height / 2);
    await page.mouse.down();
    const widths = [];
    for (let i = 0; i < 12; i++) {
      const dx = i % 2 === 0 ? 2 : 0;
      await page.mouse.move(grip.x + grip.width / 2 + dx, grip.y + grip.height / 2);
      await page.waitForTimeout(25);
      widths.push(await page.evaluate(() => Math.round(document.querySelector("#nav-changelog").getBoundingClientRect().width)));
    }
    await page.mouse.up();
    // Once revealed at 299px, dragging back to 297px stays open (at most one 0->32 transition, never 32->0 oscillation)
    let flips = 0;
    for (let i = 1; i < widths.length; i++) if (widths[i] !== widths[i - 1]) flips++;
    assert.ok(flips <= 1, `EN Upd 10/12 live-spin drag 297<->299 must not oscillate (flips=${flips}, widths=[${widths.join(",")}])`);

    await setCompactW(page, 330);
    for (let i = 0; i < 8; i++) {
      await page.waitForTimeout(35);
      const m = await readFooterLayout(page);
      assert.ok(m.icons.some((b) => b.id === "nav-changelog"), `EN Upd 10/12 live-spin @330px frame ${i} stays visible`);
      assert.equal(m.pill.textClipped, false, `EN Upd 10/12 live-spin @330px frame ${i} pill never clips`);
    }
  }

  // 6) Longest status texts (online, syncing, partial offline, updating 10/12, update 12/12 & 100/100, failed) in both ZH and EN
  const scenarios = [
    { name: "syncing-zh", lang: "zh", setup: "syncing" },
    { name: "syncing-en", lang: "en", setup: "syncing" },
    { name: "partial-offline-en", lang: "en", setup: "normal", total: 12, offlineCount: 2 },
    { name: "updating-10of12-zh", lang: "zh", setup: "updating", total: 12, upgradeProgress: { done: 10 } },
    { name: "updating-10of12-en", lang: "en", setup: "updating", total: 12, upgradeProgress: { done: 10 } },
    { name: "update-12of12-zh", lang: "zh", setup: "update", total: 12, query: "ha=update&clean" },
    { name: "update-12of12-en", lang: "en", setup: "update", total: 12, query: "ha=update&clean" },
    { name: "update-100of100-en", lang: "en", setup: "update", total: 100, query: "ha=update&clean" },
    { name: "failed-en", lang: "en", setup: "failed", total: 8, query: "ha=update&clean" },
  ];

  for (const sc of scenarios) {
    const page = await openDemo(t, {
      width: 820, height: 900, mobile: true, compactSideW: 222,
      lang: sc.lang,
      total: sc.total || 8,
      offlineCount: sc.offlineCount || 0,
      query: sc.query || "clean",
      upgradeProgress: sc.upgradeProgress || null,
      initScript: sc.setup === "failed"
        ? () => { window.__duomuDemoUpdateFail = new Set([""]); }
        : sc.setup === "syncing"
          ? () => {
              const origES = window.EventSource;
              window.EventSource = class extends origES {
                constructor() { super("about:blank"); }
              };
            }
          : null,
    });
    if (sc.setup === "syncing") {
      await page.evaluate(() => {
        const dev = document.querySelector("#nav-devices");
        dev.dataset.pillMode = "syncing";
        dev.dataset.pillTone = "";
        document.querySelector("#foot-pill-narrow").textContent = "…";
        document.querySelector("#foot-pill-wide").textContent = document.documentElement.lang === "en" ? "Syncing…" : "同步中…";
      });
    } else if (sc.setup === "update") {
      await page.waitForFunction(() => !document.querySelector("#update-note")?.hidden);
    } else if (sc.setup === "updating") {
      await page.waitForFunction(() => document.querySelector("#nav-devices")?.dataset.pillMode === "updating");
    } else if (sc.setup === "failed") {
      await page.waitForFunction(() => !document.querySelector("#update-note")?.hidden);
      await page.locator("#nav-devices").tap();
      await page.locator('#ha-pop [data-ha-act="update-all"]').click();
      await page.locator('#ha-pop [data-ha-act="retry-failed"]').waitFor({ state: "visible", timeout: 8000 });
      await page.keyboard.press("Escape");
    }

    // Sweep narrow (222, 268) -> mid (293, 330) -> max (360): pill NEVER clips, More stays deduped, monotonic reveal
    let revealed = false;
    for (const w of [222, 268, 293, 330, 360]) {
      await setCompactW(page, w);
      const m = await readFooterLayout(page);
      assert.equal(m.footOverflowX, false, `${sc.name}@${w}: no footer X overflow`);
      assert.equal(m.pill.textClipped, false, `${sc.name}@${w}: pill "${m.pill.text}" must never clip to ellipsis`);
      assert.equal(m.pill.pillClipped, false, `${sc.name}@${w}: pill box not clipped`);
      assert.equal(m.footH, 49, `${sc.name}@${w}: row height stays 49px`);
      assert.ok(m.pill.right <= m.icons[0].left + 0.5, `${sc.name}@${w}: pill never overlaps first icon`);
      const hasCl = m.icons.some((b) => b.id === "nav-changelog");
      if (w <= 268) {
        assert.equal(hasCl, false, `${sc.name}@${w}: default/narrow keeps 4 icons`);
      } else {
        assert.ok(!revealed || hasCl, `${sc.name}@${w}: once revealed while widening, must not fold back`);
        revealed = hasCl;
      }
      if (w === 360) {
        assert.deepEqual(
          m.icons.map((b) => b.id),
          ["nav-wb", "nav-changelog", "nav-machines", "nav-prefs", "foot-more"],
          `${sc.name}@360: max width shows all 5 icons including changelog`,
        );
        const more = await readMoreItems(page);
        assert.equal(more.hasFoldChangelog, false, `${sc.name}@360: More must not duplicate changelog`);
        assert.equal(more.sepVisible, false, `${sc.name}@360: More hides folded separator`);
      }
    }
  }
});

test("foldable unfolded (710, 673, 720, 760): default width stays folded, dragged-to-max reveals #nav-changelog for common states (ZH/EN) and folds only when long status truly cannot fit", async (t) => {
  const readMore = async (page) => {
    await page.locator("#foot-more").tap();
    await page.locator("#foot-menu:not([hidden])").waitFor({ state: "visible" });
    const info = await page.evaluate(() => {
      const menu = document.querySelector("#foot-menu");
      const vis = [...menu.querySelectorAll('[role="menuitem"]')].filter(
        (el) => getComputedStyle(el).display !== "none" && el.getBoundingClientRect().height > 0,
      );
      const sep = menu.querySelector(".foot-menu-folded-sep");
      return {
        firstId: vis[0]?.id || "",
        hasFoldChangelog: vis.some((el) => el.id === "menu-fold-changelog"),
        sepVisible: Boolean(sep && getComputedStyle(sep).display !== "none" && sep.getBoundingClientRect().height > 0),
      };
    });
    await page.locator("#foot-more").tap();
    await page.locator("#foot-menu").waitFor({ state: "hidden" });
    return info;
  };

  // 1) All 4 foldable widths (user's 710, 673, 720, 760): default width stays folded; dragged-to-max reveals #nav-changelog in ZH & EN
  for (const vp of [
    { width: 710, maxSide: 330 },
    { width: 673, maxSide: 293 },
    { width: 720, maxSide: 340 },
    { width: 760, maxSide: 360 },
  ]) {
    for (const lang of ["zh", "en"]) {
      const page = await openDemo(t, { width: vp.width, height: 760, mobile: true, compactSideW: 0, lang });
      // Default width (268px): keeps changelog folded in More
      {
        const m = await readFooterLayout(page);
        assert.deepEqual(
          m.icons.map((b) => b.id),
          ["nav-wb", "nav-machines", "nav-prefs", "foot-more"],
          `${vp.width}-${lang}-default: default width keeps 4 icons`,
        );
        const more = await readMore(page);
        assert.equal(more.hasFoldChangelog, true, `${vp.width}-${lang}-default: More keeps changelog`);
        assert.equal(more.firstId, "menu-fold-changelog", `${vp.width}-${lang}-default: changelog first in More`);
      }

      // Dragged all the way to max via real pointer drag on #side-grip
      {
        const grip = await page.locator("#side-grip").boundingBox();
        assert.ok(grip, `${vp.width}-${lang}: side-grip visible`);
        await page.mouse.move(grip.x + grip.width / 2, grip.y + grip.height / 2);
        await page.mouse.down();
        for (let x = grip.x + grip.width / 2 + 20; x <= vp.width - 100; x += 24) {
          await page.mouse.move(x, grip.y + grip.height / 2);
        }
        await page.mouse.up();
        await page.waitForTimeout(80);

        const m = await readFooterLayout(page);
        assert.ok(Math.abs(m.footW - (vp.maxSide - 1)) <= 2, `${vp.width}-${lang}-max: sidebar clamped to max ${vp.maxSide} (footW=${m.footW})`);
        assert.deepEqual(
          m.icons.map((b) => b.id),
          ["nav-wb", "nav-changelog", "nav-machines", "nav-prefs", "foot-more"],
          `${vp.width}-${lang}-max: common status reveals #nav-changelog at max width`,
        );
        assert.equal(m.footOverflowX, false, `${vp.width}-${lang}-max: no X overflow`);
        assert.equal(m.pill.textClipped, false, `${vp.width}-${lang}-max: pill text not clipped`);
        assert.equal(m.pill.pillClipped, false, `${vp.width}-${lang}-max: pill box not clipped`);
        assert.equal(m.iconsOwnHit, true, `${vp.width}-${lang}-max: all 5 icons hit themselves cleanly`);
        for (let i = 0; i < m.icons.length; i++) {
          assert.ok(m.icons[i].hitH >= 43.5, `${vp.width}-${lang}-max ${m.icons[i].id}: >=44px hit height`);
          if (i > 0) assert.ok(m.icons[i - 1].hitRight <= m.icons[i].hitLeft + 0.5, `${vp.width}-${lang}-max: adjacent icons do not steal hits`);
        }
        const more = await readMore(page);
        assert.equal(more.hasFoldChangelog, false, `${vp.width}-${lang}-max: More removes changelog when icon is shown`);
        assert.equal(more.sepVisible, false, `${vp.width}-${lang}-max: More hides folded separator`);
      }
    }
  }

  // 2) Long & 710px status matrix at max width (ZH/EN, with/without update, single-digit & 100/100):
  //    prefer showing #nav-changelog by shortening to compact pill when wide text won't fit the live font's
  //    measured remaining width, expanding to wide pill when space permits, never overflowing/overlapping/clipping
  //    or duplicating changelog in More.
  const longCases = [
    // 673 max (293px side / 272px content): update copy is too wide for any font -> compact pill + 5 icons
    { width: 673, lang: "zh", total: 8, query: "ha=update&clean", label: "673-max-zh-update" },
    { width: 673, lang: "en", total: 12, query: "ha=update&clean", label: "673-max-en-12-update" },
    // 710 max (330px side / 309px content): ZH/EN, normal & update, single-digit & 100/100, plus Upd 10/12
    { width: 710, lang: "zh", total: 8, query: "clean", label: "710-max-zh-8-normal" },
    { width: 710, lang: "en", total: 8, query: "clean", label: "710-max-en-8-normal" },
    { width: 710, lang: "zh", total: 100, query: "clean", label: "710-max-zh-100-normal" },
    { width: 710, lang: "en", total: 100, query: "clean", label: "710-max-en-100-normal" },
    { width: 710, lang: "zh", total: 8, query: "ha=update&clean", label: "710-max-zh-8-update" },
    { width: 710, lang: "en", total: 8, query: "ha=update&clean", label: "710-max-en-8-update" },
    { width: 710, lang: "zh", total: 100, query: "ha=update&clean", label: "710-max-zh-100-update" },
    { width: 710, lang: "en", total: 100, query: "ha=update&clean", label: "710-max-en-100-update" },
    { width: 710, lang: "en", total: 12, query: "ha=update&clean", upgradeProgress: { done: 10 }, label: "710-max-en-upd-10of12" },
    // 720 max (340px side / 319px content) & 760 max (360px side / 339px content): 100/100 · New
    { width: 720, lang: "en", total: 100, query: "ha=update&clean", label: "720-max-en-100-update" },
    { width: 760, lang: "en", total: 100, query: "ha=update&clean", label: "760-max-en-100-update" },
  ];
  let sawWide = 0;
  let sawCompact = 0;
  for (const sc of longCases) {
    const page = await openDemo(t, {
      width: sc.width, height: 760, mobile: true, compactSideW: 400,
      lang: sc.lang, total: sc.total, query: sc.query, upgradeProgress: sc.upgradeProgress || null,
    });
    if (sc.upgradeProgress) {
      await page.waitForFunction(() => document.querySelector("#nav-devices")?.dataset.pillMode === "updating");
    } else if (sc.query.includes("ha=update")) {
      await page.waitForFunction(() => !document.querySelector("#update-note")?.hidden);
    } else {
      await page.waitForFunction(() => document.querySelector("#nav-devices")?.dataset.pillMode === "normal");
    }
    const m = await readFooterLayout(page);
    const budget = await measureWideBudget(page);
    assert.equal(m.footOverflowX, false, `${sc.label}: no X overflow`);
    assert.equal(m.footOverflowY, false, `${sc.label}: no Y overflow`);
    assert.equal(m.docOverflowX, false, `${sc.label}: no page X overflow`);
    assert.equal(m.pill.textClipped, false, `${sc.label}: pill "${m.pill.text}" never clips`);
    assert.equal(m.pill.pillClipped, false, `${sc.label}: pill box never clips`);
    assert.deepEqual(
      m.icons.map((b) => b.id),
      ["nav-wb", "nav-changelog", "nav-machines", "nav-prefs", "foot-more"],
      `${sc.label}: #nav-changelog revealed in 5-icon order (pill="${m.pill.text}", avail=${budget.availW.toFixed(1)}, narrowNeed=${budget.narrowNeededW.toFixed(1)})`,
    );
    assert.ok(m.pill.right <= m.icons[0].left + 0.5, `${sc.label}: pill does not overlap #nav-wb`);
    assert.ok(m.pill.hitRight <= m.icons[0].hitLeft + 0.5, `${sc.label}: pill hit does not overlap #nav-wb hit`);
    assert.equal(m.pill.ownHit, true, `${sc.label}: pill hits itself cleanly`);
    assert.equal(m.iconsOwnHit, true, `${sc.label}: all 5 icons hit themselves cleanly`);
    for (let i = 0; i < m.icons.length; i++) {
      assert.ok(m.icons[i].hitH >= 43.5, `${sc.label} ${m.icons[i].id}: >=44px hit height`);
      if (i > 0) assert.ok(m.icons[i - 1].hitRight <= m.icons[i].hitLeft + 0.5, `${sc.label}: adjacent icons do not steal hits`);
    }
    assertPillForm(m, budget, sc.label);
    if (budget.isWide) {
      sawWide++;
      assert.ok(
        m.icons[0].left - m.pill.right >= budget.footGap - 0.5,
        `${sc.label}: wide pill keeps >=${budget.footGap}px gap before #nav-wb (got ${(m.icons[0].left - m.pill.right).toFixed(1)}px)`,
      );
    } else {
      sawCompact++;
    }
    const more = await readMore(page);
    assert.equal(more.hasFoldChangelog, false, `${sc.label}: More menu removes changelog when icon is shown`);
    assert.equal(more.sepVisible, false, `${sc.label}: More menu hides folded separator`);
  }
  assert.ok(sawWide > 0 && sawCompact > 0, `longCases must exercise both wide (${sawWide}) and compact (${sawCompact}) modes`);

  // 3) Cross-branch resilience (#t109310 / R1 P1-1): all 4 foldable widths (673, 710, 720, 760)
  //    dragged from default to max with +6px left padding (12px -> 18px) still reveal #nav-changelog (shortening pill if needed)
  for (const vp of [
    { width: 673, maxSide: 293 },
    { width: 710, maxSide: 330 },
    { width: 720, maxSide: 340 },
    { width: 760, maxSide: 360 },
  ]) {
    for (const lang of ["zh", "en"]) {
      const page = await openDemo(t, { width: vp.width, height: 760, mobile: true, compactSideW: 0, lang });
      await page.evaluate(() => {
        document.querySelector(".side-foot").style.paddingLeft = "18px";
      });
      await page.waitForTimeout(40);
      const beforeDrag = await readFooterLayout(page);
      assert.deepEqual(
        beforeDrag.icons.map((b) => b.id),
        ["nav-wb", "nav-machines", "nav-prefs", "foot-more"],
        `${vp.width}-${lang}-pad18-default: default width stays folded`,
      );
      const grip = await page.locator("#side-grip").boundingBox();
      await page.mouse.move(grip.x + grip.width / 2, grip.y + grip.height / 2);
      await page.mouse.down();
      for (let x = grip.x + grip.width / 2 + 20; x <= vp.width - 100; x += 24) {
        await page.mouse.move(x, grip.y + grip.height / 2);
      }
      await page.mouse.up();
      await page.waitForTimeout(80);
      const m = await readFooterLayout(page);
      assert.deepEqual(
        m.icons.map((b) => b.id),
        ["nav-wb", "nav-changelog", "nav-machines", "nav-prefs", "foot-more"],
        `${vp.width}-${lang}-max-pad18: #nav-changelog reveals with +6px left padding`,
      );
      assert.equal(m.footOverflowX, false, `${vp.width}-${lang}-max-pad18: no X overflow`);
      assert.equal(m.pill.textClipped, false, `${vp.width}-${lang}-max-pad18: pill "${m.pill.text}" not clipped`);
      assert.equal(m.iconsOwnHit, true, `${vp.width}-${lang}-max-pad18: all 5 icons hit cleanly`);
      const more = await readMore(page);
      assert.equal(more.hasFoldChangelog, false, `${vp.width}-${lang}-max-pad18: More removes changelog`);
    }
  }
});
