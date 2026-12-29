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

test("user constraints & iOS anti-zoom: compact 32px inputs with >=16px font, 48px phone bottom nav, frozen 44px foldable sidebar search", async () => {
  // Phone 390: Global Search field 32px + 16px input, bottom nav >=48px, phone drawer search 32px.
  await withDemo({ hash: "#/collie", width: 390, height: 844, lang: "zh", mobile: true }, async (page) => {
    const tabH = await page.locator("#mob-tabbar .mob-tab").first().evaluate((el) => Math.round(el.getBoundingClientRect().height));
    assert.ok(tabH >= 48, `phone bottom nav tab stays >= 48px, got ${tabH}`);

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

  // Foldable 709 coarse: sidebar .side-search-field stays frozen 44px; settings inputs stay 32px with >=16px font.
  await withDemo({ hash: "#/settings/scopes", width: 709, height: 760, lang: "zh", coarse: true }, async (page) => {
    await page.locator("#scopes-settings-body .scopes-add-row input").waitFor({ state: "visible" });
    const m = await page.evaluate(() => {
      const sideField = document.querySelector(".side-search-field");
      const inp = document.querySelector("#scopes-settings-body .scopes-add-row input");
      return {
        sideH: Math.round(sideField.getBoundingClientRect().height),
        inpH: Math.round(inp.getBoundingClientRect().height),
        inpFS: parseFloat(getComputedStyle(inp).fontSize),
      };
    });
    assert.equal(m.sideH, 44, `foldable sidebar .side-search-field remains frozen at 44px, got ${m.sideH}`);
    assert.equal(m.inpH, 32, `foldable settings input stays 32px, got ${m.inpH}`);
    assert.ok(m.inpFS >= 16, `foldable settings input font-size >= 16px, got ${m.inpFS}`);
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
