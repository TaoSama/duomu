import assert from "node:assert/strict";
import { mkdir, readFile } from "node:fs/promises";
import { createServer } from "node:http";
import { createRequire } from "node:module";
import { extname, join } from "node:path";
import { after, before, test } from "node:test";

const playwrightPath = process.env.COLLIE_TEST_PLAYWRIGHT;
const screenshotRoot = process.env.COLLIE_TEST_SCREENSHOTS;
const docsRoot = new URL("../../docs/", import.meta.url);
const contentTypes = {
  ".html": "text/html", ".js": "text/javascript", ".css": "text/css",
  ".png": "image/png", ".svg": "image/svg+xml", ".webp": "image/webp",
  ".woff2": "font/woff2",
};
const messages = [
  { id: "e701", role: "user", text: "怎样确认分页顺序？", at: "2026-11-12T08:00:00Z" },
  {
    id: "e702", role: "collie", topic: "分页校验", at: "2026-11-12T08:01:00Z",
    text: "## 按游标检查\n\n- [x] 核对同秒记录\n- [ ] 复核下一页\n\n| 校验 | 结果 |\n| --- | --- |\n| 重复 | 无 |\n\n按 **`created_at` 与 `id`** 排序。",
  },
].map((message) => ({ ...message, thread: "chat:main" }));

let browser, server, address;
before(async () => {
  if (!playwrightPath) return;
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  browser = await chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM });
  server = createServer(async (req, res) => {
    try {
      const pathname = new URL(req.url, "http://fixture").pathname;
      const asset = new URL(pathname.slice(1) + (pathname.endsWith("/") ? "index.html" : ""), docsRoot);
      if (!asset.href.startsWith(docsRoot.href)) {
        res.writeHead(404).end();
        return;
      }
      const data = await readFile(asset);
      res.setHeader("content-type", contentTypes[extname(asset.pathname)] || "application/octet-stream");
      res.end(data);
    } catch (error) {
      res.writeHead(error.code === "ENOENT" ? 404 : 500).end();
    }
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  address = `http://127.0.0.1:${server.address().port}/demo/#/collie`;
  if (screenshotRoot) await mkdir(screenshotRoot, { recursive: true });
});
after(async () => {
  await browser?.close();
  if (server) await new Promise((resolve, reject) => server.close((error) => error ? reject(error) : resolve()));
});

async function withShare({ width = 1440, lang = "zh", theme = "light" }, run) {
  const mobile = width === 390;
  const page = await browser.newPage({
    viewport: { width, height: mobile ? 844 : 900 }, isMobile: mobile, hasTouch: mobile,
    deviceScaleFactor: 2, locale: lang === "en" ? "en-US" : "zh-CN", timezoneId: "UTC",
  });
  try {
    const errors = [];
    page.on("pageerror", (error) => errors.push(error.message));
    await page.addInitScript(({ lang, theme }) => {
      localStorage.setItem("duomu.lang", JSON.stringify(lang));
      localStorage.setItem("duomu.theme", JSON.stringify(theme));
    }, { lang, theme });
    await page.route("**/demo.js", async (route) => {
      const response = await route.fetch();
      const marker = "  // ?auto-pick adds";
      const source = await response.text();
      assert.ok(source.includes(marker));
      await route.fulfill({ response, body: source.replace(marker, `  entries.push(...${JSON.stringify(messages)});\n${marker}`) });
    });
    await page.goto(address);
    const message = page.locator('.msg[data-id="e702"]');
    await message.waitFor();
    if (!mobile) await message.hover();
    const button = message.locator(".share-card-btn");
    if (await button.isVisible()) await button.click();
    else await button.evaluate((element) => element.click());
    const dialog = page.locator("#share-card-modal[open]");
    await dialog.waitFor();
    await page.evaluate(() => document.fonts.ready);
    await run(page, dialog);
    assert.deepEqual(errors, []);
  } finally {
    await page.context().close();
  }
}

function choose(dialog, name, value) {
  return dialog.locator(`[data-sc-appearance="${name}"][value="${value}"]`).click();
}

async function capture(page, name, resetScroll = true) {
  if (!screenshotRoot) return;
  if (resetScroll) await page.evaluate(() => {
    for (const area of document.querySelectorAll(".sc-body, .sc-controls, .sc-stage")) area.scrollTop = 0;
  });
  const preview = page.locator("#sc-png-img:visible");
  if (await preview.count()) {
    await page.waitForFunction(() => document.querySelector("#sc-png-img").naturalWidth > 0);
    await preview.evaluate((img) => img.decode());
  }
  await page.screenshot({ path: join(screenshotRoot, `r2-${name}.png`) });
}

test("share edit previews keep text and completed checkmarks readable across opposing themes", { skip: !playwrightPath }, async (t) => {
  for (const theme of ["light", "dark"]) {
    await t.test(theme, () => withShare({ theme }, async (page, dialog) => {
      await choose(dialog, "tone", theme === "light" ? "dark" : "light");
      for (const layout of ["page", "frame"]) {
        await choose(dialog, "layout", layout);
        if (layout === "page") await choose(dialog, "pageSurface", theme === "light" ? "charcoal" : "cream");
        for (const mode of ["trim", "redact"]) {
          await dialog.locator(`[data-sc-mode="${mode}"]`).click();
          const contrast = await dialog.locator("#sc-live-card").evaluate((card) => {
            const canvas = document.createElement("canvas");
            canvas.width = canvas.height = 1;
            const ctx = canvas.getContext("2d", { willReadFrequently: true });
            const luminance = (color) => {
              ctx.clearRect(0, 0, 1, 1);
              ctx.fillStyle = color;
              ctx.fillRect(0, 0, 1, 1);
              const rgb = [...ctx.getImageData(0, 0, 1, 1).data].slice(0, 3).map((byte) => {
                const value = byte / 255;
                return value <= .04045 ? value / 12.92 : ((value + .055) / 1.055) ** 2.4;
              });
              return .2126 * rgb[0] + .7152 * rgb[1] + .0722 * rgb[2];
            };
            const paper = getComputedStyle(card).backgroundColor;
            return Object.fromEntries([".sc-eyebrow", ".sc-card-date", ".sc-table th", ".sc-brand-foot", ".sc-task-box.is-done"].map((selector) => {
              const node = card.querySelector(selector);
              const style = getComputedStyle(node);
              const background = style.backgroundColor === "rgba(0, 0, 0, 0)" ? paper : style.backgroundColor;
              const [a, b] = [luminance(style.color), luminance(background)].sort((x, y) => y - x);
              return [selector, (a + .05) / (b + .05)];
            }));
          });
          for (const [selector, ratio] of Object.entries(contrast)) {
            assert.ok(ratio >= 4.5, `${layout} ${mode} ${selector}: ${ratio.toFixed(2)}:1`);
          }
          if (layout === "page") await capture(page, `contrast-${theme}-${mode}`);
        }
      }
    }));
  }
});

test("share appearance labels and options fit Chinese and English viewports", { skip: !playwrightPath }, async (t) => {
  for (const lang of ["en", "zh"]) {
    for (const width of [1440, 1080, 960, 390]) {
      await t.test(`${lang} ${width}`, () => withShare({ lang, width }, async (page, dialog) => {
        for (const layout of ["page", "frame"]) {
          await choose(dialog, "layout", layout);
          const collisions = await dialog.locator(".sc-appearance").evaluate((appearance) => {
            const problems = [];
            const textBounds = (element) => {
              const range = document.createRange();
              range.selectNodeContents(element);
              return range.getBoundingClientRect();
            };
            for (const row of appearance.querySelectorAll(".sc-appearance-row")) {
              if (!row.getClientRects().length) continue;
              const label = row.querySelector(".sc-label");
              const group = row.querySelector(".sc-seg").getBoundingClientRect();
              const text = textBounds(label);
              if (text.bottom > group.top && text.right > group.left - 2) problems.push(label.textContent);
              for (const button of row.querySelectorAll(".sc-seg-btn")) {
                const bounds = button.getBoundingClientRect();
                const labelBounds = textBounds(button);
                if (labelBounds.left < bounds.left || labelBounds.right > bounds.right || button.scrollWidth > button.clientWidth) {
                  problems.push(button.textContent);
                }
              }
            }
            for (const element of appearance.closest(".sc-sheet").querySelectorAll(".sc-body, .sc-controls, .sc-stage, .sc-foot")) {
              if (element.scrollWidth > element.clientWidth) problems.push(element.className);
            }
            return problems;
          });
          assert.deepEqual(collisions, [], layout);
          if (layout === "page") {
            await capture(page, `${lang}-${width}`);
            if (width === 390 && lang === "en" && screenshotRoot) {
              await dialog.locator(".sc-appearance").scrollIntoViewIfNeeded();
              await capture(page, "en-390-controls", false);
            }
          }
        }
      }));
    }
  }
});

test("share width slider keeps the mobile hit area and keyboard focus without an input box", { skip: !playwrightPath }, async () => {
  await withShare({ width: 390 }, async (page, dialog) => {
    const slider = dialog.locator("#sc-width-slider");
    await slider.scrollIntoViewIfNeeded();
    await slider.press("ArrowRight");
    await page.waitForFunction(() => document.querySelector("#sc-width-val").textContent === "620 px");
    const style = await slider.evaluate((element) => {
      const css = getComputedStyle(element);
      return {
        height: element.getBoundingClientRect().height, border: css.borderTopWidth,
        background: css.backgroundColor, padding: css.paddingInlineStart, shadow: css.boxShadow,
        keyboardFocus: css.outlineStyle !== "none",
      };
    });
    assert.ok(style.height >= 44);
    assert.deepEqual(style, {
      height: style.height, border: "0px", background: "rgba(0, 0, 0, 0)", padding: "0px",
      shadow: "none", keyboardFocus: true,
    });
    await slider.blur();
    await capture(page, "zh-390-slider", false);
  });
});

test("share card renders Mermaid on demand in light and dark themes and renders full tables inside details", { skip: !playwrightPath }, async () => {
  const richMessages = [
    { id: "e801", role: "user", text: "汇总本次配额与流转规则", at: "2026-12-22T14:47:00Z", thread: "chat:main" },
    {
      id: "e802", role: "collie", topic: "配额与流转汇总", at: "2026-12-22T14:48:00Z", thread: "chat:main",
      text: [
        "```kpi",
        "日免费额度 | 60 分钟/天 | 每日零点自动重置",
        "滚动窗口 | 7 天窗 × 35% | 付费用户日免费用完后触发，滚动 5 小时重置并继续生效",
        "```",
        "",
        "```timeline",
        "done | 完成口径核对",
        "running | 验证分享图导出",
        "```",
        "",
        "```svg 状态徽章",
        '<svg viewBox="0 0 120 32" xmlns="http://www.w3.org/2000/svg"><rect width="120" height="32" rx="6" fill="var(--bg-2)" stroke="var(--line-2)"/><text x="60" y="20" text-anchor="middle" fill="var(--fg)" font-size="12">OK</text></svg>',
        "```",
        "",
        "> [!NOTE]",
        "> 优先扣减当日免费额度，再扣共享池。",
        "",
        "```mermaid",
        "flowchart LR",
        "  A[1. 日免费额度] --> B[2. 共享免费池]",
        "  B --> C[3. 5小时滚动窗]",
        "  C --> D[4. 7天滚动窗]",
        "  D --> E[5. 月度套餐池]",
        "```",
        "",
        "<details>",
        "<summary>各功能现有日免费额度参考（每日 00:00 重置）</summary>",
        "",
        "| 功能 | 日免费额度 |",
        "| --- | --- |",
        "| 语音通话 / 视频通话 | 60 分钟/天 / 30 分钟/天 |",
        "| 生图 / 生视频 | 60 张/天 / 100 秒/天 |",
        "| 演示文稿生成 | 3 轮/天 |",
        "| 录音纪要转写 | 120 分钟/天 |",
        "| 文档智能总结 | 20 篇/天 |",
        "",
        "</details>",
      ].join("\n"),
    },
  ];
  const page = await browser.newPage({
    viewport: { width: 1440, height: 900 }, deviceScaleFactor: 2, locale: "zh-CN", timezoneId: "UTC",
  });
  try {
    const errors = [];
    page.on("pageerror", (error) => errors.push(error.message));
    await page.addInitScript(() => {
      if (window !== window.top) return;
      localStorage.setItem("duomu.lang", JSON.stringify("zh"));
      localStorage.setItem("duomu.theme", JSON.stringify("light"));
    });
    await page.route("**/demo.js", async (route) => {
      const response = await route.fetch();
      const marker = "  // ?auto-pick adds";
      const source = await response.text();
      await route.fulfill({ response, body: source.replace(marker, `  entries.push(...${JSON.stringify(richMessages)});\n${marker}`) });
    });
    await page.goto(address);
    const message = page.locator('.msg[data-id="e802"]');
    await message.waitFor();

    // Simulate unmounted/offscreen Mermaid iframe in chat DOM before clicking share.
    await message.evaluate((el) => {
      for (const frame of el.querySelectorAll("iframe.rich-diagram")) frame.remove();
    });
    await message.locator(".share-card-btn").evaluate((el) => el.click());
    const dialog = page.locator("#share-card-modal[open]");
    await dialog.waitFor();

    const waitReady = () => page.waitForFunction(() => {
      const img = document.querySelector("#sc-png-img");
      const dl = document.querySelector("#sc-download-btn");
      return img && img.naturalWidth > 0 && dl && !dl.disabled
        && window.duomuShareCard?._test?.state?.mediaCache?.has("e802:mermaid:0:san=1");
    }, { timeout: 15000 });

    const svgByTone = {};
    for (const tone of ["light", "dark"]) {
      await choose(dialog, "tone", tone);
      await waitReady();
      const info = await page.evaluate(() => {
        const T = window.duomuShareCard._test;
        const mermaidCap = T.state.mediaCache.get("e802:mermaid:0:san=1");
        const svgCap = T.state.mediaCache.get("e802:svg:0:san=1");
        const pal = T.resolvePalette(T.getActiveAppearance(), T.state);
        const model = T.buildRenderModel(T.state.bundle, T.state);
        const layout = T.layoutCardCanvas(document.createElement("canvas").getContext("2d"), model, pal, T.state.mediaCache);
        const detailsOp = layout.ops.find((op) => op.kind === "details");
        const mediaOp = layout.ops.find((op) => op.kind === "media" && op.mediaKind === "mermaid");
        return {
          mermaidSrc: mermaidCap ? decodeURIComponent(mermaidCap.src.split(",")[1]) : "",
          hasSvgCap: Boolean(svgCap?.img),
          hasMermaidImage: Boolean(mediaOp?.captured?.img && mediaOp.drawW > 0 && mediaOp.drawH > 0),
          detailsTableRows: detailsOp?.childOps?.find((op) => op.kind === "table")?.rows?.length || 0,
        };
      });
      assert.equal(info.hasMermaidImage, true, `${tone}: Mermaid must render as real bitmap, not placeholder`);
      assert.equal(info.hasSvgCap, true, `${tone}: SVG block must also capture cleanly`);
      assert.equal(info.detailsTableRows, 5, `${tone}: all 5 table rows inside <details> must render`);
      svgByTone[tone] = info.mermaidSrc;
    }
    assert.notEqual(svgByTone.light, svgByTone.dark, "light and dark share cards must render distinct themed Mermaid SVGs");

    // Verify trim mode DOM preview also renders the full <details> table without raw pipes.
    await dialog.locator('[data-sc-mode="trim"]').click();
    const domCheck = await dialog.locator("#sc-live-card").evaluate((card) => ({
      tableRows: card.querySelectorAll(".sc-details .sc-table tbody tr").length,
      text: card.querySelector(".sc-details")?.textContent || "",
      hasMermaidImg: Boolean(card.querySelector(".sc-media-preview.sc-mermaid-preview")),
    }));
    assert.equal(domCheck.tableRows, 5);
    assert.doesNotMatch(domCheck.text, /\|\s*---\s*\|/);
    assert.match(domCheck.text, /文档智能总结/);
    assert.equal(domCheck.hasMermaidImg, true);

    await dialog.locator("#sc-modal-close").click();
    await dialog.waitFor({ state: "hidden" });
    assert.equal(await page.locator('iframe[aria-hidden="true"]').count(), 0, "offscreen Mermaid renderer must be disposed on close");
    assert.deepEqual(errors, []);
  } finally {
    await page.context().close();
  }
});

test("share card handles modal-close Mermaid cancellation, narrow 18-col tables, inline </details>, table-only callouts, and oversized table guard in Chromium", { skip: !playwrightPath }, async () => {
  const cols = Array.from({ length: 18 }, (_, i) => `C${i + 1}`);
  const wideRow = cols.map((_, i) => `V${i + 1}`);
  const hugeRows = Array.from({ length: 1500 }, (_, i) => `| R${i + 1} | Row value ${i + 1} |`);
  const edgeMessages = [
    {
      id: "e901", role: "collie", topic: "边界组合", at: "2026-12-22T15:00:00Z", thread: "chat:main",
      text: [
        "```mermaid",
        "flowchart LR",
        "  A[Start] --> B[End]",
        "```",
        "",
        "<details>",
        "<summary>边界集合</summary>",
        "",
        "说明包含行内 `</details>` 标签，不应提前结束。",
        "",
        "> [!NOTE] 纯表提示",
        "> | A | B |",
        "> | --- | --- |",
        "> | x | y |",
        "",
        `| ${cols.join(" | ")} |`,
        `| ${cols.map(() => "---").join(" | ")} |`,
        `| ${wideRow.join(" | ")} |`,
        "",
        "</details>",
      ].join("\n"),
    },
    {
      id: "e902", role: "collie", topic: "超长表", at: "2026-12-22T15:01:00Z", thread: "chat:main",
      text: [
        "前导说明",
        "",
        "<details>",
        "<summary>1500行超长表</summary>",
        "",
        "| 编号 | 说明 |",
        "| --- | --- |",
        ...hugeRows,
        "</details>",
      ].join("\n"),
    },
  ];
  const page = await browser.newPage({
    viewport: { width: 1440, height: 900 }, deviceScaleFactor: 2, locale: "zh-CN", timezoneId: "UTC",
  });
  try {
    const errors = [];
    page.on("pageerror", (error) => errors.push(error.message));
    await page.addInitScript(() => {
      if (window !== window.top) return;
      localStorage.setItem("duomu.lang", JSON.stringify("zh"));
      localStorage.setItem("duomu.theme", JSON.stringify("light"));
    });
    await page.route("**/demo.js", async (route) => {
      const response = await route.fetch();
      const marker = "  // ?auto-pick adds";
      const source = await response.text();
      await route.fulfill({ response, body: source.replace(marker, `  entries.push(...${JSON.stringify(edgeMessages)});\n${marker}`) });
    });

    // Delay mermaid.min.js by 1.2s to verify closing the modal while loading never creates an orphan offscreen iframe.
    let delayMermaidMs = 1200;
    await page.route("**/vendor/mermaid/mermaid.min.js", async (route) => {
      if (delayMermaidMs > 0) await new Promise((r) => setTimeout(r, delayMermaidMs));
      await route.continue();
    });

    await page.goto(address);
    const msg1 = page.locator('.msg[data-id="e901"]');
    await msg1.waitFor();
    await msg1.evaluate((el) => {
      for (const frame of el.querySelectorAll("iframe.rich-diagram")) frame.remove();
    });

    // P1 #1: open, switch to dark while mermaid.min.js is delayed, immediately close -> iframe count stays 0 even after delay elapses.
    await msg1.locator(".share-card-btn").evaluate((el) => el.click());
    const dialog = page.locator("#share-card-modal[open]");
    await dialog.waitFor();
    await choose(dialog, "tone", "dark");
    await dialog.locator("#sc-modal-close").click();
    await dialog.waitFor({ state: "hidden" });
    assert.equal(await page.locator('iframe[aria-hidden="true"]').count(), 0);
    await page.waitForTimeout(1600);
    assert.equal(await page.locator('iframe[aria-hidden="true"]').count(), 0, "closing modal must cancel pending offscreen Mermaid iframe creation");

    // Reopen with zero delay and verify P1 #2, #4, #5 at 380px width.
    delayMermaidMs = 0;
    await msg1.locator(".share-card-btn").evaluate((el) => el.click());
    await dialog.waitFor();
    await dialog.locator("#sc-width-slider").evaluate((el) => {
      el.value = "380";
      el.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await page.waitForFunction(() => {
      const img = document.querySelector("#sc-png-img");
      const dl = document.querySelector("#sc-download-btn");
      return img && img.naturalWidth > 0 && dl && !dl.disabled
        && window.duomuShareCard?._test?.state?.cardWidth === 380
        && window.duomuShareCard?._test?.state?.mediaCache?.has("e901:mermaid:0:san=1");
    }, { timeout: 15000 });

    const edgeCheck = await page.evaluate(() => {
      const T = window.duomuShareCard._test;
      const pal = T.resolvePalette(T.getActiveAppearance(), T.state);
      const model = T.buildRenderModel(T.state.bundle, T.state);
      const targetMsg = model.messages.find((m) => m.id === "e901");
      const blocks = targetMsg?.blocks || [];
      const detailsBlk = blocks.find((b) => b.type === "details");
      const calloutBlk = detailsBlk?.blocks?.find((b) => b.type === "callout");
      const layout = T.layoutCardCanvas(document.createElement("canvas").getContext("2d"), model, pal, T.state.mediaCache);
      const detailsOp = layout.ops.find((op) => op.kind === "details");
      const tableOps = (detailsOp?.childOps || []).filter((op) => op.kind === "table");
      let maxOverflow = 0;
      let totalCols = 0;
      for (const op of tableOps) {
        totalCols += op.colCount;
        const innerW = op.colW - op.cellPadX * 2;
        for (const cell of [...op.headCells, ...op.rows.flatMap((r) => r.cells)]) {
          for (const line of cell) {
            const lw = line.reduce((w, s) => w + s.w, 0);
            if (lw - innerW > maxOverflow) maxOverflow = lw - innerW;
          }
        }
      }
      return {
        hasDetails: Boolean(detailsBlk),
        topLevelTables: blocks.filter((b) => b.type === "table").length,
        calloutHasTable: Boolean(calloutBlk?.blocks?.some((b) => b.type === "table")),
        bandCount: tableOps.length,
        totalCols,
        maxOverflow,
      };
    });
    assert.equal(edgeCheck.hasDetails, true, "target message e901 must contain parsed details block");
    assert.equal(edgeCheck.topLevelTables, 0, "inline </details> must not leak inner table to top level");
    assert.equal(edgeCheck.calloutHasTable, true, "table-only callout inside details must parse structured table");
    assert.ok(edgeCheck.bandCount >= 2, "18-col table at 380px must split into readable bands");
    assert.equal(edgeCheck.totalCols, 18);
    assert.ok(edgeCheck.maxOverflow <= 0.5, `wide table cells must not overflow column inner width (overflow=${edgeCheck.maxOverflow})`);

    await dialog.locator("#sc-modal-close").click();
    await dialog.waitFor({ state: "hidden" });

    // P1 #3: 1500-row details table at 380px triggers over-limit guard cleanly without PNG encoding crash.
    const msg2 = page.locator('.msg[data-id="e902"]');
    await msg2.waitFor();
    await msg2.locator(".share-card-btn").evaluate((el) => el.click());
    await dialog.waitFor();
    await dialog.locator("#sc-width-slider").evaluate((el) => {
      el.value = "380";
      el.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await page.waitForFunction(() => window.duomuShareCard?._test?.state?.cardWidth === 380 && !document.querySelector("#sc-png-notice")?.hidden, { timeout: 5000 });
    const limitState = await page.evaluate(async () => {
      const notice = document.querySelector("#sc-png-notice");
      const dl = document.querySelector("#sc-download-btn");
      const copy = document.querySelector("#sc-copy-btn");
      const img = document.querySelector("#sc-png-img");
      const dlOk = await window.duomuShareCard.downloadImage();
      return {
        noticeVisible: Boolean(notice && !notice.hidden && notice.textContent.trim()),
        dlDisabled: Boolean(dl?.disabled),
        copyDisabled: Boolean(copy?.disabled),
        imgHidden: Boolean(img?.hidden),
        dlOk,
      };
    });
    assert.equal(limitState.noticeVisible, true, "oversized share card must display a clear limit notice");
    assert.equal(limitState.dlDisabled, true, "download button must be disabled when over canvas limit");
    assert.equal(limitState.copyDisabled, true, "copy button must be disabled when over canvas limit");
    assert.equal(limitState.imgHidden, true, "preview image must stay hidden when over canvas limit");
    assert.equal(limitState.dlOk, false, "programmatic downloadImage must fail cleanly without empty blob error");

    // Trimming the huge <details> block restores normal PNG rendering and re-enables export.
    await dialog.locator('[data-sc-mode="trim"]').click();
    await dialog.locator("#sc-live-card .sc-details[data-rid]").click();
    await dialog.locator('[data-sc-mode="preview"]').click();
    await page.waitForFunction(() => {
      const img = document.querySelector("#sc-png-img");
      const dl = document.querySelector("#sc-download-btn");
      return img && !img.hidden && img.naturalWidth > 0 && dl && !dl.disabled;
    }, { timeout: 10000 });

    await dialog.locator("#sc-modal-close").click();
    await dialog.waitFor({ state: "hidden" });
    assert.deepEqual(errors, []);
  } finally {
    await page.context().close();
  }
});

test("share card respects 10s Mermaid script timeout cap without waiting for stalled network responses", { skip: !playwrightPath }, async () => {
  const slowMsg = [
    {
      id: "e910", role: "collie", topic: "超时上限", at: "2026-12-22T15:05:00Z", thread: "chat:main",
      text: "```mermaid\nflowchart LR\n  A[Start] --> B[End]\n```",
    },
  ];
  const page = await browser.newPage({
    viewport: { width: 1280, height: 800 }, deviceScaleFactor: 2, locale: "zh-CN", timezoneId: "UTC",
  });
  try {
    const errors = [];
    page.on("pageerror", (error) => errors.push(error.message));
    await page.addInitScript(() => {
      if (window !== window.top) return;
      localStorage.setItem("duomu.lang", JSON.stringify("zh"));
      localStorage.setItem("duomu.theme", JSON.stringify("light"));
    });
    await page.route("**/demo.js", async (route) => {
      const response = await route.fetch();
      const marker = "  // ?auto-pick adds";
      const source = await response.text();
      await route.fulfill({ response, body: source.replace(marker, `  entries.push(...${JSON.stringify(slowMsg)});\n${marker}`) });
    });
    let releaseMermaid;
    const mermaidGate = new Promise((r) => { releaseMermaid = r; });
    await page.route("**/vendor/mermaid/mermaid.min.js", async (route) => {
      await mermaidGate;
      await route.continue();
    });

    await page.goto(address);
    const msg = page.locator('.msg[data-id="e910"]');
    await msg.waitFor();
    await msg.evaluate((el) => {
      for (const frame of el.querySelectorAll("iframe.rich-diagram")) frame.remove();
    });

    const t0 = Date.now();
    await msg.locator(".share-card-btn").evaluate((el) => el.click());
    const dialog = page.locator("#share-card-modal[open]");
    await dialog.waitFor();
    assert.equal(await dialog.locator("#sc-download-btn").isDisabled(), true, "download button should be disabled while Mermaid capture is pending");

    // Must recover right around the 10s cap even while mermaid.min.js is still completely stalled.
    await page.waitForFunction(() => {
      const dl = document.querySelector("#sc-download-btn");
      return dl && !dl.disabled;
    }, { timeout: 11500 });
    const elapsed = Date.now() - t0;
    assert.ok(elapsed >= 9500 && elapsed < 11500, `expected recovery near 10s timeout cap, got ${elapsed}ms`);

    // Release the stalled script response now and confirm no orphan offscreen iframe is created.
    releaseMermaid();
    await page.waitForTimeout(300);
    assert.equal(await page.locator('iframe[aria-hidden="true"]').count(), 0, "timed-out Mermaid capture must not spawn an offscreen iframe later");

    await dialog.locator("#sc-modal-close").click();
    await dialog.waitFor({ state: "hidden" });
    assert.deepEqual(errors, []);
  } finally {
    await page.context().close();
  }
});

test("R2 P1 #1-3: invalid Mermaid cleans up offscreen iframe, 380px 18-col edit preview avoids cross-column clip, and escaped/multiline details keep tables intact", { skip: !playwrightPath }, async () => {
  const cols = Array.from({ length: 18 }, (_, i) => `WWWW ${i + 1}`);
  const row = cols.map((_, i) => `Val${i + 1}`);
  const r2Messages = [
    {
      id: "e920", role: "collie", topic: "无效图表清理", at: "2026-12-23T00:15:00Z", thread: "chat:main",
      text: "```mermaid\nflowchart LR\n  A --> --> broken[\n```",
    },
    {
      id: "e921", role: "collie", topic: "窄卡宽表与折叠边界", at: "2026-12-23T00:16:00Z", thread: "chat:main",
      text: [
        "<details>",
        "<summary>18列与转义边界</summary>",
        "",
        "反斜杠转义 \\</details>",
        "",
        "跨行 `片段开始",
        "</details>",
        "片段结束` 正文。",
        "",
        "<details>",
        "<summary>内层</summary>",
        "内层项",
        "</details> 紧随说明",
        "",
        `| ${cols.join(" | ")} |`,
        `| ${cols.map(() => "---").join(" | ")} |`,
        `| ${row.join(" | ")} |`,
        "",
        "</details>",
      ].join("\n"),
    },
  ];
  const page = await browser.newPage({
    viewport: { width: 1440, height: 900 }, deviceScaleFactor: 2, locale: "zh-CN", timezoneId: "UTC",
  });
  try {
    const errors = [];
    page.on("pageerror", (error) => errors.push(error.message));
    await page.addInitScript(() => {
      if (window !== window.top) return;
      localStorage.setItem("duomu.lang", JSON.stringify("zh"));
      localStorage.setItem("duomu.theme", JSON.stringify("light"));
    });
    await page.route("**/demo.js", async (route) => {
      const response = await route.fetch();
      const marker = "  // ?auto-pick adds";
      const source = await response.text();
      await route.fulfill({ response, body: source.replace(marker, `  entries.push(...${JSON.stringify(r2Messages)});\n${marker}`) });
    });
    await page.goto(address);

    // P1 #1: invalid Mermaid syntax must dispose its offscreen iframe immediately on failed render (not lingering open).
    const badMsg = page.locator('.msg[data-id="e920"]');
    await badMsg.waitFor();
    await badMsg.evaluate((el) => {
      for (const frame of el.querySelectorAll("iframe.rich-diagram")) frame.remove();
    });
    await badMsg.locator(".share-card-btn").evaluate((el) => el.click());
    const dialog = page.locator("#share-card-modal[open]");
    await dialog.waitFor();
    await page.waitForFunction(() => {
      const dl = document.querySelector("#sc-download-btn");
      return dl && !dl.disabled;
    }, { timeout: 15000 });
    assert.equal(await page.locator('iframe[aria-hidden="true"]').count(), 0, "invalid Mermaid must immediately dispose its offscreen iframe after failure");
    await dialog.locator("#sc-modal-close").click();
    await dialog.waitFor({ state: "hidden" });

    // P1 #2 & #3: 380px trim/edit preview splits 18-col table without cross-column overflow or right-edge clip, and escaped/multiline details keep table inside outer details.
    const edgeMsg = page.locator('.msg[data-id="e921"]');
    await edgeMsg.waitFor();
    await edgeMsg.locator(".share-card-btn").evaluate((el) => el.click());
    await dialog.waitFor();
    await dialog.locator('[data-sc-ctx="reply-only"]').click();
    await dialog.locator("#sc-width-slider").evaluate((el) => {
      el.value = "380";
      el.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await dialog.locator('[data-sc-mode="trim"]').click();
    await page.waitForFunction(() => (
      window.duomuShareCard?._test?.state?.cardWidth === 380
      && !document.querySelector("#sc-live-card")?.hidden
    ), { timeout: 5000 });

    const domAudit = await dialog.locator("#sc-live-card").evaluate((card) => {
      const T = window.duomuShareCard._test;
      const model = T.buildRenderModel(T.state.bundle, T.state);
      const targetMsg = model.messages.find((m) => m.id === "e921");
      const topTables = (targetMsg?.blocks || []).filter((b) => b.type === "table").length;
      const outerDetails = (targetMsg?.blocks || []).find((b) => b.type === "details");
      const innerDetails = (outerDetails?.blocks || []).find((b) => b.type === "details");
      const tables = Array.from(card.querySelectorAll(".sc-details .sc-table"));
      const ths = Array.from(card.querySelectorAll(".sc-details .sc-table th"));
      const cardRect = card.getBoundingClientRect();
      let overflowingHeaders = 0;
      let clippedHeaders = 0;
      for (const th of ths) {
        if (th.scrollWidth > th.clientWidth + 1) overflowingHeaders++;
        if (th.getBoundingClientRect().right > cardRect.right + 1) clippedHeaders++;
      }
      return {
        topTables,
        outerHasTable: Boolean(outerDetails?.blocks?.some((b) => b.type === "table")),
        innerHasTable: Boolean(innerDetails?.blocks?.some((b) => b.type === "table")),
        bandCount: tables.length,
        headerCount: ths.length,
        overflowingHeaders,
        clippedHeaders,
      };
    });
    assert.equal(domAudit.topTables, 0, "escaped \\</details> and multiline code span must not leak table to top level");
    assert.equal(domAudit.outerHasTable, true, "18-col table must remain inside outer details");
    assert.equal(domAudit.innerHasTable, false, "outer table must not be swallowed into inner details");
    assert.ok(domAudit.bandCount >= 2, `380px trim DOM must split 18-col table into multiple bands (got ${domAudit.bandCount})`);
    assert.equal(domAudit.headerCount, 18);
    assert.equal(domAudit.overflowingHeaders, 0, "no table header may overflow its column cell in 380px edit preview");
    assert.equal(domAudit.clippedHeaders, 0, "no table header may be clipped beyond the 380px card edge");

    // Also check narrow 390px mobile viewport in edit preview
    await page.setViewportSize({ width: 390, height: 844 });
    await page.waitForTimeout(150);
    const mobileAudit = await dialog.locator("#sc-live-card").evaluate((card) => {
      const ths = Array.from(card.querySelectorAll(".sc-details .sc-table th"));
      return {
        overflowingHeaders: ths.filter((th) => th.scrollWidth > th.clientWidth + 1).length,
        modalOverflow: document.querySelector("#share-card-modal").scrollWidth > document.querySelector("#share-card-modal").clientWidth + 1,
      };
    });
    assert.equal(mobileAudit.overflowingHeaders, 0, "mobile 390px edit preview must have zero overflowing table headers");
    assert.equal(mobileAudit.modalOverflow, false, "mobile 390px dialog must have zero horizontal overflow");

    await dialog.locator("#sc-modal-close").click();
    await dialog.waitFor({ state: "hidden" });
    assert.deepEqual(errors, []);
  } finally {
    await page.context().close();
  }
});

test("R3 P1: trimming first details with unpaired backtick keeps adjacent details table and following heading intact in Chromium", { skip: !playwrightPath }, async () => {
  const r3Messages = [
    {
      id: "e930", role: "collie", topic: "相邻折叠独立删减", at: "2026-12-23T00:55:00Z", thread: "chat:main",
      text: [
        "<details>",
        "<summary>第一块</summary>",
        "第一块含未配对反引号 `",
        "</details>",
        "<details>",
        "<summary>第二块</summary>",
        "第二块含未配对反引号 `",
        "",
        "| 项 | 值 |",
        "| --- | --- |",
        "| 指标A | 42 |",
        "",
        "</details>",
        "### 紧接标题 `inline`",
        "外部尾段正文。",
      ].join("\n"),
    },
  ];
  const page = await browser.newPage({
    viewport: { width: 1280, height: 900 }, deviceScaleFactor: 2, locale: "zh-CN", timezoneId: "UTC",
  });
  try {
    const errors = [];
    page.on("pageerror", (error) => errors.push(error.message));
    await page.addInitScript(() => {
      if (window !== window.top) return;
      localStorage.setItem("duomu.lang", JSON.stringify("zh"));
      localStorage.setItem("duomu.theme", JSON.stringify("light"));
    });
    await page.route("**/demo.js", async (route) => {
      const response = await route.fetch();
      const marker = "  // ?auto-pick adds";
      const source = await response.text();
      await route.fulfill({ response, body: source.replace(marker, `  entries.push(...${JSON.stringify(r3Messages)});\n${marker}`) });
    });
    await page.goto(address);
    const msg = page.locator('.msg[data-id="e930"]');
    await msg.waitFor();
    await msg.locator(".share-card-btn").evaluate((el) => el.click());
    const dialog = page.locator("#share-card-modal[open]");
    await dialog.waitFor();
    await dialog.locator('[data-sc-ctx="reply-only"]').click();
    await dialog.locator('[data-sc-mode="trim"]').click();
    await page.waitForFunction(() => !document.querySelector("#sc-live-card")?.hidden, { timeout: 5000 });

    const beforeTrim = await dialog.locator("#sc-live-card").evaluate((card) => ({
      topDetailsCount: card.querySelectorAll(".sc-blocks > .sc-details").length,
      headingCount: card.querySelectorAll(".sc-blocks > .sc-h").length,
      firstHasTable: Boolean(card.querySelector(".sc-blocks > .sc-details")?.querySelector(".sc-table")),
    }));
    assert.equal(beforeTrim.topDetailsCount, 2, "must render two independent top-level details blocks");
    assert.equal(beforeTrim.headingCount, 1, "following heading must stay outside details");
    assert.equal(beforeTrim.firstHasTable, false, "first details must not swallow second details' table");

    // Click to trim the first details block; second details + table + following heading must survive.
    await dialog.locator("#sc-live-card .sc-blocks > .sc-details").first().click();
    const afterTrim = await dialog.locator("#sc-live-card").evaluate((card) => ({
      remainingDetails: card.querySelectorAll(".sc-blocks > .sc-details").length,
      remainingText: card.querySelector(".sc-blocks > .sc-details")?.textContent || "",
      remainingTableRows: card.querySelectorAll(".sc-blocks > .sc-details .sc-table tbody tr").length,
      headingText: card.querySelector(".sc-blocks > .sc-h")?.textContent || "",
    }));
    assert.equal(afterTrim.remainingDetails, 1, "trimming first details must preserve second details");
    assert.match(afterTrim.remainingText, /第二块/);
    assert.equal(afterTrim.remainingTableRows, 1, "second details table must survive trimming first details");
    assert.match(afterTrim.headingText, /紧接标题/);

    await dialog.locator("#sc-modal-close").click();
    await dialog.waitFor({ state: "hidden" });
    assert.deepEqual(errors, []);
  } finally {
    await page.context().close();
  }
});
