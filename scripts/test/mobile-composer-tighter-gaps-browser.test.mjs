// The main chat's input card on phones and unfolded foldables: three rows, nothing spare
// between them. Every control keeps its size and place and takes its own taps.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { appStarted, installDemoRoute, measureOneSettled } from "./activity-log-browser-harness.mjs";
import { measureTouchHit } from "./touch-hit-helper.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const THREE_LINES = "第一行内容\n第二行内容\n第三行内容";
const TIGHT = { card: 118, dock: 44, text: 28, bar: 44 };
const PHONES = [[346, 723], [360, 750], [390, 844], [412, 915]];
const FOLDS = [[712, 790], [790, 712]];
const SCREENS = [...PHONES, ...FOLDS];
const TAP_MIN = 43.5; // 44px less rounding
let browser;

before(async () => {
  assert.ok(playwright, "Run scripts/check.sh to provision Chromium");
  browser = await createRequire(import.meta.url)(playwright).chromium.launch({
    executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined,
  });
});
after(async () => { await browser?.close(); });

async function withChat({ size: [width, height], lang = "zh", theme = "light", text = "normal", touch = true, hash = "#/duomu" }, run) {
  const context = await browser.newContext({
    viewport: { width, height }, isMobile: touch, hasTouch: touch, deviceScaleFactor: 2,
    locale: lang === "en" ? "en-US" : "zh-CN", colorScheme: theme, reducedMotion: "reduce", serviceWorkers: "block",
  });
  const errors = [];
  try {
    await context.route("**/*", (route) => route.abort());
    await installDemoRoute(context);
    await context.addInitScript((look) => {
      for (const [key, value] of Object.entries(look)) localStorage.setItem(`duomu.${key}`, JSON.stringify(value));
    }, { lang, theme, text });
    const page = await context.newPage();
    page.setDefaultTimeout(8000);
    page.on("pageerror", (err) => errors.push(err.message));
    await page.goto("http://collie-test.local/?clean" + hash);
    await appStarted(page);
    await page.locator(`${hash === "#/duomu" ? "#super-composer" : "#composer"} .prompt-buttons-dock [data-prompt-button]`).first().waitFor();
    await run(page, `${width}px ${lang} ${theme} ${text}`);
    assert.deepEqual(errors, []);
  } finally {
    await context.close();
  }
}

// Row heights, plus what a finger gets: the reach of each control, the points inside a
// visible box that belong to something else, and pairs of controls whose reach overlaps.
const readCard = (page, form = "#super-composer") => measureOneSettled(page, `${form} .cbox`, `(card, measureSrc) => {
  const reachOf = eval("(" + measureSrc + ")");
  const box = (el) => el.getBoundingClientRect();
  const high = (el) => el?.checkVisibility() ? Math.round(box(el).height * 10) / 10 : 0;
  const text = card.querySelector("textarea"), chips = card.querySelector(".cbar > .chips");
  const nameOf = (el) => el.getAttribute("aria-label") || el.innerText.trim() || el.className;
  const controls = [...card.querySelectorAll("button")].filter((el) => {
    if (!el.checkVisibility()) return false;
    // A chip scrolled past the edge of its row is not there to be tapped.
    return !chips.contains(el) || box(el).right <= box(chips).right + .5;
  });
  const stolen = [], reach = [];
  for (const el of controls) {
    const face = el.querySelector(":scope > .send-circle") || el, r = box(face), hit = reachOf(el);
    reach.push({ name: nameOf(el), high: high(face), hitH: hit.hitH, wide: hit.w, hitW: hit.hitW, inBar: !!el.closest(".prompt-buttons-dock, .cbar") });
    for (const fy of [.1, .5, .9]) for (const fx of [.15, .5, .85]) {
      const got = document.elementFromPoint(r.left + r.width * fx, r.top + r.height * fy);
      if (got !== el && !el.contains(got)) stolen.push(nameOf(el) + " → " + (got && (nameOf(got) || got.tagName)));
    }
  }
  const lines = box(text);
  for (const y of [lines.top + 1, lines.top + lines.height / 2, lines.bottom - 1]) for (let x = lines.left + 20; x < lines.right - 20; x += 24) {
    const got = document.elementFromPoint(x, y);
    if (got !== text) stolen.push("text → " + (got && (nameOf(got) || got.tagName)));
  }
  const areas = controls.map((el) => {
    const r = box(el), after = getComputedStyle(el, "::after"), own = after.position === "absolute" && after.content !== "none";
    const w = Math.max(r.width, own ? parseFloat(after.width) || 0 : 0), h = Math.max(r.height, own ? parseFloat(after.height) || 0 : 0);
    const x = r.left + r.width / 2, y = r.top + r.height / 2;
    return { name: nameOf(el), l: x - w / 2, r: x + w / 2, t: y - h / 2, b: y + h / 2 };
  });
  const overlaps = areas.flatMap((a, i) => areas.slice(i + 1).filter((b) =>
    Math.min(a.r, b.r) - Math.max(a.l, b.l) > .5 && Math.min(a.b, b.b) - Math.max(a.t, b.t) > .5).map((b) => a.name + " × " + b.name));
  const dock = card.querySelector(".prompt-buttons-dock"), bar = card.querySelector(".cbar");
  const rows = [...card.children].filter((el) => el.checkVisibility() && getComputedStyle(el).position !== "absolute").map(box);
  const style = getComputedStyle(text), under = getComputedStyle(card.querySelector(".composer-link-preview"));
  return {
    card: high(card), dock: high(dock), text: high(text), bar: high(bar), stolen, reach, overlaps,
    rowsApart: rows.every((r, i) => !i || r.top >= rows[i - 1].bottom - .5),
    wider: card.scrollWidth - card.clientWidth,
    cut: text.value ? text.scrollHeight - text.clientHeight : 0,
    lineFits: text.clientHeight - parseFloat(style.paddingTop) - parseFloat(style.paddingBottom) - parseFloat(style.lineHeight) > -.5,
    linksAlign: style.paddingTop === under.paddingTop && style.paddingBottom === under.paddingBottom,
    toBottom: Math.round(parseFloat(getComputedStyle(card.parentElement).paddingBottom)),
  };
}`, measureTouchHit.toString());

function assertUsable(card, label) {
  assert.deepEqual(card.stolen, [], `${label}: a tap inside a visible box goes to that control`);
  assert.deepEqual(card.overlaps, [], `${label}: tap areas do not overlap`);
  for (const r of card.reach.filter((it) => it.inBar)) {
    assert.ok(r.hitH >= TAP_MIN && r.hitW >= r.wide - 1, `${label}: ${JSON.stringify(r)}`);
  }
  assert.equal(card.rowsApart, true, `${label}: rows do not run into each other`);
  assert.equal(card.wider, 0, `${label}: nothing sticks out sideways`);
  assert.ok(card.cut <= 0, `${label}: no line is cut (${card.cut}px)`);
  assert.equal(card.lineFits, true, `${label}: a line of text fits`);
  assert.equal(card.linksAlign, true, `${label}: drawn links stay on their text`);
}

const heights = ({ card, dock, text, bar }) => ({ card, dock, text, bar });

test("main chat input card: 118px at rest and on focus, 166px with three lines, on phones and unfolded foldables", async () => {
  await Promise.all(["zh", "en"].map(async (lang) => {
    for (const size of SCREENS) await withChat({ size, lang }, async (page, label) => {
      const input = page.locator("#super-input");
      const rest = await readCard(page);
      assert.deepEqual(heights(rest), TIGHT, `${label} at rest`);
      assert.equal(rest.toBottom, size[0] < 600 ? 4 : 12, `${label}: gap under the card`);
      assertUsable(rest, `${label} at rest`);
      assert.deepEqual([...new Set(rest.reach.map((r) => r.high))].sort(), [28, 32], `${label}: controls keep their size`);

      await input.focus();
      assert.deepEqual(heights(await readCard(page)), TIGHT, `${label}: focus does not move anything`);

      await input.fill(THREE_LINES);
      const three = await readCard(page);
      assert.deepEqual(heights(three), { ...TIGHT, card: 166, text: 76 }, `${label} three lines`);
      assertUsable(three, `${label} three lines`);
    });
  }));
});

test("main chat input card stays whole with large text, dark theme, more shortcuts, files and quotes", async () => {
  const cases = [[360, 750], [712, 790]].flatMap((size) => ["zh", "en"].map((lang) => ({ size, lang })));
  await Promise.all(cases.map((it) => withChat({ ...it, theme: "dark", text: "large" }, async (page, label) => {
    const input = page.locator("#super-input");
    assert.deepEqual(heights(await readCard(page)), TIGHT, `${label} at rest`);

    // Letters blown up by the phone itself: the row grows with them.
    await page.addStyleTag({ content: "#super-composer :is(textarea, .composer-link-preview) { font-size: 24px !important; }" });
    await input.fill(THREE_LINES);
    const big = await readCard(page);
    assert.ok(big.text > 76, `${label} 24px letters: ${big.text}`);
    assertUsable(big, `${label} 24px letters`);
    await page.locator("style").last().evaluate((node) => node.remove());
    await input.fill("");

    await page.evaluate(async () => {
      const post = (body) => fetch("/api/prompt-buttons", { method: "POST", body: JSON.stringify(body) }).then((r) => { if (!r.ok) throw new Error("shortcut " + r.status); });
      for (let i = 1; i <= 4; i++) await post({ action: "save", item: { enabled: true, label: "自定义" + i, icon: "sparkles", tone: "analysis", mode: "draft", prompt: "整理第 " + i + " 项", mounts: { dock: "top", session_scope: "main" } } });
    });
    await page.evaluate(() => { location.hash = "#/auto/hooks/ext/prompt-buttons"; });
    await page.locator("[data-ext-disable]").waitFor();
    await page.evaluate(() => { location.hash = "#/duomu"; });
    await page.waitForFunction(() => document.querySelectorAll("#super-composer .prompt-buttons-dock button").length >= 6);
    const many = await readCard(page);
    assert.deepEqual(heights(many), TIGHT, `${label} with more shortcuts`);
    assertUsable(many, `${label} with more shortcuts`);

    await page.locator('#super-composer input[type="file"]').first().setInputFiles({ name: "一份名字很长的订单分页修复说明.txt", mimeType: "text/plain", buffer: Buffer.from("x") });
    await page.locator("#super-composer .file").waitFor();
    await input.fill(THREE_LINES);
    const files = await readCard(page);
    assert.equal(files.text, 76, `${label} with a file`);
    assertUsable(files, `${label} with a file`);
    assert.equal(await measureOneSettled(page, "#super-composer .file", `(card) => Math.round(document.querySelector("#super-input").getBoundingClientRect().top - card.getBoundingClientRect().bottom)`), 4,
      `${label}: the file card keeps clear of the text`);

    await page.locator("#super-thread .re-btn").first().evaluate((button) => button.click());
    await page.locator("#re-draft").waitFor();
    const quoted = await readCard(page);
    assert.equal(quoted.dock, 0, `${label}: shortcuts give way to the quote`);
    assertUsable(quoted, `${label} with a file and a quote`);
    await page.locator("#re-draft button").click();
    await page.locator("#re-draft").waitFor({ state: "hidden" });
    assert.equal((await readCard(page)).text, 76, `${label}: the text row closes up again after the quote`);

    await page.locator("#super-thread .re-btn").first().evaluate((button) => button.click());
    await input.fill("");
    await page.locator("#super-composer .file button").last().click();
    await page.locator("#re-draft button").click();
    await page.locator("#re-draft").waitFor({ state: "hidden" });
    assert.deepEqual(heights(await readCard(page)), TIGHT, `${label}: back to rest after a quote`);
  })));
});

test("a draft at its full height keeps its place when a quote comes and goes", async () => {
  await Promise.all([[390, 844], [710, 900]].map((size) => withChat({ size }, async (page, label) => {
    const input = page.locator("#super-input");
    const quote = () => page.locator("#super-thread .re-btn").first().evaluate((button) => button.click());
    const unquote = async () => {
      await page.locator("#re-draft button").click();
      await page.locator("#re-draft").waitFor({ state: "hidden" });
    };
    const read = () => measureOneSettled(page, "#super-input", `(el) => ({
      top: el.scrollTop, below: Math.round(el.scrollHeight - el.clientHeight - el.scrollTop), over: el.scrollHeight - el.clientHeight,
    })`);
    // The link has the text drawn a second time; both have to move together.
    await input.fill("https://example.com/orders\n" + Array.from({ length: 23 }, (_, i) => `第 ${i + 2} 行`).join("\n"));
    await input.evaluate((el) => { el.scrollTop = el.scrollHeight; });
    const end = await read();
    assert.ok(end.over > 40, `${label}: the draft is longer than the box`);
    assert.equal(end.below, 0, `${label}: starts at the end`);
    await quote();
    assert.equal((await read()).below, 0, `${label}: the last line stays whole under a quote`);
    await page.waitForFunction(() => document.querySelector("#super-composer .composer-link-preview").scrollTop === document.querySelector("#super-input").scrollTop);
    await unquote();
    assert.equal((await read()).below, 0, `${label}: and after it`);

    const middle = Math.round(end.top / 2);
    await input.evaluate((el, top) => { el.scrollTop = top; }, middle);
    await quote();
    assert.equal((await read()).top, middle, `${label}: a reader in the middle is left alone`);
    await unquote();
    assert.equal((await read()).top, middle, `${label}: and after the quote`);
  })));
});

test("with the shortcuts off, a file adds no space of its own", async () => {
  await Promise.all([[[390, 844], 180], [[710, 900], 194]].map(([size, high]) => withChat({ size }, async (page, label) => {
    await page.evaluate(() => { location.hash = "#/auto/hooks/ext/prompt-buttons"; });
    await page.locator("[data-ext-disable]").click();
    await page.locator("#ask-ok").click();
    await page.locator(".ext-danger [data-ext-enable]").waitFor();
    await page.evaluate(() => { location.hash = "#/duomu"; });
    await page.locator("#super-composer .cbox").waitFor();
    await page.locator('#super-composer input[type="file"]').first().setInputFiles({ name: "说明.txt", mimeType: "text/plain", buffer: Buffer.from("x") });
    await page.locator("#super-composer .file").waitFor();
    await page.locator("#super-input").fill(THREE_LINES);
    assert.equal((await readCard(page)).card, high, label);
  })));
});

test("other input cards keep their heights: desktop, tablet, sideways phone, sessions", async () => {
  const specs = [
    { size: [1280, 800], touch: false, want: { card: 124, dock: 34, text: 44, bar: 44 } },
    { size: [712, 790], touch: false, want: { card: 146, dock: 44, text: 44, bar: 56 } },
    { size: [1180, 820], want: { card: 148, dock: 44, text: 44, bar: 58 } },
    { size: [844, 390], want: { card: 50, dock: 32, text: 46, bar: 48 } },
    { size: [390, 844], hash: "#/p/w16%3Ap1", want: { card: 122, dock: 44, text: 32, bar: 44 } },
    { size: [712, 790], hash: "#/p/w16%3Ap1", want: { card: 136, dock: 44, text: 44, bar: 46 } },
  ];
  await Promise.all(specs.map((it) => withChat(it, async (page, label) => {
    assert.deepEqual(heights(await readCard(page, it.hash ? "#composer" : undefined)), it.want, `${label} ${it.hash || ""}`);
  })));
});
