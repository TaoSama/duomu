// The page shell shows its states through classes set by the code that changes
// them; css-root-has.test.mjs says why :has() must not do it. These walks open
// and close every such state in the demo, compare each class with the DOM it
// stands for on every frame, and check the layout the class drives.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { after, before, test } from "node:test";
import { demoDir, installDemoRoute } from "./activity-log-browser-harness.mjs";
import { DEMO_URL, launchChromium } from "./mobile-5tab-browser-harness.mjs";

const PHONE = { width: 390, height: 844 };
const COMPACT_FOLD = { width: 680, height: 844 };
const FOLDABLE = { width: 820, height: 1000 };
const DESKTOP = { width: 1440, height: 900 };
const WIDE_FILE = "#/file?path=perf-audit-v1.4.md";

let browser;
before(async () => { browser = await launchChromium(); });
after(async () => { await browser?.close(); });

// Runs in the page before any app code.
function watchClasses() {
  // [what the CSS keys on, the DOM it stands for]
  const states = [
    ["body.view-duomu", "#v-duomu:not([hidden])"],
    ["body.conv-detail-open", ":is(#v-auto, #v-wb).inbox-detail-open"],
    ["body.has-update", "body > #update-bar:not([hidden])"],
    ["body.icon-tips", ".icon-hover-tip"],
    ["#app.has-file.has-lark-file", "#app.has-file #fv-body .lk-actions"],
    ["#super-thread.has-rail", "#collie-rail:not([hidden])"],
    ["#super-thread.has-scrub", "#mobile-topic-scrub:not([hidden])"],
    ["#thread.has-rail", "#pane-rail:not([hidden])"],
    ["#x-thread.has-rail", "#ext-rail:not([hidden])"],
    ["#super-thread.has-working", "#super-thread:has(+ .working-row:not([hidden]))"],
    ["#x-thread.has-working", "#x-thread:has(+ .working-row:not([hidden]))"],
    ["#super-working[data-after-topic]", "#super-thread:has(> :nth-last-child(1 of :not(.pt-hide))[data-pt-end]) + #super-working"],
  ];
  window.__mismatches = new Set();
  window.__seen = new Set();
  const painted = new MessageChannel();
  // The banners sit below the chat header, whose height the task dock measures
  // before the first paint; the CSS fallback is only a guess.
  painted.port1.onmessage = () => {
    if (document.querySelector("body.view-duomu") && !document.documentElement.style.getPropertyValue("--duomu-head-h")) {
      window.__mismatches.add(`chat painted without its header height at ${location.hash}`);
    }
  };
  const check = () => {
    for (const [marker, source] of states) {
      const shown = !!document.querySelector(marker);
      if (shown) window.__seen.add(marker);
      if (shown !== !!document.querySelector(source)) window.__mismatches.add(`${marker} is ${shown} at ${location.hash}`);
    }
    if (document.querySelector(".event:not(.has-state) > .wstate, .event.has-state:not(:has(> .wstate))")) {
      window.__mismatches.add(`.event.has-state differs at ${location.hash}`);
    }
    painted.port2.postMessage(0);
    requestAnimationFrame(check);
  };
  requestAnimationFrame(check);
}

async function open(t, viewport, hash) {
  const touch = viewport !== DESKTOP;
  const context = await browser.newContext({ viewport, hasTouch: touch, isMobile: touch, locale: "zh-CN", serviceWorkers: "block", reducedMotion: "reduce" });
  t.after(() => context.close());
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context, { separateScripts: true });
  // The app keeps its functions private; publish them so a walk can start a
  // state the demo has no button for.
  const modules = readFileSync(`${demoDir}/app-modules.js`, "utf8").replace("const state = ", "const state = window.__app = ");
  await context.route("**/app-modules.js*", (route) => route.fulfill({ contentType: "text/javascript", body: modules }));
  await context.addInitScript(watchClasses);
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  const errors = [];
  page.on("pageerror", (err) => errors.push(err.message));
  await page.goto(DEMO_URL + "?clean" + hash);
  await page.locator("#app").waitFor({ state: "visible" });
  t.after(() => assert.deepEqual(errors, []));
  return page;
}

const frames = (page) => page.evaluate(() => new Promise((done) => {
  let left = 3;
  const next = () => (left-- ? requestAnimationFrame(next) : done());
  next();
}));
const has = (page, name) => page.evaluate((n) => !!document.querySelector(`:is(body, #app).${n}`), name);
const go = (page, hash) => page.evaluate((h) => { location.hash = h; }, hash);

// Wait for the expected states, then compare everything drawn so far.
async function expectStates(page, where, { on = [], off = [], tabbar }) {
  await page.waitForFunction(([yes, no]) => {
    const shown = (n) => !!document.querySelector(`:is(body, #app).${n}`);
    return yes.every(shown) && !no.some(shown);
  }, [on, off]).catch(async () => {
    const classes = await page.evaluate(() => `${document.body.className} | ${document.querySelector("#app").className}`);
    assert.fail(`${where}: expected ${on} and not ${off}, got ${classes}`);
  });
  await frames(page);
  assert.deepEqual(await page.evaluate(() => [...window.__mismatches]), [], where);
  if (tabbar !== undefined) assert.equal(await page.locator("#mob-tabbar").isVisible(), tabbar, `${where}: tab bar`);
}

async function offerUpdate(page) {
  await page.keyboard.press("Shift"); // a page nobody touched reloads by itself
  await page.evaluate(() => window.__app.offerReload());
  await page.locator("#update-bar").waitFor();
}

const bannerGaps = (page) => page.evaluate(() => {
  const box = (sel) => document.querySelector(sel).getBoundingClientRect();
  const head = box("#v-duomu > .d-head"), bar = box("#update-bar");
  const next = box("#v-duomu > .d-head ~ :not([hidden])");
  return {
    mob5Tab: document.body.classList.contains("mob-5tab"),
    barTop: Math.round(bar.top),
    headBelowBar: Math.round(head.top - bar.bottom),
    chatBelowHead: Math.round(next.top - head.bottom),
    belowHead: Math.round(bar.top - head.bottom),
    aboveChat: Math.round(next.top - bar.bottom),
  };
});

test("the update bar follows the chat header while the view and its status slots change", async (t) => {
  for (const viewport of [PHONE, COMPACT_FOLD, FOLDABLE]) {
    const size = `${viewport.width}px`;
    const page = await open(t, viewport, "#/settings/general");
    await expectStates(page, `${size} settings`, { off: ["view-duomu", "has-update"] });
    await offerUpdate(page);
    await expectStates(page, `${size} offered`, { on: ["has-update"], off: ["view-duomu"] });
    await go(page, "#/collie");
    await expectStates(page, `${size} chat`, { on: ["has-update", "view-duomu"] });
    for (const hidden of [false, true, false]) {
      await page.locator("#duomu-hdr-slots").evaluate((el, h) => { el.hidden = h; }, hidden);
      await frames(page);
      const g = await bannerGaps(page);
      if (g.mob5Tab) {
        assert.ok(g.barTop === 0 && g.headBelowBar >= 0 && g.headBelowBar <= 1 && g.chatBelowHead >= 0, `${size} slots hidden=${hidden}: barTop=${g.barTop}px, head ${g.headBelowBar}px below bar, chat ${g.chatBelowHead}px below header`);
      } else {
        assert.ok(g.belowHead >= 8 && g.belowHead <= 9 && g.aboveChat >= 4, `${size} slots hidden=${hidden}: ${g.belowHead}px below the header, ${g.aboveChat}px above the chat`);
      }
    }
    await page.goBack();
    await expectStates(page, `${size} back`, { on: ["has-update"], off: ["view-duomu"] });
    await page.goForward();
    await expectStates(page, `${size} forward`, { on: ["has-update", "view-duomu"] });
    await page.reload();
    await expectStates(page, `${size} reloaded`, { on: ["view-duomu"], off: ["has-update"] });
    assert.equal(await page.locator("#update-bar").count(), 0);
  }
});

test("conversation details hide the tab bar and give it back however they close", async (t) => {
  const row = "[data-conv]:visible";
  const page = await open(t, PHONE, "#/auto/inbox");
  await expectStates(page, "inbox", { off: ["conv-detail-open", "view-duomu"], tabbar: true });
  await page.locator(row).first().click();
  await expectStates(page, "inbox detail", { on: ["conv-detail-open"], tabbar: false });
  await page.goBack();
  await expectStates(page, "inbox after Back", { off: ["conv-detail-open"], tabbar: true });

  // Leaving by a link instead of Back, for example to the chat or a session.
  const session = await page.evaluate(() => document.querySelector('a[href^="#/p/"]').getAttribute("href"));
  for (const hash of ["#/collie", session, "#/tasks"]) {
    await go(page, "#/auto/inbox");
    await page.locator("#v-auto").locator(row).first().click();
    await expectStates(page, `inbox detail before ${hash}`, { on: ["conv-detail-open"], tabbar: false });
    await go(page, hash);
    await expectStates(page, `${hash} from an inbox detail`, { off: ["conv-detail-open"], tabbar: true });
    await page.goBack();
    await expectStates(page, `inbox detail after Back from ${hash}`, { on: ["conv-detail-open"], tabbar: false });
    await page.goBack();
    await expectStates(page, `inbox after two Backs from ${hash}`, { off: ["conv-detail-open"], tabbar: true });
  }

  await go(page, "#/wb/_/messages");
  await page.locator("#v-wb").locator(row).first().click();
  await expectStates(page, "workbench detail", { on: ["conv-detail-open"], tabbar: false });
  await page.goBack();
  await expectStates(page, "workbench after Back", { off: ["conv-detail-open"], tabbar: true });
  await page.locator("#v-wb").locator(row).first().click();
  await expectStates(page, "workbench detail again", { on: ["conv-detail-open"], tabbar: false });
  await go(page, "#/collie");
  await expectStates(page, "chat from a workbench detail", { on: ["view-duomu"], off: ["conv-detail-open"], tabbar: true });
});

test("the reader and the keyboard take the bottom edge from the tab bar and the composer", async (t) => {
  const page = await open(t, PHONE, WIDE_FILE);
  await expectStates(page, "file on load", { on: ["reading-file"], off: ["view-duomu"], tabbar: false });
  await go(page, "#/collie");
  await expectStates(page, "chat", { on: ["view-duomu"], off: ["reading-file"], tabbar: true });
  const composerGap = () => page.locator("#super-composer").evaluate((el) => getComputedStyle(el).paddingBottom);
  assert.equal(await composerGap(), "8px");
  await page.locator("#super-input").focus();
  await page.setViewportSize({ width: 390, height: 420 });
  await page.waitForFunction(() => document.documentElement.classList.contains("kb-open"));
  await expectStates(page, "keyboard up", { on: ["view-duomu"], tabbar: false });
  await page.evaluate(() => document.activeElement.blur());
  await page.setViewportSize(PHONE);
  await page.waitForFunction(() => !document.documentElement.classList.contains("kb-open"));
  await expectStates(page, "keyboard down", { on: ["view-duomu"], tabbar: true });
  await page.goBack();
  await expectStates(page, "file after Back", { on: ["reading-file"], off: ["view-duomu"], tabbar: false });
});

test("the Feishu reader marks the pane only while it is the open file", async (t) => {
  for (const viewport of [PHONE, DESKTOP]) {
    const size = `${viewport.width}px`;
    const page = await open(t, viewport, "#/collie");
    await expectStates(page, `${size} chat`, { on: ["view-duomu"], off: ["has-file", "has-lark-file"] });
    const openLark = () => page.evaluate(() => void window.duomuLarkReader.openLink({ url: "https://team.feishu.cn/docx/DOC1", title: "Plan", kind: "docx" }));
    await openLark();
    await expectStates(page, `${size} Feishu file`, { on: ["has-file", "has-lark-file"] });
    await page.evaluate(() => void window.__app.openFile("perf-audit-v1.4.md"));
    await expectStates(page, `${size} plain file`, { on: ["has-file"], off: ["has-lark-file"] });
    await openLark();
    await expectStates(page, `${size} Feishu file again`, { on: ["has-file", "has-lark-file"] });
    await page.evaluate(() => window.duomuLarkReader.close());
    await expectStates(page, `${size} closed`, { off: ["has-file", "has-lark-file"] });
    await openLark();
    await expectStates(page, `${size} opened once more`, { on: ["has-file", "has-lark-file"] });
    await page.goBack();
    await expectStates(page, `${size} after Back`, { off: ["has-file", "has-lark-file"] });
  }
});

test("prompt buttons use one hover tip, the page's own", async (t) => {
  const page = await open(t, DESKTOP, "#/collie");
  const button = page.locator(".prompt-buttons-dock [data-prompt-button][data-prompt-tip]:visible").first();
  const ownTip = () => button.evaluate((el) => getComputedStyle(el, "::after").content);
  if (!await has(page, "icon-tips")) assert.notEqual(await ownTip(), "none", "without the page's tip the button draws one");
  await button.hover();
  await page.locator(".icon-hover-tip:visible").waitFor();
  await expectStates(page, "tip shown", { on: ["icon-tips"] });
  assert.equal(await ownTip(), "none");
});

test("every page starts with the right states when it is loaded directly", async (t) => {
  for (const [hash, on, tabbar] of [
    ["#/collie", ["view-duomu"], true], ["#/today", [], true], ["#/tasks", [], true], ["#/more", [], true],
    ["#/auto/inbox", [], true], ["#/devices/machines", [], true], ["#/settings/general", [], true],
    [WIDE_FILE, ["reading-file"], false],
  ]) {
    const page = await open(t, PHONE, hash);
    const off = ["view-duomu", "reading-file", "conv-detail-open", "has-update", "has-lark-file"].filter((name) => !on.includes(name));
    await expectStates(page, hash, { on: ["show-main", ...on], off, tabbar });
    await page.context().close();
  }
});

test("chat rows, rails and topic spacing follow what is drawn", async (t) => {
  const seen = (page) => page.evaluate(() => [...window.__seen]);
  for (const viewport of [PHONE, DESKTOP]) {
    const size = `${viewport.width}px`;
    const page = await open(t, viewport, "#/collie");
    await expectStates(page, `${size} chat`, { on: ["view-duomu"] });
    // Filtering by topic hides rows, so another row becomes the last one.
    const topics = await page.locator("#ptx-bar [data-ptx-filter]").evaluateAll((els) => [...new Set(els.map((el) => el.dataset.ptxFilter))].filter(Boolean));
    assert.ok(topics.length >= 2, `${size}: the demo has topics to filter by`);
    for (const topic of [...topics.slice(0, 2), topics[1]]) {
      await page.evaluate((name) => document.querySelector(`#ptx-bar [data-ptx-filter="${CSS.escape(name)}"]`)?.click(), topic);
      await expectStates(page, `${size} filter ${topic}`, { on: ["view-duomu"] });
    }
    // A dispatch row carries its worker's state, which arrives and changes later.
    const row = page.locator('#super-thread .event[data-id="zz-spawn"]');
    const redraw = (change) => page.evaluate(({ ref, text }) => {
      const { sup, renderSuper } = window.__app;
      let entry = sup.entries.find((e) => e.id === "zz-spawn");
      if (!entry) sup.entries.push(entry = { id: "zz-spawn", role: "event", tone: "spawn", at: new Date().toISOString() });
      Object.assign(entry, { text, ref: ref ? sup.workers[0].name : "" });
      renderSuper({ force: true });
    }, change);
    for (const [change, state] of [[{ text: "sent" }, false], [{ text: "sent", ref: true }, true], [{ text: "sent again", ref: true }, true], [{ text: "sent" }, false]]) {
      await redraw(change);
      await expectStates(page, `${size} dispatch ${JSON.stringify(change)}`, { on: ["view-duomu"] });
      assert.equal(await row.evaluate((el) => el.classList.contains("has-state")), state, `${size} dispatch ${JSON.stringify(change)}`);
    }
    const sessions = await page.evaluate(() => ["#/p/", "#/x/"].map((kind) => document.querySelector(`a[href^="${kind}"]`)?.getAttribute("href")));
    for (const hash of [...sessions, "#/collie"]) {
      await go(page, hash);
      await expectStates(page, `${size} ${hash}`, hash === "#/collie" ? { on: ["view-duomu"] } : { off: ["view-duomu"] });
      if (!hash.startsWith("#/x/")) continue;
      for (const status of ["working", "idle", "blocked"]) {
        await page.evaluate((status) => {
          const { ext, extCur, extWorking } = window.__app;
          Object.assign(ext.find((x) => x.id === extCur), { live: true, status });
          extWorking();
        }, status);
        await expectStates(page, `${size} external session ${status}`, { off: ["view-duomu"] });
      }
    }
    for (const status of ["working", "idle"]) {
      await page.evaluate((status) => {
        const { sup, renderSuper } = window.__app;
        Object.assign(sup.router, { status, replied: false });
        renderSuper();
      }, status);
      await expectStates(page, `${size} Duomu ${status}`, { on: ["view-duomu"] });
    }
    // The chat may also be redrawn while another page is open.
    await go(page, "#/settings/general");
    await expectStates(page, `${size} settings`, { off: ["view-duomu"] });
    for (const step of ["first", "second"]) {
      await page.evaluate(() => {
        const last = [...document.querySelectorAll("#super-thread > :not(.pt-hide)")].at(-1);
        last.toggleAttribute("data-pt-end");
        window.__app.syncTopicDecor();
      });
      await expectStates(page, `${size} ${step} redraw behind settings`, { off: ["view-duomu"] });
    }
    const markers = await seen(page);
    for (const marker of [viewport === PHONE ? "#super-thread.has-scrub" : "#super-thread.has-rail", "#super-working[data-after-topic]", "#super-thread.has-working", "#x-thread.has-working"]) {
      assert.ok(markers.includes(marker), `${size}: the walk reached ${marker}, saw ${markers}`);
    }
  }
});
