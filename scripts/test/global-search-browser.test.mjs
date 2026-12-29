import assert from "node:assert/strict";
import { mkdir } from "node:fs/promises";
import { createRequire } from "node:module";
import { join } from "node:path";
import { after, before, test } from "node:test";
import { fileURLToPath } from "node:url";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const evidence = process.env.DUOMU_SEARCH_EVIDENCE;
const origin = "http://collie-test.local";
const archivedQuery = "边界用例";
const pane = "w4:p1";
const paneHash = "#/p/" + encodeURIComponent(pane);
let browser;

before(async () => {
  assert.ok(playwright, "Run scripts/check.sh to provision Chromium");
  browser = await createRequire(import.meta.url)(playwright).chromium.launch({
    executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined,
  });
});
after(async () => { await browser?.close(); });

async function withSearch({ hash = "#/collie", width = 1440, theme = "light", locale = "zh-CN", worker = false }, run) {
  const mobile = width === 390;
  const context = await browser.newContext({
    viewport: { width, height: mobile ? 844 : 900 },
    deviceScaleFactor: 2, isMobile: mobile, hasTouch: mobile, locale,
    reducedMotion: "reduce", serviceWorkers: "block",
  });
  const errors = [];
  try {
    await context.route("**/*", route => route.abort());
    await installDemoRoute(context);
    await context.route(origin + "/img/*", async route => {
      const pathname = new URL(route.request().url()).pathname;
      const asset = new URL("../../docs" + pathname, import.meta.url);
      await route.fulfill({ path: fileURLToPath(asset) });
    });
    await context.addInitScript(theme => {
      localStorage.setItem("duomu.theme", JSON.stringify(theme));
    }, theme);
    const page = await context.newPage();
    page.setDefaultTimeout(5000);
    page.on("pageerror", error => errors.push(error.message));
    page.on("console", message => { if (message.type() === "error") errors.push(message.text()); });
    await page.goto(origin + (worker ? "/?worker-preview&clean" : "/?clean") + hash);
    await page.locator("#app").waitFor();
    await page.waitForFunction(() => document.querySelector("#detail [data-current-search]"));
    assert.equal(await page.locator("html").getAttribute("data-theme"), theme);
    await run(page);
    assert.deepEqual(errors, []);
  } finally {
    await context.close();
  }
}

const input = page => page.locator("#super-search-input");
const hits = page => page.locator("#super-search-list [role=option]");
const preview = page => page.locator("#tr-body [data-tr-target]");
const expectText = (page, selector, content) => page.locator(selector).getByText(content, { exact: true }).waitFor();
async function photo(page, filename) {
  if (!evidence) return;
  await mkdir(evidence, { recursive: true });
  await page.screenshot({ path: join(evidence, filename), animations: "disabled" });
}

test("cross-session history hit loads the archived transcript preview", () => withSearch({ worker: true }, async page => {
  await page.keyboard.press("Control+Shift+F");
  await input(page).fill(archivedQuery);
  await hits(page).first().waitFor();
  await preview(page).getByText("已补齐订单分页的边界用例，回归通过。").waitFor();
  await photo(page, "1440-light-archived.png");
  await page.keyboard.press("Escape");
  await page.keyboard.press("Control+Shift+F");
  assert.equal(await input(page).inputValue(), archivedQuery);
  await page.keyboard.press("Escape");
  await page.locator("#side-search-fulltext").click();
  assert.equal(await input(page).inputValue(), archivedQuery);
}));

test("empty search across all scopes shows recent content or tailored empty state without hit badges", () => withSearch({ worker: true }, async page => {
  await page.keyboard.press("Control+k");
  await hits(page).first().waitFor();

  // Main tab ("对话与任务"): reuses a single unified "最近" .group-label and interleaves
  // active tasks, chat messages, and archived tasks strictly by descending timestamp;
  // meta count empty, preview step denominator hidden (while arrows remain), no "命中原文" badge in preview.
  const groups = page.locator("#super-search-list .group-label");
  await groups.first().waitFor();
  assert.deepEqual(await groups.allInnerTexts(), ["最近"]);
  assert.equal(await page.locator("#super-search-meta").textContent(), "");
  await preview(page).waitFor();
  assert.equal(await page.locator("#tr-step-pos").isVisible(), false);
  assert.equal(await page.locator("#tr-next").isVisible(), true);
  assert.equal(await preview(page).locator(".tr-turn-hit-pill").count(), 0);
  assert.equal(await hits(page).filter({ hasText: "larkx-" }).count(), 0, "external/Feishu workers stay out of main-chat recent tasks");
  assert.ok(await hits(page).filter({ hasText: "会话" }).count() >= 3, "recent main chat messages are visible");
  assert.ok(await hits(page).filter({ hasText: "任务" }).count() >= 2, "recent tasks are visible");
  const archived = hits(page).filter({ hasText: "任务" }).filter({ hasText: "已归档" });
  assert.equal(await archived.count(), 1);
  // Verify tasks and chat messages are truly interleaved by timestamp (not tasks hardcoded before chat):
  // e111 (1m) -> fix-flaky-test (2m) -> e110 (2.5m) -> e109 (5.5m) -> release-notes (6m) ...
  const browseKeys = await hits(page).evaluateAll((els) => els.map((el) =>
    el.classList.contains("is-chat") ? "chat:" + el.dataset.hitId
      : "task:" + (el.querySelector(".ss-who")?.textContent?.trim() || "")));
  assert.equal(browseKeys[0], "chat:e111", `newest item must be chat e111, got ${JSON.stringify(browseKeys.slice(0, 6))}`);
  assert.equal(browseKeys[1], "task:修复订单分页", `2nd item must be task fix-flaky-test, got ${JSON.stringify(browseKeys.slice(0, 6))}`);
  assert.equal(browseKeys[2], "chat:e110", `3rd item must be chat e110, got ${JSON.stringify(browseKeys.slice(0, 6))}`);
  const releaseIdx = browseKeys.indexOf("task:整理 v1.4 发布说明");
  const e109Idx = browseKeys.indexOf("chat:e109");
  const e106Idx = browseKeys.indexOf("chat:e106");
  assert.ok(e109Idx > 2 && releaseIdx > e109Idx && e106Idx > releaseIdx,
    `release-notes (6m) must interleave between e109 (5.5m) and e106 (6.5m): ${JSON.stringify(browseKeys.slice(0, 8))}`);
  // Task rows also display status + timestamp metadata with full-time tooltip.
  const firstTaskWhen = await hits(page).nth(1).locator(".ss-when").textContent();
  assert.match(firstTaskWhen || "", /^重试中 · /);
  assert.ok(await hits(page).nth(1).locator(".ss-when").getAttribute("title"), "task row should expose fullTime tooltip");

  // Live language switch updates group header, type badges, and task status labels immediately.
  await page.evaluate(() => DuomuI18n.setLang("en"));
  assert.deepEqual(await groups.allTextContents(), ["Recent"]);
  assert.match(await hits(page).nth(0).innerText(), /Chat/);
  assert.match(await hits(page).nth(1).innerText(), /Task/);
  assert.match(await hits(page).nth(1).locator(".ss-when").textContent() || "", /^Retrying · /);
  await page.evaluate(() => DuomuI18n.setLang("zh"));
  assert.deepEqual(await groups.allTextContents(), ["最近"]);
  assert.match(await hits(page).nth(1).locator(".ss-when").textContent() || "", /^重试中 · /);

  // Loading older browse entries appends monotonically without duplicating the "最近" heading.
  const browseMore = page.locator("[data-search-more]");
  await browseMore.waitFor();
  assert.equal(await browseMore.textContent(), "加载更早的记录");
  const countBeforeMore = await hits(page).count();
  await browseMore.click();
  await page.waitForFunction((prev) => document.querySelectorAll("#super-search-list [role=option]").length > prev, countBeforeMore);
  assert.equal(await groups.count(), 1, "appending older browse page must keep a single Recent heading");
  // Verify full-time tooltips across all loaded rows are non-increasing (zero cross-page time reversal).
  const browseFullTimes = await hits(page).evaluateAll((els) =>
    els.map((el) => el.querySelector(".ss-when")?.getAttribute("title") || "").filter(Boolean));
  for (let i = 1; i < browseFullTimes.length; i++) {
    assert.ok(browseFullTimes[i - 1] >= browseFullTimes[i],
      `browse cross-page time reversal at ${i}: ${browseFullTimes[i - 1]} < ${browseFullTimes[i]}`);
  }

  // Keyboard navigation steps smoothly across interleaved chat & task rows.
  await input(page).focus();
  await input(page).press("ArrowDown");
  assert.equal(await hits(page).nth(1).getAttribute("aria-selected"), "true");
  await input(page).press("ArrowDown");
  assert.equal(await hits(page).nth(2).getAttribute("aria-selected"), "true");
  await input(page).press("ArrowUp");
  assert.equal(await hits(page).nth(1).getAttribute("aria-selected"), "true");

  // Pure status filter ("进行中"): sends empty text query (q=&task_q=), hides match count,
  // preview denominator, and hit badge, and does not return chat messages.
  await page.evaluate(() => {
    const origFetch = window.fetch.bind(window);
    window.__duomuStatusFilterURLs = [];
    window.fetch = (url, opts) => {
      const u = new URL(url, location.href);
      if (u.pathname === "/api/super/search") window.__duomuStatusFilterURLs.push(u.search);
      return origFetch(url, opts);
    };
  });
  await input(page).fill("进行中");
  // Rows already in the page show before the hub is asked.
  await page.waitForFunction(() => window.__duomuStatusFilterURLs.length > 0);
  await hits(page).first().waitFor();
  assert.equal(await page.locator("#super-search-meta").textContent(), "");
  assert.equal(await page.locator("#tr-step-pos").isVisible(), false);
  assert.equal(await preview(page).locator(".tr-turn-hit-pill").count(), 0);
  assert.equal(await page.locator("#super-search-list .ss-item.is-chat").count(), 0);
  const statusParams = await page.evaluate(() => window.__duomuStatusFilterURLs.at(-1));
  assert.ok(statusParams?.includes("q=&") && statusParams?.includes("task_q="), `expected empty q with task_q: ${statusParams}`);

  // Mixed status + keyword query ("进行中 分页"): keeps full q for chat/bookmarks and sends task_q=分页 for tasks,
  // matching only the active task (1 hit) without widening chat hits to e109/e107/e101.
  await input(page).fill("进行中 分页");
  await page.waitForFunction(() => (document.querySelector("#super-search-meta")?.textContent || "").includes("1 条"));
  assert.equal(await hits(page).count(), 1);
  assert.match(await hits(page).first().innerText(), /修复订单分页/);
  assert.equal(await page.locator("#super-search-list .ss-item.is-chat").count(), 0);
  const mixedParams = new URLSearchParams(await page.evaluate(() => window.__duomuStatusFilterURLs.at(-1)));
  assert.equal(mixedParams.get("q"), "进行中 分页");
  assert.equal(mixedParams.get("task_q"), "分页");
  await preview(page).locator(".tr-turn-hit-pill").waitFor();
  assert.equal(await page.locator("#tr-step-pos").isVisible(), true);
  assert.equal(await page.locator("#tr-step-pos").textContent(), "1 / 1");

  // Plain keyword query ("分页") restores full 6 hits interleaved strictly by timestamp:
  // fix-flaky-test (2m) -> e109 (5.5m) -> e107 (8m) -> e101 (15m) -> codex-1 (30m) -> verify-pagination (20h),
  // match count, preview step denominator, and "命中原文" badge, and removes browse group headers.
  await input(page).fill("分页");
  await page.waitForFunction(() => (document.querySelector("#super-search-meta")?.textContent || "").includes("6 条"));
  assert.equal(await groups.count(), 0);
  assert.equal(await hits(page).count(), 6);
  const plainOrder = await hits(page).evaluateAll((els) => els.map((el) =>
    el.classList.contains("is-chat") ? "chat:" + el.dataset.hitId
      : "task:" + (el.querySelector(".ss-who")?.textContent?.trim() || "")));
  assert.deepEqual(plainOrder, [
    "task:修复订单分页",
    "chat:e109",
    "chat:e107",
    "chat:e101",
    "task:修复 /orders 分页的边界问题",
    "task:补齐订单分页回归用例",
  ]);
  const plainParams = new URLSearchParams(await page.evaluate(() => window.__duomuStatusFilterURLs.at(-1)));
  assert.equal(plainParams.get("q"), "分页");
  assert.equal(plainParams.has("task_q"), false);
  await preview(page).locator(".tr-turn-hit-pill").waitFor();
  assert.equal(await page.locator("#tr-step-pos").isVisible(), true);
  assert.match(await page.locator("#tr-step-pos").textContent(), /^\d+ \/ \d+$/);

  // No-results state omits the redundant generic magnifying-glass icon.
  await input(page).fill("zzzz-no-such-match-9999");
  await page.locator(".search-empty").getByText("没有匹配结果").waitFor();
  assert.equal(await page.locator(".search-empty svg").count(), 0);

  // Clear back to empty and switch to Agent sessions ("Agent 会话").
  await page.locator("#super-search-clear").click();
  await groups.first().waitFor();
  await page.locator('[data-search-scope="all"]').click();
  await hits(page).first().waitFor();
  assert.deepEqual(await groups.allInnerTexts(), ["最近"]);
  assert.equal(await page.locator("#super-search-meta").textContent(), "");
  await preview(page).waitFor();
  assert.equal(await page.locator("#tr-step-pos").isVisible(), false);
  assert.equal(await preview(page).locator(".tr-turn-hit-pill").count(), 0);
  const moreBtn = page.locator("[data-search-more]");
  if (await moreBtn.isVisible()) {
    assert.equal(await moreBtn.textContent(), "加载更早的记录");
  }

  // Switch to Bookmarks ("书签") when no bookmarks exist: tailored empty state with bookmark icon, no "没有匹配结果" or "0 条".
  await page.locator('[data-search-scope="bookmarks"]').click();
  await page.locator(".search-empty").getByText("还没有书签").waitFor();
  assert.equal(await page.locator(".search-empty svg").count(), 1);
  assert.equal(await page.locator("#super-search-meta").textContent(), "");
  assert.equal(await page.locator(".search-empty").getByText("没有匹配结果").count(), 0);

  // Close, save a bookmark on e109 (contains both "在跑" and "分页"), reopen Bookmarks tab:
  // shows "全部书签" group without counts or hit badge.
  await page.keyboard.press("Escape");
  const e109Msg = page.locator('#super-thread .msg:has(.msg-acts [data-bm-entry="e109"])');
  await e109Msg.hover();
  await e109Msg.locator('.msg-acts [data-bm-entry="e109"]').click();
  await page.keyboard.press("Control+k");
  await page.locator('[data-search-scope="bookmarks"]').click();
  await hits(page).first().waitFor();
  assert.deepEqual(await groups.allInnerTexts(), ["全部书签"]);
  assert.equal(await page.locator("#super-search-meta").textContent(), "");
  await preview(page).waitFor();
  assert.equal(await page.locator("#tr-step-pos").isVisible(), false);
  assert.equal(await preview(page).locator(".tr-turn-hit-pill").count(), 0);

  // Main tab empty browse also interleaves saved bookmarks by descending timestamp under the single "最近" heading.
  await page.locator('[data-search-scope="main"]').click();
  await hits(page).first().waitFor();
  assert.deepEqual(await groups.allTextContents(), ["最近"]);
  assert.equal(await hits(page).first().evaluate((el) => el.classList.contains("is-bm")), true,
    "newly saved bookmark must appear at top of empty main browse by timestamp");
  assert.ok(await page.locator("#super-search-list .ss-item.is-task").count() > 0);
  assert.ok(await page.locator("#super-search-list .ss-item.is-chat").count() > 0);

  // Pure bookmark filter ("is:bookmark") in main tab hides match count, preview denominator, and hit badge.
  await input(page).fill("is:bookmark");
  await hits(page).first().waitFor();
  assert.equal(await page.locator("#super-search-meta").textContent(), "");
  assert.equal(await page.locator("#tr-step-pos").isVisible(), false);
  assert.equal(await preview(page).locator(".tr-turn-hit-pill").count(), 0);

  // Mixed status + keyword query ("在跑 分页") retains matching bookmarks and AND-matched chat (e109 only),
  // whereas pure status filter ("在跑") returns only matching tasks (no bookmarks, no chat).
  await input(page).fill("在跑");
  await hits(page).first().waitFor();
  assert.equal(await page.locator("#super-search-list .ss-item.is-bm").count(), 0);
  assert.equal(await page.locator("#super-search-list .ss-item.is-chat").count(), 0);
  await input(page).fill("在跑 分页");
  await page.locator("#super-search-list .ss-item.is-bm").waitFor();
  assert.equal(await hits(page).filter({ hasText: "修复订单分页" }).count(), 1);
  const mixedChatIds = await page.locator("#super-search-list .ss-item.is-chat").evaluateAll((els) => els.map((el) => el.dataset.hitId));
  assert.deepEqual(mixedChatIds, ["e109"]);
}));

test("live open pane with done status stays out of archived tasks label", () => withSearch({}, async page => {
  await page.keyboard.press("Control+k");
  await hits(page).first().waitFor();
  const groups = page.locator("#super-search-list .group-label");
  await groups.first().waitFor();
  assert.deepEqual(await groups.allInnerTexts(), ["最近"]);
  const releaseNotes = hits(page).filter({ hasText: "整理 v1.4 发布说明" });
  await releaseNotes.waitFor();
  assert.match(await releaseNotes.innerText(), /会话打开中/);
  assert.equal(await hits(page).filter({ hasText: "任务" }).filter({ hasText: "已归档" }).count(), 0);
}));

test("current-session empty search browses all roles before and after filtering", () => withSearch({ hash: paneHash }, async page => {
  await page.keyboard.press("Control+f");
  assert.equal(await input(page).inputValue(), "");
  await hits(page).filter({ hasText: "migrations/" }).first().waitFor();
  assert.equal(await page.locator("#super-search-meta").textContent(), "");
  await preview(page).waitFor();
  assert.equal(await page.locator("#tr-step-pos").isVisible(), false);
  assert.equal(await preview(page).locator(".tr-turn-hit-pill").count(), 0);
  const all = await hits(page).count();
  await page.locator("[data-search-role=tool]").click();
  await hits(page).filter({ hasText: "工具 · Bash" }).first().waitFor();
  assert.equal(await page.locator("#super-search-meta").textContent(), "");
  assert.equal(await page.locator("#tr-step-pos").isVisible(), false);
  assert.equal(await preview(page).locator(".tr-turn-hit-pill").count(), 0);
  const tools = await hits(page).count();
  assert.ok(tools > 0 && tools < all);
  await page.locator('[data-search-role=""]').click();
  await page.waitForFunction(count => document.querySelectorAll("#super-search-list [role=option]").length === count, all);
  await preview(page).waitFor();
  await photo(page, "1440-light-current-empty.png");
}));

test("an open preview updates text, accessible labels and titles in both languages", () => withSearch({
  hash: paneHash, width: 390, theme: "dark",
}, async page => {
  await page.keyboard.press("Control+f");
  await hits(page).first().waitFor();
  await photo(page, "390-dark-current-empty.png");
  await input(page).fill("migrate");
  await hits(page).first().tap();
  await preview(page).waitFor();
  await expectText(page, "#tr-copy-btn", "复制摘录");
  await page.evaluate(() => DuomuI18n.setLang("en"));
  await expectText(page, "#tr-copy-btn", "Copy excerpt");
  await expectText(page, "#tr-quote-btn", "Quote");
  await expectText(page, "#tr-locate-btn", "Locate in session");
  await expectText(page, "#tr-raw-toggle", "View raw");
  for (const [id, label] of [["tr-back", "Back to results"], ["tr-prev", "Previous match"], ["tr-next", "Next match"]]) {
    assert.equal(await page.locator("#" + id).getAttribute("aria-label"), label);
    assert.equal(await page.locator("#" + id).getAttribute("title"), label);
  }
  await photo(page, "390-dark-preview-en.png");
  await page.evaluate(() => DuomuI18n.setLang("zh"));
  await expectText(page, "#tr-copy-btn", "复制摘录");
  await expectText(page, "#tr-raw-toggle", "查看原文");
  assert.equal(await page.locator("#tr-back").getAttribute("aria-label"), "返回结果");
  await photo(page, "390-dark-preview-zh.png");
}));

test("Enter jumps to the refreshed offset after a context generation conflict", () => withSearch({
  hash: paneHash, width: 960, theme: "dark",
}, async page => {
  await page.evaluate(() => {
    const fetchDemo = window.fetch.bind(window);
    const hit = { role: "tool", tool_name: "Bash", turn: 2, snippet: "migrations", loc: { at: 100, part: 0 } };
    let relocated = false;
    window.fetch = (url, options) => {
      if (new URL(url, location.href).pathname !== "/api/panes/w4%3Ap1/transcript/search") return fetchDemo(url, options);
      const body = JSON.parse(options.body);
      if (!body.around) {
        const current = relocated ? { ...hit, loc: { at: 200, part: 0 } } : hit;
        return Promise.resolve(Response.json({ hits: [current], total: 1, generation: relocated ? "fresh" : "old" }));
      }
      if (body.generation === "old") {
        relocated = true;
        return Promise.resolve(Response.json({ error: "generation changed" }, { status: 409 }));
      }
      return fetchDemo(url, options);
    };
  });
  await page.keyboard.press("Control+f");
  await input(page).fill("migrations");
  await preview(page).getByText("ls migrations | wc -l").waitFor();
  assert.equal(await preview(page).locator(".tr-tool-box").evaluate(el => getComputedStyle(el).borderTopWidth), "0px");
  await photo(page, "960-dark-relocated.png");
  await input(page).press("Enter");
  await page.locator('#thread [data-loc-at="200"].flash').waitFor();
  assert.equal(await page.locator('#thread [data-loc-at="100"].flash').count(), 0);
}));

// Hold every answer to one endpoint until the test lets it go.
const holdAnswers = (page, path) => page.evaluate((path) => {
  const fetchNow = window.fetch.bind(window);
  window.__asked = [];
  window.fetch = async (url, opts) => {
    const { pathname, searchParams } = new URL(url, location.href);
    if (pathname !== path) return fetchNow(url, opts);
    window.__asked.push(searchParams.get("q"));
    await new Promise((resolve) => { window.__answer = resolve; });
    return fetchNow(url, opts);
  };
}, path);
// Type each text in one task and count the rows shown after each.
const rowsWhileTyping = (page, texts) => page.evaluate((texts) => texts.map((text) => {
  const box = document.querySelector("#super-search-input");
  box.value = text;
  box.dispatchEvent(new Event("input", { bubbles: true }));
  return document.querySelectorAll("#super-search-list [role=option]").length;
}), texts);

test("typing shows matches at once, asks the hub once and keeps the chosen row", () => withSearch({}, async page => {
  await holdAnswers(page, "/api/super/search");
  await page.locator("#super-search-btn").click();
  await page.waitForFunction(() => window.__asked.length === 1); // the empty box lists recent items
  const counts = await rowsWhileTyping(page, ["分", "分页", "分页测"]);
  assert.ok(counts.every((n) => n > 1), `rows before the hub answers: ${counts}`);
  await page.waitForFunction(() => window.__asked.length > 1);
  assert.deepEqual(await page.evaluate(() => window.__asked.slice(1)), ["分页测"]);

  await input(page).press("ArrowDown");
  const chosen = () => page.locator("#super-search-list [role=option].active .ss-lead").textContent();
  const before = await chosen();
  await page.evaluate(() => window.__answer());
  await page.waitForFunction(() => document.querySelector("#super-search-meta").textContent);
  assert.equal(await chosen(), before, "the hub's answer keeps the chosen row");
  assert.equal(await page.evaluate(() => window.__asked.length), 2);
}));

test("session search keeps rows that still match and remembers answers it has seen", () => withSearch({ worker: true }, async page => {
  await page.locator("#super-search-btn").click();
  await page.locator('[data-search-scope="all"]').click();
  await hits(page).first().waitFor();
  await input(page).fill("分页");
  await page.waitForFunction(() => document.querySelector("#super-search-meta").textContent);
  const answered = await hits(page).count();
  assert.ok(answered > 0);
  await holdAnswers(page, "/api/search/sessions");
  const [none, again] = await rowsWhileTyping(page, ["zzzz-no-such-match", "分页"]);
  assert.equal(none, 0, "rows that no longer match are gone");
  assert.equal(again, answered, "the earlier answer is back while the computers are asked");
}));

// Search the sessions for "分页", then return a longer text some of those rows match.
async function answeredSessions(page) {
  await page.locator("#super-search-btn").click();
  await page.locator('[data-search-scope="all"]').click();
  await hits(page).first().waitFor();
  await input(page).fill("分页");
  await page.waitForFunction(() => document.querySelector("#super-search-meta").textContent);
  return hits(page).first().locator(".ts-hit-snip").evaluate((el) => {
    const text = el.textContent, at = text.indexOf("分页");
    return text.slice(at - (at > 0 ? 1 : 0), at + 3).trim();
  });
}
// Click in the page and count the rows in the same task.
const rowsAfterClick = (page, selector) => page.evaluate((selector) => {
  document.querySelector(selector).click();
  return document.querySelectorAll("#super-search-list [role=option]").length;
}, selector);

test("another scope or filter never starts from the rows of the last one", () => withSearch({ worker: true }, async page => {
  await page.locator("#super-search-btn").click();
  await input(page).fill("分页");
  await page.waitForFunction(() => document.querySelector("#super-search-meta").textContent);
  assert.ok(await hits(page).count() > 0);
  await holdAnswers(page, "/api/search/sessions");
  assert.equal(await rowsAfterClick(page, '[data-search-scope="all"]'), 0, "main-chat rows are not sessions");
  await page.waitForFunction(() => window.__answer);
  await page.evaluate(() => window.__answer());
  await page.waitForFunction(() => document.querySelector("#super-search-meta").textContent);
  const everyone = await hits(page).count();
  assert.ok(everyone > 0);

  assert.equal(await rowsAfterClick(page, '[data-search-role="assistant"]'), 0, "rows of other roles are gone");
  assert.equal(await rowsAfterClick(page, '[data-search-role=""]'), everyone, "an answer to the very same search is back at once");
}));

test("a search that fails or is cancelled leaves no unconfirmed rows", () => withSearch({ worker: true }, async page => {
  const longer = await answeredSessions(page);
  await page.evaluate(() => {
    const fetchNow = window.fetch.bind(window);
    window.fetch = async (url, opts) => {
      if (new URL(url, location.href).pathname !== "/api/search/sessions" || !window.__fail) return fetchNow(url, opts);
      if (window.__fail === "offline") throw new TypeError("Failed to fetch");
      if (window.__fail === "never") return new Promise((_, reject) => opts.signal.addEventListener("abort", () => reject(opts.signal.reason)));
      return new Response(JSON.stringify({ error: "no answer" }), { status: window.__fail, headers: { "Content-Type": "application/json" } });
    };
  });
  const typeAndFail = async (fail) => {
    await page.evaluate(() => { window.__fail = 0; });
    await input(page).fill("分页");
    await page.waitForFunction(() => document.querySelector("#super-search-meta").textContent);
    await page.evaluate((fail) => { window.__fail = fail; }, fail);
    const [shown] = await rowsWhileTyping(page, [longer]);
    assert.ok(shown > 0, `matching rows show while waiting (${longer})`);
  };
  for (const fail of [503, 429, "offline"]) {
    await typeAndFail(fail);
    await page.locator(".search-empty [data-search-refresh]").waitFor();
    assert.equal(await hits(page).count(), 0, `no rows beside the error: ${fail}`);
    assert.equal(await preview(page).count(), 0);
  }
  await typeAndFail("never");
  await page.locator("[data-search-cancel]").click();
  assert.equal(await hits(page).count(), 0, "no rows after cancelling");
}));

test("bookmarks answer while typing, with no searching state in between", () => withSearch({}, async page => {
  await page.locator("#super-search-btn").click();
  await page.locator('[data-search-scope="bookmarks"]').click();
  const text = await page.evaluate(() => {
    const box = document.querySelector("#super-search-input");
    box.value = "zzzz-no-such-bookmark";
    box.dispatchEvent(new Event("input", { bubbles: true }));
    return document.querySelector(".search-empty").textContent.trim();
  });
  assert.equal(text, await page.evaluate(() => DuomuI18n.t("search.noResults")));
}));
