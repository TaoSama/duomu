package collie

import (
	"errors"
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

// WatchWakePolicy controls when matched messages are processed and how often
// a rule may reply. It is stored at the rule's top level so semantic
// sanitization cannot drop it.
type WatchWakePolicy struct {
	Batch WatchBatchPolicy `json:"batch,omitempty"`
	Quota WatchQuotaPolicy `json:"quota,omitzero"`
}

// WatchBatchPolicy currently supports the default per-message behavior and
// B's quiet window with a hard maximum wait. Durations use Go syntax ("3s").
type WatchBatchPolicy struct {
	Mode    string `json:"mode,omitempty"` // "" | off | quiet
	Quiet   string `json:"quiet,omitempty"`
	MaxWait string `json:"max_wait,omitempty"`
}

// parseWholeSeconds accepts integer seconds or a Go duration ("3s", "1h")
// and requires a whole number of seconds within [min, max].
func parseWholeSeconds(raw string, fallback, min, max time.Duration, rangeErr string) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallback, nil
	}
	var d time.Duration
	if seconds, err := strconv.ParseInt(raw, 10, 64); err == nil {
		if seconds < int64(min/time.Second) || seconds > int64(max/time.Second) {
			return 0, errors.New(rangeErr)
		}
		d = time.Duration(seconds) * time.Second
	} else if d, err = time.ParseDuration(raw); err != nil {
		return 0, fmt.Errorf("无效时长 %q（请使用整数秒或 3s、1h 这样的时长）", raw)
	}
	if d < min || d > max || d%time.Second != 0 {
		return 0, errors.New(rangeErr)
	}
	return d, nil
}

func formatWholeSeconds(d time.Duration) string {
	return strconv.FormatInt(int64(d/time.Second), 10) + "s"
}

func parseWatchBatchDelay(raw string, fallback time.Duration) (time.Duration, error) {
	return parseWholeSeconds(raw, fallback, watchBatchMinDelay, watchBatchMaxDelay, "时长必须是 1–3600 之间的整数秒")
}

// watchBatchEligible reports whether a rule replies to messages. Batching is
// independent of how the reply is produced (fixed text or model) and whether
// it is sent directly or drafted for approval. An emoji reaction is not a
// reply: it neither batches nor writes the outbox that quotas count.
func watchBatchEligible(kind, action string, filter WatchFilter, sem map[string]any) bool {
	return kind == watchKindRule && action == watchActionSemantic && isV7SemanticPayload(filter, sem) &&
		!parseWatchSemanticConfig(sem).isReaction()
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
		!reflect.DeepEqual(cur.Semantic, next.Semantic) || !reflect.DeepEqual(watchBatchPolicyOf(cur), watchBatchPolicyOf(next))
}

// watchBatchPolicyOf ignores the reply quota: changing a limit must not cancel
// messages that are already waiting in a batch.
func watchBatchPolicyOf(rule *ExtWatchRule) WatchBatchPolicy {
	if rule.WakePolicy == nil {
		return WatchBatchPolicy{}
	}
	return rule.WakePolicy.Batch
}

// normalizeWatchWakePolicy validates and fills defaults. When explicit is
// false a policy on a rule that no longer replies to messages is cleared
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
	if (mode == watchBatchModeQuiet || p.Quota.Max != 0) && !eligible && explicit {
		if parseWatchSemanticConfig(sem).isReaction() {
			return errors.New("回表情不支持合批和回复额度")
		}
		return fmt.Errorf("合批和回复额度只适用于消息回复规则")
	}
	if !eligible {
		mode = watchBatchModeOff
		p.Quota = WatchQuotaPolicy{}
	}
	if err := normalizeWatchQuota(&p.Quota); err != nil {
		return err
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
	p.Batch.Quiet = formatWholeSeconds(quiet)
	p.Batch.MaxWait = formatWholeSeconds(maxWait)
	return nil
}

func watchBatchTiming(rule *ExtWatchRule) (quiet, maxWait time.Duration, ok bool) {
	if rule == nil || rule.WakePolicy == nil {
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
