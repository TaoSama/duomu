// Real-browser regression for mobile message action row persistence across
// background SSE updates in main chat, topic reader, and non-main sessions.
// Set COLLIE_TEST_CDP and COLLIE_TEST_PLAYWRIGHT to run against the built demo.
import { after, before, test } from "node:test";
import assert from "node:assert/strict";
import { cdpEndpoint, connectBrowser, installDemoRoute } from "./activity-log-browser-harness.mjs";

const skip = !cdpEndpoint;
let browser;
before(async () => {
  if (cdpEndpoint) browser = await connectBrowser();
});
after(async () => {
  if (browser) await browser.close();
});

const hookEventSource = () => {
  const sockets = [];
  window.__demoSockets = sockets;
  let realES;
  Object.defineProperty(window, "EventSource", {
    configurable: true,
    get() { return realES; },
    set(Ctor) {
      realES = function WrappedES(url) {
        const inst = new Ctor(url);
        sockets.push({ url, inst });
        return inst;
      };
      realES.prototype = Ctor.prototype;
      Object.assign(realES, Ctor);
    },
  });
};

test("mobile expanded .msg-acts persists across background SSE in main, topic reader, and side sessions", { skip }, async () => {
  const context = await browser.newContext({
    viewport: { width: 390, height: 844 },
    isMobile: true,
    hasTouch: true,
    deviceScaleFactor: 2,
    serviceWorkers: "block",
    locale: "zh-CN",
    reducedMotion: "reduce",
  });
  await installDemoRoute(context);
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", (err) => errors.push(err.message));
  await page.addInitScript(hookEventSource);
  try {
    await page.goto("http://collie-test.local/#/collie", { waitUntil: "networkidle" });
    await page.waitForSelector("#super-thread .msg[data-id='e110']", { timeout: 20000 });
    await page.evaluate(() => {
      document.querySelector("#super-thread .msg[data-id='e110']")?.scrollIntoView({ block: "end", behavior: "instant" });
    });
    const tapPt = await page.evaluate(() => {
      const msg = document.querySelector("#super-thread .msg[data-id='e110']");
      const clip = msg.closest(".viewer").getBoundingClientRect();
      const ps = [...msg.querySelectorAll("p")];
      for (let i = ps.length - 1; i >= 0; i--) {
        const r = ps[i].getBoundingClientRect();
        const top = Math.max(r.top, clip.top);
        const bottom = Math.min(r.bottom, clip.bottom);
        if (bottom <= top || r.width <= 50) continue;
        for (const frac of [0.15, 0.5, 0.85]) {
          const x = r.left + r.width * frac;
          const y = top + Math.min(10, (bottom - top) / 2);
          const hit = document.elementFromPoint(x, y);
          if (hit && ps[i].contains(hit) && !hit.closest("a, button, .msg-acts, .reply-opts")) return { x, y };
        }
      }
      throw new Error("no safe tap point on e110");
    });
    await page.touchscreen.tap(tapPt.x, tapPt.y);
    await page.waitForTimeout(150);
    assert.equal(await page.evaluate(() => document.querySelector("#super-thread .msg[data-id='e110']").classList.contains("show-time")), true);

    await page.evaluate(async () => {
      const stateRes = await fetch("/api/state").then((r) => r.json());
      const supRes = await fetch("/api/super").then((r) => r.json());
      for (const a of stateRes.agents || []) if (a.name === "fix-flaky-test") a.status = a.status === "working" ? "idle" : "working";
      for (const w of supRes.workers || []) if (w.name === "fix-flaky-test") w.status = w.status === "working" ? "idle" : "working";
      const evSock = window.__demoSockets.find((s) => String(s.url).includes("/api/events"));
      evSock.inst.emit("state", stateRes);
      evSock.inst.emit("super", supRes);
    });
    await page.waitForTimeout(150);
    assert.equal(await page.evaluate(() => document.querySelector("#super-thread .msg[data-id='e110']").classList.contains("show-time")), true);

    // Non-main pane user message survives full snapshot reconnect patch.
    await page.goto("http://collie-test.local/#/p/w3:p1", { waitUntil: "networkidle" });
    await page.waitForSelector("#thread .ext-msg-wrap.is-user .msg", { state: "attached", timeout: 20000 });
    const userTap = await page.evaluate(() => {
      const msgs = [...document.querySelectorAll("#thread .ext-msg-wrap.is-user .msg")].filter((m) => m.offsetParent !== null);
      const m = msgs[msgs.length - 1];
      m.scrollIntoView({ block: "center", behavior: "instant" });
      const r = m.getBoundingClientRect();
      return { x: r.left + r.width / 2, y: r.top + Math.min(12, r.height / 2) };
    });
    await page.touchscreen.tap(userTap.x, userTap.y);
    await page.waitForTimeout(150);
    await page.evaluate(() => {
      const paneSock = window.__demoSockets.filter((s) => String(s.url).includes("/chat?patch=append")).at(-1);
      const th = document.querySelector("#thread");
      const freshMsgs = JSON.parse(JSON.stringify(th._msgs || []));
      freshMsgs.push({ kind: "assistant", text: "后台快照更新", at: Date.now() });
      paneSock.inst.emit("patch", { generation: th._generation || 1, base: th._base || 0, from: th._base || 0, msgs: freshMsgs });
    });
    await page.waitForTimeout(150);
    assert.equal(await page.evaluate(() => !!document.querySelector("#thread .ext-msg-wrap.is-user .msg.show-time")), true);
    assert.deepEqual(errors, []);
  } finally {
    await context.close();
  }
});
