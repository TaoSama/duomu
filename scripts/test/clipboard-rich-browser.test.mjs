// Real-browser integration for the clipboard cleaner. Node's built-in test
// runtime has no DOMParser, so the DOM-level contract lives in the vm suite;
// this file drives the actual renderer and a real Chromium when the environment
// provides one:
//
//   COLLIE_TEST_PLAYWRIGHT=/path/to/node_modules/playwright \
//   COLLIE_TEST_CHROMIUM=/path/to/chrome \
//     node --test scripts/test/clipboard-rich-browser.test.mjs
//
// Without COLLIE_TEST_PLAYWRIGHT every case is skipped, so `scripts/check.sh`
// stays green in plain environments.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { readFileSync } from "node:fs";
import { createServer } from "node:http";
import { test } from "node:test";

const pwPath = process.env.COLLIE_TEST_PLAYWRIGHT;
const browserTest = pwPath ? test : test.skip;

const readWeb = (name) => readFileSync(new URL("../../web/" + name, import.meta.url), "utf8");

const GO_LINES = Array.from({ length: 20 }, (_, i) =>
  `result${String(i).padStart(2, "0")} := value(${i}) // R3_LINE_${i}`);
const LINE_MARKERS = GO_LINES.map((_, i) => `R3_LINE_${i}`);

const FIXTURE_MARKDOWN = [
  "```mermaid",
  "flowchart LR; A[Start] --> B[Done]",
  "```",
  "",
  "```go",
  ...GO_LINES,
  "```",
  "",
  "| 名称 | 值 |",
  "| --- | --- |",
  "| a | 1 |",
].join("\n");

const SCRIPT_FILES = ["icons.js", "markdown.js", "rich-content.js", "highlight.js", "clipboard-rich.js"];

async function setupBrowser(t) {
  // createRequire rooted at the Playwright install lets the env point at either
  // the package directory or its entry file.
  const pwRequire = createRequire(pwPath);
  const { chromium } = pwRequire("playwright");
  const server = createServer((_req, res) => {
    res.setHeader("Content-Type", "text/html; charset=utf-8");
    res.end("<!doctype html><html><body></body></html>");
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  const port = server.address().port;
  const origin = `http://127.0.0.1:${port}`;

  // Register teardown before any further setup so a launch/injection failure
  // cannot leak the server or browser process.
  let browser;
  t.after(async () => {
    await browser?.close().catch(() => {});
    server.closeAllConnections?.();
    await new Promise((resolve) => server.close(resolve));
  });

  browser = await chromium.launch({
    headless: true,
    executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined,
    args: ["--no-sandbox"],
  });
  const context = await browser.newContext();
  await context.grantPermissions(["clipboard-read", "clipboard-write"], { origin });
  const page = await context.newPage();
  const pageErrors = [];
  page.on("pageerror", (error) => pageErrors.push(String(error)));

  await page.goto(origin + "/");
  // setContent keeps the http origin (a secure context for async clipboard)
  // while the real modules are injected from the worktree files.
  await page.setContent("<!doctype html><html><body><div id=\"fixture\"></div></body></html>");
  for (const file of SCRIPT_FILES) {
    await page.addScriptTag({ content: readWeb(file) });
  }

  return { page, pageErrors };
}

browserTest("real renderer + DOMParser keeps mermaid source, one full code block and the table", async (t) => {
  const { page, pageErrors } = await setupBrowser(t);
  const result = await page.evaluate(({ mdSource, markers }) => {
    const { createRenderer, esc } = window.duomuMarkdown;
    const highlighter = window.duomuHighlight.createHighlighter(esc);
    const md = createRenderer({ ...highlighter });
    const html = md(mdSource, { rich: true, copyCode: true, shareBlocks: true });
    const cleaned = window.duomuClipboard.cleanRichHtml(html);
    const holder = document.createElement("div");
    holder.innerHTML = cleaned;
    const cards = [...holder.querySelectorAll(".rich-card")].map((card) => {
      const pre = card.querySelector("pre");
      return {
        hasFlowchartPre: Boolean(pre && pre.textContent.includes("flowchart LR")),
        preText: pre ? pre.textContent : null,
        sourceCount: card.querySelectorAll(".rich-source").length,
        cardType: card.getAttribute("data-rich-card"),
      };
    });
    const controlCounts = {};
    for (const selector of window.duomuClipboard.CLIPBOARD_STRIP_SELECTORS) {
      controlCounts[selector] = holder.querySelectorAll(selector).length;
    }
    const full = holder.querySelectorAll("[data-code-full]");
    const fullText = full.length ? full[0].textContent : "";
    const map = window.duomuClipboard.richMimeMap(mdSource, cleaned);
    return {
      cards,
      controlCounts,
      fullCount: full.length,
      fullHasHidden: full.length ? full[0].hasAttribute("hidden") : null,
      fullLineHits: markers.map((marker) => fullText.includes(marker)),
      previewCount: holder.querySelectorAll("[data-code-preview]").length,
      tableTdCount: holder.querySelectorAll("table td").length,
      plainEqualsSource: map["text/plain"] === mdSource,
      htmlHasUtf8Meta: map["text/html"].startsWith('<meta charset="utf-8">'),
    };
  }, { mdSource: FIXTURE_MARKDOWN, markers: LINE_MARKERS });

  assert.equal(pageErrors.length, 0, `page errors: ${pageErrors.join(" | ")}`);

  assert.ok(result.cards.length >= 1, "at least one rich card is rendered");
  for (const card of result.cards) {
    assert.equal(card.sourceCount, 0, "the hidden .rich-source node is removed");
    if (card.cardType === "mermaid") {
      assert.equal(card.hasFlowchartPre, true, "an unhydrated mermaid card keeps its source as a visible pre");
      assert.match(card.preText, /flowchart LR; A\[Start\] --> B\[Done\]/);
    }
  }

  for (const [selector, count] of Object.entries(result.controlCounts)) {
    assert.equal(count, 0, `control selector ${selector} must be stripped`);
  }

  assert.equal(result.fullCount, 1, "exactly one full code block remains");
  assert.equal(result.fullHasHidden, false, "the full code block is unlocked");
  assert.equal(result.previewCount, 0, "the short preview is removed");
  assert.deepEqual(result.fullLineHits, new Array(20).fill(true), "all twenty source lines survive");

  assert.ok(result.tableTdCount >= 2, "table cells survive");
  assert.equal(result.plainEqualsSource, true, "text/plain stays the raw Markdown");
  assert.equal(result.htmlHasUtf8Meta, true);
});

browserTest("real copyRich writes mermaid source HTML and the exact Markdown plain flavour", async (t) => {
  const { page, pageErrors } = await setupBrowser(t);
  await page.evaluate(async (mdSource) => {
    const { createRenderer, esc } = window.duomuMarkdown;
    const highlighter = window.duomuHighlight.createHighlighter(esc);
    const md = createRenderer({ ...highlighter });
    const html = md(mdSource, { rich: true, copyCode: true, shareBlocks: true });
    const ok = await window.duomuClipboard.copyRich(mdSource, html);
    if (!ok) throw new Error("copyRich returned false");
  }, FIXTURE_MARKDOWN);

  const clipboard = await page.evaluate(async () => {
    const items = await navigator.clipboard.read();
    let html = "";
    let plain = "";
    for (const item of items) {
      if (item.types.includes("text/html")) html = await (await item.getType("text/html")).text();
      if (item.types.includes("text/plain")) plain = await (await item.getType("text/plain")).text();
    }
    return { html, plain, types: items.flatMap((item) => item.types) };
  });

  assert.equal(pageErrors.length, 0, `page errors: ${pageErrors.join(" | ")}`);
  assert.ok(clipboard.types.includes("text/html"));
  assert.ok(clipboard.types.includes("text/plain"));
  // Clipboard HTML is serialized markup, so ">" arrives escaped as &gt;.
  assert.match(clipboard.html, /flowchart LR; A\[Start\] --(?:>|&gt;) B\[Done\]/, "HTML clipboard carries the mermaid source");
  assert.match(clipboard.html, /<pre/i, "mermaid source is a pre block");
  assert.doesNotMatch(clipboard.html, /rich-source/, "the hidden source carrier is not copied");
  assert.match(clipboard.html, /R3_LINE_19/, "the last code line is in the HTML flavour");
  assert.match(clipboard.html, /<td[^>]*>1<\/td>/i, "table cell is in the HTML flavour");
  assert.equal(clipboard.plain, FIXTURE_MARKDOWN, "plain clipboard flavour is the original Markdown");
});
