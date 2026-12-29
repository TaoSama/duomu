// A phone inbox of made-up conversations, long enough that most rows are not mounted.
import { openMobile5TabDemo } from "./mobile-5tab-browser-harness.mjs";

export const TOTAL = 600;

// Answers /api/inbox like the hub: a tag, and 304 while nothing changed.
function longInbox({ total, uneven }) {
  const demoFetch = window.fetch.bind(window);
  const at = Date.now();
  const long = window.__inbox = { rev: 1, requests: [], posts: [], convs: Array.from({ length: total }, (_, i) => ({
    id: `larkx:sample-${i}`, ext: "larkx", chat: `sample-${i}`, label: "飞书", name: `示例会话 ${i}`,
    kind: i % 3 ? "group" : "dm", last_at: new Date(at - i * 60_000).toISOString(), preview: `示例预览 ${i}`,
    unread: i % 6 ? 0 : 2, handler: "agent",
    // A failed reply adds a line under some rows, so heights differ.
    ...(uneven && i % 7 === 3 ? { on: true, out: { state: "failed", reason: "示例原因" } } : {}),
  })) };
  window.fetch = async (input, init = {}) => {
    const url = new URL(String(input?.url || input), location.href);
    if (url.pathname === "/api/inbox/pin" || url.pathname === "/api/inbox/read") {
      const body = JSON.parse(init.body);
      long.posts.push({ path: url.pathname, ...body });
      const conv = long.convs.find((c) => c.id === (body.id || body.ids[0]));
      if (body.id) conv.pinned = body.pinned; else conv.unread = 0;
      long.rev++;
      return new Response(JSON.stringify({ pinned: body.pinned }), { headers: { "Content-Type": "application/json" } });
    }
    if (url.pathname !== "/api/inbox") return demoFetch(input, init);
    if (long.signedOut) return new Response("{}", { status: 401, headers: { "Content-Type": "application/json" } });
    const tag = `W/"${long.rev}"`, unchanged = init.headers?.["If-None-Match"] === tag;
    long.requests.push(unchanged ? 304 : 200);
    if (unchanged) return new Response(null, { status: 304, headers: { ETag: tag } });
    return new Response(JSON.stringify({ convs: long.convs, trigger: "/ai", read_back: {}, icon_urls: {}, channel_sync: {}, channels: {} }),
      { headers: { "Content-Type": "application/json", ETag: tag } });
  };
}

// The page asks every four seconds; tests that wait for that ask more often.
function pollEvery(ms) {
  const setInterval = window.setInterval.bind(window);
  window.setInterval = (fn, delay, ...args) => setInterval(fn, delay === 4000 ? ms : delay, ...args);
}
export async function openLongInbox(browser, t, { uneven = false, poll = 300, ...opts } = {}) {
  const { page } = await openMobile5TabDemo(browser, t, opts, "#/auto/inbox");
  await page.locator("#inbox-rows .inbox-row").first().waitFor();
  await page.evaluate(pollEvery, poll);
  await page.evaluate(longInbox, { total: TOTAL, uneven });
  // Opening the page again asks at once and starts the new interval.
  const reopen = () => page.evaluate(async () => {
    location.hash = "#/more";
    await new Promise((done) => setTimeout(done, 100));
    location.hash = "#/auto/inbox";
  });
  await reopen();
  await page.waitForFunction((n) => document.querySelector('.inbox-chip[data-inbox-sub=""] .inbox-nav-n')?.textContent === String(n), TOTAL);
  if (!await page.evaluate(() => window.__inbox.requests.includes(304))) await reopen();
  await page.waitForFunction(() => window.__inbox.requests.includes(304));
  return page;
}
export const tab = (page, id) => page.locator(`#mob-tabbar [data-mob-tab="${id}"]`).click();
export const rows = (page) => page.locator("#inbox-rows .inbox-row").count();
export const scrollTo = async (page, top) => {
  await page.locator("#auto-body .inbox-list").evaluate((list, y) => { list.scrollTop = y; }, top);
  await page.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done))));
};
// Every spot of the list the reader sees has a row on it.
export const covered = (page) => page.evaluate(() => {
  const box = document.querySelector("#auto-body .inbox-list").getBoundingClientRect();
  const spots = [2, box.height / 2, box.height - 2].map((y) => document.elementFromPoint(box.left + 60, box.top + y));
  return spots.every((el) => el?.closest(".inbox-item"));
});
// The conversation at the top edge of the list and how far it is cut off.
export const inView = (page) => page.evaluate(() => {
  const list = document.querySelector("#auto-body .inbox-list"), top = list.getBoundingClientRect().top;
  const li = [...document.querySelectorAll("#inbox-rows .inbox-item")].find((row) => row.getBoundingClientRect().bottom > top + 1);
  return { id: li.querySelector("[data-conv]").dataset.conv, offset: li.getBoundingClientRect().top - top, top: list.scrollTop };
});
// The hub has something new; the page picks it up on its next poll or visit.
export const change = (page, fn, arg) => page.evaluate(([src, value]) => {
  new Function("convs", "value", `(${src})(convs, value)`)(window.__inbox.convs, value);
  window.__inbox.rev++;
}, [fn.toString(), arg]);
export const settled = (page) => page.waitForTimeout(450); // rows are filled in 250 ms after the last move
