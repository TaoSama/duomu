package duomu

import (
	"errors"
	"net"
	"net/url"
	"path"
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

var errBadWebURL = errors.New("网页地址要填 https 地址或本机地址，只填到域名，例如 https://home.example.com")

// normalizeWBWebURL checks a site's address as you type it: https, or http on
// this computer, without a path. Empty stays empty.
func normalizeWBWebURL(value any) (string, error) {
	raw, ok := value.(string)
	if !ok {
		return "", errBadWebURL
	}
	if raw = strings.TrimSpace(raw); raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || !httpURL(raw) || u.Hostname() == "" || !wbSiteRoot(u) || (u.Scheme != "https" && !wbLoopback(u)) {
		return "", errBadWebURL
	}
	return u.Scheme + "://" + u.Host, nil
}

func wbSiteRoot(u *url.URL) bool {
	return (u.Path == "/" || u.Path == "") && u.RawPath == "" && !u.ForceQuery && u.RawQuery == "" && u.Fragment == ""
}

func wbLoopback(u *url.URL) bool {
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	return host == "localhost" || strings.HasSuffix(host, ".localhost") || net.ParseIP(host).IsLoopback()
}

// wbHomeAssistantOrigin is the site a web module has to be of: the web address
// if there is one (webFirst), else the address the figures are read from. ""
// pairs nothing.
func wbHomeAssistantOrigin(config map[string]any) (origin string, webFirst bool) {
	if webURL, _ := config[wbHomeAssistantWebURL].(string); webURL != "" { // checked when saved
		return wbOrigin(webURL), true
	}
	baseURL, ok := config["base_url"].(string)
	if !ok || !httpURL(baseURL) {
		return "", false
	}
	base, err := url.Parse(baseURL)
	// A loopback address on the extension computer and one on the browser
	// or hub may point to different instances.
	if err != nil || !wbSiteRoot(base) || wbLoopback(base) {
		return "", false
	}
	return wbOrigin(baseURL), false
}

// Associate the pinned overview with its unique matching web module. The
// browser opens the web module by ID so that its URL, login, and access
// settings are used independently of the extension. Layout reads never
// rewrite the stored module or move its data to another module.
func setWBHomeAssistantWeb(modules []wbModuleView, config map[string]any) {
	origin, webFirst := wbHomeAssistantOrigin(config)
	if origin == "" {
		return
	}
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
		overview.OpenWebID, overview.OpenWebFirst = web.ID, webFirst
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
