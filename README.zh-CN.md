<p align="center"><picture><source media="(prefers-color-scheme: dark)" srcset="web/icon-dark.svg"><img src="web/icon.svg" width="72" alt="Duomu"></picture></p>

<h1 align="center">Duomu</h1>

<p align="center"><b>在手机和桌面放牧多台电脑上的一群 Agent</b><br>
Claude Code · Codex · Antigravity · 内置助手：Collie</p>

<p align="center">
<a href="#快速开始">快速开始</a> ·
<a href="#android-伴侣">Android 伴侣</a> ·
<a href="#自动化内置扩展与扩展市场">扩展</a> ·
<a href="https://github.com/TaoSama/duomu/releases">下载</a> ·
<a href="#开源协议与上游署名">协议</a> ·
<a href="README.md">English</a> | <b>中文</b>
</p>

在 Duomu 里，电脑上开着的 Claude Code、Codex 和 Antigravity 会话可以直接在手机或浏览器里接着聊、看进度、处理终端确认，不用一直守在电脑前。也可以直接把目标交给内置助手 **Collie**（Router），让它挑选电脑和 Agent、并行派活、盯紧长任务，再把精炼结论和点选决策汇总到同一个对话里。

<p align="center"><img src="docs/img/demo.webp" alt="在 Duomu 里选择派活电脑和思考强度，向 Collie 发送任务，查看 worker 回报并点选回复" width="900"></p>

## 核心能力

- **连接多台电脑，节点不用开端口** — 在一台常开的 macOS 或 Linux 电脑上运行 `hub`（默认监听 `0.0.0.0:7788`，需对浏览器和节点可达），其他电脑用 `collie node` 发起出站 `yamux` 隧道接入（节点无需开放入站端口、不用配 SSH，NAT 后可用且断线自动重连）。在「设备 → 电脑」查看在线状态、Agent 数量和 CPU、内存、网络、Token、磁盘指标，在界面内直接更新节点，还能把多台彼此隔离的 hub 聚合到同一个侧栏。
- **一套 Web / PWA 覆盖手机和桌面** — 单个 Go 二进制内嵌全部前端资源（不依赖外部 CDN）。手机可通过 HTTPS 访问后添加到主屏幕当作 PWA 使用，已接入的电脑也能经本地 `http://127.0.0.1:17788` 安装成独立桌面应用。内置 4 套外观皮肤、深浅主题、跨设备已读同步、可收起的送达回执，以及直达待决策卡片的浏览器 Web Push 通知（需安全上下文，支持 HTTPS 或 node 本机 `127.0.0.1` 回环地址）。
- **任务督办与交付追踪** — 在主聊天旁或输入框上方停靠/固定任务面板，直接打开任务关联的 GitHub PR 查看改动；Collie 用 `collie task` 对长任务做有证据的跟进检查，发现停滞及时处理，重启 Router 也能接上进度。
- **富文本、图表、HTML 卡片与文件阅读器** — 消息支持提示块、`kpi` 与 `timeline` 卡片、离线 `mermaid` 图表（支持可点击 `@note` 注解、缩放拖动与下载 SVG）、清洗后的 `svg` 预览、沙箱 `html-card` 预览、折叠 `<details>` 和表格一键复制（TSV / MD）。点击文件或目录链接即可在内置阅读器中浏览目录、看图库、离线缓存，并可在消息里选中文字直接引用批注到输入框。
- **直接管理会话与接管外部终端** — 随时在任意电脑启动 Agent 或终端，在对话、实时屏幕和日志间切换；空闲的 Codex（0.164+）与 Antigravity 支持就地切换模型；支持 `/` 命令与技能补全、终端确认框点选卡片，以及一键将其他终端或桌面应用里跑着的会话接管到 `herdr`。
- **内置扩展、自定义定时与扩展市场** — 内置飞书（本人身份）、微信（iLink）、工作台与订阅用量扩展；支持单/多时间点自定义定时（`daily 09:00,18:00`、`weekdays`、`weekly`、`every`、`in`、`at`）与内联编辑、各类 Webhook，以及基于 GitHub 仓库的扩展市场。
- **Android 伴侣（Android 16+）** — 原生 Android 应用，粘贴一条 HTTPS 配对链接即可配对，首页聚合待决策、进行中任务和收件箱，支持应用内一键作答、桌面小组件、实时状态通知、后台 SSE 同步与应用内官方版本更新。

## 界面预览

<table>
<tr>
<td width="62%"><img src="docs/img/hero-light.webp" alt="按项目分组的侧栏、Collie 的派活设置与 worker 回报"><br><sub><b>和 Collie 对话</b>：按项目找会话，在输入框配置派活并查看 worker 回报。</sub></td>
<td width="19%"><img src="docs/img/phone-list.webp" alt="手机列表里的待确认会话"><br><sub><b>手机列表</b>：从「需要你」找到待确认会话，也可按电脑和 Agent 筛选。</sub></td>
<td width="19%"><img src="docs/img/phone-ask.webp" alt="手机上的决策卡片"><br><sub><b>决策卡片</b>：查看待执行命令，点选一项即可回复。</sub></td>
</tr>
<tr>
<td colspan="3"><img src="docs/img/agent.webp" alt="Codex 对话中的模型、上下文用量和工具步骤"><br><sub><b>Agent 对话</b>：查看模型、思考强度、上下文用量与结构化工具步骤。</sub></td>
</tr>
</table>

更多截图：[会话菜单](docs/img/hero-dark.webp) · [设备监控](docs/img/devices.webp) · [实时屏幕](docs/img/screen.webp) · [自动化与记忆](docs/img/memory.webp)

## 快速开始

Duomu 支持 **macOS** 和 **Linux**（`amd64` / `arm64`）。为保证老用户无感升级，命令行二进制仍为 `collie`、数据目录仍为 `~/.collie`。安装脚本会把二进制装到 `~/.local/bin/collie`（发布带校验和时自动校验 SHA-256），自动尝试安装并启动 `herdr`、为本机已有 Agent 补齐集成，并注册后台服务（macOS 用 `launchd`，Linux 用 `systemd --user`）。

### 1. 启动 hub

在一台常开的电脑上执行：

```bash
curl -fsSL https://collie.taoai.site/install.sh | sh -s -- hub
```

用浏览器打开脚本打印的地址，首次登录使用 `~/.collie/token` 里的主令牌。如需指定二维码、配对链接和文件下载链接使用的地址，在命令末尾加上 `--url https://your-host.example.com`（或 `http://<内网 IP>:7788`）。Linux 上建议执行一次 `loginctl enable-linger`，让用户服务在退出登录后继续运行。

### 2. 配对手机或浏览器

在 hub 上运行 `collie pair`，或在已登录浏览器里打开「设备 → 连接」。手机扫码、在登录页输入 8 位一次性配对码（10 分钟有效），或直接复制配对链接均可完成配对。手机端安装为 PWA（添加到主屏幕并启用 Service Worker）以及在手机或远程浏览器开启 Web Push 通知，需要通过 **HTTPS** 访问 hub（配合 HTTPS 反向代理或隧道并用 `--url https://…` 指定地址；桌面端经 node 本机 `127.0.0.1` 回环地址访问同样属于安全上下文）。

### 3. 加入其他电脑

**首次安装（自动注册后台服务）：** 在「设备 → 连接」点「生成连接命令」，把安装脚本命令复制到目标电脑上执行：

```bash
curl -fsSL https://collie.taoai.site/install.sh | sh -s -- node --hub http://192.168.1.20:7788 --code YOUR_CODE
```

通过安装脚本配对后，node 会将连接信息保存在 `~/.collie/node.json` 并作为后台服务常驻（macOS 用 `launchd`，Linux 用 `systemd --user`）。

**已安装 `collie` 的电脑：** 在 hub 上运行 `collie pair --computer`，再在那台电脑直接运行打印出的 `collie node --hub … --code …` 命令（直接运行会写入 `~/.collie/node.json` 并在前台连接，不注册后台服务）。

每台配对的手机、浏览器或电脑都使用独立令牌，可在「设备」页随时单独撤销。跨网络访问时请配合 Tailscale、VPN 或 HTTPS 反向代理使用。

### 4. 安装桌面应用（可选）

运行 `collie node` 的电脑默认同时在 `http://127.0.0.1:17788` 提供同一套 Web 界面。用 Chrome 打开并登录，点地址栏的「安装 Duomu」即可装成独立桌面应用。可用 `--ui` 修改监听地址，或传 `--ui off` 关闭。

### 更新

打开「设备 → 电脑」，展开目标电脑卡片的「详情」，有新版时点「更新到 vX」即可；也可以在对应电脑上重跑安装命令。更新 `node` 时只需传 `node`，无需重新配对；更新 `hub` 时保留原先传过的 `--url` 等参数。

如果不注册后台服务（脚本仍会检查 `herdr`，可能启动已安装的 `herdr`，并按需安装缺失的 `herdr` 与 Agent 集成；如需纯二进制文件，可直接从 [Releases](https://github.com/TaoSama/duomu/releases) 下载对应平台产物）：

```bash
curl -fsSL https://collie.taoai.site/install.sh | sh
```

可用 `COLLIE_VERSION` 指定版本，用 `COLLIE_BIN_DIR` 指定安装目录。

## 日常使用

- **和 Collie 对话与派活** — 直接在主聊天里描述目标，输入框里的「派活」可为当前消息单独指定目标电脑、Agent 类型、启动别名、模型和思考强度。页面顶部展示 Collie 自己的模型、思考强度、上下文用量（有数据时）以及所在电脑。主聊天跨设备同步已读位置：点未读按钮先定位到分隔线，再点跳到最新并标为已读。选中消息里的任意段落即可直接引用并写批注进输入框，也可以把送达回执收起，让对话流保持清爽。
- **任务面板、任务督办与交付** — 点主聊天顶部的「进行中的任务」，可将任务面板停靠或固定在主聊天旁或输入框上方；点开任务卡的「交付」可并排阅读已关联的 GitHub PR：worker 所在电脑能用 `gh` 读取仓库，且能核对本轮推送、分支与 PR 的 HEAD 提交唯一匹配时自动关联（匹配到多个或无法确认时会放弃自动关联，也可点图标粘贴 PR 链接手动绑定）。Collie 通过 `collie task` 跟踪长任务进度、按节奏督办复查，并用核实过的证据判断停滞。还可在设置中打开实验性的「话题与目标」开关，用话题栏和目标页组织并行事项。
- **富文本、图表、HTML 卡片与文件阅读器** — 回复支持提示块（`> [!NOTE]` / `TIP` / `IMPORTANT` / `WARNING` / `CAUTION`）、任务列表、实体胶囊、`kpi` 和 `timeline` 卡片、离线 `mermaid` 图表（流程图、时序图、状态图、ER 图、类图、甘特图、饼图，支持可点击 `@note` 注解、缩放拖动与下载 SVG）、清洗后的 `svg` 预览、沙箱 `html-card` 预览、折叠 `<details>`、长代码折叠、Diff 统计以及一键复制表格为 `TSV` 或 `MD`（详见 [docs/design/rich-text.md](docs/design/rich-text.md)）。点击文件或目录链接可在内置阅读器中逐级浏览、使用离线缓存，并在同目录画廊里左右切换图片；在主聊天中可用 `collie reply --file machine:/path/report.md "评审报告"` 附上其他电脑的文件卡片（`machine` 可填已加入电脑的 ID 或名称）。
- **直接管理会话与侧栏整理** — 点侧栏「+」在任意电脑和目录启动 Agent 或终端，可指定名称与首条任务，并随时在对话、实时屏幕和日志间切换。空闲的 Codex（0.164+）与 Antigravity 支持就地切换模型。在行首或空格后输入 `/` 可按当前电脑和目录实时补全内置命令、技能与自定义命令（Codex 技能按 `$名称` 插入）。「全部」和电脑视图按项目分组，「状态」视图聚合「需要你」「进行中」「完成未看」，支持按 Agent 筛选，多选会话后一起标为已读或未读、置顶或归档；电脑掉线时它的项目原位保留（只读，刷新后也在），可展开「已停止 / 已归档」，并在「自动化 → 设置」里开启停止后延时自动归档（默认关闭，默认 24 小时）。
- **决策卡片与通知直达** — 可识别的终端确认框会渲染为点选卡片，并可随时切到「查看终端」核对原始画面。浏览器 Web Push（需安全上下文：手机和远程访问需 HTTPS，桌面端也支持 node 本机 `127.0.0.1` 回环地址）、飞书和 Webhook 通知都不附带原始终端画面：终端确认通知只带任务/会话名与选项，Collie 发起的 `--opt` / `--check` 提问通知还可附带问题首行。浏览器通知点击直达对应卡片（`#/d/...`），飞书与 Webhook 通知在 hub 有可用地址时（配置了 `--url` 或记录到浏览器访问地址）同样附带直达卡片链接。仅当浏览器支持通知操作按钮且能容纳全部选项时，才可在系统通知上直接点选作答（Chrome 最多容纳两个选项；iOS/Safari 点击通知打开页面）。在「偏好设置」里可调整深浅主题、4 套外观皮肤、字号、发送键、默认视图和浏览器通知。
- **接续其他终端里的会话** — 支持的外部会话也会出现在侧栏（在「偏好设置」开启「显示其他终端里的只读会话」即可看到纯只读会话）。点击「在 herdr 里接管」会结束原终端里的 Agent 进程，并在 `herdr` 中恢复同一段对话，原本通过 shell alias 启动的也会沿用同一个 alias。

## Android 伴侣

Duomu 提供原生 Android 伴侣应用（**最低要求 Android 16+ / API 36**），通过 [GitHub Releases](https://github.com/TaoSama/duomu/releases) 的独立 `android-v*` 标签发布（附签名 APK 与 `SHA256SUMS` 校验文件）。

- **前置条件与单链接配对** — 先为 hub 配置可访问的 **HTTPS** 地址（`--url https://…`），然后在已登录浏览器中打开「设备 → 连接」，复制「连接手机或平板」下的 HTTPS 配对链接并粘贴到 App，确认设备名称后点击「配对」。凭证由 Android Keystore 保护，也可随时在 hub 的「设备」页撤销。
- **首页总览与快捷决策** — 首页汇总待处理决策、运行中任务、今日完成、收件箱、电脑和定时任务。已看和最多三个选项的决策可直接在 App 内提交，完整对话回复和任务交付可通过深链直达 Duomu PWA（浏览器需保持同一个 hub 的登录会话）。
- **桌面小组件、状态通知与自检** — 支持可调尺寸、分模块筛选的桌面「待答信箱」小组件、实时状态通知与后台 SSE 保活同步；内置「运行自检」检查通知通道和电池限制，并可在 App 内检查和安装官方签名版本更新。

## 自动化、内置扩展与扩展市场

### 事件、自定义定时与记忆

- 在「自动化 → 事件」查看进入 Collie 的所有事件与线程，在「自动化 → 设置」配置 Collie 的启动参数与默认派活选项（重启 Collie 前会先整理空闲会话的记忆，换机时先同步旧机记忆），在「自动化 → 记忆」查阅或触发整理长期偏好、项目笔记与任务。
- 在「自动化 → 定时」创建并内联编辑定时任务，或在终端用 CLI 新建、查看和删除（`collie timer add`、`collie timer ls`、`collie timer rm`）：支持固定间隔（`every 2h`）、单/多时间点周期（`daily 09:00,18:00`、`weekdays 09:00,18:00`、`weekly mon,thu 09:00,18:00`）和一次性定时（`in 30m`、`at 2026-11-18 09:00`），并可指定发往某个 worker、线程或已打开的收件箱会话。
- 在「自动化 → 接入」复制 GitHub（Content type 选 `application/json`）、飞书或通用 Webhook 地址。通用 Webhook 接收包含 `text`、`thread`、`from`、`id` 的 JSON，并支持用 `X-Idempotency-Key` 去重。
- 终端里用 `collie say` 给 Collie 发消息（正文含反引号或 `$` 时请使用单引号 heredoc）：

  ```sh
  collie say <<'EOF'
  帮我检查 `go test ./...` 的结果。
  EOF
  ```

### 内置扩展

内置扩展统一在「自动化 → 接入」管理，消息与工作台扩展均**默认关闭**（仅「订阅用量」默认开启）：

| 扩展 | 说明 |
| --- | --- |
| **飞书（以你本人身份）**（`larkx`） | 扫码登录后，飞书会话进入「自动化 → 收件箱」。你本人在任意会话发出以触发词（默认 `/ai`）开头的消息，都会交给 Collie 或该会话的专属 Agent 处理，先标出处理中状态，做完带可配置尾标（`{agent}`、`{model}`、`{effort}`、`{elapsed}` 等）原路回复。支持发图、表情回应、话题操作与可选已读回写。 |
| **微信**（`wechat`） | 内置 iLink 机器人，扫码绑定后你私聊它的消息直接交给 Collie，回复原路发回微信且不带尾标。 |
| **工作台**（`workbench`） | 开启后点侧栏底部田字格进入 `#/wb`，把常用网页（自动探测 iframe 嵌入或新标签打开，配合 `--wb-domain` 还可由 hub 保管登录态跨设备共用）、Collie 快捷页和扩展视图按分组放一起。每个模块单独设置给 Agent 的权限：`off`、`read`（`collie wb read` 按需读）或 `keep`（每天存快照并提炼进记忆）；首页提供今天 / 昨天 / 明天简报，敏感模块不会在外部聊天里被读取。详见 [docs/workbench/workbench.md](docs/workbench/workbench.md)。 |
| **订阅用量**（`usage`，默认开启） | 汇总所有在线电脑上本机登录的 Claude Code、Codex、Antigravity 订阅额度（按账号去重、仅在各机本地只读查询），在会话顶部标题栏状态槽与抽屉中展示剩余额度、重置时间与今日用量。 |

### 扩展市场

扩展市场将 GitHub 仓库发布的扩展接入 Duomu，方便浏览、安装与更新。Duomu 默认内置公开市场 [TaoSama/duomu-extensions](https://github.com/TaoSama/duomu-extensions)（`main` 分支，无需 Token）。

1. 打开「自动化 → 接入 → 扩展市场」，挑选扩展并点击「安装」。
2. 回到「接入」打开已安装的扩展，按提示完成配置或登录。市场发布新版后可在市场页点「刷新」检查更新。

点「停用」可暂停读取该源和更新检查，点「移除」会从列表删去（升级后会记住你的选择，已安装的扩展照常可用）。

#### 添加自己的扩展市场

如需分发个人或团队私有扩展，可创建一个 GitHub 仓库：根目录放 `collie-marketplace.json` 索引，指向仓库内的 `extensions/<id>/` 目录（`path`）或挂载在 Release 上的 `.tar.gz` 编译包（`package`，带 SHA-256 与文件大小），每个扩展包含 `collie-extension.json` 清单。

在「自动化 → 接入 → 扩展市场 → 添加市场」填写 `owner/name` 及可选分支或标签；私有仓库需提供一个只授权该仓库 `Contents: Read-only` 权限的细粒度 GitHub Personal Access Token。Token 只保存在 hub 本地（`0600`），运行扩展的 node 无需配置。

扩展协议、清单规范与打包方式见 [extensions/README.md](extensions/README.md)。

## 架构与工作原理

```text
浏览器 / PWA / Android ──HTTP + SSE──▶ collie hub（单 Go 二进制，内嵌 web/）──NDJSON──▶ herdr.sock
                                           ├─ 原生 JSONL 会话解析与实时 xterm.js 终端
                                           ├─ Super-Agent：Trigger 收件箱 → Router → Workers（SQLite WAL）
                                           ├─ 内置扩展、扩展市场宿主与工作台
                                           └─ 出站 yamux 隧道 ◀── collie node + herdr（macOS / Linux）
```

- **Hub 与 Node** — 一台常开电脑运行 hub，其他电脑运行 `collie node` 主动发起出站 `yamux` 隧道连向 hub，转发本机 `herdr` 事件、pane 请求和运行在 node 上的扩展。Agent 跑在 `herdr` 里，关掉浏览器也不会中断。
- **Router 与 Worker** — 聊天、Webhook、定时器、扩展消息与 worker 回报统一作为 Trigger 进入收件箱，先按来源策略（`respond` / `candidate` / `ignore`）过滤，再交给 Router 或订阅该线程的 worker。正文超过 700 字符时会内联预览，完整内容可用 `collie show <id>` 取回。
- **持久化** — 运行状态存在 SQLite（`~/.collie/herd.db`），长期笔记、任务文件和每日整理的记忆保存在 `~/.collie/router/memory/`，Router 重启或换机都能平稳衔接。

## 进阶与参考

<details>
<summary><b>连接多个 hub</b></summary>

当多台电脑处于彼此无法直连的网络时，可以在每个网络各跑一台 hub。在主 hub 的「设备 → 连接 → 其他 hub」粘贴另一台 hub 的手机配对链接，对方会话就会带着来源标记并入同一个侧栏，每台 hub 各自调度连到自己的电脑。hub 之间无需互通，只要浏览器能分别访问每台 hub 即可；HTTPS 页面连接其他 hub 时同样需要使用 HTTPS 地址。

</details>

<details>
<summary><b>CLI 命令参考</b></summary>

Router、worker 和终端用户共用同一个 `collie` 二进制（在已加入 hub 的电脑上会自动通过 `~/.collie/node.json` 转发给 hub）：

```bash
collie reply [--re ID] [--opt "选项"]... [--check] [--file 路径]... "…"  # Router → 你
collie spawn [-kind claude|codex|antigravity] [-machine 电脑] [-cwd 目录] \
             [-model ID] [-effort 强度] [-alias 别名] [-name 名称] \
             [-thread 线程] [-subscribe] [-resume worker] "任务"         # 启动 worker
collie send <worker> "追加指令"                                           # 给运行中的 worker 发消息
collie report "摘要或 BLOCKED: 需要决定的问题"                            # worker → Router（按 HERDR_PANE_ID 识别）
collie answer <worker> <选项>                                             # 回复 worker 的终端确认框
collie subscribe [--off] <worker> <thread>                                # 将线程事件直达指定 worker
collie stop <worker>                                                      # 停止 worker
collie show <id>                                                          # 取回超过 700 字被折叠的正文
collie list                                                               # 查看 worker、电脑、线程与定时器
collie search [--scope S] [--limit 10] [--thread T] [--json] <query>      # 检索历史对话、worker、主题、记忆与文件
collie task list | start|progress|review|wait|resolve|close <slug> [参数] # 有证据的任务督办与状态流转
collie timer add [--thread T] [--to worker] "<时间表达式>" "内容"         # 添加周期或一次性定时
collie timer ls | rm <id>                                                 # 查看或删除定时任务
collie thread rm <id>...                                                  # 删除事件线程（chat:main 受保护）
collie wb ls | read <模块>                                                # 读取已授权的工作台模块
collie ext list | do <扩展> <动作> [--arg k=v | --json '{…}'] [--raw]     # 调用已启用扩展的动作
collie say "…"                                                            # 以你的身份给 Collie 发消息
collie hook <source> "…"                                                  # 注入一条测试外部事件
collie pair [--computer]                                                  # 打印手机配对二维码或电脑加入命令
collie node [--hub URL --code CODE] [--name 名称] [--ui 地址|off]         # 将本机加入 hub
collie version                                                            # 查看版本号
```

</details>

<details>
<summary><b>启动参数、环境变量与 <code>~/.collie</code> 目录</b></summary>

运行 `collie`（或 `collie serve`）启动 hub，前端资源全部内嵌在二进制中：

| 参数 | 环境变量 | 默认值 | 说明 |
| --- | --- | --- | --- |
| `-addr` | `COLLIE_ADDR` | `0.0.0.0:7788` | hub 监听地址 |
| `-socket` | `HERDR_SOCKET_PATH` | `~/.config/herdr/herdr.sock` | 本机 `herdr` Unix socket |
| `-token` | `COLLIE_TOKEN` | 自动生成并写入 `~/.collie/token` | 主访问令牌 |
| `-url` | `COLLIE_URL` | 自动探测本机局域网地址 | 用于二维码、配对链接和文件下载链接的对外地址 |
| `-wb-domain` | `COLLIE_WB_DOMAIN` | 关闭 | 工作台由 hub 保管登录的代理根域名（`<host>.<domain>`） |
| — | `COLLIE_HOME` | `~/.collie` | Collie 数据目录 |
| `node -ui` | `COLLIE_UI` | `127.0.0.1:17788` | node 本机 Web 界面代理地址（传 `off` 关闭） |

> 请妥善保管主令牌；其他手机、浏览器与电脑均通过配对获得独立令牌，可随时单独撤销。

| `~/.collie` 下路径 | 用途 |
| --- | --- |
| `herd.db` | SQLite（WAL）：事件、线程、worker、对话、定时器、设置与已配对设备令牌哈希 |
| `node.json` | 仅 node：hub 地址、本机 ID、名称与设备令牌 |
| `token` / `addr` | 主访问令牌与当前监听地址（供本机 CLI 发现服务） |
| `router/` | 自动生成的 Router 手册（`ROUTER.md` / `CLAUDE.md` / `AGENTS.md` / `GEMINI.md`）、`memory/` 与工作台快照 `wb/` |
| `ext/` | 扩展包、扩展数据目录 `data/` 与本机凭证 `secrets.json` / `config-secrets.json`（`0600`） |
| `market/` | 市场下载的扩展包与仅存 hub 的 `secrets.json`（`0600`） |
| `wb/` | 工作台数据地址只读凭证（`secrets.json`）与可选 hub 保管登录的 cookie 存储（`jar/`，`0600`） |

</details>

<details>
<summary><b>从源码构建与目录结构</b></summary>

需要 **Go 1.25+**：

```bash
git clone https://github.com/TaoSama/duomu.git
cd duomu
go build -o bin/collie .
COLLIE_HOME="$PWD/.collie-dev" ./bin/collie --addr 127.0.0.1:17789
```

常用脚本：

- `sh scripts/check.sh` — Go 构建、`vet`、单元测试以及前端语法检查与测试
- `sh docs/install.sh hub` / `sh docs/install.sh node --hub URL --code CODE` — 从本地源码编译并安装为后台服务
- `sh scripts/demo.sh` — 用真实前端与模拟数据重建 `docs/demo/`
- `sh scripts/release.sh v2026.1124.1 --dry` — 交叉编译四平台产物与校验和到 `dist/`

```text
main.go              入口：版本号与 collie.Main
internal/collie/     hub、node、多机路由、调度、CLI、扩展宿主、工作台与 Web Push
internal/extproto/   扩展 JSON-line RPC 协议
extensions/          内置扩展清单与实现
web/                 无构建步骤的原生 HTML/CSS/JS 前端，通过 go:embed 打进二进制
android/             原生 Android 伴侣应用
scripts/             检查、Demo 构建与四平台发布脚本
docs/                设计文档、工作台与排坑指南、安装脚本、Demo 与截图
```

本地开发约定、架构细节与常见问题见 [CLAUDE.md](CLAUDE.md) 和 [docs/README.md](docs/README.md)。

</details>

## 开源协议与上游署名

Duomu fork 并基于 [lihuanyu0w0/collie](https://github.com/lihuanyu0w0/collie)（MIT License，Copyright (c) 2026 lihuanyu0w0）开发。

本项目采用 [MIT License](LICENSE) 开源。

## 致谢

Collie 的知识库、机器监控与 token 用量展示功能借鉴了 [nwverse/persona](https://github.com/nwverse/persona)。
