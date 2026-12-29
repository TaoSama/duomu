import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { test } from "node:test";

const endpoint = process.env.COLLIE_TEST_CDP;
const playwrightPath = process.env.COLLIE_TEST_PLAYWRIGHT;
const canRunBrowser = !!(endpoint || playwrightPath);
const origin = "https://collie-crew-strip-test.example";
const assets = new URL("../../docs/demo/", import.meta.url);
const types = {
  html: "text/html; charset=utf-8",
  js: "text/javascript",
  css: "text/css",
  svg: "image/svg+xml",
  png: "image/png",
  woff2: "font/woff2",
};

async function openBrowser() {
  const require = createRequire(import.meta.url);
  const { chromium } = require(playwrightPath || "playwright");
  if (endpoint) {
    const browser = await chromium.connectOverCDP(endpoint, { noDefaults: true });
    return { browser, close: () => browser.close() };
  }
  const browser = await chromium.launch({ headless: true });
  return { browser, close: () => browser.close() };
}

async function mountDemoRoutes(context, { extraWorkers = [], extraAgents = [] } = {}) {
  const demo = await readFile(new URL("demo.js", assets), "utf8");
  let fixture = demo;
  if (extraWorkers.length || extraAgents.length) {
    fixture = fixture.replace("  const pinnedIds", `
      agents.push(...${JSON.stringify(extraAgents)});
      workers.push(...${JSON.stringify(extraWorkers)});
      const pinnedIds`);
  }
  fixture = fixture.replace("  const wait = (ms) => new Promise((r) => setTimeout(r, ms));", `
  const wait = (ms) => new Promise((r) => setTimeout(r, ms));
  window.__testSSE = {
    pushSame() {
      let delivered = 0;
      for (const s of streams) {
        if (s.path === "/api/events" && s.readyState === 1) {
          s.emit("state", state());
          s.emit("super", sup());
          delivered += 2;
        }
      }
      return delivered;
    },
    mutateWorker(paneId, nextStatus) {
      setStatus(paneId, nextStatus);
      return this.pushSame();
    },
  };`);
  assert.notEqual(fixture, demo);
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

test("mobile 390px: crew strip stays visible on input focus and 390x460 short height, single-line toggle in zh/en, cross-tab sync, and zero SSE rebuilds", { skip: !canRunBrowser }, async (t) => {
  const { browser, close } = await openBrowser();
  t.after(close);

  const context = await browser.newContext({
    viewport: { width: 390, height: 844 },
    isMobile: true,
    hasTouch: true,
    userAgent: "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1",
    serviceWorkers: "block",
  });
  t.after(() => context.close());
  await mountDemoRoutes(context, {
    extraAgents: [
      {
        pane_id: "w-quoted:0",
        name: "quoted-live",
        topic: "Review 'single' & \"double\" quotes",
        kind: "codex",
        status: "working",
        is_agent: true,
        machine: "",
        cwd: "/tmp/demo",
      },
    ],
    extraWorkers: [
      { name: "no-pane-worker", kind: "codex", status: "working", pane_id: "", ended: false },
      { name: "quoted-live", kind: "codex", status: "working", pane_id: "w-quoted:0", ended: false },
    ],
  });

  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", (e) => errors.push(e.message));

  await page.goto(origin + "/#/collie");
  const toggle = page.locator('#duomu-menu [data-act="crew-strip"]');
  await page.locator("#crew .chip").first().waitFor({ state: "attached" });
  assert.equal(await page.locator(".crew-strip").isHidden(), true);
  await page.locator('[data-menu="duomu-menu"]').click();
  assert.equal(await toggle.getAttribute("aria-checked"), "false");
  await toggle.click();
  assert.equal(await page.evaluate(() => localStorage.getItem("duomu.crewStrip.mobile")), "true");
  await page.locator("#crew .chip").first().waitFor();

  const initialBox = await page.locator(".crew-strip").boundingBox();
  const initialViewerTop = (await page.locator("#v-duomu > .viewer").boundingBox()).y;
  assert.ok(initialBox && initialBox.height >= 40, "crew strip must be visible on 390px mobile");

  // Focusing the main composer textarea must not hide .crew-strip or jump .viewer
  await page.locator("#super-input").focus();
  const focusBox = await page.locator(".crew-strip").boundingBox();
  const focusViewerTop = (await page.locator("#v-duomu > .viewer").boundingBox()).y;
  assert.equal(Math.round(focusBox.height), Math.round(initialBox.height));
  assert.equal(Math.round(focusViewerTop), Math.round(initialViewerTop));
  await page.locator("#super-input").blur();

  // Focusing a quote note (.qd-note) inside #v-duomu must not hide .crew-strip either
  const qdHeight = await page.evaluate(() => {
    const note = document.createElement("textarea");
    note.className = "qd-note";
    document.querySelector("#v-duomu").appendChild(note);
    note.focus();
    const h = Math.round(document.querySelector(".crew-strip").getBoundingClientRect().height);
    note.remove();
    return h;
  });
  assert.equal(qdHeight, Math.round(initialBox.height));

  // Short-height touch viewport (390x460) keeps .crew-strip visible while hiding #router-model
  await page.setViewportSize({ width: 390, height: 460 });
  const shortState = await page.evaluate(() => ({
    stripHeight: Math.round(document.querySelector(".crew-strip").getBoundingClientRect().height),
    stripDisplay: getComputedStyle(document.querySelector(".crew-strip")).display,
    modelDisplay: getComputedStyle(document.querySelector("#router-model")).display,
  }));
  assert.equal(shortState.stripDisplay, "block");
  assert.ok(shortState.stripHeight >= 40, "crew strip must stay visible at 390x460");
  assert.equal(shortState.modelDisplay, "none", "#router-model stays hidden on short touch viewport");

  await page.setViewportSize({ width: 390, height: 844 });

  // Single-line menu fit check in both zh and en at 390px
  for (const [lang, expected] of [["zh", "顶部显示派出的 Agent"], ["en", "Show spawned agents at the top"]]) {
    await page.evaluate((l) => window.DuomuI18n.setLang(l), lang);
    await page.locator('[data-menu="duomu-menu"]').click();
    await page.locator("#duomu-menu").waitFor({ state: "visible" });
    const m = await page.evaluate(() => {
      const menu = document.querySelector("#duomu-menu");
      const btn = menu.querySelector('[data-act="crew-strip"]');
      const label = btn.querySelector("span");
      const mr = menu.getBoundingClientRect();
      const lr = label.getBoundingClientRect();
      return {
        text: label.textContent,
        role: btn.getAttribute("role"),
        menuLeft: mr.left,
        menuRight: mr.right,
        labelHeight: lr.height,
        labelOverflow: label.scrollWidth > label.clientWidth + 1,
        checked: btn.getAttribute("aria-checked"),
      };
    });
    assert.equal(m.text, expected);
    assert.equal(m.role, "switch");
    assert.equal(m.checked, "true");
    assert.equal(await page.locator(".crew-strip").isVisible(), true);
    assert.ok(m.menuLeft >= 0 && m.menuRight <= 390, `${lang} menu must fit inside 390px (${m.menuLeft}..${m.menuRight})`);
    assert.equal(m.labelOverflow, false, `${lang} label must not truncate`);
    assert.ok(m.labelHeight <= 28, `${lang} label must stay single-line (got ${m.labelHeight}px)`);
    await page.locator('[data-menu="duomu-menu"]').click();
  }

  // Explicitly push identical SSE state/super events and verify zero #crew rebuilds,
  // preserved DOM identity, non-zero scrollLeft, and uninterrupted spin animation,
  // plus a positive control mutation when worker status genuinely changes.
  const sseCheck = await page.evaluate(async () => {
    const crew = document.querySelector("#crew");
    const chips = [...crew.querySelectorAll(".chip")];
    const noPaneChip = chips.find((a) => !a.hasAttribute("href") && a.textContent.includes("no-pane-worker"));
    const quotedChip = chips.find((a) => a.getAttribute("href") === "#/p/w-quoted%3A0" && a.textContent.includes("'single' & \"double\""));
    if (!noPaneChip || !quotedChip) {
      return { found: false, chipHTML: crew.innerHTML };
    }
    const maxScroll = crew.scrollWidth - crew.clientWidth;
    const targetScroll = Math.min(60, Math.max(0, maxScroll));
    crew.scrollLeft = targetScroll;
    const scrollBefore = crew.scrollLeft;

    const animsBefore = crew.getAnimations({ subtree: true }).filter((a) => a.animationName === "spin");
    const spinAnim = animsBefore[0] || null;
    const animTimeBefore = spinAnim ? Number(spinAnim.currentTime || 0) : null;

    let mutations = 0;
    const obs = new MutationObserver(() => { mutations++; });
    obs.observe(crew, { childList: true, subtree: true, attributes: true });

    let deliveredSame = 0;
    for (let i = 0; i < 3; i++) {
      deliveredSame += window.__testSSE.pushSame();
      await new Promise((r) => setTimeout(r, 80));
    }

    const sameMutations = mutations;
    const noPaneSame = noPaneChip.isConnected && crew.contains(noPaneChip);
    const quotedSame = quotedChip.isConnected && crew.contains(quotedChip);
    const scrollAfter = crew.scrollLeft;
    const animsAfter = crew.getAnimations({ subtree: true }).filter((a) => a.animationName === "spin");
    const spinPreserved = !!spinAnim && animsAfter.includes(spinAnim);
    const animTimeAfter = spinAnim ? Number(spinAnim.currentTime || 0) : null;

    // Positive control: mutate live worker status and confirm MutationObserver detects the rebuild
    const deliveredMutated = window.__testSSE.mutateWorker("w-quoted:0", "blocked");
    await new Promise((r) => setTimeout(r, 40));
    obs.disconnect();
    const mutatedMutations = mutations - sameMutations;
    const mutatedChip = crew.querySelector('a.chip[href="#/p/w-quoted%3A0"]');
    return {
      found: true,
      maxScroll,
      scrollBefore,
      scrollAfter,
      deliveredSame,
      sameMutations,
      mutatedMutations,
      noPaneSame,
      quotedSame,
      spinPreserved,
      animTimeBefore,
      animTimeAfter,
      deliveredMutated,
      mutatedBlocked: !!mutatedChip?.querySelector(".dot.blocked"),
    };
  });
  assert.equal(sseCheck.found, true, "both no-pane and quoted live chips must render");
  assert.ok(sseCheck.deliveredSame >= 6, `must deliver >=6 SSE events (got ${sseCheck.deliveredSame})`);
  assert.equal(sseCheck.sameMutations, 0, "#crew must not rebuild DOM on identical SSE pushes");
  assert.equal(sseCheck.noPaneSame, true, "no-pane chip node identity must be preserved");
  assert.equal(sseCheck.quotedSame, true, "quoted live chip node identity must be preserved");
  assert.ok(sseCheck.scrollBefore > 0, `crew must have non-zero scrollLeft before SSE pushes (got ${sseCheck.scrollBefore})`);
  assert.equal(sseCheck.scrollAfter, sseCheck.scrollBefore, "horizontal scrollLeft must stay intact");
  assert.equal(sseCheck.spinPreserved, true, "working spin animation instance must remain intact");
  assert.ok(sseCheck.animTimeAfter > sseCheck.animTimeBefore, `spin animation currentTime must advance (${sseCheck.animTimeBefore} -> ${sseCheck.animTimeAfter})`);
  assert.ok(sseCheck.deliveredMutated >= 2 && sseCheck.mutatedMutations > 0 && sseCheck.mutatedBlocked, "positive control must detect genuine status change");

  // Open second tab for cross-tab storage sync verification
  const page2 = await context.newPage();
  await page2.goto(origin + "/#/collie");
  await page2.locator("#crew .chip").first().waitFor();

  // Toggle off on tab 1 -> menu closes, strip hides, mobile key saved, desktop key untouched, tab 2 syncs
  await page.locator('[data-menu="duomu-menu"]').click();
  await page.locator('#duomu-menu [data-act="crew-strip"]').click();
  assert.equal(await page.locator("#duomu-menu").isHidden(), true);
  assert.equal(await page.locator(".crew-strip").isHidden(), true);
  assert.equal(await page.evaluate(() => localStorage.getItem("duomu.crewStrip.mobile")), "false");
  assert.equal(await page.evaluate(() => localStorage.getItem("duomu.crewStrip.desktop")), null);
  await page2.locator(".crew-strip").waitFor({ state: "hidden" });
  assert.equal(await page2.locator('#duomu-menu [data-act="crew-strip"]').getAttribute("aria-checked"), "false");

  // Reloading keeps strip hidden immediately before paint
  await page.reload();
  await page.locator("#super-thread").waitFor();
  assert.equal(await page.locator(".crew-strip").isHidden(), true);
  assert.deepEqual(errors, []);
});

test("desktop 1280px and narrow 175%-zoom viewport read only desktop key and update pinned task dock height", { skip: !canRunBrowser }, async (t) => {
  const { browser, close } = await openBrowser();
  t.after(close);

  const context = await browser.newContext({
    viewport: { width: 1280, height: 800 },
    isMobile: false,
    hasTouch: false,
    userAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36",
    serviceWorkers: "block",
  });
  t.after(() => context.close());
  await mountDemoRoutes(context);
  await context.addInitScript(() => {
    localStorage.setItem("duomu.crewStrip.mobile", "false");
  });

  const page = await context.newPage();
  await page.goto(origin + "/#/collie");
  await page.locator("#crew .chip").first().waitFor();
  assert.equal(await page.locator(".crew-strip").isVisible(), true, "desktop ignores mobile=false");

  // Narrow viewport simulating 175% desktop zoom (731x457) must still use desktop key
  await page.setViewportSize({ width: 731, height: 457 });
  assert.equal(await page.locator(".crew-strip").isVisible(), true, "narrow desktop window must not switch to mobile key");
  await page.locator('[data-menu="duomu-menu"]').click();
  await page.locator('#duomu-menu [data-act="crew-strip"]').click();
  assert.equal(await page.evaluate(() => localStorage.getItem("duomu.crewStrip.desktop")), "false");
  assert.equal(await page.evaluate(() => localStorage.getItem("duomu.crewStrip.mobile")), "false");
  await page.locator('[data-menu="duomu-menu"]').click();
  await page.locator('#duomu-menu [data-act="crew-strip"]').click();
  assert.equal(await page.evaluate(() => localStorage.getItem("duomu.crewStrip.desktop")), "true");
  assert.equal(await page.evaluate(() => localStorage.getItem("duomu.crewStrip.mobile")), "false");

  // Resize back to 1280x800, pin task panel, and verify ResizeObserver recalculates dock top/height on toggle
  await page.setViewportSize({ width: 1280, height: 800 });
  await page.locator("#task-btn").click();
  await page.locator("#task-panel [data-task-control=pin]").click();
  await page.locator("#v-duomu[data-task-docked]").waitFor();

  const dockBefore = await page.evaluate(() => ({
    top: parseFloat(getComputedStyle(document.querySelector("#v-duomu")).getPropertyValue("--task-dock-top")),
    height: parseFloat(getComputedStyle(document.querySelector("#v-duomu")).getPropertyValue("--task-panel-height")),
    stripHeight: Math.round(document.querySelector(".crew-strip").getBoundingClientRect().height),
  }));
  assert.ok(dockBefore.stripHeight >= 40);

  await page.locator('[data-menu="duomu-menu"]').click();
  await page.locator('#duomu-menu [data-act="crew-strip"]').click();
  await page.waitForFunction((prevTop) => {
    const nextTop = parseFloat(getComputedStyle(document.querySelector("#v-duomu")).getPropertyValue("--task-dock-top"));
    return nextTop < prevTop - 30;
  }, dockBefore.top);

  const dockAfter = await page.evaluate(() => ({
    top: parseFloat(getComputedStyle(document.querySelector("#v-duomu")).getPropertyValue("--task-dock-top")),
    height: parseFloat(getComputedStyle(document.querySelector("#v-duomu")).getPropertyValue("--task-panel-height")),
  }));
  assert.ok(Math.abs((dockBefore.top - dockAfter.top) - dockBefore.stripHeight) <= 2,
    `dock top should shift up by strip height (${dockBefore.top} -> ${dockAfter.top}, strip=${dockBefore.stripHeight})`);
  assert.ok(Math.abs((dockAfter.height - dockBefore.height) - dockBefore.stripHeight) <= 2,
    `dock height should grow by strip height (${dockBefore.height} -> ${dockAfter.height}, strip=${dockBefore.stripHeight})`);
});
