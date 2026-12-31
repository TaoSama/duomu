import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { readFileSync } from "node:fs";
import { demoDir, installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);
const demo = "http://collie-test.local/";

let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const { chromium } = require(playwright);
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await chromium.launch(options);
});
after(async () => { await browser?.close(); });

async function open(t, { width, height = 844, mobile = width <= 760, lang = "zh", theme = "light", text = "normal", patchDemo }, path) {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
    hasTouch: mobile,
    isMobile: mobile,
    locale: lang === "en" ? "en-US" : "zh-CN",
    colorScheme: theme,
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  t.after(() => context.close());
  const errors = [];
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context);
  if (patchDemo) {
    const body = patchDemo(readFileSync(`${demoDir}/demo.js`, "utf8"));
    await context.route("**/demo.js*", (route) => route.fulfill({ contentType: "application/javascript", body }));
  }
  await context.addInitScript(({ th, lg, tx }) => {
    if (sessionStorage.getItem("__fb_row_seeded__")) return;
    sessionStorage.setItem("__fb_row_seeded__", "1");
    localStorage.setItem("duomu.theme", JSON.stringify(th));
    localStorage.removeItem("duomu.skin");
    localStorage.setItem("duomu.lang", JSON.stringify(lg));
    if (tx && tx !== "normal") localStorage.setItem("duomu.text", JSON.stringify(tx));
    else localStorage.removeItem("duomu.text");
  }, { th: theme, lg: lang, tx: text });
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  page.on("pageerror", (err) => errors.push(err.message));
  await page.goto(demo + path, { waitUntil: "networkidle" });
  await page.locator("#router-failover-settings .fb-row").first().waitFor({ state: "visible" });
  if (process.env.DUOMU_TEST_CPU_RATE) {
    const cdp = await context.newCDPSession(page);
    await cdp.send("Emulation.setCPUThrottlingRate", { rate: Number(process.env.DUOMU_TEST_CPU_RATE) });
  }
  t.after(() => assert.deepEqual(errors, [], "page errors"));
  return page;
}

async function auditFailoverRows(page, { mobile, twoCol = mobile, fillCell = true, expectFoldableMinWidth = false, label, sectionSelector = "#router-failover-settings" }) {
  const result = await page.evaluate(({ isMobile, sel }) => {
    const section = document.querySelector(sel);
    const list = section.querySelector(".fb-list");
    const secR = section.getBoundingClientRect();
    const listR = list.getBoundingClientRect();
    const listStyle = getComputedStyle(list);
    const listInnerLeft = listR.left + (parseFloat(listStyle.borderLeftWidth) || 0);
    const listInnerRight = listR.right - (parseFloat(listStyle.borderRightWidth) || 0);
    const overflowX = Math.max(0, document.documentElement.scrollWidth - window.innerWidth);

    const rows = [...section.querySelectorAll(".fb-row")].map((row, rowIndex) => {
      row.scrollIntoView({ block: "center" });
      const rowR = row.getBoundingClientRect();
      const cells = [...row.querySelectorAll(".fb-cell")].map((cell) => {
        const cr = cell.getBoundingClientRect();
        const pick = cell.querySelector(".pick");
        const pr = pick.getBoundingClientRect();
        const pcs = getComputedStyle(pick);
        const pt = pick.querySelector(".pt");
        const ptr = pt ? pt.getBoundingClientRect() : null;
        const ptStyle = pt ? getComputedStyle(pt) : null;
        const pc = pick.querySelector(".pc");
        const pcr = pc ? pc.getBoundingClientRect() : null;
        const after = getComputedStyle(pick, "::after");
        let hitTop = pr.top, hitBottom = pr.bottom, hitLeft = pr.left, hitRight = pr.right;
        if (after.content && after.content !== "none") {
          const bt = parseFloat(pcs.borderTopWidth) || 0;
          const bb = parseFloat(pcs.borderBottomWidth) || 0;
          const bl = parseFloat(pcs.borderLeftWidth) || 0;
          const br = parseFloat(pcs.borderRightWidth) || 0;
          hitTop = pr.top + bt + (parseFloat(after.top) || 0);
          hitBottom = pr.bottom - bb - (parseFloat(after.bottom) || 0);
          hitLeft = pr.left + bl + (parseFloat(after.left) || 0);
          hitRight = pr.right - br - (parseFloat(after.right) || 0);
        }
        const chevronHit = pcr
          ? document.elementFromPoint(pcr.left + pcr.width / 2, pcr.top + pcr.height / 2)
          : null;
        return {
          field: cell.querySelector("select")?.dataset.slotField || "",
          text: pick.textContent.trim(),
          cell: { l: cr.left, r: cr.right, t: cr.top, b: cr.bottom, w: cr.width },
          pick: { l: pr.left, r: pr.right, t: pr.top, b: pr.bottom, w: pr.width, h: pr.height },
          hit: { l: hitLeft, r: hitRight, t: hitTop, b: hitBottom, h: hitBottom - hitTop },
          pt: ptr ? {
            r: ptr.right,
            overflow: ptStyle.overflow,
            textOverflow: ptStyle.textOverflow,
            whiteSpace: ptStyle.whiteSpace,
          } : null,
          pc: pcr ? {
            l: pcr.left,
            r: pcr.right,
            w: pcr.width,
            visible: !!(chevronHit && (chevronHit === pick || pick.contains(chevronHit))),
          } : null,
        };
      });
      const hitOverlaps = [];
      if (isMobile) {
        const boxes = cells.map((c) => ({ name: c.field, ...c.hit }));
        for (let i = 0; i < boxes.length; i++) {
          for (let j = i + 1; j < boxes.length; j++) {
            const a = boxes[i], b = boxes[j];
            const ox = Math.min(a.r, b.r) - Math.max(a.l, b.l);
            const oy = Math.min(a.b, b.b) - Math.max(a.t, b.t);
            if (ox > 0.5 && oy > 0.5) hitOverlaps.push({ a: a.name, b: b.name, ox, oy });
          }
        }
      }
      return {
        rowIndex,
        disabled: row.classList.contains("off"),
        statusText: row.querySelector("[data-slot-status]")?.textContent.trim() || "",
        rowR: { l: rowR.left, r: rowR.right, w: rowR.width },
        cells,
        hitOverlaps,
      };
    });

    return {
      overflowX,
      secR: { l: secR.left, r: secR.right },
      listInner: { l: listInnerLeft, r: listInnerRight },
      rows,
    };
  }, { isMobile: mobile, sel: sectionSelector });

  assert.equal(result.overflowX, 0, `${label}: zero horizontal page overflow`);
  assert.ok(result.rows.length >= 2, `${label}: expected >= 2 failover rows`);

  for (const row of result.rows) {
    assert.equal(row.cells.length, 5, `${label}/#${row.rowIndex + 1}: expected 5 picker cells`);
    assert.deepEqual(row.hitOverlaps, [], `${label}/#${row.rowIndex + 1}: touch hit areas must not overlap`);
    for (const c of row.cells) {
      assert.ok(c.pick.l >= c.cell.l - 0.5 && c.pick.r <= c.cell.r + 0.5,
        `${label}/#${row.rowIndex + 1}/${c.field}: pick [${c.pick.l.toFixed(1)}, ${c.pick.r.toFixed(1)}] must fit inside cell [${c.cell.l.toFixed(1)}, ${c.cell.r.toFixed(1)}]`);
      if (fillCell) {
        assert.ok(Math.abs(c.pick.w - c.cell.w) <= 1,
          `${label}/#${row.rowIndex + 1}/${c.field}: pick width ${c.pick.w.toFixed(1)} should fill cell width ${c.cell.w.toFixed(1)}`);
      }
      if (expectFoldableMinWidth) {
        assert.ok(Math.abs(c.pick.l - c.cell.l) <= 1,
          `${label}/#${row.rowIndex + 1}/${c.field}: foldable pick should stay start-aligned with cell`);
        assert.ok(Math.abs(c.pick.w - 148) <= 1,
          `${label}/#${row.rowIndex + 1}/${c.field}: foldable pick width should keep main 148px baseline (got ${c.pick.w.toFixed(1)}, cell ${c.cell.w.toFixed(1)})`);
      }
      assert.ok(c.pick.l >= result.listInner.l - 0.5 && c.pick.r <= result.listInner.r + 0.5,
        `${label}/#${row.rowIndex + 1}/${c.field}: pick right ${c.pick.r.toFixed(1)} must stay inside card list right ${result.listInner.r.toFixed(1)}`);
      assert.ok(c.pick.r <= result.secR.r + 0.5,
        `${label}/#${row.rowIndex + 1}/${c.field}: pick must stay inside section card`);
      assert.equal(Math.round(c.pick.h), 32,
        `${label}/#${row.rowIndex + 1}/${c.field}: visible height stays 32px (got ${c.pick.h})`);
      assert.ok(c.pc && c.pc.w >= 12 && c.pc.l >= c.pick.l && c.pc.r <= c.pick.r + 0.5,
        `${label}/#${row.rowIndex + 1}/${c.field}: chevron must stay inside pick box`);
      assert.equal(c.pc.visible, true,
        `${label}/#${row.rowIndex + 1}/${c.field}: chevron must not be covered by sibling control`);
      assert.ok(c.pt && c.pt.textOverflow === "ellipsis" && c.pt.overflow === "hidden" && c.pt.whiteSpace === "nowrap",
        `${label}/#${row.rowIndex + 1}/${c.field}: label must truncate with ellipsis inside box`);
      assert.ok(c.pt.r <= c.pc.l + 0.5,
        `${label}/#${row.rowIndex + 1}/${c.field}: label text must not collide with chevron`);
      if (mobile) {
        assert.ok(c.hit.h >= 43.5, `${label}/#${row.rowIndex + 1}/${c.field}: mobile touch hit height >= 44px (got ${c.hit.h.toFixed(1)})`);
      }
    }

    const [kind, alias, model, machine, retry] = row.cells;
    if (twoCol) {
      assert.ok(Math.abs(kind.pick.t - alias.pick.t) <= 1, `${label}/#${row.rowIndex + 1}: Agent & Alias stay on row 1 (2 columns)`);
      assert.ok(Math.abs(model.pick.t - machine.pick.t) <= 1, `${label}/#${row.rowIndex + 1}: Model & Machine stay on row 2 (2 columns)`);
      assert.ok(model.pick.t > kind.pick.b + 4, `${label}/#${row.rowIndex + 1}: second pair sits below first pair`);
      assert.ok(retry.pick.t > model.pick.b + 4, `${label}/#${row.rowIndex + 1}: Retry sits below second pair`);
      assert.ok(kind.pick.r <= alias.pick.l - 6, `${label}/#${row.rowIndex + 1}: Agent right ${kind.pick.r.toFixed(1)} must not overlap Alias left ${alias.pick.l.toFixed(1)}`);
      assert.ok(model.pick.r <= machine.pick.l - 6, `${label}/#${row.rowIndex + 1}: Model right ${model.pick.r.toFixed(1)} must not overlap Machine left ${machine.pick.l.toFixed(1)}`);
    } else {
      assert.ok(Math.abs(kind.pick.t - retry.pick.t) <= 1, `${label}/#${row.rowIndex + 1}: desktop stays single-row 5-picker table`);
      for (let i = 0; i < 4; i++) {
        assert.ok(row.cells[i].pick.r <= row.cells[i + 1].pick.l - 4,
          `${label}/#${row.rowIndex + 1}: desktop pickers keep horizontal separation`);
      }
    }
  }
  return result;
}

for (const width of [1440, 390]) {
  test(`open backup picker follows language changes at ${width}px`, async (t) => {
    const page = await open(t, { width }, "?failover=normal#/settings/duomu");
    const menu = page.locator("#pick-pop");
    for (const section of ["router", "dispatch"]) {
      for (const [field, zh, en] of [["retry", "同通道重试", "Retries"], ["machine", "电脑", "Computer"]]) {
        const button = page.locator(`#${section}-failover-settings .fb-row [data-slot-field="${field}"] + button.pick`).first();
        await button.evaluate((el) => el.scrollIntoView({ block: "center" }));
        await page.evaluate(() => new Promise(requestAnimationFrame));
        await button.click();
        await menu.waitFor({ state: "visible" });
        const title = menu.locator(".ph").first();
        assert.equal(await title.textContent(), zh);
        for (const [lang, expected] of [["en", en], ["zh", zh]]) {
          await page.evaluate((next) => globalThis.DuomuI18n.setLang(next), lang);
          assert.equal(await menu.isVisible(), true);
          assert.equal(await title.textContent(), expected, `${section} ${field} ${lang}`);
        }
        await page.keyboard.press("Escape");
        await menu.waitFor({ state: "hidden" });
      }
    }
  });
}

for (const width of [1440, 390]) {
  test("open failover pickers still save after switching language at " + width + "px", async (t) => {
    const page = await open(t, { width, height: width === 390 ? 844 : 900 }, "?failover=normal#/settings/duomu");
    const menu = page.locator("#pick-pop");
    const saved = () => page.evaluate(async () => (await (await fetch("/api/super/settings")).json()).settings);
    const before = await saved();
    const position = () => menu.evaluate((el) => {
      const { x, y } = el.getBoundingClientRect();
      return [x, y, el.scrollTop, document.querySelector("#duomu-settings-body").scrollTop, history.state.duomuIdx];
    });
    for (const [section, primaryName] of [["router", "failover_primary_retry"], ["dispatch", "dispatch_failover_primary_retry"]]) {
      const rows = "#" + section + "-failover-settings .fb-row";
      for (const selector of [
        rows + ':nth-child(1) [data-slot-field="retry"]',
        rows + ':nth-child(2) [data-slot-field="retry"]',
        'select[name="' + primaryName + '"]',
      ]) {
        const button = page.locator(selector + " + button.pick");
        const select = page.locator(selector);
        const prior = await select.inputValue();
        await button.evaluate((el) => el.scrollIntoView({ block: "center" }));
        await page.evaluate(() => new Promise(requestAnimationFrame));
        await button.click();
        await menu.evaluate((el) => Promise.all(el.getAnimations().map((animation) => animation.finished)));
        assert.equal(await menu.locator(".ph").textContent(), "同通道重试");
        const chosen = await menu.locator(".po.on").getAttribute("data-i");
        const initialPosition = await position();
        await page.evaluate(() => globalThis.DuomuI18n.setLang("en"));
        assert.equal(await menu.isVisible(), true, selector);
        assert.deepEqual(await position(), initialPosition, selector);
        assert.equal(await select.inputValue(), prior);
        assert.equal(await menu.locator(".po.on").getAttribute("data-i"), chosen);
        const title = await menu.locator(".ph").textContent();
        const labels = (await menu.getByRole("option").allTextContents()).map((label) => label.trim());
        const choice = menu.getByRole("option", { name: /^3(?: 次)?$/ });
        if (width === 390) await choice.tap();
        else await choice.click();
        assert.equal(await select.inputValue(), "3", selector + " lost selection");
        assert.equal(title, "Retries");
        assert.ok(labels.includes("Unlimited"), "menu options follow the language");
        await page.evaluate(() => globalThis.DuomuI18n.setLang("zh"));
      }
    }
    const save = page.locator("#settings-form .set-actions").getByRole("button", { name: /^(保存|仅保存)$/ });
    await save.click();
    await page.getByText(/^已保存/).first().waitFor();
    const after = await saved();
    for (const key of ["router_failover", "dispatch_failover"]) {
      assert.equal(after[key].primary_same_alias_retries, 3);
      assert.deepEqual(after[key].chain.map(({ id, same_alias_max_retries }) => [id, same_alias_max_retries]),
        before[key].chain.map(({ id, same_alias_max_retries }, i) => [id, i < 2 ? 3 : same_alias_max_retries]));
    }
  });
}

test("language refresh preserves picker history and closes a removed failover row", async (t) => {
  const page = await open(t, { width: 390 }, "?failover=normal#/settings/duomu");
  const row = page.locator("#router-failover-settings .fb-row").first();
  const button = row.locator('[data-slot-field="retry"] + button.pick');
  const menu = page.locator("#pick-pop");
  await button.tap();
  await page.evaluate(() => globalThis.DuomuI18n.setLang("en"));
  await page.goBack();
  await menu.waitFor({ state: "hidden" });
  assert.equal(await button.getAttribute("aria-expanded"), "false");
  await page.goForward();
  await menu.waitFor({ state: "visible" });
  assert.equal(await menu.locator(".ph").textContent(), "Retries");
  await row.evaluate((el) => {
    el.remove();
    globalThis.DuomuI18n.setLang("zh");
  });
  await menu.waitFor({ state: "hidden" });
});

test("first user scroll after the language redraw closes the failover picker", async (t) => {
  const page = await open(t, { width: 1440, height: 900 }, "?failover=normal#/settings/duomu");
  const button = page.locator('#dispatch-failover-settings [data-slot-field="retry"] + button.pick').first();
  const menu = page.locator("#pick-pop");
  await button.evaluate((el) => el.scrollIntoView({ block: "center" }));
  await page.evaluate(() => new Promise(requestAnimationFrame));
  await button.click();
  await page.evaluate(async () => {
    globalThis.DuomuI18n.setLang("en");
    await new Promise(requestAnimationFrame);
  });
  assert.equal(await menu.isVisible(), true);
  await page.locator("#duomu-settings-body").hover({ position: { x: 30, y: 100 } });
  await page.mouse.wheel(0, -120);
  await menu.waitFor({ state: "hidden" });
});

test("failover backup rows keep non-overlapping 2-column pickers inside card across 360-430px mobile, 600/720px foldables, and desktop", async (t) => {
  for (const width of [360, 375, 390, 412, 430]) {
    const page = await open(t, { width, mobile: true, lang: "zh" }, "?failover=normal#/settings/duomu");
    await auditFailoverRows(page, { mobile: true, fillCell: true, label: `zh-${width}` });
  }
  for (const width of [600, 720]) {
    const page = await open(t, { width, mobile: true, lang: "zh" }, "?failover=normal#/settings/duomu");
    await auditFailoverRows(page, { mobile: true, fillCell: false, expectFoldableMinWidth: true, label: `zh-foldable-${width}` });
  }
  const desk = await open(t, { width: 1440, height: 900, mobile: false, lang: "zh" }, "?failover=normal#/settings/duomu");
  await auditFailoverRows(desk, { mobile: false, fillCell: true, label: "zh-desktop-1440" });
});

test("failover backup rows hold for English, larger font scale, longest real options, unchecked, healthy, and error states", async (t) => {
  for (const { width, lang } of [{ width: 360, lang: "zh" }, { width: 360, lang: "en" }, { width: 412, lang: "en" }]) {
    const page = await open(t, { width, mobile: true, lang, text: "large" }, "?failover=active#/settings/duomu");
    // Simulate system font size bumped up one notch (~+15%).
    await page.addStyleTag({
      content: ":root { --fs-small: 14px; --fs-meta: 15px; --fs-body: 16px; }",
    });
    // Populate realistic long option names, toggle row #3 unchecked, and run probe for healthy/error badges.
    await page.evaluate(() => {
      const rows = [...document.querySelectorAll("#router-failover-settings .fb-row")];
      const setVal = (row, field, value, label) => {
        const sel = row.querySelector(`[data-slot-field="${field}"]`);
        let opt = [...sel.options].find((o) => o.value === value);
        if (!opt) {
          opt = document.createElement("option");
          opt.value = value;
          opt.textContent = label || value;
          sel.append(opt);
        }
        sel.value = value;
        sel.dispatchEvent(new Event("change", { bubbles: true }));
      };
      if (rows[0]) {
        setVal(rows[0], "kind", "antigravity", "Antigravity");
        setVal(rows[0], "machine", "macbook-pro-16-m4-max-workstation", "macbook-pro-16-m4-max-workstation");
        setVal(rows[0], "retry", "-1");
      }
      if (rows[1]) {
        setVal(rows[1], "kind", "antigravity", "Antigravity");
        setVal(rows[1], "machine", "macpro", "macpro");
        setVal(rows[1], "retry", "0");
      }
      if (rows[2]) {
        const cb = rows[2].querySelector('[data-slot-field="enabled"]');
        if (cb.checked) cb.click();
      }
    });
    // Wait for async refreshSlotAliases to settle before setting long alias labels and probing.
    await page.waitForTimeout(150);
    await page.evaluate(() => {
      const rows = [...document.querySelectorAll("#router-failover-settings .fb-row")];
      const setAlias = (row, value) => {
        const sel = row.querySelector('[data-slot-field="alias"]');
        let opt = [...sel.options].find((o) => o.value === value);
        if (!opt) {
          opt = document.createElement("option");
          opt.value = value;
          opt.textContent = value;
          sel.append(opt);
        }
        sel.value = value;
        sel.dispatchEvent(new Event("change", { bubbles: true }));
      };
      if (rows[0]) setAlias(rows[0], "antigravity-production-long-pool-alias");
      if (rows[1]) setAlias(rows[1], "agyo");
    });
    await page.waitForTimeout(150);
    // Trigger probe check and inject both healthy (#1) and error (#2) states.
    await page.evaluate(() => {
      const origFetch = window.fetch;
      window.fetch = async (url, init) => {
        if (String(url).includes("/api/super/router/fallback/probe")) {
          const body = JSON.parse(init?.body || "{}");
          const chain = (body.settings?.router_failover?.chain || []).map((slot, idx) => ({
            id: slot.id,
            status: idx === 0 ? "healthy" : idx === 1 ? "error" : "disabled",
            suggest_pool: idx === 1,
          }));
          return new Response(JSON.stringify({ primary: { status: "healthy" }, chain }), {
            status: 200,
            headers: { "Content-Type": "application/json" },
          });
        }
        return origFetch(url, init);
      };
      document.querySelector('#router-failover-settings [data-slot-action="check"]').click();
    });
    await page.locator("#router-failover-settings .fb-row:nth-child(1) .pill.ok").waitFor({ state: "visible" });
    await page.locator("#router-failover-settings .fb-row:nth-child(2) .pill.bad").waitFor({ state: "visible" });
    await page.locator("#router-failover-settings .fb-row:nth-child(3).off").waitFor({ state: "visible" });
    await auditFailoverRows(page, { mobile: true, label: `${lang}-large-${width}-states` });
  }
});

test("dispatch failover settings matches router failover row layout and keeps headers/options single-line without truncation across 344/360/390/768/1440 in ZH/EN", async (t) => {
  for (const { width, mobile, twoCol, fillCell, expectFoldableMinWidth, lang } of [
    { width: 344, mobile: true, fillCell: true, expectFoldableMinWidth: false, lang: "zh" },
    { width: 360, mobile: true, fillCell: true, expectFoldableMinWidth: false, lang: "zh" },
    { width: 360, mobile: true, fillCell: true, expectFoldableMinWidth: false, lang: "en" },
    { width: 390, mobile: true, fillCell: true, expectFoldableMinWidth: false, lang: "zh" },
    { width: 390, mobile: true, fillCell: true, expectFoldableMinWidth: false, lang: "en" },
    { width: 600, mobile: true, fillCell: false, expectFoldableMinWidth: true, lang: "zh" },
    { width: 768, mobile: false, twoCol: true, fillCell: true, expectFoldableMinWidth: false, lang: "zh" },
    { width: 768, mobile: false, twoCol: true, fillCell: true, expectFoldableMinWidth: false, lang: "en" },
    { width: 1440, mobile: false, fillCell: true, expectFoldableMinWidth: false, lang: "zh" },
    { width: 1440, mobile: false, fillCell: true, expectFoldableMinWidth: false, lang: "en" },
  ]) {
    const page = await open(t, { width, height: 900, mobile, lang }, "?failover=normal#/settings/duomu");
    await page.locator("#dispatch-failover-settings .fb-row").first().waitFor({ state: "visible" });
    // Select the longest retry option ("Unlimited" / "不限次数") on row #1 to verify zero clipping!
    await page.evaluate(() => {
      const sel = document.querySelector('#dispatch-failover-settings .fb-row [data-slot-field="retry"]');
      if (sel && [...sel.options].some((o) => o.value === "-1")) {
        sel.value = "-1";
        sel.dispatchEvent(new Event("change", { bubbles: true }));
      }
    });
    await auditFailoverRows(page, {
      mobile,
      twoCol: mobile || Boolean(twoCol),
      fillCell,
      expectFoldableMinWidth,
      label: `dispatch-${lang}-${width}`,
      sectionSelector: "#dispatch-failover-settings",
    });
    const textAudit = await page.evaluate(() => {
      const sec = document.querySelector("#dispatch-failover-settings");
      const head = sec.querySelector(".fb-list-head");
      const headVisible = head && getComputedStyle(head).display !== "none";
      const headers = headVisible ? [...head.querySelectorAll(":scope > span")].map((sp) => {
        const r = sp.getBoundingClientRect();
        const lh = parseFloat(getComputedStyle(sp).lineHeight) || 18;
        return { text: sp.textContent.trim(), singleLine: r.height <= lh * 1.45, clipped: sp.scrollWidth > sp.clientWidth + 1 };
      }) : [];
      const policyKey = sec.querySelector(".fb-policy .set-row-key");
      const pkRect = policyKey?.getBoundingClientRect();
      const pkLH = policyKey ? (parseFloat(getComputedStyle(policyKey).lineHeight) || 20) : 20;
      const policyPt = sec.querySelector(".fb-policy .pick .pt");
      const rowPts = [...sec.querySelectorAll(".fb-row .fb-cell")].map((cell) => {
        const field = cell.querySelector("select")?.dataset.slotField || "";
        const pt = cell.querySelector(".pick .pt");
        return {
          field,
          text: pt?.textContent?.trim() || "",
          sw: pt ? Math.ceil(pt.scrollWidth) : 0,
          cw: pt ? Math.floor(pt.clientWidth) : 0,
          clipped: pt ? pt.scrollWidth > pt.clientWidth + 1 : false,
        };
      });
      return {
        hasAutoRestore: !!sec.querySelector('[name="dispatch_failover_auto_restore"]'),
        hasNativeSelect: !!sec.querySelector("select[data-native]"),
        hasBaseCooldown: !!sec.querySelector('[name="dispatch_failover_base_cooldown"]'),
        headers,
        policyKeyText: policyKey?.textContent?.trim() || "",
        policyKeySingleLine: !policyKey || pkRect.height <= pkLH * 1.45,
        policyKeyCovered: !!policyKey && (() => {
          const r = policyKey.getBoundingClientRect(), p = sec.querySelector(".fb-policy .pick").getBoundingClientRect();
          const text = document.createRange();
          text.selectNodeContents(policyKey);
          return p.left < text.getBoundingClientRect().right && p.top < r.bottom && p.bottom > r.top;
        })(),
        policyPtText: policyPt?.textContent?.trim() || "",
        policyPtClipped: policyPt ? policyPt.scrollWidth > policyPt.clientWidth + 1 : false,
        rowPts,
      };
    });
    assert.equal(textAudit.hasAutoRestore, false, `dispatch-${lang}-${width}: must omit auto_restore`);
    assert.equal(textAudit.hasNativeSelect, false, `dispatch-${lang}-${width}: must use .pick`);
    assert.equal(textAudit.hasBaseCooldown, true, `dispatch-${lang}-${width}: must keep base cooldown`);
    assert.equal(textAudit.policyKeyText, lang === "en" ? "No reset time" : "报错没写恢复时间时", `dispatch-${lang}-${width}: P2 policy label`);
    assert.equal(textAudit.policyKeySingleLine, true, `dispatch-${lang}-${width}: policy label must stay single-line`);
    assert.equal(textAudit.policyKeyCovered, false, `dispatch-${lang}-${width}: the picker must not cover its label`);
    assert.equal(textAudit.policyPtClipped, false, `dispatch-${lang}-${width}: policy option "${textAudit.policyPtText}" must not truncate`);
    for (const h of textAudit.headers) {
      assert.equal(h.singleLine, true, `dispatch-${lang}-${width}: header "${h.text}" must stay single-line`);
      assert.equal(h.clipped, false, `dispatch-${lang}-${width}: header "${h.text}" must not clip`);
    }
    // Verify every cell picker (Agent, Alias, Machine, Retries) on BOTH dispatch
    // and router failover sections has zero text clipping at desktop 1440 (R3 P2).
    for (const cell of textAudit.rowPts) {
      assert.equal(cell.clipped, false, `dispatch-${lang}-${width}: ${cell.field} "${cell.text}" must not truncate (sw=${cell.sw} cw=${cell.cw})`);
    }
    if (width >= 768) {
      const routerClipped = await page.evaluate(() => {
        const sec = document.querySelector("#router-failover-settings");
        const sel = sec?.querySelector('.fb-row [data-slot-field="retry"]');
        if (sel && [...sel.options].some((o) => o.value === "-1")) {
          sel.value = "-1";
          sel.dispatchEvent(new Event("change", { bubbles: true }));
        }
        return [...(sec?.querySelectorAll(".fb-row .pick .pt") || [])]
          .filter((pt) => pt.clientWidth > 0 && pt.scrollWidth > pt.clientWidth + 1)
          .map((pt) => ({ text: pt.textContent.trim(), sw: Math.ceil(pt.scrollWidth), cw: Math.floor(pt.clientWidth) }));
      });
      assert.deepEqual(routerClipped, [], `router-${lang}-${width}: no row picker text may clip`);
    }
  }
});

test("a backup row without an alias picks a model like its default channel; an alias shows its own", async (t) => {
  const page = await open(t, { width: 1440, height: 900 }, "?failover=normal#/settings/duomu");
  const menu = page.locator("#pick-pop");
  const field = (name, n = 1) => page.locator(`#dispatch-failover-settings .fb-row:nth-child(${n}) [data-slot-field="${name}"]`);
  const openMenu = async (select) => {
    const button = select.locator("xpath=following-sibling::button[1]");
    await button.evaluate((el) => el.scrollIntoView({ block: "center" }));
    await page.evaluate(() => new Promise(requestAnimationFrame));
    await button.click();
    await menu.waitFor({ state: "visible" });
  };
  const choose = async (select, value) => {
    await openMenu(select);
    const index = await select.evaluate((el, v) => [...el.options].findIndex((o) => o.value === v), value);
    await menu.locator(`.po[data-i="${index}"]`).click();
    await menu.waitFor({ state: "hidden" });
  };
  const options = (select) => select.evaluate((el) => [...el.options].map((o) => [o.value, o.textContent, o.dataset.sub]));
  const has = (select, value) => select.locator(`option[value="${value}"]`).waitFor({ state: "attached" });
  const saveAndRead = async () => {
    await page.getByText(/^已保存/).last().waitFor({ state: "hidden" }); // the last save's notice
    await page.locator("#settings-form .set-actions").getByRole("button", { name: /^(保存|仅保存)$/ }).click();
    await page.getByText(/^已保存/).last().waitFor();
    return page.evaluate(async () => (await (await fetch("/api/super/settings")).json()).settings);
  };
  const before = await page.evaluate(async () => (await (await fetch("/api/super/settings")).json()).settings);

  // An alias: its own model, not to be changed.
  const model = field("model");
  await page.waitForFunction(() => document.querySelector('#dispatch-failover-settings [data-slot-field="model"]').selectedOptions[0].dataset.sub === "fable[1m]");
  assert.equal(await model.isDisabled(), true);

  // No alias: the choices of the default channel with the same agent and computer.
  await choose(field("alias"), "");
  await has(model, "opus");
  assert.equal(await model.isDisabled(), false);
  await choose(page.locator('select[name="worker_alias"]'), "");
  await choose(page.locator('select[name="worker_kind"]'), "claude");
  const main = page.locator('select[name="worker_model"]');
  await has(main, "opus");
  assert.deepEqual(await options(model), await options(main));
  await choose(model, "opus");

  // A name not on the list, typed in place of the picker.
  const second = field("model", 2);
  await choose(field("alias", 2), "");
  await has(second, "gpt-6.1-mini");
  await choose(second, "__custom");
  await page.locator("#dispatch-failover-settings .pick-input").fill("my-model");
  await page.keyboard.press("Enter");
  assert.equal(await second.inputValue(), "my-model");

  let chain = (await saveAndRead()).dispatch_failover.chain;
  assert.deepEqual(chain.map((s) => [s.id, s.alias, s.model]), [["dfb_1", "", "opus"], ["dfb_2", "", "my-model"], ["dfb_3", "agp", undefined]]);
  assert.deepEqual(chain[2], before.dispatch_failover.chain[2], "an untouched row is saved as it was");

  // Switching languages redraws the form and keeps an unsaved model.
  await choose(model, "haiku");
  await page.evaluate(() => globalThis.DuomuI18n.setLang("en"));
  await has(model, "opus");
  assert.equal(await model.inputValue(), "haiku");
  await page.evaluate(() => globalThis.DuomuI18n.setLang("zh"));
  await has(model, "opus");

  // Another agent has other models; another computer keeps the chosen one.
  await choose(field("kind"), "codex");
  await has(model, "gpt-6.1-sol");
  assert.equal(await model.inputValue(), "");
  assert.equal(await model.locator('option[value="opus"]').count(), 0);
  await choose(model, "gpt-6.1-sol");
  await choose(field("machine"), "macbook");
  await has(field("alias"), "cx");
  await has(model, "gpt-6.1-sol");
  assert.equal(await model.inputValue(), "gpt-6.1-sol");
  // Picking an alias drops the model again.
  await choose(field("alias"), "cx");
  await page.waitForFunction(() => document.querySelector('#dispatch-failover-settings [data-slot-field="model"]').disabled);
  chain = (await saveAndRead()).dispatch_failover.chain;
  assert.deepEqual([chain[0].kind, chain[0].alias, chain[0].machine, chain[0].model], ["codex", "cx", "macbook", undefined]);
});

test("a backup row keeps its hidden effort only with the model it was saved for", async (t) => {
  const page = await open(t, { width: 1440, height: 900 }, "?failover=normal#/settings/duomu");
  const result = await page.evaluate(async () => {
    const load = async () => (await (await fetch("/api/super/settings")).json()).settings;
    const settings = await load();
    settings.dispatch_failover.chain = [{ id: "dfb_1", enabled: true, kind: "claude", alias: "", model: "opus", effort: "high", account_mode: "single" }];
    const res = await fetch("/api/super/settings", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ settings }) });
    return [res.ok, (await load()).dispatch_failover.chain[0].effort];
  });
  assert.deepEqual(result, [true, "high"]);
  await page.evaluate(() => { location.hash = "#/chat"; });
  await page.locator("#dispatch-failover-settings").waitFor({ state: "detached" });
  await page.evaluate(() => { location.hash = "#/settings/duomu"; });
  const model = page.locator('#dispatch-failover-settings [data-slot-field="model"]');
  await model.locator('option[value="haiku"]').waitFor({ state: "attached" });
  const effortAfter = async (value) => {
    await model.evaluate((el, v) => { el.value = v; el.dispatchEvent(new Event("change", { bubbles: true })); }, value);
    const sent = page.evaluate(() => new Promise((resolve) => {
      const real = window.fetch;
      window.fetch = (url, init) => {
        if (String(url).includes("/api/super/dispatch/fallback/probe")) { window.fetch = real; resolve(JSON.parse(init.body).settings.dispatch_failover.chain[0]); }
        return real(url, init);
      };
    }));
    await page.locator('#dispatch-failover-settings [data-slot-action="check"]').click();
    const slot = await sent;
    return [slot.model, slot.effort];
  };
  assert.deepEqual(await effortAfter("opus"), ["opus", "high"], "an unchanged row is as saved");
  assert.deepEqual(await effortAfter("haiku"), ["haiku", undefined]);
  assert.deepEqual(await effortAfter(""), [undefined, undefined]);
});

for (const [lang, width, want] of [["zh", 344, "模型不可用"], ["en", 344, "Model unavailable"], ["en", 1440, "Model unavailable"]]) {
  test(`a check says the model is unavailable without making the row taller (${lang}, ${width}px)`, async (t) => {
    const patchDemo = (source) => {
      const answer = 'id: slot.id, status: slot.enabled ? "healthy" : "disabled",';
      assert.ok(source.includes(answer));
      return source.replace(answer, `id: slot.id, ...(window.badModel ? { status: "error", reason: "模型不可用", reason_code: "model_unavailable" } : { status: "healthy" }),`);
    };
    const page = await open(t, { width, height: 844, lang, patchDemo }, "?failover=normal#/settings/duomu");
    const row = page.locator("#dispatch-failover-settings .fb-row").first(), pill = row.locator("[data-slot-status] .pill");
    const check = async (tone) => {
      await page.locator('#dispatch-failover-settings [data-slot-action="check"]').click();
      await row.locator(`[data-slot-status] .pill.${tone}`).waitFor();
      return (await row.boundingBox()).height;
    };
    const healthy = await check("ok");
    await page.evaluate(() => { window.badModel = true; });
    const failed = await check("bad");
    assert.equal(await pill.textContent(), want);
    assert.ok(failed <= healthy, `${failed} > ${healthy}`);
  });
}

test("a failed model list is asked for again from the backup row's menu", async (t) => {
  // One computer's lists fail until the page is told otherwise.
  const patchDemo = (source) => {
    const answer = 'if (p === "/api/models") return';
    assert.ok(source.includes(answer));
    return source.replace(answer, `if (p === "/api/models" && q.get("machine") === "macbook" && !window.modelsBack) return json({ error: "down" }, 502);\n    ${answer}`);
  };
  const page = await open(t, { width: 1440, height: 900, patchDemo }, "?failover=normal#/settings/duomu");
  const row = page.locator("#dispatch-failover-settings .fb-row").first();
  const set = (name, value) => row.locator(`[data-slot-field="${name}"]`).evaluate((el, v) => { el.value = v; el.dispatchEvent(new Event("change", { bubbles: true })); }, value);
  await set("alias", "");
  await set("machine", "macbook");
  const model = row.locator('[data-slot-field="model"]');
  const retryOffered = (want) => page.waitForFunction((offered) =>
    !!document.querySelector('#dispatch-failover-settings [data-slot-field="model"]')._modelRetry === offered, want);
  await retryOffered(true);
  const button = row.locator('[data-slot-field="model"] + button.pick');
  await button.evaluate((el) => el.scrollIntoView({ block: "center" }));
  await page.evaluate(() => new Promise(requestAnimationFrame));
  await button.click();
  await page.evaluate(() => { window.modelsBack = true; });
  await page.locator("#pick-pop [data-model-retry]").click();
  await retryOffered(false);
  assert.equal(await model.locator('option[value="opus"]').count(), 1);
});
