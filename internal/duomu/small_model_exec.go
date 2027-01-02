package duomu

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	smallModelNodeHTTPPath          = "/api/internal/small-model/http"
	nodeSmallModelLocalImagesHeader = "X-Duomu-Small-Model-Local-Images"
	nodeSmallModelMixedImagesHeader = "X-Duomu-Small-Model-Mixed-Images"
	smallModelLocalImgCacheMax      = 16
)

var errSmallModelLocalImageFallback = errors.New("small-model node local image unavailable")

type smallModelNodeRequest struct {
	Method           string      `json:"method"`
	URL              string      `json:"url"`
	Header           http.Header `json:"header"`
	Body             []byte      `json:"body,omitempty"`
	ProxyURL         string      `json:"proxy_url"`
	Protocol         string      `json:"protocol,omitempty"`
	LocalImagePaths  []string    `json:"local_image_paths,omitempty"`
	LocalImageBudget int         `json:"local_image_budget,omitempty"`
	TimeoutMs        int         `json:"timeout_ms,omitempty"`
	SendOnce         bool        `json:"send_once,omitempty"`
}

type smallModelNodeHTTPOpts struct {
	proto            string
	localImagePaths  []string
	localImageBudget int
	upstreamTimeout  time.Duration
	sendOnce         bool
}

type smallModelNodeResponse struct {
	StatusCode  int    `json:"status_code"`
	ContentType string `json:"content_type,omitempty"`
	RetryAfter  string `json:"retry_after,omitempty"`
	Body        []byte `json:"body,omitempty"`
	Error       string `json:"error,omitempty"`
	// Failure carries the node-side transport classification of Error.
	Failure smallModelCallFailure `json:"failure,omitempty"`
	// LocalImageFallback signals that one or more requested node-local
	// media-cache images were missing or unreadable so Hub should fall back to
	// compressed image transfer.
	LocalImageFallback bool `json:"local_image_fallback,omitempty"`
}

type smallModelCallFailure uint8

const (
	smallModelCallTimeout smallModelCallFailure = iota + 1
	smallModelCallInvalidJSON
	smallModelCallInvalidReply
	smallModelCallModelNotFound
	smallModelCallMachineOffline
	smallModelCallNetwork
	smallModelCallCanceled
	smallModelCallTunnelTimeout
	smallModelCallTunnelDisconnect
	smallModelCallUnattributedTimeout
	smallModelCallLocalRequest
	smallModelCallNodeIncompatible
	smallModelCallTruncated
)

type smallModelCallError struct {
	message    string
	httpStatus int
	retryAfter time.Duration
	failure    smallModelCallFailure
	machine    string
	cause      error
}

func (e *smallModelCallError) Error() string { return e.message }
func (e *smallModelCallError) Unwrap() error { return e.cause }

func smallModelLocalRequestError(err error, apiKey, proxyURL string) error {
	return &smallModelCallError{message: scrubSmallModelSecrets(err.Error(), apiKey, proxyURL), failure: smallModelCallLocalRequest}
}

func isSmallModelTunnelFailure(err error) (string, smallModelCallFailure, bool) {
	var callErr *smallModelCallError
	if !errors.As(err, &callErr) {
		return "", 0, false
	}
	switch callErr.failure {
	case smallModelCallMachineOffline, smallModelCallTunnelTimeout, smallModelCallTunnelDisconnect:
		return callErr.machine, callErr.failure, true
	default:
		return "", 0, false
	}
}

func isSmallModelUnattributedTimeout(err error) bool {
	var callErr *smallModelCallError
	return errors.As(err, &callErr) && callErr.failure == smallModelCallUnattributedTimeout
}

func smallModelNodeTunnelError(err error, machine, apiKey, proxyURL string) error {
	return smallModelNodeTunnelErrorWithMode(err, machine, apiKey, proxyURL, true)
}

func smallModelNodeTunnelErrorWithMode(err error, machine, apiKey, proxyURL string, enforcedNodeTimeout bool) error {
	var callErr *smallModelCallError
	if errors.As(err, &callErr) {
		if callErr.machine == "" && machine != "" {
			cp := *callErr
			cp.machine = machine
			return &cp
		}
		return callErr
	}
	message := scrubSmallModelSecrets(err.Error(), apiKey, proxyURL)
	var machineErr *HerdrError
	if errors.As(err, &machineErr) && machineErr.Code == "machine_offline" {
		return &smallModelCallError{message: message, failure: smallModelCallMachineOffline, machine: machine}
	}
	if isContextCanceledOnly(err) {
		return &smallModelCallError{message: message, failure: smallModelCallCanceled, machine: machine, cause: context.Canceled}
	}
	var networkErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &networkErr) && networkErr.Timeout()) {
		if enforcedNodeTimeout {
			return &smallModelCallError{message: message, failure: smallModelCallTunnelTimeout, machine: machine}
		}
		// Older or mixed-version nodes that do not enforce timeout_ms cannot
		// distinguish an upstream timeout from a tunnel stall; mark the timeout
		// as unattributed (no node response received) so it neither blames the
		// tunnel nor counts as a confirmed node round-trip for tunnel recovery.
		return &smallModelCallError{message: message, failure: smallModelCallUnattributedTimeout, machine: machine}
	}
	return &smallModelCallError{message: message, failure: smallModelCallTunnelDisconnect, machine: machine}
}

func smallModelTransportError(err error, apiKey, proxyURL string) error {
	var callErr *smallModelCallError
	if errors.As(err, &callErr) {
		return callErr
	}
	message := scrubSmallModelSecrets(err.Error(), apiKey, proxyURL)
	var machineErr *HerdrError
	if errors.As(err, &machineErr) && machineErr.Code == "machine_offline" {
		return &smallModelCallError{message: message, failure: smallModelCallMachineOffline}
	}
	var networkErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &networkErr) && networkErr.Timeout() {
		return &smallModelCallError{message: message, failure: smallModelCallTimeout}
	}
	if errors.Is(err, context.Canceled) {
		return &smallModelCallError{message: message, failure: smallModelCallCanceled, cause: context.Canceled}
	}
	// A refused, reset, unresolvable or cut-off connection is a network
	// fault; keep it apart from failures the service itself reported.
	var opErr *net.OpError
	var dnsErr *net.DNSError
	if errors.As(err, &opErr) || errors.As(err, &dnsErr) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return &smallModelCallError{message: message, failure: smallModelCallNetwork}
	}
	return errors.New(message)
}

func (sm *smallModelHost) chosenMachine(id string) (string, bool) {
	if sm == nil || sm.h == nil {
		return "", false
	}
	setting := sm.h.setting(id)
	if !setting.Enabled || !setting.Chosen {
		return "", false
	}
	return setting.Machine, true
}

// defaultMachine is the explicitly chosen Feishu runtime, preferring the
// personal connector when both connectors are enabled. An explicit hub choice
// is authoritative too. With no chosen Feishu runtime, requests stay on hub.
func (sm *smallModelHost) defaultMachine() string {
	for _, id := range []string{larkxID, larkBotID} {
		if machine, ok := sm.chosenMachine(id); ok {
			return machine
		}
	}
	return ""
}

// sourceMachine follows only a Feishu source the user explicitly placed. An
// implicit router/default placement must not silently change model routing.
func (sm *smallModelHost) sourceMachine(channel string) string {
	if !isLarkExtension(channel) {
		return ""
	}
	machine, _ := sm.chosenMachine(channel)
	return machine
}

func (sm *smallModelHost) specMachine(spec SmallModelTestSpec) string {
	if spec.Machine != nil {
		return strings.TrimSpace(*spec.Machine)
	}
	return sm.defaultMachine()
}

func (sm *smallModelHost) httpClientForProxy(proxyURL string) (*http.Client, error) {
	norm, err := normalizeSmallModelProxyURL(proxyURL)
	if err != nil {
		return nil, err
	}
	if norm == "" {
		return sm.httpClient, nil
	}
	sm.mu.Lock()
	defer sm.mu.Unlock()
	ensureMap(&sm.proxyClients)
	if cli, ok := sm.proxyClients[norm]; ok {
		return cli, nil
	}
	var tr *http.Transport
	if sm.httpClient != nil {
		if baseTr, ok := sm.httpClient.Transport.(*http.Transport); ok && baseTr != nil {
			tr = baseTr.Clone()
		}
	}
	if tr == nil {
		if defTr, ok := http.DefaultTransport.(*http.Transport); ok && defTr != nil {
			tr = defTr.Clone()
		} else {
			tr = &http.Transport{}
		}
	}
	if norm == extProxyDirect {
		tr.Proxy = nil
	} else {
		u, err := url.Parse(norm)
		if err != nil {
			return nil, err
		}
		tr.Proxy = http.ProxyURL(u)
	}
	cli := &http.Client{Transport: tr}
	if sm.httpClient != nil {
		cli.Timeout = sm.httpClient.Timeout
		cli.CheckRedirect = sm.httpClient.CheckRedirect
	}
	if len(sm.proxyClients) >= 16 {
		for _, old := range sm.proxyClients {
			old.CloseIdleConnections()
		}
		clear(sm.proxyClients)
	}
	sm.proxyClients[norm] = cli
	return cli, nil
}

// doHTTP is the single execution seam for model discovery, connectivity tests,
// and real classification. Empty machine preserves the hub-local behavior.
func (sm *smallModelHost) doHTTP(req *http.Request, proxyURL, machine string) (*http.Response, error) {
	if machine == "" {
		client, err := sm.httpClientForProxy(proxyURL)
		if err != nil {
			return nil, smallModelLocalRequestError(err, smallModelRequestAPIKey(req.Header), proxyURL)
		}
		return client.Do(req)
	}
	return sm.doNodeHTTPWithOpts(req, proxyURL, machine, smallModelNodeHTTPOpts{})
}

func (sm *smallModelHost) doNodeHTTP(req *http.Request, proxyURL, machine string) (*http.Response, error) {
	return sm.doNodeHTTPWithOpts(req, proxyURL, machine, smallModelNodeHTTPOpts{})
}

func (sm *smallModelHost) doNodeHTTPWithOpts(req *http.Request, proxyURL, machine string, opts smallModelNodeHTTPOpts) (*http.Response, error) {
	if sm == nil || sm.h == nil || sm.h.s == nil || sm.h.s.herdr == nil {
		return nil, smallModelLocalRequestError(errors.New("小模型节点执行器不可用"), smallModelRequestAPIKey(req.Header), proxyURL)
	}
	apiKey := smallModelRequestAPIKey(req.Header)
	client, err := sm.h.s.herdr.Client(machine)
	if err != nil {
		return nil, smallModelNodeTunnelError(err, machine, apiKey, proxyURL)
	}
	newNodeProto := sm.supportsNodeLocalImages(machine)
	in := smallModelNodeRequest{
		Method:   req.Method,
		URL:      req.URL.String(),
		Header:   req.Header.Clone(),
		ProxyURL: proxyURL,
		SendOnce: opts.sendOnce,
	}
	if len(opts.localImagePaths) > 0 {
		in.Protocol = opts.proto
		in.LocalImagePaths = opts.localImagePaths
		in.LocalImageBudget = opts.localImageBudget
	}
	if opts.upstreamTimeout > 0 {
		in.TimeoutMs = int(max(1, opts.upstreamTimeout.Milliseconds()))
	} else if newNodeProto {
		if deadline, ok := req.Context().Deadline(); ok {
			if remaining := time.Until(deadline); remaining > 0 {
				headroom := min(500*time.Millisecond, remaining/5)
				if nodeBudget := remaining - headroom; nodeBudget >= 20*time.Millisecond {
					in.TimeoutMs = int(nodeBudget.Milliseconds())
				}
			}
		}
	}
	enforcedNodeTimeout := newNodeProto && in.TimeoutMs > 0
	if req.Body != nil {
		if req.GetBody == nil {
			return nil, smallModelLocalRequestError(errors.New("小模型请求正文不可重放"), apiKey, proxyURL)
		}
		body, err := req.GetBody()
		if err != nil {
			return nil, smallModelLocalRequestError(err, apiKey, proxyURL)
		}
		raw, readErr := io.ReadAll(io.LimitReader(body, smallModelMaxRespBytes+1))
		closeErr := body.Close()
		if readErr != nil {
			return nil, smallModelLocalRequestError(readErr, apiKey, proxyURL)
		}
		if closeErr != nil {
			return nil, smallModelLocalRequestError(closeErr, apiKey, proxyURL)
		}
		if len(raw) > smallModelMaxRespBytes {
			return nil, smallModelLocalRequestError(errors.New("小模型请求正文过大"), apiKey, proxyURL)
		}
		in.Body = raw
	}
	var out smallModelNodeResponse
	if err := nodeJSON(req.Context(), client, http.MethodPost, smallModelNodeHTTPPath, in, &out); err != nil {
		var statusErr *nodeStatusError
		if errors.As(err, &statusErr) {
			switch statusErr.Code {
			case http.StatusNotFound:
				message := fmt.Sprintf("电脑 %s 版本过旧，请升级后再从它发起小模型请求", machine)
				return nil, &smallModelCallError{message: message, failure: smallModelCallNodeIncompatible}
			case http.StatusBadRequest:
				message := scrubSmallModelSecrets(err.Error(), apiKey, proxyURL)
				return nil, &smallModelCallError{message: message, failure: smallModelCallNodeIncompatible}
			default:
				return nil, errors.New(scrubSmallModelSecrets(err.Error(), apiKey, proxyURL))
			}
		}
		return nil, smallModelNodeTunnelErrorWithMode(err, machine, apiKey, proxyURL, enforcedNodeTimeout)
	}
	if out.LocalImageFallback {
		return nil, errSmallModelLocalImageFallback
	}
	if out.Error != "" {
		message := scrubSmallModelSecrets(out.Error, apiKey, proxyURL)
		if out.Failure != 0 {
			callErr := &smallModelCallError{message: message, failure: out.Failure}
			if out.Failure == smallModelCallCanceled {
				callErr.cause = context.Canceled
			}
			return nil, callErr
		}
		return nil, errors.New(message)
	}
	if out.StatusCode < 100 || out.StatusCode > 599 {
		return nil, errors.New("节点返回了无效的小模型响应状态")
	}
	header := make(http.Header)
	if ct := strings.TrimSpace(out.ContentType); ct != "" {
		header.Set("Content-Type", ct)
	}
	if ra := strings.TrimSpace(out.RetryAfter); ra != "" {
		header.Set("Retry-After", ra)
	}
	return &http.Response{
		StatusCode: out.StatusCode,
		Header:     header,
		Body:       io.NopCloser(bytes.NewReader(out.Body)),
		Request:    req,
	}, nil
}

func smallModelRequestAPIKey(header http.Header) string {
	if auth := strings.TrimSpace(header.Get("Authorization")); strings.HasPrefix(auth, "Bearer ") {
		return strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
	}
	return strings.TrimSpace(header.Get("x-api-key"))
}

type smallModelLocalImgKey struct {
	realPath     string
	size         int64
	modTimeNano  int64
	targetBudget int
}

type smallModelLocalImgEntry struct {
	ready   chan struct{}
	img     smallModelImage
	ok      bool
	touched uint64
}

type smallModelLocalImageCache struct {
	mu      sync.Mutex
	seq     uint64
	entries map[smallModelLocalImgKey]*smallModelLocalImgEntry
}

func (c *smallModelLocalImageCache) getOrLoad(key smallModelLocalImgKey, load func() (smallModelImage, bool)) (smallModelImage, bool) {
	c.mu.Lock()
	ensureMap(&c.entries)
	if e, exists := c.entries[key]; exists {
		c.seq++
		e.touched = c.seq
		c.mu.Unlock()
		<-e.ready
		return e.img, e.ok
	}
	if len(c.entries) >= smallModelLocalImgCacheMax {
		var oldestKey smallModelLocalImgKey
		var oldestSeq uint64
		first := true
		for k, v := range c.entries {
			if first || v.touched < oldestSeq {
				oldestKey, oldestSeq, first = k, v.touched, false
			}
		}
		if !first {
			delete(c.entries, oldestKey)
		}
	}
	c.seq++
	e := &smallModelLocalImgEntry{ready: make(chan struct{}), touched: c.seq}
	c.entries[key] = e
	c.mu.Unlock()

	img, ok := load()
	e.img = img
	e.ok = ok
	close(e.ready)
	if !ok {
		c.mu.Lock()
		if c.entries[key] == e {
			delete(c.entries, key)
		}
		c.mu.Unlock()
	}
	return img, ok
}

func (sm *smallModelHost) localImageCache() *smallModelLocalImageCache {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	if sm.localImgCache == nil {
		sm.localImgCache = &smallModelLocalImageCache{}
	}
	return sm.localImgCache
}

// validateNodeLocalMediaPath ensures rawPath resolves strictly inside
// <nodeDataDir>/ext/larkx/data/media-cache after EvalSymlinks (supporting
// symlinked home directories while blocking path traversal and symlink escapes).
// missing=true indicates a non-escaping file that is absent or unreadable so
// Hub can fall back to Plan A transfer; missing=false with err!=nil indicates
// a path validation / security violation.
func validateNodeLocalMediaPath(nodeDataDir, rawPath string) (realPath string, fi os.FileInfo, missing bool, err error) {
	if strings.TrimSpace(nodeDataDir) == "" {
		return "", nil, true, errors.New("node data dir unavailable")
	}
	if rawPath == "" || strings.ContainsRune(rawPath, 0) || !filepath.IsAbs(rawPath) {
		return "", nil, false, errors.New("invalid local image path")
	}
	for _, seg := range strings.Split(filepath.ToSlash(rawPath), "/") {
		if seg == ".." {
			return "", nil, false, errors.New("local image path traversal rejected")
		}
	}
	allowedRoot := filepath.Join(extDir(nodeDataDir, larkxID), "data", "media-cache")
	realRoot, err := filepath.EvalSymlinks(allowedRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil, true, err
		}
		return "", nil, false, err
	}
	realSrc, err := filepath.EvalSymlinks(rawPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			realParent, parentErr := filepath.EvalSymlinks(filepath.Dir(rawPath))
			if parentErr != nil {
				if errors.Is(parentErr, os.ErrNotExist) {
					return "", nil, true, err
				}
				return "", nil, false, parentErr
			}
			parentRel, relErr := filepath.Rel(realRoot, realParent)
			if relErr != nil || parentRel == ".." || strings.HasPrefix(parentRel, ".."+string(os.PathSeparator)) {
				return "", nil, false, errors.New("local image path escapes media-cache")
			}
			if lfi, lerr := os.Lstat(rawPath); lerr == nil && lfi.Mode()&os.ModeSymlink != 0 {
				return "", nil, false, errors.New("local image symlink escapes or is broken")
			}
			return "", nil, true, err
		}
		return "", nil, false, err
	}
	rel, err := filepath.Rel(realRoot, realSrc)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", nil, false, errors.New("local image path escapes media-cache")
	}
	fi, err = os.Stat(realSrc)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil, true, err
		}
		return "", nil, true, err
	}
	if !fi.Mode().IsRegular() || fi.Size() <= 0 || fi.Size() > smallModelMaxImageRead {
		return "", nil, true, errors.New("local image unreadable or invalid size")
	}
	return realSrc, fi, false, nil
}

func (sm *smallModelHost) loadNodeLocalImages(ctx context.Context, paths []string, budget int) (loaded []smallModelImage, fallback bool, err error) {
	if sm != nil && sm.nodeLoadImagesHook != nil {
		return sm.nodeLoadImagesHook(ctx, paths, budget)
	}
	if len(paths) > smallModelMaxImages {
		paths = paths[:smallModelMaxImages]
	}
	cache := sm.localImageCache()
	remainingBudget := smallModelMaxImageRawBytes
	if budget > 0 && budget < remainingBudget {
		remainingBudget = budget
	}
	for i, rawPath := range paths {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		realPath, fi, missing, valErr := validateNodeLocalMediaPath(sm.nodeDataDir, rawPath)
		if valErr != nil {
			if missing {
				return nil, true, nil
			}
			return nil, false, valErr
		}
		if remainingBudget <= 0 {
			return nil, true, nil
		}
		slotsLeft := min(len(paths)-i, smallModelMaxImages-len(loaded))
		targetBudget := remainingBudget / slotsLeft
		if targetBudget < 32<<10 {
			targetBudget = min(remainingBudget, 32<<10)
		}
		key := smallModelLocalImgKey{
			realPath:     realPath,
			size:         fi.Size(),
			modTimeNano:  fi.ModTime().UnixNano(),
			targetBudget: targetBudget,
		}
		img, ok := cache.getOrLoad(key, func() (smallModelImage, bool) {
			return encodeSmallModelImagePath(realPath, targetBudget, remainingBudget)
		})
		if !ok {
			return nil, true, nil
		}
		rawLen := base64.StdEncoding.DecodedLen(len(img.base64Data))
		if rawLen > remainingBudget {
			return nil, true, nil
		}
		loaded = append(loaded, img)
		remainingBudget -= rawLen
	}
	return loaded, false, nil
}

func encodeSmallModelImagePath(path string, targetBudget, remainingBudget int) (smallModelImage, bool) {
	raw, err := readSmallModelImageFile(path)
	if err != nil {
		return smallModelImage{}, false
	}
	img, _, ok := prepareSmallModelImageData(raw, targetBudget, remainingBudget)
	return img, ok
}

func injectSmallModelImagesIntoBody(proto string, body []byte, images []smallModelImage) ([]byte, error) {
	if len(images) == 0 {
		return body, nil
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("invalid model request body JSON: %w", err)
	}
	switch proto {
	case smallModelProtoOpenAIChat:
		msgs, ok := payload["messages"].([]any)
		if !ok || len(msgs) == 0 {
			return nil, errors.New("missing messages array in openai_chat payload")
		}
		injected := false
		for i := len(msgs) - 1; i >= 0; i-- {
			msg, ok := msgs[i].(map[string]any)
			if !ok || msg["role"] != "user" {
				continue
			}
			var parts []any
			switch cur := msg["content"].(type) {
			case string:
				parts = []any{map[string]any{"type": "text", "text": cur}}
			case []any:
				parts = append(parts, cur...)
			default:
				return nil, errors.New("openai_chat user content must be a string or content array for local image injection")
			}
			for _, img := range images {
				parts = append(parts, map[string]any{
					"type": "image_url",
					"image_url": map[string]string{
						"url": "data:" + img.mime + ";base64," + img.base64Data,
					},
				})
			}
			msg["content"] = parts
			injected = true
			break
		}
		if !injected {
			return nil, errors.New("missing user message in openai_chat payload")
		}
	case smallModelProtoOpenAIResponses:
		switch cur := payload["input"].(type) {
		case string:
			parts := make([]any, 0, 1+len(images))
			parts = append(parts, map[string]any{"type": "input_text", "text": cur})
			for _, img := range images {
				parts = append(parts, map[string]any{
					"type":      "input_image",
					"image_url": "data:" + img.mime + ";base64," + img.base64Data,
				})
			}
			payload["input"] = []any{map[string]any{"role": "user", "content": parts}}
		case []any:
			injected := false
			for i := len(cur) - 1; i >= 0; i-- {
				msg, ok := cur[i].(map[string]any)
				if !ok || msg["role"] != "user" {
					continue
				}
				parts, ok := msg["content"].([]any)
				if !ok {
					return nil, errors.New("openai_responses user content must be an array for local image injection")
				}
				for _, img := range images {
					parts = append(parts, map[string]any{
						"type":      "input_image",
						"image_url": "data:" + img.mime + ";base64," + img.base64Data,
					})
				}
				msg["content"] = parts
				injected = true
				break
			}
			if !injected {
				return nil, errors.New("missing user message in openai_responses input array")
			}
		default:
			return nil, errors.New("openai_responses input must be a string or message array for local image injection")
		}
	case smallModelProtoAnthropicMessages:
		msgs, ok := payload["messages"].([]any)
		if !ok || len(msgs) == 0 {
			return nil, errors.New("missing messages array in anthropic_messages payload")
		}
		injected := false
		for i := len(msgs) - 1; i >= 0; i-- {
			msg, ok := msgs[i].(map[string]any)
			if !ok || msg["role"] != "user" {
				continue
			}
			var parts []any
			switch cur := msg["content"].(type) {
			case string:
				parts = []any{map[string]any{"type": "text", "text": cur}}
			case []any:
				parts = append(parts, cur...)
			default:
				return nil, errors.New("anthropic_messages user content must be a string or content array for local image injection")
			}
			for _, img := range images {
				parts = append(parts, map[string]any{
					"type": "image",
					"source": map[string]string{
						"type":       "base64",
						"media_type": img.mime,
						"data":       img.base64Data,
					},
				})
			}
			msg["content"] = parts
			injected = true
			break
		}
		if !injected {
			return nil, errors.New("missing user message in anthropic_messages payload")
		}
	default:
		return nil, fmt.Errorf("unsupported protocol %q for local image injection", proto)
	}
	return json.Marshal(payload)
}

// serveNodeHTTP executes only the narrow request shape built by the hub. It
// never logs or persists headers, prompts, responses, proxy credentials, or API
// keys. The surrounding node tunnel is the authenticated trust boundary.
func (sm *smallModelHost) serveNodeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	var in smallModelNodeRequest
	if !decode(w, r, &in) {
		return
	}
	if in.Method != http.MethodGet && in.Method != http.MethodPost {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "unsupported model request method"})
		return
	}
	u, err := url.Parse(in.URL)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" || (u.Scheme != "http" && u.Scheme != "https") {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid model request URL"})
		return
	}
	if len(in.Body) > smallModelMaxRespBytes {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "model request body too large"})
		return
	}
	reqBody := in.Body
	if len(in.LocalImagePaths) > 0 {
		if in.Method != http.MethodPost || !validSmallModelProtocol(in.Protocol) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid local image request"})
			return
		}
		// Run local image read/resize under an independent prep budget so it
		// never consumes the upstream model call's TimeoutMs budget below.
		prepCtx, prepCancel := context.WithTimeout(r.Context(), sm.nodePrepBudget())
		localImgs, fallback, loadErr := sm.loadNodeLocalImages(prepCtx, in.LocalImagePaths, in.LocalImageBudget)
		prepCancel()
		if loadErr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": loadErr.Error()})
			return
		}
		if fallback {
			writeJSON(w, http.StatusOK, smallModelNodeResponse{LocalImageFallback: true})
			return
		}
		injected, injErr := injectSmallModelImagesIntoBody(in.Protocol, reqBody, localImgs)
		if injErr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": injErr.Error()})
			return
		}
		reqBody = injected
	}
	upstreamCtx := r.Context()
	var cancel context.CancelFunc
	if in.TimeoutMs > 0 {
		upstreamCtx, cancel = context.WithTimeout(upstreamCtx, time.Duration(in.TimeoutMs)*time.Millisecond)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(upstreamCtx, in.Method, u.String(), bytes.NewReader(reqBody))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid model request"})
		return
	}
	for _, key := range []string{"Accept", "Content-Type", "Authorization", "x-api-key", "anthropic-version"} {
		for _, value := range in.Header.Values(key) {
			req.Header.Add(key, value)
		}
	}
	client, err := sm.httpClientForProxy(in.ProxyURL)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if in.SendOnce {
		client = sendOnce(client, req)
	}
	resp, err := client.Do(req)
	if err != nil {
		writeJSON(w, http.StatusOK, smallModelNodeFailure(err, smallModelRequestAPIKey(req.Header), in.ProxyURL))
		return
	}
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, smallModelMaxRespBytes))
	closeErr := resp.Body.Close()
	if readErr != nil || closeErr != nil {
		writeJSON(w, http.StatusOK, smallModelNodeFailure(errors.Join(readErr, closeErr), smallModelRequestAPIKey(req.Header), in.ProxyURL))
		return
	}
	writeJSON(w, http.StatusOK, smallModelNodeResponse{
		StatusCode:  resp.StatusCode,
		ContentType: resp.Header.Get("Content-Type"),
		RetryAfter:  resp.Header.Get("Retry-After"),
		Body:        raw,
	})
}

// smallModelNodeFailure keeps the transport classification so the hub reports
// a remote timeout or network fault the same way as a local one.
func smallModelNodeFailure(err error, apiKey, proxyURL string) smallModelNodeResponse {
	err = smallModelTransportError(err, apiKey, proxyURL)
	out := smallModelNodeResponse{Error: err.Error()}
	var callErr *smallModelCallError
	if errors.As(err, &callErr) {
		out.Failure = callErr.failure
	}
	return out
}
