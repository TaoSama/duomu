// What is on the screen decides what is reported read: never an old copy, not even
// after its newer version has arrived and waits for the typing to end.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import path from "node:path";
import { after, before, test } from "node:test";
import { demoDir, installDemoRoute } from "./activity-log-browser-harness.mjs";
import { launchChromium } from "./mobile-5tab-browser-harness.mjs";

const ORIGIN = "http://collie-test.local";
const LAST_FETCH_SCRIPT = "machine-monitor-demo.js"; // the last demo script to wrap window.fetch

let browser;
before(async () => { browser = await launchChromium(); });
after(async () => { await browser?.close(); });

// Runs in the page. The first Feishu chat, not handled, has two unread messages, "旧内容 0" and "旧内容 1".
// Once window.edited is set a real read brings the first of them edited; window.line says how one fails.
function copyThenReal() {
  const before = window.fetch;
  const source = { stream: "m", account: "me", position: 1, last_position: 3, badge: 1, last_badge: 3, sample_source: "s", sampled_ms: 1 };
  const json = (data, status = 200) => new Response(JSON.stringify(data), { status, headers: { "Content-Type": "application/json" } });
  window.reports = [];
  window.ahead = 0;
  window.reals = 0;
  window.fetch = async (input, init) => {
    const url = new URL(typeof input === "string" ? input : input.url, location.href), method = init?.method || "GET";
    if (method !== "GET" && url.pathname.startsWith("/api/inbox")) {
      window.reports.push([url.pathname, String(init.body || "")]);
      if (url.pathname.startsWith("/api/inbox/read")) return json({ conv: { read_source: source } });
    }
    if (url.pathname === "/api/inbox" && method === "GET") {
      const list = await (await before(input, init)).json();
      window.copied ||= list.convs.find((c) => !c.on && c.ext === "larkx" && c.kind !== "doc").id;
      list.convs = list.convs.map((c) => c.id === window.copied ? { ...c, read_source: source, unread: 2, app_unread: 2 } : c);
      return json(list);
    }
    if (url.pathname !== "/api/inbox/conv" || method !== "GET" || url.searchParams.get("id") !== window.copied || url.searchParams.has("preview")) return before(input, init);
    const ahead = url.searchParams.has("prefetch");
    if (!ahead && window.line === "504") return json({}, 504);
    if (!ahead && window.line === "offline") throw new TypeError("Failed to fetch");
    const data = await (await before(input, init)).json();
    data.conv = { ...data.conv, read_source: source, unread: 2, app_unread: 2 };
    if (!ahead && window.line === "unavailable") return json({ conv: data.conv, msgs: [], history_unavailable: true });
    data.history = { ...data.history, read: source };
    data.msgs = [0, 1].map((i) => ({ ...data.msgs[0], id: String(9000 + i), mine: false, owner: false, view: undefined, root_id: undefined, thread_id: undefined,
      text: i === 0 && window.edited ? "改过的内容" : `旧内容 ${i}`, inbox_position: { stream: "m", position: 2 + i, badge: 2 + i, badged: true, proof: "p" } }));
    if (ahead) window.ahead++; else window.reals++;
    return json(data);
  };
}

async function openInbox(t, width) {
  const phone = width < 500;
  const context = await browser.newContext({ viewport: { width, height: 844 }, isMobile: phone, hasTouch: phone, serviceWorkers: "block", locale: "zh-CN", reducedMotion: "reduce" });
  t.after(() => context.close());
  await installDemoRoute(context, { separateScripts: true });
  await context.route(`${ORIGIN}/${LAST_FETCH_SCRIPT}`, (route) => route.fulfill({
    contentType: "application/javascript; charset=utf-8",
    body: `${readFileSync(path.join(demoDir, LAST_FETCH_SCRIPT), "utf8")}\n;(${copyThenReal})();`,
  }));
  const page = await context.newPage();
  page.setDefaultTimeout(15000);
  await page.goto(`${ORIGIN}/#/auto/inbox`);
  await page.waitForFunction(() => window.ahead > 0);
  await page.waitForTimeout(300);
  return page;
}
const messages = (page) => page.locator("#inbox-detail .conv-msgs");
const reports = (page) => page.evaluate(() => window.reports);
async function open(page) {
  const id = await page.evaluate(() => window.copied);
  await page.locator(`#inbox-rows .inbox-row[data-conv="${id}"]`).click();
  await messages(page).getByText("旧内容 0").waitFor();
}
// The line is back and the first message was edited: the next poll brings it while the reader types.
async function editedWhileTyping(page) {
  const input = page.locator("#inbox-detail [data-conv-input]");
  await input.click();
  await input.pressSequentially("写到一半");
  const reals = await page.evaluate(() => { window.line = ""; window.edited = true; return window.reals; });
  // Read positions are looked at after each poll of the list, so one more has to pass.
  await page.waitForFunction((n) => window.reals > n + 1, reals);
  await page.waitForTimeout(1200);
  assert.equal(await messages(page).getByText("改过的内容").count(), 0, "the screen waits for the typing to end");
  return input;
}

for (const width of [390, 960]) {
  test(`at ${width} px a copy whose read failed is never reported read, however it failed`, async (t) => {
    await Promise.all(["unavailable", "504", "offline"].map(async (line) => {
      const page = await openInbox(t, width);
      await page.evaluate((x) => { window.line = x; }, line);
      await open(page);
      await page.locator("#inbox-detail .conv-banner.warn [data-conv-retry]").waitFor();
      const input = await editedWhileTyping(page);
      assert.deepEqual(await reports(page), [], line);

      await input.blur();
      await messages(page).getByText("改过的内容").waitFor();
      await page.waitForFunction(() => window.reports.length > 0);
      assert.equal((await reports(page))[0][0], "/api/inbox/read-through", `${line}: what is shown now counts`);
      assert.equal(await input.inputValue(), "写到一半");
    }));
  });
}

test("typing right after 重试: what the retry brought is not reported until it shows", async (t) => {
  const page = await openInbox(t, 390);
  await page.evaluate(() => { window.line = "unavailable"; });
  await open(page);
  const retry = page.locator("#inbox-detail .conv-banner.warn [data-conv-retry]"), input = page.locator("#inbox-detail [data-conv-input]");
  await retry.waitFor();
  await page.addStyleTag({ content: ".demo-badge { display: none; }" }); // only the demo has it
  await page.evaluate(() => {
    const before = window.fetch;
    window.line = "";
    window.edited = true;
    window.fetch = async (input, init) => {
      if (String(input.url || input).includes("/api/inbox/conv?")) await new Promise((resolve) => setTimeout(resolve, 600));
      return before(input, init);
    };
  });
  await retry.click();
  await input.click();
  await input.pressSequentially("写到一半");
  await page.waitForFunction(() => window.reals > 1);
  await page.waitForTimeout(1200);
  assert.equal(await messages(page).getByText("改过的内容").count(), 0);
  assert.deepEqual(await reports(page), []);
  await input.blur();
  await messages(page).getByText("改过的内容").waitFor();
  await page.waitForFunction(() => window.reports.length > 0);
});

test("a message edited while someone types over its older text is not reported until it shows", async (t) => {
  const page = await openInbox(t, 960);
  await page.evaluate(() => { document.hasFocus = () => !!window.looking; }); // nothing is reported before the edit is there
  await open(page);
  await page.waitForFunction(() => window.reals > 0);
  await page.waitForTimeout(600);
  const input = await editedWhileTyping(page);
  await page.evaluate(() => { window.looking = true; dispatchEvent(new Event("focus")); });
  await page.waitForTimeout(1000);
  assert.ok((await reports(page)).every(([, body]) => !body.includes('"9000"')), JSON.stringify(await reports(page)));
  await input.blur();
  await messages(page).getByText("改过的内容").waitFor();
  await page.waitForFunction(() => window.reports.some(([, body]) => body.includes('"9000"')));
});
