// Real-browser pixel regression for the unified main-chat scroll architecture.
//
// It serves the actual web/ tree with a fetch/EventSource harness injected
// before boot, then drives deterministic conversations through Playwright and
// asserts viewport-absolute anchoring (drift <= 1px), keyed DOM reuse,
// navigation immunity to background SSE frames and zero console errors.
//
// Enable with environment variables (mirrors p0-headless-e2e.test.mjs):
//   COLLIE_TEST_PLAYWRIGHT=/path/to/playwright-core   (module entry)
//   COLLIE_TEST_CHROMIUM=/path/to/chrome              (optional; else bundled)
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
const harnessPath = fileURLToPath(new URL("./harness.js", import.meta.url));
const harnessScript = readFileSync(harnessPath, "utf8");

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
      body = body.toString("utf8").replace(
        "<head>",
        '<head>\n<script src="/__e2e/harness.js"></script>',
      );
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

async function launchBrowser(chromium, viewport, theme, mobile = false) {
  const executablePath = process.env.COLLIE_TEST_CHROMIUM;
  const browser = await chromium.launch(executablePath ? { executablePath } : undefined);
  const context = await browser.newContext({ viewport, isMobile: mobile, hasTouch: mobile });
  if (theme) {
    await context.addInitScript((t) => localStorage.setItem("collie.theme", JSON.stringify(t)), theme);
  }
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", (e) => errors.push("pageerror: " + e.message));
  page.on("console", (m) => { if (m.type() === "error") errors.push("console: " + m.text()); });
  return {
    context, page, errors,
    async goto(origin) {
      await page.goto(origin + "/#/collie", { waitUntil: "load" });
      await page.waitForFunction(() => document.querySelector("#app") && !document.querySelector("#app").hidden, { timeout: 8000 });
      await page.evaluate(() => window.__e2e.nextFrame());
    },
    close: () => browser.close(),
  };
}

const round = (n) => Math.round(n * 10) / 10;
const nf = (page) => page.evaluate(() => window.__e2e.nextFrame());

test("desktop: jump anchoring, async growth, keyed reuse, SSE immunity, shrink and banner stability",
  { skip: !canRunBrowser }, async () => {
    const { chromium } = createRequire(import.meta.url)(playwrightPath);
    await withServer(async (origin) => {
      const h = await launchBrowser(chromium, { width: 1280, height: 800 });
      const page = h.page;
      try {
        await h.goto(origin);

        // 1. Precise jump then +350px/+520px growth above target = 0 drift.
        const ids = await page.evaluate(() => window.__e2e.dom.seedConversation(40));
        await nf(page);
        const target = ids[29];
        await page.evaluate((id) => { location.hash = "#/collie?entry=" + id; }, target);
        await page.waitForTimeout(800);
        const landed = await page.evaluate((id) => window.__e2e.dom.metrics(id), target);
        const vp = await page.evaluate(() => window.__e2e.dom.viewport());
        assert.ok(Math.abs(landed.top - vp.h / 2) < 40, "jump lands near center");
        const before = await page.evaluate((id) => window.__e2e.dom.metrics(id), target);
        await page.evaluate((id) => window.__e2e.dom.growInside(id, 350), ids[27]);
        await nf(page); await page.waitForTimeout(150);
        let after = await page.evaluate((id) => window.__e2e.dom.metrics(id), target);
        assert.equal(round(Math.abs(after.top - before.top)), 0, "+350px growth above target");
        await page.evaluate((id) => window.__e2e.dom.growInside(id, 520), ids[27]);
        await nf(page); await page.waitForTimeout(120);
        after = await page.evaluate((id) => window.__e2e.dom.metrics(id), target);
        assert.equal(round(Math.abs(after.top - before.top)), 0, "continued growth stays pinned");

        // 2. Keyed nodes survive SSE frames and tail inserts.
        const watch = ids[20];
        const nodeRef = await page.evaluateHandle((id) => window.__e2e.dom.msgEl(id), watch);
        await page.evaluate(() => window.__e2e.push());
        await nf(page);
        assert.ok(await page.evaluate(([id, node]) => window.__e2e.dom.msgEl(id) === node, [watch, nodeRef]),
          "SSE frame reuses the watched node");
        const beforeKids = await page.evaluate(() => document.querySelector("#super-thread").children.length);
        await page.evaluate(() => {
          const e = window.__e2e;
          const list = [...e.raw.entries, e.talkEntry("collie", "新到达的尾部消息。")];
          e.setEntries(list); e.setRead(e.buildRead(list[list.length - 1].id));
        });
        await nf(page);
        assert.ok(await page.evaluate(([id, node]) => window.__e2e.dom.msgEl(id) === node, [watch, nodeRef]),
          "tail insert keeps existing node");
        assert.ok((await page.evaluate(() => document.querySelector("#super-thread").children.length)) > beforeKids);

        // 3. Long smooth jump survives a mid-flight SSE frame.
        const longIds = await page.evaluate(() => window.__e2e.dom.seedConversation(60));
        await nf(page);
        await page.evaluate(() => { const s = window.__e2e.dom.scroller(); s.scrollTop = s.scrollHeight; });
        const jump = page.evaluate((id) => new Promise((resolve) => {
          location.hash = "#/collie?entry=" + id;
          setTimeout(() => resolve(window.__e2e.dom.metrics(id)), 1500);
        }), longIds[5]);
        await page.waitForTimeout(150);
        await page.evaluate(() => window.__e2e.push());
        const landed2 = await jump;
        const vp2 = await page.evaluate(() => window.__e2e.dom.viewport());
        assert.ok(Math.abs(landed2.top - vp2.h / 2) < 80, "mid-flight SSE does not cut the jump");

        // 4. Near-bottom unread reader is not yanked to bottom on shrink.
        const uids = await page.evaluate(() => window.__e2e.dom.seedConversation(40, 30));
        await nf(page);
        const uwatch = uids[33];
        await page.evaluate(() => {
          const s = window.__e2e.dom.scroller(); s.scrollTop = s.scrollHeight - s.clientHeight - 60;
        });
        await nf(page);
        const ub = await page.evaluate((id) => window.__e2e.dom.metrics(id), uwatch);
        await page.evaluate(() => { const s = window.__e2e.dom.scroller(); s.style.height = (s.clientHeight - 90) + "px"; });
        await nf(page); await page.waitForTimeout(120);
        const ua = await page.evaluate((id) => window.__e2e.dom.metrics(id), uwatch);
        const dist = await page.evaluate(() => {
          const s = window.__e2e.dom.scroller(); return s.scrollHeight - s.scrollTop - s.clientHeight;
        });
        assert.ok(dist > 8 && Math.abs(ua.top - ub.top) <= 2, "shrink does not yank unread reader");
        await page.evaluate(() => { window.__e2e.dom.scroller().style.height = ""; });

        // 5. No horizontal overflow, zero errors.
        assert.ok(!(await page.evaluate(() => document.documentElement.scrollWidth > document.documentElement.clientWidth + 1)));
        assert.deepEqual(h.errors, []);

        // 6. Topic headers are keyed rows in one pass.
        await page.evaluate(() => {
          const e = window.__e2e; const list = [];
          for (let i = 1; i <= 12; i++) {
            const entry = e.talkEntry(i % 2 ? "user" : "collie", "话题消息 " + i, { ago: i });
            entry.topic = i <= 6 ? "话题甲" : "话题乙"; list.push(entry);
          }
          e.raw.topics = [{ name: "话题甲", color: 1, ids: list.slice(0, 6).map((x) => x.id) },
            { name: "话题乙", color: 2, ids: list.slice(6).map((x) => x.id) }];
          e.setEntries(list); e.setRead(e.buildRead(list[list.length - 1].id));
        });
        await nf(page); await page.waitForTimeout(200);
        assert.equal(await page.evaluate(() => document.querySelectorAll("#super-thread .pt-seg").length), 2);

        // 7. Decided banner toggle does not shift the anchored card.
        await page.reload({ waitUntil: "load" });
        await page.waitForFunction(() => document.querySelector("#app") && !document.querySelector("#app").hidden, { timeout: 8000 });
        await nf(page);
        const bIds = await page.evaluate(() => window.__e2e.dom.seedConversation(30));
        await nf(page);
        const bTarget = bIds[20];
        await page.evaluate((id) => { location.hash = "#/collie?entry=" + id; }, bTarget);
        await page.waitForTimeout(700);
        const bb = await page.evaluate((id) => window.__e2e.dom.metrics(id), bTarget);
        await page.evaluate(() => { document.querySelector("#decided").hidden = false; });
        await nf(page); await page.waitForTimeout(120);
        const bs = await page.evaluate((id) => window.__e2e.dom.metrics(id), bTarget);
        await page.evaluate(() => { document.querySelector("#decided").hidden = true; });
        await nf(page);
        const bh = await page.evaluate((id) => window.__e2e.dom.metrics(id), bTarget);
        assert.ok(Math.abs(bs.top - bb.top) <= 1 && Math.abs(bh.top - bb.top) <= 1, "banner toggle is layout-neutral");

        // 8. loadOlder prepends history without moving the watched card.
        await page.reload({ waitUntil: "load" });
        await page.waitForFunction(() => document.querySelector("#app") && !document.querySelector("#app").hidden, { timeout: 8000 });
        await nf(page);
        const oIds = await page.evaluate(() => window.__e2e.dom.seedConversation(30));
        await nf(page);
        const oWatch = oIds[10];
        await page.evaluate((id) => { location.hash = "#/collie?entry=" + id; }, oWatch);
        await page.waitForTimeout(700);
        const ob = await page.evaluate((id) => window.__e2e.dom.metrics(id), oWatch);
        await page.evaluate(() => {
          const e = window.__e2e; const edge = e.raw.entries[0].id;
          const list = Array.from({ length: 8 }, (_, i) => {
            const x = e.talkEntry("user", "历史 h" + i, { ago: 700 + i }); x.id = "h" + (i + 1); return x;
          });
          e.dom.seedOlderPage(edge, list);
        });
        await page.evaluate(() => document.querySelector("#super-thread")._loadMore());
        await nf(page); await page.waitForTimeout(300);
        assert.equal(await page.evaluate(() => document.querySelectorAll('#super-thread .msg[data-id^="h"]').length), 8);
        const oa = await page.evaluate((id) => window.__e2e.dom.metrics(id), oWatch);
        assert.ok(Math.abs(oa.top - ob.top) <= 1, "prepended history keeps the card in place");

        // 9. A real iframe inside a managed row must never reload on SSE frames.
        await page.reload({ waitUntil: "load" });
        await page.waitForFunction(() => document.querySelector("#app") && !document.querySelector("#app").hidden, { timeout: 8000 });
        await nf(page);
        const pIds = await page.evaluate(() => window.__e2e.dom.seedConversation(24));
        await nf(page);
        await page.evaluate((id) => window.__e2e.dom.injectProbeIframe(id), pIds[10]);
        await page.waitForFunction(() => {
          const f = document.querySelector("iframe.e2e-probe-frame");
          if (!f) return false;
          if (!window.__e2eProbe) {
            window.__e2eProbe = { loads: 0, frame: f };
            f.addEventListener("load", () => { window.__e2eProbe.loads++; });
          }
          return window.__e2eProbe.loads >= 1;
        }, { timeout: 4000 });
        const loadsBefore = await page.evaluate(() => window.__e2eProbe.loads);
        const frameRef = await page.evaluateHandle(() => document.querySelector("iframe.e2e-probe-frame"));
        // Real structural change ABOVE the probe row (edit one message) plus a
        // tail insert: an identical push would skip patchThreadRows entirely.
        const keyStats = await page.evaluate(() => {
          const box = document.querySelector("#super-thread");
          const keys = [...box.children].map((c) => c.dataset.rowKey).filter(Boolean);
          return { rows: keys.length, unique: new Set(keys).size };
        });
        await page.evaluate((probeId) => {
          const e = window.__e2e;
          const list = e.raw.entries.map((x) => ({ ...x }));
          const idx = list.findIndex((x) => x.id === probeId) - 5;
          list[idx] = { ...list[idx], text: list[idx].text + "（已编辑，触发同 key 替换）" };
          list.push(e.talkEntry("collie", "新追加的尾部消息。"));
          e.setEntries(list);
        }, pIds[10]);
        await nf(page); await page.waitForTimeout(250);
        assert.equal(await page.evaluate(() => window.__e2eProbe.loads), loadsBefore,
          "iframe does not reload when rows above are edited or inserted");
        assert.ok(await page.evaluate((f) => f.isConnected &&
          f === document.querySelector("iframe.e2e-probe-frame"), frameRef),
          "iframe node is the same connected instance");
        const keyStatsAfter = await page.evaluate(() => {
          const box = document.querySelector("#super-thread");
          const keys = [...box.children].map((c) => c.dataset.rowKey).filter(Boolean);
          return { rows: keys.length, unique: new Set(keys).size };
        });
        assert.equal(keyStatsAfter.unique, keyStatsAfter.rows, "no duplicate row keys after the patch");
        assert.equal(keyStatsAfter.rows, keyStats.rows + 1, "exactly one tail row was added");

        // 10. Topic headers and washes render on the first paint of one push.
        await page.reload({ waitUntil: "load" });
        await page.waitForFunction(() => document.querySelector("#app") && !document.querySelector("#app").hidden, { timeout: 8000 });
        await nf(page);
        await page.evaluate(() => {
          const e = window.__e2e; const list = [];
          for (let i = 1; i <= 10; i++) {
            const entry = e.talkEntry(i % 2 ? "user" : "collie", "单推话题消息 " + i, { ago: i });
            entry.topic = i <= 5 ? "话题子" : "话题丑"; list.push(entry);
          }
          e.raw.topics = [{ name: "话题子", color: 3, ids: list.slice(0, 5).map((x) => x.id) },
            { name: "话题丑", color: 4, ids: list.slice(5).map((x) => x.id) }];
          // A single SSE push carries entries, topics and read state together.
          e.setEntries(list);
        });
        await nf(page); await page.waitForTimeout(250);
        assert.equal(await page.evaluate(() => document.querySelectorAll("#super-thread .pt-seg").length), 2,
          "topic headers present after a single cold-load push");
        assert.ok((await page.evaluate(() => document.querySelectorAll(".pt-wash").length)) >= 2,
          "topic color washes placed on first paint");

        // 11. Clicking the unread jump enters stage "bottom"; a progressive-read
        // echo that still reports unread must not flip the arrow back to unread.
        // Drop any ?entry= hash left by earlier steps: a reload would otherwise
        // retry that jump and raise a "message gone" toast over the jump button.
        await page.evaluate(() => { location.hash = "#/collie"; });
        await nf(page);
        const u2 = await page.evaluate(() => window.__e2e.dom.seedConversation(30, 22));
        await nf(page); await page.waitForTimeout(200);
        await page.evaluate(() => document.querySelector("#toasts")?.replaceChildren());
        const initial = await page.evaluate(() => {
          const btn = document.querySelector("#super-jump");
          return { stage: btn.dataset.stage, hidden: btn.hidden };
        });
        assert.equal(initial.stage, "unread");
        assert.equal(initial.hidden, false);
        await page.evaluate((anchorId) => window.__e2e.setReadEcho({ first_unread: anchorId, unread: 6 }), u2[25]);
        // Real user click on the jump button: lands on the unread line and latches
        // the local jumped state; no read POST fires until the user scrolls.
        await page.click("#super-jump");
        await page.waitForFunction(() => document.querySelector("#super-jump").dataset.stage === "bottom",
          { timeout: 5000 });
        const jumpedState = await page.evaluate(() => {
          const btn = document.querySelector("#super-jump");
          return { stage: btn.dataset.stage, pointsUp: btn.classList.contains("points-up") };
        });
        assert.equal(jumpedState.stage, "bottom");
        assert.equal(jumpedState.pointsUp, false, "arrow already shows the down-to-latest glyph");
        // Now the user scrolls downward across unread rows WITHOUT reaching the
        // bottom: the progressive-read POST returns an echo carrying 6 unread.
        // seeLatest() only runs at the very bottom, so the local cursor stays
        // below latest and the echoed unread count is what the badge must show.
        await page.evaluate(async () => {
          const s = window.__e2e.dom.scroller();
          const step = Math.round(s.clientHeight * 0.4);
          for (let i = 0; i < 12; i++) {
            const max = s.scrollHeight - s.clientHeight;
            // Keep a >60px gap from the bottom so superAtBottom never fires.
            const next = Math.min(s.scrollTop + step, max - 60);
            if (next <= s.scrollTop) break;
            s.scrollTop = next;
            s.dispatchEvent(new Event("scroll"));
            await new Promise((r) => setTimeout(r, 320)); // past the 250ms read debounce
            if (window.__e2e.raw.read?.unread === 6) break;
          }
        });
        await page.waitForFunction(() => document.querySelector("#super-unread-count").textContent === "6",
          { timeout: 5000 });
        const jumpState = await page.evaluate(() => {
          const btn = document.querySelector("#super-jump");
          const badge = document.querySelector("#super-unread-count");
          const s = window.__e2e.dom.scroller();
          return { stage: btn.dataset.stage, pointsUp: btn.classList.contains("points-up"),
            badgeHidden: badge.hidden, badgeText: badge.textContent,
            distToBottom: s.scrollHeight - s.scrollTop - s.clientHeight };
        });
        assert.ok(jumpState.distToBottom > 40, "the reader parks above the bottom, so seeLatest never fires");
        assert.equal(jumpState.stage, "bottom", "the remaining-unread echo keeps the latched bottom stage");
        assert.equal(jumpState.pointsUp, false, "arrow does not flip back to the unread glyph");
        assert.equal(jumpState.badgeHidden, false, "remaining unread still shows on the badge");
        assert.equal(jumpState.badgeText, "6");
        // Another real-user scroll with the same echo must keep the state stable.
        await page.evaluate(() => {
          const s = window.__e2e.dom.scroller();
          s.scrollTop = Math.max(0, s.scrollTop - 120);
          s.dispatchEvent(new Event("scroll"));
        });
        await nf(page); await page.waitForTimeout(500);
        const afterScroll = await page.evaluate(() => {
          const btn = document.querySelector("#super-jump");
          return { stage: btn.dataset.stage, pointsUp: btn.classList.contains("points-up") };
        });
        assert.deepEqual(afterScroll, { stage: "bottom", pointsUp: false },
          "later read echoes never flip the latched bottom stage");

        await page.reload({ waitUntil: "load" });
        await page.waitForSelector("#v-duomu .viewer.chatbg");
        const boundaryIds = await page.evaluate(() => window.__e2e.dom.seedConversation(40));
        await nf(page);
        const scroller = page.locator("#v-duomu .viewer.chatbg");
        await scroller.evaluate((el) => { el.scrollTop = el.scrollHeight; });
        await page.waitForTimeout(230);
        await scroller.hover();
        await page.mouse.wheel(0, 200);
        await page.waitForTimeout(230);
        const shortHeight = await scroller.evaluate((el) => el.scrollHeight);
        await page.evaluate((id) => window.__e2e.dom.growInside(id, 130), boundaryIds.at(-1));
        await page.waitForFunction((oldHeight) => {
          const sc = window.__e2e.dom.scroller();
          return sc.scrollHeight > oldHeight && sc.scrollHeight - sc.scrollTop - sc.clientHeight <= 1;
        }, shortHeight);
      } finally {
        await h.close();
      }
    });
  });

test("mobile 390x844 light+dark: jump anchoring, growth, overflow, read-echo separator stability",
  { skip: !canRunBrowser }, async () => {
    const { chromium } = createRequire(import.meta.url)(playwrightPath);
    for (const theme of ["light", "dark"]) {
      await withServer(async (origin) => {
        const h = await launchBrowser(chromium, { width: 390, height: 844 }, theme);
        const page = h.page;
        try {
          await h.goto(origin);
          assert.equal(await page.evaluate(() => document.documentElement.dataset.theme), theme);
          const ids = await page.evaluate(() => window.__e2e.dom.seedConversation(40));
          await nf(page);
          const target = ids[29];
          await page.evaluate((id) => { location.hash = "#/collie?entry=" + id; }, target);
          await page.waitForTimeout(800);
          const landed = await page.evaluate((id) => window.__e2e.dom.metrics(id), target);
          const vp = await page.evaluate(() => window.__e2e.dom.viewport());
          assert.ok(landed.top > 0 && landed.top < vp.h, "target on screen");
          const before = await page.evaluate((id) => window.__e2e.dom.metrics(id), target);
          await page.evaluate((id) => window.__e2e.dom.growInside(id, 300), ids[27]);
          await nf(page); await page.waitForTimeout(150);
          const after = await page.evaluate((id) => window.__e2e.dom.metrics(id), target);
          assert.equal(round(Math.abs(after.top - before.top)), 0, theme + " async growth <=1px");
          assert.ok(!(await page.evaluate(() => document.documentElement.scrollWidth > document.documentElement.clientWidth + 1)),
            theme + " no horizontal overflow");
          assert.deepEqual(h.errors, [], theme + " zero console errors");

          // Read echo does not rebuild or move the unread separator.
          const uids = await page.evaluate(() => window.__e2e.dom.seedConversation(40, 20));
          await nf(page); await page.waitForTimeout(200);
          await page.evaluate(() => document.querySelector("#super-unread-separator")?.scrollIntoView());
          await nf(page);
          const sepRef = await page.evaluateHandle(() => document.querySelector("#super-unread-separator"));
          const sepTop = await page.evaluate((el) => el.getBoundingClientRect().top, sepRef);
          await page.evaluate(() => window.__e2e.push());
          await nf(page); await page.waitForTimeout(350);
          assert.ok(await page.evaluate((el) => el === document.querySelector("#super-unread-separator"), sepRef),
            theme + " separator node reused across read echo");
          const sepTop2 = await page.evaluate((el) => el?.getBoundingClientRect().top ?? null, sepRef);
          assert.ok(sepTop2 != null && Math.abs(sepTop2 - sepTop) <= 1, theme + " separator does not jump");
        } finally {
          await h.close();
        }
      });
    }
  });

// A phone at the main chat, with every looked-up decision already handled.
async function openHandledChat(chromium, origin) {
  const h = await launchBrowser(chromium, { width: 390, height: 844 }, undefined, true);
  await h.page.addInitScript(() => {
    const fetch = window.fetch;
    window.fetch = async (input, init) => {
      const path = new URL(input?.url || input, location.href).pathname;
      if (path !== "/api/super/decision") return fetch(input, init);
      return new Response(JSON.stringify({ kind: "dialog", status: "done", answer: { choice: "Yes" } }),
        { status: 200, headers: { "Content-Type": "application/json" } });
    };
  });
  await h.goto(origin);
  await h.page.evaluate(() => window.__e2e.dom.seedConversation(40));
  await nf(h.page);
  return h;
}

const openHandled = async (page, id) => {
  await page.evaluate((key) => { location.hash = "#/d/" + key; }, id);
  await page.waitForFunction(() => !document.querySelector("#decided").hidden && location.hash === "#/collie");
};

// Scrolls up like a reader and returns the id of a message in view.
const readUpward = async (page) => {
  const id = await page.evaluate(() => {
    const s = window.__e2e.dom.scroller();
    s.dispatchEvent(new WheelEvent("wheel", { deltaY: -10 }));
    s.scrollTop = Math.round((s.scrollHeight - s.clientHeight) / 2);
    const top = s.getBoundingClientRect().top + 120;
    return [...document.querySelectorAll("#super-thread .msg[data-id]")]
      .find((el) => el.getBoundingClientRect().top > top).dataset.id;
  });
  await page.waitForTimeout(500); // past the scroll idle window
  return id;
};

test("touch: the handled banner never moves the message being read, in any painted frame",
  { skip: !canRunBrowser }, async () => {
    const { chromium } = createRequire(import.meta.url)(playwrightPath);
    await withServer(async (origin) => {
      const h = await openHandledChat(chromium, origin);
      const { page } = h;
      try {
        const id = await readUpward(page);
        await page.evaluate((watch) => {
          const frames = window.__frames = [];
          const head = document.querySelector("#v-duomu > .d-head");
          const painted = new MessageChannel(); // runs after the frame is painted
          painted.port1.onmessage = () => frames.push({
            top: window.__e2e.dom.metrics(watch).top, margin: getComputedStyle(head).marginBottom,
          });
          const tick = () => { painted.port2.postMessage(0); requestAnimationFrame(tick); };
          requestAnimationFrame(tick);
        }, id);
        await page.waitForFunction(() => window.__frames.length > 3);
        await openHandled(page, "x1");
        await page.waitForFunction(() => document.querySelector("#decided").hidden, null, { timeout: 12000 });
        await page.waitForTimeout(300);
        const frames = await page.evaluate(() => window.__frames);
        assert.ok(frames.some((f) => parseFloat(f.margin) > 40), "the banner reserved room");
        assert.equal(parseFloat(frames.at(-1).margin), 0, "the room is given back");
        const tops = [...new Set(frames.map((f) => round(f.top)))];
        assert.ok(Math.max(...tops) - Math.min(...tops) <= 1, "message moved between frames: " + tops);
        assert.deepEqual(h.errors, []);
      } finally {
        await h.close();
      }
    });
  });

test("touch: a second handled notification keeps following the latest message, never a reader",
  { skip: !canRunBrowser }, async () => {
    const { chromium } = createRequire(import.meta.url)(playwrightPath);
    await withServer(async (origin) => {
      const h = await openHandledChat(chromium, origin);
      const { page } = h;
      const gap = () => page.evaluate(() => {
        const s = window.__e2e.dom.scroller(); return s.scrollHeight - s.scrollTop - s.clientHeight;
      });
      const openTwo = async (first, second) => {
        await openHandled(page, first);
        await page.waitForTimeout(600);
        await openHandled(page, second);
        await page.waitForTimeout(700);
      };
      const hideBanner = async () => {
        await page.click("#decided button");
        await page.waitForTimeout(500);
      };
      try {
        await page.evaluate(() => { const s = window.__e2e.dom.scroller(); s.scrollTop = s.scrollHeight; });
        await page.waitForTimeout(500);
        assert.ok(await gap() <= 1, "starts at the latest message");
        await openTwo("x1", "x2");
        assert.ok(await gap() <= 1, "still at the latest message under the second banner: " + await gap());
        await hideBanner();
        assert.ok(await gap() <= 1, "still at the latest message once the banner is gone: " + await gap());

        const id = await readUpward(page);
        const before = await page.evaluate((x) => window.__e2e.dom.metrics(x).top, id);
        await openTwo("x3", "x4");
        await hideBanner();
        const after = await page.evaluate((x) => window.__e2e.dom.metrics(x).top, id);
        assert.ok(Math.abs(after - before) <= 1, `a reader is not moved: ${before} -> ${after}`);
        assert.ok(await gap() > 100, "a reader is not pulled to the bottom");
        assert.deepEqual(h.errors, []);
      } finally {
        await h.close();
      }
    });
  });

test("pane SSE reuses closed Markdown while keyboard resize and pan preserve scroll position",
  { skip: !canRunBrowser }, async () => {
    const { chromium } = createRequire(import.meta.url)(playwrightPath);
    await withServer(async (origin) => {
      const h = await launchBrowser(chromium, { width: 390, height: 844 }, undefined, true);
      const { page } = h;
      try {
        await page.addInitScript(() => {
          const viewport = Object.assign(new EventTarget(), { height: 844, offsetTop: 0, scale: 1 });
          Object.defineProperty(window, "visualViewport", { value: viewport });
        });
        await h.goto(origin);
        await page.evaluate(() => {
          const agent = { pane_id: "p1", name: "session", status: "working", kind: "claude", is_agent: true };
          const app = window.__e2eES.instances.find((es) => es.url.includes("/api/events"));
          app.emit("state", { agents: [agent], machines: [], shells: [], ok: true });
          location.hash = "#/p/p1";
        });
        await page.waitForFunction(() => window.__e2eES.instances.some((es) => es.url.includes("/chat?patch=append")));
        const parsed = await page.evaluate(() => {
          const pane = window.__e2eES.instances.find((es) => es.url.includes("/chat?patch=append"));
          const patch = (data) => pane.emit("patch", { generation: "transcript", base: 0, msgs: [], ...data });
          const rich = window.duomuRichContent;
          const original = rich.extractFences;
          let seen = 0;
          rich.extractFences = (text, ...opts) => {
            seen += Number(text.includes("closed_prefix_token"));
            return original(text, ...opts);
          };
          try {
            patch({ from: 0, msgs: [{ kind: "assistant", text: "```text\nclosed_prefix_token\n```\n\n" }] });
            for (let i = 0; i < 8; i++) patch({ from: 1, append_text: ("Streaming line " + i + "\n\n").repeat(8) });
            patch({ from: 1, append_text: "Stream complete.", msgs: [{ kind: "tool", name: "Search", input: "fixture" }] });
          } finally {
            rich.extractFences = original;
          }
          return seen;
        });
        assert.equal(parsed, 1);
        await page.locator("#thread .msg").getByText("Stream complete.").waitFor();
        await page.locator("#thread code").getByText("closed_prefix_token").waitFor();
        const before = await page.evaluate(async () => {
          const sc = document.querySelector("#thread").closest(".viewer");
          sc.scrollTop = 430;
          await window.__e2e.nextFrame();
          const before = { scroll: sc.scrollTop, top: sc.getBoundingClientRect().top };
          Object.assign(visualViewport, { height: 520, offsetTop: 60 });
          visualViewport.dispatchEvent(new Event("resize"));
          visualViewport.dispatchEvent(new Event("scroll"));
          window.dispatchEvent(new Event("resize"));
          return before;
        });
        await nf(page);
        const after = await page.locator("#thread").evaluate((thread) => {
          const sc = thread.closest(".viewer");
          return { scroll: sc.scrollTop, shift: sc.getBoundingClientRect().top, app: document.querySelector("#app").clientHeight };
        });
        assert.deepEqual(after, { scroll: before.scroll, shift: before.top + 60, app: 520 });
        assert.deepEqual(h.errors, []);
      } finally {
        await h.close();
      }
    });
  });
