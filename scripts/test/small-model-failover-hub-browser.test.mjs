// The fallback card against the real hub: every request the page makes is
// answered by the Go handlers, and the demo has to answer the same way.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";
import { launchChromium } from "./mobile-5tab-browser-harness.mjs";
import { startSmallModelHub } from "./small-model-fixture-hub.mjs";

const API = "/api/ext/small-model/failover";
const CARD = "#sm-failover-settings";
const FAST = { id: "sm_demo_fast", name: "轻量网关", protocol: "openai_chat", models: ["gpt-luna-mini", "gpt-fast-nano"], default_model: "gpt-luna-mini", api_key: "fixture" };
const ALT = { id: "sm_demo_alt", name: "备用推理网关", protocol: "openai_chat", models: ["claude-haiku-fast"], default_model: "claude-haiku-fast", api_key: "fixture" };
const SLOT_ALT = { id: "fb_1", enabled: true, provider_id: ALT.id, model: "claude-haiku-fast" };
const SLOT_NANO = { id: "fb_2", enabled: true, provider_id: FAST.id, model: "gpt-fast-nano" };
const PRIMARY = { provider_id: FAST.id, model: "gpt-luna-mini" };
const policy = (extra) => ({ version: 0, enabled: true, base_cooldown_minutes: 15, auto_restore: true, chain: [SLOT_ALT, SLOT_NANO], ...extra });

let browser, hub;
before(async () => {
  browser = await launchChromium();
  hub = await startSmallModelHub();
});
after(async () => { await browser?.close(); await hub?.stop(); });

const saved = async () => (await hub.api(API)).data.policy;
async function otherDevice(change) {
  const now = await saved();
  const res = await hub.api(API, { chain: [], ...now, ...change(now) });
  assert.equal(res.status, 200, JSON.stringify(res.data));
}

async function open(t, { providers = [FAST, ALT], start, lang = "zh", width = 1440, clock = false } = {}) {
  await hub.control({ reset: providers });
  if (start) assert.equal((await hub.api(API, start)).status, 200);
  const context = await browser.newContext({
    viewport: { width, height: 900 }, serviceWorkers: "block", reducedMotion: "reduce",
    locale: lang === "en" ? "en-US" : "zh-CN", isMobile: width <= 760, hasTouch: width <= 760,
  });
  t.after(() => context.close());
  await context.addCookies([{ name: hub.cookie, value: hub.token, url: hub.origin }]);
  await context.addInitScript((lg) => localStorage.setItem("duomu.lang", JSON.stringify(lg)), lang);
  const page = await context.newPage(), errors = [], requests = [];
  page.setDefaultTimeout(8000);
  page.on("pageerror", (err) => errors.push(err.message));
  t.after(() => assert.deepEqual(errors, [], "page errors"));
  page.on("request", (req) => {
    const route = new URL(req.url()).pathname;
    if (route.startsWith(API)) requests.push({ route: route.slice(API.length), method: req.method(), body: req.postDataJSON() });
  });
  if (clock) await page.clock.install();
  await page.goto(`${hub.origin}/#/auto/hooks/ext/small-model`);
  await page.locator('[data-sm-field="name"], .mt-empty').first().waitFor();
  if (providers.length) await page.locator(CARD).waitFor();
  const card = page.locator(CARD);
  return {
    page, card, requests,
    posts: (route = "") => requests.filter((r) => r.method === "POST" && r.route === route).map((r) => r.body),
    row: (n) => card.locator(".fb-row").nth(n - 1),
    act: (name) => card.locator(`[data-sm-fb-action="${name}"]`),
    toggle: card.locator("[data-sm-fb-enabled]"),
    toast: (text) => page.locator("#toasts", { hasText: text }).waitFor(),
    leaveAndReturn: async () => {
      await page.evaluate(() => { location.hash = "#/auto/hooks"; });
      await card.waitFor({ state: "detached" });
      await page.evaluate(() => { location.hash = "#/auto/hooks/ext/small-model"; });
      await card.waitFor();
    },
  };
}
async function openMenu(ui, select) {
  const button = select.locator("xpath=following-sibling::button[1]");
  // A scroll closes an open picker, also the one a click makes to reach it.
  await button.scrollIntoViewIfNeeded();
  await ui.page.waitForTimeout(50);
  await button.click();
  return ui.page.locator("#pick-pop");
}
async function pick(ui, select, value) {
  const menu = await openMenu(ui, select);
  const index = await select.evaluate((el, v) => [...el.options].findIndex((o) => o.value === v), value);
  await menu.locator(`.po[data-i="${index}"]`).click();
}
const until = async (check, what) => {
  for (const end = Date.now() + 8000; Date.now() < end;) {
    if (await check()) return;
    await new Promise((resolve) => setTimeout(resolve, 40));
  }
  assert.fail(`timed out: ${what}`);
};
const savedAs = (check, what) => until(async () => check(await saved()), what);
const fieldValues = (ui, field) => ui.card.locator(`[data-sm-fb-field="${field}"]`).evaluateAll((all) => all.map((s) => s.value));
const statuses = (ui) => ui.card.locator(".fb-status").allTextContents();

test("someone without backups sees one row; the first save, more edits and a reload all reach the hub", async (t) => {
  const ui = await open(t);
  assert.equal((await ui.card.innerText()).trim().replace(/\s+/g, " "), "备用通道 添加");
  assert.equal(await ui.toggle.isChecked(), false);
  assert.ok((await ui.card.boundingBox()).height < 80);

  await ui.act("add").click();
  await savedAs((p) => p.version === 1 && p.chain?.length === 1, "the first save");
  const [first] = ui.posts();
  assert.deepEqual(Object.keys(first).sort(), ["auto_restore", "base_cooldown_minutes", "chain", "enabled", "version"]);
  await ui.toggle.click();
  await ui.act("add").click();
  await pick(ui, ui.card.locator('[data-sm-fb-policy="base_cooldown_minutes"]'), "60");
  await pick(ui, ui.card.locator('[data-sm-fb-policy="auto_restore"]'), "prompt");
  await ui.row(2).locator('[data-sm-fb-action="up"]').click();
  await savedAs((p) => p.version === 6, "five more saves");
  const now = await saved();
  assert.deepEqual([now.enabled, now.base_cooldown_minutes, now.auto_restore], [true, 60, false]);
  assert.deepEqual(now.chain.map((s) => s.model), ["gpt-fast-nano", "gpt-luna-mini"]);

  await ui.page.reload();
  await ui.row(2).waitFor();
  assert.equal(await ui.toggle.isChecked(), true);
  assert.deepEqual(await fieldValues(ui, "model"), ["gpt-fast-nano", "gpt-luna-mini"]);
  assert.equal(await ui.card.locator('[data-sm-fb-policy="base_cooldown_minutes"]').inputValue(), "60");
});

test("without a provider and backups the page stays as it was", async (t) => {
  const ui = await open(t, { providers: [] });
  await until(() => ui.requests.length > 0, "the policy is read");
  assert.equal(await ui.card.isVisible(), false);
});

test("a saved but switched off chain stays editable", async (t) => {
  const ui = await open(t, { start: policy({ enabled: false }) });
  assert.equal(await ui.card.locator(".fb-row").count(), 2);
  await ui.row(1).locator('[data-sm-fb-field="enabled"]').click();
  await savedAs((p) => p.chain[0].enabled === false && !p.enabled, "the edit");
});

test("opening, returning and the end of a cooldown read the running state again", async (t) => {
  const ui = await open(t, { start: policy(), clock: true });
  assert.equal(await ui.card.locator(".fb-cooldown").count(), 0);
  await hub.control({ answers: { [PRIMARY.model]: { status: 429 } }, call: PRIMARY });
  await ui.leaveAndReturn();
  const bar = ui.card.locator(".fb-cooldown");
  await bar.waitFor();
  assert.match(await bar.innerText(), /轻量网关 \/ gpt-luna-mini 冷却至 .+ · 当前由备用 #1（备用推理网关）接管/);
  const note = ui.page.locator(".sm-ext-takeover-note");
  assert.equal(await note.innerText(), "轻量网关 / gpt-luna-mini 冷却中 · 备用 #1 接管");
  assert.deepEqual(await statuses(ui), ["接管中", "未检测"]);
  await hub.control({ ahead_minutes: 16 });
  await ui.page.clock.fastForward("16:00");
  await bar.waitFor({ state: "detached" });
  assert.equal(await note.count(), 0);
});

test("a slow read cannot undo an edit made meanwhile", async (t) => {
  const ui = await open(t, { start: policy() });
  let release;
  const held = new Promise((resolve) => { release = resolve; });
  await ui.page.route(`**${API}`, async (route) => {
    if (route.request().method() !== "GET") return route.continue();
    const response = await route.fetch();
    await held;
    await route.fulfill({ response });
  }, { times: 1 });
  await ui.page.evaluate(() => document.dispatchEvent(new Event("visibilitychange")));
  await ui.toggle.click();
  await savedAs((p) => !p.enabled, "the edit");
  release();
  await ui.page.waitForTimeout(300);
  assert.equal(await ui.toggle.isChecked(), false);
});

const OUTDATED = "设置刚在别处改过，已更新，请再点一次";
// Another device saves in the moment between this page's click and its request.
async function overtakeNextSave(ui, change) {
  let done = false;
  await ui.page.route(`**${API}`, async (route) => {
    if (done || route.request().method() !== "POST") return route.fallback();
    done = true;
    await otherDevice(change);
    await route.continue();
  });
}

test("a conflict shows the latest settings, keeps the provider form and repeats nothing", async (t) => {
  const ui = await open(t, { start: policy() });
  const name = ui.page.locator('[data-sm-field="name"]'), model = ui.page.locator("[data-sm-add-model-input]");
  await name.fill("typed name");
  await model.fill("half-typed-model");
  await otherDevice(() => ({ base_cooldown_minutes: 30, auto_restore: false }));
  await ui.toggle.click();
  await ui.toast(OUTDATED);
  assert.equal(await ui.toggle.isChecked(), true, "the latest setting is on screen");
  assert.equal(await ui.card.locator('[data-sm-fb-policy="base_cooldown_minutes"]').inputValue(), "30");
  assert.deepEqual([await name.inputValue(), await model.inputValue()], ["typed name", "half-typed-model"]);
  assert.equal(await ui.card.locator(".fb-cooldown").count(), 0);
  await ui.page.waitForTimeout(300);
  assert.deepEqual([(await saved()).version, ui.posts().length], [2, 1], "nothing was sent again");
  await ui.toggle.click();
  await savedAs((p) => p.version === 3 && !p.enabled, "the second click");
  const now = await saved();
  assert.deepEqual([now.base_cooldown_minutes, now.auto_restore], [30, false]);
});

test("a backup added on both devices stays off once it is switched off here", async (t) => {
  const ui = await open(t, { start: policy({ chain: [SLOT_NANO] }) });
  await overtakeNextSave(ui, (p) => ({ chain: [...p.chain, { id: "fb_theirs", enabled: true, ...PRIMARY }] }));
  await ui.act("add").click();
  await ui.toast(OUTDATED);
  assert.equal(await ui.card.locator(".fb-row").count(), 2);
  await ui.row(2).locator('[data-sm-fb-field="enabled"]').click();
  await savedAs((p) => p.version === 3, "switching it off");
  assert.deepEqual((await saved()).chain.map((s) => [s.id, s.enabled]), [["fb_2", true], ["fb_theirs", false]]);
  assert.equal(await ui.row(2).locator('[data-sm-fb-field="enabled"]').isChecked(), false);
});

test("two conflicts in a row cannot leave the same backup twice", async (t) => {
  const third = { id: "sm_demo_third", name: "Third", protocol: "openai_chat", models: ["m-a", "m-b", "m-c"], default_model: "m-a", api_key: "fixture" };
  const ui = await open(t, { providers: [third], start: policy({ chain: [{ id: "fb_1", enabled: true, provider_id: third.id, model: "m-a" }, { id: "fb_2", enabled: true, provider_id: third.id, model: "m-b" }] }) });
  const first = ui.row(1).locator('[data-sm-fb-field="model"]');
  await overtakeNextSave(ui, () => ({ base_cooldown_minutes: 30 }));
  await pick(ui, first, "m-c");
  await ui.toast(OUTDATED);
  assert.deepEqual(await fieldValues(ui, "model"), ["m-a", "m-b"]);
  await overtakeNextSave(ui, (p) => ({ auto_restore: false, chain: p.chain.map((s) => s.id === "fb_2" ? { ...s, model: "m-c" } : s) }));
  await pick(ui, first, "m-c");
  await until(async () => (await fieldValues(ui, "model")).join() === "m-a,m-c", "the other device's pick");
  assert.equal(await first.locator('option[value="m-c"]').evaluate((o) => o.disabled), true);
  const now = await saved();
  assert.deepEqual([now.version, now.base_cooldown_minutes, now.auto_restore, now.chain.map((s) => s.model)], [3, 30, false, ["m-a", "m-c"]]);
});

test("a new backup keeps the place it was given, on either device", async (t) => {
  const ui = await open(t, { start: policy({ chain: [SLOT_ALT] }) });
  await overtakeNextSave(ui, () => ({ base_cooldown_minutes: 30 }));
  await ui.act("add").click();
  await ui.toast(OUTDATED);
  await ui.act("add").click();
  await ui.row(2).locator('[data-sm-fb-action="up"]').click();
  await savedAs((p) => p.chain.map((s) => s.model).join() === "gpt-luna-mini,claude-haiku-fast", "the new one first");

  await overtakeNextSave(ui, (p) => ({ chain: [SLOT_NANO, ...p.chain] }));
  await ui.row(2).locator('[data-sm-fb-action="up"]').click();
  const theirs = "gpt-fast-nano,gpt-luna-mini,claude-haiku-fast";
  await until(async () => (await fieldValues(ui, "model")).join() === theirs, "their order on screen");
  assert.equal((await saved()).chain.map((s) => s.model).join(), theirs);
});

const PROVIDERS = "/api/ext/small-model/providers";
const baseURL = async () => (await hub.api(PROVIDERS)).data.providers[0].base_url;
const deleteElsewhere = async (id) => assert.equal((await hub.api(`${PROVIDERS}/${id}/delete`, {})).status, 200);
async function createElsewhere(name) {
  const res = await hub.api(PROVIDERS, { name, protocol: "openai_chat", base_url: await baseURL(), models: ["z"], default_model: "z", api_key: "fixture" });
  assert.equal(res.status, 200, JSON.stringify(res.data));
  return res.data.provider.id;
}

test("adding and picking offer what the other device left, not what this page once read", async (t) => {
  const ui = await open(t, { providers: [ALT, FAST], start: policy({ chain: [] }) });
  await ui.page.locator('[data-sm-field="name"]').fill("typed name");
  const firstOffered = (await hub.api(PROVIDERS)).data.providers[0].id, left = [ALT.id, FAST.id].find((id) => id !== firstOffered);
  await deleteElsewhere(firstOffered);
  await ui.act("add").click();
  await savedAs((p) => p.chain?.length === 1, "the added backup");
  assert.equal((await saved()).chain[0].provider_id, left);
  assert.deepEqual(await statuses(ui), ["未检测"]);

  // A provider created elsewhere shows up in the menu while it is open …
  const select = ui.row(1).locator('[data-sm-fb-field="provider_id"]'), menu = ui.page.locator("#pick-pop");
  const east = await createElsewhere("East");
  await select.locator("xpath=following-sibling::button[1]").click();
  const eastOption = menu.locator(".po", { hasText: "East" });
  await eastOption.waitFor();
  // … and one deleted while the menu is open cannot be picked any more.
  await deleteElsewhere(east);
  const before = ui.posts().length;
  await eastOption.click();
  await ui.toast(OUTDATED);
  assert.deepEqual([ui.posts().length, await fieldValues(ui, "provider_id")], [before, [left]]);
  assert.equal(await select.locator("option").count(), 1);
  assert.equal(await ui.page.locator('[data-sm-field="name"]').inputValue(), "typed name");
});

// Both providers offer the same models, so an old choice also fits the new provider.
const NORTH = { id: "sm_north", name: "North", protocol: "openai_chat", models: ["a", "b", "d"], default_model: "a", api_key: "fixture" };
const SOUTH = { ...NORTH, id: "sm_south", name: "South", models: ["c", "d"], default_model: "c" };
const NORTH_A = { id: "fb_1", enabled: true, provider_id: NORTH.id, model: "a" }, NORTH_B = { ...NORTH_A, id: "fb_2", model: "b" };
// Opens the menu and lets the refresh that comes with it finish.
const openSettledMenu = async (ui, select) => {
  const [menu] = await Promise.all([openMenu(ui, select), ui.page.waitForResponse((res) => res.url().endsWith(PROVIDERS))]);
  await ui.page.waitForTimeout(100);
  return menu;
};

test("a model picked for one provider is not saved to the one another device chose meanwhile", async (t) => {
  const ui = await open(t, { providers: [NORTH, SOUTH], start: policy({ chain: [NORTH_A] }) });
  const model = ui.row(1).locator('[data-sm-fb-field="model"]');
  const menu = await openSettledMenu(ui, model);
  await otherDevice(() => ({ chain: [{ ...NORTH_A, provider_id: SOUTH.id, model: "c" }] }));
  await menu.locator(".po", { hasText: /^\s*d\s*$/ }).click();
  await ui.page.waitForTimeout(800);
  const now = await saved();
  assert.deepEqual([now.version, now.chain[0].provider_id, now.chain[0].model], [2, SOUTH.id, "c"], "the other device's choice stands");
  assert.equal(ui.posts().length, 0);
  await ui.toast(OUTDATED);
  assert.deepEqual([await fieldValues(ui, "provider_id"), await fieldValues(ui, "model")], [[SOUTH.id], ["c"]]);
  await pick(ui, model, "d");
  await savedAs((p) => p.version === 3 && p.chain[0].provider_id === SOUTH.id && p.chain[0].model === "d", "picking again");

  // The same goes for a change elsewhere in the settings. The list shows the saved model again.
  await openSettledMenu(ui, model);
  await otherDevice(() => ({ base_cooldown_minutes: 30 }));
  await menu.locator(".po", { hasText: "c" }).click();
  await until(async () => await ui.card.locator('[data-sm-fb-policy="base_cooldown_minutes"]').inputValue() === "30", "the latest settings");
  await ui.page.waitForTimeout(300);
  assert.deepEqual([(await saved()).version, ui.posts().length, await fieldValues(ui, "model")], [4, 1, ["d"]]);
});

for (const width of [1440, 390]) {
  test(`an open menu keeps its focused option while the page refreshes (${width}px)`, async (t) => {
    const ui = await open(t, { providers: [NORTH, SOUTH], start: policy({ chain: [NORTH_A, NORTH_B] }), width, clock: true });
    const menu = await openSettledMenu(ui, ui.row(1).locator('[data-sm-fb-field="model"]'));
    const focused = () => ui.page.evaluate(() => document.activeElement.querySelector(".pl > span")?.textContent);
    await ui.page.keyboard.press("ArrowDown");
    assert.equal(await focused(), "d");
    // The new model moves d to another place in the list.
    const north = (await hub.api(PROVIDERS)).data.providers.find((p) => p.id === NORTH.id);
    assert.equal((await hub.api(PROVIDERS, { ...north, models: ["z", ...NORTH.models] })).status, 200);
    await otherDevice((p) => ({ chain: [p.chain[0], { ...p.chain[1], enabled: false }] }));
    await ui.page.clock.fastForward("01:01");
    await until(async () => (await statuses(ui))[1] === "已停用", "the refresh");
    assert.equal(await menu.locator(".po").count(), 4);
    assert.equal(await focused(), "d");
    // Once the row itself changes, its open menu is outdated.
    await otherDevice((p) => ({ chain: [{ ...p.chain[0], provider_id: SOUTH.id, model: "c" }, p.chain[1]] }));
    await ui.page.clock.fastForward("01:01");
    await ui.toast(OUTDATED);
    assert.equal(await menu.isVisible(), false);
    assert.equal(ui.posts().length, 0);
  });
}

for (const [what, change] of [
  ["switched off", ([a, b]) => [{ ...a, enabled: false }, b]],
  ["moved", ([a, b]) => [b, a]],
]) {
  test(`an open menu closes once another device has ${what} its row`, async (t) => {
    const ui = await open(t, { providers: [NORTH, SOUTH], start: policy({ chain: [NORTH_A, NORTH_B] }), clock: true });
    const menu = await openSettledMenu(ui, ui.row(1).locator('[data-sm-fb-field="model"]'));
    await otherDevice((p) => ({ chain: change(p.chain) }));
    const theirs = await saved();
    await ui.page.clock.fastForward("01:01");
    await ui.toast(OUTDATED);
    assert.equal(await menu.isVisible(), false);
    assert.equal(await ui.page.locator("#toasts .toast", { hasText: OUTDATED }).count(), 1);
    assert.deepEqual([await saved(), ui.posts().length], [theirs, 0]);
  });
}

// Holds back the answers to this page's requests until the returned function is called.
async function slowNetwork(ui, method) {
  let release;
  const held = new Promise((resolve) => { release = resolve; });
  await ui.page.route(`**${API}`, async (route) => {
    if (route.request().method() === method) await held;
    await route.fallback();
  });
  return release;
}
const outdatedToasts = (ui) => ui.page.locator("#toasts .toast", { hasText: OUTDATED }).count();

for (const method of ["GET", "POST"]) {
  test(`the last of two quick picks is saved, and neither counts as another device's (slow ${method})`, async (t) => {
    const ui = await open(t, { providers: [{ ...NORTH, models: ["a", "b", "d", "e"] }], start: policy({ chain: [NORTH_A, NORTH_B] }) });
    const model = ui.row(1).locator('[data-sm-fb-field="model"]');
    const release = await slowNetwork(ui, method);
    await pick(ui, model, "d");
    if (method === "POST") await until(() => ui.posts().length === 1, "the first save is on its way");
    await pick(ui, model, "e");
    await ui.page.waitForTimeout(200);
    release();
    await savedAs((p) => p.chain[0].model === "e", "the last pick");
    await ui.page.waitForTimeout(300);
    assert.deepEqual([(await saved()).chain.map((s) => s.model), await fieldValues(ui, "model"), await outdatedToasts(ui)], [["e", "b"], ["e", "b"], 0]);
  });
}

test("a pick and other edits made while it waits are all saved", async (t) => {
  const ui = await open(t, { providers: [{ ...NORTH, models: ["a", "b", "d", "e"] }], start: policy({ chain: [NORTH_A, NORTH_B] }) });
  const release = await slowNetwork(ui, "GET");
  await pick(ui, ui.row(1).locator('[data-sm-fb-field="model"]'), "d");
  await pick(ui, ui.row(2).locator('[data-sm-fb-field="model"]'), "e");
  await pick(ui, ui.card.locator('[data-sm-fb-policy="base_cooldown_minutes"]'), "30");
  release();
  await savedAs((p) => p.base_cooldown_minutes === 30 && p.chain.map((s) => s.model).join() === "d,e", "all three");
  await ui.page.waitForTimeout(300);
  assert.equal(await outdatedToasts(ui), 0);
});

test("two quick picks still give way to another device's change", async (t) => {
  const ui = await open(t, { providers: [{ ...NORTH, models: ["a", "b", "d", "e"] }], start: policy({ chain: [NORTH_A, NORTH_B] }) });
  const model = ui.row(1).locator('[data-sm-fb-field="model"]');
  const release = await slowNetwork(ui, "GET");
  await pick(ui, model, "d");
  await pick(ui, model, "e");
  await otherDevice(() => ({ base_cooldown_minutes: 30 }));
  release();
  await ui.toast(OUTDATED);
  await ui.page.waitForTimeout(300);
  assert.deepEqual([(await saved()).version, ui.posts().length, await fieldValues(ui, "model"), await outdatedToasts(ui)], [2, 0, ["a", "b"], 1]);
});

test("a conflict with a provider created elsewhere shows that provider, not an unbound backup", async (t) => {
  const ui = await open(t, { start: policy() });
  const east = await createElsewhere("East");
  await otherDevice((p) => ({ chain: [{ ...p.chain[0], provider_id: east, model: "z" }, p.chain[1]] }));
  await ui.toggle.click();
  await ui.toast(OUTDATED);
  assert.deepEqual(await fieldValues(ui, "provider_id"), [east, FAST.id]);
  assert.deepEqual(await statuses(ui), ["未检测", "未检测"]);
});

test("an open page notices takeovers by itself, and a restored one costs no request", async (t) => {
  const ui = await open(t, { start: policy({ auto_restore: false }), clock: true });
  const bar = ui.card.locator(".fb-cooldown"), note = ui.page.locator(".sm-ext-takeover-note");
  await hub.control({ answers: { [PRIMARY.model]: { status: 429 } }, call: PRIMARY });
  await hub.control({ ahead_minutes: 16, answers: {} });
  await ui.page.clock.fastForward("01:01");
  await bar.waitFor();
  assert.match(await note.innerText(), /待切回/);
  // Another device restores the primary. The button here is out of date now.
  assert.equal((await hub.api(`${API}/restore`, PRIMARY)).data.restored, true);
  const { calls } = await hub.control({});
  await ui.card.getByRole("button", { name: "试探并切回" }).click();
  await bar.waitFor({ state: "detached" });
  assert.equal(await note.count(), 0);
  assert.deepEqual([ui.posts("/restore"), ui.posts("/probe-primary")], [[], []]);
  assert.deepEqual((await hub.control({})).calls, calls, "no model was called");

  // Without a click the next look is enough. A hidden page waits until it is back.
  await hub.control({ answers: { [PRIMARY.model]: { status: 429 } }, call: PRIMARY });
  const show = (hidden) => ui.page.evaluate((value) => {
    Object.defineProperty(document, "hidden", { configurable: true, value });
    document.dispatchEvent(new Event("visibilitychange"));
  }, hidden);
  await show(true);
  const reads = ui.requests.length;
  await ui.page.clock.fastForward("05:00");
  await ui.page.waitForTimeout(300);
  assert.equal(ui.requests.length, reads, "a hidden page does not ask");
  await show(false);
  await bar.waitFor();
  await hub.control({ ahead_minutes: 40, answers: {} });
  assert.equal((await hub.api(`${API}/restore`, PRIMARY)).data.restored, true);
  await ui.page.clock.fastForward("01:01");
  await bar.waitFor({ state: "detached" });
});

test("a failed save keeps the edits, and one whose answer got lost counts as saved", async (t) => {
  const ui = await open(t, { start: policy() });
  await ui.page.route(`**${API}`, (route) => route.request().method() === "POST" ? route.fulfill({ status: 500, json: { error: "disk full" } }) : route.continue(), { times: 1 });
  await ui.toggle.click();
  await ui.act("retry").waitFor();
  assert.match(await ui.card.locator(".fb-cooldown").innerText(), /改动未保存 · disk full/);
  assert.equal(await ui.toggle.isChecked(), false);
  await ui.act("retry").click();
  await savedAs((p) => !p.enabled, "the retry");
  await ui.act("retry").waitFor({ state: "detached" });

  let failed = false;
  await ui.page.route(`**${API}`, async (route) => {
    if (route.request().method() !== "POST" || failed) return route.continue();
    failed = true;
    await route.fetch();
    await route.abort();
  });
  await ui.toggle.click();
  await savedAs((p) => p.enabled && p.version === 3, "the save without an answer");
  await until(async () => failed && !await ui.act("retry").count(), "the notice goes away");
  assert.equal(await ui.toggle.isChecked(), true);
});

test("the provider form keeps its nodes, text and key while the backups change", async (t) => {
  const ui = await open(t, { start: policy() });
  const marker = "TYPED-NOT-SAVED";
  const name = ui.page.locator('[data-sm-field="name"]'), secret = ui.page.locator('[data-sm-field="api_key"]'), model = ui.page.locator("[data-sm-add-model-input]");
  await secret.fill(marker);
  await model.fill("half-typed-model");
  await name.evaluate((el) => { window.nameNode = el; });
  await ui.page.route(`**${API}`, async (route) => { await new Promise((r) => setTimeout(r, 300)); await route.continue(); });
  await ui.row(2).locator('[data-sm-fb-action="up"]').click();
  await name.focus();
  await name.fill("typed-while-saving");
  await savedAs((p) => p.version === 2, "the save");
  await ui.page.waitForTimeout(400);
  assert.equal(await name.evaluate((el) => el === document.activeElement), true);
  await ui.act("check").click();
  await ui.toast("检测完成");
  assert.deepEqual([await name.inputValue(), await secret.inputValue(), await model.inputValue()], ["typed-while-saving", marker, "half-typed-model"]);
  assert.equal(await name.evaluate((el) => el === window.nameNode), true);
  assert.equal((await ui.page.content()).includes(marker), false, "the typed key is in the page's HTML");
  assert.equal(JSON.stringify(ui.requests).includes(marker), false);
  // The form's own redraw keeps the typed key without writing it into the markup.
  await ui.page.locator("[data-sm-add-model]").click();
  assert.equal(await secret.inputValue(), marker);
  assert.equal((await ui.page.content()).includes(marker), false);
  await ui.page.locator("[data-sm-save]").click();
  await ui.toast("提供方已保存");
  assert.equal(await secret.inputValue(), "", "a saved key leaves the form");
});

test("a check shows this result, not an older healthy one, until the slot changes", async (t) => {
  const ui = await open(t, { start: policy() });
  await ui.act("check").click();
  await until(async () => (await statuses(ui)).join() === "可用,可用", "both healthy");
  // 400 is the request's fault: the hub does not record it for the target.
  await hub.control({ answers: { "claude-haiku-fast": { status: 400 }, "gpt-fast-nano": { status: 400 } } });
  await ui.act("check").click();
  await until(async () => (await statuses(ui)).join() === "检测失败,检测失败", "both failed");
  assert.deepEqual((await hub.api(API)).data.slots.map((s) => s.status), ["healthy", "healthy"]);
  assert.match(await ui.row(1).locator(".fb-status span").getAttribute("title"), /400/);
  await pick(ui, ui.row(2).locator('[data-sm-fb-field="model"]'), "gpt-luna-mini");
  await until(async () => (await statuses(ui)).join() === "检测失败,未检测", "the result belonged to the old model");
});

test("the check and probe buttons work once at a time and get their label back", async (t) => {
  const ui = await open(t, { start: policy() });
  const check = ui.act("check"), slow = { delay_ms: 500 };
  for (let round = 0; round < 2; round++) {
    await hub.control({ answers: { "claude-haiku-fast": slow } });
    const before = ui.posts("/probe").length;
    await check.click();
    assert.deepEqual([await check.innerText(), await check.getAttribute("aria-busy")], ["试探中…", "true"]);
    await check.evaluate((el) => el.click());
    await until(async () => await check.innerText() === "检测" && !await check.getAttribute("aria-busy"), "the label");
    assert.equal(ui.posts("/probe").length, before + 1);
  }
  await ui.page.route(`**${API}/probe`, (route) => route.fulfill({ status: 400, json: { error: "check refused" } }), { times: 1 });
  await check.click();
  await ui.toast("check refused");
  assert.equal(await check.innerText(), "检测");

  await hub.control({ answers: { [PRIMARY.model]: { status: 429 } }, call: PRIMARY });
  await ui.leaveAndReturn();
  const probe = ui.card.locator("[data-sm-fb-primary]");
  await probe.click();
  await ui.toast("主通道仍受限");
  assert.deepEqual([await probe.innerText(), await probe.getAttribute("aria-busy")], ["提前试探", null]);
});

test("the same target cannot be added or picked twice", async (t) => {
  const one = { ...FAST, models: [PRIMARY.model] };
  const ui = await open(t, { providers: [one] });
  await ui.act("add").click();
  await ui.row(1).waitFor();
  assert.equal(await ui.act("add").isDisabled(), true);
  assert.equal((await saved()).chain.length, 1);

  const two = await open(t, { start: policy() });
  const options = (n, field) => two.row(n).locator(`[data-sm-fb-field="${field}"] option`).evaluateAll((all) => all.map((o) => [o.value, o.disabled, o.dataset.badge || ""]));
  assert.deepEqual(await options(2, "provider_id"), [[FAST.id, false, ""], [ALT.id, true, "已添加"]]);
  // Moving to a provider takes its first model that no other row uses.
  await pick(two, two.row(1).locator('[data-sm-fb-field="provider_id"]'), FAST.id);
  await savedAs((p) => p.chain[0].model === "gpt-luna-mini", "the free model");
  assert.deepEqual(await options(2, "model"), [["gpt-luna-mini", true, "默认 · 已添加"], ["gpt-fast-nano", false, ""]]);
});

test("backups of a deleted last provider stay visible and removable", async (t) => {
  const ui = await open(t, { providers: [ALT], start: policy({ chain: [SLOT_ALT] }) });
  await ui.page.locator("[data-sm-del]").click();
  assert.match(await ui.page.locator("#ask-text").innerText(), /1 条备用通道引用此提供方/);
  await ui.page.locator("#ask-ok").click();
  await ui.page.locator(".mt-empty").waitFor();
  assert.deepEqual(await statuses(ui), ["未绑定"]);
  assert.equal(await ui.act("add").isDisabled(), true);
  await ui.toggle.click();
  await savedAs((p) => !p.enabled, "switching off");
  await ui.act("remove").click();
  await ui.page.locator("#ask-ok").click();
  await savedAs((p) => !p.chain, "the removal");
});

test("deleting asks with the backups saved a moment ago", async (t) => {
  const ui = await open(t, { providers: [FAST] });
  await ui.act("add").click();
  await savedAs((p) => p.chain?.length === 1, "the save");
  await ui.row(1).waitFor();
  await ui.page.locator("[data-sm-del]").click();
  assert.match(await ui.page.locator("#ask-text").innerText(), /1 条备用通道引用此提供方/);
});

test("a finished cooldown reads as waiting to restore, also at the top", async (t) => {
  const ui = await open(t, { start: policy({ auto_restore: false, chain: [SLOT_ALT] }) });
  await hub.control({ answers: { [PRIMARY.model]: { status: 429 } }, call: PRIMARY });
  await hub.control({ ahead_minutes: 16, answers: {} });
  await ui.leaveAndReturn();
  const note = ui.page.locator(".sm-ext-takeover-note"), bar = ui.card.locator(".fb-cooldown");
  await bar.waitFor();
  assert.equal(await note.innerText(), "轻量网关 / gpt-luna-mini 待切回 · 备用 #1 接管");
  assert.match(await bar.innerText(), /冷却已结束/);
  // A second primary that is still cooling: the top only counts.
  const other = { provider_id: FAST.id, model: SLOT_NANO.model };
  await hub.control({ answers: { [other.model]: { status: 429 } }, call: other });
  await ui.leaveAndReturn();
  await until(async () => await bar.count() === 2, "two takeovers");
  assert.equal(await note.innerText(), "2 个主模型由备用接管");

  await bar.first().getByRole("button", { name: "试探并切回" }).click();
  await ui.toast("已切回主通道：轻量网关 / gpt-luna-mini");
  assert.deepEqual(ui.posts("/restore"), [PRIMARY]);
  await until(async () => await bar.count() === 1, "only the other one is left");
});

test("a probe overtaken by a provider change does not claim to have restored", async (t) => {
  const ui = await open(t, { start: policy({ auto_restore: false }) });
  await hub.control({ answers: { [PRIMARY.model]: { status: 429 } }, call: PRIMARY });
  await hub.control({ ahead_minutes: 16, answers: { [PRIMARY.model]: { delay_ms: 700 } } });
  await ui.leaveAndReturn();
  await ui.card.getByRole("button", { name: "试探并切回" }).click();
  await ui.page.waitForTimeout(200);
  const base = (await hub.api("/api/ext/small-model/providers")).data.providers.find((p) => p.id === FAST.id);
  assert.equal((await hub.api("/api/ext/small-model/providers", { ...base, api_key: "another" })).status, 200);
  await ui.toast("提供方配置已变化，尚未切回，请重试");
  assert.equal((await ui.page.locator("#toasts").innerText()).includes("已切回"), false);
});

test("the provider's own wait beats the base cooldown, and the card says so and what a check costs", async (t) => {
  const ui = await open(t, { start: policy({ base_cooldown_minutes: 60 }) });
  const { calls } = await hub.control({ answers: { [PRIMARY.model]: { status: 429, retry_after: "120" } }, call: PRIMARY });
  const [takeover] = (await hub.api(API)).data.active_takeovers;
  assert.ok(Date.parse(takeover.cooldown_end) - Date.now() < 125e3);
  await ui.act("check").click();
  await ui.toast("检测完成");
  assert.equal((await hub.control({})).calls["gpt-fast-nano"], (calls["gpt-fast-nano"] || 0) + 1, "a check is a real request");
  assert.equal(await ui.card.locator(".fb-note").innerText(), "连续失败会逐步延长，最长 1 小时；服务商指定的冷却时间优先。检测和试探会请求模型，可能计费。\n与主模型相同的备用会跳过。知识库抽取也会用这里的备用（没升级的电脑除外）。");
  assert.deepEqual(await ui.card.locator("[data-sm-fb-policy] option").allTextContents(),
    ["5 分钟", "15 分钟", "30 分钟", "60 分钟", "下次调用时试回主通道", "仅提示，手动切回"]);
});

for (const [lang, width] of [["zh", 1440], ["en", 1440], ["zh", 360], ["en", 360]]) {
  test(`the keyboard stays on the control it used (${lang} ${width}px)`, async (t) => {
    const ui = await open(t, { start: policy(), lang, width });
    const focus = () => ui.page.evaluate(() => document.activeElement?.dataset.smFbKey || document.activeElement?.id);
    const at = (name) => ui.card.locator(`[data-sm-fb-key="${name}"]`);
    await at("fb_2:enabled").press("Space");
    await savedAs((p) => !p.chain[1].enabled, "the toggle");
    assert.equal(await focus(), "fb_2:enabled");
    await at("fb_2:up").press("Enter");
    await savedAs((p) => p.chain[0].id === "fb_2", "the move");
    assert.equal(await focus(), "fb_2:enabled", "up is disabled in the first row");
    await at("fb_1:up").press("Enter");
    await savedAs((p) => p.chain[0].id === "fb_1", "the move back");
    await at("fb_2:model").press("Enter");
    await ui.page.locator("#pick-pop").waitFor();
    await ui.page.keyboard.press("Home");
    await ui.page.keyboard.press("Enter");
    await savedAs((p) => p.chain[1].model === "gpt-luna-mini", "the pick");
    assert.equal(await focus(), "fb_2:model");
    await at("auto_restore").press("Enter");
    await ui.page.keyboard.press("Escape");
    assert.equal(await focus(), "auto_restore");
    await at("fb_1:remove").press("Enter");
    await ui.page.locator("#ask-ok").press("Enter");
    await savedAs((p) => p.chain.length === 1, "the removal");
    assert.equal(await focus(), "fb_2:remove");
    await ui.page.waitForTimeout(150);
    assert.deepEqual([await ui.page.locator("#ask").evaluate((el) => el.open), await focus()], [false, "fb_2:remove"]);
    await at("fb_2:enabled").press("Space");
    await at("check").press("Enter");
    await until(async () => !await at("check").getAttribute("aria-busy"), "the check");
    assert.equal(await focus(), "check");
  });
}

// The demo answers these requests itself. Field for field it has to match the hub.
test("the demo has the hub's requests, fields and errors", async (t) => {
  const demoStart = { version: 0, enabled: true, base_cooldown_minutes: 15, auto_restore: true, chain: [{ ...SLOT_ALT, id: "fb_demo_1" }, { ...SLOT_NANO, id: "fb_demo_2" }] };
  await hub.control({ reset: [FAST, ALT] });
  await hub.api(API, demoStart);
  await hub.api(`${API}/probe`, {});
  const context = await browser.newContext({ serviceWorkers: "block", locale: "zh-CN" });
  t.after(() => context.close());
  await installDemoRoute(context);
  const page = await context.newPage();
  await page.goto("http://collie-test.local/#/duomu");
  const demo = (route, body) => page.evaluate(async ([url, data]) => {
    const res = await fetch(url, data && { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(data) });
    return { status: res.status, data: await res.json() };
  }, [route, body]);
  // Times and names differ by nature. An open map (id → count) has no fixed fields.
  const shape = (value, name = "") => name === "ref_counts" || name === "machines" ? typeof value
    : Array.isArray(value) ? value.map((v) => shape(v))
      : value && typeof value === "object" ? Object.fromEntries(Object.keys(value).sort().map((k) => [k, shape(value[k], k)]))
        : /^(id|status|model|provider_id|version|enabled|auto_restore|restored|deleted|code|affected_failover_slots|sm_demo_.*)$/.test(name) ? value : typeof value;
  const P = "/api/ext/small-model/providers";
  const edited = { ...demoStart, version: 1, chain: [demoStart.chain[1]] };
  const saveAlt = { id: ALT.id, name: "x", protocol: "openai_chat", base_url: "https://api.example.invalid/v1", models: ALT.models };
  for (const [what, route, body] of [
    ["read", API],
    ["save", API, edited],
    ["conflict", API, edited],
    ["wrapped policy is a conflict, not a save", API, { policy: { ...edited, version: 2 } }],
    ["check with a switched off draft", `${API}/probe`, { policy: { ...edited, chain: [{ ...SLOT_ALT, enabled: false }, { ...SLOT_NANO }] } }],
    ["probe", `${API}/probe-primary`, PRIMARY],
    ["restore", `${API}/restore`, PRIMARY],
    ["probe an unknown provider", `${API}/probe-primary`, { provider_id: "sm_gone", model: "m" }],
    ["save a provider", P, saveAlt],
    ["delete a provider", `${P}/${FAST.id}/delete`, {}],
    ["delete it again", `${P}/${FAST.id}/delete`, {}],
    ["read an unbound chain", API],
    ["empty the chain", API, { version: 2, enabled: false, chain: [] }],
  ]) {
    const [real, fake] = [await hub.api(route, body), await demo(route, body)];
    // latency_ms is left out by the hub when an answer takes under a millisecond.
    const drop = (r) => JSON.parse(JSON.stringify({ status: r.status, data: shape(r.data) }, (k, v) => k === "latency_ms" ? undefined : v));
    assert.deepEqual(drop(fake), drop(real), what);
  }
  const [real, fake] = [await hub.api(P), await demo(P)];
  assert.deepEqual(Object.keys(fake.data).sort(), Object.keys(real.data).sort(), "the provider list");
});

// The red bar on top of the main chat and the card in the settings, on one hub.
for (const [width, lang] of [[1440, "zh"], [1440, "en"], [390, "zh"], [390, "en"]]) {
  test(`the red bar shows only while no channel answers (${width}px, ${lang})`, async (t) => {
    const ui = await open(t, { start: policy({ chain: [SLOT_ALT] }), width, lang, clock: true });
    const chat = await ui.page.context().newPage();
    chat.setDefaultTimeout(8000);
    await chat.goto(`${hub.origin}/#/duomu`);
    const red = chat.locator('.ta-row[data-alert-id^="small-model:"]'), takeover = ui.card.locator(".fb-cooldown");
    const down = { status: 503 }, limited = { status: 429 }, minute = () => ui.page.clock.fastForward("01:01");
    const answers = (primary, backup) => hub.control({ answers: { [PRIMARY.model]: primary, [SLOT_ALT.model]: backup } });
    const call = () => hub.control({ call: PRIMARY });
    const calls = async () => { const { calls: n } = await hub.control({}); return [n[PRIMARY.model] || 0, n[SLOT_ALT.model] || 0]; };

    // The primary is limited, the backup answers: a line in the settings, no red bar.
    await answers(limited, {});
    for (let i = 0; i < 4; i++) await call();
    assert.deepEqual(await calls(), [1, 4]);
    await minute();
    await takeover.waitFor();
    assert.match(await takeover.innerText(), lang === "zh" ? /冷却至 .+ · 当前由备用 #1（备用推理网关）接管/ : /#1/);
    await chat.waitForTimeout(300);
    assert.equal(await red.count(), 0);

    // Then the backup is limited too: the line no longer says it took over.
    await answers(limited, limited);
    await assert.rejects(call());
    await minute();
    await ui.card.locator(`[data-sm-fb-row="${SLOT_ALT.id}"] .fb-status`).getByText(lang === "zh" ? /冷却至/ : /Cooling until/).waitFor();
    assert.match(await takeover.innerText(), lang === "zh" ? /冷却至/ : /cooling until/);
    assert.doesNotMatch(await takeover.innerText(), /接管|Handled by|#1/);
    if (process.env.SMALL_MODEL_SHOTS) {
      await ui.page.locator(CARD).scrollIntoViewIfNeeded();
      await ui.page.screenshot({ path: `${process.env.SMALL_MODEL_SHOTS}/${width}-${lang}-both.png` });
    }

    // It works again after the cooldown: the next call goes back by itself.
    await answers({}, {});
    await hub.control({ ahead_minutes: 16 });
    await call();
    assert.deepEqual(await calls(), [2, 5]);
    await minute();
    await takeover.waitFor({ state: "detached" });

    // Nothing answers: the red bar shows. One answer from the backup, and it is gone.
    await answers(limited, down);
    for (let i = 0; i < 3; i++) await assert.rejects(call());
    await red.waitFor();
    assert.equal(await chat.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
    if (process.env.SMALL_MODEL_SHOTS) {
      await minute();
      await chat.screenshot({ path: `${process.env.SMALL_MODEL_SHOTS}/${width}-${lang}-bar.png` });
      await ui.page.locator(CARD).scrollIntoViewIfNeeded();
      await ui.page.screenshot({ path: `${process.env.SMALL_MODEL_SHOTS}/${width}-${lang}-card.png` });
    }
    await answers(limited, {});
    await hub.control({ ahead_minutes: 60 });
    await call();
    await red.waitFor({ state: "detached" });
    await chat.reload();
    await chat.locator("#resource-alert-bar").waitFor({ state: "attached" });
    await chat.waitForTimeout(300);
    assert.equal(await red.count(), 0, "still gone after a reload");
  });
}
