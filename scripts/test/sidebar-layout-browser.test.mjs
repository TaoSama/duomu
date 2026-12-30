// Browser regression for the sidebar's layout on the demo at 1440 and 390:
// group titles, folds and touch sizes line up the same in every view, a
// leader's parent row keeps the usual right edge, 置顶 reads as one block,
// select-all picks only what shows, and the phone filters fit on separate rows.
// Opt-in: set COLLIE_TEST_PLAYWRIGHT or COLLIE_TEST_CHROMIUM.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { test } from "node:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { demoDir, installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwrightPath = process.env.COLLIE_TEST_PLAYWRIGHT || "";
const executablePath = process.env.COLLIE_TEST_CHROMIUM || "";
const hasBrowser = Boolean(playwrightPath || executablePath);
const require = createRequire(import.meta.url);
function launchBrowser() {
  const { chromium } = require(playwrightPath || "playwright");
  const options = { headless: true, args: ["--no-sandbox"] };
  if (executablePath) options.executablePath = executablePath;
  return chromium.launch(options);
}
const SIZES = [[1440, 900, false], [390, 844, true]];
const TOUCH = 44;
// A leader on the demo's working, scheduled shop-web session with a child, so
// the parent row carries both a status dot and a timer clock.
const LEADERS = [
  { id: "lt-parent", state: "running", primitive: "/goal", title: "Leader: 首页暗色模式改造", pane: "w2:p1@macbook", machine_name: "macbook", alias: "cc", created_at: new Date(Date.now() - 25 * 60000).toISOString() },
  { id: "lt-child", parent: "lt-parent", state: "running", primitive: "/loop", title: "子任务：发布说明", pane: "w6:p1@macbook", machine_name: "macbook", alias: "cc", created_at: new Date(Date.now() - 14 * 60000).toISOString() },
];

async function openDemo(browser, [width, height, mobile], { leaders = false } = {}) {
  const context = await browser.newContext({ viewport: { width, height }, isMobile: mobile, hasTouch: mobile, serviceWorkers: "block", locale: "zh-CN", reducedMotion: "reduce" });
  await installDemoRoute(context);
  const page = await context.newPage();
  if (leaders) {
    const original = readFileSync(path.join(demoDir, "demo.js"), "utf8");
    const marker = "entries, read: readPosition()";
    assert.ok(original.includes(marker), "demo snapshot injection point exists");
    const body = original.replace(marker, `entries, leaders: ${JSON.stringify(LEADERS)}, read: readPosition()`);
    await page.route("**/demo.js", (route) => route.fulfill({ contentType: "text/javascript", body }));
  }
  const errors = [];
  page.on("pageerror", (error) => errors.push(error.message));
  await page.goto("http://collie-test.local/#/", { waitUntil: "networkidle" });
  await page.locator("#app:not([hidden])").waitFor({ state: "visible" });
  if (mobile && width >= 600 && width <= 1000 && await page.locator("#app.sidebar-collapsed").count()) {
    await page.locator(".sidebar-toggle").tap();
    await page.locator(".side").waitFor({ state: "visible" });
  }
  await page.waitForSelector("#side-groups .item[data-row]");
  await page.evaluate(() => { document.querySelector(".demo-badge")?.remove(); localStorage.removeItem("duomu.sideProjects"); });
  return { context, page, errors };
}
const view = (page, v) => page.evaluate((v) => document.querySelector(`#side-view button[data-view="${v}"]`).click(), v);

test("group titles, folds and the leader row line up in every view", { skip: !hasBrowser }, async () => {
  const browser = await launchBrowser();
  try {
    for (const size of SIZES) {
      const [width, height, mobile] = size;
      const { context, page, errors } = await openDemo(browser, size, { leaders: true });
      await page.waitForSelector(".leader-parent-line");
      for (const v of ["all", "status"]) {
        await view(page, v);
        await page.waitForTimeout(150);
        const m = await page.evaluate(() => {
          const r = (el) => el.getBoundingClientRect();
          const titles = [...document.querySelectorAll("#side-groups > .group > summary .gname")].filter((el) => el.checkVisibility()).map((el) => Math.round(r(el).left));
          const summaries = [...document.querySelectorAll("#side-groups .group > summary")].filter((el) => el.checkVisibility()).map((el) => Math.round(r(el).height));
          const parent = document.querySelector(".leader-parent-line");
          const slot = (line) => [...line.querySelectorAll(":scope > .item > .item-end > .row-slot")].pop();
          const plain = [...document.querySelectorAll("#side-groups .srow:not(.leader-parent-line)")].find((li) => li.checkVisibility() && slot(li));
          const toggle = parent?.querySelector(".leader-tree-toggle");
          const body = document.querySelector("#side-groups .item .body");
          const more = [...document.querySelectorAll("#side-groups .more-row")].find((el) => el.checkVisibility());
          const derived = document.querySelector(".derived-group > summary");
          const dcs = derived && getComputedStyle(derived);
          return {
            titles, summaries, viewport: innerWidth,
            leaderSlot: parent && slot(parent) ? Math.round(r(slot(parent)).right) : null,
            plainSlot: plain ? Math.round(r(slot(plain)).right) : null,
            toggleRight: toggle ? Math.round(r(toggle).right) : null,
            toggleClear: toggle && slot(parent) ? r(toggle).right <= r(slot(parent)).left + 0.5 : null,
            toggleHit: toggle ? getComputedStyle(toggle, "::after").top : null,
            leaderBadge: !!parent?.querySelector(".item .name .by-duomu"),
            leaderTimeLast: parent ? parent.querySelector(".item .sub")?.lastElementChild?.className : null,
            bodyLeft: body ? Math.round(r(body).left) : null,
            moreLeft: more ? Math.round(r(more).left + parseFloat(getComputedStyle(more).paddingLeft)) : null,
            derived: dcs ? { size: dcs.fontSize, weight: dcs.fontWeight, top: dcs.paddingTop, caps: dcs.textTransform } : null,
          };
        });
        const tag = `${width} ${v}`;
        assert.ok(m.titles.length > 1, `${tag}: groups render`);
        assert.ok(Math.max(...m.titles) - Math.min(...m.titles) <= 1, `${tag}: every group title starts its text at one place (${m.titles})`);
        if (mobile) assert.ok(m.summaries.every((h) => h >= TOUCH), `${tag}: every fold head is a 44px touch target (${m.summaries})`);
        if (v === "all") assert.notEqual(m.leaderSlot, null, `${tag}: the leader tree renders`);
        if (m.leaderSlot !== null) {
          assert.equal(m.leaderSlot, m.plainSlot, `${tag}: the leader row's status slot sits at the usual right edge`);
          assert.equal(m.toggleClear, true, `${tag}: its fold button stays clear of the status slot`);
          assert.ok(m.toggleRight <= m.viewport, `${tag}: and inside the screen`);
          assert.equal(m.leaderBadge, true, `${tag}: Duomu 派出 sits on the name line`);
          assert.equal(m.leaderTimeLast, "sub-time", `${tag}: the sent time ends the subtitle`);
          if (mobile) assert.equal(m.toggleHit, "-6px", `${tag}: the fold button reaches 44px by touch`);
        }
        if (m.moreLeft !== null) assert.equal(m.moreLeft, m.bodyLeft, `${tag}: 还有 N 个 starts where row text does`);
        if (v === "all" && m.derived && !mobile) assert.deepEqual(m.derived, { size: "12px", weight: "500", top: "5px", caps: "none" }, `${tag}: 派生分支 keeps its own look`);
      }
      // With the row actions showing (hover, the open row, focus) the fold
      // button moves past the status slot to just left of them, overlapping
      // nothing; while selecting there are no row actions and it stays put.
      await view(page, "all");
      await page.addStyleTag({ content: "*, *::before, *::after { transition: none !important; }" });
      const measure = () => page.evaluate(() => {
        const line = document.querySelector(".leader-parent-line");
        const box = (el) => el.getBoundingClientRect();
        const t = box(line.querySelector(".leader-tree-toggle"));
        const end = line.querySelector(":scope > .item > .item-end");
        const slots = [...end.querySelectorAll(".row-slot")].map(box);
        const actsStyle = getComputedStyle(line.querySelector(":scope > .row-acts"));
        const acts = actsStyle.display !== "none" && actsStyle.opacity === "1"
          ? [...line.querySelectorAll(":scope > .row-acts > .row-act")].map(box) : [];
        const overlap = (a, b) => a.left < b.right - 0.5 && b.left < a.right - 0.5;
        return { toggleLeft: Math.round(t.left), hitsSlot: slots.some((r) => overlap(r, t)), hitsAct: acts.some((r) => overlap(r, t)),
          shown: acts.length > 0, endMargin: getComputedStyle(end).marginInlineStart };
      });
      const rest = await measure();
      assert.equal(rest.hitsSlot, false, `${width}: at rest the fold button sits clear of the status slot`);
      const shownTag = [];
      if (!mobile) {
        await page.hover(".leader-parent-line > .item");
        shownTag.push(["hover", await measure()]);
        await page.mouse.move(width - 2, height - 2);
      }
      await page.evaluate(() => document.querySelector(".leader-parent-line > .item").classList.add("active"));
      shownTag.push(["active", await measure()]);
      await page.evaluate(() => document.querySelector(".leader-parent-line > .item").classList.remove("active"));
      for (const [state, m] of shownTag) {
        assert.equal(m.shown, true, `${width} ${state}: the row actions show`);
        assert.equal(m.hitsSlot, false, `${width} ${state}: the fold button clears the status slot`);
        assert.equal(m.hitsAct, false, `${width} ${state}: the fold button clears the row actions`);
        assert.equal(m.endMargin, "0px", `${width} ${state}: no gap is held left of the status slot`);
      }
      if (!mobile) {
        await page.evaluate(() => document.querySelector(".side").classList.add("selecting"));
        await page.hover(".leader-parent-line > .item");
        const sel = await measure();
        assert.equal(sel.shown, false, `${width} selecting: no row actions`);
        assert.equal(sel.hitsSlot, false, `${width} selecting: the fold button clears the status slot`);
        assert.equal(sel.toggleLeft, rest.toggleLeft, `${width} selecting: the fold button stays where it rests`);
        await page.evaluate(() => document.querySelector(".side").classList.remove("selecting"));
      }
      assert.deepEqual(errors, []);
      await context.close();
    }
  } finally {
    await browser.close();
  }
});

test("置顶 reads as one block, the right edge lines up and the archive head stays level", { skip: !hasBrowser }, async () => {
  const browser = await launchBrowser();
  try {
    for (const size of SIZES) {
      const [width, , mobile] = size;
      const { context, page } = await openDemo(browser, size);
      await view(page, "all");
      await page.evaluate(() => {
        document.querySelector("#side-groups .proj-act-btn[data-proj-more]").click();
        document.querySelector(".proj-more-pop [data-more-pin]").click();
      });
      await page.waitForTimeout(150);
      const m = await page.evaluate(() => {
        const r = (el) => el.getBoundingClientRect();
        const pinned = document.querySelector('#side-groups > .group[data-fold="status:pinned"]');
        const pinFlag = pinned.querySelector(".proj-pin-flag");
        const plainFlag = document.querySelector("#side-groups > .group.proj:not(.lark-task-fold) .proj-pin-flag");
        const proj = document.querySelector("#side-groups > .group.proj:not(.lark-task-fold) > summary");
        const projRight = r(proj).right - parseFloat(getComputedStyle(proj).paddingRight);
        const filters = document.querySelector(".side-filter-row");
        const lastFilter = [...filters.children].filter((el) => !el.hidden).pop();
        const searchLast = [...document.querySelector(".side-search-row").children].filter((el) => el.checkVisibility()).pop();
        const acts = proj.querySelector(".proj-acts");
        const order = [...acts.children].filter((el) => getComputedStyle(el).display !== "none").sort((a, b) => r(a).left - r(b).left).map((el) => (el.dataset.projAdd !== undefined ? "add" : "more"));
        const machine = document.querySelector("#side-groups .proj-machine");
        const vm = document.querySelector("#side-view button.vm:not(.on)");
        return {
          hasProjects: pinned.classList.contains("has-projects"),
          rule: getComputedStyle(pinned).borderBottomWidth,
          emptyList: !!pinned.querySelector(":scope > ul.list:empty"),
          hasPinFlag: Boolean(pinFlag),
          hasPlainFlag: Boolean(plainFlag),
          pinFlagColor: pinFlag ? getComputedStyle(pinFlag).color : "",
          iconColor: getComputedStyle(proj.querySelector(".proj-act-btn[data-proj-more]")).color,
          projRight: Math.round(projRight), filterRight: Math.round(r(lastFilter).right), searchRight: Math.round(r(searchLast).right),
          order, machineWeight: getComputedStyle(machine).fontWeight, vmWeight: vm ? getComputedStyle(vm).fontWeight : "400",
        };
      });
      const tag = String(width);
      assert.equal(m.hasProjects, true, `${tag}: 置顶 holds the pinned project`);
      assert.equal(m.rule, "1px", `${tag}: and closes with a rule`);
      assert.equal(m.emptyList, false, `${tag}: no empty list inside 置顶`);
      assert.equal(m.hasPinFlag, true, `${tag}: a pinned project shows its inline pin indicator`);
      assert.equal(m.hasPlainFlag, false, `${tag}: an unpinned project has no inline pin indicator`);
      assert.notEqual(m.pinFlagColor, m.iconColor, `${tag}: the inline pin indicator reads apart from action icons`);
      assert.equal(m.filterRight, m.projRight, `${tag}: the filter row keeps its right inset`);
      assert.equal(m.searchRight, m.projRight, `${tag}: so does the search row`);
      assert.deepEqual(m.order, mobile ? ["more"] : ["add", "more"], `${tag}: only desktop shows inline create`);
      assert.equal(m.machineWeight, "500", `${tag}: the project's computer tag is medium weight`);
      assert.equal(m.vmWeight, "400", `${tag}: an unpicked computer in the filter stays regular`);

      await view(page, "status");
      await page.waitForTimeout(150);
      assert.equal(await page.locator('#side-groups > .group[data-fold="status:pinned"] > .group.proj').count(), 1, `${tag}: the status view keeps the pinned project in 置顶`);
      const archived = page.locator('#side-groups > .group[data-fold="status:archived"] > summary');
      if (await archived.count()) {
        await archived.click();
        await page.waitForSelector("[data-archive-delete]", { timeout: 5000 });
        const a = await page.evaluate(() => {
          const g = document.querySelector('[data-fold="status:archived"]');
          const h = g.querySelector(":scope > summary h2").getBoundingClientRect(), b = g.querySelector("[data-archive-delete]").getBoundingClientRect();
          return { dy: Math.round(Math.abs(h.top + h.height / 2 - (b.top + b.height / 2))), chevron: getComputedStyle(g.querySelector(":scope > summary h2"), "::after").content, svg: !!g.querySelector(".archive-chevron") };
        });
        assert.ok(a.dy <= 1, `${tag}: 删除全部归档 sits level with 已归档 (off by ${a.dy})`);
        assert.equal(a.svg, false, `${tag}: 已归档 folds with the same chevron as every group`);
        assert.notEqual(a.chevron, "none");
      }
      await context.close();
    }
  } finally {
    await browser.close();
  }
});

test("heads, rows and sub-labels share one icon column and one text column", { skip: !hasBrowser }, async () => {
  const browser = await launchBrowser();
  try {
    // The compact foldable layout draws rows on a tighter grid; heads follow it.
    for (const size of [...SIZES, [820, 1180, true]]) {
      const { context, page } = await openDemo(browser, size);
      await view(page, "all");
      await page.evaluate(() => {
        document.querySelector("#side-groups .proj-act-btn[data-proj-more]").click();
        document.querySelector(".proj-more-pop [data-more-pin]").click();
      });
      await page.waitForTimeout(150);
      if (!size[2]) {
        // On the default 300px desktop sidebar with permanent [+] [···] actions
        // and the inline pin indicator, the pinned project's computer tag keeps
        // a readable width and never collapses or overlaps the actions.
        await page.evaluate(() => document.activeElement?.blur());
        await page.mouse.move(size[0] - 2, size[1] - 2);
        const tagMetrics = await page.evaluate(() => [...document.querySelectorAll('#side-groups > .group[data-fold="status:pinned"] > .group.proj > summary')].map((s) => {
          const pm = s.querySelector(".proj-machine");
          const name = pm?.querySelector(".pm-name");
          const acts = s.querySelector(".proj-acts");
          const pmr = pm?.getBoundingClientRect();
          const ar = acts?.getBoundingClientRect();
          return {
            width: pmr ? Math.round(pmr.width) : 0,
            nameWidth: name ? Math.round(name.getBoundingClientRect().width) : 0,
            overlapsActs: Boolean(pmr && ar && pmr.right > ar.left + 0.5),
          };
        }));
        assert.ok(tagMetrics.length >= 1, `${size[0]}: pinned project renders`);
        for (const tm of tagMetrics) {
          assert.ok(tm.width >= 46 && tm.nameWidth >= 22, `${size[0]}: pinned project's computer tag stays readable (${JSON.stringify(tm)})`);
          assert.equal(tm.overlapsActs, false, `${size[0]}: pinned project's computer tag never overlaps [+] [···]`);
        }
      }
      await page.evaluate(() => document.querySelector("#side-groups > .group.proj:not(.lark-task-fold) .srow .pin-act:not(.on)").click());
      await page.waitForTimeout(150);
      for (const v of ["all", "status"]) {
        await view(page, v);
        await page.waitForTimeout(150);
        const m = await page.evaluate(() => {
          const r = (el) => el.getBoundingClientRect();
          const mid = (el) => Math.round(r(el).left + r(el).width / 2);
          const shown = (sel) => [...document.querySelectorAll(sel)].filter((el) => el.checkVisibility());
          document.querySelectorAll("#side-groups .derived-group").forEach((d) => { d.open = true; });
          const icons = shown("#side-groups > .group > summary h2 > :is(.gico, .src-logo)").map(mid);
          // Every fold steps what it holds one --row-px in from its head: rows,
          // a project inside 置顶 and a project's derived branches alike.
          const step = parseFloat(getComputedStyle(document.querySelector("#side-groups")).getPropertyValue("--row-px"));
          const exact = (el) => r(el).left + r(el).width / 2;
          const headIcon = (fold) => fold.querySelector(":scope > summary h2 > :is(.gico, .src-logo), :scope > summary > svg:first-child");
          const folds = shown("#side-groups :is(details.group, .derived-group)").filter((f) => f.open && headIcon(f)?.checkVisibility()).map((f) => ({
            fold: f.dataset.fold || "derived",
            head: exact(headIcon(f)),
            kids: [...f.querySelectorAll(":scope > .list > li > .item > .glyph"), ...[...f.querySelectorAll(":scope > :is(details.group, .derived-group)")].map(headIcon)]
              .filter((el) => el?.checkVisibility()).map(exact),
          }));
          const lists = shown("#side-groups :is(details.group, .derived-group) > .list").map((l) => ({
            subs: [...l.querySelectorAll(":scope > .status-sublabel")].filter((el) => el.checkVisibility()).map((el) => Math.round(r(el).left + parseFloat(getComputedStyle(el).paddingLeft))),
            names: [...l.querySelectorAll(":scope > li > .item .body")].filter((el) => el.checkVisibility()).map((el) => Math.round(r(el).left)),
          }));
          const ends = shown("#side-groups .item").map((it) => [...it.querySelectorAll(".item-end > .row-slot")].pop()).filter(Boolean).map((el) => Math.round(r(el).right));
          const texts = shown("#side-groups > .group > summary .gname").map((el) => Math.round(r(el).left));
          const pinned = document.querySelector('#side-groups > .group[data-fold="status:pinned"]');
          const direct = pinned.querySelectorAll(":scope > ul > li .item").length;
          const projects = pinned.querySelectorAll(":scope > .group.proj").length;
          const rails = shown("#side-groups .item.status-unread").map((el) => getComputedStyle(el, "::before").content);
          const counts = [...pinned.querySelectorAll(":scope > summary .proj-agents .pa-n")].map((el) => Number(el.textContent));
          // The drawn ink, not the boxes: a folder centers on an agent mark's column.
          const ink = (svg) => { const rs = [...svg.querySelectorAll("path, circle, rect, line, polyline, polygon, ellipse, image")].map(r).filter((b) => b.width || b.height); return [Math.min(...rs.map((b) => b.left)), Math.max(...rs.map((b) => b.right))]; };
          const proj = pinned.querySelector(":scope > .group.proj > summary");
          const row = pinned.querySelector(":scope > ul > li .item");
          const slot = [...row.querySelectorAll(".item-end > .row-slot")].pop();
          const more = proj.querySelector(".proj-act-btn[data-proj-more]");
          // The plain sidebar icon size, so the column's wider box never scales the folder.
          const probe = document.createElementNS("http://www.w3.org/2000/svg", "svg");
          probe.setAttribute("class", "gico");
          document.body.append(probe);
          const base = [r(probe).width, r(probe).height];
          probe.remove();
          const folder = proj.querySelector("h2 > .gico");
          return { step, folds, lists, ends, icons, texts, counts, direct, projects, rails, base, folderH: r(folder).height,
            folderInk: ink(folder), markInk: ink(row.querySelector(".glyph > svg")),
            moreMid: r(more).left + r(more).width / 2, slotMid: r(slot).left + r(slot).width / 2 };
        });
        const tag = `${size[0]} ${v}`;
        assert.equal(new Set(m.icons).size, 1, `${tag}: every section head icon shares one column (${m.icons})`);
        assert.equal(new Set(m.texts).size, 1, `${tag}: every section head name shares one column (${m.texts})`);
        assert.ok(m.step > 0, `${tag}: --row-px is set (${m.step})`);
        assert.ok(m.folds.some((f) => f.fold === "derived") || v === "status", `${tag}: a project's derived branches show`);
        for (const f of m.folds) {
          assert.ok(f.kids.length >= 1, `${tag}: ${f.fold} holds something`);
          for (const k of f.kids) assert.ok(Math.abs(k - f.head - m.step) <= 0.5, `${tag}: ${f.fold} steps its children one --row-px in (${k} = ${f.head} + ${m.step})`);
        }
        for (const l of m.lists) for (const x of l.subs) assert.ok(l.names.includes(x), `${tag}: a sub-label starts where its rows' titles do (${x} / ${l.names})`);
        // The compact layout moves a row's status under its glyph, so only the others share a right column.
        if (size[0] !== 820) assert.equal(new Set(m.ends).size, 1, `${tag}: every row keeps the same right edge (${[...new Set(m.ends)]})`);
        assert.ok(m.projects >= 1 && m.direct >= 1, `${tag}: 置顶 holds a session and a project`);
        assert.deepEqual(m.counts, [m.direct, m.projects], `${tag}: 置顶 counts sessions and projects in separate chips`);
        assert.equal(m.folderH, m.base[1], `${tag}: the folder keeps the sidebar icon size (${m.folderH} / ${m.base})`);
        const center = (b) => (b[0] + b[1]) / 2;
        assert.ok(Math.abs(center(m.folderInk) - center(m.markInk)) <= 0.5, `${tag}: the folder centers on an agent mark (${m.folderInk} / ${m.markInk})`);
        assert.ok(m.folderInk[1] - m.folderInk[0] <= m.markInk[1] - m.markInk[0], `${tag}: the folder is not scaled up to an agent mark (${m.folderInk} / ${m.markInk})`);
        // The compact layout moves a row's status under its glyph, so only the others share a right column.
        if (size[0] !== 820) assert.ok(Math.abs(m.moreMid - m.slotMid) <= 0.5, `${tag}: a project's rightmost action centers over the rows' status (${m.moreMid} / ${m.slotMid})`);
        assert.ok(m.rails.every((c) => c === "none"), `${tag}: unread rows have no rail`);
      }
      await context.close();
    }
  } finally {
    await browser.close();
  }
});

test("select-all picks only the rows on screen", { skip: !hasBrowser }, async () => {
  const browser = await launchBrowser();
  try {
    for (const size of SIZES) {
      const { context, page } = await openDemo(browser, size);
      await view(page, "all");
      for (let i = 0; i < 2; i++) {
        await page.evaluate((i) => document.querySelectorAll("#side-groups > .group.proj > summary")[i].click(), i);
        await page.waitForTimeout(100);
      }
      await page.evaluate(() => document.querySelector("#side-select-btn").click());
      await page.evaluate(() => document.querySelector('#side-select-bar [data-sel="all"]').click());
      await page.waitForTimeout(100);
      const m = await page.evaluate(() => ({
        n: Number(document.querySelector(".ssb-count").textContent.match(/\d+/)[0]),
        shown: [...document.querySelectorAll('#side-groups .item[data-pick="1"]')].filter((el) => el.checkVisibility()).length,
        hidden: [...document.querySelectorAll('#side-groups .item[data-pick="1"]')].filter((el) => !el.checkVisibility()).length,
      }));
      assert.ok(m.n > 0, `${size[0]}: some rows are picked`);
      assert.equal(m.n, m.shown, `${size[0]}: the count is the picked rows you can see`);
      assert.equal(m.hidden, 0, `${size[0]}: nothing in a folded group is picked`);
      await context.close();
    }
  } finally {
    await browser.close();
  }
});

test("phone filters slide side by side in one row while desktop keeps its one fade", { skip: !hasBrowser }, async () => {
  const browser = await launchBrowser();
  try {
    for (const size of SIZES) {
      const [width, , mobile] = size;
      const { context, page } = await openDemo(browser, size);
      const state = await page.evaluate(() => {
        const views = document.querySelector("#side-view");
        const chips = document.querySelector(".side-filter-row .side-chips");
        return {
          beforeContent: getComputedStyle(views, "::before").content,
          oneRow: views.getBoundingClientRect().top === chips.getBoundingClientRect().top,
          clipped: [views, chips].some((el) => el.scrollHeight > el.clientHeight),
        };
      });
      assert.equal(state.beforeContent, mobile ? '""' : "none", `${width}: only a phone strip fades on its left`);
      assert.ok(state.oneRow, `${width}: both strips share one row`);
      assert.equal(state.clipped, false, `${width}: nothing hides below a strip`);
      await context.close();
    }
  } finally {
    await browser.close();
  }
});

// A project whose every session works in a worktree, for the no-main layout.
const WORKTREE_ONLY = [
  { pane_id: "w41:p1", workspace_id: "w41", name: "wt-a", kind: "claude", status: "working", cwd: "/home/alex/code/talent-site/.claude/worktrees/a", topic: "worktree A", git: { worktree: "a", branch: "feat/a" } },
  { pane_id: "w42:p1", workspace_id: "w42", name: "wt-b", kind: "codex", status: "idle", cwd: "/home/alex/code/talent-site/.claude/worktrees/b", topic: "worktree B", git: { worktree: "b", branch: "feat/b" } },
];

test("a project with no session on main lists its sessions one level in, under a sub-label, and folds them away", { skip: !hasBrowser }, async () => {
  const browser = await launchBrowser();
  try {
    for (const size of SIZES) {
      const [width, height, mobile] = size;
      const context = await browser.newContext({ viewport: { width, height }, isMobile: mobile, hasTouch: mobile, serviceWorkers: "block", locale: "zh-CN", reducedMotion: "reduce" });
      await installDemoRoute(context);
      const page = await context.newPage();
      const original = readFileSync(path.join(demoDir, "demo.js"), "utf8");
      const marker = "  const agents = [";
      assert.ok(original.includes(marker), "demo agent list exists");
      const body = original.replace(marker, `${marker}\n    ...${JSON.stringify(WORKTREE_ONLY)}.map((o) => agent(o)),`);
      await page.route("**/demo.js", (route) => route.fulfill({ contentType: "text/javascript", body }));
      await page.goto("http://collie-test.local/#/", { waitUntil: "networkidle" });
      await page.waitForSelector("#side-groups .item[data-row]");
      await view(page, "all");
      await page.waitForTimeout(150);
      const proj = (fn) => page.evaluate(fn);
      const m = await proj(() => {
        const g = [...document.querySelectorAll("#side-groups .group.proj")].find((x) => x.querySelector(".gname")?.textContent === "talent-site");
        const r = (el) => el.getBoundingClientRect();
        const mid = (el) => r(el).left + r(el).width / 2;
        const step = parseFloat(getComputedStyle(document.querySelector("#side-groups")).getPropertyValue("--row-px"));
        const sub = g.querySelector(":scope > .list > .status-sublabel");
        const rows = [...g.querySelectorAll(":scope > .list > li > .item")];
        return { open: g.open, derived: g.querySelectorAll(".derived-group").length, sub: sub?.textContent || "",
          subX: sub ? Math.round(r(sub).left + parseFloat(getComputedStyle(sub).paddingLeft)) : null,
          titles: rows.map((it) => Math.round(r(it.querySelector(".body")).left)),
          steps: rows.map((it) => mid(it.querySelector(".glyph")) - mid(g.querySelector(":scope > summary h2 > .gico")) - step) };
      });
      const tag = String(width);
      assert.equal(m.open, true, `${tag}: the project starts open`);
      assert.equal(m.derived, 0, `${tag}: no 派生分支 fold inside a project with no session on main`);
      assert.equal(m.sub, "没有 main 上的会话 · 2\u00a0个在派生分支", `${tag}: a sub-label says where the sessions are`);
      assert.equal(m.titles.length, 2, `${tag}: both sessions list directly under the project`);
      assert.ok(m.titles.every((x) => x === m.subX), `${tag}: the sub-label starts where the titles do (${m.subX} / ${m.titles})`);
      assert.ok(m.steps.every((d) => Math.abs(d) <= 0.5), `${tag}: the sessions sit one --row-px in from the folder (${m.steps})`);
      await page.evaluate(() => [...document.querySelectorAll("#side-groups .group.proj")].find((x) => x.querySelector(".gname")?.textContent === "talent-site").querySelector(":scope > summary h2").click());
      await page.waitForTimeout(150);
      const shown = await proj(() => {
        const g = [...document.querySelectorAll("#side-groups .group.proj")].find((x) => x.querySelector(".gname")?.textContent === "talent-site");
        return { open: g.open, visible: [...g.querySelectorAll(":scope > .list > *")].filter((el) => el.checkVisibility()).length };
      });
      assert.deepEqual(shown, { open: false, visible: 0 }, `${tag}: folding the project hides its sessions and the sub-label`);
      // A tapped or hovered derived head fills from its guide line, never past it, and a tap leaves no fill.
      const shop = await page.evaluate(() => { const d = document.querySelector("#side-groups .derived-group"); d.open = true; return !!d; });
      assert.ok(shop, `${tag}: the demo still has a project with sessions on main and a derived fold`);
      if (mobile) await page.tap("#side-groups .derived-group > summary");
      else await page.hover("#side-groups .derived-group > summary");
      await page.waitForTimeout(200);
      const fill = await page.evaluate(() => {
        const d = document.querySelector("#side-groups .derived-group"), s = d.querySelector(":scope > summary"), l = d.querySelector(":scope > .list");
        return { bg: getComputedStyle(s).backgroundColor, left: s.getBoundingClientRect().left, line: l.getBoundingClientRect().left + parseFloat(getComputedStyle(l, "::before").left) };
      });
      if (mobile) assert.equal(fill.bg, "rgba(0, 0, 0, 0)", `${tag}: a tap leaves no grey on the derived head`);
      else {
        assert.notEqual(fill.bg, "rgba(0, 0, 0, 0)", `${tag}: hovering fills the derived head`);
        assert.ok(fill.left >= fill.line - 0.5, `${tag}: the hover fill starts at the guide line (${fill.left} / ${fill.line})`);
      }
      await context.close();
    }
  } finally {
    await browser.close();
  }
});

test("section group headings share one font size, line height, chevron spacing and vertical rhythm", { skip: !hasBrowser }, async () => {
  const browser = await launchBrowser();
  const originalDemo = readFileSync(path.join(demoDir, "demo.js"), "utf8");
  const stoppedMarker = 'return p.endsWith("/counts") ? json({ stopped: 0, archived: sessions.length, archived_total: demoArchives.size })';
  assert.ok(originalDemo.includes(stoppedMarker), "demo lifecycle counts injection point exists");
  const demoWithStopped = originalDemo.replace(
    stoppedMarker,
    'return p.endsWith("/counts") ? json({ stopped: 5225, archived: sessions.length, archived_total: demoArchives.size })',
  );
  const UA_ANDROID = "Mozilla/5.0 (Linux; Android 15; SM-S921B) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Mobile Safari/537.36";
  const cases = [
    { id: "1440-zh", width: 1440, height: 900, mobile: false, lang: "zh" },
    { id: "1440-en", width: 1440, height: 900, mobile: false, lang: "en" },
    { id: "768-zh", width: 768, height: 900, mobile: true, lang: "zh" },
    { id: "390-zh", width: 390, height: 844, mobile: true, lang: "zh" },
  ];
  try {
    for (const c of cases) {
      const context = await browser.newContext({
        viewport: { width: c.width, height: c.height },
        isMobile: c.mobile,
        hasTouch: c.mobile,
        ...(c.mobile ? { userAgent: UA_ANDROID } : {}),
        serviceWorkers: "block",
        locale: c.lang === "en" ? "en-US" : "zh-CN",
        reducedMotion: "reduce",
      });
      await installDemoRoute(context);
      await context.addInitScript(({ lg }) => {
        localStorage.clear();
        localStorage.setItem("duomu.lang", JSON.stringify(lg));
        localStorage.setItem("duomu.theme", JSON.stringify("light"));
        localStorage.removeItem("duomu.skin");
      }, { lg: c.lang });
      const page = await context.newPage();
      await page.route("**/demo.js", (route) => route.fulfill({ contentType: "text/javascript", body: demoWithStopped }));
      const errors = [];
      page.on("pageerror", (error) => errors.push(error.message));
      await page.goto("http://collie-test.local/?lark-r2#/duomu", { waitUntil: "networkidle" });
      await page.locator("#app:not([hidden])").waitFor({ state: "visible" });
      if (c.mobile && c.width >= 600 && await page.locator("#app.sidebar-collapsed").count()) {
        await page.locator(".sidebar-toggle").tap();
        await page.locator(".side").waitFor({ state: "visible" });
      } else if (c.mobile && c.width < 600 && !(await page.locator("#session-sidebar").isVisible().catch(() => false))) {
        await page.locator("#v-duomu .back").tap();
        await page.locator("body.mob-drawer-open #session-sidebar").waitFor({ state: "visible" });
      }
      await page.waitForSelector("#side-groups .group");
      await view(page, "status");
      await page.waitForTimeout(150);
      await page.evaluate(() => {
        document.querySelectorAll("#side-groups > .group").forEach((d) => { d.open = false; });
      });
      await page.waitForTimeout(50);

      const m = await page.evaluate(() => {
        const glyphRect = (el) => {
          const walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
          const node = walker.nextNode();
          if (!node || !node.textContent.trim()) return el.getBoundingClientRect();
          const range = document.createRange();
          range.selectNodeContents(node);
          const rs = [...range.getClientRects()];
          return rs.length ? { top: Math.min(...rs.map((x) => x.top)), bottom: Math.max(...rs.map((x) => x.bottom)) } : el.getBoundingClientRect();
        };
        const groups = [...document.querySelectorAll("#side-groups > .group")].filter((el) => el.checkVisibility());
        return groups.map((g) => {
          const sum = g.querySelector(":scope > summary");
          const h2 = sum.querySelector(":scope > h2");
          const gname = h2.querySelector(".gname");
          const ico = h2.querySelector(":scope > :is(.gico, .src-logo)");
          const cnt = h2.querySelector(":scope > .count:not(.count-dual)");
          const hcs = getComputedStyle(h2);
          const acs = getComputedStyle(h2, "::after");
          const sr = sum.getBoundingClientRect();
          const hr = h2.getBoundingClientRect();
          const ir = ico.getBoundingClientRect();
          const nr = gname.getBoundingClientRect();
          const tr = glyphRect(gname);
          const cr = cnt ? cnt.getBoundingClientRect() : null;
          const h2Gap = parseFloat(hcs.columnGap) || 0;
          return {
            fold: g.dataset.fold,
            isProj: g.classList.contains("proj"),
            fontSize: hcs.fontSize,
            fontWeight: hcs.fontWeight,
            letterSpacing: hcs.letterSpacing,
            textTransform: hcs.textTransform,
            color: hcs.color,
            lineHeight: hcs.lineHeight,
            h2Gap,
            chevPos: acs.position,
            chevMarginLeft: parseFloat(acs.marginLeft) || 0,
            nameToCount: cr ? +(cr.left - nr.right).toFixed(2) : null,
            icoH: +ir.height.toFixed(1),
            icoMidX: +(ir.left + ir.width / 2).toFixed(1),
            nameX: +nr.left.toFixed(1),
            sumH: +sr.height.toFixed(2),
            h2H: +hr.height.toFixed(2),
            textTop: +tr.top.toFixed(2),
            textBottom: +tr.bottom.toFixed(2),
          };
        });
      });

      const folds = m.map((r) => r.fold);
      for (const need of ["status:pinned", "lark:tasks", "status:going", "status:recent", "status:stopped", "status:archived"]) {
        assert.ok(folds.includes(need), `${c.id}: expected group ${need} in ${folds}`);
      }
      const ref = m.find((r) => r.fold === "status:pinned");
      for (const row of m) {
        assert.equal(row.fontSize, ref.fontSize, `${c.id} ${row.fold}: font-size matches 置顶 (${row.fontSize} vs ${ref.fontSize})`);
        assert.equal(row.fontWeight, ref.fontWeight, `${c.id} ${row.fold}: font-weight matches 置顶`);
        assert.equal(row.letterSpacing, ref.letterSpacing, `${c.id} ${row.fold}: letter-spacing matches 置顶`);
        assert.equal(row.textTransform, ref.textTransform, `${c.id} ${row.fold}: text-transform matches 置顶`);
        assert.equal(row.color, ref.color, `${c.id} ${row.fold}: color matches 置顶`);
        assert.equal(row.lineHeight, ref.lineHeight, `${c.id} ${row.fold}: line-height matches 置顶 (${row.lineHeight} vs ${ref.lineHeight})`);
        assert.equal(row.h2Gap, 0, `${c.id} ${row.fold}: h2 uses no extra flex gap`);
        assert.equal(row.chevPos, "static", `${c.id} ${row.fold}: chevron flows inline after count`);
        assert.equal(row.chevMarginLeft, ref.chevMarginLeft, `${c.id} ${row.fold}: chevron margin matches 置顶`);
        assert.equal(row.icoH, ref.icoH, `${c.id} ${row.fold}: icon height matches 置顶 (${row.icoH} vs ${ref.icoH})`);
        assert.ok(Math.abs(row.icoMidX - ref.icoMidX) <= 0.6, `${c.id} ${row.fold}: icon centers on shared column (${row.icoMidX} vs ${ref.icoMidX})`);
        assert.ok(Math.abs(row.nameX - ref.nameX) <= 0.6, `${c.id} ${row.fold}: name starts on shared column (${row.nameX} vs ${ref.nameX})`);
        if (row.nameToCount !== null) {
          assert.ok(Math.abs(row.nameToCount - 4) <= 0.5, `${c.id} ${row.fold}: plain count sits 4px after name (${row.nameToCount})`);
        }
        assert.equal(row.isProj, false, `${c.id} ${row.fold}: section heading must not carry .proj`);
      }
      // Single-line adjacent collapsed headings share identical summary height and vertical rhythm.
      const singleLine = (r) => r.h2H <= parseFloat(ref.lineHeight) + 1;
      const pitches = [];
      const gaps = [];
      for (let i = 1; i < m.length; i++) {
        if (!singleLine(m[i - 1]) || !singleLine(m[i])) continue;
        assert.ok(Math.abs(m[i].sumH - ref.sumH) <= 0.5, `${c.id} ${m[i].fold}: summary height matches 置顶 (${m[i].sumH} vs ${ref.sumH})`);
        pitches.push({ pair: `${m[i - 1].fold}->${m[i].fold}`, v: +(m[i].textTop - m[i - 1].textTop).toFixed(2) });
        gaps.push({ pair: `${m[i - 1].fold}->${m[i].fold}`, v: +(m[i].textTop - m[i - 1].textBottom).toFixed(2) });
      }
      assert.ok(pitches.length >= 4, `${c.id}: measured multiple single-line adjacent pairs`);
      const pitchVals = pitches.map((p) => p.v);
      const gapVals = gaps.map((g) => g.v);
      assert.ok(Math.max(...pitchVals) - Math.min(...pitchVals) <= 1, `${c.id}: adjacent row pitch must be equal (${JSON.stringify(pitches)})`);
      assert.ok(Math.max(...gapVals) - Math.min(...gapVals) <= 1, `${c.id}: adjacent visual gaps must be equal (${JSON.stringify(gaps)})`);

      // Expanding 已归档 keeps its heading height unchanged and keeps 删除全部归档 level.
      await page.locator('#side-groups > .group[data-fold="status:archived"] > summary').click();
      await page.waitForSelector("[data-archive-delete]", { timeout: 5000 });
      const openArch = await page.evaluate(() => {
        const g = document.querySelector('#side-groups > .group[data-fold="status:archived"]');
        const s = g.querySelector(":scope > summary");
        const h = s.querySelector(":scope > h2");
        const b = g.querySelector(":scope > [data-archive-delete]");
        const hr = h.getBoundingClientRect();
        const br = b.getBoundingClientRect();
        return {
          lh: getComputedStyle(h).lineHeight,
          sumH: +s.getBoundingClientRect().height.toFixed(2),
          dy: +Math.abs((hr.top + hr.height / 2) - (br.top + br.height / 2)).toFixed(2),
        };
      });
      assert.equal(openArch.lh, ref.lineHeight, `${c.id}: expanded 已归档 keeps normal line-height`);
      assert.ok(Math.abs(openArch.sumH - ref.sumH) <= 0.5, `${c.id}: expanded 已归档 keeps normal summary height`);
      assert.ok(openArch.dy <= 1, `${c.id}: 删除全部归档 sits level with 已归档 (dy=${openArch.dy})`);
      assert.deepEqual(errors, []);
      await context.close();
    }
  } finally {
    await browser.close();
  }
});

test("section heading hit areas fill blank gaps without overlapping rows, and Feishu heading keeps non-select and focus ring", { skip: !hasBrowser }, async () => {
  const browser = await launchBrowser();
  try {
    // 1. Desktop (1440 and 960) elementFromPoint sweep: Feishu & archived headings reach ~36px,
    //    archive delete button reaches >=36px and owns the right edge exclusively, and neither
    //    bleeds into the previous group or the first archived session row.
    for (const [id, w, h] of [["1440", 1440, 900], ["960", 960, 900]]) {
      const { context, page, errors } = await openDemo(browser, [w, h, false]);
      await view(page, "status");
      await page.waitForTimeout(150);

      // Collapse every group so all section headings sit in one column, then measure hit spans.
      await page.evaluate(() => {
        for (const g of document.querySelectorAll("#side-groups > details.group")) g.open = false;
      });
      await page.waitForTimeout(80);
      const collapsedHits = await page.evaluate(() => {
        const sweep = (x, y0, y1, match) => {
          let first = null, last = null, count = 0;
          for (let y = y0; y <= y1; y += 0.5) {
            const el = document.elementFromPoint(x, y);
            if (el && match(el)) {
              if (first === null) first = y;
              last = y;
              count++;
            }
          }
          return { first, last, span: first !== null ? +(last - first + 0.5).toFixed(2) : 0, count };
        };
        const out = {};
        for (const fold of ["status:pinned", "lark:tasks", "status:going", "status:recent", "status:archived"]) {
          const g = document.querySelector(`#side-groups > .group[data-fold="${fold}"]`);
          const s = g.querySelector(":scope > summary");
          const prev = g.previousElementSibling;
          const next = g.nextElementSibling;
          const sr = s.getBoundingClientRect();
          const x = Math.round(sr.left + 40);
          const sw = sweep(x, Math.floor(sr.top - 20), Math.ceil(sr.bottom + 10), (el) => s.contains(el));
          const pr = prev?.getBoundingClientRect();
          const nr = next?.getBoundingClientRect();
          const abovePrev = pr ? document.elementFromPoint(x, pr.bottom - 1) : null;
          const belowNext = nr ? document.elementFromPoint(x, sr.bottom + 1) : null;
          out[fold] = {
            ...sw,
            prevHitOwn: Boolean(abovePrev && prev.contains(abovePrev) && !s.contains(abovePrev)),
            belowDoesNotHitSelf: Boolean(!belowNext || !s.contains(belowNext)),
          };
        }
        return out;
      });
      assert.ok(collapsedHits["lark:tasks"].span >= 35.5, `${id} lark:tasks hit span >= 35.5 (${collapsedHits["lark:tasks"].span})`);
      assert.ok(collapsedHits["status:archived"].span >= 35.5, `${id} status:archived hit span >= 35.5 (${collapsedHits["status:archived"].span})`);
      for (const fold of ["status:pinned", "lark:tasks", "status:going", "status:recent", "status:archived"]) {
        assert.ok(collapsedHits[fold].span >= 35.5, `${id} ${fold}: hit span >= 35.5 (${collapsedHits[fold].span})`);
        assert.equal(collapsedHits[fold].prevHitOwn, true, `${id} ${fold}: does not steal previous group hit`);
        assert.equal(collapsedHits[fold].belowDoesNotHitSelf, true, `${id} ${fold}: does not bleed past summary bottom`);
      }

      // Open 已归档 and sweep both the left summary and the right delete button with elementFromPoint.
      await page.locator('#side-groups > .group[data-fold="status:archived"] > summary').click();
      await page.waitForSelector("[data-archive-delete]", { timeout: 5000 });
      await page.waitForTimeout(80);
      const openHit = await page.evaluate(() => {
        const g = document.querySelector('#side-groups > .group[data-fold="status:archived"]');
        const prev = g.previousElementSibling;
        const s = g.querySelector(":scope > summary");
        const btn = g.querySelector(":scope > [data-archive-delete]");
        const firstItem = g.querySelector(":scope > .list .item");
        const gr = g.getBoundingClientRect();
        const pr = prev.getBoundingClientRect();
        const sr = s.getBoundingClientRect();
        const br = btn.getBoundingClientRect();
        const ir = firstItem.getBoundingClientRect();
        const sweep = (x, y0, y1, match) => {
          let first = null, last = null;
          for (let y = y0; y <= y1; y += 0.5) {
            const el = document.elementFromPoint(x, y);
            if (el && match(el)) {
              if (first === null) first = y;
              last = y;
            }
          }
          return { first, last, span: first !== null ? +(last - first + 0.5).toFixed(2) : 0 };
        };
        const sx = Math.round(sr.left + 40);
        const bx = Math.round(br.left + br.width / 2);
        const rx = Math.floor(gr.right - 2);
        const bcy = br.top + br.height / 2;
        const isBtn = (el) => el === btn || btn.contains(el);
        const isItem = (el) => el === firstItem || firstItem.contains(el);
        return {
          sumSweep: sweep(sx, Math.floor(pr.bottom - 4), Math.ceil(ir.top + 6), (el) => s.contains(el)),
          btnSweep: sweep(bx, Math.floor(pr.bottom - 4), Math.ceil(ir.top + 6), isBtn),
          rightEdgeSweep: sweep(rx, Math.floor(pr.bottom - 4), Math.ceil(ir.top + 6), isBtn),
          btnCenterUp15IsBtn: isBtn(document.elementFromPoint(bx, bcy - 15)),
          btnNearBottomIsBtn: isBtn(document.elementFromPoint(bx, ir.top - 1)),
          btnPrevRowNotStolen: Boolean(document.elementFromPoint(bx, pr.bottom - 1) && prev.contains(document.elementFromPoint(bx, pr.bottom - 1))),
          firstItemTopIsItem: isItem(document.elementFromPoint(bx, ir.top + 1)),
          firstItemMidIsItem: isItem(document.elementFromPoint(bx, ir.top + 6)),
          firstItemLeftIsItem: isItem(document.elementFromPoint(sx, ir.top + 1)),
          rightEdgeNotSummary: !s.contains(document.elementFromPoint(rx, bcy)),
        };
      });
      assert.ok(openHit.sumSweep.span >= 35.5, `${id}: open archived summary hit span >= 35.5 (${openHit.sumSweep.span})`);
      assert.ok(openHit.btnSweep.span >= 36, `${id}: archive delete hit span >= 36 (${openHit.btnSweep.span})`);
      assert.ok(openHit.rightEdgeSweep.span >= 36, `${id}: right edge exclusively hits delete button (${openHit.rightEdgeSweep.span})`);
      assert.equal(openHit.btnCenterUp15IsBtn, true, `${id}: 15px above delete button center still hits delete button`);
      assert.equal(openHit.btnNearBottomIsBtn, true, `${id}: blank space above first archived row hits delete button`);
      assert.equal(openHit.btnPrevRowNotStolen, true, `${id}: delete button does not steal previous group`);
      assert.equal(openHit.firstItemTopIsItem, true, `${id}: first archived session top under delete button stays clickable`);
      assert.equal(openHit.firstItemMidIsItem, true, `${id}: first archived session body stays clickable`);
      assert.equal(openHit.firstItemLeftIsItem, true, `${id}: first archived session left stays clickable`);
      assert.equal(openHit.rightEdgeNotSummary, true, `${id}: right edge belongs exclusively to delete button`);

      // 2. Feishu task fold drag-selection & keyboard focus-visible in all view (matching origin/main).
      await view(page, "all");
      await page.waitForTimeout(150);
      const larkNameBox = await page.evaluate(() => {
        const s = document.querySelector("#side-groups > .group.lark-task-fold > summary");
        const n = s.querySelector(".gname");
        const r = n.getBoundingClientRect();
        return { x0: r.left + 2, x1: r.right - 2, y: r.top + r.height / 2, userSelect: getComputedStyle(s).userSelect };
      });
      assert.equal(larkNameBox.userSelect, "none", `${id}: Feishu summary disables text selection`);
      await page.mouse.move(larkNameBox.x0, larkNameBox.y);
      await page.mouse.down();
      await page.mouse.move(larkNameBox.x1, larkNameBox.y, { steps: 8 });
      await page.mouse.up();
      const selected = await page.evaluate(() => window.getSelection()?.toString() || "");
      assert.equal(selected, "", `${id}: dragging across Feishu heading selects no text (got ${JSON.stringify(selected)})`);

      // Keyboard focus in all view restores the 2px inset focus ring instead of browser default outline.
      await page.locator("#side-groups > .group.lark-task-fold > summary").focus();
      await page.keyboard.press("Enter");
      await page.waitForTimeout(40);
      const focusStyle = await page.evaluate(() => {
        const s = document.querySelector("#side-groups > .group.lark-task-fold > summary");
        const cs = getComputedStyle(s);
        return { active: document.activeElement === s, outlineStyle: cs.outlineStyle, boxShadow: cs.boxShadow, radius: cs.borderRadius };
      });
      assert.equal(focusStyle.active, true, `${id}: Feishu summary stays focused after Enter`);
      assert.equal(focusStyle.outlineStyle, "none", `${id}: Feishu summary suppresses browser default outline`);
      assert.match(focusStyle.boxShadow, /inset/i, `${id}: Feishu summary keeps inset focus ring (${focusStyle.boxShadow})`);
      assert.match(focusStyle.boxShadow, /2px/, `${id}: Feishu summary focus ring is 2px (${focusStyle.boxShadow})`);

      assert.deepEqual(errors, []);
      await context.close();
    }

    // 3. Coarse pointer (768 foldable & 390 phone) keeps 44px touch hits and non-select on Feishu heading.
    for (const [id, w, h] of [["768", 768, 900], ["390", 390, 844]]) {
      const { context, page, errors } = await openDemo(browser, [w, h, true]);
      await view(page, "status");
      await page.waitForTimeout(150);
      const larkTouch = await page.evaluate(() => {
        const s = document.querySelector("#side-groups > .group.lark-task-fold > summary");
        return { h: +s.getBoundingClientRect().height.toFixed(1), userSelect: getComputedStyle(s).userSelect };
      });
      assert.ok(larkTouch.h >= TOUCH, `${id}: Feishu summary keeps 44px touch height (${larkTouch.h})`);
      assert.equal(larkTouch.userSelect, "none", `${id}: Feishu summary keeps user-select: none`);
      await page.locator('#side-groups > .group[data-fold="status:archived"] > summary').click();
      await page.waitForSelector("[data-archive-delete]", { timeout: 5000 });
      await page.waitForTimeout(80);
      const archTouch = await page.evaluate(() => {
        const g = document.querySelector('#side-groups > .group[data-fold="status:archived"]');
        const s = g.querySelector(":scope > summary");
        const btn = g.querySelector(":scope > [data-archive-delete]");
        const firstItem = g.querySelector(":scope > .list .item");
        const sr = s.getBoundingClientRect(), br = btn.getBoundingClientRect(), ir = firstItem.getBoundingClientRect();
        const bx = Math.round(br.left + br.width / 2);
        let first = null, last = null;
        for (let y = Math.floor(sr.top - 4); y <= Math.ceil(ir.top + 4); y += 0.5) {
          const el = document.elementFromPoint(bx, y);
          if (el && (el === btn || btn.contains(el))) {
            if (first === null) first = y;
            last = y;
          }
        }
        const atItem = document.elementFromPoint(bx, ir.top + 1);
        return {
          sumH: +sr.height.toFixed(1),
          btnSpan: first !== null ? +(last - first + 0.5).toFixed(1) : 0,
          itemClickable: Boolean(atItem && (atItem === firstItem || firstItem.contains(atItem))),
        };
      });
      assert.ok(archTouch.sumH >= TOUCH, `${id}: archived summary keeps 44px touch height (${archTouch.sumH})`);
      assert.ok(archTouch.btnSpan >= 43.5, `${id}: archive delete button keeps ~44px touch hit (${archTouch.btnSpan})`);
      assert.equal(archTouch.itemClickable, true, `${id}: first archived session remains clickable under delete button`);
      assert.deepEqual(errors, []);
      await context.close();
    }
  } finally {
    await browser.close();
  }
});

test("every section heading text center hits itself across 1440/960/768/390/360 with mouse and touch", { skip: !hasBrowser }, async () => {
  const originalDemo = readFileSync(path.join(demoDir, "demo.js"), "utf8");
  const stoppedMarker = 'return p.endsWith("/counts") ? json({ stopped: 0, archived: sessions.length, archived_total: demoArchives.size })';
  assert.ok(originalDemo.includes(stoppedMarker), "demo lifecycle counts injection point exists");
  const demoWithStopped = originalDemo.replace(
    stoppedMarker,
    'return p.endsWith("/counts") ? json({ stopped: 5225, archived: sessions.length, archived_total: demoArchives.size })',
  );
  const browser = await launchBrowser();
  const matrix = [
    [1440, 900],
    [960, 900],
    [768, 900],
    [390, 844],
    [360, 800],
  ];
  try {
    for (const [w, h] of matrix) {
      for (const touch of [false, true]) {
        const tag = `${w}x${h}-${touch ? "touch" : "mouse"}`;
        const context = await browser.newContext({
          viewport: { width: w, height: h },
          isMobile: touch,
          hasTouch: touch,
          serviceWorkers: "block",
          locale: "zh-CN",
          reducedMotion: "reduce",
        });
        await installDemoRoute(context);
        const page = await context.newPage();
        await page.route("**/demo.js", (route) => route.fulfill({ contentType: "text/javascript", body: demoWithStopped }));
        const errors = [];
        page.on("pageerror", (error) => errors.push(error.message));
        await page.goto("http://collie-test.local/?lark-r2#/duomu", { waitUntil: "networkidle" });
        await page.locator("#app:not([hidden])").waitFor({ state: "visible" });
        if (!(await page.locator("#session-sidebar").isVisible().catch(() => false))) {
          const toggle = page.locator("#v-duomu .sidebar-toggle");
          const back = page.locator("#v-duomu .back");
          if (await toggle.isVisible().catch(() => false)) {
            if (touch) await toggle.tap();
            else await toggle.click();
            await page.locator("#session-sidebar").waitFor({ state: "visible" });
          } else {
            if (touch) await back.tap();
            else await back.click();
            await page.locator("body.mob-drawer-open #session-sidebar").waitFor({ state: "visible" });
          }
        }
        await page.waitForSelector("#side-groups .group");
        await page.evaluate(() => { document.querySelector(".demo-badge")?.remove(); });
        await view(page, "status");
        await page.waitForTimeout(120);

        // Collapse every group through its summary click handler so app fold state stays in sync.
        await page.evaluate(() => {
          for (const g of document.querySelectorAll("#side-groups > details.group[open]")) {
            g.querySelector(":scope > summary")?.click();
          }
        });
        await page.waitForTimeout(60);
        const collapsedHits = await page.evaluate(() => {
          const rows = [];
          for (const g of document.querySelectorAll("#side-groups > details.group")) {
            if (!g.checkVisibility()) continue;
            g.scrollIntoView({ block: "center" });
            const s = g.querySelector(":scope > summary");
            const n = s.querySelector(".gname");
            const r = n.getBoundingClientRect();
            const el = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
            const hitGroup = el?.closest("#side-groups > details.group")?.dataset.fold || null;
            rows.push({
              fold: g.dataset.fold,
              hitSelf: Boolean(el && s.contains(el)),
              hitGroup,
              gapVar: getComputedStyle(g).getPropertyValue("--group-gap-top").trim(),
              marginTop: getComputedStyle(g).marginTop,
            });
          }
          return rows;
        });
        assert.ok(collapsedHits.length >= 6, `${tag}: rendered section groups (${collapsedHits.length})`);
        for (const r of collapsedHits) {
          assert.equal(r.hitSelf, true, `${tag} ${r.fold}: text center must hit itself, got ${r.hitGroup} (gap=${r.gapVar}, mt=${r.marginTop})`);
          assert.equal(parseFloat(r.gapVar), parseFloat(r.marginTop), `${tag} ${r.fold}: --group-gap-top (${r.gapVar}) matches margin-top (${r.marginTop})`);
        }

        // Open 已归档: verify previous heading (已停止) is not stolen by 已归档 or its delete button,
        // and the delete button does not invade the previous row or first archived session.
        const archSum = page.locator('#side-groups > .group[data-fold="status:archived"] > summary');
        await archSum.scrollIntoViewIfNeeded();
        await archSum.click();
        await page.waitForSelector("[data-archive-delete]", { timeout: 5000 });
        await page.waitForTimeout(60);
        const openCheck = await page.evaluate(() => {
          const g = document.querySelector('#side-groups > .group[data-fold="status:archived"]');
          const prev = g.previousElementSibling;
          g.scrollIntoView({ block: "center" });
          const ps = prev.querySelector(":scope > summary");
          const pn = ps.querySelector(".gname");
          const s = g.querySelector(":scope > summary");
          const n = s.querySelector(".gname");
          const btn = g.querySelector(":scope > [data-archive-delete]");
          const firstItem = g.querySelector(":scope > .list .item");
          const pnr = pn.getBoundingClientRect();
          const pr = prev.getBoundingClientRect();
          const nr = n.getBoundingClientRect();
          const br = btn.getBoundingClientRect();
          const ir = firstItem.getBoundingClientRect();
          const bx = Math.round(br.left + br.width / 2);
          const atPrevText = document.elementFromPoint(pnr.left + pnr.width / 2, pnr.top + pnr.height / 2);
          const atPrevRight = document.elementFromPoint(bx, pr.bottom - 1);
          const atArchText = document.elementFromPoint(nr.left + nr.width / 2, nr.top + nr.height / 2);
          const atBtn = document.elementFromPoint(bx, br.top + br.height / 2);
          const atFirstItem = document.elementFromPoint(bx, ir.top + 1);
          return {
            prevFold: prev.dataset.fold,
            prevTextHitsPrev: Boolean(atPrevText && ps.contains(atPrevText)),
            prevTextGot: atPrevText?.closest("button, details.group")?.dataset?.fold || atPrevText?.tagName || null,
            prevRightNotBtn: Boolean(atPrevRight && !(atPrevRight === btn || btn.contains(atPrevRight)) && prev.contains(atPrevRight)),
            archTextHitsArch: Boolean(atArchText && s.contains(atArchText)),
            btnCenterHitsBtn: Boolean(atBtn && (atBtn === btn || btn.contains(atBtn))),
            firstItemSafe: Boolean(atFirstItem && (atFirstItem === firstItem || firstItem.contains(atFirstItem))),
          };
        });
        assert.equal(openCheck.prevTextHitsPrev, true, `${tag}: ${openCheck.prevFold} text center still hits itself when archived is open (got ${openCheck.prevTextGot})`);
        assert.equal(openCheck.prevRightNotBtn, true, `${tag}: archive delete button does not invade ${openCheck.prevFold} above`);
        assert.equal(openCheck.archTextHitsArch, true, `${tag}: archived text center hits itself`);
        assert.equal(openCheck.btnCenterHitsBtn, true, `${tag}: archive delete button center hits button`);
        assert.equal(openCheck.firstItemSafe, true, `${tag}: first archived session below delete button stays clickable`);

        // Real-mouse drawer regression checks at 390x844 fine pointer:
        // clicking 置顶/已停止/已停止-right must never open 飞书/已归档/删除确认框,
        // and the last row of an expanded 置顶 stays clickable 1/3/6px above its bottom.
        if (w === 390 && !touch) {
          const collapseAll = () => page.evaluate(() => {
            for (const g of document.querySelectorAll("#side-groups > details.group[open]")) {
              g.querySelector(":scope > summary")?.click();
            }
          });
          await collapseAll();
          await page.waitForTimeout(40);
          const pinPt = await page.evaluate(() => {
            const g = document.querySelector('#side-groups > .group[data-fold="status:pinned"]');
            g.scrollIntoView({ block: "center" });
            const r = g.querySelector(":scope > summary .gname").getBoundingClientRect();
            return { x: r.left + r.width / 2, y: r.top + r.height / 2 };
          });
          await page.mouse.click(pinPt.x, pinPt.y);
          await page.waitForTimeout(40);
          const afterPin = await page.evaluate(() => ({
            pinOpen: document.querySelector('#side-groups > .group[data-fold="status:pinned"]').open,
            larkOpen: document.querySelector('#side-groups > .group[data-fold="lark:tasks"]').open,
          }));
          assert.deepEqual(afterPin, { pinOpen: true, larkOpen: false }, `${tag}: clicking 置顶 opens 置顶, not 飞书`);

          // Last row of expanded 置顶: 1/3/6px above its bottom must hit that session, not 飞书.
          const lastPinRow = await page.evaluate(() => {
            const pin = document.querySelector('#side-groups > .group[data-fold="status:pinned"]');
            const items = [...pin.querySelectorAll(":scope > .list .item")];
            const last = items[items.length - 1];
            last.scrollIntoView({ block: "center" });
            const r = last.getBoundingClientRect();
            const x = Math.round(r.left + r.width / 2);
            return [1, 3, 6].map((dy) => {
              const el = document.elementFromPoint(x, r.bottom - dy);
              return { dy, hitsItem: Boolean(el && (el === last || last.contains(el))), got: el?.closest("details.group")?.dataset?.fold || el?.tagName };
            });
          });
          for (const pt of lastPinRow) {
            assert.equal(pt.hitsItem, true, `${tag}: last pinned session bottom-${pt.dy}px must hit itself (got ${pt.got})`);
          }

          // Collapse all, click 已停止 text center -> opens 已停止, not 已归档.
          await collapseAll();
          await page.waitForTimeout(40);
          const stopPt = await page.evaluate(() => {
            const g = document.querySelector('#side-groups > .group[data-fold="status:stopped"]');
            g.scrollIntoView({ block: "center" });
            const r = g.querySelector(":scope > summary .gname").getBoundingClientRect();
            return { x: r.left + r.width / 2, y: r.top + r.height / 2 };
          });
          await page.mouse.click(stopPt.x, stopPt.y);
          await page.waitForTimeout(40);
          const afterStop = await page.evaluate(() => ({
            stopOpen: document.querySelector('#side-groups > .group[data-fold="status:stopped"]').open,
            archOpen: document.querySelector('#side-groups > .group[data-fold="status:archived"]').open,
          }));
          assert.deepEqual(afterStop, { stopOpen: true, archOpen: false }, `${tag}: clicking 已停止 opens 已停止, not 已归档`);

          // Collapse all, open 已归档, click right side of 已停止 (aligned with delete button left+8, stopTop+11):
          // must open 已停止 and never trigger the delete-all-archived confirm dialog.
          await collapseAll();
          await page.locator('#side-groups > .group[data-fold="status:archived"] > summary').click();
          await page.waitForSelector("[data-archive-delete]", { timeout: 5000 });
          await page.waitForTimeout(40);
          const stopRightPt = await page.evaluate(() => {
            const stop = document.querySelector('#side-groups > .group[data-fold="status:stopped"]');
            const btn = document.querySelector('#side-groups > .group[data-fold="status:archived"] > [data-archive-delete]');
            stop.scrollIntoView({ block: "center" });
            const sr = stop.querySelector(":scope > summary").getBoundingClientRect();
            const br = btn.getBoundingClientRect();
            return { x: br.left + 8, y: sr.top + 11 };
          });
          await page.mouse.click(stopRightPt.x, stopRightPt.y);
          await page.waitForTimeout(60);
          const afterStopRight = await page.evaluate(() => ({
            stopOpen: document.querySelector('#side-groups > .group[data-fold="status:stopped"]').open,
            askOpen: Boolean(document.querySelector("#ask")?.open),
          }));
          assert.deepEqual(afterStopRight, { stopOpen: true, askOpen: false }, `${tag}: clicking right of 已停止 must not trigger delete-all-archived dialog`);
        }

        assert.deepEqual(errors, []);
        await context.close();
      }
    }

    // Kami skin + ?lark-offline at 390x844 mouse drawer: offline dot center must hit the dot itself, not 进行中.
    const kamiCtx = await browser.newContext({
      viewport: { width: 390, height: 844 },
      isMobile: false,
      hasTouch: false,
      serviceWorkers: "block",
      locale: "zh-CN",
      reducedMotion: "reduce",
    });
    await installDemoRoute(kamiCtx);
    await kamiCtx.addInitScript(() => { localStorage.setItem("duomu.skin", "kami"); });
    const kamiPage = await kamiCtx.newPage();
    await kamiPage.route("**/demo.js", (route) => route.fulfill({ contentType: "text/javascript", body: demoWithStopped }));
    await kamiPage.goto("http://collie-test.local/?lark-offline#/duomu", { waitUntil: "networkidle" });
    await kamiPage.locator("#app:not([hidden])").waitFor({ state: "visible" });
    if (!(await kamiPage.locator("#session-sidebar").isVisible().catch(() => false))) {
      await kamiPage.locator("#v-duomu .back").click();
      await kamiPage.locator("body.mob-drawer-open #session-sidebar").waitFor({ state: "visible" });
    }
    await kamiPage.waitForSelector("#side-groups .group");
    await kamiPage.evaluate(() => { document.querySelector(".demo-badge")?.remove(); });
    await view(kamiPage, "status");
    await kamiPage.waitForTimeout(120);
    await kamiPage.evaluate(() => {
      for (const g of document.querySelectorAll("#side-groups > details.group")) g.open = false;
    });
    await kamiPage.waitForTimeout(50);
    const kamiDot = await kamiPage.evaluate(() => {
      const dot = document.querySelector("#side-groups > .group.lark-task-fold .dot.lark-conn-down");
      dot.scrollIntoView({ block: "center" });
      const r = dot.getBoundingClientRect();
      const el = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
      return { hitDot: el === dot, got: el?.closest("details.group")?.dataset?.fold || el?.className || null };
    });
    assert.equal(kamiDot.hitDot, true, `390x844-mouse kami offline dot center must hit dot itself (got ${kamiDot.got})`);
    await kamiCtx.close();
  } finally {
    await browser.close();
  }
});

test("Feishu task fold uses the agent-count capsule inline and sidebar/inbox columns align within 0.5px", { skip: !hasBrowser }, async () => {
  const browser = await launchBrowser();
  try {
    const original = readFileSync(path.join(demoDir, "demo.js"), "utf8");
    const stoppedMarker = 'return p.endsWith("/counts") ? json({ stopped: 0, archived: sessions.length, archived_total: demoArchives.size })';
    assert.ok(original.includes(stoppedMarker), "demo counts injection point exists");
    const demoWithStopped = original.replace(
      stoppedMarker,
      'return p.endsWith("/counts") ? json({ stopped: 5225, archived: sessions.length, archived_total: demoArchives.size })',
    );
    const UA_ANDROID = "Mozilla/5.0 (Linux; Android 15; SM-S921B) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Mobile Safari/537.36";

    const cases = [
      { tag: "360-zh", width: 360, height: 800, mobile: true, lang: "zh", fold: false },
      { tag: "390-zh", width: 390, height: 844, mobile: true, lang: "zh", fold: false },
      { tag: "390-en", width: 390, height: 844, mobile: true, lang: "en", fold: false },
      { tag: "710-fold-268-zh", width: 710, height: 840, mobile: true, lang: "zh", fold: true, sideW: 268 },
      { tag: "710-fold-320-zh", width: 710, height: 840, mobile: true, lang: "zh", fold: true, sideW: 320 },
      { tag: "710-fold-330-zh", width: 710, height: 840, mobile: true, lang: "zh", fold: true, sideW: 330 },
      { tag: "710-fold-320-en", width: 710, height: 840, mobile: true, lang: "en", fold: true, sideW: 320 },
      { tag: "720-fold-222-zh", width: 720, height: 840, mobile: true, lang: "zh", fold: true, sideW: 222 },
      { tag: "768-fold-320-zh", width: 768, height: 1024, mobile: true, lang: "zh", fold: true, sideW: 320 },
      { tag: "960-zh", width: 960, height: 900, mobile: false, lang: "zh", fold: false },
      { tag: "1440-zh", width: 1440, height: 900, mobile: false, lang: "zh", fold: false },
      { tag: "1440-en", width: 1440, height: 900, mobile: false, lang: "en", fold: false },
    ];

    const spread = (xs) => (xs.length ? Math.max(...xs) - Math.min(...xs) : 0);

    for (const c of cases) {
      const ctx = await browser.newContext({
        viewport: { width: c.width, height: c.height },
        isMobile: c.mobile,
        hasTouch: c.mobile,
        ...(c.mobile ? { userAgent: UA_ANDROID } : {}),
        serviceWorkers: "block",
        locale: c.lang === "en" ? "en-US" : "zh-CN",
        reducedMotion: "reduce",
      });
      await installDemoRoute(ctx);
      await ctx.addInitScript(({ lg }) => {
        localStorage.setItem("duomu.lang", JSON.stringify(lg));
        localStorage.setItem("duomu.theme", JSON.stringify("light"));
      }, { lg: c.lang });
      const page = await ctx.newPage();
      const errors = [];
      page.on("pageerror", (e) => errors.push(e.message));
      await page.route("**/demo.js", (route) => route.fulfill({ contentType: "text/javascript", body: demoWithStopped }));
      await page.goto("http://collie-test.local/?lark-r2#/duomu", { waitUntil: "networkidle" });
      await page.locator("#app:not([hidden])").waitFor({ state: "visible" });
      if (!(await page.locator("#session-sidebar").isVisible().catch(() => false))) {
        const toggle = page.locator("#v-duomu .sidebar-toggle");
        const back = page.locator("#v-duomu .back");
        if (await toggle.isVisible().catch(() => false)) {
          if (c.mobile) await toggle.tap(); else await toggle.click();
          await page.locator("#session-sidebar").waitFor({ state: "visible" });
        } else if (await back.isVisible().catch(() => false)) {
          if (c.mobile) await back.tap(); else await back.click();
          await page.locator("body.mob-drawer-open #session-sidebar").waitFor({ state: "visible" });
        }
      }
      await page.waitForSelector("#side-groups .group.lark-task-fold");
      if (c.sideW) {
        await page.evaluate((w) => document.querySelector(".app").style.setProperty("--compact-side-w", `${w}px`), c.sideW);
        await page.waitForTimeout(40);
      }
      await page.evaluate(() => { document.querySelector(".demo-badge")?.remove(); });

      // Pin one project so nested pinned project right-edge and indent are verified too.
      await view(page, "all");
      await page.waitForTimeout(80);
      await page.evaluate(() => {
        document.querySelector("#side-groups > .group.proj:not(.lark-task-fold) .proj-act-btn[data-proj-more]")?.click();
        document.querySelector(".proj-more-pop [data-more-pin]")?.click();
      });
      await page.waitForTimeout(100);

      for (const v of ["all", "status"]) {
        await view(page, v);
        await page.waitForTimeout(100);
        const m = await page.evaluate(() => {
          const vis = (el) => Boolean(el && el.checkVisibility());
          const r = (el) => {
            if (!vis(el)) return null;
            const b = el.getBoundingClientRect();
            return { l: b.left, r: b.right, w: b.width, mid: b.left + b.width / 2 };
          };
          const navRows = ["#nav-duomu", "#nav-auto"].map((sel) => {
            const el = document.querySelector(sel);
            if (!vis(el)) return null;
            const ico = el.querySelector(":scope > .nav-ico");
            const txt = el.querySelector(":scope > .body");
            return { sel, ico: r(ico), txt: r(txt) };
          }).filter(Boolean);

          const groups = [...document.querySelectorAll("#side-groups > .group")].filter(vis).map((g) => {
            const sum = g.querySelector(":scope > summary");
            const h2 = sum?.querySelector(":scope > h2");
            const ico = h2?.querySelector(":scope > :is(.gico, .src-logo)");
            const ics = ico ? getComputedStyle(ico) : null;
            const gname = h2?.querySelector(".gname");
            const pill = h2?.querySelector(".proj-agents");
            const cnt = h2?.querySelector(":scope > .count");
            const chev = h2 ? getComputedStyle(h2, "::after") : null;
            return {
              fold: g.dataset.fold,
              isLark: g.classList.contains("lark-task-fold"),
              ico: r(ico),
              colLeft: ico ? ico.getBoundingClientRect().left - parseFloat(ics.marginLeft) : null,
              gname: r(gname),
              pill: r(pill),
              pillMarks: pill ? pill.querySelectorAll(".pa-mark").length : 0,
              pillMarksVis: pill ? vis(pill.querySelector(".pa-marks")) : false,
              pillNum: pill ? pill.querySelector(".pa-n")?.textContent?.trim() : null,
              hasPlainCount: Boolean(cnt),
              chevPos: chev?.position || null,
            };
          });

          const projMoreRights = [...document.querySelectorAll("#side-groups .group.proj:not(.lark-task-fold) > summary .proj-act-btn[data-proj-more]")]
            .filter(vis)
            .map((btn) => btn.getBoundingClientRect().right);

          const searchLeft = r(document.querySelector(".side-search-field"))?.l ?? null;
          const filterLeft = r(document.querySelector(".side-views"))?.l ?? null;
          const footPillLeft = r(document.querySelector(".side-foot .foot-status"))?.l ?? null;

          const firstItemBody = r(document.querySelector("#side-groups .group .list .item .body"))?.l ?? null;
          const moreRowLefts = [...document.querySelectorAll("#side-groups .more-row")].filter(vis)
            .map((el) => el.getBoundingClientRect().left + parseFloat(getComputedStyle(el).paddingLeft));

          return { navRows, groups, projMoreRights, searchLeft, filterLeft, footPillLeft, firstItemBody, moreRowLefts };
        });

        const tag = `${c.tag} ${v}`;
        // 1. Feishu task fold uses .proj-agents capsule flowing inline before chevron;
        //    at <=265px compact widths it shrinks to count-only so the title never clips.
        const lark = m.groups.find((g) => g.isLark);
        assert.ok(lark, `${tag}: Feishu task fold renders`);
        assert.equal(lark.hasPlainCount, false, `${tag}: Feishu task fold has no plain .count`);
        assert.ok(lark.pill, `${tag}: Feishu task fold renders .proj-agents capsule`);
        if (c.fold && c.sideW <= 265) {
          assert.equal(lark.pillMarksVis, false, `${tag}: Feishu capsule shrinks to count-only at <=265px`);
        } else {
          assert.ok(lark.pillMarks >= 1 && lark.pillMarksVis, `${tag}: Feishu task fold shows agent marks (${lark.pillMarks}, vis=${lark.pillMarksVis})`);
        }
        assert.ok(Number(lark.pillNum) >= 1, `${tag}: Feishu task fold capsule shows count (${lark.pillNum})`);
        assert.equal(lark.chevPos, "static", `${tag}: Feishu task fold chevron flows inline`);
        assert.ok(lark.pill.l - lark.gname.r >= 2 && lark.pill.l - lark.gname.r <= 24, `${tag}: Feishu capsule sits right next to title (gap=${(lark.pill.l - lark.gname.r).toFixed(2)})`);

        // 2. All top-level group heads share one icon centerline, one column left edge, and one name left edge (<= 0.5px).
        const grpMids = m.groups.map((g) => g.ico.mid);
        const grpCols = m.groups.map((g) => g.colLeft);
        const grpNames = m.groups.map((g) => g.gname.l);
        assert.ok(spread(grpMids) <= 0.5, `${tag}: group icon centerlines align <=0.5px (${grpMids.map((n) => n.toFixed(2))})`);
        assert.ok(spread(grpCols) <= 0.5, `${tag}: group icon column left edges align <=0.5px (${grpCols.map((n) => n.toFixed(2))})`);
        assert.ok(spread(grpNames) <= 0.5, `${tag}: group title left edges align <=0.5px (${grpNames.map((n) => n.toFixed(2))})`);

        // 3. Left rail aligns across search, filter, nav rows, groups, and foldable footer pill (<= 0.5px).
        const railLefts = [m.searchLeft, m.filterLeft, ...m.navRows.map((n) => n.ico.l), ...grpCols];
        if (c.fold && m.footPillLeft !== null) railLefts.push(m.footPillLeft);
        assert.ok(spread(railLefts) <= 0.5, `${tag}: left rail aligns <=0.5px (${railLefts.map((n) => n.toFixed(2))})`);

        // 4. Nav rows ALWAYS share exact icon centerline & text left with groups at every width (including 222px compact).
        const allMids = [...m.navRows.map((n) => n.ico.mid), ...grpMids];
        const allNames = [...m.navRows.map((n) => n.txt.l), ...grpNames];
        assert.ok(spread(allMids) <= 0.5, `${tag}: nav + group icon centerlines align <=0.5px (${allMids.map((n) => n.toFixed(2))})`);
        assert.ok(spread(allNames) <= 0.5, `${tag}: nav + group text left edges align <=0.5px (${allNames.map((n) => n.toFixed(2))})`);

        // 4b. From default 268px upward on foldable, nav + groups match narrow-phone 26px icon box (mid=31, txt=54).
        if (c.fold && c.sideW >= 268) {
          const duomu = m.navRows.find((n) => n.sel === "#nav-duomu");
          assert.ok(Math.abs(duomu.ico.w - 26) <= 0.5, `${tag}: #nav-duomu keeps 26px icon box (got ${duomu.ico.w.toFixed(2)})`);
          assert.ok(Math.abs(duomu.ico.mid - 31) <= 0.5, `${tag}: #nav-duomu icon mid=31 (got ${duomu.ico.mid.toFixed(2)})`);
          assert.ok(Math.abs(duomu.txt.l - 54) <= 0.5, `${tag}: #nav-duomu text left=54 (got ${duomu.txt.l.toFixed(2)})`);
        }

        // 5. All project rows (including nested pinned project) share one right [...] edge (<= 0.5px).
        if (m.projMoreRights.length >= 2) {
          assert.ok(spread(m.projMoreRights) <= 0.5, `${tag}: project [...] right edges align <=0.5px (${m.projMoreRights.map((n) => n.toFixed(2))})`);
        }

        // 6. .more-row starts at session text column (<= 0.5px).
        if (m.firstItemBody !== null && m.moreRowLefts.length) {
          for (const x of m.moreRowLefts) {
            assert.ok(Math.abs(x - m.firstItemBody) <= 0.5, `${tag}: .more-row (${x.toFixed(2)}) aligns with session text (${m.firstItemBody.toFixed(2)})`);
          }
        }
      }

      // 7. Inbox channel rail & Workbench left rail icons/labels align <= 0.5px.
      if (!c.mobile && c.width >= 1440 && c.lang === "zh") {
        await page.goto("http://collie-test.local/#/auto/inbox", { waitUntil: "networkidle" });
        await page.waitForSelector(".inbox-ch");
        const inbox = await page.evaluate(() => [...document.querySelectorAll(".inbox-ch")].filter((e) => e.checkVisibility()).map((el) => {
          const ico = el.querySelector(":scope > :is(.src-logo, svg)");
          const lbl = el.querySelector(":scope > .inbox-ch-l");
          if (!ico || !lbl) return null;
          const ir = ico.getBoundingClientRect();
          const lr = lbl.getBoundingClientRect();
          return { text: lbl.textContent.trim(), mid: ir.left + ir.width / 2, lblL: lr.left };
        }).filter(Boolean));
        assert.ok(inbox.length >= 3, `${c.tag} inbox: channels render`);
        assert.ok(spread(inbox.map((i) => i.mid)) <= 0.5, `${c.tag} inbox: icon mid aligns <=0.5px (${JSON.stringify(inbox)})`);
        assert.ok(spread(inbox.map((i) => i.lblL)) <= 0.5, `${c.tag} inbox: label left aligns <=0.5px (${JSON.stringify(inbox)})`);

        await page.goto("http://collie-test.local/#/wb", { waitUntil: "networkidle" });
        await page.waitForSelector(".wb-sidebar .wb-nav-swatch");
        const wb = await page.evaluate(() => [...document.querySelectorAll(".wb-sidebar .wb-item")].filter((e) => e.checkVisibility()).map((el) => {
          const ico = el.querySelector(":scope > :is(.wb-ico, .wb-nav-swatch)");
          const svg = ico?.classList.contains("wb-ico") ? ico.querySelector("svg") : null;
          const lbl = el.querySelector(":scope > span:nth-child(2)");
          if (!ico || !lbl) return null;
          const ir = ico.getBoundingClientRect();
          const lr = lbl.getBoundingClientRect();
          const sr = svg?.getBoundingClientRect();
          return { text: lbl.textContent.trim(), mid: ir.left + ir.width / 2, lblL: lr.left, svgW: sr ? sr.width : null };
        }).filter(Boolean));
        assert.ok(wb.length >= 6, `${c.tag} wb rail: built-in and module items render`);
        assert.ok(spread(wb.map((i) => i.mid)) <= 0.5, `${c.tag} wb rail: icon mid aligns <=0.5px (${JSON.stringify(wb)})`);
        assert.ok(spread(wb.map((i) => i.lblL)) <= 0.5, `${c.tag} wb rail: label left aligns <=0.5px (${JSON.stringify(wb)})`);
        for (const item of wb) {
          if (item.svgW !== null) assert.ok(Math.abs(item.svgW - 16) <= 0.5, `${c.tag} wb rail [${item.text}]: built-in SVG keeps 16px size (got ${item.svgW})`);
        }
      }

      assert.deepEqual(errors, []);
      await ctx.close();
    }
  } finally {
    await browser.close();
  }
});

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
      await ctx.route("**/demo.js", (route) => route.fulfill({ contentType: "text/javascript", body: demos.get(curCount) }));
      const page = await ctx.newPage();
      const errors = [];
      page.on("pageerror", (e) => errors.push(e.message));
      let seeded = false;
      for (const { lang, offline, count } of configs) {
        curCount = count;
        // The count keeps each URL distinct; a hash URL opened twice would not reload.
        const q = `lark-r2${offline ? "&lark-offline" : ""}&count=${count}`;
        if (!seeded) {
          await page.goto(`http://collie-test.local/?${q}#/duomu`, { waitUntil: "domcontentloaded" });
          seeded = true;
        }
        await page.evaluate((lg) => {
          localStorage.setItem("duomu.lang", JSON.stringify(lg));
          localStorage.setItem("duomu.theme", JSON.stringify("dark"));
        }, lang);
        await page.goto(`http://collie-test.local/?${q}#/duomu`, { waitUntil: "domcontentloaded" });
        await page.locator("#app:not([hidden])").waitFor({ state: "visible" });
        if (await page.locator("#app.sidebar-collapsed").count()) {
          await page.locator("#v-duomu .sidebar-toggle").tap();
          await page.locator("#session-sidebar").waitFor({ state: "visible" });
        }
        await page.waitForSelector("#side-groups .group.lark-task-fold");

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
      await dctx.route("**/demo.js", (route) => route.fulfill({ contentType: "text/javascript", body: demos.get(curCount) }));
      const dpage = await dctx.newPage();
      const derrors = [];
      dpage.on("pageerror", (e) => derrors.push(e.message));
      let seeded = false;
      for (const { lang, offline, count } of configs) {
        curCount = count;
        // The count keeps each URL distinct; a hash URL opened twice would not reload.
        const q = `lark-r2${offline ? "&lark-offline" : ""}&count=${count}`;
        if (!seeded) {
          await dpage.goto(`http://collie-test.local/?${q}#/duomu`, { waitUntil: "domcontentloaded" });
          seeded = true;
        }
        await dpage.evaluate((lg) => {
          localStorage.setItem("duomu.lang", JSON.stringify(lg));
          localStorage.setItem("duomu.theme", JSON.stringify("dark"));
        }, lang);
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
