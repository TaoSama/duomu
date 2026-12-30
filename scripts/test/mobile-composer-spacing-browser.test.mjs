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

test("portrait mobile #super-composer: 122px idle, no jump on focus, 170px on 3 lines, >=16px font, non-overlapping hits", async () => {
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
      assert.equal(idle.cboxH, 122, `${vp.width}px idle .cbox height must be 122px, got ${idle.cboxH}`);
      assert.equal(idle.dockH, 44, `${vp.width}px dock height stays 44px`);
      assert.equal(idle.taH, 32, `${vp.width}px idle textarea height must be 32px`);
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
      assert.equal(focused.cboxH, 122, `${vp.width}px focusing #super-input must not jump height, got ${focused.cboxH}`);

      // Typing 3 lines grows textarea to 80px and .cbox to 170px, keeping all controls hittable.
      await page.locator("#super-input").fill("第一行内容\n第二行内容\n第三行内容");
      await page.waitForTimeout(80);
      const three = await measureState();
      assert.equal(three.cboxH, 170, `${vp.width}px 3-line .cbox height must be 170px, got ${three.cboxH}`);
      assert.equal(three.taH, 80, `${vp.width}px 3-line textarea height must be 80px`);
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

test("desktop, foldable unfolded, and landscape stay pixel-identical to origin/main", async () => {
  const specs = [
    { name: "desktop", width: 1280, height: 800, mobile: false, expectCbox: 124, expectCbar: 44, expectTa: 44 },
    { name: "foldable-unfolded", width: 710, height: 900, mobile: true, expectCbox: 148, expectCbar: 58, expectTa: 44 },
    { name: "landscape", width: 844, height: 390, mobile: true, expectCbox: 50, expectCbar: 48, expectTa: 46 },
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
        };
      });
      assert.equal(m.cboxH, s.expectCbox, `${s.name} .cbox height unchanged (${s.expectCbox}px), got ${m.cboxH}`);
      assert.equal(m.taH, s.expectTa, `${s.name} textarea height unchanged (${s.expectTa}px), got ${m.taH}`);
      assert.equal(m.cbarH, s.expectCbar, `${s.name} .cbar height unchanged (${s.expectCbar}px), got ${m.cbarH}`);
    });
  }
});
