# 扩展（`internal/duomu/ext*.go`、`inbox.go`，规范在 `extensions/README.md`）

## larkx：上游不改，只调用它现成的部分

LarkAgentX 锁 commit、一行不改，适配层（`extensions/larkx/pkg/`）只调用它的扫码登录、websocket、`_gateway_post`、`wrap_packet` 和 proto。坑：

- 上游 `larkx/__init__.py` 会导入它的 agent 和 SQLAlchemy 存储。适配层不导入这个包本身，而是登记一个只有 `__path__` 的空包（`lark.load_upstream`），再按需导入子模块，依赖就只要 `requirements.txt` 那几个。
- `LarkAuth` 读写 `~/.larkx/credentials.json`。适配层继承它，只覆盖 `load`/`save`，凭据走 `connector.secrets.*`；`LARKX_HOME` 指到扩展的 `data/`，上游别处想写文件也落在那里。
- 上游的 `send_msg` 只发纯文本（`PutMessageRequest` type 4）。富文本是适配层自己拼的 type 2 post，元素结构见 `richtext.build`。
- 自己发出的帖子会被 websocket 推回来。发之前先记下请求的 `cid`，推回来的消息 `cid` 对上就丢掉，不必等发送返回消息 id（推送可能比返回先到）。
- `cid` 对不上时（扩展刚重启、推送没带 `cid`）由 Duomu 兜底：发送期间先扣住可能是回声的本人消息，拿到回执按消息 ID 判定，见 `ext_action_inflight.go`。带格式的消息推回来是渲染后的文字，扩展用 `channel.sending` 提前报；没报到之前去掉格式比正文，对得上的才扣，最多 5 秒，重启不丢；内容不同的当场处理。动作发送和出箱发送都要登记。
- 扩展写协议帧一律进 `peer.py` 的有界队列，由一个写线程写。读循环和发送线程不能直接写管道：Duomu 暂时不读时会卡住 ping，关停也退不出来。
- 上游的 websocket 循环只处理未压缩的 cmd 6 帧：连接时声明了 gzip，压缩的推送会被当坏帧丢掉；cmd 6000（只推 sid，机器人卡片常这样）和 cmd 14004（文档评论）也不处理。适配层用 `lark_ws.py` 的 `PushStream._session` 接收推送，借用上游的地址、心跳和应答。
- 第一次启动要装依赖（约 20 秒到 1 分钟）。协议部分只用标准库，先握手，依赖在后台装；这期间来的扫码请求最多等 40 秒（Duomu 那边等 50 秒）。
- 他人定向唤起只认真实 AT 元素的位置，不能在最终正文里按显示名找 `@`。`richtext.to_text_with_mentions` 的偏移必须对应剥离、换行折叠和标题前缀之后的最终 `text`，单位是 Unicode 码点；文档评论从 parts 重建后也要核对拼接结果与正文完全一致。
- 飞书话题评论的群消息位置可能为负，普通引用也可能带 `rootId`。归属要结合话题消息类型和位置判断，保留飞书的 `thread_id` 与根消息 ID。历史回读和推送按消息 ID 去重，主时间线只展示根消息和普通消息。会话预览指向评论时，点击会话在话题里定位该评论。
- 与 `lark-bot` 共存时，定向群消息也需要确认真人发送者：只给旧 `/ai` 开头查 `human_sender`，会让 `@我 /ai` 因“发送者未知”被保守退让。

## 下载包不要拉整个仓库

codeload 的 tar 包是整个仓库（几十 MB），代理出口吞吐低时下载容易超时。清单改为逐个文件锁定：`source.base`（锁 commit 的 raw 地址）+ `source.files`（路径 → sha256），只列运行需要的文件。算 sha256 时排序要用 `LC_ALL=C sort`，否则中文 locale 下顺序和 Go 的字节序不同。

更新包和扩展包（Release 里的 `package`、逐个锁定的文件、node 从 hub 取的包）都走 `pullPackage`：一条请求下完，断了从最后一个 4 MiB 检查点用 `Range` + `If-Range` 接着下，下次再装也接着下。文件变了或对方不支持 `Range` 就从头下。整包 sha256 对上才放到位。一分钟收不到 64 KB 就断开重试，单个包最多等 30 分钟。git 市场和仓库 tar 包由对方现生成，断了只能重下，限两分钟；但也先落盘，不占内存。

## 扩展拿不到 Duomu 的环境变量

扩展进程只继承白名单（`extEnvKeep`），所以测试或开发要传给它的变量（比如 `DUOMU_LARKX_FAKE=1`）得写进 `DUOMU_EXT_PASS_ENV`。

代理变量也是继承来的，node 为了连 hub 配的代理和 `NO_PROXY` 会原样落到扩展上。例如，飞书域名在 node 的 `NO_PROXY` 中时，larkx 也会直连，直连出口不稳就可能频繁出现 `Read timed out`。某个扩展需要别的出口时，在「接入」里给它单独设「网络代理」（`ext_proxy.go`），不要为它去改 node 的代理。这项设置由 hub 下发，扩展所在的 node 也要升级到支持它的版本，旧 node 会忽略它。

## 会话的专属 agent 跟随扩展设置（包括 hub）

`Spawn` 的 `Machine` 留空就是 hub 本机（`fleet.go` 的 `machine("")`）。Router 的 `duomu spawn` 走 API，会填设置里的默认电脑；扩展会话自己起 agent 时，`convMachine` 读扩展自己的「运行在」设置（扩展的专属设置优先于 `worker_machine`），不推断、不兜底——扩展在 hub 上就在 hub 本机启动（若 hub 未安装对应 agent CLI，由 `Spawn` 返回缺 CLI 错误）。续接已有会话时也要保留原会话所在电脑（包括 `""` 即 hub），不要被后续改动的扩展电脑覆盖。启动失败的说明用 progress 发，不带尾标，免得出现「默认 · 默认 · 0秒」。

## 同一个扩展只能跑一份

两个轮询进程共用一个登录态会互相抢消息（微信尤其如此）。换电脑时先发 `$proc.stop` 让旧的停下，再在新电脑启动；node 断开超过 10 分钟（`extLease`），它那边的扩展自己停掉，免得 hub 已经在别处启动了新的。

## 收到消息先回应答，再慢慢处理

`channel.receive` 和 `$proc.*` 都走同一条 stream，hub 侧处理慢会拖住整条连接。会话 agent 的启动（`startConvWorker`）放在 goroutine 里，`incoming` 只做入库和 Ingest。

## 别用 `pkill -f <模式>` 清理开发实例

在 Claude Code 的 Bash 里，`pkill -f` 的模式会匹配到执行它的那个 shell 自己（命令行里就有这个字符串），把当前命令一起杀掉（exit 144）。先 `pgrep` 拿到 pid 再单独 `kill`。

## 回复带的文件不走 JSON 正文

API 的 `decode` 把请求体限在 1 MiB，base64 的文件放在 `/api/super/reply` 里，超过约 750 KB 就成了「invalid JSON body」。`duomu reply --file` 改为先把每个文件流式传到 `/api/super/reply-files`，回复里只带 id；hub 仍接受旧 CLI 的内联 `data`。超过 40 MiB 的文件改发签名下载链接（`extensions/README.md` 第 3.7 节）：channel.send 一帧最多 64 MiB，base64 后的大文件装不下。

## 扩展来的请求不是 candidate

没有给来源设规则时，`policyFor` 对未知来源默认 `candidate`（Router 只在规则或记忆要求时才处理），微信绑定人发的「你好」就被标成了 candidate。扩展消息在 Duomu 侧已经过了触发规则才成为 Trigger，所以 `prepareConvDeliveryLocked` 把没有规则的 `ext:*` 改成 `respond`；「来源策略」里设了规则的仍按规则。

## 验证码之后接着轮询

微信扫码后可能要求输入手机上显示的数字。提交数字后扩展通常回 `kind:"qr"`（继续等确认），不是 `done`：界面要接着按 `step` 轮询，不能停在「没通过」。

## 飞书会话的危险操作权限

启用「处理这个会话」并选「任何人」后，才显示「允许危险操作」。权限按飞书会话保存，群话题继承。改回「只有我」或关闭处理会重置开关，并撤销尚未投递给 Agent 的旧 `/ai` 等 legacy 外部请求；消息看守与消息回复规则按自身范围和回复模式独立生效，不受这个会话开关影响。只关闭危险操作时，等待中的请求按受限模式处理，重新打开也不会恢复它们入队时的旧授权。

飞书适配器给 Duomu 的发送者标识用于识别本人，显示名和消息正文只用作请求资料。Router 和专属 Agent 共用 [每次投递的规则](../../internal/duomu/lark_guard.go)，受限事件首次唤起 Router 时会把全局记忆初始化留到后续合适的请求。规则约束模型行为，已投递的请求仍按终端投递日志确认。

Duomu 代发飞书前对正文、尾标和附件名称做高置信凭证匹配。自动代发命中后在 Duomu 主对话里显示会话 ID 和拦截提示。收件箱直接发送时，由当前页面显示拦截提示。Hub 审计日志记录会话、投递与拦截标识、策略版本和匹配类型。扫描涵盖文本和 `duomu ext do` 的写动作参数，附件内容及 Agent 通过独立工具发送的数据在其范围之外。

## 群友的请求不能指向别的会话

会话的专属助手由凭证限死（`isScopedWorkerAllowedRoute`）。Router 没有这道限制，所以它的一轮里只要有群友直接发起的飞书请求，`caller_member_request.go` 就拒绝把回复、带草稿的收件箱链接、新 worker、订阅和定时器指到这一轮以外的会话，也不许以本人身份说话或做决定。发起人取自入口记录的 `LarkRequest.Actor`，规则和定时器触发的算本人的。

- **一轮里会混着别的事件**：Router 干活途中，本人的消息、worker 的提问和规则事件都会插进同一轮，服务端分不清某次调用是为了哪一条。所以各事件的原会话都放行，主对话的回复、派活和发给 worker 也不拦。本人这时要求发到别的会话会被拒，报错让 Router 在主对话设 1 分钟提醒，下一轮补发。一起排队时不会混：`deliveryBatch` 先送本人的消息，飞书请求单独一批。
- **从投递那刻算起**：送达还没确认时 `routerTurn` 里没有这条请求，但 Router 可能已经在读，所以要一并看 `Deliveries`。
- **管不到的**：群友的请求派给 worker 后，worker 汇报触发的下一轮不算群友直接发起；不带 `--re` 派出的普通 worker 也不受限。
- 测权限要走完整的 mux 和凭证（`scopedCall`）。直接调处理函数会跳过 `authorizeRequest`，得出假的漏洞或假的通过。

## 飞书里本人发起的请求

同一个群、话题或私聊里，账户本人的 `/ai` 和其他人的请求由两个专属助手处理，会话各自独立（`servesOwner`，`inbox_worker.go`）。会话里读过的东西抹不掉，所以本人的会话在路由和投递两处都拒收别人的请求。拆分之前的旧会话留给其他人。

打开了“评论 AI”的文档也一样：本人整篇文档一个助手，其他人一个。待确认的动作按评论串分开存（`Trigger.askTopic`），在哪个串列出就在哪个串同意，本人在那个串里写的下一条决定它（`settleDocConfirms`）。一条评论只收助手的一条答复，派出去的 worker 和定时的结果作为后续回复再发，每份一条（`saveDocOutbox`）。飞书评论有字数上限，超长时只截答复，不截待确认内容。`duomu context` 不支持文档，会提示改用 `read_doc_comments`。

- **权限**：本人助手只在处理本人请求的那一轮有额外权限（`ownerFeishuRequestLocked`，`caller_owner_request.go`），能读各会话、历史、任务和 `duomu memory`，能派工、发给 worker、停止、定时，能改笔记、规则和设置。派工和定时一律走主对话，结果由主对话带着原请求回到原会话（`LarkRequestTrigger`，每份结果各回一条），因为群友的助手订阅了飞书会话的线程。不能交给为别人或别的会话工作的 worker（`ownerMayDispatch`）。身份只看入口记录的飞书发送者，正文、引用和转发都不算。接口和主会话一样全放行，只有会绕过确认的三类不行：以本人身份在主对话发言、替本人点决策卡、改消息规则（`bypassesOwnerConfirm`，`server.go`）。改定时的内容或去处时一律改到主对话，只改时间则去处不变；`subscribe` 不能接飞书会话，也不能用为别人工作的 worker。这一轮结束就回到本会话权限。为这个请求派出的 worker 是普通 worker 权限。删笔记、清理工作树这类删除，服务端不拦，靠提示词先问。
- **机器人和主助手**：本人唤起飞书机器人，或把会话交给主助手处理时，用 `larkOwnerRequestRules`，底线从 `templates/lark_owner_prompt.md` 的 `## Boundaries` 一节截取，改标题要同步改 `larkOwnerLimitsHeading`，截不到时 `TestLarkOwnerLimitsReachRouterAndBot` 会失败。机器人的群会话由本人和群友共用一个助手，所以不给它长期规则和笔记，接口权限也不放开。
- **机器人和主助手**：本人唤起飞书机器人，或把会话交给主助手处理时，用 `larkOwnerRequestRules`，底线从 `templates/lark_owner_prompt.md` 的「底线」一节截取，改那一节的标题要同步改 `larkOwnerLimits`。机器人的群会话由本人和群友共用一个助手，所以不给它长期规则和笔记，接口权限也不放开。
- **先确认再执行**：发往触发处以外、会影响别人或会删除覆盖的扩展动作，以及改个人口吻，由 `owner_confirm.go` 拦下并存好完整参数，附在这一轮的答复后面。答复确实送达后，本人在原处的下一条请求整条都是同意才放行，带了别的要求、转发或附件都不算。引用待确认的那条只同意那一条，引用别的消息不算。执行的是存下的那份，只能用一次，24 小时过期。别人的回复不影响待确认项，本人在原处说别的（不带唤起词也算）就作废，同意之后说“先别发”也会撤回。一次答复里待确认内容合计超过 4000 字，后面的直接拒绝。引用了哪条看扩展按推送算出的 `quoted_id`，不看 `Quote` 和 `ReplyQuote`：前者在普通话题评论里是话题首条，两者在回源失败或原消息撤回时都会空。`MediaRefs` 含上文的附件，要核对消息 ID（`agreesPlainly`）。本地图片和文件在请求确认时由扩展算好摘要（`confirmDigests`），发送那次调用带上它，扩展只读一次文件，核对和发送用同一份字节，对不上就不发。不要改成先核对再另外调用发送，两次读取之间文件可能被换掉。
- **确认后直接执行**：发送、转发、撤回、文档评论回复和状态这几类动作（`directConfirmActions`，`owner_confirm_direct.go`），由 hub 在收到确认后按存下的参数逐条执行，不经过模型，办完在原处回一条结果。同一批里有别的动作（编辑、加急、拉人、卡片按钮、日程回复、改口吻等），整批仍交给回答本人的那一轮执行。
  - 确认那条消息先以 `held` 状态存着（`OwnerDirect`），每条动作执行前先领取（`takeOwnerConfirm`），确认编号同时是扩展的发送编号。同一话题里按确认的先后一批接一批地执行（`runOwnerConfirms` 每个话题一把锁），后到的排在后面。有一条结果不明，在它有结果之前就确认了的后续动作都不再执行（`confirmsStoppedBy`），告诉本人是哪一条、去哪里核对。交给助手执行的批次也守这个先后（`runsAfterLocked`）。重启后没领取的继续执行，但每条执行前都按当前的 `directConfirmActions` 重验，升级或回退后不在名单里的作废并报没有执行，不转给助手补发；领取过但没有结果的只查扩展的发送回执，查不到就报结果不明，不重发。主备切换后没执行的也按结果不明处理，因为旧的一台可能已经发了。
  - 同意只在那条确认消息还在、没改过时有效（`owner_confirm_withdraw.go`）。撤回或改内容会在同一个事务里作废还没领取的动作，领取每一条时也再看一次那条消息。重启或断线后恢复的，先向飞书读一次那条消息，读不到就等下次。已经领取的算发出，如实告诉本人。
  - 明确没发出的会告诉本人并作废，不留着以后再跑。执行前要等扩展状态是 `ok`、有账号、`sync_state` 为空（`ownerConfirmsReady`），登录还在恢复时扩展也报 `ok`。扩展的 `run_confirmed` 在动手前发现没连上会回 `not_connected`，只有它和扩展进程没在运行算“没开始”，留着等连上再执行；动作自己回的 `not_ready`、`not_signed_in` 可能出在半路（同一条正在发送也回 `not_ready`），按结果不明处理。
  - 请求确认时记下当时的飞书账号，`run_confirmed` 执行前核对当前账号，不一致就作废。执行期间扩展不让别的账号登录进来（`account_kept`）。
  - 结果会发到群里，也会交给助手。错误原文只有是普通中文句子时才照用，其他按错误码换成固定说法（`confirmReason`），原文只进日志。
  - 主程序和扩展版本不一致时：扩展旧于 0.4.105，不认识 `run_confirmed`，会回 `unknown_action`，什么也不做，整批改由回答本人的那一轮执行，和以前一样不核对账号，文件只锁路径。主程序旧、扩展新时，主程序不会调用它，行为不变。
  - 办完要不要唤醒助手看原请求（`confirmGoesOnLocked`）：只有原请求就是一句“发给谁”，没有第二个分句、别的动作、条件和时间，答复里也没提下一步，才到此为止；拿不准就唤醒，结果随请求一起交给它，并告诉它结果已经发过、不要再办。服务端也兜底：同一请求里办过的动作再来一次直接拒绝（`ranForRequest`），它的收尾只是重复结果或说没有别的要做时不再发（`toldAlready`）。
  - 尾标和本人平时收到的回答是同一套：直接发出的消息和办完的回执都用当初那次回答的助手和模型（确认项的 `Run`），缺哪项省哪项；请求来自关了尾标的触发规则时，两处都不带。
  - 发出去的消息按消息 ID 记进发件箱（`finishActionSend`），补查到回执的也记，免得把自己发的当成新请求。转发拿不到新消息的 ID，认不出。
- **管不到的**：花钱、用命令行删除数据、用 `lark-cli` 等独立工具发消息，以及经主会话或普通 worker 转手去发，服务端都看不到，只靠提示词（`templates/lark_owner_prompt.md`）。
- **长期规则和笔记**：以 hub 上的 `router/memory/` 为准，每 10 秒从主会话所在电脑拉取一次。其他电脑上的 `~/.duomu/router/` 可能是旧副本，用 `duomu memory` 读。

## 验证

- `go test ./internal/duomu -run 'TestExt|TestLarkxFake'`：测试扩展（测试二进制自己当 `ext-fake`）走完整流程；`TestLarkxFake` 用真实的 larkx 包（上游文件 + 自带适配层）和它的假飞书，要设的变量见 `extensions/larkx/README.md`。
- 界面：开发实例 + `DUOMU_EXT_PASS_ENV=DUOMU_LARKX_FAKE DUOMU_LARKX_FAKE=1`，在「接入」打开飞书扩展，扫码后收件箱出现 2 个示例会话。

## 消息回复规则的合批与额度

「等安静后合并」对所有回复规则生效（固定回复或大模型，自动发出或人工审批），一批只产生一次处理、一条回复。固定回复的直发在命中时（事务外，要读扩展状态）按条预生成，批次结算时取事件时间最晚那条的直发落库发出（`ext_watch_batch.go`）。大模型批次只接受一次回复：草稿或直发（含进度消息）都算，已有未失败的出箱记录或带同一批次的草稿就拒绝（409），检查和写入在同一把 `sp.mu` 下完成，不另存认领标记，崩溃不会留下永久占用（`ext_watch_batch_maintenance.go`）。

回复额度（`wake_policy.quota`）从出箱记录计数：排队和延后的发送一直占额度，已发和结果不明的按完成时间（`done_at`）落在窗口内才算，失败和过期不算，不能用预生成时间算窗口。出箱清理因此对规则回复按完成时间保留、排队和延后的不清，其他出箱按创建时间清理 7 天前的记录和附件。带回合 trigger 的延后答复保留到结算，迟到的 sent 回执仍按原 ref 结算，后续清理保留该回合的防重记录（`ext_store_outbox.go` 的 `trimOutbox`）。规则回复被扩展延后、24 小时仍没结果的，hub 单方面按过期处理并释放额度（`expireWatchDeferred`，时长 `watchDeferredGiveUp`）；协议没有取消发送，扩展之后仍可能发出，所以迟到的 sent 回执仍接纳（同一 ref 只记一次），计入额度和台账，之后同一审批重发被拒。过期后、迟到送达前这段时间再审批仍可能发出两笔，要彻底关掉需要协议加取消。命中、批次结算和每次真正写出箱（大模型直发、审批草稿发出）都在写入的同一事务里检查；出箱时超限会把命中记成 `quota_exceeded`（保留原摘要），之后额度恢复再发出仍会记为已回复。同一条消息的审批回复只发一次（重复确认返回 409）；带 `reminder_entry_id` 的发送以草稿记录的规则和消息为准，请求里指定别的消息返回 409。批次结算被额度跳过时，若「只触发一次」的规则已被这批的首条命中停用，会恢复启用。消息回复规则的 `hit_count` 是回复次数，存在 `ext_watch_reply_counts`，和台账在同一事务里加一；送达后、台账更新前中断的发送，启动时按出箱补账（`ext_watch_quota.go`、`ext_watch_stats.go`）。

执行方式「回表情」（`exec_mode: reaction`）只用于飞书个人号：命中后不唤醒 Router、不出草稿，直接复用收件箱的表情动作（`MInboxLarkAction`）给原消息加表情，`reaction_key` 留空时用「唤起与回复」的回应表情。它不是回复：按条执行、不写出箱记录，所以不能配合批和回复额度（保存时拒收，切到回表情会清掉，界面也隐藏这两项）。多条规则给同一条消息加同一个表情只发一次，靠 `ext_watch_hits` 里 `reaction:<表情>` 这一行占坑；「允许写入」关闭时只记一条跳过（`ext_watch_reaction.go`）。

触发条件「按表情计数」（`filter_mode: reaction_count`）不走新消息入口，由 hub 通过 `channel.settings` 下发 `watch_reactions`（各表情最低总人数阈值）与 `watch_reaction_scope`（所有启用规则的保守会话范围并集）；扩展侧（`larkx`）只在阈值和范围满足时拉取表情明细并经 `channel.reaction` 上报，且带并发上限与短期去重（收到取消表情推送时清除对应推送去重键），不做权威裁决。hub 侧以 `ev.At`（点赞到达时间）做新鲜度检查、以 `message_at`（原消息创建时间）做 `CreatedAt` 闸门（建规则前的老消息不追溯），先跑显式忽略规则再校验总人数（`reaction_min_count`）及限定名单内至少人数（`reaction_reactor_min_count`，留空时沿用 `reaction_min_count`）；若目标回表情与监听表情相同且 `mine=true`（本人已点过）记跳过，真正命中时同样共用 `ext_watch_hits` 的 `(rule_id, msg_key)` 与 `reaction:<表情>` 去重锁，保证每条消息最多跟赞一次。

## 扩展和知识库的网页报警

`ext_alert.go` 读取扩展最近一次进程、连接和功能状态，知识库复用接入页的归属视图。不要以错误的最后上报时间判断恢复，周期任务可能每隔几分钟才检查一次。启用后持续出错 2 分钟、10 分钟内崩溃 3 次或被系统暂停时，顶栏和工作台展示同一条报警。停用、卸载、首次安装和升级期间不展示。进程每次退避重试也会经过 `installing`，这时保留已有报警并中断恢复计时。飞书个人号和微信已有的通道故障仍由收件箱处理。

明确恢复 30 秒才撤下报警。同一问题 15 分钟内复用关闭记录，重启后从现有 kv 恢复计时和去重信息。详情只用已知安全原因，不能复制原始日志、地址或凭据。写入活动日志后只调用 `resourceAlertChanged` 刷新网页，调用 `resourceAlertBecameVisible` 会额外排队发送通知。
