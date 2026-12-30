// Real-browser regression suite for same-frame user scroll vs. programmatic
// followBottom writeTop() yanking and all programmatic scroll invariants.
import assert from "node:assert/strict";
import { createServer } from "node:http";
import { createRequire } from "node:module";
import { existsSync, readFileSync, statSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { join, extname, normalize } from "node:path";
import { test } from "node:test";

const playwrightPath = process.env.COLLIE_TEST_PLAYWRIGHT;
const canRunBrowser = !!playwrightPath;
const webRoot = fileURLToPath(new URL("../../../web/", import.meta.url));
const harnessScript = readFileSync(fileURLToPath(new URL("./harness.js", import.meta.url)), "utf8");

const MIME = {
  ".html": "text/html; charset=utf-8",
  ".js": "text/javascript; charset=utf-8",
  ".css": "text/css; charset=utf-8",
  ".svg": "image/svg+xml",
  ".png": "image/png",
  ".woff2": "font/woff2",
  ".json": "application/json",
  ".webmanifest": "application/manifest+json",
};

function withServer(run) {
  const server = createServer((req, res) => {
    const url = new URL(req.url, "http://harness");
    if (url.pathname === "/__e2e/harness.js") {
      res.setHeader("content-type", MIME[".js"]);
      return res.end(harnessScript);
    }
    const rel = decodeURIComponent(url.pathname.slice(1)) || "index.html";
    const file = normalize(join(webRoot, rel));
    if (!file.startsWith(webRoot) || !existsSync(file) || !statSync(file).isFile()) {
      res.statusCode = 404;
      return res.end("not found: " + rel);
    }
    res.setHeader("content-type", MIME[extname(file)] || "application/octet-stream");
    let body = readFileSync(file);
    if (rel === "index.html") {
      body = body.toString("utf8").replace("<head>", '<head>\n<script src="/__e2e/harness.js"></script>');
    }
    res.end(body);
  });
  return new Promise((resolve, reject) => {
    server.listen(0, "127.0.0.1", async () => {
      const origin = `http://127.0.0.1:${server.address().port}`;
      try { await run(origin); resolve(); } catch (e) { reject(e); } finally { server.close(); }
    });
  });
}

async function launchPage(chromium, viewport, { mobile = false, initScript = null } = {}) {
  const executablePath = process.env.COLLIE_TEST_CHROMIUM;
  const browser = await chromium.launch(executablePath ? { executablePath } : undefined);
  const context = await browser.newContext({ viewport, isMobile: mobile, hasTouch: mobile });
  if (initScript) await context.addInitScript(initScript);
  const page = await context.newPage();
  const cdp = await context.newCDPSession(page);
  const errors = [];
  page.on("pageerror", (e) => errors.push("pageerror: " + e.message));
  page.on("console", (m) => { if (m.type() === "error") errors.push("console: " + m.text()); });
  return {
    browser, context, page, cdp, errors,
    async goto(origin) {
      await page.goto(origin + "/#/collie", { waitUntil: "load" });
      await page.waitForFunction(() => document.querySelector("#app") && !document.querySelector("#app").hidden, null, { timeout: 8000 });
      await page.evaluate(() => window.__e2e.nextFrame());
    },
    close: () => browser.close(),
  };
}

const distToBottom = (page) => page.evaluate(() => {
  const s = window.__e2e.dom.scroller();
  return Math.round(s.scrollHeight - s.scrollTop - s.clientHeight);
});

const pushTailMessage = async (page, text) => {
  const id = await page.evaluate((body) => {
    const e = window.__e2e;
    const entry = e.talkEntry("collie", body);
    const list = [...e.raw.entries, entry];
    e.setEntries(list);
    e.setRead(e.buildRead(entry.id));
    return entry.id;
  }, text);
  await page.locator(`#super-thread .msg[data-id="${id}"]`).waitFor({ state: "attached" });
  await page.evaluate(() => window.__e2e.nextFrame());
  return id;
};

// Wait for the 200ms scroll idle timer to settle (signaled by a real DOM/RAF check
// after idle window expires) and verify a fresh tail message does not yank.
async function waitPastIdle(page) {
  await page.evaluate(() => new Promise((resolve) => {
    const start = performance.now();
    const tick = () => {
      if (performance.now() - start >= 260) requestAnimationFrame(() => requestAnimationFrame(resolve));
      else requestAnimationFrame(tick);
    };
    requestAnimationFrame(tick);
  }));
}

test("real wheel, keyboard PageUp, and scrollbar drag after followBottom writeTop are never yanked back",
  { skip: !canRunBrowser }, async () => {
    const { chromium } = createRequire(import.meta.url)(playwrightPath);
    await withServer(async (origin) => {
      const h = await launchPage(chromium, { width: 1280, height: 800 });
      const { page } = h;
      try {
        await h.goto(origin);
        await page.evaluate(() => window.__e2e.dom.seedConversation(40));
        await page.evaluate(() => window.__e2e.nextFrame());
        assert.ok(await distToBottom(page) <= 1, "starts pinned at bottom");

        // Baseline: while user is idle, new messages keep following bottom.
        await pushTailMessage(page, "空闲时到达的新消息应自动跟到底部。");
        assert.ok(await distToBottom(page) <= 1, "idle user keeps following bottom");

        // 1. Real mouse wheel colliding in the same frame as a programmatic writeTop.
        const box = await page.locator("#v-duomu .viewer.chatbg").boundingBox();
        await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
        await page.evaluate(() => {
          const s = window.__e2e.dom.scroller();
          window.__sawUserMove = false;
          const onScroll = () => {
            if (s.scrollHeight - s.scrollTop - s.clientHeight > 120) {
              window.__sawUserMove = true;
              s.removeEventListener("scroll", onScroll);
            }
          };
          s.addEventListener("scroll", onScroll, { passive: true });
          s.addEventListener("wheel", () => {
            const e = window.__e2e;
            const entry = e.talkEntry("collie", "同帧到达触发 writeTop 的消息（wheel）。\n".repeat(4));
            const list = [...e.raw.entries, entry];
            e.setEntries(list);
            e.setRead(e.buildRead(entry.id));
          }, { capture: true, once: true });
        });
        await page.mouse.wheel(0, -360);
        await page.waitForFunction(() => window.__sawUserMove === true, null, { timeout: 3000 });
        await waitPastIdle(page);
        await pushTailMessage(page, "用户滚走后再来的消息不应把视口拉回底部。");
        assert.ok(await distToBottom(page) > 120, `real wheel scroll was yanked back: dist=${await distToBottom(page)}`);

        // Return to bottom via real jump button before next gesture check.
        await page.locator("#super-jump:not([hidden])").click();
        await page.waitForFunction(() => {
          const s = window.__e2e.dom.scroller();
          return s.scrollHeight - s.scrollTop - s.clientHeight <= 1;
        }, null, { timeout: 4000 });
        await waitPastIdle(page);

        // 2. Real keyboard PageUp colliding in the same frame as writeTop.
        await page.evaluate(() => {
          const s = window.__e2e.dom.scroller();
          s.tabIndex = -1;
          s.focus({ preventScroll: true });
          window.__sawUserMove = false;
          const onScroll = () => {
            if (s.scrollHeight - s.scrollTop - s.clientHeight > 120) {
              window.__sawUserMove = true;
              s.removeEventListener("scroll", onScroll);
            }
          };
          s.addEventListener("scroll", onScroll, { passive: true });
          s.addEventListener("keydown", () => {
            const e = window.__e2e;
            const entry = e.talkEntry("collie", "同帧到达触发 writeTop 的消息（PageUp）。\n".repeat(4));
            const list = [...e.raw.entries, entry];
            e.setEntries(list);
            e.setRead(e.buildRead(entry.id));
          }, { capture: true, once: true });
        });
        await page.keyboard.press("PageUp");
        await page.waitForFunction(() => window.__sawUserMove === true, null, { timeout: 3000 });
        await waitPastIdle(page);
        await pushTailMessage(page, "键盘翻页后再来的消息不应拉回底部。");
        assert.ok(await distToBottom(page) > 120, `PageUp scroll was yanked back: dist=${await distToBottom(page)}`);

        // Return to bottom via real jump button before scrollbar drag check.
        await page.locator("#super-jump:not([hidden])").click();
        await page.waitForFunction(() => {
          const s = window.__e2e.dom.scroller();
          return s.scrollHeight - s.scrollTop - s.clientHeight <= 1;
        }, null, { timeout: 4000 });
        await waitPastIdle(page);

        // 3. Scrollbar drag starting right AFTER writeTop() in the same frame
        // (before the programmatic scroll event dispatches) must not be yanked back.
        await page.evaluate(() => new Promise((resolve) => {
          const s = window.__e2e.dom.scroller();
          const e = window.__e2e;
          const entry = e.talkEntry("collie", "同帧到达触发 writeTop 的消息（scrollbar）。\n".repeat(4));
          e.raw.entries = [...e.raw.entries, entry];
          e.raw.read = e.buildRead(entry.id);
          e.push();
          // Runs in the same rAF immediately after bgFrame's renderSuper -> writeTop(),
          // while programmaticPending > 0 and before the async scroll task fires.
          requestAnimationFrame(async () => {
            s.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, isPrimary: true, pointerType: "mouse" }));
            const scrolled = new Promise((done) => s.addEventListener("scroll", done, { once: true }));
            s.scrollTop = Math.max(0, s.scrollTop - 320);
            await scrolled;
            s.dispatchEvent(new PointerEvent("pointerup", { bubbles: true, isPrimary: true, pointerType: "mouse" }));
            resolve();
          });
        }));
        await waitPastIdle(page);
        await pushTailMessage(page, "拖滚动条后再来的消息不应拉回底部。");
        assert.ok(await distToBottom(page) > 120, `scrollbar drag was yanked back: dist=${await distToBottom(page)}`);

        assert.deepEqual(h.errors, []);
      } finally {
        await h.close();
      }
    });
  });

test("real touch swipe & inertia on mobile 390x844 after followBottom writeTop is never yanked back",
  { skip: !canRunBrowser }, async () => {
    const { chromium } = createRequire(import.meta.url)(playwrightPath);
    await withServer(async (origin) => {
      const h = await launchPage(chromium, { width: 390, height: 844 }, { mobile: true });
      const { page, cdp } = h;
      try {
        await h.goto(origin);
        await page.evaluate(() => window.__e2e.dom.seedConversation(40));
        await page.evaluate(() => window.__e2e.nextFrame());
        assert.ok(await distToBottom(page) <= 1, "mobile starts pinned at bottom");

        const box = await page.locator("#v-duomu .viewer.chatbg").boundingBox();
        const x = Math.round(box.x + box.width / 2);
        const startY = Math.round(box.y + 180);

        // 1. User begins dragging upward with a real touch; a live SSE message
        // arrives while the finger is still down (near bottom) and must not
        // yank the viewport back to the tail or cancel userActive.
        await cdp.send("Input.dispatchTouchEvent", {
          type: "touchStart",
          touchPoints: [{ x, y: startY, id: 1 }],
        });
        await cdp.send("Input.dispatchTouchEvent", {
          type: "touchMove",
          touchPoints: [{ x, y: startY + 40, id: 1 }],
        });
        await pushTailMessage(page, "手指正在拖动时到达的 SSE 消息。\n".repeat(4));
        await cdp.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
        await waitPastIdle(page);
        await pushTailMessage(page, "触屏拖动松手后再来的消息不应拉回底部。");
        assert.ok(await distToBottom(page) > 100, `real touch drag was yanked back: dist=${await distToBottom(page)}`);

        // 2. Return to bottom, then verify a real fast touch swipe + momentum
        // settles cleanly above the bottom and is never pulled back.
        await page.locator("#super-jump:not([hidden])").click();
        await page.waitForFunction(() => {
          const s = window.__e2e.dom.scroller();
          return s.scrollHeight - s.scrollTop - s.clientHeight <= 1;
        }, null, { timeout: 4000 });
        await cdp.send("Input.dispatchTouchEvent", {
          type: "touchStart",
          touchPoints: [{ x, y: startY, id: 2 }],
        });
        for (let i = 1; i <= 5; i++) {
          await cdp.send("Input.dispatchTouchEvent", {
            type: "touchMove",
            touchPoints: [{ x, y: startY + i * 50, id: 2 }],
          });
        }
        await cdp.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
        await page.waitForFunction(() => {
          const s = window.__e2e.dom.scroller();
          return s.scrollHeight - s.scrollTop - s.clientHeight > 120;
        }, null, { timeout: 3000 });
        await waitPastIdle(page);
        await pushTailMessage(page, "触屏惯性滑动后再来的消息不应拉回底部。");
        assert.ok(await distToBottom(page) > 120, `real touch inertia swipe was yanked back: dist=${await distToBottom(page)}`);
        assert.deepEqual(h.errors, []);
      } finally {
        await h.close();
      }
    });
  });

test("programmatic scrolls keep their intended mode across send, jump-to-latest, search, keyboard jump, smooth scroll, late growth, column resize, and mobile keyboard",
  { skip: !canRunBrowser }, async () => {
    const { chromium } = createRequire(import.meta.url)(playwrightPath);
    await withServer(async (origin) => {
      // Desktop / foldable checks: send, jump-to-latest, search + keyboard Enter jump, smooth scroll, late growth, column width resize.
      const h = await launchPage(chromium, { width: 1280, height: 800 });
      const { page } = h;
      try {
        await h.goto(origin);
        const ids = await page.evaluate(() => window.__e2e.dom.seedConversation(45));
        await page.evaluate(() => window.__e2e.nextFrame());
        const box = await page.locator("#v-duomu .viewer.chatbg").boundingBox();

        // 1. Send message from scrolled-up position jumps to bottom and resumes following.
        await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
        await page.mouse.wheel(0, -600);
        await page.waitForFunction(() => {
          const s = window.__e2e.dom.scroller();
          return s.scrollHeight - s.scrollTop - s.clientHeight > 200;
        }, null, { timeout: 3000 });
        await waitPastIdle(page);
        await page.locator("#super-input").fill("发送一条测试消息以验证跳到底部");
        await page.locator("#super-input").press("Enter");
        await page.waitForFunction(() => {
          const s = window.__e2e.dom.scroller();
          return s.scrollHeight - s.scrollTop - s.clientHeight <= 1;
        }, null, { timeout: 4000 });
        await pushTailMessage(page, "发送后跟进的新消息必须仍自动跟底。");
        assert.ok(await distToBottom(page) <= 1, "send keeps following-bottom");

        // 2. "Jump to latest" button returns to bottom and resumes following.
        await page.mouse.wheel(0, -600);
        await page.locator("#super-jump:not([hidden])").waitFor({ state: "visible" });
        await waitPastIdle(page);
        await page.locator("#super-jump").click();
        await page.waitForFunction(() => {
          const s = window.__e2e.dom.scroller();
          return s.scrollHeight - s.scrollTop - s.clientHeight <= 1;
        }, null, { timeout: 4000 });
        await pushTailMessage(page, "点击回到最新后新消息仍自动跟底。");
        assert.ok(await distToBottom(page) <= 1, "jump-to-latest keeps following-bottom");

        // 3 & 4 & 5. Search jump triggered by Enter key (smooth scroll mid-flight must not self-cancel).
        const targetId = ids[6];
        await page.locator("#super-search-btn").click();
        await page.locator("#super-search[open]").waitFor({ state: "visible" });
        await page.locator("#super-search-input").fill("条目 e7：");
        await page.waitForFunction(() => {
          const btns = [...document.querySelectorAll("#super-search-list button")];
          const meta = document.querySelector("#super-search-meta")?.textContent?.trim();
          return btns.length === 1 && btns[0].textContent.includes("条目 e7：") && Boolean(meta);
        }, null, { timeout: 4000 });
        await page.locator("#super-search-input").press("Enter");
        await page.waitForFunction((id) => {
          const el = window.__e2e.dom.msgEl(id);
          const s = window.__e2e.dom.scroller();
          if (!el || !s) return false;
          const r = el.getBoundingClientRect();
          const sr = s.getBoundingClientRect();
          return r.top >= sr.top && r.bottom <= sr.bottom;
        }, targetId, { timeout: 5000 });
        await waitPastIdle(page);
        const targetTopBefore = await page.evaluate((id) => window.__e2e.dom.metrics(id).top, targetId);
        await pushTailMessage(page, "搜索跳到旧消息后，新消息不应把阅读位置拉走。");
        const targetTopAfter = await page.evaluate((id) => window.__e2e.dom.metrics(id).top, targetId);
        assert.ok(Math.abs(targetTopAfter - targetTopBefore) <= 2,
          `search keyboard jump lost anchor: ${targetTopBefore} -> ${targetTopAfter}`);

        // Return to bottom for growth + column-width tests.
        await page.locator("#super-jump:not([hidden])").click();
        await page.waitForFunction(() => {
          const s = window.__e2e.dom.scroller();
          return s.scrollHeight - s.scrollTop - s.clientHeight <= 1;
        }, null, { timeout: 4000 });

        // 6. Late image/content growth keeps following-bottom.
        const beforeH = await page.evaluate(() => window.__e2e.dom.scroller().scrollHeight);
        await page.evaluate((id) => window.__e2e.dom.growInside(id, 240), ids.at(-1));
        await page.waitForFunction((prev) => {
          const s = window.__e2e.dom.scroller();
          return s.scrollHeight > prev && s.scrollHeight - s.scrollTop - s.clientHeight <= 1;
        }, beforeH, { timeout: 3000 });
        await pushTailMessage(page, "图片晚加载撑高后仍自动跟底。");
        assert.ok(await distToBottom(page) <= 1, "late content growth keeps following-bottom");

        // 7. Column width changes (file pane toggle + foldable unfold/fold widths).
        await page.evaluate(() => {
          document.querySelector("#app").classList.add("has-file");
          window.dispatchEvent(new Event("resize"));
        });
        await page.evaluate(() => window.__e2e.nextFrame());
        await page.evaluate(() => {
          document.querySelector("#app").classList.remove("has-file");
          window.dispatchEvent(new Event("resize"));
        });
        await page.evaluate(() => window.__e2e.nextFrame());
        for (const w of [710, 390, 710, 1280]) {
          await page.setViewportSize({ width: w, height: 844 });
          await page.evaluate(() => window.__e2e.nextFrame());
        }
        await waitPastIdle(page);
        await pushTailMessage(page, "折叠屏开合与列宽变化后仍自动跟底。");
        assert.ok(await distToBottom(page) <= 1, `column width resize broke following-bottom: dist=${await distToBottom(page)}`);

        assert.deepEqual(h.errors, []);
      } finally {
        await h.close();
      }

      // 8. Mobile keyboard open & dismiss (visualViewport shrink + restore) keeps following-bottom.
      const mh = await launchPage(chromium, { width: 390, height: 844 }, {
        mobile: true,
        initScript: () => {
          const viewport = Object.assign(new EventTarget(), { height: 844, offsetTop: 0, scale: 1 });
          Object.defineProperty(window, "visualViewport", { value: viewport, configurable: true });
        },
      });
      try {
        await mh.goto(origin);
        await mh.page.evaluate(() => window.__e2e.dom.seedConversation(40));
        await mh.page.evaluate(() => window.__e2e.nextFrame());
        assert.ok(await distToBottom(mh.page) <= 1, "mobile keyboard test starts at bottom");

        await mh.page.evaluate(() => {
          Object.assign(window.visualViewport, { height: 500, offsetTop: 0 });
          window.visualViewport.dispatchEvent(new Event("resize"));
          window.dispatchEvent(new Event("resize"));
        });
        await mh.page.evaluate(() => window.__e2e.nextFrame());
        assert.ok(await distToBottom(mh.page) <= 1, "keyboard open keeps bottom");

        await mh.page.evaluate(() => {
          Object.assign(window.visualViewport, { height: 844, offsetTop: 0 });
          window.visualViewport.dispatchEvent(new Event("resize"));
          window.dispatchEvent(new Event("resize"));
        });
        await mh.page.evaluate(() => window.__e2e.nextFrame());
        await waitPastIdle(mh.page);
        await pushTailMessage(mh.page, "手机键盘收起后新消息仍自动跟底。");
        assert.ok(await distToBottom(mh.page) <= 1, `mobile keyboard dismiss broke following-bottom: dist=${await distToBottom(mh.page)}`);
        assert.deepEqual(mh.errors, []);
      } finally {
        await mh.close();
      }
    });
  });
