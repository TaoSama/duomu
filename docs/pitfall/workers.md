# Worker（Duomu 派出的 agent）的坑

## resume 要走启动时的 alias

alias 可以把 agent 指到另一个配置目录（例如 `CLAUDE_CONFIG_DIR`），会话记录存在那里。用裸 `claude --resume <id>` 续上一个经 alias 启动的 worker，找不到会话，报 `No conversation found with session ID`，agent 退回 shell。

- `Spawn` 把实际用的 alias 记在 `Worker.Alias`（`""` 表示没用；`nil` 是记录这个字段之前的 worker，只能走默认）。
- `spawn --resume` 没指定 `--alias` / `--no-alias` 时沿用它（`spawnBody.carryOver`，`internal/duomu/superapi.go`）。

## 选了 alias 就不传 --model

alias 往往自带网关，网关只认它自己的模型（`ccx` 配 Fable 会被网关 409 拒掉）。所以模型跟随 alias，只有思考强度可选：

- 启动时 `aliasArgs` 丢掉任何 `--model` / `-m` / `-c model=`（`internal/duomu/aliases_parse.go`）；`Spawn` 和 `launchAgent` 记下的模型是 alias 的。
- 设置保存时有 alias 就清掉对应模型（`Settings.aliasesOwnModels`）；`duomu spawn --alias X --model Y` 忽略 `--model`，返回 `model_ignored` 提示改用 `--no-alias`。
- 页面上派活栏、设置、新建对话框的模型选择器置灰，显示 alias 实际跑的模型（`followAlias`，`web/app.js`）。这个模型由 node 读 alias 时算好放在 `runs`：先看 alias 钉的 `--model` / `ANTHROPIC_MODEL`，没有就读它指向的配置（`CLAUDE_CONFIG_DIR` 的 settings.json、`CODEX_HOME` 的 config.toml 及 `-p` profile），`sonnet` 这类族名再按 `ANTHROPIC_DEFAULT_*_MODEL` 换成实际模型（`aliasRuns`，`internal/duomu/aliases_model.go`）。都读不到时显示 agent 自己的默认模型。

## 起不来的 worker 不留终端

启动失败（`startAgentAs` 报错）或 agent 退回 shell（tick 判定 `workerDead`，或回报过之后 CLI 退出被判 gone）时，先读屏幕尾部写进事件和给 Router 的消息，再关掉它的工作区。不关的话，空 shell 会一直挂在那台电脑上，没人会去用它。

- 启动当场关不掉的（机器断连），或结束后仍记着窗格的（`leftoverPane`），由 `finishLaunchCleanup` 在机器应答后经 `stopWorkerSessionGuarded` 关。瞬时错误下一轮重试；窗格被证明在用（前台还有进程、提示符后有未发送的输入）才保留，标记 `ShellCleanup=done` 不再重试。
- gone 的 worker 保留窗格 ID，等 herdr 重启后接回：窗格不在列表里就只标记 done，不清 ID；窗格里又有 agent 就交给 tick 复活。
- 页眉下面那排标签里，已退出的会话只有做到一半没了的（`died_mid_turn`：退出前在工作、等确认或等着续跑）才标「运行出错」；闲着、做完后关掉的，人在页面上自己关掉的，和确认退出前已看过记录的（`exit_known`）都不标。没看过的会一直留在快照里，不受 12 小时和条数限制。派活记录等其他地方仍显示它本来的状态。
- 真正看到记录内容才算看过（`/api/seen` 带 worker 名和创建时间，不用窗格 ID：它会被别的会话复用），标签随之消失。窗格关掉几秒后才有记录：点开已关的窗格时先停在窗格页，记录一出来就自动跳过去（`openRecordOf`）；正在看的窗格被关时留在原页。hub 没盯着时死掉的（hub 或电脑重启）由 `fillDeadWorkerRecords` 补写记录；等满一分钟仍没有记录，看过窗格页也算。对话文件已经没了（404）的记录，打开就算看过；断网、超时和 5xx 不算。
- 外部会话的失败分两件事：标签表示「这个会话现在有问题」，同一会话里更新的请求答复已送达就消失（`overtaken`；只排队或转草稿不算），再失败会重新出现；聊天里的卡片表示「那条请求没回」，会一直留着。确认动作取消或过期后，标签和卡片按钮一起清（`conv_error_settle.go`）；已执行不等于已答复，运行中不清。清理只改状态，不重发请求。
- 关之前核对工作区仍是这个 worker 的：标签等于 worker 名、只有一个窗格（`workerOwnsWorkspace`）。herdr 重启会复用 ID，旧记录不能关掉人新开的终端。
- 空 shell 只看屏幕最后一行是不是空提示符（`shellPromptEmpty`），前台进程组必须是 shell 自己（`shellOnlyPane`）。
- 判断 agent 还在不在先看进程，再看屏幕：被 `kill -9` 的 CLI 来不及清屏，最后一帧（转圈的 “thinking”、输入框）会一直留在 shell 提示符上方。前台只剩 shell（`paneGen` 的 bare shell）就算 agent 已退出，不再用屏幕、会话记录或标题把它判活（`checkPaneLiveness`，`internal/duomu/worker_liveness.go`）；否则 worker 会一直显示 working，窗格也不会被回收。读不到进程信息时仍按原来的屏幕判断。
- 关窗格带不走 agent 的工具进程：Claude 的 Bash 工具把命令放进独立会话、不挂终端，CLI 被 `kill -9` 后它们被 init（Linux 上常是 `systemd --user`）收养，SIGHUP 到不了。Duomu 每次自己关掉 worker 窗格后（`closeWorkerPane`），在那台电脑上结束同时带着该 worker 的 `DUOMU_WORKER_INSTANCE_ID` 和该窗格 `HERDR_PANE_ID` 的进程：先 SIGTERM，3 秒后对仍在、仍带标记的进程 SIGKILL（`internal/duomu/worker_orphans.go`）。
  - 在后台做，有自己的时限：不拖慢 tick，调用方没时间了也照样补 SIGKILL。远端经 node 的 `POST /api/worker-orphans`，只挂在 node 给 hub 的隧道路由（`NodeRoutes`），hub 对浏览器的接口里没有；旧 node 没这个路由就跳过。
  - 人的终端没有实例 ID，别的 worker 实例 ID 不同，同一 worker 换了窗格则窗格 ID 不同，都不会被结束；也不会结束调用方自己和它的祖先进程。人自己在界面上关掉的窗格不走这条路，留给人处理。
  - worker 在窗格里直接 `nohup` / `setsid` 起的常驻进程同样带着这两个变量，会随窗格一起结束。要跨 worker 存活就交给服务管理器（systemd、launchd、docker）启动，或启动前 `unset DUOMU_WORKER_INSTANCE_ID`。
  - macOS 读不到系统自带程序（`/bin/sh`、`/bin/sleep` 等，受 SIP 保护）的环境，这类残留不会被认出来，只会漏杀、不会误杀；自己装的工具（node、claude、Homebrew 程序、编译产物）都能认出。
- 侧栏只隐藏还在运行的 worker 启动中的 shell（`isWorkerShellLocked`）。已结束 worker 的残留不隐藏：它该被关掉，关不掉就要让人看见。

代码见 `internal/duomu/worker_spawn.go` 的 `Spawn`，`internal/duomu/worker_lifecycle.go` 的 `workerDead`，`internal/duomu/worker_failure.go` 的 `finishLaunchCleanup`，`internal/duomu/worker_cleanup.go`。

## 临时 hub 退出时带走它起的 agent

生产 hub 退出时不关它起的 Router 和 worker，部署和自更新后要接回它们。临时或测试用的 hub 不会再回来，它起的 agent 会在共用的 herdr 里成为孤儿：误起的临时 hub 留下的「collie · router」，本地验证 hub 留下的扩展 bot agent，都会一直占着内存。

- `DUOMU_HOME` 在系统临时目录下（`ephemeralHome`），或带 `-ephemeral` / `DUOMU_EPHEMERAL=1` 时，hub 收到 SIGINT/SIGTERM 退出前关掉自己起的工作区（`closeOwnAgents`，`internal/duomu/hub_ephemeral.go`）：只关记录里的 worker 工作区（ID 对得上且标签是 worker 名），以及按名字、电脑、目录认出的自己的 Router。人的终端、别的实例的 Router、被复用的 ID 都不碰。
- 生产 hub 不在临时目录，默认不开，交接（handover、retire）不受影响。
- `kill -9` 跑不到这段收尾。测试脚手架要用 SIGTERM 停 hub；更稳妥的是用独立的 herdr 会话（`herdr --session NAME server`，见 `docs/pitfall/delivery.md`），结束时连会话一起停。

## 目录在 worker 那台电脑上检查

例如，macOS 上的 Router 执行 `duomu spawn --machine sample-node --cwd ~/x` 时，`~` 会先被本机 shell 展开成 `/Users/alex/x`。如果目标 Linux node 上没有这个目录，herdr 不报错，直接在家目录起 shell，worker 就在错的地方干活。

- CLI 把本机 `$HOME` 开头的 `--cwd` 换回 `~/…` 再发（`cliSpawn`，`internal/duomu/cli.go`）。
- hub 派到别的电脑前，经 node 的 `/api/dirs` 确认目录在不在；node 上不存在、又在别人家目录下（`/Users/<u>`、`/home/<u>`、`/data00/home/<u>`、`/root`）的路径，换到本机家目录下同一位置；hub 记得的其他电脑家目录再试一次（`resolveDir`、`resolveDirOn`，`internal/duomu/cwd.go`）。仍找不到时，由目标电脑尝试在自己的家目录内创建。创建前解析家目录与最近存在的父目录的软链，并在家目录范围内执行创建（`worker_cwd.go`）。权限不足、路径冲突或越界会直接报错，远端断连或超时可重试。旧 node 仍可启动已有目录，自动创建需要更新 node。
- 存在的路径原样用：例如目标机器上已经有 `/Users/alex/projects`，就直接使用该路径。
- 新建会话页面（`launchAgent`）和终端（`openShell`）同样回退，返回带 `cwd`，回退原因放进页面会弹出的 `warning`（`withCwd`）；目录选择器（`/api/dirs`）不回退，找不到就报错，hub 也靠它判断目录在不在。

## 被模型打断的 worker 由 Duomu 自己续跑

worker 一轮结束时屏幕底部是 agent 的错误，就按类型处理（`classifyStop`，`internal/duomu/worker_resume.go`）：

- 临时故障（可重试的 `API Error`、overloaded、ECONNRESET/ECONNREFUSED、408、非 505 的 5xx、stream disconnected）和读不出重置时间的 429：Duomu 按 20 秒、1 分钟、3 分钟的间隔给原 worker 发「继续」。三次都没好，再按原来的方式交给 Router 换人。
- 额度并且读得出重置时间（`resets 3pm (Asia/Shanghai)`、`Resets in 56h34m16s`、`try again at …`、`try again in 2 hours`、`可于 11:02 UTC (in 3h15m)`、`可于 03:02 UTC 后重试`、`|<unix 秒>`）：等到重置时间后一分钟再续跑，同时告诉 Router 一次，等不及的话由 Router 先 `stop` 再换人。没写时区的按 hub 本地时间算。
- 确定性非重试错误（登录/密钥/余额如 `/login`、401/403、credit balance；确定性 4xx/505 如 400/404/409/422、不允许切换账号；地区限制；413 请求体超限）：不自动续跑，直接交给 Router 处理。

专属外部会话等本轮答复时，瞬时故障（`stopBlip`）和通用 429（`stopQuota`）先在原会话静默重试，保留 `ConvTrigger`。例外是 CLI 自己已重试到上限的 429（`exceeded retry limit`，`rateLimitSpent`），并且是本人在飞书聊天或文档里发的 `/ai`（`isOwnAIRequest`）：本轮没有工具调用、输出、草稿和外发动作，又有可用备用时立即换通道，旧会话停不掉时仍先在原会话重试。明确额度耗尽时跳过原地重试。额度耗尽或 429 重试用尽后，先按下节规则尝试换通道。若无法切换，或备用会话最终也没能启动，Duomu 保留失败卡，飞书里仍在等答复的请求在原会话或话题最多收到一次提示。

还有会话在答、已答复、已有待发答案、起过草稿、对外动作已成功或结果不明时，都不发额度提示。发送动作明确失败后遇到额度耗尽，只发提示，不重放动作。扩展重连时重新核对请求和尝试次数。离线期间同一请求重试后再次耗尽，沿用原提示的发送编号（`internal/duomu/lark_no_answer.go`、`ext_store_outbox.go`）。

本人的 `/ai` 撞到这种 429，还会让所在通道歇 5 分钟（`ownAIRest`，需开启派活备用链），期间本人新发的 `/ai` 先走备用，明确指定通道的除外。选备用的顺序是：没在歇且电脑有空位的、没在歇但电脑满了的、还在歇的。默认通道真没额度或离线，或原地重试已用完时，还在歇的备用也用；默认通道和备用都只是在歇，新的 `/ai` 仍走默认通道。只开了主会话备用链时，本人的 `/ai` 同样立即换，但不记这 5 分钟。这份记录单独存在内存里（`own_ai_failover.go`），不进派活共用的冷却表：主会话派活、别人的请求、`/aiq` 和机器人会话既不触发它，也不受它影响。真正额度用尽的冷却仍由专属会话和默认派活共用。

「本轮有没有干过活」（`turn_proof.go`）只按名字放行确认过是记账的 Codex 记录，不认识的一律当作没证明，不自动换：猜错会把做过的请求再做一遍，认不出只是换得慢。Codex 升级后如果 429 总是不换，先看会话记录里请求之后多了什么新类型，确认只是记账再加进去（0.173 多了 `configuration_update`）。`token_usage_record` 说明模型成功回应过，算干过。

### 专属会话换通道重试

换通道等于把请求从头再跑一遍，所以先证明旧会话没开工（`internal/duomu/turn_proof.go`、`conv_replay_gate.go`）：

- 自动换要六条都成立：节点支持回报证明、本轮明确以错误结束、没用过任何工具、没有输出、身份（实例、会话、请求、第几次尝试）一致、旧会话确认已停。缺一条就只提示，由人点「换通道」。
- 运行中自动换还要求用户开了备用链：派活备用链，或它没配时借用的主备用链，至少有一条启用的备用。都没开就只提示。新会话启动时跟随主通道不算换，不看这个开关；要换到主备用链的某一行，同样得开着，真正启动前再核一次。
- 目前只有 Claude 和 Codex 能给出这份证明。Antigravity 和没升级的节点只提示。
- 证据读取前先绑定身份，停机前、停机后、提交时各比一次，变了就放弃。停稳后按原会话再读一次记录，因为关窗格前还可能落下工具调用或答案：仍什么都没做才换，已有答案只补发，其他按失败提示。停机到提交之间，发给这个会话的新请求先排队，免得跟着一起被停掉。
- 人点重试时，旧会话没确认停下、已经答过、已经对外执行过动作或结果不明，一律拒绝。对外动作在执行前记进 `trigger_actions`，记不下就不执行。
- 答案写好了但没发出去，只补发，不重跑模型。
- 用户手选的通道整轮不自动换。自动换成功后只留一行静默灰字。
- 人点重试且旧会话用过工具时，投给新会话的正文会多一句核对现状的提示（`conv_prior_work.go`），从会话记录读回时去掉，页面、引用和搜索里都看不到。

`classifyStop` 复用 Router 的 `classifyRouterFailure` 优先级：显式 HTTP 状态码优先于正文关键词（如 `API Error: 503 ... authentication ...` 仍按临时故障重试），非重试分类与额度重置优先于通用 `api error`。

续跑计划存在 `Worker.ResumeAt`，hub 重启后不会丢，到时间由 tick 发出。三条规则避免重复发：

- 只有计划到期、worker 没结束、状态是 idle/done，并且没有排队给它的新消息时才发；发不出去也算一次，三次后交给 Router。
- worker 变成 working（人在终端里打了字、收到新消息、或者 agent 自己续上了）就取消计划。投递新消息时次数也清零。
- 错误扫描从屏幕上最后一条「[collie] 继续」往下读，它上面那条已经处理过的错误不会再算一次。

Router 不会每次续跑都被叫醒：下一条关于这个 worker 的事件会写「auto-resumed it N time(s)」。自动续跑注入的提示在会话记录里归为 `retry`，页面显示为单行系统提示，不冒充人的发言；侧栏把仍在自动重试的 worker 当作普通工作中，只有最终失败才显示错误原文和重试次数。

## 汇报后再干活仍要完成结算

`duomu report` 只是当前回合的一次汇报，不能靠固定时间窗判断是否最终完成。完成边缘始终进入结算：先检查后台任务和模型错误，再用会话记录判断汇报后有没有新的实质工具、提问或用户回合；计划勾选和最后一句答复不算新工作。没有本地记录时用终端里的后续工具和持续进展回退判断。真正的收尾汇报只保留 report 事件，中途汇报后继续完成的回合还要再发一次完成事件，不能因为刚汇报过就吞掉报错或最终回复。

## 启动目录不等于工作仓库

Agent 常在 `~` 或仓库根启动，再到 worktree 或另一个仓库里改代码。侧栏的项目和分支徽章按会话记录里最近一次实际工作的 checkout 算（`internal/duomu/session_workdir.go`，逐行解析在 `session_workdir_lines.go`）：写文件、`cd`、命令目录优先于会话自身目录，再优先于只读过的文件，各取最近一次；`$HOME` 本身和 Agent、Duomu 的数据目录不算项目，识别不到才回退启动目录。项目归到 checkout 所属主仓（linked worktree 读 `.git` 文件和 `commondir`），所以 worktree 不会多出一个项目；分支和 PR 取 checkout 自己的。会话记录只增量解析新追加的行，文件变小或被替换才重读尾部。侧栏里 worktree 名与分支同名时沿用图标并排，不同名时 worktree 名放在副标题开头，副标题不再写目录名。`git rev-parse --path-format` 需要 Git 2.31，读分支时不要依赖它，老 Git 的 `--git-common-dir` 是相对路径。

识别时跳过 Claude 子代理（`isSidechain`）的记录；Codex 在会话默认目录（turn_context 或首行 session_meta 的 cwd）里跑的命令只算会话目录，不会因为最后一条 `duomu report` 把 worktree 会话拉回仓库根。单次追加超过读取窗口时只读最后一段，之前识别到的结果保留。
