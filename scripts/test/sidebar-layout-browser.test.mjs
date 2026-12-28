// Browser regression for the sidebar's layout on the demo at 1440 and 390:
// group titles, folds and touch sizes line up the same in every view, a
// leader's parent row keeps the usual right edge, 置顶 reads as one block,
// select-all picks only what shows, and the phone filter strips say they slide.
// Opt-in: set COLLIE_TEST_CHROMIUM.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { test } from "node:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { demoDir, installDemoRoute } from "./activity-log-browser-harness.mjs";

const executablePath = process.env.COLLIE_TEST_CHROMIUM || "";
const require = createRequire(import.meta.url);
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
  await page.waitForSelector("#side-groups .item[data-row]");
  await page.evaluate(() => { document.querySelector(".demo-badge")?.remove(); localStorage.removeItem("duomu.sideProjects"); });
  return { context, page, errors };
}
const view = (page, v) => page.evaluate((v) => document.querySelector(`#side-view button[data-view="${v}"]`).click(), v);

test("group titles, folds and the leader row line up in every view", { skip: !executablePath }, async () => {
  const { chromium } = require(process.env.COLLIE_TEST_PLAYWRIGHT || "playwright");
  const browser = await chromium.launch({ executablePath, headless: true, args: ["--no-sandbox"] });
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

test("置顶 reads as one block, the right edge lines up and the archive head stays level", { skip: !executablePath }, async () => {
  const { chromium } = require(process.env.COLLIE_TEST_PLAYWRIGHT || "playwright");
  const browser = await chromium.launch({ executablePath, headless: true, args: ["--no-sandbox"] });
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
      assert.equal(m.filterRight, m.projRight, `${tag}: the filter row ends where the group heads do`);
      assert.equal(m.searchRight, m.projRight, `${tag}: so does the search row`);
      assert.deepEqual(m.order, ["add", "more"], `${tag}: [+] sits left of [···] on both desktop and mobile`);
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

test("heads, rows and sub-labels share one icon column and one text column", { skip: !executablePath }, async () => {
  const { chromium } = require(process.env.COLLIE_TEST_PLAYWRIGHT || "playwright");
  const browser = await chromium.launch({ executablePath, headless: true, args: ["--no-sandbox"] });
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

test("select-all picks only the rows on screen", { skip: !executablePath }, async () => {
  const { chromium } = require(process.env.COLLIE_TEST_PLAYWRIGHT || "playwright");
  const browser = await chromium.launch({ executablePath, headless: true, args: ["--no-sandbox"] });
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

test("on a phone the filter strips fade at whichever edge hides more; the desktop keeps its one fade", { skip: !executablePath }, async () => {
  const { chromium } = require(process.env.COLLIE_TEST_PLAYWRIGHT || "playwright");
  const browser = await chromium.launch({ executablePath, headless: true, args: ["--no-sandbox"] });
  try {
    for (const size of SIZES) {
      const [width, , mobile] = size;
      const { context, page } = await openDemo(browser, size);
      const state = () => page.evaluate(() => {
        const s = document.querySelector("#side-view");
        return { left: s.classList.contains("more-left"), right: s.classList.contains("more-right"),
          before: getComputedStyle(s, "::before").opacity, beforeContent: getComputedStyle(s, "::before").content,
          after: getComputedStyle(s, "::after").opacity, width: getComputedStyle(s, "::after").width, overflow: s.scrollWidth > s.clientWidth };
      });
      const start = await state();
      if (!mobile) {
        assert.equal(start.beforeContent, "none", `${width}: no left fade on the desktop`);
        await context.close();
        continue;
      }
      assert.equal(start.overflow, true, `${width}: the demo's computer strip overflows`);
      assert.deepEqual([start.left, start.right, start.before, start.after, start.width], [false, true, "0", "1", "28px"], `${width}: at the start only the right edge fades`);
      await page.evaluate(() => { const s = document.querySelector("#side-view"); s.scrollLeft = (s.scrollWidth - s.clientWidth) / 2; });
      await page.waitForTimeout(250);
      const mid = await state();
      assert.deepEqual([mid.left, mid.right, mid.before, mid.after], [true, true, "1", "1"], `${width}: slid partway, both edges fade`);
      await page.evaluate(() => { const s = document.querySelector("#side-view"); s.scrollLeft = s.scrollWidth; });
      await page.waitForTimeout(250);
      const end = await state();
      assert.deepEqual([end.left, end.right, end.before, end.after], [true, false, "1", "0"], `${width}: at the end only the left edge fades`);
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

test("a project with no session on main lists its sessions one level in, under a sub-label, and folds them away", { skip: !executablePath }, async () => {
  const { chromium } = require(process.env.COLLIE_TEST_PLAYWRIGHT || "playwright");
  const browser = await chromium.launch({ executablePath, headless: true, args: ["--no-sandbox"] });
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
