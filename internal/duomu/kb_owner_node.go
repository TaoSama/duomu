package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

type kbNodeTunnelKey struct{}

type kbOwnerActivation struct {
	Config       kbOwnerConfig `json:"config"`
	Promote      bool          `json:"promote"`
	AsyncRefresh bool          `json:"async_refresh,omitempty"`
}

const (
	kbCallerHeader    = "X-Duomu-KB-Caller"
	kbOperationHeader = "X-Duomu-KB-Operation"
	kbObjectHeader    = "X-Duomu-KB-Object"
)

func (o *kbOwnerRuntime) serveNode(w http.ResponseWriter, r *http.Request) {
	if r.Context().Value(kbNodeTunnelKey{}) != true {
		http.NotFound(w, r)
		return
	}
	action := strings.TrimPrefix(r.URL.Path, kbOwnerPath)
	if r.URL.EscapedPath() == kbOwnerPath+"resource" {
		epoch, err := strconv.ParseUint(getDualHeader(r.Header, kbEpochHeader), 10, 64)
		if err != nil {
			kbRuntimeError(w, errKBOwnerGeneration)
			return
		}
		caller := getDualHeader(r.Header, kbCallerHeader)
		r.Pattern = getDualHeader(r.Header, kbOperationHeader)
		r.SetPathValue("id", getDualHeader(r.Header, kbObjectHeader))
		o.serve(w, r, epoch, kbResourceCaller{human: caller == "human" || caller == "human-external", internal: caller == "internal" || caller == "human"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if action == "capability" && r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, map[string]int{"version": 1})
		return
	}
	if action == "space" && r.Method == http.MethodGet {
		epoch, _ := strconv.ParseUint(getDualHeader(r.Header, kbEpochHeader), 10, 64)
		space, err := o.diskSpace(r.URL.Query().Get("measure") == "1", epoch)
		if err != nil {
			kbRuntimeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, space)
		return
	}
	if r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	epoch, _ := strconv.ParseUint(getDualHeader(r.Header, kbEpochHeader), 10, 64)
	ctx := r.Context()
	var out any = map[string]bool{"ok": true}
	var err error
	switch action {
	case "inspect":
		out, err = o.inspect(ctx, epoch)
	case "activate":
		var in kbOwnerActivation
		if !decode(w, r, &in) {
			return
		}
		out, err = o.activateWithRefresh(ctx, in.Config, in.Promote, in.AsyncRefresh && !in.Promote)
	case "resume":
		var in struct {
			Previous uint64 `json:"previous"`
			Epoch    uint64 `json:"epoch"`
		}
		if !decode(w, r, &in) {
			return
		}
		err = o.resumeGeneration(in.Previous, in.Epoch)
	case "pause":
		err = o.pauseEpoch(epoch)
	case "retry":
		err = o.retryGeneration(epoch)
	case "retired":
		err = o.cleanRetired(epoch)
	case "discard":
		err = o.discardFrozen(epoch)
	case "discard-stage":
		err = o.discardStage(epoch)
	case "import":
		err = o.importStage(ctx, epoch, r.Body)
	case "export":
		w.Header().Set("Content-Type", "application/x-tar")
		if err := o.export(ctx, epoch, w); err != nil {
			kbRuntimeError(w, err)
		}
		return
	case "reader-source":
		var in kbReaderSource
		if !decode(w, r, &in) {
			return
		}
		out, err = o.readerSource(epoch, in)
	case "ingress":
		var batch []kbIngressDelivery
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<20)).Decode(&batch); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效的来源事件"})
			return
		}
		out, err = o.ingest(epoch, batch)
	case "group-search":
		var in kbGroupQuery
		if !decode(w, r, &in) {
			return
		}
		out, err = kbOwnerForGroup(ctx, o, epoch, in, (*kbEngine).kbGroupSearch)
	case "group-inspect":
		var in kbGroupQuery
		if !decode(w, r, &in) {
			return
		}
		out, err = kbOwnerForGroup(ctx, o, epoch, in, (*kbEngine).kbGroupInspect)
	case "group-parts":
		var in kbGroupPartsQuery
		if !decode(w, r, &in) {
			return
		}
		out, err = kbOwnerForGroup(ctx, o, epoch, in, (*kbEngine).kbGroupParts)
	case "reingest-failed":
		var in kbReingestFailedRequest
		if !decode(w, r, &in) {
			return
		}
		out, err = o.reingestFailed(ctx, epoch, in)
		if errors.Is(err, errKBReingestBadRequest) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if errors.Is(err, errKBReingestConflict) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil {
		kbRuntimeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (o *kbOwnerRuntime) pauseEpoch(epoch uint64) error {
	o.mu.RLock()
	if o.engine != nil && o.epoch != epoch {
		o.mu.RUnlock()
		return errKBOwnerGeneration
	}
	o.leaseMu.Lock()
	o.invalidateLeaseLocked()
	o.leaseMu.Unlock()
	o.mu.RUnlock()
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.engine != nil && o.epoch != epoch {
		return errKBOwnerGeneration
	}
	o.pauseLocked()
	return nil
}

func (o *kbOwnerRuntime) retryGeneration(epoch uint64) error {
	o.mu.RLock()
	defer o.mu.RUnlock()
	_, live := o.liveLease()
	if o.engine == nil || o.epoch != epoch || !live {
		return errKBOwnerOffline
	}
	if !o.engine.isOn() {
		err := o.engine.retry()
		if errors.Is(err, errKBNotInErrorState) {
			return errKBOwnerOffline
		}
		return err
	}
	return o.engine.ingest.retryGeneration()
}

func kbNodeTunnelHandler(api http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		api.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), kbNodeTunnelKey{}, true)))
	})
}

// Dispatch a registered operation without re-entering path routing. The
// operation must resolve to the exact registered pattern and IDs are data.
func kbDispatchResource(mux *http.ServeMux, w http.ResponseWriter, r *http.Request, caller kbResourceCaller) {
	pattern := r.Pattern
	method := r.Method
	if method == http.MethodHead {
		method = http.MethodGet
	}
	path, ok := strings.CutPrefix(pattern, method+" ")
	if !ok || (!strings.HasPrefix(path, "/api/super/kb/") &&
		(!caller.human || !strings.HasPrefix(path, "/api/kb/"))) {
		http.NotFound(w, r)
		return
	}
	if strings.Contains(path, "{id}") {
		id := r.PathValue("id")
		if !validKBObjectRouteID(id) {
			http.NotFound(w, r)
			return
		}
		path = strings.ReplaceAll(path, "{id}", id)
	}
	req := r.Clone(r.Context())
	req.URL = &url.URL{Path: path, RawQuery: r.URL.RawQuery}
	handler, matching := mux.Handler(req)
	if matching != pattern {
		http.NotFound(w, r)
		return
	}
	handler.ServeHTTP(w, req)
}

func validKBObjectRouteID(id string) bool {
	return id != "" && id != "." && id != ".." && len(id) <= 512 &&
		strings.IndexFunc(id, func(r rune) bool {
			return r <= ' ' || r == 0x7f || r == '/' || r == '\\' || r == '%' || r == '?' || r == '#'
		}) < 0
}
