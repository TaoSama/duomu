package duomu

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"strings"
	"time"
)

// Which small model writes the day summary, why it cannot, and which of the
// reminders about that the human has closed.

// daySummaryChoice is the small model the human picked for summaries.
type daySummaryChoice struct {
	ProviderID string `json:"provider_id"`
	Model      string `json:"model"`
}

func (sp *Super) daySummaryChoice() (c daySummaryChoice) {
	raw := sp.extHost().store.kv(daySummaryModelKV)
	if raw == "" {
		return c
	}
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		log.Printf("day summary: read the chosen model: %v", err)
	}
	return c
}

// daySummaryModel is what the choice resolves to right now.
type daySummaryModel struct {
	provider      SmallModelProvider
	key, model    string
	missing       string // off | no_provider | no_key | no_model; "" when it can be called
	configuration string // changes whenever the settings do
}

// daySummaryModel never falls back to another provider or model: without a
// valid choice the human is asked to make one.
func (s *Server) daySummaryModel() daySummaryModel {
	extHost := s.currentExt()
	if !extHost.featureOn(featureSmallModel) {
		return daySummaryModel{missing: "off", configuration: "off"}
	}
	providers, choice := extHost.smallModel.listProviders(), s.currentSuper().daySummaryChoice()
	raw, err := json.Marshal([]any{providers, choice})
	if err != nil {
		log.Printf("day summary: read small-model settings: %v", err)
	}
	sum := sha256.Sum256(raw)
	m := daySummaryModel{model: choice.Model, configuration: hex.EncodeToString(sum[:8])}
	var found bool
	m.provider, m.key, found = extHost.smallModel.providerWithSecret(choice.ProviderID)
	switch {
	case len(providers) == 0:
		m.missing = "no_provider"
	case found && !m.provider.HasAPIKey, !slices.ContainsFunc(providers, func(p SmallModelProvider) bool { return p.HasAPIKey }):
		m.missing = "no_key"
	case !found || !slices.Contains(m.provider.Models, choice.Model):
		m.missing = "no_model"
	}
	return m
}

func (sp *Super) daySummaryLang() string {
	if ext := sp.extHost(); ext != nil && ext.store != nil && ext.store.kv(daySummaryLangKV) == "en" {
		return "en"
	}
	return "zh"
}

// daySummaryNotice remembers which reminders the human closed.
type daySummaryNotice struct {
	Config         string    `json:"config,omitempty"` // of the closed "not configured" reminder
	Unconfigured   int       `json:"unconfigured,omitempty"`
	UnconfiguredAt time.Time `json:"unconfigured_at,omitzero"`
	FailedDay      string    `json:"failed_day,omitempty"`
	FailedCode     string    `json:"failed_code,omitempty"`
}

func (sp *Super) loadDaySummaryNotice() (n daySummaryNotice) {
	raw := sp.extHost().store.kv(daySummaryNoticeKV)
	if raw == "" {
		return n
	}
	if err := json.Unmarshal([]byte(raw), &n); err != nil {
		log.Printf("day summary: read closed reminders: %v", err)
	}
	return n
}

func (sp *Super) saveDaySummaryNotice(n daySummaryNotice) error {
	raw, err := json.Marshal(n)
	if err != nil {
		return err
	}
	return sp.extHost().store.writeKV(daySummaryNoticeKV, string(raw))
}

func (n daySummaryNotice) hides(state, code, config string, now time.Time) bool {
	if state == "failed" {
		return n.FailedDay == daySummaryDayAt(now).date && n.FailedCode == code
	}
	if n.Config != config || n.Unconfigured == 0 {
		return false
	}
	return n.Unconfigured > 1 || now.Sub(n.UnconfiguredAt) < daySummaryRemindGap
}

func (n *daySummaryNotice) dismiss(state, code, config string, now time.Time) {
	if state == "failed" {
		n.FailedDay, n.FailedCode = daySummaryDayAt(now).date, code
		return
	}
	if n.Config != config {
		n.Config, n.Unconfigured = config, 0
	}
	n.Unconfigured, n.UnconfiguredAt = n.Unconfigured+1, now
}

func daySummaryFailure(err error) string {
	if errors.Is(err, errDaySummaryReply) {
		return "reply"
	}
	var call *smallModelCallError
	if !errors.As(err, &call) {
		return "other"
	}
	switch call.failure {
	case smallModelCallTimeout, smallModelCallUnattributedTimeout, smallModelCallTunnelTimeout:
		return "timeout"
	case smallModelCallNetwork, smallModelCallTunnelDisconnect:
		return "network"
	case smallModelCallMachineOffline:
		return "offline"
	case smallModelCallModelNotFound:
		return "model"
	case smallModelCallInvalidJSON, smallModelCallInvalidReply, smallModelCallTruncated:
		return "reply"
	}
	switch code := call.httpStatus; {
	case code == 401 || code == 403:
		return "auth"
	case code == 402:
		return "balance"
	case code == 404:
		return "model"
	case code == 408:
		return "timeout"
	case code == 429:
		return "rate"
	case code >= 500:
		return "service"
	}
	return "other"
}

func daySummaryLangOf(raw string) string {
	if strings.HasPrefix(raw, "en") {
		return "en"
	}
	return "zh"
}
