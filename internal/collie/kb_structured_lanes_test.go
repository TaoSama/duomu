package collie

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestKBResponsesTopicAndProjectFormats(t *testing.T) {
	for _, tc := range []struct {
		name, format, response, reason, failureCode string
		tokens                                      int
		run                                         func(context.Context, *kbIngest) error
	}{
		{
			name: "topic points", format: "knowledge_base_topic_points", tokens: 4096,
			response: `{"points":[{"topic":"Search","path":[],"kind":"fact","text":"The index is local","why":"","when":""}]}`,
			run: func(ctx context.Context, in *kbIngest) error {
				_, err := in.engine.executor.CompleteJSON(ctx, kbModelRequest{Lane: kbLaneTopic, MaxTokens: 1000})
				return err
			},
		},
		{
			name: "retains topic validation diagnostic", format: "knowledge_base_topic_points", tokens: 4096,
			response:    `{"points":[{"topic":"Search","path":[],"kind":"fact","text":"The index is local","why":"","when":"unknown"}]}`,
			failureCode: kbJobErrorInvalidResult,
			run: func(ctx context.Context, in *kbIngest) error {
				_, err := in.engine.executor.CompleteJSON(ctx, kbModelRequest{Lane: kbLaneTopic, MaxTokens: 1000})
				return err
			},
		},
		{
			name: "project discovery", format: "knowledge_base_project_candidates", tokens: 4096,
			response: `{"projects":[]}`,
			run: func(ctx context.Context, in *kbIngest) error {
				_, err := in.projectCandidates(ctx, &kbObject{ID: "archive"}, "Archive text", nil)
				return err
			},
		},
		{
			name: "retains truncated discovery diagnostic", format: "knowledge_base_project_candidates", tokens: 4096,
			response: `{"projects":[`, reason: "max_output_tokens", failureCode: kbJobErrorInvalidResult,
			run: func(ctx context.Context, in *kbIngest) error {
				_, err := in.projectCandidates(ctx, &kbObject{ID: "archive"}, "Archive text", nil)
				return err
			},
		},
		{
			name: "project rewrite", format: "knowledge_base_project_summary", tokens: 6144,
			response: `{"summary":"Project summary","one_line":"Status","goal":"Goal","kind":"short","status":"active","importance":"P2","relevance":40,"tags":[],"keywords":[]}`,
			run: func(ctx context.Context, in *kbIngest) error {
				_, err := in.rewriteProject(ctx, kbProjectCandidate{Name: "Example", Kind: "short", Evidence: "Project evidence"})
				return err
			},
		},
		{
			name: "retains project validation diagnostic", format: "knowledge_base_project_summary", tokens: 6144,
			response: `{"summary":" "}`, failureCode: kbJobErrorInvalidResult,
			run: func(ctx context.Context, in *kbIngest) error {
				_, err := in.rewriteProject(ctx, kbProjectCandidate{Name: "Example", Kind: "short", Evidence: "Project evidence"})
				return err
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, _ := newKBTestEnv(t)
			startKBEngine(t, sp)
			sp.kb.cancel()
			sp.kb.wg.Wait()
			host := &extHost{home: sp.dir}
			host.smallModel = &smallModelHost{h: host, providers: []SmallModelProvider{{
				ID: "test-provider", Protocol: smallModelProtoOpenAIResponses,
				BaseURL: "https://provider.example/v1", Models: []string{"test-model"},
			}}, httpClient: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				var request struct {
					Tokens int `json:"max_output_tokens"`
					Text   struct {
						Format struct {
							Name   string
							Strict bool
							Schema struct {
								Properties struct {
									Points struct {
										Items struct {
											Properties struct {
												Text struct {
													MaxLength int `json:"maxLength"`
												}
											}
										}
									}
								}
							}
						}
					}
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Fatal(err)
				}
				if request.Tokens != tc.tokens || request.Text.Format.Name != tc.format || !request.Text.Format.Strict {
					t.Fatalf("wrong request format or budget: %+v", request)
				}
				if tc.format == "knowledge_base_topic_points" && request.Text.Format.Schema.Properties.Points.Items.Properties.Text.MaxLength != 60 {
					t.Fatal("topic schema must enforce the existing 60-character text limit")
				}
				status := "completed"
				if tc.reason != "" {
					status = "incomplete"
				}
				response, err := json.Marshal(map[string]any{
					"status": status, "output_text": tc.response,
					"incomplete_details": map[string]string{"reason": tc.reason},
				})
				if err != nil {
					t.Fatal(err)
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(response)))}, nil
			})}}
			sp.kb.executor = &kbSmallModelExecutor{host: host.smallModel, settingsFn: func() kbSettings {
				return kbSettings{ProviderID: "test-provider", Model: "test-model"}
			}}
			err := tc.run(context.Background(), sp.kb.ingest)
			if tc.failureCode == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil {
				t.Fatal("expected generation error")
			}
			diag := decodeKBJobDiagnostic(kbJobFailure(err, 100).encode())
			if diag.Code != tc.failureCode || diag.Response == nil || diag.Response.Reason != tc.reason || diag.Response.Snippet != tc.response {
				t.Fatalf("unexpected diagnosis: %+v", diag)
			}
		})
	}
}
