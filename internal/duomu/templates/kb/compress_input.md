{{if eq .Language "en"}}Conversation: {{.Name}} ({{if eq .Kind "dm"}}direct chat{{else if eq .Kind "group"}}group chat{{else if eq .Kind "bot"}}bot / AI thread{{else if eq .Kind "doc"}}document / reference material{{else if eq .Kind "pr"}}GitHub pull request: description, comments and reviews{{else if eq .Kind "issue"}}GitHub issue: description and comments{{end}}{{if .Automated}}, flagged automated (notification / marketing address, not written by a person){{end}})

Known projects:{{template "known_projects_localized.md" .}}
Existing tags:{{with .Tags}} {{join . "、"}}{{else}} (none){{end}}{{with .Topics}}
Existing topics:
{{range .}}- {{.Name}}{{with .Aliases}} ({{join . "、"}}){{end}}{{with .Note}}: {{.}}{{end}}
{{end}}{{end}}

# Existing compressed context
{{if blank .Summary}}(none yet){{else}}{{.Summary}}{{end}}
{{with .Pinned}}
# Confirmed facts (read-only, authoritative, do not rewrite)
{{.}}
{{end}}{{with .People}}
# Confirmed facts about people (read-only, authoritative)
{{range .}}- {{.Name}}: {{.Pinned}}
{{end}}{{end}}
# New messages
{{.News}}{{else if eq .Language "ja"}}会話：{{.Name}}（{{if eq .Kind "dm"}}個別チャット{{else if eq .Kind "group"}}グループチャット{{else if eq .Kind "bot"}}ボット / AI スレッド{{else if eq .Kind "doc"}}ドキュメント / 資料{{else if eq .Kind "pr"}}GitHub PR：説明、コメント、レビュー{{else if eq .Kind "issue"}}GitHub issue：説明とコメント{{end}}{{if .Automated}}、自動送信フラグ付き（通知・販促アドレス、本人の執筆ではない）{{end}}）

既知のプロジェクト：{{template "known_projects_localized.md" .}}
既存のタグ：{{with .Tags}} {{join . "、"}}{{else}}（なし）{{end}}{{with .Topics}}
既存のトピック：
{{range .}}- {{.Name}}{{with .Aliases}}（{{join . "、"}}）{{end}}{{with .Note}}：{{.}}{{end}}
{{end}}{{end}}

# 既存の圧縮コンテキスト
{{if blank .Summary}}（まだない）{{else}}{{.Summary}}{{end}}
{{with .Pinned}}
# 確認済みの事実（読み取り専用、最優先、書き換え禁止）
{{.}}
{{end}}{{with .People}}
# 人物の確認済み事実（読み取り専用、最優先）
{{range .}}- {{.Name}}：{{.Pinned}}
{{end}}{{end}}
# 新しいメッセージ
{{.News}}{{else}}会话：{{.Name}}（{{if eq .Kind "dm"}}私聊{{else if eq .Kind "group"}}群聊{{else if eq .Kind "bot"}}机器人 / AI 会话{{else if eq .Kind "doc"}}文档 / 资料{{else if eq .Kind "pr"}}GitHub PR：描述、评论和评审{{else if eq .Kind "issue"}}GitHub issue：描述和评论{{end}}{{if .Automated}}，标记为自动发出（通知 / 营销地址，不是真人写的）{{end}}）

已知项目：{{template "known_projects_localized.md" .}}
已有标签：{{with .Tags}} {{join . "、"}}{{else}}（无）{{end}}{{with .Topics}}
已有主题：
{{range .}}- {{.Name}}{{with .Aliases}}（{{join . "、"}}）{{end}}{{with .Note}}：{{.}}{{end}}
{{end}}{{end}}

# 已有的压缩上下文
{{if blank .Summary}}（还没有）{{else}}{{.Summary}}{{end}}
{{with .Pinned}}
# 已确认的事实（只读，以此为准，不得改写）
{{.}}
{{end}}{{with .People}}
# 人物已确认的事实（只读，以此为准）
{{range .}}- {{.Name}}：{{.Pinned}}
{{end}}{{end}}
# 新消息
{{.News}}{{end}}