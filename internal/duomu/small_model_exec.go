package duomu

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
)

const smallModelNodeHTTPPath = "/api/internal/small-model/http"

type smallModelNodeRequest struct {
	Method   string      `json:"method"`
	URL      string      `json:"url"`
	Header   http.Header `json:"header"`
	Body     []byte      `json:"body,omitempty"`
	ProxyURL string      `json:"proxy_url"`
}

type smallModelNodeResponse struct {
	StatusCode  int    `json:"status_code"`
	ContentType string `json:"content_type,omitempty"`
	Body        []byte `json:"body,omitempty"`
	Error       string `json:"error,omitempty"`
	// Failure carries the node-side transport classification of Error.
	Failure smallModelCallFailure `json:"failure,omitempty"`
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
)

type smallModelCallError struct {
	message    string
	httpStatus int
	failure    smallModelCallFailure
	cause      error
}

func (e *smallModelCallError) Error() string { return e.message }
func (e *smallModelCallError) Unwrap() error { return e.cause }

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
	if sm.proxyClients == nil {
		sm.proxyClients = map[string]*http.Client{}
	}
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
			return nil, err
		}
		return client.Do(req)
	}
	return sm.doNodeHTTP(req, proxyURL, machine)
}

func (sm *smallModelHost) doNodeHTTP(req *http.Request, proxyURL, machine string) (*http.Response, error) {
	if sm == nil || sm.h == nil || sm.h.s == nil || sm.h.s.herdr == nil {
		return nil, errors.New("小模型节点执行器不可用")
	}
	client, err := sm.h.s.herdr.Client(machine)
	if err != nil {
		return nil, err
	}
	in := smallModelNodeRequest{
		Method: req.Method, URL: req.URL.String(), Header: req.Header.Clone(), ProxyURL: proxyURL,
	}
	if req.Body != nil {
		if req.GetBody == nil {
			return nil, errors.New("小模型请求正文不可重放")
		}
		body, err := req.GetBody()
		if err != nil {
			return nil, err
		}
		raw, readErr := io.ReadAll(io.LimitReader(body, smallModelMaxRespBytes+1))
		closeErr := body.Close()
		if readErr != nil {
			return nil, readErr
		}
		if closeErr != nil {
			return nil, closeErr
		}
		if len(raw) > smallModelMaxRespBytes {
			return nil, errors.New("小模型请求正文过大")
		}
		in.Body = raw
	}
	var out smallModelNodeResponse
	if err := nodeJSON(req.Context(), client, http.MethodPost, smallModelNodeHTTPPath, in, &out); err != nil {
		var statusErr *nodeStatusError
		if errors.As(err, &statusErr) && statusErr.Code == http.StatusNotFound {
			return nil, fmt.Errorf("电脑 %s 版本过旧，请升级后再从它发起小模型请求", machine)
		}
		return nil, smallModelTransportError(err, smallModelRequestAPIKey(req.Header), proxyURL)
	}
	if out.Error != "" {
		message := scrubSmallModelSecrets(out.Error, smallModelRequestAPIKey(req.Header), proxyURL)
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
	req, err := http.NewRequestWithContext(r.Context(), in.Method, u.String(), bytes.NewReader(in.Body))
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
