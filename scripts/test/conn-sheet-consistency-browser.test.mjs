// Headless Chromium regression for connection & HA status sheet (#ha-pop) consistency:
// - Unified typography across Primary Hub, Standby Hubs, and Connected Machines (names, sub-lines, role tags, right-side status)
// - Aligned left and right visual edges across header, sections, rows, and footer
// - Consistent vertical rhythm (section header to first row, row padding, latency vertical alignment with line 1)
// - Preserved compact controls (32px visible, >=44px hit), zero overflow across ZH/EN, light/dark, long names, offline, updating, single-hub
// - Desktop fine-pointer popover remains untouched
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);
const origin = "http://collie-test.local";

let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const { chromium } = require(playwright);
  const options = { headless: true, args: ["--no-sandbox", "--disable-dev-shm-usage"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await chromium.launch(options);
});
after(async () => { await browser?.close(); });

async function openPop(t, { width, height, mobile = true, lang = "zh", theme = "light", query = "?clean#/collie", customHA = null }) {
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
  t.after(() => context.close());
  const errors = [];
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context);
  await context.route(`${origin}/img/**`, (route) =>
    route.fulfill({ status: 200, contentType: "image/svg+xml", body: "<svg xmlns='http://www.w3.org/2000/svg'/>" })
  );
  await context.addInitScript(({ th, lg }) => {
    localStorage.setItem("duomu.theme", JSON.stringify(th));
    localStorage.removeItem("duomu.skin");
    localStorage.setItem("duomu.lang", JSON.stringify(lg));
  }, { th: theme, lg: lang });

  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  page.on("pageerror", (err) => errors.push(err.message));
  page.on("console", (msg) => { if (msg.type() === "error") errors.push(msg.text()); });
  await page.goto(origin + "/" + query, { waitUntil: "domcontentloaded" });
  await page.locator("#app").waitFor();

  if (customHA) {
    await page.evaluate((patch) => {
      if (window.__duomuDemoHA) Object.assign(window.__duomuDemoHA, patch);
    }, customHA);
  }

  // Open #ha-pop via #nav-devices (revealing sidebar if needed)
  const nav = page.locator("#nav-devices");
  if (!(await nav.isVisible().catch(() => false))) {
    const openers = [
      page.locator("#v-duomu .sidebar-toggle, .sidebar-toggle").first(),
      page.locator("#v-duomu .back, .back").first(),
    ];
    for (const btn of openers) {
      if (await btn.isVisible().catch(() => false)) {
        await btn.click();
        if (await nav.isVisible().catch(() => false)) break;
      }
    }
  }
  if (await nav.isVisible().catch(() => false)) await nav.click();
  else await page.evaluate(() => document.querySelector("#nav-devices")?.click());

  await page.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });
  await page.locator("#ha-pop .ha-pop-sec").first().waitFor({ state: "visible" });
  t.after(() => assert.deepEqual(errors, [], `unexpected console/page errors: ${errors.join("; ")}`));
  return page;
}

async function auditPopover(page) {
  return page.evaluate(() => {
    const pop = document.querySelector("#ha-pop");
    const pr = pop.getBoundingClientRect();
    const isSheet = pop.matches(":modal");
    const styleOf = (el) => {
      const s = getComputedStyle(el);
      const r = el.getBoundingClientRect();
      return {
        text: (el.textContent || "").trim(),
        fontFamily: s.fontFamily,
        fontSize: parseFloat(s.fontSize),
        fontWeight: s.fontWeight,
        textTransform: s.textTransform,
        lineHeight: parseFloat(s.lineHeight),
        paddingTop: parseFloat(s.paddingTop),
        paddingBottom: parseFloat(s.paddingBottom),
        paddingLeft: parseFloat(s.paddingLeft),
        paddingRight: parseFloat(s.paddingRight),
        left: +(r.left - pr.left).toFixed(2),
        right: +(pr.right - r.right).toFixed(2),
        top: +(r.top - pr.top).toFixed(2),
        bottom: +(r.bottom - pr.top).toFixed(2),
        width: +r.width.toFixed(2),
        height: +r.height.toFixed(2),
        midY: +((r.top + r.bottom) / 2 - pr.top).toFixed(2),
      };
    };

    const hubNames = [...pop.querySelectorAll(".ha-pop-hub-title b")].map(styleOf);
    const machineNames = [...pop.querySelectorAll(".ha-pop-m-name")].map(styleOf);
    const subLines = [...pop.querySelectorAll(".ha-pop-hub-l small")].map(styleOf);
    const tags = [...pop.querySelectorAll(".ha-pop-hub-title .tag, .ha-pop-m-name-tag")].map(styleOf);
    const secHeads = [...pop.querySelectorAll(".ha-pop-sec-head > span:first-child")].map(styleOf);
    const secMetas = [...pop.querySelectorAll(".ha-pop-sec-meta")].map(styleOf);
    const dots = [...pop.querySelectorAll(".ha-pop-hub-l .dot, .ha-pop-m-l .dot")].map(styleOf);
    const hubRows = [...pop.querySelectorAll(".ha-pop-hub-row")].map((row) => ({
      row: styleOf(row),
      name: styleOf(row.querySelector(".ha-pop-hub-title b")),
      right: row.querySelector(".ha-pop-hub-r") ? styleOf(row.querySelector(".ha-pop-hub-r")) : null,
    }));
    const mRows = [...pop.querySelectorAll(".ha-pop-m-row")].map((row) => ({
      row: styleOf(row),
      name: styleOf(row.querySelector(".ha-pop-m-name")),
      right: styleOf(row.querySelector(".ha-pop-m-ms")),
      updSt: row.querySelector(".ha-upd-st") ? styleOf(row.querySelector(".ha-upd-st")) : null,
    }));

    const secToFirstNameGap = [...pop.querySelectorAll(".ha-pop-sec")].map((sec) => {
      const sh = sec.querySelector(".ha-pop-sec-head > span:first-child");
      const firstName = sec.querySelector(".ha-pop-hub-title b, .ha-pop-m-name");
      if (!sh || !firstName) return null;
      return +(firstName.getBoundingClientRect().top - sh.getBoundingClientRect().bottom).toFixed(2);
    }).filter((v) => v !== null);

    const titleEl = pop.querySelector("#ha-pop-title");
    const closeSvg = pop.querySelector("#ha-pop-close svg");
    const verEl = pop.querySelector("#ha-pop-ver");
    const linkSvg = pop.querySelector(".ha-pop-link svg");
    const moreSvg = pop.querySelector("#ha-pop-more svg");

    const hitHeight = (el) => {
      const r = el.getBoundingClientRect();
      const af = getComputedStyle(el, "::after");
      const ah = af.content && af.content !== "none" && af.position === "absolute" ? (parseFloat(af.height) || 0) : 0;
      return { visH: Math.round(r.height), hitH: Math.round(Math.max(r.height, ah)) };
    };
    const buttons = [...pop.querySelectorAll("button.btn, #ha-pop-close, .ha-pop-link")]
      .filter((b) => b.getClientRects().length > 0)
      .map((b) => ({ id: b.id || b.dataset.haAct || b.className, ...hitHeight(b) }));

    const bodyEl = pop.querySelector("#ha-pop-body");
    return {
      isSheet,
      popOverflowX: pop.scrollWidth > pop.clientWidth + 1,
      bodyOverflowX: bodyEl ? bodyEl.scrollWidth > bodyEl.clientWidth + 1 : false,
      docOverflowX: document.documentElement.scrollWidth > window.innerWidth + 1,
      title: titleEl && titleEl.getClientRects().length ? styleOf(titleEl) : null,
      closeSvg: closeSvg && closeSvg.getClientRects().length ? styleOf(closeSvg) : null,
      ver: verEl && verEl.getClientRects().length ? styleOf(verEl) : null,
      linkSvg: linkSvg && linkSvg.getClientRects().length ? styleOf(linkSvg) : null,
      hubNames,
      machineNames,
      subLines,
      tags,
      secHeads,
      secMetas,
      moreSvg: moreSvg ? styleOf(moreSvg) : null,
      dots,
      hubRows,
      mRows,
      secToFirstNameGap,
      buttons,
    };
  });
}

test("connection sheet has consistent fonts, sizes, edges, and row alignment across foldable & phone widths", async (t) => {
  const viewports = [
    { name: "phone-390", width: 390, height: 844 },
    { name: "fold-600", width: 600, height: 650 },
    { name: "fold-673", width: 673, height: 729 },
    { name: "fold-720", width: 720, height: 780 },
    { name: "fold-760", width: 760, height: 823 },
    { name: "fold-884", width: 884, height: 957 },
  ];

  const routerMachinePatch = {
    machines: [
      { id: "devbox", name: "devbox", os: "linux/amd64", online: true, latency_ms: 292, free_gb: 186, version: "v0.2.41" },
      { id: "devsg", name: "devsg", os: "linux/amd64", online: true, latency_ms: 49, is_router: true, free_gb: 310, version: "v0.2.41" },
      { id: "macbook", name: "macbook", os: "darwin/arm64", online: true, latency_ms: 28, free_gb: 186, version: "v0.2.41" },
      { id: "studio", name: "studio", os: "darwin/arm64", online: false, latency_ms: 0, free_gb: 412, version: "v0.2.41" },
    ],
  };

  for (const vp of viewports) {
    const page = await openPop(t, { ...vp, mobile: true, lang: "zh", theme: "light", customHA: routerMachinePatch });
    const m = await auditPopover(page);

    assert.equal(m.popOverflowX, false, `${vp.name}: zero popover horizontal overflow`);
    assert.equal(m.docOverflowX, false, `${vp.name}: zero document horizontal overflow`);

    // 1. All machine names across Primary, Standby, and Connected Machines share identical font, size, weight, line-height
    const allNames = [...m.hubNames, ...m.machineNames];
    assert.ok(m.hubNames.length >= 2 && m.machineNames.length >= 2, `${vp.name}: renders hub + connected machine rows`);
    for (const item of allNames) {
      assert.equal(item.fontFamily, allNames[0].fontFamily, `${vp.name}: machine name "${item.text}" fontFamily matches primary "${allNames[0].text}"`);
      assert.equal(item.fontSize, allNames[0].fontSize, `${vp.name}: machine name "${item.text}" fontSize matches primary`);
      assert.equal(item.fontWeight, allNames[0].fontWeight, `${vp.name}: machine name "${item.text}" fontWeight matches primary`);
      assert.equal(item.lineHeight, allNames[0].lineHeight, `${vp.name}: machine name "${item.text}" lineHeight matches primary`);
      assert.ok(!/mono/i.test(item.fontFamily), `${vp.name}: machine name "${item.text}" must not use monospace (${item.fontFamily})`);
      assert.ok(Math.abs(item.left - allNames[0].left) <= 1, `${vp.name}: machine name "${item.text}" left edge aligns (${item.left} vs ${allNames[0].left})`);
    }

    // 2. All sub-lines (host under primary & sync/snapshot under standby) share identical sans font and size
    assert.ok(m.subLines.length >= 2, `${vp.name}: renders primary & standby sub-lines`);
    for (const sub of m.subLines) {
      assert.equal(sub.fontFamily, m.subLines[0].fontFamily, `${vp.name}: sub-line "${sub.text}" fontFamily matches`);
      assert.equal(sub.fontSize, m.subLines[0].fontSize, `${vp.name}: sub-line "${sub.text}" fontSize matches`);
      assert.ok(!/mono/i.test(sub.fontFamily), `${vp.name}: sub-line "${sub.text}" must not use monospace (${sub.fontFamily})`);
      assert.ok(Math.abs(sub.left - allNames[0].left) <= 1, `${vp.name}: sub-line "${sub.text}" left aligns with machine names`);
    }

    // 3. All role tags (主服 / 温备 / 冷备 / 主控) share identical font, size, and padding
    assert.ok(m.tags.length >= 3, `${vp.name}: renders role tags across hub and router machine`);
    for (const tag of m.tags) {
      assert.equal(tag.fontFamily, m.tags[0].fontFamily, `${vp.name}: tag "${tag.text}" fontFamily matches`);
      assert.equal(tag.fontSize, m.tags[0].fontSize, `${vp.name}: tag "${tag.text}" fontSize matches`);
      assert.equal(tag.textTransform, "none", `${vp.name}: tag "${tag.text}" keeps consistent text-transform`);
      assert.equal(tag.paddingLeft, m.tags[0].paddingLeft, `${vp.name}: tag "${tag.text}" paddingLeft matches`);
      assert.equal(tag.paddingRight, m.tags[0].paddingRight, `${vp.name}: tag "${tag.text}" paddingRight matches`);
    }

    // 4. Right-side status/latency font size consistency (including offline text)
    const rightSizes = [
      ...m.hubRows.filter((r) => r.right).map((r) => r.right.fontSize),
      ...m.mRows.map((r) => (r.updSt ? r.updSt.fontSize : r.right.fontSize)),
    ];
    for (const fs of rightSizes) {
      assert.equal(fs, rightSizes[0], `${vp.name}: right-side status/latency fontSize consistent (${rightSizes})`);
    }

    // 5. Section spacing & row padding consistency + latency vertical alignment with line 1
    assert.equal(m.secToFirstNameGap.length, 3, `${vp.name}: 3 sections present`);
    for (const gap of m.secToFirstNameGap) {
      assert.ok(Math.abs(gap - m.secToFirstNameGap[0]) <= 1, `${vp.name}: sec-head to first-row gap consistent (${m.secToFirstNameGap})`);
    }
    for (const r of [...m.hubRows, ...m.mRows]) {
      assert.equal(r.row.paddingTop, m.hubRows[0].row.paddingTop, `${vp.name}: row paddingTop consistent`);
      assert.equal(r.row.paddingBottom, m.hubRows[0].row.paddingBottom, `${vp.name}: row paddingBottom consistent`);
    }
    for (const hr of m.hubRows) {
      if (!hr.right) continue;
      assert.ok(
        Math.abs(hr.right.midY - hr.name.midY) <= 1.5,
        `${vp.name}: hub latency "${hr.right.text}" (midY=${hr.right.midY}) aligns with line-1 name "${hr.name.text}" (midY=${hr.name.midY})`
      );
    }

    // 6. Left & right edge alignment
    const leftEdgeRef = m.secHeads[0].left;
    const leftTargets = [...m.secHeads, ...m.dots, ...(m.ver ? [m.ver] : []), ...(m.isSheet && m.title ? [m.title] : [])];
    for (const el of leftTargets) {
      assert.ok(Math.abs(el.left - leftEdgeRef) <= 1, `${vp.name}: left edge aligned for "${el.text || "dot"}" (${el.left} vs ${leftEdgeRef})`);
    }
    const rightEdgeRef = m.secMetas[0].right;
    const rightTargets = [
      m.secMetas[0],
      ...(m.moreSvg ? [m.moreSvg] : m.secMetas),
      ...m.hubRows.filter((r) => r.right).map((r) => r.right),
      ...m.mRows.map((r) => r.right),
      ...(m.linkSvg ? [m.linkSvg] : []),
      ...(m.isSheet && m.closeSvg ? [m.closeSvg] : []),
    ];
    for (const el of rightTargets) {
      assert.ok(Math.abs(el.right - rightEdgeRef) <= 1, `${vp.name}: right edge aligned for "${el.text || "icon"}" (${el.right} vs ${rightEdgeRef})`);
    }

    // 7. Compact visible buttons (<=32px) with >=44px touch hit
    for (const b of m.buttons) {
      assert.ok(b.visH >= 30 && b.visH <= 34, `${vp.name}: button ${b.id} visible height stays compact (${b.visH}px)`);
      assert.ok(b.hitH >= 43, `${vp.name}: button ${b.id} touch hit height >=44px (${b.hitH}px)`);
    }
  }
});

test("connection sheet stays aligned without overflow across EN/dark, long names, updating, and single-hub states", async (t) => {
  // EN + Dark + long machine names + offline + router tag
  const longPatch = {
    primary: {
      name: "prod-primary-tokyo-cluster-hub-0123456789",
      host: "very-long-primary-hub-endpoint.internal.example.com",
      url: "https://very-long-primary-hub-endpoint.internal.example.com",
      online: true,
      latency_ms: 12,
      version: "v0.2.41",
    },
    machines: [
      { id: "m1", name: "worker-gpu-node-us-west-super-long-hostname-01", os: "linux/amd64", online: true, latency_ms: 148, is_router: true, version: "v0.2.41" },
      { id: "m2", name: "worker-offline-archive-node-long-hostname-02", os: "darwin/arm64", online: false, latency_ms: 0, version: "v0.2.41" },
    ],
  };
  for (const vp of [{ width: 390, height: 844 }, { width: 673, height: 729 }]) {
    const pEn = await openPop(t, { ...vp, mobile: true, lang: "en", theme: "dark", query: "?ha=update&clean#/collie", customHA: longPatch });
    const m = await auditPopover(pEn);
    assert.equal(m.popOverflowX, false, `EN dark long-name ${vp.width}px: zero popover overflow`);
    assert.equal(m.bodyOverflowX, false, `EN dark long-name ${vp.width}px: zero body overflow`);
    assert.equal(m.docOverflowX, false, `EN dark long-name ${vp.width}px: zero document overflow`);
    if (m.isSheet) {
      assert.ok(m.title && Math.abs(m.title.left - m.secHeads[0].left) <= 1, `EN dark ${vp.width}px: title left aligns`);
      assert.ok(m.closeSvg && Math.abs(m.closeSvg.right - m.secMetas[0].right) <= 1, `EN dark ${vp.width}px: close icon right aligns`);
    }
    assert.ok(m.linkSvg && Math.abs(m.linkSvg.right - m.secMetas[0].right) <= 1, `EN dark ${vp.width}px: Connect link right aligns`);
    // Update All stays in footer
    const updateAll = await pEn.locator('#ha-pop-foot [data-ha-act="update-all"]').isVisible();
    assert.equal(updateAll, true, `EN dark ${vp.width}px: Update All stays in footer`);
    // Long names stay single-line (no wrapping)
    for (const nm of [...m.hubNames, ...m.machineNames]) {
      assert.ok(nm.height <= 24, `EN dark ${vp.width}px: "${nm.text}" stays single-line (h=${nm.height})`);
    }
  }

  // Single-Hub (no standby)
  const pSingle = await openPop(t, { width: 673, height: 729, mobile: true, lang: "zh", theme: "light", query: "?ha=single&clean#/collie" });
  const mSingle = await auditPopover(pSingle);
  assert.equal(mSingle.popOverflowX, false, "single-hub 673px: zero overflow");
  assert.equal(mSingle.secHeads.length, 2, "single-hub renders 2 sections");
  assert.equal(mSingle.hubNames[0].fontFamily, mSingle.machineNames[0].fontFamily, "single-hub: primary & machine name fonts match");
  if (mSingle.isSheet) {
    assert.ok(Math.abs(mSingle.title.left - mSingle.secHeads[0].left) <= 1, "single-hub: title left aligns");
  }
  assert.ok(Math.abs(mSingle.secToFirstNameGap[0] - mSingle.secToFirstNameGap[1]) <= 1, "single-hub: section header gaps match");
});
