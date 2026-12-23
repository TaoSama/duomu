package duomu

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// Which models (and thinking efforts) each agent can run here, so the human can
// pick from a list instead of typing launch flags. Each agent is asked in its
// own way: Claude Code's settings (a gateway lists its models and what they
// support), Codex's app-server model/list, `agy models`.

type ModelOpt struct {
	ID            string   `json:"id"`
	Label         string   `json:"label,omitempty"`
	Note          string   `json:"note,omitempty"`
	DefaultEffort string   `json:"default_effort,omitempty"`
	Efforts       []string `json:"efforts"` // nil: the kind's efforts; empty: none
	Unconfirmed   bool     `json:"unconfirmed,omitempty"`
	Probed        bool     `json:"probed,omitempty"` // Codex app-server confirmed the model
	synthetic     bool
}

type ModelInfo struct {
	Kind           string     `json:"kind"`
	Models         []ModelOpt `json:"models"`
	Efforts        []string   `json:"efforts"`
	Default        string     `json:"default,omitempty"` // what the agent uses when nothing is chosen
	DefaultEffort  string     `json:"default_effort,omitempty"`
	Stale          bool       `json:"stale,omitempty"`
	Cached         bool       `json:"cached,omitempty"` // serving a prior successful catalog after a failed probe
	ErrorCode      string     `json:"error_code,omitempty"`
	Error          string     `json:"error,omitempty"`
	catalogDefault string
}

var allEfforts = []string{"low", "medium", "high", "xhigh", "max"}

// modelArgs are the launch flags for a model and effort ("" = the agent's own default).
func modelArgs(kind, model, effort string) []string {
	var a []string
	switch kinds[kind] {
	case "codex":
		if model != "" {
			a = append(a, "-m", model)
		}
		if effort != "" {
			a = append(a, "-c", "model_reasoning_effort="+strconvQuote(effort))
		}
	case "claude", "agy":
		if model != "" {
			a = append(a, "--model", model)
		}
		if effort != "" && (kinds[kind] != "agy" || agyTakesEffort(model)) {
			a = append(a, "--effort", effort)
		}
	}
	return a
}

// agyTakesEffort: whether Antigravity takes --effort with this model. It
// refuses to start when the id already names a level ("…-high", kept in
// settings from before models and levels were picked apart) or the model has
// no levels (Claude's). A model it has not listed is left to it to judge.
func agyTakesEffort(model string) bool {
	if model == "" {
		return true
	}
	if _, level := agySplit(model); level != "" {
		return false
	}
	known := false
	for _, v := range agyKnownVariants() {
		if id, level := agySplit(v.ID); id == model {
			if level != "" {
				return true
			}
			known = true
		}
	}
	return !known
}

// bypassArgs: the launch flag that turns off an agent's permission prompts.
func bypassArgs(kind string) []string {
	switch kinds[kind] {
	case "claude", "agy":
		return []string{"--dangerously-skip-permissions"}
	case "codex":
		return []string{"--dangerously-bypass-approvals-and-sandbox"}
	}
	return nil
}

// withBypass adds bypassArgs to args unless permissions are asked for or the
// flag is already there.
func withBypass(args []string, kind string, ask bool) []string {
	if ask {
		return args
	}
	for _, f := range bypassArgs(kind) {
		if !slices.Contains(args, f) {
			args = append(args, f)
		}
	}
	return args
}

func strconvQuote(s string) string { b, _ := json.Marshal(s); return string(b) }

const modelCacheTTL = 10 * time.Minute

type modelCache struct {
	sync.Mutex
	entries map[string]*modelMark
}

type modelMark struct {
	at      time.Time
	tried   time.Time
	info    *ModelInfo
	pending *modelProbe
}

type modelProbe struct {
	done chan struct{}
	info *ModelInfo
}

func (c *modelCache) get(ctx context.Context, kind string, refresh bool, probe func(context.Context) (*ModelInfo, bool)) (*ModelInfo, error) {
	return c.getWithBackoff(ctx, kind, refresh, 0, probe)
}

func (c *modelCache) getWithBackoff(ctx context.Context, key string, refresh bool, backoff time.Duration, probe func(context.Context) (*ModelInfo, bool)) (*ModelInfo, error) {
	c.Lock()
	if c.entries == nil {
		c.entries = make(map[string]*modelMark)
	}
	mk := c.entries[key]
	if mk == nil {
		mk = &modelMark{}
		c.entries[key] = mk
	}
	p := mk.pending
	if p == nil && !refresh && mk.info != nil &&
		((!mk.info.Stale && time.Since(mk.at) < modelCacheTTL) || time.Since(mk.tried) < backoff) {
		info := mk.info
		c.Unlock()
		return info, nil
	}
	if p == nil {
		p = &modelProbe{done: make(chan struct{})}
		mk.pending = p
		go c.fetch(ctx, key, mk, p, probe)
	}
	c.Unlock()
	select {
	case <-p.done:
		return p.info, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *modelCache) invalidate(key string) {
	c.Lock()
	defer c.Unlock()
	delete(c.entries, key)
}

func (c *modelCache) last(key string) *ModelInfo {
	c.Lock()
	defer c.Unlock()
	if mark := c.entries[key]; mark != nil {
		return mark.info
	}
	return nil
}

func (c *modelCache) fetch(ctx context.Context, key string, mk *modelMark, p *modelProbe, probe func(context.Context) (*ModelInfo, bool)) {
	// A browser changing its selection can cancel its own wait. The probe is
	// shared with other requests and has its own deadline.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 25*time.Second)
	defer cancel()
	info, ok := probe(ctx)
	c.Lock()
	defer c.Unlock()
	if info.Models == nil {
		info.Models = []ModelOpt{}
	}
	// A successful degraded reply carries the node's current per-model
	// trust decisions. Keep it with the short retry backoff.
	if ok && info.Stale {
		mk.at = time.Time{}
	} else if ok && len(info.Models) > 0 {
		mk.at = time.Now()
	} else {
		probeErrCode, probeErr := info.ErrorCode, info.Error
		if mk.info != nil && strings.HasSuffix(key, "\x00codex") {
			info = staleCodexLaunchCatalog(mk.info)
		} else if mk.info != nil && (!mk.info.Stale || mk.info.Cached) {
			last := *mk.info
			info = &last
			info.Cached = true
		}
		info.Stale = true
		info.ErrorCode = probeErrCode
		info.Error = probeErr
	}
	mk.info, mk.tried = info, time.Now()
	p.info = info
	mk.pending = nil
	close(p.done)
}

func (s *Server) listModels(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("kind")
	if q == "agy" { // the web app's short name
		q = "antigravity"
	}
	kind := kinds[q]
	if kind == "" {
		writeJSON(w, 400, map[string]any{"error": "unknown agent kind"})
		return
	}
	if r.URL.Query().Get("launch") == "1" {
		writeJSON(w, 200, s.localModelsForLaunch(r.Context(), kind))
		return
	}
	info, err := s.models.get(r.Context(), kind, r.URL.Query().Get("refresh") != "", s.modelProbe(kind))
	if err == nil {
		writeJSON(w, 200, info)
	}
}

func (s *Server) modelProbe(kind string) func(context.Context) (*ModelInfo, bool) {
	return func(ctx context.Context) (*ModelInfo, bool) {
		info := &ModelInfo{Kind: kind, Efforts: allEfforts}
		switch kind {
		case "claude":
			s.claudeModels(info)
		case "codex":
			return info, s.codexModels(ctx, info)
		case "agy":
			return info, s.agyModels(ctx, info)
		}
		return info, true
	}
}

// claudeSettings is the part of Claude Code's settings.json that matters here.
type claudeSettings struct {
	Model              string            `json:"model"`
	Effort             string            `json:"effortLevel"`
	Env                map[string]string `json:"env"`
	AutoCompactWindow  json.RawMessage   `json:"autoCompactWindow"`
	AutoCompactEnabled *bool             `json:"autoCompactEnabled"`
	ModelSettings      map[string]struct {
		AutoCompactWindow json.RawMessage `json:"autoCompactWindow"`
		Effort            string          `json:"effortLevel"`
	} `json:"modelSettings"`
}

func (s *Server) readClaudeSettings() claudeSettings { return claudeSettingsAt(claudeRoot(s.home)) }

// claudeEnv is a variable from Claude's settings, else the process environment.
func (c claudeSettings) env(k string) string {
	if v := c.Env[k]; v != "" {
		return v
	}
	return os.Getenv(k)
}

func (s *Server) claudeModels(info *ModelInfo) {
	claudeModelsFrom(s.readClaudeSettings(), info)
}

func claudeModelsFrom(cfg claudeSettings, info *ModelInfo) {
	info.Default, info.DefaultEffort = cfg.Model, cfg.Effort
	seen := map[string]bool{}
	add := func(o ModelOpt) {
		if o.ID != "" && !seen[o.ID] {
			seen[o.ID] = true
			info.Models = append(info.Models, o)
		}
	}
	// A gateway declares its models and what they support:
	// "model=effort,xhigh_effort,max_effort;other=effort".
	var gw []ModelOpt
	for _, part := range strings.Split(cfg.env("CLAUDE_CODE_MODEL_CAPABILITIES"), ";") {
		id, caps, _ := strings.Cut(strings.TrimSpace(part), "=")
		if id == "" {
			continue
		}
		o := ModelOpt{ID: id, DefaultEffort: cfg.ModelSettings[id].Effort}
		for _, c := range strings.Split(caps, ",") {
			switch strings.TrimSpace(c) {
			case "effort":
				o.Efforts = append(o.Efforts, "low", "medium", "high")
			case "xhigh_effort":
				o.Efforts = append(o.Efforts, "xhigh")
			case "max_effort":
				o.Efforts = append(o.Efforts, "max")
			}
		}
		gw = append(gw, o)
	}
	// Keep aliases first, with the capabilities of their gateway model.
	families := []struct{ id, env string }{{"opus", "ANTHROPIC_DEFAULT_OPUS_MODEL"}, {"sonnet", "ANTHROPIC_DEFAULT_SONNET_MODEL"}, {"haiku", "ANTHROPIC_DEFAULT_HAIKU_MODEL"}}
	for _, a := range families {
		mapped := cfg.env(a.env)
		o := ModelOpt{ID: a.id, Label: aliasLabel(a.id), Note: mapped, DefaultEffort: cfg.ModelSettings[a.id].Effort}
		for _, m := range gw {
			if m.ID == a.id || m.ID == mapped {
				o.Efforts = m.Efforts
				if o.DefaultEffort == "" {
					o.DefaultEffort = m.DefaultEffort
				}
				break
			}
		}
		add(o)
	}
	sort.SliceStable(gw, func(i, j int) bool { return gw[i].ID < gw[j].ID })
	for _, o := range gw {
		add(o)
	}
	for _, a := range families {
		id := a.id + "[1m]"
		if !seen[id] && cfg.Model != id && claudeLongGatewayModel(info, a.id).ID == "" {
			continue
		}
		m := findModelForEffort(info, id)
		if seen[id] {
			i := slices.IndexFunc(info.Models, func(o ModelOpt) bool { return o.ID == id })
			info.Models[i].Efforts = m.Efforts
			continue
		}
		add(ModelOpt{ID: id, Efforts: m.Efforts, DefaultEffort: cmp.Or(cfg.ModelSettings[id].Effort, m.DefaultEffort)})
	}
	if cfg.Model != "" && !seen[cfg.Model] {
		o := ModelOpt{ID: cfg.Model, Label: aliasLabel(cfg.Model), DefaultEffort: cfg.ModelSettings[cfg.Model].Effort}
		m := findModelForEffort(info, cfg.Model)
		o.Efforts, o.DefaultEffort = m.Efforts, cmp.Or(o.DefaultEffort, m.DefaultEffort)
		add(o)
	}
}

var bareAlias = regexp.MustCompile(`^[a-z]+$`)

// aliasLabel names a bare model alias ("fable") the way the built-in ones are
// named; a full model id is shown as it is.
func aliasLabel(id string) string {
	if !bareAlias.MatchString(id) {
		return ""
	}
	return strings.ToUpper(id[:1]) + id[1:]
}

func (s *Server) codexModels(ctx context.Context, info *ModelInfo) bool {
	disk, diskDefault := s.codexDiskModelsWithDefault(info)
	var probedDefault string
	if bin := findBin("codex", s.home); bin != "" {
		info.Models, probedDefault = codexModelListWithDefault(ctx, bin)
	}
	if len(info.Models) == 0 {
		info.Models = disk
		info.catalogDefault = diskDefault
		if info.Default == "" {
			info.Default = diskDefault
		}
		discovered := finishCodexModels(info)
		return discovered && !codexCatalogHasMissingEfforts(disk)
	}
	info.catalogDefault = probedDefault
	if info.Default == "" {
		info.Default = cmp.Or(probedDefault, diskDefault)
	}
	for i, m := range info.Models {
		info.Models[i].Probed = true
		if m.DefaultEffort == "" && len(m.Efforts) > 0 {
			info.Models[i].DefaultEffort = findModel(disk, m.ID).DefaultEffort
		}
	}
	return finishCodexModels(info)
}

func finishCodexModels(info *ModelInfo) bool {
	discovered := len(info.Models) > 0
	if info.Default != "" && findModel(info.Models, info.Default).ID == "" {
		info.Models = append([]ModelOpt{{ID: info.Default, Note: "当前默认", synthetic: true}}, info.Models...)
	}
	codexEfforts(info)
	return discovered
}

// codexEfforts: the agent's levels are what "the default model" offers, as
// each model names its own; a default the list does not know leaves them all.
func codexEfforts(info *ModelInfo) {
	for _, m := range info.Models {
		if m.ID == info.Default && m.Efforts != nil {
			info.Efforts = m.Efforts
			return
		}
	}
	if e := unionEfforts(info.Models); e != nil {
		info.Efforts = e
	}
}

// effortOrder: every thinking level, lowest first.
var effortOrder = []string{"minimal", "low", "medium", "high", "xhigh", "max", "ultra", "persistent"}

// unionEfforts: the levels any of the models offers, in order (nil: none).
func unionEfforts(models []ModelOpt) []string {
	var out []string
	for _, e := range effortOrder {
		for _, m := range models {
			if slices.Contains(m.Efforts, e) {
				out = append(out, e)
				break
			}
		}
	}
	return out
}

// codexModelList asks a short-lived `codex app-server` for its models.
func codexModelList(ctx context.Context, bin string) []ModelOpt {
	models, _ := codexModelListWithDefault(ctx, bin)
	return models
}

func codexModelListWithDefault(ctx context.Context, bin string) ([]ModelOpt, string) {
	raw, err := codexOnce(ctx, bin, "model/list", map[string]any{})
	if err != nil {
		return nil, ""
	}
	return parseCodexModelListWithDefault(raw)
}

func parseCodexModelList(raw []byte) []ModelOpt {
	models, _ := parseCodexModelListWithDefault(raw)
	return models
}

func parseCodexModelListWithDefault(raw []byte) ([]ModelOpt, string) {
	var res struct {
		Data []struct {
			ID            string `json:"id"`
			Model         string `json:"model"`
			Display       string `json:"displayName"`
			Desc          string `json:"description"`
			Hidden        bool   `json:"hidden"`
			IsDefault     bool   `json:"isDefault"`
			DefaultEffort string `json:"defaultReasoningEffort"`
			Efforts       []struct {
				Effort string `json:"reasoningEffort"`
			} `json:"supportedReasoningEfforts"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, ""
	}
	var list []ModelOpt
	var defaultModel string
	for _, d := range res.Data {
		if d.Hidden {
			continue
		}
		id := d.Model
		if id == "" {
			id = d.ID
		}
		if id == "" {
			continue
		}
		if d.IsDefault && defaultModel == "" {
			defaultModel = id
		}
		o := ModelOpt{ID: id, Label: d.Display, Note: d.Desc, DefaultEffort: d.DefaultEffort}
		if d.Efforts != nil {
			o.Efforts = make([]string, 0, len(d.Efforts))
			for _, e := range d.Efforts {
				if e.Effort != "" {
					o.Efforts = append(o.Efforts, e.Effort)
				}
			}
		}
		list = append(list, o)
	}
	return list, defaultModel
}

// findBin locates an agent's program: PATH, the usual install places, then
// the user's login shell (which knows nvm and friends).
var binCache sync.Map

func findBin(name, home string) string {
	if v, ok := binCache.Load(name); ok {
		return v.(string)
	}
	found, err := lookupBin(context.Background(), name, home)
	if err != nil {
		return ""
	}
	if found != "" {
		binCache.Store(name, found)
	}
	return found
}

func lookupBin(ctx context.Context, name, home string) (string, error) {
	found := ""
	if p, err := exec.LookPath(name); err == nil {
		found = p
	}
	for _, d := range []string{".local/bin", ".npm-global/bin", ".bun/bin", "bin"} {
		if found == "" && isFile(filepath.Join(home, d, name)) {
			found = filepath.Join(home, d, name)
		}
	}
	for _, d := range []string{"/opt/homebrew/bin", "/usr/local/bin"} {
		if found == "" && isFile(filepath.Join(d, name)) {
			found = filepath.Join(d, name)
		}
	}
	if found == "" {
		return binInShell(ctx, home, name)
	}
	return found, nil
}
