// Topics and goals (话题与目标): always on, adding the 目标 tab,
// the topic bar and topic chips with color dots.
// node --test scripts/test/*.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");
const esc = (s) => String(s).replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" })[c]);

const ctx = { window: {}, TextEncoder, AbortController, AbortSignal, URLSearchParams };
for (const file of ["icons.js", "tasks.js", "topics.js"]) vm.runInNewContext(readWeb(file), ctx);
const { duomuTasks: tasks, duomuTopics: T } = ctx.window;

test("task tabs: order is 目标 → 话题 → 进行中 → 今日完成, with graceful fallback when topics disabled", () => {
  const html = tasks.tabsHTML("topics", 6, 2, { count: 9, html: "" }, { count: 3, html: "" });
  const labels = [...html.matchAll(/data-task-tab="(\w+)"[^>]*>([^<]+)</g)].map((m) => [m[1], m[2]]);
  assert.deepEqual(labels, [["goals", "目标 9"], ["topics", "话题 3"], ["active", "进行中 6"], ["done", "今日完成 2"]]);
  assert.match(html, /id="tp-tab-topics"[^>]*aria-selected="true"/);
  assert.match(html, /id="tp-tab-goals"[^>]*aria-selected="false"/);
  assert.match(html, /id="tp-tab-active"[^>]*aria-selected="false"/);
  const noCount = tasks.tabsHTML("active", 6, 2);
  const noCountLabels = [...noCount.matchAll(/data-task-tab="(\w+)"[^>]*>([^<]+)</g)].map((m) => [m[1], m[2]]);
  assert.deepEqual(noCountLabels, [["goals", "目标"], ["topics", "话题"], ["active", "进行中 6"], ["done", "今日完成 2"]]);
  const disabled = tasks.tabsHTML("topics", 6, 2, { count: 9, html: "" }, null);
  const disabledLabels = [...disabled.matchAll(/data-task-tab="(\w+)"[^>]*>([^<]+)</g)].map((m) => [m[1], m[2]]);
  assert.deepEqual(disabledLabels, [["goals", "目标 9"], ["active", "进行中 6"], ["done", "今日完成 2"]]);
  assert.match(disabled, /id="tp-tab-active"[^>]*aria-selected="true"/);
  assert.doesNotMatch(readWeb("app-task-panel.js"), /!goals\s*&&\s*taskTab\s*===\s*"goals"/);
});

const OKR = `# 目标

## O1 话题与目标上线 · 本周
- [x] **方向对齐**：V3 定稿（话题：方向评审）
- [~] **开关实现**：3/4 完成（话题：任务浮层）
- [ ] **真机验收**：触发：开关合入后
- [ ] **人审提示词**：待拍板

## 空目标
`;

test("goals: okr.md objectives, key result states, progress and topic links", () => {
  const okr = T.parseOKR(OKR);
  assert.equal(okr.objs.length, 1, "an objective with no key results is left out");
  const [o] = okr.objs;
  assert.equal(o.title, "O1 话题与目标上线 · 本周");
  assert.equal(o.done, 1);
  assert.equal(okr.open, 3);
  const by = Object.fromEntries(o.items.map((it) => [it.title, it]));
  assert.equal(by["方向对齐"].state, "done");
  assert.equal(by["方向对齐"].topic, "方向评审");
  assert.equal(by["开关实现"].state, "doing");
  assert.equal(by["开关实现"].progress, 0.75);
  assert.equal(by["真机验收"].cue, "开关合入后");
  assert.equal(by["人审提示词"].state, "confirm");
  assert.deepEqual(Array.from(o.items, (it) => it.title), ["开关实现", "真机验收", "人审提示词", "方向对齐"], "in progress first, done last");
});

test("goals tab: linked key results open the topic, others their okr.md line", () => {
  const okr = { ...T.parseOKR(OKR), loaded: true, exists: true };
  const topics = T.buildTopics([{ name: "任务浮层", color: 2, state: "doing", count: 3, latest: "2026-12-06T10:00:00Z" }], []);
  const html = T.goalsHTML(okr, topics, esc);
  assert.match(html, /data-pt-open="任务浮层"/);
  assert.doesNotMatch(html, /data-pt-open="方向评审"/, "a topic no longer listed falls back to the file");
  assert.match(html, /data-pt-okr="\d+"[^>]*>.*方向对齐/s);
  assert.doesNotMatch(html, /okr-done\.md/, "no archive yet: no link to an empty file");
  assert.match(T.goalsHTML({ ...okr, doneExists: true }, topics, esc), /data-pt-okr-done[^>]*>已归档 <span class="mono">okr-done\.md/);
  assert.match(T.goalsHTML({ loaded: true, objs: [], open: 0 }, new Map(), esc), /还没有目标/);
  assert.match(T.goalsHTML({ error: "boom" }, new Map(), esc), /读取失败：boom/);
});

test("topic chips show color dots and no permanent 全部 pill; the expanded list and filter note keep dots", () => {
  const topics = T.buildTopics([
    { name: "任务浮层", color: 2, state: "pending", count: 3, latest: "2026-12-06T10:00:00Z" },
    { name: "真机验收", color: 4, state: "doing", count: 2, latest: "2026-12-06T09:00:00Z" },
    { name: "方向评审", color: 1, state: "done", manual_closed: true, count: 5, latest: "2026-12-06T08:00:00Z", done_at: "2026-12-06T08:00:00Z" },
  ], [{ id: "e1", topic: "任务浮层", text: "第一条", at: "2026-12-06T10:00:00Z" }]);
  const closed = T.barHTML(topics, {}, esc);
  const chips = [...closed.matchAll(/<button type="button" class="ptx-chip[^"]*"[\s\S]*?<\/button>/g)].map((m) => m[0]);
  assert.equal(chips.length, 2, "only the two unfinished topics, no permanent 全部 pill");
  assert.doesNotMatch(closed, /ptx-all/);
  for (const chip of chips) assert.match(chip, /<span class="ptx-pill"><span class="pt-dot" aria-hidden="true"><\/span><span>/);
  assert.match(closed, /话题 3/);
  const open = T.barHTML(topics, { open: true, filter: "任务浮层", shown: 1 }, esc);
  assert.match(open, /pt-row-all[\s\S]*全部对话[\s\S]*进行中<\/span><small>2<\/small>[\s\S]*1 等你[\s\S]*1 在做[\s\S]*已完成/);
  assert.doesNotMatch(open, /ptx-bar-sh"><span>待拍板/);
  assert.match(open, /class="pt-row is-active" data-ptx-filter="任务浮层"[\s\S]*pt-row-tail"><span class="tp-st wait"><span class="dot blocked"><\/span>等你<\/span><span class="pt-row-check"/);
  assert.match(open, /class="pt-row" data-ptx-filter="真机验收"[\s\S]*pt-row-tail"><span class="tp-st work"><span class="dot working"><\/span>在做<\/span><\/span>/);
  const doneRow = open.match(/<button type="button" class="pt-row" data-pt-open="方向评审"[\s\S]*?<\/button>/)?.[0] || "";
  assert.ok(doneRow, "a finished topic opens in the reader");
  assert.match(doneRow, /<time class="tp-time pt-row-time" datetime="2026-12-06T08:00:00Z">[^<]+<\/time>/);
  assert.doesNotMatch(doneRow, />已完成</, "done row omits redundant 已完成 status label");
  assert.match(open, /只看「任务浮层」· 1 条/);
  assert.match(open, /ptx-bar-note[^>]*><span class="ptx-bar-note-main"><span class="pt-dot"/);
  assert.match(open, /ptx-bar-note-acts"><button type="button" class="pt-link" data-pt-open="任务浮层">在面板里读<\/button><button type="button" class="pt-link pt-close-link" data-pt-close="任务浮层">[\s\S]*?标记已完成[\s\S]*?<\/button><\/span>/);
  assert.match(open, /<button type="button" class="pt-row-act" data-pt-close="任务浮层"[^>]*aria-label="标记已完成 任务浮层">/);
  assert.match(open, /<button type="button" class="pt-row-act" data-pt-reopen="方向评审"[^>]*aria-label="重新打开 方向评审">/);
  assert.doesNotMatch(open, /看全部/);

  const tabHtml = T.topicsTabHTML(topics, { filter: "任务浮层" }, esc);
  assert.match(tabHtml, /^<div class="ptt">/);
  assert.match(tabHtml, /pt-row-all[\s\S]*全部对话[\s\S]*进行中<\/span><small>2<\/small>[\s\S]*1 等你[\s\S]*1 在做[\s\S]*已完成/);
  assert.match(tabHtml, /class="pt-row is-active" data-ptx-filter="任务浮层"/);
  assert.match(tabHtml, /class="pt-row" data-pt-open="方向评审"/);
  assert.match(T.topicsTabHTML(new Map(), {}, esc), /tp-empty[^>]*>还没有话题/);
});

test("waiting timer topics stay active without rendering zero timestamps", () => {
  const topics = T.buildTopics([
    { name: "等待发布", color: 2, state: "doing", count: 1, has_waiting_timer: true, waiting_timer_next_run: "2026-12-10T01:30:00Z" },
    { name: "零值时间", color: 3, state: "doing", count: 1, has_waiting_timer: true, waiting_timer_next_run: "0001-01-01T00:00:00Z" },
    { name: "非法时间", color: 4, state: "doing", count: 1, has_waiting_timer: true, waiting_timer_next_run: "not-a-time" },
  ], []);
  assert.equal(T.activeTopics(topics).length, 3);
  assert.equal(topics.get("等待发布").waiting_timer_next_run, "2026-12-10T01:30:00Z");
  assert.equal(topics.get("零值时间").waiting_timer_next_run, "");
  assert.equal(topics.get("非法时间").waiting_timer_next_run, "");
  const html = T.topicsTabHTML(topics, { formatTime: () => "明天 09:30" }, esc);
  assert.match(html, /data-ptx-filter="等待发布"[\s\S]*?pt-wait-time[^>]*datetime="2026-12-10T01:30:00Z"[^>]*title="下次唤醒 明天 09:30"/);
  assert.equal((html.match(/pt-wait-time/g) || []).length, 1);
  assert.doesNotMatch(html, /0001-01-01|not-a-time/);
});

function settingsFixture() {
  let module;
  vm.runInNewContext(readWeb("app-automation-views.js"), {
    duomuApp: { register: (fn) => { module = fn; } },
    document: { addEventListener() {} },
  });
  const views = module({ ico: () => "" });
  const exports = views.next().value;
  views.next();
  return exports.leaderSettingsHTML;
}

test("settings: 实验性功能 only shows Leader 模式 (no topics-goals toggle)", () => {
  const render = settingsFixture();
  const html = render({});
  const switches = [...html.matchAll(/role="switch"[^>]*/g)].map((m) => m[0]);
  assert.equal(switches.length, 1);
  assert.match(html, /实验性功能[\s\S]*id="leader-mode-switch"/);
  assert.doesNotMatch(html, /topics-goals-switch|topics-switch-label|新版任务浮层与话题/);
});

test("wash toggle button uses droplet/droplet-off icons and clear 底色 labels", () => {
  const topics = T.buildTopics([
    { name: "新版话题排查", color: 1, state: "doing", count: 2, latest: "2026-12-07T10:00:00Z" },
  ], [{ id: "e1", topic: "新版话题排查", text: "测试", at: "2026-12-07T10:00:00Z" }]);
  const onHTML = T.barHTML(topics, { washes: true }, esc);
  const offHTML = T.barHTML(topics, { washes: false }, esc);
  assert.match(onHTML, /title="隐藏话题底色" aria-label="隐藏话题底色"/);
  assert.match(onHTML, /M12 22a7 7 0 0 0 7-7/, "on state uses droplet icon");
  assert.doesNotMatch(onHTML, /M2\.062 12\.348/, "on state does not use eye icon");
  assert.match(offHTML, /class="ptx-eye off"[^>]*aria-pressed="true"[^>]*title="显示话题底色" aria-label="显示话题底色"/);
  assert.match(offHTML, /M18\.715 13\.186/, "off state uses droplet-off icon");
  assert.match(offHTML, /m2 2 20 20/, "off state includes diagonal slash");
});

test("topic card CSS tightens badge-to-message spacing and isolates wash layer", () => {
  const css = readWeb("app-topics.css");
  assert.match(css, /\.topics-on #v-duomu > \.viewer\.chatbg\s*\{[^}]*isolation:\s*isolate/);
  assert.match(css, /\.pt-washes\s*\{[^}]*position:\s*absolute/);
  assert.match(css, /#super-thread > \.pt-seg \+ \*\s*\{[^}]*margin-top:\s*8px/);
  assert.match(css, /\.topics-on:not\(\.ptx-nowash\) #super-thread > :is\(\.mine, \.say\)\[data-pt-end\] \.msg-acts\s*\{[^}]*margin-bottom:\s*0/);
  assert.match(css, /\.pt-badge > span\s*\{[^}]*overflow-wrap:\s*anywhere/);
});
