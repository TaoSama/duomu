// Real-browser regression tests for the inbox reply-box emoji panel:
// - Single-pick dismissal (click & Enter) on desktop and mobile
// - Text & cursor placement preserved after insertion
// - Mobile keyboard focus preserved (never pops up when closed, never blurs when open)
// - Outside click & Escape still dismiss cleanly
// - First open loads only visible first-screen emojis (not entire catalog),
//   scroll hydrates offscreen emojis, and reopening triggers zero duplicate downloads
// - Message reaction emoji dialog continues to work and close on pick
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import http from "node:http";
import { createRequire } from "node:module";
import path from "node:path";
import { after, before, test } from "node:test";
import { deflateSync } from "node:zlib";
import { demoDir } from "./activity-log-browser-harness.mjs";

const playwrightPath = process.env.COLLIE_TEST_PLAYWRIGHT;
if (!playwrightPath) throw new Error("Run sh scripts/check.sh --component frontend or set COLLIE_TEST_PLAYWRIGHT.");

const pw = createRequire(import.meta.url)(playwrightPath);

function crc32(buf) {
  let c = 0xffffffff;
  for (let i = 0; i < buf.length; i++) {
    c ^= buf[i];
    for (let k = 0; k < 8; k++) c = (c >>> 1) ^ (c & 1 ? 0xedb88320 : 0);
  }
  return (c ^ 0xffffffff) >>> 0;
}
function pngChunk(type, data) {
  const len = Buffer.alloc(4);
  len.writeUInt32BE(data.length, 0);
  const t = Buffer.from(type, "ascii");
  const crc = Buffer.alloc(4);
  crc.writeUInt32BE(crc32(Buffer.concat([t, data])), 0);
  return Buffer.concat([len, t, data, crc]);
}
function makeTinyPNG(r, g, b) {
  const w = 16, h = 16;
  const raw = Buffer.alloc((w * 4 + 1) * h);
  for (let y = 0; y < h; y++) {
    const row = y * (w * 4 + 1);
    raw[row] = 0;
    for (let x = 0; x < w; x++) {
      const p = row + 1 + x * 4;
      raw[p] = r; raw[p + 1] = g; raw[p + 2] = b; raw[p + 3] = 255;
    }
  }
  const ihdr = Buffer.alloc(13);
  ihdr.writeUInt32BE(w, 0); ihdr.writeUInt32BE(h, 4); ihdr[8] = 8; ihdr[9] = 6;
  return Buffer.concat([
    Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]),
    pngChunk("IHDR", ihdr),
    pngChunk("IDAT", deflateSync(raw)),
    pngChunk("IEND", Buffer.alloc(0)),
  ]);
}

const EMOJI_COUNT = 120;
const PNGS = Array.from({ length: EMOJI_COUNT }, (_, i) => makeTinyPNG((i * 37) % 255, (i * 73) % 255, (i * 113) % 255));
const EMOJIS = Array.from({ length: EMOJI_COUNT }, (_, i) => ({
  key: `EMOJI_${i + 1}`,
  label: `表情${i + 1}`,
  url: `/api/inbox/avatar?ext=larkx&u=${encodeURIComponent(`https://sf3-cn.feishucdn.com/obj/lark-reaction-cn/emoji_${i + 1}.png`)}&sig=s${i + 1}`,
}));
const RECENT = EMOJIS.slice(0, 6).map((e) => e.key);

const MIME = {
  ".html": "text/html; charset=utf-8",
  ".js": "application/javascript; charset=utf-8",
  ".css": "text/css; charset=utf-8",
  ".svg": "image/svg+xml",
  ".png": "image/png",
  ".woff2": "font/woff2",
  ".json": "application/json",
};

const demoJS = readFileSync(path.join(demoDir, "demo.js"), "utf8");
let avatarHits = [];
let preloadHits = 0;
let preloadMode = "ok"; // ok | empty | 500 | timeout
let avatarDelayMs = 0;
let avatarInflight = 0;
let avatarMaxInflight = 0;
let failAvatars = false;
let server;
let baseUrl;
let browser;

before(async () => {
  server = http.createServer((req, res) => {
    const u = new URL(req.url, "http://127.0.0.1");
    if (u.pathname === "/api/inbox/emoji-preload") {
      preloadHits++;
      if (preloadMode === "empty") {
        res.writeHead(200, { "Content-Type": "application/json", "Cache-Control": "no-store" });
        res.end(JSON.stringify({ urls: [] }));
        return;
      }
      if (preloadMode === "500") {
        res.writeHead(500, { "Content-Type": "application/json", "Cache-Control": "no-store" });
        res.end(JSON.stringify({ error: "boom" }));
        return;
      }
      if (preloadMode === "timeout") {
        const timer = setTimeout(() => { if (!res.writableEnded) res.end(); }, 20000);
        req.on("close", () => clearTimeout(timer));
        return;
      }
      res.writeHead(200, { "Content-Type": "application/json", "Cache-Control": "no-store" });
      res.end(JSON.stringify({ urls: EMOJIS.slice(0, 36).map((e) => e.url) }));
      return;
    }
    if (u.pathname === "/api/inbox/avatar") {
      const raw = u.searchParams.get("u") || "";
      const m = raw.match(/emoji_(\d+)\.png$/);
      const idx = m ? Math.max(0, Math.min(EMOJI_COUNT - 1, Number(m[1]) - 1)) : 0;
      avatarHits.push({ idx, url: req.url, failed: failAvatars });
      avatarInflight++;
      if (avatarInflight > avatarMaxInflight) avatarMaxInflight = avatarInflight;
      let done = false;
      const finish = () => { if (!done) { done = true; avatarInflight = Math.max(0, avatarInflight - 1); } };
      res.on("close", finish);
      const send = () => {
        if (res.writableEnded || res.destroyed) return finish();
        if (failAvatars) {
          res.writeHead(502, { "Content-Type": "text/plain", "Cache-Control": "no-store" });
          res.end("Bad Gateway");
          return finish();
        }
        res.writeHead(200, {
          "Content-Type": "image/png",
          "Cache-Control": "private, max-age=31536000, immutable",
          "Vary": "Cookie, Authorization",
          "X-Content-Type-Options": "nosniff",
        });
        res.end(PNGS[idx]);
        finish();
      };
      if (avatarDelayMs > 0) {
        const t = setTimeout(send, avatarDelayMs);
        req.on("close", () => { clearTimeout(t); finish(); });
      } else {
        send();
      }
      return;
    }
    if (u.pathname === "/demo.js") {
      const patch = `
;(() => {
  const fetchDemo = window.fetch.bind(window);
  const lark = { topic_mode: false, emoji: ${JSON.stringify(EMOJIS)}, recent_emoji: ${JSON.stringify(RECENT)} };
  window.fetch = async (input, init) => {
    const url = new URL(input, location.href);
    if (url.pathname === "/api/inbox/emoji-preload") {
      return window.__realFetch(input, init);
    }
    if (url.pathname === "/api/inbox/lark-action") {
      window.__larkActions = (window.__larkActions || []);
      try { window.__larkActions.push(JSON.parse(init?.body || "{}")); } catch {}
      return Response.json({});
    }
    const resp = await fetchDemo(input, init);
    if (url.pathname === "/api/inbox/conv" && !url.searchParams.has("preview") && (!init?.method || init.method === "GET")) {
      const id = url.searchParams.get("id");
      if (id === "larkx:oc_5" || id === "larkx:oc_1") {
        const d = await resp.json();
        return Response.json({
          ...d,
          conv: { ...d.conv, ext: "larkx", name: id === "larkx:oc_5" ? "示例私聊" : "示例群聊" },
          lark,
        });
      }
    }
    return resp;
  };
})();
`;
      res.writeHead(200, { "Content-Type": "application/javascript; charset=utf-8" });
      res.end(demoJS + patch);
      return;
    }
    const rel = u.pathname === "/" ? "index.html" : u.pathname.replace(/^\/+/, "");
    const full = path.resolve(demoDir, rel);
    if (!full.startsWith(demoDir + path.sep) && full !== demoDir) { res.writeHead(403); res.end(); return; }
    try {
      const body = readFileSync(full);
      res.writeHead(200, { "Content-Type": MIME[path.extname(full)] || "application/octet-stream", "Cache-Control": "no-cache" });
      res.end(body);
    } catch {
      res.writeHead(404); res.end();
    }
  });
  await new Promise((r) => server.listen(0, "127.0.0.1", r));
  baseUrl = `http://127.0.0.1:${server.address().port}`;
  browser = await pw.chromium.launch();
});

after(async () => {
  await browser?.close();
  server?.close();
});

async function openChat(t, { mobile }) {
  const context = await browser.newContext({
    viewport: mobile ? { width: 390, height: 844 } : { width: 1440, height: 900 },
    deviceScaleFactor: 2,
    isMobile: mobile,
    hasTouch: mobile,
    serviceWorkers: "block",
    locale: "zh-CN",
    timezoneId: "Asia/Shanghai",
  });
  t.after(() => context.close());
  await context.addInitScript(() => {
    window.__realFetch = window.fetch.bind(window);
    localStorage.setItem("duomu.theme", JSON.stringify("light"));
    localStorage.setItem("duomu.lang", "zh");
  });
  const page = await context.newPage();
  page.setDefaultTimeout(12000);
  const errors = [];
  page.on("pageerror", (err) => errors.push(err.message));
  page.on("console", (msg) => { if (msg.type() === "error") errors.push(msg.text()); });

  await page.goto(`${baseUrl}/#/auto/inbox`);
  await page.addStyleTag({ content: ".demo-badge { display: none !important; }" });
  await page.locator('.inbox-row[data-conv="larkx:oc_5"]').click();
  await page.locator(".conv-card [data-inline-emoji]:not([disabled])").waitFor();
  await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
  return { page, errors };
}

test("desktop: single pick closes panel, preserves text & cursor, Enter closes, and reopen triggers zero duplicate downloads", async (t) => {
  avatarHits = [];
  const { page, errors } = await openChat(t, { mobile: false });
  const input = page.locator(".conv-card [data-conv-input]");
  const trigger = page.locator(".conv-card [data-inline-emoji]");

  await input.fill("前旧后");
  await input.evaluate((el) => { el.focus(); el.setSelectionRange(1, 2); });

  // 1. Open and pick first emoji -> closes immediately, text & cursor exact.
  await trigger.click();
  await page.locator(".inline-emoji-picker:popover-open").waitFor();
  const firstOpenHits = avatarHits.length;
  assert.ok(firstOpenHits <= 42, `first open should load only visible first screen, got ${firstOpenHits} hits`);

  await page.locator(".inline-emoji-picker:popover-open .inline-emoji-recent button").first().click();
  await page.locator(".inline-emoji-picker:popover-open").waitFor({ state: "detached" });
  assert.equal(await trigger.getAttribute("aria-expanded"), "false");

  const after1 = await input.evaluate((el) => ({
    value: el.value, start: el.selectionStart, end: el.selectionEnd, focused: document.activeElement === el,
  }));
  assert.deepEqual(after1, { value: "前[表情1]后", start: 6, end: 6, focused: true });

  // 2. Reopen for second emoji -> zero new image downloads!
  const hitsBeforeReopen = avatarHits.length;
  await trigger.click();
  await page.locator(".inline-emoji-picker:popover-open").waitFor();
  await page.waitForTimeout(150);
  assert.equal(avatarHits.length, hitsBeforeReopen, "reopening picker must not re-download emoji images");

  // Scroll down to verify offscreen emojis hydrate on demand.
  await page.evaluate(() => {
    const scroller = document.querySelector(".inline-emoji-picker:popover-open .inline-emoji-all");
    scroller.scrollTop = scroller.scrollHeight;
    scroller.dispatchEvent(new Event("scroll"));
  });
  await page.waitForFunction(() => {
    const btns = [...document.querySelectorAll(".inline-emoji-picker:popover-open .inline-emoji-all button")];
    const lastImg = btns.at(-1)?.querySelector("img.im-emoji");
    return Boolean(lastImg && lastImg.complete && lastImg.naturalWidth > 0);
  });

  // Pick second emoji -> closes immediately, inserts right after first emoji.
  await page.locator(".inline-emoji-picker:popover-open .inline-emoji-recent button").nth(1).click();
  await page.locator(".inline-emoji-picker:popover-open").waitFor({ state: "detached" });
  const after2 = await input.evaluate((el) => ({ value: el.value, start: el.selectionStart, end: el.selectionEnd }));
  assert.deepEqual(after2, { value: "前[表情1][表情2]后", start: 11, end: 11 });

  // 3. Keyboard selection (Enter) also closes immediately and leaves cursor after emoji.
  await trigger.focus();
  await page.keyboard.press("Enter");
  await page.locator(".inline-emoji-picker:popover-open").waitFor();
  await page.keyboard.press("Enter");
  await page.locator(".inline-emoji-picker:popover-open").waitFor({ state: "detached" });
  const afterKey = await input.evaluate((el) => ({ value: el.value, start: el.selectionStart, end: el.selectionEnd }));
  assert.deepEqual(afterKey, { value: "前[表情1][表情2][表情1]后", start: 16, end: 16 });

  // 4. Escape and clicking outside still close without losing text.
  await trigger.click();
  await page.locator(".inline-emoji-picker:popover-open").waitFor();
  await page.keyboard.press("Escape");
  await page.locator(".inline-emoji-picker:popover-open").waitFor({ state: "detached" });

  await trigger.click();
  await page.locator(".inline-emoji-picker:popover-open").waitFor();
  await page.locator(".conv-head").click();
  await page.locator(".inline-emoji-picker:popover-open").waitFor({ state: "detached" });
  assert.equal(await input.inputValue(), "前[表情1][表情2][表情1]后");

  // 5. Message reaction emoji dialog still works and closes on pick.
  await page.locator("#inbox-detail [data-lark-message]").first().dispatchEvent("contextmenu", { bubbles: true, cancelable: true });
  await page.locator("dialog.lark-inbox-menu[open] [data-lark-more]").click();
  await page.locator("dialog.lark-inbox-menu.lark-emoji-dialog[open] .lark-emoji-recent button").first().click();
  await page.locator("dialog.lark-inbox-menu[open]").waitFor({ state: "hidden" });
  const actions = await page.evaluate(() => window.__larkActions || []);
  assert.ok(actions.some((a) => a.action === "reaction" && a.key === "EMOJI_1"));

  assert.deepEqual(errors, []);
});

test("mobile: single pick closes panel and preserves pre-open keyboard focus state (both closed and open)", async (t) => {
  avatarHits = [];
  const { page, errors } = await openChat(t, { mobile: true });
  const input = page.locator(".conv-card [data-conv-input]");
  const trigger = page.locator(".conv-card [data-inline-emoji]");

  await input.fill("甲乙");
  await input.evaluate((el) => { el.setSelectionRange(1, 1); el.blur(); });

  // Case A: keyboard was CLOSED (input blurred). Tap smiley -> tap emoji -> closes, cursor right after, input stays blurred!
  await trigger.tap();
  await page.locator(".inline-emoji-picker:popover-open").waitFor();
  await page.locator(".inline-emoji-picker:popover-open .inline-emoji-recent button").first().tap();
  await page.locator(".inline-emoji-picker:popover-open").waitFor({ state: "detached" });
  const stateClosed = await input.evaluate((el) => ({
    value: el.value, start: el.selectionStart, end: el.selectionEnd, focused: document.activeElement === el,
  }));
  assert.deepEqual(stateClosed, { value: "甲[表情1]乙", start: 6, end: 6, focused: false });

  // Case B: keyboard was OPEN (input focused). Tap smiley -> input stays focused -> tap emoji -> closes, input stays focused!
  await input.evaluate((el) => { el.focus(); el.setSelectionRange(6, 6); });
  await trigger.tap();
  await page.locator(".inline-emoji-picker:popover-open").waitFor();
  const focusedWhileOpen = await input.evaluate((el) => document.activeElement === el);
  assert.equal(focusedWhileOpen, true, "tapping smiley on mobile must not blur focused input");

  await page.locator(".inline-emoji-picker:popover-open .inline-emoji-recent button").nth(2).tap();
  await page.locator(".inline-emoji-picker:popover-open").waitFor({ state: "detached" });
  const stateOpen = await input.evaluate((el) => ({
    value: el.value, start: el.selectionStart, end: el.selectionEnd, focused: document.activeElement === el,
  }));
  assert.deepEqual(stateOpen, { value: "甲[表情1][表情3]乙", start: 11, end: 11, focused: true });

  // Reopen in same chat AND switch to another chat: zero duplicate emoji downloads!
  const hitsBeforeSwitch = avatarHits.length;
  await page.locator(".conv-card [data-conv-close]").tap();
  await page.locator('.inbox-row[data-conv="larkx:oc_1"]').tap();
  await page.locator(".conv-card [data-inline-emoji]:not([disabled])").waitFor();
  await page.locator(".conv-card [data-inline-emoji]").tap();
  await page.locator(".inline-emoji-picker:popover-open").waitFor();
  await page.waitForTimeout(150);
  assert.equal(avatarHits.length, hitsBeforeSwitch, "switching chats with shared emoji URLs must reuse browser cache");

  assert.deepEqual(errors, []);
});

test("desktop: mouse open has no spurious focus-visible ring, double-click does not hit underneath or blur input, failed images recover on reopen, and inbox idle preloads after 1.5s", async (t) => {
  avatarHits = [];
  preloadHits = 0;
  preloadMode = "ok";
  avatarDelayMs = 0;
  avatarInflight = 0;
  avatarMaxInflight = 0;
  failAvatars = false;

  // 1. When inbox is NOT shown (e.g. events tab where /api/inbox is fetched in background), preload must stay 0.
  const context = await browser.newContext({
    viewport: { width: 1440, height: 900 },
    deviceScaleFactor: 2,
    isMobile: false,
    hasTouch: false,
    serviceWorkers: "block",
    locale: "zh-CN",
    timezoneId: "Asia/Shanghai",
  });
  t.after(() => context.close());
  await context.addInitScript(() => {
    window.__realFetch = window.fetch.bind(window);
    localStorage.setItem("duomu.theme", JSON.stringify("light"));
    localStorage.setItem("duomu.lang", "zh");
  });
  const page = await context.newPage();
  page.setDefaultTimeout(15000);
  await page.goto(`${baseUrl}/#/auto/events`);
  await page.addStyleTag({ content: ".demo-badge { display: none !important; }" });
  await page.waitForTimeout(1800);
  assert.equal(preloadHits, 0, `preload must not run when inbox is not displayed, got ${preloadHits}`);

  // 2. Open inbox list: 0 preload requests within 1.5s, then runs with <= 4 concurrent downloads.
  avatarDelayMs = 20;
  await page.evaluate(() => { location.hash = "#/auto/inbox"; });
  await page.locator('.inbox-row[data-conv="larkx:oc_5"]').waitFor();
  await page.waitForTimeout(1100);
  assert.equal(preloadHits, 0, `preload must wait 1.5s after inbox list shows, got ${preloadHits}`);

  const preloadDeadline = Date.now() + 5000;
  while (Date.now() < preloadDeadline && (preloadHits < 1 || avatarHits.length < 36)) {
    await page.waitForTimeout(50);
  }
  assert.equal(preloadHits, 1, `opening inbox should trigger /api/inbox/emoji-preload once, got ${preloadHits}`);
  assert.ok(avatarMaxInflight <= 4, `inbox preload must cap concurrent downloads at 4, got ${avatarMaxInflight}`);
  const hitsAfterPreload = avatarHits.length;
  assert.equal(hitsAfterPreload, 36, `inbox idle preload should warm all 36 first-screen emojis, got ${hitsAfterPreload}`);
  avatarDelayMs = 0;

  // Entering chat and opening picker after idle preload should trigger zero duplicate image downloads.
  await page.locator('.inbox-row[data-conv="larkx:oc_5"]').click();
  await page.locator(".conv-card [data-inline-emoji]:not([disabled])").waitFor();
  const input = page.locator(".conv-card [data-conv-input]");
  const trigger = page.locator(".conv-card [data-inline-emoji]");

  await input.fill("测试");
  await input.focus();
  await trigger.click();
  await page.locator(".inline-emoji-picker:popover-open").waitFor();
  await page.waitForTimeout(100);
  assert.equal(avatarHits.length, hitsAfterPreload, "opening picker after inbox preload must not re-download first-screen emojis");

  // 3. Desktop mouse open must NOT show :focus-visible ring on the first emoji button.
  const firstFocusVisible = await page.evaluate(() => {
    const first = document.querySelector(".inline-emoji-picker:popover-open button");
    return Boolean(first && first.matches(":focus-visible"));
  });
  assert.equal(firstFocusVisible, false, "mouse-opening picker on desktop must not give first emoji a :focus-visible ring");

  // 4. Double-clicking an emoji on desktop must insert once, swallow the second click so it does NOT hit messages underneath, and keep input focused.
  await page.evaluate(() => {
    window.__underneathClicks = 0;
    document.querySelector(".conv-msgs")?.addEventListener("click", () => { window.__underneathClicks++; });
  });
  const firstBtn = page.locator(".inline-emoji-picker:popover-open .inline-emoji-recent button").first();
  const box = await firstBtn.boundingBox();
  await page.mouse.dblclick(box.x + box.width / 2, box.y + box.height / 2, { delay: 30 });
  await page.locator(".inline-emoji-picker:popover-open").waitFor({ state: "detached" });
  const afterDbl = await page.evaluate(() => ({
    val: document.querySelector(".conv-card [data-conv-input]")?.value,
    focused: document.activeElement === document.querySelector(".conv-card [data-conv-input]"),
    underneathClicks: window.__underneathClicks,
  }));
  assert.equal(afterDbl.val, "测试[表情1]");
  assert.equal(afterDbl.focused, true, "desktop double-click on emoji must keep input focused");
  assert.equal(afterDbl.underneathClicks, 0, "second click of double-click must not bleed through to messages underneath");

  // 5. Entering a chat mid-preload aborts remaining preload fetches cleanly without leaving broken images in picker.
  {
    avatarHits = [];
    preloadHits = 0;
    avatarInflight = 0;
    avatarMaxInflight = 0;
    avatarDelayMs = 180;
    const ctxMid = await browser.newContext({
      viewport: { width: 1440, height: 900 },
      deviceScaleFactor: 2,
      isMobile: false,
      hasTouch: false,
      serviceWorkers: "block",
      locale: "zh-CN",
      timezoneId: "Asia/Shanghai",
    });
    t.after(() => ctxMid.close());
    await ctxMid.addInitScript(() => {
      window.__realFetch = window.fetch.bind(window);
      localStorage.setItem("duomu.theme", JSON.stringify("light"));
      localStorage.setItem("duomu.lang", "zh");
    });
    const pageMid = await ctxMid.newPage();
    await pageMid.goto(`${baseUrl}/#/auto/inbox`);
    await pageMid.locator('.inbox-row[data-conv="larkx:oc_5"]').waitFor();
    const waitStart = Date.now() + 3000;
    while (Date.now() < waitStart && avatarHits.length < 4) await pageMid.waitForTimeout(30);
    assert.ok(avatarHits.length >= 4 && avatarHits.length < 20, `expected preload to be mid-flight, got ${avatarHits.length} hits`);
    assert.ok(avatarMaxInflight <= 4, `mid-flight preload concurrency must stay <= 4, got ${avatarMaxInflight}`);

    // Click into chat mid-preload -> stops preload, chat opens and picker renders all images cleanly.
    avatarDelayMs = 0;
    await pageMid.locator('.inbox-row[data-conv="larkx:oc_5"]').click();
    await pageMid.locator(".conv-card [data-inline-emoji]:not([disabled])").waitFor();
    await pageMid.locator(".conv-card [data-inline-emoji]").click();
    await pageMid.locator(".inline-emoji-picker:popover-open").waitFor();
    await pageMid.waitForFunction(() => {
      const imgs = [...document.querySelectorAll(".inline-emoji-picker:popover-open .inline-emoji-recent img.im-emoji")];
      return imgs.length === 6 && imgs.every((img) => img.complete && img.naturalWidth > 0 && !img.classList.contains("failed"));
    });
    assert.equal(await pageMid.locator(".inline-emoji-picker:popover-open img.im-emoji.failed").count(), 0);
  }

  // 6. Failed images during an outage must recover on reopen & chat switch once network returns.
  const context2 = await browser.newContext({
    viewport: { width: 1440, height: 900 },
    deviceScaleFactor: 2,
    isMobile: false,
    hasTouch: false,
    serviceWorkers: "block",
    locale: "zh-CN",
    timezoneId: "Asia/Shanghai",
  });
  t.after(() => context2.close());
  await context2.addInitScript(() => {
    window.__realFetch = window.fetch.bind(window);
    localStorage.setItem("duomu.theme", JSON.stringify("light"));
    localStorage.setItem("duomu.lang", "zh");
  });
  const page2 = await context2.newPage();
  failAvatars = true;
  await page2.goto(`${baseUrl}/#/auto/inbox`);
  await page2.locator('.inbox-row[data-conv="larkx:oc_5"]').click();
  await page2.locator(".conv-card [data-inline-emoji]:not([disabled])").waitFor();
  await page2.locator(".conv-card [data-inline-emoji]").click();
  await page2.locator(".inline-emoji-picker:popover-open").waitFor();
  await page2.waitForFunction(() => document.querySelectorAll(".inline-emoji-picker:popover-open img.im-emoji.failed").length > 0);
  await page2.keyboard.press("Escape");
  await page2.locator(".inline-emoji-picker:popover-open").waitFor({ state: "detached" });

  // Network recovers -> reopening must discard failed DOM and load healthy images!
  failAvatars = false;
  await page2.locator(".conv-card [data-inline-emoji]").click();
  await page2.locator(".inline-emoji-picker:popover-open").waitFor();
  await page2.waitForFunction(() => {
    const imgs = [...document.querySelectorAll(".inline-emoji-picker:popover-open .inline-emoji-recent img.im-emoji")];
    return imgs.length === 6 && imgs.every((img) => img.complete && img.naturalWidth > 0 && !img.classList.contains("failed"));
  });
  const failedLeft = await page2.locator(".inline-emoji-picker:popover-open img.im-emoji.failed").count();
  assert.equal(failedLeft, 0, "reopening after network recovery must not reuse broken emoji images");
});

test("inbox preload tries at most once over 13s polling on empty, 500, and timeout responses", async (t) => {
  // Run empty, 500, and timeout modes sequentially in 3 lightweight sub-servers or sequentially?
  // Run 3 isolated contexts concurrently against mode-tagged URLs via per-mode server query is unnecessary:
  // use 3 contexts in parallel by routing mode from a header/cookie? Simpler: check all 3 in parallel using 3 tiny sub-servers!
  const runCase = async (mode) => {
    let hits = 0;
    const sub = http.createServer((req, res) => {
      const u = new URL(req.url, "http://127.0.0.1");
      if (u.pathname === "/api/inbox/emoji-preload") {
        hits++;
        if (mode === "empty") {
          res.writeHead(200, { "Content-Type": "application/json", "Cache-Control": "no-store" });
          res.end(JSON.stringify({ urls: [] }));
          return;
        }
        if (mode === "500") {
          res.writeHead(500, { "Content-Type": "application/json", "Cache-Control": "no-store" });
          res.end(JSON.stringify({ error: "fail" }));
          return;
        }
        const timer = setTimeout(() => { if (!res.writableEnded) res.end(); }, 20000);
        req.on("close", () => clearTimeout(timer));
        return;
      }
      if (u.pathname === "/demo.js") {
        const patch = `;(() => { const f = window.fetch.bind(window); window.fetch = (input, init) => new URL(input, location.href).pathname === "/api/inbox/emoji-preload" ? window.__realFetch(input, init) : f(input, init); })();`;
        res.writeHead(200, { "Content-Type": "application/javascript; charset=utf-8" });
        res.end(demoJS + patch);
        return;
      }
      const rel = u.pathname === "/" ? "index.html" : u.pathname.replace(/^\/+/, "");
      const full = path.resolve(demoDir, rel);
      if (!full.startsWith(demoDir + path.sep) && full !== demoDir) { res.writeHead(403); res.end(); return; }
      try {
        res.writeHead(200, { "Content-Type": MIME[path.extname(full)] || "application/octet-stream", "Cache-Control": "no-cache" });
        res.end(readFileSync(full));
      } catch { res.writeHead(404); res.end(); }
    });
    await new Promise((r) => sub.listen(0, "127.0.0.1", r));
    t.after(() => sub.close());
    const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 }, serviceWorkers: "block" });
    t.after(() => ctx.close());
    await ctx.addInitScript(() => {
      window.__realFetch = window.fetch.bind(window);
      localStorage.setItem("duomu.theme", JSON.stringify("light"));
      localStorage.setItem("duomu.lang", "zh");
    });
    const p = await ctx.newPage();
    await p.goto(`http://127.0.0.1:${sub.address().port}/#/auto/inbox`);
    await p.locator('.inbox-row[data-conv="larkx:oc_5"]').waitFor();
    await p.waitForTimeout(13000);
    return { mode, hits };
  };

  const results = await Promise.all(["empty", "500", "timeout"].map(runCase));
  for (const { mode, hits } of results) {
    assert.equal(hits, 1, `preload mode=${mode} staying on inbox for 13s must request exactly once, got ${hits}`);
  }
});
