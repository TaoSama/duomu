// A phone on its side: bars at the bottom of the page stay above the home
// indicator, also when Safari hides its toolbar and reports a 5px bottom inset.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import path from "node:path";
import { after, before, test } from "node:test";
import { appStarted, demoDir, installDemoRoute, measureSettled } from "./activity-log-browser-harness.mjs";
import { DEMO_URL, launchChromium } from "./mobile-5tab-browser-harness.mjs";

const IPHONE = "Mozilla/5.0 (iPhone; CPU iPhone OS 18_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.5 Mobile/15E148 Safari/604.1";
const IPAD = IPHONE.replace("iPhone; CPU iPhone OS", "iPad; CPU OS");
const DESKTOP = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Safari/537.36";
const ANDROID = "Mozilla/5.0 (Linux; Android 16; Pixel 9) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Mobile Safari/537.36";
// Safari on a phone with a notch: the toolbar changes the page height and the bottom inset.
const TOOLBAR_HIDDEN = { height: 382, left: 62, right: 62, bottom: 5 };
const TOOLBAR_SHOWN = { height: 319, left: 62, right: 62, bottom: 21 };
const click = (selector) => async (page) => {
  const target = page.locator(selector).first();
  await target.waitFor({ state: "attached" });
  await target.evaluate((el) => el.click());
};
const openPane = (mode) => async (page) => {
  await click('[href^="#/p/"]')(page);
  await click(`#mode-seg [data-mode="${mode}"]`)(page);
};
const openAside = async (page) => {
  const reply = page.locator("#super-thread .msg.assistant .chat-quote-body p", { hasText: "结论：分页重复" }).first();
  await reply.waitFor();
  await reply.evaluate((el) => { el.scrollIntoView({ block: "center" }); getSelection().selectAllChildren(el); });
  await page.locator(".chat-quote-bar:not([hidden]) [data-aside]").waitFor();
  await click(".chat-quote-bar [data-aside]")(page);
};
const selectFileText = async (page) => {
  // Quotes carry a content hash, which needs WebCrypto; the demo origin is plain http.
  await page.evaluate(() => Object.defineProperty(crypto, "subtle", { value: { digest: async () => new ArrayBuffer(32) } }));
  await click("#super-thread a.fpath:not(.img-link)")(page);
  await page.locator("#fv-body [data-source-line]").first().waitFor();
  await page.evaluate(() => getSelection().selectAllChildren(document.querySelector("#fv-body [data-source-line]")));
};
const BARS = {
  chat: { hash: "#/duomu", bar: "#super-composer .cbox" },
  session: { hash: "#/duomu", prepare: click('[href^="#/p/"]'), bar: "#detail .composer .cbox" },
  external: { hash: "#/x/x1", bar: "#v-ext .composer .cbox" },
  topic: { hash: "#/duomu", prepare: click("#super-thread .pt-badge"), bar: ".runpane .composer .cbox" },
  settings: { hash: "#/settings/duomu", bar: ".set-actions .btn" },
  inbox: { hash: "#/auto/inbox", prepare: click("#v-auto .conv, #v-auto [data-conv]"), bar: "#v-auto .conv-dock .cbox" },
  log: { hash: "#/duomu", prepare: openPane("log"), bar: "#detail .composer .cbox" },
  aside: { hash: "#/duomu", prepare: openAside, bar: ".aside-sheet[open] .composer .cbox" },
  dialog: { hash: "#/duomu", prepare: click("[data-clear-all]"), bar: ".sheet[open] .sheet-foot .btn" },
  keys: { hash: "#/duomu", prepare: openPane("screen"), bar: "#keys button" },
  quote: { hash: "#/duomu", prepare: selectFileText, bar: ".qt-row .qt-to" },
};
let browser;

before(async () => { browser = await launchChromium(); });
after(async () => { await browser?.close(); });

async function openBar(t, name, { ua = IPHONE, width = 874, touch = true, locale = "zh-CN", savedPrompts = [], ...phone }) {
  const context = await browser.newContext({
    viewport: { width, height: phone.height }, userAgent: ua, hasTouch: touch, isMobile: touch,
    locale, serviceWorkers: "block", reducedMotion: "reduce",
  });
  t.after(() => context.close());
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context);
  // The demo's outside sessions are read-only; make them writable to get the input box.
  await context.route("**/demo.js*", (route) => route.fulfill({
    contentType: "text/javascript",
    body: readFileSync(path.join(demoDir, "demo.js"), "utf8")
      .replaceAll("can_send: false", "can_send: true")
      .replace("const savedPrompts = []", `const savedPrompts = ${JSON.stringify(savedPrompts)}`),
  }));
  const page = await context.newPage();
  const cdp = await context.newCDPSession(page);
  const resize = async ({ height, left = 0, right = 0, bottom = 0 }) => {
    await page.setViewportSize({ width, height });
    await cdp.send("Emulation.setSafeAreaInsetsOverride", { insets: { top: 0, left, right, bottom } });
  };
  await resize(phone);
  const { hash, prepare, bar } = BARS[name];
  await page.goto(`${DEMO_URL}?clean${hash}`);
  await appStarted(page);
  await prepare?.(page);
  await page.locator(bar).filter({ visible: true }).first().waitFor();
  // Free space between the lowest control of the bar and the page's end.
  const gap = () => measureSettled(page, bar, (elements) => Math.min(...elements
    .filter((el) => el.checkVisibility())
    .map((el) => Math.round((innerHeight - el.getBoundingClientRect().bottom) * 10) / 10)));
  return { page, resize, gap };
}

for (const name of Object.keys(BARS)) {
  test(`${name}: the bottom bar clears the home indicator with Safari's toolbar shown or hidden`, async (t) => {
    const { resize, gap } = await openBar(t, name, TOOLBAR_SHOWN);
    assert.equal(await gap(), 21);
    await resize(TOOLBAR_HIDDEN);
    assert.equal(await gap(), 20.7);
  });
}

test("the smallest notch keeps the bar above the indicator", async (t) => {
  const { gap } = await openBar(t, "chat", { width: 812, height: 355, left: 44, right: 44, bottom: 5 });
  assert.ok(await gap() >= 14);
});

test("the open keyboard still drops the padding", async (t) => {
  const { page, gap } = await openBar(t, "chat", TOOLBAR_HIDDEN);
  await page.evaluate(() => document.documentElement.classList.add("kb-open"));
  assert.equal(await gap(), 6);
});

test("other devices and orientations keep their padding", async (t) => {
  const cases = {
    "Android landscape": [6, { ua: ANDROID, height: 382, left: 32 }],
    "iPhone with a home button": [6, { width: 667, height: 331 }],
    "iPhone portrait": [58, { width: 402, height: 760 }],
    "unfolded foldable": [12, { ua: ANDROID, width: 820, height: 900, left: 32 }],
    desktop: [12, { ua: DESKTOP, width: 1440, height: 900, touch: false }],
  };
  for (const [label, [expected, device]] of Object.entries(cases)) {
    const { gap } = await openBar(t, "chat", device);
    assert.equal(await gap(), expected, label);
  }
});

test("terminal keys never touch the edge, and take no more height where they had room", async (t) => {
  const PORTRAIT = { width: 402, height: 760, bottom: 34 };
  const cases = {
    "Android landscape": [8, { ua: ANDROID, height: 382, left: 32 }],
    "Android portrait": [8, { ua: ANDROID, width: 412, height: 860 }],
    "unfolded foldable": [8, { ua: ANDROID, width: 820, height: 900 }],
    // The same as before the fix.
    "iPhone portrait": [26, PORTRAIT],
    iPad: [12, { ua: IPAD, width: 1180, height: 820, bottom: 20 }],
    "keyboard open": [0, PORTRAIT, "kb-open"],
    desktop: [8, { ua: DESKTOP, width: 1440, height: 900, touch: false }],
  };
  for (const [label, [expected, device, state]] of Object.entries(cases)) {
    const { page } = await openBar(t, "keys", device);
    if (state) await page.evaluate((name) => document.documentElement.classList.add(name), state);
    // To the end of the session view: upright phones have the tab bar below it.
    const gap = await measureSettled(page, "#keys", ([keys]) => {
      const button = [...keys.querySelectorAll("button")].find((el) => el.checkVisibility());
      return Math.round((keys.parentElement.getBoundingClientRect().bottom - button.getBoundingClientRect().bottom) * 10) / 10;
    });
    assert.equal(gap, expected, label);
  }
});

for (const [mode, device, extra] of [
  ["screen", TOOLBAR_HIDDEN],
  ["screen", { ua: ANDROID, width: 640, height: 99 }],
  ["log", TOOLBAR_HIDDEN],
  ["log", { ...TOOLBAR_HIDDEN, width: 812, locale: "en-US" }, "pastes"],
  ["log", { ua: ANDROID, width: 710, height: 99 }, "files"],
  ["log", { ua: ANDROID, width: 932, height: 99 }, "qd"],
  ["log", { ua: ANDROID, width: 568, height: 120 }],
  ["log", { ua: ANDROID, width: 701, height: 99 }],
  ["log", { ua: ANDROID, width: 780, height: 99, left: 44, right: 44, locale: "en-US" }, "queue"],
]) {
  test(`landscape keyboard keeps ${mode} above the keys and controls visible at ${device.width ?? 874}px`, async (t) => {
    const { page } = await openBar(t, mode === "screen" ? "keys" : "log", device);
    await page.locator(mode === "screen" ? "#term-kbd" : "#input").click();
    // Safari only shrinks the visual viewport. Android already resized the layout.
    const height = device.ua === ANDROID ? device.height : extra ? 99 : 120;
    await page.evaluate(({ height, extra }) => {
      document.documentElement.classList.add("kb-open");
      document.documentElement.style.setProperty("--vh", height + "px", "important");
      if (extra === "files") {
        const files = document.querySelector("#composer .files");
        files.hidden = false;
        files.innerHTML = '<span class="file"><svg></svg><span class="fn">Long attachment file name.txt</span><button>×</button></span>'.repeat(2);
      } else if (extra === "pastes" || extra === "qd") {
        const row = document.querySelector("#composer ." + extra) || document.createElement("div");
        row.className = extra;
        row.hidden = false;
        row.textContent = "A long passage of text ".repeat(12);
        document.querySelector("#composer .composer-editor").before(row);
      } else if (extra === "queue") {
        const bar = document.querySelector("#pane-model-queue-bar");
        bar.hidden = false;
        bar.innerHTML = '<span class="bar-text">Pending change</span><button class="bar-close">Cancel</button>';
        document.querySelector("#composer .chips").insertAdjacentHTML("beforeend",
          '<span class="pick chip">Long model name with several options</span>');
      }
    }, { height, extra });
    const bounds = await measureSettled(page, "#viewer, #keys, #composer", ([viewer, keys, composer]) => {
      const active = viewer.querySelector("." + viewer.dataset.mode);
      const line = viewer.dataset.mode === "log" ? parseFloat(getComputedStyle(active).lineHeight)
        : active.querySelector(".xterm-rows > div").getBoundingClientRect().height;
      const editor = composer.querySelector(".composer-editor").getBoundingClientRect();
      const dock = composer.querySelector(".prompt-buttons-dock")?.getBoundingClientRect();
      return {
        line, height: active.getBoundingClientRect().height,
        content: active.getBoundingClientRect().bottom, keys: keys.getBoundingClientRect().top,
        controls: Math.max(keys.getBoundingClientRect().bottom, composer.getBoundingClientRect().bottom),
        view: viewer.parentElement.getBoundingClientRect().bottom,
        send: composer.querySelector(".send").getBoundingClientRect().right,
        right: viewer.parentElement.getBoundingClientRect().right,
        dockBeforeInput: !dock?.width || dock.right <= editor.left,
      };
    });
    const detail = JSON.stringify(bounds);
    assert.ok(bounds.height >= bounds.line && bounds.content <= bounds.keys, detail);
    assert.ok(bounds.controls <= bounds.view && bounds.view === height, detail);
    assert.ok(bounds.dockBeforeInput && bounds.send <= bounds.right, detail);
    if (extra === "files") {
      const files = page.locator("#composer .files");
      assert.equal(await files.evaluate((el) => getComputedStyle(el).overflowX), "auto");
      await page.evaluate(() => {
        document.activeElement.blur();
        document.documentElement.classList.remove("kb-open");
        document.documentElement.style.removeProperty("--vh");
      });
      await page.setViewportSize({ width: 390, height: 844 });
      assert.equal(await files.evaluate((el) => getComputedStyle(el).flexWrap), "wrap");
    }
  });
}

for (const [trigger, popup] of [["/", ".slash-pop:not(.prompt-colon-pop)"], [":", ".prompt-colon-pop"]]) {
  for (const device of [TOOLBAR_HIDDEN, { ua: ANDROID, width: 710, height: 120 }]) {
    test(`landscape keyboard preserves the ${trigger} picker in log mode at ${device.width ?? 874}px`, async (t) => {
      const { page } = await openBar(t, "log", {
        ...device, savedPrompts: [{ id: "progress", title: "进度", text: "总结当前进度" }],
      });
      const input = page.locator("#input");
      await input.click();
      await page.evaluate((height) => {
        document.documentElement.classList.add("kb-open");
        document.documentElement.style.setProperty("--vh", height + "px", "important");
      }, device.ua === ANDROID ? device.height : 150);
      await input.pressSequentially(trigger);
      const selector = `#composer .cbox > ${popup}:not([hidden])`;
      await page.locator(`html.kb-open ${selector} .po`).first().waitFor({ timeout: 5000 });
      const height = () => measureSettled(page, selector, ([pop]) => pop.getBoundingClientRect().height);
      const openHeight = await height();
      // The compact row must leave floating pickers at their normal height.
      await page.evaluate(() => document.documentElement.classList.remove("kb-open"));
      assert.equal(openHeight, await height());
    });
  }
}
