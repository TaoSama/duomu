package duomu

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func codexWindowKindLabel(secs int64) (kind, label string) {
	switch {
	case secs <= 0:
		return "five_hour", "5H"
	case secs <= 14400:
		h := max(1, (secs+1800)/3600)
		return "short_hour", fmt.Sprintf("%dH", h)
	case secs <= 21600:
		return "five_hour", "5H"
	case secs <= 93600:
		return "daily", "1D"
	case secs <= 691200:
		return "weekly", "7D"
	default:
		d := max(1, (secs+43200)/86400)
		if d >= 28 && d <= 31 {
			return "monthly", "月"
		}
		return "custom_days", fmt.Sprintf("%dD", d)
	}
}

func (c *subUsageCollector) readCodexLocalAuthStatus(ctx context.Context) (codexAuthFile, bool, subUsageCredState) {
	if ctx != nil && ctx.Err() != nil {
		return codexAuthFile{}, false, credFailed
	}
	var out codexAuthFile
	sawFailure := false
	if b, err := os.ReadFile(filepath.Join(codexRoot(c.home), "auth.json")); err == nil {
		if json.Unmarshal(b, &out) == nil && out.Tokens != nil && strings.TrimSpace(out.Tokens.AccessToken) != "" {
			return out, false, credOK
		}
		sawFailure = true
	} else if !os.IsNotExist(err) {
		sawFailure = true
	}
	if b, st := c.readKeychainServiceWithStatus(ctx, c.readCodexKeychainFn, "Codex Auth"); st == credOK {
		var parsed codexAuthFile
		if json.Unmarshal(b, &parsed) == nil && parsed.Tokens != nil && strings.TrimSpace(parsed.Tokens.AccessToken) != "" {
			return parsed, true, credOK
		}
		sawFailure = true
	} else if st == credFailed {
		sawFailure = true
	}
	if sawFailure {
		return codexAuthFile{}, false, credFailed
	}
	return codexAuthFile{}, false, credMissing
}

func readCodexLocalAuth(ctx context.Context, home string) (codexAuthFile, bool, bool) {
	c := &subUsageCollector{
		home:                       home,
		readCodexKeychainFn:        readLocalKeychainSecret,
		readKeychainSecretStatusFn: readLocalKeychainAccountSecretStatus,
	}
	out, fromKC, st := c.readCodexLocalAuthStatus(ctx)
	return out, fromKC, st == credOK
}

// parseCodexIDTokenClaims decodes only the non-secret JWT payload claims
// (email, plan type, account id) without retaining the token.
func parseCodexIDTokenClaims(idToken string) (email, plan, accountID string) {
	parts := strings.Split(strings.TrimSpace(idToken), ".")
	if len(parts) < 2 {
		return "", "", ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", "", ""
	}
	var claims struct {
		Email string `json:"email"`
		Auth  struct {
			PlanType  string `json:"chatgpt_plan_type"`
			AccountID string `json:"chatgpt_account_id"`
		} `json:"https://api.openai.com/auth"`
	}
	if json.Unmarshal(raw, &claims) != nil {
		return "", "", ""
	}
	return strings.TrimSpace(claims.Email), strings.TrimSpace(claims.Auth.PlanType), strings.TrimSpace(claims.Auth.AccountID)
}

// parseCodexAccessTokenClaims reads only the non-secret exp/plan/account_id
// fields from the JWT payload so expiry can be checked offline before any call.
func parseCodexAccessTokenClaims(accessToken string) (exp time.Time, plan, accountID string) {
	parts := strings.Split(strings.TrimSpace(accessToken), ".")
	if len(parts) < 2 {
		return time.Time{}, "", ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}, "", ""
	}
	var claims struct {
		Exp  int64 `json:"exp"`
		Auth struct {
			PlanType  string `json:"chatgpt_plan_type"`
			AccountID string `json:"chatgpt_account_id"`
		} `json:"https://api.openai.com/auth"`
	}
	if json.Unmarshal(raw, &claims) != nil {
		return time.Time{}, "", ""
	}
	if claims.Exp > 0 {
		exp = time.Unix(claims.Exp, 0).UTC()
	}
	return exp, strings.TrimSpace(claims.Auth.PlanType), strings.TrimSpace(claims.Auth.AccountID)
}
