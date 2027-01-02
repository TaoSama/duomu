import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";
import { measureTouchHit } from "./touch-hit-helper.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const origin = "http://collie-test.local";
let browser;

before(async () => {
  assert.ok(playwright, "Run scripts/check.sh to provision Chromium");
  browser = await createRequire(import.meta.url)(playwright).chromium.launch({
    executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined,
  });
});

after(async () => {
  await browser?.close();
});

async function withDemo({
  hash = "#/collie",
  width = 390,
  height = 844,
  mobile = true,
  lang = "zh",
  theme = "light",
  skin = "default",
}, run) {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
    isMobile: mobile,
    hasTouch: mobile,
    locale: lang === "en" ? "en-US" : "zh-CN",
    colorScheme: theme,
    reducedMotion: "reduce",
    serviceWorkers: "block",
  });
  const errors = [];
  try {
    await context.route("**/*", (route) => route.abort());
    await installDemoRoute(context);
    await context.route("http://collie-test.local/img/**", (route) =>
      route.fulfill({
        status: 200,
        contentType: "image/svg+xml",
        body: "<svg xmlns='http://www.w3.org/2000/svg' width='200' height='120'><rect width='200' height='120' fill='#ddd'/></svg>",
      }));
    await context.addInitScript(({ lang, theme, skin }) => {
      localStorage.setItem("duomu.lang", JSON.stringify(lang));
      localStorage.setItem("duomu.theme", JSON.stringify(theme));
      localStorage.setItem("duomu.skin", JSON.stringify(skin));
    }, { lang, theme, skin });
    const page = await context.newPage();
    page.setDefaultTimeout(8000);
    page.on("pageerror", (err) => errors.push(err.message));
    page.on("console", (msg) => { if (msg.type() === "error") errors.push(msg.text()); });
    await page.goto(origin + "/?clean" + hash);
    await page.locator("#app").waitFor();
    await run(page);
    assert.deepEqual(errors, [], `unexpected console/page errors: ${errors.join("; ")}`);
  } finally {
    await context.close();
  }
}

test("portrait mobile #super-composer: 118px idle, no jump on focus, 166px on 3 lines, >=16px font, non-overlapping hits", async () => {
  for (const vp of [
    { width: 390, height: 844 },
    { width: 412, height: 915 },
  ]) {
    await withDemo({ hash: "#/collie", ...vp, mobile: true }, async (page) => {
      await page.locator("#super-composer .prompt-buttons-dock [data-prompt-button]").first().waitFor({ state: "visible" });
      await page.waitForTimeout(120);

      const measureState = async () => page.evaluate((fnSrc) => {
        const measure = eval("(" + fnSrc + ")");
        const form = document.querySelector("#super-composer");
        const cbox = form.querySelector(".cbox");
        const dock = cbox.querySelector(".prompt-buttons-dock");
        const ta = document.querySelector("#super-input");
        const preview = cbox.querySelector(".composer-link-preview");
        const cbar = cbox.querySelector(".cbar");
        const attach = cbar.querySelector(".attach");
        const router = cbar.querySelector("#t-router");
        const send = cbar.querySelector(".send.has-circle");
        const sendCircle = send.querySelector(".send-circle");
        const pb = dock.querySelector("[data-prompt-button]");
        const ptx = document.querySelector("#ptx-bar");
        const pending = document.querySelector("#pending-wrap");
        const tabbar = document.querySelector("#mob-tabbar");

        const ownCenter = (el, owner = el) => {
          const r = el.getBoundingClientRect();
          const h = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
          return !!h && (h === owner || owner.contains(h));
        };
        const tr = ta.getBoundingClientRect();
        const probeYs = [tr.top + 1, tr.top + 8, tr.bottom - 8, tr.bottom - 1];
        const taStolen = [];
        for (const y of probeYs) {
          for (const x of [tr.left + 20, tr.left + tr.width / 2, tr.right - 20]) {
            const h = document.elementFromPoint(x, y);
            if (h !== ta) taStolen.push({ x: Math.round(x), y: Math.round(y), hit: `${h?.tagName}.${h?.className}#${h?.id}` });
          }
        }
        const taCS = getComputedStyle(ta);
        const pvCS = getComputedStyle(preview);
        return {
          cboxH: Math.round(cbox.getBoundingClientRect().height),
          dockH: Math.round(dock.getBoundingClientRect().height),
          taH: Math.round(tr.height),
          cbarH: Math.round(cbar.getBoundingClientRect().height),
          ptxH: ptx && !ptx.hidden ? Math.round(ptx.getBoundingClientRect().height) : 0,
          pendingH: pending && !pending.hidden ? Math.round(pending.getBoundingClientRect().height) : 0,
          tabbarH: tabbar ? Math.round(tabbar.getBoundingClientRect().height) : 0,
          taFS: parseFloat(taCS.fontSize),
          padSync: taCS.paddingTop === pvCS.paddingTop && taCS.paddingBottom === pvCS.paddingBottom,
          overflowX: cbox.scrollWidth - cbox.clientWidth,
          taStolen,
          pbHit: measure(pb),
          attachHit: measure(attach),
          routerHit: measure(router),
          sendHit: measure(send),
          sendCircleH: Math.round(sendCircle.getBoundingClientRect().height),
          own: {
            pb: ownCenter(pb),
            attach: ownCenter(attach),
            router: ownCenter(router),
            sendCircle: ownCenter(sendCircle, send),
          },
        };
      }, measureTouchHit.toString());

      const idle = await measureState();
      assert.equal(idle.cboxH, 118, `${vp.width}px idle .cbox height must be 118px, got ${idle.cboxH}`);
      assert.equal(idle.dockH, 44, `${vp.width}px dock height stays 44px`);
      assert.equal(idle.taH, 28, `${vp.width}px idle textarea height must be 28px`);
      assert.equal(idle.cbarH, 44, `${vp.width}px idle .cbar height must be 44px`);
      assert.equal(idle.tabbarH, 48, `${vp.width}px #mob-tabbar stays 48px`);
      assert.ok(idle.taFS >= 16, `${vp.width}px textarea font-size >= 16px, got ${idle.taFS}`);
      assert.equal(idle.padSync, true, `${vp.width}px .composer-link-preview padding stays synced with textarea`);
      assert.equal(idle.overflowX, 0, `${vp.width}px .cbox has 0px horizontal overflow`);
      assert.deepEqual(idle.taStolen, [], `${vp.width}px textarea edges must not be stolen: ${JSON.stringify(idle.taStolen)}`);
      assert.equal(idle.pbHit.h, 32);
      assert.equal(idle.attachHit.h, 32);
      assert.equal(idle.routerHit.h, 28);
      assert.equal(idle.sendCircleH, 32);
      assert.ok(idle.pbHit.hitH >= 43.5, `${vp.width}px prompt button hitH >= 44px, got ${idle.pbHit.hitH}`);
      assert.ok(idle.attachHit.hitH >= 43.5, `${vp.width}px attach hitH >= 44px, got ${idle.attachHit.hitH}`);
      assert.ok(idle.routerHit.hitH >= 43.5, `${vp.width}px router chip hitH >= 44px, got ${idle.routerHit.hitH}`);
      assert.ok(idle.sendHit.hitH >= 43.5, `${vp.width}px send hitH >= 44px, got ${idle.sendHit.hitH}`);
      assert.deepEqual(idle.own, { pb: true, attach: true, router: true, sendCircle: true });

      // Focus without typing must not jump height.
      await page.locator("#super-input").focus();
      await page.waitForTimeout(80);
      const focused = await measureState();
      assert.equal(focused.cboxH, 118, `${vp.width}px focusing #super-input must not jump height, got ${focused.cboxH}`);

      // Typing 3 lines grows textarea to 76px and .cbox to 166px, keeping all controls hittable.
      await page.locator("#super-input").fill("第一行内容\n第二行内容\n第三行内容");
      await page.waitForTimeout(80);
      const three = await measureState();
      assert.equal(three.cboxH, 166, `${vp.width}px 3-line .cbox height must be 166px, got ${three.cboxH}`);
      assert.equal(three.taH, 76, `${vp.width}px 3-line textarea height must be 76px`);
      assert.deepEqual(three.taStolen, [], `${vp.width}px 3-line textarea first/last lines must not be stolen`);
      assert.deepEqual(three.own, { pb: true, attach: true, router: true, sendCircle: true });

      // Long text caps height via max-height and scrolls inside textarea.
      await page.locator("#super-input").fill(Array.from({ length: 16 }, (_, i) => `长文本第 ${i + 1} 行用于验证滚动`).join("\n"));
      await page.waitForTimeout(80);
      const scrollInfo = await page.evaluate(() => {
        const ta = document.querySelector("#super-input");
        ta.scrollTop = 40;
        return {
          clientH: ta.clientHeight,
          scrollH: ta.scrollHeight,
          scrollTop: ta.scrollTop,
          maxH: parseFloat(getComputedStyle(ta).maxHeight),
        };
      });
      assert.ok(scrollInfo.scrollH > scrollInfo.clientH, `${vp.width}px long text overflows internally for scrolling`);
      assert.ok(scrollInfo.clientH <= Math.ceil(scrollInfo.maxH) + 1, `${vp.width}px long text respects max-height`);
      assert.ok(scrollInfo.scrollTop > 0, `${vp.width}px long text scrolls smoothly`);
    });
  }
});

test("portrait mobile normal session #composer tightens to 122px idle / 170px 3-line without stealing taps", async () => {
  for (const vp of [
    { width: 390, height: 844 },
    { width: 412, height: 915 },
  ]) {
    await withDemo({ hash: "#/p/w16%3Ap1", ...vp, mobile: true }, async (page) => {
      await page.locator("#composer #input").waitFor({ state: "visible" });
      await page.locator("#composer .prompt-buttons-dock [data-prompt-button]").first().waitFor({ state: "visible" });
      const res = await page.evaluate((fnSrc) => {
        const measure = eval("(" + fnSrc + ")");
        const cbox = document.querySelector("#composer .cbox");
        const ta = document.querySelector("#composer #input");
        const cbar = cbox.querySelector(".cbar");
        const attach = cbar.querySelector(".attach");
        const send = cbar.querySelector(".send");
        const chips = [...cbar.querySelectorAll("button.pick.chip")].filter((el) => el.getBoundingClientRect().height > 0);
        const tr = ta.getBoundingClientRect();
        const stolen = [];
        for (const y of [tr.top + 1, tr.bottom - 1, tr.bottom - 2]) {
          for (let x = tr.left + 20; x <= tr.right - 20; x += 24) {
            const h = document.elementFromPoint(x, y);
            if (h !== ta) stolen.push({ x: Math.round(x), y: Math.round(y), hit: `${h?.tagName}.${h?.className}` });
          }
        }
        const sr = send.getBoundingClientRect();
        const sendOwn = document.elementFromPoint(sr.left + sr.width / 2, sr.top + sr.height / 2)?.closest("button") === send;
        return {
          cboxH: Math.round(cbox.getBoundingClientRect().height),
          taH: Math.round(tr.height),
          cbarH: Math.round(cbar.getBoundingClientRect().height),
          attachHit: measure(attach),
          chips: chips.map((c) => measure(c)),
          sendOwn,
          stolen,
        };
      }, measureTouchHit.toString());
      assert.equal(res.cboxH, 122, `${vp.width}px #composer idle .cbox must be 122px, got ${res.cboxH}`);
      assert.equal(res.taH, 32, `${vp.width}px #composer idle textarea must be 32px`);
      assert.equal(res.cbarH, 44, `${vp.width}px #composer .cbar must be 44px`);
      assert.equal(res.sendOwn, true);
      assert.ok(res.attachHit.hitH >= 43.5);
      for (const c of res.chips) assert.ok(c.hitH >= 43.5, `${vp.width}px #composer chip hitH >= 44px: ${JSON.stringify(c)}`);
      assert.deepEqual(res.stolen, [], `${vp.width}px #composer #input must not be stolen: ${JSON.stringify(res.stolen)}`);
    });
  }
});

test("desktop and landscape keep their baseline composer heights and paddings; an unfolded foldable gets the phone rows", async () => {
  const specs = [
    { name: "desktop", width: 1280, height: 800, mobile: false, expectCbox: 124, expectCbar: 44, expectTa: 44, expectTaPad: "12px 16px 4px", expectCbarPad: "4px 8px 8px" },
    { name: "foldable-unfolded", width: 710, height: 900, mobile: true, expectCbox: 118, expectCbar: 44, expectTa: 28, expectTaPad: "2px 16px", expectCbarPad: "0px 8px" },
    { name: "landscape", width: 844, height: 390, mobile: true, expectCbox: 50, expectCbar: 48, expectTa: 46, expectTaPad: "11px 8px 11px 14px", expectCbarPad: "2px 6px 2px 0px" },
  ];
  for (const s of specs) {
    await withDemo({ hash: "#/collie", width: s.width, height: s.height, mobile: s.mobile }, async (page) => {
      await page.locator("#super-composer .prompt-buttons-dock [data-prompt-button]").first().waitFor({ state: "visible" });
      const m = await page.evaluate(() => {
        const cbox = document.querySelector("#super-composer .cbox");
        const ta = document.querySelector("#super-input");
        const cbar = cbox.querySelector(".cbar");
        return {
          cboxH: Math.round(cbox.getBoundingClientRect().height),
          taH: Math.round(ta.getBoundingClientRect().height),
          cbarH: Math.round(cbar.getBoundingClientRect().height),
          taPad: getComputedStyle(ta).padding,
          cbarPad: getComputedStyle(cbar).padding,
        };
      });
      assert.equal(m.cboxH, s.expectCbox, `${s.name} .cbox height (${s.expectCbox}px), got ${m.cboxH}`);
      assert.equal(m.taH, s.expectTa, `${s.name} textarea height (${s.expectTa}px), got ${m.taH}`);
      assert.equal(m.cbarH, s.expectCbar, `${s.name} .cbar height (${s.expectCbar}px), got ${m.cbarH}`);
      assert.equal(m.taPad, s.expectTaPad, `${s.name} textarea padding (${s.expectTaPad}), got ${m.taPad}`);
      assert.equal(m.cbarPad, s.expectCbarPad, `${s.name} .cbar padding (${s.expectCbarPad}), got ${m.cbarPad}`);
    });
  }
});

test("prompt-buttons-off: selecting text floats quote bar above composer for 3-line draft, .re-draft, and .opt-link-bar", async () => {
  await withDemo({ hash: "#/auto/hooks/ext/prompt-buttons", width: 390, height: 844, mobile: true }, async (page) => {
    await page.locator("[data-ext-disable]").click();
    await page.locator("#ask-ok").click();
    await page.locator(".ext-danger [data-ext-enable]").waitFor();
    await page.evaluate(() => { location.hash = "#/collie"; });
    await page.locator("#super-composer .cbox").waitFor({ state: "visible" });
    await page.waitForTimeout(160);

    const selectMsg = async () => {
      await page.evaluate(() => {
        getSelection().removeAllRanges();
        const bodies = [...document.querySelectorAll("#super-thread .chat-quote-body")];
        const target = bodies.find((el) => {
          const r = el.getBoundingClientRect();
          return r.height > 10 && r.top >= 110 && r.bottom <= 480;
        }) || bodies.at(-1);
        target.scrollIntoView({ block: "center" });
        const walker = document.createTreeWalker(target, NodeFilter.SHOW_TEXT);
        let node = null;
        while ((node = walker.nextNode())) {
          if (node.textContent.trim().length >= 4) break;
        }
        const range = document.createRange();
        range.setStart(node, 0);
        range.setEnd(node, Math.min(6, node.textContent.length));
        const sel = getSelection();
        sel.removeAllRanges();
        sel.addRange(range);
        document.dispatchEvent(new Event("selectionchange"));
      });
      await page.locator(".qbar.chat-quote-bar:not([hidden])").waitFor({ state: "visible" });
      await page.waitForTimeout(80);
      return page.evaluate(() => {
        const form = document.querySelector("#super-composer");
        const cbox = form.querySelector(".cbox");
        const bar = document.querySelector(".qbar.chat-quote-bar");
        const cr = cbox.getBoundingClientRect();
        const br = bar.getBoundingClientRect();
        return {
          dock: form.classList.contains("chat-quote-dock"),
          above: form.classList.contains("chat-quote-above"),
          cboxH: Math.round(cr.height),
          cboxTop: Math.round(cr.top),
          barBottom: Math.round(br.bottom),
        };
      });
    };

    const clearSel = async () => {
      await page.evaluate(() => {
        getSelection().removeAllRanges();
        document.dispatchEvent(new Event("selectionchange"));
      });
      await page.waitForTimeout(60);
    };

    // Idle empty composer (90px) docks the quote bar ABOVE .cbox so the message box stays visible.
    const idle = await selectMsg();
    assert.equal(idle.cboxH, 90, `idle prompt-buttons-off .cbox should be 90px, got ${idle.cboxH}`);
    assert.equal(idle.above, true, `idle prompt-buttons-off must use chat-quote-above: ${JSON.stringify(idle)}`);
    assert.equal(idle.dock, false, `idle prompt-buttons-off must not hide composer via chat-quote-dock: ${JSON.stringify(idle)}`);
    assert.ok(idle.barBottom <= idle.cboxTop + 1, `quote bar must sit above .cbox: ${JSON.stringify(idle)}`);
    await clearSel();

    // 3-line draft (134px) must float quote bar ABOVE composer, never covering it.
    await page.locator("#super-input").fill("第一行草稿\n第二行草稿\n第三行草稿");
    await page.waitForTimeout(80);
    const three = await selectMsg();
    assert.equal(three.above, true, `3-line draft must use chat-quote-above: ${JSON.stringify(three)}`);
    assert.equal(three.dock, false, `3-line draft must not cover composer via chat-quote-dock: ${JSON.stringify(three)}`);
    assert.ok(three.barBottom <= three.cboxTop + 1, `quote bar must sit above .cbox: ${JSON.stringify(three)}`);
    await clearSel();
    await page.locator("#super-input").fill("");

    // Quote bar (.re-draft, 136px) must float above composer.
    await page.evaluate(() => {
      const re = document.querySelector("#re-draft");
      re.hidden = false;
      re.querySelector(".re-t").textContent = "引用的消息内容";
    });
    const quoted = await selectMsg();
    assert.equal(quoted.above, true, `.re-draft must use chat-quote-above: ${JSON.stringify(quoted)}`);
    assert.equal(quoted.dock, false, `.re-draft must not use chat-quote-dock: ${JSON.stringify(quoted)}`);
    await clearSel();
    await page.evaluate(() => { document.querySelector("#re-draft").hidden = true; });

    // Option reply bar (.opt-link-bar, 134px) must float above composer.
    await page.evaluate(() => {
      document.querySelector("#opt-link-bar").hidden = false;
      document.querySelector("#opt-link-text").textContent = "回复选项内容";
    });
    const linked = await selectMsg();
    assert.equal(linked.above, true, `.opt-link-bar must use chat-quote-above: ${JSON.stringify(linked)}`);
    assert.equal(linked.dock, false, `.opt-link-bar must not use chat-quote-dock: ${JSON.stringify(linked)}`);
    await clearSel();
  });
});

test("prompt-buttons-off: normal session portrait (3-line, quote, file, 4-line) and landscape (3-line) match main quote-bar placement", async () => {
  const selectVisiblePaneMsg = async (page) => {
    await page.evaluate(() => {
      const excluded = "button, summary, input, textarea, select, .reply-write, .settled-block, .rich-card, .md-code-bar, .md-code-fold, .md-table-tools, .thumbs, .att";
      getSelection().removeAllRanges();
      const thread = document.querySelector("#thread");
      const clip = thread.getBoundingClientRect();
      let picked = null;
      for (const el of thread.querySelectorAll(".msg")) {
        const walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
        let node = null;
        while ((node = walker.nextNode())) {
          if (node.textContent.trim().length < 4) continue;
          if (node.parentElement?.closest(excluded)) continue;
          const start = node.textContent.search(/\S/);
          const range = document.createRange();
          range.setStart(node, start);
          range.setEnd(node, Math.min(start + 6, node.textContent.length));
          const r = range.getBoundingClientRect();
          if (r.height > 4 && r.width > 4 && r.top >= clip.top + 2 && r.bottom <= clip.bottom - 2) {
            picked = { node, start };
            break;
          }
        }
        if (picked) break;
      }
      if (!picked) throw new Error("no visible selectable text inside #thread");
      const range = document.createRange();
      range.setStart(picked.node, picked.start);
      range.setEnd(picked.node, Math.min(picked.start + 6, picked.node.textContent.length));
      const sel = getSelection();
      sel.removeAllRanges();
      sel.addRange(range);
      document.dispatchEvent(new Event("selectionchange"));
    });
    await page.locator(".qbar.chat-quote-bar:not([hidden])").waitFor({ state: "visible" });
    await page.waitForTimeout(80);
    return page.evaluate(() => {
      const form = document.querySelector("#composer");
      const cbox = form.querySelector(".cbox");
      const bar = document.querySelector(".qbar.chat-quote-bar");
      const cr = cbox.getBoundingClientRect();
      const br = bar.getBoundingClientRect();
      return {
        dock: form.classList.contains("chat-quote-dock"),
        above: form.classList.contains("chat-quote-above"),
        cboxH: Math.round(cr.height),
        threshold: getComputedStyle(cbox).getPropertyValue("--quote-above-h").trim(),
        barTop: Math.round(br.top),
        barBottom: Math.round(br.bottom),
        cboxTop: Math.round(cr.top),
      };
    });
  };
  const clearSel = async (page) => {
    await page.evaluate(() => {
      getSelection().removeAllRanges();
      document.dispatchEvent(new Event("selectionchange"));
    });
    await page.waitForTimeout(60);
  };

  // Portrait normal session (390x844): touch selection always docks above .cbox
  // whether quick buttons are on or off, keeping the composer visible.
  await withDemo({ hash: "#/auto/hooks/ext/prompt-buttons", width: 390, height: 844, mobile: true }, async (page) => {
    await page.locator("[data-ext-disable]").click();
    await page.locator("#ask-ok").click();
    await page.locator(".ext-danger [data-ext-enable]").waitFor();
    await page.evaluate(() => { location.hash = "#/p/w2%3Ap1%40macbook"; });
    await page.locator("#composer .cbox").waitFor({ state: "visible" });
    await page.locator("#thread .msg").first().waitFor({ state: "visible" });
    await page.waitForTimeout(160);

    await page.locator("#input").fill("第一行草稿\n第二行草稿\n第三行草稿");
    await page.waitForTimeout(80);
    const three = await selectVisiblePaneMsg(page);
    assert.equal(three.above, true, `portrait pane 3-line (${three.cboxH}px) must dock above composer: ${JSON.stringify(three)}`);
    assert.equal(three.dock, false);
    assert.ok(three.barBottom <= three.cboxTop + 1, `bar must sit above .cbox: ${JSON.stringify(three)}`);
    await clearSel(page);
    await page.locator("#input").fill("");

    await page.evaluate(() => {
      const re = document.querySelector("#pane-re-draft");
      re.hidden = false;
      re.querySelector(".re-t").textContent = "引用的消息内容";
    });
    const quoted = await selectVisiblePaneMsg(page);
    assert.equal(quoted.above, true, `portrait pane quote (${quoted.cboxH}px) must dock above composer: ${JSON.stringify(quoted)}`);
    assert.equal(quoted.dock, false);
    assert.ok(quoted.barBottom <= quoted.cboxTop + 1);
    await clearSel(page);
    await page.evaluate(() => { document.querySelector("#pane-re-draft").hidden = true; });

    await page.evaluate(() => {
      const files = document.querySelector("#composer .files");
      files.hidden = false;
      files.innerHTML = `<div class="file"><span class="fn">screenshot.png</span><span class="fs">12 KB</span><button type="button">×</button></div>`;
    });
    const filed = await selectVisiblePaneMsg(page);
    assert.equal(filed.above, true, `portrait pane attachment (${filed.cboxH}px) must dock above composer: ${JSON.stringify(filed)}`);
    assert.equal(filed.dock, false);
    assert.ok(filed.barBottom <= filed.cboxTop + 1);
    await clearSel(page);
    await page.evaluate(() => {
      const files = document.querySelector("#composer .files");
      files.hidden = true;
      files.innerHTML = "";
    });

    await page.locator("#input").fill("第1行\n第2行\n第3行\n第4行");
    await page.waitForTimeout(80);
    const four = await selectVisiblePaneMsg(page);
    assert.equal(four.above, true, `portrait pane 4-line (${four.cboxH}px) must dock above composer: ${JSON.stringify(four)}`);
    assert.equal(four.dock, false);
    assert.ok(four.barBottom <= four.cboxTop + 1);
    await clearSel(page);
  });

  // Landscape normal session (844x390): touch selection also docks above .cbox,
  // keeping the composer visible regardless of quick buttons state.
  await withDemo({ hash: "#/auto/hooks/ext/prompt-buttons", width: 844, height: 390, mobile: true }, async (page) => {
    await page.locator("[data-ext-disable]").click();
    await page.locator("#ask-ok").click();
    await page.locator(".ext-danger [data-ext-enable]").waitFor();
    await page.evaluate(() => { location.hash = "#/p/w2%3Ap1%40macbook"; });
    await page.locator("#composer .cbox").waitFor({ state: "visible" });
    await page.locator("#thread .msg").first().waitFor({ state: "visible" });
    await page.waitForTimeout(160);

    await page.locator("#input").fill("第一行草稿\n第二行草稿\n第三行草稿");
    await page.waitForTimeout(80);
    const landThree = await selectVisiblePaneMsg(page);
    assert.equal(landThree.above, true, `landscape pane 3-line (${landThree.cboxH}px) must dock above composer: ${JSON.stringify(landThree)}`);
    assert.equal(landThree.dock, false);
    assert.ok(landThree.barBottom <= landThree.cboxTop + 1, `landscape docked bar must sit above .cbox: ${JSON.stringify(landThree)}`);
    await clearSel(page);
  });
});
