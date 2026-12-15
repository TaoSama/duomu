# Collie 知识库（自动生成，勿手改本文件）

本目录由 Collie 在实验性功能「知识库」开启后维护，布局与保留期如下。人工修订请改各档案的摘要文件并在应用内确认，直接改动会在下一次整理时被按规则覆盖。

## 目录

- `chats/<source>/<id>/messages/YYYY-MM-DD.md`：会话按天归档的正文，文本保留 {{.TextDays}} 天
- `chats/<source>/<id>/attachments/` 与 `attachments/<sha256>`：附件按内容哈希存储，默认保留 {{.AttachmentDays}} 天，且不超过所属会话的文本保留期
- `chats/<source>/<id>/`：`meta.json`（名称、成员、关联项目、标签）、`receipts.jsonl`（归档收据）、`retention.json`（留存账本）、`select.json`（选材窗口）
- `projects/<id>/`：项目档案，含 `summary.md`、`log.md`（时间线）、`memory.jsonl`（方向记忆）、`lessons.json`（经验教训）、`topics.json`
- `topics/<id>/`：知识主题，`points.json` 是知识点原始记录（不要手改），`summary.md` 由它确定性渲染，手改也会被覆盖
- `people/<id>/`：人物档案，含 `profiles.json`（事实 / 使用者原话 / 推断 / 承诺分段）、`handles.json`（仅存身份哈希）
- `docs/<id>/`：文档与会议材料档案，含 `content.md`、`comments.md`、`summary.md` 与 canonical 来源信息
- `digests/YYYY-MM-DD.md`：注入主对话的有界摘要
- `history/<source>/`：历史导入的 `plan.json`、`status.json` 与 `STOP` 标记
- `merges/<merge-id>.json`：合并与拆回账本
- `.ops/<operation>.json`：跨介质操作日志，用于崩溃恢复
- `.trash/<kind>/<id>/`：回收站，软删内容在永久删除前仍可恢复
- `router/kb/index.md`：供各设备上的 Agent 读取的消毒后轻量索引，只含非私密条目的标题、ID 与标签；权威正文不进同步目录

## 通用约定

- 目录权限 0700、文件权限 0600；写入走同目录临时文件加原子替换。
- 原始聊天与文档正文、附件默认私密，不进入公开索引；派生的项目、知识主题与人物公开事实默认不私密，人工可对任意档案勾选「仅自己看」。
- 打标字段：重要度 P0–P3、相关度 0–100、tags 为自动与人工标签的合集；人工确认的字段写入者标记为 user，自动整理只能写未被持有的字段。
- 「忘掉来源」只清理本目录下的知识库派生数据与索引，不删除收件箱、任务、OKR、工作台中的原始事实。