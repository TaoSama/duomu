package duomu

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// handoverSelection is what the human kept in the preview: an edited goal and
// the indexes of the recent turns to carry over. Revision binds those indexes
// to the brief the preview showed.
type handoverSelection struct {
	Revision string `json:"revision"`
	Goal     string `json:"goal"`
	Turns    []int  `json:"turns"`
}

func validHandoverSourceKind(kind string) bool {
	return kind == "pane" || kind == "external" || kind == "history"
}

// briefRevision fingerprints the source and its extracted brief. The note is
// excluded: it is edited alongside the selection, not read from the source.
func briefRevision(src *agentSwitchSource, b handoverBrief) string {
	raw, err := json.Marshal([]any{src.fullID, src.machine, src.session, b.Goal, b.Turns, b.ContextFailed})
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

// previewHandover is POST /api/handover/preview: the brief a switch would
// carry, before anything is stopped or started.
func (s *Server) previewHandover(w http.ResponseWriter, r *http.Request) {
	var req agentSwitchRequest
	if !decode(w, r, &req) {
		return
	}
	kind, id := strings.TrimSpace(req.SourceKind), strings.TrimSpace(req.SourceID)
	if !validHandoverSourceKind(kind) || id == "" {
		writeHandoverError(w, handoverErr(http.StatusBadRequest, handoverCodeInvalidRequest, "请选择来源会话"))
		return
	}
	src, herr := s.resolveSwitchSource(r.Context(), kind, id, strings.TrimSpace(req.SourceMachine))
	if herr != nil {
		writeHandoverError(w, herr)
		return
	}
	b := s.extractHandoverBrief(r.Context(), src, "")
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"brief": b, "revision": briefRevision(src, b), "max_chars": handoverBriefMaxRunes})
}

// apply narrows the freshly extracted brief to the selection. A changed source
// is a 409 the UI answers by refreshing the preview; nothing is clipped
// silently, and at least one of goal, turns or note must remain.
func (sel *handoverSelection) apply(src *agentSwitchSource, b handoverBrief) (handoverBrief, *handoverError) {
	if sel.Revision != briefRevision(src, b) {
		return b, handoverErr(http.StatusConflict, handoverCodeSourceChanged, "会话内容已更新，请刷新交接预览后重新选择")
	}
	if len([]rune(sel.Goal)) > handoverGoalMaxRunes {
		return b, handoverErr(http.StatusBadRequest, handoverCodeInvalidRequest, "首轮目标过长")
	}
	var turns []handoverTurn
	last := -1
	for _, i := range sel.Turns {
		if i <= last || i >= len(b.Turns) {
			return b, handoverErr(http.StatusBadRequest, handoverCodeInvalidRequest, "无效的对话选择")
		}
		turns = append(turns, b.Turns[i])
		last = i
	}
	goal := compactHandoverText(sel.Goal)
	b.GoalEdited = goal != "" && goal != b.Goal
	b.Goal = goal
	b.Turns = turns
	b.Found = b.Goal != "" || len(turns) > 0
	if !b.Found && b.Note == "" {
		return b, handoverErr(http.StatusBadRequest, handoverCodeInvalidRequest, "请至少保留首轮目标、一轮对话或补充说明")
	}
	prompt, truncated := renderHandoverPrompt(b)
	if truncated {
		return b, handoverErr(http.StatusBadRequest, handoverCodeInvalidRequest, "交接内容过长，请减少勾选的对话")
	}
	b.Chars = len([]rune(prompt))
	b.Truncated = false
	return b, nil
}
