package collie

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"
)

const (
	watchBatchModeOff   = "off"
	watchBatchModeQuiet = "quiet"

	watchBatchDefaultQuiet   = 3 * time.Second
	watchBatchDefaultMaxWait = 10 * time.Second
	watchBatchMinDelay       = time.Second
	watchBatchMaxDelay       = 3600 * time.Second
)

// WatchWakePolicy controls when matched messages become model wakes. It is
// stored at the rule's top level so semantic sanitization cannot drop it.
type WatchWakePolicy struct {
	Batch WatchBatchPolicy `json:"batch,omitempty"`
}

// WatchBatchPolicy currently supports the default per-message behavior and
// B's quiet window with a hard maximum wait. Durations use Go syntax ("3s").
type WatchBatchPolicy struct {
	Mode    string `json:"mode,omitempty"` // "" | off | quiet
	Quiet   string `json:"quiet,omitempty"`
	MaxWait string `json:"max_wait,omitempty"`
}

func parseWatchBatchDelay(raw string, fallback time.Duration) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallback, nil
	}
	var d time.Duration
	if seconds, err := strconv.ParseInt(raw, 10, 64); err == nil {
		if seconds < int64(watchBatchMinDelay/time.Second) || seconds > int64(watchBatchMaxDelay/time.Second) {
			return 0, fmt.Errorf("时长必须是 1–3600 之间的整数秒")
		}
		d = time.Duration(seconds) * time.Second
	} else {
		parsed, err := time.ParseDuration(raw)
		if err != nil {
			return 0, fmt.Errorf("无效时长 %q（请使用整数秒或 3s 这样的时长）", raw)
		}
		d = parsed
	}
	if d < watchBatchMinDelay || d > watchBatchMaxDelay || d%time.Second != 0 {
		return 0, fmt.Errorf("时长必须是 1–3600 之间的整数秒")
	}
	return d, nil
}

func watchBatchEligible(kind, action string, filter WatchFilter, sem map[string]any) bool {
	if kind != watchKindRule || action != watchActionSemantic {
		return false
	}
	cfg := parseWatchSemanticConfig(sem)
	return isV7SemanticPayload(filter, sem) && cfg.execMode() == watchExecModeLLM &&
		cfg.ReplyMode == watchReplyModeApproval
}

func watchRuleExpiryPassed(rule *ExtWatchRule, now time.Time) bool {
	return rule != nil && !rule.ExpiresAt.IsZero() && !now.Before(rule.ExpiresAt)
}

func watchBatchExecutionPolicyChanged(cur, next *ExtWatchRule) bool {
	if cur == nil || next == nil {
		return cur != next
	}
	return cur.Action != next.Action || cur.Target != next.Target ||
		cur.TargetThread != next.TargetThread || cur.Once != next.Once ||
		cur.IncludeSelf != next.IncludeSelf || !reflect.DeepEqual(cur.Filter, next.Filter) ||
		!reflect.DeepEqual(cur.Semantic, next.Semantic) || !reflect.DeepEqual(cur.WakePolicy, next.WakePolicy)
}

// normalizeWatchWakePolicy validates and fills defaults. When explicit is
// false an existing policy whose rule just changed to fixed/auto is turned off
// rather than making an unrelated edit fail.
func normalizeWatchWakePolicy(p *WatchWakePolicy, kind, action string, filter WatchFilter, sem map[string]any, explicit bool) error {
	if p == nil {
		return nil
	}
	mode := strings.ToLower(strings.TrimSpace(p.Batch.Mode))
	if mode == "" {
		mode = watchBatchModeOff
	}
	if mode != watchBatchModeOff && mode != watchBatchModeQuiet {
		return fmt.Errorf("不支持的合批方式 %q", p.Batch.Mode)
	}
	eligible := watchBatchEligible(kind, action, filter, sem)
	if mode == watchBatchModeQuiet && !eligible {
		if explicit {
			return fmt.Errorf("等安静合批目前只适用于「大模型执行 + 人工审批回复」的消息回复规则")
		}
		mode = watchBatchModeOff
	}
	if mode == watchBatchModeOff {
		p.Batch.Mode = watchBatchModeOff
		p.Batch.Quiet = ""
		p.Batch.MaxWait = ""
		return nil
	}
	quiet, err := parseWatchBatchDelay(p.Batch.Quiet, watchBatchDefaultQuiet)
	if err != nil {
		return fmt.Errorf("安静等待：%w", err)
	}
	maxWait, err := parseWatchBatchDelay(p.Batch.MaxWait, watchBatchDefaultMaxWait)
	if err != nil {
		return fmt.Errorf("最长等待：%w", err)
	}
	if quiet > maxWait {
		return fmt.Errorf("最长等待至少等于安静时长")
	}
	p.Batch.Mode = watchBatchModeQuiet
	p.Batch.Quiet = strconv.Itoa(int(quiet/time.Second)) + "s"
	p.Batch.MaxWait = strconv.Itoa(int(maxWait/time.Second)) + "s"
	return nil
}

func watchBatchTiming(rule *ExtWatchRule, effectiveMode string) (quiet, maxWait time.Duration, ok bool) {
	if rule == nil || rule.WakePolicy == nil || effectiveMode != watchReplyModeApproval {
		return 0, 0, false
	}
	if !watchBatchEligible(rule.Kind, rule.Action, rule.Filter, rule.Semantic) {
		return 0, 0, false
	}
	if strings.ToLower(strings.TrimSpace(rule.WakePolicy.Batch.Mode)) != watchBatchModeQuiet {
		return 0, 0, false
	}
	quiet, err := parseWatchBatchDelay(rule.WakePolicy.Batch.Quiet, watchBatchDefaultQuiet)
	if err != nil {
		return 0, 0, false
	}
	maxWait, err = parseWatchBatchDelay(rule.WakePolicy.Batch.MaxWait, watchBatchDefaultMaxWait)
	if err != nil || quiet > maxWait {
		return 0, 0, false
	}
	return quiet, maxWait, true
}

func watchBatchDue(opened, last time.Time, quiet, maxWait time.Duration) time.Time {
	quietDue := last.Add(quiet)
	maxDue := opened.Add(maxWait)
	if maxDue.Before(quietDue) {
		return maxDue
	}
	return quietDue
}
