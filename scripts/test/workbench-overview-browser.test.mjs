// The overview's figures in a real page: which day a daily figure names, one
// that has not come in yet, how big the numbers are, and narrow phones.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const HAN = /[\u4e00-\u9fff]/;
let browser;
before(async () => {
  const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  browser = await createRequire(import.meta.url)(playwright).chromium.launch({
    executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined, args: ["--no-sandbox"] });
});
after(async () => { await browser?.close(); });

const power = (value, date) => ({ label: "Power 1", value, date });
const meters = (...values) => ({ state: "ready", at: "2026-12-30T15:50:00Z",
  metrics: values.map(([value, date]) => power(value, date)) });

// The overview with cards in place of the sample ones: { module id: card }.
async function openOverview(t, cards, { lang = "zh", width = 1440, height = 900, time = "2026-12-30T23:58:00+08:00", zone = "Asia/Shanghai", hash = "#/wb/_/modules", render, modules = {} } = {}) {
  const context = await browser.newContext({ viewport: { width, height }, isMobile: width < 600, hasTouch: width < 600,
    timezoneId: zone, locale: lang === "en" ? "en-US" : "zh-CN", serviceWorkers: "block", reducedMotion: "reduce" });
  t.after(() => context.close());
  await context.clock.install({ time: new Date(time) });
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context);
  await context.addInitScript((lg) => localStorage.setItem("duomu.lang", JSON.stringify(lg)), lang);
  const page = await context.newPage();
  page.setDefaultTimeout(10_000);
  const errors = [];
  page.on("pageerror", (err) => errors.push(err.message));
  t.after(() => assert.deepEqual(errors, []));
  await page.goto("http://collie-test.local/#/duomu");
  await page.waitForFunction(() => !!document.querySelector("#v-wb")?.hidden);
  await page.evaluate(({ cards, render, modules }) => {
    window.testCards = cards;
    window.cardReads = [];
    const demo = window.fetch.bind(window);
    window.fetch = async (input, init) => {
      const url = new URL(typeof input === "string" ? input : input.url, location.href);
      const json = (body) => new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
      if (url.pathname.endsWith("/api/wb/cards")) {
        window.cardReads.push(url.search);
        if (window.testCardsDown) return new Response("{}", { status: 500 });
        return json({ cards: window.testCards, reading: window.testReading || [] });
      }
      if (render && url.pathname.endsWith("/render")) return json({ state: "ready", view: render });
      if (url.pathname.endsWith("/api/wb")) {
        const data = await (await demo(input, init)).json();
        for (const m of data.modules) if (window.testCards[m.id]?.state === "signin") m.has_token = true;
        for (const m of data.modules) Object.assign(m, modules[m.id]);
        return json(data);
      }
      return demo(input, init);
    };
  }, { cards, render, modules });
  await page.evaluate((h) => { location.hash = h; }, hash);
  return page;
}

const fig = (page, id) => page.locator(`:is([data-wb-tile="${id}"], [data-wb-shortcut="${id}"]) .wb-fig`).evaluateAll((all) => all.map((el) => {
  const shown = [...el.querySelectorAll("dt > :not(.visually-hidden)")].map((x) => x.textContent).join(" ");
  return `${shown}=${el.querySelector("dd").textContent}`;
}));

test("daily figures go by the reader's own calendar, across midnight and in both languages", async (t) => {
  const cards = { books: meters(["6.97 kWh", "2026-12-29"], ["8.32 kWh", "2026-12-28"], ["11.50 kWh", "2026-12-27"]) };
  for (const [lang, before, after] of [
    ["zh", ["Power 昨天=6.97kWh", "前天=8.32kWh", "三天前=11.5kWh"], ["Power 前天=6.97kWh", "三天前=8.32kWh", "12月27日=11.5kWh"]],
    ["en", ["Power Yesterday=6.97kWh", "2 days ago=8.32kWh", "3 days ago=11.5kWh"], ["Power 2 days ago=6.97kWh", "3 days ago=8.32kWh", "Dec 27=11.5kWh"]],
  ]) {
    const page = await openOverview(t, cards, { lang });
    await page.waitForSelector('[data-wb-tile="books"] .wb-fig');
    assert.deepEqual(await fig(page, "books"), before, lang);
    // Left open past midnight, with nothing new from the hub.
    await page.locator('[data-wb-tile="books"] .wb-tile-name').focus();
    await page.clock.runFor(4 * 60_000);
    assert.deepEqual(await fig(page, "books"), after, lang);
    assert.equal(await page.evaluate(() => !!document.activeElement.closest('[data-wb-tile="books"]')), true, "the minute's redraw keeps the focus");
  }
  // December 31 in Shanghai is still the 30th here.
  const west = await openOverview(t, cards, { zone: "America/Los_Angeles", time: "2026-12-31T08:00:00+08:00" });
  await west.waitForSelector('[data-wb-tile="books"] .wb-fig');
  assert.deepEqual((await fig(west, "books")).slice(0, 2), ["Power 昨天=6.97kWh", "前天=8.32kWh"]);
});

test("a day whose figure is late says so, a real 0 stays 0, and the figure appears by itself", async (t) => {
  const page = await openOverview(t, { books: meters(["", "2026-12-29"], ["0 kWh", "2026-12-28"], ["11.50 kWh", "2026-12-20"]) }, { time: "2026-12-30T08:00:00+08:00" });
  await page.waitForSelector('[data-wb-tile="books"] .wb-fig');
  assert.deepEqual(await fig(page, "books"), ["Power 昨天=暂无数据", "前天=0kWh", "12月20日=11.5kWh"]);
  await page.evaluate((card) => { window.testCards = { books: card }; }, meters(["6.97 kWh", "2026-12-29"], ["0 kWh", "2026-12-28"]));
  await page.clock.runFor(61_000);
  assert.deepEqual(await fig(page, "books"), ["Power 昨天=6.97kWh", "前天=0kWh"]);
});

test("an extension's own page names the days the same way", async (t) => {
  const probe = await openOverview(t, {});
  const id = await probe.locator(".wb-tile").first().getAttribute("data-wb-tile");
  const row = (value, day) => ({ kind: "metric", label: "用电 1", value, detail: "数据日期 · " + day });
  const page = await openOverview(t, {}, { hash: "#/wb/" + id,
    render: { version: 1, sections: [{ rows: [row("暂无数据", "2026-12-29"), row("8.32 kWh", "2026-12-28")] }] } });
  await page.waitForSelector(".wb-ext-figures .wb-fig");
  const read = () => page.locator(".wb-ext-figures .wb-fig").allInnerTexts().then((all) => all.map((x) => x.replace(/\s+/g, " ")));
  assert.match((await read()).join("|"), /昨天 暂无数据\|.*前天 8\.32 kWh/);
  await page.clock.runFor(4 * 60_000);
  assert.match((await read()).join("|"), /前天 暂无数据\|.*三天前 8\.32 kWh/);
});

test("numbers keep their size, weight and colour", async (t) => {
  const figures = { state: "ready", at: "2026-12-30T15:50:00Z", metrics: [
    { label: "A", value: "12" }, { label: "B", value: "3", tone: "warn" }, { label: "C", value: "4", tone: "bad" }, { label: "D", value: "5", tone: "ok" }] };
  for (const width of [1440, 390]) {
    const page = await openOverview(t, { books: figures, ledger: figures }, { width });
    await page.waitForSelector('[data-wb-tile="ledger"] .wb-fig');
    const got = await page.evaluate(() => {
      const probe = document.querySelector("#v-wb").appendChild(document.createElement("i"));
      const token = (prop, name) => { probe.style.cssText = `${prop}:var(${name})`; return getComputedStyle(probe)[prop]; };
      const read = (sel) => [...document.querySelectorAll(sel)].map((el) => {
        const cs = getComputedStyle(el);
        return [cs.fontSize, cs.fontWeight, cs.color].join(" ");
      });
      const like = (size, weight, color) => [token("font-size", size), token("font-weight", weight), token("color", color)].join(" ");
      const colors = ["--fg", "--attn", "--danger", "--fg"];
      return {
        hero: read(".wb-tile.is-hero .wb-fig dd b"), heroWant: colors.map((c) => like("--fs-title", "--fw-bold", c)),
        other: read(".wb-tile:not(.is-hero) .wb-fig dd b"), otherWant: colors.map((c) => like(innerWidth < 600 ? "--fs-body" : "--fs-lead", "--fw-bold", c)),
        shortcut: read(".wb-shortcut-card .wb-fig dd:not([data-tone]) b"), shortcutSize: like("--fs-meta", "--fw-strong", "--fg").split(" ").slice(0, 2).join(" "),
      };
    });
    assert.deepEqual(got.hero, got.heroWant, `main card at ${width}`);
    assert.deepEqual(got.other, got.otherWant, `other cards at ${width}`);
    assert.ok(got.shortcut.length && got.shortcut.every((x) => x.startsWith(got.shortcutSize + " ")), `shortcuts at ${width}: ${got.shortcut}`);
  }
});

test("a 360px phone wraps no figure and scrolls nowhere sideways, in both languages", async (t) => {
  const cards = {
    books: { ...meters(["6.97 kWh", "2026-12-29"], ["", "2026-12-28"], ["11.50 kWh", "2026-12-20"]) },
    ledger: { state: "ready", at: "2026-12-30T10:00:00Z", metrics: ["Visited", "Wanted", "Tracks", "Plans"].map((label) => ({ label, value: "0" })) },
    router: { state: "unset" },
  };
  for (const lang of ["zh", "en"]) {
    const page = await openOverview(t, cards, { lang, width: 360, height: 780 });
    await page.waitForSelector('[data-wb-tile="ledger"] .wb-fig');
    const got = await page.evaluate(() => {
      const main = document.querySelector("#wb-main");
      const lines = (el) => { const r = document.createRange(); r.selectNodeContents(el); return new Set([...r.getClientRects()].filter((x) => x.width > 1).map((x) => Math.round(x.top / 6))).size; };
      const seen = (sel) => [...main.querySelectorAll(sel)].filter((el) => el.offsetParent && !el.classList.contains("visually-hidden"));
      return {
        overflow: main.scrollWidth - main.clientWidth,
        outside: seen(".wb-fig, .wb-tile a, .wb-tile button").filter((el) => el.getBoundingClientRect().right > innerWidth).length,
        wrapped: seen(".wb-fig dt > span, .wb-fig dd b, .wb-tile-name > span, .wb-card-state > span").filter((el) => lines(el) > 1).map((el) => el.textContent),
        cut: seen(".wb-fig dt > span").filter((el) => el.scrollWidth > el.clientWidth + 1).map((el) => el.textContent),
        text: main.innerText,
      };
    });
    assert.deepEqual([got.overflow, got.outside, got.wrapped, got.cut], [0, 0, [], []], lang);
    if (lang === "en") assert.doesNotMatch(got.text, HAN);
  }
});

test("what is wrong with a card leads to where it is put right", async (t) => {
  const page = await openOverview(t, { books: { ...meters(["6.97 kWh", "2026-12-29"]), state: "signin" }, router: { state: "unset" }, ledger: { state: "failed" } });
  const card = (id) => page.locator(`[data-wb-tile="${id}"]`);
  await card("books").locator(".wb-card-state", { hasText: "密钥已失效" }).waitFor();
  assert.deepEqual(await fig(page, "books"), ["Power 昨天=6.97kWh"], "the last figures stay");

  await card("books").getByRole("button", { name: "更换密钥" }).click();
  assert.equal(await page.evaluate(() => document.activeElement.name), "token");
  await page.keyboard.type("renewed");
  await page.evaluate((card) => { window.testCards = { ...window.testCards, books: card }; }, meters(["8.10 kWh", "2026-12-29"]));
  await page.locator("#wb-edit [type=submit]").last().click();
  await card("books").locator(".wb-fig b", { hasText: "8.1" }).waitFor(); // read at once, not at the next minute
  assert.equal(await card("books").locator(".is-bad").count(), 0);
  await card("router").getByRole("button", { name: "去连接" }).click();
  assert.equal(await page.evaluate(() => document.activeElement.name), "feed");
  await page.keyboard.press("Escape");

  await page.evaluate(() => { window.testCards = { ...window.testCards, ledger: { state: "ready", at: new Date().toISOString(), metrics: [{ label: "Rows", value: "7" }] } }; });
  await card("ledger").getByRole("button", { name: "重试" }).click();
  await card("ledger").locator(".wb-fig b", { hasText: "7" }).waitFor();
});

test("when the hub does not answer, the figures stay, say so, and recover", async (t) => {
  const page = await openOverview(t, { books: { state: "ready", at: "2026-12-30T15:50:00Z", metrics: [{ label: "New", value: "7" }] }, ledger: { state: "loading" } });
  const card = (id) => page.locator(`[data-wb-tile="${id}"]`);
  await card("books").locator(".wb-card-state", { hasText: "8 分钟前更新" }).waitFor();
  await page.evaluate(() => { window.testCardsDown = true; });
  await page.clock.runFor(61_000);
  await card("books").locator(".is-bad", { hasText: "暂时连不上，数据是9 分钟前的" }).waitFor();
  assert.deepEqual(await fig(page, "books"), ["New=7"]);
  await card("ledger").locator(".is-bad", { hasText: "暂时连不上" }).waitFor(); // not loading for ever
  assert.equal(await card("ledger").locator(".spinner").count(), 0);

  await page.evaluate(() => { window.testCardsDown = false; window.cardReads.length = 0; window.testCards.ledger = { state: "ready", at: new Date().toISOString(), metrics: [{ label: "Rows", value: "3" }] }; });
  await card("ledger").getByRole("button", { name: "重试" }).click();
  await card("ledger").locator(".wb-fig b", { hasText: "3" }).waitFor();
  assert.equal(await page.locator(".wb-bento .is-bad").count(), 0);
  assert.equal(await page.evaluate(() => window.cardReads[0]), "?refresh=ledger", "a card's retry reads that card");
});

test("a card that fails tells the age of its figures, not of the last read", async (t) => {
  const old = "2026-12-19T15:50:00Z", metric = { label: "New", value: "7" };
  const page = await openOverview(t, {
    books: { state: "failed", at: "2026-12-30T15:57:00Z", metrics: [{ ...metric, at: old }] },
    ledger: { state: "signin", at: "2026-12-30T15:57:00Z", source_at: old, metrics: [metric] },
    router: { state: "failed", at: "2026-12-30T15:57:00Z", metrics: [metric] } });
  const says = (id, text) => page.locator(`[data-wb-tile="${id}"] .is-bad`, { hasText: text }).waitFor();
  await says("books", "暂时连不上，数据是11 天前的");
  await says("ledger", "密钥已失效，数据是11 天前的");
  await says("router", "暂时连不上，数据是1 分钟前的"); // the source tells no time
});

test("a hidden page asks for nothing until it shows again", async (t) => {
  const page = await openOverview(t, { books: { state: "loading" } });
  await page.waitForSelector('[data-wb-tile="books"] .spinner');
  const hide = (hidden) => page.evaluate((hidden) => {
    window.testReading = ["books"];
    Object.defineProperty(document, "hidden", { configurable: true, get: () => hidden });
    document.dispatchEvent(new Event("visibilitychange"));
  }, hidden);
  await page.clock.runFor(61_000); // the hub now says it is reading: short waits
  await hide(true);
  await page.clock.runFor(70_000);
  const before = await page.evaluate(() => window.cardReads.length);
  await page.clock.runFor(5 * 60_000);
  assert.equal(await page.evaluate(() => window.cardReads.length), before);
  await hide(false);
  await page.waitForFunction((n) => window.cardReads.length > n, before);
});

test("the memory shortcut counts the notes the memory page lists", async (t) => {
  const page = await openOverview(t, {});
  const notes = await page.evaluate(async () => (await (await fetch("/api/super/memory")).json()).files.filter((f) => f.name.startsWith("notes/")).length);
  await page.locator('[data-wb-shortcut="memory"] .wb-fig', { hasText: "笔记" }).waitFor();
  assert.equal((await fig(page, "memory"))[0], "笔记=" + notes);
});

test("the main card opens its page in one step and says when archiving failed", async (t) => {
  const page = await openOverview(t, { ledger: { state: "ready", at: "2026-12-30T15:50:00Z", metrics: [{ label: "Rows", value: "3" }] } },
    { modules: { ledger: { embed: "tab", hub_login: false, url: "https://ledger.example.com/", snap_err: "https://ledger.example.com 连接超时" } } });
  const card = page.locator('[data-wb-tile="ledger"].is-hero');
  await card.locator(".wb-fig").waitFor();
  assert.match(await card.innerText(), /存档没成功/);
  assert.doesNotMatch(await card.innerHTML(), /连接超时/);
  await page.evaluate(() => { window.open = (...args) => { window.opened = args; return {}; }; });
  await card.getByRole("button", { name: "在新标签打开" }).click();
  await page.waitForFunction(() => window.opened);
});

test("the preview writes days and missing figures as the card does", async (t) => {
  const page = await openOverview(t, { books: { state: "ready", at: "2026-12-30T15:50:00Z", metrics: [
    { label: "Power 1", value: "", date: "2026-12-29" }, { label: "Power 2", value: "0.001 kWh", date: "2026-12-28" }, { label: "Temp", value: "21.0 °C", at: "2026-12-30T10:00:00Z" }] } });
  await page.locator('[data-wb-tile="books"] [data-wb-peek]').click();
  const rows = await page.locator(".wb-peek-item").allInnerTexts();
  assert.deepEqual(rows.map((x) => x.replace(/\s+/g, " ").trim()), ["Power 昨天 暂无数据", "Power 前天 0.001 kWh", "Temp 5 小时前 21 °C"]);
});

test("electricity reading stays consistent across Today, Overview, and Module page through morning, 19:45, midnight and 02:12", async (t) => {
  const extId = "ext-11a0b2c3d4e5f60718293a4b5c6d";
  const makeView = (v1, d1 = "2027-01-01", d2 = "2026-12-31", d3 = "2026-12-30") => ({
    version: 1,
    status: "已连接 · 实时更新",
    updated_at: "2027-01-02T11:45:00Z", // UTC extension process timestamp must not override HA time_zone
    time_zone: "Asia/Singapore",
    sections: [{
      title: "能耗与传感器",
      rows: [
        { kind: "metric", reading: "daily_electricity", time_zone: "Asia/Singapore", label: "每日用电 1", value: v1, detail: "数据日期 · " + d1 },
        { kind: "metric", reading: "daily_electricity", time_zone: "Asia/Singapore", label: "每日用电 2", value: "8.32 kWh", detail: "数据日期 · " + d2 },
        { kind: "metric", reading: "daily_electricity", time_zone: "Asia/Singapore", label: "每日用电 3", value: "11.50 kWh", detail: "数据日期 · " + d3 },
      ],
    }],
  });
  const makeCard = (v1, d1 = "2027-01-01", d2 = "2026-12-31", d3 = "2026-12-30") => ({
    state: "ready",
    at: "2027-01-02T11:45:00Z",
    source_at: "2027-01-02T11:45:00Z",
    time_zone: "Asia/Singapore",
    metrics: [
      { reading: "daily_electricity", time_zone: "Asia/Singapore", label: "每日用电 1", value: v1 === "暂无数据" ? "" : v1, date: d1 },
      { reading: "daily_electricity", time_zone: "Asia/Singapore", label: "每日用电 2", value: "8.32 kWh", date: d2 },
      { reading: "daily_electricity", time_zone: "Asia/Singapore", label: "每日用电 3", value: "11.50 kWh", date: d3 },
    ],
  });
  const makeSummary = (v1, d1 = "2027-01-01", d2 = "2026-12-31") => v1 === "暂无数据"
    ? {
      text: "每日用电 1 暂无数据 · 每日用电 2 · 8.32 kWh",
      time_zone: "Asia/Singapore",
      metrics: [
        { reading: "daily_electricity", time_zone: "Asia/Singapore", label: "每日用电 1", value: "", date: d1 },
        { reading: "daily_electricity", time_zone: "Asia/Singapore", label: "每日用电 2", value: "8.32 kWh", date: d2 },
      ],
    }
    : {
      text: `每日用电 1 · ${v1}`,
      time_zone: "Asia/Singapore",
      metrics: [{ reading: "daily_electricity", time_zone: "Asia/Singapore", label: "每日用电 1", value: v1, date: d1 }],
    };

  for (const [lang, wantMorning, wantEvening, want0212] of [
    ["zh", "每日用电（昨天 暂无数据 · 前天 8.32 kWh）", "每日用电（昨天）9.42 kWh", "每日用电（前天）9.42 kWh"],
    ["en", "每日用电 (Yesterday: No data yet · 2 days ago: 8.32 kWh)", "每日用电 (Yesterday) 9.42 kWh", "每日用电 (2 days ago) 9.42 kWh"],
  ]) {
    const context = await browser.newContext({
      viewport: { width: 1440, height: 900 }, timezoneId: "Asia/Shanghai",
      locale: lang === "en" ? "en-US" : "zh-CN", serviceWorkers: "block", reducedMotion: "reduce",
    });
    t.after(() => context.close());
    await context.clock.install({ time: new Date("2027-01-02T07:30:00+08:00") });
    await context.route("**/*", (route) => route.abort());
    await installDemoRoute(context);
    await context.addInitScript((lg) => localStorage.setItem("duomu.lang", JSON.stringify(lg)), lang);
    const page = await context.newPage();
    page.setDefaultTimeout(10_000);
    const errors = [];
    page.on("pageerror", (err) => errors.push(err.message));
    t.after(() => assert.deepEqual(errors, []));
    await page.goto("http://collie-test.local/#/duomu");
    await page.waitForFunction(() => !!document.querySelector("#v-wb")?.hidden);
    await page.evaluate(({ extId, morningCard, morningView, morningSummary }) => {
      window.__ha = { card: morningCard, view: morningView, summary: morningSummary };
      const demo = window.fetch.bind(window);
      window.fetch = async (input, init) => {
        const url = new URL(typeof input === "string" ? input : input.url, location.href);
        const json = (body) => new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
        if (url.pathname.endsWith("/api/wb")) {
          const data = await (await demo(input, init)).json();
          const m = data.modules.find((x) => x.id === extId);
          if (m) { m.title = "Home Assistant"; m.sensitive = true; }
          return json(data);
        }
        if (url.pathname.endsWith("/api/wb/home-summaries") && url.searchParams.get("source") === "extension") {
          return json({ summaries: { [extId]: window.__ha.summary } });
        }
        if (url.pathname.endsWith("/api/wb/cards")) {
          return json({ cards: { [extId]: window.__ha.card }, reading: [] });
        }
        if (url.pathname.endsWith(`/${extId}/render`)) {
          return json({ state: "ready", view: window.__ha.view });
        }
        return demo(input, init);
      };
    }, { extId, morningCard: makeCard("暂无数据"), morningView: makeView("暂无数据"), morningSummary: makeSummary("暂无数据") });

    // 1. 07:30 morning on Today: pending Yesterday is visible alongside 2 days ago
    await page.evaluate(() => { location.hash = "#/wb"; });
    const todayRow = page.locator(".wb-agenda-glance .wb-agenda-reading.is-module-summary", { hasText: "Home Assistant" });
    await todayRow.locator(":scope > :last-child", { hasText: wantMorning }).waitFor();
    assert.doesNotMatch(await todayRow.innerText(), /每日用电 1/);

    // 2. 19:45 evening real reading arrives -> Today updates to 9.42 kWh (Yesterday)
    await page.evaluate(({ card, view, summary }) => {
      window.__ha = { card, view, summary };
    }, { card: makeCard("9.42 kWh"), view: makeView("9.42 kWh"), summary: makeSummary("9.42 kWh") });
    await page.clock.setSystemTime(new Date("2027-01-02T19:45:00+08:00"));
    await page.clock.runFor(31_000);
    await todayRow.locator(":scope > :last-child", { hasText: wantEvening }).waitFor();
    assert.doesNotMatch(await todayRow.innerText(), /1\s+9\.42/);

    // 3. Cross midnight live while Today stays open (23:59:30 -> 00:00:30, then 02:12):
    // Today flips from 昨天 -> 前天 (Yesterday -> 2 days ago) with no server change.
    await page.clock.setSystemTime(new Date("2027-01-02T23:59:30+08:00"));
    await page.clock.runFor(61_000);
    await todayRow.locator(":scope > :last-child", { hasText: want0212 }).waitFor();
    await page.clock.setSystemTime(new Date("2027-01-03T02:12:00+08:00"));
    await page.clock.runFor(61_000);
    await todayRow.locator(":scope > :last-child", { hasText: want0212 }).waitFor();

    // 4. Overview card and Preview at 02:12 SGT match all three days (前天, 三天前, 四天前 — never a date)
    await page.evaluate(() => { location.hash = "#/wb/_/modules"; });
    await page.waitForSelector(`[data-wb-tile="${extId}"] .wb-fig`);
    const cardFigs = await fig(page, extId);
    assert.deepEqual(cardFigs, lang === "en"
      ? ["每日用电 2 days ago=9.42kWh", "3 days ago=8.32kWh", "4 days ago=11.5kWh"]
      : ["每日用电 前天=9.42kWh", "三天前=8.32kWh", "四天前=11.5kWh"]);
    await page.locator(`[data-wb-tile="${extId}"] [data-wb-peek]`).click();
    const peekRows = (await page.locator(".wb-peek-item").allInnerTexts()).map((x) => x.replace(/\s+/g, " ").trim());
    assert.deepEqual(peekRows, lang === "en"
      ? ["每日用电 2 days ago 9.42 kWh", "每日用电 3 days ago 8.32 kWh", "每日用电 4 days ago 11.5 kWh"]
      : ["每日用电 前天 9.42 kWh", "每日用电 三天前 8.32 kWh", "每日用电 四天前 11.5 kWh"]);
    await page.clock.setSystemTime(new Date("2027-01-03T23:59:30+08:00"));
    await page.clock.runFor(61_000);
    await page.waitForFunction(({ id, want }) => {
      const tile = document.querySelector(`[data-wb-tile="${id}"] .wb-fig`);
      return tile && tile.textContent.includes(want);
    }, { id: extId, want: lang === "en" ? "3 days ago" : "三天前" });

    // 5. Module page at 02:12 SGT matches all three days (never a date)
    await page.clock.setSystemTime(new Date("2027-01-03T02:12:00+08:00"));
    await page.evaluate((id) => { location.hash = "#/wb/" + id; }, extId);
    await page.waitForSelector(".wb-ext-figures .wb-fig");
    const extAll = (await page.locator(".wb-ext-figures .wb-fig").allInnerTexts()).map((x) => x.replace(/\s+/g, " ").trim());
    assert.match(extAll[0], lang === "en" ? /每日用电.*2 days ago.*9\.42\s*kWh/ : /每日用电.*前天.*9\.42\s*kWh/);
    assert.match(extAll[1], lang === "en" ? /3 days ago.*8\.32\s*kWh/ : /三天前.*8\.32\s*kWh/);
    assert.match(extAll[2], lang === "en" ? /4 days ago.*11\.5\s*kWh/ : /四天前.*11\.5\s*kWh/);
    assert.doesNotMatch(extAll.join(" "), /Dec 30|12月30日|2026/);
  }
});

test("electricity follows explicit source time_zone across UTC/LA browser zones, handles missing time_zone and daily 千瓦时 sub-meter", async (t) => {
  const extId = "ext-11a0b2c3d4e5f60718293a4b5c6d";
  const cases = [
    {
      name: "LA browser + UTC extension timestamp at Singapore 07:30 morning placeholder",
      time: "2027-01-03T07:30:00+08:00",
      card: {
        state: "ready", at: "2027-01-02T23:30:00Z", source_at: "2027-01-02T23:30:00Z", time_zone: "Asia/Singapore",
        metrics: [
          { reading: "daily_electricity", time_zone: "Asia/Singapore", label: "每日用电 1", value: "", date: "2027-01-02" },
          { reading: "daily_electricity", time_zone: "Asia/Singapore", label: "每日用电 2", value: "3.14 kWh", date: "2027-01-01" },
          { reading: "daily_electricity", time_zone: "Asia/Singapore", label: "每日用电 3", value: "8.32 kWh", date: "2026-12-31" },
        ],
      },
      view: {
        version: 1, status: "已连接 · 实时更新", updated_at: "2027-01-02T23:30:00Z", time_zone: "Asia/Singapore",
        sections: [{ title: "能耗与传感器", rows: [
          { kind: "metric", reading: "daily_electricity", time_zone: "Asia/Singapore", label: "每日用电 1", value: "暂无数据", detail: "数据日期 · 2027-01-02" },
          { kind: "metric", reading: "daily_electricity", time_zone: "Asia/Singapore", label: "每日用电 2", value: "3.14 kWh", detail: "数据日期 · 2027-01-01" },
          { kind: "metric", reading: "daily_electricity", time_zone: "Asia/Singapore", label: "每日用电 3", value: "8.32 kWh", detail: "数据日期 · 2026-12-31" },
        ] }],
      },
      summary: {
        text: "每日用电 1 暂无数据 · 每日用电 2 · 3.14 kWh", time_zone: "Asia/Singapore",
        metrics: [
          { reading: "daily_electricity", time_zone: "Asia/Singapore", label: "每日用电 1", value: "", date: "2027-01-02" },
          { reading: "daily_electricity", time_zone: "Asia/Singapore", label: "每日用电 2", value: "3.14 kWh", date: "2027-01-01" },
        ],
      },
      wantToday: { zh: "每日用电（昨天 暂无数据 · 前天 3.14 kWh）", en: "每日用电 (Yesterday: No data yet · 2 days ago: 3.14 kWh)" },
      wantCard: {
        zh: ["每日用电 昨天=暂无数据", "前天=3.14kWh", "三天前=8.32kWh"],
        en: ["每日用电 Yesterday=No data yet", "2 days ago=3.14kWh", "3 days ago=8.32kWh"],
      },
      wantPeek: {
        zh: ["每日用电 昨天 暂无数据", "每日用电 前天 3.14 kWh", "每日用电 三天前 8.32 kWh"],
        en: ["每日用电 Yesterday No data yet", "每日用电 2 days ago 3.14 kWh", "每日用电 3 days ago 8.32 kWh"],
      },
      wantExt: {
        zh: /昨天 暂无数据.*前天 3\.14 kWh.*三天前 8\.32 kWh/,
        en: /Yesterday No data yet.*2 days ago 3\.14 kWh.*3 days ago 8\.32 kWh/,
      },
      checkMidnight: true,
    },
    {
      name: "4+ days old daily sub-meter in 千瓦时 never shows a calendar date",
      time: "2027-01-06T09:00:00+08:00",
      card: {
        state: "ready", at: "2027-01-06T01:00:00Z", source_at: "2027-01-06T01:00:00Z", time_zone: "Asia/Singapore",
        metrics: [
          { reading: "daily_electricity", time_zone: "Asia/Singapore", label: "分表 1", value: "4.25 千瓦时", date: "2027-01-02" },
          { reading: "daily_electricity", time_zone: "Asia/Singapore", label: "分表 2", value: "3.14 千瓦时", date: "2027-01-01" },
          { reading: "daily_electricity", time_zone: "Asia/Singapore", label: "分表 3", value: "8.32 千瓦时", date: "2026-12-31" },
        ],
      },
      view: {
        version: 1, status: "已连接 · 实时更新", updated_at: "2027-01-06T01:00:00Z", time_zone: "Asia/Singapore",
        sections: [{ title: "能耗与传感器", rows: [
          { kind: "metric", reading: "daily_electricity", time_zone: "Asia/Singapore", label: "分表 1", value: "4.25 千瓦时", detail: "数据日期 · 2027-01-02" },
          { kind: "metric", reading: "daily_electricity", time_zone: "Asia/Singapore", label: "分表 2", value: "3.14 千瓦时", detail: "数据日期 · 2027-01-01" },
          { kind: "metric", reading: "daily_electricity", time_zone: "Asia/Singapore", label: "分表 3", value: "8.32 千瓦时", detail: "数据日期 · 2026-12-31" },
        ] }],
      },
      summary: {
        text: "分表 1 · 4.25 千瓦时", time_zone: "Asia/Singapore",
        metrics: [{ reading: "daily_electricity", time_zone: "Asia/Singapore", label: "分表 1", value: "4.25 千瓦时", date: "2027-01-02" }],
      },
      wantToday: { zh: "分表（四天前）4.25 千瓦时", en: "分表 (4 days ago) 4.25 千瓦时" },
      wantCard: {
        zh: ["分表 四天前=4.25千瓦时", "五天前=3.14千瓦时", "六天前=8.32千瓦时"],
        en: ["分表 4 days ago=4.25千瓦时", "5 days ago=3.14千瓦时", "6 days ago=8.32千瓦时"],
      },
      wantPeek: {
        zh: ["分表 四天前 4.25 千瓦时", "分表 五天前 3.14 千瓦时", "分表 六天前 8.32 千瓦时"],
        en: ["分表 4 days ago 4.25 千瓦时", "分表 5 days ago 3.14 千瓦时", "分表 6 days ago 8.32 千瓦时"],
      },
      wantExt: {
        zh: /四天前 4\.25 千瓦时.*五天前 3\.14 千瓦时.*六天前 8\.32 千瓦时/,
        en: /4 days ago 4\.25 千瓦时.*5 days ago 3\.14 千瓦时.*6 days ago 8\.32 千瓦时/,
      },
    },
    {
      name: "missing source time_zone never guesses Today or shows a calendar date",
      time: "2027-01-03T07:30:00+08:00",
      card: {
        state: "ready", at: "2027-01-02T23:30:00Z", source_at: "2027-01-02T23:30:00Z",
        metrics: [
          { reading: "daily_electricity", label: "每日用电 1", value: "", date: "2027-01-02" },
          { reading: "daily_electricity", label: "每日用电 2", value: "3.14 kWh", date: "2027-01-01" },
          { reading: "daily_electricity", label: "每日用电 3", value: "8.32 kWh", date: "2026-12-31" },
        ],
      },
      view: {
        version: 1, status: "已连接 · 实时更新", updated_at: "2027-01-02T23:30:00Z",
        sections: [{ title: "能耗与传感器", rows: [
          { kind: "metric", reading: "daily_electricity", label: "每日用电 1", value: "暂无数据", detail: "数据日期 · 2027-01-02" },
          { kind: "metric", reading: "daily_electricity", label: "每日用电 2", value: "3.14 kWh", detail: "数据日期 · 2027-01-01" },
          { kind: "metric", reading: "daily_electricity", label: "每日用电 3", value: "8.32 kWh", detail: "数据日期 · 2026-12-31" },
        ] }],
      },
      summary: {
        text: "每日用电 1 暂无数据 · 每日用电 2 · 3.14 kWh",
        metrics: [
          { reading: "daily_electricity", label: "每日用电 1", value: "", date: "2027-01-02" },
          { reading: "daily_electricity", label: "每日用电 2", value: "3.14 kWh", date: "2027-01-01" },
        ],
      },
      wantToday: { zh: "每日用电 1 暂无数据 · 每日用电 2 · 3.14 kWh", en: "每日用电 1 No data yet · 每日用电 2 · 3.14 kWh" },
      wantCard: {
        zh: ["每日用电 1=暂无数据", "每日用电 2=3.14kWh", "每日用电 3=8.32kWh"],
        en: ["每日用电 1=No data yet", "每日用电 2=3.14kWh", "每日用电 3=8.32kWh"],
      },
      wantPeek: {
        zh: ["每日用电 1 暂无数据", "每日用电 2 3.14 kWh", "每日用电 3 8.32 kWh"],
        en: ["每日用电 1 No data yet", "每日用电 2 3.14 kWh", "每日用电 3 8.32 kWh"],
      },
      wantExt: {
        zh: /每日用电 1 暂无数据.*每日用电 2 3\.14 kWh.*每日用电 3 8\.32 kWh/,
        en: /每日用电 1 No data yet.*每日用电 2 3\.14 kWh.*每日用电 3 8\.32 kWh/,
      },
    },
  ];
  for (const tc of cases) {
    for (const lang of ["zh", "en"]) {
      const context = await browser.newContext({
        viewport: { width: 1440, height: 900 }, timezoneId: "America/Los_Angeles",
        locale: lang === "en" ? "en-US" : "zh-CN", serviceWorkers: "block", reducedMotion: "reduce",
      });
      t.after(() => context.close());
      await context.clock.install({ time: new Date(tc.time) });
      await context.route("**/*", (route) => route.abort());
      await installDemoRoute(context);
      await context.addInitScript((lg) => localStorage.setItem("duomu.lang", JSON.stringify(lg)), lang);
      const page = await context.newPage();
      page.setDefaultTimeout(10_000);
      await page.goto("http://collie-test.local/#/duomu");
      await page.waitForFunction(() => !!document.querySelector("#v-wb")?.hidden);
      await page.evaluate(({ extId, card, view, summary }) => {
        const demo = window.fetch.bind(window);
        window.fetch = async (input, init) => {
          const url = new URL(typeof input === "string" ? input : input.url, location.href);
          const json = (body) => new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
          if (url.pathname.endsWith("/api/wb")) {
            const data = await (await demo(input, init)).json();
            const m = data.modules.find((x) => x.id === extId);
            if (m) { m.title = "Home Assistant"; m.sensitive = true; }
            return json(data);
          }
          if (url.pathname.endsWith("/api/wb/home-summaries") && url.searchParams.get("source") === "extension") {
            return json({ summaries: { [extId]: summary } });
          }
          if (url.pathname.endsWith("/api/wb/cards")) {
            return json({ cards: { [extId]: card }, reading: [] });
          }
          if (url.pathname.endsWith(`/${extId}/render`)) {
            return json({ state: "ready", view });
          }
          return demo(input, init);
        };
      }, { extId, card: tc.card, view: tc.view, summary: tc.summary });

      // 1. Today
      await page.evaluate(() => { location.hash = "#/wb"; });
      const todayRow = page.locator(".wb-agenda-glance .wb-agenda-reading.is-module-summary", { hasText: "Home Assistant" });
      await todayRow.locator(":scope > :last-child", { hasText: tc.wantToday[lang] }).waitFor();
      assert.doesNotMatch(await todayRow.innerText(), /1月2日|Jan 2|12月31日|Dec 31|今天 暂无数据|Today: No data yet/);
      if (tc.checkMidnight) {
        // Crossing Singapore midnight while Today stays open in Los Angeles (LA is still 08:00 same day).
        await page.clock.setSystemTime(new Date("2027-01-03T23:59:30+08:00"));
        await page.clock.runFor(61_000);
        const wantNext = lang === "en"
          ? "每日用电 (2 days ago: No data yet · 3 days ago: 3.14 kWh)"
          : "每日用电（前天 暂无数据 · 三天前 3.14 kWh）";
        await todayRow.locator(":scope > :last-child", { hasText: wantNext }).waitFor();
        await page.clock.setSystemTime(new Date(tc.time));
      }

      // 2. Overview + 3. Preview
      await page.evaluate(() => { location.hash = "#/wb/_/modules"; });
      await page.waitForSelector(`[data-wb-tile="${extId}"] .wb-fig`);
      assert.deepEqual(await fig(page, extId), tc.wantCard[lang], `${tc.name} ${lang} card`);
      await page.locator(`[data-wb-tile="${extId}"] [data-wb-peek]`).click();
      const peekRows = (await page.locator(".wb-peek-item").allInnerTexts()).map((x) => x.replace(/\s+/g, " ").trim());
      assert.deepEqual(peekRows, tc.wantPeek[lang], `${tc.name} ${lang} peek`);

      // 4. Module page
      await page.evaluate((id) => { location.hash = "#/wb/" + id; }, extId);
      await page.waitForSelector(".wb-ext-figures .wb-fig");
      const extText = (await page.locator(".wb-ext-figures .wb-fig").allInnerTexts()).map((x) => x.replace(/\s+/g, " ").trim()).join(" | ");
      assert.doesNotMatch(extText, /1月2日|Jan 2|1月1日|Jan 1|12月31日|Dec 31|今天 暂无数据|Today No data yet/);
      assert.match(extText, tc.wantExt[lang], `${tc.name} ${lang} ext: ${extText}`);
      await context.close();
    }
  }
});

test("every non-electricity demo module keeps exact main wording on Today, Overview and Preview", async (t) => {
  for (const [lang, want] of [
    ["zh", {
      today: [
        "岛屿的形状 3 / 5 本",
        "本周累计 4.5 h",
        "完成度 68% · 1 待评审",
        "发布核对清单 已就绪",
        "灵感速记 5 条便签 · 近 7 天新增",
        "本周打卡 4 / 5 天",
        "账本 共 12 条记录 · 2 项近期续费",
      ],
      tiles: [
        ["ext-11a0b2c3d4e5f60718293a4b5c6d", "阅读书单", "在读 3 本 本月读完 3 / 5 本周 5.5 小时"],
        ["ext-22b1c3d4e5f60718293a4b5c6d7e", "项目里程碑", "完成度 68 % 待评审 1"],
        ["books", "灵感速记", "本周新增 7 待整理 3"],
        ["router", "路由代理", "还没连接数据"],
        ["ext-33c2d4e5f60718293a4b5c6d7e8f", "运动打卡", "本周打卡 4 / 5 本周累计 18.4 km"],
        ["ledger", "账本", "本月支出 2,340 元 预算剩余 41 %"],
      ],
      peek: ["岛屿的形状", "第 4 章 · 进度 64%", "3 / 5 本", "写给树的信", "待读", "本周累计", "4.5 h"],
    }],
    ["en", {
      today: [
        "The Shape of Islands 3 / 5 books",
        "This week 4.5 h",
        "Completion 68% · 1 review",
        "Release checklist Ready",
        "Quick Notes 5 notes · 2 archived this week",
        "Check-ins 4 / 5 days",
        "Ledger 12 entries · 2 renewals due",
      ],
      tiles: [
        ["ext-11a0b2c3d4e5f60718293a4b5c6d", "Reading List", "Reading 3 books Finished 3 / 5 This week 5.5 hr"],
        ["ext-22b1c3d4e5f60718293a4b5c6d7e", "Milestones", "Done 68 % In review 1"],
        ["books", "Quick Notes", "New this week 7 To sort 3"],
        ["router", "Router Proxy", "Not connected"],
        ["ext-33c2d4e5f60718293a4b5c6d7e8f", "Workout Log", "Check-ins 4 / 5 This week 18.4 km"],
        ["ledger", "Ledger", "Spent 320 USD Left 41 %"],
      ],
      peek: ["The Shape of Islands", "Ch. 4 · 64% read", "3 / 5 books", "Letters to Trees", "Up next", "This week", "4.5 h"],
    }],
  ]) {
    const context = await browser.newContext({
      viewport: { width: 1440, height: 900 }, timezoneId: "Asia/Shanghai",
      locale: lang === "en" ? "en-US" : "zh-CN", serviceWorkers: "block", reducedMotion: "reduce",
    });
    t.after(() => context.close());
    await context.route("**/*", (route) => route.abort());
    await installDemoRoute(context);
    await context.addInitScript((lg) => localStorage.setItem("duomu.lang", JSON.stringify(lg)), lang);
    const page = await context.newPage();
    page.setDefaultTimeout(10_000);
    await page.goto("http://collie-test.local/#/wb");
    const glance = page.locator(".wb-agenda-glance");
    await glance.locator(".wb-agenda-reading", { hasText: "68%" }).waitFor();
    const glanceText = (await glance.innerText()).replace(/\s+/g, " ");
    for (const piece of want.today) {
      assert.ok(glanceText.includes(piece), `${lang} Today missing "${piece}" in: ${glanceText}`);
    }
    assert.doesNotMatch(glanceText, /68 %/, `${lang}: must not insert space into 68%`);

    // Overview and Preview for every non-electricity demo module stay identical to main.
    await page.evaluate(() => { location.hash = "#/wb/_/modules"; });
    await page.locator('[data-wb-tile="ext-11a0b2c3d4e5f60718293a4b5c6d"] .wb-fig').first().waitFor();
    for (const [id, name, figures] of want.tiles) {
      const tileText = (await page.locator(`[data-wb-tile="${id}"]`).innerText()).replace(/\s+/g, " ");
      assert.ok(tileText.includes(name) && tileText.includes(figures), `${lang} Overview ${id} got: ${tileText}`);
    }
    await page.locator('[data-wb-tile="ext-11a0b2c3d4e5f60718293a4b5c6d"] [data-wb-peek]').click();
    const peekText = (await page.locator(".wb-peek-panel").innerText()).replace(/\s+/g, " ");
    for (const piece of want.peek) {
      assert.ok(peekText.includes(piece), `${lang} Preview missing "${piece}" in: ${peekText}`);
    }
    await context.close();
  }
});

for (const [width, height] of [[768, 1000], [360, 780], [390, 844], [1440, 900]]) test(`names, figures and buttons keep clear of each other and of the picture at ${width}`, async (t) => {
  const at = "2026-12-30T11:00:00Z";
  const long = (n) => ({ state: "ready", at, metrics: Array.from({ length: n }, (_, i) => ({ label: "Meter " + i, value: "-99999.99 kWh" })) });
  const plain = (n) => ({ state: "ready", at, metrics: Array.from({ length: n }, (_, i) => ({ label: "Reading " + i, value: `${20 + i}.5 °C` })) });
  const sets = [{ books: plain(6), ledger: { ...long(4), state: "signin" }, router: { state: "unset" } },
    { books: { ...long(5), state: "signin" }, ledger: plain(2), router: { ...plain(3), state: "failed" } },
    { books: plain(2), ledger: plain(1), router: { state: "unset" } }];
  const modules = { books: { title: "Home Assistant" }, ledger: { title: "模型网关用量统计" }, router: { title: "Router Proxy 路由代理" } };
  for (const lang of ["zh", "en"]) for (const cards of sets) {
    const page = await openOverview(t, cards, { lang, width, height, modules });
    await page.waitForSelector('[data-wb-tile="ledger"] .wb-fig');
    const bad = await page.evaluate(() => {
      const seen = (el) => !!el && getComputedStyle(el).display !== "none" && el.getClientRects().length > 0;
      const out = [];
      for (const tile of document.querySelectorAll(".wb-tile")) {
        const id = tile.dataset.wbTile, box = tile.getBoundingClientRect();
        const parts = [...tile.querySelectorAll(".wb-tile-name, .wb-card-state > span:not(.spinner), .wb-card-act, .wb-tile-snap, .wb-sticker-btn, .wb-fig dd, .wb-tile-art")].filter(seen)
          .map((el) => { const r = document.createRange(); r.selectNodeContents(el); const own = el.getBoundingClientRect(); const b = el.matches(".wb-fig dd") ? r.getBoundingClientRect() : own; return { is: el.getAttribute("class") || el.tagName, x: b.left, y: b.top, r: b.right, b: b.bottom }; });
        for (const p of parts) if (p.r > box.right || p.b > box.bottom + 1) out.push(`${id}: ${p.is} leaves the card`);
        parts.forEach((p, i) => parts.slice(i + 1).forEach((q) => {
          if (Math.min(p.r, q.r) - Math.max(p.x, q.x) > 1 && Math.min(p.b, q.b) - Math.max(p.y, q.y) > 1) out.push(`${id}: ${p.is} over ${q.is}`);
        }));
        const name = tile.querySelector(".wb-tile-name > span:last-child");
        if (name.scrollWidth > name.clientWidth) out.push(`${id}: name ${name.clientWidth}px of ${name.scrollWidth}`);
        const problem = tile.querySelector(".is-bad > span");
        if (problem && problem.scrollWidth > problem.clientWidth + 1) out.push(`${id}: cut "${problem.textContent}"`);
      }
      return out;
    });
    assert.deepEqual(bad, [], lang);
    await page.context().close();
  }
});

for (const width of [768, 820, 900]) test(`the sample cards show names, states and shortcuts in full at ${width}`, async (t) => {
  for (const lang of ["zh", "en"]) {
    const context = await browser.newContext({ viewport: { width, height: 1000 }, locale: lang === "en" ? "en-US" : "zh-CN", serviceWorkers: "block", reducedMotion: "reduce" });
    t.after(() => context.close());
    await context.route("**/*", (route) => route.abort());
    await installDemoRoute(context);
    await context.addInitScript((lg) => localStorage.setItem("duomu.lang", JSON.stringify(lg)), lang);
    const page = await context.newPage();
    await page.goto("http://collie-test.local/#/wb/_/modules");
    await page.locator('[data-wb-shortcut="machines"] .wb-fig').first().waitFor();
    const bad = await page.evaluate(() => {
      const out = [...document.querySelectorAll(".wb-tile-name > span:last-child, .wb-tile .wb-card-state > span, .wb-shortcut-title")]
        .filter((el) => el.scrollWidth > el.clientWidth).map((el) => `cut "${el.textContent}"`);
      for (const card of document.querySelectorAll(".wb-shortcut-card")) {
        const texts = [...card.querySelectorAll(".wb-shortcut-title, .wb-fig dt > :not(.visually-hidden), .wb-fig dd > *")].map((el) => {
          const range = document.createRange();
          range.selectNodeContents(el);
          return { text: el.textContent, box: range.getBoundingClientRect() };
        });
        texts.forEach((a, i) => texts.slice(i + 1).forEach((b) => {
          const beside = Math.min(a.box.bottom, b.box.bottom) - Math.max(a.box.top, b.box.top) > 1;
          if (beside && Math.max(a.box.left, b.box.left) - Math.min(a.box.right, b.box.right) < 2) out.push(`"${a.text}" runs into "${b.text}"`);
        }));
      }
      return out;
    });
    assert.deepEqual(bad, [], lang);
  }
});
