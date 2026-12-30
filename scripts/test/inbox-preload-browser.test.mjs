// On a phone, a conversation the list has read ahead opens with its messages while the
// network is still busy, and nothing is marked read before the person opens it.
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

// Runs in the page: records inbox requests; reads for an open conversation wait while window.held is set.
function watchInbox() {
  const demoFetch = window.fetch;
  window.ahead = [];
  window.writes = [];
  window.fetch = async (input, init) => {
    const url = new URL(typeof input === "string" ? input : input.url, location.href), method = init?.method || "GET";
    if (method !== "GET" && url.pathname.startsWith("/api/inbox")) window.writes.push(`${method} ${url.pathname}`);
    if (url.pathname !== "/api/inbox/conv" || method !== "GET") return demoFetch(input, init);
    const id = url.searchParams.get("id");
    if (url.searchParams.has("prefetch")) {
      const res = await demoFetch(input, init);
      window.ahead.push(id);
      return res;
    }
    if (window.held) await window.held;
    return demoFetch(input, init);
  };
}

async function openInbox(t, setup) {
  const context = await browser.newContext({
    viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true, serviceWorkers: "block", locale: "zh-CN", reducedMotion: "reduce",
  });
  t.after(() => context.close());
  await installDemoRoute(context, { separateScripts: true });
  await context.route(`${ORIGIN}/${LAST_FETCH_SCRIPT}`, (route) => route.fulfill({
    contentType: "application/javascript; charset=utf-8",
    body: `${readFileSync(path.join(demoDir, LAST_FETCH_SCRIPT), "utf8")}\n;(${watchInbox})();${typeof setup === "string" ? setup : setup ? `(${setup})();` : ""}`,
  }));
  const page = await context.newPage();
  page.setDefaultTimeout(10000);
  await page.goto(`${ORIGIN}/#/auto/inbox`);
  await page.locator("#inbox-rows .inbox-row[data-conv]").first().waitFor({ state: "visible" });
  return page;
}
const badges = (page) => page.evaluate(() => [...document.querySelectorAll("#inbox-rows .inbox-row[data-conv]")]
  .map((row) => [row.dataset.conv, row.querySelector(".inbox-unread")?.textContent || ""]));

test("reading ahead leaves badges and read state alone, and the conversation opens from it", async (t) => {
  const page = await openInbox(t);
  const before = await badges(page);
  assert.ok(before.some(([, n]) => n), "the list has unread conversations");
  const handled = await page.evaluate(() => fetch("/api/inbox").then((r) => r.json()).then((d) => d.convs.filter((c) => c.on).map((c) => c.id)));
  const [ready] = before.find(([id]) => id.startsWith("larkx:") && handled.includes(id));
  await page.waitForFunction((id) => window.ahead.includes(id), ready);
  await page.waitForTimeout(500); // any write it caused would be on its way
  assert.deepEqual(await page.evaluate(() => window.writes), []);
  assert.deepEqual(await badges(page), before);

  await page.evaluate(() => { window.held = new Promise((resolve) => { window.release = resolve; }); });
  await page.locator(`#inbox-rows .inbox-row[data-conv="${ready}"]`).tap();
  await page.locator("#inbox-detail .conv-msgs [data-msg-id]").first().waitFor({ state: "visible" });
  assert.equal(await page.locator("#inbox-detail [data-conv-retry]").count(), 0);
  await page.evaluate(() => window.release());
});

// The real answer takes 2.4 s. Until it is on screen the copy read ahead is all there is,
// and looking at that tells Feishu nothing: not by position, not on the way out.
test("a copy read ahead never reports a read position; the real answer does once it shows", async (t) => {
  const page = await openInbox(t, () => {
    const before = window.fetch;
    const source = { stream: "m", account: "me", position: 1, last_position: 60, badge: 1, last_badge: 60, sample_source: "s", sampled_ms: 1 };
    window.reports = [];
    window.realAt = 0;
    window.fetch = async (input, init) => {
      const url = new URL(typeof input === "string" ? input : input.url, location.href), method = init?.method || "GET";
      if (url.pathname.startsWith("/api/inbox/read")) {
        window.reports.push([performance.now(), url.pathname]);
        return new Response(JSON.stringify({ conv: { read_source: source } }), { headers: { "Content-Type": "application/json" } });
      }
      if (url.pathname === "/api/inbox" && method === "GET") {
        const list = await (await before(input, init)).json();
        list.convs = list.convs.map((c) => c.id === "larkx:oc_1" ? { ...c, read_source: source, unread: 59, app_unread: 59 } : c);
        return new Response(JSON.stringify(list), { headers: { "Content-Type": "application/json" } });
      }
      if (url.pathname !== "/api/inbox/conv" || method !== "GET" || url.searchParams.has("preview")) return before(input, init);
      const real = !url.searchParams.has("prefetch");
      if (real) await new Promise((resolve) => setTimeout(resolve, 2400));
      const data = await (await before(input, init)).json();
      if (data.msgs && data.conv) {
        data.conv = { ...data.conv, read_source: source };
        data.history = { ...data.history, read: source };
        data.msgs = data.msgs.map((m, i) => ({ ...m, id: String(9000 + i), mine: false, owner: false, view: undefined,
          inbox_position: { stream: "m", position: 2 + i, badge: 2 + i, badged: true, proof: "p" } }));
        if (real) window.realAt = performance.now();
      }
      return new Response(JSON.stringify(data), { headers: { "Content-Type": "application/json" } });
    };
  });
  const row = page.locator('#inbox-rows .inbox-row[data-conv="larkx:oc_1"]'), messages = page.locator("#inbox-detail .conv-msgs [data-msg-id]");
  await page.waitForFunction(() => window.ahead.includes("larkx:oc_1"));
  await page.waitForTimeout(300);
  await row.tap();
  await messages.first().waitFor({ state: "visible" });
  assert.equal(await page.evaluate(() => window.realAt), 0, "what shows is the copy");
  await page.waitForTimeout(900);
  await page.locator("#inbox-detail [data-conv-close]").tap();
  await page.waitForTimeout(400);
  assert.deepEqual(await page.evaluate(() => window.reports), [], "looking at the copy and leaving reports nothing");

  await page.waitForTimeout(2000); // the first opening's answer arrives after it was left
  assert.deepEqual(await page.evaluate(() => window.reports), []);
  await page.evaluate(() => { window.realAt = 0; });
  await row.tap();
  await page.waitForFunction(() => window.reports.length > 0);
  const [reported, answered] = await page.evaluate(() => [window.reports[0][0], window.realAt]);
  assert.ok(answered && reported - answered >= 290, `reported ${Math.round(reported - answered)} ms after the real answer`);
});

test("chats in view that Duomu does not handle are read ahead: nothing is written, and the copy is in memory only", async (t) => {
  const page = await openInbox(t, () => {
    // Everything the page sends that is not a plain read, wherever it goes.
    const { fetch } = window, beacon = navigator.sendBeacon?.bind(navigator);
    window.sent = [];
    window.fetch = (input, init) => {
      const url = new URL(typeof input === "string" ? input : input.url, location.href), method = init?.method || input.method || "GET";
      if (method !== "GET" || /read|seen|open/.test(url.pathname + url.search)) window.sent.push(`${method} ${url.pathname}`);
      return fetch(input, init);
    };
    navigator.sendBeacon = (url, data) => { window.sent.push(`beacon ${url}`); return beacon(url, data); };
  });
  const closed = await page.evaluate(() => fetch("/api/inbox").then((r) => r.json()).then((d) => d.convs.filter((c) => !c.on && c.kind !== "doc" && c.ext === "larkx").map((c) => c.id)));
  const before = await badges(page), shown = before.slice(0, 4).map(([id]) => id).filter((id) => closed.includes(id));
  assert.ok(shown.length, "the demo shows such chats first");
  await page.waitForFunction((ids) => ids.every((id) => window.ahead.includes(id)), shown);
  await page.waitForTimeout(1500);
  assert.deepEqual(await page.evaluate(() => window.sent.filter((line) => line.includes("/api/inbox"))), []);
  assert.deepEqual(await badges(page), before);

  // It opens at once while the network is busy, and only then is anything marked read.
  await page.evaluate(() => { window.held = new Promise(() => {}); });
  await page.locator(`#inbox-rows .inbox-row[data-conv="${shown[0]}"]`).tap();
  await page.locator("#inbox-detail .conv-msgs [data-msg-id]").first().waitFor({ state: "visible", timeout: 1000 });
  await page.waitForTimeout(700);
  assert.deepEqual(await page.evaluate(() => window.sent.filter((line) => line.includes("/api/inbox"))), [], "a copy read ahead marks nothing even when opened");
});

test("a chat Duomu does not handle that the reader opened stays in memory only", async (t) => {
  const page = await openInbox(t);
  const closed = await page.evaluate(() => fetch("/api/inbox").then((r) => r.json()).then((d) => d.convs.filter((c) => !c.on && c.kind !== "doc").map((c) => c.id)));
  assert.ok(closed.length, "the demo has such chats");

  // One the reader opened shows at once on return, while the network is still busy.
  const row = page.locator(`#inbox-rows .inbox-row[data-conv="${closed.find((id) => id.startsWith("larkx:"))}"]`), messages = page.locator("#inbox-detail .conv-msgs [data-msg-id]");
  await row.tap();
  await messages.first().waitFor({ state: "visible" });
  await page.locator("#inbox-detail [data-conv-close]").tap();
  await page.evaluate(() => { window.held = new Promise(() => {}); });
  await row.tap();
  await messages.first().waitFor({ state: "visible", timeout: 1000 });
  // It is in this page's memory only.
  const stored = await page.evaluate(async (text) => {
    const caught = [localStorage, sessionStorage].some((store) => Object.values(store).some((value) => value.includes(text)));
    const caches_ = [];
    for (const name of await globalThis.caches?.keys() || []) for (const request of await (await caches.open(name)).keys()) caches_.push(request.url);
    return [caught, caches_.filter((url) => url.includes("/api/inbox/conv"))];
  }, (await messages.last().locator(".conv-bubble").first().textContent()).trim().slice(0, 12));
  assert.deepEqual(stored, [false, []]);
});

// Reads of larkx:oc_1 say who they were made for; the real one waits for window.release.
function twoAccounts() {
  const before = window.fetch;
  window.account = "A";
  window.answers = [];
  window.fetch = async (input, init) => {
    const url = new URL(typeof input === "string" ? input : input.url, location.href), method = init?.method || "GET";
    const json = (data) => new Response(JSON.stringify(data), { headers: { "Content-Type": "application/json" } });
    if (url.pathname === "/api/inbox" && method === "GET") {
      const list = await (await before(input, init)).json();
      return json({ ...list, channel_sync: { ...list.channel_sync, larkx: { ...list.channel_sync?.larkx, state: "ok", account_key: window.account } } });
    }
    if (url.pathname !== "/api/inbox/conv" || method !== "GET" || url.searchParams.has("preview")) return before(input, init);
    if (url.searchParams.has("prefetch")) (window.asked ||= []).push(url.searchParams.get("id"));
    const text = `${url.searchParams.has("prefetch") ? "kept" : "real"} of ${window.account}`;
    if (!url.searchParams.has("prefetch")) await new Promise((resolve) => window.answers.push(resolve));
    else if (window.slowAhead && url.searchParams.get("id") === "larkx:oc_1") await new Promise((resolve) => setTimeout(resolve, 4500)); // cancelled or not, it answers
    const data = await (await before(input, init)).json();
    delete data.history;
    if (data.msgs) data.msgs = data.msgs.slice(0, 1).map((m) => ({ ...m, view: undefined, text }));
    return json(data);
  };
}

test("after switching the Feishu account nothing of the one before is shown", async (t) => {
  const page = await openInbox(t, twoAccounts);
  await page.waitForFunction(() => window.ahead.includes("larkx:oc_1"));
  await page.waitForTimeout(300);
  await page.evaluate(() => { window.account = "B"; });
  await page.waitForTimeout(4500); // the list is polled
  await page.evaluate(() => {
    window.texts = new Set();
    new MutationObserver(() => window.texts.add(document.querySelector("#inbox-detail")?.textContent || "")).observe(document.body, { childList: true, subtree: true });
  });
  await page.locator('#inbox-rows .inbox-row[data-conv="larkx:oc_1"]').tap();
  await page.waitForTimeout(500);
  await page.evaluate(() => { for (const answer of window.answers) answer(); });
  await page.locator("#inbox-detail .conv-msgs").getByText("real of B").waitFor();
  const texts = await page.evaluate(() => [...window.texts]);
  assert.ok(!texts.some((text) => text.includes("of A")), "A's messages were on screen");
});

test("typing over the kept copy: the new messages are not marked read until they show", async (t) => {
  const page = await openInbox(t, twoAccounts);
  await page.waitForFunction(() => window.ahead.includes("larkx:oc_1"));
  await page.waitForTimeout(300);
  await page.locator('#inbox-rows .inbox-row[data-conv="larkx:oc_1"]').tap();
  const list = page.locator("#inbox-detail .conv-msgs"), input = page.locator("#inbox-detail [data-conv-input]");
  await list.getByText("kept of A").waitFor();
  await input.click();
  await input.pressSequentially("draft-42");
  await page.evaluate(() => { for (const answer of window.answers) answer(); });
  await page.waitForTimeout(700);
  assert.equal(await list.getByText("real of A").count(), 0, "the screen waits for the typing to end");
  assert.deepEqual(await page.evaluate(() => window.writes), []);
  await input.blur();
  await list.getByText("real of A").waitFor();
  await page.waitForFunction(() => window.writes.includes("POST /api/inbox/conv"));
  assert.equal(await input.inputValue(), "draft-42");
});

test("a read ahead that answers after the real one does not bring the old messages back", async (t) => {
  const page = await openInbox(t, `(${twoAccounts})(); window.slowAhead = true;`);
  await page.waitForFunction(() => window.asked?.includes("larkx:oc_1"));
  const row = page.locator('#inbox-rows .inbox-row[data-conv="larkx:oc_1"]'), list = page.locator("#inbox-detail .conv-msgs");
  const release = setInterval(() => page.evaluate(() => { for (const answer of window.answers.splice(0)) answer(); }).catch(() => {}), 100);
  t.after(() => clearInterval(release));
  await row.tap();
  await list.getByText("real of A").waitFor();
  await page.waitForFunction(() => window.ahead.includes("larkx:oc_1"));
  await page.waitForTimeout(300);
  clearInterval(release);
  await page.locator("#inbox-detail [data-conv-close]").tap();
  await row.tap();
  await list.locator("[data-msg-id]").first().waitFor();
  assert.match(await list.textContent(), /real of A/);
});

// Chats nobody handles: larkx:… rows are read ahead, then what the network does is up to window.line.
function lineDown() {
  const before = window.fetch;
  window.fetch = async (input, init) => {
    const url = new URL(typeof input === "string" ? input : input.url, location.href), method = init?.method || "GET";
    if (url.pathname !== "/api/inbox/conv" || method !== "GET" || url.searchParams.has("prefetch")) return before(input, init);
    if (window.line === "504") return new Response("{}", { status: 504, headers: { "Content-Type": "application/json" } });
    if (window.line === "offline") throw new TypeError("Failed to fetch");
    const res = await before(input, init);
    if (url.searchParams.has("preview")) return res;
    const data = await res.json();
    data.msgs = data.msgs.map((m, i) => i ? m : { ...m, view: undefined, text: "改过的旧消息" }); // the last line is the same
    return new Response(JSON.stringify(data), { headers: { "Content-Type": "application/json" } });
  };
}
async function openCopy(t, line) {
  const page = await openInbox(t, lineDown);
  const id = await page.evaluate(() => fetch("/api/inbox").then((r) => r.json())
    .then((d) => d.convs.find((c) => !c.on && c.kind !== "doc" && c.ext === "larkx").id));
  await page.waitForFunction((x) => window.ahead.includes(x), id);
  await page.waitForTimeout(300);
  await page.evaluate((x) => { window.line = x; }, line);
  await page.locator(`#inbox-rows .inbox-row[data-conv="${id}"]`).tap();
  await page.locator("#inbox-detail .conv-msgs [data-msg-id]").first().waitFor();
  return page;
}
const notRead = "暂时无法从飞书读取最近消息";
for (const line of ["504", "offline"]) {
  test(`a chat opened from its copy says so when it cannot be read (${line}), and marks nothing`, async (t) => {
    const page = await openCopy(t, line);
    const banner = page.locator("#inbox-detail .conv-banner.warn");
    await banner.waitFor({ timeout: 3000 });
    assert.match(await banner.textContent(), new RegExp(notRead));
    assert.ok(await banner.locator("[data-conv-retry]").isVisible());
    assert.ok(await page.locator("#inbox-detail .conv-msgs [data-msg-id]").count(), "the copy stays");
    await page.waitForTimeout(1000);
    assert.deepEqual(await page.evaluate(() => window.writes), []);
  });
}

test("once the line is back, 重试 on such a copy brings the messages as they are now", async (t) => {
  const page = await openCopy(t, "504");
  await page.addStyleTag({ content: ".demo-badge { display: none; }" }); // only the demo has it
  const retry = page.locator("#inbox-detail .conv-banner.warn [data-conv-retry]");
  await retry.waitFor({ timeout: 3000 });
  await retry.tap(); // still down
  await page.waitForTimeout(300);
  assert.equal(await retry.count(), 1);
  await page.evaluate(() => { window.line = ""; });
  await retry.tap();
  await page.locator("#inbox-detail .conv-msgs").getByText("改过的旧消息").waitFor();
  assert.equal(await page.locator("#inbox-detail .conv-banner.warn").count(), 0);
});

// Reads ahead that never answer, and a list whose last lines change with every poll, or never.
function slowAhead() {
  const before = window.fetch;
  window.began = [];
  window.cancelled = [];
  window.fetch = async (input, init) => {
    const url = new URL(typeof input === "string" ? input : input.url, location.href), method = init?.method || "GET";
    if (url.pathname === "/api/inbox/conv" && url.searchParams.has("prefetch")) {
      const id = url.searchParams.get("id");
      window.began.push(id);
      return new Promise((_, reject) => init.signal.addEventListener("abort", () => { window.cancelled.push(id); reject(init.signal.reason); }));
    }
    if (url.pathname !== "/api/inbox" || method !== "GET") return before(input, init);
    if (window.still && window.polls) return new Response(null, { status: 304 });
    const res = await before(input, init);
    if (!res.ok) return res;
    window.polls = (window.polls || 0) + 1;
    const list = await res.json();
    list.convs = list.convs.map((c) => ({ ...c, preview: `${c.preview} ${window.polls}` }));
    return new Response(JSON.stringify(list), { headers: { "Content-Type": "application/json", ETag: '"list"' } });
  };
}

test("new messages in the list neither cancel a read ahead nor send it again", async (t) => {
  const page = await openInbox(t, slowAhead);
  await page.waitForFunction(() => window.began.length > 0);
  const polls = await page.evaluate(() => window.polls);
  await page.waitForFunction((n) => window.polls >= n + 2, polls, { timeout: 20_000 });
  await page.waitForTimeout(600);
  // Two at a time, each asked for once.
  assert.deepEqual(await page.evaluate(() => [window.began.length, new Set(window.began).size, window.cancelled.length]), [2, 2, 0]);
});

test("on a wide screen another tab of the page cancels what is read ahead, though the list did not change", async (t) => {
  const page = await openInbox(t, `(${slowAhead})(); window.still = true;`);
  await page.setViewportSize({ width: 1280, height: 800 });
  await page.waitForFunction(() => window.began.length > window.cancelled.length);
  await page.evaluate(() => document.querySelector('#auto-tabs [data-tab="timers"]').click());
  await page.waitForFunction(() => window.began.length === window.cancelled.length, null, { timeout: 2000 });
});
