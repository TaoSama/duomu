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
  await page.waitForFunction(() => window.__duomuDemoHA);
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
const write = (page) => page.evaluate(() => document.querySelector("[data-ack]").click());
const toast = (page) => page.locator("#toasts .toast").last();
const chatBanner = (page) => page.locator("#ha-router-alert .ha-ta-row");
const openMenu = async (page) => {
  await page.evaluate(() => document.querySelector("#nav-devices").click());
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
        en ? "Now on standby-east. Read-only here." : "已切到 standby-east，这里只读");
      await toast(page).locator(".toast-act").click();
      assert.deepEqual(await page.evaluate(() => window.opened), [["https://standby-east.example.com", "_blank", "noopener"]]);

      await chatBanner(page).waitFor();
      assert.equal(await page.locator(".ha-top-alert:visible").count(), 1, "one notice");
      assert.deepEqual(await chatBanner(page).locator("button").allInnerTexts(), [en ? "Open standby" : "打开备站"]);
      const row = await chatBanner(page).evaluate((el) => ({ height: el.offsetHeight, over: document.documentElement.scrollWidth - innerWidth }));
      assert.ok(row.height <= 49 && row.over <= 0, `one line ${JSON.stringify(row)}`);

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
        if (new URL(String(input), location.href).pathname !== "/api/devices" || window.__duomuDemoHA.role === "primary") return res;
        const body = await res.json();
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
    await page.locator("#mx [data-machine-back]").tap();
    await setHA(page, null);
    await page.waitForFunction((gone) => { const el = document.querySelector("#dev-machines"); return el && !el.innerText.includes(gone); }, unseen);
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
