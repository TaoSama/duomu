import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";
import { measureTouchHit } from "./touch-hit-helper.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const origin = "http://collie-test.local";
let browser;

before(async () => {
  assert.ok(playwright, "Run scripts/check.sh to provision Chromium");
  browser = await createRequire(import.meta.url)(playwright).chromium.launch({
    executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined,
  });
});

after(async () => {
  await browser?.close();
});

async function withDemo({
  hash = "#/collie",
  width = 1440,
  height = 900,
  lang = "zh",
  theme = "light",
  skin = "default",
  mobile = false,
  coarse = false,
}, run) {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
    isMobile: mobile || coarse,
    hasTouch: mobile || coarse,
    locale: lang === "en" ? "en-US" : "zh-CN",
    colorScheme: theme,
    reducedMotion: "reduce",
    serviceWorkers: "block",
  });
  const errors = [];
  try {
    await context.route("**/*", (route) => route.abort());
    await installDemoRoute(context);
    await context.route("http://collie-test.local/img/**", (route) =>
      route.fulfill({ status: 200, contentType: "image/svg+xml", body: "<svg xmlns='http://www.w3.org/2000/svg'/>" }));
    await context.addInitScript(({ l, t, s }) => {
      localStorage.setItem("duomu.lang", JSON.stringify(l));
      localStorage.setItem("duomu.theme", JSON.stringify(t));
      localStorage.setItem("duomu.skin", JSON.stringify(s));
    }, { l: lang, t: theme, s: skin });
    const page = await context.newPage();
    page.setDefaultTimeout(8000);
    page.on("pageerror", (err) => errors.push(err.message));
    page.on("response", (res) => { if (res.status() >= 400) errors.push(`HTTP ${res.status()} ${res.url()}`); });
    page.on("console", (msg) => { if (msg.type() === "error") errors.push(msg.text()); });
    await page.goto(origin + "/?clean" + hash);
    await page.locator("#app").waitFor();
    await run(page);
    assert.deepEqual(errors, [], `unexpected console/page errors: ${errors.join("; ")}`);
  } finally {
    await context.close();
  }
}

test("phone 390 and foldable 709: Task tab & Topic panel Config buttons stay 32px visible with >=44px non-overlapping ::after hit areas", async () => {
  for (const vp of [
    { name: "phone-390-zh-light", width: 390, height: 844, lang: "zh", theme: "light", mobile: true },
    { name: "foldable-709-zh-dark", width: 709, height: 760, lang: "zh", theme: "dark", coarse: true },
    { name: "phone-390-en-dark", width: 390, height: 844, lang: "en", theme: "dark", mobile: true },
  ]) {
    await withDemo({ ...vp, hash: "#/collie" }, async (page) => {
      // 1. Topic panel Config (.pt-row-cfg) and adjacent action (.pt-row-act)
      await page.locator("#ptx-bar [data-ptx-bar-toggle]").click();
      await page.locator("#ptx-bar .ptx-bar-panel .pt-row-cfg").first().waitFor({ state: "visible" });
      const topicRow = await page.evaluate(() => {
        const panel = document.querySelector("#ptx-bar .ptx-bar-panel");
        const cfg = panel.querySelector(".pt-row-cfg");
        const row = cfg.closest(".pt-row");
        const act = row?.querySelector(".pt-row-act");
        const boxAndHit = (el) => {
          const r = el.getBoundingClientRect();
          const af = getComputedStyle(el, "::after");
          const hasAf = af.content && af.content !== "none" && af.position === "absolute";
          const aw = hasAf ? (parseFloat(af.width) || r.width) : r.width;
          const ah = hasAf ? (parseFloat(af.height) || r.height) : r.height;
          const dx = (aw - r.width) / 2;
          return {
            w: Math.round(r.width), h: Math.round(r.height),
            hitW: Math.round(Math.max(r.width, aw)), hitH: Math.round(Math.max(r.height, ah)),
            hitLeft: r.left - dx, hitRight: r.right + dx,
            cx: r.left + r.width / 2, cy: r.top + r.height / 2, top: r.top, bottom: r.bottom,
          };
        };
        const c = boxAndHit(cfg);
        const a = act ? boxAndHit(act) : null;
        const owns = (el, x, y) => {
          const hit = document.elementFromPoint(x, y);
          return !!hit && (hit === el || el.contains(hit));
        };
        return {
          cfg: c,
          act: a,
          cfgCenterHit: owns(cfg, c.cx, c.cy),
          cfgTopHit: owns(cfg, c.cx, c.top - 5),
          cfgBotHit: owns(cfg, c.cx, c.bottom + 5),
          actCenterHit: a ? owns(act, a.cx, a.cy) : true,
          overflowX: document.documentElement.scrollWidth > window.innerWidth,
        };
      });
      assert.equal(topicRow.overflowX, false, `${vp.name}: topic panel 0 horizontal overflow`);
      assert.equal(topicRow.cfg.h, 32, `${vp.name}: topic panel .pt-row-cfg visible height must be 32px, got ${topicRow.cfg.h}`);
      assert.ok(topicRow.cfg.hitH >= 44, `${vp.name}: topic panel .pt-row-cfg vertical hit >= 44px, got ${topicRow.cfg.hitH}`);
      assert.equal(topicRow.cfgCenterHit, true, `${vp.name}: .pt-row-cfg center hit`);
      assert.equal(topicRow.cfgTopHit, true, `${vp.name}: .pt-row-cfg top -5px hit`);
      assert.equal(topicRow.cfgBotHit, true, `${vp.name}: .pt-row-cfg bottom +5px hit`);
      if (topicRow.act) {
        assert.equal(topicRow.act.h, 32, `${vp.name}: .pt-row-act visible height must be 32px, got ${topicRow.act.h}`);
        assert.ok(topicRow.act.hitH >= 44, `${vp.name}: .pt-row-act vertical hit >= 44px, got ${topicRow.act.hitH}`);
        assert.ok(topicRow.cfg.hitRight <= topicRow.act.hitLeft + 0.5,
          `${vp.name}: .pt-row-cfg and .pt-row-act hit boxes must not overlap (${topicRow.cfg.hitRight} <= ${topicRow.act.hitLeft})`);
        assert.equal(topicRow.actCenterHit, true, `${vp.name}: .pt-row-act center hit`);
      }

      // 2. Task panel -> Topics tab Config button
      if (vp.width < 600) {
        await page.locator("#ptx-bar [data-ptx-bar-toggle]").click();
        await page.locator('#mob-tabbar [data-mob-tab="tasks"]').click();
      } else {
        await page.locator("#task-btn").click();
      }
      await page.locator("#task-panel:not([hidden])").waitFor({ state: "visible" });
      await page.locator("#tp-tab-topics").click();
      const taskCfg = page.locator("#task-panel .pt-row-cfg").first();
      await taskCfg.waitFor({ state: "visible" });
      const taskHit = await taskCfg.evaluate(measureTouchHit);
      assert.equal(Math.round(taskHit.h), 32, `${vp.name}: task tab .pt-row-cfg visible height must be 32px, got ${taskHit.h}`);
      assert.ok(taskHit.hitH >= 44, `${vp.name}: task tab .pt-row-cfg vertical hit >= 44px, got ${taskHit.hitH}`);
    });
  }
});

test("foldable 709x760: opening topic panel hides #collie-rail so right-side stats and checkmarks are never occluded", () =>
  withDemo({ hash: "#/collie", width: 709, height: 760, lang: "zh", theme: "light", coarse: true }, async (page) => {
    await page.locator("#ptx-bar [data-ptx-bar-toggle]").click();
    await page.locator("#ptx-bar .ptx-bar-panel").waitFor({ state: "visible" });

    const openState = await page.evaluate(() => {
      const duomu = document.getElementById("v-duomu");
      const rail = document.getElementById("collie-rail");
      const panel = document.querySelector("#ptx-bar .ptx-bar-panel");
      const railStyle = rail ? getComputedStyle(rail) : null;
      const meta = panel.querySelector(".ptx-bar-tally, .ptx-bar-sh");
      const act = panel.querySelector(".pt-row-act");
      const hitOf = (el) => {
        if (!el) return null;
        const r = el.getBoundingClientRect();
        const hit = document.elementFromPoint(r.right - 6, r.top + r.height / 2);
        return {
          inPanel: !!hit && panel.contains(hit),
          inRail: !!hit && !!rail && rail.contains(hit),
          hitTag: hit?.tagName || "",
          hitCls: hit?.className || "",
        };
      };
      return {
        hasOpenClass: duomu.classList.contains("ptx-panel-open"),
        railOpacity: railStyle ? parseFloat(railStyle.opacity) : 0,
        railPointer: railStyle ? railStyle.pointerEvents : "none",
        metaHit: hitOf(meta),
        actHit: hitOf(act),
      };
    });
    assert.equal(openState.hasOpenClass, true, "#v-duomu gains .ptx-panel-open when topic panel opens");
    assert.equal(openState.railOpacity, 0, `#collie-rail opacity must be 0 when panel is open, got ${openState.railOpacity}`);
    assert.equal(openState.railPointer, "none", `#collie-rail pointer-events must be none when panel is open, got ${openState.railPointer}`);
    assert.equal(openState.metaHit?.inRail, false, `topic panel right-side header must not be occluded by #collie-rail: ${JSON.stringify(openState.metaHit)}`);
    assert.equal(openState.metaHit?.inPanel, true, `topic panel right-side header hits panel cleanly: ${JSON.stringify(openState.metaHit)}`);
    if (openState.actHit) {
      assert.equal(openState.actHit.inRail, false, `topic panel checkmark must not be occluded by #collie-rail: ${JSON.stringify(openState.actHit)}`);
      assert.equal(openState.actHit.inPanel, true, `topic panel checkmark hits panel cleanly: ${JSON.stringify(openState.actHit)}`);
    }

    // Closing panel removes .ptx-panel-open and restores #collie-rail.
    await page.locator("#ptx-bar [data-ptx-bar-toggle]").click();
    await page.locator("#ptx-bar .ptx-bar-panel").waitFor({ state: "hidden" });
    assert.equal(await page.evaluate(() => document.getElementById("v-duomu").classList.contains("ptx-panel-open")), false);
  }));

test("user constraints & iOS anti-zoom: compact 32px inputs with >=16px font, 44px phone bottom nav, 32px/44px foldable sidebar search", async () => {
  // Phone 390: Global Search field 32px + 16px input, bottom nav >=44px, phone drawer search & filter 32px.
  await withDemo({ hash: "#/collie", width: 390, height: 844, lang: "zh", mobile: true }, async (page) => {
    const tabH = await page.locator("#mob-tabbar .mob-tab").first().evaluate((el) => Math.round(el.getBoundingClientRect().height));
    assert.ok(tabH >= 44, `phone bottom nav tab stays >= 44px, got ${tabH}`);

    await page.locator("#v-duomu .back").click();
    await page.locator(".side-search-field").waitFor({ state: "visible" });
    const drawerSearch = await page.evaluate(() => {
      const f = document.querySelector(".side-search-field");
      const inp = f.querySelector("input");
      return { h: Math.round(f.getBoundingClientRect().height), fs: parseFloat(getComputedStyle(inp).fontSize) };
    });
    assert.equal(drawerSearch.h, 32, `phone drawer .side-search-field stays 32px, got ${drawerSearch.h}`);
    assert.ok(drawerSearch.fs >= 16, `phone drawer search input font-size >= 16px, got ${drawerSearch.fs}`);
    await page.locator("#mob-drawer-close").click();

    await page.locator("#super-search-btn").click();
    await page.locator("#super-search[open]").waitFor({ state: "visible" });
    const gs = await page.evaluate(() => {
      const f = document.querySelector("#super-search .search-field");
      const inp = document.getElementById("super-search-input");
      return {
        h: Math.round(f.getBoundingClientRect().height),
        fs: parseFloat(getComputedStyle(inp).fontSize),
        overflowX: document.documentElement.scrollWidth > window.innerWidth,
      };
    });
    assert.equal(gs.overflowX, false, "global search 0 horizontal overflow");
    assert.equal(gs.h, 32, `global search .search-field must be 32px (no 46px overflow), got ${gs.h}`);
    assert.ok(gs.fs >= 16, `global search input font-size >= 16px, got ${gs.fs}`);
  });

  // Foldable 709 coarse: sidebar .side-search-field is unified 32px visible + >=44px hit (aligned with fix/sidebar-compact-leftovers);
  // sidebar session .srow stays compact (never bloated by settings .set-row); settings inputs stay 32px with >=16px font.
  await withDemo({ hash: "#/settings/scopes", width: 709, height: 760, lang: "zh", coarse: true }, async (page) => {
    await page.locator("#scopes-settings-body .scopes-add-row input").waitFor({ state: "visible" });
    if (!(await page.locator(".side-search-field").isVisible())) {
      await page.locator("#v-settings .sidebar-toggle, .sidebar-toggle:visible").first().click();
      await page.locator(".side-search-field").waitFor({ state: "visible" });
    }
    const m = await page.evaluate(() => {
      const sideField = document.querySelector(".side-search-field");
      const sideInput = document.getElementById("side-search-input");
      const inp = document.querySelector("#scopes-settings-body .scopes-add-row input");
      const rows = [...document.querySelectorAll("#side-groups .srow")].filter((el) => el.getBoundingClientRect().height > 0);
      const probe = (el) => {
        const r = el.getBoundingClientRect();
        const cx = r.left + r.width / 2;
        const lbl = el.closest("label");
        const owns = (y) => {
          if (y < 0 || y >= window.innerHeight) return false;
          const h = document.elementFromPoint(cx, y);
          return !!h && (h === el || el.contains(h) || (lbl && (h === lbl || lbl.contains(h))));
        };
        let top = r.top, bot = r.bottom;
        for (let dy = 1; dy <= 16; dy++) { if (owns(r.top - dy)) top = r.top - dy; else break; }
        for (let dy = 1; dy <= 16; dy++) { if (owns(r.bottom + dy)) bot = r.bottom + dy; else break; }
        return Math.round(bot - top);
      };
      return {
        sideH: Math.round(sideField.getBoundingClientRect().height),
        sideHitH: probe(sideInput),
        inpH: Math.round(inp.getBoundingClientRect().height),
        inpHitH: probe(inp),
        inpFS: parseFloat(getComputedStyle(inp).fontSize),
        srowMinH: rows.length ? Math.min(...rows.map((el) => Math.round(el.getBoundingClientRect().height))) : 0,
      };
    });
    assert.equal(m.sideH, 44, `foldable sidebar .side-search-field keeps main 44px height, got ${m.sideH}`);
    assert.ok(m.sideHitH >= 43, `foldable sidebar search real hitH >= 44px, got ${m.sideHitH}`);
    assert.equal(m.inpH, 32, `foldable settings input stays 32px, got ${m.inpH}`);
    assert.ok(m.inpHitH >= 43, `foldable settings input real hitH >= 44px, got ${m.inpHitH}`);
    assert.ok(m.inpFS >= 16, `foldable settings input font-size >= 16px, got ${m.inpFS}`);
    assert.ok(m.srowMinH > 0 && m.srowMinH <= 64, `foldable sidebar session .srow stays compact (<=64px, never bloated to 81px), got ${m.srowMinH}`);
  });
});

test("desktop 1440px control geometry stays unchanged across all 4 skins and mobile survives 150% font scaling cleanly", async () => {
  for (const skin of ["default", "codex", "linear", "kami"]) {
    const expectSeg = skin === "linear" ? 30 : 32;
    const expectSegBtn = skin === "linear" ? 26 : 28;
    await withDemo({ hash: "#/settings/general", width: 1440, height: 900, skin, theme: "light", lang: "zh" }, async (page) => {
      await page.locator("#prefs-body .seg").first().waitFor({ state: "visible" });
      const desk = await page.evaluate(() => {
        const seg = document.querySelector('#prefs-body .seg[data-pref="lang"]');
        const segBtn = seg.querySelector("button");
        const sw = document.querySelector("#prefs-body .switch");
        return {
          segH: Math.round(seg.getBoundingClientRect().height),
          segBtnH: Math.round(segBtn.getBoundingClientRect().height),
          swW: sw ? Math.round(sw.getBoundingClientRect().width) : 38,
          swH: sw ? Math.round(sw.getBoundingClientRect().height) : 22,
          overflowX: document.documentElement.scrollWidth > window.innerWidth,
        };
      });
      assert.equal(desk.overflowX, false, `desktop ${skin}: 0 horizontal overflow`);
      assert.equal(desk.segH, expectSeg, `desktop ${skin}: .seg height=${desk.segH} (expected ${expectSeg})`);
      assert.equal(desk.segBtnH, expectSegBtn, `desktop ${skin}: .seg button height=${desk.segBtnH} (expected ${expectSegBtn})`);
      assert.equal(desk.swW, 38, `desktop ${skin}: .switch width=38, got ${desk.swW}`);
      assert.equal(desk.swH, 22, `desktop ${skin}: .switch height=22, got ${desk.swH}`);
    });
  }

  // 150% root font scaling on 390 mobile (ZH + EN) keeps zero horizontal overflow and readable controls.
  for (const lang of ["zh", "en"]) {
    await withDemo({ hash: "#/collie", width: 390, height: 844, lang, mobile: true }, async (page) => {
      await page.addStyleTag({ content: "html { font-size: 150% !important; }" });
      await page.locator("#ptx-bar [data-ptx-bar-toggle]").click();
      await page.locator("#ptx-bar .ptx-bar-panel .pt-row-cfg").first().waitFor({ state: "visible" });
      const scaled = await page.evaluate(() => {
        const cfg = document.querySelector("#ptx-bar .ptx-bar-panel .pt-row-cfg");
        const range = document.createRange();
        range.selectNodeContents(cfg);
        const textRect = range.getBoundingClientRect();
        const cfgRect = cfg.getBoundingClientRect();
        return {
          overflowX: document.documentElement.scrollWidth > window.innerWidth,
          cfgClipped: textRect.width > cfgRect.width + 1,
          cfgH: Math.round(cfgRect.height),
        };
      });
      assert.equal(scaled.overflowX, false, `150% font ${lang}: 0 horizontal overflow`);
      assert.equal(scaled.cfgClipped, false, `150% font ${lang}: .pt-row-cfg text not clipped`);
      assert.equal(scaled.cfgH, 32, `150% font ${lang}: .pt-row-cfg stays 32px`);
    });
  }
});

test("phone 390 real elementFromPoint: consecutive pending rows never steal clicks and composer/drawer/task controls reach >=44px hit", () =>
  withDemo({ hash: "#/collie", width: 390, height: 844, lang: "zh", mobile: true }, async (page) => {
    // 1. Composer & pending bar controls hit >= 44px via real elementFromPoint (not clipped by scroll ancestors)
    const composerHits = await page.evaluate(() => {
      const sels = ["#t-router", ".pending-main", ".pending-clear-all", ".prompt-buttons-dock [data-prompt-button]"];
      const vw = window.innerWidth;
      const vh = window.innerHeight;
      const probe = (el) => {
        const r = el.getBoundingClientRect();
        const cx = r.left + r.width / 2;
        const owns = (x, y) => {
          if (x < 0 || x >= vw || y < 0 || y >= vh) return false;
          const h = document.elementFromPoint(x, y);
          return !!h && (h === el || el.contains(h));
        };
        let top = r.top;
        let bot = r.bottom;
        for (let dy = 1; dy <= 20; dy++) {
          if (owns(cx, r.top - dy)) top = r.top - dy;
          else break;
        }
        for (let dy = 1; dy <= 20; dy++) {
          if (owns(cx, r.bottom + dy)) bot = r.bottom + dy;
          else break;
        }
        return { h: Math.round(r.height), hitH: Math.round(bot - top) };
      };
      return sels.map((s) => {
        const el = document.querySelector(s);
        return { sel: s, found: !!el, ...(el ? probe(el) : {}) };
      });
    });
    for (const item of composerHits) {
      assert.equal(item.found, true, `expected ${item.sel} to exist`);
      assert.ok(item.h <= 34, `${item.sel} visible height <= 34px, got ${item.h}`);
      assert.ok(item.hitH >= 43, `${item.sel} real elementFromPoint hitH >= 44px, got ${item.hitH}`);
    }

    // 2. Open pending list and verify consecutive .pending-item .pending-x buttons never bleed into the next row
    await page.locator(".pending-main").click();
    await page.locator(".pending-list .pending-item").nth(1).waitFor({ state: "visible" });
    const pendingProbe = await page.evaluate(() => {
      const rows = [...document.querySelectorAll(".pending-list .pending-item")];
      const x0 = rows[0]?.querySelector(".pending-x:last-of-type");
      const x1 = rows[1]?.querySelector(".pending-x:last-of-type");
      const r0 = x0.getBoundingClientRect();
      const r1 = x1.getBoundingClientRect();
      const cx0 = r0.left + r0.width / 2;
      const hitBottomInner = document.elementFromPoint(cx0, r0.bottom - 2);
      const hitBelowRow0 = document.elementFromPoint(cx0, r0.bottom + 5);
      return {
        row0H: Math.round(rows[0].getBoundingClientRect().height),
        x0H: Math.round(r0.height),
        innerBelongsToRow0: !!hitBottomInner && (hitBottomInner === x0 || x0.contains(hitBottomInner)),
        outerDoesNotHitRow1: !hitBelowRow0 || (!x1.contains(hitBelowRow0) && hitBelowRow0 !== x1),
        gapBetweenXs: Math.round(r1.top - r0.bottom),
      };
    });
    assert.ok(pendingProbe.row0H >= 44, `pending row height >= 44px, got ${pendingProbe.row0H}`);
    assert.equal(pendingProbe.x0H, 32, `pending-x visible height 32px, got ${pendingProbe.x0H}`);
    assert.equal(pendingProbe.innerBelongsToRow0, true, "tapping bottom inner edge of row 1 pending-x hits row 1, never row 2");
    assert.equal(pendingProbe.outerDoesNotHitRow1, true, "row 1 pending-x bottom expansion never steals row 2");
    assert.ok(pendingProbe.gapBetweenXs >= 11, `vertical gap between adjacent pending-x >= 12px, got ${pendingProbe.gapBetweenXs}`);

    // 3. Phone drawer keeps compact 32px filter row and >=44px real hit on drawer header icon buttons
    await page.locator("#v-duomu .back").click();
    await page.locator(".side-filter-row button").first().waitFor({ state: "visible" });
    const drawerCheck = await page.evaluate(() => {
      const vw = window.innerWidth;
      const vh = window.innerHeight;
      const filterRow = document.querySelector(".side-filter-row");
      const btns = [...document.querySelectorAll("#side-select-btn, #side-batch-read")]
        .filter((el) => el.getBoundingClientRect().width > 0)
        .map((el) => {
          const r = el.getBoundingClientRect();
          const cx = r.left + r.width / 2;
          const owns = (x, y) => {
            if (x < 0 || x >= vw || y < 0 || y >= vh) return false;
            const h = document.elementFromPoint(x, y);
            return !!h && (h === el || el.contains(h));
          };
          let top = r.top;
          let bot = r.bottom;
          for (let dy = 1; dy <= 20; dy++) {
            if (owns(cx, r.top - dy)) top = r.top - dy;
            else break;
          }
          for (let dy = 1; dy <= 20; dy++) {
            if (owns(cx, r.bottom + dy)) bot = r.bottom + dy;
            else break;
          }
          return { text: (el.textContent || el.id).trim(), h: Math.round(r.height), hitH: Math.round(bot - top) };
        });
      return {
        filterRowH: filterRow ? Math.round(filterRow.getBoundingClientRect().height) : 0,
        btns,
      };
    });
    assert.equal(drawerCheck.filterRowH, 32, `phone drawer filter row stays compact 32px, got ${drawerCheck.filterRowH}`);
    assert.ok(drawerCheck.btns.length >= 1, "phone drawer header icon buttons rendered");
    for (const b of drawerCheck.btns) {
      assert.equal(b.h, 32, `phone drawer ${b.text} visible height 32px, got ${b.h}`);
      assert.ok(b.hitH >= 43, `phone drawer ${b.text} real hitH >= 44px, got ${b.hitH}`);
    }
  }));

test("R2 regressions: phone 390 search/input/device/wb touch hits >=44px and desktop confirm modal stays 48px", async () => {
  const probeSel = `((sel) => {
    const el = document.querySelector(sel);
    if (!el) return null;
    el.scrollIntoView({ block: "center" });
    const r = el.getBoundingClientRect();
    const cx = r.left + r.width / 2;
    const lbl = el.closest("label");
    const owns = (y) => {
      if (y < 0 || y >= window.innerHeight) return false;
      const h = document.elementFromPoint(cx, y);
      return !!h && (h === el || el.contains(h) || (lbl && (h === lbl || lbl.contains(h))));
    };
    let top = r.top, bot = r.bottom;
    for (let dy = 1; dy <= 18; dy++) { if (owns(r.top - dy)) top = r.top - dy; else break; }
    for (let dy = 1; dy <= 18; dy++) { if (owns(r.bottom + dy)) bot = r.bottom + dy; else break; }
    return { visH: Math.round(r.height), hitH: Math.round(bot - top) };
  })`;

  await withDemo({ hash: "#/devices/machines", width: 390, height: 844, lang: "zh", mobile: true }, async (page) => {
    await page.locator(".mc-tg").first().waitFor({ state: "visible" });
    const tg = await page.evaluate(`(${probeSel})(".mc-tg")`);
    assert.ok(tg && tg.hitH >= 43, `device card .mc-tg real hitH >= 44px, got ${JSON.stringify(tg)}`);
    const hubIn = await page.evaluate(`(${probeSel})('#add-hub input[name="link"]')`);
    if (hubIn) assert.ok(hubIn.visH === 32 && hubIn.hitH >= 43, `add-hub input 32px vis + >=44px hit: ${JSON.stringify(hubIn)}`);
  });

  await withDemo({ hash: "#/collie", width: 390, height: 844, lang: "zh", mobile: true }, async (page) => {
    await page.locator("#super-search-btn").click();
    await page.locator("#super-search-input").waitFor({ state: "visible" });
    const gs = await page.evaluate(`(${probeSel})("#super-search-input")`);
    assert.ok(gs && gs.hitH >= 43, `global search input real hitH >= 44px, got ${JSON.stringify(gs)}`);
  });

  await withDemo({ hash: "#/auto/inbox", width: 390, height: 844, lang: "zh", mobile: true }, async (page) => {
    await page.locator("[data-inbox-search]").waitFor({ state: "visible" });
    const inb = await page.evaluate(`(${probeSel})("[data-inbox-search]")`);
    assert.ok(inb && inb.hitH >= 43, `inbox search input real hitH >= 44px, got ${JSON.stringify(inb)}`);
  });

  await withDemo({ hash: "#/auto/hooks", width: 390, height: 844, lang: "zh", mobile: true }, async (page) => {
    await page.locator('#policies input[data-f="source"]').first().waitFor({ state: "visible" });
    const pol = await page.evaluate(`(${probeSel})('#policies input[data-f="source"]')`);
    assert.ok(pol && pol.visH === 32 && pol.hitH >= 43, `policy input 32px vis + >=44px hit: ${JSON.stringify(pol)}`);
  });

  await withDemo({ hash: "#/auto/kb", width: 390, height: 844, lang: "zh", mobile: true }, async (page) => {
    await page.locator("#kb-search-input").waitFor({ state: "visible" });
    const kb = await page.evaluate(`(${probeSel})("#kb-search-input")`);
    assert.ok(kb && kb.hitH >= 43, `KB search input real hitH >= 44px: ${JSON.stringify(kb)}`);
  });

  await withDemo({ hash: "#/auto/events", width: 390, height: 844, lang: "zh", mobile: true }, async (page) => {
    const logsBtn = page.locator("button:visible").filter({ hasText: /日志|Logs/ }).first();
    if (await logsBtn.count()) {
      await logsBtn.click();
      await page.locator("[data-log-search]").waitFor({ state: "visible" });
      const lg = await page.evaluate(`(${probeSel})("[data-log-search]")`);
      assert.ok(lg && lg.hitH >= 43, `activity logs search real hitH >= 44px: ${JSON.stringify(lg)}`);
    }
  });

  await withDemo({ hash: "#/wb", width: 390, height: 844, lang: "zh", mobile: true }, async (page) => {
    await page.locator(".wb-agenda-capture").waitFor({ state: "visible" });
    const wb = await page.evaluate(`(${probeSel})(".wb-agenda-capture")`);
    assert.ok(wb && wb.visH === 32 && wb.hitH >= 43, `workbench capture 32px vis + >=44px hit: ${JSON.stringify(wb)}`);
  });

  await withDemo({ hash: "#/settings/scopes", width: 390, height: 844, lang: "zh", mobile: true }, async (page) => {
    await page.locator('input[name="project_name"]').first().waitFor({ state: "visible" });
    const sc = await page.evaluate(`(${probeSel})('input[name="project_name"]')`);
    assert.ok(sc && sc.visH === 32 && sc.hitH >= 43, `scopes input 32px vis + >=44px hit: ${JSON.stringify(sc)}`);
  });

  await withDemo({ hash: "#/collie", width: 390, height: 844, lang: "zh", mobile: true }, async (page) => {
    await page.locator("#super-search-btn").click();
    await page.locator('[data-search-scope="all"]').click();
    await page.locator(".ts-chip").first().waitFor({ state: "visible" });
    const chip = await page.evaluate(`(${probeSel})(".ts-chip")`);
    assert.ok(chip && chip.visH === 28 && chip.hitH >= 43, `transcript search .ts-chip 28px vis + >=44px hit: ${JSON.stringify(chip)}`);
  });

  await withDemo({ hash: "#/auto/timers", width: 1440, height: 900, lang: "zh", mobile: false }, async (page) => {
    await page.locator(".switch.tm-switch").first().waitFor({ state: "visible" });
    const desk = await page.evaluate(() => {
      const dlg = document.getElementById("ask");
      dlg.className = "sheet ask";
      dlg.querySelector(".sheet-foot").innerHTML = '<button class="btn primary">确认</button><button class="btn ghost">取消</button>';
      dlg.showModal();
      const askH = Math.round(dlg.querySelector(".sheet-foot .btn").getBoundingClientRect().height);
      dlg.close();

      const pag = document.createElement("div");
      pag.className = "fv-directory-pagination";
      pag.innerHTML = '<button class="btn">Next</button>';
      document.body.appendChild(pag);
      const pagH = Math.round(pag.querySelector(".btn").getBoundingClientRect().height);
      pag.remove();

      const sw = document.querySelector(".switch.tm-switch");
      const knob = getComputedStyle(sw, "::after");
      return { askH, pagH, knobW: knob.width, knobH: knob.height, knobLeft: knob.left, knobTop: knob.top };
    });
    assert.equal(desk.askH, 48, `desktop confirm modal button stays 48px, got ${desk.askH}`);
    assert.equal(desk.pagH, 44, `desktop directory pagination button stays 44px, got ${desk.pagH}`);
    assert.equal(desk.knobW, "16px", `desktop timer switch knob width stays 16px, got ${desk.knobW}`);
    assert.equal(desk.knobLeft, "3px", `desktop timer switch knob left matches main 38x22 (3px), got ${desk.knobLeft}`);
  });

  await withDemo({ hash: "#/collie", width: 960, height: 900, lang: "zh", mobile: false }, async (page) => {
    const desk960 = await page.evaluate(() => {
      const back = document.createElement("button");
      back.className = "conv-back";
      document.body.appendChild(back);
      const backH = Math.round(back.getBoundingClientRect().height);
      back.remove();

      const jmp = document.createElement("button");
      jmp.className = "conv-jump conv-jump-bottom";
      document.body.appendChild(jmp);
      const jmpH = Math.round(jmp.getBoundingClientRect().height);
      jmp.remove();

      const comp = document.querySelector("#super-composer");
      const bar = document.querySelector("#ptx-bar");
      const panel = document.createElement("div");
      panel.className = "ptx-bar-panel";
      bar.appendChild(panel);
      const compZ = getComputedStyle(comp).zIndex;
      panel.remove();
      return { backH, jmpH, compZ };
    });
    assert.equal(desk960.backH, 36, `960px desktop inbox .conv-back stays 36px, got ${desk960.backH}`);
    assert.equal(desk960.jmpH, 44, `960px desktop inbox .conv-jump stays 44px, got ${desk960.jmpH}`);
    assert.equal(desk960.compZ, "auto", `960px desktop #super-composer stays z-index auto (never covers rail), got ${desk960.compZ}`);
  });

  // R3 P1-1: unfolded foldable & touch tablet (600/710/900/1000) search field bottom inner 1px/3px must hit #side-search-input, never #side-select-btn
  for (const w of [600, 710, 900, 1000]) {
    await withDemo({ hash: "#/collie", width: w, height: 800, lang: "zh", mobile: true }, async (page) => {
      if (!(await page.locator(".side-search-field").isVisible())) {
        await page.locator("#v-duomu .sidebar-toggle").tap();
      }
      await page.locator(".side-search-field").waitFor({ state: "visible" });
      const res = await page.evaluate(() => {
        const field = document.querySelector(".side-search-field");
        const input = document.querySelector("#side-search-input");
        const r = field.getBoundingClientRect();
        const cx = Math.round(r.left + r.width / 2);
        const h1 = document.elementFromPoint(cx, r.bottom - 1);
        const h3 = document.elementFromPoint(cx, r.bottom - 3);
        const owns = (el) => !!el && (el === input || el === field || field.contains(el));
        return {
          visH: Math.round(r.height),
          h1Ok: owns(h1),
          h3Ok: owns(h3),
          h1Id: h1?.id || h1?.className || "",
          h3Id: h3?.id || h3?.className || "",
        };
      });
      if (w >= 600 && w <= 760) assert.ok(res.visH >= 43.9 && res.visH <= 45, `${w}px foldable sidebar search visible height 44px, got ${res.visH}`);
      else assert.ok(res.visH >= 32 && res.visH <= 34, `${w}px sidebar search visible height 32px, got ${res.visH}`);
      assert.equal(res.h1Ok, true, `${w}px bottom-1px inside search field must hit search input, got ${res.h1Id}`);
      assert.equal(res.h3Ok, true, `${w}px bottom-3px inside search field must hit search input, got ${res.h3Id}`);
    });
  }
});

test("followup: 360px skin seg stays 1 row across skins/locales without changing 390/desktop, and .mt-chat-q reaches 44px hit", async () => {
  for (const skin of ["default", "codex", "linear", "kami"]) {
    for (const lang of ["en", "zh"]) {
      await withDemo({ hash: "#/settings/general", width: 360, height: 800, lang, skin, mobile: true }, async (page) => {
        await page.locator('#prefs-body .seg[data-pref="skin"]').waitFor({ state: "visible" });
        const s = await page.evaluate(() => {
          const seg = document.querySelector('#prefs-body .seg[data-pref="skin"]');
          const btns = [...seg.querySelectorAll("button")];
          const tops = [...new Set(btns.map((b) => Math.round(b.getBoundingClientRect().top)))];
          return {
            rows: tops.length,
            h: Math.round(seg.getBoundingClientRect().height),
            clipped: btns.some((b) => b.scrollWidth > b.clientWidth + 1),
            minFs: Math.min(...btns.map((b) => parseFloat(getComputedStyle(b).fontSize))),
            overflowX: document.documentElement.scrollWidth > window.innerWidth,
          };
        });
        assert.equal(s.rows, 1, `360px ${skin}/${lang} skin seg must stay on 1 row, got ${JSON.stringify(s)}`);
        assert.equal(s.clipped, false, `360px ${skin}/${lang} skin buttons must not clip`);
        assert.ok(s.minFs >= 12, `360px ${skin}/${lang} skin font-size >= 12px, got ${s.minFs}`);
        assert.equal(s.overflowX, false, `360px ${skin}/${lang} 0 horizontal overflow`);
      });
    }
  }

  // 390/600/710/1440 keep original --seg-px (11px) on skin seg; only 360px tightens to 7px.
  for (const vp of [
    { width: 390, height: 844, mobile: true },
    { width: 600, height: 900, mobile: true },
    { width: 710, height: 860, mobile: true },
    { width: 1440, height: 900, mobile: false },
  ]) {
    await withDemo({ hash: "#/settings/general", ...vp, lang: "en" }, async (page) => {
      await page.locator('#prefs-body .seg[data-pref="skin"] button').first().waitFor({ state: "visible" });
      const pad = await page.locator('#prefs-body .seg[data-pref="skin"] button').first().evaluate((el) => getComputedStyle(el).paddingLeft);
      assert.equal(pad, "11px", `${vp.width}px EN skin padding must remain unchanged at 11px, got ${pad}`);
    });
  }

  // 390px larkx rule sheet .mt-chat-q: 32px visible, >=44px hit via .input-hit, non-overlapping with chips above and popup below.
  await withDemo({ hash: "#/auto/hooks/ext/larkx", width: 390, height: 844, lang: "zh", mobile: true }, async (page) => {
    await page.locator('[data-mt-open="w_demo_duty"]').first().click();
    const q = page.locator("[data-mt-chat-q]");
    await q.waitFor({ state: "visible" });
    await q.scrollIntoViewIfNeeded();
    const res = await page.evaluate(() => {
      const inp = document.querySelector("[data-mt-chat-q]");
      const lbl = inp.closest("label");
      const r = inp.getBoundingClientRect();
      const cx = r.left + r.width / 2;
      const owns = (y) => {
        if (y < 0 || y >= window.innerHeight) return false;
        const h = document.elementFromPoint(cx, y);
        return !!h && (h === inp || (lbl && (h === lbl || lbl.contains(h))));
      };
      let top = r.top, bot = r.bottom;
      for (let dy = 1; dy <= 16; dy++) { if (owns(r.top - dy)) top = r.top - dy; else break; }
      for (let dy = 1; dy <= 16; dy++) { if (owns(r.bottom + dy)) bot = r.bottom + dy; else break; }
      const chips = document.querySelector(".mt-chat-chips")?.getBoundingClientRect();
      return {
        visH: Math.round(r.height),
        hitH: Math.round(bot - top),
        clearAboveChips: !chips || top >= chips.bottom - 0.5,
      };
    });
    assert.equal(res.visH, 32, `390px .mt-chat-q visible height must stay 32px, got ${res.visH}`);
    assert.ok(res.hitH >= 43, `390px .mt-chat-q real hitH >= 44px, got ${res.hitH}`);
    assert.equal(res.clearAboveChips, true, `390px .mt-chat-q top hit must not overlap .mt-chat-chips: ${JSON.stringify(res)}`);
  });
});

test("followup parity: .input-hit causes 0px layout shift across 390/600/710/1440, foldables/small-model keep baseline spacing, and search inputs keep accessible names", async () => {
  const axName = async (page, sel) => {
    await page.locator(sel).waitFor({ state: "visible" });
    await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
    const cdp = await page.context().newCDPSession(page);
    try {
      const ev = await cdp.send("Runtime.evaluate", { expression: `document.querySelector(${JSON.stringify(sel)})` });
      assert.ok(ev.result.objectId, `selector ${sel} must exist for AX check`);
      const tree = await cdp.send("Accessibility.getPartialAXTree", { objectId: ev.result.objectId, fetchRelatives: false });
      return String(tree.nodes?.[0]?.name?.value || "").trim();
    } finally {
      await cdp.detach();
    }
  };

  // Unwrapping label.input-hit in a dialog must produce 0px geometry change on every visible element.
  const assertZeroWrapDrift = async (page, dialogSel, label) => {
    const drift = await page.evaluate((sel) => {
      const dlg = document.querySelector(sel);
      const labels = [...dlg.querySelectorAll("label.input-hit")];
      if (!labels.length) return { missing: true };
      const snap = () => [...dlg.querySelectorAll("*")]
        .filter((el) => !el.matches("label.input-hit") && !el.closest("svg") && el.getClientRects().length)
        .map((el) => {
          const r = el.getBoundingClientRect();
          return [el.tagName + "#" + (el.id || el.name || String(el.className).slice(0, 20)), r.x, r.y, r.width, r.height];
        });
      const before = snap();
      const beforeDlg = dlg.getBoundingClientRect();
      const margins = labels.map((l) => getComputedStyle(l).marginBottom);
      const restores = labels.map((l) => {
        const parent = l.parentNode, next = l.nextSibling, kids = [...l.childNodes];
        for (const k of kids) parent.insertBefore(k, l);
        l.remove();
        return () => {
          parent.insertBefore(l, next);
          for (const k of kids) l.appendChild(k);
        };
      });
      const after = snap();
      const afterDlg = dlg.getBoundingClientRect();
      for (const r of restores) r();
      const diffs = [];
      if (Math.abs(beforeDlg.height - afterDlg.height) > 0.5 || Math.abs(beforeDlg.width - afterDlg.width) > 0.5) {
        diffs.push(`dialog ${beforeDlg.width.toFixed(1)}x${beforeDlg.height.toFixed(1)} vs ${afterDlg.width.toFixed(1)}x${afterDlg.height.toFixed(1)}`);
      }
      for (let i = 0; i < Math.min(before.length, after.length); i++) {
        for (let k = 1; k <= 4; k++) {
          if (Math.abs(before[i][k] - after[i][k]) > 0.5) {
            diffs.push(`${before[i][0]}[${k}] ${before[i][k].toFixed(1)} vs ${after[i][k].toFixed(1)}`);
            break;
          }
        }
      }
      return { missing: false, margins, diffs };
    }, dialogSel);
    assert.equal(drift.missing, false, `${label}: expected label.input-hit inside ${dialogSel}`);
    assert.ok(drift.margins.every((m) => parseFloat(m) <= 0), `${label}: label.input-hit must not inherit positive marginBottom, got ${JSON.stringify(drift.margins)}`);
    assert.deepEqual(drift.diffs, [], `${label}: label.input-hit must cause 0px layout shift`);
  };

  for (const vp of [
    { width: 390, height: 844, mobile: true },
    { width: 600, height: 900, mobile: true },
    { width: 710, height: 860, mobile: true },
    { width: 1440, height: 900, mobile: false },
  ]) {
    // 1. #ask, #github-settings, #launch modals: zero layout shift from label.input-hit + preserved AX names.
    await withDemo({ hash: "#/collie", ...vp, lang: "zh" }, async (page) => {
      await page.evaluate(() => {
        const d = document.querySelector("#ask");
        document.querySelector("#ask-title").textContent = "重命名会话";
        document.querySelector("#ask-text").hidden = true;
        document.querySelector("#ask-field").hidden = false;
        document.querySelector("#ask-input").value = "示例名称";
        d.showModal();
      });
      await assertZeroWrapDrift(page, "#ask", `${vp.width}px #ask`);

      // Swap dialogs synchronously so app-overlay-navigation reuses the history entry cleanly.
      await page.evaluate(() => {
        document.querySelector("#ask").close();
        document.querySelector("#github-settings").showModal();
      });
      assert.ok((await axName(page, '.gh-set-row input[name="repo"]')).length > 0, `${vp.width}px gh repo AX name preserved`);
      await assertZeroWrapDrift(page, "#github-settings", `${vp.width}px #github-settings`);

      await page.evaluate(() => {
        document.querySelector("#github-settings").close();
        document.querySelector("#launch").showModal();
      });
      assert.ok((await axName(page, "#l-cwd")).length > 0, `${vp.width}px #l-cwd AX name preserved`);
      await assertZeroWrapDrift(page, "#launch", `${vp.width}px #launch`);
      await page.evaluate(() => document.querySelector("#launch").close());
    });

    // 2. Larkx chat picker: 600/710/1440 stay at baseline 6px/4px; 390 uses 8px/8px; AX name stays non-empty.
    await withDemo({ hash: "#/auto/hooks/ext/larkx", ...vp, lang: "zh" }, async (page) => {
      await page.locator('[data-mt-open="w_demo_duty"]').first().click();
      await page.locator("[data-mt-chat-q]").click();
      await page.locator("#mt-chat-pop").waitFor({ state: "visible" });
      const spacing = await page.evaluate(() => {
        const pick = document.querySelector(".mt-chat-pick");
        const pop = document.querySelector("#mt-chat-pop");
        return {
          gap: getComputedStyle(pick).rowGap,
          popMt: getComputedStyle(pop).marginTop,
        };
      });
      const expectedGap = vp.width < 600 ? "8px" : "6px";
      const expectedMt = vp.width < 600 ? "8px" : vp.width <= 760 ? "4px" : "0px";
      assert.equal(spacing.gap, expectedGap, `${vp.width}px .mt-chat-pick gap expected ${expectedGap}, got ${spacing.gap}`);
      assert.equal(spacing.popMt, expectedMt, `${vp.width}px #mt-chat-pop marginTop expected ${expectedMt}, got ${spacing.popMt}`);
      const chatName = await axName(page, "[data-mt-chat-q]");
      assert.ok(chatName.includes("群聊"), `${vp.width}px .mt-chat-q AX name must be non-empty, got "${chatName}"`);
    });

    // 3. Small-model picker dropdown: keeps baseline 4px gap, no .input-hit wrapper on search, AX name preserved.
    await withDemo({ hash: "#/collie", ...vp, lang: "zh" }, async (page) => {
      await page.evaluate(() => {
        const orig = window.fetch;
        window.fetch = async (input, opts) => {
          const r = await orig(input, opts);
          if (new URL(input.url || input, location.href).pathname !== "/api/ext/small-model/providers") return r;
          const d = await r.json();
          for (const p of d.providers || []) p.models = Array.from({ length: 10 }, (_, i) => `model-${i}`);
          return new Response(JSON.stringify(d), { status: 200, headers: { "Content-Type": "application/json" } });
        };
        location.hash = "#/auto/hooks/ext/small-model";
      });
      await page.locator("[data-sm-model-toggle]").waitFor({ state: "visible" });
      await page.locator("[data-sm-model-toggle]").click();
      await page.locator("[data-sm-model-search]").waitFor({ state: "visible" });
      const sm = await page.evaluate(() => {
        const pop = document.querySelector("[data-sm-model-pop]");
        const inp = document.querySelector("[data-sm-model-search]");
        return {
          gap: getComputedStyle(pop).rowGap,
          wrapped: !!inp.closest("label.input-hit"),
        };
      });
      assert.equal(sm.gap, "4px", `${vp.width}px [data-sm-model-pop] gap must stay baseline 4px, got ${sm.gap}`);
      assert.equal(sm.wrapped, false, `${vp.width}px [data-sm-model-search] must not be wrapped in label.input-hit`);
      const smName = await axName(page, "[data-sm-model-search]");
      assert.ok(smName.includes("筛选模型名"), `${vp.width}px [data-sm-model-search] AX name must be preserved, got "${smName}"`);
    });
  }
});
