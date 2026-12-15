package duomu

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"
)

const (
	diagnosticTimeout       = 10 * time.Second
	diagnosticLimit         = 20 * time.Second
	nodeDiagnosticLimit     = 18 * time.Second
	diagnosticDirectTimeout = 3 * time.Second
	resourceWarn            = 80
	resourceBad             = 90
)

type diagnosticCheck struct {
	ID       string      `json:"id"`
	State    string      `json:"state"`
	Value    string      `json:"value"`
	Sub      string      `json:"sub,omitempty"`
	Evidence [][2]string `json:"evidence,omitempty"`
	Cause    string      `json:"cause,omitempty"`
	Free     *uint64     `json:"free,omitempty"`
}

type diagnosticTarget struct{ id, url string }

var diagnosticCLIs = [...]string{"claude", "codex", "agy"}

var diagnosticTargets = [...]diagnosticTarget{
	{"claude-api", "https://api.anthropic.com"},
	{"codex-api", "https://api.openai.com"},
	{"agy-api", "https://cloudcode-pa.googleapis.com"},
}

func diagnosticProxy(req *http.Request) (*url.URL, bool, error) {
	proxy, err := http.ProxyFromEnvironment(req)
	if err != nil || proxy == nil {
		return nil, false, err
	}
	return diagnosticProxyRoute(proxy), proxy.User != nil, nil
}

func diagnosticProxyRoute(proxy *url.URL) *url.URL {
	// The probe only needs the route. Drop userinfo, path and query before
	// dialing, and keep the same NO_PROXY decisions as Go's HTTP client.
	host := proxy.Host
	if proxy.Port() == "" {
		port := "80"
		switch proxy.Scheme {
		case "https":
			port = "443"
		case "socks5", "socks5h":
			port = "1080"
		}
		host = net.JoinHostPort(proxy.Hostname(), port)
	}
	return &url.URL{Scheme: proxy.Scheme, Host: host}
}

func diagnosticRoute(ctx context.Context, target diagnosticTarget) diagnosticCheck {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, target.url, nil)
	if err != nil {
		return diagnosticCheck{ID: target.id, State: "bad", Value: "检查地址无效"}
	}
	proxy, auth, err := diagnosticProxy(req)
	if err != nil {
		return diagnosticCheck{ID: target.id, State: "warn", Value: "代理配置无效"}
	}
	check := diagnosticCheck{ID: target.id, Sub: req.URL.Host, State: "ok"}
	path := "直连"
	if proxy != nil {
		path = "经代理"
	}
	route := path
	if proxy != nil {
		route += " " + proxy.Host
	}
	check.Evidence = [][2]string{{"请求", "HEAD " + target.url}, {"路径", route}}
	state, value, result, cause := probeDiagnosticHTTP(req, proxy, auth, diagnosticTimeout)
	check.State, check.Value, check.Cause = state, path+" "+value, cause
	check.Evidence = append(check.Evidence, [2]string{"结果", result})
	if cause == "proxy-connect" {
		_, _, directResult, _ := probeDiagnosticHTTP(req, nil, false, diagnosticDirectTimeout)
		check.Evidence = append(check.Evidence, [2]string{"直连对照", directResult})
	}
	return check
}

func probeDiagnosticHTTP(req *http.Request, proxy *url.URL, auth bool, limit time.Duration) (state, value, result, cause string) {
	if auth {
		return "warn", "未测", "代理配置含认证信息，跳过该路径", ""
	}
	ctx, cancel := context.WithTimeout(req.Context(), limit)
	defer cancel()
	transport := &http.Transport{Proxy: http.ProxyURL(proxy), DisableKeepAlives: true}
	var status atomic.Int32
	transport.OnProxyConnectResponse = func(_ context.Context, _ *url.URL, _ *http.Request, resp *http.Response) error {
		status.Store(int32(resp.StatusCode))
		return nil
	}
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	start := time.Now()
	resp, err := client.Do(req.WithContext(ctx))
	elapsed := fmt.Sprintf("%d ms", time.Since(start).Milliseconds())
	if err != nil {
		// Transport errors can contain URLs and server-supplied text. Return
		// only a fixed description or a numeric HTTP status.
		var op *net.OpError
		connectStatus := int(status.Load())
		timeout := fmt.Sprintf("%g s 超时", limit.Seconds())
		switch {
		case connectStatus == http.StatusProxyAuthRequired:
			return "warn", "需要认证", "代理要求认证（HTTP 407）", ""
		case connectStatus != 0 && connectStatus != http.StatusOK:
			return "bad", fmt.Sprintf("HTTP %d", connectStatus), fmt.Sprintf("代理 CONNECT 返回 HTTP %d", connectStatus), "proxy-connect"
		case proxy != nil && (connectStatus == 0 && req.URL.Scheme == "https" && (proxy.Scheme == "http" || proxy.Scheme == "https") ||
			errors.As(err, &op) && op.Op == "proxyconnect"):
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return "bad", timeout, "连接代理" + timeout, "proxy-connect"
			}
			return "bad", "连接失败", "连接代理失败", "proxy-connect"
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			return "bad", timeout, "请求 " + timeout, ""
		default:
			return "bad", "连接失败", "未收到 HTTP 响应", ""
		}
	}
	if err := resp.Body.Close(); err != nil {
		return "bad", "连接中断", "HTTP 响应中断", ""
	}
	result = fmt.Sprintf("HTTP %d，用时 %s", resp.StatusCode, elapsed)
	if resp.StatusCode >= 500 {
		return "bad", fmt.Sprintf("HTTP %d", resp.StatusCode), result, ""
	}
	return "ok", elapsed, result + "（仅测连通）", ""
}

func diagnosticProxyCheck(ctx context.Context, targets []diagnosticTarget) diagnosticCheck {
	check := diagnosticCheck{ID: "proxy", State: "skip", Value: "直连", Sub: "Duomu 进程的代理环境"}
	check.Evidence = [][2]string{{"来源", "HTTPS_PROXY / https_proxy、NO_PROXY / no_proxy"}}
	addresses := map[string]bool{}
	var authRequired bool
	for _, target := range targets {
		req, err := http.NewRequest(http.MethodHead, target.url, nil)
		if err != nil {
			continue
		}
		proxy, auth, err := diagnosticProxy(req)
		if err != nil {
			check.State, check.Value = "warn", "代理配置无效"
			return check
		}
		if proxy != nil && !addresses[proxy.Host] {
			check.Evidence = append(check.Evidence, [2]string{"地址", proxy.Host})
			addresses[proxy.Host] = true
		}
		authRequired = authRequired || auth
	}
	if len(addresses) == 0 {
		check.Evidence = append(check.Evidence, [2]string{"路径", "探测目标均直连"})
		return check
	}
	dial := net.Dialer{Timeout: diagnosticTimeout}
	for addr := range addresses {
		conn, err := dial.DialContext(ctx, "tcp", addr)
		if err != nil {
			check.State, check.Value = "bad", "端口无响应"
			check.Evidence = append(check.Evidence, [2]string{"端口", addr + " · TCP 连接失败"})
			return check
		}
		if err := conn.Close(); err != nil {
			check.State, check.Value = "warn", "连接中断"
			return check
		}
		check.Evidence = append(check.Evidence, [2]string{"端口", addr + " · TCP 可连接"})
	}
	check.State, check.Value = "ok", "端口可达"
	if authRequired {
		check.State, check.Value = "warn", "需要认证"
	}
	return check
}

func diagnosticCLI(ctx context.Context, home, name string) diagnosticCheck {
	path, err := lookupBin(ctx, name, home)
	if err != nil {
		return diagnosticCheck{ID: name, State: "warn", Value: "查找失败",
			Evidence: [][2]string{{"结果", "登录 shell 没有返回命令查找结果"}}}
	}
	if path == "" {
		return diagnosticCheck{ID: name, State: "skip", Value: "没装", Sub: "找不到命令",
			Evidence: [][2]string{{"结果", "PATH、常用安装目录和登录 shell 中均未找到命令"}}}
	}
	check := diagnosticCheck{ID: name, State: "ok", Value: binVersion(ctx, path),
		Evidence: [][2]string{{"路径", path}, {"请求", name + " --version"}}}
	if check.Value == "" {
		check.State, check.Value = "warn", "版本未读到"
	}
	return check
}

func diagnosticResource(id string, used, total uint64, evidence [][2]string) diagnosticCheck {
	check := diagnosticCheck{ID: id, State: "warn", Value: "暂无采样"}
	if total == 0 || used > total {
		return check
	}
	pct := float64(used) * 100 / float64(total)
	free := total - used
	check.State, check.Value, check.Free, check.Evidence = "ok", fmt.Sprintf("%.0f%%", pct), &free, evidence
	if pct >= resourceBad {
		check.State = "bad"
	} else if pct >= resourceWarn {
		check.State = "warn"
	}
	return check
}

func (s *Server) diagnosticResources() (diagnosticCheck, diagnosticCheck) {
	var sample sysSample
	var mounts [][2]string
	if s.sysmon != nil {
		s.sysmon.mu.Lock()
		if ring := s.sysmon.ring; len(ring) > 0 {
			sample = ring[len(ring)-1]
		}
		for _, d := range s.sysmon.disks {
			mounts = append(mounts, [2]string{"卷", fmt.Sprintf("%s %.1f / %.1f GB", d.Mount, float64(d.Used)/(1<<30), float64(d.Total)/(1<<30))})
		}
		s.sysmon.mu.Unlock()
	}
	mem := [][2]string{{"已用", fmt.Sprintf("%.1f / %.1f GB", float64(sample.MemUsed)/(1<<30), float64(sample.MemTotal)/(1<<30))}}
	return diagnosticResource("disk", sample.DiskUsed, sample.DiskTotal, mounts),
		diagnosticResource("memory", sample.MemUsed, sample.MemTotal, mem)
}

func diagnosticVersion(have, latest string) diagnosticCheck {
	if have == "" {
		have = "未知"
	}
	if latest == "" {
		latest = "未知"
	}
	check := diagnosticCheck{ID: "version", State: "ok", Value: "已是最新",
		Sub:      "这台 " + have + " · 最新 " + latest,
		Evidence: [][2]string{{"当前版本", have}, {"最新发布", latest}}}
	switch {
	case outdated(have, latest):
		check.State, check.Value = "warn", "可更新"
	case parseVersion(have) == nil || parseVersion(latest) == nil:
		check.State, check.Value = "skip", "暂无可比较版本"
	case outdated(latest, have):
		check.Value = "当前版本较新"
	}
	return check
}

var diagnosticProbeIDs = func() []string {
	ids := []string{"proxy", "disk", "memory"}
	for _, target := range diagnosticTargets {
		ids = append(ids, target.id)
	}
	return append(ids, diagnosticCLIs[:]...)
}()

func missingDiagnosticChecks(seen map[string]bool, timedOut bool) []diagnosticCheck {
	var missing []diagnosticCheck
	for _, id := range diagnosticProbeIDs {
		if !seen[id] {
			check := diagnosticCheck{ID: id, State: "skip", Value: "节点未上报"}
			if timedOut {
				check.State, check.Value = "warn", "超时"
				check.Evidence = [][2]string{{"结果", "自检到达时间上限，这项尚未完成"}}
			}
			missing = append(missing, check)
		}
	}
	return missing
}

func (s *Server) collectDiagnostics(ctx context.Context) <-chan diagnosticCheck {
	results := make(chan diagnosticCheck, len(diagnosticProbeIDs))
	publish := func(check diagnosticCheck) {
		if ctx.Err() == nil {
			results <- check
		}
	}
	go func() { publish(diagnosticProxyCheck(ctx, diagnosticTargets[:])) }()
	for _, target := range diagnosticTargets {
		go func() { publish(diagnosticRoute(ctx, target)) }()
	}
	for _, name := range diagnosticCLIs {
		go func() { publish(diagnosticCLI(ctx, s.home, name)) }()
	}
	go func() {
		disk, mem := s.diagnosticResources()
		publish(disk)
		publish(mem)
	}()
	return diagnosticResults(ctx, results)
}

func diagnosticResults(ctx context.Context, results <-chan diagnosticCheck) <-chan diagnosticCheck {
	out := make(chan diagnosticCheck, len(diagnosticProbeIDs))
	go func() {
		defer close(out)
		seen := make(map[string]bool)
		emit := func(check diagnosticCheck) {
			seen[check.ID] = true
			out <- check
		}
		for range diagnosticProbeIDs {
			select {
			case check := <-results:
				emit(check)
			case <-ctx.Done():
				if errors.Is(ctx.Err(), context.DeadlineExceeded) {
					// Include results already queued when the deadline fired.
					for range len(results) {
						emit(<-results)
					}
					for _, check := range missingDiagnosticChecks(seen, true) {
						out <- check
					}
				}
				return
			}
		}
	}()
	return out
}
