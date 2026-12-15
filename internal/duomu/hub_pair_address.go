package duomu

import (
	"net"
	"net/netip"
	"net/url"
	"strings"
)

var sharedGatewayIP = netip.MustParsePrefix("100.64.0.0/10")

func isPublicHTTPSOrigin(base *url.URL) bool {
	if base.Scheme != "https" || base.Hostname() == "" || base.User != nil ||
		base.RawQuery != "" || base.ForceQuery || base.Fragment != "" || strings.Trim(base.Path, "/") != "" {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(base.Hostname(), "."))
	if ip := net.ParseIP(host); ip != nil {
		addr := netip.AddrFrom16([16]byte(ip)).Unmap()
		return ip.IsGlobalUnicast() && !ip.IsPrivate() && !sharedGatewayIP.Contains(addr)
	}
	return strings.Contains(host, ".") && !strings.HasSuffix(host, ".localhost") && !strings.HasSuffix(host, ".ts.net")
}

func (s *Server) pairingHTTPSAddress() string {
	for _, raw := range s.publicURLs {
		addr := strings.TrimRight(strings.TrimSpace(raw), "/")
		base, err := url.Parse(addr)
		if err != nil || !isPublicHTTPSOrigin(base) {
			continue
		}
		host := strings.ToLower(strings.TrimSuffix(base.Hostname(), "."))
		if strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") || strings.HasSuffix(host, ".home.arpa") {
			continue
		}
		return addr
	}
	return ""
}
