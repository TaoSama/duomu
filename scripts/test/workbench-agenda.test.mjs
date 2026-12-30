import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const context = vm.createContext({ window: {} });
for (const file of ["workbench-text.js", "workbench-snooze.js", "workbench-today-data.js"]) {
  vm.runInContext(readFileSync(new URL(`../../web/${file}`, import.meta.url), "utf8"), context);
}
const { dayRows } = context.window.duomuWorkbenchTodayData;
const timestamp = (hour) => `2026-12-02T${hour}:00:00Z`;
const start = new Date(timestamp("00"));
const end = new Date("2026-12-03T00:00:00Z");
const row = (hour, title, props = {}) => ({ date: new Date(timestamp(hour)), title, ...props });

test("yesterday keeps dated tasks and decisions, deduplicating the local snapshot", () => {
  const local = [
    row("08", "原确认", { key: "decision:e9", kind: "done" }),
    row("10", "昨日定时", { kind: "done", source: "定时 · 已触发" }),
  ];
  const historic = [
    { at: timestamp("09"), title: "任务已结案", kind: "done" },
    { at: timestamp("07"), title: "已处理原确认", kind: "done", key: "decision:e9" },
    { at: end.toISOString(), title: "今天的结案", kind: "done" },
    { at: "invalid", title: "无效日期", kind: "done" },
  ];
  const rows = dayRows(local, historic, start, end, false);
  assert.deepEqual(Array.from(rows, (item) => item.title), ["已处理原确认", "任务已结案", "昨日定时"]);
  assert.equal(rows.filter((item) => item.kind === "done").length, 3);
});

test("tomorrow replaces local next-run estimates and retains each projected occurrence", () => {
  const local = [
    row("08", "下一次触发", { kind: "event", source: "定时" }),
    row("13", "稍后处理", { kind: "snoozed" }),
  ];
  const plan = [
    { at: timestamp("08"), title: "周期计划", kind: "event", source: "定时", link: "auto:timers" },
    { at: timestamp("12"), title: "周期计划", kind: "event", source: "定时", link: "auto:timers" },
    { at: timestamp("10"), title: "检查进度", kind: "event", source: "任务跟进" },
  ];
  assert.deepEqual(Array.from(dayRows(local, undefined, start, end, true), (item) => item.title), ["下一次触发", "稍后处理"]);
  const rows = dayRows(local, plan, start, end, true);
  assert.deepEqual(Array.from(rows, (item) => item.title), ["周期计划", "检查进度", "周期计划", "稍后处理"]);
  assert.equal(rows[0].attrs, ' data-wb-link="auto:timers"');
  assert.equal(rows[1].attrs, "");
  assert.deepEqual(Array.from(dayRows(local, [], start, end, true), (item) => item.title), ["稍后处理"]);
});
