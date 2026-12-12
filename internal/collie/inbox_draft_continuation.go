package collie

import (
	"fmt"
	"log"
	"slices"
	"strings"
)

type draftRequestAnchor struct {
	ID     string `json:"id"`
	Source string `json:"source"`
}

type draftContinuation struct {
	Target  string              `json:"target"`
	Thread  string              `json:"thread"`
	Request *draftRequestAnchor `json:"request"`
}

func (sp *Super) draftContinuationForCaller(who, re string) (*draftContinuation, error) {
	re = strings.TrimSpace(re)
	if who == wbHuman || who == "" {
		if re != "" {
			return nil, fmt.Errorf("--re 必须指向当前受管 Agent 回合的事件")
		}
		return nil, nil
	}
	re = strings.TrimPrefix(re, "#")
	sp.mu.Lock()
	defer sp.mu.Unlock()
	var candidates []string
	if who == routerName {
		candidates = sp.routerUnsettledTriggersLocked()
	} else if w := sp.st.Workers[who]; w != nil && !w.Ended {
		if w.ConvTrigger != "" {
			candidates = append(candidates, w.ConvTrigger)
		}
		if w.LarkRequestTrigger != "" && w.ConvTrigger != w.LarkRequestTrigger {
			candidates = append(candidates, w.LarkRequestTrigger)
		}
		if len(candidates) == 0 && isMainThread(w.Thread) {
			if q := sp.humanOriginQuoteLocked(who); q != nil && (re == "" || re == q.Entry) {
				return &draftContinuation{who, w.Thread, &draftRequestAnchor{q.Entry, "chat"}}, nil
			}
		}
	}
	if re != "" && !slices.Contains(candidates, re) {
		return nil, fmt.Errorf("--re 必须指向当前回合的事件")
	}
	if re == "" {
		switch len(candidates) {
		case 0:
			return nil, fmt.Errorf("draft_message 需要有明确原请求的 Agent 回合")
		case 1:
			re = candidates[0]
		default:
			return nil, fmt.Errorf("当前回合有多个事件，请用 --re 指定原请求")
		}
	}
	t, err := sp.deliveryTriggerLocked(re)
	if err != nil {
		return nil, err
	}
	if t != nil && t.LarkRequestTrigger != "" {
		t, err = sp.deliveryTriggerLocked(t.LarkRequestTrigger)
		if err != nil {
			return nil, err
		}
	}
	if t == nil {
		return nil, fmt.Errorf("找不到 draft_message 对应的原请求 %s", re)
	}
	if t.DraftRequest != nil {
		return &draftContinuation{who, t.Thread, t.DraftRequest}, nil
	}
	return &draftContinuation{who, t.effectiveExtThread(), &draftRequestAnchor{t.ID, t.effectiveExtSource()}}, nil
}

func (sp *Super) draftReplyAnchorLocked(id, thread string) (*draftRequestAnchor, error) {
	id = strings.TrimPrefix(strings.TrimSpace(id), "#")
	if !strings.HasPrefix(id, "t") {
		return nil, nil
	}
	t, err := sp.deliveryTriggerLocked(id)
	if err != nil {
		return nil, err
	}
	if t == nil || t.DraftRequest == nil {
		return nil, nil
	}
	if t.Thread != thread {
		return nil, fmt.Errorf("草稿回执 %s 属于线程 %s", id, t.Thread)
	}
	return t.DraftRequest, nil
}

func (sp *Super) draftChatQuoteLocked(id string) *Quote {
	t, err := sp.deliveryTriggerLocked(id)
	if err != nil {
		log.Printf("read draft request %s: %v", id, err)
	}
	if t != nil {
		id = t.Ref
	}
	if e, _ := sp.entryLocked(id); e != nil && e.Role == "user" {
		return &Quote{Entry: e.ID, Who: "你", Text: humanText(e.Text)}
	}
	if t != nil {
		return &Quote{Who: "你", Text: humanText(t.Text)}
	}
	return nil
}
