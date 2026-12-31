# Router（Duomu 本体）的坑

## 看不到 Router ≠ Router 没了

hub 的 `agent.list` 跨机器合并：没连上（或这次没答）的电脑整台被跳过，不报错。hub 刚重启、node 自升级重连的几秒里，tick 看不到另一台电脑上的 Router，就会去 `ensureRouter`。

- 启动前（目录同步成功、那台电脑已连上之后）再看一次 agent 列表，Router 在就沿用，不再起新的；清理旧的 `collie · router` 工作区也放在这之后，否则看不见的旧工作区关不掉。
- herdr 仍拒绝名字 `collie`（`agent_name_taken`）时：占名的是 Router 目录里的活 agent，就保留它、关掉刚起的工作区；否则新 Router 取 `collie-2`…`collie-9`。
- 实际 herdr 名字记在 kv `router_on` 的 `name`；`liveAgents` 把它映射回逻辑名 `routerName`，发消息用 `routerPane()` 定位当前 Router 的窗格，再走 `Herdr.Prompt`。

hub 重启后，远端 Router 的凭证仍需通过实时身份核对。节点已应答，名字、窗格和工作区相符，但目录尚未同步或已绑定的会话编号暂缺时，返回 `503 router_node_unavailable`。资料补齐就按正常规则核验，最迟到 hub 启动后 `awayGrace`（2 分钟）结束，重连不续期。届时资料仍不全返回 401。凭证无效、窗格消失或身份明确不符立即返回 401。节点本身离线或探活未完成仍按原规则返回 503。

CLI 只在收到上述认证阶段的 503 且请求体可重放、未经过重定向时，等一个探活周期（750 毫秒）再试一次。其他 503 不触发这次重试。

手动切换电脑时，已断连的旧电脑或超过离线宽限期仍未应答的旧电脑可跳过交接。Hub 用已保存的记忆启动新会话，并在聊天里提示已跳过旧机同步。旧电脑在切换前恢复应答时，仍先交接与同步记忆再切换。离线迁出后，旧电脑恢复应答时会回收旧 Router。投递和迟到回执按电脑、目录和会话名称定位当前 Router。暂停投递会取消尚未开始的交接，已经开始写记忆的交接可以继续完成。

代码见 `internal/duomu/router_name.go` 和 `internal/duomu/super_router.go` 的 `ensureRouter`。

## 系统错误先给能处理的一方

人只该看到要他做决定或动手的错误。新加往聊天里发 `"error"` 条目（会推送）之前，先想谁能处理：

- 会自己过去的（电脑重连、名字被占）：程序重试。Router 起不来时每次只记日志，连续失败 `routerFailsToTell` 次才对人说一次；没装 agent 这种重试没用的立刻说。
- Claude 未回答时，按本轮事件编号核对会话记录。只有 `stop_reason` 为 `refusal` 或 `content_filter` 才认定拒答。只有整批都是未答的主聊天消息、已确认没有对外操作、未交接或重试时，才换会话重试一次。单独的 `isApiErrorMessage` 只代表 API 错误。断连、过载等临时故障即使没有 HTTP 状态码，也要保留原来的重试。明确拒答后，原消息回执显示「这次模型没有回答」，答复后撤下。不能凭终端、工具或回答正文判断拒答（`internal/duomu/router_refusal.go`）。
- 请求体超限（413）：不向原会话发送自动续跑消息。Worker 交给 Router 处理，Router 自己遇到时提示人在「换 Agent 重试」里开启新会话，再带上进度摘要继续。需要附图时先缩小图片体积。
- 要判断的（worker 没起来、agent 报额度/登录错误、alias 用不了）：作为 spawn 的返回或 `ingest` 事件交给 Router，Router 重试或用一句话告诉人。
- spawn 的名字被 herdr 里别的 agent 占了：自动换 `名字-2`…，返回里的 `worker` 是实际名字；被正在跑的 worker 占了就报错并给出可用名字。

代码：`internal/duomu/self_heal.go`。

## 主会话额度接续和冷却

在「自动化 → 设置 → 额度耗尽备用」配置有序备用链。单账号遇到硬额度直接尝试备用通道。多账号池先尝试在同一通道开新会话，明确全池耗尽时立即尝试备用通道。设为「无限」时，每次正常应答会清零连续失败计数，第五次连续未应答即撞硬额度时改用备用链。

主通道的冷却截止时间可能跨天或跨周。重启、上下文交接及整理记忆会继续使用当前生效的备用通道。「提前试探」会实际测试主通道的额度，仍受限时保留备用；Antigravity OAuth 通过 `agy usage --json`（旧版回退 subusage）核对当前模型池完整窗口，解析不完整一律不放行切回，仅明确无法查额的配置（Vertex AI / 自定义网关）在人工确认或冷却到期后才允许跳过试探切回。如果备用链也耗尽，Duomu 保留待处理消息，额度恢复或手动选择可用通道后再接续。

## 做梦的清理要找对电脑

Duomu 和做梦都跑在 `router_machine` 上，workspace ID 带 `@电脑` 后缀。清理只看 hub 本机的 herdr，就关不掉那台电脑上上一次做梦的会话：它一直占着名字 `collie-dream`，之后每次新起的做梦 agent 都改名失败，失败的 workspace 也会一个个留下（11-26）。

- 按标签关 workspace 时带上电脑：开始做梦前关旧 Router 所在和这次要跑的那台，结束时关这次做梦跑的那台（记在 `dreamRun.machine`）。
- 开始前再按名字清一遍：那台电脑上还叫 `collie-dream` 的 agent，不管 workspace 标签是什么都关掉。
- agent 起来但没能启动或改名时，关掉刚建的 workspace。

代码：`closeWorkspaces`、`closeOldDreams`、`StartDream`（`internal/duomu/dream.go`）。

## Dream 的技能候选

- 创建候选按日志短标题去重，Hub 写入 SQLite。每天本地时间 09:00–18:00 有候选才会发一张主聊卡，同一时间仅保留一张待选卡。白天跳过或批准一次即可关闭该批，随后出现的新候选等下一次发卡。
- 后续日志的「已落地 skill」或同名的「可改进 skill」会关闭对应候选。若卡上还有待选项，只保留剩余项。候选卡不进入每天的待办提醒。实现见 `internal/duomu/dream_skills.go`。

## Worker 活动和任务索引

- Worker 从实际结束起在界面快照保留 12 小时，在 `duomu list` 保留 24 小时。没有结束时间的旧记录按创建时间计算。
- `duomu show WORKER` 的 `last active` 取最近的创建、回报或会话记录更新时间。会话有原生计划时，`progress` 显示已完成步数和当前步骤。没有会话记录或电脑离线时，仍可查看现有状态、回报和终端入口。这两个信号可用于检查推进情况，验收仍以结果证据为准。
- Hub 从任务跟进注册表生成 `router/memory/tasks/index.md`，列出开放任务、绑定 Worker、待决事项和下次检查时间。用 `duomu task` 更新跟进状态。已有同名任务文件会保留，索引在该路径可用后生成。
- 交接完成和 Dream 收尾时记录记忆体积审计，包括启动时加载的记忆总字节数、生成的索引大小，以及超过体积预算的任务和笔记。

## 功能开关与人消息账本

- `ROUTER.md` 显示知识库和工作台当前状态；启用时指向相应 `duomu help`，禁用时主题只报告未启用。状态变化走现有 Router 重读流程，远端在同步后通知。
- `duomu ledger add --re` 及 `duomu ledger list --re` 通过 Hub 将可识别的聊天投递 `t…` 对齐到条目 `e…`。历史记录不迁移；若 Hub 已清理对应投递记录，账本仍可用原 ID 查找，不按编号或内容猜测关联。不带 `--re` 的列表仍只读本地账本。

## 主对话附件

- 主对话、话题、收件箱「发给 Duomu」和分享到主对话的附件都传到 Router 当前所在的电脑（`sup.router.machine`），Router 直接读；不要再跟「派到」的电脑走，Router 在别的电脑时会读不到。
- Router 用 `spawn` / `send` 把 `uploads/<日期>/` 下的路径交给别的电脑上的 worker 时，hub 先把文件复制到那台电脑的 uploads，再把路径换成那边的（`internal/duomu/super_attachments.go`）。只复制对方 uploads 目录里的文件（`/api/file?uploads=1`），超过 25 MB 不复制；同一台电脑不复制；复制失败保留原路径。

## 目录同步的大文件

- 超过 4 MiB 的文件走附件那套分片传输，先存到 `.xfer/router/`（节点）或 `.xfer/router-pull/`（主站），传完并核对摘要后再由带回执的提交换上。`router/` 里只会看到旧的完整文件或新的完整文件。更小的文件仍随批量提交走，不要改成逐个传。
- 每轮先同步小文件，再传大文件。同方向的删除等大文件到位后才做，因为它可能是改名。
- 传输中源文件被改，这次传输就停下，下一轮按新内容重新传。
- 替换文件时新旧两份原子交换，换出来的不是预期旧版就存成冲突副本，不要改回「核对后直接改名覆盖」。`.conflicts/interrupted/` 里留下的文件可能是用户刚保存的唯一一份，不能当临时文件清掉。
- 每批落盘后都要更新基线。漏掉这一步，中断后再编辑会被误判成冲突。
- 只在一边有、目录缺失、基线读不出，都不能当成删除。删除要有本机的删除记录、共同基线，并且对方内容没变。
- 冲突、超过约 75 MiB（`routerXferMax`）被跳过、磁盘空间不足，都在主对话提示一次。同一台电脑连续 3 轮读写出错也提示一次，单次只记日志。磁盘满和读写出错的提示，同步恢复后自动撤掉。磁盘满后后台每 10 分钟再试，手动切换等前台操作会立即再试。

代码见 `internal/duomu/router_xfer.go`、`router_peer.go` 和 `router_peer_files.go`。
