// A page of the primary that stays open while the standby runs: what it says,
// where it points, and that it returns to normal by itself.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { after, before, describe, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";
import { DEMO_URL, launchChromium } from "./mobile-5tab-browser-harness.mjs";

const read = (path) => readFileSync(new URL("../../" + path, import.meta.url), "utf8");
const RAW = read("internal/duomu/ha_runtime.go").match(/"error": "(hub is fenced[^"]+)"/)[1];
const STANDBY = { epoch: 15, holder: "standby-east", holder_id: "ws-east", holder_url: "https://standby-east.example.com" };

let browser;
before(async () => { browser = await launchChromium(); });
after(async () => { await browser?.close(); });

async function open(t, { width, height, lang = "zh" }) {
  const touch = width < 800;
  const context = await browser.newContext({
    viewport: { width, height }, hasTouch: touch, isMobile: touch, serviceWorkers: "block", reducedMotion: "reduce",
  });
  t.after(() => context.close());
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context);
  await context.addInitScript((lg) => {
    localStorage.setItem("duomu.lang", JSON.stringify(lg));
    const every = window.setInterval;
    window.setInterval = (fn, ms, ...args) => every(fn, ms === 15_000 ? 300 : ms, ...args);
    window.open = (...args) => { (window.opened ||= []).push(args); return null; };
  }, lang);
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  const errors = [];
  page.on("pageerror", (err) => errors.push(err.message));
  t.after(() => assert.deepEqual(errors, [], "page errors"));
  await page.goto(`${DEMO_URL}?clean#/duomu`, { waitUntil: "networkidle" });
  await page.waitForFunction(() => window.__duomuDemoHA && document.querySelector("[data-ack]"));
  // From here on the hub refuses writes whenever its role is not primary.
  await page.evaluate((error) => {
    const demoFetch = window.fetch;
    window.fetch = (input, init) => {
      const { pathname } = new URL(String(input), location.href), { role, lease } = window.__duomuDemoHA;
      if (!init?.method || init.method === "GET" || pathname.startsWith("/api/ha/") || role === "primary") return demoFetch(input, init);
      return Promise.resolve(Response.json({ error, code: "ha_fenced", role, lease }, { status: 503 }));
    };
  }, RAW);
  return page;
}
const setHA = (page, next) => page.evaluate((v) => {
  const ha = window.__duomuDemoHA;
  window.normalHA ||= { role: ha.role, lease: ha.lease, failover: ha.failover, online: ha.machines.map((m) => m.online) };
  const { online, ...fields } = v || window.normalHA;
  Object.assign(ha, fields);
  ha.machines.forEach((m, i) => { m.online = online ? online[i] : false; });
}, next);
const toStandby = (page) => setHA(page, { role: "fenced", lease: STANDBY, failover: { state: "standby", action: "drill", step: 4 } });
// The page draws its buttons once its data is in, and on Devices the chat's are hidden:
// waits for one that can be pressed and presses it at once, before a redraw takes it away.
const press = (page, selector) => page.waitForFunction((sel) => {
  const button = document.querySelector(sel);
  if (!button || button.disabled) return false;
  button.click();
  return true;
}, selector);
const write = (page) => press(page, "[data-ack]");
const toast = (page) => page.locator("#toasts .toast").last();
const chatBanner = (page) => page.locator("#ha-router-alert .ha-ta-row");
const openMenu = async (page) => {
  await press(page, "#nav-devices");
  await page.locator("#ha-pop-sec-standby").waitFor({ state: "visible" });
};

describe("page left on a stopped primary", { concurrency: 3 }, () => {
  for (const view of [
    { width: 344, height: 882 }, { width: 390, height: 844 }, { width: 390, height: 844, lang: "en" },
    { width: 710, height: 900 }, { width: 1440, height: 900 },
  ]) {
    test(`${view.width} ${view.lang || "zh"}: points to the standby and recovers without a reload`, async (t) => {
      const en = view.lang === "en", page = await open(t, view);
      assert.equal(await chatBanner(page).count(), 0);
      await toStandby(page);
      await write(page);

      await toast(page).waitFor();
      assert.equal(await toast(page).locator(".toast-msg").innerText(),
        en ? "On standby-east · read-only" : "已切到 standby-east，这里只读");
      await toast(page).locator(".toast-act").click();
      assert.deepEqual(await page.evaluate(() => window.opened), [["https://standby-east.example.com", "_blank", "noopener"]]);

      await chatBanner(page).waitFor();
      assert.equal(await page.locator(".ha-top-alert:visible").count(), 1, "one notice");
      assert.deepEqual((await chatBanner(page).locator("button").allInnerTexts()).filter(Boolean), [en ? "Open standby" : "打开备站"]);
      const row = await chatBanner(page).evaluate((el) => ({ height: el.offsetHeight, over: document.documentElement.scrollWidth - innerWidth }));
      assert.ok(row.height <= 49 && row.over <= 0, `one line ${JSON.stringify(row)}`);

      await chatBanner(page).locator('[data-ha-act="dismiss-banner"]').click();
      await chatBanner(page).waitFor({ state: "hidden" });
      await openMenu(page);
      const pop = await page.locator("#ha-pop-body").innerText();
      assert.doesNotMatch(pop, /离线|Offline|\d+\/\d+/);
      const seen = await page.locator(".ha-pop-m-ms").allInnerTexts();
      assert.ok(seen.length > 1 && seen.every((s) => s === (en ? "Not visible" : "看不到")), seen.join());
      assert.doesNotMatch(await page.evaluate(() => document.querySelector("#nav-devices").textContent), /\d+\/\d+/, "footer");

      await setHA(page, null);
      await page.waitForFunction(() => document.querySelector("#ha-router-alert").hidden);
      await page.waitForFunction(() => /\d+\/\d+/.test(document.querySelector("#ha-pop-body").innerText));
      assert.doesNotMatch(await page.evaluate(() => document.querySelector("#nav-devices").textContent), /standby-east/);
    });
  }

  test("Devices keeps one notice, and the way back says what it does", async (t) => {
    const page = await open(t, { width: 390, height: 844 });
    await toStandby(page);
    await page.evaluate(() => { location.hash = "#/devices/connect"; });
    const row = page.locator("#dev-top-alert .ha-ta-row");
    await row.waitFor();
    assert.deepEqual((await row.locator(".ha-ta-acts button").allInnerTexts()).filter(Boolean), ["打开备站", "切回主服"]);
    assert.match(await row.innerText(), /当前运行在 standby-east\s*这里不能改/);
    await row.locator('[data-ha-act="ask-failback"]').tap();
    assert.match(await page.locator("#ask[open]").innerText(), /standby-east 会停止运行，改由 hub-primary 接着运行.*请打开备站/s);
  });

  for (const lang of ["zh", "en"]) test(`Devices › Computers says the same as the menu (${lang})`, async (t) => {
    const page = await open(t, { width: 390, height: 844, lang }), unseen = lang === "en" ? "Not visible" : "看不到";
    // The hub's own list: every computer has left it.
    await page.evaluate(() => {
      const before = window.fetch;
      window.fetch = async (input, init) => {
        const res = await before(input, init);
        const { pathname } = new URL(String(input), location.href);
        if (!["/api/devices", "/api/metrics/history"].includes(pathname) || window.__duomuDemoHA.role === "primary") return res;
        const body = await res.json();
        if (pathname === "/api/metrics/history") return Response.json({ ...body, online: false, gaps: undefined });
        for (const d of body.devices) if (d.kind === "machine") Object.assign(d, { online: false, conn_state: "offline" });
        return Response.json(body);
      };
      location.hash = "#/devices/machines";
    });
    const cards = page.locator("#dev-machines .mc:not(:has(.mc-n .tag:text-is('hub')))");
    await cards.first().waitFor();
    await toStandby(page);
    await write(page);
    await page.waitForFunction((want) => document.querySelector("#dev-machines").innerText.includes(want), unseen);
    for (const text of await cards.allInnerTexts()) {
      assert.equal(text.split(unseen).length - 1, 2, text); // the state, and when it was last seen
      assert.doesNotMatch(text, /离线|Offline/);
    }
    await cards.first().locator(".mc-open-mon").tap();
    assert.equal((await page.locator("#mx .mc-on").innerText()).trim(), unseen);
    await page.locator("#mx .mon-banner").waitFor();
    assert.doesNotMatch(await page.locator("#mx").innerText(), /离线|(?<!pre-)offline/i);
    await page.locator("#mx [data-machine-back]").tap();
    await setHA(page, null);
    await page.waitForFunction((gone) => { const el = document.querySelector("#dev-machines"); return el && !el.innerText.includes(gone); }, unseen);
  });

  test("a message and an answer stay where they were written", async (t) => {
    const page = await open(t, { width: 1440, height: 900 }), input = page.locator("#super-input");
    await toStandby(page);
    const refused = async () => {
      await toast(page).waitFor();
      assert.equal(await toast(page).locator(".toast-msg").innerText(), "已切到 standby-east，这里只读");
      assert.equal(await page.getByText("不确定送进去没有").count(), 0);
      await page.evaluate(() => document.querySelector("#toasts").replaceChildren());
    };
    await input.fill("停写时写的话");
    await input.press("Enter");
    await refused();
    assert.equal(await input.inputValue(), "停写时写的话");
    assert.equal(await page.locator("#super-thread .msg", { hasText: "停写时写的话" }).count(), 0);

    const option = page.locator("#super-thread .reply-opts:not(.settled-tray) [data-opt]:not([data-delegate]):visible").last(), label = await option.innerText();
    const id = await option.evaluate((el) => el.closest("[data-entry]").dataset.entry);
    await option.click();
    await refused();
    const again = page.locator(`#super-thread [data-entry="${id}"] [data-opt]`, { hasText: label }).first();
    assert.equal(await again.isEnabled(), true, "can be chosen again");

    await page.reload({ waitUntil: "networkidle" });
    await page.waitForFunction(() => document.querySelector("#super-input").value === "停写时写的话");
  });

  // Holds the answer to each message until release(), and notes what was sent.
  const holdSays = (page) => page.evaluate(() => {
    const before = window.fetch, held = [];
    window.says = [];
    window.release = () => held.splice(0).forEach((go) => go());
    window.fetch = async (input, init) => {
      if (new URL(String(input), location.href).pathname === "/api/super/say") {
        window.says.push(JSON.parse(init.body));
        if (window.__duomuDemoHA.role !== "primary") await new Promise((go) => held.push(go));
      }
      return before(input, init);
    };
  });
  const said = (page, n) => page.waitForFunction((want) => window.says.length === want, n);

  for (const width of [390, 1440]) test(`${width}: refused after the topic changed, a message still goes to its own topic`, async (t) => {
    const page = await open(t, { width, height: 860 }), input = page.locator("#super-input");
    const names = await (await page.waitForFunction(() => {
      const all = new Set([...document.querySelectorAll("#ptx-bar [data-ptx-filter]")].map((el) => el.dataset.ptxFilter).filter(Boolean));
      return all.size > 1 && [...all];
    })).jsonValue();
    const pick = (name) => press(page, `#ptx-bar [data-ptx-filter=${JSON.stringify(name)}]`);
    const [a, b] = names;
    await pick(a);
    await holdSays(page);
    await toStandby(page);
    await input.fill("写给第一个话题");
    await page.evaluate(() => document.querySelector("#super-composer").requestSubmit());
    await said(page, 1);
    await pick(b);
    await input.fill("第二个话题的草稿");
    await page.evaluate(() => window.release());
    await toast(page).waitFor();
    assert.equal(await input.inputValue(), "第二个话题的草稿");
    await pick(a);
    const bubble = page.locator("#super-thread > .mine", { hasText: "写给第一个话题" });
    await bubble.getByText("没送出").waitFor();
    assert.equal(await bubble.count(), 1);
    await setHA(page, null);
    await bubble.locator("[data-receipt-action]").first().click();
    if (await page.locator("#receipt-dialog[open]").count()) await page.locator("#receipt-dialog [data-receipt-action=retry], #receipt-dialog [data-receipt-action=resend]").first().click();
    await said(page, 2);
    const says = await page.evaluate(() => window.says);
    assert.deepEqual(says.map((s) => [s.text, s.topic]), [["写给第一个话题", a], ["写给第一个话题", a]]);
    assert.equal(says[0].client_id, says[1].client_id);
  });

  test("words typed while waiting stay after the refused ones, in the same topic", async (t) => {
    const page = await open(t, { width: 1440, height: 900 }), input = page.locator("#super-input");
    await holdSays(page);
    await toStandby(page);
    await input.fill("先发的");
    await input.press("Enter");
    await said(page, 1);
    await input.pressSequentially("后打的");
    await page.evaluate(() => window.release());
    await page.waitForFunction(() => document.querySelector("#super-input").value === "先发的\n后打的");
    await page.waitForTimeout(1500); // past the draft's own saves
    assert.equal(await input.inputValue(), "先发的\n后打的");
    assert.equal(await page.locator("#super-thread > .mine", { hasText: "先发的" }).count(), 0);
  });

  test("a refused message sent without the box stays in the chat", async (t) => {
    const page = await open(t, { width: 390, height: 844 }), input = page.locator("#super-input");
    await toStandby(page);
    await input.fill("我的草稿");
    await page.evaluate(() => document.querySelector("#super-composer")._sendText("AI 写好的回复", { includeReply: false }));
    await toast(page).waitFor();
    const bubble = page.locator("#super-thread > .mine", { hasText: "AI 写好的回复" });
    await bubble.getByText("没送出").waitFor();
    assert.equal(await input.inputValue(), "我的草稿");
  });

  test("a session keeps its message too", async (t) => {
    const page = await open(t, { width: 1440, height: 900 });
    const id = await page.evaluate(async () => (await (await fetch("/api/state")).json()).agents.find((a) => !a.machine && a.status === "idle").pane_id);
    await page.evaluate((pane) => { location.hash = "#/p/" + encodeURIComponent(pane); }, id);
    const input = page.locator("#input");
    await input.waitFor();
    await toStandby(page);
    await input.fill("给会话的话");
    await input.press("Enter");
    await toast(page).waitFor();
    assert.equal(await toast(page).locator(".toast-msg").innerText(), "已切到 standby-east，这里只读");
    await page.waitForFunction(() => document.querySelector("#input").value === "给会话的话");
  });

  test("a refusal right after the switch goes by its own lease, not the status read during it", async (t) => {
    const page = await open(t, { width: 390, height: 844, lang: "en" });
    await setHA(page, { role: "fenced", failover: { state: "switching", action: "drill", step: 3 } });
    await write(page);
    await toast(page).waitFor();
    assert.equal(await toast(page).innerText(), "Switching hubs · read-only for now");
    await page.waitForFunction(() => /switching/i.test(document.querySelector("#nav-devices").textContent)); // it has read that status
    // The page's next reads fail, so it still holds that status.
    await page.evaluate(() => { const before = window.fetch; window.fetch = (input, init) => String(input).includes("/api/ha/status") ? Promise.reject(new TypeError("cut")) : before(input, init); });
    await toStandby(page);
    await write(page);
    await page.waitForFunction(() => [...document.querySelectorAll("#toasts .toast-msg")].at(-1)?.textContent === "On standby-east · read-only");
  });

  test("no standby address or no settled hub: no button", async (t) => {
    const page = await open(t, { width: 1440, height: 900 });
    for (const [ha, text] of [
      [{ role: "standby" }, "这里是备站，只有主站能改。"],
      [{ role: "fenced" }, "主备状态还没确定，这里暂时不能改。"],
    ]) {
      await setHA(page, ha);
      await write(page);
      await page.waitForFunction((want) => [...document.querySelectorAll("#toasts .toast")].at(-1)?.textContent === want, text);
    }
  });

  test("an upload's raw refusal is put the same way", () => {
    assert.ok(read("web/app-ha.js").includes(JSON.stringify(RAW)), "the wording the page looks for is the hub's");
  });
});
