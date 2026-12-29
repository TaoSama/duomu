import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { createRequire } from "node:module";
import http from "node:http";
import { readFile } from "node:fs/promises";
import { test } from "node:test";
import vm from "node:vm";

const readWeb = (name) => readFileSync(new URL("../../web/" + name, import.meta.url), "utf8");

function loadPicker() {
  const ctx = { window: {}, console };
  ctx.globalThis = ctx;
  ctx.window = ctx;
  for (const file of ["i18n.js", "i18n-triggers.js", "ext-msg-triggers-chats.js"]) {
    vm.runInNewContext(readWeb(file), ctx, { filename: file });
  }
  return ctx.duomuMsgTriggerChats;
}

const groups = [
  { id: "g1", name: "产品周会" },
  { id: "g2", name: "发布评审" },
  { id: "g3", name: "免打扰群", muted: true },
  { id: "g4", name: "后端值班小分队" },
];

test("watched-group picker lists selected groups first and keeps every candidate in one dropdown", () => {
  const picker = loadPicker();
  const draft = { chats: ["g4", "oc_custom"], include_bot: false, include_muted: false };
  const ids = picker.candidates(draft, groups).map((g) => g.id);
  assert.deepEqual(ids, ["g4", "oc_custom", "g1", "g2"], "selected (incl. hand-typed) first, muted skipped");
  const pinned = picker.candidates(draft, groups, ["g1", "g2", "g4", "oc_custom"]).map((g) => g.id);
  assert.deepEqual(pinned, ["g1", "g2", "g4", "oc_custom"], "an open dropdown keeps its row order");

  const html = picker.pickerHTML(draft, { groups, chatPickQuery: "评审" });
  assert.equal((html.match(/data-mt-chat-rm=/g) || []).length, 2, "only selected groups render as chips");
  assert.match(html, /data-mt-chat-pop[^>]*hidden/, "dropdown starts closed");
  assert.match(html, /data-mt-chat="g1"[^>]*hidden/, "non-matching rows are filtered out");
  assert.doesNotMatch(html, /data-mt-chat="g2"[^>]*hidden/, "matching rows stay visible");
  assert.match(html, /class="mt-msel-opt act" data-mt-chat="g2"/, "the first match is highlighted as the Enter target");
  assert.match(html, /data-mt-chat-add>/, "unknown text offers an add row");
  assert.match(picker.pickerHTML(draft, { groups, chatPickQuery: "发布评审" }), /data-mt-chat-add hidden/, "an exact group name hides the add row");
});

const playwrightPath = process.env.COLLIE_TEST_PLAYWRIGHT;
const executablePath = process.env.COLLIE_TEST_CHROMIUM;
const demoRoot = new URL("../../docs/demo/", import.meta.url);
const MIME = { html: "text/html; charset=utf-8", js: "text/javascript; charset=utf-8", css: "text/css; charset=utf-8", svg: "image/svg+xml", png: "image/png", woff2: "font/woff2" };

async function serveDemo() {
  const server = http.createServer(async (req, res) => {
    const pathname = new URL(req.url, "http://127.0.0.1").pathname;
    const rel = pathname === "/" ? "index.html" : pathname.replace(/^\/+/, "");
    if (!/^[\w./-]+$/.test(rel) || rel.includes("..")) return res.writeHead(400).end("bad path");
    try {
      const body = await readFile(new URL(rel, demoRoot));
      res.writeHead(200, { "Content-Type": MIME[rel.split(".").pop()] || "application/octet-stream" });
      res.end(body);
    } catch (err) {
      res.writeHead(404).end(`not found: ${err.code}`);
    }
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  return {
    origin: `http://127.0.0.1:${server.address().port}`,
    async close() {
      server.closeAllConnections?.();
      await new Promise((resolve, reject) => server.close((err) => err ? reject(err) : resolve()));
    },
  };
}

test("watched-group picker searches, toggles, adds and closes without closing the rule sheet", { skip: !playwrightPath, timeout: 120000 }, async () => {
  const require = createRequire(import.meta.url);
  const { chromium } = require(playwrightPath);
  const demo = await serveDemo();
  let browser;
  try {
    browser = await chromium.launch({ headless: true, ...(executablePath ? { executablePath } : {}) });
    for (const [name, width, height, mobile] of [["desktop", 1360, 900, false], ["mobile", 390, 844, true]]) {
      const context = await browser.newContext({ viewport: { width, height }, isMobile: mobile, hasTouch: mobile, reducedMotion: "reduce", serviceWorkers: "block", locale: "zh-CN" });
      const errors = [];
      try {
        const page = await context.newPage();
        page.on("pageerror", (err) => errors.push(err.message));
        await page.addInitScript(() => localStorage.setItem("collie.lang", JSON.stringify("zh")));
        await page.goto(`${demo.origin}/?clean#/auto/hooks/ext/larkx`);
        await page.locator('[data-mt-open="w_demo_duty"]').first().click();
        const sheet = page.locator("[data-mt-sheet]");
        const pop = page.locator("[data-mt-chat-pop]");
        const q = page.locator("[data-mt-chat-q]");
        await q.waitFor();
        assert.equal(await page.locator("[data-mt-chat-rm]").count(), 2, `${name}: two selected chips`);
        assert.equal(await pop.isHidden(), true, `${name}: dropdown starts closed`);
        const chipH = (await page.locator(".mt-chat-chip").first().boundingBox()).height;
        assert.ok(mobile ? chipH <= 32 : chipH >= 22 && chipH <= 24, `${name}: selected chips stay tag-sized (${chipH})`);
        const hit = await page.locator(".mt-chat-chip-x").first().evaluate((el) => {
          const after = getComputedStyle(el, "::after");
          const r = el.getBoundingClientRect();
          const grow = after.content === "none" ? 0 : -parseFloat(after.top) * 2;
          return Math.min(r.width, r.height) + grow;
        });
        if (mobile) assert.ok(hit >= 44, `mobile chip × keeps a 44px hit area (${hit})`);
        const qh = (await q.boundingBox()).height;
        assert.ok(qh >= 32 && qh <= 34, `${name}: search box visible height stays 32px (${qh})`);
        if (mobile) {
          const hitProbe = await page.evaluate(() => {
            const inp = document.querySelector("[data-mt-chat-q]");
            const lbl = inp.closest("label");
            const r = inp.getBoundingClientRect();
            const cx = r.left + r.width / 2;
            const owns = (y) => {
              if (y < 0 || y >= window.innerHeight) return false;
              const h = document.elementFromPoint(cx, y);
              return !!h && (h === inp || (lbl && (h === lbl || lbl.contains(h))));
            };
            let top = r.top, bot = r.bottom;
            for (let dy = 1; dy <= 16; dy++) { if (owns(r.top - dy)) top = r.top - dy; else break; }
            for (let dy = 1; dy <= 16; dy++) { if (owns(r.bottom + dy)) bot = r.bottom + dy; else break; }
            const chipX = document.querySelector(".mt-chat-chip-x");
            const chipHit = chipX ? (() => {
              const cr = chipX.getBoundingClientRect();
              const hit = document.elementFromPoint(cr.left + cr.width / 2, cr.bottom + 2);
              return !!hit && (hit === chipX || chipX.contains(hit));
            })() : true;
            const topEl = document.elementFromPoint(cx, r.top - 4);
            const topHitsChip = !!topEl?.closest?.(".mt-chat-chip-x");
            return { hitH: Math.round(bot - top), chipHit, topHitsChip };
          });
          assert.ok(hitProbe.hitH >= 43, `mobile .mt-chat-q touch hit >= 44px (${JSON.stringify(hitProbe)})`);
          assert.equal(hitProbe.topHitsChip, false, "mobile .mt-chat-q top expansion must not overlap .mt-chat-chip-x");
          assert.equal(hitProbe.chipHit, true, "mobile .mt-chat-chip-x stays clickable");
        }

        await q.click();
        await pop.waitFor({ state: "visible" });
        const order = await page.locator("[data-mt-chat]").evaluateAll((els) => els.map((el) => el.getAttribute("aria-selected")));
        assert.deepEqual(order.slice(0, 2), ["true", "true"], `${name}: selected rows lead the list`);
        assert.ok(order.slice(2).every((v) => v === "false"), `${name}: unselected rows follow`);

        const first = page.locator('[data-mt-chat][aria-selected="false"]').first();
        const id = await first.getAttribute("data-mt-chat");
        await first.click();
        await pop.waitFor({ state: "visible" });
        assert.equal(await page.locator(`[data-mt-chat="${id}"]`).getAttribute("aria-selected"), "true", `${name}: click selects and keeps dropdown open`);
        assert.equal(await page.locator("[data-mt-chat-rm]").count(), 3);

        await q.fill("值班");
        const visible = await page.locator("[data-mt-chat]:visible").count();
        assert.ok(visible >= 1 && visible < await page.locator("[data-mt-chat]").count(), `${name}: search filters rows`);

        // Enter on a search word picks the highlighted group and never stores the word itself.
        const pickName = (await page.locator('[data-mt-chat][aria-selected="false"] .mt-msel-name').first().textContent()).trim();
        await q.fill(pickName);
        const target = await page.locator("[data-mt-chat].act").getAttribute("data-mt-chat");
        await page.keyboard.press("Enter");
        assert.equal(await page.locator(`[data-mt-chat="${target}"]`).getAttribute("aria-selected"), "true", `${name}: Enter selects the highlighted group`);
        assert.equal(await page.locator("[data-mt-chat-rm]").count(), 4);
        assert.equal(await page.locator(`[data-mt-chat-rm="${pickName}"]`).count(), 0, `${name}: the search text is not stored as a fake group`);

        await q.fill("no-such-group");
        await page.keyboard.press("Enter");
        assert.equal(await page.locator("[data-mt-chat-rm]").count(), 4, `${name}: Enter never adds text that is not a group ID`);

        await q.fill("oc_manualtyped");
        await page.keyboard.press("Enter");
        await page.waitForFunction(() => document.querySelector('[data-mt-chat-rm="oc_manualtyped"]'));
        assert.equal(await q.inputValue(), "", `${name}: Enter adds an ID-shaped value and clears the box`);

        if (mobile) {
          assert.equal(await q.evaluate((el) => getComputedStyle(el).fontSize), "16px", "mobile search box avoids iOS focus zoom");
          assert.equal(await pop.evaluate((el) => getComputedStyle(el).position), "static", "mobile dropdown flows with the sheet body");
          const capped = await page.evaluate(() => {
            document.documentElement.style.setProperty("--vh", "420px");
            const h = parseFloat(getComputedStyle(document.querySelector(".mt-chat-pick .mt-msel-list")).maxHeight);
            document.documentElement.style.removeProperty("--vh");
            return h;
          });
          assert.ok(capped <= 420 * 0.42 + 0.5, `mobile list height follows --vh when the keyboard is open (${capped})`);
        }

        await page.keyboard.press("Escape");
        assert.equal(await pop.isHidden(), true, `${name}: Escape closes the dropdown`);
        assert.equal(await sheet.evaluate((d) => d.open), true, `${name}: Escape keeps the rule sheet open`);

        await page.locator('[data-mt-chat-rm="oc_manualtyped"]').click();
        assert.equal(await page.locator("[data-mt-chat-rm]").count(), 4, `${name}: chip × removes`);
        assert.equal(await pop.isHidden(), true, `${name}: removing a chip does not open the dropdown`);
        assert.match(await sheet.textContent(), /4个群/, `${name}: sheet summary counts selected groups`);
        assert.deepEqual(errors, []);
      } finally {
        await context.close();
      }
    }
  } finally {
    await browser?.close();
    await demo.close();
  }
});
