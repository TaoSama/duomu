{{if eq .Language "en"}}{{template "dedupe_side.md" .A}}

{{template "dedupe_side.md" .B}}

People shared by both sides: {{.Shared}}{{else if eq .Language "ja"}}{{template "dedupe_side.md" .A}}

{{template "dedupe_side.md" .B}}

両者に共通する人数：{{.Shared}}{{else}}{{template "dedupe_side.md" .A}}

{{template "dedupe_side.md" .B}}

两边共同的人：{{.Shared}} 个{{end}}