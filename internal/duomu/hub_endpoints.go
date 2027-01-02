package duomu

import (
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/hashicorp/yamux"
	qrcode "github.com/skip2/go-qrcode"
)

// ---------------------------------------------------------------- hub endpoints

func (s *Server) hubRoutes(mux *http.ServeMux) {
	api := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.auth(h)) }
	mux.HandleFunc("POST /api/pair", s.pair)
	mux.HandleFunc("GET "+nodeConnectPath, s.nodeConnect)
	mux.HandleFunc("POST "+nodeRestartNotifyPath, s.nodeRestarting)
	api("POST /api/pair/new", s.pairNew)
	api("GET /api/local-app", s.localApp)
	api("POST /api/direct", s.offerDirect)
	api("GET /api/qr", s.qr)
	api("GET /api/devices", s.listDevices)
	api("GET /api/version", s.getVersion)
	api("POST /api/update/dismiss", s.dismissUpgradeProgress)
	api("POST "+upgradeRunPath, s.claimUpgradeRunAPI)
	api("DELETE "+upgradeRunPath, s.releaseUpgradeRunAPI)
	api("GET /api/releases", s.getReleases)
	api("GET "+diagnosticsPath, s.getDiagnostics)
	api("POST "+diagnosticsPath, s.runDiagnostics)
	api("GET "+diskScanPath, s.getDiskScan)
	api("POST "+diskScanPath, s.startDiskScan)
	api("GET "+metricsHistoryPath, s.getMetricsHistory)
	api("GET "+metricsSummaryPath, s.getMetricsSummary)
	api("GET "+metricsRetentionPath, s.getMetricsRetention)
	api("PUT "+metricsRetentionPath, s.setMetricsRetention)
	api("GET "+usageTodayPath, s.getUsageToday)
	api("GET "+usageSummaryPath, s.getUsageSummary)
	api("GET /api/history", s.listHistory)
	api("GET /api/history/{id}/tail", s.getHistoryTail)
	api("POST /api/handover/switch", s.handoverSwitch)
	api("POST /api/handover/preview", s.previewHandover)
	api("GET "+sessionLifecyclePath, s.listLifecycle)
	api("GET "+sessionLifecyclePath+"/counts", s.lifecycleCounts)
	api("GET "+sessionLifecyclePath+"/deletion-plan", s.planArchiveDeletion)
	api("POST "+sessionLifecyclePath+"/delete", s.deleteArchivePlan)
	api("GET "+sessionLifecyclePath+"/{id}", s.getLifecycle)
	api("POST /api/history/{id}/delete", s.deleteHistory)
	api("GET /api/marks", s.listMarks)
	api("POST /api/marks", s.setMark)
	api("POST /api/devices/{id}/delete", s.deleteDevice)
	api("GET /api/hubs", s.getHubs)
	api("POST /api/hubs", s.setHubs)
}

func (s *Server) addresses(r *http.Request) []string {
	list := lanAddresses(s.port, s.publicURLs)
	// The address this browser already uses works for it; keep it visible.
	if r != nil && r.Host != "" {
		cur := "http://" + r.Host
		if r.TLS != nil {
			cur = "https://" + r.Host
		}
		found := false
		for _, a := range list {
			if a == cur {
				found = true
			}
		}
		if !found && !strings.HasPrefix(r.Host, "localhost") && !strings.HasPrefix(r.Host, "127.") {
			list = append([]string{cur}, list...)
		}
	}
	return list
}

func (s *Server) pairNew(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Kind string `json:"kind"`
	}
	decode(w, r, &body)
	if body.Kind != "machine" {
		body.Kind = "browser"
	}
	code, exp := s.auths.newCode(body.Kind)
	writeJSON(w, 200, map[string]any{"code": code, "expires": exp, "kind": body.Kind, "addresses": s.addresses(r)})
}

func (s *Server) pair(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Code string `json:"code"`
		Kind string `json:"kind"`
		Name string `json:"name"`
		OS   string `json:"os"`
		// Another hub's page keeps the token itself: it can't use our cookie.
		WantToken bool `json:"want_token"`
	}
	if !decode(w, r, &body) {
		return
	}
	if body.Kind != "machine" {
		body.Kind = "browser"
	}
	name := strings.TrimSpace(body.Name)
	if name == "" {
		name = map[string]string{"browser": "浏览器", "machine": "电脑"}[body.Kind]
	}
	if len([]rune(name)) > 40 {
		name = string([]rune(name)[:40])
	}
	d, token, evicted, err := s.auths.redeemWithEvicted(body.Code, body.Kind, name, body.OS)
	if err != nil {
		time.Sleep(500 * time.Millisecond)
		writeJSON(w, 401, map[string]any{"error": err.Error()})
		return
	}
	if s.auths.onRevoke == nil {
		for _, ev := range evicted {
			s.revokeDevice(ev)
		}
	}
	go s.auths.save()
	if d.Kind == "browser" && !body.WantToken {
		setTokenCookie(w, r, token)
		writeJSON(w, 200, map[string]any{"ok": true, "id": d.ID})
		return
	}
	resp := map[string]any{"ok": true, "id": d.ID, "token": token}
	if d.Kind == "machine" && s.ha != nil {
		if hubs := s.ha.HubCandidates(); len(hubs) > 0 {
			resp["hubs"] = hubs
		}
	}
	writeJSON(w, 200, resp)
}

func setTokenCookie(w http.ResponseWriter, r *http.Request, token string) {
	const maxAge = 365 * 24 * 3600
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: token, Path: "/", HttpOnly: true,
		SameSite: http.SameSiteLaxMode, MaxAge: maxAge, Expires: time.Now().Add(maxAge * time.Second), Secure: r.TLS != nil,
	})
}

func (s *Server) qr(w http.ResponseWriter, r *http.Request) {
	text := r.URL.Query().Get("text")
	if text == "" || len(text) > 512 {
		http.Error(w, "bad text", 400)
		return
	}
	png, err := qrcode.Encode(text, qrcode.Medium, 512)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "private, max-age=600")
	w.Write(png)
}

func (s *Server) listDevices(w http.ResponseWriter, r *http.Request) {
	curSup := s.currentSuper()
	allMachines := s.herdr.Machines()
	now := s.restartNow()
	s.enrichMachinesConnState(allMachines, now)
	machines := map[string]Machine{}
	for _, m := range allMachines {
		machines[m.ID] = m
	}
	var capInfo map[string]machineCapacityInfo
	if curSup != nil {
		capInfo = curSup.machineCapacitySnapshot(allMachines)
	}
	type view struct {
		Device
		Online             bool      `json:"online"`
		ConnState          string    `json:"conn_state,omitempty"`
		ConnReason         string    `json:"conn_reason,omitempty"`
		ConnSince          time.Time `json:"conn_since,omitempty"`
		Current            bool      `json:"current"`
		Home               string    `json:"home,omitempty"`
		Version            string    `json:"version,omitempty"`
		Migrated           bool      `json:"migrated,omitempty"`
		MigrationError     string    `json:"migration_error,omitempty"`
		Agents             []string  `json:"agents"`
		Diagnostics        bool      `json:"diagnostics"`
		DiskScan           bool      `json:"disk_scan"`
		Cores              int       `json:"cores,omitempty"`
		WorkersRunning     int       `json:"workers_running,omitempty"`
		WorkersLimit       int       `json:"workers_limit,omitempty"`
		WorkersLimitCustom bool      `json:"workers_limit_custom,omitempty"`
		Guard              string    `json:"guard,omitempty"`
		GuardReason        string    `json:"guard_reason,omitempty"`
	}
	_, me := s.identity(r)
	out := []view{}
	for _, d := range s.auths.list() {
		v := view{Device: d}
		v.Hash = ""
		if m, ok := machines[d.ID]; ok && d.Kind == "machine" {
			v.Online, v.Home, v.Version, v.Agents = m.Online, m.Home, m.Version, m.Agents
			v.ConnState, v.ConnReason, v.ConnSince = m.ConnState, m.ConnReason, m.ConnSince
			v.Migrated, v.MigrationError = m.Migrated, m.MigrationError
			v.Diagnostics, v.DiskScan = m.diagnostics, m.diskScan
			v.Cores = m.Cores
			if ci, ok := capInfo[d.ID]; ok {
				v.Cores, v.WorkersRunning, v.WorkersLimit, v.WorkersLimitCustom = ci.Cores, ci.Running, ci.Limit, ci.LimitCustom
				v.Guard, v.GuardReason = ci.GuardLevel, ci.GuardReason
			}
		} else if d.Kind == "machine" {
			cs := s.machineConnStatus(d.ID, false, now)
			v.ConnState, v.ConnReason, v.ConnSince = cs.State, cs.Reason, cs.Since
		}
		v.Current = me != nil && me.ID == d.ID
		out = append(out, v)
	}
	local := allMachines[0]
	_, herdrErr := s.herdr.local.conn.call(r.Context(), "workspace.list", nil)
	hubConn := s.machineConnStatus("", true, now)
	hubInfo := map[string]any{"name": local.Name, "home": local.Home, "herdr": herdrErr == nil, "version": version, "migrated": local.Migrated, "agents": localAgents(local.Home, true), "cores": local.Cores, "conn_state": hubConn.State}
	if hubConn.Reason != "" {
		hubInfo["conn_reason"] = hubConn.Reason
	}
	if !hubConn.Since.IsZero() {
		hubInfo["conn_since"] = hubConn.Since
	}
	if local.MigrationError != "" {
		hubInfo["migration_error"] = local.MigrationError
	}
	if ci, ok := capInfo[""]; ok {
		hubInfo["cores"] = ci.Cores
		hubInfo["workers_running"] = ci.Running
		hubInfo["workers_limit"] = ci.Limit
		if ci.LimitCustom {
			hubInfo["workers_limit_custom"] = true
		}
		hubInfo["guard"] = ci.GuardLevel
		if ci.GuardReason != "" {
			hubInfo["guard_reason"] = ci.GuardReason
		}
	}
	writeJSON(w, 200, map[string]any{
		"devices":               out,
		"hub":                   hubInfo,
		"addresses":             s.addresses(r),
		"pairing_https_address": s.pairingHTTPSAddress(),
		"latest":                latestVersion(true),
	})
}

func (s *Server) deleteDevice(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	target := s.auths.find(id)
	if target == nil {
		writeJSON(w, 404, map[string]any{"error": "not found"})
		return
	}
	var d *Device
	if target.Kind == "machine" && s.metrics != nil {
		var err error
		d, err = s.metrics.DeleteMachineWith(r.Context(), target.ID, target.Hash,
			func() (*Device, error) {
				return s.auths.removeByHashAndSave(target.ID, target.Hash)
			},
			func(dev *Device) error {
				return s.auths.restoreAndSave(dev)
			},
		)
		if err != nil {
			writeJSON(w, 500, map[string]any{"error": "清理监控数据或保存配对状态失败"})
			return
		}
	} else {
		var err error
		d, err = s.auths.removeByHashAndSave(target.ID, target.Hash)
		if err != nil {
			log.Printf("devices: persist unpair %s: %v", target.ID, err)
			writeJSON(w, 500, map[string]any{"error": "保存配对状态失败"})
			return
		}
	}
	if d == nil {
		writeJSON(w, 404, map[string]any{"error": "not found"})
		return
	}
	s.revokeDevice(d)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// revokeDevice cleans up all Hub resources, browser/push subscriptions, and
// APNs tokens belonging to a deleted or evicted device.
func (s *Server) revokeDevice(d *Device) {
	curSup := s.currentSuper()
	if s == nil || d == nil {
		return
	}
	if d.Kind == "machine" {
		s.readerFiles.discard("", d.ID)
		if s.herdr != nil {
			s.herdr.detach(d.ID, nil)
		}
		if curSup != nil {
			curSup.forgetMachineAlerts(d.ID)
			curSup.revokeMachineCallerTokens(d.ID)
		}
		if s.auths != nil && s.auths.db != nil {
			if _, err := s.auths.db.Exec("DELETE FROM kv WHERE k IN (?,?)", diagnosticReportKey(*d), machineReportKey(diskScanKey, *d)); err != nil {
				log.Printf("computers: delete retired reports: %v", err)
			}
		}
	}
	if d.Kind == "browser" {
		key := readerBrowserKey(d)
		s.readerFiles.discard(key, "")
		s.larkMedia.discardPrincipal(key)
	}
	if s.wbGate != nil {
		s.wbGate.revokeDevice(d.Hash)
	}
	if curSup != nil {
		curSup.push.dropDevice(d.ID)
		curSup.apns.dropDevice(d.ID)
	}
}

// remoteMachineIsCurrent reports whether m is still the attached tunnel handle
// for id. A replaced or unpaired session must not report a disconnect.
func (h *Herdr) remoteMachineIsCurrent(id string, m *Machine) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.remote[id] == m
}

// nodeTunnelClosed is the CloseChan tail of one node connection. The disconnect
// incident is recorded only when this handle is still the current attachment;
// a replacement reconnect or an unpair has already superseded it.
func (s *Server) nodeTunnelClosed(m *Machine, now time.Time) {
	curSup := s.currentSuper()
	if s.herdr != nil {
		s.herdr.detach(m.ID, m)
	}
	if curSup != nil {
		curSup.nodeDisconnectedSession(m.ID, m.epoch, now, func() bool {
			return s.herdr != nil && s.herdr.remoteMachineIsCurrent(m.ID, m)
		})
	}
}

// nodeConnect upgrades a computer's connection into a multiplexed tunnel.
// The hub opens streams on it: "herdr" reaches that computer's herdr socket,
// "http" its node API (chat, screens, directories, launching), "ext" the
// extensions that run there (ext_proc.go).
func (s *Server) nodeConnect(w http.ResponseWriter, r *http.Request) {
	curSup := s.currentSuper()
	extHost := s.currentExt()
	if s.ha != nil && !s.ha.AcceptsBusinessWrites() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": "hub is standby or fenced; connect to the active primary",
			"code":  "ha_fenced",
		})
		return
	}
	_, d := s.identity(r)
	if d == nil || d.Kind != "machine" {
		writeJSON(w, 401, map[string]any{"error": "unauthorized"})
		return
	}
	upgrade := strings.ToLower(r.Header.Get("Upgrade"))
	var acceptHeader string
	switch upgrade {
	case nodeUpgradeProtocol:
	case nodeWebSocketUpgrade:
		key := r.Header.Get("Sec-WebSocket-Key")
		nonce, err := base64.StdEncoding.DecodeString(key)
		if err != nil || len(nonce) != 16 || r.Header.Get("Sec-WebSocket-Version") != "13" || !hasConnectionUpgrade(r.Header) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid WebSocket handshake"})
			return
		}
		acceptHeader = "Sec-WebSocket-Accept: " + nodeWebSocketAccept(key) + "\r\n"
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": nodeUpgradeRequired})
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		writeJSON(w, 500, map[string]any{"error": "no hijack"})
		return
	}
	conn, buf, err := hj.Hijack()
	if err != nil {
		return
	}
	if _, err := fmt.Fprintf(buf, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: %s\r\nConnection: Upgrade\r\n%s\r\n", upgrade, acceptHeader); err != nil {
		conn.Close()
		return
	}
	if err := buf.Flush(); err != nil {
		conn.Close()
		return
	}
	// After 101 the peers speak raw yamux without WebSocket framing, which
	// is incompatible with L7 intermediaries that parse WebSocket frames.
	sess, err := yamux.Client(&bufConn{Conn: conn, r: buf.Reader}, nodeTunnelConfig())
	if err != nil {
		conn.Close()
		return
	}
	open := func() (net.Conn, error) { return sess.Open() }
	httpDial := streamDialer(open, nodeStreamHTTP)
	cores, _ := strconv.Atoi(strings.TrimSpace(getDualHeader(r.Header, "X-Duomu-Cores")))
	nodeHubURL := strings.TrimRight(strings.TrimSpace(getDualHeader(r.Header, "X-Duomu-Hub-URL")), "/")
	if nodeHubURL == "" && strings.TrimSpace(r.Host) != "" {
		scheme := "http"
		if r.TLS != nil || strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
			scheme = "https"
		}
		nodeHubURL = scheme + "://" + strings.TrimSpace(r.Host)
	}
	nodeDataDir := strings.TrimSpace(getDualHeader(r.Header, "X-Duomu-Data-Dir"))
	m := &Machine{
		ID: d.ID, Name: d.Name, OS: getDualHeader(r.Header, "X-Duomu-OS"), Home: getDualHeader(r.Header, "X-Duomu-Home"),
		RealHome: getDualHeader(r.Header, nodeRealHomeHeader), hubURL: nodeHubURL, dataDir: nodeDataDir, Cores: cores,
		Bin: getDualHeader(r.Header, "X-Duomu-Bin"), Version: getDualHeader(r.Header, "X-Duomu-Version"), Agents: parseAgentsHeader(getDualHeader(r.Header, "X-Duomu-Agents")), Online: true, Since: time.Now(),
		Migrated:              getDualHeader(r.Header, "X-Duomu-Migrated") == "1",
		MigrationError:        strings.TrimSpace(getDualHeader(r.Header, "X-Duomu-Migration-Error")),
		conn:                  &herdrConn{dial: streamDialer(open, nodeStreamHerdr)},
		ext:                   streamDialer(open, nodeStreamExt),
		snap:                  &listSnap{},
		diagnostics:           getDualHeader(r.Header, nodeDiagnosticsHeader) == "1",
		xferUploads:           getDualHeader(r.Header, xferUploadsHeader) == "1",
		diskScan:              getDualHeader(r.Header, nodeDiskScanHeader) == "1",
		wbPrivate:             getDualHeader(r.Header, nodeWBPrivateHeader) == "1",
		nativeArchives:        getDualHeader(r.Header, nodeNativeArchivesHeader) == "1",
		autoArchiveCheck:      getDualHeader(r.Header, autoArchiveCheckHeader) == "1",
		sessionSearch:         getDualHeader(r.Header, nodeSessionSearchHeader) == "1",
		sessionSearchErr:      strings.TrimSpace(getDualHeader(r.Header, nodeSessionSearchErrorHeader)),
		smallModelLocalImages: getDualHeader(r.Header, nodeSmallModelLocalImagesHeader) == "1",
		smallModelMixedImages: getDualHeader(r.Header, nodeSmallModelMixedImagesHeader) == "1",
		kbModelRoute:          getDualHeader(r.Header, nodeKBModelRouteHeader) == "1",
		client: &http.Client{Transport: &http.Transport{
			DialContext:         func(ctx context.Context, _, _ string) (net.Conn, error) { return httpDial(ctx) },
			MaxIdleConnsPerHost: 8, IdleConnTimeout: 60 * time.Second, ResponseHeaderTimeout: 0,
		}},
		close: func() { sess.Close() },
	}
	if getDualHeader(r.Header, nodeMarketGitHeader) == "1" {
		m.marketGit = streamDialer(open, nodeStreamMarketGit)
	}
	if n := strings.TrimSpace(getDualHeader(r.Header, "X-Duomu-Name")); n != "" {
		m.Name = n
	}
	m.ip = clientIP(r)
	if u := getDualHeader(r.Header, "X-Duomu-UI"); strings.HasPrefix(u, "http://127.0.0.1:") || strings.HasPrefix(u, "http://localhost:") {
		m.ui = u
	}
	// Atomically verify active primary lease and attach the tunnel under
	// haWriteMu.RLock so concurrent fencing/DisconnectAllRemotes can never miss
	// a tunnel that passed initial admission before fencing completed.
	s.haWriteMu.RLock()
	s.haAttachMu.Lock()
	if s.ha != nil && !s.ha.AcceptsBusinessWrites() {
		s.haAttachMu.Unlock()
		s.haWriteMu.RUnlock()
		sess.Close()
		return
	}
	s.herdr.attach(m)
	s.haAttachMu.Unlock()
	s.haWriteMu.RUnlock()
	if curSup != nil {
		curSup.nodeConnected(m.ID, m.Name, m.epoch, time.Now())
	}
	s.onMachineUpgradeReconcile(m.ID)
	if extHost != nil {
		extHost.wakeMachine(m.ID)
	}
	if m.sessionSearch {
		go s.drainNodeSearchDeleteOutbox(m.ID)
	}
	watchCtx, stopWatch := context.WithCancel(context.Background())
	go s.herdr.watch(watchCtx, m)
	log.Printf("node %s (%s) connected from %s", m.ID, m.Name, m.ip)
	<-sess.CloseChan()
	stopWatch()
	s.nodeTunnelClosed(m, time.Now())
	log.Printf("node %s disconnected", m.ID)
}

// bufConn reads through the bufio.Reader that may already hold tunnel bytes.
type bufConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufConn) Read(p []byte) (int, error) { return c.r.Read(p) }
