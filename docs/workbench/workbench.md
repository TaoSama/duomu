# 工作台

工作台是侧栏底部田字格图标打开的页面（`#/wb`，模块页是 `#/wb/<id>`）。人在这里钉自己关心的网页和 Duomu 的页面，并为每个模块决定允不允许 Duomu 查看。Duomu 不在这里存业务数据，只留概览卡片上次读到的数字。

桌面领域栏按已保存的分组列出模块。手机点底部「模块」进入同一份分组列表。设置提供分组管理、模块设置和「添加模块」，支持网页、扩展视图和 Duomu 页面。

从工作台点「定时」「记忆」「电脑」留在工作台里打开，地址是 `#/wb/_/timers`、`#/wb/_/memory`、`#/wb/_/machines`，对应关系只写在 `web/workbench-shell.js` 的 `hostedPages`。页面仍是主应用的 `#v-auto`、`#v-devices`：`shared.view` 不变，数据、轮询和离开时的清理走原来的路由，`shared.hostedPage` 只决定外框（`body.wb-hosted`，左侧是工作台目录，收起主应用的侧栏和标签）。这时 `workbench.js` 只画目录，不画 `#wb-main`。主应用的 `#/auto/*`、`#/devices/*` 照旧。关掉工作台时，正打开的这类页面换成主应用里的同一页。

手机底栏是「今天 / 消息 / 模块 / Duomu」。消息页（`#/wb/_/messages`）聚合飞书和微信，角标统计非免打扰的未读会话。旧布局里固定的收件箱快捷入口留在设置页，主应用收件箱（`#/auto/inbox`）仍可从自动化进入。

「今天」简报和时间线使用已记录的 Duomu 待确认、事件和定时。点待确认条目可展开原文，直接选选项、忽略或点已看，效果和主对话里的同一张确认卡相同，所有设备同时更新。终端对话框直接显示主对话那张审批卡（要执行的命令、来源和选项），读不到内容、内容不完整或最近一次没读到时不给选项，只能去会话里看，hub 也会拒绝代答；起点判断不出来就算不完整（`approvalQuestion`）。选了但没收到 hub 确认的，只能用原来那条消息重试。已经答过的再忽略会返回 409。「交给 Duomu」只发出转交消息，事项仍待确认，并显示转交时间。「稍后」只管理当前浏览器的工作台，支持撤销。当天简报之后显示待处理、正在进行和成果。消息、决策、会话及结案记录可打开原处。常规定时留在时间线，定时产生的异常或待确认事项进入待处理区。

「昨天」按完成时间归集任务结案、顶层 Leader 完成和确认结果，可在时间线展开。简报的完成数只统计任务和确认。「明天」用浏览器所在时区划分日期，周期定时按各自保存的时区预估（未指定时沿用 hub 时区），包含当天的周期定时、一次性定时和任务跟进。最多列出 200 项安排，每条定时最多列出 24 次。

今日页「一眼」使用已固定模块的读数，以及消息、定时和电脑已有的统计；概览的卡片见下面「概览卡片」一节。已认证浏览器可读取敏感模块的首页实时摘要，摘要接口使用 `Cache-Control: no-store`。今日页给还没返回的摘要和读数各留一行，读取失败或没有内容时这一行写明结果、不收起，下面的内容不会因此移动；手机上过长的摘要先显示一行，点开看全文。有摘要可读的模块可以在本页助手中预览摘要，或带着当前模块的上下文问 Duomu。

工作台是内置扩展（`extensions/workbench/`，`runtime.feature`），在「接入」里打开才生效，默认关闭，升级也不自动打开。关闭时：侧栏入口隐藏，`#/wb` 回首页；`/api/wb*` 和 `/api/super/wb/*` 回 409，`duomu wb` 跟着报错；ROUTER.md 里不写 `duomu wb` 那段；keep 快照停；做梦不看工作台；其他扩展声明的模块也不显示。数据（模块、布局、token、快照、记忆笔记）一律不删，重新打开原样回来。开关一变，hub 推一次 super 事件（`workbench` 字段）并重写 ROUTER.md。

## 每日总结

hub 用小模型给每一天写一份总结，存进 `herd.db` 的 `day_summaries` 表，昨天的也能看（`internal/duomu/day_summary.go` 管时机和保存，`day_summary_model.go` 管选模型和提醒，`day_summary_write.go` 管材料和核对，`day_summary_filter.go` 管哪些内容能发出去，接口在 `day_summary_api.go`，提示词在 `templates/day_summary.md`）。

- **什么时候写**：hub 时区的 12、18、22 点，到点前主会话有新消息、任务有进展或做完才写，没有就跳过；错过的固定点恢复后补写一份。12–22 点之间又做完 5 件、离上次写或上一个固定点满 2.5 小时，加写一次；离下一个固定点不到 1 小时不加写。自动写一天最多 5 次，加写会先给后面的固定点和定稿留名额。暂停 Duomu 时不写。
- **换日和定稿**：一天从 hub 时区的 0 点起算，和页签一致，只在 `daySummaryCutHour` 一处定义。前一天在次日 4 点（`daySummaryFinalHour`）定稿，补上 22 点到 24 点的事，之后不再改写，SQL 也只更新没定稿的行。整天没有记录就不调用小模型。
- **手动更新**：不占自动次数，自己的上限是隔 2 分钟、一天 10 次，没有新内容不调用。
- **用哪个小模型**：kv `day_summary_model` 存提供方和模型。没选，或选的已经不在了，就提示去选，不换别的模型。失败不计入小模型报警。
- **失败**：离线、超时、报错或返回内容用不了，都保留上一份并说明原因，到下一个固定点再试；配置改了马上再试。手动更新失败也直接说明原因。
- **不重复写**：调用前先存下这次尝试。上一次可能还没答完时（2 分钟内）谁都不再写；写到一半重启或切换主站，同一次要等半小时，最多 3 次。保存时这一天的内容必须和开始时读到的一样，晚到的那份作废。检查只在主站的运行循环里跑，只读的 hub 会拒绝手动更新。
- **只写有记录的事**：发给小模型的只有当天任务的标题和状态，以及主会话每条消息的前 140 字；不发任务文件正文和汇报，不含外部会话、本页助手的问答、hub 发的卡片，也不带附件名、本地路径和网址。过滤在截短之前做：有像凭证的内容，整条不发；邮箱、手机号、证件或卡号遮掉。单独出现的邮箱用户名和被“…”截断的半截也遮掉，名单取自用量页的账号、本机登录信息和近 30 天主会话里出现过的完整邮箱。每条要点必须指向一条给过的材料，数字必须在那条材料里出现过。“待拍板”直接取待确认列表，不经过模型，标题和今日页“待你确认”用同一个函数取，太长时停在整句处，停在半句时留“…”；还在等的都算，给过去一天定稿时不列那天之后才提的。模型返回里的 HTML、链接和网址会去掉。

## 模块

- **网页**（`kind: web`）：
  - `url` 是人看的页面。`embed` 为 `iframe` 时嵌在工作台里，为 `tab` 时提供打开新标签的按钮；电脑和折叠屏点左侧目录直接在新标签打开网站，按钮所在的页面仍可从概览或网址进入。共用登录的网站打不开新标签（被浏览器拦下）时先进这一页，在这一页还被拦就在当前页打开。
  - 添加时，hub 用 `POST /api/wb/probe` 读页面每一跳的 `X-Frame-Options` 和 CSP `frame-ancestors`，再预选 `embed`。探测结果只作预选：浏览器登录后看到的响应头可能不同，人可以手动改。
  - `feed` 是给 Duomu 读的数据地址，概览卡片也从这里取数，返回 markdown、文本或 JSON。只读 token 存在 hub 的 `DUOMU_HOME/wb/secrets.json`（0600），接口只回 `has_token`。token 只发给填写时的来源（协议、域名、端口）：只改路径或参数照常用，来源变了就清掉，跳转到别的来源也不带。来源记在 `herd.db`，和 `secrets.json` 里的版本对不上时（比如退回旧版改过布局），旧 token 停用，要重新填。主备切换时 `secrets.json` 不随快照走：两台各自升级时已有的 token 接管后照常用，之后在主站新填的，备站上要重新填。读取失败时，日志和接口只写来源和错误类型，不写完整网址。
  - 首页读取 read 或 keep 档的 feed。Markdown 表格可用「标题 / 更新时间」等列，JSON 可用 `records`、`rows` 或 `items` 数组，也可用 `tables` 包含多组记录。摘要优先显示日期最新的记录，数据可提供 `total` 和 `updated_at` 作为汇总。
- **共享登录**（`hub_login`，默认关）：在任一设备登录一次，所有设备共用，见下一节。
- **快捷入口**（`kind: link`）：打开 Duomu 自己的页面。目标只能取 `wbLinks`（`internal/duomu/workbench.go`）里的值，前端的 `LINKS`（`web/workbench.js`）和它一一对应，`scripts/test/workbench.test.mjs` 会核对两边是否一致。
- **扩展视图**（`kind: extension`）：在「添加模块 → 扩展视图」选择已启用扩展声明的视图。扩展停用或运行电脑离线时，模块留在原分组。Home Assistant 的扩展视图与唯一同名网页模块并存，且网页属于扩展配置源的入口或标准仪表盘时，导航保留扩展视图，在其中提供「打开网页」。网页模块保留自己的设置、访问权限、共享登录和原有链接。
- 网页顶栏的「更多」提供适应宽度、全屏和加载诊断。打开新标签和刷新在电脑顶栏和手机「更多」里，加载失败时可重试。适应宽度和全屏继续使用当前 iframe。跨源页面的加载事件只说明导航结束，登录与页面可用状态由原站决定。打开或刷新时沿用浏览器登录态。等待超时或点「加载有问题」时，可参考 Hub 的匿名检测，再选「仍然显示页面」回到当前 iframe。
- 布局（分组和模块的顺序）存在 `herd.db` 的 kv 表，键是 `workbench`，所有设备共用一份。

## 共享登录

网页的登录态默认存在各设备的浏览器里，每台设备都要登一次。打开「共享登录」后，这个模块改为经 hub 打开，网站的 cookie 存在 hub 上，所有设备共用（`internal/duomu/workbench_proxy.go`、`workbench_jar.go`）。

- **前提**：hub 启动时带 `-wb-domain`（或 `DUOMU_WB_DOMAIN`），例如 `wb.example.com`，并配好 `*.wb.example.com` 的 DNS、通配证书和反代（Host 原样转给 hub）。这个域名要和 Duomu 同属一个站点（Duomu 在 `c.example.com`），因为会话 cookie 是 `SameSite=Lax`，不同站点的 iframe 收不到它。没有设置时，设置里不显示这个开关。
- **地址**：每个模块用自己的子域 `<随机前缀>-<id>.wb.example.com`，不挂在 Duomu 的路径下。这样它和 Duomu、和其他模块都不同源：网站的脚本拿不到 Duomu 的 token，也用不了别的模块的登录。以 `/` 开头的绝对路径也不用改写。
- **进入**：页面先 `POST /api/wb/enter` 拿一张 60 秒、只能用一次的票据，iframe 或新标签打开 `/__collie/enter?t=…`，hub 种下该子域的会话 cookie `collie_wb`（HttpOnly，12 小时），再跳到模块的网址。会话和随机子域前缀只存在内存里。Hub 重启后从工作台重新打开即可，保存在 hub 的网站登录继续有效。只有已登录的浏览器能拿票据；设备在「设备」页删掉后，它的代理会话和正在使用的连接立即失效。
- **转发**：网站发来的 `Set-Cookie` 全部存进 `DUOMU_HOME/wb/jar/<id>.json`（0600），转发请求时带上。不是 HttpOnly 的 cookie 同时发给浏览器，因为网站的脚本可能要读它（比如 CSRF token）。Duomu 自己的 cookie 和 `collie_wb` 不转给网站。`Origin`、`Referer` 改成网站自己的；指向网站自己的跳转改回代理地址。去掉 `X-Frame-Options` 和 CSP 的 `frame-ancestors`，换成只允许打开它的 Duomu 页面。WebSocket 和 SSE 照常转发。
- **只认模块自己的页面**：会话 cookie 是同站的，别的模块的脚本也会带上它。所以写请求要满足 `cookieAllowed`；子请求的 `Sec-Fetch-Site` 必须是 `same-origin`，跨源的只放行页面跳转；WebSocket 的 `Origin` 必须是模块自己。
- **登录态的去留**：设置里有「清除 hub 保管的登录态」（`POST /api/wb/logout`）。清除登录、关闭开关、删除模块或更改网址的来源时，hub 删除 jar 并停用原子域。只改同源网址的路径会保留登录。Agent 读数据仍然只用数据地址和只读 token，用不到 jar。
- **做不了的网站**：
  - 登录态存在 `localStorage` 或 `sessionStorage`、由脚本加 `Authorization` 头的网站：hub 收不到 cookie，各设备仍要各登一次。例如把管理密钥存在 `sessionStorage` 里的网关控制台。
  - 跳到第三方账号（Google、GitHub、Cloudflare Access 等）登录的网站：回调地址是网站自己的域名，不经过代理。
  - Passkey/WebAuthn：绑定网站自己的域名。
  - 页面里写死 `https://原域名/…` 的链接会离开代理，到那边要另外登录。
  - 网站看到的请求都来自 hub 的 IP，可能触发额外验证。
- **风险**：jar 等于一份长期有效的登录。hub 被攻破就会泄露，有的网站登出后旧会话仍然有效。只给自己的站点或低敏感的站点打开。

## 概览卡片

概览（`#/wb/_/modules`）每个网页和扩展视图一张卡，直接显示数字。hub 读来源并留住上次的值（`internal/duomu/workbench_cards.go`，取哪些数字在 `workbench_card_metrics.go`），页面画卡片（`web/workbench-cards.js`、`workbench-collage.js`），数字的写法统一在 `web/workbench-reading.js`，日期叫法在 `web/time.js` 的 `dayLabel`。

- **取数**：`GET /api/wb/cards` 立即返回上次的值和正在读的模块，过期的在后台各读各的，`?refresh=<模块 id>` 只重读这一个，`?refresh=all` 全部重读。页面藏起来时不问，露出来再补。扩展视图 1 分钟、`feed` 10 分钟过期。来源超时或出错只改这张卡的状态，数字留着；页面连不上 hub 时每张卡也这样写。只有已登录的浏览器能调用，响应 `no-store`。
- **存哪里**：`DUOMU_HOME/wb/cards.json`（0600）。只存数字、单位和时间，来源只存一个标识，不存网址。删除模块、换来源或停用扩展后，对应的数字一起清掉。
- **谁能看**：卡片给主人自己看，不受「允许 Duomu 查看」限制。敏感模块照样显示，和外部的会话仍然读不到。
- **取哪些数字**：扩展视图只取 `metric` 行里的数字，开关状态、摘要这类文字留在它自己的页面；`feed` 取「名称：N 条」这类计数行，或 JSON 自己写明的数字。值必须整个是「数字」「3 / 5」或它们加一个认得的单位（`workbench_card_units.go` 的清单，可写成「次/分」「/min」），单个字母的单位前要空一格；其他带数字的文字，比如住址、门牌号，不显示也不存。每张卡最多 6 个，超出时每种单位先留一个。JSON 写法：

  ```json
  {"metrics": [{"label": "用电", "value": 8.32, "unit": "kWh", "date": "2026-12-28", "tone": "warn", "at": "2026-12-29T19:45:00+08:00", "trend": [7.9, 8.1, 8.3]}]}
  ```

- **按天的数字**：带 `date`，扩展视图则在 `detail` 写「数据日期 · 2026-12-28」。页面按浏览器时区和这个日期写「昨天 / 前天 / 三天前」，更早写具体日期，过了午夜跟着变。当天的数还没到时，`value` 给 `null`（扩展给「暂无数据」），页面写「暂无数据」；0 就是真的 0。
- **趋势**：来源给了 `trend` 就用它。没给的，hub 每 30 分钟记一个点，只留 24 小时、最多 48 个，满 6 个才画。带日期的数字不记。
- **网页和扩展是同一个网站时**合成一张卡，数字来自扩展，「打开网页」进网页；左侧目录不变。是不是同一个网站由 hub 判断（`workbench_navigation.go`，目前只有 Home Assistant：扩展里填的地址和网页同源），只是同名不合并。网页自己填了数据地址时也不合并。
- **出错**：卡片写清原因，按钮直接到能处理的地方，比如「更换密钥」打开模块设置并停在密钥一栏。

自己的网站想嵌进工作台，让它的响应头带上 `Content-Security-Policy: frame-ancestors <Duomu 的地址>`，并去掉 `X-Frame-Options`。

## 允许 Duomu 查看

| 档 | 含义 |
| --- | --- |
| `off`（不允许，默认） | `duomu wb ls` 里不出现 |
| `read` | Duomu 和它派出的 worker 用 `duomu wb read ID` 现取 |
| `keep` | 在 `read` 的基础上，每天存一份快照到 `router/wb/<id>/<日期>.md`。内容和上一份相同时不写新文件，保留 30 天。做梦时提炼进 `memory/notes/wb-<id>.md`，敏感模块写进 `wb-private-<id>.md` |

- Agent 用的两个接口在 `/api/super/wb/ls` 和 `/api/super/wb/read/<id>`：已配对的电脑的 token 只能访问 `/api/super/`，而 Duomu 和 worker 可能跑在任何一台电脑上。改布局、token 和探测的接口在 `/api/wb`，电脑的 token 访问不到。
- **谁能读**由 hub 判断。它按 CLI 传来的 `HERDR_PANE_ID` 认出调用者，规则如下：
  - 不在 herdr 里运行时，浏览器登录态和 hub 主令牌可以读。已配对电脑的令牌需要能识别的 pane。
  - Duomu 本身，以及它派出的 worker：可以读。
  - 其他 Agent：拒绝。
- **敏感模块**不允许在「和外部的会话」里读取。外部会话指：
  - worker 所在或订阅的线程以 `ext:` 开头。
  - Router 本轮实际收到的投递包含 `ext:` 线程事件。
- 这条规则只防误用，不是沙箱：Agent 有 shell，仍然可以直接读快照文件。
- 页面上的「发给 Duomu」按钮由人主动点击，可以读任何有 `feed` 的模块，用的是 `?human=1`。`human=1` 和不带 pane 都是调用方自报的：拿到 hub token 的进程都能这样调用，所以这条规则同样只防误用。
- 快照在 tick 开头检查，每分钟最多检查一次，不依赖 herdr。失败后每小时重试，原因显示在模块列表上。内容没变时不写文件，也就不会因此触发做梦。`router/wb/` 跟着 router 文件夹同步到 Duomu 运行的电脑（`router_remote.go`），做梦时读的就是那里。

## 本页助手

提交问题后可以留在抽屉里等待 Duomu 回答。同一问题的多条回复按收到的顺序显示。关闭抽屉会停止读取状态，原标签页重新打开时会接着查看。等待超时后仍能收到晚到的回答。

提问沿用当前模块的人工读取和共享档。浏览器通过 `POST /api/wb/asks` 入队，再用 `GET /api/wb/asks/{id}` 读取自己的问答。Router 每次收到一条助手问题，并使用投递中给出的 `duomu reply --re` 引用回到对应抽屉。主对话、通用事件历史和外部通知不会收到这段问答。「发送摘要」和「在 Duomu 里继续」沿用各自的原入口。

主密码登录的私有问答标识随浏览器会话保留，配对浏览器的标识随设备登录保留。标签页只保存问答 ID。Router 及其宿主处理问答正文，有原始终端或文件读权限的运维操作者仍能查看原始记录。

Router 在远程电脑上运行时，私有问答会排队，等该电脑的 Duomu 支持过滤私有转录后再投递。

## 安全

- iframe 设置了 `sandbox`，但不带 `allow-top-navigation`，被嵌的网页不能把 Duomu 页面跳走。`allow-same-origin` 指的是被嵌网页自己的源，它读不到 Duomu 的 token。
- **不要把第三方站点反代到 Duomu 自己的域名下**：同源之后，那个站点的 JS 能读走 Duomu 的 token。「共享登录」因此给每个模块一个独立的子域。
- Duomu 的 cookie 是 `SameSite=Lax`，同站的其他子域（被钉的自己的网站也算）发来的请求也会带上它。所以凭 cookie 的写请求（非 GET/HEAD）必须来自 Duomu 自己的页面：`Sec-Fetch-Site: same-origin`，或 `Origin` 的主机等于 `Host`，否则这个 cookie 不算数（`cookieAllowed`，`internal/duomu/hub.go`）。CLI、node 和别的 hub 用 `Authorization` 里的 token，不受影响。
- 和 Duomu 同属一个站点的网页（例如 `a.example.com` 与 Duomu 所在的 `c.example.com`）嵌入后，`SameSite=Strict` 的 cookie 照常发送，登录态能保持。前提是对方的 `frame-ancestors` 允许 Duomu 的源。

## 扩展视图协议

扩展可声明多个视图，每个视图以 `扩展 ID:视图 ID` 标识。工作台分配稳定的路由 ID，布局保存分组、顺序、标题覆盖和共享偏好。图标、默认标题和能力取自清单。完整示例声明如下。

```json
{
  "contributes": {
    "connector": { "id": "fixture", "capabilities": ["status"] },
    "workbench": [
      {
        "id": "panel",
        "title": "示例面板",
        "icon": "◇",
        "group": "fav",
        "version": 1,
        "capabilities": ["render", "read", "action"],
        "sensitive": true
      }
    ]
  }
}
```

`group` 可以匹配现有分组的 ID 或名称。`version` 默认为 1。`render` 为必需能力，`read` 和 `action` 按需声明。模块默认不共享，清单标记敏感时，布局设置保持这一标记。停用、离线或不再支持读取的模块会从 Agent 列表和快照调度中移除。

- `workbench.render` 接收 `{view}`，返回 `{version: 1, status?, summary?, updated_at?, sections: [{title, rows}]}`。`summary` 是最多 500 个字符的纯文本结论。行字段为 `kind`（`text` 或 `metric`）、`label`、`value?`、`detail?`、`tone?`、`trend?`、`action?`。`tone` 可选 `ok`、`warn`、`bad`，其他值按普通行绘制。趋势最多 32 个数字，动作字段为 `{id, label, disabled?}`。单次响应最多 64 KiB、80 行。宿主以文本绘制结论、标签和值，未知行类型显示兼容提示。
- `workbench.read` 接收 `{view, purpose}`，目的为 `agent`、`human` 或 `snapshot`，返回 `{markdown, data_at?}`。扩展负责按目的选择、脱敏并限制字段。宿主附加来源与时间，输出上限 32 KiB。浏览器可预览并确认发送摘要。
- `workbench.action` 准备阶段接收 `{view, phase: "prepare", action, operation_id}`，只读取当前状态，返回 `{title, detail, expected}`。详情描述对象、当前状态、预期结果和影响，`expected` 为不透明的状态版本。浏览器同源会话确认后，Hub 消耗绑定到该会话和当前运行实例的一分钟票据，转发 `{view, phase: "execute", action, operation_id, expected}`。同一模块一次只执行一个操作，并发提交返回 409。扩展须用白名单重新校验动作，执行前校验状态版本，并按操作 ID 去重。状态回读成功后返回 `{message}`。RPC 失败时，页面提示结果未确认，由人刷新后决定是否再次确认。此调用路径仅由浏览器工作台提供。
