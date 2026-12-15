package duomu

import (
	"fmt"
	"strings"
	"time"
)

const (
	defaultAutoPickSeconds   = 1800
	maxAutoPickRollback      = 600
	autoPickSource           = "auto-pick"
	autoPickCorrectionSource = "auto-pick-correction"
	autoPickScheduled        = "scheduled"
	autoPickFired            = "fired"
	autoPickCancelled        = "cancelled"
	autoPickFiredWhere       = `json_valid(data) AND data->>'$.auto_pick.state' = 'fired'`
)

var autoPickDurations = map[int]time.Duration{
	0: 0, 180: 3 * time.Minute, 300: 5 * time.Minute, 600: 10 * time.Minute,
	900: 15 * time.Minute, 1800: 30 * time.Minute, 3600: time.Hour,
	7200: 2 * time.Hour, 10800: 3 * time.Hour, 18000: 5 * time.Hour,
	43200: 12 * time.Hour, 86400: 24 * time.Hour,
}

// AutoPick is the durable business state. The timer owns the deadline; this
// record owns the selected choice, rollback instruction and immutable outcome.
type AutoPick struct {
	Choice        string              `json:"choice"`
	Rollback      string              `json:"rollback"`
	TimerID       string              `json:"timer_id"`
	State         string              `json:"state"`
	SettledAt     time.Time           `json:"settled_at,omitzero"`
	ReceiptSeq    int64               `json:"receipt_seq,omitempty"`
	InvalidatedAt time.Time           `json:"invalidated_at,omitzero"`
	Correction    *AutoPickCorrection `json:"correction,omitempty"`
}

type AutoPickCorrection struct {
	Choice string    `json:"choice"`
	At     time.Time `json:"at"`
}

type AutoPickPending struct {
	Choice   string    `json:"choice"`
	Deadline time.Time `json:"deadline"`
}

type AutoPickReceipt struct {
	ID        string    `json:"id"`
	Choice    string    `json:"choice"`
	SettledAt time.Time `json:"settled_at"`
	Cursor    int64     `json:"cursor"`
}

type autoPickDeclaration struct {
	Choice   string
	Rollback string
}

func autoPickDuration(seconds int) (time.Duration, bool) {
	d, ok := autoPickDurations[seconds]
	return d, ok
}

func parseAutoPickDeclaration(index *int, rollback *string, options []string, incompatible string) (*autoPickDeclaration, error) {
	if index == nil && rollback == nil {
		return nil, nil
	}
	if index == nil || rollback == nil {
		return nil, fmt.Errorf("--auto-pick and --auto-pick-rollback must be provided together")
	}
	if incompatible != "" {
		return nil, fmt.Errorf("auto-pick is only supported for ordinary main-chat option cards (%s)", incompatible)
	}
	cleaned := cleanOptions(options)
	if len(cleaned) != len(options) {
		return nil, fmt.Errorf("auto-pick requires unique, non-empty options without cleanup index drift")
	}
	if *index < 1 || *index > len(cleaned) {
		return nil, fmt.Errorf("auto-pick index must be between 1 and %d", len(cleaned))
	}
	instruction := oneLine(*rollback)
	if instruction == "" {
		return nil, fmt.Errorf("auto-pick rollback instruction is required")
	}
	if len([]rune(instruction)) > maxAutoPickRollback {
		return nil, fmt.Errorf("auto-pick rollback instruction exceeds %d characters", maxAutoPickRollback)
	}
	return &autoPickDeclaration{Choice: cleaned[*index-1], Rollback: instruction}, nil
}

// containsAutoPickTerm gives ASCII keywords word boundaries so "rent" does
// not reject "current". CJK terms retain substring matching.
func containsAutoPickTerm(text, term string) bool {
	if term == "" {
		return false
	}
	isWordByte := func(b byte) bool {
		return isASCIIAlpha(b) || b >= '0' && b <= '9' || b == '_'
	}
	boundLeft := isWordByte(term[0])
	boundRight := isWordByte(term[len(term)-1])
	for offset := 0; offset < len(text); {
		index := strings.Index(text[offset:], term)
		if index < 0 {
			return false
		}
		index += offset
		end := index + len(term)
		leftOK := !boundLeft || index == 0 || !isWordByte(text[index-1])
		rightOK := !boundRight || end == len(text) || !isWordByte(text[end])
		if leftOK && rightOK {
			return true
		}
		offset = index + 1
	}
	return false
}

// autoPickBlockedReason is deliberately conservative. It is a fail-closed
// backstop, not a natural-language safety classifier; Router must not declare
// these actions in the first place.
func autoPickBlockedReason(text string, options []string, rollback string) string {
	combined := strings.ToLower(strings.Join(append([]string{text, rollback}, options...), "\n"))
	groups := []struct {
		reason string
		terms  []string
	}{
		{"spending or metered resources", []string{"支付", "付款", "采购", "购买", "付费", "充值", "价格", "费用", "租用", "租赁", "云真机", "payment", "purchase", "billing", "price", "spend", "buy", "rent"}},
		{"deleting or overwriting data", []string{"删除", "清空", "抹掉", "销毁", "覆盖数据", "force-push", "force push", "git reset", "reset", "rm -rf", "drop table", "truncate", "overwrite", "delete", "wipe", "remove data"}},
		{"sending or publishing to others", []string{"发给别人", "发送给", "发到群", "群聊", "共享文档", "公开发布", "外发", "上传公开", "开 pr", "pull request", "create pr", "open pr", "git push", "publish", "post to", "send", "share"}},
		{"changing prompts or durable rules", []string{"提示词", "规则", "模板", "长期偏好", "instructions", "router.md", "system prompt", "prompt", "rules", "template", "preference", "skill.md"}},
	}
	for _, group := range groups {
		for _, term := range group.terms {
			if containsAutoPickTerm(combined, term) {
				return group.reason
			}
		}
	}
	return ""
}

func autoPickWarning(reason string) string {
	if reason == "" {
		return ""
	}
	return "auto-pick not scheduled: " + reason + "; the question remains a manual decision"
}
