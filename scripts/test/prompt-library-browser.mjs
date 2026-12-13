import assert from "node:assert/strict";
import { mkdir } from "node:fs/promises";
import { join } from "node:path";
import { createRequire } from "node:module";
import { assertAlignments, listLefts, viewLefts } from "./prompt-library-alignment.mjs";

const { chromium } = createRequire(import.meta.url)(process.env.COLLIE_TEST_PLAYWRIGHT);
const origin = process.env.FIXTURE_HUB_ORIGIN;
const evidence = process.env.PROMPT_LIBRARY_EVIDENCE;
const cookie = process.env.FIXTURE_HUB_COOKIE;
assert.ok(origin && cookie, "fixture origin and auth cookie are required");
await mkdir(evidence, { recursive: true });
let endpoint = process.env.COLLIE_TEST_CDP;
if (endpoint?.startsWith("http")) {
  const info = await (await fetch(endpoint.replace(/\/$/, "") + "/json/version")).json();
  endpoint = info.webSocketDebuggerUrl;
}
const browser = endpoint ? await chromium.connectOverCDP(endpoint, { noDefaults: true }) : await chromium.launch({ headless: true });
const pageErrors = [], consoleErrors = [], resourceErrors = [], metrics = {}, alignments = {}, contexts = [];
const [cookieName, cookieValue] = [cookie.slice(0, cookie.indexOf("=")), cookie.slice(cookie.indexOf("=") + 1)];

async function shot(page, name) {
  await page.screenshot({ path: join(evidence, name + ".png"), scale: "css", animations: "disabled" });
}
async function api(page, path, body) {
  const result = await page.evaluate(async ({ path, body }) => {
    const response = await fetch(path, {
      method: body === undefined ? "GET" : "POST",
      headers: body === undefined ? {} : { "Content-Type": "application/json" },
      body: body === undefined ? undefined : JSON.stringify(body),
    });
    return { status: response.status, data: await response.json() };
  }, { path, body });
  assert.equal(result.status, 200, JSON.stringify(result));
  return result.data;
}
async function openPage(label, viewport, mobile) {
  const context = await browser.newContext({
    viewport, isMobile: mobile, hasTouch: mobile, serviceWorkers: "block",
    locale: "zh-CN", colorScheme: "light", reducedMotion: "reduce",
    ...(process.env.COLLIE_TEST_PROXY ? { proxy: { server: process.env.COLLIE_TEST_PROXY, bypass: process.env.COLLIE_TEST_PROXY_BYPASS || "" } } : {}),
  });
  contexts.push(context);
  await context.addCookies([{ name: cookieName, value: cookieValue, url: origin }]);
  const page = await context.newPage();
  page.on("pageerror", (error) => pageErrors.push(label + ": " + error.message));
  page.on("console", (message) => { if (message.type() === "error") consoleErrors.push(label + ": " + message.text()); });
  page.on("response", (response) => { if (response.status() >= 400) resourceErrors.push(label + ": " + response.status() + " " + response.url()); });
  await page.addInitScript(() => {
    window.__promptTestSubmits = 0;
    document.addEventListener("submit", (event) => {
      if (event.target.id !== "super-composer") return;
      window.__promptTestSubmits++;
      event.preventDefault();
    }, true);
  });
  await page.goto(origin + "/#/collie", { waitUntil: "domcontentloaded" });
  await page.locator("#super-input").waitFor({ state: "visible" });
  await page.locator("#login").waitFor({ state: "hidden" });
  await page.evaluate(() => document.fonts.ready);
  return { context, page };
}
async function closeLibrary(page) {
  const dialog = page.locator("#prompt-library");
  for (let n = 0; n < 2 && await dialog.isVisible(); n++) {
    await dialog.locator('[data-action="close"]').click();
    await page.waitForTimeout(30);
  }
  await dialog.waitFor({ state: "hidden" });
}
async function openLibrary(page) {
  if (await page.locator("#prompt-library").isVisible()) await closeLibrary(page);
  const loaded = page.waitForResponse((response) => response.url().includes("/api/super/saved-prompts") && response.request().method() === "GET");
  await page.locator("#super-composer .attach").click();
  await page.locator('.attach-menu [data-attach="prompts"]').click();
  await loaded;
  await page.locator("#prompt-library").waitFor({ state: "visible" });
}
async function saveTemplate(page, { title, text, field, screenshot }) {
  await page.locator('[data-action="new"]').click();
  await page.locator("#prompt-name").fill(title);
  await page.locator("#prompt-text").fill(text);
  if (field) {
    await page.locator("#prompt-text").evaluate((input, selected) => {
      const start = input.value.indexOf(selected);
      if (start < 0) throw new Error("field selection not found: " + selected);
      input.focus();
      input.setSelectionRange(start, start + selected.length);
    }, field);
    await page.locator('[data-action="insert-field"]').click();
  }
  if (screenshot === "mobile-editor") alignments.mobileEditor = await viewLefts(page);
  if (screenshot) await shot(page, screenshot);
  const geometry = await page.evaluate(() => ({
    input: document.querySelector("#prompt-name").getBoundingClientRect().height,
    insertField: document.querySelector('[data-action="insert-field"]').getBoundingClientRect().height,
    button: document.querySelector('#prompt-library-foot [data-action="save"]').getBoundingClientRect().height,
  }));
  const saved = page.waitForResponse((response) => response.url().includes("/api/super/saved-prompts") && response.request().method() === "POST");
  await page.locator('[data-action="save"]').click();
  await saved;
  await page.locator("#prompt-library .prompt-new-badge").waitFor({ state: "visible" });
  return geometry;
}
function templateRow(page, title) {
  return page.locator("#prompt-library .prompt-row").filter({ has: page.locator(".prompt-row-title", { hasText: title }) }).first();
}
async function useTemplate(page, title) { await templateRow(page, title).locator(".prompt-use").click(); }
async function setDraft(page, text) { await page.locator("#super-input").fill(text); }
async function assertQuiet(page) {
  assert.equal(await page.evaluate(() => window.__promptTestSubmits), 0, "template insertion must not submit the composer");
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true, "page must not overflow horizontally");
}

try {
  const desktop = await openPage("desktop", { width: 1440, height: 900 }, false);
  const page = desktop.page;
  const draft = "移动端专项验收：\n1. 重点验证 通知与布局\n2. 覆盖一条异常路径";
  const filled = "窄屏底部 sheet 与 44px 触控热区";
  const filledTemplate = "移动端专项验收：\n1. 重点验证 " + filled + "\n2. 覆盖一条异常路径";
  const rawTemplate = "移动端专项验收：\n1. 重点验证 {{?通知与布局}}\n2. 覆盖一条异常路径";
  const recent = ["最近发送：复盘排期", "最近发送：检查依赖", "最近发送：核对日志", "最近发送：发布复核", "最近发送：检查通知"];
  await setDraft(page, draft);
  await page.locator("#super-composer .attach").click();
  assert.deepEqual(await page.locator(".attach-menu .po:visible").evaluateAll((nodes) => nodes.map((node) => node.dataset.attach)), ["camera", "photos", "files", "prompts"]);
  await shot(page, "desktop-menu");
  await page.locator('.attach-menu [data-attach="prompts"]').click();
  await page.locator("#prompt-library").waitFor({ state: "visible" });
  const desktopTab = await page.locator(".prompt-tabs").evaluate((node) => node.getBoundingClientRect().height);
  const desktopEditor = await saveTemplate(page, { title: "移动端专项检查", text: draft, field: "通知与布局", screenshot: "desktop-editor" });
  metrics.desktop = { tab: desktopTab, ...desktopEditor };
  assert.deepEqual(metrics.desktop, { tab: 32, input: 32, insertField: 27.5, button: 34 });
  assert.equal(await templateRow(page, "移动端专项检查").count(), 1);
  assert.equal(await page.evaluate(() => document.activeElement?.dataset.action), "close");
  await shot(page, "desktop-saved");
  let stored = await api(page, "/api/super/saved-prompts");
  assert.equal(stored.items[0].text, rawTemplate);
  await closeLibrary(page);

  await page.reload({ waitUntil: "domcontentloaded" });
  await page.locator("#super-input").waitFor({ state: "visible" });
  await page.waitForFunction((text) => document.querySelector("#super-input").value === text, draft);
  const markdownDraft = draft + "  ";
  await setDraft(page, markdownDraft);
  await openLibrary(page);
  await useTemplate(page, "移动端专项检查");
  const confirm = page.locator('#prompt-library-foot [data-action="insert"]');
  assert.equal(await confirm.isDisabled(), true);
  await shot(page, "desktop-fields-missing");
  await page.locator('[data-fill-field="通知与布局"]').fill(filled);
  assert.equal(await confirm.isEnabled(), true);
  assert.equal(await page.locator("#prompt-live-preview").textContent(), filledTemplate);
  await shot(page, "desktop-fields-filled");
  await page.locator('[data-action="raw"]').click();
  assert.equal(await page.locator(".prompt-preview-box").textContent(), rawTemplate);
  await shot(page, "desktop-raw-preview");
  await confirm.click();
  await page.locator("#prompt-library").waitFor({ state: "hidden" });
  assert.equal(await page.locator("#super-input").inputValue(), markdownDraft + "\n\n" + rawTemplate);
  assert.equal(await page.evaluate(() => document.activeElement.id), "super-input");
  assert.equal(await page.locator("#super-input").evaluate((input) => input.selectionStart === input.value.length && input.selectionEnd === input.value.length), true);
  await page.locator("#prompt-draft-notice").waitFor({ state: "visible" });
  await shot(page, "desktop-appended");

  await setDraft(page, "已有草稿");
  await openLibrary(page);
  await useTemplate(page, "移动端专项检查");
  await page.locator('[data-fill-field="通知与布局"]').fill(filled);
  await confirm.click();
  await page.locator("#prompt-library").waitFor({ state: "hidden" });
  assert.equal(await page.locator("#super-input").inputValue(), "已有草稿\n\n" + filledTemplate);

  await setDraft(page, " \n\t");
  await openLibrary(page);
  await saveTemplate(page, { title: "发布检查", text: "跑一遍检查并汇报结果。" });
  await useTemplate(page, "发布检查");
  assert.equal(await page.locator("[data-fill-field]").count(), 0);
  await shot(page, "desktop-plain-preview");
  const beforeCancel = await page.locator("#super-input").inputValue();
  await page.locator('[data-action="cancel"]').click();
  await useTemplate(page, "发布检查");
  await confirm.click();
  await page.locator("#prompt-library").waitFor({ state: "hidden" });
  assert.equal(await page.locator("#super-input").inputValue(), beforeCancel + "\n\n跑一遍检查并汇报结果。");

  await openLibrary(page);
  await templateRow(page, "发布检查").locator(".prompt-edit").click();
  await page.locator('[data-action="delete"]').click();
  await page.locator("#ask").waitFor({ state: "visible" });
  await page.locator("[data-ask-cancel]").click();
  await page.locator("#prompt-text").waitFor({ state: "visible" });
  await page.locator('[data-action="delete"]').click();
  await page.locator("#ask-ok").click();
  await page.locator("#prompt-library-note").waitFor({ state: "visible" });
  assert.equal(await page.evaluate(() => document.activeElement?.dataset.action), "close");
  assert.equal(await templateRow(page, "发布检查").count(), 0);

  for (const text of recent) await api(page, "/api/super/prompt-history", { text });
  await page.locator('[data-action="tab"][data-tab="recent"]').click();
  await page.locator('[data-action="recent-use"]').first().waitFor({ state: "visible" });
  await page.locator("[data-prompt-search]").waitFor({ state: "visible" });
  alignments.desktopRecent = await listLefts(page);
  await shot(page, "desktop-recent");
  await page.locator("[data-prompt-search]").fill("发布复核");
  assert.equal(await page.locator("#prompt-library .prompt-row").count(), 1);
  await page.locator("[data-prompt-search]").fill("");
  await page.locator('[data-action="bookmark"]').first().click();
  assert.equal(await page.locator("#prompt-text").inputValue(), "最近发送：检查通知");
  await page.locator('[data-action="cancel"]').click();
  await page.locator('[data-action="recent-use"]').first().click();
  await page.locator(".prompt-preview-box").waitFor({ state: "visible" });
  await page.locator('[data-action="cancel"]').click();
  await closeLibrary(page);

  stored = await api(page, "/api/super/saved-prompts");
  for (let n = 1; n <= 4; n++) {
    stored = await api(page, "/api/super/saved-prompts", { action: "save", expected: stored.items, title: "固定模板 " + n, text: "固定文本 " + n });
  }
  await openLibrary(page);
  await page.locator("[data-prompt-search]").waitFor({ state: "visible" });
  alignments.desktopTemplates = await listLefts(page);
  await page.locator("[data-prompt-search]").fill("移动端");
  assert.equal(await page.locator("#prompt-library .prompt-row").count(), 1);
  await shot(page, "desktop-library");
  await page.locator("[data-prompt-search]").fill("");
  await closeLibrary(page);

  await setDraft(page, "会话 A 原稿");
  await openLibrary(page);
  await useTemplate(page, "移动端专项检查");
  await page.locator('[data-action="raw"]').click();
  await page.evaluate(() => {
    const form = document.querySelector("#super-composer");
    const original = form._selectDraft;
    const other = form._draftFor("", "browser-session-b");
    window.__otherPromptOwner = other;
    window.__restorePromptOwner = () => { form._selectDraft = original; };
    form._selectDraft = () => other;
  });
  await confirm.click();
  await page.locator("#prompt-library-error").waitFor({ state: "visible" });
  assert.equal(await page.locator("#super-input").inputValue(), "会话 A 原稿");
  assert.equal(await page.evaluate(() => window.__otherPromptOwner.text), "");
  await page.evaluate(() => window.__restorePromptOwner());
  await closeLibrary(page);
  const history = await api(page, "/api/super/prompt-history");
  assert.deepEqual(history.items, [...recent].reverse());

  await openLibrary(page);
  await useTemplate(page, "固定模板 1");
  await page.evaluate(() => {
    const owner = document.querySelector("#super-composer")._selectDraft();
    const previous = owner.loading;
    owner.loading = new Promise((resolve) => {
      window.__releasePromptInsert = () => { owner.loading = previous; resolve(); };
    });
  });
  await confirm.click();
  await page.waitForFunction(() => document.querySelector('#prompt-library-foot [data-action="insert"]')?.getAttribute("aria-busy") === "true");
  await page.locator('#prompt-library [data-action="close"]').click();
  await page.evaluate(() => window.__releasePromptInsert());
  await page.waitForTimeout(30);
  assert.equal(await page.locator("#super-input").inputValue(), "会话 A 原稿");
  await page.locator("#prompt-library").waitFor({ state: "visible" });
  await closeLibrary(page);
  await assertQuiet(page);

  await openLibrary(page);
  await templateRow(page, "移动端专项检查").locator(".prompt-edit").click();
  const updatedTitle = "更新后的检查模板";
  await page.locator("#prompt-name").fill(updatedTitle);
  let releaseListSave, notifyListSavePending;
  const listSaveGate = new Promise((resolve) => { releaseListSave = resolve; });
  const listSavePending = new Promise((resolve) => { notifyListSavePending = resolve; });
  const delayListSave = async (route) => {
    const request = route.request();
    if (request.method() === "POST" && (request.postData() || "").includes(updatedTitle)) {
      notifyListSavePending();
      await listSaveGate;
    }
    await route.continue();
  };
  await page.route("**/api/super/saved-prompts", delayListSave);
  await page.locator('[data-action="save"]').click();
  await listSavePending;
  await page.locator('[data-action="cancel"]').click();
  await templateRow(page, "移动端专项检查").waitFor({ state: "visible" });
  const listSavedResponse = page.waitForResponse((response) => response.request().method() === "POST" && (response.request().postData() || "").includes(updatedTitle));
  releaseListSave();
  assert.equal((await listSavedResponse).status(), 200);
  const updatedRow = templateRow(page, updatedTitle);
  await updatedRow.waitFor({ state: "visible" });
  assert.equal(await templateRow(page, "移动端专项检查").count(), 0);
  assert.equal(await updatedRow.locator(".prompt-new-badge").count(), 0);
  await page.unroute("**/api/super/saved-prompts", delayListSave);
  await closeLibrary(page);

  const mobile = await openPage("mobile", { width: 390, height: 844 }, true);
  const phone = mobile.page;
  await phone.locator("#super-composer .attach").tap();
  const menuHeights = await phone.locator(".attach-menu .po:visible").evaluateAll((nodes) => nodes.map((node) => node.getBoundingClientRect().height));
  assert.ok(menuHeights.every((height) => height >= 44), JSON.stringify(menuHeights));
  await shot(phone, "mobile-menu");
  await phone.locator('.attach-menu [data-attach="prompts"]').tap();
  await phone.locator("#prompt-library").waitFor({ state: "visible" });
  await phone.locator("[data-prompt-search]").waitFor({ state: "visible" });
  const mobileTab = await phone.locator(".prompt-tabs").evaluate((node) => node.getBoundingClientRect().height);
  const sheet = await phone.locator("#prompt-library").boundingBox();
  assert.equal(Math.round(sheet.width), 390);
  assert.ok(Math.abs(sheet.y + sheet.height - 844) < 2, JSON.stringify(sheet));
  assert.equal(await phone.locator("#prompt-library .sheet-handle").isVisible(), true);
  alignments.mobileTemplates = await listLefts(phone);
  await shot(phone, "mobile-library");
  await phone.locator('[data-action="tab"][data-tab="recent"]').tap();
  await phone.locator('[data-action="recent-use"]').first().waitFor({ state: "visible" });
  alignments.mobileRecent = await listLefts(phone);
  await shot(phone, "mobile-recent");

  const mobileDraft = "手机端复用：检查 {{?检查项}}";
  await closeLibrary(phone);
  await setDraft(phone, mobileDraft);
  await openLibrary(phone);
  const mobileEditor = await saveTemplate(phone, { title: "手机端专项检查", text: mobileDraft, screenshot: "mobile-editor" });
  metrics.mobile = { tab: mobileTab, ...mobileEditor };
  await shot(phone, "mobile-saved");
  await closeLibrary(phone);
  await phone.reload({ waitUntil: "domcontentloaded" });
  await phone.locator("#super-input").waitFor({ state: "visible" });
  await openLibrary(phone);
  await useTemplate(phone, "手机端专项检查");
  const mobileConfirm = phone.locator('#prompt-library-foot [data-action="insert"]');
  assert.equal(await mobileConfirm.isDisabled(), true);
  await phone.locator('[data-fill-field="检查项"]').fill("通知栏与底部弹层");
  assert.equal(await mobileConfirm.isEnabled(), true);
  alignments.mobileFill = await viewLefts(phone);
  await shot(phone, "mobile-fill");
  await phone.locator('[data-action="raw"]').tap();
  alignments.mobileRaw = await viewLefts(phone);
  await shot(phone, "mobile-raw");
  await phone.locator('[data-action="back-fill"]').tap();
  await mobileConfirm.tap();
  await phone.locator("#prompt-library").waitFor({ state: "hidden" });
  assert.equal(await phone.locator("#super-input").inputValue(), mobileDraft + "\n\n手机端复用：检查 通知栏与底部弹层");
  await shot(phone, "mobile-appended");

  await openLibrary(phone);
  await useTemplate(phone, "固定模板 1");
  assert.equal(await phone.locator("[data-fill-field]").count(), 0);
  alignments.mobilePlainPreview = await viewLefts(phone);
  await shot(phone, "mobile-plain-preview");
  await phone.locator('[data-action="cancel"]').tap();
  await useTemplate(phone, "固定模板 1");
  await mobileConfirm.tap();
  await phone.locator("#prompt-library").waitFor({ state: "hidden" });
  assert.ok((await phone.locator("#super-input").inputValue()).endsWith("\n\n固定文本 1"));
  assert.ok(Object.values(metrics.mobile).every((height) => height >= 44), JSON.stringify(metrics.mobile));
  await assertQuiet(phone);

  await phone.setViewportSize({ width: 844, height: 390 });
  await openLibrary(phone);
  const landscapeTab = await phone.locator(".prompt-tabs").evaluate((node) => node.getBoundingClientRect().height);
  await templateRow(phone, "手机端专项检查").locator(".prompt-edit").tap();
  alignments.landscapeEditor = await viewLefts(phone);
  metrics.landscape = await phone.evaluate(() => ({
    input: document.querySelector("#prompt-name").getBoundingClientRect().height,
    insertField: document.querySelector('[data-action="insert-field"]').getBoundingClientRect().height,
    button: document.querySelector('#prompt-library-foot [data-action="save"]').getBoundingClientRect().height,
  }));
  metrics.landscape.tab = landscapeTab;
  assert.ok(Object.values(metrics.landscape).every((height) => height >= 44), JSON.stringify(metrics.landscape));
  const landscapeSheet = await phone.locator("#prompt-library").boundingBox();
  assert.ok(Math.abs(landscapeSheet.y + landscapeSheet.height - 390) < 2, JSON.stringify(landscapeSheet));
  await shot(phone, "mobile-landscape-editor");
  await assertQuiet(phone);
  await phone.locator('[data-action="cancel"]').tap();
  await closeLibrary(phone);
  await mobile.context.close();
  assertAlignments(alignments);

  await page.reload({ waitUntil: "domcontentloaded" });
  await page.locator("#super-input").waitFor({ state: "visible" });
  await openLibrary(page);
  await templateRow(page, "手机端专项检查").waitFor({ state: "visible" });
  await templateRow(page, "固定模板 4").locator(".prompt-edit").click();
  await page.locator("#prompt-text").fill("旧编辑正文");
  let releaseSave, notifySavePending;
  const saveGate = new Promise((resolve) => { releaseSave = resolve; });
  const savePending = new Promise((resolve) => { notifySavePending = resolve; });
  const delaySave = async (route) => {
    const request = route.request();
    if (request.method() === "POST" && (request.postData() || "").includes("旧编辑正文")) {
      notifySavePending();
      await saveGate;
    }
    await route.continue();
  };
  await page.route("**/api/super/saved-prompts", delaySave);
  await page.locator('[data-action="save"]').click();
  await savePending;
  assert.equal(await page.locator("#prompt-name").isDisabled(), true);
  assert.equal(await page.locator("#prompt-text").isDisabled(), true);
  assert.equal(await page.locator('[data-action="insert-field"]').isDisabled(), true);
  await page.locator('#prompt-library [data-action="close"]').click();
  await page.locator('[data-action="new"]').click();
  await page.locator("#prompt-name").fill("未保存的新模板");
  await page.locator("#prompt-text").fill("新编辑器内容必须保留");
  const savedResponse = page.waitForResponse((response) => response.request().method() === "POST" && (response.request().postData() || "").includes("旧编辑正文"));
  releaseSave();
  assert.equal((await savedResponse).status(), 200);
  await page.waitForTimeout(30);
  await page.unroute("**/api/super/saved-prompts", delaySave);
  assert.equal(await page.locator("#prompt-name").isEnabled(), true);
  assert.equal(await page.locator("#prompt-text").isEnabled(), true);
  assert.equal(await page.locator("#prompt-name").inputValue(), "未保存的新模板");
  assert.equal(await page.locator("#prompt-text").inputValue(), "新编辑器内容必须保留");
  await page.locator('[data-action="cancel"]').click();
  await closeLibrary(page);
  assert.deepEqual(pageErrors, []);
  assert.deepEqual(consoleErrors, [], JSON.stringify(resourceErrors));
  assert.deepEqual(resourceErrors, []);

  await openLibrary(page);
  await templateRow(page, "固定模板 3").locator(".prompt-edit").click();
  const recreatedTitle = "跨端删除后重建";
  await page.locator("#prompt-name").fill(recreatedTitle);
  const beforeRemoteDelete = await api(page, "/api/super/saved-prompts");
  const removed = beforeRemoteDelete.items.find((item) => item.title === "固定模板 3");
  assert.ok(removed);
  await api(page, "/api/super/saved-prompts", { action: "delete", id: removed.id, expected: beforeRemoteDelete.items });
  let saveResponse = page.waitForResponse((response) => response.request().method() === "POST" && (response.request().postData() || "").includes(recreatedTitle));
  await page.locator('[data-action="save"]').click();
  assert.equal((await saveResponse).status(), 409);
  await page.locator("#prompt-library-error").waitFor({ state: "visible" });
  await page.waitForFunction(() => !document.querySelector('[data-action="save"]').disabled);
  saveResponse = page.waitForResponse((response) => response.request().method() === "POST" && (response.request().postData() || "").includes(recreatedTitle));
  await page.locator('[data-action="save"]').click();
  assert.equal((await saveResponse).status(), 404);
  await page.waitForFunction(() => document.querySelector("#prompt-library-title").textContent === "新建模板");
  assert.equal(await page.locator("#prompt-name").inputValue(), recreatedTitle);
  saveResponse = page.waitForResponse((response) => response.request().method() === "POST" && (response.request().postData() || "").includes(recreatedTitle));
  await page.locator('[data-action="save"]').click();
  assert.equal((await saveResponse).status(), 200);
  const recreatedRow = templateRow(page, recreatedTitle);
  await recreatedRow.waitFor({ state: "visible" });
  assert.equal(await recreatedRow.locator(".prompt-new-badge").count(), 1);
  await closeLibrary(page);

  let releaseInitialLoad, notifyInitialLoad;
  const initialLoadGate = new Promise((resolve) => { releaseInitialLoad = resolve; });
  const initialLoadPending = new Promise((resolve) => { notifyInitialLoad = resolve; });
  const delayInitialLoad = async (route) => {
    if (route.request().method() === "GET") { notifyInitialLoad(); await initialLoadGate; }
    await route.continue();
  };
  await page.route("**/api/super/saved-prompts", delayInitialLoad);
  await page.locator("#super-composer .attach").click();
  await page.locator('.attach-menu [data-attach="prompts"]').click();
  await page.locator("#prompt-library").waitFor({ state: "visible" });
  await initialLoadPending;
  assert.equal(await page.locator("#prompt-library-body").textContent(), "加载中…");
  const initialLoadResponse = page.waitForResponse((response) => response.url().includes("/api/super/saved-prompts") && response.request().method() === "GET");
  releaseInitialLoad();
  assert.equal((await initialLoadResponse).status(), 200);
  await recreatedRow.waitFor({ state: "visible" });
  await page.unroute("**/api/super/saved-prompts", delayInitialLoad);
  await closeLibrary(page);

  await assertQuiet(page);

  const failInitialLoad = async (route) => {
    if (route.request().method() === "GET") {
      await route.fulfill({ status: 500, contentType: "application/json", body: JSON.stringify({ error: "加载测试失败" }) });
    } else await route.continue();
  };
  await page.route("**/api/super/saved-prompts", failInitialLoad);
  await page.locator("#super-composer .attach").click();
  await page.locator('.attach-menu [data-attach="prompts"]').click();
  await page.locator("#prompt-library-error").waitFor({ state: "visible" });
  assert.equal(await page.locator("#prompt-library-body").textContent(), "");
  assert.equal(await page.locator("#prompt-library-error").textContent(), "加载测试失败");
  await page.unroute("**/api/super/saved-prompts", failInitialLoad);
  await closeLibrary(page);

  await desktop.context.clearCookies();
  await page.locator("#super-composer .attach").click();
  await page.locator('.attach-menu [data-attach="prompts"]').click();
  await page.locator("#login").waitFor({ state: "visible" });
  await page.locator("#prompt-library").waitFor({ state: "hidden" });
  assert.equal(await page.locator("#prompt-library-body").textContent(), "");
  assert.equal(await page.locator("#prompt-library-tools").textContent(), "");
  assert.deepEqual(pageErrors, []);
  await desktop.context.close();
  console.log("PROMPT_LIBRARY_BROWSER_OK", JSON.stringify({ metrics, alignments, screenshots: evidence }));
} finally {
  for (const context of contexts) {
    try { await context.close(); } catch (error) { console.error("closing browser context:", error); }
  }
  await browser.close();
}
