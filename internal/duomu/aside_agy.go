package duomu

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

func agyAsideArgs(router routerView) []string {
	// Keep the normal HOME for OAuth. agy saves a print conversation there even
	// with a temporary working directory and an embedded server. Duomu filters
	// print conversations from its external session list. The terminal sandbox
	// and disabled slash expansion complement the no-tools instruction in the
	// preamble, but agy does not offer a flag that disables every tool.
	args := []string{"--no-server", "--sandbox", "--disable-slash-commands",
		"--input-format", "stream-json", "--output-format", "stream-json",
		"--print-timeout", asideTimeout.String()}
	// An empty print flag enables stream input. The one prompt travels on
	// stdin, keeping selected text out of argv and within the same size limit
	// as the other engines.
	return append(append(args, modelArgs(router.Kind, router.Model, router.Effort)...), "-p=")
}

func agyAsideInput(prompt string) (*bytes.Buffer, error) {
	var input bytes.Buffer
	err := json.NewEncoder(&input).Encode(map[string]any{
		"event":   "user",
		"message": map[string]string{"role": "user", "content": prompt},
	})
	return &input, err
}

type agyAsideResult struct {
	Status   string `json:"status"`
	Response string `json:"response"`
	Error    string `json:"error"`
}

var errAgyAsideNoResult = errors.New("agy gave no result")

func agyAsideReply(out []byte) (string, error) {
	var result agyAsideResult
	var streamed strings.Builder
	if json.Unmarshal(out, &result) != nil || result.Status == "" {
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		for _, line := range lines {
			var frame struct {
				Event      string         `json:"event"`
				Result     agyAsideResult `json:"result"`
				StepUpdate *struct {
					StepType  string `json:"step_type"`
					TextDelta string `json:"text_delta"`
				} `json:"step_update"`
			}
			if json.Unmarshal([]byte(line), &frame) != nil {
				continue
			}
			if frame.Event == "step_update" && frame.StepUpdate != nil && frame.StepUpdate.StepType == "agent_response" && frame.StepUpdate.TextDelta != "" {
				streamed.WriteString(frame.StepUpdate.TextDelta)
			} else if frame.Event == "result" {
				result = frame.Result
			}
		}
	}
	if result.Status == "" {
		return "", errAgyAsideNoResult
	}
	if !strings.EqualFold(result.Status, "SUCCESS") {
		return "", fmt.Errorf("agy: %s", clip(oneLine(cmp.Or(strings.TrimSpace(result.Error), result.Status)), 240))
	}
	if reply := strings.TrimSpace(result.Response); reply != "" {
		return reply, nil
	}
	if reply := strings.TrimSpace(streamed.String()); reply != "" {
		return reply, nil
	}
	return "", errAgyAsideNoResult
}

func agyAsideOutput(ctx context.Context, out []byte, stderr string, runErr error) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	reply, parseErr := agyAsideReply(out)
	if runErr == nil {
		return reply, parseErr
	}
	var msg string
	if parseErr != nil && !errors.Is(parseErr, errAgyAsideNoResult) {
		msg = parseErr.Error()
	} else {
		msg = strings.TrimSpace(stderr)
		if stdout := strings.TrimSpace(string(out)); msg == "" && !strings.HasPrefix(stdout, "{") && !strings.Contains(stdout, "\n{") {
			msg = stdout
		}
	}
	if msg != "" {
		return "", fmt.Errorf("%w: %s", runErr, clip(oneLine(msg), 240))
	}
	return "", runErr
}
