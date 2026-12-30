package duomu

import (
	"errors"
	"net"
	"net/url"
	"path"
	"strconv"
	"strings"
)

const (
	wbHomeAssistantExtension = "homeassistant"
	wbHomeAssistantView      = wbHomeAssistantExtension + ":overview"
	// The address its web page opens at, when the figures are read from
	// another one. The hub keeps it: the extension program never gets it.
	wbHomeAssistantWebURL = "web_url"

	codeBadWebURL = "bad_web_url"
)

var errBadWebURL = errors.New("网页地址要填 https 地址或本机地址，可以带路径，不带 ? 和 # 后面的内容，例如 https://home.example.com")

// normalizeWBWebURL checks a page's address as you type it: https, or http on
// this computer, without a query. Empty stays empty.
func normalizeWBWebURL(value any) (string, error) {
	raw, ok := value.(string)
	if !ok {
		return "", errBadWebURL
	}
	if raw = strings.TrimSpace(raw); raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || !httpURL(raw) || u.Hostname() == "" || !wbPort(u) || !wbPathOnly(u) || (u.Scheme != "https" && !wbLoopback(u)) {
		return "", errBadWebURL
	}
	return u.Scheme + "://" + u.Host + strings.TrimRight(u.EscapedPath(), "/"), nil
}

// wbPort: a browser opens no address with a port out of range.
func wbPort(u *url.URL) bool {
	if u.Port() == "" {
		return true
	}
	n, err := strconv.ParseUint(u.Port(), 10, 16)
	return err == nil && n > 0
}

func wbPathOnly(u *url.URL) bool {
	return !u.ForceQuery && u.RawQuery == "" && u.Fragment == ""
}

func wbSiteRoot(u *url.URL) bool {
	return (u.Path == "/" || u.Path == "") && u.RawPath == "" && wbPathOnly(u)
}

func wbLoopback(u *url.URL) bool {
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	return host == "localhost" || strings.HasSuffix(host, ".localhost") || net.ParseIP(host).IsLoopback()
}

// wbHomeAssistantOrigin is the site the figures are read from. "" pairs nothing.
func wbHomeAssistantOrigin(config map[string]any) string {
	baseURL, ok := config["base_url"].(string)
	if !ok || !httpURL(baseURL) {
		return ""
	}
	base, err := url.Parse(baseURL)
	// A loopback address on the extension computer and one on the browser
	// or hub may point to different instances.
	if err != nil || !wbSiteRoot(base) || wbLoopback(base) {
		return ""
	}
	return wbOrigin(baseURL)
}

// wbWebAt is the web module an address stands for, whatever its title: the only
// one at that very path or, for a site's root, the only one of that site.
func wbWebAt(modules []wbModuleView, address string) *wbModuleView {
	pagePath := func(raw string) string {
		u, err := url.Parse(raw)
		if err != nil {
			return ""
		}
		return path.Clean("/" + u.Path)
	}
	origin, want := wbOrigin(address), pagePath(address)
	var site, exact []*wbModuleView
	for i := range modules {
		m := &modules[i]
		if m.Kind != wbKindWeb || !httpURL(m.URL) || wbOrigin(m.URL) != origin {
			continue
		}
		site = append(site, m)
		if pagePath(m.URL) == want {
			exact = append(exact, m)
		}
	}
	switch {
	case len(exact) == 1:
		return exact[0]
	case want == "/" && len(site) == 1:
		return site[0]
	}
	return nil
}

// Associate the pinned overview with its unique matching web module. The
// browser opens the web module by ID so that its URL, login, and access
// settings are used independently of the extension. Layout reads never
// rewrite the stored module or move its data to another module.
func setWBHomeAssistantWeb(modules []wbModuleView, config map[string]any) {
	var overview *wbModuleView
	for i := range modules {
		m := &modules[i]
		if m.Kind == wbKindExtension && m.Extension == wbHomeAssistantView && m.ExtView != nil && m.ExtView.ID == "overview" {
			overview = m
			break
		}
	}
	if overview == nil || overview.ExtView.Title == "" {
		return
	}
	if webURL, _ := config[wbHomeAssistantWebURL].(string); webURL != "" { // checked when saved
		overview.OpenWebFirst = true
		if overview.ExtView.State == "disabled" {
			return // no figures to stand for the page
		}
		if web := wbWebAt(modules, webURL); web != nil {
			overview.OpenWebID = web.ID
		}
		return
	}
	origin := wbHomeAssistantOrigin(config)
	if origin == "" {
		return
	}
	var web *wbModuleView
	for i := range modules {
		m := &modules[i]
		if m.Kind != wbKindWeb || !strings.EqualFold(strings.TrimSpace(m.Title), overview.ExtView.Title) ||
			!httpURL(m.URL) || wbOrigin(m.URL) != origin || !wbHomeAssistantDashboard(m.URL) {
			continue
		}
		if web != nil {
			return // multiple dashboards on this instance; keep both entries
		}
		web = m
	}
	if web != nil {
		overview.OpenWebID = web.ID
	}
}

// A reverse proxy can serve multiple applications on the HA origin. Require
// the installation entry point or a conventional Home Assistant dashboard.
func wbHomeAssistantDashboard(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	first, _, _ := strings.Cut(strings.TrimPrefix(path.Clean("/"+u.Path), "/"), "/")
	return first == "" || first == "lovelace" || strings.HasPrefix(first, "dashboard-")
}
