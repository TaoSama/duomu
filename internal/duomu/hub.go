package duomu

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	qrcode "github.com/skip2/go-qrcode"
)

// ---------------------------------------------------------------- forwarding to nodes

// routed sends a request about a pane, workspace or agent on another machine
// to that machine's node; everything about this machine is handled here.
func (s *Server) routed(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if nativeArchiveRoute(r.Pattern) {
			s.archiveChangeMu.Lock()
			defer s.archiveChangeMu.Unlock()
		}
		if r.Pattern == paneAskRoute && s.privateWorkbenchPane(r.PathValue("id")) {
			writeJSON(w, 200, map[string]any{"asking": false})
			return
		}
		machine, path := "", r.URL.Path
		for _, key := range []string{"id", "target"} {
			if v := r.PathValue(key); v != "" {
				local, m := split(v)
				machine = m
				path = strings.Replace(path, "/"+v+"/", "/"+local+"/", 1)
			}
		}
		var body []byte
		switch {
		case r.URL.Path == delegatedPath || r.URL.Path == delegatedLogPath:
			q := r.URL.Query()
			machine = q.Get("machine")
			for _, key := range []string{"pane", "external"} {
				if v := q.Get(key); v != "" {
					local, owner := split(v)
					if owner != "" && machine != "" && machine != owner {
						writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid session owner"})
						return
					}
					machine = cmp.Or(owner, machine)
					q.Set(key, local)
				}
			}
			if pane := join(q.Get("pane"), machine); pane != "" && s.privateWorkbenchPane(pane) {
				writeJSON(w, http.StatusNotFound, map[string]string{"error": "session unavailable"})
				return
			}
			r.URL.RawQuery = q.Encode()
		case r.URL.Path == "/api/file" && r.Header.Get("Sec-Fetch-Dest") == "document" && isHTMLFileRequest(r.URL.Query()):
			h(w, r)
			return
		case r.URL.Path == fileDirectoryPath, r.URL.Path == fileDiffPath, r.URL.Path == "/api/dirs", r.URL.Path == fsCompletePath, r.URL.Path == "/api/file", r.URL.Path == "/api/uploads", strings.HasPrefix(r.URL.Path, uploadXferPath), r.URL.Path == "/api/transcript", r.URL.Path == "/api/transcript/search", r.URL.Path == "/api/models", r.URL.Path == "/api/commands", r.URL.Path == "/api/trust", r.URL.Path == "/api/update", r.URL.Path == stageUpdatePath, r.URL.Path == "/api/sysmon", r.URL.Path == tokenBucketsPath, r.URL.Path == "/api/sub-usage", r.URL.Path == "/api/sub-usage/inventory", r.URL.Path == "/api/sub-usage/probe":
			machine = r.URL.Query().Get("machine")
			if r.URL.Path == "/api/update" {
				// The hub already knows the latest release; a node that reaches
				// GitHub badly then only has to download it. Keep an explicit
				// caller-provided tag instead of overwriting it with cached state.
				// The tag may be up to an hour old: a computer already there
				// gets none and asks GitHub itself.
				q := r.URL.Query()
				if strings.TrimSpace(q.Get("tag")) == "" {
					if tag := latestVersion(false); tag != "" && !reachedTargetVersion(s.machineVersion(machine), tag) {
						q.Set("tag", tag)
						r.URL.RawQuery = q.Encode()
					}
				}
			}
			if r.URL.Path == "/api/update" || r.URL.Path == stageUpdatePath {
				leave, ok := s.enterUpgradeRun(w, r)
				if !ok {
					return
				}
				defer leave()
			}
		case (r.URL.Path == "/api/agents" || r.URL.Path == nodeLaunchAgentPath) && r.Method == "POST":
			body, _ = io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
			var b struct {
				Machine    string `json:"machine"`
				Cwd        string `json:"cwd"`
				RequireCwd bool   `json:"require_cwd"`
			}
			json.Unmarshal(body, &b)
			machine = b.Machine
			// An older node would silently ignore require_cwd on /api/agents.
			path = "/api/agents"
			if checkedLaunchDir(b.RequireCwd || r.URL.Path == nodeLaunchAgentPath, b.Cwd) {
				path = nodeLaunchAgentPath
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
		case r.URL.Path == "/api/state":
			machine = ""
		}
		if machine == "" {
			h(w, r)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/transcript/search") && !s.authorizeTranscriptSearch(w, r) {
			return
		}
		var legacy http.HandlerFunc
		if nativeArchiveRoute(r.Pattern) {
			var err error
			body, err = io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
			if err != nil {
				writeJSON(w, 400, map[string]any{"error": "invalid JSON body"})
				return
			}
		}
		if r.Pattern == paneSubmitRoute {
			// Retain the submitted body in case the node predates this route.
			var err error
			body, err = io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
			if err != nil {
				writeJSON(w, 400, map[string]any{"error": "invalid JSON body"})
				return
			}
			legacy = h
		}
		s.forward(w, r, machine, path, body, legacy)
	}
}

// machineVersion is the Duomu version on a computer, "" when unknown.
func (s *Server) machineVersion(machine string) string {
	if machine == "" {
		return version
	}
	if s.herdr != nil {
		for _, m := range s.herdr.Machines() {
			if m.ID == machine {
				return m.Version
			}
		}
	}
	return ""
}

var errMissingNodeRoute = errors.New("node does not serve this route")
var errNodeLaunchUnsupported = errors.New("node does not support checked launches")

func (s *Server) forward(w http.ResponseWriter, r *http.Request, machine, path string, body []byte, legacy http.HandlerFunc) {
	curSup := s.currentSuper()
	if path == fileDiffPath {
		ctx, cancel := context.WithTimeout(r.Context(), fileDiffForwardTimeout)
		defer cancel()
		r = r.WithContext(ctx)
	}
	var reader readerCacheWrite
	if path == "/api/file" && r.Method == http.MethodGet {
		q := r.URL.Query()
		mode := q.Get("as")
		if q.Get("reader") == "1" && q.Get("download") != "1" && (mode == "" || mode == "html" || mode == "image") {
			reader = s.readerCacheWrite(r, machine, q.Get("path"), mode)
		}
	}
	nodeUpgrade := path == "/api/update" && r.Method == http.MethodPost
	client, err := s.herdr.Client(machine)
	if err != nil {
		if s.serveCachedReaderFile(w, reader.key) {
			return
		}
		if nodeUpgrade && !isNodeConnRestarting(s, machine, s.restartNow()) && !s.isMachineUpgradeRestarting(machine) {
			s.failMachineUpgrade(machine, upgradeErrOffline, "电脑当前离线")
		}
		writeJSON(w, 503, map[string]any{"error": "这台电脑现在不在线（" + machine + "）"})
		return
	}
	started := time.Now()
	supNodeUpgrade := nodeUpgrade && curSup != nil
	nodeUpgradeFinished := false
	nodeUpgradeSettled := false
	if nodeUpgrade {
		s.beginMachineUpgradeForRun(machine, r.URL.Query().Get("tag"), strings.TrimSpace(r.URL.Query().Get("run")))
		if supNodeUpgrade {
			curSup.beginNodeUpgradeRequest(machine)
		}
		defer func() {
			if supNodeUpgrade && !nodeUpgradeFinished {
				curSup.finishNodeUpgradeRequest(machine, false, curSup.now())
			}
			if !nodeUpgradeSettled {
				if isNodeConnRestarting(s, machine, s.restartNow()) {
					s.markMachineUpgradeRestarting(machine, r.URL.Query().Get("tag"))
				} else {
					s.failMachineUpgrade(machine, "", "更新请求中断")
				}
			}
		}()
	}
	rp := &httputil.ReverseProxy{
		Transport:     client.Transport,
		FlushInterval: -1,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme, pr.Out.URL.Host = "http", "node"
			pr.Out.URL.Path, pr.Out.URL.RawPath = path, ""
			q := pr.In.URL.Query()
			q.Del("machine")
			pr.Out.URL.RawQuery = q.Encode()
			pr.Out.Header.Del("Authorization")
			pr.Out.Header.Del("Cookie")
			delDualHeader(pr.Out.Header, xferOwnerHeader)
			if strings.HasPrefix(path, uploadXferPath) {
				if owner := s.xferPrincipal(pr.In); owner != "" {
					pr.Out.Header.Set(xferOwnerHeader, owner)
				}
			}
			if reader.key.device != "" {
				// Let the transport decode the node response. The cache
				// holds preview bytes and the hub negotiates its own gzip.
				pr.Out.Header.Del("Accept-Encoding")
			}
			if path == "/api/transcript" || path == "/api/transcript/search" {
				delDualHeader(pr.Out.Header, endedTranscriptRoleHeader)
				if role := s.endedTranscriptRole(q.Get("kind"), q.Get("session"), machine); role != "" {
					setDualHeader(pr.Out.Header, endedTranscriptRoleHeader, role)
				}
			}
			if body != nil {
				pr.Out.Body = io.NopCloser(bytes.NewReader(body))
				pr.Out.ContentLength = int64(len(body))
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			if path == "/api/models" && r.Method == http.MethodGet && resp.StatusCode == http.StatusOK {
				q := r.URL.Query()
				if q.Get("refresh") != "" {
					s.models.invalidate(nodeModelKey(machine, q.Get("kind")))
				}
			}
			if r.Pattern == paneChatRoute && strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
				resp.Body = s.filterNodeChatScrollback(r.Context(), resp.Body, r.PathValue("id"))
			}
			if r.URL.Path == "/api/file" {
				fileTiming(resp.Header, "file_relay", started)
				if reader.key.device != "" {
					if err := s.cacheReaderResponse(reader, resp); err != nil {
						return err
					}
				}
			}
			// Only a Go mux's route miss allows the legacy herdr path. A
			// pane not found is JSON, and a lost response may hide a write.
			const missing = "404 page not found\n"
			if (legacy != nil || path == nodeLaunchAgentPath || path == delegatedPath || path == delegatedLogPath) && resp.StatusCode == http.StatusNotFound &&
				resp.Header.Get("Content-Type") == "text/plain; charset=utf-8" {
				b, err := io.ReadAll(io.LimitReader(resp.Body, int64(len(missing)+1)))
				if err != nil {
					return err
				}
				if string(b) == missing {
					resp.Body.Close()
					if path == delegatedPath || path == delegatedLogPath {
						b := []byte(`{"tasks":[],"unsupported":true}`)
						resp.Status, resp.StatusCode = "200 OK", http.StatusOK
						resp.Header.Set("Content-Type", "application/json")
						resp.Header.Set("Cache-Control", "no-store")
						resp.Body = io.NopCloser(bytes.NewReader(b))
						resp.ContentLength = int64(len(b))
						resp.Header.Set("Content-Length", strconv.Itoa(len(b)))
						return nil
					}
					if path == nodeLaunchAgentPath {
						return errNodeLaunchUnsupported
					}
					return errMissingNodeRoute
				}
				resp.Body = struct {
					io.Reader
					io.Closer
				}{io.MultiReader(bytes.NewReader(b), resp.Body), resp.Body}
			}
			if r.URL.Path == "/api/file" && resp.StatusCode == http.StatusOK && isHTMLFileRequest(r.URL.Query()) {
				// Older nodes can still return a directly renderable document.
				setFileAttachmentHeaders(resp.Header, "attachment")
				return nil
			}
			if !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
				if nodeUpgrade && resp.StatusCode >= 400 {
					nodeUpgradeSettled = true
					s.failMachineUpgrade(machine, "", resp.Status)
				}
				return nil
			}
			const proxyJSONLimit = 128 << 20
			b, err := io.ReadAll(io.LimitReader(resp.Body, proxyJSONLimit+1))
			resp.Body.Close()
			if err != nil {
				return err
			}
			if int64(len(b)) > proxyJSONLimit {
				return fmt.Errorf("node JSON response exceeds %d bytes", proxyJSONLimit)
			}
			// Confirm the node restart grace only once the node returns 200 OK
			// with a real upgrade (about to exec in 800ms): slow downloads do
			// not burn the restart window, pre-node 502s leave no stale grace,
			// concurrent 409s cannot clear another request's grace, and a
			// tunnel close racing microseconds ahead of 200 is folded into
			// the upgrade grace via finishNodeUpgradeRequest.
			if nodeUpgrade {
				switch {
				case resp.StatusCode == http.StatusOK:
					var up struct {
						OK      bool   `json:"ok"`
						Latest  bool   `json:"latest"`
						Version string `json:"version"`
					}
					if json.Unmarshal(b, &up) == nil && up.OK {
						nodeUpgradeSettled = true
						if !up.Latest {
							s.markMachineUpgradeRestarting(machine, cmp.Or(strings.TrimSpace(up.Version), r.URL.Query().Get("tag")))
							if supNodeUpgrade {
								nodeUpgradeFinished = true
								curSup.finishNodeUpgradeRequest(machine, true, curSup.now())
							}
						} else {
							s.markMachineUpgradeAlreadyLatest(machine, up.Version)
						}
					}
				case resp.StatusCode == http.StatusConflict:
					nodeUpgradeSettled = true
				case resp.StatusCode >= 400:
					nodeUpgradeSettled = true
					s.failMachineUpgrade(machine, "", extractJSONError(b, resp.Status))
				}
			}
			pane := r.PathValue("id")
			if nativeArchiveRoute(r.Pattern) && resp.StatusCode == http.StatusOK {
				var input struct{ Kind string }
				var outcome struct {
					OK   bool
					Note string
				}
				if json.Unmarshal(body, &input) == nil && json.Unmarshal(b, &outcome) == nil && outcome.OK && outcome.Note == "" {
					if kind := externalKinds[input.Kind]; kind != "" {
						id, _ := split(pane)
						s.recordNativeArchiveChange(r.Context(), machine, kind, id, r.Pattern == sessionArchiveRoute)
					}
				}
			}
			if (r.Pattern == paneModelRoute || r.Pattern == paneModelPendingRoute) && resp.StatusCode == http.StatusOK {
				forgetMachineTitles(machine)
				if s.herdr != nil {
					s.herdr.listsChanged()
				}
			}
			if r.Pattern == paneLastRoute {
				screen := getDualHeader(resp.Header, nodeTerminalFallbackHeader) == "1"
				delDualHeader(resp.Header, nodeTerminalFallbackHeader)
				if screen && s.privateWorkbenchScrollback(r.Context(), pane) {
					resp.StatusCode = http.StatusNotFound
					b = []byte(`{"error":"no transcript"}`)
				}
			}
			if r.Pattern == paneAskRoute && s.privateWorkbenchPane(pane) {
				b = []byte(`{"asking":false}`)
			}
			if r.Pattern == paneAskRoute {
				b, err = s.attachApprovalOrigin(b, pane, "sig")
				if err != nil {
					return err
				}
			}
			if path != fileDiffPath {
				b = suffixIDs(b, machine)
			}
			if (r.URL.Path == "/api/agents" || r.URL.Path == nodeLaunchAgentPath) && r.Method == http.MethodPost &&
				(resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusAccepted) {
				var launched struct {
					PaneID string `json:"pane_id"`
				}
				if json.Unmarshal(b, &launched) == nil && launched.PaneID != "" {
					var req agentLaunchRequest
					_ = json.Unmarshal(body, &req)
					s.seen.attachDB(s.supDB())
					if _, ok := kinds[req.Kind]; ok && !isResumeLaunch(req.Kind, req.Args) {
						s.seen.RecordUserStart(launched.PaneID, s.seen.clock())
						if strings.TrimSpace(req.Prompt) != "" && resp.StatusCode == http.StatusOK {
							s.seen.markUsed(launched.PaneID)
						}
					} else {
						s.seen.RecordStart(launched.PaneID, s.seen.clock())
					}
				}
			}
			if len(b) >= 1024 && resp.Header.Get("Content-Encoding") == "" && strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
				var gzBuf bytes.Buffer
				gz, _ := gzip.NewWriterLevel(&gzBuf, gzip.BestSpeed)
				if _, err := gz.Write(b); err == nil && gz.Close() == nil && gzBuf.Len() < len(b) {
					b = gzBuf.Bytes()
					resp.Header.Set("Content-Encoding", "gzip")
					resp.Header.Add("Vary", "Accept-Encoding")
				}
			}
			resp.Body = io.NopCloser(bytes.NewReader(b))
			resp.ContentLength = int64(len(b))
			resp.Header.Set("Content-Length", strconv.Itoa(len(b)))
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if errors.Is(err, errNodeLaunchUnsupported) {
				writeJSON(w, 502, map[string]any{"error": "这台电脑需要更新 Duomu 才能核对启动目录（" + machine + "）"})
				return
			}
			if errors.Is(err, errMissingNodeRoute) {
				r.Body = io.NopCloser(bytes.NewReader(body))
				legacy(w, r)
				return
			}
			if r.Context().Err() == nil && s.serveCachedReaderFile(w, reader.key) {
				return
			}
			if nodeUpgrade && !nodeUpgradeSettled {
				nodeUpgradeSettled = true
				if isNodeConnRestarting(s, machine, s.restartNow()) {
					s.markMachineUpgradeRestarting(machine, r.URL.Query().Get("tag"))
				} else {
					s.failMachineUpgrade(machine, "", "连接中断："+err.Error())
				}
			}
			writeJSON(w, 502, map[string]any{"error": "转发到 " + machine + " 失败：" + err.Error()})
		},
	}
	rp.ServeHTTP(w, r)
}

// ---------------------------------------------------------------- addresses

// lanAddresses lists the URLs other devices can try, best first: addresses
// given with -url, then private ranges (10/8, 192.168/16, 172.16/12), then
// CGNAT/VPN (100.64/10), then anything else that is not loopback.
func lanAddresses(port int, extra []string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(u string) {
		if !seen[u] {
			seen[u] = true
			out = append(out, u)
		}
	}
	for _, e := range extra {
		if e = strings.TrimRight(strings.TrimSpace(e), "/"); e != "" {
			add(e)
		}
	}
	type cand struct {
		ip   net.IP
		rank int
	}
	var cs []cand
	ifs, _ := net.Interfaces()
	for _, ifc := range ifs {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 || virtualIf(ifc.Name) {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			if !ok || n.IP.To4() == nil {
				continue
			}
			ip := n.IP.To4()
			// Company networks are usually 10/8; home Wi-Fi 192.168/16;
			// 172.16/12 is often a local or container network.
			rank := 5
			switch {
			case ip[0] == 10:
				rank = 0
			case ip[0] == 192 && ip[1] == 168:
				rank = 1
			case ip[0] == 172 && ip[1]&0xf0 == 16:
				rank = 2
			case ip[0] == 100 && ip[1]&0xc0 == 64:
				rank = 3
			case ip[0] == 169 && ip[1] == 254:
				continue
			}
			cs = append(cs, cand{ip, rank})
		}
	}
	sort.SliceStable(cs, func(i, j int) bool { return cs[i].rank < cs[j].rank })
	for _, c := range cs {
		add(fmt.Sprintf("http://%s:%d", c.ip, port))
	}
	add(fmt.Sprintf("http://127.0.0.1:%d", port))
	return out
}

// identity reports who made a request: the master token or a paired device.
func (s *Server) identity(r *http.Request) (master bool, d *Device) {
	var got string
	if c, _, ok := requestTokenCookie(r); ok && cookieAllowed(r) {
		got = c.Value
	} else if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		got = strings.TrimPrefix(h, "Bearer ")
	} else if t := r.URL.Query().Get("access_token"); t != "" && r.Method == http.MethodGet &&
		strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
		// An EventSource can't set headers; another hub's page passes the
		// token in the URL, for event streams only.
		got = t
	}
	if s.auths == nil {
		x, y := sha256.Sum256([]byte(got)), sha256.Sum256([]byte(s.token))
		return got != "" && subtle.ConstantTimeCompare(x[:], y[:]) == 1, nil
	}
	return s.auths.who(got)
}

// cookieAllowed reports whether the cookie may sign this request. A page on
// any subdomain of our site (another app the person runs, or a pinned
// workbench page) gets our SameSite=Lax cookie sent along; CORS hides the
// answer from it, but a POST has already done its work. So a request that
// changes something counts the cookie only when it comes from our own page.
// Tokens in Authorization (the CLI, nodes, other hubs) are not affected.
// Sec-Fetch-Site comes from the browser itself and still holds when a proxy
// in front drops the port from Host.
func cookieAllowed(r *http.Request) bool {
	if r.Header.Get("Origin") == "null" {
		return false
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	if r.Header.Get("Sec-Fetch-Site") == "same-origin" {
		return true
	}
	o := r.Header.Get("Origin")
	if o == "" {
		return false
	}
	u, err := url.Parse(o)
	return err == nil && u.Host == r.Host
}

// pairURL is what a phone opens after scanning.
func pairURL(base, code string) string {
	return strings.TrimRight(base, "/") + "/?pair=" + url.QueryEscape(code)
}

// printQR renders a QR code with half-block characters for a terminal.
func printQR(w io.Writer, text string) {
	q, err := qrcode.New(text, qrcode.Low)
	if err != nil {
		return
	}
	q.DisableBorder = false
	bm := q.Bitmap()
	for y := 0; y < len(bm); y += 2 {
		var b strings.Builder
		b.WriteString("  ")
		for x := 0; x < len(bm[y]); x++ {
			top := bm[y][x]
			bot := y+1 < len(bm) && bm[y+1][x]
			switch {
			case top && bot:
				b.WriteString(" ")
			case top:
				b.WriteString("▄")
			case bot:
				b.WriteString("▀")
			default:
				b.WriteString("█")
			}
		}
		fmt.Fprintln(w, b.String())
	}
}

// virtualIf reports container and VM bridges, whose addresses only make sense
// inside this machine.
func virtualIf(name string) bool {
	for _, p := range []string{"docker", "br-", "veth", "virbr", "cni", "flannel", "vmnet", "bridge", "lxc", "podman"} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}
