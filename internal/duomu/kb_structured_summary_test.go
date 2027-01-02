package duomu

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestKBResponsesSummarySchemaAndPrivateDiagnostic(t *testing.T) {
	const secret = "sk-example-summary-key"
	const summary = `{"summary":"summary","one_line":"note","importance":"P2","relevance":42,"tags":[],"projects":[],"people":[],"points":[]}`
	for _, tc := range []struct {
		name, lane, status, reason, text, code string
		wireReply                              string
		chat                                   bool
	}{
		{name: "structured summary", lane: kbLaneCompress, status: "completed", text: summary},
		{name: "truncated", lane: kbLaneCompress, status: "incomplete", reason: "max_output_tokens", text: `{"summary":"` + secret + strings.Repeat("甲", 80), code: kbJobErrorInvalidResult},
		{name: "invalid summary", lane: kbLaneCompress, status: "completed", text: `{"summary":"","importance":"P2","relevance":42}`, code: kbJobErrorInvalidResult},
		{name: "malformed generated text", lane: kbLaneCompress, status: "completed", text: `{"summary":`, code: kbJobErrorInvalidJSON},
		{name: "unconfigured lane remains free-form", lane: kbLaneItems, status: "completed", text: `[]`},
		{name: "chat remains free-form", lane: kbLaneCompress, chat: true, text: `[]`},
		{name: "empty truncated response", lane: kbLaneCompress, status: "incomplete", reason: "max_output_tokens", code: kbJobErrorInvalidResult},
		{name: "unexpected response envelope", lane: kbLaneCompress, wireReply: `{"error":"upstream overloaded"}`, code: kbJobErrorInvalidResult},
		{name: "refusal with output text", lane: kbLaneCompress, status: "completed", reason: "refusal",
			wireReply: `{"status":"completed","output_text":"{}","output":[{"content":[{"type":"refusal","refusal":"cannot summarize"}]}]}`,
			code:      kbJobErrorInvalidResult},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const provider = "saved-provider"
			const model = "selected-model"
			sp, h, _ := newExtTestHub(t)
			protocol := smallModelProtoOpenAIResponses
			if tc.chat {
				protocol = smallModelProtoOpenAIChat
			}
			strict := tc.lane == kbLaneCompress && !tc.chat
			h.smallModel.providers = []SmallModelProvider{{
				ID: provider, Protocol: protocol,
				BaseURL: "https://provider.example/v1", Models: []string{model},
			}}
			if err := h.smallModel.writeSecretsLocked(map[string]string{provider: secret}); err != nil {
				t.Fatal(err)
			}
			h.smallModel.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				var in struct {
					MaxOutputTokens int `json:"max_output_tokens"`
					MaxChatTokens   int `json:"max_tokens"`
					Text            *struct {
						Format struct {
							Type, Name string
							Strict     bool
							Schema     struct {
								Required             []string
								AdditionalProperties *bool `json:"additionalProperties"`
							}
						}
					}
				}
				if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
					t.Fatal(err)
				}
				wantLimit := 321
				if strict {
					wantLimit = kbResponsesSinglePassMaxTokens
				}
				if got := in.MaxOutputTokens + in.MaxChatTokens; got != wantLimit {
					t.Fatalf("output limit %d, want %d", got, wantLimit)
				}
				if strict {
					if in.Text == nil || in.Text.Format.Type != "json_schema" || !in.Text.Format.Strict ||
						len(in.Text.Format.Schema.Required) != 8 || in.Text.Format.Schema.AdditionalProperties == nil || *in.Text.Format.Schema.AdditionalProperties {
						t.Fatalf("missing strict summary schema: %+v", in.Text)
					}
				} else if in.Text != nil {
					t.Fatal("structured format leaked into non-structured request")
				}
				reply := tc.wireReply
				if tc.chat {
					reply = `{"choices":[{"message":{"content":"[]"}}]}`
				} else if reply == "" {
					data, err := json.Marshal(map[string]any{
						"status": tc.status, "output_text": tc.text,
						"incomplete_details": map[string]string{"reason": tc.reason},
					})
					if err != nil {
						t.Fatal(err)
					}
					reply = string(data)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(reply))}, nil
			})
			e := kbSmallModelExecutor{host: sp.s.kbModelHost(), settingsFn: func() kbSettings {
				return kbSettings{ProviderID: provider, Model: model}
			}}
			raw, err := e.CompleteJSON(context.Background(), kbModelRequest{Lane: tc.lane, MaxTokens: 321})
			if tc.code == "" {
				if err != nil || string(raw) != tc.text {
					t.Fatalf("response=%s, err=%v", raw, err)
				}
				return
			}
			if err == nil {
				t.Fatal("expected generation error")
			}
			stored := kbJobFailure(err, 100).encode()
			diag := decodeKBJobDiagnostic(stored)
			if diag.Code != tc.code || diag.Response == nil ||
				diag.Response.Status != tc.status || diag.Response.Reason != tc.reason ||
				(diag.Response.Snippet == "") != (tc.text == "" && tc.wireReply == "") {
				t.Fatalf("wrong round-tripped diagnostic: %s", stored)
			}
			if strings.Contains(stored, secret) || len(diag.Response.Snippet) > smallModelDiagnosticLimit+len(" …") {
				t.Fatal("stored snippet exceeded privacy bounds")
			}
			public, err := json.Marshal(kbGenerationStatus{kbJobDiagnostic: diag})
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(public), "snippet") || (tc.text != "" && strings.Contains(string(public), tc.text)) {
				t.Fatalf("private response details leaked to settings: %s", public)
			}
		})
	}
}

func TestKBResponseExcerptFollowsArchiveRetention(t *testing.T) {
	for _, tc := range []struct {
		name, statement string
	}{
		{"replaced input", `UPDATE kb_objects SET input_hash='new' WHERE object_id=?`},
		{"sensitive archive", `UPDATE kb_objects SET sensitive=1 WHERE object_id=?`},
		{"trashed archive", `UPDATE kb_objects SET status='trashed' WHERE object_id=?`},
		{"forgotten archive", `DELETE FROM kb_objects WHERE object_id=?`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, _ := newKBTestEnv(t)
			startKBEngine(t, sp)
			sp.kb.cancel()
			sp.kb.wg.Wait()
			obj := kbJobObject(t, sp)
			in := sp.kb.ingest
			if err := in.enqueueJob(kbLaneCompress, obj.ID, obj.InputHash); err != nil {
				t.Fatal(err)
			}
			var j kbJob
			if err := sp.db.QueryRow(`SELECT job_id FROM kb_jobs WHERE object_id=? AND lane=?`, obj.ID, kbLaneCompress).Scan(&j.ID); err != nil {
				t.Fatal(err)
			}
			const excerpt = "synthetic summary response"
			failure := kbModelResponseError{error: errKBInvalidJSON, details: smallModelResponseDetails{Snippet: excerpt}}
			read := func() kbJobDiagnostic {
				t.Helper()
				var stored string
				if err := sp.db.QueryRow(`SELECT last_error FROM kb_jobs WHERE job_id=?`, j.ID).Scan(&stored); err != nil {
					t.Fatal(err)
				}
				return decodeKBJobDiagnostic(stored)
			}
			in.backoffJob(j, failure)
			if got := read(); got.Response == nil || got.Response.Snippet != excerpt {
				t.Fatal("excerpt was not retained for the active input")
			}
			if _, err := sp.db.Exec(tc.statement, obj.ID); err != nil {
				t.Fatal(err)
			}
			if got := read(); got.Response != nil || got.Code != kbJobErrorInvalidJSON {
				t.Fatalf("archive invalidation retained the excerpt or lost its code: %+v", got)
			}
			in.backoffJob(j, failure)
			if got := read(); got.Response != nil || got.Code != kbJobErrorInvalidJSON {
				t.Fatalf("late model failure restored a discarded excerpt: %+v", got)
			}
		})
	}
}
