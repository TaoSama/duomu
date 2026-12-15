import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { test } from "node:test";

const endpoint = process.env.COLLIE_TEST_CDP;
const origin = "https://collie-chat-test.example";
const assetTypes = {
  html: "text/html; charset=utf-8", js: "text/javascript", css: "text/css",
  svg: "image/svg+xml", png: "image/png", webp: "image/webp",
};
const token = "UnbrokenPathComponent".repeat(12);
const longPath = `/home/alex/Workspaces/${token}/test.go`;
const attachments = Array.from({ length: 4 }, (_, i) => `/home/alex/.collie/uploads/20261129/check-${i}.png`);
const at = new Date().toISOString();
const entry = (id, role, text, details = {}) => ({ id, role, thread: "chat:main", at, text, ...details });
const entries = [
  entry("e501", "event", `回报：${longPath}`, { tone: "done", ref: "fix-flaky-test" }),
  entry("e502", "event", "派出：检查移动端主聊天的消息和附件。".repeat(8), {
    tone: "spawn", ref: "fix-flaky-test", receipt: { state: "in_session" },
  }),
  entry("e503", "event", `派出：${longPath}`, {
    tone: "spawn", ref: "closed-worker", receipt: { state: "in_session" },
  }),
  entry("e504", "collie", `报告在 \`${longPath}\`。\n\n\`\`\`text\n${token}\n\`\`\``),
  entry("e505", "user", `看看这四张图\n\n附件：\n${attachments.join("\n")}`, {
    re: { entry: "e504", who: "Duomu", text: longPath }, receipt: { state: "delivered" },
  }),
];

test("delivery events wrap inside the main conversation on mobile", { skip: !endpoint }, async (t) => {
  const require = createRequire(import.meta.url);
  const { chromium } = require(process.env.COLLIE_TEST_PLAYWRIGHT || "playwright");
  const browser = await chromium.connectOverCDP(endpoint, { noDefaults: true });
  t.after(() => browser.close());

  const index = await readFile(new URL("../../web/index.html", import.meta.url), "utf8");
  const demo = await readFile(new URL("../demo/demo.js", import.meta.url), "utf8");
  const fixture = demo.replace("  const pinnedIds", `  entries.splice(0, entries.length, ...${JSON.stringify(entries)});\n  const pinnedIds`);
  assert.notEqual(fixture, demo);

  for (const viewport of [{ width: 390, height: 844 }, { width: 700, height: 758 }, { width: 820, height: 888 }]) {
    await t.test(`${viewport.width} × ${viewport.height}`, async (subtest) => {
      const context = await browser.newContext({ viewport, isMobile: true, hasTouch: true, serviceWorkers: "block" });
      subtest.after(() => context.close());
      await context.route("**/*", async (route) => {
        const url = new URL(route.request().url());
        if (url.origin !== origin) return route.abort();
        const path = url.pathname.slice(1);
        if (!path) {
          return route.fulfill({ contentType: assetTypes.html, body: index.replace(
            '<script src="/vendor/xterm.js">', '<script src="/demo.js"></script><script src="/vendor/xterm.js">',
          ) });
        }
        if (path === "demo.js") return route.fulfill({ contentType: assetTypes.js, body: fixture });
        if (path === "img/hero-dark.webp") {
          const body = await readFile(new URL("../../docs/" + path, import.meta.url));
          return route.fulfill({ contentType: assetTypes.webp, body });
        }
        const contentType = assetTypes[path.split(".").pop()];
        if (!contentType || !/^[-\w./]+$/.test(path) || path.includes("..")) return route.fulfill({ status: 404 });
        try {
          const body = await readFile(new URL("../../web/" + path, import.meta.url));
          return route.fulfill({ contentType, body });
        } catch (error) {
          if (error.code !== "ENOENT") throw error;
          return route.fulfill({ status: 404 });
        }
      });

      const page = await context.newPage();
      await page.goto(origin + "/#/collie");
      const thread = page.locator("#super-thread");
      const bubble = thread.locator('[data-id="e505"]');
      await bubble.waitFor();
      assert.equal(await bubble.locator(".thumb").count(), 4);
      assert.equal(await bubble.locator(".re").count(), 1);
      assert.equal(await thread.locator(".event-delivery > .event-link").count(), 1);
      assert.equal(await thread.locator(".event-delivery > span:first-child").count(), 1);
      const { widths, codeScrolls } = await thread.evaluate((el) => {
        const scroller = el.parentElement;
        const widths = [scroller, el, ...el.querySelectorAll(".event.has-receipt, .event-delivery")].map((node) => ({
          name: node.id || node.className, client: node.clientWidth, scroll: node.scrollWidth,
        }));
        // SSE can swap message nodes between resolution of a locator and evaluation.
        const code = el.querySelector('[data-id="e504"] pre');
        return { widths, codeScrolls: code && code.scrollWidth > code.clientWidth };
      });
      for (const { name, client, scroll } of widths) assert.equal(scroll, client, name);
      assert.ok(codeScrolls, "code scrolls within its own block");
    });
  }
});
