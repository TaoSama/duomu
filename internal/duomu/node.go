package duomu

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/hashicorp/yamux"
)

// A node joins this computer to a Duomu hub. It dials out to the hub (so
// laptops behind NAT work, and no port is opened here), keeps one multiplexed
// connection, and serves two kinds of streams the hub opens on it:
//
//	"herdr" — piped straight to this computer's herdr socket
//	"http"  — this computer's own pane API: chat transcripts, screens,
//	          directories, launching agents
//	"ext"   — an extension that runs here (ext_proc.go)
type nodeConfig struct {
	Hub   string   `json:"hub"`
	Hubs  []string `json:"hubs,omitempty"`
	ID    string   `json:"id"`
	Name  string   `json:"name"`
	Token string   `json:"token"`
}

func (c nodeConfig) hubCandidates() []string {
	seen := map[string]bool{}
	var out []string
	add := func(raw string) {
		u := strings.TrimRight(strings.TrimSpace(raw), "/")
		if u != "" && !seen[u] {
			seen[u] = true
			out = append(out, u)
		}
	}
	add(c.Hub)
	for _, h := range c.Hubs {
		add(h)
	}
	return out
}

func nodeConfigPath() string { return filepath.Join(collieDir(), "node.json") }

func loadNodeConfigFrom(dir string) (nodeConfig, bool) {
	var c nodeConfig
	b, err := os.ReadFile(filepath.Join(dir, "node.json"))
	if err != nil || json.Unmarshal(b, &c) != nil || c.Hub == "" || c.Token == "" {
		return c, false
	}
	return c, true
}

func loadNodeConfig() (nodeConfig, bool) {
	return loadNodeConfigFrom(collieDir())
}

func runNode(args []string) {
	home, _ := os.UserHomeDir()
	host, _ := os.Hostname()
	host = strings.TrimSuffix(host, ".local")
	fs := flag.NewFlagSet("node", flag.ExitOnError)
	hub := fs.String("hub", "", "hub address, e.g. http://10.0.0.5:7788")
	code := fs.String("code", "", "pairing code shown by the hub (first time only)")
	name := fs.String("name", host, "how this computer is shown on the hub")
	pairOnly := fs.Bool("pair-only", false, "join the hub and exit (a service runs `duomu node` afterwards)")
	ui := fs.String("ui", duomuEnvOr("UI", defaultLocalUI), "serve the hub's web UI on this computer at this address (off: don't)")
	sock := fs.String("socket", envOr("HERDR_SOCKET_PATH", defaultHerdrSocket(home)), "herdr API socket")
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: duomu node --hub <address> --code <pairing code>   (first time)\n       duomu node                                          (afterwards)\n\n")
		fs.PrintDefaults()
	}
	fs.Parse(args)
	runSelfMigration(selfMigrationOptions{Role: "node", SkipService: *pairOnly})
	dir, err := resolveDataDir(home)
	if err != nil {
		fmt.Fprintln(os.Stderr, "duomu node:", err)
		os.Exit(1)
	}
	os.MkdirAll(dir, 0o700)

	cfg, ok := loadNodeConfigFrom(dir)
	if *code != "" {
		if *hub == "" {
			*hub = cfg.Hub
		}
		if *hub == "" {
			fs.Usage()
			os.Exit(2)
		}
		var err error
		if cfg, err = pairNode(*hub, *code, *name); err != nil {
			fmt.Fprintln(os.Stderr, "配对失败：", err)
			os.Exit(1)
		}
		fmt.Printf("  已加入 %s，这台电脑在 hub 上叫「%s」(%s)\n", cfg.Hub, cfg.Name, cfg.ID)
		if *pairOnly {
			return
		}
	} else if !ok {
		fmt.Fprintln(os.Stderr, "这台电脑还没加入 hub。先在 hub 的「设备 → 连接电脑」里拿到命令，形如：\n  duomu node --hub http://<hub 地址>:7788 --code <配对码>")
		os.Exit(2)
	} else if *hub != "" {
		cfg.Hub = strings.TrimRight(*hub, "/")
	}

	// Without --name, keep the name chosen when this computer joined.
	named := false
	fs.Visit(func(f *flag.Flag) { named = named || f.Name == "name" })
	if !named && cfg.Name != "" {
		*name = cfg.Name
	}

	bin := agentCLIPath(dir)
	srv := &Server{herdr: newHerdr(*sock, host, home), home: home, dataDir: dir, node: true, nodeConfigDir: dir}
	srv.setNodeHubs(cfg.hubCandidates())
	srv.setNodeRestartTarget(cfg.Hub, cfg.Token)
	startRouterDeletionWatch(nodeRouterDir())
	defer stopRouterDeletionWatch(nodeRouterDir())
	defer srv.previews.close()
	srv.herdr.logged = srv.promptLogged
	srv.kbRuntimeNode = &kbOwnerRuntime{root: kbPairedRuntimeRoot(collieDir(), cfg), sources: &kbRemoteSources{node: cfg}}
	if searchDB, err := openNodeSearchDB(filepath.Join(dir, nodeSessionSearchDBFilename)); err != nil {
		srv.sessionSearchInitErr = sanitizeSingleLineHeader(err.Error(), 200)
		log.Printf("search: open local node index: %v", err)
	} else {
		srv.sessionSearchDB = searchDB
		defer func() {
			srv.stopSessionSearchIndexer()
			_ = searchDB.Close()
		}()
	}
	srv.haVoter = newHAVoter(dir)
	api := srv.NodeRoutes()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	srv.startXferHousekeep(ctx, dir)
	srv.startNodeSessionSearchIndexer(ctx)
	var reportService *reportOutboxService
	if service, err := newReportOutboxService(); err != nil {
		log.Printf("report outbox: %v", err)
	} else {
		reportService = service
		go service.run(ctx)
	}
	go maintainCodexCache(ctx)
	nodeUI = startLocalUI(ctx, *ui, cfg.Hub, srv, api)
	publishNodeUI(strings.TrimRight(cfg.Hub, "/"), nodeUI)
	defer publishNodeUI("", "")
	srv.sysmon = startSysmon(ctx, home)
	srv.sysmon.enableMemSnapshots(collieDir(), "node")
	defer clearServiceReady(dir, "node")
	connected := func() {
		markServiceReady(dir, "node")
		if reportService != nil {
			reportService.kick()
		}
	}
	runNodeReconnectLoop(ctx, nodeReconnectLoopOptions{
		hubs: func() []string {
			hubs := srv.getNodeHubs()
			if len(hubs) == 0 {
				return cfg.hubCandidates()
			}
			return hubs
		},
		fallbackHub: cfg.Hub,
		token:       cfg.Token,
		waitResume: func(ctx context.Context) (bool, bool) {
			wasPaused := false
			ok := waitForDialResume(ctx, darkwakePollInterval, func() {
				wasPaused = true
				log.Printf("检测到合盖休眠/DarkWake，暂停连接 hub（等待唤醒）")
			}, func() {
				log.Printf("系统已唤醒，恢复连接 hub")
			})
			return ok, wasPaused
		},
		dialPaused: nodeDialPaused,
		runSession: func(ctx context.Context, hubURL string, onConnect func()) error {
			return runNodeSessionAttempt(ctx, cfg, hubURL, *name, home, bin, *sock, srv, api, onConnect)
		},
		onConnect: connected,
		onRevoked: func(hubURL string) {
			publishNodeUI("", "")
			srv.previews.close()
			fmt.Fprintln(os.Stderr, "hub 拒绝了这台电脑（可能已在设备列表里移除）。重新配对：duomu node --hub", sanitizeHubLogURL(hubURL), "--code <新配对码>")
			os.Exit(1)
		},
	})
}

func runNodeSessionAttempt(ctx context.Context, cfg nodeConfig, hubURL, name, home, bin, sock string, srv *Server, api http.Handler, onConnect func()) error {
	attemptCfg := cfg
	attemptCfg.Hub = hubURL
	srv.setNodeRestartTarget(attemptCfg.Hub, attemptCfg.Token)
	err := nodeSessionForServer(ctx, attemptCfg, name, home, bin, sock, srv, api, func() {
		srv.resetLocalUIConns()
		if onConnect != nil {
			onConnect()
		}
	})
	srv.resetLocalUIConns()
	if srv != nil && srv.kbRuntimeNode != nil {
		srv.kbRuntimeNode.pause()
	}
	return err
}

type nodeReconnectLoopOptions struct {
	hubs        func() []string
	fallbackHub string
	token       string
	waitResume  func(context.Context) (ok bool, wasPaused bool)
	dialPaused  func(context.Context) bool
	runSession  func(ctx context.Context, hubURL string, onConnect func()) error
	onConnect   func()
	onRevoked   func(hubURL string)
	now         func() time.Time
	sleep       func(context.Context, time.Duration) bool
	jitter      func(time.Duration) time.Duration
	logf        func(format string, args ...any)
}

func runNodeReconnectLoop(ctx context.Context, opts nodeReconnectLoopOptions) {
	nowFn := opts.now
	if nowFn == nil {
		nowFn = time.Now
	}
	sleepFn := opts.sleep
	if sleepFn == nil {
		sleepFn = func(ctx context.Context, d time.Duration) bool {
			select {
			case <-ctx.Done():
				return false
			case <-time.After(d):
				return true
			}
		}
	}
	logf := opts.logf
	if logf == nil {
		logf = log.Printf
	}
	state := nodeReconnectState{jitter: opts.jitter}
	for ctx.Err() == nil {
		if opts.waitResume != nil {
			ok, wasPaused := opts.waitResume(ctx)
			if !ok {
				break
			}
			if wasPaused {
				state.reset()
			}
		}
		hubs := opts.hubs()
		attemptHub := state.target(hubs, opts.fallbackHub)
		attemptConnected := false
		start := nowFn()
		err := opts.runSession(ctx, attemptHub, func() {
			attemptConnected = true
			if opts.onConnect != nil {
				opts.onConnect()
			}
		})
		if errors.Is(err, errRevoked) {
			if opts.onRevoked != nil {
				opts.onRevoked(attemptHub)
			}
			return
		}
		if ctx.Err() != nil {
			break
		}
		if opts.dialPaused != nil && opts.dialPaused(ctx) {
			logf("%s", formatNodePausedDisconnectLog(attemptHub, attemptConnected, err, opts.token))
			state.reset()
			continue
		}
		hubs = opts.hubs()
		end := nowFn()
		delay := state.onDisconnect(end, hubs, attemptHub, err, attemptConnected, end.Sub(start))
		nextHub := state.target(hubs, opts.fallbackHub)
		logf("%s", formatNodeReconnectLog(attemptHub, nextHub, attemptConnected, err, opts.token, delay))
		if !sleepFn(ctx, delay) {
			break
		}
	}
}

func pairNode(hub, code, name string) (nodeConfig, error) {
	hub = strings.TrimRight(strings.TrimSpace(hub), "/")
	if !strings.Contains(hub, "://") {
		hub = "http://" + hub
	}
	body, _ := json.Marshal(map[string]string{"code": code, "kind": "machine", "name": name, "os": runtime.GOOS + "/" + runtime.GOARCH})
	client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{Proxy: hubProxy}}
	resp, err := client.Post(hub+"/api/pair", "application/json", bytes.NewReader(body))
	if err != nil {
		return nodeConfig{}, fmt.Errorf("连不上 hub %s：%v", hub, err)
	}
	defer resp.Body.Close()
	var out struct {
		ID    string   `json:"id"`
		Token string   `json:"token"`
		Hubs  []string `json:"hubs"`
		Error string   `json:"error"`
	}
	json.NewDecoder(resp.Body).Decode(&out)
	if resp.StatusCode != 200 || out.Token == "" {
		if out.Error == "" {
			// The hub always explains itself in JSON; a bare status came from
			// something in between (a sandbox egress gateway, a proxy).
			out.Error = resp.Status + "：这不是 hub 的回复，是中间的网关或代理回的"
			if sv := resp.Header.Get("Server"); sv != "" {
				out.Error += "（Server: " + sv + "）"
			}
			out.Error += "。这台机器可能连不到 " + hub + "，试试 curl " + hub + "（能打开 hub 页面才对）"
		}
		return nodeConfig{}, errors.New(out.Error)
	}
	cfg := nodeConfig{Hub: hub, Hubs: out.Hubs, ID: out.ID, Name: name, Token: out.Token}
	b, _ := json.MarshalIndent(cfg, "", "  ")
	if err := os.WriteFile(nodeConfigPath(), b, 0o600); err != nil {
		return cfg, err
	}
	return cfg, nil
}

var errRevoked = errors.New("revoked")

// hubProxy picks the proxy for the hub's address; a variable for tests.
var hubProxy = http.ProxyFromEnvironment

// dialHub opens the TCP connection to the hub at addr, through the HTTP proxy
// the environment names for it (HTTPS_PROXY / HTTP_PROXY, minus NO_PROXY),
// for networks that only reach the internet that way.
func dialHub(ctx context.Context, d *net.Dialer, hub *url.URL, addr string) (net.Conn, error) {
	proxy, err := hubProxy(&http.Request{URL: hub})
	if err != nil {
		return nil, fmt.Errorf("proxy setting: %w", err)
	}
	if proxy == nil {
		return d.DialContext(ctx, "tcp", addr)
	}
	paddr := proxy.Host
	if proxy.Port() == "" {
		port := "80"
		if proxy.Scheme == "https" {
			port = "443"
		}
		paddr = net.JoinHostPort(proxy.Hostname(), port)
	}
	conn, err := d.DialContext(ctx, "tcp", paddr)
	if err != nil {
		return nil, fmt.Errorf("proxy %s: %w", paddr, err)
	}
	if proxy.Scheme == "https" {
		conn = tls.Client(conn, &tls.Config{ServerName: proxy.Hostname()})
	}
	conn.SetDeadline(time.Now().Add(15 * time.Second))
	req := &http.Request{Method: "CONNECT", URL: &url.URL{Opaque: addr}, Host: addr, Header: http.Header{}}
	if pu := proxy.User; pu != nil {
		pw, _ := pu.Password()
		req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(pu.Username()+":"+pw)))
	}
	if err := req.Write(conn); err != nil {
		conn.Close()
		return nil, fmt.Errorf("proxy %s: %w", paddr, err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("proxy %s: %w", paddr, err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		conn.Close()
		return nil, fmt.Errorf("proxy %s: CONNECT %s: %s", paddr, addr, resp.Status)
	}
	conn.SetDeadline(time.Time{})
	if br.Buffered() > 0 {
		return &bufConn{Conn: conn, r: br}, nil
	}
	return conn, nil
}

func nodeSession(ctx context.Context, cfg nodeConfig, name, home, bin, sock string, api http.Handler) error {
	return nodeSessionForServer(ctx, cfg, name, home, bin, sock, nil, api, nil)
}

func nodeSessionWithConnect(ctx context.Context, cfg nodeConfig, name, home, bin, sock string, api http.Handler, onConnect func()) error {
	return nodeSessionForServer(ctx, cfg, name, home, bin, sock, nil, api, onConnect)
}

func nodeSessionForServer(ctx context.Context, cfg nodeConfig, name, home, bin, sock string, srv *Server, api http.Handler, onConnect func()) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(cfg.Hub, "/")+nodeConnectPath, nil)
	if err != nil {
		// Never surface raw url.Error details here: malformed URLs with passwords
		// containing '/', '?', or '#' can embed password fragments in ue.Err
		// (for example `invalid port ":pass" after host`).
		return errors.New("invalid hub url")
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	req.Header.Set("Connection", "Upgrade")
	setDualHeader(req.Header, xferUploadsHeader, "1")
	setDualHeader(req.Header, "X-Duomu-Name", name)
	setDualHeader(req.Header, "X-Duomu-Home", home)
	if hub := strings.TrimRight(strings.TrimSpace(cfg.Hub), "/"); hub != "" {
		setDualHeader(req.Header, "X-Duomu-Hub-URL", hub)
	}
	if srv != nil && strings.TrimSpace(srv.dataDir) != "" {
		setDualHeader(req.Header, "X-Duomu-Data-Dir", strings.TrimSpace(srv.dataDir))
	}
	if realHome := resolveRealHome(home); realHome != "" {
		setDualHeader(req.Header, nodeRealHomeHeader, realHome)
	}
	setDualHeader(req.Header, "X-Duomu-OS", runtime.GOOS+"/"+runtime.GOARCH)
	setDualHeader(req.Header, "X-Duomu-Cores", strconv.Itoa(runtime.NumCPU()))
	setDualHeader(req.Header, "X-Duomu-Bin", bin)
	setDualHeader(req.Header, "X-Duomu-Version", version)
	if ms := currentMigrationStatus(); ms.Migrated {
		req.Header.Set("X-Duomu-Migrated", "1")
	} else if ms.Error != "" {
		req.Header.Set("X-Duomu-Migration-Error", ms.Error)
	}
	setDualHeader(req.Header, nodeDiagnosticsHeader, "1")
	setDualHeader(req.Header, nodeMarketGitHeader, "1")
	setDualHeader(req.Header, nodeDiskScanHeader, "1")
	setDualHeader(req.Header, nodeWBPrivateHeader, "1")
	setDualHeader(req.Header, nodeNativeArchivesHeader, "1")
	setDualHeader(req.Header, autoArchiveCheckHeader, "1")
	setDualHeader(req.Header, nodeSmallModelLocalImagesHeader, "1")
	setDualHeader(req.Header, nodeSmallModelMixedImagesHeader, "1")
	setDualHeader(req.Header, nodeKBModelRouteHeader, "1")
	if srv != nil && srv.sessionSearchDB != nil {
		setDualHeader(req.Header, nodeSessionSearchHeader, "1")
	} else if srv != nil && srv.sessionSearchInitErr != "" {
		setDualHeader(req.Header, nodeSessionSearchErrorHeader, sanitizeSingleLineHeader(srv.sessionSearchInitErr, 200))
	}
	setDualHeader(req.Header, "X-Duomu-Agents", agentsHeader(localAgents(home, true)))
	if nodeUI != "" {
		setDualHeader(req.Header, "X-Duomu-UI", nodeUI)
	}
	conn, err := openNodeTunnel(req, nodeWebSocketUpgrade)
	if errors.Is(err, errNodeUpgradeRequired) {
		conn, err = openNodeTunnel(req, nodeUpgradeProtocol)
	}
	if err != nil {
		return err
	}
	sess, err := yamux.Server(conn, nodeTunnelConfig())
	if err != nil {
		conn.Close()
		return err
	}
	defer sess.Close()
	if srv != nil && srv.kbRuntimeNode != nil {
		srv.kbRuntimeNode.sources.setActiveHub(cfg.Hub)
	}
	log.Printf("已连接 hub %s（本机：%s）", sanitizeHubLogURL(cfg.Hub), name)
	if onConnect != nil {
		onConnect()
	}

	ln := &chanListener{ch: make(chan net.Conn), done: make(chan struct{}), addr: conn.LocalAddr()}
	hs := &http.Server{Handler: kbNodeTunnelHandler(api), ReadHeaderTimeout: 10 * time.Second}
	go hs.Serve(ln)
	defer hs.Close()
	go func() { <-ctx.Done(); sess.Close() }()

	for {
		st, err := sess.Accept()
		if err != nil {
			ln.Close()
			return err
		}
		go func(st net.Conn) {
			kind, err := readLine(st)
			if err != nil {
				st.Close()
				return
			}
			switch kind {
			case nodeStreamHerdr:
				h, err := dialHerdr(context.Background(), sock)
				if err != nil {
					log.Printf("herdr: %v", err)
					st.Close()
					return
				}
				go func() { io.Copy(h, st); h.(*net.UnixConn).CloseWrite() }()
				io.Copy(st, h)
				h.Close()
				st.Close()
			case nodeStreamHTTP:
				select {
				case ln.ch <- st:
				case <-ln.done:
					st.Close()
				}
			case nodeStreamExt:
				localExtProcs.serve(st, collieDir())
			case nodeStreamMarketGit:
				serveMarketGit(ctx, st)
			default:
				st.Close()
			}
		}(st)
	}
}

var errNodeUpgradeRequired = errors.New(nodeUpgradeRequired)

func openNodeTunnel(req *http.Request, upgrade string) (*bufConn, error) {
	req.Header.Set("Upgrade", upgrade)
	req.Header.Del("Sec-WebSocket-Key")
	req.Header.Del("Sec-WebSocket-Version")
	var key string
	if upgrade == nodeWebSocketUpgrade {
		var nonce [16]byte
		rand.Read(nonce[:])
		key = base64.StdEncoding.EncodeToString(nonce[:])
		req.Header.Set("Sec-WebSocket-Key", key)
		req.Header.Set("Sec-WebSocket-Version", "13")
	}

	u := req.URL
	addr := u.Host
	if u.Port() == "" {
		addr = net.JoinHostPort(u.Hostname(), map[string]string{"https": "443"}[u.Scheme])
		if u.Scheme != "https" {
			addr = net.JoinHostPort(u.Hostname(), "80")
		}
	}
	d := net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	conn, err := dialHub(req.Context(), &d, u, addr)
	if err != nil {
		return nil, err
	}
	if u.Scheme == "https" {
		tc := tls.Client(conn, &tls.Config{ServerName: u.Hostname()})
		hctx, cancel := context.WithTimeout(req.Context(), 15*time.Second)
		err = tc.HandshakeContext(hctx)
		cancel()
		if err != nil {
			conn.Close()
			return nil, err
		}
		conn = tc
	}
	conn.SetDeadline(time.Now().Add(15 * time.Second))
	if err := req.Write(conn); err != nil {
		conn.Close()
		return nil, err
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		conn.Close()
		return nil, err
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		defer conn.Close()
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusServiceUnavailable {
			var body struct{ Error, Code string }
			data, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
			if err == nil && json.Unmarshal(data, &body) == nil {
				if resp.StatusCode == http.StatusUnauthorized && body.Error == "unauthorized" {
					return nil, errRevoked
				}
				if resp.StatusCode == http.StatusServiceUnavailable && body.Code == "ha_fenced" {
					return nil, errHubFenced
				}
			}
		}
		// Older hubs explicitly reject unknown upgrade types. Retry once
		// with the old protocol when the hub sends that response.
		if upgrade == nodeWebSocketUpgrade && resp.StatusCode == http.StatusBadRequest {
			var body struct{ Error string }
			if json.NewDecoder(resp.Body).Decode(&body) == nil && body.Error == nodeUpgradeRequired {
				return nil, errNodeUpgradeRequired
			}
		}
		return nil, fmt.Errorf("hub answered %s", resp.Status)
	}
	if upgrade == nodeWebSocketUpgrade &&
		(!strings.EqualFold(resp.Header.Get("Upgrade"), upgrade) || !hasConnectionUpgrade(resp.Header) ||
			resp.Header.Get("Sec-WebSocket-Accept") != nodeWebSocketAccept(key)) {
		conn.Close()
		return nil, errors.New("invalid hub WebSocket handshake")
	}
	conn.SetDeadline(time.Time{})
	return &bufConn{Conn: conn, r: br}, nil
}

// readUnbufferedLine reads one "\n"-terminated line without buffering past it.
func readUnbufferedLine(r io.Reader, limit int, tooLongMsg string) (string, error) {
	var b []byte
	one := make([]byte, 1)
	for len(b) < limit {
		if _, err := r.Read(one); err != nil {
			return "", err
		}
		if one[0] == '\n' {
			return string(b), nil
		}
		b = append(b, one[0])
	}
	return "", errors.New(tooLongMsg)
}

// readLine reads one "\n"-terminated header without buffering past it.
func readLine(c net.Conn) (string, error) {
	return readUnbufferedLine(c, 32, "header too long")
}

// chanListener hands tunnel streams to an http.Server.
type chanListener struct {
	ch   chan net.Conn
	done chan struct{}
	addr net.Addr
}

func (l *chanListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *chanListener) Close() error {
	select {
	case <-l.done:
	default:
		close(l.done)
	}
	return nil
}

func (l *chanListener) Addr() net.Addr { return l.addr }
