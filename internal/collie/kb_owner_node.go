package collie

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
)

type kbNodeTunnelKey struct{}

const kbCallerHeader = "X-Collie-KB-Caller"

func (o *kbOwnerRuntime) serveNode(w http.ResponseWriter, r *http.Request) {
	if r.Context().Value(kbNodeTunnelKey{}) != true {
		http.NotFound(w, r)
		return
	}
	action := strings.TrimPrefix(r.URL.Path, kbOwnerPath)
	if resource, ok := strings.CutPrefix(action, "resource/"); ok {
		epoch, err := strconv.ParseUint(r.Header.Get(kbEpochHeader), 10, 64)
		if err != nil {
			kbRuntimeError(w, errKBOwnerGeneration)
			return
		}
		r.URL.Path = "/" + resource
		r.URL.RawPath = ""
		caller := r.Header.Get(kbCallerHeader)
		o.serve(w, r, epoch, kbResourceCaller{human: caller == "human" || caller == "human-external", internal: caller == "internal" || caller == "human"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if action == "capability" && r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, map[string]int{"version": 1})
		return
	}
	if action == "space" && r.Method == http.MethodGet {
		space, err := o.diskSpace(r.URL.Query().Get("measure") == "1")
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
	epoch, _ := strconv.ParseUint(r.Header.Get(kbEpochHeader), 10, 64)
	ctx := r.Context()
	var out any = map[string]bool{"ok": true}
	var err error
	switch action {
	case "activate":
		var in struct {
			Config  kbOwnerConfig `json:"config"`
			Promote bool          `json:"promote"`
		}
		if !decode(w, r, &in) {
			return
		}
		out, err = o.activate(ctx, in.Config, in.Promote)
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
	case "import":
		err = o.importStage(ctx, epoch, r.Body)
	case "export":
		w.Header().Set("Content-Type", "application/x-tar")
		if err := o.export(ctx, epoch, w); err != nil {
			kbRuntimeError(w, err)
		}
		return
	case "ingress":
		var batch []kbIngressDelivery
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<20)).Decode(&batch); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效的来源事件"})
			return
		}
		out, err = o.ingest(epoch, batch)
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
	if o.engine == nil || o.epoch != epoch {
		return errKBOwnerOffline
	}
	if !o.engine.isOn() {
		if errors.Is(o.engine.retry(), errKBNotInErrorState) {
			return errKBOwnerOffline
		}
		return nil
	}
	return o.engine.ingest.retryGeneration()
}

func kbNodeTunnelHandler(api http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		api.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), kbNodeTunnelKey{}, true)))
	})
}
