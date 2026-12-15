{{if eq .Language "en"}}Known projects:{{template "known_projects_localized.md" .}}
Existing tags:{{with .Tags}} {{join . "、"}}{{else}} (none){{end}}

{{range .Items}}{{.Key}} | {{if eq .Kind "docs"}}Document{{else if eq .Kind "meetings"}}Meeting{{end}} | {{.Title}} | {{.At}} | {{.Where}}{{with .Pinned}} | confirmed facts (read-only, authoritative): {{.}}{{end}}
{{end}}{{else if eq .Language "ja"}}既知のプロジェクト：{{template "known_projects_localized.md" .}}
既存のタグ：{{with .Tags}} {{join . "、"}}{{else}}（なし）{{end}}

{{range .Items}}{{.Key}} | {{if eq .Kind "docs"}}ドキュメント{{else if eq .Kind "meetings"}}会議資料{{end}} | {{.Title}} | {{.At}} | {{.Where}}{{with .Pinned}} | 確認済み事実（読み取り専用、最優先）：{{.}}{{end}}
{{end}}{{else}}已知项目：{{template "known_projects_localized.md" .}}
已有标签：{{with .Tags}} {{join . "、"}}{{else}}（无）{{end}}

{{range .Items}}{{.Key}} | {{if eq .Kind "docs"}}文档{{else if eq .Kind "meetings"}}会议{{end}} | {{.Title}} | {{.At}} | {{.Where}}{{with .Pinned}} | 已确认事实（只读，以此为准）：{{.}}{{end}}
{{end}}{{end}}