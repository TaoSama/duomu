package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Claude Code pointed at another endpoint (ANTHROPIC_BASE_URL together with
// ANTHROPIC_AUTH_TOKEN) reads usage from that endpoint's /me/usage: the
// account it marks current for the latest live session is this machine's
// Claude account. Without that pair, without the path (404) or without a
// current account, the official usage reading stays as it is.

const (
	claudeEndpointTTL      = 10 * time.Minute
	claudeEndpointProvider = "claude-endpoint"
)

type claudeEndpoint struct {
	baseURL string
	token   string
}

type claudeMeUsageResp struct {
	Accounts []struct {
		AccountID string `json:"account_id"`
		Plan      string `json:"plan"`
		PlanRaw   string `json:"plan_raw"`
		Current   bool   `json:"current"`
		Windows   []struct {
			Kind        string  `json:"kind"`
			Scope       string  `json:"scope"`
			ScopedModel string  `json:"scoped_model"`
			UsedRatio   float64 `json:"used_ratio"` // 0..1
			ResetsAt    string  `json:"resets_at"`
			CheckedAt   string  `json:"checked_at"`
		} `json:"windows"`
	} `json:"accounts"`
}

// claudeEndpoint reports the endpoint Claude Code uses on this machine, when
// it sets both values and its /me/usage hasn't answered 404. Reading them
// runs the interactive shell, so that happens in the background: until the first
// read lands the official reading stands, and a failed read is retried.
func (c *subUsageCollector) claudeEndpoint() (claudeEndpoint, bool) {
	if c.claudeEnvFn == nil {
		return claudeEndpoint{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.claudeEPRead && (c.claudeEPAt.IsZero() || c.now().Sub(c.claudeEPAt) >= claudeEndpointTTL) {
		c.claudeEPRead = true
		go c.readClaudeEndpoint()
	}
	ep := c.claudeEP
	return ep, ep.baseURL != "" && ep.token != "" && ep.baseURL != c.claudeMeGone
}

func (c *subUsageCollector) readClaudeEndpoint() {
	env, ok := c.claudeEnvFn(context.Background())
	c.mu.Lock()
	defer c.mu.Unlock()
	c.claudeEPRead = false
	if ok {
		c.claudeEP = claudeEndpoint{
			baseURL: strings.TrimRight(strings.TrimSpace(env["ANTHROPIC_BASE_URL"]), "/"),
			token:   strings.TrimSpace(env["ANTHROPIC_AUTH_TOKEN"]),
		}
		c.claudeEPAt = c.now()
	}
}

// claudeEndpointLive: the endpoint is set and a live session can be asked about.
func (c *subUsageCollector) claudeEndpointLive() (claudeEndpoint, string, bool) {
	ep, ok := c.claudeEndpoint()
	if !ok || c.claudeSessionFn == nil {
		return claudeEndpoint{}, "", false
	}
	session := c.claudeSessionFn()
	return ep, session, session != ""
}

// probeClaudeEndpoint reads only the endpoint so the hub can group official
// accounts normally whenever the endpoint has nothing for the live session.
func (c *subUsageCollector) probeClaudeEndpoint(ctx context.Context) subUsageProbeResult {
	ep, session, ok := c.claudeEndpointLive()
	if !ok {
		return subUsageProbeResult{Skip: true}
	}
	acct := &subUsageAccount{Provider: "claude", Status: "ok"}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ep.baseURL+"/me/usage", nil)
	if err != nil {
		acct.Status = "error"
		acct.Error = "构造查询请求失败"
		return subUsageProbeResult{Account: acct}
	}
	req.Header.Set("Authorization", "Bearer "+ep.token)
	req.Header.Set("X-Claude-Code-Session-Id", session)
	req.Header.Set("Accept", "application/json")

	code, hdr, body, err := c.doJSONWithHeaders(ctx, req)
	if err != nil {
		acct.Status = "error"
		acct.Error = "请求用量接口超时或网络不可达"
		return subUsageProbeResult{Account: acct}
	}
	switch {
	case code == http.StatusNotFound || code == http.StatusMethodNotAllowed || code == http.StatusNotImplemented:
		c.mu.Lock()
		c.claudeMeGone = ep.baseURL
		c.mu.Unlock()
		return subUsageProbeResult{Skip: true}
	case code == http.StatusTooManyRequests:
		acct.Status = "error"
		acct.Error = "用量接口请求频率受限，稍后自动重试"
		return subUsageProbeResult{Account: acct, RateLimit: true, RetryAfter: parseRetryAfterSeconds(hdr, c.now())}
	case code < 200 || code >= 300:
		acct.Status = "error"
		acct.Error = fmt.Sprintf("用量接口返回 HTTP %d", code)
		return subUsageProbeResult{Account: acct}
	}

	var resp claudeMeUsageResp
	if err := parseSubUsageJSON(body, &resp); err != nil {
		acct.Status = "error"
		acct.Error = "用量接口返回格式无法解析"
		return subUsageProbeResult{Account: acct}
	}
	for _, a := range resp.Accounts {
		if !a.Current {
			continue
		}
		acct.AccountHash = hashAccountKey("claude", a.AccountID)
		acct.EndpointBinding = &subUsageEndpointBinding{
			Provider: routerEndpointProvider("claude", ep.baseURL), SessionHash: hashAccountKey("session", session), Accounts: len(resp.Accounts),
		}
		acct.Plan = a.Plan
		acct.PlanRaw = a.PlanRaw
		acct.PlanDisplay = formatSubPlanDisplay("claude", a.Plan, a.PlanRaw, "")
		for _, w := range a.Windows {
			win := subUsageWindow{UsedPercent: clampPct(w.UsedRatio * 100), ResetsAt: w.ResetsAt, CheckedAt: w.CheckedAt}
			switch {
			case w.Kind == "five_hour":
				win.Kind, win.Label = "five_hour", "5H"
			case w.Kind == "weekly":
				win.Kind, win.Label = "seven_day", "7D"
			case strings.HasPrefix(w.Kind, "weekly_") && w.Scope == "model" && w.ScopedModel != "":
				m := strings.ToLower(w.ScopedModel)
				win.Kind, win.Label, win.Scope, win.ScopedModel = "seven_day_"+m, w.ScopedModel+" 7D", "model", m
			default:
				continue
			}
			acct.Windows = append(acct.Windows, win)
		}
		markExhaustedAccount(acct, c.now())
		return subUsageProbeResult{Account: acct}
	}
	return subUsageProbeResult{Skip: true}
}

// readClaudeEnv is the environment Claude Code starts with here: this
// process's, as the interactive shell's rc file leaves it, with the settings
// file's env on top. False when the shell couldn't be read.
func readClaudeEnv(ctx context.Context, home string) (map[string]string, bool) {
	env := map[string]string{
		"ANTHROPIC_BASE_URL":   os.Getenv("ANTHROPIC_BASE_URL"),
		"ANTHROPIC_AUTH_TOKEN": os.Getenv("ANTHROPIC_AUTH_TOKEN"),
	}
	// The rc file the aliases live in exports them too; without one there is nothing to read.
	if name, bin, _ := aliasShell(home, loginShell()); isFile(filepath.Join(home, "."+name+"rc")) {
		script := `printf '\002duomu-aliases\002%s\037%s' "$ANTHROPIC_BASE_URL" "$ANTHROPIC_AUTH_TOKEN"; printf '\003duomu-aliases\003'`
		out, err := runShell(ctx, home, bin, script)
		if err != nil {
			return nil, false
		}
		s := string(out)
		i, j := strings.Index(s, aliasBegin), strings.LastIndex(s, aliasEnd)
		if i < 0 || j < i+len(aliasBegin) {
			return nil, false
		}
		base, token, ok := strings.Cut(s[i+len(aliasBegin):j], aliasField)
		if !ok {
			return nil, false
		}
		env["ANTHROPIC_BASE_URL"], env["ANTHROPIC_AUTH_TOKEN"] = base, token
	}
	if b, err := os.ReadFile(filepath.Join(claudeRoot(home), "settings.json")); err == nil {
		var st struct {
			Env map[string]string `json:"env"`
		}
		if json.Unmarshal(b, &st) == nil {
			for k, v := range st.Env {
				env[k] = v
			}
		}
	}
	return env, true
}

// latestClaudeSession is the session ID of the most recently active live
// Claude Code using the default config directory, the one whose settings
// readClaudeEnv reads.
func (s *Server) latestClaudeSession() string {
	var best *claudeReg
	for _, r := range s.claudeRegsIn(claudeRoot(s.home)) {
		if best == nil || r.UpdatedAt > best.UpdatedAt || (r.UpdatedAt == best.UpdatedAt && r.PID > best.PID) {
			best = r
		}
	}
	if best == nil {
		return ""
	}
	return best.SessionID
}

// resolveClaudeEndpoints returns one endpoint result per inventory. A zero
// account lets the machine's unmodified official inventory proceed to grouping.
func (u *subUsageHub) resolveClaudeEndpoints(ctx context.Context, inventories []invTarget, cfg subUsageConfig, fresh bool, now time.Time) []subUsageAccount {
	accounts := make([]subUsageAccount, len(inventories))
	var wg sync.WaitGroup
	for i, r := range inventories {
		if !r.inv.ClaudeEndpoint {
			continue
		}
		wg.Go(func() {
			cand := probeCandidate{
				machineID:      r.node.ID,
				machineName:    r.node.Name,
				local:          r.node.Local,
				claudeEndpoint: true,
				item:           subUsageInventoryItem{Provider: "claude", TokenValid: true},
			}
			key := accountGroupKey(claudeEndpointProvider, "", r.node.ID, false)
			acct := u.resolveUniqueAccount(ctx, key, []probeCandidate{cand}, cfg, fresh, now)
			if acct.Provider != "" && !isHiddenSubAccount(acct) {
				accounts[i] = acct
			}
		})
	}
	wg.Wait()
	return accounts
}
