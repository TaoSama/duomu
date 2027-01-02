// Headless Chromium E2E regression for Option A directory quick-create
// ([+] [···] on sidebar project rows + prefilled #launch + native More menu):
// covers desktop 1440, foldable 720, mobile 390, light/dark themes, flat
// shadowless icon audit, zh/en instant switching with 0 CJK leakage in EN,
// status-view hiding, launching Agent/Shell with prefilled cwd/machine,
// pin/unpin, native archive confirm dialog, keyboard navigation, and 0 errors.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { appStarted, installDemoRoute } from "./activity-log-browser-harness.mjs";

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

async function withPage({ width, height, mobile = false, lang = "zh", theme = "light" }, run) {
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
  const errors = [];
  const consoleErrors = [];
  try {
    await context.route("**/*", (route) => route.abort());
    await installDemoRoute(context);
    await context.addInitScript(({ th, lg }) => {
      localStorage.setItem("duomu.theme", JSON.stringify(th));
      localStorage.removeItem("duomu.skin");
      localStorage.setItem("duomu.lang", JSON.stringify(lg));
      localStorage.removeItem("duomu.sideProjects");
      localStorage.removeItem("duomu.sideView");
      localStorage.removeItem("duomu.sideOnly");
      localStorage.removeItem("duomu.sideFold");
    }, { th: theme, lg: lang });
    const page = await context.newPage();
    page.setDefaultTimeout(5000);
    page.on("pageerror", (err) => errors.push(err.message));
    page.on("console", (msg) => {
      if (msg.type() !== "error") return;
      // Demo showcase thumbnails live under docs/img/ rather than docs/demo/img/.
      if (msg.location()?.url?.includes("/img/")) return;
      consoleErrors.push(msg.text());
    });
    await page.goto(demo + "#/", { waitUntil: "load" });
    await appStarted(page);
    if (mobile && width >= 600 && width <= 1000 && await page.locator("#app.sidebar-collapsed").count()) {
      await page.locator(".sidebar-toggle").click();
      await page.locator("#app:not(.sidebar-collapsed)").waitFor({ state: "attached" });
    }
    await page.waitForSelector("#side-groups .group.proj .proj-act-btn[data-proj-more]");
    await page.evaluate(() => {
      document.querySelector(".demo-badge")?.remove();
      window.__launchRequests = [];
      const orig = window.fetch;
      window.fetch = async (input, init) => {
        const url = String(input?.url || input);
        const cleanPath = url.replace(/^.*?\/api\//, "/api/").split(/[?#]/)[0];
        const method = (init?.method || "GET").toUpperCase();
        if ((cleanPath === "/api/agents" || cleanPath === "/api/agents/launch") && method === "POST") {
          try { window.__launchRequests.push(JSON.parse(String(init?.body || "{}"))); } catch {}
        }
        return orig(input, init);
      };
    });
    await run(page);
    assert.deepEqual(errors, [], "zero page errors");
    assert.deepEqual(consoleErrors, [], "zero console errors");
  } finally {
    await context.close();
  }
}

async function auditFlatIconButtons(page, label) {
  const res = await page.evaluate(() => {
    const selectors = [
      "#new-btn",
      ".side-search-row > .icon-btn",
      ".side-foot .icon-btn",
      "#side-groups .proj-act-btn",
    ];
    const items = [];
    for (const sel of selectors) {
      for (const el of document.querySelectorAll(sel)) {
        if (!el.checkVisibility()) continue;
        const cs = getComputedStyle(el);
        const before = getComputedStyle(el, "::before");
        const r = el.getBoundingClientRect();
        const after = getComputedStyle(el, "::after");
        const hasAfter = after.content && after.content !== "none" && after.position === "absolute";
        items.push({
          sel,
          cls: el.className,
          bg: cs.backgroundColor,
          shadow: cs.boxShadow,
          border: cs.borderTopWidth,
          opacity: cs.opacity,
          filter: cs.filter,
          beforeContent: before.content,
          beforeBg: before.backgroundColor,
          w: Math.round(r.width),
          h: Math.round(r.height),
          hitW: Math.round(Math.max(r.width, hasAfter ? (parseFloat(after.width) || 0) : 0)),
          hitH: Math.round(Math.max(r.height, hasAfter ? (parseFloat(after.height) || 0) : 0)),
        });
      }
    }
    return items;
  });
  assert.ok(res.length >= 6, `${label}: audited visible icon buttons (${res.length})`);
  for (const item of res) {
    assert.equal(item.shadow, "none", `${label}: ${item.sel} has zero box-shadow`);
    assert.equal(item.border, "0px", `${label}: ${item.sel} has zero border`);
    assert.equal(item.filter, "none", `${label}: ${item.sel} has zero filter`);
    assert.equal(item.opacity, "1", `${label}: ${item.sel} keeps full opacity`);
    const isActive = /\bon\b/.test(item.cls);
    if (!isActive) {
      assert.equal(item.bg, "rgba(0, 0, 0, 0)", `${label}: ${item.sel} rest background is transparent (${item.bg})`);
    } else {
      // Calm 8% tint, never a solid opaque black/white block.
      assert.doesNotMatch(item.bg, /^rgb\(/, `${label}: active ${item.sel} uses translucent tint, not solid fill (${item.bg})`);
    }
    assert.ok(item.beforeContent === "none" || item.beforeBg === "rgba(0, 0, 0, 0)",
      `${label}: ${item.sel} has no grey ::before backing (${item.beforeContent} / ${item.beforeBg})`);
  }
  return res;
}

test("desktop 1440 (light & dark): flat shadowless [+] [···], prefilled Agent/Shell launch, status hiding, More menu & keyboard", async () => {
  for (const theme of ["light", "dark"]) {
    await withPage({ width: 1440, height: 900, mobile: false, lang: "zh", theme }, async (page) => {
      const audited = await auditFlatIconButtons(page, `1440-${theme}`);
      const projBtns = audited.filter((b) => b.sel === "#side-groups .proj-act-btn");
      assert.ok(projBtns.length >= 4, `1440-${theme}: project rows show [+] and [···]`);
      for (const b of projBtns) {
        assert.equal(b.w, 24, `1440-${theme}: desktop proj-act-btn width is 24px`);
        assert.equal(b.h, 24, `1440-${theme}: desktop proj-act-btn height is 24px`);
      }
      const overflow = await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth);
      assert.equal(overflow, false, `1440-${theme}: zero horizontal overflow`);

      if (theme === "dark") return;

      // Click first project's [+] to open prefilled #launch.
      const firstAdd = page.locator("#side-groups .group.proj .proj-act-btn[data-proj-add]").first();
      const firstKey = await firstAdd.getAttribute("data-proj-add");
      await firstAdd.click();
      await page.locator("#launch[open]").waitFor({ state: "visible" });

      // Audit active [+] button uses calm 8% tint, never solid black block, zero shadow.
      await auditFlatIconButtons(page, "1440-light-dialog-open");

      const launchState = await page.evaluate(() => ({
        noteHidden: document.querySelector("#launch-note").hidden,
        lockedHidden: document.querySelector("#l-locked-dir-field").hidden,
        cwdHidden: document.querySelector("#l-cwd-field").hidden,
        machHidden: document.querySelector("#l-machine-field").hidden,
        dirName: document.querySelector("#l-locked-dir-name").textContent.trim(),
        dirPath: document.querySelector("#l-locked-dir-path").textContent.trim(),
        cwdVal: document.querySelector("#l-cwd").value,
        editText: document.querySelector("#l-locked-dir-edit").textContent.trim(),
        goText: document.querySelector("#launch-go").textContent.trim(),
        goHeight: Math.round(document.querySelector("#launch-go").getBoundingClientRect().height),
      }));
      assert.equal(launchState.noteHidden, true, "dir mode hides generic #launch-note");
      assert.equal(launchState.lockedHidden, false, "dir mode shows locked-dir bar");
      assert.equal(launchState.cwdHidden, true, "dir mode collapses full cwd picker by default");
      assert.equal(launchState.machHidden, true, "dir mode collapses machine picker by default");
      assert.ok(launchState.dirName.length > 0 && launchState.cwdVal.length > 1, "prefilled project name and cwd");
      assert.equal(launchState.editText, "修改");
      assert.equal(launchState.goText, "启动");
      assert.ok(launchState.goHeight >= 32 && launchState.goHeight <= 36, `desktop button height stays compact (${launchState.goHeight}px)`);

      // Toggle 修改 / 收起.
      await page.locator("#l-locked-dir-edit").click();
      assert.equal(await page.locator("#l-cwd-field").isVisible(), true, "clicking 修改 reveals directory field");
      assert.equal(await page.locator("#l-locked-dir-edit").textContent(), "收起");
      await page.locator("#l-locked-dir-edit").click();
      assert.equal(await page.locator("#l-cwd-field").isVisible(), false, "clicking 收起 re-hides directory field");

      // Keyboard: switch kind to shell via Arrow keys, verify Agent fields hide & submit button says 打开.
      await page.locator('#launch input[name="kind"]:checked').focus();
      for (let i = 0; i < 4; i++) {
        const val = await page.evaluate(() => document.querySelector('#launch input[name="kind"]:checked')?.value);
        if (val === "shell") break;
        await page.keyboard.press("ArrowRight");
      }
      const shellCheck = await page.evaluate(() => ({
        val: document.querySelector('#launch input[name="kind"]:checked')?.value,
        agentHidden: [...document.querySelectorAll("#launch .agent-only")].every((el) => el.hidden),
        goText: document.querySelector("#launch-go").textContent.trim(),
      }));
      assert.equal(shellCheck.val, "shell", "ArrowRight reaches shell card");
      assert.equal(shellCheck.agentHidden, true, "shell mode hides agent-only fields");
      assert.equal(shellCheck.goText, "打开", "shell mode updates submit label to 打开");

      // Escape closes #launch and restores focus to triggering [+] button.
      await page.keyboard.press("Escape");
      await page.waitForFunction(() => !document.querySelector("#launch")?.open);
      await page.waitForFunction((k) => document.activeElement?.dataset?.projAdd === k, firstKey);
      const focusedAdd = await page.evaluate(() => document.activeElement?.dataset?.projAdd || "");
      assert.equal(focusedAdd, firstKey, "Escape restores focus to triggering [+] button");

      // Launch a real Agent from directory [+].
      await firstAdd.click();
      await page.locator("#launch[open]").waitFor({ state: "visible" });
      await page.locator('#launch .kind-card:has(input[value="claude"])').click();
      await page.locator("#l-name").fill("dir-agent-test");
      await page.locator("#launch-go").click();
      await page.waitForFunction(() => !document.querySelector("#launch")?.open);
      await page.waitForFunction(() => window.__launchRequests.length === 1);
      const agentReq = await page.evaluate(() => window.__launchRequests[0]);
      assert.equal(agentReq.kind, "claude");
      assert.equal(agentReq.cwd, launchState.cwdVal);
      assert.equal(agentReq.name, "dir-agent-test");
      assert.match(await page.evaluate(() => location.hash), /^#\/p\//, "navigated to newly launched Agent pane");

      // Launch a real Shell from directory [+].
      await page.evaluate((k) => document.querySelector(`#side-groups .proj-act-btn[data-proj-add="${CSS.escape(k)}"]`).click(), firstKey);
      await page.locator("#launch[open]").waitFor({ state: "visible" });
      await page.locator('#launch .kind-card:has(input[value="shell"])').click();
      await page.locator("#launch-go").click();
      await page.waitForFunction(() => !document.querySelector("#launch")?.open);
      await page.waitForFunction(() => window.__launchRequests.length === 2);
      const shellReq = await page.evaluate(() => window.__launchRequests[1]);
      assert.equal(shellReq.kind, "shell");
      assert.equal(shellReq.cwd, launchState.cwdVal);
      assert.equal(shellReq.machine, agentReq.machine);

      // Click [···] More menu: desktop popover, keyboard navigation, pin -> inline flag, archive -> native #ask.
      await page.evaluate((k) => document.querySelector(`#side-groups .proj-act-btn[data-proj-more="${CSS.escape(k)}"]`).click(), firstKey);
      await page.locator(".proj-more-pop:not([hidden])").waitFor({ state: "visible" });
      const moreInfo = await page.evaluate(() => {
        const pop = document.querySelector(".proj-more-pop");
        return {
          isSheet: pop.classList.contains("sheet"),
          items: [...pop.querySelectorAll(".po")].map((b) => ({ text: b.textContent.trim(), danger: b.classList.contains("danger") })),
        };
      });
      assert.equal(moreInfo.isSheet, false, "desktop opens anchored popover, not bottom sheet");
      assert.equal(moreInfo.items.length, 3);
      assert.equal(moreInfo.items[0].text, "项目配置");
      assert.equal(moreInfo.items[1].text, "置顶项目");
      assert.equal(moreInfo.items[2].text, "归档项目");
      assert.equal(moreInfo.items[2].danger, true);

      // Pin via keyboard ArrowDown + Enter on second menu item.
      await page.keyboard.press("ArrowDown");
      await page.keyboard.press("Enter");
      await page.waitForTimeout(150);
      const pinCheck = await page.evaluate((key) => {
        const pinnedGrp = document.querySelector('#side-groups > .group[data-fold="status:pinned"]');
        const proj = pinnedGrp?.querySelector(`details.group.proj[data-fold="p:${CSS.escape(key)}"]`);
        return {
          inPinned: Boolean(proj),
          hasPinFlag: Boolean(proj?.querySelector(".proj-pin-flag")),
          btnCount: proj?.querySelectorAll(":scope > summary .proj-act-btn").length || 0,
          pinnedHeaderHasAdd: Boolean(pinnedGrp?.querySelector(":scope > summary [data-proj-add]")),
        };
      }, firstKey);
      assert.equal(pinCheck.inPinned, true, "pinned project moves into 置顶");
      assert.equal(pinCheck.hasPinFlag, true, "pinned project shows quiet inline pin flag");
      assert.equal(pinCheck.btnCount, 2, "pinned project keeps exactly 2 buttons");
      assert.equal(pinCheck.pinnedHeaderHasAdd, false, "置顶 group header itself has no [+] button");

      // Archive opens native #ask confirm dialog (cancel keeps state).
      await page.evaluate((k) => document.querySelector(`#side-groups .proj-act-btn[data-proj-more="${CSS.escape(k)}"]`).click(), firstKey);
      await page.locator(".proj-more-pop [data-more-archive]").click();
      await page.locator("#ask[open]").waitFor({ state: "visible" });
      await page.locator("#ask [data-ask-cancel]").click();
      await page.waitForFunction(() => !document.querySelector("#ask")?.open);

      // Status view hides ALL directory [+] buttons; switching back restores them.
      await page.locator('#side-view button[data-view="status"]').click();
      await page.waitForTimeout(150);
      const visibleAddsInStatus = await page.evaluate(() =>
        [...document.querySelectorAll("#side-groups .proj-act-btn[data-proj-add]")].filter((el) => el.checkVisibility()).length
      );
      assert.equal(visibleAddsInStatus, 0, "status view hides every directory [+] button");

      await page.locator('#side-view button[data-view="all"]').click();
      await page.waitForTimeout(150);
      const visibleAddsInAll = await page.evaluate(() =>
        [...document.querySelectorAll("#side-groups .proj-act-btn[data-proj-add]")].filter((el) => el.checkVisibility()).length
      );
      assert.ok(visibleAddsInAll >= 2, "returning to all view restores directory [+] buttons");
    });
  }
});

test("foldable 720 and phone 390: >=44px flat touch targets, anchored or sheet More menu, centered native #ask, responsive #launch, 0 overflow", async () => {
  for (const vp of [
    { name: "foldable-720", width: 720, height: 900, mobile: true, theme: "light" },
    { name: "mobile-390-light", width: 390, height: 844, mobile: true, theme: "light" },
    { name: "mobile-390-dark", width: 390, height: 844, mobile: true, theme: "dark" },
  ]) {
    await withPage(vp, async (page) => {
      const audited = await auditFlatIconButtons(page, vp.name);
      const projBtns = audited.filter((b) => b.sel === "#side-groups .proj-act-btn");
      assert.ok(projBtns.length >= 2, `${vp.name}: project rows expose actions`);
      for (const b of projBtns) {
        assert.ok(b.w <= 34 && b.h <= 34 && b.hitW >= 44 && b.hitH >= 44, `${vp.name}: compact visible + >=44px hit (${b.w}x${b.h}, hit ${b.hitW}x${b.hitH})`);
      }
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth), false, `${vp.name}: 0 horizontal overflow`);

      // A foldable retains an anchored menu and touch-sized rows.
      const firstMore = page.locator("#side-groups .group.proj .proj-act-btn[data-proj-more]").first();
      await firstMore.click();
      await page.locator(".proj-more-pop:not([hidden])").waitFor({ state: "visible" });
      const sheetMetrics = await page.evaluate(() => {
        const pop = document.querySelector(".proj-more-pop");
        const r = pop.getBoundingClientRect();
        const itemHeights = [...pop.querySelectorAll(".po")].map((b) => Math.round(b.getBoundingClientRect().height));
        return { width: Math.round(r.width), vw: window.innerWidth, itemHeights, overflow: document.documentElement.scrollWidth > window.innerWidth };
      });
      assert.equal(sheetMetrics.width === sheetMetrics.vw, vp.width < 600, `${vp.name}: only phones use a full-width sheet`);
      assert.ok(sheetMetrics.itemHeights.every((h) => h >= 44), `${vp.name}: menu items >=44px (${sheetMetrics.itemHeights})`);
      assert.equal(sheetMetrics.overflow, false, `${vp.name}: 0 overflow with More sheet open`);

      // Tap archive -> verify native #ask confirm dialog is horizontally centered (no left-offset regression).
      await page.locator(".proj-more-pop [data-more-archive]").click();
      await page.locator("#ask[open]").waitFor({ state: "visible" });
      const askMetrics = await page.evaluate(() => {
        const d = document.querySelector("#ask");
        const r = d.getBoundingClientRect();
        return { left: r.left, right: window.innerWidth - r.right, width: r.width, vw: window.innerWidth };
      });
      assert.ok(Math.abs(askMetrics.left - askMetrics.right) <= 4,
        `${vp.name}: native #ask confirm dialog is centered (left=${askMetrics.left}, rightGap=${askMetrics.right})`);
      await page.locator("#ask [data-ask-cancel]").click();
      await page.waitForFunction(() => !document.querySelector("#ask")?.open);

      const add = page.locator("#side-groups .group.proj .proj-act-btn[data-proj-add]").first();
      assert.equal(await add.isVisible(), false, `${vp.name}: compact touch sidebar folds [+] into [...] menu`);
      await firstMore.click();
      await page.locator('[data-more-proj="add"]').click();
      await page.locator("#launch[open]").waitFor({ state: "visible" });
      const dialogMetrics = await page.evaluate(() => {
        const d = document.querySelector("#launch");
        const r = d.getBoundingClientRect();
        const cards = [...d.querySelectorAll(".kind-card")].map((c) => c.getBoundingClientRect());
        const rows = new Set(cards.map((c) => Math.round(c.top))).size;
        const hitH = (el) => {
          const rr = el.getBoundingClientRect();
          const af = getComputedStyle(el, "::after");
          const ah = af.content && af.content !== "none" && af.position === "absolute" ? (parseFloat(af.height) || 0) : 0;
          return { vis: Math.round(rr.height), hit: Math.round(Math.max(rr.height, ah)) };
        };
        const edit = hitH(d.querySelector("#l-locked-dir-edit"));
        const go = hitH(d.querySelector("#launch-go"));
        return { width: Math.round(r.width), vw: window.innerWidth, rows, editH: edit.vis, editHitH: edit.hit, goH: go.vis, goHitH: go.hit, overflow: document.documentElement.scrollWidth > window.innerWidth };
      });
      if (vp.width >= 600) assert.ok(dialogMetrics.width <= dialogMetrics.vw, "launcher fits split view");
      else assert.equal(dialogMetrics.width, dialogMetrics.vw, `${vp.name}: #launch bottom sheet spans 100vw`);
      if (vp.width <= 440) assert.equal(dialogMetrics.rows, 2, `${vp.name}: .kinds uses 2x2 grid on narrow phone`);
      assert.ok(dialogMetrics.editH <= 34 && dialogMetrics.editHitH >= 44 && dialogMetrics.goH <= 36 && dialogMetrics.goHitH >= 44,
        `${vp.name}: launcher controls compact + >=44px hit (edit=${dialogMetrics.editH}/${dialogMetrics.editHitH}, go=${dialogMetrics.goH}/${dialogMetrics.goHitH})`);
      assert.equal(dialogMetrics.overflow, false, `${vp.name}: 0 overflow with #launch open`);
    });
  }
});

test("zh <-> en instant switching updates sidebar actions, open More menu, and open #launch with 0 CJK residue in EN", async () => {
  await withPage({ width: 1440, height: 900, mobile: false, lang: "zh", theme: "light" }, async (page) => {
    // 1. Switch to EN while [···] More menu is open.
    await page.locator("#side-groups .group.proj .proj-act-btn[data-proj-more]").first().click();
    await page.locator(".proj-more-pop:not([hidden])").waitFor({ state: "visible" });
    await page.evaluate(() => window.DuomuI18n.setLang("en"));
    await page.waitForTimeout(100);
    const enMore = await page.evaluate(() => {
      const pop = document.querySelector(".proj-more-pop");
      const addBtn = document.querySelector("#side-groups .proj-act-btn[data-proj-add]");
      const moreBtn = document.querySelector("#side-groups .proj-act-btn[data-proj-more]");
      return {
        popText: pop.innerText,
        popAria: pop.getAttribute("aria-label") || "",
        addAria: addBtn?.getAttribute("aria-label") || "",
        addTitle: addBtn?.getAttribute("title") || "",
        moreAria: moreBtn?.getAttribute("aria-label") || "",
        moreTitle: moreBtn?.getAttribute("title") || "",
      };
    });
    for (const [k, v] of Object.entries(enMore)) {
      assert.ok(v.length > 0, `en ${k} is non-empty`);
      assert.equal(/[\u4e00-\u9fff]/.test(v), false, `en ${k} has 0 CJK characters: ${v}`);
    }
    await page.keyboard.press("Escape");

    // 2. Open #launch from directory [+] in EN, check Agent & Shell & expanded edit mode have 0 CJK.
    await page.locator("#side-groups .group.proj .proj-act-btn[data-proj-add]").first().click();
    await page.locator("#launch[open]").waitFor({ state: "visible" });
    await page.locator("#l-locked-dir-edit").click();
    const collectLaunchStrings = () => page.evaluate(() => {
      const d = document.querySelector("#launch");
      const texts = [d.innerText];
      for (const el of d.querySelectorAll("[placeholder], [aria-label], [title]")) {
        if (el.getAttribute("placeholder")) texts.push(el.getAttribute("placeholder"));
        if (el.getAttribute("aria-label")) texts.push(el.getAttribute("aria-label"));
        if (el.getAttribute("title")) texts.push(el.getAttribute("title"));
      }
      return texts.join("\n");
    });
    const enAgentLaunch = await collectLaunchStrings();
    assert.equal(/[\u4e00-\u9fff]/.test(enAgentLaunch), false, `EN #launch (Agent, expanded) has 0 CJK:\n${enAgentLaunch}`);
    assert.equal(await page.locator("#l-locked-dir-edit").textContent(), "Done");
    assert.equal(await page.locator("#launch-go").textContent(), "Start");

    // Switch to shell in EN.
    await page.locator('#launch .kind-card:has(input[value="shell"])').click();
    assert.equal(await page.locator("#launch-go").textContent(), "Open");
    const enShellLaunch = await collectLaunchStrings();
    assert.equal(/[\u4e00-\u9fff]/.test(enShellLaunch), false, `EN #launch (Shell) has 0 CJK:\n${enShellLaunch}`);

    // Switch back EN -> ZH while #launch is open.
    await page.evaluate(() => window.DuomuI18n.setLang("zh"));
    await page.waitForTimeout(100);
    assert.equal(await page.locator("#l-locked-dir-edit").textContent(), "收起");
    assert.equal(await page.locator("#launch-go").textContent(), "打开");
  });
});

test("R1 P1-2 & R2 P1-1: 960px and 1100px narrow desktop keep short names readable, truncate long names, and keep [+] [···] 5-point hit unobstructed", async () => {
  for (const width of [960, 1100]) {
    for (const lang of ["zh", "en"]) {
      await withPage({ width, height: 900, mobile: false, lang, theme: "light" }, async (page) => {
        const addBtn = page.locator("#side-groups .group.proj .proj-act-btn[data-proj-add]").first();
        await addBtn.scrollIntoViewIfNeeded();
        const check = await page.evaluate(() => {
          const sample = (btn) => {
            const r = btn.getBoundingClientRect();
            const y = r.top + r.height / 2;
            return [0.15, 0.3, 0.5, 0.7, 0.85].map((f) => {
              const el = document.elementFromPoint(r.left + r.width * f, y);
              return Boolean(el && (el === btn || btn.contains(el)));
            });
          };
          const rows = [...document.querySelectorAll("#side-groups .group.proj:not(.lark-task-fold) > summary")].map((summary) => {
            summary.scrollIntoView({ block: "center" });
            const h2 = summary.querySelector("h2");
            const gname = summary.querySelector(".gname");
            const acts = summary.querySelector(".proj-acts");
            const add = summary.querySelector(".proj-act-btn[data-proj-add]");
            const more = summary.querySelector(".proj-act-btn[data-proj-more]");
            return {
              name: gname.textContent.trim(),
              clientW: gname.clientWidth,
              scrollW: gname.scrollWidth,
              h2Right: h2.getBoundingClientRect().right,
              actsLeft: acts.getBoundingClientRect().left,
              addHits: sample(add),
              moreHits: sample(more),
            };
          });
          return {
            overflowX: document.documentElement.scrollWidth > window.innerWidth,
            rows,
          };
        });
        assert.equal(check.overflowX, false, `${width}-${lang}: zero horizontal overflow`);
        for (const shortName of ["shop-web", "shop-api"]) {
          const matching = check.rows.filter((r) => r.name === shortName);
          assert.ok(matching.length >= 1, `${width}-${lang}: demo renders ${shortName}`);
          for (const row of matching) {
            assert.equal(row.clientW, row.scrollW, `${width}-${lang}: ${shortName} is not truncated (${row.clientW}/${row.scrollW})`);
            assert.ok(row.h2Right <= row.actsLeft + 0.5, `${width}-${lang}: ${shortName} h2 clears .proj-acts (${row.h2Right} <= ${row.actsLeft})`);
            assert.deepEqual(row.addHits, [true, true, true, true, true], `${width}-${lang}: ${shortName} [+] 5-point hit test passes`);
            assert.deepEqual(row.moreHits, [true, true, true, true, true], `${width}-${lang}: ${shortName} [···] 5-point hit test passes`);
          }
        }

        // Long project name truncates cleanly without blocking [+] or [···].
        const longCheck = await page.evaluate(() => {
          const summary = document.querySelector("#side-groups .group.proj:not(.lark-task-fold) > summary");
          summary.scrollIntoView({ block: "center" });
          const gname = summary.querySelector(".gname");
          const orig = gname.textContent;
          gname.textContent = "very-long-enterprise-payments-platform-service";
          const h2 = summary.querySelector("h2");
          const acts = summary.querySelector(".proj-acts");
          const add = summary.querySelector(".proj-act-btn[data-proj-add]");
          const more = summary.querySelector(".proj-act-btn[data-proj-more]");
          const sample = (btn) => {
            const r = btn.getBoundingClientRect();
            const y = r.top + r.height / 2;
            return [0.15, 0.3, 0.5, 0.7, 0.85].map((f) => {
              const el = document.elementFromPoint(r.left + r.width * f, y);
              return Boolean(el && (el === btn || btn.contains(el)));
            });
          };
          const res = {
            clientW: gname.clientWidth,
            scrollW: gname.scrollWidth,
            h2Right: h2.getBoundingClientRect().right,
            actsLeft: acts.getBoundingClientRect().left,
            addHits: sample(add),
            moreHits: sample(more),
          };
          gname.textContent = orig;
          return res;
        });
        assert.ok(longCheck.scrollW > longCheck.clientW, `${width}-${lang}: long directory name truncates as planned (${longCheck.clientW}/${longCheck.scrollW})`);
        assert.ok(longCheck.h2Right <= longCheck.actsLeft + 0.5, `${width}-${lang}: long name h2 never overlaps .proj-acts`);
        assert.deepEqual(longCheck.addHits, [true, true, true, true, true], `${width}-${lang}: long name [+] 5-point hit passes`);
        assert.deepEqual(longCheck.moreHits, [true, true, true, true, true], `${width}-${lang}: long name [···] 5-point hit passes`);

        // Real pointer click at the exact center of [+] opens locked #launch.
        const box = await addBtn.boundingBox();
        await page.mouse.click(box.x + box.width / 2, box.y + box.height / 2);
        await page.locator("#launch[open]").waitFor({ state: "visible" });
        assert.equal(await page.locator("#l-locked-dir-field").isVisible(), true, `${width}-${lang}: center click opens locked-dir #launch`);
      });
    }
  }
});

test("R1 P1-3 & R2 P1-2/P1-3: lang switch during pending submit localizes model/effort & error recovery, and pending Shell ignores Claude switch", async () => {
  await withPage({ width: 1440, height: 900, mobile: false, lang: "zh", theme: "light" }, async (page) => {

  // 1. Select non-default model & effort, switch ZH -> EN, verify preserved.
  await page.locator("#side-groups .group.proj .proj-act-btn[data-proj-add]").first().click();
  await page.locator("#launch[open]").waitFor({ state: "visible" });
  await page.waitForFunction(() => document.querySelectorAll("#l-model option").length > 1);
  const picked = await page.evaluate(() => {
    const mSel = document.querySelector("#l-model");
    const eSel = document.querySelector("#l-effort");
    const mOpt = [...mSel.options].find((o) => o.value);
    mSel.value = mOpt.value;
    mSel.dispatchEvent(new Event("change", { bubbles: true }));
    const eOpt = [...eSel.options].find((o) => o.value === "high") || [...eSel.options].find((o) => o.value);
    if (eOpt) {
      eSel.value = eOpt.value;
      eSel.dispatchEvent(new Event("change", { bubbles: true }));
    }
    return { model: mSel.value, effort: eSel.value };
  });
  assert.ok(picked.model, "selected a non-default model");
  await page.evaluate(() => window.DuomuI18n.setLang("en"));
  await page.waitForTimeout(150);
  const afterLang = await page.evaluate(() => ({
    model: document.querySelector("#l-model").value,
    effort: document.querySelector("#l-effort").value,
  }));
  assert.deepEqual(afterLang, picked, "switching language preserves selected model and effort");

  // 2. R2 P1-2: Pending Claude POST + ZH -> EN refreshes model/effort labels immediately AND after HTTP 500 failure.
  await page.evaluate(() => {
    window.DuomuI18n.setLang("zh");
    const mSel = document.querySelector("#l-model");
    const eSel = document.querySelector("#l-effort");
    mSel.value = "";
    mSel.dispatchEvent(new Event("change", { bubbles: true }));
    eSel.value = "";
    eSel.dispatchEvent(new Event("change", { bubbles: true }));
  });
  await page.waitForTimeout(100);
  await page.locator("#l-locked-dir-edit").click();
  await page.evaluate(() => {
    const prev = window.fetch;
    window.__pendingLaunches = [];
    window.__lastLaunchBodies = [];
    window.fetch = async (input, init) => {
      const u = String(input?.url || input);
      if (u.includes("/api/agents") && (init?.method || "").toUpperCase() === "POST") {
        try { window.__lastLaunchBodies.push(JSON.parse(String(init?.body || "{}"))); } catch {}
        const mode = await new Promise((resolve) => { window.__pendingLaunches.push(resolve); });
        if (mode === "fail500") {
          return new Response(JSON.stringify({ error: "simulated backend failure" }), {
            status: 500,
            headers: { "Content-Type": "application/json" },
          });
        }
      }
      return prev(input, init);
    };
  });
  await page.locator("#launch-go").click();
  await page.waitForFunction(() => document.querySelector("#launch-go").disabled === true);
  assert.equal(await page.locator("#launch-go").textContent(), "启动中…");

  await page.evaluate(() => window.DuomuI18n.setLang("en"));
  await page.waitForTimeout(80);
  const pendingEn = await page.evaluate(() => ({
    go: document.querySelector("#launch-go").textContent.trim(),
    goDisabled: document.querySelector("#launch-go").disabled,
    modelPick: document.querySelector("#l-model")._pick?.textContent.trim() || "",
    effortPick: document.querySelector("#l-effort")._pick?.textContent.trim() || "",
    modelVal: document.querySelector("#l-model").value,
    effortVal: document.querySelector("#l-effort").value,
    editText: document.querySelector("#l-locked-dir-edit").textContent.trim(),
  }));
  assert.equal(pendingEn.go, "Starting…", "pending Claude submit updates button to Starting… on EN switch");
  assert.equal(pendingEn.goDisabled, true);
  assert.equal(pendingEn.modelPick, "Default model", "pending submit localizes model picker to Default model");
  assert.equal(pendingEn.effortPick, "Medium", "pending submit localizes effort picker to Medium");
  assert.equal(pendingEn.modelVal, "");
  assert.equal(pendingEn.effortVal, "");
  assert.equal(pendingEn.editText, "Done");
  assert.equal(/[\u4e00-\u9fff]/.test(pendingEn.modelPick + pendingEn.effortPick), false, "zero CJK in pending model/effort pickers");

  // Release with HTTP 500 -> dialog stays open, button recovers to Start, pickers remain EN with 0 CJK.
  await page.evaluate(() => window.__pendingLaunches.shift()?.("fail500"));
  await page.waitForFunction(() => document.querySelector("#launch-go").disabled === false);
  const failedEn = await page.evaluate(() => ({
    open: document.querySelector("#launch").open,
    go: document.querySelector("#launch-go").textContent.trim(),
    modelPick: document.querySelector("#l-model")._pick?.textContent.trim() || "",
    effortPick: document.querySelector("#l-effort")._pick?.textContent.trim() || "",
    modelVal: document.querySelector("#l-model").value,
    effortVal: document.querySelector("#l-effort").value,
    err: document.querySelector("#launch-error").textContent.trim(),
    postedKind: window.__lastLaunchBodies[window.__lastLaunchBodies.length - 1]?.kind,
  }));
  assert.equal(failedEn.open, true);
  assert.equal(failedEn.go, "Start", "button recovers to Start after HTTP 500");
  assert.equal(failedEn.modelPick, "Default model", "model picker stays Default model after HTTP 500");
  assert.equal(failedEn.effortPick, "Medium", "effort picker stays Medium after HTTP 500");
  assert.equal(failedEn.modelVal, "");
  assert.equal(failedEn.effortVal, "");
  assert.equal(failedEn.postedKind, "claude");
  assert.match(failedEn.err, /simulated backend failure/);
  assert.equal(/[\u4e00-\u9fff]/.test(failedEn.modelPick + failedEn.effortPick + failedEn.go), false, "zero CJK after failure recovery");

  // 3. R2 P1-3: Pending Shell POST keeps 打开中… / Opening… even when clicking Claude tab, then recovers to Start on failure.
  await page.evaluate(() => window.DuomuI18n.setLang("zh"));
  await page.waitForTimeout(80);
  await page.locator('#launch .kind-card:has(input[value="shell"])').click();
  await page.locator("#launch-go").click();
  await page.waitForFunction(() => document.querySelector("#launch-go").disabled === true);
  assert.equal(await page.locator("#launch-go").textContent(), "打开中…");
  assert.equal(await page.evaluate(() => window.__lastLaunchBodies[window.__lastLaunchBodies.length - 1]?.kind), "shell");

  // Click Claude while Shell POST is still pending -> must stay 打开中… (not 启动中…).
  await page.locator('#launch .kind-card:has(input[value="claude"])').click();
  await page.waitForTimeout(50);
  assert.equal(await page.locator("#launch-go").isDisabled(), true);
  assert.equal(await page.locator("#launch-go").textContent(), "打开中…", "switching to Claude during pending Shell submit keeps 打开中…");

  // Switch to EN while Shell POST is still pending -> must become Opening… (not Starting…).
  await page.evaluate(() => window.DuomuI18n.setLang("en"));
  await page.waitForTimeout(80);
  assert.equal(await page.locator("#launch-go").textContent(), "Opening…", "EN switch during pending Shell submit keeps Opening… even with Claude selected");

  // Fail Shell POST -> idle button now follows Claude ("Start") and Claude pickers are localized in EN.
  await page.evaluate(() => window.__pendingLaunches.shift()?.("fail500"));
  await page.waitForFunction(() => document.querySelector("#launch-go").disabled === false);
  const recovered = await page.evaluate(() => ({
    go: document.querySelector("#launch-go").textContent.trim(),
    modelPick: document.querySelector("#l-model")._pick?.textContent.trim() || "",
    effortPick: document.querySelector("#l-effort")._pick?.textContent.trim() || "",
  }));
  assert.equal(recovered.go, "Start", "idle button after Shell failure reflects current Claude tab (Start)");
  assert.equal(recovered.modelPick, "Default model");
  assert.equal(recovered.effortPick, "Medium");
  assert.equal(/[\u4e00-\u9fff]/.test(recovered.go + recovered.modelPick + recovered.effortPick), false);
  });
});

async function openLauncherFixture(t) {
  const context = await browser.newContext({
    viewport: { width: 1440, height: 900 },
    deviceScaleFactor: 2,
    locale: "zh-CN",
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  t.after(() => context.close());
  const errors = [];
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context);
  await context.addInitScript(() => {
    localStorage.setItem("duomu.theme", JSON.stringify("light"));
    localStorage.setItem("duomu.lang", JSON.stringify("zh"));
    localStorage.removeItem("duomu.sideProjects");
    let targetMachine = "", patch;
    const stateListeners = new Set();
    let lastState = null;
    let ES = window.EventSource;
    Object.defineProperty(window, "EventSource", {
      configurable: true,
      get: () => ES,
      set(Base) {
        ES = class extends Base {
          addEventListener(type, fn) {
            if (type !== "state") return super.addEventListener(type, fn);
            const wrapped = (e) => {
              lastState = e.data;
              if (!targetMachine) return fn(e);
              const parsed = JSON.parse(e.data);
              parsed.machines = (parsed.machines || []).map((m) => (m.id === targetMachine ? { ...m, ...patch } : m));
              fn({ ...e, data: JSON.stringify(parsed) });
            };
            stateListeners.add(wrapped);
            return super.addEventListener(type, wrapped);
          }
        };
      },
    });
    window.__updateMachine = (id, changes) => {
      targetMachine = id;
      patch = changes;
      if (lastState) for (const fn of stateListeners) fn({ type: "state", data: lastState });
    };
  });
  const page = await context.newPage();
  page.setDefaultTimeout(5000);
  page.on("pageerror", (err) => errors.push(err.message));
  await page.goto(demo + "#/", { waitUntil: "load" });
  await appStarted(page);
  await page.waitForSelector("#side-groups .group.proj .proj-act-btn[data-proj-add]");
  await page.evaluate(() => {
    document.querySelector(".demo-badge")?.remove();
    window.__launchPosts = [];
    const orig = window.fetch;
    window.fetch = async (input, init) => {
      const u = String(input?.url || input);
      if (u.includes("/api/agents") && (init?.method || "").toUpperCase() === "POST") {
        window.__launchPosts.push(JSON.parse(String(init?.body || "{}")));
      }
      return orig(input, init);
    };
  });

  return { page, errors };
}

test("R1 P1-1 (real SSE offline): remote machine drops offline while locked #launch is open, lang switch preserves target & blocks local fallback", async (t) => {
  const { page, errors } = await openLauncherFixture(t);
  // Open locked #launch on shop-web (macbook) and switch to shell.
  await page.locator("#side-groups .group.proj .proj-act-btn[data-proj-add]").first().click();
  await page.locator("#launch[open]").waitFor({ state: "visible" });
  await page.locator('#launch .kind-card:has(input[value="shell"])').click();
  const targetMachine = await page.evaluate(() => document.querySelector("#l-machine").value);
  assert.equal(targetMachine, "macbook", "locked target is macbook");

  // Drop macbook offline via SSE, then switch language to EN.
  await page.evaluate(() => window.__updateMachine("macbook", { online: false }));
  await page.waitForTimeout(100);
  await page.evaluate(() => window.DuomuI18n.setLang("en"));
  await page.waitForTimeout(100);

  const stateAfterLang = await page.evaluate(() => ({
    machineVal: document.querySelector("#l-machine").value,
    lockedOffline: document.querySelector("#l-locked-dir-machine").classList.contains("offline"),
    lockedName: document.querySelector("#l-locked-dir-machine").textContent.trim(),
  }));
  assert.equal(stateAfterLang.machineVal, "macbook", "machine select retains offline macbook instead of falling back to local");
  assert.equal(stateAfterLang.lockedOffline, true, "locked-dir bar shows macbook offline");
  assert.equal(stateAfterLang.lockedName, "macbook");

  // Attempt to submit -> must NOT POST to local, must show EN offline error with 0 CJK.
  await page.locator("#launch-go").click();
  await page.waitForTimeout(150);
  const submitRes = await page.evaluate(() => ({
    open: document.querySelector("#launch").open,
    posts: window.__launchPosts,
    err: document.querySelector("#launch-error").textContent.trim(),
  }));
  assert.equal(submitRes.open, true, "dialog stays open when target machine is offline");
  assert.deepEqual(submitRes.posts, [], "zero POST requests sent to local fallback");
  assert.match(submitRes.err, /macbook.*offline/i, "shows clear EN offline message");
  assert.equal(/[\u4e00-\u9fff]/.test(submitRes.err), false, "EN offline error has zero CJK");

  // R3 P1: Global top [+] launcher targeting remote Shell -> macbook goes offline while POST
  // is pending + EN switch + HTTP 500 -> retry must keep macbook target and send 0 new POST.
  await page.keyboard.press("Escape");
  await page.waitForFunction(() => !document.querySelector("#launch")?.open);
  await page.evaluate(() => {
    window.__updateMachine("");
    window.DuomuI18n.setLang("zh");
  });
  await page.waitForTimeout(100);
  await openPendingRemoteLaunch(page);
  await page.locator('#launch .kind-card:has(input[value="shell"])').click();
  await page.locator("#l-cwd").fill("/Users/alex/code/shop-web");
  await page.locator("#launch-go").click();
  await page.waitForFunction(() => document.querySelector("#launch-go").disabled === true);
  assert.equal(await page.evaluate(() => window.__globalLaunchPosts.length), 1);
  assert.equal(await page.evaluate(() => window.__globalLaunchPosts[0].machine), "macbook");

  // Drop macbook offline via SSE and switch to EN while POST is pending, then return 500.
  await page.evaluate(() => window.__updateMachine("macbook", { online: false }));
  await page.waitForTimeout(100);
  await page.evaluate(() => window.DuomuI18n.setLang("en"));
  await page.waitForTimeout(100);
  await page.evaluate(() => window.__pendingGlobalLaunch?.("fail500"));
  await page.waitForFunction(() => document.querySelector("#launch-go").disabled === false);

  const after500 = await page.evaluate(() => ({
    open: document.querySelector("#launch").open,
    machineVal: document.querySelector("#l-machine").value,
    machineHidden: document.querySelector("#l-machine-field").hidden,
    machinePickText: document.querySelector("#l-machine")._pick?.textContent.trim() || "",
    cwdVal: document.querySelector("#l-cwd").value,
    goText: document.querySelector("#launch-go").textContent.trim(),
  }));
  assert.equal(after500.open, true);
  assert.equal(after500.machineVal, "macbook", "global launcher keeps offline macbook after 500");
  assert.equal(after500.machineHidden, false, "machine selector stays visible after 500");
  assert.match(after500.machinePickText, /macbook/i);
  assert.equal(after500.cwdVal, "/Users/alex/code/shop-web");
  assert.equal(after500.goText, "Open");

  // Click Open to retry -> must NOT POST to local hub; must stay at 1 POST and show EN offline error.
  await page.locator("#launch-go").click();
  await page.waitForTimeout(150);
  const retryRes = await page.evaluate(() => ({
    open: document.querySelector("#launch").open,
    postCount: window.__globalLaunchPosts.length,
    machineVal: document.querySelector("#l-machine").value,
    err: document.querySelector("#launch-error").textContent.trim(),
  }));
  assert.equal(retryRes.open, true);
  assert.equal(retryRes.postCount, 1, "retrying after 500 with offline macbook sends 0 additional POST");
  assert.equal(retryRes.machineVal, "macbook");
  assert.match(retryRes.err, /macbook.*offline/i);
  assert.equal(/[\u4e00-\u9fff]/.test(retryRes.err), false);
  assert.deepEqual(errors, [], "zero page errors");
});

async function openPendingRemoteLaunch(page) {
  await page.evaluate(() => {
    const prev = window.fetch;
    window.__pendingGlobalLaunch = null;
    window.__globalLaunchPosts = [];
    window.fetch = async (input, init) => {
      const u = String(input?.url || input);
      if (u.includes("/api/agents") && (init?.method || "").toUpperCase() === "POST") {
        window.__globalLaunchPosts.push(JSON.parse(init.body));
        const mode = await new Promise((resolve) => { window.__pendingGlobalLaunch = resolve; });
        if (mode === "fail500") {
          return new Response(JSON.stringify({ error: "simulated 500" }), {
            status: 500,
            headers: { "Content-Type": "application/json" },
          });
        }
      }
      return prev(input, init);
    };
  });
  await page.locator("#new-btn").click();
  await page.locator("#launch[open]").waitFor({ state: "visible" });
  await page.evaluate(() => {
    const sel = document.querySelector("#l-machine");
    sel.value = "macbook";
    sel.dispatchEvent(new Event("change", { bubbles: true }));
  });
}

test("global launcher retries with Codex when the online remote loses Claude during a failed POST", async (t) => {
  const { page, errors } = await openLauncherFixture(t);
  await page.evaluate(() => {
    localStorage.setItem("duomu.recentDirs", JSON.stringify(["/home/alex/code/shop-api"]));
    localStorage.setItem("duomu.recentDirs:macbook", JSON.stringify(["/Users/alex/code/shop-web"]));
  });
  await openPendingRemoteLaunch(page);
  const cwd = "/Users/alex/code/shop-web";
  assert.equal(await page.inputValue("#l-cwd"), cwd);
  await page.locator('#launch .kind-card:has(input[value="claude"])').click();
  await page.click("#launch-go");
  await page.waitForFunction(() => window.__globalLaunchPosts.length === 1);
  await page.evaluate(() => {
    window.__updateMachine("macbook", { agents: ["codex"] });
    window.__pendingGlobalLaunch("fail500");
  });
  await page.waitForSelector("#launch-go:enabled");
  assert.equal(await page.isDisabled('#launch input[value="claude"]'), true);
  assert.equal(await page.isChecked('#launch input[value="codex"]'), true);
  await page.click("#launch-go");
  await page.waitForFunction(() => window.__globalLaunchPosts.length === 2);
  assert.deepEqual(await page.evaluate(() => window.__globalLaunchPosts.map(
    ({ machine, kind, cwd }) => [machine, kind, cwd],
  )), [["macbook", "claude", cwd], ["macbook", "codex", cwd]]);
  await page.evaluate(() => window.__pendingGlobalLaunch("fail500"));
  await page.waitForSelector("#launch-go:enabled");
  await page.keyboard.press("Escape");
  await page.click("#new-btn");
  assert.equal(await page.inputValue("#l-machine"), "macbook");
  assert.equal(await page.inputValue("#l-cwd"), cwd);
  assert.equal(await page.isChecked('#launch input[value="codex"]'), true);
  await page.evaluate(() => {
    const sel = document.querySelector("#l-machine");
    sel.value = "";
    sel.dispatchEvent(new Event("change", { bubbles: true }));
  });
  assert.equal(await page.inputValue("#l-cwd"), "/home/alex/code/shop-api");
  assert.equal(await page.isEnabled('#launch input[value="claude"]'), true);
  assert.deepEqual(errors, []);
});
