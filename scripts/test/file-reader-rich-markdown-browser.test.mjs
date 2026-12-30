// Real-browser E2E tests for Mermaid + rich Markdown rendering and source-line
// quote selection in the in-app side file reader (#fv-body), standalone wide
// file reader (#/file -> #rv-body), and Feishu .md attachment preview
// (openInboxFile), across light/dark themes, zh/en locales, and 1440/900/390
// viewports. All fixtures are synthetic.
import assert from "node:assert/strict";
import { mkdir, readFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { join } from "node:path";
import { after, before, test } from "node:test";
import { demoDir, installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
if (!playwright) throw new Error("Run sh scripts/check.sh --component frontend or set COLLIE_TEST_PLAYWRIGHT.");
const shotDir = process.env.DUOMU_FILE_READER_SCREENSHOTS || "";

let browser;
before(async () => {
  browser = await createRequire(import.meta.url)(playwright).chromium.launch();
  if (shotDir) await mkdir(shotDir, { recursive: true });
});
after(async () => { await browser?.close(); });

function buildSampleDoc(lang) {
  const en = lang === "en";
  return [
    en ? "# Sync Pipeline Design" : "# 同步链路设计说明", // 1
    "", // 2
    en ? "Write path overview with `sync_maintain` and `sync_commit`." : "写链路总览：`sync_maintain` 与 `sync_commit`。", // 3
    "", // 4
    en ? "```mermaid Write Pipeline" : "```mermaid 写链路时序", // 5
    "sequenceDiagram", // 6
    en ? "    participant Agent as Host Agent (LLM)" : "    participant Agent as 宿主 Agent (LLM)", // 7
    en ? "    participant Server as Index Server" : "    participant Server as 索引服务", // 8
    en ? "    participant Core as Scope/Budget/Lock/CAS" : "    participant Core as 范围/预算/锁/CAS", // 9
    en ? "    participant Disk as Git Repo & Store" : "    participant Disk as Git 仓库 & 存储", // 10
    "", // 11
    "    Agent->>Server: 1. sync_maintain()", // 12
    en ? "    Server->>Core: Safe Inventory (Git + Filter)<br/>Managed Scope" : "    Server->>Core: 安全清单 (Git 跟踪+黑名单)<br/>受管范围", // 13
    en ? "    Core-->>Server: Pending batch + 24KB budget" : "    Core-->>Server: 待写集合 + 24KB 传输预算", // 14
    en ? "    Server-->>Agent: Candidate list + validation rules" : "    Server-->>Agent: 返回候选列表 + 校验规则", // 15
    en ? "    Note over Agent: 2. Read files and draft entries" : "    Note over Agent: 2. 本地读源码并编写条目", // 16
    "    Agent->>Server: 3. sync_commit(batch_id)", // 17
    en ? "    alt Invalid entry" : "    alt 任一条目不合格", // 18
    en ? "        Core-->>Agent: Return repair_required" : "        Core-->>Agent: 返回 repair_required 列表", // 19
    en ? "    else All valid" : "    else 全部合格", // 20
    en ? "        Core->>Disk: Acquire atomic lock & CAS swap" : "        Core->>Disk: 获取原子锁并 CAS 原子替换", // 21
    en ? "        Server-->>Agent: Return aligned" : "        Server-->>Agent: 返回 aligned / 下一批提示", // 22
    "    end", // 23
    "```", // 24
    "", // 25
    "```kpi", // 26
    en ? "P95 Latency | 14 ms | Down 3 ms" : "P95 延迟 | 14 ms | 下降 3 ms", // 27
    en ? "Success Rate | 99.94% | 7d rolling" : "成功率 | 99.94% | 近 7 天", // 28
    en ? "Active Locks | 1 | Single writer" : "活跃锁 | 1 | 单写者", // 29
    en ? "Batch Budget | 32 KB | Per turn" : "批次预算 | 32 KB | 单轮上限", // 30
    "```", // 31
    "", // 32
    en ? "> [!WARNING] Concurrency Guard" : "> [!WARNING] 并发边界", // 33
    en ? "> Always verify source digest before swap." : "> 原子替换前必须复核源指纹。", // 34
    en ? "> Reject stale batches cleanly." : "> 发现过期批次直接拒绝。", // 35
    "", // 36
    "<details open>", // 37
    en ? "<summary>Validation Checklist</summary>" : "<summary>校验清单</summary>", // 38
    en ? "Every batch verifies checksum and schema." : "每个批次都会校验指纹与结构。", // 39
    en ? "- Plain list item for quoting" : "- 用于划词引用的普通列表项", // 40
    en ? "- [x] Lock acquisition verified" : "- [x] 已校验原子锁获取", // 41
    en ? "- [ ] Archive old ledger" : "- [ ] 归档旧账本", // 42
    "</details>", // 43
    "", // 44
    en ? "```svg Signal Badge" : "```svg 状态示意", // 45
    '<svg viewBox="0 0 180 48"><rect x="2" y="4" width="176" height="40" rx="8" fill="var(--bg)" stroke="var(--line-2)"/><circle cx="24" cy="24" r="6" fill="var(--ok)"/><text x="40" y="28" font-size="13" fill="var(--fg)">CAS Ready</text></svg>', // 46
    "```", // 47
    "", // 48
    en ? "| Stage | Owner | Latency | Status |" : "| 阶段 | 负责方 | 耗时 | 状态 |", // 49
    "| --- | --- | ---: | --- |", // 50
    en ? "| Scan | Core | 4 ms | Ready |" : "| 扫描 | Core | 4 ms | 就绪 |", // 51
    en ? "| Commit | Disk | 10 ms | Ready |" : "| 提交 | Disk | 10 ms | 就绪 |", // 52
    "", // 53
    "```go", // 54
    "func commitBatch(id string) error {", // 55
    "\treturn swapVolume(id)", // 56
    "}", // 57
    "```", // 58
  ].join("\n");
}

function buildInboxHostileDoc(lang) {
  const en = lang === "en";
  return [
    en ? "# Attachment Security Check" : "# 飞书附件安全与富文本核验",
    "",
    en ? "```mermaid Attachment Flow" : "```mermaid 附件流程图",
    "sequenceDiagram",
    "    participant Sender",
    "    participant Reader",
    "    Sender->>Reader: Markdown<br/>Attachment",
    "```",
    "",
    "<script>window.__xss = (window.__xss || 0) + 1;</script>",
    '<img src="x" onerror="window.__xss = (window.__xss || 0) + 2">',
    '<details onclick="window.__xss = 3"><summary>Blocked</summary>No</details>',
    "",
    "```svg Cleanable",
    '<svg viewBox="0 0 120 36" onload="window.__xss = 4"><script>window.__xss = 5</script><rect x="2" y="2" width="116" height="32" rx="6" fill="var(--bg)" stroke="var(--line-2)"/><text x="16" y="22" font-size="12" fill="var(--fg)">Safe SVG</text></svg>',
    "```",
    "",
    "```html-card Card",
    '<p>Sandboxed card</p><script>window.__xss = 6</script><img src="x" onerror="window.__xss = 7">',
    "```",
    "",
    "```mermaid Blocked Directive",
    '%%{init:{"securityLevel":"loose"}}%%',
    "sequenceDiagram",
    "    A->>B: Should fallback",
    "```",
  ].join("\n");
}

function installFixtureShim(docText, inboxText) {
  const prevFetch = window.fetch.bind(window);
  window.fetch = async (input, init) => {
    const url = new URL(typeof input === "string" ? input : input.url, location.href);
    const method = (init?.method || (typeof input !== "string" ? input.method : "") || "GET").toUpperCase();
    if (url.pathname === "/api/file" && /rich-guide\.md$/.test(url.searchParams.get("path") || "")) {
      const blob = new Blob([docText]);
      const headers = {
        "Content-Type": "application/octet-stream",
        "X-File-Kind": "text",
        "X-File-Size": String(blob.size),
        "X-File-Path": encodeURIComponent("~/code/shop-api/docs/rich-guide.md"),
        "X-File-Version": "a1b2c3d",
      };
      if (method === "HEAD") {
        return new Response(null, { headers });
      }
      return new Response(blob, { headers });
    }
    if (url.pathname === "/api/inbox/media" && url.searchParams.get("id") === "feishu-md-1") {
      const blob = new Blob([inboxText], { type: "text/markdown; charset=utf-8" });
      const headers = {
        "Content-Type": "text/markdown; charset=utf-8",
        "X-File-Kind": "text",
        "X-File-Size": String(blob.size),
      };
      if (method === "HEAD") return new Response(null, { headers });
      return new Response(blob, { headers });
    }
    return prevFetch(input, init);
  };
}

async function openFixturePage({ width, height, theme, lang, touch = false, hash = "#/collie" }) {
  const context = await browser.newContext({
    viewport: { width, height },
    isMobile: touch,
    hasTouch: touch,
    deviceScaleFactor: 2,
    serviceWorkers: "block",
    locale: lang === "en" ? "en-US" : "zh-CN",
    reducedMotion: "reduce",
  });
  await installDemoRoute(context);
  const demo = await readFile(join(demoDir, "demo.js"), "utf8");
  const docText = buildSampleDoc(lang);
  const inboxText = buildInboxHostileDoc(lang);
  await context.route("http://collie-test.local/demo.js", (route) => route.fulfill({
    contentType: "application/javascript; charset=utf-8",
    body: demo + `\n;(${installFixtureShim})(${JSON.stringify(docText)}, ${JSON.stringify(inboxText)});\n`,
  }));
  await context.addInitScript(({ theme, lang }) => {
    if (window !== window.top) return;
    localStorage.setItem("duomu.theme", JSON.stringify(theme));
    localStorage.setItem("duomu.lang", JSON.stringify(lang));
  }, { theme, lang });
  const page = await context.newPage();
  const pageErrors = [];
  page.on("pageerror", (err) => pageErrors.push(err.message));
  await page.goto(`http://collie-test.local/${hash}`, { waitUntil: "networkidle" });
  return { context, page, pageErrors };
}

async function waitForMermaidSVG(page, containerSelector, expectedText = /sync_maintain/) {
  const card = page.locator(`${containerSelector} figure.rich-card[data-rich-card="mermaid"]`).first();
  await card.waitFor({ state: "visible", timeout: 15000 });
  const frameEl = card.locator("iframe.rich-diagram");
  await frameEl.waitFor({ state: "visible", timeout: 15000 });
  const frame = card.frameLocator("iframe.rich-diagram");
  const svg = frame.locator("#diagram svg");
  await svg.waitFor({ state: "visible", timeout: 15000 });
  const box = await svg.boundingBox();
  assert.ok(box && box.width > 80 && box.height > 80, `mermaid SVG rendered with non-trivial bounds: ${JSON.stringify(box)}`);
  const errNote = await card.locator(".rich-visual-note").count();
  assert.equal(errNote, 0, "valid sequenceDiagram with <br/> must not fall back to error note");
  const tspanTexts = await svg.locator("text, tspan").allTextContents();
  assert.ok(tspanTexts.some((t) => expectedText.test(t)), `sequenceDiagram message text rendered inside SVG (got: ${tspanTexts.slice(0, 6).join(" | ")})`);
  // Wait for expand button to enable after duomu-diagram-size postMessage.
  await page.waitForFunction((sel) => {
    const btn = document.querySelector(`${sel} figure.rich-card[data-rich-card="mermaid"] [data-rich-expand]`);
    return btn && !btn.disabled;
  }, containerSelector, { timeout: 10000 });
  return { card, svg };
}

async function assertRichBlocksAndLayout(page, containerSelector, { lang, theme, touch = false }) {
  await waitForMermaidSVG(page, containerSelector);
  const stats = await page.evaluate((sel) => {
    const root = document.querySelector(sel);
    const kpiCount = root.querySelectorAll("dl.rich-kpi > div").length;
    const callout = root.querySelector('aside.rich-callout[data-tone="warning"]');
    const details = root.querySelector("details.rich-details");
    const svg = root.querySelector('figure.rich-card[data-rich-card="svg"] .rich-canvas > svg');
    const tableTools = root.querySelectorAll(".rich-table .md-table-copy").length;
    const shareButtons = root.querySelectorAll("[data-share-block]").length;
    const codeCopy = root.querySelectorAll(".md-code .md-code-copy").length;
    const docOverflow = document.documentElement.scrollWidth - window.innerWidth;
    const scroller = root.closest("#fv-body, #rv-scroller") || root;
    const containerOverflow = scroller.scrollWidth - scroller.clientWidth;
    const chromeTexts = [
      ...document.querySelectorAll("#fv-head, .rv-head, .rich-card figcaption, .md-code-bar, .md-code-fold, .md-table-tools, .md-table-scroll-hint, .rich-callout > strong"),
    ].filter((el) => el.getClientRects().length > 0).map((el) => el.innerText.trim()).join(" | ");
    const toolbarBoxes = [
      ...root.querySelectorAll(".rich-table .md-table-copy, .rich-card .rich-actions button"),
    ].filter((el) => el.getClientRects().length > 0).map((el) => {
      const r = el.getBoundingClientRect();
      const af = getComputedStyle(el, "::after");
      const hasAf = af.content && af.content !== "none" && af.position === "absolute";
      const hitW = Math.max(r.width, hasAf ? (parseFloat(af.width) || 0) : 0);
      const hitH = Math.max(r.height, hasAf ? (parseFloat(af.height) || 0) : 0);
      return {
        label: el.getAttribute("aria-label") || el.textContent.trim(),
        width: Math.round(r.width * 10) / 10,
        height: Math.round(r.height * 10) / 10,
        hitW: Math.round(hitW * 10) / 10,
        hitH: Math.round(hitH * 10) / 10,
      };
    });
    return {
      actualTheme: document.documentElement.dataset.theme,
      actualLang: document.documentElement.dataset.lang,
      kpiCount,
      hasCallout: !!callout,
      hasDetails: !!details,
      hasSvg: !!svg,
      tableTools,
      shareButtons,
      codeCopy,
      docOverflow,
      containerOverflow,
      chromeTexts,
      toolbarBoxes,
    };
  }, containerSelector);

  assert.equal(stats.actualTheme, theme, `theme applied (${theme})`);
  assert.equal(stats.actualLang, lang, `lang applied (${lang})`);

  assert.equal(stats.kpiCount, 4, "kpi block renders 4 items");
  assert.equal(stats.hasCallout, true, "warning callout renders");
  assert.equal(stats.hasDetails, true, "details block renders");
  assert.equal(stats.hasSvg, true, "safe inline SVG renders");
  assert.equal(stats.tableTools, 2, "rich table TSV + MD buttons render");
  assert.equal(stats.shareButtons, 0, "file reader omits chat share-block buttons");
  assert.equal(stats.codeCopy, 1, "fenced code block renders copy button");
  const minHit = touch ? 44 : 32;
  assert.ok(stats.toolbarBoxes.length >= 5, `expected >=5 table/card toolbar buttons, got ${stats.toolbarBoxes.length}`);
  for (const box of stats.toolbarBoxes) {
    assert.ok(box.height >= 31 && box.height <= 34, `${containerSelector} toolbar button "${box.label}" visible height ${box.height}px stays compact 32px`);
    assert.ok(
      box.hitH >= minHit && box.hitW >= 31,
      `${containerSelector} toolbar button "${box.label}" hit target ${box.hitW}x${box.hitH}px < ${minHit}px`,
    );
  }
  assert.ok(stats.docOverflow <= 1, `no document horizontal overflow (got ${stats.docOverflow})`);
  assert.ok(stats.containerOverflow <= 1, `no reader container horizontal overflow (got ${stats.containerOverflow})`);
  if (lang === "en") {
    assert.doesNotMatch(stats.chromeTexts, /[\u4e00-\u9fff]/, `English mode UI chrome must have zero Han chars: ${stats.chromeTexts}`);
  }
}

async function selectAndAssertQuoteLine(page, selector, expectedStart, expectedEnd = expectedStart) {
  await page.evaluate((sel) => {
    const el = document.querySelector(sel);
    if (!el) throw new Error("missing element: " + sel);
    el.scrollIntoView({ block: "center", behavior: "instant" });
    const walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
    let textNode = null;
    while ((textNode = walker.nextNode())) {
      if (textNode.data.trim()) break;
    }
    if (!textNode) throw new Error("no text node inside " + sel);
    const range = document.createRange();
    range.setStart(textNode, 0);
    range.setEnd(textNode, Math.min(textNode.data.length, 10));
    const selection = getSelection();
    selection.removeAllRanges();
    selection.addRange(range);
    document.dispatchEvent(new Event("selectionchange"));
  }, selector);
  const pattern = expectedStart === expectedEnd
    ? `^(?:第\\s*${expectedStart}\\s*行|Line\\s+${expectedStart})$`
    : `^(?:第\\s*${expectedStart}–${expectedEnd}\\s*行|Lines\\s+${expectedStart}–${expectedEnd})$`;
  const qbar = page.locator(".qbar:not(.chat-quote-bar):not(.prompt-inbox-selection)");
  await page.waitForFunction((pat) => {
    const bar = document.querySelector(".qbar:not(.chat-quote-bar):not(.prompt-inbox-selection)");
    if (!bar || bar.hidden) return false;
    const text = (bar.querySelector(".q-where")?.innerText || "").trim();
    return new RegExp(pat).test(text);
  }, pattern, { timeout: 5000 });
  const where = (await qbar.locator(".q-where").innerText()).trim();
  assert.match(where, new RegExp(pattern), `selection in ${selector} reported "${where}", expected ${expectedStart}${expectedEnd === expectedStart ? "" : `–${expectedEnd}`}`);
  return qbar;
}

const MATRIX = [
  { name: "desktop-light-zh", width: 1440, height: 900, theme: "light", lang: "zh", touch: false },
  { name: "desktop-dark-en", width: 1440, height: 900, theme: "dark", lang: "en", touch: false },
  { name: "half-light-zh", width: 900, height: 760, theme: "light", lang: "zh", touch: false },
  { name: "phone-dark-zh", width: 390, height: 844, theme: "dark", lang: "zh", touch: true },
  { name: "phone-light-en", width: 390, height: 844, theme: "light", lang: "en", touch: true },
];

for (const tc of MATRIX) {
  test(`in-app side reader and standalone #/file render Mermaid + rich blocks cleanly (${tc.name})`, async () => {
    // 1. Standalone wide file page (#/file?path=...)
    {
      const { context, page, pageErrors } = await openFixturePage({
        ...tc,
        hash: "#/file?path=~/code/shop-api/docs/rich-guide.md",
      });
      try {
        await assertRichBlocksAndLayout(page, "#rv-body", { lang: tc.lang, theme: tc.theme, touch: tc.touch });
        if (shotDir) {
          await page.screenshot({ path: join(shotDir, `wide-${tc.name}.png`), fullPage: false });
          if (tc.name === "desktop-light-zh" || tc.name === "desktop-dark-en") {
            await page.locator("#rv-body .md-code").scrollIntoViewIfNeeded();
            await page.screenshot({ path: join(shotDir, `wide-${tc.name}-lower.png`), fullPage: false });
            await page.locator("#rv-body h2").first().scrollIntoViewIfNeeded();
          }
        }
        if (tc.name === "desktop-light-zh") {
          // Verify Mermaid expand viewer opens cleanly
          await page.locator('#rv-body figure.rich-card[data-rich-card="mermaid"] [data-rich-expand]').click();
          await page.locator("#rich-viewer-modal[open]").waitFor({ state: "visible", timeout: 5000 });
          await page.locator("#rich-viewer-modal .rich-dialog-head button").last().click();
          await page.locator("#rich-viewer-modal[open]").waitFor({ state: "hidden", timeout: 5000 });

          // Verify rich + sourceLines quoting across KPI 2nd item, <summary>, list, task, callout, details body, table, code
          await selectAndAssertQuoteLine(page, "#rv-body dl.rich-kpi > div:nth-child(2)", 28);
          await selectAndAssertQuoteLine(page, "#rv-body details.rich-details > summary", 38);
          await selectAndAssertQuoteLine(page, '#rv-body li[data-source-line="40"]', 40);
          await selectAndAssertQuoteLine(page, '#rv-body li.rich-task[data-source-line="41"]', 41);
          await selectAndAssertQuoteLine(page, '#rv-body aside.rich-callout span[data-source-line="34"]', 34);
          await selectAndAssertQuoteLine(page, '#rv-body details.rich-details span[data-source-line="39"]', 39);
          await selectAndAssertQuoteLine(page, '#rv-body tr[data-source-line="51"] td', 51);
          await selectAndAssertQuoteLine(page, '#rv-body .md-code[data-source-line="54"] pre code', 54, 58);
        }
        assert.deepEqual(pageErrors, [], `zero pageerror in wide ${tc.name}`);
      } finally {
        await context.close();
      }
    }

    // 2. In-app side file reader (#file-view / #fv-body)
    {
      const { context, page, pageErrors } = await openFixturePage({ ...tc, hash: "#/collie" });
      try {
        await page.waitForSelector("#super-thread", { timeout: 15000 });
        await page.evaluate(() => {
          const a = document.createElement("a");
          a.className = "fpath";
          a.href = "#";
          a.dataset.path = "~/code/shop-api/docs/rich-guide.md";
          a.textContent = "rich-guide.md";
          document.querySelector("#super-thread").append(a);
          a.click();
        });
        await assertRichBlocksAndLayout(page, "#fv-body", { lang: tc.lang, theme: tc.theme, touch: tc.touch });
        if (shotDir) {
          await page.screenshot({ path: join(shotDir, `side-${tc.name}.png`), fullPage: false });
        }
        if (tc.name === "desktop-light-zh" || tc.name === "desktop-dark-en") {
          // Commit a real quote from the 2nd KPI card and verify badge lands on the 2nd card only
          const kpiQbar = await selectAndAssertQuoteLine(page, "#fv-body dl.rich-kpi > div:nth-child(2)", 28);
          await kpiQbar.locator("button.q-main").click();
          await page.waitForSelector("#fv-body dl.rich-kpi > div:nth-child(2).q-on dt .q-num", { timeout: 5000 });
          const kpiMark = await page.evaluate(() => ({
            firstMarked: document.querySelector("#fv-body dl.rich-kpi > div:nth-child(1)").classList.contains("q-on"),
            firstBadges: document.querySelectorAll("#fv-body dl.rich-kpi > div:nth-child(1) .q-num").length,
            secondBadges: document.querySelectorAll("#fv-body dl.rich-kpi > div:nth-child(2) dt .q-num").length,
          }));
          assert.deepEqual(kpiMark, { firstMarked: false, firstBadges: 0, secondBadges: 1 }, "KPI 2nd item quote badge lands strictly on 2nd card");

          // Commit a real quote from a rich task item into the main chat composer
          const qbar = await selectAndAssertQuoteLine(page, '#fv-body li.rich-task[data-source-line="41"]', 41);
          if (tc.lang === "en") {
            const qbarText = await qbar.innerText();
            assert.doesNotMatch(qbarText, /[\u4e00-\u9fff]/, `English .qbar must have zero Han chars: ${qbarText}`);
          }
          await qbar.locator("button.q-main").click();
          await page.waitForSelector('#fv-body li.rich-task[data-source-line="41"].q-on .q-num', { timeout: 5000 });
          await page.waitForSelector("#super-composer .qd:not([hidden]) .qd-it", { timeout: 5000 });
        }
        assert.deepEqual(pageErrors, [], `zero pageerror in side ${tc.name}`);
      } finally {
        await context.close();
      }
    }
  });
}

test("Feishu .md attachment preview renders Mermaid + SVG safely with zero XSS execution", async () => {
  for (const tc of [
    { name: "inbox-light-zh", width: 1440, height: 900, theme: "light", lang: "zh" },
    { name: "inbox-dark-en", width: 1440, height: 900, theme: "dark", lang: "en" },
  ]) {
    const { context, page, pageErrors } = await openFixturePage({ ...tc, hash: "#/collie" });
    try {
      await page.waitForSelector("#super-thread", { timeout: 15000 });
      await page.evaluate(() => {
        const btn = document.createElement("button");
        btn.type = "button";
        btn.dataset.inboxPreview = "";
        btn.dataset.previewUrl = "/api/inbox/media?id=feishu-md-1";
        btn.dataset.previewName = "sync-spec.md";
        btn.dataset.previewKind = "file";
        btn.textContent = "sync-spec.md";
        document.querySelector("#super-thread").append(btn);
        btn.click();
      });
      await waitForMermaidSVG(page, "#fv-body", /Attachment/);
      // Wait for blocked-directive mermaid card to render its safe fallback error note
      await page.waitForSelector('#fv-body figure.rich-card[data-rich-card="mermaid"] .rich-visual-note', { timeout: 15000 });
      const check = await page.evaluate(() => ({
        xss: window.__xss ?? 0,
        svgCount: document.querySelectorAll('#fv-body figure.rich-card[data-rich-card="svg"] .rich-canvas > svg').length,
        svgScripts: document.querySelectorAll('#fv-body figure.rich-card[data-rich-card="svg"] script').length,
        htmlFrame: document.querySelector('#fv-body figure.rich-card[data-rich-card="html"] iframe.rich-html-card')?.getAttribute("sandbox"),
        overflow: document.documentElement.scrollWidth - window.innerWidth,
      }));
      assert.equal(check.xss, 0, "zero XSS script execution from hostile Feishu .md attachment");
      assert.equal(check.svgCount, 1, "sanitized SVG rendered");
      assert.equal(check.svgScripts, 0, "script stripped from SVG");
      assert.equal(check.htmlFrame, "allow-scripts", "html-card isolated inside sandboxed opaque iframe");
      assert.ok(check.overflow <= 1, `no horizontal overflow in inbox preview (${check.overflow})`);
      if (shotDir) {
        await page.screenshot({ path: join(shotDir, `${tc.name}.png`), fullPage: false });
      }
      assert.deepEqual(pageErrors, [], `zero pageerror in ${tc.name}`);
    } finally {
      await context.close();
    }
  }
});
