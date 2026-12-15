import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { readFileSync, existsSync } from "node:fs";
import { createServer } from "node:http";
import { join, extname } from "node:path";
import { tmpdir } from "node:os";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

const playwrightPath = process.env.COLLIE_TEST_PLAYWRIGHT;
const canRunBrowser = !!playwrightPath;
const webRoot = fileURLToPath(new URL("../../web/", import.meta.url));
const MIME = {
  ".html": "text/html; charset=utf-8",
  ".js": "text/javascript; charset=utf-8",
  ".css": "text/css; charset=utf-8",
  ".svg": "image/svg+xml",
  ".png": "image/png",
  ".woff2": "font/woff2",
};

const retryHarness = `<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8"></head><body>
<div id="v-duomu"><header class="d-head"></header><div class="task-wrap"></div></div>
<div id="super-thread"></div>
<div id="run-thread"></div>
<div id="receipt-banner"></div>
<dialog id="receipt-dialog"></dialog>
<div id="pending-wrap"></div>
<dialog id="clear-pending-sheet">
  <button id="clear-pending-close"></button><button id="clear-pending-cancel"></button><button id="clear-pending-confirm"></button>
</dialog>
<div id="super-composer"></div>
<textarea id="super-input"></textarea>
<div id="re-draft" hidden><span class="re-who"></span><span class="re-t"></span></div>
<script>window.duomuIcons = { svg: () => "" };</script>
<script src="/app-modules.js"></script>
<script src="/harness/retry-stub.js"></script>
<script src="/delivery-receipts.js"></script>
<script src="/app-main-chat-receipts.js"></script>
<script src="/app-main-chat-composer.js"></script>
<script>duomuApp.start();</script>
</body></html>`;

const retryStub = `
var apiCalls = [];
var testEntries = [];
duomuApp.register(function* () {
  const dummy = () => ({
    addEventListener() {}, querySelector() { return null; }, querySelectorAll() { return []; },
    dataset: {}, classList: { add() {}, remove() {}, toggle() {}, contains() { return false; } },
    style: {}, appendChild() {}, remove() {}, setAttribute() {}, removeAttribute() {}, focus() {}, closest() { return null; },
  });
  yield {
    $: (sel) => document.querySelector(sel) || dummy(),
    $$: () => [],
    bindComposer() {}, bindComposerLinkPreview() {},
    api: async (path, opts) => {
      apiCalls.push({ path, opts });
      if (path === "/api/super/say") return { entry: "e-new", topic: "" };
      const err = new Error("unexpected " + path);
      err.status = 500;
      throw err;
    },
    renderSuper() {}, renderSide() {},
    chatEntries: () => testEntries,
    view: "collie",
    pendingSays: [],
  };
});`;

const shareHarness = `<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8">
<link rel="stylesheet" href="/app.css">
<link rel="stylesheet" href="/share-card.css"></head><body>
<div id="v-duomu"><header class="d-head"></header><div class="task-wrap"></div></div>
<div id="wb-switcher"></div>
<div id="wb-edit"></div>
<div id="github-settings"></div>
<script src="/i18n.js"></script>
<script src="/i18n-core.js"></script>
<script src="/i18n-chat.js"></script>
<script src="/i18n-share-card.js"></script>
<script src="/i18n-settings.js"></script>
<script src="/i18n-reader.js"></script>
<script src="/shell-dialogs.js"></script>
<script src="/share-card.js"></script>
</body></html>`;

async function withServer(run) {
  const server = createServer((req, res) => {
    const url = new URL(req.url, "http://harness");
    if (url.pathname === "/harness/retry.html") return res.end(retryHarness);
    if (url.pathname === "/harness/share.html") return res.end(shareHarness);
    if (url.pathname === "/harness/retry-stub.js") {
      res.setHeader("content-type", MIME[".js"]);
      return res.end(retryStub);
    }
    const rel = url.pathname.slice(1) || "index.html";
    if (!/^[-\w./]+$/.test(rel) || rel.includes("..")) {
      res.statusCode = 404;
      return res.end();
    }
    const file = join(webRoot, rel);
    if (!existsSync(file)) {
      res.statusCode = 404;
      return res.end();
    }
    res.setHeader("content-type", MIME[extname(file)] || "application/octet-stream");
    res.end(readFileSync(file));
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  const port = server.address().port;
  try {
    await run(`http://127.0.0.1:${port}`);
  } finally {
    server.close();
  }
}

async function launch(chromium) {
  const browser = await chromium.launch();
  const context = await browser.newContext({ viewport: { width: 1280, height: 1400 } });
  const page = await context.newPage();
  const pageErrors = [];
  page.on("pageerror", (err) => pageErrors.push(err.message));
  return {
    browser, page, pageErrors,
    close: () => browser.close(),
  };
}

test("C9-03 headless: retrying a failed pending message calls shared.submitSuperSay without ReferenceError", { skip: !canRunBrowser }, async () => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  await withServer(async (origin) => {
    const harness = await launch(chromium);
    try {
      await harness.page.goto(`${origin}/harness/retry.html`);
      await harness.page.evaluate(() => {
        testEntries.push({
          client_id: "c1", id: "", role: "user", text: "retry me", pending: true,
          body: { machine: "local" }, receipt: { state: "failed", retry: true },
        });
        const btn = document.createElement("button");
        btn.dataset.receiptAction = "retry";
        btn.dataset.receiptId = "c1";
        document.getElementById("super-thread").appendChild(btn);
        btn.click();
      });
      await harness.page.waitForFunction(() => window.apiCalls.length > 0, { timeout: 5000 });
      const calls = await harness.page.evaluate(() => window.apiCalls);
      const entry = await harness.page.evaluate(() => window.testEntries[0]);
      assert.equal(calls[0].path, "/api/super/say");
      assert.equal(calls[0].opts.body.text, "retry me");
      assert.equal(entry.id, "e-new");
      assert.equal(entry.receipt.state, "queued");
      assert.deepEqual(harness.pageErrors, []);
    } finally {
      harness.close();
    }
  });
});

test("C9-07 headless: manual redaction stays pinned to the reply block after switching reply-only to with-question", { skip: !canRunBrowser }, async () => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  const shot = join(tmpdir(), "collie-c907-redaction.png");
  await withServer(async (origin) => {
    const harness = await launch(chromium);
    try {
      await harness.page.goto(`${origin}/harness/share.html`);
      await harness.page.evaluate(() => {
        const question = {
          id: "e-q1", role: "user", at: new Date().toISOString(),
          text: "第一段提问内容\n\n第二段提问内容",
        };
        const reply = {
          id: "e-r1", role: "collie", at: new Date().toISOString(),
          re: { entry: "e-q1" },
          text: "需要打码的敏感段落。\n\n普通说明段落。",
        };
        window.duomuShareCard.init({
          getContext: () => ({ target: reply, entries: [question, reply], topic: "打码验证" }),
        });
        return window.duomuShareCard.open("e-r1");
      });
      assert.equal(await harness.page.evaluate(() => document.querySelector("#share-card-modal")?.open), true);

      // Enter the interactive redaction mode to expose data-rid toggle targets.
      await harness.page.click('[data-sc-mode="redact"]');
      await harness.page.waitForSelector("#sc-live-card:not([hidden]) [data-rid]");

      // Start from reply-only and mask the first reply block.
      await harness.page.click('[data-sc-ctx="reply-only"]');
      const rid = await harness.page.$eval("#sc-live-card [data-rid^='e-r1-']", (el) => el.dataset.rid);
      await harness.page.click(`#sc-live-card [data-rid="${rid}"]`);
      assert.match(rid, /^e-r1-/);
      await harness.page.waitForSelector(`#sc-live-card [data-rid="${rid}"].is-redacted`);

      // Switch to with-question: the mask must follow the reply, not the question.
      await harness.page.click('[data-sc-ctx="with-q"]');
      const domState = await harness.page.evaluate((targetRid) => {
        const reply = document.querySelector(`#sc-live-card [data-rid="${targetRid}"]`);
        const questionBlocks = [...document.querySelectorAll("#sc-live-card [data-rid^='e-q1-']")];
        return {
          replyStillRedacted: reply?.classList.contains("is-redacted") === true,
          questionBlockCount: questionBlocks.length,
          questionRedacted: questionBlocks.some((el) => el.classList.contains("is-redacted")),
          allRids: [...document.querySelectorAll("#sc-live-card [data-rid]")].map((el) => el.dataset.rid),
        };
      }, rid);
      assert.equal(domState.replyStillRedacted, true);
      assert.ok(domState.questionBlockCount > 0);
      assert.equal(domState.questionRedacted, false);
      assert.ok(domState.allRids.every((id) => id.startsWith("e-q1-") || id.startsWith("e-r1-") || id === "eyebrow"));

      // Pixel-level check on the real canvas: mask fills stay inside the redacted op.
      const pixelReport = await harness.page.evaluate(() => {
        const T = window.duomuShareCard._test;
        const pal = T.resolvePalette();
        const model = T.buildRenderModel(T.state.bundle, T.state);
        const measure = document.createElement("canvas").getContext("2d");
        const layout = T.layoutCardCanvas(measure, model, pal, null);
        const { canvas } = T.renderShareCanvas(model, pal, {});
        const scale = canvas.width / layout.totalW;
        const ctx = canvas.getContext("2d");
        const toRgb = (c) => {
          if (c.startsWith("#")) {
            return [parseInt(c.slice(1, 3), 16), parseInt(c.slice(3, 5), 16), parseInt(c.slice(5, 7), 16)].join(",");
          }
          // Chrome may return comma rgb(), space rgb(), or color(srgb <0..1>).
          const srgb = c.match(/color\(srgb\s+([\d.]+)[\s]+([\d.]+)[\s]+([\d.]+)/);
          if (srgb) {
            return [1, 2, 3].map((i) => Math.round(parseFloat(srgb[i]) * 255)).join(",");
          }
          const m = c.match(/rgba?\((\d+)[,\s]+(\d+)[,\s]+(\d+)/);
          return m ? `${m[1]},${m[2]},${m[3]}` : c;
        };
        const maskColors = [toRgb(pal.redactBg), toRgb(pal.redactStripe)];
        const sample = (x, y) => {
          const d = ctx.getImageData(Math.round((T.STAGE_PAD + x) * scale), Math.round((T.STAGE_PAD + y) * scale), 1, 1).data;
          return `${d[0]},${d[1]},${d[2]}`;
        };
        const redOps = layout.ops.filter((op) => op.redacted);
        const centerX = layout.totalW / 2 - T.STAGE_PAD;
        const checks = redOps.map((op) => {
          // Probe far from the centered label glyphs and the rounded corners:
          // full-width paragraph boxes give 200px of margin on each side.
          const midY = op.y + op.h / 2;
          const innerPts = [
            sample(centerX - 200, midY),
            sample(centerX + 200, midY),
          ];
          const outsideY = op.y > 14 ? op.y - 8 : op.y + op.h + 8;
          const outside = sample(centerX, outsideY);
          return {
            insideMasked: innerPts.every((rgb) => maskColors.includes(rgb)),
            outsideClean: !maskColors.includes(outside),
            innerPts, outside,
          };
        });
        return { redOpCount: redOps.length, checks };
      });
      assert.equal(pixelReport.redOpCount, 1);
      for (const c of pixelReport.checks) {
        assert.equal(c.insideMasked, true, `mask fill missing inside redacted box: ${JSON.stringify(c)}`);
        assert.equal(c.outsideClean, true, `mask color leaked outside redacted box: ${JSON.stringify(c)}`);
      }
      assert.deepEqual(harness.pageErrors, []);
      await harness.page.screenshot({ path: shot, fullPage: true });
    } finally {
      harness.close();
    }
  });
  assert.ok(existsSync(shot));
});
