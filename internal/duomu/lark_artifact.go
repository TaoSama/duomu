package duomu

import (
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"regexp"
	"strings"
)

const (
	larkProvider       = "feishu"
	larkAppLinkBase    = "https://applink.feishu.cn/client/docs/open?url="
	maxLarkURL         = 4096
	maxLarkShares      = 50
	maxLarkExternalSet = 50
)

var larkObjectToken = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

var larkObjectKinds = map[string]struct{ kind, name string }{
	"docx":      {"docx", "飞书文档"},
	"docs":      {"doc", "飞书文档"},
	"sheets":    {"sheet", "电子表格"},
	"base":      {"bitable", "多维表格"},
	"wiki":      {"wiki", "知识库"},
	"slides":    {"slides", "幻灯片"},
	"mindnotes": {"mindnote", "思维笔记"},
	"file":      {"file", "云文件"},
}

type larkArtifactShare struct {
	ID            string `json:"id"`
	URL           string `json:"url"`
	BrowserURL    string `json:"browser_url"`
	AppURL        string `json:"app_url"`
	DesktopAppURL string `json:"desktop_app_url"`
}

type larkArtifactRef struct {
	groupRead                       bool // a policy check must not grant reader access or open hidden tabs
	id, kind, token, canonical, key string
	share                           larkArtifactShare
}

func larkHostAllowed(host string) bool {
	host = strings.ToLower(host)
	for _, domain := range []string{"feishu.cn", "larkoffice.com", "larksuite.com"} {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return true
		}
	}
	return false
}

func parseLarkArtifact(raw string) (larkArtifactRef, bool) {
	raw = strings.Trim(strings.TrimSpace(raw), "<>")
	if len(raw) == 0 || len(raw) > maxLarkURL || strings.ContainsAny(raw, "\\\x00\r\n") {
		return larkArtifactRef{}, false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Host == "" || u.Opaque != "" {
		return larkArtifactRef{}, false
	}
	if port := u.Port(); port != "" && port != "443" {
		return larkArtifactRef{}, false
	}
	host := strings.ToLower(u.Hostname())
	if !larkHostAllowed(host) || strings.Contains(host, "..") {
		return larkArtifactRef{}, false
	}
	parts := strings.Split(strings.Trim(u.EscapedPath(), "/"), "/")
	if len(parts) != 2 {
		return larkArtifactRef{}, false
	}
	kind, token := strings.ToLower(parts[0]), parts[1]
	spec, ok := larkObjectKinds[kind]
	if !ok || !larkObjectToken.MatchString(token) || token != u.Path[strings.LastIndex(u.Path, "/")+1:] {
		return larkArtifactRef{}, false
	}
	canonical := "https://" + host + "/" + kind + "/" + token
	identity := larkProvider + "\n" + canonical
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return larkArtifactRef{}, false
	}
	location := canonical
	for key := range q {
		if strings.HasPrefix(strings.ToLower(key), "utm_") {
			q.Del(key)
		}
	}
	if len(q) > 0 {
		location += "?" + q.Encode()
	}
	location += "#" + u.Fragment
	return larkArtifactRef{
		id: "lark-" + larkArtifactDigest(identity), kind: spec.kind, token: token,
		canonical: canonical, key: identity,
		share: larkArtifactShare{
			ID: "shr-" + larkArtifactDigest(location), URL: raw, BrowserURL: larkJumpURL(raw),
			AppURL: larkAppLinkBase + url.QueryEscape(raw), DesktopAppURL: raw,
		},
	}, true
}

func larkArtifactDigest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:16])
}

func (a *deliveryArtifacts) addLarkReference(raw string) bool {
	ref, ok := parseLarkArtifact(raw)
	if !ok {
		return false
	}
	if i, found := a.larkSeen[ref.key]; found {
		item := &a.external[i]
		for _, share := range item.Shares {
			if share.ID == ref.share.ID {
				return true
			}
		}
		if len(item.Shares) < maxLarkShares {
			item.Shares = append(item.Shares, ref.share)
			item.URL = ref.share.URL
		}
		return true
	}
	if len(a.external) >= maxLarkExternalSet {
		return true
	}
	a.larkSeen[ref.key] = len(a.external)
	item := deliveryArtifact{
		ID: ref.id, Name: larkKindName(ref.kind), Kind: ref.kind, URL: ref.share.URL,
		Provider: larkProvider, ExternalType: ref.kind, ExternalToken: ref.token,
		CanonicalURL: ref.canonical, Shares: []larkArtifactShare{ref.share},
	}
	a.external = append(a.external, item)
	return true
}

func larkKindName(kind string) string {
	for _, spec := range larkObjectKinds {
		if spec.kind == kind {
			return spec.name
		}
	}
	return "飞书链接"
}

func (s *Server) larkArtifactsEnabled() bool {
	extHost := s.currentExt()
	if s == nil || extHost == nil {
		return false
	}
	extHost.mu.Lock()
	defer extHost.mu.Unlock()
	return extHost.cat[larkxID] != nil && s.currentExt().settingLocked(larkxID).Enabled
}

func (s *Server) gateLarkArtifacts(result *taskDelivery) {
	if result != nil && !s.larkArtifactsEnabled() {
		// An explicit empty array clears labels cached by an older response;
		// an omitted or null field would let a merging client retain them.
		result.ExternalArtifacts = []deliveryArtifact{}
	}
}
