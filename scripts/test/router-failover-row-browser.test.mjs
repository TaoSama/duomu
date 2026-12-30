import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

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

async function open(t, { width, height = 844, mobile = width <= 760, lang = "zh", theme = "light", text = "normal" }, path) {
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
  t.after(() => assert.deepEqual(errors, [], "page errors"));
  return page;
}

async function auditFailoverRows(page, { mobile, fillCell = true, expectFoldableMinWidth = false, label }) {
  const result = await page.evaluate(({ isMobile }) => {
    const section = document.querySelector("#router-failover-settings");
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
  }, { isMobile: mobile });

  assert.equal(result.overflowX, 0, `${label}: zero horizontal page overflow`);
  assert.ok(result.rows.length >= 2, `${label}: expected >= 2 failover rows`);

  for (const row of result.rows) {
    assert.equal(row.cells.length, 4, `${label}/#${row.rowIndex + 1}: expected 4 picker cells`);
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

    const [kind, alias, machine, retry] = row.cells;
    if (mobile) {
      assert.ok(Math.abs(kind.pick.t - alias.pick.t) <= 1, `${label}/#${row.rowIndex + 1}: Agent & Alias stay on row 1 (2 columns)`);
      assert.ok(Math.abs(machine.pick.t - retry.pick.t) <= 1, `${label}/#${row.rowIndex + 1}: Machine & Retry stay on row 2 (2 columns)`);
      assert.ok(machine.pick.t > kind.pick.b + 4, `${label}/#${row.rowIndex + 1}: second pair sits below first pair`);
      assert.ok(kind.pick.r <= alias.pick.l - 6, `${label}/#${row.rowIndex + 1}: Agent right ${kind.pick.r.toFixed(1)} must not overlap Alias left ${alias.pick.l.toFixed(1)}`);
      assert.ok(machine.pick.r <= retry.pick.l - 6, `${label}/#${row.rowIndex + 1}: Machine right ${machine.pick.r.toFixed(1)} must not overlap Retry left ${retry.pick.l.toFixed(1)}`);
    } else {
      assert.ok(Math.abs(kind.pick.t - retry.pick.t) <= 1, `${label}/#${row.rowIndex + 1}: desktop stays single-row 4-picker table`);
      for (let i = 0; i < 3; i++) {
        assert.ok(row.cells[i].pick.r <= row.cells[i + 1].pick.l - 4,
          `${label}/#${row.rowIndex + 1}: desktop pickers keep horizontal separation`);
      }
    }
  }
  return result;
}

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
