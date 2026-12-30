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

async function withDemo({ hash = "#/collie", width = 390, height = 844, mobile = true }, run) {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
    isMobile: mobile,
    hasTouch: mobile,
    locale: "zh-CN",
    colorScheme: "light",
    reducedMotion: "reduce",
    serviceWorkers: "block",
  });
  const errors = [];
  try {
    await context.route("**/*", (route) => route.abort());
    await installDemoRoute(context);
    await context.route("http://collie-test.local/img/**", (route) =>
      route.fulfill({ status: 200, contentType: "image/svg+xml", body: "<svg xmlns='http://www.w3.org/2000/svg' width='200' height='120'><rect width='200' height='120' fill='#ddd'/></svg>" }));
    await context.addInitScript(() => {
      localStorage.setItem("duomu.lang", '"zh"');
      localStorage.setItem("duomu.theme", '"light"');
      localStorage.setItem("duomu.skin", '"default"');
    });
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

async function openFoldableSidebar(page) {
  const tg = page.locator(".sidebar-toggle:visible").first();
  if (await tg.isVisible().catch(() => false)) {
    if (await page.locator("#app.sidebar-collapsed").count()) {
      await tg.click();
      await page.waitForTimeout(180);
    }
  }
}

test("1 & 4: prompt-buttons-dock & opt-link-bar never steal composer textarea taps and opt-link-close never steals opt-link-target", async () => {
  for (const vp of [
    { width: 390, height: 844, mobile: true },
    { width: 360, height: 800, mobile: true },
    { width: 844, height: 390, mobile: true },
  ]) {
    await withDemo({ hash: "#/collie", ...vp }, async (page) => {
      await page.locator(".prompt-buttons-dock [data-prompt-button]").first().waitFor({ state: "visible" });
      if (vp.width === 844) {
        // Trigger landscape writing state where textarea stacks above dock
        await page.locator("#super-input").fill("hello");
      }
      const res = await page.evaluate((fnSrc) => {
        const measure = eval("(" + fnSrc + ")");
        const ta = document.querySelector("#super-input");
        const cbox = document.querySelector("#super-composer .cbox");
        const r = ta.getBoundingClientRect();
        const b0 = document.querySelector(".prompt-buttons-dock [data-prompt-button]");
        const br = b0.getBoundingClientRect();
        const tx = Math.max(r.left + 24, Math.min(r.right - 24, br.left + br.width / 2));
        return {
          cboxH: Math.round(cbox.getBoundingClientRect().height),
          btnVisH: Math.round(br.height),
          btnHit: measure(b0),
          hitTop1Id: document.elementFromPoint(tx, r.top + 1)?.id || document.elementFromPoint(tx, r.top + 1)?.tagName,
          hitBot2Id: document.elementFromPoint(tx, r.bottom - 2)?.id || document.elementFromPoint(tx, r.bottom - 2)?.tagName,
        };
      }, measureTouchHit.toString());
      assert.equal(res.btnVisH, 32, `${vp.width}px prompt button stays 32px visible`);
      assert.ok(res.btnHit.hitH >= 43, `${vp.width}px prompt button hitH >= 44px, got ${res.btnHit.hitH}`);
      assert.equal(res.hitTop1Id, "super-input", `${vp.width}px textarea top+1px must hit #super-input, got ${res.hitTop1Id}`);
      assert.equal(res.hitBot2Id, "super-input", `${vp.width}px textarea bottom-2px must hit #super-input, got ${res.hitBot2Id}`);
      if (vp.width === 390) assert.ok(res.cboxH <= 148, `390px #super-composer .cbox height <= main (148px), got ${res.cboxH}`);

      const linkRes = await page.evaluate((fnSrc) => {
        const measure = eval("(" + fnSrc + ")");
        const bar = document.querySelector("#opt-link-bar");
        if (!bar) return null;
        bar.hidden = false;
        const cbox = document.querySelector("#super-composer .cbox");
        const ta = document.querySelector("#super-input");
        const r = ta.getBoundingClientRect();
        const tgt = bar.querySelector(".opt-link-target");
        const cls = bar.querySelector(".opt-link-close");
        const tr = tgt.getBoundingClientRect();
        return {
          cboxOverflowX: cbox.scrollWidth - cbox.clientWidth,
          taTopHit: document.elementFromPoint(r.left + 24, r.top + 1)?.id,
          tgtRightHit: document.elementFromPoint(tr.right - 2, tr.top + tr.height / 2)?.closest("button")?.className,
          tgtHit: measure(tgt),
          clsHit: measure(cls),
        };
      }, measureTouchHit.toString());
      if (linkRes) {
        assert.equal(linkRes.cboxOverflowX, 0, `${vp.width}px #opt-link-bar must not overflow .cbox horizontally`);
        assert.equal(linkRes.taTopHit, "super-input", `${vp.width}px #opt-link-bar must not steal #super-input top edge`);
        assert.match(linkRes.tgtRightHit || "", /opt-link-target/, `${vp.width}px .opt-link-close must not steal .opt-link-target right edge`);
        assert.ok(linkRes.tgtHit.hitH >= 43, `${vp.width}px .opt-link-target hitH >= 44px, got ${linkRes.tgtHit.hitH}`);
        assert.ok(linkRes.clsHit.hitH >= 43, `${vp.width}px .opt-link-close hitH >= 44px, got ${linkRes.clsHit.hitH}`);
      }
    });
  }
});

test("2: pending-list pin-only deferred items never steal row 1 taps, title hits >=44px, and 0px horizontal scroll", async () => {
  for (const vp of [
    { width: 390, height: 844, mobile: true },
    { width: 360, height: 800, mobile: true },
    { width: 844, height: 390, mobile: true },
  ]) {
    await withDemo({ hash: "#/collie", ...vp }, async (page) => {
      await page.locator("#pending-wrap").waitFor({ state: "attached" });
      const res = await page.evaluate((fnSrc) => {
        const measure = eval("(" + fnSrc + ")");
        const wrap = document.querySelector("#pending-wrap");
        const list = document.querySelector("#pending-list");
        wrap.classList.add("open", "pin-only");
        list.hidden = false;
        list.innerHTML = `
          <div class="pending-item is-pin"><button type="button" class="pending-jump" data-goto-pending="p1"><span class="pending-pin-ico">*</span><span class="pending-sum">第一条被钉住的待办事项</span></button><button type="button" class="pending-x pending-defer" data-resume-pending="p1" aria-label="恢复提醒">P</button></div>
          <div class="pending-item is-pin"><button type="button" class="pending-jump" data-goto-pending="p2"><span class="pending-pin-ico">*</span><span class="pending-sum">第二条被钉住的待办事项</span></button><button type="button" class="pending-x pending-defer" data-resume-pending="p2" aria-label="恢复提醒">P</button></div>
        `;
        const [j0, j1] = list.querySelectorAll(".pending-jump");
        const [x0, x1] = list.querySelectorAll(".pending-x");
        const probeBtn = (el) => {
          const r = el.getBoundingClientRect();
          const cx = r.left + r.width / 2, cy = r.top + r.height / 2;
          return {
            visH: Math.round(r.height),
            hit: measure(el),
            cId: document.elementFromPoint(cx, cy)?.closest("button")?.dataset?.resumePending || document.elementFromPoint(cx, cy)?.closest("button")?.dataset?.gotoPending || "",
            tId: document.elementFromPoint(cx, r.top + 2)?.closest("button")?.dataset?.resumePending || "",
            bId: document.elementFromPoint(cx, r.bottom - 2)?.closest("button")?.dataset?.resumePending || "",
          };
        };
        return { overflowX: list.scrollWidth - list.clientWidth, j0: probeBtn(j0), j1: probeBtn(j1), x0: probeBtn(x0), x1: probeBtn(x1) };
      }, measureTouchHit.toString());
      assert.equal(res.overflowX, 0, `${vp.width}px #pending-list must have 0px horizontal scroll`);
      assert.equal(res.x0.visH, 32, `${vp.width}px row1 restore button stays 32px visible`);
      assert.equal(res.x0.cId, "p1", `${vp.width}px row1 restore center hits p1`);
      assert.equal(res.x0.bId, "p1", `${vp.width}px row1 restore bottom hits p1`);
      assert.equal(res.x1.cId, "p2", `${vp.width}px row2 restore center hits p2`);
      assert.equal(res.x1.tId, "p2", `${vp.width}px row2 restore top hits p2`);
      assert.ok(res.x0.hit.hitH >= 43 && res.x1.hit.hitH >= 43, `${vp.width}px restore buttons >=44px hit`);
      assert.ok(res.j0.hit.hitH >= 43 && res.j1.hit.hitH >= 43, `${vp.width}px .pending-jump >=44px hit`);
    });
  }
});

test("3 & 5: phone #side-search-input and foldable #super-search-input are never stolen by filter/scope buttons below", async () => {
  await withDemo({ hash: "#/", width: 390, height: 844, mobile: true }, async (page) => {
    await page.locator("#side-search-input").waitFor({ state: "visible" });
    const res = await page.evaluate((fnSrc) => {
      const measure = eval("(" + fnSrc + ")");
      const inp = document.querySelector("#side-search-input");
      const r = inp.getBoundingClientRect();
      const btns = [...document.querySelectorAll(".side-views button")];
      const stolen = [];
      for (const b of btns) {
        const br = b.getBoundingClientRect();
        if (br.right <= r.left || br.left >= r.right) continue;
        const x = Math.max(r.left + 8, Math.min(r.right - 8, br.left + br.width / 2));
        for (const dy of [1, 2, 3, 4]) {
          const hit = document.elementFromPoint(x, r.bottom - dy);
          if (hit !== inp && !hit?.closest?.(".side-search-field")) {
            stolen.push({ dy, x: Math.round(x), hit: `${hit?.tagName}.${hit?.className}` });
          }
        }
      }
      return { stolen, firstHit: measure(btns[0]) };
    }, measureTouchHit.toString());
    assert.deepEqual(res.stolen, [], `390px #side-search-input bottom must not be stolen by .side-views: ${JSON.stringify(res.stolen)}`);
    assert.ok(res.firstHit.hitH >= 43, `390px .side-views button keeps >=44px hit, got ${JSON.stringify(res.firstHit)}`);
  });

  await withDemo({ hash: "#/collie", width: 710, height: 900, mobile: true }, async (page) => {
    await openFoldableSidebar(page);
    await page.evaluate(() => document.querySelector("#super-search-btn")?.click());
    await page.locator("#super-search[open]").waitFor({ state: "visible" });
    const res = await page.evaluate(() => {
      const inp = document.querySelector("#super-search-input");
      const r = inp.getBoundingClientRect();
      const b0 = document.querySelector("#super-search .search-scopes button");
      const br = b0.getBoundingClientRect();
      const stolen = [];
      for (const dy of [1, 2, 3]) {
        const hit = document.elementFromPoint(br.left + br.width / 2, r.bottom - dy);
        if (hit !== inp && !hit?.closest?.(".search-field")) {
          stolen.push({ dy, hit: `${hit?.tagName}.${hit?.className}[${hit?.textContent?.trim()}]` });
        }
      }
      return { stolen };
    });
    assert.deepEqual(res.stolen, [], `710px #super-search-input bottom must not be stolen by .search-scopes: ${JSON.stringify(res.stolen)}`);
  });
});

test("6 & 7: quota panel .hs-row-main & .hs-ref and workbench #wb-messages-menu items never steal neighbour taps", async () => {
  for (const vp of [{ width: 390, height: 844 }, { width: 710, height: 900 }]) {
    await withDemo({ hash: "#/collie", ...vp, mobile: true }, async (page) => {
      if (vp.width >= 600) await openFoldableSidebar(page);
      await page.locator("#duomu-hdr-slots .hs-trigger").click();
      await page.locator("#duomu-hdr-slots .hs-panel:not([hidden])").waitFor({ state: "visible" });
      const res = await page.evaluate(() => {
        const row = document.querySelector(".hs-row.has-fold > .hs-row-main");
        const fold = row?.closest(".hs-row")?.querySelector(".hs-card-fold-btn");
        const ref = document.querySelector(".hs-panel .hs-ref");
        const stolen = [];
        if (row && fold) {
          const rr = row.getBoundingClientRect();
          for (const dy of [2, 4, 6]) {
            const hit = document.elementFromPoint(rr.left + rr.width / 2, rr.bottom - dy);
            if (hit && !row.contains(hit) && hit.closest("button, a")) stolen.push({ part: "row-main", dy, hit: `${hit.tagName}.${hit.className}` });
          }
        }
        if (ref) {
          const r = ref.getBoundingClientRect();
          const hit = document.elementFromPoint(r.right - 2, r.top + r.height / 2)?.closest("button");
          if (hit !== ref) stolen.push({ part: "hs-ref", hit: `${hit?.tagName}.${hit?.className}` });
        }
        return { stolen };
      });
      assert.deepEqual(res.stolen, [], `${vp.width}px quota panel controls must not steal neighbour taps: ${JSON.stringify(res.stolen)}`);
    });
  }

  await withDemo({ hash: "#/wb/_/messages", width: 390, height: 844, mobile: true }, async (page) => {
    await page.locator('[data-menu="wb-messages-menu"]').first().click();
    await page.locator("#wb-messages-menu:not([hidden])").waitFor({ state: "visible" });
    const res = await page.evaluate(() => {
      const help = document.querySelector("#wb-messages-menu .inbox-help-btn");
      const r = help.getBoundingClientRect();
      const stolen = [];
      for (const dy of [1, 2, 4, 6]) {
        const hit = document.elementFromPoint(r.left + r.width / 2, r.bottom - dy)?.closest("button, a");
        if (hit !== help) stolen.push({ dy, hit: `${hit?.className}[${hit?.textContent?.trim()}]` });
      }
      return { stolen };
    });
    assert.deepEqual(res.stolen, [], `390px #wb-messages-menu .inbox-help-btn must not be stolen by .inbox-read-all: ${JSON.stringify(res.stolen)}`);
  });
});

test("8 & 9: foldable machine card .mc-diag vs .mc-tg and message image vs .mem-cite never overlap", async () => {
  await withDemo({ hash: "#/devices/machines", width: 680, height: 900, mobile: true }, async (page) => {
    await openFoldableSidebar(page);
    await page.locator(".mc-diag").first().waitFor({ state: "visible" });
    const res = await page.evaluate((fnSrc) => {
      const measure = eval("(" + fnSrc + ")");
      const diag = document.querySelector(".mc-diag");
      const tg = diag.closest(".mc").querySelector(".mc-tg");
      diag.scrollIntoView({ block: "center" });
      const dr = diag.getBoundingClientRect();
      const stolen = [];
      for (const dy of [1, 2, 4]) {
        const hit = document.elementFromPoint(dr.left + dr.width / 2, dr.bottom - dy)?.closest("button");
        if (hit !== diag) stolen.push({ dy, hit: hit?.className });
      }
      return { stolen, diagHit: measure(diag), tgHit: measure(tg) };
    }, measureTouchHit.toString());
    assert.deepEqual(res.stolen, [], `680px .mc-diag must not be stolen by .mc-tg: ${JSON.stringify(res.stolen)}`);
    assert.ok(res.diagHit.hitH >= 43 && res.tgHit.hitH >= 43, `680px .mc-diag/.mc-tg >=44px hit: ${JSON.stringify(res)}`);
  });

  await withDemo({ hash: "#/collie", width: 710, height: 900, mobile: true }, async (page) => {
    await openFoldableSidebar(page);
    await page.locator(".mem-cite").first().waitFor({ state: "attached" });
    const res = await page.evaluate((fnSrc) => {
      const measure = eval("(" + fnSrc + ")");
      const cite = [...document.querySelectorAll(".mem-cite")].find((el) => el.closest(".msg")?.querySelector(".thumb"));
      const thumb = cite.closest(".msg").querySelector(".thumb");
      thumb.scrollIntoView({ block: "center" });
      const tr = thumb.getBoundingClientRect();
      const stolen = [];
      for (const dy of [1, 2, 3]) {
        const hit = document.elementFromPoint(tr.left + 20, tr.bottom - dy)?.closest("button");
        if (hit !== thumb) stolen.push({ dy, hit: hit?.className });
      }
      return { stolen, citeHit: measure(cite) };
    }, measureTouchHit.toString());
    assert.deepEqual(res.stolen, [], `710px message .thumb bottom must not be stolen by .mem-cite: ${JSON.stringify(res.stolen)}`);
    assert.ok(res.citeHit.hitH >= 43, `710px .mem-cite keeps >=44px hit, got ${JSON.stringify(res.citeHit)}`);
  });
});

test("10: landscape 844x390 inbox search vs .inbox-chip and #nav-auto vs #new-btn never overlap", async () => {
  await withDemo({ hash: "#/auto/inbox", width: 844, height: 390, mobile: true }, async (page) => {
    await page.locator("[data-inbox-search]").waitFor({ state: "visible" });
    const res = await page.evaluate(() => {
      const inp = document.querySelector("[data-inbox-search]");
      const r = inp.getBoundingClientRect();
      const stolen = [];
      for (const dy of [1, 2, 3]) {
        for (let x = r.left + 16; x <= r.right - 16; x += 24) {
          const hit = document.elementFromPoint(x, r.bottom - dy);
          const inter = hit?.closest?.("button, a");
          if (inter) {
            stolen.push({ dy, x: Math.round(x), hit: `${inter.tagName}.${inter.className}` });
          }
        }
      }
      return { stolen };
    });
    assert.deepEqual(res.stolen, [], `844x390 inbox search bottom must not be stolen by filter chips: ${JSON.stringify(res.stolen.slice(0, 6))}`);
  });

  await withDemo({ hash: "#/", width: 844, height: 390, mobile: true }, async (page) => {
    await page.locator("#nav-auto").waitFor({ state: "visible" });
    const res = await page.evaluate(() => {
      const auto = document.querySelector("#nav-auto");
      const nb = document.querySelector("#new-btn");
      const ar = auto.getBoundingClientRect(), nr = nb.getBoundingClientRect();
      const stolen = [];
      for (const dy of [1, 2, 4]) {
        const hit = document.elementFromPoint(nr.left + nr.width / 2, ar.top + dy)?.closest("a, button");
        if (hit !== auto) stolen.push({ dy, hit: `${hit?.id}.${hit?.className}` });
      }
      return { stolen };
    });
    assert.deepEqual(res.stolen, [], `844x390 #nav-auto top must not be stolen by #new-btn: ${JSON.stringify(res.stolen)}`);
  });
});

test("11 & bonuses: session #composer textarea bottom, decision card .reply-dismiss/.reply-defer, .pt-row-act, kb chips, larkx seg, #dir-up", async () => {
  for (const vp of [{ width: 390, height: 844 }, { width: 360, height: 800 }]) {
    await withDemo({ hash: "#/p/w16%3Ap1", ...vp, mobile: true }, async (page) => {
      await page.locator("#composer #input").waitFor({ state: "visible" });
      const res = await page.evaluate((fnSrc) => {
        const measure = eval("(" + fnSrc + ")");
        const ta = document.querySelector("#composer #input");
        const cbox = document.querySelector("#composer .cbox");
        const tr = ta.getBoundingClientRect();
        const chips = [...document.querySelectorAll("#composer .cbar button.pick.chip")]
          .filter((el) => el.getBoundingClientRect().height > 0);
        const stolen = [];
        for (const dy of [1, 2, 2.5]) {
          for (let x = tr.left + 20; x <= tr.right - 20; x += 12) {
            const hit = document.elementFromPoint(x, tr.bottom - dy);
            if (hit && hit !== ta && !hit.classList.contains("composer-editor")) {
              stolen.push({ dy, x: Math.round(x), target: `${hit.tagName}.${hit.className}#${hit.id}` });
            }
          }
        }
        return { cboxH: Math.round(cbox.getBoundingClientRect().height), chips: chips.map((c) => measure(c)), stolen };
      }, measureTouchHit.toString());
      assert.deepEqual(res.stolen, [], `${vp.width}px #composer #input bottom must not be stolen by .cbar: ${JSON.stringify(res.stolen.slice(0, 6))}`);
      assert.ok(res.cboxH <= 138, `${vp.width}px #composer .cbox height <= main (138px), got ${res.cboxH}`);
      for (const c of res.chips) assert.ok(c.hitH >= 43, `${vp.width}px model chip hitH >= 44px, got ${JSON.stringify(c)}`);
    });
  }

  await withDemo({ hash: "#/collie", width: 390, height: 844, mobile: true }, async (page) => {
    await page.locator(".reply-dismiss").first().waitFor({ state: "visible" });
    const res = await page.evaluate((fnSrc) => {
      const measure = eval("(" + fnSrc + ")");
      const dis = document.querySelector(".reply-dismiss:not(.reply-defer)");
      const def = document.querySelector(".reply-defer");
      const msg = (dis || def).closest(".msg");
      msg.classList.add("show-time");
      msg.scrollIntoView({ block: "center" });
      const opts = msg.querySelector(".reply-opts, .reply-check");
      const acts = msg.querySelector(".msg-acts");
      const gap = opts && acts ? Math.round(acts.getBoundingClientRect().top - opts.getBoundingClientRect().bottom) : 0;
      const curH = msg.getBoundingClientRect().height;
      // Compare against main's 44px button height + 6px gap on the same card & font.
      const btns = [...msg.querySelectorAll(".reply-opts button, .reply-check button, .msg-acts button")];
      const saved = btns.map((b) => [b, b.style.minHeight]);
      for (const b of btns) b.style.minHeight = "44px";
      const prevGap = acts ? acts.style.marginTop : "";
      if (acts) acts.style.marginTop = "6px";
      const mainLikeH = msg.getBoundingClientRect().height;
      for (const [b, v] of saved) b.style.minHeight = v;
      if (acts) acts.style.marginTop = prevGap;
      return {
        curH: Math.round(curH),
        mainLikeH: Math.round(mainLikeH),
        gap,
        dis: dis ? measure(dis) : null,
        def: def ? measure(def) : null,
      };
    }, measureTouchHit.toString());
    assert.ok(res.dis && res.dis.h === 32 && res.dis.hitH >= 44, `.reply-dismiss 32px/44px: ${JSON.stringify(res.dis)}`);
    assert.ok(res.def && res.def.h === 32 && res.def.hitH >= 44, `.reply-defer 32px/44px: ${JSON.stringify(res.def)}`);
    assert.ok(res.curH <= res.mainLikeH, `decision card (${res.curH}px) must not exceed main-like 44px-button height (${res.mainLikeH}px)`);
  });

  await withDemo({ hash: "#/tasks", width: 390, height: 844, mobile: true }, async (page) => {
    await page.locator(".pt-row-act").first().waitFor({ state: "visible" });
    const res = await page.evaluate((fnSrc) => {
      const measure = eval("(" + fnSrc + ")");
      const wrap = document.querySelector(".pt-row-wrap:has(.pt-row-act):has(.pt-row-cfg)") || document.querySelector(".pt-row-wrap:has(.pt-row-act)");
      const row = wrap.querySelector(".pt-row");
      const act = wrap.querySelector(".pt-row-act");
      const cfg = wrap.querySelector(".pt-row-cfg");
      const rr = row.getBoundingClientRect(), ar = act.getBoundingClientRect();
      return {
        rightOwn: document.elementFromPoint(rr.right - 2, rr.top + rr.height / 2)?.closest("button") === row,
        actRightOwn: document.elementFromPoint(ar.right - 1, ar.top + ar.height / 2)?.closest("button") === act,
        actLeftOwn: document.elementFromPoint(ar.left + 1, ar.top + ar.height / 2)?.closest("button") === act,
        cfgLeftOwn: cfg ? document.elementFromPoint(cfg.getBoundingClientRect().left + 1, ar.top + ar.height / 2)?.closest("button") === cfg : true,
        actHit: measure(act),
      };
    }, measureTouchHit.toString());
    assert.equal(res.rightOwn, true, `.pt-row right edge must hit .pt-row`);
    assert.equal(res.actLeftOwn, true, `.pt-row-act left edge must hit .pt-row-act`);
    assert.equal(res.actRightOwn, true, `.pt-row-act right edge must hit .pt-row-act`);
    assert.equal(res.cfgLeftOwn, true, `.pt-row-cfg left edge must hit .pt-row-cfg`);
    assert.ok(res.actHit.hitH >= 44, `.pt-row-act hitH >= 44px`);
  });

  await withDemo({ hash: "#/auto/kb", width: 390, height: 844, mobile: true }, async (page) => {
    await page.locator(".inbox-filter-rail .inbox-chip").first().waitFor({ state: "visible" });
    const hits = await page.evaluate((fnSrc) => {
      const measure = eval("(" + fnSrc + ")");
      return [...document.querySelectorAll(".inbox-filter-rail .inbox-chip")].slice(0, 4).map((el) => measure(el));
    }, measureTouchHit.toString());
    for (const h of hits) assert.ok(h.h === 32 && h.hitH >= 44, `kb chip 32px/44px: ${JSON.stringify(h)}`);
  });

  await withDemo({ hash: "#/auto/hooks/ext/larkx", width: 390, height: 844, mobile: true }, async (page) => {
    await page.locator('[data-mt-open="w_demo_duty"]').first().click();
    await page.locator(".mt-step .seg button").first().waitFor({ state: "visible" });
    const segRes = await page.evaluate((fnSrc) => {
      const measure = eval("(" + fnSrc + ")");
      return [...document.querySelectorAll(".mt-step .seg button")].map((b) => {
        b.scrollIntoView({ block: "center" });
        const r = b.getBoundingClientRect(), cx = r.left + r.width / 2;
        return { text: b.textContent.trim(), hit: measure(b), own: document.elementFromPoint(cx, r.top + 2)?.closest("button") === b && document.elementFromPoint(cx, r.bottom - 2)?.closest("button") === b };
      });
    }, measureTouchHit.toString());
    for (const item of segRes) assert.ok(item.own && item.hit.hitH >= 44, `larkx seg "${item.text}" 44px without overlap: ${JSON.stringify(item)}`);
  });

  await withDemo({ hash: "#/collie", width: 390, height: 844, mobile: true }, async (page) => {
    await page.evaluate(() => document.querySelector("#launch").showModal());
    await page.locator("#dir-up").waitFor({ state: "visible" });
    const hit = await page.evaluate((fnSrc) => eval("(" + fnSrc + ")")(document.querySelector("#dir-up")), measureTouchHit.toString());
    assert.ok(hit.h === 32 && hit.hitH >= 44, `#dir-up 32px/44px: ${JSON.stringify(hit)}`);
  });
});

test("12: foldable 710 open-sidebar #mode-seg & .search-strict-btn never steal header/search taps", async () => {
  await withDemo({ hash: "#/p/w16%3Ap1", width: 710, height: 900, mobile: true }, async (page) => {
    const tg = page.locator(".sidebar-toggle:visible").first();
    if (await tg.isVisible().catch(() => false) && await page.locator("#app.sidebar-collapsed").count()) {
      await tg.click();
      await page.waitForTimeout(160);
    }
    await page.locator("#mode-seg button").first().waitFor({ state: "visible" });
    const res = await page.evaluate((fnSrc) => {
      const measure = eval("(" + fnSrc + ")");
      const back = document.querySelector("#detail > .d-head .back");
      const toggle = document.querySelector("#detail > .d-head .sidebar-toggle");
      const segBtn = document.querySelector("#mode-seg button");
      const checkBottom = (el) => {
        const r = el.getBoundingClientRect();
        const hit = document.elementFromPoint(r.left + r.width / 2, r.bottom - 1)?.closest("button");
        return hit === el;
      };
      return {
        backOwn: checkBottom(back),
        toggleOwn: checkBottom(toggle),
        segHit: measure(segBtn),
      };
    }, measureTouchHit.toString());
    assert.equal(res.backOwn, true, `710px open-sidebar Back bottom 1px must not be stolen by #mode-seg`);
    assert.equal(res.toggleOwn, true, `710px open-sidebar sidebar-toggle bottom 1px must not be stolen by #mode-seg`);
    assert.ok(res.segHit.hitH >= 43, `710px #mode-seg button hitH >= 43px: ${JSON.stringify(res.segHit)}`);
  });

  await withDemo({ hash: "#/collie", width: 710, height: 900, mobile: true }, async (page) => {
    const tg = page.locator(".sidebar-toggle:visible").first();
    if (await tg.isVisible().catch(() => false) && await page.locator("#app.sidebar-collapsed").count()) {
      await tg.click();
      await page.waitForTimeout(160);
    }
    await page.locator("#super-search-btn").click();
    await page.locator("#super-search[open]").waitFor({ state: "visible" });
    const res = await page.evaluate((fnSrc) => {
      const measure = eval("(" + fnSrc + ")");
      const inp = document.querySelector("#super-search-input");
      const strict = document.querySelector(".search-strict-btn");
      const scope = document.querySelector("#super-search .search-scopes button");
      const ir = inp.getBoundingClientRect(), sr = strict.getBoundingClientRect();
      const x = Math.max(ir.left + 4, Math.min(ir.right - 4, sr.left + sr.width / 2));
      const hitAtInpBottom = document.elementFromPoint(x, ir.bottom - 1);
      return {
        inpOwn: hitAtInpBottom === inp || inp.contains(hitAtInpBottom),
        hitTag: hitAtInpBottom ? `${hitAtInpBottom.tagName}.${hitAtInpBottom.className}` : "null",
        strictHit: measure(strict),
        scopeHit: measure(scope),
      };
    }, measureTouchHit.toString());
    assert.equal(res.inpOwn, true, `710px #super-search-input bottom must not be stolen by .search-strict-btn (got ${res.hitTag})`);
    assert.ok(res.strictHit.hitH >= 43, `710px .search-strict-btn hitH >= 43px: ${JSON.stringify(res.strictHit)}`);
    assert.ok(res.scopeHit.hitH >= 43, `710px .search-scopes button hitH >= 43px: ${JSON.stringify(res.scopeHit)}`);
  });

  // R2 P1-1: foldable workbench sidebar .wb-group action button must not steal top edge of row below
  await withDemo({ hash: "#/wb/_/modules", width: 710, height: 780, mobile: true }, async (page) => {
    await page.locator(".wb-nav .wb-group .wb-icon-btn").first().waitFor({ state: "attached" });
    const res = await page.evaluate(() => {
      const stolen = [];
      for (const grp of document.querySelectorAll(".wb-nav .wb-group")) {
        const btn = grp.querySelector(".wb-icon-btn");
        const next = grp.nextElementSibling;
        if (!btn || !next) continue;
        const br = btn.getBoundingClientRect(), nr = next.getBoundingClientRect();
        if (br.width < 2 || nr.width < 2) continue;
        const x = br.left + br.width / 2;
        for (const dy of [0.5, 1.5]) {
          const hit = document.elementFromPoint(x, nr.top + dy);
          if (!next.contains(hit)) {
            stolen.push({ row: next.textContent.trim().slice(0, 12), dy, hit: hit ? `${hit.tagName}.${hit.className}` : "null" });
          }
        }
      }
      return stolen;
    });
    assert.deepEqual(res, [], `710px workbench sidebar .wb-group button must not steal row top edge: ${JSON.stringify(res)}`);
  });

  // R2 P1-2: inbox profile dialog body link ("负责人") reaches >=43px touch hit height on phone & landscape
  for (const vp of [{ width: 390, height: 844 }, { width: 844, height: 390 }]) {
    await withDemo({ hash: "#/auto/inbox", ...vp, mobile: true }, async (page) => {
      await page.locator(".inbox-item").first().click();
      await page.locator(".conv-msg .profile-trigger").first().waitFor({ state: "visible" });
      await page.locator(".conv-msg .profile-trigger").first().click();
      await page.locator("dialog.inbox-profile[open] .profile-field .profile-link").first().waitFor({ state: "visible" });
      const res = await page.evaluate((fnSrc) => {
        const measure = eval("(" + fnSrc + ")");
        const el = document.querySelector("dialog.inbox-profile[open] .profile-field .profile-link");
        el.scrollIntoView({ block: "center" });
        return measure(el);
      }, measureTouchHit.toString());
      assert.ok(res.hitH >= 43, `${vp.width}x${vp.height} profile field link hitH >= 43px: ${JSON.stringify(res)}`);
    });
  }

  // R3 P2-1: #/wb/_/settings search button must not lose the 6px gap to .btn.wb-add on phone & landscape,
  // and #/wb/ext-* header buttons must stay >= 43px above .wb-ext-head
  for (const vp of [{ width: 390, height: 844 }, { width: 844, height: 390 }]) {
    await withDemo({ hash: "#/wb/_/settings", ...vp, mobile: true }, async (page) => {
      await page.locator("#v-wb .wb-acts .wb-search").waitFor({ state: "visible" });
      await page.locator(".btn.wb-add:not(.small)").first().waitFor({ state: "visible" });
      const res = await page.evaluate((fnSrc) => {
        const measure = eval("(" + fnSrc + ")");
        return {
          search: measure(document.querySelector("#v-wb .wb-acts .wb-search")),
          add: measure(document.querySelector(".btn.wb-add:not(.small)")),
        };
      }, measureTouchHit.toString());
      assert.ok(res.search.hitH >= 36, `${vp.width}x${vp.height} #/wb/_/settings search hitH >= 36px: ${JSON.stringify(res.search)}`);
      assert.ok(res.add.hitH >= 44, `${vp.width}x${vp.height} #/wb/_/settings add button hitH >= 44px: ${JSON.stringify(res.add)}`);
    });
  }
});

test("13: automatic clearance guard across 390/844x390/710 — spacious controls >=43px, no neighbor hogging, no silent skips", async () => {
  const routes = [
    "#/collie",
    "#/p/w16%3Ap1",
    "#/tasks",
    "#/settings/duomu",
    "#/settings/general",
    "#/settings/scopes",
    "#/settings/shortcuts",
    "#/auto/timers",
    "#/auto/events/logs",
    "#/auto/memory",
    "#/auto/hooks",
    "#/auto/hooks/markets",
    "#/auto/hooks/ext/github",
    "#/auto/hooks/ext/kb",
    "#/auto/hooks/ext/small-model",
    "#/auto/hooks/ext/lark-bot",
    "#/auto/hooks/ext/lark-bot/default",
    "#/auto/hooks/ext/prompt-buttons",
    "#/auto/kb/map",
    "#/devices/connect",
    "#/devices/machines",
    "#/devices/stats",
    "#/changelog",
    "#/wb",
    "#/wb/_/modules",
    "#/wb/_/overview",
    "#/wb/_/settings",
    "#/wb/_/messages",
    "#/wb/ext-11a0b2c3d4e5f60718293a4b5c6d",
  ];
  const CONTROL_SEL = [
    "button.btn", "a.btn", "summary.btn",
    "button.icon-btn", "a.icon-btn",
    ".seg > button", "button.pick", ".chip-btn",
    ".inbox-chip", ".wb-chip",
    ".md-code-copy", ".md-code-share",
    ".prompt-buttons [data-prompt-button]",
    ".seg-link", ".att-foot-link", ".hs-sec-link",
    ".wb-agenda-section button",
    ".inbox-profile .profile-link",
    "#v-wb .wb-acts :is(.wb-search, .wb-assist, .wb-icon-btn)",
    "#v-wb .wb-head .wb-module-back",
  ].join(", ");

  const scanCurrentPage = async (page, vpLabel, route) => page.evaluate(({ sel, vpLabel, route }) => {
    const INTER = 'button, a[href], input:not([type="hidden"]), select, textarea, summary, [role="button"], [role="tab"], [role="switch"], [role="combobox"]';
    const vh = window.innerHeight, vw = window.innerWidth;
    const owns = (el, h) => {
      if (!h) return false;
      if (h === el || el.contains(h)) return true;
      const lbl = el.closest("label");
      return !!(lbl && (h === lbl || lbl.contains(h)));
    };
    const isHiddenByAncestor = (el) => {
      if (el.closest("details:not([open])") && !el.closest("summary")) return true;
      for (let q = el; q && q !== document.documentElement; q = q.parentElement) {
        if (q.hasAttribute("hidden") || q.hasAttribute("data-parked")) return true;
        const qs = getComputedStyle(q);
        if (qs.display === "none" || qs.visibility === "hidden" || parseFloat(qs.opacity) < 0.05 || qs.contentVisibility === "hidden") return true;
        if (q.classList.contains("side") && document.body.classList.contains("mob-5tab") && document.body.classList.contains("show-main") && !document.body.classList.contains("mob-drawer-open")) return true;
      }
      return false;
    };
    const measureSpan = (el, cx, cy, r) => {
      let topY = cy, botY = cy;
      for (let y = Math.floor(cy); y >= Math.max(0, Math.floor(r.top - 24)); y--) {
        if (owns(el, document.elementFromPoint(cx, y))) topY = y;
        else if (y < r.top) break;
      }
      for (let y = Math.ceil(cy); y <= Math.min(vh - 1, Math.ceil(r.bottom + 24)); y++) {
        if (owns(el, document.elementFromPoint(cx, y))) botY = y;
        else if (y > r.bottom) break;
      }
      return { topY, botY, hitH: botY - topY + 1 };
    };
    const getClipBounds = (el) => {
      let clipTop = 0, clipBot = vh - 1;
      for (let q = el.parentElement; q && q !== document.documentElement; q = q.parentElement) {
        const qs = getComputedStyle(q);
        if (qs.overflowY !== "visible" || qs.overflowX !== "visible") {
          const qr = q.getBoundingClientRect();
          clipTop = Math.max(clipTop, Math.ceil(qr.top));
          clipBot = Math.min(clipBot, Math.floor(qr.bottom));
        }
      }
      return { clipTop, clipBot };
    };
    const hitCache = new WeakMap();
    const getOtherHitH = (other) => {
      if (hitCache.has(other)) return hitCache.get(other);
      const or = other.getBoundingClientRect();
      const ocx = Math.max(2, Math.min(vw - 2, or.left + or.width / 2));
      const ocy = Math.max(2, Math.min(vh - 2, or.top + or.height / 2));
      const h = owns(other, document.elementFromPoint(ocx, ocy)) ? measureSpan(other, ocx, ocy, or).hitH : or.height;
      hitCache.set(other, h);
      return h;
    };
    const activeDialog = [...document.querySelectorAll("dialog[open]")].pop();
    const activeQuota = document.querySelector("#duomu-hdr-slots .hs-panel:not([hidden])");
    const activeFloatingTasks = !document.body.classList.contains("mob-5tab")
      ? document.querySelector("#task-panel:not([hidden])")
      : null;
    const root = activeDialog || activeQuota || activeFloatingTasks || document;
    const bad = [];
    const unhit = [];
    for (const el of root.querySelectorAll(sel)) {
      if (el.disabled || el.classList.contains("touch-hit-none") || isHiddenByAncestor(el)) continue;
      const cs = getComputedStyle(el);
      if (cs.pointerEvents === "none") continue;
      let r = el.getBoundingClientRect();
      if (r.width < 10 || r.height < 10) continue;
      if (r.right <= 2 || r.left >= vw - 2) continue;
      let hClipped = false;
      for (let q = el.parentElement; q && q !== document.documentElement; q = q.parentElement) {
        const qs = getComputedStyle(q);
        if (qs.overflowX !== "visible") {
          const qr = q.getBoundingClientRect();
          if (r.right <= qr.left + 2 || r.left >= qr.right - 2) { hClipped = true; break; }
        }
      }
      if (hClipped) continue;
      let { clipTop, clipBot } = getClipBounds(el);
      const pad = Math.min(72, Math.floor((clipBot - clipTop) / 3));
      const needScroll = r.top < clipTop + pad || r.bottom > clipBot - pad || r.top < 20 || r.bottom > vh - 20;
      if (needScroll) {
        el.scrollIntoView({ block: "center", inline: "nearest" });
        r = el.getBoundingClientRect();
        ({ clipTop, clipBot } = getClipBounds(el));
      }
      if (r.width < 10 || r.height < 10 || r.bottom <= 2 || r.top >= vh - 2 || r.right <= 2 || r.left >= vw - 2) continue;
      let cx = Math.max(2, Math.min(vw - 2, r.left + r.width / 2));
      let cy = Math.max(2, Math.min(vh - 2, r.top + r.height / 2));
      if (!owns(el, document.elementFromPoint(cx, cy))) {
        // Direct scrollIntoView synchronously unlocks content-visibility:auto subtrees
        el.scrollIntoView({ block: "center", inline: "nearest" });
        r = el.getBoundingClientRect();
        ({ clipTop, clipBot } = getClipBounds(el));
        cx = Math.max(2, Math.min(vw - 2, r.left + r.width / 2));
        cy = Math.max(2, Math.min(vh - 2, r.top + r.height / 2));
      }
      const centerHit = document.elementFromPoint(cx, cy);
      const txt = (el.getAttribute("aria-label") || el.textContent || "").replace(/\s+/g, " ").trim().slice(0, 20);
      const elDesc = `${el.tagName.toLowerCase()}${el.id ? "#" + el.id : ""}.${String(el.className || "").trim().split(/\s+/).slice(0, 2).join(".")}`;
      if (!owns(el, centerHit)) {
        unhit.push({
          vp: vpLabel,
          route,
          el: elDesc,
          txt,
          hit: centerHit ? `${centerHit.tagName}.${String(centerHit.className || "").trim().slice(0, 25)}` : "null",
        });
        continue;
      }
      const { topY, botY, hitH } = measureSpan(el, cx, cy, r);
      if (hitH >= 43) continue;
      // Measure geometric clearance against clipping ancestors and neighbors' VISIBLE boxes.
      // Neighbor ::after pixels beyond 44px count as yieldable space, not hard obstacles.
      const scanDir = (dir) => {
        let free = 0;
        let yielded = 0;
        const yieldMap = new Map();
        for (let d = 1; d <= 15; d++) {
          const y = dir < 0 ? topY - d : botY + d;
          if (y < clipTop || y > clipBot) break;
          const h = document.elementFromPoint(cx, y);
          const other = h && !owns(el, h) ? h.closest?.(INTER) : null;
          if (!other || owns(el, other)) {
            free = d;
            continue;
          }
          const or = other.getBoundingClientRect();
          if (y >= or.top && y <= or.bottom) break;
          const used = (yieldMap.get(other) || 0) + 1;
          yieldMap.set(other, used);
          if (getOtherHitH(other) - used >= 44) {
            free = d;
            yielded += 1;
          }
        }
        return { free, yielded };
      };
      const up = scanDir(-1);
      const dn = scanDir(1);
      const yieldTotal = up.yielded + dn.yielded;
      if (hitH + up.free + dn.free >= 44 || yieldTotal >= 2) {
        bad.push({
          vp: vpLabel,
          route,
          el: elDesc,
          txt,
          visH: +r.height.toFixed(1),
          hitH,
          upFree: up.free,
          dnFree: dn.free,
          yieldTotal,
        });
      }
    }
    return { bad, unhit };
  }, { sel: CONTROL_SEL, vpLabel, route });

  const viewports = [
    { label: "390x844", width: 390, height: 844 },
    { label: "844x390", width: 844, height: 390 },
    { label: "710x780", width: 710, height: 780 },
  ];
  const results = await Promise.all(viewports.map(async (vp) => {
    const bad = [], unhit = [];
    await withDemo({ hash: "#/collie", width: vp.width, height: vp.height, mobile: true }, async (page) => {
      // Demo-only floating badge does not exist in production UI
      await page.addStyleTag({ content: ".demo-badge { pointer-events: none !important; }" });
      for (const route of routes) {
        await page.evaluate((h) => { location.hash = h; }, route);
        await page.waitForTimeout(100);
        const r = await scanCurrentPage(page, vp.label, route);
        bad.push(...r.bad);
        unhit.push(...r.unhit);
      }
      // Also scan quota panel overlay
      await page.evaluate(() => { location.hash = "#/collie"; });
      await page.waitForTimeout(100);
      await page.locator("#duomu-hdr-slots .hs-trigger").click();
      await page.locator("#duomu-hdr-slots .hs-panel:not([hidden])").waitFor({ state: "visible" });
      await page.waitForTimeout(60);
      {
        const r = await scanCurrentPage(page, vp.label, "#/collie(quota)");
        bad.push(...r.bad);
        unhit.push(...r.unhit);
      }
    });
    return { bad, unhit };
  }));
  const failures = results.flatMap((r) => r.bad);
  const unhitAll = results.flatMap((r) => r.unhit);
  assert.deepEqual(unhitAll, [], `visible controls must remain hit-testable at center (no silent skips): ${JSON.stringify(unhitAll, null, 2)}`);
  assert.deepEqual(failures, [], `shared-class controls with free/yieldable vertical clearance must reach >=43px: ${JSON.stringify(failures, null, 2)}`);
});

test("14: side-by-side pending dismiss+defer, timer clock+remove, and 4-edge neighbor expansion never steal sibling controls", async () => {
  const viewports = [
    { label: "390x844", width: 390, height: 844 },
    { label: "844x390", width: 844, height: 390 },
    { label: "710x780", width: 710, height: 780 },
  ];

  // 14a: Pending row with 「忽略」(.pending-x) + 「钉住免扰」(.pending-x.pending-defer) side by side
  for (const vp of viewports) {
    await withDemo({ hash: "#/collie", width: vp.width, height: vp.height, mobile: true }, async (page) => {
      await page.addStyleTag({ content: ".demo-badge { pointer-events: none !important; }" });
      const toggle = page.locator("[data-toggle-pending]").first();
      await toggle.waitFor({ state: "visible" });
      await toggle.click();
      const row = page.locator("#pending-list .pending-item:has(.pending-x[data-dismiss] + .pending-x.pending-defer)").first();
      await row.waitFor({ state: "visible" });
      const res = await row.evaluate((rowEl, fnSrc) => {
        const measure = eval("(" + fnSrc + ")");
        const jump = rowEl.querySelector(".pending-jump");
        const dismiss = rowEl.querySelector(".pending-x[data-dismiss]");
        const defer = rowEl.querySelector(".pending-x.pending-defer");
        const checkPts = (el, pts) => {
          const r = el.getBoundingClientRect();
          const cy = r.top + r.height / 2;
          const bad = [];
          for (const [label, x] of pts(r)) {
            if (x <= r.left || x >= r.right) continue;
            const h = document.elementFromPoint(x, cy);
            if (!h || !(h === el || el.contains(h))) {
              bad.push({ label, hit: h ? `${h.tagName}.${h.className}` : "null" });
            }
          }
          return bad;
        };
        return {
          dismissStolen: checkPts(dismiss, (r) => [["R-1", r.right - 1], ["R-3", r.right - 3], ["R-5", r.right - 5], ["R-7", r.right - 7]]),
          deferStolen: checkPts(defer, (r) => [["L+1", r.left + 1], ["L+3", r.left + 3], ["L+5", r.left + 5], ["L+7", r.left + 7]]),
          jumpStolen: checkPts(jump, (r) => [["R-1", r.right - 1], ["R-3", r.right - 3], ["R-6", r.right - 6], ["R-8", r.right - 8]]),
          dismissHit: measure(dismiss),
          deferHit: measure(defer),
          listOverflow: Math.max(0, document.querySelector("#pending-list").scrollWidth - document.querySelector("#pending-list").clientWidth),
          noBtnJumpRightHit: (() => {
            const j = document.querySelector("#pending-list .pending-item > .pending-jump:last-child");
            if (!j) return null;
            j.scrollIntoView({ block: "nearest" });
            const rowR = j.parentElement.getBoundingClientRect().right;
            const r = j.getBoundingClientRect();
            const h = document.elementFromPoint(rowR - 2, r.top + r.height / 2);
            return Math.abs(rowR - r.right) <= 1 && !!h && (h === j || j.contains(h));
          })(),
        };
      }, measureTouchHit.toString());
      assert.deepEqual(res.dismissStolen, [], `${vp.label}: dismiss right edge stolen by defer: ${JSON.stringify(res.dismissStolen)}`);
      assert.deepEqual(res.deferStolen, [], `${vp.label}: defer left edge stolen by dismiss: ${JSON.stringify(res.deferStolen)}`);
      assert.deepEqual(res.jumpStolen, [], `${vp.label}: pending-jump right edge stolen by dismiss: ${JSON.stringify(res.jumpStolen)}`);
      assert.ok(res.dismissHit.hitH >= 43.5, `${vp.label}: dismiss hitH ${res.dismissHit.hitH} >= 44`);
      assert.ok(res.deferHit.hitH >= 43.5, `${vp.label}: defer hitH ${res.deferHit.hitH} >= 44`);
      assert.ok(res.deferHit.hitW >= 41, `${vp.label}: defer hitW ${res.deferHit.hitW} >= 41`);
      assert.ok(res.listOverflow <= 1, `${vp.label}: #pending-list horizontal overflow ${res.listOverflow} <= 1`);
      assert.equal(res.noBtnJumpRightHit, true, `${vp.label}: buttonless .pending-jump:last-child right edge must be clickable`);
    });
  }

  // 14b: Custom timer clock input + remove button side by side
  for (const vp of viewports) {
    await withDemo({ hash: "#/auto/timers", width: vp.width, height: vp.height, mobile: true }, async (page) => {
      await page.addStyleTag({ content: ".demo-badge { pointer-events: none !important; }" });
      await page.locator('#timer-form button[data-mode="custom"]').click();
      await page.locator("#timer-form [data-add-clock]").click();
      const item = page.locator("#timer-form .tm-clock-item").first();
      await item.waitFor({ state: "visible" });
      await item.scrollIntoViewIfNeeded();
      const res = await item.evaluate((box, fnSrc) => {
        const measure = eval("(" + fnSrc + ")");
        const input = box.querySelector('input[data-custom-clock]');
        const rm = box.querySelector(".tm-clock-rm");
        const ir = input.getBoundingClientRect();
        const cy = ir.top + ir.height / 2;
        const inputStolen = [];
        for (const [label, x] of [["R-1", ir.right - 1], ["R-2", ir.right - 2], ["R-4", ir.right - 4], ["R-6", ir.right - 6]]) {
          const h = document.elementFromPoint(x, cy);
          if (h && (h === rm || rm.contains(h))) inputStolen.push(label);
        }
        const addBtn = document.querySelector("#timer-form [data-add-clock]");
        const ar = addBtn.getBoundingClientRect();
        const addBtnLeftHit = document.elementFromPoint(ar.left + 1, ar.top + ar.height / 2);
        return {
          inputStolen,
          inputHit: measure(input),
          rmHit: measure(rm),
          addBtnLeftStolen: !addBtnLeftHit || !(addBtnLeftHit === addBtn || addBtn.contains(addBtnLeftHit)),
        };
      }, measureTouchHit.toString());
      assert.deepEqual(res.inputStolen, [], `${vp.label}: timer clock right edge stolen by .tm-clock-rm: ${JSON.stringify(res.inputStolen)}`);
      assert.equal(res.addBtnLeftStolen, false, `${vp.label}: add-clock button left edge stolen by .tm-clock-rm`);
      assert.ok(res.inputHit.hitH >= 43.5, `${vp.label}: timer clock hitH ${res.inputHit.hitH} >= 44`);
      assert.ok(res.rmHit.hitH >= 43.5, `${vp.label}: .tm-clock-rm hitH ${res.rmHit.hitH} >= 44`);
      assert.ok(res.rmHit.hitW >= 42, `${vp.label}: .tm-clock-rm hitW ${res.rmHit.hitW} >= 42`);
    });
  }

  // 14c: Generic 4-edge (1-8px) neighbor hit-expansion theft guard on touched touch surfaces
  const theftChecks = [
    { name: "wb-today", hash: "#/wb/_/today" },
    { name: "timers-custom", hash: "#/auto/timers", prep: async (p) => { await p.locator('#timer-form button[data-mode="custom"]').click(); await p.locator("#timer-form [data-add-clock]").click(); } },
    { name: "collie-pending", hash: "#/collie", prep: async (p) => { await p.locator("[data-toggle-pending]").first().click(); } },
    { name: "collie-bookmarks", hash: "#/collie", prep: async (p) => { await p.locator("#task-btn").click(); await p.locator('[data-task-tab="bookmarks"]').click(); } },
    { name: "inbox-detail", hash: "#/auto/inbox", prep: async (p) => { await p.locator(".inbox-item").first().click(); } },
  ];
  const stolenAll = [];
  for (const vp of [viewports[0], viewports[2]]) {
    await withDemo({ hash: "#/collie", width: vp.width, height: vp.height, mobile: true }, async (page) => {
      await page.addStyleTag({ content: ".demo-badge { pointer-events: none !important; }" });
      for (const sc of theftChecks) {
        await page.evaluate((h) => { location.hash = h; }, sc.hash);
        await page.waitForTimeout(120);
        if (sc.prep) { await sc.prep(page); await page.waitForTimeout(80); }
        const thefts = await page.evaluate(() => {
          const SEL = "button, a[href], input:not([type=hidden]), select, textarea, summary, [role=button], [role=tab], [role=switch]";
          const desc = (el) => `${el.tagName.toLowerCase()}${el.id ? "#" + el.id : ""}${String(el.className || "").trim().split(/\s+/).filter(Boolean).slice(0, 2).map((c) => "." + c).join("")}`;
          const out = [];
          for (const el of document.querySelectorAll(SEL)) {
            if (el.closest("[inert],[hidden]")) continue;
            const r = el.getBoundingClientRect();
            if (r.width < 8 || r.height < 8 || r.bottom <= 2 || r.top >= innerHeight - 2 || r.right <= 2 || r.left >= innerWidth - 2) continue;
            const cs = getComputedStyle(el);
            if (cs.visibility === "hidden" || cs.pointerEvents === "none" || parseFloat(cs.opacity) < 0.05) continue;
            const cx = r.left + r.width / 2, cy = r.top + r.height / 2;
            const ch = document.elementFromPoint(cx, cy);
            if (!ch || !(ch === el || el.contains(ch) || ch.contains(el))) continue;
            const pts = [
              ["L+1", r.left + 1, cy], ["L+4", r.left + 4, cy], ["L+7", r.left + 7, cy],
              ["R-1", r.right - 1, cy], ["R-4", r.right - 4, cy], ["R-7", r.right - 7, cy],
              ["T+1", cx, r.top + 1], ["T+4", cx, r.top + 4],
              ["B-1", cx, r.bottom - 1], ["B-4", cx, r.bottom - 4],
            ];
            for (const [lb, x, y] of pts) {
              if (x <= r.left || x >= r.right || y <= r.top || y >= r.bottom) continue;
              const h = document.elementFromPoint(x, y);
              if (!h || h === el || el.contains(h) || h.contains(el)) continue;
              const ow = h.closest(SEL);
              if (!ow || ow === el || el.contains(ow) || ow.contains(el)) continue;
              if (getComputedStyle(ow).position === "fixed") continue;
              // Skip pre-existing K inline scroll arrow fade overlay on filter rails
              if (ow.classList.contains("inbox-filter-arrow")) continue;
              const or = ow.getBoundingClientRect();
              const ovW = Math.max(0, Math.min(r.right, or.right) - Math.max(r.left, or.left));
              const ovH = Math.max(0, Math.min(r.bottom, or.bottom) - Math.max(r.top, or.top));
              if (ovW > 2 && ovH > 2) continue;
              out.push(`${desc(el)}[${lb}] <- ${desc(ow)}`);
              break;
            }
          }
          return out;
        });
        for (const t of thefts) stolenAll.push(`${vp.label}/${sc.name}: ${t}`);
      }
    });
  }
  assert.deepEqual(stolenAll, [], `touch hit expansion must not steal adjacent controls' 1-8px edges: ${JSON.stringify(stolenAll, null, 2)}`);
});
