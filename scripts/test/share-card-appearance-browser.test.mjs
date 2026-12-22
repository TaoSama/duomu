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
