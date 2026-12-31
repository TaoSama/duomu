package duomu

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/TaoSama/duomu/extensions"
	"github.com/TaoSama/duomu/extensions/wechat"
	"github.com/TaoSama/duomu/internal/extproto"
)

// An extension's manifest, collie-extension.json (extensions/README.md §2).
type ExtManifest struct {
	ManifestVersion int    `json:"manifest_version"`
	ID              string `json:"id"`
	Name            string `json:"name"`
	Label           string `json:"label,omitempty"` // short, where space is tight: 飞书
	Version         string `json:"version"`
	Description     string `json:"description"`
	Warning         string `json:"warning,omitempty"`
	Homepage        string `json:"homepage,omitempty"`
	Icon            string `json:"icon,omitempty"` // a PNG or SVG in the package (ext_icon.go)
	Engines         struct {
		CollieProtocol int `json:"collie_protocol"`
	} `json:"engines"`
	Runtime struct {
		Command json.RawMessage `json:"command,omitempty"` // "path" or {"GOOS-GOARCH": "path"}
		Builtin string          `json:"builtin,omitempty"`
		Args    []string        `json:"args,omitempty"`
		// MemoryLimitMB optionally overrides the default soft memory limit
		// (512 MiB) for this extension; -1 disables the soft limit.
		MemoryLimitMB int `json:"memory_limit_mb,omitempty"`
		// Feature: a part of Duomu itself that 接入 turns on and off; no
		// program runs (built-in catalog only, its id the feature's name).
		Feature string `json:"feature,omitempty"`
	} `json:"runtime"`
	Source *struct {
		Base  string            `json:"base"`  // pinned to a commit
		Files map[string]string `json:"files"` // relative path → sha256
	} `json:"source,omitempty"`
	Requires    []string `json:"requires,omitempty"`
	Contributes struct {
		Connector struct {
			ID           string   `json:"id"`
			Login        string   `json:"login,omitempty"`
			Capabilities []string `json:"capabilities"`
			SendAction   string   `json:"send_action,omitempty"`
			// Actions agents call with `duomu ext do` (§3.6).
			Actions []ExtAction `json:"actions,omitempty"`
		} `json:"connector"`
		Channel struct {
			Format  string   `json:"format"`
			MaxText int      `json:"max_text,omitempty"`
			Kinds   []string `json:"kinds,omitempty"`
			// NoFooter: answers go without Duomu's footer (WeChat: the bot
			// is plainly not you, and the footer only takes room).
			NoFooter bool `json:"no_footer,omitempty"`
		} `json:"channel"`
		// UI is reserved for views an extension draws in Duomu (not used yet).
		UI []json.RawMessage `json:"ui,omitempty"`
		// Workbench: modules the 工作台 shows, as declared (its code reads them).
		Workbench []json.RawMessage `json:"workbench,omitempty"`
	} `json:"contributes"`
	Configuration *ExtConfig `json:"configuration,omitempty"`
	Permissions   struct {
		Network []string `json:"network,omitempty"`
	} `json:"permissions"`
	Defaults struct {
		Enabled       bool   `json:"enabled,omitempty"`       // built-in feature extensions only
		Machine       string `json:"machine,omitempty"`       // hub | router | ask
		Handler       string `json:"handler,omitempty"`       // collie | agent
		Conversations string `json:"conversations,omitempty"` // off | owner
	} `json:"defaults"`

	// Local: found in DUOMU_HOME/ext/<id>/pkg/<version>/ on LocalOn
	// ("" the hub), not compiled in; Duomu doesn't check what it contains.
	Local   bool   `json:"local,omitempty"`
	LocalOn string `json:"local_on,omitempty"`
	// Market: installed from a marketplace repository (ext_market.go).
	Market *ExtMarketRef `json:"market,omitempty"`
	// IconURL: where the hub serves its icon (ext_icon.go).
	IconURL  string `json:"icon_url,omitempty"`
	icon     []byte
	iconType string
}

// declarative: nothing to run as an external process (a built-in feature or a
// 工作台 module): on is enough, no subprocess starts.
func (m *ExtManifest) declarative() bool {
	return m.Runtime.Feature != "" || (len(m.Runtime.Command) == 0 && m.Runtime.Builtin == "" && m.Contributes.Connector.ID == "")
}

const (
	actionWaitDefault = 30
	actionWaitMost    = 600
	machineAsk        = "ask"    // defaults.machine: you pick the computer, there is no default
	machineRouter     = "router" // defaults.machine: where Duomu itself runs
)

func (m *ExtManifest) action(name string) *ExtAction {
	for i := range m.Contributes.Connector.Actions {
		if m.Contributes.Connector.Actions[i].Name == name {
			return &m.Contributes.Connector.Actions[i]
		}
	}
	return nil
}

func (a *ExtAction) wait() time.Duration {
	s := a.TimeoutS
	if s <= 0 {
		s = actionWaitDefault
	}
	return time.Duration(min(s, actionWaitMost)) * time.Second
}

// checkArgs: only the declared params, of their types and choices, and the
// required ones present.
func (a *ExtAction) checkArgs(args map[string]any) error {
	for k, v := range args {
		p, ok := a.Params[k]
		if !ok {
			return fmt.Errorf("%s has no param %q", a.Name, k)
		}
		if s, isStr := v.(string); isStr && p.Type != "string" {
			// --arg k=v from the command line: typed by the param.
			if p.Type == "boolean" && (s == "true" || s == "false") {
				v = s == "true"
			} else if n, err := strconv.ParseInt(s, 10, 64); p.Type == "integer" && err == nil {
				v = float64(n)
			}
			args[k] = v
		}
		if !validConfigValue(p, v) {
			return fmt.Errorf("param %q must be a %s%s", k, p.Type, choices(p))
		}
	}
	for _, k := range a.Required {
		if _, ok := args[k]; !ok {
			return fmt.Errorf("param %q is required", k)
		}
	}
	return nil
}

func choices(p ExtConfigProp) string {
	if len(p.Enum) == 0 {
		return ""
	}
	return " (" + strings.Join(p.Enum, " | ") + ")"
}

// ExtConfig is the configuration form (§6).
type ExtConfig struct {
	Type       string                   `json:"type"`
	Properties map[string]ExtConfigProp `json:"properties"`
}

func (c *ExtConfig) propertyOK(k string) (ExtConfigProp, bool) {
	if c == nil {
		return ExtConfigProp{}, false
	}
	p, ok := c.Properties[k]
	return p, ok
}

// ExtConfigProp is one field of the configuration form (§6).
type ExtConfigProp struct {
	Type        string   `json:"type"`
	Title       string   `json:"title"`
	Description string   `json:"description,omitempty"`
	Default     any      `json:"default,omitempty"`
	Enum        []string `json:"enum,omitempty"`
	Labels      []string `json:"x-labels,omitempty"`
	Placeholder string   `json:"x-placeholder,omitempty"`
	Multiline   bool     `json:"x-multiline,omitempty"`
	// Secret: kept apart from the config, never shown again (§6).
	Secret bool `json:"x-secret,omitempty"`
	// Hide: 收件箱 rules Duomu applies while this switch (a boolean) is on,
	// one or a list, any of them hiding: "muted" hides muted chats,
	// "name:<text>" chats whose name has it, "tag:<tag>" chats the extension
	// tagged so. The program doesn't read it, so changing it restarts nothing.
	Hide hideRules `json:"x-hide,omitempty"`
	// ReadBack: a switch (a boolean) that, on, has chats you read in Duomu
	// marked read in the chat app too (capability read). Duomu's, like Hide.
	ReadBack bool `json:"x-read-back,omitempty"`
	// CollieOnly: a switch the hub applies itself; the extension program never
	// receives it and changing it never restarts the program.
	CollieOnly bool `json:"x-collie-only,omitempty"`
	// UIHidden keeps the property stored and delivered to the program while
	// hiding it from the generic extension settings form, because a dedicated
	// settings page owns it.
	UIHidden bool `json:"x-ui-hidden,omitempty"`
}

// collies: the switch is Duomu's own, not the program's.
func (p ExtConfigProp) collies() bool { return len(p.Hide) > 0 || p.ReadBack || p.CollieOnly }

// hideRules is x-hide: a rule, or a list of them.
type hideRules []string

func (h *hideRules) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil {
		*h = hideRules{one}
		return nil
	}
	return json.Unmarshal(b, (*[]string)(h))
}

func validHide(rule string) bool {
	if rule == hideMuted {
		return true
	}
	for _, prefix := range []string{hideNamePrefix, hideTagPrefix} {
		if rest, ok := strings.CutPrefix(rule, prefix); ok && rest != "" {
			return true
		}
	}
	return false
}

// Compare effective settings so saving a newly added default does not
// restart an older installation. Duomu's own switches stay local.
func (m *ExtManifest) programConfig(cfg map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range m.configWithDefaults(cfg) {
		if m.Runtime.Builtin == "wechat" && k == wechatConversationNameKey {
			continue
		}
		if m.ID == larkxID && k == larkPersonalToneKey {
			continue
		}
		if m.Configuration == nil || !m.Configuration.Properties[k].collies() {
			out[k] = v
		}
	}
	return out
}

// hides: the 收件箱 rules switched on in cfg. A switch never saved (the
// setting is older than the switch) is at its default, as 接入 shows it.
func (m *ExtManifest) hides(cfg map[string]any) []string {
	cfg = m.configWithDefaults(cfg)
	var out []string
	if m.Configuration != nil {
		for k, p := range m.Configuration.Properties {
			if on, _ := cfg[k].(bool); on {
				out = append(out, p.Hide...)
			}
		}
	}
	return out
}

// readBack: a read-back switch is on in cfg (at its default when never saved).
func (m *ExtManifest) readBack(cfg map[string]any) bool {
	if m.Configuration == nil || !m.has(capRead) && !m.has(extproto.CapInboxItemsRead) {
		return false
	}
	cfg = m.configWithDefaults(cfg)
	for k, p := range m.Configuration.Properties {
		if on, _ := cfg[k].(bool); on && p.ReadBack {
			return true
		}
	}
	return false
}

// Connector capabilities (extensions/README.md §2).
const (
	capStatus       = "status"
	capArchive      = "archive"
	capReceive      = "receive"
	capActions      = "actions"
	capHeaderStatus = "header_status"
	capSend         = "send"
	capInterest     = "interest"
	capWorking      = "working"
	capRead         = "read"
	chatSelf        = "self"  // a chat kind: your chat with yourself
	chatGroup       = "group" // a chat kind: a group
)

// featureWorkbench: the 工作台, an extension turned on in 接入.
const (
	featureKB            = "kb"
	featureWorkbench     = "workbench"
	featureSmallModel    = "small-model"
	featurePromptButtons = "prompt-buttons"
)

var extFeatures = map[string]bool{featureKB: true, featureWorkbench: true, featureUsage: true, featureSmallModel: true, featurePromptButtons: true}

var extIDRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// builtinExts are the extensions compiled into duomu: `duomu ext-<name>`.
// A manifest naming a builtin that isn't here is left out of the catalog.
var builtinExts = map[string]func(args []string) int{"wechat": wechat.Main}

func (m *ExtManifest) has(capability string) bool {
	return slices.Contains(m.Contributes.Connector.Capabilities, capability)
}

func (m *ExtManifest) validate() error {
	if m.Configuration != nil {
		for k, p := range m.Configuration.Properties {
			if len(p.Hide) > 0 && (p.Type != "boolean" || slices.ContainsFunc(p.Hide, func(r string) bool { return !validHide(r) })) {
				return fmt.Errorf("config %s: x-hide is a boolean's, %q, %q<text> or %q<tag>", k, hideMuted, hideNamePrefix, hideTagPrefix)
			}
			if p.ReadBack && p.Type != "boolean" {
				return fmt.Errorf("config %s: x-read-back is a boolean's", k)
			}
			if p.Multiline && (p.Type != "string" || len(p.Enum) > 0 || p.Secret) {
				return fmt.Errorf("config %s: x-multiline is for plain strings", k)
			}
			if p.Placeholder != "" && p.Type != "string" {
				return fmt.Errorf("config %s: x-placeholder is a string's", k)
			}
		}
	}
	if m.Defaults.Enabled && m.Runtime.Feature == "" {
		return fmt.Errorf("defaults.enabled is only allowed for built-in feature extensions")
	}
	if m.Runtime.MemoryLimitMB < -1 || m.Runtime.MemoryLimitMB > extMaxMemLimitMB {
		return fmt.Errorf("runtime.memory_limit_mb must be between -1 and %d", extMaxMemLimitMB)
	}
	switch {
	case m.ManifestVersion != 1:
		return fmt.Errorf("manifest_version must be 1")
	case !extIDRe.MatchString(m.ID):
		return fmt.Errorf("bad id %q", m.ID)
	case m.Name == "" || !validExtVersion(m.Version):
		return fmt.Errorf("name and version are required and version must be a single path segment")
	case m.Runtime.Feature != "":
		if !extFeatures[m.Runtime.Feature] || m.ID != m.Runtime.Feature || m.Local || m.Market != nil || len(m.Runtime.Command) > 0 || m.Runtime.Builtin != "" {
			return fmt.Errorf("feature %q: only Duomu's own (%v), built in, under the same id", m.Runtime.Feature, extFeatures)
		}
		for _, a := range m.Contributes.Connector.Actions {
			if !extIDRe.MatchString(strings.ReplaceAll(a.Name, "_", "-")) || a.Description == "" {
				return fmt.Errorf("action %q needs a lower-case name and a description", a.Name)
			}
		}
		if len(m.Contributes.Connector.Actions) > 0 && !m.has(capActions) {
			return fmt.Errorf("actions need the actions capability")
		}
		return nil
	case m.declarative():
		if len(m.Contributes.Workbench) == 0 {
			return fmt.Errorf("an extension without a program must declare contributes.workbench")
		}
		return nil
	case m.Engines.CollieProtocol != extproto.Protocol:
		return fmt.Errorf("speaks protocol %d, duomu speaks %d", m.Engines.CollieProtocol, extproto.Protocol)
	case m.Contributes.Connector.ID == "":
		return fmt.Errorf("contributes.connector.id is required")
	case !m.has(capStatus):
		return fmt.Errorf("the connector must have the status capability")
	case !m.has(capArchive) && !m.has(capReceive) && len(m.Contributes.Connector.Actions) == 0 && !m.has(capHeaderStatus) && !m.has(extproto.CapUsageProvider) && !m.has(capInboxItems) && len(m.workbenchDeclarations()) == 0:
		return fmt.Errorf("the connector needs archive, receive, actions, header_status, usage_provider, inbox_items, or workbench views")
	case (m.has(capArchive) || m.has(capReceive)) && !m.has(capActions) && !m.has(capSend):
		return fmt.Errorf("a connector that receives needs actions or send to answer")
	case (m.has(capArchive) || m.has(capReceive)) && !m.has(capSend) && m.Contributes.Connector.SendAction == "":
		return fmt.Errorf("a connector that answers through actions needs send_action")
	case (m.Runtime.Builtin == "") == (len(m.Runtime.Command) == 0):
		return fmt.Errorf("runtime needs exactly one of command and builtin")
	case len(m.Runtime.Command) > 0 && m.Source == nil && !m.Local && m.Market == nil:
		return fmt.Errorf("a packaged extension needs source")
	}
	if m.Source != nil {
		if !strings.HasPrefix(m.Source.Base, "https://") || !strings.HasSuffix(m.Source.Base, "/") || len(m.Source.Files) == 0 {
			return fmt.Errorf("source needs an https base ending in / and its files")
		}
		for p, sum := range m.Source.Files {
			if !cleanRel(p) || len(sum) != 64 {
				return fmt.Errorf("source file %q needs a clean relative path and a sha256", p)
			}
		}
	}
	if len(m.Runtime.Command) > 0 {
		if _, err := m.command(runtime.GOOS, runtime.GOARCH); err != nil && !strings.Contains(err.Error(), "no program for") {
			return err
		}
	}
	for _, a := range m.Contributes.Connector.Actions {
		if !extIDRe.MatchString(strings.ReplaceAll(a.Name, "_", "-")) || a.Description == "" {
			return fmt.Errorf("action %q needs a lower-case name and a description", a.Name)
		}
		for k, p := range a.Params {
			if p.Type != "string" && p.Type != "integer" && p.Type != "boolean" {
				return fmt.Errorf("action %s param %s: type must be string, integer or boolean", a.Name, k)
			}
		}
		if a.TimeoutS < 0 || a.TimeoutS > actionWaitMost {
			return fmt.Errorf("action %s: timeout_s must be 1–%d", a.Name, actionWaitMost)
		}
	}
	if len(m.Contributes.Connector.Actions) > 0 && !m.has(capActions) {
		return fmt.Errorf("actions need the actions capability")
	}
	return nil
}

// command is the program's path inside the package for a platform.
func (m *ExtManifest) command(goos, goarch string) (string, error) {
	var p string
	if json.Unmarshal(m.Runtime.Command, &p) != nil {
		var per map[string]string
		if err := json.Unmarshal(m.Runtime.Command, &per); err != nil {
			return "", fmt.Errorf("runtime.command must be a path or a map of platforms")
		}
		if p = per[goos+"-"+goarch]; p == "" {
			return "", fmt.Errorf("no program for %s-%s", goos, goarch)
		}
	}
	clean := path.Clean(p)
	if p == "" || path.IsAbs(p) || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("runtime.command %q must stay inside the package", p)
	}
	return clean, nil
}

// configWithDefaults fills in every field the form has.
func (m *ExtManifest) configWithDefaults(set map[string]any) map[string]any {
	out := map[string]any{}
	if m.Configuration != nil {
		for k, p := range m.Configuration.Properties {
			if p.Secret {
				continue
			}
			if v, ok := set[k]; ok && validConfigValue(p, v) {
				out[k] = v
			} else if p.Default != nil {
				out[k] = p.Default
			}
		}
	}
	return out
}

func validConfigValue(p ExtConfigProp, v any) bool {
	switch p.Type {
	case "string":
		s, ok := v.(string)
		return ok && (len(p.Enum) == 0 || slices.Contains(p.Enum, s))
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "integer":
		f, ok := v.(float64)
		return ok && f == float64(int64(f))
	}
	return false
}

func decodeExtManifest(r io.Reader) (*ExtManifest, error) {
	m := &ExtManifest{}
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields() // a misspelled field must not pass unnoticed
	if err := dec.Decode(m); err != nil {
		return nil, err
	}
	if p, ok := m.Configuration.propertyOK(footerColorKey); ok {
		p.UIHidden = true // extensions released before it moved to 唤起与回复 still show it
		m.Configuration.Properties[footerColorKey] = p
	}
	return m, nil
}

const (
	extManifestFile       = "duomu-extension.json"
	legacyExtManifestFile = "collie-extension.json"
)

func resolveManifestPath(dir string) string {
	p := filepath.Join(dir, extManifestFile)
	if _, err := os.Stat(p); err == nil {
		return p
	}
	return filepath.Join(dir, legacyExtManifestFile)
}

// extCatalog reads the manifests compiled in (extensions/*/duomu-extension.json).
func extCatalog() ([]*ExtManifest, error) {
	return readExtCatalog(extensions.Manifests)
}

func readExtCatalog(fsys fs.FS) ([]*ExtManifest, error) {
	var files []string
	seenDir := map[string]bool{}
	for _, name := range []string{extManifestFile, legacyExtManifestFile} {
		matched, err := fs.Glob(fsys, "*/"+name)
		if err != nil {
			return nil, err
		}
		for _, f := range matched {
			dir := path.Dir(f)
			if seenDir[dir] {
				continue
			}
			seenDir[dir] = true
			files = append(files, f)
		}
	}
	var out []*ExtManifest
	for _, f := range files {
		b, err := fs.ReadFile(fsys, f)
		if err != nil {
			return nil, err
		}
		m, err := decodeExtManifest(bytes.NewReader(b))
		if err != nil {
			return nil, fmt.Errorf("%s: %v", f, err)
		}
		if err := m.validate(); err != nil {
			return nil, fmt.Errorf("%s: %v", f, err)
		}
		if dir := path.Dir(f); dir != m.ID {
			return nil, fmt.Errorf("%s: id %q is not its directory", f, m.ID)
		}
		if m.Local {
			return nil, fmt.Errorf("%s: local is set by Duomu, not the manifest", f)
		}
		pkg, err := fs.Sub(fsys, path.Dir(f))
		if err != nil {
			return nil, err
		}
		if err := m.loadIcon(pkg); err != nil {
			return nil, fmt.Errorf("%s: %v", f, err)
		}
		if m.Runtime.Builtin != "" && builtinExts[m.Runtime.Builtin] == nil {
			continue
		}
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}
