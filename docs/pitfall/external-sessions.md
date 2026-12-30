# 外部会话（`internal/duomu/external.go`）

## Claude 进程的 cwd 不是它启动的目录

Claude Code 进入 worktree（`EnterWorktree`）时会把自己的进程 `chdir` 进去，`~/.claude/sessions/<pid>.json` 里的 `cwd` 也跟着变。所以 `lsof` 读到的进程 cwd 是它现在待的地方，不是用户启动它的目录。

- 接管时要在启动目录下 `claude --resume`：取同一终端上父 shell 的 cwd（`startDir`），没有这样的 shell 时才用进程 cwd。worktree 由 Claude 在恢复时自己切回去。
- Codex 不会自己换目录，但可能用 `-C` 指定了别的目录，所以 Codex 仍用进程 cwd，不看父 shell。

## 接管要走它启动时的 alias

经 alias（`ccx`：自带网关、模型、`CLAUDE_CONFIG_DIR`）启动的外部会话，用裸 `claude --resume` 续会丢掉 alias 的配置，配置目录不同时还会找不到会话。所以接管时从进程反推 alias（`launchedBy`，`internal/duomu/external_alias.go`）：

- 读进程启动时的命令行和环境变量（macOS 用 `kern.procargs2`，Linux 读 `/proc`），和这台电脑的 alias 比：alias 写的参数要是程序名后面的开头几个词，设的变量进程里都要有、字面值要相等。`$VAR` 和反引号只要求有，`~` 按 home 展开，`[1m]` 这类 glob 字符按原样比。命中最多的那个就是。
- 内容一样、名字不同的 alias（`ccx` 和 `ccsl5`）分不出来，看 shell 历史：启动时刻前后 10 秒里敲的那个，否则是敲得最多的那个。大多数 shell 退出时才写历史，所以多半靠次数。内容不同又同样命中时，接管对话框让人选。
- macOS 不让读 Apple 自带程序（如 `/bin/sleep`）的环境变量，`ps -E` 也一样；agent 的能读。测试要模拟进程时，用测试二进制本身当 agent（`TestMain` 里的 `COLLIE_STAND_IN`）。
- 会话文件按进程自己的 `CLAUDE_CONFIG_DIR` / `CODEX_HOME` 找（`External.envOr`），不是 Duomu 的。

## 在 agent 里测试外部会话

在 herdr 的 agent 里起的 `claude` 会被当成 herdr 会话跳过，还会继承 `CLAUDE_CODE_SESSION_ID` 等环境变量（不登记、也不写自己的会话记录）。要模拟外部终端：脱离 herdr 的进程树（双 fork 加 `setsid`），用 `env -i` 起，只带上 `HOME`、`PATH`、`TERM` 和 `ANTHROPIC_*`，再给它一个 pty。

实测接管：`COLLIE_EXTERNAL=1 go test -run TestExternalLive -v` 列出这台电脑的外部会话和猜到的 alias，`COLLIE_TAKEOVER=<id> go test -run TestTakeOverLive -v` 把一个接管进本机 herdr（不用部署）。

测完后关掉测试用的 herdr workspace，并从 hub 的 `/api/history` 删掉它们留下的记录。不删的话，它们会留在侧栏里。

## Codex App 的线程列表先滤掉 worker，再截断

`codexAppRows`（`internal/duomu/desktop.go`）读 App 的 `threads` 表。Duomu 自己 worker 的线程也在表里，而且通常最新。要是 SQL 先 `LIMIT` 再在 Go 里滤掉 worker，worker 越多，App 自己的线程被挤掉越多（曾经 7 天内 29 个只显示 16 个）。所以 SQL 不加 `LIMIT`，Go 里滤完 worker 再数满 `codexMax`。ACTIVE 自动化写入的线程（`automations/<id>/automation.toml` 的 `target_thread_id`）不受上限限制。三个桌面应用的侧栏都会列出旧会话，所以 Duomu 不按时间截断，每个应用只按各自的上限（Claude 和 Antigravity 是 `desktopMax`，Codex 是 `codexMax`）保留最新的，每台机器分别计数。

## Antigravity 索引里的 CLI 会话，记录在 CLI 的目录

Antigravity 桌面 App 的 `conversation_summaries.db` 也列出 agy CLI 起的会话，但这些会话的 `brain/<id>/.system_generated/logs/` 在 `~/.gemini/antigravity-cli` 下，不在 App 的 `~/.gemini/antigravity`。`agyDesktopRows`（`internal/duomu/desktop.go`）两处都找，只找 App 目录时打开会显示「还没有找到这个会话的记录」。

## 后台子任务的日志跟随原会话

普通会话的「后台子任务」停靠在输入框上方，也能从「更多」打开。详情支持切换步骤摘要和日志摘录。只读外部会话同样可以查看子任务。

子任务和日志由会话所在电脑读取。每次请求先定位窗格或外部会话，再在该会话关联的运行时记录中查找任务。Claude 子代理与工作流、Codex 子线程和 Antigravity 子会话提供可读事件。只有进程或运行时内置命令可见时，界面显示无日志原因。设备离线时，已打开页面保留最近一次读取到的清单。

## 用 Antigravity CLI 打开的 presence 文件识别外部会话

交互式 `agy` 可能只持续打开 `presence/<id>.lock`，尤其是通过 `/resume` 切换会话后。会话列表和接管复核都检查该进程打开的可写 presence 文件和转录，解析 CLI 目录的软链。即使多个进程共用工作目录，每个进程仍按自己的句柄定位转录。句柄指向不同会话时跳过绑定。

锁文件与会话同时创建，进程退出后仍留在磁盘上。没有句柄的进程按目录和时间猜会话时，要排除已有锁文件的会话：它属于别的进程。只有完整读到进程打开的文件时才能这样排除；读不到（`/proc` 无权限、`lsof` 超时）时锁可能就是它自己的，照旧只按目录和时间猜。否则同一目录开两个 `agy`，关掉聊过的那个，剩下还没发过消息的会被显示成刚关掉的会话。

## Antigravity 只有 CLI 起的会话能在 herdr 里继续

`agy --conversation <id>` 只认 CLI 自己的会话。桌面 App 起的会话，CLI 报 `not found in any store`，CLI 也没有指定数据目录的参数或环境变量。所以 `desktopSessions`（`internal/duomu/desktop.go`）只给 App 索引里 `source` 是 CLI 的行开放接管，App 自己的会话要在 App 里继续。反过来，桌面 App 的语言服务（`SendUserCascadeMessage`）也只认 App 自己的 `~/.gemini/antigravity/conversations/`，加载不到 CLI 的会话（会报 `trajectory not found`），所以 `desktopSessions` 不把 `surface == surfaceCLI` 的行标成 `via = "app"`。herdr 外 CLI 会话默认原地发、不自动迁入 herdr：Codex 活/已退出走共享 `app-server` 的 `thread/queue/add`（`send_via = "queue-cli"`，`wakeApp = false` 不唤桌面 App）；Claude Code 活会话只走 Peer Inbox，已退出确认无活 PID 占该 `sessionId` 后走节点串行无头 `claude -p --resume <id>`（`send_via = "headless"`，沿用原 cwd/alias）；Antigravity 活会话（含 `presence/<id>.lock` 持锁）保持只读，已退出经非阻塞 `flock` 确认未锁后走节点串行无头 `agy --conversation <id> --output-format stream-json -p=<text>`（`send_via = "headless"`）。不能原地发或被安全策略拦截时如实提示，并保留手动「在 herdr 里继续 / 接管」按钮。接管和其他启动一样走 `startAgentAs`：只有带 `--dangerously-skip-permissions` 启动时，才预先信任目录（`trustForStart`）。否则新目录会停在 agy 的目录信任提示，在 Duomu 里显示成等你确认（`agy -p` 不问信任，所以它用过的目录可能还没被信任）。

## Codex CLI 连着共享后台时，线程会被标成桌面版

新版 Codex CLI 与 Codex 桌面版共享 `~/.codex` 和共享 `app-server` 后台（`app-server-control.sock`）。rollout 由后台进程打开写入，CLI TUI 进程不持有 `.jsonl` 写句柄，`locateExternal` 没法通过 `lsof` 绑定到 session ID；同时共享后台在 `state_*.sqlite` 里给该线程记的是 `source = 'vscode'` 与后台启动者的 `originator`（如 `Codex Desktop`、旧客户端标识或空值），因此 `codexAppRows` 会把它识别成「Codex 桌面版」，并因 `codexDaemonHas` 命中而直接走共享后台与 CLI 实时收发。独立运行的 Codex CLI 记为 `source = 'cli'`，`codexAppRows` 同时读 `source IN ('vscode', 'cli')` 并把 `source = 'cli'` 标为 `codex` / `surface = "cli"`，有共享后台时走 `send_via = "queue-cli"`，无共享后台时只读并保留手动接管。

Mac 上由 Duomu 启动的 Codex 都带 `--no-daemon`（`codex_mac.go`）。共享后台执行的命令不在 herdr 的启动链里，系统会按 `fd`、`rg` 逐个弹文件夹授权。herdr 重启后自己拼的 `codex resume` 不带这个参数，所以 Duomu 每次看到新的会话 ID，都用 `pane.report_agent_session` 把恢复命令告诉它。注意：

- 参数写两次，或和 `--remote` 一起用，Codex 都会报错退出；写在 `--` 后面则变成提示词。启动前按 shell 实际展开的顺序检查别名，嵌套别名也算。别名里有 `--`、变量，或读不到别名时就不加，照旧启动，系统可能再弹授权。
- 只给 Duomu 启动、前台确实是带这个参数的 Codex 的面板写恢复命令；对不上就等下一轮再查，用户自己开的会话不动。
- 需要认识这个参数的 Codex：0.172.0 支持，0.153.4 不支持，启动会直接报错。Mac 上的旧版要先升级。
- 共享后台打开过的会话，关掉界面后几分钟内仍被它占着。这时用 `--no-daemon` 恢复会提示在别处打开，等它放开后按 `r`。

## 没有 Antigravity App 的电脑读 CLI 自己的索引

App 的 `~/.gemini/antigravity/conversation_summaries.db` 也列出 CLI 起的会话，所以有它的电脑只读它，不再读 CLI 的，免得同一个会话列两次。Linux 上没有 App，`agyDesktopRows`（`internal/duomu/desktop.go`）改读 CLI 自己的 `~/.gemini/antigravity-cli/conversation_summaries.db`。这样在 herdr 外起的、已经结束的 CLI 会话也能列出来，并能在 herdr 里继续。两份索引的表结构相同，但 CLI 在自己的索引里不填 `source`，所以从它读出的行都按 CLI 的会话算。空会话（`step_count = 0`）照样不列。CLI 的索引里还可能留着会话已被删掉的行，这种行既打不开也续不上，所以找不到 `brain/<id>/…/transcript.jsonl` 的行也不列。

## Antigravity 没建成的会话留在索引里

新建失败的会话会在 `conversation_summaries` 里留一行：标题空、`step_count = 0`、`last_modified_time` 是零值 `0001-01-01`、`killed = 0`。App 自己加载不到它（日志报 `conversation … not found`），所以从 Duomu 改名时 `UpdateConversation` 也会失败。`agyDesktopRows` 只列 `step_count > 0`（旧索引没有这一列就不看）且有修改时间的会话；`UpdateConversation` 的 `not_found` 也可能出现在有对话记录的会话上。Duomu 可以从 CLI 或 App 目录直接读记录，App 能否打开会话由它自己的服务决定。Codex 的线程表里没见到这种空行（App 的线程都带第一条消息），没有加同样的过滤。

## 外部会话完成状态与结论版本

CLI 进程和桌面索引可能指向同一个会话。合并去重时要保留索引算出的 `running` / `waiting`，不能只保留进程记录：Codex 和 Antigravity 的 CLI 运行态主要来自索引，丢掉后前端会永远看不到 `working → idle`。Codex 桌面会话一轮结束后 `live` 也可能是 `false`，不能用 `live` 判断它是否仍可查看结果。桌面索引的 Codex 回合还有 20 分钟静默年龄闸，用于识别已经死亡的 App；对仍存活的 CLI 进程不能直接用该闸降级为 idle，长工具调用可能一直不写 rollout。此时重新读取回合标记，最后一个 turn 仍 open 就保持 working，闭合后才允许 idle。

外部列表的 `source_updated` 和 transcript patch 的同名字段必须来自同一份转录源文件的修改时间。前端据此等待完成快照对应的消息流，不能把列表 `updated`（还可能包含索引时间）当成消息版本。压缩 Codex 必须使用原始 `.zst` 正本的 mtime，不能使用解压缓存的 mtime。读取 tail 或替换文件时会发生 `reset()`，源时间要在这些重置之后写入，否则首个 patch 会丢掉它。

## 一轮做完折成「已工作 Xm Ys」

Codex 和 Antigravity 每几步就插一句过程消息，连续的工具调用很少超过 3 个。按轮折叠时，解析器给一轮的最后一条消息标上 `turn_ms`，前端把这一轮的过程消息和工具调用收成一行（`drawThread`）。最终回复和轮末交互卡片留在折叠外。

Claude 的压缩续接摘要和 Codex 显式标记的压缩文本显示为默认折叠的「上下文已压缩」。长摘要在展开区内滚动，向上加载更早历史时保留展开状态。Codex 的 `compacted.replacement_history` 和 Antigravity 的 `CHECKPOINT` 由引擎内部使用，解析器跳过这两种记录。

- Codex 用日志里 `event_msg` 的 `task_complete.duration_ms`。被中断的轮没有 `task_complete`，过程保持展开。
- Antigravity 把有内容且未调用工具的 `PLANNER_RESPONSE` 当作结束，从 `USER_INPUT` 的 `created_at` 算起。`ERROR_MESSAGE` 可能只有 `error` 字段、`content: null`：显示为错误消息，但不进入 `turnReply` / `latestAssistant`，不能外发成助手答复。明确 `quota reached` 是终止本轮的错误；`API error (attempt N)` 等其他错误保留原回合边界，后续成功答复仍从原 `USER_INPUT` 计算耗时，不能被拆成两轮。工具步骤里的 `GENERIC ERROR` 仍按工具失败处理，不能只因正文提到 quota 就升级成引擎故障。
- 有些 `ERROR_MESSAGE` 只写同会话 SQLite 的 `steps`（`step_type = 17`），JSONL 完全缺失。外部只读 SSE 用独立 DB 游标，从当前 JSONL 窗口的首个 `step_index` 起只读解码 `step_payload` 的错误字段和时间：窗口内错误按步骤插入，尾部错误复用 JSONL 的 pending 工具结算；每 5 秒最多补查一次，失败退避 1 分钟。DB 与 JSONL 按错误步骤双向去重，重载不重复，消息条数仍受原尾部裁剪约束。没有步骤索引时不猜历史位置，也不扫描普通正文或工具输出。
- Claude 用主会话日志中 `type: "system"`、`subtype: "turn_duration"` 的 `durationMs`。带 `isSidechain: true` 的子代理记录会被跳过。进行中、中断或缺少这条记录的旧轮次保持展开。

Worker 正在执行工具时显示当前步骤，完成后在最终回复下列出本轮已记录的文件编辑。清单按相对路径归并，行数累计每次工具编辑。同一文件的多个补丁按步骤列出，旧日志缺少完整补丁或行数时会标记。工具报错可从过程外的提示跳到原步骤。回合清单来自工具转录，工作区后来继续修改、切分支或删除时，已有补丁仍可查阅。

## Codex 一周没动的会话文件会被压成 .zst

Codex 把修改时间满 7 天的 rollout 压成 `<名字>.jsonl.zst`，原文件删掉，`threads.rollout_path` 还记着 `.jsonl`。列表和标题从压缩正本流式提取最近人类消息时间、首条标题和上下文用量，同一进程按源文件路径、大小和修改时间复用摘要。

只有详情和分页需要随机访问。读者共享同一次解压，仍使用原始 JSONL 的字节游标。每个 Duomu 数据目录的持久回放缓存上限为 256 MiB，按最近访问时间淘汰，已经打开的文件描述符仍可读。超出预算的单份回放通过请求期间的匿名临时文件读取，最后一个读者离开后释放。hub 和 node 启动时回收旧版本留下的解压副本。浏览器先显示骨架，400 ms 后才显示读取提示，解压进度按压缩正本已读字节计算。

## Codex 和 Antigravity 自己归档的会话要从每条列表里拿掉

两家各有归档，Duomu 得照着读（`internal/duomu/archived.go`）：Codex 是 `state_<n>.sqlite` 的 `threads.archived = 1`（会话文件挪进 `archived_sessions/`）；Antigravity 是 `conversation_summaries.db` 里搜索表 `conversations_fts` 中 `chunk_index = -1` 那行的 `archived`，App 的索引和 CLI 的索引各有一份，两处都要看。`annotations/<id>.pbtxt` 只存改过的标题之类，App 自己的归档列表也按搜索表查。

只滤 App 的线程表不够：人在 Codex 里归档的会话，常常还开在 herdr 窗格里（接管过来的），或已经结束、留在 hub 的历史里。所以节点在 `/api/titles` 里给窗格会话标上 `archived`，并回答 hub 带来的历史会话里哪些已归档；侧栏把已归档、已经停下的窗格和历史行藏起来，正在跑或等确认的照常显示。取消归档后几秒内回来。Antigravity 的 App 行在 Go 里滤掉归档再数满上限，SQL 不加 `LIMIT`。

从 Duomu 菜单归档，先把会话记在 hub 的 `session_marks`，再让会话所在的电脑同步。Codex 用 App Server 的 `thread/archive` 和 `thread/unarchive`。来自 herdr 的 Codex 会话归档前会关闭对应窗格，弹窗会提示正在运行的任务将被中断。Antigravity 优先走桌面服务 `UpdateConversationAnnotations`，合并更新归档字段。桌面服务找不到该会话或没有打开时，只有 CLI 自己的会话库有记录，才在持有该会话的 presence 锁时更新 CLI 的搜索头、会话注解和归档时间。改之前将原索引头及原注解写到当前电脑的 Duomu 数据目录下的 `archive-backups/`，转录和会话数据库保持原样。

桌面索引可能包含来自 CLI 的会话摘要，桌面服务无法直接加载这类会话。实际会话库、对话记录和归档索引都在 CLI 目录中。Duomu 可以打开对话，因为读正文时也检查 CLI 目录。

Claude Code 命令行没有原生会话归档。Claude 桌面版的 Code 会话有独立索引，桌面版退出后可以通过它的本地会话记录切换归档，工作区照常保留。原生同步失败时，Duomu 归档仍可用，页面会显示原因。侧栏不放「已归档」筛选入口，归档后在底部弹出带「撤销」按钮的提示条，几秒内点击「撤销」会先恢复 Agent 侧再清除 hub 标记。旧版的 hub `archived` 标记只对 Claude Code 生效。

### 永久删除已归档会话

确认弹窗固定本次会话清单，包括当前 Hub 的其他引擎与分页。确认时离线的电脑保留原项。节点直接核对会话占用，Hub 收到删除成功的结果后更新归档、标记和历史。

- **Codex**。App Server 的 `thread/delete` 可能连带删除派生线程。Duomu 持有 Codex 的会话写锁，再按会话 ID 清理文件和索引。有其他会话引用这份历史时保留原项。
- **Claude Code**。用会话 ID 核对转录和桌面索引。无法确认写入进程已退出时保留归档。
- **Antigravity**。正在运行的 CLI 或桌面后台会把内存里的摘要写回。退出该电脑上的 Antigravity 和 CLI 再重试。

## 打开时记录还没准备好

外部会话的 SSE 在所属电脑上每 5 秒重新定位并尝试读取记录。暂时找不到或读不到时，页面保留已显示的消息，恢复后在原页更新。终端进程退出、会话身份变化，或连续两次找不到会话时结束这条流。同一路径连续读取失败六次后停止重试，页面没有消息时显示读取错误。

## 上下文窗口来自运行会话

Router、Worker 顶栏和回复尾标沿用同一个百分比，用已用 token 除以会话当前可确定的上限。程序在会话所在电脑读取转录、实际启动参数和配置，再把数值传给 hub。

- Claude 转录可能去掉模型名里的 `[1m]`。Duomu 从正在运行的 CLI 补读别名带来的参数和环境，并采用能确定的自动压缩窗口和百分比覆盖。例如 1M 模型设了 500k 窗口和 95% 覆盖时，Duomu 按 475k 计算。Claude 可能为压缩另留输出余量。无法确定 `auto` 策略时按模型容量计算。
- Codex 的 `token_count.info.model_context_window` 已应用模型配置和预留比例。能从启动覆盖、配置或匹配的模型目录确认更小的自动压缩上限时，用较小的值。
- Antigravity 从当前会话 SQLite `gen_metadata` 的上下文计量读取已用量和窗口。
