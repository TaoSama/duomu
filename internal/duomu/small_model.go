package duomu

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Small-model integration (built-in feature extension "small-model"):
// manages explicit-protocol lightweight LLM providers (OpenAI Chat Completions,
// OpenAI Responses, Anthropic Messages — never implicitly cross-converting
// between protocols), stores API keys strictly in hub-local 0600 files without
// echoing or logging secrets, and implements the Layer-1 IngressSemanticHook
// binary gate for message trigger rules.

const (
	smallModelProtoOpenAIChat        = "openai_chat"
	smallModelProtoOpenAIResponses   = "openai_responses"
	smallModelProtoAnthropicMessages = "anthropic_messages"

	smallModelKVKey            = "small_model_providers"
	smallModelSecretsFilename  = "provider-secrets.json"
	smallModelClassifyTimeout  = 15 * time.Second
	smallModelImagePrepTimeout = 30 * time.Second
	smallModelTestTimeout      = 20 * time.Second
	smallModelFetchTimeout     = 15 * time.Second
	smallModelMaxRespBytes     = 1 << 20 // 1 MiB
	smallModelMaxModels        = 200
	// smallModelDefaultMaxTokens is the shared output token cap for short
	// small-model calls (message classification, connectivity/failover probes,
	// protocol fallback, and shortcut suggestions). Thinking models count
	// reasoning tokens against the same cap as visible text.
	smallModelDefaultMaxTokens = 2048
)

var (
	errSmallModelDisabled        = errors.New("small-model extension is disabled")
	errSmallModelProviderUnbound = errors.New("small-model provider is not bound or was deleted")
	smallModelProviderIDRe       = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,47}$`)
	smallModelRandRead           = rand.Read
)

// SmallModelProvider is one persisted provider entry (never holds the API key).
type SmallModelProvider struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	Protocol     string    `json:"protocol"` // openai_chat | openai_responses | anthropic_messages
	BaseURL      string    `json:"base_url"`
	ProxyURL     string    `json:"proxy_url,omitempty"`
	Models       []string  `json:"models"`
	DefaultModel string    `json:"default_model,omitempty"`
	HasAPIKey    bool      `json:"has_api_key,omitempty"`
	UpdatedAt    time.Time `json:"updated_at,omitzero"`
}

// SmallModelUpsert is the request payload for creating or updating a provider.
type SmallModelUpsert struct {
	ID           string   `json:"id,omitempty"`
	Name         string   `json:"name"`
	Protocol     string   `json:"protocol"`
	BaseURL      string   `json:"base_url"`
	ProxyURL     string   `json:"proxy_url,omitempty"`
	Models       []string `json:"models,omitempty"`
	DefaultModel string   `json:"default_model,omitempty"`
	APIKey       string   `json:"api_key,omitempty"`
	ClearAPIKey  bool     `json:"clear_api_key,omitempty"`
}

// SmallModelTestSpec tests connectivity using a saved provider and/or overrides.
type SmallModelTestSpec struct {
	ProviderID string  `json:"provider_id,omitempty"`
	Protocol   string  `json:"protocol,omitempty"`
	BaseURL    string  `json:"base_url,omitempty"`
	ProxyURL   *string `json:"proxy_url,omitempty"`
	Machine    *string `json:"machine,omitempty"` // operation-level override; never stored on a provider
	Model      string  `json:"model,omitempty"`
	APIKey     string  `json:"api_key,omitempty"`
}

// SmallModelTestResult is the non-secret outcome of a connectivity probe.
type SmallModelTestResult struct {
	OK        bool   `json:"ok"`
	Protocol  string `json:"protocol"`
	Model     string `json:"model"`
	LatencyMs int64  `json:"latency_ms"`
	Reply     string `json:"reply,omitempty"`
	Error     string `json:"error,omitempty"`
}

type smallModelHost struct {
	h                     *extHost
	nodeDataDir           string
	mu                    sync.Mutex
	providers             []SmallModelProvider
	providersUnreadable   bool
	failoverPolicy        SmallModelFailoverPolicy
	failoverRuntime       smallModelFailoverRuntime
	failoverNow           func() time.Time // optional test clock hook
	epochSeq              uint64
	globalEpoch           uint64
	providerEpochs        map[string]uint64
	inFlightPrimaryProbes map[string]uint64
	probeInFlight         map[string]*smallModelProbeFlight
	probeSem              chan struct{}
	httpClient            *http.Client
	proxyClients          map[string]*http.Client
	textOnlyModels        map[string]bool
	localImgCache         *smallModelLocalImageCache
	loadImagesHook        func(context.Context, []string) ([]smallModelImage, int) // optional test hook
	nodeLoadImagesHook    func(context.Context, []string, int) ([]smallModelImage, bool, error)
	classifyTO            time.Duration
	nodePrepTO            time.Duration
}

func (sm *smallModelHost) now() time.Time {
	if sm != nil && sm.failoverNow != nil {
		return sm.failoverNow()
	}
	return time.Now()
}

func (sm *smallModelHost) isModelTextOnly(providerID, model string) bool {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	return sm.textOnlyModels[providerID+"\x00"+model]
}

func (sm *smallModelHost) markModelTextOnly(providerID, model string) {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	ensureMap(&sm.textOnlyModels)
	sm.textOnlyModels[providerID+"\x00"+model] = true
}

func (sm *smallModelHost) clearProviderTextOnlyLocked(providerID string) {
	prefix := providerID + "\x00"
	for k := range sm.textOnlyModels {
		if strings.HasPrefix(k, prefix) {
			delete(sm.textOnlyModels, k)
		}
	}
}

func newSmallModelHost(h *extHost) *smallModelHost {
	sm, err := newSmallModelHostWithMode(h, false)
	if err != nil {
		log.Printf("small-model: load: %v", err)
	}
	return sm
}

func newSmallModelHostWithMode(h *extHost, strictDecode bool) (*smallModelHost, error) {
	sm := &smallModelHost{
		h:          h,
		httpClient: &http.Client{},
		classifyTO: smallModelClassifyTimeout,
	}
	sm.mu.Lock()
	sm.globalEpoch = sm.nextEpochLocked()
	err := sm.loadLockedWithMode(strictDecode)
	sm.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return sm, nil
}

// reloadFromDB drops in-memory provider/failover caches and reloads from the
// newly installed SQLite database (e.g., after HA snapshot restore/failback).
func (sm *smallModelHost) reloadFromDB() {
	if sm == nil {
		return
	}
	sm.mu.Lock()
	defer sm.mu.Unlock()
	sm.globalEpoch = sm.nextEpochLocked()
	sm.providerEpochs = nil
	sm.providers = nil
	sm.textOnlyModels = nil
	sm.inFlightPrimaryProbes = nil
	sm.probeInFlight = nil
	for _, client := range sm.proxyClients {
		client.CloseIdleConnections()
	}
	sm.proxyClients = nil
	sm.loadLocked()
}

func (sm *smallModelHost) loadLocked() {
	if err := sm.loadLockedWithMode(false); err != nil {
		log.Printf("small-model: load: %v", err)
	}
}

func (sm *smallModelHost) loadLockedWithMode(strictDecode bool) error {
	if err := sm.loadFailoverLockedWithMode(strictDecode); err != nil {
		return err
	}
	sm.providersUnreadable = false
	if sm.h == nil || sm.h.store == nil {
		return nil
	}
	raw, err := sm.h.store.readKV(smallModelKVKey)
	if err != nil {
		return fmt.Errorf("read kv %q: %w", smallModelKVKey, err)
	}
	if raw == "" {
		return nil
	}
	var list []SmallModelProvider
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		log.Printf("small-model: unreadable kv %q (preserving on disk): %v", smallModelKVKey, err)
		if strictDecode {
			return fmt.Errorf("decode kv %q: %w", smallModelKVKey, err)
		}
		sm.providersUnreadable = true
		return nil
	}
	for i := range list {
		list[i].HasAPIKey = false
		if list[i].Models == nil {
			list[i].Models = []string{}
		}
	}
	sm.providers = list
	return nil
}

func (sm *smallModelHost) saveProvidersLocked() error {
	if sm.providersUnreadable {
		return fmt.Errorf("refusing to overwrite unreadable kv %q", smallModelKVKey)
	}
	clean := make([]SmallModelProvider, len(sm.providers))
	for i, p := range sm.providers {
		p.HasAPIKey = false // never persist secret indicator as source of truth
		if p.Models == nil {
			p.Models = []string{}
		}
		clean[i] = p
	}
	b, err := json.Marshal(clean)
	if err != nil {
		return err
	}
	return sm.h.store.writeKV(smallModelKVKey, string(b))
}

func (sm *smallModelHost) readSecretsLocked() map[string]string {
	out := map[string]string{}
	b, err := os.ReadFile(smallModelKeysFile(sm.h.home))
	if err != nil {
		return out
	}
	if err := json.Unmarshal(b, &out); err != nil {
		log.Printf("small-model: read provider secrets: %v", err)
	}
	return out
}

func (sm *smallModelHost) writeSecretsLocked(secrets map[string]string) error {
	return writePrivate(smallModelKeysFile(sm.h.home), secrets)
}

func newSmallModelProviderID() (string, error) {
	var b [6]byte
	if _, err := smallModelRandRead(b[:]); err != nil {
		return "", fmt.Errorf("生成提供方 ID 失败: %w", err)
	}
	return "prov_" + hex.EncodeToString(b[:]), nil
}

func cleanModelList(models []string) []string {
	var out []string
	for _, m := range models {
		m = strings.TrimSpace(m)
		if m == "" || len(m) > 160 || strings.IndexFunc(m, unicode.IsControl) >= 0 {
			continue
		}
		if !slices.Contains(out, m) {
			out = append(out, m)
		}
		if len(out) >= smallModelMaxModels {
			break
		}
	}
	if out == nil {
		return []string{}
	}
	return out
}

func (sm *smallModelHost) listProviders() []SmallModelProvider {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	secrets := sm.readSecretsLocked()
	out := make([]SmallModelProvider, len(sm.providers))
	for i, p := range sm.providers {
		cp := p
		cp.Models = slices.Clone(p.Models)
		if cp.Models == nil {
			cp.Models = []string{}
		}
		cp.HasAPIKey = strings.TrimSpace(secrets[p.ID]) != ""
		out[i] = cp
	}
	return out
}

func (sm *smallModelHost) providerWithSecret(id string) (SmallModelProvider, string, bool) {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	for _, p := range sm.providers {
		if p.ID == id {
			secrets := sm.readSecretsLocked()
			cp := p
			cp.Models = slices.Clone(p.Models)
			key := secrets[p.ID]
			cp.HasAPIKey = strings.TrimSpace(key) != ""
			return cp, key, true
		}
	}
	return SmallModelProvider{}, "", false
}

func (sm *smallModelHost) hasProvider(id string) bool {
	if id == "" {
		return false
	}
	sm.mu.Lock()
	defer sm.mu.Unlock()
	for _, p := range sm.providers {
		if p.ID == id {
			return true
		}
	}
	return false
}

// validateModelSelection ensures that when a provider has checked models,
// callers can only pick from that checked list (or default to the provider's
// default/first checked model when model is omitted).
func (sm *smallModelHost) validateModelSelection(providerID, model string) (string, error) {
	if providerID == "" {
		return strings.TrimSpace(model), nil
	}
	prov, _, ok := sm.providerWithSecret(providerID)
	if !ok {
		return strings.TrimSpace(model), nil
	}
	m := strings.TrimSpace(model)
	if len(prov.Models) == 0 {
		return m, nil
	}
	if m == "" {
		if prov.DefaultModel != "" && slices.Contains(prov.Models, prov.DefaultModel) {
			return prov.DefaultModel, nil
		}
		return prov.Models[0], nil
	}
	if !slices.Contains(prov.Models, m) {
		return "", fmt.Errorf("模型 %q 不在提供方「%s」已勾选的模型列表中，请只选择已勾选模型", m, prov.Name)
	}
	return m, nil
}

func (sm *smallModelHost) upsertProvider(in SmallModelUpsert) (SmallModelProvider, error) {
	name := strings.TrimSpace(clip(in.Name, 80))
	if name == "" {
		return SmallModelProvider{}, errors.New("提供方名称不能为空")
	}
	proto := strings.TrimSpace(in.Protocol)
	if !validSmallModelProtocol(proto) {
		return SmallModelProvider{}, fmt.Errorf("不支持的协议类型 %q（仅支持 openai_chat / openai_responses / anthropic_messages）", proto)
	}
	baseURL, err := normalizeSmallModelBaseURL(in.BaseURL)
	if err != nil {
		return SmallModelProvider{}, err
	}
	proxyURL, err := normalizeSmallModelProxyURL(in.ProxyURL)
	if err != nil {
		return SmallModelProvider{}, err
	}
	id := strings.TrimSpace(in.ID)
	if id == "" {
		id, err = newSmallModelProviderID()
		if err != nil {
			return SmallModelProvider{}, err
		}
	} else if !smallModelProviderIDRe.MatchString(id) {
		return SmallModelProvider{}, errors.New("提供方 ID 格式不合法")
	}

	models := cleanModelList(in.Models)
	defModel := strings.TrimSpace(in.DefaultModel)
	if defModel != "" && !slices.Contains(models, defModel) {
		models = append([]string{defModel}, models...)
	}
	if defModel == "" && len(models) > 0 {
		defModel = models[0]
	}

	endpointOrSecretChanged := false
	defer func() { // after sm.mu is released
		if endpointOrSecretChanged && sm.h != nil {
			sm.h.sp.forgetSmallModelProviderAlerts(id)
		}
	}()
	sm.mu.Lock()
	defer sm.mu.Unlock()

	p := SmallModelProvider{
		ID:           id,
		Name:         name,
		Protocol:     proto,
		BaseURL:      baseURL,
		ProxyURL:     proxyURL,
		Models:       models,
		DefaultModel: defModel,
		UpdatedAt:    time.Now(),
	}
	idx := -1
	var prev SmallModelProvider
	for i := range sm.providers {
		if sm.providers[i].ID == id {
			idx = i
			prev = sm.providers[i]
			break
		}
	}
	if idx >= 0 {
		sm.providers[idx] = p
	} else {
		sm.providers = append(sm.providers, p)
	}
	if err := sm.saveProvidersLocked(); err != nil {
		return SmallModelProvider{}, err
	}
	sm.clearProviderTextOnlyLocked(id)

	secrets := sm.readSecretsLocked()
	secretsChanged := false
	if in.ClearAPIKey {
		if _, ok := secrets[id]; ok {
			delete(secrets, id)
			secretsChanged = true
		}
	} else if key := strings.TrimSpace(in.APIKey); key != "" {
		if secrets[id] != key {
			secrets[id] = key
			secretsChanged = true
		}
	}
	if secretsChanged {
		if err := sm.writeSecretsLocked(secrets); err != nil {
			return SmallModelProvider{}, err
		}
	}
	runtimeChanged := false
	endpointOrSecretChanged = idx < 0 || prev.Protocol != p.Protocol || prev.BaseURL != p.BaseURL || prev.ProxyURL != p.ProxyURL || secretsChanged
	if endpointOrSecretChanged {
		sm.bumpProviderEpochLocked(id)
	}
	if idx >= 0 && endpointOrSecretChanged {
		runtimeChanged = sm.clearFailoverRuntimeForProviderLocked(id)
	} else if idx >= 0 && len(p.Models) > 0 {
		runtimeChanged = sm.pruneFailoverRuntimeForProviderModelsLocked(id, p.Models)
	}
	if runtimeChanged {
		if err := sm.saveFailoverRuntimeLocked(); err != nil {
			log.Printf("small-model: save failover runtime after provider upsert: %v", err)
		}
	}
	p.HasAPIKey = strings.TrimSpace(secrets[id]) != ""
	p.Models = slices.Clone(p.Models)
	return p, nil
}

// deleteProvider removes the provider and its local secret. Referencing rules
// keep their provider_id and surface as explicitly unbound — never silently
// reassigned to another gateway.
func (sm *smallModelHost) deleteProvider(id string) (bool, error) {
	sm.mu.Lock()
	idx := -1
	for i := range sm.providers {
		if sm.providers[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		sm.mu.Unlock()
		return false, nil
	}
	sm.providers = slices.Delete(sm.providers, idx, idx+1)
	if err := sm.saveProvidersLocked(); err != nil {
		sm.mu.Unlock()
		return false, err
	}
	sm.clearProviderTextOnlyLocked(id)
	secrets := sm.readSecretsLocked()
	if _, ok := secrets[id]; ok {
		delete(secrets, id)
		if err := sm.writeSecretsLocked(secrets); err != nil {
			sm.mu.Unlock()
			return false, err
		}
	}
	sm.bumpProviderEpochLocked(id)
	if sm.clearFailoverRuntimeForProviderLocked(id) {
		if err := sm.saveFailoverRuntimeLocked(); err != nil {
			log.Printf("small-model: save failover runtime after provider delete: %v", err)
		}
	}
	sm.mu.Unlock()
	if sm.h != nil && sm.h.sp != nil {
		sm.h.sp.forgetSmallModelProviderAlerts(id)
	}
	return true, nil
}
