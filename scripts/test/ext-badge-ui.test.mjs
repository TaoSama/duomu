import assert from "node:assert/strict";
import { mkdir, readFile } from "node:fs/promises";
import http from "node:http";
import { createRequire } from "node:module";
import { join } from "node:path";
import { test } from "node:test";

const playwrightPath = process.env.COLLIE_TEST_PLAYWRIGHT;
const executablePath = process.env.COLLIE_TEST_CHROMIUM;
const screenshots = process.env.COLLIE_TEST_SCREENSHOTS;
const demoRoot = new URL("../../docs/demo/", import.meta.url);
const MIME = { html: "text/html; charset=utf-8", js: "text/javascript; charset=utf-8", css: "text/css; charset=utf-8", svg: "image/svg+xml", png: "image/png", webp: "image/webp", woff2: "font/woff2" };

async function serveDemo() {
  const server = http.createServer(async (req, res) => {
    const pathname = new URL(req.url, "http://127.0.0.1").pathname;
    try {
      const rel = pathname === "/" ? "index.html" : pathname.slice(1);
      const body = await readFile(new URL(rel, demoRoot));
      res.writeHead(200, { "Content-Type": MIME[rel.split(".").pop()] || "application/octet-stream" }).end(body);
    } catch (err) {
      res.writeHead(404).end(`not found: ${err.code}`);
    }
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  return server;
}

for (const [name, width, height, mobile] of [["narrow", 344, 800, true], ["desktop", 1440, 900, false], ["half", 960, 900, false], ["phone", 390, 844, true]]) {
  test(`the badge is off until an app that works is picked (${name})`, { skip: !playwrightPath, timeout: 60000 }, async (t) => {
    const { chromium } = createRequire(import.meta.url)(playwrightPath);
    const server = await serveDemo();
    t.after(() => server.close());
    const browser = await chromium.launch({ headless: true, ...(executablePath ? { executablePath } : {}) });
    t.after(() => browser.close());
    const context = await browser.newContext({ viewport: { width, height }, isMobile: mobile, hasTouch: mobile, deviceScaleFactor: 2, reducedMotion: "reduce", serviceWorkers: "block", locale: "zh-CN" });
    const page = await context.newPage(), errors = [];
    page.on("pageerror", (err) => errors.push(err.message));
    await page.goto(`http://127.0.0.1:${server.address().port}/?clean#/auto/hooks/reply`);
    const field = page.locator(".reply-badge-fields"), on = field.locator('input[name="badge_on"]');
    const bot = field.locator(".reply-badge-bot"), state = field.locator(".reply-badge-state"), select = field.locator("select");
    await field.waitFor();
    const says = (text) => page.waitForFunction((want) => document.querySelector(".reply-badge-state")?.textContent.includes(want), text, { timeout: 8000 });
    const save = async (text) => {
      await page.evaluate(() => document.querySelectorAll(".toast").forEach((el) => el.remove()));
      const told = page.waitForFunction((want) => [...document.querySelectorAll(".toast")].some((el) => el.textContent.includes(want)), text);
      await page.locator("#ext-settings-form .form-actions .btn").click();
      await told;
    };
    const again = async () => {
      await page.evaluate(() => { location.hash = "#/auto/hooks"; });
      await field.waitFor({ state: "detached" });
      await page.evaluate(() => { location.hash = "#/auto/hooks/reply"; });
      await field.waitFor();
    };
    const fits = async (where) => {
      const at = await field.evaluate((el) => {
        const box = (q) => el.querySelector(q).getBoundingClientRect(), pick = box(".pick");
        return { pick: pick.height, right: el.getBoundingClientRect().right - pick.right, overflow: document.documentElement.scrollWidth - innerWidth };
      });
      assert.ok(at.pick >= 32 && at.pick <= 34 && at.right > -1 && at.overflow <= 0, `${name} ${where} ${JSON.stringify(at)}`);
    };
    const shot = async (what) => {
      if (!screenshots) return;
      await mkdir(screenshots, { recursive: true });
      await field.scrollIntoViewIfNeeded();
      await page.screenshot({ path: join(screenshots, `${name}-${what}.png`), animations: "disabled" });
    };

    assert.equal(await on.isChecked(), false);
    assert.equal(await bot.isVisible() || await state.isVisible(), false);
    await shot("off-zh");
    await on.check();
    await says("由Duomu发送");
    assert.equal(await field.locator("input[type=text], input:not([type])").count(), 0); // the name is the bot's own
    await fits("on");
    await shot("on-zh");
    await save("已保存");
    await again();
    assert.equal(await on.isChecked(), true);
    await says("由Duomu发送");

    // One that lacks a permission says so, and what happens until then.
    await select.selectOption("cli_demo_notes", { force: true });
    await says("im:message.send_as_user");
    assert.ok((await state.textContent()).includes("lark-cli/bin/lark-cli auth login --profile notes --scope"));
    assert.ok(!(await state.textContent()).includes("都不带角标")); // Duomu is still the saved one
    await fits("lacking");

    // The usual lark-cli lacks its sign-in: nothing carries the badge until then.
    const answers = (body) => page.evaluate((json) => {
      const real = window.realFetch ||= window.fetch;
      window.fetch = async (input, init) => {
        if (!String(input?.url || input).includes("/api/ext/badge")) return real(input, init);
        await window.badgeWait;
        return new Response(JSON.stringify(json), { headers: { "Content-Type": "application/json" } });
      };
    }, body);
    const long = "Customer Support Assistant for Every Region";
    await answers({ bots: [{ app: "cli_demo_duomu", name: long, code: "reader" }], reading: { code: "expired", profile: "reader", login: "lark-cli auth login --profile reader --scope 'im:message.group_msg:get_as_user im:message.p2p_msg:get_as_user im:chat:read contact:user:search'" } });
    for (const [lang, parts] of [["zh", ["认出本人和会话", "reader", "已过期", "auth login --profile reader", "都不带角标"]], ["en", ["which chat it is", "reader", "expired", "auth login --profile reader", "without the badge"]]]) {
      await page.evaluate((to) => globalThis.DuomuI18n.setLang(to), lang === "zh" ? "en" : "zh");
      await page.evaluate((to) => globalThis.DuomuI18n.setLang(to), lang);
      for (const part of parts) await says(part);
      await fits("reading " + lang);
      const hint = await field.locator(".check small").evaluate((el) => el.getBoundingClientRect().width);
      assert.ok(hint >= 180, `${name} ${lang}: the hint is ${hint}px wide beside a long name`);
      await shot(`reading-${lang}`);
    }
    await page.evaluate(() => { window.fetch = window.realFetch; globalThis.DuomuI18n.setLang("zh"); });

    await page.evaluate(() => globalThis.DuomuI18n.setLang("en"));
    await says("sent by Duomu");
    await fits("en");
    await shot("on-en");

    // The saved one stopped working since.
    await page.evaluate(() => {
      const real = window.fetch;
      window.fetch = async (input, init) => String(input?.url || input).includes("/api/ext/badge")
        ? new Response(JSON.stringify({ bots: [{ app: "cli_demo_duomu", name: "Duomu", login: "env A=/example lark-cli auth login", code: "expired" }] }), { headers: { "Content-Type": "application/json" } })
        : real(input, init);
      globalThis.DuomuI18n.setLang("zh");
    });
    await says("授权已过期");
    assert.ok((await state.textContent()).includes("现在发出的消息都不带角标"));
    await shot("expired-zh");
    await page.evaluate(() => globalThis.DuomuI18n.setLang("en"));
    await says("Authorization expired");
    await shot("expired-en");
    await page.evaluate(() => globalThis.DuomuI18n.setLang("zh"));
    await says("授权已过期");
    await on.uncheck();
    assert.equal(await bot.isVisible() || await state.isVisible(), false);
    await save("已保存");
    await again();
    assert.equal(await on.isChecked(), false);

    // Saved while still looking: the rest is kept, the badge stays as it was, and it says so.
    await page.evaluate(() => { window.badgeWait = new Promise((done) => { window.badgeDone = done; }); });
    await answers({ bots: [{ app: "cli_demo_duomu", name: "Duomu" }] });
    await field.locator("..").locator('input[name="footer"]').fill("新尾标");
    await on.check();
    await says("正在检查");
    await save("正在检查");
    await again();
    assert.equal(await page.locator('input[name="footer"]').inputValue(), "新尾标");
    assert.equal(await on.isChecked(), false);
    await page.evaluate(() => { window.badgeDone(); window.badgeWait = null; });

    // Where it cannot work at all, it says where it would and gives nothing to run.
    await answers({ code: "unsupported", bots: [] });
    await on.check();
    for (const [lang, text] of [["en", "when the extension runs on Linux"], ["zh", "这台电脑暂不支持，扩展在 Linux 上运行时可用"]]) {
      await page.evaluate((to) => globalThis.DuomuI18n.setLang(to), lang); // the unsaved switch stays on
      await says(text);
      assert.ok(!(await state.textContent()).includes("lark-cli"));
      assert.equal(await bot.isVisible(), false);
      await shot(`unsupported-${lang}`);
    }
    await save("还不能打开");
    await again();
    assert.equal(await on.isChecked(), false);

    // Nothing to pick: it cannot be turned on.
    await page.evaluate(() => {
      const before = window.fetch;
      window.fetch = async (input, init) => String(input?.url || input).includes("/api/ext/badge")
        ? new Response(JSON.stringify({ code: "old_cli", version: "1.0.95", oldest: "1.0.102", program: "/example/lark-cli/bin/lark-cli", bots: [] }), { headers: { "Content-Type": "application/json" } })
        : before(input, init);
    });
    await on.check();
    await says("/example/lark-cli/bin/lark-cli 换成 1.0.102");
    assert.equal(await bot.isVisible(), false);
    await save("还不能打开");
    await again();
    assert.equal(await on.isChecked(), false);
    assert.deepEqual(errors, []);
  });
}
