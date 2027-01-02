import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { mkdir } from "node:fs/promises";
import { join } from "node:path";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";
import { assertTappable } from "./touch-hit-assert.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
let browser;
before(async () => {
  if (playwright) browser = await createRequire(import.meta.url)(playwright).chromium.launch();
});
after(async () => { await browser?.close(); });

async function withPage(opts, run) {
  const { width = 1440, height = 900, mobile = false, hash = "#/duomu", withHub = false } = opts;
  const context = await browser.newContext({
    viewport: { width, height }, isMobile: mobile, hasTouch: mobile,
    locale: "zh-CN", deviceScaleFactor: 2, serviceWorkers: "block",
  });
  const errors = [];
  try {
    await installDemoRoute(context);
    const page = await context.newPage();
    page.on("pageerror", (err) => errors.push(err.message));
    page.setDefaultTimeout(8000);
    await page.addInitScript(demoHooks, { withHub });
    await page.goto("http://collie-test.local/" + hash);
    await run(page);
    assert.deepEqual(errors, []);
  }
  finally { await context.close(); }
}

const action = (page, root, name) => page.locator(root).getByRole("button", { name, exact: true });
async function selectMessage(message) {
  await message.evaluate((node) => {
    node.scrollIntoView({ block: "center" });
    const range = new Range();
    const text = node.firstChild;
    range.setStart(text, 0);
    range.setEnd(text, Math.min(48, text.length));
    getSelection().removeAllRanges();
    getSelection().addRange(range);
  });
}

test("default-on shortcuts can be disabled and restored independently of colon prompts", { skip: !playwright }, () =>
  withPage({}, async (page) => {
    const summary = action(page, "#super-composer", "总结进展");
    await summary.click({ timeout: 5000 });
    await page.waitForFunction(() => window.promptTestRequests.some((r) => r.path === "/api/super/say" && /`kpi` 代码块放四个数/.test(r.body?.text || "")));
    assert.equal(await action(page, "#super-composer", "对比方案").count(), 0);
    await page.locator("#super-composer .attach").click();
    await page.locator('.attach-menu [data-attach="prompts"]').click();
    await page.locator('#prompt-library [data-action="new"]').click();
    await page.fill("#prompt-name", "测试指令");
    await page.fill("#prompt-text", "核对当前进度。");
    await page.locator('#prompt-library [data-action="save"]').click();
    await page.locator('#prompt-library [data-action="close"]').click();
    await page.evaluate(() => { location.hash = "#/auto/hooks/ext/prompt-buttons"; });
    await page.locator("[data-ext-disable]").click();
    await capture(page, "extension-disable-1440");
    await page.locator("#ask-ok").click();
    await page.locator(".ext-danger [data-ext-enable]").waitFor();
    await page.evaluate(() => { location.hash = "#/duomu"; });
    await page.locator("#super-input").waitFor();
    assert.equal(await page.locator("[data-prompt-button]:visible").count(), 0);
    await page.fill("#super-input", "");
    await page.locator("#super-input").pressSequentially(":");
    const colon = page.locator("#super-composer .prompt-colon-pop:not([hidden])");
    await colon.getByRole("option", { name: /测试指令/ }).waitFor();
    await page.locator("#super-input").press("Enter");
    assert.equal(await page.inputValue("#super-input"), "核对当前进度。");
    await page.fill("#super-input", "");
    await page.locator("#super-input").pressSequentially("：");
    await colon.getByRole("option", { name: /测试指令/ }).waitFor();
    await page.evaluate(() => { location.hash = "#/p/w3%3Ap1"; });
    const answer = page.locator("#thread .msg.assistant:has(.md-code)").last();
    await answer.waitFor();
    await selectMessage(answer.locator("p").first());
    await page.locator(".chat-quote-bar:not([hidden]) [data-aside]").waitFor();
    for (const group of ["dock", "message", "selection", "code"]) {
      assert.equal(await page.locator(`.prompt-buttons-${group}:visible`).count(), 0);
    }
    await page.evaluate(() => { location.hash = "#/auto/hooks/ext/prompt-buttons"; });
    await page.locator(".ext-danger [data-ext-enable]").click();
    await page.locator("[data-ext-disable]").waitFor();
    await page.evaluate(() => { location.hash = "#/duomu"; });
    await summary.waitFor();
    if (screenshots) {
      await page.fill("#super-input", "");
      await page.locator(".toasts .toast").first().waitFor({ state: "hidden" });
      await page.evaluate(async () => {
        const snapshot = await (await fetch("/api/super")).json();
        const eventStream = window.promptTestStreams.find((s) => s.path === "/api/events" && s.readyState === 1);
        const text = [
          "进展总览",
          "```kpi", "卡点／待拍板 | 1 | 需确认上线范围", "进行中 | 2 | 测试与文档",
          "排队中 | 1 | 发布校验", "已完成 | 2 | 改动已验证", "```", "",
          "> [!WARNING]", "> 发布范围待确认。", "",
          "| 事项 | 状态 | 下一步 |", "| --- | --- | --- |",
          "| 订单分页 | 回归中 | 核对最后一页 |", "| 发布说明 | 待校对 | 补齐验证证据 |", "",
          "<details>", "<summary>已完成与支撑明细</summary>", "已验证空列表和第一页。", "</details>",
        ].join("\n");
        const entry = { id: "e90001", role: "collie", at: new Date().toISOString(), text };
        eventStream.emit("super", { ...snapshot, pending: [], entries: [...snapshot.entries, entry] });
      });
      const lastAnswer = page.locator('#super-thread .msg[data-id="e90001"]');
      await lastAnswer.getByText("进展总览").waitFor();
      await lastAnswer.hover();
      await lastAnswer.getByRole("button", { name: "对比方案" }).waitFor();
      await capture(page, "main-1440");
    }
  }));

test("message and selection compare open isolated RichText previews", { skip: !playwright }, () =>
  withPage({}, async (page) => {
    const msg = page.locator("#super-thread .msg.assistant:has(.chat-quote-body p)").last();
    await msg.hover();
    const count = await page.locator("#super-thread .msg").count();
    await msg.getByRole("button", { name: "对比方案" }).click({ timeout: 5000 });
    const dialog = page.locator("dialog.prompt-result-sheet");
    await dialog.locator(".rich-table").waitFor();
    assert.equal(await dialog.locator(".md-table-copy").count(), 2);
    await page.evaluate(() => {
      window.promptCopied = [];
      document.addEventListener("copy", () => window.promptCopied.push(document.activeElement.value));
    });
    await dialog.locator('[data-table-format="TSV"]').click();
    await dialog.locator('[data-table-format="MD"]').click();
    await dialog.getByRole("button", { name: "复制", exact: true }).click();
    const copied = await page.evaluate(() => window.promptCopied);
    assert.match(copied[0], /维度\t方案 A\t方案 B/);
    assert.match(copied[1], /\| 维度 \| 方案 A \| 方案 B \|/);
    assert.match(copied[2], /<details>/);
    await dialog.locator(".rich-details summary").click();
    assert.equal(await dialog.locator(".rich-details[open]").count(), 1);
    const requests = await page.evaluate(() => window.promptTestRequests);
    const preview = requests.find((item) => item.path === "/api/prompt-preview");
    assert.match(preview.body.question, /多个备选方案/);
    assert.ok(preview.body.quote);
    assert.equal(preview.body.stream, true);
    assert.equal(requests.filter((item) => item.path === "/api/super/say").length, 0);
    assert.equal(await page.locator("#super-thread .msg").count(), count);
    await dialog.getByRole("button", { name: "关闭" }).click();
    await selectMessage(msg.locator(".chat-quote-body p").first());
    await action(page, ".chat-quote-bar", "对比方案").click();
    await dialog.locator(".rich-table").waitFor();
    await dialog.getByRole("button", { name: "塞回输入框" }).click();
    assert.match(await page.inputValue("#super-input"), /\|/);
    const existingDraft = await page.inputValue("#super-input");
    await msg.hover();
    await msg.getByRole("button", { name: "对比方案" }).click();
    await dialog.getByRole("button", { name: "直接发送" }).click();
    await page.waitForFunction(() => window.promptTestRequests.some((r) => r.path === "/api/super/say"));
    const sent = await page.evaluate(() => window.promptTestRequests.find((r) => r.path === "/api/super/say").body);
    assert.match(sent.text, /方案 A/);
    assert.equal(await page.inputValue("#super-input"), existingDraft);
  }));

function demoHooks({ withHub }) {
  window.promptTestStreams = [];
  window.promptTestRequests = [];
  let fetcher = window.fetch;
  Object.defineProperty(window, "fetch", {
    configurable: true, get: () => fetcher,
    set(fn) {
      fetcher = (input, init) => {
        const url = new URL(input, location.href);
        if (withHub && url.pathname === "/api/hubs") {
          return Promise.resolve(Response.json({ hubs: [{ key: "secondary", url: "http://secondary.invalid", name: "Secondary" }] }));
        }
        if (init?.method === "POST" && typeof init.body === "string") {
          window.promptTestRequests.push({ origin: url.origin, path: url.pathname, body: JSON.parse(init.body) });
        }
        return fn(input, init);
      };
    },
  });
  let EventSourceClass = window.EventSource;
  Object.defineProperty(window, "EventSource", {
    configurable: true, get: () => EventSourceClass,
    set(Base) {
      EventSourceClass = class extends Base {
        constructor(url) {
          super(url);
          window.promptTestStreams.push(this);
        }
      };
    },
  });
}

async function addAssistantEntry(page, text) {
  await page.locator("#super-thread .msg.assistant").first().waitFor();
  const id = "e90001";
  await page.evaluate(async ({ id, text }) => {
    const snapshot = await (await fetch("/api/super")).json();
    const source = window.promptTestStreams.find((stream) => stream.path === "/api/events" && stream.readyState === 1);
    const entry = { id, role: "collie", at: new Date().toISOString(), text };
    source.emit("super", { ...snapshot, pending: [], entries: [...snapshot.entries, entry] });
  }, { id, text });
  return page.locator('#super-thread .msg[data-id="e90001"]');
}

test("R1: RichText preview inherits message styling", { skip: !playwright }, () =>
  withPage({}, async (page) => {
    const msg = page.locator("#super-thread .msg.assistant:has(.chat-quote-body p)").last();
    await msg.hover();
    await page.evaluate(() => {
      const fetchDemo = window.fetch.bind(window);
      window.fetch = (input, init) => {
        if (input !== "/api/prompt-preview") return fetchDemo(input, init);
        return Promise.resolve(Response.json({ reply: [
          "> [!TIP]", "> 优先验证方案 A。", "",
          "```kpi", "已完成 | 1 | 已验证", "```", "",
          "```timeline", "done | 验证方案 A", "pending | 复核方案 B", "```",
        ].join("\n") }));
      };
    });
    await msg.getByRole("button", { name: "对比方案" }).click();
    const sheet = page.locator("dialog.prompt-result-sheet");
    const tip = sheet.locator('.rich-callout[data-tone="tip"]');
    assert.equal(await tip.evaluate((node) => getComputedStyle(node).padding), "8px 12px");
    assert.notEqual(await tip.evaluate((node) => getComputedStyle(node).backgroundColor), "rgba(0, 0, 0, 0)");
    assert.equal(await sheet.locator(".rich-kpi").evaluate((node) => getComputedStyle(node).display), "grid");
    assert.equal(await sheet.locator(".rich-timeline").evaluate((node) => getComputedStyle(node).listStyleType), "none");
  }));

test("R1: compare stays on the current hub and preserves the selected text", { skip: !playwright }, () =>
  withPage({ withHub: true }, async (page) => {
    const quote = "这里保留 !secondary 和 %21secondary 原文。";
    await page.waitForFunction(() => window.promptTestStreams.some((stream) => stream.url.includes("secondary.invalid")));
    const paragraph = page.locator("#super-thread .msg.assistant .chat-quote-body p").last();
    await paragraph.evaluate((node, text) => { node.textContent = text; }, quote);
    await selectMessage(paragraph);
    await action(page, ".chat-quote-bar", "对比方案").click();
    await page.locator("dialog.prompt-result-sheet .rich-table").waitFor();
    const request = await page.evaluate(() => window.promptTestRequests.find((item) => item.path === "/api/prompt-preview"));
    assert.equal(request.origin, "http://collie-test.local");
    assert.equal(request.body.quote, quote);
  }));

test("R1: closing or replacing a topic clears its shortcuts from the reply composer", { skip: !playwright }, () =>
  withPage({}, async (page) => {
    const topic = page.locator("#super-thread [data-pt-open]").last();
    const dock = page.locator("#run-composer .prompt-buttons-dock");
    await topic.waitFor();
    const root = await page.evaluate(async () => {
      const say = async (text, re) => {
        const response = await fetch("/api/super/say", { method: "POST", body: JSON.stringify({ text, re }) });
        return (await response.json()).entry;
      };
      const first = await say("普通回复串");
      await say("第一条回复", first);
      await say("第二条回复", first);
      return first;
    });
    const replies = page.locator(`#super-thread [data-run="${root}"]`);
    await replies.waitFor();
    await topic.click();
    await dock.waitFor();
    await replies.click();
    await page.locator("#run-view:not(.is-topic) #run-input").waitFor();
    assert.equal(await dock.count(), 0);
    await topic.click();
    await dock.waitFor();
    await page.locator("#run-view [data-run-close]:visible").click();
    await page.locator("#app:not(.has-run)").waitFor();
    assert.equal(await dock.count(), 0);
  }));

test("R1: plan and review drafts attach native quote without leaking protocol marker into textarea", { skip: !playwright }, () =>
  withPage({}, async (page) => {
    const marker = "<!-- duomu:plan.ready -->";
    const plan = await addAssistantEntry(page, "测试方案正文。\n\n" + marker);
    await plan.hover();
    for (const [label, id] of [["按此开工", "start"], ["挑刺复核", "review"]]) {
      await page.fill("#super-input", "已有草稿");
      await plan.hover();
      await plan.getByRole("button", { name: label }).click();
      const expected = await page.evaluate((id) => window.duomuPromptButtons.instruction(id, "super"), id);
      assert.equal(await page.inputValue("#super-input"), "已有草稿\n\n" + expected);
      // Native composer reply quote banner (#re-draft) cites the clicked message cleanly without protocol marker!
      await page.locator("#re-draft:not([hidden])").waitFor();
      const quoted = await page.locator("#re-draft").innerText();
      assert.ok(quoted.includes("测试方案正文。"), `expected #re-draft to quote clicked message, got: ${quoted}`);
      assert.equal(quoted.includes(marker), false, `protocol marker leaked into #re-draft: ${quoted}`);
      await page.locator("#re-draft button").click();
    }
    await plan.hover();
    await plan.getByRole("button", { name: "对比方案" }).click();
    await page.locator("dialog.prompt-result-sheet .rich-table").waitFor();
    const source = await page.evaluate(() => window.promptTestRequests.find((r) => r.path === "/api/prompt-preview").body.quote);
    assert.equal(source, "测试方案正文。");
    await page.locator("dialog.prompt-result-sheet").getByRole("button", { name: "关闭" }).click();
    await page.locator("dialog.prompt-result-sheet").waitFor({ state: "hidden" });
    // P1-4: hot re-render on language switch must keep "Start from this plan" (plan.ready preserved).
    await page.evaluate(() => window.DuomuI18n.setLang("en"));
    await plan.hover();
    await plan.getByRole("button", { name: "Start from this plan" }).waitFor();
    await page.evaluate(() => window.DuomuI18n.setLang("zh"));
    await plan.hover();
    await plan.getByRole("button", { name: "按此开工" }).waitFor();
  }));

test("R1: PR blockers append only the prompt to the GitHub task draft", { skip: !playwright }, () =>
  withPage({ hash: "#/auto/inbox" }, async (page) => {
    await page.locator('[data-inbox-channel="github"]:visible').first().click();
    await page.locator('[data-gh-item="example/shop-api/pulls/412"]').click();
    await page.locator(".gh-body .msg").getByText("订单列表改用游标分页。").waitFor();
    const latestActivity = await page.locator(".gh-tl-body").last().innerText();
    await page.locator('[data-gh-mode="collie"]').click();
    await page.fill("[data-gh-input]", "已有草稿");
    await page.locator(".gh-card [data-prompt-button=pr]").click();
    const expected = await page.evaluate(() => window.duomuPromptButtons.instruction("pr", "super"));
    assert.equal(await page.inputValue("[data-gh-input]"), "已有草稿\n\n" + expected);
    await page.locator('.gh-card [data-gh="send"]').click();
    await page.waitForFunction(() => window.promptTestRequests.some((r) => r.path === "/api/super/say"));
    const sent = await page.evaluate(() => window.promptTestRequests.find((r) => r.path === "/api/super/say").body.text);
    assert.ok(sent.includes(expected));
    assert.match(sent, /事项链接：.*\/pull\/412/);
    assert.match(sent, /状态：open/);
    assert.equal(sent.split(latestActivity).length, 2);
  }));

async function externalSignal(page, type, detail) {
  await page.evaluate(({ type, detail }) => {
    const stream = window.promptTestStreams.find((stream) => stream.path === "/api/external/cd-2/chat" && stream.readyState === 1);
    if (!stream) throw new Error("external stream is unavailable");
    stream.emit(type, detail);
  }, { type, detail });
}

test("writable external session isolates actual failures, transient retries and resends", { skip: !playwright }, () =>
  withPage({ hash: "#/x/cd-2" }, async (page) => {
    const failure = action(page, "#x-composer", "排查失败");
    await action(page, "#x-composer", "总结进展").click();
    await page.waitForFunction(() => window.promptTestRequests.some((r) => r.path === "/api/external/cd-2/send" && /这个会话里我交代的事/.test(r.body?.text || "")));
    await externalSignal(page, "load-error", { retrying: true });
    assert.equal(await failure.count(), 0);
    await externalSignal(page, "run-error", { error: "测试失败" });
    await failure.waitFor();
    await page.fill("#x-input", "重新验证");
    await page.locator("#x-input").press("Enter");
    await failure.waitFor({ state: "hidden" });
    await page.evaluate(() => { location.hash = "#/x/cx-7"; });
    await page.locator("#x-thread .msg").first().waitFor();
    assert.equal(await failure.count(), 0);
  }));

const screenshots = process.env.DUOMU_PROMPT_SCREENSHOTS;
async function capture(page, name) {
  if (!screenshots) return;
  await mkdir(screenshots, { recursive: true });
  await page.screenshot({ path: join(screenshots, name + ".png"), animations: "disabled", style: ".demo-badge { visibility: hidden }" });
}

for (const width of [1440, 1080, 960, 390]) {
  const mobile = width === 390;
  test(`Chromium ${width}px: composer, code and selection controls fit their view`, { skip: !playwright }, () =>
    withPage({ width, height: mobile ? 844 : 900, mobile, hash: "#/p/w3%3Ap1" }, async (page) => {
      const summary = action(page, "#composer", "总结进展");
      await summary.waitFor();
      const code = page.locator("#thread .md-code").last();
      await code.scrollIntoViewIfNeeded();
      const codeButton = code.locator("[data-prompt-button=code]");
      await codeButton.waitFor();
      const msg = page.locator("#thread .msg.assistant:has(.md-code)").last();
      if (!mobile) await msg.hover();
      await selectMessage(msg.locator("p").first());
      const bar = page.locator(".chat-quote-bar:not([hidden])");
      const compare = action(page, ".chat-quote-bar", "对比方案");
      await compare.waitFor();
      const geometry = await page.evaluate(() => {
        const rect = (selector) => {
          const { top, bottom, width, height } = document.querySelector(selector).getBoundingClientRect();
          return { top, bottom, width, height };
        };
        return { viewport: innerWidth, page: document.documentElement.scrollWidth,
          button: rect("#composer [data-prompt-button=summary]"), composer: rect("#composer .cbox"),
          selection: rect(".chat-quote-bar"), live: rect("#live"), selectionButton: rect(".chat-quote-bar [data-prompt-button=compare]") };
      });
      assert.equal(geometry.page, geometry.viewport);
      if (mobile) {
        await assertTappable(compare, "compare");
        await assertTappable(summary, "summary");
      } else {
        assert.equal(Math.round(geometry.button.height), 32);
        assert.equal(Math.round(geometry.selectionButton.height), 32);
      }
      if (mobile) {
        const quoteIcons = await bar.locator(":is(.q-main, [data-quote-to-collie]) svg").evaluateAll((icons) =>
          icons.map((icon) => icon.innerHTML));
        assert.equal(quoteIcons.length, 2);
        assert.notEqual(quoteIcons[0], quoteIcons[1]);
        assert.ok(geometry.selection.bottom <= geometry.composer.top);
        assert.ok(geometry.selection.width <= width);
        assert.ok(geometry.selection.top >= geometry.live.bottom, JSON.stringify(geometry));
        assert.equal(await summary.evaluate((button) => {
          const box = button.getBoundingClientRect();
          return button.contains(document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2));
        }), true);
      }
      await capture(page, `selection-${width}`);
      if (mobile) await compare.tap();
      else await compare.click();
      await page.locator("dialog.prompt-result-sheet .rich-table").waitFor();
      if (width === 1080 || mobile) await capture(page, `compare-${width}`);
      await page.keyboard.press("Escape");
      await page.locator("dialog.prompt-result-sheet").waitFor({ state: "hidden" });
      await summary.click();
      await page.waitForFunction(() => window.promptTestRequests.some((r) => r.path.startsWith("/api/panes/") && /这个会话里我交代的事/.test(r.body?.text || "")));
    }));
}

test("palette stays readable in all four skins across both themes", { skip: !playwright }, () =>
  withPage({}, async (page) => {
    const ratios = await page.evaluate(() => {
      const root = document.documentElement;
      const luminance = (rgb) => rgb.slice(0, 3).map((n) => {
        const s = n / 255;
        return s <= 0.04045 ? s / 12.92 : ((s + 0.055) / 1.055) ** 2.4;
      }).reduce((sum, n, i) => sum + n * [0.2126, 0.7152, 0.0722][i], 0);
      const canvas = document.createElement("canvas");
      const ctx = canvas.getContext("2d");
      const rgb = (value) => {
        ctx.clearRect(0, 0, 1, 1);
        ctx.fillStyle = value;
        ctx.fillRect(0, 0, 1, 1);
        return [...ctx.getImageData(0, 0, 1, 1).data];
      };
      const results = [];
      for (const skin of ["", "codex", "linear", "kami"]) {
        if (skin) root.dataset.skin = skin;
        else delete root.dataset.skin;
        for (const theme of ["light", "dark"]) {
          root.dataset.theme = theme;
          const css = getComputedStyle(root);
          const token = (name) => css.getPropertyValue(name).trim();
          const surfaces = ["--bg", "--bg-2", "--bg-3", "--code-bg"];
          for (const tone of ["analysis", "language", "review", "error"]) {
            for (const surface of surfaces) {
              const base = rgb(token(surface)), ink = rgb(token("--prompt-" + tone));
              const text = rgb(token("--fg"));
              const hoverBg = base.map((n, i) => 0.9 * n + 0.1 * ink[i]);
              const hoverInk = ink.map((n, i) => 0.85 * n + 0.15 * text[i]);
              for (const [state, fg, bg] of [["rest", ink, base], ["hover", hoverInk, hoverBg]]) {
                const values = [luminance(fg), luminance(bg)].sort((a, b) => a - b);
                results.push({ skin, theme, tone, surface, state, ratio: (values[1] + 0.05) / (values[0] + 0.05) });
              }
            }
          }
        }
      }
      return results.sort((a, b) => a.ratio - b.ratio);
    });
    assert.ok(ratios[0].ratio >= 4.5, JSON.stringify(ratios[0]));
    console.log("Minimum contrast", JSON.stringify(ratios[0]));
  }));

test("main Router error stays out of the single-topic drawer", { skip: !playwright }, () =>
  withPage({}, async (page) => {
    const topic = page.locator("#super-thread [data-pt-open]").last();
    await topic.click();
    await action(page, "#run-composer", "总结进展").click({ modifiers: ["Control"] });
    assert.match(await page.inputValue("#run-input"), /这个会话里我交代的事/);
    await page.evaluate(async () => {
      const response = await fetch("/api/super");
      const sup = await response.json();
      const source = window.promptTestStreams.find((stream) => stream.path === "/api/events" && stream.readyState === 1);
      source.emit("super", { ...sup, router: { ...sup.router, status: "idle", problem: "测试调度异常" } });
    });
    assert.equal(await action(page, "#run-composer", "排查失败").count(), 0);
    await action(page, "#super-composer", "排查失败").waitFor();
    await page.fill("#run-input", "");
    await action(page, "#run-composer", "总结进展").click();
    await page.waitForFunction(() => window.promptTestRequests.some((r) => r.path === "/api/super/say" && /这个会话里我交代的事/.test(r.body?.text || "")));
  }));

test("read-only external previews can carry the result back to main without sending", { skip: !playwright }, () =>
  withPage({ hash: "#/x/x1" }, async (page) => {
    assert.equal(await action(page, "#x-composer", "总结进展").count(), 0);
    await page.locator("#x-thread .msg.assistant").last().hover();
    await action(page, "#x-thread .msg-acts", "对比方案").last().click();
    const dialog = page.locator("dialog.prompt-result-sheet");
    await dialog.locator(".rich-table").waitFor();
    assert.equal(await dialog.getByRole("button", { name: "直接发送" }).count(), 0);
    await dialog.getByRole("button", { name: "塞回主会话" }).click();
    await page.locator("#super-input").waitFor();
    assert.match(await page.inputValue("#super-input"), /方案 A/);
    assert.equal(await page.evaluate(() => window.promptTestRequests.filter((r) => r.path === "/api/super/say").length), 0);
  }));

test("extension settings panel manages all 15 defaults, edits, resets, custom buttons, Pro starters, import/export, and preview engine", { skip: !playwright }, () =>
  withPage({ hash: "#/auto/hooks/ext/prompt-buttons" }, async (page) => {
    const mount = page.locator("#pb-panel-mount");
    await mount.locator("[data-pb-defaults-card]").waitFor();
    assert.equal(await mount.locator("[data-pb-defaults-card] [data-pb-item]").count(), 15);
    assert.equal(await mount.locator('[data-pb-item="reply"]').count(), 0);
    await mount.locator('[data-pb-item="continue"] .pb-row-name', { hasText: "是的，继续" }).waitFor();

    // Toggle built-in "plan" off and verify it vanishes in #super-composer.
    await mount.locator('[data-pb-toggle="plan"]').click();
    await page.waitForFunction(() => !document.querySelector('[data-pb-toggle="plan"]').checked);
    await page.evaluate(() => { location.hash = "#/duomu"; });
    await page.locator("#super-composer").waitFor();
    assert.equal(await action(page, "#super-composer", "拆方案").count(), 0);
    await action(page, "#super-composer", "总结进展").waitFor();

    // Toggle "plan" back on and verify it returns.
    await page.evaluate(() => { location.hash = "#/auto/hooks/ext/prompt-buttons"; });
    await mount.locator('[data-pb-toggle="plan"]').click();
    await page.waitForFunction(() => document.querySelector('[data-pb-toggle="plan"]').checked);

    // Edit built-in "plain", verify modified badge, then reset single default.
    await mount.locator('[data-pb-edit="plain"]').click();
    const editor = page.locator("dialog.pb-editor-sheet");
    await editor.waitFor();
    await editor.locator("#pb-ed-label").fill("极简大白话");
    await editor.locator("[data-pb-ed-save]").click();
    await editor.waitFor({ state: "hidden" });
    await mount.locator('[data-pb-item="plain"] .pb-row-name', { hasText: "极简大白话" }).waitFor();
    await mount.locator('[data-pb-reset-one="plain"]').click();
    await mount.locator('[data-pb-item="plain"] .pb-row-name', { hasText: "大白话重讲" }).waitFor();

    // Create a custom button on composer top bar and trigger it in #/duomu.
    await mount.locator("[data-pb-new]").click();
    await editor.waitFor();
    await editor.locator("#pb-ed-label").fill("周报提炼");
    await editor.locator("#pb-ed-prompt").fill("请按已完成、进行中、下周计划整理本周工作摘要。");
    await editor.locator('[data-pb-ed-icon="zap"]').click();
    await editor.locator("[data-pb-ed-save]").click();
    await editor.waitFor({ state: "hidden" });
    await mount.locator("[data-pb-custom-card] .pb-row-name", { hasText: "周报提炼" }).waitFor();

    await page.evaluate(() => { location.hash = "#/duomu"; });
    const customBtn = action(page, "#super-composer", "周报提炼");
    await customBtn.waitFor();
    await customBtn.click();
    assert.match(await page.inputValue("#super-input"), /整理本周工作摘要/);

    // Return to settings: add a Pro starter, switch preview engine to small-model, test import dialog.
    await page.evaluate(() => { location.hash = "#/auto/hooks/ext/prompt-buttons"; });
    await mount.locator("[data-pb-starters-fold] > summary").click();
    assert.equal(await mount.locator('[data-pb-add-starter-paused="pro-pr-summary"]').innerText(), "添加但不启用");
    assert.equal(await mount.locator("text=先暂停添加").count(), 0);
    await mount.locator('[data-pb-add-starter="pro-pr-summary"]').click();
    await mount.locator('[data-pb-starter="pro-pr-summary"] .pill.ok').waitFor();

    await mount.locator('[data-pb-engine="auto"]').click();
    await page.waitForFunction(() => document.querySelector('[data-pb-engine="auto"]')?.classList.contains("on"));
    await mount.locator('.pb-pref-sub .pill').waitFor();
    assert.equal(await page.evaluate(async () => (await (await fetch("/api/prompt-buttons")).json()).preview_engine), "auto");

    await mount.locator('[data-pb-engine="small-model"]').click();
    await mount.locator('.pb-pref-sub [data-pb-pref="preview_provider_id"]').waitFor({ state: "attached" });
    await mount.locator('.pb-pref-sub .pick').first().waitFor();
    await mount.locator('[data-pb-engine=""]').click();
    await page.waitForFunction(() => document.querySelector('[data-pb-engine=""]')?.classList.contains("on"));
    assert.equal(await page.evaluate(async () => (await (await fetch("/api/prompt-buttons")).json()).preview_engine), "");

    // Export and import roundtrip through the UI (reject invalid format/version first, then confirm valid overwrite).
    const exported = await page.evaluate(async () => (await fetch("/api/prompt-buttons?export=1")).json());
    await mount.locator("[data-pb-import-open]").click();
    const impDlg = page.locator("dialog.pb-import-sheet");
    await impDlg.waitFor();
    await impDlg.locator("[data-pb-import-text]").fill(JSON.stringify({ format: "wrong", version: 999, items: [] }));
    await impDlg.locator("[data-pb-import-submit]").click();
    await impDlg.locator("[data-pb-import-err]").waitFor({ state: "visible" });
    assert.equal(await mount.locator("[data-pb-custom-card] [data-pb-item]").count(), 2);

    await impDlg.locator("[data-pb-import-text]").fill(JSON.stringify(exported));
    await impDlg.locator("[data-pb-import-submit]").click();
    await page.locator("#ask-ok").click();
    await impDlg.waitFor({ state: "hidden" });
    assert.equal(await mount.locator("[data-pb-custom-card] [data-pb-item]").count(), 2);

    // P1-3: editing a select parameter preserves a non-first default value (via custom .pick UI).
    await mount.locator('[data-pb-add-starter="pro-multi-translate"]').click();
    await mount.locator('[data-pb-starter="pro-multi-translate"] .pill.ok').waitFor();
    const multiId = await mount.locator('[data-pb-custom-card] .pb-row:has-text("多语种精翻")').getAttribute("data-pb-item");
    await mount.locator(`[data-pb-edit="${multiId}"]`).click();
    await editor.waitFor();
    await editor.locator('[data-pb-param="目标语言"] .pick').last().click();
    await page.locator('.pick-pop [role="option"]', { hasText: "日文" }).click();
    await editor.locator("[data-pb-ed-save]").click();
    await editor.waitFor({ state: "hidden" });
    await mount.locator(`[data-pb-edit="${multiId}"]`).click();
    await editor.waitFor();
    assert.equal(await editor.locator('select[data-pb-param-def="0"]').inputValue(), "日文");
    await editor.locator("[data-pb-ed-close]").first().click();
    await editor.waitFor({ state: "hidden" });

    // P1-2: describe-to-configure generates and adds a custom button.
    await mount.locator("[data-pb-describe-open]").click();
    const descDlg = page.locator("dialog.pb-import-sheet:has([data-pb-desc-text])");
    await descDlg.locator("[data-pb-desc-text]").fill("在代码块顶栏加一个预览按钮检查 SQL 性能");
    await descDlg.locator("[data-pb-desc-local]").click();
    await descDlg.locator("[data-pb-desc-preview]").waitFor({ state: "visible" });
    await descDlg.locator("[data-pb-desc-apply]").click();
    await descDlg.waitFor({ state: "hidden" });
    assert.equal(await mount.locator("[data-pb-custom-card] [data-pb-item]").count(), 4);
  }));

test("R1 fixes: streaming SSE preview, Finder fallback, right-click pause+undo, and inbox chip modes", { skip: !playwright }, async () => {
  await withPage({ width: 1440, height: 900, hash: "#/duomu" }, async (page) => {
    // P1-1: incremental SSE chunk 1 renders BEFORE chunk 2 is released.
    await page.evaluate(() => {
      const orig = window.fetch.bind(window);
      window.__releaseChunk2 = null;
      window.fetch = (input, init) => {
        if (input !== "/api/prompt-preview") return orig(input, init);
        const enc = new TextEncoder();
        const stream = new ReadableStream({
          start(controller) {
            controller.enqueue(enc.encode(`event: meta\ndata: {"engine":"small-model","model":"mini-fast","fallback":false}\n\n`));
            controller.enqueue(enc.encode(`event: chunk\ndata: {"delta":"第一段流式到达"}\n\n`));
            window.__releaseChunk2 = () => {
              controller.enqueue(enc.encode(`event: chunk\ndata: {"delta":"\\n\\n第二段完成"}\n\n`));
              controller.enqueue(enc.encode(`event: done\ndata: {"reply":"第一段流式到达\\n\\n第二段完成","engine":"small-model","model":"mini-fast","fallback":false}\n\n`));
              controller.close();
            };
          },
        });
        return Promise.resolve(new Response(stream, { status: 200, headers: { "Content-Type": "text/event-stream" } }));
      };
    });
    const msg = page.locator("#super-thread .msg.assistant").last();
    await msg.hover();
    await msg.getByRole("button", { name: "对比方案" }).click();
    const dlg = page.locator("dialog.prompt-result-sheet");
    await dlg.locator(".sheet-body", { hasText: "第一段流式到达" }).waitFor();
    assert.equal(await dlg.locator(".sheet-body", { hasText: "第二段完成" }).count(), 0);
    await page.evaluate(() => window.__releaseChunk2());
    await dlg.locator(".sheet-body", { hasText: "第二段完成" }).waitFor();
    await dlg.getByRole("button", { name: "关闭" }).click();

    // P1-3: Finder preview without selection falls back to latest untagged main-chat assistant message.
    await addAssistantEntry(page, "主会话用于 Finder 回退的最新回复");
    await page.keyboard.press("Control+.");
    const finder = page.locator("dialog.prompt-finder-sheet");
    await finder.waitFor();
    await finder.locator('[data-finder-run="plain"]').click();
    await dlg.locator(".sheet-body", { hasText: "第一段流式到达" }).waitFor();
    await page.evaluate(() => window.__releaseChunk2());
    await dlg.locator(".sheet-body", { hasText: "第二段完成" }).waitFor();
    await dlg.getByRole("button", { name: "关闭" }).click();

    // P1-2: right-click composer button -> pause + undo restores it.
    const planBtn = action(page, "#super-composer", "拆方案");
    await planBtn.click({ button: "right" });
    const ctx = page.locator(".prompt-btn-ctx-menu");
    await ctx.waitFor({ state: "visible" });
    const desktopRowHeights = await ctx.locator('[role="menuitem"]').evaluateAll((els) =>
      els.map((el) => ({ h: el.getBoundingClientRect().height, hasSvg: !!el.querySelector("svg") })),
    );
    assert.equal(desktopRowHeights.length, 6);
    assert.ok(desktopRowHeights.every((r) => r.hasSvg && r.h < 44), JSON.stringify(desktopRowHeights));
    await ctx.locator('[data-pb-ctx="pause"]').click();
    await planBtn.waitFor({ state: "hidden" });
    await page.locator(".toast-act").click();
    await planBtn.waitFor({ state: "visible" });
  });

  // Mobile coarse-pointer touch target check across all four skins (including Kami).
  await withPage({ width: 390, height: 844, mobile: true, hash: "#/duomu" }, async (page) => {
    await page.addStyleTag({ content: ".demo-badge{display:none!important}" });
    const planBtn = action(page, "#super-composer", "拆方案");
    await planBtn.waitFor();
    for (const skin of ["", "codex", "linear", "kami"]) {
      await page.evaluate((s) => {
        if (s) document.documentElement.dataset.skin = s;
        else delete document.documentElement.dataset.skin;
      }, skin);
      await planBtn.click({ button: "right" });
      const ctx = page.locator(".prompt-btn-ctx-menu");
      await ctx.waitFor({ state: "visible" });
      const heights = await ctx.locator('[role="menuitem"]').evaluateAll((els) =>
        els.map((el) => el.getBoundingClientRect().height),
      );
      assert.equal(heights.length, 6, `skin=${skin || "default"}`);
      assert.ok(heights.every((h) => h >= 44), `skin=${skin || "default"} heights=${JSON.stringify(heights)}`);
      await page.keyboard.press("Escape");
      await ctx.waitFor({ state: "hidden" });
    }
  });

  // P1-6: inbox direct-reply 0 buttons, AI draft leading chip, duomu chip writes draft, extension-off restores original chip.
  await withPage({ width: 1440, height: 900, hash: "#/auto/inbox" }, async (page) => {
    await page.addStyleTag({ content: ".demo-badge{display:none!important}" });
    await page.locator('.inbox-row[data-conv="larkx:oc_5"]').click();
    await page.locator('.conv-card').waitFor();
    assert.equal(await page.locator('.conv-dock[data-mode="reply"] [data-prompt-button]').count(), 0);
    await page.locator('[data-conv-mode="ai"]').click();
    assert.equal(await page.locator('.conv-quick-row[data-conv-quick-mode="ai"] [data-prompt-button="reply"]').count(), 0);
    await page.locator('.conv-quick-row[data-conv-quick-mode="ai"] [data-conv-ai-quick]').first().waitFor();
    await page.locator('[data-conv-mode="collie"]').click();
    const tasksChip = page.locator('.conv-quick-row[data-conv-quick-mode="duomu"] [data-prompt-button="tasks"]');
    await tasksChip.waitFor();
    await tasksChip.click();
    assert.match(await page.inputValue('.conv-dock[data-mode="collie"] [data-conv-input]'), /一句话核心结论/);

    // Disable extension -> duomu quick row restores original "提取待办" chip without dead extension buttons.
    await page.evaluate(async () => {
      await fetch("/api/ext/prompt-buttons", { method: "POST", body: JSON.stringify({ enabled: false }) });
      document.documentElement.classList.add("prompt-buttons-off");
    });
    await page.evaluate(() => { location.hash = "#/auto/hooks/ext/prompt-buttons"; });
    await page.locator('#pb-panel-mount').waitFor();
    await page.evaluate(() => { location.hash = "#/auto/inbox"; });
    await page.locator('.inbox-row[data-conv="larkx:oc_5"]').click();
    await page.locator('[data-conv-mode="collie"]').click();
    assert.equal(await page.locator('.conv-quick-row [data-prompt-button]').count(), 0);
    await page.locator('.conv-quick-row [data-conv-duomu-quick]', { hasText: "提取待办" }).waitFor();
  });
});

test("default continue button appears in main and external composers with hover tooltip, direct send, and Ctrl+click draft", { skip: !playwright }, async () => {
  await withPage({ width: 1440, height: 900, hash: "#/duomu" }, async (page) => {
    const cont = action(page, "#super-composer", "是的，继续");
    await cont.waitFor();
    await cont.hover();
    assert.equal(await cont.getAttribute("data-prompt-tip"), "是的，继续");
    await capture(page, "continue-main-1440");
    await cont.click({ modifiers: ["Control"] });
    assert.equal(await page.inputValue("#super-input"), "是的，继续");
    await page.fill("#super-input", "");
    await cont.click();
    await page.waitForFunction(() => window.promptTestRequests.some((r) => r.path === "/api/super/say" && r.body?.text === "是的，继续"));
  });
  await withPage({ width: 1440, height: 900, hash: "#/x/cd-2" }, async (page) => {
    const cont = action(page, "#x-composer", "是的，继续");
    await cont.waitFor();
    await cont.hover();
    assert.equal(await cont.getAttribute("data-prompt-tip"), "是的，继续");
    await capture(page, "continue-external-1440");
    await cont.click();
    await page.waitForFunction(() => window.promptTestRequests.some((r) => r.path === "/api/external/cd-2/send" && r.body?.text === "是的，继续"));
  });
});

test("extension settings layout stays overflow-free across 1440/960/390", { skip: !playwright }, async () => {
  for (const width of [1440, 960, 390]) {
    const mobile = width === 390;
    for (const theme of ["light"]) {
      await withPage({ width, height: mobile ? 844 : 900, mobile, hash: "#/auto/hooks/ext/prompt-buttons" }, async (page) => {
        await page.evaluate((t) => { document.documentElement.dataset.theme = t; }, theme);
        const mount = page.locator("#pb-panel-mount");
        await mount.locator("[data-pb-defaults-card]").waitFor();
        assert.equal(await mount.locator("[data-pb-defaults-card] [data-pb-item]").count(), 15);
        const metrics = await page.evaluate(() => {
          const rowActs = [...document.querySelectorAll(".pb-row-acts")].map((el) => ({
            cw: el.clientWidth, sw: el.scrollWidth,
          }));
          const orderBtn = document.querySelector(".pb-order-btns .icon-btn");
          return {
            viewport: innerWidth,
            docWidth: document.documentElement.scrollWidth,
            maxActsOverflow: Math.max(0, ...rowActs.map((r) => r.sw - r.cw)),
            orderBtnHeight: orderBtn ? Math.round(orderBtn.getBoundingClientRect().height) : 0,
          };
        });
        assert.equal(metrics.docWidth, metrics.viewport, `doc overflow at ${width}px ${theme}: ${JSON.stringify(metrics)}`);
        assert.equal(metrics.maxActsOverflow, 0, `pb-row-acts overflow at ${width}px ${theme}: ${JSON.stringify(metrics)}`);
        if (!mobile) assert.equal(metrics.orderBtnHeight, 32, `desktop order btn should reuse 32px icon-btn, got ${metrics.orderBtnHeight}`);
        await capture(page, `pb-settings-${width}-${theme}`);
        if (width === 390 && theme === "light") {
          // P1-10: long 59-char title truncates on a single line with ellipsis & zero overflow.
          await mount.locator("[data-pb-new]").click();
          const editor = page.locator("dialog.pb-editor-sheet");
          await editor.locator("#pb-ed-label").fill("Very Long Custom Prompt Button Title That Must Truncate Well");
          await editor.locator("#pb-ed-prompt").fill("Check long title ellipsis");
          await editor.locator("[data-pb-ed-save]").click();
          await editor.waitFor({ state: "hidden" });
          const longName = mount.locator("[data-pb-custom-card] .pb-row-name").first();
          const box = await longName.evaluate((el) => ({
            h: Math.round(el.getBoundingClientRect().height),
            overflow: getComputedStyle(el).textOverflow,
            docOverflow: document.documentElement.scrollWidth - innerWidth,
          }));
          assert.ok(box.h <= 26, `long title should stay single-line, got height=${box.h}`);
          assert.equal(box.overflow, "ellipsis");
          assert.equal(box.docOverflow, 0);
          await longName.scrollIntoViewIfNeeded();
          await capture(page, "pb-long-label-390-light");
          await mount.locator("[data-pb-starters-fold] > summary").click();
          const starterAddDisabled = mount.locator('[data-pb-add-starter-paused="pro-pr-summary"]');
          await starterAddDisabled.waitFor({ state: "visible" });
          assert.equal(await starterAddDisabled.innerText(), "添加但不启用");
          const starterOverflow = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);
          assert.equal(starterOverflow, 0, `mobile 390px starters overflow: ${starterOverflow}px`);
        }
        if (width === 1440 && theme === "light") {
          await mount.locator('[data-pb-edit="plan"]').click();
          await page.locator("dialog.pb-editor-sheet").waitFor();
          await capture(page, "pb-editor-1440-light");
          await page.locator("dialog.pb-editor-sheet [data-pb-ed-close]").first().click();
          await mount.locator("[data-pb-starters-fold] > summary").click();
          await mount.locator('[data-pb-starter="pro-pr-summary"]').scrollIntoViewIfNeeded();
          await capture(page, "pb-starters-1440-light");
        }
      });
    }
  }
});

test("R2 P1-2: truncated SSE stream blocks send/copy and offers retry until done arrives", { skip: !playwright }, () =>
  withPage({ width: 1440, height: 900, hash: "#/duomu" }, async (page) => {
    await page.evaluate(() => {
      const orig = window.fetch.bind(window);
      let attempt = 0;
      window.fetch = (input, init) => {
        if (input !== "/api/prompt-preview") return orig(input, init);
        attempt++;
        const enc = new TextEncoder();
        const stream = new ReadableStream({
          start(controller) {
            controller.enqueue(enc.encode(`event: meta\ndata: {"engine":"small-model","model":"mini-fast","fallback":false}\n\n`));
            controller.enqueue(enc.encode(`event: chunk\ndata: {"delta":"半截流式内容"}\n\n`));
            if (attempt >= 2) {
              controller.enqueue(enc.encode(`event: chunk\ndata: {"delta":"，完整补齐"}\n\n`));
              controller.enqueue(enc.encode(`event: done\ndata: {"reply":"半截流式内容，完整补齐","engine":"small-model","model":"mini-fast","fallback":false}\n\n`));
            }
            controller.close();
          },
        });
        return Promise.resolve(new Response(stream, { status: 200, headers: { "Content-Type": "text/event-stream" } }));
      };
    });
    const msg = page.locator("#super-thread .msg.assistant").last();
    await msg.hover();
    await msg.getByRole("button", { name: "对比方案" }).click();
    const dlg = page.locator("dialog.prompt-result-sheet");
    await dlg.locator(".pb-preview-warn [data-notice-close]").click();
    await dlg.locator(".pb-preview-warn").waitFor({ state: "hidden" });
    assert.match(await dlg.locator(".sheet-body").innerText(), /半截流式内容/);
    assert.equal(await dlg.locator('[data-preview-action="send"]').count(), 0);
    assert.equal(await dlg.locator('[data-preview-action="copy"]').count(), 0);
    assert.equal(await dlg.locator('[data-preview-action="draft"]').count(), 0);
    await dlg.locator('[data-preview-action="retry"]').click();
    await dlg.locator('[data-preview-action="send"]').waitFor();
    assert.match(await dlg.locator(".sheet-body").innerText(), /完整补齐/);
    await dlg.locator('[data-preview-action="close"]').click();
  }));

test("R2 P1-3: composer buttons support direct drag re-docking, invalid drop no-op, and keyboard move", { skip: !playwright }, () =>
  withPage({ width: 1440, height: 900, hash: "#/duomu" }, async (page) => {
    const id = await page.evaluate(async () => {
      const res = await fetch("/api/prompt-buttons", {
        method: "POST",
        body: JSON.stringify({
          action: "save",
          item: {
            enabled: true, label: "左侧停靠项", prompt: "执行测试", icon: "zap",
            tone: "analysis", mode: "draft", show_label: true, mounts: { dock: "left" },
          },
        }),
      });
      const cfg = await res.json();
      window.duomuPromptButtons.applyConfig(cfg);
      return cfg.items.find((x) => x.label === "左侧停靠项").id;
    });
    await page.evaluate(() => { location.hash = "#/auto/hooks/ext/prompt-buttons"; });
    await page.locator("#pb-panel-mount").waitFor();
    await page.evaluate(() => { location.hash = "#/duomu"; });
    const leftBtn = page.locator(`#super-composer .prompt-buttons-left [data-prompt-button="${id}"]`);
    await leftBtn.waitFor();
    assert.equal(await leftBtn.getAttribute("draggable"), "true");

    // Invalid drop outside composer zones must NOT write config.
    const savesBefore = await page.evaluate(() =>
      window.promptTestRequests.filter((r) => r.path === "/api/prompt-buttons" && r.body?.action === "save").length);
    await page.evaluate((btnId) => {
      const btn = document.querySelector(`#super-composer [data-prompt-button="${btnId}"]`);
      const dt = new DataTransfer();
      btn.dispatchEvent(new DragEvent("dragstart", { bubbles: true, cancelable: true, dataTransfer: dt }));
      document.body.dispatchEvent(new DragEvent("drop", { bubbles: true, cancelable: true, dataTransfer: dt }));
      btn.dispatchEvent(new DragEvent("dragend", { bubbles: true, dataTransfer: dt }));
    }, id);
    await page.waitForTimeout(100);
    const savesAfterInvalid = await page.evaluate(() =>
      window.promptTestRequests.filter((r) => r.path === "/api/prompt-buttons" && r.body?.action === "save").length);
    assert.equal(savesAfterInvalid, savesBefore);

    // Direct drag from left dock to top dock moves the button and saves dock="top".
    await page.evaluate((btnId) => {
      const btn = document.querySelector(`#super-composer [data-prompt-button="${btnId}"]`);
      const topDock = document.querySelector("#super-composer .prompt-buttons-dock");
      const dt = new DataTransfer();
      btn.dispatchEvent(new DragEvent("dragstart", { bubbles: true, cancelable: true, dataTransfer: dt }));
      topDock.dispatchEvent(new DragEvent("dragover", { bubbles: true, cancelable: true, dataTransfer: dt }));
      topDock.dispatchEvent(new DragEvent("drop", { bubbles: true, cancelable: true, dataTransfer: dt }));
      btn.dispatchEvent(new DragEvent("dragend", { bubbles: true, dataTransfer: dt }));
    }, id);
    const topBtn = page.locator(`#super-composer .prompt-buttons-dock [data-prompt-button="${id}"]`);
    await topBtn.waitFor();
    assert.equal(await page.evaluate((btnId) => window.duomuPromptButtons.item(btnId)?.mounts?.dock, id), "top");

    // Keyboard Alt+ArrowRight moves to right dock, and Shift+F10 opens accessible move menu.
    await topBtn.focus();
    await page.keyboard.press("Alt+ArrowRight");
    const rightBtn = page.locator(`#super-composer .prompt-buttons-right [data-prompt-button="${id}"]`);
    await rightBtn.waitFor();
    await rightBtn.focus();
    await page.keyboard.press("Shift+F10");
    await page.locator('.prompt-btn-ctx-menu [data-pb-ctx="move-dock"][data-pb-dock="top"]').click();
    await topBtn.waitFor();
  }));

test("R2 P1-4 + R3 P1-3/P1-4: Pro Feishu brief/GIF enforce zero pre-selection, media filtering, identity confirm, and uncertain status", { skip: !playwright }, () =>
  withPage({ width: 1440, height: 900, hash: "#/duomu" }, async (page) => {
    await page.evaluate(async () => {
      await fetch("/api/prompt-buttons", { method: "POST", body: JSON.stringify({ action: "add_starter", starter_id: "pro-team-brief", enabled: true }) });
      const res = await fetch("/api/prompt-buttons", { method: "POST", body: JSON.stringify({ action: "add_starter", starter_id: "pro-gif-intro", enabled: true }) });
      window.duomuPromptButtons.applyConfig(await res.json());
    });
    const msg = await addAssistantEntry(page, "本轮上线已完成。\n\n<!-- duomu:brief.ready -->");
    await msg.hover();
    await msg.getByRole("button", { name: "转团队简报发飞书" }).click();
    // Optional field dialog appears -> confirm to generate preview
    await page.locator('dialog[open] [data-action="insert"]').click();
    const dlg = page.locator("dialog.prompt-result-sheet");
    await dlg.locator(".pb-lark-panel [data-pb-lark-target]").waitFor({ state: "attached" });
    assert.equal(await dlg.locator('[data-preview-action="send"]').count(), 0);

    // R3 P1-3: zero pre-selection + send disabled until user explicitly selects a recipient + 12px field label.
    const initState = await page.evaluate(() => {
      const sel = document.querySelector("dialog.prompt-result-sheet [data-pb-lark-target]");
      const btn = document.querySelector('dialog.prompt-result-sheet [data-preview-action="lark-confirm"]');
      const lab = document.querySelector("dialog.prompt-result-sheet .pb-lark-lab");
      return {
        value: sel?.value,
        disabled: btn?.disabled,
        options: [...(sel?.options || [])].map((o) => ({ value: o.value, text: o.textContent.trim() })),
        labFontSize: lab ? parseFloat(getComputedStyle(lab).fontSize) : 0,
      };
    });
    assert.equal(initState.value, "", `expected empty initial recipient, got ${JSON.stringify(initState)}`);
    assert.equal(initState.disabled, true, "send button must be disabled before selecting recipient");
    assert.ok(initState.labFontSize >= 11.5 && initState.labFontSize <= 12.5, `expected .pb-lark-lab 12-12.5px, got ${initState.labFontSize}`);
    assert.ok(initState.options.length >= 3, `expected placeholder + >=2 Feishu options, got ${JSON.stringify(initState.options)}`);

    // Bot recipient hides AI footer checkbox; self-send 2nd recipient MUST show it checked by default and toggleable.
    const secondOpt = initState.options[2];
    const botOpt = initState.options.find((o) => o.value.startsWith("lark-bot:"));
    assert.ok(botOpt, `expected at least one lark-bot option, got ${JSON.stringify(initState.options)}`);
    await dlg.locator(".pb-lark-row .pick").click();
    await page.locator('.pick-pop [role="option"]', { hasText: botOpt.text }).click();
    assert.equal(await dlg.locator("[data-pb-lark-footer-wrap]").isVisible(), false, `bot recipient ${botOpt.text} must hide AI footer checkbox`);

    await dlg.locator(".pb-lark-row .pick").click();
    await page.locator('.pick-pop [role="option"]', { hasText: secondOpt.text }).click();
    assert.equal(await dlg.locator('[data-preview-action="lark-confirm"]').isDisabled(), false);
    assert.equal(await dlg.locator("[data-pb-lark-footer-wrap]").isVisible(), true, `self-send recipient ${secondOpt.text} must show AI footer checkbox`);
    assert.equal(await dlg.locator("[data-pb-lark-footer]").isChecked(), true);

    // Cancel confirmation -> verify confirmation shows recipient + sender identity, ZERO /api/inbox/reply requests!
    await dlg.locator('[data-preview-action="lark-confirm"]').click();
    const askDlg = page.locator("dialog[open]:has(#ask-ok)");
    await askDlg.waitFor();
    const askText = await askDlg.innerText();
    assert.ok(askText.includes(secondOpt.text.split(" (")[0]), `confirm missing recipient: ${askText}`);
    assert.match(askText, /机器人身份|你本人身份/, `confirm missing sender identity: ${askText}`);
    await page.locator("[data-ask-cancel]").click();
    const repliesAfterCancel = await page.evaluate(() =>
      window.promptTestRequests.filter((r) => r.path === "/api/inbox/reply").length);
    assert.equal(repliesAfterCancel, 0);

    // Uncheck AI footer and confirm send -> POST /api/inbox/reply targets the EXPLICITLY SELECTED 2nd recipient with ai_footer: false!
    await dlg.locator("[data-pb-lark-footer]").uncheck();
    assert.equal(await dlg.locator("[data-pb-lark-footer]").isChecked(), false);
    await dlg.locator('[data-preview-action="lark-confirm"]').click();
    await page.locator("#ask-ok").click();
    await dlg.waitFor({ state: "hidden" });
    const briefSent = await page.evaluate(() =>
      window.promptTestRequests.find((r) => r.path === "/api/inbox/reply")?.body);
    assert.equal(briefSent?.id, secondOpt.value, JSON.stringify(briefSent));
    assert.equal(briefSent?.ai_footer, false, JSON.stringify(briefSent));

    // R3 P1-3 GIF media filtering + zero pre-selection + confirmed attachment send!
    await msg.hover();
    await msg.getByRole("button", { name: "制作四幕介绍动图发飞书" }).click();
    await page.locator('dialog[open] [data-action="insert"]').click();
    await dlg.locator(".pb-gif-preview").waitFor();
    const gifInit = await page.evaluate(() => {
      const sel = document.querySelector("dialog.prompt-result-sheet [data-pb-lark-target]");
      const btn = document.querySelector('dialog.prompt-result-sheet [data-preview-action="lark-confirm"]');
      return {
        value: sel?.value,
        disabled: btn?.disabled,
        options: [...(sel?.options || [])].map((o) => ({ value: o.value, text: o.textContent.trim() })),
      };
    });
    assert.equal(gifInit.value, "", "GIF recipient must start unselected");
    assert.equal(gifInit.disabled, true, "GIF send must stay disabled until recipient is chosen");
    // Text-only Feishu chat ("日常同步" has send_media="none" in demo.js) appears for text brief, MUST be excluded for GIF!
    assert.equal(initState.options.some((o) => /日常同步/.test(o.text)), true, "expected text-only chat 日常同步 in text brief options");
    assert.equal(gifInit.options.some((o) => /日常同步/.test(o.text)), false, `text-only chat leaked into GIF targets: ${JSON.stringify(gifInit.options)}`);
    await capture(page, "r4-lark-gif-unselected-1440");

    // Pick the 2nd media-capable Feishu chat explicitly and confirm!
    const gifSecond = gifInit.options[2];
    await dlg.locator(".pb-lark-row .pick").click();
    await page.locator('.pick-pop [role="option"]', { hasText: gifSecond.text }).click();
    await dlg.locator('[data-preview-action="lark-confirm"]').click();
    await page.locator("#ask-ok").click();
    await dlg.waitFor({ state: "hidden" });
    const gifSent = await page.evaluate(() =>
      window.promptTestRequests.filter((r) => r.path === "/api/inbox/reply").at(-1)?.body);
    assert.equal(gifSent?.id, gifSecond.value, JSON.stringify(gifSent));
    assert.ok(gifSent?.files?.length === 1 && gifSent.files[0].mime === "image/gif", JSON.stringify(gifSent));

    // R3 P1-4: state="uncertain" must NEVER report "已发送" and must lock against re-submit.
    await page.evaluate(() => {
      const orig = window.fetch.bind(window);
      window.__uncertainCalls = 0;
      window.fetch = (input, init) => {
        if (input === "/api/inbox/reply") {
          window.__uncertainCalls++;
          return Promise.resolve(new Response(JSON.stringify({
            ok: true, ref: "out-uncertain-1", state: "uncertain", reason: "飞书回执超时，结果待确认",
          }), { status: 200, headers: { "Content-Type": "application/json" } }));
        }
        return orig(input, init);
      };
    });
    await msg.hover();
    await msg.getByRole("button", { name: "转团队简报发飞书" }).click();
    await page.locator('dialog[open] [data-action="insert"]').click();
    await dlg.locator(".pb-lark-row .pick").click();
    await page.locator('.pick-pop [role="option"]', { hasText: secondOpt.text }).click();
    await dlg.locator('[data-preview-action="lark-confirm"]').click();
    await page.locator("#ask-ok").click();
    await dlg.locator('[data-pb-lark-uncertain="1"]').waitFor();
    const uncertainState = await page.evaluate(() => ({
      warn: document.querySelector('[data-pb-lark-uncertain="1"]')?.textContent || "",
      toast: document.querySelector("#toast")?.textContent || "",
      sendDisabled: document.querySelector('dialog.prompt-result-sheet [data-preview-action="lark-confirm"]')?.disabled,
      calls: window.__uncertainCalls,
    }));
    assert.match(uncertainState.warn, /飞书回执超时|未确认/);
    assert.equal(/已发送|已以机器人身份发送/.test(uncertainState.toast), false, `uncertain must never claim sent: ${uncertainState.toast}`);
    assert.equal(uncertainState.sendDisabled, true, "send button must remain locked after uncertain delivery");
    assert.equal(uncertainState.calls, 1);
    await dlg.locator("[data-pb-lark-uncertain] [data-notice-close]").click();
    assert.equal(await dlg.locator("[data-pb-lark-uncertain]").isVisible(), false);
    assert.equal(await dlg.locator('[data-preview-action="lark-confirm"]').isDisabled(), true);
    assert.equal(await page.evaluate(() => window.__uncertainCalls), 1);
    await dlg.locator('[data-preview-action="close"]').click();
  }));

test("R2 P1-6: GitHub issue dock hot-syncs on revision push while preserving draft and focus", { skip: !playwright }, () =>
  withPage({ width: 1440, height: 900, hash: "#/auto/inbox" }, async (page) => {
    await page.addStyleTag({ content: ".demo-badge{display:none!important}" });
    await page.locator('[data-inbox-channel="github"]:visible').first().click();
    await page.locator('[data-gh-item="example/shop-api/pulls/412"]').click();
    await page.locator('[data-gh-mode="collie"]').click();
    const ghInput = page.locator("[data-gh-input]");
    await ghInput.fill("保留中的 GitHub 草稿");
    await ghInput.focus();
    await page.locator('.pb-gh-dock-slot [data-prompt-button="pr"]').waitFor();

    // Disable `pr` remotely and push new revision through SSE/API refresh.
    await page.evaluate(async () => {
      await fetch("/api/prompt-buttons", { method: "POST", body: JSON.stringify({ action: "toggle", id: "pr", enabled: false }) });
    });
    // Trigger revision notification by pushing an SSE super_state event with higher prompt_buttons_rev.
    await page.evaluate(() => {
      const sse = window.promptTestStreams.find((s) => s.path === "/api/events" && s.readyState === 1);
      if (sse) {
        sse.emit("message", JSON.stringify({ type: "super", prompt_buttons_rev: 99 }));
      }
    });
    // Wait for pr button to disappear in place without wiping draft or focus!
    await page.locator('.pb-gh-dock-slot [data-prompt-button="pr"]').waitFor({ state: "detached" });
    assert.equal(await ghInput.inputValue(), "保留中的 GitHub 草稿");
    assert.equal(await page.evaluate(() => document.activeElement?.hasAttribute("data-gh-input")), true);
  }));

test("R2 P1-7 + R3 P1-7: main-session latest-reply and Finder strictly isolate from other topics even when main has zero replies", { skip: !playwright }, () =>
  withPage({ width: 1440, height: 900, hash: "#/duomu" }, async (page) => {
    await page.evaluate(async () => {
      const res = await fetch("/api/prompt-buttons", {
        method: "POST",
        body: JSON.stringify({
          action: "save",
          item: {
            enabled: true, label: "复核主会话最新", prompt: "只读核对最新回复", icon: "circle-check",
            tone: "review", mode: "preview", input_source: "latest",
            mounts: { dock: "top", session_scope: "main" },
          },
        }),
      });
      window.duomuPromptButtons.applyConfig(await res.json());
    });
    await page.evaluate(() => { location.hash = "#/auto/hooks/ext/prompt-buttons"; });
    await page.locator("#pb-panel-mount").waitFor();
    await page.evaluate(() => { location.hash = "#/duomu"; });

    // Case 1 (R3 P1-7): Main timeline has ONLY topic-tagged entries and ZERO untagged main-session replies.
    await page.evaluate(async () => {
      const sse = window.promptTestStreams.find((s) => s.path === "/api/events" && s.readyState === 1);
      const snap = await (await fetch("/api/super")).json();
      snap.entries = [{
        id: "e-only-topic-1", role: "collie", kind: "reply", topic: "isolated-topic-x",
        at: new Date().toISOString(), text: "绝不可泄漏的其它话题正文",
      }];
      sse.emit("message", JSON.stringify({ type: "super", ...snap }));
    });
    await page.waitForTimeout(120);
    const prevBefore = await page.evaluate(() =>
      window.promptTestRequests.filter((r) => r.path === "/api/prompt-preview").length);
    const btn = action(page, "#super-composer", "复核主会话最新");
    await btn.waitFor();
    await btn.click();
    await page.waitForTimeout(120);
    assert.equal(await page.evaluate(() =>
      window.promptTestRequests.filter((r) => r.path === "/api/prompt-preview").length), prevBefore,
      "main-session latest button must NOT leak topic-tagged reply when main has zero untagged replies");

    // Finder on empty main session must also refuse to leak the topic-tagged reply!
    await page.keyboard.press("Control+.");
    const finder = page.locator("dialog.prompt-finder-sheet");
    await finder.waitFor();
    await finder.locator('[data-finder-run="plain"]').click();
    await page.waitForTimeout(120);
    assert.equal(await page.evaluate(() =>
      window.promptTestRequests.filter((r) => r.path === "/api/prompt-preview").length), prevBefore,
      "Finder must NOT leak topic-tagged reply when main has zero untagged replies");

    // Case 2: Once main session has its own untagged reply, even a newer topic reply cannot shadow it.
    await addAssistantEntry(page, "主会话最新回复正文");
    await page.evaluate(() => {
      const state = window.promptTestStreams.find((s) => s.path === "/api/events" && s.readyState === 1);
      if (!state) throw new Error("missing /api/events stream");
      const topicEntry = {
        id: "e-topic-newer-999", role: "collie", kind: "reply", topic: "other-topic",
        at: new Date(Date.now() + 5000).toISOString(), text: "其他话题更晚回复正文",
      };
      fetch("/api/super").then((r) => r.json()).then((snap) => {
        snap.entries = [...(snap.entries || []), topicEntry];
        state.emit("message", JSON.stringify({ type: "super", ...snap }));
      });
    });
    await page.waitForTimeout(150);
    await btn.click();
    await page.locator("dialog.prompt-result-sheet [data-preview-action=copy]").waitFor();
    const quote = await page.evaluate(() =>
      window.promptTestRequests.filter((r) => r.path === "/api/prompt-preview").at(-1)?.body?.quote);
    assert.equal(quote, "主会话最新回复正文");
    await page.locator("dialog.prompt-result-sheet [data-preview-action=close]").click();
  }));

test("R2 P1-8: 7 labelled left/right side-dock buttons preserve editable textarea width on 390px and 960px", { skip: !playwright }, async () => {
  for (const { width, height, mobile, minTa, shot } of [
    { width: 390, height: 844, mobile: true, minTa: 200, shot: "r3-side-docks-390-light" },
    { width: 960, height: 900, mobile: false, minTa: 240, shot: "r3-side-docks-960-light" },
  ]) {
    await withPage({ width, height, mobile, hash: "#/duomu" }, async (page) => {
      await page.evaluate(async () => {
        for (let i = 1; i <= 4; i++) {
          await fetch("/api/prompt-buttons", {
            method: "POST",
            body: JSON.stringify({
              action: "save",
              item: {
                enabled: true, label: `左侧按钮${i}号`, prompt: `左侧动作 ${i}`, icon: "zap",
                tone: "analysis", mode: "draft", show_label: true, mounts: { dock: "left" },
              },
            }),
          });
        }
        let lastCfg;
        for (let i = 1; i <= 3; i++) {
          const r = await fetch("/api/prompt-buttons", {
            method: "POST",
            body: JSON.stringify({
              action: "save",
              item: {
                enabled: true, label: `右侧按钮${i}号`, prompt: `右侧动作 ${i}`, icon: "pencil",
                tone: "language", mode: "draft", show_label: true, mounts: { dock: "right" },
              },
            }),
          });
          lastCfg = await r.json();
        }
        window.duomuPromptButtons.applyConfig(lastCfg);
      });
      await page.evaluate(() => { location.hash = "#/auto/hooks/ext/prompt-buttons"; });
      await page.locator("#pb-panel-mount").waitFor();
      await page.evaluate(() => { location.hash = "#/duomu"; });
      await page.locator("#super-composer [data-prompt-button]").first().waitFor();

      const metrics = await page.evaluate(() => {
        const cbox = document.querySelector("#super-composer .cbox");
        const wrap = document.querySelector("#super-composer .pb-input-side-wrap");
        const ta = document.querySelector("#super-input");
        const btns = [...document.querySelectorAll("#super-composer [data-prompt-button]")];
        const maxRight = Math.max(0, ...btns.map((b) => Math.round(b.getBoundingClientRect().right)));
        return {
          viewport: innerWidth,
          docOverflow: document.documentElement.scrollWidth - innerWidth,
          cboxOverflow: cbox ? cbox.scrollWidth - cbox.clientWidth : 0,
          wrapOverflow: wrap ? wrap.scrollWidth - wrap.clientWidth : 0,
          taWidth: ta ? Math.round(ta.getBoundingClientRect().width) : 0,
          maxBtnRight: maxRight,
          visibleCount: btns.length,
          hasOverflowFinder: !!document.querySelector("#super-composer [data-pb-overflow-finder]"),
        };
      });
      assert.equal(metrics.docOverflow, 0, JSON.stringify(metrics));
      assert.equal(metrics.cboxOverflow, 0, JSON.stringify(metrics));
      assert.equal(metrics.wrapOverflow, 0, JSON.stringify(metrics));
      assert.ok(metrics.taWidth >= minTa, `textarea squeezed at ${width}px: ${JSON.stringify(metrics)}`);
      assert.ok(metrics.maxBtnRight <= width, `button pushed outside viewport at ${width}px: ${JSON.stringify(metrics)}`);
      await capture(page, shot);
      if (mobile) {
        assert.equal(metrics.hasOverflowFinder, true, `expected +N overflow Finder button on 390px: ${JSON.stringify(metrics)}`);
        await page.locator("#super-composer [data-pb-overflow-finder]").click();
        await page.locator("dialog.prompt-finder-sheet[open]").waitFor();
        await page.locator("dialog.prompt-finder-sheet [data-finder-close]").click();
      }
    });
  }
});

test("prompt buttons: review quotes earlier message natively, waiting UX streams with cancel, and msg-acts UI matches native icons", { skip: !playwright }, () =>
  withPage({ width: 1440, height: 900, hash: "#/duomu" }, async (page) => {
    await page.locator("#super-thread .msg.assistant").first().waitFor();
    await page.evaluate(async () => {
      const snapshot = await (await fetch("/api/super")).json();
      const source = window.promptTestStreams.find((stream) => stream.path === "/api/events" && stream.readyState === 1);
      const now = Date.now();
      source.emit("super", {
        ...snapshot,
        pending: [],
        entries: [
          ...snapshot.entries,
          { id: "e90011", role: "collie", at: new Date(now).toISOString(), text: "第一条待挑刺的历史结论" },
          { id: "e90012", role: "collie", at: new Date(now + 1000).toISOString(), text: "第二条较新的无关结论" },
        ],
      });
    });
    const earlier = page.locator('#super-thread .msg[data-id="e90011"]');
    await earlier.waitFor();

    // 1. Clicking "挑刺复核" on an earlier message natively quotes THAT exact earlier message in #re-draft.
    await earlier.hover();
    const reviewBtn = earlier.locator('[data-prompt-button="review"]');
    await reviewBtn.waitFor();
    await reviewBtn.hover();

    // 2. UI consistency: identical footprint, neutral --bg-2 hover backdrop, data-tip without native title, surface tooltip.
    const uiMetrics = await page.evaluate(() => {
      const say = [...document.querySelectorAll("#super-thread .say")].at(-2);
      const nativeBtn = say.querySelector(".msg-acts > button");
      const pbBtn = say.querySelector('.msg-acts [data-prompt-button="review"]');
      const nr = nativeBtn.getBoundingClientRect();
      const pr = pbBtn.getBoundingClientRect();
      const afterBg = getComputedStyle(pbBtn, "::after").backgroundColor;
      return {
        nw: Math.round(nr.width), nh: Math.round(nr.height),
        pw: Math.round(pr.width), ph: Math.round(pr.height),
        pbHasTitle: pbBtn.hasAttribute("title"),
        pbDataTip: pbBtn.getAttribute("data-tip"),
        afterBg,
      };
    });
    assert.equal(uiMetrics.pw, uiMetrics.nw, JSON.stringify(uiMetrics));
    assert.equal(uiMetrics.ph, uiMetrics.nh, JSON.stringify(uiMetrics));
    assert.equal(uiMetrics.pbHasTitle, false, `must not set native title when data-tip is used: ${JSON.stringify(uiMetrics)}`);
    assert.equal(uiMetrics.pbDataTip, "挑刺复核");
    assert.notEqual(uiMetrics.afterBg, "rgb(17, 17, 17)", `tooltip must use surface style, not black: ${JSON.stringify(uiMetrics)}`);

    await reviewBtn.click();
    await page.locator("#re-draft:not([hidden])").waitFor();
    const reDraftText = await page.locator("#re-draft").innerText();
    assert.ok(reDraftText.includes("第一条待挑刺的历史结论"), `expected earlier message quoted, got: ${reDraftText}`);
    assert.equal(reDraftText.includes("第二条较新的无关结论"), false, `quoted wrong message: ${reDraftText}`);
    await page.locator("#re-draft button").click();

    // 3. Waiting UX: immediate spinner + elapsed timer + model meta + cancelable before first chunk, then live streaming status.
    await page.evaluate(() => {
      const orig = window.fetch.bind(window);
      window.__releaseFirst = null;
      window.__releaseEnd = null;
      window.fetch = (input, init) => {
        if (input !== "/api/prompt-preview") return orig(input, init);
        const enc = new TextEncoder();
        const stream = new ReadableStream({
          start(controller) {
            controller.enqueue(enc.encode(`event: meta\ndata: {"engine":"small-model","model":"mini-fast","fallback":false}\n\n`));
            window.__releaseFirst = () => {
              controller.enqueue(enc.encode(`event: chunk\ndata: {"delta":"首字立即到达"}\n\n`));
            };
            window.__releaseEnd = () => {
              controller.enqueue(enc.encode(`event: done\ndata: {"reply":"首字立即到达","engine":"small-model","model":"mini-fast","fallback":false}\n\n`));
              controller.close();
            };
          },
        });
        return Promise.resolve(new Response(stream, { status: 200, headers: { "Content-Type": "text/event-stream" } }));
      };
    });
    await earlier.hover();
    await earlier.locator('[data-prompt-button="plain"]').click();
    const dlg = page.locator("dialog.prompt-result-sheet[open]");
    await dlg.locator(".pb-preview-loading .pb-spin").waitFor();
    await dlg.locator(".prompt-result-meta", { hasText: "mini-fast" }).waitFor();
    const cancelBtnH = await dlg.locator('[data-preview-action="close"]').last().evaluate((el) => Math.round(el.getBoundingClientRect().height));
    assert.ok(cancelBtnH >= 32 && cancelBtnH <= 36, `expected standard sheet .btn height ~34px, got ${cancelBtnH}`);

    await page.evaluate(() => window.__releaseFirst());
    await dlg.locator(".pb-stream-status").waitFor();
    await dlg.locator(".sheet-body", { hasText: "首字立即到达" }).waitFor();
    await page.evaluate(() => window.__releaseEnd());
    await dlg.locator('[data-preview-action="copy"]').waitFor();
    await dlg.locator('[data-preview-action="close"]').first().click();
  }));

test("R5 P1-3 & P2-1: 390px auto-select status fits inside card and obeys backend active_engine/fallback_reason", { skip: !playwright }, () =>
  withPage({ width: 390, height: 844, hash: "#/auto/hooks/ext/prompt-buttons" }, async (page) => {
    await page.locator("[data-pb-prefs-card]").waitFor();
    // Case A (P1-3): Small Model ready -> select "自动优选" at 390px and assert zero horizontal clipping inside card.
    await page.evaluate(() => {
      const orig = window.fetch.bind(window);
      let mode = "";
      let readyMode = true;
      window.__setMockReady = (v) => { readyMode = v; };
      window.fetch = async (input, init) => {
        if (input === "/api/prompt-buttons") {
          const res = await orig(input, init);
          const data = await res.json();
          if (init?.method === "POST" && init?.body) {
            const b = JSON.parse(init.body);
            if (b.action === "set_prefs" && typeof b.preview_engine === "string") mode = b.preview_engine;
          }
          const provider = readyMode
            ? { id: "p-ready", name: "MiniMax", default_model: "mini-fast", models: ["mini-fast"], has_api_key: true }
            : { id: "p-nomodel", name: "EmptyProvider", default_model: "", models: [], has_api_key: true };
          const active = (mode === "auto" || mode === "small-model") && readyMode ? "small-model" : "router";
          const fallback = (mode === "auto" || mode === "small-model") && !readyMode ? "small_model_unconfigured" : "";
          data.preview_engine = mode;
          data.preview_status = {
            small_model_enabled: true,
            active_engine: active,
            fallback_reason: fallback,
            providers: [provider],
          };
          return new Response(JSON.stringify(data), { status: 200, headers: { "Content-Type": "application/json" } });
        }
        return orig(input, init);
      };
    });

    await page.locator('[data-pb-engine="auto"]').click();
    await page.locator('[data-pb-engine="auto"].on').waitFor();
    const readyBounds = await page.evaluate(() => {
      const card = document.querySelector("[data-pb-prefs-card]");
      const sub = card.querySelector(".pb-pref-sub");
      const cr = card.getBoundingClientRect();
      const children = [...sub.children].map((el) => {
        const r = el.getBoundingClientRect();
        return { tag: el.tagName, cls: el.className, text: el.textContent.trim(), width: Math.round(r.width), right: Math.round(r.right), cardRight: Math.round(cr.right), overflow: Math.round(r.right - cr.right) };
      });
      return { cardW: Math.round(cr.width), docOverflow: document.documentElement.scrollWidth - window.innerWidth, children };
    });
    assert.equal(readyBounds.docOverflow, 0, JSON.stringify(readyBounds));
    for (const c of readyBounds.children) {
      assert.ok(c.overflow <= 1, `P1-3 FAIL: element clipped past 390px card right edge: ${JSON.stringify(c)}`);
    }

    // Case B (P2-1): Provider has API key ONLY (no default_model and empty models[]) -> backend reports router + small_model_unconfigured.
    await page.evaluate(() => window.__setMockReady(false));
    await page.locator('[data-pb-engine=""]').click();
    await page.locator('[data-pb-engine=""].on').waitFor();
    await page.locator('[data-pb-engine="auto"]').click();
    await page.locator('[data-pb-engine="auto"].on').waitFor();
    const unconf = await page.evaluate(() => {
      const card = document.querySelector("[data-pb-prefs-card]");
      const sub = card.querySelector(".pb-pref-sub");
      const cr = card.getBoundingClientRect();
      return {
        text: sub.innerText.trim(),
        hasOkPill: !!sub.querySelector(".pill.ok"),
        hasGoLink: !!sub.querySelector('a[href="#/auto/hooks/ext/small-model"]'),
        maxOverflow: Math.max(0, ...[...sub.children].map((el) => Math.round(el.getBoundingClientRect().right - cr.right))),
      };
    });
    assert.equal(unconf.hasOkPill, false, `P2-1 FAIL: must not show ok pill when backend active_engine=router: ${JSON.stringify(unconf)}`);
    assert.equal(/已检测到可用小模型|小模型可用/.test(unconf.text), false, `P2-1 FAIL: misleading ready copy: ${JSON.stringify(unconf)}`);
    assert.equal(unconf.hasGoLink, true, `P2-1 FAIL: expected link to small-model config: ${JSON.stringify(unconf)}`);
    assert.ok(unconf.maxOverflow <= 1, `P1-3 FAIL: unconfigured auto status clipped at 390px: ${JSON.stringify(unconf)}`);

    // Case C (R6 P2): Provider has key + saved explicit preview_model, empty default_model & models[] ->
    // backend reports active_engine="small-model", fallback_reason="". UI MUST trust server state, not claim fallback.
    await page.evaluate(() => {
      const orig = window.fetch.bind(window);
      let mode = "";
      window.fetch = async (input, init) => {
        if (input === "/api/prompt-buttons") {
          const res = await orig(input, init);
          const data = await res.json();
          if (init?.method === "POST" && init?.body) {
            const b = JSON.parse(init.body);
            if (b.action === "set_prefs" && typeof b.preview_engine === "string") mode = b.preview_engine;
          }
          data.preview_engine = mode;
          data.preview_provider_id = "p-saved";
          data.preview_model = "explicit-saved-model";
          data.preview_status = {
            small_model_enabled: true,
            active_engine: mode === "auto" || mode === "small-model" ? "small-model" : "router",
            fallback_reason: "",
            providers: [{ id: "p-saved", name: "SavedProvider", default_model: "", models: [], has_api_key: true }],
          };
          return new Response(JSON.stringify(data), { status: 200, headers: { "Content-Type": "application/json" } });
        }
        return orig(input, init);
      };
    });
    await page.locator('[data-pb-engine=""]').click();
    await page.locator('[data-pb-engine=""].on').waitFor();
    await page.locator('[data-pb-engine="auto"]').click();
    await page.locator('[data-pb-engine="auto"].on').waitFor();
    const savedExplicit = await page.evaluate(() => {
      const sub = document.querySelector("[data-pb-prefs-card] .pb-pref-sub");
      return {
        text: sub?.innerText?.trim() || "",
        pillText: sub?.querySelector(".pill")?.textContent?.trim() || "",
        hasOkPill: !!sub?.querySelector(".pill.ok"),
        hasGoLink: !!sub?.querySelector('a[href="#/auto/hooks/ext/small-model"]'),
      };
    });
    assert.equal(savedExplicit.hasOkPill, true, `R6 P2 FAIL: expected ok pill when backend active_engine=small-model: ${JSON.stringify(savedExplicit)}`);
    assert.equal(savedExplicit.pillText, "小模型可用", `R6 P2 FAIL: pill must report ready, not fallback: ${JSON.stringify(savedExplicit)}`);
    assert.equal(savedExplicit.hasGoLink, false, `R6 P2 FAIL: must not show fallback config link when backend active_engine=small-model: ${JSON.stringify(savedExplicit)}`);
    assert.equal(/尚未配置/.test(savedExplicit.text), false, `R6 P2 FAIL: falsely reported unconfigured: ${JSON.stringify(savedExplicit)}`);

    // Case D (R7 P2): Provider model list updated to non-empty [replacement-model] and no longer contains saved-model.
    // Backend picks replacement-model; UI MUST NOT append stale saved-model as selected and must reflect replacement-model / fallback.
    await page.evaluate(() => {
      const orig = window.fetch.bind(window);
      let mode = "";
      window.fetch = async (input, init) => {
        if (input === "/api/prompt-buttons") {
          const res = await orig(input, init);
          const data = await res.json();
          if (init?.method === "POST" && init?.body) {
            const b = JSON.parse(init.body);
            if (b.action === "set_prefs" && typeof b.preview_engine === "string") mode = b.preview_engine;
          }
          data.preview_engine = mode;
          data.preview_provider_id = "p-replaced";
          data.preview_model = "saved-model";
          data.preview_status = {
            small_model_enabled: true,
            active_engine: mode === "auto" || mode === "small-model" ? "small-model" : "router",
            fallback_reason: "",
            providers: [{ id: "p-replaced", name: "ReplacedProvider", default_model: "replacement-model", models: ["replacement-model"], has_api_key: true }],
          };
          return new Response(JSON.stringify(data), { status: 200, headers: { "Content-Type": "application/json" } });
        }
        return orig(input, init);
      };
    });
    await page.locator('[data-pb-engine="small-model"]').click();
    await page.locator('[data-pb-engine="small-model"].on').waitFor();
    const staleModelView = await page.evaluate(() => {
      const card = document.querySelector("[data-pb-prefs-card]");
      const sub = card.querySelector(".pb-pref-sub");
      const cr = card.getBoundingClientRect();
      const sel = sub?.querySelector('select[data-pb-pref="preview_model"]');
      const options = sel ? [...sel.options].map((o) => o.value) : [];
      const note = sub?.querySelector(".pb-pref-note")?.textContent?.trim() || "";
      return {
        selectedValue: sel ? sel.value : null,
        options,
        note,
        maxOverflow: Math.max(0, ...[...(sub?.children || [])].map((el) => Math.round(el.getBoundingClientRect().right - cr.right))),
      };
    });
    assert.equal(staleModelView.options.includes("saved-model"), false, `R7 P2 FAIL: stale removed model must not appear as selectable option: ${JSON.stringify(staleModelView)}`);
    assert.equal(staleModelView.selectedValue, "replacement-model", `R7 P2 FAIL: UI must select effective replacement-model: ${JSON.stringify(staleModelView)}`);
    assert.ok(staleModelView.note.includes("saved-model") && staleModelView.note.includes("replacement-model"), `R7 P2 FAIL: expected fallback explanation note: ${JSON.stringify(staleModelView)}`);
    assert.ok(staleModelView.maxOverflow <= 1, `R7 P2 FAIL: stale model note clipped at 390px: ${JSON.stringify(staleModelView)}`);
  }));

test("prompt buttons settings: opening prompt library loads templates, creates new draft, and inserts cleanly across 1440/960/390", { skip: !playwright }, async () => {
  for (const vp of [
    { width: 1440, height: 900, label: "desktop-1440" },
    { width: 960, height: 900, label: "half-960" },
    { width: 390, height: 844, label: "mobile-390" },
  ]) {
    await withPage({ width: vp.width, height: vp.height, hash: "#/auto/hooks/ext/prompt-buttons" }, async (page) => {
      await page.evaluate(() => {
        const orig = window.fetch.bind(window);
        window.fetch = async (input, init) => {
          const url = typeof input === "string" ? input : input?.url || "";
          if (url.startsWith("/api/super/saved-prompts")) {
            return new Response(JSON.stringify({
              items: [{ id: "tpl-settings-1", title: "快速复盘", text: "请总结本次改动与验证结果" }],
            }), { status: 200, headers: { "Content-Type": "application/json" } });
          }
          return orig(input, init);
        };
      });
      const openBtn = page.locator("[data-pb-open-library]");
      await openBtn.waitFor({ state: "visible" });
      await openBtn.click();

      const dlg = page.locator("dialog#prompt-library[open]");
      await dlg.waitFor({ state: "visible" });
      await dlg.locator('.prompt-use[data-id="tpl-settings-1"]').waitFor({ state: "visible" });

      const loadingLeft = await dlg.locator(".prompt-empty").filter({ hasText: /正在读取|Loading/ }).count();
      assert.equal(loadingLeft, 0, `${vp.label}: prompt library must not stay stuck on loading`);

      // Verify clicking "new" opens editor without TypeError, then cancel back to list.
      await dlg.locator('[data-action="new"]').click();
      await dlg.locator("#prompt-text").waitFor({ state: "visible" });
      await dlg.locator('[data-action="cancel"]').click();
      await dlg.locator('.prompt-use[data-id="tpl-settings-1"]').waitFor({ state: "visible" });

      // Verify inserting a template populates #super-input and closes the dialog with zero overflow.
      await dlg.locator('.prompt-use[data-id="tpl-settings-1"]').click();
      await page.waitForFunction(() => !document.querySelector("dialog#prompt-library")?.open);
      const val = await page.locator("#super-input").inputValue();
      assert.equal(val, "请总结本次改动与验证结果", `${vp.label}: template must insert into #super-input`);

      const overflow = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);
      assert.ok(overflow <= 1, `${vp.label}: unexpected horizontal overflow ${overflow}px`);
    });
  }
});

test("defaults sync: no reply preset, edit uses native quote without modal on desktop & mobile, and English has zero hanzi leaks", { skip: !playwright }, async () => {
  // 1. Desktop 1440x900: selecting chat text and clicking "只改这一段" mounts native quote + prefills input with no modal.
  await withPage({ width: 1440, height: 900, hash: "#/duomu" }, async (page) => {
    const para = page.locator("#super-thread .msg.assistant:has(.chat-quote-body p)").last().locator(".chat-quote-body p").first();
    await para.waitFor();
    const expectedText = await para.evaluate((node) => {
      node.scrollIntoView({ block: "center" });
      const text = node.firstChild;
      const range = new Range();
      range.setStart(text, 0);
      range.setEnd(text, Math.min(28, text.length));
      getSelection().removeAllRanges();
      getSelection().addRange(range);
      return range.toString();
    });
    const editBtn = action(page, ".chat-quote-bar", "只改这一段");
    await editBtn.waitFor({ state: "visible" });
    await editBtn.click();

    // No parameter fill modal opens.
    assert.equal(await page.locator("dialog#prompt-library[open]").count(), 0);
    // Native quote box mounts with the selected passage.
    const qd = page.locator("#super-composer .qd:not([hidden])");
    await qd.waitFor({ state: "visible" });
    assert.match(await qd.locator(".qd-q").first().innerText(), new RegExp(expectedText.slice(0, 12).replace(/[.*+?^${}()|[\]\\]/g, "\\$&")));
    // Composer textarea is filled directly with "只改这一段" (no duplicated "> ..." markdown prefix) and focused.
    assert.equal(await page.inputValue("#super-input"), "只改这一段");
    assert.equal(await page.evaluate(() => document.activeElement?.id), "super-input");

    // Pressing Enter sends the native formatted quote + "只改这一段".
    await page.locator("#super-input").press("Enter");
    await page.waitForFunction(() => window.promptTestRequests.some((r) => r.path === "/api/super/say" && r.body?.text?.includes("只改这一段")));
    const sent = await page.evaluate(() => window.promptTestRequests.find((r) => r.path === "/api/super/say" && r.body?.text?.includes("只改这一段")).body.text);
    assert.match(sent, /^\[引用 1\] 聊天消息 /);
    assert.match(sent, /\n\n只改这一段$/);

    // File reader selection -> "只改这一段" attaches native file quote + prefills composer without modal.
    // Non-HTTPS test origin has no crypto.subtle; attach X-File-Version just like the real Hub does.
    await page.evaluate(() => {
      const orig = window.fetch.bind(window);
      window.fetch = async (input, init) => {
        const res = await orig(input, init);
        const url = typeof input === "string" ? input : input?.url || "";
        if (url.includes("/api/file") && res.ok && !res.headers.get("X-File-Version")) {
          const headers = new Headers(res.headers);
          headers.set("X-File-Version", "a1b2c3d");
          return new Response(await res.blob(), { status: res.status, headers });
        }
        return res;
      };
    });
    await page.locator("#super-thread a.fpath", { hasText: "CHANGELOG.md" }).first().click();
    await page.locator("#fv-body [data-source-line]").first().waitFor({ state: "visible" });
    await page.evaluate(() => {
      const el = document.querySelector("#fv-body [data-source-line]");
      const walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
      const t = walker.nextNode();
      const range = new Range();
      range.setStart(t, 0);
      range.setEnd(t, Math.min(20, t.length));
      getSelection().removeAllRanges();
      getSelection().addRange(range);
    });
    const fileEditBtn = page.locator('.qbar:not(.chat-quote-bar):not([hidden]) [data-prompt-button="edit"]');
    await fileEditBtn.waitFor({ state: "visible" });
    await fileEditBtn.click();
    assert.equal(await page.locator("dialog#prompt-library[open]").count(), 0);
    await page.locator("#super-composer .qd:not([hidden]) .qd-src", { hasText: "CHANGELOG.md" }).waitFor({ state: "visible" });
    assert.equal(await page.inputValue("#super-input"), "只改这一段");
  });

  // 2. Desktop pane selection -> "只改这一段" attaches native #pane-re-draft quote + prefills #input without modal.
  await withPage({ width: 1440, height: 900, hash: "#/p/w3%3Ap1" }, async (page) => {
    const msg = page.locator("#thread .msg.assistant p").first();
    await msg.waitFor();
    await selectMessage(msg);
    const editBtn = action(page, ".chat-quote-bar", "只改这一段");
    await editBtn.waitFor({ state: "visible" });
    await editBtn.click();
    assert.equal(await page.locator("dialog#prompt-library[open]").count(), 0);
    await page.locator("#pane-re-draft:not([hidden])").waitFor({ state: "visible" });
    assert.equal(await page.inputValue("#input"), "只改这一段");
  });

  // 3. Mobile 390x844: selection -> "只改这一段" mounts native quote, fills input without modal, zero overflow.
  await withPage({ width: 390, height: 844, mobile: true, hash: "#/duomu" }, async (page) => {
    const para = page.locator("#super-thread .msg.assistant:has(.chat-quote-body p)").last().locator(".chat-quote-body p").first();
    await para.waitFor();
    await selectMessage(para);
    const editBtn = action(page, ".chat-quote-bar", "只改这一段");
    await editBtn.waitFor({ state: "visible" });
    await editBtn.tap();
    assert.equal(await page.locator("dialog#prompt-library[open]").count(), 0);
    await page.locator("#super-composer .qd:not([hidden])").waitFor({ state: "visible" });
    assert.equal(await page.inputValue("#super-input"), "只改这一段");
    const overflow = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);
    assert.ok(overflow <= 1, `mobile 390px overflow after edit quote: ${overflow}px`);
  });

  // 4. English mode: zero Chinese character leaks in settings panel, Quick Finder, edit native quote, and continue/summary direct send.
  await withPage({ width: 1440, height: 900, hash: "#/auto/hooks/ext/prompt-buttons" }, async (page) => {
    await page.evaluate(() => { window.DuomuI18n.setLang("en"); });
    const mount = page.locator("#pb-panel-mount");
    await mount.locator("[data-pb-defaults-card]").waitFor();
    assert.equal(await mount.locator("[data-pb-defaults-card] [data-pb-item]").count(), 15);
    assert.equal(await mount.locator('[data-pb-item="reply"]').count(), 0);

    // Open Pro starters too so every card in settings is checked for zero Hanzi.
    await mount.locator("[data-pb-starters-fold] > summary").click();
    assert.equal(await mount.locator('[data-pb-add-starter-paused="pro-pr-summary"]').innerText(), "Add disabled");
    const settingsText = await mount.innerText();
    const hanziInSettings = settingsText.match(/[\u4e00-\u9fff]+/g) || [];
    assert.deepEqual(hanziInSettings, [], `English settings panel leaked Chinese: ${hanziInSettings.join(", ")}`);

    // Check Quick Finder (Ctrl+.) in English mode has zero Hanzi.
    await page.keyboard.press("Control+.");
    const finder = page.locator("dialog.prompt-finder-sheet");
    await finder.waitFor({ state: "visible" });
    const finderText = await finder.innerText();
    const hanziInFinder = finderText.match(/[\u4e00-\u9fff]+/g) || [];
    assert.deepEqual(hanziInFinder, [], `English quick finder leaked Chinese: ${hanziInFinder.join(", ")}`);
    await page.keyboard.press("Escape");

    // In main chat English mode: "Edit only this passage" uses native quote + English prompt; "Yes, continue" & "Summarize progress" direct-send English prompts.
    await page.evaluate(() => { location.hash = "#/duomu"; });
    const para = page.locator("#super-thread .msg.assistant:has(.chat-quote-body p)").last().locator(".chat-quote-body p").first();
    await para.waitFor();
    await selectMessage(para);
    const editEn = action(page, ".chat-quote-bar", "Edit only this passage");
    await editEn.waitFor({ state: "visible" });
    await editEn.click();
    assert.equal(await page.locator("dialog#prompt-library[open]").count(), 0);
    await page.locator("#super-composer .qd:not([hidden])").waitFor({ state: "visible" });
    assert.equal(await page.inputValue("#super-input"), "Edit only this passage");
    await page.locator("#super-composer .qd [data-q-remove]").first().click();
    await page.fill("#super-input", "");

    await action(page, "#super-composer", "Yes, continue").click();
    await page.waitForFunction(() => window.promptTestRequests.some((r) => r.path === "/api/super/say" && r.body?.text === "Yes, continue"));

    await action(page, "#super-composer", "Summarize progress").click();
    await page.waitForFunction(() => window.promptTestRequests.some((r) => r.path === "/api/super/say" && /where everything I asked for stands/.test(r.body?.text || "")));
    const sumSent = await page.evaluate(() => window.promptTestRequests.find((r) => r.path === "/api/super/say" && /where everything I asked for stands/.test(r.body?.text || "")).body.text);
    assert.equal(/[\u4e00-\u9fff]/.test(sumSent), false, `English summary prompt leaked Chinese: ${sumSent}`);
  });
});

test("R1 regressions: standalone wide file relay prefills composer, fill cancel leaves no quote chip, and English edit/starters have zero hanzi", { skip: !playwright }, async () => {
  const patchFileVersionFetch = () => {
    const orig = window.fetch.bind(window);
    window.fetch = async (input, init) => {
      const res = await orig(input, init);
      const url = typeof input === "string" ? input : input?.url || "";
      if (url.includes("/api/file") && res.ok && !res.headers.get("X-File-Version")) {
        const headers = new Headers(res.headers);
        headers.set("X-File-Version", "a1b2c3d");
        return new Response(await res.blob(), { status: res.status, headers });
      }
      return res;
    };
  };
  const selectFirstFileLine = (selector) => {
    const el = document.querySelector(selector);
    const walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
    const t = walker.nextNode();
    const range = new Range();
    range.setStart(t, 0);
    range.setEnd(t, Math.min(20, t.length));
    getSelection().removeAllRanges();
    getSelection().addRange(range);
  };

  // 1. Standalone wide file page (#/file?...) relays native file quote AND prefills target composer input with "只改这一段" / "Edit only this passage".
  await withPage({ width: 1440, height: 900, hash: "#/duomu" }, async (mainPage) => {
    const context = mainPage.context();
    await mainPage.evaluate(patchFileVersionFetch);
    await mainPage.locator("#super-composer").waitFor();
    await mainPage.locator("#super-thread a.fpath", { hasText: "CHANGELOG.md" }).first().click();
    await mainPage.locator("#fv-body [data-source-line]").first().waitFor({ state: "visible" });
    const wideHref = await mainPage.locator("#fv-wide").getAttribute("href");
    assert.ok(wideHref && wideHref.includes("from=") && wideHref.includes("feedback=collie"), `unexpected wide href: ${wideHref}`);

    // Open the standalone wide file tab in the same browser context so BroadcastChannel relays between tabs.
    const widePage = await context.newPage();
    widePage.setDefaultTimeout(8000);
    await widePage.addInitScript(demoHooks, { withHub: false });
    await widePage.goto(`http://collie-test.local/${wideHref}`);
    await widePage.evaluate(patchFileVersionFetch);
    await widePage.evaluate((h) => { location.hash = "#/duomu"; location.hash = h; }, wideHref);
    await widePage.locator("#rv-body [data-source-line]").first().waitFor({ state: "visible" });
    await widePage.evaluate(selectFirstFileLine, "#rv-body [data-source-line]");
    const wideEditBtn = widePage.locator('.qbar:not(.chat-quote-bar):not([hidden]) [data-prompt-button="edit"]');
    await wideEditBtn.waitFor({ state: "visible" });
    await wideEditBtn.click();

    // Origin tab composer must receive BOTH the native quote card (with empty .qd-note) AND "只改这一段" in #super-input.
    await mainPage.locator("#super-composer .qd:not([hidden]) .qd-it").waitFor({ state: "visible" });
    assert.equal(await mainPage.inputValue("#super-input"), "只改这一段");
    assert.equal(await mainPage.locator("#super-composer .qd .qd-note").first().inputValue(), "");

    // Repeat in English mode on standalone wide tab.
    await mainPage.locator("#super-composer .qd [data-q-remove]").first().click();
    await mainPage.fill("#super-input", "");
    await widePage.evaluate(() => { window.DuomuI18n.setLang("en"); });
    await widePage.evaluate(selectFirstFileLine, "#rv-body [data-source-line]");
    await wideEditBtn.waitFor({ state: "visible" });
    await wideEditBtn.click();
    await mainPage.locator("#super-composer .qd:not([hidden]) .qd-it").waitFor({ state: "visible" });
    assert.equal(await mainPage.inputValue("#super-input"), "Edit only this passage");
    await widePage.close();
  });

  // 2. Customized parameterized "edit" (fill mode) opens fill dialog BEFORE attaching native quote; Esc/Cancel leaves ZERO quote chips; Confirm attaches quote + filled text.
  await withPage({ width: 1440, height: 900, hash: "#/duomu" }, async (page) => {
    await page.evaluate(patchFileVersionFetch);
    // Customize "edit" via API to mode=fill with required parameter.
    await page.evaluate(async () => {
      const cfg = window.duomuPromptButtons.getConfig();
      const edit = cfg.items.find((x) => x.id === "edit");
      const res = await fetch("/api/prompt-buttons", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          action: "save",
          item: {
            ...edit,
            mode: "fill",
            prompt: "请按以下要求改写这段：{{?修改要求}}",
            fields: [{ name: "修改要求", type: "text" }],
          },
        }),
      });
      const data = await res.json();
      window.duomuPromptButtons.applyConfig(data);
    });

    // 2a. In-page file reader: open file, select paragraph, click edit → dialog opens, 0 quotes attached yet → press Escape → still 0 quotes & empty input.
    await page.locator("#super-thread a.fpath", { hasText: "CHANGELOG.md" }).first().click();
    await page.locator("#fv-body [data-source-line]").first().waitFor({ state: "visible" });
    await page.evaluate(selectFirstFileLine, "#fv-body [data-source-line]");
    const fileEdit = page.locator('.qbar:not(.chat-quote-bar):not([hidden]) [data-prompt-button="edit"]');
    await fileEdit.waitFor({ state: "visible" });
    await fileEdit.click();
    await page.locator("dialog#prompt-library[open]").waitFor({ state: "visible" });
    assert.equal(await page.locator("#super-composer .qd:not([hidden]) .qd-it").count(), 0, "quote chip must not attach before fill confirm");
    await page.keyboard.press("Escape");
    await page.locator("dialog#prompt-library[open]").waitFor({ state: "detached" });
    assert.equal(await page.locator("#super-composer .qd:not([hidden]) .qd-it").count(), 0, "canceling fill modal must leave zero quote chips");
    assert.equal(await page.inputValue("#super-input"), "");

    // Now confirm the fill modal → quote chip attaches AND filled text lands in #super-input.
    await page.evaluate(selectFirstFileLine, "#fv-body [data-source-line]");
    await fileEdit.waitFor({ state: "visible" });
    await fileEdit.click();
    await page.locator("#prompt-field-0").fill("精简成两句话");
    await page.locator('#prompt-library [data-action="insert"]').click();
    await page.locator("#super-composer .qd:not([hidden]) .qd-it").waitFor({ state: "visible" });
    assert.equal(await page.locator("#super-composer .qd:not([hidden]) .qd-it").count(), 1);
    assert.equal(await page.inputValue("#super-input"), "请按以下要求改写这段：精简成两句话");
    await page.locator("#super-composer .qd [data-q-remove]").first().click();
    await page.fill("#super-input", "");

    // 2b. Chat message selection: same guarantee — cancel leaves 0 quotes.
    const chatPara = page.locator("#super-thread .msg.assistant:has(.chat-quote-body p)").last().locator(".chat-quote-body p").first();
    await selectMessage(chatPara);
    const chatEdit = action(page, ".chat-quote-bar", "只改这一段");
    await chatEdit.waitFor({ state: "visible" });
    await chatEdit.click();
    await page.locator("dialog#prompt-library[open]").waitFor({ state: "visible" });
    assert.equal(await page.locator("#super-composer .qd:not([hidden]) .qd-it").count(), 0);
    await page.keyboard.press("Escape");
    assert.equal(await page.locator("#super-composer .qd:not([hidden]) .qd-it").count(), 0);
    assert.equal(await page.inputValue("#super-input"), "");
  });

  // 3. English mode: editing built-in Summary and adding Pro starters (enabled & disabled) have ZERO Hanzi leaks across panel, editor, and tooltips.
  await withPage({ width: 1440, height: 900, hash: "#/auto/hooks/ext/prompt-buttons" }, async (page) => {
    const hanzi = /[\u4e00-\u9fff]+/g;
    await page.evaluate(() => { window.DuomuI18n.setLang("en"); });
    const mount = page.locator("#pb-panel-mount");
    await mount.locator("[data-pb-defaults-card]").waitFor();

    // 3a. Edit built-in Summary in English mode: label, prompt, prompt_single, and entire modal must have zero Hanzi.
    await mount.locator('[data-pb-edit="summary"]').click();
    const dlg = page.locator("dialog.pb-editor-sheet[open]");
    await dlg.waitFor({ state: "visible" });
    const sumLabel = await dlg.locator("#pb-ed-label").inputValue();
    const sumPrompt = await dlg.locator("#pb-ed-prompt").inputValue();
    const sumSingle = await dlg.locator("#pb-ed-prompt-single").inputValue();
    assert.equal(sumLabel, "Summarize progress");
    assert.deepEqual(sumPrompt.match(hanzi) || [], [], `English Summary editor prompt leaked Hanzi: ${sumPrompt}`);
    assert.deepEqual(sumSingle.match(hanzi) || [], [], `English Summary editor prompt_single leaked Hanzi: ${sumSingle}`);
    assert.deepEqual((await dlg.innerText()).match(hanzi) || [], [], "English Summary editor UI leaked Hanzi");
    // Change mode to Draft and save without editing text: English UI stays zero-Hanzi, and switching back to zh restores Chinese defaults.
    await dlg.locator('[data-pb-ed-mode="draft"]').click();
    await dlg.locator("[data-pb-ed-save]").click();
    await dlg.waitFor({ state: "hidden" });
    assert.deepEqual((await mount.innerText()).match(hanzi) || [], [], "English panel leaked Hanzi after saving Summary mode");

    // 3b. Add Pro starters in English mode ("Enable now" & "Add disabled"): custom rows, snippets, titles, and editing them must have zero Hanzi.
    await mount.locator("[data-pb-starters-fold] > summary").click();
    const starterTitles = await mount.locator("[data-pb-starters-card] .pb-row-snippet").evaluateAll((els) => els.map((e) => e.getAttribute("title") || ""));
    for (const t of starterTitles) {
      assert.deepEqual(t.match(hanzi) || [], [], `English starter tooltip leaked Hanzi: ${t}`);
    }
    await mount.locator('[data-pb-add-starter="pro-pr-summary"]').click();
    await mount.locator('[data-pb-add-starter-paused="pro-repo-scout"]').click();
    await page.waitForFunction(() => document.querySelectorAll("[data-pb-custom-card] [data-pb-item]").length === 2);

    const customPanelText = await mount.locator("[data-pb-custom-card]").innerText();
    assert.deepEqual(customPanelText.match(hanzi) || [], [], `English custom buttons panel leaked Hanzi after adding starters: ${customPanelText}`);
    const customTitles = await mount.locator("[data-pb-custom-card] .pb-row-snippet").evaluateAll((els) => els.map((e) => e.getAttribute("title") || ""));
    for (const t of customTitles) {
      assert.deepEqual(t.match(hanzi) || [], [], `English added starter tooltip leaked Hanzi: ${t}`);
    }

    // Open Edit on added "Scout codebase" starter: label, prompt, and field parameter name must have zero Hanzi.
    const scoutEditBtn = mount.locator('[data-pb-custom-card] .pb-row:has-text("Scout codebase") [data-pb-edit]');
    await scoutEditBtn.click();
    await dlg.waitFor({ state: "visible" });
    const scoutLabel = await dlg.locator("#pb-ed-label").inputValue();
    const scoutPrompt = await dlg.locator("#pb-ed-prompt").inputValue();
    const scoutDlgText = await dlg.innerText();
    assert.equal(scoutLabel, "Scout codebase");
    assert.deepEqual(scoutPrompt.match(hanzi) || [], [], `English Scout starter prompt leaked Hanzi: ${scoutPrompt}`);
    assert.deepEqual(scoutDlgText.match(hanzi) || [], [], `English Scout starter editor leaked Hanzi: ${scoutDlgText}`);
    await page.keyboard.press("Escape");
  });
});

test("R2 regression: English Add disabled starter -> open Edit -> Save unchanged preserves original Chinese prompt and params", { skip: !playwright }, () =>
  withPage({ width: 1440, height: 900, hash: "#/auto/hooks/ext/prompt-buttons" }, async (page) => {
    const hanzi = /[\u4e00-\u9fff]+/g;
    await page.evaluate(() => { window.DuomuI18n.setLang("en"); });
    const mount = page.locator("#pb-panel-mount");
    await mount.locator("[data-pb-defaults-card]").waitFor();
    await mount.locator("[data-pb-starters-fold] > summary").click();

    // Add both parameterized Pro starters via "Add disabled".
    await mount.locator('[data-pb-add-starter-paused="pro-multi-translate"]').click();
    await mount.locator('[data-pb-add-starter-paused="pro-repo-scout"]').click();
    await page.waitForFunction(() => document.querySelectorAll("[data-pb-custom-card] [data-pb-item]").length === 2);

    const dlg = page.locator("dialog.pb-editor-sheet[open]");

    // 1. Open Edit on "Multi-language translate" and click Save without making any changes.
    await mount.locator('[data-pb-custom-card] .pb-row:has-text("Multi-language translate") [data-pb-edit]').click();
    await dlg.waitFor({ state: "visible" });
    assert.deepEqual((await dlg.innerText()).match(hanzi) || [], [], "EN multi-translate editor must have zero Hanzi");
    await dlg.locator("[data-pb-ed-save]").click();
    await dlg.waitFor({ state: "hidden" });

    // Inspect the exact HTTP POST save payload AND persisted config: prompt and fields must remain canonical Chinese.
    const multiSave = await page.evaluate(() => {
      const reqs = window.promptTestRequests.filter((r) => r.path === "/api/prompt-buttons" && r.body?.action === "save");
      const last = reqs[reqs.length - 1]?.body?.item;
      const stored = window.duomuPromptButtons.getConfig().items.find((it) => it.starter_id === "pro-multi-translate");
      return { last, stored };
    });
    assert.equal(multiSave.last.label, "多语种精翻");
    assert.match(multiSave.last.prompt, /\{\{\?目标语言\}\}/);
    assert.deepEqual(multiSave.last.fields.map((f) => f.name), ["目标语言"]);
    assert.deepEqual(multiSave.last.fields[0].options, ["英文", "简体中文", "日文", "韩文"]);
    assert.equal(multiSave.last.fields[0].default, "英文");
    assert.deepEqual(multiSave.stored.fields.map((f) => f.name), ["目标语言"]);
    assert.equal(multiSave.stored.enabled, false);

    // 2. Open Edit on "Scout codebase" and click Save without making any changes.
    await mount.locator('[data-pb-custom-card] .pb-row:has-text("Scout codebase") [data-pb-edit]').click();
    await dlg.waitFor({ state: "visible" });
    assert.deepEqual((await dlg.innerText()).match(hanzi) || [], [], "EN scout editor must have zero Hanzi");
    await dlg.locator("[data-pb-ed-save]").click();
    await dlg.waitFor({ state: "hidden" });

    const scoutSave = await page.evaluate(() => {
      const reqs = window.promptTestRequests.filter((r) => r.path === "/api/prompt-buttons" && r.body?.action === "save");
      const last = reqs[reqs.length - 1]?.body?.item;
      const stored = window.duomuPromptButtons.getConfig().items.find((it) => it.starter_id === "pro-repo-scout");
      return { last, stored };
    });
    assert.equal(scoutSave.last.label, "只读摸底项目");
    assert.match(scoutSave.last.prompt, /\{\{\?目标模块或问题\}\}/);
    assert.deepEqual(scoutSave.last.fields.map((f) => f.name), ["目标模块或问题"]);
    assert.deepEqual(scoutSave.stored.fields.map((f) => f.name), ["目标模块或问题"]);
    assert.equal(scoutSave.stored.enabled, false);

    // 3. Open Edit on built-in parameterized "Break down a plan" in EN and click Save unchanged.
    await mount.locator('[data-pb-edit="plan"]').click();
    await dlg.waitFor({ state: "visible" });
    assert.deepEqual((await dlg.innerText()).match(hanzi) || [], [], "EN plan editor must have zero Hanzi");
    await dlg.locator("[data-pb-ed-save]").click();
    await dlg.waitFor({ state: "hidden" });

    const planSave = await page.evaluate(() => {
      const reqs = window.promptTestRequests.filter((r) => r.path === "/api/prompt-buttons" && r.body?.action === "save");
      return reqs[reqs.length - 1]?.body?.item;
    });
    assert.equal(planSave.label, "拆方案");
    assert.match(planSave.prompt, /\{\{\?目标\}\}/);
    assert.deepEqual(planSave.fields.map((f) => f.name), ["目标", "范围或约束"]);

    // 4. Verify Go-exact omitempty 2-field pro-multi-translate payload (no optional key on wire) saves unchanged with both Chinese params intact.
    await page.evaluate(async () => {
      const res = await fetch("/api/prompt-buttons", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          action: "save",
          item: {
            id: "pb_go_multi",
            starter_id: "pro-multi-translate",
            enabled: false,
            label: "多语种精翻",
            label_en: "Multi-language translate",
            icon: "globe",
            tone: "language",
            mode: "preview",
            mounts: { dock: "none", selection: true, selection_in: ["chat", "doc", "file", "inbox"] },
            fields: [
              { name: "目标语言", type: "select", options: ["英文", "简体中文", "日文", "韩文", "法文", "德文"], default: "英文" },
              { name: "风格", type: "select", options: ["自然专业", "简明口语", "正式书面"], default: "自然专业" },
            ],
            prompt: "请将选中内容翻译为「{{?目标语言}}」（风格：{{?风格}}）：\n1. 保留代码块、命令、路径、URL、API 字段与产品专有名词原文；\n2. 只输出可直接使用的译文正文。",
          },
        }),
      });
      window.duomuPromptButtons.applyConfig(await res.json());
      location.hash = "#/duomu";
      location.hash = "#/auto/hooks/ext/prompt-buttons";
    });
    await mount.locator('[data-pb-edit="pb_go_multi"]').waitFor({ state: "visible" });
    await mount.locator('[data-pb-edit="pb_go_multi"]').click();
    await dlg.waitFor({ state: "visible" });
    assert.deepEqual((await dlg.innerText()).match(hanzi) || [], [], "EN Go-exact multi-translate editor must have zero Hanzi");
    await dlg.locator("[data-pb-ed-save]").click();
    await dlg.waitFor({ state: "hidden" });

    const goMultiSave = await page.evaluate(() => {
      const reqs = window.promptTestRequests.filter((r) => r.path === "/api/prompt-buttons" && r.body?.action === "save");
      return reqs[reqs.length - 1]?.body?.item;
    });
    assert.equal(goMultiSave.label, "多语种精翻");
    assert.match(goMultiSave.prompt, /\{\{\?目标语言\}\}.*\{\{\?风格\}\}/);
    assert.deepEqual(goMultiSave.fields.map((f) => f.name), ["目标语言", "风格"]);
    assert.deepEqual(goMultiSave.fields[0].options, ["英文", "简体中文", "日文", "韩文", "法文", "德文"]);
    assert.deepEqual(goMultiSave.fields[1].options, ["自然专业", "简明口语", "正式书面"]);
  }));

test("English edits to built-in and starter fill parameters persist across reopen, fill modal, and zh/en switches", { skip: !playwright }, () =>
  withPage({ width: 1440, height: 900, hash: "#/auto/hooks/ext/prompt-buttons" }, async (page) => {
    const hanzi = /[\u4e00-\u9fff]+/g;
    await page.evaluate(() => { window.DuomuI18n.setLang("en"); });
    const mount = page.locator("#pb-panel-mount");
    await mount.locator("[data-pb-defaults-card]").waitFor();
    const dlg = page.locator("dialog.pb-editor-sheet[open]");

    // 1. Built-in "plan": edit Goal default & uncheck Optional on Scope or constraints in EN.
    await mount.locator('[data-pb-edit="plan"]').click();
    await dlg.waitFor({ state: "visible" });
    await dlg.locator('[data-pb-param-def="0"]').fill("Audit auth flow");
    const opt1 = dlg.locator('[data-pb-param-opt="1"]');
    assert.equal(await opt1.isChecked(), true);
    await opt1.uncheck();
    await dlg.locator("[data-pb-ed-save]").click();
    await dlg.waitFor({ state: "hidden" });

    // Reopen in EN: edited default & unchecked optional must NOT be overwritten by static fields_en.
    await mount.locator('[data-pb-edit="plan"]').click();
    await dlg.waitFor({ state: "visible" });
    assert.equal(await dlg.locator('[data-pb-param-def="0"]').inputValue(), "Audit auth flow");
    assert.equal(await dlg.locator('[data-pb-param-opt="1"]').isChecked(), false);
    assert.deepEqual((await dlg.innerText()).match(hanzi) || [], [], "reopened EN plan editor must not leak Hanzi");
    await page.keyboard.press("Escape");
    await dlg.waitFor({ state: "hidden" });

    // Trigger "Break down a plan" fill modal from main chat composer in EN.
    await page.evaluate(() => { location.hash = "#/duomu"; });
    const planBtn = action(page, "#super-composer", "Break down a plan");
    await planBtn.click();
    const fillDlg = page.locator("#prompt-library[open]");
    await fillDlg.waitFor({ state: "visible" });
    assert.equal(await fillDlg.locator("#prompt-field-0").inputValue(), "Audit auth flow");
    const scopeLabel = await fillDlg.locator('label[for="prompt-field-1"]').innerText();
    assert.doesNotMatch(scopeLabel, /optional/i, "Scope or constraints must no longer be marked optional");
    assert.equal(await fillDlg.locator('[data-action="insert"]').isDisabled(), true, "confirm stays disabled while required field 2 is empty");
    await fillDlg.locator("#prompt-field-1").fill("No schema changes");
    assert.equal(await fillDlg.locator('[data-action="insert"]').isDisabled(), false);
    await page.keyboard.press("Escape");
    await fillDlg.waitFor({ state: "hidden" });
    // No wait here on purpose: leaving while the closed dialog's step back is still under way must
    // stay on the new page. web/app-overlay-navigation.js guarantees it since e5aac18bc6cf.

    // Switch to ZH and verify saved parameters carry over cleanly with Chinese field names.
    await page.evaluate(() => {
      window.DuomuI18n.setLang("zh");
      location.hash = "#/auto/hooks/ext/prompt-buttons";
    });
    await mount.locator('[data-pb-edit="plan"]').waitFor({ state: "visible" });
    await mount.locator('[data-pb-edit="plan"]').click();
    await dlg.waitFor({ state: "visible" });
    assert.equal(await dlg.locator('[data-pb-param-def="0"]').inputValue(), "Audit auth flow");
    assert.equal(await dlg.locator('[data-pb-param-opt="1"]').isChecked(), false);
    await page.keyboard.press("Escape");
    await dlg.waitFor({ state: "hidden" });

    // 2. Starter "pro-multi-translate" (Go-exact 2-field shape): edit default option & custom options in EN.
    await page.evaluate(async () => {
      window.DuomuI18n.setLang("en");
      const res = await fetch("/api/prompt-buttons", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          action: "save",
          item: {
            id: "pb_en_multi_edit",
            starter_id: "pro-multi-translate",
            enabled: true,
            label: "多语种精翻",
            label_en: "Multi-language translate",
            icon: "globe",
            tone: "language",
            mode: "preview",
            mounts: { dock: "none", selection: true, selection_in: ["chat", "doc", "file", "inbox"] },
            fields: [
              { name: "目标语言", type: "select", options: ["英文", "简体中文", "日文", "韩文", "法文", "德文"], default: "英文" },
              { name: "风格", type: "select", options: ["自然专业", "简明口语", "正式书面"], default: "自然专业" },
            ],
            prompt: "请将选中内容翻译为「{{?目标语言}}」（风格：{{?风格}}）：\n1. 保留代码块、命令、路径、URL、API 字段与产品专有名词原文；\n2. 只输出可直接使用的译文正文。",
          },
        }),
      });
      window.duomuPromptButtons.applyConfig(await res.json());
      location.hash = "#/duomu";
      location.hash = "#/auto/hooks/ext/prompt-buttons";
    });
    await mount.locator('[data-pb-edit="pb_en_multi_edit"]').waitFor({ state: "visible" });
    await mount.locator('[data-pb-edit="pb_en_multi_edit"]').click();
    await dlg.waitFor({ state: "visible" });
    await dlg.locator('[data-pb-param="Target language"] .pick').last().click();
    await page.locator('.pick-pop [role="option"]', { hasText: "Japanese" }).click();
    await dlg.locator('[data-pb-param-opt="1"]').check();
    await dlg.locator("[data-pb-ed-save]").click();
    await dlg.waitFor({ state: "hidden" });

    // Reopen in EN: default option stays Japanese and Style stays optional, with zero Hanzi.
    await mount.locator('[data-pb-edit="pb_en_multi_edit"]').click();
    await dlg.waitFor({ state: "visible" });
    assert.equal(await dlg.locator('[data-pb-param-def="0"]').inputValue(), "Japanese");
    assert.equal(await dlg.locator('[data-pb-param-opt="1"]').isChecked(), true);
    assert.deepEqual((await dlg.innerText()).match(hanzi) || [], [], "EN starter editor keeps localized options with zero Hanzi");

    // Customize select options in EN -> persists across both EN and ZH reopen.
    await dlg.locator('[data-pb-param-opts="0"]').fill("English, Spanish");
    await dlg.locator('[data-pb-param="Target language"] .pick').last().click();
    await page.locator('.pick-pop [role="option"]', { hasText: "Spanish" }).click();
    await dlg.locator("[data-pb-ed-save]").click();
    await dlg.waitFor({ state: "hidden" });

    await mount.locator('[data-pb-edit="pb_en_multi_edit"]').click();
    await dlg.waitFor({ state: "visible" });
    assert.equal(await dlg.locator('[data-pb-param-opts="0"]').inputValue(), "English, Spanish");
    assert.equal(await dlg.locator('[data-pb-param-def="0"]').inputValue(), "Spanish");
    await page.keyboard.press("Escape");
    await dlg.waitFor({ state: "hidden" });

    await page.evaluate(() => { window.DuomuI18n.setLang("zh"); });
    await mount.locator('[data-pb-edit="pb_en_multi_edit"]').click();
    await dlg.waitFor({ state: "visible" });
    assert.equal(await dlg.locator('[data-pb-param-opts="0"]').inputValue(), "English, Spanish");
    assert.equal(await dlg.locator('[data-pb-param-def="0"]').inputValue(), "Spanish");
    assert.equal(await dlg.locator('[data-pb-param-opt="1"]').isChecked(), true);
    await page.keyboard.press("Escape");
  }));
