# 网页性能测量与手机 tab 切换框架

目标：手机布局下，手指离开 tab 到目标页真实内容画到屏幕上，p95 ≤ 20ms。骨架屏、空白页和过渡动画都不算内容。

## 测量工具

| 文件 | 作用 |
| --- | --- |
| `internal/duomu/perf_hub_test.go` | 性能测试用 hub：真实路由和 SQLite，虚构数据，假 herdr，不起任何 Agent。不设 `DUOMU_PERF_ADDR` 时跳过 |
| `scripts/bench/mobile-tabs.mjs` | 起一到多个 hub，交替测各 tab，输出 `summary.md` 和 `raw.json`。参数见 `--help` |

```bash
go test -c -o /tmp/perfhub.test ./internal/duomu
export COLLIE_TEST_PLAYWRIGHT=/path/to/node_modules/playwright
# 浏览器不在默认位置时：COLLIE_TEST_CHROMIUM / COLLIE_TEST_WEBKIT 指向可执行文件

node scripts/bench/mobile-tabs.mjs --hub-bin /tmp/perfhub.test \
  --web main=/path/to/main/web --web new=web --rtt 20,100,300 --out /tmp/perf-out
```

- 只改前端时两个版本共用一个 hub 程序，用 `--web 标签=目录` 区分。后端也改了就各编译一份：`--web 标签@程序=目录`。
- `--cpu 4` 模拟降速（仅 Chromium），`--browser webkit` 换 WebKit，`--trace` 附带 Chromium 性能记录。
- 网络延迟加在 hub 上，每个请求多等一个往返，两种浏览器口径相同。不模拟带宽和建连，SSE 只在建立时延迟。
- 机器上有别的任务时，用 `taskset` 固定核，并用 `flock` 排队，不要并行测。

对话内的操作（切会话、打字、发送、流式、翻页、滚动）用 `scripts/bench/chat-latency.mjs`，它在构建好的 demo 上放入大量虚构消息：

```bash
sh scripts/demo.sh
PLAYWRIGHT_MODULE=/path/to/node_modules/playwright node scripts/bench/chat-latency.mjs \
  --demo main=/path/to/main/docs/demo --demo new=docs/demo --cpu 4 --rtt 20 --samples 20
```

单独起 hub 手工调试：

```bash
DUOMU_PERF_ADDR=127.0.0.1:18911 DUOMU_PERF_WEB=$PWD/web /tmp/perfhub.test -test.run '^TestPerfHub$' -test.timeout 0
```

登录用 cookie `duomu_token=perf-hub-test-token`。`POST /__perf/latency?ms=100` 改延迟，`POST /__perf/mutate?kind=inbox|tasks|chat|worker` 改一条数据并返回会出现在页面上的标记文字。`DUOMU_PERF_WORKBENCH=0` 关掉工作台，「今日」显示备用页。

### 数据规模

收件箱 1600 个会话（其中四分之一静音），前 60 个各 80 条消息；进行中任务 160、今日完成 80、话题 48、worker 320（60 个在线）、主对话 600 条、定时 60。改规模改文件开头的常量。

### 场景与指标

| 场景 | 含义 |
| --- | --- |
| `first` | 新开页面，稳定后第一次点该 tab。默认从对话页出发，`--from` 可换 |
| `repeat` | 各 tab 都去过之后再点 |
| `changed` | 该 tab 的数据刚变就点。`first` 列是任意真实内容出现，`fresh` 列是新数据出现 |
| `load` | 直接打开该 tab 的地址，从导航开始计时 |

计时从 `touchend`（没有则 `click`）的事件时间开始，到内容所在那一帧交给合成器之后的第一个任务为止。内容指该 tab 自己的行：有文字、在视口内、所在视图可见且不透明。`event p95` 是浏览器 Event Timing 给的点击到下一帧，用来交叉核对。`blank` 是 5 秒内没等到内容的次数，`stale` 是内容出来了但 5 秒内没等到新数据的次数，只要有就不算达标。对话停在第一条未读处，新消息画进列表就算到（不要求在视口内）。`noisy` 是测前固定计算量明显变慢的次数，占比高时整组重测。

## 切换框架

实现在 `web/app-tab-shell.js`，由路由统一调用。各 tab 只登记自己怎么显示和更新，不自己管显隐、滚动、预取时机。

```js
shared.tabShell.register("inbox", {
  inputs()  {},  // 画它用到的数据，返回数组。切回来时逐项比对，不同就算变旧
  warm()    {},  // 启动后空闲时取数，把首屏画进自己的（停放着的）视图。可返回 Promise；false 表示没画成
  read()    {},  // 代替 warm：启动后空闲时只取数，不画也不停放。收件箱和任务用它，多停放一页，首次切「对话」就慢约 0.5–1ms
  show({ stale }) {},  // 点按当帧同步执行。stale：停放期间的改动还没画，这里要画好，不能先露出旧内容；false 表示现有 DOM 不能用，走完整打开流程
  refresh({ parked, entered }) {}, // entered：刚显示，首帧之后；parked：停放期间数据变了，空闲时。可返回 Promise
  hide()    {},  // 离开时停掉轮询和计时器；false 表示这次不停放，按原来的方式关闭
  reset()   {},  // 退出登录、换账号：清空缓存和 DOM
});
shared.tabShell.markStale("inbox");   // 数据变了（SSE、写操作之后）
shared.tabShell.parkedStale("inbox"); // 同上，但只管停放着的：显示时已有自己的实时更新
shared.tabShell.recheck();            // 有数据变了：inputs 变了的停放页空闲时更新
shared.tabShell.isActive("inbox");    // 当前是否在屏幕上
shared.tabShell.isParked("inbox");    // 当前是否停放着
shared.tabShell.afterPaint(fn);       // 不影响首帧内容的活，放到首帧之后
```

底部 tab 在手指抬起时就切换（`tapOnLift`），不等随后的 `click`：点按若同时停住了惯性滑动，浏览器不会再发 `click`。只认停放着的 tab 上单指、短促、没有滑动的点按，其余情况和鼠标、键盘、读屏仍走 `click`。手指按下时什么都不做：`show()` 会改可见状态、清「变旧」标记、发请求，提前调用而手指又滑走，就会留下错误状态。

`id` 是 `today`、`tasks`、`chat`、`inbox`、`more`。七个方法都可省略。

- **停放代替隐藏**。离开的视图不加 `display: none`，改为 `content-visibility: hidden` 的停放状态，样式和布局结果留着，再显示时不必整棵重算。停放的视图不可见、不可聚焦、不响应点按、读屏读不到。自己的代码判断「是否可见」用 `isActive`，不要看 `hidden` 或 `offsetParent`。
- **滚动位置跟着 DOM 走**。停放不清 `scrollTop`，`show` 里不要再恢复一次。
- **新不新鲜只在框架里判断**。停放时记下 `inputs()`、本地日期和界面语言，切回来时比对，有一项不同就给 `show` 传 `stale`。所以漏调 `parkedStale` 只会少一次空闲时的更新，不会露出旧内容。加了新的数据来源就写进 `inputs`；会定期重读、内容却常常不变的，返回序列化后的文本，免得每次都算变旧。
- **`show` 里不发请求、不等请求**。`stale` 时只画变了的部分，其余交给 `refresh`。
- **`refresh` 只改变了的行**。列表按 key 增量更新，内容没变就不碰 DOM；视口上方插入行时保持当前行的位置。
- **`markStale` 可以随便调**。同一 tab 会合并：在屏幕上就尽快 `refresh`，停放着就等用户停手一会儿再更新（至少 1 秒，且不少于上次耗时的 20 倍），两次之间至少隔 2 秒；一直有人滑动或打字时，最晚在数据变化后约 30 秒更新，页面在后台则等回到前台。没等到就打开，由 `show` 补上。停放的 tab 没被标记就不更新，不轮询。
- **节点要有上限**。停放的 DOM 一直占内存，长列表只渲染首屏加一段缓冲，其余滚动到再补。停放的页越多，切到别的 tab 也越慢（浏览器每帧都要顾到它们），停放期间不要再往里加行。
- **归属**。框架在登录状态变化时先调 `reset` 再允许 `warm`。`warm` 和 `refresh` 里的请求返回后，若期间 `reset` 过，丢弃结果。
