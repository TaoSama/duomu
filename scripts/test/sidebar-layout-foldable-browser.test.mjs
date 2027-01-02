// Browser regression for the sidebar on a foldable, from 222 to 330px wide: session
// names keep their room, and the Feishu header clips no sooner than with a plain count.
// Opt-in: set COLLIE_TEST_PLAYWRIGHT or COLLIE_TEST_CHROMIUM.
import assert from "node:assert/strict";
import { test } from "node:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { demoDir, installDemoRoute } from "./activity-log-browser-harness.mjs";
import { hasBrowser, launchBrowser, openDemo } from "./sidebar-layout-harness.mjs";

test("foldable expanded sessions keep >=base text width with monotonic height across 222-330 and Feishu title/reconnecting never ellipsize more than base", { skip: !hasBrowser }, async () => {
  const browser = await launchBrowser();
  try {
    const UA_ANDROID = "Mozilla/5.0 (Linux; Android 15; SM-S921B) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Mobile Safari/537.36";
    const WIDTHS = [222, 265, 266, 268, 320, 330];
    const originalDemo = readFileSync(path.join(demoDir, "demo.js"), "utf8");
    const enTitleDemo = originalDemo.replace("梳理发布会嘉宾名单并群发邀请", "Prepare launch guest list and invites");

    for (const cfg of [
      { lang: "zh", query: "lark-r2", demoBody: originalDemo, expectTitle: "梳理发布会嘉宾名单并群发邀请", offline: false },
      { lang: "en", query: "lark-r2", demoBody: enTitleDemo, expectTitle: "Prepare launch guest list and invites", offline: false },
      { lang: "en", query: "lark-r2&lark-offline", demoBody: enTitleDemo, expectTitle: "Prepare launch guest list and invites", offline: true },
      { lang: "zh", query: "lark-r2&lark-offline", demoBody: originalDemo, expectTitle: "梳理发布会嘉宾名单并群发邀请", offline: true },
    ]) {
      const ctx = await browser.newContext({
        viewport: { width: 710, height: 840 },
        isMobile: true,
        hasTouch: true,
        userAgent: UA_ANDROID,
        serviceWorkers: "block",
        locale: cfg.lang === "en" ? "en-US" : "zh-CN",
        reducedMotion: "reduce",
      });
      await installDemoRoute(ctx);
      await ctx.addInitScript((lg) => {
        localStorage.setItem("duomu.lang", JSON.stringify(lg));
        localStorage.setItem("duomu.theme", JSON.stringify("light"));
      }, cfg.lang);
      const page = await ctx.newPage();
      const errors = [];
      page.on("pageerror", (e) => errors.push(e.message));
      await page.route("**/demo.js", (route) => route.fulfill({ contentType: "text/javascript", body: cfg.demoBody }));
      await page.goto(`http://collie-test.local/?${cfg.query}#/duomu`, { waitUntil: "networkidle" });
      await page.locator("#app:not([hidden])").waitFor({ state: "visible" });
      if (await page.locator("#app.sidebar-collapsed").count()) {
        await page.locator("#v-duomu .sidebar-toggle").tap();
        await page.locator("#session-sidebar").waitFor({ state: "visible" });
      }
      await page.waitForSelector("#side-groups .group.lark-task-fold");
      await page.evaluate(() => {
        document.querySelector(".demo-badge")?.remove();
        for (const sel of ['[data-fold="status:pinned"]', '[data-fold="lark:tasks"]']) {
          const g = document.querySelector(sel);
          if (g) g.open = true;
        }
      });

      let prevBodyW = -1;
      const prevHeights = new Map();
      for (const sw of WIDTHS) {
        await page.evaluate((w) => document.querySelector(".app").style.setProperty("--compact-side-w", `${w}px`), sw);
        await page.waitForTimeout(30);
        const m = await page.evaluate((targetTitle) => {
          const navIco = document.querySelector("#nav-duomu > .nav-ico").getBoundingClientRect();
          const pinIco = document.querySelector('[data-fold="status:pinned"] > summary h2 > .gico').getBoundingClientRect();
          const items = [...document.querySelectorAll('[data-fold="status:pinned"] > .list .item, [data-fold="lark:tasks"] > .list .item')].map((it) => {
            const gl = it.querySelector(".glyph").getBoundingClientRect();
            const body = it.querySelector(".body").getBoundingClientRect();
            const nm = it.querySelector(".name, .nm");
            const nr = nm.getBoundingClientRect();
            return {
              text: nm.textContent.trim(),
              glMid: gl.left + gl.width / 2,
              bodyW: body.width,
              nmH: nr.height,
            };
          });
          const larkH2 = document.querySelector('[data-fold="lark:tasks"] > summary h2');
          const gname = larkH2.querySelector(".gname");
          const conn = larkH2.querySelector(".lark-conn-label");
          const marks = larkH2.querySelector(".proj-agents .pa-marks");
          return {
            navMid: navIco.left + navIco.width / 2,
            pinMid: pinIco.left + pinIco.width / 2,
            items,
            target: items.find((x) => x.text === targetTitle) || null,
            lark: {
              gnameClip: gname.scrollWidth > gname.clientWidth + 0.5,
              connClip: conn ? conn.scrollWidth > conn.clientWidth + 0.5 : false,
              marksVis: Boolean(marks && marks.checkVisibility()),
            },
          };
        }, cfg.expectTitle);

        const tag = `${cfg.lang} ?${cfg.query} sw=${sw}`;
        assert.ok(m.target, `${tag}: target session row renders`);
        // 1. Expanded session text width never narrower than origin/main's sw - 65px and strictly non-decreasing.
        assert.ok(m.target.bodyW >= sw - 65 - 0.5, `${tag}: bodyW (${m.target.bodyW.toFixed(1)}) >= base (${sw - 65})`);
        assert.ok(m.target.bodyW >= prevBodyW - 0.1, `${tag}: bodyW (${m.target.bodyW.toFixed(1)}) must not shrink vs prev (${prevBodyW.toFixed(1)})`);
        prevBodyW = m.target.bodyW;

        // 2. Icon column alignment holds at every width (nav === group head, child glyph === head + 10px).
        assert.ok(Math.abs(m.navMid - m.pinMid) <= 0.5, `${tag}: navMid (${m.navMid.toFixed(2)}) === pinMid (${m.pinMid.toFixed(2)})`);
        assert.ok(Math.abs(m.target.glMid - (m.pinMid + 10)) <= 0.5, `${tag}: item glMid (${m.target.glMid.toFixed(2)}) === pinMid + 10`);

        // 3. Monotonic line count: widening sidebar never causes any row height to jump up (e.g. 265->266 bounce).
        for (const it of m.items) {
          if (prevHeights.has(it.text)) {
            assert.ok(it.nmH <= prevHeights.get(it.text) + 0.5, `${tag} [${it.text}]: height jumped up (${prevHeights.get(it.text).toFixed(1)} -> ${it.nmH.toFixed(1)})`);
          }
          prevHeights.set(it.text, it.nmH);
        }
        // On ZH default 268 (and 265/266/320/330), the 14-char pinned title stays 1 line (<=26px) as on base.
        if (cfg.lang === "zh" && sw >= 265) {
          assert.ok(m.target.nmH <= 26, `${tag}: "${cfg.expectTitle}" stays 1 line (got ${m.target.nmH.toFixed(1)}px)`);
        }

        // 4. Feishu task fold never ellipsizes more than base.
        if (!cfg.offline) {
          assert.equal(m.lark.gnameClip, false, `${tag}: Feishu folder title never clips`);
          assert.equal(m.lark.marksVis, sw >= 266, `${tag}: Feishu agent marks show at >=266px and shrink to count-only at <=265px`);
        } else {
          assert.equal(m.lark.marksVis, false, `${tag}: reconnecting shrinks Feishu capsule to count-only first`);
          if (cfg.lang === "zh" && sw >= 265) {
            assert.equal(m.lark.gnameClip, false, `${tag}: ZH reconnecting title stays complete`);
            assert.equal(m.lark.connClip, false, `${tag}: ZH reconnecting label stays complete`);
          }
          if (cfg.lang === "en" && sw >= 320) {
            assert.equal(m.lark.gnameClip, false, `${tag}: EN reconnecting title stays complete at ${sw}px`);
            assert.equal(m.lark.connClip, false, `${tag}: EN reconnecting label stays complete at ${sw}px`);
          }
        }
      }

      assert.deepEqual(errors, []);
      await ctx.close();
    }
  } finally {
    await browser.close();
  }
});

test("Feishu header never ellipsizes more than with a plain count across 222-330 foldable and 1440 desktop for 4/38/123 tasks online and reconnecting", { skip: !hasBrowser }, async () => {
  const browser = await launchBrowser();
  try {
    const UA_ANDROID = "Mozilla/5.0 (Linux; Android 15; SM-S921B) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Mobile Safari/537.36";
    const baseDemo = readFileSync(path.join(demoDir, "demo.js"), "utf8");
    const makeCountDemo = (count) => {
      if (count === 4) return baseDemo;
      const marker = "if (larkR2) {";
      const idx = baseDemo.indexOf(marker);
      assert.ok(idx >= 0, "demo.js contains larkR2 hook");
      const extra = Array.from({ length: count - 4 }, (_, i) => {
        const k = i % 3 === 0 ? "claude" : (i % 3 === 1 ? "codex" : "agy");
        return `workers.push({ name: "larkx-extra-${i}", kind: "${k}", cwd: "/home/alex/code/shop-api", thread: "ext:larkx:oc_ex_${i}", pane_id: "", workspace_id: "", machine: "", created_by: "collie", created_at: ago(5), status: "done", ended: true, ended_at: ago(0.5), conv: "larkx:oc_ex_${i}", conv_name: "测试群", title: "飞书任务 ${i + 5}", session: "0193a1c2-ex-${i}" });`;
      }).join("\n");
      return `${baseDemo.slice(0, idx + marker.length)}\n${extra}\n${baseDemo.slice(idx + marker.length)}`;
    };
    // Room the title and "Reconnecting" shared before the count became a capsule, measured in the
    // browser: sidebar width minus 95px of icon, gaps and gutter, minus the plain digits.
    const PLAIN_COUNT_OVERHEAD = 95;
    const BASE_DIGIT_W = { 4: 8.6, 38: 17.2, 123: 25.8 };
    const demos = new Map([4, 38, 123].map((c) => [c, makeCountDemo(c)]));
    const configs = [];
    for (const lang of ["zh", "en"]) {
      for (const offline of [false, true]) {
        for (const count of [4, 38, 123]) configs.push({ lang, offline, count });
      }
    }

    // Set before the page starts, so the first setup is in its own language too.
    const startInLang = (context) => context.addInitScript(() => {
      localStorage.setItem("duomu.lang", JSON.stringify(new URLSearchParams(location.search).get("lang")));
      localStorage.setItem("duomu.theme", JSON.stringify("dark"));
    });
    const TITLE = { zh: "飞书消息任务", en: "Feishu tasks" };

    const runFoldable = async () => {
      let curCount = 4;
      const ctx = await browser.newContext({
        viewport: { width: 710, height: 900 },
        isMobile: true,
        hasTouch: true,
        userAgent: UA_ANDROID,
        serviceWorkers: "block",
        reducedMotion: "reduce",
      });
      await installDemoRoute(ctx);
      await startInLang(ctx);
      await ctx.route("**/demo.js", (route) => route.fulfill({ contentType: "text/javascript", body: demos.get(curCount) }));
      const page = await ctx.newPage();
      const errors = [];
      page.on("pageerror", (e) => errors.push(e.message));
      for (const { lang, offline, count } of configs) {
        curCount = count;
        // Each URL is distinct; a hash URL opened twice would not reload.
        const q = `lark-r2${offline ? "&lark-offline" : ""}&count=${count}&lang=${lang}`;
        await page.goto(`http://collie-test.local/?${q}#/duomu`, { waitUntil: "domcontentloaded" });
        await page.locator("#app:not([hidden])").waitFor({ state: "visible" });
        if (await page.locator("#app.sidebar-collapsed").count()) {
          await page.locator("#v-duomu .sidebar-toggle").tap();
          await page.locator("#session-sidebar").waitFor({ state: "visible" });
        }
        await page.waitForSelector("#side-groups .group.lark-task-fold");

        // Each of the 109 widths lays the page out again. The header does not depend on the chat
        // or the rows below it, and drawing them took four fifths of the time.
        await page.addStyleTag({ content: "#v-duomu, #side-groups .list { display: none !important; }" });
        const sweep = await page.evaluate(() => {
          document.querySelector(".demo-badge")?.remove();
          const app = document.querySelector(".app");
          const side = document.querySelector("#session-sidebar");
          const fold = document.querySelector('[data-fold="lark:tasks"]');
          const pin = document.querySelector('[data-fold="status:pinned"]');
          fold.open = true;
          const textW = (el) => {
            const range = document.createRange();
            range.selectNodeContents(el);
            return range.getBoundingClientRect().width;
          };
          const rows = [];
          for (let sw = 222; sw <= 330; sw++) {
            app.style.setProperty("--compact-side-w", `${sw}px`);
            const h2 = fold.querySelector(":scope > summary h2");
            const gn = h2.querySelector(".gname");
            const cn = h2.querySelector(".lark-conn-label");
            const pill = h2.querySelector(".proj-agents");
            const pan = h2.querySelector(".pa-n");
            const mk = h2.querySelector(".pa-marks");
            const sideR = side.getBoundingClientRect().right;
            const pillR = pill.getBoundingClientRect().right;
            let alignOk = true;
            if (sw === 222 || sw === 265 || sw === 266 || sw === 268 || sw === 300 || sw === 320 || sw === 330) {
              const logo = h2.querySelector(".src-logo").getBoundingClientRect();
              const pinIco = pin.querySelector(":scope > summary h2 > .gico").getBoundingClientRect();
              const pinGn = pin.querySelector(":scope > summary h2 > .gname").getBoundingClientRect();
              const gnR = gn.getBoundingClientRect();
              alignOk = Math.abs((logo.left + logo.width / 2) - (pinIco.left + pinIco.width / 2)) <= 0.5 &&
                        Math.abs(gnR.left - pinGn.left) <= 0.5;
            }
            rows.push({
              sw,
              cnt: pan.textContent.trim(),
              title: gn.textContent.trim(),
              gnW: gn.getBoundingClientRect().width,
              gnNeed: textW(gn),
              cnW: cn ? cn.getBoundingClientRect().width : 0,
              cnNeed: cn ? textW(cn) : 0,
              marksVis: Boolean(mk && mk.checkVisibility()),
              gapR: sideR - pillR,
              alignOk,
            });
          }
          return rows;
        });

        const baseDigit = BASE_DIGIT_W[count];
        for (const r of sweep) {
          const tag = `fold710 ${lang} ${offline ? "offline" : "online"} n=${count} sw=${r.sw}`;
          assert.equal(r.title, TITLE[lang], `${tag}: the title is in this setup's language`);
          assert.equal(r.cnt, String(count), `${tag}: rendered count matches injected tasks`);
          assert.equal(r.alignOk, true, `${tag}: icon centerline and title left stay aligned with pinned header`);
          assert.ok(r.gapR >= 10, `${tag}: count capsule and chevron keep right gutter (gapR=${r.gapR.toFixed(1)})`);
          if (!offline) {
            assert.ok(r.gnW >= r.gnNeed - 0.1, `${tag}: online title stays complete (${r.gnW}/${r.gnNeed})`);
            assert.equal(r.marksVis, r.sw >= 266, `${tag}: online marks show at >=266 and shrink at <=265`);
          } else {
            assert.equal(r.marksVis, false, `${tag}: reconnecting shrinks capsule to count-only`);
            const needTotal = r.gnNeed + r.cnNeed;
            const baseAvail = r.sw - PLAIN_COUNT_OVERHEAD - baseDigit;
            const headAvail = r.gnW + r.cnW;
            if (baseAvail >= needTotal - 0.1) {
              assert.ok(r.gnW >= r.gnNeed - 0.1, `${tag}: title must not clip where main fits (${r.gnW}/${r.gnNeed})`);
              assert.ok(r.cnW >= r.cnNeed - 0.1, `${tag}: reconnect label must not clip where main fits (${r.cnW}/${r.cnNeed})`);
            } else {
              assert.ok(headAvail >= baseAvail - 0.1, `${tag}: text width (${headAvail}) >= main (${baseAvail})`);
            }
          }
        }
      }
      assert.deepEqual(errors, []);
      await ctx.close();
    };

    const runDesktop = async () => {
      let curCount = 4;
      const dctx = await browser.newContext({
        viewport: { width: 1440, height: 900 },
        serviceWorkers: "block",
        reducedMotion: "reduce",
      });
      await installDemoRoute(dctx);
      await startInLang(dctx);
      await dctx.route("**/demo.js", (route) => route.fulfill({ contentType: "text/javascript", body: demos.get(curCount) }));
      const dpage = await dctx.newPage();
      const derrors = [];
      dpage.on("pageerror", (e) => derrors.push(e.message));
      for (const { lang, offline, count } of configs) {
        curCount = count;
        // Each URL is distinct; a hash URL opened twice would not reload.
        const q = `lark-r2${offline ? "&lark-offline" : ""}&count=${count}&lang=${lang}`;
        await dpage.goto(`http://collie-test.local/?${q}#/duomu`, { waitUntil: "domcontentloaded" });
        await dpage.locator("#app:not([hidden])").waitFor({ state: "visible" });
        await dpage.waitForSelector("#side-groups .group.lark-task-fold");
        const dm = await dpage.evaluate(() => {
          const side = document.querySelector("#session-sidebar").getBoundingClientRect();
          const fold = document.querySelector('[data-fold="lark:tasks"]');
          const pin = document.querySelector('[data-fold="status:pinned"]');
          const h2 = fold.querySelector(":scope > summary h2");
          const gn = h2.querySelector(".gname");
          const cn = h2.querySelector(".lark-conn-label");
          const pill = h2.querySelector(".proj-agents");
          const pan = h2.querySelector(".pa-n");
          const logo = h2.querySelector(".src-logo").getBoundingClientRect();
          const pinIco = pin.querySelector(":scope > summary h2 > .gico").getBoundingClientRect();
          const pinGn = pin.querySelector(":scope > summary h2 > .gname").getBoundingClientRect();
          const gnR = gn.getBoundingClientRect();
          return {
            cnt: pan.textContent.trim(),
            title: gn.textContent.trim(),
            gnW: gn.clientWidth,
            gnNeed: gn.scrollWidth,
            cnW: cn ? cn.clientWidth : 0,
            cnNeed: cn ? cn.scrollWidth : 0,
            gapR: side.right - pill.getBoundingClientRect().right,
            midDiff: Math.abs((logo.left + logo.width / 2) - (pinIco.left + pinIco.width / 2)),
            leftDiff: Math.abs(gnR.left - pinGn.left),
          };
        });
        const dtag = `desk1440 ${lang} ${offline ? "offline" : "online"} n=${count}`;
        assert.equal(dm.title, TITLE[lang], `${dtag}: the title is in this setup's language`);
        assert.equal(dm.cnt, String(count), `${dtag}: rendered count matches injected tasks`);
        assert.ok(dm.gnW >= dm.gnNeed - 0.5, `${dtag}: title stays complete (${dm.gnW}/${dm.gnNeed})`);
        if (offline) {
          assert.ok(dm.cnW >= dm.cnNeed - 0.5, `${dtag}: reconnect label stays complete (${dm.cnW}/${dm.cnNeed})`);
        }
        assert.ok(dm.midDiff <= 0.5 && dm.leftDiff <= 0.5, `${dtag}: icon mid (${dm.midDiff.toFixed(2)}) & text left (${dm.leftDiff.toFixed(2)}) align`);
        assert.ok(dm.gapR >= 10, `${dtag}: count capsule keeps right gutter (gapR=${dm.gapR.toFixed(1)})`);
      }
      assert.deepEqual(derrors, []);
      await dctx.close();
    };

    await Promise.all([runFoldable(), runDesktop()]);
  } finally {
    await browser.close();
  }
});

test("foldable selected and parent rows keep the room their names had, so none wraps or clips sooner", { skip: !hasBrowser }, async () => {
  // taken: what the name leaves of the sidebar's width, for the row's actions or its fold button.
  const CASES = [
    { selected: true, widths: [231, 232], taken: 133, name: "修复 /orders 分页的边界问题" },
    { selected: false, widths: [271, 272], taken: 101, name: "Leader: 首页暗色模式改造" },
  ];
  const browser = await launchBrowser();
  try {
    for (const lang of ["zh", "en"]) {
      const { context, page, errors } = await openDemo(browser, [710, 900, true], { leaders: true });
      await page.evaluate((l) => localStorage.setItem("duomu.lang", JSON.stringify(l)), lang);
      await page.reload({ waitUntil: "networkidle" });
      assert.equal(await page.locator(".side").isVisible(), false);
      await page.locator(".sidebar-toggle").tap();
      await page.waitForSelector(".leader-parent-line");
      for (const { selected, widths, taken, name } of CASES) {
        const rows = await page.evaluate(({ selected, widths, taken, name }) => {
          const nameOf = (item) => item.querySelector(".nm") || item.querySelector(".name");
          const item = [...document.querySelectorAll("#side-groups .srow > .item")]
            .find((el) => el.checkVisibility() && nameOf(el).textContent.trim() === name);
          document.querySelectorAll("#side-groups .item.active").forEach((el) => el.classList.remove("active"));
          item.classList.toggle("active", selected);
          const el = nameOf(item);
          const size = () => ({ shown: el.clientHeight, needed: el.scrollHeight });
          return widths.map((w) => {
            document.querySelector(".app").style.setProperty("--compact-side-w", `${w}px`);
            const room = el.getBoundingClientRect().width;
            const now = size();
            // The same name in the earlier width, with the font in use.
            el.style.width = `${w - taken}px`;
            const earlier = size();
            el.style.width = "";
            return { w, room, now, earlier, parent: item.parentElement.classList.contains("leader-parent-line") };
          });
        }, { selected, widths, taken, name });
        for (const { w, room, now, earlier, parent } of rows) {
          const tag = `${lang} ${w}px ${name}`;
          assert.equal(parent, !selected, `${tag}: the case covers a ${selected ? "plain" : "parent"} row`);
          assert.ok(room >= w - taken - 0.1, `${tag}: the name has ${room}px, at least ${w - taken}px`);
          assert.ok(now.shown <= earlier.shown, `${tag}: no extra line (${now.shown}px, was ${earlier.shown}px)`);
          assert.ok(now.needed - now.shown <= Math.max(1, earlier.needed - earlier.shown), `${tag}: nothing newly clipped`);
        }
      }
      assert.deepEqual(errors, []);
      await context.close();
    }
  } finally {
    await browser.close();
  }
});
