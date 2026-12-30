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
let server;
let baseUrl;
let browser;

before(async () => {
  server = http.createServer((req, res) => {
    const u = new URL(req.url, "http://127.0.0.1");
    if (u.pathname === "/api/inbox/avatar") {
      const raw = u.searchParams.get("u") || "";
      const m = raw.match(/emoji_(\d+)\.png$/);
      const idx = m ? Math.max(0, Math.min(EMOJI_COUNT - 1, Number(m[1]) - 1)) : 0;
      avatarHits.push({ idx, url: req.url });
      res.writeHead(200, {
        "Content-Type": "image/png",
        "Cache-Control": "private, max-age=31536000, immutable",
        "Vary": "Cookie, Authorization",
        "X-Content-Type-Options": "nosniff",
      });
      res.end(PNGS[idx]);
      return;
    }
    if (u.pathname === "/demo.js") {
      const patch = `
;(() => {
  const fetchDemo = window.fetch.bind(window);
  const lark = { topic_mode: false, emoji: ${JSON.stringify(EMOJIS)}, recent_emoji: ${JSON.stringify(RECENT)} };
  window.fetch = async (input, init) => {
    const url = new URL(input, location.href);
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
