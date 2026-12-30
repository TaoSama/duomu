package duomu

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

type RouterAccountMode string

const (
	RouterAccountSingle RouterAccountMode = "single"
	RouterAccountPool   RouterAccountMode = "pool"

	SameAliasRetriesUnlimited = -1
	SameAliasStormCap         = 5
	routerFallbackMaxSlots    = 3
)

type RouterFallbackTarget struct {
	ID                  string            `json:"id"`
	Enabled             bool              `json:"enabled"`
	Kind                string            `json:"kind"`
	Machine             string            `json:"machine,omitempty"`
	Alias               string            `json:"alias,omitempty"`
	Model               string            `json:"model,omitempty"`
	Effort              string            `json:"effort,omitempty"`
	Args                []string          `json:"args,omitempty"`
	AccountMode         RouterAccountMode `json:"account_mode,omitempty"`
	SameAliasMaxRetries int               `json:"same_alias_max_retries,omitempty"`
}

type RouterFailoverPolicy struct {
	Enabled                 bool                   `json:"enabled"`
	PrimaryAccountMode      RouterAccountMode      `json:"primary_account_mode,omitempty"`
	PrimarySameAliasRetries int                    `json:"primary_same_alias_retries,omitempty"`
	BaseCooldownMinutes     int                    `json:"base_cooldown_minutes,omitempty"`
	RespectReset            bool                   `json:"respect_reset"`
	MaxCooldownHours        int                    `json:"max_cooldown_hours,omitempty"`
	AutoRestore             bool                   `json:"auto_restore,omitempty"`
	Chain                   []RouterFallbackTarget `json:"chain,omitempty"`
}

func defaultRouterFailoverPolicy() RouterFailoverPolicy {
	return RouterFailoverPolicy{
		PrimaryAccountMode: RouterAccountSingle, BaseCooldownMinutes: 15,
		RespectReset: true, MaxCooldownHours: 168,
	}
}

func defaultDispatchFailoverPolicy() RouterFailoverPolicy {
	p := defaultRouterFailoverPolicy()
	p.AutoRestore = false
	return p
}

func (p *RouterFailoverPolicy) UnmarshalJSON(data []byte) error {
	type policy RouterFailoverPolicy
	decoded := policy(defaultRouterFailoverPolicy())
	if string(data) == "null" {
		return fmt.Errorf("failover policy must be an object")
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*p = RouterFailoverPolicy(decoded)
	return nil
}

func (p RouterFailoverPolicy) clone() RouterFailoverPolicy {
	p.Chain = slices.Clone(p.Chain)
	for i := range p.Chain {
		p.Chain[i].Args = slices.Clone(p.Chain[i].Args)
	}
	return p
}

func (p *RouterFailoverPolicy) validate() error {
	if !validRouterAccountMode(p.PrimaryAccountMode, p.PrimarySameAliasRetries) {
		return fmt.Errorf("无效的主通道账号模式或重试次数")
	}
	if p.BaseCooldownMinutes < 5 || p.BaseCooldownMinutes > 60 || p.MaxCooldownHours < 24 || p.MaxCooldownHours > 168 {
		return fmt.Errorf("冷却设置超出范围")
	}
	if len(p.Chain) > routerFallbackMaxSlots {
		return fmt.Errorf("最多配置 %d 个备用通道", routerFallbackMaxSlots)
	}
	seen := make(map[string]bool, len(p.Chain))
	for i := range p.Chain {
		slot := &p.Chain[i]
		if slot.ID == "" || !aliasNameRe.MatchString(slot.ID) || seen[slot.ID] {
			return fmt.Errorf("第 %d 个备用通道的标识无效或重复", i+1)
		}
		seen[slot.ID] = true
		if !validRouterAccountMode(slot.AccountMode, slot.SameAliasMaxRetries) {
			return fmt.Errorf("第 %d 个备用通道的账号模式或重试次数无效", i+1)
		}
		kind := kinds[slot.Kind]
		if kind == "" {
			return fmt.Errorf("第 %d 个备用通道需要选择 Agent", i+1)
		}
		slot.Alias = strings.TrimSpace(slot.Alias)
		if slot.Alias != "" {
			if !aliasNameRe.MatchString(slot.Alias) {
				return fmt.Errorf("第 %d 个备用通道的启动别名无效", i+1)
			}
			slot.Model, slot.Args = "", nil
		}
		if !modelNameRe.MatchString(slot.Model) || !modelNameRe.MatchString(slot.Effort) {
			return fmt.Errorf("第 %d 个备用通道的模型或推理强度无效", i+1)
		}
	}
	return nil
}

func (p *RouterFailoverPolicy) validateDispatch() error {
	p.AutoRestore = false
	return p.validate()
}

func validRouterAccountMode(mode RouterAccountMode, retries int) bool {
	switch mode {
	case RouterAccountSingle:
		return retries == 0
	case RouterAccountPool:
		return retries == SameAliasRetriesUnlimited || (retries >= 1 && retries <= 3)
	default:
		return false
	}
}

type routerTargetRef struct {
	SlotID              string            `json:"slot_id,omitempty"`
	Kind                string            `json:"kind"`
	Machine             string            `json:"machine,omitempty"`
	Alias               string            `json:"alias,omitempty"`
	Model               string            `json:"model,omitempty"`
	Effort              string            `json:"effort,omitempty"`
	Args                []string          `json:"args,omitempty"`
	AccountMode         RouterAccountMode `json:"account_mode,omitempty"`
	SameAliasMaxRetries int               `json:"same_alias_max_retries,omitempty"`
}

func primaryRouterTarget(st Settings) routerTargetRef {
	args := st.RouterArgs
	if st.RouterFailover.Enabled && st.RouterAlias != "" {
		args = nil
	}
	return routerTargetRef{
		Kind: st.RouterKind, Machine: st.RouterMachine, Alias: st.RouterAlias,
		Model: st.RouterModel, Effort: st.RouterEffort, Args: args,
		AccountMode: st.RouterFailover.PrimaryAccountMode, SameAliasMaxRetries: st.RouterFailover.PrimarySameAliasRetries,
	}
}

func (s RouterFallbackTarget) target() routerTargetRef {
	return routerTargetRef{
		SlotID: s.ID, Kind: s.Kind, Machine: s.Machine, Alias: s.Alias,
		Model: s.Model, Effort: s.Effort, Args: s.Args,
		AccountMode: s.AccountMode, SameAliasMaxRetries: s.SameAliasMaxRetries,
	}
}

func (t routerTargetRef) key() string {
	return strings.Join([]string{kinds[t.Kind], t.Machine, t.Alias, t.Model}, "|")
}

func (t routerTargetRef) sameLaunch(other routerTargetRef) bool {
	return t.key() == other.key() && t.Effort == other.Effort && slices.Equal(t.Args, other.Args)
}
