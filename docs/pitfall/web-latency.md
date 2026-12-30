# 界面响应（`web/app.js`、`internal/duomu/pane_wake.go`、`direct.go`、`node_watch.go`）

## 界面不要等网络

浏览器到 hub、hub 到 node 各隔一段公网。公网实测中，浏览器到 hub 往返约 345ms，抖动时一次请求要 1–2 秒。发一条消息要过浏览器→hub→node→herdr，herdr 的 `agent.prompt` 自己还要约 300ms。所以用户操作的即时反馈不能等接口返回：

- 输入框（`bindComposer`）提交时立刻清空，消息按顺序排队发出。发送失败时把原文按发送顺序放回框里，附件也放回去。
- 发出的消息先以 `.msg.user.sending` 显示在会话末尾（`trackSend`），等 agent 自己的记录里出现同样的文字再换掉。文字一直对不上时，发出 20 秒后去掉。
- 终端按键排队发送：前一个请求还没回来时，后面的文字和按键合进下一个请求（按键一次最多 64 个）。

node 收到输入后用 `paneWake` 叫醒这个 pane 的流，马上再读一次。之后 150ms 内每 10ms 读一次，3 秒内加快轮询：屏幕 50ms，对话 100ms。这样回显和消息不用等下一个轮询周期。每个流单独订阅：一个流关掉，不会让同一个 pane 上的其他流收不到叫醒。

## 启动不等网络

2026-11 实测（Pixel 7 仿真、Fast 4G 带宽、CPU 4 倍降速，浏览器到 hub 的公网往返约 330ms），已安装的 app 冷启动要 4.4 秒才出侧栏：HTML 首字节约 1 秒（DNS、TCP、TLS），8 个静态文件逐个 304 重验证约 0.65 秒，`/api/session`、`super`、`state`、`hubs` 串行约 2.7 秒。测量时反向代理只压缩 `text/html`，130KB 的 `/api/super` 在冷 TCP 窗口下要 1.6 秒。hub 本机处理这些请求都不到 10ms，时间全花在路上。现在的做法：

- **service worker**（`web/sw.js`）。缓存启动要的文件，页面和这些文件不再走网络；例外是 `/manifest.webmanifest` 虽留在安装预缓存中，但请求优先走网络、在线成功即刷新缓存，离线或服务端非 2xx 错误时再回退缓存（首页里带 `?v=` 的图标链接按带查询串的键缓存并在失败时回退到预缓存路径）。文件清单是 `server_web.go` 的 `shellFiles`，hub 发 `sw.js` 时写入清单和版本号（`webBuild`，涵盖清单里所有文件、`sw.js` 以及 `manifest.webmanifest` 引用的 PWA 图标，确保只换图标也能刷新构建指纹）。发新版后浏览器发现 `sw.js` 变了，会用 HTTP 条件请求重新验证预缓存资源，复用未变化的文件。新 Service Worker 激活时只清理旧版本的应用壳缓存。所以发版后第一次启动仍是旧代码，新的 service worker 接管后才换新。页面已有 Service Worker 控制者或活跃注册（包括跳过缓存强刷后）时，等新版装完、接管并激活才提供刷新。Chromium 里新版 `install` 调 `skipWaiting()` 时，如果旧活跃 worker 在停机窗口收到同源 `fetch` 会被重启，导致新版永久卡在 `registration.waiting`（`installed`）且 `controllerchange` 不触发，连手动刷新都会挂住；因此 `app-core.js` 以 `registration.waiting` 状态为准（注册完成、`updatefound`/`statechange`、新 `X-Duomu-Web` 头、回到前台时都会核对并按需重试），给 `waiting` 发 `skip-waiting` 消息触发 `sw.js` 再次 `self.skipWaiting()`。强刷页第一次被接管时，核对控制者报告的版本与接口返回的 `X-Duomu-Web`，两者可以任意顺序到达。确认控制者已是接口所报的新版本后，同一构建号不再触发更新检查。没有控制者也没有正在安装或已注册激活的 Service Worker 时，页面仍按接口构建号判断。打开或回到前台后还没点过、没按过键，且输入框都是空的，就直接刷新；否则弹出「有新版本」，点击普通重载一次。`/api/`、`/direct/` 和 `/preview/` 请求都交给网络。往 `index.html` 加启动必需的文件时同步改 `shellFiles`，`compress_test.go` 会检查两边一致。
- **启动接口与脚本同时请求**（`index.html` 的 `early-api`、`app-hubs.js` 的 `takeEarly`）。页面头部先发 `session`、`super`、`state`、`hubs`，不等脚本下载和执行；`api()` 第一次请求同一地址时领用，每个回应只用一次，失败就重新请求，超过 30 秒作废，`boot` 发完启动请求后丢弃没被领用的。改 `boot` 的启动请求地址时要同步改 `early-api`，`early-api-browser.test.mjs` 会检查每个接口只请求一次。带 `?t=` / `?pair=` 的登录链接不提前请求。退出、登录和配对成功后都会更换 localStorage 的 `duomu.auth-gen` 并删掉快照，页面头部同时监听退出广播（旧版标签页只发广播）。一次 `boot` 只认开始时的代次：每个回应解析完、每次要画之前都核对，变了就藏起页面，从头再跑一次 `boot`（`startOver`），身份核对过才显示。不要只重发还没到的那一项：先到的旧聊天会配上新登录的 `session` 显示出来。代次变了的页面也不再写快照。hub 给首页脚本加 `fetchpriority="high"`（`web_bundles.go`），否则 Chrome 要等样式表到齐才请求 body 末尾的脚本，冷启动多一次往返。
- **启动快照**（`app.js` 的 `saveSnap` / `loadSnap`）。页面切到后台、关闭时，以及启动 5 秒后，把侧栏、Duomu 对话最近 80 条、外部会话和历史存到 localStorage 的 `duomu.snap`。启动时先画快照，再并行请求 `session`、`super`、`state`、`hubs`，回来后补齐。其他 hub 的令牌不存，它们的会话等 `/api/hubs` 回来后才能点开。
- **重新登录先看是不是同一个人**（`app-account.js` 的 `claimAccount`）。`/api/session` 带一个身份编号 `account`，由 hub 的持久密钥（`kv` 的 `account_key`）对登录凭证做 HMAC 得到（`session_account.go`）。不要用设备 ID：设备撤销后，同名重新配对会得到同一个 ID。编号和页面原来的一样，就在原页重新拉数据，没发出的文字留在输入框里。不要改成一律重载：IndexedDB 不可用或写满时，草稿只在页面内存里。编号变了，或显示过内容的页面无法确认，就按退出登录清掉本地草稿再重载，核对之前什么都不显示。设备重新配对、改用主令牌登录都算换人。
- **存下的草稿只给编号相同的人看**（`share-storage.js` 的 `claim`）。草稿库自己记着归属 `owner`，只和清库在同一个事务里更换：编号存在且与 `owner` 完全相同才打开，其他情况（换人、缺编号、归属不明）先清空再打开；清库失败就不打开，新输入只留在页面内存里。不要把归属另存到 localStorage 来判断：清库中断或 localStorage 写满时，两边会对不上。读写都要带 `claim` 返回的会话号，别的标签页换人清库后旧会话号就失效。`owner` 为空字符串表示已经清干净，此后收到的分享留给下一个登录的人。旧版从没写过 `owner` 的库是唯一例外：由 hub 第一次确认的账号认领一次，保留内容并写入归属。认领前先在 localStorage 记下这个账号（`drafts-adopter`），认领失败后别的账号也不能接着认领；记不下来就不认领，照常清空。画快照时可以先按上次的编号打开草稿，所以登录前要先删快照。
- **换人和退出只有一个清理入口**（`app-account.js` 的 `clearLocalData`）。`duomu.*` 的本地键默认全部清掉，只留 `DEVICE_KEYS` 里列明的设备偏好；新加的键若只关乎这台设备的显示方式，才加进去。清理在第一个 `await` 之前做完，因为重载可能被打断；先关掉推送流，免得它们又写回来。sessionStorage 归各标签页自己，别的标签页清不到，所以它单独记着归属，对不上就清掉再重载。例外是只在换人时才清的一组（`isKept`）：侧栏的项目置顶、排序、折叠、最近目录，和没发出的草稿（`duomu.draft.*`、`duomu.draft-*`；草稿的临时暂存也要用这个前缀）。退出登录时保留，归属记在 `kept-account`，下次登录由 `claimAccount` 核对，换了人或归属说不清就清掉再重载。侧栏模块加载时已把它们读进内存，所以本页载入时的归属也要核对。
- **退出登录不清草稿库**（`share-storage.js` 的 `signOut`）。先把正在输入的文字存完（`saveDrafts`，最多等 5 秒），只清收到的分享，草稿和 `owner` 不动；下次登录由 `claim` 判断：同一个人接着用，换了人先清空。选项回复、侧边聊天里没发出的文字和项目内容放在一起，仍随退出清掉。
- **另一个标签页退出或换了人，旧标签页要自己重载**（`app-account.js` 监听 `duomu.account`，被删也算）。否则它的推送流和页面状态会把上一个人的内容又写回本地。主站答复换人时没有经过登录或退出，所以 `clearLocalData` 要同步换掉 `auth-gen`，旧标签页切走或关闭时才不会写快照；`loadSnap` 也不画没有归属的快照。两个标签页可能同时清理，换人清草稿库要用 `claim`，不能直接清空，否则会作废新账号刚写的草稿。
- **掉线电脑的侧栏缓存**（`app-sidebar-offline.js`）。每台在线电脑最近一次的侧栏行（只存分组、排序（含状态视图读取的精确事件时间和平局依据）、状态分组和显示要用的字段，手动未读只存标志和标记时间，不存整个 mark；每台最多 200 行）存在 localStorage 的 `duomu.sideOfflineCache`。电脑掉线后，哪怕页面刷新，它的项目和会话也按这份缓存原位显示，变灰且只读：点击、右键、触屏长按和菜单打开后才掉线的操作都会被拦下，打开缓存的未读会话也不会自动标已读，飞书任务的补建行也一样；电脑重新上线后以 hub 返回的列表为准并覆盖缓存。掉线超过 30 天的电脑在每次渲染时丢弃（页面一直开着也会），在线电脑内容不变时每天刷新一次时间戳；已解除配对的电脑立即丢弃。清快照时一并清掉。
- **退出和失效**。点退出先清快照和 `duomu-*` 缓存再刷新。任何 401（`showLogin`）都会清快照，并由 `forgetAccount` 关掉推送流和会话流、停掉重连和轮询计时器、清空内存里的状态，登录框还开着时也不会继续收到上一个账号的内容。换了账号就整页重载：会话正文、任务、目标、已画的对话都各存一份在自己的模块里，逐个清会漏。页面没有重载时，退出前留下的异步回调还会执行，所以都要核对：`api()` 丢弃退出前发出的 GET 的回应（`signOutVersion`），`connectHub` 的回调核对登录代次、`remote` 里的对象和当前的流（下一个账号可能有同一个 `key`、地址不同的 hub）。设备被移除后，下次启动会先画出上次的快照，hub 拒绝后才回到登录页，这段时间约一次往返。
- **压缩**（`compress.go`）。hub 自己 gzip 文本响应（JSON、JS、CSS、HTML、SVG），不依赖反向代理的压缩配置。状态和主聊天共用的 `/api/events` 及 pane 对话 SSE 也协商 gzip，每帧先刷新 gzip，再刷新 HTTP 响应。压缩后 ETag 变成弱标签 `W/"…"`，`static` 比较时去掉 `W/`，304 照常生效。
- **状态推送只发差异**（`sse_patch.go`）。主聊天每次变更原来都重发整份状态（原文十几万字节）。页面用 `/api/events?…&patch=1` 订阅时，每个连接的第一帧仍是整份，之后发 `super-patch` / `state-patch`：复制旧文本的哪几段、插入哪些新文本。页面拼回整份文本再照常 `JSON.parse`，处理逻辑不变。
  - 偏移按 UTF-16 码元计，和 JS 字符串一致；`seq`、`from`、`len` 和拼出文本的校验和 `sum` 任一对不上，页面就关掉这条流，并在刷新前改为订阅整份。只核对序号和长度不够：漏掉一份等长的整份时，补丁会拼在旧底稿上。
  - 没带 `patch=1` 的旧页面收整份；旧 hub 忽略这个参数，页面照样处理整份。补丁超过整份一半时也发整份。
  - 不要改成按对象或列表合并：页面会就地改写解析出的对象，没变的条目会留着旧改动。
- **磁盘扫描流**（`disk_scan_api.go`、`machine_reports.go`）。完整目录快照可达数百 KB，node 到 hub、hub 到浏览器两段 NDJSON 都按 `Accept-Encoding` 协商 gzip。每帧先刷新 gzip，再刷新 HTTP 响应，让进度帧及时可读。响应使用 `Cache-Control: no-store, no-transform` 和 `X-Accel-Buffering: no`。

效果（同样仿真，本机 hub 加 330ms 延迟，中位数）：手机冷启动 2512ms → 162ms，热启动 2456ms → 140ms；桌面 2442ms → 64ms。剩下的时间主要是解析和执行 `app.js`、排版整页。测量脚本做法：Playwright 持久化配置模拟冷/热启动，MutationObserver 记下 `#app` 显示且 `#side-groups` 有内容的时刻。

## 终端直连本机 node

浏览器和 node 在同一台电脑上时，终端（屏幕流、文字和按键）不经过 hub，直接走 node 本机界面端口下的 `/direct/`（`http://127.0.0.1:17788/direct/…`），回显从两次公网往返降到本机。

- hub 的 `POST /api/direct` 只在浏览器的来源 IP 等于这台 node 连 hub 的 IP 时，才向 node 要一个 12 小时的令牌。hub 经本机反向代理接收请求时，IP 取 `X-Forwarded-For`（`clientIP`，只在请求来自本机反代时才信这个头）。
- node 只认自己发的令牌，只开放终端那几条路由，跨源只接受 hub 页面和本机界面这两个来源。
- 请求不带自定义头、正文用 `text/plain`，省掉 CORS 预检。Chrome 允许 https 页面访问 `http://127.0.0.1`，可能会先问一次是否允许访问本机。
- 直连失败（node 重启后令牌作废、浏览器拒绝、不是这台电脑）就自动改走 hub，过一会儿再试。

## 侧栏状态用 node 推来的列表

hub 以前每次组装状态都要依次问每台电脑的 workspace、pane、agent 三个列表，还要逐个读空闲 agent 的屏幕，一次 1.5 秒以上；Duomu 对话的状态（`superState`）每次也要问一遍。现在 node 每 150ms 看一次本机 herdr，列表变了才用 `GET /api/watch` 推给 hub，10 秒没变也重发一次表示还活着。

- 只推 hub 显示用到的字段。pane 的 `revision` 和焦点一直在变，不去掉的话每次都算变化。
- 只有展示用的调用（`state`、`superState`，带 `withCachedLists`）用推来的列表。要据此动手的代码（起 Router、找 agent 名字）仍然现问，免得用到旧列表。
- 推来的列表超过 15 秒没更新就不用了。老 node 没有 `/api/watch`，hub 照旧去问它。

## 弹窗、抽屉和长文件

测量用 `scripts/bench/overlay/run.mjs`（参数见 `--help`），两份演示目录交替测。

- **弹窗和 `inert` 会重算整页样式**。`showModal()` 和 `inert` 在打开、关闭时各让所有参与布局的元素重算一次样式，元素越多越慢。`app-offscreen.js` 在这期间给长列表里屏外的行加 `data-offscreen` 跳过渲染，之后在空闲时分批去掉，每批都保持屏幕上的内容不动。新的长列表加进它的 `LISTS`；要用 `inert` 挡住页面时调 `setInert()`。分栏滑动和拖动列宽时不要跳过：行是按旧宽度记的高度，恢复时会变高变矮，正在读的内容会跳。
- **平时一行都不能留下**。`content-visibility: auto` 跳过的行不在 Chromium 的无障碍树里。
- **关着的手机抽屉也保留布局**（`content-visibility: hidden`），打开时只需绘制。它的样式不要按开关状态区分尺寸和边距，否则打开时又要重新排版。
- **长文件先画前几屏**（`app-file-rows.js`）。剩下的行在下一帧之后分段补上；要定位到某一行、恢复滚动位置时传 `allRows`，一次画完。
- **拖动时会变的尺寸不要继承**。`--side-set`、`--file-w`、`--run-w` 用 `@property` 声明成不继承，值直接写在用到它的元素上。WebKit 不会把显式 `inherit` 的变化传到布局，不能靠它往下传。

## 看不见的东西也在花时间

页面随便动一下，这一帧都要付一份固定开销，它随元素数量和合成层数量增长，与改了什么无关。大量会话时，桌面页一度有一半元素是悬停才出现的图标，65 个「运行中」圆点各占一个合成层。

- **持续动画只在看得见时跑**。每个在跑的 `transform` 动画都是一个合成层，屏外的也算。`.dot` 的转圈用 `content-visibility: auto` 让滚出视野的停下；它会按边框裁剪，伸到外面的部分靠 `overflow-clip-margin` 露出来，不支持的浏览器（Safari）保持原样。
- **悬停才出现的操作栏，隐藏时不给图标生成盒子**。按钮本身留着，键盘和读屏照常可用。显示操作栏的规则在 `opacity: 1` 旁边一并写 `--acts-icon: block`，漏写时 `hidden-parts-browser.test.mjs` 会失败。

## 打字时别让整页重新排版

- `toLocaleTimeString` / `toLocaleString` 带 options 时，每次调用都会新建一个格式器。Duomu 对话重绘时每条消息都要调几次，曾经占了重绘耗时的一半。格式器用模块级的 `Intl.DateTimeFormat`，只建一次。
- 自动长高的输入框（`grow`）先设 `height: auto` 再读 `scrollHeight`，会让整页重新排版，对话很长时每个字要几十毫秒。只在文字溢出或变短时才重新量，打字还在原来的行数里时什么也不改。
- **页面外壳上不挂 `:has()`**。`html`、`body`、`.main`、`#app`、对话视图和它的消息列表、侧栏列表上只要有一条，里面任何小改动都会让整块重算样式。页面级状态在改它的那段代码里加类：打开主对话 `view-duomu`、更新条 `has-update`、收件箱详情 `conv-detail-open`、悬浮提示 `icon-tips`、飞书阅读器 `#app.has-lark-file`、派单行 `.event.has-state`、消息列表 `.has-rail` / `.has-scrub`。`:has()` 只挂在具体组件上，目标要写出类名、id 或属性，只写标签也算太宽（`css-root-has.test.mjs`、`page-state-classes-browser.test.mjs`）。

测量方法：用 Playwright 打开线上页面，用 Event Timing 和 CDP `Performance.getMetrics` 看每次按键的处理时间、排版次数和长任务。

## 长对话的重绘

测量用 `scripts/bench/chat-latency.mjs`（参数见 `--help`），回归测试是 `scripts/test/chat-rendering-browser.test.mjs`。

- **不要让屏外消息长期跳过渲染**。`content-visibility: auto` 跳过的内容，Chromium 的无障碍树里没有，读屏用户读不到历史消息；页内查找和滚动看着都正常，不查无障碍树发现不了。
- **相邻规则要点名**。`* + *`、`li + li`、`div + div` 这类两边都没有类名的规则，不管写在哪个组件里，浏览器都会用到页面上任何一次节点插入：往对话开头插一行，后面的消息全部重算样式。同类兄弟之间写 `:not(:first-child)`，其他情况给其中一边加类名（`scripts/test/css-sibling-rules.test.mjs`）。
- **会变的自定义属性写在用它的元素上**。它会继承，写在 `#v-duomu` 或 `<html>` 上，每次变化都让整个对话重算样式。
- **会话的行**（`app-thread-keep.js`）。离开会话时把行收起来，回来先放回去，再由 `drawThread` 按最新消息改掉不同的行。放回的行先沿用离开前量好的尺寸（`data-returning`），只排版看得见的，其余在空闲时自动补完，一行都不能留下。尺寸要在视图隐藏之前量。新增会影响行高的全局开关时，同步加进 `lookOf()`。数量和元素总数有上限；退出登录、任何 401、事件流断开或重连都清空。
- **量位置时量整行**。对还没排版的行里面的元素调 `getBoundingClientRect`，浏览器会为它单独排版一次，循环里逐条量就是逐条排版。
- **消息对象要沿用**。侧边会话的消息没有稳定 id，界面按对象发号。快照里相同的消息用 `sameMessages` 换回旧对象，否则每个快照都会整份重写。
- **按着的时候不重画**（`app-press-hold.js`）。按下和抬手之间按钮节点被换掉，浏览器不会派发 `click`，点了没反应。按在对话上时重画先攒着，点击处理完、开始滚动或拖动、离开页面时补画，最长攒 1 秒。这期间屏幕上是旧消息、手里是新数据，所以由按钮找消息只能查 `_renderedMsgs`，不能查 `threadMsgs()`，否则会点到另一条上（`chat-press-hold-browser.test.mjs`）。
- **同一条消息的行只改变化的地方**（`app-row-patch.js`，只用于主对话）。时间跨一分钟、「刚完成」到期这类变化不该换掉整行，焦点和展开的面板会一起丢。只认服务端给的消息编号；会话消息没有稳定编号，不要靠时间和文字去猜是不是同一条，会把按钮接到别的消息上。没有编号的行和审批卡一律整行换：两边都取不到编号不等于是同一条，审批按钮被另一张卡沿用就会误批（`chat-row-patch-browser.test.mjs`）。
- **这些读取会强制排版**：`selection.isCollapsed`；没有选区时 `getSelection()` 的任何属性；`visualViewport.height`；手机布局下的 `innerWidth`。重绘路径上先缓存，等对应事件再重读。

## 新界面模块也要进轻量测试

`readAppFiles` 和 Go 的 `runAppJS` 只装配 `index.html` 里的 `app-*.js`。纯数据模块若使用其他文件名，真实页面能跑，轻量 harness 却会在初始化时缺依赖。新模块统一用 `app-*.js` 和 `duomuApp.register(function* ...)`，模型经 shared binding 暴露；不要为了让测试通过而跳过新模块。

高频 SSE 下，导航点、展开面板这类有焦点的 DOM 不应每次整片重写。按条目内容、目标节点、当前筛选和语言做签名；输入没变时只同步几何状态，展开面板的滚动位置也要保留。

## 自动化页切 tab 不等网络

自动化页的 tab 以前点了才请求 `/api/super/{triggers,timers,memory,settings}`，内容等接口回来才换。2026-11 用无头 Chrome 测量（单次接口请求 1.4–8.5 秒）每次切换 0.4–3 秒，旧请求晚到时还会把别的 tab 的内容画进当前 tab。现在：

- 每个接口的上次结果存在 `autoData`（也进启动快照），点 tab 先用它同步画出来，请求只负责刷新；画之前核对 tab 没变。进自动化页时同时预取其他 tab 的数据，没有缓存的 tab 先清空，不显示别的 tab 的内容。
- 定时、接入、设置有表单，刷新结果和已画的一样就不重画，免得冲掉正在填的内容。保存设置后在后台刷新缓存。
- 记忆页最重：所有文件的 Markdown 和编辑框。渲染结果按数据签名记住（`memHTML`），数据到达后空闲时先算好；切走时保留它的节点（不在编辑时），切回且数据没变就直接放回。
- 收件箱、线程的行和记忆的折叠块用 `content-visibility: auto`，长列表只排版屏幕内的部分。

v2026.1125.39 测量结果（无头 Chrome，点击到内容画出，事件处理时间 / Event Timing 时长）：桌面 2–11ms / 16–32ms，首次打开记忆约 30ms / 64ms。Pixel 7 尺寸加 4 倍 CPU 降速 10–55ms / 16–64ms，首次打开记忆约 105ms / 160ms，剩下的是解析和排版表单、Markdown 的时间。测量脚本用 Playwright 在 `#auto-tabs` 上记点击时刻，MutationObserver 等 `#auto-body` 变化后的下一帧，加上 Event Timing 的 `processingEnd` 和 `duration`。

## 读不到 pane 不等于 pane 关了

浏览器收到流的 `gone` 就显示「这个 pane 已经关闭。」并停掉这个流，不会自己恢复，所以只有 herdr 明确回 `*_not_found` 时才能发。连不上 herdr（它在重启或热升级，socket 暂时不在）、5 秒超时、node 正在重连（`machine_offline`），都只是这一轮没读到，下一轮再试。

- 对话流（`streamChat`）先问 `agent.get`：`agent_not_found` 说明这个 pane 没有 agent（shell，或 agent 还没起来），再读一下屏幕，`pane_not_found` 才是关了。`agent.get` 报别的错时，整轮跳过，不要当成 shell 发 `meta`，否则顶栏会闪成终端。
- 屏幕和日志流（`streamPane`）同样只认 `not_found`。两处共用 `notFound`（`server.go`）。
- hub 返回 502、503 或流断开时，普通会话和经 hub 的终端会关闭旧 EventSource，带抖动退避后重新打开。标题栏的「重连中」等首个可用帧到了才消失。每次新会话流可能先发 `reset` 再发快照，重连时要等快照核对历史边界，以保留能接上的已加载页。

## 聊天里的图片

2026-11 实测线上（桌面和 Pixel 7 仿真，从缩略图出现在页面到图片显示），你发的附件 0.8–2.5 秒，Duomu 回复里引用的截图 4–14 秒，再次打开一样慢。原因有三：

- **逐台串行找文件**。路径不带电脑，页面按 hub、各台电脑的顺序一台一台问，每次 404 都是一次往返（0.35–0.7 秒），文件在列表后面的电脑上就要等五六次。现在 `findFile` 同时问所有电脑，按原来的顺序取第一个有的，其余的请求取消。
- **原图过网**。1 MB 的照片从文件所在 node 经 hub 传到浏览器要 5.8 秒。缩略图请求 `?as=thumb`，文件所在的电脑把 PNG/JPEG 缩到 1320×780 以内（`thumb.go`，不透明的转 JPEG），450 KB 的截图变成约 100 KB，生成约 60ms。GIF、WebP、SVG 和小于 96 KB 的文件原样发。灯箱先显示缩略图，原图到了再换上。老版本 node 不认 `as=thumb` 时页面改要原图。
- **没有缓存**。响应是 `no-store`，图片只存在内存里，刷新就全部重取。现在缩略图存进 Cache Storage 的 `duomu-img`（最多 400 张），再次打开直接从本地显示。Duomu 自己命名的文件（`~/.duomu/images/`、`~/.duomu/uploads/`）不会变，不再请求；其他路径先显示存的，再后台取一次，内容变了才换。收到 401 或退出时删掉这个缓存。

你发的图片：上传要经 hub 到任务所在的 node，实测一张 450 KB 的截图约需 5 秒。消息先用浏览器里的原文件显示（`withLocalFiles`，用只有本页认得的 `/collie-local/…` 路径），上传完成后换成真实路径，这时已经用本地文件填进缩略图和缓存（`seedImage`），刷新和重开都不再请求。同一台电脑上的其他浏览器、换一台设备看，才要经 hub 取。

上传前浏览器先压缩（`shrinkImage`）：96 KB 以上的 PNG、JPEG、BMP 缩到 agent 读图的上限以内（长边 2576、375 万像素，Claude 高分辨率档；再大 agent 自己也会缩），转成 WebP（质量 0.85），文件名改成 `.webp`；浏览器不会写 WebP（Safari）时转 JPEG，透明处填白。没变小就传原文件，GIF、SVG、WebP 原样传。消息里显示的仍是浏览器里的原文件。2026-11 用 Chrome 测量：桌面截图 214 KB → 61 KB、319 KB → 137 KB，手机截图 1.0 MB → 208 KB，Pixel 7 照片 3.8 MB → 0.9 MB；压缩耗时 0.3–0.7 秒，照片约 2 秒。JPEG 同质量下截图只小到 60–77%，文字边缘还有毛刺，所以用 WebP。Claude、Codex 实测能读 WebP；Antigravity 依据文档支持，未实测。

图片就在浏览器所在的电脑上时，走终端同样的本机直连：`/direct/api/file` 只开放 `as=image` 和 `as=thumb`（不能下载，也不能打开 HTML）。页面第一次要这台电脑的图片时还不知道能不能直连，先经 hub，同时在后台探测。`~/.duomu/uploads/`、`~/.duomu/images/` 下的文件名只在一台电脑上有，哪台先答就用哪台，不再等排在前面的电脑回 404。其他路径按顺序取，能直连的本机排在消息来源之后、hub 之前，也不用等别的电脑。Chrome 访问 `127.0.0.1` 要用户允许访问本地网络。看图片只在这个权限已经是 `granted` 时才去探测直连（权限是打开本机终端时问的），绝不为看图弹出提示：v2026.1125.31 看到本机图片就探测，弹出的提示让部分自动化浏览器把页面交还给人，看起来像所有会话卡在骨架屏。没允许、查不到这个权限或不是 Chrome（Safari 拦截 https 页面访问 http）时，照旧经 hub。

首次看到别人的图片受网络限制：浏览器到 hub 一次往返约 330ms，加上 hub 到那台电脑的往返和传输，到不了 20ms。

## 多文件 HTML 预览

预览令牌有效期 10 分钟，只能读取签发时选定电脑上的 HTML 所在目录。实际读取的 hub 或 node 持有该目录的 `os.Root` 句柄，逐段读取可见路径，并在符号链接解析时检查目标。家目录、系统根目录、共享临时目录及隐藏目录中的报告走单文件预览。长时间打开原型后，重新从 Duomu 打开可续发令牌。

`/preview/` 下每份 HTML 都由阅读器放入不透明源的 `srcdoc`，相对资源路径以阅读器的 URL 为基准。CSP 的 `sandbox` 保持源隔离，外层阅读器的 `frame-src` 限制原型从 iframe 内发起导航。越出令牌前缀的浏览器请求会直接被 CSP 拒绝，服务端只处理通过路径和令牌校验的请求。


## 阅读器文件缓存

阅读器打开远端文件时先读节点。Hub 保留最近成功读取的预览正文，在节点断线或转发失败时回退，24 小时失效，复用既有正文大小限制。缓存按认证设备、节点和文件预览方式隔离，进程重启清空。正文总计最多 64 MiB、512 项。退出登录或移除对应设备会清理缓存。

路径栏出现「缓存内容」时，HTML 以单文件方式显示，运行所需的相对资源仍依赖节点。原件下载、目录列表和消息中的图片缩略图走各自原有的读取路径。
