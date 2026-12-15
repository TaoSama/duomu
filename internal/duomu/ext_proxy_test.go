package duomu

import (
	"slices"
	"strings"
	"testing"
)

func TestNormalizeExtProxy(t *testing.T) {
	for in, want := range map[string]string{
		"":                        "",
		"  ":                      "",
		"direct":                  extProxyDirect,
		" DIRECT ":                extProxyDirect,
		"直连":                      extProxyDirect,
		"http://proxy.example:8118": "http://proxy.example:8118",
		" socks5h://127.0.0.1:1080 ": "socks5h://127.0.0.1:1080",
	} {
		got, err := normalizeExtProxy(in)
		if err != nil || got != want {
			t.Errorf("normalizeExtProxy(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"proxy.example:8118", "ftp://proxy.example:21", "http://", "http//proxy"} {
		if got, err := normalizeExtProxy(bad); err == nil {
			t.Errorf("normalizeExtProxy(%q) = %q; want an error", bad, got)
		}
	}
}

// A proxy of its own reaches the program: a new process, started with it.
func TestExtProxyRestarts(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	startExt(t, h, "fake")
	running := func(proxy string, notPID int) func() bool {
		return func() bool {
			localExtProcs.mu.Lock()
			p := localExtProcs.byID["fake"]
			localExtProcs.mu.Unlock()
			pid := 0
			if st := h.view("fake").Proc; st != nil {
				pid = st.PID
			}
			r := h.run("fake")
			return p != nil && p.hdr.Proxy == proxy && pid != 0 && pid != notPID && r != nil && r.running()
		}
	}
	pid := h.view("fake").Proc.PID
	if _, err := h.configure("fake", func(x *ExtSetting) { x.Proxy = "http://relay:8118" }); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "a new process with its own proxy", running("http://relay:8118", pid))
	pid = h.view("fake").Proc.PID
	if _, err := h.configure("fake", func(x *ExtSetting) { x.Proxy = "" }); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "back to the computer's proxy", running("", pid))
}

func TestExtEnvProxy(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://node-proxy:23456")
	t.Setenv("https_proxy", "http://node-proxy:23456")
	t.Setenv("HTTP_PROXY", "http://node-proxy:23456")
	t.Setenv("http_proxy", "http://node-proxy:23456")
	t.Setenv("NO_PROXY", ".feishu.cn,localhost")
	t.Setenv("no_proxy", ".feishu.cn,localhost")
	t.Setenv("COLLIE_EXT_PASS_ENV", "")
	m := &ExtManifest{ID: "larkx"}
	vars := func(env []string) map[string]string {
		out := map[string]string{}
		for _, kv := range env {
			k, v, _ := strings.Cut(kv, "=")
			out[k] = v
		}
		return out
	}
	proxyKeys := append(slices.Clone(extProxyVars), extNoProxyVars...)

	inherit := vars(extEnv(m, "/d", "/data", "", nil))
	if inherit["HTTPS_PROXY"] != "http://node-proxy:23456" || inherit["NO_PROXY"] != ".feishu.cn,localhost" {
		t.Errorf("no proxy of its own: want the computer's variables, got %v", inherit)
	}

	direct := vars(extEnv(m, "/d", "/data", extProxyDirect, nil))
	for _, k := range proxyKeys {
		if v, ok := direct[k]; ok {
			t.Errorf("direct: %s=%q passed on", k, v)
		}
	}

	own := extEnv(m, "/d", "/data", "http://relay:8118", nil)
	got := vars(own)
	for _, k := range extProxyVars {
		if got[k] != "http://relay:8118" {
			t.Errorf("own proxy: %s=%q, want http://relay:8118", k, got[k])
		}
	}
	for _, k := range extNoProxyVars {
		if got[k] != extProxyNoProxy {
			t.Errorf("own proxy: %s=%q, want %q", k, got[k], extProxyNoProxy)
		}
	}
	for _, k := range proxyKeys {
		n := 0
		for _, kv := range own {
			if strings.HasPrefix(kv, k+"=") {
				n++
			}
		}
		if n != 1 {
			t.Errorf("own proxy: %s set %d times", k, n)
		}
	}
	if got["COLLIE_EXTENSION_ID"] != "larkx" {
		t.Errorf("COLLIE_EXTENSION_ID = %q", got["COLLIE_EXTENSION_ID"])
	}
}
