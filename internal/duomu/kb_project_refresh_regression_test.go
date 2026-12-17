package duomu

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestKBProjectRefreshIgnoresUnrelatedTagChanges(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	in := sp.kb.ingest
	const project = "auto-project-tag-fixture"
	seedAutoProject(t, sp, project, "Project fixture", kbEntityMeta{Dirty: true, Tags: []string{"own-tag"}})
	seedKBNode(t, sp, "unrelated-topic", kbKindTopic, "Unrelated topic")
	if err := in.scheduleProjectRefresh(); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec("UPDATE kb_jobs SET status=? WHERE lane=?", kbJobFailed, kbLaneProjectRefresh); err != nil {
		t.Fatal(err)
	}
	if err := saveKBEntityMetaTx(sp.db, kbEntityMeta{ObjectID: "unrelated-topic", Tags: []string{"unrelated-tag"}}); err != nil {
		t.Fatal(err)
	}
	if err := in.scheduleProjectRefresh(); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := sp.db.QueryRow("SELECT count(*) FROM kb_jobs WHERE lane=?", kbLaneProjectRefresh).Scan(&count); err != nil || count != 1 {
		t.Fatalf("unrelated tag changes produced %d refresh jobs, err = %v", count, err)
	}
	if err := saveKBEntityMetaTx(sp.db, kbEntityMeta{ObjectID: project, Dirty: true, Tags: []string{"new-own-tag"}}); err != nil {
		t.Fatal(err)
	}
	if err := in.scheduleProjectRefresh(); err != nil {
		t.Fatal(err)
	}
	if err := sp.db.QueryRow("SELECT count(*) FROM kb_jobs WHERE lane=? AND status=?", kbLaneProjectRefresh, kbJobPending).Scan(&count); err != nil || count != 1 {
		t.Fatalf("project evidence did not enqueue a refresh: %d, err = %v", count, err)
	}
}

func TestKBProjectRefreshPersistsValidationReasonAndAcceptsLongSummary(t *testing.T) {
	for _, tc := range []struct {
		name, kind, code, reply string
		limit                   int
	}{
		{name: "empty summary", kind: "short", code: kbJobErrorProjectSummary, reply: `{"summary":" ","goal":"fixture-private"}`},
		{name: "invalid fields", kind: "short", code: kbJobErrorProjectFields, reply: `{"summary":["fixture-private"]}`},
		{name: "oversized short summary", kind: "short", limit: 1500},
		{name: "oversized long summary", kind: "long", limit: 2500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, call := newKBTestEnv(t)
			startKBEngine(t, sp)
			sp.kb.cancel()
			sp.kb.wg.Wait()
			fixtureKBProvider(sp)
			if res := call(http.MethodPost, "/api/super/kb/model", kbModelSelection{
				ProviderID: "fixture", Model: "summary",
			}); res.Code != http.StatusOK {
				t.Fatalf("model binding: %d %s", res.Code, res.Body)
			}
			const project = "auto-project-validation-fixture"
			seedAutoProject(t, sp, project, "Project fixture", kbEntityMeta{Dirty: true, ProjectKind: tc.kind})
			in := sp.kb.ingest
			sp.kb.executor = kbTestCompletion(func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
				if req.Lane != kbLaneProjectRefresh {
					t.Fatalf("unexpected lane %q", req.Lane)
				}
				if tc.limit == 0 {
					return json.RawMessage(tc.reply), nil
				}
				return json.Marshal(kbProjectRefreshResult{Summary: strings.Repeat("测", tc.limit+5), Kind: tc.kind})
			})
			if err := in.scheduleProjectRefresh(); err != nil {
				t.Fatal(err)
			}
			if err := in.runDueJobs(t.Context(), 1); err != nil {
				t.Fatal(err)
			}
			var state, diagnostic string
			if err := sp.db.QueryRow("SELECT status,last_error FROM kb_jobs WHERE lane=?", kbLaneProjectRefresh).Scan(&state, &diagnostic); err != nil {
				t.Fatal(err)
			}
			if tc.code != "" {
				if state != kbJobPending || decodeKBJobDiagnostic(diagnostic).Code != tc.code || strings.Contains(diagnostic, "fixture-private") {
					t.Fatalf("backoff status = %q, diagnostic = %q", state, diagnostic)
				}
				res := call(http.MethodGet, "/api/super/kb/settings", nil)
				var got struct{ Generation kbGenerationStatus }
				if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil || got.Generation.Code != tc.code || strings.Contains(res.Body.String(), "fixture-private") {
					t.Fatalf("settings response = %d %s, err = %v", res.Code, res.Body, err)
				}
				if _, err := sp.db.Exec("UPDATE kb_jobs SET status=? WHERE lane=?", kbJobFailed, kbLaneProjectRefresh); err != nil {
					t.Fatal(err)
				}
				retry := call(http.MethodPost, "/api/super/kb/model/retry", nil)
				if retry.Code != http.StatusOK {
					t.Fatalf("retry response = %d %s", retry.Code, retry.Body)
				}
				var attempt int
				if err := sp.db.QueryRow("SELECT status,attempt,last_error FROM kb_jobs WHERE lane=?", kbLaneProjectRefresh).Scan(&state, &attempt, &diagnostic); err != nil || state != kbJobPending || attempt != 0 || diagnostic != "" {
					t.Fatalf("manual retry did not reset the failed attempt: status = %q, attempt = %d, diagnosis = %q, err = %v", state, attempt, diagnostic, err)
				}
				return
			}
			summary := call(http.MethodGet, "/api/kb/entries/"+project+"/summary", nil)
			var got struct{ Summary string }
			if err := json.Unmarshal(summary.Body.Bytes(), &got); err != nil || summary.Code != http.StatusOK ||
				state != kbJobDone || utf8.RuneCountInString(strings.TrimSpace(got.Summary)) != tc.limit || !strings.HasSuffix(strings.TrimSpace(got.Summary), "…") {
				t.Fatalf("persisted summary: status = %d, job = %q, runes = %d, err = %v", summary.Code, state, utf8.RuneCountInString(got.Summary), err)
			}
		})
	}
}
