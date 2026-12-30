// The inbox badge on the phone tab bar follows the hub's inbox-version event
// from any tab, after a reconnect and after a failed request.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { launchChromium, openMobile5TabDemo } from "./mobile-5tab-browser-harness.mjs";

let browser;
before(async () => { browser = await launchChromium(); });
after(async () => { await browser?.close(); });

// Serves a list of n unread chats, plus a muted one, and counts the requests.
async function open(t, hash = "#/collie", opts = {}) {
  const { page } = await openMobile5TabDemo(browser, t, opts, hash);
  await page.waitForFunction(() => window.__testEventsES?.readyState === 1);
  await page.evaluate(() => {
    duomuApp.register((shared) => { window.__shared = shared; });
    const real = window.fetch;
    Object.assign(window, { __unread: 0, __gets: 0, __fail: 0, __hang: 0, __version: 100 });
    window.fetch = async (input, init) => {
      const url = new URL(String(input?.url || input), location.href);
      if (url.pathname !== "/api/inbox") return real(input, init);
      window.__gets++;
      const n = window.__unread;
      await window.__hold;
      if (window.__hang > 0) {
        window.__hang--;
        await new Promise((_, no) => init.signal.addEventListener("abort", () => no(init.signal.reason)));
      }
      if (window.__fail > 0) { window.__fail--; return new Response('{"error":"boom"}', { status: 500 }); }
      const body = await (await real(input, init)).json();
      const chat = body.convs[0];
      body.convs = Array.from({ length: n + 1 }, (_, i) => ({ ...chat, id: `larkx:t${i}`, unread: 1, at_me: false, hidden: false, muted: i === n }));
      return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
    };
    window.__push = (n) => { window.__unread = n; window.__testEventsES.emit("inbox-version", String(++window.__version)); };
  });
  return page;
}
const shows = (page, n) => page.waitForFunction((want) => {
  const el = document.getElementById("mob-badge-inbox");
  return want ? !el.hidden && el.textContent === String(want) : el.hidden;
}, n);
const tab = (page, id) => page.locator(`#mob-tabbar [data-mob-tab="${id}"]`).click();

test("the inbox badge goes up and down while another tab is open", async (t) => {
  const page = await open(t);
  for (const [id, n] of [["chat", 3], ["tasks", 5], ["more", 1]]) {
    await tab(page, id);
    await page.evaluate((v) => window.__push(v), n);
    await shows(page, n);
  }
  assert.equal(await page.evaluate(() => window.__gets), 3, "one request per change");
  await tab(page, "today");
  await page.evaluate(() => window.__push(0));
  await shows(page, 0);
});

test("a change during a request is picked up after it", async (t) => {
  const page = await open(t);
  await page.evaluate(() => {
    let release;
    window.__hold = new Promise((done) => { release = done; });
    window.__push(1); window.__push(2); window.__push(4);
    window.__hold = null;
    release();
  });
  await shows(page, 4);
  assert.equal(await page.evaluate(() => window.__gets), 2, "changes that pile up share one request");
});

test("a chat read here and unread again shows even under the version already loaded", async (t) => {
  const page = await open(t);
  await page.evaluate(() => window.__push(1));
  await shows(page, 1);
  // Reading it takes it off the badge before the hub looks again.
  await page.evaluate(async () => {
    const chat = window.__shared.autoData.inbox.convs[0], real = window.fetch;
    window.fetch = (input, init) => String(input).endsWith("/api/inbox/conv")
      ? Promise.resolve(new Response(JSON.stringify({ conv: { ...chat, unread: 0 } }), { headers: { "Content-Type": "application/json" } }))
      : real(input, init);
    await window.__shared.inboxList.seen(chat.id);
  });
  await shows(page, 0);
  await page.evaluate(() => window.__testEventsES.emit("inbox-version", String(window.__version)));
  await shows(page, 1);
});

test("a failed request is retried without another change", async (t) => {
  const page = await open(t);
  await page.evaluate(() => { window.__fail = 1; window.__push(6); });
  await shows(page, 6);
});

test("a request that never gets an answer does not block later ones", async (t) => {
  const page = await open(t);
  await page.evaluate(() => {
    const timeout = AbortSignal.timeout;
    AbortSignal.timeout = (ms) => timeout.call(AbortSignal, Math.min(ms, 100));
    window.__hang = 1;
    window.__push(5);
  });
  await shows(page, 5);
});

test("a page widened past the tab bar catches up when it is narrow again", async (t) => {
  const page = await open(t);
  await page.setViewportSize({ width: 1200, height: 844 });
  await page.waitForFunction(() => !document.body.classList.contains("mob-5tab"));
  await page.evaluate(() => window.__push(7));
  await page.waitForTimeout(200);
  assert.equal(await page.evaluate(() => window.__gets), 0, "no request without the tab bar");
  await page.setViewportSize({ width: 390, height: 844 });
  await shows(page, 7);
});
