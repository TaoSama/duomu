# 往会话里送消息

代码见 `internal/duomu/prompt.go`、`super_tick.go` 的 `tick` 和 `super_delivery.go` 的 `deliver`。

Router 的事件、`duomu send`、spawn / resume 的首条任务、页面上给 agent 发消息、新建会话的首个任务、切换模型的命令，都走 `Herdr.Prompt`。外部会话不经过 pane，有自己的确认（`peerTaken`，`external_send.go`）。

发送前如果读到正在等待选择的对话框，`Prompt` 返回 `agent_blocked`，调度保留原事件等待重试。

Antigravity 首次启动的「Terms of Service & Data Use」页可能被 herdr 报为空闲。Duomu 识别页面后会标记启动受阻、保留首条任务，等人到终端确认。停止停在该页的 worker 时，核对窗格归属后直接关闭，避免向条款页发送按键。

## Router 合批

主聊天（带回执）与交接优先。拒收重试仅沿用原批次事件集合。普通事件按入队顺序取最多 20 条，收集时跳过夹在中间的扩展事件，并保留回执、无回执旧式聊天与非外部独立投递的硬边界——任何外部或普通候选（含私聊提权与同会话 watch 合批）均不得跨越上述硬边界。同一来源会话、同一规则、同一回复模式、同尾标且兼容飞书 actor 的已就绪 watch 触发器可合并为一轮投递（按来源消息时间确定唯一回复锚点，整轮共享一次回复上限，且不吸收附件尚待下载的条目）；其他扩展事件仍单独投递。对未跨硬边界的候选，私聊审批 watch 获得等待时长提权，外部事件超过等待阈值后不再被新到的普通事件插队；但连续结算 `routerMaxConsecutiveExternal`（2）轮外部事件后，若存在就绪普通事件必先让位一批普通事件，保证 worker 汇报不被饿死；附件尚在拉取中的外部事件亦不阻塞已就绪候选。暂时无法发送时保持连续外部计数不变。

## herdr 回 ok 不等于送进去了

`agent.prompt` 成功只说明按键发出去了。`Prompt` 发完后回读 agent：

- 先看 agent 自己的记录（`prompt_log.go`）：发送前记下会话记录（Claude 的会话 JSONL、Codex rollout、Antigravity 的 `USER_INPUT`）的长度，发送后新写的部分里出现了探针就算送到。Claude 忙时收到的消息会立刻记一条 `queue-operation`（`enqueue`），不用等它处理。远端 pane 的记录经 node 的 `GET /api/panes/{id}/logged` 查。找不到记录时继续读屏，同步回读期间每 1.5 秒重新查找一次记录。每次看记录限时 2 秒，看过的部分不再重读。
- 普通投递可用 `state_change_seq`、状态变化或屏幕里新增的消息开头（`promptProbe`）确认（输入框里仍可见本次消息或新增粘贴时不会凭状态变化判已收）。带回执投递与拒收重试（无论是否带 UI 回执）均在前 4 秒同步核对输入框上方或会话输入记录里的事件编号，不凭 `state_change_seq`/状态变化判已收且不重复粘贴；沿用原事件编号的重试在提交前生成并持久化本次尝试独有的重试标记（`[retry:...]`）、屏幕回显计数与带文件身份及边界锚点的日志基线（含已有空文件；无法定位日志时暂停日志确认，不退回普通尾读），同步、后台宽限期及迟到复核均只认带本次重试标记且通过节点严格校验（`strict:true`）的新增证据（缺少基线/标记、节点未确认严格校验，或日志换代、缩短、重写、偏移无法对齐时均保持不确定，观察到失效立即在内存与持久化侧置为失效并在写失败时持续重试落盘、不带旧 `log_ok:true` 进入后续状态），重启恢复写宽限记录失败时保留尝试供下轮继续，不绕过基线直接结算。还没看到时转后台宽限期确认，投递后 15 秒内仍显示「发送中」；宽限期内仅当输入框里仍可见本次事件编号（且未处于对话框）时，才先持久化消耗单次补发机会并在落盘后按剩余宽限二次刷新状态与屏幕复核，条件仍满足才补按一次 Enter，不重发文字。只有匿名折叠粘贴标签时保持只读确认，同步与后台均不补按 Enter。若 herdr 已确认发出按键、窗格仍在运行且原文未卡在输入框，暂停计时，窗格空闲后再给足 15 秒。同一个会话的后续投递排队，其他会话继续投递。Antigravity Router 在运行期间收到的新消息直接留在 Duomu 队列，空闲后合批投递。
- 「开头几个字」取消息里第一行发送前屏幕上还没有的：每批事件都以 `[collie] 1 new event` 开头，拿它当探针，旧消息会被当成新的。
- 专属助手的答复靠会话记录里 `[collie] 1 new event` 后面紧跟的 `#编号` 对上请求（`transcript.add`）。要给某条事件加说明，写在编号行后面；写在前面会认不出这一轮，答复发不回去，还会标成「运行出错」。2026-12-30 本人确认后的执行命令就写在了编号前面。用例 `TestTranscriptKnowsTheRequestInEveryDelivery` 覆盖各种投递。
- 发送时连接断了也先回读。主聊天带回执的投递若拿不到提交确认、回读也找不到消息，就标成「不确定」，此时人在会话里核对后可以手动重发。其他调用方保留各自的重试策略。
- 投递超时或传输中断后不直接丢掉 `Deliveries` 记录：写 RPC 只有明确未入队（如本机连接 0 字节写前断开或 yamux `ErrStreamClosed` / `ErrConnectionReset` / `ErrTimeout`）才记为 `unreached` 并在恢复时直接回队列重试；一旦写入可能已进发送队列（含 yamux `ErrConnectionWriteTimeout`、`ErrSessionShutdown`、`*yamux.Stream` 底层写失败及所有 `n > 0` / 写后断连）则记为 `ambiguous` 与中断时刻 `OutcomeAt`。未决记录会挡住同一会话的后续投递以保序，并在窗格存活期间对**每次尝试**最多等待 `receiptReadBackWait`（15 秒；若首条每次重试都再次超时，受 `maxTimeoutDeliveryRetries`（2）限制最多经历 3 轮尝试后结算放行）：窗口内屏幕已出现归属于本次编号的排队项（`look.queued > 0`）或查日志命中（有日志且非排队项时以日志为准）即确认送达并放行后续消息；满 15 秒仍未命中时，仅在日志可读证明未达且会话空闲无残留时自动重试，若满 15 秒时会话仍在忙（或无日志/重试次数耗尽）则以现有失败状态标为未确认而不自动重试，并立即放行后续消息。
- 当输入框里明确可见本次投递的事件编号/探针（且未处于对话框）时，只补按 Enter，不重发文字；只有匿名折叠粘贴标签（`[Pasted text` / `[Pasted Content`）而无法证明投递身份时保持只读确认，不补按 Enter。
- 空输入框读回来是光秃秃的 `❯`（herdr 去掉行尾空格），`screenPrompt` 要认它（`emptyBoxRe`；不改共用的 `promptLineRe`，免得 shell 提示符的光标位置跟着变）。2026-11-26 #t4109：Router 忙时收下消息、刚处理完，输入框空了，旧正则认不出空框，把历史里这条消息的回显 `❯ [collie] 1 new event` 当成输入框，判成「停在输入框里」，补按了两次 Enter，还报了未送达。
- Claude 双横线输入框与 Codex / Antigravity 等多行输入框里的事件 ID 或折叠粘贴标签（`[Pasted text` / `[Pasted Content`，大小写不敏感）都可能在续行，展开草稿里的 `> ` 引用也形似输入提示符。`screenInputBox` 读取当前输入框到下边框为止的全部续行，Claude 额外校验双横线与首行 `❯`。同步阶段与后台宽限期补按 Enter 均要求本次投递的事件编号/探针本身出现在输入框里，不会把匿名折叠标签或替换后的草稿误当成待发消息。
- 普通 `Prompt` 调用在没有送达迹象、agent 一直空闲且屏幕上没有对话框时，可以补发一次。主聊天带回执的投递只会给仍在输入框里的原文补按 Enter。主聊天回读确认后显示「已送达」，派活回读确认后显示「已送进会话」。
- Router 收到消息后遇到 Agent API 错误，主聊天会显示错误要点，受影响的回执和事件显示「处理受阻」（`duomu show` 显示 `interrupted`）。回执详情保留终端回读证据，原事件由 Router 的回合重试或交接继续处理。
- 超时后的 5 分钟内，后台每 10 秒对近期的「不确定」回执做只读复核。原窗格里命中事件编号就确认。日志回读跳过 Claude 的压缩续接摘要，避免其中复述的事件编号触发确认。带原事件编号的 `duomu reply --re` 或原 worker 的 `duomu report --re` 也能确认。当前 Router 窗格的迟到确认会一并写入本轮交接记录。手动重发会分配新事件编号，旧尝试的证据不会改变新回执。
- Router 交接清单也使用同一宽限期。Hub 重启后，后台从已保存的窗格继续核对。远端电脑仍在 `awayGrace` 内时暂缓判定超时。后台屏幕上没有 `#ID · `，就去会话记录的末尾找。trigger ID 不会重复，不需要发送前的长度。
- Antigravity CLI 明确拒绝创建会话时，即使窗格一直显示空闲，回读也会识别本次新增的错误。worker 首条任务沿用原事件编号和投递队列按 20 秒、1 分钟、3 分钟退避重试；Router 拒收与回合错误统一按分级静默重试（本地取消/空会话 `2s/5s`、429/5xx 网络与过载 `20s/1m/3m`、地区 400 / 413 / 505 与认证/模型等永久错误 0 重试并按错误类型即时给出代理/超限/拒收提示），并保留锁定账号 429 与明确 `Individual quota reached` 的首撞一次上报及非致命警告行过滤。已有回合的 CLI 错误仍走自动续跑。
- Web 受管会话的「更多 → 停止会话」会取消待投递消息与自动续跑，并写入停止状态。终端 Ctrl-C 只中断当前回合。
- worker 自动续跑在发送前保存计划和回读标记。停止请求失败后保留计划。Hub 重启后先回读会话输入记录或终端，已收到的续跑只结算，仍停在输入框的只补按 Enter。
- 普通投递在几轮后仍没确认时返回 `prompt_unconfirmed`。带回执投递由后台在 15 秒宽限期内确认，仍未找到证据才显示「不确定」。`deliver` 收到它就停下（再投可能重复提交）：事件标成 `failed`（收件箱显示「未送达」）。主聊天在原消息回执显示结果，其他事件仍沿用错误事件。直接发进 Agent 会话的消息照常把原文放回输入框并提示。
- Antigravity、Claude Code 和 Codex 在忙时都可能把新消息放进输入排队区（如 Antigravity 的 `▸ … (alt+m to send immediately)`、Claude Code 的 `queue-operation` / `Press up to edit queued messages`、Codex 的 `↳ …` / `Messages to be submitted after next tool call`）。只有队列条目信封头部本身可归属到本次事件编号/探针时才确认排队并授权快捷键（正文提及另一事件编号、截断匿名 `[collie] ...` 预览、输入框上方的已提交 `❯` 回显或仅日志命中均不授权快捷键）；截断匿名预览只作为继续回读与暂停宽限期的信号。触发立即发送（Antigravity `alt+m`，Claude Code `ctrl+x` `ctrl+s`，Codex 会在当前 tool call 后自动注入无需按键且不发会中断工具的 `Esc`）前必须新鲜复核面板状态、屏幕与 `detection` 审批读屏成功且无弹窗（读屏失败按闭环拒绝发键）。Router→worker 投递真失败时按有限次退避（`5s/15s/45s`）静默重试；每次重试前用独立超时查屏与查日志，已入队直接结算、可归属原草稿先持久化认领 `EnterSent=true` 再走受保护单次补 Enter（认领后全程保持只读核对，不再进自动重试）、折叠草稿/日志不可读/存在匿名排队项均暂缓不重贴并从首次暂缓起持久化 1 分钟宽限上限（`RetryHoldUntil`），到期以「不确定」结算并保留手动核对/重发入口，释放同一 worker 的后续投递。重试耗尽后仅在摘要仍位于 200 条实时窗口内时合并（否则新建摘要），在摘要内完整保留全部覆盖事件的编号、预览、失败细节与逐条可选/顺序重发入口；迟到确认时同步更新关联摘要与历史摘要增量（末项确认后移除失效的错误摘要且不误清其他摘要的合并窗口），且只隐藏与当前可见摘要显式关联的失败 `send` 行（不隐藏停止取消或历史失败）。
- herdr 有时会把仍在执行或排队中的 Antigravity / Claude Code / Codex 会话报成 `done` 或 `idle`。`screenWorking`（锚定在当前输入框附近的排队条目、带对应 `esc to cancel` / `esc to interrupt` 的运行状态行或页脚，不把普通盲文输出或含 `ctrl+c` 文案误判为运行中）会在状态核对、tick 轮询与后台活动探测中将其纠正为 `working`（且不缓存 3 秒防卡滞）；等待后台任务的 worker（`w.Background != nil`）保持话题为进行中，并在 `duomu list` / `duomu show` / 面板摘要里显示为 `waiting`。
- Codex 新会话启动时画面会先忙一下再空闲，屏幕空闲不等于这一轮答完。结算前先看会话记录：最后一轮有 `task_started`、没有 `task_complete` 或 `turn_aborted` 就继续等（记录 20 分钟没有更新才放弃），专属助手、普通 worker 和起草都一样。这一轮要是被中断（`turn_aborted`）、出错（`error`）或 20 分钟没动静，说过的话都是过程话，不能当答复发出，按「没有答复」提示；标了 `phase=commentary` 的话任何时候都不算答复。电脑端用 `/last` 的响应头 `X-Duomu-Turn`（`open` / `cut`）告诉 hub，正文格式不变，新旧版本可以混用。Claude 和 Antigravity 的记录没有开始标记，仍按屏幕判断。
- Claude 的合成 API 错误不作为答复外发。专属助手按请求编号读取同一份末轮状态，明确拒答时节点返回 `X-Duomu-Turn: refused`。飞书个人号 `/ai` 由 Router 或专属助手处理时，只对需要回复（`respond`）的请求提示未回答。出箱事务按会话和请求编号检查已有答复或未答提示，普通进度消息不占用这次提示。Codex 和 Antigravity 不从正文推断拒答，专属助手沿用没有答复的处理。

## tick 拿到的列表可能比 worker 旧

各电脑的 agent 列表可能先后返回。worker 在查询期间起来（改名、变成 idle），列表里还没有它，旧代码就判它「已退出」，同一轮再把它的首条任务改投给 Router，下一轮又「回来了」。2026-11-25 两次 `spawn --resume` 的任务就是这样进了 Router 的会话（Router 记录里的批量事件带着 worker 的任务）。

- 只有列表开始前就已经不是 `starting` 的那个 worker 对象，才可能因为不在列表里被判退出（`settled`）。

## 一台电脑卡住不能拖住所有投递

tick 原来只有一个 20 秒的总超时。一台电脑半断线、请求不回时，列表这一步每轮都把 20 秒用完，后面的投递拿着过期的 ctx 立刻失败，人的消息一直送不出去（2026-11-25 15:31 那条等了 4 分钟，直到 hub 重启）。现在：

- 各电脑的列表查询独立限时 `tickListWait`。调度只等新查询最多 150 毫秒，晚到的结果在后续轮次核对电脑、窗格和 worker 身份后使用。每次投递有自己的 `deliverWait`。
- 主聊快照使用最新的有效 Router 状态，后台只刷新 Router 所在电脑。冷启动时聊天和 SSE 先发，Router 状态在探测返回后更新。
- 没答话（或还没连上，比如 hub 刚重启）的电脑上的 worker 和 Router，`awayGrace` 内不判退出、不改投、不重起 Router，事件留着，电脑一答话下一轮就投。超过 `awayGrace` 后 Router 才按失联交接/重起，但该机未实际应答前仍不把普通 worker 判为窗格消失退出（等该机重新应答且确认窗格缺失后再按退出处理）。
- 拨 herdr socket 超时不等于 herdr 没在跑：只有默认 socket（`~/.config/herdr/herdr.sock`）不存在或被拒、且未设 `DUOMU_NO_AUTO_HERDR=1` 时才去起 `herdr server`（`dialHerdr`）；非默认 socket 直接返回原错误，避免测试或自定义 socket 误拉起孤儿 `herdr server`。

复现办法：开一个独立的 herdr 会话（`herdr --session NAME server`），用一个延迟回包的 unix socket 代理接到它，再用 `duomu node --socket 代理` 把它作为另一台电脑接到开发实例上。

## 写给谁：窗格不等于会话

窗格只是容器。同一个窗格里先后可以是 shell、Agent 的一次启动、这次启动里 `/clear` 或 `/resume` 换来的另一个会话、重开的 Agent。`pane_id`、herdr 的 `agent` 标签、`terminal_id` 在这些切换里都可能不变，herdr 的标签在 Agent 崩溃后还会留着。代码见 `internal/duomu/pane_guard.go`。

- 写入目标是三元组 `kind` + `session` + `gen`。`gen` 是 `pane.process_info` 的 `foreground_process_group_id`：shell 每起一个作业就换一个进程组，所以每次启动、退出、herdr 恢复都会变，不依赖程序上报会话。它只是 Agent 的身份：shell 里每跑一个命令它都会变，所以断言 shell（`kind` 为空）时只比 `kind`，不比 `gen`。前台进程组就是 shell 本身（且进程名是 shell）时，不管标签怎么说，Agent 都已不在；前台是别的程序（`vim`、`python`）则既不是 Agent 也不是空 shell。
- 所有对窗格的写（`SendText`、`SendKeys`、`agent.prompt`、`ClosePane`）都经 `Herdr.writePane`：同一窗格的写串行，请求带的期望在同一把锁内现读比对，再写。锁只包一次 herdr 调用，不包 `Prompt` 的回读。新的写入方不要绕过它直接 `Call` 写方法。
- 网页提交、终端键盘与按键条、粘贴、滚轮、确认卡按键、`/rename`、切模型、关闭终端、关闭工作区都在请求体带 `expect`；`Prompt` 回读期间补按的 Enter、重贴也在锁内重验，窗格换了人就不再按。缺省 `expect` 是旧语义（旧页面、CLI）。
- 页面断言的身份和它显示的东西同源，只断言这个视图看得到的层：终端视图的按键只带 `kind`（命令启停、编辑器、`/clear` 都在屏幕上看得见，只有「Agent 已经不在」看不见）；聊天视图带 `kind`、`session`、`gen`，取自打开视图时聊天流的第一条 `meta.target`，之后只在补全（晚到的会话 ID）或输入框为空时跟随，有草稿时不跟、退回 shell 时永不跟，否则写给 A 的草稿会静默改成写给 B；侧栏与菜单用 `/api/state`。
- 所有 `Prompt` 投递（Router、`duomu send`、交接、做梦、压缩）的每一次写（`agent.prompt`、粘贴、补按的 Enter）都在锁内先检查「前台是不是光秃秃的 shell」（`forAgent`），标签过时也不会把事件当命令执行。Router 与 CLI 不断言会话：worker 与会话的对应由 worker 会话确认与恢复维护。
- 关闭时 Agent 已退回空闲 shell 不算换人（关掉只结束 shell），前台在跑别的程序则拒绝；归档 Codex 时窗格已换会话，只归档、不关窗格。
- 残余：最后一次比对与 herdr 写入之间（本机约 1 ms）的外部变化无法消除，herdr 没有比较并写入原语。
