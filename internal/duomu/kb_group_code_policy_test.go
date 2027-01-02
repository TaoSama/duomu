package duomu

import (
	"net/url"
	"strings"
	"testing"
)

func TestKBGroupCodeExactPathSegments(t *testing.T) {
	r := newKBGroupReadRig(t, kbGroupAllows)
	r.list(`,{"text":"alpha-proj"}`)
	const file = `{"file":{"Type":"normal_file","Content":"private result"}}`
	r.code["--path=service.go"] = file
	r.code["--path=src/alpha-proj/service.go"] = file
	for _, tc := range []struct{ repo, file string }{
		{"alpha-proj/backend", "service.go"},
		{"group/alpha-proj/backend", "service.go"},
		{"group/app", "src/alpha-proj/service.go"},
	} {
		*r.reads = nil
		out, _ := r.read(url.Values{"repo": {tc.repo}, "path": {tc.file}})
		if len(*r.reads) != 0 || len(out.Results) != 0 {
			t.Errorf("opened %s %s", tc.repo, tc.file)
		}
	}
	r.code["--limit=16"] = `{"matches":[
		{"RepoName":"alpha-proj/backend","FilePath":"service.go","Lines":[{"Line":"private result"}]},
		{"RepoName":"group/app","FilePath":"src/alpha-proj/service.go","Lines":[{"Line":"private result"}]},
		{"RepoName":"group/alpha-proj-extra","FilePath":"service.go","Lines":[{"Line":"public result"}]}]}`
	out, _ := r.read(url.Values{"find": {"result"}})
	if len(out.Results) != 1 || out.Results[0].Text != "public result\n" {
		t.Errorf("search returned %+v", out.Results)
	}
	summary, raw := r.lastLog()
	if !strings.Contains(summary, "挡下 2 条") || !strings.Contains(raw, kbGroupListed) {
		t.Errorf("search log = %s, %s", summary, raw)
	}
	r.code["--page-size=16"] = `{"Repositories":[{"Path":"alpha-proj/backend"},{"Path":"group/app"}]}`
	out, _ = r.read(url.Values{"repos": {"group"}})
	if len(out.Results) != 1 || out.Results[0].Title != "group/app" {
		t.Errorf("repository list returned %+v", out.Results)
	}
}

func TestKBGroupCodeRefusalBeforeRead(t *testing.T) {
	r := newKBGroupReadRig(t, kbGroupAllows)
	r.list(`,{"text":"listed"}`)
	for _, q := range []url.Values{
		{"repo": {"group/listed"}, "path": {"main.go"}},
		{"repo": {"group/listed"}, "find": {"main"}},
	} {
		*r.reads = nil
		out, body := r.read(q)
		if len(*r.reads) != 0 || len(out.Results) != 0 || !strings.Contains(body, kbGroupNothing) {
			t.Errorf("calls = %q, body = %s", *r.reads, body)
		}
		summary, raw := r.lastLog()
		if !strings.Contains(summary, "挡下 1 条") || !strings.Contains(raw, kbGroupListed) || strings.Contains(summary, "查询出错") {
			t.Errorf("refusal log = %s, %s", summary, raw)
		}
	}
}
