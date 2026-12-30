# 飞书（larkx）

以你本人的飞书身份收发消息：扫码登录飞书网页版，你的会话出现在「自动化 → 收件箱」，打开某个会话后，以触发词（默认 `/ai`）开头的消息交给 Duomu 或这个会话的专属 agent，回复以你的身份发出。回复是飞书富文本：Markdown 的段落、引用、行内代码、代码块和链接照样显示，尾标是末尾的一段引用。

## 打开前要知道

- **飞书网页版接口**：底层是 [cv-cat/LarkAgentX](https://github.com/cv-cat/LarkAgentX)，用的是飞书网页版接口，飞书升级后可能失效。用哪个账号由你决定；公司账号先确认公司规定。
- **登录态是完整的网页会话**：只保存在运行它的那台电脑的 `DUOMU_HOME/ext/larkx/secrets.json`（0600），不上传 hub。扩展不存完整的历史消息，`data/` 里有依赖包、已发送记录（`sent.json`，ref 和消息 id，保留 7 天）和 hub 不可达期间暂存的待补投队列（`pending.sqlite3`，送达后清除，最长保留 24 小时；旧版 `pending.json` 在启动时迁移）。另有撤回前的消息内容缓存（`recall.sqlite3`，0600，按登录账号区分，最多 5000 条、保留 7 天），供「显示已撤回的消息」使用；开关关着也照常记录，只是不显示。
- **跑在哪台**：在「接入」里任选。默认是 Router 所在的电脑。
- **前提**：那台电脑有 `python3`（≥3.9，带 pip），首次启动能访问 raw.githubusercontent.com、pypi.org、files.pythonhosted.org（扩展进程继承 Duomu 的代理变量）。

## 这个目录里有什么

- `duomu-extension.json`：清单。`source.base` 锁定 LarkAgentX 的 commit `97ad48e`，`source.files` 只列用到的 13 个文件和 sha256，第一次打开时逐个下载并校验。上游代码一行不改，本仓库也不放它（上游没有许可证）。
- `pkg/`：适配层，随 duomu 二进制打包，安装时和下载的文件放在同一个包目录（`extensions/README.md` 第 9 节）。
  - `bin/larkx`：找一个 ≥3.9 的 `python3` 启动 `adapter/main.py`。
  - `adapter/main.py`：协议和状态。只用标准库，所以 Duomu 立刻能握手；依赖在后台装进 `data/deps-<锁文件 hash>/`（`deps.py`，`pip --require-hashes`）。
  - `adapter/lark.py`：调用上游的扫码登录（`QrLogin`），将推送转成 Duomu 消息，经网关（`_gateway_post`、`api`）发送帖子和表情。凭据由 `connector.secrets.*` 存取。
  - `adapter/lark_ws.py`：维护 WebSocket 连接，解码并分派推送。使用上游的地址、心跳、应答（`build_ws_url`、`heartbeat_loop`、`send_ack`）和消息解码。
  - `adapter/richtext.py`：Markdown 和飞书富文本互转。
  - `adapter/history.py`、`adapter/message_view.py`：按需读取最近消息，生成正文结构和预览，以及按消息资源键读取附件。
  - `adapter/fake.py`：不联网的假飞书，测试用（`DUOMU_LARKX_FAKE=1`）。
  - `requirements.txt`：上游用到的包，带 hash 锁定（`uv pip compile requirements.in --generate-hashes --universal --python-version 3.9`）。
- `test/test_adapter.py`：适配层的测试。

## 和 Duomu 怎么接

- **重启后重新登录**：用保存的凭据登录时，连不上飞书（超时、连接失败、5xx）不算凭据过期：状态显示「正在连接飞书」，按 2s、5s、15s 退避重试，之后每分钟一次，日志里不提示重新导入。只有飞书明确说会话已失效、且隔 2 秒再问一次仍这么说，才算过期、要重新扫码。websocket 取 ticket 失败时同样先再确认一次。
- **握手、登录、状态**：`initialize`、`connector.login.step`（返回要编码成二维码的文字，每 2 秒轮询一次；过期自动换新码，最多 3 次）、`connector.status`、`connector.logout`。
- **收推送**：适配层自己读 websocket 的帧（上游的循环只认未压缩的 cmd 6）：压缩过的帧（gzip、zlib）先解开；cmd 6000 只推 sid，按 sid 补拉（`improto.PullPacketsBySidsRequest`）；cmd 14004 是云文档的评论、回复和 @你（`docs.PushDocFeedRequest`），同一账号下按文档类型和文件标识聚合为一个会话。上线和重连时分别从飞书收件箱及已处理列表回扫，按通知 ID 去重。已存的 `doc:<feed id>` 链接会在确认文档对应关系后指向聚合会话。读不了的帧计数，每 10 分钟最多记一条日志。
- **折叠的会话**：在飞书里被折叠的会话（会话的 feed 卡片挂在「折叠的会话」盒子下，`parentCardId` 不为 0，网关 `feed.PullFeedCardsByIdsRequest`），消息带上 `folded: true`，收件箱不列出它，「所有群」消息回复规则自动排除它。折叠状态缓存 2 分钟，并在周期同步中批量刷新，变更后最多约 2 分钟生效。
- **@自己唤起**（默认开）：你本人发的消息里用飞书的 @ 真的 @ 了自己（AT 元素的 userId 是你，不是打出来的文字），也算请求，交给 Duomu 时去掉这个 @。别人 @ 你不算。和触发词一样，一收到就先加「在做了」。
- **他人定向唤起**（全局开关默认关）：开启后，本人用法不变；他人单聊改用「他人唤起词」（默认 `/aiq`），群里则需要真的 @你并搭配主触发词或他人唤起词。`@我 /ai` 与 `/ai @我` 两种顺序都支持，中间可有任意空白、中英文冒号或没有分隔。本人主触发词后首位紧跟真 `@他人` 时主动让路，句中间的 @ 不影响；`@所有人` 和手打 `@名字` 都不算定向。
- **提问人的部门**（`asker_in_department`）：收消息时不查，宿主真要用时才问，并带上名单（`departments`，完整部门名）。现查会话有没有外部人员（`chats.PullChatsByIdsRequest`）、提问人和你的资料（`users.PullUserProfileV2Request`），只回答在不在名单里，不把部门告诉宿主。资料齐全、已注册、没冻结、不是访客、不匿名、和你同企业、只挂一个部门，且这个部门的中文完整名字逐字在名单里才算；多挂部门、字段残缺或互相矛盾、被拒、出错都不算，日志只记原因，不记是谁。每次提问现查，不缓存。
- **群话题各开对话**（默认开）：群里不在话题里的请求开一段新对话（回复会在它下面开出话题），之后这个话题里的请求接着这段对话；私聊照旧是一段对话。关掉后群里的请求都进同一段对话。
- **收件箱显示**：「接入」里飞书扩展有三个开关，默认都开：免打扰的会话不显示、Meego 需求同步群不显示、Meego 缺陷同步群不显示。Meego 为每个需求或缺陷建的群，群描述就是它的链接（`…/story/detail/<id>` 或 `…/issue/detail/<id>`，域名 `meego.*` 或 `project.*`），适配层据此给消息带上 `chat_tags`（`meego-story`、`meego-issue`）；群名带「[需求同步群]」「[缺陷同步群]」的也算。只认群名不够：飞书把群名截到 64 个字符，长标题的「- [缺陷同步群]」常被截掉。还没带过标签的旧会话按群名规则隐藏。和机器人或应用的私聊（成员的 `type` 是 2，真人是 1）带 `chat_tags: ["bot"]`，收件箱的「单聊」不算它们；读未读数时也一并带上，早就有的会话也能补上。它们是 Duomu 自己的设置（清单里的 `x-hide`），改了不会重启扩展。隐藏只影响列表，你本人发的触发词照常处理。
- **已读和未读**（能力 `read`）：Duomu 每 30 秒问一次每个会话在飞书里的未读数（`chats.PullChatsByIdsRequest`，100 个一批，不用一小时的名字缓存），以飞书的数为准。普通会话按消息角标差值 `lastMessagePositionBadgeCount - readPositionBadgeCount` 计数，话题群（`chatMode` 3）按话题角标差值 `lastThreadPositionBadgeCount - readThreadPositionBadgeCount` 计数。飞书提供原生位置时，未读数也受最新位置与有效阅读位置的差值限制，读到最新位置后角标清零。别人 @ 你或 @所有人（AT 元素的 userId 是你或 `all`）的消息带 `at_me`；每轮未读数也带上飞书自己记的未读 @（`messages.PullUnreadAtMessageIdsRequest` 给最新 100 条消息 id，`messages.PullMessagesByIdsRequest` 查出它们的会话，查过的记住），这样卡片里的 @、扩展没在跑时来的 @ 都算。飞书提供可验证的阅读位置时，Duomu 在前台只从第一条未读开始推进连续可见的消息。「读到这里」推进到选中消息。各设备共用同一进度，话题评论各自记录位置。缺少可验证边界时，保留打开会话即标为已读的兼容行为。

  开启「在 Duomu 里读过的同步为飞书已读」（默认开）后，普通会话的浏览进度和「读到这里」按签名位置回写。扩展先核对签名位置对应的账号与当前扫码登录账号，再通过 `messages.PutReadMessagesRequest` 把选中的消息位置作为 `maxPosition` 写入飞书。右滑标为已读和「全部已读」仍同步到当前会话末尾，「全部已读」只处理当前列表中的会话。话题群和话题评论的已读只记在 Duomu。

  如果回执缺少 `readPosition` 或回执位置早于请求位置，扩展用 `chats.PullChatsByIdsRequest` 主动查询飞书，确认已读位置已经到达或超过请求位置。按消息位置回写失败时只记日志，同一位置不会再次回写。要手动补同步，请在更后面的消息上点「读到这里」。已读到最后一条时，如果收件箱仍显示未读，可右滑标为已读或点「全部已读」补同步。如果收件箱的未读已清零，请在飞书里标为已读。
- **显示已撤回的消息**（默认关）：飞书回读撤回的消息时不再带内容（`status=2`），扩展在看到消息时把它的显示内容记进本机缓存（开关关着也记），开启后撤回消息在历史里的占位（`view.kind = "recalled"`）带上 `original`，收件箱在原位置用红底显示原内容并标「（已撤回）」；图片、文件按原样式显示。只对扩展见过的消息有效，关一阵再开，期间撤回的仍能看到。`original` 只随历史响应下发，hub 落库、会话摘要和 AI 帮回只用「撤回了一条消息」。
- **头像**：群用会话信息里头像的 key，拼成飞书 CDN 上 180px 的 https 地址（`s1-imfile.feishucdn.com/static-resource/v1/<key>~?image_size=180x180…`，会话信息中的普通 HTTP 地址不会使用）；私聊用对方的头像，和自己的会话用自己的（`chats.PullChatChattersRequest` 里的 `avatar.thumbnail`），一小时问一次，每轮未读数最多顺带查 10 个私聊。Lark 站点不知道 CDN，群不带头像。这些地址不需要登录态，由 hub 去取。
- **名字每轮更正**：未读数里带上每个会话现在的名字（群名；私聊按下面的规则），Duomu 据此更正存下的名字，所以以前起错的名字（如「私聊（还不知道对方是谁）」）不用等新消息也会改过来。私聊的成员（名字和头像）一小时查一次，每轮最多新查 10 个私聊，其余下一轮再查。
- **私聊的名字**：私聊在飞书里没有会话名。对方发来的消息用对方的名字；你自己发的，用会话成员（`chats.PullChatChattersRequest`）找出对方；只有你一个人的是「和自己」，名字是「你的名字（我）」。都拿不到时显示「私聊」加 id 末 6 位，悬停看完整 id，不再出现「还不知道对方是谁」。已有会话下次收到消息时更新名字。
- **免打扰与话题群**：会话在飞书里设了免打扰（会话信息的 `isRemind` 为 false），消息带上 `muted: true`；话题群（`chatMode` 3）带上 `topic_group: true`。Duomu 的收件箱不为免打扰会话提醒，未读数照常显示但用灰色；「所有群」消息回复规则自动排除免打扰群，话题群默认不生效（可勾选「包含话题群」）。每 30 秒的未读同步会一并刷新 `muted` 和 `topic_group`（会话信息缓存 2 分钟），所以在飞书里改了免打扰，已知会话最多约 30 秒生效；首次同步前状态未知时按未免打扰、未折叠处理，待下轮同步刷新。
- **收消息**：websocket 推来的每条消息都用 `channel.receive` 交给 Duomu，会话开关、谁能唤起和触发词在 Duomu 侧判定。系统消息不交；单图、单文件、富文本内嵌图以及合并转发里的图片和文件（沿用单条合计 20 MiB 上限）会下载后作为附件交过去，存到与主会话相同的 `uploads/` 目录，并在投递到处理请求的电脑时以「附件：路径」附在正文后（含触发词请求、看守规则、语义规则、批量合并和定时提前唤醒）；引用优先复用本次运行见过的原文，请求候选在缓存未命中时回源读取完整引用。真实话题里的请求候选还会回源携带话题根帖和最近 50 个位置的楼层，包括 AI 自己发出的公开回复；回源失败不影响当前消息投递，Hub 仍可用本地历史回退。请求候选的直接引用和同话题楼层里的图片/文件也会一并取回，与正文附件合计最多尝试 4 项、共用 20 MiB 预算，缺图时本人请求可用已授权的 Lark CLI 回拉。自己发出的帖子推回来时按 `cid` 认出来丢掉，不会再触发。
- **收件箱详情**：打开会话详情时按消息位置读最近 12 条（话题群 `chatMode == 3` 的会话本身没有消息位置，按 `lastVisibleThreadPosition` / `lastThreadPosition` 调 `thread.PullThreadsByPositionsRequest` 读最近话题及回复），后台缓存 30 秒，收到新推送时刷新。加载更早消息或话题时，按最近一页返回的游标向前读，保留正在看的行。未读分隔线需要原生位置及角标证明。话题列表的未读话题和评论分别显示。评论提示仅在来源同时提供已读根帖、可见回复位置和新增未读角标时出现。判据已用协议夹具验证，真实话题群的字段覆盖率待核对。普通群话题里的回复（位置为负）不在会话自己的位置里，按位置读不到，详情把扩展这次运行以来推来的话题回复按时间并进来，所以列表预览是话题回复时，点开也能看到它；运行前的话题回复不在里面。发送者和回应者共用批量资料查询 `chats.PullChatChattersByIDsRequest`，同时缓存昵称和头像一小时；缺姓名时，历史发送者回退到单人查询，回应显示人数。Hub 代取头像。表情资源、常用表情和历史可并行读取，链接预览在后台补齐。卡片、富文本、日历和附件走同一套结构化显示，系统通知随历史显示。卡片支持链接、图片、分栏、列表和折叠面板。已提供飞书请求地址和操作 ID 的回调走当前扫码账号，带确认文案的回调在提交前会弹出确认。其余操作显示「需在飞书中操作」。未开处理的会话在 hub 仍只持久化预览。
- **引用与消息回执**：回复引用用直接父消息 `parentId`，优先复用当前页的原消息，缺失的父消息按页批量查询 `messages.PullMessagesByIdsRequest`。原文属于当前会话且能读到发送者和摘要时才显示；加载了原消息后可以点击跳转。真人私聊里本人发出的消息，用 `messages.PullMessageReadStateRequest`（cmd 12）读取对方的明确回执。每次详情缓存刷新最多批量查询 48 条，含最近取过的历史消息。收到 `PushMessageReadCountNotice`（cmd 41）时刷新对应会话的详情缓存，页面沿用已有的详情刷新。超出追踪窗口的历史回执在重读该页时更新。普通群复用这一链路，从单条消息的完整名单中扣除发送者计算进度。点进度圈时按名单查姓名和头像，复用成员资料缓存。超大群、话题群和名单不完整的消息不显示进度。
- **发消息**：`channel.send`。正文和尾标分开（`footer`），排成一条 post（`PutMessageRequest` type 2）。按 ref 只发一次：发之前先记下 ref，答复里拿到消息 id 才算发出；连不上或被拒收是「失败」，其余（超时、断线、答复里没有 id）是「可能已发出」，不再重发。收件箱和 `duomu reply --file` 支持纯图或图文混发，也支持任意类型文件（zip、pdf、docx 等）。图片支持 PNG、JPEG、GIF、WebP，单张 10 MiB，每次合计 20 MiB，先逐张上传图片，再把正文、图片和尾标组成一条消息。其他类型作为文件消息（`PutMessageRequest` type 3）逐条发送：先在文件主机上经 `/upload/create`、`/upload/part`（4 MiB 分块、crc32 校验）、`/upload/complete` 拿到文件 key，单个文件最大 100 MiB、不接受空文件；一批里任一条发送结果不明（超时、连接中断）或被拒收，已拿到 id 的文件消息都会尝试撤回——撤回也失败时改按「可能已发出」结算并保留 ref，不自动重发，避免重复产生外部消息。话题群「发布话题」时第一条消息开话题，其余文件和正文都评论进同一话题。图片和文件都沿用会话的引用或话题位置。`result` 携带的下载链接经 `link` 字段进正文；单文件超 40 MiB 或一批附件的 base64 总量超 60 MiB（单帧上限 64 MiB，留 4 MiB 给 JSON/正文）时，不进扩展帧，按既有规则转成 hub 托管的下载链接（24 小时有效）。
- **在做了**：给 Duomu 接下的请求加一个表情回复，默认是「OnIt」（在做了），可在「唤起与回复」换成飞书回应表情目录里的其他 key；以你本人的身份（网关 `reactions.PutReactionRequest`，cmd 25），只加这个表情，不撤。你本人发的、以触发词开头的消息（触发词由 `channel.settings` 告知）在本地一收到就加，不等 Duomu 往返（从收到推送到发出请求不到 1ms）；别人发的由 Duomu 判定后用 `channel.working` 通知。每条消息只加一次。本地先加时判定和 Duomu 一样严：只认你本人 10 分钟内的新消息、按 Duomu 收到的同样文字判断触发词，不认自己发出的帖子；来源策略忽略飞书时一个也不加。他人定向唤起开启时，本人主触发词后首位紧跟真 `@他人` 的消息也不预先加，和 hub 一起让路。日志里记下每次的耗时：收到推送后多久发出请求、飞书多久答复。
- **回复位置**：Router 在私聊里默认直发，指定 `--re` 时在主线引用对应消息。专属助手在私聊主线引用本轮请求，并从会话记录中核对本轮请求后再取回复。滚动升级期间，旧 node 的回复沿用原有取法，并在 Hub 记录缺少本轮核对的提示。Router 向群聊主线发送时默认直发，线程带话题根 `#root` 时回到对应话题。指定 `--re` 时按原消息所在话题回复。Router 直接回复按本轮开始计时，指定的请求在本轮中途到达时从该请求开始计时。专属助手自动回复和 Router 通过 worker 报告代发都从 Duomu 收到原请求起计时。代发尾标使用报告记录的 worker 和模型。拿不到模型时显示「模型未知」。

## 给 agent 的动作

「接入 → 飞书」会列出全部动作，agent 用 `duomu ext list` 查看参数，用 `duomu ext do larkx <动作> --arg k=v` 调用。写动作受「允许会改动的动作」开关和调用方权限约束；发送、评论、撤回等会触达他人的动作带有对应标记。

- 会话与消息：`list_chats`、`search_messages`、`get_chat`、`read_messages`、`read_message`、`read_topic`、`download_media`。会话列表和关键词搜索只覆盖 Duomu 已知会话及已保存的收件箱消息，不是飞书全站搜索；实时历史仍由飞书读取。
- 发送与操作：`send_message`、`send_images`、`send_files`、`edit_message`、`recall_message`、`react_message`、`forward_message`、`forward_topic`、`subscribe_topic`、`mark_read`、`message_readers`、`list_emojis`。图片和文件的 `paths` 是扩展所在电脑上的绝对路径，多个用换行分隔；发送统一使用 `request_id` 作为现有发送账本的 ref。
- 草稿：`draft_message` 复用 AI 帮回，只生成、不发送；`get_draft` 查询结果。`draft_doc_reply` 复用文档评论草稿。
- 文档与其他：`read_doc_comments`、`reply_doc_comment`、`set_doc_comment_status`、`mark_doc_read`、`card_action`、`calendar_rsvp`。文档动作所需的账号、token 和 feed ID 可从 `list_chats` 的 `doc_source` 读取；卡片回调的副作用由卡片定义，必须按可能破坏性操作确认范围。

`send_message`、`send_images`、`send_files`、`reply_doc_comment` 和 `edit_message` 默认附 Duomu 的回复尾标（默认「🤖 AI 代答，仅供参考 · {agent} · {model} · {elapsed}」，随接入设置里的尾标模板走）。本人授权的调用可传 `--arg ai_footer=false`，沿用扫码账号，与在收件箱里手动直发一样省略尾标。外部会话依然只能调用只读动作。

编辑只针对 24 小时内由当前扫码账号发送的原消息。`chat` 和 `message_id` 可从消息读取结果取得，`text` 是完整的新正文，会替换原正文及其中的元素。原消息的 ID、类型、所在会话和富文本标题保留。文本消息按字面写入，富文本消息支持 Markdown 格式（如 `~~删除线~~`）。

在富文本正文或媒体配文中写 `<at user_id="123">示例成员</at>` 可添加飞书原生 @。填写目标成员的飞书数字用户 ID 和显示名。代码、引用及普通 @ 按原有格式显示。

```sh
duomu ext do larkx edit_message --arg chat=123 --arg message_id=456 --arg 'text=~~已取消~~' --arg ai_footer=false
```

个人口吻仍由 `get_personal_tone`、`set_personal_tone` 读写。完整参数和必填项以 `duomu ext list` 为准。

## 收件箱的飞书操作

- 在「接入 → 飞书 → 设置」可为发送到飞书聊天的富文本回复选择「回复尾标颜色 → 七彩」。
- 点消息下的表情可以加上或撤销自己的回应。手机长按或电脑右键打开常用表情、回复、转发、加急（仅本人可加急消息）、创建话题、复制和撤回。展开可看到当前账号可用的表情。表情和回应者由当前扫码账号从飞书读取，名单不齐时显示人数。
- 群聊回复与 AI 草稿输入框支持输入 `@` 或点工具栏 `@` 选择群成员与 `@所有人`（按群权限）；发送时仅将选人绑定的片段序列化为 `<at user_id="...">`（支持 `user_id="all"`）。
- CLI 扩展命令新增 `list_chat_members`（只读查群成员及 `@所有人` 权限）、`search_users`（仅本人授权可用的全员搜人，返回纯数字 `user_id`、邮箱、部门摘要与跨租户标记）、`add_chat_members`（仅本人且限定当前群的拉人进群，单次最多 20 人，超时或回执不明不自动重试）与 `urgent_message`（对本人消息发起应用内/短信/电话加急）：私聊可省略 `users` 直接加急对方；群聊可传逗号/换行分隔的成员 ID，或快捷词 `at`（消息中被 @ 成员）/ `unread`（已读回执完整时的未读成员），单次最多 200 人；`type=sms` 或 `phone` 会强打扰并消耗企业加急额度，必须显式传 `confirm_disturb=true`，超时或回执不明时不自动重试。
- 话题群按话题展示。可以点赞、评论、转发、订阅或发布话题，也可以查看当前列表中已订阅的话题。话题列表查询最近 12 个位置，打开话题后查询最近 50 个评论位置。
- 消息和话题在操作前会核对所属会话。转发只有收到飞书消息回执才显示成功，超时或缺少回执时提示先去目标会话核对。公开飞书接口的 token 不参与这些操作。

## 文档评论

在「自动化 → 收件箱 → 飞书」中选择「文档评论」。扫码账号接收评论、回复和提及通知。Duomu 会在首次连通时从飞书的「收件箱」和「已处理」各回扫最多六页，重连各回扫最多两页。通知提供评论串标识或文档链接带预览锚点时，可以从通知定位到对应评论串。

扫码后即可在 Duomu 查看当前账号有权读取的文档评论和批注原文。支持文档、电子表格、多维表格、思维笔记、云盘文件以及指向这些文件的知识库链接。文档评论使用文档所在站点，单篇文档的权限问题不会影响扫码登录。文档站点提供写入校验时，可以在 Duomu 回复、解决或重开评论。

在文档详情打开「AI」开关后，默认只有扫码绑定的本人可以用全局触发词（如 `/ai`）交办新评论。点「会话设置」可允许其他成员唤起、启用全量触发，或将请求交给 Duomu。全量触发会接收符合权限条件的新评论和回复，指定专属助手时仍可用 `/ai <alias>`。身份未知的发起者始终受限，已识别的其他成员需显式开启「允许危险操作」才能提交高风险请求。开启全局「他人定向唤起」后，未开全量触发的文档只接受其他成员真 `@你` 与主触发词或他人唤起词的双顺序组合；全量触发文档保持原规则，优先级最高。

专属助手按评论串使用独立会话，同串追问沿用该会话。首次开启、开始全量触发或将范围扩大到任何人时，已有楼层只用于建立基线。文档通知会唤醒刷新，平时约每 45 秒检查一次，读失败会退避。

自动回复以本人身份追加到原评论串，并带上 AI 尾标。Duomu 显示处理、已回发、失败或结果待确认。结果待确认时可打开飞书核对，Duomu 不会自动重发。关闭开关会撤销尚未投递和发送的自动回评。

点击「按当前评论起草」会把当前讨论和批注原文交给 Duomu 当前调度的模型（Codex、Claude 或 Antigravity）及所在电脑单次起草，模型只返回草稿、不自动发送。切到「发给 Duomu」可取消勾选不想交办的引用。飞书回复必须经预览和确认，遇到写入结果不明时请到飞书核对。

「允许同步飞书文档通知已读」默认开启。进入文档详情、标为已读或点收件箱「全部已读」会自动同步飞书文档通知的已读状态。扩展按文档通知来源批量提交，回查飞书确认后才清除飞书未读数。同步失败时可以重新打开文档重试。关闭后，这些操作只更新 Duomu。飞书读过的通知仍会同步到 Duomu，评论的解决状态独立于阅读进度。

## 聊天里的飞书链接

聊天消息里的飞书文档链接卡片向扩展要预览（`connector.lark.link_cards`，能力 `lark_link_cards`），和收件箱共用同一份链接预览缓存与查询。飞书阅读器读正文时，hub 把 `lark-cli` 只读命令交给扩展所在的电脑执行，所以那台电脑要装好 `lark-cli` 并完成用户授权登录。

## 测试

```sh
# 适配层：需要锁定 commit 的上游 larkx/（LARKX_UPSTREAM 指向它的上一级）和装好依赖的 Python
LARKX_UPSTREAM=/path/to/upstream python -m unittest discover extensions/larkx/test
# Duomu 侧完整流程：安装（下载 + 自带文件）、握手、扫码、收消息、发送和尾标
COLLIE_LARKX_UPSTREAM=/path/to/upstream COLLIE_LARKX_DEPS=/path/to/deps go test ./internal/duomu -run TestLarkxFake -count=1
```

开发实例里想不登录就看效果：`DUOMU_EXT_PASS_ENV=DUOMU_LARKX_FAKE DUOMU_LARKX_FAKE=1 duomu ...`，扫码后收件箱出现两个示例会话。

## 实测

- 2026-12-11：任意类型文件发送（`send_files`）在本人自聊（memberCount=1）端到端验证：小 zip 经 `/upload/create`、`/upload/part`、`/upload/complete` 拿到 `file_v3_` key，再用 `PutMessageRequest` type 3 发出；回读 `type=3`、`fromId` 为本人、`FileContent{name,size,mime,key}` 与上传一致，随后 `DeleteMessageRequest` 撤回，消息转为 `status=2` 且 content 清空。图片仍走原 `/api/image` + post 路径。

- 2026-11-27：会话里的消息位置从 0 起（`firstChatMessagePosition` 是 -1），只有一条消息的机器人私聊 `lastMessagePosition` 是 0。详情原来从位置 1 起读，这类会话读出来是空的，只显示一行预览；现在从 0 起读。

- 2026-11-27：一个群列表显示的最新消息点开看不到：那条是话题回复，位置 -3，会话主线最后一条比它早约 4 小时，详情只按主线位置读。`thread.PullThreadMessagesByPositionsRequest` 能读话题里的消息，`thread.PullThreadsByPositionsRequest` 和 `messages.PullChatMessagesRequest` 网关返回 400。

- 未读数回归场景：在扩展启动前收到的未读消息、在飞书已读的消息，以及话题群里同一话题的多条回复，都应按飞书的会话角标计数。

- 同步群识别回归场景：群名后缀被截断时，仍可通过群描述中的需求或缺陷链接识别。没有匹配链接或群名后缀的普通群不加同步群标签。

- Linux 开发环境验证：上游 13 个文件重新下载后 sha256 全部一致；Python 3.9 和 3.12 下适配层测试通过，`pip --require-hashes` 安装依赖约 20 秒；`TestLarkxFake` 通过。
