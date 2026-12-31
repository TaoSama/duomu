import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { readFile } from "node:fs/promises";
import { after, before, test } from "node:test";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const demoDir = process.env.DUOMU_TEST_DEMO_DIR;
const require = createRequire(import.meta.url);
const origin = "https://collie-stale-error-test.example";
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

async function mountStaleErrorDemo(context) {
  const demo = await readFile(new URL("demo.js", assets), "utf8");
  const confirmWorker = {
    name: "larkx-confirm-me",
    kind: "codex",
    machine: "",
    status: "idle",
    recovery: "error",
    last_error: "找不到会话记录",
    failed_trigger: "t9801",
    conv: "larkx:oc_confirm_me",
    conv_name: "Self Confirm",
    thread: "ext:larkx:oc_confirm_me",
    pane_id: "w-lark:p9801",
    created_at: "2026-12-30T13:22:49Z",
  };
  const normalWorker = {
    name: "larkx-normal-fail",
    kind: "claude",
    machine: "",
    status: "idle",
    recovery: "error",
    last_error: "HTTP 503",
    failed_trigger: "t9802",
    conv: "larkx:oc_normal_fail",
    conv_name: "Normal Fail",
    thread: "ext:larkx:oc_normal_fail",
    pane_id: "w-lark:p9802",
    created_at: "2026-12-30T13:20:00Z",
  };
  const keepWorker = {
    name: "larkx-keep-fail",
    kind: "claude",
    machine: "",
    status: "idle",
    recovery: "error",
    last_error: "HTTP 500",
    failed_trigger: "t9803",
    conv: "larkx:oc_keep_fail",
    conv_name: "Keep Fail",
    thread: "ext:larkx:oc_keep_fail",
    pane_id: "w-lark:p9803",
    created_at: "2026-12-30T13:19:00Z",
  };
  const confirmCard = {
    id: "e-confirm-done",
    role: "collie",
    thread: "chat:main",
    text: "没取到专属助手 larkx-confirm-me（Self Confirm）的回答（找不到会话记录）。",
    ref: "larkx-confirm-me",
    tone: "error",
    retry_trigger: "t9801",
    retry_ext: "larkx",
    retry_conv: "larkx:oc_confirm_me",
    at: "2026-12-30T12:49:00Z",
  };
  const normalCard = {
    id: "e-retry-normal",
    role: "collie",
    thread: "chat:main",
    text: "专属助手 larkx-normal-fail（Normal Fail）出错。",
    ref: "larkx-normal-fail",
    tone: "error",
    retry_trigger: "t9802",
    retry_ext: "larkx",
    retry_conv: "larkx:oc_normal_fail",
    at: "2026-12-30T13:20:10Z",
  };
  const stopBeforeReplyCard = {
    id: "e-stop-before-reply",
    role: "collie",
    thread: "chat:main",
    text: "「Self Chat」在回复前已停止，这条请求未发回外部会话。",
    ref: "larkx-stopped-demo",
    tone: "error",
    retry_trigger: "t9804",
    retry_ext: "larkx",
    retry_conv: "larkx:oc_stopped_demo",
    at: "2026-12-30T13:21:00Z",
  };
  const keepCard = {
    id: "e-keep-fail",
    role: "collie",
    thread: "chat:main",
    text: "专属助手 larkx-keep-fail（Keep Fail）出错。",
    ref: "larkx-keep-fail",
    tone: "error",
    retry_trigger: "t9803",
    retry_ext: "larkx",
    retry_conv: "larkx:oc_keep_fail",
    at: "2026-12-30T13:19:10Z",
  };

  let fixture = demo.replace("  const pinnedIds", `
    agents.push(
      agent({ pane_id: "w-lark:p9801", workspace_id: "w-lark", name: "larkx-confirm-me", kind: "codex", status: "idle", is_agent: true, cwd: "/tmp/demo" }),
      agent({ pane_id: "w-lark:p9802", workspace_id: "w-lark", name: "larkx-normal-fail", kind: "claude", status: "idle", is_agent: true, cwd: "/tmp/demo" }),
      agent({ pane_id: "w-lark:p9803", workspace_id: "w-lark", name: "larkx-keep-fail", kind: "claude", status: "idle", is_agent: true, cwd: "/tmp/demo" }),
    );
    workers.unshift(${JSON.stringify(confirmWorker)}, ${JSON.stringify(normalWorker)}, ${JSON.stringify(keepWorker)});
    entries.push(${JSON.stringify(confirmCard)}, ${JSON.stringify(normalCard)}, ${JSON.stringify(stopBeforeReplyCard)}, ${JSON.stringify(keepCard)});
    window.__staleRetryCalls = [];
    const pinnedIds`);

  fixture = fixture.replace(
    'if (p === "/api/super/conv/retry-channel" && method === "POST") {',
    `if (p === "/api/super/conv/retry-channel" && method === "POST") {
      window.__staleRetryCalls.push(body);
      if (body.trigger_id === "t9801") {
        for (const w of workers) {
          if (w && w.failed_trigger === "t9801") { w.recovery = ""; w.failed_trigger = ""; w.last_error = ""; }
        }
        for (const e of entries) {
          if (e && e.retry_trigger === "t9801") { delete e.retry_trigger; delete e.retry_ext; delete e.retry_conv; }
        }
        pushAll();
        return json({ error: "这个确认动作已经办过了，无需再重试" }, 409);
      }`,
  );
  fixture = fixture.replace(
    "router: { alive: true,",
    `router: { fallback: {
      phase: "active",
      current_slot_id: "backup1",
      current_slot_number: 1,
      primary: { kind: "claude", machine: "", alias: "ccl-main" },
      current: { kind: "codex", machine: "", alias: "codex-b1" },
      slots: [
        { id: "backup1", kind: "codex", machine: "", alias: "codex-b1", number: 1, status: "active" },
        { id: "backup2", kind: "antigravity", machine: "", alias: "agy-b2", number: 2, status: "healthy" },
      ],
    }, alive: true,`,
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

async function pickAnyRetryChannel(page) {
  // Compatible with both #pick-pop .po[role="option"] (fix/conv-retry-actions-inline)
  // and legacy #conv-retry-menu [data-conv-retry-pick], without hardcoding channel IDs or counts.
  const pickerOption = page.locator('#pick-pop .po[role="option"]:not([disabled]):not(.disabled)');
  const legacyOption = page.locator("#conv-retry-menu [data-conv-retry-pick]:not([disabled])");
  await Promise.race([
    pickerOption.first().waitFor({ state: "visible" }).catch(() => {}),
    legacyOption.first().waitFor({ state: "visible" }).catch(() => {}),
  ]);
  if (await pickerOption.first().isVisible()) {
    await pickerOption.first().click();
    return;
  }
  await legacyOption.first().click();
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
  await mountStaleErrorDemo(context);
  if (mobile) await context.addInitScript(() => localStorage.setItem("duomu.crewStrip.mobile", "true"));
  await context.addInitScript((lg) => {
    localStorage.setItem("duomu.theme", "light");
    localStorage.removeItem("duomu.skin");
    localStorage.setItem("duomu.lang", JSON.stringify(lg));
  }, lang);
  const page = await context.newPage();
  page.setDefaultTimeout(5000);
  page.on("pageerror", (err) => errors.push(err.message));
  t.after(() => assert.deepEqual(errors, [], `${width}/${lang}: page errors`));
  return page;
}

for (const vp of [
  { name: "desktop-1440", width: 1440, height: 900, mobile: false },
  { name: "mobile-390", width: 390, height: 844, mobile: true },
]) {
  for (const lang of [vp.mobile ? "en" : "zh"]) {
    test(`stale error chip & card retry button clear on already-done confirm and accepted retry (${vp.name}/${lang})`, async (t) => {
      const page = await openPage(t, { ...vp, lang });
      await page.goto(origin + "/#/duomu", { waitUntil: "networkidle" });

      // 1. Already-executed owner confirm: clicking retry shows bilingual "already done" toast
      //    and SSE update clears both the top red error chip and the card retry button.
      const confirmChip = page.locator('#crew a.chip.tier-error[href="#/p/w-lark%3Ap9801"]');
      const confirmCrewRetry = page.locator('#crew button.chip.tier-error-act[data-trigger="t9801"]');
      const confirmCardRetry = page.locator('.say [data-id="e-confirm-done"] button[data-conv-retry-menu][data-trigger="t9801"]');
      await confirmChip.waitFor({ state: "visible" });
      await confirmCrewRetry.waitFor({ state: "visible" });
      await confirmCardRetry.waitFor({ state: "visible" });

      await confirmCrewRetry.click();
      await pickAnyRetryChannel(page);
      await page.waitForFunction(() => window.__staleRetryCalls.length === 1);

      const toast = page.locator(".toast.attn").last();
      await toast.waitFor({ state: "visible" });
      const toastText = (await toast.textContent() || "").trim();
      if (lang === "en") {
        assert.equal(hasChinese(toastText), false, `EN already-done toast leaked Chinese: ${toastText}`);
        assert.match(toastText, /already/i, `EN already-done toast unexpected: ${toastText}`);
      } else {
        assert.match(toastText, /已经办过了/, `ZH already-done toast unexpected: ${toastText}`);
      }

      await confirmChip.waitFor({ state: "detached" });
      await confirmCrewRetry.waitFor({ state: "detached" });
      await confirmCardRetry.waitFor({ state: "detached" });

      // 2. Accepted retry clears BOTH the top red chip and the card retry button for t9802,
      //    while unrelated failure t9803 remains visible!
      const normalChip = page.locator('#crew a.chip.tier-error[href="#/p/w-lark%3Ap9802"]');
      const normalCardRetry = page.locator('.say [data-id="e-retry-normal"] button[data-conv-retry-menu][data-trigger="t9802"]');
      const keepChip = page.locator('#crew a.chip.tier-error[href="#/p/w-lark%3Ap9803"]');
      const keepCardRetry = page.locator('.say [data-id="e-keep-fail"] button[data-conv-retry-menu][data-trigger="t9803"]');
      await normalChip.waitFor({ state: "visible" });
      await normalCardRetry.waitFor({ state: "visible" });
      await keepChip.waitFor({ state: "visible" });
      await keepCardRetry.waitFor({ state: "visible" });

      await normalCardRetry.evaluate((el) => el.scrollIntoView({ block: "center" }));
      await normalCardRetry.click();
      await pickAnyRetryChannel(page);
      await page.waitForFunction(() => window.__staleRetryCalls.length === 2);

      await normalChip.waitFor({ state: "detached" });
      await normalCardRetry.waitFor({ state: "detached" });
      // Unrelated failure must stay visible!
      assert.equal(await keepChip.isVisible(), true);
      assert.equal(await keepCardRetry.isVisible(), true);

      // 3. Stop-before-reply card uses conversation display name (never internal worker name)
      //    and renders fully localized English in EN UI.
      const stopCard = page.locator('.say [data-id="e-stop-before-reply"]');
      await stopCard.evaluate((el) => el.scrollIntoView({ block: "center" }));
      await stopCard.waitFor({ state: "visible" });
      const stopText = (await stopCard.locator(".chat-quote-body").textContent() || "").trim();
      assert.equal(stopText.includes("larkx-stopped-demo"), false, `stop card leaked internal worker name: ${stopText}`);
      assert.equal(stopText.includes("Self Chat"), true, `stop card missing display name: ${stopText}`);
      if (lang === "en") {
        assert.equal(hasChinese(stopText), false, `EN stop card leaked Chinese: ${stopText}`);
        assert.match(stopText, /stopped before replying/i);
      } else {
        assert.match(stopText, /在回复前已停止/);
      }
    });
  }
}
