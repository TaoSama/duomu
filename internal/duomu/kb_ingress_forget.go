package duomu

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

// The hub verifies the human caller before entering this wrapper. Hold off
// delivery while removing its backlog so an old batch cannot reach the owner
// after the owner's independently committed deletion.
func (p *kbPlacement) serveForgetSource(w http.ResponseWriter, r *http.Request, forward http.HandlerFunc) {
	var in struct {
		Source string `json:"source"`
	}
	if !decode(w, r, &in) {
		return
	}
	if strings.TrimSpace(in.Source) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请选择要遗忘的知识库来源"})
		return
	}
	p.ingressMu.Lock()
	defer p.ingressMu.Unlock()

	view := p.view.Load()
	switch {
	case !p.host.currentSuper().kb.currentSettings().Enabled:
		writeJSON(w, http.StatusConflict, map[string]string{"error": kbOffText})
		return
	case view.Stage != kbPlacementReady:
		kbRuntimeError(w, errKBOwnerMoving)
		return
	case view.Status != kbStatusOn:
		kbRuntimeError(w, errKBOwnerOffline)
		return
	}
	if view.Machine != "" {
		if _, err := p.client(view.Machine); err != nil {
			kbRuntimeError(w, errKBOwnerOffline)
			return
		}
	}
	body, err := json.Marshal(in)
	if err != nil {
		kbRuntimeError(w, err)
		return
	}
	// Clear the hub before forwarding the delete. If the owner commits but
	// loses its response, there's still no queued copy or read grant to undo it.
	err = p.clearIngressSource(r, in.Source)
	if err != nil {
		kbRuntimeError(w, err)
		return
	}
	req := r.Clone(r.Context())
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.ContentLength = int64(len(body))
	forward(w, req)
}

func (p *kbPlacement) clearIngressSource(r *http.Request, source string) error {
	ctx := r.Context()
	tx, err := p.host.currentSuper().db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "DELETE FROM kb_source_delivery WHERE source=?", source); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM kb_source_permit WHERE source=?", source); err != nil {
		return err
	}
	return tx.Commit()
}
