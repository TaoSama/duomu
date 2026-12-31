import assert from "node:assert/strict";
import { mkdir, readFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { join } from "node:path";
import { test } from "node:test";

const endpoint = process.env.COLLIE_TEST_CDP;
const screenshots = process.env.COLLIE_TEST_SCREENSHOTS;
const origin = "https://worker-startup-test.example";
const types = { html: "text/html", css: "text/css", js: "application/javascript", png: "image/png", svg: "image/svg+xml", webp: "image/webp", woff2: "font/woff2" };

const initial = `[collie] 1 new event

#t42 · chat:main · system · from collie · 05:12
  You are worker "demo", managed by Duomu (thread chat:main). Your task:

  修复启动等待提示
  ${"长路径/" + "x".repeat(240)}

  How this works:
  Report to Duomu on stdin.
`;
const followup = "[collie] 1 new event\n\n#t43 · chat:main · chat · 05:20\n  再补一个测试\n";
const quote = "[引用 1] 聊天消息 e42 · 你 · 05:20\n> 这是一条人工引用，必须保持原样";

async function verifyLayout(page) {
  const result = await page.evaluate(() => {
    const visible = [...document.querySelectorAll(".machine-instruction, .startup-hint, .msg.user")].filter((el) => el.getClientRects().length);
    const outside = visible.filter((el) => {
      const r = el.getBoundingClientRect();
      return r.left < -1 || r.right > innerWidth + 1;
    }).map((el) => el.className);
    const thread = document.querySelector("#thread");
    const hint = document.querySelector(".startup-hint");
    return { viewport: innerWidth, documentWidth: document.documentElement.scrollWidth,
      threadOverflow: thread ? thread.scrollWidth - thread.clientWidth : 0, outside,
      hintHeight: hint?.getBoundingClientRect().height || 0 };
  });
  assert.ok(result.documentWidth <= result.viewport + 1, JSON.stringify(result));
  assert.ok(result.threadOverflow <= 1, JSON.stringify(result));
  assert.ok(result.hintHeight <= 220, JSON.stringify(result));
  assert.deepEqual(result.outside, []);
}

test("worker instructions and startup guidance work at desktop and phone sizes", { skip: !endpoint, timeout: 180000 }, async () => {
  const require = createRequire(import.meta.url);
  const { chromium } = require(process.env.COLLIE_TEST_PLAYWRIGHT || "playwright");
  const browser = await chromium.connectOverCDP(endpoint, { noDefaults: true });
  const evidence = [];
  try {
    for (const [name, width, height] of [["desktop", 1360, 900], ["mobile", 390, 844]]) {
      const mobile = name === "mobile";
      const context = await browser.newContext({ viewport: { width, height }, isMobile: mobile, hasTouch: mobile,
        reducedMotion: "reduce", serviceWorkers: "block", locale: "zh-CN" });
      const errors = [];
      try {
        await context.route("**/*", async (route) => {
          const target = new URL(route.request().url());
          const path = target.pathname === "/demo/" ? "demo/index.html" : target.pathname.slice(1);
          const type = types[path.split(".").pop()];
          if (target.origin !== origin || !type || !/^(demo|img)\/[-\w./]+$/.test(path) || path.includes("..")) return route.fulfill({ status: 404 });
          let body = await readFile(new URL("../../docs/" + path, import.meta.url));
          if (path === "demo/demo.js") {
            let text = body.toString();
            const marker = 'if (m[3] === "chat") { this.emit("patch", { base: 0, from: 0, msgs: withSearchLocs(chats[id]), ...prior }); this.emit("live", liveOf(id)); return; }';
            assert.ok(text.includes(marker), "demo chat hook changed");
            text = text.replace(marker, `if (m[3] === "chat") {
              if (window.__startupTest !== undefined) {
                this.emit("meta", { status: "shell", structured: false });
                this.emit("log", { text: "Sensitive terminal DO-NOT-RENDER-TERMINAL" });
                if (window.__startupTest) this.emit("startup", { kind: window.__startupTest });
                this.emit("live", { status: "shell" });
                return;
              }
              this.emit("patch", { base: 0, from: 0, msgs: window.__instructionTestMessages || withSearchLocs(chats[id]), ...prior });
              this.emit("live", liveOf(id));
              return;
            }`);
            body = Buffer.from(text);
          }
          return route.fulfill({ contentType: type, body });
        });
        const page = await context.newPage();
        page.on("pageerror", (err) => errors.push(err.message));
        await page.addInitScript(({ initial, followup, quote }) => {
          const query = new URLSearchParams(location.search);
          if (query.has("startup-test")) window.__startupTest = query.get("startup-test");
          if (query.has("fold-test")) window.__instructionTestMessages = [
            { kind: "user", text: initial }, { kind: "user", text: followup }, { kind: "user", text: quote },
          ];
        }, { initial, followup, quote });
        const capture = async (feature) => {
          if (!screenshots) return;
          await mkdir(screenshots, { recursive: true });
          await page.screenshot({ path: join(screenshots, `${feature}-${name}.png`), animations: "disabled" });
        };

        await page.goto(origin + "/demo/?clean&fold-test=1#/p/w5%3Ap1");
        const instructions = page.locator("#thread details.machine-instruction");
        await instructions.first().waitFor();
        assert.equal(await instructions.count(), 2);
        assert.match(await instructions.nth(0).innerText(), /任务背景/);
        assert.match(await instructions.nth(1).innerText(), /追发指令/);
        assert.equal(await instructions.nth(0).evaluate((el) => el.open), false);
        await instructions.nth(0).locator("summary").click();
        assert.equal(await instructions.nth(0).evaluate((el) => el.open), true);
        assert.match(await instructions.nth(0).innerText(), /修复启动等待提示/);
        assert.doesNotMatch(await instructions.nth(0).innerText(), /How this works|You are worker|\[collie\]/);
        await instructions.nth(0).locator("summary").click();
        assert.equal(await instructions.nth(0).evaluate((el) => el.open), false);
        await instructions.nth(0).locator("summary").click();
        assert.equal(await page.locator("#thread .msg.user").count(), 1);
        assert.match(await page.locator("#thread .msg.user").innerText(), /人工引用/);
        await verifyLayout(page);
        await capture("instructions-open");

        for (const [kind, copy] of [["login", "需要登录"], ["trust", "目录信任"], ["error", "启动命令报错"]]) {
          await page.goto(origin + `/demo/?clean&startup-test=${kind}#/p/w5%3Ap1`);
          const hint = page.locator("#thread .startup-hint");
          try {
            await hint.waitFor();
          } catch (err) {
            const debug = await page.evaluate(() => ({ url: location.href, startup: window.__startupTest,
              hasController: !!window.duomuPaneStartup, thread: document.querySelector("#thread")?.innerText,
              state: document.querySelector("#thread")?._startupWatch ? { kind: document.querySelector("#thread")._startupWatch.kind } : null }));
            console.error("STARTUP_DEBUG=" + JSON.stringify(debug) + " PAGE_ERRORS=" + JSON.stringify(errors));
            throw err;
          }
          assert.match(await hint.innerText(), new RegExp(copy));
          assert.doesNotMatch(await page.locator("#thread").innerText(), /DO-NOT-RENDER-TERMINAL|Sensitive terminal/);
          await verifyLayout(page);
          if (kind === "login") await capture("startup-login");
          await hint.locator("[data-startup-screen]").click();
          await page.waitForFunction(() => document.querySelector("#viewer")?.dataset.mode === "screen");
          assert.equal(await page.locator("#mode-seg [data-mode=screen].on").count(), 1);
          await page.locator("#mode-seg [data-mode=chat]").click();
          await page.waitForFunction(() => document.querySelector("#viewer")?.dataset.mode === "chat");
          await page.locator("#thread .startup-hint").waitFor();
        }

        if (!mobile) { // the wait goes by the clock, not by the screen
          assert.deepEqual(errors, []);
          evidence.push({ viewport: `${width}x${height}`, fold: true, diagnostics: ["login", "trust", "error"], timeout: false,
            screenButton: true, pageerrors: errors.length, overflow: 0 });
          continue;
        }
        const started = Date.now();
        await page.goto(origin + "/demo/?clean&startup-test=#/p/w5%3Ap1");
        const timeout = page.locator("#thread .startup-hint");
        await timeout.waitFor({ timeout: 24000 });
        assert.ok(Date.now() - started >= 19000, "timeout hint appeared before the 20-second wait");
        assert.match(await timeout.innerText(), /20 秒/);
        await verifyLayout(page);
        await capture("startup-timeout");
        await timeout.locator("[data-startup-screen]").click();
        await page.waitForFunction(() => document.querySelector("#viewer")?.dataset.mode === "screen");
        assert.deepEqual(errors, []);
        evidence.push({ viewport: `${width}x${height}`, fold: true, diagnostics: ["login", "trust", "error"], timeout: true,
          screenButton: true, pageerrors: errors.length, overflow: 0 });
      } finally {
        await context.close();
      }
    }
    console.log("BROWSER_EVIDENCE=" + JSON.stringify(evidence));
  } finally {
    await browser.close();
  }
});
