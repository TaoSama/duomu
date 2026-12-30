// What a user fills in or picks in a bottom panel must survive a pull, also
// once it has left the screen (another step, a filter, a redraw, a second
// dialog). One case per panel that takes input, opened through its real entry.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, describe, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const require = createRequire(import.meta.url);
const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const DEMO = "http://collie-test.local/";
let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const options = { headless: true, args: ["--no-sandbox", "--disable-dev-shm-usage"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await require(playwright).chromium.launch(options);
});
after(async () => { await browser?.close(); });

async function open(t, route) {
  const context = await browser.newContext({
    viewport: { width: 390, height: 844 }, deviceScaleFactor: 2, hasTouch: true, isMobile: true,
    locale: "zh-CN", serviceWorkers: "block",
  });
  t.after(() => context.close());
  await context.route("**/*", (r) => r.abort());
  await installDemoRoute(context);
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  const errors = [];
  page.on("pageerror", (err) => errors.push(err.message));
  t.after(() => assert.deepEqual(errors, [], "no page errors"));
  await page.goto(DEMO + route, { waitUntil: "networkidle" });
  const cdp = await context.newCDPSession(page);
  const isOpen = (sel) => page.evaluate((s) => Boolean(document.querySelector(s)?.open), sel);
  const pull = async (sel) => {
    await page.waitForTimeout(250); // Past the opening animation.
    const box = await (await page.waitForFunction((s) => {
      const r = document.querySelector(s)?.getBoundingClientRect();
      return r && r.height > 20 && { x: r.x + r.width / 2, y: r.y + Math.min(20, r.height / 4) };
    }, sel)).jsonValue();
    const send = (type, y) => cdp.send("Input.dispatchTouchEvent", { type, touchPoints: y ? [{ x: Math.round(box.x), y: Math.round(y) }] : [] });
    const to = Math.min(838, box.y + 220);
    await send("touchStart", box.y);
    for (let i = 1; i <= 10; i++) {
      await page.waitForTimeout(14);
      await send("touchMove", box.y + (to - box.y) * i / 10);
    }
    await send("touchEnd");
    await page.waitForTimeout(600); // Past the exit or spring-back.
  };
  return {
    page,
    tap: (sel) => page.locator(sel).first().tap(),
    shown: (sel) => page.locator(sel).first().waitFor({ state: "visible" }),
    pull,
    keeps: async (sel, why) => { await pull(sel); assert.equal(await isOpen(sel), true, why); },
    closes: async (sel, why) => { await pull(sel); assert.equal(await isOpen(sel), false, why); },
    // Holds the matching POST until the returned function fails it.
    async stall(path) {
      await page.evaluate((part) => {
        const real = window.fetch;
        window.fetch = (url, opts) => String(url?.url || url).includes(part) && opts?.method === "POST"
          ? new Promise((_, reject) => { window.__failStalled = () => reject(new TypeError("offline")); })
          : real(url, opts);
      }, path);
      return () => page.evaluate(() => window.__failStalled());
    },
  };
}

async function openHandover(ui) {
  const { page, tap } = ui;
  await page.waitForFunction(() => document.querySelector("#more-menu [data-handover-open]")?.hidden === false);
  await tap('[data-menu="more-menu"]');
  await tap('#more-menu [data-handover-open="pane"]');
  await page.locator("#router-picker-go:not([disabled])").waitFor();
  await tap("#router-picker-go");
  await page.locator('#router-picker[data-handover-step="2"] [data-chars]').waitFor();
  await page.locator("#router-picker-go:not([disabled])").waitFor();
}

async function openPrompts({ tap, shown }) {
  await tap("#super-composer .attach");
  await tap('[data-attach="prompts"]');
  await shown('#prompt-library [data-action="new"]');
}

async function openScope({ tap, shown }) {
  await tap('[data-menu="duomu-menu"]');
  await tap("#duomu-menu [data-scope-sheet-open]");
  await shown('#scope-sheet textarea[name="instructions"]');
}

const pickScope = async ({ page, tap }, index) => {
  await tap("#scope-sheet-select + .pick");
  await page.locator("#pick-pop [role=option]").nth(index).tap();
  await page.waitForFunction((i) => document.querySelector("#scope-sheet-select")?.selectedIndex === i, index);
};

async function openLarkMenu({ page, tap }, action) {
  const bubble = page.locator('[data-msg-id="receipt-part"] [data-lark-message]');
  await bubble.scrollIntoViewIfNeeded();
  await page.waitForTimeout(150);
  await bubble.evaluate((el) => {
    const r = el.getBoundingClientRect();
    el.dispatchEvent(new PointerEvent("pointerdown", {
      bubbles: true, cancelable: true, isPrimary: true, pointerType: "touch",
      clientX: r.left + r.width / 2, clientY: r.top + r.height / 2,
    }));
  });
  await tap('dialog.lark-inbox-menu[open] [data-lark-menu-action="' + action + '"]');
}

async function openUrgent(ui) {
  await openLarkMenu(ui, "urgent");
  await ui.shown('input[data-urgent-uid="u_sun"]');
}

describe("filled in, out of sight, pulled", { concurrency: 3 }, () => {
  test("prompt library: variables behind the raw template", async (t) => {
    const ui = await open(t, "?clean#/duomu"), { page, tap, shown, keeps, closes } = ui, dlg = "#prompt-library";
    await openPrompts(ui);
    await tap(`${dlg} [data-action="new"]`);
    await page.locator("#prompt-text").fill("看 {{?file}}");
    await tap(`${dlg} [data-action="save"]`);
    await shown(`${dlg} .prompt-row`);
    await closes(dlg, "a saved template leaves nothing unsaved");
    await openPrompts(ui);
    await tap(`${dlg} .prompt-row:has-text("file") [data-action="use"]`);
    await page.locator("#prompt-field-0").fill("important-file.go");
    await tap(`${dlg} [data-action="raw"]`);
    await keeps(dlg, "variables hidden by the raw template are kept");
    await tap(`${dlg} [data-action="back-fill"]`);
    assert.equal(await page.locator("#prompt-field-0").inputValue(), "important-file.go");
  });

  test("add module: a web page behind the other sources, and back", async (t) => {
    const ui = await open(t, "#/wb/_/modules"), { page, tap, shown, keeps, closes } = ui;
    const add = () => tap("#wb-acts [data-wb-add-module]");
    const other = '#wb-edit [data-wb-web-source]:not([data-wb-web-source="web"])';
    await add();
    await shown("#wb-edit[open]");
    await tap(other);
    await shown("#wb-extensions[open]");
    await closes("#wb-extensions", "looking at the other sources is not an edit");
    await add();
    await page.locator("#wb-edit [name=url]").fill("https://unsaved.example.com");
    await page.locator("#wb-edit [name=title]").fill("Unsaved");
    await tap(other);
    await shown("#wb-extensions[open]");
    await keeps("#wb-extensions", "the page typed before is still unsaved");
    await tap('#wb-extensions [data-wb-add-source="web"]');
    await shown("#wb-edit[open]");
    await keeps("#wb-edit", "back on the web page it is still unsaved");
    assert.equal(await page.locator("#wb-edit [name=url]").inputValue(), "https://unsaved.example.com");
    await tap("#wb-edit [data-wb-cancel]");
    await add();
    await shown("#wb-edit[open]");
    await closes("#wb-edit", "a new module starts clean");
  });

  test("Feishu urgent: a member filtered out by the search", async (t) => {
    const ui = await open(t, "#/inbox/larkx/oc_5"), { page, tap, shown, keeps, closes } = ui, dlg = "dialog.lark-urgent-dialog";
    await openUrgent(ui);
    await page.locator("[data-urgent-search]").fill("zzz");
    await closes(dlg, "searching alone is not an edit");
    await openUrgent(ui);
    await tap('.urgent-row:has(input[data-urgent-uid="u_chen"])');
    const count = await page.locator("[data-urgent-count]").textContent();
    await page.locator("[data-urgent-search]").fill("NO_SUCH_MEMBER");
    await shown(".lark-urgent-empty");
    await keeps(dlg, "a filtered-out choice is kept");
    assert.equal(await page.locator("[data-urgent-count]").textContent(), count);
  });

  test("Feishu forward target and the name of a new workbench group", async (t) => {
    const ui = await open(t, "#/inbox/larkx/oc_5"), { page, tap, keeps, closes } = ui, dlg = "dialog:has([data-lark-forward-target])";
    await openLarkMenu(ui, "forward");
    await closes(dlg, "nothing picked");
    await openLarkMenu(ui, "forward");
    await tap("[data-lark-forward-target] + .pick");
    await page.locator("#pick-pop [role=option]").nth(1).tap();
    await keeps(dlg, "a picked chat");
    await page.evaluate((s) => { document.querySelector(s).close(); location.hash = "#/wb/_/settings"; }, dlg);
    await tap("[data-wb-newgroup]");
    await page.locator("#ask input").fill("x");
    await page.locator("#ask input").fill("");
    await keeps("#ask", "a name typed and cleared");
    await tap("[data-ask-cancel]");
    await tap("[data-wb-newgroup]");
    await closes("#ask", "the next question starts clean");
  });

  test("project scope: switching the object is not an edit, typing is", async (t) => {
    const ui = await open(t, "?clean#/duomu"), { page, keeps, closes } = ui, dlg = "#scope-sheet";
    await openScope(ui);
    await pickScope(ui, 1);
    await closes(dlg, "only looking at another object");
    await openScope(ui);
    await pickScope(ui, 1);
    await page.locator(`${dlg} textarea[name="instructions"]`).fill("draft");
    await keeps(dlg, "typed after switching");
    await pickScope(ui, 0);
    await closes(dlg, "another object starts clean");
  });

  for (const [name, route, path, dlg, go, prepare] of [
    ["new session", "?clean#/", "/api/agents", "#launch", "#launch-go", (ui) => ui.tap("#new-btn")],
    ["handover", "?clean#/p/w8%3Ap1", "/api/handover/switch", "#router-picker", "#router-picker-go", openHandover],
    ["project scope", "?clean#/duomu", "/api/super/project-scopes", "#scope-sheet", "#scope-sheet [data-scope-save]", openScope],
  ]) test(`${name}: untouched, but being submitted`, async (t) => {
    const ui = await open(t, route), { page, tap, shown, keeps, closes } = ui;
    await prepare(ui);
    await shown(`${dlg}[open]`);
    const fail = await ui.stall(path);
    await tap(go);
    await page.waitForFunction(() => window.__failStalled);
    await keeps(dlg, "a pull must not close it while the request runs");
    await fail();
    await page.locator(`${go}:not([aria-busy])`).waitFor();
    await closes(dlg, "and closes it again once the request failed");
  });

  test("paste, autofill and input-method text count without a focus event first", async (t) => {
    const { page, tap, shown, keeps } = await open(t, "?clean#/duomu");
    await page.locator("#super-input").fill("pasted text");
    await page.locator("#super-input").press("Control+a");
    await page.locator("#super-input").press("Control+c");
    await page.evaluate(() => { location.hash = "#/"; });
    const close = () => page.evaluate(() => document.getElementById("launch").close());
    await tap("#new-btn");
    await shown("#launch[open]");
    await page.locator("#l-prompt").focus();
    await page.keyboard.press("Control+v");
    assert.equal(await page.locator("#l-prompt").inputValue(), "pasted text");
    await keeps("#launch", "pasted text is kept");
    await close();
    await tap("#new-btn");
    await page.evaluate(() => {
      const input = document.getElementById("l-prompt");
      input.value = "autofilled";
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await keeps("#launch", "autofilled text is kept");
    await close();
    await tap("#new-btn");
    await page.locator("#l-prompt").focus();
    const cdp = await page.context().newCDPSession(page);
    await cdp.send("Input.imeSetComposition", { text: "你好", selectionStart: 2, selectionEnd: 2 });
    await keeps("#launch", "text still being composed is kept");
  });

  test("prompt button editor, description and import", async (t) => {
    const { page, tap, shown, keeps } = await open(t, "?clean#/auto/hooks/ext/prompt-buttons"), editor = "dialog.pb-editor-sheet";
    await tap("[data-pb-describe-open]");
    await page.locator("[data-pb-desc-text]").fill("在代码块顶栏加一个预览按钮检查 SQL 性能");
    await tap("[data-pb-desc-local]");
    await tap("[data-pb-desc-edit]");
    await shown(`${editor}[open]`);
    await keeps(editor, "the described button is not saved yet");
    await tap(`${editor} [data-pb-ed-close]`);
    await tap("[data-pb-edit]");
    await tap(`${editor} [data-pb-ed-icon]:not(.on)`);
    await keeps(editor, "an icon picked before a redraw");
    await tap(`${editor} [data-pb-ed-close]`);
    await tap("[data-pb-import-open]");
    const box = page.locator("[data-pb-import-text]");
    await box.fill("{}");
    await box.fill("");
    await keeps("dialog.pb-import-sheet[open]", "import text, also after clearing it");
  });

  test("bookmark, reminder, GitHub and clear-pending", async (t) => {
    const { page, tap, shown, keeps } = await open(t, "#/duomu");
    await tap("[data-toggle-pending]").catch(() => {});
    await tap("[data-clear-all]");
    await tap("#clear-pending-sheet .sheet-item");
    await keeps("#clear-pending-sheet", "a choice redrawn with the list");
    await tap("#clear-pending-cancel");
    await tap("#task-btn");
    await page.locator("#task-panel button").filter({ hasText: "书签" }).first().tap();
    await tap("#task-panel [data-bm-more]");
    await tap("button[data-row-pop='edit']");
    await tap('#bm-edit-sheet [data-pick-tag][aria-pressed="false"]');
    await keeps("#bm-edit-sheet", "a picked tag");
    await page.evaluate(() => document.getElementById("bm-edit-sheet").close());
    await page.evaluate(() => document.getElementById("task-reminder").showModal());
    await page.locator("#task-reminder-at").fill("2026-12-31T15:45");
    await page.locator("#task-reminder-at").fill("");
    await keeps("#task-reminder", "a reminder time set and cleared");
    await page.evaluate(() => { document.getElementById("task-reminder").close(); location.hash = "#/auto/inbox"; });
    await tap('button[data-inbox-channel="github"]');
    await tap('button[data-gh="settings"]');
    await page.locator('#github-settings input[name="repo"]').fill("acme/demo");
    await tap("#github-settings [data-gh-add]");
    await keeps("#github-settings", "a repository added to the list");
  });

  test("knowledge base dialogs and standby isolation", async (t) => {
    const { page, tap, shown, keeps } = await open(t, "?clean#/auto/kb");
    await tap('[data-kb-open="chat-weekly"]');
    await tap("[data-kb-promote]");
    await tap('#kb-promote-dialog [data-promote-kind="person"]');
    await keeps("#kb-promote-dialog", "a picked archive kind");
    await tap("#kb-promote-dialog [data-kb-sheet-close]");
    await page.evaluate(() => { location.hash = "#/auto/hooks/ext/kb"; });
    await tap("#kb-add-override");
    await tap("#kb-override-mode + .pick");
    await page.locator("#pick-pop [role=option]").nth(1).tap();
    await keeps("#kb-override-dialog", "a picked policy");
    const ha = await open(t, "?ha=outage&clean#/devices/connect");
    await ha.tap('[data-ha-act="rec-promote"]');
    await ha.tap("#ha-oob-check");
    await ha.keeps("#ha-oob-dlg", "the isolation confirmation");
  });

  test("workbench assistant: typed, handed over from the palette, and sent", async (t) => {
    const { page, tap, shown, keeps, closes } = await open(t, "?clean#/wb/books"), dlg = "#wb-assistant";
    await tap("[data-wb-assist]");
    await shown(`${dlg}[open]`);
    await closes(dlg, "just opened");
    await tap("[data-wb-assist]");
    await page.locator("#wb-assistant-question").fill("draft");
    await page.locator("#wb-assistant-question").fill("");
    await keeps(dlg, "typed and cleared");
    await tap("#wb-assistant-close");
    await tap("[data-wb-assist]");
    await page.locator("#wb-assistant-question").fill("a question");
    await keeps(dlg, "a question not sent yet");
    await page.locator("#wb-assistant-send:not([disabled])").tap();
    await page.waitForFunction(() => !document.getElementById("wb-assistant-question").value);
    await closes(dlg, "nothing is left once it was sent");
    await page.evaluate(() => { location.hash = "#/wb"; });
    await tap("[data-wb-switch]:visible");
    await page.locator("#wb-module-query").fill("what changed");
    await page.keyboard.press("Enter");
    await shown(`${dlg}[open]`);
    await keeps(dlg, "a question typed in the palette");
  });

  test("message rules keep their own discard question, also from the log tab", async (t) => {
    const { page, tap, shown, pull, closes } = await open(t, "?clean#/auto/hooks/ext/larkx"), dlg = "dialog.mt-sheet";
    await tap("[data-mt-open]");
    await shown(`${dlg}[open]`);
    await closes(dlg, "untouched rule");
    await tap("[data-mt-open]");
    await page.locator(`${dlg} [data-mt-field="name"]`).fill("renamed");
    await tap(`${dlg} .mt-sheet-subbar [data-mt-tab="logs"]`);
    await pull(dlg);
    await shown("#ask[open]");
    await tap("[data-ask-cancel]");
    await shown(`${dlg}[open]`);
  });

  // The demo has no task with a delivery and no result to forward: these two
  // use the panel's own markup, filled in as its script does.
  test("task delivery link and prompt result recipient", async (t) => {
    const { page, tap, keeps } = await open(t, "?clean#/duomu");
    await page.evaluate(() => {
      const dlg = document.getElementById("task-delivery");
      dlg.insertAdjacentHTML("beforeend", '<form id="t-form"><input type="url" id="t-url"><button class="btn">添加</button></form>');
      dlg.showModal();
    });
    await page.locator("#t-url").fill("https://example.com/pull/1");
    await page.evaluate(() => { document.getElementById("t-form").hidden = true; });
    await keeps("#task-delivery", "a link behind the folded form");
    await page.evaluate(() => {
      document.getElementById("task-delivery").close();
      const dlg = document.querySelector("dialog.prompt-result-sheet");
      dlg.querySelector(".pb-lark-panel").hidden = false;
      dlg.querySelector(".pb-lark-panel").innerHTML = '<select id="t-sel"><option value=""></option><option value="a">A</option></select>';
      dlg.showModal();
    });
    await tap("#t-sel + .pick");
    await page.locator("#pick-pop [role=option]").nth(1).tap();
    await keeps("dialog.prompt-result-sheet", "a picked recipient");
  });

  // These are not dialogs: a pull leaves them, and the draft stays with the session.
  test("session composer keeps its draft after the page is pulled away", async (t) => {
    const { page, tap, pull } = await open(t, "?clean#/"), id = "w5:p1";
    await page.evaluate((p) => { location.hash = `#/p/${encodeURIComponent(p)}`; }, id);
    await page.locator("#composer textarea").fill("half a message");
    await pull("#detail .d-title");
    await page.waitForFunction(() => !location.hash.startsWith("#/p/"));
    await page.evaluate((p) => { location.hash = `#/p/${encodeURIComponent(p)}`; }, id);
    await page.waitForFunction(() => document.querySelector("#composer textarea")?.value === "half a message");
  });

  // Same-tick Back right after an edit must never beat dirty detection: icon button
  // (including when propagation stops at the dialog), switch, select, and text input.
  // Reverting to the original value still prompts; the close (x) button still closes.
  test("same-tick Back after icon, switch, select, or text edit asks before closing", async (t) => {
    const { page, tap, shown } = await open(t, "?clean#/changelog");
    const route = "#/auto/hooks/ext/prompt-buttons", dlg = ".pb-editor-sheet";
    await page.evaluate((h) => { location.hash = h; }, route);
    await page.waitForFunction((h) => location.hash === h, route);
    const cases = [
      {
        name: "icon button (including stopPropagation)",
        mutate: () => {
          const d = document.querySelector(".pb-editor-sheet[open]"), orig = d.querySelector("[data-pb-ed-icon].on").dataset.pbEdIcon;
          d.addEventListener("click", (e) => e.stopPropagation(), { once: true });
          d.querySelector("[data-pb-ed-icon]:not(.on)").click();
          return orig;
        },
        revert: (orig) => document.querySelector(`.pb-editor-sheet[open] [data-pb-ed-icon="${orig}"]`).click(),
      },
      {
        name: "switch checkbox",
        mutate: () => { const el = document.querySelector(".pb-editor-sheet[open] [data-pb-ed-show-label]"); el.click(); },
        revert: () => document.querySelector(".pb-editor-sheet[open] [data-pb-ed-show-label]").click(),
      },
      {
        name: "select dropdown",
        mutate: () => {
          const el = document.querySelector(".pb-editor-sheet[open] #pb-ed-dock"), orig = el.value;
          el.value = [...el.options].find((o) => o.value !== orig).value;
          el.dispatchEvent(new Event("input", { bubbles: true }));
          el.dispatchEvent(new Event("change", { bubbles: true }));
          return orig;
        },
        revert: (orig) => {
          const el = document.querySelector(".pb-editor-sheet[open] #pb-ed-dock");
          el.value = orig;
          el.dispatchEvent(new Event("input", { bubbles: true }));
          el.dispatchEvent(new Event("change", { bubbles: true }));
        },
      },
      {
        name: "text input",
        mutate: () => { const el = document.querySelector(".pb-editor-sheet[open] #pb-ed-label"), o = el.value; el.value = "same-tick"; el.dispatchEvent(new Event("input", { bubbles: true })); return o; },
        revert: (orig) => { const el = document.querySelector(".pb-editor-sheet[open] #pb-ed-label"); el.value = orig; el.dispatchEvent(new Event("input", { bubbles: true })); },
      },
    ];
    for (const c of cases) {
      await page.waitForFunction(() => !history.state?.overlays?.length);
      await tap("[data-pb-new]");
      await shown(`${dlg}[open]`);
      await page.waitForFunction(() => history.state?.overlays?.length === 1);
      const { dirty, orig } = await page.evaluate((fnSrc) => {
        const origVal = eval(`(${fnSrc})`)(), el = document.querySelector(".pb-editor-sheet[open]");
        const dirtyNow = globalThis.duomuSheetGuard.hasUnsavedSheetEdits(el);
        history.back();
        return { dirty: dirtyNow, orig: origVal };
      }, c.mutate.toString());
      assert.equal(dirty, true, `${c.name}: dirty synchronously on the same tick`);
      await shown("#ask[open]");
      await tap("#ask [data-ask-cancel]");
      await page.waitForFunction(() => !document.querySelector("#ask[open]") && history.state?.overlays?.length === 1);
      await page.evaluate(({ fnSrc, origVal }) => { eval(`(${fnSrc})`)(origVal); history.back(); }, { fnSrc: c.revert.toString(), origVal: orig });
      await shown("#ask[open]");
      await tap("#ask [data-ask-cancel]");
      await page.waitForFunction(() => !document.querySelector("#ask[open]"));
      await tap(`${dlg} .sheet-head [data-pb-ed-close]`);
      await page.waitForFunction(() => !document.querySelector(".pb-editor-sheet[open]"));
      assert.equal(await page.locator("#ask[open]").count(), 0, `${c.name}: close (x) closes without asking`);
    }
  });

  // Programmatic change events (imgedit sync on avatar crop open, workbench
  // language switch) must not mark an untouched sheet as edited.
  test("untouched avatar crop closes on Back without asking", async (t) => {
    const { page, tap, shown } = await open(t, "#/auto/hooks/ext/lark-bot");
    await tap("[data-bot-add]");
    await shown(".lark-bot-wizard[open]");
    const png1x1 = Buffer.from("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+aRX0AAAAASUVORK5CYII=", "base64");
    await page.locator("[data-signup-avatar-input]").setInputFiles({ name: "a.png", mimeType: "image/png", buffer: png1x1 });
    await shown("#imgedit[open][data-avatar-crop]");
    await page.waitForFunction(() => document.querySelector("#imgedit .lb-status")?.hidden === true);
    assert.equal(await page.evaluate(() => globalThis.duomuSheetGuard.hasUnsavedSheetEdits(document.getElementById("imgedit"))), false, "untouched avatar crop must stay clean");
    await page.evaluate(() => history.back());
    await page.waitForFunction(() => !document.querySelector("#imgedit[open]"));
    assert.equal(await page.locator("#ask[open]").count(), 0, "Back on untouched avatar crop closes without #ask");
  });

  test("workbench add-module sheet stays clean across language switch", async (t) => {
    const { page, tap, shown } = await open(t, "#/wb/_/modules");
    await tap("#wb-acts [data-wb-add-module]");
    await shown("#wb-edit[open]");
    await page.waitForFunction(() => history.state?.overlays?.length === 1);
    await page.evaluate(() => globalThis.DuomuI18n.setLang("en"));
    assert.equal(await page.evaluate(() => globalThis.duomuSheetGuard.hasUnsavedSheetEdits(document.getElementById("wb-edit"))), false, "language switch on untouched add-module sheet must stay clean");
    await page.evaluate(() => history.back());
    await page.waitForFunction(() => !document.querySelector("#wb-edit[open]"));
    assert.equal(await page.locator("#ask[open]").count(), 0, "Back on untouched add-module sheet after lang switch closes without #ask");
  });
});
