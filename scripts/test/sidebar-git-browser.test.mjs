import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { join } from "node:path";
import { test } from "node:test";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const screenshots = process.env.COLLIE_TEST_SCREENSHOTS;
const origin = "https://sidebar-git.example";
const assets = new URL("../../docs/demo/", import.meta.url);
const contentTypes = {
  html: "text/html; charset=utf-8", js: "text/javascript", css: "text/css",
  svg: "image/svg+xml", png: "image/png", woff2: "font/woff2",
};

test("sidebar Git rows, PR links, and contrast at desktop and phone widths", { skip: !playwright }, async (t) => {
  const require = createRequire(import.meta.url);
  const { chromium } = require(playwright);
  const browser = await chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM });
  t.after(() => browser.close());
  for (const { width, height, touch } of [
    { width: 1440, height: 900, touch: false },
    { width: 390, height: 844, touch: true },
  ]) {
    await t.test(String(width), async (subtest) => {
      const context = await browser.newContext({
        viewport: { width, height }, locale: "zh-CN", hasTouch: touch, isMobile: touch, serviceWorkers: "block",
      });
      subtest.after(() => context.close());
      await context.route("**/*", async (route) => {
        const url = new URL(route.request().url());
        if (url.hostname === "github.com") return route.fulfill({ body: "PR link fixture" });
        if (url.origin !== origin) return route.abort();
        const path = url.pathname.slice(1) || "index.html";
        const contentType = contentTypes[path.split(".").pop()];
        if (!contentType || !/^[-\w./]+$/.test(path) || path.includes("..")) return route.fulfill({ status: 404 });
        try {
          return await route.fulfill({ contentType, body: await readFile(new URL(path, assets)) });
        } catch (error) {
          if (error.code !== "ENOENT") throw error;
          return route.fulfill({ status: 404 });
        }
      });
      const page = await context.newPage();
      const errors = [];
      page.on("pageerror", (error) => errors.push(error.message));
      await page.goto(origin + "/#/");
      const search = page.locator("#side-search-input");
      const row = (id) => page.locator(`.srow-with-git:has(> .item[data-row="${id}"])`);
      await row("w2:p1@macbook").waitFor();
      await page.evaluate(() => document.fonts.ready);
      assert.equal(await page.locator("#side-groups .git-main").count() >= 2, true);
      assert.deepEqual(await row("w9:p1").locator(".session-git-tag > span").allTextContents(), ["main", "main"]);
      assert.match(await row("w4:p1").locator(".item").getAttribute("title"), /detached HEAD · b70cd21/);
      assert.equal(await page.locator("#side-groups .item[data-row='w7:p1'] + .session-git").count(), 0);

      const derivedRow = row("w5:p1");
      const derived = page.locator(".derived-group").filter({ has: derivedRow });
      await derived.locator(":scope > summary").click();
      await derivedRow.waitFor({ state: "visible" });
      const branch = derivedRow.locator(".git-branch > span");
      assert.equal(await branch.textContent(), "fix/orders-pagination-test-flaky-on-concurrent-writes");
      assert.deepEqual(await branch.evaluate((node) => [
        getComputedStyle(node).textOverflow, node.scrollWidth > node.clientWidth,
      ]), ["ellipsis", true]);
      // A worktree named unlike its branch leads the subtitle; one named like
      // it keeps the icon pair on the badge line. No row names a directory.
      assert.equal(await derivedRow.locator(".sub .sub-wt").textContent(), "pagination");
      assert.equal(await derivedRow.locator(".session-git .git-wt").count(), 0);
      const moved = row("w20:p1");
      assert.equal(await derived.locator('.item[data-row="w20:p1"]').count(), 1, "a session that moved into a worktree folds under its repository");
      assert.equal(await moved.locator(".sub .sub-wt").count(), 0);
      assert.equal(await moved.locator(".session-git .git-wt-icon").count(), 1);
      assert.equal(await moved.locator(".git-branch > span").textContent(), "feat/search-cache");
      for (const id of ["w5:p1", "w8:p1", "w20:p1"]) {
        assert.doesNotMatch(await row(id).locator(".sub").textContent(), /shop-api|orders-index|worktrees/);
      }
      await search.fill("fix/orders-pagination-test");
      assert.equal(await branch.locator("mark").textContent(), "fix/orders-pagination-test");
      await search.clear();

      const pr = row("w2:p1@macbook").getByRole("link", { name: /#421 · open/ });
      const startURL = page.url();
      const [opened] = await Promise.all([context.waitForEvent("page"), touch ? pr.tap() : pr.click()]);
      await opened.waitForURL("https://github.com/example/shop-web/pull/421");
      await opened.close();
      assert.equal(page.url(), startURL);

      const disclosure = derivedRow.locator(".session-prs > summary");
      if (touch) await disclosure.tap();
      else await disclosure.click();
      assert.equal(await row("w5:p1").getByRole("link", { name: /#418 · merged/ }).isVisible(), true);
      assert.equal(await row("w5:p1").getByRole("link", { name: /#425 · open/ }).isVisible(), true);
      await disclosure.press("Enter");
      assert.equal(await row("w5:p1").getByRole("link", { name: /#418 · merged/ }).isVisible(), false);
      await disclosure.blur();

      const scroll = page.locator(".side-scroll");
      await scroll.evaluate((node) => { node.scrollTop = 0; });
      if (!touch) {
        const sticky = page.locator(".side-tools");
        const link = await pr.boundingBox();
        const tools = await sticky.boundingBox();
        const y = tools.y + tools.height - 8;
        await scroll.evaluate((node, shift) => { node.scrollTop += shift; }, link.y + link.height / 2 - y);
        assert.equal(await page.evaluate(({x, y}) => !!document.elementFromPoint(x, y)?.closest(".side-tools"), {
          x: link.x + link.width / 2, y,
        }), true, "sticky search remains above PR links");
        await scroll.evaluate((node) => { node.scrollTop = 0; });
      }
      await page.mouse.move(width - 1, 0);
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), width);
      subtest.diagnostic(JSON.stringify(await page.evaluate(() => {
        const size = (selector) => {
          const node = document.querySelector(selector);
          return node?.getBoundingClientRect().height;
        };
        return {
          search: size("#side-search-input"),
          view: size("#side-view > button"),
          prDisclosure: size(".session-prs > summary"),
          prTarget: getComputedStyle(document.querySelector(".session-prs > summary"), "::after").height,
          inputToken: getComputedStyle(document.documentElement).getPropertyValue("--input-h").trim(),
        };
      })));

      const appearances = await derivedRow.evaluate((row) => {
        const root = document.documentElement;
        const canvas = document.createElement("canvas").getContext("2d", { willReadFrequently: true });
        const sample = document.createElement("span");
        document.body.append(sample);
        const tokens = ["git-wt", "git-wt-main", "git-branch", "git-branch-main", "git-pr-open", "git-pr-merged", "git-pr-closed", "git-pr-draft"];
        const luminance = ([r, g, b]) => [r, g, b].map((x) => x / 255).map((x) =>
          x <= .04045 ? x / 12.92 : ((x + .055) / 1.055) ** 2.4)
          .reduce((sum, x, i) => sum + x * [.2126, .7152, .0722][i], 0);
        const read = (name, under) => {
          canvas.clearRect(0, 0, 1, 1);
          if (under) {
            canvas.fillStyle = `rgb(${under.join(",")})`;
            canvas.fillRect(0, 0, 1, 1);
          }
          sample.style.color = `var(--${name})`;
          canvas.fillStyle = getComputedStyle(sample).color;
          canvas.fillRect(0, 0, 1, 1);
          return [...canvas.getImageData(0, 0, 1, 1).data].slice(0, 3);
        };
        const oldSkin = root.getAttribute("data-skin"), oldTheme = root.dataset.theme;
        const rect = (selector) => row.querySelector(selector).getBoundingClientRect();
        const resultsByAppearance = {};
        for (const skin of ["default", "codex", "linear", "kami"]) {
          for (const theme of ["light", "dark"]) {
            root.dataset.skin = skin;
            root.dataset.theme = theme;
            const results = [];
            for (const token of tokens) {
              const ink = luminance(read(token));
              for (const bg of ["bg", "bg-2", "bg-3", "sel-bg", "attn-soft"]) {
                const fill = luminance(read(bg, read("bg-2")));
                results.push((Math.max(ink, fill) + .05) / (Math.min(ink, fill) + .05));
              }
            }
            // This worktree is named unlike its branch: its tag leads the subtitle.
            const wt = rect(".sub .sub-wt");
            const branch = rect(".git-branch");
            const wtText = rect(".sub-wt > span");
            const sub = rect(".sub");
            const summary = rect(".session-prs > summary");
            const line = rect(".session-git");
            resultsByAppearance[`${skin}/${theme}`] = {
              contrast: Math.min(...results),
              wtTextWidth: wtText.width,
              wtInSub: wt.top >= sub.top - 1 && wt.bottom <= sub.bottom + 1 && wt.bottom <= branch.top,
              summaryHeight: summary.height,
              overlapsSub: summary.top < rect(".sub").bottom,
              insideLine: summary.top >= line.top && summary.bottom <= line.bottom,
              touchHeight: getComputedStyle(row.querySelector(".session-prs > summary"), "::after").height,
            };
          }
        }
        if (oldSkin === null) root.removeAttribute("data-skin");
        else root.dataset.skin = oldSkin;
        root.dataset.theme = oldTheme;
        sample.remove();
        return resultsByAppearance;
      });
      for (const [appearance, metrics] of Object.entries(appearances)) {
        assert.ok(metrics.contrast >= 4.5, `${appearance} contrast was ${metrics.contrast.toFixed(2)}:1`);
        assert.ok(metrics.wtTextWidth > 0 && metrics.wtInSub, `${appearance} worktree tag collapsed or left the subtitle: ${JSON.stringify(metrics)}`);
        assert.equal(metrics.summaryHeight, 16, `${appearance} PR disclosure height`);
        assert.ok(metrics.insideLine && !metrics.overlapsSub, `${appearance} PR disclosure stays within its metadata line`);
        assert.equal(metrics.touchHeight, touch ? "44px" : "auto", `${appearance} PR disclosure touch target`);
      }
      subtest.diagnostic(JSON.stringify(appearances));
      assert.deepEqual(errors, []);
      if (screenshots) {
        await derivedRow.scrollIntoViewIfNeeded();
        await page.screenshot({
          path: join(screenshots, `implementation-${width}.png`), animations: "disabled", scale: "css",
          style: ".demo-badge { visibility: hidden; }",
        });
      }
    });
  }
});
