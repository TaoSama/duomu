package duomu

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const smallModelDiagnosticLimit = 160

// Details are opt-in. They are persisted with failed KB jobs, never logged or
// included in the settings API.
type smallModelResponseDetails struct {
	Status  string `json:"status,omitempty"`
	Reason  string `json:"reason,omitempty"`
	Snippet string `json:"snippet,omitempty"`
}

func (call smallModelCall) diagnosticText(text string) string {
	text = scrubSmallModelSecrets(text, call.apiKey, call.proxyURL)
	text = secretBearerRe.ReplaceAllString(text, "$1 [redacted]")
	text = secretPrefixRe.ReplaceAllString(text, "[redacted]")
	return clip(strings.Join(strings.Fields(text), " "), smallModelDiagnosticLimit)
}

func parseSmallModelResponses(raw []byte, details *smallModelResponseDetails) (string, error) {
	var out struct {
		Status            string `json:"status"`
		IncompleteDetails struct {
			Reason string `json:"reason"`
		} `json:"incomplete_details"`
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
		OutputText string `json:"output_text"`
		Output     []struct {
			Content []struct {
				Text    string `json:"text"`
				Refusal string `json:"refusal"`
			} `json:"content"`
		} `json:"output"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("解析 OpenAI Responses 响应失败: %w", err)
	}
	reply := strings.TrimSpace(out.OutputText)
	var refusal string
	var parts []string
	for _, item := range out.Output {
		for _, content := range item.Content {
			if reply == "" && content.Text != "" {
				parts = append(parts, content.Text)
			}
			if content.Refusal != "" {
				refusal = content.Refusal
			}
		}
	}
	if reply == "" {
		reply = strings.TrimSpace(strings.Join(parts, "\n"))
	}
	if details != nil {
		details.Status = clip(out.Status, smallModelDiagnosticLimit)
		details.Reason = clip(out.IncompleteDetails.Reason, smallModelDiagnosticLimit)
		if details.Reason == "" {
			details.Reason = clip(out.Error.Code, smallModelDiagnosticLimit)
		}
		if refusal != "" {
			details.Reason = "refusal"
		}
	}
	if refusal != "" {
		return refusal, errors.New("OpenAI Responses 拒绝生成")
	}
	if out.Status != "" && out.Status != "completed" {
		reason := strings.TrimSpace(out.IncompleteDetails.Reason)
		if smallModelIsLengthFinishReason(reason) || (out.Status == "incomplete" && reason != "") {
			return reply, smallModelTruncationErr(reason)
		}
		return reply, errors.New("OpenAI Responses 未完成")
	}
	if reply == "" {
		return "", errors.New("OpenAI Responses 响应缺少输出文本")
	}
	return reply, nil
}
