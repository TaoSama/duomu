package duomu

import (
	"encoding/json"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

type docAIStatus struct {
	Reply     string `json:"reply"`
	State     string `json:"state"`
	Reason    string `json:"reason,omitempty"`
	Text      string `json:"text,omitempty"`
	MessageID string `json:"message_id,omitempty"`
}

type docAIView struct {
	Worker         string                   `json:"worker,omitempty"`
	All            bool                     `json:"all"`
	Anyone         bool                     `json:"anyone"`
	AllowDangerous bool                     `json:"allow_dangerous"`
	Handler        string                   `json:"handler"`
	Available      bool                     `json:"available"`
	Enabled        bool                     `json:"enabled"`
	Trigger        string                   `json:"trigger"`
	Threads        map[string][]docAIStatus `json:"threads,omitempty"`
}

const docAIStatusQuery = `SELECT json_extract(t.data,'$.ref'), json_extract(t.data,'$.status'),
		json_extract(t.data,'$.lark_request.doc.comment'), COALESCE(o.data,'')
		FROM triggers t LEFT JOIN ext_outbox o ON o.ref='doc-' || t.id
		WHERE t.at>=? AND t.source=? AND (t.thread=? OR (t.thread>=? AND t.thread<?))
		  AND json_type(t.data,'$.lark_request.doc')='object'
		ORDER BY t.n`

func (h *extHost) docAIView(c InboxConv, supported bool) (docAIView, error) {
	view := docAIView{Enabled: c.DocAI != nil, Trigger: h.trigger(), All: c.DocAIAll, Anyone: c.Anyone,
		AllowDangerous: c.AllowDangerous, Handler: docAIHandler(c)}
	view.Available = view.Enabled || supported && c.Doc != nil && h.docAIAccount() == c.Doc.Account
	if c.DocAI != nil && c.Handler == handlerAgent {
		h.sp.mu.Lock()
		for _, owner := range []bool{true, false} {
			if worker := h.sp.convWorkerForLocked(c, "", owner); worker != nil && !worker.Ended {
				view.Worker = worker.Name
				break
			}
		}
		h.sp.mu.Unlock()
	}
	view.Threads = map[string][]docAIStatus{}
	thread := c.thread()
	// The next byte after the topic separator ends the range in BINARY order.
	rows, err := h.store.db.Query(docAIStatusQuery, time.Now().Add(-outboxKeep).Unix(), larkSource,
		thread, thread+extTopicSep, thread+string(extTopicSep[0]+1))
	if err != nil {
		return view, err
	}
	defer rows.Close()
	for rows.Next() {
		var status docAIStatus
		var comment, triggerStatus, raw string
		if err := rows.Scan(&status.Reply, &triggerStatus, &comment, &raw); err != nil {
			return view, err
		}
		switch {
		case raw != "":
			var o OutboxItem
			if err := json.Unmarshal([]byte(raw), &o); err != nil {
				return view, err
			}
			status.State, status.Reason, status.Text, status.MessageID = o.State, o.Reason, o.Text, o.MessageID
		case triggerStatus == "ignored":
			status.State, status.Reason = extproto.DeliveryFailed, "来源策略或文档授权已停止处理"
		case triggerStatus == "failed":
			status.State, status.Reason = extproto.DeliveryFailed, "未能处理，请在 Duomu 查看任务"
		default:
			status.State = "working"
		}
		view.Threads[comment] = append(view.Threads[comment], status)
	}
	return view, rows.Err()
}
