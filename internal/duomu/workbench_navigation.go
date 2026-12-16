package duomu

import (
	"net"
	"net/url"
	"path"
	"strings"
)

const (
	wbHomeAssistantExtension = "homeassistant"
	wbHomeAssistantView      = wbHomeAssistantExtension + ":overview"
)

// Associate the pinned overview with its unique matching web module. The
// browser opens the web module by ID so that its URL, login, and access
// settings are used independently of the extension. Layout reads never
// rewrite the stored module or move its data to another module.
func setWBHomeAssistantWeb(modules []wbModuleView, configuredURL any) {
	baseURL, ok := configuredURL.(string)
	if !ok || !httpURL(baseURL) {
		return
	}
	base, err := url.Parse(baseURL)
	if err != nil || (base.Path != "/" && base.Path != "") || base.RawPath != "" || base.ForceQuery || base.RawQuery != "" || base.Fragment != "" {
		return
	}
	// A loopback address on the extension computer and one on the browser
	// or hub may point to different instances.
	host := strings.TrimSuffix(strings.ToLower(base.Hostname()), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || net.ParseIP(host).IsLoopback() {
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
	origin := wbOrigin(baseURL)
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
