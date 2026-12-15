import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const context = { window: {} };
vm.runInNewContext(readFileSync(new URL("../../web/workbench-text.js", import.meta.url), "utf8"), context);
const { title, briefTitle, line, preview, markup } = context.window.duomuWorkbenchText;
const esc = (text) => text.replace(/[&<>"]/g, (char) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" })[char]);

test("workbench uses short human titles and does not show absolute paths in visible text", () => {
  assert.equal(title("每日技术债审查：按 /Users/alex/.collie/router/memory/notes/today.md 执行"), "每日技术债审查");
  assert.equal(title("13:00 发布评审: compare branch"), "13:00 发布评审");
  assert.equal(preview("截图见 /data00/home/alex/compare-mobile.png。"), "截图见 compare-mobile.png。");
  assert.equal(preview("请看 ~/Documents/report.md 和 C:\\Users\\alex\\log.txt"), "请看 report.md 和 log.txt");
  assert.equal(preview("请看 `/home/alex/My Notes/today.md` 和 file:///Users/alex/log.md"), "请看 today.md 和 log.md");
  assert.equal(preview("线上地址 https://example.com/a/b"), "线上地址 https://example.com/a/b");
  assert.equal(line("行1\n行2", 4), "行1…");
});

test("path chips expose the basename in normal layout and escape the tooltip", () => {
  const html = markup('<img> `/home/alex/a"b.png`', esc);
  assert.match(html, /^&lt;img&gt; <span class="wb-file-chip" title="\/home\/alex\/a&quot;b.png">a&quot;b.png<\/span>$/);
});

test("paths next to Chinese text and relative paths reduce to the filename", () => {
  assert.equal(preview("截图在/data00/home/alex/x.png里，日志见C:\\Users\\alex\\y.txt"), "截图在x.png里，日志见y.txt");
  assert.equal(preview("见./out/report.md 和 ../logs/a.log"), "见report.md 和 a.log");
  assert.equal(preview("保留 shop-api/migrations 和 https://a/b"), "保留 shop-api/migrations 和 https://a/b");
  assert.equal(preview("网址https://a/目录/报告"), "网址https://a/目录/报告");
  assert.equal(preview("请看 `./My Notes/report.md`"), "请看 report.md");
  assert.equal(preview("路径:/data00/a.md"), "路径:a.md");
  assert.equal(preview("见/archive/team/报告.md"), "见报告.md");
  assert.equal(preview("见/tmp/工作目录"), "见工作目录");
  assert.equal(preview("/root/.ssh/config /workspace/collie/web /srv/app/logs/today /usr/local/bin/collie"),
    "config web today collie");
});

test("ordinary slash-separated text and routes never become file chips", () => {
  for (const text of [
    "本月收入/支出已对账", "前端/后端都要改", "是/否需要回滚？", "读/写分离",
    "A股/港股", "比例为 50%/50%", "日期 11/30", "站内 #/inbox/ext/topic/path.txt",
    "接口 /api/inbox/list", "版本 v1.2/v1.3", "项目文档 docs/README.md",
  ]) {
    assert.equal(preview(text), text);
    assert.equal(markup(text, esc), text);
  }
});

test("trailing prose stays outside the path chip", () => {
  assert.equal(markup("截图在/data00/home/alex/x.png里", esc),
    '截图在<span class="wb-file-chip" title="/data00/home/alex/x.png">x.png</span>里');
  assert.equal(markup("见/archive/team/报告.tar.gz末尾", esc),
    '见<span class="wb-file-chip" title="/archive/team/报告.tar.gz">报告.tar.gz</span>末尾');
  assert.equal(markup("见`/tmp/x.png里`", esc),
    '见<span class="wb-file-chip" title="/tmp/x.png里">x.png里</span>');
  assert.equal(markup("保存在/tmp/out里面", esc),
    '保存在<span class="wb-file-chip" title="/tmp/out">out</span>里面');
  assert.equal(markup("见/tmp/build产物", esc),
    '见<span class="wb-file-chip" title="/tmp/build产物">build产物</span>');
});

test("brief links keep short phrases and avoid splitting ASCII words", () => {
  assert.equal(briefTitle("顺便问一下，shop-api 的更新"), "顺便问一下");
  assert.equal(briefTitle("看一下 fix-flaky-test 跑完没有"), "fix-flaky-test");
  assert.equal(briefTitle("确认 ci_pipeline_v2 的结果"), "ci_pipeline_v2");
  assert.equal(briefTitle("看一下 fix-flaky-te…"), "看一下…");
  assert.equal(briefTitle("请检查本周发布安排和待办事项"), "请检查本周发布安排和待…");
  assert.equal(briefTitle("extraordinary"), "");
});

test("brief links keep context and truncate before unclosed parentheses", () => {
  assert.equal(briefTitle("麻烦看下 fix-flaky-test"), "fix-flaky-test");
  assert.equal(briefTitle("请顺便检查 fix-flaky-test"), "请顺便检查…");
  assert.equal(briefTitle("上游从上次（v0.3.19）到现在又发了 5 个版本"), "上游从上次…");
  assert.equal(briefTitle("升级 node.js 和 pnpm…"), "升级 node.js…");
  assert.equal(briefTitle("产物散落盘点完了（devbox 近两周）"), "产物散落盘点完了…");
  assert.equal(briefTitle("确认本周安排(devbox（过去两周）)"), "确认本周安排…");
  assert.equal(briefTitle("检查服务（A）开始新一轮发布"), "检查服务（A）开始新一…");
});
