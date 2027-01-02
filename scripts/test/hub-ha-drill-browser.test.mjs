// The one-click drill on the page: what it asks, shows on the way and says in the end.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { after, before, describe, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";
import { DEMO_URL, launchChromium } from "./mobile-5tab-browser-harness.mjs";

let browser;
before(async () => { browser = await launchChromium(); });
after(async () => { await browser?.close(); });

const THERE = { epoch: 15, holder: "standby-east", holder_id: "ws-east", holder_url: "https://standby-east.example.com" };
const AT_STANDBY = { role: "fenced", lease: THERE, failover: { state: "standby", action: "drill", step: 4 } };

async function open(t, { width = 1440, height = 900, lang = "zh" } = {}) {
  const touch = width < 800;
  const context = await browser.newContext({ viewport: { width, height }, hasTouch: touch, isMobile: touch, serviceWorkers: "block", reducedMotion: "reduce" });
  t.after(() => context.close());
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context);
  await context.addInitScript((lg) => {
    localStorage.setItem("duomu.lang", JSON.stringify(lg));
    window.posted = [];
  }, lang);
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  const errors = [];
  page.on("pageerror", (err) => errors.push(err.message));
  t.after(() => assert.deepEqual(errors, [], "page errors"));
  await page.goto(`${DEMO_URL}?ha=ok&clean#/duomu`, { waitUntil: "networkidle" });
  await page.waitForFunction(() => window.__duomuDemoHA);
  // The hub's part is played by the test: it answers a drill with window.answer.
  await page.evaluate(() => {
    const demoFetch = window.fetch;
    window.fetch = async (input, init) => {
      const { pathname } = new URL(String(input), location.href);
      if (init?.method === "POST" && /^\/api\/ha\/(drill|failover)$/.test(pathname)) {
        window.posted.push([pathname, JSON.parse(init.body || "{}")]);
        if (window.onStart && pathname === "/api/ha/drill") Object.assign(window.__duomuDemoHA, window.onStart);
        const [status, body] = window.answer || [200, { ok: true, status: await (await demoFetch("/api/ha/status")).json() }];
        return Response.json(body, { status });
      }
      return demoFetch(input, init);
    };
  });
  return page;
}
const press = (page, selector) => page.waitForFunction((sel) => {
  const button = document.querySelector(sel);
  if (!button || button.disabled) return false;
  button.click();
  return true;
}, selector);
// The hub is in this state from now on, and the page has read it.
async function hub(page, { answers = true, ...state }) {
  await page.evaluate((v) => { window.__duomuDemoHA.warm_standbys[0].reachable = v; }, answers);
  await page.evaluate((next) => {
    const ha = window.__duomuDemoHA;
    window.normalHA ||= { role: ha.role, lease: ha.lease, failover: ha.failover, drill: undefined };
    Object.assign(ha, window.normalHA, next);
    window.dispatchEvent(new Event("focus"));
  }, state);
  if (!await page.locator("#ha-pop-sec-standby").isVisible()) await press(page, "#nav-devices");
  else { await press(page, "#nav-devices"); await press(page, "#nav-devices"); }
  await page.locator("#ha-pop-sec-standby").waitFor({ state: "visible" });
}
const ago = (ms) => new Date(Date.now() - ms).toISOString();
const block = (page) => page.locator("#ha-pop #ha-drill");
const says = async (page, text) => {
  await page.waitForFunction((want) => document.querySelector("#ha-pop #ha-drill")?.textContent.includes(want), text);
};
const choose = async (page, act) => { await press(page, "#ha-pop-more"); await press(page, `#ha-pop-menu [data-ha-act="${act}"]`); };

describe("one-click drill", { concurrency: 3 }, () => {
  test("the menu has both ways, and each one asks with its own difference", async (t) => {
    const page = await open(t);
    await hub(page, {});
    await press(page, "#ha-pop-more");
    const items = page.locator("#ha-pop-menu .foot-menu-item");
    assert.deepEqual(await items.allTextContents(), ["健康检查", "演练切主", "切到备站"]);
    assert.equal(await page.locator("#ha-pop-menu svg").count(), 0, "words only");
    await press(page, '#ha-pop-menu [data-ha-act="ask-drill"]');
    assert.match(await page.locator("#ask-text").textContent(), /自动切回/);
    assert.equal((await page.locator("#ask-text").textContent()).includes("上传"), false, "nothing is uploading");
    await page.locator("#ask [data-ask-cancel]").first().click();
    assert.deepEqual(await page.evaluate(() => window.posted), [], "cancelled");

    await page.evaluate(() => { window.duomuXfer.active = () => 1; });
    await choose(page, "ask-switch");
    const text = await page.locator("#ask-text").textContent();
    assert.match(text, /要你自己点“切回主服”/);
    assert.match(text, /有附件正在上传/);
    await page.locator("#ask-ok").click();
    await page.waitForFunction(() => window.posted.length === 1);
    const posted = await page.evaluate(() => window.posted);
    assert.equal(posted.length, 1);
    assert.equal(posted[0][0], "/api/ha/failover");
    const { op_id: opId, ...rest } = posted[0][1];
    assert.deepEqual(rest, { action: "drill", keep_alive: true });
    assert.equal(typeof opId, "string");
    assert.match(opId, /^[0-9a-z-]+$/i);
    assert.ok(opId.length >= 12, `expected non-trivial op_id, got ${opId}`);
  });

  test("it is shown from start to end, without a way to switch meanwhile", async (t) => {
    const page = await open(t);
    await hub(page, {});
    await choose(page, "ask-drill");
    const started_at = ago(0);
    await page.evaluate((at) => { window.onStart = { failover: { state: "preparing", action: "drill" }, drill: { stage: "go", started_at: at, left_ms: 158000 } }; }, started_at);
    await page.locator("#ask-ok").click();
    await says(page, "还能正常用，正在提前传数据");
    assert.deepEqual(await page.evaluate(() => window.posted), [["/api/ha/drill", {}]]);
    await says(page, "大约还要 15");
    assert.deepEqual(await page.locator("#ha-pop-menu .foot-menu-item").allTextContents(), ["健康检查"]);

    // The page follows by itself from here on.
    const state = (next) => page.evaluate((v) => Object.assign(window.__duomuDemoHA, v), next);
    await state({ ...AT_STANDBY, failover: { state: "preparing", action: "failback" }, drill: { stage: "stay", went: true, started_at, stay_ms: 42000 } });
    await says(page, "这里只能看，约 4");
    const banner = page.locator("#ha-router-alert");
    const at = await banner.locator("[data-drill-short]").textContent();
    await page.waitForFunction((old) => document.querySelector("#ha-router-alert [data-drill-short]").textContent !== old, at);
    assert.equal(await page.locator('#ha-pop-menu [data-ha-act="ask-failback"]').count(), 0);
    await state({ drill: { stage: "stay", went: true, started_at, stay_ms: 1 } });
    await says(page, "马上自动切回");
    await state({ failover: { state: "switching", action: "failback", step: 1 }, drill: { stage: "back", went: true, started_at } });
    await says(page, "暂时不能写，正在切回主服");
    await state({ role: "primary", lease: { epoch: 16, holder: "hub-primary", holder_id: "primary" }, failover: { state: "idle" },
      drill: { stage: "done", went: true, started_at, ended_at: ago(0), go_ms: 4600, back_ms: 1500 } });
    await says(page, "演练通过，两次各停写 4.6 秒和 1.5 秒");
    await page.locator("#toasts .toast", { hasText: "可以正常用了，已切回主服" }).waitFor();
    await block(page).locator('[data-ha-act="close-drill"]').click();
    await block(page).waitFor({ state: "detached" });
  });

  test("a drill that may not start says why", async (t) => {
    const page = await open(t);
    await hub(page, {});
    for (const [reason, text] of [["ai", "/ai"], ["upgrade", "发版"], ["behind", "没跟上"], ["unreachable", "联系不上备站"]]) {
      await page.evaluate((r) => {
        document.querySelectorAll("#toasts .toast").forEach((x) => x.remove());
        window.answer = [409, { error: "the drill does not start", code: "drill_refused", reason: r }];
      }, reason);
      await choose(page, "ask-drill");
      await page.locator("#ask-ok").click();
      const toast = page.locator("#toasts .toast", { hasText: "演练没开始" });
      await toast.waitFor();
      const said = await toast.textContent();
      assert.ok(said.includes("一直在主服") && said.includes(text), said);
    }
  });

  for (const [lang, view] of [["zh", { width: 390, height: 844 }], ["en", { width: 390, height: 844 }], ["zh", {}]]) {
    test(`not back on the primary: ${lang} ${view.width || 1440}`, async (t) => {
      const page = await open(t, { ...view, lang });
      const drill = (more) => ({ went: true, started_at: ago(0), ...more });
      const zh = lang === "zh";
      const row = page.locator("#ha-pop-warm-row");
      await hub(page, { ...AT_STANDBY, answers: false, drill: drill({ stage: "back", retry_ms: 185_000 }) });
      await says(page, zh ? "已自动重试 3 分钟" : "has not answered for 3 min");
      assert.equal(await row.locator(".dot.bad").count(), 1, "it does not look online");
      assert.equal(/ms|运行中|Active/.test(await row.textContent()), false, await row.textContent());
      await hub(page, { ...AT_STANDBY, answers: true, drill: drill({ stage: "back", retry_ms: 16 * 60_000 }) });
      await says(page, zh ? "请先恢复备站那台电脑" : "Bring the standby and its network back first");
      // A stale successful probe must not override the drill's failed attempts.
      assert.equal(await row.locator(".dot.bad").count(), 1);
      assert.equal(await row.locator("small").textContent(), zh ? "联系不上" : "Unreachable");
      assert.doesNotMatch(await row.textContent(), /ms|运行中|Active/);
      await hub(page, { ...AT_STANDBY, drill: drill({ stage: "stopped", reason: "switch", ended_at: ago(0) }) });
      await says(page, zh ? "没有自动切回，现在停在备站" : "did not switch back and is still on the standby");
      assert.match(await row.textContent(), zh ? /运行中/ : /Active/);
      await block(page).locator('[data-ha-act="ask-failback"]').click();
      await page.locator("#ask[open]").waitFor();
      await page.locator("#ask [data-ask-cancel]").first().click();
      await hub(page, { role: "fenced", lease: THERE, failover: { state: "uncertain", action: "failback", step: 1, standby_role: "standby", actions: ["failback"] },
        drill: drill({ stage: "stopped", reason: "unclear", ended_at: ago(0) }) });
      await says(page, zh ? "先别再点切换" : "Do not switch again");
      assert.equal(await block(page).locator("button").count(), 0);
      assert.equal(await page.locator("#ha-router-alert").isVisible(), false);
      const [doc, anchor] = (await block(page).locator("a").getAttribute("href")).split("/blob/main/")[1].split("#");
      assert.ok(readFileSync(new URL("../../" + doc, import.meta.url), "utf8").includes(`<a id="${anchor}"></a>`), "the link leads to the section");
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > innerWidth), false, "no sideways scrolling");
      if (lang === "en") assert.equal(/[一-鿿]/.test(await block(page).textContent()), false);
    });
  }

  for (const lang of ["zh", "en"]) test(`the questions fit a phone: ${lang}`, async (t) => {
    const page = await open(t, { width: 390, height: 844, lang });
    await hub(page, {});
    await page.evaluate(() => { window.duomuXfer.active = () => 1; });
    for (const act of ["ask-drill", "ask-switch"]) {
      await choose(page, act);
      const got = await page.locator("#ask").evaluate((dlg) => ({
        scrolls: dlg.scrollHeight > dlg.clientHeight + 1, height: dlg.getBoundingClientRect().height,
        lines: [...dlg.querySelectorAll("#ask-ok, [data-ask-cancel]")].filter((b) => b.textContent.trim()).map((b) => {
          const range = document.createRange(); range.selectNodeContents(b);
          return new Set([...range.getClientRects()].map((r) => Math.round(r.top))).size;
        }),
      }));
      assert.ok(!got.scrolls && got.height < 600 && got.lines.every((n) => n === 1), `${act}: ${JSON.stringify(got)}`);
      await page.locator("#ask [data-ask-cancel]").first().click();
    }
  });
});
