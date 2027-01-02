package duomu

import (
	"database/sql"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// fileDocSnapshot establishes the baseline or commits new floors and their
// triggers together. A failed snapshot leaves the previously observed IDs intact.
func (h *extHost) fileDocSnapshot(c InboxConv, result extproto.LarkDocResult, started time.Time, hint string, baseline bool) error {
	return h.fileDocSnapshotAt(c, result, started, time.Time{}, hint, baseline, nil)
}

func (h *extHost) fileDocSnapshotWithSettings(c InboxConv, result extproto.LarkDocResult, started time.Time, hint string, baseline bool, settings *docAISettings) error {
	return h.fileDocSnapshotAt(c, result, started, time.Time{}, hint, baseline, settings)
}

type docSnapshotOpts struct {
	bypassEchoHold bool
	onlyFloor      *docFloorKey
}

func (h *extHost) fileDocSnapshotAt(c InboxConv, result extproto.LarkDocResult, started, freshAt time.Time, hint string, baseline bool, settings *docAISettings) error {
	return h.fileDocSnapshotInternal(c, result, started, freshAt, hint, baseline, settings, docSnapshotOpts{})
}

func (h *extHost) fileDocSnapshotInternal(c InboxConv, result extproto.LarkDocResult, started, freshAt time.Time, hint string, baseline bool, settings *docAISettings, opts docSnapshotOpts) error {
	if result.Status != "ok" || result.Next != "" || result.Target == nil || !larkInboxID.MatchString(result.Target.Token) {
		return extproto.Errorf("partial", "尚未读取完整评论，请稍后再试")
	}
	if !baseline {
		if c.DocAI != nil {
			if result.Target.Type != c.DocAI.Target.Type || result.Target.Token != c.DocAI.Target.Token {
				return extproto.Errorf("invalid_params", "文档目标已变更，请重新开启评论 AI")
			}
		} else if !h.otherTriggerActive() {
			return nil
		}
	}
	key := (larkDocWatch{Target: *result.Target}).key(c.Doc.Account)
	var (
		unseen map[docFloorKey]struct{}
		err    error
	)
	if opts.onlyFloor != nil {
		unseen, err = h.store.unseenDocFloor(key, *opts.onlyFloor, result.Comments)
	} else {
		unseen, err = h.store.unseenDocFloors(key, result.Comments)
	}
	if err != nil {
		return err
	}
	var candidates []docCandidate
	var owned []docOwnerReply
	if !baseline && len(unseen) != 0 {
		cutoff := started
		if c.DocAI != nil {
			cutoff = maxTime(cutoff, c.DocAI.Since)
		} else {
			if freshAt.IsZero() {
				freshAt = h.sp.now()
			}
			cutoff = maxTime(cutoff, freshAt.Add(-extFresh))
		}
		if !opts.bypassEchoHold && c.Doc != nil {
			_, account, _ := strings.Cut(c.Doc.Account, ":")
			for _, comment := range result.Comments {
				for _, reply := range comment.Replies {
					floor := docFloorKey{comment.ID, reply.ID}
					if _, fresh := unseen[floor]; !fresh {
						continue
					}
					if reply.At <= cutoff.Unix() || account == "" || reply.AuthorID != account {
						continue
					}
					if held, holdErr := h.holdDocEchoIfInFlight(c, result.Target, comment, reply, started, freshAt, hint); holdErr == nil && held {
						delete(unseen, floor)
					}
				}
			}
		}
		if len(unseen) == 0 {
			return nil
		}
		candidates, owned, err = h.docCandidates(c, result, unseen, cutoff, hint)
		if err != nil {
			return err
		}
	}
	activeAccount := h.docAIAccount()
	if activeAccount != c.Doc.Account && !(opts.bypassEchoHold && activeAccount == "") {
		return extproto.Errorf("account_mismatch", "飞书扫码账号已变更")
	}

	manifest := h.manifest(c.Ext)
	sp, st := h.sp, h.store
	sp.mu.Lock()
	defer sp.mu.Unlock()
	st.mu.Lock()
	defer st.mu.Unlock()
	current := st.convs[c.ID]
	if current == nil || current.Doc == nil || current.Doc.Account != c.Doc.Account {
		return extproto.Errorf("missing", "找不到这个文档")
	}
	if baseline && current.DocAIEpoch != c.DocAIEpoch {
		return extproto.Errorf("conflict", "文档评论 AI 设置已变更，请重试")
	}
	if baseline && current.DocAI != nil {
		if settings == nil {
			return nil
		}
		target := current.DocAI.Target
		if target.Type != result.Target.Type || target.Token != result.Target.Token {
			return extproto.Errorf("invalid_params", "文档目标已变更，请重新开启评论 AI")
		}
	}
	if !baseline {
		if current.DocAIEpoch != c.DocAIEpoch {
			return nil
		}
		if c.DocAI != nil {
			if current.DocAI == nil || !current.DocAI.matches(*c.DocAI) {
				return nil
			}
		} else if current.DocAI != nil {
			return nil
		}
	}
	c = *current
	if baseline {
		c.DocAI = &larkDocWatch{Target: *result.Target, Since: time.Now()}
		if settings == nil {
			c.Handler = handlerAgent
		} else if err := settings.apply(&c, *current); err != nil {
			return err
		}
		c.DocAIEpoch++
	}
	if baseline {
		for id, other := range st.convs {
			if id != c.ID && other.DocAI != nil && other.DocAI.key(other.Doc.Account) == key {
				return extproto.Errorf("conflict", "同一文档已在另一个收件箱入口开启评论 AI")
			}
		}
	}
	if !baseline && len(unseen) == 0 {
		return nil
	}
	settled := h.settleDocConfirms(&c, owned, manifest)
	tx, err := st.db.Begin()
	if err != nil {
		return err
	}
	defer rollbackLarkDoc(tx)
	type queued struct {
		t  *Trigger
		th *Thread
	}
	var tasks []queued
	for _, x := range candidates {
		comment, reply := x.comment.ID, x.reply.ID
		floor := docFloorKey{comment, reply}
		if _, pending := unseen[floor]; !pending {
			continue
		}
		delete(unseen, floor)
		added, err := rememberDocFloor(tx, key, comment, reply)
		if err != nil {
			return err
		}
		if !added {
			continue
		}
		from := strings.TrimSpace(x.reply.Author)
		if x.owner {
			from = "you"
		} else if from == "" || from == "you" {
			from = "文档成员"
		}
		dedicated := c.Handler == handlerAgent
		target := routerName
		if dedicated {
			target = ""
		}
		watch := larkDocWatch{Target: *result.Target}
		if c.DocAI != nil {
			watch = *c.DocAI
		}
		t, th := sp.prepareTriggerLocked(larkSource, c.thread(), from, x.prompt, "", target, reply)
		t.LarkRequest = newLarkRequest(c, incomingMsg{Sender: x.reply.AuthorID, Owner: x.owner})
		t.LarkRequest.OtherTrigger = x.otherTrigger
		t.LarkRequest.Doc = &larkDocReplyRoute{Source: *c.Doc, Watch: watch, Comment: comment, Reply: reply}
		t.LarkText, t.Alias = x.request, x.alias
		t.OwnerApproved, t.PromptNote = settled[floor].approved, settled[floor].note
		h.prepareConvDeliveryLocked(c, "", t, dedicated)
		// The most recent staged thread also includes earlier floors in this batch.
		if len(tasks) != 0 {
			th.Triggers = append(slices.Clone(tasks[len(tasks)-1].th.Triggers), t.ID)
		}
		if err := sp.persistTriggerLocked(tx, t, th); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE lark_doc_floors SET trigger=? WHERE doc=? AND comment=? AND reply=?`, t.ID, key, comment, reply); err != nil {
			return err
		}
		tasks = append(tasks, queued{t, th})
	}
	for floor := range unseen {
		if _, err := rememberDocFloor(tx, key, floor.comment, floor.reply); err != nil {
			return err
		}
	}
	changed := baseline || len(settled) != 0
	if changed {
		if err := st.putConvTxLocked(tx, &c); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if changed {
		st.convs[c.ID] = &c
	}
	for _, task := range tasks {
		sp.publishTriggerLocked(task.t, task.th)
	}
	return nil
}

type docFloorKey struct{ comment, reply string }

func (st *extStore) unseenDocFloors(key string, comments []extproto.LarkDocComment) (map[docFloorKey]struct{}, error) {
	unseen := make(map[docFloorKey]struct{})
	for _, comment := range comments {
		if !larkInboxID.MatchString(comment.ID) {
			continue
		}
		for _, reply := range comment.Replies {
			if larkInboxID.MatchString(reply.ID) {
				unseen[docFloorKey{comment.ID, reply.ID}] = struct{}{}
			}
		}
	}
	if len(unseen) == 0 {
		return unseen, nil
	}
	rows, err := st.db.Query(`SELECT comment, reply FROM lark_doc_floors WHERE doc=?`, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for len(unseen) != 0 && rows.Next() {
		var floor docFloorKey
		if err := rows.Scan(&floor.comment, &floor.reply); err != nil {
			return nil, err
		}
		delete(unseen, floor)
	}
	return unseen, rows.Err()
}

func (st *extStore) unseenDocFloor(key string, floor docFloorKey, comments []extproto.LarkDocComment) (map[docFloorKey]struct{}, error) {
	unseen := make(map[docFloorKey]struct{})
	if !larkInboxID.MatchString(floor.comment) || !larkInboxID.MatchString(floor.reply) {
		return unseen, nil
	}
	present := false
	for _, comment := range comments {
		if comment.ID != floor.comment {
			continue
		}
		for _, reply := range comment.Replies {
			if reply.ID == floor.reply {
				present = true
				break
			}
		}
		if present {
			break
		}
	}
	if !present {
		return unseen, nil
	}
	var hit int
	err := st.db.QueryRow(
		`SELECT 1 FROM lark_doc_floors WHERE doc=? AND comment=? AND reply=? LIMIT 1`,
		key, floor.comment, floor.reply,
	).Scan(&hit)
	if err == sql.ErrNoRows {
		unseen[floor] = struct{}{}
		return unseen, nil
	}
	if err != nil {
		return nil, err
	}
	return unseen, nil
}

func rememberDocFloor(tx *sql.Tx, key, comment, reply string) (bool, error) {
	row, err := tx.Exec(`INSERT INTO lark_doc_floors(doc,comment,reply) VALUES (?,?,?) ON CONFLICT DO NOTHING`, key, comment, reply)
	if err != nil {
		return false, err
	}
	changed, err := row.RowsAffected()
	return changed == 1, err
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

type docAISettings struct {
	On             *bool   `json:"on,omitempty"`
	All            *bool   `json:"all,omitempty"`
	Anyone         *bool   `json:"anyone,omitempty"`
	AllowDangerous *bool   `json:"allow_dangerous,omitempty"`
	Handler        *string `json:"handler,omitempty"`
}

func docAIHandler(c InboxConv) string {
	if c.DocAI == nil && c.DocAIEpoch == 0 || c.Handler == "" {
		return handlerAgent
	}
	return c.Handler
}

func (settings docAISettings) apply(c *InboxConv, previous InboxConv) error {
	c.Handler = docAIHandler(previous)
	if settings.Handler != nil {
		if *settings.Handler != handlerAgent && *settings.Handler != handlerCollie {
			return extproto.Errorf("invalid_params", "文档评论处理方式无效")
		}
		c.Handler = *settings.Handler
	}
	if settings.All != nil {
		c.DocAIAll = *settings.All
	}
	if settings.Anyone != nil {
		c.Anyone = *settings.Anyone
	}
	if err := c.setLarkAccess(previous, settings.AllowDangerous); err != nil {
		return extproto.Errorf("invalid_params", "%s", err)
	}
	return nil
}

func (s *Server) setDocAI(settings docAISettings, c InboxConv, r *http.Request) error {
	extHost := s.currentExt()
	if c.Doc == nil {
		return extproto.Errorf("unsupported", "当前文档无法开启评论 AI")
	}
	on := c.DocAI != nil
	if settings.On != nil {
		on = *settings.On
	}
	needsBaseline := on && (c.DocAI == nil || !c.Anyone && settings.Anyone != nil && *settings.Anyone ||
		!c.DocAIAll && settings.All != nil && *settings.All)
	if needsBaseline {
		if extHost.docAIAccount() != c.Doc.Account {
			return extproto.Errorf("offline", "飞书评论 AI 暂不可用，请检查扩展版本和登录状态")
		}
		snapshot, err := s.callLarkDoc(r.Context(), c, extproto.LarkDocRequest{Action: "snapshot"})
		if err != nil {
			return err
		}
		return extHost.fileDocSnapshotWithSettings(c, snapshot, time.Time{}, "", true, &settings)
	}
	_, _, err := extHost.store.changeConv(c.ID, func(current *InboxConv) error {
		if current.DocAIEpoch != c.DocAIEpoch {
			return extproto.Errorf("conflict", "文档评论 AI 设置已变更，请重试")
		}
		previous := *current
		if !on {
			current.DocAI = nil
		}
		if err := settings.apply(current, previous); err != nil {
			return err
		}
		current.DocAIEpoch++
		return nil
	})
	return err
}
