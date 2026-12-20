package duomu

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os/exec"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type subUsageCredState uint8

const (
	credMissing subUsageCredState = iota
	credOK
	credFailed
)

func isClaudeOrAgyProvider(prov string) bool {
	return prov == "claude" || prov == claudeEndpointProvider || prov == "antigravity"
}

// isHiddenSubAccount reports whether a Claude or Antigravity account has no
// readable quota (error or expired with no windows/credit) and should be
// omitted from output rather than rendered as a failure card.
func isHiddenSubAccount(a subUsageAccount) bool {
	if a.Provider != "claude" && a.Provider != "antigravity" {
		return false
	}
	return (a.Status == "error" || a.Status == "expired") && len(a.Windows) == 0 && a.Credit == nil
}

func cloneMachineReport(r subUsageMachineReport) subUsageMachineReport {
	out := r
	out.Today = cloneTokenDayStats(r.Today)
	out.Accounts = make([]subUsageAccount, len(r.Accounts))
	for i, a := range r.Accounts {
		out.Accounts[i] = cloneSubAccount(a)
	}
	return out
}

func cloneSubAccount(a subUsageAccount) subUsageAccount {
	out := a
	if len(a.Windows) > 0 {
		out.Windows = append([]subUsageWindow(nil), a.Windows...)
	}
	if a.Credit != nil {
		cp := *a.Credit
		out.Credit = &cp
	}
	if a.EndpointBinding != nil {
		cp := *a.EndpointBinding
		out.EndpointBinding = &cp
	}
	return out
}

func subUsageHTTPClient(timeout time.Duration) *http.Client {
	return subUsageHTTPClientWithProxyFn(timeout, subUsageProxyFunc)
}

func subUsageHTTPClientWithProxyFn(timeout time.Duration, proxyFn func(*http.Request) (*url.URL, error)) *http.Client {
	tr := &http.Transport{
		Proxy:                 proxyFn,
		MaxIdleConns:          8,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: timeout,
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func (c *subUsageCollector) httpClientFor(ctx context.Context) *http.Client {
	proxySpec, _ := ctx.Value(subUsageProxyCtxKey{}).(string)
	if proxySpec == "" {
		return c.client
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.proxyClients == nil {
		c.proxyClients = map[string]*http.Client{}
	}
	if cli, ok := c.proxyClients[proxySpec]; ok {
		return cli
	}
	var proxyFn func(*http.Request) (*url.URL, error)
	if !strings.EqualFold(proxySpec, "direct") {
		u, err := url.Parse(proxySpec)
		if err != nil {
			return c.client
		}
		proxyFn = http.ProxyURL(u)
	}
	cli := subUsageHTTPClientWithProxyFn(subUsageProviderWait, proxyFn)
	if len(c.proxyClients) >= 8 {
		clear(c.proxyClients)
	}
	c.proxyClients[proxySpec] = cli
	return cli
}

func (c *subUsageCollector) doJSONWithHeaders(ctx context.Context, req *http.Request) (int, http.Header, []byte, error) {
	resp, err := c.httpClientFor(ctx).Do(req.WithContext(ctx))
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, subUsageMaxRespBytes))
	if err != nil {
		return resp.StatusCode, resp.Header, nil, err
	}
	return resp.StatusCode, resp.Header, body, nil
}

func parseRetryAfterSeconds(hdr http.Header, now time.Time) int {
	if hdr == nil {
		return 0
	}
	v := strings.TrimSpace(hdr.Get("Retry-After"))
	if v == "" {
		return 0
	}
	if sec, err := strconv.Atoi(v); err == nil && sec > 0 {
		return sec
	}
	if t, err := http.ParseTime(v); err == nil && t.After(now) {
		return int(math.Ceil(t.Sub(now).Seconds()))
	}
	return 0
}

func hashAccountKey(provider, canonical string) string {
	canonical = strings.ToLower(strings.TrimSpace(canonical))
	if canonical == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(provider)) + ":" + canonical))
	return hex.EncodeToString(sum[:8])
}

func clampPct(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

var (
	secretBearerRe = regexp.MustCompile(`(?i)\b(bearer|token)\s+[A-Za-z0-9._\-+/=]{8,}`)
	secretPrefixRe = regexp.MustCompile(`\b(sk-ant-[A-Za-z0-9_\-]{6,}|sk-[A-Za-z0-9_\-]{12,}|ya29\.[A-Za-z0-9._\-]{8,}|eyJ[A-Za-z0-9_\-]{10,}\.[A-Za-z0-9_\-]{10,}(?:\.[A-Za-z0-9_\-]*)?|1//[A-Za-z0-9_\-]{10,})`)
)

// sanitizeSubUsageText strips any accidental credential substrings from error text.
func sanitizeSubUsageText(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	s = secretBearerRe.ReplaceAllString(s, "$1 [redacted]")
	s = secretPrefixRe.ReplaceAllString(s, "[redacted]")
	if len(s) > 160 {
		s = s[:160] + "…"
	}
	return s
}

func parseSubUsageJSON(data []byte, dst any) error {
	if len(data) == 0 {
		return fmt.Errorf("empty response")
	}
	return json.Unmarshal(data, dst)
}

func sameFuncPtr(a, b any) bool {
	if a == nil || b == nil {
		return false
	}
	return reflect.ValueOf(a).Pointer() == reflect.ValueOf(b).Pointer()
}

const darwinErrSecItemNotFound = -25300

func darwinSecurityStderrHasSearchFault(stderr []byte) bool {
	s := strings.TrimSpace(string(stderr))
	if s == "" {
		return false
	}
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.Contains(line, "The specified item could not be found in the keychain") {
			continue
		}
		return true
	}
	return false
}

// darwinKeychainExitState classifies errors from macOS `/usr/bin/security`.
// Apple's `security find-generic-password` collapses search-creation and
// iteration failures into errSecItemNotFound (exit 44), so exit 44 is only
// classified as credMissing when stderr shows no secondary fault AND
// verifyOSStatus (backed by per-keychain SecKeychainGetStatus +
// SecKeychainFindGenericPassword raw OSStatus) confirms errSecItemNotFound
// (-25300). Any other exit code, OSStatus, or probe failure stays credFailed.
func darwinKeychainExitState(err error, verifyOSStatus func() (int, error)) subUsageCredState {
	if err == nil {
		return credOK
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 44 {
		return credFailed
	}
	if darwinSecurityStderrHasSearchFault(exitErr.Stderr) || verifyOSStatus == nil {
		return credFailed
	}
	status, verr := verifyOSStatus()
	if verr != nil {
		return credFailed
	}
	if status == darwinErrSecItemNotFound {
		return credMissing
	}
	return credFailed
}

func (c *subUsageCollector) readKeychainServiceWithStatus(ctx context.Context, fn func(context.Context, string) ([]byte, bool), service string) ([]byte, subUsageCredState) {
	if fn == nil {
		return nil, credMissing
	}
	if ctx != nil && ctx.Err() != nil {
		return nil, credFailed
	}
	if sameFuncPtr(fn, readLocalKeychainSecret) && c.readKeychainSecretStatusFn != nil {
		return c.readKeychainSecretStatusFn(ctx, service, "")
	}
	if b, ok := fn(ctx, service); ok {
		return b, credOK
	}
	if ctx != nil && ctx.Err() != nil {
		return nil, credFailed
	}
	return nil, credMissing
}

func (c *subUsageCollector) readAgyKeychainMetaWithStatus(ctx context.Context, service, account string) (keychainMeta, subUsageCredState) {
	if c.readKeychainMetaFn == nil {
		return keychainMeta{}, credMissing
	}
	if ctx != nil && ctx.Err() != nil {
		return keychainMeta{}, credFailed
	}
	if sameFuncPtr(c.readKeychainMetaFn, readLocalKeychainMeta) && c.readKeychainMetaStatusFn != nil {
		return c.readKeychainMetaStatusFn(ctx, service, account)
	}
	if m, ok := c.readKeychainMetaFn(ctx, service, account); ok {
		return m, credOK
	}
	if ctx != nil && ctx.Err() != nil {
		return keychainMeta{}, credFailed
	}
	return keychainMeta{}, credMissing
}

func (c *subUsageCollector) readAgyKeychainSecretWithStatus(ctx context.Context, service, account string) ([]byte, subUsageCredState) {
	if c.readKeychainSecretFn == nil {
		return nil, credMissing
	}
	if ctx != nil && ctx.Err() != nil {
		return nil, credFailed
	}
	if sameFuncPtr(c.readKeychainSecretFn, readLocalKeychainAccountSecret) && c.readKeychainSecretStatusFn != nil {
		return c.readKeychainSecretStatusFn(ctx, service, account)
	}
	if b, ok := c.readKeychainSecretFn(ctx, service, account); ok {
		return b, credOK
	}
	if ctx != nil && ctx.Err() != nil {
		return nil, credFailed
	}
	return nil, credMissing
}
