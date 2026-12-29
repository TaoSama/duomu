import { measureTouchHit } from "./touch-hit-helper.mjs";
import assert from "node:assert/strict";
import { mkdir, readFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { join } from "node:path";
import { after, before, test } from "node:test";
import { demoDir, installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const evidence = process.env.DUOMU_EXT_USAGE_EVIDENCE;
const repo = "git@git.example.com:team/extensions.git";
let browser;
let demo;

before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  browser = await createRequire(import.meta.url)(playwright).chromium.launch();
  demo = await readFile(join(demoDir, "demo.js"), "utf8");
  if (evidence) await mkdir(evidence, { recursive: true });
});
after(async () => { await browser?.close(); });

const builtin = {
  id: "usage", name: "订阅用量", state: "ok", icon_url: "ext-icons/usage.svg",
  status: {
    title: "订阅用量", compact: "Claude 60%",
    items: [{ label: "Claude", value: "60%", percent: 60, tone: "ok", icon: "claude" }],
    sections: [{ title: "订阅额度", rows: [
      { label: "Claude", icon: "claude", badges: [{ text: "Pro" }], meters: [{ label: "5H", value: "剩 60%", percent: 60, tone: "ok" }] },
    ] }],
  },
};
const extensionRows = [
  { label: "Example Usage", key: "ext:example", icon: "provider", value: "19:14", tone: "muted",
    badges: [{ text: "Team", tone: "" }, { text: "可用", tone: "ok" }],
    action: { name: "set_header_focus", args: { focus: "ext:example" }, label: "点击在顶栏固定显示 Example Usage" },
    meters: [
      { label: "Monthly budget", value: "剩 99% ($7.5 / $1,500)", percent: 99.5, tone: "ok", sub: "9d4h 后（12-31 16:00）" },
      { label: "Weekly", value: "剩 74%", percent: 74, tone: "ok", sub: "2d5h 后（12-25 00:00）" },
    ],
    fold: { label: "模型负载", key: "ext:example:models", folded_rows: [
      { label: "Example fast model", badges: [{ text: "低负载", tone: "ok" }] },
      { label: "Example reasoning model", badges: [{ text: "中负载", tone: "warn" }], value: "1.7x", sublabel: "16:15" },
      { label: "Example large model", badges: [{ text: "高负载", tone: "danger" }], value: "2.3x" },
      { label: "Example preview", badges: [{ text: "未知", tone: "muted" }] },
    ] } },
];
const composed = { ...builtin, live_only: true, status: { ...builtin.status, sections: [{
  ...builtin.status.sections[0], rows: [...builtin.status.sections[0].rows, ...extensionRows],
}] } };

async function setup(context, theme) {
  await context.addInitScript(value => { localStorage.setItem("duomu.theme", JSON.stringify(value)); }, theme);
  await installDemoRoute(context);
  await context.route("http://collie-test.local/demo.js", route => route.fulfill({
    contentType: "application/javascript",
    body: demo + `
;(() => {
  const market = { markets: [], fetch_machines: [{ id: "node-1", name: "Build node" }] };
  const fetchDemo = window.fetch.bind(window);
  window.extUsageAvailable = true;
  window.fetch = async (input, init) => {
    const { pathname } = new URL(input, location.href);
    if (pathname === "/api/ext/header-status") {
      return Response.json({ slots: [window.extUsageAvailable ? ${JSON.stringify(composed)} : ${JSON.stringify(builtin)}] });
    }
    if (pathname === "/api/ext-markets") {
      if (init?.method === "POST") {
        const body = JSON.parse(init.body);
        window.extMarketSubmitted = body;
        market.markets = [{ ...body, name: "Example extensions", index: [] }];
      }
      return Response.json(market);
    }
    return fetchDemo(input, init);
  };
})();
`,
  }));
}

for (const width of [1440, 960, 390]) {
  for (const theme of ["light", "dark"]) {
    test(`usage provider at ${width}px in ${theme} mode`, async () => {
      const mobile = width === 390;
      const context = await browser.newContext({
        viewport: { width, height: mobile ? 844 : 920 },
        deviceScaleFactor: 2, hasTouch: mobile, isMobile: mobile,
        colorScheme: theme, reducedMotion: "reduce", locale: "zh-CN", serviceWorkers: "block",
      });
      try {
        await setup(context, theme);
        const page = await context.newPage();
        const errors = [];
        page.on("pageerror", err => errors.push(err.message));
        await page.goto("http://collie-test.local/?clean#/collie", { waitUntil: "domcontentloaded" });
        await page.locator('[data-hs-toggle="usage"]:visible').click();
        const panel = page.locator(".hs-panel:visible");
        const fold = panel.locator(".hs-row.has-fold .hs-card-fold [data-hs-fold-row]");
        await fold.waitFor();
        assert.equal(await fold.getAttribute("aria-expanded"), "false");
        const foldHit = await fold.evaluate(measureTouchHit);
        if (mobile) {
          assert.ok(foldHit.h <= 42 && foldHit.hitH >= 44, `mobile fold button compact + >=44px hit: ${JSON.stringify(foldHit)}`);
        } else {
          assert.ok(foldHit.h >= 32 && foldHit.h <= 34, `desktop fold button height ${foldHit.h} not in 32-34`);
        }
        await panel.locator('.hs-row.has-fold .hs-badge.hs-ok', { hasText: "可用" }).waitFor();
        await panel.getByText("剩 99% ($7.5 / $1,500)", { exact: true }).waitFor();
        await fold.click();
        await panel.getByText("1.7x", { exact: true }).waitFor();
        for (const tone of ["ok", "warn", "danger", "muted"]) {
          assert.equal(await panel.locator(`.hs-card-fold .hs-fold-children .hs-badge.hs-${tone}`).count(), 1);
        }
        // Two-column row-major grid on both desktop and mobile, smaller font token than card title,
        // full name preserved via title attribute on model names.
        const modelMetrics = await panel.evaluate((el) => {
          const cardTitleFs = parseFloat(getComputedStyle(el.querySelector(".hs-row.has-fold > .hs-row-main .hs-row-name")).fontSize);
          const grid = el.querySelector(".hs-card-fold .hs-fold-children");
          const rows = Array.from(grid.querySelectorAll(":scope > .hs-row"));
          const rects = rows.map((r) => {
            const b = r.getBoundingClientRect();
            const nameEl = r.querySelector(".hs-row-name");
            return {
              x: b.x, y: b.y, w: b.width, h: b.height,
              fs: parseFloat(getComputedStyle(nameEl).fontSize),
              title: nameEl.getAttribute("title"),
              text: nameEl.textContent,
            };
          });
          return { cardTitleFs, cols: getComputedStyle(grid).gridTemplateColumns.trim().split(/\s+/).length, rects };
        });
        assert.equal(modelMetrics.cols, 2, `expected 2-column model grid at ${width}px, got ${modelMetrics.cols}`);
        assert.ok(Math.abs(modelMetrics.rects[0].y - modelMetrics.rects[1].y) < 4, `row 0 cols should share row: ${JSON.stringify(modelMetrics.rects)}`);
        assert.ok(modelMetrics.rects[1].x > modelMetrics.rects[0].x, `row 0 col 2 should be right of col 1`);
        assert.ok(modelMetrics.rects[2].y > modelMetrics.rects[0].y, `row 1 col 1 should sit below row 0`);
        assert.ok(modelMetrics.rects[0].fs < modelMetrics.cardTitleFs, `model font ${modelMetrics.rects[0].fs} should be smaller than card title ${modelMetrics.cardTitleFs}`);
        assert.equal(modelMetrics.rects[1].title, "Example reasoning model");
        assert.equal(await page.locator("html").getAttribute("data-theme"), theme);
        assert.equal(await page.evaluate(() => devicePixelRatio), 2);
        const overflow = await panel.evaluate(el => [el, el.querySelector(".hs-body"), ...el.querySelectorAll(".hs-row, .hs-fold-group, .hs-card-fold")]
          .filter(node => node.scrollWidth > node.clientWidth + 1)
          .map(node => node.className));
        assert.deepEqual(overflow, []);
        const box = await panel.boundingBox();
        assert.ok(box.x >= 0 && box.x + box.width <= width + 1, JSON.stringify(box));
        if (evidence) await page.screenshot({
          path: join(evidence, `usage-${width}-${theme}@2x.png`),
          style: ".demo-badge { visibility: hidden }",
        });

        await fold.click();
        assert.equal(await panel.getByText("1.7x", { exact: true }).count(), 0);
        assert.equal(await page.evaluate(() => Object.values(localStorage).some(value => value.includes("Example Usage"))), false);
        await page.evaluate(() => { window.extUsageAvailable = false; });
        await panel.locator("[data-hs-refresh]").click();
        await panel.getByText("剩 99% ($7.5 / $1,500)", { exact: true }).waitFor({ state: "detached" });
        await panel.getByText("Claude", { exact: true }).waitFor();
        assert.deepEqual(errors, []);
      } finally {
        await context.close();
      }
    });
  }
}

test("usage card handles long plan, pinned header time, extreme amounts, and native cached subtext without clipping", async () => {
  const edgeSlot = {
    id: "usage", name: "订阅用量", state: "ok", icon_url: "ext-icons/usage.svg", live_only: true,
    status: {
      title: "订阅用量", compact: "Gemini 73%",
      items: [{ label: "Gemini", value: "73%", percent: 73, tone: "ok", icon: "agy" }],
      sections: [{
        title: "订阅额度",
        rows: [
          {
            label: "Gemini", icon: "agy", accent: "gemini",
            badges: [{ text: "G1 Ultra", tone: "info" }, { text: "可用", tone: "ok" }],
            meters: [
              { label: "5H", value: "剩 97%", percent: 97, tone: "ok", sub: "4h43m 后（12-23 00:00）" },
              { label: "Partner 7D", value: "剩 73%", percent: 73, tone: "ok", sub: "6d19h 后（12-29 15:08） · 缓存 12h 前" },
            ],
          },
          {
            label: "Team Quota", key: "ext:edge", icon: "provider", current: true, selected: true,
            value: "19:14", tone: "muted",
            badges: [
              { text: "团队专业套餐".repeat(8), tone: "" },
              { text: "可用", tone: "ok" },
            ],
            action: { name: "set_header_focus", args: { focus: "auto" }, label: "取消固定" },
            meters: [
              { label: "当期额度", value: "剩 50% ($500,000,000,000,000 / $1,000,000,000,000,000)", percent: 50, tone: "warn", sub: "9d4h 后（01-01 00:00）" },
              { label: "周额度", value: "剩 74%", percent: 74, tone: "ok", sub: "2d5h 后（12-25 00:00）" },
            ],
          },
        ],
      }],
    },
  };
  for (const width of [390, 1440]) {
    const mobile = width === 390;
    const context = await browser.newContext({
      viewport: { width, height: mobile ? 844 : 920 },
      deviceScaleFactor: 2, hasTouch: mobile, isMobile: mobile,
      colorScheme: "light", reducedMotion: "reduce", locale: "zh-CN", serviceWorkers: "block",
    });
    try {
      await context.addInitScript(() => { localStorage.setItem("duomu.theme", JSON.stringify("light")); });
      await installDemoRoute(context);
      await context.route("http://collie-test.local/demo.js", route => route.fulfill({
        contentType: "application/javascript",
        body: demo + `
;(() => {
  const fetchDemo = window.fetch.bind(window);
  window.fetch = async (input, init) => {
    const { pathname } = new URL(input, location.href);
    if (pathname === "/api/ext/header-status") return Response.json({ slots: [${JSON.stringify(edgeSlot)}] });
    return fetchDemo(input, init);
  };
})();
`,
      }));
      const page = await context.newPage();
      await page.goto("http://collie-test.local/#/collie", { waitUntil: "domcontentloaded" });
      await page.locator('[data-hs-toggle="usage"]:visible').click();
      const panel = page.locator(".hs-panel:visible");
      await panel.getByText("19:14", { exact: true }).waitFor();
      const checks = await panel.evaluate((el) => {
        const overflow = [el, el.querySelector(".hs-body"), ...el.querySelectorAll(".hs-row, .hs-badge, .hs-val, .hs-isub")]
          .filter((n) => n && n.scrollWidth > n.clientWidth + 1)
          .map((n) => ({ cls: n.className, sw: n.scrollWidth, cw: n.clientWidth, text: n.textContent }));
        const extRow = el.querySelector('.hs-row[data-hs-key$=":ext:edge"]');
        const nameBox = extRow.querySelector(".hs-row-name").getBoundingClientRect();
        const timeBox = extRow.querySelector(".hs-row-v").getBoundingClientRect();
        const extSubs = Array.from(extRow.querySelectorAll(".hs-isub")).map((n) => {
          const b = n.getBoundingClientRect();
          return { text: n.textContent, w: b.width, sw: n.scrollWidth, cw: n.clientWidth };
        });
        const cacheSub = Array.from(el.querySelectorAll(".hs-isub")).find((n) => n.textContent.includes("缓存 12h 前"));
        const cacheBox = cacheSub.getBoundingClientRect();
        return {
          overflow,
          timeRightOfName: timeBox.x > nameBox.x && Math.abs(timeBox.y - nameBox.y) < 12,
          nameBox, timeBox, extSubs,
          cacheVisible: cacheBox.width >= 150 && cacheSub.scrollWidth <= cacheSub.clientWidth + 1,
          cacheRect: { w: cacheBox.width, h: cacheBox.height, sw: cacheSub.scrollWidth, cw: cacheSub.clientWidth },
        };
      });
      assert.deepEqual(checks.overflow, [], `overflow at ${width}px: ${JSON.stringify(checks.overflow)}`);
      assert.ok(checks.timeRightOfName, `updated_at dropped below title at ${width}px: name=${JSON.stringify(checks.nameBox)} time=${JSON.stringify(checks.timeBox)}`);
      for (const s of checks.extSubs) {
        assert.ok(s.w >= 90 && s.sw <= s.cw + 1, `reset sub squeezed at ${width}px: ${JSON.stringify(s)}`);
      }
      assert.ok(checks.cacheVisible, `native cache age clipped at ${width}px: ${JSON.stringify(checks.cacheRect)}`);
    } finally {
      await context.close();
    }
  }
});

test("Git market form selects an online fetch node and submits it independently", async () => {
  const context = await browser.newContext({ viewport: { width: 960, height: 900 }, deviceScaleFactor: 2, locale: "zh-CN" });
  try {
    await setup(context, "light");
    const page = await context.newPage();
    await page.goto("http://collie-test.local/#/auto/hooks/markets");
    const form = page.locator("#market-form");
    await form.locator('[name="source_kind"] + .pick').click();
    await page.getByRole("option", { name: "自定义 Git", exact: true }).click();
    await form.locator('[name="repo"]').fill(repo);
    await form.locator('[name="ref"]').fill("main");
    await form.locator('[name="fetch_machine"] + .pick').click();
    await page.getByRole("option", { name: "Build node", exact: true }).click();
    assert.equal(await form.locator('[name="token"]').isVisible(), false);
    if (evidence) await page.screenshot({ path: join(evidence, "git-market-960-light@2x.png") });
    await form.locator('button.primary').click();
    await page.getByText("拉取电脑 Build node", { exact: true }).waitFor();
    assert.deepEqual(await page.evaluate(() => window.extMarketSubmitted), { repo, ref: "main", fetch_machine: "node-1" });
  } finally {
    await context.close();
  }
});
