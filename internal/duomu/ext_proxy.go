package duomu

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// An extension's own proxy (接入 → 网络代理), on the computer it runs on: ""
// passes that computer's proxy variables on, extProxyDirect drops them, and a
// URL sends all of its traffic but loopback through that proxy. A computer's
// proxy rules are for Collie's own traffic; one extension may need another way
// out (extensions/README.md §7).

const (
	extProxyDirect  = "direct"
	extProxyNoProxy = "localhost,127.0.0.1,::1"
)

var (
	extProxyVars    = []string{"http_proxy", "https_proxy", "HTTP_PROXY", "HTTPS_PROXY"}
	extNoProxyVars  = []string{"no_proxy", "NO_PROXY"}
	extProxySchemes = []string{"http", "https", "socks5", "socks5h"}
)

// normalizeExtProxy checks what was typed for 网络代理.
func normalizeExtProxy(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	switch strings.ToLower(s) {
	case "":
		return "", nil
	case extProxyDirect, "直连":
		return extProxyDirect, nil
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || !slices.Contains(extProxySchemes, strings.ToLower(u.Scheme)) {
		return "", fmt.Errorf("网络代理写成 http://主机:端口（也支持 https、socks5），填 direct 直连，留空跟随这台电脑")
	}
	return s, nil
}

// extProxyVar: a variable an extension's own proxy replaces.
func extProxyVar(k string) bool {
	return slices.Contains(extProxyVars, k) || slices.Contains(extNoProxyVars, k)
}

// extProxyEnv is what an extension's own proxy sets in its environment.
func extProxyEnv(proxy string) []string {
	if proxy == "" || proxy == extProxyDirect {
		return nil
	}
	var env []string
	for _, k := range extProxyVars {
		env = append(env, k+"="+proxy)
	}
	for _, k := range extNoProxyVars {
		env = append(env, k+"="+extProxyNoProxy)
	}
	return env
}
