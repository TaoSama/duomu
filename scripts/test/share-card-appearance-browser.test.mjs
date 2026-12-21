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
