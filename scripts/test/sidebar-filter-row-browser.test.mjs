// Browser regression for the sidebar filter row: it lines up with the search
// field and group titles, the agent strip looks and behaves like the computer
// strip, and a project's computer tag keeps its dot close to the name.
// Opt-in: set COLLIE_TEST_CHROMIUM.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const executablePath = process.env.COLLIE_TEST_CHROMIUM || undefined;
const require = createRequire(import.meta.url);
const STRIP_PROPS = ["height", "paddingLeft", "paddingRight", "borderTopWidth", "borderRadius", "fontSize", "backgroundColor"];

test("the filter row lines up and its two strips match", { skip: !process.env.COLLIE_TEST_PLAYWRIGHT }, async () => {
  const { chromium } = require(process.env.COLLIE_TEST_PLAYWRIGHT || "playwright");
  const browser = await chromium.launch({ executablePath, headless: true, args: ["--no-sandbox"] });
  try {
    for (const [width, height, mobile] of [[1440, 900, false], [390, 844, true]]) {
      const context = await browser.newContext({ viewport: { width, height }, isMobile: mobile, hasTouch: mobile, serviceWorkers: "block", locale: "zh-CN" });
      await installDemoRoute(context);
      const page = await context.newPage();
      await page.goto("http://collie-test.local/#/", { waitUntil: "networkidle" });
      await page.waitForSelector("#side-only button");
      const m = await page.evaluate((props) => {
        const left = (sel) => document.querySelector(sel).getBoundingClientRect().left;
        const style = (el) => Object.fromEntries(props.map((k) => [k, getComputedStyle(el)[k]]));
        const strip = (sel) => { const cs = getComputedStyle(document.querySelector(sel)); return [cs.backgroundColor, cs.borderRadius, cs.paddingTop, cs.height]; };
        const viewBtn = document.querySelector("#side-view button:not(.on)"), kindBtn = document.querySelector("#side-only button:not(.on)");
        const pm = document.querySelector("#side-groups .proj-machine");
        const dot = pm.querySelector(".dot").getBoundingClientRect(), name = pm.querySelector(".pm-name").getBoundingClientRect();
        return {
          search: left(".side-search-field"), row: left("#side-view"), title: left("#side-groups .group summary h2"),
          viewStrip: strip("#side-view"), kindStrip: strip("#side-only"), viewBtn: style(viewBtn), kindBtn: style(kindBtn),
          dotGap: Math.round(name.left - dot.right),
          tagGap: parseFloat(getComputedStyle(pm).columnGap),
        };
      }, STRIP_PROPS);
      assert.equal(m.row, m.search, `${width}: the filter row starts where the search field does`);
      assert.equal(m.row, m.title, `${width}: and where the group titles do`);
      assert.deepEqual(m.kindStrip, m.viewStrip, `${width}: same track`);
      assert.deepEqual(m.kindBtn, m.viewBtn, `${width}: same buttons`);
      assert.ok(m.tagGap >= 3, `${width}: the computer tag keeps its dot apart from its name`);
      assert.equal(m.dotGap, m.tagGap, `${width}: nothing but the tag's own gap sits between them`);
      await context.close();
    }
  } finally {
    await browser.close();
  }
});
