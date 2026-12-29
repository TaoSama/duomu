// Native EventSource SSE Chromium regressions for unified top status & alert bar:
// - truncated `{pending:[], router:{status:"working"}}` and bare `{}` frames
// - authoritative recovery unmasking new `since` generations
// - Go `可于…后重试` / long dual-rule usage English localization (zero Chinese)
// - `primary_ready` non-dismissible action safety (no redundant X button)
import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import http from "node:http";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);
const webRoot = new URL("../../web/", import.meta.url);
const MIME = {
  html: "text/html; charset=utf-8",
  js: "text/javascript; charset=utf-8",
  css: "text/css; charset=utf-8",
  svg: "image/svg+xml",
  png: "image/png",
  json: "application/json",
};

let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const { chromium } = require(playwright);
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await chromium.launch(options);
});
after(async () => { await browser?.close(); });

async function startSSEServer(t) {
  const sseClients = new Set();
  const apiPosts = [];
  let sseMode = "live"; // "live" | "503" | "restarting" | "restarting35" | "bare200"
  let rejectRequests = 0;
  let restartingRequests = 0;
  let bare200Requests = 0;
  const stubAPI = {
    "/api/session": '{"ok":true}',
    "/api/state": '{"ok":true,"agents":[],"shells":[],"machines":[{"id":"hub","name":"hub","local":true,"online":true}]}',
    "/api/super": '{"router":{"status":"asleep","fallback":null},"entries":[],"workers":[],"pending":[],"pinned":[],"resource_alerts":[],"queued":0,"settings":{},"sources":{},"timers":[]}',
    "/api/super/settings": '{"policies":[],"settings":{}}',
    "/api/super/aliases": '{"machines":[]}',
    "/api/super/tasks": '{"tasks":[],"version":"0"}',
    "/api/models": '{"models":[],"efforts":[]}',
    "/api/ext": '{"extensions":[]}',
    "/api/external": '{"sessions":[]}',
    "/api/hubs": '{"hubs":[]}',
  };
  const server = http.createServer(async (req, res) => {
    const u = new URL(req.url, "http://127.0.0.1");
    if (req.method === "POST") apiPosts.push(u.pathname);
    if (u.pathname === "/sw.js") {
      res.writeHead(200, { "Content-Type": MIME.js });
      res.end("self.addEventListener('install',()=>self.skipWaiting());");
      return;
    }
    if (u.pathname === "/api/events") {
      if (sseMode === "503") {
        rejectRequests++;
        res.writeHead(503, { "Content-Type": MIME.json });
        res.end('{"error":"restarting"}');
        return;
      }
      if (sseMode === "restarting") {
        restartingRequests++;
        res.writeHead(200, { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" });
        res.end('retry: 50\nevent: restarting\ndata: {"reason":"upgrade","grace_ms":45000}\n\n');
        return;
      }
      if (sseMode === "restarting35") {
        restartingRequests++;
        res.writeHead(200, { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" });
        res.end('retry: 50\nevent: restarting\ndata: {"reason":"upgrade","grace_ms":35000}\n\n');
        return;
      }
      if (sseMode === "bare200") {
        bare200Requests++;
        res.writeHead(200, { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" });
        res.flushHeaders?.();
        res.end();
        return;
      }
      res.writeHead(200, { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" });
      res.write('event: state\ndata: {"ok":true,"agents":[],"shells":[],"machines":[{"id":"hub","name":"hub","local":true,"online":true}]}\n\n');
      sseClients.add(res);
      req.on("close", () => sseClients.delete(res));
      return;
    }
    if (stubAPI[u.pathname]) {
      res.writeHead(200, { "Content-Type": MIME.json });
      res.end(stubAPI[u.pathname]);
      return;
    }
    if (u.pathname.startsWith("/api/")) {
      res.writeHead(200, { "Content-Type": MIME.json });
      res.end("{}");
      return;
    }
    const rel = u.pathname === "/" ? "index.html" : u.pathname.replace(/^\/+/, "");
    try {
      const data = await readFile(new URL(rel, webRoot));
      res.writeHead(200, { "Content-Type": MIME[rel.split(".").pop()] || "application/octet-stream" });
      res.end(data);
    } catch {
      res.writeHead(404);
      res.end("not found");
    }
  });
  await new Promise((r) => server.listen(0, "127.0.0.1", r));
  t.after(async () => {
    for (const c of sseClients) c.end();
    server.closeAllConnections?.();
    await new Promise((r) => server.close(r));
  });
  return {
    origin: `http://127.0.0.1:${server.address().port}`,
    sseClients,
    apiPosts,
    emitSuper(payload) {
      const frame = `event: super\ndata: ${JSON.stringify(payload)}\n\n`;
      for (const c of sseClients) c.write(frame);
    },
    setRejectSSE(down) {
      sseMode = down ? "503" : "live";
    },
    setSSEMode(mode) {
      sseMode = mode;
    },
    get rejectRequests() { return rejectRequests; },
    get restartingRequests() { return restartingRequests; },
    get bare200Requests() { return bare200Requests; },
    resetModeCounts() { rejectRequests = 0; restartingRequests = 0; bare200Requests = 0; },
    emitRestartingAndClose(reason = "upgrade", graceMs = 45000, retryMs = 1000) {
      const frame = `retry: ${retryMs}\nevent: restarting\ndata: ${JSON.stringify({ reason, grace_ms: graceMs })}\n\n`;
      for (const c of [...sseClients]) {
        c.write(frame);
        c.end();
        sseClients.delete(c);
      }
    },
    dropAllSSE(retryMs = 0) {
      for (const c of [...sseClients]) {
        // Flush the retry directive before EOF. Destroying immediately can discard it.
        if (retryMs > 0) c.end(`retry: ${retryMs}\n\n`);
        else c.socket?.destroy();
        sseClients.delete(c);
      }
    },
  };
}

test("native SSE: truncated & bare {} frames keep snoozes/recall, authoritative recovery unmasks new since, EN hints & long-rule usage stay Chinese-free, and primary_ready omits redundant X", async (t) => {
  const srv = await startSSEServer(t);
  const context = await browser.newContext({
    viewport: { width: 1280, height: 860 },
    deviceScaleFactor: 2,
    locale: "en-US",
    colorScheme: "light",
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  t.after(() => context.close());
  const errors = [];
  await context.addInitScript(() => {
    localStorage.setItem("duomu.theme", "light");
    localStorage.setItem("duomu.lang", JSON.stringify("en"));
    localStorage.removeItem("duomu.topAlerts.snoozed.v1");
  });
  const page = await context.newPage();
  page.setDefaultTimeout(5000);
  page.on("pageerror", (err) => errors.push(err.message));
  await page.goto(`${srv.origin}/#/collie`, { waitUntil: "domcontentloaded" });
  t.after(() => assert.deepEqual(errors, [], "native SSE page errors"));

  const waitDeadline = Date.now() + 5000;
  while (srv.sseClients.size === 0 && Date.now() < waitDeadline) {
    await new Promise((r) => setTimeout(r, 25));
  }
  assert.ok(srv.sseClients.size >= 1, "native EventSource connected");

  const mkAlerts = (since = "2026-12-23T07:00:00.000Z", smReason = `连续失败 3 次（17:00–17:02）；使用方：飞书规则「${"a".repeat(26)} …」等 2 项；最近报错：上游返回 HTTP 502（上游网关异常）；建议：到「自动化 → 接入 → 小模型」或「接入 → 飞书 → 消息回复规则」切换模型`) => [
    {
      id: "resource:live1", dismiss_id: "resource:live1", machine_id: "hub", machine: "hub", kind: "resource_critical", severity: "danger",
      summary: "hub 资源危险（已暂停新派活）", reason: "可用内存 1.2 GiB / 32.0 GiB (3.8%)", since,
    },
    {
      id: "sm:live1", dismiss_id: "sm:live1", machine_id: "hub", machine: "hub", kind: "small_model_fail", severity: "danger",
      summary: "小模型调用失败：gw-502 / mini-502", reason: smReason, since,
    },
  ];
  const mkFallback = (resetHint, phase = "active") => ({
    phase, switch_gen: 1,
    primary: { kind: "claude", alias: "ccl5" },
    current: { kind: "agy", alias: "agyn" },
    current_slot_id: "fb_1", current_slot_number: 1,
    ready_dismissed_at: "0001-01-01T00:00:00Z",
    primary_cooldown_end: new Date(Date.now() + 3600_000).toISOString(),
    reset_hint: resetHint,
  });

  // 1) Verify Go `可于 ... 后重试` hints AND long dual-rule usage (both fixed Go & legacy `等 …`) stay Chinese-free in EN
  const legacyReason = `连续失败 3 次（17:00–17:02）；使用方：飞书规则「${"a".repeat(33)}」等 …；最近报错：上游返回 HTTP 502（上游网关异常）`;
  for (const [hint, reason] of [
    ["可于 today 23:50 后重试", undefined],
    ["today 23:50 后重试", legacyReason],
    ["03:02 UTC 后重试", undefined],
    ["可于 12月24日 09:00 后重试", undefined],
    ["今日 23:50 后重试", undefined],
    ["明日 01:08 后重试", undefined],
    ["11:02 UTC (in 3h15m) 后重试。", undefined],
  ]) {
    srv.emitSuper({ entries: [], workers: [], pending: [], pinned: [], resource_alerts: mkAlerts("2026-12-23T07:00:00.000Z", reason), router: { status: "idle", fallback: mkFallback(hint) } });
    await page.locator('.ta-row[data-alert-id="router:failover"]').waitFor({ state: "visible" });
    await page.waitForFunction(() => {
      const main = document.querySelector('.ta-row[data-alert-id="router:failover"] .ta-main');
      return main && (main.getAttribute("title") || "").includes("Primary reset hint:");
    });
    const audit = await page.evaluate(() => {
      const bar = document.querySelector("#resource-alert-bar");
      const attrs = [...bar.querySelectorAll("[title], [aria-label]")].map((el) => `${el.getAttribute("title") || ""} ${el.getAttribute("aria-label") || ""}`).join(" ");
      return { text: bar.innerText, attrs };
    });
    assert.doesNotMatch(audit.text, /[\u4e00-\u9fff]/, `EN native SSE text leaked Chinese (${hint}): ${audit.text}`);
    assert.doesNotMatch(audit.attrs, /[\u4e00-\u9fff]/, `EN native SSE title/aria leaked Chinese (${hint}): ${audit.attrs}`);
  }

  // 2) R4 P1#2: primary_ready exposes Keep backup & restore + Snooze, NEVER redundant X; snoozing never POSTs fallback/dismiss
  srv.emitSuper({ entries: [], workers: [], pending: [], pinned: [], resource_alerts: [], router: { status: "idle", fallback: mkFallback("", "primary_ready") } });
  await page.locator('.ta-row[data-alert-id="router:failover"] [data-fallback-action="dismiss"]').waitFor({ state: "visible" });
  assert.equal(await page.locator('.ta-row[data-alert-id="router:failover"] [data-ta-dismiss], .ta-row[data-alert-id="router:failover"] [data-resource-dismiss]').count(), 0, "primary_ready must not render redundant X");
  await page.locator('.ta-row[data-alert-id="router:failover"] [data-ta-snooze-open]').click();
  await page.locator('.ta-row[data-alert-id="router:failover"] [data-ta-pick="15m"]').click();
  await page.locator("#resource-alert-bar").waitFor({ state: "hidden" });
  assert.equal(srv.apiPosts.includes("/api/super/router/fallback/dismiss"), false, "snoozing primary_ready must never POST fallback/dismiss");

  // Restore primary_ready and switch back to active + 2 alerts for truncated/bare {} frame checks
  await page.locator("#top-alert-recall-btn").click();
  await page.locator('.ta-pop [data-ta-act="restore"]').click();
  srv.emitSuper({ entries: [], workers: [], pending: [], pinned: [], resource_alerts: mkAlerts(), router: { status: "idle", fallback: mkFallback("可于 today 23:50 后重试") } });
  await page.locator('.ta-row[data-alert-id="resource:live1"]').waitFor({ state: "visible" });

  // 3) Snooze fatal (1h) and error (change) -> recall button shows 2
  await page.locator('.ta-row[data-alert-id="resource:live1"] [data-ta-snooze-open]').click();
  await page.locator('.ta-row[data-alert-id="resource:live1"] [data-ta-pick="1h"]').click();
  await page.locator('.ta-row[data-alert-id="sm:live1"] [data-ta-snooze-open]').click();
  await page.locator('.ta-row[data-alert-id="sm:live1"] [data-ta-pick="change"]').click();
  assert.equal((await page.locator("#top-alert-recall-btn .ta-recall-badge").innerText()).trim(), "2");

  // 4) Truncated super frame `{pending:[], router:{status:"working"}}` preserves snoozes, recall button, and active failover
  srv.emitSuper({ pending: [], router: { status: "working" } });
  await page.waitForTimeout(80);
  assert.equal(await page.locator("#top-alert-recall-btn").isVisible(), true);
  assert.equal((await page.locator("#top-alert-recall-btn .ta-recall-badge").innerText()).trim(), "2");
  assert.equal(await page.locator('.ta-row[data-alert-id="router:failover"]').isVisible(), true);
  assert.equal(await page.locator('.ta-row[data-alert-id="resource:live1"]').count(), 0);
  assert.equal(await page.locator('.ta-row[data-alert-id="sm:live1"]').count(), 0);

  // 5) Bare `{}` super frame STILL preserves snoozes and recall button
  srv.emitSuper({});
  await page.waitForTimeout(80);
  assert.equal(await page.locator("#top-alert-recall-btn").isVisible(), true);
  assert.equal((await page.locator("#top-alert-recall-btn .ta-recall-badge").innerText()).trim(), "2");

  // 6) Replay original alerts -> neither 1h nor change pops up early; recall popover has zero Chinese
  srv.emitSuper({ entries: [], workers: [], pending: [], pinned: [], resource_alerts: mkAlerts(), router: { status: "idle", fallback: mkFallback("可于 today 23:50 后重试") } });
  await page.waitForTimeout(80);
  assert.equal(await page.locator('.ta-row[data-alert-id="resource:live1"]').count(), 0);
  assert.equal(await page.locator('.ta-row[data-alert-id="sm:live1"]').count(), 0);
  await page.locator("#top-alert-recall-btn").click();
  await page.locator(".ta-pop:not([hidden]) .ta-recall-row").first().waitFor({ state: "visible" });
  assert.doesNotMatch(await page.locator(".ta-pop").innerText(), /[\u4e00-\u9fff]/);

  // 7) Authoritative recovery frame clears snoozes, then new since alert pops up immediately
  srv.emitSuper({ entries: [], workers: [], pending: [], pinned: [], resource_alerts: [], router: { status: "idle", fallback: { phase: "" } } });
  await page.locator("#top-alert-recall-btn").waitFor({ state: "hidden" });
  await page.locator("#resource-alert-bar").waitFor({ state: "hidden" });

  srv.emitSuper({ entries: [], workers: [], pending: [], pinned: [], resource_alerts: [mkAlerts("2026-12-23T09:00:00.000Z")[0]], router: { status: "idle", fallback: { phase: "" } } });
  await page.locator('.ta-row[data-alert-id="resource:live1"][data-sev="fatal"]').waitFor({ state: "visible" });
  assert.equal(await page.locator("#top-alert-recall-btn").isVisible(), false);
});

test("native SSE: Hub restart/upgrade stays silent while real sustained outage alerts accurately in ZH and EN", async (t) => {
  for (const lang of ["zh", "en"]) {
    const srv = await startSSEServer(t);
    const context = await browser.newContext({
      viewport: { width: 1280, height: 860 },
      deviceScaleFactor: 2,
      locale: lang === "en" ? "en-US" : "zh-CN",
      colorScheme: "light",
      serviceWorkers: "block",
      reducedMotion: "reduce",
    });
    t.after(() => context.close());
    const errors = [];
    await context.addInitScript((lg) => {
      localStorage.setItem("duomu.theme", "light");
      localStorage.setItem("duomu.lang", JSON.stringify(lg));
      localStorage.removeItem("duomu.topAlerts.snoozed.v1");
      // Whether the page itself has seen the main stream deliver or fail.
      window.__sseUp = false;
      window.EventSource = class extends window.EventSource {
        constructor(url, options) {
          super(url, options);
          if (!String(url).startsWith("/api/events")) return;
          this.addEventListener("state", () => { window.__sseUp = true; });
          this.addEventListener("error", () => { window.__sseUp = false; });
        }
      };
    }, lang);
    const page = await context.newPage();
    page.setDefaultTimeout(6000);
    page.on("pageerror", (err) => errors.push(err.message));
    await page.clock.install();
    await page.goto(`${srv.origin}/#/collie`, { waitUntil: "domcontentloaded" });
    t.after(() => assert.deepEqual(errors, [], `native SSE restart errors (${lang})`));

    const waitSSE = async (wantConnected = true) => {
      const deadline = Date.now() + 5000;
      while ((wantConnected ? srv.sseClients.size === 0 : srv.sseClients.size > 0) && Date.now() < deadline) {
        await new Promise((r) => setTimeout(r, 25));
      }
      assert.equal(srv.sseClients.size > 0, wantConnected, `expected SSE connected=${wantConnected} (${lang})`);
      // The server knows first. The page starts its grace period when it sees
      // the change, so the fake clock must not move before that.
      await page.waitForFunction((want) => window.__sseUp === want, wantConnected);
    };
    await waitSSE(true);

    // Record every single appearance of sse:disconnected on #resource-alert-bar.
    await page.evaluate(() => {
      window.__sseAlertFlashes = 0;
      const bar = document.getElementById("resource-alert-bar");
      const check = () => {
        if (bar && !bar.hidden && bar.querySelector('[data-alert-id="sse:disconnected"]')) {
          window.__sseAlertFlashes++;
        }
      };
      new MutationObserver(check).observe(bar, { childList: true, subtree: true, attributes: true });
    });

    // 1) Planned Hub upgrade restart: Hub emits `event: restarting`, stays down briefly, then returns.
    srv.setRejectSSE(true);
    srv.emitRestartingAndClose("upgrade", 45000);
    await waitSSE(false);
    await page.clock.fastForward(4000);
    assert.equal(await page.evaluate(() => window.__sseAlertFlashes), 0, `planned Hub restart must not flash disconnect alert (${lang})`);

    srv.setRejectSSE(false);
    await page.clock.fastForward(2500);
    await waitSSE(true);
    assert.equal(await page.evaluate(() => window.__sseAlertFlashes), 0, `planned Hub restart reconnect must have 0 flashes (${lang})`);

    // 2) Brief unannounced drop (no restarting frame): reconnects within 15s grace -> 0 flashes!
    srv.setRejectSSE(true);
    srv.dropAllSSE();
    await waitSSE(false);
    await page.clock.fastForward(5000);
    assert.equal(await page.evaluate(() => window.__sseAlertFlashes), 0, `transient drop inside 15s grace must stay silent (${lang})`);
    srv.setRejectSSE(false);
    await page.clock.fastForward(2500);
    await waitSSE(true);
    assert.equal(await page.evaluate(() => window.__sseAlertFlashes), 0, `brief unannounced restart must have 0 flashes (${lang})`);

    // 3) Real sustained outage past 15s grace -> MUST surface red error alert in correct language, then clear on recovery!
    srv.setRejectSSE(true);
    srv.dropAllSSE();
    await waitSSE(false);
    await page.clock.fastForward(14000);
    assert.equal(await page.locator('.ta-row[data-alert-id="sse:disconnected"]').count(), 0, `still silent at 14s (${lang})`);

    await page.clock.fastForward(2000);
    const sseRow = page.locator('.ta-row[data-alert-id="sse:disconnected"][data-sev="error"]');
    await sseRow.waitFor({ state: "visible" });
    const rowText = await sseRow.innerText();
    if (lang === "zh") {
      assert.match(rowText, /实时连接已断开，正在重连/);
      assert.match(rowText, /立即重连/);
    } else {
      assert.match(rowText, /Real-time connection lost — reconnecting/);
      assert.match(rowText, /Reconnect/);
      assert.doesNotMatch(rowText, /[\u4e00-\u9fff]/, `English SSE disconnect row leaked Chinese: ${rowText}`);
    }

    // Recovery clears banner immediately
    srv.setRejectSSE(false);
    await page.locator('.ta-row[data-alert-id="sse:disconnected"] [data-ta-reconnect]').click();
    await waitSSE(true);
    await sseRow.waitFor({ state: "hidden" });

    // 4) Broken planned upgrade (past 45s planned grace): silent at 20s, alerts after 45s!
    srv.setRejectSSE(true);
    srv.emitRestartingAndClose("upgrade", 45000);
    await waitSSE(false);
    await page.clock.fastForward(20000);
    assert.equal(await page.locator('.ta-row[data-alert-id="sse:disconnected"]').count(), 0, `planned restart stays silent at 20s (${lang})`);
    await page.clock.fastForward(26000);
    await sseRow.waitFor({ state: "visible" });

    // Recover before adversarial P1-1 / P1-2 scenarios
    srv.setSSEMode("live");
    await page.locator('.ta-row[data-alert-id="sse:disconnected"] [data-ta-reconnect]').click();
    await waitSSE(true);
    await sseRow.waitFor({ state: "hidden" });

    // 5) P1-1: repeated reconnects that only receive `event: restarting` + EOF must NOT extend the 45s deadline!
    srv.resetModeCounts();
    srv.setSSEMode("restarting");
    srv.emitRestartingAndClose("upgrade", 45000, 50);
    await waitSSE(false);
    // Let native EventSource reconnect (retry: 50ms wall clock) and receive >= 5 restarting + EOF responses over ~40s fake clock
    for (let step = 1; step <= 5; step++) {
      const deadline = Date.now() + 3000;
      while (srv.restartingRequests < step && Date.now() < deadline) {
        await new Promise((r) => setTimeout(r, 20));
      }
      assert.ok(srv.restartingRequests >= step, `expected restarting reconnect #${step}, got ${srv.restartingRequests} (${lang})`);
      await page.clock.fastForward(8000);
    }
    assert.equal(await page.locator('.ta-row[data-alert-id="sse:disconnected"]').count(), 0, `still silent at 40s (${lang})`);
    await page.clock.fastForward(6000);
    await sseRow.waitFor({ state: "visible" });

    // Recover cleanly (native EventSource with retry: 50ms auto-reconnects and clears the banner)
    srv.setSSEMode("live");
    await waitSSE(true);
    await sseRow.waitFor({ state: "hidden" });

    // 6) P1-2: bare HTTP 200 SSE headers + immediate EOF at 5s must NOT clear the 45s planned restart grace!
    srv.resetModeCounts();
    srv.setSSEMode("503");
    srv.emitRestartingAndClose("upgrade", 45000, 50);
    await waitSSE(false);
    await page.clock.fastForward(4500);
    srv.setSSEMode("bare200");
    await page.clock.fastForward(2000);
    const bareDeadline = Date.now() + 3000;
    while (srv.bare200Requests < 1 && Date.now() < bareDeadline) {
      await new Promise((r) => setTimeout(r, 20));
    }
    assert.ok(srv.bare200Requests >= 1, `expected >= 1 bare 200 reconnect, got ${srv.bare200Requests} (${lang})`);
    srv.setSSEMode("503");
    // Advance to t=22.5s (16s after bare 200): MUST stay silent inside original 45s planned grace!
    await page.clock.fastForward(16000);
    assert.equal(await page.locator('.ta-row[data-alert-id="sse:disconnected"]').count(), 0, `bare 200 must not downgrade 45s grace to 15s (${lang})`);
    // Advance past 45s: MUST surface disconnect alert!
    await page.clock.fastForward(24000);
    await sseRow.waitFor({ state: "visible" });

    // Recover before R2 P1-2 (fast-forward past 2s JS reconnect timer so it auto-recovers cleanly)
    srv.setSSEMode("live");
    await page.clock.fastForward(2500);
    await waitSSE(true);
    await sseRow.waitFor({ state: "hidden" });

    // 7) R2 P1-2: disconnect unannounced for ~10s, THEN receive first decaying `restarting(grace_ms=35000)` + EOF ->
    // deadline must anchor at min(now + 35s, t0 + 45s) = t0 + 45s (silent at 37s and 43s, alerts at 45s-46s) even with repeats!
    srv.resetModeCounts();
    srv.setSSEMode("503");
    const t0 = await page.evaluate(() => Date.now());
    srv.dropAllSSE(50);
    await waitSSE(false);
    // Let native EventSource (retry: 50ms) hit 503 -> readyState=CLOSED -> JS 2s retry loop takes over
    const waitCount = async (getter, min, label) => {
      const deadline = Date.now() + 3000;
      while (getter() < min && Date.now() < deadline) {
        await new Promise((r) => setTimeout(r, 20));
      }
      assert.ok(getter() >= min, `expected ${label} >= ${min}, got ${getter()} (${lang})`);
    };
    await waitCount(() => srv.rejectRequests, 1, "initial 503 reject");
    // Step deterministically until >= 9.5s have elapsed on the page clock while server returns 503
    while ((await page.evaluate(() => Date.now())) - t0 < 9500) {
      await new Promise((r) => setTimeout(r, 30)); // let async /api/session in onerror settle before fastForward
      const nextReject = srv.rejectRequests + 1;
      await page.clock.fastForward(2050);
      await waitCount(() => srv.rejectRequests, nextReject, "503 retry");
    }
    // Now switch server to returning decaying remaining grace_ms=35000 + EOF (and repeats)
    await new Promise((r) => setTimeout(r, 30));
    srv.setSSEMode("restarting35");
    await page.clock.fastForward(2050);
    await waitCount(() => srv.restartingRequests, 3, "delayed restarting(35000)");
    const elapsedAfterR35 = (await page.evaluate(() => Date.now())) - t0;
    assert.ok(elapsedAfterR35 >= 10000 && elapsedAfterR35 < 15000, `expected delayed restarting around 10-14s, got ${elapsedAfterR35}ms (${lang})`);
    // Advance to exact t0 + 37s: MUST stay silent (previously alerted early at 35s!)
    await page.clock.fastForward(Math.max(1000, 37000 - elapsedAfterR35));
    assert.equal(await page.locator('.ta-row[data-alert-id="sse:disconnected"]').count(), 0, `delayed restarting(35000) must stay silent at 37s (${lang})`);
    // Advance to exact t0 + 43s: still silent inside t0 + 45s window!
    const elapsedAt37 = (await page.evaluate(() => Date.now())) - t0;
    await page.clock.fastForward(Math.max(500, 43000 - elapsedAt37));
    assert.equal(await page.locator('.ta-row[data-alert-id="sse:disconnected"]').count(), 0, `delayed restarting(35000) must stay silent at 43s (${lang})`);
    // Advance past t0 + 45s (to t0 + 46.5s): MUST surface disconnect alert!
    const elapsedAt43 = (await page.evaluate(() => Date.now())) - t0;
    await page.clock.fastForward(Math.max(1000, 46500 - elapsedAt43));
    await sseRow.waitFor({ state: "visible" });
  }
});
